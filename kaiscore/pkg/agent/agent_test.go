package agent_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

func TestDecisionRouterGeminiDecision1AndOfflineFallback(t *testing.T) {
	t.Parallel()

	// 1. Mock gemini-decision-1 Decisions API (zero output tokens, single prefill request)
	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		var payload map[string]any
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload["model"] != "gemini-decision-1" {
			t.Errorf("expected model=gemini-decision-1, got %v", payload["model"])
		}
		if payload["maxOutputTokens"] != float64(0) {
			t.Errorf("expected zero output tokens (maxOutputTokens=0), got %v", payload["maxOutputTokens"])
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"viewKind":        "performance-canvas",
			"viewConfidence":  0.96,
			"tools":           []string{"run_perf_signals", "run_log_anomalies"},
			"escalateScore":   0.78,
			"mutationIntent":  false,
			"suggestedChipID": []string{"1", "2"},
		})
	}))
	defer srv.Close()

	router := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile: engine.ModelProfile{
			Name:     "s1-decision",
			Provider: engine.ProviderGeminiDecision,
			Model:    "gemini-decision-1",
			BaseURL:  srv.URL,
		},
		APIKey:            "test-key",
		EscalateThreshold: 0.60,
		Scrubber:          redact.DefaultScrubber(),
	})

	res, err := router.Route(context.Background(), engine.DecisionRequest{
		Query: "analyze checkout-api performance",
		Workspace: engine.WorkspaceState{
			ClusterContext: "prod-gke",
			Namespace:      "prod",
			PolicyMode:     engine.PolicyObserve,
		},
	})
	if err != nil {
		t.Fatalf("DecisionRouter.Route: %v", err)
	}
	if reqCount.Load() != 1 {
		t.Fatalf("expected single prefill request, got %d", reqCount.Load())
	}
	if res.ViewKind != engine.ViewPerformanceCanvas || !res.EscalateSystem2 || res.RouterMode != "gemini-decision" {
		t.Fatalf("unexpected DecisionResult: %+v", res)
	}

	// 2. Offline / airgapped fallback cleanly drops to deterministic Tier-0 rules without failing
	offlineRouter := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile: engine.ModelProfile{
			Name:     "s1-decision",
			Provider: engine.ProviderGeminiDecision,
			Model:    "gemini-decision-1",
			BaseURL:  "http://127.0.0.1:1", // unreachable
		},
		Airgapped: true,
		Scrubber:  redact.DefaultScrubber(),
	})
	offRes, err := offlineRouter.Route(context.Background(), engine.DecisionRequest{
		Query: "analyze checkout-api latency and performance",
		Workspace: engine.WorkspaceState{
			ClusterContext: "airgap-cluster",
			Namespace:      "prod",
			PolicyMode:     engine.PolicyObserve,
		},
	})
	if err != nil {
		t.Fatalf("offline fallback should not fail: %v", err)
	}
	if offRes.ViewKind != engine.ViewPerformanceCanvas || offRes.RouterMode != "deterministic-tier0" {
		t.Fatalf("unexpected offline DecisionResult: %+v", offRes)
	}
}

func TestEmbeddedSkillsToolsetLoadsAll5Runbooks(t *testing.T) {
	t.Parallel()

	ts, names, err := agent.NewSkillsToolset(context.Background(), "")
	if err != nil {
		t.Fatalf("NewSkillsToolset: %v", err)
	}
	if ts == nil {
		t.Fatalf("expected non-nil SkillToolset")
	}
	want := []string{
		"crashloop-backoff",
		"k8s-upgrade-preflight",
		"network-policy-blackhole",
		"oomkill-triage",
		"pending-pvc-scheduling",
	}
	if len(names) != len(want) {
		t.Fatalf("loaded skills = %v, want %v", names, want)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Errorf("skill[%d] = %q, want %q", i, names[i], want[i])
		}
	}
}

