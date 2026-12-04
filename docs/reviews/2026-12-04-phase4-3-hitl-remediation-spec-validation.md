---
slug: phase4-3-hitl-remediation
kind: report
status: final
---

# Spec Validation Report: Phase 4.3 (`005.3`) — ADK HITL Dry-Run Remediation, PDB Guards & Rollout Watch

**Target Spec**: [`docs/specs/2026-12-04-phase4-3-hitl-remediation-design.md`](../specs/2026-12-04-phase4-3-hitl-remediation-design.md)  
**Linked Intent**: [`docs/intent/2026-12-03-phase4-3-hitl-remediation-intent.md`](../intent/2026-12-03-phase4-3-hitl-remediation-intent.md)  
**Panel**: 3 Independent Read-Only Skeptics (Skeptic 1: Security, Policy, TOCTOU, PDB & Redaction; Skeptic 2: ADK-Go v2.8.0, Contracts & Existing Tests Compatibility; Skeptic 3: TUI/CLI UX, State Machines & Rollout-Watch Concurrency)  
**Date**: 2026-12-04  
**Verdict**: **PASSED (3-of-3 unanimous APPROVED on Round 3 <= 3, 0 Blockers, 0 remaining Importants/Nits)**

---

## 1. Round-by-Round Vote Summary

| Round | Skeptic 1 (Security) | Skeptic 2 (ADK & Compat) | Skeptic 3 (TUI/CLI & Rollout) | Blockers Raised | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | REJECTED (4 Blockers) | REJECTED (5 Blockers) | REJECTED (5 Blockers) | 10 deduplicated | Revise spec |
| Round 2 | APPROVED (0 Blockers) | REJECTED (1 Blocker: `ADK-R2-B1`) | APPROVED (0 Blockers) | 1 (`ADK-R2-B1` / `SEC-R2-I1`) | Fold Round 2 fix + Importants |
| Round 3 | **APPROVED** (0 Blockers) | **APPROVED** (0 Blockers) | **APPROVED** (0 Blockers) | **0** | **PASSED (3/3 unanimous)** |

---

## 2. Resolved Blockers Across Rounds 1–3

