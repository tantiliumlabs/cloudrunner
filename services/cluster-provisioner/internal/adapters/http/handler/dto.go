package handler

type ErrorResponse struct {
	Error string `json:"error"`
}

// StartProvisionRequest is what host-cluster-controller (via
// kubeopera-api's cluster_handler.go, Tier 2.3) sends to begin
// provisioning a fresh HostCluster's base infrastructure.
type StartProvisionRequest struct {
	ClusterID            string `json:"cluster_id"`
	Topology             string `json:"topology"` // "vanilla_kubeadm" | "eks"
	Provider             string `json:"provider"`
	Region               string `json:"region"`
	NodeCount            int    `json:"node_count"`
	InstanceType         string `json:"instance_type"`
	KubernetesVersion    string `json:"kubernetes_version"`
	CredentialID         string `json:"credential_id"`
	TerraformEnvironment string `json:"terraform_environment"`
	// ControlPlaneCount is vanilla_kubeadm-only (EKS manages its own control
	// plane). Omitted/0 defaults to 1 everywhere downstream -- see
	// RenderTerraformEnvironment's own doc comment.
	ControlPlaneCount int `json:"control_plane_count,omitempty"`
}
