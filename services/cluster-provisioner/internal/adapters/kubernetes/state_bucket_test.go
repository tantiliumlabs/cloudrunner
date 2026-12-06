package kubernetes

import (
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
)

func TestRenderBackendTFStateBucketPrefix(t *testing.T) {
	job := &domain.ProvisionJob{TerraformEnvironment: "acme", Region: "eu-north-1"}

	t.Setenv("STATE_BUCKET_PREFIX", "")
	if got := renderBackendTF(job); !strings.Contains(got, `bucket       = "kubeopera-terraform-state-acme"`) {
		t.Fatalf("default prefix not used:\n%s", got)
	}

	t.Setenv("STATE_BUCKET_PREFIX", "tantilium-terraform-state-")
	if got := renderBackendTF(job); !strings.Contains(got, `bucket       = "tantilium-terraform-state-acme"`) {
		t.Fatalf("configured prefix not used:\n%s", got)
	}
}
