package tui

import (
	"crypto/sha256"
	"slices"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"charm.land/glamour/v2"
)

const (
	defaultMarkdownStyle = "dark"
	lightMarkdownStyle   = "light"
	minMarkdownWrapWidth = 20
	maxMarkdownEntries   = 256
)

type markdownCacheKey struct {
	entryID string
	hash    [sha256.Size]byte
	width   int
}

type markdownCacheEntry struct {
	rendered string
	lines    []SelectableLine
}

// MarkdownCache renders Markdown into SGR-styled terminal output using Glamour v2's
// static dark or light style (zero environment/terminal color probing), strips non-SGR sequences
// such as OSC 8 hyperlinks, caches outputs alongside source-anchored soft-wrap metadata,
// and keys entries by (entryID, sha256(content), width).
type MarkdownCache struct {
	mu          sync.Mutex
	style       string
	entries     map[markdownCacheKey]markdownCacheEntry
	order       []markdownCacheKey
	renderers   map[int]*glamour.TermRenderer
	hits        int
	renderCount int
}

// NewMarkdownCache initializes a bounded thread-safe Glamour v2 Markdown cache using the default dark style.
func NewMarkdownCache() *MarkdownCache {
	return NewMarkdownCacheForTheme(DefaultTheme())
}

// NewMarkdownCacheForTheme initializes a bounded thread-safe Glamour v2 Markdown cache selecting
// static "light" or "dark" style strictly from theme.IsLight() (zero terminal/env probing).
func NewMarkdownCacheForTheme(theme Theme) *MarkdownCache {
	style := defaultMarkdownStyle
	if theme.IsLight() {
		style = lightMarkdownStyle
	}
	return &MarkdownCache{
		style:     style,
		entries:   make(map[markdownCacheKey]markdownCacheEntry),
		renderers: make(map[int]*glamour.TermRenderer),
	}
}

// Style returns the static Glamour style ("dark" or "light") configured for this cache.
func (c *MarkdownCache) Style() string {
	if c == nil || c.style == "" {
		return defaultMarkdownStyle
	}
	return c.style
}

// Render converts Markdown content to stripped SGR output wrapped at width, returning cached
// output on repeated identical calls.
func (c *MarkdownCache) Render(entryID, content string, width int) string {
	return c.renderEntry(entryID, content, width).rendered
}

// RenderSelectable converts Markdown content to stripped SGR lines annotated with
// source-anchored soft-wrap continuation metadata, sharing the exact cache entry with Render
// and returning a defensive slice copy.
func (c *MarkdownCache) RenderSelectable(entryID, content string, width int) []SelectableLine {
	entry := c.renderEntry(entryID, content, width)
	if len(entry.lines) == 0 {
		return []SelectableLine{}
	}
	return slices.Clone(entry.lines)
}

func (c *MarkdownCache) renderEntry(entryID, content string, width int) markdownCacheEntry {
	if c == nil {
		plain := SanitizeMultiline(content)
		return markdownCacheEntry{
			rendered: plain,
			lines:    plainSelectableLines(strings.Split(plain, "\n")),
		}
	}
	wrapWidth := max(width, minMarkdownWrapWidth)
	key := markdownCacheKey{
		entryID: entryID,
		hash:    sha256.Sum256([]byte(content)),
		width:   wrapWidth,
	}

	c.mu.Lock()
	if cached, ok := c.entries[key]; ok {
		c.hits++
		c.mu.Unlock()
		return cached
	}
	renderer, err := c.rendererForWidthLocked(wrapWidth)
	c.renderCount++
	c.mu.Unlock()

	var (
		out   string
		lines []SelectableLine
	)
	if err != nil {
		out = SanitizeMultiline(content)
		lines = plainSelectableLines(strings.Split(out, "\n"))
	} else {
		rendered, renderErr := renderer.Render(content)
		if renderErr != nil {
			out = SanitizeMultiline(content)
			lines = plainSelectableLines(strings.Split(out, "\n"))
		} else {
			out = strings.TrimRight(StripNonSGR(rendered), "\n")
			rawLines := strings.Split(strings.TrimRight(out, "\n "), "\n")
			lines = classifyGlamourWraps(content, rawLines)
		}
	}

	entry := markdownCacheEntry{
		rendered: out,
		lines:    lines,
	}

	c.mu.Lock()
	if _, exists := c.entries[key]; !exists {
		if len(c.order) >= maxMarkdownEntries {
			evict := c.order[0]
			c.order = c.order[1:]
			delete(c.entries, evict)
		}
		c.entries[key] = entry
		c.order = append(c.order, key)
	}
	c.mu.Unlock()

	return entry
}

