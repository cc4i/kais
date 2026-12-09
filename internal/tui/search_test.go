package tui_test

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestSearchParserModesRegexCapsAndFailSafeErrors(t *testing.T) {
	t.Parallel()

	t.Run("empty and whitespace queries", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{"", "   ", "\t", "!", "!   ", "//", "~", "!~", "!//"} {
			q := tui.ParseSearchQuery(raw)
			if !q.IsEmpty() || !q.Valid() {
				t.Errorf("ParseSearchQuery(%q) = (empty=%v, valid=%v, err=%v), want empty & valid", raw, q.IsEmpty(), q.Valid(), q.Err)
			}
		}
	})

	t.Run("plain substring and inverse substring", func(t *testing.T) {
		t.Parallel()
		q := tui.ParseSearchQuery("OOMKilled")
		if !q.Valid() || q.Kind != tui.SearchKindSubstring || q.Invert {
			t.Fatalf("ParseSearchQuery(OOMKilled) = %+v", q)
		}
		if !q.MatchLine("pod/api-0 terminated with oomkilled exit 137") {
			t.Errorf("expected case-insensitive substring match")
		}
		if q.MatchLine("pod/api-0 Running healthy") {
			t.Errorf("unexpected substring match on non-matching line")
		}

		inv := tui.ParseSearchQuery("!Running")
		if !inv.Valid() || inv.Kind != tui.SearchKindSubstring || !inv.Invert {
			t.Fatalf("ParseSearchQuery(!Running) = %+v", inv)
		}
		if inv.MatchLine("pod/api-0 Running") {
			t.Errorf("inverse !Running matched line containing Running")
		}
		if !inv.MatchLine("pod/api-0 CrashLoopBackOff") {
			t.Errorf("inverse !Running missed CrashLoopBackOff line")
		}
	})

	t.Run("RE2 regex slash and tilde syntax including inverse", func(t *testing.T) {
		t.Parallel()
		for _, raw := range []string{"/checkout-[0-9]+/", "~checkout-[0-9]+"} {
			q := tui.ParseSearchQuery(raw)
			if !q.Valid() || q.Kind != tui.SearchKindRegex || q.Invert {
				t.Fatalf("ParseSearchQuery(%q) = %+v", raw, q)
			}
			if !q.MatchLine("deploy/CHECKOUT-42 ready") {
				t.Errorf("%q failed case-insensitive RE2 match", raw)
			}
			if q.MatchLine("deploy/checkout-abc ready") {
				t.Errorf("%q falsely matched non-digits", raw)
			}
		}

		invRe := tui.ParseSearchQuery("!/^kube-/")
		if !invRe.Valid() || !invRe.Invert || invRe.Kind != tui.SearchKindRegex {
			t.Fatalf("ParseSearchQuery(!/^kube-/) = %+v", invRe)
		}
		if invRe.MatchLine("kube-system pod") {
			t.Errorf("inverse regex matched kube-system")
		}
		if !invRe.MatchLine("prod-api pod") {
			t.Errorf("inverse regex missed prod-api")
		}

		// Paths without trailing slash remain plain substrings rather than failing as unclosed regex.
		pathQ := tui.ParseSearchQuery("/var/log/pods")
		if !pathQ.Valid() || pathQ.Kind != tui.SearchKindSubstring {
			t.Fatalf("ParseSearchQuery(/var/log/pods) = %+v, want plain substring", pathQ)
		}
		if !pathQ.MatchLine("reading /var/log/pods/app.log") {
			t.Errorf("expected path substring match")
		}
	})

	t.Run("regex 256-char cap and fail-safe invalid regex", func(t *testing.T) {
		t.Parallel()
		exact256 := strings.Repeat("a", tui.MaxSearchRegexLen)
		if q := tui.ParseSearchQuery("/" + exact256 + "/"); !q.Valid() {
			t.Errorf("256-char regex rejected: %v", q.Err)
		}
		over256 := strings.Repeat("a", tui.MaxSearchRegexLen+1)
		for _, raw := range []string{"/" + over256 + "/", "~" + over256, "name~" + over256} {
			q := tui.ParseSearchQuery(raw)
			if q.Valid() || q.Err == nil {
				t.Errorf("expected error for >256-char regex %q", raw[:24])
			}
			if q.ErrorMessage() == "" {
				t.Errorf("expected non-empty ErrorMessage for oversized regex")
			}
		}

		for _, bad := range []string{"/[unclosed/", "~[unclosed", "name~[unclosed", "/(abc/"} {
			q := tui.ParseSearchQuery(bad)
			if q.Valid() || q.Err == nil {
				t.Errorf("expected error for invalid regex %q", bad)
			}
			// Fail-safe table matching keeps existing rows visible on invalid regex without panicking.
			row := engine.TableRow{ID: "p1", Cells: []string{"p1", "Running"}}
			cols := []engine.TableColumn{{Name: "NAME"}, {Name: "STATUS"}}
			if !q.MatchRow(cols, row) {
				t.Errorf("invalid regex %q should keep existing table rows visible", bad)
			}
			// Fail-safe line matching returns false (0 matches) without panicking.
			if q.MatchLine("p1 Running") {
				t.Errorf("invalid regex %q should produce 0 line matches", bad)
			}
		}
	})
}