1. **B1 (`3/3` overlap: `SEC-B1`, `ADK-B2`, `ADK-B5`, `ADK-I1` — ADK `functiontool` Turn-2 Rejection, `SkipSummarization=true` & `AfterToolCallback` Hygiene)**: Verified `adk/v2@v2.8.0/tool/functiontool/function.go:204-208` intercepts `Confirmed == false` before `f.handler`, returning `tool.ErrConfirmationRejected`. Specified `PolicyGate.RecordDecision("rejected")` in `ConfirmPending`, `SkipSummarization = true` across all Turn-2 terminal outcomes (`applied`, `rejected`, `conflict`, `denied`, pre-apply error, watch cancel, and Turn-2 `BeforeToolCallback` denial), and `AfterToolCallback` suppression of spurious `"tool-read"`/`"tool-error"` entries for `apply_resource_patch` pauses and PolicyGate-audited outcomes while retaining `"tool-denied"` for `*policy.DeniedError`.
2. **B2 (`2/3` overlap: `ADK-B1`, `TUI-B3` — Decoupled Runner Context & Single `Ctrl-C` Watch Cancel)**: Specified running ADK `runner.Run` inside `ConfirmPending` under `context.WithoutCancel(ctx)` while threading cancellable `ctx` into pre-apply checks and `WatchRolloutReadiness` so `runner/run_node.go:227` always persists Turn 2's `FunctionResponse` cleanly. Added `kais-cli/main.go` `signal.NotifyContext` + interrupt-safe stdin prompt read, TUI reliable `aiDoneMsg` delivery (`stream.go:119-126`) + `StreamDelta.Status` forwarding (`stream.go:104`), and 1st/2nd `Ctrl-C` handling in `internal/tui/model.go` preserving `AuditID` and `:undo <id> --dry-run`.
3. **B3 (`3/3` overlap: `TUI-B1`, `ADK-B3`, `SEC-I2` — `handleDiagnose` View Promotion, Selective `InvalidatePendingIfStale` & `SessionID` Propagation)**: Specified `ViewDiffConfirmation` promotion and full HITL/rollout/audit propagation in both `handleDiagnose` (`orchestrator.go:604-641`) and `handleNaturalLanguage` (`orchestrator.go:695-725`); replaced unconditional `syncContext` invalidation with `InvalidatePendingIfStale(liveCtx, liveEpoch, "context-switched")` so mid-turn `switch_kube_context -> apply_resource_patch` stays valid while real context/epoch drift invalidates; propagated `PendingConfirmation.SessionID` across CLI and TUI (`TUI-R2-I1` / `ADK-R2-I1`, protecting against `onClusterSwitched()` session rotation).
4. **B4 (`2/3` overlap: `ADK-B4`, `TUI-I1` — `Action.Validate()` Exemption for `ActionConfirm`)**: Exempted `ActionConfirm` from non-empty `Action.Input` in `kaiscore/pkg/engine/contracts.go:401-409` while requiring `Confirm != nil`, non-empty `ConfirmationID`, and `!(Force && !Approved)`, preserving non-empty `Input` for all other 5 `ActionKind`s (`contracts_test.go:38-68`).
5. **B5 (`3/3` unanimous: `SEC-B4`, `ADK-I3`, `TUI-I5` — Unambiguous Unforced-PDB Consumption & Audit)**: Pinned TUI local blocking of plain `a` (without dispatching `ActionConfirm`) while `ConfirmPending(Approved=true, Force=false)` on any PDB blocker unconditionally consumes/closes the pending confirmation, appends a scrubbed `"denied"` `AuditRecord`, sets `SkipSummarization = true`, and returns `ConfirmOutcome = "denied"` + `AuditID`.
6. **B6 (`SEC-B2` — Bypass `DirectReader.CanI` Cache for Mutating Verbs)**: Required `DirectReader.CanI` (`kaiscore/pkg/k8s/direct.go:222-248`) to bypass the 5-minute `canICache` for mutating verbs (`patch`, `update`, `create`, `delete`, `deletecollection`) while preserving read-verb caching (`k8s_test.go:174-191`).
7. **B7 (`SEC-B3` + Round 2 `ADK-R2-B1` / `SEC-R2-I1` — Patch Identity/RV Validation, Turn-2 Pinned Execution & CLI `--yes` Scope Guard)**: Kept `metadata.resourceVersion` allowed in `validateIncomingPatch` (`gate.go:107-128`) for Turn-2 `ApplyApprovedPatch` after `policy.InjectResourceVersion` while rejecting `metadata.uid`; rejected caller-supplied `metadata.resourceVersion` in `ProposePatch` (`gate.go:203-271`) and Turn-1 `apply_resource_patch`; rejected mismatched `metadata.namespace`/`metadata.name` across all three; pinned Turn-2 execution strictly to Turn-1 `(target, pinnedPatch, expectedRV)`; added `--yes` context and normalized `-n` (`"all"`/`"-"` -> `""`) scope guards in `kais-cli`.
8. **B8 (`TUI-B2` — TUI `viewHistory` Zombie-Pending `Esc` Trap & In-Flight `Esc` Guard)**: Specified in-place replacement (`pushHistory=false`) for `ActionConfirm` results, clearing `PendingConfirmation` across `currentView` and all `viewHistory` entries on completion/new prompt/context switch, ignoring `Esc` alongside `a`/`f`/`x` while `ActionConfirm` is in-flight, and updating `priorFocus = FocusCanvas` when a pending view arrives under an open overlay.
9. **B9 (`TUI-B4` + Round 2 `TUI-R2-I2` — Rollout Generation Barrier & Scale-to-Zero / Strategy Math)**: Gated BOTH `"ready"` and condition-based `"degraded"` checks on `status.observedGeneration >= max(metadata.generation, minGen)`, defaulted absent `spec.replicas` to `1`, required `status.replicas == updatedReplicas` (`0` when `desired == 0`) on Deployments and `status.replicas == 0` when `desired == 0` on StatefulSets, and clarified `OnDelete`, StatefulSet `partition > 0`, and transient 5xx/429 retry vs permanent 404/403 `Get` errors.
10. **B10 (`TUI-B5` — Explicit `kais-cli` Exit Codes, Early `--format` Validation & Formatter Output)**: Added upfront `--format` validation, explicit exit `0` vs exit `1` contract across every confirmation and rollout outcome (including `EOF`/`SIGINT` and `conflict`/`denied`/`invalidated`/`degraded`/`timed-out`), `format.go` rendering for `PDBWarnings`/`Rollout`/`:undo`, and suppressed `stderr` status noise under `--format json`.

