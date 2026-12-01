package orchestrator

import (
	"fmt"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func healthReportToView(rep *engine.HealthReport, title string, tier engine.RoutingTier) *engine.ViewSpec {
	rows := make([]engine.TableRow, 0, len(rep.Findings))
	for _, f := range rep.Findings {
		ref := f.Resource
		rows = append(rows, engine.TableRow{
			ID:       f.ID,
			Cells:    []string{string(f.Severity), f.Analyzer, f.Resource.FQN(), f.Title, f.Message},
			Ref:      &ref,
			Severity: f.Severity,
		})
	}
	return &engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		Title:    title,
		Subtitle: fmt.Sprintf("Score %d/100 | %d finding(s) | %d incident(s) | %d analyzer(s)", rep.Score, len(rep.Findings), len(rep.Incidents), len(rep.Analyzers)),
		Tier:     tier,
		Columns: []engine.TableColumn{
			{Name: "SEVERITY", Key: "severity"},
			{Name: "ANALYZER", Key: "analyzer"},
			{Name: "RESOURCE", Key: "resource"},
			{Name: "TITLE", Key: "title"},
			{Name: "MESSAGE", Key: "message"},
		},
		Rows:   rows,
		Health: rep,
		Chips: []engine.ActionChip{
			{Hotkey: "1", Label: "Upgrade Check", Command: "upgrade-check", Tier: engine.TierLocalFast},
			{Hotkey: "2", Label: "Pods Table", Command: ":po", Tier: engine.TierLocalFast},
		},
	}
}

func perfReportToView(rep *engine.AppPerformanceReport, tier engine.RoutingTier, chips []engine.ActionChip, routerMode string) *engine.ViewSpec {
	if len(chips) == 0 {
		chips = []engine.ActionChip{
			{Hotkey: "1", Label: "Inspect Topology", Command: "topo " + rep.Target.Name, Tier: engine.TierLocalFast},
			{Hotkey: "2", Label: "Cluster Health", Command: "health", Tier: engine.TierLocalFast},
		}
	}
	if len(chips) > 4 {
		chips = chips[:4]
	}
	return &engine.ViewSpec{
		Kind:        engine.ViewPerformanceCanvas,
		Title:       fmt.Sprintf("Performance: %s", rep.Target.FQN()),
		Subtitle:    rep.Summary,
		Tier:        tier,
		RouterMode:  routerMode,
		Performance: rep,
		Chips:       chips,
	}
}

func graphToView(bv *engine.BlastRadiusView, tier engine.RoutingTier, chips []engine.ActionChip, routerMode string) *engine.ViewSpec {
	if len(chips) == 0 {
		chips = []engine.ActionChip{
			{Hotkey: "1", Label: "Perf Signals", Command: "perf " + bv.Root.Name, Tier: engine.TierLocalFast},
			{Hotkey: "2", Label: "Cluster Health", Command: "health", Tier: engine.TierLocalFast},
		}
	}
	if len(chips) > 4 {
		chips = chips[:4]
	}
	return &engine.ViewSpec{
		Kind:       engine.ViewTopologyGraph,
		Title:      fmt.Sprintf("Blast Radius (%s): %s", bv.Direction, bv.Root.FQN()),
		Subtitle:   fmt.Sprintf("%d node(s) | %d edge(s) | %d affected | %d PDB blocker(s)", len(bv.Nodes), len(bv.Edges), len(bv.Affected), len(bv.PDBBlockers)),
		Tier:       tier,
		RouterMode: routerMode,
		Graph:      bv,
		Chips:      chips,
	}
}
