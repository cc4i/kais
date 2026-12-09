---
slug: daily-driver-scale-remote-accelerators
kind: plan
status: shipped
shipped: 0a1c43d
parent: docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md
---

# Plan: S2 (Track B / P1.5) — TUI Sub-Model Refactor, Typed `ViewSpec.SubMode`, Scrollable `?` Help, Live CRD Palette & `:dash topo`/`:dash net` Dynamic Unfolding

**Linked Spec**: [`docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md`](../specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md)  
**Author**: @s2-architect  
**Date**: 2026-12-09  
**Status**: Shipped (`0a1c43d`) — Independently Verified (0 Blocker / 0 Important)  

---

## 1. Scope & Strategy

- **Objective**: Implement Approved Spec S2 (Stories 1–6: Bubble Tea v2 sub-model decomposition + pure `LayoutMetrics` + zero-mutation `View()` + Update-managed caches, typed `ViewSpec.SubMode` across all 21 producers eliminating CRD printer-column spoofing and English title sniffing, uncapped scrollable `?` Help overlay, passive zero-network live CRD palette + symlink-confined dynamic `k9s` skin tokens, and `:dash topo`/`:dash net` `e`/`E` unfolding + cursor-following windowing + decoupled viewport scroll) while preserving all 5 `.golangci.yml` `depguard` firewalls, all exported `tui.*` APIs, all `evals/eval-config.json` symbols, and the `< 35 MiB` `CGO_ENABLED=0` `bin/kais-cli` budget.
- **Strategy**: Vertical-slice Behavioral TDD (`Red -> Green -> Refactor -> make verify`) staged across 4 dependency-ordered waves with strictly disjoint file ownership across every parallel worker:
  - **Wave 1 (`Group 1` — Pure-Domain Engine Foundation, Sequential)**: `kaiscore/pkg/engine` (`ViewSubMode`, `ViewSpec.{SubMode,Target,Scope}`, `DiscoveredResource`, `DiscoveredResourceProvider`, `PaletteCache.Resources`, `ResourceDisplayName`, and all 16 `engine` builders).
  - **Wave 2 (`Group 2` — Backend Producers & Discovery, 3 Disjoint Parallel Workers)**:
    - `2A` (`kaiscore/pkg/k8s`): `DiscoveryRegistry` sanitized `<= 512` `DiscoveredResources()`, `DirectReader` exposure, and `InformerReader` compile-time interface assertion.
    - `2B` (`kaiscore/pkg/orchestrator`): passive `cachedResources` snapshot + atomic context-switch wipe + zero-network `CachedPaletteData()`, typed `isContextListView`, and `SubMode` on `:yaml`/`:describe`/`upgrade-check`/`:diagnose`/`confirm`/`undo`/NL fallback.
    - `2C` (`kaiscore/pkg/agent`): `SubMode` on all 3 HITL `ViewDiffConfirmation` constructors (`hitl.go`) + `run_upgrade_check` (`tools.go`).
  - **Wave 3 (`Group 3` — `internal/tui`, 2 Sub-Waves with Zero File Overlap)**:
    - `3A-1` (Parallel Leaf Worker 1): `internal/tui/{theme.go,markdown.go,keymap.go,overlay.go,commands.go}` + `{keymap_test.go,commands_test.go}` (confined `os.OpenRoot` `LoadTheme`, dynamic `Theme.Palette()`, luminance `NewMarkdownCacheForTheme`, `e`/`E` bindings, uncapped scrollable `?` Help, live CRD Stage-1/Stage-2 palette).
    - `3A-2` (Parallel Leaf Worker 2): `internal/tui/{views.go,views_test.go}` (typed `ClassifyDynamicTable`/`FormatPaneTitle`, `CanvasState.{GraphExpanded,GraphShowAllEdges}`, `renderLayeredGraphDiagramWithOptions`, `compactTierCap`, `selectTierWindow`, incident vs `E` all-edge `Wire Flow:`).
    - `3B` (Sequential Integration Worker after `3A-1` & `3A-2` land): `internal/tui/{layout.go,header.go,canvas_model.go,kopilot_model.go,palette_model.go,overlay_model.go,selection_controller.go,model.go,export_test.go,model_test.go}` (single pure `LayoutMetrics`, 5 composed sub-models + prepared/filter caches, zero-mutation `View()`, theme-before-widget init, decoupled `ViewTopologyGraph` viewport scroll vs node cursor, `e`/`E` toggles, 5s live-tick preservation).
  - **Wave 4 (`Group 4` — Docs Finalization, Independent Verification & Full Gate Proof, Sequential)**: Finalize `docs/FEATURE-MAP.md`, `docs/plans/00-ROADMAP.md`, `docs/INDEX.md`, run `make verify && make eval && make check-bands && make build-cli && make build`, and pass independent read-only verifier audit.

