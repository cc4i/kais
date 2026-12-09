package k8s

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	accelCapsTTL          = 60 * time.Second
	accelSignalsCacheTTL  = 2 * time.Second
	maxAccelSignalsCache  = 16
	maxAccelScrapeTargets = 8
	maxAccelScrapeConc    = 4
	accelPerPodTimeout    = 2 * time.Second
	accelTotalBudget      = 5 * time.Second
	maxAccelMetricsBytes  = int64(2 << 20) // 2 MiB hard streaming cap
	maxAccelDegradedNotes = 8

	accelGMPFallbackHint = "pods/proxy denied (Autopilot/RBAC); configure MCPPresetPrometheus for GMP metrics (kubernetes.io/container/accelerator/*, kubernetes.io/node/accelerator/duty_cycle, DCGM_FI_DEV_*)"
)

type accelHardwareCaps struct {
	nvidiaGPU    bool
	googleTPU    bool
	amdGPU       bool
	dcgmExporter bool
}

type accelSFCall struct {
	done chan struct{}
	sig  *engine.AcceleratorSignals
	err  error
}

type accelCacheEntry struct {
	sig     *engine.AcceleratorSignals
	expires time.Time
}

func (d *DirectReader) mergeAccelCapabilities(caps *engine.ServerCapabilities) {
	if d == nil || caps == nil {
		return
	}
	now := time.Now()
	d.accelCapsMu.RLock()
	valid := !d.accelCapsExpiry.IsZero() && now.Before(d.accelCapsExpiry)
	hw := d.accelCapsCached
	d.accelCapsMu.RUnlock()
	if !valid {
		return
	}
	caps.NVIDIAGPU = caps.NVIDIAGPU || hw.nvidiaGPU
	caps.GoogleTPU = caps.GoogleTPU || hw.googleTPU
	caps.AMDGPU = caps.AMDGPU || hw.amdGPU
	caps.DCGMExporter = caps.DCGMExporter || hw.dcgmExporter
}

func (d *DirectReader) recordAccelCapabilities(hw accelHardwareCaps, fullClusterScan bool) {
	if d == nil {
		return
	}
	now := time.Now()
	d.accelCapsMu.Lock()
	if !fullClusterScan && !d.accelCapsExpiry.IsZero() && now.Before(d.accelCapsExpiry) {
		hw.nvidiaGPU = hw.nvidiaGPU || d.accelCapsCached.nvidiaGPU
		hw.googleTPU = hw.googleTPU || d.accelCapsCached.googleTPU
		hw.amdGPU = hw.amdGPU || d.accelCapsCached.amdGPU
		hw.dcgmExporter = hw.dcgmExporter || d.accelCapsCached.dcgmExporter
	}
	d.accelCapsCached = hw
	d.accelCapsExpiry = now.Add(accelCapsTTL)
	d.accelCapsMu.Unlock()
}

func accelSignalsCacheKey(ctxName string, q engine.AcceleratorSignalsQuery) string {
	nodes := slices.Clone(q.NodeNames)
	pods := slices.Clone(q.PodNames)
	sort.Strings(nodes)
	sort.Strings(pods)
	tierB := "0"
	if q.IncludeTierB {
		tierB = "1"
	}
	return ctxName + "|" + strings.TrimSpace(q.Namespace) + "|" + string(q.Kind) + "|" +
		strings.TrimSpace(q.Workload) + "|" + tierB + "|" +
		strings.Join(nodes, ",") + "|" + strings.Join(pods, ",")
}

