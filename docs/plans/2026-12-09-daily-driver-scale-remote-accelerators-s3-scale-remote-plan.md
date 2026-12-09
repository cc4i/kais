---
slug: daily-driver-scale-remote-accelerators
kind: plan
status: shipped
shipped: 4aae680
parent: docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s3-scale-remote-design.md
---

# Plan: S3 (Track C / P1) — Scale Data Plane, Daily `k9s` Ergonomics & Phase 5 `kaiscore/pkg/remote`

**Linked Spec**: [`docs/specs/2026-12-09-daily-driver-scale-remote-accelerators-s3-scale-remote-design.md`](../specs/2026-12-09-daily-driver-scale-remote-accelerators-s3-scale-remote-design.md)  
**Absorbs Roadmap Milestone**: Milestone `006` (`docs/plans/00-ROADMAP.md` — Private Remote Transport, Native Exec/Debug & Auto-PF, per Intent Resolved Decision #2)  
**Author**: @s3-architect  
**Date**: 2026-12-09  
**Status**: Shipped (`4aae680`)  

---

## 1. Scope & Strategy

- **Objective**: Implement Approved Spec S3 (Stories 1–8 across Scale Data Plane, Daily `k9s` Operator Ergonomics, and Phase 5 `kaiscore/pkg/remote`) cleanly on top of S1 (`e5f5cb0`) and S2's refactored Bubble Tea v2 sub-models (`0a1c43d`), preserving all 5 `.golangci.yml` `depguard` firewalls (extending `tui_boundary` to block `kaiscore/pkg/remote` and extending `k8sUmbrellaDenied` to `pkg/remote/`), zero `pkg/k8s <-> pkg/remote` circular imports, zero `k8s.io/*` in `cmd/`, strict redaction/isolation guarantees, and the `< 35 MiB` `CGO_ENABLED=0` `bin/kais-cli` static binary budget.
- **Strategy**: Strict vertical-slice Behavioral TDD (`Red -> Green -> Refactor -> Verify`) across 5 dependency-ordered waves with strictly disjoint file ownership for all parallel workers:
  - **Wave 1 (`Group 1` — Pure-Domain Foundation, Config Schema, Policy & Firewalls, Sequential — `@s3-architect`)**:
    - `kaiscore/pkg/engine`: additive contracts, `ViewSubMode` extensions (`container-list`, `helm-list`, `helm-history`, `port-forward-list`), ephemeral singleflight `SnapshotCacheReader` + `As*Provider` unwrappers, pure-stdlib `DecodeHelmReleaseMetadata` + `:helm` formatters, pure-Go `RemoteExecutor`/`PortForwardManager`/`LocalSecretDecode` + `:pf`/`:containers` formatters, and extended `firewall_test.go`.
    - `kaiscore/pkg/config`: `IsCloudMetadataHost` extended for `0.0.0.0/8` & `::`, `remote` (`ssh`/`socks5`/`gcpIAP`/`awsSSM`/`tailscale`/`hubble`/`defaultDebugImage`) JSON Schema + fail-closed SSRF/airgap/symlink/`0600` semantic validation.
    - `kaiscore/pkg/policy`: `IsProtectedDeleteTarget`, `ExecuteTier0Operation`, `RecordSessionAudit`, and `ListUndoable` exclusion of `"local-read"` & `"session-started"`.
    - Firewalls: `.golangci.yml`, `internal/tui/firewall_test.go` (blocking `kaiscore/pkg/remote` inside `internal/tui/`).
  - **Wave 2 (`Group 2` — Disjoint Backend Packages, 3 Parallel Workers with Zero File Overlap)**:
    - **Worker 2A (`kaiscore/pkg/k8s`)**: `informer.go` (skip non-watchable GVRs & `v1/secrets`, cluster-scoped vs 8-NS LRU split, `MaxItems: 10000` initial-list cap + abort/fallback on truncation, strip `managedFields` + `last-applied-configuration`, `WatchChangeNotifier`), `direct.go` (`ListBounded` default 5,000 / hard cap 20,000, bypass `canICache` for `v1/secrets`, streaming timeout-free `PodLogs` `-f`, `ClusterMutator`, `PDBEvaluator`, `RolloutWatcher`), `context.go` (`KubeContextOptions{UseInformers, DialHook, PortForwardManager, HubbleConfig}`), `discovery.go` & `client.go` (ctx propagation, `apidiscovery.k8s.io/v2` 2-request discovery with 8-worker bounded legacy fallback, retry on 0-resource startup failure), `hubble_flows.go` (TLS/mTLS `MinVersion: TLS 1.2`, in-memory `CanI`-gated Secret certs, lazy auto-PF via `engine.PortForwardManager`).
    - **Worker 2B (`kaiscore/pkg/remote`)**: `transport.go` (dial-time SSRF/metadata/airgap IP validation with pinned-IP dial preventing DNS rebinding), `ssh.go` (pooled multi-hop `ProxyJump` + mandatory `known_hosts` + redial), `socks5.go` (env-var auth), `cloud_tunnel.go` (zero-SDK `gcp-iap`/`aws-ssm` `exec.CommandContext` with minimal env & process-group teardown + loopback `tailscale`), `exec.go` (`SPDYOverWebSocket` + SPDY `remotecommand.NewFallbackExecutor`), `debug.go` (`v1.EphemeralContainer` `restricted`/`general`/`netadmin` profiles + 30s wait + fast-fail `ImagePullBackOff`), `portforward.go` (loopback `127.0.0.1` auto-reconnecting PF + Service-to-Pod EndpointSlices re-resolution), `resize_unix.go` / `resize_other.go`, `manager.go` (resolves `*rest.Config` internally via `clientcmd`/`InClusterConfig`, exposes `DialHook()` + `RemoteExecutor` + `PortForwardManager` so `cmd/` never imports `k8s.io/*`).
    - **Worker 2C (`kaiscore/pkg/health`, `kaiscore/pkg/graph`, `kaiscore/pkg/signals`)**: `health/runner.go` (`SnapshotCacheReader` single-run wiring, `RunWithGraph`, `RunAnalyzersWithGraph`), `health/analyzers_cluster.go` (reuse `engine.DecodeHelmReleaseMetadata`), `health/analyzers_dpv2.go` (`engine.AsHubbleProbeProvider` / `AsNetworkTelemetryProvider`), `health/correlator.go` (`CronJob`/`Job` controller collapse), `graph/builder.go` (`CronJob -> Job -> Pod` edges + `engine.AsNetworkFlowProvider`), `signals/collector.go` (`engine.AsNodeStatsProvider` / `AsNetworkTelemetryProvider`).
  - **Wave 3 (`Group 3` — Orchestrator Integration, Sequential)**:
    - `kaiscore/pkg/orchestrator`: `pendingTier0` confirmation store checked **before** `ConfirmationAgent` (enabling Tier-0 mutations when `DeepAgent == nil`), staleness invalidation on context/policy switch, `tier0_ops.go` (`scale`, `restart`, `delete`, `cordon`, `uncordon`, `drain`, `trigger`), `drill.go` (contextual drill-down matrix + Pod Containers view), `logs_stream.go` (`StreamLogs` multi-pod `<= 8` fan-in, unhealthy-first, scrubbed), `helm.go` (`:helm`, `:helm <release>` history, `DecodeSecretLocal`), `:pf` view/stop, `:dash net` single-graph `RunAnalyzersWithGraph` + `SnapshotCacheReader` reuse, `As*Provider` unwrapping in `dash.go` & `views_state.go`, `:exec`/`:attach`/`:debug` pre-flight authorization & `PrepareRemoteExec`.
  - **Wave 4 (`Group 4` — TUI Sub-Models, Entrypoints & Evals, Disjoint Sub-Waves)**:
    - **Sub-Wave 4A-1 (Parallel Leaf Worker — `internal/tui` Pure Modules)**: `search.go` (universal `/` search, `n`/`N` jumps, inverse `!pat`, RE2 `<= 256` chars, column predicates `col=val`/`col!=val`/`col~re`), `overlay_secret.go` (ephemeral `OverlaySecretDecode` with `Zero()` wipe on close/blur/switch/60s idle), `remote_exec.go` (Bubble Tea v2 `tea.Exec(tea.ExecCommand, ...)` adapter), `keymap.go` (collision-free S3 keys + `/` and `n`/`N` inside `OverlayHelp`/`OverlayPayload`), `commands.go` (`:helm`, `:scale`, `:restart`, `:delete`, `:cordon`, `:uncordon`, `:drain`, `:trigger`, `:exec`, `:attach`, `:debug`, `:pf`), `views.go` (S3 `SubMode` formatting, truncation subtitle, search highlights, table predicate filter wiring).
    - **Sub-Wave 4A-2 (Parallel Leaf Worker — `kaiscore/cmd/kais-cli`)**: `root.go` (wire `remote.NewManager` `DialHook`/executor/PF; add `logs`, `helm`, `scale`, `restart`, `delete`, `cordon`, `uncordon`, `drain`, `trigger`, `exec`, `debug`, `pf` subcommands; keep `DirectReader` cold-start; verify `bin/kais-cli < 35 MiB`).
    - **Sub-Wave 4B (Sequential Integration — `internal/tui` Sub-Models & `cmd/kais-tui`)**: `internal/tui/{canvas_model,overlay_model,palette_model,kopilot_model,header,stream,dispatcher,model}.go` (non-blocking left-pane Tier-0 browsing during Kopilot streaming, watch-backed core live tables + `Esc` re-arm, contextual `Enter` chains, streaming `-f` logs with 5,000-line / 4 MiB ring, universal `/` + `n`/`N` across canvas/overlays/chat, `OverlaySecretDecode`, `tea.Exec` shell/debug, `PF:N` header badge), and `cmd/kais-tui/{main.go,root.go}` (`UseInformers: true`, `remote.NewManager` wiring & `CloseAll()` teardown).
  - **Wave 5 (`Group 5` — Full Gates, Binary Size Proof, Docs & Independent Verifier)**:
    - Finalize `docs/FEATURE-MAP.md`, `docs/plans/00-ROADMAP.md`, `docs/INDEX.md`; update `evals/` only if needed (preserving SHA-256 dataset lock); run `make verify && make eval && make check-bands && make build-cli && make build`; pass independent read-only verifier audit.

- **Zero-Decision Settled Defaults**:
  1. **Typed `ViewSubMode` extensions (`kaiscore/pkg/engine/types.go`)**: Add 4 constants (`ViewSubModeContainerList = "container-list"`, `ViewSubModeHelmList = "helm-list"`, `ViewSubModeHelmHistory = "helm-history"`, `ViewSubModePortForwardList = "port-forward-list"`), extending `Valid()` to all 27 values.
  2. **Pure-Go engine contracts (`kaiscore/pkg/engine/{contracts.go,snapshot_cache.go,helm.go,remote.go,views.go}`)**:
     - `ListOptions.MaxItems` (`0 -> 5000` default, `20000` hard cap), `ListMeta{Truncated, ItemCount}`, `BoundedListReader`, `WatchChangeNotifier`.
     - `LogOptions.{Follow, Timestamps, AllContainers}`, `LogStreamOptions`, `LogStreamChunk{Pod, Container, Line, Timestamp, EOF, Err}`, `LogStreamReader`.
     - `DeleteOptions`, `DrainOptions`, `DrainResult`, `ClusterMutator{Delete, Create, EvictPod}`, `PDBEvaluator`, `RolloutWatcher`.
     - `LocalSecretEntry{Key, Value []byte, Binary, ByteLength, SHA256Hex}`, `LocalSecretDecode` with `Zero()` calling `clear(e.Value)` and nil'ing `Entries`, plus `LocalSecretDecoder`.
     - `ExecRequest`, `DebugRequest`, `TTYStreams`, `TTYSize`, `TTYSizeQueue`, `RemoteExecutor`, `PortForwardRequest`, `PortForwardInfo`, `PortForwardManager`.
     - `HelmReleaseInfo`, `HelmChartMetadata`, `HelmReleaseMeta`, `DecodeHelmReleaseMetadata(secret ResourceDoc) (*HelmReleaseMeta, bool)` (8 MiB gzip cap, zero `config`/values), `FormatHelmView`, `FormatHelmHistoryView`, `FormatPortForwardsView`, `FormatContainersView`.
     - `SnapshotCacheReader` implements ONLY `ClusterReader` (+ `Underlying()` / `Clear()`), never caching `context.Canceled`/`context.DeadlineExceeded`, mutating/secret `CanI`, `PodLogs`, `DryRunPatch`, or `ApplyPatch`, returning defensive copies to prevent `-race` slice aliasing, and exposing `AsNodeStatsProvider`, `AsNetworkTelemetryProvider`, `AsNetworkFlowProvider`, `AsHubbleProbeProvider`, `AsDiscoveredResourceProvider`, `AsBoundedListReader`, `AsClusterMutator`, `AsPDBEvaluator`, `AsRolloutWatcher`, `AsWatchChangeNotifier`.
  3. **Config schema & fail-closed security (`kaiscore/pkg/config/{config.go,loader.go,schema/kais.v1alpha1.json}`)**:
     - `IsCloudMetadataHost` blocks `169.254.0.0/16`, `fe80::/10`, `fd00:ec2::254`, `0.0.0.0/8`, `::` (`IsUnspecified()`), `metadata.google.internal`, and `metadata.goog`.
     - `remote` schema uses `additionalProperties: false` everywhere, strict regexes for `gcpIAP`, `awsSSM` (`remoteHost` `^[A-Za-z0-9][A-Za-z0-9.:-]{0,252}$`, `profile` no leading `-`), loopback-only `tailscale.socks5Addr`, `socks5.{usernameEnv,passwordEnv}` validated against `IsForbiddenMCPEnvVar` + configured AI/DK secret envs, `os.Lstat` rejecting symlinks/non-regular files on `ssh.{identityFile,knownHostsFile}` & `hubble.{caFile,certFile,keyFile}`, `mode & 0o077 == 0` enforced on `ssh.identityFile` & `hubble.keyFile`, and `--airgapped` rejecting `gcp-iap`, `aws-ssm`, and non-`IsAllowedAirgappedHost` SSH/SOCKS5 hosts.
  4. **Policy & protected-namespace delete guard (`kaiscore/pkg/policy/gate.go`)**:
     - `IsProtectedDeleteTarget(gvr, ns, name)` blocks `v1/secrets`, Namespace objects `v1/namespaces/{default,kube-system,kube-public,kube-node-lease}`, and any object inside `{kube-system,kube-public,kube-node-lease}`; permits normal workloads/pods inside `default` under `propose` + confirmation.
     - `ExecuteTier0Operation` enforces `CheckMutation`, `IsSecretGVR`, `IsProtectedDeleteTarget` (on delete verbs), live `CanI`, executes `fn`, and writes a scrubbed `AuditRecord{Model: "tier0-local", Decision: "applied"}`.
     - `RecordSessionAudit` allowlists `decision ∈ {"session-started", "local-read", "denied"}`, suppresses `detail` completely for `local-read` on Secrets, and `ListUndoable` excludes `"local-read"` & `"session-started"`.
  5. **Boundary isolation & zero circular imports**:
     - `.golangci.yml` `tui_boundary` and `internal/tui/firewall_test.go` deny `github.com/cc4i/kais/kaiscore/pkg/remote`.
     - `kaiscore/pkg/engine/firewall_test.go` extends `k8sUmbrellaDenied` to BOTH `pkg/k8s/` and `pkg/remote/` (non-test), bans `pkg/k8s <-> pkg/remote` cross-imports, and bans `helm.sh/helm/v3`, `cloud.google.com/go/compute`, and `github.com/aws/aws-sdk-go-v2` in `kaiscore/go.mod`.
     - `kaiscore/pkg/remote/manager.go` resolves `*rest.Config` internally from `kubeconfigPath` and exposes pure-Go `DialHook()`, `RemoteExecutor`, and `PortForwardManager` to `cmd/kais-tui` and `kaiscore/cmd/kais-cli`.

---

## 2. File Change Map

| Path | Change Type | Owner Group | Purpose / Description |
| :--- | :--- | :--- | :--- |
| `kaiscore/pkg/engine/types.go` | Modify | Wave 1 | Add 4 S3 `ViewSubMode` constants (`ContainerList`, `HelmList`, `HelmHistory`, `PortForwardList`) |
| `kaiscore/pkg/engine/contracts.go` | Modify | Wave 1 | Add `ListOptions.MaxItems`, `ListMeta`, `BoundedListReader`, `WatchChangeNotifier`, `LogOptions` streaming flags, `LogStreamOptions`, `LogStreamChunk`, `LogStreamReader`, `DeleteOptions`, `DrainOptions`, `DrainResult`, `ClusterMutator`, `PDBEvaluator`, `RolloutWatcher` |
| `kaiscore/pkg/engine/views.go` | Modify | Wave 1 | Add `ContainerRowInfo` and `FormatContainersView` |
| `kaiscore/pkg/engine/snapshot_cache.go` | Create | Wave 1 | Ephemeral singleflight `SnapshotCacheReader` (`Underlying`, `Clear`, defensive copy) + `As*Provider` unwrappers |
| `kaiscore/pkg/engine/helm.go` | Create | Wave 1 | Pure-stdlib `DecodeHelmReleaseMetadata` (8 MiB gzip cap, zero `config`/values) + `FormatHelmView` / `FormatHelmHistoryView` |
| `kaiscore/pkg/engine/remote.go` | Create | Wave 1 | `LocalSecretEntry{Value []byte}` / `LocalSecretDecode.Zero()`, `LocalSecretDecoder`, `ExecRequest`, `DebugRequest`, `TTYStreams`, `RemoteExecutor`, `PortForwardRequest`, `PortForwardInfo`, `PortForwardManager`, `FormatPortForwardsView` |
| `kaiscore/pkg/engine/firewall_test.go` | Modify | Wave 1 | Extend `k8sUmbrellaDenied` to `pkg/remote/`, ban `pkg/k8s <-> pkg/remote`, ban `helm.sh/helm/v3` & cloud SDKs in `kaiscore/go.mod` |
| `kaiscore/pkg/engine/snapshot_cache_test.go` | Create | Wave 1 | Behavioral & `-race` tests for singleflight dedup, stub non-satisfaction, mutating/secret `CanI` bypass, partial RBAC error isolation |
| `kaiscore/pkg/engine/helm_test.go` | Create | Wave 1 | Tests for double/single base64 + gzip Helm decoding, zero `config` leakage, corrupt payload safety, `:helm` & history views |
| `kaiscore/pkg/engine/remote_test.go` | Create | Wave 1 | Tests for `LocalSecretDecode.Zero()` (`clear(e.Value)`), `FormatPortForwardsView`, `FormatContainersView`, new `ViewSubMode` validation |
| `kaiscore/pkg/config/config.go` | Modify | Wave 1 | Extend `IsCloudMetadataHost` (`0.0.0.0/8`, `::`); add `RemoteConfig`, `HubbleRemoteConfig`, `RemoteContextConfig`, transport configs |
| `kaiscore/pkg/config/schema/kais.v1alpha1.json` | Modify | Wave 1 | Add strict `remote` JSON Schema (`additionalProperties: false`, strict patterns, loopback `tailscale.socks5Addr`) |
| `kaiscore/pkg/config/loader.go` | Modify | Wave 1 | Decode & semantically validate `remote` (`ssh`, `socks5`, `gcpIAP`, `awsSSM`, `tailscale`, `hubble`), `os.Lstat` symlink/`0600` checks, `--airgapped` enforcement |
| `kaiscore/pkg/config/remote_config_test.go` | Create | Wave 1 | CO-3 Red->Green tests: `0.0.0.0/8` & `::` IMDS block, `awsSSM.remoteHost`/`profile`, `tailscale.socks5Addr`, `ssh`/`socks5` parsing, symlink & `0600` key checks, `--airgapped` |
| `kaiscore/pkg/policy/gate.go` | Modify | Wave 1 | Add `IsProtectedDeleteTarget`, `ExecuteTier0Operation`, `RecordSessionAudit`; exclude `"local-read"` & `"session-started"` from `ListUndoable` |
| `kaiscore/pkg/policy/tier0_ops_test.go` | Create | Wave 1 | CO-5 Red->Green tests: `observe`/`--readonly` block, protected NS vs `default` pod delete, live `CanI`, scrubbed session audit, `ListUndoable` exclusion |
| `.golangci.yml` | Modify | Wave 1 | Add `github.com/cc4i/kais/kaiscore/pkg/remote` to `tui_boundary` deny list |
| `internal/tui/firewall_test.go` | Modify | Wave 1 | Add `github.com/cc4i/kais/kaiscore/pkg/remote` to `tuiDenied` + negative fixture |
| `kaiscore/pkg/k8s/informer.go` | Modify | Wave 2A | Skip non-watchable GVRs & `v1/secrets`; cluster-scoped vs 8-NS LRU pool; `MaxItems: 10000` initial-list cap + abort/fallback; strip `last-applied-configuration`; `WatchChangeNotifier` |
| `kaiscore/pkg/k8s/direct.go` | Modify | Wave 2A | `ListBounded` (5,000 default / 20,000 cap); bypass `canICache` for `v1/secrets` (CO-4); timeout-free streaming `PodLogs` `-f`; `ClusterMutator`, `PDBEvaluator`, `RolloutWatcher` |
| `kaiscore/pkg/k8s/context.go` | Modify | Wave 2A | `KubeContextOptions` (`UseInformers`, `DialHook`, `PortForwardManager`, `HubbleConfig`) & `NewKubeContextManagerWithOptions` |
| `kaiscore/pkg/k8s/discovery.go` | Modify | Wave 2A | Propagate caller `ctx`; track list/watch verbs per GVR (`SupportsWatch`); leave `loaded=false` on 0-resource startup failure |
| `kaiscore/pkg/k8s/client.go` | Modify | Wave 2A | `apidiscovery.k8s.io/v2` / `v2beta1` 2-request discovery via stdlib JSON + 8-worker bounded legacy fallback; install `DialHook`; streaming HTTP client without timeout |
| `kaiscore/pkg/k8s/hubble_flows.go` | Modify | Wave 2A | TLS/mTLS (`MinVersion: TLS 1.2`, PEM files or `CanI`-gated in-memory Secret) + lazy auto-PF via `engine.PortForwardManager` |
| `kaiscore/pkg/k8s/scale_s3_test.go` | Create | Wave 2A | CO-4 & CO-6 tests: `InformerReader` `10,000` cap + abort/fallback, `v1/secrets` non-cached `CanI` & informer bypass, `ListBounded`, `apidiscovery/v2` + 8-worker fallback, Hubble TLS/mTLS & auto-PF, 200-node/5,000-pod RSS bound |
| `kaiscore/pkg/remote/transport.go` | Create | Wave 2B | Guarded `DialContext` validating resolved IPs against `IsCloudMetadataHost` & `--airgapped` and dialing pinned validated IP directly (CO-3) |
| `kaiscore/pkg/remote/ssh.go` | Create | Wave 2B | Pooled multi-hop SSH `ProxyJump`, mandatory `known_hosts` verification, `SSH_AUTH_SOCK`/key auth, dead-pipe redial |
| `kaiscore/pkg/remote/socks5.go` | Create | Wave 2B | Pure-Go `golang.org/x/net/proxy` SOCKS5 dialer with env-var credentials & guarded dial |
| `kaiscore/pkg/remote/cloud_tunnel.go` | Create | Wave 2B | Zero-SDK `gcp-iap` & `aws-ssm` `exec.CommandContext` adapters (strict regex args, stripped AI secrets env, process-group kill) + loopback `tailscale` |
| `kaiscore/pkg/remote/exec.go` | Create | Wave 2B | Native in-process `remotecommand.NewFallbackExecutor` (`SPDYOverWebSocket` + SPDY) for `exec`/`attach` |
| `kaiscore/pkg/remote/debug.go` | Create | Wave 2B | `v1.EphemeralContainer` PATCH (`restricted`/`general`/`netadmin`), 30s readiness wait, fast-fail `ImagePullBackOff` |
| `kaiscore/pkg/remote/portforward.go` | Create | Wave 2B | Supervised `127.0.0.1` auto-reconnecting port-forward manager with Service EndpointSlices re-resolution & backoff |
| `kaiscore/pkg/remote/resize_unix.go` | Create | Wave 2B | Unix `SIGWINCH` terminal resize queue (`//go:build unix`) |
| `kaiscore/pkg/remote/resize_other.go` | Create | Wave 2B | Non-Unix fallback resize queue (`//go:build !unix`) |
| `kaiscore/pkg/remote/manager.go` | Create | Wave 2B | Context-aware `*rest.Config` builder exposing pure-Go `DialHook()`, `RemoteExecutor`, `PortForwardManager`, and `CloseContext`/`CloseAll` |
| `kaiscore/pkg/remote/remote_test.go` | Create | Wave 2B | Tests for DNS-rebinding IP pin (CO-3), SSRF/airgap blocks, SSH `ProxyJump`/`known_hosts`, SOCKS5, IAP/SSM env & flag injection, WebSocket->SPDY fallback, ephemeral debug, loopback PF & eviction reconnect |
| `kaiscore/pkg/health/runner.go` | Modify | Wave 2C | Ephemeral `SnapshotCacheReader` single-run wrap; add `RunWithGraph` / `RunAnalyzersWithGraph` |
| `kaiscore/pkg/health/analyzers_cluster.go` | Modify | Wave 2C | Reuse shared `engine.DecodeHelmReleaseMetadata` |
| `kaiscore/pkg/health/analyzers_dpv2.go` | Modify | Wave 2C | Unwrap via `engine.AsHubbleProbeProvider` & `engine.AsNetworkTelemetryProvider` |
| `kaiscore/pkg/health/correlator.go` | Modify | Wave 2C | Collapse `CronJob -> Job -> Pod` findings under owning `CronJob` (or standalone `Job`) |
| `kaiscore/pkg/graph/builder.go` | Modify | Wave 2C | Add `CronJob -> Job -> Pod` (`owns`/`manages`) edges; unwrap via `engine.AsNetworkFlowProvider` |
| `kaiscore/pkg/signals/collector.go` | Modify | Wave 2C | Unwrap via `engine.AsNodeStatsProvider` & `engine.AsNetworkTelemetryProvider` |
| `kaiscore/pkg/health/snapshot_s3_test.go` | Create | Wave 2C | Call-counter tests (`List(pods)` 6->1, `secrets` 4->1, `nodes` 3->1, `eps` 3->1), stub capability preservation, `CronJob -> Job -> Pod` collapse |
| `kaiscore/pkg/graph/cronjob_s3_test.go` | Create | Wave 2C | `CronJob -> Job -> Pod` edges & partial 403 RBAC isolation under `SnapshotCacheReader` |
| `kaiscore/pkg/orchestrator/orchestrator.go` | Modify | Wave 3 | `pendingTier0` store checked before `ConfirmationAgent` (CO-2), staleness invalidation in `syncContext`/`handlePolicyCommand`/`InvalidatePending*`, optional `RemoteExecutor`/`PortForwardManager` deps |
| `kaiscore/pkg/orchestrator/router_tier0.go` | Modify | Wave 3 | Route `:helm`, `:pf`, `:scale`, `:restart`, `:delete`, `:cordon`, `:uncordon`, `:drain`, `:trigger`, `:exec`, `:attach`, `:debug`, `:logs -f/--timestamps/--all-containers` |
| `kaiscore/pkg/orchestrator/tier0_verbs.go` | Modify | Wave 3 | `ListBounded` truncation subtitles; `--timestamps` / `--all-containers` / multi-pod snapshot logs |
| `kaiscore/pkg/orchestrator/dash.go` | Modify | Wave 3 | `:dash net` single-graph `RunAnalyzersWithGraph` + `SnapshotCacheReader` + `engine.As*Provider` unwrapping |
| `kaiscore/pkg/orchestrator/views_state.go` | Modify | Wave 3 | Unwrap `engine.AsNetworkFlowProvider`; track `Truncated` metadata |
| `kaiscore/pkg/orchestrator/tier0_ops.go` | Create | Wave 3 | Tier-0 mutation previews (`DryRunAll` + `EvaluatePDBBlockers`) & confirm execution (`scale`, `restart`, `delete`, `cordon`, `uncordon`, `drain`, `trigger`) |
| `kaiscore/pkg/orchestrator/drill.go` | Create | Wave 3 | Contextual drill-down resolver (`Deploy/STS/DS/RS/Job->Pods`, `CJ->Jobs`, `Pod->Containers`, `Node->Pods`, `Svc/Ing/Gtw/Route->Pods`, `CRD->Instances`, `Event->InvolvedObject`, `:helm->History`) |
| `kaiscore/pkg/orchestrator/logs_stream.go` | Create | Wave 3 | `StreamLogs` multi-pod fan-in (`<= 8` pods, unhealthy-first, `[pod/container] ` prefixes, scrubbed via `redact.Scrubber`) |
| `kaiscore/pkg/orchestrator/helm.go` | Create | Wave 3 | `:helm` release list & revision history (`FieldSelector: type=helm.sh/release.v1`), `:pf` list/start/stop, isolated `DecodeSecretLocal` (CO-4), remote exec/debug authorization |
| `kaiscore/pkg/orchestrator/s3_ops_test.go` | Create | Wave 3 | CO-2 & CO-4 tests: Tier-0 confirm with `DeepAgent == nil`, stale context/policy invalidation, canary `DecodeSecretLocal` isolation, `:dash net` single-graph, multi-pod `-f` fan-in & scrubbing, `:helm`, drill-downs |
| `internal/tui/search.go` | Create | Wave 4A-1 | Universal `/` search parser (`!pat`, `/re/`/`~re` `<= 256` chars, `col=val`/`col!=val`/`col~re`), line match index, `n`/`N` jump, SGR-safe highlight |
| `internal/tui/overlay_secret.go` | Create | Wave 4A-1 | Ephemeral `OverlaySecretDecode` rendering mutable `[]byte` entries + `Zero()` wipe on close/blur/switch/60s idle |
| `internal/tui/remote_exec.go` | Create | Wave 4A-1 | Bubble Tea v2 `tea.Exec(tea.ExecCommand, ...)` adapter invoking pure-Go `engine.RemoteExecutor` |
| `internal/tui/keymap.go` | Modify | Wave 4A-1 | Collision-free S3 actions (`S`, `B`, `F`, `R`, `D`, `C`, `U`, `T`, `x`, `f`, `n`, `N`); route `/` & `n`/`N` in `OverlayHelp`/`OverlayPayload` (CO-6) |
| `internal/tui/commands.go` | Modify | Wave 4A-1 | Register `:helm`, `:pf`, `:scale`, `:restart`, `:delete`, `:cordon`, `:uncordon`, `:drain`, `:trigger`, `:exec`, `:attach`, `:debug` + Stage-2 flags |
| `internal/tui/views.go` | Modify | Wave 4A-1 | S3 `SubMode` handling, search match highlight & predicate filtering via `search.go`, truncation subtitle badge |
| `internal/tui/{search,overlay_secret,remote_exec}_test.go` | Create | Wave 4A-1 | CO-6 & leaf tests: table predicates, inverse, RE2 cap/error, `n`/`N` in `OverlayHelp`/`OverlayPayload`, `OverlaySecretDecode` canary wipe, `tea.Exec` adapter |
| `kaiscore/cmd/kais-cli/{main,root,format}.go` | Modify | Wave 4A-2 | Wire `remote.NewManager` (`DialHook`, executor, PF); add `logs`, `helm`, `scale`, `restart`, `delete`, `cordon`, `uncordon`, `drain`, `trigger`, `exec`, `debug`, `pf` subcommands |
| `kaiscore/cmd/kais-cli/s3_cli_test.go` | Create | Wave 4A-2 | Offline/mock tests for new `kais-cli` S3 subcommands, `observe`/`--readonly` fail-closed, `--yes`/`--force`, `-f` log scrubbing |
| `internal/tui/dispatcher.go` | Modify | Wave 4B | Optional capability interfaces / hooks for `StreamLogs`, `DecodeSecretLocal`, `WatchChangeNotifier`, `RemoteExecutor`, `PortForwardManager` |
| `internal/tui/stream.go` | Modify | Wave 4B | Async `logChunkMsg`, `watchNotifyMsg` (`500ms` debounce), `secretIdleTickMsg` (60s), `remoteExecDoneMsg` |
| `internal/tui/header.go` | Modify | Wave 4B | Render `PF:N` badge when active port-forwards > 0; live badge for core resource tables |
| `internal/tui/canvas_model.go` | Modify | Wave 4B | Live auto-refresh across core resource tables (`Esc` re-arm!), contextual `Enter` chains (`Pod->Containers`, `:topo`, `:helm`, etc.), streaming log ring (5,000 lines / 4 MiB), `n`/`N` jumps |
| `internal/tui/overlay_model.go` | Modify | Wave 4B | Integrate `OverlaySecretDecode` (with `Zero()` on close/blur/switch) and in-overlay `/` search + `n`/`N` (`Esc` clears search before closing overlay) |
| `internal/tui/palette_model.go` | Modify | Wave 4B | Universal `/` filter/search mode across canvas, overlays, and Kopilot transcript |
| `internal/tui/kopilot_model.go` | Modify | Wave 4B | Support `/` search & `n`/`N` in Kopilot transcript; preserve left-pane view on narrative-only completion |
| `internal/tui/model.go` | Modify | Wave 4B | Non-blocking left-pane read-only Tier-0 browsing while `aiStreaming=true` (blocking state-mutating commands), wire S3 hotkeys, `tea.Exec`, `OverlaySecretDecode` 60s idle & blur wipe, watch-backed refresh |
| `internal/tui/s3_tui_test.go` | Create | Wave 4B | End-to-end TUI tests: non-blocking browsing during AI stream, live core tables + `Esc` re-arm, contextual `Enter` chain, `OverlaySecretDecode` canary wipe, `OverlayHelp`/`OverlayPayload` `/`+`n`/`N` (CO-6), `S`/`B`/`F` gating |
| `cmd/kais-tui/main.go` | Modify | Wave 4B | Propagate `remote.NewManager` teardown on clean exit |
| `cmd/kais-tui/root.go` | Modify | Wave 4B | Enable `UseInformers: true`, wire `remote.NewManager` (`DialHook`, executor, PF) & `CloseAll()` cleanup |
| `docs/FEATURE-MAP.md` | Modify | Pre-Flight & Wave 5 | Seed Milestone `018 (S3 / P1)` preserving reachable SHA `0a1c43d` on line 3; finalize after Wave 4B |
| `docs/plans/00-ROADMAP.md` | Modify | Pre-Flight & Wave 5 | Track Milestone `018 (S3 / P1)` `IN_CONSTRUCTION` -> `COMPLETED`; mark Milestone `006` absorbed by `018` |
| `docs/INDEX.md` | Modify | Pre-Flight & Wave 5 | Regenerate via `make docs-index` |

*Deleted files*: None (`0` files deleted).

---

## 3. Micro-Stepped Execution Groups

### Pre-Flight Promotion (Before Wave 1 Go Code Edits)
- [x] **Step 0**: Author this Plan S3 at `status: in-progress`, add Milestone `018` (`IN_CONSTRUCTION`, noting Milestone `006` absorbed) to `docs/plans/00-ROADMAP.md`, seed Milestone `018` in `docs/FEATURE-MAP.md` (preserving reachable commit SHA `0a1c43d` on line 3), and verify `make docs-index && make audit` exits `0`.

### Execution Group 1 (Wave 1): Pure-Domain Foundation, Config Schema, Policy & Firewalls — Sequential (`@s3-architect`)
- [x] **Step 1.1 (Red — `kaiscore/pkg/engine`)**:
  - Write failing tests in `snapshot_cache_test.go`, `helm_test.go`, `remote_test.go`, and extend `firewall_test.go` (checking `k8sUmbrellaDenied` on `pkg/remote/`, banning `pkg/k8s <-> pkg/remote` cross-imports, and banning `helm.sh/helm/v3` & cloud SDKs in `kaiscore/go.mod`).
- [x] **Step 1.2 (Green — `kaiscore/pkg/engine`)**:
  - Implement `ViewSubMode` extensions (`types.go`), additive interfaces (`contracts.go`), `FormatContainersView` (`views.go`), `snapshot_cache.go`, `helm.go`, `remote.go`, and updated `firewall_test.go`.
- [x] **Step 1.3 (Red -> Green — `kaiscore/pkg/config`)**:
  - Write failing CO-3 tests in `remote_config_test.go` covering `IsCloudMetadataHost` (`0.0.0.0/8`, `::`), `remote` JSON Schema rejection of unknown fields/inline secrets, `awsSSM.{remoteHost,profile}` SSRF/injection guards, loopback-only `tailscale.socks5Addr`, `ssh`/`socks5` parsing & forbidden env vars, `os.Lstat` symlink/`0600` private-key checks, and `--airgapped` violations.
  - Implement `config.go`, `schema/kais.v1alpha1.json`, and `loader.go` until green.
- [x] **Step 1.4 (Red -> Green — `kaiscore/pkg/policy` & Root TUI Firewall)**:
  - Write failing CO-5 tests in `tier0_ops_test.go` covering `observe`/`--readonly` denial, `v1/secrets` & protected-NS (`v1/namespaces/{default,kube-system,kube-public,kube-node-lease}` + any object inside system NS) denial, `default` pod delete allowed under `propose`, `RecordSessionAudit` redaction, and `ListUndoable` excluding `"local-read"` & `"session-started"`.
  - Implement `gate.go`, update `.golangci.yml` (`tui_boundary`) and `internal/tui/firewall_test.go` to block `kaiscore/pkg/remote`.
- [x] **Step 1.5 (Verify Wave 1)**:
  - Run `gofmt -s -w`, `(cd kaiscore && GOWORK=off go test -race -count=1 ./pkg/engine/... ./pkg/config/... ./pkg/policy/...)`, and `go test -race -count=1 ./internal/tui -run TestRoot`.

### Execution Group 2 (Wave 2): Disjoint Backend Packages — 3 Parallel Workers

#### Worker 2A: Scale Data Plane & Hubble TLS/Auto-PF (`kaiscore/pkg/k8s`)
- [x] **Step 2A.1 (Red)**: Write failing tests in `kaiscore/pkg/k8s/scale_s3_test.go` covering CO-4 (`DirectReader.CanI` bypasses `canICache` for `v1/secrets`), CO-6 (`InformerReader` `MaxItems: 10000` initial-list cap aborts promotion and falls back to `ListBounded`), non-watchable GVR skip, `v1/secrets` informer bypass, cluster-scoped vs 8-NS LRU pool, `last-applied-configuration` stripping, `WatchChangeNotifier`, `ListBounded` (5,000 / 20,000), `apidiscovery.k8s.io/v2` 2-request discovery + 8-worker legacy fallback + retry on 0-resource startup failure, streaming timeout-free `PodLogs` `-f`, `ClusterMutator`, `PDBEvaluator`, `RolloutWatcher`, Hubble TLS/mTLS (`MinVersion: TLS 1.2`, in-memory `CanI`-gated certs) & lazy auto-PF, and 200-node / 5,000-pod RSS bound (`<= 250 MiB`).
- [x] **Step 2A.2 (Green)**: Implement `informer.go`, `direct.go`, `context.go`, `discovery.go`, `client.go`, `hubble_flows.go`.
- [x] **Step 2A.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -count=1 ./pkg/k8s/...)`.

#### Worker 2B: Phase 5 Private Remote Transports, Native Exec/Debug & Auto-PF (`kaiscore/pkg/remote`)
- [x] **Step 2B.1 (Red)**: Write failing tests in `kaiscore/pkg/remote/remote_test.go` covering CO-3 (dial-time IP validation & pinned-IP dial blocking DNS rebinding, `169.254.169.254`, `0.0.0.0`, `::`, `fd00:ec2::254`, `--airgapped`), pooled SSH `ProxyJump` + mandatory `known_hosts` + dead-pipe redial, SOCKS5 env-var auth, zero-SDK `gcp-iap`/`aws-ssm` `exec.CommandContext` (minimal env, no AI API keys, process-group kill) + loopback `tailscale`, `remotecommand` `SPDYOverWebSocket` with SPDY fallback, `v1.EphemeralContainer` profiles + `ImagePullBackOff` fast-fail, and loopback `127.0.0.1` auto-reconnecting PF with Service EndpointSlices re-resolution.
- [x] **Step 2B.2 (Green)**: Implement `transport.go`, `ssh.go`, `socks5.go`, `cloud_tunnel.go`, `exec.go`, `debug.go`, `portforward.go`, `resize_unix.go`, `resize_other.go`, `manager.go`.
- [x] **Step 2B.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -count=1 ./pkg/remote/...)`.

