package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// TableSubMode classifies how a DynamicTableView renders and handles interactions.
type TableSubMode int

const (
	// TableSubModeResourceList represents a browsable Kubernetes resource or finding table.
	TableSubModeResourceList TableSubMode = iota
	// TableSubModeContextList represents the local kubeconfig contexts table (:ctx or list_kube_contexts).
	TableSubModeContextList
	// TableSubModeDetailYAML represents Tier-0 describe summary rows plus YAML or pure YAML output.
	TableSubModeDetailYAML
)

// CanvasState captures transient viewport state passed into RenderCanvas.
type CanvasState struct {
	Cursor       int
	ScrollOffset int
	Filter       string
	PolicyMode   engine.PolicyMode
}

// RenderResult carries bounded ANSI-safe canvas or overlay content plus total scrollable lines.
type RenderResult struct {
	Content    string
	TotalLines int
}

// ClassifyDynamicTable determines the interaction sub-mode of view using explicit §3.4 predicates.
func ClassifyDynamicTable(view *engine.ViewSpec) TableSubMode {
	if view == nil {
		return TableSubModeResourceList
	}
	if isContextListColumns(view.Columns) {
		return TableSubModeContextList
	}
	if view.Tier == engine.TierLocalFast && strings.TrimSpace(view.Narrative) != "" {
		return TableSubModeDetailYAML
	}
	return TableSubModeResourceList
}

func isContextListColumns(cols []engine.TableColumn) bool {
	if len(cols) != 4 {
		return false
	}
	want := [4]string{"ACTIVE", "CONTEXT", "CLUSTER", "POLICY"}
	for i := range want {
		if !strings.EqualFold(strings.TrimSpace(cols[i].Name), want[i]) {
			return false
		}
	}
	return true
}

// FilterTableRows returns rows matching filter case-insensitively across ID and cell values.
func FilterTableRows(rows []engine.TableRow, filter string) []engine.TableRow {
	q := strings.ToLower(strings.TrimSpace(filter))
	if q == "" {
		return rows
	}
	out := make([]engine.TableRow, 0, len(rows))
	for _, row := range rows {
		if rowMatchesFilter(row, q) {
			out = append(out, row)
		}
	}
	return out
}

func rowMatchesFilter(row engine.TableRow, lowerQuery string) bool {
	if strings.Contains(strings.ToLower(SanitizeInline(row.ID)), lowerQuery) {
		return true
	}
	for _, cell := range row.Cells {
		if strings.Contains(strings.ToLower(SanitizeInline(cell)), lowerQuery) {
			return true
		}
	}
	return false
}

// TableRowRef returns the ResourceRef at cursor when view is a non-empty resource-list table.
func TableRowRef(view *engine.ViewSpec, filtered []engine.TableRow, cursor int) *engine.ResourceRef {
	if view == nil || ClassifyDynamicTable(view) != TableSubModeResourceList {
		return nil
	}
	if cursor < 0 || cursor >= len(filtered) {
		return nil
	}
	return filtered[cursor].Ref
}

// RenderCanvas renders any of the five typed ViewSpec kinds into SGR-safe bounded lines.
func RenderCanvas(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) RenderResult {
	if width <= 0 || height <= 0 {
		return RenderResult{}
	}
	if view == nil {
		lines := []string{
			styleTitle(theme).Render(fitPlainCell("kais — Kubernetes SRE Workspace", width)),
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Render(fitPlainCell("No active view loaded. Press ':' for Tier-0 commands or 'i' to ask Copilot.", width)),
		}
		return RenderResult{
			Content:    clipLines(lines, width, height),
			TotalLines: len(lines),
		}
	}

	switch view.Kind {
	case engine.ViewDynamicTable:
		return renderDynamicTable(view, state, theme, width, height)
	case engine.ViewPerformanceCanvas:
		return renderPerformanceCanvas(view, state, theme, width, height)
	case engine.ViewTopologyGraph:
		return renderTopologyGraph(view, state, theme, width, height)
	case engine.ViewLogAnomaly:
		return renderLogAnomaly(view, state, theme, width, height)
	case engine.ViewDiffConfirmation:
		return renderDiffConfirmation(view, state, theme, width, height)
	default:
		lines := renderViewHeader(view, theme, width)
		lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render(
			fitPlainCell(fmt.Sprintf("Unsupported view kind %q", SanitizeInline(string(view.Kind))), width),
		))
		return RenderResult{
			Content:    clipLines(lines, width, height),
			TotalLines: len(lines),
		}
	}
}

