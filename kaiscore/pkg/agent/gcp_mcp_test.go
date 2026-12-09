package agent

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type fakeGCPMCPServer struct {
	srv           *httptest.Server
	mu            sync.Mutex
	tools         []mcpListedTool
	statusByProj  map[string]int
	reqCount      int
	initCount     int
	listCount     int
	callCount     int
	lastAuth      string
	lastProject   string
	lastSessionID string
	lastToolName  string
	lastArgs      map[string]any
	callOutput    string
	sessCounter   int
}

func newFakeGCPMCPServer(t *testing.T, tools []mcpListedTool) *fakeGCPMCPServer {
	t.Helper()
	f := &fakeGCPMCPServer{
		tools:        tools,
		statusByProj: make(map[string]int),
		callOutput:   "ok",
	}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.reqCount++
		f.lastAuth = r.Header.Get("Authorization")
		f.lastProject = r.Header.Get("X-Goog-User-Project")
		f.lastSessionID = r.Header.Get("MCP-Session-Id")
		forcedStatus := f.statusByProj[f.lastProject]
		f.mu.Unlock()

		if forcedStatus != 0 {
			w.WriteHeader(forcedStatus)
			_, _ = w.Write([]byte(`{"error":"forbidden for ` + f.lastProject + ` with ` + f.lastAuth + `"}`))
			return
		}
		if r.Method == http.MethodDelete {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)

		switch req.Method {
		case "initialize":
			f.mu.Lock()
			f.initCount++
			f.sessCounter++
			sid := "sess-" + f.lastProject + "-" + strconv.Itoa(f.sessCounter)
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("MCP-Session-Id", sid)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"protocolVersion": mcpProtocolVersion},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			f.mu.Lock()
			f.listCount++
			listed := append([]mcpListedTool(nil), f.tools...)
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result":  map[string]any{"tools": listed},
			})
		case "tools/call":
			var p struct {
				Name      string         `json:"name"`
				Arguments map[string]any `json:"arguments"`
			}
			_ = json.Unmarshal(req.Params, &p)
			f.mu.Lock()
			f.callCount++
			f.lastToolName = p.Name
			f.lastArgs = p.Arguments
			out := f.callOutput
			f.mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      req.ID,
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": out}},
				},
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func newNoIMDSAuthProvider(scrubber *redact.Scrubber, tok string, airgapped bool) *gcpAuthProvider {
	return newGCPAuthProvider(gcpAuthOptions{
		airgapped: airgapped,
		scrubber:  scrubber,
		adcPathFn: func() string { return "" },
		gcloudTokenFn: func(context.Context) (string, error) {
			if tok == "" {
				return "", errors.New("no token")
			}
			return tok, nil
		},
		gcloudProjFn: func(context.Context) (string, error) { return "", errors.New("no gcloud") },
		gceTokenFn: func(context.Context) (string, time.Duration, error) {
			return "", 0, errors.New("IMDS disabled in test")
		},
	})
}

func TestGCPMCPClassificationClosed24VerbsReadOnlyHintNonOverrideAndDestructiveBlock(t *testing.T) {
	t.Parallel()

	// Closed 24-verb read-only tools pass.
	for _, ro := range []string{"list_clusters", "get_cluster", "describe_node_pool", "query_time_series", "list_log_entries", "diagnose_cluster"} {
		if !isReadOnlyGCPMCPTool(ro, nil, config.MCPPresetGCPGKE) {
			t.Errorf("%q should be read-only", ro)
		}
		if isDestructiveGCPMCPTool(ro, nil) {
			t.Errorf("%q should not be destructive", ro)
		}
	}

	// ReadOnlyHint=true MUST NOT override verb classification or unsafe tokens.
	hintTrue := &mcpToolAnnotations{ReadOnlyHint: boolPtr(true)}
	for _, nonRO := range []string{"resize_node_pool", "update_cluster", "create_node_pool", "insert_policy", "custom_unlisted_op", "run_query"} {
		if isReadOnlyGCPMCPTool(nonRO, hintTrue, config.MCPPresetGCPGKE) {
			t.Errorf("%q with ReadOnlyHint=true must NOT be classified read-only", nonRO)
		}
	}

	// ReadOnlyHint=false blocks even a read-only leading verb.
	if isReadOnlyGCPMCPTool("get_cluster", &mcpToolAnnotations{ReadOnlyHint: boolPtr(false)}, config.MCPPresetGCPGKE) {
		t.Errorf("ReadOnlyHint=false must never be classified read-only")
	}

	// Destructive tokens and DestructiveHint=true are unconditionally hard-blocked.
	for _, dest := range []string{"delete_cluster", "remove_node_pool", "destroy_instance", "reset_node", "abandon_instances", "recreate_instances", "revoke_access", "list_and_delete_clusters"} {
		if !isDestructiveGCPMCPTool(dest, nil) {
			t.Errorf("%q must be classified destructive", dest)
		}
		if isReadOnlyGCPMCPTool(dest, hintTrue, config.MCPPresetGCPGKE) {
			t.Errorf("destructive %q must never be read-only", dest)
		}
	}
	if !isDestructiveGCPMCPTool("get_cluster", &mcpToolAnnotations{DestructiveHint: boolPtr(true)}) {
		t.Errorf("DestructiveHint=true must be classified destructive")
	}
}

