SHELL := /bin/sh
.DEFAULT_GOAL := check

GO ?= go
PYTHON ?= python3
BUILD_DIR ?= bin
# Use the portable x86-64 baseline even when the local Go toolchain defaults
# to newer CPU instructions. An explicit GOAMD64 environment/make value wins.
GOAMD64 ?= v1
export GOAMD64
PREFIX ?= /usr
DESTDIR ?=
BINDIR ?= $(PREFIX)/bin
SBINDIR ?= $(PREFIX)/sbin
MANDIR ?= $(PREFIX)/share/man
MCPDIR ?= $(PREFIX)/share/mcp-programs
COMPLETIONDIR ?= $(PREFIX)/share/bash-completion/completions
SYSCONFDIR ?= /etc
INITDIR ?= $(SYSCONFDIR)/init.d
CONFDIR ?= $(SYSCONFDIR)/conf.d
SYSTEMDUNITDIR ?= /etc/systemd/system
INSTALL ?= install
# Embedded release identifier; override with make build VERSION=v1.2.3. Without
# Git it stays empty and the binaries fall back to Go module/VCS build metadata.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null)
LDFLAGS = -X github.com/inode64/fsledger/internal/buildinfo.version=$(VERSION)
TOOLS_VENV := $(CURDIR)/bin/tools-venv
export PATH := $(CURDIR)/bin:$(TOOLS_VENV)/bin:$(CURDIR)/bin/node/node_modules/.bin:$(shell $(GO) env GOPATH)/bin:$(PATH)

include tools/versions.mk

# The name of the stamp holds the pins and the Go that built the tools, so check installs them again after a change of
# either instead of checking with old ones.
TOOLS_STAMP := bin/.tools-pnpm-$(shell { cat tools/versions.mk; $(GO) env GOVERSION; } | sha256sum | cut -c1-16)

# The gate runs this many steps at once, and one by one with GATE_JOBS=1. The output of a step comes whole.
GATE_JOBS ?= 4
run_steps = @$(MAKE) --no-print-directory --jobs=$(GATE_JOBS) --output-sync=target

# Propagate package-loading failures; only a genuinely empty module is skipped.
define with_packages
	@set -eu; packages=$$($(GO) list ./...); \
	if [ -z "$$packages" ]; then \
		printf '%s\n' 'SKIP $@: There are no packages in Go yet.'; \
	else \
		$(1); \
	fi
endef

.PHONY: install install-bin install-man install-completion install-mcp install-config install-openrc install-systemd
.PHONY: check tools lint-config lint nilaway vuln retracted modules build test test-stress fmt yaml markdown fuzz
.PHONY: check-static check-security tools-go tools-python tools-node
.PHONY: fmt-check deadcode lint-shell lint-workflows secrets secrets-staged secrets-history vuln-binaries publication-check
.PHONY: privacy-check
.PHONY: release

# The tests go first because they take the longest.
check: $(TOOLS_STAMP)
	$(run_steps) test check-static check-security build

check-static: lint-config modules fmt-check lint nilaway deadcode lint-production lint-shell lint-workflows yaml markdown

check-security: publication-check privacy-check vuln retracted vuln-binaries secrets secrets-staged secrets-history

tools: tools-go tools-python tools-node
	@rm -f bin/.tools-*
	@touch $(TOOLS_STAMP)

$(TOOLS_STAMP):
	@$(MAKE) --no-print-directory tools

