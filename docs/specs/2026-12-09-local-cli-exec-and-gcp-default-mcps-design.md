---
slug: local-cli-exec-and-gcp-default-mcps
kind: spec
status: approved
parent: docs/intent/2026-12-09-local-cli-exec-and-gcp-default-mcps-intent.md
---

# Spec: Policy-Gated Local CLI Execution & Default Google Cloud Managed MCP Integration

**Linked Intent**: [`docs/intent/2026-12-09-local-cli-exec-and-gcp-default-mcps-intent.md`](../intent/2026-12-09-local-cli-exec-and-gcp-default-mcps-intent.md)  
**Author**: Antigravity (Stage 2 Design — Round 2 Hardened)  
**Date**: 2026-12-09  
**Status**: Approved (by @chuancc on 2026-12-09)

---

## 1. Overview & Scope

- **Summary**: Enable Kopilot (System 2) to execute allowlisted local SRE CLI commands (`kubectl`, `gcloud`, `helm`, `istioctl`, `cilium`, `hubble`) via direct `argv` invocation under a closed read-only/mutating grammar and policy-gated HITL approval; integrate Google Cloud's core 4-pack managed remote Streamable HTTP MCP servers (`gcp_gke`, `gcp_monitoring`, `gcp_logging`, `gcp_compute`) by default with zero-SDK OAuth2 authentication and policy-coupled HITL mutations; fix live `:policy` mid-session tool/instruction sync; and surface readiness in `kais doctor` (`9 -> 10` checks).
- **Target Users**: GKE and multi-cloud Kubernetes SREs, Platform Engineers, and Cloud Customer Engineers using `kais` TUI and `kais-cli`.
- **In Scope**:
  1. Direct-`argv` local CLI execution tool (`run_local_command`) with 6-binary allowlist, flag-aware parser, closed read-only verb allowlist, closed mutating verb allowlist (eliminating plugin RCE), hard-deny secret/file/tunnel rules, mandatory context/project pinning, minimal allowlisted subprocess env, bounded `32 KiB` scrubbed output, and HITL confirmation for mutating commands in `propose` / `auto-safe`.
  2. Default Google Cloud Managed Remote MCP 4-pack (`mcp.gcp`, default `mode: "auto"`):
     - `gcp_gke`: `https://container.googleapis.com/mcp/read-only` (`observe` / `--readonly`) and `https://container.googleapis.com/mcp` (`propose` / `auto-safe`, strictly excluding `/delete-tools`).
     - `gcp_monitoring`: `https://monitoring.googleapis.com/mcp`.
     - `gcp_logging`: `https://logging.googleapis.com/mcp`.
     - `gcp_compute`: `https://compute.googleapis.com/mcp`.
  3. Zero-SDK GCP OAuth2 Bearer token provider (reusing already-linked `cloud.google.com/go/auth/credentials` + local `gcloud` fallback, singleflight + `30s` negative auth cooldown, zero unsolicited IMDS/airgap dials) and dynamic `(endpoint, project)` session/header resolution with thread-safe dynamic exact-token redaction shared across MCP, `CallbackGuard`, `PolicyGate`, and `doctor`.
  4. Generalized ADK-Go v2 HITL confirmation bridge (`ConfirmKindPatch`, `ConfirmKindLocalCommand`, `ConfirmKindMCPCall`) with kind-aware TUI & `kais-cli` confirmation cards/outcome views, `CallbackGuard` generalization, `PolicyGate.RecordActionDecision`, single-use consumption, context/epoch/policy re-checks, and scrubbed `audit.jsonl` recording.
  5. Live `:policy` and `:ctx` synchronization across `policyPatchToolset`, `localExecToolset`, `gcpMCPToolset`, and `buildDynamicInstruction` (`liveCtx`/`livePolicy` unconditionally overriding stale `WorkspaceState` when `PolicyGate != nil`).
  6. `doctor` contract update (`9 -> 10` checks): GCP MCP readiness inside check #7 (`mcp-servers`, receiving resolved `activeCtx` from `checkKubeconfig`) and check #10 (`local-cli`, `exec.LookPath`-only).
- **Out of Scope**:
  - Unrestricted shell execution (`sh`, `bash`, pipes, redirections, command chaining).
  - Exposing GKE `/mcp/delete-tools` or destructive delete tools on any GCP MCP connector.
  - Default-on FinOps MCPs (`recommender.googleapis.com/mcp`, `cloudbilling.googleapis.com/mcp`).
  - Modifying user-configured `mcp.servers[].readOnly` (`"const": true` in `kaiscore/pkg/config/schema/kais.v1alpha1.json:155-220`, `readOnly` at line `190`, remains unchanged).
  - Interactive browser OAuth login flows or automatic installation of missing CLI binaries.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Policy-Gated Local CLI Execution (`run_local_command`)
**As a** Kubernetes SRE troubleshooting in `kais`  
**I want** Kopilot to run allowlisted local CLI commands directly with read-only auto-run and HITL approval for mutations  
**So that** I can inspect and remediate workloads without leaving `kais` while maintaining strict security boundaries.

#### Scenario 1.1: Read-only allowlisted CLI command auto-runs with pinned context and scrubbed output (Happy Path)
```gherkin
Given active kube context "gke_my-proj_us-central1_prod" in policy mode "observe"
And "kubectl" is available on PATH
When Kopilot invokes run_local_command with binary "kubectl" and args ["logs", "-n", "chaos-boss", "-l", "app=synthetic-prober", "--tail=20"]
Then kais parses the argv with the flag-aware "kubectl" validator and classifies it as read-only
And executes "kubectl" directly via exec.CommandContext (zero shell, Stdin=nil, minimal allowlisted env, pinned non-sensitive Dir) with "--context=gke_my-proj_us-central1_prod" injected
And returns ANSI-stripped, redacted stdout/stderr capped at 32 KiB each alongside exitCode and durationMs
And appends a "tool-read" record to audit.jsonl without pausing for HITL confirmation
```

