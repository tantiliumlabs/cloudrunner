package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/agentruntime"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/messaging/rabbitmq"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/platform"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/notification"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/incident-manager/internal/core/services"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
	"go.uber.org/zap"
)

const dbSchema = "incidents"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	databaseURL := mustEnv("DATABASE_URL")
	databaseURL = ensureSearchPath(databaseURL, dbSchema)
	amqpURL := os.Getenv("RABBITMQ_URL")
	port := envOr("PORT", "8090")
	slackWebhook    := os.Getenv("SLACK_WEBHOOK_URL")
	pdKey           := os.Getenv("PAGERDUTY_INTEGRATION_KEY")
	webhookURL      := os.Getenv("WEBHOOK_URL")
	webhookSecret   := os.Getenv("WEBHOOK_SECRET")
	// APP_INCIDENTS=on consumes kubeopera-api's app.signal/app.deployed into
	// incidents linked to the tenant's app. Anything else keeps it off.
	appIncidents    := os.Getenv("APP_INCIDENTS") == "on"

	// ─── Database ───────────────────────────────────────────────────────────────
	sqldb := sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(databaseURL)))
	defer sqldb.Close()

	waitForDB(ctx, sqldb)

	if err := ensureSchema(ctx, sqldb, dbSchema); err != nil {
		log.Fatalf("ensure schema: %v", err)
	}

	migrationsDir := envOr("MIGRATIONS_DIR", "migrations")
	if err := goose.SetDialect("postgres"); err != nil {
		log.Fatalf("goose dialect: %v", err)
	}
	if err := goose.Up(sqldb, migrationsDir); err != nil {
		log.Fatalf("goose up: %v", err)
	}

	db := bun.NewDB(sqldb, pgdialect.New())
	repo := postgres.New(db)

	// ─── Optional notifiers (fan-out to all configured channels) ────────────────
	slackN := notification.NewSlackNotifier(slackWebhook)
	pdN    := notification.NewPagerDutyNotifier(pdKey)
	hookN  := notification.NewWebhookNotifier(webhookURL, webhookSecret)
	notifier := notification.NewMultiNotifier(slackN, pdN, hookN)
	if slackN != nil   { log.Println("[notify] Slack webhook configured") }
	if pdN != nil      { log.Println("[notify] PagerDuty integration configured") }
	if hookN != nil    { log.Println("[notify] generic webhook configured") }

	// ─── Services ────────────────────────────────────────────────────────────────
	incidentSvc := services.NewIncidentService(repo, notifier)
	zapLog, _ := zap.NewProduction()
	runbookSvc := services.NewRunbookService(repo, zapLog)
	correlationSvc := services.NewCorrelationService(incidentSvc, repo)
	var appHandlers *rabbitmq.AppHandlers
	if appIncidents {
		signals := services.NewAppSignalService(incidentSvc, repo, repo)
		// Optional: have an agent investigate failures that are predicted.
		if c := agentruntime.New(os.Getenv("AGENT_RUNTIME_URL"), os.Getenv("AGENT_RUNTIME_INTERNAL_KEY")); c != nil {
			signals.WithAgents(c)
			log.Println("[incidents] agent investigations enabled")
		}
		appHandlers = newAppHandlers(signals)
		log.Println("[consumer] app incidents enabled (apps.events)")
	}

	// ─── RabbitMQ Consumer ───────────────────────────────────────────────────────
	// Runs its own reconnect loop: a refused/dropped connection (e.g. RabbitMQ
	// not yet ready when this pod starts) must not permanently strand the
	// service in HTTP-only mode for the rest of the process lifetime.
	if amqpURL != "" {
		go runConsumerWithReconnect(ctx, amqpURL, correlationSvc, appHandlers)
	}

	// ─── HTTP Server ──────────────────────────────────────────────────────────────
	jwtCfg := authmiddleware.NewJWTConfig(os.Getenv("JWT_SECRET"), os.Getenv("AUTH_JWT_ACCESS_SECRET"))
	if len(jwtCfg.Secrets) == 0 {
		log.Fatal("JWT_SECRET (or AUTH_JWT_ACCESS_SECRET) is required")
	}
	h := handler.New(incidentSvc, runbookSvc, repo, jwtCfg).WithAppIncidents(repo).WithIncidentReports(repo)

	// REMEDIATIONS=on proposes fixes for app incidents and applies the
	// approved ones through kubeopera-api's internal routes.
	if os.Getenv("REMEDIATIONS") == "on" {
		apiURL, apiKey := os.Getenv("KUBEOPERA_API_BASE_URL"), os.Getenv("INTERNAL_API_KEY")
		if apiURL == "" || apiKey == "" {
			log.Println("[remediations] REMEDIATIONS=on needs KUBEOPERA_API_BASE_URL and INTERNAL_API_KEY; incident fixes stay off")
		} else {
			window := time.Duration(envInt("REMEDIATION_VERIFY_MINUTES", 10)) * time.Minute
			fixes := services.NewRemediationService(repo, repo, repo, platform.New(apiURL, apiKey), window)
			h.WithRemediations(fixes)
			go fixes.RunVerifier(ctx, 30*time.Second)
			log.Printf("[remediations] incident fixes enabled (verify for %s)", window)
		}
	}
	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      h.Router(),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		log.Printf("[server] incident-manager listening on :%s", port)
		if listenErr := srv.ListenAndServe(); listenErr != nil && listenErr != http.ErrServerClosed {
			log.Fatalf("listen: %v", listenErr)
		}
	}()

	<-ctx.Done()
	log.Println("[server] shutting down...")
	stop()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()
	if shutdownErr := srv.Shutdown(shutdownCtx); shutdownErr != nil {
		log.Printf("[server] shutdown error: %v", shutdownErr)
	}
	log.Println("[server] stopped")
}