tools-go:
	GOBIN=$(CURDIR)/bin $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install go.uber.org/nilaway/cmd/nilaway@$(NILAWAY_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install golang.org/x/tools/cmd/deadcode@$(GOTOOLS_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install github.com/zricethezav/gitleaks/v8@$(GITLEAKS_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install github.com/rhysd/actionlint/cmd/actionlint@$(ACTIONLINT_VERSION)
	GOBIN=$(CURDIR)/bin $(GO) install github.com/google/yamlfmt/cmd/yamlfmt@$(YAMLFMT_VERSION)

tools-python:
	$(PYTHON) -m venv "$(TOOLS_VENV)"
	"$(TOOLS_VENV)/bin/python" -m pip install --disable-pip-version-check \
		yamllint==$(YAMLLINT_VERSION) shellcheck-py==$(SHELLCHECK_PY_VERSION)

tools-node:
	mkdir -p "$(CURDIR)/bin/node"
	pnpm --dir "$(CURDIR)/bin/node" add --ignore-scripts --save-exact markdownlint-cli@$(MARKDOWNLINT_VERSION)

lint-config:
	golangci-lint config verify

modules:
	$(GO) mod tidy -diff
	$(GO) mod verify

lint:
	$(call with_packages,golangci-lint run ./...)

# Test calls can hide unused declarations and constant arguments.
.PHONY: lint-production
lint-production:
	golangci-lint run --tests=false --enable-only=unused,unparam ./...

nilaway:
	$(call with_packages,nilaway -include-pkgs=github.com/inode64/fsledger -exclude-test-files=false ./...)

vuln:
	$(call with_packages,govulncheck -test ./...)

vuln-binaries: build
	govulncheck -mode=binary "$(BUILD_DIR)/fsledger"
	govulncheck -mode=binary "$(BUILD_DIR)/fsledgerd"

# Fail on any required module version its authors retracted. Retraction data comes from each module's
# latest go.mod, so the lookup runs against a scratch copy and never rewrites go.mod or go.sum.
retracted:
	@set -eu; scratch=$$(mktemp -d); trap 'rm -rf "$$scratch"' 0; \
		cp go.mod go.sum "$$scratch"/; \
		$(GO) list -modfile="$$scratch/go.mod" -mod=mod -m -retracted \
			-f '{{if .Retracted}}{{.Path}} {{.Version}} is retracted: {{join .Retracted "; "}}{{end}}' all \
			> "$$scratch/retracted"; \
		output=$$(sed '/^$$/d' "$$scratch/retracted"); \
		if [ -n "$$output" ]; then printf '%s\n' "$$output" >&2; exit 1; fi

deadcode:
	@sh tools/check-deadcode.sh

lint-shell:
	shellcheck --shell=sh tools/check-deadcode.sh packaging/openrc/fsledger.initd packaging/openrc/fsledger.confd packaging/release.sh \
		packaging/debian/preinst packaging/debian/postinst packaging/debian/prerm packaging/debian/postrm
	shellcheck --shell=bash internal/cli/fsledger.bash

lint-workflows:
	actionlint

secrets:
	gitleaks dir --redact --no-banner --config .gitleaks.toml .

secrets-staged:
	gitleaks git --pre-commit --staged --redact --no-banner --config .gitleaks.toml .

secrets-history:
	gitleaks git --redact --no-banner --config .gitleaks.toml --log-opts=--all .

# Ignoring a path does not remove an already staged file from a future commit.
publication-check:
	@set -eu; paths=$$(git ls-files -- \
		':(top)AGENTS.md' ':(top)CLAUDE.md' ':(top)hosts' ':(top)docs' ':(top)scripts' \
		':(top)reports' ':(top)bin' \
		':(top).idea' ':(top).vscode' ':(top).history' ':(top).codex' ':(top).claude' \
		':(top).env' ':(top).env.*' ':(top,exclude).env.example'); \
		if [ -n "$$paths" ]; then \
			printf '%s\n' 'Private files or generated artifacts are staged or tracked:' "$$paths" >&2; \
			exit 1; \
		fi

# The repository is public: no file may name a host, client or address of the operator's fleet. The scan has to
# know the fleet, so it lives in the operator's private repository next to this checkout, which also installs it as a
# pre-push hook; without it, as in CI, the scan is skipped.
PRIVACY_CHECK ?= ../herramientas-proyectos/comprobar-privacidad.py
privacy-check:
	@if [ -f "$(PRIVACY_CHECK)" ]; then $(PYTHON) "$(PRIVACY_CHECK)" .; \
		else echo "privacy-check: no $(PRIVACY_CHECK); fleet-name scan skipped"; fi

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o "$(BUILD_DIR)/fsledger" ./cmd/fsledger
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags '$(LDFLAGS)' -o "$(BUILD_DIR)/fsledgerd" ./cmd/fsledgerd

# Release assets target the portable baseline of each architecture, GOAMD64=v1 and ARMv8.0, under the names
# earlier releases used. Each also gets one build per newer microarchitecture level, named after it, for CPUs
# that support it. Go uses nothing of ARM levels beyond v8.1, the LSE atomics, so later ones would repeat its
# code. The packages of each build are assembled from a tree staged by the install targets, with the systemd
# unit in the vendor directory; building the .deb needs dpkg-deb.
RELEASE_ARCHES ?= amd64 arm64
RELEASE_AMD64_LEVELS ?= v1 v2 v3 v4
RELEASE_ARM64_LEVELS ?= v8.0 v8.1
release:
	@case "$(VERSION)" in \
		''|[!a-zA-Z0-9]*|*[!a-zA-Z0-9._+-]*) \
			echo 'VERSION must start with a letter or digit and contain only letters, digits, dots, underscores, + or -.' >&2; \
			exit 2 ;; \
		esac
	rm -rf bin/release
	@set -eu; for arch in $(RELEASE_ARCHES); do \
		case $$arch in \
		amd64) levels="$(RELEASE_AMD64_LEVELS)" ;; \
		arm64) levels="$(RELEASE_ARM64_LEVELS)" ;; \
		*) echo "unsupported architecture: $$arch" >&2; exit 2 ;; \
		esac; \
		for level in $$levels; do \
			goamd64=v1; goarm64=v8.0; \
			case $$arch in amd64) goamd64=$$level ;; arm64) goarm64=$$level ;; esac; \
			$(MAKE) install install-systemd install-openrc DESTDIR="$(CURDIR)/bin/release/root-$$arch-$$level" \
				BUILD_DIR="bin/release/build-$$arch-$$level" PREFIX=/usr SYSCONFDIR=/etc \
				SYSTEMDUNITDIR=/usr/lib/systemd/system GOOS=linux GOARCH="$$arch" GOAMD64="$$goamd64" \
				GOARM64="$$goarm64" VERSION="$(VERSION)"; \
			packaging/release.sh "$(VERSION)" bin/release "$$arch" "$$level"; \
			rm -rf "bin/release/build-$$arch-$$level" "bin/release/root-$$arch-$$level"; \
		done; \
	done
	$(INSTALL) -m 0644 LICENSE bin/release/LICENSE
	cd bin/release && sha256sum fsledger-linux-* fsledgerd-linux-* LICENSE fsledger-*.tar.gz fsledger_*.deb \
		> SHA256SUMS

