DEPS := $(CURDIR)/.deps
export GOMODCACHE := $(DEPS)/mod
export GOCACHE := $(DEPS)/build
export PKG_CONFIG_PATH := $(DEPS)
DAVE := https://github.com/discord/libdave/releases/download/v1.3.0/cpp/libdave-Linux-X64-boringssl.zip
SHA := 096e2b4cb64f4c9a5551b954ff717a89db7c5fe94e901860c339dd98d6f2c15d

.PHONY: build test race vet check deps verify-assets verify-native
build: deps
	go build -trimpath -ldflags '-r $$ORIGIN/../.deps/lib' -o bin/ahonbotto ./cmd/ahonbotto

# Check parents first, including on cache hits. The order-only prerequisite
# keeps validation from forcing a new download on every invocation.
.PHONY: prepare-build-dirs
prepare-build-dirs:
	@set -eu; umask 077; \
	for dir in .deps .deps/lib .deps/include .deps/include/dave .deps/build .deps/mod bin; do \
		test ! -L "$$dir" || { echo "Unsafe directory: $$dir" >&2; exit 1; }; \
		mkdir -p "$$dir"; chmod 700 "$$dir"; \
	done; \
	for file in .deps/dave.zip .deps/dave.pc bin/ahonbotto; do \
		if test -L "$$file" || { test -e "$$file" && ! test -f "$$file"; }; then \
			echo "Unsafe file: $$file" >&2; exit 1; \
		fi; \
	done

.deps/dave.zip: | prepare-build-dirs
	@set -eu; tmp=$$(mktemp "$@.XXXXXX"); \
	trap 'rm -f -- "$$tmp"' EXIT; \
	curl --fail --location --retry 3 -o "$$tmp" "$(DAVE)"; \
	printf '%s  %s\n' '$(SHA)' "$$tmp" | sha256sum -c -; \
	mv -T "$$tmp" "$@"

verify-assets:
	sha256sum --strict -c resources/SHA256SUMS

# Recheck both the archive and the actual inputs used by CGO on every build.
verify-native: .deps/dave.zip
	echo '$(SHA)  $<' | sha256sum -c -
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
