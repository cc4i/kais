---
slug: phase4-1-audit-undo
kind: report
status: final
---

# PR Review Audit Report: Phase 4.1 (`005.1`) — Structural Audit Sanitization, `:audit` & Safe RFC 7396 `kais undo`

**Pull Request**: `feat/005-phase4-hitl-remediation-mcp`  
**Linked Spec**: [`docs/specs/2026-12-03-phase4-1-audit-undo-design.md`](../specs/2026-12-03-phase4-1-audit-undo-design.md)  
**Linked Plan**: [`docs/plans/2026-12-03-phase4-1-audit-undo-plan.md`](../plans/2026-12-03-phase4-1-audit-undo-plan.md)  
**Reviewer**: Independent Read-Only Verifier (`.agents/agents/verifier.md`, Pass 1 + Pass 2 diff-only re-check)  
**Date**: 2026-12-04  
**Verdict**: PASS

---

## 1. Summary of Changes

- **Key Capabilities Added**:
  - Repaired `.sdlc/scripts/` root/config path resolution, `.sdlc/surface.json`, `.githooks/pre-commit`, `.github/workflows/artifact-integrity.yml`, `evals/`, and `AGENTS.md` after the `.sdlc/` governance layout migration.
  - Added pure-domain K8s error sentinels (`ErrConflict`, `ErrForbidden`, `ErrNotFound`), `AuditSummaryRow`, and `ViewSpec.{AuditID,ConfirmOutcome}` in `kaiscore/pkg/engine`, wrapped K8s HTTP/API 403/404/409 errors in `kaiscore/pkg/k8s/{direct,client}.go`, and added `ScrubExplicitPatterns`/`HasExplicitSecret`/`ScrubInlineKV` with `sha384:`/`sha512:` digest preservation in `kaiscore/pkg/redact`.
  - Implemented fail-closed canonical `v1/secrets` blocking, structural manifest/patch/diff sanitization (`kaiscore/pkg/policy/sanitize.go`), non-HTML-escaped `AuditStore.Append` + sanitized `ListWithWarnings()`, `PolicyGate.{WithScrubber,ReadOnly,ListUndoable}`, pre-write `ApplyApprovedPatch` validation, and 5-step RFC 7396 `Undo`/`UndoForContext` with pre-diff `<REDACTED`/secret snapshot rejection.
  - Wired offline cluster-free `:audit` / `:undo --list` / `ActionUndo --list` and strict flag/arg parsing across `kaiscore/pkg/orchestrator`, `kaiscore/cmd/kais-cli`, `cmd/kais-tui`, and `internal/tui` (preserving `:audit` `Undo` chips, `TableRow.Ref == nil` cross-context isolation, custom scrubber wiring, and ANSI-sanitized `ConfirmOutcome`/`AuditID` diff views).
- **Verification Status**:
  - `GOPROXY=off make verify`: PASS (exit 0)
  - `GOPROXY=off make eval`: PASS (`20/20` evals, SHA-256 dataset lock verified, `2/2` reference cases, `3/3` planted-fault mutants caught)
  - `GOPROXY=off make check-bands && GOPROXY=off make build && GOPROXY=off make build-cli`: PASS (`bin/kais-cli` 27 MB < 35 MB limit)
  - `git diff go.mod kaiscore/go.mod`: empty (zero new external dependencies)
  - Coverage (`-cover`): `pkg/engine` 87.7%, `pkg/redact` 93.9%, `pkg/policy` 85.6%, `pkg/orchestrator` 85.7%, `cmd/kais-cli` 94.2%, `cmd/kais-tui` 81.2%, `internal/tui` 87.5%, `pkg/k8s` 65.9% (all 7 modified error-wrapping functions 85.7%–100.0%).

---

## 2. Findings by Severity Tier

All 8 findings surfaced during Independent Read-Only Verifier Pass 1 were fixed and verified closed in Pass 2 (`VERDICT: pass`, 0 remaining findings).

### 🚨 Tier 1: Blocker (0 open; 1 resolved in Pass 2)
- *(Resolved)* `kaiscore/pkg/policy/sanitize.go` & `kaiscore/pkg/redact/scrub.go`: Tightened `isRedactedToken` / `isExactRedactedToken` from open prefix matching (`<REDACTED...`) to strict standalone token matching (`^<REDACTED(?::[A-Za-z0-9_ .-]+)?>$`) so `<REDACTED>\npassword=live-secret` cannot bypass sanitization or secret detection.

