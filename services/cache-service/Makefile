.PHONY: tidy proto swagger

tidy:
	go mod tidy

# Generates Go code from proto/cache.proto.
# Requires protoc + plugins (protoc-gen-go, protoc-gen-go-grpc).
proto:
	protoc \
		--go_out=. --go_opt=paths=source_relative \
		--go-grpc_out=. --go-grpc_opt=paths=source_relative \
		proto/cache.proto

# Generates Swagger docs (docs/*) from Swag annotations.
# Requires: go install github.com/swaggo/swag/cmd/swag@latest
swagger:
	swag init -g cmd/server/main.go -o docs --parseDependency --parseInternal
