package tui

import "github.com/cc4i/kais/kaiscore/pkg/engine"

// WrapTextPreserveIndentWithMetaForTest exposes wrapTextPreserveIndentWithMeta for external package tui_test coverage.
func WrapTextPreserveIndentWithMetaForTest(text string, width int) []SelectableLine {
	return wrapTextPreserveIndentWithMeta(text, width)
}

// RenderCanvasSelectableLinesForTest exposes renderCanvasSelectableLines for external package tui_test coverage.
func RenderCanvasSelectableLinesForTest(view *engine.ViewSpec, state CanvasState, theme Theme, width, height int) ([]SelectableLine, RenderResult) {
	return renderCanvasSelectableLines(view, state, theme, width, height)
}

// ExtractCanvasDefaultCopyForTest exposes extractCanvasDefaultCopy for external package tui_test coverage.
func ExtractCanvasDefaultCopyForTest(view *engine.ViewSpec, cursor int, filter string) (string, string) {
	return extractCanvasDefaultCopy(view, cursor, filter)
}

// ExtractCanvasViewCopyForTest exposes extractCanvasViewCopy for external package tui_test coverage.
func ExtractCanvasViewCopyForTest(view *engine.ViewSpec, filter string) (string, string) {
	return extractCanvasViewCopy(view, filter)
}

// ExtractSelectionForTest exposes extractSelection for verifying soft-wrap rejoining across rendered canvas lines.
func ExtractSelectionForTest(lines []SelectableLine, r0, c0, r1, c1 int) string {
	return extractSelection(lines, r0, c0, r1, c1)
}

// ModelCacheStatsForTest exposes Update-managed sub-model cache computation counts for external package tui_test.
func ModelCacheStatsForTest(m *Model) (filterRuns, canvasPrepRuns, kopilotPrepRuns, overlayPrepRuns uint64) {
	if m == nil {
		return 0, 0, 0, 0
	}
	return m.canvas.filterComputeCount, m.canvas.preparedRenderCount, m.kopilot.preparedRenderCount, m.overlays.preparedRenderCount
}

// ModelInputSnapshotForTest exposes current chatInput dimensions, MarkdownCache style, and active Theme.Bg
// without mutating Model (for pure View() and custom k9s skin tests).
func ModelInputSnapshotForTest(m *Model) (chatW, chatH int, mdStyle string, themeBg string) {
	if m == nil {
		return 0, 0, "", ""
	}
	style := ""
	if m.mdCache != nil {
		style = m.mdCache.Style()
	}
	return m.kopilot.chatInput.Width(), m.kopilot.chatInput.Height(), style, m.theme.Bg
}

// ModelLayoutMetricsForTest returns the cached pure LayoutMetrics snapshot of m.
func ModelLayoutMetricsForTest(m *Model) LayoutMetrics {
	if m == nil {
		return LayoutMetrics{}
	}
	return m.layout
}
