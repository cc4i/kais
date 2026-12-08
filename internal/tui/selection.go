package tui

import (
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
)

const (
	// MultiClickThreshold defines the maximum interval between clicks for double- and triple-click detection.
	MultiClickThreshold = 400 * time.Millisecond
)

// SelectionPane identifies which workspace pane owns an active mouse selection.
type SelectionPane int

const (
	// SelectionPaneNone indicates no active pane selection.
	SelectionPaneNone SelectionPane = iota
	// SelectionPaneCanvas indicates a selection inside the left workspace canvas inner viewport.
	SelectionPaneCanvas
	// SelectionPaneKopilot indicates a selection inside the right Kopilot transcript viewport.
	SelectionPaneKopilot
)

// WrapJoinKind describes how a visual line joins to its immediately preceding visual line.
type WrapJoinKind uint8

const (
	// WrapJoinNewline indicates an explicit newline boundary (starts a new logical line).
	WrapJoinNewline WrapJoinKind = iota
	// WrapJoinSpace indicates a word-boundary soft wrap (rejoin with " " after stripping ContPrefixCols).
	WrapJoinSpace
	// WrapJoinHard indicates a mid-token forced wrap (rejoin with "" after stripping ContPrefixCols).
	WrapJoinHard
)

// PaneRect represents an inclusive-origin, exclusive-extent zero-based terminal rectangle.
type PaneRect struct {
	X, Y, W, H int
}

func (r PaneRect) empty() bool {
	return r.W <= 0 || r.H <= 0
}

func (r PaneRect) contains(x, y int) bool {
	if r.empty() {
		return false
	}
	return x >= r.X && x < r.X+r.W && y >= r.Y && y < r.Y+r.H
}

func (r PaneRect) clamp(x, y int) (int, int) {
	if r.empty() {
		return r.X, r.Y
	}
	cx := min(max(x, r.X), r.X+r.W-1)
	cy := min(max(y, r.Y), r.Y+r.H-1)
	return cx, cy
}

// PaneGeometry pairs a clickable Hit rectangle with the screen-space origin and extent of
// rendered content columns/rows (which can differ from Hit.X on unframed split panes where
// the divider drag hitbox claims the adjacent column).
type PaneGeometry struct {
	Hit      PaneRect
	ContentX int
	ContentY int
	ContentW int
	ContentH int
}

func (g PaneGeometry) contains(x, y int) bool {
	if g.Hit.empty() || g.ContentW <= 0 || g.ContentH <= 0 {
		return false
	}
	return g.Hit.contains(x, y)
}

func (g PaneGeometry) screenToContent(x, y int) (row, col int) {
	if g.ContentW <= 0 || g.ContentH <= 0 {
		return 0, 0
	}
	col = min(max(x-g.ContentX, 0), g.ContentW-1)
	row = min(max(y-g.ContentY, 0), g.ContentH-1)
	return row, col
}

// SelectableLine pairs an SGR-styled visual line with soft-wrap continuation metadata.
type SelectableLine struct {
	Styled         string
	WrapJoin       WrapJoinKind
	ContPrefixCols int
}

type selectionState struct {
	pane      SelectionPane
	geom      PaneGeometry
	anchorRow int
	anchorCol int
	headRow   int
	headCol   int
	hasRange  bool
	dragging  bool
	dragMoved bool
	snapshot  []SelectableLine
}

func (s selectionState) active() bool {
	return s.pane != SelectionPaneNone && (s.dragging || s.hasRange)
}

func (s selectionState) hasSelection() bool {
	return s.pane != SelectionPaneNone && s.hasRange
}

func (s selectionState) normalized() (r0, c0, r1, c1 int) {
	r0, c0 = s.anchorRow, s.anchorCol
	r1, c1 = s.headRow, s.headCol
	if r0 > r1 || (r0 == r1 && c0 > c1) {
		r0, r1 = r1, r0
		c0, c1 = c1, c0
	}
	return r0, c0, r1, c1
}

