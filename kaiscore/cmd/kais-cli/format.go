package main

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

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

func renderLogStreamChunk(w io.Writer, chunk engine.LogStreamChunk, format string) error {
	if w == nil {
		return nil
	}
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetEscapeHTML(false)
		return enc.Encode(chunk)
	case "", "table", "md", "markdown":
		if chunk.Line == "" {
			return nil
		}
		_, err := fmt.Fprintln(w, chunk.Line)
		return err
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

type errWriter struct {
	w   io.Writer
	err error
}

func (ew *errWriter) printf(format string, args ...any) {
	ew.printfTo(ew.w, format, args...)
}

func (ew *errWriter) println(args ...any) {
	ew.printlnTo(ew.w, args...)
}

func (ew *errWriter) printfTo(dst io.Writer, format string, args ...any) {
	if ew.err != nil {
		return
	}
	_, ew.err = fmt.Fprintf(dst, format, args...)
}

func (ew *errWriter) printlnTo(dst io.Writer, args ...any) {
	if ew.err != nil {
		return
	}
	_, ew.err = fmt.Fprintln(dst, args...)
}

func (ew *errWriter) flush(tw *tabwriter.Writer) {
	if ew.err != nil {
		return
	}
	ew.err = tw.Flush()
}

func renderViewTable(w io.Writer, view *engine.ViewSpec) error {
	ew := &errWriter{w: w}
	ew.printf("%s\n", view.Title)
	if view.Subtitle != "" {
		ew.printf("%s\n", view.Subtitle)
	}
	if meta := routingMeta(view); meta != "" {
		ew.printf("%s\n", meta)
	}
	if view.Cockpit != nil && len(view.Cockpit.KPIs) > 0 {
		ew.println()
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		ew.printlnTo(tw, "KPI\tVALUE\tDETAIL\tSEVERITY")
		for _, k := range view.Cockpit.KPIs {
			ew.printfTo(tw, "%s\t%s\t%s\t%s\n", k.Label, k.Value, k.Detail, k.Severity)
		}
		ew.flush(tw)
	}
	if view.Cockpit != nil && len(view.Cockpit.DegradedSources) > 0 {
		ew.println("\nDegraded Sources:")
		for _, src := range view.Cockpit.DegradedSources {
			ew.printf("- %s\n", src)
		}
	}
	ew.println()

	if view.Performance != nil {
		p := view.Performance
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		ew.printlnTo(tw, "SIGNAL\tVALUE")
		ew.printfTo(tw, "CFS Throttle\t%s\n", formatPerfPct(p.CFSThrottlePct, p.CFSDataUnavailable))
		ew.printfTo(tw, "Memory Headroom\t%s\n", formatPerfPct(p.MemoryHeadroomPct, p.MemoryHeadroomUnavailable))
		ew.printfTo(tw, "OOMKills (24h)\t%d\n", p.OOMCount24h)
		ew.printfTo(tw, "HPA Saturation\t%d/%d (%.1f%%)\n", p.HPACurrentReplicas, p.HPAMaxReplicas, p.HPASaturationPct)
		if p.HasPDB {
			ew.printfTo(tw, "PDB DisruptionsAllowed\t%d\n", p.PDBDisruptionsAllowed)
		}
		ew.printfTo(tw, "Probe Failures\treadiness=%d liveness=%d\n", p.ReadinessFailures, p.LivenessFailures)
		ew.printfTo(tw, "Ready Endpoints\t%d/%d\n", p.ReadyEndpoints, p.TotalEndpoints)
		ew.printfTo(tw, "Log Error Rate\t%.2f/min (p50=%.1fms p95=%.1fms p99=%.1fms)\n", p.LogErrorRatePerMin, p.LatencyP50Ms, p.LatencyP95Ms, p.LatencyP99Ms)
		for _, row := range networkSignalRows(p) {
			ew.printfTo(tw, "%s\t%s\n", row[0], row[1])
		}
		for _, row := range acceleratorSignalRows(p) {
			ew.printfTo(tw, "%s\t%s\n", row[0], row[1])
		}
		ew.flush(tw)
	}

	if l := view.LogAnomalies; l != nil {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		ew.printlnTo(tw, "SIGNAL\tVALUE")
		ew.printfTo(tw, "Target\t%s\n", l.Target.FQN())
		ew.printfTo(tw, "Lines (total / error)\t%d / %d\n", l.TotalLines, l.ErrorLines)
		ew.printfTo(tw, "Error Rate\t%.2f/min\n", l.ErrorRatePerMin)
		ew.printfTo(tw, "Latency\tp50=%.0fms p95=%.0fms p99=%.0fms\n", l.P50Ms, l.P95Ms, l.P99Ms)
		ew.flush(tw)
		if len(l.Clusters) > 0 {
			ew.println()
			tw = tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
			ew.printlnTo(tw, "SIGNATURE\tCOUNT\tSAMPLE")
			for _, c := range l.Clusters {
				ew.printfTo(tw, "%s\t%d\t%s\n", c.Signature, c.Count, c.SampleLine)
			}
			ew.flush(tw)
		}
	}

	if g := view.Graph; g != nil && view.Kind == engine.ViewTopologyGraph {
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		ew.printlnTo(tw, "GRAPH\tVALUE")
		ew.printfTo(tw, "Root\t%s\n", g.Root.FQN())
		ew.printfTo(tw, "Direction\t%s\n", g.Direction)
		ew.printfTo(tw, "Nodes / Edges\t%d / %d\n", len(g.Nodes), len(g.Edges))
		ew.printfTo(tw, "Affected\t%s\n", refList(g.Affected))
		ew.printfTo(tw, "PDB Blockers\t%s\n", refList(g.PDBBlockers))
		ew.flush(tw)
	}

	if len(view.Columns) > 0 {
		renderAlignedCLITable(ew, view.Columns, view.Rows, activeSortSpec(view))
	}

	if pc := view.PendingConfirmation; pc != nil {
		switch engine.NormalizeConfirmationKind(pc.Kind) {
		case engine.ConfirmKindLocalCommand:
			if pc.CommandPreview != "" {
				ew.printf("Command: %s\n", pc.CommandPreview)
			}
			if pc.TimeoutSeconds > 0 {
				ew.printf("Timeout: %ds\n", pc.TimeoutSeconds)
			}
		case engine.ConfirmKindMCPCall:
			if pc.MCPServer != "" || pc.MCPTool != "" {
				ew.printf("MCP Tool: %s/%s\n", pc.MCPServer, pc.MCPTool)
			}
			if pc.MCPEndpoint != "" {
				ew.printf("Endpoint: %s\n", pc.MCPEndpoint)
			}
			if pc.GCPProject != "" {
				ew.printf("Project: %s\n", pc.GCPProject)
			}
			if pc.ArgsSummary != "" {
				ew.printf("Arguments:\n%s\n", pc.ArgsSummary)
			}
		}
	}
	if view.ConfirmOutcome != "" {
		ew.printf("Outcome: %s\n", view.ConfirmOutcome)
	}
	if view.AuditID != "" {
		ew.printf("Audit ID: %s\n", view.AuditID)
	}
	if undoCmd := viewUndoCommand(view); undoCmd != "" {
		ew.printf("Rollback Hint: %s\n", undoCmd)
	}
	if pdbWarnings := viewPDBWarnings(view); len(pdbWarnings) > 0 {
		ew.println("\nPDB Warnings:")
		for _, warn := range pdbWarnings {
			ew.printf("- %s\n", warn)
		}
	}
	if r := view.Rollout; r != nil {
		ew.println("\nRollout Status:")
		tw := tabwriter.NewWriter(w, 0, 2, 2, ' ', 0)
		ew.printlnTo(tw, "FIELD\tVALUE")
		ew.printfTo(tw, "State\t%s\n", r.State)
		if r.Target.Name != "" {
			ew.printfTo(tw, "Target\t%s\n", r.Target.FQN())
		}
		if r.DesiredReplicas > 0 || r.ReadyReplicas > 0 || r.AvailableReplicas > 0 {
			ew.printfTo(tw, "Replicas\t%d/%d ready, %d/%d available (updated %d)\n",
				r.ReadyReplicas, r.DesiredReplicas, r.AvailableReplicas, r.DesiredReplicas, r.UpdatedReplicas)
		}
		if r.Generation > 0 || r.ObservedGen > 0 {
			ew.printfTo(tw, "Generation\t%d / %d\n", r.ObservedGen, r.Generation)
		}
		if r.ElapsedMs > 0 {
			ew.printfTo(tw, "Elapsed\t%dms\n", r.ElapsedMs)
		}
		if r.Message != "" {
			ew.printfTo(tw, "Message\t%s\n", r.Message)
		}
		ew.flush(tw)
	}
	if view.DiffPreview != nil && view.DiffPreview.UnifiedDiff != "" {
		ew.printf("\nDiff Preview:\n%s\n", view.DiffPreview.UnifiedDiff)
	}
	if view.Narrative != "" {
		ew.printf("\nAnalysis:\n%s\n", view.Narrative)
	}
	if len(view.Warnings) > 0 {
		ew.println("\nWarnings:")
		for _, warn := range view.Warnings {
			ew.printf("- %s\n", warn)
		}
	}
	return ew.err
}

func formatPerfPct(val float64, unavailable bool) string {
	if unavailable {
		return "n/a"
	}
	return fmt.Sprintf("%.1f%%", val)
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

func networkSignalRows(p *engine.AppPerformanceReport) [][2]string {
	if p == nil {
		return nil
	}
	var rows [][2]string
	if sig := p.NetworkSignals; sig != nil {
		if sig.Available {
			rows = append(rows,
				[2]string{"eBPF Flows (Egress/Ingress)", fmt.Sprintf("%.1f/s / %.1f/s", sig.EgressFlowsPerS, sig.IngressFlowsPerS)},
				[2]string{"eBPF Drops / TCP RST", fmt.Sprintf("%.1f/s / %.1f/s", sig.DropRatePerS, sig.TCPRSTRatePerS)},
			)
			if sig.TotalAnetdPods > 0 || sig.ScrapedNodes > 0 {
				rows = append(rows, [2]string{"anetd Ready / Nodes", fmt.Sprintf("%d/%d (%d scraped)", sig.HealthyAnetdPods, sig.TotalAnetdPods, sig.ScrapedNodes)})
			}
			rows = append(rows, [2]string{"Conntrack / BPF Pressure", fmt.Sprintf("%.1f%% / %.1f%%", sig.ConntrackUsagePct, sig.BPFMapPressurePct)})
			dnsVal := "n/a (L7 off)"
			if sig.DNSAvailable {
				dnsVal = fmt.Sprintf("%.1f/s", sig.DNSErrorRatePerS)
			}
			httpVal := "n/a (L7 off)"
			if sig.HTTPL7Available {
				httpVal = fmt.Sprintf("%.1f/s (p95=%.1fms)", sig.HTTP5xxRatePerS, sig.HTTPP95Ms)
			}
			rows = append(rows,
				[2]string{"DNS L7 Error Rate", dnsVal},
				[2]string{"HTTP L7 5xx / p95", httpVal},
			)
			if len(sig.TopDropReasons) > 0 && strings.TrimSpace(sig.TopDropReasons[0].Reason) != "" {
				rows = append(rows, [2]string{"Top eBPF Drop", fmt.Sprintf("%s (%d)", sig.TopDropReasons[0].Reason, sig.TopDropReasons[0].Total)})
			}
		} else if reason := strings.TrimSpace(sig.DegradedReason); reason != "" {
			rows = append(rows, [2]string{"eBPF Telemetry", "unavailable (" + reason + ")"})
		}
	}
	if len(p.DegradedSources) > 0 {
		rows = append(rows, [2]string{"Degraded Sources", strings.Join(p.DegradedSources, "; ")})
	}
	return rows
}

func acceleratorSignalRows(p *engine.AppPerformanceReport) [][2]string {
	if p == nil {
		return nil
	}
	var rows [][2]string
	if sig := p.AcceleratorSignals; sig != nil && sig.Detected {
		s := sig.Summary
		fleetVal := fmt.Sprintf("%d/%d requested (cap=%d)", s.TotalRequested, s.TotalAllocatable, s.TotalCapacity)
		if totalSlices := s.HealthySlices + s.DegradedSlices + s.IncompleteSlices; totalSlices > 0 {
			fleetVal += fmt.Sprintf(", %d TPU slice(s)", totalSlices)
			if s.DegradedSlices+s.IncompleteSlices > 0 {
				fleetVal += fmt.Sprintf(" (%d degraded/inc)", s.DegradedSlices+s.IncompleteSlices)
			}
		}
		rows = append(rows, [2]string{"AI Accelerators", fleetVal})

		utilVal := "n/a"
		if s.UtilizationAvailable {
			utilVal = fmt.Sprintf("%.1f%% / %.1f%%", s.AvgComputeUtilPct, s.AvgMemoryUtilPct)
		}
		rows = append(rows, [2]string{"Accel Compute / HBM", utilVal})

		if s.ActiveXIDErrors > 0 || s.ECCDoubleBitErrors > 0 || s.ThermalThrottleCount > 0 || s.IncompleteSlices > 0 || s.GangLockWastedDevices > 0 {
			rows = append(rows, [2]string{"Accel Faults / Waste", fmt.Sprintf("XID=%d ECC=%d Throttle=%d IncSlices=%d GangLock=%d",
				s.ActiveXIDErrors, s.ECCDoubleBitErrors, s.ThermalThrottleCount, s.IncompleteSlices, s.GangLockWastedDevices)})
		}
		var infParts []string
		for _, inf := range sig.Inference {
			if !inf.Available {
				continue
			}
			infParts = append(infParts, fmt.Sprintf("%s kv=%.1f%% wait=%d ttft=%.0fms", inf.Runtime, inf.KVCacheUsagePct, inf.RequestsWaiting, inf.TTFTP95Ms))
			if len(infParts) >= 3 {
				break
			}
		}
		if len(infParts) > 0 {
			rows = append(rows, [2]string{"LLM Inference", strings.Join(infParts, "; ")})
		}
		if len(sig.DegradedSources) > 0 {
			rows = append(rows, [2]string{"Accel Degraded", strings.Join(sig.DegradedSources, "; ")})
		}
	}
	if len(p.AILogSignals) > 0 {
		parts := make([]string, 0, len(p.AILogSignals))
		for _, ls := range p.AILogSignals {
			parts = append(parts, fmt.Sprintf("%s(%d)", ls.Category, ls.Count))
		}
		rows = append(rows, [2]string{"AI Fault Signatures", strings.Join(parts, ", ")})
	}
	return rows
}

func renderViewMarkdown(w io.Writer, view *engine.ViewSpec) error {
	ew := &errWriter{w: w}
	ew.printf("# %s\n\n", view.Title)
	if view.Subtitle != "" {
		ew.printf("%s\n\n", view.Subtitle)
	}
	if meta := routingMeta(view); meta != "" {
		ew.printf("_%s_\n\n", meta)
	}
	if view.Cockpit != nil && len(view.Cockpit.KPIs) > 0 {
		ew.println("## Cockpit KPIs")
		ew.println()
		ew.println("| KPI | Value | Detail | Severity |")
		ew.println("| :--- | :--- | :--- | :--- |")
		for _, k := range view.Cockpit.KPIs {
			ew.printf("| %s | %s | %s | %s |\n", k.Label, k.Value, k.Detail, k.Severity)
		}
		ew.println()
	}
	if view.Cockpit != nil && len(view.Cockpit.DegradedSources) > 0 {
		ew.println("## Degraded Sources")
		ew.println()
		for _, src := range view.Cockpit.DegradedSources {
			ew.printf("- %s\n", src)
		}
		ew.println()
	}
	if view.Performance != nil {
		p := view.Performance
		ew.println("| Signal | Value |")
		ew.println("| :--- | :--- |")
		ew.printf("| CFS Throttle | %s |\n", formatPerfPct(p.CFSThrottlePct, p.CFSDataUnavailable))
		ew.printf("| Memory Headroom | %s |\n", formatPerfPct(p.MemoryHeadroomPct, p.MemoryHeadroomUnavailable))
		ew.printf("| OOMKills (24h) | %d |\n", p.OOMCount24h)
		ew.printf("| HPA Saturation | %d/%d (%.1f%%) |\n", p.HPACurrentReplicas, p.HPAMaxReplicas, p.HPASaturationPct)
		ew.printf("| Probe Failures | readiness=%d, liveness=%d |\n", p.ReadinessFailures, p.LivenessFailures)
		ew.printf("| Log Error Rate / p95 | %.2f/min / %.1fms |\n", p.LogErrorRatePerMin, p.LatencyP95Ms)
		for _, row := range networkSignalRows(p) {
			ew.printf("| %s | %s |\n", row[0], row[1])
		}
		for _, row := range acceleratorSignalRows(p) {
			ew.printf("| %s | %s |\n", row[0], row[1])
		}
		ew.println()
	}
	if l := view.LogAnomalies; l != nil {
		ew.println("| Signal | Value |")
		ew.println("| :--- | :--- |")
		ew.printf("| Target | %s |\n", l.Target.FQN())
		ew.printf("| Lines (total / error) | %d / %d |\n", l.TotalLines, l.ErrorLines)
		ew.printf("| Error Rate | %.2f/min |\n", l.ErrorRatePerMin)
		ew.printf("| Latency | p50=%.0fms p95=%.0fms p99=%.0fms |\n\n", l.P50Ms, l.P95Ms, l.P99Ms)
		if len(l.Clusters) > 0 {
			ew.println("| Signature | Count | Sample |")
			ew.println("| :--- | :--- | :--- |")
			for _, c := range l.Clusters {
				ew.printf("| %s | %d | %s |\n", c.Signature, c.Count, c.SampleLine)
			}
			ew.println()
		}
	}
	if g := view.Graph; g != nil && view.Kind == engine.ViewTopologyGraph {
		ew.println("| Graph | Value |")
		ew.println("| :--- | :--- |")
		ew.printf("| Root | %s |\n", g.Root.FQN())
		ew.printf("| Direction | %s |\n", g.Direction)
		ew.printf("| Nodes / Edges | %d / %d |\n", len(g.Nodes), len(g.Edges))
		ew.printf("| Affected | %s |\n", refList(g.Affected))
		ew.printf("| PDB Blockers | %s |\n\n", refList(g.PDBBlockers))
	}
	if len(view.Columns) > 0 {
		headers := displayColumnHeaders(view.Columns, activeSortSpec(view))
		seps := make([]string, len(view.Columns))
		for i, c := range view.Columns {
			if strings.EqualFold(c.Align, "right") {
				seps[i] = "---:"
			} else {
				seps[i] = ":---"
			}
		}
		ew.printf("| %s |\n", strings.Join(headers, " | "))
		ew.printf("| %s |\n", strings.Join(seps, " | "))
		for _, r := range view.Rows {
			ew.printf("| %s |\n", strings.Join(r.Cells, " | "))
		}
		ew.println()
	}
	if pc := view.PendingConfirmation; pc != nil {
		switch engine.NormalizeConfirmationKind(pc.Kind) {
		case engine.ConfirmKindLocalCommand:
			if pc.CommandPreview != "" {
				ew.printf("**Command**: `%s`\n\n", pc.CommandPreview)
			}
			if pc.TimeoutSeconds > 0 {
				ew.printf("**Timeout**: `%ds`\n\n", pc.TimeoutSeconds)
			}
		case engine.ConfirmKindMCPCall:
			if pc.MCPServer != "" || pc.MCPTool != "" {
				ew.printf("**MCP Tool**: `%s/%s`\n\n", pc.MCPServer, pc.MCPTool)
			}
			if pc.MCPEndpoint != "" {
				ew.printf("**Endpoint**: `%s`\n\n", pc.MCPEndpoint)
			}
			if pc.GCPProject != "" {
				ew.printf("**Project**: `%s`\n\n", pc.GCPProject)
			}
			if pc.ArgsSummary != "" {
				ew.printf("**Arguments**:\n```json\n%s\n```\n\n", pc.ArgsSummary)
			}
		}
	}
	if view.ConfirmOutcome != "" {
		ew.printf("**Outcome**: `%s`\n\n", view.ConfirmOutcome)
	}
	if view.AuditID != "" {
		ew.printf("**Audit ID**: `%s`\n\n", view.AuditID)
	}
	if undoCmd := viewUndoCommand(view); undoCmd != "" {
		ew.printf("**Rollback Hint**: `%s`\n\n", undoCmd)
	}
	if pdbWarnings := viewPDBWarnings(view); len(pdbWarnings) > 0 {
		ew.println("## PDB Warnings")
		ew.println()
		for _, warn := range pdbWarnings {
			ew.printf("- %s\n", warn)
		}
		ew.println()
	}
	if r := view.Rollout; r != nil {
		ew.println("## Rollout Status")
		ew.println()
		ew.println("| Field | Value |")
		ew.println("| :--- | :--- |")
		ew.printf("| State | `%s` |\n", r.State)
		if r.Target.Name != "" {
			ew.printf("| Target | `%s` |\n", r.Target.FQN())
		}
		if r.DesiredReplicas > 0 || r.ReadyReplicas > 0 || r.AvailableReplicas > 0 {
			ew.printf("| Replicas | %d/%d ready, %d/%d available (updated %d) |\n",
				r.ReadyReplicas, r.DesiredReplicas, r.AvailableReplicas, r.DesiredReplicas, r.UpdatedReplicas)
		}
		if r.Generation > 0 || r.ObservedGen > 0 {
			ew.printf("| Generation | %d / %d |\n", r.ObservedGen, r.Generation)
		}
		if r.ElapsedMs > 0 {
			ew.printf("| Elapsed | %dms |\n", r.ElapsedMs)
		}
		if r.Message != "" {
			ew.printf("| Message | %s |\n", r.Message)
		}
		ew.println()
	}
	if view.DiffPreview != nil && view.DiffPreview.UnifiedDiff != "" {
		ew.printf("## Diff Preview\n\n```diff\n%s```\n\n", view.DiffPreview.UnifiedDiff)
	}
	if view.Narrative != "" {
		ew.printf("## Analysis\n\n%s\n", view.Narrative)
	}
	if len(view.Warnings) > 0 {
		ew.println("\n## Warnings")
		ew.println()
		for _, warn := range view.Warnings {
			ew.printf("- %s\n", warn)
		}
	}
	return ew.err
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
		ew := &errWriter{w: w}
		ew.printlnTo(tw, "PROFILE\tPROVIDER\tMODEL\tHEALTHY\tAIRGAP_OK\tLATENCY_MS\tMESSAGE")
		for _, m := range models {
			ew.printfTo(tw, "%s\t%s\t%s\t%v\t%v\t%d\t%s\n",
				m.Profile, m.Provider, m.Model, m.Healthy, m.AirgappedAllowed, m.LatencyMs, m.Message)
		}
		ew.flush(tw)
		return ew.err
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
	if engine.NormalizeConfirmationKind(view.ConfirmKind) != engine.ConfirmKindPatch {
		return ""
	}
	if view.PendingConfirmation != nil && engine.NormalizeConfirmationKind(view.PendingConfirmation.Kind) != engine.ConfirmKindPatch {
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

func activeSortSpec(view *engine.ViewSpec) *engine.SortSpec {
	if view == nil || view.TableMeta == nil {
		return nil
	}
	return view.TableMeta.Sort
}

func displayColumnHeaders(cols []engine.TableColumn, sortSpec *engine.SortSpec) []string {
	out := make([]string, len(cols))
	for i, c := range cols {
		hdr := c.Name
		if sortSpec != nil && (strings.EqualFold(sortSpec.Column, c.Name) || strings.EqualFold(sortSpec.Column, c.Key)) {
			if sortSpec.Ascending {
				hdr += " ▲"
			} else {
				hdr += " ▼"
			}
		}
		out[i] = hdr
	}
	return out
}

func renderAlignedCLITable(ew *errWriter, cols []engine.TableColumn, rows []engine.TableRow, sortSpec *engine.SortSpec) {
	headers := displayColumnHeaders(cols, sortSpec)
	widths := make([]int, len(cols))
	for i, h := range headers {
		widths[i] = utf8.RuneCountInString(h)
	}
	for _, r := range rows {
		for i := range cols {
			if i >= len(r.Cells) {
				continue
			}
			if w := utf8.RuneCountInString(r.Cells[i]); w > widths[i] {
				widths[i] = w
			}
		}
	}

	formatRow := func(vals []string) string {
		var b strings.Builder
		for i, col := range cols {
			if i > 0 {
				b.WriteString("  ")
			}
			val := ""
			if i < len(vals) {
				val = vals[i]
			}
			w := utf8.RuneCountInString(val)
			pad := max(widths[i]-w, 0)
			if strings.EqualFold(col.Align, "right") {
				b.WriteString(strings.Repeat(" ", pad))
				b.WriteString(val)
			} else {
				b.WriteString(val)
				if i < len(cols)-1 && pad > 0 {
					b.WriteString(strings.Repeat(" ", pad))
				}
			}
		}
		return b.String()
	}

	ew.println(formatRow(headers))
	for _, r := range rows {
		ew.println(formatRow(r.Cells))
	}
}
