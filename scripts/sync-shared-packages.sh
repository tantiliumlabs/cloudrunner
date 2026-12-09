#!/usr/bin/env bash
# Propagates canonical shared-package sources (pkg/*) to every service that
# vendors a copy of them, since each service is its own Go module with an
# isolated CI Docker build context (no real cross-module import available
# without bigger infra/CI changes -- see the doc comment on each canonical
# source file).
#
# Run this after editing a canonical source under pkg/, then commit the
# result. Each consuming service's CI diffs its copy against the canonical
# source and fails the build if they've drifted.
set -euo pipefail

repo_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

sync_package() {
  local canonical="$repo_root/$1"
  shift
  for target in "$@"; do
    local dest="$repo_root/$target"
    mkdir -p "$(dirname "$dest")"
    cp "$canonical" "$dest"
    echo "synced $canonical -> $target"
  done
}

# sync_package_as PACKAGE CANONICAL TARGET...: like sync_package, but sets
# the copy's package clause to PACKAGE, for services whose own middleware
# lives in a differently named package. These copies aren't diffed in CI.
sync_package_as() {
  local pkg="$1" canonical="$repo_root/$2"
  shift 2
  for target in "$@"; do
    local dest="$repo_root/$target"
    mkdir -p "$(dirname "$dest")"
    sed "1s/^package .*/package $pkg/" "$canonical" > "$dest"
    echo "synced $canonical -> $target (package $pkg)"
  done
}

# pkg/authmiddleware/auth.go
sync_package "pkg/authmiddleware/auth.go" \
  "agents/action-agent-srv/internal/adapters/http/middleware/auth.go" \
  "services/nodes-manager/internal/adapters/http/middleware/auth.go" \
  "agents/agent-runtime/internal/adapters/http/middleware/auth.go" \
  "agents/app-advisor-srv/internal/adapters/http/middleware/auth.go" \
  "services/predictive-scaler/internal/adapters/http/middleware/auth.go" \
  "agents/kubeopera-ai/internal/adapters/http/middleware/auth.go" \
  "agents/analysis-agent-srv/internal/adapters/http/middleware/auth.go" \
  "agents/observability-agent-srv/internal/adapters/http/middleware/auth.go" \
  "services/rca-engine/internal/adapters/http/middleware/auth.go" \
  "agents/recommendation-agent-srv/internal/adapters/http/middleware/auth.go" \
  "services/tracing-gateway/internal/adapters/http/middleware/auth.go"

# pkg/authmiddleware/jwks.go (JWKS verification of EdDSA access tokens), next to auth.go
sync_package "pkg/authmiddleware/jwks.go" \
  "agents/action-agent-srv/internal/adapters/http/middleware/jwks.go" \
  "services/nodes-manager/internal/adapters/http/middleware/jwks.go" \
  "agents/agent-runtime/internal/adapters/http/middleware/jwks.go" \
  "agents/app-advisor-srv/internal/adapters/http/middleware/jwks.go" \
  "services/predictive-scaler/internal/adapters/http/middleware/jwks.go" \
  "agents/kubeopera-ai/internal/adapters/http/middleware/jwks.go" \
  "agents/analysis-agent-srv/internal/adapters/http/middleware/jwks.go" \
  "agents/observability-agent-srv/internal/adapters/http/middleware/jwks.go" \
  "services/rca-engine/internal/adapters/http/middleware/jwks.go" \
  "agents/recommendation-agent-srv/internal/adapters/http/middleware/jwks.go" \
  "services/tracing-gateway/internal/adapters/http/middleware/jwks.go"

# pkg/httpmetrics/metrics.go (KUB-39)
sync_package "pkg/httpmetrics/metrics.go" \
  "agents/action-agent-srv/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/agent-runtime/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/analysis-agent-srv/internal/adapters/http/httpmetrics/metrics.go" \
  "services/anomaly-detector/internal/adapters/http/httpmetrics/metrics.go" \
  "services/apm-gateway/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/app-advisor-srv/internal/adapters/http/httpmetrics/metrics.go" \
  "services/auth-service/internal/adapters/http/httpmetrics/metrics.go" \
  "services/cache-service/internal/adapters/http/httpmetrics/metrics.go" \
  "services/cicd-gateway/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/feedback-agent-srv/internal/adapters/http/httpmetrics/metrics.go" \
  "services/incident-manager/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/kubeopera-ai/internal/adapters/http/httpmetrics/metrics.go" \
  "services/log-gateway/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/observability-agent-srv/internal/adapters/http/httpmetrics/metrics.go" \
  "services/predictive-scaler/internal/adapters/http/httpmetrics/metrics.go" \
  "services/rca-engine/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/recommendation-agent-srv/internal/adapters/http/httpmetrics/metrics.go" \
  "services/security-api/internal/adapters/http/httpmetrics/metrics.go" \
  "services/security-collector/internal/adapters/http/httpmetrics/metrics.go" \
  "services/security-cron/internal/adapters/http/httpmetrics/metrics.go" \
  "services/slo-manager/internal/adapters/http/httpmetrics/metrics.go" \
  "services/tracing-gateway/internal/adapters/http/httpmetrics/metrics.go" \
  "services/nodes-manager/internal/adapters/http/httpmetrics/metrics.go"

