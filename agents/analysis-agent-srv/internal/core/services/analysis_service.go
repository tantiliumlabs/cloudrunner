package services

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/detector"
	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/agents/analysis-agent-srv/internal/core/ports"
)

const (
	windowSize    = 60 // rolling window size for both detectors
	zThresholdHi  = 2.5
	zThresholdCri = 3.5

	// defaultMinPublishRiskScore is the minimum computeRiskScore() value a
	// result needs before an insight is published for recommendation-agent.
	// computeRiskScore is 0 whenever there are no anomalies (each anomaly
	// contributes at least 5, for SeverityLow) and rises with anomaly count
	// and severity, so this single threshold covers both "non-zero
	// anomalies" and "notable risk score" -- the default of 5 is the lowest
	// non-zero value the score can take, i.e. "at least one real anomaly."
	defaultMinPublishRiskScore = 5.0
)

type AnalysisService struct {
	repo      ports.AnalysisRepository
	decisions ports.DecisionPublisher
	insights  ports.InsightPublisher
	// Per-cluster ensemble detectors (z-score + isolation forest)
	detectors  map[string]*detector.EnsembleDetector
	thresholds map[string]float64 // feedback-adjusted z-thresholds per metric

	// minPublishRiskScore gates step 7 of Analyze -- recommendation-agent
	// previously received an insight on every single analysis cycle
	// (~every 30s per cluster) regardless of whether anything notable was
	// found, keeping its AI advisor calling out on essentially idle
	// clusters. Only publish once RiskScore clears this bar.
	minPublishRiskScore float64
}

func NewAnalysisService(repo ports.AnalysisRepository, decisions ports.DecisionPublisher, insights ports.InsightPublisher, minPublishRiskScore float64) *AnalysisService {
	if minPublishRiskScore <= 0 {
		minPublishRiskScore = defaultMinPublishRiskScore
	}
	return &AnalysisService{
		repo:                repo,
		decisions:           decisions,
		insights:            insights,
		minPublishRiskScore: minPublishRiskScore,
		detectors:           make(map[string]*detector.EnsembleDetector),
		thresholds: map[string]float64{
			"cpu_usage_pct":    zThresholdHi,
			"memory_usage_pct": zThresholdHi,
			"failed_pod_count": zThresholdHi,
			"crash_loop_count": zThresholdCri,
			"health_score":     zThresholdHi,
		},
	}
}

// ensureDetector returns (creating if needed) the per-cluster ensemble detector.
func (s *AnalysisService) ensureDetector(clusterID string) *detector.EnsembleDetector {
	if d, ok := s.detectors[clusterID]; ok {
		return d
	}
	d := detector.NewEnsemble(windowSize)
	s.detectors[clusterID] = d
	return d
}

// Analyze processes a telemetry snapshot and produces an AnalysisResult.
// Detection uses an ensemble of Z-score (univariate) and Isolation Forest (multivariate).
func (s *AnalysisService) Analyze(ctx context.Context, clusterID string, metrics map[string]float64) (*domain.AnalysisResult, error) {
	d := s.ensureDetector(clusterID)

	// Feed the snapshot into both detectors
	vec := detector.MetricVector(metrics)
	d.Observe(vec)

	result := domain.NewAnalysisResult(clusterID)

	// 1. Ensemble anomaly detection
	score, method := d.Score()
	if score != nil {
		sev := domain.SeverityHigh
		if score.Score >= 0.85 {
			sev = domain.SeverityCritical
		} else if score.Score < 0.65 {
			sev = domain.SeverityMedium
		}

		// Emit one anomaly per triggered feature so downstream decisions stay per-metric
		triggeredMetrics := score.Features
		if len(triggeredMetrics) == 0 {
			triggeredMetrics = []string{score.Reason}
		}
		currentVal := metrics[score.Reason]
		result.Anomalies = append(result.Anomalies, domain.Anomaly{
			Metric:   score.Reason,
			Value:    currentVal,
			Baseline: 0, // isolation forest doesn't have a single baseline
			ZScore:   score.Score,
			Severity: sev,
			Message: fmt.Sprintf("[%s] anomaly in %s (score=%.2f, features=%v)",
				method, score.Reason, score.Score, triggeredMetrics),
		})
	}

	// 2. Compute health and risk scores
	result.HealthScore = metrics["health_score"]
	result.RiskScore = computeRiskScore(result.Anomalies)

	// 3. Generate decisions based on anomalies
	result.Decisions = s.generateDecisions(clusterID, result.Anomalies)

	// 4. Build human-readable summary
	result.Summary = buildSummary(result)

	// 5. Persist
	if err := s.repo.SaveResult(ctx, result); err != nil {
		slog.Warn("save analysis result failed", "err", err)
	}

	// 6. Publish decisions if any exist
	if len(result.Decisions) > 0 && s.decisions != nil {
		if err := s.decisions.Publish(ctx, &domain.DecisionPublishMessage{
			ResultID:  result.ID,
			ClusterID: clusterID,
			Timestamp: result.Timestamp,
			Result:    *result,
		}); err != nil {
			slog.Warn("publish decisions failed", "err", err)
		}
	}

	// 7. Publish insights for recommendation-agent only when this result is
	// actually notable -- previously fired unconditionally every cycle
	// (~30s per cluster), so recommendation-agent's AI advisor was invoked
	// continuously even on a healthy, anomaly-free cluster.
	if s.insights != nil && len(result.Anomalies) > 0 && result.RiskScore >= s.minPublishRiskScore {
		_ = s.insights.Publish(ctx, &domain.InsightPublishMessage{
			ResultID:  result.ID,
			ClusterID: clusterID,
			Timestamp: result.Timestamp,
			RiskScore: result.RiskScore,
			Anomalies: result.Anomalies,
			Summary:   result.Summary,
		})
	}

	return result, nil
}