// AcceleratorSignals collects Tier-A control-plane inventory across NVIDIA GPU/MIG, AMD ROCm,
// GKE Cloud TPU (single/multi-host slices & Dynamic Slicing), plus optional bounded Tier-B
// pods/proxy Prometheus telemetry with single-flight coalescing and honest Tier-C GMP fallback.
func (d *DirectReader) AcceleratorSignals(ctx context.Context, q engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if d == nil {
		return &engine.AcceleratorSignals{
			Detected:        false,
			Timestamp:       time.Now().UTC(),
			Namespace:       strings.TrimSpace(q.Namespace),
			Source:          "control-plane-only",
			DegradedSources: []string{"direct reader unavailable"},
		}, nil
	}

	key := accelSignalsCacheKey(d.contextName, q)
	now := time.Now()

	d.accelCacheMu.Lock()
	if d.accelCache == nil {
		d.accelCache = make(map[string]accelCacheEntry)
	}
	if d.accelInflight == nil {
		d.accelInflight = make(map[string]*accelSFCall)
	}
	if entry, ok := d.accelCache[key]; ok && now.Before(entry.expires) {
		cached := entry.sig
		d.accelCacheMu.Unlock()
		return engine.CloneAcceleratorSignals(cached), nil
	}
	if call, ok := d.accelInflight[key]; ok {
		d.accelCacheMu.Unlock()
		select {
		case <-call.done:
			if call.err != nil {
				return nil, call.err
			}
			return engine.CloneAcceleratorSignals(call.sig), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	call := &accelSFCall{done: make(chan struct{})}
	d.accelInflight[key] = call
	d.accelCacheMu.Unlock()

	sig, err := d.collectAcceleratorSignals(ctx, q)

	d.accelCacheMu.Lock()
	call.sig = sig
	call.err = err
	delete(d.accelInflight, key)
	if err == nil && sig != nil {
		evictAccelCacheIfFull(d.accelCache, time.Now())
		d.accelCache[key] = accelCacheEntry{
			sig:     sig,
			expires: time.Now().Add(accelSignalsCacheTTL),
		}
	}
	close(call.done)
	d.accelCacheMu.Unlock()

	if err != nil {
		return nil, err
	}
	return engine.CloneAcceleratorSignals(sig), nil
}

func evictAccelCacheIfFull(cache map[string]accelCacheEntry, now time.Time) {
	if len(cache) < maxAccelSignalsCache {
		return
	}
	for k, e := range cache {
		if !now.Before(e.expires) {
			delete(cache, k)
		}
	}
	if len(cache) < maxAccelSignalsCache {
		return
	}
	var oldestKey string
	var oldestExp time.Time
	first := true
	for k, e := range cache {
		if first || e.expires.Before(oldestExp) {
			oldestKey = k
			oldestExp = e.expires
			first = false
		}
	}
	if !first {
		delete(cache, oldestKey)
	}
}

func (d *DirectReader) collectAcceleratorSignals(ctx context.Context, q engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	ns := strings.TrimSpace(q.Namespace)
	workload := strings.TrimSpace(q.Workload)
	out := &engine.AcceleratorSignals{
		Timestamp: time.Now().UTC(),
		Namespace: ns,
		Source:    "control-plane-only",
	}

	if d.dyn == nil {
		out.DegradedSources = appendDegradedUnique(out.DegradedSources, "dynamic kubernetes client unavailable")
		return out, nil
	}

	var degraded []string
	nodes, nodeErr := d.List(ctx, engine.GVRNodes, engine.ListOptions{})
	if nodeErr != nil {
		if errors.Is(nodeErr, context.Canceled) || errors.Is(nodeErr, context.DeadlineExceeded) {
			return nil, nodeErr
		}
		if errors.Is(nodeErr, engine.ErrForbidden) {
			degraded = appendDegradedUnique(degraded, "cluster-scoped nodes list RBAC forbidden; degraded to pod-level accelerator accounting")
		} else {
			degraded = appendDegradedUnique(degraded, fmt.Sprintf("nodes list unavailable: %s", scrubK8sErrorText(nodeErr.Error())))
		}
	}

	pods, podErr := d.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if podErr != nil {
		if errors.Is(podErr, context.Canceled) || errors.Is(podErr, context.DeadlineExceeded) {
			return nil, podErr
		}
		degraded = appendDegradedUnique(degraded, fmt.Sprintf("pods list unavailable: %s", scrubK8sErrorText(podErr.Error())))
	}

	wantNodes := makeFilterSet(q.NodeNames)
	wantPods := makeFilterSet(q.PodNames)

	filteredPods := make([]engine.ResourceDoc, 0, len(pods))
	matchedPodNodes := make(map[string]bool)
	for _, p := range pods {
		if len(wantPods) > 0 && !wantPods[p.Ref.Name] {
			continue
		}
		if workload != "" && !podMatchesWorkload(p, workload) {
			continue
		}
		filteredPods = append(filteredPods, p)
		if nn := podNodeName(p); nn != "" {
			matchedPodNodes[nn] = true
		}
	}

	effectiveNodes := wantNodes
	if len(effectiveNodes) == 0 && (workload != "" || len(wantPods) > 0) {
		effectiveNodes = matchedPodNodes
	}

	type nodeKindKey struct {
		node string
		kind engine.AcceleratorKind
	}
	nodeMap := make(map[nodeKindKey]*engine.AcceleratorNodeSummary)
	var hw accelHardwareCaps
	modelsByKind := make(map[engine.AcceleratorKind]map[string]bool)

	for _, n := range nodes {
		extracted := extractNodeAcceleratorSummaries(n)
		for _, item := range extracted {
			markHardwareFlag(&hw, item.Kind)
			if q.Kind != "" && item.Kind != q.Kind {
				continue
			}
			if len(effectiveNodes) > 0 && !effectiveNodes[item.Name] {
				continue
			}
			if (workload != "" || len(wantPods) > 0) && len(effectiveNodes) == 0 {
				continue
			}
			cp := item
			nodeMap[nodeKindKey{node: item.Name, kind: item.Kind}] = &cp
			if item.Model != "" {
				if modelsByKind[item.Kind] == nil {
					modelsByKind[item.Kind] = make(map[string]bool)
				}
				modelsByKind[item.Kind][item.Model] = true
			}
		}
	}

	byKind := make(map[engine.AcceleratorKind]engine.AcceleratorKindTotals)
	for _, item := range nodeMap {
		kt := byKind[item.Kind]
		kt.Capacity += item.Capacity
		kt.Allocatable += item.Allocatable
		if !item.Ready || item.TPUUnhealthy {
			kt.Unhealthy += item.Capacity
		} else if item.Capacity > item.Allocatable {
			kt.Unhealthy += item.Capacity - item.Allocatable
		}
		byKind[item.Kind] = kt
	}

	// Accumulate Pod-level accelerator requests (Running/Scheduled vs Pending).
	var tpuPods []engine.ResourceDoc
	var llmCandidatePods []engine.ResourceDoc
	for _, p := range filteredPods {
		phase := podPhase(p)
		if strings.EqualFold(phase, "Succeeded") || strings.EqualFold(phase, "Failed") {
			continue
		}
		reqs := extractPodAcceleratorRequests(p)
		nn := podNodeName(p)
		hasAccelReq := false
		for k, qty := range reqs {
			if qty <= 0 {
				continue
			}
			markHardwareFlag(&hw, k)
			if q.Kind != "" && k != q.Kind {
				continue
			}
			hasAccelReq = true
			kt := byKind[k]
			if strings.EqualFold(phase, "Pending") && nn == "" {
				kt.Pending += qty
			} else {
				kt.Requested += qty
				if nsum := nodeMap[nodeKindKey{node: nn, kind: k}]; nsum != nil {
					nsum.Requested += qty
				}
			}
			byKind[k] = kt
		}

		if strings.EqualFold(phase, "Running") {
			if reqs[engine.AccelGoogleTPU] > 0 && (q.Kind == "" || q.Kind == engine.AccelGoogleTPU) {
				tpuPods = append(tpuPods, p)
			}
			if runtimeName, ok := detectLLMServingPod(p, hasAccelReq); ok && (q.Kind == "" || hasAccelReq) {
				_ = runtimeName
				llmCandidatePods = append(llmCandidatePods, p)
			}
		}
	}

	nodeSummaries := make([]engine.AcceleratorNodeSummary, 0, len(nodeMap))
	for _, item := range nodeMap {
		nodeSummaries = append(nodeSummaries, *item)
	}
	sort.Slice(nodeSummaries, func(i, j int) bool {
		if nodeSummaries[i].Name != nodeSummaries[j].Name {
			return nodeSummaries[i].Name < nodeSummaries[j].Name
		}
		return nodeSummaries[i].Kind < nodeSummaries[j].Kind
	})

	summary := buildFleetSummary(byKind, modelsByKind)
	tpuSlices := engine.BuildTPUSliceSummaries(nodeSummaries)
	rollUpTPUSliceCounts(&summary, tpuSlices)

	out.Detected = len(nodeSummaries) > 0 || summary.TotalRequested > 0 || summary.PendingRequested > 0
	out.Nodes = nodeSummaries
	out.TPUSlices = tpuSlices
	out.Summary = summary

	fullClusterScan := ns == "" && q.Kind == "" && workload == "" && len(q.NodeNames) == 0 && len(q.PodNames) == 0 && nodeErr == nil
	if !out.Detected {
		out.DegradedSources = finalizeDegradedSources(degraded)
		d.recordAccelCapabilities(hw, fullClusterScan)
		return out, nil
	}

	if q.IncludeTierB {
		d.collectTierBTelemetry(ctx, q, effectiveNodes, wantPods, tpuPods, llmCandidatePods, &hw, out, &degraded)
	}

	out.DegradedSources = finalizeDegradedSources(degraded)
	d.recordAccelCapabilities(hw, fullClusterScan && q.IncludeTierB)
	return out, nil
}

func markHardwareFlag(hw *accelHardwareCaps, kind engine.AcceleratorKind) {
	switch kind {
	case engine.AccelNVIDIAGPU, engine.AccelNVIDIAMIG:
		hw.nvidiaGPU = true
	case engine.AccelGoogleTPU:
		hw.googleTPU = true
	case engine.AccelAMDGPU:
		hw.amdGPU = true
	}
}

func buildFleetSummary(byKind map[engine.AcceleratorKind]engine.AcceleratorKindTotals, modelsByKind map[engine.AcceleratorKind]map[string]bool) engine.AcceleratorFleetSummary {
	sum := engine.AcceleratorFleetSummary{}
	if len(byKind) > 0 {
		sum.ByKind = make(map[engine.AcceleratorKind]engine.AcceleratorKindTotals, len(byKind))
	}
	for k, kt := range byKind {
		if mset := modelsByKind[k]; len(mset) > 0 {
			models := make([]string, 0, len(mset))
			for m := range mset {
				models = append(models, m)
			}
			sort.Strings(models)
			kt.Models = models
		}
		sum.ByKind[k] = kt
		sum.TotalCapacity += kt.Capacity
		sum.TotalAllocatable += kt.Allocatable
		sum.TotalRequested += kt.Requested
		sum.PendingRequested += kt.Pending
		sum.UnhealthyCapacity += kt.Unhealthy
	}
	if sum.TotalAllocatable > sum.TotalRequested {
		sum.IdleAllocatable = sum.TotalAllocatable - sum.TotalRequested
	}
	return sum
}

func rollUpTPUSliceCounts(sum *engine.AcceleratorFleetSummary, slices []engine.TPUSliceSummary) {
	sum.HealthySlices = 0
	sum.DegradedSlices = 0
	sum.IncompleteSlices = 0
	for _, s := range slices {
		switch s.Status {
		case "HEALTHY":
			sum.HealthySlices++
		case "INCOMPLETE":
			sum.IncompleteSlices++
		default:
			sum.DegradedSlices++
		}
	}
}

func extractNodeAcceleratorSummaries(doc engine.ResourceDoc) []engine.AcceleratorNodeSummary {
	st, _ := doc.Raw["status"].(map[string]any)
	capMap, _ := st["capacity"].(map[string]any)
	allocMap, _ := st["allocatable"].(map[string]any)

	type kindAcc struct {
		capacity    int64
		allocatable int64
		migProfiles map[string]int64
	}
	accByKind := make(map[engine.AcceleratorKind]*kindAcc)

	ensureKind := func(k engine.AcceleratorKind) *kindAcc {
		if existing, ok := accByKind[k]; ok {
			return existing
		}
		ka := &kindAcc{}
		accByKind[k] = ka
		return ka
	}

	for resName, rawVal := range capMap {
		kind, migProfile, ok := engine.AcceleratorResourceNameKind(resName)
		if !ok {
			continue
		}
		qty := parseAccelQuantity(rawVal)
		if qty <= 0 {
			continue
		}
		ka := ensureKind(kind)
		ka.capacity += qty
		if migProfile != "" {
			if ka.migProfiles == nil {
				ka.migProfiles = make(map[string]int64)
			}
			ka.migProfiles[migProfile] += qty
		}
	}
	for resName, rawVal := range allocMap {
		kind, migProfile, ok := engine.AcceleratorResourceNameKind(resName)
		if !ok {
			continue
		}
		qty := parseAccelQuantity(rawVal)
		if qty <= 0 {
			continue
		}
		ka := ensureKind(kind)
		ka.allocatable += qty
		if migProfile != "" {
			if ka.migProfiles == nil {
				ka.migProfiles = make(map[string]int64)
			}
			if _, exists := ka.migProfiles[migProfile]; !exists {
				ka.migProfiles[migProfile] = qty
			}
		}
	}

	if len(accByKind) == 0 {
		return nil
	}

	ready, tpuUnhealthy, spotPreempting := parseNodeAccelConditions(doc)
	zone := firstNonEmptyLabel(doc.Labels, "topology.kubernetes.io/zone", "failure-domain.beta.kubernetes.io/zone")
	machineType := firstNonEmptyLabel(doc.Labels, "node.kubernetes.io/instance-type", "beta.kubernetes.io/instance-type")
	provReq := firstNonEmptyLabel(doc.Labels, "autoscaling.gke.io/provisioning-request", "cloud.google.com/gke-provisioning-request")

	out := make([]engine.AcceleratorNodeSummary, 0, len(accByKind))
	for kind, ka := range accByKind {
		if ka.capacity == 0 && ka.allocatable > 0 {
			ka.capacity = ka.allocatable
		}
		item := engine.AcceleratorNodeSummary{
			Name:                doc.Ref.Name,
			Zone:                zone,
			Kind:                kind,
			Model:               extractNodeAccelModel(doc.Labels, kind, machineType),
			MachineType:         machineType,
			ProvisioningRequest: provReq,
			MIGProfiles:         ka.migProfiles,
			Capacity:            ka.capacity,
			Allocatable:         ka.allocatable,
			Ready:               ready,
			SpotPreempting:      spotPreempting,
		}
		if kind == engine.AccelGoogleTPU {
			item.TPUSlice = strings.TrimSpace(doc.Labels["cloud.google.com/gke-tpu-slice"])
			item.TPUTopology = strings.TrimSpace(doc.Labels["cloud.google.com/gke-tpu-topology"])
			item.TPUWorkerID = strings.TrimSpace(doc.Labels["cloud.google.com/gke-tpu-worker-id"])
			item.DynamicPartitions = engine.ParseTPUDynamicPartitions(doc.Ref.Name, doc.Labels)
			item.TPUUnhealthy = tpuUnhealthy
		}
		out = append(out, item)
	}
	return out
}

func extractNodeAccelModel(labels map[string]string, kind engine.AcceleratorKind, machineType string) string {
	switch kind {
	case engine.AccelNVIDIAGPU, engine.AccelNVIDIAMIG:
		return firstNonEmptyLabel(labels, "nvidia.com/gpu.product", "cloud.google.com/gke-accelerator", "accelerator")
	case engine.AccelAMDGPU:
		return firstNonEmptyLabel(labels, "amd.com/gpu.product-name", "beta.amd.com/gpu.product-name", "amd.com/gpu.family")
	case engine.AccelGoogleTPU:
		return firstNonEmptyLabel(labels, "cloud.google.com/gke-tpu-accelerator", "cloud.google.com/gke-accelerator")
	case engine.AccelGaudi:
		if m := firstNonEmptyLabel(labels, "habana.ai/gaudi.product"); m != "" {
			return m
		}
		return machineType
	default:
		return ""
	}
}

func parseNodeAccelConditions(doc engine.ResourceDoc) (ready, tpuUnhealthy, spotPreempting bool) {
	if _, ok := doc.Annotations["cloud.google.com/gke-preemption-notice"]; ok {
		spotPreempting = true
	}
	if _, ok := doc.Labels["cloud.google.com/gke-preemption-notice"]; ok {
		spotPreempting = true
	}
	if spec, ok := doc.Raw["spec"].(map[string]any); ok {
		if taints, ok := spec["taints"].([]any); ok {
			for _, rawT := range taints {
				tm, ok := rawT.(map[string]any)
				if !ok {
					continue
				}
				key, _ := tm["key"].(string)
				if strings.Contains(strings.ToLower(key), "preempt") {
					spotPreempting = true
				}
			}
		}
	}
	st, ok := doc.Raw["status"].(map[string]any)
	if !ok {
		return false, false, spotPreempting
	}
	conds, ok := st["conditions"].([]any)
	if !ok {
		return false, false, spotPreempting
	}
	for _, rawC := range conds {
		cm, ok := rawC.(map[string]any)
		if !ok {
			continue
		}
		ctype, _ := cm["type"].(string)
		cstatus, _ := cm["status"].(string)
		creason, _ := cm["reason"].(string)
		switch {
		case strings.EqualFold(ctype, "Ready"):
			ready = strings.EqualFold(cstatus, "True")
		case strings.EqualFold(ctype, "TPUUnhealthy") || strings.EqualFold(ctype, "TPUDeviceUnhealthy"):
			if strings.EqualFold(cstatus, "True") {
				tpuUnhealthy = true
			}
		case strings.EqualFold(ctype, "TerminationNotice") || strings.EqualFold(ctype, "Preempting") || strings.EqualFold(ctype, "SpotTermination"):
			if strings.EqualFold(cstatus, "True") {
				spotPreempting = true
			}
		}
		if strings.EqualFold(cstatus, "True") && strings.Contains(strings.ToLower(creason), "tpuunhealthy") {
			tpuUnhealthy = true
		}
		if strings.EqualFold(cstatus, "True") && (strings.Contains(strings.ToLower(creason), "terminationnotice") || strings.Contains(strings.ToLower(creason), "preempt")) {
			spotPreempting = true
		}
	}
	return ready, tpuUnhealthy, spotPreempting
}

func extractPodAcceleratorRequests(doc engine.ResourceDoc) map[engine.AcceleratorKind]int64 {
	spec, ok := doc.Raw["spec"].(map[string]any)
	if !ok {
		return nil
	}
	regTotals := make(map[engine.AcceleratorKind]int64)
	if containers, ok := spec["containers"].([]any); ok {
		for _, rawC := range containers {
			cReqs := extractContainerAcceleratorRequests(rawC)
			for k, v := range cReqs {
				regTotals[k] += v
			}
		}
	}
	if initContainers, ok := spec["initContainers"].([]any); ok {
		sidecarTotals := make(map[engine.AcceleratorKind]int64)
		var seqInits []map[engine.AcceleratorKind]int64
		for _, rawC := range initContainers {
			cReqs := extractContainerAcceleratorRequests(rawC)
			if len(cReqs) == 0 {
				continue
			}
			cm, _ := rawC.(map[string]any)
			rp, _ := cm["restartPolicy"].(string)
			if strings.EqualFold(strings.TrimSpace(rp), "Always") {
				for k, v := range cReqs {
					sidecarTotals[k] += v
				}
			} else {
				seqInits = append(seqInits, cReqs)
			}
		}
		for k, v := range sidecarTotals {
			regTotals[k] += v
		}
		for _, seq := range seqInits {
			for k, v := range seq {
				effective := v + sidecarTotals[k]
				if effective > regTotals[k] {
					regTotals[k] = effective
				}
			}
		}
	}
	if len(regTotals) == 0 {
		return nil
	}
	return regTotals
}

func extractContainerAcceleratorRequests(raw any) map[engine.AcceleratorKind]int64 {
	cm, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	resMap, ok := cm["resources"].(map[string]any)
	if !ok {
		return nil
	}
	reqs, _ := resMap["requests"].(map[string]any)
	lims, _ := resMap["limits"].(map[string]any)

	perRes := make(map[string]int64)
	for k, v := range reqs {
		if q := parseAccelQuantity(v); q > 0 {
			perRes[k] = q
		}
	}
	for k, v := range lims {
		if _, exists := perRes[k]; !exists {
			if q := parseAccelQuantity(v); q > 0 {
				perRes[k] = q
			}
		}
	}

	out := make(map[engine.AcceleratorKind]int64)
	for resName, qty := range perRes {
		kind, _, ok := engine.AcceleratorResourceNameKind(resName)
		if !ok {
			continue
		}
		out[kind] += qty
	}
	return out
}

func parseAccelQuantity(raw any) int64 {
	switch v := raw.(type) {
	case int64:
		if v > 0 {
			return v
		}
	case int:
		if v > 0 {
			return int64(v)
		}
	case float64:
		if !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0 {
			return int64(math.Round(v))
		}
	case string:
		s := strings.TrimSpace(v)
		if s == "" {
			return 0
		}
		if n, err := strconv.ParseInt(s, 10, 64); err == nil {
			if n > 0 {
				return n
			}
			return 0
		}
		if q, err := resource.ParseQuantity(s); err == nil {
			if val := q.Value(); val > 0 {
				return val
			}
		}
	}
	return 0
}

func firstNonEmptyLabel(labels map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(labels[k]); v != "" {
			return v
		}
	}
	return ""
}

func podPhase(doc engine.ResourceDoc) string {
	st, ok := doc.Raw["status"].(map[string]any)
	if !ok {
		return ""
	}
	phase, _ := st["phase"].(string)
	return strings.TrimSpace(phase)
}

func podMatchesWorkload(doc engine.ResourceDoc, workload string) bool {
	for _, o := range doc.OwnerRefs {
		if o.Name == workload {
			return true
		}
	}
	if doc.Ref.Name == workload || strings.HasPrefix(doc.Ref.Name, workload+"-") {
		return true
	}
	for _, k := range []string{"app", "app.kubernetes.io/name", "app.kubernetes.io/instance", "jobset.sigs.k8s.io/jobset-name", "leaderworkerset.sigs.k8s.io/name"} {
		if doc.Labels[k] == workload {
			return true
		}
	}
	return false
}

func makeFilterSet(items []string) map[string]bool {
	if len(items) == 0 {
		return nil
	}
	set := make(map[string]bool, len(items))
	for _, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			set[trimmed] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}

// --- Tier B Bounded Scrapers & Tier C Autopilot Fallback ---

type accelScrapeKind uint8

const (
	scrapeKindDCGM accelScrapeKind = iota + 1
	scrapeKindROCm
	scrapeKindLibTPU
	scrapeKindLLM
)

type accelScrapeTarget struct {
	kind      accelScrapeKind
	namespace string
	podName   string
	nodeName  string
	port      string
	subPath   string
	runtime   string
}

type accelScrapeOutcome struct {
	target    accelScrapeTarget
	devices   []engine.AcceleratorDeviceTelemetry
	inference *engine.InferenceServingMetrics
	errMsg    string
	forbidden bool
	ok        bool
}

func (d *DirectReader) collectTierBTelemetry(
	ctx context.Context,
	q engine.AcceleratorSignalsQuery,
	wantNodes map[string]bool,
	wantPods map[string]bool,
	tpuPods []engine.ResourceDoc,
	llmPods []engine.ResourceDoc,
	hw *accelHardwareCaps,
	out *engine.AcceleratorSignals,
	degraded *[]string,
) {
	if d.helper == nil {
		*degraded = appendDegradedUnique(*degraded, "pod proxy client unavailable; Tier-A control-plane signals only")
		return
	}
	_, hasStream := d.helper.(PodProxyStreamGetter)
	_, hasBuf := d.helper.(PodProxyGetter)
	if !hasStream && !hasBuf {
		*degraded = appendDegradedUnique(*degraded, "pod proxy client unavailable; Tier-A control-plane signals only")
		return
	}

	tierBCtx, tierBCancel := context.WithTimeout(ctx, accelTotalBudget)
	defer tierBCancel()

	var candidates []accelScrapeTarget
	deniedListNS := false

	// 1. NVIDIA DCGM exporters (port 9400 / metrics).
	if (q.Kind == "" || q.Kind == engine.AccelNVIDIAGPU || q.Kind == engine.AccelNVIDIAMIG) && hw.nvidiaGPU {
		dcgmNS := uniqueNonEmptyNamespaces("gpu-operator", "kube-system", "monitoring", "gke-managed-system", q.Namespace)
		dcgmPods, denied := d.listExporterPodsInNamespaces(tierBCtx, dcgmNS,
			[]string{"app=nvidia-dcgm-exporter", "app.kubernetes.io/name=dcgm-exporter", "k8s-app=nvidia-dcgm-exporter"},
			wantNodes,
		)
		if denied {
			deniedListNS = true
		}
		if len(dcgmPods) > 0 {
			hw.dcgmExporter = true
		}
		for _, p := range dcgmPods {
			port, subPath, err := resolvePodMetricsEndpoint(p, "9400", []string{"metrics"})
			if err != nil {
				*degraded = appendDegradedUnique(*degraded, fmt.Sprintf("rejected %s/%s metrics endpoint: %s", p.Ref.Namespace, p.Ref.Name, scrubK8sErrorText(err.Error())))
				continue
			}
			candidates = append(candidates, accelScrapeTarget{
				kind:      scrapeKindDCGM,
				namespace: p.Ref.Namespace,
				podName:   p.Ref.Name,
				nodeName:  podNodeName(p),
				port:      port,
				subPath:   subPath,
			})
		}
	}

	// 2. AMD ROCm exporters (port 5000 / metrics).
	if (q.Kind == "" || q.Kind == engine.AccelAMDGPU) && hw.amdGPU {
		rocmNS := uniqueNonEmptyNamespaces("kube-system", "monitoring", "amd-gpu-operator", q.Namespace)
		rocmPods, denied := d.listExporterPodsInNamespaces(tierBCtx, rocmNS,
			[]string{"app.kubernetes.io/name=amd-gpu-metrics-exporter", "app=amd-device-metrics-exporter"},
			wantNodes,
		)
		if denied {
			deniedListNS = true
		}
		for _, p := range rocmPods {
			port, subPath, err := resolvePodMetricsEndpoint(p, "5000", []string{"metrics"})
			if err != nil {
				*degraded = appendDegradedUnique(*degraded, fmt.Sprintf("rejected %s/%s metrics endpoint: %s", p.Ref.Namespace, p.Ref.Name, scrubK8sErrorText(err.Error())))
				continue
			}
			candidates = append(candidates, accelScrapeTarget{
				kind:      scrapeKindROCm,
				namespace: p.Ref.Namespace,
				podName:   p.Ref.Name,
				nodeName:  podNodeName(p),
				port:      port,
				subPath:   subPath,
			})
		}
	}

	// 3. GKE TPU libtpu pods (port 8431 / annotated / named tpu-metrics or metrics).
	for _, p := range tpuPods {
		port, subPath, err := resolvePodMetricsEndpoint(p, "8431", []string{"tpu-metrics", "metrics"})
		if err != nil {
			*degraded = appendDegradedUnique(*degraded, fmt.Sprintf("rejected %s/%s metrics endpoint: %s", p.Ref.Namespace, p.Ref.Name, scrubK8sErrorText(err.Error())))
			continue
		}
		candidates = append(candidates, accelScrapeTarget{
			kind:      scrapeKindLibTPU,
			namespace: p.Ref.Namespace,
			podName:   p.Ref.Name,
			nodeName:  podNodeName(p),
			port:      port,
			subPath:   subPath,
		})
	}

	// 4. LLM serving pods (vLLM, vLLM-TPU, SGLang, JetStream, Triton, NIM).
	for _, p := range llmPods {
		rt, ok := detectLLMServingPod(p, true)
		if !ok {
			continue
		}
		port, subPath, err := resolvePodMetricsEndpoint(p, defaultLLMPort(rt), []string{"metrics", "http-metrics"})
		if err != nil {
			*degraded = appendDegradedUnique(*degraded, fmt.Sprintf("rejected %s/%s metrics endpoint: %s", p.Ref.Namespace, p.Ref.Name, scrubK8sErrorText(err.Error())))
			continue
		}
		candidates = append(candidates, accelScrapeTarget{
			kind:      scrapeKindLLM,
			namespace: p.Ref.Namespace,
			podName:   p.Ref.Name,
			nodeName:  podNodeName(p),
			port:      port,
			subPath:   subPath,
			runtime:   rt,
		})
	}

	candidates = deduplicateAndSortTargets(candidates)

	// CO-4: Check CanI(pod.Ref.Namespace, pods/proxy, get) individually per target pod's actual namespace.
	proxyAllowedByNS := make(map[string]bool)
	proxyDenied := false
	allowedTargets := make([]accelScrapeTarget, 0, len(candidates))
	for _, tgt := range candidates {
		if !isValidDNSLabel(tgt.namespace) || !isValidNodeName(tgt.podName) {
			continue
		}
		allowed, checked := proxyAllowedByNS[tgt.namespace]
		if !checked {
			ok, err := d.CanI(tierBCtx, tgt.namespace, engine.GVR{Version: "v1", Resource: "pods/proxy"}, "", "get")
			if err != nil || !ok {
				allowed = false
				proxyDenied = true
			} else {
				allowed = true
			}
			proxyAllowedByNS[tgt.namespace] = allowed
		}
		if allowed {
			allowedTargets = append(allowedTargets, tgt)
		}
	}

	if len(allowedTargets) > maxAccelScrapeTargets {
		*degraded = appendDegradedUnique(*degraded, fmt.Sprintf("capped Tier-B accelerator scrape to %d of %d target pod(s)", maxAccelScrapeTargets, len(allowedTargets)))
		allowedTargets = allowedTargets[:maxAccelScrapeTargets]
	}

	if len(allowedTargets) == 0 {
		if proxyDenied || deniedListNS {
			out.Source = "gmp-mcp-recommended"
			out.Summary.UtilizationAvailable = false
			*degraded = appendDegradedUnique(*degraded, accelGMPFallbackHint)
		}
		return
	}

	outcomes := d.scrapeAccelTargets(tierBCtx, allowedTargets)

	var (
		allDevices   []engine.AcceleratorDeviceTelemetry
		allInference []engine.InferenceServingMetrics
		sawOK        bool
		sawErr       bool
		allForbidden = true
		sourceKinds  = make(map[string]bool)
	)
	for _, o := range outcomes {
		if o.ok {
			sawOK = true
			allForbidden = false
			for _, dev := range o.devices {
				if !deviceMatchesQuery(dev, q, wantPods) {
					continue
				}
				allDevices = append(allDevices, dev)
				sourceKinds[dev.Source] = true
			}
			if o.inference != nil && o.inference.Available {
				allInference = append(allInference, *o.inference)
				sourceKinds["llm-proxy"] = true
			}
			continue
		}
		if o.errMsg != "" {
			sawErr = true
			if !o.forbidden {
				allForbidden = false
			}
			*degraded = appendDegradedUnique(*degraded, o.errMsg)
		}
	}

	if !sawOK {
		if (sawErr && allForbidden) || proxyDenied {
			out.Source = "gmp-mcp-recommended"
			out.Summary.UtilizationAvailable = false
			*degraded = appendDegradedUnique(*degraded, accelGMPFallbackHint)
		}
		return
	}
	if proxyDenied {
		*degraded = appendDegradedUnique(*degraded, accelGMPFallbackHint)
	}

	sort.Slice(allDevices, func(i, j int) bool {
		if allDevices[i].Node != allDevices[j].Node {
			return allDevices[i].Node < allDevices[j].Node
		}
		if allDevices[i].Namespace != allDevices[j].Namespace {
			return allDevices[i].Namespace < allDevices[j].Namespace
		}
		if allDevices[i].Pod != allDevices[j].Pod {
			return allDevices[i].Pod < allDevices[j].Pod
		}
		if allDevices[i].Kind != allDevices[j].Kind {
			return allDevices[i].Kind < allDevices[j].Kind
		}
		return allDevices[i].DeviceID < allDevices[j].DeviceID
	})
	sort.Slice(allInference, func(i, j int) bool {
		if allInference[i].Namespace != allInference[j].Namespace {
			return allInference[i].Namespace < allInference[j].Namespace
		}
		if allInference[i].Pod != allInference[j].Pod {
			return allInference[i].Pod < allInference[j].Pod
		}
		return allInference[i].Runtime < allInference[j].Runtime
	})

	out.Devices = allDevices
	out.Inference = allInference
	mergeTierBIntoNodesAndSummary(out)
	out.Source = resolveTierBSource(sourceKinds, len(allDevices) > 0, len(allInference) > 0)
}

func deviceMatchesQuery(dev engine.AcceleratorDeviceTelemetry, q engine.AcceleratorSignalsQuery, wantPods map[string]bool) bool {
	if q.Kind != "" && dev.Kind != q.Kind {
		return false
	}
	wantNS := strings.TrimSpace(q.Namespace)
	if wantNS != "" && dev.Namespace != "" && dev.Namespace != wantNS {
		return false
	}
	if len(wantPods) > 0 && dev.Pod != "" && !wantPods[dev.Pod] {
		return false
	}
	return true
}

func resolveTierBSource(sourceKinds map[string]bool, hasDevices, hasInference bool) string {
	if !hasDevices && !hasInference {
		return "control-plane-only"
	}
	if len(sourceKinds) > 1 {
		return "mixed-proxy"
	}
	for k := range sourceKinds {
		if k == "llm-proxy" {
			return "mixed-proxy"
		}
		return k
	}
	return "control-plane-only"
}

func mergeTierBIntoNodesAndSummary(out *engine.AcceleratorSignals) {
	if len(out.Devices) == 0 {
		out.Summary.UtilizationAvailable = false
		return
	}

	type nodeAgg struct {
		computeSum float64
		computeCnt int
		memSum     float64
		memCnt     int
		maxTemp    float64
		powerSum   float64
		faults     []string
	}
	byNodeKind := make(map[string]*nodeAgg)
	byNode := make(map[string]*nodeAgg)

	var (
		fleetComputeSum float64
		fleetComputeCnt int
		fleetMemSum     float64
		fleetMemCnt     int
	)

	addToAgg := func(m map[string]*nodeAgg, key string, dev engine.AcceleratorDeviceTelemetry) {
		if key == "" {
			return
		}
		a := m[key]
		if a == nil {
			a = &nodeAgg{}
			m[key] = a
		}
		util := dev.ComputeUtilPct
		if dev.Kind == engine.AccelGoogleTPU && dev.DutyCyclePct > 0 {
			util = dev.DutyCyclePct
		}
		a.computeSum += util
		a.computeCnt++
		if dev.MemTotalBytes > 0 {
			memPct := clampPct((float64(dev.MemUsedBytes) / float64(dev.MemTotalBytes)) * 100.0)
			a.memSum += memPct
			a.memCnt++
		}
		if dev.TempC > a.maxTemp {
			a.maxTemp = dev.TempC
		}
		a.powerSum += dev.PowerWatts
		if dev.XIDError > 0 {
			a.faults = appendUniqueStr(a.faults, fmt.Sprintf("XID:%d", dev.XIDError))
		}
		if dev.ECCDBECount > 0 {
			a.faults = appendUniqueStr(a.faults, fmt.Sprintf("ECC_DBE:%d", dev.ECCDBECount))
		}
		if dev.RowRemapFailure {
			a.faults = appendUniqueStr(a.faults, "ROW_REMAP_FAIL")
		}
		if dev.NVLinkCRCErrors > 0 {
			a.faults = appendUniqueStr(a.faults, fmt.Sprintf("LINK_ERR:%d", dev.NVLinkCRCErrors))
		}
		if len(dev.ThrottleReasons) > 0 {
			a.faults = appendUniqueStr(a.faults, dev.ThrottleReasons[0])
		}
	}

	for _, dev := range out.Devices {
		util := dev.ComputeUtilPct
		if dev.Kind == engine.AccelGoogleTPU && dev.DutyCyclePct > 0 {
			util = dev.DutyCyclePct
		}
		fleetComputeSum += util
		fleetComputeCnt++
		if dev.MemTotalBytes > 0 {
			fleetMemSum += clampPct((float64(dev.MemUsedBytes) / float64(dev.MemTotalBytes)) * 100.0)
			fleetMemCnt++
		}
		if dev.XIDError > 0 {
			out.Summary.ActiveXIDErrors++
		}
		out.Summary.ECCDoubleBitErrors += dev.ECCDBECount
		if len(dev.ThrottleReasons) > 0 {
			out.Summary.ThermalThrottleCount++
		}
		if dev.Node != "" {
			addToAgg(byNodeKind, dev.Node+"|"+string(dev.Kind), dev)
			addToAgg(byNode, dev.Node, dev)
		}
	}

	out.Summary.UtilizationAvailable = true
	if fleetComputeCnt > 0 {
		out.Summary.AvgComputeUtilPct = round2(fleetComputeSum / float64(fleetComputeCnt))
	}
	if fleetMemCnt > 0 {
		out.Summary.AvgMemoryUtilPct = round2(fleetMemSum / float64(fleetMemCnt))
	}

	for i := range out.Nodes {
		n := &out.Nodes[i]
		agg := byNodeKind[n.Name+"|"+string(n.Kind)]
		if agg == nil {
			agg = byNode[n.Name]
		}
		if agg == nil || agg.computeCnt == 0 {
			continue
		}
		n.UtilizationAvailable = true
		n.ComputeUtilPct = round2(agg.computeSum / float64(agg.computeCnt))
		if agg.memCnt > 0 {
			n.MemoryUtilPct = round2(agg.memSum / float64(agg.memCnt))
		}
		n.TempC = agg.maxTemp
		n.PowerWatts = agg.powerSum
		if len(agg.faults) > 0 {
			n.HealthSummary = scrubK8sErrorText(strings.Join(agg.faults, ","))
		}
	}

	// Rebuild TPU slices so DutyCycleAvailable/AvgDutyCyclePct/AvgHBMUtilPct reflect Tier-B node rollups.
	if len(out.TPUSlices) > 0 {
		out.TPUSlices = engine.BuildTPUSliceSummaries(out.Nodes)
		rollUpTPUSliceCounts(&out.Summary, out.TPUSlices)
	}
}

func (d *DirectReader) listExporterPodsInNamespaces(
	ctx context.Context,
	namespaces []string,
	selectors []string,
	wantNodes map[string]bool,
) ([]engine.ResourceDoc, bool) {
	var (
		found   []engine.ResourceDoc
		seen    = make(map[string]bool)
		anyDeny bool
	)
	for _, ns := range namespaces {
		if !isValidDNSLabel(ns) {
			continue
		}
		allowed, err := d.CanI(ctx, ns, engine.GVRPods, "", "list")
		if err != nil || !allowed {
			anyDeny = true
			continue
		}
		nsFound := false
		for _, sel := range selectors {
			pods, listErr := d.List(ctx, engine.GVRPods, engine.ListOptions{
				Namespace:     ns,
				LabelSelector: sel,
			})
			if listErr != nil {
				if errors.Is(listErr, engine.ErrForbidden) {
					anyDeny = true
				}
				continue
			}
			for _, p := range pods {
				if !strings.EqualFold(podPhase(p), "Running") {
					continue
				}
				if len(wantNodes) > 0 && !wantNodes[podNodeName(p)] {
					continue
				}
				key := p.Ref.Namespace + "/" + p.Ref.Name
				if !seen[key] {
					seen[key] = true
					found = append(found, p)
					nsFound = true
				}
			}
			if nsFound {
				break
			}
		}
	}
	return found, anyDeny
}

func uniqueNonEmptyNamespaces(raw ...string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, ns := range raw {
		clean := strings.TrimSpace(ns)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, clean)
	}
	return out
}

