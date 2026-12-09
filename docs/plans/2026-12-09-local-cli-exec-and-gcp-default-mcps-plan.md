---
slug: local-cli-exec-and-gcp-default-mcps
kind: plan
status: in-progress
parent: docs/specs/2026-12-09-local-cli-exec-and-gcp-default-mcps-design.md
---

# Plan: Milestone 020 — Policy-Gated Local CLI Execution & Default Google Cloud Managed MCP Integration

**Linked Spec**: [`docs/specs/2026-12-09-local-cli-exec-and-gcp-default-mcps-design.md`](../specs/2026-12-09-local-cli-exec-and-gcp-default-mcps-design.md)  
**Author**: Antigravity (Stage 2b Plan)  
**Date**: 2026-12-09  
**Status**: In Progress (Approved by @chuancc on 2026-12-09)

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone 020 per the approved spec: direct-`argv` policy-gated local CLI execution (`run_local_command`), default 4-pack Google Cloud managed remote Streamable HTTP MCPs (`gcp_gke`, `gcp_monitoring`, `gcp_logging`, `gcp_compute`) with zero-SDK OAuth2 auth and dynamic `(endpoint, project)` session/header resolution, generalized ADK-Go v2 HITL confirmations (`patch | local-command | mcp-call`) across TUI and `kais-cli`, live `:policy` / `:ctx` synchronization, and `doctor` `9 -> 10` checks (`#7 mcp-servers` + `#10 local-cli`).
- **Strategy**: Vertical-slice Behavioral TDD (`Red -> Green -> Refactor -> make verify`) across 4 sequential execution groups (Foundation -> Core Agent/Auth/MCP/HITL -> Orchestrator/Doctor/TUI -> CLI/Docs/Binary Gate). Zero new external Go modules (`go.mod` and `kaiscore/go.mod` untouched; `gcp_auth.go` implements pure-stdlib OAuth2 refresh_token/RS256 JWT exchange + `gcloud --quiet` + Linux DMI GCE metadata fallback, and `kaiscore/pkg/remote/stream_wire.go` drops the ~5.5 MiB `k8s.io/api/core/v1` init link graph from static `kais-cli` to achieve cross-arch `< 35 MiB` headroom on both `darwin/arm64` and `linux/amd64`).
- **Estimated Execution Groups**: 4 sequential execution groups (Group 3 packages `orchestrator`, `doctor`, and `internal/tui` are disjoint and parallelizable).

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/redact/scrub.go` | Modify | Add concurrency-safe (`sync.RWMutex`) bounded exact-secret ring (`RegisterExactSecret` / `ExactSecretRing`) + ANSI escape stripper (`StripANSI`) integrated into `Scrubber.ScrubText` / `ScrubInlineKV`. |
| `kaiscore/pkg/redact/redact_test.go` | Modify | Add `-race` tests for dynamic Bearer token registration, bounded ring eviction, and ANSI escape stripping. |
| `kaiscore/pkg/engine/contracts.go` | Modify | Add `ConfirmationKind` (`ConfirmKindPatch`, `ConfirmKindLocalCommand`, `ConfirmKindMCPCall`), additive fields on `PendingConfirmation` (`Kind`, `CommandPreview`, `TimeoutSeconds`, `MCPServer`, `MCPEndpoint`, `MCPTool`, `GCPProject`, `ArgsSummary`), and `ViewSpec.ConfirmKind`. |
| `kaiscore/pkg/config/config.go` | Modify | Add `GCPMCPMode{Auto,Enabled,Disabled}`, `GCPMCPConfig`, `LocalExecConfig`, internal `MCPPresetGCP*` constants, `MCPConfig.GCP`, `Config.LocalExec`, and exact 8 reserved managed GCP server names (`gcp_{gke,monitoring,logging,compute}` + hyphenated twins). |
| `kaiscore/pkg/config/schema/kais.v1alpha1.json` | Modify | Add `mcp.gcp` (`mode`, `project`, `services`, `timeoutSeconds`) and top-level `localExec` (`enabled`, `allowedBinaries`, `timeoutSeconds`), preserving `mcp.servers[].readOnly: {"const": true}`. |
| `kaiscore/pkg/config/loader.go` | Modify | Apply defaults (`mcp.gcp.mode="auto"`, 4 services, `localExec.enabled=true`, 6 binaries), validate `mcp.gcp` & `localExec`, enforce exact 8 reserved GCP server names (preserving `gcp-docs-local` / `gcp-meta` / user FinOps names), and update starter YAML comments. |
| `kaiscore/pkg/config/loader_test.go` | Modify | Add unit tests for `mcp.gcp` (`auto`/`enabled`/`disabled`), `localExec` schema validation, exact 8 reserved names vs non-reserved `gcp-docs-local`/`gcp-billing`, and existing regression coverage. |
| `kaiscore/pkg/policy/gate.go` | Modify | Add `Gate.RecordActionDecision` supporting `{"proposed","applied","rejected","denied","invalidated","error"}` with inline + exact-secret scrubbing; keep non-patch applied records visible in `ListUndoable` (`Rollbackable=false, Reason="no-snapshot"`) and rejected by `UndoForContext`. |
| `kaiscore/pkg/policy/policy_test.go` | Modify | Add tests for `RecordActionDecision`, `:audit` visibility (`Rollbackable=false`), `UndoForContext` refusal, and exact Bearer token redaction in `audit.jsonl`. |
| `kaiscore/pkg/agent/gcp_auth.go` | Create | Zero-SDK pure-stdlib `gcpAuthProvider`: airgap short-circuit, validated project resolver (`^gke_...`, env, cached `gcloud`), singleflight + `30s` negative cooldown, single-read non-symlink `SameFile`-verified ADC JSON validation (`authorized_user`/`service_account`, `universe_domain`, Google `token_uri`, pure-stdlib OAuth2 refresh_token & RS256 JWT assertion exchange over dial-guarded no-redirect HTTP client), `gcloud --quiet` fallback with minimal allowlisted env, Linux DMI GCE metadata fallback (ignoring `GCE_METADATA_HOST`), exported local-only `CheckGCPMCPReadiness`, and shared exact-secret ring registration. |
| `kaiscore/pkg/agent/gcp_mcp.go` | Create | Lazy `gcpMCPToolset` (4-pack: `gcp_gke` `/mcp/read-only` vs `/mcp`, `gcp_monitoring`, `gcp_logging`, `gcp_compute`), dynamic per-request `Authorization`/`X-Goog-User-Project`, `(endpoint, project)` session/cooldown keying, closed 24-verb read-only classifier + hard destructive block, unforgeable `managedGCPMCPTool` marker, and HITL wrapping for non-destructive mutating tools (zero token refresh in `Close()`). |
| `kaiscore/pkg/agent/local_exec.go` | Create | `localExecToolset` (`run_local_command`): 6-binary allowlist, flag-aware per-binary argv parser, mandatory context/project pinning, hard-deny rules (secret/file/verbose/tunnel/protected-ns/hubble-TLS), closed read-only & closed mutating allowlists, minimal allowlisted subprocess env, `Setpgid` + `-pgid` timeout kill, `32 KiB` ANSI-stripped scrubbed output, and HITL staging for mutating commands. |
| `kaiscore/pkg/agent/mcp.go` | Modify | Add dynamic per-request header provider hook + `(endpoint, project)` session reset helper on `streamableMCPToolset`, cap remote tool descriptions (`1 KiB`) / schemas (`8 KiB`), reserve exact 8 GCP names, and attach `gcpMCPToolset` lazily in `buildMCPToolsets`. |
| `kaiscore/pkg/agent/mcp_filter.go` | Modify | Expand `unsafeMCPToolTokens` (`resize`, `insert`, `alter`, `grant`, `revoke`, `attach`, `detach`, `recreate`, `repair`, `rotate`, `migrate`, `abandon`), add closed 24-verb read-only & destructive token helpers, and wire thread-safe `ExactSecretRing` into `mcpSecretRedactor`. |
| `kaiscore/pkg/agent/hitl.go` | Modify | Generalize `hitlBridge` / `pendingPatchState` across `ConfirmKindPatch`, `ConfirmKindLocalCommand`, and `ConfirmKindMCPCall`; enforce live `activePolicy != observe && !ReadOnly()` in `ConfirmPending`, `Confirmed && currentTurn2() != nil` + Turn-2 tool latching, Turn-1-pinned execution, `SkipSummarization=true`, kind-aware pending/outcome `ViewSpec` builders (`ConfirmKind` set, `HasPDBBlocker=false`), and `RecordActionDecision`. |
| `kaiscore/pkg/agent/callbacks.go` | Modify | Update `BeforeToolCallback` (`managedGCPMCPTool` destructive block + policy-coupled mutation check, `run_local_command` args classification, user `mcp.servers[]` unconditionally read-only), generalize `AfterToolCallback` Turn-1 pause suppression & Turn-2 `SkipSummarization=true`, and scrub + ANSI-strip all new `PendingConfirmation` fields in `scrubViewSpec`. |
| `kaiscore/pkg/agent/runtime.go` | Modify | Add `LocalExecConfig` & `KubeconfigPath` to `RuntimeConfig`; wire `localExecToolset` & lazy `gcpMCPToolset`; make `livePolicy`/`liveCtx` unconditionally win in `buildDynamicInstruction` with dynamic GCP MCP hints and live-`propose` refusal-override directive; generalize confirmation narratives (`runtime.go:582-584`). |
| `kaiscore/pkg/agent/manager.go` | Modify | Add `LocalExecConfig` & `KubeconfigPath` to `ModelManagerConfig` and forward in `runtimeConfigForProfile`. |
| `kaiscore/pkg/agent/skills.go` | Modify | Update `kopilotSkillSystemInstruction` to reference policy-gated `run_local_command` and default GCP MCP connectors cleanly. |
| `kaiscore/pkg/agent/local_exec_test.go` | Create | Comprehensive TDD suite for `run_local_command` (all 6 binaries, Scenario 1.1–1.4, CO-1, CO-3, env stripping, process-group kill, HITL Turn 1/Turn 2). |
| `kaiscore/pkg/agent/gcp_mcp_test.go` | Create | Comprehensive TDD suite for `gcpAuthProvider`, `gcpMCPToolset`, Scenario 2.1–2.4, 3.1, CO-2, CI-1, CI-2, dynamic Bearer token scrubbing across `Ctrl-V`/`audit.jsonl`, and live `:policy`/`:ctx` switches. |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Add `"run_local_command"` to `system2ToolNames`; generalize confirmation fallback titles/narratives (`orchestrator.go:567-571,606-609,1373-1384`) for `ConfirmKindLocalCommand` / `ConfirmKindMCPCall`. |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Add tests for `ConfirmKindLocalCommand` / `ConfirmKindMCPCall` dispatch, `:policy` switch invalidation, and kind-aware fallback strings (CI-3). |
| `kaiscore/pkg/doctor/doctor.go` | Modify | Update canonical checks `9 -> 10` (`#10 local-cli` via `exec.LookPath`-only, never `fail`, airgap `gcloud` note); return `activeCtx` from `checkKubeconfig` to `#7 mcp-servers` for local-only GCP project/auth readiness (`warn` on missing auth in `auto`, exact-secret-ring scrub). |
| `kaiscore/pkg/doctor/doctor_test.go` | Modify | Update canonical 10-check order, add GCP MCP (`#7`) & `local-cli` (`#10`) tests (airgap/non-GKE skip, ambient `GOOGLE_CLOUD_PROJECT` isolation, token scrub). |
| `internal/tui/views.go` | Modify | Make `prepareDiffConfirmation`, `diffPolicyBanner`, `diffOutcomeFooter`, `formatDiffOutcomeLine`, and `extractDiffMetadataCopy`/`extractDiffViewCopy` switch on `ConfirmKind` (pending CLI/MCP cards, scrubbed outcome `Narrative`, explicit `case "error":`, `:undo` restricted to `ConfirmKindPatch`). |
| `internal/tui/model.go` | Modify | Generalize confirmation status copy (`model.go:1050,1227-1231`) for `ConfirmKind` while keeping `f` Force disabled on non-patch kinds (`HasPDBBlocker == false`). |
| `internal/tui/model_test.go` | Modify | Add TUI rendering, `[a]`/`[x]`/`[f]` interaction, outcome `Narrative`, `"error"` footer, and `:undo` suppression tests for `ConfirmKindLocalCommand` & `ConfirmKindMCPCall` (CI-3). |
| `cmd/kais-tui/root.go` | Modify | Forward `LocalExecConfig: cfg.LocalExec` and `KubeconfigPath: flags.kubeconfig` into `agent.ModelManagerConfig`. |
| `cmd/kais-tui/root_test.go` | Modify | Update `len(rep.Checks) == 9 -> 10` and verify `LocalExecConfig` / `KubeconfigPath` wiring. |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Forward `LocalExecConfig` & `KubeconfigPath` into `agent.RuntimeConfig`; make `writeCLIPrompt`, `handleCLIPendingConfirmation` (`--yes` + `-n` kind-aware scoping, `Force` ignored on non-patch), and `checkConfirmExitError` (`case "error":` non-zero, `"rejected"` exit `0`) kind-aware. |
| `kaiscore/cmd/kais-cli/format.go` | Modify | Render `ConfirmKindLocalCommand` / `ConfirmKindMCPCall` previews and scrubbed outcomes in `table`/`md`; restrict `viewUndoCommand` strictly to `ConfirmKindPatch`. |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Update `len(rep.Checks) == 9 -> 10` and add CLI HITL prompt, `--yes -n` fail-closed (R2-I2), `"error"` non-zero exit, `"rejected"` exit `0`, and `:undo` suppression tests. |
| `kaiscore/pkg/remote/stream_wire.go`, `debug.go`, `exec.go`, `portforward.go`, `resize_{unix,other}.go`, `remote_test.go` | Create / Modify | Eliminate the ~5.5 MiB `k8s.io/api/core/v1` scheme/protobuf init graph from `kais-cli` by replacing `k8s.io/client-go/tools/{remotecommand,portforward}` (which imported `core/v1` solely for 9 string constants) and `debug.go`'s 2 JSON structs with lean protocol-identical streaming in `stream_wire.go`, giving `darwin/arm64` (`31.6 MiB`) and `linux/amd64` (`33.3 MiB`) comfortable `< 35 MiB` headroom with `0` `go.mod` changes. |
| `docs/FEATURE-MAP.md`, `docs/plans/00-ROADMAP.md`, `docs/INDEX.md` | Modify | Document Milestone 020 surfaces and stamp completion. |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Foundation Contracts, Exact-Secret Ring, Config Schema & Policy Audit (TDD)
- [x] **Step 1.1 (Red)**: Write failing tests in `kaiscore/pkg/redact/redact_test.go` (thread-safe `ExactSecretRing` + `StripANSI`), `kaiscore/pkg/config/loader_test.go` (`mcp.gcp.mode` enum, `localExec` defaults/validation, exact 8 reserved names preserving `gcp-docs-local`/`gcp-meta`), and `kaiscore/pkg/policy/policy_test.go` (`RecordActionDecision`, `:audit` `Rollbackable=false`, `UndoForContext` refusal, Bearer token redaction).
- [x] **Step 1.2 (Green)**: Implement `redact` exact-secret ring & `StripANSI`, `engine` `ConfirmationKind` + additive `PendingConfirmation`/`ViewSpec` fields, `config` schema/types/loader/exact-8 reservation, and `policy.Gate.RecordActionDecision`.
- [x] **Step 1.3 (Refactor & Verify)**: Run `gofmt -s -w` and `(cd kaiscore && GOWORK=off go vet ./pkg/redact/... ./pkg/engine/... ./pkg/config/... ./pkg/policy/... && GOWORK=off go test -race -count=1 ./pkg/redact/... ./pkg/engine/... ./pkg/config/... ./pkg/policy/...)`.

