package tui

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// MaxSearchRegexLen bounds user-supplied RE2 search patterns to guard compile latency and memory.
const MaxSearchRegexLen = 256

// SearchQueryKind classifies the parsed semantics of a universal "/" search query.
type SearchQueryKind int

const (
	// SearchKindEmpty represents an empty or incomplete no-op query.
	SearchKindEmpty SearchQueryKind = iota
	// SearchKindSubstring matches a plain case-insensitive substring.
	SearchKindSubstring
	// SearchKindRegex matches a bounded RE2 regular expression (/re/ or ~re).
	SearchKindRegex
	// SearchKindColumnEq matches a table column predicate (col=val, exact case-insensitive).
	SearchKindColumnEq
	// SearchKindColumnNeq matches a negated table column predicate (col!=val).
	SearchKindColumnNeq
	// SearchKindColumnRegex matches a table column RE2 predicate (col~re).
	SearchKindColumnRegex
)

// SearchQuery holds a parsed universal "/" query usable across tables, scrollable views,
// modal overlays, and Kopilot transcripts with fail-safe error handling.
type SearchQuery struct {
	Raw      string
	Kind     SearchQueryKind
	Invert   bool
	Column   string
	Pattern  string
	lowerPat string
	lowerRaw string
	re       *regexp.Regexp
	Err      error
}

// ParseSearchQuery parses raw into a SearchQuery supporting:
//   - plain substring: "OOMKilled"
//   - inverse prefix: "!Running", "!/^kube-/", "!~^kube-", "!status=Running"
//   - RE2 regex (<= 256 chars): "/checkout-[0-9]+/" or "~checkout-[0-9]+"
//   - table column predicates: "col=val", "col!=val", "col~re"
//
// Invalid or oversized regexes return a non-nil Err without panicking.
func ParseSearchQuery(raw string) SearchQuery {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return SearchQuery{Raw: raw, Kind: SearchKindEmpty}
	}

	invert := false
	inner := trimmed
	if strings.HasPrefix(inner, "!") {
		invert = true
		inner = strings.TrimSpace(inner[1:])
		if inner == "" {
			return SearchQuery{Raw: raw, Kind: SearchKindEmpty}
		}
	}

	// 1. Explicit RE2 regex forms: "~pattern" or "/pattern/".
	if strings.HasPrefix(inner, "~") {
		pat := inner[1:]
		if pat == "" {
			return SearchQuery{Raw: raw, Kind: SearchKindEmpty}
		}
		return compileRegexSearch(raw, SearchKindRegex, "", pat, invert)
	}
	if len(inner) >= 2 && strings.HasPrefix(inner, "/") && strings.HasSuffix(inner, "/") {
		pat := inner[1 : len(inner)-1]
		if pat == "" {
			return SearchQuery{Raw: raw, Kind: SearchKindEmpty}
		}
		return compileRegexSearch(raw, SearchKindRegex, "", pat, invert)
	}

	// 2. Table column predicates: col!=val, col~re, col=val.
	if col, op, val, ok := splitColumnPredicate(inner); ok {
		if val == "" {
			return SearchQuery{Raw: raw, Kind: SearchKindEmpty}
		}
		switch op {
		case "!=":
			return SearchQuery{
				Raw:      raw,
				Kind:     SearchKindColumnNeq,
				Invert:   invert,
				Column:   col,
				Pattern:  val,
				lowerPat: strings.ToLower(val),
				lowerRaw: strings.ToLower(inner),
			}
		case "~":
			q := compileRegexSearch(raw, SearchKindColumnRegex, col, val, invert)
			q.lowerRaw = strings.ToLower(inner)
			return q
		case "=":
			return SearchQuery{
				Raw:      raw,
				Kind:     SearchKindColumnEq,
				Invert:   invert,
				Column:   col,
				Pattern:  val,
				lowerPat: strings.ToLower(val),
				lowerRaw: strings.ToLower(inner),
			}
		}
	}

	// 3. Default plain case-insensitive substring.
	lower := strings.ToLower(inner)
	return SearchQuery{
		Raw:      raw,
		Kind:     SearchKindSubstring,
		Invert:   invert,
		Pattern:  inner,
		lowerPat: lower,
		lowerRaw: lower,
	}
}

