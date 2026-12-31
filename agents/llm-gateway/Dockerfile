FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH
ARG VERSION=dev
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Migrations are embedded in the binary.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w -X main.version=${VERSION}" -o llm-gateway ./cmd/server

FROM gcr.io/distroless/static:nonroot
COPY --from=builder /app/llm-gateway /llm-gateway
USER nonroot:nonroot
EXPOSE 8119
ENTRYPOINT ["/llm-gateway"]
