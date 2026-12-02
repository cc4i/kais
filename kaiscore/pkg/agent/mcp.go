package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolutils"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	mcpProtocolVersion   = "2025-03-26"
	mcpDiscoveryTimeout  = 5 * time.Second
	mcpCallTimeout       = 15 * time.Second
	maxMCPOutputBytes    = 32 * 1024
	maxMCPSSELineBytes   = 2 * 1024 * 1024
	devKnowledgeName     = "devknowledge"
	devKnowledgeEndpoint = "https://developerknowledge.googleapis.com/mcp"
)

func buildMCPToolsets(cfg RuntimeConfig, activeProfile engine.ModelProfile) []tool.Toolset {
	var sets []tool.Toolset

	dk := cfg.MCPConfig.DeveloperKnowledge
	if dk.Enabled && !cfg.Airgapped {
		endpoint := strings.TrimSpace(dk.Endpoint)
		if endpoint == "" {
			endpoint = devKnowledgeEndpoint
		}
		if apiKey := resolveDeveloperKnowledgeAPIKey(dk.APIKeyEnv, activeProfile, cfg.APIKeys); apiKey != "" {
			sets = append(sets, newStreamableMCPToolset(streamableMCPConfig{
				name:       devKnowledgeName,
				endpoint:   endpoint,
				headers:    map[string]string{"X-Goog-Api-Key": apiKey},
				readOnly:   true,
				httpClient: cfg.HTTPClient,
				scrubber:   cfg.Scrubber,
			}))
		}
	}

	for _, srv := range cfg.MCPConfig.Servers {
		name := sanitizeMCPIdentifier(srv.Name)
		ep := strings.TrimSpace(srv.URL)
		if name == "" || ep == "" {
			continue
		}
		if cfg.Airgapped && !isLocalOrPrivateEndpoint(ep) {
			continue
		}
		hdrs := make(map[string]string, len(srv.Headers)+2)
		for k, v := range srv.Headers {
			hdrs[k] = v
		}
		if apiKey := resolveSecretFromEnvOrMap(srv.APIKeyEnv, cfg.APIKeys); apiKey != "" {
			hName := strings.TrimSpace(srv.APIKeyHeader)
			if hName == "" {
				hName = "X-Goog-Api-Key"
			}
			hdrs[hName] = apiKey
		}
		if bearer := resolveSecretFromEnvOrMap(srv.BearerTokenEnv, cfg.APIKeys); bearer != "" {
			hdrs["Authorization"] = "Bearer " + bearer
		}
		sets = append(sets, newStreamableMCPToolset(streamableMCPConfig{
			name:       name,
			endpoint:   ep,
			headers:    hdrs,
			readOnly:   srv.ReadOnly,
			httpClient: cfg.HTTPClient,
			scrubber:   cfg.Scrubber,
		}))
	}

	return sets
}

func resolveDeveloperKnowledgeAPIKey(configuredEnv string, activeProfile engine.ModelProfile, overrides map[string]string) string {
	candidates := []string{
		strings.TrimSpace(configuredEnv),
		config.DefaultDeveloperKnowledgeAPIKeyEnv,
		"GOOGLE_API_KEY",
	}
	if activeProfile.Provider == engine.ProviderGemini || activeProfile.Provider == engine.ProviderGeminiDecision {
		candidates = append(candidates, strings.TrimSpace(activeProfile.APIKeyEnv), "GEMINI_API_KEY")
	}
	for _, env := range candidates {
		if v := resolveSecretFromEnvOrMap(env, overrides); v != "" {
			return v
		}
	}
	return ""
}

