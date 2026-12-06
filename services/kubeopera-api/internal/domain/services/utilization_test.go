package services

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
)

type utilUsage struct {
	meterUsage
	rows              []models.UtilizationRow
	tenant, space, ns string
	from, to          time.Time
	bucket            int
}

func (u *utilUsage) Utilization(_ context.Context, tenant, space, ns string, from, to time.Time, bucket int) ([]models.UtilizationRow, error) {
	u.tenant, u.space, u.ns, u.from, u.to, u.bucket = tenant, space, ns, from, to, bucket
	return u.rows, nil
}

func TestUtilizationAveragesOverTheWholeBucket(t *testing.T) {
	b0 := time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC)
	b1 := b0.Add(time.Hour)
	usage := &utilUsage{rows: []models.UtilizationRow{
		// 12 windows of 300s in the hour; web was there for all, the overhead too.
		{Bucket: b0, Key: "a1", Label: "web", CPUCoreSeconds: 2 * 3600, MemGBSeconds: 4 * 3600, CPUUsedCoreSeconds: 0.5 * 3600, MemUsedGBSeconds: 1 * 3600, Windows: 12, MeasuredWindows: 12, WindowSecs: 300},
		{Bucket: b0, Key: "", Label: "", CPUCoreSeconds: 1 * 3600, MemGBSeconds: 1 * 3600, CPUUsedCoreSeconds: 0.25 * 3600, MemUsedGBSeconds: 0.5 * 3600, Windows: 12, MeasuredWindows: 12, WindowSecs: 300},
		// Next hour: a new app only for half the hour, and no usage measured.
		{Bucket: b1, Key: "a2", Label: "api", CPUCoreSeconds: 1 * 1800, MemGBSeconds: 2 * 1800, Windows: 6, WindowSecs: 300},
		{Bucket: b1, Key: "a1", Label: "web", CPUCoreSeconds: 2 * 3600, MemGBSeconds: 4 * 3600, Windows: 12, WindowSecs: 300},
	}}
	svc := NewUtilizationService(usage)
	svc.now = func() time.Time { return b1.Add(90 * time.Minute) }

	rep, err := svc.Utilization(context.Background(), "t1", "cs1", "vcluster-dev", "7d")
	if err != nil {
		t.Fatal(err)
	}
	if usage.tenant != "t1" || usage.space != "cs1" || usage.ns != "vcluster-dev" || usage.bucket != 3600 {
		t.Errorf("query %+v", usage)
	}
	if rep.GroupBy != "app" || len(rep.Buckets) != 2 || !rep.UsageMeasured {
		t.Fatalf("report %+v", rep)
	}
	labels := []string{}
	for _, s := range rep.Series {
		labels = append(labels, s.Label)
	}
	if len(labels) != 3 || labels[0] != "api" || labels[1] != "web" || labels[2] != SharedUsageLabel {
		t.Fatalf("series order %v", labels)
	}
	api, web := rep.Series[0], rep.Series[1]
	if p := web.Points[0]; p.CPUReservedCores != 2 || p.MemReservedGB != 4 || *p.CPUUsedCores != 0.5 || *p.MemUsedGB != 1 {
		t.Errorf("web hour 1 = %+v", p)
	}
	if p := api.Points[0]; p.CPUReservedCores != 0.5 || p.CPUUsedCores != nil {
		t.Errorf("api half an hour, unmeasured = %+v (want 0.5 cores averaged over the hour, used unknown)", p)
	}
}

func TestUtilizationGroupsByEnvironmentAndChecksTheRange(t *testing.T) {
	usage := &utilUsage{rows: []models.UtilizationRow{
		{Bucket: time.Date(2026, 11, 15, 10, 0, 0, 0, time.UTC), Key: "vcluster-dev", Label: "vcluster-dev", CPUCoreSeconds: 300, Windows: 1, WindowSecs: 300},
	}}
	svc := NewUtilizationService(usage)
	rep, err := svc.Utilization(context.Background(), "t1", "cs1", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if rep.GroupBy != "environment" || rep.Range != "24h" || rep.BucketSecs != 300 || rep.Series[0].Label != "vcluster-dev" || rep.UsageMeasured {
		t.Errorf("report %+v", rep)
	}
	// One environment measured and the other not: the other is unknown, not zero.
	b := time.Date(2026, 11, 15, 11, 0, 0, 0, time.UTC)
	usage.rows = []models.UtilizationRow{
		{Bucket: b, Key: "vcluster-dev", Label: "vcluster-dev", CPUCoreSeconds: 300, CPUUsedCoreSeconds: 30, Windows: 1, MeasuredWindows: 1, WindowSecs: 300},
		{Bucket: b, Key: "vcluster-stg", Label: "vcluster-stg", CPUCoreSeconds: 300, Windows: 1, WindowSecs: 300},
	}
	rep, err = svc.Utilization(context.Background(), "t1", "cs1", "", "24h")
	if err != nil {
		t.Fatal(err)
	}
	if rep.Series[0].Points[0].CPUUsedCores == nil || rep.Series[1].Points[0].CPUUsedCores != nil {
		t.Errorf("dev used %v, stg used %v; want measured and unknown", rep.Series[0].Points[0].CPUUsedCores, rep.Series[1].Points[0].CPUUsedCores)
	}

	if _, err := svc.Utilization(context.Background(), "t1", "cs1", "", "1y"); !errors.Is(err, ErrInvalidRange) {
		t.Errorf("err = %v, want ErrInvalidRange", err)
	}
}
