package tui

import (
	"fmt"
	"slices"
	"strconv"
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
	// TableSubModeModelList represents the interactive :models profile switcher table.
	TableSubModeModelList
	// TableSubModePolicyList represents the interactive :policy / :mode switcher table.
	TableSubModePolicyList
	// TableSubModeSkillList represents the offline :skills catalog table.
	TableSubModeSkillList
	// TableSubModeSessionList represents the interactive :sessions switcher table.
	TableSubModeSessionList
	// TableSubModeDetailYAML represents Tier-0 describe summary rows plus YAML or pure YAML output.
	TableSubModeDetailYAML
	// TableSubModeContainerList represents the Pod -> Containers drill-down table.
	TableSubModeContainerList
	// TableSubModeHelmList represents the pure-stdlib :helm releases table.
	TableSubModeHelmList
	// TableSubModeHelmHistory represents a Helm release revision history & manifest inventory view.
	TableSubModeHelmHistory
	// TableSubModePortForwardList represents the supervised loopback :pf port-forwards table.
	TableSubModePortForwardList
)

// CanvasState captures transient viewport state passed into RenderCanvas.
type CanvasState struct {
	Cursor            int
	ScrollOffset      int
	Filter            string
	SearchQuery       string
	ActiveMatchIndex  int
	PolicyMode        engine.PolicyMode
	Framed            bool
	NoWrap            bool
	GraphExpanded     bool
	GraphShowAllEdges bool
	Truncated         bool
	TruncatedCount    int
}

// RenderResult carries bounded ANSI-safe canvas or overlay content plus total scrollable lines.
type RenderResult struct {
	Content        string
	TotalLines     int
	MaxScroll      int
	HasSelectedRow bool
	SelectedRowTop int
	SelectedRowBot int
	SearchMatches  []int
	SearchError    string
}

// ClassifyDynamicTable determines the interaction sub-mode of view using typed ViewSpec.SubMode
// first (closing CRD printer-column spoofing), falling back to legacy column predicates strictly
// for untyped views without a valid resource GVR.
func ClassifyDynamicTable(view *engine.ViewSpec) TableSubMode {
	if view == nil {
		return TableSubModeResourceList
	}
	if view.SubMode != engine.ViewSubModeUnspecified {
		switch view.SubMode {
		case engine.ViewSubModeContextList:
			return TableSubModeContextList
		case engine.ViewSubModeModelList:
			return TableSubModeModelList
		case engine.ViewSubModePolicyList:
			return TableSubModePolicyList
		case engine.ViewSubModeSkillList:
			return TableSubModeSkillList
		case engine.ViewSubModeSessionList:
			return TableSubModeSessionList
		case engine.ViewSubModeDetailYAML, engine.ViewSubModeDescribe:
			return TableSubModeDetailYAML
		case engine.ViewSubModeContainerList:
			return TableSubModeContainerList
		case engine.ViewSubModeHelmList:
			return TableSubModeHelmList
		case engine.ViewSubModeHelmHistory:
			return TableSubModeHelmHistory
		case engine.ViewSubModePortForwardList:
			return TableSubModePortForwardList
		case engine.ViewSubModeDashAccel, engine.ViewSubModeAccelList, engine.ViewSubModeGPUList, engine.ViewSubModeTPUList:
			return TableSubModeResourceList
		default:
			return TableSubModeResourceList
		}
	}
	if view.TableMeta != nil && view.TableMeta.GVR.Valid() {
		return TableSubModeResourceList
	}
	if isContextListColumns(view.Columns) {
		return TableSubModeContextList
	}
	if isModelListColumns(view.Columns) {
		return TableSubModeModelList
	}
	if isPolicyListColumns(view.Columns) {
		return TableSubModePolicyList
	}
	if isSkillListColumns(view.Columns) {
		return TableSubModeSkillList
	}
	if isSessionListColumns(view.Columns) {
		return TableSubModeSessionList
	}
	if view.Tier == engine.TierLocalFast && strings.TrimSpace(view.Narrative) != "" {
		return TableSubModeDetailYAML
	}
	return TableSubModeResourceList
}

func isContextListColumns(cols []engine.TableColumn) bool {
	return matchExactColumnNames(cols, "ACTIVE", "CONTEXT", "CLUSTER", "POLICY")
}

func isModelListColumns(cols []engine.TableColumn) bool {
	return matchExactColumnNames(cols, "ACTIVE", "PROFILE", "ROLE", "PROVIDER", "MODEL", "STATUS")
}

func isPolicyListColumns(cols []engine.TableColumn) bool {
	return matchExactColumnNames(cols, "ACTIVE", "MODE", "ACCESS", "DESCRIPTION")
}

func isSkillListColumns(cols []engine.TableColumn) bool {
	return matchExactColumnNames(cols, "SKILL", "SOURCE", "DESCRIPTION")
}

func isSessionListColumns(cols []engine.TableColumn) bool {
	return matchExactColumnNames(cols, "ACTIVE", "SESSION", "EVENTS", "UPDATED", "PREVIEW")
}

func matchExactColumnNames(cols []engine.TableColumn, want ...string) bool {
	if len(cols) != len(want) {
		return false
	}
	for i := range want {
		if !strings.EqualFold(strings.TrimSpace(cols[i].Name), want[i]) {
			return false
		}
	}
	return true
}

// FilterTableRows returns rows matching filter using universal "/" search semantics
// (plain substring, inverse !pat, and bounded RE2 /re/ or ~re). Use FilterTableRowsWithColumns
// when table column headers are available for column predicates (col=val, col!=val, col~re).
func FilterTableRows(rows []engine.TableRow, filter string) []engine.TableRow {
	filtered, _ := FilterTableRowsWithColumns(nil, rows, filter)
	return filtered
}

// TableRowRef returns the ResourceRef at cursor when view is a non-empty resource or drill-down table.
func TableRowRef(view *engine.ViewSpec, filtered []engine.TableRow, cursor int) *engine.ResourceRef {
	if view == nil {
		return nil
	}
	switch ClassifyDynamicTable(view) {
	case TableSubModeResourceList, TableSubModeContainerList, TableSubModeHelmList, TableSubModeHelmHistory:
	default:
		return nil
	}
	if cursor < 0 || cursor >= len(filtered) {
		return nil
	}
	return filtered[cursor].Ref
}

// RenderCanvas renders any of the five typed ViewSpec kinds into SGR-safe bounded lines.
func RenderCanvas(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) RenderResult {
	_, res := renderCanvasSelectableLines(view, state, theme, width, height)
	return res
}

func renderCanvasSelectableLines(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	if width <= 0 || height <= 0 {
		return nil, RenderResult{}
	}
	if view == nil {
		lines := canvasNewlineSelectableLines([]string{
			styleTitle(theme).Render(fitPlainCell("Kubernetes SRE Workspace", width)),
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Render(fitPlainCell("No active view loaded. Press ':' for Tier-0 commands or 'i' to ask Kopilot.", width)),
		})
		sel, content := clipSelectableLines(lines, width, height)
		return sel, RenderResult{
			Content:    content,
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
		lines := renderViewHeader(view, state.Framed, theme, width)
		lines = append(lines, SelectableLine{
			Styled: lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render(
				fitPlainCell(fmt.Sprintf("Unsupported view kind %q", SanitizeInline(string(view.Kind))), width),
			),
			WrapJoin: WrapJoinNewline,
		})
		sel, content := clipSelectableLines(lines, width, height)
		return sel, RenderResult{
			Content:    content,
			TotalLines: len(lines),
		}
	}
}

func renderDynamicTable(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	if ClassifyDynamicTable(view) == TableSubModeDetailYAML {
		return renderDetailYAML(view, state, theme, width, height)
	}
	filtered, _ := FilterTableRowsWithColumns(view.Columns, view.Rows, state.Filter)
	return renderDynamicTableWithFiltered(view, filtered, state, theme, width, height)
}

func renderDynamicTableWithFiltered(view *engine.ViewSpec, filtered []engine.TableRow, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	if ClassifyDynamicTable(view) == TableSubModeDetailYAML {
		return renderDetailYAML(view, state, theme, width, height)
	}

	pal := theme.Palette()
	// DynamicTableView in resource-list and context-list modes never renders System 2 Narrative on the canvas.
	headerLines := renderViewHeaderWithState(view, state, theme, width)
	sq := ParseSearchQuery(state.Filter)
	if filterText := strings.TrimSpace(state.Filter); filterText != "" {
		if sq.Err != nil {
			headerLines = append(headerLines, SelectableLine{
				Styled: lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render(
					fitPlainCell("Filter (/): "+SanitizeInline(filterText)+"  [invalid: "+sq.ErrorMessage()+" — Esc clears]", width),
				),
				WrapJoin: WrapJoinNewline,
			})
		} else {
			headerLines = append(headerLines, SelectableLine{
				Styled: lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true).Render(
					fitPlainCell("Filter (/): "+SanitizeInline(filterText)+"  [Esc clears filter]", width),
				),
				WrapJoin: WrapJoinNewline,
			})
		}
	}
	if view.Cockpit != nil && len(view.Cockpit.DegradedSources) > 0 && height >= len(headerLines)+6 {
		headerLines = append(headerLines, renderDegradedBanner(view.Cockpit.DegradedSources, theme, width, true)...)
	}
	if cockpitLines := renderCockpitStrip(view.Cockpit, theme, width, height-len(headerLines)-4); len(cockpitLines) > 0 {
		headerLines = append(headerLines, canvasNewlineSelectableLines(cockpitLines)...)
	}

	cols := view.Columns
	if len(cols) == 0 && len(filtered) > 0 {
		for i := range filtered[0].Cells {
			cols = append(cols, engine.TableColumn{Name: fmt.Sprintf("COL%d", i+1)})
		}
	}

	colHeaderCount := 0
	dividerCount := 0
	if len(cols) > 0 {
		colHeaderCount = 1
		if height >= len(headerLines)+4 && width >= 12 {
			dividerCount = 1
		}
	}

	if len(headerLines)+colHeaderCount >= height && height > 0 {
		sel, content := clipSelectableLines(headerLines, width, height)
		return sel, RenderResult{
			Content:     content,
			TotalLines:  len(filtered),
			SearchError: sq.ErrorMessage(),
		}
	}

	// Optional Helm release revision manifest inventory section (pure-stdlib, zero values/config).
	var helmInvLines []SelectableLine
	if view.SubMode == engine.ViewSubModeHelmHistory && view.Tier == engine.TierLocalFast && strings.TrimSpace(view.Narrative) != "" {
		rawInv := strings.Split(strings.TrimRight(SanitizeMultiline(view.Narrative), "\n"), "\n")
		headStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true)
		fgStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
		hlStyle := SearchHighlightStyle(theme)
		helmInvLines = append(helmInvLines, SelectableLine{Styled: "", WrapJoin: WrapJoinNewline})
		for i, line := range rawInv {
			styled := line
			if i == 0 {
				styled = headStyle.Render(line)
			} else {
				styled = fgStyle.Render(line)
			}
			if !sq.IsEmpty() && sq.Valid() && !sq.Invert {
				styled = sq.HighlightLine(styled, hlStyle)
			}
			helmInvLines = append(helmInvLines, SelectableLine{Styled: styled, WrapJoin: WrapJoinNewline})
		}
	}

	availBodyH := max(height-len(headerLines)-colHeaderCount-dividerCount, 1)
	invReserve := 0
	if len(helmInvLines) > 0 && availBodyH > 3 {
		minTableRows := min(max(len(filtered), 1), max(availBodyH/2, 2))
		invReserve = min(len(helmInvLines), max(availBodyH-minTableRows, 0))
	}
	bodyH := max(availBodyH-invReserve, 1)
	cursor := clampIndex(state.Cursor, len(filtered))
	start := tableWindowStart(cursor, len(filtered), bodyH)
	end := min(start+bodyH, len(filtered))

	var sortSpec *engine.SortSpec
	if view.TableMeta != nil {
		sortSpec = view.TableMeta.Sort
	}
	colWidths, gapStr, hasAccent := computeTableLayout(cols, sortSpec, filtered, start, end, width)
	allLines := make([]SelectableLine, 0, len(headerLines)+colHeaderCount+dividerCount+max(end-start, 1)+invReserve)
	allLines = append(allLines, headerLines...)

	if len(cols) > 0 {
		headCells := make([]string, len(cols))
		for i, col := range cols {
			hdr := displayColumnHeader(col, sortSpec)
			if strings.EqualFold(col.Align, "right") {
				headCells[i] = fitRightAlignedCell(hdr, colWidths[i])
			} else {
				headCells[i] = fitPlainCell(hdr, colWidths[i])
			}
		}
		prefix := ""
		if hasAccent {
			prefix = "  "
		}
		headerRow := prefix + strings.Join(headCells, gapStr)
		allLines = append(allLines, SelectableLine{
			Styled: lipgloss.NewStyle().
				Foreground(lipgloss.Color(pal.MutedFg)).
				Background(lipgloss.Color(theme.TableHeaderBg)).
				Bold(true).
				Render(clipToWidth(headerRow, width)),
			WrapJoin: WrapJoinNewline,
		})
		if dividerCount > 0 {
			allLines = append(allLines, SelectableLine{
				Styled: lipgloss.NewStyle().
					Foreground(lipgloss.Color(pal.SubtleFg)).
					Render(strings.Repeat("─", width)),
				WrapJoin: WrapJoinNewline,
			})
		}
	}

	if len(filtered) == 0 {
		msg := "no rows available"
		if strings.TrimSpace(state.Filter) != "" {
			msg = "no matching rows (press Esc to clear filter)"
		}
		allLines = append(allLines, SelectableLine{
			Styled: lipgloss.NewStyle().
				Foreground(lipgloss.Color(theme.StatusHighlight)).
				Render(fitPlainCell(msg, width)),
			WrapJoin: WrapJoinNewline,
		})
		if invReserve > 0 {
			allLines = append(allLines, helmInvLines[:invReserve]...)
		}
		sel, content := clipSelectableLines(allLines, width, height)
		return sel, RenderResult{
			Content:     content,
			TotalLines:  1,
			SearchError: sq.ErrorMessage(),
		}
	}

	styles := newTableStyles(theme, pal)
	hlStyle := SearchHighlightStyle(theme)
	matchColIdx := sq.ResolveColumnIndex(cols)
	for idx := start; idx < end; idx++ {
		line := formatStyledTableRow(filtered[idx], cols, colWidths, gapStr, hasAccent, idx == cursor, width, styles, sq, matchColIdx, hlStyle)
		allLines = append(allLines, SelectableLine{Styled: line, WrapJoin: WrapJoinNewline})
	}
	if invReserve > 0 {
		allLines = append(allLines, helmInvLines[:invReserve]...)
	}

	sel, content := clipSelectableLines(allLines, width, height)
	return sel, RenderResult{
		Content:     content,
		TotalLines:  len(filtered),
		SearchError: sq.ErrorMessage(),
	}
}

type tableColRole int

const (
	roleFlex tableColRole = iota
	roleMuted
	roleName
	roleActive
	roleReady
	roleStatus
	roleRestarts
	roleSeverity
	rolePolicy
	rolePercentUsage
	roleAllowed
	roleType
	roleCondition
	roleAllowLog
	roleDenyLog
	roleVerdict
	roleLocalAddr
	roleAccelHealth
)

func classifyColRole(name string) tableColRole {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "NAMESPACE", "NS", "NODE", "AGE", "VERSION", "UPDATED", "REVISION", "APP VERSION", "ZONE", "WAIT":
		return roleMuted
	case "NAME", "CONTEXT", "SKILL", "SESSION", "TARGET", "SLICE":
		return roleName
	case "ACTIVE":
		return roleActive
	case "READY", "HOSTS":
		return roleReady
	case "STATUS", "PHASE", "STATE":
		return roleStatus
	case "RESTARTS", "RECONNECTS":
		return roleRestarts
	case "SEV", "SEVERITY":
		return roleSeverity
	case "POLICY", "MODE":
		return rolePolicy
	case "%CPU", "%MEM", "%CPU/R", "%CPU/L", "%MEM/R", "%MEM/L", "UTIL%", "MEM%", "DUTY/HBM":
		return rolePercentUsage
	case "ALLOWED":
		return roleAllowed
	case "TYPE":
		return roleType
	case "PROGRAMMED", "ACCEPTED", "RESOLVED-REFS", "CONDITION", "SYNCED", "ADMITTED", "PROVISIONED":
		return roleCondition
	case "ALLOW-LOG":
		return roleAllowLog
	case "DENY-LOG":
		return roleDenyLog
	case "VERDICT":
		return roleVerdict
	case "LOCAL":
		return roleLocalAddr
	case "HEALTH/SLICE", "XID/ECC/THROTTLE", "PARTITIONS":
		return roleAccelHealth
	default:
		return roleFlex
	}
}

func displayColumnHeader(col engine.TableColumn, sort *engine.SortSpec) string {
	name := SanitizeInline(col.Name)
	if sort == nil || strings.TrimSpace(sort.Column) == "" {
		return name
	}
	if strings.EqualFold(col.Name, sort.Column) || (col.Key != "" && strings.EqualFold(col.Key, sort.Column)) {
		if sort.Ascending {
			return name + " ▲"
		}
		return name + " ▼"
	}
	return name
}

func computeTableLayout(cols []engine.TableColumn, sortSpec *engine.SortSpec, rows []engine.TableRow, start, end, totalWidth int) ([]int, string, bool) {
	n := len(cols)
	if n == 0 || totalWidth <= 0 {
		return nil, "", false
	}

	hasAccent := totalWidth >= 12 && totalWidth-2 >= n
	contentW := totalWidth
	if hasAccent {
		contentW -= 2
	}

	natural := make([]int, n)
	floors := make([]int, n)
	weights := make([]int, n)
	roles := make([]tableColRole, n)

	for i, c := range cols {
		hw := lipgloss.Width(displayColumnHeader(c, sortSpec))
		w := max(hw, 3)
		natural[i] = w
		roles[i] = classifyColRole(c.Name)
	}

	// Sample header + visible window rows (O(height) work) so 1,000+ row tables render in sub-millisecond time.
	for i := start; i < end && i < len(rows); i++ {
		for c := 0; c < n && c < len(rows[i].Cells); c++ {
			cw := lipgloss.Width(SanitizeInline(rows[i].Cells[c]))
			if cw > natural[c] {
				natural[c] = cw
			}
		}
	}

	gap := 2
	sumNat := 0
	for _, w := range natural {
		sumNat += w
	}
	if n > 1 && sumNat+(n-1)*2 > contentW {
		gap = 1
	}
	if n > 1 && contentW < n+(n-1) {
		gap = 0
	}
	gapStr := strings.Repeat(" ", gap)
	avail := max(contentW-(n-1)*gap, n)

	if sumNat <= avail {
		return natural, gapStr, hasAccent
	}

	for i, col := range cols {
		hw := max(lipgloss.Width(displayColumnHeader(col, sortSpec)), 1)
		upper := strings.ToUpper(strings.TrimSpace(col.Name))
		switch {
		case upper == "READY":
			floors[i] = min(natural[i], max(hw, 5))
			weights[i] = 1
		case upper == "RESTARTS" || upper == "RECONNECTS":
			floors[i] = min(natural[i], max(hw, 8))
			weights[i] = 1
		case upper == "STATUS" || upper == "PHASE" || upper == "STATE":
			floors[i] = min(natural[i], max(hw, 11))
			weights[i] = 2
		case upper == "ACTIVE":
			floors[i] = min(natural[i], max(hw, 6))
			weights[i] = 1
		case upper == "AGE" || upper == "REVISION" || upper == "REMOTE":
			floors[i] = min(natural[i], max(hw, 6))
			weights[i] = 1
		case upper == "LOCAL":
			floors[i] = min(natural[i], max(hw, 14))
			weights[i] = 2
		case upper == "CHART" || upper == "APP VERSION":
			floors[i] = min(natural[i], max(hw, 8))
			weights[i] = 2
		case upper == "IMAGE" || upper == "DESCRIPTION":
			floors[i] = min(natural[i], max(hw, 10))
			weights[i] = 3
		case upper == "MODEL/TOPOLOGY" || upper == "MODEL/MIG" || upper == "ACCELERATOR" ||
			upper == "PARTITIONS" || upper == "HEALTH/SLICE" || upper == "XID/ECC/THROTTLE" ||
			upper == "RESERVED-BY" || upper == "SELECTORS" || upper == "SELECTOR" ||
			upper == "DRIVER" || upper == "CLUSTER-QUEUE" || upper == "MODEL":
			floors[i] = min(natural[i], max(hw, 8))
			weights[i] = 3
		case upper == "SEV" || upper == "SEVERITY" || upper == "ANALYZER" || upper == "POLICY" ||
			upper == "TYPE" || upper == "COUNT" || upper == "QOS" || upper == "PCT" ||
			upper == "P95" || upper == "NS" || upper == "FIELD" ||
			upper == "CPU" || upper == "MEM" ||
			upper == "%CPU" || upper == "%MEM" || upper == "%CPU/R" || upper == "%CPU/L" || upper == "%MEM/R" || upper == "%MEM/L" ||
			upper == "UTIL%" || upper == "MEM%" || upper == "DUTY/HBM" || upper == "CHIPS" ||
			upper == "HOSTS" || upper == "ADMITTED" || upper == "PENDING" || upper == "PROVISIONED" ||
			upper == "SIZE" || upper == "DEVICES" || upper == "WAIT" || upper == "TARGET-PORT":
			floors[i] = min(natural[i], max(hw, 4))
			weights[i] = 1
		case upper == "RULES" || upper == "PARENTS" || upper == "PROGRAMMED" ||
			upper == "ACCEPTED" || upper == "ATTACHED-ROUTES" || upper == "RESOLVED-REFS":
			floors[i] = min(natural[i], max(hw, 5))
			weights[i] = 1
		case roles[i] == roleName || upper == "MESSAGE" || (i == 0 && upper == "NODE"):
			floors[i] = min(natural[i], max(hw, 10))
			weights[i] = 4
		case upper == "NAMESPACE" || upper == "CLUSTER" || upper == "CONTEXT":
			floors[i] = min(natural[i], max(hw, 8))
			weights[i] = 2
		default:
			floors[i] = min(natural[i], max(hw, 6))
			weights[i] = 2
		}
	}

	floorSum := 0
	for _, f := range floors {
		floorSum += f
	}

	if floorSum > avail {
		return proportionalFitWidths(floors, avail), gapStr, hasAccent
	}

	widths := slices.Clone(floors)
	rem := avail - floorSum
	for rem > 0 {
		progressed := false
		totalWeight := 0
		for i := range widths {
			if widths[i] < natural[i] {
				totalWeight += weights[i]
			}
		}
		if totalWeight == 0 {
			break
		}
		allocated := 0
		for i := range widths {
			if widths[i] >= natural[i] {
				continue
			}
			share := (rem * weights[i]) / totalWeight
			if share == 0 {
				continue
			}
			add := min(share, natural[i]-widths[i])
			if add > 0 {
				widths[i] += add
				allocated += add
				progressed = true
			}
		}
		if allocated == 0 {
			// Distribute residual single columns by highest weight first.
			for pass := 4; pass >= 1 && rem > 0; pass-- {
				for i := range widths {
					if rem == 0 {
						break
					}
					if weights[i] >= pass && widths[i] < natural[i] {
						widths[i]++
						rem--
						progressed = true
					}
				}
			}
		} else {
			rem -= allocated
		}
		if !progressed {
			break
		}
	}

	return widths, gapStr, hasAccent
}

