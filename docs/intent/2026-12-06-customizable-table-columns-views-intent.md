---
slug: customizable-table-columns-views
kind: intent
status: accepted
---

# Intent: Customizable Resource Table Columns, Prebaked Views & User Preferences (Milestone 011)

**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Accepted (2026-12-06)  
**Target Milestone**: v0.2-generative-tui-and-sre (`011` — Customizable Table Columns, Prebaked Views & `views.yaml` Preferences)

---

## 1. Problem Statement

Left-pane resource tables in `cmd/kais-tui` and `kais-cli` use rigid, hardcoded column definitions that cover only 4 Kubernetes kinds, omit operational signals such as `AGE`, `CPU`, and `MEM`, waste horizontal split-pane width, and offer no runtime customization or persisted preferences.

- **Current State**:
  1. **Only 4 Kubernetes kinds have dedicated columns**: `FormatResourceTable` in `kaiscore/pkg/engine/tables.go` hardcodes fixed columns for `pods` (`NAMESPACE, NAME, READY, STATUS, RESTARTS, NODE`), `nodes` (`NAME, STATUS, ROLES, VERSION`), `deployments` (`NAMESPACE, NAME, READY, UP-TO-DATE, AVAILABLE`), and `services` (`NAMESPACE, NAME, TYPE, CLUSTER-IP, PORTS`).
  2. **17 aliased resources fall back to an uninformative generic table**: All other built-in aliases registered in `internal/tui/commands.go` and `kaiscore/pkg/k8s/discovery.go` (`ev`, `sts`, `ds`, `rs`, `job`, `cj`, `ing`, `eps`, `netpol`, `cm`, `sec`, `pvc`, `pv`, `hpa`, `pdb`, `ns`, `crd`) plus custom CRDs fall back to `[NAMESPACE,] NAME, KIND, STATUS`. Because `genericStatus` reads only `status.phase`, almost every non-Pod object prints `-` for `STATUS`, making `:ev`, `:hpa`, `:pdb`, `:sts`, `:ds`, `:job`, `:cj`, `:ing`, `:cm`, and `:sec` largely unusable at a glance.
  3. **No `AGE`, `CPU`, or `MEM` columns despite backend readiness**: `DirectReader` already populates `ResourceDoc.CreatedAt` (`kaiscore/pkg/k8s/direct.go`) and implements `DirectReader.Metrics` (`metrics.k8s.io/v1beta1` `PodMetrics` and `NodeMetrics` + `MetricsRing`), while `internal/tui/views.go` already defines column role styling and width floors for `AGE`. However, Tier-0 listing in `kaiscore/pkg/orchestrator/orchestrator.go` calls only `reader.List`, so zero resource views surface `AGE`, `CPU`, or `MEM`.
  4. **Wasted horizontal space in single-namespace scope**: Single-namespace views (such as `Pods (kube-system)`) still repeat `NAMESPACE` on every row, consuming 12–20 columns inside the default 62% left split pane and truncating pod names.
  5. **Cramped `:audit` layout**: `:audit` (`kaiscore/pkg/orchestrator/orchestrator.go`) renders 8 columns (`TIME, ID, CONTEXT, ACTION, TARGET, DECISION, MODEL, UNDO`), duplicating the active `CONTEXT` already shown in the view subtitle and squeezing `TARGET`.
  6. **No TUI controls or preference loader**: `internal/tui` (`keymap.go`, `commands.go`, `model.go`) and `kaiscore/pkg/config` (`UIConfig`) lack column toggling, wide-view mode, column sorting, and saved view settings. `discoverK9sFallbackReadOnly` (`kaiscore/pkg/config/loader.go`) already detects `~/.config/k9s/views.yaml` into `FallbackPaths.ViewsFile`, yet nothing parses or applies it.
- **User Pain / Friction**: SREs inspecting pods or nodes cannot see live CPU, memory, or age directly in `:po` / `:no` without switching to `:dash compute` or `:perf <target>`, cannot tailor displayed columns to their screen width or incident focus, and cannot rely on `:ev` or workload/storage views during triage.
- **Impact & Urgency**: Backlog TUI and CLI usability milestone directly improving triage speed, split-pane readability, and operational parity with `k9s` while preserving `kaiscore` isolation and redaction guarantees.

