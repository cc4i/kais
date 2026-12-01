---
slug: phase1-kaiscore-engine-cli
kind: intent
status: accepted
---

# Intent: Phase 1 — `kaiscore` Engine, Deep Signals, Centralized S1/S2 Orchestrator & Headless `kais-cli`

**Author**: @cc4i / Antigravity  
**Date**: 2026-12-01  
**Status**: Accepted  
**Target Milestone**: v0.1-foundation (Milestone 002 / Phase 1)

---

## 1. Problem Statement

- **Current State**: Milestone 001 (Phase 0, shipped at `78657f2`) established the standalone `github.com/cc4i/kais/kaiscore` module, root `go.work`, 3-rule `depguard` + AST firewall, `pkg/engine` pure value types (`PolicyMode`, `RedactionMode`, `RoutingTier`, `ViewKind`, `ActionChip`, `ResourceRef`, `ModelProfile`), and `pkg/config` (`kais.yaml` v1alpha1 loader). No Kubernetes reader, deep performance signal extractor, `SafeProjection` redactor, deterministic analyzer suite, blast-radius graph, centralized System-1/System-2 orchestrator, encapsulated `ADK-Go v2` runtime, or runnable CLI binary exists yet.
- **User Pain / Friction**: SREs and platform engineers cannot yet run `kais` against a cluster or fixture to diagnose broken workloads, inspect real application performance bottlenecks beyond generic CPU/Memory tables, audit Kubernetes upgrade readiness, or ask natural-language SRE questions backed by scrubbed deterministic evidence. Without shipping the full headless engine and CLI in Phase 1 before the Phase 2 Bubble Tea TUI (`cmd/kais-tui`), UI work would stall on undefined contracts and risk splitting shortcuts and AI into inconsistent paths.
- **Impact & Urgency**: Phase 1 delivers the first end-to-end runnable `kais-cli` binary (`<35 MB`) and locks the centralized `pkg/orchestrator` + `WorkspaceState` + `ViewSpec` interfaces that Phase 2 (`cmd/kais-tui`), Phase 3 (`:dash`), Phase 4 (HITL + MCP), and Phase 5 (`pkg/remote`) all consume directly.

---

## 2. Proposed Outcome

- **Isolated Kubernetes Data Layer (`kaiscore/pkg/k8s`)**: Deliver dual `ClusterReader` (`DirectReader` for `<300 ms` cold-start CLI queries with `FieldSelector` pushdown and `Limit: 500` pagination + bounded LRU `InformerReader` with `maxNamespaces: 8` and `managedFields` stripping), `DiscoveryRegistry` (`PreferredGVR` fallback chains + `ServerCapabilities`), and context-scoped `MetricsRing`.
- **Zero-Setup K8s-Native Deep Performance Signals (`kaiscore/pkg/signals`)**: Extract meaningful application performance bottlenecks without requiring Prometheus or Datadog: kubelet/cAdvisor CPU CFS throttling ratios, OOMKill and termination exit-code velocity, HPA/PDB headroom and saturation, readiness/liveness probe and Ingress/EndpointSlice edge health, and streaming scrubbed container log error rates and latency percentiles (`p50`/`p95`/`p99`).
- **Default-Safe Redaction & Policy Engine (`kaiscore/pkg/redact`, `kaiscore/pkg/policy`)**: Enforce the `SafeProjection` allowlist by default, structural Secret/Helm/ConfigMap/log scrubbing verified against a 50-vector adversarial leak suite, mandatory `observe` default `PolicyGate`, `propose` Server-Side `DryRunAll` preview scaffolding, and `audit.jsonl` rollback records (`kais undo`).
- **Turn-0 Deterministic Grounding (`kaiscore/pkg/health`, `kaiscore/pkg/graph`)**: Ship all 13 RBAC/API-isolated deterministic analyzers (including `k8s_upgrade_readiness`), top-down and bottom-up `BlastRadiusGraph` (preserving 0-pod broken workloads and 0-endpoint Services), and `IncidentCorrelator` (`0-100` cluster health score) consuming zero LLM tokens.
- **Centralized Middle Layer & Encapsulated AI Runtime (`kaiscore/pkg/orchestrator`, `kaiscore/pkg/agent`)**: Implement one shared `WorkspaceState` and typed `Action` bus combining:
  - **Tier 0 (`0 ms` local fast-path)**: Deterministic local commands, `k9s`-compatible aliases, and `kais undo` (offline-ready).
  - **Tier 1 (System 1 — `gemini-decision-1` via Google Decisions API, `provider: gemini-decision`)**: Zero-output-token prefill router (~150–250 ms) returning calibrated Binary, Choice (2–255), and Score probabilities to select `ViewKind`, invoke `pkg/signals` tools, emit `[1..4]` `ActionChip` guidance, check guardrails, and decide System 2 escalation. Cleanly falls back to local Ollama or deterministic Tier-0 rules when offline or `--airgapped`.
  - **Tier 2 (System 2 — `gemini-4-neon`, `gemini-4-hydrogen`, `claude-opus-5-5`, or local `gemma-4-26b-a4b-it`)**: Encapsulated inside `kaiscore/pkg/agent/` via `google.golang.org/adk/v2` (`llmagent`, `runner.Runner`, `tool/functiontool`, `tool/skilltoolset` with 5 embedded `SKILL.md` SRE runbooks, `BeforeModel`/`BeforeTool`/`AfterTool` callbacks, `JSONLSessionService`, and multi-provider mock-HTTP CI contract tests).
