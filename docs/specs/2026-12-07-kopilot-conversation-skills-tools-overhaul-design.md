---
slug: kopilot-conversation-skills-tools-overhaul
kind: spec
status: approved
---

# Spec: Kopilot Conversational Precision, Extensible Skills, Tools & Multi-Provider Overhaul (Milestone 014)

**Linked Intent**: [`docs/intent/2026-12-07-kopilot-conversation-skills-tools-overhaul-intent.md`](../intent/2026-12-07-kopilot-conversation-skills-tools-overhaul-intent.md)  
**Author**: @architect  
**Date**: 2026-12-07  
**Status**: Approved by @cc4i (2026-12-07)

---

## 1. Overview & Scope

- **Summary**: Overhaul Kopilot's conversational intelligence, skill extensibility, diagnostic tool signal fidelity, session/canvas lifecycle, System 1 NL boundary, multi-provider streaming parity, and full egress secret auditing across four coordinated phases over `ADK-Go v2` (`google.golang.org/adk/v2 v2.8.0`, `google.golang.org/genai v1.79.1`):
  - **Phase 1 (Conversation Intelligence, Dynamic Prompting & Intent Precision)**: Replace static `llmagent.Config.Instruction` with dynamic `InstructionProvider` carrying live scrubbed `WorkspaceState` (`ClusterContext`, `Namespace`, `PolicyMode`, `ServerVersion`, `ActiveView`, `ActiveResource`), send natural `RoleUser` turns (reserving structured JSON wrappers for `diagnose --deep` `Turn0*`), adopt an SRE/Kubernetes/Cloud-first 4-mode intent & tool-budget policy, override ADK `skilltoolset.Config.SystemInstruction` (eliminating `bash`/`scripts/` and eager multi-step execution), add optional validated `analyzers []string` to `get_cluster_health` backed by `health.Runner.RunAnalyzers`, and separate multi-step assistant narrative chunks with `\n\n`.
  - **Phase 2 (Fault-Tolerant Extensible Skills & Complete Tool Signals)**: Resolve `UserSkillsDir` from `cfg.ConfigDir` (`cmd/kais-tui/root.go:123-126`, `kaiscore/cmd/kais-cli/root.go:183-186`), introduce a pre-validated `safeSkillSource` (`user > devknowledge > builtin`) supporting same-named built-in overrides, symlink/path-traversal containment, secret scanning, and scrubbed `startupWarnings`, align 4 drifted built-in SRE `SKILL.md` runbooks to real Kopilot tools, track actual `load_skill` calls in `DeepAnalysisResult.UsedSkills` alongside additive `LoadedSkills`, and enrich tool outputs (`list_resources` `fieldSelector`, full `get_workload_perf`, richer `get_cluster_health`/`run_upgrade_check`, scrubbed `recentLines` in `get_pod_logs`, and bounded affected/PDB names in `get_blast_radius`).
  - **Phase 3 (Non-Hijacking Canvas, Scrubbing Compaction, Lazy Sessions & Resume-After-Quit UX)**: Keep the left TUI canvas undisturbed during passive conversational reads (`AutoSwitchCanvas: false` + `[1]` `ActionChip` surfacing; auto-switch only on `switch_kube_context`, `ViewDiffConfirmation`/`PendingConfirmation`, or explicit navigation), enable ADK `session/compaction` tail-retention (`TokenThreshold: 24000`, `EventRetentionSize: 12`) wrapped in a scrubbing `compaction.Summarizer` plus `CompactedContent` JSONL scrubbing, convert `JSONLSessionService` to lazy per-session hydration with bounded retention (`<= 100` files) shared across `ModelManager` swaps, add muted `role: "divider"` transcript dividers on `rotateSessionID()`, add `:new`/`:clear`, `:skills`, and `:sessions`/`:session <id>` commands preserving the exact `40/40` Help overlay ceiling, and support returning to any persisted session after quitting via `kais --session <id>` (aliases `--session-id`, `--session_id`, `-s`, plus `--session last`), `kais-cli sessions`, `kais-cli ask`/`diagnose --deep --session <id>`, and scrubbed `LoadSessionHistory` transcript rehydration.
  - **Phase 4 (System 1 NL Cleanup, Multi-Provider Parity & Full Egress Audit)**: Remove dead/false-blocking `DecisionRouter.Route` and `dec.MutationIntent` blocking from `Orchestrator.handleNaturalLanguage` (preserving `EnrichView` + explicit `ErrDecisionUnavailable` handling and `system2ToolNames`), strip `p.Thought == true` parts in `anthropicHTTPModel` & `openaiCompatHTTPModel`, coalesce consecutive same-role messages in `anthropicHTTPModel`, implement ADK-compliant SSE streaming (`Partial: true` deltas -> single aggregated `Partial: false, TurnComplete: true` response with `application/json` fallback) on both adapters, and extend `BeforeModelCallback`, `secretOnlyBeforeModelCallback`, and the `Ctrl-V` Payload Inspector to scrub, verify, and capture `req.Config.SystemInstruction` + declared tool names alongside `req.Contents`.
- **Target Users**: Kubernetes SREs, platform engineers, and cloud operators using `kais` TUI (`Kopilot`) and `kais-cli ask` / `kais-cli diagnose --deep` across Gemini, Anthropic, and local/airgapped OpenAI-compatible (Ollama/vLLM) models.
- **In Scope**:
  1. `kaiscore/pkg/engine/` (`contracts.go`, `views.go`): additive pure-domain types (`SkillInfo`, `SessionInfo`, `SessionMessage`, `ResumeCommandOptions`, `ValidateSessionID`, `FormatSessionResumeCommand`, `SkillCatalogProvider`, `SessionCatalogProvider`, `DeepAnalysisResult.{LoadedSkills,AutoSwitchCanvas}`, `ViewSpec.{AutoSwitchCanvas,SessionID}`) and offline table formatters (`FormatSkillsView`, `FormatSessionsView`).
  2. `kaiscore/pkg/agent/` (`runtime.go`, `skills.go`, `tools.go`, `callbacks.go`, `models.go`, `session_jsonl.go`, `hitl.go`, `manager.go`, `search.go`): dynamic `InstructionProvider`, `safeSkillSource`, `load_skill` tracking, expanded tool payloads, scrubbing `compaction.Summarizer`, lazy `JSONLSessionService`, shared session service in `ModelManager`, Anthropic/OpenAI-compat SSE streaming & thought filtering, and `SystemInstruction` egress auditing.
  3. `kaiscore/skills/` (`crashloop-backoff`, `k8s-upgrade-preflight`, `oomkill-triage`, `pending-pvc-scheduling`, `network-policy-blackhole`): aligned tool citations and `When to use` / `When NOT to use` triggers.
  4. `kaiscore/pkg/signals/` (`logs.go`, `collector.go`): bounded scrubbed `recentLines` support for `get_pod_logs`.
  5. `kaiscore/pkg/orchestrator/` (`orchestrator.go`, `enrich.go`): System 1 NL cleanup, non-hijacking `CapturedView` routing, offline `:skills` and `:sessions` handlers, and `ErrDecisionUnavailable` handling in `enrich.go`.
  6. `internal/tui/` (`model.go`, `commands.go`, `views.go`) & `cmd/kais-tui/root.go` & `kaiscore/cmd/kais-cli/root.go`: `cfg.ConfigDir/skills` wiring, `ModelManager.StartupWarnings()` propagation on degraded startup, non-hijacking `handleAIDone`, muted session dividers, `:new`/`:clear`, `:skills`, `:sessions`/`:session <id>` (`TableSubModeSkillList`, `TableSubModeSessionList`), `kais --session <id>` (`-s`, `--session-id`, `--session_id`, `--session last`) with scrubbed transcript hydration, full copy-pasteable exit resume command printed from both `kais` and `kais-cli` (`ask`, `diagnose --deep`), `kais-cli sessions`, and `kais-cli diagnose --deep --session <id>`.
- **Out of Scope**:
  - Multi-directory `skills.dirs[]` arrays in `kais.yaml` (single `cfg.ConfigDir/skills` directory only).
  - Remote skill downloads or exposing `bash`/`sh`/script execution tools to Kopilot.
  - SQLite session storage (JSONL under `XDG_STATE_HOME/kais/sessions/` only).
  - Milestone 008 Live Voice Steering (`internal/audio/`) and Milestone 006 Private Remote Transport (`pkg/remote/`).

### Alternatives Considered

