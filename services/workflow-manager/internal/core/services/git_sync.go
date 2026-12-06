package services

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

// Pipelines defined in Git: the tenant keeps the definition file in its
// own repository (reviewed and versioned like any other code), and every
// commit touching it becomes a new pipeline version -- validated by exactly
// the same allowlist and lint as an edit in the UI.
//
// The file is either a KubeOpera DataPipeline document (the form model) or
// an Argo WorkflowTemplate:
//
//	apiVersion: kubeopera.io/v1alpha1
//	kind: DataPipeline
//	spec:
//	  parameters: [{name: source-system, value: orders-db}]
//	  steps:
//	    - name: extract
//	      image: registry.example.com/etl/extractor:1.4.0
//	      ...
//
// Schedule, triggers and notifications stay pipeline settings in the UI.

// DataPipelineKind is the apiVersion/kind of a KubeOpera pipeline document.
const (
	DataPipelineAPIVersion = "kubeopera.io/v1alpha1"
	DataPipelineKind       = "DataPipeline"
	// MLPipelineKind is the same document for an ML pipeline: its spec
	// also carries `ml:` (model, gate, deploy, tracking).
	MLPipelineKind = "MLPipeline"
)

const maxDefinitionBytes = 256 << 10

// ParseDefinition reads a definition file into in's Mode/Spec/YAML.
func ParseDefinition(raw []byte, in *PipelineInput) error {
	if len(raw) > maxDefinitionBytes {
		return fmt.Errorf("the definition file is larger than 256 KiB")
	}
	var head struct {
		APIVersion string          `json:"apiVersion"`
		Kind       string          `json:"kind"`
		Spec       json.RawMessage `json:"spec"`
	}
	asJSON, err := yaml.YAMLToJSON(raw)
	if err != nil {
		return fmt.Errorf("the definition file isn't valid YAML: %v", err)
	}
	if err := json.Unmarshal(asJSON, &head); err != nil {
		return fmt.Errorf("the definition file must be a single YAML object")
	}
	switch {
	case head.APIVersion == DataPipelineAPIVersion && (head.Kind == DataPipelineKind || head.Kind == MLPipelineKind):
		var spec domain.PipelineSpec
		dec := json.NewDecoder(bytes.NewReader(head.Spec))
		dec.DisallowUnknownFields() // a typo is an error, not a silently ignored field
		if err := dec.Decode(&spec); err != nil {
			return fmt.Errorf("DataPipeline spec: %v", err)
		}
		if (head.Kind == MLPipelineKind) != (spec.ML != nil) {
			return fmt.Errorf("an %s document needs spec.ml, and a %s document can't have it", MLPipelineKind, DataPipelineKind)
		}
		in.Mode, in.Spec, in.YAML = domain.ModeForm, &spec, ""
	case head.APIVersion == "argoproj.io/v1alpha1" && head.Kind == "WorkflowTemplate":
		in.Mode, in.Spec, in.YAML = domain.ModeYAML, nil, string(raw)
	default:
		return fmt.Errorf("the definition file must be a %s %s or %s, or an argoproj.io/v1alpha1 WorkflowTemplate", DataPipelineAPIVersion, DataPipelineKind, MLPipelineKind)
	}
	return nil
}

// fetchGitDefinition reads in.Git's file at the branch head into in, and
// returns the sync status to record.
func (s *DataPipelineService) fetchGitDefinition(ctx context.Context, namespace string, in *PipelineInput) (*domain.GitSyncStatus, error) {
	if s.integ.Git == nil {
		return nil, fmt.Errorf("Git-sourced pipelines aren't enabled on this installation")
	}
	src := in.Git
	if src == nil {
		return nil, fmt.Errorf("Git source settings are required")
	}
	token, err := s.gitToken(ctx, namespace, src)
	if err != nil {
		return nil, err
	}
	commit, err := s.integ.Git.LatestCommit(ctx, *src, token)
	if err != nil {
		return nil, fmt.Errorf("reading %s@%s: %v", src.Repository, src.Branch, err)
	}
	raw, err := s.integ.Git.ReadFile(ctx, *src, token, commit.SHA)
	if err != nil {
		return nil, fmt.Errorf("reading %s at %s: %v", src.Path, short(commit.SHA), err)
	}
	if err := ParseDefinition(raw, in); err != nil {
		return nil, fmt.Errorf("%s at %s: %v", src.Path, short(commit.SHA), err)
	}
	in.Comment = fmt.Sprintf("Git %s: %s", short(commit.SHA), truncate(firstLine(commit.Message), 200))
	now := time.Now()
	return &domain.GitSyncStatus{Commit: commit.SHA, Message: firstLine(commit.Message), SyncedAt: &now}, nil
}

