package health

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	maxAILogPods         = 4
	maxAILogLinesPerPod  = 100
	maxAILogBytesPerPod  = 64 * 1024
	gangLockPendingAge   = 5 * time.Minute
	claimPendingAge      = 2 * time.Minute
	provReqStallAge      = 5 * time.Minute
	podPendingAccelAge   = 2 * time.Minute
	strandedPodMinAge    = 15 * time.Minute
	strandedUtilPctLimit = 5.0
)

var (
	fatalXIDCodes = map[int]bool{
		31: true, 48: true, 63: true, 64: true, 74: true, 79: true, 94: true, 95: true,
	}

	aiLogPatterns = []struct {
		category string
		label    string
		re       *regexp.Regexp
	}{
		{"cuda_oom", "CUDA/HIP OOM", regexp.MustCompile(`(?i)(cuda out of memory|outofmemoryerror.*cuda|hip out of memory|cublas_status_alloc_failed)`)},
		{"nccl_timeout", "NCCL/RCCL Collective Timeout", regexp.MustCompile(`(?i)(nccl.*watchdog|nccl.*timeout|rccl.*timeout|nccl unhandled system error|ncclremoteerror)`)},
		{"xla_hbm_oom", "XLA HBM OOM", regexp.MustCompile(`(?i)(xlaruntimeerror.*resource_exhausted|resource_exhausted.*hbm|out of memory.*hbm|tpu.*out of memory)`)},
		{"libtpu_init_crash", "libtpu Init/Lockfile Crash", regexp.MustCompile(`(?i)(/tmp/libtpu_lockfile|libtpu.*lockfile|libtpu.*version.*mismatch|failed to initialize libtpu|tpu.*already in use)`)},
		{"ici_megascale_timeout", "ICI/Megascale Timeout", regexp.MustCompile(`(?i)(megascale.*timeout|ici.*timeout|mxla.*timeout|tpu.*collective.*timeout|allreduce.*timed out)`)},
		{"orbax_checkpoint_stall", "Orbax Checkpoint Stall", regexp.MustCompile(`(?i)(orbax.*(stall|timeout|failed|corrupt)|checkpoint.*save.*stall)`)},
	}
)

// 18. accel_hardware_health
type accelHardwareHealthAnalyzer struct{}

func (accelHardwareHealthAnalyzer) Name() string               { return "accel_hardware_health" }
func (accelHardwareHealthAnalyzer) RequiredGVRs() []engine.GVR { return nil }