### ⚠️ Tier 2: Important (0 open; 6 resolved in Pass 2)
- *(Resolved)* `kaiscore/pkg/policy/sanitize.go`: Removed always-nil `error` return from `normalizeMapAny`/`normalizeValueAny` (`golangci-lint` `unparam`).
- *(Resolved)* `kaiscore/pkg/policy/sanitize.go`: Applied inline KV scrubbing/detection across generic CRD/label leaves and expanded `shouldRedactArbitraryKey` for `pwd`, `access*key`, `tls*key`, `signing*key`, `dsn`, `connection*string`/`conn_str`, `cookie`, and `session*id`.
- *(Resolved)* `kaiscore/pkg/policy/sanitize.go`: Preserved empty string `""` values on non-Secret sensitive keys so clean resources remain rollbackable.
- *(Resolved)* `kaiscore/pkg/policy/gate.go`: Upgraded `scrubPreviewForAudit` YAML-parse fallback and `PDBWarnings` scrubbing to `ScrubText(ScrubInlineKV(...))`.
- *(Resolved)* `kaiscore/pkg/policy/sanitize.go`: Raised `maxBinaryDataDecode` to `1 MiB` (`1 << 20`) and failed closed on oversized uninspectable `ConfigMap.binaryData` entries.
- *(Resolved)* `internal/tui/views.go` & `views_test.go`: Sanitized `ConfirmOutcome` with `SanitizeInline`, updated `diffPolicyBanner` on `rollback-applied` to remove contradictory preview copy, removed remaining `"Phase 2"` footer text, and upgraded `TestRenderDiffConfirmationRollbackPreviewVsApplied` to assert raw content strips non-SGR `\x1b[2J` + OSC 52 sequences.

### 💡 Tier 3: Nit / Suggestions (0 open; 1 resolved in Pass 2)
- *(Resolved)* `kaiscore/pkg/k8s/direct_test.go` & `kaiscore/cmd/kais-cli/cli_test.go`: Removed unused `seenDryRun`/`GetPatchOptions` no-ops (asserting `patchCount == 2`) and added `--format md` test coverage for `ConfirmOutcome`/`AuditID`.

---

## 3. Plan & Spec Fidelity Matrix

| Task from `plan.md` | Status | Evidence (file:line) |
| :--- | :--- | :--- |
| Step 1.1: `.sdlc/` path & CI repair | Verified | `.sdlc/scripts/*`, `.sdlc/surface.json`, `.githooks/pre-commit`, `.github/workflows/artifact-integrity.yml`, `AGENTS.md` |
| Step 2.1: Engine sentinels & audit contracts | Verified | `kaiscore/pkg/engine/contracts.go`, `contracts_test.go` (87.7% cov) |
| Step 2.2: Redact explicit/inline KV helpers | Verified | `kaiscore/pkg/redact/scrub.go`, `redact_test.go` (93.9% cov) |
| Step 2.3: K8s 403/404/409 sentinel wrapping | Verified | `kaiscore/pkg/k8s/direct.go`, `client.go`, `direct_test.go` (85.7%–100.0% fn cov) |
| Step 3.1: CLI fixture seed & `AuditStore` | Verified | `kaiscore/cmd/kais-cli/cli_test.go`, `kaiscore/pkg/policy/audit.go`, `policy_test.go` |
| Step 3.2: Structural sanitization & RFC 7396 | Verified | `kaiscore/pkg/policy/sanitize.go`, `sanitize_test.go` |
| Step 3.3: `PolicyGate` secret guards & 5-step `Undo` | Verified | `kaiscore/pkg/policy/gate.go`, `policy_test.go`, `undo_context_test.go` (85.6% cov) |
| Step 4.1: Orchestrator offline `:audit` & `:undo` | Verified | `kaiscore/pkg/orchestrator/{router_tier0,orchestrator,enrich}.go`, `orchestrator_test.go` (85.7% cov) |
| Step 4.2: `kais-cli` & `cmd/kais-tui` wiring | Verified | `kaiscore/cmd/kais-cli/{root,format}.go`, `cli_test.go` (94.2%); `cmd/kais-tui/{root,root_test}.go` (81.2%) |
| Step 4.3: TUI chips & `renderDiffConfirmation` | Verified | `internal/tui/{model,views}.go`, `{model,views}_test.go` (87.5% cov) |
| Step 5.1: Evals, feature map & full proofs | Verified | `evals/{eval-config,manifest}.json`, `docs/FEATURE-MAP.md`, all 13 Plan §6 carry-over tests passing |

---

## 4. Anti-Shortcut Scan
- [x] Zero leftover `TODO` or `FIXME` comments in changed code.
- [x] Zero skipped (`t.Skip`) or gutted tests.
- [x] Zero fake / stubbed implementations in non-test directories.
- [x] Zero new external Go module dependencies (`git diff go.mod kaiscore/go.mod` empty).
- [x] Zero `depguard` / AST architectural firewall violations across both modules.

---

## 5. Decision & Release Gate
- **AI Validator Status**: PASS on 2026-12-04 (Pass 2 diff-only re-check, 0 remaining findings)
- **Human Code Owner Sign-off**: [ ] Approved by @cc4i
