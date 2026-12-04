> [!NOTE]
> **Archived Historical Baseline (Superseded)**: This v1 `k9s`-coupled roadmap analysis is preserved read-only for its line-by-line audit of `derailed/k9s` `v0.51.0` (`263322f6`) internals. The authoritative, shipped `kais` architecture (standalone `kaiscore` + Bubble Tea v2 Path D TUI) lives in [`kais_master_design_plan.md`](kais_master_design_plan.md) and [`docs/adr/001-kaiscore-architecture.md`](../adr/001-kaiscore-architecture.md).

# Deep Codebase Analysis & Engineering Roadmap: Building `kais` (AI-Powered, Model-Agnostic Kubernetes Terminal & SRE Platform on `k9s`)

> [!IMPORTANT]
> **Baseline Verification**: This repository is a clean upstream checkout of `github.com/derailed/k9s` (`HEAD` `263322f6`, `VERSION ?= v0.51.0`, `go 1.26.10`, Apache-2.0). Full baseline build (`go build -o /dev/null .`) and unit test suite (`go test ./...`, 21/21 tested packages) pass cleanly. Stripped static binary (`CGO_ENABLED=0 -ldflags "-w -s" -tags=netgo`) measures **131 MB** across **314 non-test `.go` files (51,312 LOC)** and **221 test `.go` files (25,153 LOC)**.

---

## 1. Executive Summary & Strategic Diagnosis

`k9s` provides an exceptional real-time Kubernetes browsing foundation: an in-process dynamic informer cache (`watch.Factory`), RBAC `SelfSubjectAccessReview` caching (`APIClient.CanI`), in-process `kubectl describe` and Helm v3 introspection, a reverse reference scanner (`dao.ScanForRefs`), resource dependency trees (`xray`), port-forwarding over SPDY/WebSocket, OSC52 SSH/tmux clipboard integration, and a composable `ResourceViewer` decorator (`Extender`) pattern.

However, deep code inspection reveals **eight structural bottlenecks and latent upstream defects** that directly block turning `k9s` into a reliable AI-powered, remote-ready SRE platform unless addressed deliberately:

1. **Shell-Out Plugins Cannot Host Native AI UX**: The only existing AI integration (`reference/k9s/plugins/ai-incident-investigation.yaml#L1-L61`) suspends the entire TUI (`app.Halt()` + `app.Suspend()`), spawns `$EDITOR` on a `mktemp` file, shells out to an external Python binary (`holmes`), loops `read -n 1` to stop screen clearing, and has zero access to k9s's live informer cache, XRay tree, logs buffer, or secret redaction.
2. **Pulse Health Checking Is Largely Hollow**: `internal/health/` is dead code; `dao.Pulse.List` returns `NYI`; **12 of 16 `PulseGVRs` always report `0` faults** because `render.Base.Healthy()` returns `nil`; a single RBAC error aborts the entire poll cycle (`reference/k9s/internal/model/pulse_health.go#L100-L110`); and `dao.MxRecorder` never resets on context switch and reports namespace CPU/MEM sparklines as 100%.
3. **Zero Data-Layer ReadOnly Guard & Zero Secret Redaction**: `IsReadOnly()` is checked exclusively in UI keybindings (and missed on ReplicaSet Rollback in `reference/k9s/internal/view/rs.go#L36-L40`). Zero secret or PII scrubbing exists anywhere; piping `ToYAML`, `HelmChart.GetValues`, `Describe`, or pod logs to external LLMs risks immediate credential exfiltration.
4. **Global Singletons Block Multi-Cluster Concurrency**: Package-level mutable singletons (`dao.accessors`, `model.Registry`, `dao.MetaAccess`, `client.MetricsDial`, `dao.MxRecorder`, `dao.genScheme`, `vul.ImgScanner`) cause data races under concurrent background AI scanners or multi-cluster fleet monitoring.
5. **TUI Framework (`derailed/tview v0.8.5`) Traps**: No `TextArea` widget exists; no bracketed paste handling exists; `TextView` wraps by **byte index** instead of rune/display width (corrupting UTF-8/box-drawing/CJK) and does $O(N)$ full reindexing on every `Write()`; `ANSIWriter` does not escape `[text]` brackets; `main` Flex relies on hardcoded slot indices (`0`, `1`, `2`); and global `App.keyboard` hijacks `:`, `?`, `-`, `[`, `]`, `Ctrl-A`, `Ctrl-P`, and `Ctrl-C` during non-modal text input.
6. **XRay Graph Defects Hide High-Value SRE Faults**: Concurrent goroutines race on `TreeNode.Children` without a mutex; broken/zero-pod workloads and selector-mismatched Services are silently pruned (`if root.IsLeaf() { return nil }`); `xray/pod.go` has an index bug on `EphemeralContainers`; and critical SRE edges (`Ingress`, `EndpointSlice`, `PVC->PV->StorageClass`, `Pod->Node`, `HPA`, `PDB`, `NetworkPolicy`, `Events`) are missing.
7. **Remote Work Is Ephemeral & TTY-Bound**: `--headless` only hides the top header bar; there is no non-interactive CLI or persistent daemon; port-forwards die on context switch or pod restart with zero auto-reconnect; `runK` shells out to local `kubectl` without propagating per-context HTTP proxy settings; no SSH bastion/SOCKS5 dialer or native ephemeral debug container (`v1.EphemeralContainer`) exists.
8. **Upstream Rebase & Schema Rigidity**: `module github.com/derailed/k9s` appears 1,166 times across 435 `.go` files, and `schemas/k9s.json` enforces `"additionalProperties": false`. Naive forking or adding fields to `config.yaml` will break drop-in `k9s` config compatibility and create painful upstream merge conflicts.

---

## 2. Deep Repository Analysis (Verified Current State)

### 2.1 Codebase Metrics & Build Baseline

| Dimension | Verified Measurement | Evidence / Notes |
|---|---|---|
| Upstream Base | `derailed/k9s` `v0.51.0` (`263322f6`) | `reference/k9s/Makefile#L1-L10`, `git log` |
| Go Toolchain & License | Go `1.26.10`, Apache-2.0 (`COPYING`: Imhotep Software LLC) | `reference/k9s/go.mod#L1-L3`, `reference/k9s/LICENSE#L1-L177` |
| Source Footprint | 314 non-test `.go` files (**51,312 LOC**); 221 test `.go` files (**25,153 LOC**) | `cmd/` + `internal/` |
| Test Baseline | **21/21** packages pass (`go test ./...` ~4s cached deps) | `cmd`, `internal/*` |
| Binary Footprint | **131 MB** stripped static binary (`CGO_ENABLED=0 -tags=netgo -ldflags "-w -s"`) | Heavily driven by `anchore/grype`, `anchore/syft`, `helm/v3`, `kubectl`, `containerd` |
| TUI Stack | Forked `github.com/derailed/tview v0.8.5` & `github.com/derailed/tcell/v2 v2.3.1-rc.4` | `reference/k9s/go.mod#L12-L13` |
| Linter Discipline | `golangci-lint v2`: `sloglint` (`no-raw-keys`, `kv-only` via `internal/slogs`), `funlen<=60`, `gocyclo<=35`, `lll<=170`, `depguard` | `reference/k9s/.golangci.yml#L63-L160` |
| Built-in Extensions | 54 plugin YAMLs (`plugins/`), 40+ skins (`skins/`), 3 custom jump examples (`jumps/`) | Includes `reference/k9s/plugins/ai-incident-investigation.yaml#L1-L61` |