func resolvePodMetricsEndpoint(doc engine.ResourceDoc, defaultPort string, preferredPortNames []string) (string, string, error) {
	if !isValidDNSLabel(doc.Ref.Namespace) {
		return "", "", errors.New("invalid pod namespace")
	}
	if !isValidNodeName(doc.Ref.Name) {
		return "", "", errors.New("invalid pod name")
	}

	subPath := "metrics"
	if rawPath, hasPath := doc.Annotations["prometheus.io/path"]; hasPath && rawPath != "" {
		clean, err := validatePodProxySubPath(rawPath)
		if err != nil {
			return "", "", err
		}
		subPath = clean
	}

	if rawPort, hasPort := doc.Annotations["prometheus.io/port"]; hasPort && rawPort != "" {
		if rawPort == "metrics" || rawPort == "tpu-metrics" {
			resolved, found, err := resolveNamedContainerPort(doc, []string{rawPort})
			if err != nil {
				return "", "", err
			}
			if !found {
				return "", "", errors.New("named metrics container port not declared")
			}
			return resolved, subPath, nil
		}
		cleanPort, err := validateProxyPort(rawPort)
		if err != nil {
			return "", "", err
		}
		return cleanPort, subPath, nil
	}

	if resolved, found, err := resolveNamedContainerPort(doc, preferredPortNames); err != nil {
		return "", "", err
	} else if found {
		return resolved, subPath, nil
	}

	cleanDefault, err := validateProxyPort(defaultPort)
	if err != nil {
		return "", "", err
	}
	return cleanDefault, subPath, nil
}