func (s selectionState) rowSpan(row, width int) (startCol, endCol int, ok bool) {
	if !s.hasSelection() || width <= 0 {
		return 0, 0, false
	}
	r0, c0, r1, c1 := s.normalized()
	if row < r0 || row > r1 {
		return 0, 0, false
	}
	switch {
	case r0 == r1:
		startCol, endCol = c0, c1
	case row == r0:
		startCol, endCol = c0, width-1
	case row == r1:
		startCol, endCol = 0, c1
	default:
		startCol, endCol = 0, width-1
	}
	if startCol >= width || endCol < 0 {
		return 0, 0, false
	}
	startCol = max(startCol, 0)
	endCol = min(endCol, width-1)
	if startCol > endCol {
		return 0, 0, false
	}
	return startCol, endCol, true
}

func (s *selectionState) clear() {
	*s = selectionState{}
}

// HighlightStyledLine applies a high-contrast SGR selection highlight over display columns
// [startCol, endCol] inclusive while preserving exact display width (bounded by maxWidth),
// double-width runes, and surrounding SGR colors (SGR-only output).
func HighlightStyledLine(styledLine string, startCol, endCol, maxWidth int, theme Theme) string {
	if maxWidth <= 0 {
		return ""
	}
	clean := StripNonSGR(styledLine)
	if endCol < startCol || endCol < 0 || startCol >= maxWidth {
		return clipSingleStyledLine(clean, maxWidth)
	}
	startCol = max(startCol, 0)
	endCol = min(endCol, maxWidth-1)
	if startCol > endCol {
		return clipSingleStyledLine(clean, maxWidth)
	}

	def := DefaultTheme()
	hlStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color(nonEmpty(theme.TableCursorFg, def.TableCursorFg))).
		Background(lipgloss.Color(nonEmpty(theme.TableCursorBg, def.TableCursorBg)))

	var (
		out                  strings.Builder
		activeSGR            strings.Builder
		hlBuf                strings.Builder
		col                  int
		inHighlight          bool
		hadActiveSGRBeforeHL bool
		needRestoreSGR       bool
		clipped              bool
	)
	out.Grow(len(clean) + 32)

	flushHighlight := func() {
		if !inHighlight {
			return
		}
		if hlBuf.Len() > 0 {
			if hadActiveSGRBeforeHL {
				out.WriteString("\x1b[0m")
			}
			out.WriteString(hlStyle.Render(hlBuf.String()))
			hlBuf.Reset()
		}
		inHighlight = false
		hadActiveSGRBeforeHL = false
		needRestoreSGR = true
	}

	for i := 0; i < len(clean); {
		if clean[i] == 0x1b {
			next, isSGR := consumeESC(clean, i, true)
			if isSGR {
				seq := clean[i:next]
				updateActiveSGR(&activeSGR, seq)
				if !inHighlight && !needRestoreSGR {
					out.WriteString(seq)
				}
			}
			i = next
			continue
		}

		r, size := utf8.DecodeRuneInString(clean[i:])
		i += size
		if r == '\n' {
			continue
		}
		rw := runeDisplayWidth(r)
		if rw <= 0 {
			if inHighlight {
				hlBuf.WriteRune(r)
			} else {
				if needRestoreSGR {
					if activeSGR.Len() > 0 {
						out.WriteString(activeSGR.String())
					}
					needRestoreSGR = false
				}
				out.WriteRune(r)
			}
			continue
		}

		if col+rw > maxWidth {
			clipped = true
			break
		}

		if col <= endCol && col+rw-1 >= startCol {
			if !inHighlight {
				inHighlight = true
				hadActiveSGRBeforeHL = activeSGR.Len() > 0
			}
			hlBuf.WriteRune(r)
		} else {
			if inHighlight {
				flushHighlight()
			}
			if needRestoreSGR {
				if activeSGR.Len() > 0 {
					out.WriteString(activeSGR.String())
				}
				needRestoreSGR = false
			}
			out.WriteRune(r)
		}
		col += rw
	}

	if inHighlight {
		flushHighlight()
	} else if clipped && activeSGR.Len() > 0 && !needRestoreSGR {
		out.WriteString("\x1b[0m")
	}
	return out.String()
}

