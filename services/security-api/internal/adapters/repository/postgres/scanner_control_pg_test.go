package postgres

import (
	"context"
	"database/sql"
	"os"
	"testing"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/services/security-api/internal/core/domain"
)

// Runs only with SCANNER_PG_TEST_DSN set (a throwaway database).
func TestScannerControl_RealPostgres(t *testing.T) {
	dsn := os.Getenv("SCANNER_PG_TEST_DSN")
	if dsn == "" {
		t.Skip("SCANNER_PG_TEST_DSN not set")
	}
	ctx := context.Background()
	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn)))
	defer sqlDB.Close()
	_ = goose.SetDialect("postgres")
	if err := goose.UpContext(ctx, sqlDB, "../../../../migrations"); err != nil {
		t.Fatal(err)
	}
	repo := NewScannerControlRepository(bun.NewDB(sqlDB, pgdialect.New()))

	got, err := repo.GetScannerControl(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got.Schedule.StartTime != "10:00" || len(got.Schedule.Days) != 5 || got.Override != nil {
		t.Fatalf("seeded default: %+v", got)
	}

	until := time.Now().Add(time.Hour).UTC().Truncate(time.Microsecond)
	got.Schedule.Days = []time.Weekday{0, 6}
	got.Schedule.Timezone = "Europe/London"
	got.Override = &domain.ScannerOverride{Mode: "run", Until: until, By: "a@b.c"}
	got.UpdatedBy = "a@b.c"
	got.UpdatedAt = time.Now()
	if err := repo.SaveScannerControl(ctx, got); err != nil {
		t.Fatal(err)
	}
	back, _ := repo.GetScannerControl(ctx)
	if len(back.Schedule.Days) != 2 || back.Schedule.Days[1] != 6 || back.Override == nil || !back.Override.Until.Equal(until) || back.Schedule.Timezone != "Europe/London" {
		t.Fatalf("round trip: %+v %+v", back, back.Override)
	}
	back.Override = nil
	if err := repo.SaveScannerControl(ctx, back); err != nil {
		t.Fatal(err)
	}
	if again, _ := repo.GetScannerControl(ctx); again.Override != nil {
		t.Fatalf("override should be cleared")
	}
}
