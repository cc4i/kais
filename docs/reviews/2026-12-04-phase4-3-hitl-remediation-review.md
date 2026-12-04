---
slug: phase4-3-hitl-remediation
kind: report
status: final
---

# PR Review Audit Report: Phase 4.3 (`005.3`) — ADK HITL Dry-Run Remediation, PDB Guards & Rollout Watch

**Pull Request**: `feat/005-phase4-hitl-remediation-mcp`  
**Linked Spec**: [`docs/specs/2026-12-04-phase4-3-hitl-remediation-design.md`](../specs/2026-12-04-phase4-3-hitl-remediation-design.md)  
**Linked Plan**: [`docs/plans/2026-12-04-phase4-3-hitl-remediation-plan.md`](../plans/2026-12-04-phase4-3-hitl-remediation-plan.md)  
**Reviewer**: Independent Read-Only Verifier (`.agents/agents/verifier.md`, Pass 1 + Pass 2 diff-only re-check)  
**Date**: 2026-12-04  
**Verdict**: PASS

---

## 1. Summary of Changes

- **Key Capabilities Added**:
  - Extended `kaiscore/pkg/engine/contracts.go` with additive `ActionConfirm`, `Action.Confirm` (with `Action.Validate()` exemption preserving empty-input rejection for all other `ActionKind`s), `ConfirmationDecision`, `PendingConfirmation`, `RolloutStatus`, `StreamDelta.Status`, `ContextEpochProvider`, `ConfirmationAgent`, and additive `DeepAnalysisResult`/`ViewSpec` HITL and rollout fields.
  - Hardened `kaiscore/pkg/policy/gate.go`: added `(*Gate).RecordDecision` (allowlisting `rejected|invalidated|denied`, forcing `Approved: false`, scrubbing `patch` and inline-KV `reason`), rejected `metadata.uid` in `validateIncomingPatch`, rejected caller-supplied `metadata.resourceVersion` in `ProposePatch` while preserving Turn-2 `InjectResourceVersion` in 10-arg `ApplyApprovedPatch`, and enforced target `metadata.{namespace,name}` match across both `ProposePatch` and `ApplyApprovedPatch`.
  - Extended `kaiscore/pkg/k8s`: bypassed `canICache` in `(*DirectReader).CanI` (and `InformerReader`) for mutating verbs (`patch`, `update`, `create`, `delete`, `deletecollection`), added atomic `ContextEpoch()` across `KubeContextManager` and `StaticContextManager`, implemented lean-import `EvaluatePDBBlockers` (`pdb.go`: fast-skip non-pod/cluster-scoped GVRs, full `matchLabels`/`matchExpressions`/`{}`/nil selectors against live pods + workload template + post-apply YAML, fail-closed errors), and implemented `WatchRolloutReadiness` (`rollout.go`: 60s/1s defaults, Deployment/StatefulSet/DaemonSet generation barrier, zero-replica drain, `OnDelete`/`partition`, transient retry vs permanent `ErrNotFound`/`ErrForbidden`, clean cancellation).
  - Implemented ADK-Go v2.8.0 HITL bridge in `kaiscore/pkg/agent`: dynamic policy-gated `policyPatchToolset` (`propose_resource_patch` + `apply_resource_patch`), single-use in-process `hitlBridge` with `ctx.RequestConfirmation`, anti-spoof pending view pinning, `context.WithoutCancel` Turn-2 execution preserving `AuditID` + `:undo <id> --dry-run` on watch cancellation, `SkipSummarization = true` across all Turn-2 outcomes, live uncached `CanI`/RV/PDB re-checks, `JSONLSessionService` `RequestedToolConfirmations` redaction preserving high-entropy `originalFunctionCall.{id,name}`, `AfterToolCallback` audit hygiene, and 3-provider Gemini/Anthropic/OpenAI-compat wire parity (`hitl.go`, `session_jsonl.go`, `callbacks.go`, `tools.go`, `runtime.go`).
  - Wired `ActionConfirm`, `syncContext()` + `CheckMutation`, selective `InvalidatePendingIfStale` on context/epoch drift, `diagnose --deep` & NL `ViewDiffConfirmation` promotion, and `:audit` `"invalidated"` warning severity in `kaiscore/pkg/orchestrator/orchestrator.go`.
  - Upgraded `kaiscore/cmd/kais-cli` (`main.go`, `root.go`, `format.go`) with `--yes`/`--no`/`--force`, upfront flag/format validation, starting-context and normalized `-n` scope guards, fail-closed non-TTY/`--format json`, interactive TTY `[y/N]`/`[f/N]` interrupt-safe reads, `StreamDelta.Status` stderr streaming, `context.AfterFunc` signal escalation, and `PDBWarnings`/`RolloutStatus`/`:undo` formatting in `table`/`md`.
  - Upgraded `internal/tui` (`stream.go`, `keymap.go`, `views.go`, `model.go`) with bounded non-blocking `aiDoneMsg` eviction + `StreamDelta.Status` forwarding, 1 compact non-`Overlays` Help entry (`a/f/x,esc`), outcome-specific banners/footers/`ROLLOUT WATCH` card, contextual `a`/`f`/`x`/`Esc` approval handling, in-place view replacement, cloned `currentView`/`viewHistory` pending scrub across completion/error/cancel/new prompt/context switch, and 1st/2nd `Ctrl-C` watch cancel & escape.
