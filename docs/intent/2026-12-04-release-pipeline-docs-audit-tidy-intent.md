---
slug: release-pipeline-docs-audit-tidy
kind: intent
status: accepted
---

# Intent: Automated Release Pipeline, Changelog, Homebrew Tap, Markdown Audit & Pre-Publish Repo Tidy-Up (Milestone 007)

**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Accepted  
**Target Milestone**: v0.2-generative-tui-and-sre (`007` — Release Automation, Docs Audit & Public Launch Hygiene)

---

## 1. Problem Statement

The `kais` repository currently exists purely locally with stacked feature branches and has not yet been pushed to GitHub. Preparing for public launch and repeatable user distribution via Homebrew requires addressing four interconnected gaps across release automation, version wiring, Markdown documentation accuracy, and workspace hygiene:

- **Gap 1 (All-Local Repo & Missing Release/Changelog Pipeline)**: No GitHub `origin` remote, no semantic git release tags, no root `LICENSE`, no `CHANGELOG.md`, no `.goreleaser.yaml`, and no `.github/workflows/release.yml` or Conventional Commits PR gate exist yet.
- **Gap 2 (Version Injection & Release Script Drift)**: `internal/tui/overlay.go` (`L109`, `L127`, `L135`) passes hardcoded `DefaultVersion` (`"v0.2.0-dev"`) to `renderKaisLogo` instead of runtime `m.version`; `kaiscore/cmd/kais-cli/root.go` lacks a `var version` and Cobra `Version` field; and `scripts/release.sh` (`L83`) invokes a missing `./scripts/verify.sh` path instead of `./.sdlc/scripts/verify.sh`.
- **Gap 3 (Markdown Documentation Drift Across `*.md`)**: Across 90+ tracked `*.md` files, several docs lag behind shipped Phases 0–4b and the `.sdlc/` migration. Notably, `GEMINI.md` still cites legacy pre-`.sdlc/` paths (`scripts/agent_guard.py`, `sdlc-guard.json`, `scripts/check_agents_md.py`, `scripts/generate_docs_index.py`, `bands.yaml`, `.gemini/skills/tdd/SKILL.md`), `README.md` still frames `kaiscore/` as `Phase 0+` and lists undecided Path C vs Path D options after Path D was locked, and `docs/`, `docs/references/`, `docs/adr/`, `evals/README.md`, and `kaiscore/skills/*/SKILL.md` have not been audited end-to-end for broken links, stale paths, superseded prose, or path leaks before public launch.
- **Gap 4 (Local Branch Stack & Workspace Hygiene)**: All local milestones (`feat/001` through `feat/005b`) remain stacked on local feature branches ahead of `main` (`f608495`), and local build/coverage/cache artifacts (`cov.out`, `cov-root.out`, `bin/`, `**/__pycache__/`) and `.gitignore` rules (including `.claude/` directory-vs-symlink tracking) have not been audited prior to the first GitHub push.
- **Impact & Urgency**: High pre-launch readiness risk—publishing without automated release/changelog tooling, accurate documentation, and clean branch/workspace state creates user onboarding friction, broken install paths, and noisy public git history.

---

## 2. Proposed Outcome

- **Workstream A: Automated Release Pipeline, Changelog & Homebrew Publishing**:
  - Bootstrap the public GitHub repository (`github.com/cc4i/kais`), dedicated Homebrew tap repository (`github.com/cc4i/homebrew-tap`), and root SPDX `LICENSE`.
  - Enforce Conventional Commits on pull requests via `.github/workflows/commit-lint.yml` so semver calculation and changelog grouping remain deterministic.
  - Deploy a single unified `.github/workflows/release.yml` workflow combining:
    - `release-please` (`googleapis/release-please-action@v4`, `release-type: go`) owning semver calculation, `CHANGELOG.md`, `.release-please-manifest.json`, Release PRs (`chore(main): release X.Y.Z`), git tags, and GitHub Release notes—filtering `docs`, `chore`, `ci`, and `test` SDLC stamp commits out of user changelogs and touching zero `.go` files in Release PRs so `artifact-integrity.yml` passes cleanly.
    - Pre-publish `verify-release` job running `make verify && make eval && make check-bands` on the checked-out release tag.
    - `publish` job running GoReleaser v2 (`.goreleaser.yaml`) with `release.mode: keep-existing` and `changelog.disable: true`, building static (`CGO_ENABLED=0`, `-tags=netgo`, `-trimpath`) `kais` (`./cmd/kais-tui`) and `kais-cli` (`dir: kaiscore`, `GOWORK=off`, `./cmd/kais-cli`) binaries for `darwin`/`linux` × `amd64`/`arm64`, enforcing the 35 MB `kais-cli` binary budget, producing `tar.gz` archives, SHA-256 `checksums.txt`, SPDX SBOMs (`syft`), and SLSA build provenance (`actions/attest-build-provenance@v2`), and updating `Casks/kais.rb` in `cc4i/homebrew-tap` via `homebrew_casks` (`binaries: [kais, kais-cli]` plus macOS quarantine `xattr` post-install hook until Apple notarization).
    - Post-publish `smoke-test` job on `macos-latest` and `ubuntu-latest` verifying `brew install cc4i/tap/kais`, `kais --version`, and `kais-cli --version`.
  - Fix runtime version injection and release tooling: pass `m.version` to `renderKaisLogo` in `internal/tui/overlay.go`, add `var version` + Cobra `Version` to `kaiscore/cmd/kais-cli/root.go`, fix `scripts/release.sh` to invoke `./.sdlc/scripts/verify.sh`, and add `make release-snapshot` (`goreleaser release --snapshot --clean`).

