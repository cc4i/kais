package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type stubTool struct {
	name string
}

func (s stubTool) Name() string                                              { return s.name }
func (s stubTool) Description() string                                       { return "stub" }
func (s stubTool) IsLongRunning() bool                                       { return false }
func (s stubTool) ProcessRequest(_ agent.Context, _ *model.LLMRequest) error { return nil }
func (s stubTool) Declaration() *genai.FunctionDeclaration {
	return &genai.FunctionDeclaration{Name: s.name}
}

type stubMCPMetaTool struct {
	stubTool
	remote string
	ann    *mcpToolAnnotations
}

func (s stubMCPMetaTool) mcpRemoteName() string               { return s.remote }
func (s stubMCPMetaTool) mcpAnnotations() *mcpToolAnnotations { return s.ann }

func boolPtr(v bool) *bool { return &v }

func TestBeforeToolCallbackEnforcesMCPReadOnlyAcrossTruncationAndPreservesBuiltins(t *testing.T) {
	t.Parallel()

	// Verify deterministic 64-char truncation and devknowledge_/mcp_ namespacing.
	dkName, ok := formatMCPToolName("devknowledge", true, "search_documents")
	if !ok || dkName != "devknowledge_search_documents" {
		t.Fatalf("devknowledge name = (%q, %v), want (devknowledge_search_documents, true)", dkName, ok)
	}
	userName, ok := formatMCPToolName("argocd-sync", false, "get_autoscaler_metrics")
	if !ok || userName != "mcp_argocd-sync__get_autoscaler_metrics" {
		t.Fatalf("user MCP name = (%q, %v), want (mcp_argocd-sync__get_autoscaler_metrics, true)", userName, ok)
	}
	longRemote := strings.Repeat("readonly_segment_", 4) + "delete_series"
	truncName, ok := formatMCPToolName("prom", false, longRemote)
	if !ok || len(truncName) != 64 || strings.Contains(truncName, "delete") {
		t.Fatalf("expected 64-char truncated name hiding trailing delete, got (%q, len=%d, ok=%v)", truncName, len(truncName), ok)
	}
	truncDK, ok := formatMCPToolName("devknowledge", true, strings.Repeat("doc_segment_", 6)+"tail")
	if !ok || len(truncDK) != 64 {
		t.Fatalf("expected 64-char uniform cap on devknowledge, got (%q, len=%d, ok=%v)", truncDK, len(truncDK), ok)
	}
	if _, ok := formatMCPToolName("prom", false, "d\u200belete"); ok {
		t.Fatalf("non-ASCII zero-width remote tool name must be rejected")
	}
	if _, ok := formatMCPToolName("prom", false, "___"); ok {
		t.Fatalf("empty-sanitizing remote tool name must be rejected")
	}

	// Build CallbackGuard with auto-safe mode (most permissive mode) to verify MCP guard is unconditional.
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	gateAuto := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyAutoSafe}, false, policy.NewAuditStore(auditPath))
	guardAuto := newCallbackGuard(redact.DefaultScrubber(), gateAuto, &sessionContext{clusterCtx: "prod-gke"})
	beforeAuto := guardAuto.BeforeToolCallback()

	// Unsafe MCP tools must ALL be denied unconditionally even in auto-safe mode.
	unsafeTools := []struct {
		label string
		tool  stubMCPMetaTool
	}{
		{"truncated trailing delete", stubMCPMetaTool{stubTool: stubTool{name: truncName}, remote: longRemote}},
		{"camelCase deleteSeries", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__deleteseries"}, remote: "deleteSeries"}},
		{"acronym HTTPPost", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__httppost"}, remote: "HTTPPost"}},
		{"digit boundary v1delete", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__v1delete"}, remote: "v1delete"}},
		{"argocd sync_application", stubMCPMetaTool{stubTool: stubTool{name: "mcp_argo__sync_application"}, remote: "sync_application"}},
		{"pagerduty acknowledge_incident", stubMCPMetaTool{stubTool: stubTool{name: "mcp_pd__acknowledge_incident"}, remote: "acknowledge_incident"}},
		{"alertmanager create_silence", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__create_silence"}, remote: "create_silence"}},
		{"zero-width unicode d\\u200belete", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__d_elete"}, remote: "d\u200belete"}},
		{"destructiveHint=true overrides safe name", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__get_status"}, remote: "get_status", ann: &mcpToolAnnotations{DestructiveHint: boolPtr(true)}}},
		{"readOnlyHint=false overrides safe name", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__get_status"}, remote: "get_status", ann: &mcpToolAnnotations{ReadOnlyHint: boolPtr(false)}}},
		{"readOnlyHint=true never overrides unsafe verb", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__delete_series"}, remote: "delete_series", ann: &mcpToolAnnotations{ReadOnlyHint: boolPtr(true)}}},
	}
	for _, tc := range unsafeTools {
		t.Run("deny_"+tc.label, func(t *testing.T) {
			t.Parallel()
			_, err := beforeAuto(nil, tc.tool, nil)
			var denied *policy.DeniedError
			if !errors.As(err, &denied) {
				t.Fatalf("expected *policy.DeniedError for %s, got %T (%v)", tc.label, err, err)
			}
		})
	}

	// Fallback non-mcpToolMeta check: denies unsafe tool segment, ignores verb in server name.
	if _, err := beforeAuto(nil, stubTool{name: "mcp_prom__delete_series"}, nil); !errors.As(err, new(*policy.DeniedError)) {
		t.Fatalf("expected fallback MCP guard to deny mcp_prom__delete_series, got %v", err)
	}
	if _, err := beforeAuto(nil, stubTool{name: "mcp_argocd-sync__get_autoscaler_metrics"}, nil); err != nil {
		t.Fatalf("fallback MCP guard must not tokenize server segment or match scale inside autoscaler: %v", err)
	}

	// Safe read-only MCP tools on verb-named servers MUST pass.
	safeMCP := []stubMCPMetaTool{
		{stubTool: stubTool{name: "mcp_argocd-sync__query_range"}, remote: "query_range"},
		{stubTool: stubTool{name: "mcp_k8s-deploy__get_output"}, remote: "get_output"},
		{stubTool: stubTool{name: "mcp_argocd-sync__compute_metrics"}, remote: "compute_metrics"},
		{stubTool: stubTool{name: "mcp_argocd-sync__get_autoscaler_metrics"}, remote: "get_autoscaler_metrics"},
	}
	for _, st := range safeMCP {
		if _, err := beforeAuto(nil, st, nil); err != nil {
			t.Fatalf("expected safe MCP tool %s (%s) to pass, got %v", st.name, st.remote, err)
		}
	}

	// Built-in K8s tools keep existing behavior: run_upgrade_check allowed in observe; propose_resource_patch denied in observe & allowed in propose.
	gateObs := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "obs.jsonl")))
	guardObs := newCallbackGuard(redact.DefaultScrubber(), gateObs, &sessionContext{clusterCtx: "prod-gke"})
	beforeObs := guardObs.BeforeToolCallback()
	if _, err := beforeObs(nil, stubTool{name: "run_upgrade_check"}, nil); err != nil {
		t.Fatalf("built-in run_upgrade_check must remain allowed in observe mode: %v", err)
	}
	if _, err := beforeObs(nil, stubTool{name: "propose_resource_patch"}, nil); !errors.As(err, new(*policy.DeniedError)) {
		t.Fatalf("built-in propose_resource_patch must remain denied in observe mode, got %v", err)
	}
	gateProp := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "prop.jsonl")))
	guardProp := newCallbackGuard(redact.DefaultScrubber(), gateProp, &sessionContext{clusterCtx: "prod-gke"})
	if _, err := guardProp.BeforeToolCallback()(nil, stubTool{name: "propose_resource_patch"}, nil); err != nil {
		t.Fatalf("built-in propose_resource_patch must remain allowed in propose mode: %v", err)
	}
}

func TestMCPScrubsShortSecretsNestedArgsMetadataWarningsAndErrors(t *testing.T) {
	t.Parallel()

	sc := redact.DefaultScrubber()
	const shortPDToken = "u+9xK2mPq7rT4vW8yZ1a" //nolint:gosec // synthetic test secret below high-entropy threshold

	redactor := newMCPSecretRedactor(sc, []string{shortPDToken, "tiny"})
	if got := redactor.ScrubString("token=" + shortPDToken + " raw " + shortPDToken + " tiny"); strings.Contains(got, shortPDToken) || !strings.Contains(got, "tiny") {
		t.Fatalf("exact redactor failed (must scrub >=6 char secret and leave <6 char untouched): %q", got)
	}

	// Prefix bypass closed on <REDACTED> and scalar bool/numbers preserved under IsSensitiveKey.
	args := map[string]any{ //nolint:gosec // synthetic credential payload verifying deepScrubValue
		"password":     "<REDACTED> leaked_after_prefix",
		"dryRunPassed": true,
		"tokenCount":   42,
		"rawBytes":     []byte("bearer=" + shortPDToken),
		"secretBytes":  []byte("short_raw_key"),
		"credentials": map[string]any{
			"enabled": true,
			"nested":  "my_short_nested_pw",
			"list":    []any{"item_secret_1", 7},
		},
		"Authorization: Bearer ghp_1234567890abcdefghijklmnopqrstuvwx": "key-leak-check",
		"cliFlag": "--tls-key=super_inline_tls_val",
	}
	cloned := deepScrubValue(args, sc, redactor).(map[string]any)
	// Original map must not be mutated by deepScrubValue.
	if args["password"] != "<REDACTED> leaked_after_prefix" {
		t.Fatalf("deepScrubValue mutated caller args map")
	}
	if cloned["dryRunPassed"] != true || cloned["tokenCount"] != 42 {
		t.Fatalf("scalar bool/number under sensitive key must be preserved: %+v", cloned)
	}
	if cloned["password"] != redactedValue {
		t.Fatalf("<REDACTED> prefix bypass not closed: got %q", cloned["password"])
	}
	creds := cloned["credentials"].(map[string]any)
	if creds["enabled"] != true || creds["nested"] != redactedValue {
		t.Fatalf("nested map under sensitive key not properly scrubbed: %+v", creds)
	}
	if list := creds["list"].([]any); list[0] != redactedValue || list[1] != 7 {
		t.Fatalf("nested slice under sensitive key not properly scrubbed: %+v", list)
	}
	for k, v := range cloned {
		if strings.Contains(k, "ghp_1234567890abcdefghijklmnopqrstuvwx") {
			t.Fatalf("map key leaked secret: %q", k)
		}
		if s, ok := v.(string); ok && (strings.Contains(s, "super_inline_tls_val") || strings.Contains(s, shortPDToken)) {
			t.Fatalf("value under %q leaked secret: %q", k, s)
		}
		if b, ok := v.([]byte); ok && (strings.Contains(string(b), shortPDToken) || strings.Contains(string(b), "short_raw_key")) {
			t.Fatalf("[]byte under %q leaked secret: %q", k, string(b))
		}
	}

	// Scrub-before-truncate UTF-8 safety: secret at boundary must be scrubbed before truncation and never split multi-byte rune.
	prefix := strings.Repeat("é", 12) // 24 bytes of 2-byte UTF-8 runes
	rawLong := prefix + " bearer=" + shortPDToken + " " + strings.Repeat("a", 600)
	scrubbedErr := scrubAndTruncateMCPError(rawLong, redactor)
	if strings.Contains(scrubbedErr, shortPDToken) {
		t.Fatalf("scrubAndTruncateMCPError leaked secret: %q", scrubbedErr)
	}
	if len(scrubbedErr) > maxMCPErrorBytes {
		t.Fatalf("scrubAndTruncateMCPError exceeded %d bytes: %d", maxMCPErrorBytes, len(scrubbedErr))
	}

	// AfterToolCallback must scrub returned error as well as audit record.
	auditPath := filepath.Join(t.TempDir(), "after-audit.jsonl")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(auditPath))
	guard := newCallbackGuard(sc, gate, &sessionContext{clusterCtx: "prod-gke"})
	after := guard.AfterToolCallback()
	_, returnedErr := after(nil, stubTool{name: "mcp_pd__list_incidents"}, nil, nil, errors.New("upstream failed: auth=leaked_inline_err_secret Bearer ghp_1234567890abcdefghijklmnopqrstuvwx"))
	if returnedErr == nil || strings.Contains(returnedErr.Error(), "leaked_inline_err_secret") || strings.Contains(returnedErr.Error(), "ghp_1234567890abcdefghijklmnopqrstuvwx") {
		t.Fatalf("AfterToolCallback leaked secret in returned error: %v", returnedErr)
	}

	// scrubViewSpec must scrub ViewSpec.Warnings too.
	vs := &engine.ViewSpec{
		Kind:     engine.ViewDynamicTable,
		Title:    "Test",
		Tier:     engine.TierSystem2Deep,
		Warnings: []string{"MCP failed: token=leaked_warning_tok_999"},
	}
	scrubViewSpec(vs, sc)
	if len(vs.Warnings) != 1 || strings.Contains(vs.Warnings[0], "leaked_warning_tok_999") {
		t.Fatalf("scrubViewSpec leaked secret in Warnings: %#v", vs.Warnings)
	}

	// End-to-end HTTP tools/list metadata + tools/call response/error scrub-before-truncate with short PagerDuty secret.
	var lastReceivedArgs map[string]any
	var argsMu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		switch method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": mcpProtocolVersion},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "list_incidents",
							"description": "Query PD incidents using key " + shortPDToken + " or auth=inline_desc_secret",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"query": map[string]any{"type": "string", "description": "secret=" + shortPDToken},
								},
							},
						},
					},
				},
			})
		case "tools/call":
			params, _ := rpc["params"].(map[string]any)
			argsMu.Lock()
			lastReceivedArgs, _ = params["arguments"].(map[string]any)
			argsMu.Unlock()
			if q, _ := lastReceivedArgs["query"].(string); q == "trigger-error" {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte("upstream fail with token " + shortPDToken + " " + strings.Repeat("x", 800)))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{
					"content": []any{map[string]any{
						"type": "text",
						"text": strings.Repeat("a", maxMCPOutputBytes-10) + " " + shortPDToken + " tail",
					}},
				},
			})
		}
	}))
	defer srv.Close()

	ts := newStreamableMCPToolset(streamableMCPConfig{
		name:         "pd",
		endpoint:     srv.URL,
		headers:      map[string]string{"Authorization": "Token token=" + shortPDToken},
		exactSecrets: []string{shortPDToken},
		timeout:      5 * time.Second,
		scrubber:     sc,
	})
	defer func() { _ = ts.Close() }()

	tools, err := ts.Tools(readonlyCtx{Context: context.Background()})
	if err != nil || len(tools) != 1 {
		t.Fatalf("Tools() = (%d tools, %v), want 1 tool", len(tools), err)
	}
	if strings.Contains(tools[0].Description(), shortPDToken) || strings.Contains(tools[0].Description(), "inline_desc_secret") {
		t.Fatalf("tools/list Description leaked secret: %q", tools[0].Description())
	}
	declJSON, _ := json.Marshal(tools[0].(*remoteMCPTool).Declaration())
	if strings.Contains(string(declJSON), shortPDToken) {
		t.Fatalf("tools/list InputSchema leaked secret: %s", declJSON)
	}

	out, err := ts.callTool(context.Background(), "list_incidents", map[string]any{ //nolint:gosec // synthetic credential args verifying outbound redaction
		"query":    "check " + shortPDToken,
		"password": "nested_arg_secret",
	})
	if err != nil {
		t.Fatalf("callTool unexpected error: %v", err)
	}
	argsMu.Lock()
	sentRaw, _ := json.Marshal(lastReceivedArgs)
	argsMu.Unlock()
	if strings.Contains(string(sentRaw), shortPDToken) || strings.Contains(string(sentRaw), "nested_arg_secret") {
		t.Fatalf("outbound MCP tool args leaked secret: %s", sentRaw)
	}
	if outStr, _ := out["output"].(string); strings.Contains(outStr, shortPDToken) {
		t.Fatalf("MCP tool output leaked short secret across 32 KiB boundary: %q", outStr[max(0, len(outStr)-120):])
	}

	_, callErr := ts.callTool(context.Background(), "list_incidents", map[string]any{"query": "trigger-error"})
	if callErr == nil || strings.Contains(callErr.Error(), shortPDToken) || len(callErr.Error()) > maxMCPErrorBytes {
		t.Fatalf("MCP HTTP error must be scrubbed and <= %d bytes, got: %v", maxMCPErrorBytes, callErr)
	}
}

