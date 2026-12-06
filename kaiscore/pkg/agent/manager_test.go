package agent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestAgentAirgapSanitizationAndRuntimeIsBusy(t *testing.T) {
	t.Parallel()

	// 1. Hardened isLocalURL blocks cloud metadata SSRF, IPv4-mapped IPv6, and non-HTTP schemes.
	blockedURLs := []string{
		"",
		"http://metadata.google.internal/computeMetadata/v1",
		"http://169.254.169.254/latest/meta-data",
		"http://[fd00:ec2::254]/latest/meta-data",
		"http://[::ffff:169.254.169.254]/latest/meta-data",
		"http://[fe80::1]/v1",
		"ftp://localhost/v1",
		"file:///etc/passwd",
		"unix:///var/run/ollama.sock",
		"https://api.openai.com/v1",
	}
	for _, raw := range blockedURLs {
		if isLocalURL(raw) {
			t.Errorf("isLocalURL(%q) = true, want false", raw)
		}
	}
	allowedURLs := []string{
		"http://127.0.0.1:11434/v1",
		"http://localhost:11434/v1",
		"http://[::1]:11434/v1",
		"https://vllm.corp.internal/v1",
		"http://ollama.mesh.local:11434/v1",
		"http://10.20.30.40:8000/v1",
	}
	for _, raw := range allowedURLs {
		if !isLocalURL(raw) {
			t.Errorf("isLocalURL(%q) = false, want true", raw)
		}
	}

	// 2. sanitizeEndpointURL strips userinfo, query, and fragment on valid & malformed URLs.
	for _, raw := range []string{
		"http://alice:pw_leak_1@127.0.0.1:11434/v1?api_key=q_leak_1#frag_leak_1",
		"https://bob:pw_leak_2@bad host/v1?token=q_leak_2#frag_leak_2",
	} {
		sanitized := sanitizeEndpointURL(raw)
		for _, leak := range []string{"alice", "bob", "pw_leak", "q_leak", "frag_leak", "?", "#"} {
			if strings.Contains(sanitized, leak) {
				t.Errorf("sanitizeEndpointURL(%q) = %q leaked %q", raw, sanitized, leak)
			}
		}
	}

	// 3. airgapCheck, BuildModel, ListConfiguredModels, CheckConfiguredModels never leak URL secrets.
	secretProf := engine.ModelProfile{ //nolint:gosec // synthetic test URL verifying credential redaction
		Name:     "meta",
		Provider: engine.ProviderGemini,
		Model:    "gemini-3.8-flash",
		BaseURL:  "http://alice:pw_leak_3@metadata.google.internal/v1?token=q_leak_3#frag_leak_3",
	}
	if err := airgapCheck(secretProf); err == nil {
		t.Fatalf("airgapCheck(metadata) succeeded, want error")
	} else {
		for _, leak := range []string{"pw_leak_3", "q_leak_3", "frag_leak_3"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("airgapCheck error leaked %q: %v", leak, err)
			}
		}
	}
	if _, err := BuildModel(context.Background(), secretProf, "", nil); err == nil {
		t.Fatalf("BuildModel(non-local without key) succeeded, want error")
	} else {
		for _, leak := range []string{"pw_leak_3", "q_leak_3", "frag_leak_3"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("BuildModel error leaked %q: %v", leak, err)
			}
		}
	}

	aiCfg := config.AIConfig{
		Profiles: map[string]engine.ModelProfile{
			"meta": secretProf,
		},
	}
	listed := ListConfiguredModels(aiCfg, true)
	if len(listed) != 1 || listed[0].AirgappedAllowed {
		t.Fatalf("ListConfiguredModels unexpected: %+v", listed)
	}
	for _, leak := range []string{"pw_leak_3", "q_leak_3", "frag_leak_3"} {
		if strings.Contains(listed[0].Endpoint, leak) {
			t.Errorf("ListConfiguredModels.Endpoint leaked %q: %q", leak, listed[0].Endpoint)
		}
	}
	checked := CheckConfiguredModels(context.Background(), aiCfg, true, nil)
	if len(checked) != 1 || checked[0].AirgappedAllowed {
		t.Fatalf("CheckConfiguredModels unexpected: %+v", checked)
	}
	for _, leak := range []string{"pw_leak_3", "q_leak_3", "frag_leak_3"} {
		if strings.Contains(checked[0].Endpoint, leak) || strings.Contains(checked[0].Message, leak) {
			t.Errorf("CheckConfiguredModels leaked %q: %+v", leak, checked[0])
		}
	}

	// 4. Runtime.IsBusy tracks both Analyze and ConfirmPending rollout watch cleanly.
	analyzeStarted := make(chan struct{})
	analyzeRelease := make(chan struct{})
	var callNum atomic.Int32
	outerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		var msg map[string]any
		switch callNum.Add(1) {
		case 1:
			close(analyzeStarted)
			<-analyzeRelease
			msg = map[string]any{"role": "assistant", "content": "analyze done"}
		case 2:
			args, _ := json.Marshal(map[string]any{
				"resource":  "deployments",
				"namespace": "prod",
				"name":      "api",
				"patchJson": `{"spec":{"replicas":4}}`,
			})
			msg = map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{map[string]any{
					"id":       "call_busy_apply",
					"type":     "function",
					"function": map[string]any{"name": "apply_resource_patch", "arguments": string(args)},
				}},
			}
		default:
			msg = map[string]any{"role": "assistant", "content": "confirmed"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-busy",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       msg,
			}},
		})
	}))
	defer outerSrv.Close()

	reader := newHITLClusterReader()
	gate := policy.NewGate(config.PolicyConfig{
		DefaultMode:      engine.PolicyPropose,
		ContextOverrides: map[string]engine.PolicyMode{"dev-gke": engine.PolicyPropose},
	}, false, policy.NewAuditStore(t.TempDir()+"/audit.jsonl"))
	rt, err := NewRuntime(context.Background(), RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "gemma-4", BaseURL: outerSrv.URL},
			},
		},
		Airgapped:           true,
		Reader:              reader,
		PolicyGate:          gate,
		Scrubber:            redact.DefaultScrubber(),
		ClusterContext:      "dev-gke",
		SessionDir:          t.TempDir(),
		RolloutWatchTimeout: 5 * time.Second,
		RolloutPollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer func() { _ = rt.Close() }()

	if rt.IsBusy() {
		t.Fatalf("expected new Runtime.IsBusy() == false")
	}

	analyzeDone := make(chan error, 1)
	go func() {
		_, aErr := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
			Query:     "status check",
			Workspace: engine.WorkspaceState{ClusterContext: "dev-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-busy-1"},
		}, nil)
		analyzeDone <- aErr
	}()
	<-analyzeStarted
	if !rt.IsBusy() {
		t.Errorf("expected Runtime.IsBusy() == true during Analyze")
	}
	close(analyzeRelease)
	if aErr := <-analyzeDone; aErr != nil {
		t.Fatalf("Analyze #1 failed: %v", aErr)
	}
	if rt.IsBusy() {
		t.Errorf("expected Runtime.IsBusy() == false after Analyze")
	}

	// Turn 1 HITL pause -> Turn 2 ConfirmPending blocks inside rollout watch -> IsBusy() == true.
	res1, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api to 4",
		Workspace: engine.WorkspaceState{ClusterContext: "dev-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-busy-2"},
	}, nil)
	if err != nil || res1.PendingConfirmation == nil {
		t.Fatalf("expected pending confirmation on Turn 1, res=%+v err=%v", res1, err)
	}

	watchStarted := make(chan struct{})
	watchBlocks := make(chan struct{})
	reader.mu.Lock()
	reader.watchBlocks = watchBlocks
	reader.onWatchPoll = func(pollNum int) {
		if pollNum == 1 {
			close(watchStarted)
		}
	}
	reader.mu.Unlock()

	confirmDone := make(chan error, 1)
	go func() {
		_, cErr := rt.ConfirmPending(context.Background(), "sess-busy-2", engine.ConfirmationDecision{
			ConfirmationID: res1.PendingConfirmation.ID,
			Approved:       true,
		}, nil)
		confirmDone <- cErr
	}()
	<-watchStarted
	if !rt.IsBusy() {
		t.Errorf("expected Runtime.IsBusy() == true during ConfirmPending rollout watch")
	}
	close(watchBlocks)
	if cErr := <-confirmDone; cErr != nil {
		t.Fatalf("ConfirmPending failed: %v", cErr)
	}
	if rt.IsBusy() {
		t.Errorf("expected Runtime.IsBusy() == false after ConfirmPending")
	}
}

