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

# The certificate of the lab's mail server, which Lanvoy is given to trust.
MAILPIT_CERT := .dev/mailpit/cert.pem

# The package's version rises with every commit, so a newer build always
# upgrades an older one, until Lanvoy has releases.
DEB_VERSION ?= 0.1.0~dev.$(shell TZ=UTC git log -1 --format=%cd --date=format-local:%Y%m%d%H%M%S).$(shell git rev-parse --short HEAD)
PACKAGE     := bin/lanvoy_$(DEB_VERSION)_amd64.deb
RELEASE     := bin/release/lanvoy

# The tools that build the repository and the image, from image/Containerfile.
IMAGE_TOOLS := lanvoy-image-tools

# The Debian snapshot the repository and the boot image are built from; move
# it on purpose. make debian-fixes compares it with NEW_SNAPSHOT, today's by
# default.
SNAPSHOT     := 20261220T000000Z
NEW_SNAPSHOT ?= $(shell date -u +%Y%m%dT000000Z)

# Lanvoy's boot image, which the package carries, and what it is built from;
# it is built again when one of them changes.
BOOT_IMAGE   := bin/boot/lanvoy-boot.img
BOOT_SOURCES := $(shell find boot -type f) image/Containerfile bin/snapshot-$(SNAPSHOT)

# Where machines made from the image find Lanvoy's repository: the lab's, in
# development; release images list the public one, which GitHub Pages serves.
REPOSITORY_URL        ?= http://192.168.150.1:8080/
PUBLIC_REPOSITORY_URL :=

# The key that signs development builds of the repository, outside git.
REPOSITORY_GNUPG := .dev/repository-gnupg

# The key images trust: by default the one that signed the repository; release
# images trust the public half of Lanvoy's release key, which make release-key
# makes and git keeps.
TRUSTED_KEYRING :=
RELEASE_KEYRING := repository/lanvoy-archive-keyring.pgp

# Runs a command in the tools' container, with the files it writes given back
# to the developer.
in_tools = docker run --rm --privileged --volume "$(CURDIR):/src" --workdir /src $(IMAGE_TOOLS) sh -c \
	'$(1); status=$$?; chown -R $(shell id -u):$(shell id -g) $(2); exit $$status'


# The end-to-end test's own database, made anew each run.
E2E_DATABASE_URL  := postgres://lanvoy@127.0.0.1:5432/lanvoy_e2e?sslmode=disable
E2E_MIGRATION_URL := postgres://postgres@127.0.0.1:5432/lanvoy_e2e?sslmode=disable

# ShellCheck's official image, pinned by digest.
SHELLCHECK := koalaman/shellcheck:v0.11.0@sha256:61862eba1fcf09a484ebcc6feea46f1782532571a34ed51fedf90dd25f925a8d

.DEFAULT_GOAL := help

.PHONY: help fmt lint test build package repository image installer check clean generate serve web-dev web-demo db-up db-down mail-up create-admin lab-up lab-pve-base lab-down lab-test lab-e2e lab-image \
	boot-image release release-key debian-fixes lab-boot lab-install lab-pc lab-cluster \
	go-check go-lint go-test go-build shell-lint \
	web-check web-lint web-test web-build

help: ## List the tasks
	@awk 'BEGIN {FS = ":.*## "} /^[a-z0-9-]+:.*## / {printf "  %-13s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

fmt: web/node_modules ## Format the Go code, the interface and the shell scripts
	$(TOOLS) golangci-lint fmt
	$(NPM) run format
	$(TOOLS) shfmt -w lab packaging image repository boot

lint: go-lint web-lint shell-lint ## Verify formatting, lint, check types and find known vulnerabilities

test: go-test web-test ## Run the tests

build: web-build ## Build the interface and bin/lanvoy with it built in
	go build -trimpath -tags $(TAGS),webui -ldflags "-X main.version=$(VERSION)" -o bin/lanvoy ./cmd/lanvoy

package: web-build $(BOOT_IMAGE) ## Build a release of Lanvoy and its Debian package, with the boot image, as bin/lanvoy_VERSION_amd64.deb
	go build -trimpath -tags webui -ldflags "-X main.version=$(VERSION)" -o $(RELEASE) ./cmd/lanvoy
	go run ./packaging/copyright $(SNAPSHOT) >bin/copyright
	packaging/build.sh '$(DEB_VERSION)' $(RELEASE) $(BOOT_IMAGE) bin/copyright $(PACKAGE)