#### Worker 2C: Shared Snapshot Cache & `CronJob -> Job -> Pod` Topology (`kaiscore/pkg/{health,graph,signals}`)
- [x] **Step 2C.1 (Red)**: Write failing tests in `health/snapshot_s3_test.go` and `graph/cronjob_s3_test.go` verifying `List(pods)` `6 -> 1`, `List(secrets)` `4 -> 1`, `List(nodes)` `3 -> 1`, `List(endpointslices)` `3 -> 1`, stub `NodeStatsProvider`/`NetworkTelemetryProvider` non-satisfaction preserved, `CronJob -> Job -> Pod` edges (`owns`/`manages`), incident collapse under `CronJob` (and standalone `Job`), and partial 403 RBAC isolation.
- [x] **Step 2C.2 (Green)**: Implement `health/{runner.go,analyzers_cluster.go,analyzers_dpv2.go,correlator.go}`, `graph/builder.go`, and `signals/collector.go`.
- [x] **Step 2C.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -count=1 ./pkg/health/... ./pkg/graph/... ./pkg/signals/...)`.

### Execution Group 3 (Wave 3): Orchestrator Tier-0 Ops, Drill-Downs, Streaming Logs, `:helm` & Secret Isolation (`kaiscore/pkg/orchestrator`) — Sequential
- [x] **Step 3.1 (Red)**: Write failing tests in `kaiscore/pkg/orchestrator/s3_ops_test.go` covering CO-2 (Tier-0 `ActionConfirm` with `DeepAgent == nil`, single-use consumption, staleness invalidation on context/policy change), CO-4 (canary `DecodeSecretLocal` zero leakage into `WorkspaceState`/`ViewSpec`/`tableSnapshots`/`EnrichView`/`audit.jsonl`), `:dash net` single-graph reuse (`graph.Builder.Build` called once, `NetworkSignals` called `<= 1`), multi-pod `-f` fan-in (`<= 8` cap, unhealthy-first, secret scrubbing), `:helm` & history (corrupt secret skipped, zero `config`), contextual drill-downs, `:pf` list/stop, and `:scale`/`:restart`/`:delete`/`:cordon`/`:uncordon`/`:drain`/`:trigger`/`:exec`/`:debug` policy enforcement.
- [x] **Step 3.2 (Green)**: Implement `orchestrator.go`, `router_tier0.go`, `tier0_verbs.go`, `dash.go`, `views_state.go`, `tier0_ops.go`, `drill.go`, `logs_stream.go`, `helm.go`.
- [x] **Step 3.3 (Verify)**: Run `(cd kaiscore && GOWORK=off go test -race -count=1 ./pkg/orchestrator/...)`.

### Execution Group 4 (Wave 4): TUI Sub-Models, Entrypoints & CLI Subcommands

#### Sub-Wave 4A (2 Disjoint Parallel Workers)
- [x] **Step 4A-1 (Worker 4A-1 — `internal/tui` Pure Leaf Modules)**:
  - Red -> Green -> Verify `search.go`, `overlay_secret.go`, `remote_exec.go`, `keymap.go`, `commands.go`, `views.go`, and `{search,overlay_secret,remote_exec}_test.go` (including CO-6: routing `/` + `n`/`N` in `OverlayHelp`/`OverlayPayload`, `Esc` clearing search before closing overlay; table predicates/inverse/RE2 `<= 256`; `OverlaySecretDecode` canary wipe).
- [x] **Step 4A-2 (Worker 4A-2 — `kaiscore/cmd/kais-cli`)**:
  - Red -> Green -> Verify `kaiscore/cmd/kais-cli/{main,root,format}.go` and `s3_cli_test.go` (wire `remote.NewManager` `DialHook`/executor/PF; add `logs`, `helm`, `scale`, `restart`, `delete`, `cordon`, `uncordon`, `drain`, `trigger`, `exec`, `debug`, `pf`; verify `make build-cli` stays `< 35 MiB`).

#### Sub-Wave 4B (Sequential Integration — `internal/tui` Sub-Models & `cmd/kais-tui`)
- [x] **Step 4B.1 (Red)**: Write failing tests in `internal/tui/s3_tui_test.go` covering non-blocking left-pane browsing while `aiStreaming=true` (blocking state-mutating commands), live core resource tables with watch notifications & `Esc` live-tick re-arm, contextual `Enter` chain (`Deploy -> Pods -> Containers -> Logs`, `:topo`, `:helm`), streaming `-f` logs ring cap (`5,000` lines / `4 MiB`), `OverlaySecretDecode` close/blur/switch/60s-idle `Zero()` wipe, `OverlayHelp`/`OverlayPayload` `/` + `n`/`N` (CO-6), `S`/`B`/`F` gating + `tea.Exec` adapter, and `PF:N` header badge.
- [x] **Step 4B.2 (Green)**: Implement `internal/tui/{dispatcher,stream,header,canvas_model,overlay_model,palette_model,kopilot_model,model}.go` and `cmd/kais-tui/{main,root}.go` (`UseInformers: true`, `remote.NewManager` wiring & teardown).
- [x] **Step 4B.3 (Verify)**: Run `go test -race -count=1 ./internal/tui/... ./cmd/kais-tui/...`.

### Execution Group 5 (Wave 5): Docs Finalization, Full Gate Proof & Independent Verifier
- [x] **Step 5.1**: Finalize `docs/FEATURE-MAP.md`, update Milestone `018` in `docs/plans/00-ROADMAP.md`, regenerate `docs/INDEX.md` via `make docs-index`.
- [x] **Step 5.2**: Run full verification & binary budget gates:
  - `make verify`
  - `make eval`
  - `make check-bands`
  - `make build-cli && make build` (confirm `bin/kais-cli` `CGO_ENABLED=0` and `< 35 MiB`)
  - `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main`
- [x] **Step 5.3**: Pass independent read-only verifier audit (`.agents/agents/verifier.md`) with `0 Blocker` / `0 Important` and all §6 Carry-Over tests passing.

---

## 4. Risk Matrix & Mitigations

| Risk | Severity | Mitigation Strategy |
| :--- | :--- | :--- |
| **`bin/kais-cli` exceeds `35 MiB` static budget** | High | Enforce `k8sUmbrellaDenied` across `pkg/k8s/` + `pkg/remote/`, ban `helm.sh/helm/v3` & cloud SDKs in `firewall_test.go`, use stdlib JSON for `apidiscovery/v2` and Helm secrets, and gate Wave 4A-2/5 on `make build-cli` (`CLI_MAX_MB=35`). |
| **Circular import (`pkg/k8s <-> pkg/remote`) or `k8s.io/*` leak into `cmd/` / `internal/tui`** | High | Keep `pkg/k8s` and `pkg/remote` mutually independent (communicating strictly via `pkg/engine` interfaces + `DialHook` func), let `pkg/remote/manager.go` resolve `*rest.Config` internally, and enforce via `.golangci.yml` + `firewall_test.go`. |
| **Tier-0 mutation confirmation broken when `DeepAgent == nil`** | High | Store single-use `pendingTier0` on `Orchestrator` checked **before** `ConfirmationAgent` in `handleConfirm`, pinning `(ID, ContextName, ContextEpoch, ResourceVersion, HasPDBBlocker)` (`CO-2`). |
| **SSRF / DNS rebinding / metadata theft via private transports** | High | Block `0.0.0.0/8`, `::`, `169.254.0.0/16`, `fe80::/10`, `fd00:ec2::254`, `metadata.google.internal`, `metadata.goog`; dial pinned validated IP directly; enforce strict regexes, `os.Lstat` symlink/`0600` key checks, and `--airgapped` (`CO-3`). |
| **Decoded Secret leakage into RAM, LLM, session, or audit** | High | Bypass `canICache` for `v1/secrets`, exclude `v1/secrets` from `InformerReader`, route `x` exclusively via `DecodeSecretLocal` -> `OverlaySecretDecode`, wipe mutable `[]byte` via `clear(e.Value)` (`CO-4`), and zero out audit detail on `local-read`. |
| **OOM on large cluster informer initial list** | High | Cap `InformerReader` `ListWatch.ListWithContextFunc` at `MaxItems: 10000`, strip `managedFields` + `last-applied-configuration` per page, abort informer promotion on truncation (`CO-6`), and verify 200-node / 5,000-pod RSS `<= 250 MiB`. |
| **Breaking S2 pure `View()` or `-race` safety during concurrent left-pane browsing** | High | Keep `View()` strictly read-only with Update-managed caches, guard `Orchestrator` `pendingTier0` & `SnapshotCacheReader` with locks + defensive copies, and run full `-race` suites across all waves. |

---

## 5. Proof of Correctness & Harness

- [x] **Command**: `make verify` exits code `0` (docs chain, `INDEX.md`, directives, feature map, `gofmt`, `go vet`, `golangci-lint` 5-rule `depguard`, `go test -race ./...`, zero `TODO:`/`FIXME:`).
- [x] **Command**: `make eval` exits code `0` (all eval checks + SHA-256 dataset lock + planted-mutant grader checks).
- [x] **Command**: `make check-bands` exits code `0`.
- [x] **Command**: `make build-cli && make build` exits code `0` with `bin/kais-cli` `CGO_ENABLED=0` and `< 35 MiB` (`35,932,546` bytes / `34.27 MiB`).
- [x] **Command**: `python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` exits code `0`.
- [x] **Zero Anti-Shortcuts**: Zero `TODO:`, `FIXME:`, skipped tests, or weakened assertions.

---

## 6. Validation Carry-Over (Confirmed Findings from Spec S3 Review #23 -> Named Tests)

Per `docs/REVIEW.md` Pre-Implementation Validation Gate, every confirmed finding from `@spec-validator` Round 1 (`#23`, resolved and approved in Round 2 `#27`) maps to a named behavioral test that must pass before `status: shipped`.

| Finding ID | Review Round | Step | Test Name | Status |
| :--- | :--- | :--- | :--- | :--- |
| `CO-1` (Docs chain / forward plan reference hygiene) | R1 (#23 #1) | Step 0 & Step 5.2 | `make audit && python3 .sdlc/scripts/check_docs_chain.py --require-plan-for-code --base main` | [x] |
| `CO-2` (Tier-0 `ActionConfirm` with `DeepAgent == nil` + single-use & context/policy staleness invalidation) | R1 (#23 #2) | Step 3.1 | `TestOrchestratorTier0ConfirmWorksWithoutDeepAgentAndInvalidatesStale` | [x] |
| `CO-3` (`IsCloudMetadataHost` `0.0.0.0/8` & `::`, DNS-rebinding pinned IP dial, `awsSSM.remoteHost`/`profile`, loopback `tailscale.socks5Addr`, `os.Lstat` symlink & `0600` key checks) | R1 (#23 #3) | Step 1.3 & Step 2B.1 | `TestRemoteConfigSSRFMetadataSymlinkPermsAndAirgapValidation` & `TestRemoteDialerPinsValidatedIPAgainstDNSRebinding` | [x] |
| `CO-4` (`DirectReader.CanI` bypasses `canICache` for `v1/secrets` + `LocalSecretEntry.Value []byte` wiped via `clear(e.Value)`) | R1 (#23 #4) | Step 1.1, Step 2A.1 & Step 3.1 | `TestLocalSecretDecodeZeroWipesMutableBytes`, `TestDirectReaderCanIBypassesCacheForSecrets`, `TestOrchestratorDecodeSecretLocalCanaryIsolation` | [x] |
| `CO-5` (Protected-namespace delete guard blocks `v1/namespaces/{default,kube-system,kube-public,kube-node-lease}` & objects in system NS, permits workload/pod delete in `default`) | R1 (#23 #5) | Step 1.4 | `TestPolicyGateProtectedNamespaceDeleteGuard` | [x] |
| `CO-6` (`InformerReader` `10,000`-object initial-list cap + abort/fallback & `OverlayHelp`/`OverlayPayload` `/` + `n`/`N` keymap routing) | R1 (#23 #6) | Step 2A.1 & Step 4A-1 | `TestInformerReaderInitialListCapAbortsAndFallsBack`, `TestOverlayHelpAndPayloadSearchKeyRoutingAndEscPrecedence` | [x] |
