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

func renderViewTable(w io.Writer, view *engine.ViewSpec) error {
	fmt.Fprintf(w, "%s\n", view.Title)
	if view.Subtitle != "" {
		fmt.Fprintf(w, "%s\n", view.Subtitle)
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

	if view.DiffPreview != nil && view.DiffPreview.UnifiedDiff != "" {
		fmt.Fprintf(w, "\nDiff Preview:\n%s\n", view.DiffPreview.UnifiedDiff)
	}
	if view.Narrative != "" {
		fmt.Fprintf(w, "\nAnalysis:\n%s\n", view.Narrative)
	}
	return nil
}

func renderViewMarkdown(w io.Writer, view *engine.ViewSpec) error {
	fmt.Fprintf(w, "# %s\n\n", view.Title)
	if view.Subtitle != "" {
		fmt.Fprintf(w, "%s\n\n", view.Subtitle)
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
	if view.Narrative != "" {
		fmt.Fprintf(w, "## Analysis\n\n%s\n", view.Narrative)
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
