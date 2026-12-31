FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder
ARG TARGETOS TARGETARCH
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
# Migrations are embedded in the binary.
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o plimsoll ./cmd/server

FROM gcr.io/distroless/static:nonroot
COPY --from=builder /app/plimsoll /plimsoll
USER nonroot:nonroot
EXPOSE 8117
ENTRYPOINT ["/plimsoll"]
