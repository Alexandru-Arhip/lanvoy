# Common tasks. `make check` does what GitHub Actions verifies on each pull request.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

TOOLS := go tool -modfile=tools/go.mod
NPM   := npm --prefix web

.DEFAULT_GOAL := help

.PHONY: help fmt lint test build check clean db-up db-down \
	go-check go-lint go-test go-build \
	web-check web-lint web-test web-build

help: ## List the tasks
	@awk 'BEGIN {FS = ":.*## "} /^[a-z-]+:.*## / {printf "  %-10s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

fmt: web/node_modules ## Format the Go code and the interface
	$(TOOLS) golangci-lint fmt
	$(NPM) run format

lint: go-lint web-lint ## Verify formatting, lint, check types and find known vulnerabilities

test: go-test web-test ## Run the tests

build: web-build go-build ## Build the interface and bin/lanvoy

check: go-check web-check ## Do what GitHub Actions verifies on each pull request

clean: ## Remove what the build made
	rm -rf bin web/dist

db-up: ## Start PostgreSQL for development and the tests
	docker compose up --detach --wait

db-down: ## Stop PostgreSQL and discard its data
	docker compose down

go-check: go-lint go-build go-test

go-lint:
	go mod tidy -diff
	cd tools && go mod tidy -diff
	$(TOOLS) golangci-lint run
	$(TOOLS) govulncheck ./...

go-test: db-up
	go test -race -shuffle=on ./...

go-build:
	go build -trimpath -ldflags "-X main.version=$(VERSION)" -o bin/lanvoy ./cmd/lanvoy

web-check: web-lint web-test web-build

web-lint: web/node_modules
	$(NPM) run format:check
	$(NPM) run lint
	$(NPM) run typecheck

web-test: web/node_modules
	$(NPM) run test

web-build: web/node_modules
	$(NPM) run build

# Installs exactly what the lock file lists, again only when it changes.
web/node_modules: web/package-lock.json
	$(NPM) ci
	@touch $@
