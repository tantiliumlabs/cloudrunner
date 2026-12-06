package main

// @title Cache Service API
// @version 1.0
// @description Central cache microservice (HTTP + gRPC) with pluggable cache backends.
// @BasePath /

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	_ "github.com/tantiliumlabs/cloudrunner/services/cache-service/docs"
	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/adapters/handlers"
	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/adapters/repository"
	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/core/ports"
	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/core/services"
	"github.com/tantiliumlabs/cloudrunner/services/cache-service/internal/infrastructure/config"
	cachepb "github.com/tantiliumlabs/cloudrunner/services/cache-service/proto"
	httpSwagger "github.com/swaggo/http-swagger/v2"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
)

func main() {
	configuration := config.Load()

	cacheRepository, err := createCacheRepository(configuration)
	if err != nil {
		log.Fatalf("failed to initialize cache repository: %v", err)
	}
	defer func() {
		if closeErr := cacheRepository.Close(); closeErr != nil {
			log.Printf("cache repository close error: %v", closeErr)
		}
	}()

	cacheService := services.NewCacheService(cacheRepository)

	httpServer := startHTTPServer(configuration.HTTPPort, cacheService)
	grpcServer, grpcListener := startGRPCServer(configuration.GRPCPort, cacheService)

	shutdownSignals := make(chan os.Signal, 1)
	signal.Notify(shutdownSignals, syscall.SIGINT, syscall.SIGTERM)
	<-shutdownSignals

	log.Println("shutdown requested")

	shutdownContext, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if err := httpServer.Shutdown(shutdownContext); err != nil {
		log.Printf("http shutdown error: %v", err)
	}

	grpcServer.GracefulStop()
	_ = grpcListener.Close()
	log.Println("servers stopped")
}

func createCacheRepository(configuration config.Config) (ports.CacheRepository, error) {
	switch configuration.CacheType {
	case "redis":
		log.Println("cache backend: redis")
		return repository.NewRedisCacheRepository(configuration.RedisAddress, configuration.RedisPassword, configuration.RedisDatabase)
	case "memory":
		log.Println("cache backend: memory")
		return repository.NewInMemoryCacheRepository(), nil
	default:
		return nil, errors.New("unsupported CACHE_TYPE: " + configuration.CacheType)
	}
}

func startHTTPServer(httpPort string, cacheService *services.CacheService) *http.Server {
	httpHandler := handlers.NewHTTPHandler(cacheService)
	router := chi.NewRouter()
	httpHandler.RegisterRoutes(router)

	router.Get("/swagger/*", httpSwagger.WrapHandler)

	server := &http.Server{
		Addr:              ":" + httpPort,
		Handler:           router,
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		log.Printf("http server listening on :%s", httpPort)
		serverError := server.ListenAndServe()
		if serverError != nil && !errors.Is(serverError, http.ErrServerClosed) {
			log.Fatalf("http server error: %v", serverError)
		}
	}()

	return server
}

func startGRPCServer(grpcPort string, cacheService *services.CacheService) (*grpc.Server, net.Listener) {
	listener, err := net.Listen("tcp", ":"+grpcPort)
	if err != nil {
		log.Fatalf("failed to listen on grpc port %s: %v", grpcPort, err)
	}

	grpcServer := grpc.NewServer()
	healthServer := health.NewServer()
	healthServer.SetServingStatus("", healthpb.HealthCheckResponse_SERVING)
	healthpb.RegisterHealthServer(grpcServer, healthServer)

	cacheServer := handlers.NewGRPCCacheServer(cacheService)
	cachepb.RegisterCacheServiceServer(grpcServer, cacheServer)
	reflection.Register(grpcServer)

	go func() {
		log.Printf("grpc server listening on :%s", grpcPort)
		if err := grpcServer.Serve(listener); err != nil {
			log.Fatalf("grpc server error: %v", err)
		}
	}()

	return grpcServer, listener
}