func TestJSONLSessionServicePersistsRedactedEventsAndReloads(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	scrubber := redact.DefaultScrubber()
	svc, err := agent.NewJSONLSessionService(dir, scrubber)
	if err != nil {
		t.Fatalf("NewJSONLSessionService: %v", err)
	}

	ctx := context.Background()
	created, err := svc.Create(ctx, &session.CreateRequest{
		AppName:   "kais",
		UserID:    "sre",
		SessionID: "sess-1",
	})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	ev := session.NewEvent(ctx, "inv-1")
	ev.Author = "user"
	ev.Content = genai.NewContentFromText("Debug pod with Authorization: Bearer super_secret_session_tok_998877", genai.RoleUser)
	if err := svc.AppendEvent(ctx, created.Session, ev); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}

	// Re-open fresh JSONLSessionService from disk to verify persistence and scrubbing
	svc2, err := agent.NewJSONLSessionService(dir, scrubber)
	if err != nil {
		t.Fatalf("reopen JSONLSessionService: %v", err)
	}
	got, err := svc2.Get(ctx, &session.GetRequest{AppName: "kais", UserID: "sre", SessionID: "sess-1"})
	if err != nil {
		t.Fatalf("Get reloaded session: %v", err)
	}
	if got.Session.Events().Len() != 1 {
		t.Fatalf("expected 1 persisted event, got %d", got.Session.Events().Len())
	}
	reloadedText := got.Session.Events().At(0).Content.Parts[0].Text
	if strings.Contains(reloadedText, "super_secret_session_tok_998877") {
		t.Fatalf("JSONLSessionService persisted unredacted secret: %s", reloadedText)
	}
	if !strings.Contains(reloadedText, "<REDACTED>") {
		t.Errorf("expected <REDACTED> marker in persisted session event, got %s", reloadedText)
	}
}

