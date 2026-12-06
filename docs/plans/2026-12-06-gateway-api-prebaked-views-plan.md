---
slug: gateway-api-prebaked-views
kind: plan
status: shipped
shipped: 163db8d
parent: docs/specs/2026-12-06-gateway-api-prebaked-views-design.md
---

# Plan: Prebaked Gateway API Views & Env-Safe Test Isolation (Milestone 012)

**Linked Spec**: [`docs/specs/2026-12-06-gateway-api-prebaked-views-design.md`](../specs/2026-12-06-gateway-api-prebaked-views-design.md)  
**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Shipped  

---

## 1. Scope & Strategy

- **Objective**: Implement pure-Go prebaked table views for the five core Kubernetes Gateway API resources (`Gateway`, `GatewayClass`, `HTTPRoute`, `GRPCRoute`, `ReferenceGrant`) across `v1` and `v1beta1`, discovery aliases without Istio `gw` collision, full TUI/`kais-cli`/`list_resources` parity with semantic condition styling and width-safe Help wrapping, and env-var isolation in `kaiscore/pkg/agent/manager_test.go`.
- **Strategy**: Vertical-slice Test-Driven Development (`Red -> Green -> Refactor & make verify`) over existing interfaces (`viewRegistry`, `DiscoveryRegistry`, `resourceSubSpec`, `commandSpecs`, `RenderHelpCommands`, `styleForCell`, `normalizeResourceTitleBase`) with zero external Go dependencies and zero firewall relaxations.
- **Estimated Execution Groups**: 3 sequential TDD groups covering `kaiscore/pkg/engine`, `kaiscore/pkg/{k8s,orchestrator,agent}` + `kaiscore/cmd/kais-cli`, and `internal/tui` + governance proof.

---

## 2. File Change Map

| Path | Change Type | Purpose / Description |
| :--- | :--- | :--- |
| `kaiscore/pkg/engine/contracts.go` | Modify | Export `GVRGateways`, `GVRGatewayClasses`, `GVRGRPCRoutes`, `GVRReferenceGrants` alongside `GVRHTTPRoutes` (`L56`) |
| `kaiscore/pkg/engine/tables.go` | Modify | Mark `"gatewayclasses": true` in `clusterScopedResources` (`L38-55`) and update `"21"` -> `"26"` doc comments (`L63, L90`) |
| `kaiscore/pkg/engine/table_registry.go` | Modify | Add 5 version-agnostic `gateway.networking.k8s.io/*` `viewRegistry` defs with strict-typed extractors and `RowSeverity` |
| `kaiscore/pkg/engine/table_registry_test.go` | Modify | Add `TestFormatResourceTableWithOptionsGatewayAPIV1AndV1Beta1MalformedRawAndSorting` |
| `kaiscore/pkg/engine/tables_test.go` | Modify | Cover `GVRGatewayClasses` cluster scope and namespaced Gateway API GVRs in `TestIsClusterScopedGVR` |
| `kaiscore/pkg/k8s/discovery.go` | Modify | Add offline Gateway API + `.gateway.networking.k8s.io` aliases (no `gw`), `<resource>.<group>` indexing, `v1` > `v1beta1` priority, full alias sync, and Istio `gw` guard |
| `kaiscore/pkg/k8s/k8s_test.go` | Modify | Add `TestDiscoveryRegistryGatewayAPIv1Beta1IstioNonCollisionAndGroupQualification` |
| `kaiscore/pkg/orchestrator/views_state.go` | Modify | Ignore `-n`/`-A` namespace filters in `resolveSnapshot` for cluster-scoped GVRs |
| `kaiscore/pkg/orchestrator/views_state_test.go` | Modify | Add `TestGatewayAPITier0ClusterScopeViewsYAMLOverrideAndErrorPropagation` |
| `kaiscore/pkg/agent/agent_test.go` | Modify | Add `TestListResourcesGatewayAPIPrebakedTableAndRBACError` |
| `kaiscore/pkg/agent/manager_test.go` | Modify | Clear `GEMINI_API_KEY` and `GOOGLE_API_KEY` in `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` |
| `kaiscore/cmd/kais-cli/root.go` | Modify | Register `gtw`, `gc`, `httproute`, `grpcroute`, and `refgrant` subcommands in `resourceSubSpec` (`L533-558`) |
| `kaiscore/cmd/kais-cli/cli_test.go` | Modify | Add `TestCLIGatewayAPISubcommandsWideSortColsAndClusterScope` |
| `internal/tui/commands.go` | Modify | Register 5 Gateway API `CategoryResources` verbs (`L65-88`) and greedy width-aware `RenderHelpCommands` resource wrapping (`L682-698`) |
| `internal/tui/commands_test.go` | Modify | Add `TestRenderHelpCommandsGreedyWrapIncludesGatewayAPIVerbsUnder40x34` |
| `internal/tui/views.go` | Modify | Add `roleCondition` styling (`PROGRAMMED`/`ACCEPTED`/`RESOLVED-REFS`), compact width floors (`L386-419`), `shortGraphKind` (`L1245-1270`), and `normalizeResourceTitleBase` (`L2129-2184`) |
| `internal/tui/views_test.go` | Modify | Add `TestFormatPaneTitleGatewayAPIConditionStylingAndSplitLayout` and verify `OverlayHelp` remains `40/40` |
| `docs/FEATURE-MAP.md` | Modify | Document Milestone 012 Gateway API views, discovery/CLI/TUI parity, and env-safe test isolation |
| `docs/plans/00-ROADMAP.md` | Modify | Link Milestone 012 plan (`IN_CONSTRUCTION` during Group 1..3, `COMPLETED` upon Commit 2) |
| `docs/INDEX.md` | Modify | Regenerate artifact index via `make docs-index` |

