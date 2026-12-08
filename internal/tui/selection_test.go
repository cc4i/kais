package tui

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
)

func TestPaneRectAndGeometryClampingAndContentOffset(t *testing.T) {
	t.Parallel()

	rect := PaneRect{X: 10, Y: 4, W: 20, H: 8}
	if !rect.contains(10, 4) || !rect.contains(29, 11) {
		t.Fatalf("expected boundary corners inside rect %+v", rect)
	}
	if rect.contains(9, 4) || rect.contains(30, 4) || rect.contains(10, 3) || rect.contains(10, 12) {
		t.Fatalf("expected outside points rejected by rect %+v", rect)
	}
	if cx, cy := rect.clamp(-5, -10); cx != 10 || cy != 4 {
		t.Errorf("clamp(-5,-10) = (%d,%d), want (10,4)", cx, cy)
	}
	if cx, cy := rect.clamp(999, 999); cx != 29 || cy != 11 {
		t.Errorf("clamp(999,999) = (%d,%d), want (29,11)", cx, cy)
	}
	if cx, cy := rect.clamp(15, 7); cx != 15 || cy != 7 {
		t.Errorf("clamp(15,7) = (%d,%d), want (15,7)", cx, cy)
	}

	emptyRect := PaneRect{X: 5, Y: 5, W: 0, H: 10}
	if emptyRect.contains(5, 5) {
		t.Errorf("empty rect must not contain any point")
	}
	if cx, cy := emptyRect.clamp(99, 99); cx != 5 || cy != 5 {
		t.Errorf("empty rect clamp = (%d,%d), want (5,5)", cx, cy)
	}

	// Split Unframed Kopilot (I-1): divider at divX=74, rightW=45.
	// Content renders at screen X=divX+1=75 (cols 0..44), while clickable Hit starts at divX+2=76
	// so screen X=75 remains part of the divider drag hitbox without causing a 1-column shift.
	geom := PaneGeometry{
		Hit:      PaneRect{X: 76, Y: 5, W: 44, H: 15},
		ContentX: 75,
		ContentY: 5,
		ContentW: 45,
		ContentH: 15,
	}
	if geom.contains(75, 5) {
		t.Errorf("divX+1 column must be excluded from Hit rect")
	}
	if !geom.contains(76, 5) {
		t.Errorf("divX+2 column must be inside Hit rect")
	}
	if row, col := geom.screenToContent(76, 5); row != 0 || col != 1 {
		t.Errorf("screenToContent(76,5) = (%d,%d), want (0,1) without 1-col shift", row, col)
	}
	if row, col := geom.screenToContent(119, 19); row != 14 || col != 44 {
		t.Errorf("screenToContent(119,19) = (%d,%d), want (14,44)", row, col)
	}
	if row, col := geom.screenToContent(0, -3); row != 0 || col != 0 {
		t.Errorf("screenToContent(0,-3) = (%d,%d), want clamped (0,0)", row, col)
	}
	if row, col := geom.screenToContent(500, 500); row != 14 || col != 44 {
		t.Errorf("screenToContent(500,500) = (%d,%d), want clamped (14,44)", row, col)
	}

	deg := PaneGeometry{Hit: PaneRect{X: 0, Y: 0, W: 0, H: 0}, ContentW: 0, ContentH: 0}
	if deg.contains(0, 0) {
		t.Errorf("degenerate geometry must not contain any point")
	}
	if row, col := deg.screenToContent(-5, 999); row != 0 || col != 0 {
		t.Errorf("degenerate screenToContent = (%d,%d), want (0,0)", row, col)
	}
}