- **Verification Status (Pass 2 Independent Read-Only Audit)**:
  - `git diff go.mod kaiscore/go.mod`: empty (zero new external dependencies)
  - `gofmt -l kaiscore cmd internal`: empty
  - `go vet ./...` (both modules) and `GOOS=windows go vet` across `./pkg/{engine,k8s,policy,agent,orchestrator}`, `./cmd/kais-cli`, `./cmd/kais-tui`, `./internal/tui`: PASS (exit 0)
  - `GOPROXY=off make verify`: PASS (exit 0; docs chain 31 YAML artifacts / 124 changed code files traced, `docs/INDEX.md` up to date, directives, feature map, syntax, `go test -race`, zero `TODO:`/`FIXME:`)
  - `GOPROXY=off make eval`: PASS (`33/33` checks, SHA-256 dataset lock verified, `2/2` reference cases, `3/3` planted-fault mutants caught / 100%)
  - `GOPROXY=off make check-bands && make build && make build-cli`: PASS (`bin/kais-cli` 28,970,098 B / ~27.6 MB < 35 MB)
  - Coverage (`go test -race -count=1 -cover`):
    - Packages: `pkg/engine` 88.0%, `pkg/policy` 85.8%, `pkg/agent` 84.6%, `pkg/orchestrator` 85.5%, `cmd/kais-cli` 91.1%, `cmd/kais-tui` 81.9%, `internal/tui` 87.5% (all >= 80%)
    - `pkg/k8s`: 76.4% overall (up from 65.9% baseline at `6b3ef26`), with every modified/new function in `direct.go` (`CanI` 90.5%), `context.go` (`ContextEpoch` 100.0%), `pdb.go` (83.3%–100.0%), and `rollout.go` (80.0%–100.0%) >= 80%
  - Note: `golangci-lint` is not installed on local `PATH` (enforced in CI `.github/workflows/artifact-integrity.yml`); all modified/new code was manually audited clean against `.golangci.yml` (`run.tests: true`: `unused`, `unparam`, `revive`, `errcheck`, `errorlint`, `bodyclose`, `gosec`, 3-rule `depguard`).

---

## 2. Findings by Severity Tier

All 2 findings surfaced during Independent Read-Only Verifier Pass 1 were fixed and verified closed in Pass 2 (`VERDICT: pass`, 0 open findings).

### Tier 1: Blocker (0 open; 1 resolved in Pass 2)
- *(Resolved — B1)* `kaiscore/pkg/agent/{tools.go,hitl.go,runtime.go,hitl_test.go}`: Closed parallel-tool-call HITL diff-spoofing (`[apply_resource_patch(A), propose_resource_patch(B)]`) by blocking all `toolDeps.capture` writes unconditionally while `d.hitl.hasPending()`, adding authoritative `buildPendingView` validation/rebuild in `Runtime.Analyze` with `captured.AuditID = pending.AuditPreviewID`, and adding 4-way parallel and deterministic `[apply(api), propose(benign)]` regression tests (`-race -count=5` PASS).

