package tui

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// Compile-time check that *RemoteExecCommand satisfies Bubble Tea v2 tea.ExecCommand.
var _ tea.ExecCommand = (*RemoteExecCommand)(nil)

// RemoteExecMode selects whether RemoteExecCommand executes pod exec, attach, or ephemeral debug.
type RemoteExecMode string

const (
	// RemoteExecModeExec executes an interactive or non-interactive command inside a container.
	RemoteExecModeExec RemoteExecMode = "exec"
	// RemoteExecModeAttach attaches stdin/stdout/stderr to an existing running container process.
	RemoteExecModeAttach RemoteExecMode = "attach"
	// RemoteExecModeDebug injects a v1.EphemeralContainer and attaches interactively.
	RemoteExecModeDebug RemoteExecMode = "debug"
)

// RemoteExecDoneMsg is emitted by NewRemoteExecCmd / NewRemoteDebugCmd once the in-process
// remotecommand session finishes and Bubble Tea v2 resumes alt-screen rendering.
type RemoteExecDoneMsg struct {
	Mode          RemoteExecMode
	Namespace     string
	Pod           string
	Container     string
	EphemeralName string
	Err           error
}

// RemoteExecCommand adapts pure-Go engine.RemoteExecutor to Bubble Tea v2's tea.ExecCommand
// interface so interactive exec, attach, and debug sessions run strictly in-process without
// external kubectl binaries or kaiscore/pkg/remote imports.
type RemoteExecCommand struct {
	ctx       context.Context
	executor  engine.RemoteExecutor
	mode      RemoteExecMode
	execReq   engine.ExecRequest
	debugReq  engine.DebugRequest
	sizeQueue engine.TTYSizeQueue

	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer

	mu            sync.Mutex
	ephemeralName string
}

// NewRemoteExecCommand constructs an in-process tea.ExecCommand for container exec or attach.
func NewRemoteExecCommand(ctx context.Context, executor engine.RemoteExecutor, req engine.ExecRequest) *RemoteExecCommand {
	if ctx == nil {
		ctx = context.Background()
	}
	reqCopy := req
	reqCopy.Command = slices.Clone(req.Command)
	mode := RemoteExecModeExec
	if reqCopy.AttachOnly {
		mode = RemoteExecModeAttach
	}
	return &RemoteExecCommand{
		ctx:      ctx,
		executor: executor,
		mode:     mode,
		execReq:  reqCopy,
	}
}

// NewRemoteDebugCommand constructs an in-process tea.ExecCommand for ephemeral container debugging.
func NewRemoteDebugCommand(ctx context.Context, executor engine.RemoteExecutor, req engine.DebugRequest) *RemoteExecCommand {
	if ctx == nil {
		ctx = context.Background()
	}
	reqCopy := req
	reqCopy.Command = slices.Clone(req.Command)
	return &RemoteExecCommand{
		ctx:      ctx,
		executor: executor,
		mode:     RemoteExecModeDebug,
		debugReq: reqCopy,
	}
}

// SetSizeQueue attaches an optional terminal resize queue for interactive TTY sessions.
func (c *RemoteExecCommand) SetSizeQueue(q engine.TTYSizeQueue) {
	if c == nil {
		return
	}
	c.sizeQueue = q
}

// SetStdin wires the terminal stdin reader provided by Bubble Tea v2 tea.Exec.
func (c *RemoteExecCommand) SetStdin(r io.Reader) {
	if c == nil {
		return
	}
	c.stdin = r
}

// SetStdout wires the terminal stdout writer provided by Bubble Tea v2 tea.Exec.
func (c *RemoteExecCommand) SetStdout(w io.Writer) {
	if c == nil {
		return
	}
	c.stdout = w
}

// SetStderr wires the terminal stderr writer provided by Bubble Tea v2 tea.Exec.
func (c *RemoteExecCommand) SetStderr(w io.Writer) {
	if c == nil {
		return
	}
	c.stderr = w
}

// EphemeralName returns the injected ephemeral container name recorded during Debug execution.
func (c *RemoteExecCommand) EphemeralName() string {
	if c == nil {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.ephemeralName
}

// Run executes the remote session synchronously while Bubble Tea v2 has suspended alt-screen I/O.
func (c *RemoteExecCommand) Run() error {
	if c == nil || c.executor == nil {
		return errors.New("remote executor unavailable")
	}
	ctx := c.ctx
	if ctx == nil {
		ctx = context.Background()
	}
	streams := engine.TTYStreams{
		Stdin:     c.stdin,
		Stdout:    c.stdout,
		Stderr:    c.stderr,
		SizeQueue: c.sizeQueue,
	}
	switch c.mode {
	case RemoteExecModeExec, RemoteExecModeAttach:
		if strings.TrimSpace(c.execReq.Pod) == "" {
			return errors.New("exec target pod must not be empty")
		}
		req := c.execReq
		if c.mode == RemoteExecModeAttach {
			req.AttachOnly = true
		}
		return c.executor.Exec(ctx, req, streams)
	case RemoteExecModeDebug:
		if strings.TrimSpace(c.debugReq.Pod) == "" {
			return errors.New("debug target pod must not be empty")
		}
		name, err := c.executor.Debug(ctx, c.debugReq, streams)
		c.mu.Lock()
		c.ephemeralName = name
		c.mu.Unlock()
		return err
	default:
		return fmt.Errorf("unsupported remote exec mode %q", c.mode)
	}
}

// NewRemoteExecCmd wraps an exec/attach RemoteExecCommand inside Bubble Tea v2 tea.Exec.
func NewRemoteExecCmd(ctx context.Context, executor engine.RemoteExecutor, req engine.ExecRequest) tea.Cmd {
	cmd := NewRemoteExecCommand(ctx, executor, req)
	return tea.Exec(cmd, func(err error) tea.Msg {
		return RemoteExecDoneMsg{
			Mode:      cmd.mode,
			Namespace: req.Namespace,
			Pod:       req.Pod,
			Container: req.Container,
			Err:       err,
		}
	})
}

// NewRemoteDebugCmd wraps an ephemeral-container debug RemoteExecCommand inside Bubble Tea v2 tea.Exec.
func NewRemoteDebugCmd(ctx context.Context, executor engine.RemoteExecutor, req engine.DebugRequest) tea.Cmd {
	cmd := NewRemoteDebugCommand(ctx, executor, req)
	return tea.Exec(cmd, func(err error) tea.Msg {
		return RemoteExecDoneMsg{
			Mode:          RemoteExecModeDebug,
			Namespace:     req.Namespace,
			Pod:           req.Pod,
			Container:     req.TargetContainer,
			EphemeralName: cmd.EphemeralName(),
			Err:           err,
		}
	})
}
