---
name: network-policy-blackhole
description: Diagnose Service zero-endpoint blackholes, dangling Ingress backends, and default-deny NetworkPolicy reachability traps.
---

# NetworkPolicy & Reachability Blackhole Runbook

1. Trace `Ingress -> Service -> EndpointSlice -> Pod` via `BlastRadiusGraph.TopDown`.
2. Identify Services with `ZeroEndpoints=true` and verify label selectors match Ready Pods.
3. Audit matching `NetworkPolicy` objects for empty `ingress: []` or `egress: []` default-deny traps and confirm UDP/TCP 53 CoreDNS egress is allowed.
4. Check Pod readiness probe failures driving EndpointSlice address removal.