### 2.2 Current Architecture & Coupling Map

```mermaid
flowchart TD
    CLI["cmd/root.go + Cobra Flags"] --> CFG["internal/config (XDG + k9s.json strict schema)"]
    CLI --> VIEWAPP["internal/view/App + ui/App (tview.Application)"]
    VIEWAPP --> MAIN["main Flex (Hardcoded slots 0=Header, 1=Prompt/Content, 2=Crumbs, 3=Flash)"]
    MAIN --> STACK["PageStack (Single Active Page - stops underlying view on Push)"]
    STACK --> BROWSER["Browser / Table + 8 Extenders (Logs, Vul, Scale, Restart, PF, Image, Owner, Value)"]
    STACK --> SPECIAL["Non-Table Views: Pulse (tchart), XRay (Tree), Log, LiveView, Details"]
    VIEWAPP --> CMD["Command Router (specialCmd vs Non-Resource GVR registrar.go)"]
    VIEWAPP --> VUL["vul.ImgScanner (Global Singleton, Grype/Syft)"]
    VIEWAPP --> FACTORY["watch.Factory (Single Active Context DynamicSharedInformerFactory)"]
    FACTORY --> CLIENT["client.APIClient (Dial, DialLogs, DynDial, MXDial, CachedDiscovery, CanI)"]
    BROWSER --> DAO["internal/dao (Singleton accessors map + model.Registry)"]
    DAO --> FACTORY
    DAO --> DIRECT["Direct API Calls (dao.Table, dao.Generic, Describe, Helm v3 SDK)"]
    BROWSER --> EXEC["view/exec.go (Suspends TUI -> local kubectl / plugins / shellPod)"]
```

### 2.3 Subsystem-by-Subsystem Audit

#### A. CLI, Configuration & Plugin Ecosystem
- **Entrypoint & Flags**: `reference/k9s/cmd/root.go#L42-L190` defines only `version` and `info` subcommands; `--headless` (`reference/k9s/cmd/root.go#L225-L230`) hides the top header bar rather than running non-interactively.
- **Config Resolution**: `reference/k9s/internal/config/files.go#L89-L216` uses `K9S_CONFIG_DIR` or XDG (`~/.config/k9s`, `~/.local/share/k9s/clusters/<cluster>/<ctx>`, `~/.local/state/k9s`). Per-context config (`reference/k9s/internal/config/data/context.go#L15-L25`) already supports `readOnly`, `skin`, `namespace`, `featureGates.nodeShell`, and `proxy.address`.
- **Schema Rigidity**: `reference/k9s/internal/config/json/schemas/k9s.json#L5-L8` and `context.json` set `"additionalProperties": false`. Adding `ai:` inside `config.yaml` will fail validation on vanilla `k9s`.
- **Hot Reload**: When `ui.reactive: true`, `fsnotify` watches `config.yaml`, `skins/`, `views.yaml`, and `jumps.yaml` (`reference/k9s/internal/ui/config.go#L62-L246`), but does **not** watch `plugins.yaml` or `hotkeys.yaml`.
- **Plugin Ceiling**: Plugins (`reference/k9s/internal/config/plugin.go#L54-L67`, `reference/k9s/internal/view/actions.go#L115-L269`) substitute `$COL-*`/`$NAME`/`$NAMESPACE` only into `Args` (not `cmd.Env`), only run in `Browser`/`Xray` when a row is selected, suspend the entire TUI for foreground commands, buffer background stdout until EOF with a 1-line flash cap, and have zero access to `watch.Factory`, full manifests, logs, or custom TUI panes.

#### B. TUI Engine, View Stack & Extenders
- **Layout Fragility**: `reference/k9s/internal/view/app.go#L170-L183` and `reference/k9s/internal/ui/app.go#L105-L117` mutate `main` Flex by hardcoded indices (`0`, `1`, `2`). Any persistent AI sidebar/drawer must wrap `a.Content` inside a single `workspaceFlex` at slot `1` rather than inserting siblings into `main`.
- **Fullscreen Override**: `LiveView`, `Log`, and `Details` call `SetFullScreen(true)` (`reference/k9s/internal/view/live_view.go#L296`, `reference/k9s/internal/view/log.go#L542`), which calls `SetRect(0, 0, screenW, screenH)` in `derailed/tview` and covers any sibling sidebar unless coordinated with the layout container.
- **Global Key Hijack**: `App.keyboard` (`reference/k9s/internal/view/app.go#L246-L266`) intercepts keys before the focused primitive and only yields when `IsTopDialog()` (`*tview.ModalForm` or `*ui.ModalList`) is true. `:` / `?` / `[` / `]` / `-` check only `a.Prompt().InCmdMode()`; `Ctrl-A` and `Ctrl-P` ignore even that; `Ctrl-C` triggers `tview.Application.Stop()` unless consumed (`return nil`).
- **Confirmed `derailed/tview v0.8.5` Limitations**:
  - **No `TextArea`** widget (verified via `go doc github.com/derailed/tview`); only single-line `InputField`.
  - **No bracketed paste** (`tcell` defines `EventPaste`, but `tview` ignores it — multi-line pastes fire `KeyEnter` per line).
  - **`TextView` byte-slice wrap bug**: wraps via `strippedStr[:width]` (byte offset, breaking Unicode/box-drawing/CJK) and reindexes all lines ($O(N)$) on every `Write()`.
  - **`ANSIWriter` unescaped brackets**: raw `[...]` in Markdown links/JSON is parsed as tview color tags unless escaped prior to ANSI conversion.
- **High-Value Extension Choke Points**:
  - `Command.componentFor` (`reference/k9s/internal/view/command.go#L336-L350`) constructs every `ResourceViewer` (including CRDs). Wrapping `NewAIExtender(view)` here attaches contextual AI actions across all 30+ built-in views and every CRD without touching individual resource view files.
  - `Command.specialCmd` (`reference/k9s/internal/view/command.go#L270-L313`) routes custom commands with free-form arguments (e.g., `:ai <question>`, `:sre`, `:dash`, `:health`) without `args.go` clobbering tokens into `nsKey` and works even before a cluster connection succeeds.
- **Verified Zero-Conflict Keybindings**:
  - **Already Occupied (Do NOT collide)**: `Ctrl-K` (Pod Kill in `reference/k9s/internal/view/pod.go#L88`), `Shift-A` (Sort Age in `reference/k9s/internal/view/table.go#L236`), `Ctrl-A/C/D/E/F/G/L/P/Q/R/S/U/W/Z/Space`, `Shift-F/J/N/O/P/S/V`, and almost all lowercase letters on Pods.
  - **Uncontested Candidates**: **`Ctrl-T`** or **`Ctrl-O`** (global toggle AI Copilot drawer), **`Shift-I`** (AI Inspect/Diagnose selected resource/log/YAML), **`Shift-E`** (AI Explain), **`Shift-D`** (SRE Health Dashboard).

