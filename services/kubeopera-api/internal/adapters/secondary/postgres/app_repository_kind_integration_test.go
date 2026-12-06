package postgres

import (
	"context"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

func TestAppRepositoryKinds(t *testing.T) {
	db := openTestDB(t)
	repo := NewAppRepository(db)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)

	newApp := func(id, name string, kind models.AppKind, w *models.Workload) *models.App {
		return &models.App{
			ID: id, Name: name, Namespace: name, Cluster: "acme", Status: models.AppStatusCreating, Health: models.HealthHealthy,
			TenantID: "tenant-a", CloudSpaceID: "cs-1", CreatedAt: now, UpdatedAt: now, Kind: kind, Workload: w,
		}
	}
	web := newApp("app-web", "shop", "", nil)
	cron := newApp("app-cron", "report", models.AppKindCron,
		models.ApplyWorkloadDefaults(models.AppKindCron, &models.Workload{Schedule: "0 2 * * *", TimeZone: "Europe/London"}))
	for _, app := range []*models.App{web, cron} {
		if err := repo.Create(ctx, app); err != nil {
			t.Fatal(err)
		}
	}

	got, err := repo.FindByID(ctx, "app-web", "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != models.AppKindWeb || got.Workload != nil {
		t.Fatalf("web app read back as %q with workload %+v", got.Kind, got.Workload)
	}

	got, err = repo.FindByID(ctx, "app-cron", "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != models.AppKindCron || got.Workload == nil || got.Workload.Schedule != "0 2 * * *" || *got.Workload.Retries != 2 {
		t.Fatalf("cron app read back: %q %+v", got.Kind, got.Workload)
	}

	crons, total, err := repo.FindAll(ctx, ports.AppFilter{TenantID: "tenant-a", Kind: "cron"})
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(crons) != 1 || crons[0].ID != "app-cron" || crons[0].Workload.TimeZone != "Europe/London" {
		t.Fatalf("kind filter: total %d, %+v", total, crons)
	}
	all, total, err := repo.FindAll(ctx, ports.AppFilter{TenantID: "tenant-a"})
	if err != nil || total != 2 || len(all) != 2 {
		t.Fatalf("no filter: total %d, %d apps, %v", total, len(all), err)
	}

	// Update stores the new workload but never the kind.
	got.Workload.Suspended = true
	got.Kind = models.AppKindWorker
	if err := repo.Update(ctx, got, "tenant-a"); err != nil {
		t.Fatal(err)
	}
	got, err = repo.FindByID(ctx, "app-cron", "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != models.AppKindCron || !got.Workload.Suspended {
		t.Fatalf("after update: %q %+v", got.Kind, got.Workload)
	}
}

func TestAppRepositoryImageSourceFilters(t *testing.T) {
	db := openTestDB(t)
	repo := NewAppRepository(db)
	ctx := context.Background()
	create := func(id string, kind models.AppKind, w *models.Workload) {
		t.Helper()
		app := &models.App{ID: id, Name: id, Cluster: "c", Namespace: id, TenantID: "image-source-test", CloudSpaceID: "cs", Status: models.AppStatusRunning, Health: models.HealthHealthy, Image: "i:1", Kind: kind, Workload: w, CreatedAt: time.Now(), UpdatedAt: time.Now()}
		if err := repo.Create(ctx, app); err != nil {
			t.Fatal(err)
		}
	}
	create("src-web", models.AppKindWeb, nil)
	create("src-plain", models.AppKindWorker, &models.Workload{})
	create("src-follow-a", models.AppKindWorker, &models.Workload{SourceAppID: "src-web"})
	create("src-follow-b", models.AppKindCron, &models.Workload{SourceAppID: "src-other", Schedule: "0 2 * * *"})

	ids := func(f ports.AppFilter) string {
		t.Helper()
		f.TenantID = "image-source-test"
		apps, total, err := repo.FindAll(ctx, f)
		if err != nil {
			t.Fatal(err)
		}
		got := []string{}
		for _, a := range apps {
			got = append(got, a.ID)
		}
		sort.Strings(got)
		if total != len(got) {
			t.Fatalf("total %d, listed %v", total, got)
		}
		return strings.Join(got, ",")
	}
	if got := ids(ports.AppFilter{}); got != "src-follow-a,src-follow-b,src-plain,src-web" {
		t.Fatalf("no filter: %s", got)
	}
	if got := ids(ports.AppFilter{SourceAppID: "src-web"}); got != "src-follow-a" {
		t.Fatalf("source filter: %s", got)
	}
	if got := ids(ports.AppFilter{HasImageSource: true}); got != "src-follow-a,src-follow-b" {
		t.Fatalf("has source: %s", got)
	}

	create("src-consumer", models.AppKindQueueWorker, &models.Workload{Queue: &models.QueueTrigger{Name: "q", ManagedQueueID: "broker"}})
	if got := ids(ports.AppFilter{ManagedQueueID: "broker"}); got != "src-consumer" {
		t.Fatalf("managed queue filter: %s", got)
	}
}