### Execution Group 2: Core Agent — `gcpAuthProvider`, Default GCP MCP 4-Pack, `run_local_command`, Generalized `hitlBridge` & `CallbackGuard` (TDD)
- [x] **Step 2.1 (Red — `local_exec_test.go`)**: Write failing behavioral tests covering Scenarios 1.1–1.4, **CO-1** (`kubectl delete` ns/`-A`/implicit-ns + `set env --from=secret/`), **CO-3** (`hubble` TLS file flags), all hard-deny vectors (file-read flags, secret normalization, pre-verb global flags, `alpha`/`beta`, plugin rejection, env isolation, `-pgid` timeout kill), and HITL Turn-1/Turn-2 approval/rejection.
- [x] **Step 2.2 (Red — `gcp_mcp_test.go`)**: Write failing behavioral tests covering Scenarios 2.1–2.4, 3.1, **CO-2** (single-read non-symlink ADC JSON validation, `universe_domain`, empty-or-Google `token_uri`, dial-guarded no-redirect HTTP client), **CI-1** (`(endpoint, project)` cooldown isolation), **CI-2** (injectable zero-IMDS test harness), closed 24-verb read-only classifier + `ReadOnlyHint` non-override + destructive block, unforgeable `managedGCPMCPTool` vs user `mcp.servers[]`, live `:policy`/`:ctx` transitions, and dynamic Bearer token scrubbing across `Ctrl-V`/`audit.jsonl`.
- [x] **Step 2.3 (Green)**: Implement `gcp_auth.go`, `gcp_mcp.go`, `local_exec.go`, and updates to `mcp.go`, `mcp_filter.go`, `hitl.go`, `callbacks.go`, `runtime.go`, `manager.go`, `skills.go` (ensuring zero literal forbidden `"sh", "-c"` substring per **I5**).
- [x] **Step 2.4 (Refactor & Verify)**: Run `(cd kaiscore && GOWORK=off go vet ./pkg/agent/... ./pkg/engine/... && GOWORK=off go test -race -count=1 ./pkg/agent/... ./pkg/engine/...)` (verifying `firewall_test.go` + `TestKaiscoreGoModContainsZeroProhibitedModules` green and `0` `go.mod` diff).

