---
slug: tui-ux-resize-header-models-palette
kind: spec
status: approved
parent: docs/intent/2026-12-03-tui-ux-resize-header-models-palette-intent.md
---

# Spec: TUI Dynamic Resize, Tidy 3-Row Header, Live Model/Policy Switching & Command Palette (Milestone `005b`)

**Linked Intent**: [`docs/intent/2026-12-03-tui-ux-resize-header-models-palette-intent.md`](../intent/2026-12-03-tui-ux-resize-header-models-palette-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Approved

---

## 1. Overview & Scope

- **Summary**: Upgrades `cmd/kais-tui` usability and live session controls across `kaiscore/pkg/{engine,config,policy,agent,orchestrator}`, `cmd/kais-tui`, and `internal/tui`: mutable pane split resizing (keyboard + opt-in Bubble Tea v2 mouse drag & header pickers), clean human-readable pane frame titles with inline live/loading/AI badges, a tidy 2-column × 3-row top bar preserving the right-aligned `KAIS` ASCII emblem and adding `K8s Rev` while silencing nominal enrichment banners, session-scoped `:models`/`:model` and `:policy`/`:mode` runtime switching (integrated cleanly with Phase 4.2 `stdio` MCP teardown and Phase 4.3 HITL confirmation invalidation), and a single-registry progressive 2-stage `:` command palette.
- **Target Users**: Kubernetes SREs and platform engineers operating GKE / Kubernetes clusters interactively in `cmd/kais-tui`.
- **In Scope**:
  - Dynamic split ratio (`default 62%`, clamped `25..80%`, `>= 24` cols per pane), visible `1`-col vertical `│` divider rail, global `Alt+Left`/`Alt+Right` + Canvas `[`/`]`/`=` + `:split <pct|reset>`, and opt-in Bubble Tea v2 `tea.MouseModeCellMotion` (`--mouse`, `ui.mouse: true` default `false`, `:mouse [on|off]`) for divider drag and header picker clicks.
  - Clean human-readable left pane border titles with active namespace on namespaced views, removal of duplicate title line inside framed panes (`CanvasState.Framed`), inline `● LIVE`/`⏸ PAUSED`/`◌ Loading`/`✦ AI` + row/node count badges on the left border, and right pane border renamed to `Kopilot`.
  - Tidy 3-row top bar with 2-column × 3-row aligned grid beside the unchanged 3-row `KAIS` emblem (`Context`, `K8s Rev`, `Path` | `Policy · Privacy`, `Kopilot`, `Router`), responsive breakpoints (`>= 110`, `96–109`, `< 96`), removal of `sel:`/`● Tier-0 Local`/duplicated shortcuts, and suppression of nominal enrichment banners.
  - Pure-domain `engine.ModelManager` + `agent.ModelManager` (atomic build-then-swap over `kais.yaml` allowlist, `--airgapped`/role/API-key checks, busy-stream refusal, HITL invalidation + `oldRT.Close()` MCP cleanup, Kopilot `SessionID` rotation), session-scoped `(*policy.Gate).SetContextMode` (`--readonly` hard-block, HITL invalidation on change), and `:models`/`:model`/`:policy`/`:mode` pickers and commands.
  - Single-registry `commandSpec` (`internal/tui/commands.go`) powering inline dim ghost text, bounded `6`-row 2-stage popup (cached in-memory data only, zero network/K8s calls while typing), session command history, forgiving bare first-word defaults, and a categorized `Commands (:)` column in `?` Help.
- **Out of Scope**:
  - Persisting split ratios, active model choices, policy overrides, or mouse mode back to `kais.yaml` or kubeconfig on disk.
  - Adding arbitrary unconfigured model endpoints/URLs at runtime.
  - New `go.mod` / `kaiscore/go.mod` dependencies or changes under `reference/k9s/`.
  - Phase 5 remote SSH/exec/auto-PF transport (`Milestone 006`) or `TopologyGraphView` 2D canvas overhaul.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Dynamic Split Pane Resize & Opt-In Mouse Controls

**As an** SRE viewing wide Kubernetes tables or long Kopilot analyses  
**I want** SSH/tmux-safe keyboard controls (`Alt+Left`/`Alt+Right`, `[`/`]`, `=`, `:split`) plus opt-in mouse drag and header-picker clicks  
**So that** I can resize panes on demand while keeping native terminal text selection untouched by default.

#### Scenario 1.1: Keyboard resize, preset cycling, hard minimum pane widths, and `:split` command
```gherkin
Given the Bubble Tea v2 TUI Model has drawerOpen=true and width >= 60 (splitMinWidth)
When the user starts the TUI
Then splitPct defaults to 62 and leftW/rightW satisfy leftW >= 24, rightW >= 24, and leftW + 1 + rightW == width, separated by a 1-column vertical "│" divider rail
When the user presses Alt+Right (in FocusCanvas or FocusChat, overriding textarea word-jump while leaving Ctrl+Left/Right and Alt+B/F intact) or "]" (in FocusCanvas only) while drawerOpen=true and width >= 60
Then splitPct increases by 5 from the effective ratio (clamped to [25..80] and effective 24-col minimum bounds) and statusMsg displays the active ratio "Split: <L>% / <R>%"
When the user presses Alt+Left (in FocusCanvas or FocusChat) or "[" (in FocusCanvas only) while drawerOpen=true and width >= 60
Then splitPct decreases by 5 from the effective ratio (clamped to [25..80] and effective 24-col minimum bounds) and statusMsg displays "Split: <L>% / <R>%"
When drawerOpen is false or width < 60 and the user presses resize keys or submits ":split <pct|reset>"
Then resize keys are no-ops with an informative statusMsg (or ignored when collapsed); ":split <pct|reset>" updates splitPct (within [25..80]) cleanly without panicking and applies once split view is active
When the user presses "[" or "]" or "=" inside FocusChat, FocusCommand, or FocusFilter
Then the character is delegated to the text input (never resizing panes)
When the user presses "=" in FocusCanvas (with drawerOpen=true and width >= 60)
Then splitPct cycles deterministically through the preset sequence 62 -> 50 -> 75 -> 62 (any non-preset value resets to 62) using stored splitPct while rendering clamps pane widths to >= 24 cols so narrow terminals never deadlock preset cycling
When the user submits ":split 50" or ":split reset" (from FocusCommand or single-line FocusChat)
Then splitPct updates locally (zero orchestrator dispatch) to 50 or 62 respectively, updating statusMsg; bare ":split" displays current ratio and usage; invalid or out-of-range values (e.g. ":split 10", ":split 95", ":split abc") leave splitPct unchanged and set an explicit statusMsg error
```

#### Scenario 1.2: Opt-in Bubble Tea v2 mouse mode (`--mouse`, `ui.mouse`, `:mouse`)
```gherkin
Given ui.mouse defaults to false in kais.yaml and --mouse is unset
When Model.View() renders (including before any 0x0 early return)
Then View.MouseMode is tea.MouseModeNone and all tea.MouseClickMsg/MouseMotionMsg/MouseReleaseMsg/MouseWheelMsg events are ignored so native terminal click-drag selection remains untouched
When mouse mode is enabled via "--mouse", "ui.mouse: true" in kais.yaml (with explicit CLI "--mouse=false" overriding kais.yaml), or runtime ":mouse on" (from FocusCommand or single-line FocusChat; session-scoped, zero disk writes; bare ":mouse" toggles; invalid args set an explicit error)
Then View.MouseMode is tea.MouseModeCellMotion and tea.MouseWheelMsg events are ignored deterministically
When OverlayNone is active, drawerOpen is true, width >= 60, and the user left-clicks (tea.MouseClickMsg, Button==tea.MouseLeft) in the workspace body at x within leftW ± 1 and drags (tea.MouseMotionMsg with Button==tea.MouseLeft) then releases (tea.MouseReleaseMsg)
Then dragging highlights the "│" divider rail, updates splitPct live within [25..80] and >= 24 cols per pane, updates statusMsg with "Split: <L>% / <R>%", and cancels cleanly on release, MouseMotionMsg with Button!=tea.MouseLeft, tea.BlurMsg, overlay open, drawer close, resize, or ":mouse off"
When OverlayNone is active and the user left-clicks the top-bar hit region (computed by pure shared headerLayout(ws, w, h) — never cached inside View()) for "Context", "Policy" (including its "Privacy" segment), "Kopilot", or "Router" (omitted when H < 12)
Then the TUI exits any active command/filter input cleanly and dispatches ":ctx", ":policy", or ":models" respectively (respecting the active aiStreaming guard)
When OverlayHelp or OverlayPayload is open
Then mouse clicks and drags are ignored
```

---

### Story 2: Clean Pane Titles, Inline Live Status & Tidy 3-Row Top Bar

**As an** operator monitoring production clusters  
**I want** clean human-readable pane border titles (no duplicate in-pane title or raw `ViewKind` slugs) and an aligned 3-row top bar with `K8s Rev` and silent nominal enrichment  
**So that** I immediately see cluster context, Kubernetes version, policy, and active AI models without losing table rows to header clutter.

#### Scenario 2.1: Left/right pane borders, deduplicated framed headers, and inline status badges
```gherkin
Given the TUI renders a framed workspace (pane width >= 12 and height >= 5)
When displaying any ViewSpec on the left canvas
Then the left pane frame border renders a human-readable title normalized in internal/tui (leaving orchestrator ViewSpec.Title untouched for orchestrator_test.go) rather than raw ViewKind slugs ("dynamic-table", "performance-canvas", "topology-graph"), honoring any namespace already embedded in ViewSpec.Title (e.g. ":po -n payments" -> "Pods (payments)", never double-appending ws.Namespace) or appending ws.Namespace on namespaced views ("Pods (coda-omni)", "Deployments (all)", "Dash SRE (all)", "Topology · svc/payments (coda-omni)") and clean titles on cluster-scoped/global views ("Namespaces", "Nodes", "Contexts", "AI Models", "Policy Modes", "Audit Log")
And RenderCanvas with CanvasState{Framed: true} omits the duplicate title row in renderViewHeader while retaining non-empty Subtitle lines, whereas direct unframed RenderCanvas calls (Framed: false, preserving views_test.go:160-166) continue rendering both title and subtitle
And the left pane top-right border composes active inline status badges ("● LIVE" or "⏸ PAUSED" on live :dash views, "◌ Loading" when tier0Loading, "✦ AI" when Tier==TierSystem2Deep) alongside row/node counts (e.g. "● LIVE · 20 rows"), truncating title/badge within innerW so narrow panes (24..34 cols) never clip the right "─╮" border corner, and removing "● Tier-0 Local" from the top bar
And the right pane frame border renders "Kopilot" (instead of "KOPILOT · ORCHESTRATOR") with its live right-aligned badge ("● Ready", "◉ Thinking", "▸ <tool>", "◉ Streaming", "○ Tier-0 Only") driven from live WorkspaceState.ActiveKopilotModel (falling back to static startup label only when empty) and truncated cleanly on narrow panes
```

#### Scenario 2.2: Aligned 3-row top bar, `K8s Rev`, responsive breakpoints, and silent nominal enrichment
```gherkin
Given a terminal viewport of width W and height H
When W >= 110 and H >= 16
Then the top bar renders 3 rows with the unchanged 3-row right-aligned KAIS ASCII emblem (version + "by CC") and a 2-column aligned left grid (Column 2 capped at 36 cols so Column 1 gets >= 56 cols at W=128):
  - Column 1 (expands dynamically): Row 1 "Context: <kube-context>" (middle-truncated only when narrower than Column 1 so 43-char GKE context names stay untruncated at >= 128 cols), Row 2 "K8s Rev: <server-version>" (populated lazily from cached Capabilities().ServerVersion via WorkspaceState.ServerVersion, falling back to "unknown"), Row 3 "Path: <breadcrumb>"
  - Column 2 (fixed left column alignment across all 3 rows, right-truncated cleanly if model slug exceeds cap): Row 1 "Policy: <Observe (RO)|Propose|Auto-Safe> · Privacy: <Safe|Deep>", Row 2 "Kopilot: <model>", Row 3 "Router: <model|off>"
And "sel:", "● Tier-0 Local", "ViewStack:", and duplicated shortcut hints ("Tab/Esc:Pane Ctrl-V ?:Help") do not appear in the top bar
When 96 <= W <= 109 and H >= 16
Then the top bar keeps the 3-row KAIS emblem and 2-column aligned grid with Column 2 capped at 28 cols using compact Column 2 labels ("Policy: <Observe|Propose|Auto-Safe> · <Safe|Deep>", "Kopilot: <model>", "Router: <model|off>")
When W < 96 or H < 16
Then the top bar collapses to a compact 2-row header (1 row when H < 12) without the ASCII emblem, truncating Context/Kopilot/Router segments proportionally so Row 1 keeps "Context:", "Policy:", "Kopilot:" plus right-aligned "<version> · by CC" visible even at W=80 (omitting the right badge when W < 48), and Row 2 keeps "K8s Rev:", "Path:", "Router:" visible (omitted when H < 12)
When EnrichView completes with Severity == SeverityInfo (nominal, e.g. "Nominal across N item(s)")
Then the 4th enrichment banner row is suppressed (0 vertical rows consumed) while ActionChips still merge normally
When EnrichView completes with Severity == SeverityWarning or SeverityCritical
Then a compact 1-line alert strip renders above the panes (when H >= 10)
When the active kube context switches (via :ctx or switch_kube_context)
Then ":ctx <target>" stays strictly offline (zero discovery calls in handleCtx), clearing WorkspaceState.ServerVersion via syncContext() (and clearing stale ServerVersion in Workspace() if live context changed), and refreshing ServerVersion lazily from cached Capabilities() on the next active cluster call (guarded by context+epoch parity under lock; zero extra API round-trips after initial discovery)
```

---

### Story 3: Session-Scoped Live Model & Policy Switching

**As an** operator running a long TUI session  
**I want** `:models` / `:model` and `:policy` / `:mode` pickers and direct commands  
**So that** I can switch between configured `kais.yaml` AI profiles (including recovering from a missing startup API key to a local profile) or adjust context policy mode without restarting or editing files on disk.

#### Scenario 3.1: Session-scoped `:policy` / `:mode` switching, `--readonly` hard-block, and HITL invalidation
```gherkin
Given a PolicyGate configured for active context C
When the operator runs bare ":policy" or ":mode" (routed via raw token before parseCommand; works offline without a cluster reader)
Then Orchestrator returns an interactive Policy Modes DynamicTableView (columns: ACTIVE, MODE, ACCESS, DESCRIPTION; TableRow.Ref == nil; TableSubModePolicyList sets ActiveResource=nil and keeps originCmd=":policy" for "r" refresh) highlighting the active effective mode and noting "--readonly" lock when active
When the operator runs ":policy propose" or ":mode auto-safe" or selects a row with Enter in the Policy Modes table (pushHistory=false)
Then if --readonly is enabled and target != "observe", PolicyGate.SetContextMode fails closed with *policy.DeniedError and leaves EffectiveMode(C) == "observe"
And if --readonly is false, PolicyGate.SetContextMode updates only the in-memory session override for context C (never mutating kais.yaml or callers' PolicyConfig map), updates WorkspaceState.PolicyMode, and when the effective mode actually changed, Orchestrator invalidates any active in-process HITL PendingConfirmation with reason "policy-changed" via o.deepAgent() while TUI detects prevPolicyMode != ws.PolicyMode and calls scrubPendingConfirmations() across currentView and viewHistory (without rotating SessionID); subsequent turns dynamically expose or block patch tools via policyPatchToolset + BeforeToolCallback without rebuilding the ADK Runtime
When an unknown mode, unknown flag (e.g. ":policy --bogus", ":policy propose --force"), extra argument, empty active context, or nil PolicyGate is encountered
Then Orchestrator returns an explicit validation error leaving PolicyGate unchanged and never panicking
```

#### Scenario 3.2: Allowlist-only `:models` / `:model` switching, atomic build-then-swap, MCP cleanup, and session rotation
```gherkin
Given an agent.ModelManager initialized from kais.yaml profiles (including graceful Tier-0 startup when default Kopilot returns wrapped ErrMissingAPIKey or default Router lacks an API key, while still enforcing --airgapped and failing fast on unsupported provider)
When the operator runs ":models" or bare ":model" (routed via raw token before parseCommand; works offline without a cluster reader)
Then Orchestrator returns an interactive AI Models DynamicTableView (columns: ACTIVE, PROFILE, ROLE, PROVIDER, MODEL, STATUS; TableRow.Ref == nil; TableSubModeModelList sets ActiveResource=nil, dispatches ":model kopilot <p>" or ":model router <p|off>" by row ROLE with pushHistory=false, and keeps originCmd=":models" for "r" refresh) listing configured profiles sorted deterministically plus synthetic "router / off" with AirgappedAllowed evaluating fallbackProfile and zero raw API keys or URL userinfo/query/fragment exposed in tables or error messages
When the operator runs ":model <profile>", ":model kopilot <profile>", or presses Enter on a Kopilot row in ":models"
Then ModelManager validates that <profile> exists in kais.yaml (rejecting arbitrary names/URLs), has a Kopilot provider (gemini | anthropic | openai-compat; rejecting gemini-decision), passes strict http/https + config.IsAllowedAirgappedHost checks under --airgapped (including fallbackProfile), has a ready API key for non-local endpoints, and has no active AI stream or ConfirmPending rollout in flight (failing fast if busy); switching to the already-active Kopilot profile is an idempotent no-op preserving Runtime, MCP, HITL, LastPayload, and SessionID
And ModelManager builds the complete new ADK Runtime (sharing ContextManager, PolicyGate, Scrubber, MCPConfig, SessionDir, UserSkillsDir, and rollout timings) BEFORE atomically swapping under lock (re-checking !closed && !inFlight && !oldRT.IsBusy(); closing newRT cleanly if the post-build re-check fails; on any build error the prior active Runtime and pending HITL remain untouched)
And on successful swap to a different profile, ModelManager runs oldRT.InvalidatePending("kopilot-model-switched") and oldRT.Close() outside the mutex to reap stdio MCP subprocesses, updates WorkspaceState.ActiveKopilotProfile/ActiveKopilotModel (which reports "key missing"/"unconfigured" whenever DeepAgent()==nil), clears LastPayload, and TUI rotates SessionID, calls scrubPendingConfirmations(), clears any missing-key Tier-0 startupNotice, and updates the Kopilot border badge to "● Ready"
When the operator runs ":model router <profile|off>" or selects a Router row in ":models"
Then "off" disables System 1 routing (DecisionRouter() == nil, ActiveRouterModel == "off"); a configured profile validates gemini-decision role, strict http/https + config.IsAllowedAirgappedHost compliance under --airgapped, resolved API key readiness (including default GEMINI_API_KEY/GOOGLE_API_KEY fallback), and no active AI/confirmation turn in flight before swapping; Kopilot Runtime and SessionID remain preserved untouched
When bare ":model off", ":model kopilot", ":model router", ":model kopilot off", an unknown profile, unknown flag, wrong role, extra argument, or nil ModelManager is encountered
Then Orchestrator returns an explicit error without mutating active models or panicking
When the TUI exits (q, Ctrl-C, or runProgram error)
Then defer cleanup invokes ModelManager.Close(), reaping stdio MCP subprocesses on whichever Kopilot Runtime is currently active (and subsequent DeepAgent() returns nil)
```

---

### Story 4: Progressive 2-Stage `:` Command Palette & Single Registry

**As an** operator entering `:` commands  
**I want** inline ghost-text completion, a bounded 6-row 2-stage popup, session command history, forgiving bare defaults, and categorized `Commands (:)` documentation in `?` Help from one registry  
**So that** every `:` command and its live arguments are discoverable with zero network lag.

#### Scenario 4.1: Stage-1 verb completion, Stage-2 cached argument completion, history, and zero network calls
```gherkin
Given a single declarative commandSpec registry in internal/tui/commands.go
When the operator presses ":" to enter FocusCommand
Then Model snapshots cached in-memory palette data once (from optional PaletteCacheProvider — contexts and model profiles — plus per-cluster in-memory seenNamespaces cleared in onClusterSwitched() and current-view targets) with zero network or K8s API calls on any keystroke
When the operator types "mo"
Then inline dim ghost text (rendered via StripNonSGR so SGR dim styling survives, shown only when the top candidate is a prefix match for the active token — never naively slicing fuzzy matches) previews the top completion and a popup (bounded to min(6, available body rows) so short viewports like 40x10 never clip the footer bar) lists prefix-first then fuzzy matches ("models", "model", "mode", "mouse")
When historyIdx == -1 (not browsing history) and the operator presses Down/Ctrl-N or Up/Ctrl-P while input is non-empty (or Down/Ctrl-N on empty input to browse top Stage-1 verbs)
Then the popup highlight moves across visible candidates and updates the inline ghost preview
When cmdInput is empty and historyIdx == -1 and the operator presses Up/Ctrl-P
Then history mode activates (historyIdx = len(history)-1, bounded 50 session entries, never written to disk) and subsequent Up/Ctrl-P and Down/Ctrl-N continue cycling older/newer history entries (stepping past newest clears cmdInput and sets historyIdx = -1); any character edit, backspace, or completion acceptance exits history mode (historyIdx = -1) immediately
When the operator presses Tab (ActionCommandComplete) or Right (when cursor is at end of input)
Then the highlighted candidate is accepted into cmdInput (exiting history mode and appending a trailing space for argument-taking verbs like "dash ", "model ", "policy ", "split ", "ctx ", "ns ", "topo " to immediately trigger Stage-2 completion)
When a trailing space is present (e.g. ":dash ", ":model ", ":model kopilot ", ":model router ", ":policy ", ":split ", ":mouse ", ":ctx ", ":ns ", ":topo ")
Then Stage-2 popup completes matching subcommands or cached live arguments (":model " suggests "kopilot", "router", and Kopilot profiles only — never "off" or Router profiles; ":model kopilot " suggests Kopilot profiles; ":model router " suggests Router profiles + "off"; ":dash " suggests sre/compute/topo/net; ":policy " suggests observe/propose/auto-safe; ":split " suggests reset/50/62/70/75; ":mouse " suggests on/off; ":ctx "/":ns "/":topo " use cached snapshots)
When the operator presses Enter
Then the exact text in cmdInput executes (never silently substituting an unaccepted popup row); bare ":ctx", ":ns", ":model"/":models", ":policy"/":mode" open pickers, bare ":dash" runs ":dash sre", and bare ":topo"/":perf"/":diagnose" target ActiveResource
When the operator presses Esc in FocusCommand
Then FocusCommand closes cleanly to FocusCanvas without popping ViewHistory
```

#### Scenario 4.2: Single-registry `Commands (:)` section in `?` Help preserving existing layout tests
```gherkin
Given RenderHelpOverlay renders the "?" modal
When width >= 94 (innerW >= 92)
Then the left column (width >= 52, preventing clipping of 51-col bindings) renders all 4 HelpSections (Navigation, Inspection, Kopilot including 1 compact resize binding, Overlays — preserving len(HelpSections(km)) == 4 and keeping "Overlays"/"ctrl+v" visible at 96x44 and 96x12 scrolled per views_test.go:628-653) while the right column renders the KAIS logo (when height >= 18) above the categorized "Commands (:)" reference generated from the commandSpec registry, capped so total right-column lines <= len(leftLines) (<= 40 lines, guaranteeing Overlays never scrolls off-screen at 96x12)
When width < 94 (innerW < 92)
Then rows 0..4 retain the right-aligned KAIS logo when innerW >= 74 and height >= 18 while the categorized "Commands (:)" section stacks cleanly below Overlays with zero horizontal or vertical bounds overflow down to 0x0
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
    CMD["cmd/kais-tui\n(--mouse, ui.mouse,\nModelManager + Close wiring)"] --> TUI["internal/tui\n(model.go, views.go, overlay.go,\nkeymap.go, commands.go)\nResize, Mouse, 3-Row Header,\n2-Stage Palette, Pickers"]
    CMD --> ORCH["kaiscore/pkg/orchestrator\n(:models/:model/:policy/:mode,\nServerVersion cache,\nPaletteCacheProvider)"]
    CMD --> AGT["kaiscore/pkg/agent\n(manager.go ModelManager,\nRuntime.IsBusy/Close,\nDecisionRouter, HITL)"]
    TUI -. "Dispatcher +\noptional PaletteCacheProvider" .-> ORCH
    ORCH --> ENG["kaiscore/pkg/engine\n(ModelManager, ModelProfileInfo,\nPaletteCache, WorkspaceState\nServerVersion/ActiveModels)"]
    ORCH --> POL["kaiscore/pkg/policy\n(Gate.SetContextMode,\n--readonly hard-block)"]
    ORCH -. "ModelManager +\nContextManager" .-> AGT
    AGT --> POL
    AGT --> CFG["kaiscore/pkg/config\n(UIConfig.Mouse +\nkais.v1alpha1.json ui.mouse)"]
    AGT --> ENG
    ORCH -. "ClusterReader.Capabilities()" .-> K8S["kaiscore/pkg/k8s\n(cached DiscoveryRegistry,\nin-memory ListContexts)"]
```

### 3.2 Sequence Diagrams (Complex Flows)

```mermaid
sequenceDiagram
    autonumber
    actor Op as Operator (TUI)
    participant TUI as internal/tui (Model)
    participant O as Orchestrator
    participant M as agent.ModelManager
    participant Old as Old Runtime (MCP + HITL)
    participant New as New Runtime (ADK v2.8.0)

    Op->>TUI: ":model kopilot local" (or Enter in :models)
    TUI->>TUI: Guard aiStreaming==false; snapshot prevKopilotProfile/Model
    TUI->>O: Dispatch(ActionCLI ":model kopilot local")
    O->>O: Check inFlightTurnID == 0 && confirmInFlight == 0
    O->>M: SwitchKopilot(ctx, "local")
    M->>M: Serialize swaps; validate allowlist, role, http/https + IsAllowedAirgappedHost, !inFlight & !oldRT.IsBusy()
    alt Same active profile
        M-->>O: nil (idempotent no-op; Runtime, MCP, HITL, SessionID untouched)
    else Busy OR Unknown OR Wrong Role OR Airgapped OR Missing API Key
        M-->>O: Sanitized error (zero URL userinfo/query; Old Runtime & HITL untouched)
        O-->>TUI: Error -> statusMsg
    else Build-Then-Swap Succeeds
        M->>New: NewRuntime(ctx, cfgWithProfile("local"))
        alt NewRuntime fails
            M-->>O: Sanitized build error (Old Runtime untouched)
        else NewRuntime ready
            M->>M: Atomic swap under lock (re-check !closed && !inFlight && !oldRT.IsBusy(); else New.Close())
            M->>Old: Outside lock: InvalidatePending("kopilot-model-switched") + Close() (reaps stdio MCP)
            M-->>O: nil
            O->>O: Clear SessionID & LastPayload; sync ActiveKopilotProfile/Model
            O-->>TUI: Refreshed AI Models ViewSpec (in-place when from picker)
            TUI->>TUI: Detect Kopilot swap -> rotateSessionID() + scrubPendingConfirmations() + clear missing-key notice
            TUI-->>Op: Header shows "Kopilot: gemma-4-26b-a4b-it" + "● Ready"
        end
    end
```

### 3.3 Public Go Contracts, Config Schema & Command Matrix

Additive exports only; existing interfaces (`engine.ClusterReader` at `kaiscore/pkg/engine/contracts.go:190-203`, `engine.ContextManager` at `contracts.go:682-690`, `engine.DeepAgent` at `contracts.go:731-735`, `engine.ConfirmationAgent` at `contracts.go:738-742`, and `tui.Dispatcher` at `internal/tui/dispatcher.go:13-20`) remain unchanged.

- **`kaiscore/pkg/config`**:
  - `schema/kais.v1alpha1.json` (`kais.v1alpha1.json:7-131`): add optional top-level `"ui"` object (`additionalProperties: false`, property `"mouse": { "type": "boolean", "default": false }`).
  - `config.go` (`config.go:124-134`): add `UIConfig{Mouse bool}` and `UI UIConfig` field on `Config`; `loader.go` (`loader.go:50-58,159-185,202-284`) decodes optional `ui.mouse` defaulting to `false`.
- **`kaiscore/pkg/engine/contracts.go`**:
  - Additive fields on `WorkspaceState` (`contracts.go:571-580`): `ServerVersion string` (`json:"serverVersion,omitempty"`), `ActiveKopilotProfile string` (`json:"activeKopilotProfile,omitempty"`), `ActiveKopilotModel string` (`json:"activeKopilotModel,omitempty"`), `ActiveRouterModel string` (`json:"activeRouterModel,omitempty"`).
  - Exported constants `ModelRoleKopilot = "kopilot"`, `ModelRoleRouter = "router"`.
  - Exported `ModelProfileInfo` (`Profile`, `Role`, `Provider`, `Model`, `Endpoint`, `Active`, `Ready`, `AirgappedAllowed`, `Status`).
  - Exported `ModelManager` interface: `ListModels() []ModelProfileInfo`, `ActiveKopilot() (profile, model, status string)`, `ActiveRouter() (profile, model, status string)`, `SwitchKopilot(ctx context.Context, profileName string) error`, `SwitchRouter(profileName string) error`, `DeepAgent() DeepAgent`, `DecisionRouter() DecisionRouter`, `Close() error`.
  - Exported `PaletteCache` (`Contexts`, `KopilotProfiles`, `RouterProfiles []string`) and optional `PaletteCacheProvider` (`CachedPaletteData() PaletteCache`).
  - Additive view formatters in `kaiscore/pkg/engine/views.go`: `FormatModelsView(title, subtitle string, models []ModelProfileInfo, tier RoutingTier, routerMode string) *ViewSpec` (columns `ACTIVE | PROFILE | ROLE | PROVIDER | MODEL | STATUS`, `Ref: nil`) and `FormatPolicyView(title, subtitle, activeCtx string, activeMode PolicyMode, readOnly bool, tier RoutingTier, routerMode string) *ViewSpec` (columns `ACTIVE | MODE | ACCESS | DESCRIPTION`, `Ref: nil`).
- **`kaiscore/pkg/policy/gate.go`**:
  - Guard `EffectiveMode` (`gate.go:194-203`) with `g.mu.RLock()`; always allocate a non-nil cloned `ContextOverrides` map inside `NewGate` (`gate.go:41-51`); trim `clusterContext` consistently across `EffectiveMode` and `SetContextMode`.
  - Add `(*Gate).SetContextMode(clusterContext string, mode engine.PolicyMode) error`: rejects empty context or invalid mode; under `--readonly`, rejects any elevation above `PolicyObserve` with `*DeniedError`; stores override in session-only map (zero disk writes).
- **`kaiscore/pkg/agent`**:
  - Add `(*Runtime).IsBusy() bool` backed by atomic in-flight call counter incremented across `Analyze` (`runtime.go:265`) and `ConfirmPending` (`hitl.go:779`).
  - Tighten `isLocalURL` / `airgapCheck` (`decision.go:259-280`, `runtime.go:112-120`) to require `http`/`https` scheme and delegate host validation to `config.IsAllowedAirgappedHost` (`config.go:311-332`, blocking cloud metadata SSRF and IPv4-mapped IPv6 bypasses), and strip URL userinfo/query/fragment (`sanitizeEndpointURL`) in `ModelProfileInfo.Endpoint` AND all `airgapCheck`/`BuildModel`/`Switch*` errors.
  - New `kaiscore/pkg/agent/manager.go`: `ModelManagerConfig`, `ModelManager`, `NewModelManager(ctx, cfg) (*ModelManager, error)` — returns a usable Tier-0 `*ModelManager` paired with wrapped `agent.ErrMissingAPIKey` when default Kopilot lacks a key (and degrades System 1 gracefully when default Router lacks a key, while enforcing `--airgapped` and failing fast with `(nil, err)` on unsupported provider), exposes `StartupWarnings() []string`, compile-time `var _ engine.ModelManager = (*ModelManager)(nil)`, resolves Router API keys including default `GEMINI_API_KEY`/`GOOGLE_API_KEY` fallback, returns `DeepAgent() == nil` whenever no Kopilot `*Runtime` is active (unconfigured, degraded `ErrMissingAPIKey`, or `Close()`d — preserving `*orchestrator.AINotConfiguredError` fail-fast) and `ActiveKopilot()` model label `"key missing"` / `"unconfigured"` accordingly, tracks in-flight `Analyze`/`ConfirmPending` via facade, serializes swaps, handles same-profile no-op, closes `newRT` on failed post-build lock re-check, and runs `oldRT.InvalidatePending` + `oldRT.Close()` outside `m.mu`.
- **`kaiscore/pkg/orchestrator`**:
  - Add optional `ModelManager engine.ModelManager` on `Dependencies` (`orchestrator.go:51-63`), preserving `DecisionRouter`/`DeepAgent` backwards compatibility; snapshot `da := o.deepAgent()` and `dr := o.decisionRouter()` into locals on every call (`Dispatch`, `Workspace`, `EnrichView`, `handleConfirm`, HITL/payload helpers) so `*AINotConfiguredError` fails fast and concurrent Router swaps never nil-deref.
  - Track active `handleConfirm` calls via a separate `confirmInFlight` counter (never calling `beginAITurn()`, which invalidates pending confirmations) and refuse `:model` / `:model router` swaps when `inFlightTurnID != 0 || confirmInFlight > 0`.
  - Route offline-safe `:models`, `:model [kopilot|router] <profile|off>`, and `:policy`/`:mode [observe|propose|auto-safe]` via `firstNormalizedToken` BEFORE `parseCommand` and BEFORE `o.active()`, using strict raw-token parsers (rejecting unknown `-flags`, extra args, and nil `ModelManager`/`PolicyGate` cleanly) and invoking `invalidatePending("policy-changed")` via `o.deepAgent()` only when effective policy mode changes.
  - Populate `WorkspaceState.ServerVersion` lazily ONLY on active cluster calls (after `o.active()`, guarded by `(ctxName, epoch)` parity under `o.mu`), keeping `:ctx <target>` strictly offline (clearing `ServerVersion` in `syncContext()` and clearing stale `ServerVersion` in `Workspace()` when `liveCtx != cp.ClusterContext`), and sync live `ActiveKopilotProfile`/`ActiveKopilotModel`/`ActiveRouterModel` in `Workspace()`.
  - Implement `engine.PaletteCacheProvider` (`CachedPaletteData()`) using strictly in-memory `ContextManager.ListContexts()` (`kaiscore/pkg/k8s/context.go:117-129`) and `ModelManager.ListModels()`.
- **`cmd/kais-tui/root.go`**:
  - Add `--mouse` boolean flag (explicit `--mouse` overrides `cfg.UI.Mouse`, default `false`), pass `MouseEnabled` into `tui.Options`.
  - Construct `modelMgr, mgrErr := agent.NewModelManager(...)`, explicitly branch on `errors.Is(mgrErr, agent.ErrMissingAPIKey)` for degraded Tier-0 `StartupNotice` (preserving `eval-phase2-cmd-tui-boundary` and `root_test.go:330-407,841-889`), collect MCP warnings via `modelMgr.StartupWarnings()` (preserving `eval-phase4-2-cli-tui-signals` and `root_test.go:1164-1221`), wire `ModelManager` into `orchestrator.Dependencies`, and chain `modelMgr.Close()` into `defer cleanup()`.
- **`internal/tui`**:
  - `Options` (`model.go:43-57`): add `MouseEnabled bool`; `CanvasState` (`views.go:26-31`): add `Framed bool`.
  - `TableSubMode` (`views.go:14-23`): add `TableSubModeModelList` and `TableSubModePolicyList` (`TableRowRef` returns `nil`, `syncActiveResourceForView` sets `ActiveResource(nil)`, `handleCanvasEnter` dispatches with `pushHistory=false` keeping `originCmd` as `":models"`/`":policy"`).
  - `keymap.go`: add `ActionResizeLeft`, `ActionResizeRight`, `ActionResizeReset`, `ActionCommandComplete`; bind `alt+left`/`alt+right` in `FocusCanvas` & `FocusChat`, `[`/`]`/`=` in `FocusCanvas` only, `tab` -> `ActionCommandComplete` in `FocusCommand` only; keep `len(HelpSections(km)) == 4` with 1 compact resize binding (`alt+←/→,[/],=` -> `"resize / reset split"`).
  - New `internal/tui/commands.go`: single `commandSpec` registry, Stage-1/Stage-2 matcher, prefix-only inline ghost-text helper, bounded popup renderer, and categorized `Commands (:)` helper for `overlay.go`.

#### Command & Picker Matrix

| Command | Bare Behavior | Arguments & Validation | Persistence |
| :--- | :--- | :--- | :--- |
| `:models` / `:model` | Opens `AI Models` picker (`Enter` switches by `ROLE`) | `:model <profile>`, `:model kopilot <profile>`, `:model router <profile\|off>` (rejects `:model off`, `:model kopilot`, `:model router`, `:model kopilot off`, unknown flags/profiles, wrong role, active stream/confirm) | Session-only |
| `:policy` / `:mode` | Opens `Policy Modes` picker (`Enter` switches) | `observe`, `propose`, `auto-safe` (rejects unknown flags/extra args; `--readonly` hard-blocks elevation above `observe`) | Session-only |
| `:split` | Reports current ratio & usage in `statusMsg` | `<25..80>` or `reset` (`62%`); TUI-local (0 orchestrator calls) | Session-only |
| `:mouse` | Toggles mouse mode on/off | `on` \| `off`; TUI-local (0 orchestrator calls) | Session-only |
| `:ctx` / `:ns` / `:dash` | Opens picker (`:ctx`, `:ns`); defaults `:dash sre` | Stage-2 palette completes cached contexts/namespaces/`sre\|compute\|topo\|net` | Session-only |

### 3.4 Existing-Test & Eval Compatibility Inventory

All existing tests across `kaiscore/pkg/{engine,config,policy,k8s,agent,orchestrator}` and `internal/tui/views_test.go` remain green untouched (including `agent_test.go:573-675,785-833`, `orchestrator_test.go:408-414,455,550,1526`, `views_test.go:160-166,475-527,628-653,864-1135`, `keymap_test.go:78-88,190,275,292-295`, `model_test.go:338-341,581-586,670-675,928-1003,1481,1541-1549,1831-2233`, and `root_test.go:283-328,409-457,556-785,892-1221`), along with all 33 existing `evals/eval-config.json` checks.

Four explicit, deliberate test assertion updates correspond directly to accepted Intent requirements:
1. **`internal/tui/keymap_test.go:167`**: `FocusCommand` `"tab"` changes from `ActionIgnore` to `ActionCommandComplete` (Intent Gap 5 explicitly replaces ignored `Tab` with palette completion; `FocusFilter` `"tab"` at `keymap_test.go:190` remains `ActionIgnore`).
2. **`internal/tui/model_test.go:1311`**: Header token assertions update from `"ctx:dev-gke"`, `"S2:gemini-3.8-flash"`, `"ViewStack:"` to `"Context: dev-gke"`, `"Kopilot: gemini-3.8-flash"`, `"Path:"` (preserving `"▄▀"`, `"v0.2.0-dev"`, `"by CC"`, `"╭"`, `"╰"`, `"Dispatch"`).
3. **`internal/tui/model_test.go:1622,1631,1668`**: Persistent header assertions update from `"ctx:"`, `"ns:"`, `"mode:"`, `"S1:"`, `"S2:"`, `"ViewStack:"` to `"Context:"`, `"K8s Rev:"`, `"Path:"`, `"Policy:"`, `"Kopilot:"`, `"Router:"` (verifying namespace in left pane border and keeping `"▄▀"`, `"██▄"`, `ver`, `"by CC"`, `"v0.2.0-rc1 · by CC"`, and zero `"⎈ KAIS"` / `"copilot"`).
4. **`cmd/kais-tui/root_test.go:274,400,493,835`**: Root TUI integration assertions update from `"ctx:..."`, `"ns:all"`, `"mode:observe"`, `"S1:..."`, `"S2:..."` to `"Context: ..."`, `"Pods (all)"`, `"Policy: Observe (RO)"`, `"Router: ..."`, `"Kopilot: ..."` (plus verifying `"K8s Rev: v1.34.0"`).

---

## 4. Alternatives Considered & Trade-Offs

1. **Live `:policy` Toggles — Existing Dynamic `policyPatchToolset` vs. Rebuilding ADK `Runtime`**
   - *Option A (Rejected)*: Rebuild the entire ADK `Runtime` (and restart `stdio` MCP subprocesses) on every `:policy` change. Adds latency, disrupts MCP sessions, and is unnecessary after Phase 4.3.
   - *Option B (Chosen)*: Reuse Milestone `005.3`'s dynamic `policyPatchToolset` (`kaiscore/pkg/agent/hitl.go:252-283`) and live `BeforeToolCallback` (`callbacks.go:288-333`), both of which already read `PolicyGate.EffectiveMode(liveCtx)` dynamically; invalidate any pending HITL confirmation when mode changes.
2. **Eliminating Duplicate Pane Titles — Additive `CanvasState.Framed` Flag vs. Unconditionally Stripping Titles in `RenderCanvas`**
   - *Option A (Rejected)*: Remove title output unconditionally from `renderViewHeader`. Breaks unframed narrow panes and `internal/tui/views_test.go:160-166`.
   - *Option B (Chosen)*: Add `CanvasState.Framed bool` (default `false`), set `true` inside `renderCanvasPane` when `useFrame` is active. Eliminates duplication inside framed panes while preserving direct `RenderCanvas` callers and `views_test.go` verbatim.
3. **Palette Live Arguments — Optional `engine.PaletteCacheProvider` vs. Expanding `tui.Dispatcher` or Querying Cluster on Keypress**
   - *Option A (Rejected)*: Add new required methods to `tui.Dispatcher` (breaks existing test fakes) or invoke `ClusterReader`/`ListContexts` over network while typing (violates zero-network SLA).
   - *Option B (Chosen)*: Add optional additive `engine.PaletteCacheProvider` implemented by `*orchestrator.Orchestrator` over in-memory snapshots (`KubeContextManager.ListContexts` + `ModelManager.ListModels`), sampled once when entering `FocusCommand`.
4. **Categorized `Commands (:)` in `?` Help — Right-Column Companion Below Logo (`innerW >= 92`) vs. Appending Single-Column Below `Overlays`**
   - *Option A (Rejected)*: Append a 15-line section below `Overlays` in single column (or split at `innerW >= 78`). Pushes `Overlays` out of the bottom 6 lines at `96x12` (`scrollOffset=99`), breaking `internal/tui/views_test.go:648-652`, or clips 51-col left bindings at `width=80`.
   - *Option B (Chosen)*: Render `Commands (:)` in the unused right column under the KAIS logo when `innerW >= 92` (`width >= 94`, capped to `<= len(leftLines)` = `40` lines; logo-only on rows `0..4` for `74..91`, stacking below `Overlays` when `innerW < 92`), preserving `len(HelpSections(km)) == 4` and keeping `Overlays` + `ctrl+v` unclipped at `96x44` and `96x12`.
5. **Model Swap Concurrency — `ModelManager` In-Flight Tracking Facade vs. Raw `DeepAgent` Pointer Replacement**
   - *Option A (Rejected)*: Swap raw `*Runtime` pointer and call `oldRT.Close()` directly. Races with an `Orchestrator` goroutine that fetched `oldRT` just before entering `Analyze`.
   - *Option B (Chosen)*: Track active `Analyze`/`ConfirmPending` calls through `ModelManager`'s mutex-guarded `inFlight` counter + `Runtime.IsBusy()`, failing fast on swaps during active turns and guaranteeing `oldRT.Close()` never runs concurrently with an active call.

---

## 5. Policy, Security & Quality Constraints

- **Session-Only Mutability & Hard-Blocks**:
  - `:models`, `:model`, `:policy`, `:mode`, `:split`, and `:mouse` are strictly in-memory session-scoped; zero writes to `kais.yaml` or kubeconfig on disk.
  - `--readonly` hard-blocks any `:policy` / `:mode` elevation above `observe` (`*policy.DeniedError`).
  - `--airgapped` host compliance runs on every Kopilot (`airgapCheck`, including `fallbackProfile`) and Router swap via strict `http`/`https` + `config.IsAllowedAirgappedHost` (blocking cloud metadata SSRF and IPv4-mapped IPv6 bypasses); model selection is strictly allowlisted to profiles declared in `kais.yaml`.
  - Pending HITL confirmations are invalidated (recording scrubbed `"invalidated"` audit entries) on Kopilot swap (`"kopilot-model-switched"`) and on policy mode changes (`"policy-changed"`), and scrubbed from TUI `currentView`/`viewHistory` in both cases.
- **Privacy & Terminal Safety**:
  - `ModelProfileInfo`, `:models` tables, and all `airgapCheck`/`BuildModel`/`Switch*` error strings never expose API keys, secrets, or URL userinfo/query/fragment.
  - Existing `SafeProjection`, `BeforeModelCallback`, and `AfterToolCallback` secret-redaction guarantees remain unchanged; Kopilot swap rotates `SessionID` and clears `LastPayload` to prevent cross-provider wire-history corruption.
  - All TUI rendered strings (including `K8s Rev`, `Path`, `Kopilot`/`Router` names, popup items, ghost text, and pane titles) pass through `SanitizeInline`/`SanitizeMultiline` (or `StripNonSGR` where intentional SGR styling such as dim ghost text is applied), `AltScreen=true`, zero panics down to `0x0`, and `< 100 ms` 1,000-row full-frame redraw budget.
  - Zero network or Kubernetes API calls while typing in `FocusCommand`.
- **Architectural Firewalls & Quality Gates**:
  - Preserve all 3 `depguard` rules (`kaiscore_isolation`, `k8s_boundary`, `adk_genai_encapsulation`) plus `tui_boundary`, `cmd_boundary`, and bidirectional isolation between `kaiscore/pkg/agent` and `kaiscore/pkg/orchestrator` (zero imports in either direction; `.golangci.yml:27-101`, `kaiscore/pkg/engine/firewall_test.go:26-92`, `internal/tui/firewall_test.go:36-87`).
  - Zero new dependencies in `go.mod` / `kaiscore/go.mod`; `bin/kais-cli` stays `< 35 MB` (`kais-cli` JSON output stays backwards-compatible via `omitempty`), and `docs/FEATURE-MAP.md` updates alongside `kaiscore/pkg/` + `cmd/` changes per `.sdlc/surface.json`.
  - Target `>= 80%` package-wide statement coverage across every modified package (`pkg/engine`, `pkg/config`, `pkg/policy`, `pkg/agent`, `pkg/orchestrator`, `cmd/kais-tui`, `internal/tui`); pass `GOPROXY=off make verify`, `GOPROXY=off make eval`, `GOPROXY=off make check-bands`, and cross-platform `GOOS=windows go vet`.

---

## 6. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED — 3-of-3 unanimous APPROVED on Round 2 (`0` Blockers, `0` new Importants) — [`docs/reviews/2026-12-04-tui-ux-resize-header-models-palette-spec-validation.md`](../reviews/2026-12-04-tui-ux-resize-header-models-palette-spec-validation.md)
- **Sign-off**: [x] Approved for Stage 2b Plan authoring & validation
- **Ready for Stage 2b (Plan)**: [`docs/plans/2026-12-04-tui-ux-resize-header-models-palette-plan.md`](../plans/2026-12-04-tui-ux-resize-header-models-palette-plan.md)
