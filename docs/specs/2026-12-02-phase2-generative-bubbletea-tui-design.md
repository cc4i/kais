---
slug: phase2-generative-bubbletea-tui
kind: spec
status: approved
---

# Spec: Generative Bubble Tea v2 TUI Shell (`cmd/kais-tui`, Path D) + `k9s` Keymap (v4)

**Linked Intent**: [`docs/intent/2026-12-02-phase2-generative-bubbletea-tui-intent.md`](../intent/2026-12-02-phase2-generative-bubbletea-tui-intent.md)  
**Author**: Architect Agent  
**Date**: 2026-12-02  
**Status**: Approved (v4 — Revised from Round-1, Round-2 & Round-3 reviews; promoted via Option A)

---

## 1. Overview & Scope

- **Summary**: Build the Phase 2 Path D generative Terminal UI (`cmd/kais-tui/` + `internal/tui/`) on Bubble Tea v2 (`charm.land/bubbletea/v2`), Lip Gloss v2 (`charm.land/lipgloss/v2`), Bubbles v2 (`charm.land/bubbles/v2`), and Glamour v2 (`charm.land/glamour/v2`), wired to the centralized `kaiscore/pkg/orchestrator` and `kaiscore/pkg/engine` contracts. Extend `kaiscore` with minimal pure-Go Tier-0 inspection verbs (`ns`, `logs`, `describe`, `yaml`, `topo --bottom-up`), workspace synchronization (`SetActiveResource`, `SetNamespace` clearing `ActiveResource` on change, `Orchestrator.New` starting `ActiveView: ""`, deep-copied `Workspace()`, context-switch clearing of `ViewStack`/`ActiveView`/`LastPayload`/`SessionID`), typed `agent.ErrMissingAPIKey` (naming the missing env var), live S1/S2 outbound payload reporting with monotonic `turnGen` + `ctx.Err()` isolation in `CallbackGuard.BeforeModelCallback`, and all-namespaces multi-container pod-log support (`LogOptions.TailLines: 200`, trailing-200 selection, deterministic pod sorting) so `internal/tui` never imports `pkg/k8s` or `pkg/agent`.
- **Target Users**: Kubernetes SREs and platform engineers operating clusters locally or over SSH.
- **In Scope**:
  - Root Go module (`go.mod`) and Go workspace (`go.work` covering `.` and `./kaiscore`), plus `Makefile` `build` (`bin/kais`), standalone `GOWORK=off` `build-cli` (`bin/kais-cli < 35 MB`), dual-module `cover`, and hard-fail `TODO:`/`FIXME:` gate in `scripts/verify.sh`.
  - Extended architectural firewalls (root `.golangci.yml`, `kaiscore/.golangci.yml`, `kaiscore/pkg/engine/firewall_test.go`, `internal/tui/firewall_test.go`) denying `charm.land` in `kaiscore/**`, denying `k8s.io/*` (including `apimachinery`), `google.golang.org/adk`, `google.golang.org/genai`, and `github.com/derailed` across both `cmd/**` and `internal/tui/**`, and denying `github.com/cc4i/kais/kaiscore/pkg/k8s` and `github.com/cc4i/kais/kaiscore/pkg/agent` inside `internal/tui/**`.
  - Pure-Go `kaiscore` extensions: `SetActiveResource`, `SetNamespace` (clearing `ActiveResource` on change), normalized initial `deps.Namespace`, Tier-0 `ns`/`namespace`/`namespaces`, `logs`, `describe`, `yaml` (derived strictly from `SafeProjection` across all 9 branched Kinds with `doc.Labels` scrubbed via `case map[string]string:` in `Scrubber.scrubValue` and inclusive UTF-8-safe truncation caps reserving `16` bytes for `"\n... [truncated]"`), `topo --bottom-up`, per-verb target/namespace resolution (`cmd.target` > `act.Target` > `ActiveResource` with strict grammar rejecting `>= 4` slash segments or unknown `kind/`, restricted `ActiveResource.Namespace` inheritance, and both `perf` & `diagnose` preserving `perfRep.Target`), namespace-bearing `FormatPerfView`/`FormatGraphView` chips, `ActionChipClick` deep-tier routing (`act.Deep`), `signals/collector.go` pod-namespace + container-name fix + `> 1 MiB` log line handling, `agent.ErrMissingAPIKey`, turn-scoped S1+S2 `LastPayload` capture/reset (`turnGen` + `ctx.Err()`), `ViewStack` 50-entry FIFO eviction, and full context-switch state clearing (`ViewStack`, `ActiveView`, `LastPayload`, `SessionID`, `Namespace`, `ActiveResource`, superseding `orchestrator_test.go:598`).
  - Zero-collision modal focus state machine (`FocusCanvas`, `FocusCommand`, `FocusFilter`, `FocusChat`, `OverlayPayload`, `OverlayHelp`) with full `k9s`-compatible keybindings, bounded authoritative in-memory TUI `ViewHistory` snapshots (max 50, FIFO oldest eviction, aligned with `WorkspaceState.ViewStack` max 50), explicit `DynamicTableView` sub-mode predicates, read-only `~/.config/k9s/skins` theme loader (`os.DirFS`, `(64<<10)+1` rejection, explicit `k9s:` YAML mapping, non-fallthrough `default.yaml`), persistent `StartupNotice` banner slot, and per-context chat `SessionID` rotation.
  - Native nil-safe renderers for all 5 typed `ViewSpec` kinds (`DynamicTableView` with 3 explicit sub-modes, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`, `DiffConfirmationView`) with `SanitizeMultiline` / `SanitizeInline` / `StripNonSGR` escape neutralization (including post-`json.Indent` C1/DEL scrubbing and Glamour v2 OSC 8 link stripping), viewport scrolling on all non-table canvases, cached static-style Glamour v2 Markdown rendering, 5-`ViewKind` `ActiveResource` sync on canvas swap, responsive layout (`0x0`, `40x10`, `80x24`, `120x36`), `< 100 ms` full-frame redraw budget, symmetric dual-lane race-free async execution (`AI` start cancels active `tier0Cancel`; `Ctrl-C` cancels every active lane; non-blocking/channel-close `BaseCtx` completion; `q` cleanup), `Ctrl-V` payload inspector, and safe multi-line SSH `tea.PasteMsg` handling.
- **Out of Scope**:
  - Async System 1 background enrichment on Tier-0 views, TUI `InformerReader` switch (Phase 2 uses existing `DirectReader`-backed `KubeContextManager`), and `:dash {sre,compute,topo,net}` cockpits (Milestone 004 / Phase 3).
  - Live HITL apply, ADK `RequireConfirmation` pause/resume bridge, 60s readiness watch, and `mcptoolset` (Milestone 005 / Phase 4).
  - `pkg/remote` SSH/cloud tunnels, `remotecommand` exec, `v1.EphemeralContainer` debug (`Shift-B`), and auto-PF (Milestone 006 / Phase 5).
  - Any modification under `reference/k9s/`.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Clean Module Topology, Startup Degradation & Architectural Firewalls
**As a** platform maintainer  
**I want** the Bubble Tea v2 TUI to live in the root Go module (`cmd/kais-tui`, `internal/tui`) with strict import isolation and predictable startup degradation  
**So that** `kaiscore` stays 100% TUI-free, `bin/kais-cli` compiles standalone under 35 MB, and operators can always browse clusters in Tier-0 mode even without cloud AI keys.

#### Scenario 1.1: Root module builds `bin/kais` while standalone `kaiscore` stays TUI-free
```gherkin
Given go.work includes "." and "./kaiscore" and root go.mod requires github.com/cc4i/kais/kaiscore and charm.land/{bubbletea,lipgloss,bubbles,glamour}/v2
When a developer runs "make build && make build-cli && make test" and standalone "(cd kaiscore && GOWORK=off go test -count=1 -race ./...)"
Then bin/kais compiles cleanly from ./cmd/kais-tui
And bin/kais-cli compiles cleanly with GOWORK=off from kaiscore/cmd/kais-cli strictly under 35 MB
And kaiscore/go.mod contains zero charm.land, github.com/charmbracelet, or github.com/derailed dependencies
And AST firewall tests and .golangci.yml depguard reject any charm.land import in kaiscore/**, any k8s.io/* (including apimachinery), google.golang.org/adk, google.golang.org/genai, or github.com/derailed import in cmd/** and internal/tui/**, and any github.com/cc4i/kais/kaiscore/pkg/k8s or github.com/cc4i/kais/kaiscore/pkg/agent import in internal/tui/**
```

#### Scenario 1.2: Startup matrix (unconfigured S2, missing API key, unset current-context, in-cluster fallback, `-n all`, initial RPC error, and fail-fast errors)
```gherkin
Given a valid local kubeconfig and a kais.yaml with no System 2 profile configured
When the operator launches "kais -n all" (or "kais -n -")
Then Orchestrator.New normalizes the initial namespace to "" and the TUI starts in Tier-0 observe mode on ":po" with header badge "S2: unconfigured" and zero AI calls
Given a valid local kubeconfig and a kais.yaml whose System 2 profile requires an unset API key env var (returning agent.ErrMissingAPIKey naming profile.APIKeyEnv or provider default GEMINI_API_KEY / ANTHROPIC_API_KEY / OPENAI_API_KEY)
When the operator launches "kais"
Then the TUI starts cleanly in Tier-0 observe mode (DeepAgent == nil) with header badge "S2: key missing" and a non-fatal StartupNotice naming the profile and missing env var rendered in a dedicated persistent notice slot (never overwritten when initial ":po" completes)
Given a local kubeconfig with valid contexts whose current-context is unset and no "--context" flag is supplied
When the operator launches "kais --view :no"
Then unset current-context overrides "--view" and launches directly into ":ctx" so the operator can pick a local context immediately
Given local kubeconfig defines zero contexts (k8s.ErrNoLocalContexts) and both "--kubeconfig" and "--context" are empty
When the operator launches "kais"
Then cmd/kais-tui falls back to tuiDeps.readerFactory (in-cluster config), exiting non-zero if "--kubeconfig" or "--context" was supplied or if readerFactory fails
Given the initial "--view" cluster RPC fails (e.g., RBAC 403 or cluster unreachable)
When the operator launches "kais"
Then the TUI enters AltScreen with an empty canvas (Orchestrator.New initializes ActiveView="", avoiding phantom ViewStack entries on initial load failure) and a sanitized error flash in the status footer so ":ctx" and "q" remain usable
Given a kais.yaml with invalid schema, an "--airgapped" public-endpoint violation, an unknown "--context", an unreadable explicit "--kubeconfig", or an unsupported System 2 provider
When the operator launches "kais"
Then the binary exits non-zero before entering AltScreen with an actionable error message
```

---

### Story 2: `k9s`-Compatible Keymap, Tier-0 Inspection Verbs, All-Namespaces Targeting & View Stack
**As an** SRE with `k9s` muscle memory  
**I want** single-key resource navigation, `:command` switching, `l`/`d`/`y`/`Shift-I`/`r`/`t` actions, and exact `Esc` back-navigation  
**So that** I can inspect any resource in any namespace and switch local kubeconfig contexts at 0 ms Tier-0 latency without leaving the keyboard.

#### Scenario 2.1: Cursor selection, 3 `DynamicTableView` sub-modes, live filter sync, and contextual `Enter`
```gherkin
Given FocusCanvas is active on ":po" (resource-list sub-mode) in all-namespaces mode (Workspace.Namespace == "") with rows "payments/payments-api-7f9d" and "frontend/web-app-8b4d"
When the table initially loads
Then Dispatcher.SetActiveResource is called with row 0's ResourceRef ("payments/payments-api-7f9d")
When any resource-list DynamicTableView initially loads with 0 rows (e.g., ":po -n empty-ns" or ":health" with 0 findings) or row 0 has Ref == nil, OR SetNamespace changes the normalized namespace
Then Dispatcher.SetActiveResource(nil) is called (and ActiveResource clears on SetNamespace change) so stale prior-view resources cannot be targeted
When the operator presses "j" to select row 1 ("frontend/web-app-8b4d")
Then the cursor moves to row 1 and Dispatcher.SetActiveResource is called with "frontend/web-app-8b4d"
And pressing "Enter" dispatches Tier-0 "describe" targeting "frontend/web-app-8b4d" (inheriting Namespace "frontend" even though Workspace.Namespace == "")
Given FocusCanvas is active on the ":ns" table with row "payments" (Ref.Resource == "namespaces") selected
When the operator presses "Enter"
Then the TUI dispatches Tier-0 "ns payments", persisting Workspace.Namespace="payments" and opening ":po" in "payments"
Given FocusCanvas is active on the ":ctx" table (context-list sub-mode: Columns ACTIVE, CONTEXT, CLUSTER, POLICY, regardless of Tier or Narrative — including System 2 list_kube_contexts)
When ":ctx" loads
Then Dispatcher.SetActiveResource(nil) is called so stale prior-view resources cannot be targeted, cursor navigation via j/k works, and pressing "Enter" on row "prod-gke" dispatches Tier-0 "ctx prod-gke"
And switching context never modifies ~/.kube/config on disk, updates PolicyMode, resets Workspace.ActiveView="" before updateWorkspace (leaving post-switch ActiveView == ViewDynamicTable with len(ViewStack) == 0 after the ":ctx" table refresh), clears Workspace.ViewStack, Workspace.LastPayload, Workspace.SessionID, Workspace.Namespace, Workspace.ActiveResource, TUI ViewHistory, and active table filter, and rotates TUI SessionID
```

#### Scenario 2.2: `l`, `d`, `y`, `Shift-I`, `r`, and `t` strictly respect `SafeProjection`, target precedence, and chaining
```gherkin
Given FocusCanvas has Secret "payments/stripe-secret" selected whose raw data contains "sk_live_secretvalue" and annotation "kubectl.kubernetes.io/last-applied-configuration"
When the operator presses "y" (YAML) or "d" (Describe)
Then Orchestrator.Dispatch calls reader.Get, infers canonical Kind across all 9 SafeProjection kinds if empty, and projects exclusively through redact.Scrubber.Project (also scrubbing doc.Labels via case map[string]string: in Scrubber.scrubValue when doc.Raw lacks metadata.labels)
And BOTH describe summary rows (Kind, APIVersion, Name, Namespace, Created, Labels, Annotations, Status) AND the YAML Narrative derive solely from the projected map, with "<REDACTED:N bytes>", stripped managedFields and last-applied-configuration, and UTF-8-rune-safe inclusive truncation (reserving 16 bytes for "\n... [truncated]" so total output is <= 64 KiB)
And describe/yaml/logs update ActiveResource to the resolved target ref (so explicit ":describe deploy/foo" followed by "y" targets deploy/foo, and chaining "d" -> "y" on a selected row preserves ActiveResource)
Given FocusCanvas has a multi-container Pod "payments/payments-api-7f9d" (containers ["api", "istio-proxy"]) selected whose logs contain "Authorization: Bearer eyJ..."
When the operator presses "l" (Logs)
Then Orchestrator.Dispatch calls reader.PodLogs with engine.LogOptions{Container: container, TailLines: 200} (default container "api" or explicit -c/--container=<name>, falling back to "" if pods/get is RBAC-denied; workload matchers sort candidate pods deterministically by Namespace/Name) in a single pass bounded by 2 MiB (handling > 1 MiB single lines cleanly without bufio.ErrTooLong), closes the stream, runs signals.ExtractLogMetrics, and retains the trailing <= 200 scrubbed lines inside an inclusive <= 32 KiB cap (reserving 16 bytes for "\n... [truncated]") in ViewSpec.Narrative
And zero raw bearer tokens appear in the rendered LogAnomalyView
When the operator presses "l" on an unsupported kind (e.g., Node or Secret) or a workload with 0 matching pods (strictly honoring spec.selector.matchLabels when present, using prefix fallback only when matchLabels is absent)
Then Orchestrator.Dispatch returns an explicit actionable error displayed in the status footer
When the operator presses "Shift-I" ("I" or "shift+i") on Pod "payments/payments-api-7f9d" in all-namespaces mode, OR runs ":perf sts/redis" / ":perf checkout-api"
Then "Shift-I" dispatches Tier-0 Action{Kind: ActionShortcut, Input: "diagnose", Target: activeResource, Deep: false}
And signals.Collector.AnalyzeWorkload fetches pod logs using p.Ref.Namespace ("payments") and default container "api"
And BOTH "perf" and "diagnose" preserve the resolved Target ResourceRef on perfRep.Target (when perfRep != nil, before FormatPerfView) and pass &resolvedRef to updateWorkspace (not overwriting it with hardcoded "deployments"), resolve actual workload/pod namespace when ns == "" before graph/title/chip construction, reject >= 4 slash segments or unknown kind/ prefixes from ResolveGVR with explicit errors, and inherit ActiveResource.Namespace ONLY when targeting ActiveResource (cmd.target == "" or bare name matching ActiveResource.Name), falling straight to Workspace.Namespace for distinct explicit targets
When the operator presses "t" on a TopologyGraphView with root "payments/payments-api"
Then the TUI dispatches Tier-0 "topo --bottom-up" (toggling back to "topo" on next press) with Target=&view.Graph.Root in-place without pushing onto ViewHistory; pressing "t" on non-TopologyGraphView or nil Graph shows a non-error hint
When the operator presses "r" on a Tier-0 view
Then the TUI re-dispatches that view's saved (originCmd, originTarget) in-place without pushing onto ViewHistory (and shows a non-error hint on NL or Diff views without spending LLM tokens)
```

#### Scenario 2.3: Command bar (`:`), `:ns -` / `:ns all` / `-A` / `-n` parsing, live `/` filter, `?` Help, and `Esc` precedence
```gherkin
Given FocusCanvas is active on ":po"
When the operator presses ":" and runs ":ns payments", then ":po -n all", then ":ns -", then ":no"
Then ":ns payments" persists Workspace.Namespace="payments", clears stale ActiveResource, and lists Pods in "payments"
And ":po -n all" (and ":po -A") runs a one-shot all-namespaces Pod query without overwriting Workspace.Namespace
And ":ns -" (and ":ns all" / ":namespaces -") normalizes Workspace.Namespace to "" and lists all-namespace Pods
And pressing "Enter" on blank/whitespace in FocusCommand closes the command bar cleanly to FocusCanvas without dispatching (while dangling "-n"/"--namespace"/"-c"/"--container" flags without values return a usage error, and non-in-place view transitions clear any active "/" table filter)
And printable keys typed in FocusCommand never trigger canvas hotkeys (j, k, l, d, y, I, t, r, q, 1-4)
When the operator presses "/" on a resource-list or context-list DynamicTableView and types "zzznomatch"
Then rows filter live on each keystroke (case-insensitive), cursor clamps, and SetActiveResource(nil) is called at 0 matches (so l/d/y/Enter flash an error instead of acting on a hidden resource)
When the operator clears the filter via "Esc" (in FocusFilter or FocusCanvas)
Then all rows restore, cursor clamps, and SetActiveResource immediately re-syncs to the visible row's Ref (or nil on ":ctx" / empty table)
And pressing "/" on a detail/YAML view or any non-table canvas shows a non-error hint without altering ActiveResource
When the operator presses "?" in FocusCanvas
Then OverlayHelp opens showing categorized keybindings (Navigation, Inspection, Copilot, Overlays), scrolls with j/k/PgUp/PgDn/g/G, and pressing "?", "q", or "Esc" closes it and restores the prior FocusMode
When the operator navigates ":po" -> "perf payments-api" -> ":no" -> "describe" and presses "Esc" repeatedly
Then Overlay close runs first (restoring prior FocusMode), then FocusCommand/FocusFilter/FocusChat exit or blur (clearing filter + re-syncing ActiveResource on FocusFilter, preserving draft on FocusChat), then FocusCanvas active "/" filter clear + re-sync, then popping bounded in-memory ViewHistory (max 50, FIFO oldest eviction) restoring View, Cursor, ScrollOffset, and (OriginCmd, OriginTarget) without re-dispatching OriginCmd, calling Dispatcher.SetActiveResource(snap.ActiveResource), clearing active "/" filter, and calling Dispatcher.PopView() iff restored View.Kind != prevView.Kind
And pressing "Esc" at the root view keeps the root view intact and shows a status hint
```

---

### Story 3: All 5 Typed `ViewSpec` Renderers, Theme Coexistence, Responsive Bounds & Escape Sanitization
**As an** operator inspecting heterogeneous cluster views over SSH  
**I want** all 5 typed `ViewSpec` canvases rendered cleanly and scrollably at any terminal size with optional read-only `k9s` skin palette support and complete terminal-escape neutralization  
**So that** untrusted cluster data never breaks layout, panics, or executes terminal escape injection.

#### Scenario 3.1: All 5 `ViewKind` variants render structured fields, scroll cleanly, and handle nil sub-structs safely
```gherkin
Given a terminal viewport of 120x36 (split canvas + Copilot drawer)
When the active ViewSpec is DynamicTableView, PerformanceCanvasView, TopologyGraphView, LogAnomalyView, or DiffConfirmationView
Then DynamicTableView renders resource-list, context-list (including System 2 list_kube_contexts), or TierLocalFast detail/YAML sub-modes cleanly using explicit §3.4 classifier predicates (scrolling detail/YAML via j/k/PgUp/PgDn/Ctrl-U/Ctrl-D/g/G and never rendering System 2 Narrative on the left canvas)
And PerformanceCanvasView renders CFS throttle %, memory headroom %, 24h OOM count, HPA status (or "No HPA" when HPAMaxReplicas == 0), PDB status (or "No PDB" when !HasPDB), probe/EndpointSlice health, Log Error Rate/min + p50/p95/p99, DegradedSources warning banner when non-empty, and scrubbed LogSamples
And TopologyGraphView renders direction, root, counts, DAG edges with [BROKEN]/[MISSING]/[0 ENDPOINTS] badges, and PDB blocker callouts
And LogAnomalyView renders summary metrics, clustered signature table, and renders the scrubbed log tail ONLY when view.Tier == engine.TierLocalFast && view.Narrative != "" (never displaying System 2 Markdown as pod logs)
And DiffConfirmationView renders PolicyObserve ("observe (RO)"), PolicyPropose ("propose (DryRunAll)"), or PolicyAutoSafe banner, target ResourceVersion, PDBWarnings, colored unified diff (- red, + green), and Esc dismiss footer with zero cluster mutation in Phase 2
And all 4 non-table canvases support j/k/Up/Down/PgUp/PgDn/Ctrl-U/Ctrl-D/g/G vertical scrolling, and any nil typed sub-pointer renders a safe fallback state without panicking
```

#### Scenario 3.2: Terminal resize (`0x0`, `40x10`, `80x24`, `120x36`), `Ctrl-T` focus, `k9s` skins, and ANSI/C1/OSC sanitization
```gherkin
Given the TUI renders at 0x0 (pre-resize), 40x10, 80x24, or 120x36 (with initial drawerOpen = (width >= 100))
When full-frame Model.View() runs
Then View() returns a valid tea.View with AltScreen=true without panic
And every rendered line fits within width (lipgloss.Width(line) <= W for W >= 80) and total line count never exceeds height (for H > 0)
And closing the Copilot drawer via Ctrl-T from FocusChat ALWAYS sets drawerOpen=false and transitions focus to FocusCanvas at ANY width (< 100 or >= 100), while pressing Ctrl-T from FocusCanvas at width < 100 ALWAYS sets drawerOpen=true and enters FocusChat (even if drawerOpen remained true after Esc blur)
And full-frame Model.View() redraw of a 1,000-row DynamicTableView completes in under 100 ms
Given Options.K9sSkinsDir (wired from cfg.Fallback.SkinsDir) points to a directory with default.yaml (or first alphabetical *.yaml)
When LoadTheme runs via os.DirFS reading io.LimitReader(f, (64<<10)+1) (strictly read-only, ignoring directories) and parsing exact k9s: YAML paths (k9s.body, k9s.frame.{border,title,status}, k9s.views.table)
Then files > 64 KiB, unreadable files, or invalid YAML silently fall back to the built-in theme (and when regular file default.yaml exists, ONLY default.yaml is evaluated without falling through to other *.yaml files)
And valid #RRGGBB / ANSI (0-255) color overrides apply per-field while unrecognized tokens (including "default") fall back per-field without discarding valid sibling fields
Given untrusted cluster text or Markdown URLs contain 7-bit CSI ("\x1b[2J"), BEL-terminated OSC 52 ("\x1b]52;c;cHduZWQ=\x07"), ST-terminated OSC 8 links ("\x1b]8;...;URL\x1b\\"), DCS/APC/PM/SOS, 2-byte ESC reset ("\x1bc"), 8-bit C1 ("\u009b2J"), DEL ("\x7f"), bare "\r", or "\t"
When SanitizeMultiline (normalizing \r\n and \r -> \n, expanding \t -> 4 spaces, leaving zero \x1b/C1/DEL/other-C0 bytes), SanitizeInline (collapsing \r/\n/\t to single spaces), and StripNonSGR (over cached Glamour v2 output to remove OSC 8 hyperlinks and any non-SGR escape while keeping intentional \x1b[...m SGR) process text
Then rendered tea.View output contains ONLY intentional SGR color/style sequences (\x1b[...m) and ZERO injected/non-SGR escape sequences, C1 controls, DEL, or bare \r while preserving valid UTF-8 and multiline structure
```

---

### Story 4: Conversational Canvas Swapping, `[1..4]` ActionChips, Session Isolation & Streaming
**As an** SRE troubleshooting an incident  
**I want** natural-language prompts and deep action chips in the Copilot drawer to stream System 2 progress, scroll long responses, swap the canvas only when structured cluster views arrive, and bind `[1..4]` next-step hotkeys  
**So that** multi-turn investigation stays unified without wiping active tables or bleeding context across clusters.

#### Scenario 4.1: Natural-language streaming, Glamour v2 cache, selective canvas swap, and `[1..4]` chip routing
```gherkin
Given FocusChat is active and System 2 streams tool notifications, incremental text chunks, and returns a PerformanceCanvasView with 2 ActionChips (one TierLocalFast with "-n payments", one TierSystem2Deep)
When the operator types "analyze payments-api performance" and presses "Enter"
Then the TUI cancels any active tier0Loading lane (tier0Cancel(), tier0ReqID++, tier0Loading=false), attaches the active per-context SessionID, shows live tool badges and streaming chunks (forwarding non-empty Text/ToolName even on StreamDelta{Text: "...", Done: true} while ignoring the Done flag until aiDoneMsg finalizes once), and renders the Markdown narrative EXCLUSIVELY in the Copilot pane using cached static Glamour v2 (WithStandardStyle, never WithAutoStyle or WithEnvironmentConfig) filtered through StripNonSGR
And PgUp/PgDn and Ctrl-U/Ctrl-D scroll the Copilot chat transcript while Up/Down navigate composer lines
And the left viewport swaps to PerformanceCanvasView pushing the prior view onto ViewHistory, clears active "/" filter, syncs ActiveResource across all 5 ViewKinds (Performance.Target, Graph.Root, LogAnomalies.Target, DiffPreview.Target, or row 0 Ref on resource-list vs nil on context-list/0-row table), and displays positional "[1] <Label>" and "[2] <Label>"
When the operator presses "1" (TierLocalFast) in FocusCanvas
Then it executes on the Tier-0 lane with explicit cmd.target and -n taking precedence over activeResource
When the operator presses "2" (TierSystem2Deep or TierSystem1Fast) in FocusCanvas
Then it opens the Copilot drawer if hidden (drawerOpen=true), cancels any active tier0Loading lane, and executes on the aiStreaming lane with Action{Kind: ActionChipClick, Input: chip.Command, Target: activeResource, Deep: true, SessionID: currentSessionID} (exempt from Tier0Timeout, streaming into Copilot, subject to aiStreaming concurrency guard)
And pressing out-of-range "3" or "4" is a silent no-op
When System 2 returns a narrative-only answer (CapturedView == nil: empty Columns/Rows and nil typed sub-structs)
Then Orchestrator skips Workspace.PushView (keeping Workspace.ActiveView and ViewStack unchanged) and the TUI renders the narrative in Copilot while keeping the left cluster canvas intact
```

#### Scenario 4.2: FocusChat `:cmd`, blank input, unconfigured AI, and conversational context switch
```gherkin
Given FocusChat is active
When the operator presses "Enter" on blank/whitespace text
Then nothing is dispatched and no validation error is shown
When the operator types single-line ":no" and presses "Enter" while AI is unconfigured
Then the TUI dispatches Action{Kind: ActionShortcut, Input: ":no"} on the Tier-0 lane without calling System 2
When the operator submits "list all nodes" while System 2 is unconfigured (DeepAgent == nil)
Then Dispatcher returns *orchestrator.AINotConfiguredError, rendered clearly in the Copilot feed while keeping the left canvas intact
When System 2 invokes switch_kube_context("prod-gke") during a conversational turn
Then Orchestrator.syncContext() resets ActiveView, ViewStack, LastPayload, SessionID, Namespace, and ActiveResource
And the TUI detects ClusterContext changed (even on a CapturedView == nil or errored AI turn, clearing stale prior-cluster left canvas or triggering a ":po" refresh on the new context), updates header to "prod-gke" / PolicyMode "observe" / ns "all" / selected "none", clears ViewHistory and table filter, and rotates SessionID for the new cluster
```

---

### Story 5: `Ctrl-V` `SafeProjection` Inspector, `Ctrl-C` Cancellation & Clean Quit
**As a** security-conscious SRE  
**I want** `Ctrl-V` to inspect the exact live sanitized outbound S1/S2 payload (never stale prior-turn or cross-cluster data) and `Ctrl-C` to abort active requests without quitting or leaking goroutines  
**So that** I can verify zero secret egress at any time and stop slow calls safely.

#### Scenario 5.1: `Ctrl-V` inspects live S1/S2 outbound payload with zero stale-turn or cross-cluster bleed
```gherkin
Given no AI query has run in the active cluster context (WorkspaceState.LastPayload == "")
When the operator presses "Ctrl-V" from FocusCanvas or FocusChat
Then OverlayPayload opens showing active RedactionMode, active PolicyMode, and an empty-state explanation
And pressing "Esc" or "Ctrl-V" closes OverlayPayload and restores the prior FocusMode without popping ViewHistory
Given Turn 1 ran on "dev-gke" and Turn 2 starts on "dev-gke" (same context)
When Turn 2 begins
Then Orchestrator clears Workspace.LastPayload="" and calls ResetOutboundPayload() (incrementing CallbackGuard.turnGen) before invoking S1/S2 so Turn 1's payload can never reappear if Turn 2 fails early, is cancelled before BeforeModelCallback, or is blocked for an unredacted secret (while defer clears only inFlightTurnID and inFlightCtx on turn exit without wiping LastPayload)
Given System 1 DecisionRouter transmits a scrubbed JSON request (even if HTTP returns 5xx/timeout or PolicyGate.CheckMutation subsequently denies the turn)
Then Orchestrator captures S1's outbound JSON into Workspace.LastPayload immediately upon Route returning, superseded by System 2's live BeforeModelCallback payload once S2 fires (preserving S1 fallback whenever Workspace() reads live S2 == "")
Given Turn 1 on "dev-gke" is cancelled via "Ctrl-C" and the operator immediately runs ":ctx prod-gke" while Turn 1 is still unwinding
Then CallbackGuard.BeforeModelCallback skips writing on agentCtx.Err() != nil or turnGen mismatch and Turn 1's inFlightTurnID/startedCtx no longer match the active turn/context, so unwinding Turn 1 never writes "dev-gke"'s payload into "prod-gke"
And OverlayPayload counts markers via strings.Count(payload, "<REDACTED") on the full raw payload, pretty-prints JSON via json.Indent (falling back to raw text on non-JSON), then UNCONDITIONALLY runs SanitizeMultiline (scrubbing C1 U+0080-U+009F and DEL 0x7F even inside valid JSON strings), applies an inclusive <= 128 KiB UTF-8-safe cap (reserving 16 bytes for "\n... [truncated]"), and scrolls via j/k/PgUp/PgDn/g/G
```

#### Scenario 5.2: `Ctrl-C` cancels active AI stream or Tier-0 RPC without quitting; idle `Ctrl-C` and `q` quit cleanly
```gherkin
Given an AI stream emitting > 64 rapid StreamDelta chunks is actively running on the aiStreaming lane
When the operator presses "Ctrl-C" from any focus mode or overlay
Then BOTH aiCancel() and any active tier0Cancel() are invoked immediately, aiDoneMsg uses non-blocking/channel-close completion (aiClosedMsg{reqID}) so external Options.BaseCtx cancellation never drops completion or wedges aiStreaming=true, and zero goroutines leak
And the TUI remains open (does NOT return tea.Quit), marks aiStreaming=false, appends "[Stream cancelled by user]" in Copilot, and ignores late messages with mismatched aiReqID
Given a Tier-0 RPC is running on the tier0Loading lane (with aiStreaming=false)
When the operator presses "Ctrl-C" or Tier0Timeout (15s) expires
Then tier0Cancel() cancels the RPC, tier0DoneMsg always arrives cleanly (direct tea.Cmd, never wedging tier0Loading), and a footer hint appears without polluting the Copilot chat feed
When an operator starts a Natural-Language or deep chip action while tier0Loading is true
Then the TUI FIRST cancels tier0Cancel(), bumps tier0ReqID, and clears tier0Loading=false before starting aiStreaming
When an operator attempts any overlapping dispatch (NL, ":ctx"/":context"/":contexts", "Enter" on ":ctx", ":ns", Tier-0 command, or chip) while aiStreaming is true
Then the TUI blocks the overlapping dispatch with a non-destructive footer hint until the stream completes or is cancelled via Ctrl-C (while keeping local scrolling, Ctrl-V, ?, Ctrl-T, and draft typing active)
When the operator presses "Ctrl-C" while both lanes are idle, OR presses "q" in FocusCanvas (idle or active)
Then both aiCancel and tier0Cancel are invoked before returning tea.Quit, and cmd/kais-tui executes defer cleanup() closing ContextManager
```

---

### Story 6: Multi-Line Bracketed Paste Over SSH (`tea.PasteMsg`)
**As an** SRE pasting stack traces or YAML snippets over SSH  
**I want** multi-line pastes sanitized, UTF-8-bounded, and inserted into the chat composer without triggering single-key hotkeys or premature submission  
**So that** pasting crash logs containing `q`, `d`, `l`, `1`, escape bytes, and `\r\n` is completely safe.

#### Scenario 6.1: Multi-line SSH paste across FocusChat, FocusCanvas, FocusCommand, and FocusFilter
```gherkin
Given FocusChat is active with an empty textarea (CharLimit = 64*1024, MaxHeight = 0)
When Bubble Tea delivers tea.PasteMsg{Content: "panic: OOM\r\nquery q d l 1 \x1b]52;c;bad\x07\r\nexit 137"}
Then Model.Update intercepts tea.PasteMsg before textarea.Update, enforces a UTF-8-safe 64 KiB cap, runs SanitizeMultiline (normalizing \r\n -> \n, expanding \t, stripping OSC 52), and inserts all 3 sanitized lines into the textarea
And zero dispatch or quit commands are triggered until the operator explicitly presses "Enter" (while Shift+Enter, Alt+Enter, and Ctrl+J insert newlines)
Given FocusCanvas is active (Copilot drawer closed or open)
When Bubble Tea delivers tea.PasteMsg{Content: "q\nd\nl\n1"}
Then the TUI opens and focuses FocusChat and inserts the UTF-8-safe 64 KiB-capped sanitized multi-line text into the textarea with zero quit, describe, logs, or chip actions executed
Given FocusCommand (":") or FocusFilter ("/") is active
When Bubble Tea delivers tea.PasteMsg{Content: "po\n-n payments"}
Then SanitizeInline with a UTF-8-safe 4 KiB cap collapses newlines to "po -n payments" in the input without executing until "Enter"
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart TB
  subgraph root["Root Go Module (github.com/cc4i/kais)"]
    CLI["cmd/kais-tui (Cobra CLI + tuiDeps DI Seam)"]
    TUI["internal/tui (Bubble Tea v2 Model, 5 ViewSpec Renderers, Sanitize*, LoadTheme, Cached Glamour v2, Dispatcher Interface)"]
    CLI --> TUI
  end

  subgraph core["Standalone kaiscore Module (github.com/cc4i/kais/kaiscore, GOWORK=off, zero charm.land/charmbracelet/derailed)"]
    ORCH["pkg/orchestrator (Action Bus, Tier-0 Router, WorkspaceState, Turn-ID Payload Tracker)"]
    ENG["pkg/engine (Pure Contracts, ViewSpec, Format*View, ContextManager Interface)"]
    DOMAIN["pkg/redact (SafeProjection), pkg/policy (PolicyGate, audit.jsonl), pkg/signals, pkg/graph, pkg/health"]
    K8S["pkg/k8s (Sole k8s.io/* Boundary: KubeContextManager, DirectReader)"]
    AGT["pkg/agent (Sole ADK-Go v2 & genai Boundary: S1 DecisionRouter, S2 Runtime, CallbackGuard, JSONLSessionService)"]

    ORCH --> ENG
    ORCH --> DOMAIN
    ORCH -.->|"Runtime call via engine.DecisionRouter / DeepAgent (zero pkg/agent import)"| AGT
    ORCH -.->|"Runtime call via engine.ContextManager / ClusterReader (zero pkg/k8s import)"| K8S
    AGT --> ENG
    AGT --> DOMAIN
    K8S --> ENG
    DOMAIN --> ENG
  end

  CLI -->|"Wires ContextManager, PolicyGate, S1/S2, SkinsDir"| ORCH
  CLI -->|"Creates ContextManager / Reader"| K8S
  CLI -->|"Builds S1 / S2"| AGT
  TUI -->|"Calls Dispatcher interface + *orchestrator.AINotConfiguredError (Bans pkg/k8s, pkg/agent, k8s.io/*, adk, genai)"| ORCH
  TUI -->|"Renders typed ViewSpec & ActionChip contracts"| ENG
```

### 3.2 Sequence Diagrams (Complex Flows)

#### Flow A: Dual-Lane Async Dispatch (`aiStreaming` vs `tier0Loading`), Concurrency Guard & Cancellation

```mermaid
sequenceDiagram
  autonumber
  actor Op as Operator
  participant TUI as Bubble Tea Model
  participant T0 as Tier-0 Cmd
  participant AI as AI Worker
  participant Orch as Orchestrator

  alt Tier-0 Action (or TierLocalFast Chip) while aiStreaming is false
    Op->>TUI: Key / :cmd / [1..4] TierLocalFast chip
    TUI->>TUI: Cancel prior tier0Cancel, bump tier0ReqID, set tier0Loading=true
    TUI->>T0: Return direct tea.Cmd with Tier0Timeout (15s)
    T0->>Orch: Dispatch(ctx, tier0Action)
    alt Success or DeadlineExceeded / Cancel
      Orch-->>T0: ViewSpec or error
      T0-->>TUI: tier0DoneMsg (direct return, never blocks)
      TUI->>TUI: Clear tier0Loading=false (ignore if reqID stale)
    end
  else Any Tier-0 / :ctx / :ns / Chip while aiStreaming is true
    Op->>TUI: :ctx, Enter on :ctx, :ns, Tier-0 key, or chip
    TUI-->>Op: Footer hint: AI stream active, press Ctrl-C first
  else Natural-Language or Non-TierLocalFast Chip
    Op->>TUI: FocusChat Enter or [1..4] Deep Chip
    alt aiStreaming is already true
      TUI-->>Op: Footer hint: AI stream active, press Ctrl-C first
    else aiStreaming is false
      TUI->>TUI: If tier0Loading: tier0Cancel(), tier0ReqID++, tier0Loading=false
      TUI->>TUI: Set aiStreaming=true (open drawer on deep chip), bump aiReqID, ch=make(chan tea.Msg, 64)
      TUI->>AI: Spawn worker goroutine + waitAIMsg(ch)
      AI->>Orch: Dispatch(reqCtx, action, onDelta)
      loop Incremental Deltas
        Orch-->>AI: StreamDelta (forward non-empty Text/ToolName even on Done=true)
        AI-->>TUI: select send aiDeltaMsg or reqCtx.Done() -> waitAIMsg(ch)
      end
      Orch-->>AI: Final ViewSpec or error
      AI-->>TUI: Non-blocking send aiDoneMsg (plus defer close(ch) -> aiClosedMsg fallback on BaseCtx cancel)
      TUI->>TUI: On aiDoneMsg or aiClosedMsg: finalize once, clear aiStreaming=false
    end
  end

  opt Ctrl-C Pressed
    Op->>TUI: Ctrl-C (from any FocusMode or Overlay)
    alt aiStreaming is true or tier0Loading is true
      TUI->>TUI: Cancel active aiCancel and tier0Cancel, bump active reqIDs, clear flags, update Copilot/footer without quitting
    else Both lanes idle
      TUI-->>Op: tea.Quit -> defer cleanup() closes ContextManager
    end
  end

  opt q Pressed in FocusCanvas
    Op->>TUI: q (idle or active)
    TUI->>TUI: aiCancel() + tier0Cancel()
    TUI-->>Op: tea.Quit -> defer cleanup() closes ContextManager
  end
```

#### Flow B: Turn-Scoped S1/S2 `Ctrl-V` Payload Capture & Mid-Turn / Post-`Ctrl-C` `:ctx` Switch Isolation

```mermaid
sequenceDiagram
  autonumber
  participant TUI as TUI / Ctrl-V
  participant Orch as Orchestrator
  participant S1 as DecisionRouter (S1)
  participant Gate as PolicyGate
  participant S2 as DeepAgent (S2)
  participant CtxMgr as ContextManager

  TUI->>Orch: Dispatch Turn 1 (dev-gke)
  Orch->>Orch: Clear Workspace.LastPayload="", stamp myTurnID=1, startedCtx="dev-gke"
  Orch->>S2: ResetOutboundPayload() (turnGen++, clear lastOutboundPayload)
  Orch->>S1: Route(ctx, scrubbedReq)
  S1->>S1: Clear lastOutboundPayload="" on entry, encode SetEscapeHTML(false)
  S1->>S1: Under mutex + ctx.Err()==nil check, save wire JSON before HTTPClient.Do
  S1-->>Orch: DecisionResult or ErrDecisionUnavailable
  Orch->>Orch: Persist S1 payload into LastPayload (via DecisionResult or outboundReader)
  opt MutationIntent == true
    Orch->>Gate: CheckMutation("dev-gke", ...)
    Note over Orch,Gate: On denial, S1 payload remains inspectable in Ctrl-V
  end
  Orch->>S2: Analyze(reqCtx, ws, onDelta)
  S2->>S2: CallbackGuard.ResetTurn() (turnGen++, activeTurnGen=turnGen)
  S2->>S2: BeforeModelCallback verifies agentCtx.Err()==nil and activeTurnGen==turnGen before capture

  opt Operator Presses Ctrl-V Mid-Turn
    TUI->>Orch: Workspace()
    Orch->>CtxMgr: liveCtx (or Workspace.ClusterContext if ContextManager==nil)
    Orch-->>TUI: Clear cp.LastPayload if liveCtx!=ClusterContext; override ONLY if live S2 payload!="" else keep S1 fallback
  end

  opt Ctrl-C Cancel Followed Immediately by :ctx prod-gke
    TUI->>Orch: Dispatch ":ctx prod-gke"
    Orch->>CtxMgr: SwitchContext("prod-gke")
    Orch->>Orch: syncContext() clears Namespace, ActiveResource, ViewStack, ActiveView, LastPayload, SessionID, inFlightTurnID=0
    Orch->>S2: ResetOutboundPayload() (turnGen++, clear lastOutboundPayload)
    S2-->>Orch: Unwinding Turn 1 returns context.Canceled (BeforeModelCallback write blocked)
    Orch->>Orch: Check inFlightTurnID==1 && liveCtx=="dev-gke" -> false (drop stale dev-gke payload)
  end

  Note over Orch,S2: On normal/error exit where inFlightTurnID==myTurnID, defer resets ONLY inFlightTurnID=0 & inFlightCtx="" (never wipes LastPayload)
```

### 3.3 Pure-Go `kaiscore` Extensions (Zero TUI Dependencies)
1. **`kaiscore/pkg/engine/contracts.go` & `views.go`**:
   - Add `OutboundPayload string` to `DecisionResult`; cap `WorkspaceState.ViewStack` at `50` entries inside `PushView` using FIFO oldest-entry eviction (drop index `0` when `len == 50`).
   - Update `FormatPerfView` and `FormatGraphView` default `[1]` chip commands to append `-n <ns>` whenever `Target.Namespace` / `Root.Namespace` is non-empty.
2. **`kaiscore/pkg/redact/project.go`**:
   - Add `case map[string]string:` to `(*Scrubber).scrubValue` (`project.go:319-344`, copying entries, masking keys matching `IsSensitiveKey` with `redactedToken`, and scrubbing values via `s.ScrubText`), and scrub `doc.Labels` via `s.scrubValue("labels", doc.Labels)` when `doc.Raw` lacks `metadata.labels`.
3. **`kaiscore/pkg/agent/`**:
   - `models.go`: Export `var ErrMissingAPIKey = errors.New("missing API key for non-local model profile")`; `missingKey` wraps `ErrMissingAPIKey` and names `profile.APIKeyEnv` (or provider default `GEMINI_API_KEY`, `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`).
   - `callbacks.go` & `runtime.go`: Add monotonic `turnGen uint64` and `activeTurnGen uint64` to `CallbackGuard`: `ResetTurn()` increments `turnGen`, sets `activeTurnGen = turnGen`, and clears `toolCalls` and `lastOutboundPayload`; `(*Runtime).ResetOutboundPayload()` increments `turnGen` and clears `lastOutboundPayload` under `guard.mu` without modifying `activeTurnGen` (satisfying an internal `payloadResetter` interface in `pkg/orchestrator` without breaking `engine.DeepAgent`). `BeforeModelCallback` aborts if `agentCtx.Err() != nil` and writes `lastOutboundPayload` under `guard.mu` ONLY when `activeTurnGen == turnGen`.
   - `decision.go`: Encode `decisionWireRequest` with `SetEscapeHTML(false)`, clear `lastOutboundPayload = ""` at `Route` entry under mutex (before early returns on `ctx.Err()`, `--airgapped`, or missing API key), guard writes with `ctx.Err() == nil` and mutex right before `HTTPClient.Do` (accessible via `LastOutboundPayload()` even on HTTP 5xx/timeout/decode error), and populate `DecisionResult.OutboundPayload`.
4. **`kaiscore/pkg/signals/collector.go` & `logs.go`**:
   - In `collector.go` step 9 (`PodLogs` loop), resolve `podNS := p.Ref.Namespace; if podNS == "" { podNS = ns }` and default container `firstContainerName(p)` before calling `c.reader.PodLogs`.
   - In `logs.go:48-49`, replace default `bufio.Scanner` `64 KiB` line limit with `bufio.Reader` / bounded chunk reading so `> 1 MiB` single log lines never abort early with `bufio.ErrTooLong`.
5. **`kaiscore/pkg/orchestrator/router_tier0.go` & `orchestrator.go`**:
   - `Orchestrator.New`: initialize `ActiveView: ""` (so initial RPC failures never push a phantom `ViewDynamicTable`) and normalize `deps.Namespace` (`"all"`/`"-"` -> `""`).
   - `parsedCommand`: `verb`, `target`, `namespace`, `hasNamespace bool`, `allNamespaces bool`, `container string`, `bottomUp bool`. Accept bare `"-"` as `cmd.target`; parse `-n`/`--namespace` (`--namespace=<ns>`, `all`/`-` -> `""`), `-A`/`--all-namespaces`, `-c`/`--container` (`--container=<name>`), and `--bottom-up`; return an explicit usage error when `-n`/`--namespace`/`-c`/`--container` lacks a value.
   - `SetActiveResource(ref *engine.ResourceRef)` and `SetNamespace(ns string)` (`"all"`/`"-"`/`""` -> `""`, clearing `o.workspace.ActiveResource = nil` whenever the normalized namespace changes).
   - `syncContext()`: on context change, clears `Namespace = ""`, `ActiveResource = nil`, `ViewStack = nil`, `ActiveView = ""`, `LastPayload = ""`, `SessionID = ""`, `inFlightTurnID = 0`, `inFlightCtx = ""`, and calls `ResetOutboundPayload()` if implemented by `DeepAgent`. Cross-cluster isolation supersedes Milestone 002b's assertions at `kaiscore/pkg/orchestrator/orchestrator_test.go:598`, mandating updating that test to assert `ws.LastPayload == ""` and `ws.SessionID == ""` (while `ws.ActiveView == engine.ViewDynamicTable` after `updateWorkspace` renders the new context table).
   - `Workspace()`: deep-copies `ActiveResource` (`*engine.ResourceRef`) and `ViewStack`; resolves `liveCtx := cp.ClusterContext` (overriding from `ContextManager.CurrentContext()` when non-nil); clears `cp.LastPayload = ""` whenever `liveCtx != cp.ClusterContext`; otherwise when `inFlightTurnID > 0 && inFlightCtx == liveCtx`, reads `live := DeepAgent.LastOutboundPayload()` and overrides `cp.LastPayload = live` ONLY when `live != ""` (preserving S1 fallback before S2 fires).
   - Turn-scoped payload capture: at the start of `handleNaturalLanguage` and `handleDiagnose(Deep: true)`, clear `o.workspace.LastPayload = ""`, call `ResetOutboundPayload()` if available, stamp monotonic `myTurnID` + `startedCtx` (and via `defer` under `o.mu` clear ONLY `o.inFlightTurnID = 0` and `o.inFlightCtx = ""` when `o.inFlightTurnID == myTurnID`, never wiping `LastPayload` on exit); immediately after `DecisionRouter.Route` returns (on success, `ErrDecisionUnavailable`, or error), persist non-empty S1 outbound JSON from `DecisionResult.OutboundPayload` or an internal `outboundReader` (`LastOutboundPayload() string`) interface assertion on `DecisionRouter` (before `PolicyGate.CheckMutation` and `DeepAgent.Analyze`) gated on `o.inFlightTurnID == myTurnID && liveCtx == startedCtx`; on `DeepAgent.Analyze` return (success or error/cancel), persist non-empty live S2 payload ONLY when `o.inFlightTurnID == myTurnID && liveCtx == startedCtx`.
   - `handleNaturalLanguage`: when `deepRes.CapturedView == nil`, pass `nil` view to `updateWorkspace` (skipping `PushView` while preserving CLI synthetic `"kais AI Response"` return); when `deepRes.CapturedView != nil`, sync `ActiveResource` across ALL 5 `ViewKind`s (`Performance.Target`, `Graph.Root`, `LogAnomalies.Target`, `DiffPreview.Target`, or row 0 `Ref` on `resource-list` `DynamicTableView` vs `nil` on `context-list` / 0-row table) when context unchanged.
   - `Dispatch`: routes `ActionChipClick` with `act.Deep == true` to `handleNaturalLanguage`.
   - Per-verb target resolver (`cmd.target` > `act.Target` > `ActiveResource`; `cmd.target` grammar `name | kind/name | kind/ns/name`, rejecting `>= 4` slash segments or unknown `kind/` prefix failing `reader.ResolveGVR`; bare-name defaults: `logs` -> `pods`, `perf`/`topo`/`diagnose` -> `deployments` preserving matching ref GVR, `describe`/`yaml` -> inherit `ActiveResource` GVR else usage error; namespace order: `-n` -> `kind/ns/name` -> `act.Target.Namespace` -> (`ActiveResource.Namespace` ONLY when `cmd.target == ""` or bare name matching `ActiveResource.Name`) -> `Workspace.Namespace`, cleared for cluster-scoped GVRs; strict `"namespace required"` only on `describe`/`yaml`/`logs`; non-empty target required on `perf`/`topo`/`diagnose`). Resolve the matched workload/pod actual namespace when `ns == ""` on `perf`/`topo`/`diagnose` before `g.TopDown`/`g.BottomUp`, `Title`, and chip generation.
   - Tier-0 verbs:
     - `ns`/`namespace`/`namespaces [name]`: no target lists `GVRNamespaces`; with target calls `SetNamespace(cmd.target)` and lists `GVRPods` in the normalized namespace.
     - `logs [target] [-c container]`: supports `pods` and workloads (`deployments`, `statefulsets`, `daemonsets`, `replicasets`, `jobs`: strict `spec.selector.matchLabels` when present, prefix `<name>-` fallback only when absent, sorting matched pods deterministically by `Namespace/Name`); passes `engine.LogOptions{Container: container, TailLines: 200}` to `reader.PodLogs`; defaults container to `spec.containers[0].name` (falling back to `""` on `pods/get` RBAC denial); reads once behind `io.LimitReader(rc, 2<<20)`, closes stream, runs `ExtractLogMetrics`, keeps trailing `<= 200` scrubbed lines inside an inclusive `<= 32 KiB` cap (reserving `16` bytes for `"\n... [truncated]"`), updates `ActiveResource` to `&podRef`.
     - `describe [target]` & `yaml [target]`: calls `reader.Get`, infers canonical `Kind` across all 9 SafeProjection kinds if empty, projects via `Scrubber.Project(*doc)`, derives ALL `describe` summary `(FIELD, VALUE)` rows AND YAML `Narrative` strictly from the projected map (`yaml` sets `Columns: nil, Rows: nil`), applies inclusive UTF-8-safe `<= 64 KiB` cap (reserving `16` bytes for `"\n... [truncated]"`), updates `ActiveResource` to `&resolvedRef`.
     - `topo [target] [--bottom-up]`: honors `--bottom-up` (`g.BottomUp`) vs default `g.TopDown`.
     - `perf [target]` & `diagnose [target]`: BOTH preserve resolved `targetRef` for `g.TopDown`, overwrite `perfRep.Target = targetRef` (when `perfRep != nil`) before `FormatPerfView`, and pass `&targetRef` to `updateWorkspace` (never clobbering non-Deployment refs with hardcoded `"deployments"`), propagating `perfErr` when `AnalyzeWorkload` fails.

### 3.4 `internal/tui` Package Boundaries & Contracts
```go
// internal/tui/dispatcher.go
type Dispatcher interface {
	Dispatch(ctx context.Context, act engine.Action, onDelta func(engine.StreamDelta)) (*engine.ViewSpec, error)
	Workspace() engine.WorkspaceState
	PopView() (engine.ViewKind, bool)
	SetActiveResource(ref *engine.ResourceRef)
	SetNamespace(ns string)
}

// internal/tui/model.go
type FocusMode int
const (
	FocusCanvas FocusMode = iota
	FocusCommand
	FocusFilter
	FocusChat
)

type OverlayKind int
const (
	OverlayNone OverlayKind = iota
	OverlayPayload
	OverlayHelp
)

type ViewHistoryEntry struct {
	View           *engine.ViewSpec
	Cursor         int
	ScrollOffset   int
	OriginCmd      string
	OriginTarget   *engine.ResourceRef
	ActiveResource *engine.ResourceRef
}

type Theme struct {
	Fg, Bg                             string
	BorderFg, BorderFocus              string
	TitleFg, TitleBg                   string
	StatusError, StatusHighlight       string
	StatusAdd, StatusModify            string
	TableFg, TableBg                   string
	TableCursorFg, TableCursorBg       string
	TableHeaderFg, TableHeaderBg       string
}

type Options struct {
	Dispatcher    Dispatcher
	InitialView   string               // default ":po" (overridden to ":ctx" if current-context unset)
	RedactionMode engine.RedactionMode // shown in header and Ctrl-V modal
	S1Label       string               // e.g. "gemini-decision-1" or "off"
	S2Label       string               // e.g. "gemini-4-neon", "unconfigured", or "key missing"
	K9sSkinsDir   string               // wired from cfg.Fallback.SkinsDir (read-only)
	StartupNotice string               // rendered in dedicated persistent banner slot (survives :po load)
	Tier0Timeout  time.Duration        // default 15s per Tier-0 RPC
	BaseCtx       context.Context      // optional lifecycle context for async commands
}
```
- **`DynamicTableView` 3-sub-mode classifier**:
  - `context-list`: `Columns` match `["ACTIVE", "CONTEXT", "CLUSTER", "POLICY"]` regardless of `Tier` or `Narrative` (covers both `:ctx` and System 2 `list_kube_contexts`; calls `SetActiveResource(nil)`, supports `/` filter, `Enter` dispatches `ctx <row.ID>`).
  - `detail/YAML`: `view.Tier == engine.TierLocalFast && view.Narrative != ""` (`describe` carries `Rows[i].Ref == nil`, `yaml` carries `Columns: nil, Rows: nil`; `/` shows non-error hint; `Enter` is no-op; preserves `ActiveResource`).
  - `resource-list`: all other `DynamicTableView`s (calls `SetActiveResource(nil)` on `0` rows or `Ref == nil`; clears active `/` filter on non-in-place view transitions and `Esc`).
- **Bounded `ViewHistory` (max 50, FIFO oldest eviction)**: On any pushing view switch, append a `ViewHistoryEntry` snapshot (`View`, `Cursor`, `ScrollOffset`, `OriginCmd`, `OriginTarget`, `ActiveResource`), evicting index `0` when `len == 50`; on `Esc` history pop, restore the snapshot completely in-memory WITHOUT re-dispatching `OriginCmd`, clear active `/` filter, call `Dispatcher.SetActiveResource(snap.ActiveResource)`, and call `Dispatcher.PopView()` iff `snap.View.Kind != prevView.Kind`.
- **Bubbles v2 `textarea` & pre-delegation interception**: Set `ta.CharLimit = 64 * 1024` and `ta.MaxHeight = 0`; initialize `drawerOpen = (width >= 100)`; rebind `textarea.KeyMap.InsertNewline` to `shift+enter`/`alt+enter`/`ctrl+j`; disable `textarea.KeyMap.Paste`; intercept `Ctrl-C`, `Ctrl-V`, `Ctrl-T`, `Esc`, `Tab`, `FocusChat` `Enter`, `PgUp`/`PgDn`/`Ctrl-U`/`Ctrl-D`, and `tea.PasteMsg` in `Model.Update` BEFORE child-widget delegation (`FocusCommand`/`FocusFilter` also intercept `Ctrl-C`, `Ctrl-V`, `Esc`, `Enter`, `tea.PasteMsg`; blank `FocusCommand` `Enter` closes command bar cleanly to `FocusCanvas`); match both `"I"`/`"shift+i"` and `"G"`/`"shift+g"` on `tea.KeyPressMsg`.
- **Glamour v2 Markdown cache & `StripNonSGR`**: Use `glamour.WithStandardStyle("dark")` + `glamour.WithWordWrap(width)` ONLY (explicitly banning `WithAutoStyle()` and `WithEnvironmentConfig()`), strip non-SGR escapes (including Glamour v2 default OSC 8 hyperlinks) via `StripNonSGR`, and cache by `(entryID, contentHash, width)`.
- **`OverlayPayload` (`Ctrl-V`) sanitization & cap**: Count `<REDACTED` markers via `strings.Count(payload, "<REDACTED")` on the full raw payload, pretty-print JSON via `json.Indent` (or keep raw text on non-JSON), **unconditionally apply `SanitizeMultiline`** (clearing C1 `U+0080`–`U+009F` and DEL `0x7F` inside JSON strings), and apply an inclusive UTF-8-safe `<= 128 KiB` cap (reserving `16` bytes for `"\n... [truncated]"`).
- **Read-only `k9s` theme loader (`LoadTheme(skinsDir)`)**: Uses `os.DirFS(skinsDir)` + `io.LimitReader(f, (64<<10)+1)` (`gosec` G304 clean, ignoring directories, rejecting `len(data) > 64<<10`); when regular file `default.yaml` exists, evaluates ONLY `default.yaml` (never falling through to sibling files), otherwise picks the first alphabetical `*.yaml`; parses `gopkg.in/yaml.v3` paths `k9s.body.{fgColor,bgColor}`, `k9s.frame.border.{fgColor,focusColor}`, `k9s.frame.title.{fgColor,bgColor}`, `k9s.frame.status.{errorColor,highlightColor,addColor,modifyColor}`, and `k9s.views.table.{fgColor,bgColor,cursorFgColor,cursorBgColor,header.fgColor,header.bgColor}`; validates hex (`#RRGGBB`) / ANSI (`0`–`255`) per-field (falling back per-field on `"default"` or invalid tokens, and full-theme fallback on read/YAML syntax error).

### 3.5 Exhaustive Keybinding Collision Matrix (Zero Collisions)

| Key / Event | `OverlayPayload` | `OverlayHelp` | `FocusCommand` (`:`) | `FocusFilter` (`/`) | `FocusChat` (Copilot) | `FocusCanvas` (Normal) |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `Ctrl-C` | Cancel active lanes else Quit | Cancel active lanes else Quit | Cancel active lanes else Quit | Cancel active lanes else Quit | Cancel active lanes else Quit | Cancel active lanes else Quit |
| `Ctrl-V` | Close -> prior Focus | Open Payload | Open Payload | Open Payload | Open Payload | Open Payload |
| `Ctrl-T` | Ignored | Ignored | Ignored | Ignored | Close drawer (`drawerOpen=false`) -> Canvas (all widths) | Toggle drawer (`width < 100`: `drawerOpen=true` -> Chat) |
| `Esc` | Close -> prior Focus | Close -> prior Focus | Cancel -> Canvas | Clear filter + re-sync -> Canvas | Blur -> Canvas (keep draft) | Clear filter + re-sync else Pop ViewHistory + SetActiveResource |
| `Enter` | Ignored | Ignored | Execute Tier-0 (blank -> Canvas) | Keep filter -> Canvas | Dispatch NL (single-line `:` -> Tier-0; blank ignored) | `:ctx` switch / `:ns` scope / `describe` / detail no-op |
| `Shift+Enter` / `Alt+Enter` / `Ctrl+J` | Ignored | Ignored | Ignored | Ignored | Insert newline in composer | Ignored |
| `Tab` | Ignored | Ignored | Ignored | Ignored | Focus Canvas | Focus Chat (open drawer) |
| `tea.PasteMsg` | Ignored | Ignored | `SanitizeInline` (<= 4 KiB) | `SanitizeInline` (<= 4 KiB) | `SanitizeMultiline` (<= 64 KiB) | Auto-focus Chat + `SanitizeMultiline` (<= 64 KiB) |
| `PgUp` / `PgDn` / `Ctrl-U` / `Ctrl-D` | Scroll payload | Scroll help | Ignored | Ignored | Scroll Copilot transcript | Page table cursor / scroll detail & non-table canvases |
| `j` / `k` / `↑` / `↓` | Scroll payload | Scroll help | Input / cursor | Input / cursor | `j`/`k` text; `↑`/`↓` composer line | Table cursor / scroll detail & non-table canvases |
| `g` / `G` (`shift+g`) | Top / Bottom | Top / Bottom | Text input | Text input | Text input | Top / Bottom row or viewport scroll |
| `l` / `d` / `y` / `I` (`shift+i`) / `t` / `r` | Ignored | Ignored | Text input | Text input | Text input | Logs / Describe / YAML / Diagnose (`Deep:false`) / Topo dir / Refresh `(originCmd, originTarget)` |
| `1` / `2` / `3` / `4` | Ignored | Ignored | Text input | Text input | Text input | Trigger `Chips[0..3]` (`TierLocalFast` -> Tier-0; other tiers -> open drawer + `aiStreaming`; out-of-range no-op) |
| `:` / `/` / `i` / `?` / `q` | `q` Close | `?`/`q` Close | Text input | Text input | Text input | Command / Filter / Chat / Help / Cancel both lanes & Quit |

### 3.6 `cmd/kais-tui` CLI Flag Surface & Testable DI Seam
- Flags: `-n/--namespace`, `--context`, `--kubeconfig`, `--config`, `--readonly`, `--airgapped`, `--view` (default `:po`).
- Must pass `cfg.Fallback.SkinsDir` into `Options.K9sSkinsDir` and keep `Options.StartupNotice` visible in a persistent slot across initial `:po` completion.
- Dependency-injection seam `tuiDeps` (`stdout`, `stderr`, `auditPath`, `sessionDir`, `readerFactory`, `contextManagerFactory`, `runProgram func(model tea.Model) error`) enabling hermetic flag/startup/degradation/in-cluster/cleanup tests in `cmd/kais-tui/root_test.go`.

### 3.7 Dual-Lane Race-Free Bubble Tea v2 Async & Streaming Protocol
1. **AI Streaming lane** (`aiStreaming`, `aiReqID`, `aiCancel`, `aiCh`): runs `ActionNaturalLanguage` and non-`TierLocalFast` `ActionChipClick` (opening Copilot drawer when hidden) with `SessionID: m.sessionID` and NO `Tier0Timeout`. Starting AI while `tier0Loading` is true FIRST cancels `tier0Cancel()`, bumps `tier0ReqID`, and sets `tier0Loading = false`. Worker runs with `context.WithCancel(m.baseCtx)`, buffered `ch := make(chan tea.Msg, 64)`, and `defer close(ch)`. Incremental `StreamDelta` forwards non-empty `Text`/`ToolName` even when `Done: true` (ignoring only the `Done` flag until `aiDoneMsg` / channel close). `aiDeltaMsg{reqID, delta}` uses `select { case ch <- msg: case <-reqCtx.Done(): }`; `aiDoneMsg{reqID, view, err, ...}` uses non-blocking `select { case ch <- msg: default: }` and `waitAIMsg(ch)` emits `aiClosedMsg{reqID}` when `!ok` so external `Options.BaseCtx` cancellation never drops completion or wedges `aiStreaming = true`.
2. **Tier-0 RPC lane** (`tier0Loading`, `tier0ReqID`, `tier0Cancel`): runs all Tier-0 dispatches as direct `tea.Cmd` closures under `context.WithTimeout(m.baseCtx, m.tier0Timeout)` returning `tier0DoneMsg{reqID, view, err, originCmd, originTarget, pushHistory}` (zero channel, so `DeadlineExceeded` always resolves `tier0Loading = false`). Starting a new Tier-0 command cancels any superseded `tier0Cancel`.
3. **Concurrency Guard**: While `aiStreaming` is true, ALL overlapping `Dispatcher.Dispatch` triggers (new NL prompts, `:ctx`/`:context`/`:contexts` from any entry point, `:ns`, Tier-0 commands, `Enter`, chips) return a non-destructive footer hint (`"AI stream active — press Ctrl-C to cancel first"`), while local UI controls (scrolling, `Ctrl-V`, `?`, `Ctrl-T`, typing draft, `Ctrl-C`, `q`) remain 100% responsive.
4. **Cancellation & Quit**: `Ctrl-C` cancels EVERY active lane (`aiCancel` and `tier0Cancel`), appending `"[Stream cancelled by user]"` to Copilot if `aiStreaming` was active or showing a footer hint if only `tier0Loading` was active, bumps cancelled lane `reqID`s to drop stale messages, clears active lane flags, and returns `tea.Quit` ONLY when both lanes were idle. `q` in `FocusCanvas` cancels both `aiCancel` and `tier0Cancel` before returning `tea.Quit`. `cmd/kais-tui` executes `defer cleanup()` (`ContextManager.Close()`) on all exit paths.

---

## 4. Policy, Security & Quality Constraints

- [ ] **Firewall Isolation (Rules 1, 2, 3)**: `kaiscore/**` and `kaiscore/go.mod` contain zero `charm.land`, `github.com/charmbracelet`, or `github.com/derailed` imports; `cmd/**` and `internal/tui/**` contain zero `k8s.io/*`, `google.golang.org/adk`, `google.golang.org/genai`, or `github.com/derailed` imports; `internal/tui/**` contains zero `github.com/cc4i/kais/kaiscore/pkg/k8s` or `github.com/cc4i/kais/kaiscore/pkg/agent` imports.
- [ ] **SafeProjection & Zero Disk Kubeconfig Writes**: `describe` and `yaml` derive 100% of rows and YAML from `redact.Scrubber.Project` across all 9 Kinds (with `doc.Labels` scrubbed via `case map[string]string:` in `Scrubber.scrubValue` and inclusive `<= 64 KiB` cap); `logs` runs single-pass behind `2 MiB` cap (supporting `> 1 MiB` lines, `LogOptions.TailLines: 200`, trailing `200` lines, inclusive `<= 32 KiB` cap) through `Scrubber.ScrubText`; `:ctx` switching never mutates `~/.kube/config` on disk; `Ctrl-V` clears per turn and across context switches and surfaces live S1/S2 payloads with `turnGen` + `ctx.Err()` + `inFlightTurnID` isolation (and inclusive `<= 128 KiB` cap).
- [ ] **Terminal Injection Defense**: `SanitizeMultiline`, `SanitizeInline`, and `StripNonSGR` (including over cached Glamour v2 output to strip OSC 8 links and unconditionally after `json.Indent` in `OverlayPayload`) strip 7-bit CSI/OSC/DCS/APC/PM/SOS/ESC, 8-bit C1, DEL, and unsafe C0 controls and normalize `\r`/`\t`; `tea.View` contains zero injected/non-SGR escape sequences; `tea.PasteMsg` is UTF-8-safely capped (`64 KiB` chat/canvas, `4 KiB` command/filter).
- [ ] **Non-Mutating Phase 2**: Default `PolicyObserve` enforced; `DiffConfirmationView` renders preview-only without calling `ApplyPatch`.
- [ ] **SSH, Performance, Coverage & Anti-Shortcut Gate**: `tea.View{AltScreen: true}`, Glamour v2 `WithStandardStyle` + cache + `StripNonSGR` (banning `WithAutoStyle` and `WithEnvironmentConfig`), `< 100 ms` full-frame `Model.View()` redraw on 1,000-row table, `go test -count=1 -race -cover ./...` `>= 80%` on `kaiscore/pkg/orchestrator` and `internal/tui`, standalone `GOWORK=off` `bin/kais-cli < 35 MB`, and `scripts/verify.sh` exits non-zero on any `TODO:`/`FIXME:` stub in production Go directories.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] Three rounds of `spec-validator` (R1: `docs/reviews/2026-12-02-phase2-generative-bubbletea-tui-spec-validation.md`, R2: `docs/reviews/2026-12-02-phase2-generative-bubbletea-tui-spec-validation-r2.md`, R3: `docs/reviews/2026-12-02-phase2-generative-bubbletea-tui-spec-validation-r3.md`); all confirmed findings and high-signal FYIs integrated into this v4 revision
- **Sign-off**: [x] Approved by @cc4i on 2026-12-02 ("option A")
- **Ready for Stage 3 (Build)**: `docs/plans/2026-12-02-phase2-generative-bubbletea-tui-phase-1.md`