func resolveSecretFromEnvOrMap(key string, overrides map[string]string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if overrides != nil {
		if v := strings.TrimSpace(overrides[k]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(os.Getenv(k))
}

func isLocalOrPrivateEndpoint(rawURL string) bool {
	if isLocalURL(rawURL) {
		return true
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	h := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.IsLoopback() || addr.IsPrivate()
	}
	return strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".internal")
}

func sanitizeMCPIdentifier(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return strings.Trim(b.String(), "_")
}

func isUnsafeMCPToolName(name string) bool {
	n := strings.ToLower(name)
	for _, verb := range []string{"delete", "patch", "apply", "scale", "create", "update", "write", "exec", "remove", "put", "post"} {
		if strings.Contains(n, verb) {
			return true
		}
	}
	return false
}

type streamableMCPConfig struct {
	name       string
	endpoint   string
	headers    map[string]string
	readOnly   bool
	httpClient *http.Client
	scrubber   *redact.Scrubber
}

type streamableMCPToolset struct {
	cfg      streamableMCPConfig
	nextID   atomic.Int64
	mu       sync.Mutex
	inited   bool
	sessID   string
	cached   []tool.Tool
	scrubber *redact.Scrubber
}

func newStreamableMCPToolset(cfg streamableMCPConfig) *streamableMCPToolset {
	sc := cfg.scrubber
	if sc == nil {
		sc = redact.DefaultScrubber()
	}
	if cfg.httpClient == nil {
		cfg.httpClient = &http.Client{Timeout: mcpCallTimeout}
	}
	return &streamableMCPToolset{cfg: cfg, scrubber: sc}
}

func (ts *streamableMCPToolset) Name() string {
	return "mcp-" + ts.cfg.name
}

// Tools lazily discovers read-only tools from the remote Streamable HTTP MCP server.
// Any transport, auth, or timeout failure degrades gracefully by returning zero tools.
func (ts *streamableMCPToolset) Tools(ctx agent.ReadonlyContext) ([]tool.Tool, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	if ts.inited {
		return append([]tool.Tool(nil), ts.cached...), nil
	}

	discCtx, cancel := context.WithTimeout(ctx, mcpDiscoveryTimeout)
	defer cancel()

	if err := ts.initializeLocked(discCtx); err != nil {
		return nil, nil
	}
	listed, err := ts.listToolsLocked(discCtx)
	if err != nil {
		return nil, nil
	}

	tools := make([]tool.Tool, 0, len(listed))
	for _, mt := range listed {
		if mt.Name == "" || (ts.cfg.readOnly && isUnsafeMCPToolName(mt.Name)) {
			continue
		}
		exposedName := ts.cfg.name + "_" + sanitizeMCPIdentifier(mt.Name)
		decl := &genai.FunctionDeclaration{
			Name:        exposedName,
			Description: mt.Description,
		}
		if mt.InputSchema != nil {
			decl.ParametersJsonSchema = mt.InputSchema
		}
		tools = append(tools, &remoteMCPTool{
			name:        exposedName,
			remoteName:  mt.Name,
			description: mt.Description,
			decl:        decl,
			client:      ts,
		})
	}
	ts.cached = tools
	ts.inited = true
	return append([]tool.Tool(nil), ts.cached...), nil
}

type mcpListedTool struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	InputSchema any    `json:"inputSchema"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      any             `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func (ts *streamableMCPToolset) initializeLocked(ctx context.Context) error {
	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      ts.nextID.Add(1),
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo": map[string]any{
				"name":    "kais",
				"version": "0.2.0-dev",
			},
		},
	}
	_, sessID, err := ts.postJSONRPC(ctx, reqBody, "")
	if err != nil {
		return err
	}
	if sessID != "" {
		ts.sessID = sessID
	}
	// Send initialized notification best-effort; Streamable HTTP allows empty 202/204/405.
	_, _, _ = ts.postJSONRPC(ctx, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	}, ts.sessID)
	return nil
}

