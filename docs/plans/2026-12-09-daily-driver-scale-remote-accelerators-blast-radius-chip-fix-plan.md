---
slug: daily-driver-scale-remote-accelerators
kind: plan
status: shipped
shipped: 6b1bbe0
parent: docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md
---

# Plan: Fix `[4] Blast Radius` Chip Routing, Cursor Tracking, Graph-Kind Gating & `:dash topo` Target Resolution

**Linked Spec**: [`docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md`](../specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md)  
**Date**: 2026-12-09  
**Status**: Shipped (`6b1bbe0`, 2026-12-09)

## 1. Root Causes

1. **Invalid chip target syntax (`unknown kind "<namespace>"`)**: `candidateChipsForView` (`kaiscore/pkg/orchestrator/enrich.go`) formats `Blast Radius` as `":dash topo " + ws.ActiveResource.FQN()`. `ResourceRef.FQN()` returns `"<namespace>/<name>"`, omitting the resource kind. `handleDash` forwards that 2-segment string to `resolveTarget`, which parses `<a/b>` as `<kind>/<name>`, calls `reader.ResolveGVR(ctx, "<namespace>")`, and fails on every namespaced resource.
2. **Row-0 cursor staleness on `[3] Deep RCA` and `[4] Blast Radius`**: `EnrichView` runs once on view load and bakes row 0's `FQN()` into both chips. Moving the cursor (`j`/`k`) updates `WorkspaceState.ActiveResource` without updating the baked chip strings.
3. **Ungated `Blast Radius` chip on unsupported kinds and topology views**: `candidateChipsForView` emits `Blast Radius` for any non-empty `ActiveResource`, including kinds unindexed by `graph.Builder` (`events`, `namespaces`, `serviceaccounts`, `roles`, `storageclasses`, `leases`, arbitrary CRDs) and views already rendering `ViewTopologyGraph`.
4. **Leaf/provider resources default to 0-edge top-down traversal**: Resources whose graph edges are exclusively inbound (`nodes`, `secrets`, `configmaps`, `persistentvolumeclaims`, `poddisruptionbudgets`, `deviceclasses`, `resourceslices`, `clusterqueues`, `localqueues`) yield 0 edges under top-down traversal unless `--bottom-up` is used.
5. **`:dash topo <target>` namespace build ordering**: `handleDash` calls `graph.NewBuilder(reader).Build(ctx, ns)` before resolving `targetRef.Namespace`, and drops `cmd.hasNamespace` / `cmd.namespace` when constructing `subCmd`.

## 2. Settled Design Decisions (Zero Open Choices)

- **Graph support allowlist (`kaiscore/pkg/graph/builder.go`)**: Export `SupportsRef(ref engine.ResourceRef) bool` (matching the exact 30 GVRs registered in `Builder.Build`; empty `ref.Group` allowed for core/built-in plural names, non-empty `ref.Group` verified against the indexed group so third-party CRDs with colliding plural names return `false`) and `DefaultBottomUp(ref engine.ResourceRef) bool` (`true` for `nodes`, `secrets`, `configmaps`, `persistentvolumeclaims`, `poddisruptionbudgets`, `deviceclasses`, `resourceslices`, `clusterqueues`, `localqueues`).
- **Live-target chip commands (`kaiscore/pkg/orchestrator/enrich.go`)**:
  - Emit `Blast Radius` only when `ws.ActiveResource != nil && ws.ActiveResource.Name != "" && view.Kind != engine.ViewTopologyGraph && graph.SupportsRef(*ws.ActiveResource)`.
  - Set `Blast Radius` `Command` to `":topo --bottom-up"` when `graph.DefaultBottomUp(*ws.ActiveResource)` is `true`, and `":topo"` otherwise. Both dispatch via `Orchestrator` `case "topo"` using live `Action.Target` (falling back to `ws.ActiveResource`), eliminating row-0 staleness and `<namespace>/<name>` parsing errors.
  - Set `Deep RCA` `Command` to `deepRCASelectedCommand = "Explain issues for selected resource"` (exported as `engine.ChipCommandDeepRCASelected` with `engine.ExpandSelectedTargetCommand`; a live-target command expanded at click time in both `internal/tui/model.go` `handleChip` and `kaiscore/pkg/orchestrator/orchestrator.go` `handleNaturalLanguage` to `"Explain issues for <resource>/<namespace>/<name>"` or `"Explain issues for <resource>/<name>"` using `act.Target` or `ws.ActiveResource`).