func clipSingleStyledLine(clean string, maxWidth int) string {
	var (
		out       strings.Builder
		activeSGR strings.Builder
		col       int
		clipped   bool
	)
	out.Grow(len(clean))
	for i := 0; i < len(clean); {
		if clean[i] == 0x1b {
			next, isSGR := consumeESC(clean, i, true)
			if isSGR {
				seq := clean[i:next]
				updateActiveSGR(&activeSGR, seq)
				out.WriteString(seq)
			}
			i = next
			continue
		}
		r, size := utf8.DecodeRuneInString(clean[i:])
		i += size
		if r == '\n' {
			continue
		}
		rw := runeDisplayWidth(r)
		if rw > 0 && col+rw > maxWidth {
			clipped = true
			break
		}
		out.WriteRune(r)
		col += rw
	}
	if clipped && activeSGR.Len() > 0 {
		out.WriteString("\x1b[0m")
	}
	return out.String()
}

func updateActiveSGR(active *strings.Builder, seq string) {
	if len(seq) < 3 || seq[0] != 0x1b || seq[1] != '[' || seq[len(seq)-1] != 'm' {
		return
	}
	params := seq[2 : len(seq)-1]
	if params == "" {
		active.Reset()
		return
	}
	parts := strings.Split(params, ";")
	lastReset := -1
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		if (p == "38" || p == "48" || p == "58") && i+1 < len(parts) {
			switch parts[i+1] {
			case "5":
				i += 2
				continue
			case "2":
				i += 4
				continue
			}
		}
		if isSGRResetParam(p) {
			lastReset = i
		}
	}
	switch {
	case lastReset < 0:
		active.WriteString(seq)
	case lastReset == len(parts)-1:
		active.Reset()
	default:
		active.Reset()
		active.WriteString("\x1b[")
		active.WriteString(strings.Join(parts[lastReset+1:], ";"))
		active.WriteByte('m')
	}
}

func isSGRResetParam(p string) bool {
	if p == "" {
		return true
	}
	for i := 0; i < len(p); i++ {
		if p[i] != '0' {
			return false
		}
	}
	return true
}

func runeDisplayWidth(r rune) int {
	if r >= 0x20 && r < 0x7f {
		return 1
	}
	return lipgloss.Width(string(r))
}

type cellRune struct {
	r        rune
	startCol int
	endCol   int
}

func plainLineCells(styled string) (cells []cellRune, trimmedEndCol int) {
	plain := SanitizeMultiline(styled)
	col := 0
	for _, r := range plain {
		if r == '\n' {
			continue
		}
		rw := runeDisplayWidth(r)
		if rw <= 0 {
			if len(cells) > 0 {
				prev := cells[len(cells)-1]
				cells = append(cells, cellRune{r: r, startCol: prev.startCol, endCol: prev.endCol})
			}
			continue
		}
		cells = append(cells, cellRune{r: r, startCol: col, endCol: col + rw - 1})
		col += rw
		if r != ' ' {
			trimmedEndCol = col
		}
	}
	return cells, trimmedEndCol
}

func extractCellsRange(cells []cellRune, startCol, endCol int) string {
	if len(cells) == 0 || endCol < startCol {
		return ""
	}
	var b strings.Builder
	for _, c := range cells {
		if c.startCol <= endCol && c.endCol >= startCol {
			b.WriteRune(c.r)
		}
	}
	return b.String()
}

func extractSelection(lines []SelectableLine, r0, c0, r1, c1 int) string {
	if len(lines) == 0 {
		return ""
	}
	if r0 > r1 || (r0 == r1 && c0 > c1) {
		r0, r1 = r1, r0
		c0, c1 = c1, c0
	}
	if r1 < 0 || r0 >= len(lines) {
		return ""
	}
	if r0 < 0 {
		r0 = 0
		c0 = 0
	}
	if r1 >= len(lines) {
		r1 = len(lines) - 1
		c1 = math.MaxInt
	}
	if c0 < 0 {
		c0 = 0
	}
	if r0 == r1 && c1 < 0 {
		return ""
	}

	multiLine := r0 < r1
	var out strings.Builder
	prevRowNonEmpty := false

	for r := r0; r <= r1; r++ {
		startCol := 0
		endCol := math.MaxInt
		if r == r0 {
			startCol = c0
		}
		if r == r1 {
			endCol = c1
		}

		line := lines[r]
		cells, trimmedEndCol := plainLineCells(line.Styled)

		rejoin := r > r0 && line.WrapJoin != WrapJoinNewline && startCol <= line.ContPrefixCols
		effStart := startCol
		if rejoin {
			effStart = max(startCol, line.ContPrefixCols)
		}

		seg := extractCellsRange(cells, effStart, endCol)
		if multiLine || endCol >= trimmedEndCol-1 {
			seg = strings.TrimRight(seg, " ")
		}

		if r == r0 {
			out.WriteString(seg)
			prevRowNonEmpty = seg != ""
			continue
		}

		if rejoin {
			if seg != "" {
				if prevRowNonEmpty && line.WrapJoin == WrapJoinSpace {
					out.WriteByte(' ')
				}
				out.WriteString(seg)
				prevRowNonEmpty = true
			}
			continue
		}

		out.WriteByte('\n')
		out.WriteString(seg)
		prevRowNonEmpty = seg != ""
	}
	return out.String()
}

