package signals

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// WorkloadComputeRow captures K8s-native compute headroom and resilience signals for one workload.
type WorkloadComputeRow struct {
	Target                engine.ResourceRef `json:"target"`
	CFSThrottlePct        float64            `json:"cfsThrottlePct"`
	MemoryHeadroomPct     float64            `json:"memoryHeadroomPct"`
	OOMCount24h           int                `json:"oomCount24h"`
	TotalRestarts         int                `json:"totalRestarts"`
	HPACurrent            int32              `json:"hpaCurrent"`
	HPAMax                int32              `json:"hpaMax"`
	HPASaturationPct      float64            `json:"hpaSaturationPct"`
	HasPDB                bool               `json:"hasPDB"`
	PDBDisruptionsAllowed int32              `json:"pdbDisruptionsAllowed"`
	Severity              engine.Severity    `json:"severity"`
}

// ComputeCockpitReport aggregates namespace or cluster-wide workload saturation rows sorted worst-first.
type ComputeCockpitReport struct {
	Namespace            string               `json:"namespace,omitempty"`
	Rows                 []WorkloadComputeRow `json:"rows,omitempty"`
	AvgCFSThrottlePct    float64              `json:"avgCfsThrottlePct"`
	MinMemoryHeadroomPct float64              `json:"minMemoryHeadroomPct"`
	TotalOOM24h          int                  `json:"totalOom24h"`
	MaxHPASaturationPct  float64              `json:"maxHpaSaturationPct"`
	DegradedSources      []string             `json:"degradedSources,omitempty"`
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
		Namespace:            ns,
		MinMemoryHeadroomPct: 100,
	}

	snap, mErr := c.reader.Metrics(ctx, ns)
	if mErr != nil || snap == nil || !snap.Available {
		reason := "metrics-server unavailable"
		if snap != nil && snap.DegradedReason != "" {
			reason = snap.DegradedReason
		}
		rep.DegradedSources = append(rep.DegradedSources, reason)
	}

	podMetricsByKey := make(map[string]engine.PodMetrics)
	if snap != nil && snap.Available {
		for _, pm := range snap.Pods {
			podMetricsByKey[pm.Namespace+"/"+pm.Name] = pm
		}
	}

	var cfsSum float64
	for _, w := range workloads {
		row := computeWorkloadRow(w, pods, hpas, pdbs, podMetricsByKey)
		rep.Rows = append(rep.Rows, row)
		cfsSum += row.CFSThrottlePct
		if row.MemoryHeadroomPct < rep.MinMemoryHeadroomPct {
			rep.MinMemoryHeadroomPct = row.MemoryHeadroomPct
		}
		rep.TotalOOM24h += row.OOMCount24h
		if row.HPASaturationPct > rep.MaxHPASaturationPct {
			rep.MaxHPASaturationPct = row.HPASaturationPct
		}
	}
	if len(rep.Rows) > 0 {
		rep.AvgCFSThrottlePct = math.Round((cfsSum/float64(len(rep.Rows)))*100) / 100
	}
	sort.Strings(rep.DegradedSources)

	sort.SliceStable(rep.Rows, func(i, j int) bool {
		ri, rj := computeSeverityRank(rep.Rows[i].Severity), computeSeverityRank(rep.Rows[j].Severity)
		if ri != rj {
			return ri < rj
		}
		scoreI := float64(rep.Rows[i].OOMCount24h*100) + rep.Rows[i].CFSThrottlePct + (100 - rep.Rows[i].MemoryHeadroomPct)
		scoreJ := float64(rep.Rows[j].OOMCount24h*100) + rep.Rows[j].CFSThrottlePct + (100 - rep.Rows[j].MemoryHeadroomPct)
		if scoreI != scoreJ {
			return scoreI > scoreJ
		}
		return rep.Rows[i].Target.FQN() < rep.Rows[j].Target.FQN()
	})

	return rep, nil
}

func computeWorkloadRow(
	w engine.ResourceDoc,
	allPods []engine.ResourceDoc,
	hpas []engine.ResourceDoc,
	pdbs []engine.ResourceDoc,
	podMetrics map[string]engine.PodMetrics,
) WorkloadComputeRow {
	var selector map[string]string
	if spec, ok := w.Raw["spec"].(map[string]any); ok {
		selector = extractMatchLabels(spec["selector"])
	}
	var nsPods []engine.ResourceDoc
	for _, p := range allPods {
		if p.Ref.Namespace == w.Ref.Namespace {
			nsPods = append(nsPods, p)
		}
	}
	matched := filterPodsForWorkload(nsPods, selector, w.Ref.Name)
	ooms, restarts, _ := ExtractPodLifecycleStats(matched)

	row := WorkloadComputeRow{
		Target:            w.Ref,
		MemoryHeadroomPct: 100,
		OOMCount24h:       ooms,
		TotalRestarts:     restarts,
		Severity:          engine.SeverityInfo,
	}

	var totalPeriods, totalThrottled uint64
	minHeadroom := 100.0
	sawHeadroom := false
	for _, p := range matched {
		pm, ok := podMetrics[p.Ref.Namespace+"/"+p.Ref.Name]
		if !ok {
			continue
		}
		for _, cm := range pm.Containers {
			totalPeriods += cm.CFSPeriods
			totalThrottled += cm.CFSThrottled
			if cm.CFSPeriods == 0 && cm.CFSThrottlePct > row.CFSThrottlePct {
				row.CFSThrottlePct = cm.CFSThrottlePct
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
		row.CFSThrottlePct = ComputeCFSThrottlePct(totalPeriods, totalThrottled)
	}
	if sawHeadroom {
		row.MemoryHeadroomPct = minHeadroom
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

	switch {
	case row.OOMCount24h > 0 || row.CFSThrottlePct >= 50 || row.MemoryHeadroomPct <= 15 || (row.HasPDB && row.PDBDisruptionsAllowed == 0):
		row.Severity = engine.SeverityCritical
	case row.CFSThrottlePct >= 25 || row.MemoryHeadroomPct <= 30 || row.HPASaturationPct >= 90 || row.TotalRestarts > 0:
		row.Severity = engine.SeverityWarning
	}
	return row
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
