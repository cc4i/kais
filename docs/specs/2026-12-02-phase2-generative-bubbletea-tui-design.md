---
slug: phase2-generative-bubbletea-tui
kind: spec
status: draft
---

# Spec: Generative Bubble Tea v2 TUI Shell (`cmd/kais-tui`, Path D) + `k9s` Keymap (v3.1)

**Linked Intent**: [`docs/intent/2026-12-02-phase2-generative-bubbletea-tui-intent.md`](../intent/2026-12-02-phase2-generative-bubbletea-tui-intent.md)  
**Author**: Architect Agent  
**Date**: 2026-12-02  
**Status**: Draft (v3.1 — Revised from Round-1 & Round-2 reviews + Mermaid diagrams & S1 error-path/reset tightening)

---

## 1. Overview & Scope

- **Summary**: Build the Phase 2 Path D generative Terminal UI (`cmd/kais-tui/` + `internal/tui/`) on Bubble Tea v2 (`charm.land/bubbletea/v2`), Lip Gloss v2 (`charm.land/lipgloss/v2`), Bubbles v2 (`charm.land/bubbles/v2`), and Glamour v2 (`charm.land/glamour/v2`), wired to the centralized `kaiscore/pkg/orchestrator` and `kaiscore/pkg/engine` contracts. Extend `kaiscore` with minimal pure-Go Tier-0 inspection verbs (`ns`, `logs`, `describe`, `yaml`, `topo --bottom-up`), workspace synchronization (`SetActiveResource`, `SetNamespace`, deep-copied `Workspace()`, context-switch clearing of `ViewStack`/`ActiveView`/`LastPayload`/`SessionID`), typed `agent.ErrMissingAPIKey` (naming the missing env var), live S1/S2 outbound payload reporting with turn-ID isolation, and all-namespaces multi-container pod-log support so `internal/tui` never imports `pkg/k8s` or `pkg/agent`.
- **Target Users**: Kubernetes SREs and platform engineers operating clusters locally or over SSH.
- **In Scope**:
  - Root Go module (`go.mod`) and Go workspace (`go.work` covering `.` and `./kaiscore`), plus `Makefile` `build` (`bin/kais`), standalone `GOWORK=off` `build-cli` (`bin/kais-cli < 35 MB`), dual-module `cover`, and hard-fail `TODO:`/`FIXME:` gate in `scripts/verify.sh`.
  - Extended architectural firewalls (root `.golangci.yml`, `kaiscore/.golangci.yml`, `kaiscore/pkg/engine/firewall_test.go`, `internal/tui/firewall_test.go`) denying `charm.land` in `kaiscore/**`, denying `k8s.io/*` (including `apimachinery`), `google.golang.org/adk`, `google.golang.org/genai`, and `github.com/derailed` across both `cmd/**` and `internal/tui/**`, and denying `github.com/cc4i/kais/kaiscore/pkg/k8s` and `github.com/cc4i/kais/kaiscore/pkg/agent` inside `internal/tui/**`.
  - Pure-Go `kaiscore` extensions: `SetActiveResource`, `SetNamespace`, normalized initial `deps.Namespace`, Tier-0 `ns`/`namespace`/`namespaces`, `logs`, `describe`, `yaml` (derived strictly from `SafeProjection` across all 9 branched Kinds with scrubbed `doc.Labels`), `topo --bottom-up`, per-verb target/namespace resolution (`cmd.target` > `act.Target` > `ActiveResource`), namespace-bearing `FormatPerfView`/`FormatGraphView` chips, `ActionChipClick` deep-tier routing (`act.Deep`), `signals/collector.go` pod-namespace + container-name fix, `agent.ErrMissingAPIKey`, turn-scoped S1+S2 `LastPayload` capture/reset, and full context-switch state clearing (`ViewStack`, `ActiveView`, `LastPayload`, `SessionID`, `Namespace`, `ActiveResource`).
  - Zero-collision modal focus state machine (`FocusCanvas`, `FocusCommand`, `FocusFilter`, `FocusChat`, `OverlayPayload`, `OverlayHelp`) with full `k9s`-compatible keybindings, bounded authoritative TUI `ViewHistory` (max 50, aligned with `WorkspaceState.ViewStack` max 50), read-only `~/.config/k9s/skins` theme loader (`os.DirFS`, `(64<<10)+1` rejection), and per-context chat `SessionID` rotation.
  - Native nil-safe renderers for all 5 typed `ViewSpec` kinds (`DynamicTableView` with 3 explicit sub-modes, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`, `DiffConfirmationView`) with `SanitizeMultiline` / `SanitizeInline` escape neutralization, viewport scrolling on all non-table canvases, cached static-style Glamour v2 Markdown rendering, responsive layout (`0x0`, `40x10`, `80x24`, `120x36`), `< 100 ms` full-frame redraw budget, dual-lane race-free async execution (`Ctrl-C` cancel, `q` cleanup), `Ctrl-V` payload inspector, and safe multi-line SSH `tea.PasteMsg` handling.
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
Then the TUI starts cleanly in Tier-0 observe mode (DeepAgent == nil) with header badge "S2: key missing" and a non-fatal StartupNotice naming the profile and missing env var
Given a local kubeconfig with valid contexts whose current-context is unset and no "--context" flag is supplied
When the operator launches "kais --view :no"
Then unset current-context overrides "--view" and launches directly into ":ctx" so the operator can pick a local context immediately
Given local kubeconfig defines zero contexts (k8s.ErrNoLocalContexts) and both "--kubeconfig" and "--context" are empty
When the operator launches "kais"
Then cmd/kais-tui falls back to tuiDeps.readerFactory (in-cluster config), exiting non-zero if "--kubeconfig" or "--context" was supplied or if readerFactory fails
Given the initial "--view" cluster RPC fails (e.g., RBAC 403 or cluster unreachable)
When the operator launches "kais"
Then the TUI enters AltScreen with an empty canvas and a sanitized error flash in the status footer so ":ctx" and "q" remain usable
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
When the operator presses "j" to select row 1 ("frontend/web-app-8b4d")
Then the cursor moves to row 1 and Dispatcher.SetActiveResource is called with "frontend/web-app-8b4d"
And pressing "Enter" dispatches Tier-0 "describe" targeting "frontend/web-app-8b4d" (inheriting Namespace "frontend" even though Workspace.Namespace == "")
Given FocusCanvas is active on the ":ns" table with row "payments" (Ref.Resource == "namespaces") selected
When the operator presses "Enter"
Then the TUI dispatches Tier-0 "ns payments", persisting Workspace.Namespace="payments" and opening ":po" in "payments"
Given FocusCanvas is active on the ":ctx" table (context-list sub-mode: Columns ACTIVE, CONTEXT, CLUSTER, POLICY)
When ":ctx" loads
Then Dispatcher.SetActiveResource(nil) is called so stale prior-view resources cannot be targeted, cursor navigation via j/k works, and pressing "Enter" on row "prod-gke" dispatches Tier-0 "ctx prod-gke"
And switching context never modifies ~/.kube/config on disk, updates PolicyMode, resets Workspace.ActiveView="", clears Workspace.ViewStack, Workspace.LastPayload, Workspace.SessionID, Workspace.Namespace, Workspace.ActiveResource, TUI ViewHistory, and active table filter, and rotates TUI SessionID
```

#### Scenario 2.2: `l`, `d`, `y`, `Shift-I`, `r`, and `t` strictly respect `SafeProjection`, target precedence, and chaining
```gherkin
Given FocusCanvas has Secret "payments/stripe-secret" selected whose raw data contains "sk_live_secretvalue" and annotation "kubectl.kubernetes.io/last-applied-configuration"
When the operator presses "y" (YAML) or "d" (Describe)
Then Orchestrator.Dispatch calls reader.Get, infers canonical Kind across all 9 SafeProjection kinds if empty, and projects exclusively through redact.Scrubber.Project (also scrubbing doc.Labels when doc.Raw lacks metadata.labels)
And BOTH describe summary rows (Kind, APIVersion, Name, Namespace, Created, Labels, Annotations, Status) AND the YAML Narrative derive solely from the projected map, with "<REDACTED:N bytes>", stripped managedFields and last-applied-configuration, and UTF-8-rune-safe truncation appending "\n... [truncated]"
And describe/yaml/logs update ActiveResource to the resolved target ref (so explicit ":describe deploy/foo" followed by "y" targets deploy/foo, and chaining "d" -> "y" on a selected row preserves ActiveResource)
Given FocusCanvas has a multi-container Pod "payments/payments-api-7f9d" (containers ["api", "istio-proxy"]) selected whose logs contain "Authorization: Bearer eyJ..."
When the operator presses "l" (Logs)
Then Orchestrator.Dispatch reads PodLogs for default container "api" (or explicit -c, falling back to "" if pods/get is RBAC-denied) in a single pass bounded by 2 MiB, closes the stream, runs signals.ExtractLogMetrics, and captures a scrubbed UTF-8-safe tail (<= 200 lines, <= 32 KiB) in ViewSpec.Narrative
And zero raw bearer tokens appear in the rendered LogAnomalyView
When the operator presses "l" on an unsupported kind (e.g., Node or Secret) or a workload with 0 matching pods (strictly honoring spec.selector.matchLabels when present, using prefix fallback only when matchLabels is absent)
Then Orchestrator.Dispatch returns an explicit actionable error displayed in the status footer
When the operator presses "Shift-I" ("I" or "shift+i") on Pod "payments/payments-api-7f9d" in all-namespaces mode
Then the TUI dispatches Tier-0 Action{Kind: ActionShortcut, Input: "diagnose", Target: activeResource, Deep: false}
And signals.Collector.AnalyzeWorkload fetches pod logs using p.Ref.Namespace ("payments") and default container "api"
And handleDiagnose preserves the resolved Pod ResourceRef as ActiveResource (not overwriting it with hardcoded "deployments") so chaining "Shift-I" -> "d"/"y"/"l" targets the Pod cleanly
When the operator presses "t" on a TopologyGraphView with root "payments/payments-api"
Then the TUI dispatches Tier-0 "topo --bottom-up" (toggling back to "topo" on next press) with Target=&view.Graph.Root in-place without pushing onto ViewHistory; pressing "t" on non-TopologyGraphView or nil Graph shows a non-error hint
When the operator presses "r" on a Tier-0 view
Then the TUI re-dispatches that view's saved (originCmd, originTarget) in-place without pushing onto ViewHistory (and shows a non-error hint on NL or Diff views without spending LLM tokens)
```

#### Scenario 2.3: Command bar (`:`), `:ns -` / `:ns all` / `-A` / `-n` parsing, live `/` filter, `?` Help, and `Esc` precedence
```gherkin
Given FocusCanvas is active on ":po"
When the operator presses ":" and runs ":ns payments", then ":po -n all", then ":ns -", then ":no"
Then ":ns payments" persists Workspace.Namespace="payments" and lists Pods in "payments"
And ":po -n all" (and ":po -A") runs a one-shot all-namespaces Pod query without overwriting Workspace.Namespace
And ":ns -" (and ":ns all" / ":namespaces -") normalizes Workspace.Namespace to "" and lists all-namespace Pods
And printable keys typed in FocusCommand never trigger canvas hotkeys (j, k, l, d, y, I, t, r, q, 1-4)
When the operator presses "/" on a resource-list or context-list DynamicTableView and types "zzznomatch"
Then rows filter live on each keystroke (case-insensitive), cursor clamps, and SetActiveResource(nil) is called at 0 matches (so l/d/y/Enter flash an error instead of acting on a hidden resource)
When the operator clears the filter via "Esc" (in FocusFilter or FocusCanvas)
Then all rows restore, cursor clamps, and SetActiveResource immediately re-syncs to the visible row's Ref (or nil on ":ctx" / empty table)
And pressing "/" on a detail/YAML view or any non-table canvas shows a non-error hint without altering ActiveResource
When the operator presses "?" in FocusCanvas
Then OverlayHelp opens showing categorized keybindings (Navigation, Inspection, Copilot, Overlays), scrolls with j/k/PgUp/PgDn/g/G, and pressing "?", "q", or "Esc" closes it and restores the prior FocusMode
When the operator navigates ":po" -> "perf payments-api" -> ":no" -> "describe" and presses "Esc" repeatedly
Then Overlay close runs first (restoring prior FocusMode), then Filter clear (re-syncing ActiveResource), then Chat blur (preserving draft), then popping bounded ViewHistory (max 50), restoring cursor, (originCmd, originTarget), calling Dispatcher.SetActiveResource(restoredTarget), and calling Dispatcher.PopView() iff the popped ViewKind differs from the current ViewKind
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
Then DynamicTableView renders resource-list, context-list, or TierLocalFast detail/YAML sub-modes cleanly (scrolling detail/YAML via j/k/PgUp/PgDn/Ctrl-U/Ctrl-D/g/G and never rendering System 2 Narrative on the left canvas)
And PerformanceCanvasView renders CFS throttle %, memory headroom %, 24h OOM count, HPA status (or "No HPA" when HPAMaxReplicas == 0), PDB status (or "No PDB" when !HasPDB), probe/EndpointSlice health, Log Error Rate/min + p50/p95/p99, DegradedSources warning banner when non-empty, and scrubbed LogSamples
And TopologyGraphView renders direction, root, counts, DAG edges with [BROKEN]/[MISSING]/[0 ENDPOINTS] badges, and PDB blocker callouts
And LogAnomalyView renders summary metrics, clustered signature table, and renders the scrubbed log tail ONLY when view.Tier == engine.TierLocalFast && view.Narrative != "" (never displaying System 2 Markdown as pod logs)
And DiffConfirmationView renders PolicyObserve ("observe (RO)"), PolicyPropose ("propose (DryRunAll)"), or PolicyAutoSafe banner, target ResourceVersion, PDBWarnings, colored unified diff (- red, + green), and Esc dismiss footer with zero cluster mutation in Phase 2
And all 4 non-table canvases support j/k/Up/Down/PgUp/PgDn/Ctrl-U/Ctrl-D/g/G vertical scrolling, and any nil typed sub-pointer renders a safe fallback state without panicking
```

#### Scenario 3.2: Terminal resize (`0x0`, `40x10`, `80x24`, `120x36`), `Ctrl-T` focus, `k9s` skins, and ANSI/C1/OSC sanitization
```gherkin
Given the TUI renders at 0x0 (pre-resize), 40x10, 80x24, or 120x36
When full-frame Model.View() runs
Then View() returns a valid tea.View with AltScreen=true without panic
And every rendered line fits within width (lipgloss.Width(line) <= W for W >= 80) and total line count never exceeds height (for H > 0)
And closing the Copilot drawer via Ctrl-T from FocusChat ALWAYS transitions focus to FocusCanvas at ANY width (< 100 or >= 100), while opening via Ctrl-T from FocusCanvas at width < 100 transitions focus to FocusChat
And full-frame Model.View() redraw of a 1,000-row DynamicTableView completes in under 100 ms
Given Options.K9sSkinsDir (wired from cfg.Fallback.SkinsDir) points to a directory with default.yaml (or first alphabetical *.yaml)
When LoadTheme runs via os.DirFS reading io.LimitReader(f, (64<<10)+1) (strictly read-only, ignoring directories)
Then files > 64 KiB, unreadable files, or invalid YAML silently fall back to the built-in theme
And valid #RRGGBB / ANSI (0-255) color overrides apply per-field while unrecognized tokens (including "default") fall back per-field without discarding valid sibling fields
Given untrusted cluster text contains 7-bit CSI ("\x1b[2J"), BEL-terminated OSC 52 ("\x1b]52;c;cHduZWQ=\x07"), ST-terminated OSC ("\x1b]0;pwn\x1b\\"), DCS/APC/PM/SOS, 2-byte ESC reset ("\x1bc"), 8-bit C1 ("\u009b2J"), DEL ("\x7f"), bare "\r", or "\t"
When SanitizeMultiline (normalizing \r\n and \r -> \n, expanding \t -> 4 spaces, leaving zero \x1b/C1/DEL/other-C0 bytes) or SanitizeInline (collapsing \r/\n/\t to single spaces) processes it before Glamour v2 or Lip Gloss styling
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
Then the TUI attaches the active per-context SessionID, shows live tool badges and streaming chunks, ignores StreamDelta{Done: true} until aiDoneMsg finalizes once, and renders the Markdown narrative EXCLUSIVELY in the Copilot pane using cached static Glamour v2 (WithStandardStyle, never WithAutoStyle or WithEnvironmentConfig)
And PgUp/PgDn and Ctrl-U/Ctrl-D scroll the Copilot chat transcript while Up/Down navigate composer lines
And the left viewport swaps to PerformanceCanvasView pushing the prior view onto ViewHistory, syncs ActiveResource from Performance.Target, and displays positional "[1] <Label>" and "[2] <Label>"
When the operator presses "1" (TierLocalFast) in FocusCanvas
Then it executes on the Tier-0 lane with explicit cmd.target and -n taking precedence over activeResource
When the operator presses "2" (TierSystem2Deep or TierSystem1Fast) in FocusCanvas
Then it executes on the aiStreaming lane with Action{Kind: ActionChipClick, Input: chip.Command, Target: activeResource, Deep: true, SessionID: currentSessionID} (exempt from Tier0Timeout, streaming into Copilot, subject to aiStreaming concurrency guard)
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
And the TUI detects ClusterContext changed, updates header to "prod-gke" / PolicyMode "observe" / ns "all" / selected "none", clears ViewHistory and table filter, and rotates SessionID for the new cluster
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
Then Orchestrator clears Workspace.LastPayload="" and calls ResetOutboundPayload() before invoking S1/S2 so Turn 1's payload can never reappear if Turn 2 fails early, is cancelled before BeforeModelCallback, or is blocked for an unredacted secret
Given System 1 DecisionRouter transmits a scrubbed JSON request (even if HTTP returns 5xx/timeout or PolicyGate.CheckMutation subsequently denies the turn)
Then Orchestrator captures S1's outbound JSON into Workspace.LastPayload immediately upon Route returning, superseded by System 2's live BeforeModelCallback payload once S2 fires
Given Turn 1 on "dev-gke" is cancelled via "Ctrl-C" and the operator immediately runs ":ctx prod-gke" while Turn 1 is still unwinding
Then Turn 1's inFlightTurnID and startedCtx no longer match the active turn/context, so unwinding Turn 1 never writes "dev-gke"'s payload into "prod-gke"
And OverlayPayload counts markers via strings.Count(payload, "<REDACTED"), pretty-prints JSON via json.Indent (falling back to SanitizeMultiline on non-JSON), caps at 128 KiB UTF-8-safely, and scrolls via j/k/PgUp/PgDn/g/G
```

#### Scenario 5.2: `Ctrl-C` cancels active AI stream or Tier-0 RPC without quitting; idle `Ctrl-C` and `q` quit cleanly
```gherkin
Given an AI stream emitting > 64 rapid StreamDelta chunks is actively running on the aiStreaming lane
When the operator presses "Ctrl-C" from any focus mode or overlay
Then aiCancel() is invoked immediately and both aiDeltaMsg and aiDoneMsg sends unblock via select on <-reqCtx.Done() (zero leaked goroutines)
And the TUI remains open (does NOT return tea.Quit), marks aiStreaming=false, appends "[Stream cancelled by user]" in Copilot, and ignores late messages with mismatched aiReqID
Given a Tier-0 RPC is running on the tier0Loading lane (with aiStreaming=false)
When the operator presses "Ctrl-C" or Tier0Timeout (15s) expires
Then tier0Cancel() cancels the RPC, tier0DoneMsg always arrives cleanly (direct tea.Cmd, never wedging tier0Loading), and a footer hint appears without polluting the Copilot chat feed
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
      TUI->>TUI: Set aiStreaming=true, bump aiReqID, ch=make(chan tea.Msg, 64)
      TUI->>AI: Spawn worker goroutine + waitAIMsg(ch)
      AI->>Orch: Dispatch(reqCtx, action, onDelta)
      loop Incremental Deltas
        Orch-->>AI: StreamDelta (ignore Done=true)
        AI-->>TUI: select send aiDeltaMsg or reqCtx.Done() -> waitAIMsg(ch)
      end
      Orch-->>AI: Final ViewSpec or error
      AI-->>TUI: select send aiDoneMsg or reqCtx.Done(), defer close(ch)
      TUI->>TUI: On aiDoneMsg: finalize once, clear aiStreaming=false
    end
  end

  opt Ctrl-C Pressed
    Op->>TUI: Ctrl-C (from any FocusMode or Overlay)
    alt aiStreaming is true
      TUI->>TUI: aiCancel(), bump aiReqID, aiStreaming=false, append cancelled notice in Copilot
    else tier0Loading is true
      TUI->>TUI: tier0Cancel(), bump tier0ReqID, tier0Loading=false, footer hint only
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
  Orch->>S2: ResetOutboundPayload()
  Orch->>S1: Route(ctx, scrubbedReq)
  S1->>S1: Clear lastOutboundPayload="" on entry, encode SetEscapeHTML(false)
  S1->>S1: Save wire JSON before HTTPClient.Do (survives 5xx/timeout/decode err)
  S1-->>Orch: DecisionResult or ErrDecisionUnavailable
  Orch->>Orch: Persist S1 payload into LastPayload (via DecisionResult or outboundReader)
  opt MutationIntent == true
    Orch->>Gate: CheckMutation("dev-gke", ...)
    Note over Orch,Gate: On denial, S1 payload remains inspectable in Ctrl-V
  end
  Orch->>S2: Analyze(reqCtx, ws, onDelta)
  S2->>S2: CallbackGuard.ResetTurn() + BeforeModelCallback captures scrubbed JSON

  opt Operator Presses Ctrl-V Mid-Turn
    TUI->>Orch: Workspace()
    Orch->>CtxMgr: CurrentContext() == "dev-gke"
    Orch-->>TUI: Returns live S2 payload (or S1 fallback) when inFlightTurnID>0 and ctx matches
  end

  opt Ctrl-C Cancel Followed Immediately by :ctx prod-gke
    TUI->>Orch: Dispatch ":ctx prod-gke"
    Orch->>CtxMgr: SwitchContext("prod-gke")
    Orch->>Orch: syncContext() clears Namespace, ActiveResource, ViewStack, ActiveView, LastPayload, SessionID, inFlightTurnID=0
    Orch->>S2: ResetOutboundPayload()
    S2-->>Orch: Unwinding Turn 1 returns context.Canceled
    Orch->>Orch: Check inFlightTurnID==1 && liveCtx=="dev-gke" -> false (drop stale dev-gke payload)
  end

  Note over Orch,S2: On normal/error exit where inFlightTurnID==myTurnID, Orch resets inFlightTurnID=0
```

### 3.3 Pure-Go `kaiscore` Extensions (Zero TUI Dependencies)
1. **`kaiscore/pkg/engine/contracts.go` & `views.go`**:
   - Add `OutboundPayload string` to `DecisionResult`; cap `WorkspaceState.ViewStack` at 50 entries inside `PushView`.
   - Update `FormatPerfView` and `FormatGraphView` default `[1]` chip commands to append `-n <ns>` whenever `Target.Namespace` / `Root.Namespace` is non-empty.
2. **`kaiscore/pkg/redact/project.go`**:
   - Scrub `doc.Labels` via `s.scrubValue("labels", doc.Labels)` when `doc.Raw` lacks `metadata.labels`.
3. **`kaiscore/pkg/agent/`**:
   - `models.go`: Export `var ErrMissingAPIKey = errors.New("missing API key for non-local model profile")`; `missingKey` wraps `ErrMissingAPIKey` and names `profile.APIKeyEnv` (or provider default `GEMINI_API_KEY`, `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`).
   - `callbacks.go` & `runtime.go`: Add `CallbackGuard.ResetTurn()` (clearing `toolCalls` and `lastOutboundPayload`) called at `Runtime.Analyze` start, plus `(*Runtime).ResetOutboundPayload()` (satisfying an internal `payloadResetter` interface in `pkg/orchestrator` without breaking `engine.DeepAgent`).
   - `decision.go`: Encode `decisionWireRequest` with `SetEscapeHTML(false)`, clear `lastOutboundPayload = ""` at `Route` entry (before early returns on `ctx.Err()`, `--airgapped`, or missing API key), store scrubbed outbound JSON under mutex right before `HTTPClient.Do` (accessible via `LastOutboundPayload()` even on HTTP 5xx/timeout/decode error), and populate `DecisionResult.OutboundPayload`.
4. **`kaiscore/pkg/signals/collector.go`**:
   - In step 9 (`PodLogs` loop), resolve `podNS := p.Ref.Namespace; if podNS == "" { podNS = ns }` and default container `firstContainerName(p)` before calling `c.reader.PodLogs`.
5. **`kaiscore/pkg/orchestrator/router_tier0.go` & `orchestrator.go`**:
   - `Orchestrator.New`: normalize `deps.Namespace` (`"all"`/`"-"` -> `""`).
   - `parsedCommand`: `verb`, `target`, `namespace`, `hasNamespace bool`, `allNamespaces bool`, `container string`, `bottomUp bool`. Accept bare `"-"` as `cmd.target`; parse `-n`/`--namespace` (`all`/`-` -> `""`), `-A`/`--all-namespaces`, `-c`/`--container`, and `--bottom-up`.
   - `SetActiveResource(ref *engine.ResourceRef)` and `SetNamespace(ns string)` (`"all"`/`"-"`/`""` -> `""`).
   - `syncContext()`: on context change, clears `Namespace = ""`, `ActiveResource = nil`, `ViewStack = nil`, `ActiveView = ""`, `LastPayload = ""`, `SessionID = ""`, `inFlightTurnID = 0`, `inFlightCtx = ""`, and calls `ResetOutboundPayload()` if implemented by `DeepAgent`.
   - `Workspace()`: deep-copies `ActiveResource` (`*engine.ResourceRef`) and `ViewStack`; checks live `ContextManager.CurrentContext()` (when non-nil) and surfaces live `DeepAgent.LastOutboundPayload()` ONLY when `inFlightTurnID > 0 && inFlightCtx == liveCtx && liveCtx == o.workspace.ClusterContext`.
   - Turn-scoped payload capture: at the start of `handleNaturalLanguage` and `handleDiagnose(Deep: true)`, clear `o.workspace.LastPayload = ""`, call `ResetOutboundPayload()` if available, stamp monotonic `myTurnID` + `startedCtx` (and clear `o.inFlightTurnID = 0`, `o.inFlightCtx = ""` via `defer` under `o.mu` whenever `o.inFlightTurnID == myTurnID` on exit); immediately after `DecisionRouter.Route` returns (on success, `ErrDecisionUnavailable`, or error), persist non-empty S1 outbound JSON from `DecisionResult.OutboundPayload` or an internal `outboundReader` (`LastOutboundPayload() string`) interface assertion on `DecisionRouter` (before `PolicyGate.CheckMutation` and `DeepAgent.Analyze`) gated on `o.inFlightTurnID == myTurnID && liveCtx == startedCtx`; on `DeepAgent.Analyze` return (success or error/cancel), persist non-empty live S2 payload ONLY when `o.inFlightTurnID == myTurnID && liveCtx == startedCtx`.
   - `handleNaturalLanguage`: when `deepRes.CapturedView == nil`, pass `nil` view to `updateWorkspace` (skipping `PushView` while preserving CLI synthetic `"kais AI Response"` return); when `deepRes.CapturedView != nil`, sync `ActiveResource` from `CapturedView.Performance.Target` or `CapturedView.Graph.Root` when context unchanged.
   - `Dispatch`: routes `ActionChipClick` with `act.Deep == true` to `handleNaturalLanguage`.
   - Per-verb target resolver (`cmd.target` > `act.Target` > `ActiveResource`; bare-name defaults: `logs` -> `pods`, `perf`/`topo`/`diagnose` -> `deployments` preserving matching ref GVR, `describe`/`yaml` -> inherit `ActiveResource` GVR else usage error; namespace order: `-n` -> `kind/ns/name` -> `act.Target.Namespace` -> `ActiveResource.Namespace` -> `Workspace.Namespace`, cleared for cluster-scoped GVRs; strict `"namespace required"` only on `describe`/`yaml`/`logs`; non-empty target required on `perf`/`topo`/`diagnose`).
   - Tier-0 verbs:
     - `ns`/`namespace`/`namespaces [name]`: no target lists `GVRNamespaces`; with target calls `SetNamespace(cmd.target)` and lists `GVRPods` in the normalized namespace.
     - `logs [target] [-c container]`: supports `pods` and workloads (`deployments`, `statefulsets`, `daemonsets`, `replicasets`, `jobs`: strict `spec.selector.matchLabels` when present, prefix `<name>-` fallback only when absent); defaults container to `spec.containers[0].name` (falling back to `""` on `pods/get` RBAC denial); reads once behind `io.LimitReader(rc, 2<<20)`, closes stream, runs `ExtractLogMetrics`, populates UTF-8-safe scrubbed tail (`<= 200` lines, `<= 32 KiB` with `\n... [truncated]`), updates `ActiveResource` to `&podRef`.
     - `describe [target]` & `yaml [target]`: calls `reader.Get`, infers canonical `Kind` across all 9 SafeProjection kinds if empty, projects via `Scrubber.Project(*doc)`, derives ALL `describe` summary `(FIELD, VALUE)` rows AND YAML `Narrative` strictly from the projected map (`yaml` sets `Columns: nil, Rows: nil`), UTF-8-safe capped at `64 KiB`, updates `ActiveResource` to `&resolvedRef`.
     - `topo [target] [--bottom-up]`: honors `--bottom-up` (`g.BottomUp`) vs default `g.TopDown`.
     - `diagnose [target]`: preserves resolved `targetRef` for `g.TopDown`, `perfRep.Target` (when `perfRep != nil` before `FormatPerfView`), and `ActiveResource` (never clobbering Pod refs with `deployments`), propagates `perfErr` when `AnalyzeWorkload` fails.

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

type Options struct {
	Dispatcher    Dispatcher
	InitialView   string               // default ":po" (overridden to ":ctx" if current-context unset)
	RedactionMode engine.RedactionMode // shown in header and Ctrl-V modal
	S1Label       string               // e.g. "gemini-decision-1" or "off"
	S2Label       string               // e.g. "gemini-4-neon", "unconfigured", or "key missing"
	K9sSkinsDir   string               // wired from cfg.Fallback.SkinsDir (read-only)
	StartupNotice string               // optional non-fatal warning (e.g. missing AI key)
	Tier0Timeout  time.Duration        // default 15s per Tier-0 RPC
	BaseCtx       context.Context      // optional lifecycle context for async commands
}
```
- **Bubbles v2 `textarea` customization**: Set `ta.CharLimit = 64 * 1024` and `ta.MaxHeight = 0`; rebind `textarea.KeyMap.InsertNewline` to `shift+enter`/`alt+enter`/`ctrl+j`; disable `textarea.KeyMap.Paste`; intercept `Ctrl-C`, `Ctrl-V`, `FocusChat` `Enter`, `PgUp`/`PgDn`/`Ctrl-U`/`Ctrl-D`, and `tea.PasteMsg` in `Model.Update` BEFORE child-widget delegation; match both `"I"`/`"shift+i"` and `"G"`/`"shift+g"` on `tea.KeyPressMsg`.
- **Glamour v2 Markdown cache**: Use `glamour.WithStandardStyle("dark")` + `glamour.WithWordWrap(width)` ONLY (explicitly banning `WithAutoStyle()` and `WithEnvironmentConfig()`); cache rendered Markdown by `(entryID, contentHash, width)`.
- **Read-only `k9s` theme loader (`LoadTheme(skinsDir)`)**: Uses `os.DirFS(skinsDir)` + `io.LimitReader(f, (64<<10)+1)` (`gosec` G304 clean, ignoring directories, rejecting `len(data) > 64<<10`), loads `default.yaml` else first alphabetical `*.yaml`, validates hex (`#RRGGBB`) / ANSI (`0`–`255`) color tokens per-field (falling back per-field on `"default"` or invalid tokens, and full-theme fallback on read/YAML syntax error).

### 3.5 Exhaustive Keybinding Collision Matrix (Zero Collisions)

| Key / Event | `OverlayPayload` | `OverlayHelp` | `FocusCommand` (`:`) | `FocusFilter` (`/`) | `FocusChat` (Copilot) | `FocusCanvas` (Normal) |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| `Ctrl-C` | Cancel active lane else Quit | Cancel active lane else Quit | Cancel active lane else Quit | Cancel active lane else Quit | Cancel active lane else Quit | Cancel active lane else Quit |
| `Ctrl-V` | Close -> prior Focus | Open Payload | Open Payload | Open Payload | Open Payload | Open Payload |
| `Ctrl-T` | Ignored | Ignored | Ignored | Ignored | Close drawer -> Canvas (all widths) | Toggle drawer (narrow: -> Chat) |
| `Esc` | Close -> prior Focus | Close -> prior Focus | Cancel -> Canvas | Clear filter + re-sync -> Canvas | Blur -> Canvas (keep draft) | Clear filter + re-sync else Pop ViewHistory + SetActiveResource |
| `Enter` | Ignored | Ignored | Execute Tier-0 -> Canvas | Keep filter -> Canvas | Dispatch NL (single-line `:` -> Tier-0; blank ignored) | `:ctx` switch / `:ns` scope / `describe` / detail no-op |
| `Shift+Enter` / `Alt+Enter` / `Ctrl+J` | Ignored | Ignored | Ignored | Ignored | Insert newline in composer | Ignored |
| `Tab` | Ignored | Ignored | Ignored | Ignored | Focus Canvas | Focus Chat (open drawer) |
| `tea.PasteMsg` | Ignored | Ignored | `SanitizeInline` (<= 4 KiB) | `SanitizeInline` (<= 4 KiB) | `SanitizeMultiline` (<= 64 KiB) | Auto-focus Chat + `SanitizeMultiline` (<= 64 KiB) |
| `PgUp` / `PgDn` / `Ctrl-U` / `Ctrl-D` | Scroll payload | Scroll help | Ignored | Ignored | Scroll Copilot transcript | Page table cursor / scroll detail & non-table canvases |
| `j` / `k` / `↑` / `↓` | Scroll payload | Scroll help | Input / cursor | Input / cursor | `j`/`k` text; `↑`/`↓` composer line | Table cursor / scroll detail & non-table canvases |
| `g` / `G` (`shift+g`) | Top / Bottom | Top / Bottom | Text input | Text input | Text input | Top / Bottom row or viewport scroll |
| `l` / `d` / `y` / `I` (`shift+i`) / `t` / `r` | Ignored | Ignored | Text input | Text input | Text input | Logs / Describe / YAML / Diagnose (`Deep:false`) / Topo dir / Refresh `(originCmd, originTarget)` |
| `1` / `2` / `3` / `4` | Ignored | Ignored | Text input | Text input | Text input | Trigger `Chips[0..3]` (`TierLocalFast` -> Tier-0; other tiers -> `aiStreaming`; out-of-range no-op) |
| `:` / `/` / `i` / `?` / `q` | `q` Close | `?`/`q` Close | Text input | Text input | Text input | Command / Filter / Chat / Help / Cancel both lanes & Quit |

### 3.6 `cmd/kais-tui` CLI Flag Surface & Testable DI Seam
- Flags: `-n/--namespace`, `--context`, `--kubeconfig`, `--config`, `--readonly`, `--airgapped`, `--view` (default `:po`).
- Must pass `cfg.Fallback.SkinsDir` into `Options.K9sSkinsDir`.
- Dependency-injection seam `tuiDeps` (`stdout`, `stderr`, `auditPath`, `sessionDir`, `readerFactory`, `contextManagerFactory`, `runProgram func(model tea.Model) error`) enabling hermetic flag/startup/degradation/in-cluster/cleanup tests in `cmd/kais-tui/root_test.go`.

### 3.7 Dual-Lane Race-Free Bubble Tea v2 Async & Streaming Protocol
1. **AI Streaming lane** (`aiStreaming`, `aiReqID`, `aiCancel`, `aiCh`): runs `ActionNaturalLanguage` and non-`TierLocalFast` `ActionChipClick` dispatches with `SessionID: m.sessionID` and NO `Tier0Timeout`. Worker runs with `context.WithCancel(m.baseCtx)`, buffered `ch := make(chan tea.Msg, 64)`, and `defer close(ch)`. Both `aiDeltaMsg{reqID, delta}` and `aiDoneMsg{reqID, view, err, ...}` send via `select { case ch <- msg: case <-reqCtx.Done(): }`. `waitAIMsg(ch)` returns `nil` when `!ok`; `StreamDelta{Done: true}` is ignored so finalization occurs strictly once on `aiDoneMsg`.
2. **Tier-0 RPC lane** (`tier0Loading`, `tier0ReqID`, `tier0Cancel`): runs all Tier-0 dispatches as direct `tea.Cmd` closures under `context.WithTimeout(m.baseCtx, m.tier0Timeout)` returning `tier0DoneMsg{reqID, view, err, originCmd, originTarget, pushHistory}` (zero channel, so `DeadlineExceeded` always resolves `tier0Loading = false`). Starting a new Tier-0 command cancels any superseded `tier0Cancel`.
3. **Concurrency Guard**: While `aiStreaming` is true, ALL overlapping `Dispatcher.Dispatch` triggers (new NL prompts, `:ctx`/`:context`/`:contexts` from any entry point, `:ns`, Tier-0 commands, `Enter`, chips) return a non-destructive footer hint (`"AI stream active — press Ctrl-C to cancel first"`), while local UI controls (scrolling, `Ctrl-V`, `?`, `Ctrl-T`, typing draft, `Ctrl-C`, `q`) remain 100% responsive.
4. **Cancellation & Quit**: `Ctrl-C` cancels `aiCancel` (appending `"[Stream cancelled by user]"` to Copilot ONLY when `aiStreaming` was active) OR cancels `tier0Cancel` (footer hint only when `tier0Loading` was active), bumps the cancelled lane's `reqID` to drop stale messages, and returns `tea.Quit` ONLY when both lanes are idle. `q` in `FocusCanvas` cancels both `aiCancel` and `tier0Cancel` before returning `tea.Quit`. `cmd/kais-tui` executes `defer cleanup()` (`ContextManager.Close()`) on all exit paths.

---

## 4. Policy, Security & Quality Constraints

- [ ] **Firewall Isolation (Rules 1, 2, 3)**: `kaiscore/**` and `kaiscore/go.mod` contain zero `charm.land`, `github.com/charmbracelet`, or `github.com/derailed` imports; `cmd/**` and `internal/tui/**` contain zero `k8s.io/*`, `google.golang.org/adk`, `google.golang.org/genai`, or `github.com/derailed` imports; `internal/tui/**` contains zero `github.com/cc4i/kais/kaiscore/pkg/k8s` or `github.com/cc4i/kais/kaiscore/pkg/agent` imports.
- [ ] **SafeProjection & Zero Disk Kubeconfig Writes**: `describe` and `yaml` derive 100% of rows and YAML from `redact.Scrubber.Project` across all 9 Kinds (with `doc.Labels` scrubbed); `logs` runs single-pass behind 2 MiB cap through `Scrubber.ScrubText`; `:ctx` switching never mutates `~/.kube/config` on disk; `Ctrl-V` clears per turn and across context switches and surfaces live S1/S2 payloads with turn-ID isolation.
- [ ] **Terminal Injection Defense**: `SanitizeMultiline` and `SanitizeInline` strip 7-bit CSI/OSC/DCS/APC/PM/SOS/ESC, 8-bit C1, DEL, and unsafe C0 controls and normalize `\r`/`\t` before Glamour v2 and Lip Gloss styling; `tea.View` contains zero injected/non-SGR escape sequences; `tea.PasteMsg` is UTF-8-safely capped (`64 KiB` chat/canvas, `4 KiB` command/filter).
- [ ] **Non-Mutating Phase 2**: Default `PolicyObserve` enforced; `DiffConfirmationView` renders preview-only without calling `ApplyPatch`.
- [ ] **SSH, Performance, Coverage & Anti-Shortcut Gate**: `tea.View{AltScreen: true}`, Glamour v2 `WithStandardStyle` + cache (banning `WithAutoStyle` and `WithEnvironmentConfig`), `< 100 ms` full-frame `Model.View()` redraw on 1,000-row table, `go test -count=1 -race -cover ./...` `>= 80%` on `kaiscore/pkg/orchestrator` and `internal/tui`, standalone `GOWORK=off` `bin/kais-cli < 35 MB`, and `scripts/verify.sh` exits non-zero on any `TODO:`/`FIXME:` stub in production Go directories.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [ ] PASSED by `spec-validator` (2-of-3 skeptic majority)
- **Sign-off**: [ ] Tech Lead / Architect approval on YYYY-MM-DD
- **Ready for Stage 3 (Build)**: `docs/plans/2026-12-02-phase2-generative-bubbletea-tui-phase-1.md`
