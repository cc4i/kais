---
slug: phase0-kaiscore-foundation
kind: spec
status: draft
---

# Spec: Phase 0 — Standalone `kaiscore` Module, 3-Rule Firewall & Config Foundation

**Linked Intent**: [`docs/intent/2026-11-30-phase0-kaiscore-foundation-intent.md`](../intent/2026-11-30-phase0-kaiscore-foundation-intent.md)  
**Author**: Architect Agent  
**Date**: 2026-11-30 (Updated 2026-12-01 for v3.0 Centralized Orchestrator)  
**Status**: Draft  

---

## 1. Overview & Scope

- **Summary**: Establish the standalone Go module `github.com/cc4i/kais/kaiscore`, root `go.work`, 3-rule `depguard` architectural firewall, v3.0 architectural decision record `docs/adr/001-kaiscore-architecture.md`, foundational pure-domain types (`kaiscore/pkg/engine`, including `RoutingTier`, `ViewKind`, and `ActionChip` contracts for the centralized orchestrator and generative Bubble Tea TUI), and schema-validated `kais.yaml` (`apiVersion: kais.io/v1alpha1`) configuration loader (`kaiscore/pkg/config`) supporting System 1 / System 2 model routing profiles.
- **Target Users**: Kubernetes SREs configuring `kais`, and `kais` contributors implementing Milestones 002–006.
- **In Scope**:
  - `docs/adr/001-kaiscore-architecture.md` (locking v3.0 Centralized System-1/System-2 Orchestrator, typed `ViewSpec` generative TUI on Bubble Tea Path D with `k9s` keybindings, and K8s-native deep signals)
  - `go.work`, `kaiscore/go.mod`, `.golangci.yml`, `kaiscore/.golangci.yml`
  - `kaiscore/pkg/engine` pure-domain value types and validation enums (`PolicyMode`, `RedactionMode`, `ResourceRef`, `ModelProfile`, `RoutingTier`, `ViewKind`, `ActionChip`)
  - `kaiscore/pkg/config` (`kais.yaml` Draft-07 JSON Schema with `system1Profile`/`system2Profile`/`asyncEnrichment`, XDG/`KAIS_CONFIG_DIR` loader, defaults, `--airgapped` endpoint validator, read-only `~/.config/k9s/` fallback discovery)
  - Behavioral unit tests (`go test -race ./...`) and AST firewall verification tests
- **Out of Scope**:
  - Live K8s client (`pkg/k8s`), K8s-native signal extractor (`pkg/signals`), analyzers (`pkg/health`), graph (`pkg/graph`), redactor (`pkg/redact`), centralized `pkg/orchestrator`, ADK runtime (`pkg/agent`), headless CLI (`cmd/kais-cli`) -> Milestone 002.
  - Bubble Tea Generative TUI (`cmd/kais-tui`) -> Milestone 003.
  - Any modification of `reference/k9s/` -> read-only reference only (Path C `tview` fork retired).

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Standalone `kaiscore` Workspace & 3-Rule Firewall
**As a** `kais` engineer  
**I want** `kaiscore` to build and test independently with automated `depguard` import rules  
**So that** UI frameworks, raw `k8s.io/*` types, and `adk/v2` SDK internals never leak across package boundaries.

#### Scenario 1.1: Standalone build and race-free unit tests
```gherkin
Given a clean checkout with `go.work` and `kaiscore/go.mod` (`module github.com/cc4i/kais/kaiscore`)
When a developer runs `cd kaiscore && go test -race ./...` and `make verify`
Then all unit tests pass with exit code 0
And `kaiscore/go.mod` contains zero dependencies on `github.com/derailed/k9s`, `tview`, `tcell`, or `charmbracelet`
```

#### Scenario 1.2: Firewall rejects prohibited cross-boundary imports
```gherkin
Given `.golangci.yml` configures all 3 `depguard` rules (kaiscore isolation, k8s.io boundary, adk/genai boundary)
When an AST or `depguard` import audit scans `kaiscore/pkg/engine` and `kaiscore/pkg/config`
Then zero imports from `github.com/derailed/k9s`, `k8s.io/`, `google.golang.org/adk/`, or `google.golang.org/genai/` are permitted
And introducing any prohibited import fails the firewall test and linter check
```

