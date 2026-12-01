---
slug: phase0-kaiscore-foundation
kind: plan
status: shipped
shipped: 78657f2
parent: docs/specs/2026-11-30-phase0-kaiscore-foundation-design.md
---

# Plan: Phase 0 — Standalone `kaiscore` Module, 3-Rule Firewall & Config Foundation

**Linked Spec**: [`docs/specs/2026-11-30-phase0-kaiscore-foundation-design.md`](../specs/2026-11-30-phase0-kaiscore-foundation-design.md)  
**Author**: Architect Agent  
**Date**: 2026-11-30 (Updated 2026-12-01 for v3.0 Centralized Orchestrator)  
**Status**: Shipped (`78657f2`)  

---

## 1. Scope & Strategy

- **Objective**: Stand up the standalone Go module `github.com/cc4i/kais/kaiscore` (`go.work`), lock `docs/adr/001-kaiscore-architecture.md` (v3.0 Centralized System-1/System-2 Orchestrator + Typed `ViewSpec` Generative Bubble Tea TUI + K8s-native deep signals), enforce the 3-rule `depguard` firewall (both via `.golangci.yml` and a deterministic Go AST test), and build `kaiscore/pkg/engine` + `kaiscore/pkg/config` (`kais.yaml v1alpha1` Draft-07 schema with System 1 / System 2 profiles + `--airgapped` + read-only `k9s` fallback) using strict behavioral TDD.
- **Strategy**: Vertical-slice behavioral TDD (`.gemini/skills/tdd/SKILL.md`: `Red -> Green -> Refactor -> make verify`) inside `kaiscore/` on branch `feat/001-phase0-kaiscore-foundation`. Zero modifications to `reference/k9s/`.
- **Estimated Execution Groups**: 4 sequential execution groups (each ending with `make verify`).

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `docs/adr/001-kaiscore-architecture.md` | New | Architecture Decision Record locking v3.0 (Centralized S1/S2 Orchestrator, `kaiscore`, encapsulated `adk/v2`, 3-rule firewall, Typed `ViewSpec` on Bubble Tea Path D, K8s-native deep signals) |
| `go.work` | New | Go workspace joining `./kaiscore` (and future `cmd/kais-tui`) |
| `.golangci.yml` | New | Root `golangci-lint v2` configuration enforcing the 3-rule `depguard` firewall and Go quality linters |
| `kaiscore/go.mod` | New | Standalone zero-`k9s`/zero-TUI module `github.com/cc4i/kais/kaiscore` (Go `1.26`) |
| `kaiscore/.golangci.yml` | New | Module-scoped `golangci-lint v2` config mirroring the 3-rule `depguard` firewall for `cd kaiscore && golangci-lint run` |
| `kaiscore/pkg/engine/types.go` | New | Pure-domain types (`PolicyMode`, `RedactionMode`, `RoutingTier`, `ViewKind`, `ActionChip`, `ResourceRef`, `ModelProfile`) with validation helpers |
| `kaiscore/pkg/engine/types_test.go` | New | Behavioral unit tests for enum validation (`PolicyMode`, `RedactionMode`, `RoutingTier`, `ViewKind`) and `ResourceRef` formatting |
| `kaiscore/pkg/engine/firewall_test.go` | New | Deterministic `go/parser` AST test enforcing Rules 1, 2, and 3 across all `kaiscore/**/*.go` files |
| `kaiscore/pkg/config/schema/kais.v1alpha1.json` | New | Embedded Draft-07 JSON Schema for `kais.yaml` (`apiVersion: kais.io/v1alpha1`, `system1Profile`/`system2Profile`/`asyncEnrichment`, `additionalProperties: false`) |
| `kaiscore/pkg/config/config.go` | New | `Config` struct, `LoadOptions`, `FallbackPaths`, structured error types (`ValidationError`, `AirgappedViolationError`) |
| `kaiscore/pkg/config/loader.go` | New | `Load(opts)` with XDG/`KAIS_CONFIG_DIR` resolution, embedded JSON schema validation, S1/S2 profile reference check, `--readonly` override, `--airgapped` host checker, and read-only `k9s` fallback |
| `kaiscore/pkg/config/loader_test.go` | New | Table-driven behavioral TDD unit tests covering all Spec Stories 2 & 3 Gherkin scenarios (including Scenario 3.4 S1/S2 profiles) |
| `docs/FEATURE-MAP.md` | Modify | Update Section 3 (`kaiscore` Engine) with shipped Phase 0 packages and commit stamp |
| `evals/eval-config.json` & `evals/manifest.json` | Modify | Add Phase 0 regression check asserting `docs/adr/001-kaiscore-architecture.md` and `.golangci.yml` firewall rules exist, and refresh SHA-256 lock |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: ADR, Go Workspace & 3-Rule Firewall Configuration
- [x] **Step 1.1**: Write `docs/adr/001-kaiscore-architecture.md` locking v3.0 decisions (Centralized `pkg/orchestrator` + `WorkspaceState`, Tier 0/1/2 cascade with `gemini-decision-1` Decisions API System 1 and encapsulated `ADK-Go v2` System 2 using `gemini-4-neon`/`gemini-4-hydrogen`/`claude-opus-5-5`, typed `ViewSpec` generative Bubble Tea TUI Path D with `k9s` keymap, K8s-native deep signals, and retiring the Path C `tview` fork).
- [x] **Step 1.2**: Initialize `kaiscore/go.mod` (`module github.com/cc4i/kais/kaiscore`, `go 1.26`) and root `go.work` (`use ./kaiscore`).
- [x] **Step 1.3**: Create `.golangci.yml` and `kaiscore/.golangci.yml` configuring `depguard` Rules 1–3 (`kaiscore` isolation, `k8s.io/*` boundary, `google.golang.org/adk/...` & `genai` boundary).
- [x] **Step 1.4**: Run `make verify` to confirm workspace and harness remain green.

