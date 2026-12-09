package tui

import (
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// HeaderRect describes a clickable zero-based terminal coordinate span on a single header row.
type HeaderRect struct {
	X int
	Y int
	W int
}

func (r HeaderRect) contains(x, y int) bool {
	return r.W > 0 && y == r.Y && x >= r.X && x < r.X+r.W
}

// HeaderLayoutInfo exposes pure clickable top-bar hit regions for Context, Policy, Kopilot, Router, and PortForwards.
type HeaderLayoutInfo struct {
	Context         HeaderRect
	HasContext      bool
	Policy          HeaderRect
	HasPolicy       bool
	Kopilot         HeaderRect
	HasKopilot      bool
	Router          HeaderRect
	HasRouter       bool
	PortForwards    HeaderRect
	HasPortForwards bool
}

type headerRenderSpec struct {
	lines  []string
	layout HeaderLayoutInfo
}

// HeaderLayout computes the pure clickable header hitboxes for ws within a width x height viewport.
func HeaderLayout(ws engine.WorkspaceState, width, height int) HeaderLayoutInfo {
	if width <= 0 || height <= 0 {
		return HeaderLayoutInfo{}
	}
	return buildHeaderSpec(ws, DefaultVersion, engine.RedactionSafeProjection, "", 0, DefaultTheme(), width, height).layout
}

func buildHeaderSpec(
	ws engine.WorkspaceState,
	version string,
	redMode engine.RedactionMode,
	pathText string,
	activePF int,
	theme Theme,
	width, height int,
) headerRenderSpec {
	if width <= 0 || height <= 0 {
		return headerRenderSpec{}
	}
	pal := theme.Palette()
	barBg := lipgloss.Color(pal.BadgeBg)
	ctxName := nonEmpty(SanitizeInline(ws.ClusterContext), "none")
	serverVer := nonEmpty(SanitizeInline(ws.ServerVersion), "unknown")
	pathVal := nonEmpty(SanitizeInline(pathText), ":po")
	kopModel := nonEmpty(SanitizeInline(ws.ActiveKopilotModel), "unconfigured")
	rtrModel := nonEmpty(SanitizeInline(ws.ActiveRouterModel), "off")
	modeColor, s2Color := headerStatusColorsFor(ws.PolicyMode, kopModel, theme, pal)
	verStr := nonEmpty(SanitizeInline(version), DefaultVersion)

	if width < 96 || height < 16 {
		return buildCompactHeaderSpec(ctxName, serverVer, pathVal, ws.PolicyMode, kopModel, rtrModel, verStr, modeColor, s2Color, activePF, theme, pal, width, height)
	}

	logoLines, logoW := renderKaisHeaderLogo(theme, verStr, pal.BadgeBg)
	midSep := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(barBg).Render(" │ ")
	leftW := max(width-logoW-3, 12)
	const gapW = 2
	colGap := lipgloss.NewStyle().Background(barBg).Render("  ")

	col2Cap := 36
	compactCol2 := false
	if width < 110 {
		col2Cap = 28
		compactCol2 = true
	}
	col2W := min(col2Cap, max(leftW/2, 14))
	col1W := max(leftW-col2W-gapW, 8)
	col2X := col1W + gapW

	ctxVal := middleTruncatePlain(ctxName, max(col1W-len("Context: "), 4))
	pfPlain := ""
	pfReserve := 0
	if activePF > 0 {
		pfPlain = fmt.Sprintf("PF:%d", activePF)
		pfReserve = lipgloss.Width(pfPlain) + 2
	}
	verVal := clipWithEllipsis(serverVer, max(col1W-len("K8s Rev: ")-pfReserve, 4))
	pathValFit := clipWithEllipsis(pathVal, max(col1W-len("Path: "), 4))

	polLabel := formatPolicyHeaderSegment(ws.PolicyMode, redMode, compactCol2)
	kopLabel := "Kopilot: " + kopModel
	rtrLabel := "Router: " + rtrModel

	c1Row0 := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(barBg).Bold(true).Render("Context: " + ctxVal)
	verText := "K8s Rev: " + verVal
	c1Row1 := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(barBg).Render(verText)
	var pfRect HeaderRect
	var hasPF bool
	if pfPlain != "" {
		pfX := lipgloss.Width(verText) + 2
		pfStyled := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Background(barBg).Bold(true).Render(pfPlain)
		c1Row1 += lipgloss.NewStyle().Background(barBg).Render("  ") + pfStyled
		if pfX < col1W {
			pfRect = HeaderRect{X: pfX, Y: 1, W: min(lipgloss.Width(pfPlain), col1W-pfX)}
			hasPF = pfRect.W > 0
		}
	}
	c1Row2 := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(barBg).Render("Path: " + pathValFit)

	c2Row0 := lipgloss.NewStyle().Foreground(lipgloss.Color(modeColor)).Background(barBg).Bold(true).Render(clipWithEllipsis(polLabel, col2W))
	c2Row1 := lipgloss.NewStyle().Foreground(lipgloss.Color(s2Color)).Background(barBg).Bold(true).Render(clipWithEllipsis(kopLabel, col2W))
	c2Row2 := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(barBg).Render(clipWithEllipsis(rtrLabel, col2W))

	padBg := func(s string, targetW int) string {
		clipped := clipToWidth(s, targetW)
		if w := lipgloss.Width(clipped); w < targetW {
			clipped += lipgloss.NewStyle().Background(barBg).Render(strings.Repeat(" ", targetW-w))
		}
		return clipped
	}

	leftRows := [3]string{
		padBg(c1Row0, col1W) + colGap + padBg(c2Row0, col2W),
		padBg(c1Row1, col1W) + colGap + padBg(c2Row1, col2W),
		padBg(c1Row2, col1W) + colGap + padBg(c2Row2, col2W),
	}
	out := make([]string, 3)
	for i := range 3 {
		out[i] = clipToWidth(padBg(leftRows[i], leftW)+midSep+logoLines[i], width)
	}

	return headerRenderSpec{
		lines: out,
		layout: HeaderLayoutInfo{
			Context:         HeaderRect{X: 0, Y: 0, W: min(lipgloss.Width(c1Row0), col1W)},
			HasContext:      true,
			Policy:          HeaderRect{X: col2X, Y: 0, W: min(lipgloss.Width(c2Row0), col2W)},
			HasPolicy:       true,
			Kopilot:         HeaderRect{X: col2X, Y: 1, W: min(lipgloss.Width(c2Row1), col2W)},
			HasKopilot:      true,
			Router:          HeaderRect{X: col2X, Y: 2, W: min(lipgloss.Width(c2Row2), col2W)},
			HasRouter:       true,
			PortForwards:    pfRect,
			HasPortForwards: hasPF,
		},
	}
}

func buildCompactHeaderSpec(
	ctxName, serverVer, pathVal string,
	policyMode engine.PolicyMode,
	kopModel, rtrModel, verStr, modeColor, s2Color string,
	activePF int,
	theme Theme,
	pal Palette,
	width, height int,
) headerRenderSpec {
	barBg := lipgloss.Color(pal.BadgeBg)
	sepPlain := " │ "
	sep := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(barBg).Render(sepPlain)

	var rightBadge string
	rightW := 0
	if width >= 48 {
		badgeTxt := " " + verStr + " · " + BrandCredit + " "
		if activePF > 0 && height < 12 {
			badgeTxt = fmt.Sprintf(" PF:%d · %s ", activePF, verStr)
		}
		rightBadge = styleTitle(theme).Render(badgeTxt)
		rightW = lipgloss.Width(rightBadge)
	}
	availLeft := max(width-rightW, 0)

	var layout HeaderLayoutInfo
	polShort := shortPolicyName(policyMode)

	// Row 0 proportionally guarantees Context:, Policy:, Kopilot: visibility at W=80.
	ctxFull := "Context: " + ctxName
	polFull := "Policy: " + polShort
	kopFull := "Kopilot: " + kopModel

	var row0Parts []string
	var row0Rects []HeaderRect
	switch {
	case availLeft >= 48:
		const twoSeps = 6
		budget := max(availLeft-twoSeps, 12)
		pW := min(max(lipgloss.Width(polFull), 13), min(17, budget/3))
		rem := budget - pW
		kNat := lipgloss.Width(kopFull)
		cNat := lipgloss.Width(ctxFull)
		cW := min(cNat, max(rem/2, 12))
		kW := min(kNat, max(rem-cW, 12))
		if cW+kW < rem {
			extra := rem - (cW + kW)
			cAdd := min(max(cNat-cW, 0), extra)
			cW += cAdd
			kW += extra - cAdd
		} else if cW+kW > rem {
			cW = rem / 2
			kW = rem - cW
		}
		cTxt := clipWithEllipsis(ctxFull, cW)
		pTxt := clipWithEllipsis(polFull, pW)
		kTxt := clipWithEllipsis(kopFull, kW)
		row0Parts = []string{
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(barBg).Bold(true).Render(cTxt),
			lipgloss.NewStyle().Foreground(lipgloss.Color(modeColor)).Background(barBg).Bold(true).Render(pTxt),
			lipgloss.NewStyle().Foreground(lipgloss.Color(s2Color)).Background(barBg).Bold(true).Render(kTxt),
		}
		x := 0
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(cTxt)})
		x += lipgloss.Width(cTxt) + 3
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(pTxt)})
		x += lipgloss.Width(pTxt) + 3
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(kTxt)})
	case availLeft >= 24:
		budget := availLeft - 3
		pW := min(lipgloss.Width(polFull), max(budget/2, 9))
		cW := max(budget-pW, 8)
		cTxt := clipWithEllipsis(ctxFull, cW)
		pTxt := clipWithEllipsis(polFull, pW)
		row0Parts = []string{
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(barBg).Bold(true).Render(cTxt),
			lipgloss.NewStyle().Foreground(lipgloss.Color(modeColor)).Background(barBg).Bold(true).Render(pTxt),
		}
		x := 0
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(cTxt)})
		x += lipgloss.Width(cTxt) + 3
		row0Rects = append(row0Rects, HeaderRect{X: x, Y: 0, W: lipgloss.Width(pTxt)})
	default:
		cTxt := clipWithEllipsis(ctxFull, max(availLeft, 1))
		row0Parts = []string{
			lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Background(barBg).Bold(true).Render(cTxt),
		}
		if availLeft > 0 {
			row0Rects = append(row0Rects, HeaderRect{X: 0, Y: 0, W: lipgloss.Width(cTxt)})
		}
	}
	if len(row0Rects) >= 1 {
		layout.Context = row0Rects[0]
		layout.HasContext = layout.Context.W > 0
	}
	if len(row0Rects) >= 2 {
		layout.Policy = row0Rects[1]
		layout.HasPolicy = layout.Policy.W > 0
	}
	if len(row0Rects) >= 3 {
		layout.Kopilot = row0Rects[2]
		layout.HasKopilot = layout.Kopilot.W > 0
	}

	leftClipped := clipToWidth(strings.Join(row0Parts, sep), availLeft)
	if lw := lipgloss.Width(leftClipped); lw < availLeft {
		leftClipped += lipgloss.NewStyle().Background(barBg).Render(strings.Repeat(" ", availLeft-lw))
	}
	row0 := clipToWidth(leftClipped+rightBadge, width)

	lines := []string{row0}
	if height >= 12 {
		surfBg := lipgloss.Color(pal.SurfaceBg)
		sep2 := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.SubtleFg)).Background(surfBg).Render(sepPlain)
		kvText := "K8s Rev: " + serverVer
		ptText := "Path: " + pathVal
		rtText := "Router: " + rtrModel
		pfBadge := ""
		if activePF > 0 {
			pfBadge = fmt.Sprintf("PF:%d", activePF)
		}

		var row1 string
		if width >= 48 {
			pfExtra := 0
			if pfBadge != "" {
				pfExtra = lipgloss.Width(pfBadge) + 3
			}
			budget := max(width-6-pfExtra, 12)
			kvW := min(lipgloss.Width(kvText), max(budget/3, 12))
			rtW := min(lipgloss.Width(rtText), max(budget/3, 12))
			ptW := max(budget-kvW-rtW, 8)
			kvFit := clipWithEllipsis(kvText, kvW)
			ptFit := clipWithEllipsis(ptText, ptW)
			rtFit := clipWithEllipsis(rtText, rtW)
			kvStyled := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(surfBg).Render(kvFit)
			ptStyled := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg)).Background(surfBg).Render(ptFit)
			rtStyled := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(surfBg).Render(rtFit)
			row1 = kvStyled + sep2 + ptStyled + sep2 + rtStyled
			rtX := lipgloss.Width(kvFit) + 3 + lipgloss.Width(ptFit) + 3
			layout.Router = HeaderRect{X: rtX, Y: 1, W: lipgloss.Width(rtFit)}
			layout.HasRouter = layout.Router.W > 0
			if pfBadge != "" {
				pfX := rtX + lipgloss.Width(rtFit) + 3
				pfStyled := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan)).Background(surfBg).Bold(true).Render(pfBadge)
				row1 += sep2 + pfStyled
				if pfX < width {
					layout.PortForwards = HeaderRect{X: pfX, Y: 1, W: min(lipgloss.Width(pfBadge), width-pfX)}
					layout.HasPortForwards = layout.PortForwards.W > 0
				}
			}
		} else {
			compactInfo := kvText + " · " + rtText
			if pfBadge != "" {
				compactInfo = pfBadge + " · " + compactInfo
			}
			rtFit := clipWithEllipsis(compactInfo, width)
			row1 = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Background(surfBg).Render(rtFit)
		}
		if lw := lipgloss.Width(row1); lw < width {
			row1 += lipgloss.NewStyle().Background(surfBg).Render(strings.Repeat(" ", width-lw))
		}
		lines = append(lines, clipToWidth(row1, width))
	}

	return headerRenderSpec{lines: lines, layout: layout}
}

