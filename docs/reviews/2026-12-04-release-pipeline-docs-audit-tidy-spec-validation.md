---
slug: release-pipeline-docs-audit-tidy
kind: report
status: final
---

# Spec Validation Report: Milestone `007` — Automated Release Pipeline, Changelog, Homebrew Tap, Markdown Audit & Pre-Publish Repo Tidy-Up

**Target Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Linked Intent**: [`docs/intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md`](../intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md)  
**Panel**: 3 Independent Read-Only Skeptics (`s07-skeptic-rel`: Release Pipeline / GoReleaser v2 / `release-please` v4 / SLSA / Homebrew Cask / Version Wiring; `s07-skeptic-docs`: Full `*.md` Audit / Immutability / Hygiene / Link Integrity; `s07-skeptic-gov`: SDLC Governance / Evals / CI Workflows / Firewalls / Local `main` Consolidation)  
**Date**: 2026-12-04  
**Verdict**: **PASSED (3-of-3 unanimous APPROVED on Round 2 ≤ 3, 0 Blockers, 0 remaining Importants)**

---

## 1. Round-by-Round Vote Summary

| Round | `s07-skeptic-rel` (Release / Tooling) | `s07-skeptic-docs` (Docs Audit / Hygiene) | `s07-skeptic-gov` (Governance / Evals / Git) | Blockers Raised | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | REJECTED (3 Blockers, 5 Importants, 3 Nits) | REJECTED (1 Blocker, 2 Importants, 3 Nits) | REJECTED (2 Blockers, 5 Importants, 4 Nits) | 6 deduplicated | Revise spec |
| Round 2 | **APPROVED** (0 Blockers, 0 Importants, 2 Nits) | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **0** | **PASSED (3/3 unanimous)** |

*(Both Round 2 non-blocking Nits from `s07-skeptic-rel` — verifying `syft version` with `PATH="$SYFT_DIR:$PATH"` inside the `$GITHUB_PATH` export step, using `version: '~> v2'` instead of `'~> v2.19'` on `goreleaser-action@v6`, and using POSIX `_` placeholder in `sh -c '...' _ "{{ .Path }}"` — were folded in on Spec promotion.)*

---

## 2. Resolved Blockers Across Rounds 1–2

1. **B1 (`s07-skeptic-docs` — Linuxbrew Home Path Regex Collision with `artifact-integrity.yml:45`)**: Literal Linuxbrew prefix path in Spec §3.3.3 matched `.github/workflows/artifact-integrity.yml:45`'s home-path grep (`/(Users|home)/...`), which would break CI on every push and Release PR. Replaced with non-matching prose in `docs/specs/` (keeping the actual path solely inside `.github/workflows/release.yml`, outside `docs/`) and verified 0 matches via `git grep --untracked`.
2. **B2 (`2/3` overlap: `s07-skeptic-gov` B2 + `s07-skeptic-rel` N3 — `commit-lint.yml` `GITHUB_TOKEN` / Job Name & Branch Protection Check Names)**: Mandated `env: GITHUB_TOKEN: ${{ secrets.GITHUB_TOKEN }}` and explicit job `name: Semantic PR Title` in `.github/workflows/commit-lint.yml`, and updated §5 Step 3 branch protection to exact emitted check names (`Docs & SDLC Gates (zero-dependency)`, `Verify Artifact Chain, Firewall & Go Suite`, `Semantic PR Title`).
3. **B3 (`2/3` overlap: `s07-skeptic-rel` B2 + `s07-skeptic-gov` I2 — `golangci/golangci-lint-action@v7` + Invalid `skip-build: true`)**: Upgraded both `.github/workflows/release.yml` (`verify-release`) and `.github/workflows/artifact-integrity.yml:70-74` to `golangci/golangci-lint-action@v9` (`version: v2.13.2`, `install-only: true`) with explicit `command -v golangci-lint` assertion before `make verify`.
4. **B4 (`s07-skeptic-rel` B1 — `anchore/sbom-action/download-syft@v0` Does Not Export `syft` to `$GITHUB_PATH`)**: Added `id: download-syft`, exported `dirname "${{ steps.download-syft.outputs.cmd }}"` to `$GITHUB_PATH`, and verified `PATH="$SYFT_DIR:$PATH" syft version` before invoking GoReleaser v2.
5. **B5 (`s07-skeptic-rel` B3 — `smoke-test` Substring Match False-Passes on `v0.2.0-dev`)**: Changed `smoke-test` assertions to exact equality (`[ "$(kais --version)" = "kais version ${TAG}" ]` and `[ "$(kais-cli --version)" = "kais-cli version ${TAG}" ]`) with Linuxbrew `shellenv` active in the same step.
6. **B6 (`s07-skeptic-gov` B1 — Agent `git push -u origin main` Blocked by `agent_guard.py:628-633`)**: Updated Flow B and §5 Runbook so the human maintainer executes `git push -u origin main` directly outside agent hooks while keeping `.sdlc/scripts/agent_guard.py` strictly untouched.

---

## 3. Carry-Over Red Tests & Checks for Stage 2b Plan (`Validation Carry-Over`)

Per `docs/REVIEW.md`, all confirmed Importants map to named behavioral Red tests/checks in the Stage 2b Plan (`status: draft`) that must pass before `status: shipped`:

