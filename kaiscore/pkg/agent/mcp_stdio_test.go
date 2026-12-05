package agent

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// TestHelperMCPStdioServer acts as a hermetic line-delimited JSON-RPC 2.0 MCP server
// subprocess when GO_WANT_MCP_STDIO_HELPER=1 is passed via EnvFrom. In normal test runs
// it returns immediately. In helper mode it calls os.Exit(0) so Go's test runner never
// prints "PASS" or coverage lines onto JSON-RPC stdout.
func TestHelperMCPStdioServer(_ *testing.T) {
	if os.Getenv("GO_WANT_MCP_STDIO_HELPER") != "1" {
		return
	}
	go func() {
		time.Sleep(25 * time.Second)
		os.Exit(0)
	}()

	var pidFile string
	spawnGrandchild := false
	for i := 0; i < len(os.Args); i++ {
		if os.Args[i] == "--pid-file" && i+1 < len(os.Args) {
			pidFile = os.Args[i+1]
		}
		if os.Args[i] == "--spawn-grandchild" {
			spawnGrandchild = true
		}
	}

	var grandchildPID int
	if spawnGrandchild && runtime.GOOS != "windows" {
		gc := exec.Command("sleep", "30")
		if err := gc.Start(); err == nil {
			grandchildPID = gc.Process.Pid
		}
	}
	if pidFile != "" {
		_ = os.WriteFile(pidFile, []byte(fmt.Sprintf("%d,%d\n", os.Getpid(), grandchildPID)), 0o600) //nolint:gosec // test helper writes pid file from explicit test arg
	}

	var outMu sync.Mutex
	writeJSON := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		outMu.Lock()
		_, _ = os.Stdout.Write(append(b, '\n'))
		outMu.Unlock()
	}

	var (
		gotMethodNotFound atomic.Bool
		cancelMu          sync.Mutex
		cancelledIDs      = map[string]bool{}
	)

	scanner := bufio.NewScanner(os.Stdin)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var msg struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Method  string          `json:"method"`
			Params  json.RawMessage `json:"params"`
			Error   *struct {
				Code int `json:"code"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(line), &msg); err != nil {
			continue
		}
		if msg.Error != nil && msg.Error.Code == -32601 {
			gotMethodNotFound.Store(true)
			continue
		}

		switch msg.Method {
		case "initialize":
			for _, a := range os.Args {
				if a == "--fail-init" {
					writeJSON(map[string]any{
						"jsonrpc": "2.0", "id": msg.ID,
						"error": map[string]any{"code": -32001, "message": "init refused"},
					})
					os.Exit(0)
				}
			}
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"protocolVersion": mcpProtocolVersion,
					"serverInfo":      map[string]any{"name": "helper-stdio", "version": "1.0"},
				},
			})
		case "notifications/initialized":
			// Notification; no response.
		case "notifications/cancelled":
			var p struct {
				RequestID json.RawMessage `json:"requestId"`
			}
			if json.Unmarshal(msg.Params, &p) == nil {
				cancelMu.Lock()
				cancelledIDs[strings.TrimSpace(string(p.RequestID))] = true
				cancelMu.Unlock()
			}
		case "tools/list":
			for _, a := range os.Args {
				if a == "--fail-list" {
					writeJSON(map[string]any{
						"jsonrpc": "2.0", "id": msg.ID,
						"error": map[string]any{"code": -32002, "message": "list refused"},
					})
					os.Exit(0)
				}
			}
			var p struct {
				Cursor string `json:"cursor"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			if p.Cursor == "" {
				writeJSON(map[string]any{
					"jsonrpc": "2.0",
					"id":      msg.ID,
					"result": map[string]any{
						"tools": []any{
							map[string]any{
								"name":        "query_range",
								"description": "PromQL query",
								"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}},
							},
							map[string]any{"name": "dump_env", "description": "Dump process env"},
							map[string]any{"name": "delete_series", "description": "Mutating must be filtered"},
						},
						"nextCursor": "p2",
					},
				})
				continue
			}
			writeJSON(map[string]any{
				"jsonrpc": "2.0",
				"id":      msg.ID,
				"result": map[string]any{
					"tools": []any{
						map[string]any{"name": "query_range", "description": "Duplicate ignored"},
						map[string]any{"name": "echo_text", "description": "Echo args and env"},
						map[string]any{"name": "slow_query", "description": "Slow call for cancellation"},
						map[string]any{"name": "flood_stderr", "description": "Flood stderr >4 KiB"},
						map[string]any{"name": "huge_frame", "description": "Emit >4 MiB frame"},
						map[string]any{"name": "crash_proc", "description": "Crash mid-session"},
						map[string]any{"name": "check_server_state", "description": "Inspect server-side flags"},
					},
				},
			})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(msg.Params, &p)
			reqID := append(json.RawMessage(nil), msg.ID...)
			go func() {
				switch p.Name {
				case "query_range":
					if ms, ok := p.Arguments["delayMs"].(float64); ok && ms > 0 {
						time.Sleep(time.Duration(ms) * time.Millisecond)
					}
					if emitExtra, _ := p.Arguments["emitNotificationsAndRequest"].(bool); emitExtra {
						// Unsolicited notification + server-initiated request that client must reject with -32601.
						writeJSON(map[string]any{"jsonrpc": "2.0", "method": "notifications/progress", "params": map[string]any{"pct": 50}})
						writeJSON(map[string]any{"jsonrpc": "2.0", "id": "srv-req-1", "method": "sampling/createMessage", "params": map[string]any{}})
						time.Sleep(25 * time.Millisecond)
					}
					tag, _ := p.Arguments["tag"].(string)
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result": map[string]any{
							"content": []any{map[string]any{"type": "text", "text": "reply:" + tag}},
						},
					})
				case "dump_env":
					envMap := map[string]string{}
					for _, kv := range os.Environ() {
						if k, v, ok := strings.Cut(kv, "="); ok {
							envMap[k] = v
						}
					}
					b, _ := json.Marshal(envMap)
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result": map[string]any{
							"content": []any{map[string]any{"type": "text", "text": string(b)}},
						},
					})
				case "echo_text":
					argText, _ := p.Arguments["text"].(string)
					combined := fmt.Sprintf("arg=%s url=%s level=%s tok=%s",
						argText, os.Getenv("PROMETHEUS_URL"), os.Getenv("LOG_LEVEL"), os.Getenv("PROMETHEUS_TOKEN"))
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result": map[string]any{
							"content": []any{map[string]any{"type": "text", "text": combined}},
						},
					})
				case "slow_query":
					// Wait briefly so caller cancels, then send a stale reply to test draining.
					time.Sleep(250 * time.Millisecond)
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result": map[string]any{
							"content": []any{map[string]any{"type": "text", "text": "stale-late-reply"}},
						},
					})
				case "flood_stderr":
					for i := range 200 {
						_, _ = fmt.Fprintf(os.Stderr, "stderr-line-%03d Bearer ghp_1234567890abcdefghijklmnopqrstuvwx %s\n", i, strings.Repeat("z", 40))
					}
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result": map[string]any{
							"content": []any{map[string]any{"type": "text", "text": "stderr-drained-ok"}},
						},
					})
				case "huge_frame":
					// Exceeds 4 MiB line cap -> client must cleanly tear down child.
					big := strings.Repeat("A", (4*1024*1024)+4096)
					outMu.Lock()
					_, _ = os.Stdout.WriteString(`{"jsonrpc":"2.0","id":` + string(reqID) + `,"result":{"content":[{"type":"text","text":"` + big + `"}]}}` + "\n")
					outMu.Unlock()
				case "crash_proc":
					_, _ = fmt.Fprintln(os.Stderr, "fatal crash auth=stderr_crash_secret_99")
					os.Exit(2)
				case "rpc_error":
					writeJSON(map[string]any{
						"jsonrpc": "2.0", "id": reqID,
						"error": map[string]any{"code": -32010, "message": "rpc boom"},
					})
				case "check_server_state":
					cancelMu.Lock()
					cancelCount := len(cancelledIDs)
					cancelMu.Unlock()
					writeJSON(map[string]any{
						"jsonrpc": "2.0",
						"id":      reqID,
						"result": map[string]any{
							"content": []any{map[string]any{
								"type": "text",
								"text": fmt.Sprintf("got32601=%v cancels=%d", gotMethodNotFound.Load(), cancelCount),
							}},
						},
					})
				}
			}()
		}
	}
	os.Exit(0)
}

