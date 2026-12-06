#!/usr/bin/env bash
# Fail if a module depends on a forbidden or restricted licence (GPL family,
# SSPL, ...) or one go-licenses can't identify. MPL-2.0 ("reciprocal") is
# allowed and listed in NOTICE.
#   hack/check-licenses.sh MODULE_DIR
set -euo pipefail
#
# Checked by hand and ignored, because go-licenses can't classify them:
#   github.com/jmespath/go-jmespath  Apache-2.0; its LICENSE file holds only
#                                    the short notice (via aws-sdk-go-v2/ec2).
cd "${1:?module dir}"
GOWORK=off GOFLAGS=-mod=mod go-licenses check ./... \
  --ignore github.com/tantiliumlabs/cloudrunner \
  --ignore github.com/jmespath/go-jmespath \
  --disallowed_types=forbidden,restricted,unknown
