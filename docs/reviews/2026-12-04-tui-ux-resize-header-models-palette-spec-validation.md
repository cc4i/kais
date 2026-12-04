---
slug: tui-ux-resize-header-models-palette
kind: report
status: final
---

# Spec Validation Report: Milestone `005b` — TUI Dynamic Resize, Tidy 3-Row Header, Live Model/Policy Switching & `:` Command Palette

**Target Spec**: [`docs/specs/2026-12-04-tui-ux-resize-header-models-palette-design.md`](../specs/2026-12-04-tui-ux-resize-header-models-palette-design.md)  
**Linked Intent**: [`docs/intent/2026-12-03-tui-ux-resize-header-models-palette-intent.md`](../intent/2026-12-03-tui-ux-resize-header-models-palette-intent.md)  
**Panel**: 3 Independent Read-Only Skeptics (`spec-skeptic-tui`: TUI / Bubble Tea v2 / Layout / Mouse / Header / Palette; `spec-skeptic-sec`: Security / Policy / ModelManager / HITL + MCP Lifecycle; `spec-skeptic-gov`: Codebase Citations / Existing Tests / Evals / Governance / Firewalls)  
**Date**: 2026-12-04  
**Verdict**: **PASSED (3-of-3 unanimous APPROVED on Round 2 <= 3, 0 Blockers, 0 new Importants)**

---

## 1. Round-by-Round Vote Summary

| Round | `spec-skeptic-tui` (TUI/Layout/Palette) | `spec-skeptic-sec` (Security/ModelManager) | `spec-skeptic-gov` (Tests/Evals/Gov) | Blockers Raised | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | REJECTED (2 Blockers, 6 Importants) | REJECTED (3 Blockers, 6 Importants) | REJECTED (2 Blockers, 3 Importants) | 7 deduplicated | Revise spec |
| Round 2 | **APPROVED** (0 Blockers, 0 Importants, 1 Nit) | **APPROVED** (0 Blockers, 0 Importants, 1 Nit) | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **0** | **PASSED (3/3 unanimous)** |

*(Both `spec-skeptic-sec` and `spec-skeptic-tui` flagged the same minor Round 2 Nit — removing the stray `ctx` parameter from `invalidatePending("policy-changed")` at §3.3 — which was fixed on spec promotion.)*

---

## 2. Resolved Blockers Across Rounds 1–2

1. **B1 (`spec-skeptic-gov` — `cmd/kais-tui/` Eval Invariants for `ErrMissingAPIKey` & `StartupWarnings`)**: `eval-phase2-cmd-tui-boundary` and `eval-phase4-2-cli-tui-signals` (`evals/eval-config.json:129-140,289-294`, SHA-256 locked in `evals/manifest.json`) require non-test `cmd/kais-tui/*.go` to contain `ErrMissingAPIKey` and `StartupWarnings`. Updated `agent.NewModelManager(ctx, cfg) (*ModelManager, error)` to return a usable Tier-0 `*ModelManager` paired with wrapped `agent.ErrMissingAPIKey`, and required `cmd/kais-tui/root.go` to branch on `errors.Is(mgrErr, agent.ErrMissingAPIKey)` and read MCP warnings via `modelMgr.StartupWarnings()`.
2. **B2 (`spec-skeptic-gov` — Forward Dated Plan Citation Before Stage 2b)**: Replaced forward dated link in Spec §6 with placeholder `docs/plans/YYYY-MM-DD-tui-ux-resize-header-models-palette-plan.md` during Stage 2a so `check_docs_chain.py` passes cleanly until the Stage 2b plan exists on disk.
3. **B3 (`spec-skeptic-tui` — Scenario 4.1 History-Cycling vs. Popup-Navigation Deadlock)**: Added explicit `historyIdx` state (`-1` inactive): `Up`/`Ctrl-P` from empty input enters history mode and subsequent `Up`/`Ctrl-P` & `Down`/`Ctrl-N` cycle all 50 entries until stepping past newest (clearing input) or any edit/backspace/completion resets `historyIdx = -1`.
4. **B4 (`2/3` overlap: `spec-skeptic-tui` + `spec-skeptic-sec` — TUI `scrubPendingConfirmations()` & `"policy-changed"` Invalidation on `:policy`/`:mode`)**: Required `Orchestrator` to call `invalidatePending("policy-changed")` via `o.deepAgent()` only when effective mode changes, and TUI to snapshot `prevPolicyMode` and call `scrubPendingConfirmations()` across `currentView` and `viewHistory` without rotating `SessionID`.
5. **B5 (`spec-skeptic-sec` — Airgap Cloud-Metadata SSRF Bypass & Raw URL Credential Leakage)**: Contracted `pkg/agent` host checks (`isLocalURL`/`airgapCheck`/`SwitchRouter`/`ListModels`) to require `http`/`https` + `config.IsAllowedAirgappedHost` (evaluating `fallbackProfile` in `ListModels()`), and stripped URL userinfo/query/fragment in both `ModelProfileInfo.Endpoint` AND all `airgapCheck`/`BuildModel`/`Switch*` error messages.
6. **B6 (`spec-skeptic-sec` — `ModelManager.DeepAgent() == nil` Contract & `Orchestrator` Per-Call Snapshotting)**: Contracted `ModelManager.DeepAgent()` to return `nil` whenever no Kopilot `*Runtime` is active (unconfigured, degraded `ErrMissingAPIKey`, or `Close()`d — preserving `*orchestrator.AINotConfiguredError` fail-fast) and required `Orchestrator` to snapshot `da := o.deepAgent()` / `dr := o.decisionRouter()` into locals across `Dispatch`, `Workspace`, `EnrichView`, `handleConfirm`, and HITL/payload helpers.
7. **B7 (`spec-skeptic-sec` — `:ctx <target>` Offline Safety vs. Lazy `ServerVersion` Refresh)**: Kept `:ctx <target>` strictly offline (zero discovery calls in `handleCtx`; clears `ServerVersion` in `syncContext()` and stale values in `Workspace()`); refreshes `ServerVersion` lazily ONLY after `o.active()` on active cluster calls guarded by `(ctxName, epoch)` parity under `o.mu`.

