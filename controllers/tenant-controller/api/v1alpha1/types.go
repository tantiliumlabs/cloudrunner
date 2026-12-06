package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:shortName=kt
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="VCluster",type=string,JSONPath=`.status.vclusterName`
// +kubebuilder:printcolumn:name="Namespace",type=string,JSONPath=`.status.namespace`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

type Tenant struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   TenantSpec   `json:"spec"`
	Status TenantStatus `json:"status,omitempty"`
}

type TenantSpec struct {
	UserID string `json:"userID"`
	// +kubebuilder:validation:Pattern=`^[a-z0-9][a-z0-9-]{1,30}[a-z0-9]$`
	TenantName   string `json:"tenantName"`
	CloudSpaceID string `json:"cloudSpaceID"`
	// Quota sizes the vCluster's control plane.
	Quota TenantQuota `json:"quota,omitempty"`
	// AppQuota caps what the apps in this environment may request. Unset means
	// no cap, which is how every Tenant created before this field behaves.
	AppQuota *ResourceQuota `json:"appQuota,omitempty"`
	// SystemReserve is what the environment's own pods (Flux, KEDA, DNS) are
	// allowed on top of AppQuota. Only used with AppQuota.
	SystemReserve *ResourceQuota `json:"systemReserve,omitempty"`
	// Placement says which cluster hosts this environment's vCluster. Unset
	// means TKS (Tantilium's own host cluster, where tenant-controller runs),
	// which is how every Tenant created before this field behaves. Immutable
	// once set: moving an environment between clusters is not supported.
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="placement cannot be changed once set"
	// +kubebuilder:validation:XValidation:rule="self.type != 'cluster' || (has(self.clusterID) && size(self.clusterID) > 0)",message="clusterID is required when type is cluster"
	// +kubebuilder:validation:XValidation:rule="self.type != 'tks' || !has(self.clusterID) || size(self.clusterID) == 0",message="clusterID must be empty when type is tks"
	Placement *Placement `json:"placement,omitempty"`
}

// PlacementType is where an environment's vCluster runs.
// +kubebuilder:validation:Enum=tks;cluster
type PlacementType string

const (
	// PlacementTKS is Tantilium Kubernetes Service: the vCluster runs on the
	// host cluster tenant-controller itself runs in. The default.
	PlacementTKS PlacementType = "tks"
	// PlacementCluster is a workload cluster the tenant owns (their own EKS,
	// connected or provisioned), recorded as a HostCluster with
	// purpose=workload and referenced by ClusterID.
	PlacementCluster PlacementType = "cluster"
)

// Placement picks the cluster an environment's vCluster runs on.
type Placement struct {
	// +kubebuilder:default=tks
	Type PlacementType `json:"type,omitempty"`
	// ClusterID is kubeopera-api's clusters.id (also the HostCluster CR's
	// spec.clusterID). Required when Type is "cluster", empty for "tks".
	ClusterID string `json:"clusterID,omitempty"`
}

// EffectivePlacement is the placement to act on: TKS when none is set.
func (s *TenantSpec) EffectivePlacement() Placement {
	if s.Placement == nil || s.Placement.Type == "" {
		return Placement{Type: PlacementTKS}
	}
	return *s.Placement
}

// TenantQuota is Spec.Quota: the vCluster control plane's CPU and memory,
// defaulting to "2" and "4Gi".
type TenantQuota struct {
	// +kubebuilder:default="2"
	CPU string `json:"cpu,omitempty"`
	// +kubebuilder:default="4Gi"
	Memory string `json:"memory,omitempty"`
}

// ResourceQuota is a CPU and memory pair as Kubernetes quantities.
type ResourceQuota struct {
	CPU    string `json:"cpu,omitempty"`
	Memory string `json:"memory,omitempty"`
}

// +kubebuilder:validation:Enum=Pending;Provisioning;InstallingFlux;Ready;Failed;Deleting
type TenantPhase string

const (
	TenantPhasePending      TenantPhase = "Pending"
	TenantPhaseProvisioning TenantPhase = "Provisioning"
	// TenantPhaseInstallingFlux is entered once the vCluster's own Helm
	// release is ready and its kubeconfig has been extracted, but before
	// Flux (source-controller/kustomize-controller) is confirmed healthy
	// inside it. app-controller's tenant_resolver.go treats Ready as the
	// signal it's safe to create GitRepository/Kustomization CRs there --
	// gating Ready on this phase instead of just on the vCluster's own
	// readiness is what makes that assumption actually true.
	TenantPhaseInstallingFlux TenantPhase = "InstallingFlux"
	TenantPhaseReady          TenantPhase = "Ready"
	TenantPhaseFailed         TenantPhase = "Failed"
	TenantPhaseDeleting       TenantPhase = "Deleting"
)

// TenantFinalizer blocks a Tenant CR from actually being removed from etcd
// until reconcileDelete has torn down the vCluster Helm release, its host
// namespace, and the kubeconfig secret -- without it, deleting the CR only
// ever removed the CR object itself, leaving everything else orphaned.
const TenantFinalizer = "kubeopera.io/vcluster-cleanup"

type TenantStatus struct {
	Phase            TenantPhase `json:"phase,omitempty"`
	VClusterName     string      `json:"vclusterName,omitempty"`
	Namespace        string      `json:"namespace,omitempty"`
	KubeconfigSecret string      `json:"kubeconfigSecret,omitempty"`
	// HostClusterID is the cluster the vCluster was installed on: "" for TKS,
	// otherwise the placement's clusterID.
	HostClusterID string `json:"hostClusterID,omitempty"`
	// ServerURL is the vCluster API address written into the stored
	// kubeconfig: in-cluster DNS on TKS, an external endpoint elsewhere.
	ServerURL    string       `json:"serverURL,omitempty"`
	Message      string       `json:"message,omitempty"`
	LastSyncedAt *metav1.Time `json:"lastSyncedAt,omitempty"`
}

// +kubebuilder:object:root=true

type TenantList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Tenant `json:"items"`
}
