package agent

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/session/compaction"
	"google.golang.org/genai"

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

type stubCompactionSummarizer struct {
	calls atomic.Int32
	fn    func(ctx context.Context, events []*session.Event) (compaction.SummarizeResult, error)
}

func (s *stubCompactionSummarizer) SummarizeEvents(ctx context.Context, events []*session.Event) (compaction.SummarizeResult, error) {
	s.calls.Add(1)
	return s.fn(ctx, events)
}

func TestScrubbingSummarizerPreEgressBlockErrorScrubAndZeroLossDecline(t *testing.T) {
	t.Parallel()

	scrubber := redact.DefaultScrubber()

	// 1. Input events are deep-cloned & scrubbed before reaching inner summarizer (originals untouched).
	var seenInput string
	inner := &stubCompactionSummarizer{
		fn: func(_ context.Context, events []*session.Event) (compaction.SummarizeResult, error) {
			if len(events) > 0 && events[0].Content != nil && len(events[0].Content.Parts) > 0 {
				seenInput = events[0].Content.Parts[0].Text
			}
			return compaction.SummarizeResult{
				Content: genai.NewContentFromText("Compacted summary with --tls-key=out_secret_777", genai.RoleModel),
			}, nil
		},
	}
	ss := &scrubbingSummarizer{inner: inner, scrubber: scrubber}
	rawEv := session.NewEvent(context.Background(), "inv-1")
	rawEv.Author = "user"
	rawEv.Content = genai.NewContentFromText("Check pod with Authorization: Bearer sk-live-insecret1234567890", genai.RoleUser)

	res, err := ss.SummarizeEvents(context.Background(), []*session.Event{rawEv})
	if err != nil {
		t.Fatalf("SummarizeEvents valid scrubbable: %v", err)
	}
	if strings.Contains(seenInput, "sk-live-insecret1234567890") {
		t.Fatalf("inner summarizer received unredacted input: %q", seenInput)
	}
	if !strings.Contains(rawEv.Content.Parts[0].Text, "sk-live-insecret1234567890") {
		t.Fatalf("scrubbingSummarizer mutated caller input event in place")
	}
	if res.Content == nil || len(res.Content.Parts) == 0 || strings.Contains(res.Content.Parts[0].Text, "out_secret_777") {
		t.Fatalf("compacted output not scrubbed: %+v", res.Content)
	}

	// 2. Inner summarizer error containing secrets is scrubbed before returning.
	errInner := &stubCompactionSummarizer{
		fn: func(_ context.Context, _ []*session.Event) (compaction.SummarizeResult, error) {
			return compaction.SummarizeResult{}, errors.New("upstream failed Authorization: Bearer err_tok_secret_999888")
		},
	}
	ssErr := &scrubbingSummarizer{inner: errInner, scrubber: scrubber}
	if _, err := ssErr.SummarizeEvents(context.Background(), []*session.Event{rawEv}); err == nil || strings.Contains(err.Error(), "err_tok_secret_999888") {
		t.Fatalf("expected scrubbed error, got: %v", err)
	}

	// 3. Pre-egress HasUnredactedSecret check hard-blocks with zero inner calls when an unredacted token survives.
	unredactablePre := &stubCompactionSummarizer{
		fn: func(_ context.Context, _ []*session.Event) (compaction.SummarizeResult, error) {
			return compaction.SummarizeResult{}, nil
		},
	}
	ssPreBlock := &scrubbingSummarizer{
		inner:          unredactablePre,
		scrubber:       scrubber,
		hasSecretCheck: func(s string) bool { return strings.Contains(s, "UNSCRUBBABLE_PRE") },
	}
	evPre := session.NewEvent(context.Background(), "inv-pre")
	evPre.Content = genai.NewContentFromText("payload UNSCRUBBABLE_PRE", genai.RoleUser)
	if _, err := ssPreBlock.SummarizeEvents(context.Background(), []*session.Event{evPre}); err == nil {
		t.Fatalf("expected pre-egress block error")
	}
	if unredactablePre.calls.Load() != 0 {
		t.Fatalf("pre-egress block must prevent inner summarizer call, got %d", unredactablePre.calls.Load())
	}

	// 4. Post-scrub secret hit declines compaction via error so ADK preserves raw history (zero data loss).
	postInner := &stubCompactionSummarizer{
		fn: func(_ context.Context, _ []*session.Event) (compaction.SummarizeResult, error) {
			return compaction.SummarizeResult{
				Content: genai.NewContentFromText("summary UNSCRUBBABLE_POST", genai.RoleModel),
			}, nil
		},
	}
	ssPostDecline := &scrubbingSummarizer{
		inner:          postInner,
		scrubber:       scrubber,
		hasSecretCheck: func(s string) bool { return strings.Contains(s, "UNSCRUBBABLE_POST") },
	}
	evClean := session.NewEvent(context.Background(), "inv-ok")
	evClean.Content = genai.NewContentFromText("normal pod event", genai.RoleUser)
	if resDecl, err := ssPostDecline.SummarizeEvents(context.Background(), []*session.Event{evClean}); err == nil || resDecl.Content != nil {
		t.Fatalf("expected post-scrub decline error with nil content, got res=%+v err=%v", resDecl, err)
	}

	// 5. Runtime.Analyze tolerates compaction.ErrCompaction gracefully, preserving the turn narrative
	//    and appending a scrubbed compaction warning without failing the turn.
	sessDir := filepath.Join(t.TempDir(), "sessions")
	sessSvc, err := NewJSONLSessionService(sessDir, scrubber)
	if err != nil {
		t.Fatalf("NewJSONLSessionService: %v", err)
	}
	created, err := sessSvc.Create(context.Background(), &session.CreateRequest{
		AppName:   defaultSessionAppName,
		UserID:    defaultSessionUserID,
		SessionID: "sess-comp-warn",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	baseTS := time.Now().UTC().Add(-20 * time.Minute)
	for i := range 14 {
		ev := session.NewEvent(context.Background(), "inv-seed")
		ev.Timestamp = baseTS.Add(time.Duration(i) * time.Minute)
		if i%2 == 0 {
			ev.Author = "user"
			ev.Content = genai.NewContentFromText("seed user question", genai.RoleUser)
		} else {
			ev.Author = "kais_kopilot"
			ev.Content = genai.NewContentFromText("seed assistant reply", genai.RoleModel)
			if i == 13 {
				ev.UsageMetadata = &genai.GenerateContentResponseUsageMetadata{
					PromptTokenCount: 30000,
					TotalTokenCount:  30100,
				}
			}
		}
		if err := sessSvc.AppendEvent(context.Background(), created.Session, ev); err != nil {
			t.Fatalf("AppendEvent(%d): %v", i, err)
		}
	}
	var callNum atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := callNum.Add(1)
		if n == 1 {
			// Tail-retention compaction summarizer runs before the model turn and fails with an inline secret.
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`upstream summarizer error Authorization: Bearer comp_fail_secret_998877`))
			return
		}
		// User turn model call succeeds cleanly after compaction degrades.
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"Turn answer succeeded despite compaction error."}}],"usage":{"prompt_tokens":30000,"completion_tokens":20,"total_tokens":30020}}`))
	}))
	defer srv.Close()

	rt, err := NewRuntime(context.Background(), RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local-comp",
			Profiles: map[string]engine.ModelProfile{
				"local-comp": {Name: "local-comp", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: srv.URL + "/v1"},
			},
		},
		ContextManager: k8s.NewStaticContextManager("dev-gke"),
		Scrubber:       scrubber,
		SessionService: sessSvc,
	})
	if err != nil {
		t.Fatalf("NewRuntime compaction test: %v", err)
	}
	defer func() { _ = rt.Close() }()

	analyzeRes, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "continue check",
		Workspace: engine.WorkspaceState{ClusterContext: "dev-gke", SessionID: "sess-comp-warn"},
	}, nil)
	if err != nil {
		t.Fatalf("Runtime.Analyze must tolerate compaction failure gracefully, got err: %v", err)
	}
	if !strings.Contains(analyzeRes.Narrative, "Turn answer succeeded despite compaction error.") {
		t.Fatalf("Narrative lost on compaction failure: %q", analyzeRes.Narrative)
	}
	if callNum.Load() < 2 {
		t.Fatalf("expected compaction summarizer + user turn calls, got %d HTTP call(s)", callNum.Load())
	}
	histAfter, err := sessSvc.LoadSessionHistory(context.Background(), "sess-comp-warn", 50)
	if err != nil || len(histAfter) < 15 {
		t.Fatalf("failed compaction must preserve raw history intact, got len=%d err=%v", len(histAfter), err)
	}
	if strings.Contains(strings.Join(analyzeRes.Warnings, "\n"), "comp_fail_secret_998877") {
		t.Fatalf("compaction warnings leaked secret: %v", analyzeRes.Warnings)
	}

	// 6. Direct safeSkillSource.ListResources confinement: lists references/ and assets/, rejects scripts/ and symlinks,
	//    and enforces intra-root skill-dir symlink check.
	skillRoot := t.TempDir()
	skDir := filepath.Join(skillRoot, "demo-skill")
	if err := os.MkdirAll(filepath.Join(skDir, "references"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skDir, "assets"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skDir, "scripts"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: Demo skill\n---\nInstructions.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "references", "ok.md"), []byte("ok ref"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "assets", "note.txt"), []byte("ok asset"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skDir, "scripts", "run.sh"), []byte("echo no"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "secret.txt")
	if err := os.WriteFile(outside, []byte("OUTSIDE"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(outside, filepath.Join(skDir, "references", "escape.md"))

	src := newSafeSkillSource(SkillsOptions{UserSkillsDir: skillRoot, Scrubber: scrubber}, scrubber)
	refs, err := src.ListResources(context.Background(), "demo-skill", "references")
	if err != nil || len(refs) != 1 || refs[0] != "references/ok.md" {
		t.Fatalf("ListResources(references) = (%v, %v), want [references/ok.md] without symlink", refs, err)
	}
	assets, err := src.ListResources(context.Background(), "demo-skill", "assets")
	if err != nil || len(assets) != 1 || assets[0] != "assets/note.txt" {
		t.Fatalf("ListResources(assets) = (%v, %v), want [assets/note.txt]", assets, err)
	}
	if _, err := src.ListResources(context.Background(), "demo-skill", "scripts"); err == nil {
		t.Fatalf("ListResources(scripts) must be rejected")
	}
	if _, err := src.ListResources(context.Background(), "demo-skill", "../"); err == nil {
		t.Fatalf("ListResources(../) must be rejected")
	}
}

func TestModelManagerDegradedStartupSurfacesSkillsSessionsAndSkillWarnings(t *testing.T) {
	t.Parallel()

	tmp := t.TempDir()
	sessDir := filepath.Join(tmp, "sessions")
	skillsDir := filepath.Join(tmp, "skills")

	// Seed 1 persisted session on disk.
	seedSvc, err := NewJSONLSessionService(sessDir, redact.DefaultScrubber())
	if err != nil {
		t.Fatalf("seed session svc: %v", err)
	}
	cr, err := seedSvc.Create(context.Background(), &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: "tui-degraded-1"})
	if err != nil {
		t.Fatalf("seed Create: %v", err)
	}
	ev := session.NewEvent(context.Background(), "inv-d1")
	ev.Author = "user"
	ev.Content = genai.NewContentFromText("persisted before key missing", genai.RoleUser)
	if err := seedSvc.AppendEvent(context.Background(), cr.Session, ev); err != nil {
		t.Fatalf("seed AppendEvent: %v", err)
	}

	// Seed 1 valid custom skill and 1 malformed skill.
	if err := os.MkdirAll(filepath.Join(skillsDir, "my-runbook"), 0o700); err != nil {
		t.Fatalf("mkdir valid skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillsDir, "my-runbook", "SKILL.md"), []byte("---\nname: my-runbook\ndescription: Valid team runbook.\n---\n# Runbook\n"), 0o600); err != nil {
		t.Fatalf("write valid skill: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(skillsDir, "broken-skill"), 0o700); err != nil {
		t.Fatalf("mkdir broken skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillsDir, "broken-skill", "SKILL.md"), []byte("---\nname: [broken\n---\n"), 0o600); err != nil {
		t.Fatalf("write broken skill: %v", err)
	}

	// Non-local Anthropic profile with NO API key -> degraded ErrMissingAPIKey startup (env-safe under GEMINI_API_KEY).
	mgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "claude-no-key",
			Profiles: map[string]engine.ModelProfile{
				"claude-no-key": {Name: "claude-no-key", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", APIKeyEnv: "UNSET_TEST_KEY_FOR_DEGRADED_MGR"}, //nolint:gosec // env var name only, not a credential
				"local-1":       {Name: "local-1", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: "http://127.0.0.1:11434/v1"},
				"local-2":       {Name: "local-2", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: "http://127.0.0.1:11434/v1"},
			},
		},
		SessionDir:    sessDir,
		UserSkillsDir: skillsDir,
	})
	if !errors.Is(err, ErrMissingAPIKey) || mgr == nil {
		t.Fatalf("NewModelManager degraded = (%v, %v), want non-nil mgr + ErrMissingAPIKey", mgr, err)
	}
	defer func() { _ = mgr.Close() }()

	// Degraded ModelManager must still surface ListSkills, ListSessions, LoadSessionHistory, and skill StartupWarnings.
	skillInfos := mgr.ListSkills()
	foundCustom := false
	for _, s := range skillInfos {
		if s.Name == "my-runbook" && s.Source == "user" {
			foundCustom = true
		}
	}
	if !foundCustom || len(skillInfos) < 6 {
		t.Fatalf("degraded ListSkills = %+v, want >= 6 including my-runbook", skillInfos)
	}
	if warns := strings.Join(mgr.StartupWarnings(), "\n"); !strings.Contains(warns, "broken-skill") {
		t.Fatalf("degraded StartupWarnings missing broken-skill: %q", warns)
	}
	sessInfos, sErr := mgr.ListSessions(context.Background(), "tui-degraded-1")
	if sErr != nil || len(sessInfos) != 1 || !sessInfos[0].Active {
		t.Fatalf("degraded ListSessions = (%+v, %v), want 1 active session", sessInfos, sErr)
	}
	hist, hErr := mgr.LoadSessionHistory(context.Background(), "tui-degraded-1", 50)
	if hErr != nil || len(hist) != 1 || !strings.Contains(hist[0].Content, "persisted before key missing") {
		t.Fatalf("degraded LoadSessionHistory = (%+v, %v)", hist, hErr)
	}

	// SwitchKopilot between local-1 and local-2 must reuse the same shared lazy JSONLSessionService pointer.
	if err := mgr.SwitchKopilot(context.Background(), "local-1"); err != nil {
		t.Fatalf("SwitchKopilot(local-1): %v", err)
	}
	svc1 := mgr.currentRT().sessSvc
	if err := mgr.SwitchKopilot(context.Background(), "local-2"); err != nil {
		t.Fatalf("SwitchKopilot(local-2): %v", err)
	}
	svc2 := mgr.currentRT().sessSvc
	if svc1 == nil || svc1 != svc2 || svc1 != mgr.sharedSessSvc {
		t.Fatalf("SwitchKopilot did not reuse shared JSONLSessionService: svc1=%p svc2=%p shared=%p", svc1, svc2, mgr.sharedSessSvc)
	}
}

func TestAirgapCheckAndModelManagerRejectVertexEvenWithLocalBaseURL(t *testing.T) {
	t.Parallel()

	localVertex := engine.ModelProfile{
		Name:     "v-local",
		Provider: engine.ProviderVertex,
		Model:    "gemini-3.8-flash",
		Project:  "my-gcp-proj",
		Location: "global",
		BaseURL:  "http://127.0.0.1:8080",
	}

	// 1. airgapCheck must reject ProviderVertex even with a loopback BaseURL.
	if err := airgapCheck(localVertex); err == nil || !strings.Contains(err.Error(), "airgapped") {
		t.Fatalf("airgapCheck(vertex with local baseURL) = %v, want airgapped rejection", err)
	}

	// 2. CheckConfiguredModelsWithSecrets must mark airgapped ProviderVertex as disallowed.
	checks := CheckConfiguredModelsWithSecrets(context.Background(), config.AIConfig{
		Profiles: map[string]engine.ModelProfile{"v-local": localVertex},
	}, true, nil, nil, nil)
	if len(checks) != 1 || checks[0].AirgappedAllowed || checks[0].Healthy {
		t.Fatalf("CheckConfiguredModelsWithSecrets(airgap vertex) = %+v, want AirgappedAllowed=false Healthy=false", checks)
	}

	// 3. NewModelManager must fail fast when System2Profile is ProviderVertex under airgap.
	if _, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "v-local",
			Profiles:       map[string]engine.ModelProfile{"v-local": localVertex},
		},
		Airgapped:  true,
		SessionDir: t.TempDir(),
	}); err == nil || !strings.Contains(err.Error(), "airgapped") {
		t.Fatalf("NewModelManager(airgap vertex) = %v, want airgapped rejection", err)
	}

	// 4. Airgapped ModelManager ListModels and UpsertAndActivateKopilot must reject ProviderVertex even with local BaseURL.
	localSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer localSrv.Close()
	mgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "ollama",
			Profiles: map[string]engine.ModelProfile{
				"ollama":  {Name: "ollama", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: localSrv.URL + "/v1"},
				"v-local": localVertex,
			},
		},
		Airgapped:  true,
		SessionDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewModelManager(ollama): %v", err)
	}
	defer func() { _ = mgr.Close() }()

	for _, mp := range mgr.ListModels() {
		if mp.Profile == "v-local" && (mp.AirgappedAllowed || mp.Ready) {
			t.Fatalf("ListModels(v-local under airgap) = %+v, want AirgappedAllowed=false Ready=false", mp)
		}
	}
	if err := mgr.UpsertAndActivateKopilot(context.Background(), localVertex, nil); err == nil || !strings.Contains(err.Error(), "airgapped") {
		t.Fatalf("UpsertAndActivateKopilot(airgap vertex) = %v, want airgapped rejection", err)
	}
	if prof, _, _ := mgr.ActiveKopilot(); prof != "ollama" {
		t.Fatalf("failed UpsertAndActivateKopilot must preserve active ollama, got %q", prof)
	}
}

func TestModelManagerAndCLIMergeFallbackSecretsAndVertexReadiness(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("GOOGLE_CLOUD_PROJECT", "")
	t.Setenv("CLOUDSDK_CORE_PROJECT", "")

	dir := t.TempDir()
	adcPath := filepath.Join(dir, "adc.json")
	if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)

	var seenRouterKey atomic.Value
	mockClient := &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() == "oauth2.googleapis.com" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       http.NoBody,
				}, nil
			}
			if r.URL.Hostname() == "decision.example.com" {
				seenRouterKey.Store(r.Header.Get("x-goog-api-key"))
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"viewKind":"dynamic-table","viewConfidence":0.9,"escalateScore":0.1}`)),
				}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody, Header: make(http.Header)}, nil
		}),
	}

	mgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "anth-fb",
			Profiles: map[string]engine.ModelProfile{
				"anth-fb":       {Name: "anth-fb", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", APIKeyEnv: "ANTHROPIC_API_KEY"},
				"auto-vertex":   {Name: "auto-vertex", Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Project: "my-gcp-proj", Location: "global"},
				"vertex-noproj": {Name: "vertex-noproj", Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Location: "global"},
				"s1-fb":         {Name: "s1-fb", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", APIKeyEnv: "GEMINI_API_KEY", BaseURL: "https://decision.example.com/decide"},
			},
		},
		FallbackSecrets: map[string]string{
			"ANTHROPIC_API_KEY": "fb-anth-secret-1234",
			"GEMINI_API_KEY":    "fb-gem-router-5678",
		},
		HTTPClient: mockClient,
		SessionDir: filepath.Join(dir, "sessions"),
	})
	if err != nil {
		t.Fatalf("NewModelManager with FallbackSecrets: %v", err)
	}
	defer func() { _ = mgr.Close() }()

	var _ engine.KopilotUpserter = mgr

	byName := make(map[string]engine.ModelProfileInfo)
	for _, mp := range mgr.ListModels() {
		byName[mp.Profile] = mp
	}
	if !byName["anth-fb"].Active || !byName["anth-fb"].Ready {
		t.Errorf("anth-fb should be active and ready via FallbackSecrets, got %+v", byName["anth-fb"])
	}
	if !byName["auto-vertex"].Ready {
		t.Errorf("auto-vertex with valid project + ADC should be Ready, got %+v", byName["auto-vertex"])
	}
	if byName["vertex-noproj"].Ready {
		t.Errorf("vertex-noproj without project must not be Ready, got %+v", byName["vertex-noproj"])
	}
	if !byName["s1-fb"].Ready {
		t.Errorf("s1-fb should be Ready via FallbackSecrets, got %+v", byName["s1-fb"])
	}

	if err := mgr.SwitchRouter("s1-fb"); err != nil {
		t.Fatalf("SwitchRouter(s1-fb) with FallbackSecrets: %v", err)
	}
	if _, err := mgr.DecisionRouter().Route(context.Background(), engine.DecisionRequest{Query: "pods"}); err != nil {
		t.Fatalf("DecisionRouter.Route: %v", err)
	}
	if got, _ := seenRouterKey.Load().(string); got != "fb-gem-router-5678" {
		t.Errorf("DecisionRouter key = %q, want fb-gem-router-5678", got)
	}
}