func TestAgentAirgapBlocksCloudMetadataAndSanitizesEndpointErrors(t *testing.T) {
	t.Parallel()

	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"ok"}}]}`))
	}))
	defer localSrv.Close()

	mgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local-ok",
			Profiles: map[string]engine.ModelProfile{
				"local-ok": {
					Name:     "local-ok",
					Provider: engine.ProviderOpenAICompat,
					Model:    "gemma-4",
					BaseURL:  localSrv.URL + "/v1",
				},
				"local-with-secret-url": { //nolint:gosec // synthetic test URL verifying credential redaction
					Name:     "local-with-secret-url",
					Provider: engine.ProviderOpenAICompat,
					Model:    "gemma-4",
					BaseURL:  "http://alice:local_pw_1@127.0.0.1:11434/v1?api_key=local_q_1#local_frag_1",
				},
				"local-bad-fallback": {
					Name:            "local-bad-fallback",
					Provider:        engine.ProviderOpenAICompat,
					Model:           "gemma-4",
					BaseURL:         localSrv.URL + "/v1",
					FallbackProfile: "cloud-fb",
				},
				"cloud-fb": { //nolint:gosec // synthetic test URL verifying credential redaction
					Name:     "cloud-fb",
					Provider: engine.ProviderOpenAICompat,
					Model:    "gpt-cloud",
					BaseURL:  "https://bob:fb_pw_2@metadata.google.internal/v1?token=fb_q_2#fb_frag_2",
				},
				"router-meta": { //nolint:gosec // synthetic test URL verifying credential redaction
					Name:     "router-meta",
					Provider: engine.ProviderGeminiDecision,
					Model:    "gemini-decision-1",
					BaseURL:  "http://carol:rt_pw_3@169.254.169.254/decide?k=rt_q_3#rt_frag_3",
				},
			},
		},
		Airgapped:  true,
		SessionDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewModelManager: %v", err)
	}
	defer func() { _ = mgr.Close() }()

	models := mgr.ListModels()
	byProf := make(map[string]engine.ModelProfileInfo, len(models))
	for _, m := range models {
		byProf[m.Role+":"+m.Profile] = m
		for _, leak := range []string{"local_pw_1", "local_q_1", "local_frag_1", "fb_pw_2", "fb_q_2", "fb_frag_2", "rt_pw_3", "rt_q_3", "rt_frag_3"} {
			if strings.Contains(m.Endpoint, leak) {
				t.Errorf("ListModels endpoint for %s leaked %q: %q", m.Profile, leak, m.Endpoint)
			}
		}
	}
	if got := byProf["kopilot:local-bad-fallback"]; got.AirgappedAllowed {
		t.Errorf("local-bad-fallback must have AirgappedAllowed=false due to metadata fallbackProfile: %+v", got)
	}
	if got := byProf["router:router-meta"]; got.AirgappedAllowed {
		t.Errorf("router-meta must have AirgappedAllowed=false: %+v", got)
	}
	if got := byProf["kopilot:local-with-secret-url"]; !got.AirgappedAllowed {
		t.Errorf("local-with-secret-url should be airgap-allowed: %+v", got)
	}

	if err := mgr.SwitchKopilot(context.Background(), "local-bad-fallback"); err == nil {
		t.Fatalf("SwitchKopilot(local-bad-fallback) under --airgapped must fail")
	} else {
		for _, leak := range []string{"fb_pw_2", "fb_q_2", "fb_frag_2"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("SwitchKopilot error leaked %q: %v", leak, err)
			}
		}
	}
	if err := mgr.SwitchRouter("router-meta"); err == nil {
		t.Fatalf("SwitchRouter(router-meta) under --airgapped must fail")
	} else {
		for _, leak := range []string{"rt_pw_3", "rt_q_3", "rt_frag_3"} {
			if strings.Contains(err.Error(), leak) {
				t.Errorf("SwitchRouter error leaked %q: %v", leak, err)
			}
		}
	}
	prof, _, _ := mgr.ActiveKopilot()
	if prof != "local-ok" {
		t.Errorf("failed swaps must preserve active profile local-ok, got %q", prof)
	}
}

func TestModelManagerDegradedNilDeepAgentReturnsErrMissingAPIKeyAndStartupWarnings(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("TEST_DEGRADED_KOPILOT_KEY", "")
	t.Setenv("TEST_MISSING_MCP_KEY", "")

	// 1. Degraded ErrMissingAPIKey startup returns usable Tier-0 *ModelManager with DeepAgent() == nil.
	mgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "cloud",
			Profiles: map[string]engine.ModelProfile{
				"cloud": {
					Name:      "cloud",
					Provider:  engine.ProviderGemini,
					Model:     "gemini-3.8-flash",
					APIKeyEnv: "TEST_DEGRADED_KOPILOT_KEY",
				},
			},
		},
		SessionDir: t.TempDir(),
	})
	if !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("NewModelManager err = %v, want wrapped ErrMissingAPIKey", err)
	}
	if mgr == nil {
		t.Fatalf("expected non-nil usable Tier-0 *ModelManager on ErrMissingAPIKey")
	}
	defer func() { _ = mgr.Close() }()

	if da := mgr.DeepAgent(); da != nil {
		t.Fatalf("degraded ModelManager.DeepAgent() = %#v, want nil", da)
	}
	_, model, _ := mgr.ActiveKopilot()
	if model != "key missing" {
		t.Errorf("degraded ActiveKopilot() model = %q, want %q", model, "key missing")
	}
	if len(mgr.StartupWarnings()) != 0 {
		t.Errorf("expected zero startup warnings when degraded before MCP init, got %v", mgr.StartupWarnings())
	}

	// 2. Healthy local startup surfaces explicit user MCP startup warnings through ModelManager.
	localSrv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, _ *http.Request) {}))
	defer localSrv.Close()
	mgrWarn, warnErr := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "gemma-4", BaseURL: localSrv.URL + "/v1"},
			},
		},
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{{
				Name:      "pd-missing",
				Preset:    config.MCPPresetPagerDuty,
				Transport: config.MCPTransportHTTP,
				URL:       "http://127.0.0.1:19991/mcp",
				APIKeyEnv: "TEST_MISSING_MCP_KEY",
				ReadOnly:  true,
			}},
		},
		SessionDir: t.TempDir(),
	})
	if warnErr != nil {
		t.Fatalf("NewModelManager with explicit MCP warning failed: %v", warnErr)
	}
	defer func() { _ = mgrWarn.Close() }()
	if ws := mgrWarn.StartupWarnings(); len(ws) == 0 || !strings.Contains(strings.Join(ws, "; "), "pd-missing") {
		t.Errorf("StartupWarnings() = %v, want warning naming pd-missing", ws)
	}
}

func TestModelManagerRouterDefaultGeminiEnvKeyAndGracefulStartup(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")

	var seenKey atomic.Value
	seenKey.Store("")
	// Non-local transport test using custom HTTPClient RoundTripper so no external DNS/TLS runs.
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			seenKey.Store(r.Header.Get("x-goog-api-key"))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       http.NoBody,
			}, nil
		}),
	}

	// 1. Default Router without API key degrades gracefully (DecisionRouter() == nil, model == "off").
	mgrNoKey, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System1Profile: "s1-cloud",
			Profiles: map[string]engine.ModelProfile{
				"s1-cloud": {
					Name:     "s1-cloud",
					Provider: engine.ProviderGeminiDecision,
					Model:    "gemini-decision-1",
					BaseURL:  "https://decision.example.com/decide",
				},
			},
		},
		HTTPClient: mockClient,
	})
	if err != nil {
		t.Fatalf("NewModelManager with missing S1 key must degrade gracefully, got %v", err)
	}
	defer func() { _ = mgrNoKey.Close() }()
	if dr := mgrNoKey.DecisionRouter(); dr != nil {
		t.Fatalf("expected DecisionRouter() == nil when S1 lacks key, got %v", dr)
	}
	_, rModel, _ := mgrNoKey.ActiveRouter()
	if rModel != "off" {
		t.Errorf("ActiveRouter() model = %q, want off", rModel)
	}
	if err := mgrNoKey.SwitchRouter("s1-cloud"); !errors.Is(err, ErrMissingAPIKey) {
		t.Errorf("SwitchRouter(s1-cloud) without key err = %v, want ErrMissingAPIKey", err)
	}

	// 2. Setting GOOGLE_API_KEY (default Gemini fallback) enables startup & SwitchRouter with x-goog-api-key.
	t.Setenv("GOOGLE_API_KEY", "google-fallback-test-key")
	mgrWithKey, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System1Profile: "s1-cloud",
			Profiles: map[string]engine.ModelProfile{
				"s1-cloud": {
					Name:     "s1-cloud",
					Provider: engine.ProviderGeminiDecision,
					Model:    "gemini-decision-1",
					BaseURL:  "https://decision.example.com/decide",
				},
			},
		},
		HTTPClient: mockClient,
	})
	if err != nil {
		t.Fatalf("NewModelManager with GOOGLE_API_KEY failed: %v", err)
	}
	defer func() { _ = mgrWithKey.Close() }()
	dr := mgrWithKey.DecisionRouter()
	if dr == nil {
		t.Fatalf("expected non-nil DecisionRouter when GOOGLE_API_KEY is set")
	}
	_, _ = dr.Route(context.Background(), engine.DecisionRequest{Query: "pods"})
	if got, _ := seenKey.Load().(string); got != "google-fallback-test-key" {
		t.Errorf("DecisionRouter transmitted x-goog-api-key = %q, want google-fallback-test-key", got)
	}
}

func TestModelManagerSwitchCloseRaceBusyRefusalAndSameProfileNoOp(t *testing.T) {
	t.Setenv("GO_WANT_MCP_STDIO_HELPER", "1")

	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	tmp := t.TempDir()
	pidFileA := filepath.Join(tmp, "mcp-a.pid")
	registerPIDCleanup(t, pidFileA)

	busyStarted := make(chan struct{})
	busyRelease := make(chan struct{})
	var blockNext atomic.Bool
	var triggerHITL atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if blockNext.CompareAndSwap(true, false) {
			close(busyStarted)
			<-busyRelease
		}
		var msg map[string]any
		if triggerHITL.CompareAndSwap(true, false) {
			args, _ := json.Marshal(map[string]any{
				"resource":  "deployments",
				"namespace": "prod",
				"name":      "api",
				"patchJson": `{"spec":{"replicas":4}}`,
			})
			msg = map[string]any{
				"role":    "assistant",
				"content": nil,
				"tool_calls": []any{map[string]any{
					"id":       "call_mgr_apply",
					"type":     "function",
					"function": map[string]any{"name": "apply_resource_patch", "arguments": string(args)},
				}},
			}
		} else {
			msg = map[string]any{"role": "assistant", "content": "ok"}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-mgr",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       msg,
			}},
		})
	}))
	defer srv.Close()

	reader := newHITLClusterReader()
	ctxMgr := k8s.NewStaticContextManager("dev-gke", k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: reader})
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(tmp, "audit.jsonl")))

	mgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System1Profile: "s1-local",
			System2Profile: "p1",
			Profiles: map[string]engine.ModelProfile{
				"p1":       {Name: "p1", Provider: engine.ProviderOpenAICompat, Model: "model-1", BaseURL: srv.URL + "/v1"},
				"p2":       {Name: "p2", Provider: engine.ProviderOpenAICompat, Model: "model-2", BaseURL: srv.URL + "/v1"},
				"s1-local": {Name: "s1-local", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: srv.URL + "/decide"},
			},
		},
		MCPConfig: config.MCPConfig{
			Servers: []config.MCPServerConfig{{
				Name:           "test-stdio",
				Transport:      config.MCPTransportStdio,
				Command:        exe,
				Args:           stdioHelperArgs("--pid-file", pidFileA),
				EnvFrom:        []string{"GO_WANT_MCP_STDIO_HELPER"},
				ReadOnly:       true,
				TimeoutSeconds: 5,
			}},
		},
		APIKeys:             map[string]string{"GO_WANT_MCP_STDIO_HELPER": "1"},
		Airgapped:           true,
		ContextManager:      ctxMgr,
		PolicyGate:          gate,
		Scrubber:            redact.DefaultScrubber(),
		ClusterContext:      "dev-gke",
		SessionDir:          filepath.Join(tmp, "sessions"),
		RolloutWatchTimeout: 3 * time.Second,
		RolloutPollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewModelManager: %v", err)
	}
	defer func() { _ = mgr.Close() }()

	// Verify RolloutWatchTimeout/RolloutPollInterval pass-through onto built Runtime.
	if mgr.activeRT == nil || mgr.activeRT.cfg.RolloutWatchTimeout != 3*time.Second || mgr.activeRT.cfg.RolloutPollInterval != 5*time.Millisecond {
		t.Fatalf("ModelManagerConfig rollout timings did not pass through to Runtime")
	}

	// 1. Same-profile swap is an idempotent no-op preserving Runtime pointer & HITL state.
	rtBefore := mgr.activeRT
	if err := mgr.SwitchKopilot(context.Background(), "p1"); err != nil {
		t.Fatalf("same-profile SwitchKopilot(p1) failed: %v", err)
	}
	if mgr.activeRT != rtBefore {
		t.Fatalf("same-profile SwitchKopilot rebuilt Runtime instead of no-op")
	}

	// 2. Busy AI turn refuses both SwitchKopilot and SwitchRouter. Also spawns stdio MCP process.
	blockNext.Store(true)
	turnDone := make(chan error, 1)
	go func() {
		_, aErr := mgr.DeepAgent().Analyze(context.Background(), engine.DeepAnalysisRequest{
			Query:     "busy check",
			Workspace: engine.WorkspaceState{ClusterContext: "dev-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-1"},
		}, nil)
		turnDone <- aErr
	}()
	<-busyStarted

	if err := mgr.SwitchKopilot(context.Background(), "p2"); err == nil {
		t.Errorf("SwitchKopilot must fail while Analyze is busy")
	}
	if err := mgr.SwitchRouter("off"); err == nil {
		t.Errorf("SwitchRouter(off) must fail while Analyze is busy")
	}
	close(busyRelease)
	if aErr := <-turnDone; aErr != nil {
		t.Fatalf("Analyze failed: %v", aErr)
	}

	childPID, _ := readHelperPIDs(t, pidFileA)
	if childPID <= 0 || !isStdioProcessGroupAlive(childPID) {
		t.Fatalf("expected live stdio MCP helper process on p1, pid=%d", childPID)
	}

	// 2b. Busy ConfirmPending rollout watch also refuses SwitchKopilot & SwitchRouter.
	triggerHITL.Store(true)
	hitlRes, err := mgr.DeepAgent().Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "dev-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-hitl-busy"},
	}, nil)
	if err != nil || hitlRes.PendingConfirmation == nil {
		t.Fatalf("expected HITL pending confirmation, res=%+v err=%v", hitlRes, err)
	}
	watchStarted := make(chan struct{})
	watchBlocks := make(chan struct{})
	reader.mu.Lock()
	reader.watchBlocks = watchBlocks
	reader.onWatchPoll = func(n int) {
		if n == 1 {
			close(watchStarted)
		}
	}
	reader.mu.Unlock()

	confirmDone := make(chan error, 1)
	go func() {
		_, cErr := mgr.DeepAgent().(engine.ConfirmationAgent).ConfirmPending(context.Background(), "sess-hitl-busy", engine.ConfirmationDecision{
			ConfirmationID: hitlRes.PendingConfirmation.ID,
			Approved:       true,
		}, nil)
		confirmDone <- cErr
	}()
	<-watchStarted
	if err := mgr.SwitchKopilot(context.Background(), "p2"); err == nil {
		t.Errorf("SwitchKopilot must fail while ConfirmPending rollout watch is active")
	}
	if err := mgr.SwitchRouter("off"); err == nil {
		t.Errorf("SwitchRouter must fail while ConfirmPending rollout watch is active")
	}
	close(watchBlocks)
	if cErr := <-confirmDone; cErr != nil {
		t.Fatalf("ConfirmPending failed: %v", cErr)
	}

	// 3. Seed pending confirmation on p1, swap to p2 -> invalidates pending on p1 & reaps stdio MCP PID.
	rtBefore.hitl.stage(&pendingPatchState{
		id:           "conf-swap-1",
		contextName:  "dev-gke",
		contextEpoch: ctxMgr.ContextEpoch(),
		target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
	})
	if err := mgr.SwitchKopilot(context.Background(), "p2"); err != nil {
		t.Fatalf("SwitchKopilot(p2) failed: %v", err)
	}
	if mgr.activeRT == rtBefore {
		t.Fatalf("expected SwitchKopilot(p2) to build new Runtime")
	}
	if mgr.activeRT.cfg.RolloutWatchTimeout != 3*time.Second || mgr.activeRT.cfg.RolloutPollInterval != 5*time.Millisecond {
		t.Fatalf("rebuilt Runtime lost rollout timings")
	}
	if rtBefore.InvalidatePending("check-gone") {
		t.Errorf("old Runtime pending confirmation should already have been invalidated on swap")
	}
	if !waitProcessGroupGone(childPID) {
		t.Errorf("old stdio MCP helper pid=%d was not reaped after SwitchKopilot", childPID)
	}

	auditRecs, _ := gate.Store().List()
	foundInvalidated := false
	for _, rec := range auditRecs {
		if rec.Decision == "invalidated" && strings.Contains(rec.Error, "kopilot-model-switched") {
			foundInvalidated = true
		}
	}
	if !foundInvalidated {
		t.Errorf("expected invalidated audit record with reason kopilot-model-switched, got %+v", auditRecs)
	}

	// 4. SwitchRouter off and back on, plus concurrent read/DeepAgent safety.
	if err := mgr.SwitchRouter("off"); err != nil {
		t.Fatalf("SwitchRouter(off): %v", err)
	}
	if mgr.DecisionRouter() != nil {
		t.Errorf("DecisionRouter() must be nil after off")
	}
	if err := mgr.SwitchRouter("s1-local"); err != nil {
		t.Fatalf("SwitchRouter(s1-local): %v", err)
	}
	if mgr.DecisionRouter() == nil {
		t.Errorf("DecisionRouter() must be non-nil after switching back")
	}

	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = mgr.ListModels()
			_, _, _ = mgr.ActiveKopilot()
			_, _, _ = mgr.ActiveRouter()
			_ = mgr.DeepAgent()
			_ = mgr.DecisionRouter()
		}()
	}
	wg.Wait()

	// 5. Post-build lock re-check closes newRT cleanly if Close() wins during NewRuntime build.
	mgrHook, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "p1",
			Profiles: map[string]engine.ModelProfile{
				"p1": {Name: "p1", Provider: engine.ProviderOpenAICompat, Model: "model-1", BaseURL: srv.URL + "/v1"},
				"p2": {Name: "p2", Provider: engine.ProviderOpenAICompat, Model: "model-2", BaseURL: srv.URL + "/v1"},
			},
		},
		Airgapped:  true,
		SessionDir: filepath.Join(tmp, "sessions-hook"),
	})
	if err != nil {
		t.Fatalf("NewModelManager(mgrHook): %v", err)
	}
	var builtRT *Runtime
	mgrHook.mu.Lock()
	mgrHook.postBuildHook = func(rt *Runtime) {
		builtRT = rt
		_ = mgrHook.Close()
	}
	mgrHook.mu.Unlock()
	if err := mgrHook.SwitchKopilot(context.Background(), "p2"); err == nil {
		t.Errorf("SwitchKopilot after Close during build must fail")
	}
	if builtRT == nil {
		t.Fatalf("expected postBuildHook to capture newRT")
	}
	builtRT.closeMu.Lock()
	closedNewRT := builtRT.closed
	builtRT.closeMu.Unlock()
	if !closedNewRT {
		t.Errorf("aborted SwitchKopilot must Close() newly built Runtime")
	}
	if mgrHook.DeepAgent() != nil {
		t.Errorf("DeepAgent() after Close() = %v, want nil", mgrHook.DeepAgent())
	}

	// 6. Close() reaps active runtime and leaves DeepAgent() == nil.
	if err := mgr.Close(); err != nil {
		t.Fatalf("mgr.Close(): %v", err)
	}
	if mgr.DeepAgent() != nil {
		t.Errorf("DeepAgent() after Close() = %v, want nil", mgr.DeepAgent())
	}
}
