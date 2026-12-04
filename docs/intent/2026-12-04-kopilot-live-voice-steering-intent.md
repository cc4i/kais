---
slug: kopilot-live-voice-steering
kind: intent
status: proposed
---

# Intent: Kopilot Live Voice Steering & Async Text-Subagent Delegation (Milestone 008)

**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Proposed (Backlog — No Action)  
**Target Milestone**: v0.2-generative-tui-and-sre (`008` — Kopilot Voice Steering Layer & Multi-Model Live Audio)

---

## 1. Problem Statement

Operator interaction with Kopilot in `cmd/kais-tui` is currently text-only (`FocusChat` textarea composer and `:` Tier-0 commands), forcing engineers to rely on external OS dictation when hands-free input is needed:

- **Current State**: Voice input is unsupported natively in `kais`. Text turns route through `Orchestrator` -> System 1 (`gemini-decision-1`) -> System 2 (`ADK-Go v2` over Gemini, Anthropic, or OpenAI-compatible/Ollama).
- **User Pain / Friction**: During active incident triage, typing slows context switching while reading live logs, metrics, and topology panels. External OS dictation lacks cluster context biasing (namespaces, pod names, CRDs), offers zero barge-in interruption, and provides no spoken feedback or asynchronous progress narration while multi-step SRE diagnostics execute.
- **Architectural Risk of Naive Voice Coupling**: Replacing the text runtime with a single voice-only model would break multi-provider text support (Claude, Ollama, `--airgapped`), violate `kais-cli`'s `CGO_ENABLED=0` static build (`<= 35 MB`) and 3-rule `depguard` firewall, inflate continuous audio-token cost with raw pod logs/YAML, and introduce accidental write hazards if cluster mutations could be confirmed by voice.
- **Impact & Urgency**: Backlog capability enabling sub-second hands-free steering in Kopilot while preserving the existing text engine, static packaging, and HITL safety guarantees.

---

## 2. Proposed Outcome

- **Direct Speech-to-Speech Steering Layer (`gemini-4-live` First, Multi-Model Next)**:
  - Use AI Studio `gemini-4-live` (`GEMINI_API_KEY`) as a native Speech-to-Speech multimodal steering brain (`16 kHz` mono PCM audio in -> reasoning & tool calling -> `24 kHz` mono PCM audio out, plus side-channel input/output transcripts rendered in the Kopilot drawer)—eliminating separate STT and TTS pipeline hops.
  - Define a provider-neutral live voice contract (`engine.VoiceSession`, `engine.VoiceProvider`, `engine.VoiceEvent`, `engine.VoiceProfile`) in `kaiscore/pkg/engine/voice.go`.
  - Implement `kaiscore/pkg/agent/voice/gemini_live.go` directly over `google.golang.org/genai` (`client.Live.Connect`) rather than `google.golang.org/adk/v2` `Runner.RunLive` (verified in `v2.8.0` and `v2.9.0`: `RunLive` type-asserts `*genai.Client` locking out non-Gemini voice models, omits `ThinkingConfig`, `ContextWindowCompression`, `ExplicitVADSignal`, and `SendContextUpdate`, and writes raw `log.Printf` directly to `stderr`, corrupting Bubble Tea frames). Upgrading `adk/v2` to `v2.9.0` remains an independent optional improvement for the text/subagent path (`ContextCacheRequestProcessor`).
  - Isolate live voice adapters under `kaiscore/pkg/agent/voice/` so subsequent phases can add `openai_realtime.go`, `nova_sonic.go`, or local live voice models behind `engine.VoiceSession` without modifying `pkg/orchestrator` or `internal/tui`.