---

### Story 2: Schema-Validated `kais.yaml` Loading & Safe Defaults
**As a** Kubernetes SRE  
**I want** `kais` to load `KAIS_CONFIG_DIR/kais.yaml` with strict schema validation and safe read-only defaults  
**So that** typos fail fast and vanilla `k9s` `config.yaml` is never modified or broken.

#### Scenario 2.1: Default configuration when `kais.yaml` does not exist
```gherkin
Given `KAIS_CONFIG_DIR` points to an empty temporary directory
And no `kais.yaml` file exists
When `config.Load(opts)` is called
Then it succeeds without creating or modifying any files in `~/.config/k9s/`
And returns `APIVersion == "kais.io/v1alpha1"`
And returns `Policy.DefaultMode == engine.PolicyObserve`
And returns `Redaction.Mode == engine.RedactionSafeProjection`
And returns `AI.AsyncEnrichment == true`
```

#### Scenario 2.2: Strict Draft-07 schema validation rejects unknown fields and bad apiVersion
```gherkin
Given a `kais.yaml` file containing an unknown top-level key `unknownField: true` or unsupported `apiVersion: kais.io/v99`
When `config.Load(opts)` is called
Then it returns a structured `ValidationError` naming the offending field path
And refuses to fall back silently to partial config
```

#### Scenario 2.3: Read-only `~/.config/k9s/` fallback discovery
```gherkin
Given a temporary `K9S_CONFIG_DIR` containing `skins/`, `plugins.yaml`, and `aliases.yaml`
And `kais.yaml` leaves legacy fallback enabled (default)
When `config.Load(opts)` resolves external asset paths
Then `Fallback.K9sDir` records existing readable paths for `skins`, `plugins`, and `aliases`
And file modification timestamps in `K9S_CONFIG_DIR` remain unchanged
```

---

### Story 3: Air-Gapped Mode & System 1 / System 2 Profile Hygiene
**As a** security-conscious platform engineer in an isolated VPC  
**I want** `--airgapped` mode to reject public LLM endpoints across both System 1 and System 2 profiles and require env-var credential references  
**So that** cluster metadata can never accidentally leave my network boundary or leak secrets on disk.

#### Scenario 3.1: Air-gapped mode blocks public endpoints
```gherkin
Given a `kais.yaml` with `airgapped: true` (or CLI override `Airgapped: true`)
And a System 1 (`provider: gemini-decision`) or System 2 (`provider: gemini` / `openai-compat`) profile pointing to a public endpoint or omitting a local/private `baseURL`
When `config.Load(opts)` validates the configuration
Then it returns an `AirgappedViolationError` identifying the non-local profile
```

