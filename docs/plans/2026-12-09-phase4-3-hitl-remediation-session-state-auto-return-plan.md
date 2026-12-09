---
slug: phase4-3-hitl-remediation
kind: plan
status: shipped
shipped: 08f35e9
parent: docs/specs/2026-12-04-phase4-3-hitl-remediation-design.md
---

# Plan: Restore TUI Session State (Context, Namespace, View, Policy, Kopilot & Router Models) & Auto-Return After HITL Confirmation Outcomes

**Linked Spec**: [`docs/specs/2026-12-04-phase4-3-hitl-remediation-design.md`](../specs/2026-12-04-phase4-3-hitl-remediation-design.md)  
**Date**: 2026-12-09  
**Status**: Shipped (`08f35e9`, 2026-12-09)

## 1. Problems

1. **Session choices lost on restart**: `:policy`, `:ctx`, `:ns` / `SetNamespace`, `:model`, `:router`, and the current view (`Path:` header segment) are held only in memory (`policy.Gate.SetContextMode`, `ContextManager.SwitchContext`, `Orchestrator.SetNamespace`, `ModelManager.SwitchKopilot` / `SwitchRouter`). Restarting `kais` falls back to `kais.yaml` defaults, kubeconfig `current-context`, the default namespace, and `--view :po`.
2. **Outcome screen never returns**: After `y`/`f`/`x` on a confirmation, `handleAIDone` (`internal/tui/kopilot_model.go`) replaces the diff screen with the outcome view (`pushHistory=false`) and stays there until `Esc`. Tier-0 apply failures (`confirmTier0Pending` Go errors) reach only the Kopilot drawer and status bar; the canvas keeps the scrubbed `invalidated` diff screen.

## 2. Settled Design Decisions

### 2.1 Session state store (`kais` TUI only)
- **File**: `<configDir>/state.yaml` (`config.DefaultConfigDir()` / `--config`). `kais.yaml` is never rewritten. Atomic temp-file + rename, dir `0700`, file `0600`, `64 KiB` cap, `Lstat` refusal of symlinks, unknown fields/invalid values dropped with a startup warning. Writes are no-ops when the value is unchanged.
- **Schema**:
  ```yaml
  version: 1
  lastContext: gke_proj_asia-southeast1_cluster
  kopilotProfile: gemini
  routerProfile: off
  contexts:
    gke_proj_asia-southeast1_cluster:
      policy: propose        # observe | propose (auto-safe never stored)
      namespace: chaos-boss  # "" = all namespaces
      view: ":deploy"        # verb only, see allowlist
  ```
- **What is recorded, and where**:

  | Field | Recorded by | Rule |
  | :--- | :--- | :--- |
  | `lastContext` | `Orchestrator.handleCtx` after a successful `SwitchContext` | Session switch only; kubeconfig on disk is untouched. |
  | `contexts[ctx].namespace` | `Orchestrator.SetNamespace` and `:ns <name>` | Keyed by the live context. |
  | `contexts[ctx].view` | `Orchestrator` after a successful Tier-0 dispatch whose view is a resource list (`SubMode == ViewSubModeResourceList`) or a `:dash` cockpit | Store the verb only (`:po`, `:deploy`, `:svc`, `:dash sre`, ...). Never store arguments, filters, or mutating/interactive verbs (`:scale`, `:delete`, `:restart`, `:exec`, `:attach`, `:debug`, `:pf`, `:logs`, `:describe`, `:yaml`, `:drain`, `:cordon`). |
  | `contexts[ctx].policy` | `Orchestrator.handlePolicyCommand` after `SetContextMode` | `observe`/`propose` only. `:policy auto-safe` is session-only and adds the view warning `auto-safe is session-only; restart restores <mode>`. |
  | `kopilotProfile` / `routerProfile` | `Orchestrator` after successful `SwitchKopilot` / `SwitchRouter` | Global (not per context). |
