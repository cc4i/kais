package tui

import (
	"fmt"
	"path/filepath"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func toggleColumnDraft(draft []engine.ColumnOption, cursor int) []engine.ColumnOption {
	if cursor < 0 || cursor >= len(draft) {
		return draft
	}
	if draft[cursor].Fixed {
		// Fixed identifying columns cannot be hidden.
		return draft
	}
	next := make([]engine.ColumnOption, len(draft))
	copy(next, draft)
	next[cursor].Visible = !next[cursor].Visible
	return next
}

func moveColumnDraft(draft []engine.ColumnOption, cursor, delta int) ([]engine.ColumnOption, int) {
	if len(draft) == 0 || cursor < 0 || cursor >= len(draft) {
		return draft, cursor
	}
	dst := cursor + delta
	if dst < 0 || dst >= len(draft) {
		return draft, cursor
	}
	next := make([]engine.ColumnOption, len(draft))
	copy(next, draft)
	next[cursor], next[dst] = next[dst], next[cursor]
	return next, dst
}

func visibleColumnSpecs(draft []engine.ColumnOption) []string {
	var out []string
	for _, opt := range draft {
		if !opt.Visible {
			continue
		}
		if opt.CustomSpec != "" {
			out = append(out, opt.CustomSpec)
		} else {
			out = append(out, opt.Name)
		}
	}
	return out
}

// RenderColumnsOverlay renders the interactive "c" column picker modal via renderOverlayBox.
func RenderColumnsOverlay(title, viewsDir string, draft []engine.ColumnOption, cursor, scrollOffset int, theme Theme, width, height int) RenderResult {
	if width <= 0 || height <= 0 {
		return RenderResult{}
	}
	pal := theme.Palette()
	selectedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Background(lipgloss.Color(pal.SelectedBg)).Bold(true)
	mutedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
	fixedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight))

	bodyLines := make([]string, 0, len(draft)+2)
	for i, opt := range draft {
		check := "[ ]"
		if opt.Visible {
			check = "[x]"
		}
		var tags []string
		if opt.Fixed {
			tags = append(tags, "(fixed)")
		}
		if opt.NeedsMetrics {
			tags = append(tags, "(metrics)")
		}
		if opt.CustomSpec != "" {
			tags = append(tags, "(custom)")
		}
		tagStr := ""
		if len(tags) > 0 {
			tagStr = " " + strings.Join(tags, " ")
		}
		marker := "  "
		if i == cursor {
			marker = "▌ "
		}
		rowText := fmt.Sprintf("%s%s %-16s%s", marker, check, SanitizeInline(opt.Name), tagStr)
		switch {
		case i == cursor:
			bodyLines = append(bodyLines, selectedStyle.Render(rowText))
		case opt.Fixed:
			bodyLines = append(bodyLines, fixedStyle.Render(rowText))
		case !opt.Visible:
			bodyLines = append(bodyLines, mutedStyle.Render(rowText))
		default:
			bodyLines = append(bodyLines, rowText)
		}
	}

	saveTarget := "~/.config/kais/views.yaml"
	if trimmed := strings.TrimSpace(viewsDir); trimmed != "" {
		saveTarget = SanitizeInline(filepath.Join(trimmed, "views.yaml"))
	}
	subtitle := "Save target: " + saveTarget
	if trimmedTitle := SanitizeInline(title); trimmedTitle != "" {
		subtitle = trimmedTitle + " | " + subtitle
	}

	return renderOverlayBox(
		"Columns Picker (c)",
		subtitle,
		bodyLines,
		"[Space] toggle  [J/K] move  [Enter] apply  [S] save  [R] reset",
		scrollOffset,
		theme,
		width,
		height,
	)
}