func isK8sTokenRune(r rune) bool {
	if unicode.IsLetter(r) || unicode.IsDigit(r) {
		return true
	}
	switch r {
	case '-', '.', '/', '_', ':':
		return true
	default:
		return false
	}
}

func findCellAtCol(cells []cellRune, col int) int {
	for i, c := range cells {
		if c.startCol <= col && col <= c.endCol {
			return i
		}
	}
	return -1
}

func lastVisibleCellIdx(cells []cellRune) int {
	for i := len(cells) - 1; i >= 0; i-- {
		if cells[i].r != ' ' {
			return i
		}
	}
	return -1
}

func firstCellAtOrAfterCol(cells []cellRune, col int) int {
	for i, c := range cells {
		if c.startCol >= col {
			return i
		}
	}
	return -1
}

type tokenCell struct {
	row  int
	cell cellRune
}

func doubleClickTokenRange(lines []SelectableLine, row, col int) (r0, c0, r1, c1 int, ok bool) {
	if row < 0 || row >= len(lines) || col < 0 {
		return 0, 0, 0, 0, false
	}
	cells, _ := plainLineCells(lines[row].Styled)
	idx := findCellAtCol(cells, col)
	if idx < 0 || !isK8sTokenRune(cells[idx].r) {
		return 0, 0, 0, 0, false
	}
	if lines[row].WrapJoin != WrapJoinNewline && col < lines[row].ContPrefixCols {
		return 0, 0, 0, 0, false
	}

	var leftRev []tokenCell
	curRow := row
	curCells := cells
	curIdx := idx
	for {
		leftRev = append(leftRev, tokenCell{row: curRow, cell: curCells[curIdx]})
		minCol := 0
		if lines[curRow].WrapJoin != WrapJoinNewline {
			minCol = lines[curRow].ContPrefixCols
		}
		if curIdx > 0 && curCells[curIdx-1].startCol >= minCol && isK8sTokenRune(curCells[curIdx-1].r) {
			curIdx--
			continue
		}
		if curRow > 0 && lines[curRow].WrapJoin == WrapJoinHard && curCells[curIdx].startCol == lines[curRow].ContPrefixCols {
			prevRow := curRow - 1
			prevCells, _ := plainLineCells(lines[prevRow].Styled)
			prevLast := lastVisibleCellIdx(prevCells)
			if prevLast >= 0 && isK8sTokenRune(prevCells[prevLast].r) {
				curRow = prevRow
				curCells = prevCells
				curIdx = prevLast
				continue
			}
		}
		break
	}

	tok := make([]tokenCell, 0, len(leftRev)+8)
	for i := len(leftRev) - 1; i >= 0; i-- {
		tok = append(tok, leftRev[i])
	}

	curRow = row
	curCells = cells
	curIdx = idx
	for {
		if curIdx+1 < len(curCells) && isK8sTokenRune(curCells[curIdx+1].r) {
			curIdx++
			tok = append(tok, tokenCell{row: curRow, cell: curCells[curIdx]})
			continue
		}
		curLast := lastVisibleCellIdx(curCells)
		if curIdx == curLast && curRow+1 < len(lines) && lines[curRow+1].WrapJoin == WrapJoinHard {
			nextRow := curRow + 1
			nextCells, _ := plainLineCells(lines[nextRow].Styled)
			nextStart := firstCellAtOrAfterCol(nextCells, lines[nextRow].ContPrefixCols)
			if nextStart >= 0 && nextCells[nextStart].startCol == lines[nextRow].ContPrefixCols && isK8sTokenRune(nextCells[nextStart].r) {
				curRow = nextRow
				curCells = nextCells
				curIdx = nextStart
				tok = append(tok, tokenCell{row: curRow, cell: curCells[curIdx]})
				continue
			}
		}
		break
	}

	end := len(tok) - 1
	for end >= 0 && (tok[end].cell.r == '.' || tok[end].cell.r == ':') {
		end--
	}
	if end >= 0 {
		tok = tok[:end+1]
	}

	first := tok[0]
	last := tok[len(tok)-1]
	return first.row, first.cell.startCol, last.row, last.cell.endCol, true
}