- **Restore precedence at startup (`cmd/kais-tui/root.go`)** — explicit flags always win:
  1. Context: `--context` > `state.lastContext` > kubeconfig `current-context`. If the saved context no longer loads, fall back and add a notice.
  2. Namespace: `-n` > `contexts[ctx].namespace` > default.
  3. View: `--view` (when set) > `contexts[ctx].view` > `:po` (`:ctx` still forced when no context resolves).
  4. Policy: merged into `cfg.Policy.ContextOverrides` before `policy.NewGate`; skipped entirely under `--readonly`. Contexts never chosen keep `policy.defaultMode` (`observe`).
  5. Models: `state.kopilotProfile` / `routerProfile` replace `cfg.AI.System2Profile` / `System1Profile` before `agent.NewModelManager` only if the profile still exists in `kais.yaml` and passes airgap validation; otherwise ignored with a notice.
- **Mid-session**: `:ctx <name>` also restores that context's saved namespace, so returning to a context lands where you left it.
- **Visibility**: `StartupNotice` lists restored values (`Restored: ctx gke_..., ns chaos-boss, view :deploy, policy propose, kopilot gemini`).
- **Opt-out**: new `kais --no-restore` flag ignores `state.yaml` for one run (still records new changes).
- **Out of scope**: `kais-cli` ignores `state.yaml` (scripts stay deterministic); Kopilot conversation resume stays on `--session last`.

### 2.2 Return after confirmation (Option A: timed success, sticky failure)
- **Scope**: a confirmation turn ends with an outcome view (`Kind == ViewDiffConfirmation`, terminal `ConfirmOutcome`, `PendingConfirmation == nil`) and `viewHistory` is non-empty. A follow-up `PendingConfirmation` (multi-step remediation) never auto-returns.
- **Success (`applied`, `rejected`) → timed return**: `3s` countdown (`Options.ConfirmReturnDelay`, set to `tui.DefaultConfirmReturnDelay` by `cmd/kais-tui`; `<= 0` disables the countdown while `Esc`/`Enter` still return). A 1-second `tea.Tick` (`confirmReturnTickMsg{seq}`) updates the status bar: `Applied ✓ · back in 2s · any key to stay · Esc now`. Stale `seq` or a changed `currentView` drops the tick.
- **Failure (`error`, `denied`, `invalidated`, `conflict`) → sticky**: no timer. The outcome stays until the user presses `Esc` or `Enter`. Status bar: `Failed ✗ · Esc/Enter back · ctrl+y copy · i ask Kopilot`. A non-cancel confirm error (for example Tier-0 `ApplyApprovedPatch` failure) builds an outcome view from the current diff view with `ConfirmOutcome = "error"` and the sanitized error prepended to `Warnings`, so the failure is on the canvas without opening the drawer.
- **Pin (success countdown only)**: any key other than `Esc`/`Enter`, any mouse press (selection), or focus change cancels the countdown (`Auto-return cancelled · Esc to go back`).
- **Return**: reuse `handleCanvasEsc()` then `handleRefresh()` when the restored view has an `originCmd`, so the applied change is visible. `Enter` on an outcome view routes to the same return path (it has no other action there).

## 3. File Change Map