func (accelHardwareHealthAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	sig, nodes, pods := loadAccelContext(ctx, r, ns, true)
	accelNodes := extractAccelNodes(nodes)
	accelPods := filterAccelPods(pods)
	if len(accelNodes) == 0 && len(accelPods) == 0 && (sig == nil || !sig.Detected) {
		return nil, fmt.Errorf("%w: no GPU/MIG/ROCm/TPU accelerators detected", ErrAnalyzerSkippedAPI)
	}

	var findings []engine.Finding
	nodeDocsByName := make(map[string]engine.ResourceDoc, len(nodes))
	for _, n := range nodes {
		nodeDocsByName[n.Ref.Name] = n
	}

	for _, an := range accelNodes {
		nDoc := nodeDocsByName[an.Name]
		nRef := engine.ResourceRef{Version: "v1", Resource: "nodes", Name: an.Name}
		if an.TPUUnhealthy {
			obs := firstK8sTime(nodeCondTime(nDoc.Raw, "TPUUnhealthy"), effectiveObservedTime(nDoc, sig))
			findings = append(findings, newFindingWithMeta(
				"accel_hardware_health", engine.FindingCategoryRuntime, engine.SeverityCritical, nRef, obs,
				"TPUUnhealthy Node Condition",
				fmt.Sprintf("TPU node %s reports condition TPUUnhealthy=True (slice=%s)", an.Name, nonEmptyOrDash(an.TPUSlice)),
				fmt.Sprintf("topology=%s chips=%d", nonEmptyOrDash(an.TPUTopology), an.Capacity),
				"Inspect GKE node repair events and drain/replace unhealthy TPU host to restore multi-host slice.",
			))
		}
		if !an.Ready && !an.TPUUnhealthy {
			obs := firstK8sTime(nodeCondTime(nDoc.Raw, "Ready"), effectiveObservedTime(nDoc, sig))
			findings = append(findings, newFindingWithMeta(
				"accel_hardware_health", engine.FindingCategoryRuntime, engine.SeverityCritical, nRef, obs,
				"Unhealthy Accelerator Node",
				fmt.Sprintf("Accelerator node %s (%s) is NotReady", an.Name, an.Kind),
				fmt.Sprintf("allocatable=%d/%d", an.Allocatable, an.Capacity),
				"Inspect kubelet, GPU/TPU device plugin pods, and node conditions.",
			))
		}
		for _, part := range an.DynamicPartitions {
			if !strings.EqualFold(part.State, "DEGRADED") {
				continue
			}
			obs := firstK8sTime(nodeCondTime(nDoc.Raw, "Ready"), effectiveObservedTime(nDoc, sig))
			findings = append(findings, newFindingWithMeta(
				"accel_hardware_health", engine.FindingCategoryRuntime, engine.SeverityCritical, nRef, obs,
				fmt.Sprintf("Degraded TPU Dynamic Partition %s", part.Shape),
				fmt.Sprintf("TPU node %s Dynamic Slicing partition %s (id=%s) is DEGRADED", an.Name, part.Shape, nonEmptyOrDash(part.PartitionID)),
				fmt.Sprintf("cloud.google.com/gke-tpu-partition-%s-state=DEGRADED", part.Shape),
				"Verify node health and reschedule workloads off the degraded Dynamic Slicing partition.",
			))
		}
	}

	// Multi-host TPU slice completeness & Spot preemption cascades (never alert on ExpectedHosts==0).
	slices := engine.BuildTPUSliceSummaries(accelNodes)
	if len(slices) == 0 && sig != nil {
		slices = sig.TPUSlices
	}
	for _, s := range slices {
		sRef := engine.ResourceRef{Group: "cloud.google.com", Version: "v1", Resource: "tpuslices", Name: s.Slice}
		obs := sliceObservedTime(s.Slice, accelNodes, nodeDocsByName, sig)
		if s.PreemptingHosts > 0 {
			findings = append(findings, newFindingWithMeta(
				"accel_hardware_health", engine.FindingCategoryRuntime, engine.SeverityCritical, sRef, obs,
				"TPU Slice Spot Preemption Cascade",
				fmt.Sprintf("TPU slice %s has %d preempting host(s) (%d/%s ready) causing slice-wide ICI restart impact", s.Slice, s.PreemptingHosts, s.ReadyHosts, formatExpectedHosts(s.ExpectedHosts)),
				fmt.Sprintf("accelerator=%s topology=%s status=%s", nonEmptyOrDash(s.Accelerator), nonEmptyOrDash(s.Topology), s.Status),
				"Ensure checkpointing cadence covers Spot preemption window or migrate slice to Flex-start/DWS reservation.",
			))
		} else if s.ExpectedHosts > 0 && s.ReadyHosts < s.ExpectedHosts {
			findings = append(findings, newFindingWithMeta(
				"accel_hardware_health", engine.FindingCategoryRuntime, engine.SeverityCritical, sRef, obs,
				"Incomplete Multi-Host TPU Slice",
				fmt.Sprintf("TPU slice %s has only %d/%d ready hosts (%s %s)", s.Slice, s.ReadyHosts, s.ExpectedHosts, nonEmptyOrDash(s.Accelerator), nonEmptyOrDash(s.Topology)),
				fmt.Sprintf("unhealthyHosts=%d totalChips=%d", s.UnhealthyHosts, s.TotalChips),
				"Inspect missing/unhealthy TPU host(s) and GKE node auto-repair status before restarting multi-host training.",
			))
		}
	}

	// Tier-B device hardware faults (DCGM / ROCm / libtpu).
	if sig != nil {
		obs := sigObservedTime(sig)
		for _, d := range sig.Devices {
			ref := deviceFindingRef(d)
			devTag := nonEmptyOrDash(d.DeviceID)
			if d.XIDError > 0 {
				sev := engine.SeverityWarning
				if fatalXIDCodes[d.XIDError] {
					sev = engine.SeverityCritical
				}
				findings = append(findings, newFindingWithMeta(
					"accel_hardware_health", engine.FindingCategoryRuntime, sev, ref, obs,
					fmt.Sprintf("NVIDIA GPU XID %d Fault (dev %s)", d.XIDError, devTag),
					fmt.Sprintf("Device %s on node %s reported NVIDIA XID %d", devTag, nonEmptyOrDash(d.Node), d.XIDError),
					fmt.Sprintf("source=%s pod=%s", d.Source, nonEmptyOrDash(d.Pod)),
					"Cordon and drain affected GPU node after checkpointing; inspect dmesg/DCGM diagnostics for hardware replacement.",
				))
			}
			if d.ECCDBECount > 0 {
				findings = append(findings, newFindingWithMeta(
					"accel_hardware_health", engine.FindingCategoryRuntime, engine.SeverityCritical, ref, obs,
					fmt.Sprintf("Uncorrectable ECC Double-Bit Errors (dev %s)", devTag),
					fmt.Sprintf("Device %s on node %s recorded %d uncorrectable ECC double-bit error(s)", devTag, nonEmptyOrDash(d.Node), d.ECCDBECount),
					fmt.Sprintf("eccDbeCount=%d source=%s", d.ECCDBECount, d.Source),
					"Drain node and trigger GPU reset or host hardware replacement to prevent silent numerical corruption.",
				))
			}
			if d.RowRemapFailure {
				findings = append(findings, newFindingWithMeta(
					"accel_hardware_health", engine.FindingCategoryRuntime, engine.SeverityCritical, ref, obs,
					fmt.Sprintf("GPU Row Remap Failure (dev %s)", devTag),
					fmt.Sprintf("Device %s on node %s reported HBM row remap failure", devTag, nonEmptyOrDash(d.Node)),
					fmt.Sprintf("source=%s", d.Source),
					"Schedule immediate GPU host replacement; HBM row remapping table is exhausted.",
				))
			}
			if d.NVLinkCRCErrors > 0 {
				findings = append(findings, newFindingWithMeta(
					"accel_hardware_health", engine.FindingCategoryRuntime, engine.SeverityWarning, ref, obs,
					fmt.Sprintf("NVLink/XGMI Interconnect CRC Errors (dev %s)", devTag),
					fmt.Sprintf("Device %s on node %s recorded %d NVLink/XGMI CRC error(s)", devTag, nonEmptyOrDash(d.Node), d.NVLinkCRCErrors),
					fmt.Sprintf("nvlinkCrcErrors=%d source=%s", d.NVLinkCRCErrors, d.Source),
					"Check multi-GPU collective throughput and NVSwitch/XGMI fabric health.",
				))
			}
			if len(d.ThrottleReasons) > 0 {
				sev := engine.SeverityWarning
				for _, tr := range d.ThrottleReasons {
					if strings.Contains(strings.ToUpper(tr), "HW_THERMAL") || strings.Contains(strings.ToUpper(tr), "POWER_BRAKE") {
						sev = engine.SeverityCritical
						break
					}
				}
				findings = append(findings, newFindingWithMeta(
					"accel_hardware_health", engine.FindingCategoryRuntime, sev, ref, obs,
					fmt.Sprintf("Hardware Thermal/Power Throttling (dev %s)", devTag),
					fmt.Sprintf("Device %s on node %s is actively throttled: %s", devTag, nonEmptyOrDash(d.Node), strings.Join(d.ThrottleReasons, ",")),
					fmt.Sprintf("tempC=%.0f powerW=%.0f", d.TempC, d.PowerWatts),
					"Check node cooling/power limits and evaluate workload placement.",
				))
			}
		}
	}

	return findings, nil
}

// 19. accel_utilization_waste
type accelUtilizationWasteAnalyzer struct{}

func (accelUtilizationWasteAnalyzer) Name() string               { return "accel_utilization_waste" }
func (accelUtilizationWasteAnalyzer) RequiredGVRs() []engine.GVR { return nil }