func proportionalFitWidths(bases []int, avail int) []int {
	n := len(bases)
	sum := 0
	for _, b := range bases {
		sum += b
	}
	if sum <= 0 {
		sum = n
	}
	scaled := make([]int, n)
	used := 0
	for i, w := range bases {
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

type tableStyles struct {
	fg           lipgloss.Style
	muted        lipgloss.Style
	name         lipgloss.Style
	nameCrit     lipgloss.Style
	ok           lipgloss.Style
	cyan         lipgloss.Style
	warn         lipgloss.Style
	modify       lipgloss.Style
	crit         lipgloss.Style
	accentCursor lipgloss.Style
	selGap       lipgloss.Style
	selFg        lipgloss.Style
	selMuted     lipgloss.Style
	selOK        lipgloss.Style
	selCyan      lipgloss.Style
	selWarn      lipgloss.Style
	selCrit      lipgloss.Style
}

func newTableStyles(theme Theme, pal Palette) tableStyles {
	selBg := lipgloss.Color(pal.SelectedBg)
	return tableStyles{
		fg:           lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TableFg)),
		muted:        lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)),
		name:         lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true),
		nameCrit:     lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true),
		ok:           lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd)).Bold(true),
		cyan:         lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Bold(true),
		warn:         lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true),
		modify:       lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusModify)).Bold(true),
		crit:         lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true),
		accentCursor: lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(selBg).Bold(true),
		selGap:       lipgloss.NewStyle().Background(selBg),
		selFg:        lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Background(selBg).Bold(true),
		selMuted:     lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(selBg),
		selOK:        lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd)).Background(selBg).Bold(true),
		selCyan:      lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Background(selBg).Bold(true),
		selWarn:      lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Background(selBg).Bold(true),
		selCrit:      lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Background(selBg).Bold(true),
	}
}

func formatStyledTableRow(row engine.TableRow, cols []engine.TableColumn, widths []int, gapStr string, hasAccent, selected bool, totalWidth int, st tableStyles, sq SearchQuery, matchColIdx int, hlStyle lipgloss.Style) string {
	var b strings.Builder
	b.Grow(totalWidth + 64)
	if hasAccent {
		if selected {
			b.WriteString(st.accentCursor.Render("▌ "))
		} else {
			b.WriteString("  ")
		}
	}

	gapRendered := gapStr
	if selected && gapStr != "" {
		gapRendered = st.selGap.Render(gapStr)
	}

	doHighlight := !sq.IsEmpty() && sq.Valid() && !sq.Invert && sq.Kind != SearchKindColumnNeq
	for i, col := range cols {
		if i > 0 {
			b.WriteString(gapRendered)
		}
		raw := ""
		if i < len(row.Cells) {
			raw = row.Cells[i]
		}
		var cellText string
		if strings.EqualFold(col.Align, "right") {
			cellText = fitRightAlignedCell(raw, widths[i])
		} else {
			cellText = fitPlainCell(raw, widths[i])
		}
		style := styleForCell(classifyColRole(col.Name), raw, row.Severity, selected, st)
		if doHighlight {
			b.WriteString(sq.HighlightTableCell(cellText, style, hlStyle, i, matchColIdx))
		} else {
			b.WriteString(style.Render(cellText))
		}
	}

	if selected {
		out := b.String()
		if w := lipgloss.Width(out); w < totalWidth {
			out += st.selGap.Render(strings.Repeat(" ", totalWidth-w))
		}
		return out
	}
	return b.String()
}

func styleForCell(role tableColRole, val string, sev engine.Severity, selected bool, st tableStyles) lipgloss.Style {
	trim := strings.TrimSpace(val)
	lower := strings.ToLower(trim)

	pick := func(normal, sel lipgloss.Style) lipgloss.Style {
		if selected {
			return sel
		}
		return normal
	}

	if trim == "-" || lower == "n/a" {
		return pick(st.muted, st.selMuted)
	}

	switch role {
	case roleMuted:
		return pick(st.muted, st.selMuted)
	case roleName:
		if sev == engine.SeverityCritical {
			return pick(st.nameCrit, st.selCrit)
		}
		return pick(st.name, st.selFg)
	case roleActive:
		if trim == "*" || lower == "true" || lower == "yes" {
			return pick(st.ok, st.selOK)
		}
		if lower == "false" || lower == "no" {
			return pick(st.crit, st.selCrit)
		}
		return pick(st.muted, st.selMuted)
	case roleReady:
		if lower == "true" {
			return pick(st.ok, st.selOK)
		}
		if lower == "false" {
			return pick(st.crit, st.selCrit)
		}
		if a, b, ok := parseReadyPair(trim); ok && b > 0 {
			switch a {
			case b:
				return pick(st.ok, st.selOK)
			case 0:
				return pick(st.crit, st.selCrit)
			default:
				return pick(st.warn, st.selWarn)
			}
		}
	case roleRestarts:
		if n, err := strconv.Atoi(trim); err == nil {
			switch {
			case n >= 5:
				return pick(st.crit, st.selCrit)
			case n > 0:
				return pick(st.warn, st.selWarn)
			default:
				return pick(st.muted, st.selMuted)
			}
		}
	case roleStatus:
		switch lower {
		case "running", "active", "ready", "bound", "succeeded", "healthy", "ok", "deployed", "allocated":
			return pick(st.ok, st.selOK)
		case "completed":
			return pick(st.cyan, st.selCyan)
		case "disabled", "stopped", "uninstalled", "suspended":
			return pick(st.muted, st.selMuted)
		case "pending", "terminating", "containercreating", "podinitializing", "unknown", "init:0/1",
			"reconnecting", "superseded", "uninstalling", "waiting":
			return pick(st.warn, st.selWarn)
		case "crashloopbackoff", "oomkilled", "imagepullbackoff", "errimagepull", "error", "failed",
			"evicted", "notready", "createcontainerconfigerror", "backoff", "missing key", "airgap-blocked",
			"degraded", "incomplete", "tpu_unhealthy", "unhealthy", "preempting":
			return pick(st.crit, st.selCrit)
		default:
			switch {
			case strings.HasPrefix(lower, "pending-") || strings.Contains(lower, "crashloop") ||
				strings.Contains(lower, "oom") || strings.Contains(lower, "backoff") || strings.Contains(lower, "error") ||
				strings.Contains(lower, "unhealthy") || strings.Contains(lower, "degraded") ||
				strings.Contains(lower, "incomplete") || strings.Contains(lower, "preempt"):
				return pick(st.crit, st.selCrit)
			case strings.HasPrefix(lower, "waiting"):
				return pick(st.warn, st.selWarn)
			}
		}
	case roleSeverity:
		switch lower {
		case "critical", "high", "error":
			return pick(st.crit, st.selCrit)
		case "warning", "warn", "medium":
			return pick(st.warn, st.selWarn)
		case "info", "low", "ok":
			return pick(st.ok, st.selOK)
		}
	case rolePolicy:
		switch lower {
		case "propose":
			return pick(st.warn, st.selWarn)
		case "auto-safe":
			if selected {
				return st.selWarn
			}
			return st.modify
		default:
			return pick(st.ok, st.selOK)
		}
	case rolePercentUsage:
		if pct, ok := parseMaxPercentCell(trim); ok {
			switch {
			case pct >= 90:
				return pick(st.crit, st.selCrit)
			case pct >= 75:
				return pick(st.warn, st.selWarn)
			default:
				return pick(st.ok, st.selOK)
			}
		}
	case roleAllowed:
		if n, err := strconv.Atoi(trim); err == nil {
			if n <= 0 {
				return pick(st.crit, st.selCrit)
			}
			return pick(st.ok, st.selOK)
		}
	case roleType:
		switch lower {
		case "warning", "warn", "init":
			return pick(st.warn, st.selWarn)
		case "ephemeral":
			return pick(st.cyan, st.selCyan)
		case "normal", "container":
			return pick(st.muted, st.selMuted)
		}
	case roleCondition:
		switch lower {
		case "true", "error=false", "admitted=true", "provisioned=true", "accepted=true",
			"available=true", "quotareserved=true", "finished=true", "completed", "startuppolicycompleted":
			return pick(st.ok, st.selOK)
		case "false", "error=true", "failed", "failed=true", "evicted=true",
			"capacityrevoked=true", "bookingexpired=true", "available=false",
			"admitted=false", "provisioned=false", "accepted=false":
			return pick(st.crit, st.selCrit)
		case "unknown", "error=unknown", "suspended", "progressing=true", "progressing=false":
			return pick(st.warn, st.selWarn)
		}
	case roleAllowLog:
		switch lower {
		case "true":
			return pick(st.ok, st.selOK)
		case "false":
			return pick(st.muted, st.selMuted)
		}
	case roleDenyLog:
		switch lower {
		case "true":
			return pick(st.ok, st.selOK)
		case "false":
			return pick(st.warn, st.selWarn)
		}
	case roleVerdict:
		switch lower {
		case "forwarded":
			return pick(st.ok, st.selOK)
		case "dropped", "error":
			return pick(st.crit, st.selCrit)
		case "audit":
			return pick(st.warn, st.selWarn)
		}
	case roleLocalAddr:
		return pick(st.cyan, st.selCyan)
	case roleAccelHealth:
		switch {
		case containsAnyFold(trim, "xid:", "xid ", "ecc:", "rowremap", "preempting", "tpuunhealthy", "tpu_unhealthy", "unhealthy", "notready", "incomplete", "degraded", "failed", "evicted", "thermal", "power_brake", "throttle"):
			return pick(st.crit, st.selCrit)
		case containsAnyFold(trim, "unknown", "pending", "warn"):
			return pick(st.warn, st.selWarn)
		case lower == "ok" || lower == "ready" || lower == "healthy" || containsAnyFold(trim, ":healthy"):
			return pick(st.ok, st.selOK)
		}
	}

	switch sev {
	case engine.SeverityCritical:
		return pick(st.crit, st.selCrit)
	case engine.SeverityWarning:
		return pick(st.warn, st.selWarn)
	case engine.SeverityInfo:
		return pick(st.ok, st.selOK)
	default:
		return pick(st.fg, st.selFg)
	}
}

func parseReadyPair(s string) (int, int, bool) {
	aStr, bStr, ok := strings.Cut(s, "/")
	if !ok {
		return 0, 0, false
	}
	a, errA := strconv.Atoi(strings.TrimSpace(aStr))
	b, errB := strconv.Atoi(strings.TrimSpace(bStr))
	if errA != nil || errB != nil {
		return 0, 0, false
	}
	return a, b, true
}

func parseMaxPercentCell(s string) (float64, bool) {
	if strings.HasSuffix(s, "%") && !strings.Contains(s, "/") {
		if pct, err := strconv.ParseFloat(strings.TrimSuffix(s, "%"), 64); err == nil {
			return pct, true
		}
		return 0, false
	}
	if left, right, ok := strings.Cut(s, "/"); ok {
		l := strings.TrimSpace(left)
		r := strings.TrimSpace(right)
		var best float64
		found := false
		for _, tok := range []string{l, r} {
			if !strings.HasSuffix(tok, "%") {
				continue
			}
			if pct, err := strconv.ParseFloat(strings.TrimSuffix(tok, "%"), 64); err == nil {
				if !found || pct > best {
					best = pct
					found = true
				}
			}
		}
		return best, found
	}
	return 0, false
}

type preparedScrollCanvas struct {
	header        []SelectableLine
	body          []SelectableLine
	bodyH         int
	maxScroll     int
	hasSel        bool
	selTop        int
	selBot        int
	searchMatches []int
	searchError   string
}

func makePreparedScrollCanvas(header, body []SelectableLine, height int, hasSel bool, selTop, selBot int) preparedScrollCanvas {
	bodyH := max(height-len(header), 0)
	maxScroll := 0
	if len(header) < height {
		maxScroll = max(len(body)-bodyH, 0)
	}
	return preparedScrollCanvas{
		header:    header,
		body:      body,
		bodyH:     bodyH,
		maxScroll: maxScroll,
		hasSel:    hasSel,
		selTop:    selTop,
		selBot:    selBot,
	}
}

func prepareWithCanvasSearch(header, body []SelectableLine, state CanvasState, theme Theme, width, height int, hasSel bool, selTop, selBot int) preparedScrollCanvas {
	qStr := strings.TrimSpace(state.SearchQuery)
	if qStr == "" {
		qStr = strings.TrimSpace(state.Filter)
	}
	if qStr == "" {
		return makePreparedScrollCanvas(header, body, height, hasSel, selTop, selBot)
	}
	hlBody, idx := ApplySearchToSelectableLines(body, qStr, state.ActiveMatchIndex, theme)
	if bar := FormatSearchStatusBar(qStr, idx, theme, width); bar != "" {
		header = append(slices.Clone(header), SelectableLine{Styled: bar, WrapJoin: WrapJoinNewline})
	}
	prep := makePreparedScrollCanvas(header, hlBody, height, hasSel, selTop, selBot)
	prep.searchMatches = idx.Matches
	prep.searchError = idx.Query.ErrorMessage()
	return prep
}

func slicePreparedCanvas(prep preparedScrollCanvas, scrollOffset int, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	selLines, res := renderScrollableCanvas(prep.header, prep.body, scrollOffset, theme, width, height)
	res.HasSelectedRow = prep.hasSel
	res.SelectedRowTop = prep.selTop
	res.SelectedRowBot = prep.selBot
	res.SearchMatches = prep.searchMatches
	res.SearchError = prep.searchError
	return selLines, res
}

func prepareScrollableCanvasView(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) (preparedScrollCanvas, bool) {
	if view == nil || width <= 0 || height <= 0 {
		return preparedScrollCanvas{}, false
	}
	switch view.Kind {
	case engine.ViewDynamicTable:
		if ClassifyDynamicTable(view) == TableSubModeDetailYAML {
			return prepareDetailYAML(view, state, theme, width, height), true
		}
		return preparedScrollCanvas{}, false
	case engine.ViewPerformanceCanvas:
		return preparePerformanceCanvas(view, state, theme, width, height), true
	case engine.ViewTopologyGraph:
		return prepareTopologyGraph(view, state, theme, width, height), true
	case engine.ViewLogAnomaly:
		return prepareLogAnomaly(view, state, theme, width, height), true
	case engine.ViewDiffConfirmation:
		return prepareDiffConfirmation(view, state, theme, width, height), true
	default:
		return preparedScrollCanvas{}, false
	}
}

func renderDetailYAML(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	return slicePreparedCanvas(prepareDetailYAML(view, state, theme, width, height), state.ScrollOffset, theme, width, height)
}

func prepareDetailYAML(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) preparedScrollCanvas {
	headerLines := renderViewHeader(view, state.Framed, theme, width)
	body := make([]SelectableLine, 0, len(view.Rows)+32)

	if len(view.Rows) > 0 {
		body = append(body, SelectableLine{
			Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Summary:"),
			WrapJoin: WrapJoinNewline,
		})
		for _, row := range view.Rows {
			field := ""
			value := ""
			if len(row.Cells) > 0 {
				field = SanitizeInline(row.Cells[0])
			}
			if len(row.Cells) > 1 {
				value = SanitizeInline(strings.Join(row.Cells[1:], " "))
			}
			body = append(body, wrapOrSplitLinesWithMeta(fmt.Sprintf("  %-14s %s", field+":", value), width, state.NoWrap)...)
		}
		body = append(body, SelectableLine{Styled: "", WrapJoin: WrapJoinNewline})
	}

	if narr := strings.TrimRight(SanitizeMultiline(view.Narrative), "\n"); narr != "" {
		body = append(body, SelectableLine{
			Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Projected Manifest:"),
			WrapJoin: WrapJoinNewline,
		})
		body = append(body, wrapOrSplitLinesWithMeta(narr, width, state.NoWrap)...)
	}

	return prepareWithCanvasSearch(headerLines, body, state, theme, width, height, false, 0, 0)
}

func renderPerformanceCanvas(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	return slicePreparedCanvas(preparePerformanceCanvas(view, state, theme, width, height), state.ScrollOffset, theme, width, height)
}

