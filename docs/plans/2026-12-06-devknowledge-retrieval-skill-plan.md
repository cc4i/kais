---
slug: devknowledge-retrieval-skill
kind: plan
status: shipped
shipped: ca7bb01
parent: docs/specs/2026-12-06-devknowledge-retrieval-skill-design.md
---

# Plan: Kopilot Developer Knowledge Retrieval Skill Integration (Milestone 010)

**Linked Spec**: [`docs/specs/2026-12-06-devknowledge-retrieval-skill-design.md`](../specs/2026-12-06-devknowledge-retrieval-skill-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Shipped (`ca7bb01`)

---

## 1. Scope & Strategy

- **Objective**: Embed an MCP-only `retrieving-developer-knowledge` skill bundle (`SKILL.md`, `references/mcp-usage.md`, `references/supported-domains.md`) into `kaiscore/skills/`, conditionally mount it into Kopilot's ADK-Go v2 `SkillToolset` only when Developer Knowledge MCP is active (`hasDevKnowledge == true`), and add `DEVELOPERKNOWLEDGE_API_KEY` as a fallback environment variable blocked from third-party MCP connectors.
- **Strategy**: Vertical-slice Test-Driven Development (`Red -> Green -> Refactor -> make verify`) across 3 sequential execution groups preserving `BuiltinFS` and `NewSkillsToolset` backward compatibility and all 3 `depguard` firewalls.
- **Estimated Execution Groups**: 3 sequential groups.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/skills/retrieving-developer-knowledge/SKILL.md` | Create | Tailored Apache-2.0 Developer Knowledge skill (`devknowledge_answer_query`, `devknowledge_search_documents` 429 fallback, `devknowledge_get_documents`, honest failure reporting, zero shell/`User-Agent` instructions) |
| `kaiscore/skills/retrieving-developer-knowledge/references/mcp-usage.md` | Create | Reference guide for `devknowledge_*` MCP tool selection, 2–5 keyword queries, HTTP 429 fallback, and `documents/{uri_without_scheme}` formatting |
| `kaiscore/skills/retrieving-developer-knowledge/references/supported-domains.md` | Create | Corpus scope across supported Google Cloud, AI/ML, Go, Android, Chrome, Web, and Flutter domains |
| `kaiscore/skills/embed.go` | Modify | Keep `BuiltinFS` strictly scoped to the 5 core SRE `SKILL.md` runbooks; add `DevKnowledgeFS` embedding `retrieving-developer-knowledge/SKILL.md` and `references/*.md` |
| `kaiscore/pkg/config/config.go` | Modify | Export `FallbackDeveloperKnowledgeAPIKeyEnv = "DEVELOPERKNOWLEDGE_API_KEY"` and add it to `forbiddenMCPEnvExact` |
| `kaiscore/pkg/config/loader_test.go` | Modify | Assert `config.IsForbiddenMCPEnvVar("DEVELOPERKNOWLEDGE_API_KEY")` returns `true` in `TestConfigMCPCredentialDenylistAcrossBothTransports` |
| `kaiscore/pkg/agent/skills.go` | Modify | Add `SkillsOptions` and `NewSkillsToolsetWithOptions` conditionally merging `skills.DevKnowledgeFS`, while keeping `NewSkillsToolset(ctx, userSkillsDir)` backward-compatible |
| `kaiscore/pkg/agent/mcp.go` | Modify | Update `resolveDeveloperKnowledgeAPIKey` precedence (`configuredEnv > GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY > DEVELOPERKNOWLEDGE_API_KEY > GOOGLE_API_KEY > profile.APIKeyEnv > GEMINI_API_KEY`) while keeping `applyHeaders` free of telemetry `User-Agent` tags |
| `kaiscore/pkg/agent/runtime.go` | Modify | Order `buildMCPToolsets` before `NewSkillsToolsetWithOptions`, pass `EnableDevKnowledge: mcpBuilt.hasDevKnowledge`, close `mcpBuilt.closers` via `closeMCPToolsets` on post-MCP startup errors, and update `buildAgentInstruction` |
| `kaiscore/pkg/agent/agent_test.go` | Modify | Add `TestSkillsToolsetDevKnowledgeResourcesAndHygiene` and `TestRuntimeDevKnowledgeSkillConditionalLoading` |
| `kaiscore/pkg/agent/mcp_test.go` | Modify | Test `DEVELOPERKNOWLEDGE_API_KEY` precedence, zero telemetry `User-Agent` header on `devknowledge` requests, `buildAgentInstruction` `retrieving-developer-knowledge` gating, and `TestNewRuntimeClosesMCPClosersOnPostMCPError` |
| `cmd/kais-tui/root_test.go` | Modify | Clear `DEVELOPERKNOWLEDGE_API_KEY` inside `isolateTUIEnv` |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Add `TestMain` clearing ambient Developer Knowledge / Google API key env vars so parallel offline CLI tests never attempt live MCP discovery |
| `docs/FEATURE-MAP.md` | Modify | Document Milestone 010 skill, fallback env var, and secret-isolation additions |
| `docs/plans/00-ROADMAP.md` | Modify | Track Milestone 010 lifecycle through completion |
| `docs/INDEX.md` | Modify | Regenerated artifact index via `make docs-index` |

---

## 3. Micro-Stepped Execution Groups

### Execution Group 1: Config Fallback Env, 3P MCP Secret Blocklist & Clean Headers (TDD)
- [x] **Step 1.1 (Red)**: Update `TestConfigMCPCredentialDenylistAcrossBothTransports` in `kaiscore/pkg/config/loader_test.go` to include `"DEVELOPERKNOWLEDGE_API_KEY"`; add precedence and header hygiene tests in `kaiscore/pkg/agent/mcp_test.go` (`configuredEnv > GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY > DEVELOPERKNOWLEDGE_API_KEY > GOOGLE_API_KEY > profile.APIKeyEnv > GEMINI_API_KEY` and zero `agent-skills/` `User-Agent` header on `devknowledge` HTTP requests); add `t.Setenv("DEVELOPERKNOWLEDGE_API_KEY", "")` to `isolateTUIEnv` in `cmd/kais-tui/root_test.go`. Confirm Red failures in `pkg/config` and `pkg/agent`.
- [x] **Step 1.2 (Green)**: Export `FallbackDeveloperKnowledgeAPIKeyEnv = "DEVELOPERKNOWLEDGE_API_KEY"` and add `"DEVELOPERKNOWLEDGE_API_KEY": {}` to `forbiddenMCPEnvExact` in `kaiscore/pkg/config/config.go`; include `config.FallbackDeveloperKnowledgeAPIKeyEnv` in `resolveDeveloperKnowledgeAPIKey` inside `kaiscore/pkg/agent/mcp.go` without adding telemetry `User-Agent` headers in `applyHeaders`. Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race ./pkg/config/... ./pkg/agent/...)` and `GOPROXY=off go test -race ./cmd/kais-tui/...` pass.
- [x] **Step 1.3 (Refactor & Verify)**: Run `GOPROXY=off make verify` (with `golangci-lint` on `PATH`) and confirm zero lint/vet/test issues.

### Execution Group 2: Tailored Embedded Skill Bundle & `NewSkillsToolsetWithOptions` (TDD)
- [x] **Step 2.1 (Red)**: Add `TestSkillsToolsetDevKnowledgeResourcesAndHygiene` in `kaiscore/pkg/agent/agent_test.go` verifying: (a) `NewSkillsToolset(ctx, "")` still loads only the 5 core SRE skills; (b) `NewSkillsToolsetWithOptions(ctx, SkillsOptions{EnableDevKnowledge: true})` loads 6 skills including `retrieving-developer-knowledge` and merges `UserSkillsDir` cleanly; (c) ADK `skill.NewFileSystemSource(skills.DevKnowledgeFS)` validates frontmatter (`license: Apache-2.0`, `metadata`) and loads `SKILL.md` (`devknowledge_answer_query`, `devknowledge_search_documents`, `devknowledge_get_documents`, HTTP 429 / `RESOURCE_EXHAUSTED` fallback, `documents/{uri_without_scheme}`, failed-lookup honesty), `references/mcp-usage.md`, and `references/supported-domains.md`; and (d) the embedded skill and reference files contain zero disallowed shell/telemetry strings (`curl`, `gcloud`, `CLOUDSDK_METRICS_REQUEST_ATTRIBUTION`, `api-fallback.md`, `attribution.md`, `agent-skills/1.0`). Confirm Red failure.
- [x] **Step 2.2 (Green)**: Create `kaiscore/skills/retrieving-developer-knowledge/{SKILL.md,references/mcp-usage.md,references/supported-domains.md}`, update `kaiscore/skills/embed.go` (`BuiltinFS` explicit 5 core `SKILL.md` runbooks + `DevKnowledgeFS` embedding `retrieving-developer-knowledge/SKILL.md` and `retrieving-developer-knowledge/references/*.md`), and implement `SkillsOptions` and `NewSkillsToolsetWithOptions` (retaining `NewSkillsToolset` wrapper) in `kaiscore/pkg/agent/skills.go`. Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race ./pkg/agent/...)` passes.
- [x] **Step 2.3 (Refactor & Verify)**: Run `GOPROXY=off make verify` and confirm clean build, `eval-phase1-embedded-skills`, and `0 issues.` lint status.

### Execution Group 3: Conditional Runtime Wiring, Closer Cleanup, Docs & Full Proof (TDD)
- [x] **Step 3.1 (Red)**: Add `TestRuntimeDevKnowledgeSkillConditionalLoading` in `kaiscore/pkg/agent/agent_test.go` verifying: (a) when enabled (`GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY` or `DEVELOPERKNOWLEDGE_API_KEY`) and `Airgapped=false`, `Runtime.Analyze` surfaces `retrieving-developer-knowledge` in `UsedSkills`, sends it in the Gemini request skill catalog, and advertises it alongside `devknowledge_*` in `buildAgentInstruction`; (b) under `--airgapped`, `DeveloperKnowledge.Enabled=false`, or missing API key, `UsedSkills` and prompt instructions exclude `retrieving-developer-knowledge` and include only the 5 core SRE skills; (c) update `mcp_test.go` `buildAgentInstruction` assertions for `hasDevKnowledge=true` and `hasDevKnowledge=false`; and (d) verify `NewRuntime` closes opened `mcpBuilt.closers` when post-MCP initialization fails (for example invalid `SessionDir` file path). Confirm Red failure.
- [x] **Step 3.2 (Green)**: In `kaiscore/pkg/agent/runtime.go`, build `mcpBuilt := buildMCPToolsets(cfg, profile)` before `NewSkillsToolsetWithOptions(ctx, SkillsOptions{UserSkillsDir: cfg.UserSkillsDir, EnableDevKnowledge: mcpBuilt.hasDevKnowledge})`, close `mcpBuilt.closers` via `closeMCPToolsets(mcpBuilt.closers)` on any post-MCP `NewRuntime` error return, and update `buildAgentInstruction` to instruct loading `retrieving-developer-knowledge` when `hasDevKnowledge == true`. Confirm all `pkg/agent` tests pass.
- [x] **Step 3.3 (Docs, Governance & Full Proof)**: Update `docs/FEATURE-MAP.md` and `docs/plans/00-ROADMAP.md`, regenerate `docs/INDEX.md`, run `GOPROXY=off make verify && GOPROXY=off make eval && make check-bands && (cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...) && GOPROXY=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./... && python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`, and ensure uncapped `golangci-lint` reports `0 issues.` across both modules.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| ADK `skill.Validate` rejects frontmatter fields (`license`, `metadata`, or `description` length) at runtime | High | Validate `DevKnowledgeFS` directly with `skill.NewFileSystemSource` and `NewSkillsToolsetWithOptions` inside `TestSkillsToolsetDevKnowledgeResourcesAndHygiene`, keeping `metadata` strictly `map[string]string` and `name` identical to directory name `retrieving-developer-knowledge`. |
| Embedding `retrieving-developer-knowledge/SKILL.md` under `BuiltinFS` glob `*/SKILL.md` leaks a 6th skill into airgapped or existing unit tests | High | Replace wildcard `*/SKILL.md` in `kaiscore/skills/embed.go` with explicit paths for the 5 core SRE skills in `BuiltinFS`, and isolate `retrieving-developer-knowledge` in `DevKnowledgeFS`. |
| Third-party MCP server reads `DEVELOPERKNOWLEDGE_API_KEY` via `envFrom` or `apiKeyEnv` | High | Add `"DEVELOPERKNOWLEDGE_API_KEY": {}` to `forbiddenMCPEnvExact` (`kaiscore/pkg/config/config.go`) and assert `IsForbiddenMCPEnvVar("DEVELOPERKNOWLEDGE_API_KEY") == true` in `TestConfigMCPCredentialDenylistAcrossBothTransports`. |
| Host `DEVELOPERKNOWLEDGE_API_KEY` env var leaks into offline CLI/TUI tests | Medium | Clear `"DEVELOPERKNOWLEDGE_API_KEY"` in `cmd/kais-tui/root_test.go` `isolateTUIEnv` and clear ambient keys in `kaiscore/cmd/kais-cli/cli_test.go` `TestMain` for deterministic offline tests. |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `GOPROXY=off make verify` exits code `0` (includes `golangci-lint` `0 issues.` across both Go modules, `-race` unit/integration tests, `check_docs_chain.py`, `check_feature_map.py`, zero `TODO`/`FIXME` stubs).
- [x] **Command**: `GOPROXY=off make eval` exits code `0` (`47/47` regression checks, SHA-256 dataset lock verified, `3/3` mutant graders caught).
- [x] **Command**: `make check-bands && (cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./...) && GOPROXY=off GOOS=windows go vet ./...` exits code `0`.
- [x] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits code `0`.

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `REVIEW.md` Pre-Implementation Validation Gate. Every confirmed Important from spec/plan validation maps to a named test that must pass before `status: shipped`.

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `airgap-skill-isolation` | Pre-Review | Step 3.1 | `TestRuntimeDevKnowledgeSkillConditionalLoading` | [x] |
| `forbidden-env-fallback-key` | Pre-Review | Step 1.1 | `TestConfigMCPCredentialDenylistAcrossBothTransports` | [x] |
| `skill-resource-loading-and-no-shell` | Pre-Review | Step 2.1 | `TestSkillsToolsetDevKnowledgeResourcesAndHygiene` | [x] |
| `post-mcp-closer-cleanup` | PR-Verifier-1 | Step 3.1 | `TestNewRuntimeClosesMCPClosersOnPostMCPError` | [x] |
| `cli-host-env-isolation` | PR-Verifier-1 | Step 1.1 | `TestMain` / `TestCLIMCPWarningsToStderrKeepJSONCleanAndFormatWarnings` | [x] |