#### Scenario 1.2: Mutating CLI command pauses for HITL in `propose` and fails closed in `observe` / `--readonly` (Unauthorized & Approval Flow)
```gherkin
Given active kube context "gke_my-proj_us-central1_prod"
When Kopilot invokes run_local_command with binary "kubectl" and args ["rollout", "restart", "deployment/api", "-n", "chaos-boss"]
Then in "observe" mode or under "--readonly" BeforeToolCallback and the tool handler return policy.DeniedError without executing the binary and record a "tool-denied" audit entry
And in "propose" mode kais stages a single-use PendingConfirmation of kind "local-command" (HasPDBBlocker=false) displaying the exact binary, pinned argv, active context, and timeoutSeconds (with zero spurious "tool-read" audit on Turn 1)
When the operator approves ([a] in TUI, or interactive [y] / scoped --yes in kais-cli) while context, ContextEpoch, and writable policy mode are unchanged
Then kais executes the Turn-1-pinned binary and argv verbatim, sets SkipSummarization=true, renders scrubbed stdout/stderr in the outcome ViewSpec (with ConfirmKind="local-command" and zero ":undo" rollback hint), and records an "applied" (exit 0) or "error" (non-zero CLI exit) audit entry visible in ":audit" as Rollbackable=false (Reason="no-snapshot")
When the operator rejects ([x]/[Esc] in TUI, or [n]/--no in kais-cli)
Then Turn 2 executes zero subprocesses, sets SkipSummarization=true, records "rejected" in audit.jsonl, and exits 0 in kais-cli
```

#### Scenario 1.3: Shell, file-read, secret-exfiltration, argv-shift, plugin, and context-escape attempts are hard-blocked (Boundary & Security Flow)
```gherkin
Given policy mode "propose" on active context "gke_my-proj_us-central1_prod"
When Kopilot invokes run_local_command with any of:
  | binary   | args                                                                    |
  | sh       | ["-c", "kubectl get pods"]                                              |
  | kubectl  | ["get", "--raw", "/api/v1/secrets"]                                     |
  | kubectl  | ["get", "pods", "-o", "go-template-file=/etc/passwd"]                   |
  | kubectl  | ["-n", "kube-system", "get", "po,secrets.v1.core"]                      |
  | kubectl  | ["get", "pods", "--cluster=other-cluster"]                              |
  | kubectl  | ["exec", "-it", "pod/api-0", "--", "/bin/sh"]                           |
  | kubectl  | ["my-custom-plugin", "arg1"]                                            |
  | kubectl  | ["delete", "pod", "coredns-0", "-n", "kube-system"]                     |
  | gcloud   | ["--flags-file=/etc/passwd", "container", "clusters", "list"]           |
  | gcloud   | ["beta", "auth", "print-access-token"]                                  |
  | gcloud   | ["config", "config-helper"]                                             |
  | gcloud   | ["compute", "instances", "create", "describe", "--project=other-proj"]  |
  | helm     | ["get", "values", "payments", "-n", "prod"]                             |
  | helm     | ["upgrade", "app", "chart", "--post-renderer=/tmp/pwn"]                 |
  | istioctl | ["analyze", "/etc/passwd"]                                              |
  | hubble   | ["observe", "--config=/etc/passwd"]                                     |
Then kais rejects the call before execution with a sanitized validation or policy error
And executes zero subprocesses
```

#### Scenario 1.4: Missing binary, timeout, or `--airgapped` network-CLI invocation degrades cleanly (Downstream Failure Flow)
```gherkin
Given "istioctl" is not installed on PATH
When Kopilot invokes run_local_command with binary "istioctl" and args ["analyze", "-n", "prod"]
Then kais returns a structured response with available=false and a concise hint for tool/MCP fallback
When a running allowlisted CLI exceeds timeoutSeconds (clamped to 1..60s, default 15s) or caller context is canceled
Then kais kills the entire process group (-pgid) and returns a sanitized timeout error
When "--airgapped" is enabled and Kopilot invokes "gcloud", remote "helm" URLs, or "hubble --server" with a non-loopback host
Then kais blocks execution with an airgap policy error without spawning any subprocess
```

---

### Story 2: Default Google Cloud Managed Remote MCP 4-Pack & Auto-Activation
**As a** GKE operator  
**I want** `kais` to auto-connect Google Cloud's GKE, Cloud Monitoring, Cloud Logging, and Compute Engine managed remote MCP servers when operating on GKE  
**So that** Kopilot can correlate GKE control-plane state, GMP GPU/TPU metrics, Cloud Audit Logs, and GCE node pools/quotas with zero manual configuration.

#### Scenario 2.1: Auto-activation on GKE context with dynamic project and redacted Bearer token (Happy Path)
```gherkin
Given default kais config (mcp.gcp.mode="auto"), "--airgapped" is false, and valid GCP ADC or gcloud credentials exist
And active kube context is "gke_my-proj_asia-southeast1_coda-omni"
When Kopilot runs a turn
Then kais lazily activates the 4 managed Streamable HTTP MCP connectors:
  | server         | observe endpoint                               | propose endpoint                      |
  | gcp_gke        | https://container.googleapis.com/mcp/read-only | https://container.googleapis.com/mcp  |
  | gcp_monitoring | https://monitoring.googleapis.com/mcp          | https://monitoring.googleapis.com/mcp |
  | gcp_logging    | https://logging.googleapis.com/mcp             | https://logging.googleapis.com/mcp    |
  | gcp_compute    | https://compute.googleapis.com/mcp             | https://compute.googleapis.com/mcp    |
And injects dynamic per-request "Authorization: Bearer <token>" and validated "X-Goog-User-Project: my-proj" headers
And registers every acquired/refreshed Bearer token in a thread-safe exact-secret redactor shared across MCP, CallbackGuard (Ctrl-V), PolicyGate (audit.jsonl), and doctor
```

#### Scenario 2.2: Silent skip on non-GCP clusters, ambient `GOOGLE_CLOUD_PROJECT`, `--airgapped`, or explicit opt-out (Isolation Flow)
```gherkin
Given active kube context is "kind-local" with default mcp.gcp.mode="auto" and no explicit mcp.gcp.project in kais.yaml (even if GOOGLE_CLOUD_PROJECT is exported in the shell)
Or "--airgapped" is true
Or kais.yaml sets mcp.gcp.mode="disabled"
When kais starts and Kopilot runs a turn
Then zero GCP MCP endpoints are dialed, zero gcloud subprocesses run, zero metadata.OnGCE() probes occur, and zero startup warnings are emitted
```

#### Scenario 2.3: Policy-coupled GKE/GCP MCP mutations require HITL in `propose`, stay read-only in `observe`, and sync live on `:policy` toggle
```gherkin
Given active GKE context "gke_my-proj_us-central1_prod" with default GCP MCPs active
When workspace policy is "observe" (or "--readonly" is set)
Then gcp_gke exposes only tools from "/mcp/read-only" and all 4 GCP MCP toolsets expose only tools matching the closed read-only verb classifier (never trusting ReadOnlyHint=true alone; blocking resize_*, insert_*, patch_*, update_*, create_*, and all destructive tools in both Tools() and BeforeToolCallback())
When the operator switches policy live to ":policy propose" in the same session
Then on the next Kopilot turn, buildDynamicInstruction emits live PolicyGate mode "policy: propose" (overriding any stale ws.PolicyMode) with a directive superseding prior observe-mode refusals
And gcp_gke delegates to "/mcp" (unconditionally hard-blocking all delete/destructive tools and never dialing "/mcp/delete-tools")
And invoking a non-destructive mutating GCP MCP tool stages a single-use PendingConfirmation of kind "mcp-call" (HasPDBBlocker=false) displaying server, endpoint, remote tool name, project, and ANSI-stripped scrubbed JSON arguments
And only executes the Turn-1-pinned remote MCP tools/call after explicit operator approval while latching the tool for Turn-2 dispatch and recording the outcome in audit.jsonl
```