### Execution Group 3: Orchestrator, Doctor (`9 -> 10`), & TUI Confirmation Surfaces (TDD)
- [x] **Step 3.1 (Red)**: Write failing tests in `kaiscore/pkg/orchestrator/orchestrator_test.go` (**CI-3** kind-aware confirmation fallback strings & `:policy` invalidation), `kaiscore/pkg/doctor/doctor_test.go` (10-check order, `#7` `activeCtx` GCP readiness + ambient `GOOGLE_CLOUD_PROJECT` isolation + token scrub, `#10` `local-cli` `skip`/`pass`/`warn` + airgap `gcloud` note), and `internal/tui/model_test.go` (**CI-3** kind-aware cards, outcome `Narrative`, `"error"` footer, `:undo` suppression, `f` Force disabled).
- [x] **Step 3.2 (Green)**: Implement updates in `kaiscore/pkg/orchestrator/orchestrator.go`, `kaiscore/pkg/doctor/doctor.go`, and `internal/tui/{views.go,model.go}`.
- [x] **Step 3.3 (Refactor & Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -count=1 ./pkg/orchestrator/... ./pkg/doctor/...)` and `go test -race -count=1 ./internal/tui/...`.

### Execution Group 4: `cmd/kais-tui`, `kaiscore/cmd/kais-cli`, Docs, Cross-Arch Binary Budget & Full Gate (TDD)
- [x] **Step 4.1 (Red)**: Write failing tests in `cmd/kais-tui/root_test.go` (10 doctor checks + `ModelManagerConfig` wiring) and `kaiscore/cmd/kais-cli/cli_test.go` (10 doctor checks, kind-aware `writeCLIPrompt`/table/md, **R2-I2** `--yes -n` fail-closed on omitted CLI namespace, `"error"` non-zero exit, `"rejected"` exit `0`, `:undo` suppression).
- [x] **Step 4.2 (Green)**: Implement updates in `cmd/kais-tui/root.go` and `kaiscore/cmd/kais-cli/{root.go,format.go}`.
- [ ] **Step 4.3 (Binary Budget, Docs & Full Proof)**:
  - Update `docs/FEATURE-MAP.md` and `docs/plans/00-ROADMAP.md` (Milestone 020).
  - Run `make format && make docs-index && make verify && make eval && make check-bands && make build-cli && make build`.
  - Verify **I1** static `CGO_ENABLED=0` `bin/kais-cli < 36,700,160` bytes on BOTH `darwin/arm64` (`stat -f%z bin/kais-cli`) and `linux/amd64` (`(cd kaiscore && GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o /tmp/kais-cli-linux-amd64 ./cmd/kais-cli && stat -f%z /tmp/kais-cli-linux-amd64 && rm -f /tmp/kais-cli-linux-amd64)`).
  - Run independent Stage 5 read-only verification before committing & stamping Milestone 020 shipped.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| `bin/kais-cli` breaches `35 MiB` (`109.65 KiB` headroom across `darwin/arm64` & `linux/amd64`) | High | Zero new external Go modules (`0` `go.mod` diff); pure-stdlib OAuth2/JWT exchange in `gcp_auth.go`; eliminate the ~5.5 MiB `k8s.io/api/core/v1` init link graph via `kaiscore/pkg/remote/stream_wire.go`, yielding `31.6 MiB` (`darwin/arm64`) and `33.3 MiB` (`linux/amd64`). |
| Prompt-injected CLI argument bypasses read-only / secret guards | Critical | Flag-aware per-binary parser rejecting unknown global flags, closed read-only AND closed mutating verb allowlists (zero plugin RCE), normalized `kubectl` Secret checks, minimal allowlisted subprocess env, `Stdin=nil`, `Dir=os.TempDir()`. |
| ADK-Go v2 invokes `tool.Run` on operator rejection or unlatched Turn-2 GCP MCP tool | High | Gate Turn-2 handlers on `tc.Confirmed && currentTurn2() != nil` + matching `(ConfirmKind, functionCallID)`, set `SkipSummarization=true` on all Turn-2 paths, and latch staged GCP MCP tool for Turn-2 dispatch. |
| Rotated GCP OAuth2 Bearer token leaks into `Ctrl-V`, `audit.jsonl`, or `doctor` | Critical | Shared `sync.RWMutex` `ExactSecretRing` integrated into `redact.Scrubber` across MCP, `CallbackGuard`, `PolicyGate`, and `doctor`; zero raw token writes in errors or logs. |
| `staticcheck SA1019` warning on deprecated `DetectOptions.CredentialsJSON` | Medium | Use `credentials.NewCredentialsFromJSON(credType, jsonBytes, opts)` instead of `DetectOptions.CredentialsJSON`. |
| `eval-phase4-2-agent-mcp` fails on literal shell-exec substring in `kaiscore/pkg/agent/` | Medium | Never write the literal forbidden shell-exec pair inside non-test `kaiscore/pkg/agent/*.go` comments or error strings; verified by `make eval`. |

---

## 5. Proof of Correctness & Harness

- [ ] **Docs & Chain**: `make docs-index && python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits `0`.
- [ ] **Full Verification**: `make verify` exits `0` (all 16 Go packages `-race`, docs-chain, directives, feature-map, `go vet`, `gofmt`, `0` `TODO:`/`FIXME:`).
- [ ] **AI Evals & Integrity**: `make eval` exits `0` (`47/47` PASS, Tier 3 SHA-256 lock valid, `3/3` mutants caught).
- [ ] **Control Bands**: `make check-bands` exits `0`.
- [ ] **Cross-Arch Binary Budget**: `make build-cli` (`darwin/arm64`) and `GOOS=linux GOARCH=amd64` static `kais-cli` are both strictly `< 36,700,160` bytes (`35 MiB`), `0` new external modules in `go.mod` / `kaiscore/go.mod`, and `make build` succeeds.
- [ ] **Independent Stage 5 Verification**: Read-only `verifier` audit returns `APPROVED` (`0 Blocker, 0 Important`) before local commit & ship stamp.

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate, every Carry-Over Important from Spec Validation maps to a named Red -> Green test that must pass before `status: shipped`:

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `CO-1` | R2 (S1) | Step 2.1 | `TestLocalExecKubectlDeleteProtectedAndSetEnvSecretParity` (`kaiscore/pkg/agent/local_exec_test.go`) | [ ] |
| `CO-2` | R2 (S1/S2) | Step 2.2 | `TestGCPAuthADCJSONValidationNewCredentialsAndDialGuard` (`kaiscore/pkg/agent/gcp_mcp_test.go`) | [ ] |
| `CO-3` | R2 (S1) | Step 2.1 | `TestLocalExecHubbleRejectsTLSFileFlags` (`kaiscore/pkg/agent/local_exec_test.go`) | [ ] |
| `CI-1` | R2 (S3) | Step 2.2 | `TestGCPMCPDiscoveryCooldownIsolatedPerEndpointAndProject` (`kaiscore/pkg/agent/gcp_mcp_test.go`) | [ ] |
| `CI-2` | R2 (S3) | Step 2.2 | `TestGCPAuthZeroIMDSDialsUnderAirgapAndUnitTests` (`kaiscore/pkg/agent/gcp_mcp_test.go`) | [ ] |
| `CI-3` | R2 (S3) | Step 3.1 | `TestConfirmKindAwareTitlesNarrativesAndTUIStatusStrings` (`kaiscore/pkg/orchestrator/orchestrator_test.go`, `internal/tui/model_test.go`) | [ ] |
| `R2-I2` | R2 (S2) | Step 4.1 | `TestCLIConfirmYesNamespaceFailsClosedWhenLocalCommandOmitsNamespace` (`kaiscore/cmd/kais-cli/cli_test.go`) | [ ] |
| `I1` | R1/R2 (S2) | Step 4.3 | `make build-cli` + `GOOS=linux GOARCH=amd64` static `kais-cli < 36,700,160` bytes (`35 MiB`) | [ ] |
| `I5` | R1/R2 (S2) | Step 4.3 | `make eval` (`eval-phase4-2-agent-mcp` passes with zero forbidden substring) | [ ] |