---

## 2. Proposed Outcome

### 2.1 Declarative Pure-Go Column Registry (`kaiscore/pkg/engine`)
- Replace the hardcoded `switch` in `kaiscore/pkg/engine/tables.go` with a pure-Go `ColumnDef` registry (`Name`, `Key`, `Align`, `Default`, `Wide`, `NeedsMetrics`, `Extract(doc, metrics, now)`, `SortVal(doc, metrics, now)`) shared uniformly by `cmd/kais-tui`, `kais-cli`, and System 2 `list_resources`.
- Support optional custom field and label path columns (`k9s`-style `HEADER:.spec.nodeName`, `IMG:.spec.containers[0].image`, or `APP:metadata.labels.app` — dotted paths plus integer array indexing `[N]`) evaluated purely in Go over `ResourceDoc.Raw` and `ResourceDoc.Labels`, with a hard redaction block rejecting `.data` and `.stringData` on `v1/secrets` (**Decision A4**).

### 2.2 Cross-View Prebaked UX Rules
1. **Auto-hide `NAMESPACE` in single-namespace scope (CLI + TUI parity)**: Include `NAMESPACE` automatically in `-A` (all namespaces) scope and omit `NAMESPACE` in single-namespace scope across both `cmd/kais-tui` and `kais-cli` (unless explicitly pinned in `views.yaml`) (**Decision A3**). Move `NODE` on single-namespace `:po` into Wide (`W`) and the `c` picker so compact `:po` renders 7 columns (`NAME, READY, STATUS, RESTARTS, CPU, MEM, AGE`) without truncating pod names in the 62% split pane (**Decision A2**).
2. **Non-blocking demand-driven metrics**: Query `DirectReader.Metrics` concurrently with `reader.List` under a bounded `1.5s` timeout only when at least one active column has `NeedsMetrics == true`; skip immediately when cached `ServerCapabilities.MetricsServer == false`; render `-` in muted style when metrics are unavailable, timed out, or RBAC-denied without failing the table.
3. **Typed sorting & SRE-first defaults**: Sort numeric and timestamp columns (`CPUMilli`, `MemoryBytes`, `CreatedAt`, `restartCount`, `count`, event `lastTimestamp`) using raw values instead of formatted strings. Default sort is `NAME:asc` (or `NAMESPACE,NAME:asc`), except `:ev` (`LAST-SEEN:asc`, newest first) and `:job` (`AGE:asc`, newest first).
4. **Compact formatting & semantic coloring**: Right-align numeric and duration columns (`RESTARTS`, `CPU`, `MEM`, `%*`, `COUNT`, `DATA`, `REPLICAS`, `AGE` formatted as `45s`/`12m`/`3h`/`5d`, `CPU` in `m`, `MEM` in `Mi`/`Gi`). Threshold-color `%CPU/L` and `%MEM/L` (`>=75%` warning, `>=90%` critical), Event `Warning` rows yellow, PDB `ALLOWED=0` red, and saturated HPAs (`REPLICAS>=MAX`) warning.

### 2.3 Prebaked Column Catalog

`[NS]` = automatically shown in `-A` (all namespaces) scope and hidden in single-namespace scope (overridable in `views.yaml` or the `c` picker).

#### Kubernetes Resource Views (21 Aliased Resources + Generic Fallback)

