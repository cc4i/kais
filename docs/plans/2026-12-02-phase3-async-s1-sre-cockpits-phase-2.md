---
slug: phase3-async-s1-sre-cockpits
kind: plan
status: shipped
parent: docs/specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md
shipped: 0f24e75
---

# Plan: Persistent 3-Row Top Header with Always-Visible `KAIS` Logo, Version & `by CC` (`Milestone 004 / Phase 2`)

**Linked Spec**: [`docs/specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md`](../specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-02  
**Status**: Shipped (`0f24e75`)

---

## 1. Scope

- Replace the 2-row header with a k9s-style persistent 3-row top header (`width >= 96 && height >= 16`) pinning the geometric `KAIS` logo, `⎈ KAIS`, build version (`v0.2.0-dev`), and `by CC` on the top right across all views while falling back cleanly on compact viewports (`< 96` cols or `< 16` rows).
- Inject `main.version` (`v0.2.0-dev`) via `Makefile` `-ldflags` into `cmd/kais-tui` (`--version` and `tui.Options.Version`).

## 2. Execution Steps (TDD)

- [x] **Step 1 (Red)**: Add failing tests in `internal/tui/model_test.go`, `internal/tui/views_test.go`, and `cmd/kais-tui/root_test.go` asserting persistent 3-row header logo/version/`by CC` rendering, compact fallback bounds, `DefaultVersion` fallback, and `kais --version` output; confirm failure.
- [x] **Step 2 (Green)**: Update `Makefile`, `cmd/kais-tui/root.go`, `internal/tui/views.go`, `internal/tui/overlay.go`, and `internal/tui/model.go` (Option A 3-row persistent header, `renderKaisHeaderLogo`, updated `renderKaisLogo` with version + `by CC`, duplicate logo removal from narrow Kopilot welcome pane).
- [x] **Step 3 (Refactor & Verify)**: Run `go test -count=5 -race`, coverage check, `make format`, `make docs-index`, `make verify`, `make eval`, `make audit`, `make check-bands`, `make build`, `make build-cli`, and `make cover`.
- [x] **Step 4 (Ship)**: Update `docs/FEATURE-MAP.md` and create Commit 1 (code + docs) followed by docs-only Commit 2 (`status: shipped`, `shipped: <sha>`).

## 3. Proof of Correctness

- [x] `make verify && make eval && make audit && make check-bands && make build && make build-cli && make cover` exits `0`.
- [x] `./bin/kais --version` prints `v0.2.0-dev` and `internal/tui` / `cmd/kais-tui` pass `go test -count=5 -race` with `>= 80%` coverage.