func resolveNamedContainerPort(doc engine.ResourceDoc, portNames []string) (string, bool, error) {
	if len(portNames) == 0 {
		return "", false, nil
	}
	spec, ok := doc.Raw["spec"].(map[string]any)
	if !ok {
		return "", false, nil
	}
	containers, ok := spec["containers"].([]any)
	if !ok {
		return "", false, nil
	}
	for _, wantName := range portNames {
		for _, rawC := range containers {
			cm, ok := rawC.(map[string]any)
			if !ok {
				continue
			}
			ports, ok := cm["ports"].([]any)
			if !ok {
				continue
			}
			for _, rawP := range ports {
				pm, ok := rawP.(map[string]any)
				if !ok {
					continue
				}
				pname, _ := pm["name"].(string)
				if !strings.EqualFold(strings.TrimSpace(pname), wantName) {
					continue
				}
				portNum, ok := parseIntFromAny(pm["containerPort"])
				if !ok {
					return "", true, errors.New("named container port missing numeric containerPort")
				}
				cleanPort, err := validateProxyPort(strconv.Itoa(portNum))
				if err != nil {
					return "", true, err
				}
				return cleanPort, true, nil
			}
		}
	}
	return "", false, nil
}

func parseIntFromAny(raw any) (int, bool) {
	switch v := raw.(type) {
	case int:
		return v, true
	case int32:
		return int(v), true
	case int64:
		return int(v), true
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) || math.Trunc(v) != v {
			return 0, false
		}
		return int(v), true
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		return n, err == nil
	default:
		return 0, false
	}
}