- **Zero-Decision Settled Defaults**:
  1. **`ViewSubMode` enum (`kaiscore/pkg/engine/types.go`)**: Exact 23 constants: `ViewSubModeUnspecified ("")`, `ViewSubModeResourceList ("resource-list")`, `ViewSubModeContextList ("context-list")`, `ViewSubModeModelList ("model-list")`, `ViewSubModePolicyList ("policy-list")`, `ViewSubModeSkillList ("skill-list")`, `ViewSubModeSessionList ("session-list")`, `ViewSubModeDetailYAML ("detail-yaml")`, `ViewSubModeDescribe ("describe")`, `ViewSubModeHealth ("health")`, `ViewSubModeUpgradeCheck ("upgrade-check")`, `ViewSubModeAudit ("audit")`, `ViewSubModeFlows ("flows")`, `ViewSubModeDashSRE ("dash-sre")`, `ViewSubModeDashCompute ("dash-compute")`, `ViewSubModeDashTopo ("dash-topo")`, `ViewSubModeDashNet ("dash-net")`, `ViewSubModeBlastRadius ("blast-radius")`, `ViewSubModePerf ("perf")`, `ViewSubModeLogAnomaly ("log-anomaly")`, `ViewSubModeDiffConfirm ("diff-confirm")`, `ViewSubModeDiagnose ("diagnose")`, `ViewSubModeAIResponse ("ai-response")`. `ViewSpec.Validate()` allows `""` (legacy backward compatibility) and rejects any unrecognized non-empty value. `IsLiveDash()` returns `true` iff `s` is one of `DashSRE`, `DashCompute`, `DashTopo`, `DashNet`.
  2. **Legacy `SubMode == ""` fallback rules (CRD spoofing fail-closed)**:
     - `ClassifyDynamicTable(view)` & `orchestrator.isContextListView(view)`: when `view.SubMode != ""`, map `SubMode` exclusively (zero column/title inspection); when `view.SubMode == ""` AND `view.TableMeta != nil && view.TableMeta.GVR.Valid()`, fail closed to `TableSubModeResourceList` / `false`; fallback to legacy column/narrative match ONLY when `view.SubMode == ""` AND `(view.TableMeta == nil || !view.TableMeta.GVR.Valid())`.
     - `isLiveDashView()`: when `view.SubMode != ""`, return `view.SubMode.IsLiveDash()`; when `view.SubMode == ""`, preserve legacy `view.Cockpit != nil && isLiveDashCmd(originCmd)` (`internal/tui/model_test.go:1459,1608,4524`).
     - `isNamespacesTableView()` / `recordViewNamespaces()`: when `view.SubMode != ""` or `(view.TableMeta != nil && view.TableMeta.GVR.Valid())`, check `view.TableMeta != nil && view.TableMeta.GVR == engine.GVRNamespaces` exclusively; when BOTH `view.SubMode == ""` AND `(view.TableMeta == nil || !view.TableMeta.GVR.Valid())`, fall back to `title ∈ {"Namespaces", "NS"}`.
  3. **Live CRD discovery snapshot (`kaiscore/pkg/k8s/discovery.go`, `orchestrator.go`, `commands.go`)**:
     - `MaxDiscoveredPaletteResources = 512`.
     - Skip subresources (`strings.Contains(res.Name, "/")`), skip explicitly non-listable resources (`len(res.Verbs) > 0 && !slices.Contains(res.Verbs, "list")`, preserving minimal empty-`Verbs` test fixtures), validate tokens against `^[a-z0-9][a-z0-9._-]{0,127}$`, sanitize Kind/Group/Singular/ShortNames (strip C0/C1/ANSI), sort deterministically by `(GVR.Resource, GVR.Group)`, and cap at `512`.
     - `DiscoveryRegistry.DiscoveredResources()` reads strictly under `r.mu.RLock()` and NEVER calls `r.disc`.
     - `Orchestrator.refreshServerVersionIfNeeded` snapshots `reader.(engine.DiscoveredResourceProvider).DiscoveredResources()` into `o.cachedResources`; `clearTableStateLocked()` sets `o.cachedResources = nil` on every context switch; `CachedPaletteData()` returns a defensive copy from `o.cachedResources` (falling back to `o.deps.Reader.(engine.DiscoveredResourceProvider)` strictly when `o.deps.ContextManager == nil` for unit tests; NEVER calling `o.active()`).
     - Stage-1 `MatchPalette`: built-in `commandSpecs` verbs/aliases take unconditional precedence; Istio `gw` stays isolated from Gateway API `gtw`; when two CRDs share the same plural or shortName, emit group-qualified `resource.group` for both; Stage-2 suggests `-n`, `-A`, and cached namespaces after `-n ` for `Namespaced == true` discovered CRDs and suppresses `-n`/`-A` for cluster-scoped CRDs.
  4. **Symlink-confined `LoadTheme`, dynamic `Theme.Palette()` & luminance Glamour (`internal/tui/theme.go`, `markdown.go`)**:
     - `LoadTheme(skinsDir)` uses `os.OpenRoot(dir)` + `root.Lstat(name)` rejecting `lst.Mode()&os.ModeSymlink != 0` and `!lst.Mode().IsRegular()` (matching `kaiscore/pkg/agent/skills.go:205-251`), then reads via `root.Open(name)` + `io.LimitReader(f, maxSkinBytes+1)`.
     - Preserve exact 16 exported fields on `Theme` and exact hex output of `DefaultTheme().Palette()` when `t == DefaultTheme()`. For custom skins (`t != DefaultTheme()`), derive `SurfaceBg`, `CardBg`, `SelectedBg`, `SubtleFg`, `MutedFg`, `AccentCyan`, `BadgeBg`, `PrimaryBg` deterministically from `#RRGGBB` / xterm-256 RGB mapping.
     - `Theme.IsLight()` uses sRGB luminance `0.2126*r + 0.7152*g + 0.0722*b > 0.50` on `t.Bg`; `NewMarkdownCacheForTheme(theme)` passes static `"light"` or `"dark"` to `glamour.WithStandardStyle(...)` (never `WithAutoStyle`/`WithEnvironmentConfig`).
     - `NewModel` calls `LoadTheme(opts.K9sSkinsDir)` BEFORE creating `cmdInput`, `filterInput`, `chatInput`, and `mdCache`, styling inputs strictly via `buildTextInputStyles(theme)` and `buildTextAreaStyles(theme)`.
  5. **Uncapped scrollable `?` Help (`internal/tui/keymap.go`, `commands.go`, `overlay.go`)**:
     - Remove `40/40` ceiling in `HelpSections(km)`; include `e` (`expand/collapse topology`) and `E` (`all/selected wire edges`).
     - `RenderHelpCommands(theme, width, maxLines)`: `width < 12` -> `nil`; `maxLines > 0` -> cap at `maxLines`; `maxLines <= 0` -> uncapped full command reference.
     - `RenderHelpOverlayWithVersion`: wide (`innerW >= 92`) merges `max(len(left), len(right))` rows calling `RenderHelpCommands(theme, rightW, 0)`; narrow (`innerW < 92`) stacks uncapped `RenderHelpCommands(theme, innerW, 0)`; `renderOverlayBox` appends scroll progress (`Lines X-Y/Total`) when `MaxScroll > 0`.
  6. **`:dash topo` & `:dash net` unfolding & decoupled viewport scroll (`internal/tui/views.go`, `canvas_model.go`, `model.go`)**:
     - `ActionToggleGraphExpand` (`e`) and `ActionToggleGraphEdges` (`E`/`shift+e`) active strictly on `OverlayNone` + `FocusCanvas` + `ViewTopologyGraph`.
     - Compact tier cap: `opts.Expanded` -> `len(tier.nodes)`; `!opts.Expanded && opts.AvailHeight > 0` -> `clamp((max(opts.AvailHeight-6, 10)-2)/3, 3, 12)`; `!opts.Expanded && opts.AvailHeight <= 0` -> `3`.
     - `selectTierWindow`: always include `selIdx` (when in tier) + unhealthy nodes (`Missing || ZeroEndpoints || isDegradedGraphStatus`) + cursor-centered neighbor fill, sorted back into monotonic slice order, with `"+N more (e:expand)"` / `"+N more · ↑A/↓B (e:expand)"` overflow footer.
     - `Wire Flow:`: `ShowAllEdges == false` filters to edges incident to selected node (broken-first, cap `max(tierCap*2, 8)` or unlimited when expanded; explicit notice when 0 incident edges); `ShowAllEdges == true` renders ALL edges broken-first (zero 6-edge cap).
     - Scroll vs cursor dispatch on `ViewTopologyGraph`: `j`/`k`/`↓`/`↑` step `cursor` + auto-follow `scrollOffset` only when `[selRowTop, selRowBot]` leaves viewport; `PgDn`/`PgUp`/`Ctrl-D`/`Ctrl-U` + Canvas mouse wheel call `adjustCanvasScroll(delta)` directly; `g` sets `scrollOffset=0, cursor=0`; `G` sets `scrollOffset=MaxScroll` directly (reaching `Prioritized Findings:`).
     - 5s live refresh preserves `graphExpanded`, `graphShowAllEdges`, relocates `cursor` by `prevNodeID`, and clamps `scrollOffset`; `ViewHistoryEntry` stores `GraphExpanded` and `GraphShowAllEdges` across `Esc` navigation.
  7. **Pure `View()` & Update-managed caching (`internal/tui/layout.go`, sub-models, `model.go`)**:
     - `syncLayoutAndWidgets()` runs in `NewModel` and at the tail of every mutating `Update()` branch, computing `LayoutMetrics`, calling `SetWidth`/`SetHeight` on `chatInput`/`cmdInput`/`filterInput` ONCE on dimension change, and refreshing prepared caches when cache keys change.
     - `Model.View()` is strictly read-only (zero field writes, zero widget `SetWidth`/`SetHeight`); if a white-box unit test bypasses `Update()` and mutates dimensions directly, `View()` computes a stack-local pure `LayoutMetrics` without mutating `m`.

