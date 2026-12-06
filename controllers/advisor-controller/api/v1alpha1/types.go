package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var (
	GroupVersion  = schema.GroupVersion{Group: "kubeopera.io", Version: "v1alpha1"}
	SchemeBuilder = runtime.NewSchemeBuilder(addKnownTypes)
	AddToScheme   = SchemeBuilder.AddToScheme
)

func addKnownTypes(scheme *runtime.Scheme) error {
	scheme.AddKnownTypes(GroupVersion,
		&AdvisorAgent{},
		&AdvisorAgentList{},
	)
	metav1.AddToGroupVersion(scheme, GroupVersion)
	return nil
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Tenant",type=string,JSONPath=`.spec.tenantID`
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// AdvisorAgent represents a per-vCluster app-advisor-srv deployment.
// One AdvisorAgent CR is created per tenant vCluster.
type AdvisorAgent struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   AdvisorAgentSpec   `json:"spec,omitempty"`
	Status AdvisorAgentStatus `json:"status,omitempty"`
}

type AdvisorAgentSpec struct {
	// TenantID is the unique tenant identifier (maps to the vCluster owner).
	TenantID string `json:"tenantID"`

	// VClusterID is the vCluster name in the global cluster.
	VClusterID string `json:"vClusterID"`

	// KubeconfigSecretRef names a Secret in the same namespace containing the
	// vCluster kubeconfig under the key "kubeconfig".
	KubeconfigSecretRef string `json:"kubeconfigSecretRef"`

	// DatabaseURLSecretRef names a Secret containing the DATABASE_URL for this
	// tenant's postgres schema under the key "url".
	DatabaseURLSecretRef string `json:"databaseURLSecretRef"`

	// AdvisorImage is the app-advisor-srv container image to deploy.
	// Defaults to the latest released image if empty.
	AdvisorImage string `json:"advisorImage,omitempty"`

	// AnthropicAPIKeySecretRef names a Secret containing ANTHROPIC_API_KEY
	// under the key "api-key".
	AnthropicAPIKeySecretRef string `json:"anthropicAPIKeySecretRef,omitempty"`
}

type AdvisorAgentStatus struct {
	// Phase is one of: Pending | Deploying | Ready | Failed
	Phase string `json:"phase,omitempty"`

	// Endpoint is the internal URL of the advisor within the vCluster.
	Endpoint string `json:"endpoint,omitempty"`

	// Message provides human-readable status details.
	Message string `json:"message,omitempty"`

	// LastSyncedAt records when the controller last reconciled successfully.
	LastSyncedAt *metav1.Time `json:"lastSyncedAt,omitempty"`
}

// +kubebuilder:object:root=true

type AdvisorAgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []AdvisorAgent `json:"items"`
}

// DeepCopyObject implements runtime.Object.
func (a *AdvisorAgent) DeepCopyObject() runtime.Object {
	out := a.DeepCopy()
	return out
}

func (a *AdvisorAgent) DeepCopy() *AdvisorAgent {
	if a == nil {
		return nil
	}
	out := new(AdvisorAgent)
	a.DeepCopyInto(out)
	return out
}

func (a *AdvisorAgent) DeepCopyInto(out *AdvisorAgent) {
	*out = *a
	out.TypeMeta = a.TypeMeta
	a.ObjectMeta.DeepCopyInto(&out.ObjectMeta)
	out.Spec = a.Spec
	out.Status = a.Status
	if a.Status.LastSyncedAt != nil {
		t := *a.Status.LastSyncedAt
		out.Status.LastSyncedAt = &t
	}
}

func (al *AdvisorAgentList) DeepCopyObject() runtime.Object {
	out := al.DeepCopy()
	return out
}

func (al *AdvisorAgentList) DeepCopy() *AdvisorAgentList {
	if al == nil {
		return nil
	}
	out := new(AdvisorAgentList)
	al.DeepCopyInto(out)
	return out
}

func (al *AdvisorAgentList) DeepCopyInto(out *AdvisorAgentList) {
	*out = *al
	out.TypeMeta = al.TypeMeta
	al.ListMeta.DeepCopyInto(&out.ListMeta)
	if al.Items != nil {
		out.Items = make([]AdvisorAgent, len(al.Items))
		for i := range al.Items {
			al.Items[i].DeepCopyInto(&out.Items[i])
		}
	}
}
