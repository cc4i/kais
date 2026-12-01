---
name: k8s-upgrade-preflight
description: Audit Kubernetes cluster upgrade readiness across kubelet skew, deprecated APIs, PDB drain blockers, and admission webhooks.
---

# Kubernetes Upgrade Preflight Runbook

1. Run `k8s_upgrade_readiness` (Analyzer #13) before upgrading control plane or node pools.
2. Verify node kubelet minor version skew does not exceed 2 minor versions.
3. Remediate deprecated API versions inside workloads, CRDs, and Helm v3 releases prior to target version removal.
4. Clear `PDB` `DisruptionsAllowed=0` drain blockers and verify `failurePolicy=Fail` admission webhooks have HA replicas and valid CA bundles.
