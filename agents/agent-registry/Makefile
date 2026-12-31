.PHONY: help build run test test-db lint docker-build

help:
	@echo "make build         build bin/agent-registry"
	@echo "make run           run it (needs DATABASE_URL, AUTH_JWT_ACCESS_SECRET)"
	@echo "make test          unit tests"
	@echo "make test-db       also the Postgres tests (needs REGISTRY_TEST_DATABASE_URL)"
	@echo "make lint          golangci-lint"
	@echo "make docker-build  build the image"

build:
	CGO_ENABLED=0 go build -o bin/agent-registry ./cmd/server

run: build
	./bin/agent-registry

test:
	go test -race ./...

test-db:
	@test -n "$(REGISTRY_TEST_DATABASE_URL)" || (echo "set REGISTRY_TEST_DATABASE_URL" && exit 1)
	go test -race -count=1 ./internal/adapters/postgres/...

lint:
	golangci-lint run

docker-build:
	docker build -t agent-registry:latest .
