// Package clusters resolves KubeOpera's cluster registry into per-cluster
// Kubernetes clients: the host cluster (always present) plus every cluster
// registered in kubeopera-api whose kubeconfig Secret this service can read.
//
// Same model as workflow-manager's internal/adapters/kube/registry.go: the
// registry rows come from kubeopera-api's /internal/v1/clusters, the
// kubeconfigs from Secrets in CLUSTER_SECRETS_NAMESPACE, and the host is
// recognised by its kube-system namespace UID (what "Register this cluster"
// records as cluster_uid).
//
// Ported from the unmerged feat/karpenter-management branch, without the
// Karpenter client: a Cluster carries its REST config, so the Karpenter
// feature can build its own client from it when it lands.
package clusters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	"github.com/tantiliumlabs/cloudrunner/services/nodes-manager/internal/adapters/kubernetes/karpenter"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	metricsclient "k8s.io/metrics/pkg/client/clientset/versioned"
)

// Info describes one cluster.
type Info struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Provider string `json:"provider"` // aws | gcp | azure | "" (unknown)
	Region   string `json:"region"`
	IsHost   bool   `json:"is_host"`
	// IsTKS: a Tantilium Kubernetes Service cluster, whatever cloud it is on.
	IsTKS bool `json:"is_tks"`
	// TenantID owns the cluster; empty for the platform's own.
	TenantID string `json:"tenant_id,omitempty"`
}

// Cluster is a cluster plus its clients.
type Cluster struct {
	Info
	Config    *rest.Config
	Kube      kubernetes.Interface
	Metrics   metricsclient.Interface
	Karpenter *karpenter.Client // Karpenter NodePools/NodeClaims/NodeClasses, discovered per cluster
}

type registered struct {
	ID               string `json:"id"`
	Name             string `json:"name"`
	Provider         string `json:"provider"`
	Region           string `json:"region"`
	IsHost           bool   `json:"is_host"`
	KubeconfigSecret string `json:"kubeconfig_secret"`
	ClusterUID       string `json:"cluster_uid"`
	IsTKS            bool   `json:"is_tks"`
	TenantID         string `json:"tenant_id"`
}

// Registry is safe for concurrent use.
type Registry struct {
	apiURL, apiKey string // kubeopera-api; empty: host only
	httpc          *http.Client
	hostCfg        *rest.Config
	hostCore       kubernetes.Interface
	secretNS       string
	log            *zap.Logger

	mu          sync.RWMutex
	hostUID     string
	hostProv    string // discovered from node ProviderIDs
	hostRegion  string
	clusters    map[string]*Cluster
	prints      map[string]string
	refreshedAt time.Time
	refreshMu   sync.Mutex
}

// NewRegistry builds the registry. apiURL/apiKey may be empty, in which case
// only the host cluster is managed.
func NewRegistry(hostCfg *rest.Config, apiURL, apiKey, secretNS string, log *zap.Logger) (*Registry, error) {
	core, err := kubernetes.NewForConfig(hostCfg)
	if err != nil {
		return nil, err
	}
	return &Registry{
		apiURL: strings.TrimRight(strings.TrimSpace(apiURL), "/"), apiKey: strings.TrimSpace(apiKey),
		httpc:   &http.Client{Timeout: 15 * time.Second},
		hostCfg: hostCfg, hostCore: core, secretNS: secretNS, log: log,
		clusters: map[string]*Cluster{}, prints: map[string]string{},
	}, nil
}

// NewStatic returns a registry serving fixed clusters -- for tests.
func NewStatic(cs ...*Cluster) *Registry {
	r := &Registry{clusters: map[string]*Cluster{}, prints: map[string]string{}, refreshedAt: time.Now(), log: zap.NewNop()}
	for _, c := range cs {
		r.clusters[c.ID] = c
	}
	return r
}

