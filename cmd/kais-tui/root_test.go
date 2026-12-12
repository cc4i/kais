package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type countingCloseReader struct {
	engine.ClusterReader
	listErr    error
	closeCalls atomic.Int32
}

func newFakeTUIReader() *countingCloseReader {
	docs := map[engine.GVR][]engine.ResourceDoc{
		engine.GVRPods: {
			{
				APIVersion: "v1",
				Kind:       "Pod",
				Ref:        engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "pay-0"},
				Raw:        map[string]any{"status": map[string]any{"phase": "Running"}},
			},
		},
		engine.GVRNodes: {
			{
				APIVersion: "v1",
				Kind:       "Node",
				Ref:        engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-1"},
				Raw:        map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.34.0"}}},
			},
		},
	}
	return &countingCloseReader{
		ClusterReader: &stubReader{docs: docs},
	}
}

func (r *countingCloseReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	return r.ClusterReader.List(ctx, gvr, opts)
}

func (r *countingCloseReader) Close() {
	r.closeCalls.Add(1)
}

type stubReader struct {
	docs map[engine.GVR][]engine.ResourceDoc
}

func (s *stubReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34}, nil
}

func (s *stubReader) ResolveGVR(_ context.Context, short string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimPrefix(short, ":")) {
	case "no", "node", "nodes":
		return engine.GVRNodes, nil
	case "po", "pod", "pods":
		return engine.GVRPods, nil
	case "ns", "namespace", "namespaces":
		return engine.GVRNamespaces, nil
	default:
		return engine.GVRPods, nil
	}
}

func (s *stubReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	if len(candidates) > 0 {
		return candidates[0], true, nil
	}
	return engine.GVR{}, false, nil
}

func (s *stubReader) Get(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	for _, d := range s.docs[gvr] {
		if d.Ref.Namespace == ns && d.Ref.Name == name {
			cp := d
			return &cp, nil
		}
	}
	return nil, errors.New("not found")
}

func (s *stubReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	var out []engine.ResourceDoc
	for _, d := range s.docs[gvr] {
		if opts.Namespace == "" || d.Ref.Namespace == "" || d.Ref.Namespace == opts.Namespace {
			out = append(out, d)
		}
	}
	return out, nil
}

func (s *stubReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}

func (s *stubReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (s *stubReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{Available: false}, nil
}

func (s *stubReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}

func (s *stubReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return &engine.PatchPreview{}, nil
}

func (s *stubReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return &engine.ResourceDoc{}, nil
}

func (s *stubReader) Close() {}

type countingContextManager struct {
	engine.ContextManager
	closeCalls atomic.Int32
}

func (m *countingContextManager) Close() {
	m.closeCalls.Add(1)
	m.ContextManager.Close()
}

func isolateTUIEnv(t *testing.T) {
	t.Helper()
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY", "")
	t.Setenv("DEVELOPERKNOWLEDGE_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("CUSTOM_TEST_GEMINI_KEY", "")
	t.Setenv("K9S_CONFIG_DIR", "")
	t.Setenv("KAIS_CONFIG_DIR", "")
	t.Setenv("KUBECONFIG", "")
}

func writeTestFile(t *testing.T, path, content string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
	return path
}

func execTUICmd(t *testing.T, cmd tea.Cmd) []tea.Msg {
	return execTUICmdOpt(t, cmd, false)
}

func execTUICmdForMsg(t *testing.T, prev tea.Msg, cmd tea.Cmd) []tea.Msg {
	t.Helper()
	allowBg := false
	if prev != nil {
		typeName := fmt.Sprintf("%T", prev)
		if strings.HasSuffix(typeName, "tier0DoneMsg") || strings.HasSuffix(typeName, "RemoteExecDoneMsg") {
			allowBg = true
		}
		if kp, ok := prev.(tea.KeyPressMsg); ok && kp.String() == "esc" {
			allowBg = true
		}
	}
	return execTUICmdOpt(t, cmd, allowBg)
}

func execTUICmdOpt(t *testing.T, cmd tea.Cmd, allowBgSkip bool) []tea.Msg {
	t.Helper()
	if cmd == nil {
		return nil
	}
	done := make(chan tea.Msg, 1)
	go func() {
		done <- cmd()
	}()
	timeout := 3 * time.Second
	if allowBgSkip {
		timeout = 120 * time.Millisecond
	}
	var msg tea.Msg
	select {
	case msg = <-done:
	case <-time.After(timeout):
		if allowBgSkip {
			return nil
		}
		t.Fatalf("tea.Cmd timed out")
	}
	if msg == nil {
		return nil
	}
	if batch, ok := msg.(tea.BatchMsg); ok {
		var out []tea.Msg
		for _, sub := range batch {
			out = append(out, execTUICmdOpt(t, sub, allowBgSkip)...)
		}
		return out
	}
	if allowBgSkip {
		typeName := fmt.Sprintf("%T", msg)
		if strings.HasSuffix(typeName, "liveTickMsg") || strings.HasSuffix(typeName, "watchNotifyMsg") {
			return nil
		}
	}
	return []tea.Msg{msg}
}

func driveModel(t *testing.T, m *tui.Model, w, h int, msgs ...tea.Msg) (*tui.Model, bool) {
	t.Helper()
	var quit bool
	queue := append([]tea.Msg{tea.WindowSizeMsg{Width: w, Height: h}}, execTUICmd(t, m.Init())...)
	queue = append(queue, msgs...)
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 128 {
			t.Fatalf("driveModel exceeded 128 steps")
		}
		cur := queue[0]
		queue = queue[1:]
		if _, isQuit := cur.(tea.QuitMsg); isQuit {
			quit = true
			continue
		}
		next, cmd := m.Update(cur)
		if next != nil {
			m = next.(*tui.Model)
		}
		queue = append(queue, execTUICmdForMsg(t, cur, cmd)...)
	}
	return m, quit
}

func TestTUIRootFlagsNamespaceAndUnconfiguredS2(t *testing.T) {
	isolateTUIEnv(t)

	for _, nsFlag := range []string{"all", "-"} {
		t.Run("ns_"+nsFlag, func(t *testing.T) {
			tmp := t.TempDir()
			cfgDir := filepath.Join(tmp, "cfg")
			if err := os.MkdirAll(cfgDir, 0o700); err != nil {
				t.Fatal(err)
			}

			rd := newFakeTUIReader()
			mgr := &countingContextManager{
				ContextManager: k8s.NewStaticContextManager(
					"dev-gke",
					k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd},
				),
			}

			var captured *tui.Model
			cmd := newRootCmd(tuiDeps{
				stdout:     io.Discard,
				stderr:     io.Discard,
				auditPath:  filepath.Join(tmp, "audit.jsonl"),
				sessionDir: filepath.Join(tmp, "sessions"),
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					return mgr, nil
				},
				runProgram: func(model tea.Model) error {
					captured = model.(*tui.Model)
					captured, _ = driveModel(t, captured, 120, 36)
					return nil
				},
			})
			cmd.SetArgs([]string{"--config", cfgDir, "--readonly", "-n", nsFlag, "--view", ":po"})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute failed: %v", err)
			}
			if mgr.closeCalls.Load() != 1 {
				t.Fatalf("ContextManager.Close() calls = %d, want 1", mgr.closeCalls.Load())
			}
			if captured == nil || captured.ActiveView() == nil {
				t.Fatalf("expected non-nil TUI Model and ActiveView")
			}
			plain := tui.SanitizeMultiline(captured.View().Content)
			for _, want := range []string{"Context: dev-gke", "K8s Rev: v1.34.0", "Pods (all)", "Policy: Observe (RO)", "Kopilot: unconfigured", "pay-0"} {
				if !strings.Contains(plain, want) {
					t.Errorf("view missing %q:\n%s", want, plain)
				}
			}
		})
	}
}

func TestTUIRootWiresK9sSkinsDir(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()
	k9sDir := filepath.Join(tmp, "k9s")
	writeTestFile(t, filepath.Join(k9sDir, "skins", "default.yaml"), `k9s:
  frame:
    title:
      fgColor: "#ff00aa"
`)
	cfgDir := filepath.Join(tmp, "cfg")
	writeTestFile(t, filepath.Join(cfgDir, "kais.yaml"), `apiVersion: kais.io/v1alpha1
k9sFallback:
  enabled: true
  configDir: `+k9sDir+"\n")

	rd := newFakeTUIReader()
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager(
			"dev-gke",
			k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd},
		),
	}

	var renderedRaw string
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			m, _ := driveModel(t, model.(*tui.Model), 120, 36)
			renderedRaw = m.View().Content
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(renderedRaw, "255;0;170") {
		t.Fatalf("expected custom #ff00aa skin color (255;0;170 SGR) in rendered output, got:\n%q", renderedRaw)
	}
}

func TestTUIRootDegradesGracefullyOnMissingAPIKey(t *testing.T) {
	cases := []struct {
		name      string
		yaml      string
		wantToken string
	}{
		{
			name: "custom apiKeyEnv",
			yaml: `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: cloud
  profiles:
    cloud:
      provider: gemini
      model: gemini-3.8-flash
      apiKeyEnv: CUSTOM_TEST_GEMINI_KEY
`,
			wantToken: "CUSTOM_TEST_GEMINI_KEY",
		},
		{ //nolint:gosec // synthetic test config asserting default APIKeyEnv resolution
			name: "provider default GEMINI_API_KEY",
			yaml: `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: cloud
  profiles:
    cloud:
      provider: gemini
      model: gemini-3.8-flash
`,
			wantToken: "GEMINI_API_KEY",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			isolateTUIEnv(t)
			tmp := t.TempDir()
			cfgDir := filepath.Join(tmp, "cfg")
			writeTestFile(t, filepath.Join(cfgDir, "kais.yaml"), tc.yaml)

			rd := newFakeTUIReader()
			mgr := &countingContextManager{
				ContextManager: k8s.NewStaticContextManager(
					"dev-gke",
					k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd},
				),
			}

			var captured *tui.Model
			cmd := newRootCmd(tuiDeps{
				stdout:     io.Discard,
				stderr:     io.Discard,
				auditPath:  filepath.Join(tmp, "audit.jsonl"),
				sessionDir: filepath.Join(tmp, "sessions"),
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					return mgr, nil
				},
				runProgram: func(model tea.Model) error {
					captured, _ = driveModel(t, model.(*tui.Model), 100, 24)
					return nil
				},
			})
			cmd.SetArgs([]string{"--config", cfgDir})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("missing API key must degrade to Tier-0 rather than exiting non-zero, got: %v", err)
			}
			if captured == nil || captured.ActiveView() == nil {
				t.Fatalf("expected Tier-0 :po load despite missing API key")
			}
			plain := tui.SanitizeMultiline(captured.View().Content)
			for _, want := range []string{"Kopilot: key missing", "cloud", tc.wantToken, "pay-0"} {
				if !strings.Contains(plain, want) {
					t.Errorf("degraded view missing %q after :po completion:\n%s", want, plain)
				}
			}
		})
	}
}

