---
slug: phase0-kaiscore-foundation
kind: intent
status: accepted
---

# Intent: Phase 0 — Standalone `kaiscore` Module, 3-Rule Firewall & Config Foundation

**Author**: @cc4i / Antigravity  
**Date**: 2026-11-30 (Updated 2026-12-01 for v3.0 Centralized Orchestrator)  
**Status**: Accepted  
**Target Milestone**: v0.1-foundation (Milestone 001 / Phase 0)  

---

## 1. Problem Statement

- **Current State**: `kais` is bootstrapped as a clean AI-Native SDLC repository referencing the untouched `derailed/k9s` (`v0.51.0`) baseline in `reference/k9s/` (for read-only keybinding, alias, and UX reference) and the locked v3.0 master design in `docs/references/kais_master_design_plan.md`. No Go module workspace, dependency firewall, pure domain types, or `kais.yaml` configuration loader exists yet.
- **User Pain / Friction**: Without a standalone, dependency-enforced `kaiscore` module, unified `WorkspaceState`/`ViewSpec` domain contracts, and schema-validated configuration layer from day one, subsequent Kubernetes readers, K8s-native performance signal extractors, centralized System-1/System-2 orchestration, and encapsulated `google.golang.org/adk/v2` code risk fragmenting into inconsistent dual paths or coupling directly to TUI libraries, raw `k8s.io/*` API versions, or `k9s`'s rigid `config.yaml` schema (`additionalProperties: false`).
- **Impact & Urgency**: Phase 0 establishes the non-negotiable structural boundaries that keep `kaiscore` under 35 MB, compile-fast (`<2s`), upgrade-resilient across K8s/ADK versions, and cleanly decoupled from the locked Bubble Tea Generative TUI (`cmd/kais-tui`, Path D with `k9s`-compatible keybindings).

---

## 2. Proposed Outcome

- Lock architectural decisions in `docs/adr/001-kaiscore-architecture.md`:
  - Standalone `github.com/cc4i/kais/kaiscore` module and 3-rule `depguard` firewall.
  - **Centralized Middle Layer (`pkg/orchestrator` + single shared `WorkspaceState`)**: 0 ms local fast-path for exact `k9s` shortcuts + non-blocking async System 1 scoring + System 1 decision router (`gemini-decision-1` via Google Decisions API, zero output tokens, calibrated Binary/Choice/Score probabilities; local Ollama or deterministic rules offline) + System 2 deep reasoning (`gemini-4-neon` / `gemini-4-hydrogen` / `claude-opus-5-5`) encapsulated via `google.golang.org/adk/v2` inside `pkg/agent/`.
  - **Typed Generative TUI (`ViewSpec` Catalog) on Bubble Tea (Path D Locked)** with `k9s`-compatible keybindings so natural-language conversation dynamically transforms the terminal viewport (e.g., application performance beyond CPU/Mem) while preserving muscle-memory navigation.
  - **K8s-Native Deep Signals First (`pkg/signals`)**: Zero-setup application performance telemetry (CPU CFS throttling, OOM/exit codes, HPA/PDB headroom, probe/Ingress edge failures, streaming log error & latency extraction) prior to optional Phase 4 MCP connectors.
