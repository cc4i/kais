---
slug: gateway-api-prebaked-views
kind: intent
status: accepted
---

# Intent: Prebaked Gateway API Views & Env-Safe Test Isolation (Milestone 012)

**Author**: @cc4i  
**Date**: 2026-12-06  
**Status**: Accepted (2026-12-06)  
**Target Milestone**: v0.2-generative-tui-and-sre (`012` — Prebaked Gateway API Views)

---

## 1. Problem Statement

Cluster operators inspecting Kubernetes Gateway API resources in `kais-tui` and `kais-cli` today receive only the minimal generic CRD fallback table and lack first-class navigation commands and status columns.

- **Current State**:
  1. `viewRegistry` in `kaiscore/pkg/engine/table_registry.go` prebakes 21 core Kubernetes resource views (`pods`, `nodes`, `deployments`, `services`, `ingresses`, `endpointslices`, etc.) plus generic `*`.
  2. `gateway.networking.k8s.io` resources (`Gateway`, `GatewayClass`, `HTTPRoute`, `GRPCRoute`, `ReferenceGrant`) fall through to `genericViewDef()`, displaying only `[NAMESPACE,] NAME, KIND, STATUS, AGE`.
  3. Gateway API resources use `Accepted`, `Programmed`, and `ResolvedRefs` conditions rather than `Ready`, so `STATUS` routinely renders `-` while omitting external addresses, `GatewayClass`, listener protocols/ports, hostnames, attached routes, and backend refs.
  4. `cmd/kais-tui` (`commands.go`, `views.go`) and `kaiscore/cmd/kais-cli` (`root.go`) expose no prebaked `:gtw`, `:gc`, `:httproute`, `:grpcroute`, or `:refgrant` commands or pane title normalizations (`discovery.go` only sets `caps.GatewayAPI` when advertised by the server).
  5. Separately, running `make release` or `make verify` locally in a shell with `GEMINI_API_KEY` or `GOOGLE_API_KEY` exported fails `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` in `kaiscore/pkg/agent/manager_test.go` because the test resets only custom test env vars without clearing provider fallback keys.
- **User Pain / Friction**: Debugging Gateway API traffic in production clusters (such as `codahive`) requires manual `:cols +...` expressions on every session or external `kubectl` calls just to see gateway addresses, classes, listeners, attached routes, or `Programmed`/`Accepted` health.
- **Impact & Urgency**: High operational friction on clusters using Kubernetes Gateway API; clean additive extension of Milestone 011's `viewRegistry`.

---

## 2. Proposed Outcome

1. **5 Prebaked Gateway API Views (`gateway.networking.k8s.io`, `v1` / `v1beta1`)**:
   - **Gateway** (`gateway.networking.k8s.io/gateways`, commands `:gtw`, `:gateway`, `:gateways`):
     - Compact default: `[NS], NAME, CLASS, ADDRESS, LISTENERS, PROGRAMMED, AGE`
     - Wide / Picker pool adds: `ACCEPTED, ATTACHED-ROUTES, HOSTNAMES`
     - `ADDRESS` aggregates assigned `.status.addresses[*].value`; `LISTENERS` summarizes `.spec.listeners[*]` (`protocol:port`, e.g. `HTTP:80,HTTPS:443`); `PROGRAMMED` reads `.status.conditions[type=="Programmed"].status`; `ACCEPTED` reads `.status.conditions[type=="Accepted"].status`; `ATTACHED-ROUTES` sums `.status.listeners[*].attachedRoutes`.
   - **GatewayClass** (`gateway.networking.k8s.io/gatewayclasses`, cluster-scoped, commands `:gc`, `:gatewayclass`, `:gatewayclasses`):
     - Compact default: `NAME, CONTROLLER, ACCEPTED, AGE`
     - Wide / Picker pool adds: `DESCRIPTION, PARAMETERS`
   - **HTTPRoute** (`gateway.networking.k8s.io/httproutes`, commands `:httproute`, `:httproutes`):
     - Compact default: `[NS], NAME, HOSTNAMES, PARENTS, ACCEPTED, RULES, AGE`
     - Wide / Picker pool adds: `BACKENDS, RESOLVED-REFS`
   - **GRPCRoute** (`gateway.networking.k8s.io/grpcroutes`, commands `:grpcroute`, `:grpcroutes`):
     - Compact default: `[NS], NAME, HOSTNAMES, PARENTS, ACCEPTED, RULES, AGE`
     - Wide / Picker pool adds: `BACKENDS, RESOLVED-REFS`
   - **ReferenceGrant** (`gateway.networking.k8s.io/referencegrants`, commands `:refgrant`, `:referencegrant`, `:referencegrants`):
     - Compact default: `[NS], NAME, FROM, TO, AGE`
     - Wide / Picker pool adds: `LABELS`
