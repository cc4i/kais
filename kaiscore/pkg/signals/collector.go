package signals

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// Collector gathers zero-setup K8s-native application performance signals over engine.ClusterReader.
type Collector struct {
	reader   engine.ClusterReader
	scrubber *redact.Scrubber
}

// NewCollector builds a Collector with default SafeProjection scrubbing when scrubber is nil.
func NewCollector(reader engine.ClusterReader, scrubber *redact.Scrubber) *Collector {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	return &Collector{reader: reader, scrubber: scrubber}
}

// AnalyzeWorkload builds an AppPerformanceReport for workload in ns without requiring external APMs.
func (c *Collector) AnalyzeWorkload(ctx context.Context, ns, workload string) (*engine.AppPerformanceReport, error) {
	if c.reader == nil {
		return nil, fmt.Errorf("cluster reader is nil")
	}
	rep := &engine.AppPerformanceReport{
		Target: engine.ResourceRef{
			Group:     "apps",
			Version:   "v1",
			Resource:  "deployments",
			Namespace: ns,
			Name:      workload,
		},
		GeneratedAt:            time.Now().UTC(),
		IngressBackendsHealthy: true,
		ExitCodes:              make(map[int32]int),
	}

	// 1. Resolve workload selector from Deployment/StatefulSet/DaemonSet if present.
	selector := c.resolveWorkloadSelector(ctx, ns, workload)

	// 2. Match target Pods.
	allPods, err := c.reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	matchedPods := filterPodsForWorkload(allPods, selector, workload)
	podNames := make(map[string]bool, len(matchedPods))
	for _, p := range matchedPods {
		podNames[p.Ref.Name] = true
	}

	// 3. OOMKills (24h windowed), pod-age restart velocity, exit codes.
	ooms, _, exitCodes := ExtractPodLifecycleStatsAt(matchedPods, rep.GeneratedAt)
	rep.OOMCount24h = ooms
	rep.RestartVelocityPerHr = computeWorkloadRestartVelocityPerHr(matchedPods, rep.GeneratedAt)
	rep.ExitCodes = exitCodes

	// 4. CFS throttling & memory headroom from optional NodeStatsProvider (cAdvisor),
	//    MetricsSnapshot (metrics-server / legacy counters), and Pod-spec memory limit fallback.
	snap, mErr := c.reader.Metrics(ctx, ns)
	if mErr != nil || snap == nil || !snap.Available {
		reason := "metrics-server unavailable"
		if snap != nil && snap.DegradedReason != "" {
			reason = snap.DegradedReason
		}
		rep.DegradedSources = appendUniqueString(rep.DegradedSources, c.scrubTelemetry(reason))
	}
	podMetricsByKey := indexPodMetrics(snap, ns)
	nodeStatsByPod, nsDegraded := c.collectNodeStats(ctx, matchedPods, ns)
	for _, reason := range nsDegraded {
		rep.DegradedSources = appendUniqueString(rep.DegradedSources, reason)
	}
	podLimits := extractPodMemoryLimits(matchedPods, ns)
	rep.CFSThrottlePct, rep.CFSDataUnavailable, rep.MemoryHeadroomPct, rep.MemoryHeadroomUnavailable = computeCFSAndMemoryHeadroom(
		matchedPods, ns, podMetricsByKey, nodeStatsByPod, podLimits,
	)

	// 5. HPA saturation.
	if hpas, hErr := c.reader.List(ctx, engine.GVRHorizontalPodAutoscalers, engine.ListOptions{Namespace: ns}); hErr == nil {
		for _, h := range hpas {
			spec, _ := h.Raw["spec"].(map[string]any)
			ref, _ := spec["scaleTargetRef"].(map[string]any)
			if fmt.Sprint(ref["name"]) != workload {
				continue
			}
			status, _ := h.Raw["status"].(map[string]any)
			cur := clampInt32(toInt(status["currentReplicas"]))
			maxR := clampInt32(toInt(spec["maxReplicas"]))
			rep.HPACurrentReplicas = cur
			rep.HPAMaxReplicas = maxR
			if maxR > 0 {
				rep.HPASaturationPct = math.Round((float64(cur)/float64(maxR)*100.0)*100) / 100
			}
			break
		}
	}

	// 6. PDB disruption headroom.
	if pdbs, pErr := c.reader.List(ctx, engine.GVRPodDisruptionBudgets, engine.ListOptions{Namespace: ns}); pErr == nil {
		for _, pdb := range pdbs {
			spec, _ := pdb.Raw["spec"].(map[string]any)
			selMap := extractMatchLabels(spec["selector"])
			if matchesAnyPod(matchedPods, selMap) || strings.Contains(pdb.Ref.Name, workload) {
				status, _ := pdb.Raw["status"].(map[string]any)
				rep.HasPDB = true
				rep.PDBDisruptionsAllowed = clampInt32(toInt(status["disruptionsAllowed"]))
				break
			}
		}
	}

	// 7. Services & EndpointSlices readiness.
	matchedServices := make(map[string]bool)
	if svcs, sErr := c.reader.List(ctx, engine.GVRServices, engine.ListOptions{Namespace: ns}); sErr == nil {
		for _, svc := range svcs {
			spec, _ := svc.Raw["spec"].(map[string]any)
			sel := stringMap(spec["selector"])
			if len(sel) > 0 && matchesAnyPod(matchedPods, sel) {
				matchedServices[svc.Ref.Name] = true
			}
		}
	}
	if len(matchedServices) > 0 {
		if slices, eErr := c.reader.List(ctx, engine.GVREndpointSlices, engine.ListOptions{Namespace: ns}); eErr == nil {
			for _, ep := range slices {
				svcName := ep.Labels["kubernetes.io/service-name"]
				if !matchedServices[svcName] {
					continue
				}
				if eps, ok := ep.Raw["endpoints"].([]any); ok {
					for _, e := range eps {
						em, ok := e.(map[string]any)
						if !ok {
							continue
						}
						rep.TotalEndpoints++
						if cond, ok := em["conditions"].(map[string]any); ok {
							if ready, ok := cond["ready"].(bool); ok && ready {
								rep.ReadyEndpoints++
							}
						}
					}
				}
			}
		}
		if rep.TotalEndpoints > 0 && rep.ReadyEndpoints == 0 {
			rep.IngressBackendsHealthy = false
		}
	}

	// 8. Readiness & Liveness probe failure events + post-scrub AI fault event classification.
	var aiSignalGroups [][]engine.AILogSignal
	if events, evErr := c.reader.List(ctx, engine.GVREvents, engine.ListOptions{Namespace: ns}); evErr == nil {
		var matchedEvents []engine.ResourceDoc
		for _, ev := range events {
			inv, _ := ev.Raw["involvedObject"].(map[string]any)
			if !podNames[fmt.Sprint(inv["name"])] {
				continue
			}
			matchedEvents = append(matchedEvents, ev)
			reason := strings.ToLower(fmt.Sprint(ev.Raw["reason"]))
			msg := strings.ToLower(fmt.Sprint(ev.Raw["message"]))
			count := toInt(ev.Raw["count"])
			if count <= 0 {
				count = 1
			}
			if reason == "unhealthy" || strings.Contains(msg, "probe failed") {
				if strings.Contains(msg, "readiness") {
					rep.ReadinessFailures += count
				}
				if strings.Contains(msg, "liveness") {
					rep.LivenessFailures += count
				}
			}
		}
		if evAI := ClassifyAIEvents(matchedEvents, c.effectiveScrubber()); len(evAI) > 0 {
			aiSignalGroups = append(aiSignalGroups, evAI)
		}
	}

	// 9. Streaming scrubbed container logs (up to 3 Pods to keep CLI latency crisp).
	totalErrLines := 0
	for i, p := range matchedPods {
		if i >= 3 {
			break
		}
		podNS := p.Ref.Namespace
		if podNS == "" {
			podNS = ns
		}
		rc, lErr := c.reader.PodLogs(ctx, podNS, p.Ref.Name, PickTargetContainer(p), engine.LogOptions{TailLines: 200})
		if lErr != nil || rc == nil {
			continue
		}
		lRep, samples, podAI, parseErr := ExtractLogMetricsWithAI(rc, c.effectiveScrubber(), p.Ref, 5.0, podPrimaryExitCode(p))
		_ = rc.Close()
		if parseErr != nil {
			continue
		}
		if len(podAI) > 0 {
			aiSignalGroups = append(aiSignalGroups, podAI)
		}
		totalErrLines += lRep.ErrorLines
		for _, s := range samples {
			if len(rep.LogSamples) < 10 {
				rep.LogSamples = append(rep.LogSamples, s)
			}
		}
		if lRep.P50Ms > rep.LatencyP50Ms {
			rep.LatencyP50Ms = lRep.P50Ms
		}
		if lRep.P95Ms > rep.LatencyP95Ms {
			rep.LatencyP95Ms = lRep.P95Ms
		}
		if lRep.P99Ms > rep.LatencyP99Ms {
			rep.LatencyP99Ms = lRep.P99Ms
		}
	}
	rep.LogErrorRatePerMin = math.Round((float64(totalErrLines)/5.0)*100) / 100
	rep.AILogSignals = MergeAILogSignals(aiSignalGroups...)

	// 10. Optional Dataplane V2 / Cilium eBPF network signals (node-scoped).
	c.collectNetworkSignals(ctx, ns, matchedPods, rep)

	// 11. Optional AI-accelerator telemetry (workload-scoped; silent no-op when unimplemented or CPU-only).
	c.collectAcceleratorSignals(ctx, ns, workload, matchedPods, rep)

	sort.Strings(rep.DegradedSources)
	rep.Summary = buildPerformanceSummary(rep)
	return rep, nil
}

