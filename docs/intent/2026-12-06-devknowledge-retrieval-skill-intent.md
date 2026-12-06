---
slug: devknowledge-retrieval-skill
kind: intent
status: accepted
---

# Intent: Kopilot Developer Knowledge Retrieval Skill Integration

**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Accepted  
**Target Milestone**: v0.2 / Milestone 010 (Kopilot Developer Knowledge Skill Integration)

---

## 1. Problem Statement

- **Current State**: `kais` already connects to Google's Developer Knowledge Streamable HTTP MCP server (`https://developerknowledge.googleapis.com/mcp`) via `kaiscore/pkg/agent/mcp.go` (exposed as `devknowledge_*` tools) and embeds five core SRE runbook skills in `kaiscore/skills/`. However, `buildAgentInstruction` in `kaiscore/pkg/agent/runtime.go` only provides a single generic sentence telling Kopilot to prefer `devknowledge_*`.
- **User Pain / Friction**: Without structured retrieval guidance, Kopilot lacks clear rules for choosing between `devknowledge_answer_query`, `devknowledge_search_documents`, and `devknowledge_get_documents`, handling `HTTP 429` (`RESOURCE_EXHAUSTED`) generative QA quota limits via keyword search fallback, formatting `documents/{uri_without_scheme}` resource names, scoping lookups to supported Google developer domains, and honestly reporting failed/unauthorized lookups rather than falling back to memorized defaults. Additionally, `kais` only checks `GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY` (not the upstream skill's `DEVELOPERKNOWLEDGE_API_KEY` environment variable) when configuring the Developer Knowledge MCP toolset.
- **Impact & Urgency**: Integrating Google's open-source `retrieving-developer-knowledge` skill (adapted cleanly for `kais`'s MCP-only, zero-shell runtime) materially improves documentation accuracy for GKE, Google Cloud, Go, ADK, and Gemini questions while keeping air-gapped and disabled-MCP sessions completely isolated.

---

## 2. Proposed Outcome

- Embed a tailored `retrieving-developer-knowledge` skill bundle under `kaiscore/skills/retrieving-developer-knowledge/` (`SKILL.md`, `references/mcp-usage.md`, `references/supported-domains.md`) adapted for `kais`'s `devknowledge_*` MCP tools, omitting upstream `curl`/`gcloud`/shell REST fallback and telemetry `User-Agent` instructions.
- Conditionally mount the Developer Knowledge skill via ADK-Go v2 `skilltoolset` **only** when Developer Knowledge MCP is actively enabled (`hasDevKnowledge == true`, i.e., enabled in config, non-`--airgapped`, and backed by a valid API key), keeping the five core SRE runbooks isolated in `skills.BuiltinFS`.
- Add `DEVELOPERKNOWLEDGE_API_KEY` as a secondary API key fallback after `GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY` (and block it in `forbiddenMCPEnvExact` so user-defined 3P MCP servers cannot exfiltrate it).

---

## 3. Affected Users & Systems

- **Target Personas / Users**: `kais` TUI (`Kopilot`) and headless `kais-cli ask` / `kais-cli diagnose --deep` users querying official Google Cloud, GKE, Gemini, ADK, and Go documentation.
- **Affected Systems / Services**:
  - `kaiscore/skills/` (`embed.go` + new `retrieving-developer-knowledge/` bundle)
  - `kaiscore/pkg/config/` (`FallbackDeveloperKnowledgeAPIKeyEnv` constant and `forbiddenMCPEnvExact`)
  - `kaiscore/pkg/agent/` (`skills.go`, `mcp.go`, `runtime.go`, and unit/integration tests)
  - `cmd/kais-tui/root_test.go` (hermetic test env isolation)
- **Third-Party Dependencies**: Upstream skill `https://github.com/google/skills/tree/main/skills/developers/retrieving-developer-knowledge` (Apache-2.0, `v1.0.3`); ADK-Go v2 `tool/skilltoolset` and Developer Knowledge Remote MCP (`https://developerknowledge.googleapis.com/mcp`).

---

## 4. Constraints & Boundaries

- **Security & Privacy**:
  - Never instruct Kopilot to execute `curl`, `gcloud`, or shell commands (`kais` provides no shell tool to Kopilot).
  - Omit upstream telemetry/attribution `User-Agent` headers (`agent-skills/1.0 ...`) on Developer Knowledge MCP HTTP requests; retain Apache-2.0 source attribution solely in skill metadata.
  - Add `DEVELOPERKNOWLEDGE_API_KEY` to `forbiddenMCPEnvExact` so user-configured HTTP/stdio MCP connectors cannot read it via `envFrom` or `apiKeyEnv`.
  - Under `--airgapped`, disabled `mcp.developerKnowledge.enabled`, or missing API key, the Developer Knowledge skill MUST NOT be mounted into the agent `SkillToolset` or advertised in `UsedSkills` / system instructions.
- **Compatibility & Firewalls**:
  - Preserve `skills.BuiltinFS` (exact 5 core SRE runbooks) and the existing `NewSkillsToolset(ctx, userSkillsDir)` signature so existing callers and tests remain intact.
  - Preserve all 3 `depguard` architectural firewalls (`kaiscore/` zero TUI imports; `k8s.io/*` isolated; `adk/v2` & `genai` encapsulated inside `kaiscore/pkg/agent/**`).
- **Out of Scope**:
  - Implementing a standalone pure-Go Developer Knowledge REST v1 fallback client/tool when MCP handshake fails.
  - Shipping `references/attribution.md` or `references/api-fallback.md` (`curl`/`gcloud` REST instructions).
  - Remote or runtime skill registry downloads.

---

## 5. Open Questions & Resolved Decisions

1. **Upstream adaptation scope**: Resolved **MCP-only tailored adaptation** — embed `retrieving-developer-knowledge` (`SKILL.md`, `references/mcp-usage.md`, `references/supported-domains.md`) mapped to `devknowledge_answer_query`, `devknowledge_search_documents` (including 429 fallback), and `devknowledge_get_documents`, omitting `curl`/`gcloud` shell fallback.
2. **Activation & API key env precedence**: Resolved **dynamic activation + fallback key** — mount the skill only when `hasDevKnowledge == true` (enabled and non-`--airgapped`), and accept `DEVELOPERKNOWLEDGE_API_KEY` as a fallback env var after `GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY`.
3. **Request attribution headers**: Resolved **omit HTTP telemetry `User-Agent` tags** on MCP requests while keeping Apache-2.0 upstream attribution in skill metadata.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Approved by @cc4i on 2026-12-06
- **Ready for Stage 2 (Design)**: `docs/specs/2026-12-06-devknowledge-retrieval-skill-design.md`