| Alternative | Decision | Rationale |
| :--- | :--- | :--- |
| **ADK `InstructionProvider` carrying live `WorkspaceState` + clean `RoleUser` turns** | **Chosen** | `llmagent.Config.InstructionProvider` (`func(agent.ReadonlyContext) (string, error)`) runs on every LLM step without `{}` templating and reads per-turn `ctx.Value(...)`. Keeps multi-turn session history clean while giving every step live `ActiveResource`, `ActiveView`, `ServerVersion`, and `PolicyMode`. |
| **Keep per-turn `"User Query / Workspace"` wrapper in `buildGroundedPrompt`** | **Rejected** | Pollutes persisted `RoleUser` history with stale workspace headers from earlier turns and biases models to treat greetings/clarifications as one-shot cluster commands. |
| **Pre-validated `safeSkillSource` (`user > devknowledge > builtin`) with startup secret scanning** | **Chosen** | ADK's `skill.NewFileSystemSource` and `skill.NewMergedSource` fail `ListFrontmatters` on any malformed YAML or duplicate skill name, crashing every Kopilot turn at runtime (`SkillToolset.ProcessRequest`). Pre-validation isolates bad skills into scrubbed `startupWarnings` and enables clean user overrides of built-in skills. |
| **Keep raw `skill.NewMergedSource`** | **Rejected** | A single typo or same-named override in `~/.config/kais/skills/` breaks all Kopilot turns with `ErrInvalidFrontmatter` or `ErrDuplicateSkill`, and leaves user skills unscanned for secrets. |
| **ADK `session/compaction` tail-retention (`TokenThreshold: 24000, EventRetentionSize: 12`) + bounded scrubbing `compaction.Summarizer` wrapper + `CompactedContent` JSONL scrub** | **Chosen** | ADK-Go `v2.8.0`'s default `LLMSummarizer` (`compaction.NewLLMSummarizer(compaction.LLMSummarizerConfig{Model, Timeout})`) invokes `model.GenerateContent` directly (bypassing `BeforeModelCallback`) and appends `ev.Actions.Compaction.CompactedContent` directly to `SessionService`. Wrapping it with pre-egress & post-response `ScrubText` + `ScrubInlineKV` + `HasUnredactedSecret` abort-without-data-loss preserves `100%` egress/persistence redaction and bounds latency (`Timeout: 30s`). |
| **Use raw `compaction.NewLLMSummarizer` with default `runner.Config.Compaction`** | **Rejected** | Introduces a secret-egress bypass during compaction summarization and leaves compacted summaries unscrubbed in `.jsonl` files (`session_jsonl.go:214-222` only scrubs `ev.Content`). |
| **Preserve `CapturedView` for `kais-cli ask` + opt-in `AutoSwitchCanvas` & deterministic `[1..4]` chip binding in TUI** | **Chosen** | Keeps `kais-cli ask --format table|json|md` rendering intact (`cli_test.go:379-401`) while keeping the TUI left canvas/cursor/filter undisturbed during passive reads and binding `[1..4]` hotkeys (`handleChip` / `renderChipsBar`) to Kopilot's advertised `[1]` diagnostic chip (with automatic swap for `switch_kube_context` and `ViewDiffConfirmation` HITL approvals). |
| **Unconditional `CapturedView` left-canvas overwrite on all NL turns** | **Rejected** | Hijacks the operator's active canvas and mutates `Workspace.ActiveView` / `ActiveResource` whenever Kopilot runs background read tools (`list_resources`, `get_cluster_health`, `get_workload_perf`). |
| **Remove `DecisionRouter.Route` from `handleNaturalLanguage`, keep in `EnrichView`** | **Chosen** | Eliminates redundant S1 latency and false-positive `observe`-mode write-verb blocks on advisory questions (`"how do I scale?"`) while preserving `EnrichView` triage and `policyPatchToolset` + `BeforeToolCallback` write enforcement. |
| **Pure-domain `engine.SkillCatalogProvider` & `engine.SessionCatalogProvider` interfaces** | **Chosen** | Honors `.golangci.yml` `depguard` and `kaiscore/pkg/engine/firewall_test.go` (forbidding `pkg/orchestrator` and `internal/tui` from importing `pkg/agent`). |
| **Opt-in `kais --session <id>` / `--session last` + scrubbed `LoadSessionHistory` transcript hydration** | **Chosen** | Preserves fresh per-run TUI session IDs by default (preventing accidental poisoned/stale cross-run replay) while letting operators seamlessly return to any persisted JSONL session after quitting, with live `InstructionProvider` grounding, zero resurrected HITL confirmations, and strict session ID allowlist validation. |
| **Auto-resume the last Kopilot session silently on every `kais` launch** | **Rejected** | Risks carrying stale incident context or poisoned turns across unrelated launches and violates Milestone 003b's fresh-run isolation invariant. |

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1 (Phase 1): Conversational Precision, Dynamic Prompting, Custom Skill Instruction & Scoped Health

**As a** Kubernetes SRE opening Kopilot chat  
**I want** Kopilot to clarify ambiguous requests without running cluster-wide scans, see my current selected resource and view automatically, and scope health checks to specific analyzers  
**So that** chat turns are fast, accurate, and free of unsolicited RBAC/API scan storms or hallucinated `bash` skill steps.

#### Scenario 1.1: Ambiguous troubleshooting prompt clarifies without cluster tool calls
```gherkin
Given Kopilot is configured with an active cluster context "prod-gke", namespace "payments", and ActiveResource "pods/payments/checkout-0"
When the user sends the natural-language message "can you help me do troubleshooting"
Then llmagent.Config.InstructionProvider injects live scrubbed WorkspaceState (context "prod-gke", namespace "payments", policy "observe", activeView, serverVersion, and activeResource "pods/payments/checkout-0") into SystemInstruction
And the persisted RoleUser message contains the scrubbed natural user utterance without a "User Query:" / "Workspace:" wrapper
And the SkillToolset system instruction omits all references to "bash" or "scripts/" and instructs Kopilot to clarify before invoking load_skill or heavy scans
And Kopilot asks concise scoping questions referencing "pods/payments/checkout-0" with zero get_cluster_health or cluster-wide calls
```

#### Scenario 1.2: Scoped `get_cluster_health` with valid vs unknown `analyzers`
```gherkin
Given a cluster reader with 17 registered deterministic analyzers in health.Runner
When Kopilot invokes get_cluster_health with namespace "payments" and analyzers ["pod_crash_oom", "autoscaling_pdb"]
Then the tool calls health.Runner.RunAnalyzers(ctx, "payments", "pod_crash_oom", "autoscaling_pdb") rather than running all 17 analyzers
And the returned JSON contains analyzer summaries, findings with message/evidence/remediation, and correlated incidents
When Kopilot invokes get_cluster_health with an unknown analyzer name ["nonexistent_check"]
Then the tool returns an explicit validation error listing all 17 canonical analyzer names instead of silently returning score 100 with zero findings
```

#### Scenario 1.3: Multi-step tool narrative formatting
```gherkin
Given Kopilot emits assistant text before calling a read-only tool and emits follow-up analysis text after the tool responds
When Runtime.Analyze aggregates the turn events and streams deltas
Then consecutive non-empty text segments are separated by "\n\n" in DeepAnalysisResult.Narrative and streaming deltas so sentences never concatenate mid-word
```

### Story 2 (Phase 2): Fault-Tolerant User Skills (`cfg.ConfigDir/skills`), Aligned Runbooks & Complete Tool Signals

**As a** platform engineer extending Kopilot with team runbooks  
**I want** `~/.config/kais/skills/` to load even without `kais.yaml`, override built-in skills cleanly, ignore malformed or secret-leaking skill files with startup warnings, and receive full diagnostic signals from every Kopilot tool  
**So that** custom skills never crash runtime turns and Kopilot sees OOM headroom, probe failures, PDBs, recent pod logs, and event field selectors.

#### Scenario 2.1: `cfg.ConfigDir/skills` loading, built-in override, and malformed/secret/symlink skill isolation
```gherkin
Given kais.yaml does not exist (cfg.SourceFile == "") while cfg.ConfigDir resolves to "~/.config/kais"
And "~/.config/kais/skills/" contains:
  | Directory | Content |
  | crashloop-backoff | Valid SKILL.md overriding built-in crashloop-backoff |
  | bad-yaml | Malformed YAML frontmatter |
  | secret-runbook | Valid YAML frontmatter containing "sk-live-secret1234567890" or "--tls-key=mysecret" in raw SKILL.md |
  | escaped-link | Symlink skill directory OR intermediate "references/" symlink resolving outside cfg.ConfigDir/skills |
When kais-tui or kais-cli initializes safeSkillSource via NewSkillsToolsetWithReport
Then "crashloop-backoff" resolves from the user override with zero ErrDuplicateSkill failure
And "bad-yaml", "secret-runbook", and "escaped-link" are skipped (and LoadResource/ListResources enforce os.OpenRoot confinement restricted to references/ and assets/) without failing startup or runtime LLM turns
And scrubbed startup warnings naming the skipped skill directories (with zero leaked secret values) are surfaced via StartupWarnings() even when ModelManager starts degraded with ErrMissingAPIKey
And when cfg.ConfigDir/skills is absent or empty, zero startup warnings are emitted
```

#### Scenario 2.2: Accurate `UsedSkills` vs `LoadedSkills` telemetry & aligned built-in runbooks
```gherkin
Given all 5 built-in SRE SKILL.md files cite only declared Kopilot tools and parameters (zero "--previous", "BlastRadiusGraph", "pkg/signals", or "Analyzer #13")
When Kopilot completes a turn without calling load_skill
Then DeepAnalysisResult.UsedSkills is empty and DeepAnalysisResult.LoadedSkills lists the loaded skill names
When Kopilot invokes load_skill with name "oomkill-triage" during a turn
Then DeepAnalysisResult.UsedSkills contains ["oomkill-triage"]
```

#### Scenario 2.3: Complete tool signal fidelity and RBAC 403 error propagation
```gherkin
Given a workload with CFS throttling, memory headroom 12%, exit code 137, readiness failures, PDB disruptionsAllowed=0, non-ERROR panic log lines, and events filtered by involvedObject.name
When Kopilot invokes list_resources(resource="events", fieldSelector="involvedObject.name=checkout-0"), get_workload_perf, get_pod_logs, and get_blast_radius
Then list_resources forwards FieldSelector into engine.ListOptions.FieldSelector and propagates RBAC 403 errors cleanly
And get_workload_perf returns MemoryHeadroomPct, RestartVelocityPerHr, ExitCodes, HPACurrentReplicas/HPAMaxReplicas, HasPDB, PDBDisruptionsAllowed, ReadinessFailures, LivenessFailures, ReadyEndpoints/TotalEndpoints, IngressBackendsHealthy, LatencyP50Ms/P95Ms/P99Ms, scrubbed LogSamples, scrubbed NetworkSignals, and scrubbed DegradedSources
And get_pod_logs returns bounded scrubbed recentLines (<= 40 lines, <= 8 KiB) alongside error clusters so non-ERROR panics and startup logs are visible
And get_blast_radius returns bounded scrubbed affectedResources (<= 25) and pdbBlockerNames (<= 10) alongside counts
```

### Story 3 (Phase 3): Non-Hijacking Canvas, Scrubbing Compaction, Lazy JSONL Sessions & TUI Session Commands

**As a** TUI operator triaging live incidents  
**I want** conversational tool calls to leave my left resource table undisturbed while surfacing a `[1]` chip to open their view, long chats to compact without leaking secrets or loading every past session into RAM, and explicit session/skill controls (`:new`, `:clear`, `:skills`, `:sessions`)  
**So that** I keep spatial context in the TUI and predictable session boundaries across model and cluster switches.

