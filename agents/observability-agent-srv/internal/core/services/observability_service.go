package services

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/adapters/tenants"
	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/observability-agent-srv/internal/core/ports"
)

// tenantDiscovery is the subset of tenants.Client used here, so tests can
// substitute a fake without depending on the real HTTP client.
type tenantDiscovery interface {
	Configured() bool
	DiscoverTargets(ctx context.Context) ([]tenants.TenantTarget, error)
}

type ObservabilityService struct {
	repo           ports.TelemetryRepository
	publisher      ports.TelemetryPublisher
	discovery      tenantDiscovery
	monitorURL     string
	securityURL    string
	securityAPIKey string

	mu      sync.RWMutex
	targets []ports.CollectionTarget

	client *http.Client
}

func NewObservabilityService(repo ports.TelemetryRepository, publisher ports.TelemetryPublisher, discovery tenantDiscovery) *ObservabilityService {
	return &ObservabilityService{
		repo:           repo,
		publisher:      publisher,
		discovery:      discovery,
		monitorURL:     envStr("K8S_MONITOR_BASE_URL", "http://k8s-monitor:8085"),
		securityURL:    envStr("SECURITY_API_BASE_URL", "http://security-api:8086"),
		securityAPIKey: envStr("SECURITY_API_KEY", ""),
		targets:        buildTargets(),
		client:         &http.Client{Timeout: 10 * time.Second},
	}
}

// RefreshTargets rebuilds the collection target list: the static host-cluster
// target plus one k8s-monitor target per tenant's Ready vCluster, keyed by
// namespace -- ClusterID is set to the vCluster namespace so the frontend's
// existing namespace-based tenant enforcement (tenant-namespaces.ts) applies
// unchanged, no parallel cluster-id-keyed authorization needed. Discovery
// failures leave the previous target list in place rather than clearing it.
func (s *ObservabilityService) RefreshTargets(ctx context.Context) {
	targets := buildTargets()

	if s.discovery != nil && s.discovery.Configured() {
		tenantTargets, err := s.discovery.DiscoverTargets(ctx)
		if err != nil {
			slog.Warn("tenant target discovery failed, keeping previous targets", "err", err)
			return
		}
		for _, t := range tenantTargets {
			targets = append(targets, ports.CollectionTarget{
				ClusterID: t.Namespace,
				Namespace: t.Namespace,
				BaseURL:   s.monitorURL,
				Source:    "k8s-monitor",
			})
		}
	}

	s.mu.Lock()
	s.targets = targets
	s.mu.Unlock()
}

// CollectAll scrapes all configured upstream sources and persists + publishes telemetry.
func (s *ObservabilityService) CollectAll(ctx context.Context) error {
	s.mu.RLock()
	targets := s.targets
	s.mu.RUnlock()

	for _, t := range targets {
		if err := s.collect(ctx, t); err != nil {
			slog.Warn("collection failed", "cluster", t.ClusterID, "source", t.Source, "err", err)
		}
	}
	return nil
}

func (s *ObservabilityService) collect(ctx context.Context, target ports.CollectionTarget) error {
	snap := domain.NewTelemetrySnapshot(target.ClusterID, target.Source)

	if err := s.scrapeK8sMonitor(ctx, target, snap); err != nil {
		return err
	}

	if err := s.repo.Save(ctx, snap); err != nil {
		return fmt.Errorf("save snapshot: %w", err)
	}

	msg := &domain.TelemetryPublishMessage{
		SnapshotID: snap.ID,
		ClusterID:  snap.ClusterID,
		Timestamp:  snap.Timestamp,
		Snapshot:   *snap,
	}
	if err := s.publisher.Publish(ctx, msg); err != nil {
		slog.Warn("publish telemetry failed", "err", err)
	}
	return nil
}

func (s *ObservabilityService) scrapeK8sMonitor(ctx context.Context, target ports.CollectionTarget, snap *domain.TelemetrySnapshot) error {
	if target.Namespace != "" {
		return s.scrapeK8sMonitorNamespace(ctx, target.BaseURL, target.Namespace, snap)
	}

	var health struct {
		HealthScore float64 `json:"healthScore"`
		NodeStatus  struct {
			TotalNodes int `json:"totalNodes"`
			ReadyNodes int `json:"readyNodes"`
		} `json:"nodeStatus"`
		PodStatus struct {
			TotalPods        int      `json:"totalPods"`
			FailedPods       int      `json:"failedPods"`
			CrashLoopingPods []string `json:"crashLoopingPods"`
		} `json:"podStatus"`
		ControlPlaneStatus struct {
			APIServerLatency float64 `json:"apiServerLatency"`
		} `json:"controlPlaneStatus"`
		ResourceUsage struct {
			CPU    float64 `json:"clusterCPUUsage"`
			Memory float64 `json:"clusterMemoryUsage"`
		} `json:"resourceUsage"`
	}
	if err := s.fetchJSON(ctx, target.BaseURL+"/api/health", &health); err != nil {
		return err
	}
	snap.HealthScore = health.HealthScore
	snap.CPUUsagePct = health.ResourceUsage.CPU
	snap.MemoryUsagePct = health.ResourceUsage.Memory
	snap.PodCount = health.PodStatus.TotalPods
	snap.FailedPodCount = health.PodStatus.FailedPods
	snap.CrashLoopCount = len(health.PodStatus.CrashLoopingPods)
	snap.NodeCount = health.NodeStatus.TotalNodes
	snap.ReadyNodeCount = health.NodeStatus.ReadyNodes
	snap.APIServerLatencyMs = health.ControlPlaneStatus.APIServerLatency

	// Cost and the security score are extras: without them the snapshot is
	// still worth keeping.
	var rate struct {
		Hourly float64 `json:"hourly"`
	}
	if err := s.fetchJSON(ctx, target.BaseURL+"/api/cost/run-rate", &rate); err != nil {
		slog.Warn("cost unavailable", "err", err)
	}
	snap.EstimatedCostUSDHr = rate.Hourly
	if err := s.scrapeSecurityAPI(ctx, s.securityURL, target.ClusterID, snap); err != nil {
		slog.Warn("security score unavailable", "err", err)
	}
	return nil
}