func TestSelectionStateLifecycleAndRowSpan(t *testing.T) {
	t.Parallel()

	if MultiClickThreshold != 400*time.Millisecond {
		t.Fatalf("MultiClickThreshold = %v, want 400ms", MultiClickThreshold)
	}

	var st selectionState
	if st.active() || st.hasSelection() {
		t.Fatalf("zero selectionState must be inactive with no selection")
	}
	if _, _, ok := st.rowSpan(0, 20); ok {
		t.Fatalf("zero selectionState must not produce rowSpan")
	}

	// Press without drag motion: active (dragging) but no highlight range yet.
	st.pane = SelectionPaneCanvas
	st.geom = PaneGeometry{
		Hit:      PaneRect{X: 1, Y: 4, W: 40, H: 10},
		ContentX: 1,
		ContentY: 4,
		ContentW: 40,
		ContentH: 10,
	}
	st.anchorRow, st.anchorCol = 2, 8
	st.headRow, st.headCol = 2, 8
	st.dragging = true
	st.dragMoved = false
	st.hasRange = false
	st.snapshot = []SelectableLine{{Styled: "row0"}, {Styled: "row1"}, {Styled: "row2"}}
	if !st.active() || st.hasSelection() {
		t.Fatalf("dragging without motion: active=%v hasSelection=%v, want true/false", st.active(), st.hasSelection())
	}
	if _, _, ok := st.rowSpan(2, 40); ok {
		t.Fatalf("no rowSpan expected before hasRange is true")
	}

	// Backward single-row drag.
	st.headRow, st.headCol = 2, 3
	st.dragMoved = true
	st.hasRange = true
	if r0, c0, r1, c1 := st.normalized(); r0 != 2 || c0 != 3 || r1 != 2 || c1 != 8 {
		t.Errorf("backward same-row normalized = (%d,%d)-(%d,%d), want (2,3)-(2,8)", r0, c0, r1, c1)
	}
	if sc, ec, ok := st.rowSpan(2, 40); !ok || sc != 3 || ec != 8 {
		t.Errorf("same-row rowSpan(2,40) = (%d,%d,%v), want (3,8,true)", sc, ec, ok)
	}
	if _, _, ok := st.rowSpan(1, 40); ok {
		t.Errorf("row outside single-row span must return ok=false")
	}
	if _, _, ok := st.rowSpan(2, 0); ok {
		t.Errorf("zero width must return ok=false")
	}
	if sc, ec, ok := st.rowSpan(2, 6); !ok || sc != 3 || ec != 5 {
		t.Errorf("clamped rowSpan(2,6) = (%d,%d,%v), want (3,5,true)", sc, ec, ok)
	}

	// Backward multi-row selection on Kopilot pane.
	st.pane = SelectionPaneKopilot
	st.dragging = false
	st.anchorRow, st.anchorCol = 3, 4
	st.headRow, st.headCol = 1, 6
	if !st.active() || !st.hasSelection() {
		t.Fatalf("completed range must be active and have selection")
	}
	if r0, c0, r1, c1 := st.normalized(); r0 != 1 || c0 != 6 || r1 != 3 || c1 != 4 {
		t.Errorf("backward multi-row normalized = (%d,%d)-(%d,%d), want (1,6)-(3,4)", r0, c0, r1, c1)
	}
	if sc, ec, ok := st.rowSpan(1, 20); !ok || sc != 6 || ec != 19 {
		t.Errorf("start rowSpan = (%d,%d,%v), want (6,19,true)", sc, ec, ok)
	}
	if sc, ec, ok := st.rowSpan(2, 20); !ok || sc != 0 || ec != 19 {
		t.Errorf("middle rowSpan = (%d,%d,%v), want (0,19,true)", sc, ec, ok)
	}
	if sc, ec, ok := st.rowSpan(3, 20); !ok || sc != 0 || ec != 4 {
		t.Errorf("end rowSpan = (%d,%d,%v), want (0,4,true)", sc, ec, ok)
	}
	if _, _, ok := st.rowSpan(4, 20); ok {
		t.Errorf("row past end must return ok=false")
	}
	// Start column at/past width returns ok=false.
	st.anchorRow, st.anchorCol = 1, 25
	st.headRow, st.headCol = 1, 30
	if _, _, ok := st.rowSpan(1, 20); ok {
		t.Errorf("rowSpan starting past width must return ok=false")
	}
	// Negative endCol returns ok=false.
	st.anchorRow, st.anchorCol = 1, -5
	st.headRow, st.headCol = 1, -1
	if _, _, ok := st.rowSpan(1, 20); ok {
		t.Errorf("rowSpan with negative endCol must return ok=false")
	}

	st.clear()
	if st.pane != SelectionPaneNone || st.active() || st.hasSelection() || st.dragMoved || st.snapshot != nil {
		t.Errorf("clear() did not reset selectionState: %+v", st)
	}
}

