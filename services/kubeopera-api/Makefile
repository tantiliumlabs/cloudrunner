.PHONY: run build test clean

run:
	go run ./cmd/api

build:
	go build -o bin/kubeopera-api ./cmd/api

test:
	go test ./...

clean:
	rm -rf bin/

docker-build:
	docker build -t kubeopera-api -f docker/Dockerfile .

docker-run:
	docker run -p 8080:8080 --env-file .env kubeopera-api
