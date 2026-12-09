# Master Product Roadmap (`docs/plans/00-ROADMAP.md`)

Project: **kais** (`github.com/cc4i/kais` / `github.com/cc4i/kais/kaiscore`)  
Authoritative Architecture Reference: [`docs/references/kais_master_design_plan.md`](../references/kais_master_design_plan.md)  
Interactive UI Prototype: [`docs/references/kais_tui_mockup.html`](../references/kais_tui_mockup.html)  
Generated Artifact Index: [`docs/INDEX.md`](../INDEX.md)  
Active Release: **v0.2-generative-tui-and-sre (Phase 2–5 Generative Bubble Tea TUI, SRE Cockpits, HITL & Private Remote)**

---

## ✅ Completed Release: v0.1-foundation (Phase 0–1.5)

| Milestone | Phase Mapping | Linked Intent | Linked Spec | Linked Plan | Status | Shipped Commit | Owner |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **001: `kaiscore` Workspace, 3-Rule Firewall, `ViewSpec` Types & S1/S2 Config Foundation** | Phase 0 (Wk 1–2) | [`2026-11-30-phase0-kaiscore-foundation-intent.md`](../intent/2026-11-30-phase0-kaiscore-foundation-intent.md) | [`2026-11-30-phase0-kaiscore-foundation-design.md`](../specs/2026-11-30-phase0-kaiscore-foundation-design.md) | [`2026-11-30-phase0-kaiscore-foundation-phase-1.md`](../plans/2026-11-30-phase0-kaiscore-foundation-phase-1.md) | COMPLETED | `78657f2` | @cc4i |
| **002: `ClusterReader`, `pkg/signals` (K8s-Native Deep Perf), `SafeProjection`, 13 Analyzers, `BlastRadiusGraph`, Centralized `pkg/orchestrator` + `gemini-decision-1` S1 + `ADK-Go v2` S2 (`gemini-4-neon`/`gemini-4-hydrogen`/`claude-opus-5-5` + `SKILL.md`) & `kais-cli`** | Phase 1 (Wk 3–6) | [`2026-12-01-phase1-kaiscore-engine-cli-intent.md`](../intent/2026-12-01-phase1-kaiscore-engine-cli-intent.md) | [`2026-12-01-phase1-kaiscore-engine-cli-design.md`](../specs/2026-12-01-phase1-kaiscore-engine-cli-design.md) | [`2026-12-01-phase1-kaiscore-engine-cli-phase-1.md`](../plans/2026-12-01-phase1-kaiscore-engine-cli-phase-1.md) | COMPLETED | `7b541a8` | @cc4i |
| **002b: Clean LLM-Only Natural Language Pipeline (`ADK-Go v2` 3-Provider 10-Tool Surface, Resource Tables) & Local-Only `kubectx` Switching (`:ctx` / `switch_kube_context`)** | Phase 1.5 (Pre-TUI) | [`2026-12-01-llm-only-nl-local-kubectx-intent.md`](../intent/2026-12-01-llm-only-nl-local-kubectx-intent.md) | [`2026-12-01-llm-only-nl-local-kubectx-design.md`](../specs/2026-12-01-llm-only-nl-local-kubectx-design.md) | [`2026-12-01-llm-only-nl-local-kubectx-phase-1.md`](../plans/2026-12-01-llm-only-nl-local-kubectx-phase-1.md) | COMPLETED | `3948d64` | @cc4i |

---

## 🚀 Active Release: v0.2-generative-tui-and-sre (Phase 2–5, Bubble Tea Path D Locked)

