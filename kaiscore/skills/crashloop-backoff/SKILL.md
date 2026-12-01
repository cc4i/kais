---
name: crashloop-backoff
description: Root-cause Kubernetes CrashLoopBackOff, ImagePullBackOff, and CreateContainerConfigError failures using scrubbed logs and events.
---

# CrashLoopBackOff Runbook

1. Check container `lastState.terminated` exit code (`1` app error, `137` OOM/SIGKILL, `139` SIGSEGV, `143` SIGTERM).
2. Inspect scrubbed previous container logs (`--previous`) and correlated Warning events.
3. Verify referenced ConfigMaps, Secrets, and ServiceAccount tokens exist in BlastRadiusGraph.
4. Confirm readiness/liveness probe initialDelaySeconds and timeoutSeconds do not prematurely kill slow startups.