func compileRegexSearch(raw string, kind SearchQueryKind, col, pat string, invert bool) SearchQuery {
	if len(pat) > MaxSearchRegexLen {
		return SearchQuery{
			Raw:     raw,
			Kind:    kind,
			Invert:  invert,
			Column:  col,
			Pattern: pat,
			Err:     fmt.Errorf("regex exceeds %d-char limit (%d chars)", MaxSearchRegexLen, len(pat)),
		}
	}
	re, err := regexp.Compile("(?i)" + pat)
	if err != nil {
		return SearchQuery{
			Raw:     raw,
			Kind:    kind,
			Invert:  invert,
			Column:  col,
			Pattern: pat,
			Err:     fmt.Errorf("invalid regex: %w", err),
		}
	}
	return SearchQuery{
		Raw:      raw,
		Kind:     kind,
		Invert:   invert,
		Column:   col,
		Pattern:  pat,
		lowerPat: strings.ToLower(pat),
		re:       re,
	}
}

func splitColumnPredicate(s string) (col, op, val string, ok bool) {
	// Scan for the earliest predicate operator (!=, ~, =) preceded by a valid column token.
	for i := 0; i < len(s); i++ {
		ch := s[i]
		if ch == ' ' || ch == '\t' {
			return "", "", "", false
		}
		if ch == '!' && i+1 < len(s) && s[i+1] == '=' {
			col = s[:i]
			if isValidColumnToken(col) {
				return col, "!=", strings.TrimSpace(s[i+2:]), true
			}
			return "", "", "", false
		}
		if ch == '~' || ch == '=' {
			col = s[:i]
			if isValidColumnToken(col) {
				return col, string(ch), strings.TrimSpace(s[i+1:]), true
			}
			return "", "", "", false
		}
	}
	return "", "", "", false
}

func isValidColumnToken(tok string) bool {
	if len(tok) == 0 || len(tok) > 48 {
		return false
	}
	for i := 0; i < len(tok); i++ {
		c := tok[i]
		isLetter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
		isDigit := c >= '0' && c <= '9'
		if i == 0 {
			if !isLetter && c != '%' {
				return false
			}
			continue
		}
		if !isLetter && !isDigit && c != '_' && c != '-' && c != '/' && c != '.' && c != '%' {
			return false
		}
	}
	return true
}

// IsEmpty reports whether q represents an empty/no-op query.
func (q SearchQuery) IsEmpty() bool {
	return q.Kind == SearchKindEmpty
}

// Valid reports whether q parsed and compiled without error.
func (q SearchQuery) Valid() bool {
	return q.Err == nil
}

// IsColumnPredicate reports whether q targets a specific table column.
func (q SearchQuery) IsColumnPredicate() bool {
	return q.Kind == SearchKindColumnEq || q.Kind == SearchKindColumnNeq || q.Kind == SearchKindColumnRegex
}

// ErrorMessage returns a concise, ANSI-safe diagnostic message when q.Err != nil.
func (q SearchQuery) ErrorMessage() string {
	if q.Err == nil {
		return ""
	}
	return SanitizeInline(q.Err.Error())
}

// ResolveColumnIndex returns the matching column index in cols for a column predicate query, or -1.
func (q SearchQuery) ResolveColumnIndex(cols []engine.TableColumn) int {
	if !q.IsColumnPredicate() || len(cols) == 0 {
		return -1
	}
	return findSearchColumnIndex(cols, q.Column)
}

