---
slug: release-pipeline-docs-audit-tidy
kind: plan
status: shipped
shipped: 626be0d
parent: docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md
---

# Plan: Clear PR #26 CI Blockers (52 golangci-lint Findings & Informer Initial-List Cap Flake)

**Linked Spec**: [`docs/specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md)  
**Date**: 2026-12-09  
**Status**: Shipped (`626be0d`, 2026-12-09)

## 1. Problems (PR #26, runs `48326276474`, `48326276365`)

1. **`Verify Artifact Chain, Firewall & Go Suite`**: `golangci-lint v2.13.2` (`kaiscore/.golangci.yml`) reports 52 issues accumulated across the branch, invisible locally because `golangci-lint` was not installed (`verify.sh` skips it when absent): `gosec` 21, `staticcheck` 9, `unparam` 7, `revive` 6, `ineffassign` 3, `errorlint` 3, `bodyclose` 2, `unused` 1.
2. **`Verify Review Policies & Harness`**: `TestInformerReaderInitialListCapAbortsAndFallsBack` (`kaiscore/pkg/k8s/scale_s3_test.go`) failed with `highest page requested = 17, want exactly 20`: the 3s `SyncTimeout` expired on the slower CI runner before the 10,000-item cap was reached, so the test measured the timeout path instead of the cap.

## 2. Settled Design

- **Real fixes first** (no behavior change unless noted):
  - `errorlint`: `%v` → `%w` for wrapped errors (`pkg/remote/cloud_tunnel.go`, `pkg/remote/stream_wire.go`).
  - `bodyclose`: close bodies on the redirect/metadata-deny assertions (`pkg/agent/gcp_mcp_test.go`).
  - `ineffassign`: remove dead assignments (`pkg/doctor/doctor.go`, `pkg/engine/accel.go`, `pkg/orchestrator/logs_stream.go`).
  - `staticcheck`: lowercase error strings (ST1005), tagged switches (QF1002/QF1003), inferred types (QF1011).
  - `revive`: `_` for unused params, rename shadowed `min`, outdent `else` after `return`.
  - `unparam`: drop always-nil results / constant params in test fakes and helpers (`formatBytesCompact`, `estimateQuantileMs`, `oaLocalExecCall`, CLI fakes).
  - `unused`: delete `isUnsafeMCPTool`.
  - `gosec` G115 (integer conversions): explicit clamping before conversion (`pkg/engine/accel.go`, `pkg/orchestrator/drill.go`, test rune conversion); G306: `0o600` in tests; G118: derive from the available context in `pkg/remote/portforward.go`.
- **Justified suppressions** only where the finding is intentional, using the repo's existing form `//nolint:gosec // <reason>`:
  - G204 on the allowlisted direct-argv executors (`pkg/agent/local_exec.go`, `pkg/agent/gcp_auth.go` `gcloud` fallback).
  - G304 on validated config paths (`pkg/config/state.go` Lstat-checked `state.yaml`) and test temp files.
  - G101 on env-var *names* / redaction test fixtures (`pkg/config/loader.go`, `pkg/signals/accel_test.go`), and G703/G704/G705 taint findings in `httptest` fixtures.
- **Flake 2**: `TestModel5000RowFilteredCursorAndScrollPerformance` wall-clock budget becomes 400ms only under `-race` (build-tag constant), 100ms otherwise.
- **Flake**: raise the test's `SyncTimeout` from `3s` to `30s` so the cap (not the timeout) ends the initial list; assertions unchanged.
- **Local parity**: lint is installed locally (`golangci-lint v2.13.2` built with `go1.26.11`; run with `GOTOOLCHAIN=go1.26.11` because the host `go1.27.4` export data is unreadable by that release).
- **Root module**: `verify.sh` also lints the root module once `kaiscore` passes, so its 12 findings are fixed too (`internal/tui/{views,canvas_model,theme}.go`: dead assignment, empty block inverted, De Morgan, removed unused `renderLayeredGraphDiagram`/`diffPolicyBanner`, justified `unparam`; `_` for unused test params, removed unused `snapshotDrillCalls`).

## 3. File Change Map

| Path | Change Type | Purpose |
| :--- | :--- | :--- |
| `kaiscore/pkg/agent/gcp_auth.go`, `gcp_mcp_test.go`, `local_exec.go`, `local_exec_test.go`, `mcp.go`, `mcp_filter.go`, `mcp_test.go` | Modify | errorstrings, bodyclose, gosec suppressions with reasons, unparam, unused. |
| `kaiscore/pkg/config/loader.go`, `state.go`, `state_test.go` | Modify | Justified G101/G304 suppressions. |
| `kaiscore/pkg/doctor/doctor.go` | Modify | ineffassign. |
| `kaiscore/pkg/engine/accel.go`, `table_paths.go`, `table_registry.go` | Modify | Safe uint64→int clamp, ineffassign, unparam. |
| `kaiscore/pkg/health/analyzers_accel.go`, `health_test.go` | Modify | Tagged switches, `min` shadowing. |
| `kaiscore/pkg/k8s/cadvisor_stats_test.go`, `dpv2_metrics.go`, `hubble_flows.go`, `scale_s3_test.go` | Modify | Taint suppression in fixture, unparam, outdent, `0o600`, `SyncTimeout` 30s. |
| `kaiscore/pkg/orchestrator/drill.go`, `logs_stream.go`, `s3_ops_test.go` | Modify | int64→int32 clamp, ineffassign, tagged switch. |
| `kaiscore/pkg/policy/policy_test.go` | Modify | G304 test-fixture suppression. |
| `kaiscore/pkg/remote/cloud_tunnel.go`, `portforward.go`, `remote_test.go`, `stream_wire.go` | Modify | `%w`, context propagation, test fixes. |
| `kaiscore/pkg/signals/accel_test.go` | Modify | G101 redaction-fixture suppressions. |
| `kaiscore/cmd/kais-cli/accel_cli_test.go`, `s3_cli_test.go` | Modify | unparam in fakes. |
| `internal/tui/views.go`, `canvas_model.go`, `theme.go`, `s3_tui_test.go`, `accel_tui_test.go`, `cmd/kais-tui/root_test.go` | Modify | Root-module lint findings (see Section 2). |
| `internal/tui/model_test.go`, `internal/tui/race_on_test.go`, `internal/tui/race_off_test.go` | Modify / Create | `TestModel5000RowFilteredCursorAndScrollPerformance` flaked 3x locally under `-race` + parallel load (105-112ms vs 100ms); keep 100ms normally, 400ms under `-race` (build-tag `raceEnabled`); the cache-stat assertion stays the primary guard. |
| `kaiscore/.golangci.yml`, `.golangci.yml` | Modify | `linters.exclusions.rules`: exclude `gosec` G101/G304/G306 in `_test.go` only (fake credentials in redaction fixtures, `t.TempDir` reads, deliberate loose permissions); production code keeps full `gosec`. |
| `kaiscore/pkg/agent/accel_agent_test.go`, `agent_test.go`, `kaiscore/pkg/health/analyzers_accel_test.go`, `kaiscore/pkg/orchestrator/accel_orch_test.go`, `orchestrator_test.go` | Modify | Fixture `//nolint:gosec` reasons added before the test-file exclusion rule landed (kept; harmless). |
| `docs/FEATURE-MAP.md`, `docs/INDEX.md` | Modify | Surface map + index. |

## 4. Execution Groups (TDD: Red -> Green -> Refactor)

- [x] **Group 1 (Red -> Green -> Refactor)**: Red = `cd kaiscore && golangci-lint run` reproduces the 52 findings; Green = fix per Section 2 until `0 issues`; Refactor = keep suppressions minimal with reasons. Run `make verify` (now including lint).
- [x] **Group 2 (Red -> Green -> Refactor)**: Red = run the informer test under CPU contention (`-cpu 1 -count 3`) to show timeout sensitivity; Green = `SyncTimeout: 30s`; Refactor = none. Run `make verify`.
- [x] **Group 3 (Proof & Ship)**: `make verify && make eval`; commit; push; wait for PR #26 CI green; `gh pr merge --merge`; merge the release-please PR.

## 5. Risks & Mitigations

| Risk | Mitigation |
| :--- | :--- |
| Over-suppressing real security findings. | Suppress only the enumerated intentional cases with a written reason; all others fixed in code. |
| Behavior change from `%w` / clamps. | `%w` preserves message text; clamps only affect impossible overflow ranges; full `-race` suite must stay green. |

## 6. Proof Commands

```bash
(cd kaiscore && golangci-lint run)
make verify
make eval
gh pr checks 26
```
