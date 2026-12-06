---
slug: tui-log-wrap-mouse-resize-chat-scroll
kind: intent
status: accepted
---

# Intent: TUI Log Line Wrapping, Mouse Divider Resize & Kopilot Transcript Scrolling (Milestone 009)

**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Accepted (Prioritized by @cc4i)  
**Target Milestone**: v0.2-generative-tui-and-sre (`009` — TUI Log Wrap, Mouse Resize & Kopilot Transcript Scroll)

---

## 1. Problem Statement

Interactive troubleshooting in `cmd/kais-tui` suffers from three verified UX friction points when inspecting pod logs, adjusting pane geometry by mouse, and scrolling long Kopilot conversations:

- **Current State & User Pain / Friction**:
  1. **Left-pane log lines do not wrap**: In `internal/tui/views.go`, `renderLogAnomaly` splits `view.Narrative` on `\n` without wrapping and delegates to `renderScrollableCanvas`, which runs `clipLines` and `clipToWidth` to hard-truncate every line past the left pane inner width (`leftW - 2`). Because there is no horizontal scrolling, clipped log tails (JSON payloads, stack traces, URLs, long error lines) are unreachable. The `Target: ... | Total: ...` metrics header, `ERROR CLUSTERS` signature and sample lines inside `renderBoxCard`, and `Log Samples:` in `renderPerformanceCanvas` also clip without wrapping. In addition, the existing `wrapPlainLines` helper in `internal/tui/model.go` splits tokens via `strings.Fields` (dropping leading indentation) and calls `clipToWidth` on single unspaced tokens, so reusing it directly would still clip JSON logs, URLs, and long file paths.
  2. **Mouse divider resize does not move by default**: `ui.mouse` (`kaiscore/pkg/config/loader.go`, `kaiscore/pkg/config/schema/kais.v1alpha1.json`) and `--mouse` (`cmd/kais-tui/root.go`) default to `false` per Milestone `005b` (`docs/specs/2026-12-04-tui-ux-resize-header-models-palette-design.md`). When `mouseEnabled` is `false`, `Model.View` sets `v.MouseMode = tea.MouseModeNone` (`internal/tui/model.go`), so terminals emit zero mouse events and clicking/dragging the vertical `│` divider is ignored unless the user starts with `--mouse`, sets `ui.mouse: true`, or runs `:mouse on`. Even when mouse mode is enabled, `handleMouseMotion` truncates `(msg.X * 100) / avail` toward zero (creating a 1-column right-drag dead zone on wide terminals) and pane click-to-focus is unimplemented.
  3. **Kopilot conversation cannot scroll up and down**:
     - `Model.Update` drops all `tea.MouseWheelMsg` events as a hardcoded no-op (`return m, nil` in `internal/tui/model.go`), so mouse wheel and trackpad gestures never scroll even with `--mouse` or `:mouse on`.
     - `resolveChatKey` (`internal/tui/keymap.go`) binds only `pgup` / `ctrl+u` and `pgdown` / `ctrl+d` to transcript paging while routing `up` / `down` to `ActionDelegateInput` (`m.chatInput.Update(msg)`), which is a no-op when the composer is empty or single-line. On macOS terminals in AltScreen with `MouseModeNone`, wheel/trackpad scrolling emits `Up` / `Down` arrow keys that are swallowed by the composer. `HelpSections` (`internal/tui/keymap.go`) also omits Kopilot transcript scroll bindings.
     - `handleChatKey` increments `m.chatScrollBack += 5` without clamping against the actual maximum scrollback (`maxBack = max(totalTrans-transH, 0)`), while `renderKopilotInner` clamps only a local variable `back`. Repeated `PgUp` / `Ctrl+U` presses past the top accumulate invisible overshoot that subsequent `PgDn` / `Ctrl+D` presses must drain before the viewport moves downward.
     - The same unclamped offset defect affects `m.scrollOffset` (left-pane scrollable views) and `m.overlayScroll` (overlays): pressing `G` sets `1 << 20` (`internal/tui/model.go`), while `viewportSlice` clamps only a local copy, leaving `k` / `Up` stuck at the bottom until overshoot drains.
- **Impact & Urgency**: Backlog TUI polish milestone directly improving log readability, pointer discoverability, and multi-turn Kopilot transcript navigation during SRE incident triage.

---

## 2. Proposed Outcome

- **Width-Aware Left-Pane Log Wrapping**:
  - Wrap `renderLogAnomaly` lines (scrubbed log tail, `Target:` metrics header, `ERROR CLUSTERS` signatures/samples) and `renderPerformanceCanvas` `Log Samples:` to the active pane inner width so zero log bytes are lost off-screen.
  - Break long unspaced tokens (JSON, URLs, long paths) cleanly across continuation lines while preserving indentation, rather than clipping single tokens like `wrapPlainLines`.
  - Optionally support a `w` wrap toggle on log views (matching `k9s` conventions).