var searchColumnAliases = map[string][]string{
	"ns":       {"namespace"},
	"stat":     {"status", "state"},
	"state":    {"status", "state"},
	"status":   {"status", "state", "phase"},
	"sev":      {"severity"},
	"rst":      {"restarts"},
	"img":      {"image"},
	"ver":      {"version", "appversion"},
	"rev":      {"revision"},
	"msg":      {"message"},
	"res":      {"resource"},
	"ctx":      {"context"},
	"local":    {"local", "localaddr"},
	"remote":   {"remote", "remoteport"},
	"reconn":   {"reconnects"},
	"app":      {"appversion", "app"},
	"desc":     {"description"},
	"verdict":  {"verdict"},
	"ready":    {"ready"},
	"node":     {"node"},
	"name":     {"name"},
	"type":     {"type"},
	"chart":    {"chart"},
	"target":   {"target"},
	"policy":   {"policy"},
	"mode":     {"mode"},
	"age":      {"age"},
	"updated":  {"updated"},
	"category": {"category"},
}

func normalizeColumnName(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			b.WriteByte(c + ('a' - 'A'))
		} else if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '%' || c == '/' {
			b.WriteByte(c)
		}
	}
	return b.String()
}

func findSearchColumnIndex(cols []engine.TableColumn, rawCol string) int {
	needle := strings.ToLower(strings.TrimSpace(rawCol))
	if needle == "" || len(cols) == 0 {
		return -1
	}
	normNeedle := normalizeColumnName(needle)

	// Pass 1: exact case-insensitive match against Name or Key.
	for i, col := range cols {
		if strings.EqualFold(strings.TrimSpace(col.Name), needle) ||
			(col.Key != "" && strings.EqualFold(strings.TrimSpace(col.Key), needle)) {
			return i
		}
	}
	// Pass 2: normalized match (e.g. "appversion" -> "APP VERSION").
	for i, col := range cols {
		if normalizeColumnName(col.Name) == normNeedle ||
			(col.Key != "" && normalizeColumnName(col.Key) == normNeedle) {
			return i
		}
	}
	// Pass 3: known ergonomic column aliases (e.g. "ns" -> "NAMESPACE").
	if targets, ok := searchColumnAliases[normNeedle]; ok {
		for _, alias := range targets {
			for i, col := range cols {
				if normalizeColumnName(col.Name) == alias ||
					(col.Key != "" && normalizeColumnName(col.Key) == alias) {
					return i
				}
			}
		}
	}
	return -1
}

// MatchRow reports whether row satisfies q under the provided table columns.
// Invalid or empty queries return true so existing rows remain visible fail-safe.
func (q SearchQuery) MatchRow(cols []engine.TableColumn, row engine.TableRow) bool {
	if q.IsEmpty() || q.Err != nil {
		return true
	}
	colIdx := -1
	if q.IsColumnPredicate() {
		colIdx = findSearchColumnIndex(cols, q.Column)
	}
	return q.matchRowWithColIdx(row, colIdx)
}

func (q SearchQuery) matchRowWithColIdx(row engine.TableRow, colIdx int) bool {
	var matched bool
	switch q.Kind {
	case SearchKindColumnEq:
		if colIdx >= 0 {
			cell := ""
			if colIdx < len(row.Cells) {
				cell = strings.TrimSpace(SanitizeInline(row.Cells[colIdx]))
			}
			matched = strings.EqualFold(cell, q.Pattern)
		} else {
			// Unknown column token (e.g. "code=500" in Events MESSAGE): fall back to literal substring search.
			matched = rowContainsSubstring(row, q.lowerRaw)
		}
	case SearchKindColumnNeq:
		if colIdx >= 0 {
			cell := ""
			if colIdx < len(row.Cells) {
				cell = strings.TrimSpace(SanitizeInline(row.Cells[colIdx]))
			}
			matched = !strings.EqualFold(cell, q.Pattern)
		} else {
			matched = false
		}
	case SearchKindColumnRegex:
		if colIdx >= 0 && q.re != nil {
			cell := ""
			if colIdx < len(row.Cells) {
				cell = strings.TrimSpace(SanitizeInline(row.Cells[colIdx]))
			}
			matched = q.re.MatchString(cell)
		} else {
			matched = false
		}
	case SearchKindRegex:
		if q.re != nil {
			if q.re.MatchString(SanitizeInline(row.ID)) {
				matched = true
			} else {
				for _, cell := range row.Cells {
					if q.re.MatchString(SanitizeInline(cell)) {
						matched = true
						break
					}
				}
			}
		}
	case SearchKindSubstring:
		matched = rowContainsSubstring(row, q.lowerPat)
	default:
		return true
	}

	if q.Invert {
		return !matched
	}
	return matched
}