- **`:dash topo <target>` fix (`kaiscore/pkg/orchestrator/dash.go`)**: When `len(cmd.extraTargets) > 0`, preserve `cmd.namespace` and `cmd.hasNamespace` on `subCmd`, resolve `targetRef` before calling `graph.NewBuilder(reader).Build(ctx, buildNS)`, and pass `targetRef.Namespace` as `buildNS`.

## 3. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/graph/builder.go` | Modify | Export `SupportsRef(ref engine.ResourceRef) bool` and `DefaultBottomUp(ref engine.ResourceRef) bool` aligned with `Builder.Build`. |
| `kaiscore/pkg/graph/graph_test.go` | Modify | Add table-driven unit tests for `SupportsRef` (supported built-ins, accelerator CRDs, unsupported built-ins like `events`/`namespaces`, colliding-plural third-party CRDs) and `DefaultBottomUp`. |
| `kaiscore/pkg/engine/types.go` | Modify | Add `ChipCommandDeepRCASelected` and `ExpandSelectedTargetCommand(cmd, target)` shared by `orchestrator` and `internal/tui` (both already import `engine`). |
| `kaiscore/pkg/orchestrator/enrich.go` | Modify | Gate `Blast Radius` chip on `view.Kind != engine.ViewTopologyGraph && graph.SupportsRef(*ws.ActiveResource)`; emit `":topo"` / `":topo --bottom-up"` and live-target `Deep RCA` command (`"Explain issues for selected resource"`). |
| `kaiscore/pkg/orchestrator/dash.go` | Modify | Resolve `targetRef` (preserving `-n`/`--namespace`) before `graph.NewBuilder(reader).Build(ctx, targetRef.Namespace)` in `handleDash` `case "topo"`. |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Expand live-target `Deep RCA` chip query in `handleNaturalLanguage` using `act.Target` (updating local `ws.ActiveResource`) or `ws.ActiveResource`. |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Add regression tests for `EnrichView` + `ActionChipClick` on namespaced Pods, leaf Nodes/Secrets (`--bottom-up`), unsupported kinds (`events`, `namespaces`), topology views, live cursor `Deep RCA`, and `:dash topo pods/<name> -n <ns>`. |
| `internal/tui/model.go` | Modify | Expand `"Explain issues for selected resource"` in `handleChip` using `target := m.snapshotActiveResource()` so the Kopilot chat bubble and dispatched query reflect the live cursor row. |
| `internal/tui/model_test.go` | Modify | Add TUI regression tests verifying moving cursor (`j`) before pressing `4` (`Blast Radius`) or `3` (`Deep RCA`) targets the moved row, and unsupported tables omit `Blast Radius`. |
| `docs/FEATURE-MAP.md`, `docs/INDEX.md` | Modify | Update surface map and regenerate index. |

## 4. Execution Groups (TDD: Red -> Green -> Refactor)

- [x] **Group 1 (Red -> Green -> Refactor)**: Add `graph.SupportsRef` and `graph.DefaultBottomUp` with unit tests in `kaiscore/pkg/graph/graph_test.go` and `kaiscore/pkg/graph/builder.go`. Run `make verify`.
- [x] **Group 2 (Red -> Green -> Refactor)**: Update `candidateChipsForView` (`enrich.go`), `handleDash` `case "topo"` (`dash.go`), and live-target `Deep RCA` expansion (`orchestrator.go`) with regression tests in `orchestrator_test.go`. Run `make verify`.
- [x] **Group 3 (Red -> Green -> Refactor)**: Update `handleChip` (`internal/tui/model.go`) for live cursor expansion and add cursor-movement chip dispatch tests in `internal/tui/model_test.go`. Run `make verify`.
- [x] **Group 4 (Proof & Rebuild)**: Update `docs/FEATURE-MAP.md`, run `make format && make docs-index && make verify && make eval && make check-bands && make build && make build-cli`, verify clean `git status`, and stamp plan `shipped` on commit.

## 5. Risks & Mitigations

| Risk | Mitigation |
| :--- | :--- |
| Existing `EnrichView` / `handleDash` tests assert exact chip strings or `:dash topo` overview behavior. | Keep `:dash topo` (no extra target) returning `g.Overview(ns)`, preserve `hasAuditUndoChips` precedence, and verify all 16 Go packages under `make verify` + `make eval`. |
| Custom CRD shares plural name (`workloads`, `pods`) with an indexed graph resource. | `SupportsRef` checks `ref.Group` whenever `ref.Group != ""` and rejects non-matching groups. |
| Filtered table with 0 visible rows (`ActiveResource == nil`) when user presses `4`. | `resolveTarget` returns a clean non-panicking error (`topo requires a non-empty target`) surfaced in the TUI status bar. |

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
