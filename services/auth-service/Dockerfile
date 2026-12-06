FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH

# Install build dependencies
RUN apk add --no-cache git make

WORKDIR /app

# Copy go mod files
COPY go.mod go.sum ./
RUN go mod download

# Install swag
RUN go install github.com/swaggo/swag/cmd/swag@latest

# Copy source code
COPY . .

# Generate swagger docs
RUN swag init -g cmd/server/main.go -o docs --parseDependency --parseInternal

# Build the application
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -a -installsuffix cgo -o auth-service cmd/server/main.go
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -a -installsuffix cgo -o auth-migrate cmd/migrate/main.go

# Final stage
FROM alpine:latest

RUN apk --no-cache add ca-certificates tzdata

RUN addgroup -g 1000 -S app && adduser -u 1000 -S app -G app

WORKDIR /app

# Copy binary and migrations
COPY --from=builder /app/auth-service /app/auth-service
COPY --from=builder /app/auth-migrate /app/auth-migrate
COPY --from=builder /app/migrations /app/migrations
COPY --from=builder /app/docs /app/docs

RUN chown -R 1000:1000 /app \
    && chmod 0755 /app/auth-service /app/auth-migrate

USER 1000:1000

EXPOSE 8081

CMD ["/app/auth-service"]