// AnalyzeLogs extracts scrubbed anomaly clusters and latency percentiles for one Pod.
func (c *Collector) AnalyzeLogs(ctx context.Context, ns, pod, container string, opts engine.LogOptions) (*engine.LogAnomalyReport, error) {
	if c.reader == nil {
		return nil, fmt.Errorf("cluster reader is nil")
	}
	rc, err := c.reader.PodLogs(ctx, ns, pod, container, opts)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()
	target := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ns, Name: pod}
	rep, _, err := ExtractLogMetrics(rc, c.scrubber, target, 5.0)
	return rep, err
}

func (c *Collector) resolveWorkloadSelector(ctx context.Context, ns, workload string) map[string]string {
	for _, gvr := range []engine.GVR{engine.GVRDeployments, engine.GVRStatefulSets, engine.GVRDaemonSets} {
		doc, err := c.reader.Get(ctx, gvr, ns, workload)
		if err != nil || doc == nil {
			continue
		}
		if spec, ok := doc.Raw["spec"].(map[string]any); ok {
			if ml := extractMatchLabels(spec["selector"]); len(ml) > 0 {
				return ml
			}
		}
	}
	return nil
}

func filterPodsForWorkload(pods []engine.ResourceDoc, selector map[string]string, workload string) []engine.ResourceDoc {
	var matched []engine.ResourceDoc
	for _, p := range pods {
		if len(selector) > 0 && labelsMatch(p.Labels, selector) {
			matched = append(matched, p)
			continue
		}
		if p.Ref.Name == workload ||
			strings.HasPrefix(p.Ref.Name, workload+"-") ||
			p.Labels["app"] == workload ||
			p.Labels["app.kubernetes.io/name"] == workload ||
			p.Labels["jobset.sigs.k8s.io/jobset-name"] == workload ||
			p.Labels["leaderworkerset.sigs.k8s.io/name"] == workload ||
			p.Labels["batch.kubernetes.io/job-name"] == workload ||
			p.Labels["job-name"] == workload {
			matched = append(matched, p)
		}
	}
	return matched
}