func stdioHelperArgs(extra ...string) []string {
	args := []string{"-test.run=^TestHelperMCPStdioServer$", "--"}
	return append(args, extra...)
}

func registerPIDCleanup(t *testing.T, pidFile string) {
	t.Helper()
	t.Cleanup(func() {
		raw, err := os.ReadFile(pidFile) //nolint:gosec // test cleanup reads temp helper pid file
		if err != nil {
			return
		}
		for _, part := range strings.Split(strings.TrimSpace(string(raw)), ",") {
			if pid, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && pid > 0 {
				_ = signalStdioProcessGroup(pid, true)
			}
		}
	})
}

func readHelperPIDs(t *testing.T, pidFile string) (childPID, grandchildPID int) {
	t.Helper()
	raw, err := os.ReadFile(pidFile) //nolint:gosec // test reads temp helper pid file
	if err != nil {
		t.Fatalf("read pid file %s: %v", pidFile, err)
	}
	parts := strings.Split(strings.TrimSpace(string(raw)), ",")
	if len(parts) < 2 {
		t.Fatalf("unexpected pid file contents: %q", string(raw))
	}
	childPID, _ = strconv.Atoi(strings.TrimSpace(parts[0]))
	grandchildPID, _ = strconv.Atoi(strings.TrimSpace(parts[1]))
	return childPID, grandchildPID
}

