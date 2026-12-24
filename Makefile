.PHONY: build test lint verify check

build:
	go build -o bin/hex ./cmd/hex

test:
	go test -race -count=1 ./...

lint:
	golangci-lint run ./...

verify:
	go run ./cmd/hex __verify

check: lint test verify