func extractMatchLabels(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	if ml, ok := m["matchLabels"]; ok {
		return stringMap(ml)
	}
	return nil
}

func stringMap(raw any) map[string]string {
	m, ok := raw.(map[string]any)
	if !ok {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = fmt.Sprint(v)
	}
	return out
}

func labelsMatch(target, selector map[string]string) bool {
	if len(selector) == 0 {
		return false
	}
	for k, v := range selector {
		if target[k] != v {
			return false
		}
	}
	return true
}

func matchesAnyPod(pods []engine.ResourceDoc, selector map[string]string) bool {
	for _, p := range pods {
		if labelsMatch(p.Labels, selector) {
			return true
		}
	}
	return false
}

func buildPerformanceSummary(r *engine.AppPerformanceReport) string {
	var parts []string
	if !r.CFSDataUnavailable && r.CFSThrottlePct >= 20 {
		parts = append(parts, fmt.Sprintf("CPU CFS throttled %.1f%%", r.CFSThrottlePct))
	}
	if r.OOMCount24h > 0 {
		parts = append(parts, fmt.Sprintf("%d OOMKills (24h)", r.OOMCount24h))
	}
	if r.HPAMaxReplicas > 0 && r.HPASaturationPct >= 90 {
		parts = append(parts, fmt.Sprintf("HPA pinned %d/%d (%.0f%%)", r.HPACurrentReplicas, r.HPAMaxReplicas, r.HPASaturationPct))
	}
	if r.HasPDB && r.PDBDisruptionsAllowed == 0 {
		parts = append(parts, "PDB DisruptionsAllowed=0")
	}
	if r.ReadinessFailures > 0 || r.LivenessFailures > 0 {
		parts = append(parts, fmt.Sprintf("probe failures (readiness=%d liveness=%d)", r.ReadinessFailures, r.LivenessFailures))
	}
	if r.LogErrorRatePerMin > 0 || r.LatencyP95Ms >= 250 {
		parts = append(parts, fmt.Sprintf("logs %.1f err/m, p95=%.0fms", r.LogErrorRatePerMin, r.LatencyP95Ms))
	}
	if ns := r.NetworkSignals; ns != nil && ns.Available {
		if ns.DropRatePerS > 0 {
			dropPart := fmt.Sprintf("eBPF drops %.1f/s", ns.DropRatePerS)
			if len(ns.TopDropReasons) > 0 && strings.TrimSpace(ns.TopDropReasons[0].Reason) != "" {
				dropPart = fmt.Sprintf("eBPF drops %.1f/s (%s)", ns.DropRatePerS, strings.TrimSpace(ns.TopDropReasons[0].Reason))
			}
			parts = append(parts, dropPart)
		}
		if ns.TCPRSTRatePerS >= 5 {
			parts = append(parts, fmt.Sprintf("TCP RST %.1f/s", ns.TCPRSTRatePerS))
		}
		if ns.ConntrackUsagePct >= 80 {
			parts = append(parts, fmt.Sprintf("conntrack %.0f%%", ns.ConntrackUsagePct))
		}
		if ns.BPFMapPressurePct >= 80 {
			parts = append(parts, fmt.Sprintf("BPF map pressure %.0f%%", ns.BPFMapPressurePct))
		}
		if ns.TotalAnetdPods > 0 && ns.HealthyAnetdPods < ns.TotalAnetdPods {
			parts = append(parts, fmt.Sprintf("anetd %d/%d ready", ns.HealthyAnetdPods, ns.TotalAnetdPods))
		}
		if ns.DNSAvailable && ns.DNSErrorRatePerS > 0 {
			parts = append(parts, fmt.Sprintf("DNS %.1f err/s", ns.DNSErrorRatePerS))
		}
		if ns.HTTPL7Available && (ns.HTTP5xxRatePerS > 0 || ns.HTTPP95Ms >= 250) {
			parts = append(parts, fmt.Sprintf("HTTP L7 %.1f 5xx/s, p95=%.0fms", ns.HTTP5xxRatePerS, ns.HTTPP95Ms))
		}
	}
	if len(r.AILogSignals) > 0 {
		aiTags := make([]string, 0, min(len(r.AILogSignals), 4))
		for i, sig := range r.AILogSignals {
			if i >= 4 {
				break
			}
			aiTags = append(aiTags, fmt.Sprintf("%s(%d)", sig.Category, sig.Count))
		}
		parts = append(parts, "AI faults "+strings.Join(aiTags, ", "))
	}
	if as := r.AcceleratorSignals; as != nil && as.Detected {
		if as.Summary.ActiveXIDErrors > 0 {
			parts = append(parts, fmt.Sprintf("%d GPU XID error(s)", as.Summary.ActiveXIDErrors))
		}
		if as.Summary.ECCDoubleBitErrors > 0 {
			parts = append(parts, fmt.Sprintf("%d ECC DBE", as.Summary.ECCDoubleBitErrors))
		}
		if as.Summary.ThermalThrottleCount > 0 {
			parts = append(parts, fmt.Sprintf("%d thermal throttled", as.Summary.ThermalThrottleCount))
		}
		if as.Summary.IncompleteSlices > 0 || as.Summary.DegradedSlices > 0 {
			parts = append(parts, fmt.Sprintf("TPU slices degraded=%d incomplete=%d", as.Summary.DegradedSlices, as.Summary.IncompleteSlices))
		}
		if as.Summary.GangLockWastedDevices > 0 {
			parts = append(parts, fmt.Sprintf("%d gang-locked device(s)", as.Summary.GangLockWastedDevices))
		}
		var maxKV float64
		for _, inf := range as.Inference {
			if inf.Available && inf.KVCacheUsagePct > maxKV {
				maxKV = inf.KVCacheUsagePct
			}
		}
		if maxKV >= 80 {
			parts = append(parts, fmt.Sprintf("LLM KV-cache %.0f%%", maxKV))
		}
	}
	if len(parts) == 0 {
		return fmt.Sprintf("Workload %s/%s healthy across K8s-native signals.", r.Target.Namespace, r.Target.Name)
	}
	return fmt.Sprintf("Workload %s/%s bottlenecks: %s.", r.Target.Namespace, r.Target.Name, strings.Join(parts, "; "))
}