#### Scenario 3.1: Non-hijacking left canvas, `kais-cli ask` parity & reachable `[1]` `ActionChip`
```gherkin
Given the TUI left canvas displays ":po -n payments" with cursor on row 2 and filter "checkout"
When Kopilot answers a chat question by calling get_cluster_health or get_workload_perf
Then DeepAnalysisResult.AutoSwitchCanvas is false and SuggestedChips includes a Tier-0 "[1]" ActionChip (e.g. ":health -n payments" or ":perf ...")
And Orchestrator.handleNaturalLanguage preserves CapturedView on the returned ViewSpec (so kais-cli ask table/json/md output stays intact) with ViewSpec.AutoSwitchCanvas == false and skips syncWorkspaceView so Workspace.ActiveView and Workspace.ActiveResource remain unchanged
And TUI handleAIDone preserves the left canvas, cursor, activeFilter, and originCmd, attaches the chips to the Kopilot transcript entry, and merges Kopilot's chips ahead of existing view chips on a cloned currentView (preserving any active :audit :undo chip first) so pressing "1" dispatches Kopilot's "[1]" view directly
And when m.currentView is nil, renderChipsBar and handleChip bind "1..4" to the latest Kopilot entry's chips
When Kopilot invokes switch_kube_context or propose_resource_patch / apply_resource_patch
Then AutoSwitchCanvas is true (or PendingConfirmation != nil) and the left canvas transitions to the context or DiffConfirmationView
```

#### Scenario 3.2: Scrubbing tail-retention compaction & lazy bounded JSONL sessions
```gherkin
Given JSONLSessionService points to a directory with 120 persisted *.jsonl session files
When NewJSONLSessionService starts or ModelManager.SwitchKopilot swaps models
Then startup hydrates zero full session event streams into RAM and ModelManager reuses the shared JSONLSessionService instance
And List() merges in-memory and on-disk sessions ordered ascending by (LastUpdateTime, UserID, SessionID) using lightweight file metadata
And Get(ctx, req) lazily hydrates only the requested session under synchronization (returning session.ErrNotFound if absent) and Delete removes both in-memory and unhydrated on-disk files
And Create() prunes oldest non-active .jsonl files beyond the retention cap (100) and evicts pruned entries from memory caches
When a long session crosses TokenThreshold (24000) with EventRetentionSize (12)
Then the scrubbing compaction.Summarizer (wrapping compaction.NewLLMSummarizer with Timeout: 30s) scrubs all cloned input events (ev.Author, Content, CompactedContent) via ScrubText + ScrubInlineKV and blocks outbound summarization if HasUnredactedSecret still triggers
And if the returned CompactedContent fails HasUnredactedSecret after scrubbing, the summarizer declines compaction via a scrubbed error so ADK preserves the original raw history intact (zero data loss)
And JSONLSessionService.AppendEvent scrubs ev.Actions.Compaction.CompactedContent before writing to disk
And if compaction returns compaction.ErrCompaction or a timeout, Runtime.Analyze degrades gracefully without failing the user's turn
```

#### Scenario 3.3: TUI session dividers, `:new`/`:clear`, `:skills`, and `:sessions`
```gherkin
Given the operator is in the TUI with an active Kopilot transcript
When a cluster switch, Kopilot model swap, or ":new" rotates m.sessionID
Then a muted non-error divider entry (role "divider" styled with Palette().MutedFg: "── New Kopilot session (<id>) ──") is appended to m.chatEntries, pending confirmations are scrubbed, and backend pending confirmations are invalidated
When the operator runs ":clear" while idle
Then m.chatEntries is cleared, m.sessionID rotates, pending confirmations are invalidated, and a fresh muted session divider is shown
When the operator runs ":new" or ":clear" while aiStreaming is true
Then the command is rejected with a status notice without mutating m.sessionID or m.chatEntries
When the operator runs ":skills" or ":sessions" (offline, even with no active cluster or degraded ErrMissingAPIKey)
Then dispatchColonCommand forwards Action.SessionID = m.sessionID so ":sessions" accurately marks the active session row
And ":skills" renders SKILL / SOURCE / DESCRIPTION (TableSubModeSkillList; Enter shows skill summary with zero K8s calls)
And ":sessions" renders ACTIVE / SESSION / EVENTS / UPDATED / PREVIEW (TableSubModeSessionList; Enter loads scrubbed history via SessionCatalogProvider.LoadSessionHistory, replaces m.chatEntries with hydrated turns + muted "── Resumed Kopilot session (<id>) ──" divider, switches m.sessionID, invalidates pending confirmations, and never invokes K8s describe)
And running ":session <id>" validates the session ID and resumes (or starts if absent) that session with the same streaming guard, confirmation invalidation, and transcript hydration
And pressing "0" on ":skills" or ":sessions" routes cleanly to ":ns all" via handleAllNamespaces
And RenderHelpOverlay remains exact 40/40 lines and RenderHelpCommands(theme, 40, 34) stays <= 34 lines (30/34, rendering "new / clear")
```

#### Scenario 3.4: Resume persisted Kopilot session after quitting (`kais --session <id>`, `--session last`, `kais-cli sessions`)
```gherkin
Given persisted JSONL sessions exist under "$XDG_STATE_HOME/kais/sessions/" including "tui-prod-abc123-1" (with user, assistant, thought, tool-call, compaction-summary, and historical confirmation events)
When the operator runs "kais-cli sessions" (offline, even with no active cluster)
Then kais-cli prints persisted sessions (ID, event count, updated timestamp, scrubbed preview) in table, json, or md format
When the operator launches "kais --session tui-prod-abc123-1" (or aliases "-s", "--session-id", "--session_id") OR "kais --session last"
Then ValidateSessionID validates the ID and JSONLSessionService lazily hydrates only that single session file
And LoadSessionHistory returns trailing scrubbed user, assistant (excluding Part.Thought), and compaction-summary messages (<= 50 messages, <= 8 KiB each) with zero resurrected PendingConfirmation state
And the TUI opens with m.sessionID == "tui-prod-abc123-1", hydrated m.chatEntries, and a muted divider "── Resumed Kopilot session (tui-prod-abc123-1) ──", and subsequent turns inject live WorkspaceState via InstructionProvider
When the operator launches "kais --session inc-4821" for a valid new session ID not yet on disk
Then the TUI starts with m.sessionID == "inc-4821" and a muted divider "── Started Kopilot session (inc-4821) ──" so subsequent turns persist under "inc-4821"
When the operator passes an invalid or path-traversal session ID such as "kais --session ../etc/passwd"
Then kais exits immediately with a clear validation error before initializing the TUI or reading files
When the operator quits kais cleanly after sending at least one Kopilot turn (or resuming an existing session)
Then kais prints the full copy-pasteable resume command to stderr via FormatSessionResumeCommand preserving active flags (e.g. "Resume Kopilot session: kais --context <ctx> -n <ns> --session <id>"); Tier-0 runs with zero Kopilot turns print nothing
When the operator runs "kais-cli ask ..." or "kais-cli diagnose --deep ..." in table or md format (with or without an explicit --session flag)
Then kais-cli assigns a concrete validated session ID when --session is omitted, persists the turn under that ID, and prints both the full copy-pasteable kais-cli continuation command and the full kais TUI resume command to stderr preserving invocation flags (e.g. --kubeconfig, --context, -n/-A, --config, --readonly, --airgapped)
And when "--format json" is passed, kais-cli emits valid pure JSON containing "sessionId": "<id>" on ViewSpec with zero non-JSON resume lines appended to stderr
And non-session kais-cli commands (health, perf, diagnose without --deep, ctx, models, audit, undo, sessions) print zero resume hints
```

### Story 4 (Phase 4): System 1 NL Cleanup, Multi-Provider Streaming Parity & Full `SystemInstruction` Egress Audit

**As a** security-conscious SRE using Gemini, Claude, or local Ollama/vLLM models  
**I want** advisory questions mentioning write verbs to work in `observe` mode, Anthropic and OpenAI-compatible adapters to stream cleanly without leaking thoughts or triggering HTTP 400 errors, and `BeforeModelCallback` + `Ctrl-V` to audit `SystemInstruction` as well as conversation contents  
**So that** every provider behaves consistently and zero credentials can leak through system instructions or custom skills.

#### Scenario 4.1: Advisory write-verb question succeeds in `observe` mode while actual mutations stay blocked
```gherkin
Given PolicyMode is "observe" and DecisionRouter is configured
When the user asks Kopilot "how do I scale deployment/api to 5 replicas and what risks should I check?"
Then Orchestrator.handleNaturalLanguage dispatches directly to System 2 without invoking DecisionRouter.Route or blocking on MutationIntent
And Kopilot answers conversationally without mutating the cluster
And if a model attempts to call apply_resource_patch or any mutating tool in observe mode, policyPatchToolset and BeforeToolCallback still hard-block the mutation via PolicyGate.CheckMutation
And EnrichView continues invoking DecisionRouter.Route with explicit errors.Is(err, engine.ErrDecisionUnavailable) fallback handling
```

#### Scenario 4.2: Anthropic & OpenAI-compat SSE streaming, thought filtering & role coalescing
```gherkin
Given a session containing a prior Gemini assistant turn with Part{Thought: true, Text: "internal thought"} and consecutive RoleUser turns after a cancelled request
When anthropicHTTPModel.GenerateContent(ctx, req, true) or openaiCompatHTTPModel.GenerateContent(ctx, req, true) executes
Then buildPayload omits all Part{Thought: true} parts from outbound request bodies
And anthropicHTTPModel coalesces adjacent same-role messages into single alternating user/assistant turns so no HTTP 400 role-alternation error occurs
And when the upstream returns text/event-stream SSE deltas (text and tool_use/tool_calls fragments), the adapter yields incremental Partial:true responses followed by exactly one final aggregated Partial:false, TurnComplete:true LLMResponse containing merged text and complete FunctionCall parts
And when the upstream ignores stream:true and responds with application/json, the adapter falls back seamlessly to single-JSON decoding
And when ctx is cancelled mid-stream or the SSE stream drops unexpectedly, the adapter stops reading cleanly and surfaces a sanitized error without panicking or leaking goroutines
```

