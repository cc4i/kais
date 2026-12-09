---
slug: daily-driver-scale-remote-accelerators
kind: plan
status: in-progress
parent: docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s4-accelerators-design.md
---

# Bugfix Plan: TUI Stderr Isolation, `client-go` Warning/klog Suppression, Non-Deprecated AI GVRs & `Ctrl+L` Redraw

**Linked Spec**: [`docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s4-accelerators-design.md`](../specs/2026-12-09-daily-driver-scale-remote-accelerators-s4-accelerators-design.md)  
**Linked Intent**: [`docs/intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md)  
**Date**: 2026-12-09  
**Status**: `in-progress` (user-approved post-S4 live-cluster bugfix)

---

## 1. Problem Summary & Non-Negotiable Constraints

Running `:dash sre` against a live GKE cluster serving deprecated Kueue `v1beta1` and `ProvisioningRequest` `v1beta1` APIs triggered `k8s.io/client-go/rest/warnings.go:107` writes directly to `os.Stderr`, corrupting Bubble Tea v2's raw alt-screen terminal buffer across subsequent views.

1. Preserve all 5 architectural firewalls (`.golangci.yml`, `kaiscore/pkg/engine/firewall_test.go`, `internal/tui/firewall_test.go`): keep `k8s.io/*` (`klog/v2`, `rest`) strictly inside `kaiscore/pkg/k8s` and `kaiscore/pkg/remote`.
2. Add zero new external Go modules (`k8s.io/klog/v2 v2.140.0` is already linked by `k8s.io/client-go`) and keep static `CGO_ENABLED=0` `bin/kais-cli < 35 MiB` (`36,700,160` bytes).
3. Do not swap `os.Stderr` globally in ways that break interactive `tea.ExecProcess` (`Shift+S` / `Shift+B`) shells; silence `client-go` warning handlers, `klog/v2`, and Go stdlib `log` cleanly with idempotent restoration on exit.

---

## 2. File Change Map

| Action | File | Responsibility |
| :--- | :--- | :--- |
| Modify | `kaiscore/pkg/k8s/client.go`, `kaiscore/go.mod` | Set `rest.NoWarnings{}` on `cfg.WarningHandler` and `cfg.WarningHandlerWithContext`; export `SilenceClientGoLogs()` silencing `klog/v2` (`LogToStderr(false)`, `SetOutput(io.Discard)`, `SetSlogLogger(slog.New(slog.DiscardHandler))`) and default `rest` warning handlers with idempotent `klog.CaptureState().Restore()`. |
| Modify | `kaiscore/pkg/remote/manager.go` | Set `rest.NoWarnings{}` on `cfg.WarningHandler` and `cfg.WarningHandlerWithContext` in `restConfigForContext` and `restConfigForStreaming`. |
| Modify | `kaiscore/pkg/engine/contracts.go` | Export `GVRProvisioningRequestsV1` (`autoscaling.x-k8s.io/v1`). |
| Modify | `kaiscore/pkg/health/analyzers_accel.go`, `kaiscore/pkg/graph/builder.go`, `kaiscore/pkg/orchestrator/router_tier0.go` | Order Kueue `v1beta2` before `v1beta1` and `ProvisioningRequests` `v1` before `v1beta1` / `v1alpha1`. |
| Modify | `internal/tui/keymap.go`, `internal/tui/model.go` | Add global `ActionRedraw` (`ctrl+l`) across all focus modes and overlays, document `r/ctrl+l` inside `HelpSections` without exceeding `54` lines, and dispatch `tea.Batch(tea.ClearScreen, tea.RequestWindowSize)`. |
| Modify | `cmd/kais-tui/root.go` | Call `k8s.SilenceClientGoLogs()` and `silenceStdLog()` around `runTUI` execution with deferred restoration. |
| Create | `kaiscore/pkg/k8s/stderr_isolation_test.go`, `cmd/kais-tui/tui_stderr_regression_test.go` | 3-layer regression suite testing real `client-go` `Warning: 299` headers, `klog`/`utilruntime`/informer 403 stderr silence, and real `tea.NewProgram` `:dash sre` -> `Ctrl+L` -> `:po` -> `q` with `os.Stderr` pipe capture (`0` bytes). |
| Modify | `kaiscore/pkg/remote/remote_test.go`, `kaiscore/pkg/health/analyzers_accel_test.go`, `kaiscore/pkg/graph/accel_graph_test.go`, `internal/tui/keymap_test.go` | Regression tests for `remote.Manager` warning suppression, non-deprecated GVR ordering (`v1 > v1beta2 > v1beta1`), and `Ctrl+L` redraw key matrix. |
| Modify | `docs/FEATURE-MAP.md`, `docs/references/lessons.md`, `docs/INDEX.md` | Document post-mortem, permanent regression guards, and updated surface inventory. |

---

## 3. Execution Checklist (TDD: Red -> Green -> Refactor)

- [x] **Slice 1 (Red -> Green -> Refactor — `pkg/k8s` & `pkg/remote`)**: Reproduce `warnings.go:107` stderr leak via `httptest.Server` `Warning: 299` headers, implement `rest.NoWarnings{}` + `SilenceClientGoLogs()`, and verify `0` bytes on `os.Stderr` across `DirectReader`, `InformerReader`, `klog`, `utilruntime.HandleError`, and `remote.Manager`.
- [x] **Slice 2 (Red -> Green — `pkg/engine`, `pkg/health`, `pkg/graph`, `pkg/orchestrator`)**: Add `GVRProvisioningRequestsV1`, order Kueue `v1beta2 > v1beta1` and `ProvisioningRequests` `v1 > v1beta1 > v1alpha1`, and verify non-deprecated selection + `v1beta1` fallback.
- [x] **Slice 3 (Red -> Green — `internal/tui`)**: Add global `Ctrl+L` (`ActionRedraw`) returning `tea.Batch(tea.ClearScreen, tea.RequestWindowSize)` and verify `HelpSections` fits `132x60` (`MaxScroll == 0`).
- [x] **Slice 4 (Red -> Green — `cmd/kais-tui`)**: Wire `k8s.SilenceClientGoLogs()` + `silenceStdLog()` in `runTUI` and pass end-to-end `TestTUILiveDashSREZeroStderrCorruptionAndNonDeprecatedGVRs` (`0` bytes on `os.Stderr`).
- [ ] **Slice 5 (Ship & Stamp)**: Commit fix cleanly on feature branch, stamp plan shipped and `docs/FEATURE-MAP.md`, and re-verify `make verify && make eval && make check-bands && make build-cli`.

---

## 4. Risks & Rollback

- **Risk**: Silencing `klog` globally could hide diagnostics if not restored in tests. **Mitigation**: `SilenceClientGoLogs()` captures and restores state via `klog.CaptureState().Restore()` inside `sync.Mutex` + `sync.Once`.
- **Rollback**: Single `git revert` of the bugfix commit restores previous behavior cleanly with zero persisted config or schema changes.
