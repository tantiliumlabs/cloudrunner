package main

import (
	"context"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/adapters/http/authmiddleware"
	"github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/adapters/http/handler"
	promclient "github.com/tantiliumlabs/cloudrunner/services/apm-gateway/internal/adapters/prometheus"
)

func main() {
	promURL := os.Getenv("PROMETHEUS_URL")
	if promURL == "" {
		promURL = "http://localhost:9090"
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8101"
	}

	prom := promclient.NewClient(promURL)
	jwtCfg := authmiddleware.NewJWTConfig(os.Getenv("JWT_SECRET"), os.Getenv("AUTH_JWT_ACCESS_SECRET"))
	if len(jwtCfg.Secrets) == 0 {
		log.Fatal("JWT_SECRET (or AUTH_JWT_ACCESS_SECRET) is required")
	}
	var origins []string
	for _, o := range strings.Split(os.Getenv("CORS_ALLOWED_ORIGINS"), ",") {
		if o = strings.TrimSpace(o); o != "" {
			origins = append(origins, o)
		}
	}
	router := handler.NewRouter(prom, jwtCfg, origins)

	srv := &http.Server{
		Addr:         ":" + port,
		Handler:      router,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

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