func (c *Collector) effectiveScrubber() *redact.Scrubber {
	if c != nil && c.scrubber != nil {
		return c.scrubber
	}
	return redact.DefaultScrubber()
}

func (c *Collector) scrubTelemetry(s string) string {
	if s == "" {
		return ""
	}
	sc := c.effectiveScrubber()
	return sc.ScrubInlineKV(sc.ScrubText(redact.SanitizeURLsInText(s)))
}

func (c *Collector) collectNodeStats(ctx context.Context, pods []engine.ResourceDoc, fallbackNS string) (map[string][]engine.ContainerStatsSample, []string) {
	nsp, ok := engine.AsNodeStatsProvider(c.reader)
	if !ok {
		return nil, nil
	}
	nodeNames, _ := extractWorkloadNodeAndPodNames(pods)
	if len(nodeNames) == 0 {
		return nil, nil
	}
	snap, err := nsp.NodeStats(ctx, nodeNames)
	var degraded []string
	if err != nil && snap == nil {
		degraded = appendUniqueString(degraded, c.scrubTelemetry(fmt.Sprintf("kubelet cAdvisor unavailable: %v", err)))
		return nil, degraded
	}
	if snap == nil {
		return nil, nil
	}
	if reason := strings.TrimSpace(snap.DegradedReason); reason != "" {
		degraded = appendUniqueString(degraded, c.scrubTelemetry(reason))
	} else if err != nil {
		degraded = appendUniqueString(degraded, c.scrubTelemetry(fmt.Sprintf("kubelet cAdvisor unavailable: %v", err)))
	}
	if len(snap.Containers) == 0 {
		return nil, degraded
	}
	byPod := make(map[string][]engine.ContainerStatsSample)
	for _, sample := range snap.Containers {
		cName := strings.TrimSpace(sample.Container)
		if cName == "" || cName == "POD" {
			continue
		}
		key := podKey(sample.Namespace, fallbackNS, sample.Pod)
		byPod[key] = append(byPod[key], sample)
	}
	return byPod, degraded
}

func indexPodMetrics(snap *engine.MetricsSnapshot, fallbackNS string) map[string]engine.PodMetrics {
	if snap == nil || !snap.Available || len(snap.Pods) == 0 {
		return nil
	}
	out := make(map[string]engine.PodMetrics, len(snap.Pods))
	for _, pm := range snap.Pods {
		out[podKey(pm.Namespace, fallbackNS, pm.Name)] = pm
	}
	return out
}

