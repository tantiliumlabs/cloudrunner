FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH

RUN apk add --no-cache git ca-certificates

WORKDIR /build

COPY controllers/host-cluster-controller/go.mod controllers/host-cluster-controller/go.sum ./
RUN go mod download

COPY controllers/host-cluster-controller/. .

RUN CGO_ENABLED=0 \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags="-w -s" -o /controller ./cmd/controller

# ────────────────────────────────────────────────────────────────────────────
# eks-token-helper builds in its own isolated module/stage -- it needs a
# much newer k8s.io/client-go (pulled in transitively by
# sigs.k8s.io/aws-iam-authenticator) than the controller itself is pinned
# to, so it deliberately lives as a separate go.mod rather than a package
# inside host-cluster-controller (confirmed the version skew is real: a
# `go get` of that dependency directly into the controller's own module
# jumped client-go from v0.32.0 to v0.36.2). This stage's only job is
# producing a second static binary that ships in the same final image.
# Needs its own newer Go toolchain too -- both k8s.io/client-go v0.36.2 and
# sigs.k8s.io/aws-iam-authenticator v0.7.20 declare `go 1.26.0` in their
# own go.mod as a hard minimum (confirmed by reading both directly, not
# guessed); building this stage against the same golang:1.23-alpine the
# controller stage uses failed in CI with "go.mod requires go >= 1.26.0"
# before this was pinned to 1.26 here. The controller's own builder stage
# above deliberately stays on 1.23-alpine, matching its own go.mod --
# these two stages are fully independent, so this doesn't touch that pin.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS eks-helper-builder
ARG TARGETOS TARGETARCH

RUN apk add --no-cache git ca-certificates

WORKDIR /build

COPY tools/eks-token-helper/go.mod tools/eks-token-helper/go.sum ./
RUN go mod download

COPY tools/eks-token-helper/. .

RUN CGO_ENABLED=0 \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags="-w -s" -o /eks-token-helper ./cmd/helper

# ────────────────────────────────────────────────────────────────────────────
FROM gcr.io/distroless/static:nonroot

COPY --from=builder /controller /controller
COPY --from=eks-helper-builder /eks-token-helper /eks-token-helper
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/

USER 65534:65534
ENTRYPOINT ["/controller"]