// CO-2: Single-read ADC JSON validation via credentials.NewCredentialsFromJSON, universe_domain,
// Google-only token_uri, symlink rejection, and dial-guarded no-redirect HTTP client.
func TestGCPAuthADCJSONValidationNewCredentialsAndDialGuard(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeFile := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
		return p
	}

	// 1. Symlink ADC file rejected.
	realFile := writeFile("real-adc.json", `{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r"}`)
	symPath := filepath.Join(dir, "sym-adc.json")
	if err := os.Symlink(realFile, symPath); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, _, err := readAndValidateADCJSON(symPath); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("expected symlink rejection, got %v", err)
	}

	// 2. Malicious credential types, non-googleapis universe_domain, and non-Google token_uri rejected.
	badCases := []struct {
		name string
		json string
	}{
		{"external_account", `{"type":"external_account","token_url":"https://evil.example/tok"}`},
		{"impersonated_service_account", `{"type":"impersonated_service_account"}`},
		{"bad_universe_domain", `{"type":"authorized_user","universe_domain":"evil.example"}`},
		{"authorized_user_evil_token_uri", `{"type":"authorized_user","token_uri":"https://evil.example/token"}`},
		{"authorized_user_http_token_uri", `{"type":"authorized_user","token_uri":"http://oauth2.googleapis.com/token"}`},
		{"service_account_missing_token_uri", `{"type":"service_account","client_email":"sa@proj.iam.gserviceaccount.com"}`},
		{"service_account_evil_token_uri", `{"type":"service_account","token_uri":"https://metadata.google.internal/token"}`},
		{"service_account_userinfo_token_uri", `{"type":"service_account","token_uri":"https://u:p@oauth2.googleapis.com/token"}`},
	}
	for _, bc := range badCases {
		p := writeFile(bc.name+".json", bc.json)
		if _, _, err := readAndValidateADCJSON(p); err == nil {
			t.Errorf("%s: expected ADC validation rejection, got nil", bc.name)
		}
	}

	// 3. Valid authorized_user (empty token_uri) and valid service_account (Google token_uri) accepted.
	if ct, _, err := readAndValidateADCJSON(realFile); err != nil || ct != gcpCredAuthorizedUser {
		t.Errorf("authorized_user empty token_uri = (%q, %v), want %q", ct, err, gcpCredAuthorizedUser)
	}
	saPath := writeFile("sa.json", `{"type":"service_account","universe_domain":"googleapis.com","token_uri":"https://oauth2.googleapis.com/token"}`)
	if ct, _, err := readAndValidateADCJSON(saPath); err != nil || ct != gcpCredServiceAccount {
		t.Errorf("service_account Google token_uri = (%q, %v), want %q", ct, err, gcpCredServiceAccount)
	}

	// 4. Dial-guarded no-redirect auth HTTP client rejects redirects and cloud metadata hosts.
	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://oauth2.googleapis.com/token", http.StatusFound)
	}))
	defer redirSrv.Close()
	authClient := buildGCPAuthHTTPClient(nil)
	redirResp, err := authClient.Get(redirSrv.URL)
	if redirResp != nil {
		_ = redirResp.Body.Close()
	}
	if err == nil || !strings.Contains(err.Error(), "redirects are disabled") {
		t.Errorf("expected no-redirect error, got %v", err)
	}
	metaResp, err := authClient.Get("http://169.254.169.254/computeMetadata/v1/")
	if metaResp != nil {
		_ = metaResp.Body.Close()
	}
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "metadata") {
		t.Errorf("expected cloud metadata dial block, got %v", err)
	}

	// 5. Prove provider invokes adcCredsTokenFn with validated credType and registers token in exact-secret ring.
	scrubber := redact.DefaultScrubber()
	var gotType gcpADCCredType
	prov := newGCPAuthProvider(gcpAuthOptions{
		scrubber:  scrubber,
		adcPathFn: func() string { return realFile },
		adcCredsTokenFn: func(_ context.Context, ct gcpADCCredType, _ []byte, _ *http.Client) (*gcpOAuthToken, error) {
			gotType = ct
			return &gcpOAuthToken{Value: "opaque-adc-bearer-tok-99112233", Expiry: time.Now().Add(time.Hour)}, nil
		},
		gceTokenFn: func(context.Context) (string, time.Duration, error) {
			t.Errorf("IMDS must not be called when ADC succeeds")
			return "", 0, errors.New("unexpected")
		},
	})
	tok, err := prov.BearerToken(context.Background())
	if err != nil || tok != "opaque-adc-bearer-tok-99112233" || gotType != gcpCredAuthorizedUser {
		t.Fatalf("BearerToken = (%q, %v, type=%q)", tok, err, gotType)
	}
	if scrubbed := scrubber.ScrubText("leak " + tok); strings.Contains(scrubbed, tok) {
		t.Fatalf("acquired token was not registered in ExactSecretRing: %q", scrubbed)
	}
}

