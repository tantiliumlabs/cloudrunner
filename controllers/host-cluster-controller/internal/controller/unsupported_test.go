package controller

import (
	"testing"

	"github.com/tantiliumlabs/cloudrunner/controllers/host-cluster-controller/api/v1alpha1"
)

func TestUnsupportedYet(t *testing.T) {
	cases := []struct {
		name string
		spec v1alpha1.HostClusterSpec
		want bool
	}{
		{"platform connect (unset purpose)", v1alpha1.HostClusterSpec{Mode: v1alpha1.HostClusterModeConnectExisting}, false},
		{"platform provision eks", v1alpha1.HostClusterSpec{Mode: v1alpha1.HostClusterModeProvisionEKS, Purpose: v1alpha1.HostClusterPurposePlatform}, false},
		{"workload", v1alpha1.HostClusterSpec{Mode: v1alpha1.HostClusterModeProvisionEKS, Purpose: v1alpha1.HostClusterPurposeWorkload}, true},
		{"connect_eks without purpose", v1alpha1.HostClusterSpec{Mode: v1alpha1.HostClusterModeConnectEKS}, true},
	}
	for _, c := range cases {
		if got := unsupportedYet(&c.spec) != ""; got != c.want {
			t.Errorf("%s: unsupported=%v, want %v", c.name, got, c.want)
		}
	}
}
