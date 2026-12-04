package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func renderViewSpec(w io.Writer, view *engine.ViewSpec, format string) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(view)

	case "md", "markdown":
		return renderViewMarkdown(w, view)

	case "", "table":
		return renderViewTable(w, view)

	default:
		return fmt.Errorf("unsupported output format %q (expected table, json, or md)", format)
	}
}

// routingMeta renders "[tier | routerMode]" (deduplicated) for human-readable formats only.
func routingMeta(view *engine.ViewSpec) string {
	tier, mode := string(view.Tier), strings.TrimSpace(view.RouterMode)
	switch {
	case tier == "" && mode == "":
		return ""
	case mode == "" || mode == tier:
		return "[" + tier + "]"
	case tier == "":
		return "[" + mode + "]"
	default:
		return "[" + tier + " | " + mode + "]"
	}
}

func renderViewTable(w io.Writer, view *engine.ViewSpec) error {
	fmt.Fprintf(w, "%s\n", view.Title)
	if view.Subtitle != "" {
		fmt.Fprintf(w, "%s\n", view.Subtitle)
	}
	if meta := routingMeta(view); meta != "" {
		fmt.Fprintf(w, "%s\n", meta)
	}
	if view.Cockpit != nil && len(view.Cockpit.KPIs) > 0 {
		fmt.Fprintln(w)
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "KPI\tVALUE\tDETAIL\tSEVERITY")
		for _, k := range view.Cockpit.KPIs {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", k.Label, k.Value, k.Detail, k.Severity)
		}
		_ = tw.Flush()
	}
	fmt.Fprintln(w)

	if view.Performance != nil {
		p := view.Performance
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "SIGNAL\tVALUE")
		fmt.Fprintf(tw, "CFS Throttle\t%.1f%%\n", p.CFSThrottlePct)
		fmt.Fprintf(tw, "Memory Headroom\t%.1f%%\n", p.MemoryHeadroomPct)
		fmt.Fprintf(tw, "OOMKills (24h)\t%d\n", p.OOMCount24h)
		fmt.Fprintf(tw, "HPA Saturation\t%d/%d (%.1f%%)\n", p.HPACurrentReplicas, p.HPAMaxReplicas, p.HPASaturationPct)
		if p.HasPDB {
			fmt.Fprintf(tw, "PDB DisruptionsAllowed\t%d\n", p.PDBDisruptionsAllowed)
		}
		fmt.Fprintf(tw, "Probe Failures\treadiness=%d liveness=%d\n", p.ReadinessFailures, p.LivenessFailures)
		fmt.Fprintf(tw, "Ready Endpoints\t%d/%d\n", p.ReadyEndpoints, p.TotalEndpoints)
		fmt.Fprintf(tw, "Log Error Rate\t%.2f/min (p50=%.1fms p95=%.1fms p99=%.1fms)\n", p.LogErrorRatePerMin, p.LatencyP50Ms, p.LatencyP95Ms, p.LatencyP99Ms)
		_ = tw.Flush()
	}

	if l := view.LogAnomalies; l != nil {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "SIGNAL\tVALUE")
		fmt.Fprintf(tw, "Target\t%s\n", l.Target.FQN())
		fmt.Fprintf(tw, "Lines (total / error)\t%d / %d\n", l.TotalLines, l.ErrorLines)
		fmt.Fprintf(tw, "Error Rate\t%.2f/min\n", l.ErrorRatePerMin)
		fmt.Fprintf(tw, "Latency\tp50=%.0fms p95=%.0fms p99=%.0fms\n", l.P50Ms, l.P95Ms, l.P99Ms)
		_ = tw.Flush()
		if len(l.Clusters) > 0 {
			fmt.Fprintln(w)
			tw = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			fmt.Fprintln(tw, "SIGNATURE\tCOUNT\tSAMPLE")
			for _, c := range l.Clusters {
				fmt.Fprintf(tw, "%s\t%d\t%s\n", c.Signature, c.Count, c.SampleLine)
			}
			_ = tw.Flush()
		}
	}

	if g := view.Graph; g != nil && view.Kind == engine.ViewTopologyGraph {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "GRAPH\tVALUE")
		fmt.Fprintf(tw, "Root\t%s\n", g.Root.FQN())
		fmt.Fprintf(tw, "Direction\t%s\n", g.Direction)
		fmt.Fprintf(tw, "Nodes / Edges\t%d / %d\n", len(g.Nodes), len(g.Edges))
		fmt.Fprintf(tw, "Affected\t%s\n", refList(g.Affected))
		fmt.Fprintf(tw, "PDB Blockers\t%s\n", refList(g.PDBBlockers))
		_ = tw.Flush()
	}

	if len(view.Columns) > 0 {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		headers := make([]string, len(view.Columns))
		for i, c := range view.Columns {
			headers[i] = c.Name
		}
		fmt.Fprintln(tw, strings.Join(headers, "\t"))
		for _, r := range view.Rows {
			fmt.Fprintln(tw, strings.Join(r.Cells, "\t"))
		}
		_ = tw.Flush()
	}

	if view.ConfirmOutcome != "" {
		fmt.Fprintf(w, "Outcome: %s\n", view.ConfirmOutcome)
	}
	if view.AuditID != "" {
		fmt.Fprintf(w, "Audit ID: %s\n", view.AuditID)
	}
	if undoCmd := viewUndoCommand(view); undoCmd != "" {
		fmt.Fprintf(w, "Rollback Hint: %s\n", undoCmd)
	}
	if pdbWarnings := viewPDBWarnings(view); len(pdbWarnings) > 0 {
		fmt.Fprintln(w, "\nPDB Warnings:")
		for _, warn := range pdbWarnings {
			fmt.Fprintf(w, "- %s\n", warn)
		}
	}
	if r := view.Rollout; r != nil {
		fmt.Fprintln(w, "\nRollout Status:")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "FIELD\tVALUE")
		fmt.Fprintf(tw, "State\t%s\n", r.State)
		if r.Target.Name != "" {
			fmt.Fprintf(tw, "Target\t%s\n", r.Target.FQN())
		}
		if r.DesiredReplicas > 0 || r.ReadyReplicas > 0 || r.AvailableReplicas > 0 {
			fmt.Fprintf(tw, "Replicas\t%d/%d ready, %d/%d available (updated %d)\n",
				r.ReadyReplicas, r.DesiredReplicas, r.AvailableReplicas, r.DesiredReplicas, r.UpdatedReplicas)
		}
		if r.Generation > 0 || r.ObservedGen > 0 {
			fmt.Fprintf(tw, "Generation\t%d / %d\n", r.ObservedGen, r.Generation)
		}
		if r.ElapsedMs > 0 {
			fmt.Fprintf(tw, "Elapsed\t%dms\n", r.ElapsedMs)
		}
		if r.Message != "" {
			fmt.Fprintf(tw, "Message\t%s\n", r.Message)
		}
		_ = tw.Flush()
	}
	if view.DiffPreview != nil && view.DiffPreview.UnifiedDiff != "" {
		fmt.Fprintf(w, "\nDiff Preview:\n%s\n", view.DiffPreview.UnifiedDiff)
	}
	if view.Narrative != "" {
		fmt.Fprintf(w, "\nAnalysis:\n%s\n", view.Narrative)
	}
	if len(view.Warnings) > 0 {
		fmt.Fprintln(w, "\nWarnings:")
		for _, warn := range view.Warnings {
			fmt.Fprintf(w, "- %s\n", warn)
		}
	}
	return nil
}

