.PHONY: help swagger run build build-migrate test clean dev

help: ## Display this help message
	@echo "Available commands:"
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2}'

swagger: ## Generate Swagger documentation
	@echo "Generating Swagger docs..."
	@~/go/bin/swag init -g cmd/server/main.go -o docs
	@echo "Swagger documentation generated successfully!"

run: ## Run the application
	@echo "Starting auth service..."
	@go run cmd/server/main.go

build: ## Build the application
	@echo "Building auth service..."
	@go build -o bin/auth-service cmd/server/main.go
	@echo "Build complete! Binary: bin/auth-service"

build-migrate: ## Build the migration binary
	@echo "Building auth migration binary..."
	@go build -o bin/auth-migrate cmd/migrate/main.go
	@echo "Build complete! Binary: bin/auth-migrate"

test: ## Run tests
	@echo "Running tests..."
	@go test -v ./...

test-coverage: ## Run tests with coverage
	@echo "Running tests with coverage..."
	@go test -v -coverprofile=coverage.out ./...
	@go tool cover -html=coverage.out -o coverage.html
	@echo "Coverage report generated: coverage.html"

clean: ## Clean build artifacts
	@echo "Cleaning..."
	@rm -rf bin/
	@rm -f coverage.out coverage.html
	@echo "Clean complete!"

dev: swagger run ## Generate swagger docs and run the application

install: ## Install dependencies
	@echo "Installing dependencies..."
	@go mod download
	@go install github.com/swaggo/swag/cmd/swag@latest
	@echo "Dependencies installed!"

lint: ## Run linter
	@echo "Running linter..."
	@golangci-lint run ./...

migrate-up: ## Run database migrations up
	@echo "Running migrations..."
	@set -a; [ -f .env ] && . ./.env; set +a; go run ./cmd/migrate -command=up
	@echo "Migrations complete!"

migrate-down: ## Rollback database migrations
	@echo "Rolling back migrations..."
	@set -a; [ -f .env ] && . ./.env; set +a; go run ./cmd/migrate -command=down
	@echo "Rollback complete!"

docker-build: ## Build Docker image
	@echo "Building Docker image..."
	@docker build -t auth-service:latest .

docker-run: ## Run Docker container
	@echo "Running Docker container..."
	@docker run -d -p 8082:8082 --name auth-service --env-file .env auth-service:latest