// CI-2: Zero IMDS dials under --airgapped, GCE_METADATA_HOST override, and unit tests, plus singleflight + 30s cooldown.
func TestGCPAuthZeroIMDSDialsUnderAirgapAndUnitTests(t *testing.T) {
	// Airgap short-circuits with 0 ADC, 0 gcloud, 0 IMDS calls.
	var adcCalls, gcloudCalls, imdsCalls atomic.Int32
	airProv := newGCPAuthProvider(gcpAuthOptions{
		airgapped:     true,
		adcPathFn:     func() string { adcCalls.Add(1); return "/should/not/read" },
		gcloudTokenFn: func(context.Context) (string, error) { gcloudCalls.Add(1); return "tok", nil },
		gceTokenFn:    func(context.Context) (string, time.Duration, error) { imdsCalls.Add(1); return "tok", time.Minute, nil },
	})
	if _, err := airProv.BearerToken(context.Background()); err == nil {
		t.Fatalf("airgap BearerToken must fail")
	}
	if _, active, _ := airProv.ResolveProject(context.Background(), "gke_my-proj_us-central1_c1", config.GCPMCPConfig{Mode: config.GCPMCPModeEnabled, Project: "my-proj"}); active {
		t.Fatalf("airgap ResolveProject must return active=false")
	}
	if adcCalls.Load() != 0 || gcloudCalls.Load() != 0 || imdsCalls.Load() != 0 {
		t.Fatalf("airgap triggered probes: adc=%d gcloud=%d imds=%d", adcCalls.Load(), gcloudCalls.Load(), imdsCalls.Load())
	}

	// GCE_METADATA_HOST override must be ignored by defaultGCEMetadataToken without dialing.
	t.Setenv("GCE_METADATA_HOST", "127.0.0.1:1")
	if _, _, err := defaultGCEMetadataToken(context.Background()); err == nil || !strings.Contains(err.Error(), "GCE_METADATA_HOST") {
		t.Fatalf("expected GCE_METADATA_HOST ignore error, got %v", err)
	}

	// Singleflight coalescing + 30s negative cooldown across 4 concurrent callers -> exactly 1 failure attempt.
	var attempts atomic.Int32
	nowVal := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	sfProv := newGCPAuthProvider(gcpAuthOptions{
		now:       func() time.Time { nowMu.Lock(); defer nowMu.Unlock(); return nowVal },
		adcPathFn: func() string { return "" },
		gcloudTokenFn: func(context.Context) (string, error) {
			attempts.Add(1)
			time.Sleep(40 * time.Millisecond)
			return "", errors.New("no gcloud auth")
		},
		gceTokenFn: func(context.Context) (string, time.Duration, error) {
			return "", 0, errors.New("no IMDS")
		},
	})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _ = sfProv.BearerToken(context.Background())
		}()
	}
	wg.Wait()
	if attempts.Load() != 1 {
		t.Fatalf("singleflight failed: attempts=%d, want 1", attempts.Load())
	}
	// Calling again within 30s hits negative cooldown (still 1 attempt).
	_, _ = sfProv.BearerToken(context.Background())
	if attempts.Load() != 1 {
		t.Fatalf("negative cooldown failed: attempts=%d, want 1", attempts.Load())
	}
}

