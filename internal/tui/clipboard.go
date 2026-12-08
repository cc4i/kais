package tui

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
)

const (
	// MaxClipboardBytes bounds local OS clipboard payloads inclusively (256 KiB).
	MaxClipboardBytes = 256 * 1024
	// MaxOSC52Bytes bounds OSC 52 payloads inclusively (72 KiB raw -> 98,304 base64 bytes < 100,000 byte terminal ceiling).
	MaxOSC52Bytes = 72 * 1024
	// DefaultClipboardTimeout bounds asynchronous local OS clipboard subprocess execution.
	DefaultClipboardTimeout = 2 * time.Second

	defaultClipboardWaitDelay = 250 * time.Millisecond
)

// ErrClipboardUnavailable reports that no supported local OS clipboard helper exists on this host.
var ErrClipboardUnavailable = errors.New("local clipboard helper unavailable")

// ClipboardWriter abstracts dual-transport clipboard delivery (OSC 52 and optional local OS
// clipboard helpers) so automated tests can inject a deterministic recorder without mutating
// the host clipboard.
type ClipboardWriter interface {
	// WriteLocal writes sanitized text to the local host OS clipboard (pbcopy/wl-copy/xclip/xsel/clip.exe).
	WriteLocal(ctx context.Context, text string) error
	// EmitOSC52 returns a Bubble Tea v2 command that emits an OSC 52 clipboard sequence.
	EmitOSC52(text string) tea.Cmd
	// IsRemote reports whether SSH_TTY or SSH_CONNECTION is set in the environment.
	IsRemote() bool
}

type systemClipboard struct {
	goos     string
	getenv   func(string) string
	lookPath func(string) (string, error)
	runCmd   func(*exec.Cmd) error
}

// NewSystemClipboard returns the default dual-transport ClipboardWriter using Bubble Tea v2
// tea.SetClipboard for OSC 52 and pure-Go fixed-literal os/exec helpers for local sessions.
func NewSystemClipboard() ClipboardWriter {
	return &systemClipboard{
		goos:     runtime.GOOS,
		getenv:   os.Getenv,
		lookPath: exec.LookPath,
		runCmd:   defaultRunClipboardCmd,
	}
}

func defaultRunClipboardCmd(cmd *exec.Cmd) error {
	return cmd.Run()
}

func (c *systemClipboard) WriteLocal(ctx context.Context, text string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	cmdCtx, cancel := context.WithTimeout(ctx, DefaultClipboardTimeout)
	defer cancel()

	cmd, err := c.buildLocalCommand(cmdCtx)
	if err != nil {
		return err
	}
	cmd.Stdin = strings.NewReader(text)
	cmd.Stdout = nil
	cmd.Stderr = nil
	cmd.WaitDelay = defaultClipboardWaitDelay

	runCmd := c.runCmd
	if runCmd == nil {
		runCmd = defaultRunClipboardCmd
	}
	return runCmd(cmd)
}

func (c *systemClipboard) buildLocalCommand(ctx context.Context) (*exec.Cmd, error) {
	goos := c.goos
	if goos == "" {
		goos = runtime.GOOS
	}
	getenv := c.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	lookPath := c.lookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	switch goos {
	case "darwin":
		if _, err := lookPath("pbcopy"); err == nil {
			return exec.CommandContext(ctx, "pbcopy"), nil
		}
		return nil, ErrClipboardUnavailable

	case "linux", "freebsd", "openbsd", "netbsd", "dragonfly":
		if getenv("WAYLAND_DISPLAY") != "" {
			if _, err := lookPath("wl-copy"); err == nil {
				return exec.CommandContext(ctx, "wl-copy"), nil
			}
		}
		if getenv("DISPLAY") != "" {
			if _, err := lookPath("xclip"); err == nil {
				return exec.CommandContext(ctx, "xclip", "-selection", "clipboard"), nil
			}
			if _, err := lookPath("xsel"); err == nil {
				return exec.CommandContext(ctx, "xsel", "--clipboard", "--input"), nil
			}
		}
		return nil, ErrClipboardUnavailable

	case "windows":
		if _, err := lookPath("clip.exe"); err == nil {
			return exec.CommandContext(ctx, "clip.exe"), nil
		}
		return nil, ErrClipboardUnavailable

	default:
		return nil, ErrClipboardUnavailable
	}
}

func (c *systemClipboard) IsRemote() bool {
	getenv := c.getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	return getenv("SSH_TTY") != "" || getenv("SSH_CONNECTION") != ""
}

func (c *systemClipboard) EmitOSC52(text string) tea.Cmd {
	return tea.SetClipboard(text)
}

func sanitizeAndCapClipboard(raw string, maxBytes int) (string, bool) {
	clean := SanitizeMultiline(raw)
	capped := TruncateUTF8Bytes(clean, maxBytes, "")
	return capped, len(capped) < len(clean)
}