---

## 2. File Change Map

| Path | Change Type | Owner Group | Purpose / Description |
| :--- | :--- | :--- | :--- |
| `kaiscore/pkg/engine/types.go` | Modify | Group 1 | Add `ViewSubMode` (23 constants), `Valid()`, and `IsLiveDash()` |
| `kaiscore/pkg/engine/contracts.go` | Modify | Group 1 | Add `ViewSpec.{SubMode,Target,Scope}` + validation; add `MaxDiscoveredPaletteResources`, `DiscoveredResource`, `DiscoveredResourceProvider`, `PaletteCache.Resources` |
| `kaiscore/pkg/engine/tables.go` | Modify | Group 1 | Populate `SubMode`/`Scope` in `FormatResourceTableWithOptions` & `FormatAuditTableWithOptions`; export canonical `ResourceDisplayName(gvr)` |
| `kaiscore/pkg/engine/views.go` | Modify | Group 1 | Populate `SubMode`/`Target`/`Scope` across all 14 `Format*View` helpers |
| `kaiscore/pkg/engine/contracts_test.go` | Modify | Group 1 | Unit tests for `ViewSubMode.Valid`/`IsLiveDash`, `ViewSpec.Validate` rejecting unknown sub-modes, `PaletteCache.Resources` |
| `kaiscore/pkg/engine/tables_test.go` | Modify | Group 1 | Unit tests for `ResourceDisplayName` and typed `SubMode`/`Scope` across all `engine` view/table builders |
| `kaiscore/pkg/k8s/discovery.go` | Modify | Group 2A | Record sanitized, sorted, `<= 512` `[]engine.DiscoveredResource` in `ensureLoaded`; add lock-protected zero-network `DiscoveredResources()` |
| `kaiscore/pkg/k8s/direct.go` | Modify | Group 2A | Expose `DiscoveredResources() []engine.DiscoveredResource` delegating to `d.discovery` |
| `kaiscore/pkg/k8s/informer.go` | Modify | Group 2A | Add compile-time assertion `var _ engine.DiscoveredResourceProvider = (*InformerReader)(nil)` (auto-promoted via embedded `*DirectReader`) |
| `kaiscore/pkg/k8s/k8s_test.go` | Modify | Group 2A | Tests for `DiscoveredResources()` zero-network invariant, subresource/non-listable/empty-`Verbs` filtering, ANSI sanitization, `512` cap, Istio `gw` vs `gtw`, `InformerReader` parity |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Group 2B | Snapshot `cachedResources` in `refreshServerVersionIfNeeded`, wipe in `clearTableStateLocked()`, expose in zero-network `CachedPaletteData()`; replace `isContextListTable` with typed `isContextListView`; set `SubMode`/`Target` on `upgrade-check`, `diagnose`, `confirm`, `undo`, NL fallback |
| `kaiscore/pkg/orchestrator/tier0_verbs.go` | Modify | Group 2B | Set `SubMode` (`ViewSubModeDetailYAML`, `ViewSubModeDescribe`) and `Target` on `:yaml` and `:describe` |
| `kaiscore/pkg/orchestrator/orchestrator_test.go` | Modify | Group 2B | Tests for zero-network `CachedPaletteData().Resources`, context-switch wipe, CRD printer-column spoofing blocked in `isContextListView`, and `SubMode` across orchestrator producers |
| `kaiscore/pkg/agent/hitl.go` | Modify | Group 2C | Set `SubMode: engine.ViewSubModeDiffConfirm` and `Target` on all 3 HITL `ViewSpec` constructors |
| `kaiscore/pkg/agent/tools.go` | Modify | Group 2C | Set `SubMode: engine.ViewSubModeUpgradeCheck` in `run_upgrade_check` (`tools.go:749`) |
| `kaiscore/pkg/agent/agent_test.go` | Modify | Group 2C | Assert `SubMode` on HITL `ViewDiffConfirmation` and `run_upgrade_check` views |
| `internal/tui/theme.go` | Modify | Group 3A-1 | Upgrade `LoadTheme` to confined `os.OpenRoot(dir)` + `root.Lstat(name)` rejecting symlinks/non-regular files; add `Theme.IsLight()`, dynamic `Theme.Palette()` (preserving `DefaultTheme().Palette()`), `buildTextInputStyles`, `buildTextAreaStyles` |
| `internal/tui/markdown.go` | Modify | Group 3A-1 | Add `NewMarkdownCacheForTheme(theme)` selecting static `"light"`/`"dark"` Glamour style without violating AST ban on `WithAutoStyle`/`WithEnvironmentConfig` |
| `internal/tui/keymap.go` | Modify | Group 3A-1 | Add `ActionToggleGraphExpand` (`e`) and `ActionToggleGraphEdges` (`E`/`shift+e`); remove `40/40` ceiling in `HelpSections` |
| `internal/tui/overlay.go` | Modify | Group 3A-1 | Uncapped scrollable `?` Help (`max(len(left), len(right))` wide merge + uncapped stacked mode + scroll progress indicator) |
| `internal/tui/commands.go` | Modify | Group 3A-1 | Extend `PaletteCacheData.Resources`; merge live CRDs into Stage-1 (built-in precedence, Istio `gw` vs `gtw`, cross-CRD `resource.group` disambiguation) and Stage-2 (`-n`/`-A` for namespaced CRDs); uncapped `RenderHelpCommands` when `maxLines <= 0` |
| `internal/tui/keymap_test.go` | Modify | Group 3A-1 | Update `HelpSections` assertions for uncapped Help + `e`/`E` keys; add symlink-rejection `LoadTheme` test, light/dark `Theme.Palette()` + `NewMarkdownCacheForTheme` tests, ANSI-256 luminance tests |
| `internal/tui/commands_test.go` | Modify | Group 3A-1 | Update `RenderHelpCommands` assertions (`maxLines <= 0` uncapped vs `maxLines > 0` bounded); add Stage-1/Stage-2 live CRD palette, Istio `gw` vs `gtw`, built-in precedence, collision, and sanitization tests |
| `internal/tui/views.go` | Modify | Group 3A-2 | Typed `ClassifyDynamicTable` (SubMode-first, CRD spoofing closed) & `FormatPaneTitle` via `engine.ResourceDisplayName`; `CanvasState.{GraphExpanded,GraphShowAllEdges}`; `renderLayeredGraphDiagramWithOptions`, `compactTierCap`, `selectTierWindow`, selected-node vs `E` all-edge `Wire Flow:`, returning `(lines, selRowTop, selRowBot)` |
| `internal/tui/views_test.go` | Modify | Group 3A-2 | Add CRD printer-column spoofing & typed `SubMode` tests, uncapped scrollable `?` Help tests (`132x34`, `76x24`, `40x10`, `0x0`), and `:dash topo`/`:dash net` height-aware `selectTierWindow`, `e` expand, `E` all-edge, 0-incident edge, and narrow `< 88`/`< 52` tests |
| `internal/tui/layout.go` | Create | Group 3B | Pure `LayoutMetrics` struct, `computeLayoutMetrics`, and `syncWidgetDims` (zero `View()` mutation) |
| `internal/tui/header.go` | Create | Group 3B | Extracted `HeaderRect`, `HeaderLayoutInfo`, `HeaderLayout`, `buildHeaderSpec`, `buildCompactHeaderSpec` from `model.go` |
| `internal/tui/canvas_model.go` | Create | Group 3B | `CanvasModel` (view/history with `GraphExpanded`/`GraphShowAllEdges`, filter cache, prepared canvas cache, cursor auto-follow, 5s live-tick `prevNodeID` preservation) |
| `internal/tui/kopilot_model.go` | Create | Group 3B | `KopilotModel` (chat entries, streaming state, `chatInput`, prepared transcript cache, `O(viewport)` scroll) |
| `internal/tui/palette_model.go` | Create | Group 3B | `CommandPaletteModel` (`cmdInput`, `filterInput`, `cmdHistory`, `paletteCache` incl. `Resources`, Stage-1/Stage-2 state) |
| `internal/tui/overlay_model.go` | Create | Group 3B | `OverlayModel` (`OverlayKind`, prepared Help/Payload cache, columns editor state, clamped resize scroll) |
| `internal/tui/selection_controller.go` | Create | Group 3B | `SelectionController` (mouse drag, multi-click word/line selection, clipboard lifecycle) |
| `internal/tui/model.go` | Modify | Group 3B | Thin coordinator delegating to sub-models + pure `LayoutMetrics`; load theme before widget/`mdCache` init; eliminate `View()` mutations; preserve `SubMode == ""` fallback on `isLiveDashView`/`isNamespacesTableView`; decouple `ViewTopologyGraph` viewport scroll (`PgDn`/`PgUp`/wheel/`g`/`G`) from `j`/`k` cursor; wire `e`/`E` actions |
| `internal/tui/export_test.go` | Modify | Group 3B | Keep all existing test hooks compiling against composed sub-models + add pure-`View()` / cache-hit inspection hooks if needed |
| `internal/tui/model_test.go` | Modify | Group 3B | Add pure `View()` zero-mutation & `-race` test, 5,000-row filtered cursor/scroll performance test (`< 100 ms`, `0` re-renders on scroll), custom light-skin composer/Markdown test, live CRD palette + context-switch wipe test, `ViewTopologyGraph` `PgDn`/`PgUp`/wheel/`g`/`G` + `e`/`E` + 5s live-tick node-ID/unfold preservation tests, and legacy `SubMode == ""` `isLiveDashView`/`isNamespacesTableView` tests |
| `docs/FEATURE-MAP.md` | Modify | Pre-Flight & Group 4 | Seed Milestone `017 (S2 / P1.5)` preserving reachable SHA `e5f5cb0` on line 3; finalize after Wave 3B |
| `docs/plans/00-ROADMAP.md` | Modify | Pre-Flight & Group 4 | Track Milestone `017 (S2 / P1.5)` `IN_CONSTRUCTION` -> `COMPLETED` |
| `docs/INDEX.md` | Modify | Pre-Flight & Group 4 | Regenerate via `make docs-index` |

