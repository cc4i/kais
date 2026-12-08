package signals

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// WorkloadComputeRow captures K8s-native compute headroom and resilience signals for one workload.
type WorkloadComputeRow struct {
	Target                    engine.ResourceRef `json:"target"`
	CFSThrottlePct            float64            `json:"cfsThrottlePct"`
	CFSDataUnavailable        bool               `json:"cfsDataUnavailable,omitempty"`
	MemoryHeadroomPct         float64            `json:"memoryHeadroomPct"`
	MemoryHeadroomUnavailable bool               `json:"memoryHeadroomUnavailable,omitempty"`
	OOMCount24h               int                `json:"oomCount24h"`
	TotalRestarts             int                `json:"totalRestarts"`
	HPACurrent                int32              `json:"hpaCurrent"`
	HPAMax                    int32              `json:"hpaMax"`
	HPASaturationPct          float64            `json:"hpaSaturationPct"`
	HasPDB                    bool               `json:"hasPDB"`
	PDBDisruptionsAllowed     int32              `json:"pdbDisruptionsAllowed"`
	Severity                  engine.Severity    `json:"severity"`
}

// ComputeCockpitReport aggregates namespace or cluster-wide workload saturation rows sorted worst-first.
type ComputeCockpitReport struct {
	Namespace                 string               `json:"namespace,omitempty"`
	Rows                      []WorkloadComputeRow `json:"rows,omitempty"`
	AvgCFSThrottlePct         float64              `json:"avgCfsThrottlePct"`
	CFSDataUnavailable        bool                 `json:"cfsDataUnavailable,omitempty"`
	MinMemoryHeadroomPct      float64              `json:"minMemoryHeadroomPct"`
	MemoryHeadroomUnavailable bool                 `json:"memoryHeadroomUnavailable,omitempty"`
	TotalOOM24h               int                  `json:"totalOom24h"`
	MaxHPASaturationPct       float64              `json:"maxHpaSaturationPct"`
	DegradedSources           []string             `json:"degradedSources,omitempty"`
}

// AnalyzeNamespaceCompute aggregates CFS throttling, memory headroom, 24h OOMs, HPA saturation,
// and PDB disruption headroom across all Deployments/StatefulSets/DaemonSets in ns (sorted worst-first).
func (c *Collector) AnalyzeNamespaceCompute(ctx context.Context, ns string) (*ComputeCockpitReport, error) {
	if c.reader == nil {
		return nil, fmt.Errorf("cluster reader is nil")
	}

	opts := engine.ListOptions{Namespace: ns}
	deploys, err := c.reader.List(ctx, engine.GVRDeployments, opts)
	if err != nil {
		return nil, fmt.Errorf("list deployments: %w", err)
	}
	sts, _ := c.reader.List(ctx, engine.GVRStatefulSets, opts)
	ds, _ := c.reader.List(ctx, engine.GVRDaemonSets, opts)
	workloads := make([]engine.ResourceDoc, 0, len(deploys)+len(sts)+len(ds))
	workloads = append(workloads, deploys...)
	workloads = append(workloads, sts...)
	workloads = append(workloads, ds...)

	pods, err := c.reader.List(ctx, engine.GVRPods, opts)
	if err != nil {
		return nil, fmt.Errorf("list pods: %w", err)
	}
	hpas, _ := c.reader.List(ctx, engine.GVRHorizontalPodAutoscalers, opts)
	pdbs, _ := c.reader.List(ctx, engine.GVRPodDisruptionBudgets, opts)

	rep := &ComputeCockpitReport{
		Namespace: ns,
	}

	snap, mErr := c.reader.Metrics(ctx, ns)
	if mErr != nil || snap == nil || !snap.Available {
		reason := "metrics-server unavailable"
		if snap != nil && snap.DegradedReason != "" {
			reason = snap.DegradedReason
		}
		rep.DegradedSources = appendUniqueString(rep.DegradedSources, c.scrubTelemetry(reason))
	}
	podMetricsByKey := indexPodMetrics(snap, ns)

	matchedByWorkload := make([][]engine.ResourceDoc, len(workloads))
	var allMatchedPods []engine.ResourceDoc
	seenMatchedPod := make(map[string]bool)
	for i, w := range workloads {
		var selector map[string]string
		if spec, ok := w.Raw["spec"].(map[string]any); ok {
			selector = extractMatchLabels(spec["selector"])
		}
		var nsPods []engine.ResourceDoc
		for _, p := range pods {
			if p.Ref.Namespace == w.Ref.Namespace {
				nsPods = append(nsPods, p)
			}
		}
		matched := filterPodsForWorkload(nsPods, selector, w.Ref.Name)
		matchedByWorkload[i] = matched
		for _, p := range matched {
			k := podKey(p.Ref.Namespace, ns, p.Ref.Name)
			if !seenMatchedPod[k] {
				seenMatchedPod[k] = true
				allMatchedPods = append(allMatchedPods, p)
			}
		}
	}

	nodeStatsByPod, nsDegraded := c.collectNodeStats(ctx, allMatchedPods, ns)
	for _, reason := range nsDegraded {
		rep.DegradedSources = appendUniqueString(rep.DegradedSources, reason)
	}
	podLimits := extractPodMemoryLimits(allMatchedPods, ns)

	now := time.Now().UTC()
	var cfsSum float64
	cfsRows := 0
	memRows := 0
	minHeadroom := 100.0
	for i, w := range workloads {
		row := computeWorkloadRow(w, matchedByWorkload[i], hpas, pdbs, podMetricsByKey, nodeStatsByPod, podLimits, now)
		rep.Rows = append(rep.Rows, row)
		if !row.CFSDataUnavailable {
			cfsSum += row.CFSThrottlePct
			cfsRows++
		}
		if !row.MemoryHeadroomUnavailable {
			if memRows == 0 || row.MemoryHeadroomPct < minHeadroom {
				minHeadroom = row.MemoryHeadroomPct
			}
			memRows++
		}
		rep.TotalOOM24h += row.OOMCount24h
		if row.HPASaturationPct > rep.MaxHPASaturationPct {
			rep.MaxHPASaturationPct = row.HPASaturationPct
		}
	}
	if cfsRows > 0 {
		rep.AvgCFSThrottlePct = math.Round((cfsSum/float64(cfsRows))*100) / 100
	} else {
		rep.CFSDataUnavailable = true
	}
	if memRows > 0 {
		rep.MinMemoryHeadroomPct = minHeadroom
	} else {
		rep.MemoryHeadroomUnavailable = true
	}
	sort.Strings(rep.DegradedSources)

	sort.SliceStable(rep.Rows, func(i, j int) bool {
		ri, rj := computeSeverityRank(rep.Rows[i].Severity), computeSeverityRank(rep.Rows[j].Severity)
		if ri != rj {
			return ri < rj
		}
		scoreI := computeRowPressureScore(rep.Rows[i])
		scoreJ := computeRowPressureScore(rep.Rows[j])
		if scoreI != scoreJ {
			return scoreI > scoreJ
		}
		return rep.Rows[i].Target.FQN() < rep.Rows[j].Target.FQN()
	})

	return rep, nil
}