func preparePerformanceCanvas(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) preparedScrollCanvas {
	headerLines := renderViewHeader(view, state.Framed, theme, width)
	p := view.Performance
	if p == nil {
		body := []SelectableLine{{
			Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render("Performance report unavailable (nil data)."),
			WrapJoin: WrapJoinNewline,
		}}
		return makePreparedScrollCanvas(headerLines, body, height, false, 0, 0)
	}

	pal := theme.Palette()
	body := make([]SelectableLine, 0, 28+len(p.LogSamples))
	if len(p.DegradedSources) > 0 {
		body = append(body, renderDegradedBanner(p.DegradedSources, theme, width, state.NoWrap)...)
	}

	cfsColor := thresholdHighColor(p.CFSThrottlePct, 25, 50, theme)
	cfsLine := fmt.Sprintf("%s %.1f%%", renderColoredBar(p.CFSThrottlePct, 12, cfsColor, theme), p.CFSThrottlePct)
	if p.CFSDataUnavailable {
		cfsColor = pal.MutedFg
		cfsLine = lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render("n/a")
	}
	memColor := thresholdHighColor(p.MemoryHeadroomPct, 75, 90, theme)
	memLine := fmt.Sprintf("%s %.1f%%", renderColoredBar(p.MemoryHeadroomPct, 12, memColor, theme), p.MemoryHeadroomPct)
	if p.MemoryHeadroomUnavailable {
		memColor = pal.MutedFg
		if p.OOMCount24h > 0 {
			memColor = theme.StatusError
		}
		memLine = lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render("n/a")
	}
	hpaColor := thresholdHighColor(p.HPASaturationPct, 80, 95, theme)

	exitLine := "Exit Codes: none"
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
		exitLine = "Exit Codes: " + strings.Join(parts, "  ")
	}

	hpaLine := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render("No HPA")
	if p.HPAMaxReplicas > 0 {
		hpaLine = fmt.Sprintf("%d/%d %s %.1f%%",
			p.HPACurrentReplicas, p.HPAMaxReplicas, renderColoredBar(p.HPASaturationPct, 10, hpaColor, theme), p.HPASaturationPct)
	}
	pdbLine := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render("No PDB")
	if p.HasPDB {
		pdbColor := theme.StatusAdd
		if p.PDBDisruptionsAllowed <= 0 {
			pdbColor = theme.StatusError
		}
		pdbLine = lipgloss.NewStyle().Foreground(lipgloss.Color(pdbColor)).Render(
			fmt.Sprintf("PDB: disruptions allowed: %d", p.PDBDisruptionsAllowed),
		)
	}

	oomColor := theme.Fg
	if p.OOMCount24h > 0 {
		oomColor = theme.StatusError
	}
	errRateColor := theme.StatusAdd
	if p.LogErrorRatePerMin >= 10 {
		errRateColor = theme.StatusError
	} else if p.LogErrorRatePerMin > 0 {
		errRateColor = theme.StatusHighlight
	}

	cfsBody := []string{
		cfsLine,
		fmt.Sprintf("RestartVel: %.1f/hr", p.RestartVelocityPerHr),
		exitLine,
	}
	memBody := []string{
		memLine,
		lipgloss.NewStyle().Foreground(lipgloss.Color(oomColor)).Bold(p.OOMCount24h > 0).Render(
			fmt.Sprintf("OOMKills (24h): %d", p.OOMCount24h),
		),
		fmt.Sprintf("Endpoints: %d/%d ready", p.ReadyEndpoints, p.TotalEndpoints),
	}
	hpaBody := []string{
		hpaLine,
		pdbLine,
		fmt.Sprintf("Ingress healthy: %t", p.IngressBackendsHealthy),
	}
	logBody := []string{
		lipgloss.NewStyle().Foreground(lipgloss.Color(errRateColor)).Bold(p.LogErrorRatePerMin > 0).Render(
			fmt.Sprintf("Error Rate: %.1f/min", p.LogErrorRatePerMin),
		),
		fmt.Sprintf("p50=%.1fms p95=%.1fms", p.LatencyP50Ms, p.LatencyP95Ms),
		fmt.Sprintf("p99=%.1fms probes=%d/%d", p.LatencyP99Ms, p.ReadinessFailures, p.LivenessFailures),
	}

	if width >= 68 {
		const cardGap = 2
		leftCardW := (width - cardGap) / 2
		rightCardW := width - cardGap - leftCardW
		body = append(body, canvasNewlineSelectableLines(joinCardsSideBySide(
			renderBoxCard("CFS THROTTLING", cfsBody, cfsColor, theme, leftCardW),
			renderBoxCard("MEM HEADROOM / OOM", memBody, memColor, theme, rightCardW),
		))...)
		body = append(body, canvasNewlineSelectableLines(joinCardsSideBySide(
			renderBoxCard("HPA & PDB", hpaBody, theme.BorderFocus, theme, leftCardW),
			renderBoxCard("LOG 5XX & P95", logBody, errRateColor, theme, rightCardW),
		))...)
	} else {
		cardW := max(width, 10)
		body = append(body, canvasNewlineSelectableLines(renderBoxCard("CFS THROTTLING", cfsBody, cfsColor, theme, cardW))...)
		body = append(body, canvasNewlineSelectableLines(renderBoxCard("MEM HEADROOM / OOM", memBody, memColor, theme, cardW))...)
		body = append(body, canvasNewlineSelectableLines(renderBoxCard("HPA & PDB", hpaBody, theme.BorderFocus, theme, cardW))...)
		body = append(body, canvasNewlineSelectableLines(renderBoxCard("LOG 5XX & P95", logBody, errRateColor, theme, cardW))...)
	}

	if p.NetworkSignals != nil {
		body = append(body, canvasNewlineSelectableLines(renderPerformanceDPv2Card(p.NetworkSignals, theme, width))...)
	}
	if hasPerformanceAccelSignals(p) {
		body = append(body, canvasNewlineSelectableLines(renderPerformanceAccelCard(p.AcceleratorSignals, p.AILogSignals, theme, width))...)
	}

	if summary := strings.TrimSpace(SanitizeMultiline(p.Summary)); summary != "" {
		body = append(body,
			SelectableLine{Styled: "", WrapJoin: WrapJoinNewline},
			SelectableLine{Styled: lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Summary:"), WrapJoin: WrapJoinNewline},
		)
		for _, line := range strings.Split(summary, "\n") {
			body = append(body, wrapOrSplitLinesWithMeta("  "+line, width, state.NoWrap)...)
		}
	}
	if len(p.LogSamples) > 0 {
		body = append(body,
			SelectableLine{Styled: "", WrapJoin: WrapJoinNewline},
			SelectableLine{Styled: lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Log Samples:"), WrapJoin: WrapJoinNewline},
		)
		for _, sample := range p.LogSamples {
			body = append(body, wrapOrSplitLinesWithMeta("  "+SanitizeInline(sample), width, state.NoWrap)...)
		}
	}

	return prepareWithCanvasSearch(headerLines, body, state, theme, width, height, false, 0, 0)
}

func thresholdHighColor(val, warnAt, critAt float64, theme Theme) string {
	switch {
	case val >= critAt:
		return theme.StatusError
	case val >= warnAt:
		return theme.StatusHighlight
	default:
		return theme.StatusAdd
	}
}

func renderTopologyGraph(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	return slicePreparedCanvas(prepareTopologyGraph(view, state, theme, width, height), state.ScrollOffset, theme, width, height)
}

func prepareTopologyGraph(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) preparedScrollCanvas {
	headerLines := renderViewHeader(view, state.Framed, theme, width)
	g := view.Graph
	if g == nil {
		body := make([]SelectableLine, 0, 8)
		if view.Cockpit != nil && len(view.Cockpit.DegradedSources) > 0 {
			body = append(body, renderDegradedBanner(view.Cockpit.DegradedSources, theme, width, state.NoWrap)...)
		}
		body = append(body, canvasNewlineSelectableLines(renderCockpitStrip(view.Cockpit, theme, width, max(height-len(headerLines)-3, 1)))...)
		body = append(body, SelectableLine{
			Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render("Topology graph unavailable (nil data)."),
			WrapJoin: WrapJoinNewline,
		})
		return makePreparedScrollCanvas(headerLines, body, height, false, 0, 0)
	}

	if view.Cockpit != nil {
		return prepareLiveCockpitGraph(view, g, headerLines, state, theme, width, height)
	}

	pal := theme.Palette()
	body := make([]string, 0, 16+len(g.Nodes)+len(g.Edges)+len(g.PDBBlockers))
	rootFQN := nonEmpty(SanitizeInline(g.Root.FQN()), "unknown")
	body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render(
		fmt.Sprintf("Direction: %s | Root: %s | Nodes: %d | Edges: %d | Affected: %d | PDB Blockers: %d",
			nonEmpty(SanitizeInline(g.Direction), "top-down"),
			rootFQN,
			len(g.Nodes), len(g.Edges), len(g.Affected), len(g.PDBBlockers)),
	))

	if len(g.PDBBlockers) > 0 {
		body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render("PDB Blockers:"))
		for _, b := range g.PDBBlockers {
			body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render("  ! [PDB BLOCKER] "+SanitizeInline(b.FQN())))
		}
	}

	body = append(body, "")
	body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("● "+rootFQN))

	totalItems := len(g.Nodes) + len(g.Edges) + len(g.Affected)
	seen := 0
	branchFor := func(isLast bool) string {
		if isLast {
			return "└── "
		}
		return "├── "
	}

	for _, n := range g.Nodes {
		seen++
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
		text := fmt.Sprintf("%s  %s", SanitizeInline(n.ID), SanitizeInline(n.Ref.FQN()))
		if len(badges) > 0 {
			text += " " + strings.Join(badges, " ")
		}
		conn := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Render(branchFor(seen == totalItems))
		textStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
		if n.Missing || n.ZeroEndpoints {
			textStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true)
		}
		body = append(body, conn+textStyle.Render(text))
	}

	for _, e := range g.Edges {
		seen++
		conn := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Render(branchFor(seen == totalItems))
		edgeText := fmt.Sprintf("%s ──[%s]──▶ %s", SanitizeInline(e.From), SanitizeInline(e.Relation), SanitizeInline(e.To))
		if e.Broken {
			body = append(body, conn+lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render(edgeText+" [BROKEN]"))
		} else {
			body = append(body, conn+edgeText)
		}
	}

	if len(g.Affected) > 0 {
		body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Affected Resources:"))
		for _, ref := range g.Affected {
			seen++
			conn := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Render(branchFor(seen == totalItems))
			body = append(body, conn+SanitizeInline(ref.FQN()))
		}
	}

	return prepareWithCanvasSearch(headerLines, canvasNewlineSelectableLines(body), state, theme, width, height, false, 0, 0)
}

func prepareLiveCockpitGraph(view *engine.ViewSpec, g *engine.BlastRadiusView, headerLines []SelectableLine, state CanvasState, theme Theme, width, height int) preparedScrollCanvas {
	pal := theme.Palette()
	body := make([]SelectableLine, 0, 32+len(g.Nodes)+len(g.Edges)+len(view.Rows))
	availCockpitH := max(height-len(headerLines)-8, 1)
	if strip := renderCockpitStrip(view.Cockpit, theme, width, availCockpitH); len(strip) > 0 {
		body = append(body, canvasNewlineSelectableLines(strip)...)
	}
	if view.Cockpit != nil && len(view.Cockpit.DegradedSources) > 0 {
		body = append(body, renderDegradedBanner(view.Cockpit.DegradedSources, theme, width, state.NoWrap)...)
	}

	rootFQN := nonEmpty(SanitizeInline(g.Root.FQN()), "unknown")
	selLabel := rootFQN
	selStatus := ""
	if len(g.Nodes) > 0 {
		idx := clampIndex(state.Cursor, len(g.Nodes))
		n := g.Nodes[idx]
		selLabel = nonEmpty(SanitizeInline(n.Ref.FQN()), SanitizeInline(n.ID))
		switch {
		case n.Missing:
			selStatus = " [MISSING]"
		case n.ZeroEndpoints:
			selStatus = " [0 ENDPOINTS]"
		case strings.TrimSpace(n.Status) != "":
			selStatus = " (" + SanitizeInline(n.Status) + ")"
		}
	}
	expandHint := "e:expand"
	if state.GraphExpanded {
		expandHint = "e:collapse"
	}
	edgeHint := "E:all-edges"
	if state.GraphShowAllEdges {
		edgeHint = "E:sel-edges"
	}
	selLine := fmt.Sprintf("Selected: %s%s  [%s · %s · j/k:node · d:desc · y:yaml · I:diag · t:dir · p:live]", selLabel, selStatus, expandHint, edgeHint)
	selEntry := SelectableLine{
		Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render(fitPlainCell(selLine, width)),
		WrapJoin: WrapJoinNewline,
	}
	if height >= 6 {
		headerLines = append(headerLines, selEntry)
	} else {
		body = append(body, selEntry)
	}

	var (
		hasSelRow bool
		selRowTop int
		selRowBot int
	)
	if width >= 52 && len(g.Nodes) > 0 {
		availDiagramH := max(height-len(headerLines)-len(body)-2, 0)
		diagLines, relTop, relBot, relHasSel := renderLayeredGraphDiagramWithOptions(g, state.Cursor, theme, width, graphDiagramOptions{
			AvailHeight:  availDiagramH,
			Expanded:     state.GraphExpanded,
			ShowAllEdges: state.GraphShowAllEdges,
		})
		if relHasSel {
			hasSelRow = true
			selRowTop = len(body) + relTop
			selRowBot = len(body) + relBot
		}
		body = append(body, canvasNewlineSelectableLines(diagLines)...)
	} else {
		var treeLines []string
		treeLines = append(treeLines, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("● "+rootFQN))
		selIdx := clampIndex(state.Cursor, len(g.Nodes))
		for i, n := range g.Nodes {
			branch := "├── "
			if i == len(g.Nodes)-1 && len(g.Edges) == 0 {
				branch = "└── "
			}
			prefix := " "
			if i == selIdx {
				prefix = "▸"
				hasSelRow = true
				selRowTop = len(body) + len(treeLines)
				selRowBot = selRowTop
			}
			label := fmt.Sprintf("%s %s (%s)", prefix, nonEmpty(SanitizeInline(n.Ref.FQN()), SanitizeInline(n.ID)), SanitizeInline(n.Status))
			st := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
			if n.Missing || n.ZeroEndpoints {
				st = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true)
			} else if i == selIdx {
				st = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true)
			}
			treeLines = append(treeLines, lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Render(branch)+st.Render(label))
		}
		treeLines = append(treeLines, renderWireFlowLines(g, selIdx, theme, graphDiagramOptions{
			Expanded:     state.GraphExpanded,
			ShowAllEdges: state.GraphShowAllEdges,
		}, 0)...)
		body = append(body, canvasNewlineSelectableLines(treeLines)...)
	}

	if len(view.Rows) > 0 {
		findingLines := make([]string, 0, 2+len(view.Rows))
		findingLines = append(findingLines, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true).Render("Prioritized Findings:"))
		for _, r := range view.Rows {
			badge := lipgloss.NewStyle().Foreground(lipgloss.Color(cockpitSeverityColor(r.Severity, theme))).Bold(true).Render(
				fmt.Sprintf("[%s]", strings.ToUpper(nonEmpty(string(r.Severity), "info"))),
			)
			findingLines = append(findingLines, "  "+badge+" "+SanitizeInline(strings.Join(r.Cells, " | ")))
		}
		body = append(body, canvasNewlineSelectableLines(findingLines)...)
	}

	return prepareWithCanvasSearch(headerLines, body, state, theme, width, height, hasSelRow, selRowTop, selRowBot)
}

type graphTierGroup struct {
	label string
	nodes []int
}

type graphDiagramOptions struct {
	AvailHeight  int
	Expanded     bool
	ShowAllEdges bool
}

func compactTierCap(availHeight int, expanded bool, nodeCount int) int {
	if expanded {
		return nodeCount
	}
	if availHeight <= 0 {
		return min(nodeCount, 3)
	}
	usableH := max(availHeight-6, 10)
	tierCap := min(max((usableH-2)/3, 3), 12)
	return min(nodeCount, tierCap)
}

func isUnhealthyGraphNode(n engine.GraphNode) bool {
	return n.Missing || n.ZeroEndpoints || containsAnyFold(n.Status, "deny", "block", "fail", "crash", "error", "0/", "unready", "notready", "zero-pods", "degraded", "incomplete", "unhealthy", "preempt")
}

func selectTierWindow(tierNodes []int, g *engine.BlastRadiusView, selIdx, capLimit int) (visible []int, hiddenBefore, hiddenAfter int) {
	if len(tierNodes) <= capLimit || capLimit <= 0 {
		return tierNodes, 0, 0
	}
	picked := make([]bool, len(tierNodes))
	count := 0
	selPos := -1
	for p, idx := range tierNodes {
		if idx == selIdx {
			selPos = p
			picked[p] = true
			count++
			break
		}
	}
	for p, idx := range tierNodes {
		if count >= capLimit {
			break
		}
		if !picked[p] && isUnhealthyGraphNode(g.Nodes[idx]) {
			picked[p] = true
			count++
		}
	}
	center := selPos
	if center < 0 {
		center = 0
	}
	for dist := 0; count < capLimit && dist < len(tierNodes); dist++ {
		if right := center + dist; right < len(tierNodes) && !picked[right] {
			picked[right] = true
			count++
		}
		if count < capLimit && dist > 0 {
			if left := center - dist; left >= 0 && !picked[left] {
				picked[left] = true
				count++
			}
		}
	}
	visible = make([]int, 0, count)
	for p, idx := range tierNodes {
		if picked[p] {
			visible = append(visible, idx)
			continue
		}
		if selPos >= 0 && p < selPos {
			hiddenBefore++
		} else {
			hiddenAfter++
		}
	}
	return visible, hiddenBefore, hiddenAfter
}

func graphOverflowHint(hiddenBefore, hiddenAfter int) string {
	total := hiddenBefore + hiddenAfter
	if total <= 0 {
		return ""
	}
	if hiddenBefore > 0 {
		return fmt.Sprintf("+%d more · ↑%d/↓%d (e:expand)", total, hiddenBefore, hiddenAfter)
	}
	return fmt.Sprintf("+%d more (e:expand)", total)
}

func edgeIncidentToNode(e engine.GraphEdge, n engine.GraphNode) bool {
	from := strings.ToLower(strings.TrimSpace(e.From))
	to := strings.ToLower(strings.TrimSpace(e.To))
	if from == "" && to == "" {
		return false
	}
	matches := func(cand string) bool {
		c := strings.ToLower(strings.TrimSpace(cand))
		if c == "" {
			return false
		}
		return from == c || to == c
	}
	if matches(n.ID) || matches(n.Ref.FQN()) || matches(n.Ref.Name) {
		return true
	}
	if res := strings.TrimSpace(n.Ref.Resource); res != "" {
		if fqn := strings.TrimSpace(n.Ref.FQN()); fqn != "" {
			if matches(res+"/"+fqn) || matches(shortGraphKind(res)+"/"+fqn) {
				return true
			}
		}
		if name := strings.TrimSpace(n.Ref.Name); name != "" {
			if matches(res+"/"+name) || matches(shortGraphKind(res)+"/"+name) {
				return true
			}
		}
	}
	return false
}

func orderBrokenFirst(edges []engine.GraphEdge) []engine.GraphEdge {
	out := make([]engine.GraphEdge, 0, len(edges))
	for _, e := range edges {
		if e.Broken {
			out = append(out, e)
		}
	}
	for _, e := range edges {
		if !e.Broken {
			out = append(out, e)
		}
	}
	return out
}

func renderWireFlowLines(g *engine.BlastRadiusView, selIdx int, theme Theme, opts graphDiagramOptions, tierCap int) []string {
	if g == nil || len(g.Edges) == 0 {
		return nil
	}
	pal := theme.Palette()
	mutedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
	var lines []string

	if opts.ShowAllEdges {
		lines = append(lines, mutedStyle.Bold(true).Render(fmt.Sprintf("Wire Flow: all %d edges (E:selected)", len(g.Edges))))
		for _, e := range orderBrokenFirst(g.Edges) {
			glyph, wireColor := edgeWireStyle(e, theme)
			edgeStr := fmt.Sprintf("  %s %s [%s] %s", SanitizeInline(e.From), glyph, SanitizeInline(e.Relation), SanitizeInline(e.To))
			lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(wireColor)).Bold(e.Broken).Render(edgeStr))
		}
		return lines
	}

	lines = append(lines, mutedStyle.Bold(true).Render(fmt.Sprintf("Wire Flow: selected (E:all %d)", len(g.Edges))))
	var incident []engine.GraphEdge
	selName := "node"
	if len(g.Nodes) > 0 {
		selNode := g.Nodes[clampIndex(selIdx, len(g.Nodes))]
		selName = nonEmpty(SanitizeInline(selNode.Ref.FQN()), SanitizeInline(selNode.ID))
		for _, e := range g.Edges {
			if edgeIncidentToNode(e, selNode) {
				incident = append(incident, e)
			}
		}
	}
	if len(incident) == 0 {
		lines = append(lines, mutedStyle.Render(fmt.Sprintf("  No direct edges for %s (press E for all %d edges)", selName, len(g.Edges))))
		return lines
	}
	ordered := orderBrokenFirst(incident)
	limit := len(ordered)
	if !opts.Expanded {
		maxCompact := max(tierCap*2, 8)
		if limit > maxCompact {
			limit = maxCompact
		}
	}
	for i := range limit {
		e := ordered[i]
		glyph, wireColor := edgeWireStyle(e, theme)
		edgeStr := fmt.Sprintf("  %s %s [%s] %s", SanitizeInline(e.From), glyph, SanitizeInline(e.Relation), SanitizeInline(e.To))
		lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(wireColor)).Bold(e.Broken).Render(edgeStr))
	}
	if len(ordered) > limit {
		lines = append(lines, mutedStyle.Render(fmt.Sprintf("  +%d more incident edges (e:expand · E:all %d)", len(ordered)-limit, len(g.Edges))))
	}
	return lines
}

func renderLayeredGraphDiagram(g *engine.BlastRadiusView, cursor int, theme Theme, width int) []string {
	lines, _, _, _ := renderLayeredGraphDiagramWithOptions(g, cursor, theme, width, graphDiagramOptions{})
	return lines
}

