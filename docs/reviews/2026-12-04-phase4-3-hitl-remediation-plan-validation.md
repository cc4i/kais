---
slug: phase4-3-hitl-remediation
kind: report
status: final
---

# Plan Validation Report: Phase 4.3 (`005.3`) — ADK HITL Dry-Run Remediation, PDB Guards & Rollout Watch

**Target Plan**: [`docs/plans/2026-12-04-phase4-3-hitl-remediation-plan.md`](../plans/2026-12-04-phase4-3-hitl-remediation-plan.md)  
**Linked Spec**: [`docs/specs/2026-12-04-phase4-3-hitl-remediation-design.md`](../specs/2026-12-04-phase4-3-hitl-remediation-design.md)  
**Panel**: 3 Independent Read-Only Skeptics (Skeptic 1: Sequencing, Compilation Order & Spec Traceability; Skeptic 2: File Change Map, Coverage, Evals & Governance; Skeptic 3: Test Harness, ADK v2.8.0 & TUI/CLI Rigor)  
**Date**: 2026-12-04  
**Verdict**: **PASSED (3-of-3 unanimous APPROVED on Round 2 <= 3, 0 Blockers, 0 Importants, 0 Nits)**

---

## 1. Round-by-Round Vote Summary

| Round | Skeptic 1 (Sequencing) | Skeptic 2 (Governance) | Skeptic 3 (Test Harness) | Confirmed Blockers | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | REJECTED (4 Blockers) | REJECTED (1 Blocker) | REJECTED (3 Blockers) | 4 deduplicated (all `2/3` overlap) | Revise plan |
| Round 2 | **APPROVED** (0 Blockers) | **APPROVED** (0 Blockers) | **APPROVED** (0 Blockers) | **0** | **PASSED (3/3 unanimous)** |

---

## 2. Key Issues Caught & Resolved Before Coding

