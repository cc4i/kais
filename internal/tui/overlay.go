package tui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// MaxPayloadInspectorBytes bounds Ctrl-V formatted outbound payload inspection inclusively.
const MaxPayloadInspectorBytes = 128 * 1024

// PayloadOverlayData carries live cluster redaction metadata and raw outbound LLM payload text.
type PayloadOverlayData struct {
	Payload       string
	RedactionMode engine.RedactionMode
	PolicyMode    engine.PolicyMode
	ClusterCtx    string
	ScrollOffset  int
}

// FormatPayloadBody counts raw <REDACTED markers, pretty-prints JSON via json.Indent when valid,
// unconditionally runs SanitizeMultiline, and caps the result inclusively within 128 KiB.
func FormatPayloadBody(rawPayload string) (string, int) {
	redactedCount := strings.Count(rawPayload, "<REDACTED")
	if strings.TrimSpace(rawPayload) == "" {
		return "", 0
	}

	formatted := rawPayload
	var buf bytes.Buffer
	if err := json.Indent(&buf, []byte(rawPayload), "", "  "); err == nil {
		formatted = buf.String()
	}

	sanitized := SanitizeMultiline(formatted)
	capped := TruncateUTF8Bytes(sanitized, MaxPayloadInspectorBytes, TruncationSuffix)
	return capped, redactedCount
}

// RenderPayloadOverlay renders the Ctrl-V SafeProjection outbound payload inspector modal.
func RenderPayloadOverlay(data PayloadOverlayData, theme Theme, width, height int) RenderResult {
	if width <= 0 || height <= 0 {
		return RenderResult{}
	}

	bodyText, redactedCount := FormatPayloadBody(data.Payload)
	meta := fmt.Sprintf("Redaction: %s | Policy: %s | Context: %s | Redacted markers: %d",
		nonEmpty(SanitizeInline(string(data.RedactionMode)), string(engine.RedactionSafeProjection)),
		nonEmpty(SanitizeInline(string(data.PolicyMode)), string(engine.PolicyObserve)),
		nonEmpty(SanitizeInline(data.ClusterCtx), "none"),
		redactedCount,
	)

	var bodyLines []string
	if bodyText == "" {
		bodyLines = []string{
			"No outbound LLM payload recorded for this cluster context yet.",
			"Tier-0 commands (:po, d, y, l, I) run 100% locally with zero LLM egress.",
			"Submit a natural-language Kopilot query to inspect live SafeProjection JSON.",
		}
	} else {
		bodyLines = strings.Split(strings.TrimRight(bodyText, "\n"), "\n")
	}

	return renderOverlayBox(
		"SafeProjection Outbound Payload Inspector (Ctrl-V)",
		meta,
		bodyLines,
		"j/k PgUp/PgDn g/G scroll | Esc / Ctrl-V / q close",
		data.ScrollOffset,
		theme,
		width,
		height,
	)
}

// RenderHelpOverlay renders the "?" categorized keybinding cheat sheet modal.
func RenderHelpOverlay(km KeyMap, scrollOffset int, theme Theme, width, height int) RenderResult {
	return RenderHelpOverlayWithVersion(km, scrollOffset, DefaultVersion, theme, width, height)
}

// RenderHelpOverlayWithVersion renders the scrollable "?" categorized keybinding cheat sheet modal
// using the supplied release version label in the KAIS logo card.
func RenderHelpOverlayWithVersion(km KeyMap, scrollOffset int, version string, theme Theme, width, height int) RenderResult {
	if width <= 0 || height <= 0 {
		return RenderResult{}
	}

	innerW := width
	if width >= 12 && height >= 5 {
		innerW = width - 2
	}
	bodyLines := buildHelpOverlayLines(km, version, theme, innerW, height)

	return renderOverlayBox(
		"Keyboard Shortcuts (?)",
		"Mode-aware zero-collision k9s + Kopilot keybindings",
		bodyLines,
		"j/k PgUp/PgDn g/G scroll | ? / Esc / q close",
		scrollOffset,
		theme,
		width,
		height,
	)
}