func rowContainsSubstring(row engine.TableRow, lowerQuery string) bool {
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

// FilterTableRowsWithColumns filters rows using universal "/" search semantics (plain substring,
// inverse !pat, RE2 /re/ or ~re, and column predicates col=val / col!=val / col~re).
// Invalid regexes return the original rows alongside the parsed SearchQuery containing Err.
func FilterTableRowsWithColumns(cols []engine.TableColumn, rows []engine.TableRow, filter string) ([]engine.TableRow, SearchQuery) {
	q := ParseSearchQuery(filter)
	if q.IsEmpty() || q.Err != nil {
		return rows, q
	}
	colIdx := -1
	if q.IsColumnPredicate() {
		colIdx = findSearchColumnIndex(cols, q.Column)
	}
	out := make([]engine.TableRow, 0, len(rows))
	for _, row := range rows {
		if q.matchRowWithColIdx(row, colIdx) {
			out = append(out, row)
		}
	}
	return out, q
}

// MatchLine reports whether a plain or ANSI-styled text line matches q.
// Empty or invalid queries return false (0 match hits).
func (q SearchQuery) MatchLine(line string) bool {
	if q.IsEmpty() || q.Err != nil {
		return false
	}
	plain := line
	if strings.ContainsRune(plain, '\x1b') {
		plain = SanitizeInline(plain)
	}
	var matched bool
	switch q.Kind {
	case SearchKindRegex:
		matched = q.re != nil && q.re.MatchString(plain)
	case SearchKindSubstring:
		matched = strings.Contains(strings.ToLower(plain), q.lowerPat)
	case SearchKindColumnEq, SearchKindColumnNeq, SearchKindColumnRegex:
		// In non-table text panes (YAML, logs, describe, overlays, chat), treat predicate syntax literally.
		matched = strings.Contains(strings.ToLower(plain), q.lowerRaw)
	default:
		return false
	}
	if q.Invert {
		return !matched
	}
	return matched
}

// SearchIndex tracks sorted matched line indices and active match cursor for n/N jumping.
type SearchIndex struct {
	Query   SearchQuery
	Matches []int
	Current int
}

// BuildSearchIndex scans lines and indexes all 0-based line numbers matching q.
func BuildSearchIndex(lines []string, q SearchQuery) SearchIndex {
	idx := SearchIndex{Query: q, Current: -1}
	if q.IsEmpty() || q.Err != nil || len(lines) == 0 {
		return idx
	}
	for i, line := range lines {
		if q.MatchLine(line) {
			idx.Matches = append(idx.Matches, i)
		}
	}
	if len(idx.Matches) > 0 {
		idx.Current = 0
	}
	return idx
}

// BuildSearchIndexSelectable scans SelectableLine slices and indexes matching 0-based line numbers.
func BuildSearchIndexSelectable(lines []SelectableLine, q SearchQuery) SearchIndex {
	idx := SearchIndex{Query: q, Current: -1}
	if q.IsEmpty() || q.Err != nil || len(lines) == 0 {
		return idx
	}
	for i, line := range lines {
		if q.MatchLine(line.Styled) {
			idx.Matches = append(idx.Matches, i)
		}
	}
	if len(idx.Matches) > 0 {
		idx.Current = 0
	}
	return idx
}

// Count returns the total number of matched lines.
func (s SearchIndex) Count() int {
	return len(s.Matches)
}

// ActiveLine returns the 0-based line index of the currently focused match.
func (s SearchIndex) ActiveLine() (int, bool) {
	if len(s.Matches) == 0 || s.Current < 0 || s.Current >= len(s.Matches) {
		return 0, false
	}
	return s.Matches[s.Current], true
}

// Next advances to the next matched line with wraparound from the last match to the first.
func (s *SearchIndex) Next() (int, bool) {
	if s == nil || len(s.Matches) == 0 {
		return 0, false
	}
	if s.Current < 0 || s.Current >= len(s.Matches) {
		s.Current = 0
	} else {
		s.Current = (s.Current + 1) % len(s.Matches)
	}
	return s.Matches[s.Current], true
}

// Prev steps backward to the previous matched line with wraparound from the first match to the last.
func (s *SearchIndex) Prev() (int, bool) {
	if s == nil || len(s.Matches) == 0 {
		return 0, false
	}
	if s.Current < 0 || s.Current >= len(s.Matches) {
		s.Current = len(s.Matches) - 1
	} else {
		s.Current = (s.Current - 1 + len(s.Matches)) % len(s.Matches)
	}
	return s.Matches[s.Current], true
}

// Indicator returns a compact "[k/N]", "[0/0]", or "[err: ...]" status badge for search bars.
func (s SearchIndex) Indicator() string {
	if s.Query.Err != nil {
		return "[err: " + s.Query.ErrorMessage() + "]"
	}
	if s.Query.IsEmpty() {
		return ""
	}
	if len(s.Matches) == 0 {
		return "[0/0]"
	}
	cur := clampIndex(s.Current, len(s.Matches))
	return fmt.Sprintf("[%d/%d]", cur+1, len(s.Matches))
}

// SearchHighlightStyle returns the high-contrast SGR style used for non-active search match spans.
func SearchHighlightStyle(theme Theme) lipgloss.Style {
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(nonEmpty(theme.Bg, "#0f172a"))).
		Background(lipgloss.Color(nonEmpty(theme.StatusHighlight, "#facc15"))).
		Bold(true)
}

