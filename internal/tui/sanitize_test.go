package tui_test

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cc4i/kais/internal/tui"
)

func assertNoUnsafeTerminalBytes(t *testing.T, got string, allowNewline bool, allowSGR bool) {
	t.Helper()
	if strings.ContainsRune(got, '\r') {
		t.Errorf("unexpected CR byte in %q", got)
	}
	if strings.ContainsRune(got, '\t') {
		t.Errorf("unexpected TAB byte in %q", got)
	}
	if !allowNewline && strings.ContainsRune(got, '\n') {
		t.Errorf("unexpected LF byte in %q", got)
	}
	if strings.ContainsRune(got, '\x7f') {
		t.Errorf("unexpected DEL byte in %q", got)
	}
	if !allowSGR && strings.ContainsRune(got, '\x1b') {
		t.Errorf("unexpected ESC byte in %q", got)
	}
	for _, r := range got {
		if r >= 0x80 && r <= 0x9f {
			t.Errorf("unexpected C1 rune %U in %q", r, got)
		}
		if r < 0x20 && r != '\n' && (!allowSGR || r != '\x1b') {
			t.Errorf("unexpected C0 rune %U in %q", r, got)
		}
	}
}

func TestSanitizeMultiline(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "7-bit CSI and SGR stripped completely",
			input: "before\x1b[2J\x1b[31mred\x1b[0mafter",
			want:  "beforeredafter",
		},
		{
			name:  "BEL-terminated OSC 52 clipboard attack stripped",
			input: "hello\x1b]52;c;cHduZWQ=\x07world",
			want:  "helloworld",
		},
		{
			name:  "ST-terminated OSC 8 hyperlink stripped preserving label",
			input: "see \x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\ here",
			want:  "see link here",
		},
		{
			name:  "DCS APC PM SOS and 2-byte ESC reset stripped",
			input: "a\x1bP1$r\x1b\\b\x1b_Ga=T\x1b\\c\x1b^secret\x1b\\d\x1bXpayload\x1b\\e\x1bcf",
			want:  "abcdef",
		},
		{
			name:  "8-bit C1 controls and raw single-byte 0x9b stripped",
			input: "ok\u009b2J-\u009d0;title\x07-\u0090dcs\u009c-" + string([]byte{0x9b}) + "2Kend",
			want:  "ok---end",
		},
		{
			name:  "DEL and unsafe C0 stripped while CRLF bare CR and TAB normalize",
			input: "line1\r\nline2\r\tindented\x00\x07\x08\x7f!",
			want:  "line1\nline2\n    indented!",
		},
		{
			name:  "UTF-8 multi-byte preserved cleanly",
			input: "日本語 🔥 café\t\r\nok",
			want:  "日本語 🔥 café    \nok",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tui.SanitizeMultiline(tc.input)
			if got != tc.want {
				t.Errorf("SanitizeMultiline(%q) = %q, want %q", tc.input, got, tc.want)
			}
			assertNoUnsafeTerminalBytes(t, got, true, false)
			if !utf8.ValidString(got) {
				t.Errorf("expected valid UTF-8 output, got %q", got)
			}
		})
	}
}

func TestSanitizeInline(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "command/filter newlines collapsed to single space",
			input: "po\n-n payments",
			want:  "po -n payments",
		},
		{
			name:  "multiple CRLF and tabs collapsed cleanly",
			input: "a\r\n\nb\tc\r\td",
			want:  "a b c d",
		},
		{
			name:  "escape sequences, C1, DEL, C0 stripped",
			input: "pods\x1b[31m-x\x1b[0m\x1b]52;c;bad\x07\u009b2J\x7f\x00\nclean",
			want:  "pods-x clean",
		},
		{
			name:  "UTF-8 preserved",
			input: "東京\t🔥\ncafé",
			want:  "東京 🔥 café",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tui.SanitizeInline(tc.input)
			if got != tc.want {
				t.Errorf("SanitizeInline(%q) = %q, want %q", tc.input, got, tc.want)
			}
			assertNoUnsafeTerminalBytes(t, got, false, false)
			if !utf8.ValidString(got) {
				t.Errorf("expected valid UTF-8 output, got %q", got)
			}
		})
	}
}