test:
	$(call with_packages,mkdir -p bin && $(GO) test -race -shuffle=on -count=1 -timeout=5m -covermode=atomic -coverpkg=./... -coverprofile=bin/coverage.out ./... && $(GO) tool cover -func=bin/coverage.out)

test-stress:
	$(call with_packages,$(GO) test -race -shuffle=on -count=20 -timeout=15m ./...)

fmt:
	$(call with_packages,golangci-lint fmt ./...)

fmt-check:
	golangci-lint fmt --diff ./...

yaml:
	yamlfmt -lint
	yamllint --strict . .yamlfmt

markdown:
	markdownlint --config .markdownlint.yml '**/*.md' --ignore bin --ignore vendor

# Example: make fuzz FUZZ_PACKAGE=./internal/parser FUZZ_TARGET=FuzzParse
FUZZ_TIME ?= 30s
fuzz:
	@test -n "$(FUZZ_PACKAGE)" -a -n "$(FUZZ_TARGET)" || { echo 'Set FUZZ_PACKAGE and FUZZ_TARGET.'; exit 2; }
	$(GO) test -race -run='^$$' -fuzz='^$(FUZZ_TARGET)$$' -fuzztime=$(FUZZ_TIME) $(FUZZ_PACKAGE)

# DESTDIR stages packaging without embedding the staging directory in service paths.
install: install-bin install-man install-completion install-mcp install-config

install-bin: build
	$(INSTALL) -d "$(DESTDIR)$(BINDIR)" "$(DESTDIR)$(SBINDIR)"
	$(INSTALL) -m 0755 "$(BUILD_DIR)/fsledger" "$(DESTDIR)$(BINDIR)/fsledger"
	$(INSTALL) -m 0755 "$(BUILD_DIR)/fsledgerd" "$(DESTDIR)$(SBINDIR)/fsledgerd"

