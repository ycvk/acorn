GO_PACKAGES := $(shell go list ./...)

GOLANGCI_LINT := $(shell which golangci-lint 2>/dev/null)
GOIMPORTS := $(shell which goimports 2>/dev/null)

.PHONY: help test test-architecture vet lint format format-check

help:
	@echo "make test          # go test ./..."
	@echo "make vet           # go vet ./..."
	@echo "make lint          # run golangci-lint"
	@echo "make format        # auto-fix: goimports"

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

format:
ifndef GOIMPORTS
	$(error goimports not found — install: go install golang.org/x/tools/cmd/goimports@latest)
endif
	gofmt -w .
	goimports -w .

format-check:
	@[ -z "$$(gofmt -l .)" ] || (gofmt -l . && false)
ifndef GOIMPORTS
	$(error goimports not found — install: go install golang.org/x/tools/cmd/goimports@latest)
endif
	@[ -z "$$(goimports -l .)" ] || (goimports -l . && false)
