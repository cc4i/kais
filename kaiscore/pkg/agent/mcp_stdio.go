package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	maxStdioStdoutLineBytes = 4 * 1024 * 1024
	maxStdioStderrRingBytes = 4 * 1024
	maxStdioStderrLineBytes = 16 * 1024
	stdioShutdownGrace      = 500 * time.Millisecond
)

var errStdioLineTooLarge = errors.New("stdio stdout JSON-RPC frame exceeded 4 MiB limit")

// buildBaselineStdioEnv returns the minimal baseline environment for local stdio MCP
// subprocesses (PATH, TMPDIR, LANG, LC_ALL, TZ when set in parent env). HOME is intentionally
// omitted by default to prevent accidental credential discovery under $HOME.
func buildBaselineStdioEnv() []string {
	baselineKeys := []string{"PATH", "TMPDIR", "LANG", "LC_ALL", "TZ"}
	env := make([]string, 0, len(baselineKeys))
	for _, k := range baselineKeys {
		if v, ok := os.LookupEnv(k); ok && !hasCRLFNUL(v) {
			env = append(env, k+"="+v)
		}
	}
	return env
}

func buildStdioMCPToolset(
	sanitized, preset string,
	srv config.MCPServerConfig,
	timeout time.Duration,
	cfg RuntimeConfig,
	configuredSecretEnvs, profileNames map[string]struct{},
	scrubber *redact.Scrubber,
) (*stdioMCPToolset, string) {
	if hasCRLFNUL(srv.Command) {
		return nil, fmt.Sprintf("MCP server %q skipped: command contains CR/LF/NUL", sanitized)
	}
	cmdPath := strings.TrimSpace(srv.Command)
	if cmdPath == "" {
		return nil, fmt.Sprintf("MCP server %q skipped: missing stdio command", sanitized)
	}
	for _, arg := range srv.Args {
		if hasCRLFNUL(arg) {
			return nil, fmt.Sprintf("MCP server %q skipped: command arguments contain CR/LF/NUL", sanitized)
		}
	}

	envMap := make(map[string]string, 5+len(srv.EnvFrom))
	for _, kv := range buildBaselineStdioEnv() {
		if k, v, ok := strings.Cut(kv, "="); ok {
			envMap[k] = v
		}
	}
	var exactSecrets []string
	for _, rawKey := range srv.EnvFrom {
		envKey := strings.TrimSpace(rawKey)
		if envKey == "" {
			continue
		}
		if isBlockedMCPEnv(envKey, configuredSecretEnvs) {
			return nil, fmt.Sprintf("MCP server %q skipped: forbidden envFrom variable %q", sanitized, envKey)
		}
		val := resolveMCPUserSecret(envKey, cfg.APIKeys, profileNames)
		if val == "" {
			continue
		}
		if hasCRLFNUL(val) {
			return nil, fmt.Sprintf("MCP server %q skipped: envFrom variable %q contains CR/LF/NUL", sanitized, envKey)
		}
		envMap[envKey] = val
		if redact.IsSensitiveKey(envKey) && len(val) >= minExactSecretChars {
			exactSecrets = append(exactSecrets, val)
		}
	}

	if _, err := exec.LookPath(cmdPath); err != nil {
		return nil, fmt.Sprintf("MCP server %q skipped: command %q not found", sanitized, cmdPath)
	}

	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	envSlice := make([]string, 0, len(keys))
	for _, k := range keys {
		envSlice = append(envSlice, k+"="+envMap[k])
	}

	argsCopy := append([]string(nil), srv.Args...)
	return newStdioMCPToolset(stdioMCPConfig{
		name:         sanitized,
		preset:       preset,
		command:      cmdPath,
		args:         argsCopy,
		env:          envSlice,
		exactSecrets: exactSecrets,
		timeout:      timeout,
		scrubber:     scrubber,
	}), ""
}

