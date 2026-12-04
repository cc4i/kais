---
slug: tui-ux-resize-header-models-palette
kind: intent
status: accepted
---

# Intent: TUI Dynamic Resize, Tidy 3-Row Header, Live Model/Policy Switching & Command Palette (Milestone 005b)

**Author**: @cc4i  
**Date**: 2026-12-03  
**Status**: Accepted  
**Target Milestone**: v0.2-generative-tui-and-sre (`005b` — TUI Usability & Runtime Controls)

---

## 1. Problem Statement

Live GKE operator validation of `cmd/kais-tui` revealed five interconnected usability and discoverability friction points across pane sizing, framing, top-bar clarity, runtime controls, and `:` command entry:

- **Current State (Gap 1 — Fixed Split Ratio)**: Pane widths in `internal/tui/model.go` (`L1924-L1928`) are hardcoded to `60%` (`60–99` cols) and `62%` (`>= 100` cols), preventing operators from widening wide resource tables or the Kopilot chat pane without collapsing the drawer (`Ctrl-T`).
- **Current State (Gap 2 — Internal Enum & Duplicate Pane Titles)**: The left pane border prints raw `ViewKind` enum slugs (`dynamic-table`, `performance-canvas`, `topology-graph`) while repeating the real view title inside the pane (`renderViewHeader`), wasting vertical space. The right pane border reads `KOPILOT · ORCHESTRATOR` rather than concise `Kopilot`.
- **Current State (Gap 3 — Cluttered 4-Row Top Bar & Unclear Naming)**: The header mixes unaligned pipe-separated internal jargon (`ctx:`, `ns:`, `mode:observe`, `S1:`, `S2:`, `sel:`, `red:safe-projection`, `● Tier-0 Local`, `ViewStack:`, plus duplicated footer shortcuts `Tab/Esc:Pane Ctrl-V ?:Help`). Long GKE context names get truncated, `sel:` duplicates the table cursor (`▌`), and a persistent 4th banner row (`✦ S1 (tier0-local): Nominal across N item(s)`) consumes vertical space even when everything is healthy, while omitting the cluster Kubernetes version (`ServerVersion`).
- **Current State (Gap 4 — Immutable Model & Policy Controls After Launch)**: `policy.Gate` mode (`observe` / `propose` / `auto-safe`) and `S1`/`S2` AI profiles in `cmd/kais-tui/root.go` cannot be changed during a running TUI session, blocking live switching between configured models or recovering into a local/alternate profile when the startup default API key is missing.
- **Current State (Gap 5 — Low Discoverability for Growing `:` Commands)**: `cmdInput` relies on a single static placeholder that disappears on the first keystroke, and `Tab` is ignored in `FocusCommand`. As direct commands grow (`:dash`, `:topo`, `:models`, `:policy`, `:split`, `:mouse`), operators who only remember the first word get zero guidance on subcommands or live arguments.
- **Impact & Urgency**: High daily SRE ergonomics friction—wasted vertical table height, confusing internal terminology in the header, inability to tune split layout or switch AI profiles/policy modes live, and high recall burden in `:` command mode.

---

## 2. Proposed Outcome

- **Dynamic Pane Resize**:
  - Replace hardcoded split percentages in `Model` with mutable `splitPct` (default `62`, clamped `25..80`, enforcing a hard minimum of `24` columns per pane so rounded borders and the Kopilot composer remain intact).
  - Always-active, SSH/tmux-safe keyboard controls: `Alt+Left` / `Alt+Right` (global across Canvas and Kopilot focus), `[` / `]` (Canvas aliases), `=` (reset to `62%` or cycle presets), and `:split <pct|reset>`.
  - Render a visible `1`-column vertical `│` divider rail (highlighted while dragging) and briefly display the active ratio (`55% / 45%`) in the footer during adjustments.
  - Opt-in mouse support (`--mouse`, `ui.mouse: true`, or runtime `:mouse on|off`) using Bubble Tea v2 `tea.MouseModeCellMotion`: dragging near `x == leftW ± 1` resizes panes live, and clicking `Context`, `Policy`, `Kopilot`, or `Router` in the top bar opens its picker. Native terminal text selection stays intact whenever mouse mode is disabled.