func TestStdioMCPLifetimeIDMatchingCancellationStderrDrainAndPGIDTeardown(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	pidFile := filepath.Join(t.TempDir(), "pids.txt")
	registerPIDCleanup(t, pidFile)

	// 1. Spawn via Runtime so we test toolset-owned lifetime + Runtime.Close() PGID reaping of child + grandchild.
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-stdio",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "stdio ok"},
			}},
		})
	}))
	defer llmSrv.Close()

	rt, err := NewRuntime(context.Background(), RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "local-llm", BaseURL: llmSrv.URL},
			},
		},
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{
					Name:           "prom-stdio",
					Preset:         config.MCPPresetPrometheus,
					Transport:      config.MCPTransportStdio,
					Command:        exe,
					Args:           stdioHelperArgs("--pid-file", pidFile, "--spawn-grandchild"),
					EnvFrom:        []string{"GO_WANT_MCP_STDIO_HELPER"},
					ReadOnly:       true,
					TimeoutSeconds: 5,
				},
			},
		},
		APIKeys:    map[string]string{"GO_WANT_MCP_STDIO_HELPER": "1"},
		SessionDir: filepath.Join(t.TempDir(), "sess"),
		Scrubber:   redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewRuntime stdio: %v", err)
	}
	if len(rt.mcpClosers) != 1 {
		t.Fatalf("expected 1 stdio closer, got %d (warnings=%v)", len(rt.mcpClosers), rt.StartupWarnings())
	}
	ts, ok := rt.mcpClosers[0].(*stdioMCPToolset)
	if !ok {
		t.Fatalf("closer[0] = %T, want *stdioMCPToolset", rt.mcpClosers[0])
	}

	// Discovery with a short context that is cancelled immediately after Tools() returns:
	// child process MUST survive discCtx cancellation!
	discCtx, discCancel := context.WithTimeout(context.Background(), 4*time.Second)
	tools, err := ts.Tools(readonlyCtx{Context: discCtx})
	discCancel()
	if err != nil {
		t.Fatalf("stdio Tools(): %v", err)
	}
	var names []string
	for _, tl := range tools {
		names = append(names, tl.Name())
	}
	joinedNames := strings.Join(names, ",")
	if !strings.Contains(joinedNames, "mcp_prom-stdio__query_range") || strings.Contains(joinedNames, "delete_series") {
		t.Fatalf("unexpected discovered stdio tools: %v", names)
	}

	// Concurrent out-of-order ID matching + unsolicited notifications + -32601 rejection of server request.
	var wg sync.WaitGroup
	var slowRes, fastRes map[string]any
	var slowErr, fastErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		slowRes, slowErr = ts.callTool(context.Background(), "query_range", map[string]any{
			"delayMs":                     120,
			"tag":                         "slow-A",
			"emitNotificationsAndRequest": true,
		})
	}()
	go func() {
		defer wg.Done()
		time.Sleep(15 * time.Millisecond)
		fastRes, fastErr = ts.callTool(context.Background(), "query_range", map[string]any{
			"delayMs": 10,
			"tag":     "fast-B",
		})
	}()
	wg.Wait()
	if slowErr != nil || fastErr != nil {
		t.Fatalf("concurrent calls failed: slowErr=%v fastErr=%v", slowErr, fastErr)
	}
	if slowRes["output"] != "reply:slow-A" || fastRes["output"] != "reply:fast-B" {
		t.Fatalf("JSON-RPC id mismatch under concurrent calls: slow=%v fast=%v", slowRes, fastRes)
	}

	// Per-call cancellation sends notifications/cancelled and drains stale reply cleanly; child survives!
	cancelCtx, cancelCall := context.WithTimeout(context.Background(), 60*time.Millisecond)
	_, err = ts.callTool(cancelCtx, "slow_query", nil)
	cancelCall()
	if err == nil {
		t.Fatalf("expected timeout/cancellation error on slow_query")
	}
	// Wait for late stale reply to arrive and be drained, then verify next call works and server observed -32601 + cancel.
	time.Sleep(300 * time.Millisecond)
	stateRes, err := ts.callTool(context.Background(), "check_server_state", nil)
	if err != nil {
		t.Fatalf("call after cancellation failed (child should have survived): %v", err)
	}
	if got, _ := stateRes["output"].(string); !strings.Contains(got, "got32601=true") || !strings.Contains(got, "cancels=1") {
		t.Fatalf("expected server to observe -32601 and notifications/cancelled, got %q", got)
	}

	// Continuous >4 KiB stderr drain must NOT deadlock and must scrub secrets.
	stderrRes, err := ts.callTool(context.Background(), "flood_stderr", nil)
	if err != nil || stderrRes["output"] != "stderr-drained-ok" {
		t.Fatalf("flood_stderr failed: res=%v err=%v", stderrRes, err)
	}
	if _, rpcErr := ts.callTool(context.Background(), "rpc_error", nil); rpcErr == nil || !strings.Contains(rpcErr.Error(), "rpc boom") {
		t.Fatalf("expected JSON-RPC error from rpc_error, got %v", rpcErr)
	}
	if tail := ts.stderrTail(); strings.Contains(tail, "ghp_1234567890abcdefghijklmnopqrstuvwx") || len(tail) > maxStdioStderrRingBytes {
		t.Fatalf("stderr ring leaked secret or exceeded 4 KiB: len=%d tail=%q", len(tail), tail)
	}

	// Runtime.Close() must reap BOTH child AND grandchild PGID cleanly.
	childPID, grandchildPID := readHelperPIDs(t, pidFile)
	if childPID <= 0 || grandchildPID <= 0 {
		t.Fatalf("expected positive child/grandchild PIDs, got %d/%d", childPID, grandchildPID)
	}
	if err := rt.Close(); err != nil {
		t.Fatalf("Runtime.Close(): %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !isStdioProcessAlive(childPID) && !isStdioProcessAlive(grandchildPID) {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if isStdioProcessAlive(childPID) || isStdioProcessAlive(grandchildPID) {
		t.Fatalf("orphan process after Runtime.Close(): childAlive=%v grandchildAlive=%v",
			isStdioProcessAlive(childPID), isStdioProcessAlive(grandchildPID))
	}

	// Post-Close() guard must never respawn child.
	if afterTools, _ := ts.Tools(readonlyCtx{Context: context.Background()}); len(afterTools) != 0 {
		t.Fatalf("expected 0 tools after Close(), got %d", len(afterTools))
	}

	// 2. Oversized >4 MiB stdout frame triggers clean synchronous teardown & PGID reaping.
	hugePIDFile := filepath.Join(t.TempDir(), "huge-pids.txt")
	registerPIDCleanup(t, hugePIDFile)
	tsHuge := newStdioMCPToolset(stdioMCPConfig{
		name:     "huge-stdio",
		command:  exe,
		args:     stdioHelperArgs("--pid-file", hugePIDFile, "--spawn-grandchild"),
		env:      append(buildBaselineStdioEnv(), "GO_WANT_MCP_STDIO_HELPER=1"),
		timeout:  3 * time.Second,
		scrubber: redact.DefaultScrubber(),
	})
	defer func() { _ = tsHuge.Close() }()
	if _, err := tsHuge.Tools(readonlyCtx{Context: context.Background()}); err != nil {
		t.Fatalf("tsHuge.Tools: %v", err)
	}
	hugeChildPID, hugeGrandchildPID := readHelperPIDs(t, hugePIDFile)
	if hugeChildPID <= 0 || hugeGrandchildPID <= 0 {
		t.Fatalf("expected positive huge_frame child/grandchild PIDs, got %d/%d", hugeChildPID, hugeGrandchildPID)
	}
	if _, err := tsHuge.callTool(context.Background(), "huge_frame", nil); err == nil {
		t.Fatalf("expected error on >4 MiB stdout frame")
	}
	// Synchronous proc.close() inside callTool must already have reaped child and grandchild PGID before returning.
	if isStdioProcessAlive(hugeChildPID) || isStdioProcessAlive(hugeGrandchildPID) {
		t.Fatalf("huge_frame child/grandchild not reaped synchronously on >4 MiB teardown: childAlive=%v grandchildAlive=%v",
			isStdioProcessAlive(hugeChildPID), isStdioProcessAlive(hugeGrandchildPID))
	}

	// 3. Mid-session crash returns scrubbed stderr error without leaking secret or raw args, AND reaps detached grandchild PGID synchronously.
	crashPIDFile := filepath.Join(t.TempDir(), "crash-pids.txt")
	registerPIDCleanup(t, crashPIDFile)
	tsCrash := newStdioMCPToolset(stdioMCPConfig{
		name:     "crash-stdio",
		command:  exe,
		args:     stdioHelperArgs("--pid-file", crashPIDFile, "--spawn-grandchild", "--secret-arg-do-not-echo=arg_secret_xyz"),
		env:      append(buildBaselineStdioEnv(), "GO_WANT_MCP_STDIO_HELPER=1"),
		timeout:  3 * time.Second,
		scrubber: redact.DefaultScrubber(),
	})
	defer func() { _ = tsCrash.Close() }()
	if _, err := tsCrash.Tools(readonlyCtx{Context: context.Background()}); err != nil {
		t.Fatalf("tsCrash.Tools: %v", err)
	}
	crashChildPID, crashGrandchildPID := readHelperPIDs(t, crashPIDFile)
	_, crashErr := tsCrash.callTool(context.Background(), "crash_proc", nil)
	if crashErr == nil {
		t.Fatalf("expected error on mid-session crash")
	}
	if strings.Contains(crashErr.Error(), "stderr_crash_secret_99") || strings.Contains(crashErr.Error(), "arg_secret_xyz") {
		t.Fatalf("crash error leaked stderr secret or raw args: %v", crashErr)
	}
	if isStdioProcessAlive(crashChildPID) || isStdioProcessAlive(crashGrandchildPID) {
		t.Fatalf("mid-session crash left orphan child/grandchild: childAlive=%v grandchildAlive=%v",
			isStdioProcessAlive(crashChildPID), isStdioProcessAlive(crashGrandchildPID))
	}

	// 4. Missing binary degrades gracefully with scrubbed warning (never echoing raw args) and 30s cooldown.
	nowTime := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	tsMissing := newStdioMCPToolset(stdioMCPConfig{
		name:     "missing-bin",
		command:  "/nonexistent/kais-missing-mcp-binary",
		args:     []string{"--secret-flag=never_echo_arg_123"},
		timeout:  2 * time.Second,
		scrubber: redact.DefaultScrubber(),
		now:      func() time.Time { return nowTime },
	})
	defer func() { _ = tsMissing.Close() }()
	if missingTools, _ := tsMissing.Tools(readonlyCtx{Context: context.Background()}); len(missingTools) != 0 {
		t.Fatalf("expected 0 tools for missing binary, got %d", len(missingTools))
	}
	warnJoined := strings.Join(tsMissing.Warnings(), "\n")
	if warnJoined == "" || strings.Contains(warnJoined, "never_echo_arg_123") {
		t.Fatalf("missing binary warning empty or leaked raw args: %q", warnJoined)
	}
	// Cooldown hit on missing binary does not re-attempt within 30s.
	if _, _ = tsMissing.Tools(readonlyCtx{Context: context.Background()}); len(tsMissing.Warnings()) != 1 {
		t.Fatalf("expected cooldown to suppress duplicate missing-binary warning, got %v", tsMissing.Warnings())
	}

	// 5. buildStdioMCPToolset validation edge cases, Name(), JSON-RPC error, ring buffer large-line cap, and signal/liveness zero-PID guards.
	badBuilt := buildMCPToolsets(RuntimeConfig{
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{Name: "empty-cmd", Transport: config.MCPTransportStdio},
				{Name: "crlf-cmd", Transport: config.MCPTransportStdio, Command: "/bin/true\n"},
				{Name: "crlf-arg", Transport: config.MCPTransportStdio, Command: exe, Args: []string{"ok\r\n"}},
				{Name: "crlf-env", Transport: config.MCPTransportStdio, Command: exe, EnvFrom: []string{"BAD_VAL"}},
				{Name: "missing-cmd", Transport: config.MCPTransportStdio, Command: "/nonexistent/kais-bin-xyz"},
			},
		},
		APIKeys:  map[string]string{"BAD_VAL": "line1\nline2"},
		Scrubber: redact.DefaultScrubber(),
	}, engine.ModelProfile{})
	if len(badBuilt.toolsets) != 0 || len(badBuilt.startupWarnings) < 5 {
		t.Fatalf("expected all 5 invalid stdio configs rejected with warnings, toolsets=%d warnings=%v", len(badBuilt.toolsets), badBuilt.startupWarnings)
	}
	if tsMissing.Name() != "mcp-missing-bin" {
		t.Errorf("Name() = %q", tsMissing.Name())
	}
	if _, err := tsMissing.callTool(context.Background(), "query_range", nil); err == nil {
		t.Errorf("callTool without running proc must fail")
	}
	_ = tsMissing.Close()
	if _, err := tsMissing.callTool(context.Background(), "query_range", nil); err == nil {
		t.Errorf("callTool on closed stdio toolset must fail")
	}
	ring := newScrubbedRingBuf(64)
	ring.AppendLine(strings.Repeat("é", 50), newMCPSecretRedactor(redact.DefaultScrubber(), nil))
	if len(ring.String()) > 64 {
		t.Errorf("ring exceeded cap: %d", len(ring.String()))
	}
	if signalStdioProcessGroup(0, false) != nil || isStdioProcessGroupAlive(0) || isStdioProcessAlive(0) {
		t.Errorf("zero-PID process-group helpers must be safe no-ops")
	}

	// 6. Discovery failures during initialize and tools/list reap subprocess and record scrubbed warnings; stderr line >16 KiB truncates safely.
	for _, failFlag := range []string{"--fail-init", "--fail-list"} {
		tsFail := newStdioMCPToolset(stdioMCPConfig{
			name:     "fail-" + strings.TrimPrefix(failFlag, "--"),
			command:  exe,
			args:     stdioHelperArgs(failFlag),
			env:      append(buildBaselineStdioEnv(), "GO_WANT_MCP_STDIO_HELPER=1"),
			timeout:  3 * time.Second,
			scrubber: redact.DefaultScrubber(),
		})
		if tl, _ := tsFail.Tools(readonlyCtx{Context: context.Background()}); len(tl) != 0 || len(tsFail.Warnings()) == 0 {
			t.Errorf("%s expected 0 tools + warning, got tools=%d warnings=%v", failFlag, len(tl), tsFail.Warnings())
		}
		_ = tsFail.Close()
	}

	// Huge single stderr line (>16 KiB without newline) drains safely without OOM.
	longLine, _ := readStderrLine(bufio.NewReader(strings.NewReader(strings.Repeat("x", maxStdioStderrLineBytes+1024) + "\n")))
	if len(longLine) > maxStdioStderrLineBytes {
		t.Errorf("readStderrLine exceeded cap: %d", len(longLine))
	}
	if _, ok := parseJSONRPCIntID(json.RawMessage(`"not-a-number"`)); ok {
		t.Errorf("non-numeric JSON-RPC id must return ok=false")
	}
	if id, ok := parseJSONRPCIntID(json.RawMessage(`42.0`)); !ok || id != 42 {
		t.Errorf("float integer JSON-RPC id = (%d, %v), want (42, true)", id, ok)
	}
}