| Carry-Over ID | Source | Surface / Package | Required Behavioral Red Test / Check |
| :--- | :--- | :--- | :--- |
| `CO-1` | `REL-I1`, `GOV-I4` | `.github/workflows/release.yml` | `check_release_workflow_tokens_fork_guard_and_syft_path` (verifies `github.repository == 'cc4i/kais'`, explicit App token `permission-contents`/`permission-pull-requests`, fail-fast empty token checks removing `\|\| github.token`, `download-syft` -> `$GITHUB_PATH`, `golangci@v9` `install-only: true`, and exact `--version` equality in `smoke-test`) |
| `CO-2` | `REL-I2`, `REL-I5` | `.goreleaser.yaml` | `check_goreleaser_v2_schema_size_guard_and_cask_steps` (verifies `version: 2`, `mode: keep-existing`, `replace_existing_artifacts: true`, `changelog.disable: true`, `kais-cli` `GOWORK=off` + `sh -c '...' _ "{{ .Path }}"` `< 36700160` byte guard, `formats: [tar.gz]`, `sboms` `syft` `spdx-json`, and `homebrew_casks` `binaries: [kais, kais-cli]` + `hooks.post.install_steps` `xattr` on both binaries) |
| `CO-3` | `REL-I3` | `Makefile` | `check_makefile_version_ldflags_and_snapshot_missing_syft` (verifies `build-cli` and `build` pass `-trimpath` + `-X main.version=$(VERSION)`, `release-snapshot` handles missing `goreleaser` with `>= v2.19` hint and auto-appends `--skip=sbom` when `syft` is absent, and `init`/`clean` hygiene) |
| `CO-4` | `REL-I4` | `scripts/release.sh` | `check_release_sh_verify_path_and_messaging` (verifies `scripts/release.sh` invokes `./.sdlc/scripts/verify.sh`, validates `--dry-run` / invalid semver exit codes, and does not claim manual tag pushes trigger `release.yml`) |
| `CO-5` | `GOV-I1` | `evals/eval-config.json`, `evals/manifest.json` | `check_m007_evals_manifest_bump_safe_and_anchored_hygiene` (verifies `make eval` passes with `.release-please-manifest.json` temporarily mutated to `"0.2.0"`, anchored `eval-release-docs-hygiene` rejects stale `./scripts/verify.sh` while allowing `.sdlc/scripts/verify.sh`, and `evals/manifest.json` SHA-256 + 3/3 mutants pass) |
| `CO-6` | `GOV-I2`, `GOV-I3` | `.github/workflows/*.yml` | `check_all_workflows_least_privilege_golangci_v9_and_paths` (verifies every `.github/workflows/*.yml` parses as valid YAML, declares explicit `permissions:`, has zero `skip-build` / `pull_request_target` / `.gemini/**` / bare `REVIEW.md` paths, and `commit-lint.yml` defines `Semantic PR Title` + `GITHUB_TOKEN`) |
| `CO-7` | `GOV-I5` | `.sdlc/scripts/check_agents_md.py`, `.gitignore`, `README.md` | `check_agents_md_gemini_partial_bin_and_claude_symlinks` (verifies `check_agents_md.py` enforces `GEMINI.md` and passes even when `bin/` exists with only one binary, and `git ls-files -s -- .claude/skills .claude/agents` reports mode `120000` for both while `.claude/settings.local.json` remains ignored) |
| `CO-8` | `DOCS-I1`, `DOCS-I2` | Active & Historical `*.md` | `check_markdown_inventory_links_home_regex_and_immutability` (verifies exact `111`-file partition + new Milestone `007` docs, 0 broken relative Markdown links outside `docs/templates/*.template.md`, 0 `artifact-integrity.yml:45` home-path regex matches across `.claude`/`.agents`/`docs`, 0 `make review-pr`/`src.cli`/`agent_surfaces.py check` drift in `.agents/`, dated `YYYY-MM-DD-` naming in skills & `docs/REVIEW.md`, and 0 diffs across all `62` immutable historical/backlog files) |
| `CO-9` | Story 2.1 | `internal/tui/`, `cmd/kais-tui/`, `kaiscore/cmd/kais-cli/` | Go unit tests: `TestRenderHelpOverlayWithVersionAndSanitization` (`internal/tui/views_test.go`), `TestModelHelpOverlayPropagatesInjectedVersion` (`internal/tui/model_test.go`), `TestTUIRootVersionFlagAndOverlayPropagation` (`cmd/kais-tui/root_test.go`), and `TestCLIVersionFlagAndDepsStdout` (`kaiscore/cmd/kais-cli/cli_test.go`) |

---

## 4. Gate Decision

- **Round 2 Panel Verdicts**: `s07-skeptic-rel` `APPROVED` · `s07-skeptic-docs` `APPROVED` · `s07-skeptic-gov` `APPROVED` (`0` Blockers, `0` remaining Importants, `2` minor Nits folded on promotion).
- **Next Gate**: Spec promoted to `status: approved`; proceed to Stage 2b Plan authoring (`docs/plans/2026-12-04-release-pipeline-docs-audit-tidy-plan.md` at `status: draft`) and 3-skeptic Plan validation.