*Deleted files*: None (`0` files deleted).

---

## 3. Micro-Stepped Execution Groups

### Pre-Flight Promotion (Before Group 1 Go Code Edits)
- [x] **Step 0**: Promote Spec S2 (`status: approved`), author this Plan S2 (promoted to `status: in-progress`), add Milestone `017` to `docs/plans/00-ROADMAP.md` (`IN_CONSTRUCTION`), seed Milestone `017` in `docs/FEATURE-MAP.md` (keeping reachable commit SHA `e5f5cb0` on line 3), and verify `make docs-index && make audit` exits `0`.

### Execution Group 1 (Wave 1): Pure-Domain Engine Contracts (`kaiscore/pkg/engine`) — Sequential
- [x] **Step 1.1 (Red)**:
  - In `kaiscore/pkg/engine/contracts_test.go`, write failing tests for `ViewSubMode.Valid()`, `ViewSubMode.IsLiveDash()`, `ViewSpec.Validate()` accepting empty `""` and all 23 constants while rejecting `"unknown-injected-mode"`, and `PaletteCache.Resources` JSON round-trip.
  - In `kaiscore/pkg/engine/tables_test.go`, write failing tests for `ResourceDisplayName(gvr)` across core/apps/batch/networking/Gateway API/DPv2/arbitrary CRD GVRs and verify every `Format*View` / `FormatResourceTableWithOptions` / `FormatAuditTableWithOptions` sets its canonical non-empty `SubMode`, `Target`, and `Scope`.