- Initialize `go.work` and standalone `kaiscore/go.mod` (`module github.com/cc4i/kais/kaiscore`, Go `1.26`).
- Configure `.golangci.yml` (and `kaiscore/.golangci.yml`) enforcing all 3 `depguard` isolation rules plus baseline Go static checks.
- Implement `kaiscore/pkg/engine` pure-domain foundational types (`ResourceRef`, `PolicyMode`, `RedactionMode`, `ModelProfile`, `RoutingTier`, `ViewKind`, `ActionChip`) with zero `k8s.io/*`, zero `adk/*`, and zero TUI imports.
- Implement `kaiscore/pkg/config` loading `KAIS_CONFIG_DIR/kais.yaml` (`apiVersion: kais.io/v1alpha1`) with Draft-07 JSON schema validation (`additionalProperties: false`), System 1 / System 2 profile configuration (`system1Profile`, `system2Profile`, `asyncEnrichment`), `observe` mandatory default policy mode, `--airgapped` endpoint enforcement across all configured profiles, and read-only `~/.config/k9s/` fallback path discovery.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, Platform Engineers, and `kais` contributors building Phase 1–5 engine and Bubble Tea TUI components.
- **Affected Systems / Services**: Local Go workspace (`go.work`, `kaiscore/`), CI/CD verification pipeline (`make verify`, `make eval`, `.github/workflows/artifact-integrity.yml`), and user config directories (`XDG_CONFIG_HOME/kais/`, read-only `~/.config/k9s/`).
- **Third-Party Dependencies**: Go `1.26+`, `gopkg.in/yaml.v3`, Draft-07 JSON Schema validator (pure Go), `golangci-lint v2` (`depguard`).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Default `policy.defaultMode` MUST be `observe` (read-only); `kais.yaml` MUST never require plaintext API keys (env var references such as `apiKeyEnv` only).
  - `--airgapped` / `airgapped: true` MUST reject non-localhost and non-RFC1918/private LLM endpoints across both System 1 and System 2 profiles during config validation.
  - Offline / no-key clusters MUST degrade cleanly to local Ollama or deterministic Tier-0 rule routing without blocking cluster inspection.
  - Zero workstation paths or deprecated LLM model slugs allowed in config defaults, schemas, or tests.
- **Performance**: `cd kaiscore && go test -race ./...` completes in `<2s` with zero network calls; exact `k9s` keystrokes stay `0 ms` locally on Tier 0.
- **Backward Compatibility**: Never modify or write to `~/.config/k9s/config.yaml`; discover `~/.config/k9s/{skins,plugins,aliases,views,jumps}` strictly read-only.
- **Out of Scope**:
  - Kubernetes API clients (`pkg/k8s`), K8s-native signal extractor (`pkg/signals`), 13 analyzers (`pkg/health`), `BlastRadiusGraph` (`pkg/graph`), `SafeProjection` scrubber (`pkg/redact`), centralized `pkg/orchestrator`, and `ADK-Go v2` runtime (`pkg/agent`) belong to **Milestone 002 (Phase 1)**.
  - Bubble Tea Generative TUI (`cmd/kais-tui`) belongs to **Milestone 003 (Phase 2)**.
  - Upstream `derailed/k9s` (`reference/k9s/`) is read-only reference only; Path C `tview` overlay fork is retired in favor of Path D Bubble Tea.
  - Out-of-scope v1 items (`kaisd`, `:dash fleet`, `kais mcp` server, `kais share`, SQLite).

---

## 5. Open Questions & Assumptions

1. **Assumption (Locked)**: Go module path is `github.com/cc4i/kais` (root) and `github.com/cc4i/kais/kaiscore` (`kaiscore/go.mod`), using Go `1.26`.
2. **Assumption (Locked)**: Bubble Tea (Path D) with `k9s`-compatible keybindings and typed `ViewSpec` rendering is the primary v1 TUI; `reference/k9s/` stays untouched and gitignored as read-only reference.
3. **Open Question**: Confirm JSON Schema library preference for `kaiscore/pkg/config`: `github.com/santhosh-tekuri/jsonschema/v6` (zero-CGO, actively maintained, Draft-07/2020-12) or `github.com/xeipuuv/gojsonschema`.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted via `/grill-me` 9/9 + 2026-12-01 Centralized System-1/System-2 & Generative Bubble Tea TUI Alignment
- **Ready for Stage 2 (Design)**: [`docs/specs/2026-11-30-phase0-kaiscore-foundation-design.md`](../specs/2026-11-30-phase0-kaiscore-foundation-design.md)
