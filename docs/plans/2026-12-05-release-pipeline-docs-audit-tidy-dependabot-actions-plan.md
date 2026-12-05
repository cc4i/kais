---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: c79bbea
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: Unpin `@v2` GitHub Action Assertions for Dependabot Compatibility (`#1`–`#5`)

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-05  
**Status**: Shipped

---

## 1. Problem & Strategy (`Red -> Green -> Refactor -> make verify`)

Dependabot PRs `#1`–`#5` (`actions/checkout@v7`, `actions/attest-build-provenance@v4`, `actions/setup-python@v7`, `actions/create-github-app-token@v3`, and `actions/setup-go@v7`) failed CI because they branched before PR `#7` fixed stale `docs/INDEX.md` and `golangci-lint v2` errors, and PRs `#2` and `#4` conflict with exact `@v2` substring assertions in `evals/eval-config.json` and `cmd/kais-tui/release_pipeline_test.go`.

- *Red*: `eval-release-workflows` (`evals/eval-config.json`) and `TestReleasePipelineWorkflows` (`cmd/kais-tui/release_pipeline_test.go`) require literal `actions/attest-build-provenance@v2` and `actions/create-github-app-token@v2` strings, blocking major-version Dependabot updates that resolve Node.js 20 deprecation warnings.
- *Green*: Relax both assertions to major-version-agnostic `@v` prefixes, refresh the Tier 3 SHA-256 lock in `evals/manifest.json`, and document the change in `docs/FEATURE-MAP.md`.
- *Refactor*: Run `make docs-index && make verify && make eval && make check-bands`, ship Two-Commit onto `main`, and trigger `@dependabot rebase` across PRs `#1`–`#5`.

---

## 2. File Change Map

| Target | Change |
| :--- | :--- |
| `evals/eval-config.json` | Change `actions/attest-build-provenance@v2` and `actions/create-github-app-token@v2` checks to `@v` prefix matches |
| `evals/manifest.json` | Update `evals/eval-config.json` SHA-256 dataset lock digest |
| `cmd/kais-tui/release_pipeline_test.go` | Change `actions/create-github-app-token@v2` and `actions/attest-build-provenance@v2` assertions to `@v` prefix matches |
| `docs/FEATURE-MAP.md` & `docs/INDEX.md` | Note major-version-agnostic GitHub Action assertions in Sections 2 and 4; regenerate index |

---

## 3. Execution Tasks

- [x] Relax `@v2` action assertions in `evals/eval-config.json` and `cmd/kais-tui/release_pipeline_test.go` to `@v`
- [x] Refresh `evals/manifest.json` SHA-256 lock and update `docs/FEATURE-MAP.md` (`2de8794` for Commit 1; `<commit1-sha>` for Commit 2)
- [x] Verify `make docs-index && GOPROXY=off make verify && GOPROXY=off make eval && make check-bands` pass
- [x] Ship Two-Commit PR to `main`, merge (`--merge`), trigger `@dependabot rebase` on PRs `#1`–`#5`, and verify all 5 pass CI
