package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=hc
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.mode`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

type HostCluster struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   HostClusterSpec   `json:"spec"`
	Status HostClusterStatus `json:"status,omitempty"`
}

// +kubebuilder:validation:Enum=connect_existing;provision_vanilla;provision_eks;connect_eks
type HostClusterMode string

const (
	HostClusterModeConnectExisting  HostClusterMode = "connect_existing"
	HostClusterModeProvisionVanilla HostClusterMode = "provision_vanilla"
	HostClusterModeProvisionEKS     HostClusterMode = "provision_eks"
	// HostClusterModeConnectEKS connects a tenant's existing EKS cluster
	// through a cross-account IAM role (spec.connectEKS); no kubeconfig is
	// ever uploaded. Only valid with purpose=workload.
	HostClusterModeConnectEKS HostClusterMode = "connect_eks"
)

// HostClusterPurpose says what a HostCluster is for.
// +kubebuilder:validation:Enum=platform;workload
type HostClusterPurpose string

const (
	// HostClusterPurposePlatform installs a whole KubeOpera platform on the
	// target (Flux, generated gitops tree, platform services, first super
	// admin). The default, and the only behaviour before purpose existed.
	HostClusterPurposePlatform HostClusterPurpose = "platform"
	// HostClusterPurposeWorkload makes the target a place to run a tenant's
	// environments: tenant-controller installs vClusters there. Nothing of
	// the platform itself is installed.
	HostClusterPurposeWorkload HostClusterPurpose = "workload"
)

// +kubebuilder:validation:XValidation:rule="self.purpose == 'workload' || (has(self.gitOpsRepoURL) && has(self.gitOpsPath) && has(self.gitCredentialsSecretRef))",message="gitOpsRepoURL, gitOpsPath and gitCredentialsSecretRef are required for purpose platform"
// +kubebuilder:validation:XValidation:rule="self.purpose != 'workload' || (has(self.tenantID) && size(self.tenantID) > 0)",message="tenantID is required for purpose workload"
// +kubebuilder:validation:XValidation:rule="self.mode != 'connect_eks' || (self.purpose == 'workload' && has(self.connectEKS))",message="mode connect_eks requires purpose workload and connectEKS"
// +kubebuilder:validation:XValidation:rule="!has(oldSelf.purpose) || self.purpose == oldSelf.purpose",message="purpose cannot be changed"
type HostClusterSpec struct {
	// ClusterID is the FK back to kubeopera-api's clusters.id -- that row
	// (not this CR) is the source of truth for admin-facing metadata; this
	// CR is the reconciliation/execution record.
	ClusterID string          `json:"clusterID"`
	Mode      HostClusterMode `json:"mode"`
	// Purpose defaults to platform (see HostClusterPurpose*).
	// +kubebuilder:default=platform
	Purpose HostClusterPurpose `json:"purpose,omitempty"`
	// TenantID owns a workload cluster: only that tenant's environments may
	// be placed on it. Empty for platform clusters.
	TenantID string `json:"tenantID,omitempty"`
	// ConnectEKS is populated only for mode=connect_eks.
	ConnectEKS *ConnectEKSSpec `json:"connectEKS,omitempty"`

	// Provider is deliberately a free string, not a Go const-backed enum --
	// only "aws" has a real implementation as of this writing (Tier 1/2),
	// but validating it against an allow-list at the handler layer instead
	// of the type system means adding gcp/azure later never requires a CRD
	// schema migration.
	Provider string `json:"provider,omitempty"`
	Region   string `json:"region,omitempty"`

	// ConnectKubeconfigSecretRef is populated only for mode=connect_existing:
	// name of a pre-existing Secret (in kubeopera-system, created by
	// kubeopera-api before this CR is created) holding the admin-supplied
	// kubeconfig under key "kubeconfig". Never inlined into the spec itself.
	ConnectKubeconfigSecretRef string `json:"connectKubeconfigSecretRef,omitempty"`

	// Provisioning is populated only for mode=provision_vanilla/provision_eks
	// -- not used by Tier 1 (connect_existing), defined now so the CRD
	// schema doesn't need a migration once Tier 2 starts populating it.
	Provisioning *ProvisioningSpec `json:"provisioning,omitempty"`

	// Where to point the freshly-bootstrapped Flux instance. Required for
	// purpose platform (enforced by the XValidation rules above).
	// +optional
	GitOpsRepoURL string `json:"gitOpsRepoURL"`
	// +optional
	GitOpsPath string `json:"gitOpsPath"`
	// +optional
	GitCredentialsSecretRef string `json:"gitCredentialsSecretRef"`

	// Domain is the customer's own DNS zone for this environment -- every
	// generated service's ingress hostname is "<hostPrefix>.<domain>" (see
	// tools/generate-gitops-env). Required whenever GeneratingGitOpsTree
	// actually needs to run (i.e. whenever GitOpsPath doesn't already point
	// at a pre-existing, populated tree) -- kubeopera-api validates this at
	// request time (Phase 17, Stage 4), not this type's own schema, for the
	// same enum-completeness reasons Provider stays a free string.
	Domain string `json:"domain,omitempty"`
	// RegistryPullSecretRef, when set, names a pre-existing Secret (in
	// kubeopera-system, created by kubeopera-api) holding a customer-
	// supplied container-registry pull credential (username/password keys)
	// -- threaded into the generated tree's ghcr-pull secrets instead of
	// tantiliumlabs's own default. Empty means use the platform default.
	RegistryPullSecretRef string `json:"registryPullSecretRef,omitempty"`

	// AdminEmail/AdminUsername, when both set, trigger a one-time
	// super-admin bootstrap call once InstallingKubeOpera's "apps"
	// Kustomization reports Ready (Phase 17, Stage 3) -- mirrors the
	// umbrella Helm chart's own admin-bootstrap-job.yaml, but driven by
	// this controller instead of a Helm post-install hook, since Helm is
	// no longer this platform's install mechanism. Left unset means no
	// super-admin account is created and the resulting install has no way
	// to log in -- surfaced in status.message, never silently skipped.
	AdminEmail    string `json:"adminEmail,omitempty"`
	AdminUsername string `json:"adminUsername,omitempty"`
}

// ConnectEKSSpec identifies a tenant's existing EKS cluster. Access comes
// from the tenant-scoped cloud credential CredentialRef (an assume_role
// credential in auth-service carrying the role ARN and external ID).
type ConnectEKSSpec struct {
	ClusterName   string `json:"clusterName"`
	Region        string `json:"region"`
	CredentialRef string `json:"credentialRef"`
}

// EffectivePurpose is the purpose to act on: platform when unset.
func (s *HostClusterSpec) EffectivePurpose() HostClusterPurpose {
	if s.Purpose == "" {
		return HostClusterPurposePlatform
	}
	return s.Purpose
}

// ProvisioningSpec is Tier 2's (fresh/managed cluster creation) concern --
// left undocumented in detail here since Tier 1 never populates it.
type ProvisioningSpec struct {
	Topology             string `json:"topology,omitempty"`
	NodeCount            int    `json:"nodeCount,omitempty"`
	InstanceType         string `json:"instanceType,omitempty"`
	KubernetesVersion    string `json:"kubernetesVersion,omitempty"`
	CredentialRef        string `json:"credentialRef,omitempty"`
	TerraformEnvironment string `json:"terraformEnvironment,omitempty"`
	// ControlPlaneCount is vanilla_kubeadm-only (EKS manages its own control
	// plane) -- omitted/0 defaults to 1 (single control-plane, existing
	// behavior) all the way down through cluster-provisioner's own
	// RenderTerraformEnvironment.
	ControlPlaneCount int `json:"controlPlaneCount,omitempty"`
}

// +kubebuilder:validation:Enum=Pending;ValidatingAccess;Provisioning;BootstrappingFlux;GeneratingGitOpsTree;InstallingKubeOpera;PreparingWorkloadCluster;Ready;Failed;Deleting
type HostClusterPhase string

const (
	HostClusterPhasePending HostClusterPhase = "Pending"
	// ValidatingAccess is connect_existing-only: confirms the admin-supplied
	// kubeconfig is actually reachable before doing anything else.
	HostClusterPhaseValidatingAccess HostClusterPhase = "ValidatingAccess"
	// Provisioning is Tier 2-only (fresh/managed cluster creation via
	// cluster-provisioner's Terraform Job) -- included in the enum now so
	// a future CRD update isn't needed just to add this value (a real,
	// already-hit bug class on the Tenant CRD -- see its own crd.yaml
	// comment -- worth avoiding proactively here).
	HostClusterPhaseProvisioning      HostClusterPhase = "Provisioning"
	HostClusterPhaseBootstrappingFlux HostClusterPhase = "BootstrappingFlux"
	// GeneratingGitOpsTree runs between BootstrappingFlux and
	// InstallingKubeOpera (Phase 17, Stage 4): calls gitops-scaffolder to
	// generate and push a complete, customer-specific Flux tree at
	// spec.gitOpsPath before InstallingKubeOpera ever points Flux at it --
	// closing the gap InstallingKubeOpera's own doc comment used to flag
	// ("requires spec.gitOpsPath to already exist and be populated").
	HostClusterPhaseGeneratingGitOpsTree HostClusterPhase = "GeneratingGitOpsTree"
	HostClusterPhaseInstallingKubeOpera  HostClusterPhase = "InstallingKubeOpera"
	// PreparingWorkloadCluster is purpose=workload-only: installs what a
	// vCluster host needs (metrics-server, ingress) instead of the platform.
	HostClusterPhasePreparingWorkloadCluster HostClusterPhase = "PreparingWorkloadCluster"
	HostClusterPhaseReady                    HostClusterPhase = "Ready"
	HostClusterPhaseFailed                   HostClusterPhase = "Failed"
	HostClusterPhaseDeleting                 HostClusterPhase = "Deleting"
)

// HostClusterFinalizer blocks a HostCluster CR from actually being removed
// from etcd until reconcileDelete has cleaned up what this controller
// itself created (the Kustomization/GitRepository CRs on the target, and
// the kubeconfig Secret here) -- without it, deleting the CR only ever
// removed the CR object itself.
const HostClusterFinalizer = "kubeopera.io/host-cluster-cleanup"

type HostClusterStatus struct {
	Phase HostClusterPhase `json:"phase,omitempty"`
	// KubeconfigSecret is set once reachability is confirmed (Tier 1) or
	// provisioning produces one (Tier 2) -- name only, in kubeopera-system.
	KubeconfigSecret   string `json:"kubeconfigSecret,omitempty"`
	FluxHealthy        bool   `json:"fluxHealthy,omitempty"`
	KubeOperaInstalled bool   `json:"kubeOperaInstalled,omitempty"`
	// AdminPasswordSecretRef names the Secret (in kubeopera-system,
	// key "password") the generated super-admin password was written to,
	// once the Stage 3 bootstrap call succeeds. Empty if AdminEmail/
	// AdminUsername were never set, or bootstrap hasn't run yet.
	AdminPasswordSecretRef string       `json:"adminPasswordSecretRef,omitempty"`
	Message                string       `json:"message,omitempty"`
	LastReconciledAt       *metav1.Time `json:"lastReconciledAt,omitempty"`
}

// +kubebuilder:object:root=true

type HostClusterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []HostCluster `json:"items"`
}
