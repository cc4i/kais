---
name: oomkill-triage
description: Diagnose Kubernetes container OOMKilled (ExitCode 137) events, working-set memory headroom, and safe limit sizing.
---

# OOMKill Triage Runbook

1. Inspect `pod_crash_oom` findings and `pkg/signals` `MemoryHeadroomPct` + `OOMCount24h`.
2. Distinguish sudden memory spikes from gradual leaks by comparing container restart cadence and working-set trends.
3. Check JVM/Go/Node heap flags (`GOMEMLIMIT`, `-XX:MaxRAMPercentage`) against container `resources.limits.memory`.
4. Propose safe memory limit bump or heap tuning under `propose` policy with Server-Side DryRunAll preview.
