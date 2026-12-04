---
slug: phase4-2-mcp-connectors
kind: report
status: final
---

# PR Review Audit Report: Phase 4.2 (`005.2`) — Optional Read-Only ADK MCP Connectors & Local `stdio` Transport

**Pull Request**: `feat/005-phase4-hitl-remediation-mcp`  
**Linked Spec**: [`docs/specs/2026-12-04-phase4-2-mcp-connectors-design.md`](../specs/2026-12-04-phase4-2-mcp-connectors-design.md)  
**Linked Plan**: [`docs/plans/2026-12-04-phase4-2-mcp-connectors-plan.md`](../plans/2026-12-04-phase4-2-mcp-connectors-plan.md)  
**Reviewer**: Independent Read-Only Verifier (`.agents/agents/verifier.md`, Pass 1 + Pass 2 diff-only re-check)  
**Date**: 2026-12-04  
**Verdict**: PASS

---

## 1. Summary of Changes

- **Key Capabilities Added**:
  - Extended `kaiscore/pkg/engine/contracts.go` with additive `Warnings []string` (`json:"warnings,omitempty"`) on `DeepAnalysisResult` and `ViewSpec`.
  - Extended `kaiscore/pkg/config` (`schema/kais.v1alpha1.json`, `config.go`, `loader.go`) with dual-transport `mcp.servers[]` schema (`http` and `stdio`), 5 presets (`custom`, `prometheus`, `loki`, `argocd`, `pagerduty`), `readOnly: {const: true}` fail-closed rejection, Draft-07 `allOf`/`properties: false` transport exclusivity, shared credential denylist (`IsForbiddenMCPEnvVar`: 42 exact + 17 prefix patterns plus active AI/DeveloperKnowledge key exclusion), `SanitizeMCPIdentifier`, `IsCloudMetadataHost`, `IsAllowedAirgappedHost`, `IsForbiddenMCPHeader`, canonical header/CRLF/protocol-header collision validation, and sanitized URL reporting in `toValidationError`.
  - Hardened `kaiscore/pkg/agent`: added `mcp_filter.go` (token-aware 98-verb + `ToolAnnotations` read-only filter, uniform 64-char SHA-256 namespacing preserving `devknowledge_<tool>` and `mcp_<server>__<tool>`, scoped exact-secret redactor for `>= 6`-char secrets, UTF-8-safe truncation, `mcpToolMeta`/`mcpToolsetCloser`); hardened `session_jsonl.go` (`deepScrubValue`, strict standalone `<REDACTED>` check, map-key/`[]byte`/nested sensitive-key scrubbing preserving scalar bool/numbers) and `callbacks.go` (unconditional MCP `BeforeToolCallback` preserving built-in `run_upgrade_check`/`propose_resource_patch`, returned-error scrubbing in `AfterToolCallback`, `ViewSpec.Warnings` scrubbing); upgraded Streamable HTTP MCP (`mcp.go`: cloned `*http.Client`/`*http.Transport` with `Timeout=0`, strict same-origin redirects, dial-time metadata/airgap IP guard, HTTP 404 single serialized re-init, incremental SSE `id` matching, bounded 10-page `nextCursor`, 30s failed-discovery cooldown, best-effort `DELETE` on `Close()`); implemented pure-Go `stdio` JSON-RPC 2.0 MCP client (`mcp_stdio.go`, `mcp_stdio_unix.go`, `mcp_stdio_other.go`: toolset-owned `exec.Command` without shell expansion, Unix `Setpgid` child+grandchild process-group reaping with `!unix` fallback, minimal baseline env omitting `HOME` by default + filtered `envFrom`, strict `id` dispatch, `-32601` server-request rejection, `4 MiB` stdout cap, continuous `4 KiB` per-line-scrubbed stderr ring, `notifications/cancelled`); wired `Runtime.{Close,StartupWarnings,MCPWarnings}` and preset hints in `runtime.go`.
  - Wired warning forwarding/scrubbing (`kaiscore/pkg/orchestrator/orchestrator.go`), `signal.NotifyContext` + `rt.Close()` + `stderr`-only `StartupWarnings()` + `table`/`md`/`json` warnings (`kaiscore/cmd/kais-cli/{main,root,format}.go`), fixed eager `defer cleanup()` + `runMain` + `StartupNotice` joining (`cmd/kais-tui/{main,root}.go`), and narrative-only/view-capturing sanitized warning surfacing (`internal/tui/model.go`).
