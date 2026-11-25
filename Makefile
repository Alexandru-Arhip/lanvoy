# Common tasks. `make check` does what GitHub Actions verifies on each pull request.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

TOOLS := go tool -modfile=tools/go.mod
NPM   := npm --prefix web

# Development builds and tests carry the dev tag: they read their data key
# from a file. Release builds, which make package makes, take it from the TPM.
TAGS := dev

# The development database, in the PostgreSQL that compose.yaml runs.
DEV_DATABASE_URL  := postgres://lanvoy@127.0.0.1:5432/lanvoy?sslmode=disable
DEV_MIGRATION_URL := postgres://postgres@127.0.0.1:5432/lanvoy?sslmode=disable
DEV_KEY_FILE      := .dev/data.key
DEV_TLS_CERT      := .dev/tls/cert.pem
DEV_TLS_KEY       := .dev/tls/key.pem

# The package's version rises with every commit, so a newer build always
# upgrades an older one, until Lanvoy has releases.
DEB_VERSION ?= 0.1.0~dev.$(shell TZ=UTC git log -1 --format=%cd --date=format-local:%Y%m%d%H%M%S).$(shell git rev-parse --short HEAD)
PACKAGE     := bin/lanvoy_$(DEB_VERSION)_amd64.deb
RELEASE     := bin/release/lanvoy

# The tools that build the image, from image/Containerfile.
IMAGE_TOOLS := lanvoy-image-tools

# The end-to-end test's own database, made anew each run.
E2E_DATABASE_URL  := postgres://lanvoy@127.0.0.1:5432/lanvoy_e2e?sslmode=disable
E2E_MIGRATION_URL := postgres://postgres@127.0.0.1:5432/lanvoy_e2e?sslmode=disable

# ShellCheck's official image, pinned by digest.
SHELLCHECK := koalaman/shellcheck:v0.11.0@sha256:61862eba1fcf09a484ebcc6feea46f1782532571a34ed51fedf90dd25f925a8d

.DEFAULT_GOAL := help

.PHONY: help fmt lint test build package image check clean generate serve web-dev db-up db-down create-admin lab-up lab-down lab-test lab-e2e lab-image \
	go-check go-lint go-test go-build shell-lint \
	web-check web-lint web-test web-build

help: ## List the tasks
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9-]+:.*## / {printf "  %-13s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

fmt: web/node_modules ## Format the Go code, the interface and the shell scripts
	$(TOOLS) golangci-lint fmt
	$(NPM) run format
	$(TOOLS) shfmt -w lab packaging image

lint: go-lint web-lint shell-lint ## Verify formatting, lint, check types and find known vulnerabilities

test: go-test web-test ## Run the tests

build: web-build ## Build the interface and bin/lanvoy with it built in
	go build -trimpath -tags $(TAGS),webui -ldflags "-X main.version=$(VERSION)" -o bin/lanvoy ./cmd/lanvoy

package: web-build ## Build a release of Lanvoy and its Debian package, as bin/lanvoy_VERSION_amd64.deb
	go build -trimpath -tags webui -ldflags "-X main.version=$(VERSION)" -o $(RELEASE) ./cmd/lanvoy
	packaging/build.sh '$(DEB_VERSION)' $(RELEASE) $(PACKAGE)

image: package ## Build the Lanvoy machine image, as bin/image/lanvoy.raw and lanvoy.qcow2
	docker build --quiet --tag $(IMAGE_TOOLS) --file image/Containerfile image
	rm -rf bin/image && mkdir -p bin/image/packages bin/image-cache
	cp $(PACKAGE) bin/image/packages/
	docker run --rm --privileged --volume "$(CURDIR):/src" --workdir /src/image $(IMAGE_TOOLS) sh -c ' \
		mkosi --package-directory=/src/bin/image/packages --cache-directory=/src/bin/image-cache \
			--output-directory=/src/bin/image --force build \
		&& qemu-img convert -O qcow2 /src/bin/image/lanvoy.raw /src/bin/image/lanvoy.qcow2; \
		status=$$?; chown -R $(shell id -u):$(shell id -g) /src/bin/image /src/bin/image-cache; exit $$status'

check: go-check web-check shell-lint ## Do what GitHub Actions verifies on each pull request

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

lab-test: db-up package ## Prove the connector and the package on the lab machines; run make lab-up first
	LANVOY_PACKAGE=$(abspath $(PACKAGE)) \
		go test -tags '$(TAGS) lab' -count=1 -timeout 30m -v -run '^TestLab' ./internal/machines/ ./packaging/

lab-e2e: db-up build ## Walk the done condition in a browser on the lab; run make lab-up first
	echo "DROP DATABASE IF EXISTS lanvoy_e2e WITH (FORCE)" | docker compose exec -T postgres psql --quiet --username=postgres
	echo "CREATE DATABASE lanvoy_e2e" | docker compose exec -T postgres psql --quiet --username=postgres
	LANVOY_MIGRATION_DATABASE_URL='$(E2E_MIGRATION_URL)' bin/lanvoy migrate
	cd web && npx playwright install chromium
	cd web && LANVOY_DATABASE_URL='$(E2E_DATABASE_URL)' LANVOY_DEV_KEY_FILE=../$(DEV_KEY_FILE) \
		LANVOY_TLS_CERT=../$(DEV_TLS_CERT) LANVOY_TLS_KEY=../$(DEV_TLS_KEY) npx playwright test

lab-image: image ## Boot the image in the lab, set it up through its serial console, and check it
	lab/lab.sh image-up
	go test -tags '$(TAGS) lab' -count=1 -timeout 30m -v -run '^TestLabImage' ./image/
	lab/lab.sh image-down

shell-lint:
	$(TOOLS) shfmt -d lab packaging image
	docker run --rm --volume "$(CURDIR):/mnt:ro" --workdir /mnt $(SHELLCHECK) \
		lab/lab.sh image/mkosi.postinst.chroot packaging/build.sh packaging/prepare packaging/DEBIAN/preinst packaging/DEBIAN/postinst packaging/DEBIAN/prerm packaging/DEBIAN/postrm

# A random data key, readable by its owner only.
$(DEV_KEY_FILE):
	mkdir -p $(@D)
	umask 077 && od -An -tx1 -N32 /dev/urandom | tr -d ' \n' > $@

go-check: go-lint go-build go-test

go-lint:
	go mod tidy -diff
	cd tools && go mod tidy -diff
	$(TOOLS) golangci-lint run
	@# A release build's own files, which the dev tag leaves out.
	$(TOOLS) golangci-lint run --build-tags lab ./cmd/...
	go vet ./...
	@# oapi-codegen writes where its settings say, so a copy points elsewhere.
	@dir=$$(mktemp -d) && sed "s|^output:.*|output: $$dir/api.gen.go|" api/oapi-codegen.yaml > $$dir/settings.yaml && \
		$(TOOLS) oapi-codegen -config $$dir/settings.yaml api/openapi.yaml && \
		if cmp -s $$dir/api.gen.go internal/api/api.gen.go; then rm -rf $$dir; \
		else rm -rf $$dir; echo "internal/api/api.gen.go is out of date: run make generate"; exit 1; fi
	$(TOOLS) govulncheck -tags $(TAGS) ./...

go-test: db-up
	go test -race -shuffle=on -tags $(TAGS) ./...
	go test -race -shuffle=on ./cmd/lanvoy/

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