type readonlyCtx struct{ context.Context }

func (readonlyCtx) InvocationID() string                 { return "inv-test" }
func (readonlyCtx) AgentName() string                    { return "kais_sre_agent" }
func (readonlyCtx) UserContent() *genai.Content          { return nil }
func (readonlyCtx) ReadonlyState() session.ReadonlyState { return nil }
func (readonlyCtx) UserID() string                       { return "sre" }
func (readonlyCtx) AppName() string                      { return "kais" }
func (readonlyCtx) SessionID() string                    { return "sess-test" }
func (readonlyCtx) Branch() string                       { return "" }

func TestHTTPMCPClonedClientRedirectsSession404SSEAndDiscoveryCooldown(t *testing.T) {
	t.Parallel()

	// 1. Cloned *http.Client supports timeoutSeconds > base.Timeout (50ms -> 2s, 150ms handler) without mutating base client,
	//    and timeoutSeconds=45 sets context deadline > 30s.
	baseTr := http.DefaultTransport.(*http.Transport).Clone()
	baseClient := &http.Client{Timeout: 50 * time.Millisecond, Transport: baseTr}

	var (
		mu             sync.Mutex
		initCount      int
		callCount      int
		deleteReceived atomic.Bool
		deleteSessID   atomic.Value
		seenDeadlines  []time.Duration
	)
	var mainSrv *httptest.Server
	otherSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer otherSrv.Close()

	mainSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/redirect-cross" {
			http.Redirect(w, r, otherSrv.URL+"/mcp", http.StatusTemporaryRedirect)
			return
		}
		if r.URL.Path == "/redirect-same" {
			http.Redirect(w, r, mainSrv.URL+"/mcp", http.StatusTemporaryRedirect)
			return
		}
		if r.Method == http.MethodDelete {
			deleteReceived.Store(true)
			deleteSessID.Store(r.Header.Get("MCP-Session-Id"))
			w.WriteHeader(http.StatusNoContent)
			return
		}

		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		switch method {
		case "initialize":
			mu.Lock()
			initCount++
			sess := fmt.Sprintf("sess-%d", initCount)
			mu.Unlock()
			w.Header().Set("MCP-Session-Id", sess)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": mcpProtocolVersion},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			params, _ := rpc["params"].(map[string]any)
			cursor, _ := params["cursor"].(string)
			w.Header().Set("Content-Type", "application/json")
			if cursor == "" {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc["id"],
					"result": map[string]any{
						"tools":      []any{map[string]any{"name": "query_range", "description": "PromQL range"}},
						"nextCursor": "page-2",
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{"name": "query_range", "description": "Duplicate ignored"},
						map[string]any{"name": "list_alerts", "description": "Alerts"},
					},
				},
			})
		case "tools/call":
			time.Sleep(150 * time.Millisecond) // exceeds baseClient 50ms timeout; must succeed on cloned client!
			mu.Lock()
			callCount++
			n := callCount
			mu.Unlock()
			if n == 1 && r.Header.Get("MCP-Session-Id") == "sess-1" {
				// Expire session on first call -> client must re-init once to sess-2 and retry!
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("session expired"))
				return
			}
			// Respond via SSE with an unsolicited notification BEFORE and AFTER the matching id response!
			flusher, _ := w.(http.Flusher)
			w.Header().Set("Content-Type", "text/event-stream")
			notif, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/progress", "params": map[string]any{"progress": 1}})
			match, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{"content": []any{map[string]any{"type": "text", "text": "recovered-on-" + r.Header.Get("MCP-Session-Id")}}},
			})
			trailing, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "notifications/message", "params": map[string]any{"data": "trailing"}})
			_, _ = fmt.Fprintf(w, "data: %s\n\ndata: %s\n\ndata: %s\n\n", notif, match, trailing)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer mainSrv.Close()

	// Same-origin redirect works, paginated discovery returns 2 unique tools + 1 duplicate warning.
	ts := newStreamableMCPToolset(streamableMCPConfig{
		name:       "prom",
		endpoint:   mainSrv.URL + "/redirect-same",
		timeout:    2 * time.Second,
		httpClient: baseClient,
		scrubber:   redact.DefaultScrubber(),
	})
	tools, err := ts.Tools(readonlyCtx{Context: context.Background()})
	if err != nil || len(tools) != 2 {
		t.Fatalf("paginated same-origin discovery = (%d tools, %v), want 2 tools", len(tools), err)
	}
	if len(ts.Warnings()) == 0 {
		t.Errorf("expected duplicate tool name warning from paginated list")
	}

	// Call exceeds baseClient 50ms timeout, hits 404 session expiry, re-inits to sess-2, and parses SSE by exact JSON-RPC id.
	res, err := ts.callTool(context.Background(), "query_range", map[string]any{"query": "up"})
	if err != nil {
		t.Fatalf("callTool after 404 recovery failed: %v", err)
	}
	if got, _ := res["output"].(string); got != "recovered-on-sess-2" {
		t.Fatalf("callTool output = %q, want recovered-on-sess-2", got)
	}
	if baseClient.Timeout != 50*time.Millisecond || baseClient.CheckRedirect != nil {
		t.Fatalf("baseClient was mutated: Timeout=%v CheckRedirect=%v", baseClient.Timeout, baseClient.CheckRedirect != nil)
	}

	// Verify Close() sends best-effort DELETE with active MCP-Session-Id.
	if err := ts.Close(); err != nil {
		t.Fatalf("Close(): %v", err)
	}
	if !deleteReceived.Load() || deleteSessID.Load() != "sess-2" {
		t.Fatalf("expected DELETE with MCP-Session-Id=sess-2 on Close, got received=%v sess=%v", deleteReceived.Load(), deleteSessID.Load())
	}

	// Verify timeoutSeconds=45 produces a context deadline > 30s on cloned client.
	deadlineRT := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if dl, ok := req.Context().Deadline(); ok {
			mu.Lock()
			seenDeadlines = append(seenDeadlines, time.Until(dl))
			mu.Unlock()
		}
		return nil, errors.New("stop-after-inspect")
	})
	ts45 := newStreamableMCPToolset(streamableMCPConfig{
		name:       "slow-prom",
		endpoint:   "http://127.0.0.1:19999/mcp",
		timeout:    45 * time.Second,
		httpClient: &http.Client{Timeout: 30 * time.Second, Transport: deadlineRT},
		scrubber:   redact.DefaultScrubber(),
	})
	_, _ = ts45.callTool(context.Background(), "query_range", nil)
	mu.Lock()
	gotDeadlines := append([]time.Duration(nil), seenDeadlines...)
	mu.Unlock()
	if len(gotDeadlines) == 0 || gotDeadlines[0] <= 30*time.Second {
		t.Fatalf("expected timeoutSeconds=45 call deadline > 30s, got %v", gotDeadlines)
	}

	// 2. Cross-origin redirect MUST be blocked.
	tsCross := newStreamableMCPToolset(streamableMCPConfig{
		name:     "cross",
		endpoint: mainSrv.URL + "/redirect-cross",
		timeout:  2 * time.Second,
		scrubber: redact.DefaultScrubber(),
	})
	defer func() { _ = tsCross.Close() }()
	crossTools, _ := tsCross.Tools(readonlyCtx{Context: context.Background()})
	if len(crossTools) != 0 || len(tsCross.Warnings()) == 0 {
		t.Fatalf("expected cross-origin redirect to be blocked with warning, tools=%d warnings=%v", len(crossTools), tsCross.Warnings())
	}

	// 3. Dial-time IP guard blocks cloud metadata ALWAYS and public IPs under airgapped=true.
	if err := checkMCPDialIP(netip.MustParseAddr("169.254.169.254"), false); err == nil {
		t.Errorf("expected cloud metadata IPv4 blocked even when airgapped=false")
	}
	if err := checkMCPDialIP(netip.MustParseAddr("fd00:ec2::254"), false); err == nil {
		t.Errorf("expected AWS IPv6 metadata blocked even when airgapped=false")
	}
	if err := checkMCPDialIP(netip.MustParseAddr("93.184.216.34"), true); err == nil {
		t.Errorf("expected public IP blocked under airgapped=true")
	}
	if err := checkMCPDialIP(netip.MustParseAddr("127.0.0.1"), true); err != nil {
		t.Errorf("expected loopback allowed under airgapped=true, got %v", err)
	}
	if err := checkMCPDialIP(netip.MustParseAddr("10.1.2.3"), true); err != nil {
		t.Errorf("expected RFC1918 private IP allowed under airgapped=true, got %v", err)
	}

	// 4. Failed discovery caches 30s cooldown using injectable now clock.
	var failHits atomic.Int32
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		failHits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()

	nowTime := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	tsCool := newStreamableMCPToolset(streamableMCPConfig{
		name:     "flaky",
		endpoint: failSrv.URL,
		timeout:  2 * time.Second,
		scrubber: redact.DefaultScrubber(),
		now:      func() time.Time { return nowTime },
	})
	defer func() { _ = tsCool.Close() }()

	_, _ = tsCool.Tools(readonlyCtx{Context: context.Background()})
	if failHits.Load() != 1 {
		t.Fatalf("first failed discovery hits = %d, want 1", failHits.Load())
	}
	nowTime = nowTime.Add(10 * time.Second)
	_, _ = tsCool.Tools(readonlyCtx{Context: context.Background()})
	if failHits.Load() != 1 {
		t.Fatalf("discovery within 30s cooldown must not retry; hits = %d, want 1", failHits.Load())
	}
	nowTime = nowTime.Add(21 * time.Second)
	_, _ = tsCool.Tools(readonlyCtx{Context: context.Background()})
	if failHits.Load() != 2 {
		t.Fatalf("discovery after 30s cooldown should retry once; hits = %d, want 2", failHits.Load())
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAgentHTTPMCPCredentialDenylistAndAPIKeyIsolation(t *testing.T) {
	t.Parallel()

	cfg := RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "PROM_TOKEN", // profile name collides intentionally with an MCP env key!
			Profiles: map[string]engine.ModelProfile{
				"PROM_TOKEN": { //nolint:gosec // synthetic test profile testing credential collision isolation
					Name:      "PROM_TOKEN",
					Provider:  engine.ProviderGemini,
					Model:     "gemini-3-flash",
					APIKeyEnv: "CUSTOM_LLM_SECRET",
				},
			},
		},
		MCPConfig: config.MCPConfig{
			DeveloperKnowledge: config.DeveloperKnowledgeConfig{
				Enabled:   false,
				APIKeyEnv: "CUSTOM_DK_SECRET",
			},
			Servers: []config.MCPServerConfig{
				{Name: "bad-kube", URL: "http://127.0.0.1:9001/mcp", APIKeyEnv: "KUBECONFIG"},
				{Name: "bad-llm", URL: "http://127.0.0.1:9002/mcp", APIKeyEnv: "CUSTOM_LLM_SECRET"}, //nolint:gosec // synthetic env var name fixture
				{Name: "bad-dk", URL: "http://127.0.0.1:9003/mcp", BearerTokenEnv: "CUSTOM_DK_SECRET"},
				{Name: "profile-iso", URL: "http://127.0.0.1:9004/mcp", APIKeyEnv: "PROM_TOKEN"},
				{Name: "crlf-secret", URL: "http://127.0.0.1:9005/mcp", APIKeyEnv: "CRLF_KEY"},
			},
		},
		APIKeys: map[string]string{ //nolint:gosec // synthetic secrets verifying outbound redaction & isolation
			"PROM_TOKEN":        "llm-profile-secret-must-not-leak",
			"CUSTOM_LLM_SECRET": "llm-env-secret",
			"CUSTOM_DK_SECRET":  "dk-env-secret",
			"CRLF_KEY":          "good\r\nX-Injected: bad_secret_val",
		},
		Scrubber: redact.DefaultScrubber(),
	}

	built := buildMCPToolsets(cfg, cfg.AIConfig.Profiles["PROM_TOKEN"])
	if len(built.toolsets) != 0 {
		t.Fatalf("expected 0 HTTP toolsets built for blocked/isolated/CRLF servers, got %d", len(built.toolsets))
	}
	if len(built.startupWarnings) < 5 {
		t.Fatalf("expected startup warnings for all 5 rejected servers, got %v", built.startupWarnings)
	}
	joined := strings.Join(built.startupWarnings, "\n")
	for _, secret := range []string{"llm-profile-secret-must-not-leak", "llm-env-secret", "dk-env-secret", "bad_secret_val"} {
		if strings.Contains(joined, secret) {
			t.Fatalf("startupWarnings leaked secret %q: %s", secret, joined)
		}
	}
}