func TestTUIRootUnsetCurrentContextOverridesViewToCtx(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	rd := newFakeTUIReader()
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager(
			"",
			k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd},
			k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: rd},
		),
	}

	var captured *tui.Model
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			captured, _ = driveModel(t, model.(*tui.Model), 120, 36)
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir, "--view", ":no"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if captured == nil || captured.ActiveView() == nil {
		t.Fatalf("expected active view")
	}
	if tui.ClassifyDynamicTable(captured.ActiveView()) != tui.TableSubModeContextList {
		t.Fatalf("expected TableSubModeContextList on unset current-context, got %v (%+v)",
			tui.ClassifyDynamicTable(captured.ActiveView()), captured.ActiveView())
	}
	plain := tui.SanitizeMultiline(captured.View().Content)
	for _, want := range []string{"dev-gke", "prod-gke"} {
		if !strings.Contains(plain, want) {
			t.Errorf("context table view missing %q:\n%s", want, plain)
		}
	}
}

func TestTUIRootNoLocalContextsFallbackRules(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Run("falls back to readerFactory when no --kubeconfig and no --context", func(t *testing.T) {
		rd := newFakeTUIReader()
		var captured *tui.Model
		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     io.Discard,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: filepath.Join(tmp, "sessions"),
			contextManagerFactory: func(string, string) (engine.ContextManager, error) {
				return nil, k8s.ErrNoLocalContexts
			},
			readerFactory: func(string, string) (engine.ClusterReader, string, error) {
				return rd, "in-cluster", nil
			},
			runProgram: func(model tea.Model) error {
				captured, _ = driveModel(t, model.(*tui.Model), 120, 36)
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgDir})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("in-cluster fallback failed: %v", err)
		}
		if rd.closeCalls.Load() != 1 {
			t.Fatalf("reader.Close() calls = %d, want 1", rd.closeCalls.Load())
		}
		if captured == nil || !strings.Contains(tui.SanitizeMultiline(captured.View().Content), "Context: in-cluster") || !strings.Contains(tui.SanitizeMultiline(captured.View().Content), "K8s Rev: v1.34.0") {
			t.Fatalf("expected Context: in-cluster and K8s Rev: v1.34.0 in view")
		}
	})

	for _, args := range [][]string{
		{"--config", cfgDir, "--kubeconfig", filepath.Join(tmp, "explicit.yaml")},
		{"--config", cfgDir, "--context", "prod-gke"},
	} {
		t.Run("no fallback with "+args[2], func(t *testing.T) {
			var readerCalled, programCalled bool
			cmd := newRootCmd(tuiDeps{
				stdout: io.Discard,
				stderr: io.Discard,
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					return nil, k8s.ErrNoLocalContexts
				},
				readerFactory: func(string, string) (engine.ClusterReader, string, error) {
					readerCalled = true
					return newFakeTUIReader(), "in-cluster", nil
				},
				runProgram: func(tea.Model) error {
					programCalled = true
					return nil
				},
			})
			cmd.SetArgs(args)
			err := cmd.Execute()
			if !errors.Is(err, k8s.ErrNoLocalContexts) {
				t.Fatalf("expected ErrNoLocalContexts, got %v", err)
			}
			if readerCalled || programCalled {
				t.Fatalf("readerCalled=%v programCalled=%v; expected both false", readerCalled, programCalled)
			}
		})
	}

	t.Run("readerFactory error fails before runProgram", func(t *testing.T) {
		var programCalled bool
		cmd := newRootCmd(tuiDeps{
			stdout: io.Discard,
			stderr: io.Discard,
			contextManagerFactory: func(string, string) (engine.ContextManager, error) {
				return nil, k8s.ErrNoLocalContexts
			},
			readerFactory: func(string, string) (engine.ClusterReader, string, error) {
				return nil, "", errors.New("in-cluster token missing")
			},
			runProgram: func(tea.Model) error {
				programCalled = true
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgDir})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "in-cluster token missing") {
			t.Fatalf("expected readerFactory error, got %v", err)
		}
		if programCalled {
			t.Fatalf("runProgram must not execute when readerFactory fails")
		}
	})
}

func TestTUIRootInitialRPCErrorEntersTUICleanly(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	rd := newFakeTUIReader()
	rd.listErr = errors.New("RBAC 403 forbidden")
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager(
			"dev-gke",
			k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd},
		),
	}

	var captured *tui.Model
	var quitAfterQ bool
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			captured, _ = driveModel(t, model.(*tui.Model), 120, 36)
			_, quitAfterQ = driveModel(t, captured, 120, 36, tea.KeyPressMsg{Code: 'q', Text: "q"})
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir, "--view", ":po"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("initial RPC error must still enter TUI cleanly, got: %v", err)
	}
	if captured == nil || captured.ActiveView() != nil {
		t.Fatalf("expected empty canvas ActiveView == nil on initial RPC error, got %+v", captured.ActiveView())
	}
	if !strings.Contains(captured.StatusMessage(), "RBAC 403 forbidden") {
		t.Fatalf("StatusMessage = %q; want RBAC 403 forbidden", captured.StatusMessage())
	}
	if !quitAfterQ || mgr.closeCalls.Load() != 1 {
		t.Fatalf("quitAfterQ=%v closeCalls=%d; want true and 1", quitAfterQ, mgr.closeCalls.Load())
	}
}

func TestTUIRootFailFastAndCleanupOnExits(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()

	validKube := writeTestFile(t, filepath.Join(tmp, "kubeconfig"), `apiVersion: v1
kind: Config
clusters:
- name: dev
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: dev-gke
  context:
    cluster: dev
    user: dev-user
current-context: dev-gke
users:
- name: dev-user
  user:
    token: dummy-token
`)
	emptyCfgDir := filepath.Join(tmp, "empty-cfg")
	if err := os.MkdirAll(emptyCfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	invalidSchemaDir := filepath.Join(tmp, "bad-schema")
	writeTestFile(t, filepath.Join(invalidSchemaDir, "kais.yaml"), "apiVersion: invalid/v0\n")

	publicCloudDir := filepath.Join(tmp, "public-cloud")
	writeTestFile(t, filepath.Join(publicCloudDir, "kais.yaml"), `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: cloud
  profiles:
    cloud:
      provider: gemini
      model: gemini-3.8-flash
`)

	badProviderDir := filepath.Join(tmp, "bad-provider")
	writeTestFile(t, filepath.Join(badProviderDir, "kais.yaml"), `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: bad
  profiles:
    bad:
      provider: gemini-decision
      model: gemini-decision-1
`)

	failCases := []struct {
		name           string
		args           []string
		wantCloseCalls int32
	}{
		{
			name: "invalid schema",
			args: []string{"--config", invalidSchemaDir},
		},
		{
			name: "airgapped violation",
			args: []string{"--config", publicCloudDir, "--airgapped"},
		},
		{
			name: "unknown context",
			args: []string{"--config", emptyCfgDir, "--kubeconfig", validKube, "--context", "nonexistent"},
		},
		{
			name: "unreadable explicit kubeconfig",
			args: []string{"--config", emptyCfgDir, "--kubeconfig", filepath.Join(tmp, "missing-kubeconfig.yaml")},
		},
		{
			name:           "unsupported S2 provider closes ContextManager",
			args:           []string{"--config", badProviderDir},
			wantCloseCalls: 1,
		},
	}

	for _, tc := range failCases {
		t.Run(tc.name, func(t *testing.T) {
			var programCalled bool
			mgr := &countingContextManager{
				ContextManager: k8s.NewStaticContextManager(
					"dev-gke",
					k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: newFakeTUIReader()},
				),
			}
			ctxFactory := func(kubePath, ctxName string) (engine.ContextManager, error) {
				if kubePath != "" {
					return k8s.NewKubeContextManager(kubePath, ctxName)
				}
				return mgr, nil
			}
			cmd := newRootCmd(tuiDeps{
				stdout:                io.Discard,
				stderr:                io.Discard,
				auditPath:             filepath.Join(tmp, "audit.jsonl"),
				sessionDir:            filepath.Join(tmp, "sessions"),
				contextManagerFactory: ctxFactory,
				runProgram: func(tea.Model) error {
					programCalled = true
					return nil
				},
			})
			cmd.SetArgs(tc.args)
			if err := cmd.Execute(); err == nil {
				t.Fatalf("expected non-zero error for %s", tc.name)
			}
			if programCalled {
				t.Fatalf("runProgram must not run on fail-fast error for %s", tc.name)
			}
			if tc.wantCloseCalls > 0 && mgr.closeCalls.Load() != tc.wantCloseCalls {
				t.Fatalf("closeCalls = %d, want %d", mgr.closeCalls.Load(), tc.wantCloseCalls)
			}
		})
	}

	for _, exitKey := range []struct {
		name string
		key  tea.KeyPressMsg
	}{
		{name: "idle Ctrl-C closes ContextManager", key: tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}},
		{name: "Canvas q closes ContextManager", key: tea.KeyPressMsg{Code: 'q', Text: "q"}},
	} {
		t.Run(exitKey.name, func(t *testing.T) {
			mgr := &countingContextManager{
				ContextManager: k8s.NewStaticContextManager(
					"dev-gke",
					k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: newFakeTUIReader()},
				),
			}
			var gotQuit bool
			cmd := newRootCmd(tuiDeps{
				stdout:     io.Discard,
				stderr:     io.Discard,
				auditPath:  filepath.Join(tmp, "audit.jsonl"),
				sessionDir: filepath.Join(tmp, "sessions"),
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					return mgr, nil
				},
				runProgram: func(model tea.Model) error {
					_, gotQuit = driveModel(t, model.(*tui.Model), 120, 36, exitKey.key)
					return nil
				},
			})
			cmd.SetArgs([]string{"--config", emptyCfgDir})
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute failed: %v", err)
			}
			if !gotQuit || mgr.closeCalls.Load() != 1 {
				t.Fatalf("gotQuit=%v closeCalls=%d; want true and 1", gotQuit, mgr.closeCalls.Load())
			}
		})
	}

	t.Run("runProgram error closes ContextManager", func(t *testing.T) {
		mgr := &countingContextManager{
			ContextManager: k8s.NewStaticContextManager(
				"dev-gke",
				k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: newFakeTUIReader()},
			),
		}
		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     io.Discard,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: filepath.Join(tmp, "sessions"),
			contextManagerFactory: func(_ string, ctxOverride string) (engine.ContextManager, error) {
				if ctxOverride != "" {
					if _, err := mgr.SwitchContext(ctxOverride); err != nil {
						return nil, err
					}
				}
				return mgr, nil
			},
			runProgram: func(tea.Model) error {
				return errors.New("terminal broken")
			},
		})
		cmd.SetArgs([]string{"--config", emptyCfgDir})
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "terminal broken") {
			t.Fatalf("expected runProgram error, got %v", err)
		}
		if mgr.closeCalls.Load() != 1 {
			t.Fatalf("closeCalls = %d, want 1", mgr.closeCalls.Load())
		}
	})
}

