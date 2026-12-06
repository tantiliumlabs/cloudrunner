package postgres

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/services/auth-service/internal/domain/cloudspace"
)

const migrationsDir = "../../../migrations"

// Runs against a real, disposable Postgres: TEST_DATABASE_URL=postgres://...
// Skipped otherwise. Each test gets its own schema.
func openTestDB(t *testing.T) (*bun.DB, *sql.DB) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	schema := fmt.Sprintf("auth_test_%d", time.Now().UnixNano())
	admin := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	if _, err := admin.ExecContext(ctx, `CREATE SCHEMA `+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = admin.ExecContext(context.Background(), `DROP SCHEMA `+schema+` CASCADE`)
		admin.Close()
	})
	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn), pgdriver.WithConnParams(map[string]interface{}{"search_path": schema})))
	t.Cleanup(func() { sqlDB.Close() })

	_ = goose.SetDialect("postgres")
	goose.SetLogger(goose.NopLogger())
	if err := goose.UpContext(ctx, sqlDB, migrationsDir); err != nil {
		t.Fatalf("migrate up: %v", err)
	}
	return bun.NewDB(sqlDB, pgdialect.New()), sqlDB
}

func TestCloudSpaceSettingsMigrationIsReversible(t *testing.T) {
	_, sqlDB := openTestDB(t)
	ctx := context.Background()
	if err := goose.DownToContext(ctx, sqlDB, migrationsDir, 30); err != nil {
		t.Fatalf("down to 030: %v", err)
	}
	if err := goose.UpContext(ctx, sqlDB, migrationsDir); err != nil {
		t.Fatalf("up again: %v", err)
	}
}

// A binary built before migration 031 inserts only the old columns; the row
// must still be valid and read back with the defaults.
func TestLegacyInsertGetsSettingDefaults(t *testing.T) {
	db, sqlDB := openTestDB(t)
	ctx := context.Background()
	id := uuid.New()
	if _, err := sqlDB.ExecContext(ctx,
		`INSERT INTO cloudspaces (id, space_name, cpu, memory) VALUES ($1, 'legacy', 0, 0)`, id); err != nil {
		t.Fatalf("legacy insert: %v", err)
	}
	cs, err := NewCloudSpaceRepository(db).GetByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if cs.Provider != "aws" || cs.Region != "" || cs.BudgetCurrency != "GBP" || cs.BudgetMode != "alert" ||
		cs.BudgetCapCents != nil || !reflect.DeepEqual(cs.BudgetAlertPcts, []int{80, 100}) {
		t.Fatalf("unexpected defaults: %+v", cs)
	}
}

func TestCloudSpaceSettingsRoundTrip(t *testing.T) {
	db, _ := openTestDB(t)
	ctx := context.Background()
	repo := NewCloudSpaceRepository(db)

	// Created the way pre-settings handlers do: no settings fields at all.
	cs := &cloudspace.CloudSpace{SpaceName: "plain"}
	if err := repo.Create(ctx, cs); err != nil {
		t.Fatalf("create without settings: %v", err)
	}

	cap, rate, mins := int64(60000), int64(7500), 9
	if err := (cloudspace.SettingsPatch{
		Region:                    ptrTo("eu-west-2"),
		BudgetCapCents:            &cap,
		BudgetAlertPcts:           []int{50, 80, 100},
		ReportHourlyRateCents:     &rate,
		ReportManualDeployMinutes: &mins,
	}).Apply(cs); err != nil {
		t.Fatal(err)
	}
	if err := repo.Update(ctx, cs); err != nil {
		t.Fatalf("update: %v", err)
	}
	got, err := repo.GetByID(ctx, cs.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Region != "eu-west-2" || *got.BudgetCapCents != 60000 || *got.ReportHourlyRateCents != 7500 ||
		*got.ReportManualDeployMinutes != 9 || got.ReportManualIncidentMinutes != nil ||
		!reflect.DeepEqual(got.BudgetAlertPcts, []int{50, 80, 100}) {
		t.Fatalf("round trip lost data: %+v", got)
	}

	// The CHECK constraint backs up the handler's validation.
	if _, err := db.NewUpdate().Model((*cloudspace.CloudSpace)(nil)).
		Set("budget_mode = 'delete_everything'").Where("id = ?", cs.ID).Exec(ctx); err == nil {
		t.Fatal("an invalid budget_mode must be rejected by the database")
	}
}

func ptrTo[T any](v T) *T { return &v }
