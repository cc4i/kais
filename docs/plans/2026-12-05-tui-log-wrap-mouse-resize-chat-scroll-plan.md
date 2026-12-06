---
slug: tui-log-wrap-mouse-resize-chat-scroll
kind: plan
status: shipped
shipped: 5b37fd4
parent: docs/specs/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-design.md
---

# Plan: TUI Log Line Wrapping, Mouse Divider Resize & Kopilot Transcript Scrolling (Milestone `009`)

**Linked Spec**: [`docs/specs/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-design.md`](../specs/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-05  
**Status**: Shipped

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone `009` end-to-end across `kaiscore/pkg/config`, `cmd/kais-tui`, and `internal/tui`: default-on `ui.mouse: true` (`--mouse=false`/`ui.mouse: false`/`:mouse off` opt-outs intact), rounded divider drag & pane click-to-focus, width-aware indentation-preserving line wrapping (`w` toggle) for logs/performance samples/`d`/`y` detail/YAML, hover-region `tea.MouseWheelMsg` (`3` lines/tick), boundary-aware `Up`/`Down` arrow scrolling in `FocusChat`, tight scroll bounds clamping, `Session: <id> · ↑<back>` indicator, and `?` Help documentation.
- **Strategy**: Vertical-slice Behavioral TDD (`Red -> Green -> Refactor -> make verify`) across 4 sequential Execution Groups with zero new `go.mod` dependencies, zero `.golangci.yml` relaxations, and zero unresolved design decisions.
- **Estimated Execution Groups**: 4 sequential groups.

---

## 2. File Change Map

All Go and schema files below are `Modify` (zero new or deleted source files).

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/config/schema/kais.v1alpha1.json` | Modify | Change `properties.ui.properties.mouse.default` from `false` to `true` |
| `kaiscore/pkg/config/loader.go` | Modify | Initialize `UI: UIConfig{Mouse: true}` inside `defaultConfig()` |
| `kaiscore/pkg/config/loader_test.go` | Modify | Update `TestLoadUIMouseAndInvalidAirgapURLSanitization` default expectations (`true`) and add explicit `ui.mouse: false` coverage |
| `cmd/kais-tui/root.go` | Modify | Register `--mouse` CLI flag with default `true` preserving explicit `cmd.Flags().Changed("mouse")` override |
| `cmd/kais-tui/root_test.go` | Modify | Update `TestRootMouseFlagAndConfigPrecedence` default expectation (`tea.MouseModeCellMotion`) and assert `ui.mouse: false`, `--mouse=false`, `--mouse` |
| `internal/tui/keymap.go` | Modify | Add `ActionToggleWrap` (`w`), `ActionChatArrowUp` (`up`), `ActionChatArrowDown` (`down`); update `HelpSections` collapsing `Chip1..4` to `1..4` (`action chips 1-4`) and adding `w` + Kopilot scroll keys (`len(bodyLines) == 39 <= 40`) |
| `internal/tui/keymap_test.go` | Modify | Update `FocusChat` (`up`/`down` -> `ActionChatArrowUp`/`ActionChatArrowDown`, `w` -> `ActionDelegateInput`), `FocusCanvas` (`w` -> `ActionToggleWrap`), and `FocusCommand`/`FocusFilter` (`w` -> `ActionDelegateInput`) |
| `internal/tui/views.go` | Modify | Add `CanvasState.NoWrap bool`; implement `wrapTextPreserveIndent(text, width)` preserving indent (`<= width/3`) and breaking long unspaced tokens & wide runes via `lipgloss.Width`; apply pre-styled after sanitization in `renderLogAnomaly`, `renderPerformanceCanvas`, and `renderDetailYAML` |
| `internal/tui/views_test.go` | Modify | Add wrapping, CJK rune, ANSI/OSC hygiene, `NoWrap: true`, narrow/zero width, and `HelpOverlay` `96x12`/`80x24` coverage |
| `internal/tui/model.go` | Modify | Add `wrapLines bool` (`true` default), `mouseWheelStep = 3`, `nowrap` badge, rounded divider drag `(msg.X*100+avail/2)/avail`, pane click-to-focus, `handleMouseWheel`, `canScrollChatArrow(up bool)`, shared bounds helpers (`canvasMaxScrollOffset`, `kopilotViewportMetrics`, `overlayMaxScrollOffset`, `clampAllScrollOffsets`), and `Session: <id> · ↑<back>` indicator |
| `internal/tui/model_test.go` | Modify | Update mouse default/wheel expectations in `TestModelSplitResizeMouseAndFramedHeader`; add unit/integration tests for rounded drag, click-to-focus, wheel hover routing, `FocusChat` boundary + soft-wrap `Up`/`Down`, zero overshoot on `PgUp`/`G`/`k`, `w` wrap toggle, and `↑N` indicator |
| `docs/FEATURE-MAP.md`, `docs/INDEX.md`, `docs/plans/00-ROADMAP.md` | Modify | Document Milestone `009` surface updates, stamp shipped SHA in Commit 2, regenerate `docs/INDEX.md`, and advance roadmap status |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Config & CLI `ui.mouse` Default (`true`) (TDD)
- [x] **Step 1.1 (Red)**: Update `TestLoadUIMouseAndInvalidAirgapURLSanitization` in `kaiscore/pkg/config/loader_test.go` and `TestRootMouseFlagAndConfigPrecedence` in `cmd/kais-tui/root_test.go` to expect `UI.Mouse == true` and `tea.MouseModeCellMotion` when `ui.mouse`/`--mouse` are omitted, plus explicit `ui.mouse: false` and `--mouse=false` cases. Verify failure (`make test` fails on those assertions).
- [x] **Step 1.2 (Green)**: Update `kaiscore/pkg/config/schema/kais.v1alpha1.json` (`"default": true`), `kaiscore/pkg/config/loader.go` (`defaultConfig()` `UI: UIConfig{Mouse: true}`), and `cmd/kais-tui/root.go` (`BoolVar(&flags.mouse, "mouse", true, ...)`). Verify affected packages pass.
- [x] **Step 1.3 (Refactor & Verify)**: Run `GOPROXY=off make verify` (with `golangci-lint` on `PATH`) and confirm zero lint/vet/test issues.

### Execution Group 2: Width-Aware Line Wrapping, Keymap Actions & `?` Help Budget (TDD)
- [x] **Step 2.1 (Red)**: Add unit tests in `internal/tui/views_test.go` covering `ViewLogAnomaly` (metrics header, `ERROR CLUSTERS` inside `renderBoxCard`, `Scrubbed Log Tail:` with long JSON/URLs, 4-space indentation cap, CJK double-width runes, ANSI/OSC sequences), `ViewPerformanceCanvas` (`Summary:` & `Log Samples:`), `TableSubModeDetailYAML` (`d`/`y`), `NoWrap: true`, and degenerate `width <= 24`; update `internal/tui/keymap_test.go` (`w` -> `ActionToggleWrap` in `FocusCanvas`, `up`/`down` -> `ActionChatArrowUp`/`ActionChatArrowDown` in `FocusChat`, `w` delegated in text modes); extend `TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays` to assert `w` and Kopilot scroll bindings. Verify Red failure.
- [x] **Step 2.2 (Green)**: Add `ActionToggleWrap`, `ActionChatArrowUp`, `ActionChatArrowDown`, `ToggleWrap` (`w`), `ChatScrollUp`, `ChatScrollDown`, and compact `HelpSections` (`<= 40` body lines) in `internal/tui/keymap.go`; implement `CanvasState.NoWrap` and `wrapTextPreserveIndent(text, width)` in `internal/tui/views.go` and apply after `SanitizeMultiline`/`SanitizeInline` and before `lipgloss.Style.Render` across `renderLogAnomaly`, `renderPerformanceCanvas`, and `renderDetailYAML`. Verify `views_test.go` and `keymap_test.go` pass.
- [x] **Step 2.3 (Refactor & Verify)**: Confirm zero infinite-loop edge cases for narrow widths and run `GOPROXY=off make verify`.

### Execution Group 3: Rounded Mouse Drag, Click-to-Focus, Wheel Scroll & Boundary Chat Arrows (TDD)
- [x] **Step 3.1 (Red)**: Add tests in `internal/tui/model_test.go` (and update `TestModelSplitResizeMouseAndFramedHeader` where `MouseWheelMsg` now scrolls by `3` when enabled and is ignored when `:mouse off`) covering: rounded divider drag `(msg.X*100 + avail/2)/avail`, left/right pane click-to-focus preserving unsent draft and respecting top-bar hitboxes and modal overlays, hovered `MouseWheelMsg` across `OverlayPayload`/`OverlayHelp`, Kopilot drawer (without stealing focus), and left canvas (tables/graph/logs/detail), plus `FocusChat` bare `Up`/`Down` on empty composer, interior draft rows (`ActionDelegateInput`), top/bottom visual rows of multi-line/soft-wrapped drafts (`Line()` / `LineInfo()`), and literal `j`/`k` input. Verify Red failure.
- [x] **Step 3.2 (Green)**: Wire `wrapLines` (`true` default), `ActionToggleWrap`, `nowrap` badge, rounded divider drag, pane click-to-focus, `handleMouseWheel` (`mouseWheelStep = 3`), `canScrollChatArrow(up bool)`, and `ActionChatArrowUp`/`ActionChatArrowDown` in `internal/tui/model.go`. Verify `internal/tui` tests pass.
- [x] **Step 3.3 (Refactor & Verify)**: Extract clean layout/hit-region helpers avoiding duplicated geometry logic and run `GOPROXY=off make verify`.

### Execution Group 4: Tight Bounds Clamping, `↑N` Indicator, Surface Map & Full Proof (TDD)
- [x] **Step 4.1 (Red)**: Add tests in `internal/tui/model_test.go` asserting repeated `PgUp` stops at `maxBack` so the first `PgDn` moves immediately, `G` -> `k` in scrollable canvas and overlays reverses on the first `k`/`Up` (no `1 << 20` overshoot), `WindowSizeMsg`/drawer/`w` toggles clamp stale offsets, and `Session: <id> · ↑<back>` renders when scrolled above bottom and clears when returned to `0`. Verify Red failure.
- [x] **Step 4.2 (Green)**: Implement shared viewport/bound helpers (`canvasViewportDims`, `canvasMaxScrollOffset`, `kopilotViewportMetrics`, `overlayMaxScrollOffset`, `clampAllScrollOffsets`) and `Session: <id> · ↑<back>` formatting inside `internal/tui/model.go`, eliminating all `1 << 20` and unclamped `+= 5` assignments. Verify all tests pass.
- [x] **Step 4.3 (Docs, Governance & Full Proof)**: Update `docs/FEATURE-MAP.md`, tick plan tasks, update `docs/plans/00-ROADMAP.md`, regenerate `docs/INDEX.md`, run `GOPROXY=off make verify && GOPROXY=off make eval && make check-bands && (cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./...) && GOPROXY=off GOOS=windows go vet ./... && python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`, and ensure uncapped `golangci-lint` reports `0 issues.` across both modules.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| `HelpSections` expansion pushes `OverlayHelp` past 40 lines, breaking compact `96x12` / `80x24` layout assertions | High | Collapse `Chip1..4` (`1..4` -> `"action chips 1-4"`) to free 3 lines while adding `w` and Kopilot scroll keys (`len(bodyLines) == 39 <= 40`), verified by `TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays`. |
| `wrapTextPreserveIndent` loops infinitely or overflows on wide CJK runes when `width <= 1` or token contains wide runes | High | Cap indent `<= width/3`, enforce at least 1 rune progress per emitted line when `width >= 2`, and cleanly skip/terminate when `width <= 0`, tested in `views_test.go`. |
| SGR styling or OSC sequences split across wrapped lines corrupting terminal output | High | Always run `SanitizeMultiline`/`SanitizeInline` before `wrapTextPreserveIndent`, and apply `lipgloss.Style.Render` strictly per wrapped output line afterward. |
| Divergence between CLI `--mouse` default (`true`) and direct `tui.Options{}` zero-value (`MouseEnabled: false`) in tests | Medium | Keep `tui.Options.MouseEnabled bool` explicit per spec §3.5 so direct `NewModel(tui.Options{})` unit tests remain isolated while `cmd/kais-tui` and `kaiscore/pkg/config` default `true`; verify both paths with tests. |
| Scroll clamping math drifts from rendered `View()` viewport height (`renderOverlayBox` vs `overlayMaxScrollOffset`, `renderKopilotInner` vs `kopilotViewportMetrics`) | Medium | Compute both `View()` rendering and `Update()` bounds clamping from shared pure helper functions (`kopilotViewportMetrics`, `canvasViewportDims`, `overlayBodyHeight`). |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `GOPROXY=off make verify` exits code `0` (includes `golangci-lint` `0 issues.` across both Go modules, `-race` unit/integration tests, `check_docs_chain.py`, `check_feature_map.py`, zero `TODO`/`FIXME` stubs).
- [x] **Command**: `GOPROXY=off make eval` exits code `0` (`47/47` regression checks, SHA-256 dataset lock, `3/3` mutant graders caught).
- [x] **Command**: `make check-bands && (cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./...) && GOPROXY=off GOOS=windows go vet ./...` exits code `0`.
- [x] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits code `0`.

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `REVIEW.md` Pre-Implementation Validation Gate. Every confirmed Important from spec/plan validation maps to a named test that must pass before `status: shipped`.

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `help-overlay-40-line-budget` | Pre-Review | Step 2.1 | `TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays` | [x] |
| `textarea-softwrap-row-boundary` | Pre-Review | Step 3.1 | `TestModelChatArrowScrollBoundaryAndSoftWrap` | [x] |
