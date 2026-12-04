---
slug: phase4-1-audit-undo
kind: plan
status: shipped
shipped: a6f13b5
parent: docs/specs/2026-12-03-phase4-1-audit-undo-design.md
---

# Plan: Phase 4.1 — Structural Audit Sanitization, `:audit` & Safe RFC 7396 `kais undo`

**Linked Spec**: [`docs/specs/2026-12-03-phase4-1-audit-undo-design.md`](../specs/2026-12-03-phase4-1-audit-undo-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-03  
**Status**: Completed

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone `005.1` (fail-closed `v1/secrets` protection, structural audit sanitization, RFC 7396 rollback, K8s error sentinels, and Tier-0 `:audit`/`:undo` across Orchestrator, `kais-cli`, and `kais-tui`) plus repair the `.sdlc/scripts/` root-path regressions introduced by the `.sdlc/` layout migration.
- **Strategy**: Vertical-slice behavioral TDD (`Red -> Green -> Refactor -> GOPROXY=off make verify`) across 5 sequential execution groups, referencing the approved spec rather than restating its rules.
- **Hard Pause**: Zero `.go` or `.sdlc/scripts/` edits execute until this plan passes `plan-validator` (`0` confirmed Blockers) and receives explicit human approval to promote to `status: in-progress`.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `.sdlc/scripts/check-artifacts.sh` | Modify | Resolve `ROOT_DIR` from `.sdlc/scripts/`, check `.agents/{skills,agents}`, invoke sibling scripts |
| `.sdlc/scripts/verify.sh` | Modify | Resolve `ROOT_DIR` and `.sdlc/surface.json` / `.sdlc/scripts/*` cleanly |
| `.sdlc/scripts/generate_docs_index.py` | Modify | Resolve `REPO` via `_resolve_repo_root` so `make docs-index` works without `--repo` |
| `.sdlc/scripts/check_feature_map.py` | Modify | Resolve `REPO` via `_resolve_repo_root` and read `.sdlc/surface.json` (fallback `sdlc-surface.json`) |
| `.sdlc/scripts/check-control-bands.py` | Modify | Resolve repo root from `.sdlc/scripts/` and read `.sdlc/bands.yaml` (fallback `bands.yaml`) |
| `.sdlc/scripts/install-hooks.sh` | Modify | Resolve `ROOT_DIR` from `.sdlc/scripts/` |
| `.sdlc/surface.json` | Modify | Update legacy `sdlc-guard.json` / `scripts/` triggers to `.sdlc/guard.json` / `.sdlc/scripts/` |
| `.github/workflows/artifact-integrity.yml` | Modify | Invoke `.sdlc/scripts/*.py` instead of deleted `scripts/*.py` so CI docs job passes |
| `AGENTS.md` | Modify | Replace removed `.claude/agents/verifier.md` / `.gemini/agents/auditor.md` path with `.agents/agents/verifier.md` |
| `kaiscore/pkg/engine/contracts.go` | Modify | Add `ErrConflict`, `ErrForbidden`, `ErrNotFound`, `AuditSummaryRow`, and `ViewSpec.{AuditID,ConfirmOutcome}` (Spec §3.3) |
| `kaiscore/pkg/engine/contracts_test.go` | Modify | Unit tests for `AuditSummaryRow` and `ViewSpec.{AuditID,ConfirmOutcome}` JSON tags and validation |
| `kaiscore/pkg/redact/scrub.go` | Modify | Add `ScrubExplicitPatterns`, `HasExplicitSecret`, `ScrubInlineKV`; preserve `sha384:`/`sha512:` digests (Spec §3.3) |
| `kaiscore/pkg/redact/redact_test.go` | Modify | Unit tests for explicit-pattern, inline-KV, custom-pattern, and digest preservation |
| `kaiscore/pkg/k8s/direct.go` | Modify | Wrap `apierrors.IsConflict`/`IsForbidden`/`IsNotFound` with `engine.ErrConflict`/`ErrForbidden`/`ErrNotFound` across `Get`, `List`, `CanI`, `DryRunPatch`, `ApplyPatch` (Spec Scenario 2.3) |
| `kaiscore/pkg/k8s/client.go` | Modify | Wrap HTTP 403/404/409 responses in `restHelper.CheckAccess` (`client.go:216-218`) with `engine.ErrForbidden`/`ErrNotFound`/`ErrConflict` |
| `kaiscore/pkg/k8s/direct_test.go` | Create | Unit and RV characterization tests for `DirectReader.{Get,List,CanI,DryRunPatch,ApplyPatch}` and `restHelper.CheckAccess` error wrapping |
| `kaiscore/pkg/policy/audit.go` | Modify | Disable HTML escaping in `Append`, reject empty ID in `FindByID`, keep `List()` fail-closed, add `ListWithWarnings()` (Spec §3.3) |
| `kaiscore/pkg/policy/sanitize.go` | Create | Implement `IsSecretGVR`, `SanitizeManifestForAudit`, `SanitizeYAMLForAudit`, `ScrubPatchForAudit`, `PatchHasStructuralSecret`, `YAMLHasStructuralSecret`, `JSONContainsRedacted`, `BuildUnifiedDiff`, `ComputeRFC7396RollbackPatch`, `InjectResourceVersion` (Spec Scenarios 1.1–1.3, 2.1–2.2, §3.3) |
| `kaiscore/pkg/policy/sanitize_test.go` | Create | Behavioral tests for secret GVR detection, K8s schema key preservation, base64 `binaryData`, container `args`/`env`, RFC 7396 tombstones, numeric equivalence, and `<REDACTED` guards |
| `kaiscore/pkg/policy/gate.go` | Modify | Add `WithScrubber`, `ReadOnly`, `ListUndoable`; enforce fail-closed secret/patch/preview sanitization in `ProposePatch`/`ApplyApprovedPatch` (keeping 10-arg signature) and 5-step RFC 7396 `Undo`/`UndoForContext` (Spec Scenarios 1.1–2.3) |
| `kaiscore/pkg/policy/policy_test.go` | Modify | Add tests for `WithScrubber`, `ReadOnly`, `ListUndoable`, `AuditStore.ListWithWarnings`, pre-write `ApplyApprovedPatch` validation, and full-manifest RFC 7396 undo |
| `kaiscore/pkg/policy/undo_context_test.go` | Modify | Add tests verifying 5-step `UndoForContext` precedence, pre-diff redacted snapshot rejection, and corrupt-log fail-closed behavior |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Dispatch cluster-free `:audit` / `:undo --list` ahead of `o.active()`, wire `:undo` and `ActionUndo` with `AuditID`/`ConfirmOutcome` and `TableRow.Ref == nil` on `:audit` (Spec Scenarios 3.1, 3.3, §3.4) |
| `kaiscore/pkg/orchestrator/router_tier0.go` | Modify | Add strict token parser for `audit` and `undo` rejecting unknown/conflicting flags without breaking existing Tier-0 commands (Spec §3.4) |
| `kaiscore/pkg/orchestrator/enrich.go` | Modify | Preserve explicit `:audit` `Undo` chips ahead of candidate/System-1 chips during `EnrichView` (Spec Scenario 3.1) |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Tests for offline `:audit`, `:undo` dry-run/live/flag errors, `ActionUndo` compatibility, chip preservation, and cross-context `ActiveResource` isolation |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Wire `.WithScrubber(scrubber)` onto `policy.NewGate`, add `audit` subcommand, extend `undo` with `--list` / offline execution / strict arg validation (Spec Scenarios 3.1–3.2, §3.4, §5) |
| `kaiscore/cmd/kais-cli/format.go` | Modify | Render `ConfirmOutcome` and `AuditID` in `table` and `md` rollback outputs (Spec Scenario 3.3) |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Seed `engine.GVRDeployments` (`prod/checkout-api`) in `newCLIFixture()` (`cli_test.go:95-138`); add tests for `audit`, `undo --list`, offline mode, flag matrix, custom-pattern scrubber wiring, and `format.go` output |
| `cmd/kais-tui/root.go` | Modify | Wire `.WithScrubber(scrubber)` onto `policy.NewGate` (Spec §5) |
| `cmd/kais-tui/root_test.go` | Modify | Verify `cmd/kais-tui` wires custom redaction patterns into `PolicyGate` |
| `internal/tui/model.go` | Modify | Preserve existing `:audit` `Undo` chips in `mergeEnrichedChips` (`model.go:476-501`) (Spec Scenario 3.1) |
| `internal/tui/views.go` | Modify | Render `ConfirmOutcome` and `SanitizeInline(AuditID)` in `renderDiffConfirmation` (`views.go:1488-1543`) and replace stale Phase 2 copy (`views.go:1540,1634`) (Spec Scenario 3.3) |
| `internal/tui/model_test.go` | Modify | Test TUI `:audit` chip preservation under async enrichment and cross-context `ActiveResource` isolation |
| `internal/tui/views_test.go` | Modify | Test `renderDiffConfirmation` rollback preview vs applied outcome and ANSI-sanitized `AuditID` |
| `evals/eval-config.json` | Modify | Add Phase 4.1 directive invariants for `pkg/engine`, `pkg/redact`, `pkg/policy`, and `cmd/kais-cli` |
| `evals/manifest.json` | Modify | Refresh dataset SHA-256 via `python3 .sdlc/scripts/audit_eval_integrity.py --update-manifest` |
| `docs/FEATURE-MAP.md` | Modify | Document Phase 4.1 audit sanitization, `:audit`, RFC 7396 `undo`, and `.sdlc/` governance surfaces |
| `docs/INDEX.md` | Modify | Regenerated via `make docs-index` |
| `docs/plans/00-ROADMAP.md` | Modify | Transition Milestone `005.1` (`IN_CONSTRUCTION` at Step 1.1; `COMPLETED` at Step 5.2 Commit 2) |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Plan Activation & `.sdlc/` Harness Path Repair
- [x] **Step 1.1 (Activate & Repair)**: Verify feature branch `feat/005-phase4-hitl-remediation-mcp`, promote this plan to `status: in-progress`, update Milestone `005.1` in `docs/plans/00-ROADMAP.md` to `IN_CONSTRUCTION`, fix the 6 `.sdlc/scripts/` root/config paths (`check-artifacts.sh`, `verify.sh`, `generate_docs_index.py`, `check_feature_map.py`, `check-control-bands.py`, `install-hooks.sh`), `.sdlc/surface.json`, `.github/workflows/artifact-integrity.yml`, and `AGENTS.md` verifier path, then run `make docs-index && GOPROXY=off make verify && GOPROXY=off make eval && GOPROXY=off make check-bands`.

### Execution Group 2: Domain Contracts, Redact Helpers & K8s Error Wrapping (TDD)
- [x] **Step 2.1 (Red -> Green -> Refactor, `kaiscore/pkg/engine`)**: Write failing tests in `contracts_test.go` for `ErrConflict`/`ErrForbidden`/`ErrNotFound`, `AuditSummaryRow`, and `ViewSpec.{AuditID,ConfirmOutcome}` JSON serialization (`Spec §3.3`); implement in `contracts.go`.
- [x] **Step 2.2 (Red -> Green -> Refactor, `kaiscore/pkg/redact`)**: Write failing tests in `redact_test.go` for `ScrubExplicitPatterns`, `HasExplicitSecret`, `ScrubInlineKV`, custom patterns, and `sha384:`/`sha512:` digest preservation (`Spec Scenario 1.2, §3.3`); implement in `scrub.go`.
- [x] **Step 2.3 (Red -> Green -> Refactor, `kaiscore/pkg/k8s`)**: Write failing tests in `direct_test.go` for `409 Conflict` / `403 Forbidden` / `404 Not Found` sentinel wrapping across `DirectReader.{Get,List,CanI,DryRunPatch,ApplyPatch}` and `restHelper.CheckAccess` plus `DryRunPatch`/`ApplyPatch` RV characterization (`Spec Scenario 2.3`); implement in `direct.go` and `client.go`.
- [x] **Step 2.4 (Group Verify)**: Run `GOPROXY=off make verify`.

### Execution Group 3: Structural Sanitization, `AuditStore` & Safe RFC 7396 Rollback (TDD)
- [x] **Step 3.1 (CLI Fixture Seed & `AuditStore` Red -> Green -> Refactor)**: Seed `engine.GVRDeployments` (`prod/checkout-api`) in `kaiscore/cmd/kais-cli/cli_test.go:95-138` (`newCLIFixture()`). Write failing tests in `policy_test.go` for `TestAuditStoreAppendDisablesHTMLEscapingForRedactedMarkers`, `FindByID("")`, fail-closed `List()`, and `ListWithWarnings()` (`TestAuditWarningsAndPolicyErrorsNeverLeakRawSecrets`); implement in `kaiscore/pkg/policy/audit.go`.
- [x] **Step 3.2 (`sanitize.go` Red -> Green -> Refactor)**: Write failing tests in `sanitize_test.go` covering `Spec Scenarios 1.1–1.3, 2.1–2.2` plus carry-over tests `TestSanitizeManifestAndDiffPreserveStandardK8sSchemaKeys`, `TestComputeRFC7396RollbackPatchNumericEquivalenceAndEmptyRV`, multi-doc YAML rejection, base64 `ConfigMap.binaryData`, container `env`/`command`/`args`, RFC 7396 `null` tombstones, and `<REDACTED` / `\u003cREDACTED` detection; implement `kaiscore/pkg/policy/sanitize.go`.
- [x] **Step 3.3 (`gate.go` Red -> Green -> Refactor)**: Write failing tests in `policy_test.go` and `undo_context_test.go` covering `WithScrubber` (including `nil` fallback), `ReadOnly()`, `ListUndoable` (9 canonical reason codes, noise exclusion before `limit=50`), `TestPolicyGateProposeAndApplyRejectSecretGVRAndInvalidOrRedactedPatches`, `TestApplyApprovedPatchSanitizesPreApplyBeforeClusterWrite`, `TestPolicyGateScrubPreviewPreservesFallbackDiffWhenPreOrPostEmpty`, `Gate` error redaction under `TestAuditWarningsAndPolicyErrorsNeverLeakRawSecrets`, 5-step `Undo`/`UndoForContext` precedence (`undo_context_test.go:45-102`), pre-diff `<REDACTED`/secret snapshot rejection, partial-manifest fallback, equal-state no-op rejection, and corrupt-log fail-closed behavior; implement in `kaiscore/pkg/policy/gate.go`.
- [x] **Step 3.4 (Group Verify)**: Run `GOPROXY=off make verify`.

### Execution Group 4: Tier-0 `:audit` & `:undo` Across Orchestrator, CLI & TUI (TDD)
- [x] **Step 4.1 (`kaiscore/pkg/orchestrator` Red -> Green -> Refactor)**: Write failing tests in `orchestrator_test.go` covering offline `:audit` / `:undo --list`, `TestOrchestratorOfflineBareUndoAndActionUndoListZeroClusterCalls`, `TestTier0AuditAndUndoRejectUnknownAndConflictingFlags`, TUI `:undo <id>` preview default vs `:undo <id> --yes` live apply vs direct `ActionUndo` compatibility (`orchestrator_test.go:495-502`), `ViewSpec.{AuditID,ConfirmOutcome}`, `TestAuditTableRowCursorDoesNotPolluteActiveResourceAcrossContexts` (`TableRow.Ref == nil`), and `TestEnrichViewAndTUIModelPreserveAuditUndoChips`; implement in `orchestrator.go`, `router_tier0.go`, and `enrich.go`.
- [x] **Step 4.2 (`kais-cli` & `cmd/kais-tui` Red -> Green -> Refactor)**: Write failing tests in `kaiscore/cmd/kais-cli/cli_test.go` and `cmd/kais-tui/root_test.go` for `TestCLIAuditAndUndoListSucceedOfflineWithoutKubeconfig`, `audit` extra-arg rejection, `undo` flag matrix & whitespace/flag-prefixed audit ID rejection, custom-pattern scrubber wiring on `policy.NewGate` in both `root.go` files, and `format.go` `ConfirmOutcome`/`AuditID` output; implement in `kaiscore/cmd/kais-cli/{root.go,format.go}` and `cmd/kais-tui/root.go`.
- [x] **Step 4.3 (`internal/tui` Red -> Green -> Refactor)**: Write failing tests in `internal/tui/{model_test.go,views_test.go}` for `TestEnrichViewAndTUIModelPreserveAuditUndoChips` (`mergeEnrichedChips`), `TestAuditTableRowCursorDoesNotPolluteActiveResourceAcrossContexts`, and `TestRenderDiffConfirmationRollbackPreviewVsApplied` (ANSI-sanitized `AuditID`, outcome badge, removal of stale Phase 2 copy while preserving `views_test.go:475-527`); implement in `internal/tui/{model.go,views.go}`.
- [x] **Step 4.4 (Group Verify)**: Run `GOPROXY=off make verify`.

### Execution Group 5: Evals, Surface Map, Full Proof & Two-Commit Ship
- [x] **Step 5.1 (Evals, Surface Map & Proof)**: Add Phase 4.1 directive invariants to `evals/eval-config.json`, run `python3 .sdlc/scripts/audit_eval_integrity.py --update-manifest`, update `docs/FEATURE-MAP.md` (keeping a valid existing ancestor SHA stamp for Commit 1), run `make docs-index`, confirm `git diff go.mod kaiscore/go.mod` is empty, and run all commands in Section 5 below.
- [x] **Step 5.2 (Read-Only Audit & Two-Commit Ship)**:
  - Invoke independent read-only verifier (`.agents/agents/verifier.md`) and resolve any findings.
  - **Commit 1 (`status: in-progress`)**: Keep Step 5.2 unticked, Spec `status: approved`, Plan `status: in-progress`; explicitly stage all code, tests, `.sdlc/` migration changes (including deleted legacy `scripts/*`, `REVIEW.md`, `bands.yaml`, `sdlc-*.json`, `.gemini/*`), `.github/workflows/artifact-integrity.yml`, `evals/`, Phase 4.1 `docs/{intent,specs,plans,reviews}/`, `docs/REVIEW.md`, `docs/FEATURE-MAP.md`, and `docs/INDEX.md`, and commit to `feat/005-phase4-hitl-remediation-mcp`.
  - **Commit 2 (`status: shipped`)**: Keep Spec `status: approved`; stamp Plan `status: shipped` with `shipped: <commit1-sha>`, refresh `docs/FEATURE-MAP.md` stamp to `<commit1-sha>`, update Milestone `005.1` in `docs/plans/00-ROADMAP.md` to `COMPLETED`, tick final boxes, run `make docs-index && GOPROXY=off make verify && GOPROXY=off make eval`, and create Commit 2.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Standard K8s schema keys (`secretKeyRef.key`, `tolerations[].key`, `automountServiceAccountToken`) redacted into `"redacted-snapshot"` | High | Explicitly exempt known non-secret K8s structural keys in `sanitize.go` and lock with `TestSanitizeManifestAndDiffPreserveStandardK8sSchemaKeys` (`I1`). |
| `UndoForContext` check ordering breaks `undo_context_test.go:57-60,88-101` or `policy_test.go:242` | High | Follow the 5-step precedence locked in Spec Scenario 2.3 and §3.2; run `go test -race ./pkg/policy/...` after every edit. |
| `AuditStore.Append` or JSON helpers HTML-escape `<REDACTED>` to `\u003cREDACTED\u003e` | High | Use `json.NewEncoder` with `SetEscapeHTML(false)` everywhere in `pkg/policy` and verify raw bytes on disk (`I2`). |
| `Gate.Undo` calling `reader.Get` breaks `kaiscore/cmd/kais-cli/cli_test.go:349` | Medium | Seed `engine.GVRDeployments` (`prod/checkout-api`) in `newCLIFixture()` at the start of Step 3.1 before changing `gate.go`. |
| `EnrichView` / `mergeEnrichedChips` evicts `:audit` `Undo` chips or `:audit` rows pollute `ActiveResource` | Medium | Prioritize `:audit` `view.Chips` in `enrich.go` and `model.go`, keep `TableRow.Ref == nil` on `:audit` rows, and lock with `I6` tests. |
| Accidental `go.mod` dependency or `depguard` firewall violation | High | Verify `git diff go.mod kaiscore/go.mod` is empty and run `golangci-lint` + `firewall_test.go` via `make verify`. |

---

## 5. Proof of Correctness & Harness

- [x] **Zero New Dependencies**: `git diff go.mod kaiscore/go.mod` produces empty output.
- [x] **Docs Chain & Code Traceability**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits `0`.
- [x] **Full Verification Loop**: `GOPROXY=off make verify` exits `0` (docs chain, index, directives, feature map, shell/Python syntax, `gofmt`, `go vet`, `golangci-lint` 3-rule `depguard`, Go `-race` tests, zero `TODO:`/`FIXME:`).
- [x] **AI Evals & Integrity**: `GOPROXY=off make eval` exits `0` (dataset SHA-256 lock + 100% mutant catch rate).
- [x] **Control Bands & Binary Budget**: `GOPROXY=off make check-bands && GOPROXY=off make build && GOPROXY=off make build-cli` exits `0` (`bin/kais-cli < 35 MB`).
- [x] **Coverage Target**: `GOPROXY=off make cover` reports `>= 80%` package-wide statement coverage on `pkg/engine`, `pkg/redact`, `pkg/policy`, `pkg/orchestrator`, `cmd/kais-cli`, `cmd/kais-tui`, and `internal/tui`, and `>= 80%` function statement coverage on modified `pkg/k8s/direct.go` / `client.go` error-wrapping paths (`pkg/k8s` baseline is `53.6%` due to out-of-scope kubeconfig/informer plumbing).

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate, every confirmed Important from [`2026-12-03-phase4-1-audit-undo-spec-validation.md`](../reviews/2026-12-03-phase4-1-audit-undo-spec-validation.md) maps to a named Red test that must pass before `status: shipped`:

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `I1-k8s-schema-keys` | R1 | Step 3.2 | `TestSanitizeManifestAndDiffPreserveStandardK8sSchemaKeys` | [x] |
| `I2-audit-append-html-escape` | R1 | Step 3.1 | `TestAuditStoreAppendDisablesHTMLEscapingForRedactedMarkers` | [x] |
| `I3-rfc7396-numeric-equiv` | R1 | Step 3.2 | `TestComputeRFC7396RollbackPatchNumericEquivalenceAndEmptyRV` | [x] |
| `I4-warning-error-redaction` | R1 (Spec) | Step 3.1 / 3.3 | `TestAuditWarningsAndPolicyErrorsNeverLeakRawSecrets` | [x] |
| `I5-apply-prevalidate-preview` | R1 (Spec) | Step 3.3 | `TestApplyApprovedPatchSanitizesPreApplyBeforeClusterWrite` | [x] |
| `I6-audit-chips-and-ref-isolation` | R1 (Spec) | Step 4.1 / 4.3 | `TestEnrichViewAndTUIModelPreserveAuditUndoChips` | [x] |
| `I6-audit-chips-and-ref-isolation` | R1 (Spec) | Step 4.1 / 4.3 | `TestAuditTableRowCursorDoesNotPolluteActiveResourceAcrossContexts` | [x] |
| `I7-offline-audit-and-flag-parsing` | R1 (Spec) | Step 4.2 | `TestCLIAuditAndUndoListSucceedOfflineWithoutKubeconfig` | [x] |
| `I7-offline-audit-and-flag-parsing` | R1 (Spec) | Step 4.1 | `TestTier0AuditAndUndoRejectUnknownAndConflictingFlags` | [x] |
| `I8-diff-outcome-and-empty-yaml-fallback` | R1 (Spec) | Step 4.3 | `TestRenderDiffConfirmationRollbackPreviewVsApplied` | [x] |
| `I8-diff-outcome-and-empty-yaml-fallback` | R1 (Spec) | Step 3.3 | `TestPolicyGateScrubPreviewPreservesFallbackDiffWhenPreOrPostEmpty` | [x] |
| `P1-S1-gate-propose-apply-tests` | R1 (Plan) | Step 3.3 | `TestPolicyGateProposeAndApplyRejectSecretGVRAndInvalidOrRedactedPatches` | [x] |
| `P1-S3-offline-bare-undo-action-undo-list` | R1 (Plan) | Step 4.1 | `TestOrchestratorOfflineBareUndoAndActionUndoListZeroClusterCalls` | [x] |