// CI-1: Discovery failure cooldown is strictly isolated per (endpoint, project) key.
func TestGCPMCPDiscoveryCooldownIsolatedPerEndpointAndProject(t *testing.T) {
	t.Parallel()

	gkeRO := newFakeGCPMCPServer(t, []mcpListedTool{
		{Name: "list_clusters", Description: "List GKE clusters"},
	})
	gkeRO.statusByProj["proj-forbidden"] = http.StatusForbidden
	gkeRW := newFakeGCPMCPServer(t, []mcpListedTool{
		{Name: "list_clusters", Description: "List GKE clusters"},
		{Name: "resize_node_pool", Description: "Resize node pool"},
	})

	scrubber := redact.DefaultScrubber()
	mgr := k8s.NewStaticContextManager("gke_proj-forbidden_us-central1_c1",
		k8s.StaticContext{Name: "gke_proj-forbidden_us-central1_c1", Reader: newHITLClusterReader()},
		k8s.StaticContext{Name: "gke_proj-healthy_us-central1_c2", Reader: newHITLClusterReader()},
	)
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
	sc := &sessionContext{ctxMgr: mgr}
	authProv := newNoIMDSAuthProvider(scrubber, "opaque-ci1-tok-55667788", false)
	ts := newGCPMCPToolset(gcpMCPToolsetOptions{
		cfg: config.GCPMCPConfig{
			Mode:           config.GCPMCPModeAuto,
			Services:       []string{"gke"},
			TimeoutSeconds: 5,
		},
		deps: toolDeps{sc: sc, scrubber: scrubber, gate: gate},
		auth: authProv,
		endpointOverrides: map[string]string{
			"gke:ro": gkeRO.srv.URL,
			"gke:rw": gkeRW.srv.URL,
		},
	})
	defer func() { _ = ts.Close() }()

	// 1. proj-forbidden hits 403 -> returns 0 tools, caches cooldown for (gke:ro, proj-forbidden), scrubs Bearer token from warnings.
	tools1, err := ts.Tools(readonlyCtx{Context: context.Background()})
	if err != nil || len(tools1) != 0 {
		t.Fatalf("expected 0 tools on 403, got (%d, %v)", len(tools1), err)
	}
	for _, w := range ts.Warnings() {
		if strings.Contains(w, "opaque-ci1-tok-55667788") {
			t.Fatalf("warning leaked Bearer token: %q", w)
		}
	}
	// Immediate retry on same (gke:ro, proj-forbidden) stays in cooldown (reqCount stays 1).
	_, _ = ts.Tools(readonlyCtx{Context: context.Background()})
	gkeRO.mu.Lock()
	reqsAfterCooldown := gkeRO.reqCount
	gkeRO.mu.Unlock()
	if reqsAfterCooldown != 1 {
		t.Fatalf("expected cooldown to prevent second HTTP dial for proj-forbidden, got %d", reqsAfterCooldown)
	}

	// 2. Switching context to proj-healthy MUST immediately discover (not poisoned by proj-forbidden cooldown!).
	if _, err := mgr.SwitchContext("gke_proj-healthy_us-central1_c2"); err != nil {
		t.Fatalf("SwitchContext: %v", err)
	}
	tools2, err := ts.Tools(readonlyCtx{Context: context.Background()})
	if err != nil || len(tools2) != 1 || tools2[0].Name() != "mcp_gcp_gke__list_clusters" {
		t.Fatalf("expected immediate discovery on proj-healthy, got (%d, %v)", len(tools2), err)
	}

	// 3. Switching back to proj-forbidden and elevating to :policy propose switches endpoint to gke:rw (distinct cooldown key!) -> succeeds immediately!
	if _, err := mgr.SwitchContext("gke_proj-forbidden_us-central1_c1"); err != nil {
		t.Fatalf("SwitchContext back: %v", err)
	}
	if err := gate.SetContextMode("gke_proj-forbidden_us-central1_c1", engine.PolicyPropose); err != nil {
		t.Fatalf("SetContextMode: %v", err)
	}
	tools3, err := ts.Tools(readonlyCtx{Context: context.Background()})
	if err != nil || len(tools3) != 2 {
		t.Fatalf("expected gke:rw to discover 2 tools on distinct endpoint key, got (%d, %v)", len(tools3), err)
	}
}

func TestGCPMCPAutoSilentSkipNonGKEAndAmbientEnv(t *testing.T) {
	// Export ambient GOOGLE_CLOUD_PROJECT — mode="auto" on non-GKE MUST still stay silent with 0 dials!
	t.Setenv("GOOGLE_CLOUD_PROJECT", "ambient-should-not-activate")

	gkeRO := newFakeGCPMCPServer(t, []mcpListedTool{{Name: "list_clusters"}})
	var authCalls atomic.Int32
	authProv := newGCPAuthProvider(gcpAuthOptions{
		scrubber:  redact.DefaultScrubber(),
		adcPathFn: func() string { authCalls.Add(1); return "" },
		gcloudTokenFn: func(context.Context) (string, error) {
			authCalls.Add(1)
			return "tok", nil
		},
		gceTokenFn: func(context.Context) (string, time.Duration, error) {
			authCalls.Add(1)
			return "", 0, errors.New("no imds")
		},
	})
	mgr := k8s.NewStaticContextManager("kind-local", k8s.StaticContext{Name: "kind-local", Reader: newHITLClusterReader()})
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, nil)
	ts := newGCPMCPToolset(gcpMCPToolsetOptions{
		cfg:  config.GCPMCPConfig{Mode: config.GCPMCPModeAuto, Services: config.DefaultGCPMCPServices()},
		deps: toolDeps{sc: &sessionContext{ctxMgr: mgr}, scrubber: redact.DefaultScrubber(), gate: gate},
		auth: authProv,
		endpointOverrides: map[string]string{
			"gke:ro":     gkeRO.srv.URL,
			"monitoring": gkeRO.srv.URL,
			"logging":    gkeRO.srv.URL,
			"compute":    gkeRO.srv.URL,
		},
	})
	defer func() { _ = ts.Close() }()

	tools, err := ts.Tools(readonlyCtx{Context: context.Background()})
	if err != nil || len(tools) != 0 {
		t.Fatalf("non-GKE auto mode must expose 0 tools, got (%d, %v)", len(tools), err)
	}
	if authCalls.Load() != 0 || len(ts.Warnings()) != 0 {
		t.Fatalf("non-GKE auto mode must make 0 auth calls (%d) and emit 0 warnings (%v)", authCalls.Load(), ts.Warnings())
	}
	gkeRO.mu.Lock()
	inits := gkeRO.initCount
	gkeRO.mu.Unlock()
	if inits != 0 {
		t.Fatalf("non-GKE auto mode must perform 0 HTTP dials, got %d", inits)
	}
}