### Execution Group 2: Pure-Domain Types & AST Firewall Test (`kaiscore/pkg/engine`) — TDD
- [x] **Step 2.1 (Red)**: Write failing behavioral tests in `kaiscore/pkg/engine/types_test.go` (valid/invalid `PolicyMode`, `RedactionMode`, `RoutingTier`, `ViewKind`, `ResourceRef.FQN()`) and `kaiscore/pkg/engine/firewall_test.go` (AST import check scanning `kaiscore/**/*.go` for Rule 1/2/3 violations, including a negative test case on an in-memory AST fixture). Verify tests fail before implementation.
- [x] **Step 2.2 (Green)**: Implement `kaiscore/pkg/engine/types.go` to make all tests in `pkg/engine` pass.
- [x] **Step 2.3 (Refactor)**: Format with `make format` and run `make verify` (`go test -race ./...` green).

### Execution Group 3: `kais.yaml` Schema, Loader, S1/S2 Profiles, Air-Gapped Gate & `k9s` Fallback (`kaiscore/pkg/config`) — TDD
- [x] **Step 3.1 (Red)**: Write failing table-driven tests in `kaiscore/pkg/config/loader_test.go` covering every Gherkin scenario from Spec Stories 2 & 3:
  - Missing `kais.yaml` returns safe defaults (`kais.io/v1alpha1`, `PolicyObserve`, `RedactionSafeProjection`, `AI.AsyncEnrichment == true`).
  - Unknown field, wrong `apiVersion`, or plaintext `apiKey` returns `ValidationError`.
  - Dangling `ai.system1Profile`, `ai.system2Profile`, or `ai.defaultProfile` reference returns `ValidationError`; valid S1 (`provider: gemini-decision`, `model: gemini-decision-1`) and S2 (`gemini-4-neon` / `gemini-4-hydrogen` / `claude-opus-5-5`) profile references resolve cleanly.
  - `--readonly` forces `PolicyObserve` even when `contextOverrides` sets `propose`.
  - `--airgapped` rejects public endpoints (`api.openai.com`, `provider: gemini` or `provider: gemini-decision` without local/private `baseURL`) across both System 1 and System 2 profiles and permits `127.0.0.1`, `localhost`, `::1`, RFC1918 IPs, and `.local`/`.internal` hosts.
  - Read-only `K9S_CONFIG_DIR` fallback discovers `skins/`, `plugins.yaml`, `aliases.yaml` without altering mtimes.
  - Regex validation rejects invalid `redaction.customPatterns`.