- **Verification Status (Pass 2 Independent Read-Only Audit)**:
  - `git diff go.mod kaiscore/go.mod`: empty (zero new external dependencies)
  - `gofmt -l kaiscore cmd internal`: empty
  - `go vet ./...` (both modules) and `GOOS=windows go vet` (`./pkg/agent`, `./cmd/kais-cli`, `./cmd/kais-tui`, `./internal/tui`): PASS (exit 0)
  - `GOPROXY=off make verify`: PASS (exit 0; docs chain 29 artifacts / 119 changed files traced, `docs/INDEX.md` up to date, directives, feature map, syntax, `go test -race`, zero `TODO:`/`FIXME:`)
  - `GOPROXY=off make eval`: PASS (`26/26` checks, SHA-256 dataset lock verified, `2/2` reference cases, `3/3` planted-fault mutants caught / 100%)
  - `GOPROXY=off make check-bands && make build && make build-cli`: PASS (`bin/kais-cli` 28,818,898 B / ~27.5 MB < 35 MB)
  - Coverage (`go test -race -count=1 -cover`):
    - Packages: `pkg/engine` 87.7%, `pkg/config` 87.9%, `pkg/agent` 85.9% (up from 76.0% baseline), `pkg/orchestrator` 85.8%, `cmd/kais-cli` 94.2%, `cmd/kais-tui` 81.9%, `internal/tui` 87.5% (all >= 80%)
    - `pkg/agent` modified/created files: `callbacks.go` 86.6%, `mcp.go` 88.3%, `mcp_filter.go` 94.8%, `mcp_stdio.go` 89.5%, `mcp_stdio_unix.go` 100.0%, `runtime.go` 90.5%, `session_jsonl.go` 85.5% (all >= 85%)
  - Note: `golangci-lint` is not installed on local `PATH` (enforced in CI `.github/workflows/artifact-integrity.yml`); all modified/new code was manually audited clean against `.golangci.yml` (`unused`, `unparam`, `revive`, `errcheck`, `errorlint`, `bodyclose`, `gosec`, 3-rule `depguard`).

---

## 2. Findings by Severity Tier

All 3 findings surfaced during Independent Read-Only Verifier Pass 1 were fixed and verified closed in Pass 2 (`VERDICT: pass`, 0 open findings).

### Tier 1: Blocker (0 open; 2 resolved in Pass 2)
- *(Resolved — B1)* `kaiscore/pkg/agent/mcp.go`, `mcp_filter.go`, `mcp_stdio_test.go`, `kaiscore/cmd/kais-cli/cli_test.go`, `cmd/kais-tui/root_test.go`: Removed unused `streamableMCPConfig.readOnly` field (`unused`), removed constant `suffix` parameter from `truncateUTF8Runes(s string, maxRunes int)` (`unparam`), and renamed unused `t` to `_ *testing.T` in all three `TestHelper*StdioServer` helpers (`revive: unused-parameter`).
- *(Resolved — B2)* `kaiscore/pkg/agent/mcp_stdio.go` & `mcp_stdio_test.go`: `stdioMCPToolset.callTool` now calls `proc.close()` synchronously before reading `proc.stderrRing.String()` and clearing `ts.proc = nil`, guaranteeing full child+grandchild PGID reaping and stderr draining on `>4 MiB` stdout overshoot and mid-session stdout `io.EOF`; locked with synchronous `!isStdioProcessAlive` child+grandchild assertions on both `huge_frame` and `crash_proc`.

