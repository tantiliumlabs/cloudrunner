package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/http/handler"
	authmw "github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/http/middleware"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/jaeger"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/keys"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/otlp"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/core/traces"
)

func env(k, def string) string {
	if v := strings.TrimSpace(os.Getenv(k)); v != "" {
		return v
	}
	return def
}

func main() {
	// Queries need a verified login token; there is no anonymous mode.
	jwtSecret := env("AUTH_JWT_ACCESS_SECRET", "")
	if jwtSecret == "" && env("AUTH_JWKS_URL", "") == "" {
		slog.Error("AUTH_JWT_ACCESS_SECRET or AUTH_JWKS_URL is required")
		os.Exit(1)
	}
	deps := handler.Deps{
		Traces: traces.New(jaeger.NewClient(env("JAEGER_URL", "http://localhost:16686"))),
		JWT:    authmw.NewJWTAuth(jwtSecret),
	}

	// Ingest is on when both the collector and the key check are configured.
	otlpURL := env("JAEGER_OTLP_URL", "")
	authURL := env("AUTH_SERVICE_BASE_URL", "")
	internalKey := env("INTERNAL_API_KEY", "")
	if otlpURL != "" && authURL != "" && internalKey != "" {
		deps.Keys = keys.NewChecker(authURL, internalKey)
		deps.Forward = otlp.NewForwarder(otlpURL)
		slog.Info("OTLP trace ingest enabled", "collector", otlpURL)
	} else {
		slog.Warn("OTLP trace ingest off: set JAEGER_OTLP_URL, AUTH_SERVICE_BASE_URL and INTERNAL_API_KEY")
	}

	srv := &http.Server{
		Addr:              ":" + env("PORT", "8102"),
		Handler:           handler.NewRouter(deps),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			slog.Error("server", "err", err)
			os.Exit(1)
		}
	}()
	<-ctx.Done()
	shutCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutCtx)
}