---

## 3. Micro-Stepped Execution Groups

### Pre-Flight Promotion (Before Step 1.1 Go Code Edits)
- [x] **Step 0**: Upon human approval of this plan, promote `docs/plans/2026-12-06-gateway-api-prebaked-views-plan.md` to `status: in-progress` (`**Status**: In Progress`), set Milestone `012` to `IN_CONSTRUCTION` in `docs/plans/00-ROADMAP.md`, and run `GOPROXY=off make docs-index && GOPROXY=off make audit` so `generate_docs_index.py --check` passes across all intermediate groups.

### Execution Group 1: Pure-Go Gateway API Registry & Cluster Scope (`kaiscore/pkg/engine`)
- [x] **Step 1.1 (Red)**: In `kaiscore/pkg/engine/table_registry_test.go`, add `TestFormatResourceTableWithOptionsGatewayAPIV1AndV1Beta1MalformedRawAndSorting` covering Spec Scenarios 1.1, 1.2, 2.1, 2.2, 3.2 (including strict `fmt.Sprint`-free type assertions, `ATTACHED-ROUTES`/`RULES` `"-"` handling, conservative multi-parent condition aggregation, `BACKENDS`/`PARAMETERS`/`FROM`/`TO` formats, and Istio `networking.istio.io/gateways` generic fallback); in `kaiscore/pkg/engine/tables_test.go`, expand `TestIsClusterScopedGVR` with `gatewayclasses` (`true`) and namespaced Gateway API resources (`false`). Confirm Red test/compile failure.
- [x] **Step 1.2 (Green)**: Update `kaiscore/pkg/engine/contracts.go` (`GVRGateways`, `GVRGatewayClasses`, `GVRGRPCRoutes`, `GVRReferenceGrants`), `kaiscore/pkg/engine/tables.go` (`clusterScopedResources["gatewayclasses"] = true`, refresh `"21"` -> `"26"` comments at `L63, L90`), and `kaiscore/pkg/engine/table_registry.go` (5 version-agnostic `gateway.networking.k8s.io/*` `viewRegistry` defs using strict type helpers and declaration-order deduplication, refresh `L641` comment). Confirm `(cd kaiscore && GOPROXY=off GOWORK=off go test -race ./pkg/engine/...)` passes.
- [x] **Step 1.3 (Refactor & Verify)**: Seed Milestone 012 under Section 3 of `docs/FEATURE-MAP.md` (satisfying `check_feature_map.py` across intermediate groups) and run `GOPROXY=off make verify` confirming `0 issues.` and green tests.

