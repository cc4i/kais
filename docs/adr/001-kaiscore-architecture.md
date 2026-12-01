# ADR-001: Standalone `kaiscore`, Centralized System-1/System-2 Orchestrator, 3-Rule Firewall & Generative Bubble Tea TUI (v3.0)

- **Status**: Accepted
- **Date**: 2026-12-01
- **Deciders**: @cc4i, Architect Agent
- **Linked Spec**: [`docs/specs/2026-11-30-phase0-kaiscore-foundation-design.md`](../specs/2026-11-30-phase0-kaiscore-foundation-design.md)
- **Linked Plan**: [`docs/plans/2026-11-30-phase0-kaiscore-foundation-phase-1.md`](../plans/2026-11-30-phase0-kaiscore-foundation-phase-1.md)

---

## 1. Context

`kais` is an AI-native, model-agnostic Kubernetes terminal and SRE engine. Early exploration evaluated forking upstream `derailed/k9s` (`tview`) with an isolated side-drawer AI copilot (Path C, dual-path design). Three technical forces drove the v3.0 architecture locked by this ADR:

1. **Dual-path state drift**: Running terminal shortcuts and conversational AI on separate control planes desynchronizes UI selection from agent context and prevents conversation from reshaping the terminal viewport.
2. **Rigid `tview` `ResourceTable` limitations**: Showing meaningful application performance beyond CPU and Memory (CPU CFS throttling, OOM velocity, HPA/PDB headroom, probe/Ingress failures, streaming log error rates and p95 latency) requires dynamic, composable terminal layouts that conflict with `k9s`'s fixed `tview` table model.
3. **Dependency and upgrade isolation**: Coupling core Kubernetes logic, TUI widgets, and AI SDK wire types causes heavy binaries, brittle upgrades across `k8s.io/client-go` and `google.golang.org/adk/v2`, and accidental secret exposure.

---

## 2. Decisions

### D1: Standalone Zero-TUI Go Module (`github.com/cc4i/kais/kaiscore`) + `go.work`
- All engine, configuration, signal extraction, health, graph, redaction, policy, orchestration, Kubernetes adapter, and encapsulated AI runtime packages reside in `kaiscore/` as an independent Go `1.26` module (`module github.com/cc4i/kais/kaiscore`), joined via root `go.work`.
- `kaiscore` compiles standalone into a lightweight headless CLI (`kais-cli`, `<35 MB`) with zero dependencies on `derailed/k9s`, `tview`, `tcell`, or `charmbracelet`.

### D2: Non-Negotiable 3-Rule Architectural Firewall (`depguard` + Go AST Test)
Enforced in root `.golangci.yml`, module `kaiscore/.golangci.yml`, and deterministic offline unit test `kaiscore/pkg/engine/firewall_test.go`:
1. **Rule 1 (`kaiscore` isolation)**: Zero imports from `github.com/derailed/k9s`, `github.com/derailed/tview`, `github.com/derailed/tcell`, or `github.com/charmbracelet` anywhere under `kaiscore/**`.
2. **Rule 2 (`k8s.io/*` boundary)**: Inside `kaiscore/pkg/**`, only `pkg/k8s` and `pkg/remote` may import `k8s.io/api/...` or `k8s.io/client-go/...`.
3. **Rule 3 (`adk/v2` & `genai` encapsulation)**: Across the entire repository, only `kaiscore/pkg/agent/**` may import `google.golang.org/adk/...` or `google.golang.org/genai/...`.

### D3: Centralized Middle Layer (`pkg/orchestrator` + Shared `WorkspaceState`)
All user actions (exact `k9s` shortcuts, `[1..4]` next-step guidance chips, CLI commands, and natural-language prompts) pass through one typed `Action` bus mutating one shared `WorkspaceState`:
- **Tier 0 (`0 ms` local fast-path)**: Exact `k9s` shortcuts (`j`/`k`, `:po`, `l`, `d`, `y`, `Esc` pop view) and `kais undo` execute locally with zero network latency and optionally trigger non-blocking async System 1 scoring.
- **Tier 1 (System 1 Decision Model — `gemini-decision-1` via Google Decisions API)**: Zero-output-token prefill router (`provider: gemini-decision`, ~150–250 ms) returning calibrated **Binary**, **Choice (2–255)**, and **Score** probabilities to choose `ViewKind`, trigger `pkg/signals` tools, emit `[1..4]` guidance chips, check guardrails, and decide System 2 escalation. Offline or air-gapped clusters fall back cleanly to local Ollama or deterministic Tier-0 rules.
- **Tier 2 (System 2 Deep Reasoning — `gemini-4-neon` / `gemini-4-hydrogen` / `claude-opus-5-5`)**: Encapsulated via `google.golang.org/adk/v2` inside `kaiscore/pkg/agent/` (`llmagent`, `SKILL.md` `skilltoolset`, optional Phase 4 `mcptoolset`, `JSONLSessionService`, and `RequireConfirmation` HITL bridge).

### D4: Generative Bubble Tea TUI (`cmd/kais-tui`, Path D Locked) + K8s-Native Deep Signals
- Clean-sheet Bubble Tea (`cmd/kais-tui`, Milestone 003 / Phase 2) with `k9s`-compatible keybindings is locked as the primary v1 TUI rendering 5 typed `ViewSpec` canvases (`DynamicTableView`, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`, `DiffConfirmationView`).
- The Path C `k9s`/`tview` fork is retired; `reference/k9s/` stays untouched and gitignored solely as a read-only UX reference, while `kaiscore/pkg/config` discovers `~/.config/k9s/{skins,plugins,aliases,views,jumps}` read-only.
- `kaiscore/pkg/signals` (Phase 1) provides zero-setup K8s-native performance signals beyond `metrics-server` CPU/Mem: CPU CFS throttling, OOM/exit-code velocity, HPA/PDB headroom, probe/Ingress/EndpointSlice health, and streaming log error/latency extraction.

### D5: Privacy, Safety & Configuration Invariants (`kais.yaml v1alpha1`)
- `kais.yaml` (`apiVersion: kais.io/v1alpha1`) enforces strict Draft-07 JSON Schema validation (`additionalProperties: false`), rejects plaintext `apiKey` fields (`apiKeyEnv` only), validates System 1 (`system1Profile`) and System 2 (`system2Profile`) profile references, defaults `policy.defaultMode` to `observe` (read-only) and `redaction.mode` to `safe-projection`, and enforces `--airgapped` (localhost/RFC1918/`.local`/`.internal` only) across every configured profile.

---

## 3. Consequences

- **Positive**: Single source of truth for UI and AI state; zero upstream `k9s`/`tview` rebase debt; 1-package blast radius for `adk/v2` upgrades and 2-package blast radius for `k8s.io/client-go` upgrades; instant offline-capable `k9s` muscle memory alongside AI-transformed terminal views.
- **Trade-offs**: Legacy `k9s` niche plugins/Grype scanner are not inherited automatically; Bubble Tea `ViewSpec` renderers are built cleanly in Phase 2 over shared `kaiscore/pkg/engine` domain contracts.