#### Scenario 3.2: Air-gapped mode permits localhost and private VPC endpoints
```gherkin
Given `airgapped: true`
And all active model profiles point to `http://127.0.0.1:11434/v1` or `https://vllm.internal.corp.local/v1` (or RFC1918 IP `http://10.20.30.40:8000/v1`)
When `config.Load(opts)` validates the configuration
Then validation succeeds with exit/error `nil`
```

#### Scenario 3.3: Plaintext API keys rejected in `kais.yaml`
```gherkin
Given a `kais.yaml` containing a literal secret key field `apiKey` instead of `apiKeyEnv`
When `config.Load(opts)` validates against the Draft-07 JSON Schema
Then validation fails because `additionalProperties: false` rejects `apiKey`
```

#### Scenario 3.4: System 1 (`gemini-decision-1`) and System 2 profile references validated
```gherkin
Given a `kais.yaml` declaring `ai.system1Profile: "s1-decision"` (`provider: gemini-decision`, `model: gemini-decision-1`) and `ai.system2Profile: "deep"`
When `ai.profiles` is missing the referenced `"deep"` profile
Then `config.Load(opts)` returns a structured `ValidationError` naming `ai.system2Profile`
And when both profiles exist in `ai.profiles`, `config.Load(opts)` resolves both cleanly
```

---

## 3. Architecture & Interface Contracts

### 3.1 Centralized System-1/System-2 Orchestrator, Generative TUI & 3-Rule Firewall (v3.0)

`kais` uses a **Centralized Middle Layer (`kaiscore/pkg/orchestrator` + single shared `WorkspaceState`)** paired with a **Typed Generative Bubble Tea TUI (`cmd/kais-tui`, Path D locked with `k9s`-compatible keymap)**. Every interaction — whether a `k9s` shortcut (`j`/`k`, `:po`, `l`, `d`, `Esc`), a next-step guidance chip (`[1]`..`[4]`), a CLI command, or a natural-language request (`"analyze payment-api performance"`) — flows through one typed `Action` bus and mutates the exact same `WorkspaceState`.

1. **Tier 0 — Local Fast-Path (`0 ms`, offline-ready)**: Exact `k9s` shortcuts, view-stack navigation (`Esc`), and `kais undo` resolve instantaneously inside the Orchestrator via Pure-Go Core and emit an immediate `ViewSpec`, optionally firing non-blocking **async System 1 scoring** (`gemini-decision-1`) to surface anomalous columns or next-step guidance chips without stalling keystrokes.
2. **Tier 1 — System 1 Decision Model (`gemini-decision-1` via Google Decisions API; zero output tokens)**: Evaluates closed-set **Binary (Yes/No)**, **Choice (2–255 discrete options)**, and **Score (rubric levels)** questions in a single prefill pass (~150–250 ms, zero autoregressive text generation) over the redacted `WorkspaceState` + prompt. Returns calibrated probabilities directly to Go code to select `ViewKind` (`DynamicTableView`, `PerformanceCanvasView`, `TopologyGraphView`, `LogAnomalyView`), select K8s-native signal tools (`pkg/signals`, `pkg/health`, `pkg/graph`), select `[1..4]` next-step guidance chips, run guardrail/mutation checks, and decide whether to escalate to System 2 (`p >= threshold`). High confidence swaps the viewport proactively; medium confidence surfaces a hotkey suggestion chip. Offline/air-gapped clusters fall back cleanly to local Ollama or deterministic Tier-0 rule routing.
3. **Tier 2 — System 2 Deep Reasoning (`gemini-4-neon` / `gemini-4-hydrogen` / `claude-opus-5-5` via encapsulated `ADK-Go v2` in `pkg/agent`)**: Invoked when System 1's calibrated escalation probability crosses threshold (or on explicit deep-analysis/remediation requests). Runs multi-signal root-cause synthesis, `SKILL.md` runbook execution, and opt-in `propose` remediation (`CanI` + Server-Side `DryRunAll` + PDB check -> ADK `RequireConfirmation` -> `DiffConfirmationView` modal -> `audit.jsonl` rollback).
4. **K8s-Native Deep Signals (`pkg/signals`)**: Extracts zero-setup application performance metrics beyond `metrics-server` CPU/Mem: kubelet/cAdvisor CPU CFS throttling, OOM/exit-code history, HPA/PDB saturation and disruption budgets, readiness/liveness probe failures, EndpointSlice/Ingress/Gateway edge health, and streaming log error velocity & latency percentiles (`p50`/`p95`/`p99`) scrubbed via `SafeProjection` (`BeforeModel` / `AfterTool`).

#### Centralized v3.0 Component Topology

```mermaid
flowchart TD
    TUI["Layer 1: Generative Bubble Tea TUI (cmd/kais-tui, Path D + k9s keymap) and kais-cli"]

    subgraph ORCH["Layer 2: Centralized Middle Layer (pkg/orchestrator + Shared WorkspaceState)"]
        T0["Tier 0: Local Fast-Path (0 ms k9s shortcuts, view pop, kais undo, offline fallback)"]
        T1["Tier 1: System 1 Decision Model (gemini-decision-1 Decisions API — 0 output tokens, Choice/Binary/Score)"]
        T2["Tier 2: System 2 Deep Reasoning (pkg/agent ADK-Go v2: gemini-4-neon / gemini-4-hydrogen / claude-opus-5-5, SKILL.md, HITL)"]
    end

    subgraph CORE["Layer 3: Pure-Go K8s-Native Signals, SRE & Safety Core (Zero ADK / Zero k8s.io / Zero TUI)"]
        SIG["pkg/signals (CFS Throttling, OOM, HPA/PDB, Probes/Ingress, Live Log Err/p95)"]
        HLTH["pkg/health (13 Analyzers) + pkg/graph (Blast-Radius DAG)"]
        SAFE["pkg/redact (SafeProjection + Ctrl-V) + pkg/policy (observe/DryRun/undo) + pkg/config"]
    end

    K8S["Layer 4: Isolated Cluster Adapter (ONLY pkg/k8s & pkg/remote import k8s.io/*)"]
    API["Kubernetes API Server"]

    TUI -- "Typed Action (Shortcut / Chip / NL)" --> T0
    TUI -- "NL / Ambiguous / Async Score" --> T1
    T0 -- "Instant ViewSpec" --> TUI
    T0 -- "Non-Blocking Async Score" --> T1
    T1 -- "Calibrated ViewSpec + Guidance Chips" --> TUI
    T1 -- "Escalate (p >= threshold) / Propose" --> T2
    T2 -- "Deep ViewSpec + Narrative / DiffModal" --> TUI
    T0 --> SIG
    T0 --> HLTH
    T0 --> SAFE
    T1 --> SIG
    T1 --> HLTH
    T1 --> SAFE
    T2 --> SIG
    T2 --> HLTH
    T2 --> SAFE
    SIG --> K8S
    HLTH --> K8S
    SAFE --> K8S
    K8S --> API
