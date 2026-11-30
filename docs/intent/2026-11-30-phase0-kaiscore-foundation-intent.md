---
slug: phase0-kaiscore-foundation
kind: intent
status: accepted
---

# Intent: Phase 0 — Standalone `kaiscore` Module, 3-Rule Firewall & Config Foundation

**Author**: @cc4i / Antigravity  
**Date**: 2026-11-30  
**Status**: Accepted  
**Target Milestone**: v0.1-foundation (Milestone 001 / Phase 0)  

---

## 1. Problem Statement

- **Current State**: `kais` is bootstrapped as a clean AI-Native SDLC repository referencing the untouched `derailed/k9s` (`v0.51.0`) baseline in `reference/k9s/` and the locked v2.1 master design in `docs/references/kais_master_design_plan.md`. No Go module workspace, dependency firewall, pure domain types, or `kais.yaml` configuration loader exists yet.
- **User Pain / Friction**: Without a standalone, dependency-enforced `kaiscore` module and schema-validated configuration layer from day one, subsequent Kubernetes readers, analyzers, and encapsulated `google.golang.org/adk/v2` agent code risk coupling directly to TUI libraries, upstream `k9s` globals, raw `k8s.io/*` API versions, or `k9s`'s rigid `config.yaml` schema (`additionalProperties: false`).
- **Impact & Urgency**: Phase 0 establishes the non-negotiable structural boundaries that keep `kaiscore` under 35 MB, compile-fast (`<2s`), upgrade-resilient across K8s/ADK versions, and pluggable across Path C (thin `k9s` overlay) or Path D (Bubble Tea TUI).

---

## 2. Proposed Outcome

- Lock architectural decisions in `docs/adr/001-kaiscore-architecture.md` (standalone `github.com/cc4i/kais/kaiscore`, encapsulated `google.golang.org/adk/v2` inside `pkg/agent/`, 3-rule `depguard` firewall, and deferred Path C vs Path D TUI spike).
- Initialize `go.work` and standalone `kaiscore/go.mod` (`module github.com/cc4i/kais/kaiscore`, Go `1.26`).
- Configure `.golangci.yml` (and `kaiscore/.golangci.yml`) enforcing all 3 `depguard` isolation rules plus baseline Go static checks.
- Implement `kaiscore/pkg/engine` pure-domain foundational types (`ResourceRef`, `PolicyMode`, `RedactionMode`, `ModelProfile`) with zero `k8s.io/*`, zero `adk/*`, and zero TUI imports.
- Implement `kaiscore/pkg/config` loading `KAIS_CONFIG_DIR/kais.yaml` (`apiVersion: kais.io/v1alpha1`) with Draft-07 JSON schema validation (`additionalProperties: false`), `observe` mandatory default policy mode, `--airgapped` endpoint enforcement, and read-only `~/.config/k9s/` fallback path discovery.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, Platform Engineers, and `kais` contributors building Phase 1–5 engine and TUI components.
- **Affected Systems / Services**: Local Go workspace (`go.work`, `kaiscore/`), CI/CD verification pipeline (`make verify`, `make eval`, `.github/workflows/artifact-integrity.yml`), and user config directories (`XDG_CONFIG_HOME/kais/`, read-only `~/.config/k9s/`).
- **Third-Party Dependencies**: Go `1.26+`, `gopkg.in/yaml.v3`, Draft-07 JSON Schema validator (pure Go), `golangci-lint v2` (`depguard`).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Default `policy.defaultMode` MUST be `observe` (read-only); `kais.yaml` MUST never require plaintext API keys (env var references such as `apiKeyEnv` only).
  - `--airgapped` / `airgapped: true` MUST reject non-localhost and non-RFC1918/private LLM endpoints during config validation.
  - Zero workstation paths or deprecated LLM model slugs allowed in config defaults, schemas, or tests.
- **Performance**: `cd kaiscore && go test -race ./...` completes in `<2s` with zero network calls.
- **Backward Compatibility**: Never modify or write to `~/.config/k9s/config.yaml`; discover `~/.config/k9s/{skins,plugins,aliases,views,jumps}` strictly read-only.
- **Out of Scope**:
  - Kubernetes API clients (`pkg/k8s`), 13 analyzers (`pkg/health`), `BlastRadiusGraph` (`pkg/graph`), `SafeProjection` scrubber (`pkg/redact`), and `ADK-Go v2` runtime (`pkg/agent`) belong to **Milestone 002 (Phase 1)**.
  - TUI shell code (Path C overlay or Path D Bubble Tea) and the 3 upstream `k9s` bug fixes (`rs.go`, `model/tree.go`, `xray/pod.go` in `reference/k9s/`) are deferred until the end-of-Phase-1 TUI spike decides Path C vs Path D.
  - Out-of-scope v1 items (`kaisd`, `:dash fleet`, `kais mcp` server, `kais share`, SQLite).

---

## 5. Open Questions & Assumptions

1. **Assumption (Locked)**: Go module path is `github.com/cc4i/kais` (root) and `github.com/cc4i/kais/kaiscore` (`kaiscore/go.mod`), using Go `1.26`.
2. **Assumption (Locked)**: `reference/k9s/` stays untouched and gitignored; if Path C wins the Phase-1 spike, upstream `k9s` integration happens cleanly in Milestone 003.
3. **Open Question**: Confirm JSON Schema library preference for `kaiscore/pkg/config`: `github.com/santhosh-tekuri/jsonschema/v6` (zero-CGO, actively maintained, Draft-07/2020-12) or `github.com/xeipuuv/gojsonschema` (matching `reference/k9s/go.mod`).

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted via `/grill-me` 9/9 + v2.1 Architecture Audit + Phase 0 Kick-Off Alignment on 2026-11-30
- **Ready for Stage 2 (Design)**: [`docs/specs/2026-11-30-phase0-kaiscore-foundation-design.md`](../specs/2026-11-30-phase0-kaiscore-foundation-design.md)