func refList(refs []engine.ResourceRef) string {
	if len(refs) == 0 {
		return "-"
	}
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		out = append(out, r.FQN())
	}
	return strings.Join(out, ", ")
}

func renderViewMarkdown(w io.Writer, view *engine.ViewSpec) error {
	fmt.Fprintf(w, "# %s\n\n", view.Title)
	if view.Subtitle != "" {
		fmt.Fprintf(w, "%s\n\n", view.Subtitle)
	}
	if meta := routingMeta(view); meta != "" {
		fmt.Fprintf(w, "_%s_\n\n", meta)
	}
	if view.Cockpit != nil && len(view.Cockpit.KPIs) > 0 {
		fmt.Fprintln(w, "## Cockpit KPIs")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "| KPI | Value | Detail | Severity |")
		fmt.Fprintln(w, "| :--- | :--- | :--- | :--- |")
		for _, k := range view.Cockpit.KPIs {
			fmt.Fprintf(w, "| %s | %s | %s | %s |\n", k.Label, k.Value, k.Detail, k.Severity)
		}
		fmt.Fprintln(w)
	}
	if view.Performance != nil {
		p := view.Performance
		fmt.Fprintln(w, "| Signal | Value |")
		fmt.Fprintln(w, "| :--- | :--- |")
		fmt.Fprintf(w, "| CFS Throttle | %.1f%% |\n", p.CFSThrottlePct)
		fmt.Fprintf(w, "| OOMKills (24h) | %d |\n", p.OOMCount24h)
		fmt.Fprintf(w, "| HPA Saturation | %d/%d (%.1f%%) |\n", p.HPACurrentReplicas, p.HPAMaxReplicas, p.HPASaturationPct)
		fmt.Fprintf(w, "| Probe Failures | readiness=%d, liveness=%d |\n", p.ReadinessFailures, p.LivenessFailures)
		fmt.Fprintf(w, "| Log Error Rate / p95 | %.2f/min / %.1fms |\n\n", p.LogErrorRatePerMin, p.LatencyP95Ms)
	}
	if l := view.LogAnomalies; l != nil {
		fmt.Fprintln(w, "| Signal | Value |")
		fmt.Fprintln(w, "| :--- | :--- |")
		fmt.Fprintf(w, "| Target | %s |\n", l.Target.FQN())
		fmt.Fprintf(w, "| Lines (total / error) | %d / %d |\n", l.TotalLines, l.ErrorLines)
		fmt.Fprintf(w, "| Error Rate | %.2f/min |\n", l.ErrorRatePerMin)
		fmt.Fprintf(w, "| Latency | p50=%.0fms p95=%.0fms p99=%.0fms |\n\n", l.P50Ms, l.P95Ms, l.P99Ms)
		if len(l.Clusters) > 0 {
			fmt.Fprintln(w, "| Signature | Count | Sample |")
			fmt.Fprintln(w, "| :--- | :--- | :--- |")
			for _, c := range l.Clusters {
				fmt.Fprintf(w, "| %s | %d | %s |\n", c.Signature, c.Count, c.SampleLine)
			}
			fmt.Fprintln(w)
		}
	}
	if g := view.Graph; g != nil && view.Kind == engine.ViewTopologyGraph {
		fmt.Fprintln(w, "| Graph | Value |")
		fmt.Fprintln(w, "| :--- | :--- |")
		fmt.Fprintf(w, "| Root | %s |\n", g.Root.FQN())
		fmt.Fprintf(w, "| Direction | %s |\n", g.Direction)
		fmt.Fprintf(w, "| Nodes / Edges | %d / %d |\n", len(g.Nodes), len(g.Edges))
		fmt.Fprintf(w, "| Affected | %s |\n", refList(g.Affected))
		fmt.Fprintf(w, "| PDB Blockers | %s |\n\n", refList(g.PDBBlockers))
	}
	if len(view.Columns) > 0 {
		headers := make([]string, len(view.Columns))
		seps := make([]string, len(view.Columns))
		for i, c := range view.Columns {
			headers[i] = c.Name
			seps[i] = ":---"
		}
		fmt.Fprintf(w, "| %s |\n", strings.Join(headers, " | "))
		fmt.Fprintf(w, "| %s |\n", strings.Join(seps, " | "))
		for _, r := range view.Rows {
			fmt.Fprintf(w, "| %s |\n", strings.Join(r.Cells, " | "))
		}
		fmt.Fprintln(w)
	}
	if view.ConfirmOutcome != "" {
		fmt.Fprintf(w, "**Outcome**: `%s`\n\n", view.ConfirmOutcome)
	}
	if view.AuditID != "" {
		fmt.Fprintf(w, "**Audit ID**: `%s`\n\n", view.AuditID)
	}
	if undoCmd := viewUndoCommand(view); undoCmd != "" {
		fmt.Fprintf(w, "**Rollback Hint**: `%s`\n\n", undoCmd)
	}
	if pdbWarnings := viewPDBWarnings(view); len(pdbWarnings) > 0 {
		fmt.Fprintln(w, "## PDB Warnings")
		fmt.Fprintln(w)
		for _, warn := range pdbWarnings {
			fmt.Fprintf(w, "- %s\n", warn)
		}
		fmt.Fprintln(w)
	}
	if r := view.Rollout; r != nil {
		fmt.Fprintln(w, "## Rollout Status")
		fmt.Fprintln(w)
		fmt.Fprintln(w, "| Field | Value |")
		fmt.Fprintln(w, "| :--- | :--- |")
		fmt.Fprintf(w, "| State | `%s` |\n", r.State)
		if r.Target.Name != "" {
			fmt.Fprintf(w, "| Target | `%s` |\n", r.Target.FQN())
		}
		if r.DesiredReplicas > 0 || r.ReadyReplicas > 0 || r.AvailableReplicas > 0 {
			fmt.Fprintf(w, "| Replicas | %d/%d ready, %d/%d available (updated %d) |\n",
				r.ReadyReplicas, r.DesiredReplicas, r.AvailableReplicas, r.DesiredReplicas, r.UpdatedReplicas)
		}
		if r.Generation > 0 || r.ObservedGen > 0 {
			fmt.Fprintf(w, "| Generation | %d / %d |\n", r.ObservedGen, r.Generation)
		}
		if r.ElapsedMs > 0 {
			fmt.Fprintf(w, "| Elapsed | %dms |\n", r.ElapsedMs)
		}
		if r.Message != "" {
			fmt.Fprintf(w, "| Message | %s |\n", r.Message)
		}
		fmt.Fprintln(w)
	}
	if view.DiffPreview != nil && view.DiffPreview.UnifiedDiff != "" {
		fmt.Fprintf(w, "## Diff Preview\n\n```diff\n%s```\n\n", view.DiffPreview.UnifiedDiff)
	}
	if view.Narrative != "" {
		fmt.Fprintf(w, "## Analysis\n\n%s\n", view.Narrative)
	}
	if len(view.Warnings) > 0 {
		fmt.Fprintln(w, "\n## Warnings")
		fmt.Fprintln(w)
		for _, warn := range view.Warnings {
			fmt.Fprintf(w, "- %s\n", warn)
		}
	}
	return nil
}