func renderDynamicTable(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) RenderResult {
	if ClassifyDynamicTable(view) == TableSubModeDetailYAML {
		return renderDetailYAML(view, state, theme, width, height)
	}

	// DynamicTableView in resource-list and context-list modes never renders System 2 Narrative on the canvas.
	headerLines := renderViewHeader(view, theme, width)
	if filterText := strings.TrimSpace(state.Filter); filterText != "" {
		headerLines = append(headerLines, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render(
			fitPlainCell("Filter (/): "+filterText+"  [Esc clears filter]", width),
		))
	}

	filtered := FilterTableRows(view.Rows, state.Filter)
	cols := view.Columns
	if len(cols) == 0 && len(filtered) > 0 {
		for i := range filtered[0].Cells {
			cols = append(cols, engine.TableColumn{Name: fmt.Sprintf("COL%d", i+1)})
		}
	}

	colHeaderCount := 0
	if len(cols) > 0 {
		colHeaderCount = 1
	}

	if len(headerLines)+colHeaderCount >= height && height > 0 {
		return RenderResult{
			Content:    clipLines(headerLines, width, height),
			TotalLines: len(filtered),
		}
	}

	bodyH := max(height-len(headerLines)-colHeaderCount, 1)
	cursor := clampIndex(state.Cursor, len(filtered))
	start := tableWindowStart(cursor, len(filtered), bodyH)
	end := min(start+bodyH, len(filtered))

	colWidths := computeTableColumnWidths(cols, filtered, start, end, width)
	allLines := make([]string, 0, len(headerLines)+colHeaderCount+max(end-start, 1))
	allLines = append(allLines, headerLines...)

	if len(cols) > 0 {
		headCells := make([]string, len(cols))
		for i, col := range cols {
			headCells[i] = fitPlainCell(col.Name, colWidths[i])
		}
		headerRow := strings.Join(headCells, "  ")
		allLines = append(allLines, lipgloss.NewStyle().
			Foreground(lipgloss.Color(theme.TableHeaderFg)).
			Background(lipgloss.Color(theme.TableHeaderBg)).
			Bold(true).
			Render(headerRow))
	}

	if len(filtered) == 0 {
		msg := "no rows available"
		if strings.TrimSpace(state.Filter) != "" {
			msg = "no matching rows (press Esc to clear filter)"
		}
		allLines = append(allLines, lipgloss.NewStyle().
			Foreground(lipgloss.Color(theme.StatusHighlight)).
			Render(fitPlainCell(msg, width)))
		return RenderResult{
			Content:    clipLines(allLines, width, height),
			TotalLines: 1,
		}
	}

	for idx := start; idx < end; idx++ {
		row := filtered[idx]
		line := formatTableRowLine(row, cols, colWidths)
		style := styleForTableRow(row, idx == cursor, theme)
		allLines = append(allLines, style.Render(line))
	}

	return RenderResult{
		Content:    clipLines(allLines, width, height),
		TotalLines: len(filtered),
	}
}

func computeTableColumnWidths(cols []engine.TableColumn, rows []engine.TableRow, start, end, totalWidth int) []int {
	n := len(cols)
	if n == 0 {
		return nil
	}
	widths := make([]int, n)
	for i, c := range cols {
		w := lipgloss.Width(SanitizeInline(c.Name))
		if w < 4 {
			w = 4
		}
		widths[i] = w
	}

	// Sample header + visible window rows (O(height) work) so 1,000+ row tables render in sub-millisecond time.
	for i := start; i < end && i < len(rows); i++ {
		for c := 0; c < n && c < len(rows[i].Cells); c++ {
			cw := lipgloss.Width(SanitizeInline(rows[i].Cells[c]))
			if cw > widths[c] {
				widths[c] = cw
			}
		}
	}

	gap := (n - 1) * 2
	avail := max(totalWidth-gap, n)
	sum := 0
	for _, w := range widths {
		sum += w
	}
	if sum <= avail {
		return widths
	}

	scaled := make([]int, n)
	used := 0
	for i, w := range widths {
		sw := max((w*avail)/sum, 1)
		scaled[i] = sw
		used += sw
	}
	for used > avail {
		best := 0
		for i := 1; i < n; i++ {
			if scaled[i] > scaled[best] {
				best = i
			}
		}
		if scaled[best] <= 1 {
			break
		}
		scaled[best]--
		used--
	}
	return scaled
}

