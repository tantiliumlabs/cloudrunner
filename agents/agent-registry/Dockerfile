FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Migrations are embedded in the binary.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o agent-registry ./cmd/server

FROM gcr.io/distroless/static:nonroot
COPY --from=builder /app/agent-registry /agent-registry
USER nonroot:nonroot
EXPOSE 8118
ENTRYPOINT ["/agent-registry"]