| Milestone | Phase Mapping | Linked Intent | Linked Spec | Linked Plan | Status | Shipped Commit | Owner |
| :--- | :--- | :--- | :--- | :--- | :--- | :--- | :--- |
| **003: Generative Bubble Tea v2 TUI (`cmd/kais-tui`, Path D Locked) + `k9s` Keymap** | Phase 2 (Wk 7–9) | [`2026-12-02-phase2-generative-bubbletea-tui-intent.md`](../intent/2026-12-02-phase2-generative-bubbletea-tui-intent.md) | [`2026-12-02-phase2-generative-bubbletea-tui-design.md`](../specs/2026-12-02-phase2-generative-bubbletea-tui-design.md) | [`2026-12-02-phase2-generative-bubbletea-tui-phase-1.md`](../plans/2026-12-02-phase2-generative-bubbletea-tui-phase-1.md) | COMPLETED | `bee4425` | @cc4i |
| **003b: Live Thinking Trace, Gemini 3 `ThoughtSignature` Unblocking & Mockup-Grade UI** | Phase 2b (Polish) | [`2026-12-02-phase2b-tui-thinking-redaction-ui-intent.md`](../intent/2026-12-02-phase2b-tui-thinking-redaction-ui-intent.md) | [`2026-12-02-phase2b-tui-thinking-redaction-ui-design.md`](../specs/2026-12-02-phase2b-tui-thinking-redaction-ui-design.md) | [`2026-12-02-phase2b-tui-thinking-redaction-ui-phase-1.md`](../plans/2026-12-02-phase2b-tui-thinking-redaction-ui-phase-1.md) | COMPLETED | `4893c3b` | @cc4i |
| **004: Proactive System-1 Async Enrichment, 4 `:dash` Cockpits, Right-Only `KAIS`, Google Search & Dev Knowledge MCP** | Phase 3 (Wk 10–12) | [`2026-12-02-phase3-async-s1-sre-cockpits-intent.md`](../intent/2026-12-02-phase3-async-s1-sre-cockpits-intent.md) | [`2026-12-02-phase3-async-s1-sre-cockpits-design.md`](../specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md) | [`phase-1`](../plans/2026-12-02-phase3-async-s1-sre-cockpits-phase-1.md), [`phase-2`](../plans/2026-12-02-phase3-async-s1-sre-cockpits-phase-2.md), [`phase-3`](../plans/2026-12-02-phase3-async-s1-sre-cockpits-phase-3.md) | COMPLETED | `557e3a5`, `0f24e75`, `516b153` | @cc4i |
| **005.1: Structural Audit Sanitization, `:audit` & Safe RFC 7396 `kais undo`** | Phase 4.1 (Wk 13) | [`2026-12-03-phase4-1-audit-undo-intent.md`](../intent/2026-12-03-phase4-1-audit-undo-intent.md) | [`2026-12-03-phase4-1-audit-undo-design.md`](../specs/2026-12-03-phase4-1-audit-undo-design.md) | [`2026-12-03-phase4-1-audit-undo-plan.md`](../plans/2026-12-03-phase4-1-audit-undo-plan.md) | COMPLETED | `a6f13b5` | @cc4i |
| **005.2: Optional Read-Only ADK MCP Connectors & Local `stdio` Transport** | Phase 4.2 (Wk 13) | [`2026-12-03-phase4-2-mcp-connectors-intent.md`](../intent/2026-12-03-phase4-2-mcp-connectors-intent.md) | [`2026-12-04-phase4-2-mcp-connectors-design.md`](../specs/2026-12-04-phase4-2-mcp-connectors-design.md) | [`2026-12-04-phase4-2-mcp-connectors-plan.md`](../plans/2026-12-04-phase4-2-mcp-connectors-plan.md) | COMPLETED | `cce86ed` | @cc4i |
| **005.3: ADK HITL Dry-Run Remediation, PDB Guards & Rollout Watch** | Phase 4.3 (Wk 14) | [`2026-12-03-phase4-3-hitl-remediation-intent.md`](../intent/2026-12-03-phase4-3-hitl-remediation-intent.md) | [`2026-12-04-phase4-3-hitl-remediation-design.md`](../specs/2026-12-04-phase4-3-hitl-remediation-design.md) | [`2026-12-04-phase4-3-hitl-remediation-plan.md`](../plans/2026-12-04-phase4-3-hitl-remediation-plan.md) | COMPLETED | `6b7e876` | @cc4i |
| **005b: TUI Dynamic Resize, Tidy 3-Row Header, Live Model/Policy Switching & `:` Command Palette** | Phase 4b (UX Polish) | [`2026-12-03-tui-ux-resize-header-models-palette-intent.md`](../intent/2026-12-03-tui-ux-resize-header-models-palette-intent.md) | [`2026-12-04-tui-ux-resize-header-models-palette-design.md`](../specs/2026-12-04-tui-ux-resize-header-models-palette-design.md) | [`2026-12-04-tui-ux-resize-header-models-palette-plan.md`](../plans/2026-12-04-tui-ux-resize-header-models-palette-plan.md) | COMPLETED | `872c1c0` | @cc4i |
| **007: Automated Release Pipeline, Changelog, Homebrew Tap, Docs Audit & Repo Tidy-Up** | Pre-Launch / Release Ops | [`2026-12-04-release-pipeline-docs-audit-tidy-intent.md`](../intent/2026-12-04-release-pipeline-docs-audit-tidy-intent.md) | [`2026-12-04-release-pipeline-docs-audit-tidy-design.md`](../specs/2026-12-04-release-pipeline-docs-audit-tidy-design.md) | [`2026-12-04-release-pipeline-docs-audit-tidy-plan.md`](../plans/2026-12-04-release-pipeline-docs-audit-tidy-plan.md) | COMPLETED | `5d2b42a` | @cc4i |
| **009: TUI Log Line Wrapping, Mouse Divider Resize & Kopilot Transcript Scrolling** | v0.2 / TUI UX Polish | [`2026-12-04-tui-log-wrap-mouse-resize-chat-scroll-intent.md`](../intent/2026-12-04-tui-log-wrap-mouse-resize-chat-scroll-intent.md) | [`2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-design.md`](../specs/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-design.md) | [`2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-plan.md`](../plans/2026-12-05-tui-log-wrap-mouse-resize-chat-scroll-plan.md) | COMPLETED | `5b37fd4` | @cc4i |
| **010: Kopilot `retrieving-developer-knowledge` Skill & Fallback Key** | v0.2 / Developer Knowledge | [`2026-12-06-devknowledge-retrieval-skill-intent.md`](../intent/2026-12-06-devknowledge-retrieval-skill-intent.md) | [`2026-12-06-devknowledge-retrieval-skill-design.md`](../specs/2026-12-06-devknowledge-retrieval-skill-design.md) | [`2026-12-06-devknowledge-retrieval-skill-plan.md`](../plans/2026-12-06-devknowledge-retrieval-skill-plan.md) | COMPLETED | `ca7bb01` | @cc4i |
| **011: Customizable Resource Table Columns, Prebaked Views & `views.yaml` Preferences** | v0.2 / Table Columns & Views | [`2026-12-06-customizable-table-columns-views-intent.md`](../intent/2026-12-06-customizable-table-columns-views-intent.md) | [`2026-12-06-customizable-table-columns-views-design.md`](../specs/2026-12-06-customizable-table-columns-views-design.md) | [`2026-12-06-customizable-table-columns-views-plan.md`](../plans/2026-12-06-customizable-table-columns-views-plan.md) | COMPLETED | `6cc87a7` | @cc4i |
| **012: Prebaked Gateway API Views (`Gateway`, `GatewayClass`, `HTTPRoute`, `GRPCRoute`, `ReferenceGrant`) & Env-Safe Test Isolation** | v0.2 / Table Columns & Views | [`2026-12-06-gateway-api-prebaked-views-intent.md`](../intent/2026-12-06-gateway-api-prebaked-views-intent.md) | [`2026-12-06-gateway-api-prebaked-views-design.md`](../specs/2026-12-06-gateway-api-prebaked-views-design.md) | [`2026-12-06-gateway-api-prebaked-views-plan.md`](../plans/2026-12-06-gateway-api-prebaked-views-plan.md) | COMPLETED | `163db8d` | @cc4i |
| **013: GKE Dataplane V2 (eBPF / Hubble) Observability & Network Telemetry** | Post-v0.2 / Network & eBPF | [`2026-12-06-gke-dataplane-v2-ebpf-observability-intent.md`](../intent/2026-12-06-gke-dataplane-v2-ebpf-observability-intent.md) | [`2026-12-06-gke-dataplane-v2-ebpf-observability-design.md`](../specs/2026-12-06-gke-dataplane-v2-ebpf-observability-design.md) | [`2026-12-06-gke-dataplane-v2-ebpf-observability-plan.md`](../plans/2026-12-06-gke-dataplane-v2-ebpf-observability-plan.md) | COMPLETED | `72e3cb0` | @cc4i |
| **014: Kopilot Conversational Precision, Extensible Skills, Tools & Multi-Provider Overhaul** | Post-v0.2 / Kopilot Core | [`2026-12-07-kopilot-conversation-skills-tools-overhaul-intent.md`](../intent/2026-12-07-kopilot-conversation-skills-tools-overhaul-intent.md) | [`2026-12-07-kopilot-conversation-skills-tools-overhaul-design.md`](../specs/2026-12-07-kopilot-conversation-skills-tools-overhaul-design.md) | [`2026-12-07-kopilot-conversation-skills-tools-overhaul-plan.md`](../plans/2026-12-07-kopilot-conversation-skills-tools-overhaul-plan.md) | COMPLETED | `16b9ac9` | @cc4i |
| **015: TUI Pane-Scoped Text Selection & Dual-Transport Clipboard Copy** | Post-v0.2 / TUI UX | [`2026-12-07-tui-pane-selection-clipboard-copy-intent.md`](../intent/2026-12-07-tui-pane-selection-clipboard-copy-intent.md) | [`2026-12-07-tui-pane-selection-clipboard-copy-design.md`](../specs/2026-12-07-tui-pane-selection-clipboard-copy-design.md) | [`2026-12-07-tui-pane-selection-clipboard-copy-plan.md`](../plans/2026-12-07-tui-pane-selection-clipboard-copy-plan.md) | COMPLETED | `16b9ac9` | @cc4i |
| **016: S1 (Track A / P0) — Live-Cluster Signal Truth, Analyzer Accuracy, Zero-Friction Onboarding & Dash SRE Hygiene** | v0.7 / P0 Credibility | [`2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md) | [`2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md`](../specs/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-design.md) | [`2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-plan.md`](../plans/2026-12-08-daily-driver-scale-remote-accelerators-s1-p0-plan.md) | COMPLETED | `e5f5cb0` | @cc4i |
| **017: S2 (Track B / P1.5) — TUI Sub-Model Refactor, Typed `SubMode`, Scrollable `?` Help, Live CRD Palette & `:dash topo` Unfolding** | v0.7 / P1.5 TUI Refactor | [`2026-12-08-daily-driver-scale-remote-accelerators-intent.md`](../intent/2026-12-08-daily-driver-scale-remote-accelerators-intent.md) | [`2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md`](../specs/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-design.md) | [`2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-plan.md`](../plans/2026-12-09-daily-driver-scale-remote-accelerators-s2-tui-refactor-plan.md) | COMPLETED | `0a1c43d` | @cc4i |

### Upcoming Milestones in v0.2

| Milestone | Phase Mapping | Status | Scope Summary |
| :--- | :--- | :--- | :--- |
| **006: Private Remote Transport, Native Exec/Debug & Auto-PF** | Phase 5 (Wk 15–16) | PROPOSED | SSH `ProxyJump`/SOCKS5 in `rest.Config.Dial`, IAP/SSM/Tailscale hooks, native `remotecommand` (`SPDYOverWebSocket`), `v1.EphemeralContainer` (`Shift-B`), auto-reconnecting PF. |
| **008: Kopilot Live Voice Steering & Async Text-Subagent Delegation** | Post-v0.2 / Voice UX | PROPOSED (Backlog) | Native Speech-to-Speech `gemini-4-live` steering via direct `google.golang.org/genai` behind `engine.VoiceSession` (extensible to other live models), `NON_BLOCKING` `delegate_sre_task` into unchanged `ADK-Go v2` text path, 3-layer heavy-task routing, keyboard-only HITL lock, and `CGO_ENABLED=0` `internal/audio` (`purego` macOS `VoiceProcessingIO` / Linux `oto`+PipeWire / optional SSH `AudioWorklet` bridge) ([intent](../intent/2026-12-04-kopilot-live-voice-steering-intent.md)). |

---

## 🚫 Explicitly Out of Scope for v1

- Upstream `derailed/k9s` (`tview`) Path C overlay fork (`reference/k9s/` stays read-only reference only)
- Background daemon (`kaisd`)
- Multi-cluster fleet dashboard (`:dash fleet`)
- `kais mcp` server mode
- Live web / `xterm.js` sharing (`kais share`)
- SQLite persistence (local JSONL under `XDG_STATE_HOME/kais/` only)
- Secondary dashboards (`:dash storage`, `:dash sec`, `:dash cap`)

---

## 📊 Milestone Lifecycle State Machine

```text
[PROPOSED] ──► [SPEC_DRAFT] ──► [SPEC_VALIDATED] ──► [PLAN_DRAFT] ──► [PLAN_VALIDATED] ──► [IN_CONSTRUCTION] ──► [AUDITED] ──► [COMPLETED]
```