func TestTUIRootConfiguredS1S2AndDefaultKeyEnvMessages(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()

	cfgS1S2 := filepath.Join(tmp, "s1s2")
	writeTestFile(t, filepath.Join(cfgS1S2, "kais.yaml"), `apiVersion: kais.io/v1alpha1
ai:
  system1Profile: s1
  system2Profile: local
  profiles:
    s1:
      provider: gemini-decision
      model: gemini-decision-1
      baseURL: http://127.0.0.1:1
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: http://127.0.0.1:11434/v1
`)
	rd := newFakeTUIReader()
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager(
			"dev-gke",
			k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd},
		),
	}
	var captured *tui.Model
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(_ string, override string) (engine.ContextManager, error) {
			if override != "" {
				_, _ = mgr.SwitchContext(override)
			}
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			captured, _ = driveModel(t, model.(*tui.Model), 120, 36)
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgS1S2, "--context", "dev-gke", "--view", ":no"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("configured S1+S2 startup failed: %v", err)
	}
	plain := tui.SanitizeMultiline(captured.View().Content)
	for _, want := range []string{"Router: gemini-decision-1", "Kopilot: gemma-4-26b-a4b-it", "K8s Rev: v1.34.0", "node-1"} {
		if !strings.Contains(plain, want) {
			t.Errorf("configured S1+S2 view missing %q:\n%s", want, plain)
		}
	}

	for _, tc := range []struct {
		provider string
		baseURL  string
		wantEnv  string
	}{
		{provider: "anthropic", baseURL: "https://api.anthropic.com", wantEnv: "ANTHROPIC_API_KEY"},
		{provider: "openai-compat", baseURL: "https://api.example.com/v1", wantEnv: "OPENAI_API_KEY"},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			dir := filepath.Join(tmp, tc.provider)
			writeTestFile(t, filepath.Join(dir, "kais.yaml"), `apiVersion: kais.io/v1alpha1
ai:
  defaultProfile: p
  profiles:
    p:
      provider: `+tc.provider+`
      model: claude-opus-5-5
      baseURL: `+tc.baseURL+"\n")
			rd2 := newFakeTUIReader()
			mgr2 := &countingContextManager{
				ContextManager: k8s.NewStaticContextManager(
					"dev-gke",
					k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd2},
				),
			}
			var viewText string
			c := newRootCmd(tuiDeps{
				stdout:     io.Discard,
				stderr:     io.Discard,
				auditPath:  filepath.Join(tmp, "audit.jsonl"),
				sessionDir: filepath.Join(tmp, "sessions"),
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					return mgr2, nil
				},
				runProgram: func(model tea.Model) error {
					m, _ := driveModel(t, model.(*tui.Model), 100, 24)
					viewText = tui.SanitizeMultiline(m.View().Content)
					return nil
				},
			})
			c.SetArgs([]string{"--config", dir})
			if err := c.Execute(); err != nil {
				t.Fatalf("Execute failed: %v", err)
			}
			if !strings.Contains(viewText, tc.wantEnv) {
				t.Fatalf("missing %s in view:\n%s", tc.wantEnv, viewText)
			}
		})
	}
}

func TestTUIRootWiresAsyncEnrichmentAndKopilotBranding(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()
	cfgDisabled := filepath.Join(tmp, "disabled")
	writeTestFile(t, filepath.Join(cfgDisabled, "kais.yaml"), `apiVersion: kais.io/v1alpha1
ai:
  asyncEnrichment: false
`)
	rd := newFakeTUIReader()
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd}),
	}
	var mOut *tui.Model
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			mOut, _ = driveModel(t, model.(*tui.Model), 120, 36)
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDisabled})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if mOut.AsyncEnrichmentEnabled() {
		t.Fatalf("expected AsyncEnrichmentEnabled=false when kais.yaml sets asyncEnrichment: false")
	}
	plain := tui.SanitizeMultiline(mOut.View().Content)
	for _, want := range []string{"▄▀", "v0.2.0-dev", "by CC", "Kopilot"} {
		if !strings.Contains(plain, want) {
			t.Fatalf("missing %q in root view:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "⎈ KAIS") || strings.Contains(strings.ToLower(plain), "copilot") {
		t.Fatalf("unexpected ⎈ KAIS pill or copilot string in root view:\n%s", plain)
	}

	var verBuf strings.Builder
	verCmd := newRootCmd(tuiDeps{stdout: &verBuf, stderr: io.Discard})
	verCmd.SetArgs([]string{"--version"})
	if err := verCmd.Execute(); err != nil {
		t.Fatalf("--version Execute failed: %v", err)
	}
	if !strings.Contains(verBuf.String(), "v0.2.0-dev") {
		t.Fatalf("expected --version output to contain v0.2.0-dev, got %q", verBuf.String())
	}
}

func TestTUIRootWiresCustomScrubberIntoPolicyGate(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()

	cfgDir := filepath.Join(tmp, "cfg")
	writeTestFile(t, filepath.Join(cfgDir, "kais.yaml"), `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: propose
redaction:
  customPatterns:
    - "TUI_SECRET_[0-9]{6}"
`)
	auditPath := filepath.Join(tmp, "audit.jsonl")
	store := policy.NewAuditStore(auditPath)
	_ = store.Append(policy.AuditRecord{
		ID: "aud-tui-sec", Context: "dev-gke", Action: "patch", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"},
		PreApplyYAML: "spec:\n  note: TUI_SECRET_123456\n",
	})

	rd := newFakeTUIReader()
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd}),
	}
	var mOut *tui.Model
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  auditPath,
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			mOut, _ = driveModel(t, model.(*tui.Model), 240, 36)
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir, "--view", ":audit"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	plain := tui.SanitizeMultiline(mOut.View().Content)
	if !strings.Contains(plain, "aud-tui-sec") || !strings.Contains(plain, "secret-in-snapshot") {
		t.Fatalf("expected TUI :audit to flag custom-pattern secret as secret-in-snapshot:\n%s", plain)
	}
	if strings.Contains(plain, "Undo aud-tui-sec") {
		t.Fatalf("expected custom-pattern secret record not to expose Undo chip:\n%s", plain)
	}
}

// TestHelperTUIMCPStdioServer runs as a hermetic local stdio MCP server subprocess when
// GO_WANT_TUI_MCP_HELPER=1 is passed via envFrom. Calls os.Exit(0) in helper mode so
// Go's test runner never pollutes JSON-RPC stdout.
func TestHelperTUIMCPStdioServer(_ *testing.T) {
	if os.Getenv("GO_WANT_TUI_MCP_HELPER") != "1" {
		return
	}
	go func() {
		time.Sleep(20 * time.Second)
		os.Exit(0)
	}()

	var pidFile string
	for i := 0; i < len(os.Args); i++ {
		if os.Args[i] == "--pid-file" && i+1 < len(os.Args) {
			pidFile = os.Args[i+1]
		}
	}
	if pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(fmt.Sprintf("%d\n", os.Getpid())), 0o600) //nolint:gosec // test helper writes pid file from explicit test arg
	}

	writeJSON := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = os.Stdout.Write(append(b, '\n'))
	}
	scanner := bufio.NewScanner(os.Stdin)
	for scanner.Scan() {
		var msg struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(scanner.Bytes(), &msg) != nil {
			continue
		}
		switch msg.Method {
		case "initialize":
			writeJSON(map[string]any{
				"jsonrpc": "2.0", "id": msg.ID,
				"result": map[string]any{"protocolVersion": "2025-03-26"},
			})
		case "tools/list":
			writeJSON(map[string]any{
				"jsonrpc": "2.0", "id": msg.ID,
				"result": map[string]any{
					"tools": []any{map[string]any{"name": "query_range", "description": "PromQL query"}},
				},
			})
		}
	}
	os.Exit(0)
}

func TestTUIClosesStdioMCPSubprocessOnExit(t *testing.T) {
	isolateTUIEnv(t)
	t.Setenv("GO_WANT_TUI_MCP_HELPER", "1")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "tui-mcp.pid")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil { //nolint:gosec // test cleans up helper pid file
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "tui-chat-1",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "TUI Kopilot answer"},
			}},
		})
	}))
	defer llmSrv.Close()

	cfgDir := filepath.Join(tmp, "cfg")
	writeTestFile(t, filepath.Join(cfgDir, "kais.yaml"), fmt.Sprintf(`apiVersion: kais.io/v1alpha1
ai:
  asyncEnrichment: false
  system2Profile: local
  profiles:
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: %s
mcp:
  developerKnowledge:
    enabled: false
  servers:
    - name: prom-stdio
      preset: prometheus
      transport: stdio
      command: %q
      args: ["-test.run=^TestHelperTUIMCPStdioServer$", "--", "--pid-file", %q]
      envFrom: ["GO_WANT_TUI_MCP_HELPER"]
`, llmSrv.URL, exe, pidFile))

	rd := newFakeTUIReader()
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd}),
	}
	deps := tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			msgs := []tea.Msg{
				tea.KeyPressMsg{Code: 'i', Text: "i"},
				tea.KeyPressMsg{Code: 'h', Text: "h"},
				tea.KeyPressMsg{Code: 'i', Text: "i"},
				tea.KeyPressMsg{Code: tea.KeyEnter},
			}
			_, _ = driveModel(t, model.(*tui.Model), 120, 36, msgs...)
			return nil
		},
	}

	if err := runMain(context.Background(), deps, []string{"--config", cfgDir}); err != nil {
		t.Fatalf("runMain failed: %v", err)
	}
	if mgr.closeCalls.Load() != 1 {
		t.Fatalf("expected cluster manager Close called once, got %d", mgr.closeCalls.Load())
	}

	rawPID, err := os.ReadFile(pidFile) //nolint:gosec // test reads temp helper pid file
	if err != nil {
		t.Fatalf("expected AI turn inside TUI runProgram to lazily spawn stdio MCP helper (%s): %v", pidFile, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid helper pid %q: %v", string(rawPID), err)
	}

	deadline := time.Now().Add(2 * time.Second)
	alive := true
	for time.Now().Before(deadline) {
		proc, fErr := os.FindProcess(pid)
		if fErr != nil {
			alive = false
			break
		}
		if sigErr := proc.Signal(syscall.Signal(0)); sigErr != nil {
			alive = false
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if alive {
		t.Fatalf("stdio MCP subprocess pid=%d was NOT reaped on TUI exit (defer cleanup fix failed)", pid)
	}
}

func TestTUIStartupNoticeSurfacesExplicitMCPWarnings(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()

	cfgDir := filepath.Join(tmp, "cfg")
	writeTestFile(t, filepath.Join(cfgDir, "kais.yaml"), `apiVersion: kais.io/v1alpha1
ai:
  asyncEnrichment: false
  system2Profile: local
  profiles:
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: http://127.0.0.1:11434/v1
mcp:
  developerKnowledge:
    enabled: true
    apiKeyEnv: TEST_UNSET_DK_TUI_KEY
  servers:
    - name: pd-missing
      preset: pagerduty
      url: http://127.0.0.1:19993/mcp
      apiKeyEnv: TEST_UNSET_PD_TUI_KEY
`)

	rd := newFakeTUIReader()
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd}),
	}
	var plain string
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			m, _ := driveModel(t, model.(*tui.Model), 180, 36)
			plain = tui.SanitizeMultiline(m.View().Content)
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(plain, "pd-missing") {
		t.Fatalf("expected TUI StartupNotice to surface explicit MCP warning for pd-missing:\n%s", plain)
	}
	if strings.Contains(plain, "! ; ") {
		t.Fatalf("StartupNotice must not contain a leading separator when initially empty:\n%s", plain)
	}
	if strings.Contains(plain, "TEST_UNSET_DK_TUI_KEY") {
		t.Fatalf("default unconfigured DeveloperKnowledge must not emit startup warning:\n%s", plain)
	}
}