2. **Version-Agnostic GVR Matching & Discovery Aliases (`kaiscore/pkg/k8s`)**:
   - Register offline aliases for `gtw`/`gateway`/`gateways`, `gc`/`gatewayclass`/`gatewayclasses`, `httproute`/`httproutes`, `grpcroute`/`grpcroutes`, and `refgrant`/`referencegrant`/`referencegrants` defaulting to `gateway.networking.k8s.io/v1` (except `ReferenceGrant`, `v1beta1`), while preserving live server-preferred API versions (`v1` or `v1beta1`) discovered via `ServerPreferredResources()`.
   - Exclude short alias `gw` from offline defaults so Istio `networking.istio.io/gateways` does not collide with Gateway API when both CRDs exist on a cluster.
3. **Full `kais-tui`, `kais-cli`, `list_resources` & Formatting Parity**:
   - Register `:gtw`, `:gc`, `:httproute`, `:grpcroute`, and `:refgrant` in `internal/tui/commands.go` and subcommands in `kaiscore/cmd/kais-cli/root.go` with full `--wide`, `--sort`, `--cols`, `-n`, `-A`, `table`/`md`/`json`, and `views.yaml` support.
   - Normalize framed pane titles in `internal/tui/views.go` (`Gateways`, `GatewayClasses`, `HTTPRoutes`, `GRPCRoutes`, `ReferenceGrants`) and add semantic `True`/`False`/`Unknown` coloring for `PROGRAMMED`, `ACCEPTED`, and `RESOLVED-REFS` within the existing `40/40` Help overlay ceiling and `RenderHelpCommands` line budget.
   - Support `c` column picker, `W` wide toggle, `s`/`:sort`, and System 2 `list_resources` table formatting identically to the core 21 views.
4. **Env-Safe Degraded `ModelManager` Test Isolation (`kaiscore/pkg/agent`)**:
   - Clear `GEMINI_API_KEY` and `GOOGLE_API_KEY` inside `TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings` (`kaiscore/pkg/agent/manager_test.go`) so `make verify` and `make release` succeed reliably in developer shells with API keys exported.

---

## 3. Affected Users & Systems

- **Target Personas / Users**: Cluster operators and SREs using `kais-tui` or `kais-cli` on clusters running Kubernetes Gateway API (`v1` / `v1beta1`), plus contributors running local `make verify` / `make release`.
- **Affected Systems / Services**:
  - `kaiscore/pkg/engine` (`contracts.go`, `table_registry.go`, `table_registry_test.go`)
  - `kaiscore/pkg/k8s` (`discovery.go`, `k8s_test.go`)
  - `kaiscore/pkg/orchestrator` (`orchestrator.go`, `views_state.go`, `views_state_test.go`)
  - `kaiscore/cmd/kais-cli` (`root.go`, `cli_test.go`)
  - `internal/tui` (`commands.go`, `commands_test.go`, `views.go`, `views_test.go`)
  - `kaiscore/pkg/agent` (`manager_test.go`)
- **Third-Party Dependencies**: None; continues pure-Go inspection over `ResourceDoc.Raw` without adding `sigs.k8s.io/gateway-api` Go module dependencies.

---

## 4. Constraints & Boundaries

- **Security & Privacy**: Zero Secret material changes; keep existing `SafeProjection` and `ScrubCell` boundaries intact; zero third-party dependency additions.
- **Performance**: Pure-Go in-memory field extraction from already-listed `ResourceDoc` objects; zero extra API calls.
- **Backward Compatibility**: Existing 21 core views, `views.yaml` overrides (including custom Gateway columns saved prior to Milestone 012), `HelpSections` 40/40 line budget, and firewall rules (`kaiscore` isolation, `k8s.io/*` boundary, `adk`/`genai` isolation) remain intact.
- **Out of Scope**:
  - Experimental Gateway API L4 route kinds (`TCPRoute`, `TLSRoute`, `UDPRoute`) and `BackendTLSPolicy`.
  - Istio `networking.istio.io/gateways` or vendor-specific gateway CRDs.
  - Generic server-side `meta.k8s.io/v1` `Table` fetching or CRD `additionalPrinterColumns` evaluation.

---

## 5. Open Questions & Assumptions

1. **Condition Aggregation When Multiple Parent Refs Exist (`HTTPRoute` / `GRPCRoute`)**: Assumes summary condition columns (`ACCEPTED`, `RESOLVED-REFS`) aggregate `.status.parents[*].conditions` conservatively (`False` if any parent fails, `True` if all reported parents pass, `Unknown` / `-` otherwise) unless overridden in `views.yaml`.
2. **Gateway API Group Matching**: Assumes `viewRegistry` keys (`"gateway.networking.k8s.io/gateways"`, etc.) remain version-agnostic so both `v1` and `v1beta1` `Gateway`/`HTTPRoute`/`ReferenceGrant` objects render with identical columns without duplicating registry definitions.

---

## 6. Approval & Handover

- **Product Owner Review**: [x] Approved by @cc4i on 2026-12-06
- **Ready for Stage 2 (Design)**: `docs/specs/2026-12-06-gateway-api-prebaked-views-design.md`