func renderLayeredGraphDiagramWithOptions(g *engine.BlastRadiusView, cursor int, theme Theme, width int, opts graphDiagramOptions) (lines []string, selRowTop, selRowBot int, hasSel bool) {
	if g == nil || len(g.Nodes) == 0 {
		return nil, 0, 0, false
	}
	selIdx := clampIndex(cursor, len(g.Nodes))
	tierNames := [4]string{"L7 INGRESS / ROUTE", "L4 SERVICE / EP", "NETPOL / POLICY", "WORKLOAD / POD"}
	var tierBuckets [4][]int
	for i, n := range g.Nodes {
		tierBuckets[classifyGraphNodeTier(n)] = append(tierBuckets[classifyGraphNodeTier(n)], i)
	}
	var tiers []graphTierGroup
	for t := range 4 {
		if len(tierBuckets[t]) > 0 {
			tiers = append(tiers, graphTierGroup{label: tierNames[t], nodes: tierBuckets[t]})
		}
	}
	if len(tiers) == 0 {
		return nil, 0, 0, false
	}

	nodeBox := func(idx int, boxW int) []string {
		n := g.Nodes[idx]
		selected := idx == selIdx
		unhealthy := n.Missing || n.ZeroEndpoints
		borderColor := theme.StatusAdd
		switch {
		case unhealthy:
			borderColor = theme.StatusError
		case selected:
			borderColor = theme.BorderFocus
		case containsAnyFold(n.Status, "deny", "block", "fail", "crash", "error", "0/", "unready", "notready", "zero-pods", "degraded", "incomplete", "unhealthy", "preempt"):
			borderColor = theme.StatusHighlight
		}
		marker := "·"
		if selected {
			marker = "▸"
		}
		kind := shortGraphKind(n.Ref.Resource)
		if isAnetdGraphNode(n) {
			kind = "anetd"
		}
		tag := ""
		switch {
		case n.Missing:
			tag = " [MISS]"
		case n.ZeroEndpoints:
			tag = " [0-EP]"
		case strings.TrimSpace(n.Status) != "":
			st := SanitizeInline(n.Status)
			if len(st) > 10 {
				st = st[:10]
			}
			tag = " [" + st + "]"
		}
		title := fmt.Sprintf("%s %s%s", marker, kind, tag)
		name := SanitizeInline(n.Ref.Name)
		if name == "" {
			name = SanitizeInline(n.ID)
		} else if ns := SanitizeInline(n.Ref.Namespace); ns != "" && len(ns)+1+len(name) <= max(boxW-4, 8) {
			name = ns + "/" + name
		}
		lineColor := theme.Fg
		if unhealthy {
			lineColor = theme.StatusError
		} else if selected {
			lineColor = theme.BorderFocus
		}
		lineRendered := lipgloss.NewStyle().Foreground(lipgloss.Color(lineColor)).Bold(selected || unhealthy).Render(name)
		return renderBoxCard(title, []string{lineRendered}, borderColor, theme, boxW)
	}

	pal := theme.Palette()
	maxTierCap := 0

	if width >= 88 && len(tiers) >= 2 {
		const wireW = 6
		colCount := len(tiers)
		colW := max((width-(colCount-1)*wireW)/colCount, 16)
		cols := make([][]string, colCount)
		maxH := 0
		for ci, tier := range tiers {
			colLines := []string{
				lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Bold(true).Render(fitPlainCell(tier.label, colW)),
			}
			capLimit := compactTierCap(opts.AvailHeight, opts.Expanded, len(tier.nodes))
			if capLimit > maxTierCap {
				maxTierCap = capLimit
			}
			visible, hiddenBefore, hiddenAfter := selectTierWindow(tier.nodes, g, selIdx, capLimit)
			for _, nodeIdx := range visible {
				box := nodeBox(nodeIdx, colW)
				if nodeIdx == selIdx {
					hasSel = true
					selRowTop = len(colLines)
					selRowBot = len(colLines) + len(box) - 1
				}
				colLines = append(colLines, box...)
			}
			if hint := graphOverflowHint(hiddenBefore, hiddenAfter); hint != "" {
				colLines = append(colLines, lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render(
					fitPlainCell(hint, colW),
				))
			}
			cols[ci] = colLines
			if len(colLines) > maxH {
				maxH = len(colLines)
			}
		}

		gapWires := make([]string, max(colCount-1, 0))
		for ci := range colCount - 1 {
			gapWires[ci] = renderedGapWire(g, tiers, ci, theme)
		}
		blankGap := strings.Repeat(" ", wireW)

		for r := range maxH {
			var row strings.Builder
			for ci := range colCount {
				cell := ""
				if r < len(cols[ci]) {
					cell = cols[ci][r]
				}
				row.WriteString(fitANSICell(cell, colW))
				if ci < colCount-1 {
					if r == 2 {
						row.WriteString(gapWires[ci])
					} else {
						row.WriteString(blankGap)
					}
				}
			}
			lines = append(lines, row.String())
		}
	} else {
		boxW := min(max(width-4, 24), 60)
		for ti, tier := range tiers {
			lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Bold(true).Render("▸ "+tier.label))
			capLimit := compactTierCap(opts.AvailHeight, opts.Expanded, len(tier.nodes))
			if capLimit > maxTierCap {
				maxTierCap = capLimit
			}
			visible, hiddenBefore, hiddenAfter := selectTierWindow(tier.nodes, g, selIdx, capLimit)
			for _, nodeIdx := range visible {
				box := nodeBox(nodeIdx, boxW)
				if nodeIdx == selIdx {
					hasSel = true
					selRowTop = len(lines)
					selRowBot = len(lines) + len(box) - 1
				}
				lines = append(lines, box...)
			}
			if hint := graphOverflowHint(hiddenBefore, hiddenAfter); hint != "" {
				lines = append(lines, lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render("  "+fitPlainCell(hint, max(boxW-2, 8))))
			}
			if ti < len(tiers)-1 {
				wire := renderedTierConnector(g, tiers[ti].nodes, tiers[ti+1].nodes, theme)
				lines = append(lines, "  "+wire)
			}
		}
	}

	lines = append(lines, renderWireFlowLines(g, selIdx, theme, opts, maxTierCap)...)
	return lines, selRowTop, selRowBot, hasSel
}

func isAnetdGraphNode(n engine.GraphNode) bool {
	res := strings.ToLower(strings.TrimSpace(n.Ref.Resource))
	id := strings.ToLower(strings.TrimSpace(n.ID))
	name := strings.ToLower(strings.TrimSpace(n.Ref.Name))
	if res == "pods" && strings.EqualFold(strings.TrimSpace(n.Ref.Namespace), "kube-system") &&
		(name == "anetd" || strings.HasPrefix(name, "anetd-")) {
		return true
	}
	return strings.HasPrefix(id, "pods/kube-system/anetd")
}

func classifyGraphNodeTier(n engine.GraphNode) int {
	res := strings.ToLower(strings.TrimSpace(n.Ref.Resource))
	id := strings.ToLower(strings.TrimSpace(n.ID))
	switch {
	case res == "ingresses" || res == "httproutes" || res == "gateways" || res == "grpcroutes" || res == "inferencemodels" ||
		strings.HasPrefix(id, "ing/") || strings.HasPrefix(id, "route/") || strings.HasPrefix(id, "gw/") ||
		strings.HasPrefix(id, "inferencemodels/") || strings.HasPrefix(id, "infmodel/"):
		return 0
	case res == "services" || res == "endpoints" || res == "endpointslices" || res == "inferencepools" ||
		strings.HasPrefix(id, "svc/") || strings.HasPrefix(id, "ep/") ||
		strings.HasPrefix(id, "inferencepools/") || strings.HasPrefix(id, "infpool/"):
		return 1
	case res == "networkpolicies" || res == "fqdnnetworkpolicies" || res == "poddisruptionbudgets" ||
		res == "clusterqueues" || res == "localqueues" || res == "workloads" || res == "provisioningrequests" ||
		res == "resourceclaims" || res == "resourceslices" || res == "deviceclasses" ||
		isAnetdGraphNode(n) ||
		strings.HasPrefix(id, "netpol/") || strings.HasPrefix(id, "fqdnnetworkpolicies/") ||
		strings.HasPrefix(id, "fqdnnp/") || strings.HasPrefix(id, "pdb/") ||
		strings.HasPrefix(id, "clusterqueues/") || strings.HasPrefix(id, "localqueues/") ||
		strings.HasPrefix(id, "workloads/") || strings.HasPrefix(id, "provisioningrequests/") ||
		strings.HasPrefix(id, "resourceclaims/") || strings.HasPrefix(id, "resourceslices/") ||
		strings.HasPrefix(id, "deviceclasses/"):
		return 2
	case res == "fqdns" || strings.HasPrefix(id, "fqdns/"):
		return 3
	default:
		return 3
	}
}

func shortGraphKind(resource string) string {
	switch strings.ToLower(strings.TrimSpace(resource)) {
	case "ingresses":
		return "ingress"
	case "gateways":
		return "gateway"
	case "gatewayclasses":
		return "gc"
	case "httproutes":
		return "httproute"
	case "grpcroutes":
		return "grpcroute"
	case "referencegrants":
		return "refgrant"
	case "services":
		return "svc"
	case "networkpolicies":
		return "netpol"
	case "fqdnnetworkpolicies":
		return "fqdnnp"
	case "networkloggings":
		return "netlog"
	case "servicenetworkendpointgroups":
		return "sneg"
	case "fqdns":
		return "fqdn"
	case "poddisruptionbudgets":
		return "pdb"
	case "deployments":
		return "deploy"
	case "statefulsets":
		return "sts"
	case "daemonsets":
		return "ds"
	case "replicasets":
		return "rs"
	case "jobs":
		return "job"
	case "cronjobs":
		return "cj"
	case "jobsets", "jobset":
		return "jobset"
	case "leaderworkersets", "leaderworkerset", "lws":
		return "lws"
	case "tpuslices", "tpuslice", "tpupartitions", "tpupartition", "tpu":
		return "tpu"
	case "resourceclaims", "resourceclaim", "rclaim":
		return "rclaim"
	case "resourceslices", "resourceslice", "rslice":
		return "rslice"
	case "deviceclasses", "deviceclass", "dclass":
		return "dclass"
	case "clusterqueues", "clusterqueue", "cq":
		return "cq"
	case "localqueues", "localqueue", "lq":
		return "lq"
	case "workloads", "workload", "wl":
		return "wl"
	case "provisioningrequests", "provisioningrequest", "provreq":
		return "provreq"
	case "inferencepools", "inferencepool", "infpool":
		return "infpool"
	case "inferencemodels", "inferencemodel", "infmodel":
		return "infmodel"
	case "helmreleases":
		return "helm"
	case "secrets":
		return "sec"
	case "configmaps":
		return "cm"
	case "persistentvolumeclaims":
		return "pvc"
	case "persistentvolumes":
		return "pv"
	case "endpointslices":
		return "eps"
	case "pods":
		return "pod"
	case "nodes", "":
		return "node"
	default:
		return SanitizeInline(resource)
	}
}

func renderDegradedBanner(sources []string, theme Theme, width int, noWrap bool) []SelectableLine {
	cleaned := make([]string, 0, len(sources))
	for _, src := range sources {
		if s := strings.TrimSpace(SanitizeInline(src)); s != "" {
			cleaned = append(cleaned, s)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	msg := "! DEGRADED SOURCES: " + strings.Join(cleaned, ", ")
	if noWrap {
		return []SelectableLine{{
			Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render(fitPlainCell(msg, width)),
			WrapJoin: WrapJoinNewline,
		}}
	}
	return wrapAndStyleLinesWithMeta(msg, width, false, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true))
}

func renderPerformanceDPv2Card(sig *engine.NetworkSignals, theme Theme, width int) []string {
	if sig == nil {
		return nil
	}
	if !sig.Available {
		reason := SanitizeInline(nonEmpty(sig.DegradedReason, "DPv2 metrics disabled or RBAC denied"))
		body := append([]string{
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true).Render("Status: unavailable"),
		}, wrapTextPreserveIndent(reason, max(width-4, 8))...)
		return renderBoxCard("DPv2 / eBPF SIGNALS", body, theme.StatusHighlight, theme, max(width, 10))
	}

	topDrop := "none"
	if len(sig.TopDropReasons) > 0 && strings.TrimSpace(sig.TopDropReasons[0].Reason) != "" {
		topDrop = SanitizeInline(sig.TopDropReasons[0].Reason)
	}
	dnsText := "DNS: n/a (L7 off)"
	if sig.DNSAvailable {
		dnsText = fmt.Sprintf("DNS err: %.2f/s", sig.DNSErrorRatePerS)
	}
	httpText := "HTTP: n/a (L7 off)"
	if sig.HTTPL7Available {
		httpText = fmt.Sprintf("HTTP 5xx: %.2f/s p95=%.0fms", sig.HTTP5xxRatePerS, sig.HTTPP95Ms)
	}

	border := theme.StatusAdd
	switch {
	case sig.DropRatePerS > 0 || sig.ConntrackUsagePct >= 90 || (sig.TotalAnetdPods > 0 && sig.HealthyAnetdPods < sig.TotalAnetdPods):
		border = theme.StatusError
	case sig.TCPRSTRatePerS >= 5 || sig.ConntrackUsagePct >= 75 || (sig.DNSAvailable && sig.DNSErrorRatePerS > 0) || (sig.HTTPL7Available && sig.HTTP5xxRatePerS > 0):
		border = theme.StatusHighlight
	}

	rawLines := []string{
		fmt.Sprintf("Drops: %.2f/s (%s) | TCP RST: %.2f/s", sig.DropRatePerS, topDrop, sig.TCPRSTRatePerS),
		fmt.Sprintf("Flows E/I: %.1f/%.1f/s | CT: %.1f%% | anetd: %d/%d", sig.EgressFlowsPerS, sig.IngressFlowsPerS, sig.ConntrackUsagePct, sig.HealthyAnetdPods, sig.TotalAnetdPods),
		dnsText + " | " + httpText,
	}
	body := make([]string, 0, len(rawLines))
	wrapW := max(width-4, 8)
	for _, l := range rawLines {
		body = append(body, wrapTextPreserveIndent(l, wrapW)...)
	}
	return renderBoxCard("DPv2 / eBPF SIGNALS", body, border, theme, max(width, 10))
}

func hasPerformanceAccelSignals(p *engine.AppPerformanceReport) bool {
	if p == nil {
		return false
	}
	if p.AcceleratorSignals != nil && p.AcceleratorSignals.Detected {
		return true
	}
	if len(p.AILogSignals) > 0 {
		return true
	}
	return p.AcceleratorSignals != nil && len(p.AcceleratorSignals.AILogSignals) > 0
}

func renderPerformanceAccelCard(sig *engine.AcceleratorSignals, aiLogs []engine.AILogSignal, theme Theme, width int) []string {
	rawLines, sev := buildPerformanceAccelLines(sig, aiLogs)
	if len(rawLines) == 0 {
		return nil
	}
	border := theme.StatusAdd
	switch sev {
	case engine.SeverityCritical:
		border = theme.StatusError
	case engine.SeverityWarning:
		border = theme.StatusHighlight
	}
	body := make([]string, 0, len(rawLines))
	wrapW := max(width-4, 8)
	for _, l := range rawLines {
		body = append(body, wrapTextPreserveIndent(l, wrapW)...)
	}
	return renderBoxCard("AI ACCELERATOR SIGNALS", body, border, theme, max(width, 10))
}

func buildPerformanceAccelLines(sig *engine.AcceleratorSignals, aiLogs []engine.AILogSignal) ([]string, engine.Severity) {
	var (
		lines  []string
		maxSev engine.Severity
	)
	escalate := func(next engine.Severity) {
		if next == engine.SeverityCritical {
			maxSev = engine.SeverityCritical
		} else if next == engine.SeverityWarning && maxSev != engine.SeverityCritical {
			maxSev = engine.SeverityWarning
		}
	}

	if sig != nil && sig.Detected {
		sum := sig.Summary
		allocStr := formatPerfAccelAlloc(sum)
		utilStr := "n/a (Tier-C/GMP)"
		if sum.UtilizationAvailable {
			utilStr = fmt.Sprintf("%.0f%% compute / %.0f%% HBM", sum.AvgComputeUtilPct, sum.AvgMemoryUtilPct)
		} else {
			escalate(engine.SeverityWarning)
		}
		lines = append(lines, fmt.Sprintf("Alloc: %s | Util: %s", allocStr, utilStr))

		if len(sig.TPUSlices) > 0 {
			limit := min(len(sig.TPUSlices), 2)
			sliceParts := make([]string, 0, limit)
			for i := range limit {
				s := sig.TPUSlices[i]
				hosts := fmt.Sprintf("%d/?", s.ReadyHosts)
				if s.ExpectedHosts > 0 {
					hosts = fmt.Sprintf("%d/%d", s.ReadyHosts, s.ExpectedHosts)
				}
				st := nonEmpty(SanitizeInline(s.Status), "UNKNOWN")
				if !strings.EqualFold(st, "HEALTHY") {
					escalate(engine.SeverityCritical)
				}
				var meta []string
				if topo := strings.TrimSpace(SanitizeInline(s.Topology)); topo != "" {
					meta = append(meta, topo)
				}
				meta = append(meta, hosts, st)
				if s.DutyCycleAvailable {
					meta = append(meta, fmt.Sprintf("duty=%.0f%% hbm=%.0f%%", s.AvgDutyCyclePct, s.AvgHBMUtilPct))
				} else {
					meta = append(meta, "duty/hbm=n/a")
				}
				if len(s.DynamicPartitions) > 0 {
					pParts := make([]string, 0, len(s.DynamicPartitions))
					for _, dp := range s.DynamicPartitions {
						pState := nonEmpty(SanitizeInline(dp.State), "UNKNOWN")
						if strings.EqualFold(pState, "DEGRADED") {
							escalate(engine.SeverityCritical)
						}
						pParts = append(pParts, SanitizeInline(dp.Shape)+":"+pState)
					}
					meta = append(meta, "part "+strings.Join(pParts, ","))
				}
				sliceParts = append(sliceParts, fmt.Sprintf("%s (%s)", nonEmpty(SanitizeInline(s.Slice), "tpu"), strings.Join(meta, " ")))
			}
			line := "TPU Slices: " + strings.Join(sliceParts, "; ")
			if len(sig.TPUSlices) > limit {
				line += fmt.Sprintf(" (+%d more)", len(sig.TPUSlices)-limit)
			}
			lines = append(lines, line)
		}

		faults, faultSev := formatPerfAccelFaults(sig)
		escalate(faultSev)
		lines = append(lines, "Faults: "+faults)

		if len(sig.Inference) > 0 {
			limit := min(len(sig.Inference), 2)
			for i := range limit {
				inf := sig.Inference[i]
				rt := nonEmpty(SanitizeInline(inf.Runtime), "llm")
				if !inf.Available {
					lines = append(lines, fmt.Sprintf("Serving (%s): n/a", rt))
					continue
				}
				if inf.KVCacheUsagePct >= 90 || inf.PreemptionsTotal > 0 {
					escalate(engine.SeverityCritical)
				} else if inf.KVCacheUsagePct >= 80 || inf.RequestsWaiting > 0 {
					escalate(engine.SeverityWarning)
				}
				m := []string{fmt.Sprintf("KV=%.1f%%", inf.KVCacheUsagePct)}
				if inf.RequestsRunning > 0 || inf.RequestsWaiting > 0 {
					m = append(m, fmt.Sprintf("run=%d wait=%d", inf.RequestsRunning, inf.RequestsWaiting))
				}
				if inf.PreemptionsTotal > 0 {
					m = append(m, fmt.Sprintf("preempt=%d", inf.PreemptionsTotal))
				}
				if inf.TTFTP95Ms > 0 {
					m = append(m, fmt.Sprintf("TTFT p95=%.0fms", inf.TTFTP95Ms))
				}
				if inf.TPOTP95Ms > 0 {
					m = append(m, fmt.Sprintf("TPOT p95=%.0fms", inf.TPOTP95Ms))
				} else if inf.ITLP95Ms > 0 {
					m = append(m, fmt.Sprintf("ITL p95=%.0fms", inf.ITLP95Ms))
				}
				lines = append(lines, fmt.Sprintf("Serving (%s): %s", rt, strings.Join(m, " ")))
			}
		}
	}

	mergedLogs := mergeAILogSignals(aiLogs, sig)
	if len(mergedLogs) > 0 {
		limit := min(len(mergedLogs), 4)
		logParts := make([]string, 0, limit)
		for i := range limit {
			ls := mergedLogs[i]
			if ls.Severity == engine.SeverityCritical {
				escalate(engine.SeverityCritical)
			} else {
				escalate(engine.SeverityWarning)
			}
			cat := nonEmpty(SanitizeInline(ls.Category), "ai_fault")
			cnt := max(ls.Count, 1)
			if ls.ExitCode != 0 {
				logParts = append(logParts, fmt.Sprintf("%s (x%d, exit=%d)", cat, cnt, ls.ExitCode))
			} else {
				logParts = append(logParts, fmt.Sprintf("%s (x%d)", cat, cnt))
			}
		}
		line := "AI Logs: " + strings.Join(logParts, ", ")
		if len(mergedLogs) > limit {
			line += fmt.Sprintf(" (+%d more)", len(mergedLogs)-limit)
		}
		lines = append(lines, line)
	}

	if sig != nil && sig.Detected && !sig.Summary.UtilizationAvailable && len(sig.DegradedSources) > 0 {
		if hint := strings.TrimSpace(SanitizeInline(sig.DegradedSources[0])); hint != "" {
			lines = append(lines, "Hint: "+hint)
		}
	}

	return lines, maxSev
}