// CacheHits returns the cumulative count of cached render hits.
func (c *MarkdownCache) CacheHits() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hits
}

// RenderCount returns the cumulative count of uncached Glamour renders attempted.
func (c *MarkdownCache) RenderCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.renderCount
}

func (c *MarkdownCache) rendererForWidthLocked(wrapWidth int) (*glamour.TermRenderer, error) {
	if r, ok := c.renderers[wrapWidth]; ok {
		return r, nil
	}
	style := c.style
	if style == "" {
		style = defaultMarkdownStyle
	}
	// Static built-in style only: automatic terminal background queries and env styles
	// are prohibited because they violate SSH & SGR safety invariants.
	r, err := glamour.NewTermRenderer(
		glamour.WithStandardStyle(style),
		glamour.WithWordWrap(wrapWidth),
	)
	if err != nil {
		return nil, err
	}
	c.renderers[wrapWidth] = r
	return r, nil
}

func plainSelectableLines(rawLines []string) []SelectableLine {
	out := make([]SelectableLine, len(rawLines))
	for i, line := range rawLines {
		out[i] = SelectableLine{
			Styled:   StripNonSGR(line),
			WrapJoin: WrapJoinNewline,
		}
	}
	return out
}

type markdownSourceBlock struct {
	text    string
	altText string
	prose   bool
}

type blockPosState struct {
	textPos int
	altPos  int
}

func classifyGlamourWraps(source string, renderedLines []string) []SelectableLine {
	out := make([]SelectableLine, len(renderedLines))
	if len(renderedLines) == 0 {
		return out
	}

	blocks := parseMarkdownSourceBlocks(source)
	blockCursor := 0
	prevBlock := -1
	prevPos := blockPosState{textPos: -1, altPos: -1}
	prevTok := ""
	prevTrim := ""

	for i, raw := range renderedLines {
		styled := StripNonSGR(raw)
		plain := SanitizeMultiline(styled)
		leadCols := countLeadingASCIISpaces(plain)
		trim := strings.TrimSpace(plain)

		if trim == "" {
			out[i] = SelectableLine{
				Styled:   styled,
				WrapJoin: WrapJoinNewline,
			}
			if prevBlock >= 0 {
				blockCursor = prevBlock + 1
			}
			prevBlock = -1
			prevPos = blockPosState{textPos: -1, altPos: -1}
			prevTok = ""
			prevTrim = ""
			continue
		}

		firstTok, lastTok := firstAndLastToken(trim)
		join := WrapJoinNewline
		contPrefix := 0

		if i > 0 && prevTrim != "" && prevBlock >= 0 && !isRenderedStructuralStart(trim) {
			if kind, nextPos, ok := matchBlockContinuation(blocks[prevBlock], prevPos, prevTok, firstTok, trim); ok {
				join = kind
				contPrefix = leadCols
				prevPos = nextPos
			}
		}

		if join == WrapJoinNewline {
			searchStart := blockCursor
			if prevBlock >= 0 {
				searchStart = prevBlock + 1
			}
			matched, nextPos := findMatchingBlock(blocks, searchStart, trim)
			if matched < 0 && prevBlock >= 0 {
				if pos, ok := matchLineInBlock(blocks[prevBlock], prevPos, trim); ok {
					matched = prevBlock
					nextPos = pos
				}
			}
			if matched >= 0 {
				blockCursor = matched
				prevBlock = matched
				prevPos = nextPos
			} else {
				prevBlock = -1
				prevPos = blockPosState{textPos: -1, altPos: -1}
			}
		}

		out[i] = SelectableLine{
			Styled:         styled,
			WrapJoin:       join,
			ContPrefixCols: contPrefix,
		}
		prevTok = lastTok
		prevTrim = trim
	}

	return out
}

