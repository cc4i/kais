---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: c1d9468
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: Declare Explicit Homebrew Cask `zap.trash` Paths

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-12  
**Status**: Shipped

---

## 1. Problem & Strategy (`Red -> Green -> Refactor -> make verify`)

Omitting `zap:` under `homebrew_casks` in `.goreleaser.yaml` causes GoReleaser `v2.20+` to emit `zap :not_required` in `Casks/kais.rb`. Homebrew versions `< 7.0.11` reject `zap :not_required` with `invalid 'zap' stanza: wrong number of arguments (given 2, expected 1)`, while `kais` persists configuration and state in `~/.config/kais` and `~/.local/state/kais`.

- *Red*: Update `TestGoReleaserV2SchemaSizeGuardAndCaskSteps` in `cmd/kais-tui/release_pipeline_test.go` to require `zap.trash` containing `~/.config/kais` and `~/.local/state/kais`, and confirm it fails against the current `.goreleaser.yaml`.
- *Green*: Add `zap.trash` (`~/.config/kais`, `~/.local/state/kais`) to `.goreleaser.yaml` and confirm `TestGoReleaserV2SchemaSizeGuardAndCaskSteps` passes.
- *Refactor*: Update `docs/FEATURE-MAP.md` and regenerate `docs/INDEX.md`, verify `make verify && make eval && make check-bands`, and ship via PR with `--merge`.

---

## 2. File Change Map

| Target | Change |
| :--- | :--- |
| `.goreleaser.yaml` | Add `homebrew_casks[].zap.trash` (`~/.config/kais`, `~/.local/state/kais`) |
| `cmd/kais-tui/release_pipeline_test.go` | Assert `zap.trash` contains `~/.config/kais` and `~/.local/state/kais` |
| `docs/FEATURE-MAP.md` | Document `zap.trash` under Milestone 007 release automation |
| `docs/INDEX.md` | Regenerate index for new plan via `make docs-index` |

---

## 3. Execution Tasks

- [x] Add `zap.trash` assertions to `cmd/kais-tui/release_pipeline_test.go` (Red)
- [x] Configure `zap.trash` (`~/.config/kais`, `~/.local/state/kais`) in `.goreleaser.yaml` (Green)
- [x] Update `docs/FEATURE-MAP.md` and regenerate `docs/INDEX.md`
- [x] Run `make verify && make eval && make check-bands`