- **Workstream B: Full `*.md` Documentation Audit**:
  - Audit every tracked Markdown file across root (`README.md`, `AGENTS.md`, `GEMINI.md`, `CLAUDE.md`), `.github/`, `.agents/`, `docs/` (`FEATURE-MAP.md`, `REVIEW.md`, `plans/00-ROADMAP.md`, `adr/`, `architecture/`, `references/`, directory `README.md` files), `evals/README.md`, and `kaiscore/skills/*/SKILL.md`.
  - Align `GEMINI.md` (either as a thin adapter deferring to `AGENTS.md` like `CLAUDE.md` or updated to `.sdlc/` paths) and update `README.md` to reflect shipped Phases 0–4b, `brew install cc4i/tap/kais`, `kais.yaml` quickstart, and license.
  - Validate zero dead repo-path citations, zero broken internal Markdown links, zero stale `sdlc-guard.json` / `scripts/` / `.gemini/skills/` references in active directives, and zero workstation home-path or secret leaks across all `*.md` files.
  - Preserve historical shipped intent, spec, plan, and review records immutably (never rewrite historical `shipped` plans or review transcripts).

- **Workstream C: Pre-GitHub-Publish Repo Tidy-Up**:
  - Consolidate local stacked branches (`feat/001` through `feat/005b`) into `main` while preserving `shipped:` commit reachability (`check_docs_chain.py`), and prune merged local branches.
  - Audit `.gitignore` (verify `.claude/` tracking behavior, coverage outputs, `bin/`, `__pycache__/`, and `reference/k9s/` exclusion) and clean untracked local clutter (`make clean`).
  - Confirm `make verify && make eval && make check-bands` pass 100% cleanly on `main` before the initial `git push`.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: `kais` maintainers, open-source adopters installing via Homebrew (`brew install cc4i/tap/kais`), and coding agents reading repository directives and skills.
- **Affected Systems / Services**: GitHub Actions (`.github/workflows/`), GoReleaser v2 (`.goreleaser.yaml`), `release-please` configuration (`release-please-config.json`, `.release-please-manifest.json`), `cc4i/homebrew-tap`, `cmd/kais-tui`, `internal/tui/overlay.go`, `kaiscore/cmd/kais-cli`, `scripts/release.sh`, `Makefile`, and repository `*.md` files.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Zero secrets, personal workstation paths, or internal hostnames in any tracked `*.md` file or release artifact.
  - Least-privilege GitHub Actions permissions; SLSA build provenance, SHA-256 checksums, and SPDX SBOMs on every release.
  - Existing `SafeProjection` secret redaction and `observe` read-only default invariants remain untouched.
- **Architectural & SDLC Invariants**:
  - Preserve the 3-rule `depguard` firewall (`kaiscore_isolation`, `k8s_boundary`, `adk_boundary`) and the 35 MB `kais-cli` binary budget.
  - Preserve merge commits (`gh pr merge --merge`) for PRs carrying `shipped:` SHAs; zero `.go` mutations in `release-please` PRs; immutability of historical shipped plans and reviews.
- **Out of Scope**:
  - Submitting to official `Homebrew/homebrew-core` (deferred until the public repo meets Homebrew notability rules).
  - Apple Developer ID code signing and notarization (follow-up enhancement replacing the `xattr` hook).
  - Removing `replace github.com/cc4i/kais/kaiscore => ./kaiscore` for standalone `go install ...@vX.Y.Z` / dual `kaiscore/vX.Y.Z` Go-module tagging.
  - Milestone `006` private remote transport, native exec/debug, and auto-PF features.

---

## 5. Open Questions & Assumptions

All open questions resolved by @cc4i on 2026-12-04:

1. **SPDX License**: **Apache-2.0** (create root `LICENSE` and set `license: Apache-2.0` in `.goreleaser.yaml`).
2. **`GEMINI.md` Structure**: **Thin adapter deferring to `AGENTS.md`** (matching `CLAUDE.md`), explicitly retaining the 5 `eval-kais-architectural-firewalls` tokens (`kaiscore`, `SafeProjection`, `observe`, `depguard`, `make verify`).
3. **Initial Release Tag & Token**: First public release tag starts at **`v0.2.0`** (matching active roadmap release `v0.2-generative-tui-and-sre`); `RELEASE_PLEASE_TOKEN` uses a **GitHub App token** (with Fine-Grained PAT fallback notes documented for local/manual bootstrap).
4. **Historical v1 Baseline (`docs/references/kais_architecture_and_roadmap_report.md`)**: Keep **archived with an explicit archival banner** at the top of the file explaining its historical v1 `k9s` baseline role.
5. **GitHub Operations Gate**: **Complete all local work first** (version wiring, workflows/configs, full `*.md` audit, repo hygiene, and local branch consolidation onto `main`), then **hard pause for explicit user approval** before creating or pushing `github.com/cc4i/kais` and `github.com/cc4i/homebrew-tap`.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted by @cc4i on 2026-12-04 (all 5 open questions resolved; local-first gate before GitHub repo creation/push)
- **Ready for Stage 2 (Design)**: `docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`