- [x] **Step 3.2 (Green)**: Add `kaiscore/pkg/config/schema/kais.v1alpha1.json` (embedded via `//go:embed`), `kaiscore/pkg/config/config.go`, and `kaiscore/pkg/config/loader.go` using pure-Go YAML + Draft-07 schema validation (`gopkg.in/yaml.v3` + `github.com/santhosh-tekuri/jsonschema/v6`). Run `go mod tidy` inside `kaiscore/`.
- [x] **Step 3.3 (Refactor)**: Verify zero `k8s.io/*`, zero `adk/*`, zero `k9s`, zero `charmbracelet` imports in `kaiscore/go.mod`; run `make format && make verify`.

### Execution Group 4: Surface Map, Evals Integrity, Audit & PR Preparation
- [x] **Step 4.1**: Update `docs/FEATURE-MAP.md` Section 3 with shipped Phase 0 `kaiscore` packages and commit stamp, extend `evals/eval-config.json` to verify `docs/adr/001-kaiscore-architecture.md` + `.golangci.yml` `depguard` rules, and refresh `evals/manifest.json` SHA-256 via `python3 scripts/audit_eval_integrity.py --update-manifest`.
- [x] **Step 4.2**: Run `make verify && make eval && make audit && make check-bands`, invoke the read-only verifier (`.claude/agents/verifier.md` / `.gemini/agents/auditor.md`), and regenerate `docs/INDEX.md` (`make docs-index`).
- [x] **Step 4.3**: Write `docs/reviews/2026-11-30-phase0-kaiscore-foundation-review.md`, stamp `status: shipped` + `shipped: <sha>` once committed, and merge via `gh pr merge --merge`.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Local dev workstation lacks `golangci-lint` binary on `PATH` | Medium | Mirror all 3 `depguard` rules in `kaiscore/pkg/engine/firewall_test.go` using Go stdlib `go/parser` so `go test -race ./...` always enforces the firewall locally, while CI runs `golangci-lint v2` as well. |
| Air-gapped hostname check accidentally allows public DNS names or misses System 1 profile | High | Validate every configured profile in `ai.profiles` using `net/url` + `net/netip`; allow only `localhost`, loopback (`IsLoopback()`), RFC1918/ULA private IPs (`IsPrivate()`), or explicit `.local`/`.internal` suffixes, backed by exhaustive negative tests. |
| Schema validator pulls heavy transitive dependencies into `kaiscore/go.mod` | Medium | Audit `kaiscore/go.mod` after `go mod tidy`; keep Phase 0 external deps limited strictly to `gopkg.in/yaml.v3` and `github.com/santhosh-tekuri/jsonschema/v6`. |
| Accidental mutation of user's real `~/.config/k9s/` during tests | High | Every test isolates paths via `t.TempDir()` and passes explicit `LoadOptions{ConfigDir, K9sConfigDir}`; assert directory mtimes before and after `Load()`. |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `make verify && make eval && make audit && make check-bands` exits code `0`.
- [x] **Unit Tests**: `cd kaiscore && go test -race -v ./...` passes 100% of `pkg/engine` and `pkg/config` tests (including S1/S2 profile validation, negative firewall, and air-gapped tests).
- [x] **Firewall Proof**: `kaiscore/go.mod` contains `0` `derailed/k9s`, `tview`, `tcell`, `charmbracelet`, `k8s.io/*`, or `adk` entries; `firewall_test.go` passes `0` violations.
- [x] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, skipped tests, or placeholder stubs in `kaiscore/`.