| Path | Change Type | Purpose |
| :--- | :--- | :--- |
| `kaiscore/pkg/config/state.go` | Create | `SessionState`, `StateStore` (`Load`, `SetLastContext`, `SetContextPolicy`, `SetContextNamespace`, `SetContextView`, `SetKopilotProfile`, `SetRouterProfile`), atomic save, `ApplyPersistedConfig` (policies for all saved contexts + profiles, before `policy.NewGate`/`agent.NewModelManager`) and `RestoreWorkspace` (namespace/view for the resolved context). |
| `kaiscore/pkg/config/state_test.go` | Create | Round-trip, perms, symlink refusal, size cap, invalid values dropped, unchanged-value no-op, `auto-safe` rejected, merge precedence, `--readonly` policy skip, missing-profile skip. |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | `Dependencies.StateStore *config.StateStore`; record policy/ctx/namespace/model/router; restore namespace on `:ctx`; `auto-safe` warning; save-failure warning. |
| `kaiscore/pkg/orchestrator/tier0_verbs.go` | Modify | Record allowlisted view verbs after successful resource-list / cockpit dispatch. |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Record + restore across two orchestrator instances; view allowlist; `:ctx` namespace restore; nil store is a no-op. |
| `cmd/kais-tui/root.go` | Modify | `--no-restore`; load state; apply precedence for context, namespace, view, policy, models; pass `StateStore` and `ConfirmReturnDelay`; startup notice. |
| `cmd/kais-tui/root_test.go` | Modify | Flag-over-state precedence, stale saved context fallback, `--readonly`, `--no-restore`. |
| `internal/tui/confirm_return.go` | Create | Success countdown arm/disarm, `confirmReturnTickMsg`, sticky-failure hint, shared return-and-refresh. |
| `internal/tui/model.go` | Modify | `Options.ConfirmReturnDelay`; route tick; disarm on key/mouse/focus; `Enter` on outcome view returns. |
| `internal/tui/views.go` | Modify | Render failure outcome `Warnings` (error text) in red on the diff/outcome canvas. |
| `internal/tui/kopilot_model.go` | Modify | Arm countdown on `applied`/`rejected`; sticky hint on failures; canvas `error` outcome on confirm errors. |
| `internal/tui/model_test.go` | Modify | Applied → returns to Pods + refresh after delay; error → canvas error stays (no tick) until `Esc`/`Enter`; key pins countdown; multi-step never arms; `Esc` returns now. |
| `docs/FEATURE-MAP.md`, `docs/INDEX.md` | Modify | Surface map + index. |

## 4. Execution Groups (TDD: Red -> Green -> Refactor)

- [x] **Group 1 (Red -> Green -> Refactor)**: `config/state.go` + tests. Run `make verify`.
- [x] **Group 2 (Red -> Green -> Refactor)**: Orchestrator recording (policy, ctx, namespace, view, models) + `:ctx` namespace restore + tests. Run `make verify`.
- [x] **Group 3 (Red -> Green -> Refactor)**: `cmd/kais-tui/root.go` restore precedence, `--no-restore`, startup notice + tests. Run `make verify`.
- [x] **Group 4 (Red -> Green -> Refactor)**: TUI timed success return + sticky failure (`confirm_return.go`, `kopilot_model.go`, `model.go`) + tests with millisecond delays. Run `make verify`.
- [x] **Group 5 (Proof)**: `make format && make docs-index && make verify && make eval && make check-bands && make build && make build-cli`; commit; stamp `shipped`.

## 5. Risks & Mitigations

| Risk | Mitigation |
| :--- | :--- |
| Restored `propose` elevates a prod context silently. | Header shows mode; startup notice names it; `auto-safe` never stored; `--readonly` ignores policy state; `--no-restore` escape hatch. |
| Restored context points at the wrong cluster. | Explicit `--context` wins; notice names the restored context; kubeconfig on disk untouched. |
| Stale state (deleted context/profile/namespace). | Context and profile validated before use with fallback notice; a missing namespace only yields an empty table and is overwritten on next `:ns`. |
| Two `kais` processes write concurrently. | Atomic rename; last writer wins; file stays valid. |
| Auto-return yanks the screen while reading/copying. | Only short success messages auto-return (`3s`, any key/mouse/focus pins); failures never auto-return. |
| Existing tests assume the outcome view stays or fresh defaults. | `Options.ConfirmReturnDelay` zero disables the countdown and a nil `StateStore` disables recording, so existing tests are unaffected. |

## 6. Proof Commands

```bash
make format
make docs-index
make verify
make eval
make check-bands
make build
make build-cli
python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main
```
