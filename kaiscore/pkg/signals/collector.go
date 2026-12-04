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
		MemoryHeadroomPct:      100,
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

	// 3. OOMKills, restarts, exit codes.
	ooms, restarts, exitCodes := ExtractPodLifecycleStats(matchedPods)
	rep.OOMCount24h = ooms
	rep.RestartVelocityPerHr = math.Round((float64(restarts)/24.0)*100) / 100
	rep.ExitCodes = exitCodes

	// 4. CFS throttling & memory headroom from MetricsSnapshot.
	snap, mErr := c.reader.Metrics(ctx, ns)
	if mErr != nil || snap == nil || !snap.Available {
		reason := "metrics-server unavailable"
		if snap != nil && snap.DegradedReason != "" {
			reason = snap.DegradedReason
		}
		rep.DegradedSources = append(rep.DegradedSources, reason)
	} else {
		var totalPeriods, totalThrottled uint64
		minHeadroom := 100.0
		sawHeadroom := false
		for _, pm := range snap.Pods {
			if !podNames[pm.Name] {
				continue
			}
			for _, cm := range pm.Containers {
				totalPeriods += cm.CFSPeriods
				totalThrottled += cm.CFSThrottled
				if cm.CFSPeriods == 0 && cm.CFSThrottlePct > rep.CFSThrottlePct {
					rep.CFSThrottlePct = cm.CFSThrottlePct
				}
				if cm.MemoryLimitBytes > 0 {
					hr := ComputeMemoryHeadroomPct(cm.WorkingSetBytes, cm.MemoryLimitBytes)
					if !sawHeadroom || hr < minHeadroom {
						minHeadroom = hr
						sawHeadroom = true
					}
				}
			}
		}
		if totalPeriods > 0 {
			rep.CFSThrottlePct = ComputeCFSThrottlePct(totalPeriods, totalThrottled)
		}
		if sawHeadroom {
			rep.MemoryHeadroomPct = minHeadroom
		}
	}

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

	// 8. Readiness & Liveness probe failure events.
	if events, evErr := c.reader.List(ctx, engine.GVREvents, engine.ListOptions{Namespace: ns}); evErr == nil {
		for _, ev := range events {
			inv, _ := ev.Raw["involvedObject"].(map[string]any)
			if !podNames[fmt.Sprint(inv["name"])] {
				continue
			}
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
		rc, lErr := c.reader.PodLogs(ctx, podNS, p.Ref.Name, firstContainerName(p), engine.LogOptions{TailLines: 200})
		if lErr != nil || rc == nil {
			continue
		}
		lRep, samples, parseErr := ExtractLogMetrics(rc, c.scrubber, p.Ref, 5.0)
		_ = rc.Close()
		if parseErr != nil {
			continue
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

	sort.Strings(rep.DegradedSources)
	rep.Summary = buildPerformanceSummary(rep)
	return rep, nil
}

func firstContainerName(doc engine.ResourceDoc) string {
	spec, _ := doc.Raw["spec"].(map[string]any)
	containers, _ := spec["containers"].([]any)
	for _, item := range containers {
		cm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if name, ok := cm["name"].(string); ok && strings.TrimSpace(name) != "" {
			return name
		}
	}
	return ""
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
		if p.Ref.Name == workload || strings.HasPrefix(p.Ref.Name, workload+"-") || p.Labels["app"] == workload {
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
	if r.CFSThrottlePct >= 20 {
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
	if len(parts) == 0 {
		return fmt.Sprintf("Workload %s/%s healthy across K8s-native signals.", r.Target.Namespace, r.Target.Name)
	}
	return fmt.Sprintf("Workload %s/%s bottlenecks: %s.", r.Target.Namespace, r.Target.Name, strings.Join(parts, "; "))
}