type stdioMCPConfig struct {
	name         string
	preset       string
	command      string
	args         []string
	env          []string
	exactSecrets []string
	timeout      time.Duration
	scrubber     *redact.Scrubber
	now          func() time.Time
}

type stdioMCPToolset struct {
	cfg      stdioMCPConfig
	nextID   atomic.Int64
	mu       sync.Mutex
	closed   bool
	inited   bool
	lastFail time.Time
	proc     *stdioProc
	cached   []tool.Tool
	warnings []string
	scrubber *redact.Scrubber
	redactor *mcpSecretRedactor
	nowFn    func() time.Time
}

func newStdioMCPToolset(cfg stdioMCPConfig) *stdioMCPToolset {
	sc := cfg.scrubber
	if sc == nil {
		sc = redact.DefaultScrubber()
	}
	if cfg.timeout <= 0 {
		cfg.timeout = mcpCallTimeout
	}
	if cfg.timeout > 60*time.Second {
		cfg.timeout = 60 * time.Second
	}
	nowFn := cfg.now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &stdioMCPToolset{
		cfg:      cfg,
		scrubber: sc,
		redactor: newMCPSecretRedactor(sc, cfg.exactSecrets),
		nowFn:    nowFn,
	}
}

func (ts *stdioMCPToolset) Name() string {
	return "mcp-" + ts.cfg.name
}

func (ts *stdioMCPToolset) Warnings() []string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if len(ts.warnings) == 0 {
		return nil
	}
	out := make([]string, len(ts.warnings))
	copy(out, ts.warnings)
	return out
}

func (ts *stdioMCPToolset) recordWarningLocked(msg string) {
	w := scrubAndTruncateMCPWarning(msg, ts.redactor)
	if w != "" {
		ts.warnings = appendUniqueString(ts.warnings, w)
	}
}

func (ts *stdioMCPToolset) stderrTail() string {
	ts.mu.Lock()
	proc := ts.proc
	ts.mu.Unlock()
	if proc == nil {
		return ""
	}
	return proc.stderrRing.String()
}

func (ts *stdioMCPToolset) Close() error {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return nil
	}
	ts.closed = true
	proc := ts.proc
	ts.proc = nil
	ts.mu.Unlock()

	if proc != nil {
		proc.close()
	}
	return nil
}