### Execution Group 2: Discovery Guards, Orchestrator/CLI/System-2 Parity & Agent Env Isolation (`kaiscore/pkg/{k8s,orchestrator,agent}`, `kaiscore/cmd/kais-cli`)
- [x] **Step 2.1 (Red)**: Add failing Red tests:
  - `TestDiscoveryRegistryGatewayAPIv1Beta1IstioNonCollisionAndGroupQualification` in `kaiscore/pkg/k8s/k8s_test.go` (Scenario 3.1 + Spec R2 `I-2`).
  - `TestGatewayAPITier0ClusterScopeViewsYAMLOverrideAndErrorPropagation` in `kaiscore/pkg/orchestrator/views_state_test.go` using a self-contained test reader / `k8s.NewDiscoveryRegistry` without altering `orchestrator_test.go` (Scenarios 1.2, 3.2, 3.3 + `I-3`).
  - `TestCLIGatewayAPISubcommandsWideSortColsAndClusterScope` in `kaiscore/cmd/kais-cli/cli_test.go` (Scenarios 1.1, 1.2, 2.1, 2.2 + `I-3`).
  - `TestListResourcesGatewayAPIPrebakedTableAndRBACError` in `kaiscore/pkg/agent/agent_test.go` (`I-3`).
  - Verify `GEMINI_API_KEY=leak GOOGLE_API_KEY=leak` reproduces failure on `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` in `kaiscore/pkg/agent/manager_test.go` (Scenario 4.2 + `I-5`).
- [x] **Step 2.2 (Green)**: Update `kaiscore/pkg/k8s/discovery.go` (add offline short + `.gateway.networking.k8s.io` keys in `defaultAliasMap` excluding `gw`; update `ensureLoaded` for `<resource>.<group>` with `gv.Group != ""`, `v1` > `v1beta1` priority regardless of slice order, full alias sync when `Kind`/`ShortNames` omitted, preserving `"gw"` for Istio and retaining `"gateway"`/`"gateways"` for Istio on Istio-only clusters while giving Gateway API ownership when both APIs are advertised), `kaiscore/pkg/orchestrator/views_state.go` (ignore `-n`/`-A` namespace filters in `resolveSnapshot` when targeting cluster-scoped GVRs), `kaiscore/cmd/kais-cli/root.go` (add `gtw`, `gc`, `httproute`, `grpcroute`, `refgrant` to `resourceSubSpec` at `L533-558`), and `kaiscore/pkg/agent/manager_test.go:355-358` (`t.Setenv("GEMINI_API_KEY", "")` and `t.Setenv("GOOGLE_API_KEY", "")`). Confirm `(cd kaiscore && GEMINI_API_KEY=leak GOOGLE_API_KEY=leak GOPROXY=off GOWORK=off go test -race ./...)` passes.
- [x] **Step 2.3 (Refactor & Verify)**: Run `GOPROXY=off make verify` across both Go modules confirming `0 issues.` and clean firewalls.