- **Clean Pane Titles & Inline Live Status**:
  - Render the human-readable view title directly in the left pane frame border, appending active namespace on namespaced views (`Pods (coda-omni)`, `Deployments (all)`, `Topology · svc/payments (coda-omni)`, `Dash SRE (all)`) and clean titles on cluster-scoped views (`Namespaces`, `Nodes`, `Contexts`). Remove the duplicate title line inside framed panes (`renderViewHeader`), retaining subtitle lines when present.
  - Surface `● LIVE`, `⏸ PAUSED`, `◌ Loading`, and `✦ AI` badges on the left pane top-right border alongside row/node counts (e.g., `● LIVE · 20 rows`) only when active, removing `● Tier-0 Local` from the top bar.
  - Rename the right pane border from `KOPILOT · ORCHESTRATOR` to `Kopilot`, preserving its right-aligned live status badge (`● Ready`, `◉ Thinking`, `▸ tool_name`, `○ Tier-0 Only`).
- **Tidy 3-Row Top Bar Preserving the `KAIS` ASCII Emblem & Clear Naming**:
  - Preserve the 3-row right-aligned `KAIS` ASCII emblem (`renderKaisHeaderLogo` with version and `by CC`).
  - Reorganize the left header area into a strict 2-column × 3-row aligned `k9s`-style grid beside the emblem:
    - **Column 1 (expands dynamically)**: Row 1 `Context: <kube-context>` (middle-truncated only when narrow so full GKE cluster names stay visible at `>= 128` cols), Row 2 `K8s Rev: <server-version>` (populated from cached `DiscoveryRegistry.Capabilities().ServerVersion` via `engine.WorkspaceState.ServerVersion`, refreshed on `:ctx` switch), Row 3 `Path: <breadcrumb>` (replacing `ViewStack:`).
    - **Column 2 (fixed alignment)**: Row 1 `Policy: Observe (RO) · Privacy: Safe` (replacing `mode:` and `red:safe-projection`), Row 2 `Kopilot: <model>` (replacing `S2:`), Row 3 `Router: <model|off>` (replacing `S1:`).
  - Remove `sel:` and duplicated shortcut hints (`Tab/Esc:Pane Ctrl-V ?:Help`) from the top bar.
  - Suppress the 4th enrichment banner when nominal (`Nominal across N item(s)` stays silent); render a compact 1-line warning/critical alert strip above the panes only when warnings or criticals exist.
  - Responsive breakpoints: `>= 110` cols renders the full 2-column grid + 3-row `KAIS` emblem; `96–109` cols uses compact `Privacy`/`Router` labels + 3-row `KAIS` emblem; `< 96` cols collapses to a compact 2-row header without the ASCII emblem.
- **Session-Scoped Live Model & Policy Switching**:
  - Introduce pure-domain `engine.ModelManager` in `kaiscore/pkg/engine/contracts.go` backed by `agent.ModelManager` in `kaiscore/pkg/agent/manager.go` (mirroring `ContextManager` / `KubeContextManager`), plus live `ServerVersion`, `ActiveKopilotModel`, and `ActiveRouterModel` fields on `engine.WorkspaceState`.
  - Add an interactive `:models` picker table (`TableSubModeModelList`, matching `:ctx`) listing configured `kais.yaml` profiles plus `router / off`, and direct commands `:model <profile>`, `:model kopilot <profile>`, `:model router <profile|off>`.
  - Enforce atomic build-then-swap over the `kais.yaml` profile allowlist: validate role (`gemini-decision` for Router; `gemini` / `anthropic` / `openai-compat` for Kopilot), `--airgapped` host compliance, API key readiness, and full ADK runtime/toolset build before swapping; failed swaps leave the active model untouched.
  - Reject swaps while an AI stream is active; rotate `SessionID` on Kopilot swap to prevent cross-provider wire-history corruption while preserving the active session on Router swaps.
  - Add session-scoped `:policy` / `:mode [observe|propose|auto-safe]` (interactive picker when bare; hard-blocked under `--readonly`; never mutates `kais.yaml` on disk), with `BeforeToolCallback` enforcing live `PolicyGate.EffectiveMode`.