func (accelUtilizationWasteAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	sig, nodes, pods := loadAccelContext(ctx, r, ns, true)
	accelNodes := extractAccelNodes(nodes)
	accelPods := filterAccelPods(pods)
	if len(accelNodes) == 0 && len(accelPods) == 0 && (sig == nil || !sig.Detected) {
		return nil, fmt.Errorf("%w: no GPU/MIG/ROCm/TPU accelerators detected", ErrAnalyzerSkippedAPI)
	}

	now := time.Now().UTC()
	var findings []engine.Finding

	// 1. Tier-A Gang-Lock Waste (FindingCategoryRuntime).
	type gangState struct {
		ref          engine.ResourceRef
		heldDevices  int64
		runningPods  int
		pendingPods  int
		failedPods   int
		oldestPendAt *time.Time
	}
	gangs := make(map[string]*gangState)
	for _, p := range accelPods {
		gKey, gRef := podGangKeyAndRef(p)
		if gKey == "" {
			continue
		}
		g, ok := gangs[gKey]
		if !ok {
			g = &gangState{ref: gRef}
			gangs[gKey] = g
		}
		phase := podPhase(p.Raw)
		reqCount := podAccelRequestTotal(p.Raw)
		switch phase {
		case "Running":
			g.runningPods++
			g.heldDevices += reqCount
		case "Pending":
			obs := firstK8sTime(podCondTime(p.Raw, "PodScheduled"), docCreatedPtr(p))
			isUnsched := podUnschedulable(p.Raw)
			if isUnsched || (obs != nil && now.Sub(*obs) >= gangLockPendingAge) {
				g.pendingPods++
				if obs != nil && (g.oldestPendAt == nil || obs.Before(*g.oldestPendAt)) {
					g.oldestPendAt = obs
				}
			}
		case "Failed":
			g.failedPods++
		}
	}
	gangKeys := make([]string, 0, len(gangs))
	for k := range gangs {
		gangKeys = append(gangKeys, k)
	}
	sort.Strings(gangKeys)
	for _, k := range gangKeys {
		g := gangs[k]
		if g.heldDevices > 0 && (g.pendingPods > 0 || g.failedPods > 0) {
			obs := firstK8sTime(g.oldestPendAt, sigObservedTime(sig))
			findings = append(findings, newFindingWithMeta(
				"accel_utilization_waste", engine.FindingCategoryRuntime, engine.SeverityWarning, g.ref, obs,
				"Accelerator Gang-Lock Waste",
				fmt.Sprintf("%s holds %d accelerator(s) across %d Running pod(s) while %d sibling pod(s) are Pending and %d Failed",
					g.ref.FQN(), g.heldDevices, g.runningPods, g.pendingPods, g.failedPods),
				fmt.Sprintf("gangLockWastedDevices=%d", g.heldDevices),
				"Use Kueue/DWS gang admission or fix unschedulable siblings so running workers do not hold idle accelerators.",
			))
		}
	}

	// 2. Tier-B ONLY Stranded Allocated Devices (NEVER emitted when UtilizationAvailable == false).
	if sig != nil && sig.Summary.UtilizationAvailable {
		podByKey := make(map[string]engine.ResourceDoc, len(accelPods))
		for _, p := range accelPods {
			podByKey[p.Ref.Namespace+"/"+p.Ref.Name] = p
		}
		obs := sigObservedTime(sig)
		for _, d := range sig.Devices {
			if d.Pod == "" {
				continue
			}
			p, ok := podByKey[d.Namespace+"/"+d.Pod]
			if !ok || podPhase(p.Raw) != "Running" {
				continue
			}
			created := docCreatedPtr(p)
			if created != nil && now.Sub(*created) < strandedPodMinAge {
				continue
			}
			util := d.ComputeUtilPct
			if d.Kind == engine.AccelGoogleTPU && d.DutyCyclePct > util {
				util = d.DutyCyclePct
			}
			if util < strandedUtilPctLimit {
				pRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: d.Namespace, Name: d.Pod}
				findings = append(findings, newFindingWithMeta(
					"accel_utilization_waste", engine.FindingCategoryPosture, engine.SeverityWarning, pRef, obs,
					fmt.Sprintf("Stranded Allocated Accelerator (dev %s)", nonEmptyOrDash(d.DeviceID)),
					fmt.Sprintf("Pod %s holds %s device %s at %.1f%% utilization for >15m", pRef.FQN(), d.Kind, nonEmptyOrDash(d.DeviceID), util),
					fmt.Sprintf("computeUtilPct=%.1f source=%s", util, d.Source),
					"Verify whether job is stalled on data loading/checkpointing or right-size accelerator allocation.",
				))
			}
		}
	}

	// 3. Unallocated Idle Capacity Posture Info (SeverityInfo -> 0 score penalty).
	if sig != nil && sig.Summary.TotalAllocatable > 0 && sig.Summary.TotalRequested == 0 && sig.Summary.PendingRequested == 0 {
		ref := engine.ResourceRef{Version: "v1", Resource: "nodes", Namespace: ns, Name: "accelerators"}
		findings = append(findings, newFindingWithMeta(
			"accel_utilization_waste", engine.FindingCategoryPosture, engine.SeverityInfo, ref, sigObservedTime(sig),
			"Idle Unallocated Accelerator Capacity",
			fmt.Sprintf("%d/%d allocatable accelerator(s) are currently unallocated with 0 pending demand", sig.Summary.TotalAllocatable, sig.Summary.TotalAllocatable),
			"idleAllocatable",
			"Confirm node pool autoscaling min-nodes or scale down idle GPU/TPU pools to reduce cost.",
		))
	}

	return findings, nil
}

// 20. accel_scheduling_queue
type accelSchedulingQueueAnalyzer struct{}

func (accelSchedulingQueueAnalyzer) Name() string               { return "accel_scheduling_queue" }
func (accelSchedulingQueueAnalyzer) RequiredGVRs() []engine.GVR { return nil }

