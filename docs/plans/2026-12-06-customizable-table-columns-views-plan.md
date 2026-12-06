---
slug: customizable-table-columns-views
kind: plan
status: shipped
shipped: 6cc87a7
parent: docs/specs/2026-12-06-customizable-table-columns-views-design.md
---

# Plan: Customizable Resource Table Columns, Prebaked Views & User Preferences (Milestone 011)

**Linked Spec**: [`docs/specs/2026-12-06-customizable-table-columns-views-design.md`](../specs/2026-12-06-customizable-table-columns-views-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Shipped  

---

## 1. Scope & Strategy

- **Objective**: Deliver Milestone 011 (`customizable-table-columns-views`) across 5 sequential TDD execution groups implementing the pure-Go 21-view + `:audit` column registry and Secret allowlist (`kaiscore/pkg/engine`), `views.yaml` loader/validator/atomic saver and `k9s` fallback (`kaiscore/pkg/config`), resilient metrics + key-scoped snapshot cache + `:cols`/`:sort`/`:wide` + resource/`audit` command flags + fixed sortable diagnostic views and System 2 scrubbing (`kaiscore/pkg/{k8s,orchestrator,agent}`), headless `kais-cli` resource/`audit` parity (`kaiscore/cmd/kais-cli`), and TUI `OverlayColumns`/`W`/`s`/`:cols`/`:sort` + alignment/threshold coloring within the `40/40` Help ceiling (`internal/tui`, `cmd/kais-tui`).
- **Strategy**: Vertical-slice Test-Driven Development (`Red -> Green -> Refactor & make verify`) preserving zero `.golangci.yml` `depguard` relaxations and a zero-cycle import graph (`kaiscore/pkg/redact` imports `kaiscore/pkg/engine`, so `pkg/engine` remains zero-internal-import pure Go with a `ResourceTableOptions.ScrubCell func(key, val string) string` callback injected by `pkg/orchestrator` and `pkg/agent` on top of `pkg/engine`'s built-in Secret allowlist, `last-applied-configuration` stripping, and sensitive metadata key guard).
- **Group-by-Group Green Verify Strategy**: Groups 1–2 add `FormatResourceTableWithOptions`, `FormatAuditTableWithOptions`, `SortDynamicTableView`, `ViewNeedsMetrics`, and `views.yaml` config persistence while keeping `FormatResourceTable` (legacy 4-kind signature) untouched during Groups 1–2 so `make verify` passes at the end of every single group. Group 3 switches `orchestrator`, `tier0_verbs`, `agent/tools.go`, and `FormatResourceTable` (`AllNamespaces: !IsClusterScopedGVR(gvr) && hasMultipleNamespaces(docs)`) atomically alongside migrating the existing hardcoded column assertions in `tables_test.go`, `orchestrator_test.go`, `agent_test.go`, and `cli_test.go`.
- **Estimated Execution Groups**: 5 sequential groups.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/engine/contracts.go` | Modify | Add `TableColumn.Align`, `ColumnOption`, `SortSpec`, `TableMetadata` (including `ViewKey`), and additive `ViewSpec.TableMeta` |
| `kaiscore/pkg/engine/table_paths.go` | Create | Implement pure-Go dotted + `[N]` path parser/evaluator (`ParseCustomColumnSpec`, `EvalFieldPath`), Secret allowlist (`IsAllowedSecretPath`, `IsBlockedSecretPath`, `isSensitiveMetadataKey`), `last-applied-configuration` stripping, pure-Go quantity parsers (`parseQuantityMilliCPU`, `parseQuantityBytes`), `effectiveCreatedAt`, and compact duration/CPU/MEM formatters |
| `kaiscore/pkg/engine/table_registry.go` | Create | Implement declarative `ColumnDef` registry for all 21 aliased Kubernetes GVRs + generic CRD `status.conditions[type=Ready]` fallback + `:audit`, `ViewNeedsMetrics`, `ResolveTableColumns`, raw typed sorting (`"-"` always last), and row severity rules (Event `Warning`, saturated HPA `REPLICAS >= MAX`) |
| `kaiscore/pkg/engine/tables.go` | Modify | Implement `ResourceTableOptions`, `AuditTableOptions`, `FormatResourceTableWithOptions`, `FormatAuditTableWithOptions`, `SortDynamicTableView`; preserve legacy `FormatResourceTable` during Group 1 and switch `FormatResourceTable` (`AllNamespaces: !IsClusterScopedGVR(gvr) && hasMultipleNamespaces(docs)`) atomically in Group 3 |
| `kaiscore/pkg/engine/views.go` | Modify | Populate non-customizable sortable `TableMeta` (`Customizable: false`, `ViewKey: "health"`, default severity/resource sort) on `FormatHealthView` (shared by `FormatDashSREView`) so `s`/`:sort` works on `:health`, `:upgrade-check`, and `:dash sre` |
| `kaiscore/pkg/engine/table_paths_test.go` | Create | Unit tests covering nil `doc.Raw` Labels/Annotations lookup, OOB/malformed paths, Secret allowlist bypass vectors, `last-applied-configuration` stripping, and `parseQuantity*` zero/partial limits |
| `kaiscore/pkg/engine/table_registry_test.go` | Create | Unit tests covering `FormatResourceTableWithOptions` across all 21 built-in GVRs, generic CRD fallback, `:audit` compact/wide, `-A` vs single-NS, `ViewNeedsMetrics`, `SortDynamicTableView`, and typed raw sorting |
| `kaiscore/pkg/engine/tables_test.go` | Modify | Migrate existing hardcoded column and row assertions (`L98,101-108,139,142-148,163,166-172,193,196-202,213,216,225`) in Group 3 when `FormatResourceTable` switches to Milestone 011 defaults |
| `kaiscore/pkg/config/config.go` | Modify | Add `Config.ConfigDir string` |
| `kaiscore/pkg/config/loader.go` | Modify | Populate `cfg.ConfigDir = cfgDir` in `Load` and export `DefaultConfigDir()` |
| `kaiscore/pkg/config/views.go` | Create | Implement `ViewSetting`, `ViewsConfig`, `LoadViews` (`64 KiB + 1` byte boundary check, single YAML document, `KnownFields(true)` on `kais`, regex `@pattern` skip+warn on `k9s` fallback), `LoadEffectiveViews`, `ValidateViewsConfig` (`@<ns>` stripped before Secret/`*` check, `"audit"` allowed), `SaveViewsAtomic` (`0700` dir, `0600` temp+rename), and `ResolveViewSetting` |
| `kaiscore/pkg/config/views_test.go` | Create | Unit tests for `64 KiB` exact boundary, trailing YAML document rejection, `@namespace` Secret suffix blocking, `"audit"` save key, precedence (`kais@ns > kais > k9s@ns > k9s`), and atomic `0600` save isolation |
| `kaiscore/pkg/k8s/direct.go` | Modify | Decouple `podMetricsGVR` and `nodeMetricsGVR` fetches in `(*DirectReader).Metrics` and push `MetricsRing` whenever either succeeds |
| `kaiscore/pkg/k8s/discovery.go` | Modify | Add `"ep"`, `"endpoint"`, `"endpoints"` -> `GVREndpoints` and expand plural/singular `defaultAliasMap` parity (`replicasets`, `horizontalpodautoscaler`, `horizontalpodautoscalers`, `poddisruptionbudget`, `poddisruptionbudgets`, `persistentvolume`, `persistentvolumes`, `persistentvolumeclaims`, `eps`, `endpointslice`, `customresourcedefinition`, `customresourcedefinitions`) |
| `kaiscore/pkg/k8s/k8s_test.go` | Modify | Add `TestDirectReaderMetricsPodTimeoutOrRBACPreservesNodeMetricsAndRing` and `TestDiscoveryRegistryAliasParityAcrossAll21KindsAndEndpoints` |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Add `ViewsConfig`/`K9sViews`/`ViewsDir` to `Dependencies`, cache `metricsServerKnown`/`metricsServerAvailable` in `refreshServerVersionIfNeeded` even when `ServerVersion == ""`, intercept `:cols`/`:sort`/`:wide` before `parseCommand`, wire `handleAuditList` + `:undo --list` through `FormatAuditTableWithOptions`, cache fixed sortable `:health` / `:upgrade-check` views with distinct `ViewKey`, pass `--wide`/`--sort`/`--cols` flags on Tier-0 resource commands, and clear snapshot cache on context/epoch drift |
| `kaiscore/pkg/orchestrator/dash.go` | Modify | Set `TableMeta.ViewKey = "dash-sre"` on `case "sre":` in `handleDash` and cache the `*engine.ViewSpec` in `tableSnapshots` so `s`/`:sort` sorts `:dash sre` findings cleanly |
| `kaiscore/pkg/orchestrator/views_state.go` | Create | Implement bounded 50-entry `tableSnapshots` LRU keyed by `(ctx, epoch, viewKey, gvr, ns, allNS, isAudit)`, session overrides, concurrent `List` + `1.5s` bounded `Metrics`, lazy metrics fetch on demand, and `:cols` / `:sort` / `:wide` handlers (supporting both customizable tables and `Customizable: false` fixed sortable snapshots via `engine.SortDynamicTableView`) |
| `kaiscore/pkg/orchestrator/tier0_verbs.go` | Modify | Route `:ns` / `:po` listings through the shared resource-list helper with `FormatResourceTableWithOptions` and bounded metrics |
| `kaiscore/pkg/orchestrator/router_tier0.go` | Modify | Extend `parseCommand` (adding `wide`, `hasSort`, `sortSpec`, `hasCols`, `colsSpec` for `--wide`, `--sort`, `--sort=`, `--cols`, `--cols=` with missing-value validation) and extend `parseAuditArgs` (`--wide`, `--sort`, `--cols`) |
| `kaiscore/pkg/orchestrator/views_state_test.go` | Create | Unit tests for demand-driven metrics, `MetricsServer: false` caching with empty `ServerVersion` + `capCountingReader` parity, `Esc`-safe snapshot lookup, `:cols -col`/`:sort`/`:wide`/`:cols save`, `--wide`/`--sort`/`--cols` via `parseCommand`, fixed sortable `:health`/`:upgrade-check`/`:dash sre` `:sort` roundtrip, and `:audit`/`:undo --list` parity |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Migrate hardcoded column expectations (`L377,385,396,1577`) to Milestone 011 defaults |
| `kaiscore/pkg/agent/tools.go` | Modify | Update `list_resources` to use `FormatResourceTableWithOptions` (`AllNamespaces: ns == "" && !engine.IsClusterScopedGVR(gvr)`) with `ScrubCell` and `d.scrubber.ScrubText` over returned `rows` |
| `kaiscore/pkg/agent/agent_test.go` | Modify | Migrate Node column count assertion (`L508`) to 7 columns and add `list_resources` Secret scrubbing regression test |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Update `L374` (`len(askView.Columns)`) in Group 3 when `agent/tools.go` switches to 7 Node columns; in Group 4 add resource subcommand, `-n all`/`-n -`/`-A`, `--wide`/`--sort`/`--cols`, `audit --wide`, and aligned `table`/`md` output tests |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Add `-A`/`--all-namespaces`, normalize `-n all`/`-n -`, register 21 aliased resource subcommands + `get <kind>` via table-driven helper sharing `--wide`/`--sort`/`--cols`, add `--wide`/`--sort`/`--cols` to `auditCmd`, and wire `config.LoadEffectiveViews(cfg)` |
| `kaiscore/cmd/kais-cli/format.go` | Modify | Compute column display widths, pre-pad `Align == "right"` columns right-aligned in `table` output, emit `"---:"` separators for right-aligned columns in `md` output (`L284`), and append header sort indicator ` ▲`/` ▼` in `table`/`md` while leaving `--format json` pure `ViewSpec` JSON |
| `internal/tui/keymap.go` | Modify | Add `OverlayColumns`, `ActionOpenColumns` (`c`), `ActionToggleWide` (`W`/`shift+w`), `ActionCycleSort` (`s`), `resolveColumnsOverlayKey`, and 1 compact `c/W/s` row under `Inspection` (`40/40` `HelpSections` lines) |
| `internal/tui/keymap_test.go` | Modify | Add `TestKeyMapColumnsWideSortAndOverlayMatrix` and assert zero duplicate keys in `FocusCanvas` |
| `internal/tui/commands.go` | Modify | Add `:pvc`, `:pv`, `:eps`, `:netpol`, `:crd` (`CategoryResources`) and `:cols` (`ArgStatic`: `reset`, `save`), `:sort` (`ArgStatic`: `asc`, `desc`) (`CategoryWorkspace`) to `commandSpecs` |
| `internal/tui/commands_test.go` | Modify | Verify Stage-1/Stage-2 completion for new resource subcommands and `:cols`/`:sort` static args while preserving `RenderHelpCommands` line budget |
| `internal/tui/overlay_columns.go` | Create | Implement `OverlayColumns` modal renderer (`[x]`/`[ ]`, `(fixed)`, `(metrics)`, key hints, `Save target: <resolved viewsDir>/views.yaml` defaulting to `~/.config/kais/views.yaml`) and draft list helpers (treating `Space` on `(fixed)` columns as a guarded no-op) |
| `internal/tui/views.go` | Modify | Account for `+2` sort header width in `computeTableLayout`, render `▲`/`▼` header indicators and right-aligned cells, add `rolePercentUsage` / `roleAllowed` / muted `"-"` precedence, add compact numeric column floors, move `"endpointslices"` out of `"Endpoints"` into an `"EndpointSlices"` case (`eps`, `endpointslice`, `endpointslices`) in `normalizeResourceTitleBase`, and add `pvc`/`crd` cases |
| `internal/tui/views_test.go` | Modify | Add `TestRenderDynamicTableSortIndicatorWidthRightAlignAndMutedDash`, `TestRenderHelpOverlayExact40LineCeiling`, and `TestFormatPaneTitleCoversAll21AliasedResources` |
| `internal/tui/model.go` | Modify | Wire `OverlayColumns` (`Space` with `(fixed)` guard, `J`/`K`, `Enter`, `S` atomic apply+save, `R`, `Esc`/`c`/`q`), `ActionOpenColumns`/`ActionToggleWide`/`ActionCycleSort`, and in-place `applyView` preservation (`originCmd`, `originTarget`, `activeFilter`, cursor remapped by `TableRow.ID`) across hotkeys and `dispatchColonCommand` (injecting `--view` / `--gvr` / `--ns` / `--all-ns` / `--audit` scope) |
| `internal/tui/model_test.go` | Modify | Add `TestModelColonColsSortWidePreserveOriginCmdFilterAndCursor`, `Esc` + `W`/`s`/`c` tests, fixed sortable `:health` `s` test, and `OverlayColumns` interactive lifecycle + `(fixed)` guard tests |
| `cmd/kais-tui/root.go` | Modify | Wire `config.LoadEffectiveViews(cfg)` warnings into `StartupNotice` and pass `ViewsConfig`/`K9sViews`/`ViewsDir: cfg.ConfigDir` to `orchestrator.Dependencies` |
| `cmd/kais-tui/root_test.go` | Modify | Add `views.yaml` loading and warning notice test |
| `docs/FEATURE-MAP.md` | Modify | Document Milestone 011 customizable table columns, prebaked views, CLI parity, and `views.yaml` persistence |
| `docs/plans/00-ROADMAP.md` | Modify | Track Milestone 011 from `PLAN_DRAFT` / `IN_CONSTRUCTION` to `COMPLETED` |
| `docs/INDEX.md` | Modify | Regenerate artifact index via `make docs-index` |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Pure-Go Column Registry, Custom Paths & Secret Allowlist (`kaiscore/pkg/engine`)
- [x] **Step 1.1 (Red)**: Add tests in `kaiscore/pkg/engine/table_paths_test.go` (`TestEvalFieldPathNilRawLabelsAnnotationsAndOOBSafety`, `TestParseQuantitiesAndPercentUsageZeroAndPartialLimits`, Secret allowlist/`.data`/`.stringData`/`last-applied-configuration` bypasses) and `kaiscore/pkg/engine/table_registry_test.go` (`FormatResourceTableWithOptions` across all 21 GVRs, generic CRD `Ready` condition fallback, compact/wide `:audit`, `-A` vs single-NS, `ViewNeedsMetrics`, `SortDynamicTableView`, and typed raw sorting with `"-"` always last), leaving `FormatResourceTable` legacy assertions in `tables_test.go` intact for now. Confirm Red build/test failures in `pkg/engine`.
- [x] **Step 1.2 (Green)**: Update `kaiscore/pkg/engine/contracts.go`, create `table_paths.go` and `table_registry.go`, update `tables.go` (`WithOptions` functions + `SortDynamicTableView`, keeping legacy `FormatResourceTable` unchanged until Group 3) and `views.go` (`TableMeta{ViewKey: "health"}` on `FormatHealthView`), ensuring zero non-stdlib imports in `pkg/engine`. Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race ./pkg/engine/...)` passes.
- [x] **Step 1.3 (Refactor & Verify)**: Seed the Milestone 011 entry in `docs/FEATURE-MAP.md` so `check_feature_map.py` (triggered by new files under `kaiscore/pkg/` in `.sdlc/surface.json`) passes across all intermediate groups, then run `GOPROXY=off make verify` across both Go modules and confirm `0 issues.` and all tests green.

### Execution Group 2: `views.yaml` Config Persistence & `k9s` Fallback (`kaiscore/pkg/config`)
- [x] **Step 2.1 (Red)**: Add unit tests in `kaiscore/pkg/config/views_test.go` (`TestLoadViewsExact64KiBBoundaryAndTrailingYAMLDoc`, `TestViewsConfigRejectsSecretPathsWithNamespaceSuffixAndSavesAuditView`, `TestConfigLoadEffectiveViewsAndSaveViewsAtomicRespectsConfigDir`, precedence order `kais@ns > kais > k9s@ns > k9s`, regex `@pattern` skip+warn on `k9s`, and `kais.yaml`/`k9s/views.yaml` immutability on save). Confirm Red failure.
- [x] **Step 2.2 (Green)**: Update `kaiscore/pkg/config/config.go` (`Config.ConfigDir`), `kaiscore/pkg/config/loader.go` (`cfg.ConfigDir = cfgDir`, `DefaultConfigDir()`), and implement `kaiscore/pkg/config/views.go`. Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race ./pkg/config/...)` passes.
- [x] **Step 2.3 (Refactor & Verify)**: Run `GOPROXY=off make verify` across both Go modules and confirm `0 issues.` and all tests green.

### Execution Group 3: K8s Metrics Resilience, Orchestrator Caching/Commands, Agent Scrubbing & Legacy Table Migration
- [x] **Step 3.1 (Red)**: Add `TestDirectReaderMetricsPodTimeoutOrRBACPreservesNodeMetricsAndRing` and `TestDiscoveryRegistryAliasParityAcrossAll21KindsAndEndpoints` in `kaiscore/pkg/k8s/k8s_test.go`; add tests in `kaiscore/pkg/orchestrator/views_state_test.go` (`TestOrchestratorMetricsServerFalseCachedWithEmptyVersionAndCapCountParity`, `TestOrchestratorAuditCompactWideSortAndUndoListParity`, `TestOrchestratorFixedSortableViewsCacheAndSortRoundtrip`, concurrent `1.5s` `Metrics`, lazy metrics fetch, `Esc`-safe snapshot cache, `parseCommand` `--wide`/`--sort`/`--cols`, `:cols -node` pre-`parseCommand` parsing, `:cols save` -> `views.yaml`, `:sort`, `:wide`); add `list_resources` Secret scrubbing test in `kaiscore/pkg/agent/agent_test.go`; and migrate legacy hardcoded column/row expectations in `tables_test.go` (`L98,101-108,139,142-148,163,166-172,193,196-202,213,216,225`), `orchestrator_test.go` (`L377,385,396,1577`), `agent_test.go` (`L508`), and `cli_test.go` (`L374`). Confirm Red failures.
- [x] **Step 3.2 (Green)**: Update `kaiscore/pkg/k8s/{direct.go,discovery.go}`, switch `FormatResourceTable` in `kaiscore/pkg/engine/tables.go`, create `kaiscore/pkg/orchestrator/views_state.go`, update `kaiscore/pkg/orchestrator/{orchestrator.go,dash.go,tier0_verbs.go,router_tier0.go}`, and update `kaiscore/pkg/agent/tools.go`. Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race ./pkg/engine/... ./pkg/k8s/... ./pkg/orchestrator/... ./pkg/agent/... ./cmd/kais-cli/...)` passes.
- [x] **Step 3.3 (Refactor & Verify)**: Run `GOPROXY=off make verify` across both Go modules and confirm `0 issues.` and clean architectural firewalls.

### Execution Group 4: Headless `kais-cli` Resource Subcommands, Flags & Formatter Parity
- [x] **Step 4.1 (Red)**: Expand `kaiscore/cmd/kais-cli/cli_test.go` with `TestCLINSAllAndDashMirrorAllNamespacesColumnVisibility`, `TestCLITableRightAlignmentSortHeaderAndMarkdownAlignment`, resource subcommands (`po`/`no`/`deploy`/`svc`/`ev`/`pvc`/`netpol`/`crd`/`get`), `-A` vs `-n` mutual exclusion, `--wide`/`--sort`/`--cols`, and `audit --wide --sort`. Confirm Red failure.
- [x] **Step 4.2 (Green)**: Update `kaiscore/cmd/kais-cli/root.go` (`-A`, `normalizeCLINamespace`, table-driven resource subcommands + `get`, `auditCmd` flags, `LoadEffectiveViews`) and `kaiscore/cmd/kais-cli/format.go` (`Align == "right"` padding in `table`, `"---:"` in `md`, header sort indicator ` ▲`/` ▼` in `table`/`md`; JSON unchanged). Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race ./cmd/kais-cli/...)` passes.
- [x] **Step 4.3 (Refactor & Verify)**: Run `GOPROXY=off make verify` across both Go modules confirming zero lint issues and zero test regressions.

### Execution Group 5: TUI Controls, Alignment/Threshold Coloring, Docs & Full Proof
- [x] **Step 5.1 (Red)**: Add tests in `internal/tui/keymap_test.go` (`TestKeyMapColumnsWideSortAndOverlayMatrix`), `internal/tui/commands_test.go`, `internal/tui/views_test.go` (`TestRenderDynamicTableSortIndicatorWidthRightAlignAndMutedDash`, `TestRenderHelpOverlayExact40LineCeiling`, `TestFormatPaneTitleCoversAll21AliasedResources`), `internal/tui/model_test.go` (`TestModelColonColsSortWidePreserveOriginCmdFilterAndCursor`, `Esc` pop + `W`/`s`/`c`, fixed sortable `:health` `s` test, `OverlayColumns` `Space` `(fixed)` guard + `J`/`K`/`Enter`/`S`/`R`), and `cmd/kais-tui/root_test.go` (`views.yaml` wiring & warnings). Confirm Red failures.
- [x] **Step 5.2 (Green)**: Update `internal/tui/{keymap.go,commands.go,views.go,model.go}`, create `internal/tui/overlay_columns.go`, and update `cmd/kais-tui/root.go`. Confirm `GOPROXY=off go test -race ./internal/tui/... ./cmd/kais-tui/...` passes.
- [x] **Step 5.3 (Docs, Governance & Full Proof)**: Update `docs/FEATURE-MAP.md` and `docs/plans/00-ROADMAP.md`, regenerate `docs/INDEX.md` (`make docs-index`), run `GOPROXY=off make verify && GOPROXY=off make eval && make check-bands && (cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...) && GOPROXY=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./... && python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`, and confirm `0 issues.` across both Go modules.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Unredacted Secret `.data`/`.stringData` or `last-applied-configuration` leaks via custom columns, `*`, or `list_resources` | Critical | Enforce strict metadata allowlist (`IsAllowedSecretPath`) across `ValidateViewsConfig` (stripping `@<ns>`), `:cols`, runtime `FormatResourceTableWithOptions`, and `agent/tools.go` (`ScrubCell` + `Scrubber.ScrubText`), and strip `last-applied-configuration` unconditionally |
| Import cycle or `depguard` breach between `pkg/engine`, `pkg/redact`, and `pkg/k8s` | High | Keep `pkg/engine` free of `pkg/redact` and `k8s.io/*` imports; inject `ScrubCell` callback from `pkg/orchestrator` and `pkg/agent` while preserving offline `firewall_test.go` |
| Fixed sortable views (`:health`, `:upgrade-check`, `:dash sre`) collide in `tableSnapshots` or lack `dash.go` caching | High | Add `ViewKey` discriminator on `TableMetadata` + `tableSnapshotKey`, cache `:health`, `:upgrade-check`, and `dash sre` in `orchestrator.go`/`dash.go`, and sort `Customizable: false` snapshots via `engine.SortDynamicTableView` |
| Same-`ViewKind` `Esc` history pop in `internal/tui/model.go` desyncs from `Orchestrator` cache | High | Key `tableSnapshots` by `(ctx, epoch, viewKey, gvr, ns, allNS, isAudit)` (bounded 50 entries) and pass target-view flags from `ViewSpec.TableMeta` without adding `PopView` RPCs on `Esc` |
| In-place `:cols`/`:sort`/`:wide` overwrites `m.originCmd` (breaking `r` refresh), clears `/` filter, or shifts cursor row | High | Treat hotkey and manual `:cols`/`:sort`/`:wide` dispatches as in-place table updates preserving `m.originCmd`, `m.originTarget`, `m.activeFilter`, and remapping cursor by `TableRow.ID` |
| `HelpSections` exceeds `OverlayHelp` 40-line budget (`views_test.go:1585`) or sort indicator truncates narrow `"CPU"` header | Medium | Compress `c/W/s` into 1 binding line (`40/40` ceiling enforced by `TestRenderHelpOverlayExact40LineCeiling`) and include `+2` sort indicator width inside `computeTableLayout` |
| Switching `FormatResourceTable` in Group 1 breaks downstream `orchestrator`/`agent`/`cli` tests mid-milestone | Medium | Keep legacy `FormatResourceTable` intact during Groups 1–2 while building `WithOptions`, then switch `FormatResourceTable` and migrate all 4 legacy test files atomically in Group 3 |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `GOPROXY=off make verify` exits code `0` (includes uncapped `golangci-lint` `0 issues.` across both Go modules, `-race` unit/integration tests, `check_docs_chain.py`, `check_feature_map.py`, zero unapproved shortcut markers).
- [x] **Command**: `GOPROXY=off make eval` exits code `0` (`47/47` regression checks, SHA-256 dataset lock verified, `3/3` mutant graders caught).
- [x] **Command**: `make check-bands && (cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...) && GOPROXY=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...` exits code `0`.
- [x] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits code `0`.

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `REVIEW.md` Pre-Implementation Validation Gate. Every confirmed Important from spec and plan validation maps to a named test that must pass before `status: shipped`.

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `views-yaml-64kib-boundary` | R1 (Spec) | Step 2.1 | `TestLoadViewsExact64KiBBoundaryAndTrailingYAMLDoc` | [x] |
| `metrics-empty-ver-and-cap-count` | R1 (Spec) | Step 3.1 | `TestOrchestratorMetricsServerFalseCachedWithEmptyVersionAndCapCountParity` | [x] |
| `direct-metrics-node-resilience` | R1 (Spec) | Step 3.1 | `TestDirectReaderMetricsPodTimeoutOrRBACPreservesNodeMetricsAndRing` | [x] |
| `sort-header-width-and-muted-dash` | R1 (Spec) | Step 5.1 | `TestRenderDynamicTableSortIndicatorWidthRightAlignAndMutedDash` | [x] |
| `keymap-overlay-columns-matrix` | R1 (Spec) | Step 5.1 | `TestKeyMapColumnsWideSortAndOverlayMatrix` | [x] |
| `help-overlay-40-line-ceiling` | R1 (Spec) | Step 5.1 | `TestRenderHelpOverlayExact40LineCeiling` | [x] |
| `config-dir-effective-views-atomic` | R1 (Spec) | Step 2.1 | `TestConfigLoadEffectiveViewsAndSaveViewsAtomicRespectsConfigDir` | [x] |
| `eval-path-nil-raw-and-oob` | R1 (Spec) | Step 1.1 | `TestEvalFieldPathNilRawLabelsAnnotationsAndOOBSafety` | [x] |
| `audit-compact-wide-undo-list` | R1 (Spec) | Step 3.1 | `TestOrchestratorAuditCompactWideSortAndUndoListParity` | [x] |
| `quantities-zero-partial-limits` | R1 (Spec) | Step 1.1 | `TestParseQuantitiesAndPercentUsageZeroAndPartialLimits` | [x] |
| `pane-title-21-aliases` | R1 (Spec) | Step 5.1 | `TestFormatPaneTitleCoversAll21AliasedResources` | [x] |
| `cli-ns-all-and-dash-parity` | R2 (Spec) | Step 4.1 | `TestCLINSAllAndDashMirrorAllNamespacesColumnVisibility` | [x] |
| `views-ns-suffix-secret-and-audit-key` | R2 (Spec) | Step 2.1 | `TestViewsConfigRejectsSecretPathsWithNamespaceSuffixAndSavesAuditView` | [x] |
| `model-colon-cols-sort-wide-inplace` | R2 (Spec) | Step 5.1 | `TestModelColonColsSortWidePreserveOriginCmdFilterAndCursor` | [x] |
| `discovery-21-aliases-and-endpoints` | R1 (Plan) | Step 3.1 | `TestDiscoveryRegistryAliasParityAcrossAll21KindsAndEndpoints` | [x] |
| `fixed-sortable-views-cache-and-sort` | R1 (Plan) | Step 3.1 | `TestOrchestratorFixedSortableViewsCacheAndSortRoundtrip` | [x] |
| `cli-right-align-sort-header-and-md` | R1 (Plan) | Step 4.1 | `TestCLITableRightAlignmentSortHeaderAndMarkdownAlignment` | [x] |
