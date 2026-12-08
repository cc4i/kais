---
name: k8s-upgrade-preflight
description: Audit Kubernetes cluster upgrade readiness across kubelet skew, deprecated APIs, PDB drain blockers, and admission webhooks.
---

# Kubernetes Upgrade Preflight Runbook

## When to use
- Use when the operator explicitly asks for a Kubernetes cluster upgrade readiness audit, control-plane/node-pool upgrade preflight, deprecated API scan, or drain blocker check.

## When NOT to use
- Do not run cluster-wide upgrade scans on vague troubleshooting prompts or single-workload failures unless the operator explicitly requests an upgrade check.

## Workflow
1. Run `run_upgrade_check` (or `get_cluster_health(analyzers=["k8s_upgrade_readiness","autoscaling_pdb","node_conditions"])`) to audit control-plane and node-pool readiness without scanning unrelated domains.
2. Verify node kubelet minor version skew does not exceed 2 minor versions across nodes.
3. Review deprecated API versions inside workloads, CRDs, and Helm v3 releases prior to target version removal.
4. Inspect `PDB` `DisruptionsAllowed=0` drain blockers and `failurePolicy=Fail` admission webhooks with single-replica or expiring CA bundles; trace workload impact via `get_blast_radius`.
5. Preview any PDB or manifest update strictly via `propose_resource_patch` (`DryRunAll`) before requesting explicit human confirmation via `apply_resource_patch`.