// SearchActiveHighlightStyle returns the high-contrast SGR style for the currently jumped match line.
func SearchActiveHighlightStyle(theme Theme) lipgloss.Style {
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(nonEmpty(theme.TableCursorFg, "#0f172a"))).
		Background(lipgloss.Color(nonEmpty(theme.BorderFocus, "#38bdf8"))).
		Bold(true)
}

// HighlightLine highlights all matching spans of q inside a plain or SGR-styled line without
// corrupting existing SGR escape sequences or changing visible width.
func (q SearchQuery) HighlightLine(line string, hlStyle lipgloss.Style) string {
	if q.IsEmpty() || q.Err != nil || q.Invert || line == "" {
		return line
	}
	clean := StripNonSGR(line)
	if !strings.ContainsRune(clean, '\x1b') {
		spans := q.findLineSpans(clean)
		if len(spans) == 0 {
			return line
		}
		var b strings.Builder
		b.Grow(len(clean) + len(spans)*16)
		prev := 0
		for _, sp := range spans {
			if sp[0] > prev {
				b.WriteString(clean[prev:sp[0]])
			}
			b.WriteString(hlStyle.Render(clean[sp[0]:sp[1]]))
			prev = sp[1]
		}
		if prev < len(clean) {
			b.WriteString(clean[prev:])
		}
		return b.String()
	}

	return highlightStyledSGR(clean, q.findLineSpans, hlStyle)
}

// HighlightTableCell styles a plain table cell with baseStyle while highlighting matching query spans
// using hlStyle without altering visible width.
func (q SearchQuery) HighlightTableCell(cellText string, baseStyle, hlStyle lipgloss.Style, colIdx, matchColIdx int) string {
	if q.IsEmpty() || q.Err != nil || q.Invert || cellText == "" {
		return baseStyle.Render(cellText)
	}
	if q.Kind == SearchKindColumnNeq {
		return baseStyle.Render(cellText)
	}
	var spans [][2]int
	switch q.Kind {
	case SearchKindColumnEq:
		if matchColIdx >= 0 {
			if colIdx != matchColIdx {
				return baseStyle.Render(cellText)
			}
			spans = findCaseInsensitiveSpans(cellText, q.Pattern, q.lowerPat)
		} else {
			spans = findCaseInsensitiveSpans(cellText, q.lowerRaw, q.lowerRaw)
		}
	case SearchKindColumnRegex:
		if matchColIdx < 0 || colIdx != matchColIdx || q.re == nil {
			return baseStyle.Render(cellText)
		}
		spans = findRegexSpans(cellText, q.re)
	case SearchKindRegex:
		if q.re == nil {
			return baseStyle.Render(cellText)
		}
		spans = findRegexSpans(cellText, q.re)
	case SearchKindSubstring:
		spans = findCaseInsensitiveSpans(cellText, q.Pattern, q.lowerPat)
	}

	if len(spans) == 0 {
		return baseStyle.Render(cellText)
	}

	var b strings.Builder
	b.Grow(len(cellText) + len(spans)*24)
	prev := 0
	for _, sp := range spans {
		if sp[0] > prev {
			b.WriteString(baseStyle.Render(cellText[prev:sp[0]]))
		}
		b.WriteString(hlStyle.Render(cellText[sp[0]:sp[1]]))
		prev = sp[1]
	}
	if prev < len(cellText) {
		b.WriteString(baseStyle.Render(cellText[prev:]))
	}
	return b.String()
}

