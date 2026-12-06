package kubernetes

import (
	"os"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/cluster-provisioner/internal/core/domain"
)

func TestRenderTerraformEnvironment(t *testing.T) {
	job := &domain.ProvisionJob{
		ID:                   "test123",
		ClusterID:            "cluster-abc",
		Topology:             domain.TopologyVanillaKubeadm,
		Provider:             "aws",
		Region:               "eu-north-1",
		NodeCount:            2,
		InstanceType:         "t3.medium",
		KubernetesVersion:    "1.31.0",
		TerraformEnvironment: "cluster-abc",
	}
	out, err := RenderTerraformEnvironment(job)
	if err != nil {
		t.Fatalf("RenderTerraformEnvironment: %v", err)
	}
	if out == "" {
		t.Fatal("expected non-empty output")
	}
	if strings.Contains(out, `resource "aws_lb" "k8s_api"`) {
		t.Error("single-control-plane output (ControlPlaneCount unset/1) should not include the API NLB")
	}
	if !strings.Contains(out, "control_plane_count = 1") {
		t.Error("expected control_plane_count to default to 1")
	}
	if strings.Contains(out, "control_plane_endpoint_override") {
		t.Error("single-control-plane output should not set control_plane_endpoint_override")
	}
	if dumpPath := os.Getenv("DUMP_RENDERED_TF"); dumpPath != "" {
		if err := os.WriteFile(dumpPath, []byte(out), 0o644); err != nil {
			t.Fatalf("write dump: %v", err)
		}
	}
}

func TestRenderTerraformEnvironmentMultiMaster(t *testing.T) {
	job := &domain.ProvisionJob{
		ID:                   "test789",
		ClusterID:            "cluster-ha",
		Topology:             domain.TopologyVanillaKubeadm,
		Provider:             "aws",
		Region:               "eu-north-1",
		NodeCount:            3,
		InstanceType:         "t3.medium",
		KubernetesVersion:    "1.31.0",
		TerraformEnvironment: "cluster-ha",
		ControlPlaneCount:    3,
	}
	out, err := RenderTerraformEnvironment(job)
	if err != nil {
		t.Fatalf("RenderTerraformEnvironment: %v", err)
	}
	if !strings.Contains(out, "control_plane_count = 3") {
		t.Error("expected control_plane_count = 3")
	}
	if !strings.Contains(out, `resource "aws_lb" "k8s_api"`) {
		t.Error("expected the API NLB when ControlPlaneCount > 1")
	}
	if !strings.Contains(out, "control_plane_endpoint_override = aws_lb.k8s_api.dns_name") {
		t.Error("expected control_plane_endpoint_override wired to the NLB's dns_name")
	}
	if !strings.Contains(out, `count            = 3`) {
		t.Error("expected the target group attachment count to match ControlPlaneCount")
	}
	if !strings.Contains(out, "value = aws_lb.k8s_api.dns_name") {
		t.Error("expected the api_endpoint SSM parameter to use the NLB's dns_name, not a private IP, for a multi-master cluster")
	}
	if dumpPath := os.Getenv("DUMP_RENDERED_HA_TF"); dumpPath != "" {
		if err := os.WriteFile(dumpPath, []byte(out), 0o644); err != nil {
			t.Fatalf("write dump: %v", err)
		}
	}
}

func TestRenderTerraformEnvironmentEKS(t *testing.T) {
	job := &domain.ProvisionJob{
		ID:                   "test456",
		ClusterID:            "cluster-eks",
		Topology:             domain.TopologyEKS,
		Provider:             "aws",
		Region:               "eu-north-1",
		NodeCount:            3,
		InstanceType:         "t3.large",
		KubernetesVersion:    "1.31.0",
		TerraformEnvironment: "cluster-eks",
	}
	out, err := RenderTerraformEnvironment(job)
	if err != nil {
		t.Fatalf("RenderTerraformEnvironment: %v", err)
	}
	if out == "" {
		t.Fatal("expected non-empty output")
	}
	if !strings.Contains(out, `source = "../../modules/eks"`) {
		t.Fatal("expected eks module wiring in EKS-topology output")
	}
	if strings.Contains(out, `source = "../../modules/compute"`) {
		t.Fatal("EKS-topology output should not wire the vanilla compute module")
	}
	if !strings.Contains(out, `version = "1.31"`) {
		t.Errorf("expected EKS kubernetes_version to be truncated to major.minor, got:\n%s", out)
	}
	if dumpPath := os.Getenv("DUMP_RENDERED_EKS_TF"); dumpPath != "" {
		if err := os.WriteFile(dumpPath, []byte(out), 0o644); err != nil {
			t.Fatalf("write dump: %v", err)
		}
	}
}