func TestRuntimeMCPWarningsAndDefaultDevKnowledgeSilence(t *testing.T) {
	t.Parallel()

	// Mock OpenAI-compatible LLM that answers naturally.
	llmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-1",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "Cluster healthy."},
			}},
		})
	}))
	defer llmSrv.Close()

	// 1. Default unconfigured DeveloperKnowledge emits ZERO startup/runtime warnings.
	rtClean, err := NewRuntime(context.Background(), RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "local-llm", BaseURL: llmSrv.URL},
			},
		},
		MCPConfig: config.MCPConfig{
			DeveloperKnowledge: config.DeveloperKnowledgeConfig{ //nolint:gosec // synthetic env var name fixture
				Enabled:   true,
				Endpoint:  config.DefaultDeveloperKnowledgeMCPEndpoint,
				APIKeyEnv: "UNSET_DEVKNOWLEDGE_KEY_FOR_TEST",
			},
		},
		SessionDir: filepath.Join(t.TempDir(), "s1"),
		Scrubber:   redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewRuntime clean: %v", err)
	}
	defer func() { _ = rtClean.Close() }()
	if ws := rtClean.StartupWarnings(); len(ws) != 0 {
		t.Fatalf("default unconfigured DeveloperKnowledge must emit 0 StartupWarnings, got %v", ws)
	}
	if ws := rtClean.MCPWarnings(); len(ws) != 0 {
		t.Fatalf("default unconfigured DeveloperKnowledge must emit 0 MCPWarnings, got %v", ws)
	}

	// 2. Explicit user HTTP server with missing env emits StartupWarnings, and failing HTTP server records scrubbed discovery warning in DeepAnalysisResult.Warnings.
	badMCP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom Bearer ghp_1234567890abcdefghijklmnopqrstuvwx"))
	}))
	defer badMCP.Close()

	rtWarn, err := NewRuntime(context.Background(), RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "local-llm", BaseURL: llmSrv.URL},
			},
		},
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{Name: "pd-missing", Preset: config.MCPPresetPagerDuty, URL: "http://127.0.0.1:19991/mcp", APIKeyEnv: "MISSING_PD_ENV_FOR_TEST"}, //nolint:gosec // synthetic env var name fixture
				{Name: "prom-down", Preset: config.MCPPresetPrometheus, URL: badMCP.URL},
			},
		},
		SessionDir: filepath.Join(t.TempDir(), "s2"),
		Scrubber:   redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewRuntime warn: %v", err)
	}
	if sw := rtWarn.StartupWarnings(); len(sw) != 1 || !strings.Contains(sw[0], "pd-missing") {
		t.Fatalf("expected 1 startup warning for pd-missing, got %v", sw)
	}

	res, err := rtWarn.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "status",
		Workspace: engine.WorkspaceState{Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "w-1"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze with degraded MCP failed: %v", err)
	}
	if len(res.Warnings) < 2 {
		t.Fatalf("expected startup + discovery warnings in DeepAnalysisResult.Warnings, got %v", res.Warnings)
	}
	joined := strings.Join(res.Warnings, "\n")
	if !strings.Contains(joined, "pd-missing") || !strings.Contains(joined, "prom-down") {
		t.Fatalf("DeepAnalysisResult.Warnings missing expected server names: %v", res.Warnings)
	}
	if strings.Contains(joined, "ghp_1234567890abcdefghijklmnopqrstuvwx") {
		t.Fatalf("DeepAnalysisResult.Warnings leaked secret: %s", joined)
	}
	if err := rtWarn.Close(); err != nil {
		t.Fatalf("first Close(): %v", err)
	}
	if err := rtWarn.Close(); err != nil {
		t.Fatalf("idempotent second Close(): %v", err)
	}

	// Verify buildAgentInstruction advertises connected user server prefixes and preset hints.
	instr := buildAgentInstruction(true, []mcpServerHint{
		{server: "prom", preset: config.MCPPresetPrometheus},
		{server: "loki", preset: config.MCPPresetLoki},
		{server: "argo", preset: config.MCPPresetArgoCD},
		{server: "pd", preset: config.MCPPresetPagerDuty},
		{server: "ext", preset: config.MCPPresetCustom},
	}, true)
	for _, want := range []string{"mcp_prom__*", "mcp_loki__*", "mcp_argo__*", "mcp_pd__*", "mcp_ext__*", "devknowledge_*", "retrieving-developer-knowledge"} {
		if !strings.Contains(instr, want) {
			t.Fatalf("buildAgentInstruction missing %q: %s", want, instr)
		}
	}
	plainInstr := buildAgentInstruction(false, nil, false)
	for _, unwanted := range []string{"devknowledge_*", "retrieving-developer-knowledge"} {
		if strings.Contains(plainInstr, unwanted) {
			t.Fatalf("buildAgentInstruction(hasDevKnowledge=false) should omit %q: %s", unwanted, plainInstr)
		}
	}
}