func TestSearchColumnPredicatesAndTableFiltering(t *testing.T) {
	t.Parallel()

	cols := []engine.TableColumn{
		{Name: "NAMESPACE", Key: "namespace"},
		{Name: "NAME", Key: "name"},
		{Name: "STATUS", Key: "status"},
		{Name: "RESTARTS", Key: "restarts"},
		{Name: "MESSAGE", Key: "message"},
	}
	rows := []engine.TableRow{
		{ID: "prod/checkout-0", Cells: []string{"prod", "checkout-0", "CrashLoopBackOff", "12", "code=500 timeout"}},
		{ID: "prod/checkout-1", Cells: []string{"prod", "checkout-1", "Running", "0", "healthy"}},
		{ID: "staging/worker-9", Cells: []string{"staging", "worker-9", "NotReady", "3", "probe failed"}},
		{ID: "staging/worker-10", Cells: []string{"staging", "worker-10", "Ready", "0", "ok"}},
	}

	cases := []struct {
		name    string
		query   string
		wantIDs []string
	}{
		{
			name:    "col=val exact case-insensitive matches CrashLoopBackOff",
			query:   "status=crashloopbackoff",
			wantIDs: []string{"prod/checkout-0"},
		},
		{
			name:    "col=val Ready does NOT falsely match NotReady",
			query:   "status=Ready",
			wantIDs: []string{"staging/worker-10"},
		},
		{
			name:    "col!=val excludes Running",
			query:   "status!=Running",
			wantIDs: []string{"prod/checkout-0", "staging/worker-9", "staging/worker-10"},
		},
		{
			name:    "inverse !col=val negates equality cleanly",
			query:   "!status=Running",
			wantIDs: []string{"prod/checkout-0", "staging/worker-9", "staging/worker-10"},
		},
		{
			name:    "ns alias maps to NAMESPACE column",
			query:   "ns=prod",
			wantIDs: []string{"prod/checkout-0", "prod/checkout-1"},
		},
		{
			name:    "col~re evaluates RE2 regex against column cell",
			query:   "name~checkout-[0-9]+",
			wantIDs: []string{"prod/checkout-0", "prod/checkout-1"},
		},
		{
			name:    "col~re matches partial status",
			query:   "status~ready",
			wantIDs: []string{"staging/worker-9", "staging/worker-10"},
		},
		{
			name:    "inverse plain !Running excludes running row",
			query:   "!Running",
			wantIDs: []string{"prod/checkout-0", "staging/worker-9", "staging/worker-10"},
		},
		{
			name:    "regex /worker-[0-9]{2}/ matches two-digit worker",
			query:   "/worker-[0-9]{2}/",
			wantIDs: []string{"staging/worker-10"},
		},
		{
			name:    "unknown col=val falls back to literal cell substring match (e.g. code=500)",
			query:   "code=500",
			wantIDs: []string{"prod/checkout-0"},
		},
		{
			name:    "unknown col=val with no literal match yields empty",
			query:   "nonexistent=xyz",
			wantIDs: nil,
		},
		{
			name:    "invalid regex keeps all rows visible fail-safe",
			query:   "/[broken/",
			wantIDs: []string{"prod/checkout-0", "prod/checkout-1", "staging/worker-9", "staging/worker-10"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, _ := tui.FilterTableRowsWithColumns(cols, rows, tc.query)
			if len(got) != len(tc.wantIDs) {
				t.Fatalf("FilterTableRowsWithColumns(%q) returned %d rows (%v), want %d (%v)", tc.query, len(got), got, len(tc.wantIDs), tc.wantIDs)
			}
			for i, wantID := range tc.wantIDs {
				if got[i].ID != wantID {
					t.Errorf("row[%d].ID = %q, want %q", i, got[i].ID, wantID)
				}
			}
		})
	}
}

