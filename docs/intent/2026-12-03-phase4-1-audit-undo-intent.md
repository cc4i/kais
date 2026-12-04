---
slug: phase4-1-audit-undo
kind: intent
status: accepted
---

# Intent: Structural Audit Sanitization, `:audit` & Safe RFC 7396 `kais undo` (`Milestone 005.1`)

**Author**: @cc4i  
**Date**: 2026-12-03  
**Status**: Accepted  
**Target Milestone**: `005.1` (`v0.2-generative-tui-and-sre`, Phase 4.1 — split from [`2026-12-03-phase4-hitl-remediation-mcp-intent.md`](2026-12-03-phase4-hitl-remediation-mcp-intent.md))

---

## 1. Problem Statement

- **Current State**: `kaiscore/pkg/policy` persists `audit.jsonl` records and exposes `Gate.Undo` / `Gate.UndoForContext`, and `kais-cli undo` exists, but the audit inspection and rollback workflow has critical gaps:
  1. `Undo` replays raw `PreApplyYAML` directly into a merge patch, which carries stale server-managed metadata (`resourceVersion`, `uid`, `generation`, `creationTimestamp`, `managedFields`, `selfLink`, `last-applied-configuration`) and `.status` fields that trigger Kubernetes `409 Conflict` or invalid merge patches, and fails to emit RFC 7396 `null` tombstones for keys added by the original patch.
  2. Direct mutation or rollback of canonical `v1/secrets` is not uniformly blocked fail-closed across `PolicyGate` operations, and audit records / previews risk leaking unredacted credentials or applying literal `<REDACTED>` values back onto live clusters.
  3. Operators cannot inspect `audit.jsonl` or trigger rollback previews from inside the TUI or CLI (`:audit`, `kais-cli audit`, `kais-cli undo --list`, `:undo [<id>] [--dry-run|--yes]`) at `0 ms` Tier-0 speed without shell scripts.
- **User Pain / Friction**: SREs cannot safely preview or reverse an applied patch from `kais` or `kais-cli`, nor verify which audit entries are still rollbackable in the active context.
- **Impact & Urgency**: Establishing rock-solid structural audit redaction, fail-closed `v1/secrets` mutation denial, `:audit` inspection, and conflict-free RFC 7396 `undo` is the prerequisite safety floor before enabling live HITL cluster writes in Milestone `005.3`.

---

## 2. Proposed Outcome

- **Structural Audit Sanitization & Fail-Closed Secret Protection**:
  - Block canonical `v1/secrets` across `ProposePatch`, `ApplyApprovedPatch`, and `Undo`.
  - Sanitize pre-apply/post-apply manifests, diffs, and applied patches structurally before writing `audit.jsonl` or returning previews, preserving non-secret Kubernetes schema keys and hex digests while redacting real credentials.
  - Refuse to apply any rollback patch that contains unredacted secrets or literal `<REDACTED>` placeholders.
- **Safe RFC 7396 Rollback (`Gate.Undo` / `Gate.UndoForContext`)**:
  - Strip server-managed metadata and `.status` from rollback snapshots, compute an RFC 7396 merge patch against live state (emitting `null` tombstones for added keys, with a clean fallback when live raw state is unavailable or the snapshot is partial), inject the live `resourceVersion`, and verify RBAC / policy gates before live execution.
- **Tier-0 `:audit` and `:undo` Across Orchestrator, CLI & TUI**:
  - Surface `0 ms` `:audit`, `kais-cli audit`, `kais-cli undo --list|--dry-run|--yes`, and TUI `:undo [<id>] [--dry-run|--yes]` with newest-first rollbackability status, corrupt-line warnings, active-context enforcement, and follow-up `Undo` chips for rollbackable entries.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs and platform engineers auditing mutations or rolling back changes via `kais` TUI or `kais-cli`.
- **Affected Systems / Services**:
  - `kaiscore/pkg/engine`: Additive audit summary row and error classification contracts (`ErrConflict`, `ErrForbidden`, `ErrNotFound`, `AuditSummaryRow`).
  - `kaiscore/pkg/redact`: Explicit pattern and inline key-value scrubbing helpers that avoid false-positive high-entropy scrubbing on SHAs/digests.
  - `kaiscore/pkg/k8s`: Standardized conflict/forbidden/not-found error wrapping and characterization tests for `DirectReader.DryRunPatch` / `ApplyPatch`.
  - `kaiscore/pkg/policy`: Fail-closed `v1/secrets` denial, structural manifest/patch/diff sanitization, corrupt-line-tolerant listing for `:audit`, rollbackability evaluation (`ListUndoable`), and RFC 7396 `Undo` / `UndoForContext`.
  - `kaiscore/pkg/orchestrator`, `kaiscore/cmd/kais-cli`, `cmd/kais-tui`, `internal/tui`: Tier-0 `:audit` / `:undo` routing, CLI `audit` / `undo --list` flags, scrubber wiring onto `PolicyGate`, and rollback diff/table rendering.
- **Third-Party Dependencies**: Zero new `go.mod` dependencies (`bin/kais-cli` remains `< 35 MB`).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - `observe` and `--readonly` permit `:audit` and `--dry-run` rollback previews, and hard-block live mutating `:undo` / `kais-cli undo --yes`.
  - Canonical `v1/secrets` mutations and rollbacks are always denied fail-closed.
  - Plaintext secrets must never be persisted to `audit.jsonl`, and literal `<REDACTED>` values must never be sent to `DryRunPatch` or `ApplyPatch`.
  - Live rollbacks fail closed on corrupt `audit.jsonl` lines or context mismatch.
- **Performance & Reliability**:
  - `:audit` and `:undo` execute strictly on the Tier-0 local path (`0 ms` LLM overhead).
  - `:audit` and `kais-cli undo --list` work locally even when no active cluster context is reachable.
- **Backward Compatibility & Architecture**:
  - Maintain all 3 `depguard` firewall rules (`kaiscore` zero TUI, `k8s.io/*` only in `pkg/{k8s,remote}`, `adk/v2` & `genai` only in `pkg/agent`).
  - Preserve existing `Gate.ApplyApprovedPatch` signature and existing CLI/orchestrator tests.
- **Out of Scope**:
  - Optional read-only HTTP/`stdio` ADK MCP connectors (Milestone `005.2`).
  - ADK HITL `apply_resource_patch` confirmation bridge, PDB blast-radius evaluation, and 60s rollout readiness watcher (Milestone `005.3`).
  - TUI dynamic resize, header redesign, and `:` autocomplete palette (Milestone `005b`).
  - Private remote transport / exec / port-forward (Milestone `006`).

---

## 5. Open Questions & Assumptions

1. Live rollback requires explicit `--yes` in CLI (`kais-cli undo <id> --yes`) and TUI (`:undo <id> --yes`), whereas bare TUI `:undo <id>` defaults to `--dry-run` preview and bare `:undo` opens the audit list.
2. When an audit record's `PreApplyYAML` represents a partial manifest (missing `apiVersion` or `kind`) or live raw state is empty, rollback bypasses RFC 7396 diffing and emits sanitized JSON directly rather than generating destructive root tombstones.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted on 2026-12-03 (split from accepted [`2026-12-03-phase4-hitl-remediation-mcp-intent.md`](2026-12-03-phase4-hitl-remediation-mcp-intent.md))
- **Ready for Stage 2 (Design)**: [`docs/specs/2026-12-03-phase4-1-audit-undo-design.md`](../specs/2026-12-03-phase4-1-audit-undo-design.md)