// Refresh re-reads the registry. On a registry error the host is still
// served (and previously known clusters are kept).
func (r *Registry) Refresh(ctx context.Context) error {
	if r.hostCfg == nil { // static
		return nil
	}
	r.refreshMu.Lock()
	defer r.refreshMu.Unlock()

	rows, srcErr := r.listRegistered(ctx)
	r.mu.RLock()
	current, currentPrints := r.clusters, r.prints
	r.mu.RUnlock()
	if srcErr != nil && len(current) > 0 {
		return srcErr
	}

	next, prints := map[string]*Cluster{}, map[string]string{}
	add := func(info Info, cfg *rest.Config, fingerprint string) {
		if old, ok := current[info.ID]; ok && currentPrints[info.ID] == fingerprint {
			next[info.ID], prints[info.ID] = old, fingerprint
			return
		}
		c, err := newCluster(info, cfg)
		if err != nil {
			r.log.Warn("building cluster client failed", zap.String("cluster", info.ID), zap.Error(err))
			return
		}
		next[info.ID], prints[info.ID] = c, fingerprint
	}

	host := r.hostInfo(ctx, rows)
	add(host, r.hostCfg, "host|"+host.ID+"|"+host.Name+"|"+host.Provider+"|"+host.Region)
	for _, c := range rows {
		if c.ID == host.ID || c.IsHost || c.KubeconfigSecret == "" {
			continue
		}
		raw, err := r.readKubeconfig(ctx, c.KubeconfigSecret)
		if err != nil {
			r.log.Warn("reading cluster kubeconfig failed; not managing it", zap.String("cluster", c.ID), zap.Error(err))
			continue
		}
		cfg, err := restConfig(raw)
		if err != nil {
			r.log.Warn("parsing cluster kubeconfig failed; not managing it", zap.String("cluster", c.ID), zap.Error(err))
			continue
		}
		sum := sha256.Sum256(raw)
		add(Info{ID: c.ID, Name: c.Name, Provider: normalizeProvider(c.Provider), Region: c.Region, IsTKS: c.IsTKS, TenantID: c.TenantID},
			cfg, fmt.Sprintf("%s|%s|%s|%s|%t|%s", hex.EncodeToString(sum[:]), c.Name, c.Provider, c.Region, c.IsTKS, c.TenantID))
	}

	r.mu.Lock()
	r.clusters, r.prints, r.refreshedAt = next, prints, time.Now()
	r.mu.Unlock()
	return srcErr
}

func newCluster(info Info, cfg *rest.Config) (*Cluster, error) {
	kube, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	mc, err := metricsclient.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	kc, err := karpenter.NewClient(cfg)
	if err != nil {
		return nil, err
	}
	return &Cluster{Info: info, Config: cfg, Kube: kube, Metrics: mc, Karpenter: kc}, nil
}

// RefreshIfStale refreshes when the last refresh is older than maxAge.
func (r *Registry) RefreshIfStale(ctx context.Context, maxAge time.Duration) {
	r.mu.RLock()
	stale := time.Since(r.refreshedAt) > maxAge
	r.mu.RUnlock()
	if stale {
		if err := r.Refresh(ctx); err != nil {
			r.log.Warn("cluster registry refresh failed", zap.Error(err))
		}
	}
}

// Get returns a cluster by id. "host" always resolves to the host cluster.
func (r *Registry) Get(id string) (*Cluster, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if id == "host" {
		for _, c := range r.clusters {
			if c.IsHost {
				return c, true
			}
		}
	}
	c, ok := r.clusters[id]
	return c, ok
}

