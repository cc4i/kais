---
slug: devknowledge-retrieval-skill
kind: spec
status: approved
---

# Spec: Kopilot Developer Knowledge Retrieval Skill Integration

**Linked Intent**: [`docs/intent/2026-12-06-devknowledge-retrieval-skill-intent.md`](../intent/2026-12-06-devknowledge-retrieval-skill-intent.md)  
**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Approved

---

## 1. Overview & Scope

- **Summary**: Embed an Apache-2.0 licensed, `kais`-tailored adaptation of Google's `retrieving-developer-knowledge` (`v1.0.3`, upstream `https://github.com/google/skills/tree/main/skills/developers/retrieving-developer-knowledge`) into `kaiscore/skills/`, conditionally mount it into ADK-Go v2 `skilltoolset` only when Developer Knowledge MCP (`devknowledge_*`) is active, and support `DEVELOPERKNOWLEDGE_API_KEY` as a fallback environment variable protected from third-party MCP exfiltration.
- **Target Users**: `kais` TUI (`Kopilot`) and `kais-cli` (`ask`, `diagnose --deep`) SRE users asking official Google Cloud, GKE, AI/Gemini, ADK, Go, or web platform questions.
- **In Scope**:
  - `kaiscore/skills/retrieving-developer-knowledge/{SKILL.md,references/mcp-usage.md,references/supported-domains.md}` tailored strictly to `devknowledge_answer_query`, `devknowledge_search_documents`, and `devknowledge_get_documents`.
  - Separate `skills.BuiltinFS` (exact 5 core SRE runbooks) and `skills.DevKnowledgeFS` (`SKILL.md` + `references/*.md`) in `kaiscore/skills/embed.go`.
  - Backward-compatible `SkillsOptions` and `NewSkillsToolsetWithOptions` in `kaiscore/pkg/agent/skills.go`.
  - Conditional activation in `kaiscore/pkg/agent/runtime.go` gated on `mcpBuilt.hasDevKnowledge`, with closer cleanup on initialization failure and updated `buildAgentInstruction`.
  - `config.FallbackDeveloperKnowledgeAPIKeyEnv = "DEVELOPERKNOWLEDGE_API_KEY"` in `kaiscore/pkg/config/config.go` (`forbiddenMCPEnvExact`) and fallback lookup in `kaiscore/pkg/agent/mcp.go`, plus `isolateTUIEnv` cleanup in `cmd/kais-tui/root_test.go`.
- **Out of Scope**:
  - Pure-Go REST v1 fallback client when MCP handshake fails.
  - `curl`, `gcloud`, or shell fallback workflows (`references/api-fallback.md`).
  - `User-Agent` skill telemetry headers (`references/attribution.md`).
  - Runtime/remote skill downloads.

---

## 2. User Stories & Acceptance Criteria (Gherkin Scenarios)

### Story 1: Tailored MCP-Only Skill & Reference Bundle

**As a** Kopilot user asking Google Cloud, GKE, Go, or Gemini documentation questions  
**I want** Kopilot to load the `retrieving-developer-knowledge` skill and its MCP/domain reference guides  
**So that** documentation queries follow the right tool selection, handle quota limits, format resource URIs accurately, and report failures honestly.

#### Scenario 1.1: Happy path skill and reference resource loading
```gherkin
Given DevKnowledgeFS is mounted into NewSkillsToolsetWithOptions with EnableDevKnowledge=true
When ADK-Go v2 skilltoolset exposes load_skill and load_skill_resource for "retrieving-developer-knowledge"
Then SKILL.md contains Apache-2.0 attribution metadata and instructs Kopilot to use devknowledge_answer_query for conceptual guides, devknowledge_search_documents with 2-5 focused keywords for CLI flags/IAM/syntax, and devknowledge_get_documents with names=["documents/{uri_without_scheme}"]
And LoadResource returns references/mcp-usage.md and references/supported-domains.md cleanly
And on HTTP 429 or RESOURCE_EXHAUSTED from devknowledge_answer_query, SKILL.md instructs immediate fallback to devknowledge_search_documents rather than answering from ungrounded memory
```

