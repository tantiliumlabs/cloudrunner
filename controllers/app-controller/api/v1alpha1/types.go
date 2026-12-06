package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	kubegenic "github.com/tantiliumlabs/cloudrunner/services/app-service/pkg/schema"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="GitPath",type=string,JSONPath=`.status.gitPath`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

type KubeOperaApp struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   KubeOperaAppSpec   `json:"spec"`
	Status KubeOperaAppStatus `json:"status,omitempty"`
}

type KubeOperaAppSpec struct {
	AppID string `json:"appID"`
	// CloudSpaceID is the CloudSpace whose Ready vCluster this app deploys
	// into. The target vCluster must already exist (see the Tenant CRD) —
	// app-controller never auto-provisions one.
	CloudSpaceID string           `json:"cloudSpaceID"`
	Schema       kubegenic.Schema `json:"schema"`
	Git          GitSpec          `json:"git"`
	Flux         FluxSpec         `json:"flux"`
	// TenantCRName, when set, pins this app to one specific Tenant CR (by
	// its Kubernetes object name -- NOT spec.tenantName, which is free-text
	// and not unique) instead of resolving "any Ready vCluster for
	// CloudSpaceID". Empty means "fall back to that old first-Ready
	// behavior" -- required for apps/CRs created before this field existed.
	TenantCRName string `json:"tenantCRName,omitempty"`
	// Registry references a host-cluster Secret (kubeopera-api creates it,
	// same namespace as this CR) holding private-registry credentials --
	// empty means a public image, no credentials needed. app-controller
	// reads this Secret from the host cluster and copies it into the
	// tenant vCluster's app namespace before creating the Flux CRs (see
	// Reconcile) -- the Secret's material never reaches git; only its name
	// (via Schema.App.ImagePullSecrets) does.
	Registry RegistrySpec `json:"registry,omitempty"`
	// EnvSecret references the host-cluster Secret holding the app's
	// secret variables (the Sealed Secrets controller unseals it from a
	// SealedSecret kubeopera-api creates, same namespace as this CR).
	// app-controller waits until that Secret carries Revision, then copies
	// it into the tenant vCluster's app namespace; the manifests only
	// reference it by name. Empty means no secret variables.
	EnvSecret EnvSecretSpec `json:"envSecret,omitempty"`
}

type GitSpec struct {
	URL       string `json:"url"`
	Branch    string `json:"branch"`
	SecretRef string `json:"secretRef"`
	Namespace string `json:"secretNamespace,omitempty"`
}

type RegistrySpec struct {
	SecretRef string `json:"secretRef,omitempty"`
}

type EnvSecretSpec struct {
	SecretRef string `json:"secretRef,omitempty"`
	Revision  string `json:"revision,omitempty"`
}

type FluxSpec struct {
	Interval        string `json:"interval"`
	TargetNamespace string `json:"targetNamespace"`
	Prune           bool   `json:"prune"`
}

type Phase string

const (
	PhasePending    Phase = "Pending"
	PhaseGenerating Phase = "Generating"
	PhaseSyncing    Phase = "Syncing"
	PhaseReady      Phase = "Ready"
	PhaseFailed     Phase = "Failed"
)

type KubeOperaAppStatus struct {
	Phase             Phase        `json:"phase,omitempty"`
	GitPath           string       `json:"gitPath,omitempty"`
	FluxGitRepository string       `json:"fluxGitRepository,omitempty"`
	FluxKustomization string       `json:"fluxKustomization,omitempty"`
	Message           string       `json:"message,omitempty"`
	LastSyncedAt      *metav1.Time `json:"lastSyncedAt,omitempty"`
	// ObservedGeneration is the .metadata.generation whose manifests were
	// last pushed to git and wired into Flux (i.e. the generation the Ready
	// phase refers to). A Ready phase with ObservedGeneration below the
	// current generation is the *previous* spec's Ready -- CI/CD promotion
	// (kubeopera-api's generation-aware deploy status) relies on telling
	// the two apart.
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`
	// Image is the primary container image of the ObservedGeneration spec.
	Image string `json:"image,omitempty"`
}

// +kubebuilder:object:root=true

type KubeOperaAppList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []KubeOperaApp `json:"items"`
}

func init() {
	SchemeBuilder.Register(&KubeOperaApp{}, &KubeOperaAppList{})
}
