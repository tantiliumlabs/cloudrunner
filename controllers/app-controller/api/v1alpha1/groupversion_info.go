// Package v1alpha1 contains the kubeopera.io/v1alpha1 API group.
//
// +kubebuilder:object:generate=true
// +groupName=kubeopera.io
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

// addKnownTypes registers this group's types. It replaces controller-runtime's
// scheme.Builder, deprecated because API packages should depend only on
// apimachinery (the same change host-cluster- and tenant-controller made).
func addKnownTypes(s *runtime.Scheme) error {
	s.AddKnownTypes(GroupVersion, &KubeOperaApp{}, &KubeOperaAppList{})
	metav1.AddToGroupVersion(s, GroupVersion)
	return nil
}
