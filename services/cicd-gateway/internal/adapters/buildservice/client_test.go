package buildservice

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

func TestStartRequest_PullRequestNeverCarriesEnvironments(t *testing.T) {
	p := &domain.Pipeline{ID: "p", Environments: []domain.PipelineEnvironment{{Name: "dev"}, {Name: "prod"}}}

	push := startRequest(p, &domain.PipelineRun{ID: "r1", TriggerType: domain.TriggerPush})
	if push.ChecksOnly || len(push.Pipeline.Environments) != 2 {
		t.Fatalf("push run: checks_only=%v envs=%d, want false/2", push.ChecksOnly, len(push.Pipeline.Environments))
	}

	pr := startRequest(p, &domain.PipelineRun{ID: "r2", TriggerType: domain.TriggerPR})
	if !pr.ChecksOnly || pr.Pipeline.Environments == nil || len(pr.Pipeline.Environments) != 0 {
		t.Fatalf("PR run: checks_only=%v envs=%v, want true and an empty (not null) list", pr.ChecksOnly, pr.Pipeline.Environments)
	}
	if len(p.Environments) != 2 {
		t.Fatal("the pipeline itself must keep its environments")
	}
}

func TestStartRequest_GitopsEnvironmentInBuildServiceShape(t *testing.T) {
	p := &domain.Pipeline{ID: "p", TenantID: domain.PlatformTenantID, ImageRepo: "ghcr.io/example/job-service",
		Environments: []domain.PipelineEnvironment{{
			Position: 0, Name: "dev", Target: "gitops", GitopsRepository: "example/gitops", GitopsBranch: "main",
			GitopsPath: "fluxcd/apps/job-service/overlays/development/kustomization.yaml",
			ImageName:  "ghcr.io/example/job-service", Namespace: "kubeopera-core", Deployment: "job-service",
		}}}
	req := startRequest(p, &domain.PipelineRun{ID: "r", TriggerType: domain.TriggerPush})
	raw, _ := json.Marshal(req)
	for _, want := range []string{
		`"image_repo":"ghcr.io/example/job-service"`,
		`"target":"gitops"`,
		`"gitops":{"repository":"example/gitops","branch":"main","path":"fluxcd/apps/job-service/overlays/development/kustomization.yaml","image_name":"ghcr.io/example/job-service","namespace":"kubeopera-core","deployment":"job-service"}`,
	} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("missing %s in %s", want, raw)
		}
	}
}