func TestModelManagerCloneAndUpsertFallbackSecretsRaceFree(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	var sawAuth atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth.Store(r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-race",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       map[string]any{"role": "assistant", "content": "ok"},
			}},
		})
	}))
	defer srv.Close()

	// 1. Cold degraded startup (kopilotKeyMissing) -> ProbeModelProfile -> UpsertAndActivateKopilot.
	initFallback := map[string]string{"UNSET_INITIAL": "init-val-123456"}
	mgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig: config.AIConfig{
			System2Profile: "missing",
			Profiles: map[string]engine.ModelProfile{
				"missing": {Name: "missing", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", APIKeyEnv: "ANTHROPIC_API_KEY"},
			},
		},
		FallbackSecrets: initFallback,
		SessionDir:      t.TempDir(),
	})
	if !errors.Is(err, ErrMissingAPIKey) || mgr == nil {
		t.Fatalf("expected degraded ModelManager, got (%v, %v)", mgr, err)
	}
	defer func() { _ = mgr.Close() }()

	// Mutating caller map after NewModelManager must NOT affect cloned FallbackSecrets.
	initFallback["ANTHROPIC_API_KEY"] = "mutated-after-init"
	if err := mgr.SwitchKopilot(context.Background(), "missing"); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("caller map mutation leaked into ModelManager: %v", err)
	}

	probeProf := engine.ModelProfile{
		Name:      "connected-oai",
		Provider:  engine.ProviderOpenAICompat,
		Model:     "gpt-5.4",
		APIKeyEnv: "OPENAI_API_KEY",
		BaseURL:   srv.URL + "/v1",
	}
	upsertSecrets := map[string]string{"OPENAI_API_KEY": "sk-live-upsert-12345"}
	if err := mgr.ProbeModelProfile(context.Background(), probeProf, upsertSecrets); err != nil {
		t.Fatalf("ProbeModelProfile failed: %v", err)
	}
	if err := mgr.UpsertAndActivateKopilot(context.Background(), probeProf, upsertSecrets); err != nil {
		t.Fatalf("UpsertAndActivateKopilot failed: %v", err)
	}
	// Mutating upsertSecrets after call must NOT affect mgr.cfg.FallbackSecrets.
	upsertSecrets["OPENAI_API_KEY"] = "mutated-after-upsert"

	if p, model, status := mgr.ActiveKopilot(); p != "connected-oai" || model != "gpt-5.4" || status != "active" {
		t.Fatalf("ActiveKopilot = (%q, %q, %q), want (connected-oai, gpt-5.4, active)", p, model, status)
	}
	if _, err := mgr.DeepAgent().Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "hi",
		Workspace: engine.WorkspaceState{ClusterContext: "dev", Namespace: "default", PolicyMode: engine.PolicyObserve, SessionID: "s-upsert"},
	}, nil); err != nil {
		t.Fatalf("Analyze after UpsertAndActivateKopilot: %v", err)
	}
	if gotAuth, _ := sawAuth.Load().(string); gotAuth != "Bearer sk-live-upsert-12345" {
		t.Fatalf("Authorization after UpsertAndActivateKopilot = %q, want Bearer sk-live-upsert-12345", gotAuth)
	}

	// 2. Failed UpsertAndActivateKopilot (e.g. invalid empty model or missing key) must preserve oldRT.
	rtBefore := mgr.currentRT()
	badProf := engine.ModelProfile{Name: "bad-cloud", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", APIKeyEnv: "UNSET_BAD_KEY"}
	if err := mgr.UpsertAndActivateKopilot(context.Background(), badProf, nil); err == nil {
		t.Fatalf("UpsertAndActivateKopilot(missing key) succeeded, want error")
	}
	if mgr.currentRT() != rtBefore {
		t.Fatalf("failed UpsertAndActivateKopilot replaced activeRT")
	}

	// 2b. Verify zero FallbackSecrets leakage to local_exec, mcp_stdio, and resolveMCPUserSecret.
	if got := resolveMCPUserSecret("OPENAI_API_KEY", nil, nil); got != "" {
		t.Fatalf("resolveMCPUserSecret unexpectedly read OPENAI_API_KEY=%q", got)
	}
	for _, kv := range append(buildMinimalLocalExecEnv("kubectl", ""), buildBaselineStdioEnv()...) {
		if strings.Contains(kv, "sk-live-upsert-12345") || strings.HasPrefix(kv, "OPENAI_API_KEY=") || strings.HasPrefix(kv, "UNSET_INITIAL=") {
			t.Fatalf("subprocess env leaked secret/key: %q", kv)
		}
	}

	// 2c. Busy Analyze refuses UpsertAndActivateKopilot and preserves oldRT.
	mgr.mu.Lock()
	mgr.inFlight++
	mgr.mu.Unlock()
	if err := mgr.UpsertAndActivateKopilot(context.Background(), probeProf, map[string]string{"OPENAI_API_KEY": "sk-live-upsert-12345"}); err == nil || !strings.Contains(err.Error(), "in progress") {
		t.Fatalf("busy UpsertAndActivateKopilot err = %v, want in-progress refusal", err)
	}
	mgr.mu.Lock()
	mgr.inFlight--
	mgr.mu.Unlock()
	if mgr.currentRT() != rtBefore {
		t.Fatalf("busy UpsertAndActivateKopilot replaced activeRT")
	}

	// 3. Concurrent UpsertAndActivateKopilot + ListModels + ActiveKopilot + DeepAgent must be -race clean.
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = mgr.ListModels()
			_, _, _ = mgr.ActiveKopilot()
			_ = mgr.DeepAgent()
			if idx%2 == 0 {
				p := probeProf
				p.Name = "connected-oai"
				_ = mgr.UpsertAndActivateKopilot(context.Background(), p, map[string]string{"OPENAI_API_KEY": "sk-live-upsert-12345"})
			}
		}(i)
	}
	wg.Wait()
}