- [x] **Step 1.2 (Green)**:
  - Implement `ViewSubMode` in `types.go`, additive `ViewSpec` / `DiscoveredResource` / `DiscoveredResourceProvider` / `PaletteCache` contracts in `contracts.go`, `ResourceDisplayName` + `SubMode`/`Scope` in `tables.go`, and `SubMode`/`Target`/`Scope` across all 14 builders in `views.go`.
- [x] **Step 1.3 (Refactor & Verify)**:
  - Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/engine/...)` and verify all firewall tests (`firewall_test.go`) pass.

### Execution Group 2 (Wave 2): Backend Discovery & View Producers — 3 Disjoint Parallel Workers

#### Worker 2A: Live CRD Discovery Snapshot (`kaiscore/pkg/k8s`)
- [x] **Step 2A.1 (Red)**: In `kaiscore/pkg/k8s/k8s_test.go`, write failing tests covering `TestDiscoveryRegistryDiscoveredResourcesZeroNetworkAndBounded512` (zero calls to `DiscoverySource` on `DiscoveredResources()`, skips `/` subresources and non-listable explicit `Verbs`, preserves minimal empty-`Verbs` fixtures, strips ANSI/control chars, enforces `<= 512` cap, deterministic sort, preserves Istio `gw` vs Gateway API `gtw`, and asserts `var _ engine.DiscoveredResourceProvider = (*InformerReader)(nil)`).
- [x] **Step 2A.2 (Green)**: Implement `DiscoveredResources()` snapshot in `discovery.go`, delegate in `direct.go`, and add compile-time interface assertion in `informer.go`.
- [x] **Step 2A.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/k8s/...)`.

