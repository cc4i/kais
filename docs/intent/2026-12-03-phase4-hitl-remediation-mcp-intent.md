---
slug: phase4-hitl-remediation-mcp
kind: intent
status: superseded
---

# Intent: HITL Dry-Run Remediation, `kais undo` & Optional ADK MCP Connectors (`Milestone 005`)

**Author**: @cc4i  
**Date**: 2026-12-03  
**Status**: Superseded (split into `005.1` / `005.2` / `005.3` per `docs/references/lessons.md` and `docs/REVIEW.md`)  
**Target Milestone**: `005` (`v0.2-generative-tui-and-sre`, Phase 4)

---

## 1. Problem Statement

- **Current State**: Although `kaiscore/pkg/policy` implements `PolicyGate.ApplyApprovedPatch` and `UndoForContext`, and `DiffConfirmationView` exists in `internal/tui/views.go`, the end-to-end remediation loop is incomplete:
  1. `propose_resource_patch` only returns a read-only preview (`DiffConfirmationView` still renders *"Phase 2 read-only preview (zero cluster mutations executed) | Press Esc to dismiss"*) with zero ADK `RequireConfirmation` pause/resume bridge (`hitl_bridge.go`) or explicit apply confirmation flow.
  2. `PatchPreview.PDBWarnings` is never populated from `BlastRadiusGraph`, post-apply 60s rollout readiness verification is missing, and `Undo` replays raw `PreApplyYAML` containing stale `resourceVersion`, `uid`, `generation`, `managedFields`, and `.status` fields that trigger Kubernetes `409 Conflict` or invalid merge patches.
  3. The TUI lacks Tier-0 `:undo` / `:audit` commands and keyboard bindings to approve or reject pending remediation diffs, while headless `kais-cli` lacks interactive `[y/N]` / `--yes` HITL confirmation and `--list` audit inspection.
  4. External SRE MCP presets (`prometheus`, `loki`, `argocd`, `pagerduty`) and local `stdio` MCP transport are not yet supported in `kais.yaml` / `kaiscore/pkg/agent`.
- **User Pain / Friction**: SREs triaging incidents in `propose`-enabled dev/staging contexts must leave `kais` to run `kubectl patch`, manually poll rollout status, inspect `audit.jsonl` with shell scripts, and assemble rollbacks by hand, while lacking integrated Prometheus metrics, Loki logs, ArgoCD sync state, or PagerDuty incident context inside Kopilot.
- **Impact & Urgency**: Delivering ADK `RequireConfirmation` HITL remediation with `DryRunAll` + PDB blast-radius guards + 60s rollout readiness watching, rock-solid `0 ms` Tier-0 `kais undo` / `:undo` / `:audit`, and read-only HTTP/`stdio` SRE MCP presets completes the safe Plan -> Preview -> Approve -> Verify -> Rollback closed loop.

---

## 2. Proposed Outcome

- **End-to-End ADK HITL Remediation (`hitl_bridge.go` + `apply_resource_patch`)**:
  - Wire ADK-Go v2 `RequireConfirmation: true` (`adk_request_confirmation`) with a dedicated HITL bridge inside `kaiscore/pkg/agent` for `apply_resource_patch`, backed by Server-Side `DryRunAll`, `BlastRadiusGraph` PDB `disruptionsAllowed == 0` blocker warnings, TOCTOU `resourceVersion` validation before live `ApplyApprovedPatch`, full `audit.jsonl` recording, and a bounded 60s rollout readiness watcher across Gemini, Anthropic, and OpenAI-compat/Ollama.
- **TUI & CLI HITL Confirmation UX**:
  - Upgrade `DiffConfirmationView` in `internal/tui` to render live HITL approval controls (`a` Approve, `x` or `Esc` Reject when a `PendingConfirmation` is active), blast-radius PDB warnings, unified diff, and post-apply rollout status without colliding with any `k9s` keybinding (`y` YAML stays untouched).
  - Add interactive `[y/N]`, `--yes`, `--no`, and fail-safe non-TTY rejection handling in `kais-cli ask`.
- **First-Class `0 ms` Tier-0 `:undo` & `:audit` Rollback**:
  - Sanitize `PreApplyYAML` before `DryRunPatch` / `ApplyPatch` (stripping stale `resourceVersion`, `uid`, `generation`, `creationTimestamp`, `managedFields`, `selfLink`, `last-applied-configuration`, and `.status`, and emitting RFC 7396 `null` tombstones for added keys).
  - Surface `:audit`, `:undo [<audit-id> [--dry-run|--yes]]` in the orchestrator/TUI and `kais-cli undo --list|--dry-run|--yes`, with strict active-context matching and clean `[1] Undo <audit-id>` follow-up chips.
- **Read-Only SRE MCP Presets & `stdio` Transport**:
  - Extend `mcp.servers[]` in `kais.yaml` (`kais.v1alpha1.json`) with optional presets (`prometheus`, `loki`, `argocd`, `pagerduty`), dual transport (`http` Streamable HTTP and pure-Go `stdio` JSON-RPC 2.0 over `os/exec`), strict `envFrom` allowlisting, read-only enforcement at both discovery and `BeforeToolCallback`, response scrubbing, and clean subprocess shutdown on runtime `Close()`.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs, on-call responders, and platform engineers operating in `observe` (read-only default) or opt-in `propose` / `auto-safe` contexts via `kais` TUI or `kais-cli`.
