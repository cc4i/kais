---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: 5d2b42a
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: Automated Release Pipeline, Changelog, Homebrew Tap, Markdown Audit & Pre-Publish Repo Tidy-Up (Milestone `007`)

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Spec Validation Report**: [`docs/reviews/2026-12-04-release-pipeline-docs-audit-tidy-spec-validation.md`](../reviews/2026-12-04-release-pipeline-docs-audit-tidy-spec-validation.md)  
**Plan Validation Report**: [`docs/reviews/2026-12-04-release-pipeline-docs-audit-tidy-plan-validation.md`](../reviews/2026-12-04-release-pipeline-docs-audit-tidy-plan-validation.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Shipped (`5d2b42a`)

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone `007` (`release-pipeline-docs-audit-tidy`) across runtime version injection (`internal/tui`, `kaiscore/cmd/kais-cli`, `Makefile`, `scripts/release.sh`), automated release/changelog/Homebrew Cask/SLSA workflows (`LICENSE`, `release-please-config.json`, `.release-please-manifest.json`, `.goreleaser.yaml`, `.github/workflows/*.yml`), exhaustive active `*.md` documentation cleanup and `GEMINI.md` thin-adapter enforcement (`.sdlc/scripts/check_agents_md.py`), Milestone `007` regression evals (`evals/eval-config.json`, `evals/manifest.json`), and `.gitignore`/workspace hygiene — followed post-ship by linear local `main` consolidation (`--ff-only` + safe merged branch pruning) and a hard human approval pause prior to any GitHub repo creation or `git push`.
- **Strategy**: Vertical-slice behavioral TDD (`Red -> Green -> Refactor -> GOPROXY=off make verify`) across 5 sequential compiling execution groups referencing the approved Spec instead of restating it. Offline YAML/JSON/workflow/docs regression tests (`CO-1`..`CO-8`, `CO-10`) live in a zero-new-deps Go test file (`cmd/kais-tui/release_pipeline_test.go`, reusing `gopkg.in/yaml.v3` already in `go.mod:12`, since PyYAML, `goreleaser`, and `syft` are absent locally), ensuring every invariant runs automatically under `make test` and `make verify` while complying with `.golangci.yml:7,14,16` (`run.tests: true`, `errcheck`, `gosec`). Zero `go.mod`/`go.sum`/`kaiscore/go.mod`/`kaiscore/go.sum`/`reference/k9s/`/`.sdlc/scripts/agent_guard.py` edits; zero edits to the `62` immutable historical/backlog Markdown records (`61` previously tracked + `1` untracked backlog intent).
- **Hard Pause**: Zero code, workflow, config, or active-doc edits execute while this plan sits at `status: draft`; implementation starts only after 3-skeptic independent read-only Plan validation (`>= 2/3` APPROVED, `0` confirmed Blockers) and explicit human promotion to `status: approved` / `status: in-progress`.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `internal/tui/overlay.go` | Modify | Export `RenderHelpOverlayWithVersion(km, scrollOffset, version, theme, width, height)` passing `version` to all 3 `renderKaisLogo` branches (`overlay.go:109,127,135`); keep `RenderHelpOverlay` (`overlay.go:82`) delegating with `DefaultVersion` (Spec Scenario 2.1, §3.3.4) |
| `internal/tui/model.go` | Modify | Pass `m.version` into `RenderHelpOverlayWithVersion` at `model.go:2317` (Spec Scenario 2.1, §3.3.4) |
| `internal/tui/views_test.go` | Modify | Add `TestRenderHelpOverlayWithVersionAndSanitization` (`CO-9a`) testing `v0.2.0` across `96x44`, `80x24`, `76x24`, empty fallback, and ANSI/control neutralization while preserving all existing assertions |
| `internal/tui/model_test.go` | Modify | Add `TestModelHelpOverlayPropagatesInjectedVersion` (`CO-9b`) opening `?` Help on `NewModel(Options{Version: "v0.2.0"})` and asserting `v0.2.0` (not `v0.2.0-dev`) renders |
| `cmd/kais-tui/root_test.go` | Modify | Add non-parallel `TestTUIRootVersionFlagAndOverlayPropagation` (`CO-9c`, `t.Cleanup` restoring `version`) verifying `kais --version` prints exact `kais version <ver>` with 0 cluster/TUI startup and propagates injected `version` into header & `?` Help (`cmd/kais-tui/root.go` already wires `version`/`SetOut`/`SetErr` and requires zero edits) |
| `cmd/kais-tui/release_pipeline_test.go` | Create | Hermetic offline Go regression suite (`package main`, stdlib + existing `gopkg.in/yaml.v3`, `cmd_boundary` & `golangci-lint` `gosec`/`errcheck` compliant: `0o700` dirs, `0o600` non-exec files, targeted `//nolint:gosec // <reason>` on test helpers) implementing `CO-1`..`CO-8` and `CO-10` |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Add standalone `var version = "v0.2.0-dev"` (zero `internal/tui` import, preserving `depguard` Rule 1), set `Version: version` on root Cobra command (`root.go:75-83`), and wire `SetOut(deps.stdout)` / `SetErr(deps.stderr)` when non-nil (Spec Scenario 2.1, §3.3.4) |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Add non-parallel `TestCLIVersionFlagAndDepsStdout` (`CO-9d`, zero `t.Parallel()`, `t.Cleanup` restoring `version`) verifying `kais-cli --version` via `runMain` prints exact `kais-cli version <ver>` to `deps.stdout` with exit `0` and zero cluster/kubeconfig/LLM calls |
| `Makefile` | Modify | Add `-trimpath` to `build`/`build-cli` (`L97,113`) and `-X main.version=$(VERSION)` to `build-cli` (`L97`); add `release-snapshot` (`.PHONY`, `help`, `>= v2.19` hint, `--skip=sbom` when `syft` absent); clean `init` (`L44-45`, POSIX `.sdlc/scripts/*.sh .sdlc/scripts/*.py` with zero `{sh,py}` bashism) and `clean` (`L169`, scrubbing nested `__pycache__`) (Spec Scenario 2.2, §3.3.4) |
| `scripts/release.sh` | Modify | Fix `L83` `./scripts/verify.sh` -> `./.sdlc/scripts/verify.sh`; update `L94,97-98` messaging so manual tags do not falsely claim to trigger `release.yml` (Spec Scenario 2.2, §3.3.4) |
| `LICENSE` | Create | Verbatim Apache License, Version 2.0 (`Apache-2.0`, per Intent Q1) |
| `release-please-config.json` | Create | `release-please` v4 manifest config (`release-type: go`, `include-v-in-tag: true`, `bump-minor-pre-major: true`, zero `extra-files`, `changelog-sections` hiding `docs`/`chore`/`ci`/`test`/`refactor`/`style`/`build`) (Spec §3.3.1) |
| `.release-please-manifest.json` | Create | Seed `{ ".": "0.1.0" }` so inaugural Release PR on `main` opens `chore(main): release 0.2.0` (Spec §3.3.1) |
| `.goreleaser.yaml` | Create | GoReleaser v2 config (`version: 2`, `mode: keep-existing`, `replace_existing_artifacts: true`, `changelog.disable: true`, static `kais` + `kais-cli` `dir: kaiscore`/`GOWORK=off` + POSIX `sh -c '...' _ "{{ .Path }}"` `< 36700160` byte guard, `tar.gz` archives, `checksums.txt`, Syft `spdx-json` SBOMs, `homebrew_casks` `Casks/kais.rb` with `binaries: [kais, kais-cli]` and `hooks.post.install_steps` `xattr` on both) (Spec §3.3.2) |
| `.github/workflows/commit-lint.yml` | Create | Conventional Commits PR gate (`pull_request`, `permissions: { contents: read, pull-requests: read }`, job `name: Semantic PR Title`, `amannn/action-semantic-pull-request@v6` + `env: GITHUB_TOKEN`) (Spec §3.3.3) |
| `.github/workflows/release.yml` | Create | Unified 4-job release pipeline (`release-please`, `verify-release`, `publish`, `smoke-test`) with `permissions: {}`, `github.repository == 'cc4i/kais'`, scoped GitHub App token + PAT fallback (fail-fast if empty), `go-version-file: go.mod`, `golangci@v9` `install-only: true`, `download-syft@v0` -> `$GITHUB_PATH`, `goreleaser-action@v6` (`~> v2`), `attest-build-provenance@v2`, and exact `--version` equality on `macos-latest` + `ubuntu-latest` (Spec §3.3.3) |
| `.github/workflows/artifact-integrity.yml` | Modify | Upgrade `L70-74` `golangci/golangci-lint-action@v7` + invalid `skip-build: true` to `@v9` + `install-only: true` (`version: v2.13.2`) with `command -v golangci-lint` assertion (Spec §3.3.3) |
| `.github/workflows/ai-pr-review.yml` | Modify | Add explicit least-privilege top-level `permissions: { contents: read }` (Spec §3.3.3) |
| `.github/workflows/ai-evals.yml` | Modify | Add explicit least-privilege `permissions: { contents: read }` and fix `L5` `paths:` (`'REVIEW.md'` -> `'docs/REVIEW.md'`, drop deleted `'.gemini/**'`) (Spec §3.3.3) |
| `.sdlc/scripts/check_agents_md.py` | Modify | Add `"GEMINI.md"` to `PRIMARY_DIRECTIVES` and `ADAPTER_DIRECTIVES` (`L37-39`) and align docstring (`L12`) (Spec §3.3.4) |
| `.gitignore` | Modify | Change `L35-36` `!.claude/skills/` & `!.claude/agents/` -> `!.claude/skills` & `!.claude/agents` (no trailing slash) so both symlinks track cleanly at mode `120000` (Spec §3.3.4) |
| `.claude/skills`, `.claude/agents` | Track Untouched | Existing symlinks (`../.agents/{skills,agents}`) explicitly staged via `git add -- .claude/skills .claude/agents` in Commit 1 after `.gitignore` fix (mode `120000`, zero content edits) |
| `GEMINI.md` | Modify | Convert to thin adapter deferring to `AGENTS.md` (matching `CLAUDE.md`), removing all 7 stale pre-`.sdlc/` refs while retaining all 5 firewall tokens (`kaiscore`, `SafeProjection`, `observe`, `depguard`, `make verify`) (Spec §3.4 #1) |
| `README.md` | Modify | Public-launch rewrite reflecting shipped Phases 0–4b, `v3.0` ref, `brew install cc4i/tap/kais`, minimal `kais.yaml` quickstart, SDLC commands, and `LICENSE`, avoiding backticked `bin/*` paths (Spec §3.4 #2) |
| `AGENTS.md` | Modify | Remove stale `"and Path C spike evaluation"` (`L26`); add `charm.land` to Rule 1 (`L33`) (Spec §3.4 #3) |
| `docs/architecture/SCALING_AND_CODEGRAPH.md` | Modify | Fix broken link `../../scripts/verify.sh` -> `../../.sdlc/scripts/verify.sh` (`L91`); replace Python `src/`/`ReviewAgent.review_files` and legacy `NNN-title.md` (`L13,76,77`) with `kais` Go examples & dated plans (Spec §3.4 #4) |
| `docs/references/kais_architecture_and_roadmap_report.md` | Modify | Prepend explicit `> [!NOTE]` archival banner above `L1-6` preserving v1 `k9s` analysis body intact (Spec §3.4 #5, Intent Q4) |
| `docs/references/README.md` | Modify | Update `(v2.1)` -> `(v3.0)` (`L7`) and retire Path C toggle/spike prose (`L8,12`) (Spec §3.4 #6) |
| `docs/references/lessons.md` | Modify | Align `L5` `CLAUDE.md and DSH.md` -> `CLAUDE.md and GEMINI.md` (Spec §3.4 #7) |
| `docs/reviews/README.md` | Modify | Align `L2` bare `REVIEW.md` -> `docs/REVIEW.md` (Spec §3.4 #8) |
| `docs/REVIEW.md` | Modify | Align `L17,27` legacy `NNN-` plan/review names -> dated `YYYY-MM-DD-` names while preserving all 5 firewall tokens (Spec §3.4 #9) |
| `.agents/agents/verifier.md` | Modify | Remove mandatory `python3 .sdlc/scripts/agent_surfaces.py check` line (`L29`), retaining all 5 passing verification gates (Spec §3.4 #13) |
| `.agents/agents/architect.md` | Modify | Replace `src/` (`L19`) with `kaiscore/`, `cmd/`, `internal/`, `pkg/` (Spec §3.4 #14) |
| `.agents/skills/verifier-loop/SKILL.md` | Modify | Fix `L11` `./scripts/verify.sh` -> `./.sdlc/scripts/verify.sh` (Spec §3.4 #15) |
| `.agents/skills/pr-review/SKILL.md` | Modify | Replace nonexistent `make review-pr` & `python3 -m src.cli review-pr` (`L3,12`) with `make verify`, `make audit`, `make eval`, and `.github/workflows/ai-pr-review.yml` (Spec §3.4 #16) |
| `.agents/skills/intent-capture/SKILL.md` | Modify | Fix `L18` `docs/intent/NNN-[feature-slug].md` -> `docs/intent/YYYY-MM-DD-[feature-slug]-intent.md` (Spec §3.4 #17) |
| `.agents/skills/spec-architect/SKILL.md` | Modify | Fix `L8,23` `docs/specs/NNN-[feature-slug].md` -> `docs/specs/YYYY-MM-DD-[feature-slug]-design.md` (Spec §3.4 #18) |
| `.agents/skills/drift-report/SKILL.md` | Modify | Replace `src/` (`L3,8`) with `kaiscore/`, `cmd/`, `internal/`, `pkg/` (Spec §3.4 #19) |
| `evals/eval-config.json` | Modify | Add 6 Milestone `007` directive evals (`eval-release-{goreleaser,please,workflows,commit-lint,version-wiring,docs-hygiene}`, total `47` checks; anchored `must_not_contain`, zero `.release-please-manifest.json` version pinning) (Spec §3.3.4) |
| `evals/manifest.json` | Modify | Refresh `evals/eval-config.json` SHA-256 via `python3 .sdlc/scripts/audit_eval_integrity.py --update-manifest` |
| `docs/FEATURE-MAP.md` | Modify | Document Milestone `007` surfaces and `47 checks` (keep ancestor stamp `872c1c0` in Step 1.3 through Commit 1; stamp `<commit1-sha>` in Commit 2) |
| `docs/plans/00-ROADMAP.md` | Modify | Move Milestone `007` from Upcoming to Active Release table (`IN_CONSTRUCTION` at Step 1.1; `COMPLETED` with `<commit1-sha>` at Commit 2) |
| `docs/INDEX.md` | Modify | Auto-regenerated via `make docs-index` |
| `docs/plans/2026-12-04-release-pipeline-docs-audit-tidy-plan.md` | Modify | Active Milestone `007` plan: promoted `in-progress` at Step 1.1, staged in Commit 1 (with Step 5.2 unticked `- [ ]` so `check_docs_chain.py:478-492` passes), stamped `status: shipped` + `shipped: <commit1-sha>` in Commit 2 |
| `docs/intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md`, `docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`, `docs/reviews/2026-12-04-release-pipeline-docs-audit-tidy-{spec-validation,plan-validation}.md` | Track Untouched | Milestone `007` Stage 1–2 artifacts explicitly staged in Commit 1 so `<commit1-sha>` is self-contained |
| `docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md` | Track Untouched | Existing untracked backlog intent (`status: proposed`, baseline SHA-256 `9c540e04829faf20d25d3695d9902882b4be928bdaf840cce3e5f561371ed24f`); zero edits, explicitly staged in Commit 1 so `docs/plans/00-ROADMAP.md:39` and `docs/INDEX.md:14` resolve cleanly in CI |
| `docs/reviews/2026-12-04-release-pipeline-docs-audit-tidy-review.md` | Create | Final independent read-only verifier audit report saved in Step 5.2 Commit 2 |

*(Zero modifications to `go.mod`, `go.sum`, `kaiscore/go.mod`, `kaiscore/go.sum`, `cmd/kais-tui/root.go`, `reference/k9s/`, `.sdlc/scripts/agent_guard.py`, or any of the `62` immutable historical/backlog Markdown artifacts.)*

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Plan Activation, Runtime Version Wiring, `Makefile` & `scripts/release.sh` (TDD)
- [x] **Step 1.1 (Activate)**: Promote this plan from `status: draft` to `status: in-progress` (after human approval), move Milestone `007` into the Active Release table of `docs/plans/00-ROADMAP.md` (`IN_CONSTRUCTION`), and run `make docs-index` immediately so `generate_docs_index.py --check` stays green.
- [x] **Step 1.2 (Go Version Wiring Red -> Green -> Refactor)**:
  - *Red*: Write failing tests `TestRenderHelpOverlayWithVersionAndSanitization` (`internal/tui/views_test.go`), `TestModelHelpOverlayPropagatesInjectedVersion` (`internal/tui/model_test.go`), non-parallel `TestTUIRootVersionFlagAndOverlayPropagation` (`cmd/kais-tui/root_test.go`, zero `t.Parallel()`, `t.Cleanup` restoring `version`), and non-parallel `TestCLIVersionFlagAndDepsStdout` (`kaiscore/cmd/kais-cli/cli_test.go`, zero `t.Parallel()`, `t.Cleanup` restoring `version` to avoid racing with existing parallel `cli_test.go` tests) covering Spec Scenario 2.1 (`CO-9a`..`CO-9d`). Confirm expected Red failures.
  - *Green*: Export `RenderHelpOverlayWithVersion` (with `RenderHelpOverlay` delegating via `DefaultVersion`) in `internal/tui/overlay.go`, wire `m.version` at `internal/tui/model.go:2317`, and add `var version = "v0.2.0-dev"`, `Version: version`, `root.SetOut(deps.stdout)`, and `root.SetErr(deps.stderr)` in `kaiscore/cmd/kais-cli/root.go` (preserving `depguard` Rule 1).
  - *Refactor*: Verify `GOPROXY=off go test -race -count=3 ./internal/tui ./cmd/kais-tui` and `(cd kaiscore && GOPROXY=off GOWORK=off go test -race -count=3 ./cmd/kais-cli)` pass with zero regressions.
- [x] **Step 1.3 (`Makefile`, `scripts/release.sh` & Surface Map Red -> Green -> Refactor)**:
  - *Red*: Create `cmd/kais-tui/release_pipeline_test.go` (`0o700` dirs, `0o600` non-exec files, targeted `//nolint:gosec // <reason>` on test helpers) with:
    - `TestMakefileVersionLdflagsAndSnapshotMissingSyft` (`CO-3`): resolves `make` via `exec.LookPath("make")` with isolated `cmd.Env` (`PATH=<fakeBinDir>`, avoiding `t.Setenv`+`t.Parallel()` panics) and POSIX `/bin/sh` stubs covering all 3 `release-snapshot` branches (missing `goreleaser` -> non-zero + `>= v2.19`; stub `goreleaser` alone -> passes `--skip=sbom`; stub `goreleaser` + stub `syft` -> omits `--skip=sbom`), plus asserts `Makefile` `init` uses `.sdlc/scripts/*.sh .sdlc/scripts/*.py` (zero `{sh,py}` bashism) and `clean` scrubs nested `__pycache__`.
    - `TestReleaseScriptVerifyPathAndMessaging` (`CO-4`): verifies `--dry-run` exits `0`, invalid semver exits `1`, `scripts/release.sh` invokes `./.sdlc/scripts/verify.sh`, and no false manual-tag workflow trigger prose remains.
    - `TestReleasePipelineTestGosecCompliance` (`CO-10`): AST-checks `cmd/kais-tui/release_pipeline_test.go` so every `exec.Command`, variable-path `os.ReadFile`, and executable stub permission write carries explicit `//nolint:gosec` and zero `0o755` permissions exist.
    Confirm failing Red on `CO-3`/`CO-4`.
  - *Green*: Update `Makefile` (`L15,38-46,97,113,169`), fix `scripts/release.sh` (`L83,94,97-98`), and update `docs/FEATURE-MAP.md` with Milestone `007` build/release surfaces (keeping ancestor stamp `872c1c0` so `.sdlc/surface.json` `Makefile` trigger stays green continuously).
- [x] **Step 1.4 (Group Verify & Binary Build Proof)**: Run `make docs-index && GOPROXY=off make verify`, build both binaries (`GOPROXY=off make build VERSION=v0.2.0 && GOPROXY=off make build-cli VERSION=v0.2.0`), assert exact `[ "$(./bin/kais --version)" = "kais version v0.2.0" ]` and `[ "$(./bin/kais-cli --version)" = "kais-cli version v0.2.0" ]` (and `kais-cli` `< 35 MiB`), then run `make clean`.

### Execution Group 2: Root `LICENSE`, `release-please` v4, GoReleaser v2 & GitHub Actions Workflows (TDD)
- [x] **Step 2.1 (Release Config & Workflow Tests — Red)**: Add `CO-1`, `CO-2`, and `CO-6` to `cmd/kais-tui/release_pipeline_test.go` using `gopkg.in/yaml.v3` + `encoding/json`:
  - `TestReleaseWorkflowTokensForkGuardAndSyftPath` (`CO-1`): asserts `LICENSE` Apache-2.0 header, `release-please-config.json` (`release-type: go`, zero `extra-files`, `bump-minor-pre-major: true`, hidden SDLC types), `.release-please-manifest.json` `.` matching semver regex `^\d+\.\d+\.\d+$` (NEVER pinning literal `"0.1.0"` so `0.2.0` Release PRs pass CI), `release.yml` `github.repository == 'cc4i/kais'`, scoped App token `permission-contents`/`permission-pull-requests`, zero `secrets.*` inside any `if:`, fail-fast empty-token guards on BOTH `release-please` and `publish` (zero `|| github.token`), `download-syft` -> `$GITHUB_PATH` + `PATH="$SYFT_DIR:$PATH" syft version`, `golangci@v9` `install-only: true`, Linuxbrew `shellenv` on `ubuntu-latest`, and exact `smoke-test` `--version` equality.
  - `TestGoReleaserV2SchemaSizeGuardAndCaskSteps` (`CO-2`): parses `.goreleaser.yaml` via `yaml.v3` asserting `version: 2`, `mode: keep-existing`, `replace_existing_artifacts: true`, `changelog.disable: true`, static `kais` + `kais-cli` (`dir: kaiscore`, `GOWORK=off`, `-trimpath`, `netgo`, `v{{.Version}}`), `formats: [tar.gz]`, `sboms` `syft` `spdx-json`, `homebrew_casks` `binaries: [kais, kais-cli]` + `hooks.post.install_steps` `xattr` on both binaries, AND executes the parsed `kais-cli` `sh -c` post-hook against two sparse `t.TempDir()` files (`36700159` bytes -> pass, `36700160` bytes -> fail) to prove POSIX quoting offline.
  - `TestAllWorkflowsLeastPrivilegeGolangciV9AndPaths` (`CO-6`): parses every `.github/workflows/*.yml` via `yaml.Node` verifying top-level `permissions:` key presence (accepting `release.yml`'s `permissions: {}`), zero `skip-build` / `pull_request_target`, structural inspection of `ai-evals.yml` `paths:` (zero bare `"REVIEW.md"` or `".gemini/**"` without false-failing on `"docs/REVIEW.md"` or `artifact-integrity.yml:45`), and `commit-lint.yml` job `Semantic PR Title` + `GITHUB_TOKEN`.
  Confirm failing Red.
- [x] **Step 2.2 (Release Config & Workflows — Green)**: Create `LICENSE`, `release-please-config.json`, `.release-please-manifest.json`, `.goreleaser.yaml`, `.github/workflows/commit-lint.yml`, and `.github/workflows/release.yml`, and harden `.github/workflows/{artifact-integrity,ai-pr-review,ai-evals}.yml` per Spec §3.3.1–§3.3.3.
- [x] **Step 2.3 (Refactor & Group Verify)**: Run `GOPROXY=off make verify` (plus optional `goreleaser check` if `goreleaser` is installed on `PATH`).

### Execution Group 3: Exhaustive Active `*.md` Audit, `GEMINI.md` Thin Adapter, `check_agents_md.py` & `.gitignore` Hygiene (TDD)
- [x] **Step 3.1 (Docs & Directive Hygiene Tests — Red)**: Add `CO-7` and `CO-8` to `cmd/kais-tui/release_pipeline_test.go`:
  - `TestAgentsMDGeminiPartialBinAndClaudeSymlinks` (`CO-7`): builds a hermetic `t.TempDir()` repo (symlinking repo top-level dirs including `scripts/` + creating a local partial `bin/kais`) and runs `python3 -B .sdlc/scripts/check_agents_md.py --repo <tmp>` proving (a) real `AGENTS.md`/`CLAUDE.md`/`GEMINI.md`/`README.md` pass even with partial `bin/kais` and (b) a planted stale `GEMINI.md` citing `` `scripts/agent_guard.py` `` FAILS; also verifies `git check-ignore --no-index` (works identically pre- and post-Commit 1: exits `1` on `.claude/skills` & `.claude/agents`, exits `0` on `.claude/settings.local.json`) + `os.Lstat`/`os.Readlink` resolving to `../.agents/{skills,agents}`.
  - `TestMarkdownLinksHomePathRegexAndActiveDocsHygiene` (`CO-8`): walks repo skipping `.git/`, `reference/`, `.codegraph/`, `bin/`, `dist/`: (a) strips fenced code blocks and asserts every relative Markdown link outside `docs/templates/*.template.md` resolves inside repo root; (b) scans all non-binary files under `.claude/`, `.agents/`, and `docs/` for `artifact-integrity.yml:45`'s home-path regex plus local file-URI and deprecated-model leaks (`0` hits); (c) verifies archival banner on `docs/references/kais_architecture_and_roadmap_report.md` and zero `make review-pr`/`src.cli`/`agent_surfaces.py check`/legacy `NNN-` drift across `.agents/**`, `docs/REVIEW.md`, and `docs/architecture/SCALING_AND_CODEGRAPH.md` (future-proof for `CHANGELOG.md` and new milestones).
  Confirm failing Red.
- [x] **Step 3.2 (Green — Directives, `.gitignore` & `check_agents_md.py`)**: Convert `GEMINI.md` to thin adapter deferring to `AGENTS.md` (retaining all 5 firewall tokens), rewrite `README.md` (shipped Phases 0–4b, `v3.0` ref, `brew install cc4i/tap/kais`, minimal `kais.yaml`, `LICENSE`, zero `bin/*` backticks), update `AGENTS.md:26,33`, update `.sdlc/scripts/check_agents_md.py:12,37-39` to include `"GEMINI.md"`, and fix `.gitignore:35-36` (`!.claude/skills` and `!.claude/agents` without trailing slashes). *(Edit `GEMINI.md` before or alongside `check_agents_md.py` so `make verify` never fails mid-group.)*
- [x] **Step 3.3 (Green — Remaining Active Docs)**: Update `docs/architecture/SCALING_AND_CODEGRAPH.md`, prepend the archival banner to `docs/references/kais_architecture_and_roadmap_report.md`, and update `docs/references/{README.md,lessons.md}`, `docs/reviews/README.md`, `docs/REVIEW.md`, `.agents/agents/{verifier.md,architect.md}`, and `.agents/skills/{verifier-loop,pr-review,intent-capture,spec-architect,drift-report}/SKILL.md` per Spec §3.4 (strictly zero edits to all `62` immutable historical/backlog files).
- [x] **Step 3.4 (Refactor & Group Verify)**: Run `GOPROXY=off make verify` and confirm `git diff a90122d --` is empty across all `61` previously tracked immutable files and `docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md` matches SHA-256 `9c540e04829faf20d25d3695d9902882b4be928bdaf840cce3e5f561371ed24f`.

### Execution Group 4: Milestone `007` Evals, `manifest.json` Lock & Full Regression Proof (TDD)
- [x] **Step 4.1 (Eval Contract Test — Red)**: Add `TestM007EvalsManifestBumpSafeAndAnchoredHygiene` (`CO-5`) to `cmd/kais-tui/release_pipeline_test.go`: copies `evals/{run_evals.py,eval-config.json,manifest.json}` as real files into `t.TempDir()/evals/` (because `evals/run_evals.py:161` uses `Path(__file__).resolve().parent.parent` with no `--repo` flag), symlinks remaining top-level entries except `.release-please-manifest.json` (written as `{".": "0.2.0"}`), sets `PYTHONDONTWRITEBYTECODE=1`, and asserts: (a) all `6` new Milestone `007` eval IDs exist and `tmpDir/evals/run_evals.py` passes `47/47` + integrity + `3/3` mutants against `"0.2.0"`; (b) a negative-control overlay copying `GEMINI.md` with planted `./scripts/verify.sh` & `sdlc-guard.json` FAILS `tmpDir/evals/run_evals.py` (proving `tmpDir`, not the live repo, was graded) while `.sdlc/scripts/verify.sh` passes. Confirm failing Red.
- [x] **Step 4.2 (Evals & Surface Map — Green)**: Add the 6 Milestone `007` directive evals (`eval-release-{goreleaser,please,workflows,commit-lint,version-wiring,docs-hygiene}`, raising total to `47` checks) to `evals/eval-config.json`, run `python3 -B .sdlc/scripts/audit_eval_integrity.py --update-manifest` to refresh `evals/manifest.json` SHA-256, and finalize Milestone `007` entries (`47 checks`) in `docs/FEATURE-MAP.md` (retaining `872c1c0` stamp until Commit 2).
- [x] **Step 4.3 (Group Verify & Full Proof)**: Run `make docs-index && GOPROXY=off make verify && GOPROXY=off make eval && make check-bands`, run `git grep --untracked -I -nE "/(Users|home)/[A-Za-z0-9_][A-Za-z0-9._-]*" -- .claude .gemini .agents docs` (asserting `0` matches), verify `git diff a90122d --` is empty across all `61` previously tracked immutable files, and verify `shasum -a 256 docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md` equals `9c540e04829faf20d25d3695d9902882b4be928bdaf840cce3e5f561371ed24f`.

### Execution Group 5: Independent Verifier Audit & Two-Commit Ship on `feat/007`
- [x] **Step 5.1 (Independent Read-Only Verifier Audit)**: Invoke a fresh read-only verifier (`.agents/agents/verifier.md`) to audit the full `feat/007` diff against Spec Scenarios 1.1–4.1, §3.3–§3.4, `CO-1`..`CO-10` (including `gosec`/`errcheck` hygiene in `cmd/kais-tui/release_pipeline_test.go`), and immutability proofs; fix any confirmed Blocker/Important and re-run `GOPROXY=off make verify && GOPROXY=off make eval && make check-bands`.
- [x] **Step 5.2 (Two-Commit Ship on `feat/007-release-pipeline-docs-audit-tidy`)**:
  - *Commit 1* (`feat(release): add release-please, GoReleaser v2 Homebrew Cask, SLSA, version wiring, and docs audit`): keep Step 5.2 unticked `- [ ]` in `docs/plans/2026-12-04-release-pipeline-docs-audit-tidy-plan.md` (at `status: in-progress` so `check_docs_chain.py:478-492` passes) and stage explicit paths only: all created/modified files from Groups 1–4, `.claude/skills`, `.claude/agents`, untouched backlog `docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md`, `docs/intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md`, `docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`, `docs/plans/2026-12-04-release-pipeline-docs-audit-tidy-plan.md`, and `docs/reviews/2026-12-04-release-pipeline-docs-audit-tidy-{spec-validation,plan-validation}.md` (never `git add -A`/`.`). Verify `git ls-files -s -- .claude/skills .claude/agents` reports mode `120000` for both and `git show --name-only HEAD` includes the `in-progress` plan and both validation reports. Record `<commit1-sha>`.
  - *Commit 2* (`docs(release): stamp Milestone 007 shipped against <commit1-sha>`): tick all Section 3, Section 5, and Section 6 checkboxes in this plan, stamp YAML `status: shipped` + `shipped: <commit1-sha>`, update `docs/FEATURE-MAP.md` `Verified against` stamp to `<commit1-sha>`, mark Milestone `007` `COMPLETED` with `<commit1-sha>` in `docs/plans/00-ROADMAP.md`, save `docs/reviews/2026-12-04-release-pipeline-docs-audit-tidy-review.md`, run `make docs-index`, verify `GOPROXY=off make verify && GOPROXY=off make eval && make check-bands`, and commit explicit paths.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| `PyYAML`, `goreleaser`, `syft`, and `golangci-lint` absent on local workstation | High | Validate `.goreleaser.yaml` and `.github/workflows/*.yml` via Go's existing `gopkg.in/yaml.v3` inside `cmd/kais-tui/release_pipeline_test.go`; enforce `gosec`/`errcheck` hygiene via `CO-10` AST check; make `make release-snapshot` degrade gracefully with `--skip=sbom` / `>= v2.19` hint; run `goreleaser check` optionally when present |
| `artifact-integrity.yml:45` home-path grep fails CI on `docs/` | High | Keep any runner Linuxbrew path strictly inside `.github/workflows/release.yml` (never `docs/`), and enforce exact regex scan across all non-binary files in `.claude`/`.agents`/`docs` via `CO-8` |
| `check_feature_map.py` fails mid-plan when `Makefile` or `evals/manifest.json` changes | Medium | Update `docs/FEATURE-MAP.md` (with ancestor stamp `872c1c0`) inside Step 1.3 alongside `Makefile` and refresh eval count in Step 4.2 |
| `release-please` Release PR (`0.1.0 -> 0.2.0`) trips an eval or Go test | High | Never pin `"0.1.0"` in `evals/eval-config.json` or `release_pipeline_test.go` (`CO-1` uses semver regex `^\d+\.\d+\.\d+$`); test mutated `"0.2.0"` manifest in hermetic `CO-5`; touch 0 `.go` files in `release-please-config.json` |
| Global `var version` race in `cli_test.go` / `root_test.go` under `-race` | Medium | Run `CO-9c` and `CO-9d` non-parallel (no `t.Parallel()`) with `t.Cleanup` restoring `version`, verified under `-race -count=3` |
| `check_agents_md.py` fails locally when `bin/` has only one binary | Medium | Exclude backticked `bin/*` paths from `README.md` and test partial-`bin/` behavior with real `scripts/` present in `CO-7` |
| Unstaged `.claude/{skills,agents}`, `in-progress` plan, or untracked `kopilot` intent breaks CI | High | Explicitly stage all of them in Commit 1 (`mode 120000` for symlinks) and verify `<commit1-sha>` tree self-containment in Step 5.2 |
| Accidental remote GitHub mutation before human sign-off | High | Section 7 enforces hard stop after local `main` `--ff-only` consolidation; `.sdlc/scripts/agent_guard.py:628-633` stays untouched and blocks agent `git push` to `main` |

---

## 5. Proof of Correctness & Harness

- [x] **Full Verification Harness**: `GOPROXY=off make verify` exits `0` (docs chain, `docs/INDEX.md`, `check_agents_md.py` incl. `GEMINI.md`, `check_feature_map.py`, bash/Python syntax, Go format/vet/`-race` tests across both modules including `CO-1`..`CO-10`, zero `TODO:`/`FIXME:`).
- [x] **Continuous Evals & Integrity**: `GOPROXY=off make eval` exits `0` (`47/47 PASS`, `evals/manifest.json` SHA-256 lock verified, `2/2` reference cases, `3/3` planted-fault mutants caught) and `make check-bands` exits `0`.
- [x] **Binary Injection & Size Proof**: `GOPROXY=off make build VERSION=v0.2.0 && GOPROXY=off make build-cli VERSION=v0.2.0` passes `< 35 MiB` budget, `[ "$(./bin/kais --version)" = "kais version v0.2.0" ]` and `[ "$(./bin/kais-cli --version)" = "kais-cli version v0.2.0" ]` both exit `0`, followed by `make clean`.
- [x] **CI Home-Path Regex, Symlink & Immutability Proof**: `git grep -I -nE "/(Users|home)/[A-Za-z0-9_][A-Za-z0-9._-]*" -- .claude .gemini .agents docs` returns `0` matches (exit `1`; use `--untracked` before Commit 1), `git ls-files -s -- .claude/skills .claude/agents` shows mode `120000` for both, `git diff a90122d --` returns empty output across all `61` previously tracked immutable historical files (`11` intents + `10` specs + `12` plans + `28` reviews), and newly tracked file #62 (`docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md`) matches baseline SHA-256 `9c540e04829faf20d25d3695d9902882b4be928bdaf840cce3e5f561371ed24f`.
- [x] **Optional Local GoReleaser Check**: If `goreleaser` is installed on `PATH`, `goreleaser check` exits `0` (otherwise explicitly recorded as skipped offline in the verifier report; `.goreleaser.yaml` schema and `sh -c` size guard are parsed and executed offline by `CO-2`).
- [x] **Branch Traceability & Commit 1 Self-Containment Gate**: `python3 -B .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits `0` on `feat/007`, and `git ls-tree -r --name-only <commit1-sha>` includes the Milestone `007` intent, spec, `in-progress` plan, both validation reports, untouched `kopilot` intent, and `.claude/{skills,agents}`.

---

## 6. Validation Carry-Over (Confirmed Importants → Named Red Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate, every confirmed Important from Spec and Plan validation maps to a named Go test in `cmd/kais-tui/release_pipeline_test.go` or the target Go package that must pass before `status: shipped`:

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `CO-1` | Spec R1 (`REL-I1`, `GOV-I4`), Plan R1 (`GOV-P3`, `RIGOR-I6`) | Step 2.1 | `TestReleaseWorkflowTokensForkGuardAndSyftPath` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |
| `CO-2` | Spec R1 (`REL-I2`, `REL-I5`), Plan R1 (`RIGOR-N3`) | Step 2.1 | `TestGoReleaserV2SchemaSizeGuardAndCaskSteps` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |
| `CO-3` | Spec R1 (`REL-I3`), Plan R1 (`RIGOR-I4`) | Step 1.3 | `TestMakefileVersionLdflagsAndSnapshotMissingSyft` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |
| `CO-4` | Spec R1 (`REL-I4`) | Step 1.3 | `TestReleaseScriptVerifyPathAndMessaging` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |
| `CO-5` | Spec R1 (`GOV-I1`), Plan R1 (`SEQ-I2`, `RIGOR-I1`) | Step 4.1 | `TestM007EvalsManifestBumpSafeAndAnchoredHygiene` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |
| `CO-6` | Spec R1 (`GOV-I2`, `GOV-I3`), Plan R1 (`RIGOR-I6`) | Step 2.1 | `TestAllWorkflowsLeastPrivilegeGolangciV9AndPaths` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |
| `CO-7` | Spec R1 (`GOV-I5`), Plan R1 (`RIGOR-I2`) | Step 3.1 | `TestAgentsMDGeminiPartialBinAndClaudeSymlinks` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |
| `CO-8` | Spec R1 (`DOCS-I1`, `DOCS-I2`), Plan R1 (`RIGOR-I6`) | Step 3.1 | `TestMarkdownLinksHomePathRegexAndActiveDocsHygiene` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |
| `CO-9a` | Story 2.1 | Step 1.2 | `TestRenderHelpOverlayWithVersionAndSanitization` (`internal/tui/views_test.go`) | [x] |
| `CO-9b` | Story 2.1 | Step 1.2 | `TestModelHelpOverlayPropagatesInjectedVersion` (`internal/tui/model_test.go`) | [x] |
| `CO-9c` | Story 2.1, Plan R1 (`SEQ-I3`, `RIGOR-I5`) | Step 1.2 | `TestTUIRootVersionFlagAndOverlayPropagation` (`cmd/kais-tui/root_test.go`) | [x] |
| `CO-9d` | Story 2.1, Plan R1 (`SEQ-I3`, `RIGOR-I5`) | Step 1.2 | `TestCLIVersionFlagAndDepsStdout` (`kaiscore/cmd/kais-cli/cli_test.go`) | [x] |
| `CO-10` | Plan R1 (`GOV-P1`, `RIGOR-I3`) | Step 1.3 | `TestReleasePipelineTestGosecCompliance` (`cmd/kais-tui/release_pipeline_test.go`) | [x] |

---

## 7. Post-Ship Local Consolidation & GitHub Hard-Pause Gate

Executed strictly **after** Step 5.2 Commit 2 stamps this plan `status: shipped` on `feat/007-release-pipeline-docs-audit-tidy` (numbered procedure — intentionally outside Section 3 checkboxes so `check_docs_chain.py` sees zero unticked boxes on the shipped commit):

1. **Fast-Forward Linear `main`**: Run `git checkout main && git merge --ff-only feat/007-release-pipeline-docs-audit-tidy` (preserves all `13` `shipped:` SHAs from `78657f2` through Milestone `007` as direct ancestors of `main`).
2. **Verify Clean `main`**: Run `make clean && GOPROXY=off make verify && GOPROXY=off make eval && make check-bands` on `main` and confirm `git status --short` is completely empty and `check_docs_chain.py` validates all `13` shipped commits.
3. **Prune Merged Local Branches**: Run safe lowercase delete `git branch -d feat/001-phase0-kaiscore-foundation feat/002-phase1-kaiscore-engine-cli feat/002b-llm-only-nl-local-kubectx feat/003-phase2-generative-bubbletea-tui feat/003b-tui-thinking-redaction-ui feat/004-phase3-async-s1-sre-cockpits feat/005-phase4-hitl-remediation-mcp feat/005b-tui-ux-resize-header-models-palette feat/007-release-pipeline-docs-audit-tidy` (leaving only `main`).
4. **HARD PAUSE Before Remote GitHub Operations**: Stop completely and report consolidated `main` HEAD SHA, full verification proof, and Spec §5's Human GitHub Bootstrap Runbook (`gh repo create cc4i/kais` & `cc4i/homebrew-tap`, GitHub App / PAT secrets & `vars.RELEASE_PLEASE_APP_ID`, branch protection on `Docs & SDLC Gates (zero-dependency)` / `Verify Artifact Chain, Firewall & Go Suite` / `Semantic PR Title`, and human-executed `git push -u origin main` outside `agent_guard.py`) for explicit user approval.
