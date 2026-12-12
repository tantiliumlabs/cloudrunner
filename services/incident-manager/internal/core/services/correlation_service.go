package services

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/ports"
)

// correlationKey groups related events within a time window.
type correlationKey struct {
	clusterID string
	category  domain.IncidentCategory
	namespace string
}

type windowEntry struct {
	incidentID string
	expiresAt  time.Time
}

// CorrelationService deduplicates alert storms using a 5-minute sliding window.
// Events with the same {clusterID, category, namespace} within 5 minutes are
// appended to the same incident rather than creating new ones.
type CorrelationService struct {
	incidentSvc *IncidentService
	repo        ports.Repository
	window      sync.Map // correlationKey → windowEntry
	windowDur   time.Duration
}

func NewCorrelationService(incidentSvc *IncidentService, repo ports.Repository) *CorrelationService {
	cs := &CorrelationService{
		incidentSvc: incidentSvc,
		repo:        repo,
		// k8s-monitor checks every 5 minutes, so a shorter window would open a
		// new incident on every check while one problem continues.
		windowDur: 30 * time.Minute,
	}
	go cs.sweep()
	return cs
}

// ProcessAnomaly either creates a new incident or appends to an existing one.
func (s *CorrelationService) ProcessAnomaly(ctx context.Context, clusterID, metric, namespace, resource string, severity domain.Severity) error {
	category := metricToCategory(metric)
	key := correlationKey{clusterID: clusterID, category: category, namespace: namespace}

	now := time.Now().UTC()
	if v, ok := s.window.Load(key); ok {
		entry := v.(windowEntry)
		if now.Before(entry.expiresAt) {
			// Append to existing incident.
			log.Printf("[correlation] appending to existing incident %s", entry.incidentID)
			err := s.repo.AppendEvent(ctx, &domain.IncidentEvent{
				IncidentID: entry.incidentID,
				EventType:  "correlated",
				Message:    fmt.Sprintf("Additional anomaly: metric=%s resource=%s/%s", metric, namespace, resource),
				Author:     "system",
				OccurredAt: now,
			})
			if err != nil {
				return err
			}
			// A problem that keeps firing stays one incident, however long it lasts.
			entry.expiresAt = now.Add(s.windowDur)
			s.window.Store(key, entry)
			return nil
		}
	}

	// Cluster-wide metrics, such as k8s-monitor's, have no namespace or resource.
	where := namespace
	description := fmt.Sprintf("Metric %s on resource %s/%s triggered a %s severity alert", metric, namespace, resource, severity)
	if namespace == "" {
		where = "the cluster"
		description = fmt.Sprintf("Cluster-wide metric %s triggered a %s severity alert", metric, severity)
	}

	// Create new incident.
	inc := &domain.Incident{
		ClusterID:       clusterID,
		Title:           fmt.Sprintf("%s anomaly detected in %s", metric, where),
		Description:     description,
		Severity:        severity,
		Status:          domain.StatusOpen,
		Category:        category,
		Namespace:       namespace,
		AffectedService: resource,
	}
	if err := s.incidentSvc.Create(ctx, inc); err != nil {
		return fmt.Errorf("create incident: %w", err)
	}
	s.window.Store(key, windowEntry{incidentID: inc.ID, expiresAt: now.Add(s.windowDur)})
	return nil
}

// ProcessSecurityPosture correlates a security posture snapshot into an
// incident, using the same category-scoped sliding window as ProcessAnomaly.
// security-collector publishes a full point-in-time snapshot on every scan
// cycle, not just on regressions, so this only fires when the snapshot
// itself signals a genuinely bad state (critical vulnerabilities present or
// compliance checks failing) -- otherwise every routine scan would open a
// new incident.
func (s *CorrelationService) ProcessSecurityPosture(ctx context.Context, clusterID string, criticalVulns, highVulns, failingCompliance int, score float64) error {
	if criticalVulns == 0 && failingCompliance == 0 {
		return nil
	}

	severity := domain.SeverityMedium
	if criticalVulns > 0 {
		severity = domain.SeverityCritical
	} else if highVulns > 0 || failingCompliance > 3 {
		severity = domain.SeverityHigh
	}

	key := correlationKey{clusterID: clusterID, category: domain.CategorySecurity, namespace: ""}
	now := time.Now().UTC()
	if v, ok := s.window.Load(key); ok {
		entry := v.(windowEntry)
		if now.Before(entry.expiresAt) {
			log.Printf("[correlation] appending to existing security incident %s", entry.incidentID)
			return s.repo.AppendEvent(ctx, &domain.IncidentEvent{
				IncidentID: entry.incidentID,
				EventType:  "correlated",
				Message:    fmt.Sprintf("Updated posture snapshot: score=%.0f critical_vulns=%d failing_compliance=%d", score, criticalVulns, failingCompliance),
				Author:     "system",
				OccurredAt: now,
			})
		}
	}

	inc := &domain.Incident{
		ClusterID:   clusterID,
		Title:       fmt.Sprintf("Security posture regression (score %.0f)", score),
		Description: fmt.Sprintf("Security posture snapshot found %d critical and %d high vulnerabilities, %d failing compliance checks", criticalVulns, highVulns, failingCompliance),
		Severity:    severity,
		Status:      domain.StatusOpen,
		Category:    domain.CategorySecurity,
	}
	if err := s.incidentSvc.Create(ctx, inc); err != nil {
		return fmt.Errorf("create incident: %w", err)
	}
	s.window.Store(key, windowEntry{incidentID: inc.ID, expiresAt: now.Add(s.windowDur)})
	return nil
}

// sweep runs a periodic cleanup of expired correlation window entries.
func (s *CorrelationService) sweep() {
	ticker := time.NewTicker(1 * time.Minute)
	defer ticker.Stop()
	for range ticker.C {
		now := time.Now().UTC()
		s.window.Range(func(k, v interface{}) bool {
			if v.(windowEntry).expiresAt.Before(now) {
				s.window.Delete(k)
			}
			return true
		})
	}
}

func metricToCategory(metric string) domain.IncidentCategory {
	switch metric {
	case "cpu_usage_pct", "memory_usage_pct", "apiserver_latency_ms":
		return domain.CategoryPerformance
	case "crash_loop_count", "failed_pod_count", "unstartable_pod_count", "pending_pod_count":
		return domain.CategoryPodCrash
	case "ready_node_count":
		return domain.CategoryNodeFailure
	default:
		return domain.CategoryPerformance
	}
}
