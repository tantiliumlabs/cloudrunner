FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH
WORKDIR /app
RUN apk --no-cache add git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o terraform-runner ./cmd/runner

# Pinned exact versions throughout, matching this platform's convention of
# never floating on `:latest` for anything it deploys.
# - Terraform 1.17.3 satisfies every environment's `required_version`
#   (">= 1.5.0", and ">= 1.10.0" where backend.tf uses use_lockfile).
# - kubectl 1.32.13 is the newest within the supported skew of the 1.31
#   cluster.
# Both are built with a current Go; the old 1.7.5 / 1.29.4 binaries carried
# CRITICAL Go and library CVEs that fail the platform pipeline's scan.
FROM debian:bookworm-slim
ARG TERRAFORM_VERSION=1.17.3
ARG KUBECTL_VERSION=1.32.13
ARG AWSCLI_VERSION=2.15.53
ARG TARGETARCH

RUN apt-get update && apt-get install -y --no-install-recommends \
        ca-certificates curl unzip git python3 python3-pip groff less \
    && curl -fsSLo /tmp/terraform.zip "https://releases.hashicorp.com/terraform/${TERRAFORM_VERSION}/terraform_${TERRAFORM_VERSION}_linux_${TARGETARCH}.zip" \
    && unzip /tmp/terraform.zip -d /usr/local/bin \
    && rm /tmp/terraform.zip \
    && curl -fsSLo /usr/local/bin/kubectl "https://dl.k8s.io/release/v${KUBECTL_VERSION}/bin/linux/${TARGETARCH}/kubectl" \
    && chmod +x /usr/local/bin/kubectl \
    && case "${TARGETARCH}" in arm64) awsarch=aarch64 ;; *) awsarch=x86_64 ;; esac \
    && curl -fsSLo /tmp/awscliv2.zip "https://awscli.amazonaws.com/awscli-exe-linux-${awsarch}-${AWSCLI_VERSION}.zip" \
    && unzip -q /tmp/awscliv2.zip -d /tmp \
    && /tmp/aws/install \
    && rm -rf /tmp/awscliv2.zip /tmp/aws \
    && apt-get purge -y unzip && apt-get autoremove -y && rm -rf /var/lib/apt/lists/*

WORKDIR /app
COPY --from=builder --chmod=0755 /app/terraform-runner /app/terraform-runner
ENTRYPOINT ["/app/terraform-runner"]
