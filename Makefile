.PHONY: all run test build fmt vet tidy

GO      ?= go
PKG     := ./...
API     := ./cmd/api
VERSION := $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS := -ldflags "-X main.version=$(VERSION)"

all: test build

run:
	$(GO) run $(API)

test:
	$(GO) test $(PKG)

build:
	$(GO) build $(LDFLAGS) -o bin/api $(API)

fmt:
	$(GO) fmt $(PKG)

vet:
	$(GO) vet $(PKG)

tidy:
	$(GO) mod tidy
