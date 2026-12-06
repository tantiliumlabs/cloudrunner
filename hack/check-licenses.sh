#!/usr/bin/env bash
# Fail if a module depends on a forbidden or restricted licence (GPL family,
# SSPL, ...) or one go-licenses can't identify. MPL-2.0 ("reciprocal") is
# allowed and listed in NOTICE.
#   hack/check-licenses.sh MODULE_DIR
set -euo pipefail
cd "${1:?module dir}"
GOWORK=off GOFLAGS=-mod=mod go-licenses check ./... \
  --ignore github.com/tantiliumlabs/cloudrunner \
  --disallowed_types=forbidden,restricted,unknown