func formatPerfAccelAlloc(sum engine.AcceleratorFleetSummary) string {
	if len(sum.ByKind) == 0 {
		return fmt.Sprintf("%d/%d req", sum.TotalRequested, sum.TotalAllocatable)
	}
	order := []struct {
		kind  engine.AcceleratorKind
		label string
	}{
		{engine.AccelNVIDIAGPU, "GPU"},
		{engine.AccelNVIDIAMIG, "MIG"},
		{engine.AccelGoogleTPU, "TPU"},
		{engine.AccelAMDGPU, "AMD"},
		{engine.AccelGaudi, "Gaudi"},
	}
	var parts []string
	for _, item := range order {
		t, ok := sum.ByKind[item.kind]
		if !ok || (t.Capacity == 0 && t.Requested == 0) {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s:%d/%d", item.label, t.Requested, t.Allocatable))
	}
	if len(parts) == 0 {
		return fmt.Sprintf("%d/%d req", sum.TotalRequested, sum.TotalAllocatable)
	}
	return strings.Join(parts, " ")
}

func formatPerfAccelFaults(sig *engine.AcceleratorSignals) (string, engine.Severity) {
	if sig == nil {
		return "none", ""
	}
	var (
		parts    []string
		seen     = make(map[string]bool)
		sev      engine.Severity
		hasXID   bool
		hasECC   bool
		hasThrot bool
	)
	add := func(tok string, nextSev engine.Severity) {
		clean := strings.TrimSpace(SanitizeInline(tok))
		if clean == "" || seen[clean] {
			return
		}
		seen[clean] = true
		parts = append(parts, clean)
		if nextSev == engine.SeverityCritical {
			sev = engine.SeverityCritical
		} else if nextSev == engine.SeverityWarning && sev != engine.SeverityCritical {
			sev = engine.SeverityWarning
		}
	}
	for _, d := range sig.Devices {
		if d.XIDError > 0 {
			hasXID = true
			add(fmt.Sprintf("XID:%d", d.XIDError), engine.SeverityCritical)
		}
		if d.ECCDBECount > 0 {
			hasECC = true
			add(fmt.Sprintf("ECC:%d", d.ECCDBECount), engine.SeverityCritical)
		}
		if d.RowRemapFailure {
			add("RowRemap", engine.SeverityCritical)
		}
		if d.NVLinkCRCErrors > 0 {
			add(fmt.Sprintf("NVLinkCRC:%d", d.NVLinkCRCErrors), engine.SeverityCritical)
		}
		for _, r := range d.ThrottleReasons {
			hasThrot = true
			add(r, engine.SeverityCritical)
		}
	}
	sum := sig.Summary
	if !hasXID && sum.ActiveXIDErrors > 0 {
		add(fmt.Sprintf("XID:%d", sum.ActiveXIDErrors), engine.SeverityCritical)
	}
	if !hasECC && sum.ECCDoubleBitErrors > 0 {
		add(fmt.Sprintf("ECC:%d", sum.ECCDoubleBitErrors), engine.SeverityCritical)
	}
	if !hasThrot && sum.ThermalThrottleCount > 0 {
		add(fmt.Sprintf("Throttle:%d", sum.ThermalThrottleCount), engine.SeverityCritical)
	}
	if sum.UnhealthyCapacity > 0 {
		add(fmt.Sprintf("Unhealthy:%d", sum.UnhealthyCapacity), engine.SeverityCritical)
	}
	if sum.GangLockWastedDevices > 0 {
		add(fmt.Sprintf("GangLock:%d", sum.GangLockWastedDevices), engine.SeverityCritical)
	}
	if sum.PendingRequested > 0 {
		add(fmt.Sprintf("Pend:%d", sum.PendingRequested), engine.SeverityWarning)
	}
	if sum.StrandedDeviceCount > 0 {
		add(fmt.Sprintf("Stranded:%d", sum.StrandedDeviceCount), engine.SeverityWarning)
	}
	if len(parts) == 0 {
		return "none", ""
	}
	return strings.Join(parts, ", "), sev
}

func mergeAILogSignals(direct []engine.AILogSignal, sig *engine.AcceleratorSignals) []engine.AILogSignal {
	var extra []engine.AILogSignal
	if sig != nil {
		extra = sig.AILogSignals
	}
	if len(direct) == 0 && len(extra) == 0 {
		return nil
	}
	out := make([]engine.AILogSignal, 0, len(direct)+len(extra))
	seen := make(map[string]bool, len(direct)+len(extra))
	addAll := func(items []engine.AILogSignal) {
		for _, it := range items {
			key := strings.ToLower(strings.TrimSpace(SanitizeInline(it.Category))) + "|" + strconv.Itoa(int(it.ExitCode))
			if seen[key] {
				continue
			}
			seen[key] = true
			out = append(out, it)
		}
	}
	addAll(direct)
	addAll(extra)
	return out
}

func containsAnyFold(s string, subs ...string) bool {
	low := strings.ToLower(s)
	for _, sub := range subs {
		if strings.Contains(low, sub) {
			return true
		}
	}
	return false
}

func edgeWireStyle(e engine.GraphEdge, theme Theme) (string, string) {
	if strings.Contains(strings.ToLower(e.Relation), "deny") {
		return "──⊘▶", theme.StatusError
	}
	if e.Broken {
		return "──╳▶", theme.StatusError
	}
	return "───▶", theme.StatusAdd
}

func renderedGapWire(g *engine.BlastRadiusView, tiers []graphTierGroup, colIdx int, theme Theme) string {
	leftIDs := make(map[string]struct{})
	for c := 0; c <= colIdx; c++ {
		for _, ni := range tiers[c].nodes {
			leftIDs[g.Nodes[ni].ID] = struct{}{}
		}
	}
	rightIDs := make(map[string]struct{})
	for _, ni := range tiers[colIdx+1].nodes {
		rightIDs[g.Nodes[ni].ID] = struct{}{}
	}
	glyph := "───▶"
	color := theme.StatusAdd
	for _, e := range g.Edges {
		_, fromL := leftIDs[e.From]
		_, toR := rightIDs[e.To]
		if !fromL || !toR {
			continue
		}
		eg, ec := edgeWireStyle(e, theme)
		if eg == "──⊘▶" {
			glyph, color = eg, ec
			break
		}
		if eg == "──╳▶" {
			glyph, color = eg, ec
		}
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Bold(true).Render(" " + glyph + " ")
}

func renderedTierConnector(g *engine.BlastRadiusView, fromNodes, toNodes []int, theme Theme) string {
	fromIDs := make(map[string]struct{}, len(fromNodes))
	for _, ni := range fromNodes {
		fromIDs[g.Nodes[ni].ID] = struct{}{}
	}
	toIDs := make(map[string]struct{}, len(toNodes))
	for _, ni := range toNodes {
		toIDs[g.Nodes[ni].ID] = struct{}{}
	}
	glyph := "───▶"
	color := theme.StatusAdd
	for _, e := range g.Edges {
		_, fOK := fromIDs[e.From]
		_, tOK := toIDs[e.To]
		if fOK && tOK {
			eg, ec := edgeWireStyle(e, theme)
			if eg == "──⊘▶" {
				glyph, color = eg, ec
				break
			}
			if eg == "──╳▶" {
				glyph, color = eg, ec
			}
		}
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Bold(true).Render("└──" + glyph)
}

func cockpitSeverityColor(sev engine.Severity, theme Theme) string {
	switch sev {
	case engine.SeverityCritical:
		return theme.StatusError
	case engine.SeverityWarning:
		return theme.StatusHighlight
	case engine.SeverityInfo:
		return theme.BorderFocus
	default:
		return theme.StatusAdd
	}
}

func renderCockpitStrip(cockpit *engine.CockpitSummary, theme Theme, width, availH int) []string {
	if cockpit == nil || len(cockpit.KPIs) == 0 || width <= 0 || availH <= 0 {
		return nil
	}
	count := min(len(cockpit.KPIs), 4)
	if availH < 8 || width < 48 {
		parts := make([]string, 0, count)
		for i := range count {
			k := cockpit.KPIs[i]
			c := cockpitSeverityColor(k.Severity, theme)
			parts = append(parts, lipgloss.NewStyle().Foreground(lipgloss.Color(c)).Bold(true).Render(
				strings.ToUpper(SanitizeInline(k.Label))+": "+SanitizeInline(k.Value),
			))
		}
		return []string{clipToWidth(strings.Join(parts, " | "), width)}
	}

	buildCard := func(k engine.CockpitKPI, cardW int) []string {
		c := cockpitSeverityColor(k.Severity, theme)
		valLine := lipgloss.NewStyle().Foreground(lipgloss.Color(c)).Bold(true).Render(SanitizeInline(k.Value))
		detail := SanitizeInline(k.Detail)
		if k.HasBar {
			barW := min(max(cardW-12, 4), 10)
			detail = fmt.Sprintf("%s %.0f%%", renderColoredBar(k.Pct, barW, c, theme), k.Pct)
		} else if detail != "" {
			detail = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Palette().MutedFg)).Render(detail)
		}
		body := []string{valLine}
		if detail != "" {
			body = append(body, detail)
		}
		return renderBoxCard(strings.ToUpper(SanitizeInline(k.Label)), body, c, theme, cardW)
	}

	if width >= 88 {
		const gap = 1
		rem := width - gap*(count-1)
		baseW := max(rem/count, 10)
		cards := make([][]string, count)
		for i := range count {
			cw := baseW
			if i == count-1 {
				cw = max(rem-baseW*(count-1), 10)
			}
			cards[i] = buildCard(cockpit.KPIs[i], cw)
		}
		return joinCardsRow(cards, gap)
	}

	if count == 1 {
		return buildCard(cockpit.KPIs[0], width)
	}
	leftW := (width - 2) / 2
	rightW := width - 2 - leftW
	out := joinCardsSideBySide(buildCard(cockpit.KPIs[0], leftW), buildCard(cockpit.KPIs[1], rightW))
	if count >= 3 && availH >= 12 {
		c2 := buildCard(cockpit.KPIs[2], leftW)
		if count == 4 {
			out = append(out, joinCardsSideBySide(c2, buildCard(cockpit.KPIs[3], rightW))...)
		} else {
			out = append(out, c2...)
		}
	}
	return out
}

func joinCardsRow(cards [][]string, gap int) []string {
	if len(cards) == 0 {
		return nil
	}
	maxH := 0
	widths := make([]int, len(cards))
	for i, card := range cards {
		if len(card) > maxH {
			maxH = len(card)
		}
		for _, l := range card {
			if lw := lipgloss.Width(l); lw > widths[i] {
				widths[i] = lw
			}
		}
	}
	gapStr := strings.Repeat(" ", max(gap, 0))
	out := make([]string, maxH)
	for r := range maxH {
		var row strings.Builder
		for ci, card := range cards {
			cell := ""
			if r < len(card) {
				cell = card[r]
			}
			row.WriteString(fitANSICell(cell, widths[ci]))
			if ci < len(cards)-1 {
				row.WriteString(gapStr)
			}
		}
		out[r] = row.String()
	}
	return out
}

const (
	// DefaultVersion is the fallback version label rendered in the header emblem.
	DefaultVersion = "v0.2.0-dev"
	// BrandCredit is the attribution label pinned beside the persistent KAIS wordmark.
	BrandCredit = "by CC"
)

func renderKaisHeaderLogo(theme Theme, version, bgHex string) ([3]string, int) {
	pal := theme.Palette()
	ver := nonEmpty(SanitizeInline(version), DefaultVersion)
	logoW := max(27, 21+max(lipgloss.Width(ver), lipgloss.Width(BrandCredit)))
	bg := lipgloss.Color(bgHex)

	g0 := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Background(bg).Bold(true).Render("█ ▄▀  ▄▀▄  ▀█▀  ▄▀▀")
	g1 := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(bg).Bold(true).Render("██▄   █▀█   █   ▀▀▄")
	g2 := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Background(bg).Bold(true).Render("█  █  █ █  ▄█▄  ▄▄▀")

	bgGap2 := lipgloss.NewStyle().Background(bg).Render("  ")
	verStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(bg).Render(ver)
	credStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Background(bg).Bold(true).Render(BrandCredit)

	rawLines := [3]string{
		g0,
		g1 + bgGap2 + verStyle,
		g2 + bgGap2 + credStyle,
	}
	for i, l := range rawLines {
		if w := lipgloss.Width(l); w < logoW {
			rawLines[i] = l + lipgloss.NewStyle().Background(bg).Render(strings.Repeat(" ", logoW-w))
		} else if w > logoW {
			rawLines[i] = clipToWidth(l, logoW)
		}
	}
	return rawLines, logoW
}

func renderKaisLogo(theme Theme, version string, maxWidth int) []string {
	if maxWidth < 19 {
		return nil
	}
	pal := theme.Palette()
	ver := nonEmpty(SanitizeInline(version), DefaultVersion)
	raw := []string{
		"█ ▄▀  ▄▀▄  ▀█▀  ▄▀▀",
		"██▄   █▀█   █   ▀▀▄",
		"█  █  █ █  ▄█▄  ▄▄▀",
	}
	if maxWidth >= 36 {
		raw[1] += "  " + ver
		raw[2] += "  " + BrandCredit
	} else if maxWidth >= 28 {
		raw[2] += "  " + BrandCredit
	}
	colors := []string{theme.TitleFg, theme.BorderFocus, pal.AccentCyan}
	styled := make([]string, len(raw))
	for i, line := range raw {
		styled[i] = lipgloss.NewStyle().Foreground(lipgloss.Color(colors[i])).Bold(true).Render(line)
	}
	if maxWidth >= 28 {
		title := ""
		if maxWidth < 36 {
			title = ver
		}
		return renderBoxCard(title, styled, theme.TitleFg, theme, min(maxWidth, 38))
	}
	for i := range styled {
		styled[i] = clipToWidth(styled[i], maxWidth)
	}
	return styled
}

func renderLogAnomaly(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	return slicePreparedCanvas(prepareLogAnomaly(view, state, theme, width, height), state.ScrollOffset, theme, width, height)
}

func prepareLogAnomaly(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) preparedScrollCanvas {
	headerLines := renderViewHeader(view, state.Framed, theme, width)
	body := make([]SelectableLine, 0, 24)
	pal := theme.Palette()

	if rep := view.LogAnomalies; rep != nil {
		rateColor := theme.StatusAdd
		if rep.ErrorRatePerMin >= 10 {
			rateColor = theme.StatusError
		} else if rep.ErrorRatePerMin > 0 {
			rateColor = theme.StatusHighlight
		}
		metricsLine := fmt.Sprintf("Target: %s | Total: %d | Errors: %d (%.1f/min) | p50=%.1fms p95=%.1fms p99=%.1fms",
			SanitizeInline(rep.Target.FQN()), rep.TotalLines, rep.ErrorLines, rep.ErrorRatePerMin,
			rep.P50Ms, rep.P95Ms, rep.P99Ms)
		body = append(body, wrapAndStyleLinesWithMeta(metricsLine, width, state.NoWrap, lipgloss.NewStyle().Foreground(lipgloss.Color(rateColor)).Bold(true))...)
		if len(rep.Clusters) > 0 {
			clusterWrapW := max(width, 1)
			if width >= 24 {
				clusterWrapW = max(width-4, 1)
			}
			clusterLines := make([]SelectableLine, 0, len(rep.Clusters)*2)
			for _, cl := range rep.Clusters {
				line := fmt.Sprintf("[%s x%d] %s", SanitizeInline(cl.Level), cl.Count, SanitizeInline(cl.Signature))
				clusterLines = append(clusterLines, wrapAndStyleLinesWithMeta(line, clusterWrapW, state.NoWrap, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true))...)
				if sample := strings.TrimSpace(SanitizeInline(cl.SampleLine)); sample != "" {
					clusterLines = append(clusterLines, wrapAndStyleLinesWithMeta("  sample: "+sample, clusterWrapW, state.NoWrap, lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)))...)
				}
			}
			if width >= 24 {
				rawCluster := make([]string, len(clusterLines))
				for i, cl := range clusterLines {
					rawCluster[i] = cl.Styled
				}
				body = append(body, canvasNewlineSelectableLines(renderBoxCard("ERROR CLUSTERS", rawCluster, theme.StatusHighlight, theme, width))...)
			} else {
				body = append(body, clusterLines...)
			}
		}
	} else {
		body = append(body, SelectableLine{
			Styled:   lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render("Log anomaly report unavailable (nil data)."),
			WrapJoin: WrapJoinNewline,
		})
	}

	// Render log tail ONLY from TierLocalFast; System 2 Narrative stays inside the Kopilot drawer.
	if view.Tier == engine.TierLocalFast && strings.TrimSpace(view.Narrative) != "" {
		tail := strings.TrimRight(SanitizeMultiline(view.Narrative), "\n")
		body = append(body,
			SelectableLine{Styled: "", WrapJoin: WrapJoinNewline},
			SelectableLine{Styled: lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Scrubbed Log Tail:"), WrapJoin: WrapJoinNewline},
		)
		body = append(body, wrapOrSplitLinesWithMeta(tail, width, state.NoWrap)...)
	}

	return prepareWithCanvasSearch(headerLines, body, state, theme, width, height, false, 0, 0)
}

func renderDiffConfirmation(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	return slicePreparedCanvas(prepareDiffConfirmation(view, state, theme, width, height), state.ScrollOffset, theme, width, height)
}

func effectiveConfirmKind(view *engine.ViewSpec) engine.ConfirmationKind {
	if view == nil {
		return engine.ConfirmKindPatch
	}
	if view.PendingConfirmation != nil && view.PendingConfirmation.Kind != "" {
		return engine.NormalizeConfirmationKind(view.PendingConfirmation.Kind)
	}
	return engine.NormalizeConfirmationKind(view.ConfirmKind)
}

func prepareDiffConfirmation(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) preparedScrollCanvas {
	headerLines := renderViewHeader(view, state.Framed, theme, width)
	body := make([]string, 0, 28)
	pal := theme.Palette()
	confirmKind := effectiveConfirmKind(view)

	banner, bannerColor := diffPolicyBannerForKind(state.PolicyMode, view.ConfirmOutcome, confirmKind, view.PendingConfirmation, theme)
	body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(bannerColor)).Bold(true).Render(banner))

	if outcomeLine := formatDiffOutcomeLine(view, theme); outcomeLine != "" {
		body = append(body, outcomeLine)
	}
	if isStickyConfirmOutcome(strings.ToLower(strings.TrimSpace(view.ConfirmOutcome))) && view.PendingConfirmation == nil {
		for _, w := range view.Warnings {
			if clean := strings.TrimSpace(SanitizeInline(w)); clean != "" {
				for _, line := range wrapTextPreserveIndent(clean, max(width-2, 24)) {
					body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render(line))
				}
			}
		}
	}

	if pending := view.PendingConfirmation; pending != nil {
		if hint := strings.TrimSpace(SanitizeInline(pending.Hint)); hint != "" {
			body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Render("Summary: "+hint))
		}
		switch confirmKind {
		case engine.ConfirmKindLocalCommand:
			body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true).Render(
				"Actions: [a] Run Command   [x / Esc] Reject",
			))
		case engine.ConfirmKindMCPCall:
			body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true).Render(
				"Actions: [a] Execute MCP Tool   [x / Esc] Reject",
			))
		default:
			if pending.HasPDBBlocker {
				body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render(
					"Actions: [f] Force Approve (override PDB)   [x / Esc] Reject   ('a' blocked by PDB)",
				))
			} else {
				body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true).Render(
					"Actions: [a] Approve & Apply   [x / Esc] Reject",
				))
			}
		}
	}

	dp := view.DiffPreview
	pdbWarnings := diffPDBWarnings(view)
	if dp == nil {
		cardInnerW := max(width-6, 24)
		if pending := view.PendingConfirmation; pending != nil && confirmKind == engine.ConfirmKindLocalCommand {
			cmdLines := wrapTextPreserveIndent("Command: "+nonEmpty(SanitizeInline(pending.CommandPreview), "(empty)"), cardInnerW)
			cmdLines = append(cmdLines,
				"Context: "+nonEmpty(SanitizeInline(pending.Context), "active"),
				fmt.Sprintf("Timeout: %ds", max(pending.TimeoutSeconds, 1)),
			)
			body = append(body, "")
			body = append(body, renderBoxCard("LOCAL COMMAND", cmdLines, bannerColor, theme, width)...)
		} else if pending := view.PendingConfirmation; pending != nil && confirmKind == engine.ConfirmKindMCPCall {
			mcpLines := []string{
				"Server: " + nonEmpty(SanitizeInline(pending.MCPServer), "gcp-mcp"),
			}
			mcpLines = append(mcpLines, wrapTextPreserveIndent("Endpoint: "+nonEmpty(SanitizeInline(pending.MCPEndpoint), "managed"), cardInnerW)...)
			mcpLines = append(mcpLines,
				"Tool: "+nonEmpty(SanitizeInline(pending.MCPTool), "unknown"),
				"Project: "+nonEmpty(SanitizeInline(pending.GCPProject), "unset"),
			)
			body = append(body, "")
			body = append(body, renderBoxCard("GCP MCP TOOL CALL", mcpLines, bannerColor, theme, width)...)
			if argsText := strings.TrimSpace(SanitizeMultiline(pending.ArgsSummary)); argsText != "" {
				body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Arguments (scrubbed):"))
				body = append(body, wrapTextPreserveIndent(argsText, max(width-2, 24))...)
			}
		} else if confirmKind != engine.ConfirmKindPatch {
			if narr := strings.TrimSpace(SanitizeMultiline(view.Narrative)); narr != "" {
				body = append(body, "")
				body = append(body, wrapTextPreserveIndent(narr, max(width-2, 24))...)
			}
		} else if view.Rollout == nil && view.PendingConfirmation == nil {
			if narr := strings.TrimSpace(SanitizeMultiline(view.Narrative)); narr != "" {
				body = append(body, "")
				body = append(body, wrapTextPreserveIndent(narr, max(width-2, 24))...)
			} else {
				body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render("Diff preview unavailable (nil patch preview)."))
			}
		} else if len(pdbWarnings) > 0 {
			body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render("PDB Warnings:"))
			for _, w := range pdbWarnings {
				body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render("! "+SanitizeInline(w)))
			}
		}
	} else {
		targetLines := []string{
			fmt.Sprintf("Target: %s", SanitizeInline(dp.Target.FQN())),
			fmt.Sprintf("ResourceVersion: %s", nonEmpty(SanitizeInline(dp.ResourceVersion), "unset")),
			fmt.Sprintf("PatchType: %s | DryRunPassed: %t", SanitizeInline(string(dp.PatchType)), dp.DryRunPassed),
		}
		pdbLines := make([]string, 0, max(len(pdbWarnings), 1))
		pdbBorder := theme.StatusAdd
		if len(pdbWarnings) > 0 {
			pdbBorder = theme.StatusError
			for _, w := range pdbWarnings {
				pdbLines = append(pdbLines, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Render("! "+SanitizeInline(w)))
			}
		} else {
			pdbLines = append(pdbLines, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd)).Render("No active PDB blockers detected"))
		}

		if width >= 68 {
			const cardGap = 2
			leftW := (width - cardGap) / 2
			rightW := width - cardGap - leftW
			body = append(body, joinCardsSideBySide(
				renderBoxCard("TARGET & DRY-RUN", targetLines, bannerColor, theme, leftW),
				renderBoxCard("PDB & BLAST GUARD", pdbLines, pdbBorder, theme, rightW),
			)...)
		} else {
			body = append(body, targetLines...)
			if len(pdbWarnings) > 0 {
				body = append(body, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render("PDB Warnings:"))
				body = append(body, pdbLines...)
			}
		}

		if diffText := strings.TrimRight(SanitizeMultiline(dp.UnifiedDiff), "\n"); diffText != "" {
			body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render("Unified Diff:"))
			for _, line := range strings.Split(diffText, "\n") {
				body = append(body, styleDiffLine(line, theme))
			}
		}
	}

	if view.Rollout != nil {
		body = append(body, "")
		body = append(body, renderRolloutWatchCard(view.Rollout, theme, width)...)
	}

	if dp != nil || view.Rollout != nil || view.PendingConfirmation != nil || strings.TrimSpace(view.ConfirmOutcome) != "" {
		footer := diffOutcomeFooter(view)
		body = append(body, "", lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Render(footer))
	}

	return prepareWithCanvasSearch(headerLines, canvasNewlineSelectableLines(body), state, theme, width, height, false, 0, 0)
}

