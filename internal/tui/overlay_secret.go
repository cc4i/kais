package tui

import (
	"fmt"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// DefaultSecretOverlayIdleTTL bounds ephemeral local Secret overlay residency before
// automatic in-place memory zeroing and close.
const DefaultSecretOverlayIdleTTL = 60 * time.Second

// SecretOverlayState owns ephemeral local-only decoded Secret data for OverlaySecretDecode.
// It lives strictly outside ViewSpec, WorkspaceState, session JSONL, audit logs, and LLM egress.
type SecretOverlayState struct {
	decode       *engine.LocalSecretDecode
	revealed     bool
	scrollOffset int
	openedAt     time.Time
	lastActiveAt time.Time
	idleTTL      time.Duration
}

// NewSecretOverlayState initializes a masked-by-default ephemeral overlay state around decode.
func NewSecretOverlayState(decode *engine.LocalSecretDecode, now time.Time) *SecretOverlayState {
	st := &SecretOverlayState{idleTTL: DefaultSecretOverlayIdleTTL}
	st.Open(decode, now)
	return st
}

// Open replaces any previously held Secret decode (zeroing it first) and starts masked by default.
func (s *SecretOverlayState) Open(decode *engine.LocalSecretDecode, now time.Time) {
	if s == nil {
		return
	}
	s.Zero()
	if decode == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	if s.idleTTL <= 0 {
		s.idleTTL = DefaultSecretOverlayIdleTTL
	}
	s.decode = decode
	s.revealed = false
	s.scrollOffset = 0
	s.openedAt = now
	s.lastActiveAt = now
}

// Active reports whether an ephemeral LocalSecretDecode is currently open.
func (s *SecretOverlayState) Active() bool {
	return s != nil && s.decode != nil
}

// Revealed reports whether plaintext UTF-8 Secret values are currently unmasked.
func (s *SecretOverlayState) Revealed() bool {
	return s != nil && s.decode != nil && s.revealed
}

// ScrollOffset returns the current vertical scroll offset within the modal body.
func (s *SecretOverlayState) ScrollOffset() int {
	if s == nil {
		return 0
	}
	return s.scrollOffset
}

// SetScrollOffset updates scroll offset and refreshes the idle timer.
func (s *SecretOverlayState) SetScrollOffset(off int, now time.Time) {
	if !s.Active() {
		return
	}
	if off < 0 {
		off = 0
	}
	s.scrollOffset = off
	s.Touch(now)
}

// ToggleReveal switches between masked-by-default and revealed local display and refreshes idle TTL.
func (s *SecretOverlayState) ToggleReveal(now time.Time) bool {
	if !s.Active() {
		return false
	}
	s.revealed = !s.revealed
	s.Touch(now)
	return s.revealed
}

// SetRevealed explicitly sets the masked/revealed state and refreshes idle TTL.
func (s *SecretOverlayState) SetRevealed(reveal bool, now time.Time) {
	if !s.Active() {
		return
	}
	s.revealed = reveal
	s.Touch(now)
}

// Touch updates the last-interaction timestamp used for 60s idle auto-wipe.
func (s *SecretOverlayState) Touch(now time.Time) {
	if !s.Active() {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}
	s.lastActiveAt = now
}

// Expired reports whether the active Secret overlay has met or exceeded its idle TTL.
func (s *SecretOverlayState) Expired(now time.Time) bool {
	if !s.Active() || s.lastActiveAt.IsZero() {
		return false
	}
	if now.IsZero() {
		now = time.Now()
	}
	ttl := s.idleTTL
	if ttl <= 0 {
		ttl = DefaultSecretOverlayIdleTTL
	}
	return now.Sub(s.lastActiveAt) >= ttl
}

// ExpireIfIdle wipes and closes the Secret overlay when idle TTL has elapsed.
func (s *SecretOverlayState) ExpireIfIdle(now time.Time) bool {
	if !s.Expired(now) {
		return false
	}
	s.Close()
	return true
}

// Zero deterministically calls LocalSecretDecode.Zero() (clear(e.Value) on every mutable []byte)
// and resets all overlay fields.
func (s *SecretOverlayState) Zero() {
	if s == nil {
		return
	}
	if s.decode != nil {
		s.decode.Zero()
		s.decode = nil
	}
	s.revealed = false
	s.scrollOffset = 0
	s.openedAt = time.Time{}
	s.lastActiveAt = time.Time{}
}

// Close deterministically wipes decoded Secret bytes via Zero() and closes the overlay state.
func (s *SecretOverlayState) Close() {
	s.Zero()
}

// Render renders the current ephemeral Secret overlay state without mutating state.
func (s *SecretOverlayState) Render(theme Theme, width, height int) RenderResult {
	if s == nil {
		return RenderSecretDecodeOverlay(nil, false, 0, theme, width, height)
	}
	return RenderSecretDecodeOverlay(s.decode, s.revealed, s.scrollOffset, theme, width, height)
}

// RenderSecretDecodeOverlay renders an ephemeral local-only Secret decode modal.
// Values are masked unless revealed is true, binary entries always display byte length and SHA-256
// digest only (never raw binary bytes), and all text is sanitized against terminal escape injection.
func RenderSecretDecodeOverlay(decode *engine.LocalSecretDecode, revealed bool, scrollOffset int, theme Theme, width, height int) RenderResult {
	if width <= 0 || height <= 0 {
		return RenderResult{}
	}

	pal := theme.Palette()
	warnStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusHighlight)).Bold(true)
	keyStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true)
	mutedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
	binStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.AccentCyan))

	fqn := "none"
	secType := "Opaque"
	keyCount := 0
	if decode != nil {
		fqn = nonEmpty(SanitizeInline(decode.Ref.FQN()), "unknown")
		secType = nonEmpty(SanitizeInline(decode.Type), "Opaque")
		keyCount = len(decode.Entries)
	}

	maskLabel := "MASKED (Space/r to reveal)"
	if revealed {
		maskLabel = "REVEALED (Space/r to mask)"
	}
	subtitle := fmt.Sprintf("Secret: %s | Type: %s | Keys: %d | %s", fqn, secType, keyCount, maskLabel)

	bodyLines := make([]string, 0, keyCount*2+4)
	bodyLines = append(bodyLines,
		warnStyle.Render("LOCAL-ONLY EPHEMERAL VIEW: Never sent to LLM, audit log, or session history. Auto-wipes on Esc/q/blur/switch/60s."),
		"",
	)

	if decode == nil || len(decode.Entries) == 0 {
		bodyLines = append(bodyLines, mutedStyle.Render("No Secret data keys available (closed or empty)."))
	} else {
		for _, entry := range decode.Entries {
			k := nonEmpty(SanitizeInline(entry.Key), "<unnamed>")
			if entry.Binary {
				sha := nonEmpty(SanitizeInline(entry.SHA256Hex), "unavailable")
				byteLen := entry.ByteLength
				if byteLen <= 0 && len(entry.Value) > 0 {
					byteLen = len(entry.Value)
				}
				bodyLines = append(bodyLines, keyStyle.Render(k+": ")+binStyle.Render(fmt.Sprintf("<binary: %d bytes, sha256:%s>", byteLen, sha)))
				continue
			}

			byteLen := entry.ByteLength
			if byteLen <= 0 {
				byteLen = len(entry.Value)
			}
			if !revealed {
				bodyLines = append(bodyLines, keyStyle.Render(k+": ")+mutedStyle.Render(fmt.Sprintf("•••••••• (%d bytes, hidden)", byteLen)))
				continue
			}

			val := SanitizeMultiline(string(entry.Value))
			if !strings.Contains(val, "\n") {
				bodyLines = append(bodyLines, keyStyle.Render(k+": ")+val)
				continue
			}
			bodyLines = append(bodyLines, keyStyle.Render(k+":"))
			for _, sub := range strings.Split(val, "\n") {
				bodyLines = append(bodyLines, "  "+sub)
			}
		}
	}

	return renderOverlayBox(
		"Local Secret Decode (x) — LOCAL ONLY",
		subtitle,
		bodyLines,
		"Space/r reveal/mask | j/k PgUp/PgDn scroll | Esc / q / x wipe & close",
		scrollOffset,
		theme,
		width,
		height,
	)
}
