.DEFAULT_GOAL := help

NAME            ?= kais
VERSION         ?= v0.2.0-dev
MODULE          ?= github.com/cc4i/kais
CORE_MODULE     ?= $(MODULE)/kaiscore
OUTPUT_BIN      ?= bin/$(NAME)
CLI_BIN         ?= bin/$(NAME)-cli
CLI_MAX_MB      ?= 35
GO_FLAGS        ?=
GO_TAGS         ?= netgo
CGO_ENABLED     ?= 0
GIT_REV         ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo "dev")

.PHONY: default all help init install-hooks verify test lint format build build-cli cover eval check-bands new-intent docs-index audit release release-push release-snapshot release-notes clean

default: help

all: verify

help:
	@echo "kais — AI-Native SDLC & Go Build Commands:"
	@echo "  make help           - Display this command reference"
	@echo "  make init           - Initialize workspace directories and install git hooks"
	@echo "  make install-hooks  - Configure .githooks as git core.hooksPath"
	@echo "  make verify         - Run full local verification loop (docs chain + index + directives + feature map + Go vet/lint/test + anti-shortcuts)"
	@echo "  make test           - Run Go test suite with race detector across kaiscore and root module"
	@echo "  make lint           - Run artifact checks, go vet, and golangci-lint (3-rule depguard firewall)"
	@echo "  make format         - Format all Go source files (gofmt -s -w)"
	@echo "  make build-cli      - Build standalone zero-k9s kais-cli binary from kaiscore/"
	@echo "  make build          - Build full kais binary"
	@echo "  make cover          - Run Go test coverage profile"
	@echo "  make eval           - Run continuous AI regression evals + Tier 3 dataset SHA-256 & grader mutant checks"
	@echo "  make check-bands    - Evaluate Stage 6 operational control bands (.sdlc/bands.yaml)"
	@echo "  make new-intent     - Scaffold a new Stage 1 dated YAML intent artifact (TITLE='...')"
	@echo "  make docs-index     - Regenerate docs/INDEX.md from YAML front matter"
	@echo "  make audit          - Run docs-chain, index, directive, and feature-map governance gates"
	@echo "  make release        - Cut and tag a semantic release locally (VERSION=vX.Y.Z)"
	@echo "  make release-push   - Cut, tag, and push release tag (VERSION=vX.Y.Z)"
	@echo "  make release-snapshot - Build local GoReleaser snapshot (requires goreleaser >= v2.19; skips SBOM if syft absent)"
	@echo "  make release-notes TAG=vX.Y.Z - Dry-run release notes (Gemini if GEMINI_API_KEY is set, else fallback)"
	@echo "  make clean          - Remove build outputs and temporary caches"