func diffPDBWarnings(view *engine.ViewSpec) []string {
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

func renderRolloutWatchCard(r *engine.RolloutStatus, theme Theme, width int) []string {
	stateLabel := strings.ToUpper(nonEmpty(SanitizeInline(r.State), "unknown"))
	borderColor := theme.BorderFocus
	stateColor := theme.BorderFocus
	switch strings.ToLower(strings.TrimSpace(SanitizeInline(r.State))) {
	case "ready", "not-applicable":
		borderColor = theme.StatusAdd
		stateColor = theme.StatusAdd
	case "degraded", "timed-out":
		borderColor = theme.StatusError
		stateColor = theme.StatusError
	case "cancelled":
		borderColor = theme.StatusHighlight
		stateColor = theme.StatusHighlight
	}

	stateLine := "State: " + stateLabel
	if r.ElapsedMs > 0 {
		stateLine = fmt.Sprintf("%s (%dms)", stateLine, r.ElapsedMs)
	}
	lines := []string{
		lipgloss.NewStyle().Foreground(lipgloss.Color(stateColor)).Bold(true).Render(stateLine),
	}
	if r.Target.Name != "" {
		lines = append(lines, "Target: "+SanitizeInline(r.Target.FQN()))
	}
	if r.DesiredReplicas > 0 || r.ReadyReplicas > 0 || r.AvailableReplicas > 0 {
		lines = append(lines, fmt.Sprintf("Replicas: %d/%d ready, %d/%d available (updated %d)",
			r.ReadyReplicas, r.DesiredReplicas, r.AvailableReplicas, r.DesiredReplicas, r.UpdatedReplicas))
	}
	if r.Generation > 0 || r.ObservedGen > 0 {
		lines = append(lines, fmt.Sprintf("Generation: %d / %d", r.ObservedGen, r.Generation))
	}
	if msg := strings.TrimSpace(SanitizeInline(r.Message)); msg != "" {
		lines = append(lines, "Detail: "+msg)
	}
	return renderBoxCard("ROLLOUT WATCH", lines, borderColor, theme, width)
}

func diffOutcomeFooter(view *engine.ViewSpec) string {
	outcome := strings.TrimSpace(SanitizeInline(view.ConfirmOutcome))
	aid := strings.TrimSpace(SanitizeInline(view.AuditID))
	kind := effectiveConfirmKind(view)
	if view.PendingConfirmation != nil && (outcome == "" || outcome == "pending") {
		switch kind {
		case engine.ConfirmKindLocalCommand:
			return "Pending local command confirmation | Press 'a' to run command or 'x'/Esc to reject"
		case engine.ConfirmKindMCPCall:
			return "Pending GCP MCP confirmation | Press 'a' to execute MCP tool or 'x'/Esc to reject"
		default:
			if view.PendingConfirmation.HasPDBBlocker {
				return "Pending confirmation (PDB blocker active) | Press 'f' to force apply or 'x'/Esc to reject"
			}
			return "Pending confirmation | Press 'a' to approve & apply or 'x'/Esc to reject"
		}
	}
	switch outcome {
	case "pending":
		switch kind {
		case engine.ConfirmKindLocalCommand:
			return "Pending local command confirmation | Press 'a' to run command or 'x'/Esc to reject"
		case engine.ConfirmKindMCPCall:
			return "Pending GCP MCP confirmation | Press 'a' to execute MCP tool or 'x'/Esc to reject"
		default:
			return "Pending confirmation | Press 'a' to approve & apply or 'x'/Esc to reject"
		}
	case "applied":
		switch kind {
		case engine.ConfirmKindLocalCommand:
			if aid != "" {
				return fmt.Sprintf("Local command completed | Audit ID: %s | Press Esc to dismiss", aid)
			}
			return "Local command completed | Press Esc to dismiss"
		case engine.ConfirmKindMCPCall:
			if aid != "" {
				return fmt.Sprintf("GCP MCP tool executed | Audit ID: %s | Press Esc to dismiss", aid)
			}
			return "GCP MCP tool executed | Press Esc to dismiss"
		default:
			if aid != "" {
				return fmt.Sprintf("Patch applied to cluster | Audit ID: %s | Run :undo %s --dry-run to rollback | Press Esc to dismiss", aid, aid)
			}
			return "Patch applied to cluster | Press Esc to dismiss"
		}
	case "error":
		if aid != "" {
			return fmt.Sprintf("Execution failed (see output above) | Audit ID: %s | Press Esc to dismiss", aid)
		}
		return "Execution failed (see output above) | Press Esc to dismiss"
	case "rejected":
		switch kind {
		case engine.ConfirmKindLocalCommand:
			return "Local command rejected (zero commands executed) | Press Esc to dismiss"
		case engine.ConfirmKindMCPCall:
			return "GCP MCP call rejected (zero remote mutations executed) | Press Esc to dismiss"
		default:
			return "Patch rejected (zero cluster mutations executed) | Press Esc to dismiss"
		}
	case "invalidated":
		return "Pending confirmation invalidated (zero mutations executed) | Press Esc to dismiss"
	case "conflict":
		return "Patch not applied: resourceVersion conflict (zero cluster mutations executed) | Press Esc to dismiss"
	case "denied":
		return "Action denied by policy or guard (zero mutations executed) | Press Esc to dismiss"
	case "rollback-applied":
		if aid != "" {
			return fmt.Sprintf("Rollback applied to cluster | Audit ID: %s | Press Esc to dismiss", aid)
		}
		return "Rollback applied to cluster | Press Esc to dismiss"
	case "rollback-preview":
		if aid != "" {
			return fmt.Sprintf("Rollback dry-run preview (zero cluster mutations executed) | Run :undo %s --yes to apply | Press Esc to dismiss", aid)
		}
		return "Rollback dry-run preview (zero cluster mutations executed) | Pass --yes to apply | Press Esc to dismiss"
	default:
		return "Dry-run preview (zero cluster mutations executed) | Press Esc to dismiss"
	}
}

func formatDiffOutcomeLine(view *engine.ViewSpec, theme Theme) string {
	if view == nil {
		return ""
	}
	outcome := strings.TrimSpace(SanitizeInline(view.ConfirmOutcome))
	if outcome == "" && view.PendingConfirmation != nil {
		outcome = "pending"
	}
	aid := strings.TrimSpace(SanitizeInline(view.AuditID))
	if outcome == "" && aid == "" {
		return ""
	}
	label := strings.ToUpper(strings.ReplaceAll(outcome, "-", " "))
	color := theme.StatusHighlight
	switch outcome {
	case "rollback-applied", "applied":
		color = theme.StatusAdd
	case "rollback-preview", "pending":
		color = theme.StatusModify
	case "conflict", "denied", "error":
		color = theme.StatusError
	}
	parts := make([]string, 0, 2)
	if label != "" {
		parts = append(parts, "Outcome: "+label)
	}
	if aid != "" {
		parts = append(parts, "Audit ID: "+aid)
	}
	return lipgloss.NewStyle().Foreground(lipgloss.Color(color)).Bold(true).Render(strings.Join(parts, " | "))
}

func renderBoxCard(title string, bodyLines []string, borderColor string, theme Theme, width int) []string {
	if width < 8 {
		out := make([]string, 0, 1+len(bodyLines))
		if title != "" {
			out = append(out, clipToWidth(title, width))
		}
		for _, l := range bodyLines {
			out = append(out, clipToWidth(l, width))
		}
		return out
	}

	pal := theme.Palette()
	innerW := width - 2
	bStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(borderColor))
	titleStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(borderColor)).Bold(true)
	fgStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
	bgStyle := lipgloss.NewStyle().Background(lipgloss.Color(pal.CardBg))

	cleanTitle := SanitizeInline(title)
	top := ""
	if cleanTitle == "" || innerW < 4 {
		top = bStyle.Render("╭" + strings.Repeat("─", innerW) + "╮")
	} else {
		maxTitle := max(innerW-4, 1)
		tClip := clipToWidth(cleanTitle, maxTitle)
		tw := lipgloss.Width(tClip)
		rem := max(innerW-1-tw-2, 1)
		top = bStyle.Render("╭─ ") + titleStyle.Render(tClip) + bStyle.Render(" "+strings.Repeat("─", rem)+"╮")
	}

	out := make([]string, 0, len(bodyLines)+2)
	out = append(out, clipToWidth(top, width))
	for _, raw := range bodyLines {
		cell := fitANSICell(raw, max(innerW-2, 1))
		if !strings.ContainsRune(raw, '\x1b') {
			cell = fgStyle.Render(cell)
		}
		line := bStyle.Render("│") + bgStyle.Render(" ") + cell + bgStyle.Render(" ") + bStyle.Render("│")
		out = append(out, clipToWidth(line, width))
	}
	bottom := bStyle.Render("╰" + strings.Repeat("─", innerW) + "╯")
	out = append(out, clipToWidth(bottom, width))
	return out
}

func joinCardsSideBySide(left, right []string) []string {
	n := max(len(left), len(right))
	leftW := 0
	for _, l := range left {
		if lw := lipgloss.Width(l); lw > leftW {
			leftW = lw
		}
	}
	const gapStr = "  "
	out := make([]string, n)
	for i := range n {
		l := ""
		if i < len(left) {
			l = left[i]
		}
		if lw := lipgloss.Width(l); lw < leftW {
			l += strings.Repeat(" ", leftW-lw)
		}
		r := ""
		if i < len(right) {
			r = right[i]
		}
		out[i] = l + gapStr + r
	}
	return out
}

func fitANSICell(s string, width int) string {
	if width <= 0 {
		return ""
	}
	c := clipToWidth(s, width)
	if w := lipgloss.Width(c); w < width {
		return c + strings.Repeat(" ", width-w)
	}
	return c
}

func diffPolicyBanner(mode engine.PolicyMode, outcome string, pending *engine.PendingConfirmation, theme Theme) (string, string) {
	kind := engine.ConfirmKindPatch
	if pending != nil {
		kind = engine.NormalizeConfirmationKind(pending.Kind)
	}
	return diffPolicyBannerForKind(mode, outcome, kind, pending, theme)
}

func diffPolicyBannerForKind(mode engine.PolicyMode, outcome string, kind engine.ConfirmationKind, pending *engine.PendingConfirmation, theme Theme) (string, string) {
	modeLabel := string(mode)
	if modeLabel == "" {
		modeLabel = string(engine.PolicyPropose)
	}
	cleanOutcome := strings.TrimSpace(SanitizeInline(outcome))
	if cleanOutcome == "" && pending != nil {
		cleanOutcome = "pending"
	}
	kind = engine.NormalizeConfirmationKind(kind)
	subject := "patch"
	switch kind {
	case engine.ConfirmKindLocalCommand:
		subject = "local command"
	case engine.ConfirmKindMCPCall:
		subject = "GCP MCP tool"
	}
	switch cleanOutcome {
	case "rollback-applied":
		return fmt.Sprintf("Policy: %s — rollback applied to cluster (Esc dismiss)", modeLabel), theme.StatusAdd
	case "pending":
		if kind == engine.ConfirmKindPatch && pending != nil && pending.HasPDBBlocker {
			return fmt.Sprintf("Policy: %s — PENDING CONFIRMATION (PDB BLOCKER: press 'f' to force or 'x'/Esc to reject)", modeLabel), theme.StatusError
		}
		return fmt.Sprintf("Policy: %s — PENDING CONFIRMATION (press 'a' to approve or 'x'/Esc to reject)", modeLabel), theme.StatusHighlight
	case "applied":
		if kind == engine.ConfirmKindPatch {
			return fmt.Sprintf("Policy: %s — patch applied to cluster (Esc dismiss)", modeLabel), theme.StatusAdd
		}
		return fmt.Sprintf("Policy: %s — %s executed (Esc dismiss)", modeLabel, subject), theme.StatusAdd
	case "error":
		return fmt.Sprintf("Policy: %s — %s execution failed (Esc dismiss)", modeLabel, subject), theme.StatusError
	case "rejected":
		return fmt.Sprintf("Policy: %s — %s rejected by operator, zero mutations executed (Esc dismiss)", modeLabel, subject), theme.StatusHighlight
	case "invalidated":
		return fmt.Sprintf("Policy: %s — confirmation invalidated, zero mutations executed (Esc dismiss)", modeLabel), theme.StatusHighlight
	case "conflict":
		return fmt.Sprintf("Policy: %s — resourceVersion conflict, zero cluster mutations executed (Esc dismiss)", modeLabel), theme.StatusError
	case "denied":
		return fmt.Sprintf("Policy: %s — %s denied by policy guard, zero mutations executed (Esc dismiss)", modeLabel, subject), theme.StatusError
	}
	switch mode {
	case engine.PolicyPropose:
		return "Policy: propose (DryRunAll) — server-side dry-run preview (Esc dismiss)", theme.StatusHighlight
	case engine.PolicyAutoSafe:
		return "Policy: auto-safe — explicit confirmation required before live mutation (Esc dismiss)", theme.StatusModify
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

// FormatPaneTitle converts typed ViewSpec metadata (SubMode, TableMeta.GVR, Target, Scope)
// into human-readable framed pane titles without mutating ViewSpec.Title or emitting raw ViewKind slugs.
func FormatPaneTitle(v *engine.ViewSpec, ws engine.WorkspaceState) string {
	if v == nil {
		return "Workspace"
	}
	fallbackNS := strings.TrimSpace(SanitizeInline(ws.Namespace))
	if fallbackNS == "" {
		fallbackNS = "all"
	}
	raw := strings.TrimSpace(SanitizeInline(v.Title))

	if v.SubMode != engine.ViewSubModeUnspecified {
		if title, ok := formatTypedPaneTitle(v, raw, fallbackNS); ok {
			return title
		}
	}

	if raw == "" {
		return defaultPaneTitleForKind(v.Kind, fallbackNS)
	}

	lowerRaw := strings.ToLower(raw)
	switch lowerRaw {
	case "kube contexts":
		return "Contexts"
	case "ai models":
		return "AI Models"
	case "policy modes":
		return "Policy Modes"
	case "audit log":
		return "Audit Log"
	case "cluster health report":
		return "Cluster Health"
	case "kubernetes upgrade readiness":
		return "Upgrade Check"
	}

	if strings.HasPrefix(lowerRaw, "dash net") {
		if scope, ok := trailingParenScope(raw); ok {
			return fmt.Sprintf("Dash Net (%s)", normalizePaneScope(scope))
		}
		return fmt.Sprintf("Dash Net (%s)", fallbackNS)
	}
	if strings.HasPrefix(lowerRaw, "dash sre") {
		if scope, ok := trailingParenScope(raw); ok {
			return fmt.Sprintf("Dash SRE (%s)", normalizePaneScope(scope))
		}
		return fmt.Sprintf("Dash SRE (%s)", fallbackNS)
	}
	if strings.HasPrefix(lowerRaw, "dash compute") {
		if scope, ok := trailingParenScope(raw); ok {
			return fmt.Sprintf("Dash Compute (%s)", normalizePaneScope(scope))
		}
		return fmt.Sprintf("Dash Compute (%s)", fallbackNS)
	}
	if strings.HasPrefix(lowerRaw, "dash accel") {
		if scope, ok := trailingParenScope(raw); ok {
			return fmt.Sprintf("Dash Accel (%s)", normalizePaneScope(scope))
		}
		return fmt.Sprintf("Dash Accel (%s)", fallbackNS)
	}

	for _, prefix := range []struct {
		rawPrefix   string
		cleanPrefix string
		refFromView func(*engine.ViewSpec) *engine.ResourceRef
	}{
		{"dash topo", "Topology", func(vs *engine.ViewSpec) *engine.ResourceRef {
			if vs.Graph != nil && vs.Graph.Root.Name != "" {
				return &vs.Graph.Root
			}
			return nil
		}},
		{"blast radius", "Topology", func(vs *engine.ViewSpec) *engine.ResourceRef {
			if vs.Graph != nil && vs.Graph.Root.Name != "" {
				return &vs.Graph.Root
			}
			return nil
		}},
		{"performance:", "Performance", func(vs *engine.ViewSpec) *engine.ResourceRef {
			if vs.Performance != nil && vs.Performance.Target.Name != "" {
				return &vs.Performance.Target
			}
			return nil
		}},
		{"log anomalies:", "Logs", func(vs *engine.ViewSpec) *engine.ResourceRef {
			if vs.LogAnomalies != nil && vs.LogAnomalies.Target.Name != "" {
				return &vs.LogAnomalies.Target
			}
			return nil
		}},
		{"diagnosis:", "Diagnosis", func(vs *engine.ViewSpec) *engine.ResourceRef {
			if vs.Performance != nil && vs.Performance.Target.Name != "" {
				return &vs.Performance.Target
			}
			return nil
		}},
		{"describe:", "Describe", nil},
		{"yaml:", "YAML", nil},
		{"logs:", "Logs", nil},
	} {
		if strings.HasPrefix(lowerRaw, prefix.rawPrefix) {
			if _, after, found := strings.Cut(raw, ":"); found {
				var ref *engine.ResourceRef
				if prefix.refFromView != nil {
					ref = prefix.refFromView(v)
				}
				return formatScopedTargetPaneTitle(prefix.cleanPrefix, strings.TrimSpace(after), ref, fallbackNS)
			}
		}
	}

	base, scope, hasScope := splitTitleAndParen(raw)
	normBase, clusterScoped, knownResource := normalizeResourceTitleBase(base)
	if clusterScoped {
		return normBase
	}
	if knownResource {
		if hasScope {
			return fmt.Sprintf("%s (%s)", normBase, normalizePaneScope(scope))
		}
		return fmt.Sprintf("%s (%s)", normBase, fallbackNS)
	}

	if hasScope {
		return fmt.Sprintf("%s (%s)", normBase, normalizePaneScope(scope))
	}
	return normBase
}

func formatTypedPaneTitle(v *engine.ViewSpec, raw, fallbackNS string) (string, bool) {
	scope := paneScopeFromView(v, raw, fallbackNS)
	switch v.SubMode {
	case engine.ViewSubModeContextList:
		return "Contexts", true
	case engine.ViewSubModeModelList:
		return "AI Models", true
	case engine.ViewSubModePolicyList:
		return "Policy Modes", true
	case engine.ViewSubModeSkillList:
		return "Kopilot Skills", true
	case engine.ViewSubModeSessionList:
		return "Kopilot Sessions", true
	case engine.ViewSubModeAudit:
		return "Audit Log", true
	case engine.ViewSubModeHealth:
		return "Cluster Health", true
	case engine.ViewSubModeUpgradeCheck:
		return "Upgrade Check", true
	case engine.ViewSubModeDashSRE:
		return fmt.Sprintf("Dash SRE (%s)", scope), true
	case engine.ViewSubModeDashCompute:
		return fmt.Sprintf("Dash Compute (%s)", scope), true
	case engine.ViewSubModeDashNet:
		return fmt.Sprintf("Dash Net (%s)", scope), true
	case engine.ViewSubModeDashAccel:
		return fmt.Sprintf("Dash Accel (%s)", scope), true
	case engine.ViewSubModeAccelList:
		return fmt.Sprintf("Accelerators (%s)", scope), true
	case engine.ViewSubModeGPUList:
		return fmt.Sprintf("GPUs (%s)", scope), true
	case engine.ViewSubModeTPUList:
		return fmt.Sprintf("TPU Slices (%s)", scope), true
	case engine.ViewSubModeFlows:
		return fmt.Sprintf("Hubble Network Flows (%s)", scope), true
	case engine.ViewSubModeDashTopo, engine.ViewSubModeBlastRadius:
		ref := v.Target
		if (ref == nil || strings.TrimSpace(ref.Name) == "") && v.Graph != nil && strings.TrimSpace(v.Graph.Root.Name) != "" {
			ref = &v.Graph.Root
		}
		if ref != nil && strings.TrimSpace(ref.Name) != "" {
			return formatScopedTargetPaneTitle("Topology", "", ref, fallbackNS), true
		}
		if _, after, found := strings.Cut(raw, ":"); found {
			return formatScopedTargetPaneTitle("Topology", strings.TrimSpace(after), nil, fallbackNS), true
		}
		return fmt.Sprintf("Topology (%s)", scope), true
	case engine.ViewSubModePerf:
		ref := v.Target
		if (ref == nil || strings.TrimSpace(ref.Name) == "") && v.Performance != nil && strings.TrimSpace(v.Performance.Target.Name) != "" {
			ref = &v.Performance.Target
		}
		if ref != nil && strings.TrimSpace(ref.Name) != "" {
			return formatScopedTargetPaneTitle("Performance", "", ref, fallbackNS), true
		}
		return fmt.Sprintf("Performance (%s)", scope), true
	case engine.ViewSubModeDiagnose:
		ref := v.Target
		if (ref == nil || strings.TrimSpace(ref.Name) == "") && v.Performance != nil && strings.TrimSpace(v.Performance.Target.Name) != "" {
			ref = &v.Performance.Target
		}
		if ref != nil && strings.TrimSpace(ref.Name) != "" {
			return formatScopedTargetPaneTitle("Diagnosis", "", ref, fallbackNS), true
		}
		return fmt.Sprintf("Diagnosis (%s)", scope), true
	case engine.ViewSubModeLogAnomaly:
		ref := v.Target
		if (ref == nil || strings.TrimSpace(ref.Name) == "") && v.LogAnomalies != nil && strings.TrimSpace(v.LogAnomalies.Target.Name) != "" {
			ref = &v.LogAnomalies.Target
		}
		if ref != nil && strings.TrimSpace(ref.Name) != "" {
			return formatScopedTargetPaneTitle("Logs", "", ref, fallbackNS), true
		}
		return fmt.Sprintf("Logs (%s)", scope), true
	case engine.ViewSubModeDescribe:
		_, after, _ := strings.Cut(raw, ":")
		return formatScopedTargetPaneTitle("Describe", strings.TrimSpace(after), v.Target, fallbackNS), true
	case engine.ViewSubModeDetailYAML:
		_, after, _ := strings.Cut(raw, ":")
		return formatScopedTargetPaneTitle("YAML", strings.TrimSpace(after), v.Target, fallbackNS), true
	case engine.ViewSubModeDiffConfirm:
		if raw != "" {
			return raw, true
		}
		return "Patch Review", true
	case engine.ViewSubModeAIResponse:
		if raw != "" {
			return raw, true
		}
		return "kais AI Response", true
	case engine.ViewSubModeContainerList:
		if v.Target != nil && strings.TrimSpace(v.Target.Name) != "" {
			return formatScopedTargetPaneTitle("Containers", "", v.Target, fallbackNS), true
		}
		if _, after, found := strings.Cut(raw, ":"); found {
			return formatScopedTargetPaneTitle("Containers", strings.TrimSpace(after), nil, fallbackNS), true
		}
		return fmt.Sprintf("Containers (%s)", scope), true
	case engine.ViewSubModeHelmList:
		return fmt.Sprintf("Helm Releases (%s)", scope), true
	case engine.ViewSubModeHelmHistory:
		if v.Target != nil && strings.TrimSpace(v.Target.Name) != "" {
			name := SanitizeInline(v.Target.Name)
			if ns := strings.TrimSpace(SanitizeInline(v.Target.Namespace)); ns != "" {
				return fmt.Sprintf("Helm History · %s (%s)", name, ns), true
			}
			return fmt.Sprintf("Helm History · %s (%s)", name, scope), true
		}
		if _, after, found := strings.Cut(raw, ":"); found {
			return fmt.Sprintf("Helm History · %s", strings.TrimSpace(after)), true
		}
		return fmt.Sprintf("Helm History (%s)", scope), true
	case engine.ViewSubModePortForwardList:
		return "Port Forwards", true
	case engine.ViewSubModeResourceList:
		if v.TableMeta != nil && v.TableMeta.GVR.Valid() {
			name := SanitizeInline(engine.ResourceDisplayName(v.TableMeta.GVR))
			if engine.IsClusterScopedGVR(v.TableMeta.GVR) {
				return name, true
			}
			if v.TableMeta.AllNS {
				return fmt.Sprintf("%s (all)", name), true
			}
			return fmt.Sprintf("%s (%s)", name, scope), true
		}
	}
	return "", false
}

func paneScopeFromView(v *engine.ViewSpec, raw, fallbackNS string) string {
	if s := strings.TrimSpace(SanitizeInline(v.Scope)); s != "" {
		return normalizePaneScope(s)
	}
	if v.TableMeta != nil {
		if v.TableMeta.AllNS {
			return "all"
		}
		if s := strings.TrimSpace(SanitizeInline(v.TableMeta.Namespace)); s != "" {
			return normalizePaneScope(s)
		}
	}
	if paren, ok := trailingParenScope(raw); ok {
		return normalizePaneScope(paren)
	}
	return fallbackNS
}

func defaultPaneTitleForKind(kind engine.ViewKind, fallbackNS string) string {
	switch kind {
	case engine.ViewPerformanceCanvas:
		return fmt.Sprintf("Performance (%s)", fallbackNS)
	case engine.ViewTopologyGraph:
		return fmt.Sprintf("Topology (%s)", fallbackNS)
	case engine.ViewLogAnomaly:
		return fmt.Sprintf("Log Anomalies (%s)", fallbackNS)
	case engine.ViewDiffConfirmation:
		return "Patch Review"
	default:
		return "Workspace"
	}
}

func trailingParenScope(s string) (string, bool) {
	open := strings.LastIndexByte(s, '(')
	closeIdx := strings.LastIndexByte(s, ')')
	if open >= 0 && closeIdx > open && closeIdx == len(s)-1 {
		return strings.TrimSpace(s[open+1 : closeIdx]), true
	}
	return "", false
}

func splitTitleAndParen(s string) (string, string, bool) {
	open := strings.LastIndexByte(s, '(')
	closeIdx := strings.LastIndexByte(s, ')')
	if open > 0 && closeIdx > open && closeIdx == len(s)-1 {
		return strings.TrimSpace(s[:open]), strings.TrimSpace(s[open+1 : closeIdx]), true
	}
	return strings.TrimSpace(s), "", false
}

func normalizePaneScope(scope string) string {
	s := strings.TrimSpace(scope)
	if s == "" || strings.EqualFold(s, "all namespaces") || strings.EqualFold(s, "all") {
		return "all"
	}
	return s
}

func formatScopedTargetPaneTitle(prefix, rawTarget string, ref *engine.ResourceRef, fallbackNS string) string {
	if ref != nil && strings.TrimSpace(ref.Name) != "" {
		shortTarget := SanitizeInline(ref.Name)
		if res := shortGraphKind(ref.Resource); res != "" && res != "node" {
			shortTarget = res + "/" + shortTarget
		}
		if ns := strings.TrimSpace(SanitizeInline(ref.Namespace)); ns != "" {
			return fmt.Sprintf("%s · %s (%s)", prefix, shortTarget, ns)
		}
		if strings.TrimSpace(ref.Resource) == "nodes" {
			return fmt.Sprintf("%s · %s", prefix, shortTarget)
		}
		return fmt.Sprintf("%s · %s (%s)", prefix, shortTarget, fallbackNS)
	}

	target := strings.TrimSpace(SanitizeInline(rawTarget))
	if target == "" || strings.EqualFold(target, "cluster") {
		return fmt.Sprintf("%s (%s)", prefix, fallbackNS)
	}
	parts := strings.Split(target, "/")
	switch len(parts) {
	case 3:
		kind := shortGraphKind(parts[0])
		ns := parts[1]
		name := parts[2]
		return fmt.Sprintf("%s · %s/%s (%s)", prefix, kind, name, ns)
	case 2:
		return fmt.Sprintf("%s · %s/%s (%s)", prefix, shortGraphKind(parts[0]), parts[1], fallbackNS)
	default:
		return fmt.Sprintf("%s · %s (%s)", prefix, target, fallbackNS)
	}
}

var legacyKnownResourceClusterScoped = map[string]bool{
	"FQDNNetworkPolicies":          false,
	"NetworkLoggings":              true,
	"ServiceNetworkEndpointGroups": false,
	"Gateways":                     false,
	"HTTPRoutes":                   false,
	"GRPCRoutes":                   false,
	"ReferenceGrants":              false,
	"GatewayClasses":               true,
	"Pods":                         false,
	"Deployments":                  false,
	"Services":                     false,
	"StatefulSets":                 false,
	"DaemonSets":                   false,
	"ReplicaSets":                  false,
	"Jobs":                         false,
	"CronJobs":                     false,
	"Events":                       false,
	"Ingresses":                    false,
	"ConfigMaps":                   false,
	"Secrets":                      false,
	"PDBs":                         false,
	"HPAs":                         false,
	"Endpoints":                    false,
	"EndpointSlices":               false,
	"PVCs":                         false,
	"NetworkPolicies":              false,
	"Nodes":                        true,
	"Namespaces":                   true,
	"PersistentVolumes":            true,
	"CRDs":                         true,
	"ClusterRoles":                 true,
	"ClusterRoleBindings":          true,
	"StorageClasses":               true,
	"ResourceClaims":               false,
	"ResourceSlices":               true,
	"DeviceClasses":                true,
	"ClusterQueues":                true,
	"LocalQueues":                  false,
	"Workloads":                    false,
	"ProvisioningRequests":         false,
	"JobSets":                      false,
	"LeaderWorkerSets":             false,
	"InferencePools":               false,
	"InferenceModels":              false,
}

func normalizeResourceTitleBase(base string) (normalized string, clusterScoped bool, knownResource bool) {
	key := strings.ToLower(strings.TrimSpace(base))
	for _, suffix := range []string{
		".gateway.networking.k8s.io",
		".networking.gke.io",
		".resource.k8s.io",
		".kueue.x-k8s.io",
		".jobset.x-k8s.io",
		".leaderworkerset.x-k8s.io",
		".autoscaling.x-k8s.io",
		".inference.networking.k8s.io",
		".inference.networking.x-k8s.io",
	} {
		if trimmed, ok := strings.CutSuffix(key, suffix); ok {
			key = trimmed
			break
		}
	}
	if key == "flows" {
		return "Flows", false, true
	}
	if key != "" && !strings.ContainsAny(key, " \t") {
		disp := engine.ResourceDisplayName(engine.GVR{Resource: key})
		if cs, ok := legacyKnownResourceClusterScoped[disp]; ok {
			return disp, cs, true
		}
	}
	return strings.TrimSpace(base), false, false
}

// FormatTruncationSubtitle builds the standard bounded-list truncation disclosure hint.
func FormatTruncationSubtitle(itemCount int) string {
	if itemCount > 0 {
		return fmt.Sprintf("showing %d+ items — narrow namespace or filter", itemCount)
	}
	return "showing truncated items — narrow namespace or filter"
}

func viewHasTruncationNotice(s string) bool {
	lower := strings.ToLower(s)
	return strings.Contains(lower, "narrow namespace") ||
		strings.Contains(lower, "truncated") ||
		(strings.Contains(lower, "showing ") && strings.Contains(lower, "+ items"))
}

func renderViewHeader(view *engine.ViewSpec, framed bool, theme Theme, width int) []SelectableLine {
	return renderViewHeaderWithState(view, CanvasState{Framed: framed}, theme, width)
}

func renderViewHeaderWithState(view *engine.ViewSpec, state CanvasState, theme Theme, width int) []SelectableLine {
	var lines []SelectableLine
	if !state.Framed {
		title := SanitizeInline(view.Title)
		if title == "" {
			title = "kais view"
		}
		lines = append(lines, SelectableLine{
			Styled:   styleTitle(theme).Render(fitPlainCell(title, width)),
			WrapJoin: WrapJoinNewline,
		})
	}
	sub := strings.TrimSpace(SanitizeInline(view.Subtitle))
	truncHint := ""
	if state.Truncated && !viewHasTruncationNotice(sub) {
		count := state.TruncatedCount
		if count <= 0 {
			count = len(view.Rows)
		}
		truncHint = FormatTruncationSubtitle(count)
	} else if !viewHasTruncationNotice(sub) {
		for _, w := range view.Warnings {
			cleanW := strings.TrimSpace(SanitizeInline(w))
			if viewHasTruncationNotice(cleanW) {
				truncHint = cleanW
				break
			}
		}
	}
	if truncHint != "" {
		if sub != "" {
			sub = sub + " | " + truncHint
		} else {
			sub = truncHint
		}
	}
	if sub != "" {
		subStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Palette().MutedFg))
		if state.Truncated || truncHint != "" || viewHasTruncationNotice(sub) {
			subStyle = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true)
		}
		lines = append(lines, SelectableLine{
			Styled:   subStyle.Render(fitPlainCell(sub, width)),
			WrapJoin: WrapJoinNewline,
		})
	}
	return lines
}

