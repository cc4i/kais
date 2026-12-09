---
slug: daily-driver-scale-remote-accelerators
kind: plan
status: shipped
shipped: 358710a
parent: docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md
---

# Plan: Remove the KAIS Logo Card from the `?` Keyboard Shortcuts Overlay

**Linked Spec**: [`docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md`](../specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md)  
**Date**: 2026-12-09  
**Status**: Shipped (`358710a`, 2026-12-09)

## 1. Problem

`buildHelpOverlayLines` (`internal/tui/overlay.go`) draws the block-glyph KAIS logo card (`renderKaisLogo`, `internal/tui/views.go`) at the top-right of the `?` overlay (wide layout) or beside the first rows (narrow layouts). It duplicates the persistent header wordmark and pushes the command reference down.

## 2. Settled Design

- Drop the logo card from all three help layouts (`innerW >= 92`, `>= 78`, `>= 74`). The wide layout's right column starts directly with `RenderHelpCommands`.
- Keep the version and credit as plain text in the overlay subtitle: `kais <version> by CC · Mode-aware zero-collision k9s + Kopilot keybindings`, with `nonEmpty(SanitizeInline(version), DefaultVersion)` (same sanitization and fallback as today).
- Delete the now-unused `renderKaisLogo`. The header wordmark (`renderKaisHeaderLogo`) is unchanged.

## 3. File Change Map

| Path | Change Type | Purpose |
| :--- | :--- | :--- |
| `internal/tui/overlay.go` | Modify | Remove logo placement from `buildHelpOverlayLines`; version + credit move into the subtitle. |
| `internal/tui/views.go` | Modify | Delete unused `renderKaisLogo`. |
| `internal/tui/overlay_model.go` | Modify | Use the shared `helpOverlaySubtitle` and new `buildHelpOverlayLines` signature in the live overlay path. |
| `internal/tui/keymap_test.go` | Modify | Check right-column command entries across the scroll range (column is shorter without the logo). |
| `internal/tui/views_test.go` | Modify | Assert no logo glyph rows in the `?` overlay at wide/medium/narrow sizes; keep version, credit, fallback, and sanitization assertions. |
| `docs/FEATURE-MAP.md`, `docs/INDEX.md` | Modify | Surface map + index. |

## 4. Execution Groups (TDD: Red -> Green -> Refactor)

- [x] **Group 1 (Red -> Green -> Refactor)**: Add the no-logo assertion (Red), remove the logo and move version/credit to the subtitle (Green), delete `renderKaisLogo` (Refactor). Run `make verify`.
- [x] **Group 2 (Proof)**: `make format && make docs-index && make verify && make eval && make build`; commit; stamp `shipped`.

## 5. Risks & Mitigations

| Risk | Mitigation |
| :--- | :--- |
| Version disappears from the help overlay. | Version + `by CC` stay in the subtitle with existing sanitization tests. |
| Narrow subtitle clipping. | `renderOverlayBox` already clips the subtitle to width; version is first so it survives clipping. |

## 6. Proof Commands

```bash
make format
make docs-index
make verify
make eval
make build
```
