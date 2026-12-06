---
slug: customizable-table-columns-views
kind: spec
status: approved
---

# Spec: Customizable Resource Table Columns, Prebaked Views & User Preferences (Milestone 011)

**Linked Intent**: [`docs/intent/2026-12-06-customizable-table-columns-views-intent.md`](../intent/2026-12-06-customizable-table-columns-views-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Approved (2026-12-06)  

---

## 1. Overview & Scope

- **Summary**: Replace the hardcoded 4-kind switch in `kaiscore/pkg/engine/tables.go` with a declarative pure-Go `ColumnDef` registry supporting all 21 aliased Kubernetes resource kinds, unknown CRDs, and `:audit`; add demand-driven bounded `Metrics` retrieval and typed raw-value sorting; support `k9s`-compatible `views.yaml` persistence and read-only `k9s` fallback; and expose `c` column picking, `W` wide-mode toggling, `s`/`:sort`, `:cols`, right-aligned numeric formatting, and threshold coloring across `cmd/kais-tui` and `kais-cli`.
- **Target Users**: Kubernetes SREs and platform engineers operating `cmd/kais-tui` and `kais-cli` (plus System 2 `list_resources` consumers).
- **Locked Product Decisions**:
  - **A1 (Wide Hotkey)**: Dedicated `W` (`shift+w`) toggles wide mode on customizable tables, keeping Milestone `009` (`5b37fd4`) `w` (`ActionToggleWrap`) exclusive to logs, performance samples, and detail/YAML views.
  - **A2 (Compact `:po` Defaults)**: Single-namespace `:po` defaults to 7 compact columns (`NAME, READY, STATUS, RESTARTS, CPU, MEM, AGE`); `NODE` moves to Wide (`W`) and the `c` picker.
  - **A3 (CLI Scope Parity)**: `kais-cli` mirrors the TUI's single-namespace `NAMESPACE` auto-hide (matching `kubectl get`; shows `NAMESPACE` in `-A` or when no `-n` namespace filter is set).
  - **A4 (Custom Path Syntax v1)**: Custom column paths support pure-Go dotted field/label/annotation paths plus integer array indexing (`HEADER:.spec.nodeName`, `IMG:.spec.containers[0].image`, `APP:metadata.labels.app.kubernetes.io/part-of`) over `ResourceDoc.Raw`, `Labels`, and `Annotations`, governed by a strict Secret allowlist.
  - **A5 (Persistence Model)**: Interactive saves write atomically (`0600`) to a dedicated `<kaisConfigDir>/views.yaml` (`~/.config/kais/views.yaml`); `<k9sConfigDir>/views.yaml` serves as read-only fallback when `k9sFallback.enabled` is true; `kais.yaml` remains untouched.
- **In Scope**:
  - **Slice 1 (Column Engine & Bounded Metrics)**: Declarative `ColumnDef` registry, 21-view + generic CRD + compact `:audit` definitions, pure-Go dotted/indexed path evaluator with Secret allowlist & last-applied-configuration stripping, demand-driven concurrent `1.5s` `Metrics` fetch (with independent Pod/Node fetches and cached empty-version `MetricsServer: false` parity), typed raw sorting, and CLI/TUI/agent parity (`list_resources` keeps zero extra `Metrics` RPC overhead and scrubs output).
  - **Slice 2 (`views.yaml` Config Persistence & Fallback)**: `ViewsConfig` YAML schema, validation (`64 KiB + 1` byte boundary check, single YAML document check, `KnownFields(true)` on `kais` files, Secret allowlist enforcement, safe warning+skip on unsupported `k9s` `@regex` keys), `<gvr>@<namespace>` -> `<gvr>` resolution precedence, atomic `0600` writer for `<kaisConfigDir>/views.yaml`, and read-only `<k9sConfigDir>/views.yaml` fallback.
  - **Slice 3 (TUI & CLI Controls & Rendering)**: `OverlayColumns` (`c`), `ActionToggleWide` (`W` / `shift+w`), `ActionCycleSort` (`s`), `:cols` / `:sort` / `:wide` pre-`parseCommand` dispatch, keymap/command palette entries (`:pvc`, `:pv`, `:eps`, `:netpol`, `:crd`, `:cols`, `:sort`), `kais-cli` resource + `audit` subcommands/flags (`-A`, `--wide`, `--sort`, `--cols`) + `format.go` alignment/sort indicator rendering, right-aligned numeric/duration columns, header `▲`/`▼` sort indicator width budgeting, semantic threshold coloring, in-place TUI refresh/filter/cursor preservation, key-scoped snapshot caching across `Esc` history pops, and `40/40` `HelpSections` budget compliance.
- **Out of Scope**:
  - Mutating `kais.yaml` on disk from interactive TUI sessions.
  - Importing `k8s.io/client-go/util/jsonpath` or Kubernetes server-side `metav1.Table` API printing.
  - Column customization on fixed pickers (`:ctx`, `:models`, `:policy`) or specialized cockpits (`:dash compute`, `:dash net`, `:describe`, `:yaml`, `:topo`, `:perf`, `:logs`, Diff).
  - Wildcard (`[*]`) / JSONPath filter predicates (`[?(@...)]`), `k9s` regex `@pattern*` namespace matching, live informer watch streams, or multi-cluster fleet tables.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Prebaked 21-View Catalog, Single-Namespace Auto-Hide & Compact `:audit`
**As an** SRE triaging cluster workloads in TUI or CLI  
**I want** built-in resource views and `:audit` to expose domain-specific operational columns without redundant namespace noise in single-namespace mode  
**So that** pod/workload names stay readable in split panes and every aliased Kubernetes kind is immediately informative.

#### Scenario 1.1: Single-namespace `:po` hides `NAMESPACE` and `NODE` in TUI and `kais-cli`
```gherkin
Given the active namespace is "kube-system" and no custom views.yaml override exists
When the user runs ":po" in cmd/kais-tui or "kais-cli po -n kube-system"
Then the table renders the 7 compact columns ["NAME", "READY", "STATUS", "RESTARTS", "CPU", "MEM", "AGE"]
And neither "NAMESPACE" nor "NODE" appears unless Wide mode (W / --wide) or "-A" is requested
And when the user runs ":po -A" or "kais-cli po -A", "NAMESPACE" appears as the first column.
```

#### Scenario 1.2: All 17 previously generic resources and unknown CRDs render useful columns and status
```gherkin
Given cluster objects exist across Deployment, StatefulSet, DaemonSet, ReplicaSet, Job, CronJob, Ingress, EndpointSlice, NetworkPolicy, Event, ConfigMap, Secret, PVC, PV, HPA, PDB, Namespace, CRD, and a custom "Certificate" CRD with condition Ready=True
When each resource kind is formatted through FormatResourceTableWithOptions
Then each of the 21 built-in resources emits its prebaked column set from Section 3.5
And the custom CRD emits ["NAME", "KIND", "STATUS", "AGE"] (prefixed with "NAMESPACE" in -A scope) with STATUS="Ready" derived from status.conditions[type=Ready].
```

#### Scenario 1.3: `:audit` defaults to compact 6 columns and expands via Wide mode
```gherkin
Given an audit.jsonl store with recorded entries in context "prod-gke"
When the user runs ":audit", "kais-cli audit", or "kais-cli undo --list" without active wide mode
Then the table renders the 6 compact columns ["AGE", "ID", "ACTION", "TARGET", "DECISION", "UNDO"]
And when Wide mode ("W" in TUI or "--wide" in kais-cli audit) is active, the table includes "TIME", "CONTEXT", and "MODEL".
```

### Story 2: Demand-Driven Non-Blocking Metrics & Typed Raw Sorting
**As an** SRE monitoring CPU/memory pressure and ordering noisy resource tables  
**I want** metrics fetched only when an active column requires them within a strict timeout budget and sorting computed over raw numeric/time values  
**So that** non-metrics views stay fast, unreachable Metrics Servers degrade cleanly to `-`, and `100Mi` always sorts below `1Gi`.

#### Scenario 2.1: Concurrent `1.5s` bounded metrics fetch only on `NeedsMetrics` views
```gherkin
Given a cluster where cached ServerCapabilities.MetricsServer is not false
When the user lists ":po" or ":no" (active columns include CPU and MEM where NeedsMetrics=true)
Then Orchestrator executes reader.List and reader.Metrics concurrently under a 1.5s timeout for Metrics
And when the user lists ":deploy" or ":cm" (zero active columns with NeedsMetrics=true), zero reader.Metrics calls are issued
And when cached ServerCapabilities.MetricsServer is known false for the current context/epoch (even if ServerVersion is empty), zero reader.Metrics calls are issued on subsequent ":po" or ":no" lists without issuing extra Capabilities RPCs.
```

#### Scenario 2.2: Graceful metrics degradation and independent NodeMetrics resilience
```gherkin
Given a cluster where reader.Metrics times out after 1.5s, returns Available=false, or pod metrics fail timeout/RBAC while node metrics succeed
When the user lists ":po" or ":no"
Then DirectReader.Metrics runs podMetricsGVR and nodeMetricsGVR with independent sub-checks and records MetricsRing whenever either succeeds
And any Pod or Node without a matching metrics sample renders "-" in muted style for "CPU", "MEM", "%CPU", "%MEM", "%CPU/L", and "%MEM/L" without failing the List view.
```

#### Scenario 2.3: Raw typed sorting on CPU, Memory, Restarts, Age, Events, and Count
```gherkin
Given Pods with CPU values [42m, 1200m, 5m], Memory [1Gi, 200Mi], Restarts [2, 10], and CreatedAt ages [5m, 18s]
When sorted by CPU desc, MEM asc, RESTARTS asc, or AGE asc
Then ordering follows numeric/chronological values (1200m before 42m before 5m; 200Mi before 1Gi; 2 before 10; 18s before 5m)
And rows with missing metrics ("-") always sort last regardless of asc or desc direction
And ":ev" defaults to "LAST-SEEN:asc" (newest event first) and ":job" defaults to "AGE:asc" (newest job first).
```

### Story 3: Custom Pure-Go Field/Label/Annotation Paths & Secret Allowlist Enforcement
**As a** security-conscious platform operator  
**I want** custom columns like `IMG:.spec.containers[0].image` or `PART:metadata.labels.app.kubernetes.io/part-of` evaluated in pure Go while enforcing a strict Secret metadata allowlist  
**So that** custom views match `k9s` flexibility without breaking `depguard` firewalls or exposing Secret data or annotations.

#### Scenario 3.1: Pure-Go dotted and array-indexed custom path evaluation
```gherkin
Given a Pod with spec.containers[0].image = "nginx:1.27" and labels["app.kubernetes.io/part-of"] = "checkout"
When custom column specs "IMG:.spec.containers[0].image" and "PART:metadata.labels.app.kubernetes.io/part-of" are evaluated in pkg/engine
Then EvalFieldPath resolves "nginx:1.27" via integer index 0 over []any/[]map[string]any and "checkout" via remainder-key lookup even when doc.Raw is nil
And no k8s.io/client-go/util/jsonpath import exists anywhere in kaiscore
And cell text passes through terminal sanitization before rendering.
```

#### Scenario 3.2: Unauthorized Secret extraction blocked across config, CLI/TUI commands, wildcard `*`, runtime formatting, and System 2 egress
```gherkin
Given a custom path targeting "v1/secrets" (or aliased sec/secret/secrets/core/v1/secrets or wildcard "*") such as ".data.token", "..data", "stringData.password", " .data ", "metadata.annotations.kubectl.kubernetes.io/last-applied-configuration", "metadata.annotations", "metadata", or root "."
When LoadViews, ValidateViewsConfig, ":cols", FormatResourceTableWithOptions, or agent list_resources evaluates the column
Then IsAllowedSecretPath rejects any path outside the strict allowlist (metadata.name, metadata.namespace, metadata.creationTimestamp, metadata.uid, metadata.resourceVersion, type, immutable, and non-sensitive metadata.labels.<key>)
And ValidateViewsConfig and ":cols" fail closed with a scrubbed error/warning
And FormatResourceTableWithOptions strips kubectl.kubernetes.io/last-applied-configuration and refuses disallowed custom columns on v1/secrets at runtime (while scrubbing sensitive label keys)
And System 2 list_resources scrubs all table cells via the active Scrubber before returning JSON to the model.
```

#### Scenario 3.3: Malformed path expressions and out-of-bounds array indices
```gherkin
Given a custom column spec with empty header, negative/non-numeric index ".spec.containers[-1].image", unclosed bracket ".spec.containers[0", or index beyond slice length
When ParseCustomColumnSpec or EvalFieldPath evaluates the expression
Then invalid custom specs are rejected on parse with a descriptive error
And valid paths missing fields or targeting out-of-bounds indices evaluate safely to "-" without panicking.
```

### Story 4: `views.yaml` Persistence, `k9s` Fallback & Resolution Precedence
**As an** SRE customizing tables across sessions  
**I want** saved preferences persisted cleanly in `~/.config/kais/views.yaml` with backward-compatible read-only fallback to `~/.config/k9s/views.yaml`  
**So that** my `kais.yaml` configuration and upstream `k9s` files remain untouched.

#### Scenario 4.1: Precedence order `session override > kais views.yaml (gvr@ns > gvr) > k9s views.yaml (gvr@ns > gvr) > built-in`
```gherkin
Given ~/.config/k9s/views.yaml defines "v1/pods" columns and ~/.config/kais/views.yaml defines "v1/pods" and "v1/pods@prod"
When Orchestrator resolves effective TableViewConfig for "v1/pods" in namespace "prod" with no session override
Then "~/.config/kais/views.yaml" entry "v1/pods@prod" wins over "v1/pods" and over k9s fallback
And if the user toggles Wide mode or edits columns via "c" picker or ":cols" in the current session, the session override takes top precedence until reset ("R" / ":cols reset").
```

#### Scenario 4.2: Atomic `0600` write isolated to `<kaisConfigDir>/views.yaml`
```gherkin
Given a TUI user presses "S" in OverlayColumns or runs ":cols save"
When SaveViewsAtomic writes the updated ViewsConfig for the current GVR (preserving unrelated GVR entries)
Then only "<kaisConfigDir>/views.yaml" is updated via 0700 dir creation + 0600 temp file + os.Rename
And kais.yaml and ~/.config/k9s/views.yaml remain byte-for-byte unmodified.
```

#### Scenario 4.3: Malformed, oversized (`> 64 KiB`), or multi-doc `views.yaml` fails closed to defaults
```gherkin
Given a views.yaml file that exceeds 65536 bytes (e.g., 65537 bytes), contains trailing YAML documents, contains invalid YAML, or declares unknown fields in kais views.yaml
When LoadViews parses the file during startup
Then it rejects the invalid file and returns an empty/valid ViewsConfig fallback with a scrubbed warning message
And cmd/kais-tui and kais-cli continue functioning using built-in prebaked defaults.
```

### Story 5: TUI Controls (`c`, `W`, `s`, `:cols`, `:sort`), State Consistency, Coloring & Help Budget
**As a** TUI operator  
**I want** collision-free shortcuts to pick columns, toggle Wide mode, sort columns, preserve filters/refresh/selection across customizations, and navigate `Esc` history accurately  
**So that** table interactions feel cohesive with existing navigation and Help overlay constraints.

#### Scenario 5.1: `W` toggles Wide mode in-place without breaking `w` (`ActionToggleWrap`), `r` refresh, filter, cursor, or `Esc`
```gherkin
Given FocusCanvas is showing a customizable resource table (:po) filtered via "/" with a selected row
When the user navigates to :deploy, presses "Esc" to pop back to :po (without extra Dispatcher List RPCs), and presses "W" (shift+w)
Then Orchestrator resolves the cached :po snapshot by view key (GVR, namespace, allNS, isAudit) rather than a stale single last-view pointer
And ActionToggleWide toggles Wide mode cleanly without overwriting m.originCmd (so "r" still refreshes :po), preserving the active "/" filter and keeping the cursor on the matching TableRow.ID
And pressing lowercase "w" continues toggling ActionToggleWrap without invoking ActionToggleWide
And pressing "W" on fixed pickers (:ctx, :models, :policy) or non-table views is a safe no-op.
```

#### Scenario 5.2: `c` Column Picker (`OverlayColumns`) interactive editing, atomic `S` save & lazy metrics fetch
```gherkin
Given FocusCanvas is showing a customizable resource table whose active columns initially exclude CPU and MEM
When the user presses "c"
Then OverlayColumns opens listing columns with [x]/[ ], (fixed), and (metrics) markers
And pressing "Space" toggles selection, "J"/"K" reorders columns, "Enter" applies to session, "S" atomically applies AND persists the edited draft columns to <kaisConfigDir>/views.yaml, "R" resets to defaults, and "Esc"/"c"/"q" closes
And if applying introduces a NeedsMetrics column that was not fetched for the cached snapshot, Orchestrator performs a bounded 1.5s Metrics fetch and re-renders the table.
```

#### Scenario 5.3: `:cols` / `:sort` palette, header sort indicator width, alignment, threshold colors & `40/40` Help budget
```gherkin
Given the user invokes ":cols +ip +qos", ":cols -node", ":sort cpu desc", ":pvc", ":netpol", or "?"
Then Stage-1/Stage-2 command palette completion recognizes :pvc, :pv, :eps, :netpol, :crd, :cols, and :sort, and Orchestrator preserves "-<col>" flags on ":cols"
And computeTableLayout accounts for header sort indicator " ▲"/" ▼" width without truncating narrow headers like "CPU" while right-aligning numeric/duration columns
And "%CPU/L"/"%MEM/L" >=75% render warning, >=90% render critical; Event Type="Warning" renders yellow; PDB ALLOWED=0 renders red; saturated HPA REPLICAS>=MAX renders warning; unavailable "-" metric cells render muted
And HelpSections(DefaultKeyMap()) keeps OverlayHelp at 40/40 body lines with zero wrapping at width 96.
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  subgraph Entrypoints["Binaries & Adapters (Zero Direct k8s/adk Imports)"]
    TUI["cmd/kais-tui & internal/tui<br/>(c OverlayColumns, W Wide, s Sort, :cols/:sort)"]
    CLI["kaiscore/cmd/kais-cli<br/>(Resource subcmds + audit --wide/--sort/--cols, Align/Sort)"]
  end

  subgraph Core["kaiscore Pure-Go Core"]
    Orch["kaiscore/pkg/orchestrator<br/>(Per-view snapshot cache, session overrides, 1.5s Metrics, :cols/:sort/:wide)"]
    Cfg["kaiscore/pkg/config<br/>(views.yaml 64 KiB+1 loader, atomic 0600 saver, k9s fallback)"]
    Eng["kaiscore/pkg/engine<br/>(ColumnDef registry, EvalFieldPath, typed sort, Secret allowlist)"]
    Agent["kaiscore/pkg/agent<br/>(list_resources using FormatResourceTableWithOptions + Scrubber)"]
  end

  subgraph K8sBoundary["Isolated k8s.io/* Firewall Boundary"]
    K8s["kaiscore/pkg/k8s<br/>(DirectReader / InformerReader List + independent Pod/Node Metrics)"]
  end

  TUI -->|Dispatcher.Dispatch| Orch
  CLI -->|Orchestrator.Dispatch| Orch
  Orch -->|Resolve ViewSetting + Format/Sort| Eng
  Orch -->|LoadViews / SaveViewsAtomic| Cfg
  Orch -->|List + bounded Metrics + Discovery| K8s
  Agent -->|FormatResourceTableWithOptions| Eng
  Agent -->|List| K8s
```

### 3.2 Sequence Diagrams (Complex Flows)

#### Sequence 1: Tier-0 Resource List with Concurrent Demand-Driven Bounded `Metrics`

```mermaid
sequenceDiagram
  autonumber
  actor User
  participant Shell as TUI / kais-cli
  participant Orch as pkg/orchestrator
  participant Reg as engine.ResolveTableColumns
  participant Reader as k8s.ClusterReader

  User->>Shell: ":po" or "kais-cli po -n prod"
  Shell->>Orch: Dispatch(ActionShortcut ":po", ns)
  Orch->>Reg: Resolve EffectiveColumns & NeedsMetrics(gvr, ns, session, kaisViews, k9sViews)
  Reg-->>Orch: cols[], sortSpec, needsMetrics (true/false)

  par List Always Runs
    Orch->>Reader: List(ctx, gvr, ListOptions{Namespace: listNS})
    Reader-->>Orch: docs[] (CreatedAt / Raw / Labels / Annotations)
  and Demand-Driven Metrics (if needsMetrics && !(metricsServerKnown && !metricsServerAvailable))
    Orch->>Orch: metricsCtx = WithTimeout(ctx, 1.5s)
    Orch->>Reader: Metrics(metricsCtx, listNS)
    alt Pod/Node Metrics Available
      Reader-->>Orch: MetricsSnapshot{Available: true, Pods, Nodes}
    else Timeout / RBAC Denied / Unavailable
      Reader-->>Orch: Degraded MetricsSnapshot ("-" cells)
    end
  end

  Orch->>Eng: FormatResourceTableWithOptions(title, gvr, docs, opts{Metrics, Columns, Sort, Wide})
  Orch->>Orch: Cache snapshot in tableSnapshots[viewKey(gvr, listNS, allNS, isAudit)]
  Orch-->>Shell: *ViewSpec (Columns with Align, TableMeta, typed-sorted Rows)
  Shell-->>User: Render aligned, threshold-colored table
```

#### Sequence 2: Interactive `Esc`-Safe `W` (Wide), `s` (Sort), `c` (`OverlayColumns`) & Atomic `S` Save

```mermaid
sequenceDiagram
  autonumber
  actor User
  participant TUI as internal/tui (Model/OverlayColumns)
  participant Orch as pkg/orchestrator
  participant Eng as pkg/engine
  participant Cfg as pkg/config

  User->>TUI: Press "c" on :po table (even after navigating away and Esc back)
  TUI->>TUI: Open OverlayColumns from m.currentView.TableMeta
  User->>TUI: Space (toggle %CPU/L), J/K (reorder), press Enter (apply)
  TUI->>Orch: Dispatch(Action{Kind: ActionShortcut, Input: ":cols --gvr v1/pods [-n ns|-A] set NAME,...", Target: targetRef})
  Orch->>Orch: Lookup tableSnapshots[viewKey] -> cached docs/metrics
  alt Added NeedsMetrics column & snapshot lacks metrics
    Orch->>Reader: Metrics(WithTimeout(ctx, 1.5s), listNS)
    Reader-->>Orch: MetricsSnapshot (or degraded nil)
  end
  Orch->>Eng: FormatResourceTableWithOptions(cached docs, updated opts)
  Orch-->>TUI: Updated *ViewSpec (0 extra List RPCs)
  TUI->>TUI: Apply in-place (preserve m.originCmd, m.activeFilter, cursor by TableRow.ID)

  User->>TUI: Press "S" inside OverlayColumns
  TUI->>Orch: Dispatch(":cols --gvr v1/pods [-n ns|-A] save --columns NAME,...")
  Orch->>Cfg: SaveViewsAtomic(viewsDir, updatedViews)
  alt Valid & Non-Secret Columns
    Cfg->>Cfg: MkdirAll(0700) -> CreateTemp -> Chmod(0600) -> os.Rename("<kaisConfigDir>/views.yaml")
    Cfg-->>Orch: nil
    Orch-->>TUI: Applied + Saved confirmation
  else Secret Allowlist Violation or IO Error
    Cfg-->>Orch: Sanitized ValidationError
    Orch-->>TUI: Status error banner without corrupting existing views.yaml
  end
```

### 3.3 Alternatives Considered

1. **Reuse `k8s.io/client-go/util/jsonpath` inside `kaiscore/pkg/engine`** — Declined. `.golangci.yml` `depguard` Rule 2 strictly forbids `k8s.io/*` imports in `kaiscore/pkg/engine`; a focused pure-Go dotted/indexed evaluator over `map[string]any`/`[]any`/`Labels`/`Annotations` preserves zero-dependency domain isolation and enforces Secret field allowlisting directly.
2. **Use Kubernetes server-side `metav1.Table` (`Accept: application/json;as=Table`)** — Declined. Server-side tables emit pre-formatted string cells without live `metrics.k8s.io` CPU/MEM columns, numeric sort values, interactive column picking, or `views.yaml` overrides.
3. **Store view preferences inside `kais.yaml` under `ui.views`** — Declined (locked **A5**). Writing from TUI into `kais.yaml` risks clobbering user comments and manual AI/MCP profiles; dedicated `~/.config/kais/views.yaml` matches `~/.config/k9s/views.yaml`.
4. **Reuse lowercase `w` contextually for Wide table mode** — Declined (locked **A1**). Milestone `009` (`5b37fd4`) already bound lowercase `w` in `FocusCanvas` to `ActionToggleWrap`; dedicated `W` (`shift+w`) keeps table wide mode unambiguous.
5. **Compute columns/metrics exclusively inside `internal/tui`** — Declined (locked **A3**). Putting the registry and enrichment in `pkg/engine` and `pkg/orchestrator` provides uniform behavior across `cmd/kais-tui`, `kais-cli`, and System 2 `list_resources`.
6. **Key `Orchestrator` cache by a single `lastTableSnapshot`** — Declined. Because `Model.handleCanvasEsc` pops same-`ViewKind` history locally without extra Dispatcher roundtrips (`model_test.go:670-679`), a single pointer goes stale after `Esc`; a bounded per-view snapshot map keyed by `(ctx, epoch, gvr, ns, allNS, isAudit)` plus explicit view-target flags on `:cols`/`:wide`/`:sort` keeps `Esc` 100% local AND consistent.

### 3.4 Data Models, Schemas & Go Contracts

#### A. YAML Schema for `~/.config/kais/views.yaml` and Read-Only `~/.config/k9s/views.yaml`

Both `kais` `views.yaml` and upstream `k9s` `views.yaml` (`reference/k9s/internal/config/views.go:77-78`, `schemas/views.json:4-23`) share the exact top-level `views:` structure:

```yaml
# ~/.config/kais/views.yaml (written atomically at mode 0600 by :cols save / S in OverlayColumns)
views:
  v1/pods:
    sortColumn: "CPU:desc"
    columns:
      - NAME
      - READY
      - STATUS
      - RESTARTS
      - CPU
      - MEM
      - AGE
      - NODE
      - "IMG:.spec.containers[0].image"
  v1/pods@kube-system:
    sortColumn: "NAME:asc"
    columns:
      - NAME
      - STATUS
      - IP
      - NODE
      - AGE
```

Validation & Parsing Rules (`kaiscore/pkg/config/views.go`):
- **Size & Document Guard**: Read at most `MaxViewsFileBytes + 1` (`65537` bytes, matching `internal/tui/theme.go:142-145`); reject files `> 65536` bytes. Decode with `yaml.NewDecoder`; reject trailing YAML documents (`second Decode != io.EOF`).
- **Strict vs Fallback Keys**: On `~/.config/kais/views.yaml`, enable `dec.KnownFields(true)` (`views`, `columns`, `sortColumn` only). On read-only legacy `~/.config/k9s/views.yaml`, tolerate additional `k9s` metadata fields, skip regex/wildcard `@<pattern>` namespace keys (containing `*`, `?`, `[`, `(`, `|`, `^`, `$`) with a non-fatal scrubbed warning, and load exact `<gvr>` and exact `<gvr>@<namespace>` keys cleanly.
- **Secret Allowlist & Validation**: Resolve key GVRs including short aliases (`v1/secrets`, `core/v1/secrets`, `secrets`, `secret`, `sec`) and wildcard `*`. Any custom column path on a Secret GVR (or any wildcard `*` custom path that violates the Secret allowlist) MUST pass `engine.IsAllowedSecretPath(path)` (`metadata.name`, `metadata.namespace`, `metadata.creationTimestamp`, `metadata.uid`, `metadata.resourceVersion`, `type`, `immutable`, and non-sensitive `metadata.labels.<key>` only). Invalid `views.yaml` entries or Secret violations fail closed cleanly with scrubbed warnings rather than aborting startup.

#### B. Pure-Go Engine Contracts (`kaiscore/pkg/engine`)

1. **Additive Types (`contracts.go`)**:
   ```go
   type TableColumn struct {
   	Name  string `json:"name"`
   	Key   string `json:"key"`
   	Align string `json:"align,omitempty"` // "" | "left" | "right"
   }

   type ColumnOption struct {
   	Name         string `json:"name"`
   	Key          string `json:"key"`
   	Align        string `json:"align,omitempty"`
   	Visible      bool   `json:"visible"`
   	Fixed        bool   `json:"fixed,omitempty"`
   	NeedsMetrics bool   `json:"needsMetrics,omitempty"`
   	CustomSpec   string `json:"customSpec,omitempty"`
   }

   type SortSpec struct {
   	Column    string `json:"column"`
   	Ascending bool   `json:"ascending"`
   }

   type TableMetadata struct {
   	ViewKey      string         `json:"viewKey,omitempty"` // optional fixed-view discriminator: "health" | "upgrade-check" | "dash-sre"
   	GVR          GVR            `json:"gvr"`
   	Namespace    string         `json:"namespace,omitempty"`
   	AllNS        bool           `json:"allNamespaces,omitempty"`
   	Customizable bool           `json:"customizable,omitempty"`
   	IsAudit      bool           `json:"isAudit,omitempty"`
   	HasMetrics   bool           `json:"hasMetrics,omitempty"`
   	Wide         bool           `json:"wide,omitempty"`
   	Sort         *SortSpec      `json:"sort,omitempty"`
   	Available    []ColumnOption `json:"available,omitempty"`
   }
   ```
   - `ViewSpec` gains additive `TableMeta *TableMetadata \`json:"tableMeta,omitempty"\``.
   - Fixed interactive pickers (`:ctx`, `:models`, `:policy`) keep `TableMeta == nil`. Fixed sortable diagnostic views (`:health`, `:upgrade-check`, `:dash sre`) set `TableMeta{ViewKey: "health"|"upgrade-check"|"dash-sre", Customizable: false, Sort: ...}` so `s`/`:sort` works cleanly via `SortDynamicTableView` without `c`/`W` or `tableSnapshots` key collisions.

2. **Formatters, Resolvers & Pure-Go Paths (`tables.go`, `table_registry.go`, `table_paths.go`)**:
   ```go
   type ResourceTableOptions struct {
   	Tier               RoutingTier
   	RouterMode         string
   	AllNamespaces      bool
   	HasNamespaceScope  bool // true when caller explicitly set single-NS vs all-NS
   	Namespace          string
   	Wide               bool
   	Columns            []string // explicit active column names or "HEADER:.path" specs
   	Sort               *SortSpec
   	Metrics            *MetricsSnapshot
   	Now                time.Time
   }

   type AuditTableOptions struct {
   	Wide    bool
   	Columns []string
   	Sort    *SortSpec
   	Now     time.Time
   }
   ```
   - `FormatResourceTable(title string, gvr GVR, docs []ResourceDoc, tier RoutingTier) *ViewSpec` sets `AllNamespaces: !IsClusterScopedGVR(gvr) && hasMultipleNamespaces(docs)` (so single-NS lists hide `NAMESPACE` per Decision A2/A3 while multi-NS lists include `NAMESPACE`), and callers with explicit flags (`Orchestrator`, `agent/tools.go`) call `FormatResourceTableWithOptions` with `AllNamespaces` explicitly populated.
   - `FormatResourceTableWithOptions(title string, gvr GVR, docs []ResourceDoc, opts ResourceTableOptions) *ViewSpec`: builds the resolved `ColumnDef` list (built-in + custom `HEADER:.path` specs), enforces the Secret allowlist dynamically at runtime whenever `isSecretGVR(gvr)`, strips `kubectl.kubernetes.io/last-applied-configuration` from any map copy traversed by custom paths, evaluates typed cell values + raw sort keys, sorts cleanly (with `"-"` / missing values always last regardless of direction), and populates `ViewSpec.TableMeta`.
   - `FormatAuditTableWithOptions(activeCtx string, rows []AuditSummaryRow, subtitleWarnings []string, opts AuditTableOptions) *ViewSpec`: builds compact `:audit` (`AGE, ID, ACTION, TARGET, DECISION, UNDO`), wide (`+TIME, CONTEXT, MODEL`), custom column visibility, and typed chronological sorting.
   - `SortDynamicTableView(view *ViewSpec, sort SortSpec) *ViewSpec`: sorts already-built fixed sortable tables (`:health`/`:upgrade-check`/`:dash sre` on severity/string/numeric columns) and updates `view.TableMeta.Sort`.
   - `ViewNeedsMetrics(gvr GVR, allNS, wide bool, customCols []string) bool`: reports before `List` whether any active resolved column has `NeedsMetrics == true`.
   - Custom path security & evaluator (`table_paths.go`):
     - `ParseCustomColumnSpec(spec string) (header, path string, err error)`
     - `IsBlockedSecretPath(path string) bool` — trims whitespace, collapses repeated leading dots, unquotes/normalizes bracket segments, and blocks root `""`/`.` , `data`, `stringdata`, `metadata`, `metadata.annotations`, and `last-applied-configuration` (exact or child paths).
     - `IsAllowedSecretPath(path string) bool` — allowlist permitting ONLY `metadata.name`, `metadata.namespace`, `metadata.creationtimestamp`, `metadata.uid`, `metadata.resourceversion`, `type`, `immutable`, and non-sensitive `metadata.labels.<key>`.
     - `EvalFieldPath(doc ResourceDoc, path string) string` — checks `doc.Labels` directly for `metadata.labels.<key>` and `doc.Annotations` directly for `metadata.annotations.<key>` (even when `doc.Raw == nil` and supporting dotted keys such as `metadata.annotations.example.com/foo` / `metadata.labels.app.kubernetes.io/part-of`, minus `kubectl.kubernetes.io/last-applied-configuration`), and traverses nested `doc.Raw` maps and `[]any` slices with non-negative integer `[N]` indices. Missing or OOB values return `""` (rendered as `"-"`).
     - Pure-Go quantity & age helpers: `parseQuantityMilliCPU(raw string) (int64, bool)`, `parseQuantityBytes(raw string) (int64, bool)`, `effectiveCreatedAt(doc ResourceDoc) time.Time` (fallback from `doc.CreatedAt` to `metadata.creationTimestamp`).
     - Pod `%CPU/R`, `%CPU/L`, `%MEM/R`, `%MEM/L` sum container usage across containers and compute against summed non-zero container requests/limits (`"-"` if total request/limit is `0` or no container has request/limit); Node `%CPU` and `%MEM` read `NodeMetrics.CPUAllocatableMilli`/`MemoryAllocatableBytes` with fallback to `doc.Raw["status"]["allocatable"]`, emitting `"-"` when allocatable is `0`.

#### C. Config Persistence API (`kaiscore/pkg/config`)

New file `kaiscore/pkg/config/views.go` + updates to `config.go` & `loader.go`:
- `Config` adds `ConfigDir string` (set by `Load` to `resolveKaisConfigDir(opts.ConfigDir)`).
- Export `func DefaultConfigDir() string { return resolveKaisConfigDir("") }` so callers without a loaded `Config` resolve `$KAIS_CONFIG_DIR` -> `$XDG_CONFIG_HOME/kais` -> `~/.config/kais` consistently.
- `ViewSetting` & `ViewsConfig` (`Columns []string`, `SortColumn string`, `Views map[string]ViewSetting`).
- `func LoadViews(path string) (*ViewsConfig, []string, error)` (strict mode) & `func loadViewsWithOptions(path string, strict bool) (*ViewsConfig, []string, error)` enforcing `64 KiB + 1` byte max size, single YAML document, and Secret allowlist filtering.
- `func LoadEffectiveViews(cfg *Config) (kaisViews, k9sViews *ViewsConfig, warnings []string)`
- `ValidateViewsConfig` strips any `@<namespace>` suffix before resolving Secret GVRs/`*` (so `v1/secrets@prod`, `sec@default`, and `*@kube-system` never bypass Secret validation) and accepts `"audit"` cleanly for `:cols --audit save`.
- `func SaveViewsAtomic(configDir string, cfg *ViewsConfig) error` (`0700` dir, `os.CreateTemp`, `0600` chmod, `os.Rename`)
- `func ResolveViewSetting(gvrKey, namespace string, kaisViews, k9sViews *ViewsConfig) (ViewSetting, bool)`

#### D. K8s Metrics & Discovery Alias Parity (`kaiscore/pkg/k8s`)

- `kaiscore/pkg/k8s/direct.go` (`(*DirectReader).Metrics`): run `podMetricsGVR` and `nodeMetricsGVR` fetches without aborting node metrics on pod metrics error/timeout; set `snap.Available = true` and call `d.metricsRing.Push(*snap)` whenever either pod or node metrics succeed. (When pod list fails, preserve partial `DegradedReason` while keeping node metrics available.)
- `kaiscore/pkg/k8s/discovery.go` (`defaultAliasMap`): keep `"ep"`, `"endpoint"`, `"endpoints"` mapped to `engine.GVREndpoints`, map `"eps"`, `"endpointslice"`, `"endpointslices"` to `engine.GVREndpointSlices`, and ensure full plural/singular coverage matching `internal/tui/commands.go` (`pvc`, `persistentvolumeclaim`, `persistentvolumeclaims`, `pv`, `persistentvolume`, `persistentvolumes`, `crd`, `crds`, `customresourcedefinition`, `customresourcedefinitions`).

#### E. Orchestrator Caching, Bounded Metrics & Tier-0 Dispatch (`kaiscore/pkg/orchestrator`)

- Add `ViewsConfig *config.ViewsConfig`, `K9sViews *config.ViewsConfig`, `ViewsDir string` to `Dependencies` (defensively cloning `ViewsConfig` in `New`).
- Track `metricsServerKnown` / `metricsServerAvailable` inside `refreshServerVersionIfNeeded` regardless of whether `caps.ServerVersion` is empty or populated, preserving exact single-`Capabilities` call per `(ctxName, epoch)` (`capCountingReader` parity).
- Store per-view cached snapshots (`tableSnapshots map[tableSnapshotKey]*tableSnapshot`, capped at `50` LRU entries matching `maxViewHistory`, cleared on `SwitchContext` / stale `contextEpoch`) keyed by `(gvr, namespace, allNS, isAudit)`.
- Tier-0 `:po`/`:no`/resource/`:ns` runs `reader.List` and (only when `ViewNeedsMetrics` is true AND `!(metricsServerKnown && !metricsServerAvailable)`) `reader.Metrics(WithTimeout(ctx, 1500*time.Millisecond), listNS)` concurrently.
- Intercept `:cols`, `:sort`, and `:wide` in `handleLocalOrCLI` BEFORE `parseCommand` (around `orchestrator.go:640-662`) so `-<col>` tokens in `:cols -node` are never swallowed by `router_tier0.go`, and update `parseAuditArgs` to accept `--wide`, `--sort <col[:asc|:desc]>`, and `--cols <spec>` across both `:audit` and `:undo --list` paths!
- Support target-view scoping flags (`--gvr <gvr>`, `--ns <ns>`, `--all-ns`, `--audit`) on `:cols`, `:sort`, and `:wide` so TUI re-customizations after `Esc` always target `m.currentView.TableMeta`'s exact snapshot without extra `List` RPCs (while falling back cleanly to the most recent snapshot for manual `:` typing).
- `:cols save` validates against Secret allowlist, persists via `config.SaveViewsAtomic` (`ViewsDir` -> `config.DefaultConfigDir()` fallback), updates in-memory `ViewsConfig`, and returns the re-rendered view.
- `kaiscore/pkg/agent/tools.go`: `list_resources` calls `engine.FormatResourceTableWithOptions(..., AllNamespaces: ns == "" && !engine.IsClusterScopedGVR(gvr))` with zero `Metrics` RPC overhead and runs `d.scrubber.ScrubText` across all returned row cells (`rows`) so Secrets/sensitive labels cannot leak to System 2.

#### F. Headless `kais-cli` Parity (`kaiscore/cmd/kais-cli`)

- Add `allNamespaces bool` (`-A` / `--all-namespaces`) to `globalFlags` in `kaiscore/cmd/kais-cli/root.go`; reject `-n` combined with `-A`. When listing resources, normalize `-n all` and `-n -` consistently (`normNS := normalizeCLINamespace(flags.namespace)`) so `AllNamespaces = normNS == ""` (`-n prod` hides `NAMESPACE` per A3; `-A`, `-n all`, `-n -`, or empty `-n` shows `NAMESPACE`).
- Register aliased resource subcommands (`po`/`pods`, `no`/`nodes`, `deploy`/`deployments`, `svc`/`services`, `ev`/`events`, `sts`/`statefulsets`, `ds`/`daemonsets`, `rs`/`replicasets`, `job`/`jobs`, `cj`/`cronjobs`, `ing`/`ingresses`, `eps`/`endpointslices`, `netpol`/`networkpolicies`, `cm`/`configmaps`, `sec`/`secrets`, `pvc`/`persistentvolumeclaims`, `pv`/`persistentvolumes`, `hpa`/`horizontalpodautoscalers`, `pdb`/`poddisruptionbudgets`, `ns`/`namespaces`, `crd`/`crds`) plus `get <kind>` using one table-driven Cobra registration helper, sharing `--wide`, `--sort`, and `--cols`.
- Add `--wide`, `--sort`, and `--cols` flags to `auditCmd` (`audit.go` / `root.go`), forwarding them cleanly to `:audit ...` in `Orchestrator`.
- Load views via `config.LoadEffectiveViews(cfg)` in `buildOrch`, surfacing non-fatal view warnings to `deps.stderr` and passing `ViewsConfig`, `K9sViews`, `ViewsDir` to `orchestrator.Dependencies`.
- Update `kaiscore/cmd/kais-cli/format.go`: right-align `tabwriter` or pre-padded cells for columns with `Align == "right"` in table output (or render header sort suffix ` ▲`/` ▼` when `ViewSpec.TableMeta != nil && ViewSpec.TableMeta.Sort != nil`) without corrupting `--format json` (`ViewSpec` JSON unchanged).

#### G. TUI Controls, Alignment, Coloring & `OverlayColumns` (`internal/tui` & `cmd/kais-tui`)

1. **`internal/tui/keymap.go`**:
   - Add `OverlayColumns` (`OverlayKind`), `ActionOpenColumns`, `ActionToggleWide`, `ActionCycleSort` (`KeyAction`), `OpenColumns` (`c`), `ToggleWide` (`W`, `shift+w`), `CycleSort` (`s`), `resolveColumnsOverlayKey` (`Ctrl-C`, `Esc`/`c`/`q` close, `Up`/`k`/`Down`/`j` cursor, `Space` toggle, `J`/`K` reorder, `Enter` apply, `S` save, `R` reset), and 1 compact binding under `Inspection` (`key.NewBinding(key.WithKeys("c", "W", "s"), key.WithHelp("c/W/s", "cols / wide / sort"))`), giving `HelpSections` **`40/40`** body lines cleanly within `views_test.go:1585`.
2. **`internal/tui/commands.go`**:
   - Add `:pvc`, `:pv`, `:eps`, `:netpol`, `:crd` (`CategoryResources`) and `:cols`, `:sort` (`CategoryWorkspace`) to `commandSpecs`.
3. **`internal/tui/views.go` & `overlay.go`**:
   - Include indicator width (`+2` on sorted column) inside `computeTableLayout` before truncating headers; preserve clean column key/name passed to `classifyColRole`; right-align when `col.Align == "right"`; render `▲`/`▼` on active sort header.
   - Add `rolePercentUsage` (`>=90%` crit, `>=75%` warn, `-` muted) and `roleAllowed` (`0` crit, `>0` ok); ensure `-` metric cells render muted even when row severity is set; update `normalizeResourceTitleBase` for `pvc`/`persistentvolumeclaims`, `"eps"`/`"endpointslice"`, and `crd`/`customresourcedefinitions`.
   - Render `OverlayColumns` via `renderOverlayBox` (`[x]`/`[ ]`, `(fixed)`, `(metrics)`, `[Space] toggle  [J/K] move  [Enter] apply  [S] save  [R] reset`, `Save target: ~/.config/kais/views.yaml`).
4. **`internal/tui/model.go` & `cmd/kais-tui/root.go`**:
   - Handle `ActionOpenColumns`, `ActionToggleWide`, `ActionCycleSort` cleanly on customizable tables (`view.TableMeta != nil && view.TableMeta.Customizable`; `s` also works when `view.TableMeta != nil` for sortable fixed views).
   - Mark both hotkey (`W`, `s`, `c`) and manual colon (`:cols`, `:sort`, `:wide`) dispatches from `dispatchColonCommand` as in-place table updates (`pushHistory: false`, injecting active `TableMeta` scope) so `applyView` preserves `m.originCmd`, `m.originTarget`, and `m.activeFilter`, and remaps cursor position by matching the previously selected `TableRow.ID` rather than raw integer index.
   - `OverlayColumns` `S` sends `:cols --gvr ... [--ns ...|-A|--audit] save --columns <draft>` atomically so edited draft columns apply AND persist immediately.
   - `cmd/kais-tui/root.go` wires `LoadEffectiveViews(cfg)` warnings and `Dependencies.{ViewsConfig, K9sViews, ViewsDir: cfg.ConfigDir}`.
5. **Existing Contract Tests Migrating With New Defaults**:
   - Explicitly update column expectations in `kaiscore/pkg/engine/tables_test.go` (`L98,139,163,193,213,225`), `kaiscore/pkg/orchestrator/orchestrator_test.go` (`L377,385,396,1577`), `kaiscore/pkg/agent/agent_test.go` (`L508`), and `kaiscore/cmd/kais-cli/cli_test.go` (`L374`) to match the 7-column single-NS `:po`, 7-column `:no`, 6-column `:audit`, and single-NS `:deploy` contracts.

### 3.5 Prebaked 21-View + Audit Catalog & Formatting Contracts

`[NS]` = shown automatically in `-A` (all namespaces) scope and hidden in single-namespace scope unless pinned via `views.yaml` or `c` picker.

| View (`GVR` / Cmd) | Default Columns | Wide (`W`) Adds / Extra Picker Pool | Default Sort |
| :--- | :--- | :--- | :--- |
| `:po` (`v1/pods`) | `[NS], NAME, READY, STATUS, RESTARTS, CPU, MEM, AGE` | **Wide:** `%CPU/L, %MEM/L, IP, NODE` · **Pool:** `%CPU/R, %MEM/R, QOS, SA` | `NAME:asc` |
| `:no` (`v1/nodes`) | `NAME, STATUS, ROLES, CPU, MEM, VERSION, AGE` | **Wide:** `%CPU, %MEM, TAINTS, INTERNAL-IP` · **Pool:** `PODS, OS-IMAGE, ARCH` | `NAME:asc` |
| `:deploy` (`apps/v1/deployments`) | `[NS], NAME, READY, UP-TO-DATE, AVAILABLE, AGE` | **Wide:** `IMAGES, STRATEGY` · **Pool:** `SELECTOR` | `NAME:asc` |
| `:sts` (`apps/v1/statefulsets`) | `[NS], NAME, READY, AGE` | **Wide:** `SERVICE, IMAGES` · **Pool:** `SELECTOR` | `NAME:asc` |
| `:ds` (`apps/v1/daemonsets`) | `[NS], NAME, DESIRED, CURRENT, READY, AVAILABLE, AGE` | **Wide:** `UP-TO-DATE, NODE-SELECTOR` · **Pool:** `IMAGES` | `NAME:asc` |
| `:rs` (`apps/v1/replicasets`) | `[NS], NAME, DESIRED, CURRENT, READY, AGE` | **Wide:** `OWNER, IMAGES` · **Pool:** `SELECTOR` | `NAME:asc` |
| `:job` (`batch/v1/jobs`) | `[NS], NAME, STATUS, COMPLETIONS, DURATION, AGE` | **Wide:** `ACTIVE, FAILED, IMAGES` | `AGE:asc` |
| `:cj` (`batch/v1/cronjobs`) | `[NS], NAME, SCHEDULE, SUSPEND, ACTIVE, LAST-RUN, AGE` | **Wide:** `CONCURRENCY, IMAGES` | `NAME:asc` |
| `:svc` (`v1/services`) | `[NS], NAME, TYPE, CLUSTER-IP, EXTERNAL-IP, PORTS, AGE` | **Wide:** `SELECTOR, SESSION-AFFINITY` | `NAME:asc` |
| `:ing` (`networking.k8s.io/v1/ingresses`) | `[NS], NAME, CLASS, HOSTS, ADDRESS, PORTS, AGE` | **Wide:** `TLS, BACKENDS` | `NAME:asc` |
| `:eps` (`discovery.k8s.io/v1/endpointslices`) | `[NS], NAME, ADDR-TYPE, PORTS, ENDPOINTS, AGE` | **Wide:** `SERVICE, READY/TOTAL` | `NAME:asc` |
| `:netpol` (`networking.k8s.io/v1/networkpolicies`) | `[NS], NAME, POD-SELECTOR, TYPES, AGE` | **Wide:** `INGRESS-RULES, EGRESS-RULES` | `NAME:asc` |
| `:ev` (`v1/events`) | `[NS], LAST-SEEN, TYPE, REASON, OBJECT, COUNT, MESSAGE` | **Wide:** `FIRST-SEEN, SOURCE, SUBOBJECT` | `LAST-SEEN:asc` |
| `:cm` (`v1/configmaps`) | `[NS], NAME, DATA, AGE` | **Wide:** `IMMUTABLE, KEYS` | `NAME:asc` |
| `:sec` (`v1/secrets`) | `[NS], NAME, TYPE, DATA, AGE` | **Wide:** `IMMUTABLE` *(strict Secret allowlist enforced)* | `NAME:asc` |
| `:pvc` (`v1/persistentvolumeclaims`) | `[NS], NAME, STATUS, VOLUME, CAPACITY, STORAGECLASS, AGE` | **Wide:** `ACCESS-MODES, VOLUME-MODE` | `NAME:asc` |
| `:pv` (`v1/persistentvolumes`) | `NAME, CAPACITY, ACCESS, RECLAIM, STATUS, CLAIM, AGE` | **Wide:** `STORAGECLASS, REASON, VOLUME-MODE` | `NAME:asc` |
| `:hpa` (`autoscaling/v2/horizontalpodautoscalers`) | `[NS], NAME, REFERENCE, TARGETS, MIN/MAX, REPLICAS, AGE` | **Wide:** `CONDITIONS` | `NAME:asc` |
| `:pdb` (`policy/v1/poddisruptionbudgets`) | `[NS], NAME, MIN-AVAIL, MAX-UNAVAIL, ALLOWED, HEALTHY, AGE` | **Wide:** `EXPECTED, SELECTOR` | `NAME:asc` |
| `:ns` (`v1/namespaces`) | `NAME, STATUS, AGE` | **Wide:** `LABELS` | `NAME:asc` |
| `:crd` (`apiextensions.k8s.io/v1/customresourcedefinitions`) | `NAME, GROUP, KIND, SCOPE, AGE` | **Wide:** `VERSIONS, SHORTNAMES` | `NAME:asc` |
| Generic / CRDs (`*`) | `[NS], NAME, KIND, STATUS, AGE` | Custom dotted/indexed paths via `views.yaml` | `NAME:asc` |
| `:audit` | `AGE, ID, ACTION, TARGET, DECISION, UNDO` | **Wide:** `TIME, CONTEXT, MODEL` | `AGE:asc` |

Formatting Rules:
- Durations (`AGE`, `DURATION`, `LAST-RUN`, `LAST-SEEN`, `FIRST-SEEN`): `45s`, `12m`, `3h`, `5d`, or `-` when unset.
- CPU: integer millicores (`42m`), or `-` when unavailable; Memory: `Ki`/`Mi`/`Gi` compact (`118Mi`, `2Gi`), or `-` when unavailable.
- Numeric & duration columns set `TableColumn.Align = "right"`.

---

## 4. Policy, Security & Quality Constraints

- [ ] **Secret Field Allowlist & Stripping**: `IsAllowedSecretPath`, `ValidateViewsConfig`, `:cols`, `FormatResourceTableWithOptions`, and System 2 `list_resources` strictly limit Secrets to non-sensitive metadata and key counts (`DATA`), stripping `kubectl.kubernetes.io/last-applied-configuration` and scrubbing sensitive cell values.
- [ ] **Input & YAML Validation**: `LoadViews` enforces a `65536`-byte limit (`64 KiB + 1` check), single YAML document validation, `KnownFields(true)` on `kais` `views.yaml`, and atomic `0600` writes exclusively to `<kaisConfigDir>/views.yaml`.
- [ ] **Terminal Sanitization**: All extracted values and custom headers run through `SanitizeInline` / `StripNonSGR` before terminal output.
- [ ] **Architectural Firewalls**: Zero `.golangci.yml` `depguard` relaxations; zero `k8s.io/*` imports in `kaiscore/pkg/engine`; zero TUI imports in `kaiscore/**`; zero `pkg/k8s` / `pkg/agent` imports in `internal/tui/**`.
- [ ] **Performance & Help Budget**: Zero `Metrics` RPCs when no active column needs metrics or `ServerCapabilities.MetricsServer == false` (cached); concurrent `1.5s` cap; `O(visible height)` layout sampling; `HelpSections` stays `40/40` body lines.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `research` Spec Adversarial Reviewer (`Verdict: APPROVED` in Round 2 — 0 confirmed Blockers remaining; Round 1 Blockers 1–4 closed)
- **Confirmed Tier-2 Validation Carry-Over Targets for Stage 3 Plan**:
  1. `LoadViews` exact `64 KiB` boundary & multi-doc YAML rejection (`TestLoadViewsExact64KiBBoundaryAndTrailingYAMLDoc`).
  2. Empty `ServerVersion` caching `MetricsServer: false` + `capCountingReader` parity (`TestOrchestratorMetricsServerFalseCachedWithEmptyVersionAndCapCountParity`) and `DirectReader.Metrics` independent Pod/Node fetches + `MetricsRing` push (`TestDirectReaderMetricsPodTimeoutOrRBACPreservesNodeMetricsAndRing`).
  3. Header sort indicator `+2` width budget, right alignment, and muted `"-"` dash precedence (`TestRenderDynamicTableSortIndicatorWidthRightAlignAndMutedDash`).
  4. Keymap collision matrix with `c`/`W`/`s`/`OverlayColumns` and exact `40/40` Help body line ceiling (`TestKeyMapColumnsWideSortAndOverlayMatrix`, `TestRenderHelpOverlayExact40LineCeiling`).
  5. `Config.ConfigDir` propagation, `DefaultConfigDir()`, and `SaveViewsAtomic` isolation (`TestConfigLoadEffectiveViewsAndSaveViewsAtomicRespectsConfigDir`), plus `@namespace` Secret suffix blocking & `"audit"` save key (`TestViewsConfigRejectsSecretPathsWithNamespaceSuffixAndSavesAuditView`).
  6. `EvalFieldPath` nil `doc.Raw` Labels/Annotations lookup & OOB safety (`TestEvalFieldPathNilRawLabelsAnnotationsAndOOBSafety`), `:audit`/`:undo --list` parity (`TestOrchestratorAuditCompactWideSortAndUndoListParity`), and CLI `-n all`/`-n -` scope parity (`TestCLINSAllAndDashMirrorAllNamespacesColumnVisibility`).
  7. Pod partial/zero limits & `parseQuantity*` edge cases (`TestParseQuantitiesAndPercentUsageZeroAndPartialLimits`), manual `:cols`/`:sort`/`:wide` in-place preservation (`TestModelColonColsSortWidePreserveOriginCmdFilterAndCursor`), and `FormatPaneTitle` coverage across all 21 aliased resources (`TestFormatPaneTitleCoversAll21AliasedResources`).
- **Sign-off**: [x] Approved by @cc4i on 2026-12-06
- **Ready for Stage 3 (Build)**: [`docs/plans/2026-12-06-customizable-table-columns-views-plan.md`](../plans/2026-12-06-customizable-table-columns-views-plan.md)
