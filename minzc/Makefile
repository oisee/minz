# MinZ Compiler Toolchain Makefile

# Installation directory (can be overridden)
PREFIX ?= /usr/local
BINDIR = $(PREFIX)/bin

# Version info for mzx
MZX_VERSION := 0.1.0
MZX_BUILD_FILE := cmd/mzx/BUILD
MZX_BUILD_NUM = $(shell cat $(MZX_BUILD_FILE) 2>/dev/null || echo 0)
MZX_GIT_COMMIT = $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
MZX_BUILD_DATE = $(shell date -u '+%Y-%m-%d %H:%M:%S UTC')
MZX_LDFLAGS = -X 'main.version=$(MZX_VERSION)' -X 'main.buildNum=$(MZX_BUILD_NUM)' -X 'main.gitCommit=$(MZX_GIT_COMMIT)' -X 'main.buildDate=$(MZX_BUILD_DATE)'

# Commit stamp for the compiler. `go build` embeds one by itself only in the
# main checkout; builds from a git worktree would otherwise report "unknown".
MZ_VERSION_PKG = github.com/minz/minzc/pkg/version
MZ_GIT_COMMIT = $(shell git rev-parse HEAD 2>/dev/null || echo unknown)
MZ_GIT_MODIFIED = $(shell git diff --quiet HEAD -- 2>/dev/null && echo false || echo true)
MZ_COMMIT_DATE = $(shell git show -s --format=%cI HEAD 2>/dev/null || echo unknown)
MZ_LDFLAGS = -X '$(MZ_VERSION_PKG).GitCommit=$(MZ_GIT_COMMIT)' -X '$(MZ_VERSION_PKG).GitModified=$(MZ_GIT_MODIFIED)' -X '$(MZ_VERSION_PKG).CommitDate=$(MZ_COMMIT_DATE)'

# Build all tools
.PHONY: all
all: mz mza mze mzv mzn mzr mzrun mztap mzd mzx mzlsp mzm vir-oracle
all-but: mz mza mze mzn mzr mzrun mztap mzd mzlsp #skip mzv mzx

# Build the main compiler
mz:
	go build -ldflags "$(MZ_LDFLAGS)" -o mz ./cmd/minzc

# The compiler without the ABAP frontend: about half the size, for small hosts.
# Cross-build example: GOOS=linux GOARCH=arm GOARM=6 make mz-small
mz-small:
	CGO_ENABLED=0 go build -tags noabap -ldflags="-s -w $(MZ_LDFLAGS)" -o mz-small ./cmd/minzc

# Build the assembler
mza:
	go build -o mza ./cmd/mza

# Build the emulator
mze:
	go build -o mze ./cmd/mze

# Build the Meduza program runner (ADR 0060)
mzm:
	go build -o mzm ./cmd/mzm

# Build the MZV virtual machine
mzv:
	go build -o mzv ./cmd/mzv

# Build the REPL
mzr:
	go build -o mzr ./cmd/mzr

# Build the DZRP remote runner
mzrun:
	go build -o mzrun ./cmd/mzrun

# Build the TAP loader
mztap:
	go build -o mztap ./cmd/mztap

# Build the disassembler
mzd:
	go build -o mzd ./cmd/mzd

# Build the native compiler (Nanz → C99/QBE → AMD64)
mzn:
	go build -o mzn ./cmd/mzn

# Build the LSP server
mzlsp:
	go build -o mzlsp ./cmd/mzlsp

# Build the offline SMT allocator oracle (research tool, needs z3 on PATH).
# Not part of the compiler — see docs/adr/0043-vir-demoted-to-offline-oracle.md
vir-oracle:
	go build -o vir-oracle ./cmd/vir-oracle

# Build the ZX Spectrum emulator (auto-increments build number)
mzx:
	@echo $$(($(MZX_BUILD_NUM) + 1)) > $(MZX_BUILD_FILE)
	go build -ldflags "$(MZX_LDFLAGS)" -o mzx ./cmd/mzx
	go build -tags mzx_headless -ldflags "$(MZX_LDFLAGS)" -o mzx-headless ./cmd/mzx

# Install to system (may require sudo)
.PHONY: install
install: all
	@echo "Installing MinZ tools to $(BINDIR)..."
	@mkdir -p $(BINDIR)
	@if [ -w $(BINDIR) ]; then \
		cp mz mza mze mzv mzn mzr mzrun mztap mzd mzx mzlsp $(BINDIR)/ && \
		echo "MinZ tools installed to $(BINDIR)"; \
	else \
		echo "⚠️  $(BINDIR) is not writable. Try: sudo make install"; \
		exit 1; \
	fi

