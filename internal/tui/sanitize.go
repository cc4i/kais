package tui

import (
	"strings"
	"unicode/utf8"
)

// TruncationSuffix is appended when truncated output leaves headroom within a byte cap.
const TruncationSuffix = "\n... [truncated]"

// SanitizeMultiline strips ANSI/CSI/OSC/DCS/APC/PM/SOS escape sequences, 8-bit C1 controls,
// DEL, and unsafe C0 bytes while preserving valid UTF-8, normalizing CRLF/CR to LF, and
// expanding tabs to four spaces.
func SanitizeMultiline(s string) string {
	return sanitize(s, false, false)
}

// SanitizeInline strips escape sequences, 8-bit C1 controls, DEL, and unsafe C0 bytes and
// collapses CR, LF, and TAB runs to single ASCII spaces for single-line inputs and cells.
func SanitizeInline(s string) string {
	return sanitize(s, true, false)
}

// StripNonSGR preserves intentional SGR color/style sequences (\x1b[...m) while stripping
// OSC 8 hyperlinks, OSC 52, non-SGR CSI cursor/erase commands, DCS/APC/PM/SOS, ESC resets,
// 8-bit C1 controls, DEL, and unsafe C0 bytes.
func StripNonSGR(s string) string {
	return sanitize(s, false, true)
}

// TruncateUTF8Bytes truncates s to fit within maxBytes without splitting a multi-byte UTF-8 rune,
// reserving room for suffix whenever maxBytes exceeds len(suffix).
func TruncateUTF8Bytes(s string, maxBytes int, suffix string) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if len(suffix) >= maxBytes {
		return cutUTF8Prefix(s, maxBytes)
	}
	return cutUTF8Prefix(s, maxBytes-len(suffix)) + suffix
}

func cutUTF8Prefix(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(s) <= limit {
		return s
	}
	cut := 0
	for cut < limit {
		_, size := utf8.DecodeRuneInString(s[cut:])
		if size <= 0 || cut+size > limit {
			break
		}
		cut += size
	}
	return s[:cut]
}

func sanitize(s string, inline bool, keepSGR bool) string {
	var b strings.Builder
	b.Grow(len(s))

	inWSRun := false
	for i := 0; i < len(s); {
		ch := s[i]

		if ch == 0x1b {
			next, sgr := consumeESC(s, i, keepSGR)
			if sgr {
				b.WriteString(s[i:next])
				inWSRun = false
			}
			i = next
			continue
		}

		if ch < 0x80 {
			switch {
			case ch == '\r':
				if i+1 < len(s) && s[i+1] == '\n' {
					i++
				}
				i++
				if inline {
					if !inWSRun {
						b.WriteByte(' ')
						inWSRun = true
					}
				} else {
					b.WriteByte('\n')
				}
			case ch == '\n':
				i++
				if inline {
					if !inWSRun {
						b.WriteByte(' ')
						inWSRun = true
					}
				} else {
					b.WriteByte('\n')
				}
			case ch == '\t':
				i++
				if inline {
					if !inWSRun {
						b.WriteByte(' ')
						inWSRun = true
					}
				} else {
					b.WriteString("    ")
				}
			case ch < 0x20 || ch == 0x7f:
				i++
			default:
				b.WriteByte(ch)
				inWSRun = false
				i++
			}
			continue
		}

		r, size := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && size == 1 {
			// Invalid raw UTF-8 byte: handle C1 control ranges safely and drop malformed bytes.
			i = consumeC1(s, i, 1, ch)
			continue
		}
		if r >= 0x80 && r <= 0x9f {
			i = consumeC1(s, i, size, byte(r))
			continue
		}

		b.WriteString(s[i : i+size])
		inWSRun = false
		i += size
	}

	return b.String()
}

func consumeESC(s string, i int, keepSGR bool) (int, bool) {
	if i+1 >= len(s) {
		return i + 1, false
	}
	next := s[i+1]
	switch next {
	case '[':
		j := i + 2
		sgrOnly := true
		for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
			c := s[j]
			if (c < '0' || c > '9') && c != ';' && c != ':' {
				sgrOnly = false
			}
			j++
		}
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			sgrOnly = false
			j++
		}
		if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
			isSGR := keepSGR && sgrOnly && s[j] == 'm'
			return j + 1, isSGR
		}
		return j, false
	case ']':
		return consumeControlString(s, i+2, true), false
	case 'P', 'X', '^', '_':
		return consumeControlString(s, i+2, false), false
	default:
		if next < 0x20 || next > 0x7e {
			return i + 1, false
		}
		j := i + 1
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j < len(s) && s[j] >= 0x30 && s[j] <= 0x7e {
			j++
		}
		return j, false
	}
}

func consumeC1(s string, i, width int, code byte) int {
	start := i + width
	switch code {
	case 0x9b:
		j := start
		for j < len(s) && s[j] >= 0x30 && s[j] <= 0x3f {
			j++
		}
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
			j++
		}
		if j < len(s) && s[j] >= 0x40 && s[j] <= 0x7e {
			j++
		}
		return j
	case 0x9d:
		return consumeControlString(s, start, true)
	case 0x90, 0x98, 0x9e, 0x9f:
		return consumeControlString(s, start, false)
	default:
		return start
	}
}

func consumeControlString(s string, j int, allowBEL bool) int {
	for j < len(s) {
		c := s[j]
		if allowBEL && c == 0x07 {
			return j + 1
		}
		if c == 0x1b {
			if j+1 < len(s) && s[j+1] == '\\' {
				return j + 2
			}
			return j
		}
		if c == 0x9c {
			return j + 1
		}
		if c == 0xc2 && j+1 < len(s) && s[j+1] == 0x9c {
			return j + 2
		}
		if c == '\r' || c == '\n' {
			// Stop before line breaks so unterminated control strings cannot swallow subsequent log lines.
			return j
		}
		j++
	}
	return j
}