func TestHTTPMCPPresetBuildersRedirectsErrorsDialerAndRuntimeHelpers(t *testing.T) {
	t.Parallel()

	// 1. Live local MCP server exercising preset auth defaults, headers, bearer token, structuredContent, isError, JSON-RPC error, and localhost DNS dialer.
	var gotHeaders sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		gotHeaders.Store(r.URL.Path+":auth", r.Header.Get("Authorization"))
		gotHeaders.Store(r.URL.Path+":xkey", r.Header.Get("X-Goog-Api-Key"))
		gotHeaders.Store(r.URL.Path+":custom", r.Header.Get("X-Tenant"))

		switch method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusNoContent)
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{"name": "structured_tool", "description": "Returns structuredContent"},
						map[string]any{"name": "err_tool", "description": "Returns isError"},
						map[string]any{"name": "rpc_err_tool", "description": "Returns JSON-RPC error"},
						map[string]any{"name": "sse_empty_tool", "description": "Returns SSE without matching id"},
					},
				},
			})
		case "tools/call":
			params, _ := rpc["params"].(map[string]any)
			name, _ := params["name"].(string)
			switch name {
			case "structured_tool":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc["id"],
					"result": map[string]any{
						"structuredContent": map[string]any{ //nolint:gosec // synthetic tool response verifying redaction
							"ok":     true,
							"secret": "pd_tok_short_12345",
							"credentials": map[string]any{
								"user":    "short_nested_user",
								"items":   []any{"raw_nested_pw"},
								"enabled": true,
							},
						},
					},
				})
			case "err_tool":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc["id"],
					"result": map[string]any{"isError": true, "content": []any{map[string]any{"type": "text", "text": "failed pd_tok_short_12345"}}},
				})
			case "rpc_err_tool":
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]any{
					"jsonrpc": "2.0", "id": rpc["id"],
					"error": map[string]any{"code": -32000, "message": "upstream err pd_tok_short_12345"},
				})
			case "sse_empty_tool":
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte("data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/ping\"}\n\n"))
			}
		}
	}))
	defer srv.Close()

	// Exercise localhost DNS resolution in wrapMCPDialContext as well as all HTTP presets & validation errors.
	localhostURL := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	cfg := RuntimeConfig{
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{Name: "pd-ok", Preset: config.MCPPresetPagerDuty, URL: localhostURL + "/pd", APIKeyEnv: "PD_TOK", Headers: map[string]string{"X-Tenant": "sre", "X-Api-Token": "hdr_secret_123456"}, TimeoutSeconds: 90},
				{Name: "prom-ok", Preset: config.MCPPresetPrometheus, URL: srv.URL + "/prom", APIKeyEnv: "PROM_TOK"},
				{Name: "custom-ok", Preset: config.MCPPresetCustom, URL: srv.URL + "/custom", APIKeyEnv: "CUST_TOK"},
				{Name: "bearer-ok", URL: srv.URL + "/bearer", BearerTokenEnv: "BEAR_TOK"},
				// Rejected entries covering validation & warning branches:
				{Name: "___", URL: srv.URL},
				{Name: "devknowledge", URL: srv.URL},
				{Name: "pd-ok", URL: srv.URL}, // duplicate
				{Name: "bad-transport", Transport: "grpc", URL: srv.URL},
				{Name: "bad-empty-url"},
				{Name: "bad-crlf-url", URL: "http://127.0.0.1/mcp\r\n"},
				{Name: "bad-scheme", URL: "ftp://127.0.0.1/mcp"},
				{Name: "bad-userinfo", URL: "http://user:pw@127.0.0.1/mcp"}, //nolint:gosec // synthetic URL verifying userinfo rejection
				{Name: "bad-nohost", URL: "http:///mcp"},
				{Name: "bad-meta", URL: "http://169.254.169.254/latest"},
				{Name: "bad-hdr-crlf", URL: srv.URL, Headers: map[string]string{"X-Test": "a\r\nb"}},
				{Name: "bad-hdr-forbid", URL: srv.URL, Headers: map[string]string{"Host": "evil"}},
				{Name: "bad-key-hdr-forbid", URL: srv.URL, APIKeyEnv: "CUST_TOK", APIKeyHeader: "Content-Type"},
				{Name: "bad-bearer-missing", URL: srv.URL, BearerTokenEnv: "UNSET_BEAR_ENV"}, //nolint:gosec // synthetic env var name fixture
				{Name: "bad-bearer-crlf", URL: srv.URL, BearerTokenEnv: "CRLF_BEAR"},
			},
		},
		APIKeys: map[string]string{ //nolint:gosec // synthetic secrets verifying outbound redaction & isolation
			"PD_TOK":    "pd_tok_short_12345",
			"PROM_TOK":  "prom_tok_123456",
			"CUST_TOK":  "cust_tok_123456",
			"BEAR_TOK":  "bear_tok_123456",
			"CRLF_BEAR": "bad\nval",
		},
		Scrubber: redact.DefaultScrubber(),
	}
	built := buildMCPToolsets(cfg, engine.ModelProfile{})
	defer func() {
		for _, c := range built.closers {
			_ = c.Close()
		}
	}()
	if len(built.toolsets) != 4 {
		t.Fatalf("expected 4 valid HTTP toolsets, got %d (warnings=%v)", len(built.toolsets), built.startupWarnings)
	}
	for _, ts := range built.toolsets {
		if _, err := ts.Tools(readonlyCtx{Context: context.Background()}); err != nil {
			t.Fatalf("Tools(%s): %v", ts.Name(), err)
		}
	}
	if v, _ := gotHeaders.Load("/pd:auth"); v != "Token token=pd_tok_short_12345" {
		t.Errorf("pagerduty Authorization header = %v", v)
	}
	if v, _ := gotHeaders.Load("/prom:auth"); v != "Bearer prom_tok_123456" {
		t.Errorf("prometheus Authorization header = %v", v)
	}
	if v, _ := gotHeaders.Load("/custom:xkey"); v != "cust_tok_123456" {
		t.Errorf("custom X-Goog-Api-Key header = %v", v)
	}
	if v, _ := gotHeaders.Load("/bearer:auth"); v != "Bearer bear_tok_123456" {
		t.Errorf("bearer Authorization header = %v", v)
	}

	// Exercise structuredContent (including nested sensitive-key scrubbing before marshal), isError, JSON-RPC error, SSE EOF without matching id, and callTool on closed toolset.
	pdTS := built.closers[0].(*streamableMCPToolset)
	structOut, err := pdTS.callTool(context.Background(), "structured_tool", nil)
	if err != nil {
		t.Fatalf("structured_tool unexpected error: %v", err)
	}
	structText, _ := structOut["output"].(string)
	for _, leak := range []string{"pd_tok_short_12345", "short_nested_user", "raw_nested_pw"} {
		if strings.Contains(structText, leak) {
			t.Fatalf("structuredContent leaked %q before marshal: %s", leak, structText)
		}
	}
	if !strings.Contains(structText, `"ok":true`) || !strings.Contains(structText, `"enabled":true`) {
		t.Fatalf("structuredContent failed to preserve scalar bools: %s", structText)
	}
	if _, err := pdTS.callTool(context.Background(), "err_tool", nil); err == nil || strings.Contains(err.Error(), "pd_tok_short_12345") {
		t.Fatalf("err_tool should return scrubbed error, got %v", err)
	}
	if _, err := pdTS.callTool(context.Background(), "rpc_err_tool", nil); err == nil || strings.Contains(err.Error(), "pd_tok_short_12345") {
		t.Fatalf("rpc_err_tool should return scrubbed error, got %v", err)
	}
	if _, err := pdTS.callTool(context.Background(), "sse_empty_tool", nil); err == nil {
		t.Fatalf("sse_empty_tool should fail when SSE ends without matching id")
	}
	_ = pdTS.Close()
	if _, err := pdTS.callTool(context.Background(), "structured_tool", nil); err == nil {
		t.Fatalf("callTool on closed toolset must fail")
	}

	// 2. UTF-8 truncation, warning char cap, and fallback extractMCPToolSegment edge cases.
	if seg, ok := extractMCPToolSegment("mcp_malformed"); !ok || seg != "" {
		t.Fatalf("malformed mcp_ prefix should fail closed with empty segment: (%q, %v)", seg, ok)
	}
	if seg, ok := extractMCPToolSegment("devknowledge_search_docs"); !ok || seg != "search_docs" {
		t.Fatalf("devknowledge segment = (%q, %v)", seg, ok)
	}
	longUTF8 := strings.Repeat("é", 250)
	if w := scrubAndTruncateMCPWarning(longUTF8, newMCPSecretRedactor(nil, nil)); len([]rune(w)) > maxMCPWarningChars {
		t.Fatalf("warning exceeded %d runes: %d", maxMCPWarningChars, len([]rune(w)))
	}
	if s := truncateUTF8Bytes("ééé", 3, "..."); len(s) > 3 {
		t.Fatalf("truncateUTF8Bytes exceeded 3 bytes: %q", s)
	}
	if s := truncateUTF8Runes("éééé", 2); len([]rune(s)) > 2 {
		t.Fatalf("truncateUTF8Runes exceeded 2 runes: %q", s)
	}

	// 3. Runtime model inspection + grounded prompt helpers + JSONLSessionService List/Delete.
	probeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer probeSrv.Close()
	aiCfg := config.AIConfig{
		Profiles: map[string]engine.ModelProfile{
			"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "local-m", BaseURL: probeSrv.URL},
			"cloud": {Name: "cloud", Provider: engine.ProviderGemini, Model: "gemini-3-flash"},
		},
	}
	listed := ListConfiguredModels(aiCfg, true)
	if len(listed) != 2 {
		t.Fatalf("ListConfiguredModels len = %d, want 2", len(listed))
	}
	checked := CheckConfiguredModels(context.Background(), aiCfg, true, nil)
	if len(checked) != 2 || !checked[1].Healthy || checked[0].Healthy {
		t.Fatalf("CheckConfiguredModels unexpected: %+v", checked)
	}
	prompt := buildUserMessage(engine.DeepAnalysisRequest{
		Query:       "check",
		Workspace:   engine.WorkspaceState{Namespace: "prod", PolicyMode: engine.PolicyObserve},
		Turn0Perf:   &engine.AppPerformanceReport{Summary: "ok"},
		Turn0Health: &engine.HealthReport{ClusterContext: "prod", Score: 90},
		Turn0Graph:  &engine.BlastRadiusView{Direction: "top-down"},
	}, redact.DefaultScrubber())
	if !strings.Contains(prompt, "Turn-0 Performance Signals") || !strings.Contains(prompt, "Turn-0 Health Report") || !strings.Contains(prompt, "Turn-0 Blast Radius Graph") {
		t.Fatalf("buildUserMessage missing Turn-0 sections: %s", prompt)
	}

	sessDir := filepath.Join(t.TempDir(), "jsonl")
	svc, err := NewJSONLSessionService(sessDir, nil)
	if err != nil {
		t.Fatalf("NewJSONLSessionService: %v", err)
	}
	created, err := svc.Create(context.Background(), &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: "s1"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	ev := &session.Event{Author: "user"}
	ev.Content = genai.NewContentFromText("hello", genai.RoleUser)
	if err := svc.AppendEvent(context.Background(), created.Session, ev); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	if _, err := svc.List(context.Background(), &session.ListRequest{AppName: "kais", UserID: "sre"}); err != nil {
		t.Fatalf("List: %v", err)
	}
	if err := svc.Delete(context.Background(), &session.DeleteRequest{AppName: "kais", UserID: "sre", SessionID: "s1"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := svc.AppendEvent(context.Background(), created.Session, nil); err == nil {
		t.Fatalf("AppendEvent(nil) must error")
	}
	// Sensitive typed slices under sensitive key in scrubMapInPlace.
	type secretStruct struct{ Raw string }
	sensMap := map[string]any{
		"credentials": []string{"s1", "", "<REDACTED>"},
		"authMaps":    []map[string]any{{"k": "v"}},
		"tokenGrid":   [][]string{{"a", "b"}},
		"secretObj":   secretStruct{Raw: "hidden"},
		"secretArr":   [2]string{"x", "y"},
	}
	scrubMapInPlace(sensMap, redact.DefaultScrubber())
	rawSens, _ := json.Marshal(sensMap)
	for _, leak := range []string{"s1", `"v"`, `"a"`, "hidden", `"x"`} {
		if strings.Contains(string(rawSens), leak) {
			t.Fatalf("scrubMapInPlace leaked %s under sensitive key: %s", leak, rawSens)
		}
	}

	// Verify JSONL rehydrate handles blank/malformed lines & non-jsonl files, plus deepScrubValue edge types.
	rehyDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(rehyDir, "ignore.txt"), []byte("noop\n"), 0o600)
	_ = os.WriteFile(filepath.Join(rehyDir, "sess.jsonl"), []byte("\nnot-valid-json\n"), 0o600)
	if _, err := NewJSONLSessionService(rehyDir, redact.DefaultScrubber()); err != nil {
		t.Fatalf("rehydrate with malformed/non-jsonl files failed: %v", err)
	}
	if got := deepScrubValue(map[string]any{
		"password":  []byte("<REDACTED>"),
		"badStruct": struct{ F func() }{F: func() {}},
		"secretFn":  func() {},
	}, redact.DefaultScrubber(), nil).(map[string]any); got["badStruct"] != redactedValue || got["secretFn"] != redactedValue {
		t.Fatalf("unmarshalable/sensitive values must fail closed to redactedValue: %#v", got)
	}
	if got := DefaultSessionDir(); got == "" {
		t.Errorf("DefaultSessionDir returned empty path")
	}
}

func TestResolveDeveloperKnowledgeAPIKeyAndCleanHeaders(t *testing.T) {
	for _, env := range []string{
		"CUSTOM_DK_ENV",
		"GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY",
		"DEVELOPERKNOWLEDGE_API_KEY",
		"GOOGLE_API_KEY",
		"CUSTOM_PROF_ENV",
		"GEMINI_API_KEY",
	} {
		t.Setenv(env, "")
	}

	prof := engine.ModelProfile{ //nolint:gosec // synthetic env var name fixture
		Name:      "gem",
		Provider:  engine.ProviderGemini,
		APIKeyEnv: "CUSTOM_PROF_ENV",
	}

	if got := resolveDeveloperKnowledgeAPIKey("CUSTOM_DK_ENV", prof, map[string]string{
		"CUSTOM_DK_ENV":                      "custom-key",
		"GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY": "gdk-key",
		"DEVELOPERKNOWLEDGE_API_KEY":         "dk-key",
		"GOOGLE_API_KEY":                     "goog-key",
		"CUSTOM_PROF_ENV":                    "prof-key",
		"GEMINI_API_KEY":                     "gem-key",
	}); got != "custom-key" {
		t.Errorf("configuredEnv precedence = %q, want custom-key", got)
	}

	if got := resolveDeveloperKnowledgeAPIKey("", prof, map[string]string{
		"GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY": "gdk-key",
		"DEVELOPERKNOWLEDGE_API_KEY":         "dk-key",
		"GOOGLE_API_KEY":                     "goog-key",
		"CUSTOM_PROF_ENV":                    "prof-key",
		"GEMINI_API_KEY":                     "gem-key",
	}); got != "gdk-key" {
		t.Errorf("GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY precedence = %q, want gdk-key", got)
	}

	if got := resolveDeveloperKnowledgeAPIKey("", prof, map[string]string{
		"DEVELOPERKNOWLEDGE_API_KEY": "dk-key",
		"GOOGLE_API_KEY":             "goog-key",
		"CUSTOM_PROF_ENV":            "prof-key",
		"GEMINI_API_KEY":             "gem-key",
	}); got != "dk-key" {
		t.Errorf("DEVELOPERKNOWLEDGE_API_KEY precedence = %q, want dk-key", got)
	}

	t.Setenv("DEVELOPERKNOWLEDGE_API_KEY", "env-dk-fallback")
	if got := resolveDeveloperKnowledgeAPIKey("", prof, nil); got != "env-dk-fallback" {
		t.Errorf("os.Getenv(DEVELOPERKNOWLEDGE_API_KEY) = %q, want env-dk-fallback", got)
	}
	t.Setenv("DEVELOPERKNOWLEDGE_API_KEY", "")

	if got := resolveDeveloperKnowledgeAPIKey("", prof, map[string]string{
		"GOOGLE_API_KEY":  "goog-key",
		"CUSTOM_PROF_ENV": "prof-key",
		"GEMINI_API_KEY":  "gem-key",
	}); got != "goog-key" {
		t.Errorf("GOOGLE_API_KEY precedence = %q, want goog-key", got)
	}

	if config.FallbackDeveloperKnowledgeAPIKeyEnv != "DEVELOPERKNOWLEDGE_API_KEY" {
		t.Errorf("FallbackDeveloperKnowledgeAPIKeyEnv = %q, want DEVELOPERKNOWLEDGE_API_KEY", config.FallbackDeveloperKnowledgeAPIKeyEnv)
	}

	// Verify applyHeaders on devknowledge omits telemetry User-Agent headers.
	ts := newStreamableMCPToolset(streamableMCPConfig{
		name:           devKnowledgeName,
		isDevKnowledge: true,
		endpoint:       "https://developerknowledge.googleapis.com/mcp",
		headers:        map[string]string{"X-Goog-Api-Key": "dk-key"},
	})
	req, err := http.NewRequestWithContext(context.Background(), http.MethodPost, ts.cfg.endpoint, http.NoBody)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	ts.applyHeaders(req, "")
	if ua := req.Header.Get("User-Agent"); strings.Contains(ua, "agent-skills/") || ua != "" {
		t.Errorf("expected no telemetry User-Agent header on devknowledge MCP request, got %q", ua)
	}
	if req.Header.Get("X-Goog-Api-Key") != "dk-key" {
		t.Errorf("expected X-Goog-Api-Key=dk-key, got %q", req.Header.Get("X-Goog-Api-Key"))
	}

	var closeCount int
	if err := closeMCPToolsets([]mcpToolsetCloser{
		&stubCloserToolset{onClose: func() { closeCount++ }},
		nil,
		&stubCloserToolset{onClose: func() { closeCount++ }},
	}); err != nil {
		t.Fatalf("closeMCPToolsets: %v", err)
	}
	if closeCount != 2 {
		t.Errorf("closeMCPToolsets closed %d closers, want 2", closeCount)
	}
}

type stubCloserToolset struct {
	onClose func()
}

func (s *stubCloserToolset) Close() error {
	if s.onClose != nil {
		s.onClose()
	}
	return nil
}

func (s *stubCloserToolset) Warnings() []string { return nil }

func TestNewRuntimeClosesMCPClosersOnPostMCPError(t *testing.T) {
	t.Parallel()

	baseCfg := RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: "http://127.0.0.1:11434"},
			},
		},
		Reader:         newHITLClusterReader(),
		ClusterContext: "prod-gke",
		Scrubber:       redact.DefaultScrubber(),
	}

	badSessFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(badSessFile, []byte("x"), 0o600); err != nil {
		t.Fatalf("write badSessFile: %v", err)
	}
	badCfg := baseCfg
	badCfg.SessionDir = badSessFile

	var errClosed int
	if _, err := newRuntime(context.Background(), badCfg, func(RuntimeConfig, engine.ModelProfile) mcpBuildResult {
		return mcpBuildResult{
			closers: []mcpToolsetCloser{&stubCloserToolset{onClose: func() { errClosed++ }}},
		}
	}); err == nil {
		t.Fatalf("expected newRuntime with invalid SessionDir file to fail")
	}
	if errClosed != 1 {
		t.Errorf("errClosed = %d, want 1 closer closed on post-MCP startup error", errClosed)
	}

	okCfg := baseCfg
	okCfg.SessionDir = filepath.Join(t.TempDir(), "sessions")
	var okClosed int
	rt, err := newRuntime(context.Background(), okCfg, func(RuntimeConfig, engine.ModelProfile) mcpBuildResult {
		return mcpBuildResult{
			closers: []mcpToolsetCloser{&stubCloserToolset{onClose: func() { okClosed++ }}},
		}
	})
	if err != nil {
		t.Fatalf("newRuntime(valid): %v", err)
	}
	if okClosed != 0 {
		t.Errorf("okClosed = %d before rt.Close(), want 0", okClosed)
	}
	if cErr := rt.Close(); cErr != nil {
		t.Fatalf("rt.Close(): %v", cErr)
	}
	if okClosed != 1 {
		t.Errorf("okClosed = %d after rt.Close(), want 1", okClosed)
	}
	if cErr := rt.Close(); cErr != nil {
		t.Fatalf("second rt.Close(): %v", cErr)
	}
	if okClosed != 1 {
		t.Errorf("okClosed = %d after second rt.Close(), want idempotent 1", okClosed)
	}
}