#### Scenario 1.2: Downstream MCP lookup failure honesty
```gherkin
Given devknowledge_answer_query or devknowledge_search_documents returns HTTP 401, HTTP 403, PERMISSION_DENIED, UNAUTHENTICATED, an error payload, or empty results
When Kopilot processes the tool response per SKILL.md workflow step 2
Then Kopilot does not present memorized documentation as retrieved documentation and reports plainly that Developer Knowledge lookup failed or returned no matching documents
```

#### Scenario 1.3: Negative constraints (no shell fallback or telemetry headers)
```gherkin
Given kaiscore/skills/retrieving-developer-knowledge/SKILL.md and its references/*.md files
When inspected for disallowed operational instructions
Then zero references to curl, gcloud CLI commands, CLOUDSDK_METRICS_REQUEST_ATTRIBUTION, api-fallback.md, attribution.md, or agent-skills/1.0 User-Agent headers appear anywhere in the embedded bundle
```

---

### Story 2: Dynamic Skill Activation & Airgap Isolation

**As an** SRE running `kais` in `--airgapped` mode or without a Developer Knowledge API key  
**I want** `retrieving-developer-knowledge` to mount only when Developer Knowledge MCP is actually active  
**So that** offline/air-gapped prompts never advertise unavailable documentation workflows or bloat unrelated turns.

#### Scenario 2.1: Enabled non-airgapped session activates the skill
```gherkin
Given cfg.MCPConfig.DeveloperKnowledge.Enabled is true, cfg.Airgapped is false, and a non-empty Developer Knowledge API key resolves without CR/LF/NUL
When agent.NewRuntime constructs the ADK llmagent
Then mcpBuilt.hasDevKnowledge is true, NewSkillsToolsetWithOptions receives EnableDevKnowledge=true, and the Gemini request skill catalog and UsedSkills include "retrieving-developer-knowledge" alongside the 5 core SRE skills
And buildAgentInstruction references both `devknowledge_*` tools and the `retrieving-developer-knowledge` skill
```

#### Scenario 2.2: Air-gapped, disabled, or unkeyed session excludes the skill
```gherkin
Given cfg.Airgapped is true OR cfg.MCPConfig.DeveloperKnowledge.Enabled is false OR no Developer Knowledge API key is configured
When agent.NewRuntime constructs the ADK llmagent
Then mcpBuilt.hasDevKnowledge is false and NewSkillsToolsetWithOptions receives EnableDevKnowledge=false
And UsedSkills and the Gemini request skill catalog contain only the 5 core SRE runbooks ("crashloop-backoff", "k8s-upgrade-preflight", "network-policy-blackhole", "oomkill-triage", "pending-pvc-scheduling") without "retrieving-developer-knowledge"
And calling NewSkillsToolset(ctx, userSkillsDir) directly preserves its 2-argument signature and loads only BuiltinFS (+ optional userSkillsDir)
```

#### Scenario 2.3: Resource cleanup on NewRuntime failure after MCP construction
```gherkin
Given buildMCPToolsets has opened one or more MCP toolset closers in mcpBuilt.closers
When a subsequent step in NewRuntime (skilltoolset, llmagent, session service, or runner creation) returns an error
Then NewRuntime closes all mcpBuilt.closers before returning the error
```

---

### Story 3: `DEVELOPERKNOWLEDGE_API_KEY` Fallback, Secret Isolation & Clean Headers

**As a** developer who already exported `DEVELOPERKNOWLEDGE_API_KEY` for Google Developer Knowledge  
**I want** `kais` to accept it automatically while keeping it hidden from third-party MCP servers and omitting telemetry headers  
**So that** onboarding matches Google's docs without weakening secret isolation or header hygiene.

#### Scenario 3.1: Key resolution precedence and third-party MCP blocklist
```gherkin
Given GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY is unset and DEVELOPERKNOWLEDGE_API_KEY is set
When resolveDeveloperKnowledgeAPIKey runs
Then Developer Knowledge MCP activates using DEVELOPERKNOWLEDGE_API_KEY in X-Goog-Api-Key
And when GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY is also set, GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY takes precedence over DEVELOPERKNOWLEDGE_API_KEY
And config.IsForbiddenMCPEnvVar("DEVELOPERKNOWLEDGE_API_KEY") returns true so third-party stdio/HTTP MCP servers cannot configure it
```

