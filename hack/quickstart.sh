#!/usr/bin/env bash
# Run Tantilium CloudRunner on your machine in a kind cluster.
#
#   hack/quickstart.sh            use the published images (tag: edge)
#   hack/quickstart.sh --build    build the core images from this checkout
#   hack/quickstart.sh --tag X    use published images with tag X
#   hack/quickstart.sh --delete   delete the cluster
#
# Needs docker, kind, kubectl and helm. Nothing is installed outside the
# kind cluster, and no cloud account is used.
set -euo pipefail

CLUSTER="${CLUSTER:-cloudrunner}"
NAMESPACE=kubeopera-system
RELEASE=cloudrunner
REGISTRY="${REGISTRY:-ghcr.io/tantiliumlabs/cloudrunner}"
TAG=edge
BUILD=false
TIMEOUT="${TIMEOUT:-8m}"

# Images the chart runs, as named in .github/images.json.
CORE_IMAGES=(auth-service kubeopera-api app-controller tenant-controller host-cluster-controller advisor-controller)

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

usage() { sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; }

while [ $# -gt 0 ]; do
  case "$1" in
    --build) BUILD=true; TAG=dev ;;
    --tag) TAG="${2:?--tag needs a value}"; shift ;;
    --delete) kind delete cluster --name "$CLUSTER"; exit 0 ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown option: $1" >&2; usage >&2; exit 2 ;;
  esac
  shift
done

for tool in docker kind kubectl helm; do
  command -v "$tool" >/dev/null || { echo "$tool is required" >&2; exit 1; }
done

step() { printf '\n==> %s\n' "$*"; }

if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  step "Using the existing kind cluster $CLUSTER"
else
  step "Creating the kind cluster $CLUSTER"
  kind create cluster --name "$CLUSTER" --wait 120s
fi
kubectl config use-context "kind-$CLUSTER" >/dev/null

if $BUILD; then
  for name in "${CORE_IMAGES[@]}"; do
    entry=$(python3 -c '
import json, sys
for i in json.load(open(sys.argv[1])):
    if i["name"] == sys.argv[2]:
        print(i["context"], i["dockerfile"])
' "$ROOT/.github/images.json" "$name")
    [ -n "$entry" ] || { echo "$name is not in .github/images.json" >&2; exit 1; }
    read -r context dockerfile <<<"$entry"
    step "Building $name"
    if [ -n "${BUILDX_CACHE:-}" ]; then
      # Reuse layers from earlier runs, one cache per image. In GitHub
      # Actions use BUILDX_CACHE=gha (needs a buildx builder and the
      # Actions runtime token).
      docker buildx build --load -t "$REGISTRY/$name:$TAG" -f "$ROOT/$dockerfile" \
        --cache-from "type=$BUILDX_CACHE,scope=$name" \
        --cache-to "type=$BUILDX_CACHE,scope=$name,mode=max" \
        "$ROOT/$context"
    else
      docker build -t "$REGISTRY/$name:$TAG" -f "$ROOT/$dockerfile" "$ROOT/$context"
    fi
    kind load docker-image --name "$CLUSTER" "$REGISTRY/$name:$TAG"
    # Each Go build leaves gigabytes of build cache; free it, and the image
    # now copied into kind, before the next.
    if [ -n "${PRUNE_BUILD_CACHE:-}" ]; then
      docker builder prune -af >/dev/null
      docker image rm "$REGISTRY/$name:$TAG" >/dev/null
    fi
  done
fi

step "Installing the chart"
helm upgrade --install "$RELEASE" "$ROOT/charts/cloudrunner" \
  --namespace "$NAMESPACE" --create-namespace \
  --set global.imageRegistry="$REGISTRY" \
  --set global.imageTag="$TAG" \
  --set global.imagePullPolicy="$($BUILD && echo Never || echo IfNotPresent)" \
  --set global.environment=development \
  --set database.bundled.persistence.enabled=false \
  --wait --timeout "$TIMEOUT"

password=$(kubectl -n "$NAMESPACE" get secret "$RELEASE-secrets" -o jsonpath='{.data.ADMIN_PASSWORD}' | base64 -d)

cat <<EOF

CloudRunner is running in the kind cluster "$CLUSTER", namespace $NAMESPACE.

  Administrator: admin@example.com
  Password:      $password

Reach the API:

  kubectl -n $NAMESPACE port-forward svc/$RELEASE-auth-service 8081:8081 &
  kubectl -n $NAMESPACE port-forward svc/$RELEASE-kubeopera-api 8080:8080 &

  TOKEN=\$(curl -s -X POST localhost:8081/api/v1/auth/login \\
    -H 'Content-Type: application/json' \\
    -d '{"email":"admin@example.com","password":"$password","app_id":"055b4c02-005e-4036-a4b3-7ab1eaccc840"}' | jq -r .access_token)
  curl -s localhost:8080/api/v1/clusters -H "Authorization: Bearer \$TOKEN"

Delete everything with: hack/quickstart.sh --delete
EOF