func (q SearchQuery) findLineSpans(plain string) [][2]int {
	switch q.Kind {
	case SearchKindRegex:
		if q.re == nil {
			return nil
		}
		return findRegexSpans(plain, q.re)
	case SearchKindSubstring:
		return findCaseInsensitiveSpans(plain, q.Pattern, q.lowerPat)
	case SearchKindColumnEq, SearchKindColumnNeq, SearchKindColumnRegex:
		return findCaseInsensitiveSpans(plain, q.lowerRaw, q.lowerRaw)
	default:
		return nil
	}
}

func findRegexSpans(plain string, re *regexp.Regexp) [][2]int {
	raw := re.FindAllStringIndex(plain, -1)
	if len(raw) == 0 {
		return nil
	}
	out := make([][2]int, 0, len(raw))
	for _, pair := range raw {
		if pair[1] > pair[0] {
			out = append(out, [2]int{pair[0], pair[1]})
		}
	}
	return out
}

func findCaseInsensitiveSpans(plain, pattern, lowerPat string) [][2]int {
	if plain == "" || lowerPat == "" {
		return nil
	}
	if isASCIIString(plain) && isASCIIString(lowerPat) {
		lower := strings.ToLower(plain)
		var out [][2]int
		pos := 0
		for pos <= len(lower)-len(lowerPat) {
			idx := strings.Index(lower[pos:], lowerPat)
			if idx < 0 {
				break
			}
			start := pos + idx
			end := start + len(lowerPat)
			out = append(out, [2]int{start, end})
			pos = end
		}
		return out
	}
	// UTF-8 safe fallback: RE2 handles multi-byte Unicode case folding with exact byte offsets.
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(pattern))
	if err != nil {
		return nil
	}
	return findRegexSpans(plain, re)
}