func (accelSchedulingQueueAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	caps, _ := r.Capabilities(ctx)
	nodes, _ := listNodesGraceful(ctx, r)
	pods, err := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, classifyListError(err)
	}
	accelNodes := extractAccelNodes(nodes)
	accelPods := filterAccelPods(pods)

	var (
		rClaims, dClasses, cQueues, kWorkloads, provReqs          []engine.ResourceDoc
		hasRClaims, hasDClasses, hasCQueues, hasWorkloads, hasPRs bool
	)
	if caps != nil && caps.DRA {
		rClaims, hasRClaims = listOptionalCRD(ctx, r, engine.ListOptions{Namespace: ns}, engine.GVRResourceClaims, engine.GVRResourceClaimsV1Beta2, engine.GVRResourceClaimsV1Beta1)
		dClasses, hasDClasses = listOptionalCRD(ctx, r, engine.ListOptions{}, engine.GVRDeviceClasses, engine.GVRDeviceClassesV1Beta2, engine.GVRDeviceClassesV1Beta1)
	}
	if caps != nil && caps.Kueue {
		cQueues, hasCQueues = listOptionalCRD(ctx, r, engine.ListOptions{}, engine.GVRClusterQueuesV1Beta2, engine.GVRClusterQueues)
		kWorkloads, hasWorkloads = listOptionalCRD(ctx, r, engine.ListOptions{Namespace: ns}, engine.GVRKueueWorkloadsV1Beta2, engine.GVRKueueWorkloads)
	}
	if caps != nil && caps.ProvisioningRequest {
		provReqs, hasPRs = listOptionalCRD(ctx, r, engine.ListOptions{Namespace: ns}, engine.GVRProvisioningRequestsV1, engine.GVRProvisioningRequests, engine.GVRProvisioningRequestsV1Alpha1)
	}

	if len(accelNodes) == 0 && len(accelPods) == 0 && !hasRClaims && !hasDClasses && !hasCQueues && !hasWorkloads && !hasPRs {
		return nil, fmt.Errorf("%w: no accelerators or DRA/Kueue/DWS APIs detected", ErrAnalyzerSkippedAPI)
	}

	now := time.Now().UTC()
	var findings []engine.Finding

	// 1. Pending accelerator pods.
	for _, p := range accelPods {
		if podPhase(p.Raw) != "Pending" {
			continue
		}
		obs := firstK8sTime(podCondTime(p.Raw, "PodScheduled"), docCreatedPtr(p))
		msg := podScheduledMessage(p.Raw)
		unsched := podUnschedulable(p.Raw)
		if !unsched && (obs == nil || now.Sub(*obs) < podPendingAccelAge) {
			continue
		}
		sev := engine.SeverityWarning
		if strings.Contains(strings.ToLower(msg), "insufficient") || (obs != nil && now.Sub(*obs) >= 10*time.Minute) {
			sev = engine.SeverityCritical
		}
		findings = append(findings, newFindingWithMeta(
			"accel_scheduling_queue", engine.FindingCategoryRuntime, sev, p.Ref, obs,
			"Pending Accelerator Pod Unschedulable",
			fmt.Sprintf("Pod %s requesting %d accelerator(s) is Pending: %s", p.Ref.FQN(), podAccelRequestTotal(p.Raw), nonEmptyOrDash(msg)),
			msg,
			"Check GPU/TPU node pool quota, taints/tolerations, DRA ResourceSlices, or Kueue/DWS capacity.",
		))
	}

	// 2. DRA ResourceClaims (pending >2m or missing DeviceClass).
	knownClasses := make(map[string]bool, len(dClasses))
	for _, dc := range dClasses {
		knownClasses[dc.Ref.Name] = true
	}
	for _, rc := range rClaims {
		obs := docCreatedPtr(rc)
		if hasDClasses {
			for _, cls := range claimDeviceClasses(rc.Raw) {
				if !knownClasses[cls] {
					findings = append(findings, newFindingWithMeta(
						"accel_scheduling_queue", engine.FindingCategoryRuntime, engine.SeverityCritical, rc.Ref, obs,
						"DRA ResourceClaim Missing DeviceClass",
						fmt.Sprintf("ResourceClaim %s references non-existent DeviceClass %q", rc.Ref.FQN(), cls),
						fmt.Sprintf("deviceClass=%s", cls),
						"Create the referenced DeviceClass or update the ResourceClaim deviceClassName.",
					))
				}
			}
		}
		status, _ := rc.Raw["status"].(map[string]any)
		if status["allocation"] == nil && (obs == nil || now.Sub(*obs) >= claimPendingAge) {
			findings = append(findings, newFindingWithMeta(
				"accel_scheduling_queue", engine.FindingCategoryRuntime, engine.SeverityWarning, rc.Ref, obs,
				"Pending DRA ResourceClaim",
				fmt.Sprintf("ResourceClaim %s has no device allocation yet", rc.Ref.FQN()),
				"status.allocation=nil",
				"Inspect DRA driver ResourceSlices and scheduler events.",
			))
		}
	}

	// 3. Kueue ClusterQueue & Workload stalls.
	for _, cq := range cQueues {
		if condStatus(cq.Raw, "Active") == "False" {
			obs := firstK8sTime(condTime(cq.Raw, "Active"), docCreatedPtr(cq))
			findings = append(findings, newFindingWithMeta(
				"accel_scheduling_queue", engine.FindingCategoryRuntime, engine.SeverityCritical, cq.Ref, obs,
				"Inactive Kueue ClusterQueue",
				fmt.Sprintf("ClusterQueue %s has Active=False", cq.Ref.Name),
				"Active=False",
				"Inspect ClusterQueue stopPolicy, cohort, and resourceFlavor availability.",
			))
		}
	}
	for _, wl := range kWorkloads {
		if condStatus(wl.Raw, "Evicted") == "True" {
			obs := firstK8sTime(condTime(wl.Raw, "Evicted"), docCreatedPtr(wl))
			findings = append(findings, newFindingWithMeta(
				"accel_scheduling_queue", engine.FindingCategoryRuntime, engine.SeverityCritical, wl.Ref, obs,
				"Kueue Workload Evicted",
				fmt.Sprintf("Kueue Workload %s was evicted (%s)", wl.Ref.FQN(), nonEmptyOrDash(condReason(wl.Raw, "Evicted"))),
				"Evicted=True",
				"Check preemption priority, ClusterQueue borrow/lend quotas, and DWS reservation status.",
			))
		} else if condStatus(wl.Raw, "Admitted") == "False" {
			obs := firstK8sTime(condTime(wl.Raw, "Admitted"), docCreatedPtr(wl))
			findings = append(findings, newFindingWithMeta(
				"accel_scheduling_queue", engine.FindingCategoryRuntime, engine.SeverityWarning, wl.Ref, obs,
				"Kueue Workload Unadmitted",
				fmt.Sprintf("Kueue Workload %s is waiting for admission (%s)", wl.Ref.FQN(), nonEmptyOrDash(condReason(wl.Raw, "Admitted"))),
				"Admitted=False",
				"Check ClusterQueue nominalQuota, cohort borrowing, and AdmissionChecks (DWS ProvisioningRequest).",
			))
		}
	}

	// 4. DWS ProvisioningRequest failures / stalls.
	for _, pr := range provReqs {
		failedType := ""
		for _, bad := range []string{"Failed", "CapacityRevoked", "BookingExpired"} {
			if condStatus(pr.Raw, bad) == "True" {
				failedType = bad
				break
			}
		}
		if failedType != "" {
			obs := firstK8sTime(condTime(pr.Raw, failedType), docCreatedPtr(pr))
			findings = append(findings, newFindingWithMeta(
				"accel_scheduling_queue", engine.FindingCategoryRuntime, engine.SeverityCritical, pr.Ref, obs,
				fmt.Sprintf("DWS ProvisioningRequest %s", failedType),
				fmt.Sprintf("ProvisioningRequest %s reported %s=True (%s)", pr.Ref.FQN(), failedType, nonEmptyOrDash(condReason(pr.Raw, failedType))),
				fmt.Sprintf("%s=True", failedType),
				"Verify GKE DWS regional accelerator stock, reservation window, or fallback zone/shape.",
			))
			continue
		}
		if condStatus(pr.Raw, "Provisioned") == "False" {
			obs := firstK8sTime(condTime(pr.Raw, "Provisioned"), docCreatedPtr(pr))
			if obs == nil || now.Sub(*obs) >= provReqStallAge {
				findings = append(findings, newFindingWithMeta(
					"accel_scheduling_queue", engine.FindingCategoryRuntime, engine.SeverityWarning, pr.Ref, obs,
					"DWS ProvisioningRequest Waiting for Capacity",
					fmt.Sprintf("ProvisioningRequest %s has Provisioned=False", pr.Ref.FQN()),
					"Provisioned=False",
					"Monitor DWS capacity availability or adjust requested TPU/GPU topology.",
				))
			}
		}
	}

	return findings, nil
}