func tripleClickLineRange(lines []SelectableLine, row int) (r0, c0, r1, c1 int, ok bool) {
	if row < 0 || row >= len(lines) {
		return 0, 0, 0, 0, false
	}
	r0 = row
	for r0 > 0 && lines[r0].WrapJoin != WrapJoinNewline {
		r0--
	}
	r1 = row
	for r1+1 < len(lines) && lines[r1+1].WrapJoin != WrapJoinNewline {
		r1++
	}
	c0 = max(lines[r0].ContPrefixCols, 0)
	if strings.TrimSpace(extractSelection(lines, r0, c0, r1, math.MaxInt)) == "" {
		return 0, 0, 0, 0, false
	}
	_, trimmedEndCol := plainLineCells(lines[r1].Styled)
	c1 = max(trimmedEndCol-1, 0)
	if r0 == r1 && c0 > c1 {
		c0 = 0
	}
	return r0, c0, r1, c1, true
}

// ExtractLastFencedCodeBlock extracts the body of the most recent CommonMark fenced code block
// (``` or ~~~) from raw Markdown text. When allowUnclosedEOF is false (active streaming),
// unclosed trailing fences are ignored.
func ExtractLastFencedCodeBlock(markdown string, allowUnclosedEOF bool) (string, bool) {
	if markdown == "" {
		return "", false
	}
	normalized := strings.ReplaceAll(markdown, "\r\n", "\n")
	normalized = strings.ReplaceAll(normalized, "\r", "\n")
	normalized = strings.TrimSuffix(normalized, "\n")
	lines := strings.Split(normalized, "\n")

	var (
		inFence    bool
		fenceChar  byte
		fenceLen   int
		openIndent int
		bodyLines  []string
		lastBody   string
		found      bool
	)

	for _, line := range lines {
		if !inFence {
			if ch, n, indent, ok := parseOpeningFence(line); ok {
				inFence = true
				fenceChar = ch
				fenceLen = n
				openIndent = indent
				bodyLines = bodyLines[:0]
			}
			continue
		}

		if isClosingFence(line, fenceChar, fenceLen) {
			lastBody = strings.Join(bodyLines, "\n")
			found = true
			inFence = false
			continue
		}

		bodyLines = append(bodyLines, stripUpToSpaces(line, openIndent))
	}

	if inFence && allowUnclosedEOF {
		lastBody = strings.Join(bodyLines, "\n")
		found = true
	}

	if !found {
		return "", false
	}
	return lastBody, true
}

func parseOpeningFence(line string) (ch byte, length int, indent int, ok bool) {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || (line[i] != '`' && line[i] != '~') {
		return 0, 0, 0, false
	}
	ch = line[i]
	j := i
	for j < len(line) && line[j] == ch {
		j++
	}
	length = j - i
	if length < 3 {
		return 0, 0, 0, false
	}
	if ch == '`' && strings.IndexByte(line[j:], '`') >= 0 {
		return 0, 0, 0, false
	}
	return ch, length, i, true
}

func isClosingFence(line string, fenceChar byte, minLen int) bool {
	i := 0
	for i < len(line) && i < 3 && line[i] == ' ' {
		i++
	}
	if i >= len(line) || line[i] != fenceChar {
		return false
	}
	j := i
	for j < len(line) && line[j] == fenceChar {
		j++
	}
	if j-i < minLen {
		return false
	}
	for j < len(line) {
		if line[j] != ' ' && line[j] != '\t' {
			return false
		}
		j++
	}
	return true
}

func stripUpToSpaces(line string, maxSpaces int) string {
	i := 0
	for i < len(line) && i < maxSpaces && line[i] == ' ' {
		i++
	}
	return line[i:]
}
