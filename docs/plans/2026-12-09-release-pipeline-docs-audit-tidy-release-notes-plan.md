---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: 3a5e694
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: Deduplicate Release Notes via GitHub PR Changelog & Polish Release Footer

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-09  
**Status**: Shipped

---

## 1. Problem & Strategy (`Red -> Green -> Refactor -> make verify`)

Merging PRs with `gh pr merge --merge` preserves `shipped: <sha>` ancestry on `main`, so GitHub records both the branch commit and a merge commit whose body repeats the Conventional Commit PR title. `release-please` default mode parses both commits, producing duplicate bullets with two different hashes and bare release notes lacking PR/author attribution, install commands, or SLSA verification steps.

- *Red*: `release-please-config.json` uses the default commit parser (`changelog-sections`), `.github/release.yml` and `.github/workflows/pr-labeler.yml` do not exist, `.github/workflows/release.yml` omits a post-publish release-notes footer, and `CHANGELOG.md` contains duplicated merge/branch entries across `v0.2.1`–`v0.6.0`.
- *Green*: Switch `release-please-config.json` to `"changelog-type": "github"`, add `.github/release.yml` category/exclusion rules, add `.github/workflows/pr-labeler.yml` (least-privilege PR title labeler), append an idempotent Homebrew + checksum + SLSA verification footer in `.github/workflows/release.yml`, deduplicate `CHANGELOG.md`, and add offline regression assertions in `cmd/kais-tui/release_pipeline_test.go`.
- *Refactor*: Update `docs/FEATURE-MAP.md` and `docs/INDEX.md`, verify `GOPROXY=off make verify && GOPROXY=off make eval && make check-bands`, ship Two-Commit PR to `main` via `gh pr merge --merge`, and polish live GitHub Releases `v0.2.1`–`v0.6.0`.

---

## 2. File Change Map

| Target | Change |
| :--- | :--- |
| `release-please-config.json` | Set `"changelog-type": "github"` and drop `changelog-sections` |
| `.github/release.yml` | Add GitHub native release-notes categories and bot/label exclusions |
| `.github/workflows/pr-labeler.yml` | Auto-apply managed labels from Conventional Commit PR titles |
| `.github/workflows/release.yml` | Append idempotent Install/Upgrade & SLSA verification footer in `publish` |
| `CHANGELOG.md` | Deduplicate historical `v0.2.1`–`v0.6.0` entries and link PRs `#8`–`#21` |
| `cmd/kais-tui/release_pipeline_test.go` | Assert `changelog-type: github`, `.github/release.yml`, `pr-labeler.yml`, and release footer |
| `docs/FEATURE-MAP.md` & `docs/INDEX.md` | Update Milestone 007 release notes automation details and regenerate index |

---

## 3. Execution Tasks

- [x] Switch `release-please-config.json` to `"changelog-type": "github"` and add `.github/release.yml` + `.github/workflows/pr-labeler.yml`
- [x] Add idempotent Install/Upgrade & SLSA verification footer step to `.github/workflows/release.yml` and deduplicate `CHANGELOG.md`
- [x] Update `cmd/kais-tui/release_pipeline_test.go` and `docs/FEATURE-MAP.md` + `docs/INDEX.md`
- [x] Run `GOPROXY=off make verify && GOPROXY=off make eval && make check-bands`, ship Two-Commit PR to `main` (`--merge`), verify `PR Labeler`, and polish live releases `v0.2.1`–`v0.6.0`