// List returns all clusters, host first, then by name.
func (r *Registry) List() []*Cluster {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := make([]*Cluster, 0, len(r.clusters))
	for _, c := range r.clusters {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].IsHost != out[j].IsHost {
			return out[i].IsHost
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// hostInfo: the registry row whose fingerprint is ours (failing that, the
// row marked is_host), else "host-<uid prefix>" until it's registered. The
// provider and region discovered from the nodes fill any the row lacks.
func (r *Registry) hostInfo(ctx context.Context, rows []registered) Info {
	if r.hostUID == "" {
		uid, p, rg, err := inspectHost(ctx, r.hostCore)
		if err != nil {
			r.log.Warn("inspecting the host cluster failed", zap.Error(err))
		}
		r.hostUID, r.hostProv, r.hostRegion = uid, p, rg
	}
	fill := func(c registered) Info {
		info := Info{ID: c.ID, Name: c.Name, Provider: normalizeProvider(c.Provider), Region: c.Region, IsHost: true, IsTKS: true}
		if info.Provider == "" {
			info.Provider = r.hostProv
		}
		if info.Region == "" {
			info.Region = r.hostRegion
		}
		return info
	}
	var byFlag *registered
	for i := range rows {
		if r.hostUID != "" && rows[i].ClusterUID == r.hostUID {
			return fill(rows[i])
		}
		if rows[i].IsHost {
			byFlag = &rows[i]
		}
	}
	if byFlag != nil {
		return fill(*byFlag)
	}
	id := "host"
	if len(r.hostUID) >= 8 {
		id = "host-" + r.hostUID[:8]
	}
	return Info{ID: id, Name: "Host Cluster", Provider: r.hostProv, Region: r.hostRegion, IsHost: true, IsTKS: true}
}

// normalizeProvider maps kubeopera-api's provider strings onto aws/gcp/azure.
func normalizeProvider(p string) string {
	switch strings.ToLower(strings.TrimSpace(p)) {
	case "aws", "eks", "amazon":
		return "aws"
	case "gcp", "gke", "google":
		return "gcp"
	case "azure", "aks":
		return "azure"
	default:
		return strings.ToLower(strings.TrimSpace(p))
	}
}

// inspectHost: the kube-system namespace UID, plus provider/region from the
// nodes' ProviderIDs (aws:///eu-north-1a/i-..., azure:///subscriptions/...,
// gce://project/zone/name).
func inspectHost(ctx context.Context, core kubernetes.Interface) (uid, provider, region string, err error) {
	ns, err := core.CoreV1().Namespaces().Get(ctx, "kube-system", metav1.GetOptions{})
	if err != nil {
		return "", "", "", err
	}
	uid = string(ns.UID)
	nodes, err := core.CoreV1().Nodes().List(ctx, metav1.ListOptions{Limit: 20})
	if err != nil {
		return uid, "", "", nil
	}
	for _, n := range nodes.Items {
		id := n.Spec.ProviderID
		switch {
		case strings.HasPrefix(id, "aws://"):
			parts := strings.Split(strings.TrimPrefix(strings.TrimPrefix(id, "aws://"), "/"), "/")
			if len(parts) > 0 && parts[0] != "" {
				return uid, "aws", strings.TrimRight(parts[0], "abcdefghijklmnopqrstuvwxyz"), nil
			}
		case strings.HasPrefix(id, "azure://"):
			return uid, "azure", n.Labels["topology.kubernetes.io/region"], nil
		case strings.HasPrefix(id, "gce://"):
			return uid, "gcp", n.Labels["topology.kubernetes.io/region"], nil
		}
	}
	return uid, "", "", nil
}

func (r *Registry) listRegistered(ctx context.Context) ([]registered, error) {
	if r.apiURL == "" || r.apiKey == "" {
		return nil, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.apiURL+"/internal/v1/clusters", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-Api-Key", r.apiKey)
	resp, err := r.httpc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kubeopera-api unreachable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return nil, fmt.Errorf("kubeopera-api returned %d: %s", resp.StatusCode, strings.TrimSpace(string(msg)))
	}
	var body struct {
		Clusters []registered `json:"clusters"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("decoding clusters: %w", err)
	}
	return body.Clusters, nil
}

// readKubeconfig reads a registered cluster's kubeconfig Secret (written by
// kubeopera-api / host-cluster-controller).
func (r *Registry) readKubeconfig(ctx context.Context, name string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	sec, err := r.hostCore.CoreV1().Secrets(r.secretNS).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, err
	}
	for _, k := range []string{"kubeconfig", "value", "config"} {
		if v := sec.Data[k]; len(v) > 0 {
			return v, nil
		}
	}
	return nil, fmt.Errorf("secret %s/%s has no kubeconfig key", r.secretNS, name)
}
