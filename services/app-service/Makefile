BINARY=kubegenic

.PHONY: build
build:
	go build -o $(BINARY) ./cmd/kubegenic

.PHONY: run
run:
	go run ./cmd/kubegenic -schema examples/schema.yaml -out manifests

.PHONY: clean
clean:
	rm -f $(BINARY)