func TestStripNonSGR(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "preserves standard and colon-separated SGR sequences",
			input: "\x1b[31mred\x1b[0m \x1b[38;5;196mhi\x1b[m \x1b[38;2;10;20;30mx\x1b[0m \x1b[38:2::10:20:30my\x1b[0m",
			want:  "\x1b[31mred\x1b[0m \x1b[38;5;196mhi\x1b[m \x1b[38;2;10;20;30mx\x1b[0m \x1b[38:2::10:20:30my\x1b[0m",
		},
		{
			name:  "strips OSC 8 hyperlinks and non-SGR CSI while keeping SGR",
			input: "\x1b[1mSee \x1b]8;id=1;https://example.com\x1b\\docs\x1b]8;;\x1b\\\x1b[0m\x1b[2J\x1b[H\x1b[?25l",
			want:  "\x1b[1mSee docs\x1b[0m",
		},
		{
			name:  "strips OSC 52 DCS APC PM SOS RIS C1 DEL and CR",
			input: "a\x1b]52;c;abc\x07b\x1bP1\x1b\\c\x1b_G1\x1b\\d\x1b^p\x1b\\e\x1bXs\x1b\\f\x1bc\u009b2J\u009d0;t\x07\x7f\r\ng",
			want:  "abcdef\ng",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := tui.StripNonSGR(tc.input)
			if got != tc.want {
				t.Errorf("StripNonSGR(%q) = %q, want %q", tc.input, got, tc.want)
			}
			assertNoUnsafeTerminalBytes(t, got, true, true)
			if !utf8.ValidString(got) {
				t.Errorf("expected valid UTF-8 output, got %q", got)
			}
		})
	}
}

func TestTruncateUTF8Bytes(t *testing.T) {
	t.Parallel()

	if len(tui.TruncationSuffix) != 16 {
		t.Fatalf("len(TruncationSuffix) = %d, want 16", len(tui.TruncationSuffix))
	}

	if got := tui.TruncateUTF8Bytes("hello", 10, tui.TruncationSuffix); got != "hello" {
		t.Errorf("under-cap got %q, want %q", got, "hello")
	}
	if got := tui.TruncateUTF8Bytes("exact", 5, tui.TruncationSuffix); got != "exact" {
		t.Errorf("exact-cap got %q, want %q", got, "exact")
	}
	if got := tui.TruncateUTF8Bytes("hello", 0, tui.TruncationSuffix); got != "" {
		t.Errorf("zero cap got %q, want empty", got)
	}

	asciiIn := strings.Repeat("a", 64)
	asciiOut := tui.TruncateUTF8Bytes(asciiIn, 32, tui.TruncationSuffix)
	if len(asciiOut) != 32 || !strings.HasSuffix(asciiOut, tui.TruncationSuffix) {
		t.Errorf("ASCII truncated = %q (len=%d)", asciiOut, len(asciiOut))
	}

	// 3-byte runes ("漢") and 4-byte runes ("🔥") must never split mid-rune.
	han := strings.Repeat("漢", 12) // 36 bytes
	hanOut := tui.TruncateUTF8Bytes(han, 32, tui.TruncationSuffix)
	// Budget = 32 - 16 = 16 -> largest multiple of 3 <= 16 is 15 bytes (5 runes) + 16 = 31 bytes.
	if len(hanOut) > 32 || !utf8.ValidString(hanOut) || !strings.HasSuffix(hanOut, tui.TruncationSuffix) {
		t.Errorf("3-byte UTF-8 truncated invalid: %q (len=%d)", hanOut, len(hanOut))
	}
	if gotPrefix := strings.TrimSuffix(hanOut, tui.TruncationSuffix); len(gotPrefix) != 15 {
		t.Errorf("3-byte prefix len = %d, want 15", len(gotPrefix))
	}

	fire := strings.Repeat("🔥", 10) // 40 bytes
	fireOut := tui.TruncateUTF8Bytes(fire, 30, tui.TruncationSuffix)
	// Budget = 30 - 16 = 14 -> largest multiple of 4 <= 14 is 12 bytes (3 runes) + 16 = 28 bytes.
	if len(fireOut) > 30 || !utf8.ValidString(fireOut) || !strings.HasSuffix(fireOut, tui.TruncationSuffix) {
		t.Errorf("4-byte UTF-8 truncated invalid: %q (len=%d)", fireOut, len(fireOut))
	}

	noSuffixOut := tui.TruncateUTF8Bytes(fire, 10, "")
	if len(noSuffixOut) != 8 || !utf8.ValidString(noSuffixOut) {
		t.Errorf("empty-suffix truncated = %q (len=%d), want 8 valid bytes", noSuffixOut, len(noSuffixOut))
	}

	smallCapOut := tui.TruncateUTF8Bytes("🔥🔥🔥🔥", 6, tui.TruncationSuffix)
	if len(smallCapOut) > 6 || !utf8.ValidString(smallCapOut) {
		t.Errorf("maxBytes <= len(suffix) = %q (len=%d)", smallCapOut, len(smallCapOut))
	}
}
