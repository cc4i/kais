---
name: network-policy-blackhole
description: Diagnose Service zero-endpoint blackholes, dangling Ingress backends, NetworkPolicy/FQDNNetworkPolicy traps, and GKE Dataplane V2 eBPF/Hubble packet drops.
---

# NetworkPolicy & Dataplane V2 Blackhole Runbook

1. Inspect live kernel eBPF telemetry via `get_dataplane_signals` (`POLICY_DENIED` drops, `CT_MAP_FULL`, TCP `RST` spikes, `anetd` health). If GKE Autopilot RBAC denies `kube-system` `pods/proxy`, pivot to configured GMP `MCPPresetPrometheus` (`mcp_*`) PromQL tools.
2. Inspect live Hubble flow verdicts via `get_network_flows` (pass `verdict="DROPPED"` to isolate blocked source/destination/L7 metadata, or use configured `MCPPresetHubble` read-only tools such as `get_network_flows` / `list_dropped_flows`).
3. Trace `Ingress -> Service -> EndpointSlice -> Pod` and `FQDNNetworkPolicy -> Pod <-[datapath-on]- anetd` via `get_blast_radius`.
4. Audit `NetworkPolicy` and `FQDNNetworkPolicy` objects for zero-pod selectors, empty `ingress: []` / `egress: []` default-deny traps, and missing UDP/TCP port 53 CoreDNS egress allowance; verify `anetd` and `NetworkLogging` readiness via `get_cluster_health`.
5. Identify Services with `ZeroEndpoints=true` and check Pod readiness probe failures driving EndpointSlice removal.
6. Preview any policy remediation strictly through `propose_resource_patch` (`DryRunAll`) before requesting explicit human confirmation via `apply_resource_patch`.
