package services

import (
	"context"
	"sort"
	"strings"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/ports"
)

type SecurityService struct {
	repository ports.SecurityRepository
}

func NewSecurityService(repo ports.SecurityRepository) *SecurityService {
	return &SecurityService{repository: repo}
}

func (s *SecurityService) GetLatest(ctx context.Context, clusterID string) (*domain.SecurityPostureReport, error) {
	return s.repository.GetLatestReport(ctx, clusterID)
}

func (s *SecurityService) GetHistorical(ctx context.Context, clusterID string, start, end time.Time, limit int) ([]*domain.SecurityPostureReport, error) {
	return s.repository.GetHistoricalReports(ctx, clusterID, start, end, limit)
}

func (s *SecurityService) GetTrend(ctx context.Context, clusterID string, start, end time.Time) ([]domain.ScoreTrendPoint, error) {
	return s.repository.GetTrendPoints(ctx, clusterID, start, end)
}

func (s *SecurityService) GetSummary(ctx context.Context, clusterID string) (*domain.DashboardSummary, error) {
	report, err := s.repository.GetLatestReport(ctx, clusterID)
	if err != nil {
		return nil, err
	}

	trend7d, err := s.repository.GetTrendPoints(ctx, clusterID, time.Now().UTC().Add(-7*24*time.Hour), time.Now().UTC())
	if err != nil {
		return nil, err
	}
	trend30d, err := s.repository.GetTrendPoints(ctx, clusterID, time.Now().UTC().Add(-30*24*time.Hour), time.Now().UTC())
	if err != nil {
		return nil, err
	}

	scoreTrend7d := trendDelta(trend7d)
	scoreTrend30d := trendDelta(trend30d)

	topRisks := deriveTopRisks(report)
	recommendedActions := deriveRecommendedActions(report)

	vulnSummary := normalizeVulnerabilitySummary(report.Vulnerabilities)
	complianceSummary := normalizeComplianceSummary(report.Compliance)
	runtimeSummary := normalizeRuntimeThreatsSummary(report.RuntimeThreats)

	return &domain.DashboardSummary{
		ClusterID:              report.ClusterID,
		LastUpdated:            report.Timestamp,
		OverallScore:           report.OverallScore,
		ScoreTrend7Days:        scoreTrend7d,
		ScoreTrend30Days:       scoreTrend30d,
		VulnerabilitySummary:   vulnSummary,
		ComplianceSummary:      complianceSummary,
		RuntimeThreatsSummary:  runtimeSummary,
		RBACRiskSummary:        report.RBACRisks,
		NetworkSecuritySummary: report.NetworkSecurity,
		ConfigDriftSummary:     report.ConfigurationDrift,
		SecretsHygieneSummary:  report.SecretsHygiene,
		SupplyChainSummary:     report.SupplyChain,
		WorkloadRiskHeatmap:    report.WorkloadRiskHeatmap,
		TopRisks:               topRisks,
		RecommendedActions:     recommendedActions,
	}, nil
}

