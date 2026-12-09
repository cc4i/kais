package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
)

// EnrichView performs non-blocking System-1 (gemini-decision-1) anomaly triage and [1..4]
// chip selection over redacted WorkspaceState + ViewSpec metadata, degrading deterministically
// to TierLocalFast signal summaries when System 1 is offline, unavailable, or airgap-blocked.
func (o *Orchestrator) EnrichView(ctx context.Context, view *engine.ViewSpec) (*engine.EnrichmentResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if view == nil {
		return &engine.EnrichmentResult{
			RouterMode: tier0Mode,
			SourceTier: engine.TierLocalFast,
			Severity:   engine.SeverityInfo,
		}, nil
	}

	ws := o.Workspace()
	candidates := candidateChipsForView(view, ws)
	crit, warn := countViewSeverities(view)

	summaryQuery := o.deps.Scrubber.ScrubText(fmt.Sprintf(
		"Triage %s view %q (%d critical, %d warning, %d rows) in context %q namespace %q",
		view.Kind, view.Title, crit, warn, len(view.Rows), ws.ClusterContext, ws.Namespace,
	))

	dr := o.decisionRouter()
	if dr != nil && dr.Mode() != "unavailable" {
		dec, err := dr.Route(ctx, engine.DecisionRequest{
			Query:             summaryQuery,
			Workspace:         ws,
			AvailableTools:    system2ToolNames,
			CandidateChips:    candidates,
			EscalateThreshold: o.deps.EscalateThreshold,
		})
		if err == nil && dec != nil {
			var chips []engine.ActionChip
			if hasAuditUndoChips(view) {
				chips = mergeChips(view.Chips, dec.Chips, candidates)
			} else {
				chips = mergeChips(dec.Chips, candidates, view.Chips)
			}
			sev := inferViewSeverity(view, crit, warn)
			banner := buildTriageBanner(view, crit, warn, dec.EscalateSystem2)
			return &engine.EnrichmentResult{
				ClusterContext:      ws.ClusterContext,
				ViewTitle:           o.deps.Scrubber.ScrubText(view.Title),
				ViewKind:            view.Kind,
				Banner:              o.deps.Scrubber.ScrubText(banner),
				Severity:            sev,
				EscalateScore:       dec.EscalateScore,
				EscalateRecommended: dec.EscalateSystem2,
				Chips:               chips,
				RouterMode:          dec.RouterMode,
				SourceTier:          engine.TierSystem1Fast,
				OutboundPayload:     dec.OutboundPayload,
			}, nil
		}
		if errors.Is(err, engine.ErrDecisionUnavailable) {
			return buildLocalEnrichment(ws, view, candidates, crit, warn, o.deps.Scrubber), nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}

	return buildLocalEnrichment(ws, view, candidates, crit, warn, o.deps.Scrubber), nil
}

func hasAuditUndoChips(view *engine.ViewSpec) bool {
	if view == nil {
		return false
	}
	for _, c := range view.Chips {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(c.Command)), ":undo ") {
			return true
		}
	}
	return false
}

func candidateChipsForView(view *engine.ViewSpec, ws engine.WorkspaceState) []engine.ActionChip {
	var out []engine.ActionChip
	if ws.ActiveResource != nil && ws.ActiveResource.Name != "" {
		// Live-target commands: resolved at click time against Action.Target (the cursor row),
		// so the chips never pin row 0 or emit kind-less "<namespace>/<name>" targets.
		out = append(out, engine.ActionChip{
			Hotkey:  "1",
			Label:   "Deep RCA",
			Command: engine.ChipCommandDeepRCASelected,
			Tier:    engine.TierSystem2Deep,
		})
		if view.Kind != engine.ViewTopologyGraph && graph.SupportsRef(*ws.ActiveResource) {
			topoCmd := ":topo"
			if graph.DefaultBottomUp(*ws.ActiveResource) {
				topoCmd = ":topo --bottom-up"
			}
			out = append(out, engine.ActionChip{
				Hotkey:  "2",
				Label:   "Blast Radius",
				Command: topoCmd,
				Tier:    engine.TierLocalFast,
			})
		}
	}
	if view.Cockpit == nil || view.Cockpit.Kind != "sre" {
		out = append(out, engine.ActionChip{Hotkey: "3", Label: "SRE Dash", Command: ":dash sre", Tier: engine.TierLocalFast})
	}
	if view.Cockpit == nil || view.Cockpit.Kind != "net" {
		out = append(out, engine.ActionChip{Hotkey: "4", Label: "Net/L4-L7", Command: ":dash net", Tier: engine.TierLocalFast})
	}
	if len(out) > 4 {
		return out[:4]
	}
	return out
}

func countViewSeverities(view *engine.ViewSpec) (crit, warn int) {
	for _, r := range view.Rows {
		switch r.Severity {
		case engine.SeverityCritical:
			crit++
		case engine.SeverityWarning:
			warn++
		}
	}
	if view.Health != nil && len(view.Rows) == 0 {
		for _, f := range view.Health.Findings {
			switch f.Severity {
			case engine.SeverityCritical:
				crit++
			case engine.SeverityWarning:
				warn++
			}
		}
	}
	return crit, warn
}

func inferViewSeverity(view *engine.ViewSpec, crit, warn int) engine.Severity {
	if crit > 0 {
		return engine.SeverityCritical
	}
	if view.Graph != nil {
		for _, n := range view.Graph.Nodes {
			if n.ZeroEndpoints || n.Missing {
				return engine.SeverityCritical
			}
		}
		for _, e := range view.Graph.Edges {
			if e.Broken {
				return engine.SeverityCritical
			}
		}
	}
	if warn > 0 {
		return engine.SeverityWarning
	}
	return engine.SeverityInfo
}

func buildTriageBanner(view *engine.ViewSpec, crit, warn int, escalate bool) string {
	var parts []string
	if crit > 0 {
		parts = append(parts, fmt.Sprintf("%d critical", crit))
	}
	if warn > 0 {
		parts = append(parts, fmt.Sprintf("%d warning", warn))
	}
	if view.Graph != nil && len(view.Graph.PDBBlockers) > 0 {
		parts = append(parts, fmt.Sprintf("%d PDB blocker(s)", len(view.Graph.PDBBlockers)))
	}
	if len(parts) == 0 {
		if view.Health != nil && view.Health.Score > 0 {
			return fmt.Sprintf("Nominal health (%d/100)", view.Health.Score)
		}
		return fmt.Sprintf("Nominal across %d item(s)", len(view.Rows))
	}
	prefix := "Signals: " + strings.Join(parts, ", ")
	if escalate {
		prefix += " — Press [1] for Kopilot RCA"
	}
	return prefix
}

func buildLocalEnrichment(ws engine.WorkspaceState, view *engine.ViewSpec, candidates []engine.ActionChip, crit, warn int, scrubber interface{ ScrubText(string) string }) *engine.EnrichmentResult {
	sev := inferViewSeverity(view, crit, warn)
	escalate := sev == engine.SeverityCritical
	return &engine.EnrichmentResult{
		ClusterContext:      ws.ClusterContext,
		ViewTitle:           scrubber.ScrubText(view.Title),
		ViewKind:            view.Kind,
		Banner:              scrubber.ScrubText(buildTriageBanner(view, crit, warn, escalate)),
		Severity:            sev,
		EscalateRecommended: escalate,
		Chips:               mergeChips(view.Chips, candidates),
		RouterMode:          tier0Mode,
		SourceTier:          engine.TierLocalFast,
	}
}