func parseMarkdownSourceBlocks(source string) []markdownSourceBlock {
	clean := SanitizeMultiline(source)
	srcLines := strings.Split(clean, "\n")

	var (
		blocks    []markdownSourceBlock
		paraLines []string
		inFence   bool
		fenceChar byte
		fenceLen  int
	)

	flushPara := func() {
		if len(paraLines) == 0 {
			return
		}
		joined := strings.Join(paraLines, " ")
		text := stripInlineMarkdown(joined, false)
		alt := stripInlineMarkdown(joined, true)
		if text != "" || alt != "" {
			blocks = append(blocks, markdownSourceBlock{
				text:    text,
				altText: alt,
				prose:   true,
			})
		}
		paraLines = paraLines[:0]
	}

	for _, rawLine := range srcLines {
		if inFence {
			if isClosingFence(rawLine, fenceChar, fenceLen) {
				inFence = false
				continue
			}
			if codeLine := strings.TrimSpace(rawLine); codeLine != "" {
				blocks = append(blocks, markdownSourceBlock{
					text:    codeLine,
					altText: codeLine,
					prose:   false,
				})
			}
			continue
		}

		if ch, n, _, ok := parseOpeningFence(rawLine); ok {
			flushPara()
			inFence = true
			fenceChar = ch
			fenceLen = n
			continue
		}

		trim := strings.TrimSpace(rawLine)
		if trim == "" || isMarkdownThematicBreak(trim) {
			flushPara()
			continue
		}

		if heading, ok := stripATXHeadingMarker(trim); ok {
			flushPara()
			if text := stripInlineMarkdown(heading, false); text != "" {
				blocks = append(blocks, markdownSourceBlock{
					text:    text,
					altText: stripInlineMarkdown(heading, true),
					prose:   false,
				})
			}
			continue
		}

		if strings.HasPrefix(trim, ">") {
			flushPara()
			quote := strings.TrimSpace(strings.TrimLeft(trim, ">"))
			if text := stripInlineMarkdown(quote, false); text != "" {
				blocks = append(blocks, markdownSourceBlock{
					text:    text,
					altText: stripInlineMarkdown(quote, true),
					prose:   false,
				})
			}
			continue
		}

		if strings.HasPrefix(trim, "|") {
			flushPara()
			row := collapseSpaces(trim)
			blocks = append(blocks, markdownSourceBlock{
				text:    row,
				altText: row,
				prose:   false,
			})
			continue
		}

		if item, ok := stripMarkdownListMarker(trim); ok {
			flushPara()
			if item != "" {
				paraLines = append(paraLines, item)
			}
			continue
		}

		paraLines = append(paraLines, trim)
	}
	flushPara()
	return blocks
}

func isMarkdownThematicBreak(trim string) bool {
	if len(trim) < 3 {
		return false
	}
	var ch byte
	count := 0
	for i := 0; i < len(trim); i++ {
		c := trim[i]
		if c == ' ' || c == '\t' {
			continue
		}
		if c != '-' && c != '*' && c != '_' {
			return false
		}
		if ch == 0 {
			ch = c
		} else if c != ch {
			return false
		}
		count++
	}
	return count >= 3
}

func stripATXHeadingMarker(trim string) (string, bool) {
	i := 0
	for i < len(trim) && i < 6 && trim[i] == '#' {
		i++
	}
	if i == 0 {
		return "", false
	}
	if i < len(trim) && trim[i] != ' ' && trim[i] != '\t' {
		return "", false
	}
	rest := strings.TrimSpace(trim[i:])
	rest = strings.TrimSpace(strings.TrimRight(rest, "#"))
	return rest, true
}