func TestHighlightStyledLineSGRRestorationWidthAndWideCells(t *testing.T) {
	t.Parallel()

	theme := DefaultTheme()

	t.Run("plain ASCII line highlights inclusive range with exact width", func(t *testing.T) {
		t.Parallel()
		line := "payments-api   Running   "
		got := HighlightStyledLine(line, 0, 11, len(line), theme)
		if lipgloss.Width(got) != lipgloss.Width(line) {
			t.Errorf("width = %d, want %d", lipgloss.Width(got), lipgloss.Width(line))
		}
		if StripNonSGR(got) != got {
			t.Errorf("non-SGR escapes leaked in %q", got)
		}
		if SanitizeMultiline(got) != line {
			t.Errorf("plain text mutated: got %q, want %q", SanitizeMultiline(got), line)
		}
		if !strings.Contains(got, "\x1b[") {
			t.Errorf("expected SGR highlight codes in %q", got)
		}
	})

	t.Run("restores prior SGR including truecolor zero RGB and mid-selection color change", func(t *testing.T) {
		t.Parallel()
		// RGB (0, 200, 100) has a zero R component that must NOT be misparsed as an SGR reset.
		styled := "\x1b[38;2;0;200;100malpha \x1b[1mbeta\x1b[0m gamma"
		got := HighlightStyledLine(styled, 2, 7, 30, theme)
		if lipgloss.Width(got) != lipgloss.Width(styled) {
			t.Errorf("width = %d, want %d", lipgloss.Width(got), lipgloss.Width(styled))
		}
		if StripNonSGR(got) != got {
			t.Errorf("non-SGR leaked: %q", got)
		}
		if SanitizeMultiline(got) != "alpha beta gamma" {
			t.Errorf("plain text = %q, want %q", SanitizeMultiline(got), "alpha beta gamma")
		}
		// Columns 2..7 are "pha be"; trailing "ta" (cols 8..9) must restore BOTH the RGB color and bold.
		idx := strings.Index(got, "ta\x1b[0m")
		if idx < 0 {
			t.Fatalf("expected trailing styled \"ta\" in %q", got)
		}
		beforeTA := got[:idx]
		if !strings.Contains(beforeTA, "\x1b[38;2;0;200;100m") || !strings.Contains(beforeTA[strings.LastIndex(beforeTA, "be"):], "\x1b[38;2;0;200;100m") {
			t.Errorf("expected RGB color restored before trailing \"ta\" in %q", got)
		}
		if !strings.Contains(beforeTA[strings.LastIndex(beforeTA, "be"):], "\x1b[1m") {
			t.Errorf("expected bold SGR restored before trailing \"ta\" in %q", got)
		}
	})

	t.Run("256-color index 0 does not reset active SGR", func(t *testing.T) {
		t.Parallel()
		styled := "\x1b[38;5;0mabcdef\x1b[0m"
		got := HighlightStyledLine(styled, 1, 3, 10, theme)
		if SanitizeMultiline(got) != "abcdef" {
			t.Fatalf("plain text = %q, want abcdef", SanitizeMultiline(got))
		}
		after := got[strings.Index(got, "bcd"):]
		if !strings.Contains(after, "\x1b[38;5;0m") {
			t.Errorf("expected 256-color index 0 restored after highlight in %q", got)
		}
	})

	t.Run("double-width CJK and emoji runes align inclusively without splitting UTF-8", func(t *testing.T) {
		t.Parallel()
		// Display columns: a=0, 漢=1..2, b=3, 🔥=4..5, c=6 (total width 7).
		line := "a漢b🔥c"
		if w := lipgloss.Width(line); w != 7 {
			t.Fatalf("unexpected fixture width %d", w)
		}
		for _, tc := range []struct {
			name     string
			startCol int
			endCol   int
		}{
			{name: "end on first col of CJK", startCol: 0, endCol: 1},
			{name: "start on second col of CJK", startCol: 2, endCol: 3},
			{name: "single cell on second col of emoji", startCol: 5, endCol: 5},
			{name: "span across both wide runes", startCol: 1, endCol: 4},
		} {
			got := HighlightStyledLine(line, tc.startCol, tc.endCol, 7, theme)
			if !utf8.ValidString(got) {
				t.Errorf("%s: invalid UTF-8 in %q", tc.name, got)
			}
			if lipgloss.Width(got) != 7 {
				t.Errorf("%s: width = %d, want 7 (%q)", tc.name, lipgloss.Width(got), got)
			}
			if SanitizeMultiline(got) != line {
				t.Errorf("%s: plain text = %q, want %q", tc.name, SanitizeMultiline(got), line)
			}
			if StripNonSGR(got) != got {
				t.Errorf("%s: StripNonSGR mismatch in %q", tc.name, got)
			}
		}
	})

	t.Run("strips non-SGR escapes and clips safely at maxWidth with zero Theme fallback", func(t *testing.T) {
		t.Parallel()
		hostile := "\x1b[31mhello\x1b]52;c;cHduZWQ=\x07\x1b[2J\x1b]8;;https://evil\x1b\\ world\x1b]8;;\x1b\\\x1b[0m"
		got := HighlightStyledLine(hostile, 0, 20, 8, Theme{})
		if StripNonSGR(got) != got {
			t.Errorf("expected SGR-only output, got %q", got)
		}
		if strings.Contains(got, "\x1b]52;") || strings.Contains(got, "\x1b[2J") || strings.Contains(got, "\x1b]8;") {
			t.Errorf("hostile escape survived in %q", got)
		}
		if lipgloss.Width(got) > 8 {
			t.Errorf("width = %d, exceeded maxWidth 8", lipgloss.Width(got))
		}
		if SanitizeMultiline(got) != "hello wo" {
			t.Errorf("clipped text = %q, want %q", SanitizeMultiline(got), "hello wo")
		}
		if empty := HighlightStyledLine("abc", 0, 2, 0, theme); empty != "" {
			t.Errorf("maxWidth=0 got %q, want empty", empty)
		}
		if noOverlap := HighlightStyledLine("abc", 5, 2, 10, theme); noOverlap != "abc" {
			t.Errorf("inverted range got %q, want abc", noOverlap)
		}
		// Clipped styled line without highlight overlap appends reset so color never leaks.
		clippedStyled := HighlightStyledLine("\x1b[31mabcdefghij", 20, 25, 5, theme)
		if SanitizeMultiline(clippedStyled) != "abcde" || !strings.HasSuffix(clippedStyled, "\x1b[0m") {
			t.Errorf("clipped non-highlighted styled line = %q, want abcde with reset", clippedStyled)
		}
		// Clipped styled line after highlight ends also appends reset cleanly.
		clippedAfterHL := HighlightStyledLine("\x1b[31mabcdefghij", 0, 1, 5, theme)
		if SanitizeMultiline(clippedAfterHL) != "abcde" || !strings.HasSuffix(clippedAfterHL, "\x1b[0m") {
			t.Errorf("clipped after highlight = %q, want abcde with reset", clippedAfterHL)
		}
	})

	t.Run("compound SGR resets and zero-width combining marks", func(t *testing.T) {
		t.Parallel()
		// Bare \x1b[m, compound \x1b[0;32m, empty-prefix \x1b[;33m, trailing reset \x1b[31;0m.
		styled := "\x1b[31mA\x1b[mB\x1b[0;32mCD\x1b[;33mEF\x1b[31;0mG"
		got := HighlightStyledLine(styled, 2, 4, 20, theme)
		if SanitizeMultiline(got) != "ABCDEFG" {
			t.Errorf("plain = %q, want ABCDEFG", SanitizeMultiline(got))
		}
		if StripNonSGR(got) != got {
			t.Errorf("non-SGR in %q", got)
		}
		afterHL := got[strings.Index(got, "CDE"):]
		if !strings.Contains(afterHL, "\x1b[33m") {
			t.Errorf("expected \\x1b[33m restored before F in %q", got)
		}

		// Combining acute accent attached to base rune both inside and outside highlight.
		comb := "cafe\u0301 re\u0301sume\u0301"
		gotComb := HighlightStyledLine(comb, 0, 3, 20, theme)
		if SanitizeMultiline(gotComb) != comb {
			t.Errorf("combining plain = %q, want %q", SanitizeMultiline(gotComb), comb)
		}
		if lipgloss.Width(gotComb) != lipgloss.Width(comb) {
			t.Errorf("combining width = %d, want %d", lipgloss.Width(gotComb), lipgloss.Width(comb))
		}
	})
}

