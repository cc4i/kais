package signals

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// DefaultGangLockPendingThreshold is the minimum duration a sibling pod must remain
// Pending before active accelerator-holding peers in the same gang count as gang-locked waste.
const DefaultGangLockPendingThreshold = 5 * time.Minute

// PodAcceleratorDemand captures extended accelerator resource counts and DRA claim references requested by one Pod.
type PodAcceleratorDemand struct {
	ByKind         map[engine.AcceleratorKind]int64
	MIGProfiles    map[string]int64
	ResourceClaims []string
}

// TotalDevices returns the total extended accelerator devices requested across all kinds.
func (d PodAcceleratorDemand) TotalDevices() int64 {
	var total int64
	for _, n := range d.ByKind {
		total += n
	}
	return total
}

// HasAccelerators reports whether the pod requests any extended accelerator devices or DRA resource claims.
func (d PodAcceleratorDemand) HasAccelerators() bool {
	return d.TotalDevices() > 0 || len(d.ResourceClaims) > 0
}

// GangLockGroup describes one gang-scheduled AI workload holding active accelerators while
// sibling pods are stuck Pending beyond threshold or Failed.
type GangLockGroup struct {
	Namespace      string                 `json:"namespace,omitempty"`
	Kind           string                 `json:"kind"` // JobSet | LeaderWorkerSet | KueueWorkload | TPUSlice | StatefulSet | Job
	Name           string                 `json:"name"`
	AccelKind      engine.AcceleratorKind `json:"accelKind,omitempty"`
	HeldDevices    int64                  `json:"heldDevices"`
	PendingDevices int64                  `json:"pendingDevices,omitempty"`
	HeldPods       []string               `json:"heldPods,omitempty"`
	PendingPods    []string               `json:"pendingPods,omitempty"`
	FailedPods     []string               `json:"failedPods,omitempty"`
	MaxPendingAge  time.Duration          `json:"maxPendingAge,omitempty"`
	Reason         string                 `json:"reason,omitempty"`
}

// CollectTierAAcceleratorSignals computes pure-Go Tier-A fleet inventory, GKE TPU slice health,
// Dynamic Slicing partitions, and gang-lock waste from Nodes and Pods. When cluster-scoped
// Nodes listing returns engine.ErrForbidden, it degrades cleanly to namespace Pod accounting
// with a scrubbed RBAC note in DegradedSources.
func CollectTierAAcceleratorSignals(
	ctx context.Context,
	reader engine.ClusterReader,
	scrubber *redact.Scrubber,
	q engine.AcceleratorSignalsQuery,
) (*engine.AcceleratorSignals, error) {
	if reader == nil {
		return nil, fmt.Errorf("cluster reader is nil")
	}

	var (
		nodes         []engine.ResourceDoc
		nodeForbidden bool
	)
	nodeDocs, nodeErr := reader.List(ctx, engine.GVRNodes, engine.ListOptions{})
	if nodeErr != nil {
		if errors.Is(nodeErr, engine.ErrForbidden) {
			nodeForbidden = true
		} else {
			return nil, fmt.Errorf("list nodes: %w", nodeErr)
		}
	} else {
		nodes = nodeDocs
	}

	pods, podErr := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: q.Namespace})
	if podErr != nil {
		return nil, fmt.Errorf("list pods: %w", podErr)
	}

	sig := BuildTierAAcceleratorSignals(nodes, pods, q, time.Now().UTC())
	if nodeForbidden {
		note := scrubTextLine(scrubber, "cluster-scoped nodes list RBAC forbidden; showing namespace pod-level accelerator demand only")
		sig.DegradedSources = appendUniqueString(sig.DegradedSources, note)
		sort.Strings(sig.DegradedSources)
	}
	return sig, nil
}

