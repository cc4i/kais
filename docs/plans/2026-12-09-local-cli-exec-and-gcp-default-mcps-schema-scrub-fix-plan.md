---
slug: local-cli-exec-and-gcp-default-mcps
kind: plan
status: shipped
shipped: d5df8d4
parent: docs/specs/2026-12-09-local-cli-exec-and-gcp-default-mcps-design.md
---

# Plan: Post-M020 Live-Cluster Reliability Bundle (MCP Schema Scrubbing, Discovery Precedence, Ordered Diff, Patch Types, Multi-Step HITL Guidance & Hubble TLS)

**Linked Spec**: [`docs/specs/2026-12-09-local-cli-exec-and-gcp-default-mcps-design.md`](../specs/2026-12-09-local-cli-exec-and-gcp-default-mcps-design.md)  
**Date**: 2026-12-09  
**Status**: Shipped (`d5df8d4`, 2026-12-09)

## 1. Root Causes Surfaced in Live GKE Session (`e36d6e`)

1. **MCP `inputSchema` redaction**: `deepScrubValue` ran key-name redaction over MCP tool schemas (`properties.pageToken.type: "string"` -> `"<REDACTED>"`), causing Gemini API `400 INVALID_ARGUMENT`.
2. **Discovery alias hijack (`pods` -> `metrics.k8s.io/v1beta1/pods`)**: `DiscoveryRegistry.registerAliases` did not protect core `v1` (`Group == ""`) and standard built-in API groups over `metrics.k8s.io`, so `list_resources("pods")` returned `PodMetrics` (`0/0 Unknown 0s`) and hid crashing pods, while `list_resources("v1/pods")` failed.
3. **Silent Turn-1 cutoff (`maxLLMCallsPerTurn = 8`)**: Multi-hop investigations hit the 8-call ceiling and emitted zero narrative text when `captured != nil`.
4. **Multiset line diff**: `computeLineDiff` / `simpleLineDiff` used unordered `map[string]int` frequency subtraction, returning `unifiedDiff: ""` on swapped lines (such as swapped `8080`/`8090` container port names).
5. **Array-edit friction & multi-step HITL clarity**: `propose_resource_patch` / `apply_resource_patch` hardcoded RFC 7396 `merge` patch (replacing entire `containers[]`/`volumes[]` arrays) and system instructions lacked explicit single-confirmation-per-turn `"Step X of N"` discipline for multi-patch remediations (while preserving Turn-2 `SkipSummarization = true`).
6. **Hubble auto-PF TLS SAN verification**: Auto port-forwarding `hubble-relay` to `127.0.0.1:<port>` left `tls.Config.ServerName` empty, failing x509 validation against `127.0.0.1`.

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/redact/scrub.go`, `redact_test.go` | Modify | Exempt pagination cursor keys (`pageToken`, `nextPageToken`, `continuationToken` + snake_case) in `isNonSecretSchemaKey` and honor it in `IsSensitiveKey`. |
| `kaiscore/pkg/agent/session_jsonl.go`, `mcp.go`, `mcp_stdio.go`, `mcp_test.go` | Modify | Add `deepScrubJSONSchema` (`checkSensitiveKeys=false`) for MCP `inputSchema` sanitization with regression tests. |
| `kaiscore/pkg/k8s/discovery.go`, `discovery_test.go` | Modify | Enforce 3-tier alias precedence (core `v1` & built-in K8s groups > GA extensions > third-party/`metrics.k8s.io`), never let `metrics.k8s.io` claim bare `pods`/`nodes`, and support explicit `v1/<res>` & `<group>/<version>/<res>` in `ResolveGVR`. |
| `kaiscore/pkg/policy/sanitize.go`, `sanitize_test.go`, `kaiscore/pkg/k8s/direct.go` | Modify | Replace unordered multiset line diff with ordered LCS line diff so swapped lines produce accurate unified diffs; support RFC 6902 JSON Patch arrays in `ScrubPatchForAudit` & `PatchHasStructuralSecret`. |
| `kaiscore/pkg/policy/gate.go`, `policy_test.go` | Modify | Support `engine.PatchStrategicMerge` and `engine.PatchJSON` validation (forbidding metadata/RV tampering, `<REDACTED>`, and structural secrets on JSON Patch ops). |
| `kaiscore/pkg/agent/hitl.go`, `hitl_test.go`, `runtime.go`, `agent_test.go` | Modify | Raise `maxLLMCallsPerTurn` (`8 -> 16`), always emit limit-hit text when `limitHit && text == ""` regardless of `captured`, add optional `patchType` (`merge`\|`strategic`\|`json`) with atomic RV pinning (`{"op":"test","path":"/metadata/resourceVersion",...}` for JSON Patch), and add single-confirmation `"Step X of N"` multi-step remediation instructions while keeping `SkipSummarization = true`. |
| `kaiscore/pkg/k8s/hubble_flows.go`, `k8s_test.go` | Modify | Default `tls.Config.ServerName` to `hubble-relay.<relayNS>.svc.cluster.local` during auto-PF when `remote.hubble.serverName` is unset. |
| `docs/FEATURE-MAP.md`, `docs/INDEX.md` | Modify | Update surface map and index. |

## 3. Execution Checklist (TDD: Red -> Green -> Refactor)

- [x] **Group 1 (Red -> Green -> Refactor)**: Fix MCP `inputSchema` scrubbing (`deepScrubJSONSchema`) & pagination-key exemptions with tests (`redact_test.go`, `mcp_test.go`).
- [x] **Group 2 (Red -> Green -> Refactor)**: Fix `DiscoveryRegistry` core `v1`/built-in precedence, `metrics.k8s.io` protection, and `v1/<res>`/`<group>/<version>/<res>` resolution with tests (`scale_s3_test.go`).
- [x] **Group 3 (Red -> Green -> Refactor)**: Replace multiset diff with ordered LCS diff (`policy/sanitize.go` & `k8s/direct.go`) and add `strategic`/`json` `patchType` support across `policy/gate.go` & `agent/hitl.go` with tests (`sanitize_test.go`, `hitl_test.go`).
- [x] **Group 4 (Red -> Green -> Refactor)**: Raise `maxLLMCallsPerTurn` to `16`, fix `limitHit && text == ""` fallback, add single-confirmation multi-step guidance in `runtime.go`, and set Hubble auto-PF default `ServerName` with tests (`scale_s3_test.go`).
- [x] **Final Proof & Ship**: Run `make format && make docs-index && make verify && make eval && make check-bands && make build-cli && make build` + cross-arch `linux/amd64` budget check (`31.65 MiB` `darwin/arm64`, `33.30 MiB` `linux/amd64`), commit locally (`d5df8d4`), and stamp plan `shipped`.
