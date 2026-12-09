---
name: gke-tpu-slice-triage
description: Diagnose GKE Cloud TPU v4/v5e/v5p/v6e/7x single-host and multi-host slices, Dynamic Slicing DEGRADED partitions, TPUUnhealthy and Spot preemption cascades, DWS/Kueue stalls, XLA HBM OOM, libtpu lockfile crashes, ICI/Megascale timeouts, and Orbax checkpoint stalls.
---

# GKE TPU Slice & Dynamic Slicing Triage Runbook

## When to use
- Use when GKE TPU training or inference workloads stall, fail initialization, hit XLA HBM OOM, lose multi-host slice completeness, suffer `TPUUnhealthy` or Spot preemptions, show `DEGRADED` Dynamic Slicing partitions, or queue in Kueue/DWS `ProvisioningRequest`.

## When NOT to use
- Do not use for NVIDIA/AMD GPU hardware faults (use `gpu-xid-nccl-triage`) or non-TPU workloads.

## Workflow
1. Call `get_accelerator_signals(namespace=..., kind="google-tpu")` to verify slice completeness (`ReadyHosts`/`ExpectedHosts`), `TPUUnhealthy`/Spot preemption status, Dynamic Slicing `gke-tpu-partition-<shape>-state`, and Tier-B `libtpu` duty cycle / HBM usage. If Autopilot RBAC denies `pods/proxy`, pivot to configured Prometheus MCP (`mcp_*`) PromQL (`kubernetes.io/node/accelerator/duty_cycle`, `kubernetes.io/container/accelerator/memory_used`).
2. Run `get_cluster_health(namespace=..., analyzers=["accel_hardware_health","accel_utilization_waste","accel_scheduling_queue","ai_workload_runtime"])` to surface incomplete slices, gang-lock waste, and failed `ProvisioningRequest`/Kueue admissions.
3. Inspect scrubbed worker logs via `get_pod_logs` (`previous=true` when crashed) for `XlaRuntimeError: RESOURCE_EXHAUSTED` HBM OOM, `/tmp/libtpu_lockfile` or version mismatch crashes, `ICI`/`Megascale`/`MXLA` collective timeouts, and `Orbax` checkpoint stalls.
4. Trace `JobSet` -> `Pod` -> `Node` -> `TPUSlice`/`TPUPartition` and `Workload` -> `ProvisioningRequest` via `get_blast_radius` and `list_resources` (`jobsets`, `provisioningrequests`, `workloads`).
5. Preview any configuration or batch/sharding remediation strictly via `propose_resource_patch` (`DryRunAll`) before human approval via `apply_resource_patch`.