```

#### End-to-End Runtime Interaction Flows

```mermaid
sequenceDiagram
    actor User as SRE User
    participant TUI as Bubble Tea TUI (k9s Keymap + ViewSpec)
    participant Orch as Centralized pkg/orchestrator (WorkspaceState)
    participant S1 as System 1 (gemini-decision-1 Decisions API)
    participant S2 as System 2 (ADK-Go v2 Deep Agent)
    participant Core as Pure-Go Core (signals/health/graph/redact/policy)
    participant K8s as pkg/k8s ClusterReader and K8s API

    rect rgba(52, 168, 83, 0.12)
        Note over User,K8s: Flow 1 — Tier 0 k9s Shortcut (0 ms) + Non-Blocking Async gemini-decision-1 Scoring
        User->>TUI: Press :po or j/k / l / d / Esc
        TUI->>Orch: Dispatch(KeyAction) -> update shared WorkspaceState
        Orch->>Core: Fetch live view via InformerReader
        Core->>K8s: Read cached pods/metrics/signals
        K8s-->>TUI: Render DynamicTableView immediately (0 ms LLM overhead)
        Orch--)S1: Async Decide(redacted WorkspaceState, anomaly + chip choices)
        S1-->>TUI: Append calibrated guidance chips (e.g. [1] 3 pods CFS-throttled)
    end

    rect rgba(66, 133, 244, 0.12)
        Note over User,K8s: Flow 2 — Conversational Canvas Swap ("analyze payment-api performance")
        User->>TUI: Type "analyze payment-api performance" (or hit chip [1])
        TUI->>Orch: Dispatch(PromptAction) with active WorkspaceState
        Orch->>S1: Single prefill Decide(ViewKind Choice, Signal Tools, Guardrail, Escalate Binary)
        S1-->>Orch: Calibrated probabilities (0 output tokens: PerformanceCanvasView + pkg/signals)
        Orch->>Core: Collect pkg/signals (CFS throttling, OOM, HPA/PDB, probes, log err/p95) + DAG
        Core->>K8s: Targeted pod/HPA/Ingress/log reads
        K8s-->>Core: Raw data scrubbed in-process via SafeProjection (Ctrl-V inspectable)
        Core-->>TUI: Push PerformanceCanvasView (replaces CPU/Mem table) + [1..4] chips
        opt System 1 escalate_to_system2 >= threshold
            Orch->>S2: Escalate grounded SafeProjection bundle + SKILL.md runbooks
            S2-->>TUI: Stream root-cause synthesis + updated ViewSpec highlights
        end
    end

    rect rgba(251, 188, 4, 0.12)
        Note over User,K8s: Flow 3 — HITL Remediation (Blocked in observe; DryRun in propose) + Direct Undo
        S2->>Core: BeforeTool PolicyGate + CanI + DryRunPatch + PDB blast check
        Core->>K8s: Server-Side DryRunAll patch
        K8s-->>S2: Exact unified diff preview
        S2-->>TUI: Pause on ADK RequireConfirmation -> render DiffConfirmationView
        User->>TUI: Explicit Approve (or Reject)
        TUI->>Orch: Dispatch(ApprovalAction) -> ApplyPatch + 60s watch + audit.jsonl
        Orch->>K8s: Live patch (reversible in 0 ms via Tier 0 kais undo)
    end
