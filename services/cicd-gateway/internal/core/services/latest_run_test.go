package services

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
)

func TestListPipelinesWithLatestRun(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	ran := &domain.Pipeline{TenantID: "t1", Name: "ran"}
	never := &domain.Pipeline{TenantID: "t1", Name: "never"}
	other := &domain.Pipeline{TenantID: "t2", Name: "other"}
	for _, p := range []*domain.Pipeline{ran, never, other} {
		if err := f.repo.CreatePipeline(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for i, status := range []domain.RunStatus{domain.StatusFailed, domain.StatusSuccess} {
		r := &domain.PipelineRun{PipelineID: ran.ID, Status: status}
		if err := f.repo.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		r.StartedAt = now.Add(time.Duration(i) * time.Minute)
	}

	got, err := f.pipelines.ListPipelinesWithLatestRun(ctx, "t1", "", 1, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d pipelines, want 2 (t1 only)", len(got))
	}
	byName := map[string]PipelineWithLatestRun{}
	for _, p := range got {
		byName[p.Name] = p
	}
	if r := byName["ran"].LatestRun; r == nil || r.Status != domain.StatusSuccess {
		t.Fatalf("ran: latest run = %+v, want the newer success", r)
	}
	if byName["never"].LatestRun != nil {
		t.Fatalf("never: latest run = %+v, want nil", byName["never"].LatestRun)
	}

	// The JSON is the pipeline's own fields plus latest_run (null when none).
	b, _ := json.Marshal(byName["never"])
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	if v, ok := m["latest_run"]; !ok || v != nil {
		t.Fatalf("never: latest_run = %v (present %v), want null", v, ok)
	}
	if m["name"] != "never" {
		t.Fatalf("pipeline fields not inlined: %s", b)
	}
}
