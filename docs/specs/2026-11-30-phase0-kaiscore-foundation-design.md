---
slug: phase0-kaiscore-foundation
kind: spec
status: draft
---

# Spec: Phase 0 — Standalone `kaiscore` Module, 3-Rule Firewall & Config Foundation

**Linked Intent**: [`docs/intent/2026-11-30-phase0-kaiscore-foundation-intent.md`](../intent/2026-11-30-phase0-kaiscore-foundation-intent.md)  
**Author**: Architect Agent  
**Date**: 2026-11-30  
**Status**: Draft  

---

## 1. Overview & Scope

- **Summary**: Establish the standalone Go module `github.com/cc4i/kais/kaiscore`, root `go.work`, 3-rule `depguard` architectural firewall, architectural decision record `docs/adr/001-kaiscore-architecture.md`, foundational pure-domain types (`kaiscore/pkg/engine`), and schema-validated `kais.yaml` (`apiVersion: kais.io/v1alpha1`) configuration loader (`kaiscore/pkg/config`).
- **Target Users**: Kubernetes SREs configuring `kais`, and `kais` contributors implementing Milestones 002–006.
- **In Scope**:
  - `docs/adr/001-kaiscore-architecture.md`
  - `go.work`, `kaiscore/go.mod`, `.golangci.yml`, `kaiscore/.golangci.yml`
  - `kaiscore/pkg/engine` pure-domain value types and validation enums
  - `kaiscore/pkg/config` (`kais.yaml` Draft-07 JSON Schema, XDG/`KAIS_CONFIG_DIR` loader, defaults, `--airgapped` endpoint validator, read-only `~/.config/k9s/` fallback discovery)
  - Behavioral unit tests (`go test -race ./...`) and AST firewall verification tests
- **Out of Scope**:
  - Live K8s client (`pkg/k8s`), analyzers (`pkg/health`), graph (`pkg/graph`), redactor (`pkg/redact`), ADK runtime (`pkg/agent`), headless CLI (`cmd/kais-cli`) -> Milestone 002.
  - Any modification of `reference/k9s/` -> read-only baseline; Path C overlay deferred to Phase-1 Decision Gate.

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

### Story 3: Air-Gapped Mode & Model Profile Hygiene
**As a** security-conscious platform engineer in an isolated VPC  
**I want** `--airgapped` mode to reject public LLM endpoints and require env-var credential references  
**So that** cluster metadata can never accidentally leave my network boundary or leak secrets on disk.

#### Scenario 3.1: Air-gapped mode blocks public endpoints
```gherkin
Given a `kais.yaml` with `airgapped: true` (or CLI override `Airgapped: true`)
And a model profile pointing to `https://api.openai.com/v1` or `provider: gemini` without a private/localhost `baseURL`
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

---

## 3. Architecture & Interface Contracts

### 3.1 System Dual-Path Architecture, End-to-End Flow & 3-Rule Firewall

`kais` uses a **Dual-Path Architecture**: the AI agent (`kaiscore/pkg/agent`, encapsulating `google.golang.org/adk/v2`) is an **on-demand copilot path, never a mandatory inline proxy**. Everyday K8s browsing, live `:dash` views, deterministic health/upgrade scans, and `kais undo` **bypass `pkg/agent` completely** (zero LLM latency, zero tokens, 100% offline-capable). When the user explicitly invokes AI (`Shift-I`, `Shift-E`, `:ai`, `Ctrl-T`, `kais diagnose`, `kais ask`), `pkg/agent` reuses the exact same `pkg/health`, `pkg/graph`, `pkg/redact` (`SafeProjection`), `pkg/policy`, and `pkg/k8s` layers.

#### Compact Dual-Path Topology (Bypass vs. On-Demand AI)