- **Progressive 2-Stage `:` Command Palette & Single Registry**:
  - Add a declarative `commandSpec` registry in `internal/tui/commands.go` serving as the single source of truth for: inline dim ghost-text completion in `cmdInput`, a bounded `6`-row popup under `:` supporting Stage-1 verb prefix/fuzzy completion (`:mo` -> `models`, `model`, `mode`, `mouse`) and Stage-2 subcommand/live-argument completion after a trailing space (`:dash `, `:model `, `:policy `, `:split `, `:ctx `, `:ns `, `:topo `), and a categorized `Commands (:)` section in the `?` Help overlay.
  - Bind `Tab`/`Right` to accept completion, `Up`/`Down` (or `Ctrl-P`/`Ctrl-N`) to navigate popup entries while typing or cycle session command history when empty, and `Esc` to close cleanly without popping `ViewHistory`.
  - Guarantee forgiving bare first-word defaults: `:ctx`, `:ns`, `:model`/`:models`, and `:policy`/`:mode` open interactive pickers; `:dash` defaults to `:dash sre`; `:topo`/`:perf`/`:diagnose` target the currently highlighted row.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs and platform engineers operating GKE / Kubernetes clusters in `cmd/kais-tui` and `kais-cli`.
- **Affected Systems / Services**: `kaiscore/pkg/{engine,policy,agent,orchestrator}`, `cmd/kais-tui`, `internal/tui/`, and `docs/FEATURE-MAP.md`.
- **External AI Providers**: Configured profiles under `kais.yaml` across Google Gemini (`gemini`, `gemini-decision`), Anthropic (`anthropic`), and OpenAI-compatible local endpoints (`openai-compat`).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - All runtime switches (`:models`, `:model`, `:policy`, `:mode`, `:split`, `:mouse`) are strictly session-scoped and never write to `kais.yaml` or kubeconfig on disk.
  - `--readonly` hard-blocks any `:policy` / `:mode` elevation above `observe`.
  - `--airgapped` host validation runs on every Kopilot/Router runtime swap.
  - Model selection is strictly restricted to profiles declared in `kais.yaml` (allowlist-only, matching `:ctx`).
  - Existing `SafeProjection` and `BeforeModelCallback` secret redaction invariants remain unchanged.
- **Architectural Firewalls**:
  - All 3 `depguard` rules (`kaiscore_isolation`, `k8s_boundary`, `adk_boundary`) plus `tui_boundary` and `cmd_boundary` remain strictly intact.
  - Zero `pkg/orchestrator -> pkg/agent` imports and zero TUI dependencies in `kaiscore/go.mod`.
- **Performance & Terminal Safety**:
  - Zero network or K8s API calls while typing in the `:` command palette (completions read cached in-memory snapshots only).
  - `K8s Rev` uses the already-cached `DiscoveryRegistry.Capabilities()` per context with zero extra API round-trips after initial discovery.
  - `AltScreen=true`, SGR-only sanitized output (`StripNonSGR`, `Sanitize*`), zero panics down to `0x0`, and `< 100 ms` 1,000-row full-frame redraw budget remain mandatory.
- **Out of Scope**:
  - Persisting pane split ratios, active model selections, or policy overrides back to `kais.yaml`.
  - Registering arbitrary unconfigured model endpoints or raw API URLs at runtime.
  - Phase 4 HITL live mutations / stdio MCP connectors (`Milestone 005`).
  - Phase 5 private remote SSH/exec/auto-PF transport (`Milestone 006`).
  - Multi-root or 2D interactive canvas overhaul of `TopologyGraphView`.

---

## 5. Open Questions & Assumptions

1. Assume `propose_resource_patch` can be registered unconditionally with `BeforeToolCallback` + `PolicyGate.EffectiveMode` enforcing `observe` refusals dynamically (avoiding a full runtime rebuild on `:policy` toggles), to be confirmed in Stage 2 design alongside Milestone `005` (`apply_resource_patch`).
2. Assume `ui.mouse` defaults to `false` so native terminal click-drag text selection remains unaffected unless the operator explicitly enables mouse mode via `--mouse`, `ui.mouse: true`, or `:mouse on`.
3. Assume `K8s Rev` falls back cleanly to `unknown` whenever cluster discovery is unavailable or offline.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted by @cc4i on 2026-12-03
- **Ready for Stage 2 (Design)**: `docs/specs/YYYY-MM-DD-tui-ux-resize-header-models-palette-design.md`