func (ts *streamableMCPToolset) listToolsLocked(ctx context.Context) ([]mcpListedTool, error) {
	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      ts.nextID.Add(1),
		"method":  "tools/list",
		"params":  map[string]any{},
	}
	raw, _, err := ts.postJSONRPC(ctx, reqBody, ts.sessID)
	if err != nil {
		return nil, err
	}
	var res struct {
		Tools []mcpListedTool `json:"tools"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, err
	}
	return res.Tools, nil
}

func (ts *streamableMCPToolset) callTool(ctx context.Context, remoteName string, args any) (map[string]any, error) {
	callCtx, cancel := context.WithTimeout(ctx, mcpCallTimeout)
	defer cancel()

	ts.mu.Lock()
	sessID := ts.sessID
	ts.mu.Unlock()

	if args == nil {
		args = map[string]any{}
	}
	raw, _, err := ts.postJSONRPC(callCtx, map[string]any{
		"jsonrpc": "2.0",
		"id":      ts.nextID.Add(1),
		"method":  "tools/call",
		"params": map[string]any{
			"name":      remoteName,
			"arguments": args,
		},
	}, sessID)
	if err != nil {
		return nil, err
	}

	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent any  `json:"structuredContent"`
		IsError           bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("decode MCP tools/call result: %w", err)
	}

	var parts []string
	for _, c := range res.Content {
		if strings.TrimSpace(c.Text) != "" {
			parts = append(parts, c.Text)
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" && res.StructuredContent != nil {
		if b, mErr := json.Marshal(res.StructuredContent); mErr == nil {
			text = string(b)
		}
	}
	text = ts.scrubber.ScrubText(text)
	if len(text) > maxMCPOutputBytes {
		text = text[:maxMCPOutputBytes] + "\n...[truncated]..."
	}
	if res.IsError {
		if text == "" {
			text = "MCP tool returned an error"
		}
		return nil, errors.New(text)
	}
	return map[string]any{"output": text}, nil
}

func (ts *streamableMCPToolset) postJSONRPC(ctx context.Context, payload map[string]any, sessID string) (json.RawMessage, string, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.cfg.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	if sessID != "" {
		req.Header.Set("MCP-Session-Id", sessID)
	}
	for k, v := range ts.cfg.headers {
		req.Header.Set(k, v)
	}

	resp, err := ts.cfg.httpClient.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()

	respSessID := strings.TrimSpace(resp.Header.Get("MCP-Session-Id"))
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusAccepted {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, respSessID, nil
	}
	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return nil, respSessID, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, respSessID, fmt.Errorf("MCP HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(rawResp)))
	}

	rpcBytes := rawResp
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		extracted, sseErr := extractLastSSEData(rawResp)
		if sseErr != nil {
			return nil, respSessID, sseErr
		}
		rpcBytes = extracted
	}
	if len(bytes.TrimSpace(rpcBytes)) == 0 {
		return nil, respSessID, nil
	}

	var rpc mcpRPCResponse
	if err := json.Unmarshal(rpcBytes, &rpc); err != nil {
		return nil, respSessID, fmt.Errorf("parse MCP JSON-RPC response: %w", err)
	}
	if rpc.Error != nil {
		return nil, respSessID, fmt.Errorf("MCP error %d: %s", rpc.Error.Code, rpc.Error.Message)
	}
	return rpc.Result, respSessID, nil
}

func extractLastSSEData(raw []byte) ([]byte, error) {
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	scanner.Buffer(make([]byte, 0, 64*1024), maxMCPSSELineBytes)
	var lastEvent []byte
	var cur []string
	flush := func() {
		if len(cur) > 0 {
			joined := strings.TrimSpace(strings.Join(cur, "\n"))
			if joined != "" && strings.HasPrefix(joined, "{") {
				lastEvent = []byte(joined)
			}
			cur = nil
		}
	}
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			flush()
			continue
		}
		if after, ok := strings.CutPrefix(line, "data:"); ok {
			cur = append(cur, strings.TrimSpace(after))
		}
	}
	flush()
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(lastEvent) == 0 {
		return nil, errors.New("empty SSE payload from MCP server")
	}
	return lastEvent, nil
}

type remoteMCPTool struct {
	name        string
	remoteName  string
	description string
	decl        *genai.FunctionDeclaration
	client      *streamableMCPToolset
}

func (t *remoteMCPTool) Name() string        { return t.name }
func (t *remoteMCPTool) Description() string { return t.description }
func (t *remoteMCPTool) IsLongRunning() bool { return false }

func (t *remoteMCPTool) ProcessRequest(_ agent.Context, req *model.LLMRequest) error {
	return toolutils.PackTool(req, t)
}

func (t *remoteMCPTool) Declaration() *genai.FunctionDeclaration {
	return t.decl
}

func (t *remoteMCPTool) Run(ctx agent.Context, args any) (map[string]any, error) {
	return t.client.callTool(ctx, t.remoteName, args)
}