func isASCIIString(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

type sgrEvent struct {
	plainPos int
	seq      string
}

func isSGRReset(seq string) bool {
	return seq == "\x1b[m" || seq == "\x1b[0m"
}

func highlightStyledSGR(s string, spanFn func(string) [][2]int, hlStyle lipgloss.Style) string {
	var plainBuf strings.Builder
	plainBuf.Grow(len(s))
	var events []sgrEvent

	for i := 0; i < len(s); {
		if s[i] == 0x1b {
			next, isSGR := consumeESC(s, i, true)
			if isSGR {
				events = append(events, sgrEvent{plainPos: plainBuf.Len(), seq: s[i:next]})
			}
			i = next
			continue
		}
		j := i + 1
		for j < len(s) && s[j] != 0x1b {
			j++
		}
		plainBuf.WriteString(s[i:j])
		i = j
	}

	plain := plainBuf.String()
	spans := spanFn(plain)
	if len(spans) == 0 {
		return s
	}

	var out strings.Builder
	out.Grow(len(s) + len(spans)*24)
	var activeSGR []string
	evIdx := 0

	applyEventsUpTo := func(limit int, emit bool) {
		for evIdx < len(events) && events[evIdx].plainPos <= limit {
			seq := events[evIdx].seq
			if isSGRReset(seq) {
				activeSGR = activeSGR[:0]
			} else {
				activeSGR = append(activeSGR, seq)
			}
			if emit {
				out.WriteString(seq)
			}
			evIdx++
		}
	}

	writePlainRange := func(start, end int) {
		pos := start
		for pos < end {
			applyEventsUpTo(pos, true)
			nextStop := end
			if evIdx < len(events) && events[evIdx].plainPos < nextStop {
				nextStop = events[evIdx].plainPos
			}
			if nextStop > pos {
				out.WriteString(plain[pos:nextStop])
				pos = nextStop
			}
		}
	}

	cur := 0
	for _, sp := range spans {
		if sp[0] > cur {
			writePlainRange(cur, sp[0])
		}
		applyEventsUpTo(sp[0], true)
		// Advance SGR state across any interior escapes inside the highlighted span without emitting them.
		applyEventsUpTo(sp[1]-1, false)
		out.WriteString(hlStyle.Render(plain[sp[0]:sp[1]]))
		for _, seq := range activeSGR {
			out.WriteString(seq)
		}
		cur = sp[1]
	}
	if cur < len(plain) {
		writePlainRange(cur, len(plain))
	}
	applyEventsUpTo(len(plain), true)
	return out.String()
}

// ApplySearchToLines indexes and highlights matches across plain or SGR-styled lines (overlays, logs, etc.).
func ApplySearchToLines(lines []string, query string, activeMatch int, theme Theme) ([]string, SearchIndex) {
	q := ParseSearchQuery(query)
	idx := BuildSearchIndex(lines, q)
	if q.IsEmpty() || q.Err != nil || len(idx.Matches) == 0 {
		return lines, idx
	}
	idx.Current = clampIndex(activeMatch, len(idx.Matches))
	activeLine := idx.Matches[idx.Current]
	hlStyle := SearchHighlightStyle(theme)
	activeStyle := SearchActiveHighlightStyle(theme)

	out := make([]string, len(lines))
	copy(out, lines)
	if q.Invert {
		return out, idx
	}
	for _, lineIdx := range idx.Matches {
		st := hlStyle
		if lineIdx == activeLine {
			st = activeStyle
		}
		out[lineIdx] = q.HighlightLine(out[lineIdx], st)
	}
	return out, idx
}

// ApplySearchToSelectableLines indexes and highlights matches across SelectableLine slices
// (canvas views and Kopilot transcripts) without modifying wrap metadata.
func ApplySearchToSelectableLines(lines []SelectableLine, query string, activeMatch int, theme Theme) ([]SelectableLine, SearchIndex) {
	q := ParseSearchQuery(query)
	idx := BuildSearchIndexSelectable(lines, q)
	if q.IsEmpty() || q.Err != nil || len(idx.Matches) == 0 {
		return lines, idx
	}
	idx.Current = clampIndex(activeMatch, len(idx.Matches))
	activeLine := idx.Matches[idx.Current]
	hlStyle := SearchHighlightStyle(theme)
	activeStyle := SearchActiveHighlightStyle(theme)

	out := make([]SelectableLine, len(lines))
	copy(out, lines)
	if q.Invert {
		return out, idx
	}
	for _, lineIdx := range idx.Matches {
		st := hlStyle
		if lineIdx == activeLine {
			st = activeStyle
		}
		out[lineIdx].Styled = q.HighlightLine(out[lineIdx].Styled, st)
	}
	return out, idx
}

// FormatSearchStatusBar renders a single-line bounded search status or error banner for panes and overlays.
func FormatSearchStatusBar(query string, idx SearchIndex, theme Theme, width int) string {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" || width <= 0 {
		return ""
	}
	if idx.Query.Err != nil {
		msg := fmt.Sprintf("Search (/): %s  [invalid: %s — Esc clears]", SanitizeInline(trimmed), idx.Query.ErrorMessage())
		return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true).Render(fitPlainCell(msg, width))
	}
	msg := fmt.Sprintf("Search (/): %s  %s  [n/N next/prev · Esc clears]", SanitizeInline(trimmed), idx.Indicator())
	return lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true).Render(fitPlainCell(msg, width))
}