- **Unchanged Text Path & Async Delegation (`VoiceController`)**:
  - Preserve the existing text pipeline (`Orchestrator` -> System 1 `gemini-decision-1` -> System 2 `ADK-Go v2` + MCP + `SKILL.md` + `SafeProjection` + `Ctrl-V` + `JSONLSessionService`) unchanged.
  - Add `kaiscore/pkg/orchestrator/voice.go` (`VoiceController`) under `Orchestrator`, keeping single-writer ownership of `WorkspaceState` and `PolicyGate`, pushing manual `k9s` navigation (`:ns`, `:po`, `:ctx`, selected resource) to the live session via `SendContextUpdate`, and routing three execution branches:
    - **Branch A (Direct Talk & Barge-In)**: Conversational SRE Q&A, clarifications, and mid-sentence interruptions (`ServerContent.Interrupted` triggering immediate `FlushPlayback()`) handled directly by `gemini-4-live` (`< 500 ms`).
    - **Branch B (Fast Steering Tools)**: Bounded, read-only, low-latency tools registered on `gemini-4-live` (`navigate_view`, `quick_lookup` capped at `<= 20` items, `get_health_summary`) updating Bubble Tea `ViewSpec` screens directly.
    - **Branch C (Async Heavy Task Delegation)**: Asynchronous `NON_BLOCKING` `delegate_sre_task(goal, scope)` (paired with `cancel_sre_task`) dispatches into the existing System 2 `Orchestrator.Dispatch` pipeline, streams full `ViewSpec` tables/graphs/logs/diffs to the TUI, and returns a scrubbed 2-sentence spoken brief back to `gemini-4-live` while keeping the voice loop unblocked for concurrent steering.

- **3-Layer Heavy-Task Classification**:
  - **Layer 1 (Structural Capability Boundary)**: Heavy capabilities (`get_pod_logs`, `get_workload_perf`, `get_blast_radius`, `run_upgrade_check`, Prometheus/Loki/ArgoCD/PagerDuty/Developer Knowledge MCP connectors, `SKILL.md` playbooks, `google_search`, `propose_resource_patch`, `apply_resource_patch`) live exclusively on System 2 behind `delegate_sre_task`, forcing delegation whenever those capabilities are needed.
  - **Layer 2 (Model Steering Contract)**: Run `gemini-4-live` with `thinking_level: LOW` (or `MINIMAL`) and an explicit system contract instructing it to answer concepts, UI navigation, and single lookups directly while delegating RCA, multi-resource correlation, logs, metrics, MCP queries, upgrades, and patches on turn 1 with brief spoken progress feedback.
  - **Layer 3 (Deterministic Runtime Guardrails in `VoiceController`)**: Enforce `maxDirectTools = 2` per user turn and a `~2 KB` scrubbed direct-response budget (returning an escalation hint on overflow), honor explicit spoken delegation cues, and optionally consult System 1 `DecisionRouter` (`EscalateThreshold: 0.60`) on ambiguous delegations.

- **Full-Duplex Audio Layer (`internal/audio/`)**:
  - Define an `AudioDuplex` interface (`Read16kPCM`, `Write24kPCM`, instant `FlushPlayback`) inside `internal/audio/`, linked strictly by `cmd/kais-tui` (zero audio code or deps in `kaiscore` or `kais-cli`).
  - Pure-TUI default backend (`CGO_ENABLED=0`): macOS `kAudioUnitSubType_VoiceProcessingIO` via `ebitengine/purego` (hardware Apple AEC/AGC/NS, `< 20 ms` latency) and Linux `ebitengine/oto/v3` (`purego`) + PipeWire/Pulse (`pw-record`/`parec`).
  - Optional localhost browser `AudioWorklet` bridge (`:voice bridge`) over WebSocket for remote SSH bastions (`ssh -L`) and cross-platform WebRTC echo cancellation.

- **TUI & Configuration (`kais.yaml`)**:
  - Extend `kais.yaml` (`kaiscore/pkg/config/config.go`) with `ai.voiceProfile` and `ai.voice` (`audioBackend`, `thinkingLevel`, `voiceName`, `bargeIn`, `allowVoiceConfirm: false`) plus voice profiles (`provider: gemini-live`, `model: gemini-4-live`, `apiKeyEnv: GEMINI_API_KEY`).
  - Add TUI controls (`Alt+V` mic toggle, `:voice on|off|bridge|status`), a live voice/delegation status pill in the Kopilot drawer, and inline display of live input/output voice transcripts in Kopilot chat history.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs and platform engineers operating clusters via `cmd/kais-tui` during incident response and hands-free cluster inspection.
