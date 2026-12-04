.PHONY: build test test-integration lint check

build:
	go build -o bin/rest ./cmd/rest

test:
	go test -race ./...

# Needs BASEVEO_REST_TEST_DATABASE_URL pointing at a disposable database, as a superuser:
# the tests create roles and drop the integration schema.
test-integration:
	go test -race -count=1 -tags integration ./internal/postgres/...

lint:
	golangci-lint run ./...

check: lint test build
