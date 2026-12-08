package tui

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestSystemClipboardFixedLiteralCmdAndBSDDispatch(t *testing.T) {
	t.Parallel()

	// Verify NewSystemClipboard wires defaults cleanly without invoking any subprocess.
	def := NewSystemClipboard()
	if def == nil {
		t.Fatal("NewSystemClipboard() returned nil")
	}
	sc, ok := def.(*systemClipboard)
	if !ok {
		t.Fatalf("NewSystemClipboard() type = %T, want *systemClipboard", def)
	}
	if sc.goos != runtime.GOOS {
		t.Errorf("default goos = %q, want %q", sc.goos, runtime.GOOS)
	}
	if sc.getenv == nil || sc.lookPath == nil || sc.runCmd == nil {
		t.Errorf("default seams must be non-nil: getenv=%v lookPath=%v runCmd=%v", sc.getenv != nil, sc.lookPath != nil, sc.runCmd != nil)
	}

	type testCase struct {
		name      string
		goos      string
		env       map[string]string
		bins      map[string]string
		payload   string
		wantArgs  []string
		wantErrIs error
	}

	cases := []testCase{
		{
			name:     "darwin uses pbcopy",
			goos:     "darwin",
			bins:     map[string]string{"pbcopy": "/usr/bin/pbcopy"},
			payload:  "payments/checkout-0\nline2",
			wantArgs: []string{"pbcopy"},
		},
		{
			name:      "darwin missing pbcopy returns ErrClipboardUnavailable",
			goos:      "darwin",
			bins:      map[string]string{},
			payload:   "test",
			wantErrIs: ErrClipboardUnavailable,
		},
		{
			name:     "windows uses clip.exe",
			goos:     "windows",
			bins:     map[string]string{"clip.exe": `C:\Windows\System32\clip.exe`},
			payload:  "kubectl get pods -A",
			wantArgs: []string{"clip.exe"},
		},
		{
			name:      "windows missing clip.exe returns ErrClipboardUnavailable",
			goos:      "windows",
			bins:      map[string]string{},
			payload:   "test",
			wantErrIs: ErrClipboardUnavailable,
		},
		{
			name:      "unsupported goos returns ErrClipboardUnavailable",
			goos:      "plan9",
			env:       map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"},
			bins:      map[string]string{"pbcopy": "/bin/pbcopy", "wl-copy": "/bin/wl-copy", "xclip": "/bin/xclip"},
			payload:   "test",
			wantErrIs: ErrClipboardUnavailable,
		},
	}

	unixOSes := []string{"linux", "freebsd", "openbsd", "netbsd", "dragonfly"}
	for _, goos := range unixOSes {
		cases = append(cases,
			testCase{
				name:     goos + " wayland uses wl-copy",
				goos:     goos,
				env:      map[string]string{"WAYLAND_DISPLAY": "wayland-0"},
				bins:     map[string]string{"wl-copy": "/usr/bin/wl-copy"},
				payload:  "wayland payload 🔥",
				wantArgs: []string{"wl-copy"},
			},
			testCase{
				name:     goos + " wayland takes precedence over x11",
				goos:     goos,
				env:      map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"},
				bins:     map[string]string{"wl-copy": "/usr/bin/wl-copy", "xclip": "/usr/bin/xclip", "xsel": "/usr/bin/xsel"},
				payload:  "prefer wayland",
				wantArgs: []string{"wl-copy"},
			},
			testCase{
				name:     goos + " xwayland falls back to xclip when wl-copy missing",
				goos:     goos,
				env:      map[string]string{"WAYLAND_DISPLAY": "wayland-0", "DISPLAY": ":0"},
				bins:     map[string]string{"xclip": "/usr/bin/xclip", "xsel": "/usr/bin/xsel"},
				payload:  "xwayland xclip",
				wantArgs: []string{"xclip", "-selection", "clipboard"},
			},
			testCase{
				name:     goos + " x11 uses xclip",
				goos:     goos,
				env:      map[string]string{"DISPLAY": ":0"},
				bins:     map[string]string{"xclip": "/usr/bin/xclip", "xsel": "/usr/bin/xsel"},
				payload:  "x11 xclip payload",
				wantArgs: []string{"xclip", "-selection", "clipboard"},
			},
			testCase{
				name:     goos + " x11 falls back to xsel when xclip missing",
				goos:     goos,
				env:      map[string]string{"DISPLAY": ":0"},
				bins:     map[string]string{"xsel": "/usr/bin/xsel"},
				payload:  "x11 xsel payload",
				wantArgs: []string{"xsel", "--clipboard", "--input"},
			},
			testCase{
				name:      goos + " wayland without wl-copy and empty DISPLAY returns ErrClipboardUnavailable",
				goos:      goos,
				env:       map[string]string{"WAYLAND_DISPLAY": "wayland-0"},
				bins:      map[string]string{"xclip": "/usr/bin/xclip", "xsel": "/usr/bin/xsel"},
				payload:   "no x11",
				wantErrIs: ErrClipboardUnavailable,
			},
			testCase{
				name:      goos + " headless with empty DISPLAY and WAYLAND_DISPLAY returns ErrClipboardUnavailable",
				goos:      goos,
				env:       map[string]string{},
				bins:      map[string]string{"wl-copy": "/usr/bin/wl-copy", "xclip": "/usr/bin/xclip", "xsel": "/usr/bin/xsel"},
				payload:   "headless",
				wantErrIs: ErrClipboardUnavailable,
			},
			testCase{
				name:      goos + " x11 missing both xclip and xsel returns ErrClipboardUnavailable",
				goos:      goos,
				env:       map[string]string{"DISPLAY": ":0"},
				bins:      map[string]string{},
				payload:   "no helper",
				wantErrIs: ErrClipboardUnavailable,
			},
		)
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var (
				gotCmd   *exec.Cmd
				gotStdin string
				runCalls int
			)
			w := &systemClipboard{
				goos: tc.goos,
				getenv: func(k string) string {
					return tc.env[k]
				},
				lookPath: func(file string) (string, error) {
					if p, ok := tc.bins[file]; ok {
						return p, nil
					}
					return "", exec.ErrNotFound
				},
				runCmd: func(cmd *exec.Cmd) error {
					runCalls++
					gotCmd = cmd
					if cmd.Stdin != nil {
						data, err := io.ReadAll(cmd.Stdin)
						if err != nil {
							return err
						}
						gotStdin = string(data)
					}
					return nil
				},
			}

			err := w.WriteLocal(context.Background(), tc.payload)
			if tc.wantErrIs != nil {
				if !errors.Is(err, tc.wantErrIs) {
					t.Fatalf("WriteLocal() error = %v, want %v", err, tc.wantErrIs)
				}
				if runCalls != 0 {
					t.Fatalf("runCmd called %d times on unavailable helper, want 0", runCalls)
				}
				return
			}

			if err != nil {
				t.Fatalf("WriteLocal() unexpected error: %v", err)
			}
			if runCalls != 1 {
				t.Fatalf("runCmd called %d times, want 1", runCalls)
			}
			if gotCmd == nil {
				t.Fatal("captured *exec.Cmd is nil")
			}
			if !slices.Equal(gotCmd.Args, tc.wantArgs) {
				t.Errorf("cmd.Args = %q, want %q", gotCmd.Args, tc.wantArgs)
			}
			if gotStdin != tc.payload {
				t.Errorf("cmd.Stdin bytes = %q, want %q", gotStdin, tc.payload)
			}
			if gotCmd.Stdout != nil {
				t.Errorf("cmd.Stdout = %v, want nil (pipe-hang immunity)", gotCmd.Stdout)
			}
			if gotCmd.Stderr != nil {
				t.Errorf("cmd.Stderr = %v, want nil (pipe-hang immunity)", gotCmd.Stderr)
			}
			if gotCmd.WaitDelay != 250*time.Millisecond {
				t.Errorf("cmd.WaitDelay = %v, want %v", gotCmd.WaitDelay, 250*time.Millisecond)
			}
		})
	}
}

