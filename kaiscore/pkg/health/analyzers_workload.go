package health

import (
	"context"
	"fmt"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// 1. pod_crash_oom
type podCrashOOMAnalyzer struct{}

func (podCrashOOMAnalyzer) Name() string { return "pod_crash_oom" }
func (podCrashOOMAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRPods}
}
func (podCrashOOMAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	pods, err := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	var out []engine.Finding
	for _, p := range pods {
		status := asMap(p.Raw, "status")
		for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
			for _, item := range asSlice(status, field) {
				cs, ok := item.(map[string]any)
				if !ok {
					continue
				}
				cName := fmt.Sprint(cs["name"])
				restarts := toInt(cs["restartCount"])

				if wait := asMap(asMap(cs, "state"), "waiting"); wait != nil {
					reason := fmt.Sprint(wait["reason"])
					switch reason {
					case "CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError":
						out = append(out, newFinding("pod_crash_oom", engine.SeverityCritical, p.Ref,
							reason,
							fmt.Sprintf("Container %s is in %s (restarts=%d)", cName, reason, restarts),
							fmt.Sprint(wait["message"]),
							"Inspect container logs, image pull secrets, and referenced ConfigMaps/Secrets."))
					}
				}
				if term := asMap(asMap(cs, "lastState"), "terminated"); term != nil {
					code := toInt(term["exitCode"])
					reason := fmt.Sprint(term["reason"])
					if code == 137 || reason == "OOMKilled" || code == 139 {
						out = append(out, newFinding("pod_crash_oom", engine.SeverityCritical, p.Ref,
							"OOMKilled",
							fmt.Sprintf("Container %s terminated with exitCode=%d (%s, restarts=%d)", cName, code, reason, restarts),
							fmt.Sprintf("exitCode=%d", code),
							"Review working-set memory headroom and increase memory limits or fix leak."))
					}
				}
			}
		}
	}
	return out, nil
}

// 2. scheduling_storage
type schedulingStorageAnalyzer struct{}

func (schedulingStorageAnalyzer) Name() string { return "scheduling_storage" }
func (schedulingStorageAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRPods, engine.GVRPersistentVolumeClaims}
}
func (schedulingStorageAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding
	pods, err := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	for _, p := range pods {
		status := asMap(p.Raw, "status")
		if fmt.Sprint(status["phase"]) != "Pending" {
			continue
		}
		for _, c := range asSlice(status, "conditions") {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			if fmt.Sprint(cm["type"]) == "PodScheduled" && fmt.Sprint(cm["status"]) == "False" {
				out = append(out, newFinding("scheduling_storage", engine.SeverityCritical, p.Ref,
					"Unschedulable Pod",
					fmt.Sprintf("Pod %s is Pending: %s", p.Ref.FQN(), fmt.Sprint(cm["message"])),
					fmt.Sprint(cm["reason"]),
					"Check node capacity, taints/tolerations, and PVC binding status."))
			}
		}
	}

	pvcs, err := r.List(ctx, engine.GVRPersistentVolumeClaims, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	for _, pvc := range pvcs {
		phase := fmt.Sprint(asMap(pvc.Raw, "status")["phase"])
		if phase == "Pending" || phase == "Lost" {
			out = append(out, newFinding("scheduling_storage", engine.SeverityCritical, pvc.Ref,
				"PVC "+phase,
				fmt.Sprintf("PVC %s is %s", pvc.Ref.FQN(), phase),
				"phase="+phase,
				"Verify StorageClass provisioner, zone topology, and WaitForFirstConsumer scheduling."))
		}
	}

	if pvs, pvErr := r.List(ctx, engine.GVRPersistentVolumes, engine.ListOptions{}); pvErr == nil {
		for _, pv := range pvs {
			if fmt.Sprint(asMap(pv.Raw, "status")["phase"]) == "Released" {
				out = append(out, newFinding("scheduling_storage", engine.SeverityWarning, pv.Ref,
					"Orphaned Released PV",
					fmt.Sprintf("PersistentVolume %s is Released and unattached", pv.Ref.Name),
					"phase=Released",
					"Reclaim or delete orphaned Released PV after confirming backup."))
			}
		}
	}
	return out, nil
}

// 3. node_conditions
type nodeConditionsAnalyzer struct{}

func (nodeConditionsAnalyzer) Name() string { return "node_conditions" }
func (nodeConditionsAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRNodes}
}
func (nodeConditionsAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, _ string) ([]engine.Finding, error) {
	nodes, err := r.List(ctx, engine.GVRNodes, engine.ListOptions{})
	if err != nil {
		return nil, err
	}
	var out []engine.Finding
	for _, n := range nodes {
		spec := asMap(n.Raw, "spec")
		if unsched, ok := spec["unschedulable"].(bool); ok && unsched {
			out = append(out, newFinding("node_conditions", engine.SeverityWarning, n.Ref,
				"Node Unschedulable",
				fmt.Sprintf("Node %s is cordoned (spec.unschedulable=true)", n.Ref.Name),
				"unschedulable=true",
				"Uncordon node after maintenance completes."))
		}
		for _, t := range asSlice(spec, "taints") {
			tm, ok := t.(map[string]any)
			if ok && fmt.Sprint(tm["effect"]) == "NoExecute" {
				out = append(out, newFinding("node_conditions", engine.SeverityWarning, n.Ref,
					"Node NoExecute Taint",
					fmt.Sprintf("Node %s carries NoExecute taint %s", n.Ref.Name, fmt.Sprint(tm["key"])),
					"effect=NoExecute",
					"Verify node health and expected workload tolerations."))
			}
		}
		for _, c := range asSlice(asMap(n.Raw, "status"), "conditions") {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			ctype := fmt.Sprint(cm["type"])
			cstatus := fmt.Sprint(cm["status"])
			if ctype == "Ready" && cstatus != "True" {
				out = append(out, newFinding("node_conditions", engine.SeverityCritical, n.Ref,
					"Node NotReady",
					fmt.Sprintf("Node %s Ready=%s: %s", n.Ref.Name, cstatus, fmt.Sprint(cm["message"])),
					"Ready="+cstatus,
					"Check kubelet status, container runtime, and node network."))
			}
			if (ctype == "MemoryPressure" || ctype == "DiskPressure" || ctype == "PIDPressure" || ctype == "NetworkUnavailable") && cstatus == "True" {
				out = append(out, newFinding("node_conditions", engine.SeverityCritical, n.Ref,
					"Node "+ctype,
					fmt.Sprintf("Node %s reports %s=True: %s", n.Ref.Name, ctype, fmt.Sprint(cm["message"])),
					ctype+"=True",
					"Free node resources or drain and replace affected node."))
			}
		}
	}
	return out, nil
}