- **Predictable Mouse Divider Drag & Focus**:
  - Replace integer truncation in `handleMouseMotion` with rounded percentage calculation `(msg.X*100 + avail/2) / avail` to remove the right-drag dead zone.
  - Add left/right pane click-to-focus when mouse mode is active.
  - Resolve whether `ui.mouse` should default to `true` (with `Option`/`Shift`+drag or `:mouse off` / `--mouse=false` for native selection) or stay opt-in `false` with clearer in-UI discoverability.
- **Reliable Kopilot & Workspace Scrolling**:
  - Handle `tea.MouseWheelMsg` per hovered region (left canvas cursor/scroll, Kopilot transcript scrollback, or active overlay scroll).
  - Allow `Up` / `Down` in `FocusChat` to scroll the Kopilot transcript when the composer is empty (or at the top/bottom line boundary of a multi-line draft), alongside `PgUp` / `PgDn` / `Ctrl+U` / `Ctrl+D`.
  - Clamp `chatScrollBack`, `scrollOffset`, and `overlayScroll` strictly to rendered `[0..maxBack]` / `[0..maxOffset]` bounds so `PgDn` / `k` / `Up` respond immediately without draining overshoot.
  - Display a concise Kopilot scroll-position indicator when scrolled above the bottom, and document Kopilot scroll bindings in `?` Help.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs and platform engineers using `cmd/kais-tui` for cluster triage, log inspection, and multi-turn Kopilot conversations.
- **Affected Systems / Services**:
  - `internal/tui/views.go`, `internal/tui/model.go`, `internal/tui/keymap.go`, `internal/tui/overlay.go`, `internal/tui/commands.go`
  - `cmd/kais-tui/root.go` and `kaiscore/pkg/config/{config.go,loader.go,schema/kais.v1alpha1.json}` (if `ui.mouse` default changes)
  - `internal/tui/*_test.go`, `cmd/kais-tui/*_test.go`, and `docs/FEATURE-MAP.md`
- **Third-Party Dependencies**: Zero new third-party dependencies (Bubble Tea v2, Bubbles v2, and Lip Gloss v2 only).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Preserve strict SGR-only terminal sanitization (`SanitizeMultiline`, `StripNonSGR`, zero non-SGR escape sequences or terminal queries) across wrapped log lines and scroll indicators.
  - Keep `SafeProjection` allowlist redaction and `observe` (read-only) policy defaults intact.
- **Architectural & Performance**:
  - Preserve all `.golangci.yml` `depguard` firewalls (`kaiscore` isolation, `k8s.io/*` boundary, `adk`/`genai` encapsulation).
  - Keep session-scoped TUI layout/wrap/mouse state strictly in memory (zero writes to `kais.yaml` or kubeconfig).
  - Retain native terminal copy/paste escape hatches (`Option`/`Shift`+drag when mouse mode is active, plus `:mouse off` / `--mouse=false`).
- **Out of Scope**:
  - Horizontal log panning or interactive horizontal scrollbars.
  - Persisting wrap mode, split ratio, or mouse mode preferences to `kais.yaml` on disk.
  - Backend live log-follow (`tail -f`) streaming changes in `kaiscore/pkg/k8s` or `pkg/orchestrator`.
  - Adding external TUI widget libraries or `go.mod` dependency changes.

---

## 5. Open Questions & Resolved Decisions

1. **Resolved (`ui.mouse` default = `true`)**: `ui.mouse` defaults to `true` in `kais.yaml` / `cmd/kais-tui` (`--mouse` default `true`) so mouse divider drag, pane click-to-focus, and wheel scroll work out of the box; `Option`/`Shift`+drag, `--mouse=false`, `ui.mouse: false`, and `:mouse off` preserve native terminal text selection.
2. **Resolved (Default wrapping + `w` toggle)**: Left-pane log views (`renderLogAnomaly` and `renderPerformanceCanvas` `Summary:` / `Log Samples:`) AND `d`/`y` detail/YAML views (`renderDetailYAML`) wrap by default (`CanvasState.NoWrap == false`), toggleable via `w` (`ActionToggleWrap`, matching `k9s`).
3. **Resolved (Boundary-aware `Up`/`Down` in `FocusChat`)**: Bare `Up`/`Down` in `FocusChat` scrolls the Kopilot transcript when the composer is empty OR when the cursor sits on the top/bottom visual row of a multi-line/soft-wrapped draft (`Line()` + `LineInfo().RowOffset`/`Height`), leaving `j`/`k` and interior draft navigation inside `m.chatInput`.
4. **Resolved (Wheel step & pane focus)**: `tea.MouseWheelMsg` scrolls by `3` lines per wheel tick per hovered region (overlay, Kopilot drawer without stealing focus, or left canvas cursor/scroll), and left-clicking inside the left or right workspace pane body focuses `FocusCanvas` or `FocusChat`.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Approved & Prioritized by @cc4i (2026-12-05)
- **Ready for Stage 2 (Design)**: [`docs/specs/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-design.md`](../specs/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-design.md)