func (s *SecurityService) GetVulnerabilityAnalytics(ctx context.Context, clusterID string) (*domain.VulnerabilitySummary, error) {
	report, err := s.repository.GetLatestReport(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	summary := normalizeVulnerabilitySummary(report.Vulnerabilities)
	return &summary, nil
}

func (s *SecurityService) GetComplianceAnalytics(ctx context.Context, clusterID string) (*domain.ComplianceSummary, error) {
	report, err := s.repository.GetLatestReport(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	summary := normalizeComplianceSummary(report.Compliance)
	return &summary, nil
}

func (s *SecurityService) GetRBACAnalytics(ctx context.Context, clusterID string) (*domain.RBACRiskSummary, error) {
	report, err := s.repository.GetLatestReport(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	return &report.RBACRisks, nil
}

func normalizeVulnerabilitySummary(summary domain.VulnerabilitySummary) domain.VulnerabilitySummary {
	out := summary

	// vulnerabilities.topImages: group by image + critical/high totals; sort by total desc; keep top 10
	sort.Slice(out.TopAffectedImages, func(i, j int) bool {
		totalI := out.TopAffectedImages[i].CriticalCount + out.TopAffectedImages[i].HighCount
		totalJ := out.TopAffectedImages[j].CriticalCount + out.TopAffectedImages[j].HighCount
		if totalI != totalJ {
			return totalI > totalJ
		}
		return out.TopAffectedImages[i].ImageName < out.TopAffectedImages[j].ImageName
	})
	if len(out.TopAffectedImages) > 10 {
		out.TopAffectedImages = out.TopAffectedImages[:10]
	}

	// vulnerabilities.topAffectedNamespaces: namespace-level critical/high totals; sort by total desc; keep top 10
	sort.Slice(out.TopAffectedNamespaces, func(i, j int) bool {
		totalI := out.TopAffectedNamespaces[i].CriticalCount + out.TopAffectedNamespaces[i].HighCount
		totalJ := out.TopAffectedNamespaces[j].CriticalCount + out.TopAffectedNamespaces[j].HighCount
		if totalI != totalJ {
			return totalI > totalJ
		}
		return out.TopAffectedNamespaces[i].Namespace < out.TopAffectedNamespaces[j].Namespace
	})
	if len(out.TopAffectedNamespaces) > 10 {
		out.TopAffectedNamespaces = out.TopAffectedNamespaces[:10]
	}

	return out
}

func normalizeComplianceSummary(summary domain.ComplianceSummary) domain.ComplianceSummary {
	out := summary

	severityRank := map[string]int{"critical": 4, "high": 3, "medium": 2, "low": 1}
	sort.Slice(out.TopFailingPolicies, func(i, j int) bool {
		if out.TopFailingPolicies[i].FailureCount != out.TopFailingPolicies[j].FailureCount {
			return out.TopFailingPolicies[i].FailureCount > out.TopFailingPolicies[j].FailureCount
		}
		si := severityRank[strings.ToLower(out.TopFailingPolicies[i].Severity)]
		sj := severityRank[strings.ToLower(out.TopFailingPolicies[j].Severity)]
		if si != sj {
			return si > sj
		}
		if out.TopFailingPolicies[i].Namespace != out.TopFailingPolicies[j].Namespace {
			return out.TopFailingPolicies[i].Namespace < out.TopFailingPolicies[j].Namespace
		}
		return out.TopFailingPolicies[i].PolicyName < out.TopFailingPolicies[j].PolicyName
	})
	if len(out.TopFailingPolicies) > 10 {
		out.TopFailingPolicies = out.TopFailingPolicies[:10]
	}

	return out
}

func normalizeRuntimeThreatsSummary(summary domain.RuntimeThreatsSummary) domain.RuntimeThreatsSummary {
	out := summary

	// runtime.recentAlerts: newest first; keep last 50
	sort.Slice(out.RecentAlerts, func(i, j int) bool {
		return out.RecentAlerts[i].Timestamp.After(out.RecentAlerts[j].Timestamp)
	})
	if len(out.RecentAlerts) > 50 {
		out.RecentAlerts = out.RecentAlerts[:50]
	}

	// runtime.alerts24h: sliding window (computed at query time)
	now := time.Now().UTC()
	alerts24h := 0
	for _, a := range out.RecentAlerts {
		if now.Sub(a.Timestamp) < 24*time.Hour {
			alerts24h++
		}
	}
	out.Alerts24h = alerts24h

	// runtime.mitreTactics: derive from alert tags (computed at query time)
	mitre := make(map[string]int)
	for _, a := range out.RecentAlerts {
		for _, tag := range a.Tags {
			if strings.HasPrefix(tag, "mitre_") && len(tag) > 6 {
				mitre[tag[6:]]++
				continue
			}
			if strings.HasPrefix(tag, "MITRE_ATT&CK_") || strings.HasPrefix(tag, "MITRE_ATT&CK") {
				mitre[tag]++
				continue
			}
		}
	}
	out.MITRETactics = mitre

	return out
}

func (s *SecurityService) GetRecommendations(ctx context.Context, clusterID string) ([]domain.RecommendedAction, error) {
	report, err := s.repository.GetLatestReport(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	return deriveRecommendedActions(report), nil
}

func (s *SecurityService) CalculateRiskPriorities(ctx context.Context, clusterID string) ([]domain.RiskItem, error) {
	report, err := s.repository.GetLatestReport(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	return deriveTopRisks(report), nil
}

func trendDelta(points []domain.ScoreTrendPoint) float64 {
	if len(points) < 2 {
		return 0
	}
	sort.Slice(points, func(i, j int) bool {
		return points[i].Timestamp.Before(points[j].Timestamp)
	})
	return points[len(points)-1].Score - points[0].Score
}

func deriveTopRisks(report *domain.SecurityPostureReport) []domain.RiskItem {
	risks := make([]domain.RiskItem, 0, 6)

	if report.Vulnerabilities.CriticalCount > 0 {
		risks = append(risks, domain.RiskItem{
			Category:    "vulnerabilities",
			Description: "Critical vulnerabilities detected in workloads",
			Severity:    "critical",
			Impact:      "Immediate exploitation risk",
			Count:       report.Vulnerabilities.CriticalCount,
		})
	}
	if report.Vulnerabilities.HighCount > 0 {
		risks = append(risks, domain.RiskItem{
			Category:    "vulnerabilities",
			Description: "High severity vulnerabilities detected in workloads",
			Severity:    "high",
			Impact:      "Elevated exploitation risk",
			Count:       report.Vulnerabilities.HighCount,
		})
	}
	if report.Compliance.FailingWorkloads > 0 {
		risks = append(risks, domain.RiskItem{
			Category:    "compliance",
			Description: "Policy compliance failures detected",
			Severity:    "high",
			Impact:      "Increased misconfiguration and policy-violation risk",
			Count:       report.Compliance.FailingWorkloads,
		})
	}
	if report.RuntimeThreats.Alerts24h > 0 {
		risks = append(risks, domain.RiskItem{
			Category:    "runtime",
			Description: "Runtime threat alerts detected in the last 24 hours",
			Severity:    "high",
			Impact:      "Potential active compromise or suspicious behavior",
			Count:       report.RuntimeThreats.Alerts24h,
		})
	}
	if report.RBACRisks.PrivilegedRoleCount > 0 {
		risks = append(risks, domain.RiskItem{
			Category:    "rbac",
			Description: "Privileged roles detected",
			Severity:    "medium",
			Impact:      "Broader blast radius on credential compromise",
			Count:       report.RBACRisks.PrivilegedRoleCount,
		})
	}

	sort.SliceStable(risks, func(i, j int) bool {
		if risks[i].Severity != risks[j].Severity {
			return severityRank(risks[i].Severity) < severityRank(risks[j].Severity)
		}
		return risks[i].Count > risks[j].Count
	})
	if len(risks) > 10 {
		return risks[:10]
	}
	return risks
}

func deriveRecommendedActions(report *domain.SecurityPostureReport) []domain.RecommendedAction {
	actions := make([]domain.RecommendedAction, 0, 6)
	priority := 1

	if report.Vulnerabilities.CriticalCount > 0 {
		actions = append(actions, domain.RecommendedAction{
			Priority:        priority,
			Category:        "vulnerabilities",
			Action:          "Patch critical vulnerabilities",
			Description:     "Rebuild or patch images with critical CVEs; start with top affected images.",
			EstimatedImpact: "Reduce highest-severity exploit risk",
		})
		priority++
	}
	if report.Compliance.FailingWorkloads > 0 {
		actions = append(actions, domain.RecommendedAction{
			Priority:        priority,
			Category:        "compliance",
			Action:          "Fix failing policies",
			Description:     "Resolve top failing policies and re-apply policy checks.",
			EstimatedImpact: "Improve compliance posture and reduce misconfigurations",
		})
		priority++
	}
	if report.RuntimeThreats.Alerts24h > 0 {
		actions = append(actions, domain.RecommendedAction{
			Priority:        priority,
			Category:        "runtime",
			Action:          "Triage runtime alerts",
			Description:     "Investigate recent Falco alerts and prioritize those with MITRE ATT&CK tags.",
			EstimatedImpact: "Faster detection/containment of active threats",
		})
		priority++
	}
	if report.RBACRisks.PrivilegedRoleCount > 0 {
		actions = append(actions, domain.RecommendedAction{
			Priority:        priority,
			Category:        "rbac",
			Action:          "Reduce privileged permissions",
			Description:     "Audit privileged roles and bindings; scope permissions to least privilege.",
			EstimatedImpact: "Reduce blast radius of credential compromise",
		})
	}

	return actions
}

func severityRank(sev string) int {
	switch sev {
	case "critical":
		return 0
	case "high":
		return 1
	case "medium":
		return 2
	case "low":
		return 3
	default:
		return 4
	}
}
