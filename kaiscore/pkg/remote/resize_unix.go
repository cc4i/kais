//go:build unix

package remote

import (
	"context"
	"os"
	"os/exec"
	"os/signal"
	"sync"
	"syscall"

	"golang.org/x/term"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type unixResizeQueue struct {
	ch   chan engine.TTYSize
	stop func()
}

func (q *unixResizeQueue) Next() *engine.TTYSize {
	sz, ok := <-q.ch
	if !ok {
		return nil
	}
	return &sz
}

func newTerminalResizeQueue(ctx context.Context, fd int) (engine.TTYSizeQueue, func()) {
	ch := make(chan engine.TTYSize, 1)
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGWINCH)

	pushSize := func() {
		w, h, err := term.GetSize(fd)
		if err != nil || w <= 0 || h <= 0 || w > 65535 || h > 65535 {
			return
		}
		sz := engine.TTYSize{
			Width:  uint16(w), //nolint:gosec // bounded to 1..65535 above
			Height: uint16(h), //nolint:gosec // bounded to 1..65535 above
		}
		select {
		case ch <- sz:
		default:
			select {
			case <-ch:
			default:
			}
			select {
			case ch <- sz:
			default:
			}
		}
	}

	pushSize()

	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			signal.Stop(sigCh)
			close(done)
		})
	}

	go func() {
		defer close(ch)
		for {
			select {
			case <-ctx.Done():
				signal.Stop(sigCh)
				return
			case <-done:
				return
			case <-sigCh:
				pushSize()
			}
		}
	}()

	return &unixResizeQueue{ch: ch, stop: stop}, stop
}

func configureSubprocessGroup(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killSubprocessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil || cmd.Process.Pid <= 0 {
		return
	}
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
}
