FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH

RUN apk add --no-cache git make

WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
    -ldflags="-w -s" \
    -o kubeopera-api \
    ./cmd/api

RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
    -ldflags="-w -s" \
    -o kubeopera-migrate \
    ./cmd/migrate

FROM alpine:3.19

RUN apk add --no-cache ca-certificates tzdata

RUN addgroup -g 1000 kubeopera && \
    adduser -D -u 1000 -G kubeopera kubeopera

WORKDIR /app

COPY --from=builder /build/kubeopera-api .
COPY --from=builder /build/kubeopera-migrate .
COPY --from=builder /build/migrations ./migrations

RUN chown -R kubeopera:kubeopera /app

USER kubeopera

EXPOSE 8080

HEALTHCHECK --interval=30s --timeout=3s --start-period=5s \
    CMD wget --no-verbose --tries=1 --spider http://localhost:8080/health || exit 1

ENTRYPOINT ["./kubeopera-api"]
