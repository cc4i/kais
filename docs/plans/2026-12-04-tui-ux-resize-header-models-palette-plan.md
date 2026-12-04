---
slug: tui-ux-resize-header-models-palette
kind: plan
status: shipped
shipped: 872c1c0
parent: docs/specs/2026-12-04-tui-ux-resize-header-models-palette-design.md
---

# Plan: TUI Dynamic Resize, Tidy 3-Row Header, Live Model/Policy Switching & `:` Command Palette (Milestone `005b`)

**Linked Spec**: [`docs/specs/2026-12-04-tui-ux-resize-header-models-palette-design.md`](../specs/2026-12-04-tui-ux-resize-header-models-palette-design.md)  
**Spec Validation Report**: [`docs/reviews/2026-12-04-tui-ux-resize-header-models-palette-spec-validation.md`](../reviews/2026-12-04-tui-ux-resize-header-models-palette-spec-validation.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Shipped (`872c1c0`)

---

## 1. Scope & Strategy

- **Objective**: Implement Milestone `005b` (`tui-ux-resize-header-models-palette`) across `kaiscore/pkg/{config,engine,policy,agent,orchestrator}`, `cmd/kais-tui`, and `internal/tui`: mutable pane split resizing (keyboard + opt-in Bubble Tea v2 `MouseModeCellMotion` drag & header-picker clicks), clean TUI-normalized pane border titles with inline live/loading/AI badges and deduplicated framed headers, tidy 2-column × 3-row top bar with `K8s Rev` and silent nominal enrichment, session-scoped `:models`/`:model` and `:policy`/`:mode` switching integrated with Phase 4.2 MCP cleanup and Phase 4.3 HITL invalidation, and a single-registry 2-stage `:` command palette + Help reference.
- **Strategy**: Vertical-slice behavioral TDD (`Red -> Green -> Refactor -> GOPROXY=off make verify`) across 5 sequential compiling execution groups referencing the approved spec instead of restating it. Zero new `go.mod` / `kaiscore/go.mod` dependencies; preserve all 3 `depguard` firewalls (`kaiscore_isolation`, `k8s_boundary`, `adk_genai_encapsulation`), `tui_boundary`, `cmd_boundary`, bidirectional `pkg/orchestrator <-> pkg/agent` isolation, and all 33 existing `evals/eval-config.json` checks.
- **Hard Pause**: Zero `.go` or `kais.v1alpha1.json` edits execute until this plan passes 3-skeptic independent read-only validation (`2/3` majority APPROVED, `0` confirmed Blockers) and is promoted to `status: in-progress`.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/config/schema/kais.v1alpha1.json` | Modify | Add optional top-level `"ui"` object (`additionalProperties: false`, `"mouse": { "type": "boolean", "default": false }`) preserving existing schema rules (`kais.v1alpha1.json:7-131`) (Spec §3.3) |
| `kaiscore/pkg/config/config.go` | Modify | Add `UIConfig{Mouse bool}` and `UI UIConfig` on `Config` (`config.go:124-134`) (Spec §3.3) |
| `kaiscore/pkg/config/loader.go` | Modify | Decode optional `ui.mouse` (default `false`, `loader.go:50-58,159-185,202-284`); strip `Fragment` in `sanitizeURLForError` and apply it at `loader.go:678` (Spec §3.3, §5) |
| `kaiscore/pkg/config/loader_test.go` | Modify | Add tests for `ui.mouse` default (`false`), `ui.mouse: true`, unknown `ui.*`/non-bool rejection, and invalid-URL airgap sanitization while preserving all existing `loader_test.go` cases |
| `kaiscore/pkg/engine/contracts.go` | Modify | Add `WorkspaceState.{ServerVersion,ActiveKopilotProfile,ActiveKopilotModel,ActiveRouterModel}` (`omitempty`, `contracts.go:571-580`), `ModelRoleKopilot`/`ModelRoleRouter`, `ModelProfileInfo`, `ModelManager` interface, `PaletteCache`, and optional `PaletteCacheProvider` (Spec §3.3) |
| `kaiscore/pkg/engine/views.go` | Modify | Add `FormatModelsView` (`ACTIVE \| PROFILE \| ROLE \| PROVIDER \| MODEL \| STATUS`, `Ref: nil`) and `FormatPolicyView` (`ACTIVE \| MODE \| ACCESS \| DESCRIPTION`, `Ref: nil`) (Spec §3.3) |
| `kaiscore/pkg/engine/contracts_test.go` | Modify | Add JSON `omitempty` round-trip assertions for additive `WorkspaceState` and `ModelProfileInfo` fields while preserving existing `contracts_test.go` assertions |
| `kaiscore/pkg/engine/tables_test.go` | Modify | Add behavioral tests for `FormatModelsView` and `FormatPolicyView` (columns, `Ref == nil`, `--readonly` note, deterministic row formatting) |
| `kaiscore/pkg/engine/firewall_test.go` | Modify | Enforce bidirectional `pkg/orchestrator` must not import `pkg/agent` in `checkImports` (`firewall_test.go:57-61`) and add `TestFirewallRejectsOrchestratorImportingAgent` (`CO-1`) (Spec §5) |
| `kaiscore/pkg/policy/gate.go` | Modify | Guard `EffectiveMode` (`gate.go:194-203`) with `g.mu.RLock()`, always allocate a non-nil cloned `ContextOverrides` map in `NewGate` (`gate.go:41-51`), trim `clusterContext` consistently, and implement `(*Gate).SetContextMode(clusterContext string, mode engine.PolicyMode) error` (session-only override, `--readonly` hard-block returning `*DeniedError`, zero disk writes) (Spec Scenario 3.1, §3.3) |
| `kaiscore/pkg/policy/policy_test.go` | Modify | Add `TestPolicyGateSetContextModeSessionOverrideReadOnlyHardBlockAndConcurrentSafety` (`-race`, verifying caller map isolation, `--readonly` denial, empty/invalid validation, zero disk writes) while preserving existing `policy_test.go` assertions |
| `kaiscore/pkg/agent/decision.go` | Modify | Harden `isLocalURL` (`decision.go:259-280`) to require `http`/`https` + `config.IsAllowedAirgappedHost`, and add `sanitizeEndpointURL` stripping userinfo/query/fragment; keep `DecisionRouter.Route` (`decision.go:140-146`) untouched so `agent_test.go:91-94,1314-1332` stay green (Spec §3.3, §5) |
| `kaiscore/pkg/agent/models.go` | Modify | Sanitize `prof.BaseURL` via `sanitizeEndpointURL` in `BuildModel` error strings (`models.go:53-54`) and use hardened `isLocalURL` (Spec §3.3, §5) |
| `kaiscore/pkg/agent/runtime.go` | Modify | Add atomic `inFlight` counter (`beginOp`/`endOp` wrapping `Analyze` at `runtime.go:265`) + `(*Runtime).IsBusy() bool`; harden `airgapCheck` (`runtime.go:112-120`) via `isLocalURL` + `sanitizeEndpointURL` in errors and `ListConfiguredModels`/`CheckConfiguredModels` (`runtime.go:535,582`) (Spec §3.3) |
| `kaiscore/pkg/agent/hitl.go` | Modify | Wrap `(*Runtime).ConfirmPending` (`hitl.go:779`) in `r.beginOp()`/`defer r.endOp()` so `IsBusy()` stays true across active 60s rollout watches (Spec §3.3) |
| `kaiscore/pkg/agent/manager.go` | Create | Implement `ModelManagerConfig` (forwarding `ContextManager`, `PolicyGate`, `Scrubber`, `MCPConfig`, `SessionDir`, `UserSkillsDir`, and `RolloutWatchTimeout`/`RolloutPollInterval` across rebuilds), `ModelManager`, `NewModelManager(ctx, cfg) (*ModelManager, error)` (`ErrMissingAPIKey` + graceful S1 key degradation; fail-fast on unsupported provider/`--airgapped`), `StartupWarnings()`, `var _ engine.ModelManager = (*ModelManager)(nil)`, `ListModels`, `ActiveKopilot`/`ActiveRouter`, `DeepAgent()` (`nil` when `activeRT == nil`/closed, else in-flight facade), `DecisionRouter()`, `SwitchKopilot`, `SwitchRouter` (`off` or `gemini-decision` resolving `GEMINI_API_KEY`/`GOOGLE_API_KEY` fallback via `DecisionConfig.APIKey` + `--airgapped` & busy guards), and `Close()` (Spec Scenario 3.2, §3.2–3.3) |
| `kaiscore/pkg/agent/manager_test.go` | Create | White-box `package agent` hermetic mock-HTTP & fake-reader unit tests (zero `t.Setenv` in `t.Parallel()`) covering Step 2.1 `TestAgentAirgapSanitizationAndRuntimeIsBusy` + `CO-2`..`CO-5` (`-race`) while keeping `agent_test.go` and `mcp*_test.go` untouched |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Add optional `ModelManager engine.ModelManager` on `Dependencies` (`orchestrator.go:51-63`); snapshot `o.deepAgent()`/`o.decisionRouter()` per call; add `confirmInFlight` guard around `handleConfirm` (`orchestrator.go:314-382`); add raw-token `:models`, `:model`, `:policy`, `:mode` routing before `parseCommand` and before `o.active()` (keeping `router_tier0.go` unchanged); compare `ActiveKopilot()` before/after `SwitchKopilot` to clear `LastPayload` & `SessionID` strictly on Kopilot profile/active change; parameterize `invalidatePending("policy-changed")`; keep `:ctx <target>` offline while refreshing `ServerVersion` lazily after active cluster execution succeeds (after `handleDiagnose`'s `da == nil` guard, keyed by `(ctxName, epoch)`); sync live model labels in `Workspace()`; implement `engine.PaletteCacheProvider` (Spec Scenarios 2.2, 3.1–3.2, 4.1, §3.3) |
| `kaiscore/pkg/orchestrator/enrich.go` | Modify | Snapshot `dr := o.decisionRouter()` once into a local variable at the start of `EnrichView` (`enrich.go:35-42`) so concurrent `:model router off` never nil-derefs (Spec §3.3) |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Add `CO-6`, `CO-7`, `CO-8`, `CO-9`, `TestOrchestratorKopilotSwapClearsLastPayloadAndSessionIDOnlyOnChange` (`CO-16`), `:models`/`:model`/`:policy`/`:mode` table & swap tests, and `CachedPaletteData()` tests while preserving `orchestrator_test.go:373,384,395,408-414,455,525-557,972,1526` |
| `internal/tui/commands.go` | Create | Single declarative `CommandSpecs` registry + exported Stage-1/Stage-2 matcher, 3-token `:model ` filtering, `StripNonSGR`-safe prefix ghost text, bounded `min(6, availBodyRows)` popup renderer, `historyIdx` cycling helper, and Help `Commands (:)` generator capped `<= 40` lines (Spec Scenarios 4.1–4.2, §3.3) |
| `internal/tui/commands_test.go` | Create | External `package tui_test` unit tests covering `CO-14-cmd` (prefix/fuzzy ranking, SGR-safe prefix ghost text, 3-token `:model ` filtering, 50-entry `historyIdx` state machine, single-registry & `<= 40`-line Help cap) |
| `internal/tui/keymap.go` | Modify | Add `ActionResizeLeft`, `ActionResizeRight`, `ActionResizeReset`, `ActionCommandComplete`; bind `alt+left`/`alt+right` in `FocusCanvas` & `FocusChat`, `[`/`]`/`=` in `FocusCanvas` only, `tab` -> `ActionCommandComplete` in `FocusCommand` only; add 1 compact resize binding inside `Kopilot` section keeping `len(HelpSections(km)) == 4` (Spec Scenarios 1.1, 4.1–4.2, §3.3) |
| `internal/tui/keymap_test.go` | Modify | Deliberate update at `keymap_test.go:167` (`FocusCommand` `"tab"` -> `ActionCommandComplete`, per Spec §3.4 #1) + new resize binding assertions while preserving `keymap_test.go:78-88,190,275,292-295` |
| `internal/tui/views.go` | Modify | Add `CanvasState.Framed bool` (`views.go:26-31`, omitting duplicate title row only when `Framed: true`), add `TableSubModeModelList` & `TableSubModePolicyList` (`views.go:14-23`, returning `nil` in `TableRowRef`), and export `FormatPaneTitle(v *engine.ViewSpec, ws engine.WorkspaceState) string` normalizing pane titles in TUI while honoring embedded `:po -n <ns>` namespaces (Spec Scenarios 2.1, 3.1–3.2, §3.3) |
| `internal/tui/overlay.go` | Modify | Render categorized `Commands (:)` from `commands.go` in right column below KAIS logo when `innerW >= 92` (`width >= 94`, `leftW >= 52`, right col `<= len(leftLines)` = `40` lines), logo-only on rows `0..4` for `74..91`, stacking below `Overlays` for `< 92` (`0x0`-safe) (Spec Scenario 4.2, §4 Alt #4) |
| `internal/tui/views_test.go` | Modify | Add `CO-10` (`TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays`), `CO-12` (`TestFormatCanvasPaneTitleNormalizationAndNamespaceOverride`), and `CanvasState.Framed` tests while preserving `views_test.go:160-166,475-527,628-653,864-1135` untouched |
| `internal/tui/model.go` | Modify | Add `Options.MouseEnabled`, mutable `splitPct` (`62`, `[25..80]`, `>=24` cols/pane, `Alt+←/→`/`[`/`]`/`=`/`:split`/`:mouse`), `│` divider rail, Bubble Tea v2 `View.MouseMode` (before `0x0` early return) + `View.ReportFocus`, divider drag + pure `HeaderLayout(ws, w, h)` clicks, 2-col × 3-row header (`>=110`, `96..109`, `<96`, `<16`, `<12`, `K8s Rev`, silent nominal), narrow `─╮` truncation, live `"Kopilot"` badge, `TableSubModeModelList`/`PolicyList`, `Model.{prevPolicyMode,prevKopilotProfile,prevKopilotModel}` pending-scrub/session-rotate (leaving `stream.go` unchanged), and `commands.go` palette/ghost/`historyIdx`/`seenNamespaces` wiring (Spec Scenarios 1.1–4.1, §3.3) |
| `internal/tui/model_test.go` | Modify | Deliberate header updates at `model_test.go:1311,1622,1631,1668` (Spec §3.4 #2–3) + `CO-11`, `CO-13`, `CO-14-model`, `CO-15-tui` (`fakeDispatcher` + `engine.*` only per `tui_boundary`) preserving `model_test.go:338-341,581-586,670-675,928-1003,1481,1541-1549,1831-2233` |
| `cmd/kais-tui/root.go` | Modify | Add `--mouse` flag (overrides `cfg.UI.Mouse`, default `false`) into `tui.Options.MouseEnabled`; construct `modelMgr, mgrErr := agent.NewModelManager(...)`, unconditionally chain `modelMgr.Close()` into `defer cleanup()` whenever `modelMgr != nil` (including degraded `ErrMissingAPIKey`), branch on `errors.Is(mgrErr, agent.ErrMissingAPIKey)` for `StartupNotice`, surface `modelMgr.StartupWarnings()`, and pass `ModelManager` into `orchestrator.Dependencies` (Spec Scenarios 1.2, 3.2, §3.3) |
| `cmd/kais-tui/root_test.go` | Modify | Deliberate header/border updates at `root_test.go:274,400,493,835` (updated at Step 4.3 when TUI header changes; Spec §3.4 #4) + `CO-15-root` & `--mouse` precedence tests at Step 4.4 preserving `root_test.go:283-328,409-457,556-785,892-1221` |
| `evals/eval-config.json` | Modify | Add 8 focused per-target Phase 4b directive evals (`eval-phase4b-{config-schema,config-ui,engine-models,policy-session,agent-manager,orchestrator-runtime,cmd-tui-wiring,tui-ux-palette}`, total `41` checks) matching `evals/run_evals.py:56-91` |
| `evals/manifest.json` | Modify | Refresh dataset SHA-256 via `python3 .sdlc/scripts/audit_eval_integrity.py --update-manifest` |
| `docs/FEATURE-MAP.md` | Modify | Document Milestone `005b` surfaces and update eval count to `41 checks` (keep ancestor SHA `6b7e876` for Commit 1; stamp `<commit1-sha>` in Commit 2) |
| `docs/INDEX.md` | Modify | Regenerated via `make docs-index` |
| `docs/plans/00-ROADMAP.md` | Modify | Move `005b` from Upcoming to Active Release table (`IN_CONSTRUCTION` at Step 1.1; `COMPLETED` with `<commit1-sha>` at Step 5.2 Commit 2) |
| `docs/reviews/2026-12-04-tui-ux-resize-header-models-palette-review.md` | Create | Final independent read-only verifier review report saved in Step 5.2 (zero raw file-URI links or workstation home paths) |

*(Note: `kaiscore/cmd/kais-cli/` requires zero source edits; additive `WorkspaceState` fields use `omitempty` so existing `cli_test.go` golden/JSON outputs remain green untouched.)*

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Plan Activation, Config Schema, Domain Contracts & Session PolicyGate (TDD)
- [x] **Step 1.1 (Activate & `pkg/config` Red -> Green -> Refactor)**: Promote this plan to `status: in-progress`, move Milestone `005b` into the Active Release table of `docs/plans/00-ROADMAP.md` (`IN_CONSTRUCTION`), and run `make docs-index` immediately so `generate_docs_index.py --check` stays green. Write failing Red tests in `kaiscore/pkg/config/loader_test.go` for `ui.mouse` defaulting to `false`, decoding `ui.mouse: true`, rejecting unknown `ui.*`/non-bool values, and sanitizing invalid-URL airgap errors; implement in `kaiscore/pkg/config/{schema/kais.v1alpha1.json,config.go,loader.go}` (`sanitizeURLForError` stripping `Fragment` at `loader.go:576-588,678`).
- [x] **Step 1.2 (`pkg/engine` Contracts, Views & Firewall Red -> Green -> Refactor)**: Write failing Red tests `TestFirewallRejectsOrchestratorImportingAgent` (`CO-1`) in `kaiscore/pkg/engine/firewall_test.go`, JSON `omitempty` round-trip tests in `kaiscore/pkg/engine/contracts_test.go`, and `FormatModelsView`/`FormatPolicyView` tests in `kaiscore/pkg/engine/tables_test.go`; implement additive types/interfaces in `kaiscore/pkg/engine/{contracts.go,views.go}` and bidirectional `pkg/orchestrator -> pkg/agent` rule in `firewall_test.go`.
- [x] **Step 1.3 (`pkg/policy` Session Override Red -> Green -> Refactor)**: Write failing Red test `TestPolicyGateSetContextModeSessionOverrideReadOnlyHardBlockAndConcurrentSafety` in `kaiscore/pkg/policy/policy_test.go`; implement `g.mu.RLock()` on `EffectiveMode`, non-nil cloned `ContextOverrides` in `NewGate`, consistent context trimming, and `(*Gate).SetContextMode` in `kaiscore/pkg/policy/gate.go`.
- [x] **Step 1.4 (Group Verify)**: Run `make docs-index && GOPROXY=off make verify`.

### Execution Group 2: `pkg/agent` Airgap Hardening, `Runtime.IsBusy` & `ModelManager` Lifecycle (TDD)
- [x] **Step 2.1 (Airgap SSRF Hardening, Endpoint Sanitization & `Runtime.IsBusy` Red -> Green -> Refactor)**: Write failing white-box `package agent` Red test `TestAgentAirgapSanitizationAndRuntimeIsBusy` in `kaiscore/pkg/agent/manager_test.go` covering `isLocalURL`/`airgapCheck`/`BuildModel`/`ListConfiguredModels`/`CheckConfiguredModels` (`metadata.google.internal`, `fd00:ec2::254`, IPv4-mapped IPv6, non-HTTP schemes, and zero credential/query/fragment leaks in errors) plus `Runtime.IsBusy()` across in-flight `Analyze` and `ConfirmPending`; implement in `kaiscore/pkg/agent/{decision.go,models.go,runtime.go,hitl.go}` while leaving `DecisionRouter.Route` (`decision.go:140-146`) key lookup unchanged.
- [x] **Step 2.2 (`agent.ModelManager` Lifecycle & Initial Surface Map Red -> Green -> Refactor)**: Write failing hermetic `package agent` Red tests in `kaiscore/pkg/agent/manager_test.go` (avoiding `t.Setenv` in `t.Parallel()` tests):
  - `TestAgentAirgapBlocksCloudMetadataAndSanitizesEndpointErrors` (`CO-2`, covering `fallbackProfile` in `ListModels()`, sanitized `ModelProfileInfo.Endpoint`, and `SwitchKopilot`/`SwitchRouter` sanitized airgap/build errors)
  - `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` (`CO-3`)
  - `TestModelManagerRouterDefaultGeminiEnvKeyAndGracefulStartup` (`CO-4`)
  - `TestModelManagerSwitchCloseRaceBusyRefusalAndSameProfileNoOp` (`CO-5`, `-race`, covering `ModelManagerConfig` runtime pass-through including rollout timings, serialized swaps, `SwitchKopilot` & `SwitchRouter` busy `Analyze`/`ConfirmPending` refusal, `SwitchRouter` `--airgapped` checks, post-build lock re-check `newRT.Close()`, outside-lock `oldRT.InvalidatePending("kopilot-model-switched")` + `oldRT.Close()` MCP cleanup, same-profile no-op, and `Close()` leaving `DeepAgent() == nil`)
  Implement `kaiscore/pkg/agent/manager.go` while preserving `agent_test.go` and `mcp*_test.go` untouched, and record Milestone `005b` in `docs/FEATURE-MAP.md` (keeping ancestor SHA `6b7e876`) so `.sdlc/surface.json` (`kaiscore/pkg/`) stays green in Step 2.3.
- [x] **Step 2.3 (Group Verify)**: Run `GOPROXY=off make verify`.

### Execution Group 3: `pkg/orchestrator` Runtime Commands, Lazy `ServerVersion` & Palette Cache (TDD)
- [x] **Step 3.1 (`pkg/orchestrator` Red -> Green -> Refactor)**: Write failing Red tests in `kaiscore/pkg/orchestrator/orchestrator_test.go`:
  - `TestOrchestratorCtxOfflineAndLazyServerVersionCrossContextParity` (`CO-6`, verifying `:ctx` does 0 discovery calls and `handleDiagnose --deep` with degraded Kopilot keeps 0 cluster calls before `*AINotConfiguredError`)
  - `TestOrchestratorModelAndPolicyRejectUnknownFlagsExtraArgsAndNilDeps` (`CO-7`)
  - `TestOrchestratorPolicyChangeInvalidatesPendingWithReasonOnlyOnChange` (`CO-8`)
  - `TestOrchestratorRefusesModelAndRouterSwapDuringInFlightConfirmPendingAndDegradedAINotConfigured` (`CO-9`)
  - `TestOrchestratorKopilotSwapClearsLastPayloadAndSessionIDOnlyOnChange` (`CO-16`, comparing `ActiveKopilot()` before/after swap so `LastPayload`/`SessionID` clear strictly on Kopilot profile/active change and preserve on same-profile no-op and Router swap)
  - Plus behavioral assertions for `:models`, `:model [kopilot|router] <profile|off>`, `:policy`/`:mode`, `Workspace()` live active model labels, and in-memory `CachedPaletteData()` (0 network calls).
  Implement in `kaiscore/pkg/orchestrator/{orchestrator.go,enrich.go}` while preserving `orchestrator_test.go:373,384,395,408-414,455,525-557,972,1526` and keeping `router_tier0.go` unchanged.
- [x] **Step 3.2 (Group Verify)**: Run `GOPROXY=off make verify`.

### Execution Group 4: `internal/tui` Palette, Help, Tidy Header, Resize/Mouse & `cmd/kais-tui` Wiring (TDD)
- [x] **Step 4.1 (`internal/tui/commands.go` & `keymap.go` Red -> Green -> Refactor)**: Write failing `package tui_test` Red test `TestCommandPaletteGhostSGRThreeTokenModelArgsAndHistoryState` (`CO-14-cmd`) in `internal/tui/commands_test.go`, update `internal/tui/keymap_test.go:167` per Spec §3.4 #1, and add resize/Tab binding tests in `keymap_test.go`; implement `internal/tui/commands.go` and `internal/tui/keymap.go` (preserving `keymap_test.go:78-88,190,275,292-295`).
- [x] **Step 4.2 (`internal/tui/views.go` & `overlay.go` Red -> Green -> Refactor)**: Write failing `package tui_test` Red tests `TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays` (`CO-10`), `TestFormatCanvasPaneTitleNormalizationAndNamespaceOverride` (`CO-12`), and `CanvasState.Framed` dedup checks in `internal/tui/views_test.go`; implement exported `FormatPaneTitle` + `CanvasState.Framed` + `TableSubMode{Model,Policy}List` in `internal/tui/views.go` and 2-column `Commands (:)` rendering in `internal/tui/overlay.go` while keeping all existing `views_test.go:160-166,475-527,628-653,864-1135` tests green untouched.
- [x] **Step 4.3 (`internal/tui/model.go` Red -> Green -> Refactor)**: Update deliberate header assertions at `internal/tui/model_test.go:1311,1622,1631,1668` AND `cmd/kais-tui/root_test.go:274,400,493,835` (per Spec §3.4 #2–4 so root package tests stay green continuously) and write failing Red tests in `internal/tui/model_test.go` (`fakeDispatcher` + `engine.*` only per `tui_boundary`):
  - `TestHeaderWidthBudgetsAndMouseHitRegionsAcrossBreakpoints` (`CO-11`, including click exit from `FocusCommand`/`FocusFilter`, `aiStreaming` guard, and `SanitizeInline` escape neutralization)
  - `TestSplitResizeClampPresetCycleFramedCornerAndMouseDragCancellation` (`CO-13`, verifying `View.ReportFocus` + `tea.BlurMsg`/`Button != MouseLeft` drag cancellation)
  - `TestModelPalettePopupBoundsHistoryModeAndCrossClusterNamespaceClear` (`CO-14-model`, including `handlePaste` resetting `historyIdx = -1` and command-bar `StripNonSGR` ghost preservation)
  - `TestModelsAndPolicyPickersScrubPendingRoleDispatchRefreshAndLiveBadgeRecovery` (`CO-15-tui`, including degraded same-profile `"key missing"` -> `"● Ready"` recovery)
  Implement in `internal/tui/model.go` while preserving `model_test.go:338-341,581-586,670-675,928-1003,1481,1541-1549,1831-2233` and leaving `internal/tui/stream.go` untouched.
- [x] **Step 4.4 (`cmd/kais-tui/root.go` Red -> Green -> Refactor)**: Write failing Red test `TestModelManagerDegradedKopilotLabelsAndRecoveryToLocalProfile` (`CO-15-root`, verifying `defer cleanup()` closes recovered MCP runtime even after degraded `ErrMissingAPIKey` startup) plus `--mouse` CLI/config precedence tests in `cmd/kais-tui/root_test.go`; implement in `cmd/kais-tui/root.go` (chaining `modelMgr.Close()` whenever `modelMgr != nil`) while preserving `root_test.go:283-328,409-457,556-785,892-1221`.
- [x] **Step 4.5 (Group Verify)**: Run `GOPROXY=off make verify`.

### Execution Group 5: Evals, Surface Map, Full Proof, Independent Verifier Audit & Two-Commit Ship
- [x] **Step 5.1 (Evals, Surface Map & Proof)**: Add 8 focused per-target Phase 4b directive evals to `evals/eval-config.json` (matching `evals/run_evals.py:56-91` per-target `must_contain` semantics and quoting `must_not_contain` import paths; total `41` checks):
  - `eval-phase4b-config-schema` (`targets: ["kaiscore/pkg/config/schema/kais.v1alpha1.json"]`: `"ui"`, `"mouse"`).
  - `eval-phase4b-config-ui` (`targets: ["kaiscore/pkg/config/"]`: `UIConfig`, `Mouse`).
  - `eval-phase4b-engine-models` (`targets: ["kaiscore/pkg/engine/"]`: `ModelManager`, `ModelProfileInfo`, `PaletteCacheProvider`, `FormatModelsView`, `FormatPolicyView`, `json:"serverVersion,omitempty"`, `json:"activeKopilotModel,omitempty"`).
  - `eval-phase4b-policy-session` (`targets: ["kaiscore/pkg/policy/"]`: `SetContextMode`, `PolicyObserve`, `DeniedError`).
  - `eval-phase4b-agent-manager` (`targets: ["kaiscore/pkg/agent/"]`: `NewModelManager`, `SwitchKopilot`, `SwitchRouter`, `IsBusy`, `IsAllowedAirgappedHost`, `sanitizeEndpointURL`, `kopilot-model-switched`; `must_not_contain`: `DeterministicRoute`, `"github.com/cc4i/kais/kaiscore/pkg/orchestrator"`).
  - `eval-phase4b-orchestrator-runtime` (`targets: ["kaiscore/pkg/orchestrator/"]`: `ModelManager`, `CachedPaletteData`, `ServerVersion`, `policy-changed`, `FormatModelsView`, `FormatPolicyView`; `must_not_contain`: `"github.com/cc4i/kais/kaiscore/pkg/agent"`).
  - `eval-phase4b-cmd-tui-wiring` (`targets: ["cmd/kais-tui/"]`: `NewModelManager`, `MouseEnabled`, `ErrMissingAPIKey`, `StartupWarnings`, `.Close()`).
  - `eval-phase4b-tui-ux-palette` (`targets: ["internal/tui/"]`: `MouseModeCellMotion`, `MouseClickMsg`, `ActionResizeLeft`, `ActionCommandComplete`, `TableSubModeModelList`, `TableSubModePolicyList`, `PaletteCacheProvider`, `K8s Rev:`; `must_not_contain`: `"google.golang.org/adk`, `"k8s.io/api`, `"github.com/cc4i/kais/kaiscore/pkg/agent"`, `"github.com/cc4i/kais/kaiscore/pkg/k8s"`).
  Run `python3 .sdlc/scripts/audit_eval_integrity.py --update-manifest`, finalize Milestone `005b` and `41 checks` in `docs/FEATURE-MAP.md` (keeping ancestor SHA `6b7e876` for Commit 1), run `make docs-index`, confirm `git diff go.mod go.sum kaiscore/go.mod kaiscore/go.sum` is empty, and execute every verification command in Section 5 below.
- [x] **Step 5.2 (Read-Only Audit & Two-Commit Ship)**:
  - Invoke independent read-only verifier (`.agents/agents/verifier.md`), resolve any findings, and save report to `docs/reviews/2026-12-04-tui-ux-resize-header-models-palette-review.md` (zero raw file-URI links or workstation home paths).
  - Run `make docs-index && GOPROXY=off make verify && GOPROXY=off make eval` after writing the review report to verify zero hygiene leaks before Commit 1.
  - **Commit 1 (`status: in-progress`)**: Keep Step 5.2 unticked, Spec `status: approved`, Plan `status: in-progress`; explicitly stage all Milestone `005b` code, tests, evals, `docs/FEATURE-MAP.md` (still referencing ancestor SHA `6b7e876`), `docs/INDEX.md`, `docs/plans/00-ROADMAP.md`, `docs/specs/2026-12-04-tui-ux-resize-header-models-palette-design.md`, `docs/plans/2026-12-04-tui-ux-resize-header-models-palette-plan.md`, and `docs/reviews/2026-12-04-tui-ux-resize-header-models-palette-{spec-validation,plan-validation,review}.md`, and commit to `feat/005b-tui-ux-resize-header-models-palette`.
  - **Commit 2 (`status: shipped`)**: Keep Spec `status: approved`; stamp Plan `status: shipped` with `shipped: <commit1-sha>`, update `docs/FEATURE-MAP.md` stamp to `<commit1-sha>`, update Milestone `005b` in `docs/plans/00-ROADMAP.md` to `COMPLETED` with `<commit1-sha>`, tick final boxes, run `make docs-index && GOPROXY=off make verify && GOPROXY=off make eval`, and create Commit 2.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Concurrent `:model` swap racing with in-flight `Analyze`/`ConfirmPending` or `EnrichView` causes `oldRT.Close()` use-after-close or `DecisionRouter` nil-deref | High | Serialize swaps in `ModelManager`, guard `Analyze`/`ConfirmPending` via `inFlight` + `Runtime.IsBusy()` + `Orchestrator.confirmInFlight`, snapshot `o.deepAgent()`/`o.decisionRouter()` into locals, close `oldRT` outside `m.mu`, and lock with `CO-5` (`-race`) & `CO-9`. |
| Moving startup `ErrMissingAPIKey` handling inside `agent.NewModelManager` removes tokens required by SHA-256-locked `eval-phase2-cmd-tui-boundary` / `eval-phase4-2-cli-tui-signals` or breaks `*AINotConfiguredError` fail-fast | High | Return usable Tier-0 `*ModelManager` (`DeepAgent() == nil`) paired with wrapped `ErrMissingAPIKey` from `NewModelManager`, branch explicitly on `errors.Is(..., agent.ErrMissingAPIKey)` and call `modelMgr.StartupWarnings()` in `cmd/kais-tui/root.go`, and lock with `CO-3`, `CO-9`, `CO-15-root`. |
| Airgap SSRF via cloud metadata hosts (`metadata.google.internal`, `fd00:ec2::254`, IPv4-mapped IPv6) or raw credential-bearing `baseURL` leaking into TUI `statusMsg` on failed `:model` swap | High | Delegate all `pkg/agent` host checks (`isLocalURL`/`airgapCheck`/`SwitchRouter`/`ListModels`) to `http`/`https` + `config.IsAllowedAirgappedHost`, evaluate `fallbackProfile` in `ListModels()`, sanitize URL userinfo/query/fragment in endpoints and errors, and lock with `CO-2`. |
| `:ctx <target>` triggering synchronous `Capabilities(ctx)` hangs offline context switches on unreachable clusters | High | Keep `:ctx <target>` strictly offline (clearing `ServerVersion` in `syncContext()`), refresh `ServerVersion` lazily ONLY after `o.active()` guarded by `(ctxName, epoch)` parity, and lock with `CO-6`. |
| Policy change leaves un-scrubbed zombie `PendingConfirmation` in `viewHistory`, or Help 2-col layout evicts `Overlays` at `96x12` (`views_test.go:648-652`) / clips 51-col bindings at `80x24`, or palette `Up`/`Down` deadlocks history cycling | High | Snapshot `prevPolicyMode` in TUI to scrub pending confirmations without rotating `SessionID` (`CO-8`, `CO-15-tui`), raise Help 2-col threshold to `innerW >= 92` with right col `<= 40` lines (`CO-10`), add explicit `historyIdx` state (`CO-14-cmd`), and preserve `StripNonSGR` + bounded popup height (`CO-14-model`). |
| Concurrent `policy.Gate.EffectiveMode` vs `SetContextMode` races on unsynchronized/nil `ContextOverrides` maps | High | Guard `EffectiveMode` with `g.mu.RLock()`, always clone a non-nil `ContextOverrides` map in `NewGate`, and lock with `PolicyGate` `-race` tests. |
| Kopilot swap leaves stale `LastPayload`/`SessionID` (cross-provider wire-history corruption) or skips closing `newRT`/`oldRT` MCP subprocesses (`ErrMissingAPIKey` path included) | High | Compare `ActiveKopilot()` before/after swap to clear `LastPayload` & `SessionID` (`CO-16`) + scrub/rotate TUI (`CO-15-tui`), close `newRT` on abort, unconditionally chain `modelMgr.Close()` when `modelMgr != nil`, and lock with `CO-5` & `CO-15-root`. |
| Opt-in mouse breaks native selection by default, drops `BlurMsg` drag cancel, or computes stale header hitboxes inside `View()` | High | Set `View.MouseMode` (before `0x0` early return) and `View.ReportFocus` cleanly, derive click rects from pure shared `HeaderLayout`, and lock with `CO-11` & `CO-13`. |
| CI `golangci-lint` (`unused`, `unparam`, `revive` GoDoc rules with `tests: true`, absent from local PATH) flags unused fields/helpers or `t.Setenv` in `t.Parallel()` tests | Medium | Audit GoDoc comments on all new exported symbols, zero unused fields/params/helpers (`_ *testing.T`), zero `t.Setenv` in `t.Parallel()` tests, and cross-platform `GOOS=windows go vet` before verifier pass. |

---

## 5. Proof of Correctness & Harness

- [x] **Zero New Dependencies**: `git diff go.mod go.sum kaiscore/go.mod kaiscore/go.sum` produces empty output.
- [x] **Docs Chain & Code Traceability**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits `0`.
- [x] **Full Verification Loop**: `GOPROXY=off make verify` exits `0` (docs chain, index, directives, feature map, shell/Python syntax, `gofmt`, `go vet`, `golangci-lint` 3-rule `depguard`, Go `-race` tests, zero `TODO:`/`FIXME:`).
- [x] **Cross-Platform Vet**: `(cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./pkg/config ./pkg/engine ./pkg/policy ./pkg/agent ./pkg/orchestrator ./cmd/kais-cli)` and `GOPROXY=off GOOS=windows go vet ./cmd/kais-tui ./internal/tui` exit `0`.
- [x] **AI Evals & Integrity**: `GOPROXY=off make eval` exits `0` (`41/41` checks, dataset SHA-256 lock + 100% mutant catch rate).
- [x] **Control Bands & Binary Budget**: `GOPROXY=off make check-bands && GOPROXY=off make build && GOPROXY=off make build-cli` exits `0` (`bin/kais-cli < 35 MB`).
- [x] **Coverage Target**: `GOPROXY=off make cover` runs cleanly and the emitted `go test -race -coverprofile` stdout reports `coverage: >= 80.0%` on every modified package (`pkg/config`, `pkg/engine`, `pkg/policy`, `pkg/agent`, `pkg/orchestrator`, `cmd/kais-tui`, `internal/tui` — baselines at `51ffd2d`: `87.9%`, `88.0%`, `85.8%`, `84.6%`, `85.5%`, `81.9%`, `87.5%`).

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate, all 16 carry-over items (`CO-1`..`CO-16`) map to 18 unique, per-package named Red tests that must pass before `status: shipped`:

| Finding ID | Review Round | Step | Package & Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `CO-1` | R1 (Spec) | Step 1.2 | `kaiscore/pkg/engine/firewall_test.go :: TestFirewallRejectsOrchestratorImportingAgent` | [x] |
| `CO-2` | R1 (Spec) | Step 2.2 | `kaiscore/pkg/agent/manager_test.go :: TestAgentAirgapBlocksCloudMetadataAndSanitizesEndpointErrors` | [x] |
| `CO-3` | R1 (Spec) | Step 2.2 | `kaiscore/pkg/agent/manager_test.go :: TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` | [x] |
| `CO-4` | R1 (Spec) | Step 2.2 | `kaiscore/pkg/agent/manager_test.go :: TestModelManagerRouterDefaultGeminiEnvKeyAndGracefulStartup` | [x] |
| `CO-5` | R1 (Spec) | Step 2.2 | `kaiscore/pkg/agent/manager_test.go :: TestModelManagerSwitchCloseRaceBusyRefusalAndSameProfileNoOp` | [x] |
| `CO-6` | R1 (Spec) | Step 3.1 | `kaiscore/pkg/orchestrator/orchestrator_test.go :: TestOrchestratorCtxOfflineAndLazyServerVersionCrossContextParity` | [x] |
| `CO-7` | R1 (Spec) | Step 3.1 | `kaiscore/pkg/orchestrator/orchestrator_test.go :: TestOrchestratorModelAndPolicyRejectUnknownFlagsExtraArgsAndNilDeps` | [x] |
| `CO-8` | R1 (Spec) | Step 3.1 | `kaiscore/pkg/orchestrator/orchestrator_test.go :: TestOrchestratorPolicyChangeInvalidatesPendingWithReasonOnlyOnChange` | [x] |
| `CO-9` | R1 (Spec) | Step 3.1 | `kaiscore/pkg/orchestrator/orchestrator_test.go :: TestOrchestratorRefusesModelAndRouterSwapDuringInFlightConfirmPendingAndDegradedAINotConfigured` | [x] |
| `CO-10` | R1 (Spec) | Step 4.2 | `internal/tui/views_test.go :: TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays` | [x] |
| `CO-11` | R1 (Spec) | Step 4.3 | `internal/tui/model_test.go :: TestHeaderWidthBudgetsAndMouseHitRegionsAcrossBreakpoints` | [x] |
| `CO-12` | R1 (Spec) | Step 4.2 | `internal/tui/views_test.go :: TestFormatCanvasPaneTitleNormalizationAndNamespaceOverride` | [x] |
| `CO-13` | R1 (Spec) | Step 4.3 | `internal/tui/model_test.go :: TestSplitResizeClampPresetCycleFramedCornerAndMouseDragCancellation` | [x] |
| `CO-14-cmd` | R1 (Spec) | Step 4.1 | `internal/tui/commands_test.go :: TestCommandPaletteGhostSGRThreeTokenModelArgsAndHistoryState` | [x] |
| `CO-14-model` | R1 (Spec) | Step 4.3 | `internal/tui/model_test.go :: TestModelPalettePopupBoundsHistoryModeAndCrossClusterNamespaceClear` | [x] |
| `CO-15-tui` | R1 (Spec) | Step 4.3 | `internal/tui/model_test.go :: TestModelsAndPolicyPickersScrubPendingRoleDispatchRefreshAndLiveBadgeRecovery` | [x] |
| `CO-15-root` | R1 (Spec) | Step 4.4 | `cmd/kais-tui/root_test.go :: TestModelManagerDegradedKopilotLabelsAndRecoveryToLocalProfile` | [x] |
| `CO-16` | R1 (Plan) | Step 3.1 | `kaiscore/pkg/orchestrator/orchestrator_test.go :: TestOrchestratorKopilotSwapClearsLastPayloadAndSessionIDOnlyOnChange` | [x] |