func pumpTUI(t *testing.T, m *tui.Model, msgs ...tea.Msg) *tui.Model {
	t.Helper()
	queue := append([]tea.Msg(nil), msgs...)
	for steps := 0; len(queue) > 0; steps++ {
		if steps > 256 {
			t.Fatalf("pumpTUI exceeded 256 steps")
		}
		cur := queue[0]
		queue = queue[1:]
		if _, isQuit := cur.(tea.QuitMsg); isQuit {
			continue
		}
		next, cmd := m.Update(cur)
		if next != nil {
			m = next.(*tui.Model)
		}
		queue = append(queue, execTUICmdForMsg(t, cur, cmd)...)
	}
	return m
}

func TestModelManagerDegradedKopilotLabelsAndRecoveryToLocalProfile(t *testing.T) {
	isolateTUIEnv(t)
	t.Setenv("TEST_MISSING_CLOUD_KEY", "")
	t.Setenv("GO_WANT_TUI_MCP_HELPER", "1")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	tmp := t.TempDir()
	pidFile := filepath.Join(tmp, "degraded-recover-mcp.pid")
	t.Cleanup(func() {
		if raw, err := os.ReadFile(pidFile); err == nil { //nolint:gosec // test cleans up helper pid file
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil && pid > 0 {
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}
	})

	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "recovered-chat-1",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "Recovered local Kopilot reply"},
			}},
		})
	}))
	defer llmSrv.Close()

	cfgDir := filepath.Join(tmp, "cfg")
	writeTestFile(t, filepath.Join(cfgDir, "kais.yaml"), fmt.Sprintf(`apiVersion: kais.io/v1alpha1
ai:
  asyncEnrichment: false
  system2Profile: cloud
  profiles:
    cloud:
      provider: gemini
      model: gemini-3.8-flash
      apiKeyEnv: TEST_MISSING_CLOUD_KEY
    local:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: %s
mcp:
  developerKnowledge:
    enabled: false
  servers:
    - name: prom-stdio
      preset: prometheus
      transport: stdio
      command: %q
      args: ["-test.run=^TestHelperTUIMCPStdioServer$", "--", "--pid-file", %q]
      envFrom: ["GO_WANT_TUI_MCP_HELPER"]
`, llmSrv.URL, exe, pidFile))

	rd := newFakeTUIReader()
	mgr := &countingContextManager{
		ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd}),
	}
	var degradedPlain, recoveredPlain, chatPlain string
	deps := tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			m := model.(*tui.Model)
			m, _ = driveModel(t, m, 120, 36)
			degradedPlain = tui.SanitizeMultiline(m.View().Content)

			// Recover dynamically via :model kopilot local (and ensure stdio MCP launches on AI turn).
			m = pumpTUI(t, m, tea.KeyPressMsg{Code: ':', Text: ":"})
			for _, r := range "model kopilot local" {
				m = pumpTUI(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			m = pumpTUI(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
			recoveredPlain = tui.SanitizeMultiline(m.View().Content)

			m = pumpTUI(t, m, tea.KeyPressMsg{Code: 'i', Text: "i"})
			for _, r := range "hi" {
				m = pumpTUI(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
			}
			m = pumpTUI(t, m, tea.KeyPressMsg{Code: tea.KeyEnter})
			chatPlain = tui.SanitizeMultiline(m.View().Content)
			return nil
		},
	}

	if err := runMain(context.Background(), deps, []string{"--config", cfgDir}); err != nil {
		t.Fatalf("runMain degraded->recovered failed: %v", err)
	}
	for _, want := range []string{"Kopilot: key missing", "○ Tier-0 Only", "TEST_MISSING_CLOUD_KEY"} {
		if !strings.Contains(degradedPlain, want) {
			t.Errorf("degraded startup view missing %q:\n%s", want, degradedPlain)
		}
	}
	for _, want := range []string{"Kopilot: gemma-4-26b-a4b-it", "● Ready"} {
		if !strings.Contains(recoveredPlain, want) {
			t.Errorf("recovered view missing %q:\n%s", want, recoveredPlain)
		}
	}
	if strings.Contains(recoveredPlain, "TEST_MISSING_CLOUD_KEY") {
		t.Errorf("recovered view should clear missing-key startupNotice:\n%s", recoveredPlain)
	}
	if !strings.Contains(chatPlain, "Recovered local Kopilot reply") {
		t.Errorf("expected AI turn response from recovered runtime:\n%s", chatPlain)
	}

	rawPID, err := os.ReadFile(pidFile) //nolint:gosec // test reads temp helper pid file
	if err != nil {
		t.Fatalf("recovered AI turn failed to spawn stdio MCP helper (%s): %v", pidFile, err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(rawPID)))
	if err != nil || pid <= 0 {
		t.Fatalf("invalid helper pid %q: %v", string(rawPID), err)
	}

	deadline := time.Now().Add(2 * time.Second)
	alive := true
	for time.Now().Before(deadline) {
		proc, fErr := os.FindProcess(pid)
		if fErr != nil {
			alive = false
			break
		}
		if sigErr := proc.Signal(syscall.Signal(0)); sigErr != nil {
			alive = false
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if alive {
		t.Fatalf("recovered stdio MCP subprocess pid=%d leaked after degraded startup cleanup", pid)
	}
}

func TestTUIRootMouseFlagAndUIMouseConfigPrecedence(t *testing.T) {
	isolateTUIEnv(t)

	cases := []struct {
		name     string
		yaml     string
		args     []string
		wantMode tea.MouseMode
	}{
		{
			name:     "default on when ui.mouse omitted and no flag",
			yaml:     "apiVersion: kais.io/v1alpha1\n",
			wantMode: tea.MouseModeCellMotion,
		},
		{
			name:     "ui.mouse false disables CellMotion",
			yaml:     "apiVersion: kais.io/v1alpha1\nui:\n  mouse: false\n",
			wantMode: tea.MouseModeNone,
		},
		{
			name:     "ui.mouse true enables CellMotion",
			yaml:     "apiVersion: kais.io/v1alpha1\nui:\n  mouse: true\n",
			wantMode: tea.MouseModeCellMotion,
		},
		{
			name:     "explicit --mouse=false overrides ui.mouse true",
			yaml:     "apiVersion: kais.io/v1alpha1\nui:\n  mouse: true\n",
			args:     []string{"--mouse=false"},
			wantMode: tea.MouseModeNone,
		},
		{
			name:     "explicit --mouse overrides ui.mouse false",
			yaml:     "apiVersion: kais.io/v1alpha1\nui:\n  mouse: false\n",
			args:     []string{"--mouse"},
			wantMode: tea.MouseModeCellMotion,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmp := t.TempDir()
			cfgDir := filepath.Join(tmp, "cfg")
			writeTestFile(t, filepath.Join(cfgDir, "kais.yaml"), tc.yaml)
			rd := newFakeTUIReader()
			mgr := &countingContextManager{
				ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd}),
			}

			var gotView tea.View
			cmd := newRootCmd(tuiDeps{
				stdout:     io.Discard,
				stderr:     io.Discard,
				auditPath:  filepath.Join(tmp, "audit.jsonl"),
				sessionDir: filepath.Join(tmp, "sessions"),
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					return mgr, nil
				},
				runProgram: func(model tea.Model) error {
					m, _ := driveModel(t, model.(*tui.Model), 100, 24)
					gotView = m.View()
					return nil
				},
			})
			fullArgs := append([]string{"--config", cfgDir}, tc.args...)
			cmd.SetArgs(fullArgs)
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute failed: %v", err)
			}
			if gotView.MouseMode != tc.wantMode || gotView.ReportFocus != (tc.wantMode != tea.MouseModeNone) {
				t.Errorf("MouseMode=%v ReportFocus=%v, want %v/%v", gotView.MouseMode, gotView.ReportFocus, tc.wantMode, tc.wantMode != tea.MouseModeNone)
			}
		})
	}
}

func TestTUIRootVersionFlagAndOverlayPropagation(t *testing.T) {
	isolateTUIEnv(t)

	origVersion := version
	t.Cleanup(func() { version = origVersion })
	version = "v0.2.0"

	t.Run("version flag prints exact version with zero cluster or TUI startup", func(t *testing.T) {
		var stdout, stderr bytes.Buffer
		cmd := newRootCmd(tuiDeps{
			stdout: &stdout,
			stderr: &stderr,
			contextManagerFactory: func(string, string) (engine.ContextManager, error) {
				t.Fatal("contextManagerFactory must not run on --version")
				return nil, nil
			},
			readerFactory: func(string, string) (engine.ClusterReader, string, error) {
				t.Fatal("readerFactory must not run on --version")
				return nil, "", nil
			},
			runProgram: func(tea.Model) error {
				t.Fatal("runProgram must not run on --version")
				return nil
			},
		})
		cmd.SetArgs([]string{"--version"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("--version failed: %v", err)
		}
		if got, want := stdout.String(), "kais version v0.2.0\n"; got != want {
			t.Fatalf("stdout = %q, want %q", got, want)
		}
		if stderr.Len() != 0 {
			t.Fatalf("unexpected stderr: %q", stderr.String())
		}
	})

	t.Run("injected version propagates to header and help overlay", func(t *testing.T) {
		tmp := t.TempDir()
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		rd := newFakeTUIReader()
		mgr := &countingContextManager{
			ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd}),
		}

		var headerView, helpView string
		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     io.Discard,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: filepath.Join(tmp, "sessions"),
			contextManagerFactory: func(_ string, ctxOverride string) (engine.ContextManager, error) {
				if ctxOverride != "" {
					if _, err := mgr.SwitchContext(ctxOverride); err != nil {
						return nil, err
					}
				}
				return mgr, nil
			},
			runProgram: func(model tea.Model) error {
				m, _ := driveModel(t, model.(*tui.Model), 120, 36)
				headerView = tui.SanitizeMultiline(m.View().Content)
				m, _ = driveModel(t, m, 120, 36, tea.KeyPressMsg{Code: '?', Text: "?"})
				helpView = tui.SanitizeMultiline(m.View().Content)
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgDir, "--readonly", "--view", ":po"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute failed: %v", err)
		}
		if !strings.Contains(headerView, "v0.2.0") || strings.Contains(headerView, "v0.2.0-dev") {
			t.Errorf("header did not reflect injected v0.2.0:\n%s", headerView)
		}
		if !strings.Contains(helpView, "Keyboard Shortcuts (?)") || !strings.Contains(helpView, "v0.2.0") || !strings.Contains(helpView, "by CC") || strings.Contains(helpView, "v0.2.0-dev") {
			t.Errorf("help overlay did not reflect injected v0.2.0:\n%s", helpView)
		}
	})

	t.Run("views.yaml preferences and non-fatal warnings wire into orchestrator and StartupNotice", func(t *testing.T) {
		tmp := t.TempDir()
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, "views.yaml"), []byte("views:\n  v1/pods:\n    columns:\n      - NAME\n      - AGE\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		rd := newFakeTUIReader()
		mgr := &countingContextManager{
			ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd}),
		}

		var poCanvas string
		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     io.Discard,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: filepath.Join(tmp, "sessions"),
			contextManagerFactory: func(_ string, ctxOverride string) (engine.ContextManager, error) {
				if ctxOverride != "" {
					if _, err := mgr.SwitchContext(ctxOverride); err != nil {
						return nil, err
					}
				}
				return mgr, nil
			},
			runProgram: func(model tea.Model) error {
				m, _ := driveModel(t, model.(*tui.Model), 120, 36)
				poCanvas = tui.SanitizeMultiline(m.View().Content)
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgDir, "--readonly", "--view", ":po"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute with views.yaml failed: %v", err)
		}
		if !strings.Contains(poCanvas, "pay-0") || !strings.Contains(poCanvas, "NAME") || strings.Contains(poCanvas, "RESTARTS") {
			t.Errorf("expected custom views.yaml [NAME AGE] on :po without RESTARTS:\n%s", poCanvas)
		}

		// Oversized views.yaml degrades with StartupNotice warning rather than failing startup.
		if err := os.WriteFile(filepath.Join(cfgDir, "views.yaml"), []byte(strings.Repeat("x", 70000)), 0o600); err != nil {
			t.Fatal(err)
		}
		rdWarn := newFakeTUIReader()
		mgrWarn := &countingContextManager{
			ContextManager: k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rdWarn}),
		}
		var errCanvas string
		cmdWarn := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     io.Discard,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: filepath.Join(tmp, "sessions"),
			contextManagerFactory: func(string, string) (engine.ContextManager, error) {
				return mgrWarn, nil
			},
			runProgram: func(model tea.Model) error {
				m, _ := driveModel(t, model.(*tui.Model), 120, 36)
				errCanvas = tui.SanitizeMultiline(m.View().Content)
				return nil
			},
		})
		cmdWarn.SetArgs([]string{"--config", cfgDir, "--readonly", "--view", ":po"})
		if err := cmdWarn.Execute(); err != nil {
			t.Fatalf("Execute with oversized views.yaml should not abort: %v", err)
		}
		if !strings.Contains(errCanvas, "ignored kais views.yaml") {
			t.Errorf("expected StartupNotice warning for oversized views.yaml:\n%s", errCanvas)
		}
	})
}

