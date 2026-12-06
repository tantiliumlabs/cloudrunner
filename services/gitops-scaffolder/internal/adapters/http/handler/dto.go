package handler

type ErrorResponse struct {
	Error string `json:"error"`
}

// StartScaffoldRequest is what host-cluster-controller (via its own
// internal/scaffolder/client.go, Phase 17 Stage 4) sends to begin
// generating a HostCluster's GitOps tree.
type StartScaffoldRequest struct {
	ClusterID                 string `json:"cluster_id"`
	Slug                      string `json:"slug"`
	Domain                    string `json:"domain"`
	Region                    string `json:"region"`
	TargetKubeconfigSecretRef string `json:"target_kubeconfig_secret_ref"`
	GitRepoURL                string `json:"git_repo_url,omitempty"`
	GitCredentialSecretRef    string `json:"git_credential_secret_ref,omitempty"`
	GitBranch                 string `json:"git_branch,omitempty"`
	RegistryPullSecretRef     string `json:"registry_pull_secret_ref,omitempty"`
}
