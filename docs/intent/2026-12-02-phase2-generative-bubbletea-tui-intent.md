---
slug: phase2-generative-bubbletea-tui
kind: intent
status: accepted
---

# Intent: Generative Bubble Tea v2 TUI Shell (`cmd/kais-tui`, Path D) + `k9s` Keymap

**Author**: Product Owner & Architect  
**Date**: 2026-12-02  
**Status**: Accepted  
**Target Milestone**: Milestone 003 (Phase 2, Weeks 7–9 — Release `v0.2-generative-tui-and-sre`)

---

## 1. Problem Statement

- **Current State**: Release `v0.1-foundation` (Milestones `001`, `002`, and `002b`) shipped the standalone `kaiscore` engine, K8s-native `pkg/signals`, 13 deterministic health analyzers, `BlastRadiusGraph`, single-owner local-only `ContextManager`, LLM-only System 2 ADK-Go v2 pipeline, and the headless `kais-cli` binary. Operators currently have no interactive terminal UI; every inspection or follow-up question requires re-invoking one-shot `kais-cli` subcommands.
- **User Pain / Friction**: SREs and platform engineers expect `k9s`-speed keyboard navigation (`j`/`k`, `:po`, `:no`, `:ctx`, `l`, `d`, `y`, `Esc`) combined with an embedded conversational copilot that reshapes the active viewport into typed operational canvases (`DynamicTableView`, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`, `DiffConfirmationView`) over a single shared `WorkspaceState` without context switching or losing cursor state.
- **Impact & Urgency**: Milestone 003 opens release `v0.2-generative-tui-and-sre` and provides the interactive Path D Bubble Tea v2 shell required before Milestone 004 (`:dash` SRE cockpits & async S1 enrichment), Milestone 005 (HITL dry-run remediation), and Milestone 006 (`pkg/remote` tunneling & exec/debug).

---

## 2. Proposed Outcome

- Deliver a clean-sheet Bubble Tea v2 (`charm.land/bubbletea/v2`, `lipgloss/v2`, `bubbles/v2`, `glamour/v2`) TUI binary (`cmd/kais-tui` -> `bin/kais`) wired strictly to `kaiscore/pkg/orchestrator` and `kaiscore/pkg/engine`, with zero TUI dependencies inside `kaiscore/`.
- Provide `k9s`-compatible keyboard navigation (`j`/`k`, `Enter`, `:po`, `:no`, `:deploy`, `:svc`, `:ns`, `:ctx`, `l`, `d`, `y`, `Shift-I`, `/`, `Esc` view-stack pop) with a strict modal focus state machine guaranteeing zero keybinding collisions.
- Render all 5 typed `ViewSpec` canvases natively with terminal escape-sequence sanitization, responsive resize handling (down to `80x24`, non-panicking at any size), conversational canvas swapping with live streaming `StreamDelta` rendering, and `[1..4]` `ActionChip` hotkeys.
- Expose a `Ctrl-V` `SafeProjection` outbound payload inspector covering the exact scrubbed outbound request sent to System 1 (`DecisionRouter`) and System 2 (`BeforeModelCallback`), `Ctrl-C` non-destructive live stream cancellation, and safe multi-line bracketed paste (`tea.PasteMsg`) over SSH.
- Keep Tier-0 cluster browsing fully functional even when no AI model is configured or an API key environment variable is unset (showing `AINotConfiguredError` in the chat pane on natural-language prompts instead of blocking TUI startup).

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, platform engineers, and on-call incident responders running `kais` locally or over SSH jump hosts.
- **Affected Systems / Services**:
  - Root Go module (`go.mod`, `go.work`, `Makefile`): adds `cmd/kais-tui/` and `internal/tui/` while leaving `kaiscore/go.mod` and standalone (`GOWORK=off`) `bin/kais-cli` (`< 35 MB`) untouched.
  - `kaiscore/pkg/orchestrator`, `kaiscore/pkg/agent`, `kaiscore/pkg/signals`, & `kaiscore/pkg/engine/firewall_test.go`: adds minimal pure-Go Tier-0 inspection verbs (`ns`, `logs`, `describe`, `yaml`, `topo --bottom-up`), workspace sync setters (`SetActiveResource`, `SetNamespace`), typed `agent.ErrMissingAPIKey`, live outbound payload tracking across System 1 and System 2, all-namespaces pod-log namespace propagation, and extends Rule 1 firewall isolation to deny `charm.land`.
  - `.golangci.yml` & `kaiscore/.golangci.yml`: enforces Rule 1 (`charm.land` + `github.com/charmbracelet` banned in `kaiscore/**`) and root `internal/tui` + `cmd` isolation (`k8s.io/*`, `adk`, `genai`, `derailed/*` banned in `cmd/**` and `internal/tui/**`; `pkg/k8s` and `pkg/agent` banned in `internal/tui/**`).
- **Third-Party Dependencies**: `charm.land/bubbletea/v2`, `charm.land/lipgloss/v2`, `charm.land/bubbles/v2`, `charm.land/glamour/v2`, `github.com/spf13/cobra`, and `gopkg.in/yaml.v3` added strictly to root `go.mod` (zero additions to `kaiscore/go.mod`).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - `observe` (read-only) remains the mandatory default policy mode; Phase 2 renders `DiffConfirmationView` read-only/preview without executing live cluster mutations.
  - `d` (describe) and `y` (yaml) MUST derive all rendered fields and YAML strictly from `redact.Scrubber.Project` (`SafeProjection`) so raw Secret `.data` values, `last-applied-configuration`, and `managedFields` are never exposed on screen or in `WorkspaceState`.
  - All untrusted cluster text, logs, narratives, error messages, pastes, and outbound payloads MUST pass through terminal escape-sequence sanitization (`SanitizeMultiline` / `SanitizeInline`) stripping 7-bit CSI/OSC/DCS/APC/PM/SOS/ESC, 8-bit C1, DEL, and unsafe C0 controls before rendering.
  - Glamour v2 MUST use a static non-probing stylesheet (`WithStandardStyle`, never `WithAutoStyle()` or `WithEnvironmentConfig()`) to prevent OSC 11 terminal queries, hangs over SSH, and race conditions in tests.
  - Local kubeconfig context switching (`:ctx`, `Enter` on `:ctx` row, or conversational `switch_kube_context`) remains strictly restricted to pre-configured local kubeconfig contexts, never modifies `~/.kube/config` on disk, and clears cross-context `ViewHistory`, `ViewStack`, `LastPayload`, and chat `SessionID`.
- **Architectural Firewalls**:
  - Zero `charm.land/*`, `github.com/charmbracelet/*`, or `derailed/*` imports inside `kaiscore/**` or `kaiscore/go.mod`.
  - Zero `k8s.io/*`, `google.golang.org/adk/*`, `google.golang.org/genai/*`, or `derailed/*` imports inside `cmd/**` or `internal/tui/**`; zero `kaiscore/pkg/k8s` or `kaiscore/pkg/agent` imports inside `internal/tui/**`.
  - `reference/k9s/` remains gitignored and completely untouched.
- **Performance**: Canvas redraws stay pure and fast (`< 100 ms` per update on a 1,000-row table, with cached Glamour v2 output); all cluster RPCs and AI streams run asynchronously via `tea.Cmd` with bounded timeouts without blocking the Bubble Tea event loop; `go test -race ./...` passes across both modules.
- **Backward Compatibility**: Existing `kais-cli` subcommands, JSON/table/Markdown formats, and standalone (`GOWORK=off`) `< 35 MB` binary budget remain 100% preserved.
- **Out of Scope**:
  - Non-blocking background System 1 enrichment on Tier-0 views, switching the TUI reader from `DirectReader` to `InformerReader` (200-node/5,000-pod load fixture), and the 4 built-in `:dash` SRE cockpits (`:dash sre`, `:dash compute`, `:dash topo`, `:dash net`) — deferred to Milestone 004 (Phase 3).
  - Live HITL mutation apply, ADK `RequireConfirmation` pause/resume (`hitl_bridge.go`), 60s readiness watch, and optional ADK `mcptoolset` connectors — deferred to Milestone 005 (Phase 4).
  - `pkg/remote` SSH `ProxyJump`/SOCKS5 transport, cloud tunnels, native `remotecommand` exec, `v1.EphemeralContainer` debug (`Shift-B`), and auto-reconnecting port-forward — deferred to Milestone 006 (Phase 5).
  - Upstream `derailed/k9s` (`tview`) fork edits, background daemon (`kaisd`), multi-cluster `:dash fleet`, and SQLite persistence.

---

## 5. Open Questions & Assumptions

1. **Bubble Tea v2 Module Namespace**: Charm v2 modules publish under `charm.land/{bubbletea,lipgloss,bubbles,glamour}/v2` (`bubbletea/v2` `v2.2.0`, `lipgloss/v2` `v2.1.1`, `bubbles/v2` `v2.2.2`, and latest published `glamour/v2` resolved live via `go get`). Rule 1 firewall rules deny both `github.com/charmbracelet` and `charm.land` in `kaiscore/**`.
2. **Legacy `k9s` Skin Discovery**: `kaiscore/pkg/config` already discovers `~/.config/k9s/skins` read-only via `FallbackPaths.SkinsDir`. Milestone 003 reads `default.yaml` (or first alphabetical `*.yaml` if `default.yaml` is absent) strictly read-only via `os.DirFS` bounded at `64 KiB`, validates color values, and falls back silently to the built-in theme on missing/malformed YAML.
3. **Startup Without AI Credentials**: When `kais.yaml` defines no System 2 profile OR a configured profile is missing its API key env var (`agent.ErrMissingAPIKey`), `kais-tui` starts cleanly in Tier-0 mode with a visible status notice so operators can browse clusters immediately; `--airgapped` violations, schema errors, unknown `--context`, and unreadable kubeconfig files still fail fast before AltScreen.
4. **Phase 2 `ClusterReader` Choice**: Milestone 003 uses the existing `k8s.NewKubeContextManager` (`DirectReader` with `QPS=30`/`Burst=60` and `Limit: 500` pagination) to keep TUI cold-start simple and consistent with `kais-cli`; `InformerReader` TUI integration and the 200-node/5,000-pod RSS benchmark land in Milestone 004 (Phase 3).

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Approved by @cc4i on 2026-12-02 (Roadmap Milestone 003 kickoff)
- **Ready for Stage 2 (Design)**: `docs/specs/2026-12-02-phase2-generative-bubbletea-tui-design.md`