type airgapCapturingReader struct {
	engine.ClusterReader
	airgappedCalled bool
	airgappedValue  bool
}

func (r *airgapCapturingReader) SetAirgapped(v bool) {
	r.airgappedCalled = true
	r.airgappedValue = v
}

func TestTUIAirgapPropagatesToKubeContextManager(t *testing.T) {
	isolateTUIEnv(t)
	t.Setenv("KAIS_HUBBLE_RELAY_ADDR", "198.51.100.10:4245")

	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	writeTestFile(t, filepath.Join(cfgDir, "kais.yaml"), `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: local
  profiles:
    local:
      provider: openai-compat
      model: qwen2.5-coder
      baseURL: http://127.0.0.1:11434/v1
`)
	kubePath := writeTestFile(t, filepath.Join(tmp, "kubeconfig"), `apiVersion: v1
kind: Config
clusters:
- name: dev
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: dev-gke
  context:
    cluster: dev
    user: dev-user
- name: other-gke
  context:
    cluster: dev
    user: dev-user
current-context: dev-gke
users:
- name: dev-user
  user:
    token: dummy-token
`)

	t.Run("propagates --airgapped to KubeContextManager and switched DirectReaders", func(t *testing.T) {
		var km *k8s.KubeContextManager
		var initialSnap, switchedSnap *engine.FlowSnapshot
		var initialErr, switchedErr error

		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     io.Discard,
			auditPath:  filepath.Join(tmp, "audit1.jsonl"),
			sessionDir: filepath.Join(tmp, "sess1"),
			contextManagerFactory: func(kp, ctxOverride string) (engine.ContextManager, error) {
				var err error
				km, err = k8s.NewKubeContextManager(kp, ctxOverride)
				return km, err
			},
			runProgram: func(_ tea.Model) error {
				rd, err := km.CurrentReader()
				if err != nil {
					return err
				}
				fp, ok := rd.(engine.NetworkFlowProvider)
				if !ok {
					return errors.New("CurrentReader does not implement NetworkFlowProvider")
				}
				initialSnap, initialErr = fp.GetFlows(context.Background(), engine.FlowQuery{Namespace: "prod"})

				sw, err := km.SwitchContext("other-gke")
				if err != nil {
					return err
				}
				swFP, ok := sw.(engine.NetworkFlowProvider)
				if !ok {
					return errors.New("switched reader does not implement NetworkFlowProvider")
				}
				switchedSnap, switchedErr = swFP.GetFlows(context.Background(), engine.FlowQuery{Namespace: "prod"})
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgDir, "--kubeconfig", kubePath, "--airgapped", "--readonly"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute failed: %v", err)
		}
		if initialErr != nil || initialSnap == nil || initialSnap.Available || !strings.Contains(strings.ToLower(initialSnap.DegradedReason), "airgap") {
			t.Fatalf("initial airgapped GetFlows = (%+v, %v), want Available=false with airgap DegradedReason", initialSnap, initialErr)
		}
		if switchedErr != nil || switchedSnap == nil || switchedSnap.Available || !strings.Contains(strings.ToLower(switchedSnap.DegradedReason), "airgap") {
			t.Fatalf("switched airgapped GetFlows = (%+v, %v), want Available=false with airgap DegradedReason", switchedSnap, switchedErr)
		}
	})

	t.Run("propagates --airgapped to fallback ClusterReader when ErrNoLocalContexts", func(t *testing.T) {
		capturing := &airgapCapturingReader{ClusterReader: newFakeTUIReader()}
		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     io.Discard,
			auditPath:  filepath.Join(tmp, "audit2.jsonl"),
			sessionDir: filepath.Join(tmp, "sess2"),
			contextManagerFactory: func(string, string) (engine.ContextManager, error) {
				return nil, k8s.ErrNoLocalContexts
			},
			readerFactory: func(string, string) (engine.ClusterReader, string, error) {
				return capturing, "in-cluster", nil
			},
			runProgram: func(_ tea.Model) error {
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgDir, "--airgapped", "--readonly"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute fallback failed: %v", err)
		}
		if !capturing.airgappedCalled || !capturing.airgappedValue {
			t.Fatalf("expected fallback reader SetAirgapped(true), got called=%v val=%v", capturing.airgappedCalled, capturing.airgappedValue)
		}
	})
}

func seedTUITestSessionJSONL(t *testing.T, sessDir, sessionID string, ts time.Time, userText, thoughtText, assistantText string) {
	t.Helper()
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatalf("mkdir sessions: %v", err)
	}
	meta := map[string]string{"appName": "kais", "userId": "sre", "sessionId": sessionID}
	lines := []map[string]any{
		{
			"meta": meta,
			"event": map[string]any{
				"id":           "ev-u1",
				"timestamp":    ts.UTC().Format(time.RFC3339Nano),
				"invocationId": "inv-1",
				"author":       "user",
				"content": map[string]any{
					"role":  "user",
					"parts": []map[string]any{{"text": userText}},
				},
			},
		},
		{
			"meta": meta,
			"event": map[string]any{
				"id":           "ev-m1",
				"timestamp":    ts.Add(time.Second).UTC().Format(time.RFC3339Nano),
				"invocationId": "inv-1",
				"author":       "kais_kopilot",
				"content": map[string]any{
					"role": "model",
					"parts": []map[string]any{
						{"text": thoughtText, "thought": true},
						{"text": assistantText},
					},
				},
			},
		},
	}
	var buf bytes.Buffer
	for _, line := range lines {
		b, err := json.Marshal(line)
		if err != nil {
			t.Fatalf("marshal jsonl: %v", err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	path := filepath.Join(sessDir, "kais__sre__"+sessionID+".jsonl")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write jsonl %s: %v", path, err)
	}
}

func TestTUIRootConfigDirSkillsWithoutYAMLAndDegradedSkillWarnings(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg-no-yaml")
	// Write a valid custom skill and a malformed skill without creating kais.yaml.
	writeTestFile(t, filepath.Join(cfgDir, "skills", "custom-dns", "SKILL.md"), "---\nname: custom-dns\ndescription: Custom DNS triage\n---\nCheck CoreDNS.\n")
	writeTestFile(t, filepath.Join(cfgDir, "skills", "bad-skill", "SKILL.md"), "---\nname: [broken\n---\n")

	rd := newFakeTUIReader()
	mgr := k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd})
	var plain string
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			m := model.(*tui.Model)
			m, _ = driveModel(t, m, 120, 36,
				tea.KeyPressMsg{Code: ':', Text: ":"},
				tea.KeyPressMsg{Code: 's', Text: "s"},
				tea.KeyPressMsg{Code: 'k', Text: "k"},
				tea.KeyPressMsg{Code: 'i', Text: "i"},
				tea.KeyPressMsg{Code: 'l', Text: "l"},
				tea.KeyPressMsg{Code: 'l', Text: "l"},
				tea.KeyPressMsg{Code: 's', Text: "s"},
				tea.KeyPressMsg{Code: tea.KeyEnter},
			)
			plain = tui.SanitizeMultiline(m.View().Content)
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir, "--readonly"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(plain, "custom-dns") {
		t.Fatalf("expected cfg.ConfigDir/skills custom-dns visible in :skills without kais.yaml:\n%s", plain)
	}
	if !strings.Contains(plain, "bad-skill") {
		t.Fatalf("expected broken skill startup warning surfaced in TUI banner:\n%s", plain)
	}
}