#### Worker 2B: Orchestrator Zero-Network Palette, Context-Switch Wipe & Typed `SubMode` (`kaiscore/pkg/orchestrator`)
- [x] **Step 2B.1 (Red)**: In `kaiscore/pkg/orchestrator/orchestrator_test.go`, write failing tests for `TestOrchestratorCachedPaletteDataZeroNetworkAndContextSwitchWipe` (asserts `CachedPaletteData()` never invokes `ContextManager.Current()`, returns `DiscoveredResources` after `refreshServerVersionIfNeeded`, wipes `cachedResources` on `:ctx` switch), `TestOrchestratorCRDPrinterColumnsDoNotSpoofContextList`, and typed `SubMode`/`Target` assertions on `:yaml`, `:describe`, `:upgrade-check`, `:diagnose`, `confirm`, `undo`, and NL fallback.
- [x] **Step 2B.2 (Green)**: Implement `cachedResources` passive snapshot/wipe/readback and `isContextListView` + `SubMode` assignments in `orchestrator.go` and `tier0_verbs.go`.
- [x] **Step 2B.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/orchestrator/...)`.

#### Worker 2C: Agent View Producer `SubMode` Parity (`kaiscore/pkg/agent`)
- [x] **Step 2C.1 (Red)**: In `kaiscore/pkg/agent/agent_test.go`, write failing assertions verifying `SubMode == engine.ViewSubModeDiffConfirm` (+ `Target`) on HITL `ViewDiffConfirmation` views and `SubMode == engine.ViewSubModeUpgradeCheck` on `run_upgrade_check`.
- [x] **Step 2C.2 (Green)**: Populate `SubMode` and `Target` in `hitl.go:168,316,706` and `tools.go:749`.
- [x] **Step 2C.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -v ./pkg/agent/...)`.

### Execution Group 3 (Wave 3): `internal/tui` Leaf Upgrades & Sub-Model Decomposition

#### Sub-Wave 3A (2 Disjoint Parallel Workers)