init: install-hooks
	@echo "🚀 Initializing kais AI-Native SDLC workspace..."
	@mkdir -p docs/intent docs/specs docs/plans docs/reviews docs/templates docs/references docs/architecture evals scripts .githooks .agents/skills .agents/agents
	@chmod +x .sdlc/scripts/*.sh .sdlc/scripts/*.py scripts/*.sh evals/*.py .githooks/* 2>/dev/null || true
	@echo "✅ Initialization complete. Review AGENTS.md, GEMINI.md, docs/INDEX.md, and docs/plans/00-ROADMAP.md."

install-hooks:
	@bash ./.sdlc/scripts/install-hooks.sh

verify:
	@bash ./.sdlc/scripts/verify.sh

test:
	@echo "🧪 Running Go test suites..."
	@ran=0; \
	if [ -f "kaiscore/go.mod" ]; then \
		(cd kaiscore && go test -race -v ./...); \
		ran=1; \
	fi; \
	if [ -f "go.mod" ]; then \
		go test -race -v ./...; \
		ran=1; \
	fi; \
	if [ "$$ran" -eq 0 ]; then \
		echo "  ℹ️  No Go modules initialized yet (Phase 0 pending)."; \
	else \
		echo "✓ All Go tests green."; \
	fi

lint:
	@bash ./.sdlc/scripts/check-artifacts.sh
	@python3 ./.sdlc/scripts/check_agents_md.py
	@if [ -f "kaiscore/go.mod" ]; then \
		(cd kaiscore && go vet ./...); \
		if command -v golangci-lint >/dev/null 2>&1; then (cd kaiscore && golangci-lint run); fi; \
	fi
	@if [ -f "go.mod" ]; then \
		go vet ./...; \
		if command -v golangci-lint >/dev/null 2>&1; then golangci-lint run; fi; \
	fi
	@echo "✓ Lint checks passed."

format:
	@echo "✨ Formatting Go source files..."
	@for dir in kaiscore cmd internal pkg; do \
		if [ -d "$$dir" ]; then gofmt -s -w "$$dir"; fi; \
	done
	@echo "✓ Formatting complete."

build-cli:
	@if [ ! -f "kaiscore/cmd/kais-cli/main.go" ]; then \
		echo "❌ kaiscore/cmd/kais-cli/main.go not yet implemented (Phase 1)."; \
		exit 1; \
	fi
	@mkdir -p "$(dir $(CLI_BIN))"
	@(cd kaiscore && GOWORK=off CGO_ENABLED=$(CGO_ENABLED) go build $(GO_FLAGS) -trimpath -tags=$(GO_TAGS) -ldflags "-w -s -X main.version=$(VERSION)" -o "../$(CLI_BIN)" ./cmd/kais-cli)
	@bytes=$$(wc -c < "$(CLI_BIN)" | tr -d ' '); \
	mb=$$(( bytes / 1048576 )); \
	max_bytes=$$(( $(CLI_MAX_MB) * 1048576 )); \
	echo "✓ Built $(CLI_BIN) ($${bytes} bytes / ~$${mb} MB; limit $(CLI_MAX_MB) MB)"; \
	if [ "$$bytes" -ge "$$max_bytes" ]; then \
		echo "❌ $(CLI_BIN) exceeds $(CLI_MAX_MB) MB binary budget"; \
		exit 1; \
	fi

build:
	@if [ ! -f "cmd/kais-tui/main.go" ]; then \
		echo "❌ Root TUI shell cmd/kais-tui/main.go not yet implemented."; \
		exit 1; \
	fi
	@mkdir -p "$(dir $(OUTPUT_BIN))"
	@CGO_ENABLED=$(CGO_ENABLED) go build $(GO_FLAGS) -trimpath -tags=$(GO_TAGS) -ldflags "-w -s -X main.version=$(VERSION)" -o "$(OUTPUT_BIN)" ./cmd/kais-tui
	@echo "✓ Built $(OUTPUT_BIN)"

cover:
	@ran=0; \
	if [ -f "kaiscore/go.mod" ]; then \
		(cd kaiscore && GOWORK=off go test -race -coverprofile=../cov.out ./...); \
		go tool cover -func=cov.out; \
		ran=1; \
	fi; \
	if [ -f "go.mod" ]; then \
		go test -race -coverprofile=cov-root.out ./...; \
		go tool cover -func=cov-root.out; \
		ran=1; \
	fi; \
	if [ "$$ran" -eq 0 ]; then \
		echo "  ℹ️  No Go modules initialized yet (Phase 0 pending)."; \
	fi

eval:
	@python3 ./evals/run_evals.py

check-bands:
	@python3 ./.sdlc/scripts/check-control-bands.py

new-intent:
	@if [ -z "$(TITLE)" ]; then \
		echo "Usage: make new-intent TITLE='Feature Name'"; \
		exit 1; \
	fi
	@bash ./.sdlc/scripts/new-intent.sh "$(TITLE)"

docs-index:
	@python3 ./.sdlc/scripts/generate_docs_index.py

audit:
	@bash ./.sdlc/scripts/check-artifacts.sh
	@python3 ./.sdlc/scripts/check_agents_md.py
	@python3 ./.sdlc/scripts/check_feature_map.py

release:
	@if [ -z "$(VERSION)" ]; then \
		echo "Usage: make release VERSION=v0.1.0"; \
		exit 1; \
	fi
	@bash ./scripts/release.sh "$(VERSION)"

release-push:
	@if [ -z "$(VERSION)" ]; then \
		echo "Usage: make release-push VERSION=v0.1.0"; \
		exit 1; \
	fi
	@bash ./scripts/release.sh "$(VERSION)" --push

release-notes:
	@if [ -z "$(TAG)" ]; then \
		echo "Usage: make release-notes TAG=v0.7.0"; \
		exit 1; \
	fi
	@python3 ./scripts/release_notes.py --tag "$(TAG)" --dry-run

release-snapshot:
	@if ! command -v goreleaser >/dev/null 2>&1; then \
		echo "❌ goreleaser not found on PATH. Install GoReleaser >= v2.19 (e.g., brew install goreleaser) and retry."; \
		exit 1; \
	fi
	@if command -v syft >/dev/null 2>&1; then \
		goreleaser release --snapshot --clean; \
	else \
		echo "ℹ️  syft not found on PATH; running GoReleaser snapshot with --skip=sbom (install syft to include SPDX SBOMs)."; \
		goreleaser release --snapshot --clean --skip=sbom; \
	fi

clean:
	@echo "🧹 Cleaning build outputs and caches..."
	@rm -rf bin execs dist cov.out cov-root.out coverage.html .pytest_cache .uv_cache __pycache__ *.pyc
	@find .sdlc scripts evals -type d -name "__pycache__" -exec rm -rf {} + 2>/dev/null || true
