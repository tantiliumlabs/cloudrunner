package services

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/workflow-manager/internal/core/domain"
)

func newMLFixture() (*pipelineFixture, *DataPipelineService) {
	f := newPipelineFixture()
	f.svc.limits = mlLimits
	return f, NewMLPipelineService(f.svc, mlEnv, nil)
}

func mlInput() PipelineInput {
	spec := mlSpec()
	return PipelineInput{Name: "fraud", Mode: domain.ModeForm, Spec: &spec}
}

func TestMLPipeline_CreateRunAndPermissions(t *testing.T) {
	f, ml := newMLFixture()
	ctx := context.Background()
	if _, err := ml.Create(ctx, scope(t, "tenant-a", false, "data-pipelines:write"), mlInput()); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("ML pipeline created with data-pipelines:write only: %v", err)
	}
	view, err := ml.Create(ctx, scope(t, "tenant-a", false, "ml-pipelines:write"), mlInput())
	if err != nil {
		t.Fatal(err)
	}
	if view.Type != domain.PipelineTypeML || !strings.Contains(view.Current.RenderedYAML, "ml-stage-register-model") {
		t.Fatalf("view = %+v", view.DataPipeline)
	}
	if _, err := ml.Run(ctx, scope(t, "tenant-a", false, "ml-pipelines:execute"), "host", view.ID, nil); err != nil {
		t.Fatalf("run: %v", err)
	}

	// The two services keep their pipelines apart.
	if _, err := f.svc.Get(ctx, scope(t, "tenant-a", false, "none"), view.ID); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("data service returned an ML pipeline: %v", err)
	}
	if list, _ := f.svc.List(ctx, scope(t, "tenant-a", false, "none")); len(list) != 0 {
		t.Fatalf("data list includes ML pipelines: %v", list)
	}
	if list, _ := ml.List(ctx, scope(t, "tenant-a", false, "none")); len(list) != 1 {
		t.Fatalf("ML list = %v", list)
	}
	// Names are shared across both types (every Argo object is named from them).
	in := etlInput()
	in.Name = "fraud"
	if _, err := f.svc.Create(ctx, scope(t, "tenant-a", false, ""), in); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("duplicate name across types: %v", err)
	}
}

func TestMLPipeline_FormOnlyAndTypeChecks(t *testing.T) {
	f, ml := newMLFixture()
	ctx := context.Background()
	res, err := ml.Validate(ctx, scope(t, "tenant-a", false, ""), PipelineInput{Name: "x", Mode: domain.ModeYAML, YAML: "kind: WorkflowTemplate"})
	if err != nil || res.Valid || !strings.Contains(strings.Join(res.Errors, " "), "not raw YAML") {
		t.Fatalf("ML YAML accepted: %+v %v", res, err)
	}
	// A data pipeline can't carry ML settings, and an ML one needs them.
	in := mlInput()
	if _, err := f.svc.Create(ctx, scope(t, "tenant-a", false, ""), in); err == nil || !strings.Contains(err.Error(), "belong to ML pipelines") {
		t.Fatalf("data pipeline with ML spec: %v", err)
	}
	in.Spec.ML = nil
	if _, err := ml.Create(ctx, scope(t, "tenant-a", false, ""), in); err == nil || !strings.Contains(err.Error(), "needs its model") {
		t.Fatalf("ML pipeline without ML spec: %v", err)
	}
}

func TestScope_ActingFor(t *testing.T) {
	admin, _ := domain.NewScope("", true, nil, "root", "root@example.com")
	acting := admin.ActingFor("tenant-b")
	if acting.TenantID != "tenant-b" || !acting.Admin {
		t.Fatalf("acting = %+v", acting)
	}
	tenant, _ := domain.NewScope("tenant-a", false, []string{"ml-pipelines:write"}, "u", "u@a")
	if tenant.ActingFor("tenant-b").TenantID != "tenant-a" {
		t.Fatal("a tenant switched tenants")
	}

	// A super_admin acting for a tenant creates in that tenant's namespace.
	_, ml := newMLFixture()
	view, err := ml.Create(context.Background(), acting, mlInput())
	if err != nil {
		t.Fatal(err)
	}
	if view.TenantID != "tenant-b" || view.Namespace != domain.TenantNamespace("tenant-b") || view.CreatedBy != "root@example.com" {
		t.Fatalf("created = %+v", view.DataPipeline)
	}
}

func TestSecrets_EitherPipelineWritePermission(t *testing.T) {
	f, _ := newMLFixture()
	ctx := context.Background()
	if _, err := f.svc.PutSecret(ctx, scope(t, "tenant-a", false, "ml-pipelines:write"), "hf-token", map[string]string{"HF_TOKEN": "x"}); err != nil {
		t.Fatalf("ml-pipelines:write can't manage secrets: %v", err)
	}
	if _, err := f.svc.PutSecret(ctx, scope(t, "tenant-a", false, "ml-pipelines:execute"), "x", map[string]string{"K": "v"}); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("execute-only managed secrets: %v", err)
	}
}