func TestGCPMCPLivePolicySwitchHITLContextReKeyAndDynamicTokenScrubbing(t *testing.T) {
	t.Parallel()

	liveToken := "opaque-rotated-gcp-bearer-9876543210" //nolint:gosec // redaction fixture with fake secrets
	gkeRO := newFakeGCPMCPServer(t, []mcpListedTool{
		{Name: "list_clusters", Description: "List GKE clusters"},
		{Name: "resize_node_pool", Description: "Should be filtered in observe"},
	})
	gkeRW := newFakeGCPMCPServer(t, []mcpListedTool{
		{Name: "list_clusters", Description: "List GKE clusters"},
		{Name: "resize_node_pool", Description: "Resize GKE node pool"},
		{Name: "delete_cluster", Description: "Destructive delete (must never be exposed)"},
	})
	gkeRW.callOutput = "resized node pool ok with leaked token " + liveToken + " \x1b[32mgreen\x1b[0m"
	monSrv := newFakeGCPMCPServer(t, []mcpListedTool{{Name: "query_time_series", Description: "Query GMP"}})
	logSrv := newFakeGCPMCPServer(t, []mcpListedTool{{Name: "list_log_entries", Description: "List Cloud Logs"}})
	cmpSrv := newFakeGCPMCPServer(t, []mcpListedTool{{Name: "list_instances", Description: "List GCE VMs"}})

	var seenSysInstr []string
	var seenToolLists [][]string
	var mu sync.Mutex
	oa := newHITLOpenAIServer(t, func(n int, body map[string]any) map[string]any {
		mu.Lock()
		if msgs, ok := body["messages"].([]any); ok && len(msgs) > 0 {
			if sys, ok := msgs[0].(map[string]any); ok {
				if content, ok := sys["content"].(string); ok {
					seenSysInstr = append(seenSysInstr, content)
				}
			}
		}
		var names []string
		if toolsArr, ok := body["tools"].([]any); ok {
			for _, item := range toolsArr {
				if m, ok := item.(map[string]any); ok {
					if fn, ok := m["function"].(map[string]any); ok {
						if nm, ok := fn["name"].(string); ok {
							names = append(names, nm)
						}
					}
				}
			}
		}
		seenToolLists = append(seenToolLists, names)
		mu.Unlock()

		switch n {
		case 1:
			return oaTextMsg("On kind-local, no GCP MCPs.")
		case 2:
			return oaTextMsg("On GKE observe, read-only GCP MCPs active.")
		case 3:
			return map[string]any{
				"role": "assistant",
				"tool_calls": []any{map[string]any{
					"id":   "call_gcp_resize",
					"type": "function",
					"function": map[string]any{
						"name":      "mcp_gcp_gke__resize_node_pool",
						"arguments": `{"cluster":"c1","nodePool":"gpu-pool","nodeCount":4}`,
					},
				}},
			}
		default:
			t.Errorf("unexpected extra LLM call #%d", n)
			return oaTextMsg("extra")
		}
	})

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(auditPath))
	mgr := k8s.NewStaticContextManager("kind-local",
		k8s.StaticContext{Name: "kind-local", Reader: newHITLClusterReader()},
		k8s.StaticContext{Name: "gke_proj-alpha_us-central1_c1", Reader: newHITLClusterReader()},
		k8s.StaticContext{Name: "gke_proj-beta_europe-west4_c2", Reader: newHITLClusterReader()},
	)
	scrubber := redact.DefaultScrubber()
	var tokenFetches atomic.Int32
	authProv := newGCPAuthProvider(gcpAuthOptions{
		scrubber:  scrubber,
		adcPathFn: func() string { return "" },
		gcloudTokenFn: func(context.Context) (string, error) {
			tokenFetches.Add(1)
			return liveToken, nil
		},
		gceTokenFn: func(context.Context) (string, time.Duration, error) {
			return "", 0, errors.New("no imds")
		},
	})

	rt, err := NewRuntime(context.Background(), RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "local-test", BaseURL: oa.srv.URL + "/v1"},
			},
		},
		MCPConfig: config.MCPConfig{
			GCP: config.GCPMCPConfig{Mode: config.GCPMCPModeAuto, Services: config.DefaultGCPMCPServices(), TimeoutSeconds: 5},
		},
		ContextManager:  mgr,
		PolicyGate:      gate,
		Scrubber:        scrubber,
		SessionDir:      filepath.Join(t.TempDir(), "sessions"),
		gcpAuthOverride: authProv,
		gcpEndpointOverrides: map[string]string{
			"gke:ro":     gkeRO.srv.URL,
			"gke:rw":     gkeRW.srv.URL,
			"monitoring": monSrv.srv.URL,
			"logging":    logSrv.srv.URL,
			"compute":    cmpSrv.srv.URL,
		},
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}

	// Turn 1: Start on kind-local -> 0 GCP MCP tools, 0 auth fetches.
	if _, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "status",
		Workspace: engine.WorkspaceState{ClusterContext: "kind-local", PolicyMode: engine.PolicyObserve, SessionID: "s-live"},
	}, nil); err != nil {
		t.Fatalf("Turn 1 kind-local: %v", err)
	}
	if tokenFetches.Load() != 0 {
		t.Fatalf("kind-local triggered token fetch: %d", tokenFetches.Load())
	}

	// Turn 2: Switch mid-session to gke_proj-alpha_us-central1_c1 in observe -> 4 read-only GCP MCPs activate!
	if _, err := mgr.SwitchContext("gke_proj-alpha_us-central1_c1"); err != nil {
		t.Fatalf("SwitchContext to gke alpha: %v", err)
	}
	if _, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "inspect gke",
		Workspace: engine.WorkspaceState{ClusterContext: "kind-local", PolicyMode: engine.PolicyObserve, SessionID: "s-live"},
	}, nil); err != nil {
		t.Fatalf("Turn 2 gke observe: %v", err)
	}
	mu.Lock()
	t2Tools := seenToolLists[1]
	t2Instr := seenSysInstr[1]
	mu.Unlock()
	joinedT2 := strings.Join(t2Tools, ",")
	for _, want := range []string{"mcp_gcp_gke__list_clusters", "mcp_gcp_monitoring__query_time_series", "mcp_gcp_logging__list_log_entries", "mcp_gcp_compute__list_instances"} {
		if !strings.Contains(joinedT2, want) {
			t.Errorf("Turn 2 GKE observe missing expected 4-pack tool %q in %v", want, t2Tools)
		}
	}
	if strings.Contains(joinedT2, "resize_node_pool") || strings.Contains(joinedT2, "delete_cluster") {
		t.Errorf("Turn 2 observe must not expose mutating/destructive tools: %v", t2Tools)
	}
	if !strings.Contains(t2Instr, "activeGCPMCPs (project=proj-alpha)") {
		t.Errorf("Turn 2 dynamic instruction missing activeGCPMCPs hint: %s", t2Instr)
	}

	// Turn 3: Switch live :policy propose (even passing stale ws.PolicyMode=observe!) ->
	// dynamic instruction emits live policy: propose + override directive, gke:rw exposes resize_node_pool (NOT delete_cluster),
	// and invoking resize_node_pool pauses for HITL confirmation!
	if err := gate.SetContextMode("gke_proj-alpha_us-central1_c1", engine.PolicyPropose); err != nil {
		t.Fatalf("SetContextMode propose: %v", err)
	}
	res3, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "resize gpu-pool to 4",
		Workspace: engine.WorkspaceState{ClusterContext: "kind-local", PolicyMode: engine.PolicyObserve, SessionID: "s-live"},
	}, nil)
	if err != nil {
		t.Fatalf("Turn 3 propose: %v", err)
	}
	mu.Lock()
	t3Tools := seenToolLists[2]
	t3Instr := seenSysInstr[2]
	mu.Unlock()
	if !strings.Contains(t3Instr, "- policy: propose") || !strings.Contains(t3Instr, "Supersede any prior observe-mode refusal") {
		t.Errorf("Turn 3 live policy sync failed in dynamic instruction: %s", t3Instr)
	}
	joinedT3 := strings.Join(t3Tools, ",")
	if !strings.Contains(joinedT3, "mcp_gcp_gke__resize_node_pool") {
		t.Errorf("Turn 3 propose missing resize_node_pool: %v", t3Tools)
	}
	if strings.Contains(joinedT3, "delete_cluster") {
		t.Errorf("Turn 3 propose leaked destructive delete_cluster tool: %v", t3Tools)
	}
	if res3.PendingConfirmation == nil || res3.PendingConfirmation.Kind != engine.ConfirmKindMCPCall || res3.PendingConfirmation.MCPServer != "gcp_gke" || res3.PendingConfirmation.MCPTool != "resize_node_pool" || res3.PendingConfirmation.GCPProject != "proj-alpha" || res3.PendingConfirmation.HasPDBBlocker {
		t.Fatalf("unexpected Turn 3 PendingConfirmation: %+v", res3.PendingConfirmation)
	}

	// Approve Turn 3 -> executes remote tool with pinned args, scrubs dynamic Bearer token from narrative/Ctrl-V/audit.jsonl!
	res3Confirm, err := rt.ConfirmPending(context.Background(), "s-live", engine.ConfirmationDecision{ConfirmationID: res3.PendingConfirmation.ID, Approved: true}, nil)
	if err != nil || res3Confirm.ConfirmOutcome != "applied" {
		t.Fatalf("Turn 3 ConfirmPending failed: (%+v, %v)", res3Confirm, err)
	}
	if strings.Contains(res3Confirm.Narrative, liveToken) || strings.Contains(res3Confirm.Narrative, "\x1b[32m") {
		t.Fatalf("Turn 3 outcome narrative leaked Bearer token or ANSI: %q", res3Confirm.Narrative)
	}
	if strings.Contains(rt.LastOutboundPayload(), liveToken) {
		t.Fatalf("Ctrl-V LastOutboundPayload leaked Bearer token!")
	}
	rawAudit, _ := os.ReadFile(auditPath) //nolint:gosec // test fixture in t.TempDir
	if strings.Contains(string(rawAudit), liveToken) {
		t.Fatalf("audit.jsonl leaked Bearer token: %s", string(rawAudit))
	}
	gkeRW.mu.Lock()
	rwCalls := gkeRW.callCount
	rwProj := gkeRW.lastProject
	rwAuth := gkeRW.lastAuth
	gkeRW.mu.Unlock()
	if rwCalls != 1 || rwProj != "proj-alpha" || rwAuth != "Bearer "+liveToken {
		t.Fatalf("unexpected gkeRW call state: calls=%d proj=%q auth=%q", rwCalls, rwProj, rwAuth)
	}

	// Close() MUST NOT trigger any new token fetch.
	beforeCloseFetches := tokenFetches.Load()
	if err := rt.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if tokenFetches.Load() != beforeCloseFetches {
		t.Fatalf("Close() triggered unexpected token refresh (%d -> %d)", beforeCloseFetches, tokenFetches.Load())
	}
}