```mermaid
flowchart TD
    SH["Layer 1: Presentation Shells (kais-cli | Path C k9s | Path D Bubble Tea)"]
    ENG["Layer 2: Engine Facade (kaiscore/pkg/engine — Phase 0 Pure Domain Types)"]

    subgraph DIRECT["Fast Direct Path — BYPASSES Agent (0 LLM Tokens)"]
        CORE["Pure-Go Core: pkg/health (13 Analyzers) + pkg/graph (DAG)"]
        POL["pkg/policy (observe, DryRun, Undo) + pkg/config (Phase 0)"]
    end

    subgraph AI["On-Demand AI Copilot Path (Explicit Trigger Only)"]
        AGT["pkg/agent (ADK-Go v2: llmagent, SKILL.md, MCP, HITL)"]
        RED["pkg/redact (SafeProjection Allowlist + Scrubbers)"]
        LLM["External or Local model.LLM (Gemini, Claude, Ollama)"]
    end

    K8S["Layer 4: pkg/k8s ClusterReader (Direct / Informer) + pkg/remote"]
    API["Kubernetes API Server"]

    SH -- "Browse, :dash, health, undo" --> ENG
    SH -- "Shift-I, :ai, diagnose" --> ENG
    ENG -- "Direct (Bypass Agent)" --> CORE
    ENG -- "Direct (Bypass Agent)" --> POL
    ENG -- "On-Demand AI" --> AGT
    AGT -- "Turn-0 Grounding & Tools" --> CORE
    AGT -- "BeforeTool Policy Gate" --> POL
    AGT -- "BeforeModel / AfterTool Scrub" --> RED
    RED -- "Redacted Payload Only" --> LLM
    CORE --> K8S
    POL --> K8S
    K8S --> API
```

#### End-to-End Runtime Interaction Flows

```mermaid
sequenceDiagram
    actor User as SRE User
    participant Shell as TUI / CLI Shell
    participant Engine as pkg/engine
    participant Core as Pure-Go Core (health/graph/policy/redact)
    participant Agent as pkg/agent (ADK-Go v2)
    participant LLM as model.LLM (Gemini/Claude/Ollama)
    participant K8s as pkg/k8s ClusterReader and K8s API

    rect rgba(52, 168, 83, 0.12)
        Note over User,K8s: Path 1 — Direct Deterministic Path (BYPASSES Agent: 0 ms LLM, 0 tokens)
        User->>Shell: Browse :po, open :dash, run kais health / upgrade-check / undo
        Shell->>Engine: RunHealth() / BuildGraph() / SnapshotDash() / Undo()
        Engine->>Core: Execute local analyzers, DAG, or audit rollback
        Core->>K8s: Read via LRU InformerReader (TUI) or DirectReader (CLI)
        K8s-->>Shell: Immediate cluster state, scores, blast radius, or rollback
    end

    rect rgba(66, 133, 244, 0.12)
        Note over User,K8s: Path 2 — On-Demand AI Diagnose (Turn-0 Grounding + Redaction)
        User->>Shell: Press Shift-I / :ai / kais diagnose
        Shell->>Engine: StreamChat(ref, prompt)
        Engine->>Agent: Start ADK Runner turn
        Agent->>Core: Turn-0 local health + BlastRadiusGraph + SafeProjection scrub
        Core->>K8s: Fetch targeted manifests, events, logs
        K8s-->>Core: Raw objects (scrubbed in-process before leaving Core)
        Core-->>Agent: Redacted context bundle (inspectable via Ctrl-V)
        Agent->>LLM: Stream sanitized prompt + SKILL.md metadata + tool schemas
        LLM-->>Shell: Stream grounded root cause & action chips
    end

    rect rgba(251, 188, 4, 0.12)
        Note over User,K8s: Path 3 — HITL Remediation (Blocked in observe; DryRun + Confirm in propose)
        Agent->>Core: BeforeTool PolicyGate + CanI + DryRunPatch + PDB blast check
        Core->>K8s: Server-Side DryRunAll patch
        K8s-->>Agent: Exact unified diff preview
        Agent-->>Shell: Pause on ADK RequireConfirmation (show diff modal)
        User->>Shell: Explicit Approve (or Reject)
        Shell->>Engine: ResumeApproval(sessionID, approved=true)
        Engine->>Core: ApplyPatch + 60s readiness watch + write audit.jsonl
        Core->>K8s: Live patch (reversible via Path 1 kais undo)
    end
```

#### 3-Rule Architectural Firewall Matrix

| Layer | Package Scope | Allowed External Boundaries | Prohibited Imports (Enforced by `.golangci.yml` `depguard` + `firewall_test.go`) |
| :--- | :--- | :--- | :--- |
| **Presentation Shells** | `kaiscore/cmd/kais-cli`, `cmd/kais-tui`, `internal/kaisglue` | `kaiscore/pkg/engine`, TUI/CLI frameworks | `k8s.io/*`, `google.golang.org/adk/*`, `google.golang.org/genai/*` |
| **Pure-Go Core** | `kaiscore/pkg/{engine,config,redact,policy,health,graph}` | Go stdlib, YAML/JSON schema, domain interfaces | `github.com/derailed/k9s/*`, `tview`, `tcell`, `charmbracelet/*`, `k8s.io/*`, `adk/*`, `genai/*` |
| **Encapsulated AI Runtime** | `kaiscore/pkg/agent/**` | `google.golang.org/adk/v2`, `google.golang.org/genai` | `github.com/derailed/k9s/*`, `tview`, `tcell`, `charmbracelet/*`, `k8s.io/*` |
| **K8s & Remote Adapter** | `kaiscore/pkg/{k8s,remote}` | `k8s.io/api/*`, `k8s.io/client-go/*`, `golang.org/x/crypto/ssh` | `github.com/derailed/k9s/*`, `tview`, `tcell`, `charmbracelet/*`, `adk/*`, `genai/*` |

