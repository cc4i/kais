---
slug: phase4-2-mcp-connectors
kind: intent
status: accepted
---

# Intent: Optional Read-Only ADK MCP Connectors & Local `stdio` Transport (`Milestone 005.2`)

**Author**: @cc4i  
**Date**: 2026-12-03  
**Status**: Accepted  
**Target Milestone**: `005.2` (`v0.2-generative-tui-and-sre`, Phase 4.2 — split from [`2026-12-03-phase4-hitl-remediation-mcp-intent.md`](2026-12-03-phase4-hitl-remediation-mcp-intent.md))

---

## 1. Problem Statement

- **Current State**: `kaiscore/pkg/agent` supports the built-in Developer Knowledge Streamable HTTP MCP endpoint, but operators cannot connect optional SRE observability or GitOps MCP servers (`prometheus`, `loki`, `argocd`, `pagerduty`, or `custom`) over Streamable HTTP or local `stdio` JSON-RPC 2.0 subprocesses.
- **User Pain / Friction**: SREs triaging incidents inside Kopilot must context-switch to separate dashboards or CLIs to inspect Prometheus metrics, Loki logs, ArgoCD sync state, or PagerDuty incidents.
- **Impact & Urgency**: Adding schema-validated, strictly read-only HTTP and `stdio` MCP connectors expands Kopilot diagnostic context while enforcing strict credential isolation, air-gap safety, and zero new `go.mod` dependencies.

---

## 2. Proposed Outcome

- **Config Schema & Presets**: Extend `mcp.servers[]` in `kais.yaml` (`kais.v1alpha1.json`) with optional presets (`custom`, `prometheus`, `loki`, `argocd`, `pagerduty`), dual transport (`http` and `stdio`), explicit `envFrom` allowlisting, auth headers/prefixes, and `--airgapped` host/local-stdio enforcement.
- **Pure-Go `stdio` & Streamable HTTP MCP Toolsets**: Implement a zero-dependency line-delimited JSON-RPC 2.0 `stdio` MCP client alongside Streamable HTTP, with deterministic tool namespacing (`devknowledge_*` preserved; `mcp_<server>__<tool>` for user servers), response scrubbing, warning surfacing, and clean process-group teardown on `Runtime.Close()`.
- **Strict Read-Only Enforcement**: Enforce read-only tool filtering at both discovery time and `BeforeToolCallback`, rejecting mutating verbs and tools fail-closed across all Phase 4 MCP connectors.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Kubernetes SREs connecting existing Prometheus, Loki, ArgoCD, PagerDuty, or custom read-only MCP servers to Kopilot.
- **Affected Systems / Services**: `kaiscore/pkg/config`, `kaiscore/pkg/agent`, `kaiscore/pkg/orchestrator`, `kaiscore/cmd/kais-cli`, `cmd/kais-tui`.
- **Third-Party Dependencies**: Zero new `go.mod` dependencies (`bin/kais-cli` remains `< 35 MB`). Optional runtime integration with user-configured HTTP or local `stdio` MCP servers.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - All Phase 4 MCP servers are unconditionally read-only (`readOnly = true`).
  - Local `stdio` MCP child processes receive a minimal explicit environment plus allowlisted `envFrom` keys only, blocking sensitive ambient cloud/cluster credentials via a shared denylist.
  - All MCP tool arguments and responses pass through `redact.Scrubber`.
- **Backward Compatibility & Architecture**:
  - Preserve existing built-in `devknowledge_*` tool naming and behavior.
  - Maintain all 3 `depguard` firewall rules.
- **Out of Scope**:
  - Audit sanitization and `kais undo` (Milestone `005.1`).
  - ADK HITL live remediation and rollout watch (Milestone `005.3`).
  - Mutating MCP tools or `kais mcp` server mode.

---

## 5. Open Questions & Assumptions

1. Implement the `stdio` JSON-RPC 2.0 client directly in `kaiscore/pkg/agent` over `os/exec` pipes so `kaiscore/go.mod` adds zero external dependencies.
2. Exempt local `stdio` MCP servers from `--airgapped` network blocks while enforcing local/private-host restrictions on remote HTTP MCP endpoints.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Accepted on 2026-12-03 (split from accepted [`2026-12-03-phase4-hitl-remediation-mcp-intent.md`](2026-12-03-phase4-hitl-remediation-mcp-intent.md))
- **Ready for Stage 2 (Design)**: `docs/specs/YYYY-MM-DD-phase4-2-mcp-connectors-design.md`
