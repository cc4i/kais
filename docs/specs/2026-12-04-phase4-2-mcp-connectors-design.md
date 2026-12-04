---
slug: phase4-2-mcp-connectors
kind: spec
status: approved
parent: docs/intent/2026-12-03-phase4-2-mcp-connectors-intent.md
---

# Spec: Phase 4.2 — Optional Read-Only ADK MCP Connectors & Local `stdio` Transport

**Linked Intent**: [`docs/intent/2026-12-03-phase4-2-mcp-connectors-intent.md`](../intent/2026-12-03-phase4-2-mcp-connectors-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-04  
**Status**: Approved

---

## 1. Overview & Scope

- **Summary**: Extends `kaiscore/pkg/config`, `kaiscore/pkg/agent`, `kaiscore/pkg/orchestrator`, `kaiscore/cmd/kais-cli`, `cmd/kais-tui`, and `internal/tui` so Kopilot can connect optional, strictly read-only SRE/GitOps MCP servers (`custom`, `prometheus`, `loki`, `argocd`, `pagerduty`) over hardened Streamable HTTP or pure-Go local `stdio` JSON-RPC 2.0 subprocesses, with deterministic tool namespacing, shared credential isolation, dual-layer read-only enforcement, scrubbed warning surfacing, and clean process-group teardown on `Runtime.Close()`.
- **Target Users**: Kubernetes SREs connecting Prometheus, Loki, ArgoCD, PagerDuty, or custom read-only MCP servers to Kopilot in `kais` TUI or `kais-cli`.
- **In Scope**:
  - Extended `mcp.servers[]` schema (`preset`, `transport`, `command`, `args`, `envFrom`, `authPrefix`, `timeoutSeconds`) and fail-closed validation (`readOnly: false` rejection, HTTP/stdio transport exclusivity, `http`/`https` scheme + no-userinfo URL validation, duplicate/reserved/empty sanitized server name rejection, canonical header/CRLF/framing/protocol-header checks, shared `envFrom` + HTTP credential denylist, and `--airgapped` host + cloud-metadata + dial-time IP checks) in `kaiscore/pkg/config` (`config.go:67-81`, `loader.go:250-283,293-319,387-405`, `schema/kais.v1alpha1.json:64-98`).
  - Pure-Go line-delimited JSON-RPC 2.0 `stdio` MCP client (toolset-owned subprocess lifetime via `exec.Command`, Unix `//go:build unix` `Setpgid` process-group teardown with `!unix` fallback, strict JSON-RPC `id` dispatch, `4 MiB` stdout line cap, continuous `4 KiB` per-line-scrubbed stderr ring, single `cmd.Wait()` owner, cancellation via `notifications/cancelled`) alongside hardened Streamable HTTP MCP client (cloned per-toolset `*http.Client` with `Timeout=0`, strict same-origin redirect guard, dial-time airgap/metadata IP guard, HTTP 404 session re-init, streaming SSE `id` matching, best-effort `DELETE` on `Close()`) in `kaiscore/pkg/agent` (`mcp.go:41-490`, `runtime.go:46-361`, `callbacks.go:280-344`, `session_jsonl.go:244-318`).
  - Deterministic tool namespacing (`devknowledge_<tool>` preserved per `mcp.go:226`; `mcp_<server>__<tool>` for user servers; uniform 64-char hash cap), internal MCP tool metadata inspected by `BeforeToolCallback` (`callbacks.go:287-301`) using untruncated `remoteName` + MCP `ToolAnnotations`, and scrub-before-truncate secret redaction (including exact-value redaction of each toolset's own resolved secrets).
  - Scrubbed warning surfacing (`Runtime.StartupWarnings()`, `Runtime.MCPWarnings()`, additive `engine.DeepAnalysisResult.Warnings` and `engine.ViewSpec.Warnings`), CLI `stderr`, TUI `StartupNotice` and narrative-only AI turn handling (`internal/tui/model.go:670-696`), `Runtime.Close()` lifecycle wiring (`kaiscore/cmd/kais-cli/root.go:99-180`, `cmd/kais-tui/root.go:99-214`), and `SIGINT`/`SIGTERM` signal-context cancellation (`kaiscore/cmd/kais-cli/main.go:19-30`, `cmd/kais-tui/main.go:19-30`).
- **Out of Scope**:
  - Audit sanitization and `kais undo` (`Milestone 005.1`, shipped).
  - ADK HITL remediation (`apply_resource_patch`), PDB guards, and 60s rollout watch (`Milestone 005.3`).
  - Mutating MCP tools (`readOnly: false` is unsupported in Phase 4) or `kais mcp` server mode.
  - Any new dependencies in `go.mod` / `kaiscore/go.mod` or edits under `reference/k9s/`.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Schema-Validated Dual-Transport & Preset MCP Configuration

**As a** platform engineer  
**I want** `kais.yaml` to validate HTTP and `stdio` MCP server definitions, presets, auth headers, credential env allowlists, and `--airgapped` boundaries at load time  
**So that** misconfigured, mutating, or credential-leaking MCP definitions fail fast before Kopilot starts.

#### Scenario 1.1: Valid HTTP presets and local `stdio` servers load cleanly with safe preset defaults
```gherkin
Given a kais.yaml declaring an HTTP "pagerduty" preset server with url and apiKeyEnv (omitting apiKeyHeader and authPrefix) and a "stdio" "prometheus" preset server with command, args, and envFrom ["PROMETHEUS_URL", "PROMETHEUS_TOKEN"]
When config.Load validates the configuration
Then the HTTP pagerduty server defaults transport to "http", readOnly to true, apiKeyHeader to "Authorization", authPrefix to "Token token=" (preserving literal trailing whitespace), and timeoutSeconds to 15
And if an HTTP preset server overrides apiKeyHeader to a custom header or explicitly sets authPrefix: "", the preset authPrefix default is NOT silently applied
And the stdio prometheus server validates without requiring url, retains command/args/envFrom, and succeeds even when airgapped=true
```

#### Scenario 1.2: Fail-closed rejection of invalid transports, mutating servers, bad URLs/headers, and forbidden credentials
```gherkin
Given a kais.yaml with an mcp.servers[] entry that violates any structural or security rule:
  - sets readOnly: false
  - omits url on transport "http" (or default), uses a non-http/https scheme (e.g., file or ftp schemes), lacks a host, or embeds URL userinfo (https://user:pass@host/mcp) — and the same scheme/no-userinfo/no-metadata checks apply when mcp.developerKnowledge.endpoint is explicitly overridden
  - omits or gives whitespace-only command on transport "stdio", or includes NUL/CR/LF in command or args
  - mixes HTTP fields (url, apiKeyEnv, apiKeyHeader, authPrefix, bearerTokenEnv, headers) with transport "stdio", or stdio fields (command, args, envFrom) with transport "http"
  - uses reserved name "devknowledge", a name sanitizing to empty (e.g., "___"), or duplicate sanitized names
  - includes CR/LF/NUL in apiKeyHeader, authPrefix, or headers keys/values, sets forbidden framing/hop-by-hop/protocol headers (Host, Content-Length, Transfer-Encoding, Connection, Upgrade, Te, Trailer, Proxy-Authorization, Content-Type, Accept, MCP-Protocol-Version, MCP-Session-Id), or creates case-insensitive header collisions across headers, apiKeyHeader, and bearerTokenEnv
  - references a forbidden ambient credential or code-execution env var (config.IsForbiddenMCPEnvVar) or any configured ai.profiles.*.apiKeyEnv / mcp.developerKnowledge.apiKeyEnv in either stdio envFrom OR HTTP apiKeyEnv/bearerTokenEnv
When config.Load validates the configuration
Then config.Load returns *config.ValidationError identifying the offending field (with any URL userinfo/query sanitized in both semantic and JSON Schema format errors) before any MCP client or subprocess is initialized
```

#### Scenario 1.3: Air-gapped and cloud-metadata enforcement distinguishes local `stdio` from HTTP endpoints
```gherkin
Given airgapped=true in kais.yaml or LoadOptions
When mcp.servers[] contains a transport: "stdio" server and an HTTP server pointing to http://127.0.0.1:9090/mcp
Then config.Load succeeds and permits both servers
When mcp.servers[] contains an HTTP server pointing to https://mcp.public.example/mcp, bare http://.internal/mcp, or any cloud metadata endpoint (metadata.google.internal, metadata.goog, 169.254.0.0/16, fe80::/10, fd00:ec2::254)
Then config.Load returns *config.AirgappedViolationError (or *config.ValidationError for cloud metadata endpoints even when airgapped=false)
And at HTTP dial time, cloud metadata IPs are always blocked and under airgapped=true any resolved IP outside loopback or non-metadata RFC1918/ULA private ranges is rejected
And built-in Developer Knowledge MCP remains silently disabled at runtime when airgapped=true without emitting a startup warning
```

---

### Story 2: Pure-Go `stdio` & Hardened Streamable HTTP MCP Toolsets

**As an** SRE triaging an incident in Kopilot  
**I want** Kopilot to lazily discover and invoke read-only tools from configured HTTP and local `stdio` MCP servers with isolated environments, argument/response scrubbing, and clean shutdown  
**So that** Kopilot can query Prometheus, Loki, ArgoCD, or PagerDuty without leaking credentials, stalling turns, or leaving orphan subprocesses.

#### Scenario 2.1: Pure-Go `stdio` JSON-RPC 2.0 round-trip, minimal env isolation, and clean process-group teardown
```gherkin
Given a configured stdio MCP server with command, args, and envFrom ["PROMETHEUS_URL"] while parent env holds KUBECONFIG, AWS_SECRET_ACCESS_KEY, GEMINI_API_KEY, and HOME
When Kopilot runs Analyze turns triggering lazy Tools() discovery and concurrent or sequential tools/call invocations on that server
Then pkg/agent spawns the subprocess once per toolset lifecycle via exec.Command (never sh -c, never bound to the 5s discovery context or per-turn Analyze context) in its own Unix process group (Setpgid: true on unix; standard kill fallback on !unix)
And the child process receives ONLY minimal baseline env vars (PATH, TMPDIR, LANG, LC_ALL, TZ when set in parent; HOME is omitted by default unless explicitly listed in envFrom) plus allowlisted envFrom values filtered by config.IsForbiddenMCPEnvVar and active AI/DevKnowledge API key env names (never reading RuntimeConfig.APIKeys keys that match a configured AIConfig.Profiles name)
And initialize, notifications/initialized, tools/list, and tools/call exchange newline-delimited JSON-RPC 2.0 frames with strict JSON-RPC id matching (ignoring unsolicited notifications, rejecting server-initiated requests with -32601, draining stderr continuously into a 4 KiB per-line-scrubbed ring, and rejecting >4 MiB stdout frames via clean teardown)
And tools are exposed as "mcp_<server>__<tool>" (collapsing consecutive underscores in server/tool segments, capped uniformly at 64 chars with deterministic SHA-256 suffix) while built-in Developer Knowledge retains "devknowledge_<tool>"
And when Runtime.Close() runs (including on SIGINT/SIGTERM via main.go signal.NotifyContext), stdin is closed first, followed by 500ms wait, process-group SIGTERM, 500ms wait, and process-group SIGKILL via a single cmd.Wait() owner goroutine, leaving zero orphan processes
```

#### Scenario 2.2: Unconditional dual-layer read-only enforcement and scrub-before-truncate secret hygiene
```gherkin
Given a configured HTTP or stdio MCP server (even if programmatically constructed with ReadOnly=false) advertising read-only tools ("query_range", "get_output", "compute_metrics", "get_autoscaler_metrics") and mutating/destructive tools ("delete_series", "deleteSeries", "HTTPPost", "v1delete", "sync_application", "acknowledge_incident", "create_silence", "d\u200belete", or any tool with annotations.destructiveHint=true or annotations.readOnlyHint=false), on a server whose own name contains a verb (e.g., "argocd-sync" or "k8s-deploy")
And the active cluster context is in "propose" or "auto-safe" mode
When Tools() discovers tools and BeforeToolCallback / callTool / AfterToolCallback execute
Then read-only tools including "get_output", "compute_metrics", and "get_autoscaler_metrics" on server "argocd-sync" are registered and allowed, built-in "run_upgrade_check" and "propose_resource_patch" keep their existing behavior untouched, and all mutating, destructive, non-ASCII, or empty-sanitized MCP tools are filtered out
And BeforeToolCallback routes MCP tools exclusively through the token-aware + annotation MCP guard inspecting the untruncated remoteName and ToolAnnotations (never tokenizing the server segment and never blinded by 64-char truncation or camelCase lowercasing), unconditionally denying unsafe MCP tools with *policy.DeniedError regardless of PolicyMode
And every MCP tools/list metadata field (Description, InputSchema), deep-cloned tool argument (including nested/non-string values under sensitive keys, map keys, []byte, and inline KV without prefix-only <REDACTED bypasses), response content, HTTP/JSON-RPC/stderr error, and warning is scrubbed BEFORE UTF-8-safe truncation (32 KiB output, 512-byte errors, 200-char warnings) using both redact.Scrubber (ScrubText + ScrubInlineKV) AND exact-value redaction of the toolset's own resolved secret values (apiKey, bearerToken, sensitive headers, and sensitive-key envFrom values >= 6 chars, excluding non-secret envFrom values like PROMETHEUS_URL/LOG_LEVEL so benign output is never corrupted), and logged to audit.jsonl via AfterToolCallback (which also scrubs returned errors and ViewSpec.Warnings via scrubViewSpec)
```

#### Scenario 2.3: Downstream timeouts, redirect blocks, session expiry, failed-discovery cooldown, and warning surfacing
```gherkin
Given an HTTP MCP server returning HTTP 403/500, expiring an MCP-Session-Id with HTTP 404, emitting trailing SSE notifications after a response, or returning a cross-origin 307 redirect, OR a stdio MCP server whose binary is missing, crashes mid-session, or exceeds timeoutSeconds (up to 60s)
When Kopilot runs Analyze turns across CLI or TUI
Then HTTP toolsets use a shallow-cloned *http.Client with a cloned *http.Transport (Timeout=0 so per-call context enforces full 1..60s timeoutSeconds without mutating cfg.HTTPClient or its shared Transport), block cross-origin redirects (strict scheme + host + effective port), recover once from HTTP 404 session expiry via serialized re-init, match SSE responses incrementally by JSON-RPC id, and send best-effort DELETE on Close()
And failed discovery caches the failure with a 30s cooldown (preventing 8x5s per-step retry storms in ADK's tool loop) and degrades gracefully without aborting Analyze; runtime stdio timeouts send best-effort notifications/cancelled (matching requestId) and drain stale replies cleanly
And scrubbed, deduplicated warnings (excluding default unconfigured Developer Knowledge and never echoing raw stdio args) are exposed via Runtime.StartupWarnings(), Runtime.MCPWarnings(), DeepAnalysisResult.Warnings, and ViewSpec.Warnings, surfaced on CLI stderr (startup warnings only for explicit user server issues, keeping JSON stdout clean), TUI StartupNotice, TUI narrative-only AI turn chat/status handling, and Orchestrator handleDiagnose / handleNaturalLanguage views
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  YAML["kais.yaml"] --> Cfg["pkg/config<br/>Schema + Presets + Shared Denylist + Airgap"]
  CLI["cmd/kais-cli & cmd/kais-tui<br/>signal.NotifyContext + defer rt.Close() + StartupWarnings"] --> Orch["pkg/orchestrator<br/>handleDiagnose & handleNaturalLanguage"]
  CLI --> TUI["internal/tui<br/>StartupNotice + Narrative-Only Warnings"]
  Cfg --> CLI
  Orch --> RT["pkg/agent Runtime<br/>ADK-Go v2 + BeforeTool/AfterTool"]
  RT --> Guard["CallbackGuard + redact.Scrubber"]
  RT --> HTTP["streamableMCPToolset<br/>Cloned http.Client + Same-Origin + Dial IP Guard"]
  RT --> STDIO["stdioMCPToolset<br/>Toolset-Owned exec.Command + Setpgid + Filtered Env"]
  HTTP --> ExtHTTP["External / Local HTTP MCP"]
  STDIO --> ExtProc["Local stdio MCP Process Group"]
  Guard --> Audit[("audit.jsonl")]
```

Firewall compliance (all 3 `depguard` rules preserved):
- Zero `k9s`/`tview`/`tcell`/`charm.land` imports in `kaiscore/**`.
- Zero `k8s.io/*` imports in `pkg/config`, `pkg/agent`, or `internal/tui`.
- `google.golang.org/adk/v2/...` and `google.golang.org/genai` stay encapsulated strictly inside `kaiscore/pkg/agent/**`.

### 3.2 Sequence Diagrams (Complex Flows)

#### 3.2.1 `stdio` MCP Lifecycle, JSON-RPC ID Dispatch, Cancellation & Process-Group Teardown

```mermaid
sequenceDiagram
  autonumber
  participant Caller as CLI / TUI (signal.NotifyContext)
  participant RT as agent.Runtime
  participant Guard as CallbackGuard
  participant TS as stdioMCPToolset
  participant Child as Local MCP Subprocess (PGID)

  Caller->>RT: Analyze(turnCtx, req)
  RT->>TS: Tools(discCtx) [lazy, min(timeout, 5s); 30s cooldown on fail]
  TS->>Child: exec.Command (toolset-owned lifetime, Setpgid, filtered env)
  TS->>Child: JSON-RPC initialize + notifications/initialized + tools/list
  alt Discovery succeeds
    Child-->>TS: tools/list result (with optional annotations)
    TS-->>RT: Scrubbed read-only mcp_<server>__<tool> list (mcpToolInfo)
  else Spawn / init / timeout failure
    TS->>TS: Record scrubbed warning, set 30s retry cooldown, reap child PGID
    TS-->>RT: nil tools (degraded gracefully)
  end
  RT->>Guard: BeforeToolCallback(mcpToolInfo, args)
  alt Unsafe remoteName token or destructive/non-readOnly annotation
    Guard-->>RT: *policy.DeniedError (unconditional, any PolicyMode)
  else Read-only MCP tool
    RT->>TS: callTool(callCtx [timeoutSeconds], remoteName, deepScrubbedArgs)
    TS->>Child: JSON-RPC tools/call (id=N)
    alt Matching id=N response
      Child-->>TS: JSON-RPC result (id=N)
      TS-->>RT: Exact-secret + Scrubber scrubbed output (<= 32 KiB UTF-8 safe)
    else Timeout / turnCtx cancelled
      TS->>Child: Best-effort notifications/cancelled (requestId=N)
      TS-->>RT: Scrubbed timeout/cancel error (late id=N drained)
    end
    RT->>Guard: AfterToolCallback (scrub result + returned error + audit.jsonl)
  end
  RT-->>Caller: DeepAnalysisResult (Narrative + scrubbed Warnings)
  Caller->>RT: Close() [defer after NewRuntime / SIGINT / SIGTERM]
  RT->>TS: Close() [mark closed -> close stdin -> 500ms -> SIGTERM -pgid -> 500ms -> SIGKILL -pgid -> single Wait()]
```

### 3.3 Data Models & Schemas

#### `kais.v1alpha1.json` (`mcp.servers[]` Draft-07 schema)

```json
{
  "servers": {
    "type": "array",
    "items": {
      "type": "object",
      "required": ["name"],
      "additionalProperties": false,
      "properties": {
        "name": { "type": "string", "minLength": 1 },
        "preset": { "type": "string", "enum": ["custom", "prometheus", "loki", "argocd", "pagerduty"], "default": "custom" },
        "transport": { "type": "string", "enum": ["http", "stdio"], "default": "http" },
        "url": { "type": "string", "format": "uri" },
        "command": { "type": "string", "minLength": 1 },
        "args": { "type": "array", "items": { "type": "string" } },
        "envFrom": { "type": "array", "items": { "type": "string", "pattern": "^[A-Z_][A-Z0-9_]*$" } },
        "apiKeyEnv": { "type": "string", "pattern": "^[A-Z_][A-Z0-9_]*$" },
        "apiKeyHeader": { "type": "string" },
        "authPrefix": { "type": "string" },
        "bearerTokenEnv": { "type": "string", "pattern": "^[A-Z_][A-Z0-9_]*$" },
        "headers": { "type": "object", "additionalProperties": { "type": "string" } },
        "readOnly": { "type": "boolean", "const": true, "default": true },
        "timeoutSeconds": { "type": "integer", "minimum": 1, "maximum": 60, "default": 15 }
      },
      "allOf": [
        {
          "if": { "properties": { "transport": { "const": "stdio" } }, "required": ["transport"] },
          "then": {
            "required": ["command"],
            "properties": {
              "url": false, "apiKeyEnv": false, "apiKeyHeader": false,
              "authPrefix": false, "bearerTokenEnv": false, "headers": false
            }
          },
          "else": {
            "required": ["url"],
            "properties": {
              "command": false, "args": false, "envFrom": false
            }
          }
        }
      ]
    }
  }
}
```

#### Go Domain & Config Contracts

- `kaiscore/pkg/config/config.go`:
  - Constants: `MCPTransportHTTP = "http"`, `MCPTransportStdio = "stdio"`, `MCPPresetCustom = "custom"`, `MCPPresetPrometheus = "prometheus"`, `MCPPresetLoki = "loki"`, `MCPPresetArgoCD = "argocd"`, `MCPPresetPagerDuty = "pagerduty"`, `DefaultMCPTimeoutSeconds = 15`.
  - Extend `MCPServerConfig` with `Preset`, `Transport`, `Command`, `Args []string`, `EnvFrom []string`, `AuthPrefix`, `TimeoutSeconds int`. (Use `*string` for `rawMCPServerConfig.AuthPrefix` so omitted vs explicit `""` is distinguished and trailing whitespace is preserved verbatim.)
  - Export shared helpers: `IsForbiddenMCPEnvVar(name string) bool`, `IsCloudMetadataHost(host string) bool`, `IsAllowedAirgappedHost(host string) bool`, and `SanitizeMCPIdentifier(raw string) string` (used identically by `pkg/config` and `pkg/agent`).
- `kaiscore/pkg/engine/contracts.go`:
  - Additive fields: `DeepAnalysisResult.Warnings []string` and `ViewSpec.Warnings []string` (both `json:"warnings,omitempty"`); `engine.DeepAgent` remains unchanged.
- `kaiscore/pkg/agent/runtime.go`:
  - `func (r *Runtime) Close() error`: idempotent `io.Closer` tearing down all MCP toolsets (`stdio` PGID reaping + HTTP best-effort `DELETE`), safe concurrently with `Analyze`/`Tools`/`callTool`/`MCPWarnings`.
  - `func (r *Runtime) StartupWarnings() []string`: scrubbed startup warnings for explicit user `mcp.servers[]` issues only (never default unconfigured `DeveloperKnowledge`).
  - `func (r *Runtime) MCPWarnings() []string`: deduplicated scrubbed startup + discovery warnings across all MCP toolsets.

### 3.4 Protocol, Preset, Filtering & Wiring Contracts

1. **Preset Defaults & HTTP Header Hygiene** (applied in `config.Load` for `transport == "http"`, and defaulted defensively in `pkg/agent` when `RuntimeConfig` is built programmatically with zero values: `Transport == ""` -> `"http"`, `TimeoutSeconds <= 0` -> `15`, `> 60` -> `60`):
   - `custom`: `apiKeyHeader = "X-Goog-Api-Key"`, `authPrefix = ""` (when `apiKeyEnv` set).
   - `prometheus` / `loki` / `argocd`: `apiKeyHeader = "Authorization"`, `authPrefix = "Bearer "` (when `apiKeyEnv` set and `apiKeyHeader`/`authPrefix` omitted).
   - `pagerduty`: `apiKeyHeader = "Authorization"`, `authPrefix = "Token token="` (when `apiKeyEnv` set and `apiKeyHeader`/`authPrefix` omitted).
   - Preset `authPrefix` default applies ONLY when `authPrefix` is omitted AND `apiKeyHeader` was not overridden to a different header.
   - All header keys are canonicalized (`http.CanonicalHeaderKey`), rejecting CR/LF/NUL across keys, values, `apiKeyHeader`, `authPrefix`, and runtime-resolved secret values; forbidden framing/hop-by-hop/protocol headers (`Host`, `Content-Length`, `Transfer-Encoding`, `Connection`, `Upgrade`, `Te`, `Trailer`, `Proxy-Authorization`, `Content-Type`, `Accept`, `MCP-Protocol-Version`, `MCP-Session-Id`) and case-insensitive header collisions across `headers`/`apiKeyHeader`/`bearerTokenEnv` are rejected. User/auth headers are applied BEFORE MCP protocol framing headers.
   - `buildAgentInstruction` advertises each connected user server's prefix (`mcp_<server>__*`) and preset capability hint alongside `devknowledge_*`.
2. **Deterministic Tool Namespacing & Sanitization**:
   - `config.SanitizeMCPIdentifier(raw)` lowercases ASCII `[a-z0-9_-]`, replaces other runes with `_`, collapses consecutive `_` to a single `_`, and trims leading/trailing `_` (so `__` never appears inside `<server>`).
   - Built-in Developer Knowledge: `devknowledge_<sanitized_tool>` (preserves existing `<64`-char names).
   - User-configured `mcp.servers[]`: `mcp_<sanitized_server>__<sanitized_tool>`.
   - Uniform 64-char cap on BOTH `devknowledge_*` and `mcp_*`: if `len(fullName) > 64`, deterministically emit `fullName[:55] + "_" + sha256Hex(fullName)[:8]`. Reject remote tool names containing control/non-ASCII runes or sanitizing to `""`. Duplicate exposed names on a server keep the first and record a warning.
3. **Token-Aware & Annotation Read-Only Filter + `BeforeToolCallback` Routing**:
   - Tokenizes remote tool names on `_`, `-`, `.`, `/`, `:`, camelCase, acronym (`HTTPPost`), and letter/digit (`v1delete`) boundaries so safe names (`get_output`, `compute_metrics`, `get_autoscaler_metrics`) pass while mutating tokens fail closed:
     `delete`, `del`, `patch`, `apply`, `scale`, `create`, `update`, `write`, `exec`, `execute`, `remove`, `rm`, `put`, `post`, `set`, `unset`, `add`, `edit`, `modify`, `drop`, `truncate`, `purge`, `prune`, `kill`, `terminate`, `drain`, `cordon`, `uncordon`, `taint`, `untaint`, `annotate`, `label`, `unlabel`, `upsert`, `mutate`, `merge`, `deploy`, `redeploy`, `promote`, `approve`, `reject`, `cancel`, `close`, `reopen`, `assign`, `reassign`, `escalate`, `sync`, `resync`, `rollback`, `revert`, `restore`, `replace`, `reset`, `restart`, `reload`, `trigger`, `ack`, `acknowledge`, `resolve`, `silence`, `unsilence`, `mute`, `unmute`, `snooze`, `pause`, `unpause`, `suspend`, `resume`, `enable`, `disable`, `start`, `stop`, `override`, `overwrite`, `send`, `publish`, `upload`, `install`, `uninstall`, `upgrade`, `downgrade`, `evict`, `clean`, `clear`, `flush`, `expire`, `destroy`, `wipe`, `run`, `invoke`, `shell`, `bash`, `sh`, `eval`, `cmd`, `command`, `cli`.
   - Also inspects MCP `ToolAnnotations` (`destructiveHint == true` or `readOnlyHint != nil && !*readOnlyHint` -> rejected; `readOnlyHint == true` never overrides an unsafe verb token).
   - Registered MCP tools implement an internal `mcpToolMeta` interface returning `(remoteName string, annotations *mcpToolAnnotations)`. `BeforeToolCallback` checks:
     1. If `t` implements `mcpToolMeta`: evaluate the MCP read-only guard on `remoteName` + `annotations` (unconditional `*policy.DeniedError`, never falling through to legacy `isMutatingToolName`).
     2. Else if `t.Name()` starts with `"mcp_"` or `"devknowledge_"`: extract only the tool segment after the first `"__"` (for `mcp_`) or `"devknowledge_"` and evaluate the MCP read-only guard (unconditional `*policy.DeniedError`, never tokenizing `<server>`).
     3. Else (built-in K8s tools): retain existing `isMutatingToolName` (`callbacks.go:280-283`) untouched so `run_upgrade_check` and `propose_resource_patch` behave identically.
4. **Shared Credential Denylist (`config.IsForbiddenMCPEnvVar`) & Runtime Isolation**:
   - Always blocks (case-insensitive): `KUBECONFIG`, `KUBE_*`, `KUBERNETES_*`, `AWS_*`, `GOOGLE_APPLICATION_CREDENTIALS`, `GOOGLE_CLOUD_*`, `GOOGLE_OAUTH_ACCESS_TOKEN`, `GOOGLE_CREDENTIALS`, `GOOGLE_IMPERSONATE_SERVICE_ACCOUNT`, `GOOGLE_AUTH_*`, `CLOUDSDK_*`, `GCLOUD_*`, `GCP_*`, `AZURE_*`, `ARM_*`, `VAULT_*`, `MSI_SECRET`, `IDENTITY_HEADER`, `DOCKER_AUTH_CONFIG`, `GEMINI_API_KEY`, `GOOGLE_API_KEY`, `GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY`, `ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `KAIS_*`, `SSH_AUTH_SOCK`, `SSH_AGENT_PID`, `GPG_AGENT_INFO`, `LD_*`, `DYLD_*`, `BASH_ENV`, `BASH_FUNC_*`, `ENV`, `ZDOTDIR`, `PROMPT_COMMAND`, `IFS`, `NODE_OPTIONS`, `NODE_PATH`, `PYTHONPATH`, `PYTHONSTARTUP`, `PYTHONHOME`, `PYTHONUSERBASE`, `PERL5OPT`, `PERL5LIB`, `RUBYOPT`, `RUBYLIB`, `JAVA_TOOL_OPTIONS`, `_JAVA_OPTIONS`, `JDK_JAVA_OPTIONS`, `DOTNET_STARTUP_HOOKS`, `CORECLR_PROFILER*`, `GOFLAGS`, `GOPATH`, `GIT_SSH*`, `GIT_EXEC_PATH`, `GIT_CONFIG_PARAMETERS`, `OPENSSL_CONF`, `OPENSSL_ENGINES`, `GCONV_PATH`.
   - Enforced in BOTH `config.Load` AND `pkg/agent` (`buildMCPToolsets`) on BOTH `stdio` `envFrom` AND HTTP `apiKeyEnv`/`bearerTokenEnv`, alongside excluding any configured `ai.profiles.*.apiKeyEnv` and `mcp.developerKnowledge.apiKeyEnv`.
   - When resolving MCP secrets/`envFrom`, skip `RuntimeConfig.APIKeys` entries whose key matches a configured `AIConfig.Profiles` name.
   - `stdio` minimal baseline env forwards ONLY `PATH`, `TMPDIR`, `LANG`, `LC_ALL`, `TZ` (when set in parent env). `HOME` is omitted by default to prevent accidental child SDK discovery of `$HOME/.kube/config`, `$HOME/.aws/credentials`, or `$HOME/.config/gcloud`; operators who require `HOME` for a trusted local tool may explicitly opt in via `envFrom: ["HOME"]` (same-UID trust boundary).
5. **CLI, TUI, Signal & Orchestrator Wiring**:
   - `kaiscore/cmd/kais-cli/main.go:19-30` & `cmd/kais-tui/main.go:19-30`: wrap `ExecuteContext` in `signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)` so `SIGINT`/`SIGTERM` cleanly run `defer` teardown for `Setpgid` children.
   - `kaiscore/cmd/kais-cli/root.go:150-180`: chain `rt.Close()` into the returned `cleanup` closure; print non-empty `rt.StartupWarnings()` to `deps.stderr` (never stdout); render `ViewSpec.Warnings` in `table`/`md` (`format.go`) and as `"warnings"` in `json`.
   - `cmd/kais-tui/root.go:99-214`: fix eager `defer cleanup()` evaluation at line `103` (use `defer func() { cleanup() }()` or `defer func() { _ = rt.Close() }()` in `case rErr == nil:`); join non-empty `rt.StartupWarnings()` into `startupNotice` cleanly (no leading separator when `startupNotice == ""`, inline `"; "` separator).
   - `kaiscore/pkg/orchestrator/orchestrator.go:617-641,685-725`: copy defensively scrubbed `deepRes.Warnings` into `ViewSpec.Warnings` on BOTH `handleDiagnose` and `handleNaturalLanguage` (preserving existing `Subtitle` text).
   - `internal/tui/model.go:670-696`: on `handleAIDone` (including narrative-only AI turns where `isNarrativeOnlyAIView(msg.view)` is true), surface non-empty `msg.view.Warnings` as a scrubbed inline status/chat notice (zero `pkg/agent` imports, preserving `tui_boundary`).

---

## 4. Alternatives Considered & Trade-Offs

1. **Pure-Go `stdio` JSON-RPC 2.0 vs. Importing `github.com/modelcontextprotocol/go-sdk` (`tool/mcptoolset`)**
   - *Option A (Rejected)*: Import `modelcontextprotocol/go-sdk` into `kaiscore/go.mod`. Violates the zero-new-dependency constraint in [`2026-12-03-phase4-2-mcp-connectors-intent.md`](../intent/2026-12-03-phase4-2-mcp-connectors-intent.md), risks pushing `bin/kais-cli` (`27 MB`) toward the `35 MB` ceiling, and limits direct control over `Setpgid` process-group reaping and `envFrom` filtering.
   - *Option B (Chosen)*: Implement line-delimited JSON-RPC 2.0 `stdio` over Go stdlib `os/exec` pipes alongside existing `kaiscore/pkg/agent/mcp.go:175-490`. Preserves empty `go.mod` diff and gives deterministic toolset-owned `Setpgid` teardown, strict JSON-RPC `id` dispatch, `4 MiB` stdout bounding, and `4 KiB` per-line-scrubbed stderr capture.
2. **Handling `readOnly: false` — Fail-Closed `ValidationError` vs. Silent Runtime Override**
   - *Option A (Rejected)*: Accept `readOnly: false` in `kaiscore/pkg/config/loader.go:262-265` and silently coerce to read-only in `pkg/agent`. Violates fail-closed configuration hygiene because an operator declaring `readOnly: false` expects write access.
   - *Option B (Chosen)*: Enforce `"const": true` in JSON Schema and reject `readOnly: false` at `config.Load` with `*config.ValidationError`, update legacy Phase 3 `kaiscore/pkg/config/loader_test.go:524-546`, and keep unconditional `readOnly = true` defense-in-depth inside `kaiscore/pkg/agent`.
3. **Subprocess Lifecycle — `Runtime.Close() error` (`io.Closer`) vs. Extending `engine.DeepAgent`**
   - *Option A (Rejected)*: Add `Close() error` to `engine.DeepAgent` (`kaiscore/pkg/engine/contracts.go:667-671`). Forces boilerplate changes across every mock `DeepAgent` in `pkg/orchestrator` and `internal/tui` even though only `agent.Runtime` owns OS subprocesses.
   - *Option B (Chosen)*: Expose `func (r *Runtime) Close() error` implementing `io.Closer` and invoke it via properly deferred cleanup closures in `kaiscore/cmd/kais-cli/root.go:150-179` and `cmd/kais-tui/root.go:103-171`.

---

## 5. Policy, Security & Quality Constraints

- **Unconditional Read-Only MCP**: `readOnly: false` rejected at schema + `config.Load`; `pkg/agent` forces `readOnly = true` defense-in-depth at discovery and `BeforeToolCallback` (`callbacks.go:287-301`) via `mcpToolMeta` without colliding with built-in tools (`run_upgrade_check`, `propose_resource_patch`).
- **Zero Shell Injection & Env Isolation**: `stdio` spawns directly via `exec.Command` (toolset-owned lifetime, `Setpgid` on `unix`) with minimal baseline (`PATH`, `TMPDIR`, `LANG`, `LC_ALL`, `TZ`) plus allowlisted `envFrom` filtered through `config.IsForbiddenMCPEnvVar` and configured AI/DevKnowledge API key env names.
- **HTTP Egress & Metadata Hardening**: Reject non-`http`/`https` schemes, `u.User != nil`, CR/LF/NUL, and framing/hop-by-hop/protocol headers (including overridden `developerKnowledge.endpoint`); sanitize raw URLs in JSON Schema format validation errors (`toValidationError`); block cloud metadata hosts/IPs always and public/link-local dial IPs under `--airgapped`; shallow-clone `cfg.HTTPClient` and its `*http.Transport` with `Timeout=0`, strict same-origin `CheckRedirect`, and dial-time IP guard.
- **Scrub-Before-Truncate Secret Hygiene**: Scrub `tools/list` metadata, deep-cloned tool args (nested/non-string values under sensitive keys, map keys, `[]byte`, exact standalone `<REDACTED>` check), responses (`<= 32 KiB`), HTTP/JSON-RPC/stderr errors (`<= 512` bytes, never echoing raw `srv.Args`), and warnings (`<= 200` chars) with `ScrubText` + `ScrubInlineKV` + exact-value redaction of toolset secret values (`apiKey`, `bearerToken`, sensitive headers, and sensitive-key `envFrom` values `>= 6` chars) before UTF-8-safe truncation; scrub returned errors in `AfterToolCallback` and `ViewSpec.Warnings` in `scrubViewSpec` (`callbacks.go:304-392`).
- **Resource & Concurrency Hygiene**: Bound `stdio` stdout at `4 MiB` (clean teardown on overshoot), stderr continuous drain into `4 KiB` per-line-scrubbed ring, discovery at `min(timeout, 5s)` with `30s` failed-discovery cooldown, calls at `timeoutSeconds` (`1..60s`), `closed` guard against post-`Close()` spawns, and single `cmd.Wait()` owner goroutine; bounded `tools/list` pagination following `nextCursor` (max 10 pages).
- **Existing Test Preservation & Deliberate Delta**:
  - Update `kaiscore/pkg/config/loader_test.go:524-546` (`TestLoadGoogleSearchAndMCPDefaultsOverridesAndAirgap`) to assert `readOnly: false` returns `*config.ValidationError` instead of `ReadOnly == false`.
  - Preserve `kaiscore/pkg/agent/agent_test.go:1608-1941` (`TestNaturalKopilotGoogleSearchAndDevKnowledgeMCP`), `kaiscore/cmd/kais-cli/cli_test.go:334-340`, `cmd/kais-tui/root_test.go:778-830`, and `agent_test.go:799` (`run_upgrade_check`) untouched.
- **Zero New Dependencies & Binary Budget**: `git diff go.mod kaiscore/go.mod` empty; `bin/kais-cli < 35 MB`; `>= 80%` statement coverage on modified packages.

---

## 6. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] PASSED by `spec-validator` (2-of-3 skeptic majority APPROVED, 0 confirmed Blockers, Round 2 ≤ 3 per `docs/REVIEW.md`; see [`docs/reviews/2026-12-04-phase4-2-mcp-connectors-spec-validation.md`](../reviews/2026-12-04-phase4-2-mcp-connectors-spec-validation.md))
- **Sign-off**: [x] Human approval on 2026-12-04
- **Ready for Stage 2b (Plan)**: `docs/plans/2026-12-04-phase4-2-mcp-connectors-plan.md`