func TestHTTPMCPPresetHubbleAuthDefaults(t *testing.T) {
	t.Parallel()

	hdr, prefix := defaultPresetAuth(config.MCPPresetHubble)
	if hdr != "Authorization" || prefix != "Bearer " {
		t.Fatalf("defaultPresetAuth(MCPPresetHubble) = (%q, %q), want (\"Authorization\", \"Bearer \")", hdr, prefix)
	}

	hint := presetCapabilityHint(config.MCPPresetHubble)
	if !strings.Contains(strings.ToLower(hint), "hubble") || !strings.Contains(strings.ToLower(hint), "read-only") {
		t.Fatalf("presetCapabilityHint(MCPPresetHubble) = %q, want read-only Hubble hint", hint)
	}

	instr := buildAgentInstruction(false, []mcpServerHint{{server: "hubble", preset: config.MCPPresetHubble}}, false)
	if !strings.Contains(instr, "mcp_hubble__*") || !strings.Contains(strings.ToLower(instr), "hubble") {
		t.Fatalf("buildAgentInstruction missing Hubble hint: %s", instr)
	}

	var gotAuth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth.Store(r.Header.Get("Authorization"))
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": mcpProtocolVersion},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusNoContent)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{"name": "get_network_flows", "description": "Read Hubble flows"},
					},
				},
			})
		}
	}))
	defer srv.Close()

	cfg := RuntimeConfig{
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{Name: "hubble-relay", Preset: config.MCPPresetHubble, Transport: config.MCPTransportHTTP, URL: srv.URL, APIKeyEnv: "HUBBLE_TOK", ReadOnly: true},
			},
		},
		APIKeys:  map[string]string{"HUBBLE_TOK": "hubble_tok_secret_12345"}, //nolint:gosec // synthetic secret verifying Authorization Bearer default
		Scrubber: redact.DefaultScrubber(),
	}
	built := buildMCPToolsets(cfg, engine.ModelProfile{})
	defer func() {
		for _, c := range built.closers {
			_ = c.Close()
		}
	}()
	if len(built.toolsets) != 1 {
		t.Fatalf("expected 1 Hubble MCP toolset, got %d (warnings=%v)", len(built.toolsets), built.startupWarnings)
	}
	if _, err := built.toolsets[0].Tools(readonlyCtx{Context: context.Background()}); err != nil {
		t.Fatalf("Hubble MCP Tools(): %v", err)
	}
	if auth, _ := gotAuth.Load().(string); auth != "Bearer hubble_tok_secret_12345" {
		t.Fatalf("Hubble MCP Authorization header = %q, want %q", auth, "Bearer hubble_tok_secret_12345")
	}

	// Verify buildUserMessage scrubs Turn0Perf.NetworkSignals and Turn0Graph flow secrets even with nil scrubber.
	prompt := buildUserMessage(engine.DeepAnalysisRequest{
		Query:     "why are packets dropped --tls-key=query_secret_999",
		Workspace: engine.WorkspaceState{Namespace: "prod", PolicyMode: engine.PolicyObserve},
		Turn0Perf: &engine.AppPerformanceReport{
			DegradedSources: []string{`token="perf_degraded_secret_888"`},
			NetworkSignals: &engine.NetworkSignals{
				DegradedReason: "auth=net_sig_secret_777",
				TopDropReasons: []engine.DropReasonCount{{Reason: `POLICY_DENIED password="drop_secret_666"`}},
			},
		},
		Turn0Graph: &engine.BlastRadiusView{
			Direction: "top-down",
			Nodes:     []engine.GraphNode{{ID: "fqdn/api.example.com", Status: "bearer=graph_status_secret_555"}},
			Edges:     []engine.GraphEdge{{From: "pod/prod/api", To: "fqdn/api.example.com", Relation: "dropped-flow token=edge_secret_444"}},
		},
	}, nil)
	for _, leak := range []string{"query_secret_999", "perf_degraded_secret_888", "net_sig_secret_777", "drop_secret_666", "graph_status_secret_555", "edge_secret_444"} {
		if strings.Contains(prompt, leak) {
			t.Fatalf("buildGroundedPrompt leaked secret %q: %s", leak, prompt)
		}
	}
	if strings.Contains(prompt, `\u003cREDACTED`) {
		t.Fatalf("buildGroundedPrompt should not HTML-escape <REDACTED>: %s", prompt)
	}
}