func TestSystemClipboardTimeoutAndWaitDelay(t *testing.T) {
	t.Parallel()

	if DefaultClipboardTimeout != 2*time.Second {
		t.Fatalf("DefaultClipboardTimeout = %v, want 2s", DefaultClipboardTimeout)
	}

	t.Run("context timeout cancels blocked runCmd and preserves WaitDelay", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()

		var capturedWaitDelay time.Duration
		var stdoutNil, stderrNil bool
		w := &systemClipboard{
			goos:   "darwin",
			getenv: func(string) string { return "" },
			lookPath: func(file string) (string, error) {
				if file == "pbcopy" {
					return "/usr/bin/pbcopy", nil
				}
				return "", exec.ErrNotFound
			},
			runCmd: func(cmd *exec.Cmd) error {
				capturedWaitDelay = cmd.WaitDelay
				stdoutNil = cmd.Stdout == nil
				stderrNil = cmd.Stderr == nil
				<-ctx.Done()
				return ctx.Err()
			},
		}

		start := time.Now()
		err := w.WriteLocal(ctx, "hanging clipboard helper")
		elapsed := time.Since(start)

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("WriteLocal() error = %v, want context.DeadlineExceeded", err)
		}
		if elapsed > time.Second {
			t.Errorf("WriteLocal() took %v, expected prompt cancellation near 20ms", elapsed)
		}
		if capturedWaitDelay != 250*time.Millisecond {
			t.Errorf("cmd.WaitDelay = %v, want 250ms", capturedWaitDelay)
		}
		if !stdoutNil || !stderrNil {
			t.Errorf("expected cmd.Stdout==nil (%v) and cmd.Stderr==nil (%v)", stdoutNil, stderrNil)
		}
	})

	t.Run("already canceled context returns immediately without invoking runCmd", func(t *testing.T) {
		t.Parallel()

		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		runCalled := false
		w := &systemClipboard{
			goos:   "darwin",
			getenv: func(string) string { return "" },
			lookPath: func(string) (string, error) {
				return "/usr/bin/pbcopy", nil
			},
			runCmd: func(*exec.Cmd) error {
				runCalled = true
				return nil
			},
		}

		err := w.WriteLocal(ctx, "canceled")
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("WriteLocal() error = %v, want context.Canceled", err)
		}
		if runCalled {
			t.Fatal("runCmd should not be called when context is already canceled")
		}
	})

	t.Run("propagates runCmd execution errors cleanly", func(t *testing.T) {
		t.Parallel()

		sentinel := errors.New("clipboard helper exited with status 1")
		var gotWaitDelay time.Duration
		w := &systemClipboard{
			goos: "linux",
			getenv: func(k string) string {
				if k == "DISPLAY" {
					return ":0"
				}
				return ""
			},
			lookPath: func(file string) (string, error) {
				if file == "xclip" {
					return "/usr/bin/xclip", nil
				}
				return "", exec.ErrNotFound
			},
			runCmd: func(cmd *exec.Cmd) error {
				gotWaitDelay = cmd.WaitDelay
				return sentinel
			},
		}

		err := w.WriteLocal(context.Background(), "failing payload")
		if !errors.Is(err, sentinel) {
			t.Fatalf("WriteLocal() error = %v, want %v", err, sentinel)
		}
		if gotWaitDelay != 250*time.Millisecond {
			t.Errorf("cmd.WaitDelay = %v, want 250ms", gotWaitDelay)
		}
	})
}

