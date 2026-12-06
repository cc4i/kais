---
slug: gateway-api-prebaked-views
kind: spec
status: approved
---

# Spec: Prebaked Gateway API Views & Env-Safe Test Isolation (Milestone 012)

**Linked Intent**: [`docs/intent/2026-12-06-gateway-api-prebaked-views-intent.md`](../intent/2026-12-06-gateway-api-prebaked-views-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Approved (2026-12-06)  

---

## 1. Overview & Scope

- **Summary**: Add pure-Go prebaked table views for the five core Kubernetes Gateway API resources (`Gateway`, `GatewayClass`, `HTTPRoute`, `GRPCRoute`, `ReferenceGrant`) across `v1` and `v1beta1`, wire matching discovery aliases and commands across `pkg/k8s`, `pkg/orchestrator`, `kais-cli`, `internal/tui`, and System 2 `list_resources`, add semantic condition styling and width-safe Help command wrapping, and isolate `GEMINI_API_KEY`/`GOOGLE_API_KEY` inside `kaiscore/pkg/agent/manager_test.go` so local verification passes reliably when developer shells export Gemini API keys.
- **Target Users**: Cluster operators and SREs inspecting Gateway API infrastructure in `kais-tui` or `kais-cli`, plus contributors running `make verify` and `make release`.
- **In Scope**:
  1. Pure-Go column definitions in `kaiscore/pkg/engine/table_registry.go` keyed version-agnostically (`gateway.networking.k8s.io/{gateways,gatewayclasses,httproutes,grpcroutes,referencegrants}`) plus `GVRGateways`, `GVRGatewayClasses`, `GVRGRPCRoutes`, and `GVRReferenceGrants` alongside existing `GVRHTTPRoutes` (`kaiscore/pkg/engine/contracts.go:56`).
  2. Cluster-scoped classification for `gatewayclasses` in `kaiscore/pkg/engine/tables.go` (`clusterScopedResources`).
  3. Offline and live-discovery alias support in `kaiscore/pkg/k8s/discovery.go` for `:gtw`, `:gc`, `:httproute`, `:grpcroute`, and `:refgrant` (excluding `gw` so Istio `networking.istio.io/gateways` does not collide with Gateway API), live API version tracking (`v1` / `v1beta1`), and group-qualified `<resource>.<group>` keys.
  4. Full `kais-tui` (`commands.go`, `views.go`) and `kais-cli` (`root.go`) command/subcommand parity, width-safe `RenderHelpCommands` resource wrapping, `FormatPaneTitle` / `shortGraphKind` normalization, and semantic `True`/`False`/`Unknown` coloring for `PROGRAMMED`, `ACCEPTED`, and `RESOLVED-REFS`.
  5. Test environment isolation in `kaiscore/pkg/agent/manager_test.go:355-358` clearing `GEMINI_API_KEY` and `GOOGLE_API_KEY`.
- **Out of Scope**:
  - Experimental Gateway API L4 route kinds (`TCPRoute`, `TLSRoute`, `UDPRoute`) and `BackendTLSPolicy`.
  - Istio `networking.istio.io/gateways` or vendor-specific gateway CRDs (Istio keeps its `gw` alias and `genericViewDef()` fallback).
  - Server-side `meta.k8s.io/v1` `Table` requests or dynamic CRD `additionalPrinterColumns` evaluation.

### Alternatives Considered

| Alternative | Decision | Rationale |
| :--- | :--- | :--- |
| **Pure-Go `ColumnDef` registry entries over `ResourceDoc.Raw`** (`kaiscore/pkg/engine/table_registry.go`) | **Chosen** | Zero external Go dependencies, reuses Milestone 011 compact/wide/`views.yaml`/sorting/alignment/`c`-picker/TUI/CLI/`list_resources` pipeline uniformly, and supports version-agnostic `v1`/`v1beta1` extraction. |
| **Import `sigs.k8s.io/gateway-api` typed client structs** | **Rejected** | Increases binary footprint (budget `< 35 MB` in `Makefile:9`) and couples `kaiscore/pkg/engine` schema parsing to a single CRD API revision instead of `ResourceDoc.Raw`. |
| **Dynamic server-side `meta.k8s.io/v1` `Table` / CRD `additionalPrinterColumns`** | **Deferred** | Requires extra CRD/Accept-header discovery round-trips and JSONPath/cel evaluation outside pure-Go helpers, with weaker integration with `kais` semantic cell coloring and wide column pools. |

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Gateway & GatewayClass Operational Visibility
**As a** platform SRE inspecting cluster ingress gateways  
**I want to** list `Gateway` (`:gtw`) and `GatewayClass` (`:gc`) resources with addresses, listener ports, class/controller names, attached route counts, and `Programmed`/`Accepted` conditions  
**So that** I can diagnose external IP binding and listener failures immediately without running `kubectl` or typing manual `:cols` paths.

#### Scenario 1.1: Prebaked `Gateway` compact and wide views (`v1` & `v1beta1`)
```gherkin
Given one or more Gateway API Gateways (v1 or v1beta1) in namespace "codahive" with class "cilium", status addresses, HTTP:80 and HTTPS:443 listeners, attachedRoutes, and conditions Programmed=True and Accepted=True
When the operator runs ":gtw -n codahive" or "kais-cli gtw -n codahive"
Then the table renders compact columns "NAME", "CLASS", "ADDRESS", "LISTENERS", "PROGRAMMED", "AGE" without "NAMESPACE"
And toggling wide mode ("W" or "--wide") or requesting "-A" adds "ACCEPTED", "ATTACHED-ROUTES", "HOSTNAMES" (and leading "NAMESPACE" in "-A")
And sorting by "ATTACHED-ROUTES" or "AGE" sorts numerically/chronologically with "-" ordered last
```

#### Scenario 1.2: Cluster-scoped `GatewayClass` ignores namespace scope
```gherkin
Given cluster-scoped GatewayClass resources (default ":gc" or explicit "kais-cli gc -n codahive")
When resolved through Tier-0 orchestrator or CLI
Then IsClusterScopedGVR marks "gatewayclasses" as cluster-scoped and clears namespace filter before listing
And the table never renders a "NAMESPACE" column even under "-A"
And compact columns are "NAME", "CONTROLLER", "ACCEPTED", "AGE", with wide adding "DESCRIPTION" and "PARAMETERS"
```

### Story 2: HTTPRoute, GRPCRoute & ReferenceGrant Prebaked Views
**As a** service owner debugging L7 routing and cross-namespace backend references  
**I want to** list `HTTPRoute` (`:httproute`), `GRPCRoute` (`:grpcroute`), and `ReferenceGrant` (`:refgrant`) with hostnames, parent gateways, conservative parent condition aggregation, rule/backend summaries, and grant edges  
**So that** unaccepted routes or ungranted cross-namespace `backendRefs` stand out at a glance.

#### Scenario 2.1: Multi-parent `HTTPRoute` / `GRPCRoute` condition & backend aggregation
```gherkin
Given an HTTPRoute or GRPCRoute in namespace "codahive" with multiple parentRefs whose status.parents entries report one Accepted=True and one Accepted=False, multiple hostnames, rules, and backendRefs (Service "api" port 8080 in "codahive", Service "auth" port 9090 in "shared", and Bucket "assets" in "codahive")
When formatted via FormatResourceTableWithOptions
Then "PARENTS" renders distinct parent Gateway names in declaration order, "ACCEPTED" aggregates conservatively to "False" (False > Unknown > True > -), and row Severity evaluates to critical
And "RULES" shows the integer rule count right-aligned, while wide columns add distinct declaration-ordered "BACKENDS" ("api:8080,shared/auth:9090,Bucket/assets") and conservatively aggregated "RESOLVED-REFS"
```

#### Scenario 2.2: `ReferenceGrant` cross-namespace trust summary (`v1beta1` / `v1`)
```gherkin
Given ReferenceGrant objects containing spec.from (group/kind/namespace) and spec.to (group/kind/name)
When the operator runs ":refgrant" or "kais-cli refgrant -A"
Then compact columns render "[NAMESPACE,] NAME, FROM, TO, AGE" and wide mode adds sorted "LABELS"
```

### Story 3: Discovery Safety, Istio Non-Collision, Failures & Edge Cases
**As a** cluster administrator running mixed service mesh and Gateway API CRDs  
**I want to** resolve Gateway API aliases reliably without hijacking Istio's `gw` alias, degrade cleanly on RBAC/CRD errors or nil payloads, and respect `views.yaml` overrides  
**So that** existing clusters never break or panic.

#### Scenario 3.1: Istio `networking.istio.io/gateways` vs Gateway API non-collision & group qualification
```gherkin
Given a DiscoveryRegistry loading ServerPreferredResources containing both "networking.istio.io/v1/gateways" (shortName "gw") and "gateway.networking.k8s.io/v1/gateways" (shortName "gtw")
When resolving "gtw" and "gateways.gateway.networking.k8s.io"
Then both resolve to "gateway.networking.k8s.io/v1/gateways"
And resolving "gw" continues to resolve to Istio "networking.istio.io/v1/gateways" and renders with genericViewDef() instead of Gateway API prebaked columns
And when a cluster advertises Gateway API at "v1beta1" rather than "v1", resolving "gtw", "gateway", "gateways", "gc", or "refgrant" returns the live server-advertised version
```

#### Scenario 3.2: Missing CRD (404), RBAC forbidden (403), timeout & nil/malformed `Raw`
```gherkin
Given a cluster where Gateway API CRDs are absent (ResolveGVR/List returns NotFound) or forbidden (RBAC 403) or times out
When the operator runs ":gtw" or "kais-cli gtw"
Then the error is surfaced cleanly without panicking and without falling back to unrequested mock data
And for listed Gateway API objects with nil Raw, empty slices, wrong-typed map values, or missing status sections, all prebaked Gateway API extractors return "-" safely with zero panics, zero "map[...]" stringification, and normal (non-warning) RowSeverity
```

#### Scenario 3.3: `views.yaml` user customization override precedence
```gherkin
Given a valid ~/.config/kais/views.yaml entry under "gateway.networking.k8s.io/v1/gateways@codahive" or "gateways" specifying custom columns or sortColumn
When viewing ":gtw -n codahive" or saving via ":cols save"
Then the saved views.yaml columns and sortColumn override prebaked defaults without altering other namespaces or Secret redaction rules
```

### Story 4: TUI, CLI, System-2 Parity & Env-Safe Test Isolation
**As a** developer or operator using any `kais` surface or running `make release`  
**I want** identical tables, Help overlay budgets, semantic cell colors, and shell-isolated tests  
**So that** TUI panes stay untruncated and local verification passes even with `GEMINI_API_KEY` exported.

#### Scenario 4.1: TUI command palette, 40-char Help wrap, title normalization & condition colors
```gherkin
Given an 80+ column terminal running kais-tui
When rendering RenderHelpCommands(theme, 40, 34), RenderHelpOverlay(km, 0, theme, 96, 44), FormatPaneTitle, and a Gateway table
Then RenderHelpOverlay stays at exact TotalLines == 40 and MaxScroll == 0 at 96x46
And RenderHelpCommands wraps Resources verbs to width <= 40 without clipping "gtw", "gc", "httproute", "grpcroute", or "refgrant" within 34 lines
And FormatPaneTitle normalizes "GTW (codahive)" -> "Gateways (codahive)", "GC (prod)" -> "GatewayClasses", "HTTPROUTE (codahive)" -> "HTTPRoutes (codahive)", "GRPCROUTE (codahive)" -> "GRPCRoutes (codahive)", and "REFGRANT (codahive)" -> "ReferenceGrants (codahive)"
And "PROGRAMMED", "ACCEPTED", and "RESOLVED-REFS" color "True" ok/green, "False" crit/red, "Unknown" warn/yellow, and "-" muted
```

#### Scenario 4.2: Shell `GEMINI_API_KEY` / `GOOGLE_API_KEY` isolation in `manager_test.go`
```gherkin
Given a developer shell with GEMINI_API_KEY="exported-shell-key" and GOOGLE_API_KEY="exported-google-key"
When running "(cd kaiscore && GOPROXY=off GOWORK=off go test -race ./pkg/agent/... -run TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings)"
Then the test clears GEMINI_API_KEY and GOOGLE_API_KEY via t.Setenv before invoking NewModelManager
And NewModelManager returns wrapped ErrMissingAPIKey with DeepAgent() == nil and passes cleanly
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  TUI["cmd/kais-tui & internal/tui\n(:gtw/:gc/:httproute/:grpcroute/:refgrant, OverlayColumns, roleCondition)"] --> Orch["kaiscore/pkg/orchestrator\n(ResolveGVR, views_state cache, :cols/:sort/:wide)"]
  CLI["kaiscore/cmd/kais-cli\n(gtw, gc, httproute, grpcroute, refgrant, get)"] --> Orch
  Agent["kaiscore/pkg/agent\n(list_resources tool + ScrubCell)"] --> Engine["kaiscore/pkg/engine\n(pure-Go viewRegistry, IsClusterScopedGVR,\nFormatResourceTableWithOptions)"]
  Orch --> Engine
  Orch --> Config["kaiscore/pkg/config\n(views.yaml + k9s fallback)"]
  Orch --> K8s["kaiscore/pkg/k8s\n(DiscoveryRegistry aliases & live version,\nDirectReader List)"]
  Agent --> K8s
```

Architectural boundaries preserved (`AGENTS.md`, `REVIEW.md`):
- Rule 1: Zero `derailed/k9s`, `tview`, `tcell`, or `charm.land` imports inside `kaiscore/**`.
- Rule 2: Zero `k8s.io/*` imports outside `kaiscore/pkg/{k8s,remote}` (`engine` inspects `ResourceDoc.Raw` maps only).
- Rule 3: Zero `google.golang.org/{adk,genai}` imports outside `kaiscore/pkg/agent/**`.

### 3.2 Sequence Diagrams (Complex Flows)

```mermaid
sequenceDiagram
  autonumber
  actor User
  participant Surface as TUI (:gtw) / CLI (gtw)
  participant Orch as pkg/orchestrator
  participant Disc as pkg/k8s DiscoveryRegistry
  participant Reader as pkg/k8s DirectReader
  participant Cfg as pkg/config views.yaml
  participant Eng as pkg/engine viewRegistry

  User->>Surface: :gtw -n codahive [--wide]
  Surface->>Orch: Dispatch(Action{Input: ":gtw -n codahive ..."})
  Orch->>Disc: ResolveGVR(ctx, "gtw")
  alt Live ServerPreferredResources loaded
    Disc-->>Orch: GVR{Group: "gateway.networking.k8s.io", Version: <server v1|v1beta1>, Resource: "gateways"}
  else Offline / Mock without discovery list
    Disc-->>Orch: Default GVRGateways (gateway.networking.k8s.io/v1/gateways)
  end
  Orch->>Eng: IsClusterScopedGVR(gvr)
  alt gvr is gatewayclasses
    Note over Orch: Clear namespace scope (list cluster-wide)
  end
  Orch->>Cfg: ResolveViewSetting(canonicalGVRKey(gvr), ns, ...)
  Orch->>Reader: List(ctx, gvr, ListOptions{Namespace: ns})
  alt Success
    Reader-->>Orch: []ResourceDoc
    Orch->>Eng: FormatResourceTableWithOptions(docs, opts)
    Eng->>Eng: lookupViewDef("gateway.networking.k8s.io/gateways")
    Eng-->>Surface: ViewSpec{Columns, Rows, TableMeta}
  else CRD Missing (404) / RBAC Denied (403) / Timeout
    Reader-->>Orch: Sanitized error
    Orch-->>Surface: Error propagated without mock fallback
  end
```

### 3.3 Data Models & Contracts

#### A. GVR Constants & Cluster Scope (`kaiscore/pkg/engine`)
1. `kaiscore/pkg/engine/contracts.go` (`L56`): Retain existing `GVRHTTPRoutes = GVR{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "httproutes"}` and add:
   - `GVRGateways = GVR{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}`
   - `GVRGatewayClasses = GVR{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses"}`
   - `GVRGRPCRoutes = GVR{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "grpcroutes"}`
   - `GVRReferenceGrants = GVR{Group: "gateway.networking.k8s.io", Version: "v1beta1", Resource: "referencegrants"}`
2. `kaiscore/pkg/engine/tables.go` (`L38-55` `clusterScopedResources`): Add `"gatewayclasses": true`. `gateways`, `httproutes`, `grpcroutes`, and `referencegrants` remain namespaced (`false`). `gatewayclassesViewDef` omits `colNS()` from `Columns` (matching `nodesViewDef`/`pvViewDef`).

#### B. Prebaked `viewRegistry` Definitions (`kaiscore/pkg/engine/table_registry.go:244-266`)
Register all 5 keys using version-agnostic `group/resource` (`gvrRegistryKey(gvr)` at `table_registry.go:68-75`) so `v1` and `v1beta1` resources resolve identically.

Universal Gateway API extraction invariants:
- **Strict Type Guards**: Use typed helpers checking `s, ok := val.(string)`, `sl, ok := val.([]any)`, `m, ok := val.(map[string]any)`, and `toInt64` (`tables.go:652-670`), never falling back to `fmt.Sprint` (`stringAt` at `tables.go:636-645`). Wrong-typed map values, nil maps/Raw, and empty slices render `"-"` safely with zero panics.
- **Deterministic Ordering**: All multi-value slice fields (`ADDRESS`, `LISTENERS`, `HOSTNAMES`, `PARENTS`, `BACKENDS`, `FROM`, `TO`) preserve declaration/slice order with first-seen deduplication (`seen` map). Map-backed `LABELS` uses `joinLabelsMap(d.Labels)` (`table_registry.go:490-504`, sorted keys).

| Registry Key | Columns (`Name` / `Key` / `Align` / `Default` / `Wide` / `Sort`) | Extraction & RowSeverity Contract |
| :--- | :--- | :--- |
| `"gateway.networking.k8s.io/gateways"` | `NAMESPACE` (default, hidden single-NS), `NAME` (fixed, default), `CLASS` (`spec.gatewayClassName`, default), `ADDRESS` (`status.addresses`, default), `LISTENERS` (`spec.listeners`, default), `PROGRAMMED` (`status.conditions`, default), `AGE` (right, default), `ACCEPTED` (`status.conditions`, wide), `ATTACHED-ROUTES` (right/int, wide), `HOSTNAMES` (`spec.listeners[*].hostname`, wide). Default sort: `NAME:asc`. | `ADDRESS`: distinct `.status.addresses[*].value` strings (`-` if empty). `LISTENERS`: per item in `.spec.listeners[*]`, emit `<protocol>:<port>` when string `protocol != ""` and int `port > 0`, `<port>` if `protocol == ""` and `port > 0`, `<protocol>` (else `<name>`) if `port <= 0`, skipping empty entries (`-` if none). `PROGRAMMED` / `ACCEPTED`: strict string condition `status` for `type=="Programmed"` / `type=="Accepted"` (`-` if absent/non-string). `ATTACHED-ROUTES`: integer sum of valid `toInt64` `.status.listeners[*].attachedRoutes` fields, returning `(0, false)` (`-`) when `.status.listeners` is absent/empty or contains no valid integer `attachedRoutes`. `HOSTNAMES`: distinct non-empty string `.spec.listeners[*].hostname` (`-` if none). `RowSeverity`: `SeverityCritical` when `PROGRAMMED == "False"` or `ACCEPTED == "False"`, `SeverityWarning` when `PROGRAMMED == "Unknown"` or `ACCEPTED == "Unknown"`, `""` otherwise. |
| `"gateway.networking.k8s.io/gatewayclasses"` | `NAME` (fixed, default), `CONTROLLER` (`spec.controllerName`, default), `ACCEPTED` (`status.conditions`, default), `AGE` (right, default), `DESCRIPTION` (`spec.description`, wide), `PARAMETERS` (`spec.parametersRef`, wide). Default sort: `NAME:asc`. *(Cluster-scoped: omits `colNS()`).* | `ACCEPTED`: strict string condition `status` for `type=="Accepted"` (`-` if absent/non-string). `PARAMETERS`: `<namespace>/<kind>/<name>` if `namespace`, `kind`, `name` are non-empty strings; `<kind>/<name>` if `kind` and `name` non-empty; `<namespace>/<name>` if `namespace` and `name` non-empty; `<name>` if only `name` non-empty; `-` otherwise. `RowSeverity`: `SeverityCritical` when `ACCEPTED == "False"`, `SeverityWarning` when `ACCEPTED == "Unknown"`, `""` otherwise. |
| `"gateway.networking.k8s.io/httproutes"` | `NAMESPACE` (default, hidden single-NS), `NAME` (fixed, default), `HOSTNAMES` (`spec.hostnames`, default), `PARENTS` (`spec.parentRefs`, default), `ACCEPTED` (aggregated `status.parents`, default), `RULES` (right/int, default), `AGE` (right, default), `BACKENDS` (`spec.rules[*].backendRefs`, wide), `RESOLVED-REFS` (aggregated `status.parents`, wide). Default sort: `NAME:asc`. | `HOSTNAMES`: distinct non-empty string `.spec.hostnames[*]` (`-` if empty). `PARENTS`: distinct `.spec.parentRefs[*]` with non-empty string `name` formatted as `<namespace>/<name>` when `namespace != ""` and `namespace != doc.Ref.Namespace`, else `<name>` (`-` if empty). `RULES`: strict `[]any` check on `.spec.rules`; return `(int64(len(rules)), true)` when `len(rules) > 0`, else `(0, false)` (`-`). `BACKENDS`: distinct `.spec.rules[*].backendRefs[*]` with non-empty string `name` formatted as `<nsPrefix><kindPrefix><name><portSuffix>`, where `nsPrefix` is `"<namespace>/"` only if string `namespace != ""` and `!= doc.Ref.Namespace`, `kindPrefix` is `""` when string `kind == ""` or `"Service"` else `"<kind>/"`, and `portSuffix` is `":<port>"` when `toInt64(port) > 0` (`-` if empty). `ACCEPTED` & `RESOLVED-REFS`: scan `.status.parents[*].conditions` strict strings matching `type`: any `"False"` -> `"False"`, else any `"Unknown"` -> `"Unknown"`, else any `"True"` -> `"True"`, else `"-"`. `RowSeverity`: `SeverityCritical` when `ACCEPTED == "False"` or `RESOLVED-REFS == "False"`, `SeverityWarning` when either is `"Unknown"`, `""` otherwise. |
| `"gateway.networking.k8s.io/grpcroutes"` | Same column contract as `httproutes`: `NAMESPACE`, `NAME`, `HOSTNAMES`, `PARENTS`, `ACCEPTED`, `RULES`, `AGE`, plus wide `BACKENDS`, `RESOLVED-REFS`. Default sort: `NAME:asc`. | Same strict-typed extraction, declaration ordering, conservative condition aggregation, and `RowSeverity` rules as `httproutes`. |
| `"gateway.networking.k8s.io/referencegrants"` | `NAMESPACE` (default, hidden single-NS), `NAME` (fixed, default), `FROM` (`spec.from`, default), `TO` (`spec.to`, default), `AGE` (right, default), `LABELS` (`d.Labels`, wide). Default sort: `NAME:asc`. | `FROM`: distinct `.spec.from[*]` items formatted as `<namespace>/<kind>` when string `namespace != ""` and `kind != ""`, else `<kind>` (or `<namespace>`), `-` if none. `TO`: distinct `.spec.to[*]` items formatted as `<kind>/<name>` when string `kind != ""` and `name != ""`, else `<kind>` (or `<name>`), `-` if none. `LABELS`: `joinLabelsMap(d.Labels)`. |

Note: Numeric/empty ordering follows `table_registry.go` (`intCol`, `colAge`, `compareSortValues`): `"-"` sorts last on `ATTACHED-ROUTES`, `RULES`, and `AGE`.

#### C. Discovery Aliases & Group Qualification (`kaiscore/pkg/k8s/discovery.go`)
1. `defaultAliasMap()` (`L46-115`): Add offline entries including both short aliases and group-qualified `<resource>.gateway.networking.k8s.io` keys:
   - `"gtw"`, `"gateway"`, `"gateways"`, `"gateways.gateway.networking.k8s.io"` -> `engine.GVRGateways`
   - `"gc"`, `"gatewayclass"`, `"gatewayclasses"`, `"gatewayclasses.gateway.networking.k8s.io"` -> `engine.GVRGatewayClasses`
   - `"httproute"`, `"httproutes"`, `"httproutes.gateway.networking.k8s.io"` -> `engine.GVRHTTPRoutes`
   - `"grpcroute"`, `"grpcroutes"`, `"grpcroutes.gateway.networking.k8s.io"` -> `engine.GVRGRPCRoutes`
   - `"refgrant"`, `"referencegrant"`, `"referencegrants"`, `"referencegrants.gateway.networking.k8s.io"` -> `engine.GVRReferenceGrants` *(critical because `restHelper.ServerGroupsAndResources()` at `client.go:131-144` queries only each API group's single `PreferredVersion`)*
   - **Never** register `"gw"` in `defaultAliasMap()` so Istio `networking.istio.io/gateways` does not collide with Gateway API.
2. `ensureLoaded()` (`L144-180`):
   - Populate group-qualified lookup keys `<resource>.<group>` strictly when `gv.Group != ""` (never emit `<resource>.` trailing dots for core `v1` resources like `pods`), preferring higher-stability versions (`v1` > `v1beta1` > `v1alpha*`) regardless of server slice order.
   - Guard unprefixed short aliases against multi-group / version-order races:
     - Gateway API (`gv.Group == "gateway.networking.k8s.io"`): sync the full resource alias family (`gtw`/`gateway`/`gateways`, `gc`/`gatewayclass`/`gatewayclasses`, `httproute`/`httproutes`, `grpcroute`/`grpcroutes`, `refgrant`/`referencegrant`/`referencegrants`) to the winning Gateway API version (`v1` preferred over `v1beta1` regardless of slice order) even if discovery omits `Kind` or `ShortNames`; **never** register `"gw"` from Gateway API `ShortNames` onto `r.aliases["gw"]` when another group (`networking.istio.io`) owns `"gw"` or even if Gateway API advertises `"gw"` after Istio.
     - Non-Gateway-API groups (such as `networking.istio.io`): `"gw"` resolves to Istio when advertised, while `gateway.networking.k8s.io` retains ownership of `"gtw"`, `"gateway"`, and `"gateways"` when both exist (`networking.istio.io/gateways` remains reachable via `:gw` or `:gateways.networking.istio.io`).

### 3.4 Interface, CLI, TUI & Test Contracts

1. **`kaiscore/cmd/kais-cli/root.go` (`L533-558`)**:
   Register 5 additional subcommands in the `resourceSubSpec` table:
   - `{"gtw", []string{"gateway", "gateways"}, "List Gateway API Gateways"}`
   - `{"gc", []string{"gatewayclass", "gatewayclasses"}, "List Gateway API GatewayClasses"}`
   - `{"httproute", []string{"httproutes"}, "List Gateway API HTTPRoutes"}`
   - `{"grpcroute", []string{"grpcroutes"}, "List Gateway API GRPCRoutes"}`
   - `{"refgrant", []string{"referencegrant", "referencegrants"}, "List Gateway API ReferenceGrants"}`
   *(Existing `kais-cli get <kind>` at `L562-579` automatically inherits all aliases and group-qualified names).*
2. **`internal/tui/commands.go`**:
   - Add 5 `CategoryResources` entries to `commandSpecs` (`L65-88`):
     - `{Verb: "gtw", Aliases: []string{"gateway", "gateways"}, Category: CategoryResources, Usage: ":gtw [-n ns|-A]", Summary: "Gateways (Gateway API)"}`
     - `{Verb: "gc", Aliases: []string{"gatewayclass", "gatewayclasses"}, Category: CategoryResources, Usage: ":gc", Summary: "GatewayClasses"}`
     - `{Verb: "httproute", Aliases: []string{"httproutes"}, Category: CategoryResources, Usage: ":httproute [-n ns|-A]", Summary: "HTTPRoutes table"}`
     - `{Verb: "grpcroute", Aliases: []string{"grpcroutes"}, Category: CategoryResources, Usage: ":grpcroute [-n ns|-A]", Summary: "GRPCRoutes table"}`
     - `{Verb: "refgrant", Aliases: []string{"referencegrant", "referencegrants"}, Category: CategoryResources, Usage: ":refgrant [-n ns|-A]", Summary: "ReferenceGrants table"}`
   - In `RenderHelpCommands` (`L682-698`): replace fixed `i += 8` resource chunking with greedy width-aware line wrapping (`curW + 2 + len(verb) <= max(width-2, 1)`) so all 26 resource verbs fit without clipping at `width == 40` while remaining under the 34-line `maxLines` budget tested in `commands_test.go:194-203` (`HelpSections` remains unchanged at `40/40`).
3. **`internal/tui/views.go`**:
   - `normalizeResourceTitleBase` (`L2129-2184`): strip an optional `.gateway.networking.k8s.io` suffix before matching (so group-qualified `:gateways.gateway.networking.k8s.io -n codahive` -> `"Gateways (codahive)"` and `:gatewayclasses.gateway.networking.k8s.io` -> `"GatewayClasses"` with zero cluster-context suffix), and add:
     - `case "gtw", "gateway", "gateways": return "Gateways", false, true`
     - `case "gc", "gatewayclass", "gatewayclasses": return "GatewayClasses", true, true`
     - `case "httproute", "httproutes": return "HTTPRoutes", false, true`
     - `case "grpcroute", "grpcroutes": return "GRPCRoutes", false, true`
     - `case "refgrant", "referencegrant", "referencegrants": return "ReferenceGrants", false, true`
   - `shortGraphKind` (`L1245-1270`): add `"gateways" -> "gateway"`, `"gatewayclasses" -> "gc"`, `"grpcroutes" -> "grpcroute"`, `"referencegrants" -> "refgrant"`.
   - `tableColRole`, `classifyColRole`, and `styleForCell` (`L274-318`, `L603-726` with muted `"-"` guard at `L614-616`, `switch role` at `L618-714`, `switch sev` at `L716-725`): add `roleCondition` classifying `"PROGRAMMED"`, `"ACCEPTED"`, and `"RESOLVED-REFS"`, styling `"true"` -> `st.ok`/`st.selOK`, `"false"` -> `st.crit`/`st.selCrit`, `"unknown"` -> `st.warn`/`st.selWarn` (while `trim == "-"` stays muted via `L614-616` regardless of row severity). In `computeTableLayout` (`L334-482`, floors & weights loop `L386-419`), include compact column floors (`max(hw, 4..6)` / `weight 1` for `"RULES"`, `"PARENTS"`, `"PROGRAMMED"`, `"ACCEPTED"`, `"ATTACHED-ROUTES"`, `"RESOLVED-REFS"` so `NAME`, `CLASS`, `ADDRESS`, `LISTENERS` preserve readable widths in split panes).
4. **`kaiscore/pkg/agent/manager_test.go` (`L355-358`)**:
   - Inside `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings`, clear `t.Setenv("GEMINI_API_KEY", "")` and `t.Setenv("GOOGLE_API_KEY", "")` alongside `TEST_DEGRADED_KOPILOT_KEY` and `TEST_MISSING_MCP_KEY` (matching `resolveProfileAPIKey` fallback semantics in `kaiscore/pkg/agent/decision.go:312-335`).

---

## 4. Policy, Security & Quality Constraints

- **Module & AST Firewalls**: Zero new external dependencies; preserve Rules 1–3 (`kaiscore` isolation, `k8s.io/*` boundary, `adk`/`genai` encapsulation).
- **Redaction & Read-Only Safety**: Preserve `SafeProjection` and `ScrubCell` across `FormatResourceTableWithOptions` and `agent/tools.go`; never widen Secret metadata allowlist rules.
- **No Shortcuts**: Zero `TODO`/`FIXME` stubs; fail cleanly on RBAC `403`, missing CRDs, and timeouts; `-race` clean; uncapped `golangci-lint` `0 issues.` across both Go modules.
- **Help Ceiling & Line Widths**: Keep `RenderHelpOverlay` at exact `40/40` lines (`96x44`) and `RenderHelpCommands(theme, 40, 34)` untruncated.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (Round 2, 3/3 confirm zero Blockers, 5 Importants mapped to Stage 2b Carry-Over per `REVIEW.md`)
- **Sign-off**: [x] Tech Lead / Architect approval on 2026-12-06
- **Ready for Stage 2b (Plan)**: [`docs/plans/2026-12-06-gateway-api-prebaked-views-plan.md`](../plans/2026-12-06-gateway-api-prebaked-views-plan.md)