func TestSearchIndexNextPrevWraparoundAndHighlightSafety(t *testing.T) {
	t.Parallel()

	theme := tui.DefaultTheme()
	styledGreen := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd)).Render("line 2 OOMKilled in container app")
	lines := []string{
		"line 0 healthy startup",
		"line 1 OOMKilled first hit",
		styledGreen,
		"line 3 normal traffic",
		"line 4 oomkilled final hit",
	}

	q := tui.ParseSearchQuery("OOMKilled")
	idx := tui.BuildSearchIndex(lines, q)
	if idx.Count() != 3 {
		t.Fatalf("Match count = %d, want 3 (matches=%v)", idx.Count(), idx.Matches)
	}
	if got := idx.Indicator(); got != "[1/3]" {
		t.Errorf("initial Indicator() = %q, want [1/3]", got)
	}
	if line, ok := idx.ActiveLine(); !ok || line != 1 {
		t.Errorf("initial ActiveLine() = (%d, %v), want (1, true)", line, ok)
	}

	// n advances 1 -> 2 -> 4 -> wraps to 1.
	wantNext := []struct {
		line int
		ind  string
	}{
		{2, "[2/3]"},
		{4, "[3/3]"},
		{1, "[1/3]"},
	}
	for _, w := range wantNext {
		gotLine, ok := idx.Next()
		if !ok || gotLine != w.line || idx.Indicator() != w.ind {
			t.Errorf("Next() = (%d, %v, ind=%q), want (%d, true, %q)", gotLine, ok, idx.Indicator(), w.line, w.ind)
		}
	}

	// N wraps backward 1 -> 4 -> 2 -> 1.
	wantPrev := []struct {
		line int
		ind  string
	}{
		{4, "[3/3]"},
		{2, "[2/3]"},
		{1, "[1/3]"},
	}
	for _, w := range wantPrev {
		gotLine, ok := idx.Prev()
		if !ok || gotLine != w.line || idx.Indicator() != w.ind {
			t.Errorf("Prev() = (%d, %v, ind=%q), want (%d, true, %q)", gotLine, ok, idx.Indicator(), w.line, w.ind)
		}
	}

	// Zero-match indicator.
	zeroIdx := tui.BuildSearchIndex(lines, tui.ParseSearchQuery("no-such-token"))
	if zeroIdx.Indicator() != "[0/0]" {
		t.Errorf("zero match Indicator() = %q, want [0/0]", zeroIdx.Indicator())
	}
	if _, ok := zeroIdx.Next(); ok {
		t.Errorf("Next() on empty index returned ok=true")
	}
	if _, ok := zeroIdx.Prev(); ok {
		t.Errorf("Prev() on empty index returned ok=true")
	}

	// Highlighting ANSI-styled text preserves visible width, strips non-SGR, and does NOT match inside ANSI escapes.
	sgrDigitQuery := tui.ParseSearchQuery("38")
	if sgrDigitQuery.MatchLine(styledGreen) {
		t.Errorf("MatchLine matched digits inside ANSI SGR escape sequence")
	}

	hlLines, hlIdx := tui.ApplySearchToLines(lines, "OOMKilled", 1, theme)
	if hlIdx.Count() != 3 || hlIdx.Current != 1 {
		t.Fatalf("ApplySearchToLines idx = %+v", hlIdx)
	}
	for i, l := range hlLines {
		if tui.StripNonSGR(l) != l {
			t.Errorf("highlighted line %d has non-SGR bytes: %q", i, l)
		}
		if lipgloss.Width(l) != lipgloss.Width(lines[i]) {
			t.Errorf("highlighted line %d width=%d != original width=%d", i, lipgloss.Width(l), lipgloss.Width(lines[i]))
		}
		if tui.SanitizeInline(l) != tui.SanitizeInline(lines[i]) {
			t.Errorf("highlighted line %d plain text changed: got %q, want %q", i, tui.SanitizeInline(l), tui.SanitizeInline(lines[i]))
		}
	}
	if !strings.Contains(hlLines[1], "\x1b[") {
		t.Errorf("expected SGR highlight on matched plain line 1: %q", hlLines[1])
	}
	if hlLines[2] == styledGreen {
		t.Errorf("expected SGR highlight applied onto already-styled line 2")
	}
	if hlLines[0] != lines[0] {
		t.Errorf("unmatched line 0 should remain unchanged")
	}
}
