---
slug: kopilot-conversation-skills-tools-overhaul
kind: intent
status: accepted
---

# Intent: Kopilot Conversational Precision, Extensible Skills, Tools & Multi-Provider Overhaul (Milestone 014)

**Author**: @cc4i  
**Date**: 2026-12-07  
**Status**: Accepted (2026-12-07)  
**Target Milestone**: v0.2 / Milestone 014 (Kopilot Conversation, Skills, Tools & Provider Overhaul)

---

## 1. Problem Statement

Kopilot is intended to act as an intelligent SRE, Kubernetes, and cloud technologies assistant whose capabilities extend cleanly through `SKILL.md` runbooks and structured tools. Today, conversational turns frequently misread user intent, over-trigger heavy cluster scans, surface broken runbooks and truncated tool signals, and desynchronize conversation state from the TUI.

- **Current State**:
  - **False-triggering heavy scans & canvas hijacking**: Open-ended conversational prompts such as `"can you help me do troubleshooting"` immediately invoke `get_cluster_health` (17 analyzers + full `BlastRadiusGraph` across all namespaces) and overwrite the left TUI canvas with `Cluster Health Report`.
  - **Rigid prompt & history wrapping**: `baseAgentInstruction` in `kaiscore/pkg/agent/runtime.go` creates a false binary between general Q&A and immediate cluster tool execution with zero clarification or off-topic steering rules. `buildGroundedPrompt` wraps every user utterance as a one-shot `User Query: ... / Workspace: ...` command while dropping `Workspace.ActiveResource`, `ActiveView`, and `ServerVersion`.
  - **Leaked ADK skill prompt & drifted built-in skills**: Leaving `skilltoolset.Config.SystemInstruction` empty injects ADK-Go v2's default prompt advertising non-existent `bash`/`scripts/` execution and commanding full multi-step completion before replying. Four of five built-in SRE skills (`crashloop-backoff`, `k8s-upgrade-preflight`, `oomkill-triage`, `pending-pvc-scheduling`) reference internal Go/kubectl symbols (`k8s_upgrade_readiness`, `pod_crash_oom`, `pkg/signals`, `node_conditions`, `--previous`) instead of actual Kopilot tools.
  - **Fragile user skill extensibility & inaccurate `UsedSkills`**: `UserSkillsDir` is derived from `cfg.SourceFile` instead of `cfg.ConfigDir` (skipping `~/.config/kais/skills/` when `kais.yaml` is absent). One malformed frontmatter or same-named override in `~/.config/kais/skills/` causes `ListFrontmatters` / `ErrDuplicateSkill` to fail every Kopilot turn at runtime. `DeepAnalysisResult.UsedSkills` unconditionally copies all loaded skill names instead of tracking actual `load_skill` invocations.
  - **Truncated tool signals**: `get_workload_perf` drops `MemoryHeadroomPct`, `RestartVelocityPerHr`, `ExitCodes`, `ReadinessFailures`, `LivenessFailures`, `ReadyEndpoints`/`TotalEndpoints`, `PDBDisruptionsAllowed`, and `DegradedSources` from its tool return; `get_cluster_health` omits analyzer filtering (`RunAnalyzers`), finding `Message`/`Evidence`/`Remediation`, and correlated `Incidents`; `list_resources` omits `fieldSelector`; `get_pod_logs` omits scrubbed recent tail lines.
  - **Unbounded session state & split-brain UX**: `runner.Config.Compaction` is `nil`, `JSONLSessionService` eagerly hydrates every `.jsonl` file into RAM on startup and model switches, TUI `rotateSessionID()` resets backend context without clearing or marking `m.chatEntries`, `:new`/`:clear`, `:skills`, and `:sessions` commands are absent, and multi-step `narrative` chunks concatenate without a newline separator.
  - **Half-wired System 1, multi-provider adapter gaps & partial egress audit**: `handleNaturalLanguage` calls `DecisionRouter.Route` with no `CandidateChips`, discards routing outputs, passes a stale `system2ToolNames` list, and hard-blocks advisory prompts containing write verbs when in `observe` mode. `anthropicHTTPModel` and `openaiCompatHTTPModel` serialize `p.Thought` parts as assistant text, ignore `stream bool`, and `anthropicHTTPModel` fails to coalesce consecutive same-role messages. `BeforeModelCallback` and the `Ctrl-V` inspector scan only `req.Contents`, missing `req.Config.SystemInstruction` (including user-supplied `SKILL.md` metadata).