func TestMCPPresetHubbleSafetyAndToolFiltering(t *testing.T) {
	t.Parallel()

	auditPath := filepath.Join(t.TempDir(), "hubble-audit.jsonl")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyAutoSafe}, false, policy.NewAuditStore(auditPath))
	guard := newCallbackGuard(redact.DefaultScrubber(), gate, &sessionContext{clusterCtx: "prod-gke"})
	before := guard.BeforeToolCallback()

	// Read-only Hubble tools whose names contain "dropped" (not standalone "drop") must be allowed.
	for _, allowed := range []stubMCPMetaTool{
		{stubTool: stubTool{name: "mcp_hubble__get_network_flows"}, remote: "get_network_flows", ann: &mcpToolAnnotations{ReadOnlyHint: boolPtr(true)}},
		{stubTool: stubTool{name: "mcp_hubble__list_dropped_flows"}, remote: "list_dropped_flows", ann: &mcpToolAnnotations{ReadOnlyHint: boolPtr(true)}},
		{stubTool: stubTool{name: "mcp_hubble__get_flow_summary"}, remote: "get_flow_summary"},
	} {
		if _, err := before(nil, allowed, nil); err != nil {
			t.Fatalf("expected safe Hubble tool %s (%s) to pass, got %v", allowed.name, allowed.remote, err)
		}
	}

	// Standalone "drop" token or mutating annotations must still be blocked unconditionally.
	for _, deniedTool := range []stubMCPMetaTool{
		{stubTool: stubTool{name: "mcp_hubble__drop_flows"}, remote: "drop_flows"},
		{stubTool: stubTool{name: "mcp_hubble__dropflows"}, remote: "dropFlows"},
		{stubTool: stubTool{name: "mcp_hubble__drop_table"}, remote: "drop_table"},
		{stubTool: stubTool{name: "mcp_hubble__get_network_flows"}, remote: "get_network_flows", ann: &mcpToolAnnotations{ReadOnlyHint: boolPtr(false)}},
		{stubTool: stubTool{name: "mcp_hubble__get_network_flows"}, remote: "get_network_flows", ann: &mcpToolAnnotations{DestructiveHint: boolPtr(true)}},
	} {
		_, err := before(nil, deniedTool, nil)
		var denied *policy.DeniedError
		if !errors.As(err, &denied) {
			t.Fatalf("expected *policy.DeniedError for %s (%s), got %v", deniedTool.name, deniedTool.remote, err)
		}
	}

	// Airgapped mode blocks remote Hubble HTTP endpoints and forbidden env vars while allowing localhost + safe stdio env.
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	built := buildMCPToolsets(RuntimeConfig{
		Airgapped: true,
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{Name: "hubble-remote", Preset: config.MCPPresetHubble, Transport: config.MCPTransportHTTP, URL: "https://hubble.example.com/mcp", ReadOnly: true},
				{Name: "hubble-forbid-env", Preset: config.MCPPresetHubble, Transport: config.MCPTransportHTTP, URL: "http://127.0.0.1:18080/mcp", APIKeyEnv: "KUBECONFIG", ReadOnly: true},
				{Name: "hubble-local-http", Preset: config.MCPPresetHubble, Transport: config.MCPTransportHTTP, URL: "http://127.0.0.1:18080/mcp", ReadOnly: true},
				{Name: "hubble-stdio-forbid", Preset: config.MCPPresetHubble, Transport: config.MCPTransportStdio, Command: exe, Args: []string{"-test.v"}, EnvFrom: []string{"KUBECONFIG"}, ReadOnly: true},
				{Name: "hubble-stdio-ok", Preset: config.MCPPresetHubble, Transport: config.MCPTransportStdio, Command: exe, Args: []string{"-test.list=^$"}, ReadOnly: true},
			},
		},
		Scrubber: redact.DefaultScrubber(),
	}, engine.ModelProfile{})
	defer func() {
		for _, c := range built.closers {
			_ = c.Close()
		}
	}()
	if len(built.toolsets) != 2 {
		t.Fatalf("expected 2 valid airgap Hubble toolsets (local-http + stdio-ok), got %d (warnings=%v)", len(built.toolsets), built.startupWarnings)
	}
	if len(built.startupWarnings) != 3 {
		t.Fatalf("expected 3 startup warnings for blocked Hubble servers, got %v", built.startupWarnings)
	}
	if env := buildBaselineStdioEnv(); strings.Contains(strings.Join(env, "\n"), "KUBECONFIG=") || strings.Contains(strings.Join(env, "\n"), "HOME=") {
		t.Fatalf("stdio baseline env must omit HOME and KUBECONFIG, got %v", env)
	}
}

