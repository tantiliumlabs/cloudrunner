package domain

import "time"

type ScanResult struct {
	Type       string                 `json:"type"`
	ClusterID  string                 `json:"cluster_id"`
	Timestamp  time.Time              `json:"timestamp"`
	Metadata   map[string]interface{} `json:"metadata"`
	Findings   map[string]interface{} `json:"findings"`
	Summary    map[string]interface{} `json:"summary"`
	RawPayload interface{}            `json:"raw_payload,omitempty"`
}

type KubeBenchReport struct {
	Controls []ControlGroup `json:"controls"`
}

type KubeAuditReport struct {
	Results []map[string]interface{} `json:"results"`
}

type RBACReport struct {
	Timestamp            time.Time                 `json:"timestamp"`
	PrivilegedRoles      []PrivilegedRoleInfo      `json:"privileged_roles"`
	RiskyBindings        []RiskyBindingInfo        `json:"risky_bindings"`
	StaleServiceAccounts []StaleServiceAccountInfo `json:"stale_service_accounts"`
}

type PrivilegedRoleInfo struct {
	Name        string   `json:"name"`
	Namespace   string   `json:"namespace"`
	Permissions []string `json:"permissions"`
	RiskLevel   string   `json:"risk_level"`
}

type RiskyBindingInfo struct {
	Name        string   `json:"name"`
	Namespace   string   `json:"namespace"`
	RoleName    string   `json:"role_name"`
	Subjects    []string `json:"subjects"`
	RiskScore   float64  `json:"risk_score"`
	RiskReasons []string `json:"risk_reasons"`
}

type StaleServiceAccountInfo struct {
	Name      string    `json:"name"`
	Namespace string    `json:"namespace"`
	AgeDays   int       `json:"age_days"`
	LastUsed  time.Time `json:"last_used"`
}

type SecretsReport struct {
	Timestamp              time.Time      `json:"timestamp"`
	UnmanagedSecrets       []SecretDetail `json:"unmanaged_secrets"`
	StaleSecrets           []SecretDetail `json:"stale_secrets"`
	SecretsExpiringSoon    []SecretDetail `json:"secrets_expiring_soon"`
	AverageRotationAgeDays float64        `json:"average_rotation_age_days"`
}

type SecretDetail struct {
	Name        string    `json:"name"`
	Namespace   string    `json:"namespace"`
	CreatedAt   time.Time `json:"created_at"`
	LastRotated time.Time `json:"last_rotated"`
	AgeDays     int       `json:"age_days"`
	IsManaged   bool      `json:"is_managed"`
	IsUsed      bool      `json:"is_used"`
}

type NetworkReport struct {
	Timestamp                 time.Time           `json:"timestamp"`
	NamespacesWithoutPolicies []string            `json:"namespaces_without_policies"`
	NetworkPolicies           []NetworkPolicyInfo `json:"network_policies"`
}

// SupplyChainReport carries both signature-verification and SBOM-coverage
// findings. SBOM coverage is always real (an SBOMReport CRD either exists
// for an image or it doesn't -- no external policy needed). Signature
// verification only runs when a verification policy (public key or
// keyless cert-identity/issuer) is actually configured via env vars --
// SigningCheckConfigured=false means "not checked", not "0% signed";
// running cosign verify with no policy would fail every image for lack of
// a policy, not because they're unsigned, which is a different fact.
type SupplyChainReport struct {
	Timestamp              time.Time `json:"timestamp"`
	TotalImages            int       `json:"total_images"`
	SigningCheckConfigured bool      `json:"signing_check_configured"`
	SignedImagesPercent    float64   `json:"signed_images_percent"`
	UnsignedImages         []string  `json:"unsigned_images"`
	SBOMCoveragePercent    float64   `json:"sbom_coverage_percent"`
	ImagesWithoutSBOM      []string  `json:"images_without_sbom"`
}

type NetworkPolicyInfo struct {
	Name         string `json:"name"`
	Namespace    string `json:"namespace"`
	PodSelector  string `json:"pod_selector"`
	IngressRules int    `json:"ingress_rules"`
	EgressRules  int    `json:"egress_rules"`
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