- **User Pain / Friction**: Operators opening a troubleshooting chat or asking conceptual questions experience unexpected latency, intrusive cluster-wide RBAC/API scans, stolen TUI views, incomplete diagnostic context, fragile custom skill loading, and degraded multi-turn continuity across providers.
- **Impact & Urgency**: Resolving these flaws across all four phases is essential for Kopilot to behave reliably as a conversational SRE/Kubernetes/Cloud assistant across Gemini, Anthropic, and local Ollama/vLLM deployments.

---

## 2. Proposed Outcome

### Phase 1: Conversation Intelligence, Prompt Architecture & Intent Precision
- **SRE/Kubernetes/Cloud-first conversational boundary**: Handle greetings, troubleshooting scoping, and adjacent engineering naturally with zero cluster calls; politely steer unrelated off-topic conversations back toward SRE, Kubernetes, and cloud technologies within safety boundaries.
- **Dynamic `InstructionProvider` & natural turn history**: Move live `WorkspaceState` (`ClusterContext`, `Namespace`, `PolicyMode`, `ServerVersion`, `ActiveView`, and `ActiveResource` when selected) into ADK `InstructionProvider` so every turn sees live workspace context without polluting historical `RoleUser` turns (`Turn0*` JSON remains strictly for explicit `diagnose --deep`).
- **4-mode intent & tool-budget policy**:
  1. *Clarify before scanning* on open-ended or underspecified requests (`"can you help me do troubleshooting"`): ask 1–3 concise scoping questions (referencing `ActiveResource` when highlighted) with zero speculative cluster scans.
  2. *Targeted live inspection* when a workload, namespace, or symptom is specified: start with the narrowest scoped read-only tool.
  3. *Cluster-wide audits* (`get_cluster_health`, `run_upgrade_check`): run only when explicitly requested or after the user confirms.
  4. *Conceptual & docs Q&A*: answer directly or via `devknowledge_*` / `google_search` with zero cluster calls.
- **Custom `SkillToolset` system instruction**: Override `skilltoolset.Config.SystemInstruction` to remove `bash`/`scripts/` references and instruct Kopilot to invoke `load_skill` only after symptom/task intent is clear (clarifying first when ambiguous).
- **Scoped health tool & multi-step text formatting**: Tighten `get_cluster_health` description with cost/scope guardrails, expose optional `analyzers []string` backed by `health.Runner.RunAnalyzers`, and join multi-step `narrative` segments with `\n\n` in `Runtime.Analyze`.

### Phase 2: Extensible Skills & Complete Tool Signals
- **Align built-in SRE skills**: Update `crashloop-backoff`, `k8s-upgrade-preflight`, `oomkill-triage`, and `pending-pvc-scheduling` `SKILL.md` runbooks to cite exact Kopilot tool names/parameters and explicit `"When to use"` / `"When NOT to use"` triggers.
- **Fault-tolerant `~/.config/kais/skills/` extensibility**: Resolve `UserSkillsDir` from `cfg.ConfigDir`, wrap skill loading in a `safeSkillSource` that pre-validates YAML frontmatter at startup, allows user skills to override same-named built-in skills cleanly, skips invalid skills with scrubbed `startupWarnings` instead of crashing runtime turns, and scans skill instructions/frontmatter for secrets.
- **Accurate skill telemetry**: Track actual `load_skill` tool invocations per turn while preserving compatibility for callers inspecting loaded vs invoked skills.
- **Complete diagnostic tool payloads**: Expose `fieldSelector` on `list_resources` (and/or dedicated `get_events`), return full `AppPerformanceReport` signals from `get_workload_perf`, include finding `message`/`evidence`/`remediation` plus correlated `incidents` in `get_cluster_health`, and return bounded scrubbed `recentLines` in `get_pod_logs`.

