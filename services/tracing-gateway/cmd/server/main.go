package main

import (
	"context"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/http/handler"
	"github.com/tantiliumlabs/cloudrunner/services/tracing-gateway/internal/adapters/jaeger"
)

func main() {
	jaegerURL := os.Getenv("JAEGER_URL")
	if jaegerURL == "" {
		jaegerURL = "http://localhost:16686"
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8102"
	}

	j := jaeger.NewClient(jaegerURL)
	router := handler.NewRouter(j)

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