func buildHelpOverlayLines(km KeyMap, version string, theme Theme, innerW, height int) []string {
	sections := HelpSections(km)
	leftLines := make([]string, 0, 48)
	for i, sec := range sections {
		if i > 0 {
			leftLines = append(leftLines, "")
		}
		leftLines = append(leftLines, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true).Render(sec.Title))
		for _, b := range sec.Bindings {
			help := b.Help()
			leftLines = append(leftLines, fmt.Sprintf("  %-18s %s", SanitizeInline(help.Key), SanitizeInline(help.Desc)))
		}
	}

	if innerW >= 92 {
		rightW := min(max(innerW-54, 34), 40)
		leftW := innerW - rightW - 2
		var rightLines []string
		if height >= 18 {
			rightLines = append(rightLines, renderKaisLogo(theme, version, min(rightW, 38))...)
			rightLines = append(rightLines, "")
		}
		rightLines = append(rightLines, RenderHelpCommands(theme, rightW, 0)...)

		totalRows := max(len(leftLines), len(rightLines))
		bodyLines := make([]string, totalRows)
		emptyLeft := strings.Repeat(" ", max(leftW, 0))
		for i := range totalRows {
			left := emptyLeft
			if i < len(leftLines) {
				left = fitANSICell(leftLines[i], leftW)
			}
			if i < len(rightLines) {
				bodyLines[i] = left + "  " + fitANSICell(rightLines[i], rightW)
			} else {
				bodyLines[i] = left
			}
		}
		return bodyLines
	}

	bodyLines := leftLines
	if height >= 18 && innerW >= 78 && len(bodyLines) >= 5 {
		logo := renderKaisLogo(theme, version, 38)
		if len(logo) > 0 && len(logo) <= len(bodyLines) {
			leftW := innerW - 40
			for i, lLine := range logo {
				bodyLines[i] = fitANSICell(bodyLines[i], leftW) + "  " + lLine
			}
		}
	} else if height >= 18 && innerW >= 74 && len(bodyLines) >= 5 {
		logo := renderKaisLogo(theme, version, 32)
		if len(logo) > 0 && len(logo) <= len(bodyLines) {
			leftW := innerW - 34
			for i, lLine := range logo {
				bodyLines[i] = fitANSICell(bodyLines[i], leftW) + "  " + lLine
			}
		}
	}
	if cmdLines := RenderHelpCommands(theme, innerW, 0); len(cmdLines) > 0 {
		bodyLines = append(bodyLines, "")
		bodyLines = append(bodyLines, cmdLines...)
	}
	return bodyLines
}

func renderOverlayBox(title, subtitle string, bodyLines []string, footer string, scrollOffset int, theme Theme, width, height int) RenderResult {
	useBorder := width >= 12 && height >= 5
	innerW := width
	innerH := height
	if useBorder {
		innerW = width - 2
		innerH = height - 2
	}

	titleLine := styleTitle(theme).Render(fitPlainCell(title, innerW))
	subLine := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TableHeaderFg)).Render(fitPlainCell(subtitle, innerW))
	footLine := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render(fitPlainCell(footer, innerW))

	if innerH <= 2 {
		lines := clipLines([]string{titleLine, footLine}, innerW, innerH)
		return RenderResult{Content: wrapOverlayBorder(lines, useBorder, theme, width, height), TotalLines: len(bodyLines)}
	}

	headerCount := 2
	dividerCount := 0
	footerCount := 1
	if innerH == 3 {
		headerCount = 1
	}
	if innerH >= 6 && innerW >= 8 {
		dividerCount = 1
	}

	bodyH := max(innerH-headerCount-dividerCount-footerCount, 1)
	visible, total := viewportSlice(bodyLines, scrollOffset, bodyH)
	maxScroll := max(total-bodyH, 0)
	if maxScroll > 0 && len(visible) > 0 {
		clampedOff := min(max(scrollOffset, 0), maxScroll)
		startLine := clampedOff + 1
		endLine := min(clampedOff+len(visible), total)
		progress := fmt.Sprintf("Lines %d-%d/%d", startLine, endLine, total)
		footerText := progress
		if footer != "" {
			footerText = progress + " | " + footer
		}
		footLine = lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Render(fitPlainCell(footerText, innerW))
	}

	innerLines := make([]string, 0, innerH)
	innerLines = append(innerLines, titleLine)
	if headerCount > 1 {
		innerLines = append(innerLines, subLine)
	}
	if dividerCount > 0 {
		innerLines = append(innerLines, lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Palette().SubtleFg)).Render(strings.Repeat("─", innerW)))
	}
	fgStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg))
	redactedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true)
	for _, line := range visible {
		switch {
		case strings.ContainsRune(line, '\x1b'):
			innerLines = append(innerLines, clipToWidth(line, innerW))
		case strings.Contains(line, "<REDACTED") || strings.Contains(line, "<GEMINI_THOUGHT_SIGNATURE:"):
			innerLines = append(innerLines, redactedStyle.Render(clipToWidth(line, innerW)))
		default:
			innerLines = append(innerLines, fgStyle.Render(clipToWidth(line, innerW)))
		}
	}
	for len(innerLines) < innerH-footerCount {
		innerLines = append(innerLines, "")
	}
	innerLines = append(innerLines, footLine)

	content := clipLines(innerLines, innerW, innerH)
	return RenderResult{
		Content:    wrapOverlayBorder(content, useBorder, theme, width, height),
		TotalLines: total,
		MaxScroll:  maxScroll,
	}
}

func wrapOverlayBorder(inner string, useBorder bool, theme Theme, width, height int) string {
	if !useBorder {
		return clipLines(strings.Split(inner, "\n"), width, height)
	}
	box := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color(theme.BorderFocus)).
		Width(width).
		Height(height).
		Render(inner)
	return clipLines(strings.Split(box, "\n"), width, height)
}