func styleTitle(theme Theme) lipgloss.Style {
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(theme.TitleFg)).
		Background(lipgloss.Color(theme.TitleBg)).
		Bold(true)
}

func canvasNewlineSelectableLines(lines []string) []SelectableLine {
	if len(lines) == 0 {
		return nil
	}
	out := make([]SelectableLine, len(lines))
	for i, l := range lines {
		out[i] = SelectableLine{Styled: l, WrapJoin: WrapJoinNewline}
	}
	return out
}

func clipSelectableLines(lines []SelectableLine, width, height int) ([]SelectableLine, string) {
	if width <= 0 || height <= 0 || len(lines) == 0 {
		return nil, ""
	}
	limit := min(len(lines), height)
	out := make([]SelectableLine, limit)
	rendered := make([]string, limit)
	for i := range limit {
		clipped := clipToWidth(lines[i].Styled, width)
		out[i] = SelectableLine{
			Styled:         clipped,
			WrapJoin:       lines[i].WrapJoin,
			ContPrefixCols: lines[i].ContPrefixCols,
		}
		rendered[i] = clipped
	}
	return out, strings.Join(rendered, "\n")
}

func viewportSliceSelectable(lines []SelectableLine, scrollOffset, height int) ([]SelectableLine, int) {
	total := len(lines)
	if total == 0 || height <= 0 {
		return nil, total
	}
	maxOffset := max(total-height, 0)
	off := min(max(scrollOffset, 0), maxOffset)
	end := min(off+height, total)
	return lines[off:end], total
}

func renderScrollableCanvas(headerLines, bodyLines []SelectableLine, scrollOffset int, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	total := len(bodyLines)
	if len(headerLines) >= height {
		sel, content := clipSelectableLines(headerLines, width, height)
		return sel, RenderResult{
			Content:    content,
			TotalLines: total,
		}
	}
	bodyH := height - len(headerLines)
	visible, total := viewportSliceSelectable(bodyLines, scrollOffset, bodyH)
	all := make([]SelectableLine, 0, len(headerLines)+len(visible))
	all = append(all, headerLines...)
	fgStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
	for i, line := range visible {
		styled := line.Styled
		if !strings.ContainsRune(styled, '\x1b') {
			styled = fgStyle.Render(styled)
		}
		wj := line.WrapJoin
		if i == 0 {
			wj = WrapJoinNewline
		}
		all = append(all, SelectableLine{
			Styled:         styled,
			WrapJoin:       wj,
			ContPrefixCols: line.ContPrefixCols,
		})
	}
	sel, content := clipSelectableLines(all, width, height)
	return sel, RenderResult{
		Content:    content,
		TotalLines: total,
		MaxScroll:  max(total-bodyH, 0),
	}
}

func wrapAndStyleLinesWithMeta(text string, width int, noWrap bool, style lipgloss.Style) []SelectableLine {
	lines := wrapOrSplitLinesWithMeta(text, width, noWrap)
	for i := range lines {
		lines[i].Styled = style.Render(lines[i].Styled)
	}
	return lines
}

func wrapOrSplitLinesWithMeta(text string, width int, noWrap bool) []SelectableLine {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if noWrap {
		if width <= 0 {
			return nil
		}
		return canvasNewlineSelectableLines(strings.Split(normalized, "\n"))
	}
	return wrapTextPreserveIndentWithMeta(normalized, width)
}

func wrapTextPreserveIndent(text string, width int) []string {
	meta := wrapTextPreserveIndentWithMeta(text, width)
	if len(meta) == 0 {
		return nil
	}
	out := make([]string, len(meta))
	for i, l := range meta {
		out[i] = l.Styled
	}
	return out
}

func wrapTextPreserveIndentWithMeta(text string, width int) []SelectableLine {
	normalized := strings.ReplaceAll(text, "\r\n", "\n")
	if width <= 0 {
		return nil
	}
	paragraphs := strings.Split(normalized, "\n")
	out := make([]SelectableLine, 0, len(paragraphs))
	for _, rawLine := range paragraphs {
		if rawLine == "" {
			out = append(out, SelectableLine{Styled: "", WrapJoin: WrapJoinNewline})
			continue
		}
		if lipgloss.Width(rawLine) <= width {
			out = append(out, SelectableLine{Styled: rawLine, WrapJoin: WrapJoinNewline})
			continue
		}

		indentEnd := 0
		for indentEnd < len(rawLine) && rawLine[indentEnd] == ' ' {
			indentEnd++
		}
		if indentEnd == len(rawLine) {
			out = append(out, SelectableLine{Styled: "", WrapJoin: WrapJoinNewline})
			continue
		}
		indent := rawLine[:indentEnd]
		if lipgloss.Width(indent) >= width {
			indent = ""
		}
		contIndent := indent
		if maxContIndent := width / 3; len(contIndent) > maxContIndent {
			contIndent = contIndent[:maxContIndent]
		}
		contW := lipgloss.Width(contIndent)

		words := strings.Fields(rawLine[indentEnd:])
		if len(words) == 0 {
			out = append(out, SelectableLine{Styled: "", WrapJoin: WrapJoinNewline})
			continue
		}

		cur := indent
		curW := lipgloss.Width(cur)
		curJoin := WrapJoinNewline
		curPrefixCols := 0
		hasWord := false
		for _, w := range words {
			ww := lipgloss.Width(w)
			if hasWord {
				if curW+1+ww <= width {
					cur += " " + w
					curW += 1 + ww
					continue
				}
				out = append(out, SelectableLine{Styled: cur, WrapJoin: curJoin, ContPrefixCols: curPrefixCols})
				cur = contIndent
				curW = contW
				curJoin = WrapJoinSpace
				curPrefixCols = contW
				hasWord = false
			}
			if curW+ww <= width {
				cur += w
				curW += ww
				hasWord = true
				continue
			}

			rem := w
			for rem != "" {
				avail := width - curW
				if avail <= 0 {
					if hasWord {
						out = append(out, SelectableLine{Styled: cur, WrapJoin: curJoin, ContPrefixCols: curPrefixCols})
					}
					cur = contIndent
					curW = contW
					curJoin = WrapJoinHard
					curPrefixCols = contW
					avail = width - curW
					hasWord = false
				}
				head, rest, headW := takeWidthPrefix(rem, avail)
				if head == "" && curW > 0 {
					if hasWord {
						out = append(out, SelectableLine{Styled: cur, WrapJoin: curJoin, ContPrefixCols: curPrefixCols})
						curJoin = WrapJoinHard
					}
					cur = ""
					curW = 0
					curPrefixCols = 0
					head, rest, headW = takeWidthPrefix(rem, width)
				}
				if head == "" {
					// Single wide rune (e.g. CJK on width==1); emit one rune so loop always advances.
					for _, r := range rem {
						head = string(r)
						rest = rem[len(head):]
						headW = lipgloss.Width(head)
						break
					}
				}
				cur += head
				curW += headW
				hasWord = true
				rem = rest
				if rem != "" {
					out = append(out, SelectableLine{Styled: cur, WrapJoin: curJoin, ContPrefixCols: curPrefixCols})
					cur = contIndent
					curW = contW
					curJoin = WrapJoinHard
					curPrefixCols = contW
					hasWord = false
				}
			}
		}
		if hasWord {
			out = append(out, SelectableLine{Styled: cur, WrapJoin: curJoin, ContPrefixCols: curPrefixCols})
		}
	}
	return out
}

func takeWidthPrefix(s string, maxW int) (head string, rest string, width int) {
	if maxW <= 0 || s == "" {
		return "", s, 0
	}
	cut := 0
	for i, r := range s {
		rw := lipgloss.Width(string(r))
		if width+rw > maxW {
			break
		}
		width += rw
		cut = i + len(string(r))
	}
	if cut == 0 {
		return "", s, 0
	}
	return s[:cut], s[cut:], width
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

func fitRightAlignedCell(s string, width int) string {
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
		return strings.Repeat(" ", width-w) + clean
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

func renderColoredBar(pct float64, barWidth int, fillColor string, theme Theme) string {
	if barWidth <= 0 {
		return ""
	}
	clamped := min(max(pct, 0), 100)
	filled := int((clamped / 100.0) * float64(barWidth))
	filled = min(max(filled, 0), barWidth)
	fill := lipgloss.NewStyle().Foreground(lipgloss.Color(fillColor)).Render(strings.Repeat("█", filled))
	empty := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Palette().SubtleFg)).Render(strings.Repeat("░", barWidth-filled))
	return fill + empty
}

