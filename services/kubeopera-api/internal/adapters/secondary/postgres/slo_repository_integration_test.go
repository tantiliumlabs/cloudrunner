package postgres

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

func TestSLORepositoryRoundTrip(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	repo := NewSLORepository(db)
	now := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	slo := &models.SLO{ID: "s1", TenantID: "t1", CloudSpaceID: "cs-1", AppID: "app-1", AppName: "shop",
		Kind: models.SLOLatency, Target: 0.95, WindowDays: 30, LatencyThresholdMs: 500, Source: models.SLOSourceRequests,
		NotifyEmail: "a@x.io", Enabled: true, CreatedBy: "u1", CreatedAt: now, UpdatedAt: now}
	if err := repo.CreateSLO(ctx, slo); err != nil {
		t.Fatal(err)
	}
	dup := *slo
	dup.ID = "s2"
	if err := repo.CreateSLO(ctx, &dup); !errors.Is(err, ports.ErrSLOExists) {
		t.Fatalf("second latency SLO for the app: %v", err)
	}
	if _, err := repo.GetSLO(ctx, "t2", "s1"); !errors.Is(err, ports.ErrSLONotFound) {
		t.Fatalf("another tenant read it: %v", err)
	}
	slo.Target, slo.Enabled = 0.99, false
	if err := repo.UpdateSLO(ctx, slo); err != nil {
		t.Fatal(err)
	}
	got, err := repo.GetSLO(ctx, "t1", "s1")
	if err != nil || got.Target != 0.99 || got.Enabled || got.Kind != models.SLOLatency || got.LatencyThresholdMs != 500 {
		t.Fatalf("get: %+v %v", got, err)
	}
	if enabled, _ := repo.ListEnabledSLOs(ctx); len(enabled) != 0 {
		t.Fatal("a disabled SLO was listed for sampling")
	}

	samples := []models.SLOSample{
		{SLOID: "s1", Hour: now.Add(-2 * time.Hour), Good: 90, Total: 100, Source: models.SLOSourceRequests},
		{SLOID: "s1", Hour: now.Add(-time.Hour), Good: 99, Total: 100, Source: models.SLOSourceRequests},
	}
	if err := repo.RecordSLOSamples(ctx, samples); err != nil {
		t.Fatal(err)
	}
	// A replica recording the same hour again changes nothing.
	if err := repo.RecordSLOSamples(ctx, []models.SLOSample{{SLOID: "s1", Hour: now.Add(-time.Hour), Good: 1, Total: 1, Source: models.SLOSourceUptime}}); err != nil {
		t.Fatal(err)
	}
	read, err := repo.SLOSamples(ctx, []string{"s1"}, now.Add(-24*time.Hour), now)
	if err != nil || len(read) != 2 || read[1].Good != 99 {
		t.Fatalf("samples: %+v %v", read, err)
	}
	hours, err := repo.SampledHours(ctx, "s1", now.Add(-24*time.Hour), now)
	if err != nil || len(hours) != 2 || !hours[now.Add(-time.Hour).Unix()] {
		t.Fatalf("sampled hours: %v %v", hours, err)
	}

	if first, _ := repo.MarkDefaultsApplied(ctx, "app-1"); !first {
		t.Fatal("first defaults mark")
	}
	if first, _ := repo.MarkDefaultsApplied(ctx, "app-1"); first {
		t.Fatal("defaults marked twice")
	}
	period := now.Truncate(6 * time.Hour)
	if first, _ := repo.MarkSLOAlert(ctx, "s1", "critical", period); !first {
		t.Fatal("first alert mark")
	}
	if first, _ := repo.MarkSLOAlert(ctx, "s1", "critical", period); first {
		t.Fatal("alert marked twice in one period")
	}

	// Deleting the SLO takes its samples with it.
	if err := repo.DeleteSLO(ctx, "t1", "s1"); err != nil {
		t.Fatal(err)
	}
	if left, _ := repo.SLOSamples(ctx, []string{"s1"}, now.Add(-24*time.Hour), now); len(left) != 0 {
		t.Fatal("samples outlived their SLO")
	}
}

func TestUptimeCounts(t *testing.T) {
	db := openTestDB(t)
	ctx := context.Background()
	repo := NewUptimeRepository(db)
	m := time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC)
	var samples []models.UptimeSample
	for i := 0; i < 10; i++ {
		samples = append(samples, models.UptimeSample{AppID: "app-1", TenantID: "t1", CloudSpaceID: "cs-1", AppName: "shop", Minute: m.Add(time.Duration(i) * time.Minute), Up: i != 3})
	}
	if err := repo.RecordUptime(ctx, samples); err != nil {
		t.Fatal(err)
	}
	checks, up, err := repo.UptimeCounts(ctx, "app-1", m, m.Add(5*time.Minute))
	if err != nil || checks != 5 || up != 4 {
		t.Fatalf("counts: %d %d %v", checks, up, err)
	}
}