```

#### 3-Rule Architectural Firewall Matrix

| Layer | Package Scope | Allowed External Boundaries | Prohibited Imports (Enforced by `.golangci.yml` `depguard` + `firewall_test.go`) |
| :--- | :--- | :--- | :--- |
| **Presentation Shells** | `kaiscore/cmd/kais-cli`, `cmd/kais-tui` (Bubble Tea Path D) | `kaiscore/pkg/engine`, `charmbracelet/*` (TUI only) | `k8s.io/*`, `google.golang.org/adk/*`, `google.golang.org/genai/*` |
| **Pure-Go Core** | `kaiscore/pkg/{engine,config,orchestrator,signals,redact,policy,health,graph}` | Go stdlib, YAML/JSON schema, domain interfaces | `github.com/derailed/k9s/*`, `tview`, `tcell`, `charmbracelet/*`, `k8s.io/*`, `adk/*`, `genai/*` |
| **Encapsulated AI Runtime** | `kaiscore/pkg/agent/**` | `google.golang.org/adk/v2`, `google.golang.org/genai` | `github.com/derailed/k9s/*`, `tview`, `tcell`, `charmbracelet/*`, `k8s.io/*` |
| **K8s & Remote Adapter** | `kaiscore/pkg/{k8s,remote}` | `k8s.io/api/*`, `k8s.io/client-go/*`, `golang.org/x/crypto/ssh` | `github.com/derailed/k9s/*`, `tview`, `tcell`, `charmbracelet/*`, `adk/*`, `genai/*` |

### 3.2 Phase 0 Module Layout & `config.Load()` Pipeline

Phase 0 initializes the standalone `kaiscore` Go module and deterministic configuration pipeline without touching `reference/k9s/`:

```text
kais/
├── go.work                                      # Workspace joining ./kaiscore (and future cmd/kais-tui)
├── .golangci.yml                                # Root 3-rule depguard firewall & Go linters
├── docs/adr/001-kaiscore-architecture.md        # Locked v3.0 ADR (Centralized S1/S2, ViewSpec, Bubble Tea Path D)
├── reference/k9s/                               # Gitignored read-only upstream derailed/k9s UX reference
└── kaiscore/                                    # Standalone zero-k9s/zero-TUI Go module (github.com/cc4i/kais/kaiscore)
    ├── go.mod                                   # Go 1.26 (Phase 0 deps: yaml.v3 + jsonschema/v6 only)
    ├── .golangci.yml                            # Module-scoped 3-rule depguard firewall
    └── pkg/
        ├── engine/
        │   ├── types.go                         # PolicyMode, RedactionMode, ResourceRef, ModelProfile, RoutingTier, ViewKind, ActionChip
        │   ├── types_test.go                    # Behavioral unit tests
        │   └── firewall_test.go                 # go/parser AST test enforcing Rules 1-3 offline
        └── config/
            ├── schema/kais.v1alpha1.json        # Embedded Draft-07 JSON Schema (additionalProperties: false)
            ├── config.go                        # Config, LoadOptions, FallbackPaths, structured errors
            ├── loader.go                        # Load(opts), S1/S2 profile resolver, airgapped validator, read-only k9s fallback
            └── loader_test.go                   # Table-driven TDD suite (Stories 2 & 3)
```

```mermaid
flowchart LR
    OPTS["LoadOptions (KAIS_CONFIG_DIR, K9S_CONFIG_DIR, --airgapped, --readonly)"] --> FIND{"kais.yaml exists?"}
    FIND -- "No" --> DEF["Safe Defaults (v1alpha1, observe, safe-projection, asyncEnrichment)"]
    FIND -- "Yes" --> YAML["Parse YAML (gopkg.in/yaml.v3)"]
    YAML --> SCHEMA["Draft-07 Schema Validation (additionalProperties: false, blocks plaintext apiKey)"]
    SCHEMA -- "Invalid" --> VERR["Return ValidationError"]
    SCHEMA -- "Valid" --> MERGE["Apply Defaults, Resolve S1/S2 Profiles, Enforce --readonly Override"]
    DEF --> MERGE
    MERGE --> AIR{"airgapped == true?"}
    AIR -- "Yes" --> HOST["Validate All Profile Hosts (localhost, loopback, RFC1918, .local, .internal)"]
    HOST -- "Public / Missing BaseURL" --> AERR["Return AirgappedViolationError"]
    HOST -- "Allowed" --> K9S["Read-Only k9s Fallback Discovery (skins, plugins, aliases, views, jumps)"]
    AIR -- "No" --> K9S
    K9S --> OUT["Return Immutable *Config"]
```

### 3.3 Pure-Domain Types (`kaiscore/pkg/engine/types.go`)

```go
package engine

type PolicyMode string

const (
    PolicyObserve  PolicyMode = "observe"
    PolicyPropose  PolicyMode = "propose"
    PolicyAutoSafe PolicyMode = "auto-safe"
)

type RedactionMode string

const (
    RedactionSafeProjection RedactionMode = "safe-projection"
    RedactionDeepScrubbed   RedactionMode = "deep-scrubbed"
)

type RoutingTier string

const (
    TierLocalFast   RoutingTier = "tier0-local"
    TierSystem1Fast RoutingTier = "system1-fast"
    TierSystem2Deep RoutingTier = "system2-deep"
)

type ViewKind string

const (
    ViewDynamicTable      ViewKind = "dynamic-table"
    ViewPerformanceCanvas ViewKind = "performance-canvas"
    ViewTopologyGraph     ViewKind = "topology-graph"
    ViewLogAnomaly        ViewKind = "log-anomaly"
    ViewDiffConfirmation  ViewKind = "diff-confirmation"
)

type ActionChip struct {
    Hotkey  string `json:"hotkey"`
    Label   string `json:"label"`
    Command string `json:"command"`
    Tier    RoutingTier `json:"tier"`
}

type ResourceRef struct {
    Group     string `json:"group,omitempty" yaml:"group,omitempty"`
    Version   string `json:"version" yaml:"version"`
    Resource  string `json:"resource" yaml:"resource"`
    Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
    Name      string `json:"name" yaml:"name"`
}

type ModelProfile struct {
    Name            string `json:"name" yaml:"name"`
    Provider        string `json:"provider" yaml:"provider"` // gemini-decision | gemini | anthropic | openai-compat
    Model           string `json:"model" yaml:"model"`
    BaseURL         string `json:"baseURL,omitempty" yaml:"baseURL,omitempty"`
    APIKeyEnv       string `json:"apiKeyEnv,omitempty" yaml:"apiKeyEnv,omitempty"`
    FallbackProfile string `json:"fallbackProfile,omitempty" yaml:"fallbackProfile,omitempty"`
}
```

### 3.4 `kais.yaml` Draft-07 JSON Schema (`kaiscore/pkg/config/schema/kais.v1alpha1.json`)

```json
{
  "$schema": "http://json-schema.org/draft-07/schema#",
  "title": "KaisConfig",
  "type": "object",
  "required": ["apiVersion"],
  "additionalProperties": false,
  "properties": {
    "apiVersion": { "type": "string", "const": "kais.io/v1alpha1" },
    "airgapped": { "type": "boolean", "default": false },
    "policy": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "defaultMode": { "type": "string", "enum": ["observe", "propose", "auto-safe"], "default": "observe" },
        "contextOverrides": {
          "type": "object",
          "additionalProperties": { "type": "string", "enum": ["observe", "propose", "auto-safe"] }
        }
      }
    },
    "redaction": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "mode": { "type": "string", "enum": ["safe-projection", "deep-scrubbed"], "default": "safe-projection" },
        "allowDeepContext": { "type": "boolean", "default": false },
        "customPatterns": { "type": "array", "items": { "type": "string" } }
      }
    },
    "ai": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "defaultProfile": { "type": "string" },
        "system1Profile": { "type": "string" },
        "system2Profile": { "type": "string" },
        "asyncEnrichment": { "type": "boolean", "default": true },
        "profiles": {
          "type": "object",
          "additionalProperties": {
            "type": "object",
            "required": ["provider", "model"],
            "additionalProperties": false,
            "properties": {
              "provider": { "type": "string", "enum": ["gemini-decision", "gemini", "anthropic", "openai-compat"] },
              "model": { "type": "string", "minLength": 1 },
              "baseURL": { "type": "string", "format": "uri" },
              "apiKeyEnv": { "type": "string", "pattern": "^[A-Z_][A-Z0-9_]*$" },
              "fallbackProfile": { "type": "string" }
            }
          }
        }
      }
    },
    "k9sFallback": {
      "type": "object",
      "additionalProperties": false,
      "properties": {
        "enabled": { "type": "boolean", "default": true },
        "configDir": { "type": "string" }
      }
    }
  }
}
```

### 3.5 Go Loader API (`kaiscore/pkg/config/loader.go`)

```go
type LoadOptions struct {
    ConfigDir       string // overrides KAIS_CONFIG_DIR / XDG_CONFIG_HOME/kais
    K9sConfigDir    string // overrides K9S_CONFIG_DIR / XDG_CONFIG_HOME/k9s
    Airgapped       bool   // CLI --airgapped override (OR'd with file airgapped)
    ReadOnly        bool   // CLI --readonly override (forces PolicyObserve)
}

func Load(opts LoadOptions) (*Config, error)
```

---

## 4. Policy, Security & Quality Constraints

- [ ] **3-Rule `depguard` Firewall**: Enforced via `.golangci.yml` AND a Go AST unit test (`kaiscore/pkg/engine/firewall_test.go`) that runs under `go test -race ./...` even when `golangci-lint` is not installed locally.
- [ ] **Strict Schema Validation**: `additionalProperties: false` on every object; rejects plaintext `apiKey` fields, unknown keys, and dangling `system1Profile`/`system2Profile`/`defaultProfile` references.
- [ ] **Read-Only Safety Default**: `--readonly` forces `PolicyObserve` across all contexts regardless of `contextOverrides`.
- [ ] **Zero Network I/O in Tests**: All unit tests run deterministically offline in `<2s`.
- [ ] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, or unimplemented stubs.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [ ] PASSED by `spec-validator` (optional pre-plan gate)
- **Sign-off**: [ ] Tech Lead / Product Owner approval by @cc4i on YYYY-MM-DD
- **Ready for Stage 3 (Build)**: [`docs/plans/2026-11-30-phase0-kaiscore-foundation-phase-1.md`](../plans/2026-11-30-phase0-kaiscore-foundation-phase-1.md)