#### Scenario 4.3: Full `SystemInstruction` egress secret scrubbing/blocking & valid `Ctrl-V` JSON capture
```gherkin
Given req.Config.SystemInstruction or req.Contents contains a scrubbable secret or an unredacted secret surviving scrubbing
When BeforeModelCallback or secretOnlyBeforeModelCallback inspects the outbound LLMRequest
Then scrubAndInspectRequest scrubs req.Config.SystemInstruction and req.Contents (including non-text parts via ScrubText + ScrubInlineKV) in place
And scans all resulting inspectable strings via HasUnredactedSecret, allowing scrubbed payloads (consistent with existing agent_test.go contracts) and blocking the outbound model call if any unredacted secret survives
And Ctrl-V LastPayload captures valid structured redacted JSON containing {"systemInstruction": ..., "tools": [...], "contents": [...]} with SetEscapeHTML(false), masked <GEMINI_THOUGHT_SIGNATURE:N bytes>, and valid-JSON size bounding <= 128 KiB so json.Indent pretty-printing succeeds
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  subgraph RootTUI["Root Module (internal/tui and cmd/kais-tui)"]
    TUI["Model (Non-Hijack handleAIDone, Resume Hydration, new/clear, Divider, Skill/Session Tables)"]
    CMD["commandSpecs (new, skills, sessions) and Help 40/40"]
    OV["Ctrl-V Payload Overlay (max 128 KiB)"]
  end

  subgraph Engine["kaiscore/pkg/engine (Pure-Go Contracts)"]
    CTR["DeepAnalysisResult (UsedSkills, LoadedSkills, AutoSwitchCanvas), ViewSpec, SkillInfo, SessionInfo, SessionMessage"]
    PROV["SkillCatalogProvider and SessionCatalogProvider (ListSessions, LoadSessionHistory)"]
    VIEWS["FormatSkillsView and FormatSessionsView"]
  end

  subgraph Orch["kaiscore/pkg/orchestrator (Zero pkg/agent import)"]
    NL["handleNaturalLanguage (Direct S2, Non-Hijack View Routing)"]
    CLI0["handleLocalOrCLI (skills, sessions)"]
    ENR["EnrichView (DecisionRouter + ErrDecisionUnavailable)"]
  end

  subgraph Agent["kaiscore/pkg/agent (ADK-Go v2.8.0 Encapsulated)"]
    MGR["ModelManager (Shared Lazy JSONLSessionService and StartupWarnings)"]
    RT["Runtime (InstructionProvider, Scrubbing Compaction, Paragraph Joins)"]
    SK["safeSkillSource (user overrides devknowledge and builtin, YAML/Secret Gate)"]
    TL["Tools (Scoped Health 17, Full Perf, Log RecentLines, FieldSelector)"]
    CB["CallbackGuard (SystemInstruction + Contents Scan, load_skill Track, Ctrl-V JSON)"]
    MDL["anthropicHTTPModel and openaiCompatHTTPModel (SSE Stream, No Thought Leak, Coalesce)"]
    SES["Lazy JSONLSessionService (On-Demand Get, Max 100, CompactedContent Scrub)"]
  end

  TUI --> CMD
  TUI --> OV
  TUI --> NL
  TUI --> CLI0
  NL --> CTR
  CLI0 --> PROV
  CLI0 --> VIEWS
  NL --> RT
  ENR --> CTR
  MGR --> RT
  MGR --> SES
  MGR -.implements.-> PROV
  RT --> SK
  RT --> TL
  RT --> CB
  RT --> MDL
  RT --> SES
```

### 3.2 Sequence Diagrams (Complex Flows)

#### 3.2.1 Conversational Turn, Dynamic `InstructionProvider`, `SystemInstruction` Audit & Non-Hijacking Canvas

```mermaid
sequenceDiagram
  autonumber
  actor User
  participant TUI as TUI Model
  participant Orch as Orchestrator
  participant RT as Agent Runtime
  participant ADK as ADK Runner
  participant CB as CallbackGuard
  participant LLM as LLM Provider

  User->>TUI: Send chat message
  TUI->>Orch: Dispatch ActionNaturalLanguage with sessionID
  Orch->>RT: Analyze with WorkspaceState context
  RT->>ADK: Run with natural user message
  ADK->>RT: Call InstructionProvider for live scrubbed WorkspaceState
  ADK->>ADK: SkillToolset ProcessRequest adds custom prompt and skills XML
  ADK->>CB: BeforeModelCallback inspects SystemInstruction and Contents
  alt Unredacted secret remains in SystemInstruction or Contents
    CB-->>ADK: Return ErrBlockedUnredactedSecret
    ADK-->>Orch: Return sanitized error with zero network egress
  else Redacted and clean
    CB->>CB: Capture Ctrl-V JSON (systemInstruction, tools, contents)
    CB-->>ADK: Allow outbound call
    ADK->>LLM: GenerateContent with stream=true
    loop SSE Deltas
      LLM-->>ADK: LLMResponse with Partial=true
      ADK-->>TUI: StreamDelta (Text, Thought, or ToolName)
    end
    LLM-->>ADK: Final LLMResponse (Partial=false, TurnComplete=true)
    opt Passive read tool called
      ADK->>CB: AfterToolCallback scrubs result and records load_skill name
      ADK-->>RT: Capture view with AutoSwitchCanvas=false and ActionChip 1
    end
    RT-->>Orch: DeepAnalysisResult (Narrative, UsedSkills, LoadedSkills, AutoSwitchCanvas)
    alt AutoSwitchCanvas is false
      Orch-->>TUI: Return ViewSpec with AutoSwitchCanvas=false and ActionChip 1
      TUI->>TUI: Append chatEntry, merge chips onto cloned view, keep left canvas
    else switch_kube_context or ViewDiffConfirmation
      Orch-->>TUI: Return ViewSpec with AutoSwitchCanvas=true
      TUI->>TUI: Apply view onto left canvas
    end
  end
```

#### 3.2.2 Fault-Tolerant `safeSkillSource` Startup & Override Resolution

```mermaid
sequenceDiagram
  autonumber
  participant Entry as CLI or TUI Entry
  participant Skills as NewSkillsToolsetWithReport
  participant UserFS as User Skills Dir
  participant Builtin as Embedded Skills

  Entry->>Skills: Pass SkillsOptions (cfg.ConfigDir/skills and Scrubber)
  Skills->>UserFS: Open via os.OpenRoot, reject symlinks, enforce max 256 KiB
  loop Each user skill directory
    Skills->>Skills: Scan raw SKILL.md bytes for secrets, ParseBytes, Validate, check dirName
    alt Valid and secret-free
      Skills->>Skills: Register in userMap (cleanly shadows built-in skill)
    else Malformed YAML, name mismatch, symlink, or secret hit
      Skills->>Skills: Skip skill and append scrubbed StartupWarning
    end
  end
  Skills->>Builtin: Load DevKnowledgeFS (if enabled) and BuiltinFS, skip overridden names, sort
  Skills-->>Entry: Return SkillToolset (custom prompt), SkillInfo list, and startupWarnings
```

#### 3.2.3 Scrubbing Tail-Retention Compaction, Lazy JSONL Session Lifecycle & Resume Hydration

```mermaid
sequenceDiagram
  autonumber
  participant Entry as CLI or TUI Entry
  participant ADK as CompactionRequestProcessor
  participant Sum as scrubbingSummarizer
  participant LLM as Summarizer Model
  participant Store as Lazy JSONLSessionService
  participant Disk as Session JSONL Files

  opt Launch with --session id or switch via :sessions
    Entry->>Store: ValidateSessionID and LoadSessionHistory (max 50 messages)
    Store->>Disk: Read single session file lazily or return ErrNotFound
    Store-->>Entry: Scrubbed user, assistant, and summary messages (no thoughts or HITL)
  end
  ADK->>Store: Get session by app, user, and sessionID
  alt Session not cached in memory
    Store->>Disk: Read single session file lazily or return ErrNotFound
    Store->>Store: Hydrate session into in-memory cache
  end
  ADK->>ADK: Tokens exceed TokenThreshold (24000), keep EventRetentionSize (12)
  ADK->>Sum: SummarizeEvents on older events
  Sum->>Sum: Deep-clone and scrub Author, Content, and CompactedContent
  alt Pre-egress HasUnredactedSecret triggers
    Sum-->>ADK: Return scrubbed error (zero LLM egress, raw history preserved)
  else Pre-egress clean
    Sum->>LLM: Call inner LLMSummarizer (30s timeout)
    alt Summarizer succeeds and post-scrub clean
      LLM-->>Sum: Return CompactedContent
      Sum->>Sum: Scrub CompactedContent and verify HasUnredactedSecret
      Sum-->>ADK: Return scrubbed EventCompaction
      ADK->>Store: AppendEvent with compaction summary
      Store->>Store: Scrub Content, Confirmations, and CompactedContent in place
      Store->>Disk: Append JSONL line
    else Summarizer fails, times out, or post-scrub secret hit
      LLM-->>Sum: Error or declined compaction
      Sum-->>ADK: Return scrubbed error (ADK continues preserving raw history)
    end
  end
```

### 3.3 Exact Go Contracts & Behavioral Specifications

#### A. Pure-Go Engine Contracts (`kaiscore/pkg/engine/contracts.go`, `views.go`)