// Tools lazily spawns the toolset-owned stdio MCP subprocess (never bound to discCtx or turnCtx),
// executes initialize + paginated tools/list, filters unconditionally to read-only tools, and
// caches a 30s cooldown on failure.
func (ts *stdioMCPToolset) Tools(ctx agent.ReadonlyContext) ([]tool.Tool, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	if ts.closed {
		return nil, nil
	}
	if ts.inited && ts.proc != nil && !ts.proc.isClosed() {
		return append([]tool.Tool(nil), ts.cached...), nil
	}
	if !ts.lastFail.IsZero() && ts.nowFn().Sub(ts.lastFail) < mcpDiscoveryCooldown {
		return nil, nil
	}

	if ts.proc != nil {
		ts.proc.close()
		ts.proc = nil
	}

	proc, err := startStdioProc(ts.cfg.command, ts.cfg.args, ts.cfg.env, ts.redactor)
	if err != nil {
		ts.lastFail = ts.nowFn()
		ts.recordWarningLocked(fmt.Sprintf("MCP server %q failed to start: %s", ts.cfg.name, err.Error()))
		return nil, nil
	}

	discTimeout := min(ts.cfg.timeout, mcpDiscoveryTimeout)
	discCtx, cancel := context.WithTimeout(ctx, discTimeout)
	defer cancel()

	if err := ts.initializeProcLocked(discCtx, proc); err != nil {
		tail := proc.stderrRing.String()
		proc.close()
		ts.lastFail = ts.nowFn()
		ts.recordWarningLocked(formatStdioFailure(ts.cfg.name, "initialize failed", err, tail))
		return nil, nil
	}
	listed, err := ts.listToolsProcLocked(discCtx, proc)
	if err != nil {
		tail := proc.stderrRing.String()
		proc.close()
		ts.lastFail = ts.nowFn()
		ts.recordWarningLocked(formatStdioFailure(ts.cfg.name, "tools/list failed", err, tail))
		return nil, nil
	}

	tools := make([]tool.Tool, 0, len(listed))
	seenExposed := make(map[string]struct{}, len(listed))
	for _, mt := range listed {
		if isUnsafeMCPToolForPreset(mt.Name, mt.Annotations, ts.cfg.preset) {
			continue
		}
		exposedName, ok := formatMCPToolName(ts.cfg.name, false, mt.Name)
		if !ok {
			continue
		}
		if _, dup := seenExposed[exposedName]; dup {
			ts.recordWarningLocked(fmt.Sprintf("MCP server %q: duplicate tool %q ignored", ts.cfg.name, exposedName))
			continue
		}
		seenExposed[exposedName] = struct{}{}

		cleanDesc := ts.redactor.ScrubString(mt.Description)
		var cleanSchema any
		if mt.InputSchema != nil {
			cleanSchema = deepScrubJSONSchema(mt.InputSchema, ts.scrubber, ts.redactor)
		}
		decl := &genai.FunctionDeclaration{
			Name:        exposedName,
			Description: cleanDesc,
		}
		if cleanSchema != nil {
			decl.ParametersJsonSchema = cleanSchema
		}
		tools = append(tools, &remoteMCPTool{
			name:        exposedName,
			remoteName:  mt.Name,
			preset:      ts.cfg.preset,
			description: cleanDesc,
			annotations: mt.Annotations,
			decl:        decl,
			caller:      ts,
		})
	}

	ts.proc = proc
	ts.cached = tools
	ts.inited = true
	ts.lastFail = time.Time{}
	return append([]tool.Tool(nil), ts.cached...), nil
}

func (ts *stdioMCPToolset) initializeProcLocked(ctx context.Context, proc *stdioProc) error {
	reqID := ts.nextID.Add(1)
	_, err := proc.roundTrip(ctx, reqID, "initialize", map[string]any{
		"protocolVersion": mcpProtocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo": map[string]any{
			"name":    "kais",
			"version": "0.2.0-dev",
		},
	})
	if err != nil {
		return err
	}
	proc.sendNotification("notifications/initialized", nil)
	return nil
}