- **Affected Systems / Services**:
  - `kaiscore/pkg/engine`: Additive HITL, confirmation, rollout, audit-row, and view contracts (`PendingConfirmation`, `ConfirmationDecision`, `RolloutStatus`, `AuditSummaryRow`, `ActionConfirm`).
  - `kaiscore/pkg/policy`: Fail-closed `v1/secrets` mutation denial, sanitized rollback YAML extraction, `ListUndoable` / `RecordDecision` helpers on `Gate` / `AuditStore`.
  - `kaiscore/pkg/k8s`: Characterization & unit test coverage for `DirectReader.DryRunPatch` and `DirectReader.ApplyPatch`.
  - `kaiscore/pkg/config`: `mcp.servers[]` schema & loader support for `preset` (`custom|prometheus|loki|argocd|pagerduty`), `transport` (`http|stdio`), `envFrom`, `apiKeyPrefix`, and `--airgapped` host/stdio rules.
  - `kaiscore/pkg/agent`: `hitl_bridge.go`, `apply_resource_patch` (`RequireConfirmation: true`), `watchRolloutReadiness`, `mcp_stdio.go`, expanded read-only MCP verb guard in `BeforeToolCallback`, `Runtime.Close()`, and 3-provider HITL contract tests.
  - `kaiscore/pkg/orchestrator`, `kaiscore/cmd/kais-cli`, `internal/tui`, `cmd/kais-tui`, `evals/`.
- **Third-Party Dependencies**: Zero new `go.mod` dependencies (`bin/kais-cli` remains `< 35 MB`). Optional runtime integration with user-configured HTTP or local `stdio` MCP servers.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - `observe` remains the mandatory default `PolicyMode` across all contexts; `--readonly` and `observe` hard-block both `apply_resource_patch` (not declared in schemas + rejected in `BeforeToolCallback`) and mutating `:undo`.
  - Direct mutations to `v1/secrets` (canonical group/singular/plural forms) are hard-blocked fail-closed across `PolicyGate` and all patch/undo tools.
  - All diffs, `PendingConfirmation`, session events in `JSONLSessionService`, and MCP tool outputs pass through `SafeProjection` / `redact.Scrubber`; `PreApplyYAML` rollback snapshots are restricted to non-Secret resources, stripped of server-managed metadata, and fail closed if `HasUnredactedSecret` or `<REDACTED>` is detected (never writing plaintext secrets to `audit.jsonl` or patching literal `<REDACTED>` onto clusters).
  - Local `stdio` MCP child processes receive an explicit allowlisted environment (`PATH`, `HOME` when needed, plus configured `envFrom` keys only), never inheriting ambient cloud/cluster credentials.
  - Pending HITL confirmations are single-use, context-bound (auto-invalidated on `:ctx` switch), and fail-closed on TOCTOU `resourceVersion` drift.
- **Performance & Reliability**:
  - Tier-0 `:audit` and `:undo` operate at local CLI/API speed (`0 ms` LLM overhead).
  - Rollout readiness watch defaults to bounded `60s` (`2s` poll) and cancels immediately on `Ctrl-C` while preserving the persisted `AuditRecord` ID for immediate `undo`.
- **Backward Compatibility & Architecture**:
  - Keep `propose_resource_patch` read-only and additive contracts intact.
  - Maintain all 3 `depguard` firewall rules (`kaiscore` zero TUI, `k8s.io/*` only in `pkg/{k8s,remote}`, `adk/v2` & `genai` only in `pkg/agent`).
  - Maintain `>= 80%` statement coverage on `policy`, `config`, `agent`, `graph`, `orchestrator`, `internal/tui`, `cmd/kais-tui`, and `kais-cli`.
- **Out of Scope**:
  - Milestone `006` capabilities: SSH `ProxyJump`/SOCKS5 dialer, IAP/SSM/Tailscale cloud tunnels, native `remotecommand` exec/attach, `Shift-B` ephemeral debug containers, auto-reconnecting port-forward.
  - Unsupervised `auto-safe` mutation bypasses without human confirmation in `v0.2` (explicitly HITL-gated).
  - Server mode (`kais mcp`), SQLite persistence, multi-cluster `:dash fleet`, or any edits under `reference/k9s/`.

---

## 5. Open Questions & Assumptions

1. Keep `propose_resource_patch` as a read-only dry-run tool (`DryRunAll` only) alongside `apply_resource_patch` (`RequireConfirmation: true`) so existing tests and read-only dry-run workflows do not break.
2. Under `v0.2`, both `propose` and `auto-safe` contexts require explicit human confirmation before executing `apply_resource_patch` or live rollback; autonomous policy execution without confirmation remains out of scope for `v0.2`.
3. Implement `stdio` MCP JSON-RPC 2.0 client directly inside `kaiscore/pkg/agent/mcp_stdio.go` over `os/exec` pipes (line-delimited JSON-RPC matching `2025-03-26`) so `kaiscore/go.mod` adds zero external SDK bloat and `bin/kais-cli` stays well under `35 MB`.
4. Bind TUI HITL confirmation hotkeys to `a` (Approve) and `x` / `Esc` (Reject) only while `ViewDiffConfirmation` carries an active `PendingConfirmation`, preserving `k9s` `y` (YAML), `d` (Describe), `l` (Logs), and `q` (Quit).

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted on 2026-12-03 (scoped per `docs/plans/00-ROADMAP.md` Milestone 005)
- **Superseded By**:
  - `005.1` (Audit & Undo): [`docs/intent/2026-12-03-phase4-1-audit-undo-intent.md`](2026-12-03-phase4-1-audit-undo-intent.md)
  - `005.2` (Read-Only MCP Connectors): [`docs/intent/2026-12-03-phase4-2-mcp-connectors-intent.md`](2026-12-03-phase4-2-mcp-connectors-intent.md)
  - `005.3` (HITL Dry-Run Remediation): [`docs/intent/2026-12-03-phase4-3-hitl-remediation-intent.md`](2026-12-03-phase4-3-hitl-remediation-intent.md)
