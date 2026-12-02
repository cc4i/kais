---
slug: phase3-async-s1-sre-cockpits
kind: plan
status: shipped
shipped: 516b153
parent: docs/specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md
---

# Plan: Right-Only Clean `KAIS` Logo, Natural Kopilot + Google Search Tool & Developer Knowledge MCP (`Milestone 004 / Phase 3`)

**Linked Spec**: [`docs/specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md`](../specs/2026-12-02-phase3-async-s1-sre-cockpits-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-02  
**Status**: Shipped (516b153)

---

## 1. Scope

1. Remove the `"⎈ KAIS"` badge text (`*kais`) from the geometric `KAIS` wordmark and ensure no logo renders on the left side of empty or compact views (top-right / Help right column only, keeping version `v0.2.0-dev` and `by CC`).
2. Enable natural conversational LLM answers in Kopilot (avoiding mandatory K8s tool calls on conceptual questions) and add an ADK-Go v2 `google_search` tool (`agenttool` + `geminitool.GoogleSearch{}`) controlled by `ai.googleSearch` (`true` default, disabled under `--airgapped`).
3. Connect Kopilot to Google Cloud Developer Knowledge MCP Server (`https://developerknowledge.googleapis.com/mcp`) via a pure-Go Streamable HTTP ADK `tool.Toolset` (zero new `go.mod` dependencies), configurable under `mcp:` in `kais.yaml` with read-only defaults and graceful degradation offline/without API key.

## 2. Execution Steps (TDD)

- [x] **Step 1 (Red & Green — Config)**: Add failing tests in `kaiscore/pkg/config/config_test.go` for `ai.googleSearch` and `mcp` defaults/overrides/`--airgapped` checks, then extend `schema/kais.v1alpha1.json`, `config.go`, and `loader.go`.
- [x] **Step 2 (Red & Green — Agent Tools & MCP)**: Add failing tests in `kaiscore/pkg/agent/agent_test.go` for natural conversational answers, `google_search` sub-agent HTTP requests (`"googleSearch": {}`), and Streamable HTTP Developer Knowledge MCP (`X-Goog-Api-Key`, `MCP-Session-Id`, JSON + SSE responses, read-only filtering, graceful failure); implement `search.go`, `mcp.go`, `callbacks.go`, `runtime.go`, and wire `MCPConfig` in `cmd/kais-tui/root.go` and `kaiscore/cmd/kais-cli/root.go`.
- [x] **Step 3 (Red & Green — Clean Right-Only Logo & Evals)**: Update tests in `internal/tui/{views_test,model_test}.go` and `cmd/kais-tui/root_test.go` asserting zero `"⎈ KAIS"` and zero left logo while keeping `v0.2.0-dev` + `by CC` + geometric wordmark on the top right; implement changes in `internal/tui/{views,overlay,model}.go` and extend `evals/{eval-config.json,manifest.json}`.
- [x] **Step 4 (Refactor & Verify)**: Run `go test -count=5 -race` on TUI/root, standalone `kaiscore` `-race` tests & coverage, `make format`, `make docs-index`, `make verify`, `make eval`, `make audit`, `make check-bands`, `make build`, `make build-cli`, and `make cover`.
- [x] **Step 5 (Ship)**: Update `docs/FEATURE-MAP.md`, create Commit 1 (code + docs), and stamp `status: shipped` + `<sha>` in docs-only Commit 2.

## 3. Proof of Correctness

- [x] `make verify && make eval && make audit && make check-bands && make build && make build-cli && make cover` exits `0`.
- [x] `./bin/kais-cli` stays `< 35 MB`, `kaiscore/go.mod` stays untouched, zero `"⎈ KAIS"` / `"copilot"` appears in non-test TUI code, and `config`, `orchestrator`, `internal/tui`, and `cmd/kais-tui` maintain `>= 80%` coverage.