install-man:
	$(INSTALL) -d "$(DESTDIR)$(MANDIR)/man1" "$(DESTDIR)$(MANDIR)/man5" "$(DESTDIR)$(MANDIR)/man8"
	$(INSTALL) -m 0644 packaging/man/fsledger.1 "$(DESTDIR)$(MANDIR)/man1/fsledger.1"
	$(INSTALL) -m 0644 packaging/man/fsledger.yaml.5 "$(DESTDIR)$(MANDIR)/man5/fsledger.yaml.5"
	$(INSTALL) -m 0644 packaging/man/fsledgerd.8 "$(DESTDIR)$(MANDIR)/man8/fsledgerd.8"

# bash-completion loads the file that has the name of the command.
install-completion:
	$(INSTALL) -d "$(DESTDIR)$(COMPLETIONDIR)"
	$(INSTALL) -m 0644 internal/cli/fsledger.bash "$(DESTDIR)$(COMPLETIONDIR)/fsledger"

# Tells other programs how to start the MCP server and read the metrics.
install-mcp:
	$(INSTALL) -d "$(DESTDIR)$(MCPDIR)"
	sed 's|/usr/bin/|$(BINDIR)/|' packaging/mcp-programs/fsledger.yml > "$(DESTDIR)$(MCPDIR)/fsledger.yml"
	chmod 0644 "$(DESTDIR)$(MCPDIR)/fsledger.yml"

# Existing configuration, including symlinks, is never overwritten.
install-config:
	$(INSTALL) -d -m 0700 "$(DESTDIR)$(SYSCONFDIR)/fsledger"
	@for main in fsledger.yaml dedupe.yaml mcp.yaml; do \
		target="$(DESTDIR)$(SYSCONFDIR)/fsledger/$$main"; \
		if [ ! -e "$$target" ] && [ ! -L "$$target" ]; then $(INSTALL) -m 0600 "examples/$$main" "$$target"; fi; \
	done

	@for category in services dedupe notifiers templates excludes; do \
		$(INSTALL) -d -m 0700 "$(DESTDIR)$(SYSCONFDIR)/fsledger/$$category"; \
		for source in examples/$$category/*; do \
			target="$(DESTDIR)$(SYSCONFDIR)/fsledger/$$category/$${source##*/}"; \
			if [ ! -e "$$target" ] && [ ! -L "$$target" ]; then $(INSTALL) -m 0600 "$$source" "$$target"; fi; \
		done; \
	done

# These install only the service files, so that updating them does not put back the example profiles that the
# administrator deleted. They do not enable or start a service.
install-openrc:
	$(INSTALL) -d "$(DESTDIR)$(INITDIR)" "$(DESTDIR)$(CONFDIR)"
	sed -e 's|@SBINDIR@|$(SBINDIR)|g' -e 's|@BINDIR@|$(BINDIR)|g' -e 's|@SYSCONFDIR@|$(SYSCONFDIR)|g' packaging/openrc/fsledger.initd > "$(DESTDIR)$(INITDIR)/fsledger"
	chmod 0755 "$(DESTDIR)$(INITDIR)/fsledger"
	@if [ ! -e "$(DESTDIR)$(CONFDIR)/fsledger" ] && [ ! -L "$(DESTDIR)$(CONFDIR)/fsledger" ]; then \
		sed 's|@SYSCONFDIR@|$(SYSCONFDIR)|g' packaging/openrc/fsledger.confd > "$(DESTDIR)$(CONFDIR)/fsledger"; \
		chmod 0644 "$(DESTDIR)$(CONFDIR)/fsledger"; \
	fi

install-systemd:
	$(INSTALL) -d "$(DESTDIR)$(SYSTEMDUNITDIR)"
	@for unit in fsledger.service fsledger-dedupe.service; do \
		sed -e 's|/usr/sbin|$(SBINDIR)|g' -e 's|/etc/fsledger|$(SYSCONFDIR)/fsledger|g' "packaging/$$unit" \
			> "$(DESTDIR)$(SYSTEMDUNITDIR)/$$unit"; \
		chmod 0644 "$(DESTDIR)$(SYSTEMDUNITDIR)/$$unit"; \
	done

.PHONY: generate-catalog
generate-catalog:
	GOBIN=$(CURDIR)/bin $(GO) install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
	protoc --go_out=. --go_opt=paths=source_relative internal/catalog/recordpb/record.proto
