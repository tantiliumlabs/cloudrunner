package services

import (
	"context"
	"errors"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

func gitopsEnv() domain.PipelineEnvironment {
	return domain.PipelineEnvironment{
		Name: "dev", Target: domain.EnvironmentTargetGitops, GitopsRepository: "example/gitops",
		GitopsPath: "fluxcd/apps/job-service/overlays/development/kustomization.yaml",
		ImageName:  "ghcr.io/example/job-service", Namespace: "kubeopera-core", Deployment: "job-service",
	}
}

func TestPlatformPipeline_GitopsEnvironmentAccepted(t *testing.T) {
	f := newFixture(t)
	c, err := f.pipelines.CreatePlatformPipeline(context.Background(), &domain.Pipeline{
		Engine: domain.EngineArgo, Name: "job-service", Repository: "example/monorepo", Provider: domain.ProviderGitHub,
		ImageRepo: "ghcr.io/example/job-service", Environments: []domain.PipelineEnvironment{gitopsEnv()},
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Pipeline.Environments[0].GitopsBranch != "main" {
		t.Fatalf("branch default not applied: %+v", c.Pipeline.Environments[0])
	}
}

func TestTenantPipeline_PlatformFeaturesRefused(t *testing.T) {
	cases := map[string]*domain.Pipeline{
		"gitops env": {Engine: domain.EngineArgo, Name: "x", Repository: "a/b", Provider: domain.ProviderGitHub,
			Environments: []domain.PipelineEnvironment{gitopsEnv()}},
		"image repo": {Engine: domain.EngineArgo, Name: "x", Repository: "a/b", Provider: domain.ProviderGitHub,
			ImageRepo: "ghcr.io/example/x"},
		"unknown target": {Engine: domain.EngineArgo, Name: "x", Repository: "a/b", Provider: domain.ProviderGitHub,
			Environments: []domain.PipelineEnvironment{{Name: "dev", Target: "helm", AppID: "a", CloudSpaceID: "c"}}},
	}
	for name, p := range cases {
		f := newFixture(t)
		if _, err := f.pipelines.CreatePipeline(context.Background(), "tenant-a", p); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: want ErrInvalid, got %v", name, err)
		}
	}
}

func TestPlatformPipeline_IncompleteGitopsEnvRefused(t *testing.T) {
	f := newFixture(t)
	env := gitopsEnv()
	env.Deployment = ""
	_, err := f.pipelines.CreatePlatformPipeline(context.Background(), &domain.Pipeline{
		Engine: domain.EngineArgo, Name: "x", Repository: "a/b", Provider: domain.ProviderGitHub,
		Environments: []domain.PipelineEnvironment{env},
	})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("want ErrInvalid, got %v", err)
	}
}