repository: package $(REPOSITORY_GNUPG) ## Build Lanvoy's package repository, in bin/repository, signed with the development key
	docker build --quiet --tag $(IMAGE_TOOLS) --file image/Containerfile image
	rm -rf bin/repository
	$(call in_tools,repository/build.sh $(SNAPSHOT) /src/$(PACKAGE) /src/$(REPOSITORY_GNUPG) /src/bin/repository /src/bin/repository-cache,/src/bin/repository /src/bin/repository-cache /src/$(REPOSITORY_GNUPG))

boot-image: $(BOOT_IMAGE) ## Build Lanvoy's boot image from the Debian snapshot, as bin/boot/lanvoy-boot.img

$(BOOT_IMAGE): $(BOOT_SOURCES)
	docker build --quiet --tag $(IMAGE_TOOLS) --file image/Containerfile image
	$(call in_tools,boot/build.sh $(SNAPSHOT) /src/bin/boot /src/bin/boot-cache,/src/bin/boot /src/bin/boot-cache)

# Marks the snapshot builds come from, so moving it builds them again.
bin/snapshot-%:
	mkdir -p bin
	rm -f bin/snapshot-*
	touch $@

image: repository ## Build the Lanvoy machine image from the repository, as bin/image/lanvoy.raw and lanvoy.qcow2
	$(call in_tools,image/build.sh $(REPOSITORY_URL) $(if $(TRUSTED_KEYRING),/src/$(TRUSTED_KEYRING)),/src/bin/image /src/bin/image-trees /src/bin/image-cache)

installer: image ## Build the installer, which writes the Lanvoy machine image onto a disk, as bin/installer/lanvoy-installer.iso
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o bin/installer/lanvoy-installer ./cmd/lanvoy-installer
	$(call in_tools,boot/build.sh $(SNAPSHOT) /src/bin/installer /src/bin/boot-cache /src/bin/installer/lanvoy-installer /src/bin/image/lanvoy.raw $(VERSION),/src/bin/installer /src/bin/boot-cache)

release: ## Build the release that HEAD's tag vMAJOR.MINOR.PATCH names, unsigned, in bin/publish: the repository, the installer, the image and their checksums
	@printf '%s\n' '$(VERSION)' | grep -Eqx 'v[0-9]+\.[0-9]+\.[0-9]+' || \
		{ echo 'make release: HEAD must be a clean checkout of a tag vMAJOR.MINOR.PATCH, not $(VERSION)' >&2; exit 1; }
	@case '$(PUBLIC_REPOSITORY_URL)' in https://*/) ;; *) echo 'make release: PUBLIC_REPOSITORY_URL must be an https:// address ending in /' >&2; exit 1;; esac
	@[ -f $(RELEASE_KEYRING) ] || { echo 'make release: $(RELEASE_KEYRING) is missing; make release-key makes it' >&2; exit 1; }
	$(MAKE) installer DEB_VERSION=$(VERSION:v%=%) REPOSITORY_URL=$(PUBLIC_REPOSITORY_URL) TRUSTED_KEYRING=$(RELEASE_KEYRING)
	rm -rf bin/publish
	mkdir -p bin/publish/files
	cp -R bin/repository bin/publish/repository
	cp bin/installer/lanvoy-installer.iso bin/publish/files/lanvoy-installer-$(VERSION:v%=%).iso
	@# Compressed within qcow2, which hypervisors import as it is: about half
	@# the size.
	$(call in_tools,qemu-img convert -c -O qcow2 /src/bin/image/lanvoy.qcow2 /src/bin/publish/files/lanvoy-$(VERSION:v%=%).qcow2,/src/bin/publish)
	cd bin/publish/files && sha256sum -- * >SHA256SUMS

release-key: ## Make Lanvoy's release key in RELEASE_KEY_DIR, a new folder kept offline, and its public half in repository/
	@[ -n '$(RELEASE_KEY_DIR)' ] || { echo 'make release-key: name a new folder on a medium kept offline: RELEASE_KEY_DIR=...' >&2; exit 1; }
	@[ ! -e '$(RELEASE_KEY_DIR)' ] || { echo 'make release-key: $(RELEASE_KEY_DIR) exists already' >&2; exit 1; }
	@[ ! -e $(RELEASE_KEYRING) ] || { echo 'make release-key: $(RELEASE_KEYRING) exists already: Lanvoy has its release key' >&2; exit 1; }
	docker build --quiet --tag $(IMAGE_TOOLS) --file image/Containerfile image
	mkdir -p '$(RELEASE_KEY_DIR)'
	docker run --rm --volume '$(abspath $(RELEASE_KEY_DIR)):/key' --volume "$(CURDIR):/src" --workdir /src $(IMAGE_TOOLS) sh -c \
		'repository/release-key.sh /key /src/$(RELEASE_KEYRING); status=$$?; chown -R $(shell id -u):$(shell id -g) /key /src/$(RELEASE_KEYRING); exit $$status'