##### Worker 3A-1: Confined `k9s` Skins, Luminance Markdown, Uncapped `?` Help & Live CRD Palette
- [x] **Step 3A-1.1 (Red)**:
  - In `internal/tui/keymap_test.go`: add `TestLoadThemeRejectsEscapingSymlinksViaOpenRoot` (`CO-1` — creates symlink inside `skinsDir` pointing to external file, verifies rejected and falls back to `DefaultTheme()`), `TestThemePaletteDerivesLightAndDarkSurfacesAndPreservesDefault`, `TestThemeIsLightAndNewMarkdownCacheForThemeRespectsASTBan`, `TestResolveKeyGraphExpandAndEdgesIsolatedToCanvas`; update `HelpSections` ceiling assertions to verify uncapped categorized bindings including `e` and `E`.
  - In `internal/tui/commands_test.go`: add `TestMatchPaletteLiveCRDCompletionPrecedenceCollisionAndStage2Flags` (Istio `gw` vs `gtw`, built-in precedence, cross-CRD `resource.group`, ANSI sanitization, Stage-2 `-n`/`-A` namespaced vs cluster-scoped) and `TestRenderHelpCommandsUncappedZeroVsPositiveCap`.
- [x] **Step 3A-1.2 (Green)**: Implement `theme.go`, `markdown.go`, `keymap.go`, `overlay.go`, and `commands.go`.
- [x] **Step 3A-1.3 (Verify)**: Run `go test -race ./internal/tui -run 'TestLoadTheme|TestTheme|TestMarkdown|TestResolveKey|TestHelp|TestMatchPalette|TestCommand|TestRenderHelp'`.

##### Worker 3A-2: Typed `ViewSpec.SubMode` Rendering & `:dash topo`/`:dash net` Unfolding (`views.go`)
- [x] **Step 3A-2.1 (Red)**:
  - In `internal/tui/views_test.go`: add `TestClassifyDynamicTableTrustsSubModeAndBlocksCRDPrinterColumnSpoofing`, `TestFormatPaneTitleUsesSubModeAndResourceDisplayName`, `TestRenderHelpOverlayUncappedScrollableWideNarrowAndDegenerateBounds`, and `TestRenderLayeredGraphDiagramHeightAwareWindowingExpandAndSelectedEdges` (verifying `compactTierCap`, `selectTierWindow` pinning `state.Cursor` + unhealthy nodes in monotonic order, `+N more (e:expand)`, `GraphExpanded=true` showing all nodes, `GraphShowAllEdges=false` showing incident edges broken-first or 0-incident notice, `GraphShowAllEdges=true` showing all >6 edges, and narrow `< 88` / `< 52` safety).
- [x] **Step 3A-2.2 (Green)**: Implement typed `ClassifyDynamicTable`, `FormatPaneTitle`, `CanvasState.{GraphExpanded,GraphShowAllEdges}`, `renderLayeredGraphDiagramWithOptions`, `compactTierCap`, `selectTierWindow`, and selected-node/all `Wire Flow:` filtering in `views.go`.
- [x] **Step 3A-2.3 (Verify)**: Run `go test -race ./internal/tui -run 'TestClassify|TestFormatPaneTitle|TestRenderHelp|TestRenderLayeredGraph|TestRenderTopology|TestRenderDash'`.

#### Sub-Wave 3B (Sequential Integration Worker after 3A-1 & 3A-2 Complete)
- [x] **Step 3B.1 (Red)**:
  - In `internal/tui/model_test.go`: write failing tests for:
    - `TestModelViewIsPureZeroMutationsUnderRace` (snapshots `chatInput.Width()`, `chatInput.Height()`, and `Model` state before/after repeated `View()` calls and pure scroll ticks under `-race`).
    - `TestModel5000RowFilteredCursorAndScrollPerformance` (`5,000` rows, `50` cursor steps `< 100 ms`, filter cache hit verified; Kopilot/Overlay scroll ticks hit prepared caches).
    - `TestModelLoadThemeBeforeWidgetsAppliesCustomLightSkinToComposerAndMarkdown`.
    - `TestModelLegacyUntypedSubModePreservesLiveDashAndNamespacesFixtures` (`CO-2` — explicit verification of `SubMode == ""` fallback on `isLiveDashView` & `isNamespacesTableView` while verifying typed `SubMode`/`TableMeta.GVR` blocks spoofing).
    - `TestModelTopologyViewportScrollDecoupledFromNodeCursor` (`CO-3` — verifies `j`/`k` move node cursor with auto-follow, `PgDn`/`PgUp`/`Ctrl-D`/`Ctrl-U`/mouse-wheel scroll `scrollOffset` directly without moving cursor, `G` lands at `MaxScroll` reaching `Prioritized Findings:`, and `g` resets `scrollOffset=0, cursor=0`; plus `e`/`E` toggles, `ViewHistoryEntry` `Esc` restore, and live-tick preservation of `graphExpanded`/`graphShowAllEdges` and `prevNodeID`).
    - `TestModelSpoofedCRDPrinterColumnsCannotHijackEnterPicker` (Story 2 Scenario 2.2 end-to-end `Enter` safety).
    - `TestModelLiveCRDPaletteHydrationAndContextSwitchWipe`.
- [x] **Step 3B.2 (Green)**:
  - Create `internal/tui/{layout.go,header.go,canvas_model.go,kopilot_model.go,palette_model.go,overlay_model.go,selection_controller.go}` and refactor `internal/tui/model.go` + `export_test.go` to delegate cleanly with zero exported API breakage and zero `View()` mutations.
- [x] **Step 3B.3 (Refactor & Verify)**:
  - Run `go test -race -v ./internal/tui/...` and `make verify`.

