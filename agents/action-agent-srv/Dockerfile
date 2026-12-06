FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH
WORKDIR /app
RUN apk --no-cache add git ca-certificates
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -o action-agent-srv ./cmd/server

FROM alpine:latest
RUN apk --no-cache add ca-certificates
WORKDIR /app/
COPY --from=builder --chmod=0755 /app/action-agent-srv /app/action-agent-srv
COPY --from=builder /app/migrations ./migrations
EXPOSE 8094
ENTRYPOINT ["/app/action-agent-srv"]
