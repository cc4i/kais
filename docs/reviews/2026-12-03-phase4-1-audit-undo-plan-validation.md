# Plan Adversarial Review — Phase 4.1 Structural Audit Sanitization, `:audit` & Safe RFC 7396 `kais undo` (Round 1)

> `plan-validator` · 3 independent read-only skeptics · default-to-reject · 2-of-3 majority gate per `docs/REVIEW.md`

| Field | Value |
| :--- | :--- |
| Milestone | `005.1` (`phase4-1-audit-undo`) |
| Artifact | [`docs/plans/2026-12-03-phase4-1-audit-undo-plan.md`](../plans/2026-12-03-phase4-1-audit-undo-plan.md) |
| Linked Spec | [`docs/specs/2026-12-03-phase4-1-audit-undo-design.md`](../specs/2026-12-03-phase4-1-audit-undo-design.md) (`status: approved`) |
| Date | 2026-12-03 |
| Rounds | 1 (cap: 3 per `docs/REVIEW.md`) |
| Verdict | **APPROVED (2-of-3 majority, 0 confirmed Blockers)** |

---

## 1. Panel Verdicts

| Skeptic | Focus | Verdict | Blockers |
| :--- | :--- | :--- | :--- |
| Plan Skeptic 1 | Spec Fidelity & Carry-Over | **APPROVED** | 0 |
| Plan Skeptic 2 | File Map, Ordering & Gates | **APPROVED** | 0 |
| Plan Skeptic 3 | Security, Firewall & Test Risks | REJECTED (1-vote Blocker folded in below) | 1 (unconfirmed, resolved) |

---

## 2. Findings Folded Into the Plan (Zero Churn)

Although zero Blockers reached the 2-of-3 confirmation threshold, the following verified 1-vote and Important findings were folded directly into `docs/plans/2026-12-03-phase4-1-audit-undo-plan.md`:

| Finding | Votes | Resolution |
| :--- | :--- | :--- |
| `B1-pkg-k8s-coverage-gate-unimplementable` | 1/3 | Measured live baseline for `kaiscore/pkg/k8s` is `53.6%` (`client.go`/`informer.go` out of scope); narrowed Section 5 `pkg/k8s` coverage target to `>= 80%` on modified `direct.go` / `client.go` paths while keeping `>= 80%` package-wide on the other 7 packages. |
| `I1-resthelper-cani-error-wrapping` | 1/3 | Added `kaiscore/pkg/k8s/client.go` (`restHelper.CheckAccess`, `client.go:216-218`) to Step 2.3 so production HTTP 403/404/409 errors also wrap `engine.ErrForbidden`/`ErrNotFound`/`ErrConflict`. |
| `I-CI-workflow-paths` & `I-surface-json-stale` | 1/3 (3/3 Nit) | Added `.github/workflows/artifact-integrity.yml` (`.sdlc/scripts/*.py`) and `.sdlc/surface.json` (`.sdlc/guard.json`, `.sdlc/scripts/`) to Section 2 & Step 1.1 so CI passes on push. |
| `I4` step span (`Step 3.1 / 3.3`) + `P1-S1` + `P1-S3` | 2/3 (`I4`), 1/3 (`P1-S1`/`P1-S3`) | Mapped `I4` across `Step 3.1 / 3.3` and added `TestPolicyGateProposeAndApplyRejectSecretGVRAndInvalidOrRedactedPatches` (Step 3.3) and `TestOrchestratorOfflineBareUndoAndActionUndoListZeroClusterCalls` (Step 4.1) to Section 6 `Validation Carry-Over`. |
| `I-commit1-staging-scope` & `FEATURE-MAP.md` stamp | 1/3 | Clarified Step 5.1 ancestor SHA stamp and Step 5.2 Commit 1 explicit staging of Phase 4.1 docs and `.sdlc/` migration files. |

---

## 3. Gate Decision

- **Verdict**: **APPROVED** (2-of-3 majority, `0` confirmed Blockers; all verified adjustments folded in).
- **Next Gate**: Awaiting explicit human approval to promote `docs/plans/2026-12-03-phase4-1-audit-undo-plan.md` to `status: in-progress` and begin Execution Group 1 (Step 1.1).