#### Scenario 2.4: GCP MCP auth failure, 403 (`roles/mcp.toolUser`), or timeout degrades cleanly (Downstream Failure Flow)
```gherkin
Given default GCP MCPs are active on a GKE context
When GCP token acquisition fails once across the 4 connectors
Then gcpAuthProvider coalesces concurrent token requests via singleflight and caches a 30s negative cooldown so Turn 1 never stalls sequentially across all 4 connectors
When "container.googleapis.com/mcp" returns HTTP 403 or times out during lazy tools/list discovery
Then kais caches a 30s discovery cooldown for that connector, records a scrubbed warning with zero token bytes, returns 0 tools for that connector, and completes the turn using built-in tools and remaining healthy connectors
```

---

### Story 3: Multi-Cluster Switching, Confirmation Invalidation & `doctor` Diagnostics
**As an** operator switching across non-GCP and GKE clusters and checking readiness  
**I want** mid-session context switches to activate/deactivate GCP MCPs, re-key sessions, invalidate stale confirmations, and `kais doctor` to report local CLI and GCP MCP status  
**So that** no approved action ever targets the wrong cluster or project.

#### Scenario 3.1: Mid-session context switch (`kind-local` <-> `gke_proj-a` <-> `gke_proj-b`) re-keys MCP sessions and invalidates confirmations
```gherkin
Given a session started on "kind-local" with default mcp.gcp.mode="auto"
When the operator switches context to "gke_proj-a_us-central1_c1"
Then the lazily registered gcpMCPToolset activates on the next turn using "X-Goog-User-Project: proj-a" and dynamic Kopilot instructions include active GCP MCP hints
When a PendingConfirmation ("local-command" or "mcp-call") is staged for "gke_proj-a_us-central1_c1" and the operator switches context to "gke_proj-b_europe-west4_c2" (or switches policy to "observe")
Then the pending confirmation is invalidated and logged in audit.jsonl as "invalidated"
And subsequent GCP MCP calls reset MCP-Session-Id for the new (endpoint, "proj-b") key
When the operator switches back to "kind-local"
Then gcpMCPToolset returns 0 tools and fails closed on any stale GCP MCP invocation
```

#### Scenario 3.2: `kais doctor` (`9 -> 10` checks) reports GCP MCP posture and local CLI availability safely
```gherkin
Given an operator runs "kais doctor" or "kais-cli doctor"
Then check #7 ("mcp-servers") receives the resolved activeCtx from checkKubeconfig, performs a local-only GCP project and auth readiness check (zero live HTTP dials when non-GKE, "--airgapped", or mode="disabled"; DoctorStatusWarn rather than Fail on missing auth under mode="auto"; exact Bearer token scrubbing)
And check #10 ("local-cli", appended after #9 "accelerators") inspects the allowed binaries strictly via exec.LookPath (0 subprocesses): DoctorStatusSkip if localExec.enabled=false, DoctorStatusPass if >=1 binary is found, DoctorStatusWarn if 0 binaries are found (never DoctorStatusFail), noting "gcloud" as airgap-blocked under "--airgapped"
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  subgraph UI["TUI / CLI Layer (internal/tui, cmd/kais-tui, kaiscore/cmd/kais-cli)"]
    TUI["Bubble Tea v2 TUI\n(kind-aware ViewDiffConfirmation + [a]/[x])"]
    CLI["kais-cli\n(ask / diagnose --deep inline HITL + doctor)"]
  end

  subgraph Core["Pure-Go Engine & Policy (kaiscore/pkg/{engine,config,policy,orchestrator,doctor})"]
    Orch["Orchestrator\n(ActionConfirm + live :policy / :ctx sync)"]
    Gate["PolicyGate & AuditStore\n(RecordActionDecision + shared SecretRing)"]
    Doctor["Doctor (10 checks:\n#7 mcp-servers + activeCtx, #10 local-cli)"]
  end

  subgraph Agent["ADK-Go v2 Boundary (kaiscore/pkg/agent)"]
    RT["Runtime, ModelManager & CallbackGuard\n(managedGCPMCPTool + generalized HITL callbacks)"]
    HITL["Unified hitlBridge\n(patch | local-command | mcp-call)"]
    LocalExec["localExecToolset\n(run_local_command: 6 CLIs, flag-aware argv)"]
    GCPMCP["gcpMCPToolset (4-pack, lazy)\n(ro/rw switch + (endpoint,project) session key)"]
    GCPAuth["gcpAuthProvider\n(ADC + gcloud fallback, singleflight + 30s cooldown)"]
  end

  subgraph Ext["External Systems"]
    Bins["Local CLIs\n(kubectl, gcloud, helm, istioctl, cilium, hubble)"]
    GCP["Google Cloud Managed MCPs\n(container / monitoring / logging / compute.googleapis.com/mcp)"]
  end

  TUI --> Orch
  CLI --> Orch
  CLI --> Doctor
  Orch --> Gate
  Orch --> RT
  RT --> HITL
  RT --> LocalExec
  RT --> GCPMCP
  LocalExec --> HITL
  LocalExec --> Bins
  GCPMCP --> HITL
  GCPMCP --> GCPAuth
  GCPMCP --> GCP
  HITL --> Gate
```

### 3.2 Sequence Diagrams (Complex Flows)

#### 3.2.1 Mutating Local CLI / GCP MCP HITL Two-Turn Confirmation Flow

