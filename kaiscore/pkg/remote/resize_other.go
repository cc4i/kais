//go:build !unix

package remote

import (
	"context"
	"os/exec"
	"sync"

	"golang.org/x/term"
	"k8s.io/client-go/tools/remotecommand"
)

type staticResizeQueue struct {
	ch chan remotecommand.TerminalSize
}

func (q *staticResizeQueue) Next() *remotecommand.TerminalSize {
	sz, ok := <-q.ch
	if !ok {
		return nil
	}
	return &sz
}

func newTerminalResizeQueue(ctx context.Context, fd int) (remotecommand.TerminalSizeQueue, func()) {
	ch := make(chan remotecommand.TerminalSize, 1)
	if w, h, err := term.GetSize(fd); err == nil && w > 0 && h > 0 && w <= 65535 && h <= 65535 {
		ch <- remotecommand.TerminalSize{
			Width:  uint16(w), //nolint:gosec // bounded to 1..65535 above
			Height: uint16(h), //nolint:gosec // bounded to 1..65535 above
		}
	}

	done := make(chan struct{})
	var once sync.Once
	stop := func() {
		once.Do(func() {
			close(done)
		})
	}

	go func() {
		defer close(ch)
		select {
		case <-ctx.Done():
		case <-done:
		}
	}()

	return &staticResizeQueue{ch: ch}, stop
}

func configureSubprocessGroup(_ *exec.Cmd) {}

func killSubprocessGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = cmd.Process.Kill()
}