// 4. workload_rollout
type workloadRolloutAnalyzer struct{}

func (workloadRolloutAnalyzer) Name() string { return "workload_rollout" }
func (workloadRolloutAnalyzer) RequiredGVRs() []engine.GVR {
	return []engine.GVR{engine.GVRDeployments}
}
func (workloadRolloutAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	var out []engine.Finding
	deps, err := r.List(ctx, engine.GVRDeployments, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, err
	}
	for _, d := range deps {
		status := asMap(d.Raw, "status")
		unavail := toInt(status["unavailableReplicas"])
		if unavail > 0 {
			out = append(out, newFinding("workload_rollout", engine.SeverityWarning, d.Ref,
				"Deployment Unavailable Replicas",
				fmt.Sprintf("Deployment %s has %d unavailable replica(s)", d.Ref.FQN(), unavail),
				fmt.Sprintf("unavailableReplicas=%d", unavail),
				"Inspect ReplicaSet events and rollout status."))
		}
		for _, c := range asSlice(status, "conditions") {
			cm, ok := c.(map[string]any)
			if ok && fmt.Sprint(cm["reason"]) == "ProgressDeadlineExceeded" {
				out = append(out, newFinding("workload_rollout", engine.SeverityCritical, d.Ref,
					"ProgressDeadlineExceeded",
					fmt.Sprintf("Deployment %s exceeded rollout progress deadline", d.Ref.FQN()),
					"reason=ProgressDeadlineExceeded",
					"Check pod startup probes, image tags, or rollback deployment."))
			}
		}
	}

	if stss, sErr := r.List(ctx, engine.GVRStatefulSets, engine.ListOptions{Namespace: ns}); sErr == nil {
		for _, s := range stss {
			desired := toInt(asMap(s.Raw, "spec")["replicas"])
			ready := toInt(asMap(s.Raw, "status")["readyReplicas"])
			if desired > 0 && ready < desired {
				out = append(out, newFinding("workload_rollout", engine.SeverityWarning, s.Ref,
					"StatefulSet Degraded",
					fmt.Sprintf("StatefulSet %s has %d/%d ready replicas", s.Ref.FQN(), ready, desired),
					fmt.Sprintf("ready=%d/%d", ready, desired),
					"Check ordered pod startup and bound PVCs."))
			}
		}
	}
	if jobs, jErr := r.List(ctx, engine.GVRJobs, engine.ListOptions{Namespace: ns}); jErr == nil {
		for _, j := range jobs {
			if failed := toInt(asMap(j.Raw, "status")["failed"]); failed > 0 {
				out = append(out, newFinding("workload_rollout", engine.SeverityWarning, j.Ref,
					"Failed Job",
					fmt.Sprintf("Job %s has %d failed pod attempt(s)", j.Ref.FQN(), failed),
					fmt.Sprintf("failed=%d", failed),
					"Inspect failed Job pod logs and backoffLimit."))
			}
		}
	}
	return out, nil
}
