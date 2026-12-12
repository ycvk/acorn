CONFIG ?= configs/acorn.local.yaml
BINARY ?= ./bin/acorn
GO_PACKAGES := $(shell go list ./...)

GOLANGCI_LINT := $(shell which golangci-lint 2>/dev/null)
GOIMPORTS := $(shell which goimports 2>/dev/null)

.PHONY: help build doctor oak-dev oak-build test test-architecture vet lint format format-check

help:
	@echo "make build         # build ./bin/acorn"
	@echo "make oak-dev       # run Oak, rebuilt as its code changes"
	@echo "make oak-build     # build Oak.app into cmd/oak/dist"
	@echo "make doctor        # run doctor with $(CONFIG)"
	@echo "make test          # go test ./..."
	@echo "make vet           # go vet ./..."
	@echo "make lint          # run golangci-lint"
	@echo "make format        # auto-fix: goimports"

build:
	@mkdir -p ./bin
	go build -o $(BINARY) ./cmd/acorn

doctor: build
	$(BINARY) doctor -c $(CONFIG)

oak-dev:
	go tool mygo dev cmd/oak

oak-build:
	go tool mygo build -skip-dmg cmd/oak

test:
	go test $(GO_PACKAGES)

test-architecture:
	go test ./tests/architecture

vet:
	go vet $(GO_PACKAGES)

lint:
ifndef GOLANGCI_LINT
	$(error golangci-lint not found — install: go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest)
endif
	golangci-lint run ./...
	go tool mygo vet internal/oak/ui
	go tool mygo vet cmd/oak

format:
ifndef GOIMPORTS
	$(error goimports not found — install: go install golang.org/x/tools/cmd/goimports@latest)
endif
	gofmt -w ./cmd ./internal ./tests
	goimports -w ./cmd ./internal ./tests

format-check:
	@[ -z "$$(gofmt -l ./cmd ./internal ./tests)" ] || (gofmt -l ./cmd ./internal ./tests && false)
ifndef GOIMPORTS
	$(error goimports not found — install: go install golang.org/x/tools/cmd/goimports@latest)
endif
	@[ -z "$$(goimports -l ./cmd ./internal ./tests)" ] || (goimports -l ./cmd ./internal ./tests && false)