- **Affected Systems / Services**: `kaiscore/pkg/engine/voice.go`, `kaiscore/pkg/config/config.go` (plus loader & schema), `kaiscore/pkg/agent/voice/`, `kaiscore/pkg/orchestrator/voice.go`, `internal/audio/`, `internal/tui/`, `cmd/kais-tui/`, and `docs/FEATURE-MAP.md`.
- **Third-Party Dependencies**: Google AI Studio Gemini Live API (`gemini-4-live` via `google.golang.org/genai`), future live voice providers (OpenAI Realtime, Amazon Nova Sonic, local voice engines), `ebitengine/purego`, `ebitengine/oto/v3`, Linux PipeWire/Pulse capture CLI (`pw-record`/`parec`), and optional browser `AudioWorklet` bridge.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - `allowVoiceConfirm` is hard-locked `false`: cluster mutations via `apply_resource_patch` (`propose` mode) always require physical keyboard confirmation (`Y`/`N`) in `DiffConfirmationView`, never voice approval.
  - All direct voice tool results and delegated System 2 outputs pass through `SafeProjection` and `redact.Scrubber` before reaching `SendToolResult`, with outbound payloads captured for `Ctrl-V` inspection.
  - Seeding Live sessions from prior text history in `JSONLSessionService` must strip `ThoughtSignature` parts and audio blobs before `SendClientContent` to prevent WebSocket `1007` disconnects.
  - `--airgapped` blocks cloud voice profiles (`provider: gemini-live`) without impairing local Ollama text mode; `--readonly` enforces `observe` mode.
- **Architectural & Build Firewalls**:
  - Preserve all `.golangci.yml` `depguard` rules (`kaiscore_isolation`, `k8s_boundary`, `adk_genai_encapsulation`, `tui_boundary`, `cmd_boundary`)—only `kaiscore/pkg/agent/**` may import `google.golang.org/genai`.
  - `kaiscore/` and `kais-cli` remain strictly `CGO_ENABLED=0`, audio-free, and within the `35 MB` binary budget; `internal/audio` links only into `cmd/kais-tui` with `CGO_ENABLED=0`.
- **Performance & Cost Control**:
  - Handle WebSocket `GoAway`, `SessionResumption`, and `ContextWindowCompression` cleanly so long sessions survive disconnects without silent stalls.
  - Keep raw pod logs and large YAML manifests out of the live audio session (render on TUI canvas; return concise summaries only) to minimize latency and audio-token cost.
- **Out of Scope**:
  - Implementing non-Gemini live voice adapters (`openai-realtime`, `nova-sonic`, local live voice models — deferred to the follow-up multi-model phase once `engine.VoiceSession` is validated).
  - Standalone Push-to-Talk STT-only dictation mode without live voice steering.
  - Camera or screen-frame `proactive_video` streaming.
  - Voice-approved cluster write execution (`allowVoiceConfirm: true`).
  - External Python/Node.js voice sidecars or daemons (LiveKit Agents, Pipecat) that break `kais`'s single Go binary model.

---

## 5. Open Questions & Assumptions

1. Confirm the default TUI voice toggle keybinding (`Alt+V` vs `Ctrl-R`) across macOS terminals, tmux, and SSH (`internal/tui/keymap.go`).
2. Decide Phase 1 `AudioDuplex` delivery scope: ship native macOS `VoiceProcessingIO` (`purego`) + Linux `oto/v3`/PipeWire first and defer `:voice bridge` to a sub-phase, or ship both together for remote SSH bastion workflows.
3. Confirm default `ai.voice` parameters (`thinkingLevel: low`, preset `voiceName`, idle silence/session timeout, and `SessionResumption` TTL) to prevent runaway audio-token billing on idle sessions.
4. Decide whether to bump `google.golang.org/adk/v2` (`v2.8.0` -> `v2.9.0`) and `google.golang.org/genai` (`v1.79.1` -> `v1.80.0`) before Stage 2 so the delegated text subagent benefits from `ContextCacheRequestProcessor`.
5. Confirm whether connecting `:voice` should seed recent scrubbed text turns from `JSONLSessionService` automatically or inject only a compact `WorkspaceState` context summary.

---

## 6. Approval & Handover

- **Product Owner Review**: [ ] Proposed (Backlog — awaiting prioritization by @cc4i)
- **Ready for Stage 2 (Design)**: `docs/specs/YYYY-MM-DD-kopilot-live-voice-steering-design.md`