// 21. ai_workload_runtime
type aiWorkloadRuntimeAnalyzer struct{}

func (aiWorkloadRuntimeAnalyzer) Name() string               { return "ai_workload_runtime" }
func (aiWorkloadRuntimeAnalyzer) RequiredGVRs() []engine.GVR { return nil }

func (aiWorkloadRuntimeAnalyzer) Analyze(ctx context.Context, r engine.ClusterReader, ns string) ([]engine.Finding, error) {
	caps, _ := r.Capabilities(ctx)
	sig, _, pods := loadAccelContext(ctx, r, ns, true)
	accelPods := filterAccelPods(pods)
	var (
		infPools    []engine.ResourceDoc
		hasInfPools bool
	)
	if caps != nil && caps.InferenceExtension {
		infPools, hasInfPools = listOptionalCRD(ctx, r, engine.ListOptions{Namespace: ns}, engine.GVRInferencePools, engine.GVRInferencePoolsV1Alpha2)
	}
	hasTierBInf := sig != nil && (len(sig.Inference) > 0 || len(sig.AILogSignals) > 0)

	if len(accelPods) == 0 && !hasInfPools && !hasTierBInf {
		return nil, fmt.Errorf("%w: no accelerator pods or InferencePools detected", ErrAnalyzerSkippedAPI)
	}

	scrubber := redact.DefaultScrubber()
	scrubLine := func(s string) string {
		s = redact.SanitizeURLsInText(s)
		s = scrubber.ScrubInlineKV(s)
		s = scrubber.ScrubText(s)
		return strings.TrimSpace(s)
	}

	var findings []engine.Finding

	// 1. Bounded <=4 failing accelerator pod log inspection (scrubbed BEFORE regex matching).
	type failCandidate struct {
		pod       engine.ResourceDoc
		container string
		exitCode  int32
		previous  bool
		obs       *time.Time
	}
	var failing []failCandidate
	for _, p := range accelPods {
		if c, code, prev, obs, bad := failingAccelPodInfo(p); bad {
			failing = append(failing, failCandidate{pod: p, container: c, exitCode: code, previous: prev, obs: obs})
		}
	}
	sort.Slice(failing, func(i, j int) bool { return failing[i].pod.Ref.FQN() < failing[j].pod.Ref.FQN() })
	if len(failing) > maxAILogPods {
		failing = failing[:maxAILogPods]
	}

	for _, cand := range failing {
		rc, lErr := r.PodLogs(ctx, cand.pod.Ref.Namespace, cand.pod.Ref.Name, cand.container, engine.LogOptions{
			TailLines: maxAILogLinesPerPod,
			Previous:  cand.previous,
		})
		if lErr != nil || rc == nil {
			continue
		}
		matched := classifyScrubbedLogStream(rc, scrubLine)
		_ = rc.Close()
		for _, m := range matched {
			findings = append(findings, newFindingWithMeta(
				"ai_workload_runtime", engine.FindingCategoryRuntime, engine.SeverityCritical, cand.pod.Ref, firstK8sTime(cand.obs, docCreatedPtr(cand.pod)),
				fmt.Sprintf("AI Workload %s (exit %d)", m.label, cand.exitCode),
				fmt.Sprintf("Accelerator pod %s matched %s (%d line(s))", cand.pod.Ref.FQN(), m.label, m.count),
				m.sample,
				aiFaultRemediation(m.category),
			))
		}
	}

	// 2. InferencePool zero-ready endpoints & missing EPP check.
	for _, ip := range infPools {
		spec, _ := ip.Raw["spec"].(map[string]any)
		eppName := ""
		if epp, ok := spec["endpointPickerRef"].(map[string]any); ok {
			eppName, _ = epp["name"].(string)
		}
		if eppName == "" {
			if ext, ok := spec["extensionRef"].(map[string]any); ok {
				eppName, _ = ext["name"].(string)
			}
		}
		obs := docCreatedPtr(ip)
		if eppName == "" {
			findings = append(findings, newFindingWithMeta(
				"ai_workload_runtime", engine.FindingCategoryRuntime, engine.SeverityCritical, ip.Ref, obs,
				"InferencePool Missing Endpoint Picker (EPP)",
				fmt.Sprintf("InferencePool %s has no endpointPickerRef/extensionRef configured", ip.Ref.FQN()),
				"epp=<missing>",
				"Configure spec.endpointPickerRef pointing to the Endpoint Picker Service.",
			))
		}
		sel := mapFromAny(spec["selector"], "matchLabels")
		if len(sel) == 0 {
			sel = flatStringMap(spec["selector"])
		}
		readyPods := 0
		for _, p := range pods {
			if p.Ref.Namespace == ip.Ref.Namespace && matchesLabels(p.Labels, sel) && condStatus(p.Raw, "Ready") == "True" {
				readyPods++
			}
		}
		if readyPods == 0 {
			findings = append(findings, newFindingWithMeta(
				"ai_workload_runtime", engine.FindingCategoryRuntime, engine.SeverityCritical, ip.Ref, obs,
				"InferencePool Zero Ready Model Pods",
				fmt.Sprintf("InferencePool %s has 0 ready matching model-server pods", ip.Ref.FQN()),
				fmt.Sprintf("selector=%v", sel),
				"Inspect backing model-server pods, readiness probes, and GPU/TPU scheduling.",
			))
		}
	}

	// 3. Tier-B LLM serving KV-cache & preemption/queue pressure.
	if sig != nil {
		obs := sigObservedTime(sig)
		for _, inf := range sig.Inference {
			if !inf.Available {
				continue
			}
			ref := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: inf.Namespace, Name: inf.Pod}
			if inf.KVCacheUsagePct >= 90.0 {
				findings = append(findings, newFindingWithMeta(
					"ai_workload_runtime", engine.FindingCategoryRuntime, engine.SeverityCritical, ref, obs,
					"LLM KV-Cache Saturation Critical",
					fmt.Sprintf("%s pod %s KV-cache is %.1f%% saturated (waiting=%d preemptions=%d)", inf.Runtime, ref.FQN(), inf.KVCacheUsagePct, inf.RequestsWaiting, inf.PreemptionsTotal),
					fmt.Sprintf("kvCacheUsagePct=%.1f ttftP95Ms=%.1f", inf.KVCacheUsagePct, inf.TTFTP95Ms),
					"Scale model-server replicas, lower max-num-seqs/context length, or enable prefix caching.",
				))
			} else if inf.KVCacheUsagePct >= 80.0 {
				findings = append(findings, newFindingWithMeta(
					"ai_workload_runtime", engine.FindingCategoryRuntime, engine.SeverityWarning, ref, obs,
					"LLM KV-Cache Pressure Elevated",
					fmt.Sprintf("%s pod %s KV-cache is at %.1f%% (waiting=%d)", inf.Runtime, ref.FQN(), inf.KVCacheUsagePct, inf.RequestsWaiting),
					fmt.Sprintf("kvCacheUsagePct=%.1f", inf.KVCacheUsagePct),
					"Monitor TTFT/TPOT tail latency and prepare replica scale-out.",
				))
			}
			if inf.PreemptionsTotal > 0 || inf.RequestsWaiting >= 20 {
				sev := engine.SeverityWarning
				if inf.PreemptionsTotal >= 10 && inf.RequestsWaiting >= 20 {
					sev = engine.SeverityCritical
				}
				findings = append(findings, newFindingWithMeta(
					"ai_workload_runtime", engine.FindingCategoryRuntime, sev, ref, obs,
					"LLM Request Queue/Preemption Storm",
					fmt.Sprintf("%s pod %s has %d waiting requests and %d preemptions", inf.Runtime, ref.FQN(), inf.RequestsWaiting, inf.PreemptionsTotal),
					fmt.Sprintf("waiting=%d preemptions=%d", inf.RequestsWaiting, inf.PreemptionsTotal),
					"Check InferencePool EPP load-aware routing and scale out serving replicas.",
				))
			}
		}
	}

	return findings, nil
}

