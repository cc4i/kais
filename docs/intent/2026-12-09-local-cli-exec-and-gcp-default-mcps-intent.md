---
slug: local-cli-exec-and-gcp-default-mcps
kind: intent
status: accepted
---

# Intent: Policy-Gated Local CLI Execution & Default Google Cloud Managed MCP Integration

**Author**: @chuancc & Antigravity  
**Date**: 2026-12-09  
**Status**: Accepted (Approved by @chuancc on 2026-12-09)  
**Target Milestone**: Milestone 020 (`v0.3.0`)

---

## 1. Problem Statement

Today, Kopilot inside `kais` operates strictly through hardcoded Go cluster read tools plus a single JSON merge-patch tool (`propose_resource_patch` / `apply_resource_patch`), and only enables a single external MCP server by default (`devknowledge`, `https://developerknowledge.googleapis.com/mcp`).

- **Current State**:
  - When an operator asks Kopilot to run an imperative or diagnostic CLI command (such as `kubectl logs -l ...`, `kubectl top`, `kubectl rollout status`, `gcloud container clusters describe`, `helm status`, or a user-approved remediation command in `Policy: Propose`), Kopilot refuses because it has zero local CLI execution capability.
  - When operating on Google Kubernetes Engine (GKE), Kopilot lacks out-of-the-box access to Google Cloud's managed remote MCP servers (`container.googleapis.com/mcp`, `monitoring.googleapis.com/mcp`, `logging.googleapis.com/mcp`, `compute.googleapis.com/mcp`), forcing manual YAML configuration and blocking control-plane diagnostics, Cloud Monitoring / GMP GPU & TPU time-series queries, Cloud Audit / control-plane log correlation, and GCE node-pool / MIG / quota inspection.
  - All user-configured MCP servers are unconditionally locked to read-only even when the operator explicitly switches `kais` into `Policy: Propose` mode, preventing HITL-approved GKE MCP mutations (`https://container.googleapis.com/mcp` excluding `/delete-tools`).
- **User Pain / Friction**: Operators investigating live GKE incidents must copy Kopilot's suggested `kubectl` / `gcloud` commands out into another terminal, manually inspect Cloud Logging / Cloud Monitoring / GCE quotas in Cloud Console, and paste outputs back into chat.
- **Impact & Urgency**: High daily SRE workflow friction on GKE and multi-cloud Kubernetes clusters; directly closes the remaining gap between read-only triage and end-to-end policy-safe remediation.

---

## 2. Proposed Outcome

