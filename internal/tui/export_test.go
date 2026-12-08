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