func stripMarkdownListMarker(trim string) (string, bool) {
	if len(trim) >= 2 && (trim[0] == '-' || trim[0] == '*' || trim[0] == '+') && trim[1] == ' ' {
		return strings.TrimSpace(trim[2:]), true
	}
	i := 0
	for i < len(trim) && trim[i] >= '0' && trim[i] <= '9' {
		i++
	}
	if i > 0 && i+1 < len(trim) && (trim[i] == '.' || trim[i] == ')') && trim[i+1] == ' ' {
		return strings.TrimSpace(trim[i+2:]), true
	}
	return "", false
}

func stripInlineMarkdown(s string, includeURL bool) string {
	var b strings.Builder
	b.Grow(len(s))

	for i := 0; i < len(s); {
		switch s[i] {
		case '`':
			ticks := 0
			for i+ticks < len(s) && s[i+ticks] == '`' {
				ticks++
			}
			delim := s[i : i+ticks]
			if end := strings.Index(s[i+ticks:], delim); end >= 0 {
				b.WriteString(s[i+ticks : i+ticks+end])
				i += ticks + end + ticks
				continue
			}
			i += ticks
		case '!', '[':
			start := i
			if s[i] == '!' {
				if i+1 >= len(s) || s[i+1] != '[' {
					b.WriteByte(s[i])
					i++
					continue
				}
				start = i + 1
			}
			if label, url, nextIdx, ok := parseInlineLink(s, start); ok {
				cleanLabel := stripInlineMarkdown(label, false)
				cleanURL := strings.TrimSpace(url)
				b.WriteString(cleanLabel)
				if includeURL && cleanURL != "" {
					if cleanLabel != "" {
						b.WriteByte(' ')
					}
					b.WriteString(cleanURL)
				}
				i = nextIdx
				continue
			}
			b.WriteByte(s[i])
			i++
		case '*':
			if i+1 < len(s) && s[i+1] == '*' {
				i += 2
				continue
			}
			prevSpace := i == 0 || s[i-1] == ' '
			nextSpace := i+1 >= len(s) || s[i+1] == ' '
			if prevSpace && nextSpace {
				b.WriteByte('*')
			}
			i++
		case '_':
			if i+1 < len(s) && s[i+1] == '_' {
				i += 2
				continue
			}
			if isWordByte(s, i-1) && isWordByte(s, i+1) {
				b.WriteByte('_')
			}
			i++
		case '~':
			if i+1 < len(s) && s[i+1] == '~' {
				i += 2
				continue
			}
			b.WriteByte('~')
			i++
		default:
			b.WriteByte(s[i])
			i++
		}
	}

	return collapseSpaces(b.String())
}

func parseInlineLink(s string, openBracket int) (label, url string, nextIdx int, ok bool) {
	if openBracket >= len(s) || s[openBracket] != '[' {
		return "", "", 0, false
	}
	closeBracket := -1
	depth := 0
	for i := openBracket; i < len(s); i++ {
		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
			if depth == 0 {
				closeBracket = i
			}
		}
		if closeBracket >= 0 {
			break
		}
	}
	if closeBracket < 0 || closeBracket+1 >= len(s) || s[closeBracket+1] != '(' {
		return "", "", 0, false
	}
	closeParen := -1
	pDepth := 0
	for i := closeBracket + 1; i < len(s); i++ {
		switch s[i] {
		case '(':
			pDepth++
		case ')':
			pDepth--
			if pDepth == 0 {
				closeParen = i
			}
		}
		if closeParen >= 0 {
			break
		}
	}
	if closeParen < 0 {
		return "", "", 0, false
	}
	return s[openBracket+1 : closeBracket], s[closeBracket+2 : closeParen], closeParen + 1, true
}

func isWordByte(s string, idx int) bool {
	if idx < 0 || idx >= len(s) {
		return false
	}
	c := s[idx]
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
}