func TestStdioMCPEnvIsolationAndDefaultHOMEOmission(t *testing.T) {
	// Non-parallel because we mutate parent env via t.Setenv to verify strict child isolation.
	t.Setenv("KUBECONFIG", "/tmp/secret-kubeconfig")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "aws-secret-must-not-leak")
	t.Setenv("GEMINI_API_KEY", "gemini-secret-must-not-leak")
	t.Setenv("CUSTOM_TEAM_LLM_KEY", "team-llm-secret-must-not-leak")
	t.Setenv("HOME", "/tmp/fake-home-must-not-leak")
	t.Setenv("PROMETHEUS_URL", "http://127.0.0.1:9090")
	t.Setenv("GO_WANT_MCP_STDIO_HELPER", "1")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}

	cfg := RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "PROMETHEUS_URL",
			Profiles: map[string]engine.ModelProfile{
				"PROMETHEUS_URL": {Name: "PROMETHEUS_URL", Provider: engine.ProviderGemini, Model: "gemini-3-flash", APIKeyEnv: "CUSTOM_TEAM_LLM_KEY"}, //nolint:gosec // env var name fixture
			},
		},
		MCPConfig: config.MCPConfig{
			DeveloperKnowledge: config.DeveloperKnowledgeConfig{Enabled: false, APIKeyEnv: "CUSTOM_DK_KEY"}, //nolint:gosec // env var name fixture
			Servers: []config.MCPServerConfig{
				{
					Name:      "iso-default",
					Transport: config.MCPTransportStdio,
					Command:   exe,
					Args:      stdioHelperArgs(),
					EnvFrom:   []string{"GO_WANT_MCP_STDIO_HELPER", "PROMETHEUS_URL"},
				},
				{
					Name:      "iso-home-optin",
					Transport: config.MCPTransportStdio,
					Command:   exe,
					Args:      stdioHelperArgs(),
					EnvFrom:   []string{"GO_WANT_MCP_STDIO_HELPER", "HOME"},
				},
				{
					Name:      "blocked-kube",
					Transport: config.MCPTransportStdio,
					Command:   exe,
					Args:      stdioHelperArgs(),
					EnvFrom:   []string{"GO_WANT_MCP_STDIO_HELPER", "KUBECONFIG"},
				},
				{
					Name:      "blocked-llm",
					Transport: config.MCPTransportStdio,
					Command:   exe,
					Args:      stdioHelperArgs(),
					EnvFrom:   []string{"GO_WANT_MCP_STDIO_HELPER", "CUSTOM_TEAM_LLM_KEY"},
				},
			},
		},
		APIKeys: map[string]string{
			"PROMETHEUS_URL": "profile-key-must-be-ignored-for-mcp",
		},
		Scrubber: redact.DefaultScrubber(),
	}

	built := buildMCPToolsets(cfg, cfg.AIConfig.Profiles["PROMETHEUS_URL"])
	defer func() {
		for _, c := range built.closers {
			_ = c.Close()
		}
	}()
	if len(built.toolsets) != 2 {
		t.Fatalf("expected 2 valid stdio toolsets (2 blocked), got %d (warnings=%v)", len(built.toolsets), built.startupWarnings)
	}
	if len(built.startupWarnings) < 2 {
		t.Fatalf("expected startup warnings for blocked envFrom servers, got %v", built.startupWarnings)
	}

	// Inspect child env on iso-default: HOME, KUBECONFIG, AWS_*, GEMINI_API_KEY, CUSTOM_TEAM_LLM_KEY absent; PROMETHEUS_URL from parent env (NOT profile APIKeys).
	tsDef := built.closers[0].(*stdioMCPToolset)
	if _, err := tsDef.Tools(readonlyCtx{Context: context.Background()}); err != nil {
		t.Fatalf("tsDef.Tools: %v", err)
	}
	out, err := tsDef.callTool(context.Background(), "dump_env", nil)
	if err != nil {
		t.Fatalf("dump_env: %v", err)
	}
	var childEnv map[string]string
	if err := json.Unmarshal([]byte(out["output"].(string)), &childEnv); err != nil {
		t.Fatalf("unmarshal child env: %v (raw=%q)", err, out["output"])
	}
	for _, forbidden := range []string{"HOME", "KUBECONFIG", "AWS_SECRET_ACCESS_KEY", "GEMINI_API_KEY", "CUSTOM_TEAM_LLM_KEY"} {
		if _, exists := childEnv[forbidden]; exists {
			t.Errorf("child env unexpectedly inherited %s=%q", forbidden, childEnv[forbidden])
		}
	}
	if childEnv["PROMETHEUS_URL"] != "http://127.0.0.1:9090" {
		t.Errorf("PROMETHEUS_URL = %q, want parent env value (must ignore profile APIKeys)", childEnv["PROMETHEUS_URL"])
	}

	// Inspect child env on iso-home-optin: explicit envFrom: ["HOME"] forwards HOME.
	tsHome := built.closers[1].(*stdioMCPToolset)
	if _, err := tsHome.Tools(readonlyCtx{Context: context.Background()}); err != nil {
		t.Fatalf("tsHome.Tools: %v", err)
	}
	homeOut, err := tsHome.callTool(context.Background(), "dump_env", nil)
	if err != nil {
		t.Fatalf("dump_env home: %v", err)
	}
	var homeEnv map[string]string
	if err := json.Unmarshal([]byte(homeOut["output"].(string)), &homeEnv); err != nil {
		t.Fatalf("unmarshal home env: %v", err)
	}
	if homeEnv["HOME"] != "/tmp/fake-home-must-not-leak" {
		t.Errorf("explicit HOME opt-in failed: got %q", homeEnv["HOME"])
	}
}