# pkg/flux/{bootstrap,helm_install,gitcreds,known_hosts}.go -- "bootstrap
# Flux into an arbitrary target cluster from its kubeconfig, via Flux's own
# Helm chart", shared between tenant-controller (vClusters) and
# host-cluster-controller (connected/provisioned host clusters, Cluster
# Management Phase 15 Tier 1).
sync_package "pkg/flux/bootstrap.go" \
  "controllers/tenant-controller/internal/flux/bootstrap.go" \
  "controllers/host-cluster-controller/internal/flux/bootstrap.go"
sync_package "pkg/flux/helm_install.go" \
  "controllers/tenant-controller/internal/flux/helm_install.go" \
  "controllers/host-cluster-controller/internal/flux/helm_install.go"
sync_package "pkg/flux/gitcreds.go" \
  "controllers/tenant-controller/internal/flux/gitcreds.go" \
  "controllers/host-cluster-controller/internal/flux/gitcreds.go"
sync_package "pkg/flux/known_hosts.go" \
  "controllers/tenant-controller/internal/flux/known_hosts.go" \
  "controllers/host-cluster-controller/internal/flux/known_hosts.go"

# pkg/entitlements (billing review C6): plan-limit/feature client used by
# the services that own limited resources. The test file is synced too so
# it runs in each consumer's CI.
sync_package "pkg/entitlements/client.go" \
  "services/auth-service/internal/adapters/http/entitlements/client.go" \
  "services/kubeopera-api/internal/adapters/secondary/entitlements/client.go"
sync_package "pkg/entitlements/client_test.go" \
  "services/auth-service/internal/adapters/http/entitlements/client_test.go" \
  "services/kubeopera-api/internal/adapters/secondary/entitlements/client_test.go"

# pkg/smtpmail: SMTP email sender, the default when no notification service
# (XENIA_BASE_URL) is configured.
sync_package "pkg/smtpmail/sender.go" \
  "services/kubeopera-api/internal/adapters/secondary/smtpmail/sender.go" \
  "services/slo-manager/internal/adapters/smtpmail/sender.go"
sync_package "pkg/smtpmail/sender_test.go" \
  "services/kubeopera-api/internal/adapters/secondary/smtpmail/sender_test.go" \
  "services/slo-manager/internal/adapters/smtpmail/sender_test.go"

# pkg/llm (agentic review AG-1): the model gateway -- one interface over
# Claude, OpenAI and local OpenAI-compatible models, tier routing with
# fallback, provider-neutral tools and the tool loop. Synced as a whole
# directory (tests included, so they run in each consumer's CI).
sync_dir() {
  local canonical="$repo_root/$1"
  shift
  for target in "$@"; do
    local dest="$repo_root/$target"
    mkdir -p "$dest"
    find "$dest" -maxdepth 1 -name '*.go' -delete
    cp "$canonical"/*.go "$dest"/
    echo "synced $canonical/ -> $target/"
  done
}
sync_dir "pkg/llm" \
  "agents/agent-runtime/internal/llm" \
  "services/rca-engine/internal/llm" \
  "services/incident-manager/internal/llm" \
  "agents/kubeopera-ai/internal/llm" \
  "agents/recommendation-agent-srv/internal/llm" \
  "agents/app-advisor-srv/internal/llm"

# pkg/authmiddleware/jwks.go for services with their own JWT verifier
sync_package_as authmiddleware "pkg/authmiddleware/jwks.go" \
  "services/anomaly-detector/internal/adapters/http/authmiddleware/jwks.go" \
  "services/apm-gateway/internal/adapters/http/authmiddleware/jwks.go" \
  "services/incident-manager/internal/adapters/http/authmiddleware/jwks.go" \
  "services/slo-manager/internal/adapters/http/authmiddleware/jwks.go"
sync_package_as handler "pkg/authmiddleware/jwks.go" \
  "services/security-api/internal/adapters/http/handler/jwks.go"
sync_package_as auth "pkg/authmiddleware/jwks.go" \
  "services/kubeopera-api/internal/infrastructure/auth/jwks.go"
