package domain

import "time"

// DashboardSummary provides a comprehensive view for the security dashboard.
// This matches the kubeopera dashboard JSON contract.
type DashboardSummary struct {
	ClusterID              string                 `json:"cluster_id"`
	LastUpdated            time.Time              `json:"last_updated"`
	OverallScore           float64                `json:"overall_score"`
	ScoreTrend7Days        float64                `json:"score_trend_7_days"`
	ScoreTrend30Days       float64                `json:"score_trend_30_days"`
	VulnerabilitySummary   VulnerabilitySummary   `json:"vulnerability_summary"`
	ComplianceSummary      ComplianceSummary      `json:"compliance_summary"`
	RuntimeThreatsSummary  RuntimeThreatsSummary  `json:"runtime_threats_summary"`
	RBACRiskSummary        RBACRiskSummary        `json:"rbac_risk_summary"`
	NetworkSecuritySummary NetworkSecuritySummary `json:"network_security_summary"`
	ConfigDriftSummary     ConfigDriftSummary     `json:"config_drift_summary"`
	SecretsHygieneSummary  SecretsHygieneSummary  `json:"secrets_hygiene_summary"`
	SupplyChainSummary     SupplyChainSummary     `json:"supply_chain_summary"`
	WorkloadRiskHeatmap    []WorkloadRisk         `json:"workload_risk_heatmap"`
	TopRisks               []RiskItem             `json:"top_risks"`
	RecommendedActions     []RecommendedAction    `json:"recommended_actions"`
}

type ScoreTrendPoint struct {
	Timestamp time.Time `json:"timestamp"`
	Score     float64   `json:"score"`
}

type PostureTrend struct {
	ClusterID      string           `json:"cluster_id"`
	StartDate      time.Time        `json:"start_date"`
	EndDate        time.Time        `json:"end_date"`
	DataPoints     []TrendDataPoint `json:"data_points"`
	AverageScore   float64          `json:"average_score"`
	MinScore       float64          `json:"min_score"`
	MaxScore       float64          `json:"max_score"`
	TrendDirection string           `json:"trend_direction"`
}

type TrendDataPoint struct {
	Timestamp             time.Time `json:"timestamp"`
	OverallScore          float64   `json:"overall_score"`
	VulnerabilityCritical int       `json:"vulnerability_critical"`
	VulnerabilityHigh     int       `json:"vulnerability_high"`
	CompliancePercent     float64   `json:"compliance_percent"`
	RuntimeAlerts         int       `json:"runtime_alerts"`
	CISScore              float64   `json:"cis_score"`
}

type RiskItem struct {
	Category    string `json:"category"`
	Description string `json:"description"`
	Severity    string `json:"severity"`
	Impact      string `json:"impact"`
	Count       int    `json:"count"`
}

type RecommendedAction struct {
	Priority        int    `json:"priority"`
	Category        string `json:"category"`
	Action          string `json:"action"`
	Description     string `json:"description"`
	EstimatedImpact string `json:"estimated_impact"`
}

// Optional richer analytics payloads (not required for basic dashboard rendering)

type VulnerabilityAnalytics struct {
	CurrentSummary      VulnerabilitySummary      `json:"current_summary"`
	TrendData           []VulnerabilityTrendPoint `json:"trend_data"`
	TopAffectedImages   []AffectedImage           `json:"top_affected_images"`
	NamespaceBreakdown  []NamespaceVulns          `json:"namespace_breakdown"`
	RemediationPriority []RemediationItem         `json:"remediation_priority"`
}

type VulnerabilityTrendPoint struct {
	Date     time.Time `json:"date"`
	Critical int       `json:"critical"`
	High     int       `json:"high"`
	Medium   int       `json:"medium"`
	Low      int       `json:"low"`
}

type RemediationItem struct {
	ImageName      string `json:"image_name"`
	Critical       int    `json:"critical"`
	High           int    `json:"high"`
	Priority       string `json:"priority"`
	Recommendation string `json:"recommendation"`
}

type ComplianceAnalytics struct {
	CurrentSummary  ComplianceSummary      `json:"current_summary"`
	TrendData       []ComplianceTrendPoint `json:"trend_data"`
	PolicyBreakdown map[string]int         `json:"policy_breakdown"`
	TopFailures     []PolicyFailure        `json:"top_failures"`
}

type ComplianceTrendPoint struct {
	Date              time.Time `json:"date"`
	CompliancePercent float64   `json:"compliance_percent"`
	PassingWorkloads  int       `json:"passing_workloads"`
	FailingWorkloads  int       `json:"failing_workloads"`
}
