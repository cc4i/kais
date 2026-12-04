---
slug: tui-ux-resize-header-models-palette
kind: report
status: final
---

# Plan Validation Report: Milestone `005b` — TUI Dynamic Resize, Tidy 3-Row Header, Live Model/Policy Switching & `:` Command Palette

**Target Plan**: [`docs/plans/2026-12-04-tui-ux-resize-header-models-palette-plan.md`](../plans/2026-12-04-tui-ux-resize-header-models-palette-plan.md) (`status: draft`)  
**Linked Spec**: [`docs/specs/2026-12-04-tui-ux-resize-header-models-palette-design.md`](../specs/2026-12-04-tui-ux-resize-header-models-palette-design.md) (`status: approved`)  
**Panel**: 3 Independent Read-Only Skeptics (`p05b-skeptic-seq`: Execution Sequencing, Compile-Order & TDD Atomicity; `p05b-skeptic-gov`: Governance, Firewalls, Evals & Two-Commit Ship; `p05b-skeptic-rigor`: Spec Traceability, Carry-Over Coverage & Risk Matrix)  
**Date**: 2026-12-04  
**Verdict**: **PASSED (3-of-3 unanimous APPROVED on Round 2 <= 3, 0 Blockers, 0 Importants, 0 Nits)**

---

## 1. Round-by-Round Vote Summary

| Round | `p05b-skeptic-seq` (Sequencing/TDD) | `p05b-skeptic-gov` (Governance/Evals) | `p05b-skeptic-rigor` (Traceability/Rigor) | Blockers Raised | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | REJECTED (4 Blockers, 4 Importants) | **APPROVED** (0 Blockers, 0 Importants, 3 Nits) | REJECTED (2 Blockers, 3 Importants) | 4 deduplicated | Revise plan |
| Round 2 | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **APPROVED** (0 Blockers, 0 Importants, 0 Nits) | **0** | **PASSED (3/3 unanimous)** |

---

## 2. Resolved Blockers & Folded Importants Across Rounds 1–2

1. **B1 (`p05b-skeptic-seq` — `check_feature_map.py` Failure at Steps 2.3/3.2/4.5 & `docs-index` Timing)**: Moving Milestone `005b` `docs/FEATURE-MAP.md` creation into Step 2.2 (retaining ancestor SHA `6b7e876`) alongside creating `kaiscore/pkg/agent/manager.go` satisfies `.sdlc/surface.json` continuously from Step 2.3 onward, finalized with the `41 checks` count in Step 5.1. Running `make docs-index` at Step 1.1 keeps `generate_docs_index.py --check` green immediately upon plan promotion.
2. **B2 (`2/3` overlap: `p05b-skeptic-seq` + `p05b-skeptic-rigor` — `CO-2` TDD Ordering Before `manager.go`)**: Added white-box `package agent` Red test `TestAgentAirgapSanitizationAndRuntimeIsBusy` in Step 2.1 scoped to `{decision.go,models.go,runtime.go,hitl.go}`, and moved `CO-2` (`ListModels`/`fallbackProfile`/`Switch*` errors) cleanly into Step 2.2 alongside `manager.go` (extending `CO-5` for `SwitchRouter` busy/`--airgapped` checks and `ModelManagerConfig` runtime field pass-through).
3. **B3 (`2/3` overlap: `p05b-skeptic-seq` + `p05b-skeptic-rigor` — External `package tui_test` Visibility)**: Exported `FormatPaneTitle` in `internal/tui/views.go`, `CommandSpecs`/helpers in `internal/tui/commands.go` (`commands_test.go` in `package tui_test`), and `HeaderLayout` in `internal/tui/model.go` so Steps 4.1–4.3 compile and turn Green atomically.
4. **B4 (`p05b-skeptic-seq` — `DecisionRouter.Route` Key-Fallback Hermeticity vs. `agent_test.go`)**: Left `kaiscore/pkg/agent/decision.go:140-146` key lookup unchanged so `agent_test.go:91-94,1314-1332` remain untouched; `ModelManager` (`manager.go`) resolves Router API keys (including `GEMINI_API_KEY`/`GOOGLE_API_KEY` fallback) and forwards them via `DecisionConfig.APIKey`.
5. **Folded Importants & Nits**:
   - **Step 4.3 Continuous Repo-Green**: Moved the 4 deliberate `cmd/kais-tui/root_test.go:274,400,493,835` header assertion updates into Step 4.3 alongside `internal/tui/model_test.go` so `cmd/kais-tui` stays green without an intermediate break before Step 4.4.
   - **Offline-Safe Diagnostics & Unmodified Files**: Scoped lazy `ServerVersion` `Capabilities()` refresh strictly after active cluster execution succeeds (after `handleDiagnose`'s `da == nil` guard); confirmed `kaiscore/pkg/orchestrator/router_tier0.go` and `internal/tui/stream.go` stay unmodified; required unconditional `modelMgr.Close()` cleanup chaining in `cmd/kais-tui/root.go` whenever `modelMgr != nil` (including `ErrMissingAPIKey` degraded startup).
   - **Added Carry-Over `CO-16` & Hardening Details**: Added `CO-16` (`TestOrchestratorKopilotSwapClearsLastPayloadAndSessionIDOnlyOnChange`) in Step 3.1 + Plan Section 6 (16 carry-over items -> 18 unique Red test rows), added `Model.{prevPolicyMode,prevKopilotProfile,prevKopilotModel}` tracking, added `View.ReportFocus`, added `sanitizeURLForError` fragment stripping + `loader_test.go` test, added `sanitizeEndpointURL` to `eval-phase4b-agent-manager`, added 3 Section 4 risks (`policy.Gate` map race, Kopilot swap/MCP cleanup, mouse/`BlurMsg`/`HeaderLayout`), tightened Section 5 `go.sum` + per-package `coverage: >= 80.0%` stdout checks, and noted CI `golangci-lint`/`revive` GoDoc requirements.

---

## 3. Gate Decision

- **Round 2 Panel Verdicts**: `p05b-skeptic-seq` `APPROVED` · `p05b-skeptic-gov` `APPROVED` · `p05b-skeptic-rigor` `APPROVED` (`0` Blockers, `0` Importants, `0` Nits).
- **Plan Status**: Remains `status: draft` (`docs/plans/2026-12-04-tui-ux-resize-header-models-palette-plan.md`), validated and ready for Stage 3 TDD execution (`status: in-progress` upon authorization).