- **Runnable Headless CLI (`kaiscore/cmd/kais-cli`)**: Standalone `<35 MB` binary exposing `kais-cli health`, `kais-cli upgrade-check`, `kais-cli perf`, `kais-cli diagnose`, `kais-cli ask`, `kais-cli models --check`, and `kais-cli undo` with `table`, `json`, and `md` output formats and zero TUI or `k9s` imports.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, Platform Engineers, CI/CD pipelines running automated cluster health and upgrade-readiness gates, and `kais` contributors building Phase 2–5 surfaces.
- **Affected Systems / Services**: `kaiscore/` Go module (`pkg/engine`, `pkg/k8s`, `pkg/signals`, `pkg/redact`, `pkg/policy`, `pkg/health`, `pkg/graph`, `pkg/orchestrator`, `pkg/agent`, `skills/`, `cmd/kais-cli`), `Makefile` (`build-cli`), `docs/FEATURE-MAP.md`, `evals/`, and local user state (`XDG_STATE_HOME/kais/{sessions,audit.jsonl}`).
- **Third-Party Dependencies**:
  - `k8s.io/client-go v0.37.3`, `k8s.io/api v0.37.3`, `k8s.io/apimachinery v0.37.3` (strictly confined to `kaiscore/pkg/k8s` per Firewall Rule 2)
  - `google.golang.org/adk/v2 v2.8.0`, `google.golang.org/genai v1.79.1` (strictly confined to `kaiscore/pkg/agent` per Firewall Rule 3)
  - `github.com/spf13/cobra v1.10.2` (CLI command tree in `kaiscore/cmd/kais-cli`)
  - Zero `helm.sh/helm/v3` dependency bloat (Helm `helm.sh/release.v1` Secret metadata decoded directly with Go stdlib `base64`/`gzip`/`json` while stripping release values).
  - Zero `derailed/k9s`, `tview`, `tcell`, or `charmbracelet` imports anywhere in `kaiscore/**` (Firewall Rule 1).

---

## 4. Constraints & Boundaries

- **Security & Privacy**: `SafeProjection` allowlist is mandatory by default; `BeforeModel` asserts zero unredacted secrets and captures the exact outbound payload snapshot (`Ctrl-V` ready); `AfterTool` scrubs every tool output; `observe` is the mandatory default `PolicyMode` and mutations are hard-blocked under `--readonly`; `--airgapped` rejects all non-localhost/non-private-VPC AI endpoints and executes cleanly via local Ollama or deterministic Tier-0 rules.
- **Architectural Firewalls**: All 3 rules in `.golangci.yml`, `kaiscore/.golangci.yml`, and `kaiscore/pkg/engine/firewall_test.go` remain strictly green after every execution group.
- **Performance & Size**: `kais-cli` binary builds under `35 MB`; `DirectReader` cold queries paginate with `Limit: 500` and `FieldSelector` pushdown; `InformerReader` bounds active namespaces to `maxNamespaces: 8` and strips `managedFields` pre-cache; all deterministic analyzers run in a bounded worker pool (`concurrency: 4`) with zero LLM tokens.
- **Dependency Hygiene**: Every newly added Go module passes OSV vulnerability scanning before commit; zero deprecated or legacy model slugs appear in code, configs, tests, or docs.
- **Out of Scope**:
  - Interactive Bubble Tea TUI (`cmd/kais-tui`) -> Milestone 003 (Phase 2)
  - Async System-1 TUI background enrichment and `:dash` interactive cockpits -> Milestone 004 (Phase 3)
  - Full interactive TUI HITL confirmation modal, 60s readiness watch loop, and external MCP servers (`tool/mcptoolset`) -> Milestone 005 (Phase 4)
  - SSH `ProxyJump`/SOCKS5 transport, IAP/SSM/Tailscale hooks, in-process `remotecommand` exec, `v1.EphemeralContainer` debug, and auto-PF (`pkg/remote`) -> Milestone 006 (Phase 5)
  - Any edits to `reference/k9s/` (read-only upstream reference).

---

## 5. Open Questions & Assumptions

1. **Assumption — Google Decisions API Endpoint**: `gemini-decision-1` (`provider: gemini-decision`) uses a dedicated HTTP/JSON Decisions client adapter in `kaiscore/pkg/agent/decision.go` (configurable `baseURL` + `apiKeyEnv`, zero output tokens, single prefill request returning calibrated Binary/Choice/Score probabilities). Until a user configures a live Decisions API key or endpoint, `kais-cli` degrades cleanly to local Ollama or deterministic Tier-0 routing without failing health, perf, or upgrade-check commands.
2. **Assumption — Helm Release Decoding Without Heavy SDK**: Decoding `helm.sh/release.v1` Secrets via Go stdlib (`base64` -> `gzip` -> JSON metadata header) yields release status and chart/manifest API versions for Analyzers #10 and #13 without dragging `helm.sh/helm/v3` transitive containerd/docker bloat into the `<35 MB` CLI binary.
3. **Assumption — Offline & Hermetic Test Suite**: All Phase 1 Go tests (`go test -race ./...`) execute 100% offline using `k8s.io/client-go/kubernetes/fake`, `k8s.io/client-go/dynamic/fake`, recorded kubelet/metrics/log fixtures, and local `httptest.Server` mock endpoints for `gemini-decision-1`, `gemini`, `anthropic`, and `openai-compat` providers.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Approved by @cc4i on 2026-12-01 ("go ahead next milestone")
- **Ready for Stage 2 (Design)**: `docs/specs/2026-12-01-phase1-kaiscore-engine-cli-design.md`