// --- Pure-Go shared helpers (no pkg/signals import) ---

func loadAccelContext(ctx context.Context, r engine.ClusterReader, ns string, includeTierB bool) (*engine.AcceleratorSignals, []engine.ResourceDoc, []engine.ResourceDoc) {
	nodes, _ := listNodesGraceful(ctx, r)
	pods, _ := r.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	var sig *engine.AcceleratorSignals
	if prov, ok := engine.AsAcceleratorTelemetryProvider(r); ok {
		s, err := prov.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{Namespace: ns, IncludeTierB: includeTierB})
		if err == nil {
			sig = s
		}
	}
	return sig, nodes, pods
}

func listNodesGraceful(ctx context.Context, r engine.ClusterReader) ([]engine.ResourceDoc, error) {
	nodes, err := r.List(ctx, engine.GVRNodes, engine.ListOptions{})
	if errors.Is(err, engine.ErrForbidden) {
		return nil, nil
	}
	return nodes, err
}

func listOptionalCRD(ctx context.Context, r engine.ClusterReader, opts engine.ListOptions, candidates ...engine.GVR) ([]engine.ResourceDoc, bool) {
	gvr, ok, err := r.PreferredGVR(ctx, candidates...)
	if err != nil || !ok {
		return nil, false
	}
	docs, lErr := r.List(ctx, gvr, opts)
	if lErr != nil {
		return nil, false
	}
	return docs, true
}

func extractAccelNodes(nodes []engine.ResourceDoc) []engine.AcceleratorNodeSummary {
	var out []engine.AcceleratorNodeSummary
	for _, n := range nodes {
		status, _ := n.Raw["status"].(map[string]any)
		capMap, _ := status["capacity"].(map[string]any)
		allocMap, _ := status["allocatable"].(map[string]any)
		ready := true
		if st := condStatus(n.Raw, "Ready"); st != "" {
			ready = st == "True"
		}
		tpuUnhealthy := condStatus(n.Raw, "TPUUnhealthy") == "True"
		preempting := condStatus(n.Raw, "TerminationNotice") == "True"
		parts := engine.ParseTPUDynamicPartitions(n.Ref.Name, n.Labels)

		kindCaps := map[engine.AcceleratorKind]int64{}
		kindAlloc := map[engine.AcceleratorKind]int64{}
		for resKey, rawVal := range capMap {
			kind, _, isAccel := engine.AcceleratorResourceNameKind(resKey)
			if !isAccel {
				continue
			}
			if q, ok := engine.ParseQuantityDecimal(fmt.Sprint(rawVal)); ok && q > 0 {
				kindCaps[kind] += int64(q)
			}
		}
		for resKey, rawVal := range allocMap {
			kind, _, isAccel := engine.AcceleratorResourceNameKind(resKey)
			if !isAccel {
				continue
			}
			if q, ok := engine.ParseQuantityDecimal(fmt.Sprint(rawVal)); ok && q > 0 {
				kindAlloc[kind] += int64(q)
			}
		}
		if len(kindCaps) == 0 && (n.Labels["cloud.google.com/gke-tpu-accelerator"] != "" || len(parts) > 0) {
			kindCaps[engine.AccelGoogleTPU] = 0
		}
		for kind, capVal := range kindCaps {
			an := engine.AcceleratorNodeSummary{
				Name:           n.Ref.Name,
				Zone:           n.Labels["topology.kubernetes.io/zone"],
				Kind:           kind,
				MachineType:    n.Labels["node.kubernetes.io/instance-type"],
				Capacity:       capVal,
				Allocatable:    kindAlloc[kind],
				Ready:          ready,
				TPUUnhealthy:   tpuUnhealthy,
				SpotPreempting: preempting,
			}
			if kind == engine.AccelGoogleTPU {
				an.Model = n.Labels["cloud.google.com/gke-tpu-accelerator"]
				an.TPUSlice = n.Labels["cloud.google.com/gke-tpu-slice"]
				an.TPUTopology = n.Labels["cloud.google.com/gke-tpu-topology"]
				an.DynamicPartitions = parts
			} else if kind == engine.AccelNVIDIAGPU || kind == engine.AccelNVIDIAMIG {
				an.Model = n.Labels["nvidia.com/gpu.product"]
			} else if kind == engine.AccelAMDGPU {
				an.Model = n.Labels["amd.com/gpu.product-name"]
			}
			out = append(out, an)
		}
	}
	return out
}