func formatTableRowLine(row engine.TableRow, cols []engine.TableColumn, widths []int) string {
	cells := make([]string, len(cols))
	for i := range cols {
		val := ""
		if i < len(row.Cells) {
			val = row.Cells[i]
		}
		cells[i] = fitPlainCell(val, widths[i])
	}
	return strings.Join(cells, "  ")
}

func styleForTableRow(row engine.TableRow, selected bool, theme Theme) lipgloss.Style {
	if selected {
		return lipgloss.NewStyle().
			Foreground(lipgloss.Color(theme.TableCursorFg)).
			Background(lipgloss.Color(theme.TableCursorBg)).
			Bold(true)
	}
	switch row.Severity {
	case engine.SeverityCritical:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError))
	case engine.SeverityWarning:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight))
	case engine.SeverityInfo:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd))
	default:
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TableFg))
	}
}

func renderDetailYAML(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) RenderResult {
	headerLines := renderViewHeader(view, theme, width)
	body := make([]string, 0, len(view.Rows)+32)

	if len(view.Rows) > 0 {
		body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Summary:"))
		for _, row := range view.Rows {
			field := ""
			value := ""
			if len(row.Cells) > 0 {
				field = SanitizeInline(row.Cells[0])
			}
			if len(row.Cells) > 1 {
				value = SanitizeInline(strings.Join(row.Cells[1:], " "))
			}
			body = append(body, fmt.Sprintf("  %-14s %s", field+":", value))
		}
		body = append(body, "")
	}

	if narr := strings.TrimRight(SanitizeMultiline(view.Narrative), "\n"); narr != "" {
		body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Projected Manifest:"))
		body = append(body, strings.Split(narr, "\n")...)
	}

	return renderScrollableCanvas(headerLines, body, state.ScrollOffset, theme, width, height)
}

