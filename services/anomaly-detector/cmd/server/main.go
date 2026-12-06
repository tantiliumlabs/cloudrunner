package main

import (
	"context"
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/http/handler"
	k8shealer "github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/kubernetes"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/messaging/rabbitmq"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/adapters/repository/postgres"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/domain"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/anomaly-detector/internal/core/services"
	"github.com/pressly/goose/v3"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"
)

const dbSchema = "anomaly"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	databaseURL := mustEnv("DATABASE_URL")
	databaseURL = ensureSearchPath(databaseURL, dbSchema)
	amqpURL := os.Getenv("RABBITMQ_URL")
	port := envOr("PORT", "8088")
	autoHeal := os.Getenv("AUTO_HEAL_ENABLED") == "true"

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

	// ─── Optional adapters ───────────────────────────────────────────────────────
	var publisher ports.EventPublisher
	if amqpURL != "" {
		pub, err := rabbitmq.NewPublisher(amqpURL)
		if err != nil {
			log.Printf("[warn] RabbitMQ publisher unavailable: %v", err)
		} else if pub != nil {
			publisher = pub
		}
	}

	var healer ports.Healer
	if k8sHealer, err := k8shealer.NewHealer(); err != nil {
		log.Printf("[warn] Kubernetes healer unavailable: %v — self-healing disabled", err)
	} else {
		healer = k8sHealer
	}

	// ─── Services ────────────────────────────────────────────────────────────────
	anomalySvc := services.NewAnomalyService(repo)
	healingSvc := services.NewHealingService(repo, healer, publisher)

	// ─── RabbitMQ Consumer ───────────────────────────────────────────────────────
	if amqpURL != "" {
		consumer, consumerErr := rabbitmq.NewConsumer(amqpURL, func(msgCtx context.Context, msg rabbitmq.AnomalyMessage) error {
			event := &domain.AnomalyEvent{
				ID:        uuid.New().String(),
				ClusterID: msg.ClusterID,
				Metric:    msg.Metric,
				Value:     msg.Value,
				ZScore:    msg.ZScore,
				Baseline:  msg.Baseline,
				Severity:  domain.Severity(msg.Severity),
				Namespace: msg.Namespace,
				Resource:  msg.Resource,
				Message:   msg.Message,
				DetectedAt: func() time.Time {
					if msg.DetectedAt.IsZero() {
						return time.Now().UTC()
					}
					return msg.DetectedAt
				}(),
			}
			if err := anomalySvc.RecordEvent(msgCtx, event); err != nil {
				return fmt.Errorf("record event: %w", err)
			}
			return healingSvc.Remediate(msgCtx, event, autoHeal)
		})
		if consumerErr != nil {
			log.Printf("[warn] RabbitMQ consumer unavailable: %v — HTTP-only mode", consumerErr)
		} else {
			go func() {
				if startErr := consumer.Start(ctx); startErr != nil && ctx.Err() == nil {
					log.Printf("[consumer] stopped: %v", startErr)
				}
				consumer.Close()
			}()
		}
	}

	// ─── HTTP Server ──────────────────────────────────────────────────────────────
	jwtCfg := authmiddleware.NewJWTConfig(os.Getenv("JWT_SECRET"), os.Getenv("AUTH_JWT_ACCESS_SECRET"))
	if len(jwtCfg.Secrets) == 0 {
		log.Fatal("JWT_SECRET (or AUTH_JWT_ACCESS_SECRET) is required")
	}
	h := handler.New(anomalySvc, healingSvc, jwtCfg)
	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      h.Router(),
		ReadTimeout:  30 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  120 * time.Second,
	}

	go func() {
		log.Printf("[server] anomaly-detector listening on :%s (auto-heal=%v)", port, autoHeal)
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
	if publisher != nil {
		publisher.Close()
	}
	log.Println("[server] stopped")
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
