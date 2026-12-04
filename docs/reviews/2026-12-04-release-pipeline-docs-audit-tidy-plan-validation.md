---
slug: release-pipeline-docs-audit-tidy
kind: report
status: final
---

# Plan Validation Report: Milestone `007` — Automated Release Pipeline, Changelog, Homebrew Tap, Markdown Audit & Pre-Publish Repo Tidy-Up

**Target Plan**: [`docs/plans/2026-12-04-release-pipeline-docs-audit-tidy-plan.md`](../plans/2026-12-04-release-pipeline-docs-audit-tidy-plan.md) (`status: draft`)  
**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md) (`status: approved`)  
**Panel**: 3 Independent Read-Only Skeptics (`p07-skeptic-seq`: Sequencing / TDD Ordering / File Change Map / Verify Continuity; `p07-skeptic-gov`: SDLC Governance / Hooks / Firewalls / Hygiene / Hard Pause; `p07-skeptic-rigor`: Spec Fidelity / Zero-Decision Rule / Offline Proof Rigor / Carry-Over Tests)  
**Date**: 2026-12-04  
**Verdict**: **PASSED (3-of-3 unanimous APPROVED on Round 2 ≤ 3, 0 Blockers, 0 Importants, 0 Nits)**

---

## 1. Round-by-Round Vote Summary

| Round | `p07-skeptic-seq` (Sequencing / Map) | `p07-skeptic-gov` (Gov / Hooks / Firewalls) | `p07-skeptic-rigor` (Fidelity / Offline Rigor) | Blockers Raised | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | **APPROVED** (0 Blockers, 3 Importants, 2 Nits) | **APPROVED** (0 Blockers, 3 Importants, 1 Nit) | REJECTED (1 Blocker, 6 Importants, 3 Nits) | 1 (1-vote, resolved) | Revise plan |
| Round 2 | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **0** | **PASSED (3/3 unanimous)** |

---

## 2. Resolved Findings Across Rounds 1–2

1. **B1 (`p07-skeptic-rigor` B1 + `p07-skeptic-seq` N2 — Immutability Proof Split for File #62)**: Split immutability checks across Steps 3.4, 4.3, and Section 5 into (a) empty `git diff a90122d --` across the `61` previously tracked immutable files (`11` intents + `10` specs + `12` plans + `28` reviews) and (b) newly tracked file #62 (`docs/intent/2026-12-04-kopilot-live-voice-steering-intent.md`) matching verified baseline SHA-256 `9c540e04829faf20d25d3695d9902882b4be928bdaf840cce3e5f561371ed24f`.
2. **Confirmed 3/3 (`GOV-P2`, `SEQ-I1`, `RIGOR-N2` — Commit 1 Self-Containment & Unticked Box Rule)**: Explicitly added `docs/plans/2026-12-04-release-pipeline-docs-audit-tidy-plan.md` (at `status: in-progress` with Step 5.2 unticked `- [ ]` so `check_docs_chain.py:478-492` passes) and `docs/reviews/2026-12-04-release-pipeline-docs-audit-tidy-{spec-validation,plan-validation}.md` to Section 2 File Change Map, Step 5.2 Commit 1, and Section 5 `git ls-tree` proof.
3. **Confirmed 2/3 (`GOV-P1`, `RIGOR-I3` — `golangci-lint` v2 `gosec`/`errcheck` CI Compliance in `release_pipeline_test.go`)**: Mandated `0o700` dirs, `0o600` non-exec files, targeted `//nolint:gosec // <reason>` on test helpers, and added AST check `TestReleasePipelineTestGosecCompliance` (`CO-10`, Step 1.3 & Section 6).
4. **Confirmed 2/3 (`SEQ-I2`, `RIGOR-I1` — Hermetic `CO-5` Real-File Copy of `evals/`)**: Specified copying `evals/{run_evals.py,eval-config.json,manifest.json}` as real files into `t.TempDir()/evals/` (because `evals/run_evals.py:161` resolves `Path(__file__).resolve().parent.parent` with no `--repo` flag), symlinking remaining top-level entries except `.release-please-manifest.json` (`0.2.0`), setting `PYTHONDONTWRITEBYTECODE=1`, and asserting a negative-control planted stale overlay (`./scripts/verify.sh` & `sdlc-guard.json`) FAILS `tmpDir/evals/run_evals.py`.
5. **Confirmed 2/3 (`SEQ-I3`, `RIGOR-I5` — Non-Parallel `var version` Tests)**: Mandated `TestTUIRootVersionFlagAndOverlayPropagation` (`CO-9c`) and `TestCLIVersionFlagAndDepsStdout` (`CO-9d`) run non-parallel with `t.Cleanup` restoring `version`, verified with `-race -count=3`.
6. **Confirmed 2/3 (`GOV-P3`, `RIGOR-I6` — Release PR `"0.2.0"` Safety & `CO-1`/`CO-6`/`CO-8` Rigor)**: Enforced semver regex `^\d+\.\d+\.\d+$` on `.release-please-manifest.json` in `CO-1` (zero literal `"0.1.0"` pin), `yaml.Node` key presence for `permissions:` & structural `ai-evals.yml` `paths:` in `CO-6`, and full non-binary `.claude`/`.agents`/`docs` home-path scanning + `docs/REVIEW.md`/`SCALING_AND_CODEGRAPH.md` drift + stripped code fences + future-proof exclusions in `CO-8`.
7. **Additional Rigor & Nits (`RIGOR-I2`, `RIGOR-I4`, `RIGOR-N3`, 3/3 `N1`)**: Specified `git check-ignore --no-index` + real `scripts/` in `CO-7`, POSIX `.sdlc/scripts/*.sh .sdlc/scripts/*.py` (zero `{sh,py}` bashism) + isolated `exec.LookPath("make")` across all 3 `release-snapshot` branches in `CO-3`, offline sparse-file (`36700159` vs `36700160`) execution of `.goreleaser.yaml`'s `sh -c` size guard in `CO-2`, and exact `-- .claude .gemini .agents docs` pathspec (`--untracked` pre-Commit 1) in Step 4.3 & Section 5.

---

## 3. Verified Carry-Over Tests in Plan Section 6 (`13` Named Tests, All `[ ]`)

All `13` carry-over Go tests (`CO-1`, `CO-2`, `CO-3`, `CO-4`, `CO-5`, `CO-6`, `CO-7`, `CO-8`, `CO-9a`, `CO-9b`, `CO-9c`, `CO-9d`, `CO-10`) map 1-to-1 to Section 3 Red steps and remain unticked `[ ]` while the Plan sits at `status: draft`.

---

## 4. Gate Decision

- **Round 2 Panel Verdicts**: `p07-skeptic-seq` `APPROVED` · `p07-skeptic-gov` `APPROVED` · `p07-skeptic-rigor` `APPROVED` (`0` Blockers, `0` Importants, `0` Nits).
- **Hard Pause Status**: Plan remains strictly at YAML `status: draft` on branch `feat/007-release-pipeline-docs-audit-tidy`, with zero production code/workflow/config/active-doc edits executed. Ready for explicit human approval to promote `status: draft` -> `status: approved` / `status: in-progress` and begin Stage 3 Build.