1. **Additive fields on existing structs (`contracts.go`)**:
   - `DeepAnalysisResult` (`contracts.go:754-771`):
     - `UsedSkills []string` — populated strictly with skill names invoked via `load_skill` in that turn (deduplicated, call order).
     - `LoadedSkills []string` (`json:"loadedSkills,omitempty"`) — all loaded skill names available during the turn.
     - `AutoSwitchCanvas bool` (`json:"autoSwitchCanvas,omitempty"`) — `true` only when a tool/command requests immediate left-canvas replacement (`switch_kube_context`, `propose_resource_patch`, `apply_resource_patch`, or explicit navigation).
   - `ViewSpec` (`contracts.go:572-594`):
     - `AutoSwitchCanvas bool` (`json:"autoSwitchCanvas,omitempty"`).
     - `SessionID string` (`json:"sessionId,omitempty"`) — populated on System 2 responses (`handleNaturalLanguage`, `diagnose --deep`) so `--format json` callers and exit handlers always have the exact persisted session ID.
   - `LogAnomalyReport` (`contracts.go`):
     - `RecentLines []string` (`json:"recentLines,omitempty"`) — bounded scrubbed trailing log lines (`<= 40` lines, `<= 8 KiB`).
2. **Pure-domain catalog contracts (`contracts.go`)**:
   ```go
   type SkillInfo struct {
       Name        string `json:"name"`
       Description string `json:"description"`
       Source      string `json:"source"` // "builtin", "devknowledge", "user", "user (overrides builtin)"
       Overrides   bool   `json:"overrides,omitempty"`
   }

   type SessionInfo struct {
       ID         string    `json:"id"`
       UpdatedAt  time.Time `json:"updatedAt"`
       EventCount int       `json:"eventCount"`
       Preview    string    `json:"preview,omitempty"`
       Active     bool      `json:"active,omitempty"`
   }

   type SessionMessage struct {
       Role      string    `json:"role"`                // "user", "assistant", or "summary"
       Content   string    `json:"content"`             // scrubbed text/markdown (<= 8 KiB)
       Tools     []string  `json:"tools,omitempty"`     // deduplicated non-HITL tool names
       Timestamp time.Time `json:"timestamp,omitempty"`
   }

   // ValidateSessionID enforces ^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$ and forbids "..".
   func ValidateSessionID(id string) error

   type ResumeCommandOptions struct {
       Binary        string // "kais" or "kais-cli"
       Subcommand    string // "" for kais; "ask" for kais-cli
       SessionID     string
       Context       string
       Namespace     string
       AllNamespaces bool
       Kubeconfig    string
       ConfigDir     string
       ReadOnly      bool
       Airgapped     bool
       QueryHint     string // optional trailing argument hint for kais-cli ask
   }

   // FormatSessionResumeCommand builds a safely shell-quoted, copy-pasteable resume command
   // preserving only non-default invocation flags and stripping control/newline characters.
   func FormatSessionResumeCommand(opts ResumeCommandOptions) string

   type SkillCatalogProvider interface {
       ListSkills() []SkillInfo
   }

   type SessionCatalogProvider interface {
       ListSessions(ctx context.Context, activeSessionID string) ([]SessionInfo, error)
       LoadSessionHistory(ctx context.Context, sessionID string, maxMessages int) ([]SessionMessage, error)
   }
   ```
3. **Offline table formatters (`views.go`)**:
   - `FormatSkillsView(skills []SkillInfo, routerMode string) *ViewSpec`: columns `SKILL`, `SOURCE`, `DESCRIPTION`; `TableRow.Ref == nil`.
   - `FormatSessionsView(sessions []SessionInfo, activeID, routerMode string) *ViewSpec`: columns `ACTIVE`, `SESSION`, `EVENTS`, `UPDATED`, `PREVIEW`; `TableRow.ID = s.ID`; `TableRow.Ref == nil`.

#### B. Agent Runtime, Skills, Tools, Callbacks, Models & Sessions (`kaiscore/pkg/agent/`)

1. **Dynamic `InstructionProvider` & Natural History (`runtime.go:91-116,258-340,425-476,652-685`)**:
   - Attach per-turn sanitized `WorkspaceState` via `context.WithValue` inside `Runtime.Analyze` before calling `runner.Run(ctx, ...)`.
   - Configure `llmagent.Config.InstructionProvider = r.buildDynamicInstruction` (leaving `Instruction` empty so ADK never runs `{}` state-template substitution over user/workspace strings).
   - `buildDynamicInstruction(ctx agent.ReadonlyContext) (string, error)` renders (falling back safely to live `r.session.ClusterContext()` / `PolicyGate` when `WorkspaceState` is absent from `ctx`, e.g., during `hitl.go:971` `resumeADKConfirmation`):
     - SRE/Kubernetes/Cloud-first persona and off-topic gentle-steering boundary.
     - 4-mode intent & tool-budget policy (clarify before scanning; narrowest read-only tool when scoped; explicit-only cluster-wide audits; zero-cluster conceptual Q&A via direct knowledge / `devknowledge_*` / `google_search`).
     - Dynamic capability hints (Developer Knowledge MCP, user MCP servers, `google_search`).
     - Live scrubbed `WorkspaceState` block: `cluster`, `namespace` (`"all"` when empty), `policy`, `serverVersion` (when non-empty), `activeView` (when non-empty), `activeResource` (`<resource>/<ns>/<name>` or `<resource>/<name>` when non-nil).
   - `buildUserMessage(req, scrubber)`: when `req.Turn0Health == nil && req.Turn0Perf == nil && req.Turn0Graph == nil`, return `scrubber.ScrubInlineKV(scrubber.ScrubText(strings.TrimSpace(req.Query)))` directly. When any `Turn0*` snapshot is present (`diagnose --deep`), append the scrubbed `Turn0*` JSON sections.
   - Multi-step narrative join (`runtime.go:425-427`): when `narrative.Len() > 0 && textStep != ""`, write `"\n\n"` before `textStep` (and emit `"\n\n"` in `onDelta` before the first non-empty delta of a new post-tool model step).
   - Handle `errors.Is(err, compaction.ErrCompaction)` in `Runtime.Analyze`'s runner loop by appending a sanitized warning instead of failing the turn.
2. **Fault-Tolerant `safeSkillSource` & Custom `SkillToolset` Prompt (`skills.go:16-87`, `cmd/kais-tui/root.go:123-126`, `kaiscore/cmd/kais-cli/root.go:183-186`)**:
   - Resolve `userSkills` from `cfg.ConfigDir` (`if cfg.ConfigDir != "" { userSkills = filepath.Join(cfg.ConfigDir, "skills") }`) in both `cmd/kais-tui/root.go` and `kaiscore/cmd/kais-cli/root.go`.
   - Extend `SkillsOptions` additively with `Scrubber *redact.Scrubber`; keep `NewSkillsToolset` and `NewSkillsToolsetWithOptions` signatures intact and add `NewSkillsToolsetWithReport(ctx context.Context, opts SkillsOptions) (*skilltoolset.SkillToolset, []engine.SkillInfo, []string, error)`.
   - `safeSkillSource` implements `google.golang.org/adk/v2/tool/skilltoolset/skill.Source` (`ListFrontmatters`, `ListResources`, `LoadFrontmatter`, `LoadInstructions`, `LoadResource`):
     - Pre-loads and validates user skills from `UserSkillsDir` using Go stdlib kernel-enforced `os.OpenRoot(userSkillsDir)` + per-skill `os.OpenRoot(skillDir)` (plus `os.Lstat` rejecting symlinked skill directories), enforcing `<= 256 KiB` file cap, `skill.ParseBytes` + `skill.Validate`, `fm.Name == dirName`, and raw-byte secret scanning (rejecting any skill where `Scrubber.HasUnredactedSecret(raw)` is true OR `Scrubber.ScrubInlineKV(Scrubber.ScrubText(raw)) != raw`).
     - Any invalid, symlink-escaping, or secret-bearing user skill is skipped with a scrubbed warning naming only the skill directory and reason (zero secret values) returned in `startupWarnings`. Missing or empty `UserSkillsDir` emits zero startup warnings.
     - Precedence: `user > devknowledge (when enabled) > builtin`, sorted deterministically by `Name` in `ListFrontmatters` and `ListSkills()`. Same-named user skills cleanly override built-ins with `SkillInfo.Source = "user (overrides builtin)"` and `Overrides = true`, never raising `skill.ErrDuplicateSkill`.
     - `ListResources` and `LoadResource` enforce `os.OpenRoot` kernel confinement (blocking intermediate directory symlinks like `references -> /etc`), restrict subpaths strictly to `references/` and `assets/` (rejecting `..`, absolute paths, and `scripts/`), cap reads at `<= 256 KiB`, and scrub returned resource bytes via `ScrubText` + `ScrubInlineKV`.
   - Set `skilltoolset.Config.SystemInstruction` explicitly to a custom Kopilot skill policy that omits `bash`/`scripts/`, instructs Kopilot to call `load_skill` only after task/symptom intent is clear (clarifying first when underspecified), and states runbooks execute via declared Kopilot tools.
   - `ModelManager` initializes the shared `*JSONLSessionService` and pre-loads `[]engine.SkillInfo` + `baseStartupWarnings` *before* constructing the initial `Runtime` so `:skills`, `:sessions`, and `ModelManager.StartupWarnings()` work cleanly even when `activeRT == nil` (`ErrMissingAPIKey` degraded startup), and implements `engine.SkillCatalogProvider` + `engine.SessionCatalogProvider` (as does `Runtime`).
3. **Aligned Built-In Skills (`kaiscore/skills/*/SKILL.md`)**:
   - Preserve exact `name:` and `description:` YAML frontmatter (`eval-phase1-embedded-skills`).
   - Update `crashloop-backoff`, `k8s-upgrade-preflight`, `oomkill-triage`, `pending-pvc-scheduling`, and `network-policy-blackhole` with explicit `When to use` / `When NOT to use` sections and exact Kopilot tool citations (`get_resource`, `get_pod_logs(previous=true)`, `list_resources(resource="events", fieldSelector=...)`, `get_workload_perf`, `get_cluster_health(analyzers=[...])`, `run_upgrade_check`, `get_blast_radius`, `get_dataplane_signals`, `get_network_flows`, `propose_resource_patch`, `apply_resource_patch`), removing internal Go/kubectl names (`--previous`, `BlastRadiusGraph`, `pkg/signals`, `Analyzer #13`, `MCPPresetPrometheus`, `MCPPresetHubble`).
