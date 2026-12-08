---
name: oomkill-triage
description: Diagnose Kubernetes container OOMKilled (ExitCode 137) events, working-set memory headroom, and safe limit sizing.
---

# OOMKill Triage Runbook

## When to use
- Use when a Pod or container exits with code `137` (`OOMKilled`), shows high working-set memory usage, low memory headroom, or recurring memory-driven restarts.

## When NOT to use
- Do not use for non-memory crashes, pending scheduling failures, or conceptual memory-limit questions where no live workload is being investigated.

## Workflow
1. Inspect workload memory saturation via `get_workload_perf` (`MemoryHeadroomPct`, `OOMCount24h`, `RestartVelocityPerHr`, `ExitCodes`) and optionally scope cluster findings via `get_cluster_health(namespace=..., analyzers=["pod_crash_oom"])`.
2. Inspect the workload or Pod manifest via `get_resource` to compare container `resources.requests.memory` and `resources.limits.memory` against runtime heap flags (`GOMEMLIMIT`, `-XX:MaxRAMPercentage`, `--max-old-space-size`).
3. Fetch scrubbed logs via `get_pod_logs(namespace=..., pod=..., previous=true)` to distinguish sudden allocation spikes from gradual memory leaks.
4. Propose a safe memory limit adjustment or heap flag update strictly through `propose_resource_patch` (`DryRunAll`) before requesting explicit human confirmation via `apply_resource_patch`.