func filterAccelPods(pods []engine.ResourceDoc) []engine.ResourceDoc {
	var out []engine.ResourceDoc
	for _, p := range pods {
		if podAccelRequestTotal(p.Raw) > 0 || podHasDRA(p.Raw) {
			out = append(out, p)
		}
	}
	return out
}

func podHasDRA(raw map[string]any) bool {
	spec, _ := raw["spec"].(map[string]any)
	rcs, _ := spec["resourceClaims"].([]any)
	return len(rcs) > 0
}

func podAccelRequestTotal(raw map[string]any) int64 {
	spec, _ := raw["spec"].(map[string]any)
	containers, _ := spec["containers"].([]any)
	var total int64
	for _, item := range containers {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		res, _ := cm["resources"].(map[string]any)
		reqs, _ := res["requests"].(map[string]any)
		if len(reqs) == 0 {
			reqs, _ = res["limits"].(map[string]any)
		}
		for k, v := range reqs {
			if _, _, ok := engine.AcceleratorResourceNameKind(k); ok {
				if q, qOK := engine.ParseQuantityDecimal(fmt.Sprint(v)); qOK && q > 0 {
					total += int64(q)
				}
			}
		}
	}
	return total
}

func podGangKeyAndRef(p engine.ResourceDoc) (string, engine.ResourceRef) {
	if js := p.Labels["jobset.sigs.k8s.io/jobset-name"]; js != "" {
		ref := engine.ResourceRef{Group: "jobset.x-k8s.io", Version: "v1alpha2", Resource: "jobsets", Namespace: p.Ref.Namespace, Name: js}
		return "jobset:" + ref.FQN(), ref
	}
	if lws := p.Labels["leaderworkerset.sigs.k8s.io/name"]; lws != "" {
		ref := engine.ResourceRef{Group: "leaderworkerset.x-k8s.io", Version: "v1", Resource: "leaderworkersets", Namespace: p.Ref.Namespace, Name: lws}
		return "lws:" + ref.FQN(), ref
	}
	if wl := p.Labels["kueue.x-k8s.io/workload-name"]; wl != "" {
		ref := engine.ResourceRef{Group: "kueue.x-k8s.io", Version: "v1beta1", Resource: "workloads", Namespace: p.Ref.Namespace, Name: wl}
		return "wl:" + ref.FQN(), ref
	}
	for _, o := range p.OwnerRefs {
		switch o.Kind {
		case "Job":
			ref := engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: p.Ref.Namespace, Name: o.Name}
			return "job:" + ref.FQN(), ref
		case "StatefulSet":
			ref := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: p.Ref.Namespace, Name: o.Name}
			return "sts:" + ref.FQN(), ref
		}
	}
	return "", engine.ResourceRef{}
}

func failingAccelPodInfo(p engine.ResourceDoc) (container string, exitCode int32, previous bool, obs *time.Time, bad bool) {
	status, _ := p.Raw["status"].(map[string]any)
	cStatuses, _ := status["containerStatuses"].([]any)
	for _, item := range cStatuses {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		cName, _ := cm["name"].(string)
		restarts := int64(0)
		if rv, ok := cm["restartCount"]; ok {
			if q, qOK := engine.ParseQuantityDecimal(fmt.Sprint(rv)); qOK {
				restarts = int64(q)
			}
		}
		if st, ok := cm["state"].(map[string]any); ok {
			if term, ok := st["terminated"].(map[string]any); ok {
				if ec := parseExitCode(term["exitCode"]); ec != 0 {
					return cName, ec, false, parseK8sTime(term["finishedAt"]), true
				}
			}
			if wait, ok := st["waiting"].(map[string]any); ok {
				reason, _ := wait["reason"].(string)
				if reason == "CrashLoopBackOff" || reason == "Error" {
					ec, t := lastTerminatedInfo(cm)
					return cName, ec, restarts > 0, t, true
				}
			}
		}
		if restarts > 0 {
			if ec, t := lastTerminatedInfo(cm); ec != 0 {
				return cName, ec, true, t, true
			}
		}
	}
	if podPhase(p.Raw) == "Failed" {
		return "", 1, false, docCreatedPtr(p), true
	}
	return "", 0, false, nil, false
}

func lastTerminatedInfo(cm map[string]any) (int32, *time.Time) {
	ls, _ := cm["lastState"].(map[string]any)
	term, _ := ls["terminated"].(map[string]any)
	if term == nil {
		return 0, nil
	}
	return parseExitCode(term["exitCode"]), parseK8sTime(term["finishedAt"])
}

func parseExitCode(v any) int32 {
	if v == nil {
		return 0
	}
	if q, ok := engine.ParseQuantityDecimal(fmt.Sprint(v)); ok {
		return int32(q)
	}
	return 0
}

type matchedAIFault struct {
	category string
	label    string
	count    int
	sample   string
}

func classifyScrubbedLogStream(r io.Reader, scrub func(string) string) []matchedAIFault {
	counts := make(map[string]*matchedAIFault)
	sc := bufio.NewScanner(io.LimitReader(r, maxAILogBytesPerPod))
	lines := 0
	for sc.Scan() && lines < maxAILogLinesPerPod {
		lines++
		clean := scrub(sc.Text())
		if clean == "" {
			continue
		}
		for _, pat := range aiLogPatterns {
			if pat.re.MatchString(clean) {
				m, ok := counts[pat.category]
				if !ok {
					sample := clean
					if len(sample) > 200 {
						sample = sample[:200] + "..."
					}
					m = &matchedAIFault{category: pat.category, label: pat.label, sample: sample}
					counts[pat.category] = m
				}
				m.count++
			}
		}
	}
	if len(counts) == 0 {
		return nil
	}
	out := make([]matchedAIFault, 0, len(counts))
	for _, pat := range aiLogPatterns {
		if m, ok := counts[pat.category]; ok {
			out = append(out, *m)
		}
	}
	return out
}