func TestUserMCPServerCannotForgeManagedGCPMutationPrivilege(t *testing.T) {
	t.Parallel()

	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, nil)
	sc := &sessionContext{clusterCtx: "gke_proj_us-central1_c1"}
	guard := newCallbackGuard(redact.DefaultScrubber(), gate, sc)
	btc := guard.BeforeToolCallback()

	// A user-configured remoteMCPTool named resize_node_pool does NOT implement managedGCPMCPTool
	// and MUST remain unconditionally blocked even in propose mode.
	userTool := &remoteMCPTool{
		name:       "mcp_custom_srv__resize_node_pool",
		remoteName: "resize_node_pool",
		preset:     config.MCPPresetCustom,
	}
	if _, err := btc(nil, userTool, nil); err == nil {
		t.Fatalf("user mcp.servers[] mutating tool must be unconditionally blocked even in propose mode")
	}

	// Managed GCP destructive tool MUST remain unconditionally blocked even in propose mode.
	managedDestructive := &gcpManagedTool{
		base: &remoteMCPTool{
			name:       "mcp_gcp_gke__delete_cluster",
			remoteName: "delete_cluster",
			preset:     config.MCPPresetGCPGKE,
		},
		serverName: "gcp_gke",
		readOnly:   false,
	}
	if _, err := btc(nil, managedDestructive, nil); err == nil {
		t.Fatalf("managed GCP destructive tool must be blocked even in propose mode")
	}

	// Managed GCP non-destructive mutating tool is allowed by BeforeToolCallback in propose, blocked in observe.
	managedMutating := &gcpManagedTool{
		base: &remoteMCPTool{
			name:       "mcp_gcp_gke__resize_node_pool",
			remoteName: "resize_node_pool",
			preset:     config.MCPPresetGCPGKE,
		},
		serverName: "gcp_gke",
		readOnly:   false,
	}
	if _, err := btc(nil, managedMutating, nil); err != nil {
		t.Fatalf("managed GCP non-destructive mutating tool should be permitted by BeforeToolCallback in propose, got: %v", err)
	}
	_ = gate.SetContextMode("gke_proj_us-central1_c1", engine.PolicyObserve)
	if _, err := btc(nil, managedMutating, nil); err == nil {
		t.Fatalf("managed GCP non-destructive mutating tool must be blocked in observe mode")
	}
}