func (s *DataPipelineService) gitToken(ctx context.Context, namespace string, src *domain.GitSource) (string, error) {
	if src.Secret == "" {
		return "", nil
	}
	data, ok, err := s.plane.ReadSecret(ctx, namespace, domain.SecretObjectName(src.Secret))
	if err != nil {
		return "", fmt.Errorf("reading Git secret: %v", err)
	}
	if !ok || len(data["GIT_TOKEN"]) == 0 {
		return "", fmt.Errorf("secret %s has no GIT_TOKEN", src.Secret)
	}
	return string(data["GIT_TOKEN"]), nil
}

// SyncNow syncs one Git-sourced pipeline on demand.
func (s *DataPipelineService) SyncNow(ctx context.Context, scope domain.Scope, id string) (*PipelineView, error) {
	if err := s.require(scope, needWrite); err != nil {
		return nil, err
	}
	p, _, err := s.load(ctx, scope, id)
	if err != nil {
		return nil, err
	}
	if p.Source != domain.SourceGit {
		return nil, fmt.Errorf("%w: this pipeline isn't defined in Git", domain.ErrConflict)
	}
	if err := s.syncGit(ctx, p); err != nil {
		return nil, err
	}
	return s.Get(ctx, scope, id)
}

// syncGit brings one pipeline up to its file's latest commit: a new
// version when the content changed, an updated status either way. A bad
// commit leaves the current version running and records the error.
func (s *DataPipelineService) syncGit(ctx context.Context, p *domain.DataPipeline) error {
	_, cur, err := s.load(ctx, domain.Scope{Admin: true}, p.ID)
	if err != nil {
		return err
	}
	in := settingsInput(p)
	status, fetchErr := s.fetchGitDefinition(ctx, p.Namespace, &in)
	if fetchErr != nil {
		now := time.Now()
		prev := p.GitStatus
		st := &domain.GitSyncStatus{SyncedAt: &now, Error: fetchErr.Error()}
		if prev != nil {
			st.Commit, st.Message = prev.Commit, prev.Message
		}
		_ = s.repo.SetGitStatus(ctx, p.ID, st)
		return &ValidationError{Errors: []string{fetchErr.Error()}}
	}
	if p.GitStatus != nil && p.GitStatus.Commit == status.Commit && p.GitStatus.Error == "" {
		return s.repo.SetGitStatus(ctx, p.ID, status)
	}
	changed := definitionChanged(cur, in)
	p.GitStatus = status
	actor := domain.Scope{TenantID: p.TenantID, Email: "git-sync"}
	if _, err := s.saveVersion(ctx, actor, p, cur, in, changed); err != nil {
		status.Error = err.Error()
		_ = s.repo.SetGitStatus(ctx, p.ID, status)
		return err
	}
	return s.repo.SetGitStatus(ctx, p.ID, status)
}

// GitSyncLoop syncs every Git-sourced pipeline every interval. Leader-only.
func (s *DataPipelineService) GitSyncLoop(ctx context.Context, interval time.Duration) {
	if s.integ.Git == nil {
		return
	}
	for {
		list, err := s.repo.ListGitPipelines(ctx)
		if err != nil {
			s.log.Warn("listing Git-sourced pipelines failed", "error", err)
		}
		for i := range list {
			if pipelineType(&list[i]) != s.ptype {
				continue // the other type's service syncs it
			}
			if err := s.syncGit(ctx, &list[i]); err != nil {
				s.log.Info("Git sync of a pipeline failed", "pipeline", list[i].ID, "error", err)
			}
		}
		if !sleep(ctx, interval) {
			return
		}
	}
}

func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

func firstLine(s string) string {
	for i, c := range s {
		if c == '\n' {
			return s[:i]
		}
	}
	return s
}
