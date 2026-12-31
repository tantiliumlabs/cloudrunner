package main

import (
	"context"
	"database/sql"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/http/authmiddleware"
	httphandler "github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/notify"
	promclient "github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/prometheus"
	pgrepo "github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/adapters/smtpmail"
	"github.com/tantiliumlabs/cloudrunner/services/slo-manager/internal/core/services"
)

func main() {
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	promURL := os.Getenv("PROMETHEUS_URL")
	if promURL == "" {
		promURL = "http://localhost:9090"
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8100"
	}

	// SLOs live in Postgres; without it the service can't do its job.
	if dbURL == "" {
		log.Fatal("DATABASE_URL is required")
	}
	sqlDB := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dbURL)))
	if err := sqlDB.Ping(); err != nil {
		log.Fatalf("database unreachable: %v", err)
	}
	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("goose: %v", err)
	}
	// goose's own version table is unqualified (no schema prefix), so
	// every service sharing this database's default search_path would
	// otherwise track migrations in the exact same table -- whichever
	// service's migrations ran first sets a "current version" that has
	// nothing to do with this service's own migration file, and its
	// real migration gets silently skipped as "already applied".
	goose.SetTableName("goose_db_version_slo_manager")
	if err := goose.Up(sqlDB, "migrations"); err != nil {
		log.Fatalf("database migration failed: %v", err)
	}
	db := bun.NewDB(sqlDB, pgdialect.New())

	prom := promclient.NewClient(promURL)
	svc := services.NewSLOService(pgrepo.NewSLORepository(db), prom)

	// On-call: email (through a notification service, or SMTP when none is
	// set) and/or a Slack incoming webhook.
	var oncall notify.All
	if to := splitList(os.Getenv("ONCALL_EMAILS")); len(to) > 0 {
		smtpCfg := smtpmail.Config{
			Host:     strings.TrimSpace(os.Getenv("SMTP_HOST")),
			Port:     strings.TrimSpace(os.Getenv("SMTP_PORT")),
			Username: os.Getenv("SMTP_USERNAME"),
			Password: os.Getenv("SMTP_PASSWORD"),
			From:     strings.TrimSpace(os.Getenv("SMTP_FROM")),
		}
		if base := strings.TrimSpace(os.Getenv("XENIA_BASE_URL")); base != "" {
			oncall = append(oncall, notify.Email{BaseURL: base, APIKey: os.Getenv("XENIA_API_KEY"), To: to})
		} else if smtpCfg.Enabled() {
			oncall = append(oncall, notify.SMTPEmail{Sender: smtpmail.New(smtpCfg), To: to})
		}
	}
	if hook := strings.TrimSpace(os.Getenv("ONCALL_SLACK_WEBHOOK_URL")); hook != "" {
		oncall = append(oncall, notify.Slack{WebhookURL: hook})
	}
	if len(oncall) > 0 {
		svc.WithNotifier(oncall, log.Printf)
	} else {
		svc.WithNotifier(nil, log.Printf)
		log.Printf("no on-call channel (ONCALL_EMAILS with XENIA_BASE_URL or SMTP_HOST/SMTP_FROM, or ONCALL_SLACK_WEBHOOK_URL); burn alerts are only logged")
	}

	jwtCfg := authmiddleware.NewJWTConfig(os.Getenv("JWT_SECRET"), os.Getenv("AUTH_JWT_ACCESS_SECRET"))
	if len(jwtCfg.Secrets) == 0 {
		log.Fatal("JWT_SECRET (or AUTH_JWT_ACCESS_SECRET) is required")
	}
	origins := splitList(os.Getenv("CORS_ALLOWED_ORIGINS"))
	router := httphandler.NewRouter(svc, jwtCfg, origins)

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go svc.Run(ctx)

	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			os.Exit(1)
		}
	}()

	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}

// splitList splits a comma-separated setting, dropping blanks.
func splitList(v string) []string {
	var out []string
	for _, p := range strings.Split(v, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}
