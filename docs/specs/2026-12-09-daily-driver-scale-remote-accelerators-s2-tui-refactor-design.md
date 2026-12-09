---
slug: daily-driver-scale-remote-accelerators
kind: spec
status: approved
---

# Spec S2 (Track B / P1.5): TUI Sub-Model Refactor, Typed `ViewSpec.SubMode`, Scrollable `?` Help, Live CRD Palette & `:dash topo`/`:dash net` Dynamic Unfolding

**Linked Intent**: [`docs/intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md)  
**Author**: @s2-architect  
**Date**: 2026-12-09  
**Status**: Approved (2026-12-09)  

---

## 1. Overview & Scope

- **Summary**: Refactor the Bubble Tea v2 terminal UI shell (`internal/tui`) and pure-domain view/discovery contracts (`kaiscore/pkg/engine`, `kaiscore/pkg/k8s`, `kaiscore/pkg/orchestrator`) across five cohesive, backward-compatible pillars so `kais` scales cleanly to daily-driver 5,000-row clusters, custom `k9s` skins, arbitrary server CRDs, and dense production topologies:
  1. **TUI Sub-Model Decomposition, Single Pure `LayoutMetrics` & Pure `View()`**: Decompose the `5,159`-line, `91`-field monolithic `Model` (`internal/tui/model.go:119-226`) into five cohesive composed sub-models (`CanvasModel`, `KopilotModel`, `CommandPaletteModel`, `OverlayModel`, `SelectionController`) plus a dedicated `internal/tui/header.go` module (`model.go:78-99, 3898-4249`). Centralize all pane geometry, header hit-rects, and split calculations in one pure `LayoutMetrics` struct synchronized during `NewModel` and `Update()` (never inside `View()`), eliminate the `renderKopilotInner` `View()` mutation side effects (`m.chatInput.SetWidth`/`SetHeight` at `internal/tui/model.go:4552-4553`), and introduce Update-managed prepared-line and filtered-row caches so pure scroll ticks (`j`/`k`/`PgUp`/`PgDn`/`g`/`G`/mouse wheel) slice cached output in `O(viewport height)` with zero full Markdown, JSON, or table-filter recomputation.
  2. **Typed `ViewSpec.SubMode`, `Target`, `Scope` & Canonical Resource Display Names**: Add an enumerated `engine.ViewSubMode` (plus optional `Target *ResourceRef` and `Scope string`) onto `engine.ViewSpec` (`kaiscore/pkg/engine/types.go`, `kaiscore/pkg/engine/contracts.go:631-680`) populated by all 21 non-test `ViewSpec` producers across `kaiscore/pkg/{engine,orchestrator,agent}`. Eliminate string-header sniffing in `ClassifyDynamicTable` (`internal/tui/views.go:50-106`) and `orchestrator.isContextListTable` (`kaiscore/pkg/orchestrator/orchestrator.go:1381-1388`), English title-prefix switches in `FormatPaneTitle` (`internal/tui/views.go:2187-2376`), `isNamespacesTableView`/`recordViewNamespaces` (`internal/tui/model.go:1309-1321, 1373-1374`), and `isLiveDashView` (`internal/tui/model.go:841-848`), while closing CRD printer-column spoofing. Unify resource title pluralization into `engine.ResourceDisplayName(gvr)`.
  3. **Scrollable Categorized `?` Help Overlay**: Remove the hardcoded `40/40` `HelpSections` line ceiling (`internal/tui/keymap.go:426-463`), the `34`-line right-column truncation in `RenderHelpOverlayWithVersion` (`internal/tui/overlay.go:118-122, 149`), and the `maxLines <= 0` drop in `RenderHelpCommands` (`internal/tui/commands.go:711-801`). Support full uncapped categorized keybindings + `:` command reference (with `max(len(left), len(right))` wide 2-column merge at `innerW >= 92` and stacked layout `< 92`), live scroll position indicator, keyboard/mouse scrolling, and degenerate narrow-terminal (`40×10`, `0×0`) safety.
  4. **Unified Live CRD Palette & Consistent `k9s` Skin Tokens**: Cache bounded, sanitized server-discovered API resources (`[]engine.DiscoveredResource`, max `512`) inside `DiscoveryRegistry` (`kaiscore/pkg/k8s/discovery.go:27-35, 174-288`) and surface them passively through `engine.DiscoveredResourceProvider` -> `Orchestrator.CachedPaletteData()` (populated during `refreshServerVersionIfNeeded`, cleared atomically on context switch, zero network I/O on `:`). Merge discovered CRD plural/short/group-qualified verbs into Stage-1 `:` palette completion and Stage-2 `-n`/`-A` completion while preserving built-in `commandSpecs` precedence and Istio `gw` vs Gateway API `gtw` isolation. Fix `NewModel` (`internal/tui/model.go:267-348`) to call `LoadTheme(opts.K9sSkinsDir)` before constructing `cmdInput`, `filterInput`, `chatInput`, and `mdCache`; make `Theme.Palette()` derive light/dark surfaces dynamically for custom `k9s` skins without altering `Theme`'s 16-field struct or `DefaultTheme().Palette()` hex tokens; and derive Glamour `"light"` vs `"dark"` static style strictly from `#RRGGBB` luminance without violating the AST ban on `WithAutoStyle`/`WithEnvironmentConfig`.
  5. **`:dash topo` & `:dash net` Dynamic Unfolding, Cursor-Following Windowing & Selected-Node Edge Filtering**: Replace the hardcoded 3-node tier cap (`internal/tui/views.go:1300`) and global 6-edge cap (`internal/tui/views.go:1355`) in `renderLayeredGraphDiagram`, unblock `canvasMaxScrollOffset()` (`internal/tui/model.go:1903`), and decouple viewport scrolling from node selection on `ViewTopologyGraph` (`internal/tui/model.go:2422-2429,2669-2700,3625` so `j`/`k`/`↑`/`↓` step node `cursor` with auto-follow while `PgUp`/`PgDn`/`Ctrl-U`/`Ctrl-D`/mouse-wheel/`g`/`G` scroll the canvas viewport). Add `e` (`ActionToggleGraphExpand`) to toggle full dynamic unfolding of all tiers/nodes and `E` (`ActionToggleGraphEdges`) to toggle between selected-node incident `Wire Flow:` edges (broken-first) and all graph edges. In compact mode, compute height-aware column caps from `LayoutMetrics.CanvasInnerH` (`clamp((usableH-2)/3, 3, 12)`) and apply `selectTierWindow` so `state.Cursor` is always rendered alongside unhealthy/missing/zero-endpoint nodes in stable monotonic order with overflow counts (`+N more · e:expand`), and preserve `graphExpanded`, `graphShowAllEdges`, and selected node by ID across 5s live refresh ticks.

- **Target Users**: Kubernetes SREs and platform engineers using `kais` interactively on multi-hundred-pod / multi-CRD clusters, custom terminal themes (`k9s` light and dark skins), and dense L4/L7 service topologies.
- **In Scope**: Track B (P1.5) across `kaiscore/pkg/engine`, `kaiscore/pkg/k8s`, `kaiscore/pkg/orchestrator`, `kaiscore/pkg/agent` (one `SubMode` line in `tools.go` + 3 in `hitl.go`), and `internal/tui`.
- **Out of Scope**:
  - Track A (P0) — already approved and landed under Spec S1.
  - Track C (P1 `InformerReader` production wiring, Aggregated Discovery, live log `-f`, drill-downs, Tier-0 mutations, `kaiscore/pkg/remote` exec/debug/auto-PF) — deferred to Spec S3.
  - Track D (P1.6 Unified GPU & GKE TPU signals) — deferred to Spec S4.
  - Modifying `kais-cli` subcommands or changing existing public `tui.*` function signatures in breaking ways.

### Alternatives Considered

| Alternative | Decision | Rationale |
| :--- | :--- | :--- |
| **Composed Go sub-models inside `internal/tui` sharing one pure `LayoutMetrics` + Update-managed prepared-line caches** | **Chosen** | Preserves every exported `tui.*` symbol and `internal/tui/export_test.go` test hook, avoids Bubble Tea child `tea.Model` message-routing boilerplate and type-assertion churn, guarantees pure zero-mutation `View()`, and cuts scroll-tick complexity from `O(total_lines + markdown/json)` to `O(viewport_height)`. |
| **Split `internal/tui` into separate Go sub-packages (`internal/tui/canvas`, `internal/tui/kopilot`, etc.) with nested `tea.Model` interfaces** | **Rejected** | Forces massive symbol re-exporting, breaks `export_test.go` white-box tests and `evals/eval-config.json` symbol checks in `internal/tui/`, and introduces cross-pane circular dependencies around shared `SelectionController`, `Theme`, and `LayoutMetrics`. |
| **Additive `ViewSpec.SubMode` (`engine.ViewSubMode`) with strict empty-string legacy compatibility** | **Chosen** | Keeps `ViewKind` (`5` canonical rendering kinds) stable for CLI/JSON/ADK consumers, gives every producer an explicit typed discriminator validated by `ViewSpec.Validate()`, and eliminates CRD printer-column spoofing without breaking zero-value legacy test fixtures. |
| **Expand `ViewKind` into 20+ top-level kinds or bury `SubMode` inside `TableMetadata`** | **Rejected** | Expanding `ViewKind` breaks `WorkspaceState.ViewStack`, System-1 `DecisionRouter` choice sets, and CLI renderers; burying `SubMode` inside `TableMetadata` omits non-table views (`perf`, `blast-radius`, `dash-topo`, `dash-net`, `log-anomaly`, `diff-confirm`). |
| **Passive `DiscoveryRegistry` snapshot via `DiscoveredResourceProvider` -> `Orchestrator` memory cache (cleared on `:ctx` switch)** | **Chosen** | Zero network calls on `:` keypress, avoids triggering lazy client construction in `KubeContextManager.Current()`, guarantees zero cross-cluster CRD leakage on context switch, and reuses existing `DiscoveryRegistry.ensureLoaded` data with zero new Kubernetes API calls. |
| **Query `DiscoverySource.ServerPreferredResources()` lazily when user opens `:` palette** | **Rejected** | Violates zero-network `:` latency guarantee, stalls the Bubble Tea `Update` loop on unreachable/air-gapped clusters, and duplicates discovery work already performed by `DiscoveryRegistry`. |
| **Derive `Theme.Palette()` dynamically when `t != DefaultTheme()` while keeping `Theme`'s 16-field struct and `DefaultTheme().Palette()` identical** | **Chosen** | Eliminates hardcoded dark slate slabs on custom light/dark `k9s` skins, preserves exact struct equality in `TestLoadThemeReadOnlyAndFallbacks`, and keeps all default-theme snapshots bit-for-bit identical. |
| **Add extra `SurfaceBg`/`CardBg` fields directly to `Theme` struct or use `glamour.WithAutoStyle()`** | **Rejected** | Expanding `Theme` breaks existing struct-equality tests and is unnecessary since standard `k9s` skin YAMLs do not define `kais`-specific card colors; `glamour.WithAutoStyle()` triggers terminal OSC 11 queries prohibited by the SSH-safety AST ban in `internal/tui/keymap_test.go:414-443`. |
| **`e`/`E` topology unfolding + height-aware `selectTierWindow` prioritizing `state.Cursor` and unhealthy nodes + scrollable `ViewTopologyGraph`** | **Chosen** | Fits naturally on standard `120×36` terminals by default without clipping selected or broken workloads, lets SREs unfold massive 50+ node graphs on demand (`e`), focuses `Wire Flow:` on the selected node's incident edges by default with one-key unfold (`E`), and makes `Prioritized Findings:` reachable on every terminal height. |
| **Raise static tier limit from `3` to `8` and edge limit from `6` to `20`** | **Rejected** | Still hides node #9+ and selected nodes in large namespaces, overflows `24`-row terminals, and still locks scrolling in `canvasMaxScrollOffset()`. |

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Sub-Model Decomposition, Single Pure `LayoutMetrics` & Pure `View()`

**As an** SRE scrolling large resource tables, long Kopilot responses, and 128 KiB SafeProjection payloads  
**I want** deterministic pane geometry, zero `View()` mutation side effects, and `O(viewport height)` cached scroll ticks  
**So that** the TUI remains responsive (`< 100 ms` redraw on 5,000-row tables) and never exhibits layout drift or widget resizing flicker.

#### Scenario 1.1: Happy path — pure `View()` with zero widget mutation and cached `LayoutMetrics`
```gherkin
Given a Bubble Tea v2 Model initialized with NewModel and resized via tea.WindowSizeMsg(140, 42) with Kopilot drawer open
When Model.View() executes repeatedly with unchanged state (and across pure scroll ticks in Canvas, Kopilot, or Overlay)
Then Model.View() performs zero mutations on Model or any sub-model (including zero calls to chatInput.SetWidth, chatInput.SetHeight, cmdInput.SetWidth, or filterInput.SetWidth)
And LayoutMetrics is computed once in Update() on geometry/mode change and reused identically by View(), hit-testing (HeaderLayout, mouse click, drag divider, mouse wheel), and SelectionController
And Kopilot scroll ticks (chatScrollBack changes), Canvas scroll ticks (scrollOffset changes), and Overlay scroll ticks (overlayScroll changes) slice cached prepared lines in O(viewport height) without re-running Glamour Markdown rendering, json.Indent formatting, or FilterTableRows
```

#### Scenario 1.2: Security & concurrency — read-only `View()` under `-race` and untrusted input sizing
```gherkin
Given a Model holding cluster rows and Kopilot messages containing raw ANSI OSC sequences, C0 control bytes, and multi-byte UTF-8 runes
When concurrent test readers or repeated Bubble Tea renders invoke Model.View() and HeaderLayout() under `go test -race`
Then zero data races occur and zero raw non-SGR escape sequences appear in rendered output
And every rendered line width is strictly <= LayoutMetrics.Width with total line count <= LayoutMetrics.Height
```

#### Scenario 1.3: Boundary — 5,000-row table filter caching & degenerate terminal dimensions
```gherkin
Given a DynamicTableView containing 5,000 Pod rows with active filter "payments"
When the user presses j/k 50 consecutive times to step the cursor down the filtered list
Then FilterTableRows executes at most once for the unchanged (view, activeFilter) pair and 50 cursor steps complete well within 100 ms total
And when tea.WindowSizeMsg arrives with degenerate dimensions (0x0, 20x6, 40x10, 60x18), LayoutMetrics clamps all inner widths and heights safely (>= 0) without panicking or producing negative slice bounds
```

#### Scenario 1.4: Fallback — direct white-box `View()` call without prior `WindowSizeMsg`
```gherkin
Given a Model constructed via NewModel where a white-box test modifies dimensions or state and invokes Model.View() directly without dispatching a tea.WindowSizeMsg
When Model.View() executes
Then View() computes a stack-local pure LayoutMetrics snapshot without writing back to Model fields or mutating input widgets
And renders a bounded, non-panicking frame matching the active theme and state
```

---

### Story 2: Typed `ViewSpec.SubMode`, `Target`, `Scope` & Canonical Resource Display Names

**As an** SRE browsing custom CRDs and built-in views (`:ctx`, `:models`, `:policy`, `:skills`, `:sessions`, `:dash *`, `:describe`, `:yaml`, `:upgrade-check`)  
**I want** view interaction routing and pane titles driven by typed `ViewSpec.SubMode` metadata rather than column-header or English-title string sniffing  
**So that** user CRDs can never spoof privileged switchers and pane headers stay consistent across all 21 view producers.

#### Scenario 2.1: Happy path — all producers emit typed `SubMode` and `ClassifyDynamicTable` / `FormatPaneTitle` consume it
```gherkin
Given any of the 21 non-test ViewSpec producers across kaiscore/pkg/engine, kaiscore/pkg/orchestrator, and kaiscore/pkg/agent
When the producer builds a ViewSpec (for example FormatResourceTableWithOptions, FormatContextsView, FormatModelsView, FormatPolicyView, FormatSkillsView, FormatSessionsView, FormatHealthView, FormatAuditTableWithOptions, FormatFlowsView, FormatDashSREViewWithOptions, FormatDashComputeView, FormatDashTopoView, FormatDashNetViewWithSignals, FormatPerfView, FormatGraphView, FormatLogAnomalyView, handleDescribe, handleYAML, handleUpgradeCheck, run_upgrade_check, handleDiagnose, or HITL ViewDiffConfirmation)
Then ViewSpec.SubMode is populated with its canonical non-empty engine.ViewSubMode constant and ViewSpec.Validate() returns nil
And ClassifyDynamicTable(view) maps ViewSpec.SubMode directly to its TableSubMode without inspecting view.Columns or view.Title
And FormatPaneTitle(view, ...) derives its concise header badge from ViewSpec.SubMode, ViewSpec.TableMeta.GVR (via engine.ResourceDisplayName), ViewSpec.Target, and ViewSpec.Scope rather than English title prefixes
And when ViewSpec.SubMode != "" (or TableMeta.GVR.Valid()), isNamespacesTableView / recordViewNamespaces and isLiveDashView trust TableMeta.GVR == engine.GVRNamespaces and ViewSpec.SubMode.IsLiveDash() exclusively without title or originCmd string matching
```

#### Scenario 2.2: Security — CRD printer-column spoofing cannot hijack interactive pickers
```gherkin
Given a Kubernetes CustomResourceDefinition whose additionalPrinterColumns expose exact column names ["ACTIVE", "CONTEXT", "CLUSTER", "POLICY"] or ["ACTIVE", "MODE", "ACCESS", "DESCRIPTION"] or ["ACTIVE", "PROFILE", "ROLE", "PROVIDER", "MODEL", "STATUS"] or ["ACTIVE", "SESSION", "EVENTS", "UPDATED", "PREVIEW"]
When FormatResourceTableWithOptions renders a list of those custom resources (setting SubMode=ViewSubModeResourceList and TableMeta.GVR to the CRD's GVR)
Then ClassifyDynamicTable(view) returns TableSubModeResourceList (never ContextList, PolicyList, ModelList, or SessionList)
And orchestrator.isContextListView(view) returns false
And pressing Enter on a row NEVER dispatches :ctx, :policy, :model, or :session against attacker-controlled CRD cell values
```

#### Scenario 2.3: Malformed input — unknown non-empty `ViewSpec.SubMode` rejected by `Validate()`
```gherkin
Given a ViewSpec constructed with Kind=ViewDynamicTable, Title="Test", Tier=TierLocalFast, and SubMode="unknown-injected-mode"
When ViewSpec.Validate() is called
Then Validate() returns a non-nil error naming the invalid sub-mode
And if a malformed unvalidated ViewSpec reaches ClassifyDynamicTable, it fails closed to TableSubModeResourceList
```

#### Scenario 2.4: Backward-compatibility fallback — legacy untyped `ViewSpec` (`SubMode == ""`)
```gherkin
Given a legacy unit-test ViewSpec literal with SubMode="" (ViewSubModeUnspecified) — such as an untyped picker table with nil TableMeta (or invalid TableMeta.GVR), a legacy untyped :dash fixture with Cockpit != nil (e.g. internal/tui/model_test.go:1459,1608,4524), or a legacy untyped Namespaces fixture with TableMeta == nil
When ViewSpec.Validate(), ClassifyDynamicTable(view), isLiveDashView(), and isNamespacesTableView() run
Then ViewSpec.Validate() accepts empty SubMode="" for backward compatibility
And ClassifyDynamicTable falls back to the legacy column/narrative classifier ONLY when SubMode=="" AND (TableMeta == nil || !TableMeta.GVR.Valid())
And when SubMode=="" on a ViewSpec with a valid TableMeta.GVR, ClassifyDynamicTable fails closed to TableSubModeResourceList and isNamespacesTableView trusts TableMeta.GVR == engine.GVRNamespaces exclusively
And strictly when SubMode=="", isLiveDashView falls back to view.Cockpit != nil && isLiveDashCmd(originCmd) and isNamespacesTableView (when TableMeta == nil || !TableMeta.GVR.Valid()) falls back to title ∈ {"Namespaces", "NS"}
```

---

### Story 3: Scrollable Categorized `?` Help Overlay

**As an** SRE learning `kais` keybindings and `:` commands on any terminal size  
**I want** a scrollable, categorized `?` Help overlay with zero silent truncation  
**So that** every active shortcut (including new topology `e`/`E` keys) and every `:` command group is discoverable without overflowing narrow terminals.

#### Scenario 3.1: Happy path — uncapped wide 2-column Help (`innerW >= 92`) and full keyboard/mouse scrolling
```gherkin
Given a terminal sized 132x34 (innerW >= 92) and the user presses "?" to open OverlayHelp
When RenderHelpOverlayWithVersion renders the Help overlay
Then HelpSections(km) includes all categorized keybindings (Navigation, Inspection & Topology including e and E, Views & Filter, Kopilot, Workspace & Modals) with zero 40-line cap
And RenderHelpCommands(theme, rightW, 0) renders every CommandCategory (AI & Policy, Workspace & Cockpits, Inspection, Resources) with zero 34-line cap
And the 2-column merge spans max(len(leftLines), len(rightLines)) rows so neither column truncates the other
And when TotalLines exceeds the overlay viewport height, MaxScroll > 0, the footer/header shows scroll progress (e.g. "1-28/58"), and j/k/PgUp/PgDn/g/G/mouse-wheel scroll smoothly across the entire reference
```

#### Scenario 3.2: Narrow stacked layout (`innerW < 92`) and explicit `maxLines > 0` backward compatibility
```gherkin
Given a narrow terminal sized 76x24 (innerW < 92)
When RenderHelpOverlayWithVersion renders the Help overlay
Then HelpSections and all RenderHelpCommands categories stack vertically with zero 64-line truncation and every rendered line width <= 76
And when a caller invokes RenderHelpCommands(theme, 40, 34) with an explicit positive maxLines > 0, output stays strictly bounded to <= 34 lines with every line width <= 40
```

#### Scenario 3.3: Boundary — tiny/degenerate terminal dimensions (`40x10`, `20x6`, `0x0`) and untrusted version string
```gherkin
Given a terminal sized 40x10, 20x6, or 0x0, or a Release Version label containing ANSI escape sequences or control characters
When RenderHelpOverlayWithVersion executes with any scrollOffset (negative, 0, or > TotalLines)
Then 0x0 returns an empty RenderResult without panicking
And 40x10 and 20x6 clip cleanly within width x height with clamped scrollOffset, zero panics, and zero raw non-SGR escape sequences
```

#### Scenario 3.4: Resilience — scroll bounds clamp cleanly across terminal resize
```gherkin
Given OverlayHelp is open and scrolled to the bottom (overlayScroll == MaxScroll) on a 100x20 terminal
When the terminal is resized larger to 140x60 where the entire Help content fits on screen (MaxScroll == 0)
Then Update() clamps overlayScroll to 0 via the cached OverlayModel bounds and View() renders from line 1 without blank trailing viewport space
```

---

### Story 4: Unified Live Server-Discovered CRD Aliases in `:` Command Palette

**As an** SRE operating clusters with cert-manager, ArgoCD, Istio, Knative, or custom operator CRDs  
**I want** server-discovered CRD plurals, shortNames, and group-qualified names integrated directly into Stage-1 `:` autocomplete and Stage-2 `-n`/`-A` completion  
**So that** I can type `:cert`, `:vs`, or `:gateways.networking.istio.io` with zero manual alias configuration and zero network stalls.

#### Scenario 4.1: Happy path — passive CRD discovery surfaces in Stage-1 `:` and Stage-2 `-n` with zero network on `:`
```gherkin
Given a connected cluster whose DiscoverySource has already populated DiscoveryRegistry with CRDs including cert-manager.io/v1 certificates (shortNames: ["cert", "certs"], namespaced: true), argoproj.io/v1alpha1 applications (shortNames: ["app", "apps"], namespaced: true), and cluster-scoped apiextensions.k8s.io/v1 customresourcedefinitions
When the user presses ":" and types "cert" (Stage 1) and then accepts "cert " and types "-n " (Stage 2)
Then Orchestrator.CachedPaletteData() returns the cached DiscoveredResources purely from memory with ZERO Kubernetes API or DiscoverySource calls on ":"
And Stage-1 MatchPalette ranks "cert" / "certificates" with description showing Kind and group (e.g. "Certificate (cert-manager.io)")
And Stage-2 MatchPalette for a namespaced discovered CRD suggests "-n", "-A", and cached namespaces after "-n ", while a cluster-scoped CRD does NOT suggest "-n" or "-A"
```

#### Scenario 4.2: Security & collision isolation — Istio `gw` vs Gateway API `gtw`, built-in precedence & cross-cluster wipe
```gherkin
Given Cluster A exposes Istio networking.istio.io/v1beta1 gateways (shortNames: ["gw"]) and a malicious/unusual CRD declaring shortName "po" or "policy" or containing ANSI escapes "\x1b]52;c;...\x07" in its Kind/Group
When DiscoveryRegistry snapshots DiscoveredResources and the user opens ":" palette
Then built-in commandSpecs verbs and aliases ("po", "policy", "gtw", "ctx", "models", etc.) ALWAYS take precedence and cannot be shadowed by CRD shortNames
And Gateway API "gtw" remains distinct from Istio "gw" (Istio gateways remain selectable via "gw" and "gateways.networking.istio.io")
And all discovered CRD names, shortNames, kinds, and groups are strictly sanitized (control/ANSI stripped; invalid verb tokens dropped) and capped at <= 512 resources
And when the user switches context from Cluster A to Cluster B (:ctx cluster-b), Orchestrator atomically clears cachedResources so zero Cluster A CRDs leak into Cluster B's ":" palette
```

#### Scenario 4.3: Malformed / oversized discovery — > 512 CRDs, duplicate shortNames, empty/invalid tokens
```gherkin
Given a cluster advertising 1,200 CRDs including subresources ("widgets/status"), non-listable resources (explicit non-empty Verbs excluding "list", while preserving minimal fixtures with empty Verbs), duplicate shortNames across distinct API groups, empty names, or names containing spaces/newlines
When DiscoveryRegistry caches DiscoveredResources
Then subresources (containing "/"), explicitly non-listable resources (len(Verbs) > 0 && !contains(Verbs, "list")), and malformed tokens are skipped
And when two distinct CRDs collide on the same plural or shortName, Stage-1 palette emits group-qualified "resource.group" entries for both so neither silently shadows the other
And retained DiscoveredResources are deterministically sorted and capped at 512 entries so memory and ":" matching stay bounded (< 2 ms per keystroke)
```

#### Scenario 4.4: Fallback — offline, air-gapped, unreachable cluster, or fake `ClusterReader` without `DiscoveredResourceProvider`
```gherkin
Given a disconnected/air-gapped startup or a test ClusterReader that does NOT implement engine.DiscoveredResourceProvider
When the user opens ":" palette before any cluster discovery has completed
Then CachedPaletteData().Resources is empty without triggering lazy KubeContextManager client creation or network I/O
And Stage-1 and Stage-2 palette completion still works identically across all built-in commandSpecs, contexts, profiles, namespaces, and targets
```

---

### Story 5: Consistent `k9s` Skin Token Application Across Composer, Cards & Glamour Markdown

**As an** SRE using a light or dark custom `k9s` skin (`~/.config/k9s/skins/default.yaml`)  
**I want** `chatInput`, `cmdInput`, `filterInput`, pane chrome, cards, selection highlights, and Kopilot Markdown to honor my `k9s` skin tokens consistently  
**So that** there are no jarring hardcoded dark-slate input boxes or unreadable low-contrast text on light terminals.

#### Scenario 5.1: Happy path — `LoadTheme` precedes widget/cache creation and `Theme.Palette()` derives light & dark surfaces
```gherkin
Given a valid custom light k9s skin YAML (e.g. body.bgColor="#f8fafc", body.fgColor="#0f172a", table.cursorBgColor="#2563eb", table.cursorFgColor="#ffffff") in opts.K9sSkinsDir
When NewModel(opts) initializes the TUI
Then LoadTheme(opts.K9sSkinsDir) runs BEFORE cmdInput, filterInput, chatInput, and mdCache are initialized
And Theme.Palette() derives light SurfaceBg, CardBg, SelectedBg, SubtleFg, MutedFg, AccentCyan, BadgeBg, and PrimaryBg deterministically from the skin's tokens (no hardcoded dark slate "#0b1220"/"#162032")
And cmdInput, filterInput, and chatInput styles (prompt, text, placeholder, cursor, focused/blurred) come strictly from theme and theme.Palette() with zero hardcoded hex colors in model.go
And mdCache initializes with Glamour static style "light" because theme.IsLight() is true (and "dark" for dark skins), without calling glamour.WithAutoStyle or glamour.WithEnvironmentConfig
```

#### Scenario 5.2: Security & filesystem safety — confined `os.OpenRoot` + `Lstat` symlink rejection, 64 KiB cap, strict color allowlist
```gherkin
Given a k9s skins directory containing a symlink (default.yaml or *.yaml) pointing to a regular file outside skinsDir, a > 64 KiB YAML file, or malformed/injected color strings (e.g. "\x1b[31mred", "rgb(1,2,3)", "javascript:...")
When LoadTheme(skinsDir) runs
Then LoadTheme opens skinsDir strictly via confined os.OpenRoot(dir), inspects candidate entries via root.Lstat(name) rejecting os.ModeSymlink and non-regular files (matching kaiscore/pkg/agent/skills.go:205-251), reads via root.Open(name) + io.LimitReader(f, 64 KiB + 1), rejects invalid color tokens via isValidSkinColor, and falls back per-field or fully to DefaultTheme()
And zero files are created or modified in skinsDir
```

#### Scenario 5.3: Boundary — ANSI 256 numeric skin colors (`"0"`..`"255"`) and DefaultTheme regression invariance
```gherkin
Given either DefaultTheme() (no skinsDir configured) OR a k9s skin using ANSI 256 numeric color indices (e.g. bgColor="255", fgColor="16", border.focusColor="33")
When Theme.Palette() and Theme.IsLight() execute
Then DefaultTheme().Palette() returns the exact existing hex palette values bit-for-bit (zero default-theme snapshot drift)
And ANSI 256 numeric colors are converted cleanly to approximate RGB for luminance/surface derivation without panicking or emitting invalid lipgloss color strings
And Theme retains its exact 16 exported fields for full TestLoadThemeReadOnlyAndFallbacks compatibility
```

#### Scenario 5.4: Fallback — missing skins directory or unparseable YAML
```gherkin
Given opts.K9sSkinsDir points to a non-existent directory or invalid YAML
When NewModel(opts) runs
Then LoadTheme returns DefaultTheme(), mdCache uses static "dark" style, and all widgets initialize cleanly without errors
```

---

### Story 6: `:dash topo` & `:dash net` Dynamic Unfolding, Cursor-Following Windowing & Selected-Node Edge Filtering

**As an** SRE triaging a 40-node production namespace in `:dash topo` or `:dash net`  
**I want** height-aware topology columns that keep my selected node and unhealthy nodes visible, one-key full unfolding (`e`), selected-node `Wire Flow:` filtering with unfold-all (`E`), and full canvas scrolling  
**So that** I can inspect every pod/service/route/policy and every `Prioritized Findings:` row without hitting a 3-node or 6-edge blind spot.

#### Scenario 6.1: Happy path — compact height-aware windowing, `e` full unfold, `E` edge toggle & scrollable findings
```gherkin
Given a :dash topo or :dash net ViewTopologyGraph with 18 nodes across 4 tiers (including 10 Workload/Pod nodes where node #8 is unhealthy [0-EP] and cursor is on node #7) and 14 edges (3 incident to node #7, 2 broken) plus 6 Prioritized Findings rows on a 132x36 terminal
When the view renders in default compact mode (GraphExpanded=false, GraphShowAllEdges=false)
Then compactTierCap computes a height-aware per-column cap >= 3 from LayoutMetrics.CanvasInnerH
And selectTierWindow guarantees the selected node (#7) AND unhealthy nodes (#8) are rendered in stable monotonic order inside their tier column, with an overflow hint "+N more (e:expand)"
And Wire Flow displays the selected node's incident edges (broken-first) with an action hint "(E:all 14 edges)"
When the user presses "e" on FocusCanvas
Then GraphExpanded toggles to true, ALL 18 nodes render across their tier columns with zero truncation, and MaxScroll > 0
And ActionPageDown/ActionPageUp (PgDn/PgUp/Ctrl-D/Ctrl-U), Canvas mouse wheel, and ActionScrollBottom/ActionScrollTop (G/g) scroll scrollOffset directly through all tiers, Wire Flow, and Prioritized Findings without being hijacked by isGraphNodeSelectMode()
When the user presses "E" on FocusCanvas
Then GraphShowAllEdges toggles to true and Wire Flow displays all 14 edges (broken-first) without a 6-edge cap
```

#### Scenario 6.2: Keybinding isolation & security — `e`/`E` never hijack non-topology views or overlays, and graph labels stay sanitized
```gherkin
Given the user is in FocusCommand (":"), FocusFilter ("/"), FocusKopilot, OverlayHelp, OverlayColumns, or a DynamicTableView (:po)
When the user presses "e" or "E"
Then "e"/"E" acts strictly as text input (or no-op on tables) and NEVER mutates topology expand/edge state
And any graph node Name, Namespace, Status, or Edge Relation containing ANSI/OSC/control bytes is stripped via SanitizeInline before card/edge rendering
```

#### Scenario 6.3: Boundary — cursor stepping (`j`/`k`) auto-follows off-screen cards, viewport scroll (`PgUp`/`PgDn`/`g`/`G`/wheel), 0-incident edges, narrow `< 88` / `< 52` layouts
```gherkin
Given an expanded :dash topo view taller than the viewport (MaxScroll > 0)
When the user presses "j"/"k" (or down/up) to step node cursor through nodes in lower rows
Then CanvasModel advances cursor, syncs activeResource, and adjusts scrollOffset strictly when the selected node card's vertical row span falls outside the visible viewport, keeping the selected box visible without jarring jumps
When the user presses PgDn/PgUp/Ctrl-D/Ctrl-U, scrolls the mouse wheel over Canvas, or presses "G"/"g"
Then PgDn/PgUp/Ctrl-D/Ctrl-U and mouse wheel call adjustCanvasScroll(delta) directly (never moving node cursor), "G" jumps scrollOffset to MaxScroll (reaching Prioritized Findings cleanly), and "g" jumps scrollOffset to 0 and cursor to 0
And if the selected node has 0 incident edges while GraphShowAllEdges=false, Wire Flow shows a clear notice ("No direct edges for <node> · E:all N edges") rather than silently hiding all edges
And on narrow terminals (52 <= width < 88 stacked tiers, or width < 52 tree fallback), all nodes and incident/all edges remain bounded to <= width with zero panics
```

#### Scenario 6.4: Live-tick resilience — 5s `:dash topo` / `:dash net` auto-refresh preserves unfold state & selected node ID
```gherkin
Given :dash topo is live-refreshing every 5s with GraphExpanded=true, GraphShowAllEdges=true, and cursor on node ID "pods/payments/checkout-7d9"
When a 5s in-place live refresh tick delivers an updated BlastRadiusView where "pods/payments/checkout-7d9" shifted from index 4 to index 6
Then CanvasModel preserves GraphExpanded=true and GraphShowAllEdges=true, relocates cursor to index 6 by node ID (falling back to clamped cursor if the node vanished), and clamps scrollOffset to the new MaxScroll
And when the user navigates away to a different view (e.g. :po or :dash sre), GraphExpanded and GraphShowAllEdges are saved on ViewHistoryEntry (restored on Esc) and reset to false for the new destination view
```

---

## 3. Architecture & Interface Contracts

### 3.1 System & Sub-Model Architecture (`depguard` Firewall Boundaries)

```mermaid
flowchart TD
    subgraph TUI["internal/tui (Zero k8s.io / adk / genai / derailed / pkg/k8s / pkg/agent)"]
        M["Model (Coordinator: Update, View, Focus, Async Lanes)"]
        LM["LayoutMetrics (Pure Geometry: Header, Split, Canvas, Kopilot, Overlay)"]
        HDR["header.go (buildHeaderSpec, HeaderLayout, Hit Rects)"]
        CM["CanvasModel (View, History, FilterCache, PreparedCanvas, GraphState)"]
        KM["KopilotModel (ChatEntries, StreamState, ChatInput, PreparedTranscript)"]
        PM["CommandPaletteModel (Cmd/Filter Inputs, History, PaletteCache, Stage1/2)"]
        OM["OverlayModel (Help, Payload, Columns, PreparedOverlay)"]
        SC["SelectionController (Drag, Word/Line Select, OSC52 Copy)"]
        TH["Theme + Dynamic Palette + Luminance MarkdownCache"]

        M --> LM
        M --> HDR
        M --> CM
        M --> KM
        M --> PM
        M --> OM
        M --> SC
        M --> TH
        HDR -.-> LM
        CM -.-> LM
        KM -.-> LM
        OM -.-> LM
        SC -.-> LM
    end

    subgraph ORCH["kaiscore/pkg/orchestrator"]
        O["Orchestrator (Dispatch, CachedPaletteData, refreshServerVersionIfNeeded)"]
    end

    subgraph ENG["kaiscore/pkg/engine (Pure Domain — Zero k8s.io / TUI / AI SDK)"]
        VS["ViewSpec (SubMode, Target, Scope) + ResourceDisplayName"]
        PC["PaletteCache (+ Resources []DiscoveredResource)"]
        DRP["DiscoveredResourceProvider (optional interface)"]
    end

    subgraph K8S["kaiscore/pkg/k8s (Sole k8s.io/* Boundary)"]
        DR["DiscoveryRegistry (<=512 sanitized DiscoveredResource snapshot)"]
        RDR["DirectReader / InformerReader"]
        RDR --> DR
    end

    M -->|"tui.Dispatcher + engine.PaletteCacheProvider"| O
    O -->|"emits typed ViewSpec"| VS
    O -->|"populates cachedResources passively"| DRP
    O -->|"returns zero-network snapshot"| PC
    RDR -.->|"implements optional"| DRP
```

### 3.2 Key Sequence Diagrams

#### A. Pure `LayoutMetrics` Synchronization & `O(viewport height)` Cached Scroll Tick

```mermaid
sequenceDiagram
    participant BT as Bubble Tea v2 Runtime
    participant M as tui.Model
    participant LM as LayoutMetrics
    participant Sub as Canvas/Kopilot/Overlay Sub-Model
    participant W as Input Widgets (chat/cmd/filter)

    BT->>M: Update(tea.WindowSizeMsg{140, 42})
    M->>LM: computeLayoutMetrics(width, height, drawerOpen, splitPct, headerSpec, ...)
    LM-->>M: pure LayoutMetrics snapshot
    M->>W: syncWidgetDims(LM) (SetWidth / SetHeight ONCE in Update)
    M->>Sub: invalidatePreparedCache(width/height changed)
    M->>Sub: ensurePrepared(LM, theme)

    BT->>M: View()
    Note over M,Sub: Strictly read-only (zero field writes, zero SetWidth/SetHeight)
    M->>Sub: slicePreparedViewport(scrollOffset, LM)
    Sub-->>M: bounded ANSI viewport lines
    M-->>BT: tea.View

    BT->>M: Update(KeyMsg "PgDn" / MouseWheelDown)
    M->>Sub: clampScroll(offset + step, cachedMaxScroll)
    Note over Sub: Cache key unchanged -> ZERO Markdown/JSON/Filter re-render
    BT->>M: View()
    M->>Sub: slicePreparedViewport(newOffset, LM)
    Sub-->>M: O(viewport height) sliced lines
    M-->>BT: tea.View
```

#### B. Passive Live CRD Discovery to Zero-Network `:` Palette & Context-Switch Isolation

```mermaid
sequenceDiagram
    participant User as SRE
    participant TUI as CommandPaletteModel
    participant O as Orchestrator
    participant CM as ContextManager
    participant DR as DiscoveryRegistry (pkg/k8s)

    Note over O,DR: Background/first cluster command already completed
    O->>DR: Capabilities(ctx) -> ensureLoaded()
    DR->>DR: Cache <=512 sanitized, sorted DiscoveredResource entries
    O->>DR: DiscoveredResources() (optional DiscoveredResourceProvider)
    DR-->>O: defensive copy (in-memory RLock only)
    O->>O: Store cachedResources under o.mu

    User->>TUI: Press ":" then type "cert"
    TUI->>O: CachedPaletteData()
    Note over O: Never calls o.active() or DiscoverySource (0 network calls)
    O-->>TUI: PaletteCache{Contexts, Profiles, Resources}
    TUI->>TUI: MatchPalette("cert", cache) -> built-ins first, then CRD aliases/plurals/group-qualified
    TUI-->>User: Inline popup: "cert — Certificate (cert-manager.io)"

    User->>TUI: Execute ":ctx cluster-b"
    O->>CM: SwitchContext("cluster-b")
    O->>O: clearTableStateLocked() -> cachedResources = nil
    Note over O: Zero Cluster-A CRDs can leak into Cluster-B palette
```

#### C. `:dash topo` / `:dash net` Dynamic Unfolding (`e`/`E`), Cursor Auto-Follow & 5s Live Refresh

```mermaid
sequenceDiagram
    participant User as SRE
    participant M as Model + CanvasModel
    participant R as renderLayeredGraphDiagram
    participant O as Orchestrator

    User->>M: ":dash topo"
    O-->>M: ViewSpec{Kind: ViewTopologyGraph, SubMode: ViewSubModeDashTopo, Graph: 18 nodes / 14 edges}
    M->>R: render(g, cursor=0, availH=LM.CanvasInnerH, expanded=false, showAllEdges=false)
    R-->>M: compactTierCap=clamp((usableH-2)/3,3,12), selectTierWindow + incident edges + selectedRowY

    User->>M: Press "e" (ActionToggleGraphExpand)
    M->>M: canvas.graphExpanded = true; invalidate prepared graph cache
    M->>R: render(g, cursor, availH, expanded=true, showAllEdges=false)
    R-->>M: All 18 nodes across tiers + MaxScroll > 0

    User->>M: Press "j" (cursor++)
    M->>M: Advance cursor, auto-scroll scrollOffset only if selectedRowY leaves viewport

    User->>M: Press "E" (ActionToggleGraphEdges)
    M->>M: canvas.graphShowAllEdges = true -> render all 14 edges (broken-first)

    Note over M,O: 5s live refresh tick arrives (in-place)
    O-->>M: Updated BlastRadiusView (selected node ID shifted idx 4 -> 6)
    M->>M: Match prevNodeID -> cursor=6, preserve graphExpanded=true & graphShowAllEdges=true, clamp scrollOffset
```

### 3.3 Exact Go Data Models & Interface Contracts

#### 1. `kaiscore/pkg/engine/types.go` — Typed `ViewSubMode`

```go
// ViewSubMode provides an explicit, typed semantic discriminator for every ViewSpec
// so TUI and CLI renderers never sniff column headers or English title prefixes.
type ViewSubMode string

const (
	ViewSubModeUnspecified  ViewSubMode = ""
	ViewSubModeResourceList ViewSubMode = "resource-list"
	ViewSubModeContextList  ViewSubMode = "context-list"
	ViewSubModeModelList    ViewSubMode = "model-list"
	ViewSubModePolicyList   ViewSubMode = "policy-list"
	ViewSubModeSkillList    ViewSubMode = "skill-list"
	ViewSubModeSessionList  ViewSubMode = "session-list"
	ViewSubModeDetailYAML   ViewSubMode = "detail-yaml"
	ViewSubModeDescribe     ViewSubMode = "describe"
	ViewSubModeHealth       ViewSubMode = "health"
	ViewSubModeUpgradeCheck ViewSubMode = "upgrade-check"
	ViewSubModeAudit        ViewSubMode = "audit"
	ViewSubModeFlows        ViewSubMode = "flows"
	ViewSubModeDashSRE      ViewSubMode = "dash-sre"
	ViewSubModeDashCompute  ViewSubMode = "dash-compute"
	ViewSubModeDashTopo     ViewSubMode = "dash-topo"
	ViewSubModeDashNet      ViewSubMode = "dash-net"
	ViewSubModeBlastRadius  ViewSubMode = "blast-radius"
	ViewSubModePerf         ViewSubMode = "perf"
	ViewSubModeLogAnomaly   ViewSubMode = "log-anomaly"
	ViewSubModeDiffConfirm  ViewSubMode = "diff-confirm"
	ViewSubModeDiagnose     ViewSubMode = "diagnose"
	ViewSubModeAIResponse   ViewSubMode = "ai-response"
)

// Valid reports whether s is empty (legacy backward compatibility) or a known ViewSubMode.
func (s ViewSubMode) Valid() bool

// IsLiveDash reports whether s represents one of the four 5s auto-refresh :dash cockpits.
func (s ViewSubMode) IsLiveDash() bool
```

#### 2. `kaiscore/pkg/engine/contracts.go` & `tables.go` — Additive `ViewSpec` Fields, `DiscoveredResource`, `PaletteCache`, `ResourceDisplayName`

```go
// Additive fields on existing engine.ViewSpec (JSON-backward-compatible with omitempty):
type ViewSpec struct {
	Kind    ViewKind     `json:"kind"`
	SubMode ViewSubMode  `json:"subMode,omitempty"`
	Target  *ResourceRef `json:"target,omitempty"`
	Scope   string       `json:"scope,omitempty"` // "", "all", or namespace name
	// ... all existing fields unchanged ...
}

// ViewSpec.Validate() adds:
//   if !v.SubMode.Valid() { return fmt.Errorf("invalid view sub-mode %q", v.SubMode) }

// MaxDiscoveredPaletteResources bounds in-memory server-discovered resources exposed to TUI palette.
const MaxDiscoveredPaletteResources = 512

// DiscoveredResource carries sanitized, read-only server API resource metadata for ":" completion.
type DiscoveredResource struct {
	GVR        GVR      `json:"gvr"`
	Kind       string   `json:"kind"`
	Singular   string   `json:"singular,omitempty"`
	ShortNames []string `json:"shortNames,omitempty"`
	Namespaced bool     `json:"namespaced"`
}

// DiscoveredResourceProvider is optionally implemented by ClusterReaders that cache server discovery.
// Implementations MUST read strictly from already-loaded in-memory state with zero network I/O.
type DiscoveredResourceProvider interface {
	DiscoveredResources() []DiscoveredResource
}

// Extended engine.PaletteCache:
type PaletteCache struct {
	Contexts        []string             `json:"contexts,omitempty"`
	KopilotProfiles []string             `json:"kopilotProfiles,omitempty"`
	RouterProfiles  []string             `json:"routerProfiles,omitempty"`
	Resources       []DiscoveredResource `json:"resources,omitempty"`
}

// ResourceDisplayName returns the canonical human-readable title for gvr (e.g. "Pods",
// "NetworkPolicies", "HTTPRoutes", or sanitized Title-cased CRD plural), eliminating
// duplicated TUI alias switches.
func ResourceDisplayName(gvr GVR) string
```

#### 3. Producer-to-`ViewSubMode` Authoritative Mapping (All 21 Non-Test Producers)

| Producer (`file:line`) | `ViewKind` | `ViewSpec.SubMode` | `Target` / `Scope` |
| :--- | :--- | :--- | :--- |
| `engine/tables.go:192` `FormatResourceTableWithOptions` | `ViewDynamicTable` | `ViewSubModeResourceList` | `Scope` = `"all"` / `ns` / `""` |
| `engine/tables.go:474` `FormatAuditTableWithOptions` | `ViewDynamicTable` | `ViewSubModeAudit` | `Scope` = `""` |
| `engine/views.go:61` `FormatHealthView` | `ViewDynamicTable` | `ViewSubModeHealth` | `Scope` = `rep.Namespace` |
| `engine/views.go:300+` `FormatDashSREViewWithOptions` | `ViewDynamicTable` | `ViewSubModeDashSRE` | `Scope` = `rep.Namespace` |
| `engine/views.go:105` `FormatPerfView` | `ViewPerformanceCanvas` | `ViewSubModePerf` | `Target` = `&rep.Target` |
| `engine/views.go:127` `FormatGraphView` | `ViewTopologyGraph` | `ViewSubModeBlastRadius` | `Target` = `&bv.Root` |
| `engine/views.go:424+` `FormatDashTopoView` | `ViewTopologyGraph` | `ViewSubModeDashTopo` | `Scope` = `ns` |
| `engine/views.go:560` `FormatDashNetViewWithSignals` | `ViewTopologyGraph` | `ViewSubModeDashNet` | `Scope` = `rep.Namespace` |
| `engine/views.go:148` `FormatLogAnomalyView` | `ViewLogAnomaly` | `ViewSubModeLogAnomaly` | `Target` = `&rep.Target` |
| `engine/views.go:176` `FormatContextsView` | `ViewDynamicTable` | `ViewSubModeContextList` | `Scope` = `""` |
| `engine/views.go:208` `FormatModelsView` | `ViewDynamicTable` | `ViewSubModeModelList` | `Scope` = `""` |
| `engine/views.go:265` `FormatPolicyView` | `ViewDynamicTable` | `ViewSubModePolicyList` | `Scope` = `""` |
| `engine/views.go:401` `FormatDashComputeView` | `ViewDynamicTable` | `ViewSubModeDashCompute` | `Scope` = `ns` |
| `engine/views.go:654` `FormatFlowsView` | `ViewDynamicTable` | `ViewSubModeFlows` | `Scope` = `ns` |
| `engine/views.go:704` `FormatSkillsView` | `ViewDynamicTable` | `ViewSubModeSkillList` | `Scope` = `""` |
| `engine/views.go:742` `FormatSessionsView` | `ViewDynamicTable` | `ViewSubModeSessionList` | `Scope` = `""` |
| `orchestrator/tier0_verbs.go:250` (`:yaml`) | `ViewDynamicTable` | `ViewSubModeDetailYAML` | `Target` = `&ref` |
| `orchestrator/tier0_verbs.go:263` (`:describe`) | `ViewDynamicTable` | `ViewSubModeDescribe` | `Target` = `&ref` |
| `orchestrator/orchestrator.go:733` & `agent/tools.go:749` (`upgrade-check`) | `ViewDynamicTable` | `ViewSubModeUpgradeCheck` | `Scope` = `""` |
| `orchestrator/orchestrator.go:1115` (`:diagnose`) | `ViewPerformanceCanvas` | `ViewSubModeDiagnose` | `Target` = `&ref` |
| `orchestrator/orchestrator.go:572,631` (`confirm`, `undo`) & `agent/hitl.go:168,316,706` | `ViewDiffConfirmation` | `ViewSubModeDiffConfirm` | `Target` = `&target` |
| `orchestrator/orchestrator.go:1225-1232` (`handleNaturalLanguage` fallback) | `ViewDynamicTable` / `ViewDiffConfirmation` | `ViewSubModeAIResponse` (or `ViewSubModeDiffConfirm` when `PendingConfirmation != nil`) | `Target` = pending target if any |

*Note*: `ClassifyDynamicTable(view)` maps `ViewSubModeDescribe` and `ViewSubModeDetailYAML` -> `TableSubModeDetailYAML`; `ViewSubModeContextList` -> `TableSubModeContextList`; `ViewSubModeModelList` -> `TableSubModeModelList`; `ViewSubModePolicyList` -> `TableSubModePolicyList`; `ViewSubModeSkillList` -> `TableSubModeSkillList`; `ViewSubModeSessionList` -> `TableSubModeSessionList`; and all remaining valid sub-modes (`ResourceList`, `Health`, `UpgradeCheck`, `Audit`, `Flows`, `DashSRE`, `DashCompute`, `AIResponse`, etc.) -> `TableSubModeResourceList`.

#### 4. `internal/tui` — `LayoutMetrics`, Sub-Models & `CanvasState` Contracts

```go
// LayoutMetrics is the single pure geometry snapshot computed in Update()/NewModel
// and consumed read-only by View(), mouse hit-testing, and SelectionController.
type LayoutMetrics struct {
	Width          int
	Height         int
	HeaderHeight   int
	FooterHeight   int
	BodyTopY       int
	BodyHeight     int
	SplitActive    bool
	DividerX       int // -1 when split inactive
	CanvasOuterW   int
	CanvasInnerW   int
	CanvasInnerH   int
	CanvasFramed   bool
	KopilotOuterW  int
	KopilotInnerW  int
	KopilotInnerH  int
	KopilotChatH   int // transcript viewport height
	ChatInputW     int
	ChatInputH     int
	CommandInputW  int
	OverlayW       int
	OverlayH       int
	HeaderInfo     HeaderLayoutInfo
	HeaderLines    []string // pre-rendered pure top-bar rows for current state
}

// Composed sub-models owned by Model (zero external API breakage):
type CanvasModel struct {
	currentView       *engine.ViewSpec
	viewHistory       []ViewHistoryEntry // extended with GraphExpanded, GraphShowAllEdges
	cursor            int
	scrollOffset      int
	activeFilter      string
	originCmd         string
	originTarget      *engine.ResourceRef
	graphExpanded     bool
	graphShowAllEdges bool

	// Update-managed caches (read-only inside View()):
	filterCacheKey   tableFilterCacheKey
	filteredRows     []engine.TableRow
	preparedKey      canvasPreparedKey
	preparedLines    []SelectableLine
	preparedMaxScroll int
	preparedSelRowTop int
	preparedSelRowBot int
}

type KopilotModel struct {
	entries           []chatEntry
	entryVersion      uint64
	chatInput         textarea.Model
	scrollBack        int
	streamingThoughts string
	streamingText     string
	streamTools       []string
	streamToolSteps   []toolTraceStep

	// Update-managed transcript cache:
	preparedKey       kopilotPreparedKey
	preparedLines     []SelectableLine
	preparedMaxScroll int
}

type CommandPaletteModel struct {
	cmdInput       textinput.Model
	filterInput    textinput.Model
	cmdHistory     CommandHistory
	cursor         int
	navigated      bool
	cache          PaletteCacheData // extended with Resources []engine.DiscoveredResource
	seenNamespaces []string
}

type OverlayModel struct {
	kind          OverlayKind
	priorFocus    FocusMode
	scroll        int
	columnsDraft  []engine.ColumnOption
	columnsCursor int

	// Update-managed overlay cache (Help & Payload):
	preparedKey       overlayPreparedKey
	preparedBodyLines []string
	preparedTotal     int
	preparedMaxScroll int
}

type SelectionController struct {
	state             selectionState
	lastClickAt       time.Time
	lastClickX        int
	lastClickY        int
	lastClickPane     SelectionPane
	clickStreak       int
	copyReqID         uint64
	copyCancel        context.CancelFunc
	copyPendingStatus string
}

// Extended CanvasState (additive fields; zero values preserve compact/incident defaults):
type CanvasState struct {
	Cursor            int
	ScrollOffset      int
	Filter            string
	PolicyMode        engine.PolicyMode
	Framed            bool
	NoWrap            bool
	GraphExpanded     bool
	GraphShowAllEdges bool
}
```

#### 5. Topology Windowing, Edge Filtering & Keybindings (`internal/tui/keymap.go`, `views.go`)

- **New Key Actions**:
  - `ActionToggleGraphExpand` — bound to `"e"`, Help `"e" / "expand/collapse topology"`, active strictly on `OverlayNone` + `FocusCanvas` + `ViewTopologyGraph` (guarded in `Model.handleKeyAction` so non-topology views ignore it cleanly).
  - `ActionToggleGraphEdges` — bound to `"E"` (`shift+e`), Help `"E" / "all/selected wire edges"`, active strictly on `OverlayNone` + `FocusCanvas` + `ViewTopologyGraph`.
- **Viewport Scroll vs. Node-Cursor Dispatch on `ViewTopologyGraph`** (`internal/tui/model.go:1903,2422-2429,2669-2700,3625` -> `CanvasModel`):
  - `canvasMaxScrollOffset()` returns cached `preparedMaxScroll` for `ViewTopologyGraph` (removing the `isGraphNodeSelectMode() -> return 0` short-circuit).
  - `ActionScrollDown` / `ActionScrollUp` (`j`/`k`/`↓`/`↑`): step node `cursor` (`clampIndex(cursor±1, len(Nodes))`), call `syncActiveResourceForView`, and auto-follow `scrollOffset` only when `[preparedSelRowTop, preparedSelRowBot]` lies outside `[scrollOffset, scrollOffset+bodyH-1]`.
  - `ActionPageDown` / `ActionPageUp` (`PgDn`/`PgUp`/`Ctrl-D`/`Ctrl-U`) and Canvas **mouse wheel** (`handleMouseWheel` at `model.go:3625`): call `adjustCanvasScroll(delta)` directly on `ViewTopologyGraph` (do NOT route through `moveCanvasCursorOrScroll`'s `isGraphNodeSelectMode()` cursor branch), allowing smooth viewport scrolling into `Wire Flow:` and `Prioritized Findings:` while preserving the selected node.
  - `ActionScrollTop` (`g`): sets `scrollOffset = 0` and `cursor = 0` (syncing active resource).
  - `ActionScrollBottom` (`G`): sets `scrollOffset = canvasMaxScrollOffset()` directly so `Prioritized Findings:` at the bottom of the canvas is immediately reachable without forcing `scrollOffset` back up to the final node box.
- **`renderLayeredGraphDiagram` Contract** (function name preserved per `evals/eval-config.json`):
  - Keep `renderLayeredGraphDiagram(g *engine.BlastRadiusView, cursor int, theme Theme, width int) []string` calling `renderLayeredGraphDiagramWithOptions(g, cursor, theme, width, graphDiagramOptions{AvailHeight: 0, Expanded: false, ShowAllEdges: false})`.
  - `renderLiveCockpitGraph` and `RenderTopologyGraph` invoke `renderLayeredGraphDiagramWithOptions(g, state.Cursor, theme, width, graphDiagramOptions{AvailHeight: availDiagramH, Expanded: state.GraphExpanded, ShowAllEdges: state.GraphShowAllEdges})`, returning `(lines []string, selRowTop int, selRowBot int)`.
  - **Compact Per-Tier Cap**:
    - When `opts.Expanded == true`: `tierCap = len(tier.nodes)` (uncapped).
    - When `opts.Expanded == false && opts.AvailHeight > 0`: `usableH = max(opts.AvailHeight - 6, 10)`, `tierCap = clamp((usableH - 2) / 3, 3, 12)`.
    - When `opts.Expanded == false && opts.AvailHeight <= 0`: `tierCap = 3` (legacy direct-caller fallback).
  - **`selectTierWindow(tierNodes []int, g *engine.BlastRadiusView, selIdx int, cap int)`**:
    1. If `len(tierNodes) <= cap`: return `tierNodes` verbatim (`hiddenBefore=0, hiddenAfter=0`).
    2. Mark `selIdx` (if present in `tierNodes`) as mandatory slot 0.
    3. Scan `tierNodes` for unhealthy indices (`n.Missing || n.ZeroEndpoints || isDegradedGraphStatus(n.Status)`) and add up to `cap - len(chosen)` entries in order.
    4. Fill remaining slots (`cap - len(chosen)`) by expanding outward from `selIdx`'s position in `tierNodes` (or index `0` if `selIdx` is in another tier) until `len(chosen) == cap`.
    5. Sort chosen positions back into ascending order of their original index in `tierNodes` (monotonic box layout).
    6. Emit compact overflow footer `"+N more (e:expand)"` (or `"+N more · ↑A/↓B (e:expand)"` when `hiddenBefore > 0`).
  - **Selected-Node `Wire Flow:` Filtering**:
    - Helper `edgeIncidentToNode(e engine.GraphEdge, n engine.GraphNode) bool` matches `e.From` or `e.To` case-insensitively against `n.ID`, `n.Ref.FQN()`, `n.Ref.Name`, or `kind/name` suffix forms used by `pkg/graph`.
    - When `opts.ShowAllEdges == false`: filter to edges incident to `g.Nodes[selIdx]`, stable-sort `Broken == true` first, display up to `max(tierCap*2, 8)` (or all incident edges when `opts.Expanded == true`), header `"Wire Flow (selected · E:all N)"`. If 0 incident edges exist, emit `"  No direct edges for <node> (press E for all N edges)"`.
    - When `opts.ShowAllEdges == true`: stable-sort all `g.Edges` with `Broken == true` first, render ALL edges with header `"Wire Flow (all N edges · E:selected)"` — zero 6-edge cap.

#### 6. Theme & Palette Derivation Contract (`internal/tui/theme.go`, `markdown.go`)

- **Symlink-Safe Read-Only Skin Loading (`LoadTheme`)**: Replace `os.DirFS` + `fs.Stat` (which follows symlinks pointing outside `skinsDir`) with `os.OpenRoot(dir)` + `root.Lstat(name)` rejecting `os.ModeSymlink` and `!lst.Mode().IsRegular()` (matching `kaiscore/pkg/agent/skills.go:205-251`), then open via `root.Open(name)` with `io.LimitReader(f, maxSkinBytes+1)`.
- Keep `Theme`'s exact 16 struct fields unchanged (`Fg`, `Bg`, `BorderFg`, `BorderFocus`, `TitleFg`, `TitleBg`, `StatusError`, `StatusHighlight`, `StatusAdd`, `StatusModify`, `TableFg`, `TableBg`, `TableCursorFg`, `TableCursorBg`, `TableHeaderFg`, `TableHeaderBg`).
- `func (t Theme) IsLight() bool`: parses `#RRGGBB` (or maps ANSI 0..255 index via deterministic xterm-256 LUT) for `t.Bg` and returns relative luminance `0.2126*r + 0.7152*g + 0.0722*b > 0.50` (`false` on empty/unparseable).
- `func (t Theme) Palette() Palette`:
  - Fast path: `if t == DefaultTheme()` -> returns exact existing default `Palette` hex values (`#94a3b8`, `#64748b`, `#0b1220`, `#162032`, `#1e3a5f`, `#22d3ee`, `#1e293b`, `#2563eb`).
  - Custom theme path: derives `SurfaceBg` (blend `Bg` slightly darker on dark skins / slightly tinted on light skins), `CardBg` (blend `Bg` 8–12% toward `Fg`), `SelectedBg` (blend `TableCursorBg` or `BorderFocus` 22% over `Bg`), `SubtleFg` (blend `Fg` 45% toward `Bg`), `MutedFg` (`nonEmpty(t.TableHeaderFg, blend(Fg, Bg, 0.65))`), `AccentCyan` (`nonEmpty(t.BorderFocus, "#22d3ee")`), `BadgeBg` (`nonEmpty(t.TitleBg, CardBg)`), `PrimaryBg` (`nonEmpty(t.BorderFocus, "#2563eb")`).
- `NewMarkdownCacheForTheme(theme Theme) *MarkdownCache`: calls `glamour.WithStandardStyle("light")` when `theme.IsLight()` else `glamour.WithStandardStyle("dark")`. Existing `NewMarkdownCache()` delegates to `NewMarkdownCacheForTheme(DefaultTheme())`.
- Extract `buildTextInputStyles(theme Theme) textinput.Styles` and `buildTextAreaStyles(theme Theme) textarea.Styles` in `internal/tui/theme.go` and invoke them in `NewModel` AFTER `theme := LoadTheme(opts.K9sSkinsDir)`.

### 3.4 Exact File Impact Map

| Path | Action | Responsibility |
| :--- | :--- | :--- |
| `kaiscore/pkg/engine/types.go` | Modify | Add `ViewSubMode` enum, `Valid()`, `IsLiveDash()`. |
| `kaiscore/pkg/engine/contracts.go` | Modify | Add `SubMode`, `Target`, `Scope` to `ViewSpec` + validation; add `MaxDiscoveredPaletteResources`, `DiscoveredResource`, `DiscoveredResourceProvider`, `PaletteCache.Resources`. |
| `kaiscore/pkg/engine/tables.go` | Modify | Populate `SubMode`/`Scope` in `FormatResourceTableWithOptions` and `FormatAuditTableWithOptions`; add canonical `ResourceDisplayName(gvr)`. |
| `kaiscore/pkg/engine/views.go` | Modify | Populate `SubMode`/`Target`/`Scope` across all 14 `Format*View` helpers. |
| `kaiscore/pkg/k8s/discovery.go` | Modify | Record sanitized, sorted, `<= 512` `[]engine.DiscoveredResource` inside `ensureLoaded`; add lock-protected zero-network `DiscoveredResources()`. |
| `kaiscore/pkg/k8s/direct.go` | Modify | Expose `DiscoveredResources() []engine.DiscoveredResource` delegating to `d.discovery`. |
| `kaiscore/pkg/k8s/informer.go` | Modify | Auto-promotes `DiscoveredResources()` via embedded `*DirectReader` (`informer.go:45-46`); add compile-time interface assertion `var _ engine.DiscoveredResourceProvider = (*InformerReader)(nil)`. |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Snapshot `cachedResources` in `refreshServerVersionIfNeeded`, wipe in `clearTableStateLocked()`, expose in `CachedPaletteData()` (zero network); replace `isContextListTable` with `isContextListView`; set `SubMode` on `upgrade-check`, `diagnose`, `confirm`, `undo`, NL fallback. |
| `kaiscore/pkg/orchestrator/tier0_verbs.go` | Modify | Set `SubMode` (`ViewSubModeDetailYAML`, `ViewSubModeDescribe`) and `Target` on `:yaml` / `:describe`. |
| `kaiscore/pkg/agent/hitl.go` | Modify | Set `SubMode: engine.ViewSubModeDiffConfirm` and `Target` on all 3 HITL `ViewSpec` constructors. |
| `kaiscore/pkg/agent/tools.go` | Modify | Set `SubMode: engine.ViewSubModeUpgradeCheck` in `run_upgrade_check`. |
| `internal/tui/layout.go` | Create | Pure `LayoutMetrics` struct + `computeLayoutMetrics` + `syncWidgetDims` (zero `View()` mutation). |
| `internal/tui/header.go` | Create | Extracted `HeaderRect`, `HeaderLayoutInfo`, `HeaderLayout`, `buildHeaderSpec`, `buildCompactHeaderSpec` from `model.go`. |
| `internal/tui/canvas_model.go` | Create | `CanvasModel` (view/history, filter cache, prepared canvas cache, graph expand/edge state, cursor auto-follow, live-tick node-ID preservation). |
| `internal/tui/kopilot_model.go` | Create | `KopilotModel` (chat entries, streaming state, `chatInput`, prepared transcript cache, `O(viewport)` scroll). |
| `internal/tui/palette_model.go` | Create | `CommandPaletteModel` (`cmdInput`, `filterInput`, `cmdHistory`, `paletteCache` incl. live CRDs, Stage-1/Stage-2 state). |
| `internal/tui/overlay_model.go` | Create | `OverlayModel` (`OverlayKind`, prepared Help/Payload cache, columns editor state, clamped resize scroll). |
| `internal/tui/selection_controller.go` | Create | `SelectionController` (mouse drag, multi-click word/line select, clipboard request lifecycle). |
| `internal/tui/model.go` | Modify | Thin coordinator (~1,400–1,800 LoC) delegating to sub-models + pure `LayoutMetrics`; load theme before widget init; remove `View()` mutations; preserve `SubMode == ""` fallback on `isLiveDashView`/`isNamespacesTableView`; decouple `ViewTopologyGraph` `PgUp`/`PgDn`/wheel/`g`/`G` viewport scrolling from `j`/`k` node cursor; wire `e`/`E` actions. |
| `internal/tui/views.go` | Modify | Typed `ClassifyDynamicTable` & `FormatPaneTitle` via `ViewSpec.SubMode`/`ResourceDisplayName`; `CanvasState.{GraphExpanded,GraphShowAllEdges}`; `renderLayeredGraphDiagramWithOptions`, `selectTierWindow`, selected-node/all `Wire Flow:` filtering. |
| `internal/tui/commands.go` | Modify | Merge `cache.Resources` into Stage-1 `:` completion (built-in precedence, Istio `gw` vs `gtw`, sanitized labels) & Stage-2 `-n`/`-A` completion; uncapped `RenderHelpCommands` when `maxLines <= 0`. |
| `internal/tui/keymap.go` | Modify | Add `ActionToggleGraphExpand` (`e`) and `ActionToggleGraphEdges` (`E`); remove `40/40` ceiling in `HelpSections`. |
| `internal/tui/overlay.go` | Modify | Uncapped scrollable `?` Help layout (`max(len(left), len(right))` wide merge + uncapped stacked mode + scroll progress indicator). |
| `internal/tui/theme.go` | Modify | Confined `os.OpenRoot` + `root.Lstat` symlink-rejecting `LoadTheme`; `Theme.IsLight()`, dynamic `Theme.Palette()` for custom skins (preserving `DefaultTheme().Palette()`), `buildTextInputStyles`, `buildTextAreaStyles`. |
| `internal/tui/markdown.go` | Modify | Add `NewMarkdownCacheForTheme(theme)` using static `"light"`/`"dark"` Glamour styles (preserving AST ban on `WithAutoStyle`/`WithEnvironmentConfig`). |
| `docs/FEATURE-MAP.md` | Modify (impl stage) | Update TUI & engine surface map entries when S2 code lands. |

---

## 4. Policy, Security & Quality Constraints

### Auth, RBAC & Trust Boundaries
- [ ] **Zero privilege escalation via CRD spoofing**: `ClassifyDynamicTable` and `orchestrator.isContextListView` trust `ViewSpec.SubMode` exclusively when non-empty and never classify any `TableMeta.GVR`-backed resource table as a context, model, policy, or session switcher.
- [ ] **Zero network / client creation on `:` palette**: `Orchestrator.CachedPaletteData()` and `DiscoveryRegistry.DiscoveredResources()` read exclusively from already-populated in-memory slices under `RLock` and NEVER call `ContextManager.Current()`, `DiscoverySource`, or any network endpoint.
- [ ] **Context-switch tenant isolation**: `Orchestrator.clearTableStateLocked()` clears `cachedResources` atomically on every context switch so CRDs discovered on Cluster A never appear in Cluster B's `:` palette.
- [ ] **Symlink-confined read-only `k9s` skin access**: `LoadTheme` opens `skinsDir` strictly via `os.OpenRoot(dir)`, rejects `os.ModeSymlink` and non-regular files via `root.Lstat(name)`, reads via `root.Open(name)` + `io.LimitReader(f, 64 KiB + 1)` with zero writes, and validates every token via `isValidSkinColor`.

### Input Validation, Sanitization & SSH Safety
- [ ] **Strict `ViewSubMode` validation**: `ViewSpec.Validate()` rejects any unrecognized non-empty `ViewSubMode`.
- [ ] **Bounded CRD discovery cache**: `DiscoveryRegistry` strips subresources (`/`), explicitly non-listable resources (`len(Verbs) > 0 && !contains(Verbs, "list")`), control/ANSI bytes, and invalid tokens (`^[a-z0-9][a-z0-9._-]{0,127}$`), resolves cross-CRD plural/shortName collisions via `resource.group`, sorts deterministically, and caps `DiscoveredResources` at `MaxDiscoveredPaletteResources = 512`.
- [ ] **Zero raw escape injection**: Every CRD name/kind/group, graph node/status/edge label, Help version string, and pane title passes through `SanitizeInline` / `SanitizeMultiline` / `StripNonSGR`.
- [ ] **Zero terminal probes**: `MarkdownCache` continues to pass only static `"dark"` or `"light"` to `glamour.WithStandardStyle(...)`, preserving the AST ban on `glamour.WithAutoStyle` and `glamour.WithEnvironmentConfig` (`internal/tui/keymap_test.go:414-443`).

### Architectural Firewalls, Symbol Locks & Binary Budget
- [ ] **All 5 `.golangci.yml` `depguard` firewalls preserved**:
  1. `kaiscore_isolation`: zero `k9s`, `tview`, `tcell`, `charmbracelet`, `charm.land` in `kaiscore/**`.
  2. `k8s_boundary`: `k8s.io/*` strictly confined to `kaiscore/pkg/{k8s,remote}`.
  3. `adk_genai_encapsulation`: `adk`/`genai` strictly confined to `kaiscore/pkg/agent/**`.
  4. `tui_boundary`: zero `k8s.io/*`, `adk`, `genai`, `derailed`, `pkg/k8s`, `pkg/agent` in `internal/tui/**`.
  5. `cmd_boundary`: enforced across `cmd/kais-tui` and `kaiscore/cmd/kais-cli`.
- [ ] **`evals/eval-config.json` required symbols retained in `internal/tui/`**: `renderLayeredGraphDiagram`, `renderKaisHeaderLogo`, `by CC`, `ActionToggleLive`, `Kopilot`, `TableSubModeModelList`, `TableSubModePolicyList`, `PaletteCacheProvider`, `K8s Rev:`, `OverlayPayload`, `LoadTheme`, `WithStandardStyle`, `SanitizeMultiline`, `StripNonSGR`, `MouseModeCellMotion`, `MouseClickMsg`, `ActionResizeLeft`, `ActionCommandComplete`, `ActionConfirm`, `PendingConfirmation`, `HasPDBBlocker`, `Rollout`, `ROLLOUT WATCH`, `view.Warnings`, `AsyncEnrichment`, `charm.land/bubbletea/v2`.
- [ ] **Binary size & CGO invariant**: `bin/kais-cli` remains `CGO_ENABLED=0` and well under the `35 MiB` budget (baseline `28.70 MiB`; S2 adds `< 20 KiB` pure Go to `kaiscore`).

### Performance, Race-Freedom & Backward-Compatible Test Plan
- [ ] **Performance targets**: `5,000`-row filtered table cursor navigation and scroll ticks complete in `< 100 ms` (target `< 15 ms` for 50 steps); pure scroll ticks perform `0` Glamour/JSON/filter recomputations; `:` Stage-1 matching with `512` CRDs completes in `< 2 ms` per keystroke.
- [ ] **Verification gates**: `make verify` (including `go test -race ./...`, `golangci-lint`, docs chain, anti-shortcuts) and `make eval` pass with zero warnings or skipped tests.
- [ ] **Explicitly budgeted existing test updates (behavior intentionally superseded by S2)**:
  - `internal/tui/keymap_test.go:791-822` & `internal/tui/commands_test.go:706-726` & `internal/tui/views_test.go:1577-1598, 1691-1715`: replace exact `40/40` `HelpSections` ceiling and `34`-line wide Help truncation assertions with uncapped scrollable Help, scroll indicator, and `e`/`E` binding assertions (while retaining `RenderHelpCommands(theme, 40, 34)` explicit positive-cap coverage).
  - `internal/tui/views_test.go:1205-1383`: update assertions for compact height-aware `selectTierWindow` (`+N more (e:expand)`), full `e` unfolding, and selected-node vs `E` all-edge `Wire Flow:` rendering.
  - `internal/tui/views_test.go:43-138, 2335-2373`: add typed `ViewSpec.SubMode` primary tests plus CRD printer-column spoofing regression tests while keeping legacy untyped fallback tests green.
  - `internal/tui/model_test.go`: add pure `View()` invariance test (asserting zero field/widget mutation across `View()` calls), `5,000`-row scroll/filter benchmark test, light-skin composer/Markdown test, live CRD palette + context-switch wipe test, and `:dash topo` 5s live-tick unfold/node-ID preservation test.

---

## 5. Adversarial Review & Sign-Off

*Mandatory peer review by `@spec-validator` under `docs/REVIEW.md` (`Blocker` / `Important` / `Nit`) before transitioning `status` from `draft` to `approved`.*

- [x] **Security & Firewall Audit**: Verified CRD printer-column spoofing closure, zero network on `:`, context-switch CRD wipe, confined `os.OpenRoot` + `root.Lstat` `k9s` skin bounds, ANSI/OSC sanitization, and all 5 `depguard` rules (`@spec-validator` Round 2, 0 Blocker / 0 Important / 0 Nit).
- [x] **Architecture & Edge-Case Audit**: Verified pure `View()` (zero widget mutation), `LayoutMetrics` single-source geometry, prepared-line cache invalidation keys, backward compatibility with all exported `tui.*` APIs and `evals/eval-config.json` symbols, legacy `SubMode == ""` fallback on `isLiveDashView`/`isNamespacesTableView`, decoupled `ViewTopologyGraph` viewport scroll vs node cursor, and `:dash topo`/`:dash net` windowing + scroll + live-tick state preservation (`@spec-validator` Round 2).
- [x] **Tech Lead Sign-Off**: Approved for Stage 2b Plan authoring (`plan-author`).
