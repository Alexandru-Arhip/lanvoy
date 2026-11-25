# Common tasks. `make check` does what GitHub Actions verifies on each pull request.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

TOOLS := go tool -modfile=tools/go.mod
NPM   := npm --prefix web

# Step 1 builds carry the dev tag: they read their data key from a file.
# Step 2 keeps the key in the TPM and drops the tag.
TAGS := dev

# The development database, in the PostgreSQL that compose.yaml runs.
DEV_DATABASE_URL  := postgres://lanvoy@127.0.0.1:5432/lanvoy?sslmode=disable
DEV_MIGRATION_URL := postgres://postgres@127.0.0.1:5432/lanvoy?sslmode=disable
DEV_KEY_FILE      := .dev/data.key

.DEFAULT_GOAL := help

.PHONY: help fmt lint test build check clean db-up db-down create-admin \
	go-check go-lint go-test go-build \
	web-check web-lint web-test web-build

help: ## List the tasks
	@awk 'BEGIN {FS = ":.*## "} /^[a-z-]+:.*## / {printf "  %-13s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

fmt: web/node_modules ## Format the Go code and the interface
	$(TOOLS) golangci-lint fmt
	$(NPM) run format

lint: go-lint web-lint ## Verify formatting, lint, check types and find known vulnerabilities

test: go-test web-test ## Run the tests

build: web-build go-build ## Build the interface and bin/lanvoy

check: go-check web-check ## Do what GitHub Actions verifies on each pull request

clean: ## Remove what the build made
	rm -rf bin web/dist

db-up: $(DEV_KEY_FILE) ## Start PostgreSQL, with a migrated development database
	docker compose up --detach --wait
	echo "SELECT 'CREATE DATABASE lanvoy' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'lanvoy')\gexec" \
		| docker compose exec -T postgres psql --quiet --username=postgres
	LANVOY_MIGRATION_DATABASE_URL='$(DEV_MIGRATION_URL)' go run -tags $(TAGS) ./cmd/lanvoy migrate

db-down: ## Stop PostgreSQL and discard its data
	docker compose down

create-admin: db-up ## Create the first admin in the development database
	LANVOY_DATABASE_URL='$(DEV_DATABASE_URL)' LANVOY_DEV_KEY_FILE=$(DEV_KEY_FILE) \
		go run -tags $(TAGS) ./cmd/lanvoy create-admin

# A random data key, readable by its owner only.
$(DEV_KEY_FILE):
	mkdir -p $(@D)
	umask 077 && od -An -tx1 -N32 /dev/urandom | tr -d ' \n' > $@

go-check: go-lint go-build go-test

go-lint:
	go mod tidy -diff
	cd tools && go mod tidy -diff
	$(TOOLS) golangci-lint run
	go vet ./...
	$(TOOLS) govulncheck -tags $(TAGS) ./...

go-test: db-up
	go test -race -shuffle=on -tags $(TAGS) ./...

go-build:
	go build -trimpath -tags $(TAGS) -ldflags "-X main.version=$(VERSION)" -o bin/lanvoy ./cmd/lanvoy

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
