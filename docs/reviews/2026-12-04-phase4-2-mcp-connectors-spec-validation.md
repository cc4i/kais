---
slug: phase4-2-mcp-connectors
kind: report
status: final
---

# Spec Validation Report: Phase 4.2 (`005.2`) — Optional Read-Only ADK MCP Connectors & Local `stdio` Transport

**Target Spec**: [`docs/specs/2026-12-04-phase4-2-mcp-connectors-design.md`](../specs/2026-12-04-phase4-2-mcp-connectors-design.md)  
**Linked Intent**: [`docs/intent/2026-12-03-phase4-2-mcp-connectors-intent.md`](../intent/2026-12-03-phase4-2-mcp-connectors-intent.md)  
**Panel**: 3 Independent Read-Only Skeptics (Skeptic 1: Security & Isolation; Skeptic 2: Contract & Codebase Compatibility; Skeptic 3: Protocol, Concurrency & Lifecycle)  
**Date**: 2026-12-04  
**Verdict**: PASSED (Round 2 <= 3; 2-of-3 majority APPROVED, 0 confirmed Blockers; final 1-vote eval-hygiene Blocker & remaining Importants folded into spec and verified green)

---

## 1. Round-by-Round Vote Summary

| Round | Skeptic 1 (Security) | Skeptic 2 (Contracts) | Skeptic 3 (Lifecycle) | Confirmed Blockers | Outcome |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Round 1 | REJECTED | REJECTED | REJECTED | 5 | Revise spec |
| Round 2 | APPROVED | REJECTED (1-vote file-URI eval-hygiene string) | APPROVED | 0 | **PASSED** (trivial eval-hygiene fix + Round 2 Importants folded in) |

---

## 2. Round 1 Confirmed Findings Resolved in Round 2

1. **B1 (`3/3` votes — Read-Only `BeforeToolCallback` + Namespacing & Built-In Collision)**: Added internal `mcpToolMeta` interface returning untruncated `(remoteName, annotations)` checked exclusively by `BeforeToolCallback`, collapsed consecutive `_` in `config.SanitizeMCPIdentifier`, applied uniform 64-char hash cap to both `devknowledge_*` and `mcp_*`, prevented tokenizing `<server>`, preserved built-in `isMutatingToolName` for `run_upgrade_check` and `propose_resource_patch`, added acronym + digit boundary tokenization, and expanded the preset/shell mutating verb denylist.
2. **B2 (`3/3` votes — HTTP Egress, Scheme/Userinfo, Preset Header Conflicts, Cloned `*http.Client` & `timeoutSeconds: 31..60`)**: Enforced `http`/`https` scheme + `u.User == nil`, canonicalized headers, banned CR/LF/NUL and framing/hop-by-hop/protocol headers & collisions, preserved literal `authPrefix` via `*string`, blocked cloud metadata endpoints + dial-time IP guard under `--airgapped`, and required shallow-cloned per-toolset `*http.Client` + `*http.Transport` with `Timeout=0` and strict same-origin `CheckRedirect`.
3. **B3 (S3 Lifecycle Blocker — `stdio` Child Process Lifetime)**: Decoupled child process lifetime from `discCtx` (5s) and per-turn `Analyze(ctx)` using toolset-owned `exec.Command` + Unix `//go:build unix` `Setpgid` teardown (`!unix` fallback) + single `cmd.Wait()` owner goroutine.
4. **B4 (S1 Security Blockers — Credential Exfiltration & Short-Token / Scrub-Before-Truncate Leakage)**: Enforced `config.IsForbiddenMCPEnvVar` + active AI/DevKnowledge API key exclusion across BOTH `stdio` `envFrom` and HTTP `apiKeyEnv`/`bearerTokenEnv` in BOTH `config.Load` and `pkg/agent`; skipped `RuntimeConfig.APIKeys` keys matching configured profile names; omitted `HOME` from default `stdio` baseline (explicit opt-in via `envFrom`); required exact-value redaction of toolset secrets, deep-cloned recursive arg scrubbing, `tools/list` metadata scrubbing, scrub-before-truncate UTF-8-safe caps, and `AfterToolCallback` error scrubbing.
5. **B5 (`2/3` overlap — TUI Narrative-Only Warning Drop & `StartupWarnings()` Contract)**: Defined exact `StartupWarnings()` triggers (excluding default unconfigured `DeveloperKnowledge`), added additive `ViewSpec.Warnings []string` populated in both `handleDiagnose` and `handleNaturalLanguage`, and surfaced warnings in `internal/tui/model.go:670-696` even on narrative-only AI turns.
6. **Confirmed Importants (`CI1–CI4`)**: Fixed `cmd/kais-tui/root.go:103` eager `defer cleanup()` note + `signal.NotifyContext` in both `main.go` files, added 30s failed-discovery cooldown + `closed` guard, specified strict JSON-RPC `id` matching / `-32601` server-request rejection / continuous `4 KiB` per-line-scrubbed stderr ring / `4 MiB` stdout teardown, and added HTTP `404` serialized re-init + incremental SSE `id` matching + best-effort `DELETE` on `Close()`.