// TestSessionResumeCLIAndTUIScrubbedHydrationTraversalRejectionAndFullExitCmd covers TUI side of Carry-Over I-10.
func TestSessionResumeCLIAndTUIScrubbedHydrationTraversalRejectionAndFullExitCmd(t *testing.T) {
	isolateTUIEnv(t)
	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	sessDir := filepath.Join(tmp, "sessions")
	now := time.Now().UTC()
	seedTUITestSessionJSONL(t, sessDir, "sess-older", now.Add(-10*time.Minute), "older query", "hidden older thought", "older reply")
	seedTUITestSessionJSONL(t, sessDir, "sess-latest", now.Add(-1*time.Minute), "check checkout token=super_secret_token_999", "internal secret chain of thought", "Checkout pod had 2 restarts.")

	// 1. Early traversal rejection BEFORE cluster resolution or opening TUI.
	for _, flagName := range []string{"--session", "-s", "--session-id", "--session_id"} {
		t.Run("reject_traversal_"+flagName, func(t *testing.T) {
			clusterCalled := false
			runCalled := false
			cmd := newRootCmd(tuiDeps{
				stdout:     io.Discard,
				stderr:     io.Discard,
				auditPath:  filepath.Join(tmp, "audit.jsonl"),
				sessionDir: sessDir,
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					clusterCalled = true
					return nil, errors.New("should not be called")
				},
				runProgram: func(tea.Model) error {
					runCalled = true
					return nil
				},
			})
			cmd.SetArgs([]string{"--config", cfgDir, flagName, "../etc/passwd"})
			if err := cmd.Execute(); err == nil || !strings.Contains(strings.ToLower(err.Error()), "invalid --session") {
				t.Fatalf("expected invalid --session traversal rejection for %s, got %v", flagName, err)
			}
			if clusterCalled || runCalled {
				t.Fatalf("traversal must fail fast before cluster/TUI init (cluster=%v run=%v)", clusterCalled, runCalled)
			}
		})
	}

	// 2. --session_id last hydrates latest session with scrubbed content (zero thought leak),
	//    and exiting prints full copy-pasteable resume command preserving flags and switched --context.
	t.Run("resume_last_hydrated_and_exit_cmd_with_switched_context", func(t *testing.T) {
		var errBuf bytes.Buffer
		rd := newFakeTUIReader()
		mgr := k8s.NewStaticContextManager(
			"dev-gke",
			k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd},
			k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: rd},
		)
		var rendered string
		var gotSID string
		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     &errBuf,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: sessDir,
			contextManagerFactory: func(_ string, ctxOverride string) (engine.ContextManager, error) {
				if ctxOverride != "" {
					if _, err := mgr.SwitchContext(ctxOverride); err != nil {
						return nil, err
					}
				}
				return mgr, nil
			},
			runProgram: func(model tea.Model) error {
				m := model.(*tui.Model)
				m, _ = driveModel(t, m, 120, 36)
				rendered = tui.SanitizeMultiline(m.View().Content)
				gotSID = m.SessionID()
				// Switch context inside the run via :ctx prod-gke? Note :ctx rotates sessionID, so test explicit --context flag below
				// and verify resume command preserves flags.
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgDir, "--context", "prod-gke", "-n", "payments", "--readonly", "--session_id", "last"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute --session_id last failed: %v", err)
		}
		if gotSID != "sess-latest" {
			t.Fatalf("resolved session = %q, want sess-latest", gotSID)
		}
		if !strings.Contains(rendered, "Checkout pod had 2 restarts.") || !strings.Contains(rendered, "Resumed Kopilot session (sess-latest)") {
			t.Fatalf("drawer missing hydrated session content:\n%s", rendered)
		}
		if strings.Contains(rendered, "super_secret_token_999") || strings.Contains(rendered, "internal secret chain of thought") {
			t.Fatalf("drawer leaked raw secret or model thought:\n%s", rendered)
		}
		stderrStr := errBuf.String()
		for _, want := range []string{"Resume Kopilot session: kais ", "--context prod-gke", "-n payments", "--readonly", "--session sess-latest"} {
			if !strings.Contains(stderrStr, want) {
				t.Errorf("exit stderr missing %q:\n%s", want, stderrStr)
			}
		}
	})

	// 3. Pure Tier-0 TUI run without --session and without Kopilot turns prints ZERO resume command on exit.
	t.Run("pure_tier0_exit_is_silent", func(t *testing.T) {
		var errBuf bytes.Buffer
		rd := newFakeTUIReader()
		mgr := k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd})
		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     &errBuf,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: sessDir,
			contextManagerFactory: func(_ string, ctxOverride string) (engine.ContextManager, error) {
				if ctxOverride != "" {
					if _, err := mgr.SwitchContext(ctxOverride); err != nil {
						return nil, err
					}
				}
				return mgr, nil
			},
			runProgram: func(model tea.Model) error {
				_, _ = driveModel(t, model.(*tui.Model), 120, 36)
				return nil
			},
		})
		cmd.SetArgs([]string{"--config", cfgDir, "--readonly"})
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute Tier-0 failed: %v", err)
		}
		if strings.Contains(errBuf.String(), "Resume Kopilot session") {
			t.Fatalf("pure Tier-0 exit must not print resume command, got:\n%s", errBuf.String())
		}
	})
}

func TestTUIRootAutoBootstrapHermeticWithInjectedOllamaProbe(t *testing.T) {
	isolateTUIEnv(t)

	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "empty-cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}

	// 1. Airgapped + GEMINI_API_KEY + injected OllamaProbe -> blocks cloud Gemini, synthesizes auto-ollama.
	t.Setenv("GEMINI_API_KEY", "test-gem-key-123456")
	var probeCalls atomic.Int32
	var headerPlain string
	rd := newFakeTUIReader()
	mgr := k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd})
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		ollamaProbe: func(context.Context) (string, bool) {
			probeCalls.Add(1)
			return "gemma-4-26b-a4b-it", true
		},
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr, nil
		},
		runProgram: func(model tea.Model) error {
			m, _ := driveModel(t, model.(*tui.Model), 120, 36)
			headerPlain = tui.SanitizeMultiline(m.View().Content)
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir, "--airgapped", "--readonly", "--view", ":po"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("airgapped auto-ollama Execute failed: %v", err)
	}
	if probeCalls.Load() != 1 {
		t.Fatalf("ollamaProbe calls = %d, want 1", probeCalls.Load())
	}
	if !strings.Contains(headerPlain, "gemma-4-26b-a4b-it") {
		t.Errorf("expected auto-ollama model gemma-4-26b-a4b-it in header:\n%s", headerPlain)
	}

	// 2. Non-airgapped + GEMINI_API_KEY + nil ollamaProbe -> synthesizes auto-gemini without touching Ollama.
	var gemHeader string
	rd2 := newFakeTUIReader()
	mgr2 := k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd2})
	cmdGem := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit2.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions2"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return mgr2, nil
		},
		runProgram: func(model tea.Model) error {
			m, _ := driveModel(t, model.(*tui.Model), 120, 36)
			gemHeader = tui.SanitizeMultiline(m.View().Content)
			return nil
		},
	})
	cmdGem.SetArgs([]string{"--config", cfgDir, "--readonly", "--view", ":po"})
	if err := cmdGem.Execute(); err != nil {
		t.Fatalf("auto-gemini Execute failed: %v", err)
	}
	if !strings.Contains(gemHeader, config.DefaultAutoGeminiModel) {
		t.Errorf("expected auto-gemini model %s in header:\n%s", config.DefaultAutoGeminiModel, gemHeader)
	}
	if !strings.Contains(gemHeader, "Router: "+config.DefaultAutoDecisionModel) {
		t.Errorf("expected default-ON auto-decision model %s in header:\n%s", config.DefaultAutoDecisionModel, gemHeader)
	}
}

func TestTUIAndCLIInitDoctorFlagInheritanceAndFormatValidation(t *testing.T) {
	isolateTUIEnv(t)

	cfgDir := filepath.Join(t.TempDir(), "starter-cfg")
	var out bytes.Buffer
	cmd := newRootCmd(tuiDeps{
		stdout: &out,
		stderr: io.Discard,
		runProgram: func(tea.Model) error {
			t.Fatal("init must not start TUI")
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir, "init"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("kais --config <dir> init failed: %v", err)
	}
	wantPath := filepath.Join(cfgDir, "kais.yaml")
	wantLine := fmt.Sprintf("Wrote %s (0600). Export GEMINI_API_KEY or ANTHROPIC_API_KEY and run 'kais doctor'.", wantPath)
	if !strings.Contains(out.String(), wantLine) {
		t.Fatalf("init stdout = %q, want %q", out.String(), wantLine)
	}

	// Re-run without --force must fail; with --force after subcommand inheriting --config succeeds.
	cmdDup := newRootCmd(tuiDeps{stdout: io.Discard, stderr: io.Discard})
	cmdDup.SetArgs([]string{"init", "--config", cfgDir})
	if err := cmdDup.Execute(); err == nil {
		t.Fatalf("kais init without --force must fail when kais.yaml exists")
	}

	out.Reset()
	cmdForce := newRootCmd(tuiDeps{stdout: &out, stderr: io.Discard})
	cmdForce.SetArgs([]string{"init", "--config", cfgDir, "--force"})
	if err := cmdForce.Execute(); err != nil {
		t.Fatalf("kais init --config <dir> --force failed: %v", err)
	}

	// Doctor inherits persistent flags (including -n / --namespace) both before and after subcommand and renders markdown.
	for _, tc := range []struct {
		name string
		args []string
	}{
		{
			name: "persistent_flags_before_subcommand_with_short_namespace",
			args: []string{"--config", cfgDir, "--airgapped", "-n", "prod", "doctor", "--format", "md"},
		},
		{
			name: "persistent_flags_after_subcommand_with_short_namespace",
			args: []string{"doctor", "--config", cfgDir, "--airgapped", "-n", "prod", "--format", "md"},
		},
		{
			name: "persistent_long_namespace_flag_on_subcommand",
			args: []string{"doctor", "--config", cfgDir, "--airgapped", "--namespace", "prod", "--format", "md"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var docOut bytes.Buffer
			rd := newFakeTUIReader()
			mgr := k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: rd})
			cmdDoc := newRootCmd(tuiDeps{
				stdout: &docOut,
				stderr: io.Discard,
				contextManagerFactory: func(string, string) (engine.ContextManager, error) {
					return mgr, nil
				},
				runProgram: func(tea.Model) error {
					t.Fatal("doctor must not start TUI")
					return nil
				},
			})
			cmdDoc.SetArgs(tc.args)
			if err := cmdDoc.Execute(); err != nil && strings.Contains(err.Error(), "unknown") {
				t.Fatalf("doctor rejected inherited persistent flag (%v): %v", tc.args, err)
			}
			if !strings.Contains(docOut.String(), "| Check | Status | Summary | Hint |") {
				t.Fatalf("doctor --format md output unexpected for %v:\n%s", tc.args, docOut.String())
			}
		})
	}
}

func TestDoctorExitCodeReturnsErrorAfterRenderingCleanJSONStdoutAndValidatesFormatLocallyOnTUI(t *testing.T) {
	isolateTUIEnv(t)

	cfgDir := t.TempDir()
	// Invalid --format xml fails fast BEFORE calling factories or ollamaProbe.
	var badOut bytes.Buffer
	cmdBad := newRootCmd(tuiDeps{
		stdout: &badOut,
		stderr: io.Discard,
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			t.Fatal("invalid --format must fail before contextManagerFactory")
			return nil, nil
		},
		ollamaProbe: func(context.Context) (string, bool) {
			t.Fatal("invalid --format must fail before ollamaProbe")
			return "", false
		},
	})
	cmdBad.SetArgs([]string{"doctor", "--config", cfgDir, "--format", "xml"})
	if err := cmdBad.Execute(); err == nil || !strings.Contains(err.Error(), "unsupported output format") {
		t.Fatalf("expected unsupported output format error, got %v", err)
	}
	if badOut.Len() != 0 {
		t.Fatalf("expected empty stdout on format error, got %q", badOut.String())
	}

	// Failing kubeconfig check renders pure parseable JSON to stdout FIRST, then returns non-nil error.
	var jsonOut bytes.Buffer
	cmdFail := newRootCmd(tuiDeps{
		stdout: &jsonOut,
		stderr: io.Discard,
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return nil, errors.New("fake kubeconfig broken")
		},
	})
	cmdFail.SetArgs([]string{"doctor", "--config", cfgDir, "--airgapped", "--format", "json"})
	err := cmdFail.Execute()
	if err == nil {
		t.Fatalf("expected non-nil error when doctor has failing checks")
	}
	var rep engine.DoctorReport
	if decErr := json.Unmarshal(jsonOut.Bytes(), &rep); decErr != nil {
		t.Fatalf("doctor JSON stdout must remain pure parseable JSON even on failure: err=%v stdout=%q", decErr, jsonOut.String())
	}
	if !rep.HasFailures() || len(rep.Checks) != 10 {
		t.Fatalf("unexpected doctor report: %+v", rep)
	}
}

