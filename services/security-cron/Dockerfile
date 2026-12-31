# security-cron/Dockerfile
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH

WORKDIR /app

RUN apk --no-cache add git

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -a -installsuffix cgo -o security-cron ./cmd/server

# kubeaudit is built from source: upstream is archived (last release v0.22.2,
# Aug 2024) and its release binary was built with Go 1.22.1 and
# go-restful v2.9.5, which the image scan flags as fixable CRITICALs
# (CVE-2024-24790, CVE-2025-68121, CVE-2022-1996). Same release, checked
# against its commit; current Go; go-restful, logrus and golang.org/x
# raised to fixed versions (govulncheck clean). Static, so no glibc shim.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS kubeaudit
ARG TARGETOS TARGETARCH
ARG KUBEAUDIT_VERSION=0.22.2
ARG KUBEAUDIT_COMMIT=92c3147139a73eab8f6c9cbf9a1ee4d9c4196bd8
RUN apk --no-cache add git \
 && git clone --depth 1 --branch "v${KUBEAUDIT_VERSION}" https://github.com/Shopify/kubeaudit /src \
 && test "$(git -C /src rev-parse HEAD)" = "${KUBEAUDIT_COMMIT}"
WORKDIR /src
RUN go mod edit -replace github.com/emicklei/go-restful=github.com/emicklei/go-restful@v2.16.0+incompatible \
 && go get github.com/sirupsen/logrus@v1.10.2 \
      golang.org/x/net@v0.65.0 golang.org/x/crypto@v0.62.0 golang.org/x/sys@v0.51.0 \
      golang.org/x/text@v0.45.0 golang.org/x/oauth2@v0.38.0 \
 && go mod tidy \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/kubeaudit ./cmd

FROM alpine:latest

RUN apk --no-cache add ca-certificates curl

# kubeaudit (Pod Security Standards scanner, checks K8s API objects via the
# in-cluster ServiceAccount this pod already has) and cosign (image-signature
# verification) are invoked via exec.CommandContext (see kubeaudit_scanner.go/
# supplychain_scanner.go) but were never actually installed in this image --
# confirmed live: kubeaudit's cron run has been failing with "executable
# file not found in $PATH" for at least the last 48h of logs checked.
# cosign is a pinned GitHub release binary; kubeaudit comes from the
# kubeaudit build stage above (neither ships in Alpine's package repos).
#
# kube-bench is a THIRD tool this same pattern applies to (also currently
# broken, same missing-binary error) but is deliberately NOT installed
# here: its CIS checks read host files (kubelet config, static pod
# manifests, cert permissions under /etc/kubernetes, /var/lib/kubelet) that
# require hostPath mounts + privileged/hostPID access this Deployment
# doesn't have and isn't shaped for (confirmed live: no hostPath volumes,
# plain Deployment, readOnlyRootFilesystem: true). Installing the binary
# alone would just trade one failure mode for a different one ("permission
# denied" / "file not found" reading host paths instead of "executable not
# found"). Needs its own pass to either redeploy kube-bench scanning as a
# DaemonSet/Job with host access (the shape its own official Helm chart
# uses) or drop it from this service entirely -- not a Dockerfile fix.
ARG COSIGN_VERSION=3.1.3
ARG TARGETARCH

RUN curl -fsSL -o /usr/local/bin/cosign \
      "https://github.com/sigstore/cosign/releases/download/v${COSIGN_VERSION}/cosign-linux-${TARGETARCH}" \
 && chmod +x /usr/local/bin/cosign
COPY --from=kubeaudit /out/kubeaudit /usr/local/bin/kubeaudit

WORKDIR /app/

COPY --from=builder /app/security-cron .

EXPOSE 8089
CMD ["./security-cron"]