// runConsumerWithReconnect keeps a RabbitMQ consumer alive for the life of
// ctx, reconnecting with backoff whenever the connection can't be
// established or drops mid-run (e.g. broker restart, transient network
// blip). Runs until ctx is cancelled.
func runConsumerWithReconnect(ctx context.Context, amqpURL string, correlationSvc *services.CorrelationService, appHandlers *rabbitmq.AppHandlers) {
	backoff := 500 * time.Millisecond
	const maxBackoff = 30 * time.Second

	for {
		if ctx.Err() != nil {
			return
		}

		consumer, err := rabbitmq.NewConsumer(amqpURL, func(msgCtx context.Context, msg rabbitmq.AnomalyMessage) error {
			severity := domain.Severity(msg.Severity)
			if severity == "" {
				severity = domain.SeverityMedium
			}
			return correlationSvc.ProcessAnomaly(msgCtx, msg.ClusterID, msg.Metric, msg.Namespace, msg.Resource, severity)
		}, func(msgCtx context.Context, msg rabbitmq.SecurityPostureMessage) error {
			return correlationSvc.ProcessSecurityPosture(
				msgCtx, msg.ClusterID,
				msg.Vulnerabilities.CriticalCount, msg.Vulnerabilities.HighCount,
				msg.Compliance.FailingWorkloads, msg.OverallScore,
			)
		}, appHandlers)
		if err != nil {
			log.Printf("[warn] RabbitMQ consumer unavailable: %v — retrying in %s", err, backoff)
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			if backoff < maxBackoff {
				backoff *= 2
				if backoff > maxBackoff {
					backoff = maxBackoff
				}
			}
			continue
		}

		log.Println("[consumer] RabbitMQ consumer connected")
		backoff = 500 * time.Millisecond

		startErr := consumer.Start(ctx)
		consumer.Close()
		if ctx.Err() != nil {
			return
		}
		if startErr != nil {
			log.Printf("[consumer] stopped: %v — reconnecting", startErr)
		} else {
			log.Println("[consumer] stopped — reconnecting")
		}

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

// newAppHandlers maps apps.events messages onto AppSignalService.
func newAppHandlers(svc *services.AppSignalService) *rabbitmq.AppHandlers {
	return &rabbitmq.AppHandlers{
		Signal: func(ctx context.Context, msg rabbitmq.AppSignalMessage) error {
			evidence := make([]domain.Evidence, 0, len(msg.Evidence))
			for _, e := range msg.Evidence {
				evidence = append(evidence, domain.Evidence{Kind: e.Kind, Label: e.Label, Ref: e.Ref})
			}
			return svc.ProcessSignal(ctx, services.AppSignal{
				SignalID: msg.SignalID, Kind: msg.Kind, Severity: msg.Severity,
				TenantID: msg.TenantID, CloudSpaceID: msg.CloudSpaceID, AppID: msg.AppID, AppName: msg.AppName,
				Namespace: msg.Namespace, Summary: msg.Summary, Evidence: evidence, DetectedAt: msg.DetectedAt,
			})
		},
		Deployed: func(ctx context.Context, msg rabbitmq.AppDeployedMessage) error {
			return svc.ProcessDeploy(ctx, domain.AppChange{
				EventID: msg.EventID, AppID: msg.AppID, AppName: msg.AppName, TenantID: msg.TenantID,
				CloudSpaceID: msg.CloudSpaceID, Kind: msg.Kind, Version: msg.Version, Image: msg.Image,
				CommitSHA: msg.Commit, ActorEmail: msg.Actor.Email, OccurredAt: msg.OccurredAt,
			})
		},
	}
}

func waitForDB(ctx context.Context, db *sql.DB) {
	backoff := 500 * time.Millisecond
	for {
		if err := db.PingContext(ctx); err == nil {
			return
		}
		select {
		case <-ctx.Done():
			log.Fatal("shutdown before database became ready")
		case <-time.After(backoff):
			if backoff < 5*time.Second {
				backoff *= 2
			}
		}
	}
}

func ensureSchema(ctx context.Context, db *sql.DB, schema string) error {
	_, err := db.ExecContext(ctx, fmt.Sprintf("CREATE SCHEMA IF NOT EXISTS %s", schema))
	return err
}

func ensureSearchPath(dsn, schema string) string {
	if strings.Contains(dsn, "search_path") {
		return dsn
	}
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	return fmt.Sprintf("%s%ssearch_path=%s", dsn, sep, schema)
}

func mustEnv(key string) string {
	v := os.Getenv(key)
	if v == "" {
		log.Fatalf("required env var %s is not set", key)
	}
	return v
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

func envInt(key string, def int) int {
	if n, err := strconv.Atoi(os.Getenv(key)); err == nil && n > 0 {
		return n
	}
	return def
}