### Phase 3: Non-Hijacking Canvas, ADK Compaction & Session UX
- **Non-hijacking left canvas policy**: Keep the left TUI canvas undisturbed during conversational troubleshooting; auto-switch only on `switch_kube_context`, patch diff/HITL confirmation (`propose_resource_patch` / `apply_resource_patch`), or explicit view-navigation requests, while exposing other tool-produced `ViewSpec` outputs via `[1]` `ActionChip`s.
- **ADK compaction & lazy JSONL sessions**: Enable ADK-Go v2 tail-retention `runner.Config.Compaction` and convert `JSONLSessionService` to lazy per-session hydration on `Get()`, lightweight index scanning on `List()`, and bounded session retention.
- **Synchronized TUI session UX & resume-after-quit**: Insert a clear transcript divider (`── New Kopilot session (<id>) ──`) whenever `rotateSessionID()` fires (cluster or Kopilot model switch); add `:new`/`:clear`, `:skills`, and `:sessions`/`:session <id>` commands to the TUI command palette; add `kais --session <id>` (aliases `--session-id`, `--session_id`, `-s`, plus `--session last`), `kais-cli diagnose --deep --session <id>`, and offline `kais-cli sessions` with scrubbed transcript rehydration; and print the full copy-pasteable resume command (preserving active cluster/namespace/config/policy flags) on exit from both `kais` and `kais-cli` (`ask`, `diagnose --deep`) whenever a Kopilot session was active.

### Phase 4: System 1 NL Cleanup, Multi-Provider Parity & Full Egress Audit
- **System 1 NL routing cleanup**: Remove dead/false-blocking System 1 `DecisionRouter` gating from `handleNaturalLanguage` so advisory questions mentioning write verbs in `observe` mode are never blocked before System 2 can respond (preserving System 1 for non-blocking `EnrichView` triage and properly wired chip workflows, with live `policyPatchToolset` + `BeforeToolCallback` enforcing all cluster write boundaries).
- **Anthropic & OpenAI-compat adapter parity**: Exclude `p.Thought == true` parts when building provider payloads, coalesce consecutive same-role messages in `anthropicHTTPModel` to prevent HTTP 400 errors after cancelled/failed turns, and implement SSE streaming (`stream == true`) for both adapters.
- **Full `SystemInstruction` egress & `Ctrl-V` audit**: Extend `BeforeModelCallback` secret verification (`HasUnredactedSecret`) and `Ctrl-V` Payload Inspector capture to cover redacted `req.Config.SystemInstruction` (including user `SKILL.md` content) and declared tool summaries alongside `req.Contents`.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, platform engineers, and cloud operators using `kais` TUI (`Kopilot`) and `kais-cli ask` / `kais-cli diagnose --deep` across Gemini, Anthropic, and airgapped/local OpenAI-compatible (Ollama/vLLM) models.
- **Affected Systems / Services**:
  - `kaiscore/pkg/agent/` (`runtime.go`, `skills.go`, `tools.go`, `callbacks.go`, `models.go`, `session_jsonl.go`, `hitl.go`, `decision.go`)
  - `kaiscore/skills/` (`crashloop-backoff`, `k8s-upgrade-preflight`, `oomkill-triage`, `pending-pvc-scheduling`, `network-policy-blackhole`)
  - `kaiscore/pkg/orchestrator/` (`orchestrator.go`, `enrich.go`)
  - `kaiscore/pkg/engine/` (`contracts.go`, `views.go`)
  - `internal/tui/` (`model.go`, `commands.go`, `overlay.go`, `views.go`)
  - `cmd/kais-tui/` and `kaiscore/cmd/kais-cli/` (`root.go`)
  - `docs/FEATURE-MAP.md` and `docs/plans/00-ROADMAP.md`
- **Third-Party Dependencies**: ADK-Go v2 (`google.golang.org/adk/v2`, including `skilltoolset`, `runner.Config.Compaction`, `InstructionProvider`), `google.golang.org/genai`, and upstream Anthropic/OpenAI-compatible SSE endpoints.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Preserve `observe` (read-only) default policy mode, local-only kubeconfig allowlist, unconditional read-only MCP enforcement (`mcp_filter.go`), keyboard-only HITL confirmation (`apply_resource_patch`), `SafeProjection` scrubbing, and `--airgapped` isolation.
  - Extend `BeforeModelCallback` egress secret scanning to cover `req.Config.SystemInstruction` so custom `SKILL.md` files cannot leak credentials.
  - Zero shell/bash execution tools may be exposed to Kopilot.