func extractPodMemoryLimits(pods []engine.ResourceDoc, fallbackNS string) map[string]map[string]int64 {
	out := make(map[string]map[string]int64)
	for _, p := range pods {
		spec, ok := p.Raw["spec"].(map[string]any)
		if !ok {
			continue
		}
		containers, ok := spec["containers"].([]any)
		if !ok {
			continue
		}
		key := podKey(p.Ref.Namespace, fallbackNS, p.Ref.Name)
		for _, item := range containers {
			cm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			cName := strings.TrimSpace(stringField(cm["name"]))
			if cName == "" {
				continue
			}
			res, ok := cm["resources"].(map[string]any)
			if !ok {
				continue
			}
			limits, ok := res["limits"].(map[string]any)
			if !ok {
				continue
			}
			rawMem := strings.TrimSpace(stringField(limits["memory"]))
			if rawMem == "" {
				continue
			}
			if limitBytes, ok := engine.ParseQuantityBytes(rawMem); ok && limitBytes > 0 {
				if out[key] == nil {
					out[key] = make(map[string]int64)
				}
				out[key][cName] = limitBytes
			}
		}
	}
	return out
}

type cfsSample struct {
	periods   uint64
	throttled uint64
	pct       float64
}

func computeCFSAndMemoryHeadroom(
	pods []engine.ResourceDoc,
	fallbackNS string,
	podMetrics map[string]engine.PodMetrics,
	nodeStats map[string][]engine.ContainerStatsSample,
	podLimits map[string]map[string]int64,
) (cfsPct float64, cfsUnavailable bool, memHeadroomPct float64, memUnavailable bool) {
	var cfsSamples []cfsSample
	minHeadroom := 100.0
	sawHeadroom := false

	for _, p := range pods {
		key := podKey(p.Ref.Namespace, fallbackNS, p.Ref.Name)
		nsList := nodeStats[key]
		pm := podMetrics[key]
		specLimits := podLimits[key]

		var order []string
		seen := make(map[string]bool)
		nsByName := make(map[string]engine.ContainerStatsSample, len(nsList))
		for _, s := range nsList {
			cName := strings.TrimSpace(s.Container)
			if cName == "" || cName == "POD" {
				continue
			}
			nsByName[cName] = s
			if !seen[cName] {
				seen[cName] = true
				order = append(order, cName)
			}
		}
		mByName := make(map[string]engine.ContainerMetrics, len(pm.Containers))
		for _, cm := range pm.Containers {
			cName := strings.TrimSpace(cm.Name)
			mByName[cName] = cm
			if !seen[cName] {
				seen[cName] = true
				order = append(order, cName)
			}
		}

		for _, cName := range order {
			nsSample, hasNS := nsByName[cName]
			mSample, hasM := mByName[cName]

			switch {
			case hasNS && (nsSample.CFSPeriods > 0 || nsSample.CFSThrottlePct > 0):
				cfsSamples = append(cfsSamples, cfsSample{
					periods:   nsSample.CFSPeriods,
					throttled: nsSample.CFSThrottled,
					pct:       nsSample.CFSThrottlePct,
				})
			case hasM && (mSample.CFSPeriods > 0 || mSample.CFSThrottlePct > 0):
				cfsSamples = append(cfsSamples, cfsSample{
					periods:   mSample.CFSPeriods,
					throttled: mSample.CFSThrottled,
					pct:       mSample.CFSThrottlePct,
				})
			}

			var usageBytes int64
			hasUsage := false
			switch {
			case hasNS && nsSample.WorkingSetBytes > 0:
				usageBytes = nsSample.WorkingSetBytes
				hasUsage = true
			case hasM && mSample.WorkingSetBytes > 0:
				usageBytes = mSample.WorkingSetBytes
				hasUsage = true
			case hasM && mSample.MemoryBytes > 0:
				usageBytes = mSample.MemoryBytes
				hasUsage = true
			case (hasNS && nsSample.MemoryLimitBytes > 0) || (hasM && mSample.MemoryLimitBytes > 0):
				usageBytes = 0
				hasUsage = true
			}

			var limitBytes int64
			switch {
			case hasNS && nsSample.MemoryLimitBytes > 0:
				limitBytes = nsSample.MemoryLimitBytes
			case hasM && mSample.MemoryLimitBytes > 0:
				limitBytes = mSample.MemoryLimitBytes
			case specLimits[cName] > 0:
				limitBytes = specLimits[cName]
			}

			if hasUsage && limitBytes > 0 {
				hr := ComputeMemoryHeadroomPct(usageBytes, limitBytes)
				if !sawHeadroom || hr < minHeadroom {
					minHeadroom = hr
					sawHeadroom = true
				}
			}
		}
	}

	cfsVal, sawCFS := aggregateCFSSamples(cfsSamples)
	if !sawCFS {
		cfsUnavailable = true
		cfsPct = 0
	} else {
		cfsPct = cfsVal
	}

	if !sawHeadroom {
		memUnavailable = true
		memHeadroomPct = 0
	} else {
		memHeadroomPct = minHeadroom
	}
	return cfsPct, cfsUnavailable, memHeadroomPct, memUnavailable
}

