#!/bin/sh
# Propagates canonical shared-package sources (pkg/*) to every service that
# vendors a copy of them, since each service is its own Go module with an
# isolated CI Docker build context (no real cross-module import available
# without bigger infra/CI changes -- see the doc comment on each canonical
# source file).
#
# Run this after editing a canonical source under pkg/, then commit the
# result.
#
#   scripts/sync-shared-packages.sh                  copy every package
#   scripts/sync-shared-packages.sh --check [DIR]    copy nothing; fail if a
#                                                    copy (under DIR) differs
#
# The platform pipelines run --check for their own service
# (scripts/ci/checks.sh), so one service's drift never blocks another's.
# Plain sh: the pipelines' Go image has no bash.
set -eu

repo_root="$(cd "$(dirname "$0")/.." && pwd)"
check=false
only=""
if [ "${1:-}" = "--check" ]; then
  check=true
  only="${2:-}"
  only="${only%/}"
fi
drifted=0

# wanted TARGET: whether this run deals with TARGET.
wanted() {
  [ -z "$only" ] || case "$1" in "$only"/*) return 0 ;; *) return 1 ;; esac
}

drift() {
  echo "drift: $1 differs from $2; run scripts/sync-shared-packages.sh and commit the result" >&2
  drifted=1
}

sync_package() {
  canonical="$repo_root/$1"
  shift
  for target in "$@"; do
    wanted "$target" || continue
    dest="$repo_root/$target"
    if $check; then
      cmp -s "$canonical" "$dest" || drift "$target" "${canonical#"$repo_root"/}"
      continue
    fi
    mkdir -p "$(dirname "$dest")"
    cp "$canonical" "$dest"
    echo "synced $canonical -> $target"
  done
}

# sync_package_as PACKAGE CANONICAL TARGET...: like sync_package, but sets
# the copy's package clause to PACKAGE, for services whose own middleware
# lives in a differently named package.
sync_package_as() {
  pkg="$1" canonical="$repo_root/$2"
  shift 2
  for target in "$@"; do
    wanted "$target" || continue
    dest="$repo_root/$target"
    if $check; then
      sed "1s/^package .*/package $pkg/" "$canonical" | cmp -s - "$dest" || drift "$target" "${canonical#"$repo_root"/}"
      continue
    fi
    mkdir -p "$(dirname "$dest")"
    sed "1s/^package .*/package $pkg/" "$canonical" > "$dest"
    echo "synced $canonical -> $target (package $pkg)"
  done
}

# pkg/authmiddleware/auth.go
sync_package "pkg/authmiddleware/auth.go" \
  "services/nodes-manager/internal/adapters/http/middleware/auth.go" \
  "agents/plimsoll/internal/adapters/http/middleware/auth.go" \
  "agents/agent-registry/internal/adapters/http/middleware/auth.go" \
  "agents/agent-runtime/internal/adapters/http/middleware/auth.go" \
  "agents/app-advisor-srv/internal/adapters/http/middleware/auth.go" \
  "services/predictive-scaler/internal/adapters/http/middleware/auth.go" \
  "agents/kubeopera-ai/internal/adapters/http/middleware/auth.go" \
  "agents/observability-agent-srv/internal/adapters/http/middleware/auth.go" \
  "services/rca-engine/internal/adapters/http/middleware/auth.go" \
  "services/tracing-gateway/internal/adapters/http/middleware/auth.go"

# pkg/authmiddleware/jwks.go (JWKS verification of EdDSA access tokens), next to auth.go
sync_package "pkg/authmiddleware/jwks.go" \
  "services/nodes-manager/internal/adapters/http/middleware/jwks.go" \
  "agents/plimsoll/internal/adapters/http/middleware/jwks.go" \
  "agents/agent-registry/internal/adapters/http/middleware/jwks.go" \
  "agents/agent-runtime/internal/adapters/http/middleware/jwks.go" \
  "agents/app-advisor-srv/internal/adapters/http/middleware/jwks.go" \
  "services/predictive-scaler/internal/adapters/http/middleware/jwks.go" \
  "agents/kubeopera-ai/internal/adapters/http/middleware/jwks.go" \
  "agents/observability-agent-srv/internal/adapters/http/middleware/jwks.go" \
  "services/rca-engine/internal/adapters/http/middleware/jwks.go" \
  "services/tracing-gateway/internal/adapters/http/middleware/jwks.go"

# pkg/httpmetrics/metrics.go (KUB-39)
sync_package "pkg/httpmetrics/metrics.go" \
  "agents/agent-runtime/internal/adapters/http/httpmetrics/metrics.go" \
  "services/anomaly-detector/internal/adapters/http/httpmetrics/metrics.go" \
  "services/apm-gateway/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/app-advisor-srv/internal/adapters/http/httpmetrics/metrics.go" \
  "services/auth-service/internal/adapters/http/httpmetrics/metrics.go" \
  "services/cache-service/internal/adapters/http/httpmetrics/metrics.go" \
  "services/cicd-gateway/internal/adapters/http/httpmetrics/metrics.go" \
  "services/incident-manager/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/kubeopera-ai/internal/adapters/http/httpmetrics/metrics.go" \
  "services/log-gateway/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/observability-agent-srv/internal/adapters/http/httpmetrics/metrics.go" \
  "services/predictive-scaler/internal/adapters/http/httpmetrics/metrics.go" \
  "services/rca-engine/internal/adapters/http/httpmetrics/metrics.go" \
  "services/security-api/internal/adapters/http/httpmetrics/metrics.go" \
  "services/security-collector/internal/adapters/http/httpmetrics/metrics.go" \
  "services/security-cron/internal/adapters/http/httpmetrics/metrics.go" \
  "services/slo-manager/internal/adapters/http/httpmetrics/metrics.go" \
  "services/tracing-gateway/internal/adapters/http/httpmetrics/metrics.go" \
  "services/nodes-manager/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/plimsoll/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/agent-registry/internal/adapters/http/httpmetrics/metrics.go" \
  "agents/llm-gateway/internal/adapters/http/httpmetrics/metrics.go"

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
  "services/auth-service/internal/adapters/smtpmail/sender.go" \
  "services/kubeopera-api/internal/adapters/secondary/smtpmail/sender.go" \
  "services/slo-manager/internal/adapters/smtpmail/sender.go"
sync_package "pkg/smtpmail/sender_test.go" \
  "services/auth-service/internal/adapters/smtpmail/sender_test.go" \
  "services/kubeopera-api/internal/adapters/secondary/smtpmail/sender_test.go" \
  "services/slo-manager/internal/adapters/smtpmail/sender_test.go"

# pkg/llm (agentic review AG-1): the model interface, the tool loop,
# provider-neutral tools and the client for llm-gateway. Synced as a whole
# directory (tests included, so they run in each consumer's CI).
# pkg/llm/provider holds the provider adapters and their configuration
# (Anthropic SDK, OpenAI-compatible HTTP); only llm-gateway gets those, so
# no other service can call a provider directly.
#
# sync_dir "SRC [SRC...]" TARGET...: every *.go of the SRC directories
# (space-separated) into each TARGET, which holds nothing else.
sync_dir() {
  sources="$1"
  shift
  for target in "$@"; do
    wanted "$target" || continue
    dest="$repo_root/$target"
    if $check; then
      for src in $sources; do
        for f in "$repo_root/$src"/*.go; do
          cmp -s "$f" "$dest/${f##*/}" || drift "$target/${f##*/}" "$src/${f##*/}"
        done
      done
      for f in "$dest"/*.go; do
        [ -e "$f" ] || continue
        found=false
        for src in $sources; do
          [ -e "$repo_root/$src/${f##*/}" ] && found=true
        done
        $found || drift "$target/${f##*/}" "$sources (no such file there)"
      done
      continue
    fi
    mkdir -p "$dest"
    find "$dest" -maxdepth 1 -name '*.go' -delete
    for src in $sources; do
      cp "$repo_root/$src"/*.go "$dest"/
    done
    echo "synced $sources -> $target/"
  done
}
sync_dir "pkg/llm" \
  "agents/agent-runtime/internal/llm" \
  "services/rca-engine/internal/llm" \
  "services/incident-manager/internal/llm" \
  "agents/kubeopera-ai/internal/llm" \
  "agents/app-advisor-srv/internal/llm"
sync_dir "pkg/llm pkg/llm/provider" \
  "agents/llm-gateway/internal/llm"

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

if $check; then
  [ "$drifted" -eq 0 ] || exit 1
  echo "shared packages in sync${only:+ for $only}"
fi