// scrapeK8sMonitorNamespace is the per-tenant counterpart, sourced from
// k8s-monitor's /api/health/namespace + /api/cost/namespace (a different
// response shape than the cluster-wide endpoints above -- no "clusters"
// array, no node counts, since a tenant's namespace has no nodes of its
// own). CPUUsagePct/MemoryUsagePct/NodeCount/ReadyNodeCount/
// APIServerLatencyMs stay zero: the namespace endpoint reports raw
// cpuMilli/memoryBytes, not a percentage of node capacity, and there's no
// capacity denominator available at namespace scope to convert one.
func (s *ObservabilityService) scrapeK8sMonitorNamespace(ctx context.Context, baseURL, namespace string, snap *domain.TelemetrySnapshot) error {
	var health struct {
		HealthScore float64 `json:"healthScore"`
		PodStatus   struct {
			TotalPods        int      `json:"totalPods"`
			FailedPods       int      `json:"failedPods"`
			CrashLoopingPods []string `json:"crashLoopingPods"`
		} `json:"podStatus"`
	}
	if err := s.fetchJSON(ctx, baseURL+"/api/health/namespace?namespace="+namespace, &health); err != nil {
		return err
	}
	snap.HealthScore = health.HealthScore
	snap.PodCount = health.PodStatus.TotalPods
	snap.FailedPodCount = health.PodStatus.FailedPods
	snap.CrashLoopCount = len(health.PodStatus.CrashLoopingPods)

	var cost struct {
		Namespaces []struct {
			TotalCost float64 `json:"TotalCost"`
		} `json:"namespaces"`
	}
	if err := s.fetchJSON(ctx, baseURL+"/api/cost/namespace?namespace="+namespace, &cost); err == nil && len(cost.Namespaces) > 0 {
		snap.EstimatedCostUSDHr = cost.Namespaces[0].TotalCost
	}
	return nil
}

func (s *ObservabilityService) scrapeSecurityAPI(ctx context.Context, baseURL, clusterID string, snap *domain.TelemetrySnapshot) error {
	var summary struct {
		OverallScore float64 `json:"overall_score"`
	}
	headers := map[string]string{}
	if s.securityAPIKey != "" {
		headers["X-API-Key"] = s.securityAPIKey
	}
	// security-api's /api/v1/posture/summary requires clusterId despite its
	// own swagger doc marking it optional -- confirmed live: a request with
	// no clusterId always 400s regardless of auth (extractValidClusterID in
	// security-api's http_handler.go).
	if err := s.fetchJSON(ctx, baseURL+"/api/v1/posture/summary?clusterId="+url.QueryEscape(clusterID), &summary, headers); err != nil {
		return err
	}
	snap.SecurityScore = summary.OverallScore
	return nil
}

func (s *ObservabilityService) fetchJSON(ctx context.Context, url string, out interface{}, headers ...map[string]string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	for _, h := range headers {
		for k, v := range h {
			req.Header.Set(k, v)
		}
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("upstream %s: status %d", url, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (s *ObservabilityService) GetLatest(ctx context.Context, clusterID string) (*domain.TelemetrySnapshot, error) {
	return s.repo.Latest(ctx, clusterID)
}

func (s *ObservabilityService) GetHistory(ctx context.Context, clusterID string, start, end time.Time, limit int) ([]*domain.TelemetrySnapshot, error) {
	return s.repo.History(ctx, clusterID, start, end, limit)
}

func (s *ObservabilityService) GetEvents(ctx context.Context, clusterID string, limit int) ([]*domain.ClusterEvent, error) {
	return s.repo.RecentEvents(ctx, clusterID, limit)
}

func (s *ObservabilityService) ClusterIDs(ctx context.Context) ([]string, error) {
	return s.repo.ClusterIDs(ctx)
}

// buildTargets is the host cluster. One target per cluster, so one snapshot
// holds everything known about it: the page shows the latest snapshot only.
func buildTargets() []ports.CollectionTarget {
	return []ports.CollectionTarget{{
		ClusterID: envStr("DEFAULT_CLUSTER_ID", "default"),
		BaseURL:   envStr("K8S_MONITOR_BASE_URL", "http://k8s-monitor:8085"),
		Source:    "k8s-monitor",
	}}
}

func envStr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