func aggregateCFSSamples(samples []cfsSample) (float64, bool) {
	if len(samples) == 0 {
		return 0, false
	}
	anyExplicitPct := false
	for _, s := range samples {
		if s.pct > 0 {
			anyExplicitPct = true
			break
		}
	}
	if !anyExplicitPct {
		var totalPeriods, totalThrottled uint64
		for _, s := range samples {
			totalPeriods += s.periods
			totalThrottled += s.throttled
		}
		if totalPeriods == 0 {
			return 0, false
		}
		return ComputeCFSThrottlePct(totalPeriods, totalThrottled), true
	}

	var weightedSum, weightTotal, maxPctOnly float64
	for _, s := range samples {
		if s.periods > 0 {
			samplePct := clampPct(s.pct)
			if s.pct <= 0 {
				samplePct = ComputeCFSThrottlePct(s.periods, s.throttled)
			}
			weightedSum += samplePct * float64(s.periods)
			weightTotal += float64(s.periods)
		} else if s.pct > 0 {
			if p := clampPct(s.pct); p > maxPctOnly {
				maxPctOnly = p
			}
		}
	}
	if weightTotal > 0 {
		avg := math.Round((weightedSum/weightTotal)*100) / 100
		if maxPctOnly > avg {
			return math.Round(maxPctOnly*100) / 100, true
		}
		return avg, true
	}
	return math.Round(maxPctOnly*100) / 100, true
}

func podKey(ns, fallbackNS, name string) string {
	effNS := strings.TrimSpace(ns)
	if effNS == "" {
		effNS = strings.TrimSpace(fallbackNS)
	}
	return effNS + "/" + strings.TrimSpace(name)
}

func (c *Collector) collectNetworkSignals(ctx context.Context, ns string, matchedPods []engine.ResourceDoc, rep *engine.AppPerformanceReport) {
	ntp, ok := engine.AsNetworkTelemetryProvider(c.reader)
	if !ok {
		return
	}
	nodeNames, podNames := extractWorkloadNodeAndPodNames(matchedPods)
	sig, err := ntp.NetworkSignals(ctx, engine.NetworkSignalsQuery{
		Namespace: ns,
		NodeNames: nodeNames,
		PodNames:  podNames,
	})
	if err != nil && sig == nil {
		reason := c.scrubTelemetry(fmt.Sprintf("network signals unavailable: %v", err))
		rep.NetworkSignals = &engine.NetworkSignals{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: reason,
		}
		rep.DegradedSources = appendUniqueString(rep.DegradedSources, reason)
		return
	}
	if sig == nil {
		return
	}
	cp := c.sanitizeNetworkSignals(sig)
	if err != nil && strings.TrimSpace(cp.DegradedReason) == "" {
		cp.DegradedReason = c.scrubTelemetry(fmt.Sprintf("network signals unavailable: %v", err))
	}
	rep.NetworkSignals = cp
	if reason := strings.TrimSpace(cp.DegradedReason); reason != "" {
		rep.DegradedSources = appendUniqueString(rep.DegradedSources, reason)
	}
}

func (c *Collector) sanitizeNetworkSignals(sig *engine.NetworkSignals) *engine.NetworkSignals {
	cp := *sig
	cp.Source = c.scrubTelemetry(cp.Source)
	cp.DegradedReason = c.scrubTelemetry(cp.DegradedReason)
	cp.EgressFlowsPerS = sanitizeNonNegativeFloat(cp.EgressFlowsPerS)
	cp.IngressFlowsPerS = sanitizeNonNegativeFloat(cp.IngressFlowsPerS)
	cp.DropRatePerS = sanitizeNonNegativeFloat(cp.DropRatePerS)
	cp.TCPRSTRatePerS = sanitizeNonNegativeFloat(cp.TCPRSTRatePerS)
	cp.ICMPRatePerS = sanitizeNonNegativeFloat(cp.ICMPRatePerS)
	cp.ConntrackUsagePct = clampPct(cp.ConntrackUsagePct)
	cp.BPFMapPressurePct = clampPct(cp.BPFMapPressurePct)
	if cp.DNSAvailable {
		cp.DNSErrorRatePerS = sanitizeNonNegativeFloat(cp.DNSErrorRatePerS)
	} else {
		cp.DNSErrorRatePerS = 0
	}
	if cp.HTTPL7Available {
		cp.HTTP5xxRatePerS = sanitizeNonNegativeFloat(cp.HTTP5xxRatePerS)
		cp.HTTPP95Ms = sanitizeNonNegativeFloat(cp.HTTPP95Ms)
	} else {
		cp.HTTP5xxRatePerS = 0
		cp.HTTPP95Ms = 0
	}
	if len(sig.TopDropReasons) > 0 {
		cp.TopDropReasons = make([]engine.DropReasonCount, len(sig.TopDropReasons))
		for i, r := range sig.TopDropReasons {
			cp.TopDropReasons[i] = engine.DropReasonCount{
				Reason:    c.scrubTelemetry(r.Reason),
				Direction: c.scrubTelemetry(r.Direction),
				RatePerS:  sanitizeNonNegativeFloat(r.RatePerS),
				Total:     r.Total,
			}
		}
	}
	return &cp
}