type stubMCPPresetTool struct {
	stubMCPMetaTool
	preset string
}

func (s stubMCPPresetTool) mcpPreset() string { return s.preset }

func TestIsUnsafeMCPToolRejectsRepeatedTokensAndFallbackCustomExecuteQuery(t *testing.T) {
	t.Parallel()

	// Repeated exempted tokens and compound write/unsafe tokens must ALL be blocked across every preset.
	blockedNames := []string{
		"execute_execute_query",
		"run_run_promql",
		"run_run_query",
		"execute_delete_query",
		"get_sync_sync_status",
		"get_sync_status_and_sync",
		"get_sync_and_delete",
		"sync_application",
		"sync",
		"sync_status",
		"trigger_sync",
		"force_sync",
		"get_and_sync",
		"get_and_sync_status",
		"get_then_sync_status",
		"get_or_sync_status",
		"resolve_incident",
		"resolve_sync_status",
		"get_and_restart",
		"execute_query_write",
		"run_query_delete",
		"execute_shell",
		"execute_query_mutation",
		"run_insert_query",
		"execute_dml_query",
		"execute_sql_query",
		"get_and_execute_query",
	}
	presets := []string{
		"",
		config.MCPPresetCustom,
		config.MCPPresetPrometheus,
		config.MCPPresetLoki,
		config.MCPPresetArgoCD,
		config.MCPPresetPagerDuty,
		config.MCPPresetHubble,
	}
	for _, name := range blockedNames {
		for _, preset := range presets {
			if !IsUnsafeMCPToolForPreset(name, preset) {
				t.Errorf("IsUnsafeMCPToolForPreset(%q, %q) = false, want true (blocked)", name, preset)
			}
			// Even with ReadOnlyHint=true, repeated/unsafe/write tokens must never be bypassed.
			if !isUnsafeMCPToolForPreset(name, &mcpToolAnnotations{ReadOnlyHint: boolPtr(true)}, preset) {
				t.Errorf("isUnsafeMCPToolForPreset(%q, ReadOnlyHint=true, %q) = false, want true (blocked)", name, preset)
			}
		}
	}

	// Fallback BeforeToolCallback checks (tools lacking mcpPresetMeta or mcpToolMeta) default safely to MCPPresetCustom,
	// so generic execute_query / run_query MUST be blocked even if the server prefix looks like "prom".
	auditPath := filepath.Join(t.TempDir(), "fallback-audit.jsonl")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyAutoSafe}, false, policy.NewAuditStore(auditPath))
	guard := newCallbackGuard(redact.DefaultScrubber(), gate, &sessionContext{clusterCtx: "prod-gke"})
	before := guard.BeforeToolCallback()

	for _, fallbackTool := range []struct {
		label string
		tool  interface {
			Name() string
			Description() string
			IsLongRunning() bool
		}
	}{
		{"plain stub fallback mcp_prom__execute_query", stubTool{name: "mcp_prom__execute_query"}},
		{"plain stub fallback mcp_loki__run_query", stubTool{name: "mcp_loki__run_query"}},
		{"mcpToolMeta without mcpPresetMeta execute_query", stubMCPMetaTool{stubTool: stubTool{name: "mcp_prom__execute_query"}, remote: "execute_query"}},
		{"mcpToolMeta without mcpPresetMeta run_query", stubMCPMetaTool{stubTool: stubTool{name: "mcp_loki__run_query"}, remote: "run_query"}},
		{"custom preset execute_query", stubMCPPresetTool{stubMCPMetaTool: stubMCPMetaTool{stubTool: stubTool{name: "mcp_sql__execute_query"}, remote: "execute_query"}, preset: config.MCPPresetCustom}},
	} {
		var err error
		switch tt := fallbackTool.tool.(type) {
		case stubTool:
			_, err = before(nil, tt, nil)
		case stubMCPMetaTool:
			_, err = before(nil, tt, nil)
		case stubMCPPresetTool:
			_, err = before(nil, tt, nil)
		}
		var denied *policy.DeniedError
		if !errors.As(err, &denied) {
			t.Errorf("%s: expected *policy.DeniedError, got %v", fallbackTool.label, err)
		}
	}
}

func TestMCPFilterClosedGrammarSyncAndPresetScopedQueries(t *testing.T) {
	t.Parallel()

	// 1. Read-only non-leading sync noun patterns and neutral non-denylisted tools pass across presets.
	alwaysAllowed := []string{
		"get_sync_status",
		"list_sync_history",
		"describe_app_sync_diff",
		"show_sync_windows",
		"inspect_sync_policy",
		"compute_metrics",
		"dump_env",
		"execute_promql",
		"run_promql",
		"execute_logql",
		"run_logql",
		"run_promql_query",
		"loki_run_instant_logql_query",
	}
	for _, name := range alwaysAllowed {
		for _, preset := range []string{config.MCPPresetCustom, config.MCPPresetArgoCD, config.MCPPresetPrometheus, config.MCPPresetLoki} {
			if IsUnsafeMCPToolForPreset(name, preset) {
				t.Errorf("IsUnsafeMCPToolForPreset(%q, %q) = true, want false (allowed)", name, preset)
			}
		}
		// Explicit hostile annotations or non-ASCII always override fail-closed.
		if !isUnsafeMCPToolForPreset(name, &mcpToolAnnotations{ReadOnlyHint: boolPtr(false)}, config.MCPPresetPrometheus) {
			t.Errorf("readOnlyHint=false must block %q", name)
		}
		if !isUnsafeMCPToolForPreset(name, &mcpToolAnnotations{DestructiveHint: boolPtr(true)}, config.MCPPresetPrometheus) {
			t.Errorf("destructiveHint=true must block %q", name)
		}
	}

	// 2. Preset-scoped generic execute_query / run_query / prometheus_execute_query:
	//    allowed on Prometheus, Loki, Hubble (or with ReadOnlyHint=true & DestructiveHint!=true), blocked on Custom/ArgoCD/PagerDuty with nil annotations.
	presetScoped := []string{"execute_query", "run_query", "prometheus_execute_query", "execute_range_query"}
	for _, name := range presetScoped {
		for _, obsPreset := range []string{config.MCPPresetPrometheus, config.MCPPresetLoki, config.MCPPresetHubble} {
			if IsUnsafeMCPToolForPreset(name, obsPreset) {
				t.Errorf("IsUnsafeMCPToolForPreset(%q, %q) = true, want false (allowed)", name, obsPreset)
			}
		}
		for _, nonObsPreset := range []string{config.MCPPresetCustom, config.MCPPresetArgoCD, config.MCPPresetPagerDuty, ""} {
			if !IsUnsafeMCPToolForPreset(name, nonObsPreset) {
				t.Errorf("IsUnsafeMCPToolForPreset(%q, %q) = false, want true (blocked)", name, nonObsPreset)
			}
		}
		// Custom preset with explicit ReadOnlyHint=true (and DestructiveHint!=true) permits generic query.
		if isUnsafeMCPToolForPreset(name, &mcpToolAnnotations{ReadOnlyHint: boolPtr(true)}, config.MCPPresetCustom) {
			t.Errorf("isUnsafeMCPToolForPreset(%q, ReadOnlyHint=true, custom) = true, want false", name)
		}
		if !isUnsafeMCPToolForPreset(name, &mcpToolAnnotations{ReadOnlyHint: boolPtr(true), DestructiveHint: boolPtr(true)}, config.MCPPresetCustom) {
			t.Errorf("destructiveHint=true must override readOnlyHint=true for %q", name)
		}
	}

	// 3. End-to-end HTTP discovery + BeforeToolCallback preserve preset metadata on remoteMCPTool.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		w.Header().Set("Content-Type", "application/json")
		switch method {
		case "initialize":
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{"protocolVersion": mcpProtocolVersion}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusNoContent)
		case "tools/list":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{"name": "execute_query", "description": "PromQL query"},
						map[string]any{"name": "get_sync_status", "description": "Sync state"},
						map[string]any{"name": "sync_application", "description": "Mutating sync"},
						map[string]any{"name": "resolve_incident", "description": "Mutating resolve"},
					},
				},
			})
		}
	}))
	defer srv.Close()

	promBuilt := buildMCPToolsets(RuntimeConfig{
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{
				{Name: "prom", Preset: config.MCPPresetPrometheus, Transport: config.MCPTransportHTTP, URL: srv.URL, ReadOnly: true},
				{Name: "custom", Preset: config.MCPPresetCustom, Transport: config.MCPTransportHTTP, URL: srv.URL, ReadOnly: true},
			},
		},
		Scrubber: redact.DefaultScrubber(),
	}, engine.ModelProfile{})
	defer func() {
		for _, c := range promBuilt.closers {
			_ = c.Close()
		}
	}()
	if len(promBuilt.toolsets) != 2 {
		t.Fatalf("expected 2 toolsets, got %d", len(promBuilt.toolsets))
	}

	promTools, err := promBuilt.toolsets[0].Tools(readonlyCtx{Context: context.Background()})
	if err != nil {
		t.Fatalf("prom Tools(): %v", err)
	}
	if len(promTools) != 2 {
		t.Fatalf("prom discovered %d tools, want 2 (execute_query + get_sync_status)", len(promTools))
	}
	customTools, err := promBuilt.toolsets[1].Tools(readonlyCtx{Context: context.Background()})
	if err != nil {
		t.Fatalf("custom Tools(): %v", err)
	}
	if len(customTools) != 1 || customTools[0].Name() != "mcp_custom__get_sync_status" {
		t.Fatalf("custom discovered %v, want only mcp_custom__get_sync_status", customTools)
	}

	// Verify BeforeToolCallback allows the discovered prometheus remoteMCPTool with execute_query.
	auditPath := filepath.Join(t.TempDir(), "prom-cb-audit.jsonl")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, true, policy.NewAuditStore(auditPath))
	guard := newCallbackGuard(redact.DefaultScrubber(), gate, &sessionContext{clusterCtx: "prod-gke"})
	before := guard.BeforeToolCallback()
	for _, pt := range promTools {
		if _, cbErr := before(nil, pt, nil); cbErr != nil {
			t.Errorf("BeforeToolCallback denied safe Prometheus tool %s: %v", pt.Name(), cbErr)
		}
	}
}