func detectLLMServingPod(doc engine.ResourceDoc, hasAccelReq bool) (string, bool) {
	var hints strings.Builder
	hints.WriteString(strings.ToLower(doc.Ref.Name))
	hints.WriteByte(' ')
	for _, k := range []string{"app", "app.kubernetes.io/name", "app.kubernetes.io/component", "inference.networking.k8s.io/pool", "inference.networking.x-k8s.io/pool"} {
		if v := strings.ToLower(strings.TrimSpace(doc.Labels[k])); v != "" {
			hints.WriteString(v)
			hints.WriteByte(' ')
		}
	}
	if spec, ok := doc.Raw["spec"].(map[string]any); ok {
		if containers, ok := spec["containers"].([]any); ok {
			for _, rawC := range containers {
				if cm, ok := rawC.(map[string]any); ok {
					if img, _ := cm["image"].(string); img != "" {
						hints.WriteString(strings.ToLower(img))
						hints.WriteByte(' ')
					}
				}
			}
		}
	}
	text := hints.String()
	reqs := extractPodAcceleratorRequests(doc)
	isTPU := reqs[engine.AccelGoogleTPU] > 0

	switch {
	case strings.Contains(text, "vllm-tpu") || (strings.Contains(text, "vllm") && isTPU):
		return "vllm-tpu", true
	case strings.Contains(text, "vllm"):
		return "vllm", true
	case strings.Contains(text, "sglang"):
		return "sglang", true
	case strings.Contains(text, "jetstream"):
		return "jetstream", true
	case strings.Contains(text, "triton") || strings.Contains(text, "trtllm") || strings.Contains(text, "tensorrt-llm"):
		return "triton", true
	case strings.Contains(text, "/nim/") || strings.Contains(text, "nvidia-nim") || strings.HasPrefix(strings.ToLower(doc.Ref.Name), "nim-"):
		return "nim", true
	case hasAccelReq && strings.EqualFold(strings.TrimSpace(doc.Annotations["prometheus.io/scrape"]), "true"):
		return "", true
	default:
		return "", false
	}
}