#### Scenario 3.2: Privacy-minimal HTTP headers on Developer Knowledge MCP calls
```gherkin
Given an active streamableMCPToolset for devknowledge
When applyHeaders populates outbound HTTP requests to the Developer Knowledge MCP endpoint
Then no User-Agent attribution tag ("agent-skills/") is injected on the request
```

---

## 3. Architecture & Interface Contracts

### 3.1 Architecture Diagram (Mermaid)

```mermaid
flowchart LR
  subgraph EmbeddedSkills["kaiscore/skills/embed.go"]
    Core["BuiltinFS (5 core SRE SKILL.md)"]
    DK["DevKnowledgeFS (retrieving-developer-knowledge + references/*.md)"]
  end

  MCPBuild["agent.buildMCPToolsets (mcp.go)<br/>Checks Enabled && !Airgapped && valid Key"] -->|hasDevKnowledge| SkillTS["agent.NewSkillsToolsetWithOptions (skills.go)"]
  Core --> SkillTS
  DK -->|gated on EnableDevKnowledge| SkillTS

  Config["pkg/config/config.go<br/>Default + Fallback Env & forbiddenMCPEnvExact"] --> MCPBuild
  MCPBuild -->|devknowledge_* + X-Goog-Api-Key| Runtime["agent.NewRuntime (runtime.go)"]
  SkillTS -->|load_skill + load_skill_resource| Runtime
  Config -.->|blocks 3P MCP envFrom/apiKeyEnv| ThirdPartyMCP["User 3P MCP Servers"]
```

### 3.2 Sequence Diagrams (Complex Flows)

```mermaid
sequenceDiagram
  autonumber
  actor User
  participant Runtime as agent.NewRuntime
  participant MCP as buildMCPToolsets (mcp.go)
  participant Skills as NewSkillsToolsetWithOptions
  participant LLM as Gemini / Kopilot
  participant DK as DevKnowledge MCP Server

  User->>Runtime: Ask GKE / Google Cloud / Go question
  Runtime->>MCP: Resolve config + API keys (GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY -> DEVELOPERKNOWLEDGE_API_KEY)
  alt Enabled && !Airgapped && Key present
    MCP-->>Runtime: devknowledge_* toolset (hasDevKnowledge = true)
    Runtime->>Skills: EnableDevKnowledge = true (mount BuiltinFS + DevKnowledgeFS)
  else Airgapped || Disabled || No key
    MCP-->>Runtime: hasDevKnowledge = false
    Runtime->>Skills: EnableDevKnowledge = false (mount BuiltinFS only)
  end

  LLM->>Skills: load_skill("retrieving-developer-knowledge") + load_skill_resource("references/mcp-usage.md")
  LLM->>DK: devknowledge_answer_query(query)
  alt HTTP 429 / RESOURCE_EXHAUSTED
    DK-->>LLM: 429 Quota Exhausted
    LLM->>DK: devknowledge_search_documents(query="2-5 keywords")
    opt Needs full page
      LLM->>DK: devknowledge_get_documents(names=["documents/{uri_without_scheme}"])
    end
  else HTTP 401/403 or Empty / Error
    DK-->>LLM: Error / Empty
    LLM-->>User: Report lookup failure honestly (never fabricate)
  else Success
    DK-->>LLM: Official doc answer / chunks
    LLM-->>User: Grounded answer
  end
```

### 3.3 Alternatives Considered

| Option | Summary | Decision | Trade-Offs & Rationale |
| :--- | :--- | :--- | :--- |
| **A1: Tailored MCP-Only Skill + Conditional Mount** | Embed `SKILL.md`, `references/mcp-usage.md`, and `references/supported-domains.md` mapped strictly to `devknowledge_*`; gate on `hasDevKnowledge`; add `DEVELOPERKNOWLEDGE_API_KEY` fallback; omit `User-Agent` telemetry | **Chosen** | Zero hallucinated `curl`/`gcloud` tool calls (Kopilot has no shell), clean `--airgapped` isolation, backward-compatible `BuiltinFS` & `NewSkillsToolset`, privacy-minimal headers. |
| Verbatim Upstream Bundle Embed | Copy all 5 upstream files unmodified (`attribution.md`, `api-fallback.md`, shell instructions) into `BuiltinFS` | Declined | Tells Kopilot to run `curl`/`gcloud` tools it does not possess, mounts irrelevant instructions during `--airgapped` mode, and weakens upstream-to-`devknowledge_*` mapping. |
| Pure-Go REST v1 Fallback Client | Build a new HTTP REST client under `pkg/agent` targeting `developerknowledge.googleapis.com/v1` whenever MCP handshake fails | Declined | Doubles endpoint/SSRF/redaction attack surface without user need since `devknowledge_*` Streamable HTTP MCP is already supported in `mcp.go`. |