```mermaid
sequenceDiagram
  autonumber
  actor Operator
  participant UI as TUI / kais-cli
  participant Orch as Orchestrator
  participant RT as Runtime & CallbackGuard
  participant Tool as run_local_command / gcpMCPToolset
  participant HITL as Unified hitlBridge
  participant Gate as PolicyGate & AuditStore
  participant Target as Local CLI / GCP MCP

  Operator->>UI: Prompt in Policy: Propose
  UI->>Orch: Dispatch(ActionPrompt)
  Orch->>RT: Analyze(ctx, ws, query)
  RT->>Tool: Turn 1 mutating call (CLI argv or non-destructive GCP MCP call)
  RT->>Gate: BeforeToolCallback: CheckMutation(liveCtx, action) + !ReadOnly()
  alt Mode is observe or --readonly
    Gate-->>RT: DeniedError (0 execution, tool-denied audit)
    RT-->>UI: Refusal
  else Mode is propose or auto-safe
    Tool->>HITL: Stage single-use pending (Kind, pinned payload, context, ContextEpoch, functionCallID)
    Tool->>RT: ctx.RequestConfirmation(hint, scrubbedPayload)
    Note over RT: AfterToolCallback suppresses spurious tool-read on RequestedToolConfirmations > 0
    RT-->>Orch: DeepAnalysisResult(PendingConfirmation, ViewDiffConfirmation)
    Orch-->>UI: Render kind-aware confirmation card ([a]/[y] Approve, [x]/[n] Reject)
    Operator->>UI: Approve or Reject
    UI->>Orch: Dispatch(ActionConfirm)
    Orch->>RT: ConfirmPending(ctx, sessionID, decision)
    RT->>HITL: Consume single-use pending + verify liveCtx, ContextEpoch, livePolicy != observe, !ReadOnly()
    alt Rejected by operator
      RT->>Gate: RecordActionDecision(..., "rejected", ...)
      RT->>RT: resumeADKConfirmation(confirmed=false) [Turn-2 handler checks Confirmed==false -> 0 exec, SkipSummarization=true]
      RT-->>UI: Outcome ViewSpec (ConfirmOutcome="rejected", exit 0 in CLI)
    else Approved and context/epoch/policy valid
      RT->>HITL: Latch staged tool for Turn 2 + setTurn2(exec)
      RT->>Target: Turn-2 handler verifies Confirmed && currentTurn2()!=nil && live PolicyGate -> execute Turn-1-pinned payload
      Target-->>RT: Raw output (scrubbed + ANSI-stripped + <=32 KiB)
      RT->>Gate: RecordActionDecision(..., "applied" or "error", ...)
      RT-->>UI: Outcome ViewSpec (ConfirmKind preserved, SkipSummarization=true, scrubbed output in Narrative, no :undo hint)
    else Context, epoch, or policy drifted
      RT->>Gate: RecordActionDecision(..., "invalidated", ...)
      RT-->>UI: Outcome ViewSpec (ConfirmOutcome="invalidated", 0 execution)
    end
  end
```

#### 3.2.2 Lazy GCP MCP Activation, `(endpoint, project)` Session Keying & Policy Switching

```mermaid
sequenceDiagram
  autonumber
  participant RT as Agent Runtime (NewRuntime + buildDynamicInstruction)
  participant GM as gcpMCPToolset (registered lazily at startup)
  participant Auth as gcpAuthProvider (singleflight + 30s cooldown)
  participant Gate as PolicyGate
  participant RO as /mcp/read-only (GKE)
  participant RW as /mcp (GKE/Monitoring/Logging/Compute)

  RT->>GM: Tools(ctx) on each turn
  GM->>GM: Check !airgapped && mode != "disabled"
  GM->>Auth: ResolveProject(liveCtx, cfg)
  alt Airgapped OR mode="disabled" OR (mode="auto" and non-GKE without explicit mcp.gcp.project)
    GM-->>RT: Return nil tools (0 dials, 0 gcloud, 0 metadata.OnGCE, 0 warnings)
  else GCP active with validated project ID
    GM->>Gate: livePolicy = EffectiveMode(liveCtx)
    GM->>Auth: BearerToken(ctx) [singleflight -> guarded ADC file / GCE -> gcloud --quiet fallback]
    alt Auth unavailable (caches 30s negative cooldown)
      GM-->>RT: Return nil tools (silent in "auto", scrubbed warning in "enabled")
    else Token acquired (registered in shared exact-secret redactor)
      Note over GM: Reset MCP-Session-Id & tool cache whenever (endpoint, project) changes
      alt livePolicy == observe OR Gate.ReadOnly()
        GM->>RO: initialize + tools/list (dynamic Authorization + X-Goog-User-Project)
        RO-->>GM: Filter via closed read-only verb allowlist only
      else livePolicy == propose OR auto-safe
        GM->>RW: initialize + tools/list (dynamic Authorization + X-Goog-User-Project)
        RW-->>GM: Drop all destructive tools; expose read-only directly + non-destructive mutating via hitlBridge
      end
      GM-->>RT: Active []tool.Tool (dynamic hints injected by buildDynamicInstruction)
    end
  end
```

### 3.3 Data Models & Schemas

#### 3.3.1 Configuration Schema Additions (`kaiscore/pkg/config/schema/kais.v1alpha1.json`)

Additive optional properties inside existing `properties.mcp` (`kaiscore/pkg/config/schema/kais.v1alpha1.json:155-220`; existing `developerKnowledge` and `servers[].readOnly: {"const": true}` at line `190` remain unchanged) and a new top-level optional `localExec` property. Using `mode` (`"auto" | "enabled" | "disabled"`) avoids YAML boolean-vs-string parsing ambiguity:

```json
{
  "mcp": {
    "properties": {
      "gcp": {
        "type": "object",
        "additionalProperties": false,
        "properties": {
          "mode": { "type": "string", "enum": ["auto", "enabled", "disabled"], "default": "auto" },
          "project": { "type": "string", "pattern": "^[a-z][a-z0-9-]{4,28}[a-z0-9]$" },
          "services": {
            "type": "array",
            "items": { "type": "string", "enum": ["gke", "monitoring", "logging", "compute"] },
            "uniqueItems": true
          },
          "timeoutSeconds": { "type": "integer", "minimum": 1, "maximum": 60, "default": 15 }
        }
      }
    }
  },
  "localExec": {
    "type": "object",
    "additionalProperties": false,
    "properties": {
      "enabled": { "type": "boolean", "default": true },
      "allowedBinaries": {
        "type": "array",
        "items": { "type": "string", "enum": ["kubectl", "gcloud", "helm", "istioctl", "cilium", "hubble"] },
        "uniqueItems": true
      },
      "timeoutSeconds": { "type": "integer", "minimum": 1, "maximum": 60, "default": 15 }
    }
  }
}
```

#### 3.3.2 Public Go Contracts