| View (`:cmd` / GVR) | Prebaked Default Columns | Wide Mode Adds / Extra Picker Pool | Default Sort |
| :--- | :--- | :--- | :--- |
| **`:po`** (`v1/pods`) | `[NS], NAME, READY, STATUS, RESTARTS, CPU, MEM, AGE` | **Wide:** `%CPU/L, %MEM/L, IP, NODE` · **Pool:** `%CPU/R, %MEM/R, QOS, SA` | `NAME:asc` |
| **`:no`** (`v1/nodes`) | `NAME, STATUS, ROLES, CPU, MEM, VERSION, AGE` | **Wide:** `%CPU, %MEM, TAINTS, INTERNAL-IP` · **Pool:** `PODS, OS-IMAGE, ARCH` | `NAME:asc` |
| **`:deploy`** (`apps/v1/deployments`) | `[NS], NAME, READY, UP-TO-DATE, AVAILABLE, AGE` | **Wide:** `IMAGES, STRATEGY` · **Pool:** `SELECTOR` | `NAME:asc` |
| **`:sts`** (`apps/v1/statefulsets`) | `[NS], NAME, READY, AGE` | **Wide:** `SERVICE, IMAGES` · **Pool:** `SELECTOR` | `NAME:asc` |
| **`:ds`** (`apps/v1/daemonsets`) | `[NS], NAME, DESIRED, CURRENT, READY, AVAILABLE, AGE` | **Wide:** `UP-TO-DATE, NODE-SELECTOR` · **Pool:** `IMAGES` | `NAME:asc` |
| **`:rs`** (`apps/v1/replicasets`) | `[NS], NAME, DESIRED, CURRENT, READY, AGE` | **Wide:** `OWNER, IMAGES` · **Pool:** `SELECTOR` | `NAME:asc` |
| **`:job`** (`batch/v1/jobs`) | `[NS], NAME, STATUS, COMPLETIONS, DURATION, AGE` | **Wide:** `ACTIVE, FAILED, IMAGES` | `AGE:asc` |
| **`:cj`** (`batch/v1/cronjobs`) | `[NS], NAME, SCHEDULE, SUSPEND, ACTIVE, LAST-RUN, AGE` | **Wide:** `CONCURRENCY, IMAGES` | `NAME:asc` |
| **`:svc`** (`v1/services`) | `[NS], NAME, TYPE, CLUSTER-IP, EXTERNAL-IP, PORTS, AGE` | **Wide:** `SELECTOR, SESSION-AFFINITY` | `NAME:asc` |
| **`:ing`** (`networking.k8s.io/v1/ingresses`) | `[NS], NAME, CLASS, HOSTS, ADDRESS, PORTS, AGE` | **Wide:** `TLS, BACKENDS` | `NAME:asc` |
| **`:eps`** (`discovery.k8s.io/v1/endpointslices`) | `[NS], NAME, ADDR-TYPE, PORTS, ENDPOINTS, AGE` | **Wide:** `SERVICE, READY/TOTAL` | `NAME:asc` |
| **`:netpol`** (`networking.k8s.io/v1/networkpolicies`) | `[NS], NAME, POD-SELECTOR, TYPES, AGE` | **Wide:** `INGRESS-RULES, EGRESS-RULES` | `NAME:asc` |
| **`:ev`** (`v1/events`) | `[NS], LAST-SEEN, TYPE, REASON, OBJECT, COUNT, MESSAGE` | **Wide:** `FIRST-SEEN, SOURCE, SUBOBJECT` | `LAST-SEEN:asc` |
| **`:cm`** (`v1/configmaps`) | `[NS], NAME, DATA, AGE` | **Wide:** `IMMUTABLE, KEYS` | `NAME:asc` |
| **`:sec`** (`v1/secrets`) | `[NS], NAME, TYPE, DATA, AGE` | **Wide:** `IMMUTABLE` *(values permanently blocked)* | `NAME:asc` |
| **`:pvc`** (`v1/persistentvolumeclaims`) | `[NS], NAME, STATUS, VOLUME, CAPACITY, STORAGECLASS, AGE` | **Wide:** `ACCESS-MODES, VOLUME-MODE` | `NAME:asc` |
| **`:pv`** (`v1/persistentvolumes`) | `NAME, CAPACITY, ACCESS, RECLAIM, STATUS, CLAIM, AGE` | **Wide:** `STORAGECLASS, REASON, VOLUME-MODE` | `NAME:asc` |
| **`:hpa`** (`autoscaling/v2/horizontalpodautoscalers`) | `[NS], NAME, REFERENCE, TARGETS, MIN/MAX, REPLICAS, AGE` | **Wide:** `CONDITIONS` | `NAME:asc` |
| **`:pdb`** (`policy/v1/poddisruptionbudgets`) | `[NS], NAME, MIN-AVAIL, MAX-UNAVAIL, ALLOWED, HEALTHY, AGE` | **Wide:** `EXPECTED, SELECTOR` | `NAME:asc` |
| **`:ns`** (`v1/namespaces`) | `NAME, STATUS, AGE` | **Wide:** `LABELS` | `NAME:asc` |
| **`:crd`** (`apiextensions.k8s.io/v1/customresourcedefinitions`) | `NAME, GROUP, KIND, SCOPE, AGE` | **Wide:** `VERSIONS, SHORTNAMES` | `NAME:asc` |
| **Generic / Other CRDs** (`*`) | `[NS], NAME, KIND, STATUS, AGE` *(with `status.conditions[type=Ready]` fallback)* | Custom field/label paths via `views.yaml` | `NAME:asc` |