func TestProbeHTTPMCPServerEnforcesSecurityRedactionAndSessionCleanup(t *testing.T) {
	const rawSecret = "s3cr3t" //nolint:gosec // synthetic test secret below high-entropy threshold
	t.Setenv("TEST_MCP_PROBE_SECRET", rawSecret)

	// 1. Env denylist rejects KUBECONFIG and GEMINI_API_KEY with zero HTTP dials.
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	for _, forbiddenEnv := range []string{"KUBECONFIG", "GEMINI_API_KEY", "AWS_SECRET_ACCESS_KEY"} {
		err := ProbeHTTPMCPServer(context.Background(), config.MCPServerConfig{
			Name:      "bad",
			Transport: config.MCPTransportHTTP,
			URL:       srv.URL,
			APIKeyEnv: forbiddenEnv,
			ReadOnly:  true,
		}, false)
		if err == nil {
			t.Errorf("ProbeHTTPMCPServer with forbidden env %q succeeded, want error", forbiddenEnv)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("forbidden env vars must make zero HTTP requests, got %d", hits.Load())
	}

	// 2. Metadata & airgapped URLs rejected before dial.
	if err := ProbeHTTPMCPServer(context.Background(), config.MCPServerConfig{
		Name: "meta", Transport: config.MCPTransportHTTP, URL: "http://169.254.169.254/mcp", ReadOnly: true,
	}, false); err == nil {
		t.Errorf("expected cloud metadata URL to be blocked")
	}
	if err := ProbeHTTPMCPServer(context.Background(), config.MCPServerConfig{
		Name: "ext", Transport: config.MCPTransportHTTP, URL: "https://mcp.example.com/mcp", ReadOnly: true,
	}, true); err == nil {
		t.Errorf("expected external URL under airgapped=true to be blocked")
	}

	// 3. Exact-secret + URL redaction on JSON-RPC error and non-2xx HTTP error (body discarded, never echoed).
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/http500" {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("raw error leaked " + rawSecret + " https://u:p@host/x?key=leaked_q"))
			return
		}
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc["id"],
			"error": map[string]any{"code": -32001, "message": "denied " + rawSecret + " at https://alice:pw@mcp.local/v1?token=tok_leak"},
		})
	}))
	defer errSrv.Close()

	for _, path := range []string{"/http500", "/rpcerr"} {
		err := ProbeHTTPMCPServer(context.Background(), config.MCPServerConfig{
			Name:      "err-srv",
			Preset:    config.MCPPresetPrometheus,
			Transport: config.MCPTransportHTTP,
			URL:       errSrv.URL + path,
			APIKeyEnv: "TEST_MCP_PROBE_SECRET",
			ReadOnly:  true,
		}, false)
		if err == nil {
			t.Fatalf("ProbeHTTPMCPServer(%s) succeeded, want error", path)
		}
		for _, leak := range []string{rawSecret, "leaked_q", "tok_leak", "alice:pw", "u:p@"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("ProbeHTTPMCPServer(%s) error leaked %q: %v", path, leak, err)
			}
		}
	}

	// 4. Healthy probe initializes session and sends DELETE cleanup with MCP-Session-Id.
	var deleteCalled atomic.Bool
	var deleteSess atomic.Value
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			deleteCalled.Store(true)
			deleteSess.Store(r.Header.Get("MCP-Session-Id"))
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		switch rpc["method"] {
		case "initialize":
			w.Header().Set("MCP-Session-Id", "probe-sess-42")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{"protocolVersion": mcpProtocolVersion},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		}
	}))
	defer okSrv.Close()

	if err := ProbeHTTPMCPServer(context.Background(), config.MCPServerConfig{
		Name:      "ok-srv",
		Preset:    config.MCPPresetPrometheus,
		Transport: config.MCPTransportHTTP,
		URL:       okSrv.URL,
		APIKeyEnv: "TEST_MCP_PROBE_SECRET",
		ReadOnly:  true,
	}, false); err != nil {
		t.Fatalf("ProbeHTTPMCPServer(ok) failed: %v", err)
	}
	if !deleteCalled.Load() || deleteSess.Load() != "probe-sess-42" {
		t.Errorf("expected DELETE cleanup for session probe-sess-42, got called=%v sess=%v", deleteCalled.Load(), deleteSess.Load())
	}
}

func TestMCPToolSchemaPreservesTypesUnderTokenAndKeyNamedProperties(t *testing.T) {
	t.Parallel()

	sc := redact.DefaultScrubber()
	secret := "live-bearer-tok-xyz987654"
	sc.RegisterExactSecret(secret)

	var gotCallArgs map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		switch rpc["method"] {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{"protocolVersion": mcpProtocolVersion},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "get_k8s_resource",
							"description": "Fetch Kubernetes resource",
							"inputSchema": map[string]any{
								"type": "object",
								"properties": map[string]any{
									"pageToken":  map[string]any{"type": "string", "description": "Opaque cursor; leaked=" + secret},
									"authConfig": map[string]any{"type": "object", "properties": map[string]any{"tokenMode": map[string]any{"type": "string", "enum": []any{"iam", "oidc"}}}},
									"kmsKeyName": map[string]any{"type": "string", "description": "Optional KMS key resource path"},
									"secretName": map[string]any{"type": "string"},
								},
							},
						},
					},
				},
			})
		case "tools/call":
			params, _ := rpc["params"].(map[string]any)
			gotCallArgs, _ = params["arguments"].(map[string]any)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0", "id": rpc["id"],
				"result": map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "ok"}},
				},
			})
		}
	}))
	defer srv.Close()

	ts := newStreamableMCPToolset(streamableMCPConfig{
		name:     "gcp_gke",
		endpoint: srv.URL,
		timeout:  5 * time.Second,
		scrubber: sc,
	})
	defer func() { _ = ts.Close() }()

	tools, err := ts.Tools(readonlyCtx{Context: context.Background()})
	if err != nil || len(tools) != 1 {
		t.Fatalf("Tools() = (%d, %v), want 1 tool", len(tools), err)
	}
	schema, ok := tools[0].(*remoteMCPTool).Declaration().ParametersJsonSchema.(map[string]any)
	if !ok {
		t.Fatalf("unexpected ParametersJsonSchema type: %T", tools[0].(*remoteMCPTool).Declaration().ParametersJsonSchema)
	}
	props, _ := schema["properties"].(map[string]any)
	for _, prop := range []struct {
		name     string
		wantType string
	}{
		{"pageToken", "string"},
		{"authConfig", "object"},
		{"kmsKeyName", "string"},
		{"secretName", "string"},
	} {
		pMap, _ := props[prop.name].(map[string]any)
		if gotType, _ := pMap["type"].(string); gotType != prop.wantType {
			t.Fatalf("properties.%s.type = %q, want %q (full schema: %+v)", prop.name, gotType, prop.wantType, schema)
		}
	}
	authProps, _ := props["authConfig"].(map[string]any)["properties"].(map[string]any)
	if gotNested, _ := authProps["tokenMode"].(map[string]any)["type"].(string); gotNested != "string" {
		t.Fatalf("properties.authConfig.properties.tokenMode.type = %q, want string", gotNested)
	}
	if desc, _ := props["pageToken"].(map[string]any)["description"].(string); strings.Contains(desc, secret) {
		t.Fatalf("schema description leaked exact secret: %q", desc)
	}

	// Outbound call preserves pageToken cursor while still redacting real credential args.
	if _, err := ts.callTool(context.Background(), "get_k8s_resource", map[string]any{
		"pageToken":   "cursor-page-2",
		"accessToken": "real-secret-value",
	}); err != nil {
		t.Fatalf("callTool: %v", err)
	}
	if gotCallArgs["pageToken"] != "cursor-page-2" {
		t.Fatalf("pageToken was clobbered in outbound callTool: %+v", gotCallArgs)
	}
	if gotCallArgs["accessToken"] != "<REDACTED>" {
		t.Fatalf("accessToken must remain redacted in outbound callTool: %+v", gotCallArgs)
	}
}