### Tier 2: Important (0 open; 1 resolved in Pass 2)
- *(Resolved — I1)* `kaiscore/pkg/orchestrator/orchestrator_test.go`: Asserted `s2.lastConfirmDec` (`ConfirmationID`, `Approved`, `Force`) alongside `s2.lastConfirmSess`, resolving the CI `golangci-lint` `unused` (`run.tests: true`) write-only struct field finding.

### Tier 3: Nit / Suggestions (0 open)
- None.

---

## 3. Plan & Spec Fidelity Matrix

| Task from `plan.md` | Status | Evidence |
| :--- | :--- | :--- |
| Step 1.1: Plan activation & `pkg/engine` HITL/rollout contracts | Verified | `kaiscore/pkg/engine/{contracts.go,contracts_test.go}` (88.0% cov; `CO-8`) |
| Step 1.2: `pkg/policy` `RecordDecision` & patch identity/RV hardening | Verified | `kaiscore/pkg/policy/{gate.go,policy_test.go}` (85.8% cov; `CO-4-policy`, `CO-6-policy`) |
| Step 2.1: Uncached mutating `CanI` & monotonic `ContextEpoch` | Verified | `kaiscore/pkg/k8s/{direct.go,context.go,hitl_k8s_test.go}` (`CO-3`; `CanI` 90.5%, `ContextEpoch` 100.0%) |
| Step 2.2: Lean-import PDB evaluator & 60s rollout watcher | Verified | `kaiscore/pkg/k8s/{pdb.go,rollout.go,hitl_k8s_test.go}` (`CO-5-k8s`, `CO-9`; all funcs 80.0%–100.0%) |
| Step 3.1: ADK-Go v2.8.0 HITL bridge, dynamic toolset & redaction | Verified | `kaiscore/pkg/agent/{hitl.go,session_jsonl.go,callbacks.go,tools.go,runtime.go,hitl_test.go}` (84.6% cov; `CO-1`, `CO-2`, `CO-4-agent`, `CO-5-agent`, `CO-6-agent`, `CO-7-agent`, 3-provider wire parity) |
| Step 4.1: `pkg/orchestrator` `ActionConfirm`, diff promotion & invalidation | Verified | `kaiscore/pkg/orchestrator/{orchestrator.go,orchestrator_test.go}` (85.5% cov; `CO-7-orch`) |
| Step 4.2: `kais-cli` HITL flags, scope guards, prompts, SIGINT & formatting | Verified | `kaiscore/cmd/kais-cli/{main.go,root.go,format.go,cli_test.go}` (91.1% cov; `CO-12-cli`, `CO-12-format`) |
| Step 4.3: `internal/tui` contextual approval, history scrub, `Ctrl-C` & rollout card | Verified | `internal/tui/{stream.go,keymap.go,views.go,model.go,model_test.go,views_test.go}` (87.5% cov; `CO-10-model`, `CO-10-ctrlc`, `CO-11`) |
| Step 5.1: 7 Phase 4.3 evals, surface map & full proof suite | Verified | `evals/{eval-config.json,manifest.json}` (33/33 + SHA-256 + 3/3 mutants), `docs/FEATURE-MAP.md`, all 18/18 Plan §6 carry-over Red tests passing |

---

## 4. Anti-Shortcut Scan

- [x] Zero leftover `TODO:` or `FIXME:` comments in changed code.
- [x] Zero skipped (`t.Skip`) or weakened tests.
- [x] Zero fake or stubbed implementations in non-test directories.
- [x] Zero new external Go module dependencies (`git diff go.mod kaiscore/go.mod` empty).
- [x] Zero `depguard` / AST architectural firewall violations across both modules.
- [x] Zero raw local workstation path leaks or file-URI strings (`eval-docs-hygiene` passed).

---

## 5. Sign-Off

- **Independent Verifier Verdict**: **PASS** (Pass 2, 0 Blockers, 0 Importants, 0 Nits)
- **Ship Authorization**: Cleared for Step 5.2 two-commit ship sequence (`Commit 1` at `status: in-progress`, `Commit 2` stamping `status: shipped` with `shipped: <commit1-sha>`).