#### Operational, Cockpit & Control Views

| View | Column Behavior | Mode |
| :--- | :--- | :--- |
| **`:audit`** | **Compact default:** `AGE, ID, ACTION, TARGET, DECISION, UNDO` · **Wide adds:** `TIME, CONTEXT, MODEL` | Compact + Wide + Sort (`s`) |
| **`:health` / `:upgrade-check` / `:dash sre`** | `SEVERITY, ANALYZER, RESOURCE, TITLE, MESSAGE` | Fixed columns + Sort (`s`) |
| **`:dash compute`** | `WORKLOAD, CFS_THROTTLE%, MEM_HEADROOM%, OOM_24H, HPA_SAT%, PDB` | Fixed (worst-first) |
| **`:dash net`** | `SEV, KIND, RESOURCE, DIAGNOSIS, DETAIL` | Fixed (paired with DAG) |
| **`:ctx` / `:models` / `:policy`** | Existing 4-to-6-column interactive picker contracts | Fixed |
| **`:describe` / `:yaml` / `:topo` / `:perf` / `:logs` / Diff** | Non-tabular or key-value views | Fixed |

### 2.4 Preference Persistence (`~/.config/kais/views.yaml`) & Precedence
- Persist user column and sort overrides exclusively in a dedicated `k9s`-compatible `~/.config/kais/views.yaml` (`views.<gvr>[@namespace].columns`, `sortColumn`) so interactive saves write atomically (`0600`) without touching `kais.yaml` (**Decision A5**).
- Read `~/.config/k9s/views.yaml` (already discovered in `FallbackPaths.ViewsFile`) as a read-only fallback when `k9sFallback.enabled` is true.
- Resolution precedence (highest to lowest):
  1. Active TUI session override (`c` picker, `W` wide toggle, `s`/`:sort`, `:cols`).
  2. `~/.config/kais/views.yaml` (`gvr@namespace` match, then `gvr`).
  3. `~/.config/k9s/views.yaml` (read-only fallback, `gvr@namespace` then `gvr`).
  4. Built-in prebaked defaults.

### 2.5 TUI Controls & Visual Reference
- **`c` (Column Picker overlay)**: Toggle columns with `Space`, reorder with `J`/`K`, apply to the session with `Enter`, save to `~/.config/kais/views.yaml` with `S`, reset to defaults with `R`.
- **Wide toggle (`W` / `shift+w`)**: Bind dedicated `W` (`shift+w`) to toggle wide table columns across customizable resource and `:audit` tables, preserving zero collision with Milestone `009` (`5b37fd4`) `w` (`ActionToggleWrap` in `FocusCanvas` for logs, performance samples, and detail/YAML views) (**Decision A1**).
- **`s` / `:sort <col> [asc|desc]`**: Cycle or set active sort column and direction with `▲`/`▼` header indicators.
- **`:cols` command**: CLI-style manipulation (`:cols +ip +qos`, `:cols -node`, `:cols reset`, `:cols save`) integrated into the 2-stage command palette (`internal/tui/commands.go`).

