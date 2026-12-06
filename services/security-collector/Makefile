PROTO_DIR := proto
PROTO_FILES := $(PROTO_DIR)/collector.proto

.PHONY: proto tools swagger build test

proto:
	protoc -I $(PROTO_DIR) --go_out=$(PROTO_DIR) --go-grpc_out=$(PROTO_DIR) $(PROTO_FILES)

tools:
	go install google.golang.org/protobuf/cmd/protoc-gen-go@v1.33.0
	go install google.golang.org/grpc/cmd/protoc-gen-go-grpc@v1.62.1
	go install github.com/swaggo/swag/cmd/swag@v1.16.3

swagger:
	swag init -g cmd/server/main.go -o docs

build:
	go build ./...

test:
	go test ./...