func TestSystemClipboardRemoteAndOSC52AndCaps(t *testing.T) {
	t.Parallel()

	if MaxClipboardBytes != 256*1024 {
		t.Fatalf("MaxClipboardBytes = %d, want %d", MaxClipboardBytes, 256*1024)
	}
	if MaxOSC52Bytes != 72*1024 {
		t.Fatalf("MaxOSC52Bytes = %d, want %d", MaxOSC52Bytes, 72*1024)
	}
	if b64Len := base64.StdEncoding.EncodedLen(MaxOSC52Bytes); b64Len != 98304 || b64Len >= 100000 {
		t.Fatalf("base64 encoded length for MaxOSC52Bytes = %d, want 98304 (< 100000)", b64Len)
	}

	t.Run("IsRemote detects SSH_TTY and SSH_CONNECTION", func(t *testing.T) {
		t.Parallel()

		remoteCases := []struct {
			name string
			env  map[string]string
			want bool
		}{
			{
				name: "both unset is local",
				env:  map[string]string{},
				want: false,
			},
			{
				name: "SSH_TTY set is remote",
				env:  map[string]string{"SSH_TTY": "/dev/pts/1"},
				want: true,
			},
			{
				name: "SSH_CONNECTION set is remote",
				env:  map[string]string{"SSH_CONNECTION": "10.0.0.1 54321 10.0.0.2 22"},
				want: true,
			},
			{
				name: "both set is remote",
				env:  map[string]string{"SSH_TTY": "/dev/pts/2", "SSH_CONNECTION": "10.0.0.1 54321 10.0.0.2 22"},
				want: true,
			},
		}
		for _, tc := range remoteCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				w := &systemClipboard{
					getenv: func(k string) string { return tc.env[k] },
				}
				if got := w.IsRemote(); got != tc.want {
					t.Errorf("IsRemote() = %v, want %v", got, tc.want)
				}
			})
		}
	})

	t.Run("EmitOSC52 returns non-nil tea.Cmd carrying payload", func(t *testing.T) {
		t.Parallel()

		w := &systemClipboard{}
		cmd := w.EmitOSC52("payments/checkout-0")
		if cmd == nil {
			t.Fatal("EmitOSC52() returned nil tea.Cmd")
		}
		msg := cmd()
		if msg == nil {
			t.Fatal("EmitOSC52()() returned nil tea.Msg")
		}
		if got := fmt.Sprint(msg); got != "payments/checkout-0" {
			t.Errorf("EmitOSC52() message = %q, want %q", got, "payments/checkout-0")
		}
	})

	t.Run("sanitizeAndCapClipboard strips hostile escape sequences and normalizes CRLF", func(t *testing.T) {
		t.Parallel()

		hostile := "pod\x1b]52;c;cHduZWQ=\x07-\x1b[2J\x1b[31mready\x1b[0m\r\n" +
			"\x1b]8;;https://evil.example\x1b\\link\x1b]8;;\x1b\\" +
			"\x1bP1$r\x1b\\\x1b_Ga=T\x1b\\\u009b2J\u009d0;title\x07" +
			string([]byte{0x9b}) + "2K\x00\x07\x7fok"

		got, truncated := sanitizeAndCapClipboard(hostile, MaxClipboardBytes)
		want := "pod-ready\nlinkok"
		if got != want {
			t.Errorf("sanitizeAndCapClipboard() = %q, want %q", got, want)
		}
		if truncated {
			t.Errorf("truncated = true, want false")
		}
		if strings.ContainsAny(got, "\x1b\r\x7f\x00\x07") {
			t.Errorf("sanitized output still contains unsafe control bytes: %q", got)
		}
		if !utf8.ValidString(got) {
			t.Errorf("sanitized output is not valid UTF-8: %q", got)
		}
	})

	t.Run("sanitizeAndCapClipboard enforces 72 KiB and 256 KiB UTF-8 rune boundaries", func(t *testing.T) {
		t.Parallel()

		capCases := []struct {
			name        string
			capBytes    int
			padBytes    int
			boundaryStr string
			wantLen     int
		}{
			{
				name:        "72 KiB cap does not split 4-byte emoji rune",
				capBytes:    MaxOSC52Bytes,
				padBytes:    MaxOSC52Bytes - 1,
				boundaryStr: "🔥tail",
				wantLen:     MaxOSC52Bytes - 1,
			},
			{
				name:        "72 KiB cap does not split 3-byte CJK rune",
				capBytes:    MaxOSC52Bytes,
				padBytes:    MaxOSC52Bytes - 2,
				boundaryStr: "漢tail",
				wantLen:     MaxOSC52Bytes - 2,
			},
			{
				name:        "256 KiB cap does not split 4-byte emoji rune",
				capBytes:    MaxClipboardBytes,
				padBytes:    MaxClipboardBytes - 2,
				boundaryStr: "🚀extra",
				wantLen:     MaxClipboardBytes - 2,
			},
			{
				name:        "256 KiB cap does not split 3-byte CJK rune",
				capBytes:    MaxClipboardBytes,
				padBytes:    MaxClipboardBytes - 1,
				boundaryStr: "日本語",
				wantLen:     MaxClipboardBytes - 1,
			},
		}

		for _, tc := range capCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				raw := strings.Repeat("a", tc.padBytes) + tc.boundaryStr
				got, truncated := sanitizeAndCapClipboard(raw, tc.capBytes)
				if !truncated {
					t.Errorf("truncated = false, want true")
				}
				if len(got) != tc.wantLen {
					t.Errorf("len(got) = %d, want %d (cap=%d)", len(got), tc.wantLen, tc.capBytes)
				}
				if len(got) > tc.capBytes {
					t.Errorf("len(got) = %d exceeds cap %d", len(got), tc.capBytes)
				}
				if !utf8.ValidString(got) {
					t.Error("truncated payload is not valid UTF-8")
				}
				if strings.Contains(got, TruncationSuffix) {
					t.Error("clipboard payload must not append display TruncationSuffix")
				}
				if tc.capBytes == MaxOSC52Bytes {
					if b64 := base64.StdEncoding.EncodedLen(len(got)); b64 >= 100000 {
						t.Errorf("OSC 52 base64 length = %d, want < 100000", b64)
					}
				}
			})
		}

		// Exact cap should not report truncation.
		exact := strings.Repeat("x", MaxOSC52Bytes)
		gotExact, truncExact := sanitizeAndCapClipboard(exact, MaxOSC52Bytes)
		if truncExact || len(gotExact) != MaxOSC52Bytes {
			t.Errorf("exact-fit cap: len=%d truncated=%v, want len=%d truncated=false", len(gotExact), truncExact, MaxOSC52Bytes)
		}

		// Non-positive cap edge cases.
		if gotZero, truncZero := sanitizeAndCapClipboard("abc", 0); gotZero != "" || !truncZero {
			t.Errorf("zero cap on non-empty = (%q, %v), want (\"\", true)", gotZero, truncZero)
		}
		if gotEmpty, truncEmpty := sanitizeAndCapClipboard("", 0); gotEmpty != "" || truncEmpty {
			t.Errorf("zero cap on empty = (%q, %v), want (\"\", false)", gotEmpty, truncEmpty)
		}
	})
}
