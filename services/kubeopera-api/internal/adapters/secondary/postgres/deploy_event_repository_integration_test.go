package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	_ "github.com/lib/pq"
	"github.com/pressly/goose/v3"

	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/models"
	"github.com/tantiliumlabs/cloudrunner/services/kubeopera-api/internal/domain/ports"
)

const migrationsDir = "../../../../migrations"

// Runs against a real, disposable Postgres: TEST_DATABASE_URL=postgres://...
// Skipped otherwise. Each test gets its own schema.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("kapi_test_%d", time.Now().UnixNano())
	admin, err := sql.Open("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
		admin.Close()
	})
	u, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	db, err := sql.Open("postgres", u.String())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	t.Cleanup(func() { db.Close() })

	_ = goose.SetDialect("postgres")
	goose.SetLogger(goose.NopLogger())
	for _, step := range []func() error{
		func() error { return goose.UpContext(ctx, db, migrationsDir) },
		func() error { return goose.DownToContext(ctx, db, migrationsDir, 6) },
		func() error { return goose.UpContext(ctx, db, migrationsDir) },
	} {
		if err := step(); err != nil {
			t.Fatalf("migrations: %v", err)
		}
	}
	return db
}

func TestDeployEventRepository(t *testing.T) {
	db := openTestDB(t)
	repo := NewDeployEventRepository(db)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)

	record := func(app, tenant, space string, kind models.DeployKind, at time.Time, detail map[string]any) {
		t.Helper()
		if err := repo.Record(ctx, &models.DeployEvent{
			AppID: app, AppName: app, TenantID: tenant, CloudSpaceID: space, Kind: kind,
			Image: app + ":" + string(kind), ActorKind: models.ActorUser, ActorEmail: "maya@acme.test",
			Detail: detail, CreatedAt: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	record("api", "tenant-a", "cs-1", models.DeployKindCreate, base, nil)
	record("api", "tenant-a", "cs-1", models.DeployKindRollback, base.Add(10*time.Minute), map[string]any{"to_revision": 3})
	record("web", "tenant-a", "cs-2", models.DeployKindUpdate, base.Add(20*time.Minute), nil)
	record("other", "tenant-b", "cs-9", models.DeployKindUpdate, base.Add(30*time.Minute), nil)

	all, err := repo.List(ctx, ports.DeployEventFilter{TenantID: "tenant-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 || all[0].AppID != "web" || all[2].Kind != models.DeployKindCreate {
		t.Fatalf("want tenant-a's 3 events newest first, got %d", len(all))
	}

	space, err := repo.List(ctx, ports.DeployEventFilter{TenantID: "tenant-a", CloudSpaceID: "cs-1", Since: base.Add(5 * time.Minute)})
	if err != nil {
		t.Fatal(err)
	}
	if len(space) != 1 || space[0].Kind != models.DeployKindRollback || space[0].Detail["to_revision"] != float64(3) {
		t.Fatalf("cloudspace+since filter wrong: %+v", space)
	}

	staff, err := repo.List(ctx, ports.DeployEventFilter{Limit: 2})
	if err != nil || len(staff) != 2 || staff[0].AppID != "other" {
		t.Fatalf("unscoped list with limit: %v %d", err, len(staff))
	}

	latest, err := repo.LatestByApp(ctx, "tenant-a", []string{"api", "web", "other"})
	if err != nil {
		t.Fatal(err)
	}
	if len(latest) != 2 || latest["api"].Kind != models.DeployKindRollback || latest["other"] != nil {
		t.Fatalf("latest by app wrong or leaked across tenants: %+v", latest)
	}
	empty, err := repo.LatestByApp(ctx, "tenant-a", nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("no app IDs should return an empty map: %v", err)
	}
}

func TestDeployEventTypesAndPaging(t *testing.T) {
	db := openTestDB(t)
	repo := NewDeployEventRepository(db)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour).UTC().Truncate(time.Second)
	step := 0
	record := func(app string, kind models.DeployKind, image string, detail map[string]any) {
		t.Helper()
		step++
		if err := repo.Record(ctx, &models.DeployEvent{
			AppID: app, AppName: app, TenantID: "tenant-a", CloudSpaceID: "cs-1", Kind: kind,
			Image: image, Version: "1", ActorKind: models.ActorUser, Detail: detail,
			CreatedAt: base.Add(time.Duration(step) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	record("gone_app", models.DeployKindCreate, "a:1", nil)                                         // new_app
	record("gone_app", models.DeployKindUpdate, "a:1", nil)                                         // settings
	record("gone_app", models.DeployKindUpdate, "a:2", nil)                                         // new_version
	record("gone_app", models.DeployKindImage, "a:3", nil)                                          // new_version
	record("gone_app", models.DeployKindRollback, "a:2", nil)                                       // rollback
	record("gone_app", models.DeployKindScale, "a:2", nil)                                          // scale
	record("gone_app", models.DeployKindDelete, "a:2", nil)                                         // removed
	record("old_app", models.DeployKindUpdate, "b:9", map[string]any{"changed": []string{"image"}}) // new_version: no earlier event
	record("older", models.DeployKindUpdate, "c:1", nil)                                            // settings: no earlier event

	if _, err := db.ExecContext(ctx, `INSERT INTO apps (id, name, status, health, cluster, namespace, version, image)
		VALUES ('old_app', 'old_app', 'running', 'healthy', 'c', 'n', '1', 'b:9')`); err != nil {
		t.Fatal(err)
	}

	all, err := repo.List(ctx, ports.DeployEventFilter{TenantID: "tenant-a"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]models.ChangeType{}
	for i := len(all) - 1; i >= 0; i-- {
		got[all[i].AppID] = append(got[all[i].AppID], all[i].ChangeType)
	}
	want := []models.ChangeType{models.ChangeNewApp, models.ChangeSettings, models.ChangeNewVersion, models.ChangeNewVersion, models.ChangeRollback, models.ChangeScale, models.ChangeRemoved}
	if fmt.Sprint(got["gone_app"]) != fmt.Sprint(want) {
		t.Fatalf("types = %v, want %v", got["gone_app"], want)
	}
	if got["old_app"][0] != models.ChangeNewVersion || got["older"][0] != models.ChangeSettings {
		t.Fatalf("no earlier event: %v", got)
	}
	if all[2].AppID != "gone_app" || !all[2].AppDeleted || all[1].AppDeleted {
		t.Fatalf("app_deleted wrong: %+v %+v", all[2], all[1])
	}
	if third := all[6]; third.PreviousImage != "a:1" || third.Image != "a:2" {
		t.Fatalf("previous image: %+v", third)
	}

	// The previous image still comes from before the time window.
	recent, err := repo.List(ctx, ports.DeployEventFilter{TenantID: "tenant-a", AppSearch: "GONE_", Since: base.Add(3 * time.Minute), Until: base.Add(4 * time.Minute)})
	if err != nil || len(recent) != 1 || recent[0].ChangeType != models.ChangeNewVersion || recent[0].PreviousImage != "a:1" {
		t.Fatalf("window: %v %+v", err, recent)
	}
	// "%" in a search is a literal, not a wildcard.
	if none, err := repo.List(ctx, ports.DeployEventFilter{TenantID: "tenant-a", AppSearch: "gone%"}); err != nil || len(none) != 0 {
		t.Fatalf("search wildcard: %v %d", err, len(none))
	}

	page2, err := repo.List(ctx, ports.DeployEventFilter{TenantID: "tenant-a", ChangeTypes: []models.ChangeType{models.ChangeNewVersion}, Limit: 2, Offset: 2})
	if err != nil || len(page2) != 1 {
		t.Fatalf("second page of 3 new versions: %v %d", err, len(page2))
	}

	summary, err := repo.Summarize(ctx, ports.DeployEventFilter{TenantID: "tenant-a", ChangeTypes: []models.ChangeType{models.ChangeScale}})
	if err != nil {
		t.Fatal(err)
	}
	if summary.Deploys != 5 || summary.OnDeletedApps != 4 || summary.OtherChanges != 4 || summary.ByType[models.ChangeNewVersion] != 3 {
		t.Fatalf("summary: %+v", summary)
	}
	if n, err := repo.CountDeploys(ctx, "tenant-a", "cs-1", base, base.Add(time.Hour)); err != nil || n != 5 {
		t.Fatalf("count deploys: %v %d", err, n)
	}
	if n := summary.Matching([]models.ChangeType{models.ChangeSettings, models.ChangeRollback}); n != 3 {
		t.Fatalf("matching: %d", n)
	}
}