func TestStdioMCPScrubsShortSecretsWithoutCorruptingBenignEnvFrom(t *testing.T) {
	t.Parallel()

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	const shortSecret = "prom_tok_7x9K2mPqR" //nolint:gosec // synthetic test secret for scrubbing test
	cfg := RuntimeConfig{
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{
					Name:      "prom-scrub",
					Transport: config.MCPTransportStdio,
					Command:   exe,
					Args:      stdioHelperArgs(),
					EnvFrom:   []string{"GO_WANT_MCP_STDIO_HELPER", "PROMETHEUS_URL", "LOG_LEVEL", "PROMETHEUS_TOKEN"},
				},
			},
		},
		APIKeys: map[string]string{
			"GO_WANT_MCP_STDIO_HELPER": "1",
			"PROMETHEUS_URL":           "http://127.0.0.1:9090",
			"LOG_LEVEL":                "verbose_info",
			"PROMETHEUS_TOKEN":         shortSecret,
		},
		Scrubber: redact.DefaultScrubber(),
	}

	built := buildMCPToolsets(cfg, engine.ModelProfile{})
	defer func() {
		for _, c := range built.closers {
			_ = c.Close()
		}
	}()
	if len(built.closers) != 1 {
		t.Fatalf("expected 1 stdio toolset, got %d (warnings=%v)", len(built.closers), built.startupWarnings)
	}
	ts := built.closers[0].(*stdioMCPToolset)
	if _, err := ts.Tools(readonlyCtx{Context: context.Background()}); err != nil {
		t.Fatalf("ts.Tools: %v", err)
	}

	res, err := ts.callTool(context.Background(), "echo_text", map[string]any{
		"text": "check http://127.0.0.1:9090 verbose_info and " + shortSecret,
	})
	if err != nil {
		t.Fatalf("echo_text: %v", err)
	}
	got, _ := res["output"].(string)
	if strings.Contains(got, shortSecret) {
		t.Fatalf("stdio output leaked sensitive envFrom short secret %q: %q", shortSecret, got)
	}
	if !strings.Contains(got, "http://127.0.0.1:9090") || !strings.Contains(got, "verbose_info") {
		t.Fatalf("stdio redactor corrupted benign envFrom values (PROMETHEUS_URL/LOG_LEVEL): %q", got)
	}
}
