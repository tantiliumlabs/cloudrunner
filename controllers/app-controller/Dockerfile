FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH
WORKDIR /build
RUN apk add --no-cache git ca-certificates
# app-controller's go.mod replaces the kubegenic module with the
# sibling ../app-service module, so both modules must be present in the build
# context (context must be the repo root; see app-controller-ci.yml).
COPY services/app-service/ ./services/app-service/
COPY controllers/app-controller/go.mod controllers/app-controller/go.sum ./controllers/app-controller/
WORKDIR /build/controllers/app-controller
RUN go mod download
COPY controllers/app-controller/ ./
RUN CGO_ENABLED=0 \
    GOOS=$TARGETOS GOARCH=$TARGETARCH go build -ldflags="-w -s" -o /controller ./cmd/controller

FROM gcr.io/distroless/static:nonroot
COPY --from=builder /controller /controller
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
USER 65534:65534
ENTRYPOINT ["/controller"]