// BuildTierAAcceleratorSignals computes pure-Go Tier-A accelerator signals over Nodes and Pods,
// reusing pkg/engine TPU topology and Dynamic Slicing helpers without any network or k8s.io calls.
func BuildTierAAcceleratorSignals(
	nodes []engine.ResourceDoc,
	pods []engine.ResourceDoc,
	q engine.AcceleratorSignalsQuery,
	now time.Time,
) *engine.AcceleratorSignals {
	if now.IsZero() {
		now = time.Now().UTC()
	}

	scopedPods := filterPodsForAccelQuery(pods, q)
	scopedNodes := filterNodesForAccelQuery(nodes, scopedPods, q)

	sig := &engine.AcceleratorSignals{
		Timestamp: now,
		Namespace: strings.TrimSpace(q.Namespace),
		Source:    "control-plane-only",
	}

	byKind := make(map[engine.AcceleratorKind]*engine.AcceleratorKindTotals)
	modelSets := make(map[engine.AcceleratorKind]map[string]bool)
	ensureKind := func(k engine.AcceleratorKind) *engine.AcceleratorKindTotals {
		t, ok := byKind[k]
		if !ok {
			t = &engine.AcceleratorKindTotals{}
			byKind[k] = t
		}
		return t
	}
	addModel := func(k engine.AcceleratorKind, model string) {
		m := strings.TrimSpace(model)
		if m == "" {
			return
		}
		if modelSets[k] == nil {
			modelSets[k] = make(map[string]bool)
		}
		modelSets[k][m] = true
	}

	type nodeKindKey struct {
		node string
		kind engine.AcceleratorKind
	}
	nodeSummaries := make([]engine.AcceleratorNodeSummary, 0)
	nodeIndex := make(map[nodeKindKey]int)

	for _, n := range scopedNodes {
		extracted := extractNodeAcceleratorSummaries(n)
		for _, ns := range extracted {
			if q.Kind != "" && ns.Kind != q.Kind {
				continue
			}
			key := nodeKindKey{node: ns.Name, kind: ns.Kind}
			nodeIndex[key] = len(nodeSummaries)
			nodeSummaries = append(nodeSummaries, ns)

			kt := ensureKind(ns.Kind)
			kt.Capacity += ns.Capacity
			kt.Allocatable += ns.Allocatable
			unhealthy := nodeUnhealthyCapacity(ns)
			kt.Unhealthy += unhealthy
			addModel(ns.Kind, ns.Model)

			sig.Summary.TotalCapacity += ns.Capacity
			sig.Summary.TotalAllocatable += ns.Allocatable
			sig.Summary.UnhealthyCapacity += unhealthy
		}
	}

	// Account active scheduled/running and unscheduled pending pod accelerator requests.
	for _, p := range scopedPods {
		phase := podPhase(p)
		if phase == "Succeeded" || phase == "Failed" {
			continue
		}
		demand := ExtractPodAcceleratorRequests(p)
		if demand.TotalDevices() == 0 {
			continue
		}
		nodeName := podNodeName(p)
		isPendingUnscheduled := phase == "Pending" && nodeName == ""

		for k, qty := range demand.ByKind {
			if qty <= 0 {
				continue
			}
			if q.Kind != "" && k != q.Kind {
				continue
			}
			kt := ensureKind(k)
			if isPendingUnscheduled {
				kt.Pending += qty
				sig.Summary.PendingRequested += qty
				continue
			}
			kt.Requested += qty
			sig.Summary.TotalRequested += qty
			if nodeName != "" {
				if idx, ok := nodeIndex[nodeKindKey{node: nodeName, kind: k}]; ok {
					nodeSummaries[idx].Requested += qty
				}
			}
		}
	}

	// Sort node summaries deterministically and compute idle allocatable capacity.
	sort.Slice(nodeSummaries, func(i, j int) bool {
		if nodeSummaries[i].Name != nodeSummaries[j].Name {
			return nodeSummaries[i].Name < nodeSummaries[j].Name
		}
		return nodeSummaries[i].Kind < nodeSummaries[j].Kind
	})
	for _, ns := range nodeSummaries {
		if idle := ns.Allocatable - ns.Requested; idle > 0 {
			sig.Summary.IdleAllocatable += idle
		}
	}
	sig.Nodes = nodeSummaries

	// Build TPU slice rollups using shared pkg/engine topology & Dynamic Slicing helpers.
	sig.TPUSlices = engine.BuildTPUSliceSummaries(sig.Nodes)
	for _, sl := range sig.TPUSlices {
		switch sl.Status {
		case "HEALTHY":
			sig.Summary.HealthySlices++
		case "INCOMPLETE":
			sig.Summary.IncompleteSlices++
		default:
			sig.Summary.DegradedSlices++
		}
	}

	// Calculate gang-lock waste across gang-scheduled AI workloads.
	gangGroups := DetectGangLockWaste(scopedPods, now, DefaultGangLockPendingThreshold)
	for _, g := range gangGroups {
		if q.Kind != "" && g.AccelKind != q.Kind {
			continue
		}
		sig.Summary.GangLockWastedDevices += g.HeldDevices
	}

	if len(byKind) > 0 {
		sig.Summary.ByKind = make(map[engine.AcceleratorKind]engine.AcceleratorKindTotals, len(byKind))
		for k, t := range byKind {
			if ms := modelSets[k]; len(ms) > 0 {
				models := make([]string, 0, len(ms))
				for m := range ms {
					models = append(models, m)
				}
				sort.Strings(models)
				t.Models = models
			}
			sig.Summary.ByKind[k] = *t
		}
	}

	sig.Summary.UtilizationAvailable = false
	sig.Detected = len(sig.Nodes) > 0 ||
		sig.Summary.TotalRequested > 0 ||
		sig.Summary.PendingRequested > 0 ||
		len(sig.TPUSlices) > 0
	return sig
}