debian-fixes: ## List what Debian changed in the packages Lanvoy builds in, from SNAPSHOT to NEW_SNAPSHOT, by default today's
	docker run --rm --volume "$(CURDIR):/src:ro" --workdir /src "$$(sed -n 's/^FROM //p' image/Containerfile)" \
		repository/fixes.sh $(SNAPSHOT) $(NEW_SNAPSHOT)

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

web-demo: web/node_modules ## Run the interface from source on localhost:5173 with sample data, without make serve
	$(NPM) run demo

db-up: $(DEV_KEY_FILE) ## Start PostgreSQL, with a migrated development database
	docker compose up --detach --wait
	echo "SELECT 'CREATE DATABASE lanvoy' WHERE NOT EXISTS (SELECT FROM pg_database WHERE datname = 'lanvoy')\gexec" \
		| docker compose exec -T postgres psql --quiet --username=postgres
	LANVOY_MIGRATION_DATABASE_URL='$(DEV_MIGRATION_URL)' go run -tags $(TAGS) ./cmd/lanvoy migrate

db-down: ## Stop PostgreSQL and the lab's mail server, and discard their data
	docker compose --profile lab down

mail-up: $(MAILPIT_CERT) ## Start the lab's mail server, Mailpit, at 127.0.0.1:1025, with its API at http://127.0.0.1:8025
	docker compose --profile lab up --detach --wait mailpit

create-admin: db-up ## Create the first admin in the development database
	LANVOY_DATABASE_URL='$(DEV_DATABASE_URL)' LANVOY_DEV_KEY_FILE=$(DEV_KEY_FILE) \
		go run -tags $(TAGS) ./cmd/lanvoy create-admin

lab-up: ## Create the lab machines in libvirt and their management interfaces; the first run also builds the Proxmox disk
	lab/lab.sh up

lab-pve-base: ## Build again the disk lab-pve is made from, from today's Proxmox packages; run make lab-down first
	lab/lab.sh pve-base

lab-down: ## Destroy the lab machines, their management interfaces and the copies of virtual media left in the pool; the verified images and the Proxmox disk stay
	lab/lab.sh down

lab-test: db-up mail-up repository ## Prove the connector, people's accounts, the package and the repository on the lab machines, one package at a time; run make lab-up first
	LANVOY_PACKAGE=$(abspath $(PACKAGE)) LANVOY_REPOSITORY=$(abspath bin/repository) LANVOY_LAB_MAIL_AUTHORITY=$(abspath $(MAILPIT_CERT)) \
		go test -tags '$(TAGS) lab' -count=1 -p 1 -timeout 45m -v -run '^TestLab' ./internal/machines/ ./internal/access/ ./internal/terminal/ ./internal/plan/ ./internal/catalog/ ./internal/mail/ ./packaging/

lab-e2e: db-up mail-up build $(BOOT_IMAGE) ## Walk the done condition in a browser on the lab; run make lab-up first
	echo "DROP DATABASE IF EXISTS lanvoy_e2e WITH (FORCE)" | docker compose exec -T postgres psql --quiet --username=postgres
	echo "CREATE DATABASE lanvoy_e2e" | docker compose exec -T postgres psql --quiet --username=postgres
	LANVOY_MIGRATION_DATABASE_URL='$(E2E_MIGRATION_URL)' bin/lanvoy migrate
	cd web && npx playwright install chromium
	cd web && LANVOY_DATABASE_URL='$(E2E_DATABASE_URL)' LANVOY_DEV_KEY_FILE=../$(DEV_KEY_FILE) \
		LANVOY_TLS_CERT=../$(DEV_TLS_CERT) LANVOY_TLS_KEY=../$(DEV_TLS_KEY) \
		LANVOY_BOOT_IMAGE=$(abspath $(BOOT_IMAGE)) LANVOY_E2E_MAIL_AUTHORITY=$(abspath $(MAILPIT_CERT)) \
		STATE_DIRECTORY=$(abspath .dev/e2e) npx playwright test