func TestSelectionExtractSoftWrapPaddingAndWideRunes(t *testing.T) {
	t.Parallel()

	t.Run("single-line ANSI strip and conditional padding trim", func(t *testing.T) {
		t.Parallel()
		lines := []SelectableLine{
			{Styled: "\x1b[32mpayments-api   Running   \x1b[0m", WrapJoin: WrapJoinNewline},
		}
		// Reaching past end of non-space text trims trailing cell padding.
		if got := extractSelection(lines, 0, 0, 0, 24); got != "payments-api   Running" {
			t.Errorf("full padded line = %q, want %q", got, "payments-api   Running")
		}
		// Backward coordinates produce identical result.
		if got := extractSelection(lines, 0, 24, 0, 0); got != "payments-api   Running" {
			t.Errorf("backward full line = %q, want %q", got, "payments-api   Running")
		}
		// Stopping mid-line preserves explicitly selected interior space.
		if got := extractSelection(lines, 0, 0, 0, 12); got != "payments-api " {
			t.Errorf("mid-line with explicit space = %q, want %q", got, "payments-api ")
		}
		// Selecting purely in trailing padding yields empty string.
		if got := extractSelection(lines, 0, 22, 0, 24); got != "" {
			t.Errorf("trailing padding only = %q, want empty", got)
		}
	})

	t.Run("rejoins WrapJoinSpace and WrapJoinHard while stripping ContPrefixCols", func(t *testing.T) {
		t.Parallel()
		lines := []SelectableLine{
			{Styled: "2026-12-07 ERROR payments-api     ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
			{Styled: "    failed to connect to db-      ", WrapJoin: WrapJoinSpace, ContPrefixCols: 4},
			{Styled: "    primary-0.internal:5432       ", WrapJoin: WrapJoinHard, ContPrefixCols: 4},
		}
		got := extractSelection(lines, 0, 0, 2, 33)
		want := "2026-12-07 ERROR payments-api failed to connect to db-primary-0.internal:5432"
		if got != want {
			t.Errorf("rejoined log = %q, want %q", got, want)
		}

		// Thought block Unicode 4-col prefix ("  ┆ ") stripped by display columns, not bytes.
		thoughtLines := []SelectableLine{
			{Styled: "  ┆ checking rollout status   ", WrapJoin: WrapJoinNewline, ContPrefixCols: 4},
			{Styled: "  ┆ across three replicas     ", WrapJoin: WrapJoinSpace, ContPrefixCols: 4},
		}
		if gotThought := extractSelection(thoughtLines, 0, 4, 1, 29); gotThought != "checking rollout status across three replicas" {
			t.Errorf("rejoined thought = %q", gotThought)
		}

		// Ending inside synthetic prefix on row 1 must not add a trailing space.
		if gotEdge := extractSelection(lines, 0, 0, 1, 2); gotEdge != "2026-12-07 ERROR payments-api" {
			t.Errorf("ending inside prefix = %q", gotEdge)
		}

		// Starting in trailing padding of row 0 into wrapped row 1 must not add a leading space.
		if gotStartPad := extractSelection(lines, 0, 31, 1, 10); gotStartPad != "failed" {
			t.Errorf("start in row 0 padding = %q, want \"failed\"", gotStartPad)
		}
	})

	t.Run("preserves explicit newlines and indentation in code blocks alongside wrapped prose", func(t *testing.T) {
		t.Parallel()
		lines := []SelectableLine{
			{Styled: "  Check the crashing pod          ", WrapJoin: WrapJoinNewline, ContPrefixCols: 2},
			{Styled: "  with this command:              ", WrapJoin: WrapJoinSpace, ContPrefixCols: 2},
			{Styled: "                                  ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
			{Styled: "  kubectl get pods                ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
			{Styled: "    -n payments                   ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
		}
		got := extractSelection(lines, 0, 2, 4, 33)
		want := "Check the crashing pod with this command:\n\n  kubectl get pods\n    -n payments"
		if got != want {
			t.Errorf("mixed prose+code = %q, want %q", got, want)
		}
	})

	t.Run("double-width CJK and emoji partial-column inclusion", func(t *testing.T) {
		t.Parallel()
		lines := []SelectableLine{
			{Styled: "a漢b🔥c", WrapJoin: WrapJoinNewline},
		}
		if got := extractSelection(lines, 0, 0, 0, 1); got != "a漢" {
			t.Errorf("cols [0,1] = %q, want %q", got, "a漢")
		}
		if got := extractSelection(lines, 0, 2, 0, 4); got != "漢b🔥" {
			t.Errorf("cols [2,4] = %q, want %q", got, "漢b🔥")
		}
		if got := extractSelection(lines, 0, 5, 0, 5); got != "🔥" {
			t.Errorf("cols [5,5] = %q, want %q", got, "🔥")
		}
	})

	t.Run("empty and out-of-range inputs are safe", func(t *testing.T) {
		t.Parallel()
		if got := extractSelection(nil, 0, 0, 0, 5); got != "" {
			t.Errorf("nil lines = %q, want empty", got)
		}
		lines := []SelectableLine{{Styled: "abc"}, {Styled: "cafe\u0301\n"}}
		if got := extractSelection(lines, 5, 0, 6, 2); got != "" {
			t.Errorf("out-of-range rows = %q, want empty", got)
		}
		if got := extractSelection(lines, -2, -3, 10, 5); got != "abc\ncafe\u0301" {
			t.Errorf("clamped bounds = %q, want %q", got, "abc\ncafe\u0301")
		}
		if got := extractSelection(lines, 0, -5, 0, -1); got != "" {
			t.Errorf("negative cols = %q, want empty", got)
		}
	})
}

func TestSelectionDoubleClickTokenRange(t *testing.T) {
	t.Parallel()

	line := SelectableLine{
		Styled: "\x1b[37mInspect pod payments/payments-api-7d9f8b6c4-x2k9p using gcr.io/org/app:v1.4.2. status: ok (note) ...   \x1b[0m",
	}
	lines := []SelectableLine{line}

	// Namespaced pod token.
	r0, c0, r1, c1, ok := doubleClickTokenRange(lines, 0, 25)
	if !ok {
		t.Fatalf("expected token hit on pod name")
	}
	if got := extractSelection(lines, r0, c0, r1, c1); got != "payments/payments-api-7d9f8b6c4-x2k9p" {
		t.Errorf("pod token = %q, want %q", got, "payments/payments-api-7d9f8b6c4-x2k9p")
	}

	// Image with trailing period trimmed (both on image text and directly on trailing period).
	imgCol := strings.Index(SanitizeMultiline(line.Styled), "gcr.io")
	r0, c0, r1, c1, ok = doubleClickTokenRange(lines, 0, imgCol+10)
	if !ok {
		t.Fatalf("expected token hit on image")
	}
	if got := extractSelection(lines, r0, c0, r1, c1); got != "gcr.io/org/app:v1.4.2" {
		t.Errorf("image token = %q, want %q", got, "gcr.io/org/app:v1.4.2")
	}
	periodCol := imgCol + len("gcr.io/org/app:v1.4.2")
	r0, c0, r1, c1, ok = doubleClickTokenRange(lines, 0, periodCol)
	if !ok || extractSelection(lines, r0, c0, r1, c1) != "gcr.io/org/app:v1.4.2" {
		t.Errorf("clicking trailing period = %q (ok=%v), want gcr.io/org/app:v1.4.2", extractSelection(lines, r0, c0, r1, c1), ok)
	}

	// Trailing colon trimmed.
	statusCol := strings.Index(SanitizeMultiline(line.Styled), "status:")
	r0, c0, r1, c1, ok = doubleClickTokenRange(lines, 0, statusCol+2)
	if !ok || extractSelection(lines, r0, c0, r1, c1) != "status" {
		t.Errorf("trailing colon token = %q (ok=%v), want status", extractSelection(lines, r0, c0, r1, c1), ok)
	}

	// Pure punctuation "..." stays non-empty.
	dotsCol := strings.Index(SanitizeMultiline(line.Styled), "...")
	r0, c0, r1, c1, ok = doubleClickTokenRange(lines, 0, dotsCol+1)
	if !ok || extractSelection(lines, r0, c0, r1, c1) != "..." {
		t.Errorf("pure dots token = %q (ok=%v), want ...", extractSelection(lines, r0, c0, r1, c1), ok)
	}

	// Whitespace, punctuation outside token set, and past-end padding are no-ops.
	if _, _, _, _, ok := doubleClickTokenRange(lines, 0, 7); ok {
		t.Errorf("expected space click to be no-op")
	}
	parenCol := strings.Index(SanitizeMultiline(line.Styled), "(")
	if _, _, _, _, ok := doubleClickTokenRange(lines, 0, parenCol); ok {
		t.Errorf("expected '(' click to be no-op")
	}
	if _, _, _, _, ok := doubleClickTokenRange(lines, 0, 999); ok {
		t.Errorf("expected past-end click to be no-op")
	}
	if _, _, _, _, ok := doubleClickTokenRange(lines, -1, 0); ok {
		t.Errorf("expected negative row to be no-op")
	}

	// Hard-wrapped token across 2 rows with ContPrefixCols and trailing '.' trimmed cleanly.
	wrapped := []SelectableLine{
		{Styled: "pod payments/payments-api-   ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
		{Styled: "  7d9f8b6c4-x2k9p.           ", WrapJoin: WrapJoinHard, ContPrefixCols: 2},
		{Styled: "  nextword                   ", WrapJoin: WrapJoinSpace, ContPrefixCols: 2},
	}
	for _, click := range []struct {
		name     string
		row, col int
	}{
		{name: "click row 0 half", row: 0, col: 10},
		{name: "click row 1 half", row: 1, col: 5},
	} {
		r0, c0, r1, c1, ok := doubleClickTokenRange(wrapped, click.row, click.col)
		if !ok {
			t.Fatalf("%s: expected ok=true", click.name)
		}
		if r0 != 0 || r1 != 1 {
			t.Errorf("%s: span rows = (%d..%d), want (0..1)", click.name, r0, r1)
		}
		if got := extractSelection(wrapped, r0, c0, r1, c1); got != "payments/payments-api-7d9f8b6c4-x2k9p" {
			t.Errorf("%s: got %q, want %q", click.name, got, "payments/payments-api-7d9f8b6c4-x2k9p")
		}
	}

	// WrapJoinSpace does NOT merge tokens across lines.
	r0, c0, r1, c1, ok = doubleClickTokenRange(wrapped, 2, 3)
	if !ok || r0 != 2 || r1 != 2 || extractSelection(wrapped, r0, c0, r1, c1) != "nextword" {
		t.Errorf("WrapJoinSpace word = (%d..%d) %q (ok=%v), want row 2 nextword", r0, r1, extractSelection(wrapped, r0, c0, r1, c1), ok)
	}

	// Double-width CJK token.
	cjkLines := []SelectableLine{{Styled: "pod 確認済み ok"}}
	r0, c0, r1, c1, ok = doubleClickTokenRange(cjkLines, 0, 5)
	if !ok || c0 != 4 || c1 != 11 || extractSelection(cjkLines, r0, c0, r1, c1) != "確認済み" {
		t.Errorf("CJK token = (%d,%d)-(%d,%d) %q (ok=%v), want cols 4..11 確認済み", r0, c0, r1, c1, extractSelection(cjkLines, r0, c0, r1, c1), ok)
	}

	// Clicking inside synthetic ContPrefixCols on a continuation row is a no-op,
	// and a hard-wrapped trailing period on row 1 trims back to row 0.
	prefixWrapped := []SelectableLine{
		{Styled: "img gcr.io/org/app:v1.4.2", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
		{Styled: "1:.", WrapJoin: WrapJoinHard, ContPrefixCols: 2},
	}
	if _, _, _, _, ok := doubleClickTokenRange(prefixWrapped, 1, 0); ok {
		t.Errorf("clicking inside synthetic ContPrefixCols must be no-op")
	}
	r0, c0, r1, c1, ok = doubleClickTokenRange(prefixWrapped, 0, 8)
	if !ok || r0 != 0 || r1 != 0 || extractSelection(prefixWrapped, r0, c0, r1, c1) != "gcr.io/org/app:v1.4.2" {
		t.Errorf("hard-wrapped trailing dot trim = (%d..%d) %q (ok=%v)", r0, r1, extractSelection(prefixWrapped, r0, c0, r1, c1), ok)
	}
}

func TestSelectionTripleClickLineRange(t *testing.T) {
	t.Parallel()

	lines := []SelectableLine{
		{Styled: "header line                 ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
		{Styled: "first wrapped segment       ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
		{Styled: "  second word-wrapped       ", WrapJoin: WrapJoinSpace, ContPrefixCols: 2},
		{Styled: "  hardtail                  ", WrapJoin: WrapJoinHard, ContPrefixCols: 2},
		{Styled: "                            ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
		{Styled: "next logical line           ", WrapJoin: WrapJoinNewline, ContPrefixCols: 0},
	}

	// Clicking any visual row of the 3-row logical line selects rows 1..3 and rejoins cleanly.
	for _, clickRow := range []int{1, 2, 3} {
		r0, c0, r1, c1, ok := tripleClickLineRange(lines, clickRow)
		if !ok {
			t.Fatalf("clickRow=%d: expected ok=true", clickRow)
		}
		if r0 != 1 || c0 != 0 || r1 != 3 {
			t.Errorf("clickRow=%d: got (%d,%d)-(%d,%d), want (1,0)-(3,*)", clickRow, r0, c0, r1, c1)
		}
		want := "first wrapped segment second word-wrappedhardtail"
		if got := extractSelection(lines, r0, c0, r1, c1); got != want {
			t.Errorf("clickRow=%d: extracted %q, want %q", clickRow, got, want)
		}
	}

	// Single-row logical line stays isolated.
	r0, c0, r1, c1, ok := tripleClickLineRange(lines, 0)
	if !ok || r0 != 0 || c0 != 0 || r1 != 0 || extractSelection(lines, r0, c0, r1, c1) != "header line" {
		t.Errorf("row 0 triple-click = (%d,%d)-(%d,%d) %q (ok=%v)", r0, c0, r1, c1, extractSelection(lines, r0, c0, r1, c1), ok)
	}

	// Synthetic ContPrefixCols on first row (e.g. Kopilot thought gutter "  ┆ ") is skipped cleanly.
	thought := []SelectableLine{
		{Styled: "  ┆ checking pod events   ", WrapJoin: WrapJoinNewline, ContPrefixCols: 4},
		{Styled: "  ┆ across namespaces     ", WrapJoin: WrapJoinSpace, ContPrefixCols: 4},
		{Styled: "  ┆                       ", WrapJoin: WrapJoinNewline, ContPrefixCols: 4},
	}
	r0, c0, r1, c1, ok = tripleClickLineRange(thought, 1)
	if !ok || r0 != 0 || c0 != 4 || r1 != 1 {
		t.Errorf("thought triple-click = (%d,%d)-(%d,%d) ok=%v, want (0,4)-(1,*)", r0, c0, r1, c1, ok)
	}
	if got := extractSelection(thought, r0, c0, r1, c1); got != "checking pod events across namespaces" {
		t.Errorf("thought triple-click text = %q", got)
	}
	if _, _, _, _, ok := tripleClickLineRange(thought, 2); ok {
		t.Errorf("empty thought gutter line must return ok=false")
	}

	// Blank / whitespace-only line and out-of-bounds rows are no-ops.
	if _, _, _, _, ok := tripleClickLineRange(lines, 4); ok {
		t.Errorf("blank padded line must return ok=false")
	}
	if _, _, _, _, ok := tripleClickLineRange(lines, -1); ok {
		t.Errorf("negative row must return ok=false")
	}
	if _, _, _, _, ok := tripleClickLineRange(lines, len(lines)); ok {
		t.Errorf("out-of-bounds row must return ok=false")
	}
}

func TestExtractLastFencedCodeBlock(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name             string
		markdown         string
		allowUnclosedEOF bool
		want             string
		wantOK           bool
	}{
		{
			name:             "empty markdown",
			markdown:         "",
			allowUnclosedEOF: true,
			want:             "",
			wantOK:           false,
		},
		{
			name:             "no fenced blocks with inline triple backticks or two backticks ignored",
			markdown:         "Run ```kubectl get pods``` inline or ``short``:\n```bad`info\nnot-code\n    code block",
			allowUnclosedEOF: true,
			want:             "",
			wantOK:           false,
		},
		{
			name:             "picks last of multiple blocks preserving indentation and newlines",
			markdown:         "First:\n```yaml\nkind: Pod\n```\nSecond:\n```bash\nkubectl get pods \\\n  -n payments\n```\nDone.",
			allowUnclosedEOF: true,
			want:             "kubectl get pods \\\n  -n payments",
			wantOK:           true,
		},
		{
			name:             "quad backticks contain nested triple backticks",
			markdown:         "````markdown\nExample:\n```bash\necho hi\n```\n````\n",
			allowUnclosedEOF: true,
			want:             "Example:\n```bash\necho hi\n```",
			wantOK:           true,
		},
		{
			name:             "tilde fence contains nested backticks and closes with longer tilde fence",
			markdown:         "~~~sh\n```not-a-fence```\necho ok\n~~~~~   \t\n",
			allowUnclosedEOF: true,
			want:             "```not-a-fence```\necho ok",
			wantOK:           true,
		},
		{
			name:             "up to 3 leading spaces strip matching opening indent from body",
			markdown:         "1. Step:\n   ```bash\n   kubectl logs pod/a\n     --tail=50\n   ```\n",
			allowUnclosedEOF: true,
			want:             "kubectl logs pod/a\n  --tail=50",
			wantOK:           true,
		},
		{
			name:             "4 leading spaces is indented code not fence",
			markdown:         "    ```bash\n    echo nope\n    ```\n",
			allowUnclosedEOF: true,
			want:             "",
			wantOK:           false,
		},
		{
			name:             "closing fence with trailing non-space text is treated as body",
			markdown:         "```bash\necho 1\n``` not-closing\necho 2\n```\n",
			allowUnclosedEOF: true,
			want:             "echo 1\n``` not-closing\necho 2",
			wantOK:           true,
		},
		{
			name:             "streaming ignores unclosed trailing fence when no prior block",
			markdown:         "Working:\n```bash\nkubectl get po",
			allowUnclosedEOF: false,
			want:             "",
			wantOK:           false,
		},
		{
			name:             "finalized treats EOF as closing fence for unclosed block",
			markdown:         "Working:\n```bash\nkubectl get po\n",
			allowUnclosedEOF: true,
			want:             "kubectl get po",
			wantOK:           true,
		},
		{
			name:             "streaming returns earlier closed block when trailing block is unclosed",
			markdown:         "```yaml\nname: prior\n```\nNext:\n```bash\nkubectl describe",
			allowUnclosedEOF: false,
			want:             "name: prior",
			wantOK:           true,
		},
		{
			name:             "finalized picks later unclosed block over earlier closed block",
			markdown:         "```yaml\nname: prior\n```\nNext:\n```bash\nkubectl describe",
			allowUnclosedEOF: true,
			want:             "kubectl describe",
			wantOK:           true,
		},
		{
			name:             "CRLF normalized and empty closed block handled",
			markdown:         "```bash\r\n```\r\n",
			allowUnclosedEOF: true,
			want:             "",
			wantOK:           true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := ExtractLastFencedCodeBlock(tc.markdown, tc.allowUnclosedEOF)
			if ok != tc.wantOK || got != tc.want {
				t.Errorf("ExtractLastFencedCodeBlock(..., %v) = (%q, %v), want (%q, %v)",
					tc.allowUnclosedEOF, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
