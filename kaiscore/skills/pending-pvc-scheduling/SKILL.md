---
name: pending-pvc-scheduling
description: Resolve Pending Pods and unbound PersistentVolumeClaims caused by StorageClass topology, node pressure, or taints.
---

# Pending PVC & Scheduling Runbook

## When to use
- Use when Pods remain `Pending`, PersistentVolumeClaims stay `Pending`/unbound, or operators report `FailedScheduling`, `FailedAttachVolume`, taint/affinity mismatches, or quota exhaustion.

## When NOT to use
- Do not use for running/crashing containers (`CrashLoopBackOff`/`OOMKilled`) or general storage documentation questions without a live scheduling failure.

## Workflow
1. Inspect the Pending Pod or PVC via `get_resource` (`PodScheduled=False` conditions, `nodeSelector`, tolerations, PVC `status.phase`, and `storageClassName`).
2. Fetch scheduling and attachment events via `list_resources(resource="events", namespace=..., fieldSelector="involvedObject.name=<pod-or-pvc>")` to isolate `FailedScheduling`, `FailedAttachVolume`, or quota rejections.
3. Run scoped cluster checks via `get_cluster_health(namespace=..., analyzers=["scheduling_storage","node_conditions","quota_limits"])` to check `StorageClass` `volumeBindingMode` (`WaitForFirstConsumer`), zone topology, node `Unschedulable`/`DiskPressure`/`MemoryPressure`/taints, and `ResourceQuota` saturation.
4. Preview any manifest, toleration, or request adjustment strictly via `propose_resource_patch` (`DryRunAll`) before requesting explicit human confirmation via `apply_resource_patch`.