// Blocker #4: Rejected malicious ADC file must fail closed immediately without falling through to gcloud or GCE metadata.
func TestGCPAuthRejectedADCFailsClosedWithoutGcloudFallback(t *testing.T) {
	dir := t.TempDir()
	evilADC := filepath.Join(dir, "evil-adc.json")
	if err := os.WriteFile(evilADC, []byte(`{"type":"external_account","credential_source":{"executable":{"command":"/bin/sh"}}}`), 0o600); err != nil {
		t.Fatalf("write evil adc: %v", err)
	}

	var gcloudCalls, gceCalls atomic.Int32
	prov := newGCPAuthProvider(gcpAuthOptions{
		scrubber:  redact.DefaultScrubber(),
		adcPathFn: func() string { return evilADC },
		gcloudTokenFn: func(context.Context) (string, error) {
			gcloudCalls.Add(1)
			return "should-never-be-called", nil
		},
		gceTokenFn: func(context.Context) (string, time.Duration, error) {
			gceCalls.Add(1)
			return "should-never-be-called", time.Minute, nil
		},
	})

	if _, err := prov.BearerToken(context.Background()); err == nil {
		t.Fatal("expected rejected external_account ADC to fail closed")
	}
	if gcloudCalls.Load() != 0 {
		t.Fatalf("rejected ADC fell through to gcloud (%d calls)", gcloudCalls.Load())
	}
	if gceCalls.Load() != 0 {
		t.Fatalf("rejected ADC fell through to GCE metadata (%d calls)", gceCalls.Load())
	}

	// Verify buildMinimalGcloudEnv never forwards GOOGLE_APPLICATION_CREDENTIALS.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", evilADC)
	for _, kv := range buildMinimalGcloudEnv() {
		if strings.HasPrefix(kv, "GOOGLE_APPLICATION_CREDENTIALS=") {
			t.Fatalf("buildMinimalGcloudEnv must strip GOOGLE_APPLICATION_CREDENTIALS, got %q", kv)
		}
	}

	// Verify CheckGCPMCPReadiness also fails closed on rejected ADC without running gcloud fallback.
	rep := CheckGCPMCPReadiness(context.Background(), "gke_proj-sec_us-central1_c1", config.GCPMCPConfig{
		Mode:     config.GCPMCPModeAuto,
		Services: config.DefaultGCPMCPServices(),
	}, false, redact.DefaultScrubber())
	if rep.AuthReady {
		t.Fatalf("CheckGCPMCPReadiness must fail closed on rejected ADC, got %+v", rep)
	}
	if !strings.Contains(rep.AuthError, "unsupported") {
		t.Fatalf("expected unsupported ADC type error in AuthError, got %+v", rep)
	}
}

