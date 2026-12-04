---
slug: phase4-3-hitl-remediation
kind: intent
status: accepted
---

# Intent: ADK HITL Dry-Run Remediation, PDB Guards & Rollout Watch (`Milestone 005.3`)

**Author**: @cc4i  
**Date**: 2026-12-03  
**Status**: Accepted  
**Target Milestone**: `005.3` (`v0.2-generative-tui-and-sre`, Phase 4.3 — split from [`2026-12-03-phase4-hitl-remediation-mcp-intent.md`](2026-12-03-phase4-hitl-remediation-mcp-intent.md))

---

## 1. Problem Statement

- **Current State**: `propose_resource_patch` only returns a read-only preview (`DiffConfirmationView` still shows a Phase 2 read-only footer), with zero ADK confirmation pause/resume bridge, zero PDB blast-radius blocker checks, zero post-apply rollout readiness watcher, and no TUI/CLI approval workflow.
- **User Pain / Friction**: SREs in `propose`-enabled contexts must leave `kais` to run `kubectl patch` and manually monitor rollout status after Kopilot diagnoses an incident.
- **Impact & Urgency**: Completing the Plan -> Dry-Run Preview -> Explicit Human Approval -> Live Apply -> Rollout Readiness Watch loop (backed by Milestone `005.1` audit/undo) turns Kopilot into a safe closed-loop SRE remediation cockpit.

---

## 2. Proposed Outcome

- **In-Process ADK HITL Remediation (`apply_resource_patch`)**: Wire ADK-Go v2 confirmation pause/resume inside `kaiscore/pkg/agent`, running Server-Side `DryRunAll`, PDB `disruptionsAllowed == 0` disruption checks, optimistic-concurrency `resourceVersion` validation, single-use context-bound confirmation, live `PolicyGate.ApplyApprovedPatch`, and bounded 60s rollout readiness watching across Gemini, Anthropic, and OpenAI-compat providers.
- **TUI & CLI Approval UX**: Upgrade `DiffConfirmationView` with `a` (Approve), `f` (Force when PDB blocker active), and `x` / `Esc` (Reject) without colliding with `k9s` keybindings (`y` YAML untouched), single `Ctrl-C` abort/cancel semantics, and interactive `[y/N]` / `[f/N]` + `--yes` / `--no` / `--force` handling in `kais-cli ask` and `diagnose --deep`.
- **Safe Rollback Handoff**: Every applied patch records its sanitized `AuditRecord` ID (from Milestone `005.1`) and surfaces immediate `:undo` recovery even if the rollout degrades or the watch is cancelled.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs operating in opt-in `propose` or `auto-safe` contexts via `kais` TUI or `kais-cli`.
- **Affected Systems / Services**: `kaiscore/pkg/engine`, `kaiscore/pkg/k8s` (PDB inspection, rollout watch, context epoch), `kaiscore/pkg/agent`, `kaiscore/pkg/orchestrator`, `kaiscore/cmd/kais-cli`, `cmd/kais-tui`, `internal/tui`.
- **Third-Party Dependencies**: Zero new `go.mod` dependencies.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - `observe` remains the mandatory default policy mode; `--readonly` and `observe` hard-block `apply_resource_patch`.
  - Pending confirmations are single-use, context-bound (invalidated on context switch or new prompt), and fail closed on TOCTOU `resourceVersion` drift.
  - All diffs, confirmation payloads, and session events pass through `SafeProjection` / `redact.Scrubber`.
- **Backward Compatibility & Architecture**:
  - Keep `propose_resource_patch` read-only and preserve all 3 `depguard` firewall rules.
  - Keep single `Ctrl-C` cancel semantics simple (per `docs/references/lessons.md`).
- **Out of Scope**:
  - Audit sanitization and `kais undo` (Milestone `005.1`, prerequisite).
  - Read-only MCP connectors (Milestone `005.2`).
  - Unsupervised `auto-safe` writes without human confirmation in `v0.2`.
  - Cross-process confirmation resumption (in-process confirmation per `docs/references/lessons.md`).

---

## 5. Open Questions & Assumptions

1. Keep `propose_resource_patch` read-only alongside `apply_resource_patch` so existing dry-run workflows and tests remain unchanged.
2. Scope HITL confirmation state to in-process memory (auto-invalidated on context switch, new prompt, or process exit) rather than cross-process disk resumption, per `docs/references/lessons.md`.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted on 2026-12-03 (split from accepted [`2026-12-03-phase4-hitl-remediation-mcp-intent.md`](2026-12-03-phase4-hitl-remediation-mcp-intent.md))
- **Ready for Stage 2 (Design)**: `docs/specs/YYYY-MM-DD-phase4-3-hitl-remediation-design.md`