func defaultLLMPort(runtimeName string) string {
	switch runtimeName {
	case "sglang":
		return "30000"
	case "triton":
		return "8002"
	case "jetstream":
		return "9000"
	default:
		return "8000"
	}
}

func deduplicateAndSortTargets(targets []accelScrapeTarget) []accelScrapeTarget {
	seen := make(map[string]bool, len(targets))
	out := make([]accelScrapeTarget, 0, len(targets))
	for _, t := range targets {
		key := fmt.Sprintf("%d|%s|%s|%s|%s", t.kind, t.namespace, t.podName, t.port, t.subPath)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, t)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].kind != out[j].kind {
			return out[i].kind < out[j].kind
		}
		if out[i].namespace != out[j].namespace {
			return out[i].namespace < out[j].namespace
		}
		if out[i].podName != out[j].podName {
			return out[i].podName < out[j].podName
		}
		return out[i].port < out[j].port
	})
	return out
}

func (d *DirectReader) fetchPodMetricsStream(ctx context.Context, ns, pod, port, subPath string) (io.ReadCloser, int, error) {
	if !isValidDNSLabel(ns) {
		return nil, 0, errors.New("invalid pod namespace")
	}
	if !isValidNodeName(pod) {
		return nil, 0, errors.New("invalid pod name")
	}
	cleanPort, err := validateProxyPort(port)
	if err != nil {
		return nil, 0, err
	}
	cleanSub, err := validatePodProxySubPath(subPath)
	if err != nil {
		return nil, 0, err
	}

	if psg, ok := d.helper.(PodProxyStreamGetter); ok {
		return psg.ProxyGetStream(ctx, ns, pod, cleanPort, cleanSub)
	}
	if pg, ok := d.helper.(PodProxyGetter); ok {
		body, status, err := pg.ProxyGet(ctx, ns, pod, cleanPort, cleanSub, maxAccelMetricsBytes)
		if err != nil {
			return nil, status, err
		}
		return io.NopCloser(bytes.NewReader(body)), status, nil
	}
	return nil, 0, errors.New("pod proxy client unavailable")
}

func (d *DirectReader) scrapeAccelTargets(ctx context.Context, targets []accelScrapeTarget) []accelScrapeOutcome {
	sem := make(chan struct{}, maxAccelScrapeConc)
	outcomes := make([]accelScrapeOutcome, len(targets))
	var wg sync.WaitGroup

	for i, tgt := range targets {
		wg.Add(1)
		go func(idx int, t accelScrapeTarget) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = accelScrapeOutcome{
					target: t,
					errMsg: fmt.Sprintf("%s/%s: %s", t.namespace, t.podName, scrubK8sErrorText(ctx.Err().Error())),
				}
				return
			}

			podCtx, cancel := context.WithTimeout(ctx, accelPerPodTimeout)
			defer cancel()

			rc, status, err := d.fetchPodMetricsStream(podCtx, t.namespace, t.podName, t.port, t.subPath)
			if err != nil {
				outcomes[idx] = accelScrapeOutcome{
					target:    t,
					errMsg:    fmt.Sprintf("%s/%s: %s", t.namespace, t.podName, scrubK8sErrorText(err.Error())),
					forbidden: status == http.StatusForbidden || errors.Is(err, engine.ErrForbidden),
				}
				return
			}
			defer func() { _ = rc.Close() }()

			switch t.kind {
			case scrapeKindDCGM:
				devs, pErr := parseDCGMMetricsStream(rc, t.nodeName)
				if pErr != nil {
					outcomes[idx] = accelScrapeOutcome{target: t, errMsg: fmt.Sprintf("%s/%s: %s", t.namespace, t.podName, scrubK8sErrorText(pErr.Error()))}
					return
				}
				outcomes[idx] = accelScrapeOutcome{target: t, devices: devs, ok: true}
			case scrapeKindROCm:
				devs, pErr := parseROCmMetricsStream(rc, t.nodeName)
				if pErr != nil {
					outcomes[idx] = accelScrapeOutcome{target: t, errMsg: fmt.Sprintf("%s/%s: %s", t.namespace, t.podName, scrubK8sErrorText(pErr.Error()))}
					return
				}
				outcomes[idx] = accelScrapeOutcome{target: t, devices: devs, ok: true}
			case scrapeKindLibTPU:
				devs, pErr := parseLibTPUMetricsStream(rc, t.namespace, t.podName, t.nodeName)
				if pErr != nil {
					outcomes[idx] = accelScrapeOutcome{target: t, errMsg: fmt.Sprintf("%s/%s: %s", t.namespace, t.podName, scrubK8sErrorText(pErr.Error()))}
					return
				}
				outcomes[idx] = accelScrapeOutcome{target: t, devices: devs, ok: true}
			case scrapeKindLLM:
				inf, pErr := parseLLMMetricsStream(rc, t.namespace, t.podName, t.runtime)
				if pErr != nil {
					outcomes[idx] = accelScrapeOutcome{target: t, errMsg: fmt.Sprintf("%s/%s: %s", t.namespace, t.podName, scrubK8sErrorText(pErr.Error()))}
					return
				}
				outcomes[idx] = accelScrapeOutcome{target: t, inference: inf, ok: true}
			}
		}(i, tgt)
	}
	wg.Wait()
	return outcomes
}

// --- Pure-Go Streaming Prometheus Parsers (2 MiB Cap, Prefix Filtered) ---

