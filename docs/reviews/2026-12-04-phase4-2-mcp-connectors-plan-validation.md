---
slug: phase4-2-mcp-connectors
kind: report
status: final
---

# Plan Validation Report: Phase 4.2 (`005.2`) — Optional Read-Only ADK MCP Connectors & Local `stdio` Transport

**Target Plan**: [`docs/plans/2026-12-04-phase4-2-mcp-connectors-plan.md`](../plans/2026-12-04-phase4-2-mcp-connectors-plan.md)  
**Linked Spec**: [`docs/specs/2026-12-04-phase4-2-mcp-connectors-design.md`](../specs/2026-12-04-phase4-2-mcp-connectors-design.md)  
**Panel**: 3 Independent Read-Only Skeptics (Skeptic 1: Traceability & Sequencing; Skeptic 2: File Map, Coverage & Governance; Skeptic 3: Test Harness & Carry-Over Rigor)  
**Date**: 2026-12-04  
**Verdict**: PASSED (Round 3 <= 3; 3-of-3 unanimous APPROVED, 0 Blockers, 0 Importants, 0 Nits)

---

## 1. Round-by-Round Vote Summary

| Round | Skeptic 1 (Sequencing) | Skeptic 2 (Governance) | Skeptic 3 (Test Harness) | Confirmed Blockers | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | REJECTED | REJECTED | REJECTED | 4 | Revise plan |
| Round 2 | REJECTED (`R2-B1`) | REJECTED (`R2-B1`) | REJECTED (`R2-B1`) | 1 (`eval_directive` per-target split) | Revise Step 5.1 |
| Round 3 | **APPROVED** | **APPROVED** | **APPROVED** | **0** | **PASSED (unanimous)** |

---

## 2. Key Issues Caught & Resolved Before Coding

1. **Group 2 Build Sequencing (`mcp.go` + `runtime.go`)**: Moved `kaiscore/pkg/agent/runtime.go` into Step 2.2 alongside `mcp.go` so Group 2 compiles and lints cleanly before Group 3 adds `mcp_stdio*.go`.
2. **`scrubMapInPlace` vs `agent_test.go:228-230` (`dryRunPassed: true`)**: Preserved scalar `bool`/numeric values under `IsSensitiveKey` while recursively redacting strings, `[]byte`, slices, maps, and structs.
3. **Hermetic Subprocess Test Harness (`TestHelper*MCPStdioServer`)**: Required `os.Exit(0)` in helper mode (avoiding Go `"PASS\n"` / `"coverage: ..."` stdout pollution under `make verify`/`make cover`), `return` in normal runs, `GO_WANT_MCP_STDIO_HELPER` in `EnvFrom`, package-local helpers in `cli_test.go` & `root_test.go`, `runSplit` distinct stdout/stderr buffers in `cli_test.go`, lazy-spawn AI turn inside `cmd/kais-tui/root_test.go`, `t.Cleanup` PGID safety nets, and non-parallel `t.Setenv` for parent-env checks.
4. **Unique Per-Package Carry-Over Tests (`16` rows)**: Split Section 6 into 16 distinct `package/file :: TestName` rows covering every package and spec-validation assertion cleanly.
5. **Coverage & Cross-Platform Rigor**: Scoped `pkg/agent` (`76.0%` baseline) to `>= 85%` across all new/modified files lifting package-wide coverage cleanly above baseline (`>= 80%` target), extracted testable `runMain` in `cmd/kais-tui/main.go`, and added `(cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./pkg/agent ./cmd/kais-cli)` for `mcp_stdio_other.go`.
6. **Per-Target `eval_directive` Semantics (`R2-B1`)**: Split Step 5.1 into 6 focused eval entries (`eval-phase4-2-{config-mcp,config-schema,agent-mcp,engine-warnings,tui-warnings,cli-tui-signals}`, total `26/26` checks) matching `evals/run_evals.py:70-90`.

---

## 3. Sign-Off
- **Plan Validator Status**: PASSED on 2026-12-04 (Round 3, 3-of-3 unanimous APPROVED, 0 Blockers)
- **Next Step**: Present [`docs/plans/2026-12-04-phase4-2-mcp-connectors-plan.md`](../plans/2026-12-04-phase4-2-mcp-connectors-plan.md) (`status: draft`) for explicit human approval (`status: in-progress`) before writing any Go code.