#### C. Kubernetes Data Plane, Informers, DAO & Security Surface
- **In-Process Reuse Goldmines** (zero `kubectl` subprocess overhead):
  - `watch.Factory` (`reference/k9s/internal/watch/factory.go#L31-L151`): dynamic informer cache with RBAC `CanI` pre-checks.
  - `dao.Describe` (`reference/k9s/internal/dao/describe.go#L15-L58`) + `dao.ToYAML(obj, false)` (strips `managedFields` to save prompt tokens).
  - `dao.Pod.Logs` (`reference/k9s/internal/dao/pod.go#L152-L168`): uses `DialLogs()` (`Timeout = 0`) and returns clean `*rest.Request` (avoiding `readLogs`'s `tview.EscapeBytes` and silent channel drops).
  - `dao.ScanForRefs` / `dao.ScanForSARefs` (`reference/k9s/internal/dao/cluster.go#L58-L153`): reverse blast-radius mapping of ConfigMaps, Secrets, PVCs, PriorityClasses, and ServiceAccounts to consuming workloads.
  - `model1.TableData.Update` + `NewDeltaRow` (`reference/k9s/internal/model1/table_data.go#L426-L491`): computes column-level deltas ignoring `AGE` columns — ideal for token-efficient AI state-transition feeds.
  - `dao.HelmChart` / `dao.HelmHistory` (in-process Helm v3 SDK), `dao.Policy` (RBAC evaluation), `client.MetricsServer` (paginated Node/Pod/Container metrics).
- **Latent Concurrency & Safety Bugs to Fix / Isolate**:
  - **Singleton Mutation Races**: `dao.accessors` (`reference/k9s/internal/dao/accessor.go#L10-L56`), `model.Registry` (`reference/k9s/internal/model/registry.go#L16-L202`), `dao.Secret.decodeData` (`reference/k9s/internal/dao/secret.go#L25,L85-L87`), `dao.MetaAccess`, `client.MetricsDial`, `dao.MxRecorder`, and unlocked `dao.genScheme` (`reference/k9s/internal/dao/table.go#L29,L167-L169`).
  - **Cold-Cache Empty Lists**: `dao.Resource.List` calls `Factory.List(..., wait=false)` (`reference/k9s/internal/dao/resource.go#L36`), returning empty slices before informer sync.
  - **Unenforced ReadOnly & Missing `CanI`**: `IsReadOnly()` is absent from `client`/`dao`/`model`; `ReplicaSet.bindKeys` (`reference/k9s/internal/view/rs.go#L36-L40`) exposes `Ctrl-L` Rollback even in ReadOnly mode; `Generic.List`, `Scaler.Scale`, `Node.ToggleCordon`/`Drain`, `ReplicaSet.Rollback`, and Helm mutations lack `CanI` pre-checks.

#### D. Health Checks, Pulse, XRay, Vulnerability Scanner & Remote Capabilities
- **Concrete Upstream Defects Discovered**:

| Subsystem | File & Line | Defect / Limitation | Impact on `kais` |
|---|---|---|---|
| `health` | `reference/k9s/internal/health/check.go#L13-L58`, `reference/k9s/internal/dao/pulse.go#L19-L21` | Unused dead code; `dao.Pulse.List` returns `NYI` | Build fresh `internal/sre/health` engine |
| `PulseHealth` | `reference/k9s/internal/model/pulse_health.go#L100-L148`, `reference/k9s/internal/render/base.go#L70-L72` | 12/16 `PulseGVRs` always report 0 faults; first RBAC error aborts whole cycle; drops object IDs & reasons | Replace with per-analyzer isolated health pipeline |
| `MxRecorder` | `reference/k9s/internal/dao/recorder.go#L60,L249-L263` | Never reset on context switch; N+1 pod metric calls; namespace `AllocatableCPU = CurrentCPU` (100% chart bug) | Replace with context-scoped metrics ring buffer |
| `tchart.SparkLine` | `reference/k9s/internal/tchart/sparkline.go#L65-L145`, `reference/k9s/internal/tchart/series.go#L68-L76` | Map mutation under `RLock`; broken `Truncate`; fake X-axis timestamps; divide-by-zero when `max == 0` | Do not reuse as-is for SRE Dashboard; fix or write clean dashboard widgets |
| `xray` | `reference/k9s/internal/model/tree.go#L296-L302`, `reference/k9s/internal/xray/dp.go#L58-L60`, `reference/k9s/internal/xray/pod.go#L98-L102` | Concurrent slice race on `Children`; silently prunes 0-pod failed Deployments & broken Services; `EphemeralContainers` indexes `spec.Containers[i]` | Build safe, complete `internal/sre/graph` (fixing/extending XRay) |
| `vul` | `reference/k9s/internal/vul/scanner.go#L34,L119-L173` | `Enqueue` cancels `ctx` before goroutine runs; dead `scanConcurrency`; `Stop()` mutates under `RLock`; failed scans poison cache forever | Reuse Extender/opt-in pattern, avoid concurrency & global singleton anti-patterns |
| `remote` / `exec` / `pf` | `reference/k9s/internal/view/exec.go#L58-L123`, `reference/k9s/internal/watch/factory.go#L73,L346-L372`, `reference/k9s/internal/config/benchmark.go#L25-L26` | `runK` drops `Context.Proxy`; `podIsRunning` blocks debug on crashing pods; port-forwards die on pod restart/context switch; YAML typo `yam'` in `benchmark.go` | Introduce native `remotecommand`, ephemeral debug, SSH dialer, & `kaisd` daemon |

---

## 3. Target Architecture for `kais` (AI-Native, Model-Agnostic, 100% `k9s`-Compatible)

### 3.1 Core Design Principles & Non-Goals

- **100% Feature Parity Guarantee**: Every existing `k9s` view, shortcut, skin, plugin, custom view, custom jump, alias, Helm chart action, port-forward, benchmark, and Grype image scan keeps working identically.
- **Rebase-Friendly Overlay Architecture**: Keep Go module path `github.com/derailed/k9s` internally during initial milestones (avoiding 1,166 import diffs across 435 files), rebrand the output binary (`kais`), CLI metadata, logo, User-Agent, and release check URL (required by Apache-2.0 Section 6), and isolate all new functionality in `internal/ai/`, `internal/sre/`, `internal/remote/`, and `internal/mcp/` with minimal surgical hooks (<50 LOC total) in existing upstream files.
- **Drop-In Config Coexistence**: Keep `config.yaml` 100% vanilla `k9s`-schema compliant; store `kais` AI, SRE, MCP, and remote settings in dedicated `kais.yaml` (with `KAIS_CONFIG_DIR` defaulting to XDG `kais` and reading `~/.config/k9s/{skins,plugins,aliases,views,jumps}` as optional fallback).
- **Zero-Token Deterministic First, LLM Second**: Never fire LLM API calls on table render or blind polling. Run deterministic Go SRE analyzers locally at zero cost, correlate blast radius via the resource graph, and invoke LLMs only on explicit user action or strictly budgeted anomaly escalation.
- **Security by Construction**: Mandatory read-only & RBAC enforcement inside the tool layer, mandatory secret/PII redaction before any outbound LLM request, human-approved dry-run diffs for mutations, and local/air-gapped LLM support as a first-class tier.

### 3.2 Target Layered Architecture

```mermaid
flowchart LR
    subgraph UX["Presentation & Interfaces"]
        TUI["TUI (100% k9s + Split-Pane AI Drawer + :dash SRE Cockpit)"]
        CLI["Headless CLI (kais health / diagnose / ask / audit)"]
        MCP_SRV["MCP Server (kais mcp -> Antigravity / Claude / Cursor)"]
        WEB["Remote Attach (kais attach / Optional Read-Only Web Relay)"]
    end

    subgraph CORE["kais Core Control Plane (In-Process or kaisd Daemon)"]
        ROUTER["Model-Agnostic LLM Router (Gemini / Claude / OpenAI-Compat / Bedrock / Ollama-vLLM)"]
        AGENT["Bounded SRE Agent Loop (ReAct, Budgets, Cancel, Runbooks, Audit Log)"]
        REDACT["Mandatory Secret & PII Redaction Middleware"]
        GUARD["Safety Policy Gate (Observe / Propose+DryRun / Auto-Safe + ReadOnly + CanI)"]
        HEALTH["2-Tier SRE Health Engine (12+ Deterministic Analyzers + Incident Correlator)"]
        GRAPH["Blast-Radius Context Graph (Fixed XRay + ScanForRefs + OwnerRefs + Ingress/Node/PDB)"]
        MCP_CLI["MCP Client (Prometheus / Loki / Tempo / ArgoCD / PagerDuty / Git)"]
    end

    subgraph DATA["Multi-Cluster & Remote Data Plane"]
        POOL["Multi-Cluster Watch Pool (Isolated Factory + Metrics Ring + Fresh Per-Call DAOs)"]
        TUNNEL["Remote Transport (SSH ProxyJump/SOCKS5, IAP/SSM/Tailscale, Auto-Reconnect PF)"]
        EXEC["Native Remote Exec & Ephemeral Debug (client-go remotecommand + v1.EphemeralContainer)"]
        STORE["Persistent Session & Incident Store (SQLite / BoltDB + Redacted Bundles)"]
    end

    UX --> CORE
    AGENT --> ROUTER
    AGENT --> REDACT
    AGENT --> GUARD
    AGENT --> MCP_CLI
    AGENT --> HEALTH
    AGENT --> GRAPH
    HEALTH --> POOL
    GRAPH --> POOL
    GUARD --> POOL
    GUARD --> EXEC
    POOL --> TUNNEL
    CORE --> STORE
```

---

## 4. Detailed Subsystem Designs

### 4.1 Model-Agnostic AI Provider & Routing Layer (`internal/ai/provider/`)

Avoid heavy third-party AI meta-frameworks that inflate the already-large 131 MB binary. Implement a clean `Provider` interface over standard `net/http` SSE/JSON streaming (~1,200 LOC total across all drivers):

```go
type Provider interface {
    Name() string
    Capabilities() Capabilities // Tools, Streaming, Vision, Reasoning, ContextWindow
    Stream(ctx context.Context, req CompletionRequest) (<-chan StreamEvent, error)
    ListModels(ctx context.Context) ([]ModelInfo, error)
}
```

| Driver | Protocol | Target Models / Backends | Use Case |
|---|---|---|---|
| `openai_compat` | OpenAI Chat/Responses SSE + Tool Calling | OpenAI, OpenRouter, Azure OpenAI, LiteLLM, **vLLM**, **LM Studio**, Groq, enterprise proxies | Covers 80% of cloud + self-hosted gateways with one driver |
| `gemini` | Google GenAI / Vertex AI REST SSE | `gemini-3.8-flash` (default fast/production), `gemini-3.5-flash-lite` (high-throughput triage), `gemini-3.5-pro` (deep RCA) | High context window (1M+ tokens) for large log/manifest dumps & Vertex ADC auth |
| `anthropic` | Anthropic Messages API SSE (+ Vertex/Bedrock) | `claude-sonnet-5`, `claude-opus-5` | Deep SRE reasoning, patch synthesis, postmortems |
| `bedrock` | AWS Bedrock Converse Stream API (AWS SDK v2 already in `go.mod`!) | Enterprise AWS-hosted models | Zero-egress AWS IAM / SSO environments (reuses `aws-sdk-go-v2` already transitive in `reference/k9s/go.mod#L100-L117`) |
| `ollama` | Ollama Native HTTP + OpenAI-compat | Local quantized open weights (`gemma-3`, `gemma-4-26b-a4b-it`, Llama/Qwen) | **100% air-gapped / offline / zero-egress** local laptop or bastion |

**Key Model-Agnostic Capabilities**:
- **Profile & Tier Routing**: Configure named profiles (`fast`, `deep`, `local`) and bind per-cluster policies in `kais.yaml` (e.g., `prod-*` contexts locked to `profile: internal-vllm` or `vertex-vpc` with `strictRedaction: true`; `dev-*` contexts allow `gemini-3.8-flash`).
- **Hot-Switch Model in TUI**: `:model <profile>` or `Ctrl-M` inside the AI drawer switches active provider/model mid-conversation without losing chat history.
- **Credential Hygiene**: Never store raw API keys in `kais.yaml`; support `apiKeyEnv: GEMINI_API_KEY`, `apiKeyCmd: "op read ..."`, OS keyring, or Cloud ADC/AWS IAM.

### 4.2 In-Process K8s Tool Registry, Redaction & Safety Gate (`internal/ai/tools/`, `internal/ai/redact/`, `internal/ai/policy/`)

**Read-Only Tools (Zero `kubectl` Subprocess Spawns)**:
1. `list_resources(gvr, namespace, labelSelector, onlyFaults)` — uses fresh per-call DAO + `watch.Factory.List(..., wait=true)` with compact `TableData` formatting (saves 80–90% tokens vs raw JSON).
2. `get_resource_yaml(gvr, fqn)` — `dao.ToYAML(obj, false)` piped through Redaction Middleware.
3. `describe_resource(gvr, fqn)` — `dao.Describe` (includes Kubernetes Events) piped through Redaction Middleware.
4. `get_pod_logs(fqn, container, previous, tailLines, sinceSeconds, grep)` — `dao.Pod.Logs` direct `rest.Request` stream (clean UTF-8, bounded byte/line cap, regex scrubbed).
5. `get_events(namespace, involvedObject, warningOnly)` — structured, deduplicated, chronologically grouped events.
6. `get_blast_radius(gvr, fqn)` — traverses fixed XRay downward tree + `OwnerExtender` upward ownership + `dao.ScanForRefs` consumer fan-out + `Node`/`EndpointSlice`/`PDB`/`HPA` links.
7. `get_metrics(scope, fqn)` — Node/Pod/Container CPU/MEM usage vs requests/limits via `client.NewMetricsServer`.
8. `get_helm_release(namespace, release)` — release status, history, notes, redacted values/manifest diff.
9. `get_health_findings(namespace, severity)` — structured output from Tier-1 deterministic analyzers.
10. `check_rbac(subject, gvr, verb, namespace)` — `dao.Policy` + `APIClient.CanI`.

**Mandatory Secret & PII Redaction Pipeline (`internal/ai/redact/`)**:
- **Structural YAML/Object Scrubbing**:
  - `v1/Secret`: strip all `data` and `stringData` values; preserve key names, `type`, metadata, and byte lengths (`"tls.key": "<REDACTED:1679 bytes>"`).
  - `Pod`/`Workload`/`ConfigMap`: strip `kubectl.kubernetes.io/last-applied-configuration` annotations; mask `env[].value` when `env[].name` matches `(?i)(SECRET|TOKEN|PASS|PWD|KEY|AUTH|CRED|DSN|CONN|PRIVATE|CERT|COOKIE)`.
  - `Helm`: strip embedded `Kind: Secret` documents from rendered manifests and redact matching keys in `values.yaml`.
- **Log & Event Stream Scrubbing**: Regex + entropy redactor for Bearer/JWT tokens, PEM private keys, AWS/GCP/GitHub/Slack credentials, Basic-Auth URLs, and configurable custom org patterns (`redactPatterns:` in `kais.yaml`).
- **Transparency Indicator**: AI drawer header displays redaction count (e.g., `[Redacted: 4 secrets]`) and allows inspecting the exact redacted payload (`Ctrl-V` "Inspect Context") before sending.

**3-Tier Safety & Remediation Gate (`internal/ai/policy/`)**:
1. **`observe` (Default for unknown/prod contexts & forced whenever `--readonly` or `Context.ReadOnly` is true)**: Mutating tools are completely stripped from the LLM tool schema and blocked at execution time.
2. **`propose` (Default for writable dev/staging contexts)**: AI can call `propose_remediation(action, target, patch/command, rationale)`. `kais` executes a Kubernetes **Server-Side Dry-Run** (`DryRunAll`), renders a colorized unified diff + impact summary (including PDB/blast-radius check) in a confirmation modal, and executes via in-process DAO/client-go **only after explicit human approval**, then watches the target for 60s to verify recovery.
3. **`auto-safe` (Explicit opt-in per context + action allowlist)**: Permits bounded low-risk actions (e.g., deleting evicted pods, restarting a stalled single replica in dev) with rate limits and full JSONL audit logging.

### 4.3 Two-Tier SRE Health Check Engine (`internal/sre/health/`)

Fixes the broken `PulseHealth` design where 12/16 GVRs are blind and a single RBAC denial halts the entire scan:

- **Execution Model**: Parallel, RBAC-isolated analyzers (if `Nodes` returns 403, mark `NodesAnalyzer: skipped (RBAC)` and continue all others). Bounded worker pool with context-scoped cancellation and incremental informer event triggers.
- **Tier 1: 12 Built-In Deterministic Analyzers (0 LLM Tokens, <500ms)**:
  1. **Pod Crash & OOM Analyzer**: Inspects `ContainerStatuses` + `InitContainerStatuses` + `LastTerminationState.Terminated` (`ExitCode 137` OOMKilled, `139` SIGSEGV, `143` SIGTERM, `CrashLoopBackOff`, `ImagePullBackOff`, `CreateContainerConfigError`, restart velocity spikes).
  2. **Scheduling & Storage Analyzer**: `Pending` pods with `PodScheduled=False`, `FailedScheduling` events, `PVC` stuck `Pending`/`Lost`, `WaitForFirstConsumer`, `FailedMount`/`FailedAttachVolume`.
  3. **Node Pressure & Taint Analyzer**: Full `NodeCondition` evaluation (`Ready`, `MemoryPressure`, `DiskPressure`, `PIDPressure`, `NetworkUnavailable`), `Unschedulable`, `NoExecute` taints, CPU/MEM/Pod allocatable saturation.
  4. **Workload Rollout & Replica Analyzer**: `Deployment`/`StatefulSet`/`DaemonSet` progress deadline exceeded, unavailable replicas, stuck rollouts, failed `Job`/`CronJob` backoff limit exceeded.
  5. **Networking & Ingress Analyzer**: `Service` with 0 ready `EndpointSlice` addresses, `LoadBalancer` stuck `<pending>`, `Ingress`/Gateway dangling service/port references, `NetworkPolicy` isolation mismatches, CoreDNS pod/error health.
  6. **Autoscaling & Disruption Analyzer**: `HPA` at `maxReplicas` or `ScalingLimited`/`FailedGetResourceMetric`; `PDB` with `DisruptionsAllowed == 0` (drain blocker).
  7. **Quota & Capacity Analyzer**: `ResourceQuota` >85% utilization, `LimitRange` violations, pods missing requests/limits (BestEffort QoS in prod).
  8. **Certificate & Secret Expiry Analyzer**: Local x509 `NotAfter` parsing on `kubernetes.io/tls` Secrets (warn <30d, crit <7d; inspects cert metadata only, never private keys!) + `cert-manager` `Certificate`/`Challenge` CRD status.
  9. **Event Storm Correlator**: Time-windowed (last 15m/1h) deduplication and grouping of `Warning` events by `InvolvedObject` + `Reason`.
  10. **Helm & GitOps Drift Analyzer**: Failed/pending-upgrade Helm releases; optional CRD health checks for ArgoCD `Application` (`Degraded`/`OutOfSync`) and Flux `Kustomization`/`HelmRelease`.
  11. **Security Posture Analyzer**: Rolls up `vul.ImgScanner` critical/high CVEs (when enabled), privileged/hostNetwork pods, default SA token automount risks.
  12. **Cluster & Control Plane Sanity**: API server latency/connectivity, namespace stuck `Terminating` (finalizer detection), deprecated API versions on CRDs.
- **Incident Correlation Engine**: Uses the fixed Blast-Radius Graph to group related Tier-1 findings into unified **Incidents** (e.g., `Node MemoryPressure` + 8 `Evicted` Pods + 2 `Degraded` Deployments = **1 Root Incident** with deterministic score `0–100`).
- **Tier 2: AI Root-Cause Synthesis**: Triggered on demand (`Shift-I` on any Incident) or via budgeted background triage for `Critical` incidents — sends the compact redacted Incident + XRay subgraph + previous logs to the active LLM profile for RCA, verification steps, and proposed dry-run remediation.

### 4.4 TUI UX Upgrade: Persistent AI Copilot Drawer & SRE Dashboard (`internal/view/ai_*.go`, `internal/view/dash.go`)

Solving every `derailed/tview v0.8.5` constraint discovered in Section 2.3:

1. **Split-Pane Layout Without Breaking `main` Indices**:
   - In `reference/k9s/internal/view/app.go#L170-L177`, replace `main.AddItem(a.Content, 0, 10, true)` with `main.AddItem(a.Workspace, 0, 10, true)` where `a.Workspace` is a `*tview.Flex` (`FlexColumn` right-docked 38–42% width, toggleable to bottom-docked `FlexRow` on narrow terminals `<120` cols).
   - `a.Content` stays live and auto-refreshing while the user chats, inspects AI findings, or streams an RCA in `a.AIDrawer`!
   - Coordinate fullscreen child views (`Log`/`LiveView`/`Details`): instead of `tview.Flex.SetFullScreen(true)` overwriting the whole screen, expand inside `a.Content`'s bounds when the AI drawer is open (or toggle drawer off automatically).
2. **Global Keyboard Focus Guard**:
   - Add an `IsInputFocused() bool` check in `App.keyboard` (`reference/k9s/internal/view/app.go#L246-L252`): when focus is inside the AI composer, pass printable runes (`:`, `?`, `-`, `[`, `]`) and editing keys (`Ctrl-A`, `Ctrl-E`, `Ctrl-U`, `Ctrl-W`) straight to the composer, and intercept `Ctrl-C` to cancel an active LLM stream (`return nil`) instead of terminating `kais`.
3. **Safe Streaming Markdown Renderer (`internal/ui/markdown.go`)**:
   - Pre-wrap Markdown text to `innerWidth` using `mattn/go-runewidth` / `rivo/uniseg` (both already in `reference/k9s/go.mod#L24,L318`!) and call `SetWrap(false)` to completely bypass `derailed/tview`'s byte-slicing UTF-8 bug.
   - Escape `[` / `]` via `tview.Escape()` before emitting tview color tags (headers, bold, code blocks, diffs, severity badges).
   - Coalesce streaming LLM tokens into a 40ms flush ticker (eliminating $O(N)$ `reindexBuffer` thrash on every token).
   - Embed interactive `TextView` regions (`["act_0"]...[""]`) for clickable/Tab-selectable **Action Chips**: `[Jump to Resource]`, `[Open Prev Logs]`, `[Preview Dry-Run Diff]`, `[Copy Block (OSC52)]`.
4. **Multi-Line Chat Composer (`internal/ui/chat_input.go`)**:
   - Build a clean ~200-LOC custom `tview.Box` primitive supporting cursor navigation, multi-line editing (`Ctrl-J` / `Alt-Enter` newline, `Enter` submit), prompt history (`Up`/`Down`), `@pod/name` / `/runbook` autocomplete, paste-burst detection (handling rapid multi-line pastes without premature submit), and `Ctrl-X` handoff to `$K9S_EDITOR`/`$EDITOR` for huge prompts.
5. **SRE Command Center Dashboard (`:dash` / `:sre` / `Shift-D`)**:
   - Four-quadrant keyboard-first `tview.Flex` cockpit (keeping legacy `:pulse` intact):
     - **Top Bar**: Cluster Health Score (`0–100`), Active Context/Namespace, Active LLM Profile & Redaction Shield status, Node/Pod/CPU/MEM/Storage saturation bars.
     - **Left Main**: Correlated Active Incidents table (Severity, Root Resource, Symptom, Blast Radius, Age) — `Enter` drills into resource, `Shift-I` streams AI RCA in the right drawer.
     - **Bottom Left**: Clustered Warning Event Stream + Quota/HPA/PDB/Cert Risk Watchlist.
     - **Right Dock (Toggleable `Ctrl-T`)**: Live AI SRE Copilot Drawer pre-seeded with active view/selection context.

### 4.5 Remote Work, Multi-Cluster Fleet & Daemon Architecture (`internal/remote/`, `cmd/serve.go`, `cmd/cli.go`)

"Remote work" in Kubernetes SRE spans four distinct real-world workflows; `kais` should solve all four cleanly:

| Remote Workflow | Problem in Current `k9s` | Target `kais` Solution |
|---|---|---|
| **1. Private VPC / Bastion / Air-Gapped Clusters** | Only static HTTP `proxy.address`; `kubectl` subprocess ignores proxy; `shellPod` hardcodes public `busybox:1.37.0`; Grype tries internet DB update | Native SSH `ProxyJump`/SOCKS5 dialer injected into `rest.Config.Dial` (`golang.org/x/crypto/ssh` already in `reference/k9s/go.mod#L389`!); pluggable exec tunnel providers (GCP IAP, AWS SSM, Azure Bastion, Tailscale); propagate proxy/dialer to native exec; configurable private image mirrors & air-gapped local LLM (`ollama`/`vLLM`) |
| **2. Unreliable Remote Networks / SSH Disconnects** | TUI exit or context switch kills all informers and port-forwards; pod restart drops port-forwards permanently | Optional **`kaisd` background daemon** (runs on jumpbox, laptop, or in-cluster) owning multi-cluster `watch.Factory` pools, **auto-reconnecting workload-level port-forwards**, continuous Tier-1 SRE health watchers, and SQLite/BoltDB session persistence. Thin TUI attaches via `kais attach --remote ssh://bastion` (or mTLS gRPC) and resumes exact state after VPN/SSH drops |
| **3. Non-Interactive / Remote Automation / ChatOps / CI** | `--headless` only hides header; cannot script health checks or RCA from CI/Slack/PagerDuty/AI agents | First-class headless subcommands: `kais health --format json|sarif|md`, `kais diagnose pod/api -n prod`, `kais ask "why did checkout latency spike?"`, and **`kais mcp`** (stdio/SSE MCP server exposing read-only/policy-gated K8s + SRE tools to remote coding/SRE agents) |
| **4. Remote Debugging & Team Incident Handoff** | `kubectl exec` fails on distroless/CrashLooping pods; `Ctrl-S` dumps raw unredacted CSV/text locally | Replace `kubectl exec` with in-process `client-go/tools/remotecommand` + native **ephemeral debug containers** (`v1.EphemeralContainer`); export redacted **Incident Handoff Bundles** (`.md`/`.json` containing XRay subgraph, events, logs, metrics, AI RCA, and audit log) with OSC52 clipboard copy; optional read-only Web/Terminal relay (`kais share --readonly`) for pair-debugging |

---

## 5. Phased Implementation Roadmap (What To Do Next)

```mermaid
flowchart LR
    P0["Phase 0: Foundation & Parity Guardrails (Wk 1-2)"] --> P1["Phase 1: Model-Agnostic AI Core + Redaction + Headless CLI (Wk 3-5)"]
    P1 --> P2["Phase 2: Native TUI Copilot Drawer + AIExtender + Contextual Troubleshooter (Wk 6-8)"]
    P2 --> P3["Phase 3: 2-Tier SRE Health Engine + Fixed Graph + :dash Command Center (Wk 9-11)"]
    P3 --> P4["Phase 4: Guided Dry-Run Remediation + Runbooks + MCP Client/Server (Wk 12-14)"]
    P4 --> P5["Phase 5: Remote Work (SSH/Bastion Dialer, Native Exec/Debug, kaisd Daemon & Fleet) (Wk 15-18)"]
```

### Phase 0 — Foundation, Branding, Rebase Discipline & Bug Pre-Fixes (Weeks 1–2)
**Goal**: Establish `kais` identity, zero-regression CI, config coexistence, and fix critical concurrency/safety hazards in the base layer before writing AI code.
- [ ] **Branching & Repo Hygiene**: Set up `upstream` (`derailed/k9s`) remote + clean `kais` integration branch; keep `go.mod` module path intact initially to eliminate 435-file rebase churn; update `Makefile`, `.goreleaser.yml`, `Dockerfile`, CLI binary name (`kais`), `UserAgent`, ASCII logo, and release-check URL (Apache-2.0 Section 6 compliance).
- [ ] **Isolated Config Subsystem (`internal/config/kais.go`)**: Create `kais.yaml` + JSON schema + `fsnotify` hot-reload (leaving `config.yaml` and `k9s.json` 100% vanilla k9s-compatible, with fallback reading of `~/.config/k9s/{skins,plugins,aliases,views,jumps}`).
- [ ] **Concurrency & Safety Pre-Fixes**:
  - Add thread-safe factory constructors (`dao.NewAccessor(f, gvr)`) so AI/SRE code never mutates global `dao.accessors` or `model.Registry` singletons.
  - Fix ReadOnly enforcement bug on `ReplicaSet.bindKeys` (`reference/k9s/internal/view/rs.go#L36-L40`) and add data-layer ReadOnly guard wrapper.
  - Fix XRay `treeHydrate` `TreeNode.Children` mutex race (`reference/k9s/internal/model/tree.go#L296-L302`) and `EphemeralContainers` index bug (`reference/k9s/internal/xray/pod.go#L98-L102`).
- [ ] **Verification Gate**: `go test -race ./...` + `golangci-lint run` green in CI.

### Phase 1 — Model-Agnostic AI Engine, Secret Redaction & Headless CLI (Weeks 3–5)
**Goal**: Prove value immediately via fast headless CLI (`kais ask`, `kais diagnose`, `kais health`) before touching TUI layout complexity.
- [ ] **Provider Abstraction (`internal/ai/provider/`)**: Implement `openai_compat` (OpenAI, OpenRouter, Azure, LiteLLM, vLLM, LM Studio), `gemini` (`gemini-3.8-flash`, `gemini-3.5-flash-lite`, `gemini-3.5-pro`), `anthropic` (`claude-sonnet-5`, `claude-opus-5`), and `ollama` drivers with SSE streaming, tool calling, retries, and token accounting.
- [ ] **Mandatory Redaction Middleware (`internal/ai/redact/`)**: Implement structural K8s Secret/Env/Helm/annotation scrubbing + log/event credential regex redaction with exhaustive adversarial unit tests (zero raw secret leakage).
- [ ] **In-Process K8s Toolset (`internal/ai/tools/`)**: Wire `list_resources`, `get_resource_yaml`, `describe_resource`, `get_pod_logs`, `get_events`, `get_metrics`, `get_helm_release`, `check_rbac` over isolated `watch.Factory` + fresh per-call DAOs with `ReadOnly` + `CanI` enforcement.
- [ ] **Bounded Agent Loop (`internal/ai/agent/`)**: ReAct loop with `MaxTurns`, token budget, wall-clock timeout, cancellation, and structured JSONL audit log.
- [ ] **Headless Subcommands (`cmd/ask.go`, `cmd/diagnose.go`)**: Enable `kais diagnose pod/api -n prod --profile fast` and `kais ask "why are pods pending?"` from any terminal or CI pipeline.

### Phase 2 — Native Split-Pane AI Copilot Drawer & Universal `AIExtender` (Weeks 6–8)
**Goal**: Bring seamless, keyboard-first AI troubleshooting directly inside the `k9s` TUI without suspending watchers or breaking any keybinding.
- [ ] **Split-Pane Workspace Container**: Wrap `a.Content` inside `a.Workspace` (`tview.Flex`) at `main` slot `1` (`reference/k9s/internal/view/app.go#L170-L177`), toggleable via **`Ctrl-T`** (or `:ai`), adapting right-dock vs bottom-dock by terminal width.
- [ ] **Global Keyboard Focus Guard**: Add `IsInputFocused()` to `App.keyboard` (`reference/k9s/internal/view/app.go#L246-L252`) so `:`, `?`, `-`, `[`, `]`, `Ctrl-A`, `Ctrl-P` never hijack typing and `Ctrl-C` cancels active LLM streams cleanly.
- [ ] **Streaming Markdown + Action Chips (`internal/ui/markdown.go`)**: Pre-wrapped `runewidth`/`uniseg` renderer (`SetWrap(false)`), `tview.Escape()` before tags, 40ms flush coalescing, OSC52 single-block copy, and interactive `TextView` region chips (`[Jump]`, `[Prev Logs]`, `[Copy]`).
- [ ] **Multi-Line Chat Composer (`internal/ui/chat_input.go`)**: Custom `tview.Box` multi-line editor with paste-burst detection, history, `@resource` completion, and `$EDITOR` handoff (`Ctrl-X`).
- [ ] **Universal `AIExtender` + Non-Table Hooks**: Inject `NewAIExtender` at `Command.componentFor` (`reference/k9s/internal/view/command.go#L336-L350`) binding **`Shift-I`** (Diagnose) and **`Shift-E`** (Explain) across all resource tables & CRDs, plus explicit `Shift-I` hooks in `Log` (analyze error logs), `LiveView` (explain YAML), and `Xray` (blast-radius RCA).
- [ ] **Special Command Routing**: Add `:ai [query]`, `:model <profile>`, `:dash` in `Command.specialCmd` + `config/alias.go` autocomplete.

### Phase 3 — Two-Tier SRE Health Engine, Blast-Radius Graph & `:dash` Command Center (Weeks 9–11)
**Goal**: Turn `kais` into a genuine proactive SRE cockpit that catches real production failures instantaneously and correlates root causes.
- [ ] **Blast-Radius Graph (`internal/sre/graph/`)**: Extend fixed XRay with upward `ownerReferences`, reverse `dao.ScanForRefs`, `Pod->Node`, `Service->EndpointSlice`, `Ingress->Service`, `PVC->PV->StorageClass`, `HPA/PDB/NetworkPolicy` edges, and preserve 0-pod/broken workloads instead of pruning them.
- [ ] **Tier-1 Deterministic Analyzers (`internal/sre/health/`)**: Implement all 12 RBAC-isolated analyzers (CrashLoop/OOM, Pending/PVC, Node Pressure/Taints, Rollout, Service/Ingress/DNS, HPA/PDB, Quota, TLS/Cert Expiry, Event Storm, Helm/GitOps, Vuln Rollup, Control Plane) + Incident Correlator + `kais health --format json|sarif|md`.
- [ ] **Fix Metrics Ring Buffer**: Replace broken `dao.MxRecorder` with context-aware ring buffer (fixing stale context metrics, N+1 calls, and 100% namespace sparkline bug).
- [ ] **SRE Command Center (`:dash` / `Shift-D`)**: 4-quadrant keyboard-first TUI dashboard showing Cluster Health Score, Correlated Incidents, Golden Signals/Capacity Risks, and Event Clusters with 1-key AI RCA drill-down (keeping legacy `:pulse` intact).

### Phase 4 — Guided Safe Remediation, SRE Runbooks & MCP Ecosystem (Weeks 12–14)
**Goal**: Move from diagnosis to verified, auditable remediation and connect `kais` to external observability & agent ecosystems.
- [ ] **Dry-Run Remediation Workflow**: Server-Side Dry-Run (`DryRunAll`) -> colorized unified YAML diff + blast-radius/PDB warning modal -> explicit human confirm -> in-process DAO/client-go apply -> 60s automated recovery verification watcher.
- [ ] **SRE Runbooks Engine (`internal/sre/runbooks/`)**: Load user/team YAML/Markdown playbooks from `~/.config/kais/runbooks/` matched to fault signatures (`OOMKilled`, `ImagePullBackOff`, `NodeDiskPressure`, etc.) to ground LLM diagnoses in org-specific SOPs.
- [ ] **Dual-Mode MCP (`internal/mcp/`)**:
  - **MCP Client**: Connect to external Prometheus, Loki, Tempo/Jaeger, Datadog, ArgoCD, PagerDuty, and Git MCP servers so the SRE agent correlates cluster state with metrics, traces, alerts, and recent deploys.
  - **MCP Server (`kais mcp`)**: Expose `kais`'s redacted informer-backed K8s tools, Blast-Radius Graph, and Tier-1 Health Engine to external AI coding/ops agents.
- [ ] **AWS Bedrock Driver**: Add Bedrock Converse streaming driver leveraging existing `aws-sdk-go-v2` dependencies.

### Phase 5 — Remote Work, Multi-Cluster Fleet & `kaisd` Daemon Mode (Weeks 15–18)
**Goal**: Make `kais` resilient and collaborative for distributed SREs operating private, air-gapped, and multi-cluster fleets.
- [ ] **Native Remote Transport (`internal/remote/transport/`)**: SSH `ProxyJump`/SOCKS5 dialer injected into `rest.Config.Dial` (plus fixing proxy propagation into exec/shell), cloud tunnel adapters (GCP IAP, AWS SSM, Tailscale), and private registry mirror config for debug/shell pods.
- [ ] **Native In-Process Exec & Ephemeral Debug**: Replace `kubectl exec` shell-out with `client-go/tools/remotecommand` and add native `v1.EphemeralContainer` debugging (`Shift-B` or AI-suggested debug container on crashing/distroless pods).
- [ ] **Persistent Daemon (`kaisd`) & Multi-Cluster Watch Pool**: Run isolated `client.Connection` + `watch.Factory` pools per cluster; auto-reconnecting workload-level port-forwards; persistent SQLite/BoltDB investigation history; thin-client attach (`kais attach --remote ...`) surviving SSH/VPN disconnects; `:fleet` multi-cluster health view.
- [ ] **Incident Handoff & Collaborative Share**: Redacted portable Incident Bundles (`.kais-bundle.json`/`.md`), OSC52 copy, and optional read-only web/terminal relay (`kais share --readonly`).

---

## 6. Immediate Next Actions (Sprint 1 Checklist — Start Here)

Execute these 6 concrete engineering tasks first to establish momentum with zero wasted work:

1. **Create ADR-001 (Architecture & Rebase Policy)** in `docs/adr/001-kais-architecture.md` locking: binary name (`kais`), internal module retention strategy (`github.com/derailed/k9s`), separate `kais.yaml` config, and zero-collision keymap (`Ctrl-T`, `Shift-I`, `Shift-E`, `Shift-D`).
2. **Stand Up `kais` Build & CI Pipeline**: Add `kais` build target alongside `k9s` parity tests (`go test -race ./...` + `golangci-lint run`).
3. **Ship Phase 0 Concurrency & Safety Pre-Fixes**: Add `dao.NewAccessor` factory helper, fix `rs.go` ReadOnly gap, and fix XRay `TreeNode.Children` race + `EphemeralContainers` index bug with regression unit tests.
4. **Build `internal/ai/redact/` + Test Suite First**: Write redaction middleware and adversarial test vectors (Secrets, Helm values, `last-applied-configuration`, env vars, JWT/PEM/cloud keys in logs) before writing a single outbound LLM HTTP call.
5. **Build `internal/ai/provider/` (`openai_compat` + `gemini` + `anthropic` + `ollama`) + `internal/ai/tools/` (Read-Only)**: Wire `kais diagnose <resource>` and `kais ask "<question>"` as a working vertical slice against a real or kind/minikube cluster.
6. **Build the TUI Split-Pane Spike**: Wrap `a.Content` in `a.Workspace` (`Flex`), add the `IsInputFocused()` keyboard guard in `view/app.go`, and test streaming pre-wrapped Markdown + `Ctrl-C` stream cancel inside a real terminal & tmux session.

---

## 7. Key Architectural Trade-Offs & Decisions Needed Before Implementation

| Decision | Recommended Option | Alternative | Trade-Off |
|---|---|---|---|
| **Go Module Path** | Keep `github.com/derailed/k9s` internally; rebrand binary `kais`, CLI, logo, User-Agent, release URL | Rename module across 435 files (`1,166` imports) | Keeping module path makes upstream `k9s` security/K8s-version rebases near-trivial; rename only if publishing `kais` as an importable Go library |
| **Config Layout** | Separate `kais.yaml` + `KAIS_CONFIG_DIR` with read-only fallback to `~/.config/k9s/` | Extend `config.yaml` and patch `k9s.json` | Separate `kais.yaml` keeps 100% compatibility with vanilla `k9s` (`additionalProperties: false`) and isolates AI/remote secrets & profiles |
| **TUI Library** | Stay on `derailed/tview v0.8.5` with thin custom `ChatInput` + pre-wrapped Markdown renderer | Migrate/embed Bubble Tea (`charmbracelet`) | Staying on `tview` preserves 100% of existing `k9s` views, skins, and dialogs immediately with zero rewrite risk |
| **Daemon Rollout (`kaisd`)** | Build core packages cleanly decoupled from TUI from Day 1 (in-process first), then expose over gRPC/SSH in Phase 5 | Build `kaisd` client-server split in Phase 1 | In-process first ships usable AI troubleshooting & SRE health checks in weeks rather than months while keeping `kaisd` a clean transport wrapper later |
| **Default AI Safety Mode** | `observe` (read-only) by default; `propose` (dry-run diff + confirm) opt-in per context | `propose` enabled globally | Prevents accidental mutations on production clusters on first launch |