4. **Expanded Tool Signals & Canvas Hints (`tools.go`, `health/runner.go`, `signals/logs.go`, `signals/collector.go`, `callbacks.go`)**:
   - `list_resources`: add `FieldSelector string` (`json:"fieldSelector,omitempty"`) passed into `engine.ListOptions.FieldSelector`; record passive chip `:po` / `:<resource>` (`AutoSwitchCanvas: false`).
   - `get_workload_perf`: return all 23 diagnostic fields from `engine.AppPerformanceReport` (scrubbed `Summary`, `LogSamples`, `NetworkSignals`, `DegradedSources`, plus numeric/status metrics `MemoryHeadroomPct`, `RestartVelocityPerHr`, `ExitCodes`, `HPACurrentReplicas`/`HPAMaxReplicas`, `HasPDB`, `PDBDisruptionsAllowed`, `ReadinessFailures`, `LivenessFailures`, `ReadyEndpoints`/`TotalEndpoints`, `IngressBackendsHealthy`, `LatencyP50Ms`/`P95Ms`/`P99Ms`).
   - `get_cluster_health`: expose `(*health.Runner).AnalyzerNames() []string` as the single source of truth for the 17 canonical analyzer names; accept `healthToolArgs{Namespace string, Analyzers []string}`; reject empty/whitespace or unknown analyzer names with a descriptive error listing all 17 canonical names; call `health.Runner.RunAnalyzers(ctx, ns, analyzers...)` when non-empty; tighten description with cost/scope guardrails. Enrich returned payload (shared with `run_upgrade_check`) with `analyzers` (`name`, `status`, `reason`, `findingCount`), `topFindings` (`<= 15`, adding scrubbed `message`, `evidence`, `remediation`), and `incidents` (`<= 10`: `id`, `rootCause`, `severity`, `summary`, `affected`).
   - `get_pod_logs`: add bounded scrubbed `recentLines []string` (`<= 40` trailing non-empty lines, `<= 8 KiB` total, scrubbed via `ScrubText` + `ScrubInlineKV`) alongside `clusters`, `totalLines`, `errorLines`, `errorRatePerMin`, `p50Ms`/`p95Ms`/`p99Ms`; preserve `signals.ExtractLogMetrics` signature and extend `scrubViewSpec` (`callbacks.go:431,534`) to scrub `LogAnomalies.RecentLines` and `BlastRadius.PDBBlockers`.
   - `get_blast_radius`: add bounded scrubbed `affectedResources` (`<= 25` FQN strings) and `pdbBlockerNames` (`<= 10`) alongside existing count fields.
   - `sessionContext.capture(view, autoSwitch bool, chip *engine.ActionChip)`: passive read tools pass `autoSwitch = false` with a deterministic Tier-0 `ActionChip` (e.g. `":health"`, `":perf ..."`, `":flows ..."`, `":logs ..."`, `":topo ..."`, `":<resource>"`); `switch_kube_context`, `propose_resource_patch`, and `apply_resource_patch` pass `autoSwitch = true`.
5. **ADK Compaction & Lazy Bounded `JSONLSessionService` (`runtime.go`, `session_jsonl.go`, `manager.go`)**:
   - Configure `runner.Config.Compaction` with `&compaction.Config{TokenThreshold: 24000, EventRetentionSize: 12, Summarizer: newScrubbingSummarizer(adkModel, cfg.Scrubber)}` where the inner summarizer is created via exact ADK-Go `v2.8.0` API `compaction.NewLLMSummarizer(compaction.LLMSummarizerConfig{Model: adkModel, Timeout: 30 * time.Second})`.
   - `scrubbingSummarizer` implements `compaction.Summarizer` (`SummarizeEvents(ctx, events)`):
     1. Deep-clones input events and scrubs `ev.Author`, `ev.Content` (all part kinds including non-text metadata), and `ev.Actions.Compaction.CompactedContent` via `ScrubText` + `ScrubInlineKV`.
     2. Checks all cloned inspectable strings via `HasUnredactedSecret` *before* calling `inner.SummarizeEvents`; on hit, aborts with a scrubbed error (zero network egress, original history preserved).
     3. Scrubs any error returned by `inner.SummarizeEvents` before returning (ADK `compaction_processor.go:199` logs errors via `log.Printf`).
     4. Scrubs returned `CompactedContent` via `ScrubText` + `ScrubInlineKV`; if `HasUnredactedSecret` still triggers, declines compaction by returning a scrubbed error so ADK preserves the original raw history intact (zero silent data loss).
   - `session_jsonl.go`:
     - Remove eager full-file `rehydrate()` from `NewJSONLSessionService` (`session_jsonl.go:75`).
     - Maintain synchronized `loaded map[string]bool` (protected by `s.mu`) for sessions hydrated into `s.mem`.
     - `Get(ctx, req)`: synchronize lazy single-file hydration of `<app>__<user>__<session>.jsonl` into `s.mem` under lock (preventing duplicate concurrent hydration; returning `session.ErrNotFound` when absent).
     - `Delete(ctx, req)`: remove both in-memory entry (ignoring `ErrNotFound` if unhydrated) and on-disk `.jsonl` file, clearing `s.loaded[key]`.
     - `List(ctx, req)`: merge in-memory (including 0-event) sessions with on-disk `*.jsonl` metadata (parsing filenames via `SplitN(..., "__", 3)` or first-line `Meta` so `__` in session IDs never corrupts) sorted ascending by `(LastUpdateTime, UserID, SessionID)` per ADK `session.Service.List` contract, without hydrating full event slices.
     - `ListSessionInfos(ctx, activeID string) ([]engine.SessionInfo, error)`: returns descending-by-recency `SessionInfo` rows (`ID`, `UpdatedAt`, `EventCount`, rune-truncated scrubbed first-user-message `Preview <= 72 runes`, `Active`), skipping malformed lines/files cleanly.
     - `LoadSessionHistory(ctx, sessionID string, maxMessages int) ([]engine.SessionMessage, error)`: validates `sessionID` via `engine.ValidateSessionID`, calls lazy `Get(ctx, {AppName: "kais", UserID: "sre", SessionID: sessionID})` (returning `nil, nil` on `session.ErrNotFound`), extracts display messages in order (`summary` from `ev.Actions.Compaction.CompactedContent`, `user` from non-empty `part.Text` stripping legacy `"User Query: "` / `"\nWorkspace: "` wrapper when present and skipping `FunctionResponse` / `adk_request_confirmation`, `assistant` merging non-empty non-`Thought` `part.Text` with `"\n\n"` plus deduplicated non-HITL `FunctionCall.Name`s), NEVER resurrects `PendingConfirmation`, re-scrubs every returned string via `ScrubText` + `ScrubInlineKV`, bounds each message to `<= 8 KiB`, and returns the trailing `maxMessages` (default `50` when `<= 0`).
     - `Create(ctx, req)`: validate `req.SessionID` via `engine.ValidateSessionID`, mark `loaded[key] = true`, and prune oldest non-active, non-loaded `.jsonl` files in `s.dir` whenever total files exceed `maxRetainedSessions` (`100`), evicting pruned entries from `s.mem`/`s.loaded`.
     - `scrubEventInPlace` (`session_jsonl.go:214-222`) & `scrubContentInPlace` (`238-260`): scrub `ev.Actions.Compaction.CompactedContent` alongside `ev.Content` and `RequestedToolConfirmations`, and run both `ScrubText` and `ScrubInlineKV` across `Text`, `FunctionCall`, `FunctionResponse`, `ExecutableCode`, `CodeExecutionResult`, and `FileData`.
   - `ModelManager` (`manager.go`): construct one shared `*JSONLSessionService` per `ModelManager` and pass it into `RuntimeConfig.SessionService` (additive optional field on `RuntimeConfig`) so `SwitchKopilot` never re-creates or re-scans the session store.
6. **Anthropic & OpenAI-Compat Adapter Parity (`models.go:232-548`)**:
   - Join multi-part `SystemInstruction` in `systemText` (`models.go:232-243`) with `"\n\n"`.
   - In `anthropicHTTPModel.buildPayload` (`:259-315`) and `openaiCompatHTTPModel.buildPayload` (`:399-471`): ignore any `*genai.Part` with `p.Thought == true`.
   - In `anthropicHTTPModel.buildPayload`: coalesce consecutive messages having the same `"role"` by appending `content` blocks in order.
   - Implement SSE streaming when `stream == true` (preserving `stream == false` JSON mode) on both `anthropicHTTPModel.GenerateContent` and `openaiCompatHTTPModel.GenerateContent`:
     - Set `"stream": true` in JSON payload and `Accept: text/event-stream, application/json`.
     - Branch SSE parsing on `strings.HasPrefix(strings.ToLower(contentType), "text/event-stream")`; otherwise decode the single-JSON response cleanly and yield one `Partial: false, TurnComplete: true` `LLMResponse` (resilient across `application/json` and proxy/mock `text/plain` responses).
     - Otherwise parse SSE lines using a bounded reader (`<= 4 MiB` max line), skipping empty deltas and `choices: []` usage frames, yielding incremental `Partial: true, TurnComplete: false` `LLMResponse`s for text deltas (`text_delta` / `delta.content`) and reasoning/thinking deltas (`thinking_delta` / `delta.reasoning_content` / `delta.reasoning` with `Thought: true`), accumulating parallel multi-index tool call JSON fragments (`partial_json: ""` / `arguments: ""` normalized to `{}`), handling Anthropic `event: error` frames (enabling `FallbackModel` retry if emitted before first chunk), returning an error on unexpected EOF lacking `message_stop` or `[DONE]` + `finish_reason`, mapping `max_tokens`/`length` to `genai.FinishReasonMaxTokens`, and yielding exactly one final aggregated `Partial: false, TurnComplete: true` `LLMResponse` containing all merged `Text` and `FunctionCall` parts.
     - Stop cleanly on `ctx.Done()` without leaking response bodies or goroutines.