# Install to user's local directory (~/.local/bin)
.PHONY: install-user
install-user: all
	@mkdir -p ~/.local/bin
	@for f in mz mza mze mzv mzn mzr mzrun mztap mzd mzx mzx-headless mzlsp; do [ -f $$f ] && cp -f $$f ~/.local/bin/ && (codesign -s - ~/.local/bin/$$f 2>/dev/null || true); done
	@echo "MinZ tools installed to ~/.local/bin/"

install-user-but: all-but
	@mkdir -p ~/.local/bin
	@for f in mz mza mze mzn mzr mzrun mztap mzd mzlsp; do [ -f $$f ] && cp -f $$f ~/.local/bin/ && (codesign -s - ~/.local/bin/$$f 2>/dev/null || true); done
	@echo "MinZ tools installed to ~/.local/bin/"


# Clean build artifacts
.PHONY: clean
clean:
	rm -f mz mza mze mzv mzn mzr mzrun mztap mzd mzx mzlsp mzx-headless

# Run basic smoke test
.PHONY: test
test: mz mza mze
	@echo "Running basic tests..."
	./mz ../examples/fibonacci.minz -o smoke_test.a80
	./mza -o smoke_test.bin smoke_test.a80
	test -s smoke_test.bin
	@echo "Basic compilation test passed"
	@rm -f smoke_test.a80 smoke_test.bin

# Run MIR backend tests (MIR→Z80→emulate pipeline)
.PHONY: test-mir
test-mir:
	@echo "=== MIR Backend Tests ==="
	go test ./pkg/codegen/ -run "^TestMIRBackend$$" -v -timeout 120s -count=1 -vet=off
	@echo ""
	@echo "=== MIR Backend Tests Complete ==="

# Run MIR backend benchmarks
.PHONY: bench-mir
bench-mir:
	@echo "=== MIR Backend Benchmarks ==="
	go test ./pkg/codegen/ -run "^$$" -bench "^BenchmarkMIRBackend$$" -timeout 120s -count=1 -vet=off -benchmem
	@echo ""
	@echo "=== MIR Backend Benchmarks Complete ==="

# Run ALL Go unit tests across the entire toolchain
.PHONY: test-all
test-all:
	go test ./... -count=1 -timeout 45m

# Run the fast tests only — skips the corpus and solver suites via -short.
# Use this in the edit-test loop; use test-all before pushing.
.PHONY: test-quick
test-quick:
	go test ./pkg/... -count=1 -short -timeout 10m

# Show help
.PHONY: help
help:
	@echo "MinZ Compiler Toolchain"
	@echo ""
	@echo "Tools:"
	@echo "  mz    - MinZ compiler (generates Z80 assembly)"
	@echo "  mza   - Z80 assembler (generates binary)"
	@echo "  mze   - Z80 emulator (run/debug binaries)"
	@echo "  mzv   - MZV virtual machine (platform abstraction)"
	@echo "  mzn   - Native compiler (Nanz -> C99/QBE -> AMD64)"
	@echo "  mzlsp - Language Server Protocol"
	@echo "  mzr   - MinZ REPL (interactive mode)"
	@echo "  mzrun - DZRP remote runner (run on emulators)"
	@echo "  mztap - TAP file loader (load .tap via DZRP)"
	@echo "  mzd   - Z80 disassembler"
	@echo "  mzx   - ZX Spectrum emulator (T-state accurate)"
	@echo "          (also builds mzx-headless: no window library; use it in scripts and CI)"
	@echo ""
	@echo "Targets:"
	@echo "  all           - Build all tools"
	@echo "  install       - Install to $(BINDIR) (may need sudo)"
	@echo "  install-user  - Install to ~/.local/bin"
	@echo "  clean         - Remove built executables"
	@echo "  test          - Run basic compilation test"
	@echo "  test-mir      - Run MIR backend tests (MIR->Z80->emulate pipeline)"
	@echo "  bench-mir     - Run MIR backend benchmarks"
	@echo "  test-all      - Run ALL Go unit tests (emulator, assembler, spectrum, MIR, etc.)"
	@echo "  help          - Show this help"
	@echo ""
	@echo "Examples:"
	@echo "  make              # Build all tools"
	@echo "  make install      # Install to /usr/local/bin"
	@echo "  make install-user # Install to ~/.local/bin"
	@echo "  sudo make install # Install with sudo if needed"
