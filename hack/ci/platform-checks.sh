#!/usr/bin/env bash
# The repository-wide checks of the CI and Hygiene workflows, for the
# platform's own build system (.kubeopera/pipelines.yaml). It runs in the
# golang image on a clone of one commit: sign-off, secrets, binaries, shared
# package copies and licences, and the build, tests and lint of the modules that
# have no image. Every other module is tested and linted by its image's pipeline.
#   hack/ci/platform-checks.sh
# A pull request is compared with main, a push to main with the commit before.
set -euo pipefail
cd "$(dirname "$0")/../.."

GITLEAKS_VERSION=8.30.1
GITLEAKS_SHA256=551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb
GO_LICENSES_VERSION=v2.0.1
REPOSITORY=${REPOSITORY:-https://github.com/tantiliumlabs/cloudrunner.git}

head=$(git rev-parse HEAD)
unshallow=()
[[ $(git rev-parse --is-shallow-repository) == false ]] || unshallow=(--unshallow)
git fetch -q "${unshallow[@]}" "$REPOSITORY" "$head"
git fetch -q "$REPOSITORY" main
main=$(git rev-parse FETCH_HEAD)
if git merge-base --is-ancestor "$head" "$main"; then
  pull_request=false base=$(git rev-parse "$head^")
else
  pull_request=true base=$(git merge-base "$main" "$head")
fi
echo "checking $base..$head (pull request: $pull_request)"

failed=()
check() { # NAME COMMAND...
  local name=$1; shift
  echo "== $name"
  if "$@"; then echo "$name: ok"; else echo "$name: FAILED"; failed+=("$name"); fi
}
changed_modules() {
  hack/changed-modules.py "$base" "$head" | python3 -c 'import json, sys; print("\n".join(json.load(sys.stdin)["module"]))'
}

secrets() {
  local dir; dir=$(mktemp -d)
  curl -fsSL -o "$dir/gitleaks.tgz" "https://github.com/gitleaks/gitleaks/releases/download/v${GITLEAKS_VERSION}/gitleaks_${GITLEAKS_VERSION}_linux_x64.tar.gz" &&
    echo "$GITLEAKS_SHA256  $dir/gitleaks.tgz" | sha256sum -c --quiet &&
    tar -xzf "$dir/gitleaks.tgz" -C "$dir" gitleaks || return 1
  "$dir/gitleaks" git --redact --verbose --no-banner --no-color --log-opts="$base..$head" .
}
shared_packages() {
  scripts/sync-shared-packages.sh > /dev/null && git diff --exit-code && return
  echo "A copy of a pkg/ package differs from its source. Run scripts/sync-shared-packages.sh and commit the result."
  return 1
}
no_image() { # MODULE
  (cd "$1" && GOWORK=off go build ./... && GOWORK=off go test -race ./... && sh ../../hack/ci/lint.sh)
}

modules=$(changed_modules)
PATH=$PATH:$(go env GOPATH)/bin
if $pull_request; then check dco hack/check-dco.sh "$base" "$head"; fi
check secrets secrets
check binaries hack/check-binaries.sh
check shared-packages shared_packages
if [[ -n $modules ]]; then go install "github.com/google/go-licenses/v2@$GO_LICENSES_VERSION"; fi
for m in $modules; do
  # go-licenses must run with the Go it was built with.
  GOTOOLCHAIN=local check "licenses $m" hack/check-licenses.sh "$m"
  case "$m" in services/gitops-scaffolder | tools/eks-token-helper) check "module $m" no_image "$m" ;; esac
done

if [[ ${#failed[@]} -gt 0 ]]; then
  printf 'failed: %s\n' "${failed[@]}"
  exit 1
fi
echo "all checks passed"
