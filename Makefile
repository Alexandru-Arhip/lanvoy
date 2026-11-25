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
DEV_TLS_CERT      := .dev/tls/cert.pem
DEV_TLS_KEY       := .dev/tls/key.pem

# The end-to-end test's own database, made anew each run.
E2E_DATABASE_URL  := postgres://lanvoy@127.0.0.1:5432/lanvoy_e2e?sslmode=disable
E2E_MIGRATION_URL := postgres://postgres@127.0.0.1:5432/lanvoy_e2e?sslmode=disable

# ShellCheck's official image, pinned by digest.
SHELLCHECK := koalaman/shellcheck:v0.11.0@sha256:61862eba1fcf09a484ebcc6feea46f1782532571a34ed51fedf90dd25f925a8d

.DEFAULT_GOAL := help

.PHONY: help fmt lint test build check clean generate serve web-dev db-up db-down create-admin lab-up lab-down lab-test lab-e2e \
	go-check go-lint go-test go-build lab-lint \
	web-check web-lint web-test web-build

help: ## List the tasks
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9-]+:.*## / {printf "  %-13s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

fmt: web/node_modules ## Format the Go code, the interface and the lab's script
	$(TOOLS) golangci-lint fmt
	$(NPM) run format
	$(TOOLS) shfmt -w lab

lint: go-lint web-lint lab-lint ## Verify formatting, lint, check types and find known vulnerabilities

test: go-test web-test ## Run the tests

build: web-build ## Build the interface and bin/lanvoy with it built in
	go build -trimpath -tags $(TAGS),webui -ldflags "-X main.version=$(VERSION)" -o bin/lanvoy ./cmd/lanvoy

check: go-check web-check lab-lint ## Do what GitHub Actions verifies on each pull request

clean: ## Remove what the build made
	rm -rf bin web/dist

generate: web/node_modules ## Generate the API's Go and TypeScript code from api/openapi.yaml
	$(TOOLS) oapi-codegen -config api/oapi-codegen.yaml api/openapi.yaml
	$(NPM) run generate:api

serve: db-up web-build ## Run Lanvoy on https://127.0.0.1:8443 with the development database
	LANVOY_DATABASE_URL='$(DEV_DATABASE_URL)' LANVOY_DEV_KEY_FILE=$(DEV_KEY_FILE) \
	LANVOY_TLS_CERT=$(DEV_TLS_CERT) LANVOY_TLS_KEY=$(DEV_TLS_KEY) \
		go run -tags $(TAGS),webui ./cmd/lanvoy serve

web-dev: web/node_modules ## Run the interface from source on https://localhost:5173, beside make serve
	$(NPM) run dev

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

lab-up: ## Create the two lab machines in libvirt
	lab/lab.sh up

lab-down: ## Destroy the lab machines; the verified image stays
	lab/lab.sh down

lab-test: db-up ## Prove the connector on the lab machines; run make lab-up first
	go test -tags '$(TAGS) lab' -count=1 -timeout 20m -v -run '^TestLab' ./internal/machines/

lab-e2e: db-up build ## Walk the done condition in a browser on the lab; run make lab-up first
	echo "DROP DATABASE IF EXISTS lanvoy_e2e WITH (FORCE)" | docker compose exec -T postgres psql --quiet --username=postgres
	echo "CREATE DATABASE lanvoy_e2e" | docker compose exec -T postgres psql --quiet --username=postgres
	LANVOY_MIGRATION_DATABASE_URL='$(E2E_MIGRATION_URL)' bin/lanvoy migrate
	cd web && npx playwright install chromium
	cd web && LANVOY_DATABASE_URL='$(E2E_DATABASE_URL)' LANVOY_DEV_KEY_FILE=../$(DEV_KEY_FILE) \
		LANVOY_TLS_CERT=../$(DEV_TLS_CERT) LANVOY_TLS_KEY=../$(DEV_TLS_KEY) npx playwright test

lab-lint:
	$(TOOLS) shfmt -d lab
	docker run --rm --volume "$(CURDIR)/lab:/mnt:ro" --workdir /mnt $(SHELLCHECK) lab.sh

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
	@# oapi-codegen writes where its settings say, so a copy points elsewhere.
	@dir=$$(mktemp -d) && sed "s|^output:.*|output: $$dir/api.gen.go|" api/oapi-codegen.yaml > $$dir/settings.yaml && \
		$(TOOLS) oapi-codegen -config $$dir/settings.yaml api/openapi.yaml && \
		if cmp -s $$dir/api.gen.go internal/api/api.gen.go; then rm -rf $$dir; \
		else rm -rf $$dir; echo "internal/api/api.gen.go is out of date: run make generate"; exit 1; fi
	$(TOOLS) govulncheck -tags $(TAGS) ./...

go-test: db-up
	go test -race -shuffle=on -tags $(TAGS) ./...

go-build:
	go build -trimpath -tags $(TAGS) -ldflags "-X main.version=$(VERSION)" -o bin/lanvoy ./cmd/lanvoy

web-check: web-lint web-test web-build

web-lint: web/node_modules
	$(NPM) run --silent generate:api -- --check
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
