---
name: pending-pvc-scheduling
description: Resolve Pending Pods and unbound PersistentVolumeClaims caused by StorageClass topology, node pressure, or taints.
---

# Pending PVC & Scheduling Runbook

1. Inspect `PodScheduled=False` conditions and `FailedScheduling` / `FailedAttachVolume` events.
2. Verify PVC `status.phase`, StorageClass `volumeBindingMode` (`WaitForFirstConsumer`), and availability zone affinity.
3. Check `node_conditions` for `Unschedulable`, `DiskPressure`, `MemoryPressure`, and `NoExecute` taints.
4. Check `ResourceQuota` saturation before recommending cluster autoscaling or quota expansion.
