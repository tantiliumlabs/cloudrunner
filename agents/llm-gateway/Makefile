.PHONY: help build run test test-db lint docker-build

help:
	@echo "make build         build bin/llm-gateway"
	@echo "make run           run it (needs DATABASE_URL; see .env.example)"
	@echo "make test          unit tests"
	@echo "make test-db       also the Postgres tests (needs LLM_GATEWAY_TEST_DATABASE_URL, an empty database)"
	@echo "make lint          golangci-lint"
	@echo "make docker-build  build the image"

build:
	CGO_ENABLED=0 go build -o bin/llm-gateway ./cmd/server

run: build
	./bin/llm-gateway

test:
	go test -race ./...

test-db:
	@test -n "$(LLM_GATEWAY_TEST_DATABASE_URL)" || (echo "set LLM_GATEWAY_TEST_DATABASE_URL" && exit 1)
	go test -race -count=1 ./internal/adapters/postgres/...

lint:
	golangci-lint run

docker-build:
	docker build -t llm-gateway:latest .