---

## 3. Carry-Over Red Tests for Stage 2b Plan (`Validation Carry-Over`)

Per `docs/REVIEW.md`, all confirmed Importants and high-risk resolved Blocker invariants map to unique per-package Red tests in the Stage 2b Plan:

| Carry-Over ID | Source | Package(s) | Required Behavioral Red Test |
| :--- | :--- | :--- | :--- |
| `CO-1` | `GOV-I3` | `pkg/engine` | `TestFirewallRejectsOrchestratorImportingAgent` (bidirectional `pkg/orchestrator <-> pkg/agent` import firewall in `firewall_test.go`) |
| `CO-2` | `SEC-B1` | `pkg/agent` | `TestAgentAirgapBlocksCloudMetadataAndSanitizesEndpointErrors` (`http`/`https` + `config.IsAllowedAirgappedHost`, `fallbackProfile` in `ListModels()`, zero URL userinfo/query/fragment in `ModelProfileInfo.Endpoint` or `airgapCheck`/`BuildModel`/`Switch*` errors) |
| `CO-3` | `SEC-B2`, `GOV-B1` | `pkg/agent` | `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` (`NewModelManager` returns usable Tier-0 manager + wrapped `ErrMissingAPIKey`, `DeepAgent() == nil`, `ActiveKopilot()` returns `"key missing"`, `StartupWarnings()` surfaces MCP warnings, fatal provider errors fail fast with `nil` manager) |
| `CO-4` | `SEC-I3` | `pkg/agent` | `TestModelManagerRouterDefaultGeminiEnvKeyAndGracefulStartup` (Router resolves default `GEMINI_API_KEY`/`GOOGLE_API_KEY` fallback and degrades gracefully when `system1Profile` lacks a key at startup while enforcing `--airgapped`) |
| `CO-5` | `SEC-I5` | `pkg/agent` | `TestModelManagerSwitchCloseRaceBusyRefusalAndSameProfileNoOp` (`-race`: serialized swaps, busy-stream/`ConfirmPending` refusal, `newRT.Close()` on post-build lock re-check failure, outside-lock `oldRT.InvalidatePending` + `oldRT.Close()` MCP cleanup, same-profile idempotent no-op, post-`Close()` `DeepAgent() == nil`) |
| `CO-6` | `SEC-B3` | `pkg/orchestrator` | `TestOrchestratorCtxOfflineAndLazyServerVersionCrossContextParity` (`:ctx <target>` triggers 0 discovery calls and clears `ServerVersion`; active cluster calls populate `ServerVersion` lazily guarded by `(ctxName, epoch)` parity; `Workspace()` clears stale `ServerVersion` on context drift) |
| `CO-7` | `SEC-I2` | `pkg/orchestrator` | `TestOrchestratorModelAndPolicyRejectUnknownFlagsExtraArgsAndNilDeps` (raw-token routing before `parseCommand` rejects unknown `-flags`, extra args, `:model off`, `:model kopilot`, `:model router`, `:model kopilot off`, and handles nil `ModelManager`/`PolicyGate` without panicking) |
| `CO-8` | `SEC-I1`, `TUI-B2` | `pkg/orchestrator` | `TestOrchestratorPolicyChangeInvalidatesPendingWithReasonOnlyOnChange` (`:policy`/`:mode` calls `invalidatePending("policy-changed")` via `o.deepAgent()` only when effective mode changes; `--readonly` fails closed with `*policy.DeniedError`) |
| `CO-9` | `SEC-I4`, `SEC-B2` | `pkg/orchestrator` | `TestOrchestratorRefusesModelAndRouterSwapDuringInFlightConfirmPendingAndDegradedAINotConfigured` (separate `confirmInFlight` counter blocks `:model`/`:model router` swaps during active `ConfirmPending` without invalidating pending; degraded `DeepAgent() == nil` preserves `*AINotConfiguredError` fail-fast with 0 cluster/S1 calls; `EnrichView` snapshots `dr` cleanly) |
| `CO-10` | `GOV-I1`, `TUI-I1` | `internal/tui` | `TestRenderHelpOverlayTwoColumnNoClipAnd96x12ScrollOverlays` (`width >= 94` / `innerW >= 92` 2-col layout with `leftW >= 52`, right col `<= 40` lines, logo-only at `74..91`, stacked `< 92`, zero clipping of 51-col bindings at `80x24`, `Overlays` + `ctrl+v` visible at `96x44` and `96x12` `scrollOffset=99`, `0x0` safe) |
| `CO-11` | `TUI-I2` | `internal/tui` | `TestHeaderWidthBudgetsAndMouseHitRegionsAcrossBreakpoints` (Col 2 capped `36` at `>=110` keeping 43-char GKE context untruncated at `W=128`; `28` at `96..109`; proportional compact truncation at `W=80`/`W<48`/`H<12`; pure `headerLayout(ws, w, h)` click hit-targets including `Privacy` -> `:policy` and no `Router` at `H<12`; nominal enrichment suppressed) |
| `CO-12` | `TUI-I3` | `internal/tui` | `TestFormatCanvasPaneTitleNormalizationAndNamespaceOverride` (TUI-side title normalization without mutating orchestrator titles; `:po -n payments` -> `Pods (payments)` without double-appending `ws.Namespace`; `CanvasState{Framed: true}` deduplicates in-pane title while `Framed: false` preserves `views_test.go:160-166`) |
| `CO-13` | `TUI-I4` | `internal/tui` | `TestSplitResizeClampPresetCycleFramedCornerAndMouseDragCancellation` (narrow `24..34`-col `─╮` border preservation; `=` preset cycling `62 -> 50 -> 75 -> 62` without deadlock at `width=60`; `drawerOpen=false` & `width<60` safety; `View.MouseMode` before `0x0`; `MouseWheelMsg` ignore; drag cancel on `Button != MouseLeft`/`tea.BlurMsg`/overlay/drawer/resize/`:mouse off`; `:split`/`:mouse` in `FocusChat`) |
| `CO-14-cmd` | `TUI-B1`, `TUI-I5` | `internal/tui` | `TestCommandPaletteGhostSGRThreeTokenModelArgsAndHistoryState` (single `commandSpec` registry, prefix-only ghost text preserving SGR dim via `StripNonSGR`, fuzzy match non-slicing, 3-token `:model ` vs `:model kopilot ` vs `:model router ` filtering, `historyIdx` cycling all 50 entries without popup deadlock) |
| `CO-14-model` | `TUI-B1`, `TUI-I5` | `internal/tui` | `TestModelPalettePopupBoundsHistoryModeAndCrossClusterNamespaceClear` (popup capped to `min(6, availBodyRows)` at `40x10` keeping footer intact; zero network/K8s calls while typing; `onClusterSwitched()` clears `seenNamespaces`; `Tab`/`Right` accept; `Enter` runs exact `cmdInput`; `Esc` keeps `viewHistory`) |
| `CO-15-tui` | `TUI-B2`, `TUI-I6`, `SEC-I1`, `SEC-I6` | `internal/tui` | `TestModelsAndPolicyPickersScrubPendingRoleDispatchRefreshAndLiveBadgeRecovery` (`prevPolicyMode` scrubs `PendingConfirmation` across `currentView`/`viewHistory` without rotating `SessionID`; Kopilot swap rotates `SessionID`, scrubs pending, flips `"○ Tier-0 Only"` -> `"● Ready"`, clears missing-key `startupNotice`; `TableSubModeModelList`/`PolicyList` clear `ActiveResource`, dispatch by row `ROLE` with `pushHistory=false`, keep `originCmd` for `r` refresh) |
| `CO-15-root` | `GOV-I2`, `SEC-I6` | `cmd/kais-tui` | `TestModelManagerDegradedKopilotLabelsAndRecoveryToLocalProfile` (`--mouse` overrides `ui.mouse`; startup `ErrMissingAPIKey` sets `ActiveKopilotModel` `"key missing"` + `StartupNotice`; live `:model kopilot <local>` recovers to active profile and `defer cleanup()` closes active MCP runtime) |

---

## 4. Gate Decision

- **Round 2 Panel Verdicts**: `spec-skeptic-tui` `APPROVED` · `spec-skeptic-sec` `APPROVED` · `spec-skeptic-gov` `APPROVED` (`0` Blockers, `0` new Importants, `1` minor signature Nit fixed on promotion).
- **Next Gate**: Spec promoted to `status: approved`; proceed to Stage 2b Plan authoring (`docs/plans/2026-12-04-tui-ux-resize-header-models-palette-plan.md` at `status: draft`) and 3-skeptic Plan validation.
