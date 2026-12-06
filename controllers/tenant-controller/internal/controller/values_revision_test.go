package controller

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1alpha1 "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/api/v1alpha1"
	helmclient "github.com/tantiliumlabs/cloudrunner/controllers/tenant-controller/internal/helm"
)

func TestValuesOutOfDate(t *testing.T) {
	if !valuesOutOfDate(&v1alpha1.Tenant{}) {
		t.Error("a vCluster from before revisions needs upgrading")
	}
	old := &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{valuesRevisionAnnotation: "1"}}}
	if !valuesOutOfDate(old) {
		t.Error("an older revision needs upgrading")
	}
	current := &v1alpha1.Tenant{ObjectMeta: metav1.ObjectMeta{Annotations: map[string]string{valuesRevisionAnnotation: helmclient.ValuesRevision}}}
	if valuesOutOfDate(current) {
		t.Error("a current vCluster must not restart again")
	}
}
