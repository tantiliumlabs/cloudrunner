# Kubeopera API - Production-Ready Hexagonal Architecture

## Project Structure

```
kubeopera-api/
├── cmd/
│   └── api/
│       └── main.go                      # Application entry point
│
├── internal/
│   ├── domain/                          # Domain layer (business logic)
│   │   ├── models/                      # Domain models
│   │   │   ├── app.go
│   │   │   ├── deployment.go
│   │   │   ├── strategy.go
│   │   │   └── user.go
│   │   ├── ports/                       # Ports (interfaces)
│   │   │   ├── repositories.go          # Repository interfaces
│   │   │   └── services.go              # Service interfaces
│   │   └── services/                    # Business logic services
│   │       ├── app_service.go
│   │       ├── deployment_service.go
│   │       └── strategy_service.go
│   │
│   ├── adapters/                        # Adapters (infrastructure)
│   │   ├── primary/                     # Primary adapters (input)
│   │   │   ├── http/                    # HTTP handlers
│   │   │   │   ├── handlers/
│   │   │   │   │   ├── app_handler.go
│   │   │   │   │   ├── deployment_handler.go
│   │   │   │   │   └── strategy_handler.go
│   │   │   │   ├── middleware/
│   │   │   │   │   ├── auth.go
│   │   │   │   │   ├── cors.go
│   │   │   │   │   ├── ratelimit.go
│   │   │   │   │   └── logger.go
│   │   │   │   ├── dto/                 # Data transfer objects
│   │   │   │   │   ├── requests.go
│   │   │   │   │   └── responses.go
│   │   │   │   └── router.go
│   │   │   └── websocket/               # WebSocket handlers
│   │   │       └── hub.go
│   │   │
│   │   └── secondary/                   # Secondary adapters (output)
│   │       ├── postgres/                # PostgreSQL repository
│   │       │   ├── app_repository.go
│   │       │   ├── deployment_repository.go
│   │       │   ├── migrations/
│   │       │   └── queries.go
│   │       ├── kubernetes/              # Kubernetes client
│   │       │   ├── client.go
│   │       │   └── deployments.go
│   │       ├── argo/                    # Argo Rollouts client
│   │       │   ├── client.go
│   │       │   └── rollouts.go
│   │       ├── redis/                   # Redis cache
│   │       │   └── cache.go
│   │       └── prometheus/              # Prometheus metrics
│   │           └── metrics.go
│   │
│   └── infrastructure/                  # Cross-cutting concerns
│       ├── auth/                        # JWT authentication
│       │   ├── jwt.go
│       │   └── middleware.go
│       ├── config/                      # Configuration
│       │   └── config.go
│       ├── logger/                      # Structured logging
│       │   └── logger.go
│       └── validator/                   # Request validation
│           └── validator.go
│
├── pkg/                                 # Public packages
│   ├── errors/                          # Custom errors
│   │   └── errors.go
│   └── utils/                           # Utilities
│       └── pagination.go
│
├── api/                                 # API documentation
│   ├── openapi/
│   │   └── swagger.yaml
│   └── proto/                           # gRPC definitions (future)
│
├── deployments/                         # Kubernetes manifests
│   ├── base/
│   │   ├── deployment.yaml
│   │   ├── service.yaml
│   │   ├── configmap.yaml
│   │   └── secrets.yaml
│   └── overlays/
│       ├── development/
│       ├── staging/
│       └── production/
│
├── scripts/                             # Utility scripts
│   ├── migrate.sh
│   ├── seed.sh
│   └── generate-swagger.sh
│
├── tests/                               # Tests
│   ├── unit/
│   ├── integration/
│   └── e2e/
│
├── docker/
│   ├── Dockerfile
│   ├── Dockerfile.dev
│   └── docker-compose.yml
│
├── .env.example
├── go.mod
├── go.sum
├── Makefile
└── README.md
```

## Architecture Principles

### Hexagonal Architecture (Ports & Adapters)

1. **Domain Layer (Core)**
   - Pure business logic
   - No external dependencies
   - Framework independent
   - Database independent

2. **Ports (Interfaces)**
   - Define contracts
   - Repository interfaces
   - Service interfaces

3. **Adapters**
   - **Primary (Driving)**: HTTP, WebSocket, gRPC
   - **Secondary (Driven)**: PostgreSQL, K8s, Argo, Redis

### Dependency Flow

```
HTTP Handler → Service (Domain) → Repository Interface → PostgreSQL Adapter
                     ↓
              K8s Interface → K8s Adapter
                     ↓
              Argo Interface → Argo Adapter
```

## Key Features

✅ Hexagonal Architecture
✅ PostgreSQL with migrations
✅ Kubernetes API integration
✅ Argo Rollouts integration
✅ JWT Authentication
✅ Redis caching
✅ Rate limiting
✅ Prometheus metrics
✅ WebSocket real-time updates
✅ OpenAPI/Swagger docs
✅ Unit & integration tests
✅ Docker containerization
✅ Kubernetes deployment manifests
✅ API versioning
✅ Structured logging
✅ Graceful shutdown
✅ Health checks