1. **B1 (`2/3`: `GOV-B1`, `SEQ-B1` + `GOV-I1`, `GOV-N2` — Quoted `must_not_contain` Import Tokens in Step 5.1 Evals)**: Unquoted `k8s.io/client-go/kubernetes` tripped on the existing comment at `kaiscore/pkg/k8s/direct.go:30` under `evals/run_evals.py:82-84`. Quoted `must_not_contain` import prefixes in both `eval-phase4-3-k8s-pdb-rollout` (`"k8s.io/client-go/kubernetes`, `"k8s.io/client-go/discovery`, `"k8s.io/client-go/dynamic/dynamicinformer`) and `eval-phase4-3-tui-hitl` (`"google.golang.org/adk`, `"k8s.io/api`, `"github.com/cc4i/kais/kaiscore/pkg/agent"`, `"github.com/cc4i/kais/kaiscore/pkg/k8s"`), and added Phase 4.3-unique `must_contain` tokens (`json:"confirm,omitempty"`, `json:"rollout,omitempty"`, `"invalidated"`).
2. **B2 (`2/3`: `RIGOR-B1`, `SEQ-B2` — `keymap.go` 1 Compact Help Entry Preserving `TestRenderHelpOverlay`)**: `HelpSections(km)` emits 38 lines (`0..37`, `"Overlays"` at `len-5`, `"ctrl+v"` at `34`), which fills `bodyH=38` at `height=44` (`internal/tui/views_test.go:628-653`). Constrained `internal/tui/keymap.go` to 1 compact combined Help entry (`a/f/x,esc` -> `"diff: approve / force / reject"`) inside an existing non-`Overlays` section (`Inspection`/`Kopilot`), keeping `"ctrl+v"` at `<= 37` and `"Overlays"` at `len-5`.
3. **B3 (`2/3`: `RIGOR-B2`, `SEQ-B3` — Bounded Non-Blocking Eviction for `aiDoneMsg` in `stream.go`)**: Naively removing `default:` at `internal/tui/stream.go:119-126` deadlocks `TestModelCtrlVAndDualLaneCancellation` (`internal/tui/model_test.go:928-1003`, which floods 96 deltas without draining), while keeping `default:` drops `aiDoneMsg` if `>64` `StreamDelta.Status` messages fill `ch` before 1st `Ctrl-C`. Specified bounded non-blocking eviction (`for { select { case ch <- done: return; default: select { case <-ch: default: } } }`) and flooded-status `Ctrl-C` assertions in `CO-10-ctrlc`.
4. **B4 (`2/3`: `RIGOR-B3`, `SEQ-B4` — CLI Injectable Rollout Timings, Prompt-`SIGINT` Cleanup Context & `context.AfterFunc`)**: Added optional `rolloutWatchTimeout`/`rolloutPollInterval` on `cliDeps` (forwarded to `agent.RuntimeConfig` at `kaiscore/cmd/kais-cli/root.go:150-161`) so `CO-12-cli` runs hermetically with `5ms`/`50ms` over a dedicated HITL fixture (`io.Pipe` closed in `t.Cleanup`), dispatched prompt-`SIGINT` rejection on bounded `context.WithoutCancel(ctx)`, and armed `context.AfterFunc(ctx, deps.stopSignal)` during rollout watch so 2nd `SIGINT` restores OS termination immediately.
5. **Importants & Nits (`RIGOR-I1..I3`, `SEQ-I1..I2`, `GOV-I2`, `GOV-N1`/`SEQ-N1`, `RIGOR-N1..N2`)**:
   - `callbacks.go:336-393`: Nil-guarded `toolCtx != nil` (`mcp_test.go:225`) and set `SkipSummarization = true` + suppressed `"tool-read"`/`"tool-error"` across all Turn-2 `apply_resource_patch` executions (`toolCtx.ToolConfirmation() != nil`, including pre-apply errors, keeping `"tool-denied"` for `*policy.DeniedError`) plus Turn-1 pauses.
   - `internal/tui/model.go`: Reset `confirmInFlight`/`confirmCancelRequested` and scrubbed cloned `PendingConfirmation` across `currentView`/`viewHistory` BEFORE `handleAIDone`'s `msg.err != nil` early return (`model.go:633-664`), in `handleAIClosed`, and in `cancelAI`.
   - `CO-6-agent`: Asserted `scrubber.HasUnredactedSecret(id) == true` upfront on `>= 32`-char high-entropy Anthropic/OpenAI call IDs, cloned mutated `originalFunctionCall` args (`functions.go:67`), and verified disk reload via reopened `NewJSONLSessionService`.
   - `GOV-I2`, `GOV-N1`, `RIGOR-N1..N2`: Added pre-Commit-1 `GOPROXY=off make eval`, fixed `views.go:1488-1589`, added `InformerReader.CanI` inheritance check in `CO-3`, and noted `t.Parallel()`/`tui_boundary`/Turn-3 Gemini `thoughtSignature` assertions.

---

## 3. Sign-Off

- **Plan Validator Status**: PASSED on 2026-12-04 (Round 2, 3-of-3 unanimous APPROVED, 0 Blockers, 0 Importants, 0 Nits).
- **Coverage & Governance Verified**: All 33 File Change Map paths verified against `6b3ef26` (27 `Modify` exist, 6 `Create` absent; `cmd/kais-tui` zero-change confirmed at `81.9%`), 12 spec carry-over items (`CO-1`..`CO-12`) mapped to 18 unique per-package Red tests, `pkg/k8s` (`65.9%` baseline) scoped to `>= 80%` on all modified/new functions, and all 7 per-target Phase 4.3 evals (`33` total checks) verified.
- **Next Step**: Ready to promote [`docs/plans/2026-12-04-phase4-3-hitl-remediation-plan.md`](../plans/2026-12-04-phase4-3-hitl-remediation-plan.md) to `status: in-progress` and begin Stage 3 TDD implementation.