Reference target rendering across compact `:po` (62% split pane), wide `:po`, newest-first `:ev`, and `c` Column Picker:

```text
┌─ Pods (kube-system) ───────────────────────────────────────────── 134 rows ─┐
│ v1/pods (134 item(s)) · sort: NAME ▲ · [c] cols  [W] wide  [s] sort         │
│   NAME                             READY  STATUS   RESTARTS    CPU    MEM  AGE
│ ─────────────────────────────────────────────────────────────────────────── │
│ ▌ anetd-m-5g5mp                    2/2    Running         0    42m  118Mi  14d
│   antrea-controller-horizontal-…   1/1    Running         0    15m   64Mi  14d
└─────────────────────────────────────────────────────────────────────────────┘

┌─ Pods (kube-system) [WIDE] ──────────────────────────────────────────────────────────────────────────────────────────── 134 rows ─┐
│ v1/pods (134 item(s)) · sort: MEM ▼ · [c] cols  [W] compact  [s] sort                                                            │
│   NAME                           READY STATUS  RESTARTS   CPU %CPU/L   MEM▼ %MEM/L  IP           NODE                        AGE  │
│ ───────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────── │
│ ▌ anetd-m-5g5mp                  2/2   Running        0   42m     8%  118Mi    46%  10.128.0.14  gk3-coda-omni-pool-1-3ba9…  14d  │
└───────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────────┘

┌─ Events (kube-system) ──────────────────────────────────────────────────── 42 rows ─┐
│ v1/events (42 item(s)) · sort: LAST-SEEN ▲ (newest first)                           │
│   LAST-SEEN  TYPE     REASON    OBJECT                       COUNT  MESSAGE         │
│ ─────────────────────────────────────────────────────────────────────────────────── │
│ ▌ 18s        Warning  BackOff   Pod/container-watcher-668zh      5  Back-off restar…│
└─────────────────────────────────────────────────────────────────────────────────────┘

┌─ Columns: v1/pods (kube-system) ──────────────────────────────┐
│ [Space] toggle  [J/K] move  [Enter] apply  [S] save  [R] reset│
│                                                               │
│ ▌ [x] NAME        (fixed)      [ ] NODE                       │
│   [x] READY                    [ ] IP                         │
│   [x] STATUS                   [ ] %CPU/R                     │
│   [x] RESTARTS                 [ ] %CPU/L                     │
│   [x] CPU         (metrics)    [ ] %MEM/R                     │
│   [x] MEM         (metrics)    [ ] %MEM/L                     │
│   [x] AGE                      [ ] QOS                        │
│   [ ] NAMESPACE   (auto -A)    [ ] SA                         │
│                                                               │
│ Save target: ~/.config/kais/views.yaml                        │
└───────────────────────────────────────────────────────────────┘
```

### 2.6 Phased Delivery Slices
- **Slice 1 (Column Engine + Metrics)**: `ColumnDef` registry, prebaked 21-view + generic defaults, demand-driven bounded `Metrics` fetch, typed sorting, Secret field guard (`kaiscore/pkg/engine`, `kaiscore/pkg/orchestrator`).
- **Slice 2 (`views.yaml` Preferences)**: Parser, validator, `gvr@namespace` matcher, atomic `~/.config/kais/views.yaml` writer, read-only `~/.config/k9s/views.yaml` fallback (`kaiscore/pkg/config`).
- **Slice 3 (TUI UX & Controls)**: Right-aligned numeric formatting, threshold coloring, `c` column picker overlay, wide toggle, `s`/`:sort`, `:cols` palette integration (`internal/tui`).

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs and platform engineers operating `cmd/kais-tui` and `kais-cli`.
- **Affected Systems / Services**:
  - `kaiscore/pkg/engine/` (`tables.go`, `tables_test.go`, `views.go`, `contracts.go`)
  - `kaiscore/pkg/orchestrator/` (`orchestrator.go`, `tier0_verbs.go`)
  - `kaiscore/pkg/config/` (`config.go`, `loader.go`, plus new `views.go`)
  - `internal/tui/` (`views.go`, `model.go`, `keymap.go`, `commands.go`, `overlay.go`)
  - `kaiscore/cmd/kais-cli/` (`root.go`, `format.go`)
  - `docs/FEATURE-MAP.md`