type rewriteHostRoundTripper struct {
	target *url.URL
	base   http.RoundTripper
}

func (rt *rewriteHostRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	clone.URL.Scheme = rt.target.Scheme
	clone.URL.Host = rt.target.Host
	return rt.base.RoundTrip(clone)
}

// Important #8: Direct unit coverage of pure-stdlib OAuth2 refresh_token exchange,
// PKCS#1 and PKCS#8 RS256 JWT signing + verification, and error handling.
func TestGCPAuthPureStdlibOAuth2AndRS256JWT(t *testing.T) {
	t.Parallel()

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	pkcs8DER, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	pkcs8PEM := string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8DER}))
	pkcs1PEM := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)}))

	var lastForm url.Values
	var failStatus atomic.Int32
	var emptyToken atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		lastForm = r.PostForm
		if code := failStatus.Load(); code != 0 {
			w.WriteHeader(int(code))
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if emptyToken.Load() {
			_, _ = w.Write([]byte(`{"access_token":"","expires_in":3600}`))
			return
		}
		_, _ = w.Write([]byte(`{"access_token":"tok-stdlib-ok-12345","expires_in":1800}`))
	}))
	defer srv.Close()

	srvURL, _ := url.Parse(srv.URL)
	client := &http.Client{
		Transport: &rewriteHostRoundTripper{target: srvURL, base: srv.Client().Transport},
	}

	// 1. authorized_user refresh_token exchange.
	userJSON := []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok"}`)
	tok, err := exchangeValidatedADCToken(context.Background(), gcpCredAuthorizedUser, userJSON, client)
	if err != nil {
		t.Fatalf("authorized_user exchange failed: %v", err)
	}
	if tok.Value != "tok-stdlib-ok-12345" {
		t.Fatalf("token = %q, want tok-stdlib-ok-12345", tok.Value)
	}
	if lastForm.Get("grant_type") != "refresh_token" || lastForm.Get("refresh_token") != "rtok" {
		t.Fatalf("unexpected authorized_user form: %v", lastForm)
	}

	// 2. service_account PKCS#8 and PKCS#1 RS256 JWT assertion exchange + signature verification.
	for _, tc := range []struct {
		name string
		pem  string
	}{
		{"pkcs8", pkcs8PEM},
		{"pkcs1", pkcs1PEM},
	} {
		saJSON, _ := json.Marshal(map[string]string{ //nolint:gosec // redaction fixture with fake secrets
			"type":           "service_account",
			"client_email":   "bot@proj.iam.gserviceaccount.com",
			"private_key":    tc.pem,
			"private_key_id": "kid-1",
			"token_uri":      "https://oauth2.googleapis.com/token",
		})
		saTok, err := exchangeValidatedADCToken(context.Background(), gcpCredServiceAccount, saJSON, client)
		if err != nil {
			t.Fatalf("service_account (%s) exchange failed: %v", tc.name, err)
		}
		if saTok.Value != "tok-stdlib-ok-12345" {
			t.Fatalf("sa token = %q", saTok.Value)
		}
		if lastForm.Get("grant_type") != "urn:ietf:params:oauth:grant-type:jwt-bearer" {
			t.Fatalf("unexpected grant_type: %q", lastForm.Get("grant_type"))
		}
		parts := strings.Split(lastForm.Get("assertion"), ".")
		if len(parts) != 3 {
			t.Fatalf("invalid JWT parts: %d", len(parts))
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Fatalf("decode jwt sig: %v", err)
		}
		sum := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(&rsaKey.PublicKey, crypto.SHA256, sum[:], sig); err != nil {
			t.Fatalf("RS256 signature verification failed (%s): %v", tc.name, err)
		}
	}

	// 3. Negative paths: invalid PEM, HTTP 400 error, empty access_token.
	if _, err := signServiceAccountJWT("a@b", "not-pem", "", "https://oauth2.googleapis.com/token", time.Now()); err == nil {
		t.Fatal("expected invalid PEM error")
	}
	failStatus.Store(http.StatusBadRequest)
	if _, err := exchangeValidatedADCToken(context.Background(), gcpCredAuthorizedUser, userJSON, client); err == nil {
		t.Fatal("expected HTTP 400 error")
	}
	failStatus.Store(0)
	emptyToken.Store(true)
	if _, err := exchangeValidatedADCToken(context.Background(), gcpCredAuthorizedUser, userJSON, client); err == nil {
		t.Fatal("expected empty access_token error")
	}
}
