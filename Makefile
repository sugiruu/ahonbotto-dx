DEPS := $(CURDIR)/.deps
export GOMODCACHE := $(DEPS)/mod
export GOCACHE := $(DEPS)/build
export PKG_CONFIG_PATH := $(DEPS)
# Both ZIPs contain identical headers. Only replace a cached ZIP or library
# when it matches the verified v1.3.0 artifact for the other architecture.
MACHINE := $(shell /usr/bin/uname -m)
ARM64_SHA := 024bb556da335c884471256bcb30e4871e19b0a63aaaf9eec9898f83d8e5f81c
X64_SHA := 096e2b4cb64f4c9a5551b954ff717a89db7c5fe94e901860c339dd98d6f2c15d
ifeq ($(MACHINE),aarch64)
DAVE_ARCH := ARM64
SHA := $(ARM64_SHA)
OTHER_SHA := $(X64_SHA)
OTHER_LIB_SHA := 3e44c3e5126a667b3c16cd4ca382054ea277b30eff9e54cf1158dca9b7fc10e2
else ifeq ($(MACHINE),x86_64)
DAVE_ARCH := X64
SHA := $(X64_SHA)
OTHER_SHA := $(ARM64_SHA)
OTHER_LIB_SHA := 9051370e90c0f6ba9cbdb4d55c43ff2a37fe7138e552043bebde0238490e48bc
else
$(error Unsupported native architecture $(MACHINE))
endif
DAVE := https://github.com/discord/libdave/releases/download/v1.3.0/cpp/libdave-Linux-$(DAVE_ARCH)-boringssl.zip

LEGACY ?= ../ahonbotto
REPO ?=
SCOPE ?= global
# Preserve literal dollars in caller-supplied paths and arguments.
override LEGACY := $(value LEGACY)
override REPO := $(value REPO)
override SCOPE := $(value SCOPE)
export LEGACY REPO SCOPE

.PHONY: migrate install build test race vet check deps verify-assets verify-native
build: deps
	go build -trimpath -ldflags '-r $$ORIGIN/../.deps/lib -X ahonbotto-dx/internal/text.version='"$${VERSION:-dev}" -o bin/ahonbotto ./cmd/ahonbotto
	go build -trimpath -ldflags '-r $$ORIGIN/../.deps/lib' -o bin/ahonctl ./cmd/ahonctl

migrate: prepare-build-dirs
	go build -trimpath -o bin/ahonctl ./cmd/ahonctl
	./bin/ahonctl migrate --legacy "$$LEGACY"

install: build
	./bin/ahonctl install --repo "$$REPO" --scope "$$SCOPE"

# Check parents first, including on cache hits.
.PHONY: prepare-build-dirs
prepare-build-dirs:
	@set -eu; umask 077; \
	for dir in .deps .deps/lib .deps/include .deps/include/dave .deps/build .deps/mod bin; do \
		test ! -L "$$dir" || { echo "Unsafe directory: $$dir" >&2; exit 1; }; \
		mkdir -p "$$dir"; chmod 700 "$$dir"; \
	done; \
	for file in .deps/dave.zip .deps/dave.pc .deps/lib/libdave.so bin/ahonbotto bin/ahonctl; do \
		if test -L "$$file" || { test -e "$$file" && ! test -f "$$file"; }; then \
			echo "Unsafe file: $$file" >&2; exit 1; \
		fi; \
	done

.PHONY: .deps/dave.zip
.deps/dave.zip: prepare-build-dirs
	@set -eu; \
	if test -f "$@"; then \
		if echo '$(SHA)  $@' | sha256sum --status -c -; then exit 0; fi; \
		echo '$(OTHER_SHA)  $@' | sha256sum -c -; \
	fi; \
	tmp=$$(mktemp "$@.XXXXXX"); \
	trap 'rm -f -- "$$tmp"' EXIT; \
	curl --fail --location --retry 3 -o "$$tmp" "$(DAVE)"; \
	printf '%s  %s\n' '$(SHA)' "$$tmp" | sha256sum -c -; \
	mv -T "$$tmp" "$@"

verify-assets:
	sha256sum --strict -c resources/SHA256SUMS

# Recheck both the archive and the actual inputs used by CGO on every build.
verify-native: .deps/dave.zip
	echo '$(SHA)  $<' | sha256sum -c -
	@set -eu; lib=.deps/lib/libdave.so; \
	if test -f "$$lib" && echo "$(OTHER_LIB_SHA)  $$lib" | sha256sum --status -c -; then \
		tmp=$$(mktemp "$$lib.XXXXXX"); trap 'rm -f -- "$$tmp"' EXIT; \
		unzip -p $< lib/libdave.so > "$$tmp"; mv -T "$$tmp" "$$lib"; \
	fi
	@set -eu; files=$$(unzip -Z1 $< 'include/dave/*' 'lib/libdave.so'); for file in $$files; do \
		dest=".deps/$$file"; test ! -L "$$dest"; \
		if ! test -e "$$dest"; then unzip -qn $< "$$file" -d .deps; fi; \
		test -f "$$dest"; unzip -p $< "$$file" | cmp - "$$dest"; \
	done
	@set -eu; pc=$$(mktemp .deps/dave.pc.XXXXXX); \
	trap 'rm -f -- "$$pc"' EXIT; \
	printf '%s\n' 'Name: dave' 'Description: Discord DAVE' 'Version: 1.3.0' 'Libs: -L$(DEPS)/lib -ldave' 'Cflags: -I$(DEPS)/include/dave' > "$$pc"; \
	mv -T "$$pc" .deps/dave.pc

deps: verify-assets verify-native
	go mod download
	go mod verify

test: deps
	LD_LIBRARY_PATH=$(DEPS)/lib go test ./...

race: deps
	LD_LIBRARY_PATH=$(DEPS)/lib go test -race ./...

vet: deps
	go vet ./...

check: build
	./bin/ahonbotto check

.PHONY: fmt fmt-check
fmt:
	gofmt -w cmd internal resources

fmt-check:
	@files="$$(gofmt -l cmd internal resources)" && { test -z "$$files" || { echo "$$files"; exit 1; }; }

.PHONY: verify
verify: fmt-check test race vet check