func computeWorkloadRow(
	w engine.ResourceDoc,
	matched []engine.ResourceDoc,
	hpas []engine.ResourceDoc,
	pdbs []engine.ResourceDoc,
	podMetrics map[string]engine.PodMetrics,
	nodeStats map[string][]engine.ContainerStatsSample,
	podLimits map[string]map[string]int64,
	now time.Time,
) WorkloadComputeRow {
	ooms, restarts, _ := ExtractPodLifecycleStatsAt(matched, now)

	cfsPct, cfsUnavailable, memHeadroomPct, memUnavailable := computeCFSAndMemoryHeadroom(
		matched, w.Ref.Namespace, podMetrics, nodeStats, podLimits,
	)

	row := WorkloadComputeRow{
		Target:                    w.Ref,
		CFSThrottlePct:            cfsPct,
		CFSDataUnavailable:        cfsUnavailable,
		MemoryHeadroomPct:         memHeadroomPct,
		MemoryHeadroomUnavailable: memUnavailable,
		OOMCount24h:               ooms,
		TotalRestarts:             restarts,
		Severity:                  engine.SeverityInfo,
	}

	for _, h := range hpas {
		if h.Ref.Namespace != w.Ref.Namespace {
			continue
		}
		spec, _ := h.Raw["spec"].(map[string]any)
		ref, _ := spec["scaleTargetRef"].(map[string]any)
		if fmt.Sprint(ref["name"]) != w.Ref.Name {
			continue
		}
		status, _ := h.Raw["status"].(map[string]any)
		row.HPACurrent = clampInt32(toInt(status["currentReplicas"]))
		row.HPAMax = clampInt32(toInt(spec["maxReplicas"]))
		if row.HPAMax > 0 {
			row.HPASaturationPct = math.Round((float64(row.HPACurrent)/float64(row.HPAMax)*100.0)*100) / 100
		}
		break
	}

	for _, pdb := range pdbs {
		if pdb.Ref.Namespace != w.Ref.Namespace {
			continue
		}
		spec, _ := pdb.Raw["spec"].(map[string]any)
		selMap := extractMatchLabels(spec["selector"])
		if matchesAnyPod(matched, selMap) || strings.Contains(pdb.Ref.Name, w.Ref.Name) {
			status, _ := pdb.Raw["status"].(map[string]any)
			row.HasPDB = true
			row.PDBDisruptionsAllowed = clampInt32(toInt(status["disruptionsAllowed"]))
			break
		}
	}

	cfsCrit := !row.CFSDataUnavailable && row.CFSThrottlePct >= 50
	cfsWarn := !row.CFSDataUnavailable && row.CFSThrottlePct >= 25
	memCrit := !row.MemoryHeadroomUnavailable && row.MemoryHeadroomPct <= 15
	memWarn := !row.MemoryHeadroomUnavailable && row.MemoryHeadroomPct <= 30

	switch {
	case row.OOMCount24h > 0 || cfsCrit || memCrit || (row.HasPDB && row.PDBDisruptionsAllowed == 0):
		row.Severity = engine.SeverityCritical
	case cfsWarn || memWarn || row.HPASaturationPct >= 90 || row.TotalRestarts > 0:
		row.Severity = engine.SeverityWarning
	}
	return row
}

func computeRowPressureScore(r WorkloadComputeRow) float64 {
	score := float64(r.OOMCount24h * 100)
	if !r.CFSDataUnavailable {
		score += r.CFSThrottlePct
	}
	if !r.MemoryHeadroomUnavailable {
		score += 100 - r.MemoryHeadroomPct
	}
	return score
}

func computeSeverityRank(s engine.Severity) int {
	switch s {
	case engine.SeverityCritical:
		return 0
	case engine.SeverityWarning:
		return 1
	default:
		return 2
	}
}
