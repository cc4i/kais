package tui_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestSecretDecodeOverlayMaskedByDefaultRevealToggleBinaryAndZeroWipe(t *testing.T) {
	t.Parallel()

	canary := []byte("KAIS_CANARY_SECRET_991827")
	rawBin := []byte{0x00, 0xfe, 0xed, 0xfa, 0xce, 0x89, 0x50, 0x4e}
	decode := &engine.LocalSecretDecode{
		Ref: engine.ResourceRef{
			Version:   "v1",
			Resource:  "secrets",
			Namespace: "prod",
			Name:      "app-creds",
		},
		Type: "Opaque",
		Entries: []engine.LocalSecretEntry{
			{
				Key:        "api_token",
				Value:      canary,
				Binary:     false,
				ByteLength: len(canary),
			},
			{
				Key:        "keystore.jks",
				Value:      nil,
				Binary:     true,
				ByteLength: len(rawBin),
				SHA256Hex:  "deadbeef01234567",
			},
		},
	}

	t0 := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	st := tui.NewSecretOverlayState(decode, t0)
	theme := tui.DefaultTheme()

	if !st.Active() {
		t.Fatalf("expected SecretOverlayState active after NewSecretOverlayState")
	}
	if st.Revealed() {
		t.Fatalf("expected SecretOverlayState masked by default (Revealed=false)")
	}

	// 1. Masked by default: canary MUST NOT appear in rendered output; binary renders size + sha256.
	maskedRes := st.Render(theme, 100, 24)
	maskedPlain := tui.SanitizeMultiline(maskedRes.Content)
	if strings.Contains(maskedPlain, "KAIS_CANARY_SECRET_991827") {
		t.Fatalf("masked overlay leaked canary secret:\n%s", maskedPlain)
	}
	for _, want := range []string{"prod/app-creds", "api_token", "MASKED", "keystore.jks: <binary: 8 bytes, sha256:deadbeef01234567>"} {
		if !strings.Contains(maskedPlain, want) {
			t.Errorf("masked overlay missing %q in:\n%s", want, maskedPlain)
		}
	}
	assertNoUnsafeTerminalBytes(t, maskedRes.Content, true, true)

	// 2. Toggle reveal: canary appears locally, binary STILL renders size+sha256 only (never raw binary bytes).
	if !st.ToggleReveal(t0.Add(5 * time.Second)) {
		t.Fatalf("ToggleReveal returned false, want true")
	}
	revealedRes := st.Render(theme, 100, 24)
	revealedPlain := tui.SanitizeMultiline(revealedRes.Content)
	for _, want := range []string{"api_token: KAIS_CANARY_SECRET_991827", "keystore.jks: <binary: 8 bytes, sha256:deadbeef01234567>", "REVEALED"} {
		if !strings.Contains(revealedPlain, want) {
			t.Errorf("revealed overlay missing %q in:\n%s", want, revealedPlain)
		}
	}
	assertNoUnsafeTerminalBytes(t, revealedRes.Content, true, true)

	// 3. Idle expiration: 59s since last activity is NOT expired; 60s expires and wipes mutable []byte in place.
	if st.ExpireIfIdle(t0.Add(64 * time.Second)) {
		t.Fatalf("ExpireIfIdle triggered early at 59s idle")
	}
	if !st.Active() {
		t.Fatalf("state unexpectedly closed before 60s idle TTL")
	}
	if !st.ExpireIfIdle(t0.Add(65 * time.Second)) {
		t.Fatalf("ExpireIfIdle did not expire at 60s idle TTL")
	}
	if st.Active() {
		t.Fatalf("state still active after idle expiration")
	}
	// Underlying mutable backing slice MUST be zeroed in place via clear(e.Value).
	if !bytes.Equal(canary, make([]byte, len(canary))) {
		t.Errorf("canary []byte was not zeroed in place: %q", canary)
	}
	if len(decode.Entries) != 0 {
		t.Errorf("decode.Entries not cleared: len=%d", len(decode.Entries))
	}
}

func TestSecretDecodeOverlayCloseZeroAndANSISanitization(t *testing.T) {
	t.Parallel()

	// Malicious secret value containing terminal escape injection (OSC 52 / CSI clear).
	injected := []byte("val\x1b]52;c;ZXZpbA==\x07\x1b[2Jsecret")
	decode := &engine.LocalSecretDecode{
		Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "ns1", Name: "evil"},
		Entries: []engine.LocalSecretEntry{
			{
				Key:        "k\x1b[31m1",
				Value:      injected,
				ByteLength: len(injected),
			},
			{
				Key:        "bin_with_value",
				Value:      []byte{0x01, 0x02, 0x03},
				Binary:     true,
				ByteLength: 3,
				SHA256Hex:  "abc123",
			},
		},
	}

	now := time.Now()
	st := tui.NewSecretOverlayState(decode, now)
	st.SetRevealed(true, now)
	res := st.Render(tui.DefaultTheme(), 90, 20)
	assertNoUnsafeTerminalBytes(t, res.Content, true, true)
	plain := tui.SanitizeMultiline(res.Content)
	if strings.Contains(plain, "ZXZpbA==") {
		t.Errorf("OSC 52 payload leaked into Secret overlay:\n%s", plain)
	}
	if !strings.Contains(plain, "bin_with_value: <binary: 3 bytes, sha256:abc123>") {
		t.Errorf("binary entry with non-nil Value did not render size+sha256 safely:\n%s", plain)
	}

	// Deterministic Close() wipes both mutable slices and clears state.
	binSlice := decode.Entries[1].Value
	st.Close()
	if st.Active() || st.Revealed() {
		t.Errorf("Close() left state active=%v revealed=%v", st.Active(), st.Revealed())
	}
	if !bytes.Equal(injected, make([]byte, len(injected))) {
		t.Errorf("Close() did not zero injected []byte in place")
	}
	if !bytes.Equal(binSlice, make([]byte, len(binSlice))) {
		t.Errorf("Close() did not zero binary []byte in place")
	}

	// Rendering after Close() must not panic or leak anything.
	afterClose := st.Render(tui.DefaultTheme(), 90, 20)
	if strings.Contains(tui.SanitizeMultiline(afterClose.Content), "secret") {
		t.Errorf("post-Close render leaked secret content")
	}
}