### Execution Group 4 (Wave 4): Docs Finalization, Independent Audit & Full Gate Proof
- [x] **Step 4.1**: Finalize `docs/FEATURE-MAP.md` (Sections 3 & 4 reflecting shipped S2 symbols and files), keep Milestone `017` tracked in `docs/plans/00-ROADMAP.md` (`IN_CONSTRUCTION` -> `AUDITED` -> `COMPLETED` on commit), regenerate `docs/INDEX.md` via `make docs-index`.
- [x] **Step 4.2**: Run full verification & binary gates:
  - `make verify`
  - `make eval`
  - `make check-bands`
  - `make build-cli && make build` (confirm `bin/kais-cli` `CGO_ENABLED=0` and `< 35 MiB`)
  - `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`
- [x] **Step 4.3**: Independent read-only verifier review (`.agents/agents/verifier.md`) confirming zero blockers, zero race warnings, zero firewall violations, and all §6 Validation Carry-Over tests passing (`@spec-validator` #51: `0 Blocker, 0 Important, 2 Nit`).

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| **`os.DirFS` symlink escape in `LoadTheme`** | High | Use `os.OpenRoot(dir)` + `root.Lstat(name)` rejecting `os.ModeSymlink` and non-regular files (exact pattern proven in `kaiscore/pkg/agent/skills.go:205-251`) + regression test `CO-1`. |
| **Breaking existing `model_test.go` / `export_test.go` white-box hooks during `model.go` split** | High | Keep sub-models in `package tui`, preserve every exported `tui.*` symbol and `export_test.go` helper, keep `SubMode == ""` fallbacks (`CO-2`), and run full `go test -race ./internal/tui/...` after 3B. |
| **Stale prepared-line cache on theme/width/stream/filter/expand change** | High | Include explicit value-comparable cache keys (`viewPtr`, `rowCount`, `filter`, `width`, `height`, `noWrap`, `cursor` when graph, `graphExpanded`, `graphShowAllEdges`, `entryVersion`, `streamingLen`, `theme`) and verify white-box direct `View()` calls fall back to stack-local pure `LayoutMetrics`. |
| **`ViewTopologyGraph` scroll lock (`PgDn`/wheel/`G` stuck on node cursor)** | High | Explicitly bypass `isGraphNodeSelectMode()` cursor stepping for `ActionPageDown`, `ActionPageUp`, `ActionScrollBottom`, and Canvas mouse wheel (`CO-3`), while `j`/`k` step node cursor with `[selRowTop, selRowBot]` auto-follow. |
| **Breaking `evals/eval-config.json` symbol checks or `depguard` rules** | Medium | Keep `renderLayeredGraphDiagram` and all 26 checked symbols inside `internal/tui/`, keep `k8s.io/*` strictly inside `kaiscore/pkg/k8s`, and gate Wave 4 on `make verify && make eval`. |
| **Cross-cluster CRD leakage or lazy network dial on `:` palette** | High | Snapshot `cachedResources` strictly from already-loaded `DiscoveryRegistry` under `RLock` in `refreshServerVersionIfNeeded`, never call `o.active()` in `CachedPaletteData()`, and nil `cachedResources` inside `clearTableStateLocked()`. |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `make verify` exits code `0` (docs chain, `INDEX.md`, directives, feature map, `gofmt`, `go vet`, `golangci-lint` 5-rule `depguard`, `go test -race ./...`, zero `TODO:`/`FIXME:`).
- [x] **Command**: `make eval` exits code `0` (all eval checks + SHA-256 dataset lock + planted-mutant grader checks).
- [x] **Command**: `make check-bands` exits code `0`.
- [x] **Command**: `make build-cli && make build` exits code `0` with `bin/kais-cli` `CGO_ENABLED=0` and `< 35 MiB` (`30,131,074` bytes / `~28.7 MiB`).
- [x] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits code `0`.

---

## 6. Validation Carry-Over (Confirmed Findings from Spec S2 Review #24 -> Named Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate, every confirmed finding from `@spec-validator` Round 1 (`#24`) maps to a named behavioral test that must pass before `status: shipped`.

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `CO-1` (`LoadTheme` `os.OpenRoot` + `Lstat` symlink confinement) | R1 (#24 #1) | Step 3A-1.1 | `TestLoadThemeRejectsEscapingSymlinksViaOpenRoot` | [x] |
| `CO-2` (Legacy `SubMode == ""` fallback on `isLiveDashView` & `isNamespacesTableView`) | R1 (#24 #2) | Step 3B.1 | `TestModelLegacyUntypedSubModePreservesLiveDashAndNamespacesFixtures` | [x] |
| `CO-3` (`ViewTopologyGraph` decoupled `PgDn`/`PgUp`/wheel/`g`/`G` viewport scroll vs `j`/`k` node cursor) | R1 (#24 #3) | Step 3B.1 | `TestModelTopologyViewportScrollDecoupledFromNodeCursor` | [x] |
| `CO-4` (`InformerReader` auto-promoted `DiscoveredResources()` compile-time check) | R1 (#24 #4) | Step 2A.1 | `TestDiscoveryRegistryDiscoveredResourcesZeroNetworkAndBounded512` | [x] |
