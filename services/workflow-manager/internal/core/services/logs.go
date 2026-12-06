package services

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/ports"
)

// LogService serves step logs and artifacts. Logs come from the step's pod
// while it exists, then from the archived main-logs artifact (archiveLogs:
// true), so they outlive the Workflow's TTL. Artifacts are streamed through
// this service rather than handed out as presigned URLs: the bucket is never
// reachable from outside the cluster.
type LogService struct {
	registry ports.ClusterRegistry
	query    *QueryService
	store    ports.ArtifactStore // nil when the artifact bucket isn't configured
}

func NewLogService(registry ports.ClusterRegistry, query *QueryService, store ports.ArtifactStore) *LogService {
	return &LogService{registry: registry, query: query, store: store}
}

// LogsResult says where the logs came from.
type LogsResult struct {
	Logs   string `json:"logs"`
	Source string `json:"source"` // live | archive
}

const maxArchivedLogBytes = 4 << 20

func (s *LogService) Logs(ctx context.Context, scope domain.Scope, clusterID, namespace, name, nodeID string, tail int) (*LogsResult, error) {
	rec, node, cl, err := s.resolveNode(ctx, scope, clusterID, namespace, name, nodeID)
	if err != nil {
		return nil, err
	}
	if cl != nil && rec.DeletedFromClusterAt == nil {
		if logs, lerr := cl.NodeLogs(ctx, namespace, name, node.ID, tail); lerr == nil {
			return &LogsResult{Logs: logs, Source: "live"}, nil
		}
	}
	key := artifactKey(node, domain.LogsArtifactName)
	if key == "" || !s.ownsArtifacts(rec) {
		return nil, fmt.Errorf("%w: logs for %s are no longer available", domain.ErrNotFound, node.DisplayName)
	}
	body, _, err := s.store.Open(ctx, key)
	if err != nil {
		return nil, fmt.Errorf("%w: reading archived logs: %v", domain.ErrUnavailable, err)
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, maxArchivedLogBytes))
	if err != nil {
		return nil, fmt.Errorf("%w: reading archived logs: %v", domain.ErrUnavailable, err)
	}
	out := string(data)
	if tail > 0 {
		out = lastLines(out, tail)
	}
	return &LogsResult{Logs: out, Source: "archive"}, nil
}

// Follow streams a running step's log lines until the step's container
// exits or ctx is cancelled.
func (s *LogService) Follow(ctx context.Context, scope domain.Scope, clusterID, namespace, name, nodeID string, emit func(string) error) error {
	rec, node, cl, err := s.resolveNode(ctx, scope, clusterID, namespace, name, nodeID)
	if err != nil {
		return err
	}
	if cl == nil || rec.DeletedFromClusterAt != nil {
		return fmt.Errorf("%w: the workflow is no longer on its cluster", domain.ErrConflict)
	}
	return cl.FollowNodeLogs(ctx, namespace, name, node.ID, emit)
}

// Artifact opens one output artifact of a node. Only data-pipeline runs on
// the host have artifacts in KubeOpera's bucket -- other clusters' artifact
// repositories are theirs, and not reachable from here.
func (s *LogService) Artifact(ctx context.Context, scope domain.Scope, clusterID, namespace, name, nodeID, artifact string) (io.ReadCloser, int64, string, error) {
	rec, node, _, err := s.resolveNode(ctx, scope, clusterID, namespace, name, nodeID)
	if err != nil {
		return nil, 0, "", err
	}
	if !s.ownsArtifacts(rec) {
		return nil, 0, "", fmt.Errorf("%w: artifacts are only available for Tantilium data pipelines", domain.ErrNotFound)
	}
	key := artifactKey(node, artifact)
	if key == "" {
		return nil, 0, "", fmt.Errorf("%w: step %s has no artifact %q", domain.ErrNotFound, node.DisplayName, artifact)
	}
	// Defense in depth: the key must sit under this namespace's prefix
	// even though it came from our own normalized record.
	if !strings.HasPrefix(key, domain.ArtifactPrefix(rec.Namespace)) {
		return nil, 0, "", fmt.Errorf("%w: artifact %q", domain.ErrNotFound, artifact)
	}
	body, size, err := s.store.Open(ctx, key)
	if err != nil {
		return nil, 0, "", fmt.Errorf("%w: reading artifact: %v", domain.ErrUnavailable, err)
	}
	return body, size, path.Base(key), nil
}

func (s *LogService) ownsArtifacts(rec *domain.WorkflowRecord) bool {
	return s.store != nil && rec.ClusterID == s.registry.HostID() &&
		strings.HasPrefix(rec.Namespace, domain.DataNamespacePrefix) && rec.TenantID != nil
}

// resolveNode finds the node to read. A Retry node (or a task's group
// node) stands for its latest Pod attempt, which is where logs live.
func (s *LogService) resolveNode(ctx context.Context, scope domain.Scope, clusterID, namespace, name, nodeID string) (*domain.WorkflowRecord, *domain.DAGNode, ports.ArgoCluster, error) {
	rec, _, err := s.query.Get(ctx, scope, clusterID, namespace, name)
	if err != nil {
		return nil, nil, nil, err
	}
	nodes := map[string]*domain.DAGNode{}
	for i := range rec.DAGSnapshot {
		nodes[rec.DAGSnapshot[i].ID] = &rec.DAGSnapshot[i]
	}
	node := nodes[nodeID]
	if node == nil {
		return nil, nil, nil, fmt.Errorf("%w: step %q", domain.ErrNotFound, nodeID)
	}
	if node.Type == "Retry" {
		var latest *domain.DAGNode
		for _, id := range node.Children {
			c := nodes[id]
			if c != nil && c.Type == "Pod" && (latest == nil || (c.StartedAt != nil && latest.StartedAt != nil && c.StartedAt.After(*latest.StartedAt))) {
				latest = c
			}
		}
		if latest != nil {
			// Logs come from the attempt; artifacts are on the Retry node.
			if len(latest.Artifacts) == 0 {
				latest.Artifacts = node.Artifacts
			}
			node = latest
		}
	}
	cl, _ := s.registry.Get(clusterID)
	return rec, node, cl, nil
}

func artifactKey(node *domain.DAGNode, name string) string {
	for _, a := range node.Artifacts {
		if a.Name == name {
			return a.Key
		}
	}
	return ""
}

func lastLines(s string, n int) string {
	var lines []string
	sc := bufio.NewScanner(strings.NewReader(s))
	sc.Buffer(make([]byte, 64*1024), 1<<20)
	for sc.Scan() {
		lines = append(lines, sc.Text())
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}
