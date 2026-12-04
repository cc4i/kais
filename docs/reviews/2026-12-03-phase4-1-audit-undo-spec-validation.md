# Spec Adversarial Review — Phase 4.1 Structural Audit Sanitization, `:audit` & Safe RFC 7396 `kais undo` (Round 1 -> Round 2)

> `spec-validator` · 3 independent read-only skeptics · default-to-reject · 2-of-3 majority gate per `docs/REVIEW.md`

| Field | Value |
| :--- | :--- |
| Milestone | `005.1` (`phase4-1-audit-undo`) |
| Artifact | [`docs/specs/2026-12-03-phase4-1-audit-undo-design.md`](../specs/2026-12-03-phase4-1-audit-undo-design.md) |
| Linked Intent | [`docs/intent/2026-12-03-phase4-1-audit-undo-intent.md`](../intent/2026-12-03-phase4-1-audit-undo-intent.md) |
| Date | 2026-12-03 |
| Rounds | 2 (cap: 3 per `docs/REVIEW.md`) |
| Verdict | **APPROVED (3-of-3 unanimous, 0 confirmed Blockers remaining)** |

---

## 1. Round 1 -> Round 2 Blocker Resolution

| ID | Votes | Severity | Summary | Resolution (Verified Round 2) |
| :--- | :--- | :--- | :--- | :--- |
| `B1-undo-check-precedence` | 3/3 | Blocker | §3.2 ordered duplicate-rollback rejection ahead of `CheckMutation`, breaking `kaiscore/pkg/policy/undo_context_test.go:88-101` (`--readonly` `*policy.DeniedError`), while `undo_context_test.go:58` requires context mismatch ahead of `CheckMutation`. | Fixed in Scenario 2.3, §3.2 Sequence Diagram, and §5 (`undo_context_test.go:45-102`). All 3 skeptics confirmed clean. |
| `B2-prediff-redacted-snapshot` | 2/3 | Blocker | Checking `<REDACTED` only after symmetric RFC 7396 diff allowed `"<REDACTED>" == "<REDACTED>"` cancellation to execute silent half-rolled-back writes and contradicted `ListUndoable` (`"redacted-snapshot"`). | Fixed in Scenario 2.3, §3.2 Sequence Diagram, and §4.2 to fail closed on `<REDACTED` or structural secrets in `PreApplyYAML` before diffing (with post-diff `JSONContainsRedacted` retained as defense-in-depth). All 3 skeptics confirmed clean. |

Also folded into Round 2: Scenario 2.2 `!isFull(live) || !isFull(before)` alignment, additive `ViewSpec.ConfirmOutcome` (`"rollback-preview"` | `"rollback-applied"`), fail-closed `AuditStore.List()` consistency across preview & live rollback, `WithScrubber(nil)` default, JSON-object patch note, and minor `file:line` citation updates.

---

## 2. Confirmed Importants — Carry-Over Named Tests for Stage 2b Plan

Per `docs/REVIEW.md`, confirmed Importants become named Red tests in the Plan's `Validation Carry-Over` table rather than gating spec promotion:

| Finding ID | Votes | Area | Proposed Named Test |
| :--- | :--- | :--- | :--- |
| `I1-k8s-schema-keys` | 3/3 | `redact` / `policy` | `TestSanitizeManifestAndDiffPreserveStandardK8sSchemaKeys` |
| `I2-audit-append-html-escape` | 3/3 | `policy` | `TestAuditStoreAppendDisablesHTMLEscapingForRedactedMarkers` |
| `I3-rfc7396-numeric-equiv` | 3/3 | `policy` | `TestComputeRFC7396RollbackPatchNumericEquivalenceAndEmptyRV` |
| `I4-warning-error-redaction` | 2/3 | `policy` | `TestAuditWarningsAndPolicyErrorsNeverLeakRawSecrets` |
| `I5-apply-prevalidate-preview` | 2/3 | `policy` | `TestApplyApprovedPatchSanitizesPreApplyBeforeClusterWrite` |
| `I6-audit-chips-and-ref-isolation` | 2/3 | `orchestrator` / `tui` | `TestEnrichViewAndTUIModelPreserveAuditUndoChips`, `TestAuditTableRowCursorDoesNotPolluteActiveResourceAcrossContexts` |
| `I7-offline-audit-and-flag-parsing` | 2/3 | `kais-cli` / `orchestrator` | `TestCLIAuditAndUndoListSucceedOfflineWithoutKubeconfig`, `TestTier0AuditAndUndoRejectUnknownAndConflictingFlags` |
| `I8-diff-outcome-and-empty-yaml-fallback` | 2/3 | `policy` / `tui` / `kais-cli` | `TestRenderDiffConfirmationRollbackPreviewVsApplied`, `TestPolicyGateScrubPreviewPreservesFallbackDiffWhenPreOrPostEmpty` |

---

## 3. Gate Decision

- **Round 2 Panel Verdicts**: Skeptic 1 (Security) `APPROVED` · Skeptic 2 (Contracts) `APPROVED` · Skeptic 3 (Edge Cases) `APPROVED` (0 Blockers, 0 net-new Importants, 0 Nits).
- **Next Gate**: Awaiting explicit human approval to promote `docs/specs/2026-12-03-phase4-1-audit-undo-design.md` to `status: approved` and begin Stage 2b (`plan-author`).
