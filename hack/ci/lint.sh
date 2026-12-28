#!/bin/sh
# golangci-lint for the module in the current directory, at the version the CI
# workflow uses. For the platform's own build system, in the golang image.
#   cd MODULE && sh ../../hack/ci/lint.sh
set -eu
VERSION=2.15.0
SHA256=9b7fe6a6bf6334b98decf8d86b11415ea7889afdabdd1959fdce23af2a9ebcea

name="golangci-lint-$VERSION-linux-amd64"
dir="${TMPDIR:-/tmp}/$name"
if [ ! -x "$dir/golangci-lint" ]; then
  mkdir -p "$dir"
  wget -q -O "$dir.tar.gz" "https://github.com/golangci/golangci-lint/releases/download/v$VERSION/$name.tar.gz"
  echo "$SHA256  $dir.tar.gz" | sha256sum -c - > /dev/null
  tar -xzf "$dir.tar.gz" -C "$dir" --strip-components=1
fi
# Slower than the workflow's limit: there is no cache between runs.
CGO_ENABLED=0 GOWORK=off "$dir/golangci-lint" run --timeout=20m
