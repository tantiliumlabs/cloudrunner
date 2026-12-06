package postgres

import (
	"context"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

func TestUsageRepositoryTotalsPerAppDayAndIgnoresRepeatWindows(t *testing.T) {
	db := openTestDB(t)
	repo := NewUsageRepository(db)
	ctx := context.Background()
	w1 := time.Date(2026, 11, 1, 23, 55, 0, 0, time.UTC)
	w2 := time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC)
	s := func(app string, at time.Time, cpu float64) models.UsageSample {
		return models.UsageSample{CloudSpaceID: "cs1", TenantID: "t1", HostNamespace: "vcluster-prod", AppID: app, AppName: "n-" + app,
			PeriodStart: at, PeriodSecs: 300, CPUCoreSeconds: cpu, MemGBSeconds: cpu * 2, Pods: 1}
	}
	if err := repo.RecordUsage(ctx, []models.UsageSample{s("a1", w1, 300), s("", w1, 30), s("a1", w2, 150)}); err != nil {
		t.Fatal(err)
	}
	// A second replica metering the same window changes nothing.
	if err := repo.RecordUsage(ctx, []models.UsageSample{s("a1", w2, 999)}); err != nil {
		t.Fatal(err)
	}
	// Another tenant's usage is never read.
	other := s("a9", w2, 500)
	other.TenantID = "t2"
	if err := repo.RecordUsage(ctx, []models.UsageSample{other}); err != nil {
		t.Fatal(err)
	}

	totals, cov, err := repo.UsageByAppDay(ctx, "t1", "cs1", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatal(err)
	}
	if len(totals) != 3 {
		t.Fatalf("totals %+v", totals)
	}
	if totals[2].AppID != "a1" || totals[2].CPUCoreSeconds != 150 || !totals[2].Day.Equal(w2) || totals[2].AppName != "n-a1" {
		t.Errorf("day 2 %+v", totals[2])
	}
	if cov.Windows != 2 || cov.WindowSecs != 300 || !cov.First.Equal(w1) || !cov.Last.Equal(w2) {
		t.Errorf("coverage %+v", cov)
	}
}

func TestUsageRepositoryDisk(t *testing.T) {
	repo := NewUsageRepository(openTestDB(t))
	ctx := context.Background()
	w := time.Date(2026, 11, 3, 10, 0, 0, 0, time.UTC)
	base := models.UsageSample{CloudSpaceID: "cs", TenantID: "t", HostNamespace: "vc", AppID: "q", AppName: "queue", PeriodSecs: 300, DiskGBSeconds: 1500, DiskSecs: 300}
	second := base
	second.PeriodStart = w.Add(5 * time.Minute)
	base.PeriodStart = w
	if err := repo.RecordUsage(ctx, []models.UsageSample{base, second}); err != nil {
		t.Fatal(err)
	}
	totals, _, err := repo.UsageByAppDay(ctx, "t", "cs", w.Add(-time.Hour), w.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(totals) != 1 || totals[0].DiskGBSeconds != 3000 || totals[0].DiskSecs != 600 {
		t.Fatalf("totals %+v", totals)
	}
}