1. **Policy-Gated Local CLI Execution (`run_local_command`)**:
   - Kopilot can execute commands locally using a strict binary allowlist (`kubectl`, `gcloud`, `helm`, `istioctl`, `cilium`, `hubble`) invoked directly via `exec.CommandContext(ctx, binary, argv...)` with zero shell invocation (`sh -c` forbidden) and zero shell metacharacters.
   - Availability detection (`exec.LookPath`): missing binaries degrade cleanly with explicit status so Kopilot falls back to structured Go tools or MCP servers.
   - **Closed Read-Only vs. Mutating Classification**:
     - Read-only subcommands (e.g., `kubectl get/describe/logs/top/events/api-resources/explain/diff/auth can-i`, `gcloud ... list/describe`, `helm list/status/history/get/show`, `istioctl analyze/proxy-status`, `cilium status`, `hubble status/observe`) auto-run within strict timeout and output-byte caps, with all stdout/stderr scrubbed via `SafeProjection` / `redact.Scrubber` before entering LLM context.
     - Mutating or unclassified commands are hard-blocked in `observe` / `--readonly`, and in `propose` / `auto-safe` pause for explicit Human-In-The-Loop (HITL) approval (`[a]` approve / `[x]` reject card in TUI, explicit confirmation in CLI) with exact binary + argv preview, target cluster/project metadata, and scrubbed `audit.jsonl` recording.
     - Explicit deny guards block secret dumps (`kubectl get secret -o yaml/json/jsonpath`), arbitrary `exec`/`cp`/`proxy`/`port-forward` tunnels via the CLI tool (already handled by `kais`'s native `pkg/remote`), and credential-printing `gcloud auth print-*` commands.
2. **Default Google Cloud Managed Remote MCP 4-Pack (Streamable HTTP)**:
   - Integrate the core GKE + SRE managed remote MCP servers by default alongside `devknowledge`:
     1. **GKE (`gcp_gke`)**: `https://container.googleapis.com/mcp/read-only` in `observe` / `--readonly`; `https://container.googleapis.com/mcp` in `propose` / `auto-safe` (strictly excluding `/delete-tools`).
     2. **Cloud Monitoring (`gcp_monitoring`)**: `https://monitoring.googleapis.com/mcp` (PromQL/MQL, GMP GPU/TPU metrics, alert policies).
     3. **Cloud Logging (`gcp_logging`)**: `https://logging.googleapis.com/mcp` (Cloud Audit Logs, GKE control-plane and workload logs).
     4. **Compute Engine (`gcp_compute`)**: `https://compute.googleapis.com/mcp` (GCE VMs, node-pool MIGs, GPU/TPU quotas, VPC/firewall inspection).
3. **Policy-Coupled GCP MCP Mutations with HITL Confirmation**:
   - In `observe` mode or under `--readonly`: all GCP MCP connectors stay strictly read-only (GKE uses `/mcp/read-only`; closed read-only tool filter strips any mutating tool).
   - In `propose` / `auto-safe` mode: GKE `/mcp` (and non-delete mutating tools on enabled GCP MCPs, strictly excluding `/delete-tools` and destructive cluster/node-pool/project deletions) are exposed behind an explicit HITL confirmation card showing server, tool name, and scrubbed JSON arguments, recording every approved, denied, or failed call in `audit.jsonl`.
   - Switching `:policy observe <-> propose` live in-session immediately synchronizes Kopilot's active toolset (patch tools, local CLI mutating approval, and GKE `/read-only` vs `/mcp` tool visibility) with zero stale `observe` lock-in.
4. **Zero-Config GCP Auth & Silent Non-GCP / Airgap Degradation**:
   - Auto-activate the default GCP MCP 4-pack when the active kubeconfig context is a GKE context (`gke_<project>_<location>_<cluster>`) or when a GCP project and ADC / `gcloud` credentials are present, with `--airgapped` off and `mcp.gcp.enabled` not explicitly `false`.
   - Quota project resolution chain: `mcp.gcp.project` -> active `gke_<project>_<location>_<cluster>` context name -> `GOOGLE_CLOUD_PROJECT` / `CLOUDSDK_CORE_PROJECT` -> cached `gcloud config get-value project`.
   - Short-lived OAuth2 Bearer token acquisition via pure-Go ADC / local `gcloud` credential helper (zero heavy `cloud.google.com/go/*` SDK dependencies), sending `Authorization: Bearer <token>` and `X-Goog-User-Project: <project>` with exact-secret scrubbing across all logs, errors, `Ctrl-V` inspector payloads, and audit records.
   - On non-GCP clusters (EKS, AKS, kind, k3s) without GCP context/config or under `--airgapped`, default GCP MCPs silently skip with zero startup noise or network dials.
5. **Observability & Pre-Flight Visibility**:
   - Surface local CLI availability (`kubectl`, `gcloud`, `helm`, etc.) and default GCP MCP status/project/auth posture in `kais doctor` / `kais-cli doctor` (skipping cleanly when non-GCP or `--airgapped`).

---

## 3. Affected Users & Systems

- **Target Personas / Users**: GKE and multi-cloud Kubernetes SREs, Platform Engineers, and Cloud Customer Engineers using `kais` TUI and `kais-cli`.
- **Affected Systems / Services**:
  - `kaiscore/pkg/config` (`kais.v1alpha1.json`, `config.go`, `loader.go`, starter `kais.yaml`)
  - `kaiscore/pkg/engine` (`contracts.go`, `types.go` — HITL confirmation payloads for local CLI & MCP mutations, `ViewSpec` / `AuditRecord` metadata)
  - `kaiscore/pkg/policy` (`gate.go`, `audit.go` — local CLI & mutating MCP policy gating and scrubbed audit recording)
  - `kaiscore/pkg/agent` (`mcp.go`, new `gcp_auth.go` / `local_exec.go`, `hitl.go`, `tools.go`, `runtime.go`, `callbacks.go`, `skills.go`)
  - `kaiscore/pkg/orchestrator` (`orchestrator.go` — HITL confirmation dispatch for local CLI and MCP mutations, live `:policy` toolset sync)
  - `kaiscore/pkg/doctor` (`doctor.go` — local CLI & GCP MCP readiness check)
  - `internal/tui` & `cmd/kais-tui` & `kaiscore/cmd/kais-cli` (HITL confirmation card rendering for local CLI & MCP tool calls, CLI flags/formatting)
- **Third-Party Dependencies**:
  - Google Cloud Managed Remote MCP endpoints (`container.googleapis.com/mcp`, `monitoring.googleapis.com/mcp`, `logging.googleapis.com/mcp`, `compute.googleapis.com/mcp`) over existing pure-Go Streamable HTTP transport.
  - Optional locally installed CLI binaries (`kubectl`, `gcloud`, `helm`, `istioctl`, `cilium`, `hubble`) invoked via stdlib `os/exec`.

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Zero arbitrary shell execution (`sh -c`, `bash -c`, pipes, subshells, redirections, command chaining are strictly forbidden).
  - Hard-block secret-reading CLI arguments (e.g., `kubectl get secret`, `gcloud auth print-access-token`, `gcloud secrets versions access`) and high-risk destructive MCP endpoints (`/delete-tools`).
  - `SafeProjection` + `redact.Scrubber` + exact OAuth2 Bearer token scrubbing MUST run on all local CLI stdout/stderr, MCP responses, HITL previews, `Ctrl-V` inspector payloads, and `audit.jsonl` entries before LLM ingestion or persistence.
  - `--readonly` and `observe` mode remain inviolable default read-only boundaries; `--airgapped` blocks all remote `*.googleapis.com/mcp` traffic and remote token refreshes with zero outbound dials.
- **Binary Budget & Architectural Firewalls**:
  - All 5 `.golangci.yml` `depguard` firewalls (`kaiscore_isolation`, `k8s_boundary`, `adk_genai_encapsulation`, `tui_boundary`, `cmd_boundary`) and `firewall_test.go` rules stay 100% intact.
  - Zero `cloud.google.com/go/*` SDKs or `helm.sh/helm/v3` added to `go.mod` / `kaiscore/go.mod`; static `CGO_ENABLED=0` `bin/kais-cli` MUST remain strictly `< 35 MiB` (`36,700,160` bytes; current baseline is `34.89 MiB` / `112 KiB` headroom, requiring lean pure-Go implementation and binary-budget discipline).
- **Performance**:
  - Lazy MCP discovery and token caching (no blocking network dials on TUI startup before first frame); bounded timeouts and output byte caps on every local CLI execution and MCP call.
- **Backward Compatibility**:
  - Existing `mcp.developerKnowledge` and user-configured `mcp.servers` schemas remain 100% backward compatible.
  - Non-GCP clusters and offline/airgapped workflows incur zero behavioral regressions or warning spam.
- **Out of Scope**:
  - Unrestricted interactive shell execution (`sh -c`) by the LLM (human interactive pod shells already exist via `Shift+S` / `kaiscore/pkg/remote`).
  - Destructive GKE `/delete-tools` endpoint exposure (full cluster / node-pool deletion).
  - Additional FinOps MCP servers (`recommender.googleapis.com/mcp`, `cloudbilling.googleapis.com/mcp`) as default-on endpoints (still configurable manually via `mcp.servers`).
  - Automatic `gcloud` binary installation or interactive browser OAuth login flows inside the TUI.

---

## 5. Open Questions & Assumptions

1. **Binary Size Budget (`112 KiB` remaining on `bin/kais-cli`)**: Because `bin/kais-cli` currently sits at `36,587,874` bytes (`34.89 MiB`), Stage 2 Design must keep GCP OAuth token acquisition pure-Go/stdlib + `gcloud` helper (avoiding heavy new module pulls) and audit symbol size if headroom tightens.
2. **Dynamic Endpoint Switching on `:policy` Toggle**: Confirm in Stage 2 whether GKE MCP maintains two lightweight lazy `streamableMCPToolset` instances (`/mcp/read-only` vs `/mcp`) selected dynamically by live `PolicyGate.EffectiveMode(ctx)` (matching `policyPatchToolset`'s zero-rebuild pattern) or re-resolves per turn.
3. **Context-Binding Safety for Local `kubectl` / `gcloud`**: Confirm in Stage 2 that `run_local_command` automatically pins `--context <activeContext>` on `kubectl` (and `--project <resolvedProject>` on `gcloud` when omitted) and rejects conflicting `--context` / `--kubeconfig` flags so the LLM cannot silently target a different cluster or project than the active workspace.
4. **Cloud Monitoring / Logging / Compute Mutating Tools**: Verify in Stage 2 which tools on `monitoring.googleapis.com/mcp`, `logging.googleapis.com/mcp`, and `compute.googleapis.com/mcp` are mutating vs read-only, and enforce the same HITL confirmation gate whenever a non-read-only MCP tool is invoked in `propose` mode.

---

## 6. Approval & Handover
- **Product Owner Review**: [x] Approved by @chuancc on 2026-12-09
- **Ready for Stage 2 (Design)**: `docs/specs/YYYY-MM-DD-local-cli-exec-and-gcp-default-mcps-design.md`
