.PHONY: build test lint check

build:
	go build -o bin/rest ./cmd/rest

test:
	go test -race ./...

lint:
	golangci-lint run ./...

check: lint test build
