PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin

.PHONY: build install test lint verify check

build:
	go build -o bin/hex ./cmd/hex

install: build
	install -d $(BINDIR)
	install -m 0755 bin/hex $(BINDIR)/hex

test:
	go test -race -count=1 ./...

lint:
	golangci-lint run ./...

verify:
	go run ./cmd/hex __verify

check: lint test verify
