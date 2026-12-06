# Kubeopera API - Production Ready

[![Go Version](https://img.shields.io/badge/Go-1.21-00ADD8?logo=go)](https://golang.org/)
[![License](https://img.shields.io/badge/License-Apache%202.0-blue.svg)](LICENSE)

Production-ready Kubernetes deployment management API built with **Hexagonal Architecture**.

## 🎯 Features

✅ **Hexagonal Architecture** - Clean, testable, maintainable
✅ **PostgreSQL** - Persistent storage with migrations
✅ **Redis Caching** - High-performance caching layer
✅ **JWT Authentication** - Secure API access
✅ **Kubernetes Integration** - Native K8s client
✅ **Argo Rollouts** - Advanced deployment strategies (Canary, Blue-Green)
✅ **Prometheus Metrics** - Built-in observability
✅ **Rate Limiting** - DDoS protection
✅ **WebSocket Support** - Real-time updates
✅ **Docker Ready** - Production containerization
✅ **Kubernetes Manifests** - Deploy to K8s instantly

## 🚀 Quick Start

### Prerequisites

- Go 1.21+
- Docker & Docker Compose (for local development)
- PostgreSQL 15+ (or use Docker)
- Redis 7+ (or use Docker)

### Option 1: Docker Compose (Recommended)

```bash
# Start everything (API + PostgreSQL + Redis)
docker-compose up -d

# View logs
docker-compose logs -f api

# Stop
docker-compose down
```

### Option 2: Local Development

```bash
# 1. Install dependencies
go mod download

# 2. Setup environment
cp .env.example .env
# Edit .env with your configuration

# 3. Start PostgreSQL and Redis
docker-compose up -d postgres redis

# 4. Run migrations
bash scripts/migrate.sh

# 5. Run the API
go run cmd/api/main.go
```

## 🌐 Access Points

Once running:

- **API Base**: http://localhost:8080/api/v1
- **Health Check**: http://localhost:8080/health
- **Readiness**: http://localhost:8080/ready
- **Prometheus Metrics**: http://localhost:8080/metrics
- **Swagger Docs**: http://localhost:8080/swagger (if enabled)

## 📚 API Documentation

### Authentication

```bash
# Login to get JWT token
curl -X POST http://localhost:8080/auth/login \
  -H "Content-Type: application/json" \
  -d '{"email":"user@example.com","password":"password"}'

# Response
{
  "token": "<jwt>",
  "message": "Login successful"
}

# Use token in requests
curl -H "Authorization: Bearer <token>" \
  http://localhost:8080/api/v1/apps
```

### Core Endpoints

#### Apps Management
- `GET /api/v1/apps` - List all apps
- `POST /api/v1/apps` - Create new app
- `GET /api/v1/apps/{appId}` - Get app details
- `PUT /api/v1/apps/{appId}` - Update app
- `DELETE /api/v1/apps/{appId}` - Delete app
- `POST /api/v1/apps/{appId}/restart` - Restart app
- `POST /api/v1/apps/{appId}/scale` - Scale app
- `POST /api/v1/apps/{appId}/stop` - Stop app
- `POST /api/v1/apps/{appId}/start` - Start app

#### Deployment Strategies
- `GET /api/v1/apps/{appId}/deployment-strategy` - Get strategy
- `PUT /api/v1/apps/{appId}/deployment-strategy` - Update strategy

#### Canary Deployments
- `GET /api/v1/apps/{appId}/canary` - Get canary status
- `POST /api/v1/apps/{appId}/canary/promote` - Promote canary
- `POST /api/v1/apps/{appId}/canary/abort` - Abort canary
- `POST /api/v1/apps/{appId}/canary/pause` - Pause canary
- `POST /api/v1/apps/{appId}/canary/resume` - Resume canary

#### Blue-Green Deployments
- `GET /api/v1/apps/{appId}/bluegreen` - Get status
- `POST /api/v1/apps/{appId}/bluegreen/switch` - Switch traffic
- `POST /api/v1/apps/{appId}/bluegreen/rollback` - Rollback

#### Deployment History
- `GET /api/v1/apps/{appId}/deployments` - List deployments
- `GET /api/v1/apps/{appId}/deployments/{deploymentId}` - Get deployment
- `GET /api/v1/apps/{appId}/deployments/compare` - Compare versions
- `POST /api/v1/apps/{appId}/rollback` - Rollback to version
- `POST /api/v1/apps/{appId}/clone` - Clone deployment
- `POST /api/v1/apps/{appId}/promote` - Promote to production

#### Monitoring
- `GET /api/v1/apps/{appId}/metrics` - Get app metrics
- `GET /api/v1/apps/{appId}/pods` - List pods
- `GET /api/v1/apps/{appId}/events` - Get K8s events
- `GET /api/v1/apps/{appId}/logs` - Stream logs

See `api/openapi/swagger.yaml` for complete API documentation.

## 🏗️ Architecture

### Hexagonal Architecture (Ports & Adapters)

```
┌─────────────────────────────────────────────┐
│         PRIMARY ADAPTERS (Input)            │
│     HTTP Handlers, WebSocket, gRPC          │
└─────────────────┬───────────────────────────┘
                  │
┌─────────────────▼───────────────────────────┐
│              DOMAIN LAYER                    │
│                                              │
│  ┌──────────┐  ┌──────────┐  ┌──────────┐  │
│  │  Models  │  │ Services │  │  Ports   │  │
│  │          │  │          │  │(Interfaces)│  │
│  └──────────┘  └──────────┘  └──────────┘  │
└─────────────────┬───────────────────────────┘
                  │
┌─────────────────▼───────────────────────────┐
│       SECONDARY ADAPTERS (Output)           │
│  PostgreSQL, K8s, Argo, Redis, Prometheus   │
└─────────────────────────────────────────────┘
```

### Project Structure

```
kubeopera-api-complete/
├── cmd/api/main.go                 # Application entry point
├── internal/
│   ├── domain/                     # Business logic (core)
│   │   ├── models/                 # Domain entities
│   │   ├── ports/                  # Interfaces
│   │   └── services/               # Business services
│   ├── adapters/
│   │   ├── primary/                # Input adapters
│   │   │   ├── http/               # HTTP handlers
│   │   │   └── websocket/          # WebSocket
│   │   └── secondary/              # Output adapters
│   │       ├── postgres/           # Database
│   │       ├── kubernetes/         # K8s client
│   │       ├── argo/               # Argo Rollouts
│   │       ├── redis/              # Cache
│   │       └── prometheus/         # Metrics
│   └── infrastructure/             # Cross-cutting
│       ├── auth/                   # JWT
│       ├── config/                 # Configuration
│       └── logger/                 # Logging
├── pkg/                            # Public packages
├── api/openapi/                    # API docs
├── deployments/                    # K8s manifests
├── docker/                         # Dockerfiles
└── tests/                          # Tests
```

## 🧪 Testing

```bash
# Unit tests
go test ./internal/domain/...

# Integration tests
go test ./tests/integration/...

# All tests
go test ./...

# With coverage
go test -cover ./...
```

## 🐳 Docker

### Build

```bash
# Build image
docker build -t kubeopera-api:latest -f docker/Dockerfile .

# Run
docker run -p 8080:8080 --env-file .env kubeopera-api:latest
```

### Docker Compose

```bash
# Start all services
docker-compose up -d

# View logs
docker-compose logs -f

# Stop
docker-compose down

# Rebuild
docker-compose build
```

## ☸️ Kubernetes Deployment

### Using Kustomize

```bash
# Development
kubectl apply -k deployments/overlays/development

# Staging
kubectl apply -k deployments/overlays/staging

# Production
kubectl apply -k deployments/overlays/production
```

### Direct Apply

```bash
kubectl apply -f deployments/base/
```

### Verify

```bash
# Check pods
kubectl get pods -l app=kubeopera-api

# Check service
kubectl get svc kubeopera-api

# View logs
kubectl logs -f deployment/kubeopera-api

# Port forward
kubectl port-forward svc/kubeopera-api 8080:80
```

## 🔧 Development

### Available Make Commands

```bash
make run           # Run locally
make build         # Build binary
make test          # Run tests
make clean         # Clean build artifacts
make docker-build  # Build Docker image
make docker-run    # Run Docker container
```

### Environment Variables

Required:
- `JWT_SECRET` - JWT signing secret (min 32 characters)
- `DB_PASSWORD` - PostgreSQL password

Optional (with defaults):
- `PORT` (8080)
- `ENVIRONMENT` (development)
- `LOG_LEVEL` (debug)
- `DB_HOST` (localhost)
- `DB_PORT` (5432)
- `REDIS_HOST` (localhost)
- `REDIS_PORT` (6379)

See `.env.example` for complete list.

## 📊 Monitoring

### Prometheus Metrics

Access metrics at `/metrics`:

```bash
curl http://localhost:8080/metrics
```

**Available metrics:**
- `http_requests_total` - Total HTTP requests
- `http_request_duration_seconds` - Request duration
- `app_deployments_total` - Total deployments by strategy

### Health Checks

```bash
# Liveness
curl http://localhost:8080/health

# Readiness
curl http://localhost:8080/ready
```

## 🔒 Security

- JWT authentication for all API endpoints
- Rate limiting (100 req/min per IP)
- CORS protection
- SQL injection protection (parameterized queries)
- Input validation
- Secrets management via environment variables

## 📝 License

Apache License 2.0

## 🤝 Contributing

Contributions welcome! Please read CONTRIBUTING.md first.

## 📞 Support

- Documentation: See `api/openapi/swagger.yaml`
- Issues: GitHub Issues

---

**Built with ❤️ for the Kubernetes community**