func TestCLIAndTUIDoctorInjectFakeFactoriesAndNeverDialRealKubeconfigOrOllama(t *testing.T) {
	isolateTUIEnv(t)

	t.Setenv("KUBECONFIG", filepath.Join(t.TempDir(), "nonexistent-kubeconfig.yaml"))
	cfgDir := t.TempDir()
	var factoryCalled, probeCalled atomic.Int32
	rd := newFakeTUIReader()
	mgr := k8s.NewStaticContextManager("fake-ctx", k8s.StaticContext{Name: "fake-ctx", Cluster: "fake-cluster", Reader: rd})

	var out bytes.Buffer
	cmd := newRootCmd(tuiDeps{
		stdout: &out,
		stderr: io.Discard,
		contextManagerFactory: func(_, _ string) (engine.ContextManager, error) {
			factoryCalled.Add(1)
			return mgr, nil
		},
		ollamaProbe: func(context.Context) (string, bool) {
			probeCalled.Add(1)
			return "", false
		},
	})
	cmd.SetArgs([]string{"doctor", "--config", cfgDir, "--airgapped", "--format", "json"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("doctor with healthy fake factories should pass, got err=%v out=%s", err, out.String())
	}
	if factoryCalled.Load() != 1 || probeCalled.Load() != 1 {
		t.Fatalf("expected fake factory (1) and fake ollamaProbe (1) to be called, got factory=%d probe=%d", factoryCalled.Load(), probeCalled.Load())
	}
	var rep engine.DoctorReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode doctor json: %v", err)
	}
	if rep.HasFailures() {
		t.Fatalf("expected zero failures with fake healthy cluster, got %+v", rep.Checks)
	}
}

type fakeTUIRemoteLifecycle struct {
	closeAllCalls atomic.Int32
	pf            *fakeTUIPortForwardMgr
}

func (f *fakeTUIRemoteLifecycle) DialHook() func(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error) {
	return func(string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error) {
		return nil, nil, nil
	}
}

func (f *fakeTUIRemoteLifecycle) RemoteExecutor() engine.RemoteExecutor {
	return &fakeTUIRemoteExec{}
}

func (f *fakeTUIRemoteLifecycle) PortForwardManager() engine.PortForwardManager {
	return f.pf
}

func (f *fakeTUIRemoteLifecycle) CloseAll() {
	f.closeAllCalls.Add(1)
}

type fakeTUIRemoteExec struct{}

func (*fakeTUIRemoteExec) Exec(_ context.Context, _ engine.ExecRequest, _ engine.TTYStreams) error {
	return nil
}

func (*fakeTUIRemoteExec) Debug(_ context.Context, _ engine.DebugRequest, _ engine.TTYStreams) (string, error) {
	return "dbg-1", nil
}

type fakeTUIPortForwardMgr struct {
	entries []engine.PortForwardInfo
}

func (*fakeTUIPortForwardMgr) Start(_ context.Context, _ engine.PortForwardRequest) (engine.PortForwardInfo, error) {
	return engine.PortForwardInfo{}, nil
}

func (*fakeTUIPortForwardMgr) Stop(_ string) error { return nil }

func (p *fakeTUIPortForwardMgr) List(_ string) []engine.PortForwardInfo {
	return append([]engine.PortForwardInfo(nil), p.entries...)
}

func (*fakeTUIPortForwardMgr) CloseContext(_ string) {}
func (*fakeTUIPortForwardMgr) CloseAll()             {}

func TestTUIRootS3WiresInformersRemoteManagerAndCloseAllCleanup(t *testing.T) {
	isolateTUIEnv(t)

	cfgDir := t.TempDir()
	cfgBody := `apiVersion: kais.io/v1alpha1
remote:
  defaultDebugImage: "ghcr.io/example/debug:v2"
  hubble:
    autoPortForward: true
    tls: true
    serverName: "hubble-relay.gke-managed-dpv2-observability.svc.cluster.local"
`
	if err := os.WriteFile(filepath.Join(cfgDir, "kais.yaml"), []byte(cfgBody), 0o600); err != nil {
		t.Fatalf("write kais.yaml: %v", err)
	}

	var gotOpts k8s.KubeContextOptions
	var gotRemoteCfg config.RemoteConfig
	var gotAirgap bool
	var gotGateNonNil, gotScrubberNonNil bool
	fakeRem := &fakeTUIRemoteLifecycle{
		pf: &fakeTUIPortForwardMgr{
			entries: []engine.PortForwardInfo{
				{ID: "pf-1", Context: "prod-gke", Namespace: "payments", Target: "services/api", LocalAddr: "127.0.0.1:18080", RemotePort: 8080, Status: "Active"},
			},
		},
	}

	rd := newFakeTUIReader()
	mgr := k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "prod-cluster", Reader: rd})

	var sawPFBadge bool
	err := runMain(context.Background(), tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(t.TempDir(), "audit.jsonl"),
		sessionDir: filepath.Join(t.TempDir(), "sessions"),
		ollamaProbe: func(context.Context) (string, bool) {
			return "", false
		},
		remoteManagerFactory: func(_ string, cfg config.RemoteConfig, airgapped bool, gate *policy.Gate, scrubber *redact.Scrubber) remoteLifecycle {
			gotRemoteCfg = cfg
			gotAirgap = airgapped
			gotGateNonNil = gate != nil
			gotScrubberNonNil = scrubber != nil
			return fakeRem
		},
		contextManagerWithOptionsFactory: func(_, _ string, opts k8s.KubeContextOptions) (engine.ContextManager, error) {
			gotOpts = opts
			return mgr, nil
		},
		runProgram: func(m tea.Model) error {
			tm := m.(*tui.Model)
			_, _ = tm.Update(tea.WindowSizeMsg{Width: 132, Height: 30})
			if strings.Contains(tui.SanitizeMultiline(tm.View().Content), "PF:1") {
				sawPFBadge = true
			}
			return nil
		},
	}, []string{"--config", cfgDir, "--airgapped"})
	if err != nil {
		t.Fatalf("runMain failed: %v", err)
	}
	if !gotOpts.UseInformers {
		t.Fatal("expected KubeContextOptions.UseInformers = true")
	}
	if gotOpts.DialHook == nil {
		t.Fatal("expected non-nil KubeContextOptions.DialHook wired from remote.Manager")
	}
	if gotOpts.PortForwardManager == nil {
		t.Fatal("expected non-nil KubeContextOptions.PortForwardManager wired from remote.Manager")
	}
	if gotOpts.HubbleConfig == nil || !gotOpts.HubbleConfig.AutoPortForward || !gotOpts.HubbleConfig.TLS || gotOpts.HubbleConfig.ServerName != "hubble-relay.gke-managed-dpv2-observability.svc.cluster.local" {
		t.Fatalf("expected HubbleConfig wired into KubeContextOptions, got %+v", gotOpts.HubbleConfig)
	}
	if gotRemoteCfg.DefaultDebugImage != "ghcr.io/example/debug:v2" || !gotAirgap || !gotGateNonNil || !gotScrubberNonNil {
		t.Fatalf("remoteManagerFactory args mismatch: cfg=%+v airgap=%v gate=%v scrubber=%v", gotRemoteCfg, gotAirgap, gotGateNonNil, gotScrubberNonNil)
	}
	if !sawPFBadge {
		t.Fatal("expected tui.Model wired with PortForwardManager to render PF:1 badge in header")
	}
	if got := fakeRem.closeAllCalls.Load(); got != 1 {
		t.Fatalf("expected remoteMgr.CloseAll() called once on exit, got %d", got)
	}

	// Verify CloseAll() ALSO runs deterministically when runProgram returns an error!
	fakeRemErr := &fakeTUIRemoteLifecycle{pf: &fakeTUIPortForwardMgr{}}
	rd2 := newFakeTUIReader()
	mgr2 := k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "prod-cluster", Reader: rd2})
	wantErr := errors.New("simulated terminal crash")
	err = runMain(context.Background(), tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(t.TempDir(), "audit.jsonl"),
		sessionDir: filepath.Join(t.TempDir(), "sessions"),
		ollamaProbe: func(context.Context) (string, bool) {
			return "", false
		},
		remoteManagerFactory: func(_ string, _ config.RemoteConfig, _ bool, _ *policy.Gate, _ *redact.Scrubber) remoteLifecycle {
			return fakeRemErr
		},
		contextManagerWithOptionsFactory: func(_, _ string, _ k8s.KubeContextOptions) (engine.ContextManager, error) {
			return mgr2, nil
		},
		runProgram: func(_ tea.Model) error {
			return wantErr
		},
	}, []string{"--config", cfgDir})
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected error %v, got %v", wantErr, err)
	}
	if got := fakeRemErr.closeAllCalls.Load(); got != 1 {
		t.Fatalf("expected remoteMgr.CloseAll() called once on error exit, got %d", got)
	}
}

func TestTUIRootRestoresSessionStateWithFlagPrecedence(t *testing.T) {
	isolateTUIEnv(t)

	const state = `version: 1
lastContext: prod-gke
contexts:
  prod-gke:
    policy: propose
    namespace: payments
    view: ":no"
`
	run := func(t *testing.T, lastCtx string, args ...string) (string, string) {
		t.Helper()
		tmp := t.TempDir()
		cfgDir := filepath.Join(tmp, "cfg")
		if err := os.MkdirAll(cfgDir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(cfgDir, config.StateFileName), []byte(strings.Replace(state, "lastContext: prod-gke", "lastContext: "+lastCtx, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
		var override string
		var captured *tui.Model
		cmd := newRootCmd(tuiDeps{
			stdout:     io.Discard,
			stderr:     io.Discard,
			auditPath:  filepath.Join(tmp, "audit.jsonl"),
			sessionDir: filepath.Join(tmp, "sessions"),
			contextManagerFactory: func(_ string, ctxOverride string) (engine.ContextManager, error) {
				override = ctxOverride
				switch ctxOverride {
				case "", "dev-gke":
					return k8s.NewStaticContextManager("dev-gke",
						k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: newFakeTUIReader()},
						k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: newFakeTUIReader()}), nil
				case "prod-gke":
					return k8s.NewStaticContextManager("prod-gke",
						k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: newFakeTUIReader()},
						k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: newFakeTUIReader()}), nil
				default:
					return nil, fmt.Errorf("context %q not found", ctxOverride)
				}
			},
			runProgram: func(model tea.Model) error {
				captured = model.(*tui.Model)
				captured, _ = driveModel(t, captured, 160, 40)
				return nil
			},
		})
		cmd.SetArgs(append([]string{"--config", cfgDir}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("Execute(%v): %v", args, err)
		}
		return override, tui.SanitizeMultiline(captured.View().Content)
	}

	t.Run("restores context namespace view policy", func(t *testing.T) {
		override, plain := run(t, "prod-gke")
		if override != "prod-gke" {
			t.Fatalf("context override = %q, want prod-gke", override)
		}
		for _, want := range []string{"Context: prod-gke", "Policy: Propose", "Nodes"} {
			if !strings.Contains(plain, want) {
				t.Errorf("view missing %q:\n%s", want, plain)
			}
		}
	})
	t.Run("explicit flags win", func(t *testing.T) {
		override, plain := run(t, "prod-gke", "--context", "dev-gke", "--view", ":po", "-n", "all")
		if override != "dev-gke" || !strings.Contains(plain, "Context: dev-gke") || !strings.Contains(plain, "Pods (all)") {
			t.Fatalf("explicit flags lost: override=%q\n%s", override, plain)
		}
	})
	t.Run("stale saved context falls back", func(t *testing.T) {
		override, plain := run(t, "gone-gke")
		if override != "" || !strings.Contains(plain, "Context: dev-gke") {
			t.Fatalf("stale context fallback: override=%q\n%s", override, plain)
		}
	})
	t.Run("readonly skips policy", func(t *testing.T) {
		_, plain := run(t, "prod-gke", "--readonly")
		if !strings.Contains(plain, "Policy: Observe (RO)") {
			t.Fatalf("--readonly must ignore saved policy:\n%s", plain)
		}
	})
	t.Run("no-restore ignores state", func(t *testing.T) {
		override, plain := run(t, "prod-gke", "--no-restore")
		if override != "" || !strings.Contains(plain, "Context: dev-gke") || !strings.Contains(plain, "Pods") || strings.Contains(plain, "Policy: Propose") {
			t.Fatalf("--no-restore applied state: override=%q\n%s", override, plain)
		}
	})
}