func (c *Collector) collectAcceleratorSignals(
	ctx context.Context,
	ns, workload string,
	matchedPods []engine.ResourceDoc,
	rep *engine.AppPerformanceReport,
) {
	atp, ok := engine.AsAcceleratorTelemetryProvider(c.reader)
	if !ok {
		return
	}
	nodeNames, podNames := extractWorkloadNodeAndPodNames(matchedPods)
	sig, err := atp.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{
		Namespace:    ns,
		Workload:     workload,
		NodeNames:    nodeNames,
		PodNames:     podNames,
		IncludeTierB: true,
	})
	if err != nil && sig == nil {
		if !anyAcceleratorPods(matchedPods) {
			return
		}
		reason := c.scrubTelemetry(fmt.Sprintf("accelerator signals unavailable: %v", err))
		rep.AcceleratorSignals = &engine.AcceleratorSignals{
			Detected:        true,
			Timestamp:       rep.GeneratedAt,
			Namespace:       ns,
			Source:          "unavailable",
			DegradedSources: []string{reason},
		}
		rep.DegradedSources = appendUniqueString(rep.DegradedSources, reason)
		return
	}
	if sig == nil || !sig.Detected {
		return
	}

	cp := c.sanitizeAcceleratorSignals(sig)
	if err != nil {
		reason := c.scrubTelemetry(fmt.Sprintf("accelerator signals degraded: %v", err))
		cp.DegradedSources = appendUniqueString(cp.DegradedSources, reason)
	}
	if len(cp.AILogSignals) > 0 || len(rep.AILogSignals) > 0 {
		merged := MergeAILogSignals(rep.AILogSignals, cp.AILogSignals)
		rep.AILogSignals = merged
		cp.AILogSignals = merged
	}
	sort.Strings(cp.DegradedSources)
	rep.AcceleratorSignals = cp
	for _, reason := range cp.DegradedSources {
		rep.DegradedSources = appendUniqueString(rep.DegradedSources, reason)
	}
}

func (c *Collector) sanitizeAcceleratorSignals(sig *engine.AcceleratorSignals) *engine.AcceleratorSignals {
	cp := engine.CloneAcceleratorSignals(sig)
	if cp == nil {
		return nil
	}
	cp.Namespace = c.scrubTelemetry(cp.Namespace)
	cp.Source = c.scrubTelemetry(cp.Source)

	if cp.Summary.UtilizationAvailable {
		cp.Summary.AvgComputeUtilPct = clampPct(cp.Summary.AvgComputeUtilPct)
		cp.Summary.AvgMemoryUtilPct = clampPct(cp.Summary.AvgMemoryUtilPct)
	} else {
		cp.Summary.AvgComputeUtilPct = 0
		cp.Summary.AvgMemoryUtilPct = 0
	}
	for k, t := range cp.Summary.ByKind {
		for i, m := range t.Models {
			t.Models[i] = c.scrubTelemetry(m)
		}
		cp.Summary.ByKind[k] = t
	}

	for i := range cp.Nodes {
		n := &cp.Nodes[i]
		n.Name = c.scrubTelemetry(n.Name)
		n.Zone = c.scrubTelemetry(n.Zone)
		n.Model = c.scrubTelemetry(n.Model)
		n.MachineType = c.scrubTelemetry(n.MachineType)
		n.ProvisioningRequest = c.scrubTelemetry(n.ProvisioningRequest)
		n.TPUSlice = c.scrubTelemetry(n.TPUSlice)
		n.TPUTopology = c.scrubTelemetry(n.TPUTopology)
		n.TPUWorkerID = c.scrubTelemetry(n.TPUWorkerID)
		n.HealthSummary = c.scrubTelemetry(n.HealthSummary)
		if len(n.MIGProfiles) > 0 {
			scrubbedMIG := make(map[string]int64, len(n.MIGProfiles))
			for k, v := range n.MIGProfiles {
				scrubbedMIG[c.scrubTelemetry(k)] = v
			}
			n.MIGProfiles = scrubbedMIG
		}
		c.sanitizeTPUDynamicPartitions(n.DynamicPartitions)
		if n.UtilizationAvailable {
			n.ComputeUtilPct = clampPct(n.ComputeUtilPct)
			n.MemoryUtilPct = clampPct(n.MemoryUtilPct)
		} else {
			n.ComputeUtilPct = 0
			n.MemoryUtilPct = 0
		}
		n.TempC = sanitizeNonNegativeFloat(n.TempC)
		n.PowerWatts = sanitizeNonNegativeFloat(n.PowerWatts)
	}

	for i := range cp.TPUSlices {
		s := &cp.TPUSlices[i]
		s.Slice = c.scrubTelemetry(s.Slice)
		s.Accelerator = c.scrubTelemetry(s.Accelerator)
		s.Topology = c.scrubTelemetry(s.Topology)
		s.ProvisioningRequest = c.scrubTelemetry(s.ProvisioningRequest)
		s.Status = c.scrubTelemetry(s.Status)
		c.sanitizeTPUDynamicPartitions(s.DynamicPartitions)
		if s.DutyCycleAvailable {
			s.AvgDutyCyclePct = clampPct(s.AvgDutyCyclePct)
			s.AvgHBMUtilPct = clampPct(s.AvgHBMUtilPct)
		} else {
			s.AvgDutyCyclePct = 0
			s.AvgHBMUtilPct = 0
		}
	}

	for i := range cp.Devices {
		d := &cp.Devices[i]
		d.Node = c.scrubTelemetry(d.Node)
		d.Namespace = c.scrubTelemetry(d.Namespace)
		d.Pod = c.scrubTelemetry(d.Pod)
		d.Container = c.scrubTelemetry(d.Container)
		d.DeviceID = c.scrubTelemetry(d.DeviceID)
		d.MIGProfile = c.scrubTelemetry(d.MIGProfile)
		d.Source = c.scrubTelemetry(d.Source)
		for j, tr := range d.ThrottleReasons {
			d.ThrottleReasons[j] = c.scrubTelemetry(tr)
		}
		d.ComputeUtilPct = clampPct(d.ComputeUtilPct)
		d.TensorActivePct = clampPct(d.TensorActivePct)
		d.SMOccupancyPct = clampPct(d.SMOccupancyPct)
		d.DutyCyclePct = clampPct(d.DutyCyclePct)
		d.MemBandwidthUtilPct = clampPct(d.MemBandwidthUtilPct)
		d.TempC = sanitizeNonNegativeFloat(d.TempC)
		d.PowerWatts = sanitizeNonNegativeFloat(d.PowerWatts)
	}

	for i := range cp.Inference {
		inf := &cp.Inference[i]
		inf.Namespace = c.scrubTelemetry(inf.Namespace)
		inf.Pod = c.scrubTelemetry(inf.Pod)
		inf.Runtime = c.scrubTelemetry(inf.Runtime)
		if inf.Available {
			inf.KVCacheUsagePct = clampPct(inf.KVCacheUsagePct)
			inf.TTFTP95Ms = sanitizeNonNegativeFloat(inf.TTFTP95Ms)
			inf.TPOTP95Ms = sanitizeNonNegativeFloat(inf.TPOTP95Ms)
			inf.ITLP95Ms = sanitizeNonNegativeFloat(inf.ITLP95Ms)
		} else {
			inf.KVCacheUsagePct = 0
			inf.TTFTP95Ms = 0
			inf.TPOTP95Ms = 0
			inf.ITLP95Ms = 0
		}
	}

	for i := range cp.AILogSignals {
		cp.AILogSignals[i].Category = c.scrubTelemetry(cp.AILogSignals[i].Category)
		cp.AILogSignals[i].Sample = c.scrubTelemetry(cp.AILogSignals[i].Sample)
	}

	var scrubbedDegraded []string
	for _, ds := range cp.DegradedSources {
		scrubbedDegraded = appendUniqueString(scrubbedDegraded, c.scrubTelemetry(ds))
	}
	cp.DegradedSources = scrubbedDegraded
	return cp
}

