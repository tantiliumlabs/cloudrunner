package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

func TestAppRunRepository(t *testing.T) {
	repo := NewAppRunRepository(openTestDB(t))
	ctx := context.Background()
	start := time.Now().Add(-time.Hour).UTC().Truncate(time.Millisecond)
	run := &models.AppRun{ID: "uid-1", AppID: "app-1", TenantID: "tenant-a", JobName: "report-1", Trigger: models.TriggerManual, TriggeredBy: "maya@acme.test", Status: models.RunRunning, StartedAt: start, Attempts: 1, Revision: "busybox:1"}

	if finished, err := repo.Upsert(ctx, run); err != nil || finished {
		t.Fatalf("insert running: %v %v", finished, err)
	}
	run.Attempts = 2
	if finished, err := repo.Upsert(ctx, run); err != nil || finished {
		t.Fatalf("update running: %v %v", finished, err)
	}

	code := 137
	run.Finish(models.RunFailed, models.RunReasonOOMKilled, start.Add(time.Minute))
	run.ExitCode = &code
	if finished, err := repo.Upsert(ctx, run); err != nil || !finished {
		t.Fatalf("finish: %v %v", finished, err)
	}
	// Saved again by another sync, or changed after the fact: nothing happens.
	run.Finish(models.RunCancelled, models.RunReasonCancelled, start.Add(time.Hour))
	if finished, err := repo.Upsert(ctx, run); err != nil || finished {
		t.Fatalf("after finish: %v %v", finished, err)
	}

	got, err := repo.Find(ctx, "tenant-a", "app-1", "uid-1")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != models.RunFailed || got.Reason != models.RunReasonOOMKilled || *got.ExitCode != 137 || *got.DurationMS != 60000 || got.Attempts != 2 || got.Trigger != models.TriggerManual || got.TriggeredBy != "maya@acme.test" || got.Revision != "busybox:1" {
		t.Fatalf("found: %+v", got)
	}
	if _, err := repo.Find(ctx, "tenant-b", "app-1", "uid-1"); err == nil {
		t.Fatal("found another tenant's run")
	}

	// A run that's already finished when first seen counts as finishing now.
	second := &models.AppRun{ID: "uid-2", AppID: "app-1", TenantID: "tenant-a", JobName: "report-2", Trigger: models.TriggerSchedule, Status: models.RunRunning, StartedAt: start.Add(time.Minute)}
	second.Finish(models.RunSucceeded, "", start.Add(2*time.Minute))
	if finished, err := repo.Upsert(ctx, second); err != nil || !finished {
		t.Fatalf("first seen finished: %v %v", finished, err)
	}

	all, err := repo.List(ctx, ports.AppRunFilter{TenantID: "tenant-a", AppID: "app-1"})
	if err != nil || len(all) != 2 || all[0].ID != "uid-2" {
		t.Fatalf("list: %v %+v", err, all)
	}
	failed, err := repo.List(ctx, ports.AppRunFilter{TenantID: "tenant-a", AppID: "app-1", Status: "failed"})
	if err != nil || len(failed) != 1 || failed[0].ID != "uid-1" {
		t.Fatalf("filter: %v %+v", err, failed)
	}
	if other, err := repo.List(ctx, ports.AppRunFilter{TenantID: "tenant-b", AppID: "app-1"}); err != nil || len(other) != 0 {
		t.Fatalf("other tenant: %v %+v", err, other)
	}
}

func TestAppRunRepositoryRunsDuring(t *testing.T) {
	db := openTestDB(t)
	repo := NewAppRunRepository(db)
	ctx := context.Background()
	at := func(m int) time.Time { return time.Date(2026, 11, 3, 10, m, 0, 0, time.UTC) }
	save := func(id, app string, start time.Time, end *time.Time) {
		t.Helper()
		run := &models.AppRun{ID: id, AppID: app, TenantID: "t", JobName: id, Trigger: models.RunTrigger("manual"), Status: models.RunRunning, StartedAt: start, FinishedAt: end}
		if _, err := repo.Upsert(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	ends := func(m int) *time.Time { v := at(m); return &v }
	save("inside", "a", at(1), ends(2))
	save("spans", "a", at(4), ends(7))
	save("going", "b", at(3), nil)
	save("before", "a", at(0), ends(0))
	save("after", "a", at(5), ends(6))
	save("other-app", "c", at(1), ends(2))

	runs, err := repo.RunsDuring(ctx, []string{"a", "b"}, at(0).Add(time.Second), at(5))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, r := range runs {
		got[r.ID] = true
	}
	if len(got) != 3 || !got["inside"] || !got["spans"] || !got["going"] {
		t.Fatalf("runs %v", got)
	}
	if runs, err := repo.RunsDuring(ctx, nil, at(0), at(5)); err != nil || len(runs) != 0 {
		t.Fatalf("no apps: %v %v", runs, err)
	}
}

func TestAppRunRepositoryKeepsFirstRunningAt(t *testing.T) {
	repo := NewAppRunRepository(openTestDB(t))
	ctx := context.Background()
	start := time.Date(2026, 11, 5, 4, 0, 0, 0, time.UTC)
	first := start.Add(time.Minute)
	run := &models.AppRun{ID: "r", AppID: "a", TenantID: "t", JobName: "r", Trigger: models.RunTrigger("manual"), Status: models.RunRunning, StartedAt: start}
	for _, at := range []*time.Time{nil, &first, nil} { // pods can be gone by a later sync
		run.RunningAt = at
		if _, err := repo.Upsert(ctx, run); err != nil {
			t.Fatal(err)
		}
	}
	got, err := repo.Find(ctx, "t", "a", "r")
	if err != nil {
		t.Fatal(err)
	}
	if got.RunningAt == nil || !got.RunningAt.Equal(first) {
		t.Fatalf("running_at %v", got.RunningAt)
	}
}