func renderPerformanceCanvas(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) RenderResult {
	headerLines := renderViewHeader(view, theme, width)
	p := view.Performance
	if p == nil {
		body := []string{lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render("Performance report unavailable (nil data).")}
		return renderScrollableCanvas(headerLines, body, state.ScrollOffset, theme, width, height)
	}

	body := make([]string, 0, 24+len(p.LogSamples))
	if len(p.DegradedSources) > 0 {
		degraded := make([]string, len(p.DegradedSources))
		for i, src := range p.DegradedSources {
			degraded[i] = SanitizeInline(src)
		}
		body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render(
			"DEGRADED SOURCES: "+strings.Join(degraded, ", "),
		))
	}

	body = append(body,
		lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Compute & Memory:"),
		fmt.Sprintf("  CFS Throttle:    %s %.1f%%", renderBar(p.CFSThrottlePct, 14), p.CFSThrottlePct),
		fmt.Sprintf("  Memory Headroom: %s %.1f%%", renderBar(p.MemoryHeadroomPct, 14), p.MemoryHeadroomPct),
		fmt.Sprintf("  OOMKills (24h):  %d   Restart Velocity: %.1f/hr", p.OOMCount24h, p.RestartVelocityPerHr),
	)

	if len(p.ExitCodes) > 0 {
		codes := make([]int32, 0, len(p.ExitCodes))
		for code := range p.ExitCodes {
			codes = append(codes, code)
		}
		slices.Sort(codes)
		parts := make([]string, 0, len(codes))
		for _, c := range codes {
			parts = append(parts, fmt.Sprintf("%d=%d", c, p.ExitCodes[c]))
		}
		body = append(body, "  Exit Codes:      "+strings.Join(parts, "  "))
	}

	hpaLine := "  HPA:             No HPA"
	if p.HPAMaxReplicas > 0 {
		hpaLine = fmt.Sprintf("  HPA:             %d/%d replicas %s %.1f%%",
			p.HPACurrentReplicas, p.HPAMaxReplicas, renderBar(p.HPASaturationPct, 12), p.HPASaturationPct)
	}
	pdbLine := "  PDB:             No PDB"
	if p.HasPDB {
		pdbLine = fmt.Sprintf("  PDB:             disruptions allowed: %d", p.PDBDisruptionsAllowed)
	}
	body = append(body,
		"",
		lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Autoscaling & Availability:"),
		hpaLine,
		pdbLine,
		fmt.Sprintf("  Probes:          readiness failures=%d | liveness failures=%d", p.ReadinessFailures, p.LivenessFailures),
		fmt.Sprintf("  Endpoints:       %d/%d ready | Ingress healthy=%t", p.ReadyEndpoints, p.TotalEndpoints, p.IngressBackendsHealthy),
		"",
		lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Logs & Latency:"),
		fmt.Sprintf("  Log Error Rate:  %.1f/min | p50=%.1fms p95=%.1fms p99=%.1fms",
			p.LogErrorRatePerMin, p.LatencyP50Ms, p.LatencyP95Ms, p.LatencyP99Ms),
	)

	if summary := strings.TrimSpace(SanitizeMultiline(p.Summary)); summary != "" {
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Summary:"))
		for _, line := range strings.Split(summary, "\n") {
			body = append(body, "  "+line)
		}
	}
	if len(p.LogSamples) > 0 {
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Log Samples:"))
		for _, sample := range p.LogSamples {
			body = append(body, "  "+SanitizeInline(sample))
		}
	}

	return renderScrollableCanvas(headerLines, body, state.ScrollOffset, theme, width, height)
}

func renderTopologyGraph(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) RenderResult {
	headerLines := renderViewHeader(view, theme, width)
	g := view.Graph
	if g == nil {
		body := []string{lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render("Topology graph unavailable (nil data).")}
		return renderScrollableCanvas(headerLines, body, state.ScrollOffset, theme, width, height)
	}

	body := make([]string, 0, 16+len(g.Nodes)+len(g.Edges)+len(g.PDBBlockers))
	body = append(body, fmt.Sprintf("Direction: %s | Root: %s | Nodes: %d | Edges: %d | Affected: %d | PDB Blockers: %d",
		nonEmpty(SanitizeInline(g.Direction), "top-down"),
		nonEmpty(SanitizeInline(g.Root.FQN()), "unknown"),
		len(g.Nodes), len(g.Edges), len(g.Affected), len(g.PDBBlockers)))

	if len(g.PDBBlockers) > 0 {
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render("PDB Blockers:"))
		for _, b := range g.PDBBlockers {
			body = append(body, "  [PDB BLOCKER] "+SanitizeInline(b.FQN()))
		}
	}

	if len(g.Nodes) > 0 {
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Nodes:"))
		for _, n := range g.Nodes {
			var badges []string
			if n.Missing {
				badges = append(badges, "[MISSING]")
			}
			if n.ZeroEndpoints {
				badges = append(badges, "[0 ENDPOINTS]")
			}
			status := SanitizeInline(n.Status)
			if status != "" {
				badges = append(badges, "("+status+")")
			}
			line := fmt.Sprintf("  • %s  %s", SanitizeInline(n.ID), SanitizeInline(n.Ref.FQN()))
			if len(badges) > 0 {
				line += " " + strings.Join(badges, " ")
			}
			if n.Missing || n.ZeroEndpoints {
				line = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render(line)
			}
			body = append(body, line)
		}
	}

	if len(g.Edges) > 0 {
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Edges:"))
		for _, e := range g.Edges {
			line := fmt.Sprintf("  %s --[%s]--> %s", SanitizeInline(e.From), SanitizeInline(e.Relation), SanitizeInline(e.To))
			if e.Broken {
				line = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render(line + " [BROKEN]")
			}
			body = append(body, line)
		}
	}

	if len(g.Affected) > 0 {
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Affected Resources:"))
		for _, ref := range g.Affected {
			body = append(body, "  - "+SanitizeInline(ref.FQN()))
		}
	}

	return renderScrollableCanvas(headerLines, body, state.ScrollOffset, theme, width, height)
}

