---
slug: phase4-2-mcp-connectors
kind: plan
status: shipped
shipped: cce86ed
parent: docs/specs/2026-12-04-phase4-2-mcp-connectors-design.md
---

# Plan: Phase 4.2 — Optional Read-Only ADK MCP Connectors & Local `stdio` Transport

**Linked Spec**: [`docs/specs/2026-12-04-phase4-2-mcp-connectors-design.md`](../specs/2026-12-04-phase4-2-mcp-connectors-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Shipped (`cce86ed`)

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone `005.2` (dual-transport HTTP and pure-Go `stdio` ADK MCP connectors, 5 presets, shared credential denylist and air-gap/metadata guards, dual-layer read-only enforcement via `mcpToolMeta`, scrub-before-truncate secret hygiene, warning surfacing across Orchestrator/CLI/TUI, and `Runtime.Close()` process-group teardown).
- **Strategy**: Vertical-slice behavioral TDD (`Red -> Green -> Refactor -> GOPROXY=off make verify`) across 5 sequential execution groups referencing the approved spec rather than restating its rules.
- **Hard Pause**: Zero `.go` or schema edits execute until this plan passes `plan-validator` (`2/3` majority APPROVED, `0` confirmed Blockers) and receives explicit human approval to promote to `status: in-progress`.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/engine/contracts.go` | Modify | Add additive `Warnings []string` (`json:"warnings,omitempty"`) to `DeepAnalysisResult` and `ViewSpec` (Spec §3.3) |
| `kaiscore/pkg/engine/contracts_test.go` | Modify | Unit tests for `DeepAnalysisResult.Warnings` and `ViewSpec.Warnings` JSON serialization |
| `kaiscore/pkg/config/schema/kais.v1alpha1.json` | Modify | Extend `mcp.servers[]` with `preset`, `transport`, `command`, `args`, `envFrom`, `authPrefix`, `timeoutSeconds`, `readOnly: {const: true}`, and Draft-07 `allOf`/`if`/`then`/`else` `properties: false` rules (Spec §3.3) |
| `kaiscore/pkg/config/config.go` | Modify | Add MCP transport/preset/timeout constants, extend `MCPServerConfig`, export `SanitizeMCPIdentifier`, `IsForbiddenMCPEnvVar`, `IsCloudMetadataHost`, `IsAllowedAirgappedHost` (Spec §3.3, §3.4) |
| `kaiscore/pkg/config/loader.go` | Modify | Decode `*string` `AuthPrefix` verbatim, reject `readOnly: false`, enforce transport exclusivity, `http`/`https` + no-userinfo + non-metadata URLs (including overridden `developerKnowledge.endpoint`), NUL/CR/LF checks on `command`/`args`, reserved `"devknowledge"` / empty / duplicate sanitized names, canonical/CRLF/framing/hop-by-hop/protocol header & collision checks, credential denylist on both transports, dual-transport `--airgapped` checks, and sanitize raw URLs in `toValidationError` (Spec Scenarios 1.1–1.3) |
| `kaiscore/pkg/config/loader_test.go` | Modify | Update `TestLoadGoogleSearchAndMCPDefaultsOverridesAndAirgap` (`loader_test.go:524-546`) for `readOnly: false` rejection; add tests for presets, `stdio`, `properties: false` field errors, metadata/userinfo, headers, credential denylist, and `--airgapped` |
| `kaiscore/pkg/agent/session_jsonl.go` | Modify | Harden `scrubMapInPlace`/`scrubValue` (exact standalone `<REDACTED>` match, preserve scalar `bool`/numeric values under `IsSensitiveKey` so `agent_test.go:212,228-230` `dryRunPassed: true` stays intact while recursively redacting `string`, `[]byte`, slices, maps, and structs under `IsSensitiveKey`, scrub map keys, apply `ScrubInlineKV` alongside `ScrubText`) and add `deepScrubValue` for MCP args/schemas (Spec Scenario 2.2) |
| `kaiscore/pkg/agent/callbacks.go` | Modify | Route MCP tools via internal `mcpToolMeta` (and `mcp_`/`devknowledge_` post-`__` fallback) in `BeforeToolCallback` unconditionally without breaking built-ins `run_upgrade_check` / `propose_resource_patch`; scrub returned `toolErr` in `AfterToolCallback`; scrub `v.Warnings` in `scrubViewSpec` (Spec Scenario 2.2, §3.4.3) |
| `kaiscore/pkg/agent/mcp_filter.go` | Create | Token-aware + `ToolAnnotations` read-only filter, uniform 64-char SHA-256 tool name cap, scoped exact-secret redactor (secret values `>= 6` chars), UTF-8-safe truncation, and internal `mcpToolMeta` / `mcpToolsetCloser` interfaces (Spec §3.4.2–3.4.3) |
| `kaiscore/pkg/agent/mcp.go` | Modify | Keep literal `developerknowledge.googleapis.com/mcp` (`eval-phase3-search-and-devknowledge-mcp`); extend `buildMCPToolsets` returning toolsets, closers, startup warnings, and user hints; enforce `readOnly = true`, shared credential denylist + `APIKeys` profile-name isolation, runtime CR/LF/NUL rejection on resolved secrets/headers, direct-`RuntimeConfig` zero-value defaults (`Transport`, `TimeoutSeconds`), cloned `*http.Client` + cloned `*http.Transport` (`Timeout=0`), strict same-origin `CheckRedirect`, dial-time metadata/airgap IP guard, HTTP 404 single re-init, streaming SSE `id` match, bounded `nextCursor` pagination (max 10 pages), 30s failed-discovery cooldown (injectable `now` clock), `closed` guard, metadata scrubbing, scrub-before-truncate, and best-effort `DELETE` on `Close()` closing `resp.Body` (Spec Scenarios 2.2–2.3) |
| `kaiscore/pkg/agent/runtime.go` | Modify | Wire updated `buildMCPToolsets` return values into `Runtime`, extend `buildAgentInstruction` with user MCP server hints, populate `DeepAnalysisResult.Warnings`, and expose `Close() error`, `StartupWarnings() []string`, `MCPWarnings() []string` (Spec §3.3, §3.4.1, §3.4.5) |
| `kaiscore/pkg/agent/mcp_test.go` | Create | White-box `package agent` tests for read-only filter (`mcpToolMeta`, truncation, camelCase/acronym, verb-named server, `run_upgrade_check` untouched), exact-secret & nested scrubbing (preserving scalar `bool`), cloned HTTP client (`timeoutSeconds > 30` via fast deadline/delay seam), same-origin redirect block, dial-time IP guard, HTTP 404 recovery, SSE `id` matching, pagination, 30s cooldown (via injectable clock), and `Runtime.{Close,StartupWarnings,MCPWarnings}` |
| `kaiscore/pkg/agent/mcp_stdio_unix.go` | Create | `//go:build unix` process-group setup (`Setpgid: true`) and `-pgid` `SIGTERM`/`SIGKILL` helpers (Spec Scenario 2.1) |
| `kaiscore/pkg/agent/mcp_stdio_other.go` | Create | `//go:build !unix` fallback process-termination helpers (verified via `GOOS=windows go vet`) |
| `kaiscore/pkg/agent/mcp_stdio.go` | Create | Pure-Go `stdioMCPToolset`: toolset-owned `exec.Command` (narrow `//nolint:gosec` rationale for `G204`), minimal baseline env (`PATH`, `TMPDIR`, `LANG`, `LC_ALL`, `TZ`; `HOME` omitted by default) + filtered `envFrom`, unconditional `readOnly = true`, `mcpToolMeta`, bounded `nextCursor` pagination (max 10 pages), duplicate tool warning, scoped exact-secret (`>= 6` chars) + deep arg/`tools/list` scrubbing, scrub-before-truncate UTF-8 caps, never echoing raw `srv.Args`, strict JSON-RPC `id` dispatch over `bufio.Reader` (`4 MiB` cap triggering teardown), notification skip + `-32601` server-request rejection, continuous `4 KiB` per-line-scrubbed stderr ring, single `cmd.Wait()` owner, non-blocking `notifications/cancelled`, zero-value `timeoutSeconds` clamping, 30s cooldown, `closed` guard, mid-session crash handling, and idempotent `Close()` (Spec Scenarios 2.1–2.3) |
| `kaiscore/pkg/agent/mcp_stdio_test.go` | Create | White-box `package agent` hermetic subprocess tests (`TestHelperMCPStdioServer` with `GO_WANT_MCP_STDIO_HELPER` in `EnvFrom`, mutex-serialized stdout, `os.Exit(0)` in helper mode, `return` in normal runs, `t.Cleanup` PGID safety net + bounded self-timeout) covering `stdio` round-trip, env isolation (`HOME`/`KUBECONFIG`/`AWS_*`/`GEMINI_API_KEY` absent via non-parallel `t.Setenv`), benign `envFrom` non-corruption (`LOG_LEVEL=info`, `PROMETHEUS_URL`), concurrent out-of-order `id` replies, notifications/`-32601`, cancellation + stale-reply draining, >4 KiB stderr drain, >4 MiB stdout teardown, survival past `discCtx`/turn cancel, mid-session crash, and `Runtime.Close()` child+grandchild PGID reaping |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Copy defensively scrubbed `deepRes.Warnings` to `ViewSpec.Warnings` in both `handleDiagnose` (`orchestrator.go:617-641`) and `handleNaturalLanguage` (`orchestrator.go:685-725`) (Spec §3.4.5) |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Verify `ViewSpec.Warnings` forwarding and defensive scrubbing in both `handleDiagnose` and `handleNaturalLanguage` |
| `kaiscore/cmd/kais-cli/main.go` | Modify | Wrap `cmd.ExecuteContext` in `signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)` (Spec §3.4.5) |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Chain `rt.Close()` into returned `cleanup` closure; print non-empty `rt.StartupWarnings()` to `deps.stderr` (nil-safe) without polluting stdout (Spec §3.4.5) |
| `kaiscore/cmd/kais-cli/format.go` | Modify | Render non-empty `ViewSpec.Warnings` in `table` and `md` outputs (Spec §3.4.5) |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Add `runSplit` (distinct `stdout`/`stderr` buffers) and package-local `TestHelperCLIMCPStdioServer` (`os.Exit(0)` in helper mode); verify `rt.Close()` reaping, explicit startup warnings on `stderr` with valid JSON `stdout`, zero startup warnings on default `DeveloperKnowledge` (`cli_test.go:334-340` preserved), and `ViewSpec.Warnings` in `table`/`md`/`json` |
| `cmd/kais-tui/main.go` | Modify | Delegate `main()` to a testable `runMain(ctx, ...)` helper wrapped in `signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)` so `cmd/kais-tui` stays `>= 80%` coverage (Spec §3.4.5) |
| `cmd/kais-tui/root.go` | Modify | Fix eager `defer cleanup()` at line `103` (`defer func() { cleanup() }()`), chain `rt.Close()` when `rErr == nil`, and join non-empty `rt.StartupWarnings()` into `startupNotice` cleanly (no leading separator, `"; "` inline delimiter) (Spec §3.4.5) |
| `cmd/kais-tui/root_test.go` | Modify | Clear `GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY` and `GOOGLE_API_KEY` in `isolateTUIEnv` (`root_test.go:146-155`); add package-local `TestHelperTUIMCPStdioServer` (`os.Exit(0)` in helper mode) + mock LLM AI turn inside `runProgram` to verify lazy spawn and fixed `defer` PGID reaping on exit, plus explicit MCP `StartupNotice` joining |
| `internal/tui/model.go` | Modify | Surface non-empty `msg.view.Warnings` in `handleAIDone` (`model.go:670-696`) as terminal-sanitized (`SanitizeInline`) inline status/chat notice on narrative-only and view-capturing AI turns (zero `pkg/agent` imports) (Spec §3.4.5) |
| `internal/tui/model_test.go` | Modify | Verify narrative-only AI turns surface `SanitizeInline`-cleaned `msg.view.Warnings` in TUI without dropping them |
| `evals/eval-config.json` | Modify | Add 6 focused per-target Phase 4.2 directive evals (`eval-phase4-2-{config-mcp,config-schema,agent-mcp,engine-warnings,tui-warnings,cli-tui-signals}`) |
| `evals/manifest.json` | Modify | Refresh dataset SHA-256 via `python3 .sdlc/scripts/audit_eval_integrity.py --update-manifest` |
| `docs/FEATURE-MAP.md` | Modify | Document Phase 4.2 MCP presets, `stdio` transport, env isolation, read-only enforcement, warning surfacing, and update eval check count (`26 checks`) |
| `docs/INDEX.md` | Modify | Regenerated via `make docs-index` |
| `docs/plans/00-ROADMAP.md` | Modify | Move `005.2` from Upcoming to Active Release table (`IN_CONSTRUCTION` at Step 1.1; `COMPLETED` at Step 5.2 Commit 2) |
| `docs/reviews/2026-12-04-phase4-2-mcp-connectors-review.md` | Create | Final independent read-only verifier review report saved in Step 5.2 |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Plan Activation, Domain Warnings & Config Schema/Validation (TDD)
- [x] **Step 1.1 (Activate & `pkg/engine` Red -> Green -> Refactor)**: Promote this plan to `status: in-progress` and move Milestone `005.2` into the Active Release table of `docs/plans/00-ROADMAP.md` (`IN_CONSTRUCTION`). Write failing tests in `kaiscore/pkg/engine/contracts_test.go` for `DeepAnalysisResult.Warnings` and `ViewSpec.Warnings` JSON serialization (`Spec §3.3`); implement in `kaiscore/pkg/engine/contracts.go`.
- [x] **Step 1.2 (`pkg/config` Red -> Green -> Refactor)**: Update `kaiscore/pkg/config/loader_test.go:524-546` for `readOnly: false` rejection and write failing Red tests `TestConfigLoadMCPTransportSchemaHeadersMetadataAndURLSanitization` (`I2`) and `TestConfigMCPCredentialDenylistAcrossBothTransports` (`I3-config`) covering `Spec Scenarios 1.1–1.3`; implement `kaiscore/pkg/config/schema/kais.v1alpha1.json`, `kaiscore/pkg/config/config.go`, and `kaiscore/pkg/config/loader.go`.
- [x] **Step 1.3 (Group Verify)**: Run `make docs-index && GOPROXY=off make verify`.

### Execution Group 2: Read-Only Guard, Scrubbing Hardening, Hardened HTTP MCP & `Runtime` Wiring (TDD)
- [x] **Step 2.1 (Filter, `BeforeToolCallback` & Scrubbing Red -> Green -> Refactor)**: Write failing white-box `package agent` Red tests in `kaiscore/pkg/agent/mcp_test.go` for `TestBeforeToolCallbackEnforcesMCPReadOnlyAcrossTruncationAndPreservesBuiltins` (`I1`) and `TestMCPScrubsShortSecretsNestedArgsMetadataWarningsAndErrors` (`I4-http`, explicitly keeping scalar `bool` `dryRunPassed: true` intact per `agent_test.go:228-230`) covering `Spec Scenario 2.2` and `§3.4.2–3.4.3`; implement `kaiscore/pkg/agent/mcp_filter.go`, `kaiscore/pkg/agent/session_jsonl.go`, and `kaiscore/pkg/agent/callbacks.go`.
- [x] **Step 2.2 (Hardened Streamable HTTP MCP & `Runtime` Wiring Red -> Green -> Refactor)**: Extend `I4-http` (`TestMCPScrubsShortSecretsNestedArgsMetadataWarningsAndErrors`) with end-to-end HTTP `tools/list` metadata and response/error scrub-before-truncate assertions, and write failing Red tests in `kaiscore/pkg/agent/mcp_test.go` for `TestHTTPMCPClonedClientRedirectsSession404SSEAndDiscoveryCooldown` (`I6`, using fast `50ms` client / `2s` timeout / `150ms` handler + `time.Until(deadline) > 30s` and injectable `now` clock), `TestAgentHTTPMCPCredentialDenylistAndAPIKeyIsolation` (`I3-http`), and `TestRuntimeMCPWarningsAndDefaultDevKnowledgeSilence` (`I7-agent`) covering `Spec Scenarios 2.2–2.3` and `§3.3, §3.4.1, §3.4.5`; implement `kaiscore/pkg/agent/mcp.go` (preserving `developerknowledge.googleapis.com/mcp`) and `kaiscore/pkg/agent/runtime.go` (`Close()`, `StartupWarnings()`, `MCPWarnings()`, `DeepAnalysisResult.Warnings`, user-MCP `buildAgentInstruction`) while keeping `agent_test.go:1608-1941` green untouched.
- [x] **Step 2.3 (Group Verify)**: Run `GOPROXY=off make verify`.

### Execution Group 3: Pure-Go `stdio` JSON-RPC 2.0 MCP Transport (TDD)
- [x] **Step 3.1 (Pure-Go `stdio` Client Red -> Green -> Refactor)**: Write failing white-box `package agent` Red tests in `kaiscore/pkg/agent/mcp_stdio_test.go` (`TestHelperMCPStdioServer` with `GO_WANT_MCP_STDIO_HELPER` in `EnvFrom`, `os.Exit(0)` in helper mode, `return` in normal runs, `t.Cleanup` PGID safety net + bounded self-timeout) covering `TestStdioMCPLifetimeIDMatchingCancellationStderrDrainAndPGIDTeardown` (`I5-agent`), `TestStdioMCPEnvIsolationAndDefaultHOMEOmission` (`I3-stdio`, non-parallel `t.Setenv`), and `TestStdioMCPScrubsShortSecretsWithoutCorruptingBenignEnvFrom` (`I4-stdio`) per `Spec Scenarios 2.1–2.3`; implement `kaiscore/pkg/agent/mcp_stdio_unix.go`, `kaiscore/pkg/agent/mcp_stdio_other.go`, `kaiscore/pkg/agent/mcp_stdio.go`, and the `stdio` branch in `kaiscore/pkg/agent/mcp.go`.
- [x] **Step 3.2 (Group Verify & `!unix` Cross-Vet)**: Run `GOPROXY=off make verify && (cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./pkg/agent ./cmd/kais-cli)`.

### Execution Group 4: Orchestrator, CLI, TUI & Signal Lifecycle Wiring (TDD)
- [x] **Step 4.1 (`pkg/orchestrator` Red -> Green -> Refactor)**: Write failing Red test `TestOrchestratorForwardsAndScrubsDeepWarnings` (`I7-orch`) in `kaiscore/pkg/orchestrator/orchestrator_test.go` verifying `ViewSpec.Warnings` forwarding and defensive scrubbing in both `handleDiagnose` and `handleNaturalLanguage`; implement in `kaiscore/pkg/orchestrator/orchestrator.go`.
- [x] **Step 4.2 (`kais-cli` Red -> Green -> Refactor)**: Add `runSplit` and non-parallel package-local `TestHelperCLIMCPStdioServer` (`os.Exit(0)` in helper mode, `t.Setenv`, no `t.Parallel()`) in `kaiscore/cmd/kais-cli/cli_test.go`; write failing Red tests `TestCLIMCPWarningsToStderrKeepJSONCleanAndFormatWarnings` (`I7-cli`) and `TestCLIClosesStdioMCPSubprocessOnExit` (`I5-cli`, non-parallel) while preserving `cli_test.go:334-340`; implement in `kaiscore/cmd/kais-cli/{main.go,root.go,format.go}`.
- [x] **Step 4.3 (`cmd/kais-tui` & `internal/tui` Red -> Green -> Refactor)**: Update `isolateTUIEnv` (`cmd/kais-tui/root_test.go:146-155`) to clear `GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY` and `GOOGLE_API_KEY`; add package-local `TestHelperTUIMCPStdioServer` + mock LLM AI turn inside `runProgram` for `TestTUIClosesStdioMCPSubprocessOnExit` (`I5-tui`) and `TestTUIStartupNoticeSurfacesExplicitMCPWarnings` (`I7-tui-root`); write `TestTUINarrativeOnlyAITurnSurfacesSanitizedWarnings` (`I7-tui-model`) in `internal/tui/model_test.go`; implement in `cmd/kais-tui/{main.go,root.go}` and `internal/tui/model.go`.
- [x] **Step 4.4 (Group Verify)**: Run `GOPROXY=off make verify`.

### Execution Group 5: Evals, Surface Map, Full Proof, Verifier Audit & Two-Commit Ship
- [x] **Step 5.1 (Evals, Surface Map & Proof)**: Add 6 focused per-target Phase 4.2 directive evals to `evals/eval-config.json` (matching `evals/run_evals.py:70-90` per-target `must_contain` semantics):
  - `eval-phase4-2-config-mcp` (`targets: ["kaiscore/pkg/config/"]`: `MCPTransportStdio`, `MCPPresetPagerDuty`, `DefaultMCPTimeoutSeconds`, `SanitizeMCPIdentifier`, `IsForbiddenMCPEnvVar`, `IsCloudMetadataHost`, `IsAllowedAirgappedHost`).
  - `eval-phase4-2-config-schema` (`targets: ["kaiscore/pkg/config/schema/kais.v1alpha1.json"]`: `timeoutSeconds`, `envFrom`, `authPrefix`, `"const": true`).
  - `eval-phase4-2-agent-mcp` (`targets: ["kaiscore/pkg/agent/"]`: `stdioMCPToolset`, `mcpToolMeta`, `Setpgid`, `StartupWarnings`, `MCPWarnings`, `notifications/cancelled`; `must_not_contain`: `DeterministicRoute`, `"github.com/cc4i/kais/kaiscore/pkg/orchestrator"`, `"sh", "-c"`).
  - `eval-phase4-2-engine-warnings` (`targets: ["kaiscore/pkg/engine/"]`: `json:"warnings,omitempty"`).
  - `eval-phase4-2-tui-warnings` (`targets: ["internal/tui/"]`: `view.Warnings`).
  - `eval-phase4-2-cli-tui-signals` (`targets: ["kaiscore/cmd/kais-cli/", "cmd/kais-tui/"]`: `NotifyContext`, `StartupWarnings`, `.Close()`).
  Run `python3 .sdlc/scripts/audit_eval_integrity.py --update-manifest`, update `docs/FEATURE-MAP.md` (keeping existing ancestor SHA `a6f13b5` for Commit 1 and updating eval check count to `26 checks`), run `make docs-index`, confirm `git diff go.mod kaiscore/go.mod` is empty, and run all commands in Section 5 below.
- [x] **Step 5.2 (Read-Only Audit & Two-Commit Ship)**:
  - Invoke independent read-only verifier (`.agents/agents/verifier.md`), resolve any findings, and save report to `docs/reviews/2026-12-04-phase4-2-mcp-connectors-review.md`.
  - **Commit 1 (`status: in-progress`)**: Keep Step 5.2 unticked, Spec `status: approved`, Plan `status: in-progress`; explicitly stage all Phase 4.2 code, tests, schema, evals, `docs/FEATURE-MAP.md`, `docs/INDEX.md`, `docs/plans/00-ROADMAP.md`, `docs/specs/2026-12-04-phase4-2-mcp-connectors-design.md`, `docs/plans/2026-12-04-phase4-2-mcp-connectors-plan.md`, and `docs/reviews/2026-12-04-phase4-2-mcp-connectors-{spec-validation,plan-validation,review}.md`, and commit to `feat/005-phase4-hitl-remediation-mcp`.
  - **Commit 2 (`status: shipped`)**: Keep Spec `status: approved`; stamp Plan `status: shipped` with `shipped: <commit1-sha>`, update `docs/FEATURE-MAP.md` stamp to `<commit1-sha>`, update Milestone `005.2` in `docs/plans/00-ROADMAP.md` to `COMPLETED`, tick final boxes, run `make docs-index && GOPROXY=off make verify && GOPROXY=off make eval`, and create Commit 2.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| `stdio` child process killed by `discCtx` (5s) or per-turn `Analyze` cancellation, or orphaned on exit | High | Own child lifetime on `stdioMCPToolset` (`exec.Command` + `Setpgid: true`), fix `cmd/kais-tui/root.go:103` eager `defer cleanup()`, wire `signal.NotifyContext`, and verify with child+grandchild reaping tests (`I5-agent`, `I5-cli`, `I5-tui`). |
| Mutating MCP tool bypasses `BeforeToolCallback` via 64-char truncation, camelCase, or server-name collision; or breaks `run_upgrade_check` | High | Check untruncated `remoteName` + `ToolAnnotations` via internal `mcpToolMeta`, route MCP tools exclusively through the MCP guard, keep built-ins on `isMutatingToolName`, and lock with `I1`. |
| `scrubMapInPlace` mutating scalar `bool` under `IsSensitiveKey` breaks `agent_test.go:228-230` (`dryRunPassed: true`) | High | Preserve scalar `bool`/numeric values under `IsSensitiveKey` while recursively redacting strings, `[]byte`, slices, maps, and structs (`I4-http`). |
| Subprocess test helper prints Go `"PASS\n"` / `"coverage: ..."` onto JSON-RPC stdout or leaks env under `t.Parallel()` | High | Call `os.Exit(0)` in helper mode (`GO_WANT_MCP_STDIO_HELPER=1` via `EnvFrom`), `return` in normal runs, anchor `-test.run=^TestHelper...$`, use `APIKeys` for parallel tests and non-parallel `t.Setenv` for parent-env checks. |
| Shared `cfg.HTTPClient` / `http.Transport` mutation race or `30s` timeout clipping `timeoutSeconds: 31..60` | High | Shallow-clone `cfg.HTTPClient` and clone `*http.Transport` per toolset with `Timeout=0`, same-origin `CheckRedirect`, and dial-time IP guard (`I6`). |
| `pkg/agent` (`76.0%` baseline) or `cmd/kais-tui` (`81.2%` baseline) dipping below coverage targets | Medium | Enforce `>= 85%` statement coverage on all new/modified `pkg/agent` files (`go tool cover -func`), lift `pkg/agent` above `80%`, and extract testable `runMain` in `cmd/kais-tui/main.go`. |

---

## 5. Proof of Correctness & Harness

- [x] **Zero New Dependencies**: `git diff go.mod kaiscore/go.mod` produces empty output.
- [x] **Docs Chain & Code Traceability**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits `0`.
- [x] **Full Verification Loop**: `GOPROXY=off make verify` exits `0` (docs chain, index, directives, feature map, shell/Python syntax, `gofmt`, `go vet`, `golangci-lint` 3-rule `depguard`, Go `-race` tests, zero `TODO:`/`FIXME:`).
- [x] **Cross-Platform `!unix` Vet**: `(cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./pkg/agent ./cmd/kais-cli)` exits `0`.
- [x] **AI Evals & Integrity**: `GOPROXY=off make eval` exits `0` (`26/26` checks, dataset SHA-256 lock + 100% mutant catch rate).
- [x] **Control Bands & Binary Budget**: `GOPROXY=off make check-bands && GOPROXY=off make build && GOPROXY=off make build-cli` exits `0` (`bin/kais-cli < 35 MB`).
- [x] **Coverage Target**: `GOPROXY=off make cover` reports `>= 80%` package-wide statement coverage on `pkg/engine`, `pkg/config`, `pkg/orchestrator`, `cmd/kais-cli`, `cmd/kais-tui`, and `internal/tui`, AND `>= 85%` statement coverage across all new/modified `pkg/agent` files (`mcp.go`, `mcp_filter.go`, `mcp_stdio.go`, `mcp_stdio_unix.go`, `callbacks.go`, `session_jsonl.go`, `runtime.go`) lifting `pkg/agent` cleanly above its `76.0%` baseline (target `>= 80%` package-wide).

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate, every carry-over item from [`2026-12-04-phase4-2-mcp-connectors-spec-validation.md`](../reviews/2026-12-04-phase4-2-mcp-connectors-spec-validation.md) maps to unique, per-package named Red tests that must pass before `status: shipped`:

| Finding ID | Review Round | Step | Package & Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `I1-beforetool-truncation-server-builtin` | R1 (Spec) | Step 2.1 | `pkg/agent/mcp_test.go :: TestBeforeToolCallbackEnforcesMCPReadOnlyAcrossTruncationAndPreservesBuiltins` | [x] |
| `I2-schema-transport-header-metadata` | R1/R2 (Spec) | Step 1.2 | `pkg/config/loader_test.go :: TestConfigLoadMCPTransportSchemaHeadersMetadataAndURLSanitization` | [x] |
| `I3-config-credential-denylist` | R1 (Spec) | Step 1.2 | `pkg/config/loader_test.go :: TestConfigMCPCredentialDenylistAcrossBothTransports` | [x] |
| `I3-http-credential-denylist` | R1 (Spec) | Step 2.2 | `pkg/agent/mcp_test.go :: TestAgentHTTPMCPCredentialDenylistAndAPIKeyIsolation` | [x] |
| `I3-stdio-env-isolation` | R1 (Spec) | Step 3.1 | `pkg/agent/mcp_stdio_test.go :: TestStdioMCPEnvIsolationAndDefaultHOMEOmission` | [x] |
| `I4-http-exact-secret-nested-scrub` | R1/R2 (Spec) | Step 2.1 / 2.2 | `pkg/agent/mcp_test.go :: TestMCPScrubsShortSecretsNestedArgsMetadataWarningsAndErrors` | [x] |
| `I4-stdio-benign-env-non-corruption` | R2 (Spec) | Step 3.1 | `pkg/agent/mcp_stdio_test.go :: TestStdioMCPScrubsShortSecretsWithoutCorruptingBenignEnvFrom` | [x] |
| `I5-stdio-lifetime-id-cancel-pgid` | R1 (Spec) | Step 3.1 | `pkg/agent/mcp_stdio_test.go :: TestStdioMCPLifetimeIDMatchingCancellationStderrDrainAndPGIDTeardown` | [x] |
| `I5-cli-close-stdio-subprocess` | R1 (Plan) | Step 4.2 | `cmd/kais-cli/cli_test.go :: TestCLIClosesStdioMCPSubprocessOnExit` | [x] |
| `I5-tui-defer-reap-stdio-subprocess` | R1 (Spec) | Step 4.3 | `cmd/kais-tui/root_test.go :: TestTUIClosesStdioMCPSubprocessOnExit` | [x] |
| `I6-http-clone-redirect-404-sse-cooldown` | R1 (Spec) | Step 2.2 | `pkg/agent/mcp_test.go :: TestHTTPMCPClonedClientRedirectsSession404SSEAndDiscoveryCooldown` | [x] |
| `I7-agent-warnings-devknowledge-silence` | R1 (Spec) | Step 2.2 | `pkg/agent/mcp_test.go :: TestRuntimeMCPWarningsAndDefaultDevKnowledgeSilence` | [x] |
| `I7-orch-warnings-forwarding` | R1 (Spec) | Step 4.1 | `pkg/orchestrator/orchestrator_test.go :: TestOrchestratorForwardsAndScrubsDeepWarnings` | [x] |
| `I7-cli-warnings-stderr-json-clean` | R1 (Spec) | Step 4.2 | `cmd/kais-cli/cli_test.go :: TestCLIMCPWarningsToStderrKeepJSONCleanAndFormatWarnings` | [x] |
| `I7-tui-root-startup-notice` | R1 (Spec) | Step 4.3 | `cmd/kais-tui/root_test.go :: TestTUIStartupNoticeSurfacesExplicitMCPWarnings` | [x] |
| `I7-tui-model-narrative-warnings` | R1 (Spec) | Step 4.3 | `internal/tui/model_test.go :: TestTUINarrativeOnlyAITurnSurfacesSanitizedWarnings` | [x] |