func TestRunTUIVertexAutoBootstrapDetectsGKEContext(t *testing.T) {
	isolateTUIEnv(t)
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")

	adcPath := filepath.Join(t.TempDir(), "adc.json")
	adcJSON := `{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok","token_uri":"https://oauth2.googleapis.com/token"}`
	if err := os.WriteFile(adcPath, []byte(adcJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)

	tmp := t.TempDir()
	cfgDir := filepath.Join(tmp, "cfg")
	if err := os.MkdirAll(cfgDir, 0o700); err != nil {
		t.Fatal(err)
	}
	// Persist lastContext = gke_my-vertex-proj-1_us-central1_prod while kais.yaml is absent.
	if err := os.WriteFile(filepath.Join(cfgDir, config.StateFileName), []byte("version: 1\nlastContext: gke_my-vertex-proj-1_us-central1_prod\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var captured *tui.Model
	cmd := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(tmp, "audit.jsonl"),
		sessionDir: filepath.Join(tmp, "sessions"),
		contextManagerFactory: func(_ string, ctxOverride string) (engine.ContextManager, error) {
			if ctxOverride == "gke_my-vertex-proj-1_us-central1_prod" {
				return k8s.NewStaticContextManager("gke_my-vertex-proj-1_us-central1_prod",
					k8s.StaticContext{Name: "kind-local", Cluster: "kind", Reader: newFakeTUIReader()},
					k8s.StaticContext{Name: "gke_my-vertex-proj-1_us-central1_prod", Cluster: "gke", Reader: newFakeTUIReader()}), nil
			}
			return k8s.NewStaticContextManager("kind-local",
				k8s.StaticContext{Name: "kind-local", Cluster: "kind", Reader: newFakeTUIReader()}), nil
		},
		ollamaProbe: func(context.Context) (string, bool) { return "", false },
		vertexProbe: agent.ResolveVertexProjectAndADC,
		runProgram: func(model tea.Model) error {
			captured = model.(*tui.Model)
			captured, _ = driveModel(t, captured, 160, 40)
			return nil
		},
	})
	cmd.SetArgs([]string{"--config", cfgDir})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("runTUI vertex auto-bootstrap failed: %v", err)
	}
	plain := tui.SanitizeMultiline(captured.View().Content)
	if !strings.Contains(plain, config.DefaultAutoVertexModel) {
		t.Fatalf("I5: expected restored GKE context to auto-bootstrap %s in TUI header, got:\n%s", config.DefaultAutoVertexModel, plain)
	}
	if strings.Contains(plain, "Tier-0 Only") {
		t.Fatalf("I5: TUI remained Tier-0 Only despite valid restored GKE context + ADC:\n%s", plain)
	}
}

func TestUnconfiguredWelcomeCardAndNonInteractiveInitParity(t *testing.T) {
	isolateTUIEnv(t)
	t.Setenv("OPENAI_API_KEY", "")

	// 1. --non-interactive preserves static WriteStarterConfig even when isTTY is true.
	nonIntDir := filepath.Join(t.TempDir(), "non-interactive")
	var nonIntOut bytes.Buffer
	cmdNonInt := newRootCmd(tuiDeps{
		stdout: &nonIntOut,
		stderr: io.Discard,
		isTTY:  func() bool { return true },
	})
	cmdNonInt.SetArgs([]string{"--config", nonIntDir, "init", "--non-interactive"})
	if err := cmdNonInt.Execute(); err != nil {
		t.Fatalf("kais init --non-interactive failed: %v", err)
	}
	wantLine := fmt.Sprintf("Wrote %s (0600). Export GEMINI_API_KEY or ANTHROPIC_API_KEY and run 'kais doctor'.", filepath.Join(nonIntDir, "kais.yaml"))
	if !strings.Contains(nonIntOut.String(), wantLine) {
		t.Fatalf("--non-interactive stdout = %q, want %q", nonIntOut.String(), wantLine)
	}

	// 2. TTY init without --non-interactive runs 3-step interactive wizard with ProbeModelProfileWithSecrets.
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer sk-proj-tui-init-secret-999" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"data":[{"id":"gpt-5.4"}]}`))
	}))
	defer probeSrv.Close()

	ttyDir := filepath.Join(t.TempDir(), "tty-init")
	var ttyOut, ttyErr bytes.Buffer
	cmdTTY := newRootCmd(tuiDeps{
		stdin:        strings.NewReader("3\n" + probeSrv.URL + "/v1\n\nn\n"),
		stdout:       &ttyOut,
		stderr:       &ttyErr,
		isTTY:        func() bool { return true },
		readPassword: func() ([]byte, error) { return []byte("sk-proj-tui-init-secret-999"), nil },
		httpClient:   probeSrv.Client(),
	})
	cmdTTY.SetArgs([]string{"--config", ttyDir, "init"})
	if err := cmdTTY.Execute(); err != nil {
		t.Fatalf("TTY kais init failed: %v (stderr=%s)", err, ttyErr.String())
	}
	creds, err := config.LoadCredentials(ttyDir)
	if err != nil || creds["OPENAI_API_KEY"] != "sk-proj-tui-init-secret-999" {
		t.Fatalf("TTY init credentials mismatch: creds=%+v err=%v", creds, err)
	}
	if strings.Contains(ttyOut.String(), "sk-proj-tui-init-secret-999") {
		t.Fatalf("TTY init stdout leaked secret: %s", ttyOut.String())
	}

	// 3. runTUI loads FallbackSecrets from 0600 credentials.yaml without os.Getenv.
	var captured *tui.Model
	cmdTUI := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(t.TempDir(), "audit.jsonl"),
		sessionDir: filepath.Join(t.TempDir(), "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return k8s.NewStaticContextManager("kind-dev", k8s.StaticContext{Name: "kind-dev", Cluster: "kind", Reader: newFakeTUIReader()}), nil
		},
		ollamaProbe: func(context.Context) (string, bool) { return "", false },
		vertexProbe: agent.ResolveVertexProjectAndADC,
		runProgram: func(model tea.Model) error {
			captured = model.(*tui.Model)
			captured, _ = driveModel(t, captured, 160, 40)
			return nil
		},
	})
	cmdTUI.SetArgs([]string{"--config", ttyDir})
	if err := cmdTUI.Execute(); err != nil {
		t.Fatalf("runTUI with FallbackSecrets failed: %v", err)
	}
	if plain := tui.SanitizeMultiline(captured.View().Content); !strings.Contains(plain, config.DefaultAutoOpenAIModel) {
		t.Fatalf("expected FallbackSecrets profile %s active in TUI, got:\n%s", config.DefaultAutoOpenAIModel, plain)
	}

	// 4. Corrupt/permissive credentials.yaml degrades cleanly with startup warning in runTUI.
	badCredDir := filepath.Join(t.TempDir(), "bad-creds")
	if err := os.MkdirAll(badCredDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badCredDir, config.CredentialsFileName), []byte("OPENAI_API_KEY: bad-perm-secret-123\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	var badCaptured *tui.Model
	cmdBad := newRootCmd(tuiDeps{
		stdout:     io.Discard,
		stderr:     io.Discard,
		auditPath:  filepath.Join(t.TempDir(), "audit.jsonl"),
		sessionDir: filepath.Join(t.TempDir(), "sessions"),
		contextManagerFactory: func(string, string) (engine.ContextManager, error) {
			return k8s.NewStaticContextManager("kind-dev", k8s.StaticContext{Name: "kind-dev", Cluster: "kind", Reader: newFakeTUIReader()}), nil
		},
		ollamaProbe: func(context.Context) (string, bool) { return "", false },
		vertexProbe: agent.ResolveVertexProjectAndADC,
		runProgram: func(model tea.Model) error {
			badCaptured = model.(*tui.Model)
			badCaptured, _ = driveModel(t, badCaptured, 160, 40)
			return nil
		},
	})
	cmdBad.SetArgs([]string{"--config", badCredDir})
	if err := cmdBad.Execute(); err != nil {
		t.Fatalf("runTUI must degrade gracefully on wide credentials.yaml, got err=%v", err)
	}
	if plain := tui.SanitizeMultiline(badCaptured.View().Content); !strings.Contains(plain, "credentials.yaml") {
		t.Fatalf("expected startup notice about credentials.yaml, got:\n%s", plain)
	}

	// 5. TTY Gemini init defaults System 1 decision router ON (connect-decision: gemini-decision-1) and runTUI activates it.
	gemInitDir := filepath.Join(t.TempDir(), "tty-gemini-s1")
	var gemInitOut, gemInitErr bytes.Buffer
	gemProbeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "AIzaTuiGeminiInitS1Key12345" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-3.8-flash"}]}`))
	}))
	defer gemProbeSrv.Close()
	cmdGemInit := newRootCmd(tuiDeps{
		stdin:        strings.NewReader("1\n\n\n\n"),
		stdout:       &gemInitOut,
		stderr:       &gemInitErr,
		isTTY:        func() bool { return true },
		readPassword: func() ([]byte, error) { return []byte("AIzaTuiGeminiInitS1Key12345"), nil },
		httpClient: &http.Client{
			Transport: tuiRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				req := r.Clone(r.Context())
				u, _ := url.Parse(gemProbeSrv.URL + r.URL.Path)
				req.URL = u
				return gemProbeSrv.Client().Transport.RoundTrip(req)
			}),
		},
	})
	cmdGemInit.SetArgs([]string{"--config", gemInitDir, "init"})
	if err := cmdGemInit.Execute(); err != nil {
		t.Fatalf("TTY Gemini init failed: %v (stderr=%s)", err, gemInitErr.String())
	}
	loadedGemCfg, err := config.Load(config.LoadOptions{ConfigDir: gemInitDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load after TTY Gemini init: %v", err)
	}
	if loadedGemCfg.AI.System2Profile != "connect-gemini" || loadedGemCfg.AI.System1Profile != "connect-decision" {
		t.Fatalf("expected connect-gemini + connect-decision, got %+v", loadedGemCfg.AI)
	}
}

type tuiRoundTripFunc func(*http.Request) (*http.Response, error)

func (f tuiRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