func renderLogAnomaly(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) RenderResult {
	headerLines := renderViewHeader(view, theme, width)
	body := make([]string, 0, 24)

	if rep := view.LogAnomalies; rep != nil {
		body = append(body,
			fmt.Sprintf("Target: %s | Total: %d | Errors: %d (%.1f/min) | p50=%.1fms p95=%.1fms p99=%.1fms",
				SanitizeInline(rep.Target.FQN()), rep.TotalLines, rep.ErrorLines, rep.ErrorRatePerMin,
				rep.P50Ms, rep.P95Ms, rep.P99Ms),
		)
		if len(rep.Clusters) > 0 {
			body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Error Clusters:"))
			for _, cl := range rep.Clusters {
				line := fmt.Sprintf("  [%s x%d] %s", SanitizeInline(cl.Level), cl.Count, SanitizeInline(cl.Signature))
				body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render(line))
				if sample := strings.TrimSpace(SanitizeInline(cl.SampleLine)); sample != "" {
					body = append(body, "      sample: "+sample)
				}
			}
		}
	} else {
		body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render("Log anomaly report unavailable (nil data)."))
	}

	// Render log tail ONLY from TierLocalFast; System 2 Narrative stays inside the Copilot drawer.
	if view.Tier == engine.TierLocalFast && strings.TrimSpace(view.Narrative) != "" {
		tail := strings.TrimRight(SanitizeMultiline(view.Narrative), "\n")
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Scrubbed Log Tail:"))
		body = append(body, strings.Split(tail, "\n")...)
	}

	return renderScrollableCanvas(headerLines, body, state.ScrollOffset, theme, width, height)
}

func renderDiffConfirmation(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) RenderResult {
	headerLines := renderViewHeader(view, theme, width)
	body := make([]string, 0, 24)

	banner, bannerColor := diffPolicyBanner(state.PolicyMode, theme)
	body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(bannerColor)).Bold(true).Render(banner))

	dp := view.DiffPreview
	if dp == nil {
		body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render("Diff preview unavailable (nil patch preview)."))
		return renderScrollableCanvas(headerLines, body, state.ScrollOffset, theme, width, height)
	}

	body = append(body,
		fmt.Sprintf("Target: %s | ResourceVersion: %s",
			SanitizeInline(dp.Target.FQN()), nonEmpty(SanitizeInline(dp.ResourceVersion), "unset")),
		fmt.Sprintf("PatchType: %s | DryRunPassed: %t",
			SanitizeInline(string(dp.PatchType)), dp.DryRunPassed),
	)

	if len(dp.PDBWarnings) > 0 {
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render("PDB Warnings:"))
		for _, w := range dp.PDBWarnings {
			body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render("  ! "+SanitizeInline(w)))
		}
	}

	if diffText := strings.TrimRight(SanitizeMultiline(dp.UnifiedDiff), "\n"); diffText != "" {
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Unified Diff:"))
		for _, line := range strings.Split(diffText, "\n") {
			body = append(body, styleDiffLine(line, theme))
		}
	}
	body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TableHeaderFg)).Render("Phase 2 read-only preview (zero cluster mutations executed) | Press Esc to dismiss"))

	return renderScrollableCanvas(headerLines, body, state.ScrollOffset, theme, width, height)
}

func diffPolicyBanner(mode engine.PolicyMode, theme Theme) (string, string) {
	switch mode {
	case engine.PolicyPropose:
		return "Policy: propose (DryRunAll) — server-side dry-run preview (Esc dismiss)", theme.StatusHighlight
	case engine.PolicyAutoSafe:
		return "Policy: auto-safe — bounded dry-run preview only in Phase 2 (Esc dismiss)", theme.StatusModify
	default:
		return "Policy: observe (RO) — read-only preview, cluster mutation blocked (Esc dismiss)", theme.StatusAdd
	}
}