func collapseSpaces(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func countLeadingASCIISpaces(s string) int {
	n := 0
	for n < len(s) && s[n] == ' ' {
		n++
	}
	return n
}

func firstAndLastToken(trim string) (string, string) {
	fields := strings.Fields(trim)
	if len(fields) == 0 {
		return "", ""
	}
	return fields[0], fields[len(fields)-1]
}

func isRenderedStructuralStart(trim string) bool {
	if trim == "" {
		return false
	}
	if strings.HasPrefix(trim, "•") || strings.HasPrefix(trim, "│") || strings.HasPrefix(trim, ">") {
		return true
	}
	if len(trim) == 1 && (trim[0] == '-' || trim[0] == '*' || trim[0] == '+') {
		return true
	}
	if _, ok := stripMarkdownListMarker(trim); ok {
		return true
	}
	if _, ok := stripATXHeadingMarker(trim); ok {
		return true
	}
	r, _ := utf8.DecodeRuneInString(trim)
	switch r {
	case '─', '┌', '├', '└', '┬', '┼', '┴', '═', '╔', '╠', '╚':
		return true
	}
	return false
}

func stripRenderedStructuralPrefix(trim string) string {
	if strings.HasPrefix(trim, "•") {
		return strings.TrimSpace(strings.TrimPrefix(trim, "•"))
	}
	if strings.HasPrefix(trim, "│") {
		return strings.TrimSpace(strings.TrimPrefix(trim, "│"))
	}
	if strings.HasPrefix(trim, ">") {
		return strings.TrimSpace(strings.TrimLeft(trim, ">"))
	}
	if rest, ok := stripMarkdownListMarker(trim); ok {
		return rest
	}
	if rest, ok := stripATXHeadingMarker(trim); ok {
		return rest
	}
	return trim
}

func findMatchingBlock(blocks []markdownSourceBlock, startIdx int, trim string) (int, blockPosState) {
	for b := startIdx; b < len(blocks); b++ {
		if pos, ok := matchLineInBlock(blocks[b], blockPosState{textPos: 0, altPos: 0}, trim); ok {
			return b, pos
		}
	}
	return -1, blockPosState{textPos: -1, altPos: -1}
}

func matchLineInBlock(block markdownSourceBlock, start blockPosState, trim string) (blockPosState, bool) {
	clean := collapseSpaces(stripRenderedStructuralPrefix(trim))
	if clean == "" {
		return blockPosState{textPos: -1, altPos: -1}, false
	}

	next := blockPosState{textPos: -1, altPos: -1}
	matched := false
	if start.textPos >= 0 {
		if pos, ok := matchLineInVariant(block.text, start.textPos, clean); ok {
			next.textPos = pos
			matched = true
		}
	}
	if block.altText == block.text {
		next.altPos = next.textPos
		return next, matched
	}
	if start.altPos >= 0 {
		if pos, ok := matchLineInVariant(block.altText, start.altPos, clean); ok {
			next.altPos = pos
			matched = true
		}
	}
	return next, matched
}

func matchLineInVariant(haystack string, startPos int, clean string) (int, bool) {
	if startPos < 0 || startPos > len(haystack) {
		return -1, false
	}
	sub := haystack[startPos:]
	if idx := strings.Index(sub, clean); idx >= 0 {
		return startPos + idx + len(clean), true
	}
	fields := strings.Fields(clean)
	if len(fields) == 0 || !hasAlnumRune(clean) {
		return -1, false
	}
	pos := startPos
	for _, f := range fields {
		idx := strings.Index(haystack[pos:], f)
		if idx < 0 {
			return -1, false
		}
		pos += idx + len(f)
	}
	return pos, true
}

func hasAlnumRune(s string) bool {
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return true
		}
	}
	return false
}

