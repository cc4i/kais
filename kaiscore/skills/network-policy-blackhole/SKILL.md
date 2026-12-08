---
name: network-policy-blackhole
description: Diagnose Service zero-endpoint blackholes, dangling Ingress backends, NetworkPolicy/FQDNNetworkPolicy traps, and GKE Dataplane V2 eBPF/Hubble packet drops.
---

# NetworkPolicy & Dataplane V2 Blackhole Runbook

## When to use
- Use when traffic times out, Services have zero ready endpoints, Ingress/Gateway backends fail, or pods experience `NetworkPolicy`/`FQDNNetworkPolicy` drops or GKE Dataplane V2 packet drops.

## When NOT to use
- Do not use for container crashes, OOMKills, or conceptual networking questions when no live cluster connectivity issue is reported.

## Workflow
1. Inspect live kernel eBPF telemetry via `get_dataplane_signals` (`POLICY_DENIED` drops, `CT_MAP_FULL`, TCP `RST` spikes, `anetd` health). If GKE Autopilot RBAC denies `kube-system` `pods/proxy`, pivot to configured Prometheus MCP (`mcp_*`) PromQL tools if available.
2. Inspect live Hubble flow verdicts via `get_network_flows` (pass `verdict="DROPPED"` to isolate blocked source/destination/L7 metadata, or use configured Hubble MCP read-only tools when available).
3. Trace `Ingress -> Service -> EndpointSlice -> Pod` and `FQDNNetworkPolicy -> Pod <-[datapath-on]- anetd` via `get_blast_radius`.
4. Audit `NetworkPolicy` and `FQDNNetworkPolicy` objects via `list_resources` / `get_resource` for zero-pod selectors, empty `ingress: []` / `egress: []` default-deny traps, and missing UDP/TCP port 53 CoreDNS egress allowance; verify dataplane readiness via `get_cluster_health(namespace=..., analyzers=["networking_policy","anetd_datapath_health","fqdn_network_policy_audit","dpv2_observability_readiness","dpv2_drop_anomaly"])`.
5. Check Pod readiness probe failures driving zero-endpoint Services via `get_workload_perf` and `get_resource`.
6. Preview any policy remediation strictly through `propose_resource_patch` (`DryRunAll`) before requesting explicit human confirmation via `apply_resource_patch`.