func formatPolicyHeaderSegment(policyMode engine.PolicyMode, redMode engine.RedactionMode, compact bool) string {
	modeTxt := shortPolicyName(policyMode)
	if !compact && policyMode == engine.PolicyObserve {
		modeTxt = "Observe (RO)"
	}
	priv := "Safe"
	if redMode == engine.RedactionDeepScrubbed {
		priv = "Deep"
	}
	if compact {
		return "Policy: " + modeTxt + " · " + priv
	}
	return "Policy: " + modeTxt + " · Privacy: " + priv
}

func shortPolicyName(mode engine.PolicyMode) string {
	switch mode {
	case engine.PolicyPropose:
		return "Propose"
	case engine.PolicyAutoSafe:
		return "Auto-Safe"
	default:
		return "Observe"
	}
}

func middleTruncatePlain(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	clean := SanitizeInline(s)
	if lipgloss.Width(clean) <= maxW {
		return clean
	}
	if maxW <= 4 {
		return clipWithEllipsis(clean, maxW)
	}
	runes := []rune(clean)
	keepLeft := (maxW - 1) / 2
	keepRight := maxW - 1 - keepLeft
	if keepLeft+keepRight >= len(runes) {
		return clean
	}
	return string(runes[:keepLeft]) + "…" + string(runes[len(runes)-keepRight:])
}

func clipWithEllipsis(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	clean := SanitizeInline(s)
	if lipgloss.Width(clean) <= maxW {
		return clean
	}
	if maxW == 1 {
		return clipToWidth(clean, 1)
	}
	return clipToWidth(clean, maxW-1) + "…"
}

func headerStatusColorsFor(policyMode engine.PolicyMode, kopModel string, theme Theme, pal Palette) (string, string) {
	modeColor := theme.StatusAdd
	switch policyMode {
	case engine.PolicyPropose:
		modeColor = theme.StatusHighlight
	case engine.PolicyAutoSafe:
		modeColor = theme.StatusModify
	}
	s2Color := pal.AccentCyan
	if isKopilotLabelUnconfigured(kopModel) {
		s2Color = theme.StatusHighlight
	}
	return modeColor, s2Color
}

func formatViewBreadcrumb(v *engine.ViewSpec) string {
	if v == nil {
		return "view"
	}
	if t := strings.TrimSpace(SanitizeInline(v.Title)); t != "" {
		return t
	}
	return string(v.Kind)
}