func aiFaultRemediation(category string) string {
	switch category {
	case "cuda_oom":
		return "Reduce per-device batch size, enable gradient checkpointing/activation offloading, or use larger VRAM GPUs."
	case "nccl_timeout":
		return "Inspect peer worker stalls, NVLink/RoCE/RDMA fabric health, and NCCL_DEBUG logs across ranks."
	case "xla_hbm_oom":
		return "Reduce batch size/sequence length or adjust XLA sharding/rematerialization for TPU HBM headroom."
	case "libtpu_init_crash":
		return "Ensure exclusive TPU container access (no stale /tmp/libtpu_lockfile) and matching libtpu/JAX/PyTorch versions."
	case "ici_megascale_timeout":
		return "Check multi-host TPU slice completeness, TPUUnhealthy nodes, and Spot preemption cascades."
	case "orbax_checkpoint_stall":
		return "Check GCS/storage throughput, async checkpoint thread limits, and worker barrier health."
	default:
		return "Inspect scrubbed pod logs and accelerator signals."
	}
}

func claimDeviceClasses(raw map[string]any) []string {
	spec, _ := raw["spec"].(map[string]any)
	devs, _ := spec["devices"].(map[string]any)
	reqs, _ := devs["requests"].([]any)
	seen := make(map[string]bool)
	var out []string
	for _, item := range reqs {
		rm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		cls, _ := rm["deviceClassName"].(string)
		if exact, ok := rm["exact"].(map[string]any); ok {
			if c, ok := exact["deviceClassName"].(string); ok && c != "" {
				cls = c
			}
		}
		if cls != "" && !seen[cls] {
			seen[cls] = true
			out = append(out, cls)
		}
	}
	return out
}

func podPhase(raw map[string]any) string {
	status, _ := raw["status"].(map[string]any)
	p, _ := status["phase"].(string)
	return p
}

func podUnschedulable(raw map[string]any) bool {
	return condStatus(raw, "PodScheduled") == "False"
}

func podScheduledMessage(raw map[string]any) string {
	status, _ := raw["status"].(map[string]any)
	conds, _ := status["conditions"].([]any)
	for _, item := range conds {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := cm["type"].(string); t == "PodScheduled" {
			msg, _ := cm["message"].(string)
			return msg
		}
	}
	return ""
}

func condStatus(raw map[string]any, condType string) string {
	status, _ := raw["status"].(map[string]any)
	conds, _ := status["conditions"].([]any)
	for _, item := range conds {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := cm["type"].(string); t == condType {
			if st, _ := cm["status"].(string); st != "" {
				return st
			}
		}
	}
	return ""
}

func condReason(raw map[string]any, condType string) string {
	status, _ := raw["status"].(map[string]any)
	conds, _ := status["conditions"].([]any)
	for _, item := range conds {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := cm["type"].(string); t == condType {
			r, _ := cm["reason"].(string)
			return r
		}
	}
	return ""
}

func condTime(raw map[string]any, condType string) *time.Time {
	status, _ := raw["status"].(map[string]any)
	conds, _ := status["conditions"].([]any)
	for _, item := range conds {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if t, _ := cm["type"].(string); t == condType {
			return parseK8sTime(cm["lastTransitionTime"])
		}
	}
	return nil
}

func nodeCondTime(raw map[string]any, condType string) *time.Time { return condTime(raw, condType) }
func podCondTime(raw map[string]any, condType string) *time.Time  { return condTime(raw, condType) }

func docCreatedPtr(d engine.ResourceDoc) *time.Time {
	if d.CreatedAt.IsZero() {
		return nil
	}
	utc := d.CreatedAt.UTC()
	return &utc
}

func sigObservedTime(sig *engine.AcceleratorSignals) *time.Time {
	if sig == nil || sig.Timestamp.IsZero() {
		return nil
	}
	utc := sig.Timestamp.UTC()
	return &utc
}

func effectiveObservedTime(d engine.ResourceDoc, sig *engine.AcceleratorSignals) *time.Time {
	if t := firstK8sTime(docCreatedPtr(d), sigObservedTime(sig)); t != nil {
		return t
	}
	now := time.Now().UTC()
	return &now
}

func sliceObservedTime(slice string, nodes []engine.AcceleratorNodeSummary, docs map[string]engine.ResourceDoc, sig *engine.AcceleratorSignals) *time.Time {
	var best *time.Time
	for _, n := range nodes {
		sName := strings.TrimSpace(n.TPUSlice)
		if sName == "" {
			sName = n.Name
		}
		if sName != slice {
			continue
		}
		if d, ok := docs[n.Name]; ok {
			best = latestK8sTime(best, nodeCondTime(d.Raw, "TerminationNotice"), nodeCondTime(d.Raw, "TPUUnhealthy"), nodeCondTime(d.Raw, "Ready"), docCreatedPtr(d))
		}
	}
	if best != nil {
		return best
	}
	if t := sigObservedTime(sig); t != nil {
		return t
	}
	now := time.Now().UTC()
	return &now
}

func deviceFindingRef(d engine.AcceleratorDeviceTelemetry) engine.ResourceRef {
	if d.Pod != "" {
		return engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: d.Namespace, Name: d.Pod}
	}
	return engine.ResourceRef{Version: "v1", Resource: "nodes", Name: nonEmptyOrDash(d.Node)}
}

func formatExpectedHosts(exp int) string {
	if exp <= 0 {
		return "?"
	}
	return fmt.Sprintf("%d", exp)
}

func nonEmptyOrDash(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func mapFromAny(raw any, subKey string) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	return flatStringMap(m[subKey])
}

func flatStringMap(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		if s, ok := v.(string); ok {
			out[k] = s
		}
	}
	return out
}

func matchesLabels(labels, sel map[string]string) bool {
	if len(sel) == 0 {
		return false
	}
	for k, v := range sel {
		if labels[k] != v {
			return false
		}
	}
	return true
}
