#!/usr/bin/env bash
# Check a running CloudRunner install: log in as the administrator, call the
# API with and without the token, and make sure an upgrade keeps the
# generated secrets. Run after hack/quickstart.sh.
set -euo pipefail

NS=kubeopera-system
RELEASE=cloudrunner
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

pids=()
cleanup() { for p in "${pids[@]}"; do kill "$p" 2>/dev/null || true; done; }
trap cleanup EXIT

kubectl -n "$NS" port-forward "svc/$RELEASE-auth-service" 18081:8081 >/dev/null & pids+=($!)
kubectl -n "$NS" port-forward "svc/$RELEASE-kubeopera-api" 18080:8080 >/dev/null & pids+=($!)
for _ in $(seq 30); do
  curl -fsS localhost:18081/health >/dev/null 2>&1 && curl -fsS localhost:18080/health >/dev/null 2>&1 && break
  sleep 1
done

out=$(mktemp)
password=$(kubectl -n "$NS" get secret "$RELEASE-secrets" -o jsonpath='{.data.ADMIN_PASSWORD}' | base64 -d)
# app_id: the KubeOpera dashboard app, seeded by auth-service's migrations.
body=$(jq -n --arg p "$password" '{email: "admin@example.com", password: $p, app_id: "055b4c02-005e-4036-a4b3-7ab1eaccc840"}')
token=$(curl -fsS -X POST localhost:18081/api/v1/auth/login \
  -H 'Content-Type: application/json' -d "$body" | jq -er .access_token)
echo "logged in as admin@example.com"

curl -fsS localhost:18081/.well-known/jwks.json | jq -e '.keys | length > 0' >/dev/null
echo "auth-service publishes its signing key"

code=$(curl -s -o "$out" -w '%{http_code}' localhost:18080/api/v1/clusters -H "Authorization: Bearer $token")
[ "$code" = 200 ] || { echo "GET /api/v1/clusters with a token returned $code: $(head -c 300 "$out")" >&2; exit 1; }
code=$(curl -s -o /dev/null -w '%{http_code}' localhost:18080/api/v1/clusters)
[ "$code" = 401 ] || { echo "GET /api/v1/clusters without a token returned $code, want 401" >&2; exit 1; }
echo "kubeopera-api accepts the token and refuses requests without one"

before=$(kubectl -n "$NS" get secret "$RELEASE-secrets" -o jsonpath='{.data}' | sha256sum)
helm upgrade "$RELEASE" "$ROOT/charts/cloudrunner" -n "$NS" --reuse-values --wait --timeout 10m >/dev/null
after=$(kubectl -n "$NS" get secret "$RELEASE-secrets" -o jsonpath='{.data}' | sha256sum)
[ "$before" = "$after" ] || { echo "the generated secrets changed on upgrade" >&2; exit 1; }
echo "upgrade kept the generated secrets"