### 3.4 Interface & Frontmatter Contracts

- **`kaiscore/skills/embed.go`**:
  - `var BuiltinFS embed.FS` — explicit 5 core SRE `*/SKILL.md` files (`crashloop-backoff`, `k8s-upgrade-preflight`, `network-policy-blackhole`, `oomkill-triage`, `pending-pvc-scheduling`).
  - `var DevKnowledgeFS embed.FS` — `retrieving-developer-knowledge/SKILL.md` and `retrieving-developer-knowledge/references/*.md`.
- **`kaiscore/pkg/config/config.go`**:
  - `FallbackDeveloperKnowledgeAPIKeyEnv = "DEVELOPERKNOWLEDGE_API_KEY"`
  - Added `"DEVELOPERKNOWLEDGE_API_KEY": {}` to `forbiddenMCPEnvExact`.
- **`kaiscore/pkg/agent/skills.go`**:
  - `type SkillsOptions struct { UserSkillsDir string; EnableDevKnowledge bool }`
  - `func NewSkillsToolset(ctx context.Context, userSkillsDir string) (*skilltoolset.SkillToolset, []string, error)`
  - `func NewSkillsToolsetWithOptions(ctx context.Context, opts SkillsOptions) (*skilltoolset.SkillToolset, []string, error)`
- **`kaiscore/skills/retrieving-developer-knowledge/SKILL.md` Frontmatter**:
  ```yaml
  ---
  name: retrieving-developer-knowledge
  license: Apache-2.0
  metadata:
    version: "1.0.3"
    publisher: google
    category: CloudInfrastructureAndServices
    upstream: "https://github.com/google/skills/tree/main/skills/developers/retrieving-developer-knowledge"
  description: >-
    Searches, retrieves, and synthesizes official Google developer documentation across Google Cloud,
    AI/Gemini, Android, Chrome, Web, Flutter, Go, Firebase, and other Google developer platforms via
    devknowledge_* MCP tools. Use when checking Cloud CLI flags, API syntax, IAM permissions,
    or Google product workflows. Do not use for live Kubernetes cluster state or non-Google docs.
  ---
  ```

---

## 4. Policy, Security & Quality Constraints

- [x] **Airgap & Disabled-MCP Isolation**: `DevKnowledgeFS` never mounts when `cfg.Airgapped == true`, `DeveloperKnowledge.Enabled == false`, endpoint validation fails, or API key is empty.
- [x] **Secret Exfiltration Guard**: `DEVELOPERKNOWLEDGE_API_KEY` is in `forbiddenMCPEnvExact`, preventing any 3P MCP connector from referencing it via `envFrom` or `apiKeyEnv`.
- [x] **Privacy-Minimal Headers**: No `User-Agent` skill telemetry string is injected onto MCP HTTP requests; upstream Apache-2.0 attribution lives cleanly in skill metadata.
- [x] **Read-Only Tool Filter & Resource Cleanup**: `devknowledge_*` continues passing through `isUnsafeMCPTool` and secret scrubbing; `NewRuntime` closes `mcpBuilt.closers` if post-MCP initialization returns an error.
- [x] **Architectural Firewalls**: Zero changes to `.golangci.yml` `depguard` rules; `adk/v2` imports stay inside `kaiscore/pkg/agent/**`.

---

## 5. Adversarial Review & Sign-Off

- **Spec Gate Verdict**: [x] Approved (`status: approved`) — aligned with user decisions A1, A2, A3 and `kaiscore` ADK-Go v2 `skilltoolset` / MCP contracts.
- **Sign-off**: [x] Approved by @cc4i on 2026-12-06
- **Ready for Stage 3 (Build)**: `docs/plans/2026-12-06-devknowledge-retrieval-skill-plan.md`