7. **Full `SystemInstruction` Egress Audit & `load_skill` Tracking (`callbacks.go:25-251,339-413`, `hitl.go:937`)**:
   - Extend `BeforeModelCallback` and `secretOnlyBeforeModelCallback` to run `scrubContentInPlace` (with `ScrubText` + `ScrubInlineKV` across text and non-text parts) on BOTH `req.Config.SystemInstruction` (if non-nil) AND `req.Contents`, collect inspectable strings across both, and block if `scrubber.HasUnredactedSecret` returns `true` on any surviving string (preserving existing `agent_test.go:1138,1420` scrub-and-allow behavior on redactable tokens).
   - Upgrade `serializeContentsForInspector` to emit structured JSON `{"systemInstruction": ..., "tools": [...sorted tool names...], "contents": [...]}` using `json.NewEncoder` with `SetEscapeHTML(false)` (preserving `eval-phase1-5-agent-tool-surface`), `<GEMINI_THOUGHT_SIGNATURE:N bytes>` masking, and valid-JSON size bounding `<= 128 KiB` (truncating string fields before final marshal so `overlay.go:35` `json.Indent` always pretty-prints cleanly).
   - In `AfterToolCallback` (`:339-413`): when `t.Name() == "load_skill"`, extract non-empty `args["name"]` string and record it into `CallbackGuard.usedSkills` (deduplicated in call order, reset on `ResetTurn()`). Apply identical `UsedSkills` (invoked) + `LoadedSkills` (loaded) population in both `Runtime.Analyze` (`runtime.go:476`) and `Runtime.ConfirmPending` (`hitl.go:937`).

#### C. Orchestrator & TUI Contracts (`kaiscore/pkg/orchestrator/`, `internal/tui/`)

1. **Orchestrator (`orchestrator.go`, `enrich.go`)**:
   - Remove `DecisionRouter.Route`, the `dec.MutationIntent` `CheckMutation` block, and unreferenced `s1Outbound` (`orchestrator.go:1178-1186`) from `handleNaturalLanguage` (`orchestrator.go:1086-1112`).
   - Add explicit `if errors.Is(err, engine.ErrDecisionUnavailable)` handling in `enrich.go` (`EnrichView`, preserving `eval-phase1-5-no-regex-nlp`) and retain `system2ToolNames` including `"apply_resource_patch"` for `EnrichView` (preserving `eval-phase4-3-orchestrator-hitl`).
   - In `handleNaturalLanguage`: **always preserve `deepRes.CapturedView` on the returned `ViewSpec`** (`kais-cli ask` parity) and set `view.AutoSwitchCanvas = autoSwitch` where `autoSwitch = deepRes.AutoSwitchCanvas || deepRes.PendingConfirmation != nil || (deepRes.CapturedView != nil && deepRes.CapturedView.Kind == engine.ViewDiffConfirmation)`. Call `o.syncWorkspaceView(view)` ONLY when `autoSwitch` is `true`; when `false`, leave `o.workspace.ActiveView` and `o.workspace.ActiveResource` unchanged and attach `mergeChips(deepRes.SuggestedChips, view.Chips)` (`<= 4`).
   - In `handleLocalOrCLI` (`orchestrator.go:583-611`): handle offline pre-cluster `:skills` (`SkillCatalogProvider` -> `engine.FormatSkillsView`) and `:sessions`/`:session` (`SessionCatalogProvider.ListSessions(ctx, act.SessionID)` -> `engine.FormatSessionsView`). Also expose `LoadSessionHistory(ctx, sessionID, maxMessages)` and `ListSessions(ctx, activeSessionID)` on `*Orchestrator` (delegating to `sessionCatalog`) so `internal/tui` can hydrate resumed sessions via pure-domain `engine.SessionCatalogProvider` with zero `pkg/agent` imports.
2. **TUI, `cmd/kais-tui` & `kaiscore/cmd/kais-cli` (`internal/tui/model.go`, `commands.go`, `views.go`, `cmd/kais-tui/root.go`, `kaiscore/cmd/kais-cli/root.go`)**:
   - **CLI session resume & listing flags**:
     - `cmd/kais-tui/root.go`: add `--session` (`-s`) flag on `kais` with a Cobra/pflag `SetNormalizeFunc` aliasing `--session-id` and `--session_id` -> `--session`. When non-empty: if `"last"` or `"latest"`, resolve the most recently updated persisted session via `modelMgr.ListSessions(ctx, "")` (falling back cleanly to a fresh session with a startup notice when no persisted sessions exist); otherwise validate via `engine.ValidateSessionID` (failing fast before opening the TUI on invalid/traversal IDs). Load prior scrubbed turns via `modelMgr.LoadSessionHistory(ctx, resolvedID, 50)` and pass `InitialSessionID`, `InitialSessionHistory`, and `InitialSessionResumed` on `tui.Options`. On clean exit after `runFn(model)` returns `nil`, if `sid := model.ResumableSessionID(); sid != ""` (set when >=1 Kopilot turn ran or an existing session was resumed), build the full copy-pasteable command via `engine.FormatSessionResumeCommand` (binary `"kais"`, preserving explicit `--kubeconfig`, `--config`, `-n`, `--readonly`, `--airgapped`, and `--context` whenever passed explicitly or changed via `:ctx` during the run, plus `--session <sid>`) and print `Resume Kopilot session: <cmd>\n` to `cmd.ErrOrStderr()`.
     - `kaiscore/cmd/kais-cli/root.go`: apply the same `--session-id` / `--session_id` -> `--session` flag normalizer on `ask` and `diagnose`; validate `--session` via `engine.ValidateSessionID` (supporting `"last"`/`"latest"` resolution via shared lazy `JSONLSessionService`); add `--session` to `diagnose` (applied when `--deep` is set); when `needDeep` is true (`ask` or `diagnose --deep`) and `act.SessionID == ""`, generate a concrete validated `SessionID` (`cli-<sanitized-ctx>-<rand6>`) before dispatch so the session is persisted under that known ID and reflected on `ViewSpec.SessionID`; after `dispatchWithHITL` succeeds in non-JSON formats (`!isJSON`), print both full copy-pasteable commands via `engine.FormatSessionResumeCommand` (preserving explicit `--kubeconfig`, `--context`, `-n`/`-A`, `--config`, `--readonly`, `--airgapped`, and `--session <sid>`) to `cmd.ErrOrStderr()` (`Resume Kopilot session: kais-cli ... ask --session <sid> "<follow-up>"` and `Open in TUI:            kais ... --session <sid>`), while `--format json` keeps output 100% pure JSON with `"sessionId"` on `ViewSpec`; add offline `kais-cli sessions` subcommand (`allowNoCluster: true`, supporting `--format table|json|md`).
   - Add `new` (aliases: `clear`), `skills`, and `sessions` (alias: `session`) to `commandSpecs` (`commands.go`, `CategoryAIAndPolicy`), rendering `new / clear` in `RenderHelpCommands` (`30 / 34` lines). Keep `HelpSections` (`keymap.go:419-455`) untouched at exact `40/40` lines (`TestRenderHelpOverlayExact40LineCeiling`).
   - Forward `SessionID: m.sessionID` on `engine.Action` inside `dispatchColonCommand` (`model.go:1850-1855`), normalize `:session` -> `:sessions` in `pickerOriginCommand`, and add `"skills"`, `"sessions"`, `"session"` to the `:ns all` switch list in `handleAllNamespaces` (`model.go:2397`).
   - Add `TableSubModeSkillList` (`SKILL`, `SOURCE`, `DESCRIPTION`) and `TableSubModeSessionList` (`ACTIVE`, `SESSION`, `EVENTS`, `UPDATED`, `PREVIEW`) in `views.go:ClassifyDynamicTable`.
   - In `tui.NewModel` (`model.go`): honor additive `InitialSessionID`, `InitialSessionHistory`, and `InitialSessionResumed` on `tui.Options` by setting `m.sessionID`, populating `m.chatEntries` with hydrated `user`, `assistant`, and muted `summary` entries, and appending `── Resumed Kopilot session (<id>) ──` (when `len(history) > 0`) or `── Started Kopilot session (<id>) ──` (when brand new). Track `m.hasSessionActivity` on Kopilot dispatch so `ResumableSessionID()` returns `m.sessionID` only when Kopilot was used.
   - In `model.go:handleCanvasEnter` and `handleLocalWorkspaceCommand`:
     - `TableSubModeSessionList` `Enter` and direct `:session <id>` command guard `m.aiStreaming`, validate `<id>` via `engine.ValidateSessionID`, scrub & invalidate pending confirmations, load scrubbed history via `SessionCatalogProvider.LoadSessionHistory(ctx, id, 50)` in a non-blocking `tea.Cmd`, replace `m.chatEntries` with the hydrated turns + muted divider (`── Resumed Kopilot session (<id>) ──` or `── Started Kopilot session (<id>) ──`), reset `m.chatScrollBack = 0`, switch `m.sessionID = id`, and refresh status (never invoking K8s `describe`).
     - `TableSubModeSkillList` `Enter` displays the selected skill summary in `m.statusMsg` (zero K8s API calls).
   - Add `role: "divider"` to `chatEntry` rendered in muted style (`m.theme.Palette().MutedFg`) in `renderTranscriptLines` (distinct from red `role: "system"` errors).
   - In `rotateSessionID()`: append a muted divider (`── New Kopilot session (<id>) ──`) whenever `len(m.chatEntries) > 0` (covering cluster switch and Kopilot model swap).
   - In `handleLocalWorkspaceCommand`: handle `:new` (guard `m.aiStreaming`, scrub + invalidate pending confirmations, rotate `m.sessionID`, append muted divider) and `:clear` (guard `m.aiStreaming`, scrub + invalidate pending confirmations, clear `m.chatEntries`, reset `m.chatScrollBack = 0`, rotate `m.sessionID`, append muted divider).
   - In `handleAIDone` (`model.go:831-860`), `renderChipsBar` (`2651-2653`), and `handleChip` (`2496-2501`):
     - Call `m.applyView` ONLY when `msg.view != nil && !isNarrativeOnlyAIView(msg.view) && (msg.view.AutoSwitchCanvas || msg.view.Kind == engine.ViewDiffConfirmation || msg.view.PendingConfirmation != nil)`.
     - When keeping the left canvas undisturbed and `len(msg.view.Chips) > 0`: attach `msg.view.Chips` to the `chatEntry`; if `m.currentView != nil`, shallow-clone `m.currentView` and merge `msg.view.Chips` ahead of existing `m.currentView.Chips` while preserving any active `:audit` `:undo` chip first (capped at `<= 4` with hotkeys `"1".."4"`), preserving `m.cursor`, `m.activeFilter`, `m.originCmd`, and `m.viewHistory`; if `m.currentView == nil`, bind `renderChipsBar` and `handleChip(idx)` to the latest Kopilot `chatEntry` carrying non-empty `chips`.