---

## 3. Carry-Over Red Tests for Stage 2b Plan (`Validation Carry-Over`)

Per `docs/REVIEW.md`, all confirmed Importants and high-risk resolved Blocker invariants carry into the Stage 2b Plan as named Red tests:

| Carry-Over ID | Source | Package(s) | Required Behavioral Red Test |
| :--- | :--- | :--- | :--- |
| `CO-1` | `SEC-B1`, `ADK-B2`, `ADK-B5` | `pkg/agent` | `TestConfirmPendingSkipSummarizationAndAfterToolAuditHygieneAcrossOutcomes` (Turn-1 pause, Turn-2 `applied`/`rejected`/`conflict`/`denied`/pre-apply error/`BeforeToolCallback` denial emit zero extra LLM calls and zero spurious `tool-read`/`tool-error` records while preserving `tool-denied`) |
| `CO-2` | `ADK-B1`, `TUI-B3` | `pkg/agent` | `TestConfirmPendingWithoutCancelPreservesAuditIDAndSessionHistoryOnWatchCancel` (post-apply `Ctrl-C` stops only watch, persists Turn-2 `FunctionResponse` cleanly, returns `AuditID` + `:undo` chip; pre-apply cancel writes zero patches and returns `context.Canceled`) |
| `CO-3` | `SEC-B2` | `pkg/k8s` | `TestDirectReaderCanIBypassesCacheForMutatingVerbsAndCachesReads` (`patch`/`update`/`create`/`delete`/`deletecollection` always hit live SSAR; read verbs stay cached per `k8s_test.go:174-191`) |
| `CO-4` | `SEC-B3`, `ADK-R2-B1`, `SEC-R2-I1` | `pkg/policy`, `pkg/agent` | `TestPolicyGateProposeRejectsCallerRVWhileApplyApprovedAcceptsInjectedRV` (Turn-1/`ProposePatch` rejects `metadata.resourceVersion`, `metadata.uid`, and mismatched `metadata.namespace`/`name`; Turn-2 executes from pinned `(target, pinnedPatch, expectedRV)` and succeeds with `InjectResourceVersion`) |
| `CO-5` | `SEC-I1`, `SEC-B4`, `ADK-I3`, `TUI-I5` | `pkg/k8s`, `pkg/agent` | `TestEvaluatePDBBlockersNonPodSkipAndFailClosedErrors` + `TestConfirmPendingUnforcedPDBBlockerConsumesAndAuditsDenied` (non-pod/cluster-scoped skip PDB list; `matchLabels`/`matchExpressions`/`{}`/nil/0-replica template/post-apply labels/403/malformed fail-closed; pre-apply PDB drop; direct unforced `ConfirmPending` consumes pending + audits `"denied"`) |
| `CO-6` | `SEC-I3`, `ADK-I2`, `SEC-R2-I2` | `pkg/agent`, `pkg/policy` | `TestRedactionOfRequestedConfirmationsPDBWarningsRolloutAndRecordDecision` (`scrubEventInPlace` scrubs `ev.Actions.RequestedToolConfirmations` even with `Content==nil` while preserving `fcID` map keys and high-entropy Anthropic/OpenAI/ADK `originalFunctionCall.id`; `scrubViewSpec` scrubs `PDBWarnings`/`PendingConfirmation`/`Rollout.Message`; `RecordDecision` allowlists decisions + `ScrubText` + `ScrubInlineKV`) |
| `CO-7` | `SEC-I4`, `ADK-B3`, `TUI-B1` | `pkg/agent`, `pkg/orchestrator` | `TestParallelApplyWithContextSwitchOrReadAndSelectiveSyncContextInvalidation` (parallel `apply_resource_patch` cap=1, sibling read cannot clobber pending view, sibling `switch_kube_context` invalidates; mid-turn `switch -> apply` survives post-`Analyze` `syncContext` while `A->B->A` epoch bump invalidates; `handleDiagnose --deep` promotes `ViewDiffConfirmation`; direct `ActionConfirm` checks policy + `syncContext`) |
| `CO-8` | `ADK-B4`, `TUI-I1` | `pkg/engine` | `TestActionConfirmValidateAllowsEmptyInputAndRejectsInvalidDecision` (`ActionConfirm` exempts `Input`, rejects nil `Confirm`, empty `ConfirmationID`, or `Force && !Approved`; other 5 `ActionKind`s unchanged) |
| `CO-9` | `TUI-B4`, `TUI-I3`, `TUI-R2-I2` | `pkg/k8s` | `TestWatchRolloutReadinessGenerationBarrierStrategiesZeroReplicasAndTransientErrors` (generation barrier gates BOTH `ready` and `degraded`; absent `spec.replicas` defaults to 1; Deployment & StatefulSet `desired == 0` wait for `status.replicas == 0`; StatefulSet `partition > 0` & `OnDelete`; DaemonSet `OnDelete`; transient 5xx/429 retry vs permanent 404/403 `degraded`) |
| `CO-10` | `TUI-B2`, `TUI-I4`, `TUI-R2-I1`, `ADK-R2-I1` | `internal/tui` | `TestModelConfirmInPlaceHistoryScrubOverlayFocusAndMidTurnSwitchSessionID` (in-place replace `pushHistory=false`, `viewHistory` pending scrub, in-flight `Esc` ignored, overlay open updates `priorFocus=FocusCanvas`, mid-turn `switch_kube_context` + `onClusterSwitched()` still sends `PendingConfirmation.SessionID`, 1st `Ctrl-C` preserves `aiDoneMsg` `AuditID`/`:undo` chip, 2nd `Ctrl-C` escapes, `StreamDelta.Status` renders sanitized) |
| `CO-11` | `TUI-I2` | `internal/tui` | `TestRenderDiffConfirmationHITLOutcomesAndRolloutCard` (outcome-specific policy banners/footers, `PendingConfirmation.PDBWarnings` fallback, `Rollout` card even when `DiffPreview == nil`, escape sanitization, preserving `views_test.go:475-527,945-1010` and `keymap_test.go:78-84,275,293`) |
| `CO-12` | `TUI-B5`, `TUI-I6`, `SEC-I2`, `SEC-R2-I2` | `cmd/kais-cli` | `TestCLIHITLFlagsScopeGuardPromptsSIGINTFormatAndExitCodes` (flag conflicts + upfront `--format` validation, `--yes` context & normalized `-n` scope guard, `[y/N]` & `[f/N]` where `y` rejects, `EOF`/non-TTY/`--format json` fail-closed with clean JSON stdout, `SIGINT` at prompt vs watch, `format.go` `Rollout`/`PDBWarnings`/`:undo` output, exit `0` vs `1` matrix) |

---

## 4. Gate Decision

- **Round 3 Panel Verdicts**: Skeptic 1 (Security) `APPROVED` · Skeptic 2 (ADK & Compat) `APPROVED` · Skeptic 3 (TUI/CLI & Rollout) `APPROVED` (0 Blockers, 0 remaining Importants, 0 Nits).
- **Next Gate**: Present [`docs/specs/2026-12-04-phase4-3-hitl-remediation-design.md`](../specs/2026-12-04-phase4-3-hitl-remediation-design.md) for explicit human approval (`status: approved`) before Stage 2b Plan authoring (`plan-author`).