func streamPromMetrics(r io.Reader, match func(line string) bool, onSample func(name string, labels map[string]string, val float64)) error {
	if r == nil {
		return errors.New("empty metrics stream")
	}
	lr := &countingReader{r: io.LimitReader(r, maxAccelMetricsBytes+1)}
	br := bufio.NewReaderSize(lr, 32*1024)
	sawValid := false

	for {
		rawLine, readErr := br.ReadString('\n')
		if lr.n > maxAccelMetricsBytes {
			return fmt.Errorf("pod proxy metrics exceeded %d bytes cap", maxAccelMetricsBytes)
		}
		if len(rawLine) > 0 {
			line := strings.TrimSpace(strings.TrimSuffix(rawLine, "\r"))
			if line != "" && !strings.HasPrefix(line, "#") {
				if !isMetricNameChar(line[0], true) {
					return errors.New("malformed prometheus metrics body")
				}
				sawValid = true
				if match(line) {
					name, labels, val, err := parseAccelPromLine(line)
					if err != nil {
						return fmt.Errorf("malformed prometheus metric line: %w", err)
					}
					if !math.IsNaN(val) && !math.IsInf(val, 0) {
						onSample(name, labels, val)
					}
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return readErr
		}
	}
	if !sawValid {
		return errors.New("no prometheus sample lines found")
	}
	return nil
}

func parseAccelPromLine(line string) (string, map[string]string, float64, error) {
	name, labels, val, err := parsePrometheusLine(line)
	if err == nil {
		return name, labels, val, nil
	}
	// Defensively support hex gauge integers such as NVML throttle bitmasks (e.g., 0x40).
	i := 0
	for i < len(line) && isMetricNameChar(line[i], i == 0) {
		i++
	}
	if i == 0 {
		return "", nil, 0, err
	}
	metricName := line[:i]
	rest := strings.TrimSpace(line[i:])
	var parsedLabels map[string]string
	if strings.HasPrefix(rest, "{") {
		endIdx, lmap, lErr := parsePrometheusLabels(rest)
		if lErr != nil {
			return "", nil, 0, err
		}
		parsedLabels = lmap
		rest = strings.TrimSpace(rest[endIdx+1:])
	}
	fields := strings.Fields(rest)
	if len(fields) == 0 || len(fields) > 2 {
		return "", nil, 0, err
	}
	raw := strings.TrimSpace(fields[0])
	if strings.HasPrefix(raw, "0x") || strings.HasPrefix(raw, "0X") {
		if u, uErr := strconv.ParseUint(raw[2:], 16, 64); uErr == nil {
			return metricName, parsedLabels, float64(u), nil
		}
	}
	return "", nil, 0, err
}

func hasMetricLinePrefix(line string, names ...string) bool {
	for _, n := range names {
		if hasCAdvisorMetricPrefix(line, n) {
			return true
		}
	}
	return false
}

func parseDCGMMetricsStream(r io.Reader, fallbackNode string) ([]engine.AcceleratorDeviceTelemetry, error) {
	type dcgmAcc struct {
		dev       engine.AcceleratorDeviceTelemetry
		fbUsedMiB float64
		fbFreeMiB float64
		eccVol    uint64
		eccAgg    uint64
		throttle  uint64
	}
	byDev := make(map[string]*dcgmAcc)

	match := func(line string) bool {
		return strings.HasPrefix(line, "DCGM_FI_DEV_") || strings.HasPrefix(line, "DCGM_FI_PROF_")
	}

	err := streamPromMetrics(r, match, func(name string, labels map[string]string, val float64) {
		switch name {
		case "DCGM_FI_DEV_GPU_UTIL",
			"DCGM_FI_PROF_PIPE_TENSOR_ACTIVE",
			"DCGM_FI_PROF_SM_OCCUPANCY",
			"DCGM_FI_DEV_FB_USED",
			"DCGM_FI_DEV_FB_FREE",
			"DCGM_FI_DEV_XID_ERRORS",
			"DCGM_FI_DEV_ECC_DBE_VOL_TOTAL",
			"DCGM_FI_DEV_ECC_DBE_AGG_TOTAL",
			"DCGM_FI_DEV_ROW_REMAP_FAILURE",
			"DCGM_FI_DEV_NVLINK_CRC_FLIT_ERROR_COUNT_TOTAL",
			"DCGM_FI_DEV_NVLINK_CRC_DATA_ERROR_COUNT_TOTAL",
			"DCGM_FI_DEV_GPU_TEMP",
			"DCGM_FI_DEV_POWER_USAGE",
			"DCGM_FI_DEV_CLOCK_THROTTLE_REASONS":
		default:
			return
		}

		node := fallbackNode
		if node == "" {
			node = firstNonEmptyLabel(labels, "Hostname", "hostname", "node")
		}
		gpuIdx := strings.TrimSpace(labels["gpu"])
		uuid := strings.TrimSpace(labels["UUID"])
		migID := strings.TrimSpace(labels["GPU_I_ID"])
		migProfile := strings.TrimSpace(labels["GPU_I_PROFILE"])
		devID := uuid
		if devID == "" {
			devID = gpuIdx
		}
		if migID != "" {
			devID = devID + "/mig-" + migID
		}
		key := node + "|" + devID + "|" + migProfile

		acc := byDev[key]
		if acc == nil {
			kind := engine.AccelNVIDIAGPU
			if migProfile != "" {
				kind = engine.AccelNVIDIAMIG
			}
			acc = &dcgmAcc{
				dev: engine.AcceleratorDeviceTelemetry{
					Node:       scrubK8sErrorText(node),
					Kind:       kind,
					DeviceID:   scrubK8sErrorText(devID),
					MIGProfile: scrubK8sErrorText(migProfile),
					Source:     "dcgm-proxy",
				},
			}
			byDev[key] = acc
		}
		if acc.dev.Namespace == "" {
			acc.dev.Namespace = scrubK8sErrorText(firstNonEmptyLabel(labels, "exported_namespace", "namespace"))
		}
		if acc.dev.Pod == "" {
			acc.dev.Pod = scrubK8sErrorText(firstNonEmptyLabel(labels, "exported_pod", "pod"))
		}
		if acc.dev.Container == "" {
			acc.dev.Container = scrubK8sErrorText(firstNonEmptyLabel(labels, "exported_container", "container"))
		}

		switch name {
		case "DCGM_FI_DEV_GPU_UTIL":
			acc.dev.ComputeUtilPct = clampPct(val)
		case "DCGM_FI_PROF_PIPE_TENSOR_ACTIVE":
			acc.dev.TensorActivePct = normalizeRatioToPct(val)
		case "DCGM_FI_PROF_SM_OCCUPANCY":
			acc.dev.SMOccupancyPct = normalizeRatioToPct(val)
		case "DCGM_FI_DEV_FB_USED":
			if val >= 0 {
				acc.fbUsedMiB = val
			}
		case "DCGM_FI_DEV_FB_FREE":
			if val >= 0 {
				acc.fbFreeMiB = val
			}
		case "DCGM_FI_DEV_XID_ERRORS":
			if v := int(math.Round(val)); v > 0 {
				acc.dev.XIDError = v
			}
		case "DCGM_FI_DEV_ECC_DBE_VOL_TOTAL":
			if u, ok := parseUint64Metric(val); ok && u > acc.eccVol {
				acc.eccVol = u
			}
		case "DCGM_FI_DEV_ECC_DBE_AGG_TOTAL":
			if u, ok := parseUint64Metric(val); ok && u > acc.eccAgg {
				acc.eccAgg = u
			}
		case "DCGM_FI_DEV_ROW_REMAP_FAILURE":
			if val > 0 {
				acc.dev.RowRemapFailure = true
			}
		case "DCGM_FI_DEV_NVLINK_CRC_FLIT_ERROR_COUNT_TOTAL", "DCGM_FI_DEV_NVLINK_CRC_DATA_ERROR_COUNT_TOTAL":
			if u, ok := parseUint64Metric(val); ok {
				acc.dev.NVLinkCRCErrors += u
			}
		case "DCGM_FI_DEV_GPU_TEMP":
			if val > 0 {
				acc.dev.TempC = val
			}
		case "DCGM_FI_DEV_POWER_USAGE":
			if val >= 0 {
				acc.dev.PowerWatts = val
			}
		case "DCGM_FI_DEV_CLOCK_THROTTLE_REASONS":
			if u, ok := parseUint64Metric(val); ok {
				acc.throttle |= u
			}
		}
	})
	if err != nil {
		return nil, err
	}

	out := make([]engine.AcceleratorDeviceTelemetry, 0, len(byDev))
	for _, acc := range byDev {
		d := acc.dev
		if acc.fbUsedMiB > 0 || acc.fbFreeMiB > 0 {
			d.MemUsedBytes = int64(math.Round(acc.fbUsedMiB * 1024 * 1024))
			d.MemTotalBytes = int64(math.Round((acc.fbUsedMiB + acc.fbFreeMiB) * 1024 * 1024))
		}
		if acc.eccVol > 0 {
			d.ECCDBECount = acc.eccVol
		} else {
			d.ECCDBECount = acc.eccAgg
		}
		if acc.throttle > 0 {
			d.ThrottleReasons = decodeNVMLThrottleReasons(acc.throttle)
		}
		out = append(out, d)
	}
	return out, nil
}

// decodeNVMLThrottleReasons decodes NVML clock throttle reason bits while excluding benign
// idle/application/sync-boost/display bits (0x01, 0x02, 0x10, 0x100).
func decodeNVMLThrottleReasons(mask uint64) []string {
	type bitLabel struct {
		bit   uint64
		label string
	}
	faultBits := []bitLabel{
		{0x04, "SW_POWER_CAP"},
		{0x08, "HW_SLOWDOWN"},
		{0x20, "SW_THERMAL_SLOWDOWN"},
		{0x40, "HW_THERMAL_SLOWDOWN"},
		{0x80, "HW_POWER_BRAKE_SLOWDOWN"},
	}
	var reasons []string
	for _, fb := range faultBits {
		if mask&fb.bit != 0 {
			reasons = append(reasons, fb.label)
		}
	}
	return reasons
}

func parseROCmMetricsStream(r io.Reader, fallbackNode string) ([]engine.AcceleratorDeviceTelemetry, error) {
	type rocmAcc struct {
		dev      engine.AcceleratorDeviceTelemetry
		freeVRAM int64
		eccTotal uint64
		eccUMC   uint64
		edgeTemp float64
		juncTemp float64
	}
	byDev := make(map[string]*rocmAcc)

	match := func(line string) bool {
		return hasMetricLinePrefix(line,
			"gpu_gfx_activity",
			"amd_gpu_use_percent",
			"gpu_used_vram",
			"gpu_total_vram",
			"gpu_free_vram",
			"gpu_edge_temperature",
			"gpu_junction_temperature",
			"gpu_package_power",
			"gpu_ecc_uncorrect_total",
			"gpu_ecc_uncorrect_umc",
			"gpu_xgmi_link_errors",
			"gpu_clock_throttle_status",
		)
	}

	err := streamPromMetrics(r, match, func(name string, labels map[string]string, val float64) {
		node := fallbackNode
		if node == "" {
			node = firstNonEmptyLabel(labels, "hostname", "node", "Hostname")
		}
		devID := firstNonEmptyLabel(labels, "gpu_id", "serial_number", "card", "gpu")
		if devID == "" {
			devID = "0"
		}
		key := node + "|" + devID
		acc := byDev[key]
		if acc == nil {
			acc = &rocmAcc{
				dev: engine.AcceleratorDeviceTelemetry{
					Node:      scrubK8sErrorText(node),
					Namespace: scrubK8sErrorText(firstNonEmptyLabel(labels, "exported_namespace", "namespace")),
					Pod:       scrubK8sErrorText(firstNonEmptyLabel(labels, "exported_pod", "pod")),
					Container: scrubK8sErrorText(firstNonEmptyLabel(labels, "exported_container", "container")),
					Kind:      engine.AccelAMDGPU,
					DeviceID:  scrubK8sErrorText(devID),
					Source:    "rocm-proxy",
				},
			}
			byDev[key] = acc
		}

		switch name {
		case "gpu_gfx_activity", "amd_gpu_use_percent":
			acc.dev.ComputeUtilPct = clampPct(val)
		case "gpu_used_vram":
			if v, ok := parseInt64Metric(val); ok {
				acc.dev.MemUsedBytes = v
			}
		case "gpu_total_vram":
			if v, ok := parseInt64Metric(val); ok {
				acc.dev.MemTotalBytes = v
			}
		case "gpu_free_vram":
			if v, ok := parseInt64Metric(val); ok {
				acc.freeVRAM = v
			}
		case "gpu_edge_temperature":
			if val > acc.edgeTemp {
				acc.edgeTemp = val
			}
		case "gpu_junction_temperature":
			if val > acc.juncTemp {
				acc.juncTemp = val
			}
		case "gpu_package_power":
			if val >= 0 {
				acc.dev.PowerWatts = val
			}
		case "gpu_ecc_uncorrect_total":
			if u, ok := parseUint64Metric(val); ok && u > acc.eccTotal {
				acc.eccTotal = u
			}
		case "gpu_ecc_uncorrect_umc":
			if u, ok := parseUint64Metric(val); ok && u > acc.eccUMC {
				acc.eccUMC = u
			}
		case "gpu_xgmi_link_errors":
			if u, ok := parseUint64Metric(val); ok {
				acc.dev.NVLinkCRCErrors += u
			}
		case "gpu_clock_throttle_status":
			if val > 0 {
				acc.dev.ThrottleReasons = appendUniqueStr(acc.dev.ThrottleReasons, "CLOCK_THROTTLE")
			}
		}
	})
	if err != nil {
		return nil, err
	}

	out := make([]engine.AcceleratorDeviceTelemetry, 0, len(byDev))
	for _, acc := range byDev {
		d := acc.dev
		if d.MemTotalBytes == 0 && acc.freeVRAM > 0 {
			d.MemTotalBytes = d.MemUsedBytes + acc.freeVRAM
		}
		if acc.juncTemp > 0 {
			d.TempC = acc.juncTemp
		} else {
			d.TempC = acc.edgeTemp
		}
		d.ECCDBECount = max(acc.eccTotal, acc.eccUMC)
		out = append(out, d)
	}
	return out, nil
}

func parseLibTPUMetricsStream(r io.Reader, ns, pod, node string) ([]engine.AcceleratorDeviceTelemetry, error) {
	type tpuAcc struct {
		dev     engine.AcceleratorDeviceTelemetry
		hasDuty bool
	}
	byChip := make(map[string]*tpuAcc)

	match := func(line string) bool {
		return hasMetricLinePrefix(line,
			"tpu_duty_cycle",
			"libtpu_duty_cycle",
			"duty_cycle",
			"tpu_tensorcore_utilization",
			"tensorcore_utilization",
			"tpu_hbm_memory_used_bytes",
			"tpu_hbm_memory_total_bytes",
			"memory_used",
			"memory_total",
			"tpu_memory_bandwidth_utilization",
			"memory_bandwidth_utilization",
		)
	}

	err := streamPromMetrics(r, match, func(name string, labels map[string]string, val float64) {
		chipID := firstNonEmptyLabel(labels, "chip", "device", "core", "tpu_id")
		if chipID == "" {
			chipID = "0"
		}
		acc := byChip[chipID]
		if acc == nil {
			acc = &tpuAcc{
				dev: engine.AcceleratorDeviceTelemetry{
					Node:      scrubK8sErrorText(node),
					Namespace: scrubK8sErrorText(ns),
					Pod:       scrubK8sErrorText(pod),
					Kind:      engine.AccelGoogleTPU,
					DeviceID:  scrubK8sErrorText(chipID),
					Source:    "libtpu-proxy",
				},
			}
			byChip[chipID] = acc
		}

		switch name {
		case "tpu_duty_cycle", "libtpu_duty_cycle", "duty_cycle":
			acc.dev.DutyCyclePct = clampPct(val)
			acc.dev.ComputeUtilPct = acc.dev.DutyCyclePct
			acc.hasDuty = true
		case "tpu_tensorcore_utilization", "tensorcore_utilization":
			acc.dev.TensorActivePct = clampPct(val)
			if !acc.hasDuty {
				acc.dev.ComputeUtilPct = acc.dev.TensorActivePct
			}
		case "tpu_hbm_memory_used_bytes", "memory_used":
			if v, ok := parseInt64Metric(val); ok {
				acc.dev.MemUsedBytes = v
			}
		case "tpu_hbm_memory_total_bytes", "memory_total":
			if v, ok := parseInt64Metric(val); ok {
				acc.dev.MemTotalBytes = v
			}
		case "tpu_memory_bandwidth_utilization", "memory_bandwidth_utilization":
			acc.dev.MemBandwidthUtilPct = clampPct(val)
		}
	})
	if err != nil {
		return nil, err
	}

	out := make([]engine.AcceleratorDeviceTelemetry, 0, len(byChip))
	for _, acc := range byChip {
		out = append(out, acc.dev)
	}
	return out, nil
}

func parseLLMMetricsStream(r io.Reader, ns, pod, runtimeHint string) (*engine.InferenceServingMetrics, error) {
	out := &engine.InferenceServingMetrics{
		Namespace: scrubK8sErrorText(ns),
		Pod:       scrubK8sErrorText(pod),
		Runtime:   runtimeHint,
	}
	var (
		ttftBuckets []histBucket
		tpotBuckets []histBucket
		itlBuckets  []histBucket
	)

	match := func(line string) bool {
		return hasMetricLinePrefix(line,
			"vllm:gpu_cache_usage_perc",
			"vllm:kv_cache_usage_perc",
			"vllm:num_requests_running",
			"vllm:num_requests_waiting",
			"vllm:num_preemptions_total",
			"vllm:time_to_first_token_seconds_bucket",
			"vllm:time_per_output_token_seconds_bucket",
			"vllm:inter_token_latency_seconds_bucket",
			"sglang:token_usage",
			"sglang:num_running_reqs",
			"sglang:num_queue_reqs",
			"sglang:time_to_first_token_seconds_bucket",
			"sglang:inter_token_latency_seconds_bucket",
			"jetstream_slots_used_percentage",
			"jetstream_kv_cache_usage",
			"jetstream_prefill_backlog_size",
			"jetstream_time_to_first_token_seconds_bucket",
			"jetstream_time_per_output_token_seconds_bucket",
			"nv_trt_llm_kv_cache_utilization",
			"trtllm:kv_cache_utilization",
			"nv_inference_pending_request_count",
		)
	}

	err := streamPromMetrics(r, match, func(name string, labels map[string]string, val float64) {
		out.Available = true
		if out.Runtime == "" {
			switch {
			case strings.HasPrefix(name, "vllm:"):
				out.Runtime = "vllm"
			case strings.HasPrefix(name, "sglang:"):
				out.Runtime = "sglang"
			case strings.HasPrefix(name, "jetstream_"):
				out.Runtime = "jetstream"
			case strings.HasPrefix(name, "nv_") || strings.HasPrefix(name, "trtllm:"):
				out.Runtime = "triton"
			}
		}

		switch name {
		case "vllm:gpu_cache_usage_perc", "vllm:kv_cache_usage_perc",
			"sglang:token_usage",
			"jetstream_slots_used_percentage", "jetstream_kv_cache_usage",
			"nv_trt_llm_kv_cache_utilization", "trtllm:kv_cache_utilization":
			pct := normalizeRatioToPct(val)
			if pct > out.KVCacheUsagePct {
				out.KVCacheUsagePct = pct
			}
		case "vllm:num_requests_running", "sglang:num_running_reqs":
			if v := int(math.Round(val)); v > 0 {
				out.RequestsRunning += v
			}
		case "vllm:num_requests_waiting", "sglang:num_queue_reqs",
			"jetstream_prefill_backlog_size", "nv_inference_pending_request_count":
			if v := int(math.Round(val)); v > 0 {
				out.RequestsWaiting += v
			}
		case "vllm:num_preemptions_total":
			if u, ok := parseUint64Metric(val); ok {
				out.PreemptionsTotal += u
			}
		case "vllm:time_to_first_token_seconds_bucket",
			"sglang:time_to_first_token_seconds_bucket",
			"jetstream_time_to_first_token_seconds_bucket":
			if le, ok := parseHistogramBound(labels["le"]); ok {
				ttftBuckets = append(ttftBuckets, histBucket{le: le, count: val})
			}
		case "vllm:time_per_output_token_seconds_bucket",
			"jetstream_time_per_output_token_seconds_bucket":
			if le, ok := parseHistogramBound(labels["le"]); ok {
				tpotBuckets = append(tpotBuckets, histBucket{le: le, count: val})
			}
		case "vllm:inter_token_latency_seconds_bucket",
			"sglang:inter_token_latency_seconds_bucket":
			if le, ok := parseHistogramBound(labels["le"]); ok {
				itlBuckets = append(itlBuckets, histBucket{le: le, count: val})
			}
		}
	})
	if err != nil {
		return nil, err
	}
	if len(ttftBuckets) > 0 {
		out.TTFTP95Ms = round2(estimateQuantileMs(ttftBuckets, 0.95))
	}
	if len(tpotBuckets) > 0 {
		out.TPOTP95Ms = round2(estimateQuantileMs(tpotBuckets, 0.95))
	}
	if len(itlBuckets) > 0 {
		out.ITLP95Ms = round2(estimateQuantileMs(itlBuckets, 0.95))
	}
	return out, nil
}

func clampPct(val float64) float64 {
	if math.IsNaN(val) || math.IsInf(val, 0) || val < 0 {
		return 0
	}
	if val > 100 {
		return 100
	}
	return round2(val)
}

func round2(v float64) float64 {
	return math.Round(v*100) / 100
}

func appendUniqueStr(slice []string, item string) []string {
	if item == "" || slices.Contains(slice, item) {
		return slice
	}
	return append(slice, item)
}

func appendDegradedUnique(list []string, note string) []string {
	clean := strings.TrimSpace(scrubK8sErrorText(note))
	if clean == "" || slices.Contains(list, clean) {
		return list
	}
	return append(list, clean)
}

func finalizeDegradedSources(list []string) []string {
	if len(list) == 0 {
		return nil
	}
	if len(list) > maxAccelDegradedNotes {
		return list[:maxAccelDegradedNotes]
	}
	return list
}
