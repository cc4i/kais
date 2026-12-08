package health

import (
	"context"
	"fmt"
	"strings"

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
		podStart := parseK8sTime(status["startTime"])
		podCreated := docCreatedAt(p)
		for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
			for _, item := range asSlice(status, field) {
				cs, ok := item.(map[string]any)
				if !ok {
					continue
				}
				cName := fmt.Sprint(cs["name"])
				restarts := toInt(cs["restartCount"])

				lastTerm := asMap(asMap(cs, "lastState"), "terminated")
				curTerm := asMap(asMap(cs, "state"), "terminated")
				curRun := asMap(asMap(cs, "state"), "running")

				if wait := asMap(asMap(cs, "state"), "waiting"); wait != nil {
					reason := fmt.Sprint(wait["reason"])
					switch reason {
					case "CrashLoopBackOff", "ImagePullBackOff", "ErrImagePull", "CreateContainerConfigError":
						obs := firstK8sTime(
							parseK8sTime(lastTerm["finishedAt"]),
							parseK8sTime(curRun["startedAt"]),
							podStart,
							podCreated,
						)
						out = append(out, newFindingWithMeta("pod_crash_oom", engine.FindingCategoryRuntime, engine.SeverityCritical, p.Ref, obs,
							reason,
							fmt.Sprintf("Container %s is in %s (restarts=%d)", cName, reason, restarts),
							fmt.Sprint(wait["message"]),
							"Inspect container logs, image pull secrets, and referenced ConfigMaps/Secrets."))
					}
				}

				seenTermTitle := make(map[string]bool)
				for _, term := range []map[string]any{curTerm, lastTerm} {
					if term == nil {
						continue
					}
					code := toInt(term["exitCode"])
					reason := strings.TrimSpace(fmt.Sprint(term["reason"]))
					if reason == "<nil>" {
						reason = ""
					}
					obs := firstK8sTime(
						parseK8sTime(term["finishedAt"]),
						parseK8sTime(term["startedAt"]),
						podStart,
						podCreated,
					)
					var title, msg, evidence, remediation string
					switch {
					case reason == "OOMKilled":
						title = "OOMKilled"
						msg = fmt.Sprintf("Container %s terminated with exitCode=%d (%s, restarts=%d)", cName, code, reason, restarts)
						evidence = fmt.Sprintf("exitCode=%d reason=%s", code, reason)
						remediation = "Review working-set memory headroom and increase memory limits or fix memory leak."
					case code == 139:
						title = "Container Segmentation Fault (SIGSEGV)"
						msg = fmt.Sprintf("Container %s terminated with SIGSEGV (exitCode=139, reason=%s, restarts=%d)", cName, reason, restarts)
						evidence = fmt.Sprintf("exitCode=139 signal=SIGSEGV reason=%s", reason)
						remediation = "Inspect native stack traces, cgo/C-extension memory safety, and core dumps for invalid memory access."
					case code == 137:
						title = "Container Killed (SIGKILL / Possible OOM)"
						msg = fmt.Sprintf("Container %s received SIGKILL (exitCode=137, reason=%s, restarts=%d)", cName, reason, restarts)
						evidence = fmt.Sprintf("exitCode=137 signal=SIGKILL reason=%s", reason)
						remediation = "Check node memory pressure, terminationGracePeriodSeconds timeout, or external SIGKILL sources."
					default:
						continue
					}
					if seenTermTitle[title] {
						continue
					}
					seenTermTitle[title] = true
					out = append(out, newFindingWithMeta("pod_crash_oom", engine.FindingCategoryRuntime, engine.SeverityCritical, p.Ref, obs,
						title, msg, evidence, remediation))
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
				obs := firstK8sTime(parseK8sTime(cm["lastTransitionTime"]), parseK8sTime(status["startTime"]), docCreatedAt(p))
				out = append(out, newFindingWithMeta("scheduling_storage", engine.FindingCategoryRuntime, engine.SeverityCritical, p.Ref, obs,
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
		pvcStatus := asMap(pvc.Raw, "status")
		phase := fmt.Sprint(pvcStatus["phase"])
		if phase == "Pending" || phase == "Lost" {
			obs := firstK8sTime(latestConditionTime(pvcStatus), docCreatedAt(pvc))
			out = append(out, newFindingWithMeta("scheduling_storage", engine.FindingCategoryRuntime, engine.SeverityCritical, pvc.Ref, obs,
				"PVC "+phase,
				fmt.Sprintf("PVC %s is %s", pvc.Ref.FQN(), phase),
				"phase="+phase,
				"Verify StorageClass provisioner, zone topology, and WaitForFirstConsumer scheduling."))
		}
	}

	if pvs, pvErr := r.List(ctx, engine.GVRPersistentVolumes, engine.ListOptions{}); pvErr == nil {
		for _, pv := range pvs {
			if fmt.Sprint(asMap(pv.Raw, "status")["phase"]) == "Released" {
				out = append(out, newFindingWithMeta("scheduling_storage", engine.FindingCategoryPosture, engine.SeverityWarning, pv.Ref, nil,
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
		status := asMap(n.Raw, "status")
		nodeCreated := docCreatedAt(n)
		if unsched, ok := spec["unschedulable"].(bool); ok && unsched {
			obs := firstK8sTime(latestConditionTime(status), nodeCreated)
			out = append(out, newFindingWithMeta("node_conditions", engine.FindingCategoryRuntime, engine.SeverityWarning, n.Ref, obs,
				"Node Unschedulable",
				fmt.Sprintf("Node %s is cordoned (spec.unschedulable=true)", n.Ref.Name),
				"unschedulable=true",
				"Uncordon node after maintenance completes."))
		}
		for _, t := range asSlice(spec, "taints") {
			tm, ok := t.(map[string]any)
			if ok && fmt.Sprint(tm["effect"]) == "NoExecute" {
				obs := firstK8sTime(parseK8sTime(tm["timeAdded"]), nodeCreated)
				out = append(out, newFindingWithMeta("node_conditions", engine.FindingCategoryRuntime, engine.SeverityWarning, n.Ref, obs,
					"Node NoExecute Taint",
					fmt.Sprintf("Node %s carries NoExecute taint %s", n.Ref.Name, fmt.Sprint(tm["key"])),
					"effect=NoExecute",
					"Verify node health and expected workload tolerations."))
			}
		}
		for _, c := range asSlice(status, "conditions") {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			ctype := fmt.Sprint(cm["type"])
			cstatus := fmt.Sprint(cm["status"])
			obs := firstK8sTime(parseK8sTime(cm["lastTransitionTime"]), parseK8sTime(cm["lastHeartbeatTime"]), nodeCreated)
			if ctype == "Ready" && cstatus != "True" {
				out = append(out, newFindingWithMeta("node_conditions", engine.FindingCategoryRuntime, engine.SeverityCritical, n.Ref, obs,
					"Node NotReady",
					fmt.Sprintf("Node %s Ready=%s: %s", n.Ref.Name, cstatus, fmt.Sprint(cm["message"])),
					"Ready="+cstatus,
					"Check kubelet status, container runtime, and node network."))
			}
			if (ctype == "MemoryPressure" || ctype == "DiskPressure" || ctype == "PIDPressure" || ctype == "NetworkUnavailable") && cstatus == "True" {
				out = append(out, newFindingWithMeta("node_conditions", engine.FindingCategoryRuntime, engine.SeverityCritical, n.Ref, obs,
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
		depCreated := docCreatedAt(d)
		unavail := toInt(status["unavailableReplicas"])
		if unavail > 0 {
			obs := firstK8sTime(latestConditionTime(status), depCreated)
			out = append(out, newFindingWithMeta("workload_rollout", engine.FindingCategoryRuntime, engine.SeverityWarning, d.Ref, obs,
				"Deployment Unavailable Replicas",
				fmt.Sprintf("Deployment %s has %d unavailable replica(s)", d.Ref.FQN(), unavail),
				fmt.Sprintf("unavailableReplicas=%d", unavail),
				"Inspect ReplicaSet events and rollout status."))
		}
		for _, c := range asSlice(status, "conditions") {
			cm, ok := c.(map[string]any)
			if ok && fmt.Sprint(cm["reason"]) == "ProgressDeadlineExceeded" {
				obs := firstK8sTime(parseK8sTime(cm["lastUpdateTime"]), parseK8sTime(cm["lastTransitionTime"]), depCreated)
				out = append(out, newFindingWithMeta("workload_rollout", engine.FindingCategoryRuntime, engine.SeverityCritical, d.Ref, obs,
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
			status := asMap(s.Raw, "status")
			ready := toInt(status["readyReplicas"])
			if desired > 0 && ready < desired {
				obs := firstK8sTime(latestConditionTime(status), docCreatedAt(s))
				out = append(out, newFindingWithMeta("workload_rollout", engine.FindingCategoryRuntime, engine.SeverityWarning, s.Ref, obs,
					"StatefulSet Degraded",
					fmt.Sprintf("StatefulSet %s has %d/%d ready replicas", s.Ref.FQN(), ready, desired),
					fmt.Sprintf("ready=%d/%d", ready, desired),
					"Check ordered pod startup and bound PVCs."))
			}
		}
	}
	if jobs, jErr := r.List(ctx, engine.GVRJobs, engine.ListOptions{Namespace: ns}); jErr == nil {
		for _, j := range jobs {
			status := asMap(j.Raw, "status")
			if failed := toInt(status["failed"]); failed > 0 {
				obs := firstK8sTime(
					latestConditionTime(status),
					parseK8sTime(status["completionTime"]),
					parseK8sTime(status["startTime"]),
					docCreatedAt(j),
				)
				out = append(out, newFindingWithMeta("workload_rollout", engine.FindingCategoryRuntime, engine.SeverityWarning, j.Ref, obs,
					"Failed Job",
					fmt.Sprintf("Job %s has %d failed pod attempt(s)", j.Ref.FQN(), failed),
					fmt.Sprintf("failed=%d", failed),
					"Inspect failed Job pod logs and backoffLimit."))
			}
		}
	}
	return out, nil
}
