---
slug: phase3-async-s1-sre-cockpits
kind: intent
status: accepted
---

# Intent: Proactive System-1 Async Enrichment & 4 Built-In SRE Cockpits (`:dash`) (`Milestone 004`)

**Author**: @cc4i  
**Date**: 2026-12-02  
**Status**: Accepted  
**Target Milestone**: `004` (`v0.2-generative-tui-and-sre`, Phase 3)

---

## 1. Problem Statement

- **Current State**: Tier-0 commands (`:po`, `:deploy`, `:no`, `:svc`, `health`, `perf`, `topo`) render raw local snapshots with zero proactive System-1 triage, even though `cfg.AI.AsyncEnrichment` (default `true`) is already validated in `kais.v1alpha1.json` and `gemini-decision-1` (`DecisionRouter`) exists in `kaiscore/pkg/agent`. Furthermore, operators currently lack single-command domain cockpits (`:dash sre`, `:dash compute`, `:dash topo`, `:dash net`) combining Kubernetes-native performance counters, correlated incidents, network/TLS diagnostics, and multi-resource blast-radius topology. Meanwhile, the TUI header renders a plain `KAIS` badge with no geometric `KAIS` logo/emblem, and labels the assistant drawer `"Copilot"` / `"Copilot streaming..."` / `"▌ Copilot · streaming"`, risking brand confusion with Microsoft Copilot.
- **User Pain / Friction**: An SRE triaging a congested GKE node pool or networking incident must manually run `:po`, `health`, multiple `perf <deploy>` calls, and `topo <svc>` one by one, receives no automatic `[1..4]` next-step guidance chips on standard Tier-0 tables, and sees `"Copilot"` branding instead of a distinct `kais` identity.
- **Impact & Urgency**: Surfacing anomaly summaries and System-1 next-step chips asynchronously on every Tier-0 view, shipping the 4 purpose-built `:dash` SRE cockpits, adding a crisp `⎈ KAIS` logo/badge, and renaming all `"Copilot"` assistant/streaming strings to `"Kopilot"` gives operators instant SRE workflow speed and an unmistakable product identity while keeping Tier-0 navigation at `0 ms` local latency.

---

## 2. Proposed Outcome

- Wire `cfg.AI.AsyncEnrichment` end-to-end across `kaiscore/pkg/orchestrator`, `cmd/kais-tui`, and `internal/tui` as a non-blocking third async lane (`tier0` / `ai` / `enrich`), calling `DecisionRouter` (`gemini-decision-1`) over strictly redacted `SafeProjection` state (and falling back deterministically to local Tier-0 signal scoring when System-1 is offline, unconfigured, or blocked by `--airgapped`).
- Deliver the 4 built-in SRE cockpits (`:dash sre`, `:dash compute`, `:dash topo`, `:dash net`) as typed `ViewSpec` outputs usable in both the Bubble Tea v2 TUI (`bin/kais`) and headless CLI (`bin/kais-cli dash sre|compute|topo|net`).
- Render a compact 4-card KPI strip and asynchronous System-1 triage banner in the TUI without regressing Tier-0 navigation speed, stale-context isolation, terminal bounds, or `< 100 ms` 1,000-row redraws.
- Give the TUI a recognizable visual identity (`⎈ KAIS` header emblem plus a compact geometric `KAIS` wordmark card on empty Kopilot welcome, empty canvas splash, and `?` Help header) and rename every user-facing `"Copilot"` / `"Copilot...stream"` label across `internal/tui` (`model.go`, `views.go`, `overlay.go`, `keymap.go`) to `"Kopilot"` (`"Kopilot streaming..."`, `"▌ Kopilot · streaming"`, `"▌ Kopilot"`, `"Ask Kopilot"`, `"Ctrl-T:Kopilot"`, Help section `"Kopilot"`).

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, platform engineers, and on-call responders operating interactively via `kais` or scripting diagnostics via `kais-cli`.
- **Affected Systems / Services**:
  - `kaiscore/pkg/engine`: `CockpitKPI`, `CockpitSummary`, `EnrichmentResult`, and shared `:dash` view formatters.
  - `kaiscore/pkg/health`, `kaiscore/pkg/signals`, `kaiscore/pkg/graph`: Focused analyzer subset execution, namespace workload compute rollup, and cluster/namespace blast-radius overview.
  - `kaiscore/pkg/agent`: Candidate chip selection and compact KPI counters on `DecisionRouter` (`decision.go`).
  - `kaiscore/pkg/orchestrator`: `:dash` Tier-0 command router + non-blocking `EnrichView` service.
  - `kaiscore/cmd/kais-cli`: Headless `dash` subcommand (`table`, `json`, `md`).
  - `internal/tui` + `cmd/kais-tui`: `EnrichView` lane, KPI strip renderer, triage banner, and `AsyncEnrichment` option wiring.
- **Third-Party Dependencies**: Zero new `go.mod` dependencies; optional outbound calls strictly limited to the configured System-1 `DecisionRouter` profile (`gemini-decision-1` / Ollama) honoring `--airgapped`.

---

## 4. Constraints & Boundaries

- **Security & Privacy**: Maintain `SafeProjection` allowlist defaults and `observe` read-only guarantees; async System-1 enrichment transmits only redacted workspace/view metadata (zero Secret data, zero `tls.key` reads, zero full raw manifests). Never clobber an active System-2 `Ctrl-V` payload.
- **Performance**: Tier-0 views render immediately (`0 ms` AI wait); async enrichment runs in the background with cancellation on view change, context switch, `?`/`Ctrl-V` independence, or `Ctrl-C`. 1,000-row table redraws remain `< 100 ms`.
- **Backward Compatibility**: Preserve the 5 canonical `ViewKind` constants, `k9s` keymap parity, offline deterministic behavior (zero regex NLP), custom `k9s` skin `TitleFg` (`#ff00aa` / `255;0;170`) SGR styling on the `⎈ KAIS` badge, strictly UTF-8 SGR-only logo glyphs (`StripNonSGR` + `lipgloss.Width <= W`), zero `"Copilot"` / `"copilot"` trademark strings in any rendered TUI output, and the 3-rule `depguard` architectural firewall.
- **Out of Scope**:
  - Live cluster mutations, HITL dry-run confirmation bridges, `kais undo` flows, and read-only `mcptoolset` connectors (Milestone `005` / Phase 4).
  - SSH `ProxyJump`/SOCKS5/IAP tunnels, native `remotecommand`, `Shift-B` debug containers, and auto-reconnecting port-forward (Milestone `006` / Phase 5).
  - Cut v1 items: `:dash fleet`, `:dash storage`, `:dash sec`, `:dash cap`, background daemon `kaisd`, SQLite persistence, or edits under `reference/k9s/`.

---

## 5. Open Questions & Assumptions

1. Assume `:dash sre`, `:dash compute`, `:dash topo`, and `:dash net` reuse existing typed `ViewKind` layouts augmented by `ViewSpec.Cockpit *CockpitSummary` so external JSON/CLI/TUI contracts remain additive and backward-compatible.
2. Assume `DecisionRouter.Mode() == "unavailable"` (or `ErrDecisionUnavailable` / `DecisionRouter == nil`) cleanly degrades `EnrichView` to deterministic signal-derived triage chips and anomaly highlights using zero keyword heuristics on user queries.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted on 2026-12-02 (scoped per `docs/plans/00-ROADMAP.md` Milestone 004)
- **Ready for Stage 2 (Design)**: `docs/specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md`
