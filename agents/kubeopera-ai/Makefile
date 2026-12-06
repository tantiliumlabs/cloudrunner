# Makefile for KubeOpera AI Agent (Go)

.PHONY: help build run test clean docker-build docker-run k8s-deploy k8s-clean install

# Variables
APP_NAME := ai-agent
IMAGE_NAME := kubeopera-ai-agent
IMAGE_TAG := latest
NAMESPACE := kubeopera-prod
REGISTRY := # Set your registry here, e.g., your-username or account.dkr.ecr.region.amazonaws.com

# Colors
GREEN := \033[0;32m
YELLOW := \033[1;33m
NC := \033[0m # No Color

help: ## Show this help message
	@echo "$(GREEN)KubeOpera AI Agent - Available Commands:$(NC)"
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | awk 'BEGIN {FS = ":.*?## "}; {printf "  $(YELLOW)%-20s$(NC) %s\n", $$1, $$2}'

build: ## Build the Go binary
	@echo "$(GREEN)Building $(APP_NAME)...$(NC)"
	go build -o $(APP_NAME) .
	@echo "$(GREEN)Build complete!$(NC)"

run-health: build ## Run health check locally
	@echo "$(GREEN)Running health check...$(NC)"
	./$(APP_NAME) -command=health -namespace=$(NAMESPACE)

run-optimize: build ## Run optimization locally
	@echo "$(GREEN)Running optimization analysis...$(NC)"
	./$(APP_NAME) -command=optimize -namespace=$(NAMESPACE)

run-monitor: build ## Run continuous monitoring locally
	@echo "$(GREEN)Starting continuous monitoring...$(NC)"
	./$(APP_NAME) -command=monitor -namespace=$(NAMESPACE) -interval=5m

test: ## Run tests
	@echo "$(GREEN)Running tests...$(NC)"
	go test -v ./...

clean: ## Clean build artifacts
	@echo "$(YELLOW)Cleaning build artifacts...$(NC)"
	rm -f $(APP_NAME)
	rm -f $(APP_NAME)-*
	@echo "$(GREEN)Clean complete!$(NC)"

docker-build: ## Build Docker image
	@echo "$(GREEN)Building Docker image...$(NC)"
	docker build -t $(IMAGE_NAME):$(IMAGE_TAG) .
	@if [ -n "$(REGISTRY)" ]; then \
		docker tag $(IMAGE_NAME):$(IMAGE_TAG) $(REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG); \
		echo "$(GREEN)Tagged as $(REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG)$(NC)"; \
	fi
	@echo "$(GREEN)Docker build complete!$(NC)"

docker-run: ## Run Docker container locally
	@echo "$(GREEN)Running Docker container...$(NC)"
	docker run --rm \
		-e ANTHROPIC_API_KEY="$${ANTHROPIC_API_KEY}" \
		-v $$HOME/.kube:/home/agent/.kube:ro \
		$(IMAGE_NAME):$(IMAGE_TAG) \
		-command=health -namespace=$(NAMESPACE)

docker-push: docker-build ## Push Docker image to registry
	@if [ -z "$(REGISTRY)" ]; then \
		echo "$(YELLOW)ERROR: REGISTRY not set. Set it in Makefile or run: make docker-push REGISTRY=your-registry$(NC)"; \
		exit 1; \
	fi
	@echo "$(GREEN)Pushing to $(REGISTRY)...$(NC)"
	docker push $(REGISTRY)/$(IMAGE_NAME):$(IMAGE_TAG)
	@echo "$(GREEN)Push complete!$(NC)"

k8s-deploy-cronjob: ## Deploy CronJob to Kubernetes
	@echo "$(GREEN)Deploying CronJob to Kubernetes...$(NC)"
	@if ! kubectl get secret ai-agent-secret -n $(NAMESPACE) >/dev/null 2>&1; then \
		echo "$(YELLOW)Creating secret...$(NC)"; \
		kubectl create secret generic ai-agent-secret \
			--from-literal=anthropic-api-key="$${ANTHROPIC_API_KEY}" \
			-n $(NAMESPACE); \
	fi
	kubectl apply -f kubernetes/cronjob.yaml
	@echo "$(GREEN)CronJob deployed!$(NC)"

k8s-deploy-monitor: ## Deploy monitoring Deployment to Kubernetes
	@echo "$(GREEN)Deploying monitor to Kubernetes...$(NC)"
	@if ! kubectl get secret ai-agent-secret -n $(NAMESPACE) >/dev/null 2>&1; then \
		echo "$(YELLOW)Creating secret...$(NC)"; \
		kubectl create secret generic ai-agent-secret \
			--from-literal=anthropic-api-key="$${ANTHROPIC_API_KEY}" \
			-n $(NAMESPACE); \
	fi
	kubectl apply -f kubernetes/deployment.yaml
	@echo "$(GREEN)Monitor deployed!$(NC)"

k8s-logs: ## View logs from Kubernetes
	@echo "$(GREEN)Fetching logs...$(NC)"
	@kubectl logs -n $(NAMESPACE) -l app=ai-agent-monitor --tail=50

k8s-status: ## Check Kubernetes deployment status
	@echo "$(GREEN)Checking status...$(NC)"
	@kubectl get cronjob,deployment,job,pod -n $(NAMESPACE) | grep ai-agent

k8s-clean: ## Remove all AI agent resources from Kubernetes
	@echo "$(YELLOW)Removing AI agent resources...$(NC)"
	kubectl delete cronjob ai-agent-health-check -n $(NAMESPACE) --ignore-not-found
	kubectl delete deployment ai-agent-monitor -n $(NAMESPACE) --ignore-not-found
	kubectl delete secret ai-agent-secret -n $(NAMESPACE) --ignore-not-found
	@echo "$(GREEN)Cleanup complete!$(NC)"

install: build ## Install binary to /usr/local/bin
	@echo "$(GREEN)Installing $(APP_NAME) to /usr/local/bin...$(NC)"
	sudo mv $(APP_NAME) /usr/local/bin/
	@echo "$(GREEN)Installation complete!$(NC)"
	@echo "Usage: ai-agent -command=health -namespace=kubeopera-prod"

uninstall: ## Uninstall binary from /usr/local/bin
	@echo "$(YELLOW)Uninstalling $(APP_NAME)...$(NC)"
	sudo rm -f /usr/local/bin/$(APP_NAME)
	@echo "$(GREEN)Uninstall complete!$(NC)"

setup-systemd: install ## Setup systemd service (Linux only)
	@echo "$(GREEN)Setting up systemd service...$(NC)"
	@echo "[Unit]" | sudo tee /etc/systemd/system/ai-agent-monitor.service
	@echo "Description=KubeOpera AI Agent Monitor" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "After=network.target" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "[Service]" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "Type=simple" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "User=$$USER" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "Environment=\"ANTHROPIC_API_KEY=$${ANTHROPIC_API_KEY}\"" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "Environment=\"KUBECONFIG=$$HOME/.kube/config\"" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "ExecStart=/usr/local/bin/$(APP_NAME) -command=monitor -namespace=$(NAMESPACE) -interval=5m" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "Restart=always" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "[Install]" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	@echo "WantedBy=multi-user.target" | sudo tee -a /etc/systemd/system/ai-agent-monitor.service
	sudo systemctl daemon-reload
	sudo systemctl enable ai-agent-monitor
	@echo "$(GREEN)Systemd service setup complete!$(NC)"
	@echo "Start with: sudo systemctl start ai-agent-monitor"

# Cross-compilation targets
build-linux: ## Build for Linux
	@echo "$(GREEN)Building for Linux...$(NC)"
	GOOS=linux GOARCH=amd64 go build -o $(APP_NAME)-linux-amd64 .

build-macos: ## Build for macOS
	@echo "$(GREEN)Building for macOS...$(NC)"
	GOOS=darwin GOARCH=amd64 go build -o $(APP_NAME)-darwin-amd64 .
	GOOS=darwin GOARCH=arm64 go build -o $(APP_NAME)-darwin-arm64 .

build-windows: ## Build for Windows
	@echo "$(GREEN)Building for Windows...$(NC)"
	GOOS=windows GOARCH=amd64 go build -o $(APP_NAME)-windows-amd64.exe .

build-all: build-linux build-macos build-windows ## Build for all platforms
	@echo "$(GREEN)All platform builds complete!$(NC)"

# Quick deployment shortcuts
quick-local: build run-health ## Quick local test

quick-docker: docker-build docker-run ## Quick Docker test

quick-k8s: docker-build docker-push k8s-deploy-cronjob ## Quick Kubernetes deployment

.DEFAULT_GOAL := help