### Execution Group 3: TUI Palette, Greedy Help Wrap, Condition Styling, Titles & Full Proof (`internal/tui`, `docs/`)
- [x] **Step 3.1 (Red)**: Add `TestRenderHelpCommandsGreedyWrapIncludesGatewayAPIVerbsUnder40x34` in `internal/tui/commands_test.go` and `TestFormatPaneTitleGatewayAPIConditionStylingAndSplitLayout` in `internal/tui/views_test.go` (Scenario 4.1 + `I-4`). Confirm Red failures.
- [x] **Step 3.2 (Green)**: Update `internal/tui/commands.go` (5 Gateway API entries in `commandSpecs` `L65-88` and width-aware greedy wrapping in `RenderHelpCommands` `L682-698` guarding `curW == 0`) and `internal/tui/views.go` (`roleCondition` in `tableColRole`/`classifyColRole`/`styleForCell` `L274-318, L603-726`, compact width floors in `computeTableLayout` `L386-419`, `shortGraphKind` `L1245-1270`, and `normalizeResourceTitleBase` `L2129-2184` with `.gateway.networking.k8s.io` stripping and cluster-scoped `GatewayClasses`). Confirm `GOPROXY=off go test -race ./internal/tui/... ./cmd/kais-tui/...` passes with `TestRenderHelpOverlayExact40LineCeiling` intact (`40/40`).
- [x] **Step 3.3 (Docs, Governance & Full Proof)**: Expand Milestone 012 in `docs/FEATURE-MAP.md` (Sections 3–4), update `docs/plans/00-ROADMAP.md`, regenerate `docs/INDEX.md`, and run all Section 5 proof commands cleanly (`0 issues.`).

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| Server discovery slice order causes `v1beta1` to overwrite `v1`, or Gateway CRD `ShortNames: ["gw"]` hijacks Istio `gw` | High | Rank `v1 > v1beta1 > v1alpha*` in `DiscoveryRegistry.ensureLoaded`, keep `"gw"` exclusive to non-Gateway-API groups once registered / skip `"gw"` from Gateway API `ShortNames`, and pre-seed `<resource>.gateway.networking.k8s.io` in `defaultAliasMap` (`v1beta1` `ReferenceGrant` safe under `restHelper`) |
| `stringAt` `fmt.Sprint` fallback leaks `"map[...]"` or panics on malformed/wrong-typed Gateway API `Raw` payloads | High | Mandate strict type assertions (`val.(string)`, `val.([]any)`, `toInt64`) returning `"-"` safely with zero row-severity escalation |
| Group-qualified `:gateways.gateway.networking.k8s.io` or `:gatewayclasses.gateway.networking.k8s.io` leaks raw GVR titles or context scope | Medium | Strip optional `.gateway.networking.k8s.io` suffix inside `normalizeResourceTitleBase` and enforce `clusterScoped == true` for `GatewayClasses` |
| Appending 5 `CategoryResources` verbs overflows `width == 40` in `RenderHelpCommands` or `40/40` `OverlayHelp` ceiling | Medium | Replace fixed `i += 8` resource chunking with greedy `width-2` line wrapping (`curW == 0` guard); leave `HelpSections` unchanged at `40/40` |
| Exported `GEMINI_API_KEY` or `GOOGLE_API_KEY` in developer shell breaks `make release` / `make verify` locally | Medium | Reset `GEMINI_API_KEY` and `GOOGLE_API_KEY` inside `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` alongside `TEST_*` keys |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `GOPROXY=off GEMINI_API_KEY=leak GOOGLE_API_KEY=leak make verify` exits code `0` (`0 issues.` across both Go modules, `-race` tests green, `check_docs_chain.py`, `check_feature_map.py`, zero TODO/FIXME stubs).
- [x] **Command**: `GOPROXY=off make eval && make check-bands` exits code `0` (`47/47` checks, SHA-256 dataset lock verified, `3/3` mutant graders caught).
- [x] **Command**: `(cd kaiscore && GOPROXY=off GOWORK=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...) && GOPROXY=off GOOS=windows go vet ./... && golangci-lint run --max-issues-per-linter=0 --max-same-issues=0 ./...` exits code `0`.
- [x] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits code `0`.

---

## 6. Validation Carry-Over (Confirmed Importants -> Tests)

Per `REVIEW.md` Pre-Implementation Validation Gate. Every confirmed Important from Spec Round 2 maps to a named test that must pass before `status: shipped`.

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `engine-v1-v1beta1-malformed-raw` | R2 (Spec `I-1`) | Step 1.1 | `TestFormatResourceTableWithOptionsGatewayAPIV1AndV1Beta1MalformedRawAndSorting` | [x] |
| `discovery-istio-v1-order-and-dot` | R2 (Spec `I-2`) | Step 2.1 | `TestDiscoveryRegistryGatewayAPIv1Beta1IstioNonCollisionAndGroupQualification` | [x] |
| `orchestrator-gc-scope-views-yaml` | R2 (Spec `I-3`) | Step 2.1 | `TestGatewayAPITier0ClusterScopeViewsYAMLOverrideAndErrorPropagation` | [x] |
| `cli-gateway-api-subcommands` | R2 (Spec `I-3`) | Step 2.1 | `TestCLIGatewayAPISubcommandsWideSortColsAndClusterScope` | [x] |
| `agent-list-resources-gateway-api` | R2 (Spec `I-3`) | Step 2.1 | `TestListResourcesGatewayAPIPrebakedTableAndRBACError` | [x] |
| `tui-help-commands-greedy-40x34` | R2 (Spec `I-4`) | Step 3.1 | `TestRenderHelpCommandsGreedyWrapIncludesGatewayAPIVerbsUnder40x34` | [x] |
| `tui-titles-condition-role-layout` | R2 (Spec `I-4`) | Step 3.1 | `TestFormatPaneTitleGatewayAPIConditionStylingAndSplitLayout` | [x] |
| `agent-manager-gemini-key-leak` | R2 (Spec `I-5`) | Step 2.1 | `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` | [x] |
