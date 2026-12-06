package domain

import "time"

// SecurityPostureReport represents the normalized security posture
// stored per cluster snapshot.
type SecurityPostureReport struct {
	ID                  string                 `json:"id"`
	ClusterID           string                 `json:"cluster_id"`
	Timestamp           time.Time              `json:"timestamp"`
	OverallScore        float64                `json:"overall_score"`
	Vulnerabilities     VulnerabilitySummary   `json:"vulnerabilities"`
	Compliance          ComplianceSummary      `json:"compliance"`
	RuntimeThreats      RuntimeThreatsSummary  `json:"runtime_threats"`
	RBACRisks           RBACRiskSummary        `json:"rbac_risks"`
	NetworkSecurity     NetworkSecuritySummary `json:"network_security"`
	ConfigurationDrift  ConfigDriftSummary     `json:"configuration_drift"`
	SecretsHygiene      SecretsHygieneSummary  `json:"secrets_hygiene"`
	SupplyChain         SupplyChainSummary     `json:"supply_chain"`
	WorkloadRiskHeatmap []WorkloadRisk         `json:"workload_risk_heatmap"`
}

type ScoreTrendPoint struct {
	Timestamp time.Time `json:"timestamp"`
	Score     float64   `json:"score"`
}

type VulnerabilitySummary struct {
	CriticalCount         int                    `json:"critical_count"`
	HighCount             int                    `json:"high_count"`
	MediumCount           int                    `json:"medium_count"`
	LowCount              int                    `json:"low_count"`
	TopAffectedImages     []AffectedImage        `json:"top_affected_images"`
	TopAffectedNamespaces []NamespaceVulns       `json:"top_affected_namespaces"`
	TopFindings           []VulnerabilityFinding `json:"top_findings"`
}

// VulnerabilityFinding preserves per-CVE detail that mapTrivyToVulnerabilities
// previously discarded during aggregation (only severity-bucket counts
// survived). Deduped and capped at 200 (see mapTrivyToVulnerabilities) to
// bound growth on the JSONB-blob-per-snapshot storage model.
type VulnerabilityFinding struct {
	VulnerabilityID  string `json:"vulnerability_id"`
	Severity         string `json:"severity"`
	PkgName          string `json:"pkg_name"`
	InstalledVersion string `json:"installed_version"`
	FixedVersion     string `json:"fixed_version"`
	ImageName        string `json:"image_name"`
	Namespace        string `json:"namespace"`
	// Workload/WorkloadKind are empty unless the source VulnerabilityReport
	// CRD carried trivy-operator's resource-owner labels -- see
	// TrivyReport.Workload in security-cron's trivy_scanner.go.
	Workload     string `json:"workload,omitempty"`
	WorkloadKind string `json:"workload_kind,omitempty"`
}

type AffectedImage struct {
	ImageName     string `json:"image_name"`
	CriticalCount int    `json:"critical_count"`
	HighCount     int    `json:"high_count"`
}

type NamespaceVulns struct {
	Namespace     string `json:"namespace"`
	CriticalCount int    `json:"critical_count"`
	HighCount     int    `json:"high_count"`
}

type ComplianceSummary struct {
	TotalWorkloads     int             `json:"total_workloads"`
	PassingWorkloads   int             `json:"passing_workloads"`
	FailingWorkloads   int             `json:"failing_workloads"`
	CompliancePercent  float64         `json:"compliance_percent"`
	TopFailingPolicies []PolicyFailure `json:"top_failing_policies"`
}

type PolicyFailure struct {
	PolicyName   string `json:"policy_name"`
	FailureCount int    `json:"failure_count"`
	Severity     string `json:"severity"`
	Namespace    string `json:"namespace"`
	// Message is the Kyverno rule's own failure message (from the
	// highest-severity result seen for this policy/namespace) -- real
	// remediation-relevant text, previously computed by Kyverno but
	// discarded during aggregation.
	Message string `json:"message,omitempty"`
}

type RuntimeThreatsSummary struct {
	Alerts24h    int            `json:"alerts_24h"`
	RecentAlerts []RuntimeAlert `json:"recent_alerts"`
	MITRETactics map[string]int `json:"mitre_tactics"`
}

type RuntimeAlert struct {
	Rule      string    `json:"rule"`
	Priority  string    `json:"priority"`
	Timestamp time.Time `json:"timestamp"`
	Namespace string    `json:"namespace"`
	PodName   string    `json:"pod_name"`
	Output    string    `json:"output"`
	Tags      []string  `json:"tags"`
}

type RBACRiskSummary struct {
	PrivilegedRoleCount  int              `json:"privileged_role_count"`
	StaleServiceAccounts int              `json:"stale_service_accounts"`
	RiskyBindings        []RiskyBinding   `json:"risky_bindings"`
	TopPrivilegedRoles   []PrivilegedRole `json:"top_privileged_roles"`
}

type RiskyBinding struct {
	Name        string   `json:"name"`
	Namespace   string   `json:"namespace"`
	RoleName    string   `json:"role_name"`
	Subjects    []string `json:"subjects"`
	RiskScore   float64  `json:"risk_score"`
	RiskReasons []string `json:"risk_reasons"`
}

type PrivilegedRole struct {
	Name        string   `json:"name"`
	Namespace   string   `json:"namespace"`
	Permissions []string `json:"permissions"`
	RiskLevel   string   `json:"risk_level"`
}

type NetworkSecuritySummary struct {
	BlockedConnections24h     int           `json:"blocked_connections_24h"`
	AllowedConnections24h     int           `json:"allowed_connections_24h"`
	NamespacesWithoutPolicies []string      `json:"namespaces_without_policies"`
	TopBlockedFlows           []NetworkFlow `json:"top_blocked_flows"`
}

