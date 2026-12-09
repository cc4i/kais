---
name: gpu-xid-nccl-triage
description: Diagnose NVIDIA GPU/MIG and AMD ROCm hardware faults (XID, ECC DBE, NVLink/XGMI CRC, throttling), CUDA/HIP OOM, NCCL/RCCL watchdog timeouts, gang-lock waste, and DRA/Kueue stalls.
---

# NVIDIA GPU/MIG & AMD ROCm Hardware / NCCL Triage Runbook

## When to use
- Use when GPU training or serving pods fail with exit code `1`/`137`/`134`, `CUDA`/`HIP` OOM, `NCCL`/`RCCL` collective timeouts, `XID` or `ECC_DBE` faults, thermal throttling, stranded/gang-locked GPUs, or pending DRA/Kueue admissions.

## When NOT to use
- Do not use for CPU-only pods, GKE TPU slices (use `gke-tpu-slice-triage`), or LLM KV-cache/TTFT latency triage without GPU hardware/NCCL faults (use `llm-inference-latency-triage`).

## Workflow
1. Call `get_accelerator_signals(namespace=..., kind="nvidia-gpu")` (or `"amd-gpu"` / `""`) to inspect Tier-A capacity/MIG/gang-lock waste and Tier-B DCGM/ROCm telemetry (`XID`, `ECC_DBE`, `ROW_REMAP_FAILURE`, NVLink/XGMI CRC, thermal/power throttling). If `UtilizationAvailable` is false on GKE Autopilot or RBAC-restricted clusters, pivot to configured Prometheus MCP (`mcp_*`) PromQL (`DCGM_FI_DEV_*`, `kubernetes.io/container/accelerator/*`).
2. Run `get_cluster_health(namespace=..., analyzers=["accel_hardware_health","accel_utilization_waste","accel_scheduling_queue","ai_workload_runtime"])` to confirm deterministic findings and gang-lock waste.
3. Inspect scrubbed failing pod logs via `get_pod_logs` (`previous=true` on restarts) for `CUDA`/`HIP` OOM, `NCCL` watchdog timeouts, or driver/MIG mismatches.
4. Trace `JobSet`/`LeaderWorkerSet` -> `Pod` -> `Node` and `ResourceClaim` -> `DeviceClass` / `Workload` -> `ClusterQueue` via `get_blast_radius` and `list_resources`.
5. Never mutate or cordon nodes autonomously; preview any manifest or quota fix via `propose_resource_patch` (`DryRunAll`) before requesting explicit human confirmation via `apply_resource_patch`.