func (s *AnalysisService) ApplyFeedback(ctx context.Context, sig *domain.FeedbackSignal) error {
	sig.ID = uuid.New().String()
	sig.ReceivedAt = time.Now().UTC()

	// Adjust Z-score thresholds based on feedback signal
	if sig.Signal == "correction" && sig.Magnitude > 0 {
		// Too many false positives — raise threshold
		if t, ok := s.thresholds[sig.Metric]; ok {
			s.thresholds[sig.Metric] = math.Min(t+0.1, 5.0)
		}
	} else if sig.Signal == "reinforcement" && sig.Magnitude > 0 {
		// Action was effective — lower threshold (be more sensitive)
		if t, ok := s.thresholds[sig.Metric]; ok {
			s.thresholds[sig.Metric] = math.Max(t-0.05, 1.5)
		}
	}
	return s.repo.SaveFeedback(ctx, sig)
}

func (s *AnalysisService) GetResults(ctx context.Context, clusterID string, limit int) ([]*domain.AnalysisResult, error) {
	return s.repo.GetResults(ctx, clusterID, limit)
}

func (s *AnalysisService) GetLatestResult(ctx context.Context, clusterID string) (*domain.AnalysisResult, error) {
	return s.repo.LatestResult(ctx, clusterID)
}

// generateDecisions builds auto-generated scale/restart/cordon decisions.
// clusterID doubles as the target namespace for tenant-scoped clusters --
// observability-agent-srv's tenant discovery keys CollectionTarget.ClusterID
// by the tenant's vCluster namespace precisely so this mapping is direct,
// with no separate cluster-id-to-namespace lookup needed here. Node-kind
// targets stay namespace-less since nodes aren't namespaced.
func (s *AnalysisService) generateDecisions(clusterID string, anomalies []domain.Anomaly) []domain.Decision {
	var decisions []domain.Decision
	for _, a := range anomalies {
		d := domain.Decision{
			ID:       uuid.New().String(),
			Severity: a.Severity,
		}
		switch {
		case strings.Contains(a.Metric, "cpu_usage") && a.Severity >= domain.SeverityHigh:
			d.Type = domain.DecisionScale
			d.Target = domain.Target{Kind: "Deployment", Namespace: clusterID}
			d.Reason = fmt.Sprintf("CPU anomaly detected: %s", a.Message)
			d.Confidence = 0.85
			// Writes are never auto-approved: action-agent queues them for a person.
			d.AutoApprove = false

		case strings.Contains(a.Metric, "crash_loop") && a.Severity >= domain.SeverityHigh:
			d.Type = domain.DecisionRestart
			d.Target = domain.Target{Kind: "Pod", Namespace: clusterID}
			d.Reason = fmt.Sprintf("CrashLoop anomaly: %s", a.Message)
			d.Confidence = 0.90
			d.AutoApprove = false

		case strings.Contains(a.Metric, "memory_usage") && a.Severity == domain.SeverityCritical:
			d.Type = domain.DecisionCordon
			d.Target = domain.Target{Kind: "Node"}
			d.Reason = fmt.Sprintf("Critical memory pressure: %s", a.Message)
			d.Confidence = 0.80
			d.AutoApprove = false

		default:
			d.Type = domain.DecisionNotify
			d.Reason = a.Message
			d.Confidence = 0.95
			d.AutoApprove = true
		}
		decisions = append(decisions, d)
	}
	return decisions
}

func computeRiskScore(anomalies []domain.Anomaly) float64 {
	score := 0.0
	for _, a := range anomalies {
		switch a.Severity {
		case domain.SeverityLow:
			score += 5
		case domain.SeverityMedium:
			score += 15
		case domain.SeverityHigh:
			score += 30
		case domain.SeverityCritical:
			score += 50
		}
	}
	return math.Min(score, 100)
}

func buildSummary(r *domain.AnalysisResult) string {
	if len(r.Anomalies) == 0 {
		return fmt.Sprintf("Cluster operating normally. Health score: %.0f/100.", r.HealthScore)
	}
	critical := 0
	for _, a := range r.Anomalies {
		if a.Severity == domain.SeverityCritical {
			critical++
		}
	}
	return fmt.Sprintf("Detected %d anomalies (%d critical). Risk score: %.0f/100. Health: %.0f/100.",
		len(r.Anomalies), critical, r.RiskScore, r.HealthScore)
}
