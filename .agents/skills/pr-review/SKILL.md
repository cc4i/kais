---
name: pr-review
description: "Stage 5 (Deploy). Run the verification and review policy checks (make verify, make audit, make eval) plus independent diff audit, report the verdict and findings by severity per docs/REVIEW.md, and prepare the PR. Replaces the former /review-pr command."
---

# PR Review Skill

Use this skill when a branch is ready for a pull request. Invoke it as `/pr-review` in Claude Code or Cursor.

## 🎯 Process
1. **Preconditions**: `make verify` and `make eval` pass, and the plan's checkboxes are complete.
2. **Run the automated checks**: run `make verify`, `make audit`, and `make eval` locally; in GitHub Actions, `.github/workflows/ai-pr-review.yml` and `.github/workflows/artifact-integrity.yml` enforce the full policy, firewall, and test gates:
   1. Secret and credential scanning (no hardcoded tokens or keys).
   2. AST security and anti-pattern analysis (`eval`, `exec`, shell injection).
   3. Spec acceptance compliance against Gherkin criteria in `docs/specs/`.
   4. Semantic review (Gemini, Claude, or OpenAI API when keys are configured).
3. **Diff review**: run the `adversarial-review` skill (diff pass) or the `verifier` subagent for an independent read.
4. **Report**: verdict (`PASS`, `CHANGES_REQUESTED`, `BLOCKED`) and findings by severity (`Blocker`, `Important`, `Nit`) per `docs/REVIEW.md`. Save formal reports with `docs/templates/review.template.md` under `docs/reviews/`.
5. **Ship**: open the PR from the `feat/` branch. Merge only with `gh pr merge --merge` (squash and rebase merges are blocked so plan `shipped:` SHAs stay on `main`). After merge, stamp the plan `status: shipped` with `shipped: <sha>`.

## Boundaries
- Never push to `main`, use `--no-verify`, or merge with `--squash`/`--rebase`.