func styleDiffLine(line string, theme Theme) string {
	switch {
	case strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++"):
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd)).Render(line)
	case strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"):
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render(line)
	case strings.HasPrefix(line, "@@"):
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Render(line)
	default:
		return line
	}
}

func renderViewHeader(view *engine.ViewSpec, theme Theme, width int) []string {
	title := SanitizeInline(view.Title)
	if title == "" {
		title = "kais view"
	}
	lines := []string{styleTitle(theme).Render(fitPlainCell(title, width))}
	if sub := strings.TrimSpace(SanitizeInline(view.Subtitle)); sub != "" {
		lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TableHeaderFg)).Render(fitPlainCell(sub, width)))
	}
	return lines
}

func styleTitle(theme Theme) lipgloss.Style {
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(theme.TitleFg)).
		Background(lipgloss.Color(theme.TitleBg)).
		Bold(true)
}

func renderScrollableCanvas(headerLines, bodyLines []string, scrollOffset int, theme Theme, width, height int) RenderResult {
	total := len(bodyLines)
	if len(headerLines) >= height {
		return RenderResult{
			Content:    clipLines(headerLines, width, height),
			TotalLines: total,
		}
	}
	bodyH := height - len(headerLines)
	visible, total := viewportSlice(bodyLines, scrollOffset, bodyH)
	all := make([]string, 0, len(headerLines)+len(visible))
	all = append(all, headerLines...)
	fgStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
	for _, line := range visible {
		if strings.ContainsRune(line, '\x1b') {
			all = append(all, line)
		} else {
			all = append(all, fgStyle.Render(line))
		}
	}
	return RenderResult{
		Content:    clipLines(all, width, height),
		TotalLines: total,
	}
}

func viewportSlice(lines []string, scrollOffset, height int) ([]string, int) {
	total := len(lines)
	if total == 0 || height <= 0 {
		return nil, total
	}
	maxOffset := max(total-height, 0)
	off := min(max(scrollOffset, 0), maxOffset)
	end := min(off+height, total)
	return lines[off:end], total
}

func clipLines(lines []string, width, height int) string {
	if width <= 0 || height <= 0 || len(lines) == 0 {
		return ""
	}
	limit := min(len(lines), height)
	out := make([]string, limit)
	for i := range limit {
		out[i] = clipToWidth(lines[i], width)
	}
	return strings.Join(out, "\n")
}

func clipToWidth(line string, width int) string {
	if width <= 0 {
		return ""
	}
	if !strings.ContainsRune(line, '\x1b') && len(line) <= width {
		return line
	}
	if lipgloss.Width(line) <= width {
		return line
	}
	clipped := lipgloss.NewStyle().MaxWidth(width).Render(line)
	if lipgloss.Width(clipped) <= width {
		return clipped
	}
	return ""
}

func fitPlainCell(s string, width int) string {
	if width <= 0 {
		return ""
	}
	clean := SanitizeInline(s)
	w := lipgloss.Width(clean)
	if w > width {
		if width == 1 {
			return clipToWidth(clean, 1)
		}
		clean = clipToWidth(clean, width-1) + "…"
		w = lipgloss.Width(clean)
	}
	if w < width {
		return clean + strings.Repeat(" ", width-w)
	}
	return clean
}

func clampIndex(idx, length int) int {
	if length <= 0 {
		return 0
	}
	return min(max(idx, 0), length-1)
}

func tableWindowStart(cursor, total, height int) int {
	if total <= height || height <= 0 {
		return 0
	}
	start := max(cursor-height+1, 0)
	maxStart := max(total-height, 0)
	return min(start, maxStart)
}

func renderBar(pct float64, barWidth int) string {
	if barWidth <= 0 {
		return ""
	}
	clamped := min(max(pct, 0), 100)
	filled := int((clamped / 100.0) * float64(barWidth))
	filled = min(max(filled, 0), barWidth)
	return "[" + strings.Repeat("#", filled) + strings.Repeat(".", barWidth-filled) + "]"
}

func nonEmpty(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}