---

## 3. Round 2 Post-Vote Refinements & Carry-Over Red Tests (For Stage 2b Plan §6)

All Round 2 findings (1-vote file-URI eval-hygiene Blocker from S2, 2 Importants from S1, 2 Importants from S2, 2 Nits from S3) were folded into [`2026-12-04-phase4-2-mcp-connectors-design.md`](../specs/2026-12-04-phase4-2-mcp-connectors-design.md). Per `docs/REVIEW.md`, the following high-value invariants carry into the Stage 2b Plan `Validation Carry-Over` table as named Red tests:

| Carry-Over ID | Source | Required Behavioral Red Test |
| :--- | :--- | :--- |
| `I1-beforetool-truncation-server-builtin` | R1 B1 (`3/3`) | MCP `BeforeToolCallback` blocks truncated/camelCase/acronym/annotation mutating MCP tools via `mcpToolMeta`, allows safe tools on verb-named servers (`argocd-sync`, `get_autoscaler_metrics`), and leaves `run_upgrade_check` & `propose_resource_patch` untouched |
| `I2-schema-transport-header-metadata` | R1 B2 + R2 S1/S2 | Draft-07 `properties: false` reports exact mixed field, rejects `readOnly: false`, non-HTTP schemes, userinfo, cloud metadata (including overridden `developerKnowledge.endpoint`), CRLF/protocol headers, and sanitizes malformed URLs in `toValidationError` |
| `I3-credential-env-isolation-both-transports` | R1 B2 (`S1`) | `IsForbiddenMCPEnvVar` + active AI/DevKnowledge API key exclusion enforced on BOTH `stdio` `envFrom` and HTTP `apiKeyEnv`/`bearerTokenEnv` in `config.Load` and `pkg/agent`, `RuntimeConfig.APIKeys` profile-name isolation, and default `HOME` omission |
| `I4-exact-secret-and-nested-scrub` | R1 B4 + R2 S1 I1/S2 I2 | Exact-value redaction catches 20-char PagerDuty/short secret tokens without corrupting non-secret `envFrom` (`LOG_LEVEL=info`, `PROMETHEUS_URL`), deep-scrubs nested args/map keys/`[]byte`/`tools/list` metadata, scrubs before truncation, and scrubs `ViewSpec.Warnings` + returned `AfterToolCallback` errors |
| `I5-stdio-lifetime-id-cancel-pgid` | R1 B3 + CI1/CI3 | `stdio` child survives `discCtx` (5s) and per-turn `Analyze` cancellation, matches JSON-RPC `id` under concurrent calls + unsolicited notifications + `-32601` server requests + post-cancel stale replies, drains >4 KiB stderr without deadlock, tears down >4 MiB stdout, and reaps child PGID cleanly on `Runtime.Close()` (including fixed `cmd/kais-tui` defer) |
| `I6-http-clone-redirect-404-sse-cooldown` | R1 B2 + CI2/CI4 | Cloned `*http.Client`/`*http.Transport` supports `timeoutSeconds > 30` without mutating `cfg.HTTPClient`, blocks cross-origin redirects & metadata/public dial IPs under `--airgapped`, recovers once on HTTP 404 session expiry, matches SSE by JSON-RPC `id`, and caches failed discovery with 30s cooldown |
| `I7-warning-surfacing-cli-tui-orch` | R1 B5 (`2/3`) | Default unconfigured `DeveloperKnowledge` emits zero startup warnings (`cli_test.go:334-340` JSON stdout clean); explicit MCP startup/discovery warnings surface via `StartupWarnings`, `MCPWarnings`, `DeepAnalysisResult.Warnings`, `ViewSpec.Warnings` (both `handleDiagnose` & `handleNaturalLanguage`), TUI `StartupNotice`, and narrative-only TUI `handleAIDone` |

---

## 4. Sign-Off
- **Spec Validator Status**: PASSED on 2026-12-04 (Round 2, 2-of-3 APPROVED, 0 confirmed Blockers; `make eval` + `check_docs_chain.py` verified exit 0)
- **Next Step**: Present [`docs/specs/2026-12-04-phase4-2-mcp-connectors-design.md`](../specs/2026-12-04-phase4-2-mcp-connectors-design.md) for explicit human approval (`status: approved`) before authoring the Stage 2b Plan.
