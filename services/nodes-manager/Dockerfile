# Build stage
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH

WORKDIR /app

# Install dependencies
RUN apk add --no-cache git make

# Copy go mod files
COPY go.mod go.sum ./

# Download dependencies
RUN go mod download

# Copy source code
COPY . .

# Build application
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -a -installsuffix cgo -o node-service ./cmd/manager

# Final stage
FROM alpine:latest

RUN apk --no-cache add ca-certificates

WORKDIR /app

# Copy the binary from builder
COPY --from=builder /app/node-service .
RUN chmod +x ./node-service

# Copy config template
COPY config/ ./config/

# Migrations are read from disk at startup (goose.Up(sqldb, "migrations")
# in cmd/manager/main.go) -- omitting this copy meant every deploy ran
# against a completely empty "migrations" lookup with no migration ever
# applied, silently, since main.go only warns (not fatals) on that error.
COPY migrations/ ./migrations/

EXPOSE 8080 8081

CMD ["./node-service", "-config=/app/config/config.yaml"]