type NetworkFlow struct {
	SourceNamespace      string `json:"source_namespace"`
	SourcePod            string `json:"source_pod"`
	DestinationNamespace string `json:"destination_namespace"`
	DestinationPod       string `json:"destination_pod"`
	Port                 int    `json:"port"`
	Protocol             string `json:"protocol"`
	Verdict              string `json:"verdict"`
	Count                int    `json:"count"`
}

type ConfigDriftSummary struct {
	CISScore           float64         `json:"cis_score"`
	TotalChecks        int             `json:"total_checks"`
	PassedChecks       int             `json:"passed_checks"`
	FailedChecks       int             `json:"failed_checks"`
	TopFailingChecks   []CISCheck      `json:"top_failing_checks"`
	KubeletHardening   HardeningStatus `json:"kubelet_hardening"`
	APIServerHardening HardeningStatus `json:"apiserver_hardening"`
}

type CISCheck struct {
	CheckID     string `json:"check_id"`
	Description string `json:"description"`
	Status      string `json:"status"`
	Severity    string `json:"severity"`
	Remediation string `json:"remediation"`
}

type HardeningStatus struct {
	Enabled         bool     `json:"enabled"`
	MissingSettings []string `json:"missing_settings"`
	ComplianceScore float64  `json:"compliance_score"`
}

type SecretsHygieneSummary struct {
	UnmanagedSecrets    int          `json:"unmanaged_secrets"`
	SecretsExpiringSoon int          `json:"secrets_expiring_soon"`
	StaleSecrets        int          `json:"stale_secrets"`
	AverageRotationAge  float64      `json:"average_rotation_age_days"`
	TopStaleSecrets     []SecretInfo `json:"top_stale_secrets"`
}

type SecretInfo struct {
	Name        string    `json:"name"`
	Namespace   string    `json:"namespace"`
	CreatedAt   time.Time `json:"created_at"`
	LastRotated time.Time `json:"last_rotated"`
	AgeDays     int       `json:"age_days"`
	IsManaged   bool      `json:"is_managed"`
	IsUsed      bool      `json:"is_used"`
}

type SupplyChainSummary struct {
	TotalImages int `json:"total_images"`
	// SigningCheckConfigured=false means signature verification wasn't run
	// at all (no cosign policy configured) -- SignedImagesPercent/
	// UnsignedImages are meaningless in that state, not "0% signed".
	SigningCheckConfigured bool           `json:"signing_check_configured"`
	SignedImagesPercent    float64        `json:"signed_images_percent"`
	SBOMCoveragePercent    float64        `json:"sbom_coverage_percent"`
	UnsignedImages         []string       `json:"unsigned_images"`
	ImagesWithoutSBOM      []string       `json:"images_without_sbom"`
	ProvenanceStatus       ProvenanceInfo `json:"provenance_status"`
}

type ProvenanceInfo struct {
	ImagesWithProvenance    int      `json:"images_with_provenance"`
	TotalImages             int      `json:"total_images"`
	ImagesWithoutProvenance []string `json:"images_without_provenance"`
}

type WorkloadRisk struct {
	Namespace          string  `json:"namespace"`
	WorkloadName       string  `json:"workload_name"`
	WorkloadType       string  `json:"workload_type"`
	VulnerabilityScore float64 `json:"vulnerability_score"`
	ExposureScore      float64 `json:"exposure_score"`
	OverallRiskScore   float64 `json:"overall_risk_score"`
	RiskLevel          string  `json:"risk_level"`
}

// Source-specific input models

type TrivyReport struct {
	ArtifactName string `json:"artifact_name"`
	Namespace    string `json:"namespace,omitempty"`
	// Workload/WorkloadKind identify the owning resource (e.g. Deployment
	// "api-gateway") from the VulnerabilityReport CRD's
	// trivy-operator.resource.{name,kind} labels, when present -- the only
	// per-workload-granular signal available for the risk heatmap
	// (RBAC/network exposure is namespace-level at best).
	Workload        string               `json:"workload,omitempty"`
	WorkloadKind    string               `json:"workload_kind,omitempty"`
	Vulnerabilities []TrivyVulnerability `json:"vulnerabilities"`
}

type TrivyVulnerability struct {
	VulnerabilityID  string `json:"vulnerability_id"`
	Severity         string `json:"severity"`
	PkgName          string `json:"pkg_name"`
	InstalledVersion string `json:"installed_version"`
	FixedVersion     string `json:"fixed_version"`
}

type KyvernoReport struct {
	Namespace string         `json:"namespace"`
	Results   []PolicyResult `json:"results"`
}

type PolicyResult struct {
	Policy   string `json:"policy"`
	Rule     string `json:"rule"`
	Result   string `json:"result"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
}

type FalcoEvent struct {
	Rule         string            `json:"rule"`
	Priority     string            `json:"priority"`
	Output       string            `json:"output"`
	Time         time.Time         `json:"time"`
	OutputFields map[string]string `json:"output_fields"`
	Tags         []string          `json:"tags"`
}

type KubeBenchReport struct {
	Controls []ControlGroup `json:"controls"`
}

type ControlGroup struct {
	ID      string         `json:"id"`
	Text    string         `json:"text"`
	Results []ControlCheck `json:"results"`
}

type ControlCheck struct {
	TestNumber  string `json:"test_number"`
	TestDesc    string `json:"test_desc"`
	Status      string `json:"status"`
	Remediation string `json:"remediation"`
	Severity    string `json:"severity"`
}
