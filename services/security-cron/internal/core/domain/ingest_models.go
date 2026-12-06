package domain

import "time"

type TrivyReport struct {
	ArtifactName string `json:"artifact_name"`
	Namespace    string `json:"namespace,omitempty"`
	// Workload/WorkloadKind identify the owning resource (e.g. Deployment
	// "api-gateway") from the VulnerabilityReport CRD's
	// trivy-operator.resource.{name,kind} labels, when present -- see
	// convertVulnerabilityReport in trivy_scanner.go.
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