- **Architectural Firewalls & Quality**:
  - Preserve all `.golangci.yml` `depguard` boundaries (`kaiscore` zero TUI imports; `k8s.io/*` isolated in `pkg/k8s` & `pkg/remote`; `adk/v2` & `genai` encapsulated inside `kaiscore/pkg/agent/**`).
  - Zero regex/keyword NLP fallbacks (`DeterministicRoute` stays deleted).
  - Maintain `CGO_ENABLED=0`, `bin/kais-cli < 35 MB`, `go test -race`, and `>= 80%` coverage across core packages.
- **Backward Compatibility**:
  - Preserve existing public Go contracts (`orchestrator.Dependencies`, `engine.Action`, `NewSkillsToolset`, CLI flags, `kais.yaml` schema) or evolve them strictly additively.
- **Out of Scope**:
  - Adding `skills.dirs[]` multi-directory arrays to `kais.yaml` (single `cfg.ConfigDir/skills` user directory only in this milestone).
  - Remote skill registry downloads or `curl`/`bash` tool execution.
  - SQLite session storage (local JSONL under `XDG_STATE_HOME/kais/sessions/` only).
  - Milestone 008 Live Voice Steering (`internal/audio/`).

---

## 5. Resolved Decisions

Confirmed with `@cc4i` on `2026-12-07`:

1. **General Conversation Domain Boundary**: **SRE / Kubernetes / Cloud-first** — handle greetings, clarification/scoping, and adjacent engineering questions naturally with zero cluster calls, and gently steer unrelated off-topic conversations back to SRE, Kubernetes, and cloud technologies.
2. **TUI Left Canvas Behavior During Chat**: **Non-hijacking by default** — keep the left canvas undisturbed during chat; auto-switch only on `switch_kube_context`, patch diff/HITL confirmation, or explicit view-navigation requests, and expose other tool-produced diagnostic views via `[1]` `ActionChip`s.
3. **Delivery Scope**: **All 4 Phases** — execute prompt/intent precision, skills & tool signal repairs, ADK compaction / lazy sessions / canvas policy / TUI session commands, System 1 NL cleanup, Anthropic & OpenAI-compat SSE streaming & thought filtering, and `SystemInstruction` `Ctrl-V`/secret scanning.
4. **Custom Skills Extensibility**: **Fault-tolerant `~/.config/kais/skills/` with built-in overrides** — load user skills from `cfg.ConfigDir/skills`, allow overriding same-named built-in runbooks, skip invalid files with scrubbed `startupWarnings` without breaking turns, and scan skill instructions for secrets.
5. **Persistent Session Resume After Quit**: **Opt-in explicit resume via CLI & TUI with full exit resume command** — Kopilot sessions remain persisted as redacted JSONL under `$XDG_STATE_HOME/kais/sessions/`; default `kais` launches keep fresh per-run session IDs (zero accidental stale replay), while `kais --session <id>` (aliases `--session-id` / `--session_id` / `-s`, plus `--session last`), `:sessions` `Enter` / `:session <id>`, `kais-cli sessions`, and `kais-cli ask`/`diagnose --deep --session <id>` allow returning to any persisted session with scrubbed transcript rehydration and zero resurrected pending confirmations; exiting `kais` or `kais-cli` (`ask` / `diagnose --deep`) prints the full copy-pasteable resume command (preserving invocation flags) to `stderr` whenever a session was used (`--format json` exposes `sessionId` cleanly in JSON without polluting `stderr`).

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted by @cc4i on 2026-12-07
- **Ready for Stage 2 (Design)**: [`docs/specs/2026-12-07-kopilot-conversation-skills-tools-overhaul-design.md`](../specs/2026-12-07-kopilot-conversation-skills-tools-overhaul-design.md)
