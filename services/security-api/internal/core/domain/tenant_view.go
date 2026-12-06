package domain

import "time"

// Security posture is scanned per host cluster, and every tenant's
// environments run as namespaces on that one cluster. A report therefore
// holds every tenant's namespace-level detail. A tenant may only see the
// entries for namespaces they own, so these views keep the per-namespace
// lists for one namespace and drop the cluster-wide aggregates (scores,
// counts, the narrative top risks), which describe the whole platform and
// can't be honestly re-derived for one namespace from sampled "top N" lists.

// TenantSecurityView is the dashboard summary as one tenant namespace may
// see it.
type TenantSecurityView struct {
	ClusterID             string                 `json:"cluster_id"`
	LastUpdated           time.Time              `json:"last_updated"`
	Namespace             string                 `json:"namespace"`
	VulnerableNamespaces  []NamespaceVulns       `json:"vulnerable_namespaces"`
	VulnerabilityFindings []VulnerabilityFinding `json:"vulnerability_findings"`
	FailingPolicies       []PolicyFailure        `json:"failing_policies"`
	RecentAlerts          []RuntimeAlert         `json:"recent_alerts"`
	RiskyBindings         []RiskyBinding         `json:"risky_bindings"`
	PrivilegedRoles       []PrivilegedRole       `json:"privileged_roles"`
	WorkloadRiskHeatmap   []WorkloadRisk         `json:"workload_risk_heatmap"`
	StaleSecrets          []SecretInfo           `json:"stale_secrets"`
	// HasNetworkPolicyGap says whether this namespace is among those without
	// a network policy. The raw list names every tenant's namespaces, so it
	// is never returned.
	HasNetworkPolicyGap bool `json:"has_network_policy_gap"`
}

// TenantTrendPoint is one posture snapshot as one tenant namespace may see
// it: its own critical and high vulnerability counts, plus the cluster's
// compliance percent (compliance carries no namespace anywhere in the
// schema, so it is shown as the general trend, not the tenant's own).
type TenantTrendPoint struct {
	Timestamp         time.Time `json:"timestamp"`
	CriticalCount     int       `json:"critical_count"`
	HighCount         int       `json:"high_count"`
	CompliancePercent float64   `json:"compliance_percent"`
}

// SummaryForNamespace reduces a dashboard summary to what namespace's owner
// may see.
func SummaryForNamespace(s *DashboardSummary, namespace string) *TenantSecurityView {
	v := &TenantSecurityView{Namespace: namespace}
	if s == nil {
		return v
	}
	v.ClusterID = s.ClusterID
	v.LastUpdated = s.LastUpdated
	v.VulnerableNamespaces = inNamespace(s.VulnerabilitySummary.TopAffectedNamespaces, namespace, func(x NamespaceVulns) string { return x.Namespace })
	v.VulnerabilityFindings = inNamespace(s.VulnerabilitySummary.TopFindings, namespace, func(x VulnerabilityFinding) string { return x.Namespace })
	v.FailingPolicies = inNamespace(s.ComplianceSummary.TopFailingPolicies, namespace, func(x PolicyFailure) string { return x.Namespace })
	v.RecentAlerts = inNamespace(s.RuntimeThreatsSummary.RecentAlerts, namespace, func(x RuntimeAlert) string { return x.Namespace })
	v.RiskyBindings = inNamespace(s.RBACRiskSummary.RiskyBindings, namespace, func(x RiskyBinding) string { return x.Namespace })
	v.PrivilegedRoles = inNamespace(s.RBACRiskSummary.TopPrivilegedRoles, namespace, func(x PrivilegedRole) string { return x.Namespace })
	v.WorkloadRiskHeatmap = inNamespace(s.WorkloadRiskHeatmap, namespace, func(x WorkloadRisk) string { return x.Namespace })
	v.StaleSecrets = inNamespace(s.SecretsHygieneSummary.TopStaleSecrets, namespace, func(x SecretInfo) string { return x.Namespace })
	for _, ns := range s.NetworkSecuritySummary.NamespacesWithoutPolicies {
		if ns == namespace {
			v.HasNetworkPolicyGap = true
			break
		}
	}
	return v
}

// HistoryForNamespace reduces stored snapshots to namespace's trend series.
func HistoryForNamespace(reports []*SecurityPostureReport, namespace string) []TenantTrendPoint {
	out := make([]TenantTrendPoint, 0, len(reports))
	for _, r := range reports {
		if r == nil {
			continue
		}
		p := TenantTrendPoint{Timestamp: r.Timestamp, CompliancePercent: r.Compliance.CompliancePercent}
		for _, n := range r.Vulnerabilities.TopAffectedNamespaces {
			if n.Namespace == namespace {
				p.CriticalCount, p.HighCount = n.CriticalCount, n.HighCount
				break
			}
		}
		out = append(out, p)
	}
	return out
}

func inNamespace[T any](items []T, namespace string, ns func(T) string) []T {
	out := make([]T, 0)
	for _, it := range items {
		if ns(it) == namespace {
			out = append(out, it)
		}
	}
	return out
}
