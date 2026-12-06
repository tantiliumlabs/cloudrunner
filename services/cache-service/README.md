# cache-service

Centralized cache microservice with hexagonal (ports/adapters) architecture.

## Features
- Pluggable cache backend via a `CacheRepository` port (Redis or in-memory).
- HTTP API for external clients.
- gRPC API for service-to-service communication.

## Configuration
Environment variables:
- `HTTP_PORT` (default: `8080`)
- `GRPC_PORT` (default: `9090`)
- `CACHE_TYPE` (`redis` or `memory`, default: `memory`)
- `REDIS_ADDR` (default: `localhost:6379`)
- `REDIS_PASS` (default: empty)
- `REDIS_DB` (default: `0`)

## Run
From this folder:
- `go run ./cmd/server`

## HTTP API
- `GET /health`
- `GET /cache/{key}`
- `POST /cache` body: `{ "key": "k", "value": "v", "ttl_seconds": 60 }`
- `DELETE /cache/{key}`
- `HEAD /cache/{key}` (200 if exists, 404 if not)

## Swagger (OpenAPI)
- Swagger UI: `GET /swagger/index.html`
- Spec files are generated into [docs](docs) and served by the HTTP server.

Regenerate docs:
- `make swagger`

## gRPC health checking
This service registers the standard gRPC health service (`grpc.health.v1.Health`). The gRPC server is plaintext by default.

### Using grpcurl
If you have `grpcurl` installed:
- `grpcurl -plaintext localhost:9090 grpc.health.v1.Health/Check`
- `grpcurl -plaintext -d '{"service":""}' localhost:9090 grpc.health.v1.Health/Check`

Expected response:
- `{ "status": "SERVING" }`

### Using Go
```go
package main

import (
	"context"
	"fmt"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

func main() {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	conn, err := grpc.DialContext(ctx, "localhost:9090", grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		panic(err)
	}
	defer conn.Close()

	client := healthpb.NewHealthClient(conn)
	resp, err := client.Check(ctx, &healthpb.HealthCheckRequest{Service: ""})
	if err != nil {
		panic(err)
	}

	fmt.Println(resp.Status.String())
}
```