func TestThreeProviderADKContractSuiteCallbacksAndFallback(t *testing.T) {
	t.Parallel()

	// 1. Mock Gemini API (gemini-4-neon): triggers get_cluster_health tool call, then final answer
	var geminiCalls atomic.Int32
	geminiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := geminiCalls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"candidates": []any{
					map[string]any{
						"finishReason": "STOP",
						"content": map[string]any{
							"role": "model",
							"parts": []any{
								map[string]any{
									"functionCall": map[string]any{
										"name": "get_cluster_health",
										"args": map[string]any{"namespace": "prod"},
									},
								},
							},
						},
					},
				},
			})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"candidates": []any{
				map[string]any{
					"finishReason": "STOP",
					"content": map[string]any{
						"role": "model",
						"parts": []any{
							map[string]any{"text": "Gemini 4 Neon RCA: prod cluster healthy after tool check."},
						},
					},
				},
			},
		})
	}))
	defer geminiSrv.Close()

	// 2. Mock Anthropic Messages API (claude-opus-5-5)
	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":          "msg_01",
			"type":        "message",
			"role":        "assistant",
			"model":       "claude-opus-5-5",
			"stop_reason": "end_turn",
			"content": []any{
				map[string]any{"type": "text", "text": "Claude Opus 5.5 RCA: no critical regressions."},
			},
			"usage": map[string]any{"input_tokens": 12, "output_tokens": 9},
		})
	}))
	defer anthropicSrv.Close()

	// 3. Mock OpenAI-compat / Ollama Chat Completions API (gemma-4-26b-a4b-it)
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id":     "chatcmpl-1",
			"object": "chat.completion",
			"model":  "gemma-4-26b-a4b-it",
			"choices": []any{
				map[string]any{
					"index":         0,
					"finish_reason": "stop",
					"message": map[string]any{
						"role":    "assistant",
						"content": "Local Gemma 4 RCA: all pods nominal.",
					},
				},
			},
		})
	}))
	defer openaiSrv.Close()

	// 4. Mock 429 rate-limited primary that falls back to openaiSrv
	rateLimitedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":{"code":429,"message":"rate limit exceeded"}}`))
	}))
	defer rateLimitedSrv.Close()

	cases := []struct {
		name           string
		activeProfile  string
		profiles       map[string]engine.ModelProfile
		wantSubstring  string
		wantToolCalled bool
	}{
		{
			name:          "gemini_4_neon_with_tool_call",
			activeProfile: "s2-gemini",
			profiles: map[string]engine.ModelProfile{
				"s2-gemini": {Name: "s2-gemini", Provider: engine.ProviderGemini, Model: "gemini-4-neon", BaseURL: geminiSrv.URL},
			},
			wantSubstring:  "Gemini 4 Neon RCA",
			wantToolCalled: true,
		},
		{
			name:          "anthropic_claude_opus_5_5",
			activeProfile: "s2-claude",
			profiles: map[string]engine.ModelProfile{
				"s2-claude": {Name: "s2-claude", Provider: engine.ProviderAnthropic, Model: "claude-opus-5-5", BaseURL: anthropicSrv.URL},
			},
			wantSubstring: "Claude Opus 5.5 RCA",
		},
		{
			name:          "openai_compat_ollama_gemma_4",
			activeProfile: "local-ollama",
			profiles: map[string]engine.ModelProfile{
				"local-ollama": {Name: "local-ollama", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: openaiSrv.URL + "/v1"},
			},
			wantSubstring: "Local Gemma 4 RCA",
		},
		{
			name:          "fallback_on_http_429",
			activeProfile: "primary-429",
			profiles: map[string]engine.ModelProfile{
				"primary-429":  {Name: "primary-429", Provider: engine.ProviderOpenAICompat, Model: "gemini-4-hydrogen", BaseURL: rateLimitedSrv.URL + "/v1", FallbackProfile: "backup-local"},
				"backup-local": {Name: "backup-local", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: openaiSrv.URL + "/v1"},
			},
			wantSubstring: "Local Gemma 4 RCA",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
			sessDir := filepath.Join(t.TempDir(), "sessions")
			gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(auditPath))

			rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
				AIConfig: config.AIConfig{
					System2Profile: tc.activeProfile,
					Profiles:       tc.profiles,
				},
				APIKeys: map[string]string{
					"s2-gemini":    "fake-gemini-key",
					"s2-claude":    "fake-anthropic-key",
					"local-ollama": "ollama",
					"primary-429":  "fake-key",
					"backup-local": "ollama",
				},
				Reader:     &agentStubReader{},
				PolicyGate: gate,
				Scrubber:   redact.DefaultScrubber(),
				SessionDir: sessDir,
			})
			if err != nil {
				t.Fatalf("NewRuntime: %v", err)
			}

			res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
				Query: "Explain root cause for checkout-api in prod",
				Workspace: engine.WorkspaceState{
					ClusterContext: "prod-gke",
					Namespace:      "prod",
					PolicyMode:     engine.PolicyObserve,
					SessionID:      "s-" + tc.name,
				},
			}, nil)
			if err != nil {
				t.Fatalf("Analyze(%s): %v", tc.name, err)
			}
			if !strings.Contains(res.Narrative, tc.wantSubstring) {
				t.Errorf("Narrative = %q, want substring %q", res.Narrative, tc.wantSubstring)
			}
			if rt.LastOutboundPayload() == "" {
				t.Errorf("expected BeforeModel callback to capture LastOutboundPayload for Ctrl-V inspection")
			}
			if tc.wantToolCalled && len(res.ToolCalls) == 0 {
				t.Errorf("expected tool call to be recorded in DeepAnalysisResult")
			}
		})
	}
}

type agentStubReader struct{}

func (a *agentStubReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{EndpointSlices: true}, nil
}
func (a *agentStubReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVRPods, nil
}
func (a *agentStubReader) PreferredGVR(_ context.Context, c ...engine.GVR) (engine.GVR, bool, error) {
	if len(c) > 0 {
		return c[0], true, nil
	}
	return engine.GVR{}, false, nil
}
func (a *agentStubReader) Get(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
	return nil, io.EOF
}
func (a *agentStubReader) List(context.Context, engine.GVR, engine.ListOptions) ([]engine.ResourceDoc, error) {
	return nil, nil
}
func (a *agentStubReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (a *agentStubReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (a *agentStubReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}
func (a *agentStubReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}
func (a *agentStubReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return nil, nil
}
func (a *agentStubReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (a *agentStubReader) Close() {}