- **`kaiscore/pkg/engine/contracts.go`**:
  - `ConfirmationKind` string enum: `ConfirmKindPatch = "patch"` (empty string defaults to `"patch"`), `ConfirmKindLocalCommand = "local-command"`, `ConfirmKindMCPCall = "mcp-call"`.
  - Additive fields on `PendingConfirmation` (`contracts.go:611-622`):
    - `Kind ConfirmationKind` (`json:"kind,omitempty"`)
    - `CommandPreview string` (`json:"commandPreview,omitempty"`)
    - `TimeoutSeconds int` (`json:"timeoutSeconds,omitempty"`)
    - `MCPServer string` (`json:"mcpServer,omitempty"`)
    - `MCPEndpoint string` (`json:"mcpEndpoint,omitempty"`)
    - `MCPTool string` (`json:"mcpTool,omitempty"`)
    - `GCPProject string` (`json:"gcpProject,omitempty"`)
    - `ArgsSummary string` (`json:"argsSummary,omitempty"`)
  - Additive field on `ViewSpec` (`contracts.go:766-793`):
    - `ConfirmKind ConfirmationKind` (`json:"confirmKind,omitempty"`) — preserved on completed/rejected/error outcome views after `PendingConfirmation` is cleared.
- **`kaiscore/pkg/config/config.go` & `loader.go`**:
  - `GCPMCPModeAuto = "auto"`, `GCPMCPModeEnabled = "enabled"`, `GCPMCPModeDisabled = "disabled"`.
  - `GCPMCPConfig` (`Mode string`, `Project string`, `Services []string`, `TimeoutSeconds int`) attached as `MCPConfig.GCP` (defaults: `Mode: "auto"`, `Services: ["gke", "monitoring", "logging", "compute"]`, `TimeoutSeconds: 15`).
  - `LocalExecConfig` (`Enabled bool`, `AllowedBinaries []string`, `TimeoutSeconds int`) attached as `Config.LocalExec` (defaults: `Enabled: true`, `AllowedBinaries: ["kubectl", "gcloud", "helm", "istioctl", "cilium", "hubble"]`, `TimeoutSeconds: 15`).
  - Reserve the exact 4 managed connector names and their hyphenated twins (`gcp_gke`, `gcp-gke`, `gcp_monitoring`, `gcp-monitoring`, `gcp_logging`, `gcp-logging`, `gcp_compute`, `gcp-compute`) in `mcp.servers` (`loader.go:373`, `mcp.go:113`) alongside `devknowledge` (preserving user-configured `gcp-*` names like `gcp-docs-local`, `gcp-billing`, `gcp-recommender`); keep `MCPPresetGCP*` strictly internal/managed (not permitted in `kais.v1alpha1.json` `mcp.servers[].preset`).
- **`kaiscore/pkg/policy/gate.go` & `audit.go`**:
  - Add `Gate.RecordActionDecision(ctxName, action string, target engine.ResourceRef, detail, modelName, decision, reason string) (*AuditRecord, error)` supporting `Decision` in `{"proposed", "applied", "rejected", "denied", "invalidated", "error"}` and inline/exact-secret scrubbing.
  - `AuditRecord.Action` uses `"local-exec:<binary>"` and `"mcp-call:<server>/<tool>"`.
  - Applied/rejected/denied/invalidated/error non-patch records remain visible in `:audit` (`ListUndoable`) with `Rollbackable: false, Reason: "no-snapshot"` (matching `tier0_ops_test.go:256-285`), while `UndoForContext` rejects them (`PreApplyYAML == ""`) and `"proposed"` remains filtered out at `gate.go:629`.
- **`kaiscore/pkg/redact`**:
  - Provide a concurrency-safe (`sync.RWMutex`) bounded exact-secret ring (retaining active + recently rotated Bearer tokens) attachable to `redact.Scrubber` so `mcpSecretRedactor`, `CallbackGuard`, `PolicyGate`, and `doctor` all scrub dynamically refreshed tokens across every output/error/payload/audit path.
- **`kaiscore/pkg/agent/runtime.go` & `manager.go`**:
  - Add `LocalExecConfig config.LocalExecConfig` and `KubeconfigPath string` to BOTH `RuntimeConfig` (`runtime.go:34-52`) and `ModelManagerConfig` (`manager.go:20-35`, forwarded in `runtimeConfigForProfile`, `manager.go:156-176`), wired from `cmd/kais-tui/root.go:290-301` and `kaiscore/cmd/kais-cli/root.go:257-271`.
  - `buildDynamicInstruction` (`runtime.go:148-164`): when `PolicyGate != nil`, `livePolicy` and `liveCtx` unconditionally take precedence over `ws.PolicyMode` and `ws.ClusterContext`; emit active GCP MCP hints dynamically based on live context eligibility; when `livePolicy != engine.PolicyObserve`, include an explicit directive superseding earlier observe-mode refusals in the session history.
- **TUI & `kais-cli` Confirmation Contracts (`internal/tui/views.go`, `internal/tui/model.go`, `kaiscore/cmd/kais-cli/{root.go,format.go}`)**:
  - `HasPDBBlocker` is unconditionally `false` for `ConfirmKindLocalCommand` and `ConfirmKindMCPCall`; `Force` is ignored/disabled for non-patch kinds.
  - `prepareDiffConfirmation`, `diffPolicyBanner`, `diffOutcomeFooter`, `formatDiffOutcomeLine`, `extractDiffMetadataCopy`/`extractDiffViewCopy`, `writeCLIPrompt`, `renderViewTable`, and `renderViewMarkdown` switch on `PendingConfirmation.Kind` / `ViewSpec.ConfirmKind`:
    - Pending `local-command`: renders binary, pinned argv, context, timeout (`[a] Run Command`, `[x / Esc] Reject`).
    - Pending `mcp-call`: renders server, endpoint, remote tool, project, scrubbed JSON args (`[a] Execute MCP Tool`, `[x / Esc] Reject`).
    - Outcome views (`PendingConfirmation == nil`): render ANSI-stripped scrubbed `view.Narrative` (never `"Diff preview unavailable (nil patch preview)."`), handle `case "error":` explicitly with error styling and non-zero exit in `kais-cli` (`checkConfirmExitError`), keep `"rejected"` exit `0`, and emit `:undo` hints ONLY when `ConfirmKind == ConfirmKindPatch`.
  - `kais-cli` `--yes` scoping (`handleCLIPendingConfirmation`): for `ConfirmKindPatch` keeps existing namespace check; for `ConfirmKindLocalCommand` verifies explicit `-n`/`--namespace` arg matches CLI `-n` if CLI `-n` is set (fail closed on mismatch); for `ConfirmKindMCPCall` allows `--yes` when CLI `-n` is omitted and fails closed if CLI `-n` is set and does not match an explicit `namespace` arg.
