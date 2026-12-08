---
name: crashloop-backoff
description: Root-cause Kubernetes CrashLoopBackOff, ImagePullBackOff, and CreateContainerConfigError failures using scrubbed logs and events.
---

# CrashLoopBackOff Runbook

## When to use
- Use when a user reports or selects a Pod or workload stuck in `CrashLoopBackOff`, `ImagePullBackOff`, `ErrImagePull`, `CreateContainerConfigError`, or repeated container restarts.

## When NOT to use
- Do not use for greetings, ambiguous troubleshooting prompts before the user identifies a symptom or workload, or conceptual Kubernetes Q&A with no live cluster symptom.

## Workflow
1. Inspect the failing Pod via `get_resource(resource="pods", namespace=..., name=...)` to check container `lastState.terminated` exit codes (`1` app error, `137` OOM/SIGKILL, `139` SIGSEGV, `143` SIGTERM), image status, and probe settings (`initialDelaySeconds`, `timeoutSeconds`).
2. Fetch scrubbed previous container logs via `get_pod_logs(namespace=..., pod=..., previous=true)` (falling back to `previous=false` if no prior terminated container exists) and inspect `recentLines` alongside error clusters.
3. Fetch correlated Warning events via `list_resources(resource="events", namespace=..., fieldSelector="involvedObject.name=<pod>")` to confirm image pull errors, missing mounts, or probe kills.
4. Check workload restart velocity, OOM counts, and probe failure counts via `get_workload_perf`, and verify referenced ConfigMaps, Secrets, and ServiceAccounts via `get_blast_radius`.
5. Preview any configuration or probe fix strictly via `propose_resource_patch` (`DryRunAll`) before requesting explicit human confirmation via `apply_resource_patch`.