func nonEmpty(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

func extractCanvasDefaultCopy(view *engine.ViewSpec, cursor int, filter string) (string, string) {
	if view == nil {
		return "", "No active view to copy"
	}
	switch view.Kind {
	case engine.ViewDynamicTable:
		sub := ClassifyDynamicTable(view)
		if sub == TableSubModeDetailYAML {
			if text := extractDetailYAMLCopy(view); text != "" {
				return text, ""
			}
			return "", "Nothing to copy"
		}
		filtered, _ := FilterTableRowsWithColumns(view.Columns, view.Rows, filter)
		if len(filtered) == 0 {
			return "", "No table row selected to copy"
		}
		row := filtered[clampIndex(cursor, len(filtered))]
		if id := extractTableRowDefaultID(view.Columns, row, sub); id != "" {
			return id, ""
		}
		return "", "No table row selected to copy"
	case engine.ViewLogAnomaly:
		if view.Tier == engine.TierLocalFast {
			if tail := strings.TrimRight(SanitizeMultiline(view.Narrative), "\n"); strings.TrimSpace(tail) != "" {
				return tail, ""
			}
		}
		if text := extractLogAnomalyMetricsCopy(view.LogAnomalies); text != "" {
			return text, ""
		}
		return "", "Nothing to copy"
	case engine.ViewPerformanceCanvas:
		if text := extractPerformanceCopy(view.Performance); text != "" {
			return text, ""
		}
		return "", "Nothing to copy"
	case engine.ViewTopologyGraph:
		if text := extractTopologyDefaultCopy(view.Graph, cursor); text != "" {
			return text, ""
		}
		return "", "Nothing to copy"
	case engine.ViewDiffConfirmation:
		if view.DiffPreview != nil {
			if diffText := strings.TrimRight(SanitizeMultiline(view.DiffPreview.UnifiedDiff), "\n"); strings.TrimSpace(diffText) != "" {
				return diffText, ""
			}
		}
		if meta := extractDiffMetadataCopy(view); meta != "" {
			return meta, ""
		}
		return "", "Nothing to copy"
	default:
		return "", "Nothing to copy"
	}
}

func extractCanvasViewCopy(view *engine.ViewSpec, filter string) (string, string) {
	if view == nil {
		return "", "No active view to copy"
	}
	switch view.Kind {
	case engine.ViewDynamicTable:
		if ClassifyDynamicTable(view) == TableSubModeDetailYAML {
			if text := extractDetailYAMLCopy(view); text != "" {
				return text, ""
			}
			return "", "Nothing to copy"
		}
		if text := extractDynamicTableViewCopy(view, filter); text != "" {
			return text, ""
		}
		return "", "Nothing to copy"
	case engine.ViewLogAnomaly:
		var parts []string
		if metrics := extractLogAnomalyMetricsCopy(view.LogAnomalies); metrics != "" {
			parts = append(parts, metrics)
		}
		if view.Tier == engine.TierLocalFast {
			if tail := strings.TrimRight(SanitizeMultiline(view.Narrative), "\n"); strings.TrimSpace(tail) != "" {
				if len(parts) > 0 {
					parts = append(parts, "", "Scrubbed Log Tail:", tail)
				} else {
					parts = append(parts, tail)
				}
			}
		}
		if len(parts) == 0 {
			return "", "Nothing to copy"
		}
		return strings.Join(parts, "\n"), ""
	case engine.ViewPerformanceCanvas:
		if text := extractPerformanceCopy(view.Performance); text != "" {
			return text, ""
		}
		return "", "Nothing to copy"
	case engine.ViewTopologyGraph:
		if text := extractTopologyViewCopy(view); text != "" {
			return text, ""
		}
		return "", "Nothing to copy"
	case engine.ViewDiffConfirmation:
		if text := extractDiffViewCopy(view); text != "" {
			return text, ""
		}
		return "", "Nothing to copy"
	default:
		return "", "Nothing to copy"
	}
}

func extractTableRowDefaultID(cols []engine.TableColumn, row engine.TableRow, sub TableSubMode) string {
	cleanVal := func(s string) string {
		v := strings.TrimSpace(SanitizeInline(s))
		if v == "" || v == "-" {
			return ""
		}
		return v
	}

	switch sub {
	case TableSubModeContextList:
		if v := cleanVal(row.ID); v != "" {
			return v
		}
		if len(row.Cells) >= 2 {
			if v := cleanVal(row.Cells[1]); v != "" {
				return v
			}
		}
	case TableSubModeModelList:
		if len(row.Cells) >= 2 {
			if v := cleanVal(row.Cells[1]); v != "" {
				return v
			}
		}
		if _, p, ok := strings.Cut(row.ID, ":"); ok {
			if v := cleanVal(p); v != "" {
				return v
			}
		}
		if v := cleanVal(row.ID); v != "" {
			return v
		}
	case TableSubModePolicyList:
		if v := cleanVal(row.ID); v != "" {
			return v
		}
		if len(row.Cells) >= 2 {
			if v := cleanVal(row.Cells[1]); v != "" {
				return v
			}
		}
	case TableSubModeSkillList:
		if v := cleanVal(row.ID); v != "" {
			return v
		}
		if len(row.Cells) >= 1 {
			if v := cleanVal(row.Cells[0]); v != "" {
				return v
			}
		}
	case TableSubModeSessionList:
		if v := cleanVal(row.ID); v != "" {
			return v
		}
		if len(row.Cells) >= 2 {
			if v := cleanVal(row.Cells[1]); v != "" {
				return v
			}
		}
	case TableSubModeContainerList:
		if v := cleanVal(row.ID); v != "" {
			return v
		}
		for i, col := range cols {
			if strings.EqualFold(strings.TrimSpace(col.Name), "NAME") && i < len(row.Cells) {
				if v := cleanVal(row.Cells[i]); v != "" {
					return v
				}
			}
		}
	case TableSubModePortForwardList:
		for i, col := range cols {
			if strings.EqualFold(strings.TrimSpace(col.Name), "LOCAL") && i < len(row.Cells) {
				if v := cleanVal(row.Cells[i]); v != "" {
					return v
				}
			}
		}
		if v := cleanVal(row.ID); v != "" {
			return v
		}
	case TableSubModeHelmList, TableSubModeHelmHistory:
		if v := cleanVal(row.ID); v != "" {
			return v
		}
		if row.Ref != nil && strings.TrimSpace(row.Ref.Name) != "" {
			return cleanVal(row.Ref.FQN())
		}
	default:
		// Guard non-nil Ref with empty Name (e.g. FormatHealthView cluster findings, I-7a).
		if row.Ref != nil && strings.TrimSpace(row.Ref.Name) != "" {
			name := strings.TrimSpace(SanitizeInline(row.Ref.Name))
			ns := strings.TrimSpace(SanitizeInline(row.Ref.Namespace))
			if ns != "" {
				return ns + "/" + name
			}
			return name
		}
		for i, col := range cols {
			if strings.EqualFold(strings.TrimSpace(col.Name), "NAME") && i < len(row.Cells) {
				if v := cleanVal(row.Cells[i]); v != "" {
					return v
				}
			}
		}
		if v := cleanVal(row.ID); v != "" {
			return v
		}
	}

	for _, cell := range row.Cells {
		if v := cleanVal(cell); v != "" {
			return v
		}
	}
	return ""
}

func extractDetailYAMLCopy(view *engine.ViewSpec) string {
	var lines []string
	if len(view.Rows) > 0 {
		lines = append(lines, "Summary:")
		for _, row := range view.Rows {
			field := ""
			value := ""
			if len(row.Cells) > 0 {
				field = SanitizeInline(row.Cells[0])
			}
			if len(row.Cells) > 1 {
				value = SanitizeInline(strings.Join(row.Cells[1:], " "))
			}
			if strings.TrimSpace(field) == "" && strings.TrimSpace(value) == "" {
				continue
			}
			lines = append(lines, fmt.Sprintf("  %s: %s", field, value))
		}
	}
	if narr := strings.TrimRight(SanitizeMultiline(view.Narrative), "\n"); strings.TrimSpace(narr) != "" {
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, narr)
	}
	out := strings.TrimRight(strings.Join(lines, "\n"), " \n")
	if strings.TrimSpace(out) == "" {
		return ""
	}
	return out
}

func extractDynamicTableViewCopy(view *engine.ViewSpec, filter string) string {
	filtered, _ := FilterTableRowsWithColumns(view.Columns, view.Rows, filter)
	cols := view.Columns
	if len(cols) == 0 && len(filtered) > 0 {
		cols = make([]engine.TableColumn, len(filtered[0].Cells))
		for i := range filtered[0].Cells {
			cols[i] = engine.TableColumn{Name: fmt.Sprintf("COL%d", i+1)}
		}
	}
	if len(cols) == 0 && len(filtered) == 0 {
		return ""
	}

	n := len(cols)
	widths := make([]int, n)
	headers := make([]string, n)
	for i, c := range cols {
		h := SanitizeInline(c.Name)
		headers[i] = h
		widths[i] = lipgloss.Width(h)
	}
	cleanRows := make([][]string, len(filtered))
	for rIdx, row := range filtered {
		cells := make([]string, n)
		for cIdx := range n {
			if cIdx < len(row.Cells) {
				val := SanitizeInline(row.Cells[cIdx])
				cells[cIdx] = val
				if w := lipgloss.Width(val); w > widths[cIdx] {
					widths[cIdx] = w
				}
			}
		}
		cleanRows[rIdx] = cells
	}

	formatRow := func(cells []string) string {
		var b strings.Builder
		for i, cell := range cells {
			if i > 0 {
				b.WriteString("  ")
			}
			b.WriteString(cell)
			if i < len(cells)-1 {
				if pad := widths[i] - lipgloss.Width(cell); pad > 0 {
					b.WriteString(strings.Repeat(" ", pad))
				}
			}
		}
		return strings.TrimRight(b.String(), " ")
	}

	lines := make([]string, 0, 1+len(cleanRows))
	lines = append(lines, formatRow(headers))
	for _, row := range cleanRows {
		lines = append(lines, formatRow(row))
	}
	return strings.Join(lines, "\n")
}

func extractLogAnomalyMetricsCopy(rep *engine.LogAnomalyReport) string {
	if rep == nil {
		return ""
	}
	lines := []string{
		fmt.Sprintf("Target: %s | Total: %d | Errors: %d (%.1f/min) | p50=%.1fms p95=%.1fms p99=%.1fms",
			SanitizeInline(rep.Target.FQN()), rep.TotalLines, rep.ErrorLines, rep.ErrorRatePerMin,
			rep.P50Ms, rep.P95Ms, rep.P99Ms),
	}
	for _, cl := range rep.Clusters {
		lines = append(lines, fmt.Sprintf("[%s x%d] %s", SanitizeInline(cl.Level), cl.Count, SanitizeInline(cl.Signature)))
		if sample := strings.TrimSpace(SanitizeInline(cl.SampleLine)); sample != "" {
			lines = append(lines, "  sample: "+sample)
		}
	}
	return strings.Join(lines, "\n")
}

func extractPerformanceCopy(p *engine.AppPerformanceReport) string {
	if p == nil {
		return ""
	}
	var lines []string
	if fqn := strings.TrimSpace(SanitizeInline(p.Target.FQN())); fqn != "" {
		lines = append(lines, "Target: "+fqn)
	}
	if len(p.DegradedSources) > 0 {
		cleaned := make([]string, 0, len(p.DegradedSources))
		for _, src := range p.DegradedSources {
			if s := strings.TrimSpace(SanitizeInline(src)); s != "" {
				cleaned = append(cleaned, s)
			}
		}
		if len(cleaned) > 0 {
			lines = append(lines, "Degraded Sources: "+strings.Join(cleaned, ", "))
		}
	}
	cfsVal := fmt.Sprintf("%.1f%%", p.CFSThrottlePct)
	if p.CFSDataUnavailable {
		cfsVal = "n/a"
	}
	lines = append(lines, fmt.Sprintf("CFS Throttling: %s | Restart Velocity: %.1f/hr", cfsVal, p.RestartVelocityPerHr))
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
		lines = append(lines, "Exit Codes: "+strings.Join(parts, "  "))
	}
	memVal := fmt.Sprintf("%.1f%%", p.MemoryHeadroomPct)
	if p.MemoryHeadroomUnavailable {
		memVal = "n/a"
	}
	lines = append(lines, fmt.Sprintf("Memory Headroom: %s | OOMKills (24h): %d | Endpoints: %d/%d ready",
		memVal, p.OOMCount24h, p.ReadyEndpoints, p.TotalEndpoints))

	hpaStr := "HPA: none"
	if p.HPAMaxReplicas > 0 {
		hpaStr = fmt.Sprintf("HPA: %d/%d (%.1f%%)", p.HPACurrentReplicas, p.HPAMaxReplicas, p.HPASaturationPct)
	}
	pdbStr := "PDB: none"
	if p.HasPDB {
		pdbStr = fmt.Sprintf("PDB: disruptions allowed %d", p.PDBDisruptionsAllowed)
	}
	lines = append(lines, fmt.Sprintf("%s | %s | Ingress healthy: %t", hpaStr, pdbStr, p.IngressBackendsHealthy))
	lines = append(lines, fmt.Sprintf("Error Rate: %.1f/min | p50=%.1fms p95=%.1fms p99=%.1fms | Probes: %d/%d",
		p.LogErrorRatePerMin, p.LatencyP50Ms, p.LatencyP95Ms, p.LatencyP99Ms, p.ReadinessFailures, p.LivenessFailures))

	if sig := p.NetworkSignals; sig != nil {
		if !sig.Available {
			reason := SanitizeInline(nonEmpty(sig.DegradedReason, "DPv2 metrics disabled or RBAC denied"))
			lines = append(lines, "DPv2 / eBPF Signals: unavailable ("+reason+")")
		} else {
			topDrop := "none"
			if len(sig.TopDropReasons) > 0 && strings.TrimSpace(sig.TopDropReasons[0].Reason) != "" {
				topDrop = SanitizeInline(sig.TopDropReasons[0].Reason)
			}
			dnsText := "DNS: n/a (L7 off)"
			if sig.DNSAvailable {
				dnsText = fmt.Sprintf("DNS err: %.2f/s", sig.DNSErrorRatePerS)
			}
			httpText := "HTTP: n/a (L7 off)"
			if sig.HTTPL7Available {
				httpText = fmt.Sprintf("HTTP 5xx: %.2f/s p95=%.0fms", sig.HTTP5xxRatePerS, sig.HTTPP95Ms)
			}
			lines = append(lines, fmt.Sprintf("DPv2 / eBPF Signals: Drops=%.2f/s (%s) | TCP RST=%.2f/s | Flows E/I=%.1f/%.1f/s | CT=%.1f%% | anetd=%d/%d | %s | %s",
				sig.DropRatePerS, topDrop, sig.TCPRSTRatePerS,
				sig.EgressFlowsPerS, sig.IngressFlowsPerS, sig.ConntrackUsagePct,
				sig.HealthyAnetdPods, sig.TotalAnetdPods, dnsText, httpText))
		}
	}

	if hasPerformanceAccelSignals(p) {
		if accelLines, _ := buildPerformanceAccelLines(p.AcceleratorSignals, p.AILogSignals); len(accelLines) > 0 {
			lines = append(lines, "AI Accelerator Signals: "+strings.Join(accelLines, " | "))
		}
	}

	if summary := strings.TrimRight(SanitizeMultiline(p.Summary), "\n"); strings.TrimSpace(summary) != "" {
		lines = append(lines, "", "Summary:", summary)
	}
	if len(p.LogSamples) > 0 {
		lines = append(lines, "", "Log Samples:")
		for _, sample := range p.LogSamples {
			lines = append(lines, "  "+SanitizeInline(sample))
		}
	}
	return strings.Join(lines, "\n")
}

func extractTopologyDefaultCopy(g *engine.BlastRadiusView, cursor int) string {
	if g == nil {
		return ""
	}
	if len(g.Nodes) > 0 {
		n := g.Nodes[clampIndex(cursor, len(g.Nodes))]
		if name := strings.TrimSpace(SanitizeInline(n.Ref.Name)); name != "" {
			if ns := strings.TrimSpace(SanitizeInline(n.Ref.Namespace)); ns != "" {
				return ns + "/" + name
			}
			return name
		}
		if id := strings.TrimSpace(SanitizeInline(n.ID)); id != "" {
			return id
		}
	}
	return strings.TrimSpace(SanitizeInline(g.Root.FQN()))
}

func extractTopologyViewCopy(view *engine.ViewSpec) string {
	g := view.Graph
	if g == nil {
		return ""
	}
	rootFQN := nonEmpty(SanitizeInline(g.Root.FQN()), "unknown")
	lines := []string{
		fmt.Sprintf("Direction: %s | Root: %s | Nodes: %d | Edges: %d | Affected: %d | PDB Blockers: %d",
			nonEmpty(SanitizeInline(g.Direction), "top-down"),
			rootFQN, len(g.Nodes), len(g.Edges), len(g.Affected), len(g.PDBBlockers)),
	}
	if len(g.PDBBlockers) > 0 {
		lines = append(lines, "PDB Blockers:")
		for _, b := range g.PDBBlockers {
			lines = append(lines, "  - "+SanitizeInline(b.FQN()))
		}
	}
	if len(g.Nodes) > 0 {
		lines = append(lines, "Nodes:")
		for _, n := range g.Nodes {
			var badges []string
			if n.Missing {
				badges = append(badges, "[MISSING]")
			}
			if n.ZeroEndpoints {
				badges = append(badges, "[0 ENDPOINTS]")
			}
			if st := strings.TrimSpace(SanitizeInline(n.Status)); st != "" {
				badges = append(badges, "("+st+")")
			}
			entry := strings.TrimSpace(fmt.Sprintf("%s %s", SanitizeInline(n.ID), SanitizeInline(n.Ref.FQN())))
			if len(badges) > 0 {
				entry += " " + strings.Join(badges, " ")
			}
			lines = append(lines, "  "+entry)
		}
	}
	if len(g.Edges) > 0 {
		lines = append(lines, "Edges:")
		for _, e := range g.Edges {
			edge := fmt.Sprintf("  %s --[%s]--> %s", SanitizeInline(e.From), SanitizeInline(e.Relation), SanitizeInline(e.To))
			if e.Broken {
				edge += " [BROKEN]"
			}
			lines = append(lines, edge)
		}
	}
	if len(g.Affected) > 0 {
		lines = append(lines, "Affected Resources:")
		for _, ref := range g.Affected {
			lines = append(lines, "  - "+SanitizeInline(ref.FQN()))
		}
	}
	if len(view.Rows) > 0 {
		lines = append(lines, "Prioritized Findings:")
		for _, r := range view.Rows {
			sev := strings.ToUpper(nonEmpty(string(r.Severity), "info"))
			lines = append(lines, fmt.Sprintf("  [%s] %s", sev, SanitizeInline(strings.Join(r.Cells, " | "))))
		}
	}
	return strings.Join(lines, "\n")
}

func extractDiffMetadataCopy(view *engine.ViewSpec) string {
	if view == nil {
		return ""
	}
	var lines []string
	if outcome := strings.TrimSpace(SanitizeInline(view.ConfirmOutcome)); outcome != "" {
		line := "Outcome: " + strings.ToUpper(strings.ReplaceAll(outcome, "-", " "))
		if aid := strings.TrimSpace(SanitizeInline(view.AuditID)); aid != "" {
			line += " | Audit ID: " + aid
		}
		lines = append(lines, line)
	} else if aid := strings.TrimSpace(SanitizeInline(view.AuditID)); aid != "" {
		lines = append(lines, "Audit ID: "+aid)
	}
	if pc := view.PendingConfirmation; pc != nil {
		if hint := strings.TrimSpace(SanitizeInline(pc.Hint)); hint != "" {
			lines = append(lines, "Summary: "+hint)
		}
		switch engine.NormalizeConfirmationKind(pc.Kind) {
		case engine.ConfirmKindLocalCommand:
			if cmd := strings.TrimSpace(SanitizeInline(pc.CommandPreview)); cmd != "" {
				lines = append(lines, "Command: "+cmd)
			}
			if pc.TimeoutSeconds > 0 {
				lines = append(lines, fmt.Sprintf("Timeout: %ds", pc.TimeoutSeconds))
			}
		case engine.ConfirmKindMCPCall:
			if pc.MCPServer != "" || pc.MCPTool != "" {
				lines = append(lines, fmt.Sprintf("MCP Tool: %s/%s", SanitizeInline(pc.MCPServer), SanitizeInline(pc.MCPTool)))
			}
			if pc.MCPEndpoint != "" {
				lines = append(lines, "Endpoint: "+SanitizeInline(pc.MCPEndpoint))
			}
			if pc.GCPProject != "" {
				lines = append(lines, "Project: "+SanitizeInline(pc.GCPProject))
			}
			if args := strings.TrimSpace(SanitizeMultiline(pc.ArgsSummary)); args != "" {
				lines = append(lines, "Args: "+args)
			}
		}
	}
	if dp := view.DiffPreview; dp != nil {
		if fqn := strings.TrimSpace(SanitizeInline(dp.Target.FQN())); fqn != "" {
			lines = append(lines, "Target: "+fqn)
		}
		if rv := strings.TrimSpace(SanitizeInline(dp.ResourceVersion)); rv != "" {
			lines = append(lines, "ResourceVersion: "+rv)
		}
		if pt := strings.TrimSpace(SanitizeInline(string(dp.PatchType))); pt != "" {
			lines = append(lines, fmt.Sprintf("PatchType: %s | DryRunPassed: %t", pt, dp.DryRunPassed))
		}
	}
	if warnings := diffPDBWarnings(view); len(warnings) > 0 {
		lines = append(lines, "PDB Warnings:")
		for _, w := range warnings {
			lines = append(lines, "  ! "+SanitizeInline(w))
		}
	}
	if r := view.Rollout; r != nil {
		stateLabel := strings.ToUpper(nonEmpty(SanitizeInline(r.State), "unknown"))
		lines = append(lines, "Rollout: "+stateLabel)
		if r.DesiredReplicas > 0 || r.ReadyReplicas > 0 || r.AvailableReplicas > 0 {
			lines = append(lines, fmt.Sprintf("  Replicas: %d/%d ready, %d/%d available (updated %d)",
				r.ReadyReplicas, r.DesiredReplicas, r.AvailableReplicas, r.DesiredReplicas, r.UpdatedReplicas))
		}
		if msg := strings.TrimSpace(SanitizeInline(r.Message)); msg != "" {
			lines = append(lines, "  Detail: "+msg)
		}
	}
	return strings.Join(lines, "\n")
}

func extractDiffViewCopy(view *engine.ViewSpec) string {
	var parts []string
	if meta := extractDiffMetadataCopy(view); meta != "" {
		parts = append(parts, meta)
	}
	if view.DiffPreview != nil {
		if diffText := strings.TrimRight(SanitizeMultiline(view.DiffPreview.UnifiedDiff), "\n"); strings.TrimSpace(diffText) != "" {
			if len(parts) > 0 {
				parts = append(parts, "", "Unified Diff:", diffText)
			} else {
				parts = append(parts, diffText)
			}
		}
	} else if effectiveConfirmKind(view) != engine.ConfirmKindPatch {
		if narr := strings.TrimSpace(SanitizeMultiline(view.Narrative)); narr != "" {
			if len(parts) > 0 {
				parts = append(parts, "", narr)
			} else {
				parts = append(parts, narr)
			}
		}
	}
	return strings.Join(parts, "\n")
}
