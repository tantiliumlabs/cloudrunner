package services

import (
	"context"
	"testing"

	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/cicd-gateway/internal/core/ports"
)

type fakeNotifier struct{ got []ports.RunNotice }

func (f *fakeNotifier) NotifyRun(n ports.RunNotice) { f.got = append(f.got, n) }

func TestUpdateRun_NotifiesPlatformStatusChanges(t *testing.T) {
	f := newFixture(t)
	n := &fakeNotifier{}
	f.pipelines.WithNotifier(n)
	ctx := context.Background()
	start := func(tenant string) string {
		p := &domain.Pipeline{TenantID: tenant, Name: "svc"}
		if err := f.repo.CreatePipeline(ctx, p); err != nil {
			t.Fatal(err)
		}
		r := &domain.PipelineRun{PipelineID: p.ID}
		if err := f.pipelines.CreateRun(ctx, r); err != nil {
			t.Fatal(err)
		}
		return r.ID
	}
	platform, tenant := start(domain.PlatformTenantID), start("t1")
	for _, id := range []string{platform, tenant} {
		// The repeated "running" and the reason-only report change nothing.
		for _, u := range []domain.RunUpdate{
			{Status: domain.StatusRunning}, {Status: domain.StatusRunning},
			{StatusReason: "note"}, {Status: domain.StatusSuccess},
		} {
			if err := f.pipelines.UpdateRun(ctx, id, u); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(n.got) != 2 {
		t.Fatalf("%d notices, want 2 (platform run started and succeeded)", len(n.got))
	}
	for i, want := range [][2]domain.RunStatus{
		{domain.StatusQueued, domain.StatusRunning}, {domain.StatusRunning, domain.StatusSuccess},
	} {
		if g := n.got[i]; g.Run.ID != platform || g.Previous != want[0] || g.Run.Status != want[1] {
			t.Errorf("notice %d: run %s %s -> %s, want %v", i, g.Run.ID, g.Previous, g.Run.Status, want)
		}
	}
}
