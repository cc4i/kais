package engine

import (
	"fmt"
	"strings"
)

const maxViewChips = 4

func clampChips(chips []ActionChip) []ActionChip {
	if len(chips) > maxViewChips {
		return append([]ActionChip(nil), chips[:maxViewChips]...)
	}
	return chips
}

// FormatHealthView renders a HealthReport as a DynamicTableView shared by Tier 0 and System 2 tools.
func FormatHealthView(rep *HealthReport, title string, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if title == "" {
		title = "Cluster Health Report"
	}
	if rep == nil {
		rep = &HealthReport{}
	}
	rows := make([]TableRow, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		ref := f.Resource
		rows = append(rows, TableRow{
			ID:       f.ID,
			Cells:    []string{string(f.Severity), f.Analyzer, f.Resource.FQN(), f.Title, f.Message},
			Ref:      &ref,
			Severity: f.Severity,
		})
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Upgrade Check", Command: "upgrade-check", Tier: TierLocalFast},
			{Hotkey: "2", Label: "Pods Table", Command: ":po", Tier: TierLocalFast},
		}
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		Title:      title,
		Subtitle:   fmt.Sprintf("Score %d/100 | %d finding(s) | %d incident(s) | %d analyzer(s)", rep.Score, len(rep.Findings), len(rep.Incidents), len(rep.Analyzers)),
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("SEVERITY", "ANALYZER", "RESOURCE", "TITLE", "MESSAGE"),
		Rows:       rows,
		Health:     rep,
		Chips:      clampChips(chips),
	}
}

func formatTargetChipCmd(verb string, ref ResourceRef) string {
	target := ref.Name
	if ref.Resource != "" && ref.Resource != "deployments" && target != "" {
		target = ref.Resource + "/" + target
	}
	cmd := strings.TrimSpace(verb + " " + target)
	if ref.Namespace != "" {
		cmd += " -n " + ref.Namespace
	}
	return cmd
}

// FormatPerfView renders an AppPerformanceReport as a PerformanceCanvasView.
func FormatPerfView(rep *AppPerformanceReport, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if rep == nil {
		rep = &AppPerformanceReport{}
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Inspect Topology", Command: formatTargetChipCmd("topo", rep.Target), Tier: TierLocalFast},
			{Hotkey: "2", Label: "Cluster Health", Command: "health", Tier: TierLocalFast},
		}
	}
	return &ViewSpec{
		Kind:        ViewPerformanceCanvas,
		Title:       fmt.Sprintf("Performance: %s", rep.Target.FQN()),
		Subtitle:    rep.Summary,
		Tier:        tier,
		RouterMode:  routerMode,
		Performance: rep,
		Chips:       clampChips(chips),
	}
}

// FormatGraphView renders a BlastRadiusView as a TopologyGraphView.
func FormatGraphView(bv *BlastRadiusView, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if bv == nil {
		bv = &BlastRadiusView{}
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Perf Signals", Command: formatTargetChipCmd("perf", bv.Root), Tier: TierLocalFast},
			{Hotkey: "2", Label: "Cluster Health", Command: "health", Tier: TierLocalFast},
		}
	}
	return &ViewSpec{
		Kind:       ViewTopologyGraph,
		Title:      fmt.Sprintf("Blast Radius (%s): %s", bv.Direction, bv.Root.FQN()),
		Subtitle:   fmt.Sprintf("%d node(s) | %d edge(s) | %d affected | %d PDB blocker(s)", len(bv.Nodes), len(bv.Edges), len(bv.Affected), len(bv.PDBBlockers)),
		Tier:       tier,
		RouterMode: routerMode,
		Graph:      bv,
		Chips:      clampChips(chips),
	}
}

// FormatLogAnomalyView renders a LogAnomalyReport as a LogAnomalyView.
func FormatLogAnomalyView(rep *LogAnomalyReport, tier RoutingTier, routerMode string, chips []ActionChip) *ViewSpec {
	if rep == nil {
		rep = &LogAnomalyReport{}
	}
	if len(chips) == 0 {
		chips = []ActionChip{
			{Hotkey: "1", Label: "Cluster Health", Command: "health", Tier: TierLocalFast},
		}
	}
	return &ViewSpec{
		Kind:         ViewLogAnomaly,
		Title:        fmt.Sprintf("Log Anomalies: %s", rep.Target.FQN()),
		Subtitle:     fmt.Sprintf("%d error line(s) of %d (%.1f/min) | p50=%.0fms p95=%.0fms p99=%.0fms", rep.ErrorLines, rep.TotalLines, rep.ErrorRatePerMin, rep.P50Ms, rep.P95Ms, rep.P99Ms),
		Tier:         tier,
		RouterMode:   routerMode,
		LogAnomalies: rep,
		Chips:        clampChips(chips),
	}
}

// FormatContextsView renders local kubeconfig contexts with active marker and effective policy.
func FormatContextsView(title, subtitle string, ctxs []ContextInfo, policyLookup func(string) PolicyMode, tier RoutingTier, routerMode string) *ViewSpec {
	if title == "" {
		title = "Kube Contexts"
	}
	rows := make([]TableRow, 0, len(ctxs))
	for _, c := range ctxs {
		active := ""
		if c.Active {
			active = "*"
		}
		policy := ""
		if policyLookup != nil {
			policy = string(policyLookup(c.Name))
		}
		rows = append(rows, TableRow{ID: c.Name, Cells: []string{active, c.Name, c.Cluster, policy}})
	}
	return &ViewSpec{
		Kind:       ViewDynamicTable,
		Title:      title,
		Subtitle:   subtitle,
		Tier:       tier,
		RouterMode: routerMode,
		Columns:    tableColumns("ACTIVE", "CONTEXT", "CLUSTER", "POLICY"),
		Rows:       rows,
	}
}