func (c *Collector) sanitizeTPUDynamicPartitions(parts []engine.TPUDynamicPartition) {
	for i := range parts {
		parts[i].Shape = c.scrubTelemetry(parts[i].Shape)
		parts[i].PartitionID = c.scrubTelemetry(parts[i].PartitionID)
		parts[i].State = c.scrubTelemetry(parts[i].State)
		for j, nodeName := range parts[i].Nodes {
			parts[i].Nodes[j] = c.scrubTelemetry(nodeName)
		}
	}
}

func anyAcceleratorPods(pods []engine.ResourceDoc) bool {
	for _, p := range pods {
		if IsAcceleratorPod(p) {
			return true
		}
	}
	return false
}

func podPrimaryExitCode(pod engine.ResourceDoc) int32 {
	status, ok := pod.Raw["status"].(map[string]any)
	if !ok {
		return 0
	}
	for _, field := range []string{"containerStatuses", "initContainerStatuses"} {
		list, ok := status[field].([]any)
		if !ok {
			continue
		}
		for _, item := range list {
			cs, ok := item.(map[string]any)
			if !ok {
				continue
			}
			for _, stateKey := range []string{"lastState", "state"} {
				st, ok := cs[stateKey].(map[string]any)
				if !ok {
					continue
				}
				term, ok := st["terminated"].(map[string]any)
				if !ok {
					continue
				}
				if code := clampInt32(toInt(term["exitCode"])); code != 0 {
					return code
				}
			}
		}
	}
	return 0
}

func extractWorkloadNodeAndPodNames(pods []engine.ResourceDoc) (nodeNames, podNames []string) {
	seenNodes := make(map[string]bool)
	seenPods := make(map[string]bool, len(pods))
	for _, p := range pods {
		if name := strings.TrimSpace(p.Ref.Name); name != "" && !seenPods[name] {
			seenPods[name] = true
			podNames = append(podNames, name)
		}
		spec, _ := p.Raw["spec"].(map[string]any)
		if nodeName, ok := spec["nodeName"].(string); ok {
			nodeName = strings.TrimSpace(nodeName)
			if nodeName != "" && !seenNodes[nodeName] {
				seenNodes[nodeName] = true
				nodeNames = append(nodeNames, nodeName)
			}
		}
	}
	sort.Strings(nodeNames)
	sort.Strings(podNames)
	return nodeNames, podNames
}

func sanitizeNonNegativeFloat(v float64) float64 {
	if math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return 0
	}
	return v
}

func clampPct(v float64) float64 {
	v = sanitizeNonNegativeFloat(v)
	if v > 100 {
		return 100
	}
	return v
}

func appendUniqueString(items []string, val string) []string {
	val = strings.TrimSpace(val)
	if val == "" {
		return items
	}
	for _, existing := range items {
		if existing == val {
			return items
		}
	}
	return append(items, val)
}