#### D. Contract Transition & Existing Test Compatibility

1. **`DeepAnalysisResult.UsedSkills` & `LoadedSkills`**:
   - Both `Runtime.Analyze` (`runtime.go:476`) and `Runtime.ConfirmPending` (`hitl.go:937`) populate `UsedSkills` with `load_skill` calls invoked during the turn and `LoadedSkills` with all loaded skill names.
   - Update `kaiscore/pkg/agent/agent_test.go:2253,2274,2283,2293` to assert `LoadedSkills` for total loaded skill counts and add targeted assertions verifying `UsedSkills` tracks `load_skill` invocations.
2. **System 1 NL Cleanup (`handleNaturalLanguage` -> `EnrichView`)**:
   - Remove unused `s1Outbound` (`orchestrator.go:1178-1186`) cleanly.
   - Migrate the 4 `kaiscore/pkg/orchestrator/orchestrator_test.go` S1-in-NL tests (`:561-603`, `:630-664`, `:999-1049`, `:2806-2815`) so S1 routing, `ErrDecisionUnavailable`, S1 chips/outbound payload capture, and `system2ToolNames` are verified via `EnrichView`, while adding explicit `handleNaturalLanguage` tests verifying advisory write-verb prompts pass through in `observe` mode and actual mutating tool calls remain blocked by `policyPatchToolset` / `BeforeToolCallback`.
3. **Non-Hijacking `AutoSwitchCanvas` Transition**:
   - Update existing test fixtures that explicitly test AI canvas replacement (`orchestrator_test.go:656,675,1124-1180`, `internal/tui/model_test.go:743-879`) to set `AutoSwitchCanvas: true` on auto-switching test stubs, and add assertions verifying passive reads (`AutoSwitchCanvas: false`) preserve `Workspace.{ActiveView,ActiveResource}` and TUI `currentView` while exposing reachable `[1]` `ActionChip`s.
4. **Prompt Builder Helper (`mcp_test.go:964,1278`)**:
   - Update `kaiscore/pkg/agent/mcp_test.go:964,1278` (or retain a thin test-compatible delegate) when migrating `buildGroundedPrompt` to `InstructionProvider` + `buildUserMessage`.

---

## 4. Policy, Security & Quality Constraints

- **Full Egress Secret Barrier**:
  - `BeforeModelCallback` and `secretOnlyBeforeModelCallback` MUST scrub and check both `req.Config.SystemInstruction` and `req.Contents` via `ScrubText` + `ScrubInlineKV` and `scrubber.HasUnredactedSecret`.
  - `scrubbingSummarizer` MUST enforce `Timeout: 30 * time.Second`, scrub cloned compaction inputs via `ScrubText` + `ScrubInlineKV` with pre-egress `HasUnredactedSecret` blocking before calling the summarizer LLM, scrub any returned error, and decline compaction on post-scrub `HasUnredactedSecret` hits without overwriting raw history; `JSONLSessionService.AppendEvent` MUST scrub `ev.Actions.Compaction.CompactedContent`.
  - `safeSkillSource` MUST enforce kernel-level `os.OpenRoot` confinement (blocking symlinked skill dirs and intermediate directory symlinks across `ListResources`/`LoadResource`), restrict resources to `references/` and `assets/`, enforce `<= 256 KiB` file caps, and skip any user skill failing raw-byte `HasUnredactedSecret` or `ScrubInlineKV`/`ScrubText` checks with scrubbed warnings.
  - Session resumption (`kais --session <id>`, `kais-cli ask`/`diagnose --session <id>`, `:session <id>`, `LoadSessionHistory`) MUST validate every session ID via `engine.ValidateSessionID` (`^[A-Za-z0-9][A-Za-z0-9._:@-]{0,127}$`, forbidding `..`) before touching disk, re-scrub returned history through `ScrubText` + `ScrubInlineKV`, exclude `Part.Thought`, and NEVER resurrect historical `PendingConfirmation` / `adk_request_confirmation` write prompts.
- **Read-Only & HITL Mutation Safety**:
  - Removing S1 `DecisionRouter` gating from `handleNaturalLanguage` MUST NEVER weaken cluster write protection: `observe` remains the default `PolicyMode`, `policyPatchToolset` omits `apply_resource_patch` outside `propose`/`auto-safe`, `BeforeToolCallback` enforces live `PolicyGate.CheckMutation`, and `apply_resource_patch` enforces Server-Side `DryRunAll` + RV pinning + live `CanI` + PDB check + keyboard HITL.
  - Zero `bash`, `sh`, or script-execution tools may ever be advertised or registered.
- **Architectural Firewalls, Evals & Budgets**:
  - Preserve all 3 `.golangci.yml` `depguard` rules and AST `firewall_test.go` checks (zero `pkg/orchestrator <-> pkg/agent` imports, zero `internal/tui -> pkg/agent` imports).
  - Preserve all 47 checks in `evals/run_evals.py` (`ErrDecisionUnavailable` in `enrich.go`, `apply_resource_patch` in `system2ToolNames`, `SetEscapeHTML(false)` in `callbacks.go`, valid YAML frontmatter in all `kaiscore/skills/*/SKILL.md`, zero legacy `"Copilot"` strings in `internal/tui/`, zero workstation home-path leaks or deprecated model slugs in `docs/`).
  - Maintain `CGO_ENABLED=0`, `bin/kais-cli < 35 MiB`, `TestRenderHelpOverlayExact40LineCeiling` (`40/40`), `RenderHelpCommands(theme, 40, 34)` (`<= 34` lines), `go test -race`, and zero `TODO:`/`FIXME:` stubs.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (Round 2, `0` confirmed Blockers, `9` confirmed Importants mapped for Stage 2b Plan `Validation Carry-Over` per `docs/REVIEW.md`)
- **Sign-off**: [x] Tech Lead / Architect approval by @cc4i (2026-12-07)
- **Ready for Stage 2b (Plan)**: [`docs/plans/2026-12-07-kopilot-conversation-skills-tools-overhaul-plan.md`](../plans/2026-12-07-kopilot-conversation-skills-tools-overhaul-plan.md)

### Confirmed Importants Carry-Over (Stage 2b Plan Red -> Green Tests)

| ID | Carry-Over Requirement | Proposed Test Name |
| :--- | :--- | :--- |
| `I-1` | Latch `autoSwitch = true` across intra-turn tool calls and preserve `!changed` guard (`ActiveResource == nil` after context switch) | `TestNaturalLanguageContextSwitchLatchesAutoSwitchAndPreservesNilActiveResource` |
| `I-2` | Stop nil-canvas `activeChips()` scan at `role == "divider"` and forward `SessionID` in `handleRefresh`/`dispatchTier0` | `TestTUIActiveChipsStopAtSessionDividerAndSessionsRefreshForwardsSessionID` |
| `I-3` | Invalidate backend pending HITL confirmations across `:new`, `:clear`, and `:sessions` switch via optional `*Orchestrator` interface | `TestTUISessionSwitchAndClearInvalidateBackendPendingConfirmation` |
| `I-4` | `safeSkillSource` uses `baseRoot.Lstat` + `baseRoot.OpenRoot` with `defer root.Close()`, blocks intermediate symlinks & `scripts/`/`..`, caps `<= 256 KiB`, scrubs resources | `TestSafeSkillSourceRootConfinementNoFDLeakAndResourceScrub` |
| `I-5` | Lazy `JSONLSessionService` concurrent `Get` `-race`, unhydrated `Delete`, ascending `List` order with `__` IDs, `CompactedContent` round-trip, `>100` pruning | `TestJSONLSessionServiceLazyHydrationCompactionRoundTripAndPruningRace` |
| `I-6` | Anthropic & OpenAI-compat SSE streaming deltas, parallel multi-index tool-call fragments (`""` -> `{}`), `event: error` retry, unexpected EOF, `FinishReasonMaxTokens`, `ctx.Done()`, JSON fallback, thought omission, role coalescing | `TestAnthropicAndOpenAICompatSSEStreamingEdgeCasesAndFallback` |
| `I-7` | Zero false-positive `<REDACTED>` markers on default `InstructionProvider` + skills; `SystemInstruction` scrub/block in both callbacks; valid `<= 128 KiB` `Ctrl-V` JSON | `TestBeforeModelSystemInstructionZeroFalsePositivesAndBoundedInspectorJSON` |
| `I-8` | `scrubbingSummarizer` (`Timeout: 30s`) pre-egress `HasUnredactedSecret` block, error scrub, and post-scrub zero-loss compaction decline | `TestScrubbingSummarizerPreEgressBlockErrorScrubAndZeroLossDecline` |
| `I-9` | `ModelManager` pre-loads `[]SkillInfo`, shared lazy `JSONLSessionService`, and scrubbed skill `StartupWarnings()` before initial `Runtime` for degraded `ErrMissingAPIKey` startup | `TestModelManagerDegradedStartupSurfacesSkillsSessionsAndSkillWarnings` |
| `I-10` | `kais --session <id>` (`-s`, `--session-id`, `--session_id`, `--session last`), `ValidateSessionID` traversal rejection, `LoadSessionHistory` scrubbed hydration (zero thought or HITL resurrection), `:session <id>` / `:sessions` `Enter` hydration, `kais-cli sessions`, and full shell-quoted exit resume commands on both `kais` and `kais-cli` (`ask`, `diagnose --deep`, pure JSON preserved for `--format json`) | `TestSessionResumeCLIAndTUIScrubbedHydrationTraversalRejectionAndFullExitCmd` |