func renderModelHealth(w io.Writer, models []engine.ModelHealth, format string) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		enc.SetIndent("", "  ")
		return enc.Encode(models)
	case "", "table", "md", "markdown":
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "PROFILE\tPROVIDER\tMODEL\tHEALTHY\tAIRGAP_OK\tLATENCY_MS\tMESSAGE")
		for _, m := range models {
			fmt.Fprintf(tw, "%s\t%s\t%s\t%v\t%v\t%d\t%s\n",
				m.Profile, m.Provider, m.Model, m.Healthy, m.AirgappedAllowed, m.LatencyMs, m.Message)
		}
		return tw.Flush()
	default:
		return fmt.Errorf("unsupported output format %q", format)
	}
}

func validateFormat(format string) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "table", "json", "md", "markdown":
		return nil
	default:
		return fmt.Errorf("unsupported output format %q (expected table, json, or md)", format)
	}
}

func viewPDBWarnings(view *engine.ViewSpec) []string {
	if view == nil {
		return nil
	}
	if view.DiffPreview != nil && len(view.DiffPreview.PDBWarnings) > 0 {
		return view.DiffPreview.PDBWarnings
	}
	if view.PendingConfirmation != nil && len(view.PendingConfirmation.PDBWarnings) > 0 {
		return view.PendingConfirmation.PDBWarnings
	}
	return nil
}

func viewUndoCommand(view *engine.ViewSpec) string {
	if view == nil {
		return ""
	}
	for _, ch := range view.Chips {
		if cmd := strings.TrimSpace(ch.Command); strings.HasPrefix(cmd, ":undo ") {
			return cmd
		}
	}
	if view.ConfirmOutcome == "applied" && strings.TrimSpace(view.AuditID) != "" {
		return fmt.Sprintf(":undo %s --dry-run", strings.TrimSpace(view.AuditID))
	}
	return ""
}
