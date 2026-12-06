# Dockerfile - Multi-stage build for Go AI Agent

# Stage 1: Build
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH

# Install dependencies
RUN apk add --no-cache git ca-certificates

# Set working directory
WORKDIR /app

# Copy go mod files
COPY go.mod go.sum ./

# Download dependencies
RUN go mod download

# Copy source code
COPY . .

# Build the application
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -a -installsuffix cgo -o ai-agent ./cmd

# Stage 2: Runtime
FROM alpine:latest
ARG TARGETARCH

# Install kubectl
RUN apk add --no-cache ca-certificates curl && \
    curl -LO "https://dl.k8s.io/release/$(curl -L -s https://dl.k8s.io/release/stable.txt)/bin/linux/${TARGETARCH}/kubectl" && \
    chmod +x kubectl && \
    mv kubectl /usr/local/bin/

# Create non-root user
RUN addgroup -g 1000 agent && \
    adduser -D -u 1000 -G agent agent

# Set working directory
WORKDIR /home/agent

# Copy binary from builder
COPY --from=builder /app/ai-agent .

# Copy scripts directory (if exists)
COPY --chown=agent:agent scripts/ ./scripts/

# Change ownership
RUN chown -R agent:agent /home/agent

# Switch to non-root user
USER agent

# Set entrypoint
ENTRYPOINT ["./ai-agent"]

# Default command (no positional/required flags - all have defaults)
CMD []