func TestModelManagerUpsertAndActivateRouterRaceAndAirgap(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")

	var sawRouterKey atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawRouterKey.Store(r.Header.Get("x-goog-api-key"))
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"models":[{"name":"models/gemini-decision-1"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"viewKind":"dynamic-table","viewConfidence":0.9,"escalateScore":0.1}`))
	}))
	defer srv.Close()

	// 1. Cold start with no router -> ProbeModelProfile (ProviderGeminiDecision) -> UpsertAndActivateRouter.
	mgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		AIConfig:   config.AIConfig{Profiles: map[string]engine.ModelProfile{}},
		HTTPClient: srv.Client(),
		SessionDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewModelManager empty: %v", err)
	}
	defer func() { _ = mgr.Close() }()

	s1Prof := engine.ModelProfile{
		Name:      "connect-decision",
		Provider:  engine.ProviderGeminiDecision,
		Model:     config.DefaultAutoDecisionModel,
		APIKeyEnv: "GEMINI_API_KEY",
		BaseURL:   srv.URL + "/v1beta/models/gemini-decision-1:decide",
	}
	secrets := map[string]string{"GEMINI_API_KEY": "AIzaRouterUpsertKey123456"}
	if err := mgr.ProbeModelProfile(context.Background(), s1Prof, secrets); err != nil {
		t.Fatalf("ProbeModelProfile(ProviderGeminiDecision) failed: %v", err)
	}
	if err := mgr.UpsertAndActivateRouter(s1Prof, secrets); err != nil {
		t.Fatalf("UpsertAndActivateRouter failed: %v", err)
	}
	secrets["GEMINI_API_KEY"] = "mutated-after-upsert"

	rp, rm, rs := mgr.ActiveRouter()
	if rp != "connect-decision" || rm != config.DefaultAutoDecisionModel || rs != "active" {
		t.Fatalf("ActiveRouter = (%q, %q, %q), want (connect-decision, %s, active)", rp, rm, rs, config.DefaultAutoDecisionModel)
	}
	if _, err := mgr.DecisionRouter().Route(context.Background(), engine.DecisionRequest{Query: "pods"}); err != nil {
		t.Fatalf("DecisionRouter.Route after UpsertAndActivateRouter: %v", err)
	}
	if gotKey, _ := sawRouterKey.Load().(string); gotKey != "AIzaRouterUpsertKey123456" {
		t.Fatalf("router x-goog-api-key = %q, want AIzaRouterUpsertKey123456", gotKey)
	}

	// 2. Missing API key on cloud endpoint must fail with ErrMissingAPIKey and keep active router intact.
	missingKeyProf := engine.ModelProfile{
		Name:      "cloud-missing",
		Provider:  engine.ProviderGeminiDecision,
		Model:     "gemini-decision-1",
		APIKeyEnv: "UNSET_GEMINI_ROUTER_KEY",
	}
	if err := mgr.UpsertAndActivateRouter(missingKeyProf, nil); !errors.Is(err, ErrMissingAPIKey) {
		t.Fatalf("UpsertAndActivateRouter(missing key) err = %v, want ErrMissingAPIKey", err)
	}
	if p, _, _ := mgr.ActiveRouter(); p != "connect-decision" {
		t.Fatalf("failed UpsertAndActivateRouter overwrote active router: %q", p)
	}

	// 3. Airgapped ModelManager blocks non-local ProviderGeminiDecision.
	airMgr, err := NewModelManager(context.Background(), ModelManagerConfig{
		Airgapped:  true,
		AIConfig:   config.AIConfig{Profiles: map[string]engine.ModelProfile{}},
		SessionDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("NewModelManager airgapped: %v", err)
	}
	defer func() { _ = airMgr.Close() }()

	cloudRouter := engine.ModelProfile{
		Name:      "cloud-s1",
		Provider:  engine.ProviderGeminiDecision,
		Model:     "gemini-decision-1",
		APIKeyEnv: "GEMINI_API_KEY",
	}
	if err := airMgr.UpsertAndActivateRouter(cloudRouter, map[string]string{"GEMINI_API_KEY": "AIzaBlockedAirgap12345"}); err == nil || !strings.Contains(err.Error(), "airgapped") {
		t.Fatalf("airgapped UpsertAndActivateRouter err = %v, want airgapped rejection", err)
	}

	// 4. Concurrent UpsertAndActivateRouter + ListModels + ActiveRouter + DecisionRouter must be -race clean.
	var wg sync.WaitGroup
	for i := range 6 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_ = mgr.ListModels()
			_, _, _ = mgr.ActiveRouter()
			_ = mgr.DecisionRouter()
			if idx%2 == 0 {
				_ = mgr.UpsertAndActivateRouter(s1Prof, map[string]string{"GEMINI_API_KEY": "AIzaRouterUpsertKey123456"})
			}
		}(i)
	}
	wg.Wait()
}
