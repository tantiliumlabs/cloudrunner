.PHONY: help build run test clean docker-build docker-run fmt lint generate

help:
	@echo "Available targets:"
	@echo "  make build          - Build the application"
	@echo "  make run            - Run the application"
	@echo "  make test           - Run tests"
	@echo "  make test-coverage  - Run tests with coverage"
	@echo "  make clean          - Clean build artifacts"
	@echo "  make fmt            - Format code"
	@echo "  make lint           - Run linters"
	@echo "  make docker-build   - Build Docker image"
	@echo "  make docker-run     - Run Docker container"
	@echo "  make generate       - Generate code"
	@echo "  make deps           - Download dependencies"

build:
	CGO_ENABLED=0 go build -v -o bin/node-service ./cmd/manager

run: build
	./bin/node-service -config=config/config.yaml

test:
	go test -v -race ./...

test-coverage:
	go test -v -race -coverprofile=coverage.out ./...
	go tool cover -html=coverage.out

clean:
	rm -rf bin/
	rm -f coverage.out
	go clean -testcache

fmt:
	go fmt ./...
	goimports -w .

lint:
	golangci-lint run

generate:
	go generate ./...

deps:
	go mod download
	go mod tidy

docker-build:
	docker build -t node-service:latest .

docker-run: docker-build
	docker run -it --rm \
		-e KUBECONFIG=/etc/kube/config \
		-v ${KUBECONFIG}:/etc/kube/config:ro \
		node-service:latest

docker-push: docker-build
	docker tag node-service:latest ${REGISTRY}/node-service:latest
	docker push ${REGISTRY}/node-service:latest