lab-boot: $(BOOT_IMAGE) ## Start the boot image on lab-metal from a USB stick, with Secure Boot, and as virtual media; run make lab-up first
	LANVOY_BOOT_IMAGE=$(abspath $(BOOT_IMAGE)) go test -tags '$(TAGS) lab' -count=1 -timeout 15m -v -run '^TestLabBoot' ./internal/boot/

lab-install: $(BOOT_IMAGE) ## Install each system of the catalog on lab-metal over Redfish, and Debian from a USB stick, then wipe it; run make lab-up first
	LANVOY_BOOT_IMAGE=$(abspath $(BOOT_IMAGE)) go test -tags '$(TAGS) lab install' -count=1 -timeout 180m -v \
		-run '^TestLab(LabMetalGetsEachSystem|AnInstallationThatDoesNotFinish|LabMetalGetsDebianFromAUSBStick|LabMetalIsWipedOverRedfish)' ./internal/machines/

lab-pc: $(BOOT_IMAGE) ## Install Proxmox VE from USB sticks, twice, on lab-metal made like a PC without a management interface, keeping what its serial port and screen show in .dev/lab-pc; run make lab-up first
	LANVOY_BOOT_IMAGE=$(abspath $(BOOT_IMAGE)) go test -tags '$(TAGS) lab install' -count=1 -timeout 120m -v \
		-run '^TestLabLabMetalAsAPCGetsProxmoxFromUSBSticks$$' ./internal/machines/

lab-cluster: $(BOOT_IMAGE) ## Form a cluster of lab-m1, lab-m2 and lab-m3 over Redfish, run guests on it, remove a member and add it back, attach a backup server on lab-metal, back guests up and restore them; run make lab-up first
	LANVOY_BOOT_IMAGE=$(abspath $(BOOT_IMAGE)) go test -tags '$(TAGS) lab install' -count=1 -timeout 120m -v \
		-run '^TestLabTheMembersFormACluster$$' ./internal/machines/

lab-image: installer ## Install the image in the lab from the installer, set it up through its serial console, and check it
	@# A run that failed leaves its machine, to look at; the next starts anew.
	lab/lab.sh image-down
	lab/lab.sh image-up installer
	LANVOY_REPOSITORY=$(abspath bin/repository) LANVOY_PACKAGE=$(abspath $(PACKAGE)) LANVOY_SNAPSHOT=$(SNAPSHOT) \
		go test -tags '$(TAGS) lab' -count=1 -timeout 45m -v -run '^TestLabImage' ./image/
	lab/lab.sh image-down

shell-lint:
	$(TOOLS) shfmt -d lab packaging image repository boot internal/machines/netconf.sh
	docker run --rm --volume "$(CURDIR):/mnt:ro" --workdir /mnt $(SHELLCHECK) \
		lab/lab.sh lab/proxmox.sh lab/proxmox-network.sh lab/ipmi/chassis.sh lab/ipmi/start.sh internal/machines/netconf.sh image/build.sh image/mkosi.postinst.chroot repository/build.sh repository/sign.sh repository/release-key.sh repository/fixes.sh \
		boot/build.sh boot/mkosi.extra/usr/lib/lanvoy-boot/keys boot/mkosi.extra/usr/lib/lanvoy-boot/network boot/mkosi.extra/usr/lib/lanvoy-boot/announce packaging/build.sh packaging/prepare packaging/DEBIAN/preinst packaging/DEBIAN/postinst packaging/DEBIAN/prerm packaging/DEBIAN/postrm

# A signing key for development builds of the repository, made in the tools'
# container.
$(REPOSITORY_GNUPG):
	docker build --quiet --tag $(IMAGE_TOOLS) --file image/Containerfile image
	mkdir -p .dev
	$(call in_tools,mkdir -m 0700 /src/$@ && GNUPGHOME=/src/$@ gpg --batch --passphrase "" --quick-generate-key \
		"Lanvoy repository (development) <development@lanvoy.invalid>" ed25519 sign never,/src/$@)

# The lab's mail server's certificate, self-signed for 127.0.0.1, with a key
# its container reads.
$(MAILPIT_CERT):
	mkdir -p $(@D)
	openssl req -x509 -newkey ec -pkeyopt ec_paramgen_curve:prime256v1 -nodes -days 3650 \
		-subj /CN=127.0.0.1 -addext subjectAltName=IP:127.0.0.1,DNS:localhost \
		-keyout $(@D)/key.pem -out $@ 2>/dev/null
	chmod 0644 $(@D)/key.pem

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