func (ts *stdioMCPToolset) listToolsProcLocked(ctx context.Context, proc *stdioProc) ([]mcpListedTool, error) {
	var all []mcpListedTool
	cursor := ""
	seenCursors := make(map[string]struct{})
	for range maxMCPListPages {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		reqID := ts.nextID.Add(1)
		raw, err := proc.roundTrip(ctx, reqID, "tools/list", params)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools      []mcpListedTool `json:"tools"`
			NextCursor string          `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		next := strings.TrimSpace(res.NextCursor)
		if next == "" {
			break
		}
		if _, loop := seenCursors[next]; loop {
			break
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return all, nil
}

func (ts *stdioMCPToolset) callTool(ctx context.Context, remoteName string, args any) (map[string]any, error) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return nil, errors.New("MCP toolset closed")
	}
	proc := ts.proc
	ts.mu.Unlock()

	if proc == nil || proc.isClosed() {
		return nil, fmt.Errorf("MCP server %q process is not running", ts.cfg.name)
	}

	callCtx, cancel := context.WithTimeout(ctx, ts.cfg.timeout)
	defer cancel()

	cleanArgs := deepScrubValue(args, ts.scrubber, ts.redactor)
	if cleanArgs == nil {
		cleanArgs = map[string]any{}
	}

	reqID := ts.nextID.Add(1)
	raw, err := proc.roundTrip(callCtx, reqID, "tools/call", map[string]any{
		"name":      remoteName,
		"arguments": cleanArgs,
	})
	if err != nil {
		if proc.isClosed() {
			// Synchronously join close/reap (and drain stderr via doneCh) before clearing ts.proc
			// so Runtime.Close() cannot observe ts.proc == nil while child/grandchild PGID teardown
			// is still pending or uninitiated.
			proc.close()
			tail := proc.stderrRing.String()
			ts.mu.Lock()
			if ts.proc == proc {
				ts.proc = nil
				ts.inited = false
				ts.lastFail = ts.nowFn()
				ts.recordWarningLocked(formatStdioFailure(ts.cfg.name, "process exited", err, tail))
			}
			ts.mu.Unlock()
		}
		return nil, errors.New(scrubAndTruncateMCPError(err.Error(), ts.redactor))
	}
	return decodeMCPCallResult(raw, ts.redactor)
}

func formatStdioFailure(serverName, action string, err error, stderrTail string) string {
	msg := fmt.Sprintf("MCP server %q %s: %v", serverName, action, err)
	if stderrTail != "" {
		msg += " (stderr: " + stderrTail + ")"
	}
	return msg
}

type stdioReply struct {
	rpc mcpRPCResponse
	err error
}

type stdioProc struct {
	cmd        *exec.Cmd
	pid        int
	stdin      io.WriteCloser
	stdout     io.ReadCloser
	stderr     io.ReadCloser
	writeMu    sync.Mutex
	pendingMu  sync.Mutex
	pending    map[int64]chan stdioReply
	closed     bool
	readErr    error
	doneCh     chan struct{}
	stderrRing *scrubbedRingBuf
	redactor   *mcpSecretRedactor
	closeOnce  sync.Once
}

func startStdioProc(command string, args, env []string, redactor *mcpSecretRedactor) (*stdioProc, error) {
	//nolint:gosec // G204: operator-configured local stdio MCP binary validated without shell expansion.
	cmd := exec.Command(command, args...)
	configureStdioProcAttr(cmd)
	cmd.Env = env

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("create stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("create stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("create stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		_ = stderr.Close()
		// Never echo raw args in spawn error.
		return nil, fmt.Errorf("spawn %q: %w", command, err)
	}

	p := &stdioProc{
		cmd:        cmd,
		pid:        cmd.Process.Pid,
		stdin:      stdin,
		stdout:     stdout,
		stderr:     stderr,
		pending:    make(map[int64]chan stdioReply),
		doneCh:     make(chan struct{}),
		stderrRing: newScrubbedRingBuf(maxStdioStderrRingBytes),
		redactor:   redactor,
	}

	var pipesWG sync.WaitGroup
	pipesWG.Add(2)
	go func() {
		defer pipesWG.Done()
		p.drainStderr()
	}()
	go func() {
		defer pipesWG.Done()
		p.readStdout()
	}()
	// Single cmd.Wait() owner goroutine.
	go func() {
		pipesWG.Wait()
		_ = p.cmd.Wait()
		close(p.doneCh)
	}()

	return p, nil
}

func (p *stdioProc) isClosed() bool {
	p.pendingMu.Lock()
	defer p.pendingMu.Unlock()
	return p.closed
}

func (p *stdioProc) drainStderr() {
	br := bufio.NewReaderSize(p.stderr, 4096)
	for {
		line, err := readStderrLine(br)
		if len(line) > 0 {
			p.stderrRing.AppendLine(string(line), p.redactor)
		}
		if err != nil {
			return
		}
	}
}

func (p *stdioProc) readStdout() {
	br := bufio.NewReaderSize(p.stdout, 64*1024)
	for {
		line, err := readLineBounded(br)
		if err != nil {
			if errors.Is(err, errStdioLineTooLarge) {
				p.failAllPending(err)
				go p.close()
				return
			}
			termErr := err
			if errors.Is(err, io.EOF) {
				termErr = errors.New("stdio MCP subprocess exited unexpectedly")
			}
			if tail := p.stderrRing.String(); tail != "" {
				termErr = fmt.Errorf("%s (stderr: %s)", termErr.Error(), tail)
			}
			p.failAllPending(termErr)
			return
		}

		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		var rpc mcpRPCResponse
		if unmarshalErr := json.Unmarshal(trimmed, &rpc); unmarshalErr != nil {
			continue
		}

		hasID := hasNonNullJSONRPCID(rpc.ID)
		if rpc.Method != "" {
			if hasID {
				// Reject server-initiated JSON-RPC requests with -32601 Method Not Found.
				p.replyMethodNotFound(rpc.ID)
			}
			// Unsolicited notifications are ignored.
			continue
		}
		if !hasID {
			continue
		}

		id, ok := parseJSONRPCIntID(rpc.ID)
		if !ok {
			continue
		}
		p.pendingMu.Lock()
		ch, exists := p.pending[id]
		if exists {
			delete(p.pending, id)
		}
		p.pendingMu.Unlock()
		if exists {
			ch <- stdioReply{rpc: rpc}
		}
		// Unmatched/stale response IDs (e.g. after cancellation) are cleanly drained.
	}
}

func (p *stdioProc) failAllPending(err error) {
	p.pendingMu.Lock()
	if !p.closed {
		p.closed = true
		p.readErr = err
	}
	pending := p.pending
	p.pending = nil
	p.pendingMu.Unlock()

	for _, ch := range pending {
		ch <- stdioReply{err: err}
	}
}

func (p *stdioProc) writeFrame(v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	p.writeMu.Lock()
	defer p.writeMu.Unlock()
	if p.isClosed() {
		return errors.New("stdio MCP transport closed")
	}
	_, err = p.stdin.Write(b)
	return err
}

func (p *stdioProc) sendNotification(method string, params any) {
	msg := map[string]any{
		"jsonrpc": "2.0",
		"method":  method,
	}
	if params != nil {
		msg["params"] = params
	}
	_ = p.writeFrame(msg)
}

func (p *stdioProc) replyMethodNotFound(rawID json.RawMessage) {
	idCopy := append(json.RawMessage(nil), rawID...)
	_ = p.writeFrame(map[string]any{
		"jsonrpc": "2.0",
		"id":      idCopy,
		"error": map[string]any{
			"code":    -32601,
			"message": "method not found",
		},
	})
}

func (p *stdioProc) roundTrip(ctx context.Context, id int64, method string, params any) (json.RawMessage, error) {
	replyCh := make(chan stdioReply, 1)

	p.pendingMu.Lock()
	if p.closed {
		err := p.readErr
		p.pendingMu.Unlock()
		if err == nil {
			err = errors.New("stdio MCP transport closed")
		}
		return nil, err
	}
	p.pending[id] = replyCh
	p.pendingMu.Unlock()

	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"method":  method,
		"params":  params,
	}
	if err := p.writeFrame(payload); err != nil {
		p.pendingMu.Lock()
		delete(p.pending, id)
		p.pendingMu.Unlock()
		return nil, err
	}

	select {
	case rep := <-replyCh:
		if rep.err != nil {
			return nil, rep.err
		}
		if rep.rpc.Error != nil {
			return nil, fmt.Errorf("MCP error %d: %s", rep.rpc.Error.Code, scrubAndTruncateMCPError(rep.rpc.Error.Message, p.redactor))
		}
		return rep.rpc.Result, nil
	case <-ctx.Done():
		p.pendingMu.Lock()
		delete(p.pending, id)
		p.pendingMu.Unlock()
		// Best-effort non-blocking cancellation notification matching requestId.
		go func(reqID int64, reason string) {
			p.sendNotification("notifications/cancelled", map[string]any{
				"requestId": reqID,
				"reason":    reason,
			})
		}(id, ctx.Err().Error())
		return nil, ctx.Err()
	}
}

func (p *stdioProc) close() {
	p.closeOnce.Do(func() {
		p.failAllPending(errors.New("stdio MCP transport closed"))
		_ = p.stdin.Close()

		select {
		case <-p.doneCh:
		case <-time.After(stdioShutdownGrace):
			_ = signalStdioProcessGroup(p.pid, false)
			select {
			case <-p.doneCh:
			case <-time.After(stdioShutdownGrace):
				_ = signalStdioProcessGroup(p.pid, true)
				select {
				case <-p.doneCh:
				case <-time.After(2 * time.Second):
				}
			}
		}

		// Ensure any detached grandchildren lingering in the process group are also reaped.
		if isStdioProcessGroupAlive(p.pid) {
			_ = signalStdioProcessGroup(p.pid, false)
			if !waitProcessGroupGone(p.pid) {
				_ = signalStdioProcessGroup(p.pid, true)
				_ = waitProcessGroupGone(p.pid)
			}
		}
	})
}

func waitProcessGroupGone(pid int) bool {
	deadline := time.Now().Add(stdioShutdownGrace)
	for time.Now().Before(deadline) {
		if !isStdioProcessGroupAlive(pid) {
			return true
		}
		time.Sleep(15 * time.Millisecond)
	}
	return !isStdioProcessGroupAlive(pid)
}

func hasNonNullJSONRPCID(raw json.RawMessage) bool {
	trimmed := bytes.TrimSpace(raw)
	return len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null"))
}

func parseJSONRPCIntID(raw json.RawMessage) (int64, bool) {
	trimmed := bytes.TrimSpace(raw)
	var i int64
	if err := json.Unmarshal(trimmed, &i); err == nil {
		return i, true
	}
	var f float64
	if err := json.Unmarshal(trimmed, &f); err == nil && math.Trunc(f) == f {
		return int64(f), true
	}
	return 0, false
}

func readLineBounded(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		frag, err := r.ReadSlice('\n')
		if len(buf)+len(frag) > maxStdioStdoutLineBytes {
			return nil, errStdioLineTooLarge
		}
		buf = append(buf, frag...)
		if err == nil {
			return buf, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if len(buf) > 0 && errors.Is(err, io.EOF) {
			return buf, nil
		}
		return nil, err
	}
}

func readStderrLine(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	discarding := false
	for {
		frag, err := r.ReadSlice('\n')
		if !discarding {
			remaining := maxStdioStderrLineBytes - len(buf)
			if remaining > 0 {
				if len(frag) <= remaining {
					buf = append(buf, frag...)
				} else {
					buf = append(buf, frag[:remaining]...)
					discarding = true
				}
			} else {
				discarding = true
			}
		}
		if err == nil {
			return buf, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return buf, err
	}
}

type scrubbedRingBuf struct {
	mu    sync.Mutex
	limit int
	data  []byte
}

func newScrubbedRingBuf(limit int) *scrubbedRingBuf {
	return &scrubbedRingBuf{limit: limit}
}

func (b *scrubbedRingBuf) AppendLine(raw string, redactor *mcpSecretRedactor) {
	cleaned := strings.TrimRight(raw, "\r\n")
	if cleaned == "" {
		return
	}
	if redactor != nil {
		cleaned = redactor.ScrubString(cleaned)
	}
	line := cleaned + "\n"

	b.mu.Lock()
	defer b.mu.Unlock()
	if len(line) >= b.limit {
		cut := len(line) - b.limit
		for cut < len(line) && !utf8.RuneStart(line[cut]) {
			cut++
		}
		b.data = append(b.data[:0], line[cut:]...)
		return
	}
	b.data = append(b.data, line...)
	if len(b.data) > b.limit {
		drop := len(b.data) - b.limit
		for drop < len(b.data) && !utf8.RuneStart(b.data[drop]) {
			drop++
		}
		b.data = append(b.data[:0], b.data[drop:]...)
	}
}

func (b *scrubbedRingBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.TrimSpace(string(b.data))
}