- **Third-Party Dependencies**: Zero new `go.mod` dependencies (pure Go + existing Bubble Tea v2, Lip Gloss v2, and `gopkg.in/yaml.v3`).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - `:sec` (`DATA`) exposes key count only; custom path columns MUST reject `.data` and `.stringData` on `v1/secrets`.
  - All extracted cell values MUST pass through `SanitizeInline` / `StripNonSGR` before terminal output.
  - `SafeProjection` allowlist redaction and `observe` (read-only) policy defaults remain unchanged.
  - Interactive TUI column saves write atomically (`0600`) solely to `~/.config/kais/views.yaml` and never modify `kais.yaml` or `~/.config/k9s/views.yaml`.
- **Architectural Firewalls**:
  - Preserve all 3 `.golangci.yml` `depguard` rules (`kaiscore` zero TUI imports; `k8s.io/*` isolated to `pkg/k8s` and `pkg/remote`; `adk`/`genai` encapsulated inside `kaiscore/pkg/agent/**`).
  - Evaluate custom dotted paths strictly in pure Go over `ResourceDoc.Raw`/`Labels`; never import `k8s.io/client-go/util/jsonpath` inside `kaiscore/pkg/engine`.
- **Keymap & `?` Help Overlay Budget**:
  - Account for Milestone `009` (`5b37fd4`) `w` (`ActionToggleWrap`) binding in `FocusCanvas` and preserve the `<= 40` body-line budget in `OverlayHelp` (currently `39/40` lines in `internal/tui/keymap.go`).
- **Performance**:
  - Demand-driven concurrent `DirectReader.Metrics` fetch capped at `1.5s`, zero metrics RPC overhead on views without metrics columns, and `O(visible height)` layout sampling.
- **Out of Scope**:
  - Mutating `kais.yaml` on disk from the TUI.
  - Kubernetes server-side `metav1.Table` API printing (`Accept: application/json;as=Table`).
  - Customizing columns on fixed interactive pickers (`:ctx`, `:models`, `:policy`) or purpose-built cockpits (`:dash compute`, `:dash net`).
  - Live watch/informer re-architecture or multi-cluster fleet column aggregation (`:dash fleet`).

---

## 5. Resolved Decisions & Assumptions

1. **A1 (Wide-table hotkey)**: Dedicated `W` (`shift+w`) toggles wide table columns across customizable tables, leaving Milestone `009` `w` (`ActionToggleWrap` on logs, performance samples, and detail/YAML views) untouched.
2. **A2 (Default `:po` columns)**: Compact 7-column single-namespace `:po` (`NAME, READY, STATUS, RESTARTS, CPU, MEM, AGE`); `NODE` moves to Wide (`W`) and `c` picker so pod names stay readable in the 62% split pane.
3. **A3 (`kais-cli` single-NS parity)**: `kais-cli` mirrors the TUI's single-namespace `NAMESPACE` auto-hide (matching `kubectl get` and showing `NAMESPACE` in `-A`).
4. **A4 (Custom path syntax v1)**: Pure-Go dotted field/label paths plus integer array indexing (`HEADER:.spec.nodeName`, `IMG:.spec.containers[0].image`, `APP:metadata.labels.app`) over `ResourceDoc.Raw`/`Labels`, with `.data` and `.stringData` permanently blocked on `v1/secrets`.
5. **A5 (Persistence model)**: Dedicated `~/.config/kais/views.yaml` (`0600` atomic writes) plus read-only `~/.config/k9s/views.yaml` fallback, leaving `kais.yaml` untouched.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted by @cc4i on 2026-12-06 (decisions A1–A5 locked)
- **Ready for Stage 2 (Design)**: [`docs/specs/2026-12-06-customizable-table-columns-views-design.md`](../specs/2026-12-06-customizable-table-columns-views-design.md)
