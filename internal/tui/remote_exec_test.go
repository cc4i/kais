package tui_test

import (
	"bytes"
	"context"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type fakeRemoteExecutor struct {
	execCalled   bool
	debugCalled  bool
	gotExecReq   engine.ExecRequest
	gotDebugReq  engine.DebugRequest
	gotStdinText string
	gotSize      *engine.TTYSize
	writeStdout  string
	writeStderr  string
	debugName    string
	retErr       error
}

func (f *fakeRemoteExecutor) Exec(ctx context.Context, req engine.ExecRequest, streams engine.TTYStreams) error {
	f.execCalled = true
	f.gotExecReq = req
	if err := ctx.Err(); err != nil {
		return err
	}
	if streams.Stdin != nil {
		b, _ := io.ReadAll(streams.Stdin)
		f.gotStdinText = string(b)
	}
	if streams.Stdout != nil && f.writeStdout != "" {
		_, _ = io.WriteString(streams.Stdout, f.writeStdout)
	}
	if streams.Stderr != nil && f.writeStderr != "" {
		_, _ = io.WriteString(streams.Stderr, f.writeStderr)
	}
	if streams.SizeQueue != nil {
		f.gotSize = streams.SizeQueue.Next()
	}
	return f.retErr
}

func (f *fakeRemoteExecutor) Debug(ctx context.Context, req engine.DebugRequest, streams engine.TTYStreams) (string, error) {
	f.debugCalled = true
	f.gotDebugReq = req
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if streams.Stdout != nil && f.writeStdout != "" {
		_, _ = io.WriteString(streams.Stdout, f.writeStdout)
	}
	if streams.Stderr != nil && f.writeStderr != "" {
		_, _ = io.WriteString(streams.Stderr, f.writeStderr)
	}
	return f.debugName, f.retErr
}

type staticSizeQueue struct {
	size engine.TTYSize
}

func (q staticSizeQueue) Next() *engine.TTYSize {
	cp := q.size
	return &cp
}

func TestRemoteExecCommandImplementsTeaExecAndWiresStreams(t *testing.T) {
	t.Parallel()

	var _ tea.ExecCommand = (*tui.RemoteExecCommand)(nil)

	t.Run("exec wires stdin/stdout/stderr and size queue", func(t *testing.T) {
		t.Parallel()
		execFake := &fakeRemoteExecutor{
			writeStdout: "uid=0(root)\n",
			writeStderr: "warn: tty\n",
		}
		req := engine.ExecRequest{
			ContextName: "staging",
			Namespace:   "prod",
			Pod:         "api-0",
			Container:   "app",
			Command:     []string{"/bin/sh"},
			TTY:         true,
		}
		cmd := tui.NewRemoteExecCommand(context.Background(), execFake, req)
		cmd.SetSizeQueue(staticSizeQueue{size: engine.TTYSize{Width: 120, Height: 40}})

		var outBuf, errBuf bytes.Buffer
		cmd.SetStdin(strings.NewReader("id\n"))
		cmd.SetStdout(&outBuf)
		cmd.SetStderr(&errBuf)

		if err := cmd.Run(); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if !execFake.execCalled || execFake.debugCalled {
			t.Fatalf("execCalled=%v debugCalled=%v, want true/false", execFake.execCalled, execFake.debugCalled)
		}
		if execFake.gotExecReq.Pod != "api-0" || execFake.gotExecReq.AttachOnly {
			t.Errorf("unexpected ExecRequest: %+v", execFake.gotExecReq)
		}
		if execFake.gotStdinText != "id\n" || outBuf.String() != "uid=0(root)\n" || errBuf.String() != "warn: tty\n" {
			t.Errorf("stream wiring mismatch: stdin=%q stdout=%q stderr=%q", execFake.gotStdinText, outBuf.String(), errBuf.String())
		}
		if execFake.gotSize == nil || execFake.gotSize.Width != 120 || execFake.gotSize.Height != 40 {
			t.Errorf("gotSize = %+v, want 120x40", execFake.gotSize)
		}
	})

	t.Run("attach sets AttachOnly true", func(t *testing.T) {
		t.Parallel()
		execFake := &fakeRemoteExecutor{}
		cmd := tui.NewRemoteExecCommand(context.Background(), execFake, engine.ExecRequest{
			Namespace:  "prod",
			Pod:        "api-0",
			Container:  "app",
			AttachOnly: true,
			TTY:        true,
		})
		if err := cmd.Run(); err != nil {
			t.Fatalf("Run() error = %v", err)
		}
		if !execFake.gotExecReq.AttachOnly {
			t.Errorf("expected AttachOnly=true on attach request")
		}
	})

	t.Run("debug invokes Debug and captures ephemeral container name", func(t *testing.T) {
		t.Parallel()
		execFake := &fakeRemoteExecutor{
			writeStdout: "debug attached\n",
			debugName:   "kais-debug-abc123",
		}
		cmd := tui.NewRemoteDebugCommand(context.Background(), execFake, engine.DebugRequest{
			ContextName:     "staging",
			Namespace:       "prod",
			Pod:             "distroless-0",
			TargetContainer: "app",
			Image:           "busybox:1.36",
			Profile:         "restricted",
		})
		var outBuf bytes.Buffer
		cmd.SetStdout(&outBuf)
		if err := cmd.Run(); err != nil {
			t.Fatalf("Debug Run() error = %v", err)
		}
		if !execFake.debugCalled || execFake.execCalled {
			t.Fatalf("debugCalled=%v execCalled=%v, want true/false", execFake.debugCalled, execFake.execCalled)
		}
		if cmd.EphemeralName() != "kais-debug-abc123" {
			t.Errorf("EphemeralName() = %q, want kais-debug-abc123", cmd.EphemeralName())
		}
		if outBuf.String() != "debug attached\n" {
			t.Errorf("stdout = %q, want debug attached", outBuf.String())
		}
	})

	t.Run("fail-closed on nil executor, empty pod, canceled ctx, and executor error", func(t *testing.T) {
		t.Parallel()
		if err := tui.NewRemoteExecCommand(context.Background(), nil, engine.ExecRequest{Pod: "p"}).Run(); err == nil {
			t.Errorf("expected error for nil executor")
		}
		if err := tui.NewRemoteExecCommand(context.Background(), &fakeRemoteExecutor{}, engine.ExecRequest{}).Run(); err == nil {
			t.Errorf("expected error for empty pod in exec")
		}
		if err := tui.NewRemoteDebugCommand(context.Background(), &fakeRemoteExecutor{}, engine.DebugRequest{}).Run(); err == nil {
			t.Errorf("expected error for empty pod in debug")
		}
		canceledCtx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := tui.NewRemoteExecCommand(canceledCtx, &fakeRemoteExecutor{}, engine.ExecRequest{Pod: "api-0"}).Run(); !errors.Is(err, context.Canceled) {
			t.Errorf("expected context.Canceled, got %v", err)
		}
		wantErr := errors.New("spdy upgrade failed")
		if err := tui.NewRemoteExecCommand(context.Background(), &fakeRemoteExecutor{retErr: wantErr}, engine.ExecRequest{Pod: "api-0"}).Run(); !errors.Is(err, wantErr) {
			t.Errorf("expected %v, got %v", wantErr, err)
		}
	})

	t.Run("tea.Exec cmd builders return valid Bubble Tea commands", func(t *testing.T) {
		t.Parallel()
		execCmd := tui.NewRemoteExecCmd(context.Background(), &fakeRemoteExecutor{}, engine.ExecRequest{Namespace: "prod", Pod: "api-0", Container: "app"})
		if execCmd == nil {
			t.Fatal("NewRemoteExecCmd returned nil tea.Cmd")
		}
		if msg := execCmd(); msg == nil {
			t.Errorf("NewRemoteExecCmd() returned nil tea.Msg")
		}
		debugCmd := tui.NewRemoteDebugCmd(context.Background(), &fakeRemoteExecutor{}, engine.DebugRequest{Namespace: "prod", Pod: "api-0", Image: "busybox:1.36"})
		if debugCmd == nil {
			t.Fatal("NewRemoteDebugCmd returned nil tea.Cmd")
		}
		if msg := debugCmd(); msg == nil {
			t.Errorf("NewRemoteDebugCmd() returned nil tea.Msg")
		}
	})

	t.Run("zero os/exec or pkg/remote imports in remote_exec.go", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(repoRoot(t), "internal", "tui", "remote_exec.go")
		fset := token.NewFileSet()
		fileAST, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse remote_exec.go: %v", err)
		}
		for _, spec := range fileAST.Imports {
			imp, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				t.Fatalf("unquote import: %v", err)
			}
			if imp == "os/exec" || strings.HasPrefix(imp, "github.com/cc4i/kais/kaiscore/pkg/remote") || strings.HasPrefix(imp, "k8s.io/") {
				t.Errorf("remote_exec.go must not import %q", imp)
			}
		}
	})
}