### 3.2 Phase 0 Module Layout & `config.Load()` Pipeline

Phase 0 initializes the standalone `kaiscore` Go module and deterministic configuration pipeline without touching `reference/k9s/`:

```text
kais/
├── go.work                                      # Workspace joining ./kaiscore (and future shell modules)
├── .golangci.yml                                # Root 3-rule depguard firewall & Go linters
├── docs/adr/001-kaiscore-architecture.md        # Locked v2.1 ADR (kaiscore, ADK encapsulation, Path C/D gate)
├── reference/k9s/                               # Gitignored read-only upstream derailed/k9s baseline
└── kaiscore/                                    # Standalone zero-k9s Go module (github.com/cc4i/kais/kaiscore)
    ├── go.mod                                   # Go 1.26 (Phase 0 deps: yaml.v3 + jsonschema/v6 only)
    ├── .golangci.yml                            # Module-scoped 3-rule depguard firewall
    └── pkg/
        ├── engine/
        │   ├── types.go                         # PolicyMode, RedactionMode, ResourceRef, ModelProfile
        │   ├── types_test.go                    # Behavioral unit tests
        │   └── firewall_test.go                 # go/parser AST test enforcing Rules 1-3 offline
        └── config/
            ├── schema/kais.v1alpha1.json        # Embedded Draft-07 JSON Schema (additionalProperties: false)
            ├── config.go                        # Config, LoadOptions, FallbackPaths, structured errors
            ├── loader.go                        # Load(opts), airgapped validator, read-only k9s fallback
            └── loader_test.go                   # Table-driven TDD suite (Stories 2 & 3)
```

```mermaid
flowchart LR
    OPTS["LoadOptions (KAIS_CONFIG_DIR, K9S_CONFIG_DIR, --airgapped, --readonly)"] --> FIND{"kais.yaml exists?"}
    FIND -- "No" --> DEF["Safe Defaults (v1alpha1, observe, safe-projection)"]
    FIND -- "Yes" --> YAML["Parse YAML (gopkg.in/yaml.v3)"]
    YAML --> SCHEMA["Draft-07 Schema Validation (additionalProperties: false, blocks plaintext apiKey)"]
    SCHEMA -- "Invalid" --> VERR["Return ValidationError"]
    SCHEMA -- "Valid" --> MERGE["Apply Defaults + --readonly Hard Override (PolicyObserve)"]
    DEF --> MERGE
    MERGE --> AIR{"airgapped == true?"}
    AIR -- "Yes" --> HOST["Validate Profile Hosts (localhost, loopback, RFC1918, .local, .internal)"]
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

type ResourceRef struct {
    Group     string `json:"group,omitempty" yaml:"group,omitempty"`
    Version   string `json:"version" yaml:"version"`
    Resource  string `json:"resource" yaml:"resource"`
    Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
    Name      string `json:"name" yaml:"name"`
}

type ModelProfile struct {
    Name            string `json:"name" yaml:"name"`
    Provider        string `json:"provider" yaml:"provider"` // gemini | anthropic | openai-compat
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
        "profiles": {
          "type": "object",
          "additionalProperties": {
            "type": "object",
            "required": ["provider", "model"],
            "additionalProperties": false,
            "properties": {
              "provider": { "type": "string", "enum": ["gemini", "anthropic", "openai-compat"] },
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
- [ ] **Strict Schema Validation**: `additionalProperties: false` on every object; rejects plaintext `apiKey` fields and unknown keys.
- [ ] **Read-Only Safety Default**: `--readonly` forces `PolicyObserve` across all contexts regardless of `contextOverrides`.
- [ ] **Zero Network I/O in Tests**: All unit tests run deterministically offline in `<2s`.
- [ ] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, or unimplemented stubs.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [ ] PASSED by `spec-validator` (optional pre-plan gate)
- **Sign-off**: [ ] Tech Lead / Product Owner approval by @cc4i on YYYY-MM-DD
- **Ready for Stage 3 (Build)**: [`docs/plans/2026-11-30-phase0-kaiscore-foundation-phase-1.md`](../plans/2026-11-30-phase0-kaiscore-foundation-phase-1.md)