func matchBlockContinuation(block markdownSourceBlock, prev blockPosState, prevTok, nextTok, nextTrim string) (WrapJoinKind, blockPosState, bool) {
	if prevTok == "" || nextTok == "" {
		return WrapJoinNewline, blockPosState{textPos: -1, altPos: -1}, false
	}
	cleanNext := collapseSpaces(nextTrim)

	if kind, next, ok := matchContinuationVariants(block, prev, cleanNext, func(haystack string, fromPos int) (WrapJoinKind, int, bool) {
		return matchExactContinuation(haystack, fromPos, block.prose, nextTok, cleanNext)
	}); ok {
		return kind, next, true
	}
	return matchContinuationVariants(block, prev, cleanNext, func(haystack string, fromPos int) (WrapJoinKind, int, bool) {
		return matchSuffixContinuation(haystack, fromPos, block.prose, prevTok, nextTok, cleanNext)
	})
}

func matchContinuationVariants(block markdownSourceBlock, prev blockPosState, cleanNext string, matcher func(haystack string, fromPos int) (WrapJoinKind, int, bool)) (WrapJoinKind, blockPosState, bool) {
	same := block.altText == block.text
	if kind, tPos, ok := matcher(block.text, prev.textPos); ok {
		aPos := tPos
		if !same {
			aPos = syncOtherVariantPos(block.altText, prev.altPos, cleanNext, matcher)
		}
		return kind, blockPosState{textPos: tPos, altPos: aPos}, true
	}
	if !same {
		if kind, aPos, ok := matcher(block.altText, prev.altPos); ok {
			tPos := syncOtherVariantPos(block.text, prev.textPos, cleanNext, matcher)
			return kind, blockPosState{textPos: tPos, altPos: aPos}, true
		}
	}
	return WrapJoinNewline, blockPosState{textPos: -1, altPos: -1}, false
}

func syncOtherVariantPos(haystack string, prevPos int, cleanNext string, matcher func(string, int) (WrapJoinKind, int, bool)) int {
	if _, pos, ok := matcher(haystack, prevPos); ok {
		return pos
	}
	if pos, ok := matchLineInVariant(haystack, max(prevPos, 0), cleanNext); ok {
		return pos
	}
	return -1
}

func matchExactContinuation(haystack string, fromPos int, prose bool, nextTok, cleanNext string) (WrapJoinKind, int, bool) {
	if fromPos < 0 || fromPos > len(haystack) {
		return WrapJoinNewline, -1, false
	}
	rest := haystack[fromPos:]
	if strings.HasPrefix(rest, nextTok) {
		endPos := advancePosAfterLine(haystack, fromPos, nextTok, cleanNext)
		return WrapJoinHard, endPos, true
	}
	if prose && strings.HasPrefix(rest, " "+nextTok) {
		endPos := advancePosAfterLine(haystack, fromPos+1, nextTok, cleanNext)
		return WrapJoinSpace, endPos, true
	}
	return WrapJoinNewline, -1, false
}

func matchSuffixContinuation(haystack string, fromPos int, prose bool, prevTok, nextTok, cleanNext string) (WrapJoinKind, int, bool) {
	base := 0
	if fromPos > 0 {
		base = max(fromPos-len(prevTok)-2, 0)
	}
	if base > len(haystack) {
		return WrapJoinNewline, -1, false
	}
	sub := haystack[base:]
	if idx := strings.Index(sub, prevTok+nextTok); idx >= 0 {
		start := base + idx + len(prevTok)
		return WrapJoinHard, advancePosAfterLine(haystack, start, nextTok, cleanNext), true
	}
	if prose {
		if idx := strings.Index(sub, prevTok+" "+nextTok); idx >= 0 {
			start := base + idx + len(prevTok) + 1
			return WrapJoinSpace, advancePosAfterLine(haystack, start, nextTok, cleanNext), true
		}
	}
	return WrapJoinNewline, -1, false
}

func advancePosAfterLine(haystack string, startPos int, nextTok, cleanNext string) int {
	if pos, ok := matchLineInVariant(haystack, startPos, cleanNext); ok {
		return pos
	}
	return min(startPos+len(nextTok), len(haystack))
}