- **`kaiscore/pkg/doctor/doctor.go`**:
  - Canonical check count updates from `9 -> 10` (appending `#10 local-cli` after `#9 accelerators`); update the 3 hardcoded 9-check tests (`doctor_test.go`, `cmd/kais-tui/root_test.go`, `kaiscore/cmd/kais-cli/cli_test.go`).
  - `checkKubeconfig` returns resolved `activeCtx` into `checkMCPServers` (#7), which performs a bounded local-only GCP project + auth readiness check (zero HTTP dials/subprocesses under `--airgapped`, `mode="disabled"`, or non-GKE `mode="auto"`; `DoctorStatusWarn` rather than `Fail` on missing auth under `mode="auto"`; scrubs any acquired token via the exact-secret ring).
  - Check #10 (`local-cli`) inspects `cfg.LocalExec.AllowedBinaries` strictly via `exec.LookPath` (`0` subprocesses): `skip` when `localExec.enabled == false`, `pass` when `>= 1` binary found, `warn` when `0` found (never `fail`), annotating `gcloud` as airgap-blocked under `--airgapped`.

### 3.4 Tool, Callback & Security Contracts

#### 3.4.1 `run_local_command` Contract (`kaiscore/pkg/agent/local_exec.go`)

- **Input**: `{ "binary": string, "args": []string, "timeoutSeconds"?: int }` (registered in `kaiscore/pkg/agent` and advertised in `system2ToolNames` in `kaiscore/pkg/orchestrator/orchestrator.go:33-38` alongside patch tools).
- **Flag-Aware Argv Parser & Pinning**:
  - Allowed binaries: intersection of `{kubectl, gcloud, helm, istioctl, cilium, hubble}` and `cfg.LocalExec.AllowedBinaries` (no `/`, `\`, or `..`).
  - Parse arguments with a per-binary flag-aware grammar supporting only allowlisted global flags with exact arity before the subcommand verb; reject `--` before verb, empty `args`, `len(args) > 64`, any arg `> 4096` bytes, `NUL`/control chars, and `<REDACTED` placeholders in mutating calls.
  - Mandatory context/project pinning:
    - `kubectl`: fail closed if `activeContext == ""`; inject `--context=<activeContext>` (and `--kubeconfig=<path>` if configured); reject `--context`, `--kubeconfig`, `--cluster`, `--user`, `--server`, `-s`, `--token`, `--username`, `--password`, `--client-certificate`, `--client-key`, `--certificate-authority`, `--tls-server-name`, `--insecure-skip-tls-verify`, `--as`, `--as-group`, `--as-uid`, `--as-user-extra`, `--cache-dir`.
    - `gcloud`: inject `--quiet` and (when project resolved) `--project=<project>`; reject `--project` / `--billing-project` (if differing from resolved project), `--account`, `--impersonate-service-account`, `--access-token-file`, `--configuration`; strip `alpha`/`beta` track tokens before command classification; blocked completely under `--airgapped`.
    - `helm`: fail closed if `activeContext == ""`; inject `--kube-context=<activeContext>` (and `--kubeconfig=<path>` if configured); reject `--kube-context`, `--kubeconfig`, `--kube-token`, `--kube-apiserver`, `--kube-as-user`, `--kube-as-group`, `--kube-ca-file`, `--kube-insecure-skip-tls-verify`, `--kube-tls-server-name`; block remote `http://`/`https://`/`oci://` chart URLs under `--airgapped`.
    - `istioctl` / `cilium`: fail closed if `activeContext == ""`; inject `--context=<activeContext>`; reject `--context`, `--kubeconfig`, `-c` (`istioctl`).
    - `hubble`: reject `--config` and block non-loopback `--server` under `--airgapped`.
- **Hard-Deny Rules (Blocked in ALL Policy Modes)**:
  - Local file reads / verbose token dumps / RCE hooks: `--raw`, `-v`/`--v`, `go-template-file`, `jsonpath-file`, `custom-columns-file`, `--template`, `--from-file`, `--from-env-file`, `--filename`/`-f`, `--kustomize`/`-k`, `--flags-file`, `--log-http`, `--verbosity=debug`, `--show-log`, `--run-diagnostics`, `--values`, `--set-file`, `--post-renderer`, `--repository-config`, `--registry-config`, `--config` (on `hubble`), `@<path>` file-expansion args, and local file paths on `istioctl analyze` / `helm show`.
  - Secret, credential, tunnel, and protected-resource blocks:
    - `kubectl`: normalize every resource token (split `,` and `/`, strip `.v1*` group/version suffixes, lowercase) and block `secret`/`secrets` across ALL verbs; block `config`, `run`, `create token`, `exec`, `attach`, `debug`, `cp`, `proxy`, `port-forward`, `plugin`, `krew`; block `delete` targeting `kube-system`, `kube-public`, or `kube-node-lease` (matching `policy/gate.go:456-473`).
    - `gcloud`: block `auth`, `secrets`, `kms`, `config`, `iam service-accounts keys`, `compute ssh`/`scp`/`start-iap-tunnel`, `container clusters get-credentials`, `projects delete`, `container clusters delete`, `container node-pools delete`, `compute instances delete`.
    - `helm`: block `get values`, `get all`, `get manifest`, `get hooks`, `plugin`, `env`.
    - `istioctl` / `cilium` / `hubble`: block `install`, `uninstall`, `proxy`, `proxy-config secret`, `port-forward`, `dashboard`.
- **Closed Read-Only & Closed Mutating Verb Allowlists (Unknown Verbs / Plugins Fail Closed)**:
  - **Read-only (auto-run)**:
    - `kubectl`: `get`, `describe`, `logs`, `top`, `events`, `explain`, `api-resources`, `api-versions`, `cluster-info`, `version`, `diff`, `auth can-i`, `rollout status`, `rollout history`.
    - `gcloud`: closed `(group..., verb)` allowlist covering `container {clusters,node-pools,operations,subnets} {list,describe}`, `compute {instances,instance-groups,zones,regions,networks,subnetworks,firewall-rules,routers,forwarding-rules,backend-services,target-pools,disks,addresses,tpus} {list,describe}`, `logging {read,logs list,sinks list}`, `monitoring {policies,dashboards,uptime,channels} {list,describe}`, `projects describe`, `services list`, `version`, `info` (without `--show-log`/`--run-diagnostics`).
    - `helm`: `list`, `ls`, `status`, `history`, `get notes`, `get metadata`, `show chart`, `show readme`, `version`, `repo list`.
    - `istioctl`: `analyze` (cluster-only, zero file args), `proxy-status`, `ps`, `version`, `verify-install`, `describe`, `authz check`.
    - `cilium`: `status`, `version`, `clustermesh status`.
    - `hubble`: `status`, `observe`, `list`, `version`.
  - **Mutating (blocked in `observe`/`--readonly`; HITL-required in `propose`/`auto-safe`)**:
    - `kubectl`: `scale`, `rollout restart`, `rollout undo`, `rollout pause`, `rollout resume`, `cordon`, `uncordon`, `drain`, `taint`, `label`, `annotate`, `set image`, `set resources`, `set env`, `patch`, `delete` (non-secret, non-protected namespace).
    - `gcloud`: `container clusters update`, `container clusters resize`, `container clusters upgrade`, `container node-pools update`, `container node-pools create`, `container node-pools rollback`, `compute instance-groups managed resize`.
    - `helm`: `rollback`, `upgrade` (without `--values`/`-f`/`--set-file`/`--post-renderer`).
    - Any subcommand outside both closed allowlists (including `kubectl-*` or `helm` plugins) is rejected fail-closed.
- **Process Isolation & Env**:
  - `cmd.Stdin = nil`, `cmd.Dir = os.TempDir()`, `SysProcAttr{Setpgid: true}` with `-pgid` kill on timeout/cancel.
  - Subprocess env built from an explicit minimal allowlist: `PATH`, `HOME`, `USER`, `TMPDIR`, `LANG`, `LC_ALL`, `TZ`, `NO_COLOR=1`, `TERM=dumb`, plus `KUBECONFIG` (if configured) for K8s CLIs and `CLOUDSDK_CONFIG`/`XDG_CONFIG_HOME`/`GOOGLE_APPLICATION_CREDENTIALS` for `gcloud` (stripping ALL AI API keys, MCP credentials, `KUBECTL_EXTERNAL_DIFF`, `HELM_*`, `CLOUDSDK_AUTH_*`, `LD_*`/`DYLD_*`, `PYTHON*`, `AWS_*`/`AZURE_*`/`VAULT_*`).
  - Output: `{ "available": bool, "binary": string, "exitCode": int, "readOnly": bool, "stdout": string, "stderr": string, "truncated": bool, "durationMs": int64 }` (`<= 32 KiB` per stream, ANSI-stripped and scrubbed).

#### 3.4.2 Default GCP Managed MCP, Auth & `CallbackGuard` Contract (`kaiscore/pkg/agent/{gcp_mcp.go,gcp_auth.go,callbacks.go}`)

- **Lazy Registration & Activation**:
  - Register `gcpMCPToolset` lazily in `NewRuntime` whenever `!cfg.Airgapped && cfg.MCP.GCP.Mode != "disabled"`, enabling seamless mid-session activation when switching `kind-local -> gke_*`.
  - Under `mode: "auto"`, activate ONLY when active context matches `^gke_([a-z][a-z0-9-]{4,28}[a-z0-9])_[^_]+_.+$` OR explicit `cfg.MCP.GCP.Project` is set in `kais.yaml`.
  - Project resolution order (all candidates validated against `^[a-z][a-z0-9-]{4,28}[a-z0-9]$` and `!hasCRLFNUL`; short-circuited when `airgapped == true`):
    1. `cfg.MCP.GCP.Project`
    2. GKE context capture group 1
    3. `GOOGLE_CLOUD_PROJECT`, then `CLOUDSDK_CORE_PROJECT` (consulted only when `mode == "enabled"` or active context is GKE)
    4. Cached `gcloud config get-value core/project --quiet` (`2s` timeout, `Stdin=nil`, minimal allowlisted env; consulted only when `mode == "enabled"` and Steps 1–3 empty)
- **Hardened Zero-SDK Token Acquisition (`gcpAuthProvider`)**:
  - Unconditionally disabled when `airgapped == true` (`0` dials, `0` subprocesses, `0` `metadata.OnGCE()`).
  - Shared singleflight + `30s` negative failure cooldown across all 4 GCP connectors; cached tokens refresh `3m45s` before expiry.
  - Acquisition order:
    1. Local ADC regular non-symlink file (`GOOGLE_APPLICATION_CREDENTIALS` or `~/.config/gcloud/application_default_credentials.json`) read once into memory and passed via `DetectOptions.CredentialsJSON` after validating type (`authorized_user` or `service_account`), `universe_domain` (`""` or `"googleapis.com"`), and `token_uri` (empty or Google-only `https://oauth2.googleapis.com/` / `https://sts.googleapis.com/` for `authorized_user`; Google-only required for `service_account`), resolved via already-linked `cloud.google.com/go/auth/credentials.DetectDefault` with a hardened no-redirect, dial-guarded `DetectOptions.Client`.
    2. Local `gcloud auth application-default print-access-token --quiet` -> `gcloud auth print-access-token --quiet` (`3s` timeout, `Stdin=nil`, explicit minimal env: `PATH`, `HOME`, `TMPDIR`, `LANG`, `LC_ALL`, `TZ`, `XDG_CONFIG_HOME`, `CLOUDSDK_CONFIG`, `GOOGLE_APPLICATION_CREDENTIALS`).
    3. GCE workload metadata via `cloud.google.com/go/compute/metadata` ONLY when `GCE_METADATA_HOST` is unset and no local ADC/`gcloud` succeeded (never dialed on non-GCE workstations when ADC/`gcloud` is used, never dialed under `--airgapped`).
  - `Close()` MUST never refresh tokens or spawn `gcloud`.
- **Closed Read-Only vs. Mutating vs. Destructive Classification for Managed GCP MCP Tools**:
  - **Destructive (hard-blocked in ALL modes; never exposed or callable)**: `annotations.DestructiveHint == true` OR untruncated remote name contains any destructive token (`delete`, `destroy`, `remove`, `purge`, `wipe`, `drop`, `reset`, `terminate`, `revoke`, `abandon`, `recreate`, `decommission`, `deregister`, `truncate`, `evict`, `kill`, `flush`, `clear`).
  - **Read-Only (auto-runs in all modes)**: passes ALL 4 checks: (1) not destructive, (2) `isUnsafeMCPToolForPreset == false` (also adding `resize`, `insert`, `alter`, `grant`, `revoke`, `attach`, `detach`, `recreate`, `repair`, `rotate`, `migrate`, `abandon` to `unsafeMCPToolTokens`), (3) `annotations.ReadOnlyHint` is NOT `false` (`ReadOnlyHint == true` NEVER overrides verb classification), AND (4) leading action verb is in the closed allowlist (`list`, `get`, `describe`, `query`, `read`, `search`, `fetch`, `diagnose`, `check`, `inspect`, `show`, `view`, `explain`, `count`, `summarize`, `validate`, `analyze`, `preview`, `diff`, `status`, `history`, `aggregate`, `lookup`, `resolve`).
  - **Mutating (non-destructive)**: all remaining non-destructive tools fail closed to Mutating — hidden and `DeniedError`-blocked in `observe` / `--readonly`; exposed in `propose` / `auto-safe` strictly through `hitlBridge` (`ConfirmKindMCPCall`) with `<REDACTED` placeholder rejection and ANSI-stripped previews (remote tool descriptions capped at `1 KiB`, schemas at `8 KiB`).
- **`CallbackGuard` Contract (`kaiscore/pkg/agent/callbacks.go`)**:
  - `BeforeToolCallback`: recognize an unforgeable package-private `managedGCPMCPTool` interface (using untruncated `mcpRemoteName()`) that hard-blocks destructive tools in all modes, allows closed read-only tools, and enforces `PolicyGate.CheckMutation(liveCtx, t.Name())` + `!ReadOnly()` for non-destructive mutating tools; keep ALL user `mcp.servers[]` and `extractMCPToolSegment` fallbacks unconditionally read-only. Also classify `run_local_command` args in `BeforeToolCallback` so mutating CLI calls fail closed with `tool-denied` before Turn 1 or Turn 2 execution.
  - `AfterToolCallback`: generalize Turn-1 pause audit suppression (`len(RequestedToolConfirmations) > 0`) and Turn-2 `SkipSummarization = true` (`ToolConfirmation() != nil`) to ALL `hitlBridge`-paused tools.
  - `scrubViewSpec`: scrub `CommandPreview`, `MCPServer`, `MCPEndpoint`, `MCPTool`, `GCPProject`, and `ArgsSummary` on `PendingConfirmation` and strip ANSI escape sequences.

---

## 4. Alternatives Considered

| Decision | Chosen Approach | Rejected Alternative(s) | Why Chosen |
| :--- | :--- | :--- | :--- |
| **Local CLI execution model** | Flag-aware 6-binary direct `argv` execution with closed read-only and closed mutating verb allowlists + HITL for mutations | Unrestricted `sh -c`, or open mutating fallback permitting arbitrary plugins | Eliminates shell injection, local file reads, arbitrary `kubectl-*`/`helm` plugin RCE, and context spoofing while keeping read-only triage zero-friction. |
| **GCP OAuth2 token acquisition** | Reuse already-linked `cloud.google.com/go/auth/credentials` + local `gcloud --quiet` fallback with singleflight + `30s` cooldown (`0` new modules) | Import `cloud.google.com/go/container` / `monitoring` / `logging` client SDKs | Preserves the strict `< 35 MiB` static `CGO_ENABLED=0` `bin/kais-cli` binary budget (currently `34.89 MiB`, `109.65 KiB` headroom) and firewall rules. |
| **GCP MCP YAML enable key** | `mcp.gcp.mode: "auto" \| "enabled" \| "disabled"` | `mcp.gcp.enabled: "auto" \| "true" \| "false"` | Eliminates YAML `enabled: true`/`false` boolean-vs-string JSON Schema validation failure. |
| **Mutating GCP MCP & CLI confirmation** | Generalize ADK-Go v2 `hitlBridge` (`ConfirmKindPatch \| ConfirmKindLocalCommand \| ConfirmKindMCPCall`) + `ViewSpec.ConfirmKind` + `PolicyGate.RecordActionDecision` | Separate confirmation modals or bypassing HITL in `propose` | Reuses single-use consumption, `ContextEpoch` drift invalidation, `SkipSummarization=true`, TUI `[a]`/`[x]` UX, and `:audit` visibility cleanly. |
| **GKE MCP read-only vs mutating endpoint** | Lazy dynamic delegation in `gcpMCPToolset` between `/mcp/read-only` (`observe`/`--readonly`) and `/mcp` (`propose`/`auto-safe`), never `/delete-tools`, keyed by `(endpoint, project)` | Static startup-only registration or rebuilding `Runtime` on every `:policy` / `:ctx` switch | Enables zero-latency `:policy` and `:ctx` transitions (including `kind-local -> gke_*`) with server- and client-layer defense in depth. |

---

## 5. Policy, Security & Quality Constraints

- [ ] **Architectural Firewalls**: Zero `k8s.io/*` outside `kaiscore/pkg/{k8s,remote}`; zero `adk`/`genai` outside `kaiscore/pkg/agent/**`; zero `derailed`/`charm*` in `kaiscore/**`; zero `pkg/agent <-> pkg/orchestrator` or `pkg/orchestrator -> pkg/doctor` cycles.
- [ ] **Binary Budget (`109.65 KiB` current headroom)**: Zero new external modules in `go.mod` / `kaiscore/go.mod`; static `CGO_ENABLED=0` `bin/kais-cli` stays strictly `< 36,700,160` bytes (`35 MiB`) across both `darwin/arm64` (`make build-cli`) and `linux/amd64`.
- [ ] **Zero Secret / Token Leaks**: Thread-safe exact-secret ring + `redact.Scrubber` + `SanitizeURLsInText` + ANSI stripping across CLI stdout/stderr, MCP responses, errors, HITL previews, `Ctrl-V`, `doctor`, and `audit.jsonl`; minimal allowlisted subprocess env.
- [ ] **Eval Hygiene**: Non-test `kaiscore/pkg/agent/*.go` files MUST NOT contain the literal substring forbidden by `eval-phase4-2-agent-mcp` (`evals/eval-config.json:259-276`), and `kais.v1alpha1.json` keeps `mcp.servers[].readOnly: {"const": true}`.
- [ ] **Fail-Closed Policy & Airgap**: `observe` / `--readonly` blocks all mutating local CLIs and all mutating MCP tools; `--airgapped` blocks all `*.googleapis.com/mcp` dials, GCP auth/metadata probes, `gcloud` execution, remote `helm` URLs, and non-loopback `hubble --server`.
- [ ] **Live `:policy` & `:ctx` Synchronization**: Switching `:policy` or `:ctx` immediately updates toolsets, `(endpoint, project)` sessions, `buildDynamicInstruction`, and invalidates stale pending confirmations.

---

## 6. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by 3-skeptic `spec-validator` panel (Round 2: Skeptic 1 PASS `0/3/0`, Skeptic 3 PASS `0/3/0`, Skeptic 2 Round 1 B1–B7 resolved + R2-B1/R2-I1 folded cleanly -> `0` confirmed Blockers, Round ≤ 3 per `REVIEW.md`; 6 Plan Carry-Over tests queued for Stage 2b Plan)
- **Sign-off**: [x] Tech Lead / Architect approval on 2026-12-09
- **Ready for Stage 3 (Build)**: `docs/plans/YYYY-MM-DD-local-cli-exec-and-gcp-default-mcps-plan.md`