### Tier 2: Important (0 open; 1 resolved in Pass 2)
- *(Resolved — I1)* `kaiscore/pkg/agent/mcp.go` & `mcp_test.go`: `decodeMCPCallResult` now runs `deepScrubValue(res.StructuredContent, sc, redactor)` before `json.Marshal` so nested sensitive-key values are redacted while preserving scalar booleans/numbers; locked with nested `structuredContent` assertions in `mcp_test.go`.

### Tier 3: Nit / Suggestions (0 open)
- None.

---

## 3. Plan & Spec Fidelity Matrix

| Task from `plan.md` | Status | Evidence |
| :--- | :--- | :--- |
| Step 1.1: Plan activation & `pkg/engine` warnings | Verified | `kaiscore/pkg/engine/contracts.go`, `contracts_test.go` (87.7% cov) |
| Step 1.2: `pkg/config` dual-transport schema & validation | Verified | `kaiscore/pkg/config/{schema/kais.v1alpha1.json,config.go,loader.go,loader_test.go}` (87.9% cov; `I2`, `I3-config`) |
| Step 2.1: Read-only filter, `BeforeToolCallback` & scrubbing | Verified | `kaiscore/pkg/agent/{mcp_filter.go,session_jsonl.go,callbacks.go,mcp_test.go}` (`I1`, `I4-http`) |
| Step 2.2: Hardened Streamable HTTP MCP & `Runtime` wiring | Verified | `kaiscore/pkg/agent/{mcp.go,runtime.go,mcp_test.go}` (`I3-http`, `I4-http`, `I6`, `I7-agent`) |
| Step 3.1: Pure-Go `stdio` JSON-RPC 2.0 client & PGID teardown | Verified | `kaiscore/pkg/agent/{mcp_stdio.go,mcp_stdio_unix.go,mcp_stdio_other.go,mcp_stdio_test.go}` (`I3-stdio`, `I4-stdio`, `I5-agent`, `GOOS=windows go vet`) |
| Step 4.1: `pkg/orchestrator` warning forwarding & scrubbing | Verified | `kaiscore/pkg/orchestrator/{orchestrator.go,orchestrator_test.go}` (85.8% cov; `I7-orch`) |
| Step 4.2: `kais-cli` signals, `rt.Close()` & warning output | Verified | `kaiscore/cmd/kais-cli/{main.go,root.go,format.go,cli_test.go}` (94.2% cov; `I5-cli`, `I7-cli`) |
| Step 4.3: `cmd/kais-tui` & `internal/tui` defer fix & warnings | Verified | `cmd/kais-tui/{main.go,root.go,root_test.go}` (81.9% cov; `I5-tui`, `I7-tui-root`), `internal/tui/{model.go,model_test.go}` (87.5% cov; `I7-tui-model`) |
| Step 5.1: 6 Phase 4.2 evals, surface map & full proofs | Verified | `evals/{eval-config.json,manifest.json}` (26/26 + SHA-256 + 3/3 mutants), `docs/FEATURE-MAP.md`, all 16 Plan §6 carry-over Red tests passing |

---

## 4. Anti-Shortcut Scan

- [x] Zero leftover `TODO:` or `FIXME:` comments in changed code.
- [x] Zero skipped (`t.Skip`) or weakened tests.
- [x] Zero fake or stubbed implementations in non-test directories.
- [x] Zero new external Go module dependencies (`git diff go.mod kaiscore/go.mod` empty).
- [x] Zero `depguard` / AST architectural firewall violations across both modules.
- [x] Zero raw local workstation path leaks (`eval-docs-hygiene` passed).

---

## 5. Sign-Off

- **Independent Verifier Verdict**: **PASS** (Pass 2, 0 Blockers, 0 Importants, 0 Nits)
- **Ship Authorization**: Ready for Step 5.2 two-commit ship sequence (`Commit 1` at `status: in-progress`, `Commit 2` stamping `status: shipped` with `shipped: <commit1-sha>`).