// DetectGangLockWaste identifies gang-scheduled AI workloads (JobSet, LeaderWorkerSet,
// Kueue Workload, GKE TPU slice, StatefulSet, Job) where active pods hold accelerators
// while sibling pods have remained Pending >= minPendingAge or Failed.
func DetectGangLockWaste(pods []engine.ResourceDoc, now time.Time, minPendingAge time.Duration) []GangLockGroup {
	if len(pods) == 0 {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if minPendingAge <= 0 {
		minPendingAge = DefaultGangLockPendingThreshold
	}

	type gangAcc struct {
		group     GangLockGroup
		kindCount map[engine.AcceleratorKind]int64
	}
	groups := make(map[string]*gangAcc)

	for _, p := range pods {
		gKind, gName, gSubKey := podGangIdentity(p)
		if gKind == "" || gName == "" {
			continue
		}
		demand := ExtractPodAcceleratorRequests(p)
		totalDev := demand.TotalDevices()
		if totalDev <= 0 && len(demand.ResourceClaims) == 0 {
			continue
		}

		ns := strings.TrimSpace(p.Ref.Namespace)
		key := ns + "|" + gKind + "|" + gName + "|" + gSubKey
		acc, ok := groups[key]
		if !ok {
			acc = &gangAcc{
				group: GangLockGroup{
					Namespace: ns,
					Kind:      gKind,
					Name:      gName,
				},
				kindCount: make(map[engine.AcceleratorKind]int64),
			}
			groups[key] = acc
		}
		for k, qty := range demand.ByKind {
			acc.kindCount[k] += qty
		}

		phase := podPhase(p)
		nodeName := podNodeName(p)
		switch {
		case phase == "Succeeded":
			continue
		case phase == "Failed":
			acc.group.FailedPods = append(acc.group.FailedPods, p.Ref.Name)
		case phase == "Pending" && nodeName == "":
			age, hasAge := podPendingAge(p, now)
			if hasAge && age >= minPendingAge {
				acc.group.PendingPods = append(acc.group.PendingPods, p.Ref.Name)
				acc.group.PendingDevices += totalDev
				if age > acc.group.MaxPendingAge {
					acc.group.MaxPendingAge = age
				}
			}
		default:
			if totalDev > 0 {
				acc.group.HeldDevices += totalDev
				acc.group.HeldPods = append(acc.group.HeldPods, p.Ref.Name)
			}
		}
	}

	var out []GangLockGroup
	for _, acc := range groups {
		g := acc.group
		if g.HeldDevices <= 0 || (len(g.PendingPods) == 0 && len(g.FailedPods) == 0) {
			continue
		}
		g.AccelKind = dominantAcceleratorKind(acc.kindCount)
		sort.Strings(g.HeldPods)
		sort.Strings(g.PendingPods)
		sort.Strings(g.FailedPods)
		switch {
		case len(g.PendingPods) > 0 && len(g.FailedPods) > 0:
			g.Reason = fmt.Sprintf("%d pod(s) holding %d device(s) while %d sibling(s) Pending >= %s and %d Failed",
				len(g.HeldPods), g.HeldDevices, len(g.PendingPods), minPendingAge.Round(time.Second), len(g.FailedPods))
		case len(g.PendingPods) > 0:
			g.Reason = fmt.Sprintf("%d pod(s) holding %d device(s) while %d sibling(s) Pending >= %s",
				len(g.HeldPods), g.HeldDevices, len(g.PendingPods), minPendingAge.Round(time.Second))
		default:
			g.Reason = fmt.Sprintf("%d pod(s) holding %d device(s) while %d sibling(s) Failed",
				len(g.HeldPods), g.HeldDevices, len(g.FailedPods))
		}
		out = append(out, g)
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].HeldDevices != out[j].HeldDevices {
			return out[i].HeldDevices > out[j].HeldDevices
		}
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// ExtractPodAcceleratorRequests calculates effective Kubernetes accelerator requests
// (handling regular containers, sidecar initContainers, sequential initContainers, and DRA resourceClaims).
func ExtractPodAcceleratorRequests(pod engine.ResourceDoc) PodAcceleratorDemand {
	var demand PodAcceleratorDemand
	spec, ok := pod.Raw["spec"].(map[string]any)
	if !ok {
		return demand
	}

	regByKind := make(map[engine.AcceleratorKind]int64)
	regMIG := make(map[string]int64)

	addContainer := func(cm map[string]any, targetKind map[engine.AcceleratorKind]int64, targetMIG map[string]int64) {
		kCounts, mCounts := extractContainerAccelResources(cm)
		for k, v := range kCounts {
			targetKind[k] += v
		}
		for p, v := range mCounts {
			targetMIG[p] += v
		}
	}

	if containers, ok := spec["containers"].([]any); ok {
		for _, item := range containers {
			if cm, ok := item.(map[string]any); ok {
				addContainer(cm, regByKind, regMIG)
			}
		}
	}

	initMaxKind := make(map[engine.AcceleratorKind]int64)
	initMaxMIG := make(map[string]int64)
	if initContainers, ok := spec["initContainers"].([]any); ok {
		for _, item := range initContainers {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			// Sidecar initContainers (restartPolicy: Always) run concurrently with app containers.
			if strings.EqualFold(strings.TrimSpace(stringField(cm["restartPolicy"])), "Always") {
				addContainer(cm, regByKind, regMIG)
				continue
			}
			kCounts, mCounts := extractContainerAccelResources(cm)
			for k, v := range kCounts {
				if v > initMaxKind[k] {
					initMaxKind[k] = v
				}
			}
			for p, v := range mCounts {
				if v > initMaxMIG[p] {
					initMaxMIG[p] = v
				}
			}
		}
	}

	for k, v := range initMaxKind {
		if v > regByKind[k] {
			regByKind[k] = v
		}
	}
	for p, v := range initMaxMIG {
		if v > regMIG[p] {
			regMIG[p] = v
		}
	}

	if len(regByKind) > 0 {
		demand.ByKind = regByKind
	}
	if len(regMIG) > 0 {
		demand.MIGProfiles = regMIG
	}

	if claims, ok := spec["resourceClaims"].([]any); ok && len(claims) > 0 {
		seen := make(map[string]bool, len(claims))
		for _, item := range claims {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			claimName := strings.TrimSpace(stringField(cm["resourceClaimName"]))
			if claimName == "" {
				claimName = strings.TrimSpace(stringField(cm["resourceClaimTemplateName"]))
			}
			if claimName == "" {
				claimName = strings.TrimSpace(stringField(cm["name"]))
			}
			if claimName != "" && !seen[claimName] {
				seen[claimName] = true
				demand.ResourceClaims = append(demand.ResourceClaims, claimName)
			}
		}
		sort.Strings(demand.ResourceClaims)
	}

	return demand
}

// IsAcceleratorPod reports whether pod requests any supported extended accelerator resource or DRA claim.
func IsAcceleratorPod(pod engine.ResourceDoc) bool {
	return ExtractPodAcceleratorRequests(pod).HasAccelerators()
}

// IsAcceleratorNode reports whether node advertises any supported extended accelerator capacity or allocatable count.
func IsAcceleratorNode(node engine.ResourceDoc) bool {
	return len(extractNodeAcceleratorSummaries(node)) > 0
}

func extractContainerAccelResources(cm map[string]any) (map[engine.AcceleratorKind]int64, map[string]int64) {
	res, ok := cm["resources"].(map[string]any)
	if !ok {
		return nil, nil
	}
	reqMap, _ := res["requests"].(map[string]any)
	limMap, _ := res["limits"].(map[string]any)
	if len(reqMap) == 0 && len(limMap) == 0 {
		return nil, nil
	}

	// Extended accelerator resources use max(requests[k], limits[k]) to support limits-only specs.
	byKey := make(map[string]int64)
	for k, v := range reqMap {
		if _, _, isAccel := engine.AcceleratorResourceNameKind(k); isAccel {
			if n := parseAccelQuantity(v); n > byKey[k] {
				byKey[k] = n
			}
		}
	}
	for k, v := range limMap {
		if _, _, isAccel := engine.AcceleratorResourceNameKind(k); isAccel {
			if n := parseAccelQuantity(v); n > byKey[k] {
				byKey[k] = n
			}
		}
	}
	if len(byKey) == 0 {
		return nil, nil
	}

	byKind := make(map[engine.AcceleratorKind]int64)
	mig := make(map[string]int64)
	for resName, qty := range byKey {
		if qty <= 0 {
			continue
		}
		kind, migProfile, ok := engine.AcceleratorResourceNameKind(resName)
		if !ok {
			continue
		}
		byKind[kind] += qty
		if migProfile != "" {
			mig[migProfile] += qty
		}
	}
	return byKind, mig
}

func extractNodeAcceleratorSummaries(node engine.ResourceDoc) []engine.AcceleratorNodeSummary {
	status, ok := node.Raw["status"].(map[string]any)
	if !ok {
		return nil
	}
	capMap, _ := status["capacity"].(map[string]any)
	allocMap, hasAllocMap := status["allocatable"].(map[string]any)
	if len(capMap) == 0 && len(allocMap) == 0 {
		return nil
	}

	type kindAcc struct {
		cap   int64
		alloc int64
		mig   map[string]int64
	}
	perKind := make(map[engine.AcceleratorKind]*kindAcc)
	ensure := func(k engine.AcceleratorKind) *kindAcc {
		a, ok := perKind[k]
		if !ok {
			a = &kindAcc{}
			perKind[k] = a
		}
		return a
	}

	seenKeys := make(map[string]bool)
	for k := range capMap {
		seenKeys[k] = true
	}
	for k := range allocMap {
		seenKeys[k] = true
	}

	for resName := range seenKeys {
		kind, migProfile, isAccel := engine.AcceleratorResourceNameKind(resName)
		if !isAccel {
			continue
		}
		capQty := parseAccelQuantity(capMap[resName])
		var allocQty int64
		if hasAllocMap {
			allocQty = parseAccelQuantity(allocMap[resName])
		} else {
			allocQty = capQty
		}
		if capQty <= 0 && allocQty <= 0 {
			continue
		}
		a := ensure(kind)
		a.cap += capQty
		a.alloc += allocQty
		if migProfile != "" && capQty > 0 {
			if a.mig == nil {
				a.mig = make(map[string]int64)
			}
			a.mig[migProfile] += capQty
		}
	}
	if len(perKind) == 0 {
		return nil
	}

	labels := docLabels(node)
	annotations := docAnnotations(node)
	zone := firstNonEmpty(labels["topology.kubernetes.io/zone"], labels["failure-domain.beta.kubernetes.io/zone"])
	machineType := firstNonEmpty(labels["node.kubernetes.io/instance-type"], labels["beta.kubernetes.io/instance-type"])
	provReq := firstNonEmpty(
		labels["autoscaling.gke.io/provisioning-request"],
		labels["cloud.google.com/gke-provisioning-request"],
		labels["autoscaling.x-k8s.io/provisioning-request"],
	)
	ready, tpuUnhealthy, spotPreempting := inspectNodeConditions(node, labels, annotations)
	unschedulable := false
	if spec, ok := node.Raw["spec"].(map[string]any); ok {
		if u, ok := spec["unschedulable"].(bool); ok {
			unschedulable = u
		}
	}

	out := make([]engine.AcceleratorNodeSummary, 0, len(perKind))
	for kind, a := range perKind {
		ns := engine.AcceleratorNodeSummary{
			Name:                node.Ref.Name,
			Zone:                zone,
			Kind:                kind,
			Model:               resolveNodeAccelModel(kind, labels),
			MachineType:         machineType,
			ProvisioningRequest: provReq,
			MIGProfiles:         a.mig,
			Capacity:            a.cap,
			Allocatable:         a.alloc,
			Ready:               ready,
			SpotPreempting:      spotPreempting,
		}
		if kind == engine.AccelGoogleTPU {
			ns.TPUSlice = firstNonEmpty(labels["cloud.google.com/gke-tpu-slice"], labels["cloud.google.com/gke-tpu-slice-name"])
			ns.TPUTopology = strings.TrimSpace(labels["cloud.google.com/gke-tpu-topology"])
			ns.TPUWorkerID = strings.TrimSpace(labels["cloud.google.com/gke-tpu-worker-id"])
			ns.TPUUnhealthy = tpuUnhealthy
			ns.DynamicPartitions = engine.ParseTPUDynamicPartitions(node.Ref.Name, labels)
		}
		var healthParts []string
		for _, part := range ns.DynamicPartitions {
			if strings.EqualFold(part.State, "DEGRADED") {
				healthParts = append(healthParts, fmt.Sprintf("part:%s=DEGRADED", part.Shape))
			}
		}
		if unschedulable {
			healthParts = append(healthParts, "Cordoned")
		}
		if ns.Capacity > ns.Allocatable {
			healthParts = append(healthParts, fmt.Sprintf("%d/%d offline", ns.Capacity-ns.Allocatable, ns.Capacity))
		}
		if len(healthParts) > 0 {
			ns.HealthSummary = strings.Join(healthParts, ", ")
		}
		out = append(out, ns)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

func resolveNodeAccelModel(kind engine.AcceleratorKind, labels map[string]string) string {
	switch kind {
	case engine.AccelNVIDIAGPU, engine.AccelNVIDIAMIG:
		return firstNonEmpty(
			labels["nvidia.com/gpu.product"],
			labels["cloud.google.com/gke-accelerator"],
			labels["gpu.nvidia.com/class"],
			labels["accelerator"],
		)
	case engine.AccelAMDGPU:
		return firstNonEmpty(
			labels["amd.com/gpu.product-name"],
			labels["beta.amd.com/gpu.product-name"],
			labels["amd.com/gpu.family"],
		)
	case engine.AccelGoogleTPU:
		return firstNonEmpty(
			labels["cloud.google.com/gke-tpu-accelerator"],
			labels["cloud.google.com/gke-accelerator"],
		)
	case engine.AccelGaudi:
		return firstNonEmpty(
			labels["habana.ai/gaudi.model"],
			labels["node.kubernetes.io/instance-type"],
		)
	default:
		return ""
	}
}

func inspectNodeConditions(node engine.ResourceDoc, labels, annotations map[string]string) (ready, tpuUnhealthy, spotPreempting bool) {
	ready = true
	sawReady := false
	if status, ok := node.Raw["status"].(map[string]any); ok {
		if conds, ok := status["conditions"].([]any); ok {
			for _, item := range conds {
				cm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				ctype := strings.TrimSpace(stringField(cm["type"]))
				cstatus := strings.TrimSpace(stringField(cm["status"]))
				creason := strings.ToLower(strings.TrimSpace(stringField(cm["reason"])))
				cmsg := strings.ToLower(strings.TrimSpace(stringField(cm["message"])))
				switch {
				case strings.EqualFold(ctype, "Ready"):
					sawReady = true
					ready = strings.EqualFold(cstatus, "True")
				case strings.EqualFold(ctype, "TPUUnhealthy"):
					if strings.EqualFold(cstatus, "True") {
						tpuUnhealthy = true
					}
				case strings.EqualFold(ctype, "TerminationNotice") ||
					strings.EqualFold(ctype, "SpotTermination") ||
					strings.EqualFold(ctype, "Preempting"):
					if strings.EqualFold(cstatus, "True") {
						spotPreempting = true
					}
				}
				if strings.EqualFold(cstatus, "True") &&
					(strings.Contains(creason, "terminationnotice") ||
						strings.Contains(creason, "preempt") ||
						strings.Contains(cmsg, "spot termination")) {
					spotPreempting = true
				}
			}
		}
	}
	if !sawReady && tpuUnhealthy {
		ready = false
	}
	if strings.TrimSpace(annotations["cloud.google.com/gke-spot-termination-notice"]) != "" ||
		strings.TrimSpace(labels["cloud.google.com/gke-spot-termination"]) != "" {
		spotPreempting = true
	}
	if spec, ok := node.Raw["spec"].(map[string]any); ok {
		if taints, ok := spec["taints"].([]any); ok {
			for _, item := range taints {
				tm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				key := strings.TrimSpace(stringField(tm["key"]))
				if strings.Contains(strings.ToLower(key), "spot-termination") ||
					strings.Contains(strings.ToLower(key), "preemption") {
					spotPreempting = true
				}
			}
		}
	}
	return ready, tpuUnhealthy, spotPreempting
}

func nodeUnhealthyCapacity(n engine.AcceleratorNodeSummary) int64 {
	if !n.Ready || n.TPUUnhealthy || n.SpotPreempting {
		return n.Capacity
	}
	if n.Capacity > n.Allocatable {
		return n.Capacity - n.Allocatable
	}
	return 0
}

func filterPodsForAccelQuery(pods []engine.ResourceDoc, q engine.AcceleratorSignalsQuery) []engine.ResourceDoc {
	if len(pods) == 0 {
		return nil
	}
	nsFilter := strings.TrimSpace(q.Namespace)
	workload := strings.TrimSpace(q.Workload)
	podSet := toStringSet(q.PodNames)

	out := make([]engine.ResourceDoc, 0, len(pods))
	for _, p := range pods {
		if nsFilter != "" && p.Ref.Namespace != nsFilter {
			continue
		}
		if len(podSet) > 0 {
			if !podSet[p.Ref.Name] {
				continue
			}
			out = append(out, p)
			continue
		}
		if workload != "" && !podMatchesWorkloadName(p, workload) {
			continue
		}
		out = append(out, p)
	}
	return out
}

func filterNodesForAccelQuery(nodes, scopedPods []engine.ResourceDoc, q engine.AcceleratorSignalsQuery) []engine.ResourceDoc {
	if len(nodes) == 0 {
		return nil
	}
	if len(q.NodeNames) > 0 {
		nodeSet := toStringSet(q.NodeNames)
		out := make([]engine.ResourceDoc, 0, len(nodeSet))
		for _, n := range nodes {
			if nodeSet[n.Ref.Name] {
				out = append(out, n)
			}
		}
		return out
	}
	if len(q.PodNames) > 0 || strings.TrimSpace(q.Workload) != "" {
		podNodes := make(map[string]bool)
		for _, p := range scopedPods {
			if nn := podNodeName(p); nn != "" {
				podNodes[nn] = true
			}
		}
		if len(podNodes) == 0 {
			return nil
		}
		out := make([]engine.ResourceDoc, 0, len(podNodes))
		for _, n := range nodes {
			if podNodes[n.Ref.Name] {
				out = append(out, n)
			}
		}
		return out
	}
	return nodes
}

func podMatchesWorkloadName(p engine.ResourceDoc, workload string) bool {
	if p.Ref.Name == workload || strings.HasPrefix(p.Ref.Name, workload+"-") {
		return true
	}
	labels := docLabels(p)
	for _, key := range []string{
		"app",
		"app.kubernetes.io/name",
		"jobset.sigs.k8s.io/jobset-name",
		"leaderworkerset.sigs.k8s.io/name",
		"batch.kubernetes.io/job-name",
		"job-name",
	} {
		if labels[key] == workload {
			return true
		}
	}
	for _, ref := range p.OwnerRefs {
		if ref.Name == workload {
			return true
		}
	}
	return false
}

func podGangIdentity(p engine.ResourceDoc) (kind, name, subKey string) {
	labels := docLabels(p)
	if v := strings.TrimSpace(labels["jobset.sigs.k8s.io/jobset-name"]); v != "" {
		return "JobSet", v, ""
	}
	if v := strings.TrimSpace(labels["leaderworkerset.sigs.k8s.io/name"]); v != "" {
		return "LeaderWorkerSet", v, strings.TrimSpace(labels["leaderworkerset.sigs.k8s.io/group-index"])
	}
	if v := firstNonEmpty(
		labels["kueue.x-k8s.io/workload-name"],
		labels["kueue.x-k8s.io/pod-group-name"],
		labels["pod-group.scheduling.sigs.k8s.io/name"],
	); v != "" {
		return "KueueWorkload", v, ""
	}
	if v := strings.TrimSpace(labels["cloud.google.com/gke-tpu-slice"]); v != "" {
		return "TPUSlice", v, ""
	}
	for _, ref := range p.OwnerRefs {
		switch ref.Kind {
		case "StatefulSet":
			if strings.TrimSpace(ref.Name) != "" {
				return "StatefulSet", strings.TrimSpace(ref.Name), ""
			}
		case "Job":
			if strings.TrimSpace(ref.Name) != "" {
				return "Job", strings.TrimSpace(ref.Name), ""
			}
		}
	}
	if v := firstNonEmpty(labels["batch.kubernetes.io/job-name"], labels["job-name"]); v != "" {
		return "Job", v, ""
	}
	return "", "", ""
}

func podPendingAge(p engine.ResourceDoc, now time.Time) (time.Duration, bool) {
	if status, ok := p.Raw["status"].(map[string]any); ok {
		if conds, ok := status["conditions"].([]any); ok {
			for _, item := range conds {
				cm, ok := item.(map[string]any)
				if !ok {
					continue
				}
				if strings.EqualFold(strings.TrimSpace(stringField(cm["type"])), "PodScheduled") &&
					strings.EqualFold(strings.TrimSpace(stringField(cm["status"])), "False") {
					if ts, present, valid := parseK8sTimestamp(cm["lastTransitionTime"]); present && valid && !ts.IsZero() {
						return max(0, now.Sub(ts)), true
					}
				}
			}
		}
		if ts, present, valid := parseK8sTimestamp(status["startTime"]); present && valid && !ts.IsZero() {
			return max(0, now.Sub(ts)), true
		}
	}
	if created := engine.EffectiveCreatedAt(p); !created.IsZero() {
		return max(0, now.Sub(created)), true
	}
	return 0, false
}

func dominantAcceleratorKind(counts map[engine.AcceleratorKind]int64) engine.AcceleratorKind {
	var (
		bestKind engine.AcceleratorKind
		bestQty  int64
	)
	for k, qty := range counts {
		if qty > bestQty || (qty == bestQty && (bestKind == "" || k < bestKind)) {
			bestKind = k
			bestQty = qty
		}
	}
	return bestKind
}

func parseAccelQuantity(v any) int64 {
	switch n := v.(type) {
	case int:
		if n > 0 {
			return int64(n)
		}
	case int32:
		if n > 0 {
			return int64(n)
		}
	case int64:
		if n > 0 {
			return n
		}
	case float64:
		if n > 0 {
			return int64(n)
		}
	case string:
		s := strings.TrimSpace(n)
		if s == "" {
			return 0
		}
		if i, err := strconv.ParseInt(s, 10, 64); err == nil && i > 0 {
			return i
		}
	}
	return 0
}

func podPhase(p engine.ResourceDoc) string {
	status, _ := p.Raw["status"].(map[string]any)
	return strings.TrimSpace(stringField(status["phase"]))
}

func podNodeName(p engine.ResourceDoc) string {
	spec, _ := p.Raw["spec"].(map[string]any)
	return strings.TrimSpace(stringField(spec["nodeName"]))
}

func docLabels(doc engine.ResourceDoc) map[string]string {
	if len(doc.Labels) > 0 {
		return doc.Labels
	}
	if meta, ok := doc.Raw["metadata"].(map[string]any); ok {
		return stringMap(meta["labels"])
	}
	return nil
}

func docAnnotations(doc engine.ResourceDoc) map[string]string {
	if len(doc.Annotations) > 0 {
		return doc.Annotations
	}
	if meta, ok := doc.Raw["metadata"].(map[string]any); ok {
		return stringMap(meta["annotations"])
	}
	return nil
}

func toStringSet(items []string) map[string]bool {
	if len(items) == 0 {
		return nil
	}
	set := make(map[string]bool, len(items))
	for _, s := range items {
		if trimmed := strings.TrimSpace(s); trimmed != "" {
			set[trimmed] = true
		}
	}
	return set
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func scrubTextLine(scrubber *redact.Scrubber, raw string) string {
	if raw == "" {
		return ""
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	return scrubber.ScrubInlineKV(scrubber.ScrubText(redact.SanitizeURLsInText(raw)))
}
