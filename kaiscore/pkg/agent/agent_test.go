package agent_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	adkagent "google.golang.org/adk/v2/agent"
	adkmodel "google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool/skilltoolset/skill"
	"google.golang.org/adk/v2/tool/toolconfirmation"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/health"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/skills"
)

func TestDecisionRouterGeminiDecision1AndUnavailable(t *testing.T) {
	t.Parallel()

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
			"tools":           []string{"get_workload_perf"},
			"escalateScore":   0.78,
			"mutationIntent":  false,
			"suggestedChipID": []string{"9"},
		})
	}))
	defer srv.Close()

	profile := engine.ModelProfile{Name: "s1", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: srv.URL}
	router := agent.NewDecisionRouter(agent.DecisionConfig{Profile: profile, APIKey: "test-key", EscalateThreshold: 0.60, Scrubber: redact.DefaultScrubber()})
	if router.Mode() != "gemini-decision" {
		t.Fatalf("Mode() = %q, want gemini-decision", router.Mode())
	}
	req := engine.DecisionRequest{
		Query:          "analyze checkout-api performance",
		Workspace:      engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve},
		CandidateChips: []engine.ActionChip{{Hotkey: "1", Label: "Health", Command: "health", Tier: engine.TierLocalFast}},
	}
	res, err := router.Route(context.Background(), req)
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if reqCount.Load() != 1 || res.ViewKind != engine.ViewPerformanceCanvas || !res.EscalateSystem2 || res.RouterMode != "gemini-decision" {
		t.Fatalf("unexpected DecisionResult: %+v (requests=%d)", res, reqCount.Load())
	}
	if res.Chips != nil {
		t.Fatalf("unmatched suggested chip ids must yield nil chips, got %+v", res.Chips)
	}

	airgapped := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile:   engine.ModelProfile{Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: "https://generativelanguage.googleapis.com"},
		APIKey:    "k",
		Airgapped: true,
	})
	if airgapped.Mode() != "unavailable" {
		t.Errorf("airgapped Mode() = %q, want unavailable", airgapped.Mode())
	}
	if r, err := airgapped.Route(context.Background(), req); r != nil || !errors.Is(err, engine.ErrDecisionUnavailable) || !errors.Is(err, agent.ErrDecisionUnavailable) {
		t.Fatalf("airgapped Route = (%v, %v), want ErrDecisionUnavailable", r, err)
	}

	noKey := agent.NewDecisionRouter(agent.DecisionConfig{Profile: engine.ModelProfile{Provider: engine.ProviderGeminiDecision, BaseURL: "https://generativelanguage.googleapis.com"}})
	if _, err := noKey.Route(context.Background(), req); !errors.Is(err, engine.ErrDecisionUnavailable) {
		t.Fatalf("missing key Route err = %v, want ErrDecisionUnavailable", err)
	}

	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failing.Close()
	failRouter := agent.NewDecisionRouter(agent.DecisionConfig{Profile: engine.ModelProfile{Provider: engine.ProviderGeminiDecision, BaseURL: failing.URL}, APIKey: "k"})
	if _, err := failRouter.Route(context.Background(), req); !errors.Is(err, engine.ErrDecisionUnavailable) {
		t.Fatalf("HTTP 500 Route err = %v, want ErrDecisionUnavailable", err)
	}

	unreachable := agent.NewDecisionRouter(agent.DecisionConfig{Profile: engine.ModelProfile{Provider: engine.ProviderGeminiDecision, BaseURL: "http://127.0.0.1:1"}})
	if _, err := unreachable.Route(context.Background(), req); !errors.Is(err, engine.ErrDecisionUnavailable) {
		t.Fatalf("unreachable Route err = %v, want ErrDecisionUnavailable", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := router.Route(canceled, req); !errors.Is(err, context.Canceled) || errors.Is(err, engine.ErrDecisionUnavailable) {
		t.Fatalf("canceled Route err = %v, want context.Canceled only", err)
	}
}

func TestEmbeddedSkillsToolsetLoadsAll8Runbooks(t *testing.T) {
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
		"gke-tpu-slice-triage",
		"gpu-xid-nccl-triage",
		"k8s-upgrade-preflight",
		"llm-inference-latency-triage",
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
	created, err := svc.Create(ctx, &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: "sess-1"})
	if err != nil {
		t.Fatalf("Create session: %v", err)
	}

	ev := session.NewEvent(ctx, "inv-1")
	ev.Author = "user"
	ev.Content = genai.NewContentFromText("Debug pod with Authorization: Bearer super_secret_session_tok_998877", genai.RoleUser)
	if err := svc.AppendEvent(ctx, created.Session, ev); err != nil {
		t.Fatalf("AppendEvent: %v", err)
	}
	toolEv := session.NewEvent(ctx, "inv-1")
	toolEv.Author = "kais_sre_agent"
	toolEv.Content = &genai.Content{Role: genai.RoleModel, Parts: []*genai.Part{
		{FunctionCall: &genai.FunctionCall{Name: "list_resources", Args: map[string]any{"labelSelector": "Authorization: Bearer super_secret_args_tok_112233"}}},
		{FunctionResponse: &genai.FunctionResponse{Name: "list_resources", Response: map[string]any{"rows": [][]string{{"Bearer super_secret_rows_tok_445566"}}, "password": "changeme"}}},
	}}
	if err := svc.AppendEvent(ctx, created.Session, toolEv); err != nil {
		t.Fatalf("AppendEvent tool: %v", err)
	}

	svc2, err := agent.NewJSONLSessionService(dir, scrubber)
	if err != nil {
		t.Fatalf("reopen JSONLSessionService: %v", err)
	}
	got, err := svc2.Get(ctx, &session.GetRequest{AppName: "kais", UserID: "sre", SessionID: "sess-1"})
	if err != nil {
		t.Fatalf("Get reloaded session: %v", err)
	}
	if got.Session.Events().Len() != 2 {
		t.Fatalf("expected 2 persisted events, got %d", got.Session.Events().Len())
	}
	reloadedText := got.Session.Events().At(0).Content.Parts[0].Text
	if strings.Contains(reloadedText, "super_secret_session_tok_998877") || !strings.Contains(reloadedText, "<REDACTED>") {
		t.Fatalf("JSONLSessionService persisted unredacted text: %s", reloadedText)
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	for _, f := range files {
		raw, _ := os.ReadFile(f) //nolint:gosec // test reads temp session jsonl file
		for _, secret := range []string{"super_secret_args_tok_112233", "super_secret_rows_tok_445566", "changeme"} {
			if strings.Contains(string(raw), secret) {
				t.Fatalf("session file %s leaked %q", filepath.Base(f), secret)
			}
		}
	}
}

func TestScrubValueCoversSensitiveKeysTypedSlicesStructsAndViews(t *testing.T) {
	t.Parallel()
	s := redact.DefaultScrubber()
	const secret = "Authorization: Bearer super_secret_tok_999"

	type nested struct {
		Note string `json:"note"`
	}
	m := map[string]any{
		"password":     "changeme",
		"dryRunPassed": true,
		"rows":         [][]string{{"ok", secret}},
		"names":        []string{secret},
		"items":        []map[string]any{{"msg": secret}},
		"anyList":      []any{secret, map[string]any{"deep": secret}},
		"structVal":    nested{Note: secret},
		"structPtrs":   []*nested{{Note: secret}},
		"count":        3,
	}
	agent.ScrubMapForTest(m, s)
	raw, _ := json.Marshal(m)
	for _, leak := range []string{"super_secret_tok_999", "changeme"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("scrubMapInPlace leaked %q: %s", leak, raw)
		}
	}
	if m["dryRunPassed"] != true || m["count"] != 3 {
		t.Fatalf("non-string values under sensitive-looking keys must be preserved: %+v", m)
	}
	if got := agent.ScrubValueForTest(secret, s); strings.Contains(got.(string), "super_secret") {
		t.Fatalf("ScrubValue string leaked: %v", got)
	}

	view := &engine.ViewSpec{
		Kind: engine.ViewDynamicTable, Title: "t " + secret, Subtitle: secret, Narrative: secret, Tier: engine.TierSystem2Deep,
		Rows:         []engine.TableRow{{ID: "r", Cells: []string{secret}}},
		Health:       &engine.HealthReport{Findings: []engine.Finding{{Title: secret, Message: secret, Evidence: secret, Remediation: secret}}, Incidents: []engine.Incident{{Summary: secret}}},
		LogAnomalies: &engine.LogAnomalyReport{Clusters: []engine.LogAnomalyCluster{{Signature: secret, SampleLine: secret}}},
		Performance:  &engine.AppPerformanceReport{Summary: secret, LogSamples: []string{secret}},
		DiffPreview:  &engine.PatchPreview{PreApplyYAML: secret, PostApplyYAML: secret, UnifiedDiff: secret, AppliedPatch: secret},
	}
	agent.ScrubViewSpecForTest(view, s)
	vraw, _ := json.Marshal(view)
	if strings.Contains(string(vraw), "super_secret_tok_999") {
		t.Fatalf("scrubViewSpec leaked secret: %s", vraw)
	}
	agent.ScrubViewSpecForTest(nil, s)
}

// ---------------------------------------------------------------------------
// Provider contract suite (gemini, anthropic, openai-compat) + fallback
// ---------------------------------------------------------------------------

func TestThreeProviderADKContractSuiteCallbacksAndFallback(t *testing.T) {
	t.Parallel()

	var geminiCalls atomic.Int32
	geminiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := geminiCalls.Add(1)
		var resp map[string]any
		if n == 1 {
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content": map[string]any{"role": "model", "parts": []any{map[string]any{
					"functionCall": map[string]any{"name": "get_cluster_health", "args": map[string]any{"namespace": "prod"}},
				}}},
			}}}
		} else {
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Gemini 4 Neon RCA: prod cluster healthy after tool check."}}},
			}}}
		}
		if strings.Contains(r.URL.Path, "streamGenerateContent") || r.URL.Query().Get("alt") == "sse" {
			b, _ := json.Marshal(resp)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer geminiSrv.Close()

	var anthropicBody atomic.Value
	anthropicSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		anthropicBody.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "msg_01", "type": "message", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "end_turn",
			"content": []any{map[string]any{"type": "text", "text": "Claude Opus 5.5 RCA: no critical regressions."}},
		})
	}))
	defer anthropicSrv.Close()

	var openaiBody atomic.Value
	openaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		openaiBody.Store(string(b))
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{
			"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": "Local Gemma 4 RCA: all pods nominal."},
		}}})
	}))
	defer openaiSrv.Close()

	rateLimitedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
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
		wantView       bool
		body           *atomic.Value
	}{
		{
			name: "gemini_4_neon_with_tool_call", activeProfile: "s2-gemini",
			profiles:      map[string]engine.ModelProfile{"s2-gemini": {Name: "s2-gemini", Provider: engine.ProviderGemini, Model: "gemini-4-neon", BaseURL: geminiSrv.URL}},
			wantSubstring: "Gemini 4 Neon RCA", wantToolCalled: true, wantView: true,
		},
		{
			name: "anthropic_claude_opus_5_5", activeProfile: "s2-claude",
			profiles:      map[string]engine.ModelProfile{"s2-claude": {Name: "s2-claude", Provider: engine.ProviderAnthropic, Model: "claude-opus-5-5", BaseURL: anthropicSrv.URL}},
			wantSubstring: "Claude Opus 5.5 RCA", body: &anthropicBody,
		},
		{
			name: "openai_compat_ollama_gemma_4", activeProfile: "local-ollama",
			profiles:      map[string]engine.ModelProfile{"local-ollama": {Name: "local-ollama", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: openaiSrv.URL + "/v1"}},
			wantSubstring: "Local Gemma 4 RCA", body: &openaiBody,
		},
		{
			name: "fallback_on_http_429", activeProfile: "primary-429",
			profiles: map[string]engine.ModelProfile{
				"primary-429":  {Name: "primary-429", Provider: engine.ProviderOpenAICompat, Model: "gemini-4-hydrogen", BaseURL: rateLimitedSrv.URL + "/v1", FallbackProfile: "backup-local"},
				"backup-local": {Name: "backup-local", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: openaiSrv.URL + "/v1"},
			},
			wantSubstring: "Local Gemma 4 RCA",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))
			rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
				AIConfig: config.AIConfig{System2Profile: tc.activeProfile, Profiles: tc.profiles},
				APIKeys: map[string]string{
					"s2-gemini": "fake-gemini-key", "s2-claude": "fake-anthropic-key",
					"local-ollama": "ollama", "primary-429": "fake-key", "backup-local": "ollama",
				},
				Reader:         newAgentReader("prod"),
				ClusterContext: "prod-gke",
				PolicyGate:     gate,
				Scrubber:       redact.DefaultScrubber(),
				SessionDir:     filepath.Join(t.TempDir(), "sessions"),
			})
			if err != nil {
				t.Fatalf("NewRuntime: %v", err)
			}
			res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
				Query:     "Explain root cause for checkout-api in prod",
				Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "s-" + tc.name},
			}, nil)
			if err != nil {
				t.Fatalf("Analyze(%s): %v", tc.name, err)
			}
			if !strings.Contains(res.Narrative, tc.wantSubstring) {
				t.Errorf("Narrative = %q, want substring %q", res.Narrative, tc.wantSubstring)
			}
			if rt.LastOutboundPayload() == "" || res.OutboundPayload == "" {
				t.Errorf("expected BeforeModel callback to capture outbound payload")
			}
			if tc.wantToolCalled && len(res.ToolCalls) == 0 {
				t.Errorf("expected tool call to be recorded")
			}
			if tc.wantView && (res.CapturedView == nil || res.CapturedView.Health == nil) {
				t.Errorf("expected get_cluster_health to capture a health ViewSpec, got %+v", res.CapturedView)
			}
			if res.ActiveContext != "prod-gke" || res.ActivePolicy != engine.PolicyObserve {
				t.Errorf("ActiveContext/Policy = %q/%q, want prod-gke/observe", res.ActiveContext, res.ActivePolicy)
			}
			if tc.body != nil {
				body, _ := tc.body.Load().(string)
				if !strings.Contains(body, `"list_resources"`) || !strings.Contains(body, `"tools"`) {
					t.Errorf("%s request did not serialize tool declarations: %s", tc.name, truncate(body))
				}
				if strings.Contains(body, `"OBJECT"`) || strings.Contains(body, `"STRING"`) {
					t.Errorf("%s request carries uppercase schema types: %s", tc.name, truncate(body))
				}
				if strings.Contains(body, `"propose_resource_patch"`) {
					t.Errorf("observe-started runtime must not declare propose_resource_patch")
				}
			}
		})
	}
}

func TestAnthropicToolSchemaAndToolUseRoundTrip(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{
				map[string]any{"type": "text", "text": "Checking contexts."},
				map[string]any{"type": "tool_use", "id": "toolu_1", "name": "list_kube_contexts", "input": map[string]any{}},
			}})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{map[string]any{"type": "text", "text": "You have dev-gke and prod-gke."}}})
	}))
	defer srv.Close()

	rt := newProviderRuntime(t, engine.ModelProfile{Name: "claude", Provider: engine.ProviderAnthropic, Model: "claude-opus-5-5", BaseURL: srv.URL}, "anthropic-key", nil, devProdManager("dev-gke"))
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "which contexts do I have", Workspace: engine.WorkspaceState{SessionID: "anth-1"}}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if !strings.Contains(res.Narrative, "dev-gke and prod-gke") {
		t.Fatalf("Narrative = %q", res.Narrative)
	}
	if res.CapturedView == nil || len(res.CapturedView.Rows) != 2 || res.CapturedView.Rows[0].Cells[0] != "*" {
		t.Fatalf("expected contexts view with active marker, got %+v", res.CapturedView)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 2 {
		t.Fatalf("expected 2 anthropic calls, got %d", len(bodies))
	}
	tools, _ := bodies[0]["tools"].([]any)
	var sawContexts bool
	for _, raw := range tools {
		tm := raw.(map[string]any)
		schema, _ := tm["input_schema"].(map[string]any)
		if schema["type"] != "object" {
			t.Errorf("tool %v input_schema.type = %v, want object", tm["name"], schema["type"])
		}
		if tm["name"] == "list_kube_contexts" {
			sawContexts = true
			if _, ok := schema["properties"].(map[string]any); !ok {
				t.Errorf("parameterless tool must carry properties:{} got %v", schema)
			}
		}
	}
	if !sawContexts {
		t.Fatalf("list_kube_contexts missing from anthropic tools: %v", tools)
	}
	msgs, _ := bodies[1]["messages"].([]any)
	var sawUse, sawResult bool
	for _, m := range msgs {
		blocks, _ := m.(map[string]any)["content"].([]any)
		for _, b := range blocks {
			bm := b.(map[string]any)
			if bm["type"] == "tool_use" && bm["id"] == "toolu_1" {
				sawUse = true
				if _, ok := bm["input"].(map[string]any); !ok {
					t.Errorf("tool_use input must be an object, got %v", bm["input"])
				}
			}
			if bm["type"] == "tool_result" && bm["tool_use_id"] == "toolu_1" {
				sawResult = true
			}
		}
	}
	if !sawUse || !sawResult {
		t.Fatalf("turn-2 anthropic request missing paired tool_use/tool_result: %v", msgs)
	}
}

func TestOpenAICompatMultiStepToolChainWireFormat(t *testing.T) {
	t.Parallel()

	oa := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return toolCallMsg("", "list_resources", `{"resource":"nodes","allNamespaces":true}`)
		}
		return textMsg("Two nodes are Ready.")
	})
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", nil, devProdManager("dev-gke"))
	var deltas []engine.StreamDelta
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "list all nodes", Workspace: engine.WorkspaceState{Namespace: "prod", SessionID: "oa-1"}}, func(d engine.StreamDelta) { deltas = append(deltas, d) })
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if !strings.Contains(res.Narrative, "Two nodes are Ready") {
		t.Fatalf("Narrative = %q", res.Narrative)
	}
	v := res.CapturedView
	if v == nil || len(v.Columns) != 7 || v.Columns[0].Name != "NAME" || v.Columns[5].Name != "VERSION" || len(v.Rows) != 2 {
		t.Fatalf("expected Nodes ViewSpec with 2 rows and 7 cols, got %+v", v)
	}
	if v.Rows[0].Cells[0] != "dev-node-1" {
		t.Fatalf("expected dev cluster nodes, got %v", v.Rows[0].Cells)
	}
	if len(deltas) == 0 || !deltas[len(deltas)-1].Done {
		t.Fatalf("expected terminal Done delta, got %+v", deltas)
	}

	reqs := oa.Requests()
	if len(reqs) != 2 {
		t.Fatalf("expected 2 openai calls, got %d", len(reqs))
	}
	tools, _ := reqs[0]["tools"].([]any)
	names := map[string]map[string]any{}
	for _, raw := range tools {
		tm := raw.(map[string]any)
		if tm["type"] != "function" {
			t.Fatalf("tool entry type = %v, want function", tm["type"])
		}
		fn := tm["function"].(map[string]any)
		names[fn["name"].(string)] = fn["parameters"].(map[string]any)
	}
	for _, want := range []string{"list_kube_contexts", "switch_kube_context", "list_resources", "get_resource", "get_pod_logs", "get_workload_perf", "get_cluster_health", "get_blast_radius", "run_upgrade_check"} {
		if _, ok := names[want]; !ok {
			t.Errorf("tool %q missing from openai request", want)
		}
	}
	if p := names["list_kube_contexts"]; p["type"] != "object" || p["properties"] == nil {
		t.Errorf("list_kube_contexts parameters = %v, want object with properties", p)
	}
	if p := names["list_resources"]; p["type"] != "object" {
		t.Errorf("list_resources parameters.type = %v", p["type"])
	}

	msgs, _ := reqs[1]["messages"].([]any)
	var callID string
	var assistantIdx, toolIdx = -1, -1
	for i, raw := range msgs {
		m := raw.(map[string]any)
		if m["role"] == "assistant" {
			if tcs, ok := m["tool_calls"].([]any); ok && len(tcs) == 1 {
				tc := tcs[0].(map[string]any)
				fn := tc["function"].(map[string]any)
				if tc["type"] != "function" || fn["name"] != "list_resources" {
					t.Fatalf("unexpected tool_call %v", tc)
				}
				if _, ok := fn["arguments"].(string); !ok {
					t.Fatalf("arguments must be a JSON string, got %T", fn["arguments"])
				}
				callID, _ = tc["id"].(string)
				assistantIdx = i
			}
		}
		if m["role"] == "tool" {
			toolIdx = i
			if m["tool_call_id"] != callID || callID == "" || strings.HasPrefix(callID, "adk-") {
				t.Fatalf("tool_call_id %v does not pair assistant call id %q", m["tool_call_id"], callID)
			}
		}
	}
	if assistantIdx < 0 || toolIdx < 0 || assistantIdx > toolIdx {
		t.Fatalf("expected assistant tool_calls before tool response: %v", msgs)
	}
}

func TestContextSwitchRebindsPolicyAndBlocksPatchInObserve(t *testing.T) {
	t.Parallel()

	oa := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		switch n {
		case 1:
			return toolCallMsg("call_a", "switch_kube_context", `{"context":"prod-gke"}`)
		case 2:
			return toolCallMsg("call_b", "list_resources", `{"resource":"nodes","allNamespaces":true}`)
		case 3:
			return toolCallMsg("call_c", "propose_resource_patch", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":3}}"}`)
		default:
			return textMsg("prod-gke has one node; patching is blocked in observe mode.")
		}
	})
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve, ContextOverrides: map[string]engine.PolicyMode{"dev-gke": engine.PolicyPropose}}, false, policy.NewAuditStore(auditPath))
	mgr := devProdManager("dev-gke")
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", gate, mgr)

	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "switch to prod-gke, list all nodes, then scale api to 3",
		Workspace: engine.WorkspaceState{ClusterContext: "dev-gke", Namespace: "dev", PolicyMode: engine.PolicyPropose, SessionID: "switch-1"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.ActiveContext != "prod-gke" || res.ActivePolicy != engine.PolicyObserve {
		t.Fatalf("ActiveContext/Policy = %q/%q, want prod-gke/observe", res.ActiveContext, res.ActivePolicy)
	}
	if mgr.CurrentContext() != "prod-gke" {
		t.Fatalf("ContextManager not switched: %q", mgr.CurrentContext())
	}
	v := res.CapturedView
	if v == nil || len(v.Rows) != 1 || v.Rows[0].Cells[0] != "prod-node-1" {
		t.Fatalf("expected prod Nodes view, got %+v", v)
	}
	prodReader, _ := mgr.CurrentReader()
	if pr := prodReader.(*agentReader); pr.dryRunCalls.Load() != 0 || pr.applyCalls.Load() != 0 {
		t.Fatalf("observe context must receive zero patch calls, got dryRun=%d apply=%d", pr.dryRunCalls.Load(), pr.applyCalls.Load())
	}
	if got := strings.Join(res.ToolCalls, ","); !strings.Contains(got, "switch_kube_context") || !strings.Contains(got, "list_resources") || !strings.Contains(got, "propose_resource_patch") {
		t.Fatalf("ToolCalls = %v", res.ToolCalls)
	}

	reqs := oa.Requests()
	if body := mustJSON(reqs[0]); !strings.Contains(body, `"propose_resource_patch"`) {
		t.Fatalf("propose-started runtime should declare propose_resource_patch")
	}
	if body := mustJSON(reqs[len(reqs)-1]); !strings.Contains(body, "observe") {
		t.Fatalf("final request should carry the observe denial back to the model: %s", truncate(body))
	}

	records, err := policy.NewAuditStore(auditPath).List()
	if err != nil {
		t.Fatalf("audit list: %v", err)
	}
	var denied bool
	for _, r := range records {
		if r.Action == "tool:propose_resource_patch" {
			denied = r.Decision == "tool-denied" && !r.Approved && r.Context == "prod-gke"
		}
	}
	if !denied {
		t.Fatalf("expected tool-denied audit record on prod-gke, got %+v", records)
	}
}

func TestObserveRuntimeOmitsPatchToolAndRejectsUnknownContext(t *testing.T) {
	t.Parallel()

	oa := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return toolCallMsg("call_x", "switch_kube_context", `{"context":"ghost"}`)
		}
		return textMsg("ghost is not configured.")
	})
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve, ContextOverrides: map[string]engine.PolicyMode{"dev-gke": engine.PolicyPropose}}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "a.jsonl")))
	mgr := devProdManager("prod-gke")
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", gate, mgr)
	if _, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "switch to ghost", Workspace: engine.WorkspaceState{SessionID: "obs-1"}}, nil); err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	reqs := oa.Requests()
	if strings.Contains(mustJSON(reqs[0]), `"propose_resource_patch"`) {
		t.Fatalf("observe-started runtime must not declare propose_resource_patch")
	}
	if body := mustJSON(reqs[1]); !strings.Contains(body, "allowed local contexts") || !strings.Contains(body, "dev-gke, prod-gke") {
		t.Fatalf("unknown context error should list allowed local contexts: %s", truncate(body))
	}
	if mgr.CurrentContext() != "prod-gke" {
		t.Fatalf("rejected switch must keep prod-gke, got %q", mgr.CurrentContext())
	}

	oa2 := newScriptedOpenAI(t, func(int, map[string]any) map[string]any { return textMsg("ok") })
	rtNoGate := newProviderRuntime(t, openAIProfile(oa2.URL()), "", nil, devProdManager("dev-gke"))
	if _, err := rtNoGate.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "hi", Workspace: engine.WorkspaceState{SessionID: "nogate"}}, nil); err != nil {
		t.Fatalf("Analyze nil gate: %v", err)
	}
	if strings.Contains(mustJSON(oa2.Requests()[0]), `"propose_resource_patch"`) {
		t.Fatalf("nil PolicyGate must not register propose_resource_patch")
	}
}

func TestParallelToolCallsAreSerializedAndRaceFree(t *testing.T) {
	t.Parallel()

	oa := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return map[string]any{"role": "assistant", "content": "", "tool_calls": []any{
				map[string]any{"id": "p1", "type": "function", "function": map[string]any{"name": "list_resources", "arguments": `{"resource":"pods","namespace":"prod"}`}},
				map[string]any{"id": "p2", "type": "function", "function": map[string]any{"name": "get_cluster_health", "arguments": ""}},
				map[string]any{"id": "p3", "type": "function", "function": map[string]any{"name": "list_kube_contexts", "arguments": "{}"}},
			}}
		}
		return textMsg("done")
	})
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", nil, devProdManager("dev-gke"))
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "pods and health", Workspace: engine.WorkspaceState{SessionID: "par-1"}}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if len(res.ToolCalls) != 3 || res.CapturedView == nil {
		t.Fatalf("expected 3 serialized tool calls and a captured view, got %v / %+v", res.ToolCalls, res.CapturedView)
	}
	if body := mustJSON(oa.Requests()[1]); strings.Contains(body, `"error"`) {
		t.Fatalf("parallel tools should succeed (empty-args \"\" accepted): %s", truncate(body))
	}
}

func TestMaxLLMCallsExhaustionReturnsCapturedViewOrNotice(t *testing.T) {
	t.Parallel()

	looping := newScriptedOpenAI(t, func(int, map[string]any) map[string]any {
		return toolCallMsg("", "list_resources", `{"resource":"nodes"}`)
	})
	rt := newProviderRuntime(t, openAIProfile(looping.URL()), "", nil, devProdManager("dev-gke"))
	var done bool
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "loop", Workspace: engine.WorkspaceState{SessionID: "loop-1"}}, func(d engine.StreamDelta) {
		if d.Done {
			done = true
		}
	})
	if err != nil {
		t.Fatalf("step-limit must not surface as error: %v", err)
	}
	if !done || res.CapturedView == nil || len(res.CapturedView.Rows) != 2 {
		t.Fatalf("expected Done delta and Nodes view after step limit, got done=%v view=%+v", done, res.CapturedView)
	}

	noView := newScriptedOpenAI(t, func(int, map[string]any) map[string]any {
		return toolCallMsg("", "get_resource", `{"resource":"nodes","name":"dev-node-1"}`)
	})
	rt2 := newProviderRuntime(t, openAIProfile(noView.URL()), "", nil, devProdManager("dev-gke"))
	res2, err := rt2.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "loop", Workspace: engine.WorkspaceState{SessionID: "loop-2"}}, nil)
	if err != nil {
		t.Fatalf("step-limit must not surface as error: %v", err)
	}
	if res2.CapturedView != nil || !strings.Contains(res2.Narrative, "maximum") {
		t.Fatalf("expected step-limit notice without view, got view=%+v narrative=%q", res2.CapturedView, res2.Narrative)
	}
}

func TestToolArgsResponsesAndPayloadAreRedactedEndToEnd(t *testing.T) {
	t.Parallel()

	oa := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		switch n {
		case 1:
			return toolCallMsg("r1", "list_resources", `{"resource":"pods","namespace":"prod","labelSelector":"Authorization: Bearer super_secret_args_tok_999"}`)
		case 2:
			return toolCallMsg("r2", "get_pod_logs", `{"pod":"api-1","namespace":"prod","tailLines":99999}`)
		default:
			return textMsg("logs show 5xx errors")
		}
	})
	sessDir := filepath.Join(t.TempDir(), "sessions")
	rt := newProviderRuntimeWithDir(t, openAIProfile(oa.URL()), "", nil, devProdManager("dev-gke"), sessDir)
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "why is api-1 failing", Workspace: engine.WorkspaceState{SessionID: "red-1"}}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.CapturedView == nil || res.CapturedView.Kind != engine.ViewLogAnomaly {
		t.Fatalf("expected log anomaly view, got %+v", res.CapturedView)
	}
	for _, req := range oa.Requests() {
		body := mustJSON(req)
		for _, leak := range []string{"super_secret_args_tok_999", "super_secret_log_tok_777", "changeme"} {
			if strings.Contains(body, leak) {
				t.Fatalf("outbound request leaked %q: %s", leak, truncate(body))
			}
		}
	}
	vraw, _ := json.Marshal(res.CapturedView)
	if strings.Contains(string(vraw), "super_secret_log_tok_777") {
		t.Fatalf("CapturedView leaked log secret")
	}
	if p := rt.LastOutboundPayload(); strings.Contains(p, `\u003cREDACTED`) || !strings.Contains(p, "<REDACTED") {
		t.Fatalf("outbound payload must contain unescaped <REDACTED>: %s", truncate(p))
	}
	files, _ := filepath.Glob(filepath.Join(sessDir, "*.jsonl"))
	if len(files) == 0 {
		t.Fatalf("expected persisted session files")
	}
	for _, f := range files {
		raw, _ := os.ReadFile(f) //nolint:gosec // test reads temp session jsonl file
		if strings.Contains(string(raw), "super_secret_args_tok_999") || strings.Contains(string(raw), "super_secret_log_tok_777") {
			t.Fatalf("session file leaked secret: %s", filepath.Base(f))
		}
	}
}

func TestToolSurfaceResourceLogsPerfGraphUpgradeAndPatch(t *testing.T) {
	t.Parallel()

	oa := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		switch n {
		case 1:
			return toolCallMsg("t1", "get_resource", `{"resource":"pods","name":"api-1"}`)
		case 2:
			return toolCallMsg("t2", "get_resource", `{"resource":"nodes","namespace":"ignored","name":"dev-node-1"}`)
		case 3:
			return toolCallMsg("t3", "get_workload_perf", `{"workload":"api"}`)
		case 4:
			return toolCallMsg("t4", "get_blast_radius", `{"resource":"deploy","name":"api","direction":"bottom-up"}`)
		case 5:
			return toolCallMsg("t5", "run_upgrade_check", `{}`)
		case 6:
			return toolCallMsg("t6", "propose_resource_patch", `{"resource":"deployments","name":"api","patchJson":"not-json"}`)
		case 7:
			return toolCallMsg("t7", "propose_resource_patch", `{"resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":3}}"}`)
		default:
			return textMsg("done")
		}
	})
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "a.jsonl")))
	mgr := devProdManager("dev-gke")
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", gate, mgr)
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "inspect everything", Workspace: engine.WorkspaceState{Namespace: "prod", SessionID: "surface-1"}}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	reqs := oa.Requests()
	toolText := func(i int) string { return mustJSON(reqs[i]) }
	if !strings.Contains(toolText(1), "api-1") || !strings.Contains(toolText(1), "object") {
		t.Fatalf("get_resource should return SafeProjection object: %s", truncate(toolText(1)))
	}
	if strings.Contains(toolText(2), "namespace is required") {
		t.Fatalf("cluster-scoped get_resource must clear namespace")
	}
	if !strings.Contains(toolText(6), "patchJson") {
		t.Fatalf("invalid patch JSON should be rejected: %s", truncate(toolText(6)))
	}
	if res.CapturedView == nil || res.CapturedView.Kind != engine.ViewDiffConfirmation || res.CapturedView.DiffPreview == nil {
		t.Fatalf("expected last successful view to be the dry-run diff, got %+v", res.CapturedView)
	}
	dev, _ := mgr.CurrentReader()
	if dr := dev.(*agentReader); dr.dryRunCalls.Load() != 1 || dr.applyCalls.Load() != 0 {
		t.Fatalf("propose_resource_patch must only dry-run: dryRun=%d apply=%d", dr.dryRunCalls.Load(), dr.applyCalls.Load())
	}
}

func TestRuntimeConfigValidationAirgapAndKeys(t *testing.T) {
	t.Setenv("OPENAI_API_KEY", "")

	newRT := func(cfg agent.RuntimeConfig) error {
		cfg.SessionDir = filepath.Join(t.TempDir(), "s")
		cfg.Reader = newAgentReader("dev")
		_, err := agent.NewRuntime(context.Background(), cfg)
		return err
	}
	if err := newRT(agent.RuntimeConfig{Airgapped: true, AIConfig: config.AIConfig{System2Profile: "c", Profiles: map[string]engine.ModelProfile{
		"c": {Name: "c", Provider: engine.ProviderAnthropic, Model: "claude-opus-5-5", BaseURL: "https://api.anthropic.com"},
	}}, APIKeys: map[string]string{"c": "k"}}); err == nil || !strings.Contains(err.Error(), "airgapped") {
		t.Fatalf("airgapped non-local primary err = %v", err)
	}
	if err := newRT(agent.RuntimeConfig{Airgapped: true, AIConfig: config.AIConfig{System2Profile: "l", Profiles: map[string]engine.ModelProfile{
		"l":     {Name: "l", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: "http://127.0.0.1:11434/v1", FallbackProfile: "cloud"},
		"cloud": {Name: "cloud", Provider: engine.ProviderGemini, Model: "gemini-4-neon", BaseURL: "https://generativelanguage.googleapis.com"},
	}}, APIKeys: map[string]string{"cloud": "k"}}); err == nil || !strings.Contains(err.Error(), "airgapped") {
		t.Fatalf("airgapped non-local fallback err = %v", err)
	}
	if err := newRT(agent.RuntimeConfig{Airgapped: true, AIConfig: config.AIConfig{System2Profile: "e", Profiles: map[string]engine.ModelProfile{
		"e": {Name: "e", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it"},
	}}}); err == nil || !strings.Contains(err.Error(), "airgapped") {
		t.Fatalf("airgapped empty openai-compat baseURL err = %v", err)
	}
	if err := newRT(agent.RuntimeConfig{AIConfig: config.AIConfig{System2Profile: "o", Profiles: map[string]engine.ModelProfile{
		"o": {Name: "o", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: "https://api.example.com/v1"},
	}}}); err == nil || !strings.Contains(err.Error(), "API key") {
		t.Fatalf("non-local openai-compat without key err = %v", err)
	}
	if err := newRT(agent.RuntimeConfig{AIConfig: config.AIConfig{System2Profile: "missing"}}); err == nil {
		t.Fatalf("missing profile should error")
	}
	if err := newRT(agent.RuntimeConfig{Airgapped: true, AIConfig: config.AIConfig{System2Profile: "ok", Profiles: map[string]engine.ModelProfile{
		"ok": {Name: "ok", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: "http://127.0.0.1:11434/v1"},
	}}}); err != nil {
		t.Fatalf("airgapped local Ollama should succeed: %v", err)
	}
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

func truncate(s string) string {
	if len(s) > 1500 {
		return s[:1500] + "..."
	}
	return s
}

func mustJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

type scriptedOpenAI struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []map[string]any
}

func newScriptedOpenAI(t *testing.T, respond func(n int, req map[string]any) map[string]any) *scriptedOpenAI {
	t.Helper()
	s := &scriptedOpenAI{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.reqs = append(s.reqs, body)
		n := len(s.reqs)
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": "stop", "message": respond(n, body)}}})
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *scriptedOpenAI) URL() string { return s.srv.URL + "/v1" }

func (s *scriptedOpenAI) Requests() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.reqs...)
}

func toolCallMsg(id, name, args string) map[string]any {
	return map[string]any{"role": "assistant", "content": nil, "tool_calls": []any{
		map[string]any{"id": id, "type": "function", "function": map[string]any{"name": name, "arguments": args}},
	}}
}

func textMsg(s string) map[string]any {
	return map[string]any{"role": "assistant", "content": s}
}

func openAIProfile(url string) engine.ModelProfile {
	return engine.ModelProfile{Name: "local-ollama", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: url}
}

func newProviderRuntime(t *testing.T, profile engine.ModelProfile, key string, gate *policy.Gate, mgr engine.ContextManager) *agent.Runtime {
	t.Helper()
	return newProviderRuntimeWithDir(t, profile, key, gate, mgr, filepath.Join(t.TempDir(), "sessions"))
}

func newProviderRuntimeWithDir(t *testing.T, profile engine.ModelProfile, key string, gate *policy.Gate, mgr engine.ContextManager, sessDir string) *agent.Runtime {
	t.Helper()
	keys := map[string]string{}
	if key != "" {
		keys[profile.Name] = key
	}
	rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
		AIConfig:       config.AIConfig{System2Profile: profile.Name, Profiles: map[string]engine.ModelProfile{profile.Name: profile}},
		APIKeys:        keys,
		ContextManager: mgr,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		SessionDir:     sessDir,
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	return rt
}

func devProdManager(current string) *k8s.StaticContextManager {
	return k8s.NewStaticContextManager(current,
		k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: newAgentReader("dev")},
		k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: newAgentReader("prod")},
	)
}

type agentReader struct {
	prefix      string
	docs        map[engine.GVR][]engine.ResourceDoc
	dryRunCalls atomic.Int32
	applyCalls  atomic.Int32
}

func newAgentReader(prefix string) *agentReader {
	nodes := []engine.ResourceDoc{{
		Kind: "Node", Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: prefix + "-node-1"},
		Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""},
		Raw:    map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.34.0"}, "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}},
	}}
	if prefix == "dev" {
		nodes = append(nodes, engine.ResourceDoc{
			Kind: "Node", Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "dev-node-2"},
			Raw: map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.34.0"}, "conditions": []any{map[string]any{"type": "Ready", "status": "True"}}}},
		})
	}
	return &agentReader{prefix: prefix, docs: map[engine.GVR][]engine.ResourceDoc{
		engine.GVRNodes: nodes,
		engine.GVRPods: {{
			Kind: "Pod", Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"},
			Labels: map[string]string{"app": "api"},
			Raw:    map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app", "env": []any{map[string]any{"name": "DB_PASSWORD", "value": "changeme"}}}}}, "status": map[string]any{"phase": "Running"}},
		}},
		engine.GVRDeployments: {{
			Kind: "Deployment", Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
			Raw: map[string]any{"spec": map[string]any{"replicas": int64(2), "selector": map[string]any{"matchLabels": map[string]any{"app": "api"}}}},
		}},
	}}
}

func (a *agentReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34, EndpointSlices: true}, nil
}
func (a *agentReader) ResolveGVR(_ context.Context, s string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimPrefix(s, ":")) {
	case "no", "node", "nodes":
		return engine.GVRNodes, nil
	case "po", "pod", "pods":
		return engine.GVRPods, nil
	case "deploy", "deployment", "deployments":
		return engine.GVRDeployments, nil
	case "sec", "secret", "secrets":
		return engine.GVRSecrets, nil
	default:
		return engine.GVR{}, errors.New("unknown resource " + s)
	}
}
func (a *agentReader) PreferredGVR(_ context.Context, c ...engine.GVR) (engine.GVR, bool, error) {
	if len(c) > 0 {
		return c[0], true, nil
	}
	return engine.GVR{}, false, nil
}
func (a *agentReader) Get(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	for _, d := range a.docs[gvr] {
		if d.Ref.Name == name && (d.Ref.Namespace == ns || d.Ref.Namespace == "") {
			cp := d
			return &cp, nil
		}
	}
	return nil, io.EOF
}
func (a *agentReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	var out []engine.ResourceDoc
	for _, d := range a.docs[gvr] {
		if opts.Namespace == "" || d.Ref.Namespace == "" || d.Ref.Namespace == opts.Namespace {
			out = append(out, d)
		}
	}
	return out, nil
}
func (a *agentReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (a *agentReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("ERROR status=503 latency_ms=412 Authorization: Bearer super_secret_log_tok_777 password=\"changeme\"\nINFO ok latency_ms=12\n")), nil
}
func (a *agentReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}
func (a *agentReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return true, nil
}
func (a *agentReader) DryRunPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, pt engine.PatchType) (*engine.PatchPreview, error) {
	a.dryRunCalls.Add(1)
	return &engine.PatchPreview{
		Target:      engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:   pt,
		UnifiedDiff: "- replicas: 2\n+ replicas: 3\n", AppliedPatch: string(patch), DryRunPassed: true,
	}, nil
}
func (a *agentReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	a.applyCalls.Add(1)
	return nil, nil
}
func (a *agentReader) Close() {}

type stubAgentCtx struct {
	adkagent.Context
	ctxErr error
}

func (s stubAgentCtx) Err() error { return s.ctxErr }

func TestBuildModelErrMissingAPIKeyAndEnvVarNaming(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name        string
		profile     engine.ModelProfile
		wantEnvName string
	}{
		{
			name:        "custom apiKeyEnv overrides default",
			profile:     engine.ModelProfile{Name: "custom", Provider: engine.ProviderGemini, Model: "gemini-4-neon", APIKeyEnv: "MY_CUSTOM_KEY"},
			wantEnvName: "MY_CUSTOM_KEY",
		},
		{
			name:        "gemini default env var",
			profile:     engine.ModelProfile{Name: "gem", Provider: engine.ProviderGemini, Model: "gemini-4-neon"},
			wantEnvName: "GEMINI_API_KEY",
		},
		{
			name:        "anthropic default env var",
			profile:     engine.ModelProfile{Name: "ant", Provider: engine.ProviderAnthropic, Model: "claude-opus-5-5"},
			wantEnvName: "ANTHROPIC_API_KEY",
		},
		{
			name:        "openai-compat default env var",
			profile:     engine.ModelProfile{Name: "oai", Provider: engine.ProviderOpenAICompat, Model: "gpt-5", BaseURL: "https://api.example.com/v1"},
			wantEnvName: "OPENAI_API_KEY",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := agent.BuildModel(context.Background(), tc.profile, "", nil)
			if !errors.Is(err, agent.ErrMissingAPIKey) {
				t.Fatalf("expected errors.Is(err, agent.ErrMissingAPIKey), got %v", err)
			}
			if !strings.Contains(err.Error(), "API key") {
				t.Fatalf("expected error to retain 'API key' substring, got %v", err)
			}
			if !strings.Contains(err.Error(), tc.wantEnvName) {
				t.Fatalf("expected error to name %q, got %v", tc.wantEnvName, err)
			}
		})
	}
}

func TestCallbackGuardResetTurnAndTurnGenRace(t *testing.T) {
	t.Parallel()

	var guard agent.CallbackGuard
	cb := guard.BeforeModelCallback()
	req := &adkmodel.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("turn1 Authorization: Bearer secret_turn1_tok_123456", genai.RoleUser),
		},
	}

	// 1. Active Turn 1 succeeds and ResetTurn clears prior state.
	guard.ResetTurn()
	if _, err := cb(stubAgentCtx{}, req); err != nil {
		t.Fatalf("Turn 1 BeforeModelCallback: %v", err)
	}
	if p := guard.LastOutboundPayload(); !strings.Contains(p, "turn1") || strings.Contains(p, "secret_turn1_tok_123456") {
		t.Fatalf("unexpected Turn 1 payload: %q", p)
	}

	// ResetOutboundPayload clears lastOutboundPayload and bumps turnGen without bumping activeTurnGen.
	guard.ResetOutboundPayload()
	if guard.LastOutboundPayload() != "" {
		t.Fatalf("expected empty LastOutboundPayload after ResetOutboundPayload, got %q", guard.LastOutboundPayload())
	}

	// 2a. Unwinding Turn 1 with cancelled context is rejected before writing.
	if _, err := cb(stubAgentCtx{ctxErr: context.Canceled}, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled from BeforeModelCallback, got %v", err)
	}
	if guard.LastOutboundPayload() != "" {
		t.Fatalf("cancelled unwinding callback overwrote payload: %q", guard.LastOutboundPayload())
	}

	// 2b. Unwinding Turn 1 whose generation was invalidated by ResetOutboundPayload cannot overwrite even if ctxErr==nil.
	if _, err := cb(stubAgentCtx{ctxErr: nil}, req); err != nil {
		t.Fatalf("unwinding gen-mismatch callback err = %v", err)
	}
	if guard.LastOutboundPayload() != "" {
		t.Fatalf("stale turnGen overwrote LastOutboundPayload after ResetOutboundPayload: %q", guard.LastOutboundPayload())
	}

	// 3. New ResetTurn arms activeTurnGen == turnGen again and clears tool calls + payload.
	guard.ResetTurn()
	req2 := &adkmodel.LLMRequest{Contents: []*genai.Content{genai.NewContentFromText("turn2 hello", genai.RoleUser)}}
	if _, err := cb(stubAgentCtx{}, req2); err != nil {
		t.Fatalf("Turn 2 BeforeModelCallback: %v", err)
	}
	if !strings.Contains(guard.LastOutboundPayload(), "turn2 hello") {
		t.Fatalf("expected Turn 2 payload captured, got %q", guard.LastOutboundPayload())
	}

	// 4. Runtime-level -race test: Turn 1 blocked in HTTP while cancelled + ResetOutboundPayload + Turn 2 waiting on runMu.
	started := make(chan struct{})
	release := make(chan struct{})
	var call atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := call.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if n == 1 {
			close(started)
			<-release
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "c1", "object": "chat.completion", "model": "gemma-4-26b-a4b-it",
			"choices": []any{map[string]any{"index": 0, "message": textMsg("turn-ok"), "finish_reason": "stop"}},
		})
	}))
	defer srv.Close()

	rt := newProviderRuntime(t, openAIProfile(srv.URL), "", nil, devProdManager("dev-gke"))
	ctx1, cancel1 := context.WithCancel(context.Background())
	turn1Done := make(chan error, 1)
	go func() {
		_, err := rt.Analyze(ctx1, engine.DeepAnalysisRequest{Query: "slow-turn1-marker", Workspace: engine.WorkspaceState{SessionID: "t1"}}, nil)
		turn1Done <- err
	}()
	<-started
	cancel1()
	rt.ResetOutboundPayload()
	if rt.LastOutboundPayload() != "" {
		t.Fatalf("ResetOutboundPayload must clear immediately while Turn 1 holds runMu")
	}

	turn2Done := make(chan (*engine.DeepAnalysisResult), 1)
	go func() {
		res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{Query: "clean-turn2-marker", Workspace: engine.WorkspaceState{SessionID: "t2"}}, nil)
		if err != nil {
			t.Errorf("Turn 2 Analyze failed: %v", err)
		}
		turn2Done <- res
	}()
	close(release)
	if err := <-turn1Done; err != nil && !errors.Is(err, context.Canceled) {
		t.Logf("cancelled turn 1 exited with: %v", err)
	}
	res2 := <-turn2Done
	if res2 == nil || !strings.Contains(res2.OutboundPayload, "clean-turn2-marker") || strings.Contains(res2.OutboundPayload, "slow-turn1-marker") {
		t.Fatalf("Turn 2 OutboundPayload contaminated or missing: %+v", res2)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDecisionRouterOutboundPayloadCaptureAndEarlyClear(t *testing.T) {
	var okHits atomic.Int32
	okSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		okHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"viewKind": "performance-canvas", "viewConfidence": 0.9, "escalateScore": 0.8,
		})
	}))
	defer okSrv.Close()

	err500Srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer err500Srv.Close()

	slowSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(150 * time.Millisecond):
		case <-r.Context().Done():
		}
		w.WriteHeader(http.StatusGatewayTimeout)
	}))
	defer slowSrv.Close()

	profile := engine.ModelProfile{Name: "s1", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: okSrv.URL}
	r := agent.NewDecisionRouter(agent.DecisionConfig{Profile: profile, APIKey: "k", Scrubber: redact.DefaultScrubber()})
	req := engine.DecisionRequest{
		Query:     "inspect Authorization: Bearer tok_supersecret_123456",
		Workspace: engine.WorkspaceState{ClusterContext: "dev-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve},
	}

	// 1. 200 OK captures unescaped <REDACTED> in both DecisionResult.OutboundPayload and LastOutboundPayload().
	res, err := r.Route(context.Background(), req)
	if err != nil || okHits.Load() != 1 {
		t.Fatalf("200 Route failed: res=%+v err=%v", res, err)
	}
	for _, p := range []string{res.OutboundPayload, r.LastOutboundPayload()} {
		if p == "" || !strings.Contains(p, "<REDACTED>") || strings.Contains(p, `\u003cREDACTED`) || strings.Contains(p, "tok_supersecret_123456") {
			t.Fatalf("unexpected S1 OutboundPayload: %q", p)
		}
	}

	// 2. Cancelled ctx.Err() clears Turn 1 LastOutboundPayload at Route entry.
	cCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := r.Route(cCtx, req); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}
	if got := r.LastOutboundPayload(); got != "" {
		t.Fatalf("canceled Route must clear prior LastOutboundPayload, got %q", got)
	}

	// 3. HTTP 500 preserves the transmitted payload via LastOutboundPayload().
	r500 := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile:  engine.ModelProfile{Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: err500Srv.URL},
		APIKey:   "k",
		Scrubber: redact.DefaultScrubber(),
	})
	if _, err := r500.Route(context.Background(), req); !errors.Is(err, engine.ErrDecisionUnavailable) {
		t.Fatalf("500 Route err = %v", err)
	}
	if got := r500.LastOutboundPayload(); got == "" || !strings.Contains(got, "<REDACTED>") {
		t.Fatalf("HTTP 500 must retain transmitted S1 payload, got %q", got)
	}

	// 4. Client timeout preserves transmitted payload via LastOutboundPayload().
	rTimeout := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile:    engine.ModelProfile{Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: slowSrv.URL},
		APIKey:     "k",
		HTTPClient: &http.Client{Timeout: 30 * time.Millisecond},
		Scrubber:   redact.DefaultScrubber(),
	})
	if _, err := rTimeout.Route(context.Background(), req); !errors.Is(err, engine.ErrDecisionUnavailable) {
		t.Fatalf("timeout Route err = %v", err)
	}
	if got := rTimeout.LastOutboundPayload(); got == "" || !strings.Contains(got, "<REDACTED>") {
		t.Fatalf("timeout must retain transmitted S1 payload, got %q", got)
	}

	// 5. Missing-key and --airgapped early returns on non-local URL clear stale LastOutboundPayload at entry.
	nonLocalClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"viewKind":"dynamic-table","viewConfidence":0.9,"escalateScore":0.2}`)),
			}, nil
		}),
	}
	rNonLocal := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile:    engine.ModelProfile{Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", APIKeyEnv: "KAIS_TEST_S1_DYN_KEY", BaseURL: "https://decision.example.com/decide"}, //nolint:gosec // synthetic env var name fixture
		HTTPClient: nonLocalClient,
		Scrubber:   redact.DefaultScrubber(),
	})
	t.Setenv("KAIS_TEST_S1_DYN_KEY", "dyn-key")
	if _, err := rNonLocal.Route(context.Background(), req); err != nil {
		t.Fatalf("rNonLocal Route with key: %v", err)
	}
	if rNonLocal.LastOutboundPayload() == "" {
		t.Fatalf("expected non-empty LastOutboundPayload before missing-key check")
	}
	t.Setenv("KAIS_TEST_S1_DYN_KEY", "")
	if _, err := rNonLocal.Route(context.Background(), req); !errors.Is(err, engine.ErrDecisionUnavailable) {
		t.Fatalf("missing key on non-local URL err = %v, want ErrDecisionUnavailable", err)
	}
	if got := rNonLocal.LastOutboundPayload(); got != "" {
		t.Fatalf("missing-key early return must clear stale LastOutboundPayload, got %q", got)
	}

	rAirgap := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile:   engine.ModelProfile{Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: "https://decision.example.com/decide"},
		APIKey:    "k",
		Airgapped: true,
		Scrubber:  redact.DefaultScrubber(),
	})
	if _, err := rAirgap.Route(context.Background(), req); !errors.Is(err, engine.ErrDecisionUnavailable) || rAirgap.LastOutboundPayload() != "" {
		t.Fatalf("airgap non-local Route err=%v payload=%q", err, rAirgap.LastOutboundPayload())
	}
}

func TestBeforeModelCallbackAllowsThoughtSignatureButBlocksSecretsInThoughts(t *testing.T) {
	t.Parallel()

	// Synthesize realistic 256-byte high-entropy opaque Gemini 3 ThoughtSignature bytes.
	sig := make([]byte, 256)
	for i := range sig {
		sig[i] = byte((i*73 + 19) & 0xff)
	}
	sigCopy := append([]byte(nil), sig...)

	var guard agent.CallbackGuard
	guard.ResetTurn()
	cb := guard.BeforeModelCallback()

	reqWithSig := &adkmodel.LLMRequest{
		Contents: []*genai.Content{
			genai.NewContentFromText("show me all pods under chaos-lab", genai.RoleUser),
			{
				Role: genai.RoleModel,
				Parts: []*genai.Part{
					{
						FunctionCall:     &genai.FunctionCall{ID: "call_1", Name: "list_kube_contexts"},
						ThoughtSignature: sigCopy,
					},
				},
			},
			{
				Role: genai.RoleUser,
				Parts: []*genai.Part{
					{
						FunctionResponse: &genai.FunctionResponse{
							ID:       "call_1",
							Name:     "list_kube_contexts",
							Response: map[string]any{"activeContext": "dev-gke"},
						},
					},
				},
			},
		},
	}

	if _, err := cb(stubAgentCtx{}, reqWithSig); err != nil {
		t.Fatalf("BeforeModelCallback rejected opaque ThoughtSignature: %v", err)
	}
	gotSig := reqWithSig.Contents[1].Parts[0].ThoughtSignature
	if len(gotSig) != len(sig) || string(gotSig) != string(sig) {
		t.Fatalf("BeforeModelCallback mutated Part.ThoughtSignature (%d vs %d bytes)", len(gotSig), len(sig))
	}
	payload := guard.LastOutboundPayload()
	if !strings.Contains(payload, "<GEMINI_THOUGHT_SIGNATURE:256 bytes>") {
		t.Fatalf("expected masked thoughtSignature summary in LastOutboundPayload, got:\n%s", payload)
	}
	if strings.Contains(payload, "<REDACTED") {
		t.Fatalf("masked thoughtSignature must not inflate <REDACTED marker count, got:\n%s", payload)
	}

	// Verify real secrets inside Thought text are still scrubbed (and caught by HasUnredactedSecret if present).
	reqWithSecretThought := &adkmodel.LLMRequest{
		Contents: []*genai.Content{
			{
				Role: genai.RoleModel,
				Parts: []*genai.Part{
					{Thought: true, Text: "Using sk_live_secret_token_9876543210abcdef to query API"},
				},
			},
		},
	}
	if _, err := cb(stubAgentCtx{}, reqWithSecretThought); err != nil {
		t.Fatalf("scrubbable secret in Thought should be scrubbed cleanly, got err: %v", err)
	}
	if gotThought := reqWithSecretThought.Contents[0].Parts[0].Text; strings.Contains(gotThought, "sk_live_secret_token") {
		t.Fatalf("unredacted secret remained in Part.Thought text: %q", gotThought)
	}
}

func TestGeminiSSEStreamingThoughtsToolStepsAndZeroDuplication(t *testing.T) {
	t.Parallel()

	// 192-byte high-entropy ThoughtSignature returned by Gemini on tool call Turn 1 and echoed back on Turn 2.
	sig := make([]byte, 192)
	for i := range sig {
		sig[i] = byte((i*131 + 7) & 0xff)
	}

	var calls atomic.Int32
	var seenTurn2ThoughtSig atomic.Bool
	var seenIncludeThoughts atomic.Bool

	writeSSE := func(w http.ResponseWriter, payload map[string]any) {
		b, _ := json.Marshal(payload)
		_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
	}

	geminiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bodyBytes, _ := io.ReadAll(r.Body)
		bodyText := string(bodyBytes)
		if strings.Contains(bodyText, `"includeThoughts":true`) {
			seenIncludeThoughts.Store(true)
		}
		if strings.Contains(bodyText, `"thoughtSignature"`) {
			seenTurn2ThoughtSig.Store(true)
		}

		n := calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			writeSSE(w, map[string]any{"candidates": []any{map[string]any{
				"content": map[string]any{"role": "model", "parts": []any{map[string]any{"thought": true, "text": "Checking "}}},
			}}})
			writeSSE(w, map[string]any{"candidates": []any{map[string]any{
				"content": map[string]any{"role": "model", "parts": []any{map[string]any{"thought": true, "text": "prod pods."}}},
			}}})
			writeSSE(w, map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content": map[string]any{"role": "model", "parts": []any{map[string]any{
					"thoughtSignature": sig,
					"functionCall":     map[string]any{"name": "list_resources", "args": map[string]any{"resource": "pods", "namespace": "prod"}},
				}}},
			}}})
			return
		}

		writeSSE(w, map[string]any{"candidates": []any{map[string]any{
			"content": map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Found 1 pod "}}},
		}}})
		writeSSE(w, map[string]any{"candidates": []any{map[string]any{
			"finishReason": "STOP",
			"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "in prod."}}},
		}}})
	}))
	defer geminiSrv.Close()

	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))
	rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "gem",
			Profiles: map[string]engine.ModelProfile{
				"gem": {Name: "gem", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", BaseURL: geminiSrv.URL},
			},
		},
		APIKeys:        map[string]string{"gem": "fake-gemini-key"},
		Reader:         newAgentReader("prod"),
		ClusterContext: "dev-gke",
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		SessionDir:     filepath.Join(t.TempDir(), "sessions"),
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}

	var mu sync.Mutex
	var deltas []engine.StreamDelta
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "show me pods in prod",
		Workspace: engine.WorkspaceState{ClusterContext: "dev-gke", SessionID: "sse-1"},
	}, func(d engine.StreamDelta) {
		mu.Lock()
		deltas = append(deltas, d)
		mu.Unlock()
	})
	if err != nil {
		t.Fatalf("Analyze with Gemini 3 ThoughtSignature + SSE failed: %v", err)
	}
	if !seenIncludeThoughts.Load() {
		t.Errorf("expected Gemini request to carry thinkingConfig.includeThoughts=true")
	}
	if !seenTurn2ThoughtSig.Load() {
		t.Errorf("expected Turn 2 request to carry Turn 1 thoughtSignature intact")
	}

	var streamedThoughts, streamedText strings.Builder
	var sawToolStart, sawToolDone, sawToolArgs bool
	for _, d := range deltas {
		streamedThoughts.WriteString(d.Thought)
		streamedText.WriteString(d.Text)
		if d.ToolName == "list_resources" && !d.ToolDone {
			sawToolStart = true
			if strings.Contains(d.ToolArgs, "pods") {
				sawToolArgs = true
			}
		}
		if d.ToolName == "list_resources" && d.ToolDone {
			sawToolDone = true
		}
	}

	if got, want := streamedThoughts.String(), "Checking prod pods."; got != want {
		t.Errorf("streamed thoughts = %q, want %q", got, want)
	}
	if got, want := res.Thoughts, "Checking prod pods."; got != want {
		t.Errorf("res.Thoughts = %q, want %q", got, want)
	}
	if got, want := streamedText.String(), "Found 1 pod in prod."; got != want {
		t.Errorf("streamed text (must not duplicate partial+final) = %q, want %q", got, want)
	}
	if got, want := res.Narrative, "Found 1 pod in prod."; got != want {
		t.Errorf("res.Narrative = %q, want %q", got, want)
	}
	if !sawToolStart || !sawToolArgs || !sawToolDone {
		t.Errorf("tool lifecycle deltas missing: start=%v args=%v done=%v (deltas=%+v)", sawToolStart, sawToolArgs, sawToolDone, deltas)
	}
}

func TestDecisionRouterCandidateChipsAndRedactedContext(t *testing.T) {
	t.Parallel()

	var captured map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&captured)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"viewKind":        "topology-graph",
			"viewConfidence":  0.91,
			"tools":           []string{"get_blast_radius"},
			"escalateScore":   0.82,
			"mutationIntent":  false,
			"suggestedChipID": []string{"2", "1"},
		})
	}))
	defer srv.Close()

	router := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile:  engine.ModelProfile{Name: "s1", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: srv.URL},
		APIKey:   "test-key",
		Scrubber: redact.DefaultScrubber(),
	})

	req := engine.DecisionRequest{
		Query: "Enrich Dash Net Bearer super_secret_token_xyz123",
		Workspace: engine.WorkspaceState{
			ClusterContext: "prod-gke",
			Namespace:      "payments",
			PolicyMode:     engine.PolicyObserve,
			ActiveView:     engine.ViewTopologyGraph,
			ActiveResource: &engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "pay-svc"},
		},
		CandidateChips: []engine.ActionChip{
			{Hotkey: "1", Label: "Inspect SRE", Command: ":dash sre", Tier: engine.TierLocalFast},
			{Hotkey: "2", Label: "Deep RCA", Command: "diagnose services/pay-svc --deep", Tier: engine.TierSystem2Deep},
		},
	}

	res, err := router.Route(context.Background(), req)
	if err != nil {
		t.Fatalf("Route: %v", err)
	}
	if len(res.Chips) != 2 || res.Chips[0].Hotkey != "2" || res.Chips[1].Hotkey != "1" {
		t.Fatalf("expected matched ordered chips [2,1], got %+v", res.Chips)
	}
	candRaw, ok := captured["candidateChips"].([]any)
	if !ok || len(candRaw) != 2 {
		t.Fatalf("expected wire candidateChips array of length 2, got %#v", captured["candidateChips"])
	}
	ctxMap, _ := captured["context"].(map[string]any)
	if ctxMap["activeResource"] != "payments/pay-svc" {
		t.Fatalf("expected context.activeResource=payments/pay-svc, got %#v", ctxMap["activeResource"])
	}
	if strings.Contains(res.OutboundPayload, "super_secret_token_xyz123") {
		t.Fatalf("OutboundPayload leaked unredacted secret: %s", res.OutboundPayload)
	}
}

func TestNaturalKopilotGoogleSearchAndDevKnowledgeMCP(t *testing.T) {
	t.Parallel()

	// 1. Mock Developer Knowledge Streamable HTTP MCP server (JSON + SSE + session header + read-only filter).
	var mcpMu sync.Mutex
	var mcpMethods []string
	var mcpAPIKeys []string
	var mcpSessIDs []string
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)

		mcpMu.Lock()
		mcpMethods = append(mcpMethods, method)
		mcpAPIKeys = append(mcpAPIKeys, r.Header.Get("X-Goog-Api-Key"))
		mcpSessIDs = append(mcpSessIDs, r.Header.Get("MCP-Session-Id"))
		mcpMu.Unlock()

		switch method {
		case "initialize":
			w.Header().Set("MCP-Session-Id", "mcp-sess-42")
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result": map[string]any{
					"protocolVersion": "2025-03-26",
					"serverInfo":      map[string]any{"name": "developer-knowledge", "version": "1.0"},
				},
			})
		case "notifications/initialized":
			w.WriteHeader(http.StatusAccepted)
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "search_documents",
							"description": "Search Google Cloud and GKE developer documentation.",
							"inputSchema": map[string]any{
								"type":       "object",
								"properties": map[string]any{"query": map[string]any{"type": "string"}},
								"required":   []string{"query"},
							},
						},
						map[string]any{
							"name":        "get_documents",
							"description": "Fetch full markdown documents by URI.",
							"inputSchema": map[string]any{
								"type":       "object",
								"properties": map[string]any{"uris": map[string]any{"type": "array"}},
							},
						},
						map[string]any{
							"name":        "delete_doc",
							"description": "Mutating tool that must be filtered out in readOnly mode.",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}},
						},
					},
				},
			})
		case "tools/call":
			payload, _ := json.Marshal(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result": map[string]any{
					"content": []any{
						map[string]any{
							"type": "text",
							"text": "GKE NetworkPolicy egress rule docs: specify policyTypes: [Egress]. Bearer ghp_1234567890abcdefghijklmnopqrstuvwx",
						},
					},
				},
			})
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: message\ndata: " + string(payload) + "\n\n"))
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer mcpSrv.Close()

	// 2. Mock Gemini server inspecting parent functionDeclarations + google_search sub-agent GoogleSearch tool.
	var gemMu sync.Mutex
	var gemBodies []string
	var mode string
	gemSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		bodyStr := string(rawBody)

		gemMu.Lock()
		gemBodies = append(gemBodies, bodyStr)
		curMode := mode
		callIdx := len(gemBodies)
		gemMu.Unlock()

		var resp map[string]any
		switch {
		case curMode == "natural":
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "A Deployment manages stateless Pods, whereas a StatefulSet provides stable network IDs and persistent storage."}}},
			}}}
		case curMode == "search" && strings.Contains(bodyStr, `"googleSearch"`):
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Latest GKE Rapid channel supports Kubernetes 1.32."}}},
			}}}
		case curMode == "search" && callIdx == 1:
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content": map[string]any{"role": "model", "parts": []any{map[string]any{
					"functionCall": map[string]any{"name": "google_search", "args": map[string]any{"request": "latest GKE release"}},
				}}},
			}}}
		case curMode == "search":
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Grounded answer: Latest GKE Rapid channel supports Kubernetes 1.32."}}},
			}}}
		case curMode == "mcp" && !strings.Contains(bodyStr, "functionResponse"):
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content": map[string]any{"role": "model", "parts": []any{map[string]any{
					"functionCall": map[string]any{"name": "devknowledge_search_documents", "args": map[string]any{"query": "GKE NetworkPolicy egress"}},
				}}},
			}}}
		default:
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Per Google Cloud Developer Knowledge: configure policyTypes: [Egress] cleanly."}}},
			}}}
		}

		if strings.Contains(r.URL.Path, "streamGenerateContent") || r.URL.Query().Get("alt") == "sse" {
			b, _ := json.Marshal(resp)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer gemSrv.Close()

	buildRT := func(googleSearch bool, mcpCfg config.MCPConfig, airgapped bool, keys map[string]string) *agent.Runtime {
		t.Helper()
		auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(auditPath))
		profURL := gemSrv.URL
		if airgapped {
			profURL = "http://127.0.0.1:1"
		}
		rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
			AIConfig: config.AIConfig{
				System2Profile: "gem",
				GoogleSearch:   googleSearch,
				Profiles: map[string]engine.ModelProfile{
					"gem": {Name: "gem", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", BaseURL: profURL},
				},
			},
			MCPConfig:      mcpCfg,
			Airgapped:      airgapped,
			APIKeys:        keys,
			Reader:         newAgentReader("prod"),
			ClusterContext: "prod-gke",
			PolicyGate:     gate,
			Scrubber:       redact.DefaultScrubber(),
			SessionDir:     filepath.Join(t.TempDir(), "sessions"),
		})
		if err != nil {
			t.Fatalf("NewRuntime: %v", err)
		}
		return rt
	}

	mcpEnabled := config.MCPConfig{
		DeveloperKnowledge: config.DeveloperKnowledgeConfig{
			Enabled:   true,
			Endpoint:  mcpSrv.URL,
			APIKeyEnv: "GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY",
		},
	}
	keys := map[string]string{
		"gem":                                "gem-key-1",
		"GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY": "devknow-test-key",
	}

	// Subcase A: Natural conversational response without forcing K8s tools.
	gemMu.Lock()
	mode = "natural"
	gemBodies = nil
	gemMu.Unlock()
	rt := buildRT(true, mcpEnabled, false, keys)
	natRes, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "What is the difference between a Deployment and a StatefulSet?",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "nat-1"},
	}, nil)
	if err != nil {
		t.Fatalf("natural Analyze failed: %v", err)
	}
	if len(natRes.ToolCalls) != 0 || !strings.Contains(natRes.Narrative, "Deployment manages stateless Pods") {
		t.Fatalf("unexpected natural response: tools=%v narrative=%q", natRes.ToolCalls, natRes.Narrative)
	}

	gemMu.Lock()
	firstDecl := ""
	if len(gemBodies) > 0 {
		firstDecl = gemBodies[0]
	}
	gemMu.Unlock()
	for _, wantDecl := range []string{"google_search", "devknowledge_search_documents", "devknowledge_get_documents"} {
		if !strings.Contains(firstDecl, wantDecl) {
			t.Errorf("parent declarations missing %q:\n%s", wantDecl, firstDecl)
		}
	}
	if strings.Contains(firstDecl, "delete_doc") {
		t.Errorf("mutating MCP tool delete_doc leaked into readOnly toolset")
	}

	// Subcase B: Google Search delegation triggers geminitool GoogleSearch sub-agent & preserves parent payload.
	gemMu.Lock()
	mode = "search"
	gemBodies = nil
	gemMu.Unlock()
	var deltas []engine.StreamDelta
	searchRes, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "What is the latest GKE Rapid release version?",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "search-1"},
	}, func(d engine.StreamDelta) {
		deltas = append(deltas, d)
	})
	if err != nil {
		t.Fatalf("search Analyze failed: %v", err)
	}
	if !strings.Contains(searchRes.Narrative, "Kubernetes 1.32") {
		t.Errorf("unexpected search narrative: %q", searchRes.Narrative)
	}
	if !slices.Contains(searchRes.ToolCalls, "google_search") {
		t.Errorf("ToolCalls missing google_search: %v", searchRes.ToolCalls)
	}
	gemMu.Lock()
	sawGoogleSearchWire := false
	for _, b := range gemBodies {
		if strings.Contains(b, `"googleSearch"`) {
			sawGoogleSearchWire = true
			break
		}
	}
	gemMu.Unlock()
	if !sawGoogleSearchWire {
		t.Errorf("sub-agent never sent geminitool GoogleSearch wire payload")
	}
	sawDelta := false
	for _, d := range deltas {
		if d.ToolName == "google_search" {
			sawDelta = true
			break
		}
	}
	if !sawDelta {
		t.Errorf("StreamDelta missing google_search event: %+v", deltas)
	}

	// Subcase C: Developer Knowledge MCP tool call passes X-Goog-Api-Key + MCP-Session-Id, parses SSE, scrubs secrets.
	gemMu.Lock()
	mode = "mcp"
	gemBodies = nil
	gemMu.Unlock()
	mcpRes, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "How do GKE NetworkPolicy egress rules work?",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "mcp-1"},
	}, nil)
	if err != nil {
		t.Fatalf("mcp Analyze failed: %v", err)
	}
	if !slices.Contains(mcpRes.ToolCalls, "devknowledge_search_documents") {
		t.Errorf("ToolCalls missing devknowledge_search_documents: %v", mcpRes.ToolCalls)
	}
	if !strings.Contains(mcpRes.Narrative, "Developer Knowledge") {
		t.Errorf("unexpected MCP narrative: %q", mcpRes.Narrative)
	}
	if strings.Contains(mcpRes.OutboundPayload, "ghp_1234567890abcdefghijklmnopqrstuvwx") {
		t.Errorf("MCP secret leaked into OutboundPayload")
	}

	mcpMu.Lock()
	methodsSnap := append([]string(nil), mcpMethods...)
	keysSnap := append([]string(nil), mcpAPIKeys...)
	sessSnap := append([]string(nil), mcpSessIDs...)
	mcpMu.Unlock()
	if !slices.Contains(methodsSnap, "initialize") || !slices.Contains(methodsSnap, "tools/list") || !slices.Contains(methodsSnap, "tools/call") {
		t.Errorf("missing expected MCP JSON-RPC methods: %v", methodsSnap)
	}
	if len(keysSnap) == 0 || keysSnap[0] != "devknow-test-key" {
		t.Errorf("expected X-Goog-Api-Key=devknow-test-key, got %v", keysSnap)
	}
	if !slices.Contains(sessSnap, "mcp-sess-42") {
		t.Errorf("expected MCP-Session-Id mcp-sess-42 echoed after initialize, got %v", sessSnap)
	}

	// Subcase D: GoogleSearch=false omits google_search declaration; broken MCP degrades cleanly.
	errMCPSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusForbidden)
	}))
	defer errMCPSrv.Close()

	gemMu.Lock()
	mode = "natural"
	gemBodies = nil
	gemMu.Unlock()
	rtDegraded := buildRT(false, config.MCPConfig{
		DeveloperKnowledge: config.DeveloperKnowledgeConfig{Enabled: true, Endpoint: errMCPSrv.URL, APIKeyEnv: "GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY"},
	}, false, keys)
	if _, err := rtDegraded.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "Hello Kopilot",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "deg-1"},
	}, nil); err != nil {
		t.Fatalf("degraded MCP should not fail Analyze: %v", err)
	}
	gemMu.Lock()
	noSearchDecl := ""
	if len(gemBodies) > 0 {
		noSearchDecl = gemBodies[0]
	}
	gemMu.Unlock()
	if strings.Contains(noSearchDecl, "google_search") {
		t.Errorf("google_search should be omitted when GoogleSearch=false")
	}
}

func TestSkillsToolsetDevKnowledgeResourcesAndHygiene(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Default NewSkillsToolset and EnableDevKnowledge=false stay limited to the 8 core SRE skills.
	_, defaultNames, err := agent.NewSkillsToolset(ctx, "")
	if err != nil {
		t.Fatalf("NewSkillsToolset: %v", err)
	}
	if len(defaultNames) != 8 || slices.Contains(defaultNames, "retrieving-developer-knowledge") {
		t.Fatalf("default skills = %v, want 8 core SRE runbooks without retrieving-developer-knowledge", defaultNames)
	}

	_, disabledNames, err := agent.NewSkillsToolsetWithOptions(ctx, agent.SkillsOptions{EnableDevKnowledge: false})
	if err != nil {
		t.Fatalf("NewSkillsToolsetWithOptions(false): %v", err)
	}
	if !slices.Equal(disabledNames, defaultNames) {
		t.Fatalf("EnableDevKnowledge=false names = %v, want %v", disabledNames, defaultNames)
	}

	// 2. EnableDevKnowledge=true mounts DevKnowledgeFS and merges UserSkillsDir cleanly.
	userDir := t.TempDir()
	customDir := filepath.Join(userDir, "custom-runbook")
	if mkErr := os.MkdirAll(customDir, 0o700); mkErr != nil {
		t.Fatalf("mkdir customDir: %v", mkErr)
	}
	if wErr := os.WriteFile(filepath.Join(customDir, "SKILL.md"), []byte("---\nname: custom-runbook\ndescription: Custom SRE runbook.\n---\n# Custom\n"), 0o600); wErr != nil {
		t.Fatalf("write custom SKILL.md: %v", wErr)
	}

	ts, enabledNames, err := agent.NewSkillsToolsetWithOptions(ctx, agent.SkillsOptions{
		UserSkillsDir:      userDir,
		EnableDevKnowledge: true,
	})
	if err != nil {
		t.Fatalf("NewSkillsToolsetWithOptions(true): %v", err)
	}
	if ts == nil {
		t.Fatalf("expected non-nil SkillToolset")
	}
	for _, wantName := range []string{"crashloop-backoff", "custom-runbook", "retrieving-developer-knowledge"} {
		if !slices.Contains(enabledNames, wantName) {
			t.Errorf("enabledNames missing %q: %v", wantName, enabledNames)
		}
	}

	// 3. Validate DevKnowledgeFS frontmatter, instructions, and references via ADK skill.Source.
	src := skill.NewFileSystemSource(skills.DevKnowledgeFS)
	fms, err := src.ListFrontmatters(ctx)
	if err != nil {
		t.Fatalf("ListFrontmatters: %v", err)
	}
	if len(fms) != 1 || fms[0].Name != "retrieving-developer-knowledge" {
		t.Fatalf("DevKnowledgeFS frontmatters = %+v, want single retrieving-developer-knowledge", fms)
	}
	fm, err := src.LoadFrontmatter(ctx, "retrieving-developer-knowledge")
	if err != nil {
		t.Fatalf("LoadFrontmatter: %v", err)
	}
	if err := skill.Validate(fm); err != nil {
		t.Fatalf("skill.Validate: %v", err)
	}
	if fm.License != "Apache-2.0" {
		t.Errorf("License = %q, want Apache-2.0", fm.License)
	}
	if fm.Metadata["publisher"] != "google" || fm.Metadata["version"] != "1.0.3" || !strings.Contains(fm.Metadata["upstream"], "github.com/google/skills") {
		t.Errorf("unexpected Metadata: %#v", fm.Metadata)
	}

	instr, err := src.LoadInstructions(ctx, "retrieving-developer-knowledge")
	if err != nil {
		t.Fatalf("LoadInstructions: %v", err)
	}
	for _, want := range []string{
		"devknowledge_answer_query",
		"devknowledge_search_documents",
		"devknowledge_get_documents",
		"429",
		"RESOURCE_EXHAUSTED",
		"PERMISSION_DENIED",
		"UNAUTHENTICATED",
		"401",
		"403",
		"could not be reached",
		"documents/{uri_without_scheme}",
		"references/mcp-usage.md",
		"references/supported-domains.md",
	} {
		if !strings.Contains(instr, want) {
			t.Errorf("SKILL.md instructions missing %q", want)
		}
	}

	refs, err := src.ListResources(ctx, "retrieving-developer-knowledge", "references")
	if err != nil {
		t.Fatalf("ListResources(references): %v", err)
	}
	for _, wantRef := range []string{"references/mcp-usage.md", "references/supported-domains.md"} {
		if !slices.Contains(refs, wantRef) {
			t.Fatalf("ListResources missing %q: %v", wantRef, refs)
		}
	}

	readResource := func(rel string) string {
		t.Helper()
		rc, openErr := src.LoadResource(ctx, "retrieving-developer-knowledge", rel)
		if openErr != nil {
			t.Fatalf("LoadResource(%s): %v", rel, openErr)
		}
		defer func() { _ = rc.Close() }()
		raw, readErr := io.ReadAll(rc)
		if readErr != nil {
			t.Fatalf("ReadAll(%s): %v", rel, readErr)
		}
		return string(raw)
	}

	mcpUsage := readResource("references/mcp-usage.md")
	for _, want := range []string{"devknowledge_search_documents", "devknowledge_answer_query", "devknowledge_get_documents", "429", "documents/{uri_without_scheme}"} {
		if !strings.Contains(mcpUsage, want) {
			t.Errorf("references/mcp-usage.md missing %q", want)
		}
	}

	domains := readResource("references/supported-domains.md")
	for _, want := range []string{"docs.cloud.google.com", "ai.google.dev", "adk.dev", "go.dev"} {
		if !strings.Contains(domains, want) {
			t.Errorf("references/supported-domains.md missing %q", want)
		}
	}

	// 4. Negative hygiene: zero shell/curl/gcloud/REST fallback or User-Agent telemetry tags across frontmatter + docs.
	combined := strings.ToLower(fm.Description + "\n" + instr + "\n" + mcpUsage + "\n" + domains)
	for _, forbidden := range []string{
		"curl ",
		"curl\n",
		"gcloud ",
		"cloudsdk_metrics_request_attribution",
		"api-fallback.md",
		"attribution.md",
		"agent-skills/1.0",
		"documents:searchdocumentchunks",
		"documents:batchget",
	} {
		if strings.Contains(combined, forbidden) {
			t.Errorf("embedded Developer Knowledge bundle contains forbidden shell/telemetry token %q", forbidden)
		}
	}
}

func TestRuntimeDevKnowledgeSkillConditionalLoading(t *testing.T) {
	for _, env := range []string{
		"GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY",
		"DEVELOPERKNOWLEDGE_API_KEY",
		"GOOGLE_API_KEY",
		"GEMINI_API_KEY",
	} {
		t.Setenv(env, "")
	}

	var mcpMu sync.Mutex
	var mcpKeys []string
	var mcpUserAgents []string
	mcpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mcpMu.Lock()
		mcpKeys = append(mcpKeys, r.Header.Get("X-Goog-Api-Key"))
		mcpUserAgents = append(mcpUserAgents, r.Header.Get("User-Agent"))
		mcpMu.Unlock()

		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		method, _ := rpc["method"].(string)
		switch method {
		case "initialize":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("MCP-Session-Id", "dk-cond-sess")
			_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": rpc["id"], "result": map[string]any{}})
		case "notifications/initialized":
			w.WriteHeader(http.StatusNoContent)
		case "tools/list":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result": map[string]any{
					"tools": []any{
						map[string]any{
							"name":        "search_documents",
							"description": "Search official Google docs.",
							"inputSchema": map[string]any{"type": "object", "properties": map[string]any{"query": map[string]any{"type": "string"}}},
						},
					},
				},
			})
		case "tools/call":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"jsonrpc": "2.0",
				"id":      rpc["id"],
				"result": map[string]any{
					"content": []any{map[string]any{"type": "text", "text": "Cloud Run overview docs."}},
				},
			})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer mcpSrv.Close()

	var gemMu sync.Mutex
	var gemBodies []string
	var forceToolCall bool
	gemSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawBody, _ := io.ReadAll(r.Body)
		bodyStr := string(rawBody)

		gemMu.Lock()
		gemBodies = append(gemBodies, bodyStr)
		callTool := forceToolCall
		gemMu.Unlock()

		var resp map[string]any
		if callTool && !strings.Contains(bodyStr, "functionResponse") {
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content": map[string]any{"role": "model", "parts": []any{map[string]any{
					"functionCall": map[string]any{"name": "devknowledge_search_documents", "args": map[string]any{"query": "cloud run overview"}},
				}}},
			}}}
		} else {
			resp = map[string]any{"candidates": []any{map[string]any{
				"finishReason": "STOP",
				"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Done."}}},
			}}}
		}

		if strings.Contains(r.URL.Path, "streamGenerateContent") || r.URL.Query().Get("alt") == "sse" {
			b, _ := json.Marshal(resp)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer gemSrv.Close()

	runCase := func(enabled, airgapped bool, keys map[string]string, toolCall bool) (*engine.DeepAnalysisResult, string) {
		t.Helper()
		gemMu.Lock()
		gemBodies = nil
		forceToolCall = toolCall
		gemMu.Unlock()

		auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(auditPath))
		rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
			AIConfig: config.AIConfig{
				System2Profile: "gem",
				Profiles: map[string]engine.ModelProfile{
					"gem": {Name: "gem", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", BaseURL: gemSrv.URL},
				},
			},
			MCPConfig: config.MCPConfig{
				DeveloperKnowledge: config.DeveloperKnowledgeConfig{
					Enabled:   enabled,
					Endpoint:  mcpSrv.URL,
					APIKeyEnv: config.DefaultDeveloperKnowledgeAPIKeyEnv,
				},
			},
			Airgapped:      airgapped,
			APIKeys:        keys,
			Reader:         newAgentReader("prod"),
			ClusterContext: "prod-gke",
			PolicyGate:     gate,
			Scrubber:       redact.DefaultScrubber(),
			SessionDir:     filepath.Join(t.TempDir(), "sessions"),
		})
		if err != nil {
			t.Fatalf("NewRuntime(enabled=%v, airgapped=%v): %v", enabled, airgapped, err)
		}
		defer func() { _ = rt.Close() }()

		res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
			Query:     "Explain Cloud Run deployment flags",
			Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "s-dk"},
		}, nil)
		if err != nil {
			t.Fatalf("Analyze(enabled=%v, airgapped=%v): %v", enabled, airgapped, err)
		}
		gemMu.Lock()
		body := ""
		if len(gemBodies) > 0 {
			body = gemBodies[0]
		}
		gemMu.Unlock()
		return res, body
	}

	// 1. Enabled + non-airgapped + DEVELOPERKNOWLEDGE_API_KEY env fallback activates skill & clean headers.
	t.Setenv("DEVELOPERKNOWLEDGE_API_KEY", "dk-fallback-key")
	enabledRes, enabledBody := runCase(true, false, map[string]string{"gem": "gem-key"}, true)
	if !slices.Contains(enabledRes.LoadedSkills, "retrieving-developer-knowledge") || len(enabledRes.LoadedSkills) != 9 {
		t.Errorf("enabled LoadedSkills = %v, want 9 skills including retrieving-developer-knowledge", enabledRes.LoadedSkills)
	}
	if !strings.Contains(enabledBody, "retrieving-developer-knowledge") || !strings.Contains(enabledBody, "devknowledge_search_documents") {
		t.Errorf("enabled Gemini request missing skill/tool catalog:\n%s", enabledBody)
	}
	mcpMu.Lock()
	keysSnap := append([]string(nil), mcpKeys...)
	uaSnap := append([]string(nil), mcpUserAgents...)
	mcpMu.Unlock()
	if len(keysSnap) == 0 || keysSnap[0] != "dk-fallback-key" {
		t.Errorf("expected X-Goog-Api-Key=dk-fallback-key, got %v", keysSnap)
	}
	for _, ua := range uaSnap {
		if strings.Contains(ua, "agent-skills/") {
			t.Errorf("unexpected telemetry User-Agent header %q on devknowledge MCP request", ua)
		}
	}

	// 2. Airgapped=true omits retrieving-developer-knowledge even with DEVELOPERKNOWLEDGE_API_KEY set.
	airRes, airBody := runCase(true, true, map[string]string{"gem": "gem-key"}, false)
	if slices.Contains(airRes.LoadedSkills, "retrieving-developer-knowledge") || len(airRes.LoadedSkills) != 8 {
		t.Errorf("airgapped LoadedSkills = %v, want 8 core SRE skills only", airRes.LoadedSkills)
	}
	if strings.Contains(airBody, "retrieving-developer-knowledge") || strings.Contains(airBody, "devknowledge_") {
		t.Errorf("airgapped Gemini request leaked devknowledge skill or tools")
	}

	// 3. Enabled=false omits retrieving-developer-knowledge.
	disRes, disBody := runCase(false, false, map[string]string{"gem": "gem-key"}, false)
	if slices.Contains(disRes.LoadedSkills, "retrieving-developer-knowledge") || len(disRes.LoadedSkills) != 8 {
		t.Errorf("disabled LoadedSkills = %v, want 8 core SRE skills only", disRes.LoadedSkills)
	}
	if strings.Contains(disBody, "retrieving-developer-knowledge") {
		t.Errorf("disabled Gemini request leaked retrieving-developer-knowledge")
	}

	// 4. Empty API key omits retrieving-developer-knowledge.
	t.Setenv("DEVELOPERKNOWLEDGE_API_KEY", "")
	noKeyRes, noKeyBody := runCase(true, false, map[string]string{"gem": "gem-key"}, false)
	if slices.Contains(noKeyRes.LoadedSkills, "retrieving-developer-knowledge") || len(noKeyRes.LoadedSkills) != 8 {
		t.Errorf("unkeyed LoadedSkills = %v, want 8 core SRE skills only", noKeyRes.LoadedSkills)
	}
	if strings.Contains(noKeyBody, "retrieving-developer-knowledge") {
		t.Errorf("unkeyed Gemini request leaked retrieving-developer-knowledge")
	}

	// 5. NewRuntime error after buildMCPToolsets returns cleanly without leaking closers.
	badSessFile := filepath.Join(t.TempDir(), "not-a-dir")
	if wErr := os.WriteFile(badSessFile, []byte("x"), 0o600); wErr != nil {
		t.Fatalf("write badSessFile: %v", wErr)
	}
	t.Setenv("DEVELOPERKNOWLEDGE_API_KEY", "dk-fallback-key")
	_, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "gem",
			Profiles:       map[string]engine.ModelProfile{"gem": {Name: "gem", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", BaseURL: gemSrv.URL}},
		},
		MCPConfig: config.MCPConfig{
			DeveloperKnowledge: config.DeveloperKnowledgeConfig{Enabled: true, Endpoint: mcpSrv.URL, APIKeyEnv: config.DefaultDeveloperKnowledgeAPIKeyEnv},
		},
		APIKeys:        map[string]string{"gem": "gem-key"},
		Reader:         newAgentReader("prod"),
		ClusterContext: "prod-gke",
		Scrubber:       redact.DefaultScrubber(),
		SessionDir:     badSessFile,
	})
	if err == nil {
		t.Fatalf("expected NewRuntime with invalid SessionDir file to fail")
	}
}

func TestListResourcesToolScrubsSecretsAndRedactsSensitiveCells(t *testing.T) {
	t.Parallel()

	mgr := devProdManager("dev-gke")
	r, _ := mgr.CurrentReader()
	ar := r.(*agentReader)
	fakeToken := "ghp_" + "supersecret_1234567890"
	ar.docs[engine.GVRSecrets] = []engine.ResourceDoc{{
		Kind: "Secret",
		Ref:  engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "tls-api"},
		Labels: map[string]string{
			"app": fakeToken,
		},
		Raw: map[string]any{
			"type": fakeToken,
			"data": map[string]any{"entryA": "c2VjcmV0"},
		},
	}}

	oa := newScriptedOpenAI(t, func(n int, req map[string]any) map[string]any {
		if n == 1 {
			return toolCallMsg("call_sec", "list_resources", `{"resource":"secrets","namespace":"prod"}`)
		}
		msgs, _ := req["messages"].([]any)
		for _, raw := range msgs {
			m, _ := raw.(map[string]any)
			if m["role"] == "tool" {
				content, _ := m["content"].(string)
				if strings.Contains(content, fakeToken) || strings.Contains(content, "c2VjcmV0") || strings.Contains(content, "entryA") {
					t.Errorf("list_resources tool output leaked secret material: %s", content)
				}
			}
		}
		return textMsg("Listed secrets safely.")
	})
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", nil, mgr)
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "list secrets in prod",
		Workspace: engine.WorkspaceState{Namespace: "prod", SessionID: "sec-1"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.CapturedView == nil || len(res.CapturedView.Rows) != 1 || res.CapturedView.Rows[0].Cells[1] == fakeToken {
		t.Fatalf("CapturedView rows not scrubbed: %+v", res.CapturedView)
	}
}

type agentGatewayReader struct {
	*agentReader
	reg      *k8s.DiscoveryRegistry
	listErrs map[engine.GVR]error
	mu       sync.Mutex
	seenNS   map[engine.GVR][]string
}

func (a *agentGatewayReader) ResolveGVR(ctx context.Context, s string) (engine.GVR, error) {
	if gvr, err := a.reg.ResolveGVR(ctx, s); err == nil {
		return gvr, nil
	}
	return a.agentReader.ResolveGVR(ctx, s)
}

func (a *agentGatewayReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	a.mu.Lock()
	if a.seenNS == nil {
		a.seenNS = make(map[engine.GVR][]string)
	}
	a.seenNS[gvr] = append(a.seenNS[gvr], opts.Namespace)
	a.mu.Unlock()
	if err := a.listErrs[gvr]; err != nil {
		return nil, err
	}
	return a.agentReader.List(ctx, gvr, opts)
}

func TestListResourcesGatewayAPIPrebakedTableAndRBACError(t *testing.T) {
	t.Parallel()

	base := newAgentReader("codahive")
	base.docs[engine.GVRGateways] = []engine.ResourceDoc{{
		APIVersion: "gateway.networking.k8s.io/v1", Kind: "Gateway",
		Ref: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways", Namespace: "codahive", Name: "codahive"},
		Raw: map[string]any{
			"spec": map[string]any{
				"gatewayClassName": "cilium",
				"listeners":        []any{map[string]any{"name": "http", "protocol": "HTTP", "port": 80}},
			},
			"status": map[string]any{
				"addresses":  []any{map[string]any{"value": "34.5.6.7"}},
				"conditions": []any{map[string]any{"type": "Programmed", "status": "True"}},
			},
		},
	}}
	base.docs[engine.GVRGatewayClasses] = []engine.ResourceDoc{{
		APIVersion: "gateway.networking.k8s.io/v1", Kind: "GatewayClass",
		Ref: engine.ResourceRef{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gatewayclasses", Name: "cilium"},
		Raw: map[string]any{"spec": map[string]any{"controllerName": "io.cilium/gateway-controller"}},
	}}
	gwReader := &agentGatewayReader{
		agentReader: base,
		reg:         k8s.NewDiscoveryRegistry(nil),
		listErrs: map[engine.GVR]error{
			engine.GVRHTTPRoutes: errors.New("forbidden (403): httproutes denied"),
		},
	}
	mgr := k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: gwReader})

	var step atomic.Int32
	oa := newScriptedOpenAI(t, func(_ int, req map[string]any) map[string]any {
		switch step.Add(1) {
		case 1:
			return toolCallMsg("c1", "list_resources", `{"resource":"gtw","namespace":"codahive"}`)
		case 2:
			return toolCallMsg("c2", "list_resources", `{"resource":"gc","namespace":"codahive"}`)
		case 3:
			return toolCallMsg("c3", "list_resources", `{"resource":"httproute","namespace":"codahive"}`)
		default:
			msgs, _ := req["messages"].([]any)
			var sawErr bool
			for _, raw := range msgs {
				m, _ := raw.(map[string]any)
				if m["role"] == "tool" {
					c, _ := m["content"].(string)
					if strings.Contains(c, "forbidden (403)") {
						sawErr = true
					}
				}
			}
			if !sawErr {
				t.Errorf("expected RBAC 403 tool error surfaced in tool messages")
			}
			return textMsg("Done.")
		}
	})
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", nil, mgr)
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "inspect gateways",
		Workspace: engine.WorkspaceState{Namespace: "codahive", SessionID: "gw-1"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.CapturedView == nil || len(res.CapturedView.Columns) != 4 || res.CapturedView.Columns[1].Name != "CONTROLLER" {
		t.Fatalf("expected last successful CapturedView to be GatewayClass table, got %+v", res.CapturedView)
	}
	gwReader.mu.Lock()
	gcNS := gwReader.seenNS[engine.GVRGatewayClasses]
	gwReader.mu.Unlock()
	if len(gcNS) == 0 || gcNS[0] != "" {
		t.Errorf("expected GatewayClass list_resources to clear namespace, got %v", gcNS)
	}
}

type dpv2AgentReader struct {
	*agentReader
	dpv2Mu      sync.Mutex
	netSig      *engine.NetworkSignals
	netErr      error
	gotNetQuery []engine.NetworkSignalsQuery
	flowSnap    *engine.FlowSnapshot
	flowErr     error
	gotFlowQ    []engine.FlowQuery
}

func (d *dpv2AgentReader) NetworkSignals(_ context.Context, q engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	d.dpv2Mu.Lock()
	d.gotNetQuery = append(d.gotNetQuery, q)
	sig, err := d.netSig, d.netErr
	d.dpv2Mu.Unlock()
	return sig, err
}

func (d *dpv2AgentReader) GetFlows(_ context.Context, q engine.FlowQuery) (*engine.FlowSnapshot, error) {
	d.dpv2Mu.Lock()
	d.gotFlowQ = append(d.gotFlowQ, q)
	snap, err := d.flowSnap, d.flowErr
	d.dpv2Mu.Unlock()
	return snap, err
}

func (d *dpv2AgentReader) recordedQueries() ([]engine.NetworkSignalsQuery, []engine.FlowQuery) {
	d.dpv2Mu.Lock()
	defer d.dpv2Mu.Unlock()
	nq := append([]engine.NetworkSignalsQuery(nil), d.gotNetQuery...)
	fq := append([]engine.FlowQuery(nil), d.gotFlowQ...)
	return nq, fq
}

func TestScrubViewSpecAndPromptRedactsDPv2SignalsAndFlows(t *testing.T) {
	t.Parallel()

	s := redact.DefaultScrubber()
	const (
		bearerSec = "Authorization: Bearer super_secret_dpv2_tok_9911"
		inlineKV  = "--tls-key=super_inline_tls_secret_7722"
		kvSec     = "password=dpv2_leak_pw_3344"
	)

	view := &engine.ViewSpec{
		Kind:     engine.ViewTopologyGraph,
		Title:    "Dash Net " + bearerSec,
		Subtitle: "degraded: " + inlineKV,
		Tier:     engine.TierSystem2Deep,
		Rows: []engine.TableRow{
			{ID: "flow-0", Cells: []string{"1m", "DROPPED", "EGRESS", "prod/api-1", "api.example.com/pay?token=query_secret_5566", "HTTP/443 GET /pay " + bearerSec, "POLICY_DENIED " + kvSec}},
		},
		Performance: &engine.AppPerformanceReport{
			Summary:         "eBPF drops " + inlineKV,
			DegradedSources: []string{"pods/proxy denied " + bearerSec},
			NetworkSignals: &engine.NetworkSignals{
				Available:      false,
				Source:         "unavailable " + kvSec,
				DegradedReason: "kube-system pods/proxy denied " + inlineKV,
				TopDropReasons: []engine.DropReasonCount{{Reason: "POLICY_DENIED " + bearerSec, Direction: "egress " + kvSec, Total: 5}},
			},
		},
		Graph: &engine.BlastRadiusView{
			Root:      engine.ResourceRef{Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api " + kvSec},
			Direction: "top-down",
			Nodes: []engine.GraphNode{
				{ID: "fqdn/api.example.com", Ref: engine.ResourceRef{Resource: "fqdns", Name: "api.example.com " + bearerSec}, Status: "denied " + inlineKV},
			},
			Edges: []engine.GraphEdge{
				{From: "pod/prod/api-1", To: "fqdn/api.example.com", Relation: "dropped-flow " + kvSec, Broken: true},
			},
		},
		Cockpit: &engine.CockpitSummary{
			Kind:            "net",
			Banner:          "banner " + bearerSec,
			DegradedSources: []string{"autopilot " + inlineKV},
			KPIs: []engine.CockpitKPI{
				{Label: "POLICY DROPS/S " + kvSec, Value: "12.5/s " + inlineKV, Detail: "POLICY_DENIED " + bearerSec},
			},
		},
		Warnings: []string{"hubble unreachable " + kvSec},
	}

	agent.ScrubViewSpecForTest(view, s)
	rawView, _ := json.Marshal(view)
	for _, leak := range []string{"super_secret_dpv2_tok_9911", "super_inline_tls_secret_7722", "dpv2_leak_pw_3344", "query_secret_5566"} {
		if strings.Contains(string(rawView), leak) {
			t.Fatalf("scrubViewSpec leaked %q in ViewSpec: %s", leak, rawView)
		}
	}

	// End-to-end Analyze grounded prompt redaction across Turn0Perf.NetworkSignals and Turn0Graph.
	oa := newScriptedOpenAI(t, func(int, map[string]any) map[string]any {
		return textMsg("No packet drops leaked.")
	})
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", nil, devProdManager("dev-gke"))
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "diagnose drops " + inlineKV,
		Workspace: engine.WorkspaceState{Namespace: "prod", SessionID: "dpv2-prompt-1"},
		Turn0Perf: &engine.AppPerformanceReport{
			DegradedSources: []string{"Autopilot " + bearerSec},
			NetworkSignals: &engine.NetworkSignals{
				DegradedReason: "anetd error " + kvSec,
				TopDropReasons: []engine.DropReasonCount{{Reason: "CT_MAP_FULL " + inlineKV}},
			},
		},
		Turn0Graph: &engine.BlastRadiusView{
			Direction: "top-down",
			Nodes:     []engine.GraphNode{{ID: "fqdn/ext", Ref: engine.ResourceRef{Resource: "fqdns", Name: "ext.example.com"}, Status: "err " + bearerSec}},
			Edges:     []engine.GraphEdge{{From: "pod/prod/api-1", To: "fqdn/ext", Relation: "dropped-flow " + kvSec, Broken: true}},
		},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	for _, leak := range []string{"super_secret_dpv2_tok_9911", "super_inline_tls_secret_7722", "dpv2_leak_pw_3344"} {
		if strings.Contains(res.OutboundPayload, leak) {
			t.Fatalf("LastOutboundPayload leaked %q: %s", leak, truncate(res.OutboundPayload))
		}
		if strings.Contains(mustJSON(oa.Requests()), leak) {
			t.Fatalf("OpenAI request leaked %q", leak)
		}
	}
	if strings.Contains(res.OutboundPayload, `\u003cREDACTED`) {
		t.Fatalf("LastOutboundPayload must not HTML-escape <REDACTED>: %s", truncate(res.OutboundPayload))
	}
}

func TestSystem2DataplaneSignalsAndNetworkFlowsTools(t *testing.T) {
	t.Parallel()

	base := newAgentReader("prod")
	base.docs[engine.GVRPods] = []engine.ResourceDoc{{
		Kind:   "Pod",
		Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-1"},
		Labels: map[string]string{"app": "checkout"},
		Raw: map[string]any{
			"spec": map[string]any{"nodeName": "gke-node-1"},
		},
	}}
	dpv2 := &dpv2AgentReader{
		agentReader: base,
		netSig: &engine.NetworkSignals{
			Available:        true,
			Source:           "anetd-metrics",
			DropRatePerS:     14.5,
			TCPRSTRatePerS:   6.0,
			HealthyAnetdPods: 2,
			TotalAnetdPods:   2,
			ScrapedNodes:     1,
			DNSAvailable:     false,
			DNSErrorRatePerS: 9.0, // must be suppressed when DNSAvailable=false
			HTTPL7Available:  false,
			HTTP5xxRatePerS:  4.0, // must be suppressed when HTTPL7Available=false
			HTTPP95Ms:        500, // must be suppressed when HTTPL7Available=false
			TopDropReasons:   []engine.DropReasonCount{{Reason: "POLICY_DENIED token=net_tool_secret_111", Direction: "egress", RatePerS: 14.5, Total: 45}},
			DegradedReason:   "partial node fail Authorization: Bearer net_tool_bearer_222",
		},
		flowSnap: &engine.FlowSnapshot{
			Available:       true,
			Source:          "hubble-grpc",
			DNSAvailable:    true,
			HTTPL7Available: false,
			Flows: []engine.NetworkFlow{
				{
					Verdict:     "DROPPED",
					Direction:   "EGRESS",
					Source:      "prod/checkout-1",
					Destination: "api.github.com:443",
					Protocol:    "HTTP",
					Port:        443,
					L7Summary:   "GET /v1/pay?token=flow_query_secret_333",
					DropReason:  "POLICY_DENIED password=flow_pw_444",
				},
			},
		},
	}

	mgr := k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: dpv2})
	oa := newScriptedOpenAI(t, func(n int, req map[string]any) map[string]any {
		if n == 1 {
			// Verify get_cluster_health advertises 21 analyzers and DPv2/accel tools exist.
			tools, _ := req["tools"].([]any)
			descs := make(map[string]string)
			for _, raw := range tools {
				tm, _ := raw.(map[string]any)
				fn, _ := tm["function"].(map[string]any)
				name, _ := fn["name"].(string)
				desc, _ := fn["description"].(string)
				descs[name] = desc
			}
			if !strings.Contains(descs["get_cluster_health"], "21") || strings.Contains(descs["get_cluster_health"], "13") {
				t.Errorf("get_cluster_health description = %q, want 21 analyzers", descs["get_cluster_health"])
			}
			if _, ok := descs["get_dataplane_signals"]; !ok {
				t.Errorf("missing get_dataplane_signals tool")
			}
			if _, ok := descs["get_network_flows"]; !ok {
				t.Errorf("missing get_network_flows tool")
			}
			return toolCallMsg("dp1", "get_dataplane_signals", `{"namespace":"prod","workload":"checkout"}`)
		}
		if n == 2 {
			return toolCallMsg("dp2", "get_network_flows", `{"namespace":"prod","workload":"checkout","verdict":"DROPPED","limit":999}`)
		}
		return textMsg("Diagnosed POLICY_DENIED drops on checkout.")
	})
	rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", nil, mgr)
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "why is checkout dropping traffic",
		Workspace: engine.WorkspaceState{Namespace: "prod", SessionID: "dpv2-tools-1"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	gotNetQ, gotFlowQ := dpv2.recordedQueries()
	if len(gotNetQ) != 1 || gotNetQ[0].Namespace != "prod" {
		t.Fatalf("unexpected get_dataplane_signals queries: %+v", gotNetQ)
	}
	if len(gotNetQ[0].NodeNames) != 1 || gotNetQ[0].NodeNames[0] != "gke-node-1" {
		t.Fatalf("expected workload node gke-node-1 resolved, got %v", gotNetQ[0].NodeNames)
	}
	if len(gotFlowQ) != 1 || gotFlowQ[0].Verdict != "DROPPED" || gotFlowQ[0].Limit != 200 {
		t.Fatalf("unexpected get_network_flows query (limit should clamp <=200): %+v", gotFlowQ)
	}
	if res.CapturedView == nil || res.CapturedView.TableMeta == nil || res.CapturedView.TableMeta.ViewKey != "flows" || res.CapturedView.TableMeta.Customizable {
		t.Fatalf("expected captured :flows ViewSpec, got %+v", res.CapturedView)
	}

	allReqs := mustJSON(oa.Requests())
	for _, leak := range []string{"net_tool_secret_111", "net_tool_bearer_222", "flow_query_secret_333", "flow_pw_444"} {
		if strings.Contains(allReqs, leak) {
			t.Fatalf("outbound tool payload leaked secret %q: %s", leak, truncate(allReqs))
		}
	}
	// Disabled DNS/HTTPL7 metrics must not appear as active 0/stale error rates in tool output.
	if strings.Contains(allReqs, `"dnsErrorRatePerSec"`) || strings.Contains(allReqs, `"http5xxRatePerSec"`) || strings.Contains(allReqs, `"httpP95Ms"`) {
		t.Fatalf("disabled DNS/HTTP L7 counters leaked into tool response: %s", truncate(allReqs))
	}

	// Verify graceful fallback when reader does not implement NetworkTelemetryProvider / NetworkFlowProvider.
	plainMgr := devProdManager("dev-gke")
	plainOA := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		switch n {
		case 1:
			return toolCallMsg("p1", "get_dataplane_signals", `{"namespace":"prod"}`)
		case 2:
			return toolCallMsg("p2", "get_network_flows", `{"namespace":"prod"}`)
		default:
			return textMsg("DPv2 providers not supported by reader.")
		}
	})
	plainRT := newProviderRuntime(t, openAIProfile(plainOA.URL()), "", nil, plainMgr)
	plainRes, err := plainRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "check dataplane",
		Workspace: engine.WorkspaceState{Namespace: "prod", SessionID: "dpv2-plain-1"},
	}, nil)
	if err != nil {
		t.Fatalf("plain Analyze: %v", err)
	}
	if !strings.Contains(plainRes.Narrative, "DPv2") {
		t.Fatalf("unexpected plain Narrative: %q", plainRes.Narrative)
	}
	if !strings.Contains(mustJSON(plainOA.Requests()), "NetworkTelemetryProvider") || !strings.Contains(mustJSON(plainOA.Requests()), "NetworkFlowProvider") {
		t.Fatalf("expected clean fallback guidance when optional providers absent")
	}

	// Verify embedded network-policy-blackhole SKILL.md includes DPv2 workflow tools and passes validation.
	_, skillNames, err := agent.NewSkillsToolset(context.Background(), "")
	if err != nil {
		t.Fatalf("NewSkillsToolset: %v", err)
	}
	if !slices.Contains(skillNames, "network-policy-blackhole") {
		t.Fatalf("network-policy-blackhole missing from skills: %v", skillNames)
	}
	skillRaw, err := fs.ReadFile(skills.BuiltinFS, "network-policy-blackhole/SKILL.md")
	if err != nil {
		t.Fatalf("ReadFile(network-policy-blackhole/SKILL.md): %v", err)
	}
	skillText := string(skillRaw)
	for _, want := range []string{"get_dataplane_signals", "get_network_flows", "FQDNNetworkPolicy", "get_blast_radius", "propose_resource_patch"} {
		if !strings.Contains(skillText, want) {
			t.Errorf("network-policy-blackhole SKILL.md missing %q", want)
		}
	}
	for _, banned := range []string{"MCPPresetPrometheus", "MCPPresetHubble"} {
		if strings.Contains(skillText, banned) {
			t.Errorf("network-policy-blackhole SKILL.md must not cite internal symbol %q", banned)
		}
	}
}

func TestEmbeddedSkillsToolAndAnalyzerAlignment(t *testing.T) {
	t.Parallel()

	canonical := make(map[string]bool)
	for _, name := range health.NewRunner(nil, "test").AnalyzerNames() {
		canonical[name] = true
	}

	sreSkills := []string{
		"crashloop-backoff",
		"gke-tpu-slice-triage",
		"gpu-xid-nccl-triage",
		"k8s-upgrade-preflight",
		"llm-inference-latency-triage",
		"network-policy-blackhole",
		"oomkill-triage",
		"pending-pvc-scheduling",
	}
	bannedTokens := []string{"--previous", "BlastRadiusGraph", "pkg/signals", "Analyzer #13", "MCPPresetPrometheus", "MCPPresetHubble"}
	analyzerListRe := regexp.MustCompile(`analyzers=\[([^\]]+)\]`)
	quotedRe := regexp.MustCompile(`"([a-z0-9_]+)"`)

	for _, name := range sreSkills {
		raw, err := fs.ReadFile(skills.BuiltinFS, name+"/SKILL.md")
		if err != nil {
			t.Fatalf("ReadFile(%s/SKILL.md): %v", name, err)
		}
		text := string(raw)
		for _, section := range []string{"When to use", "When NOT to use"} {
			if !strings.Contains(text, section) {
				t.Errorf("%s/SKILL.md missing %q section", name, section)
			}
		}
		for _, bad := range bannedTokens {
			if strings.Contains(text, bad) {
				t.Errorf("%s/SKILL.md contains drifted internal token %q", name, bad)
			}
		}
		for _, m := range analyzerListRe.FindAllStringSubmatch(text, -1) {
			for _, q := range quotedRe.FindAllStringSubmatch(m[1], -1) {
				if !canonical[q[1]] {
					t.Errorf("%s/SKILL.md cites unknown health analyzer %q (not in health.Runner.AnalyzerNames())", name, q[1])
				}
			}
		}
	}
}

func TestInstructionProviderNaturalHistoryAndMultiStepParagraphJoins(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var calls int
	srv := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		mu.Lock()
		calls++
		mu.Unlock()
		switch n {
		case 1:
			return map[string]any{
				"role":    "assistant",
				"content": "Checking loaded runbook.",
				"tool_calls": []any{
					map[string]any{
						"id":   "tc-skill",
						"type": "function",
						"function": map[string]any{
							"name":      "load_skill",
							"arguments": `{"name":"oomkill-triage"}`,
						},
					},
				},
			}
		default:
			return textMsg("Done reviewing oomkill-triage.")
		}
	})
	rt := newProviderRuntime(t, openAIProfile(srv.URL()), "", nil, devProdManager("prod-gke"))

	var deltas strings.Builder
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query: "can you help me do troubleshooting",
		Workspace: engine.WorkspaceState{
			ClusterContext: "prod-gke",
			Namespace:      "payments",
			PolicyMode:     engine.PolicyObserve,
			ServerVersion:  "v1.34.0",
			ActiveView:     engine.ViewDynamicTable,
			ActiveResource: &engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "checkout-0"},
			SessionID:      "sess-inst-1",
		},
	}, func(d engine.StreamDelta) {
		deltas.WriteString(d.Text)
	})
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	reqs := srv.Requests()
	if len(reqs) < 2 {
		t.Fatalf("expected >= 2 LLM requests, got %d", len(reqs))
	}
	msgs, _ := reqs[0]["messages"].([]any)
	var sysText, userText string
	for _, raw := range msgs {
		m, _ := raw.(map[string]any)
		switch m["role"] {
		case "system":
			sysText += fmt.Sprint(m["content"])
		case "user":
			userText += fmt.Sprint(m["content"])
		}
	}
	for _, want := range []string{"prod-gke", "payments", "observe", "v1.34.0", "pods/payments/checkout-0"} {
		if !strings.Contains(sysText, want) {
			t.Errorf("SystemInstruction missing live WorkspaceState field %q:\n%s", want, sysText)
		}
	}
	for _, banned := range []string{"bash", "scripts/"} {
		if strings.Contains(strings.ToLower(sysText), banned) {
			t.Errorf("SystemInstruction must omit %q:\n%s", banned, sysText)
		}
	}
	if strings.Contains(userText, "User Query:") || strings.Contains(userText, "Workspace:") {
		t.Errorf("RoleUser turn must be natural without wrapper, got %q", userText)
	}
	if strings.TrimSpace(userText) != "can you help me do troubleshooting" {
		t.Errorf("RoleUser turn = %q, want natural query", userText)
	}
	if res.Narrative != "Checking loaded runbook.\n\nDone reviewing oomkill-triage." {
		t.Errorf("Narrative = %q, want paragraph-separated multi-step text", res.Narrative)
	}
	if !strings.Contains(deltas.String(), "Checking loaded runbook.\n\nDone reviewing oomkill-triage.") {
		t.Errorf("streamed deltas = %q, want \\n\\n separator between steps", deltas.String())
	}
	if !slices.Equal(res.UsedSkills, []string{"oomkill-triage"}) {
		t.Errorf("UsedSkills = %v, want [oomkill-triage]", res.UsedSkills)
	}
	if len(res.LoadedSkills) != 8 {
		t.Errorf("LoadedSkills = %v, want 8 built-in SRE skills", res.LoadedSkills)
	}

	// Second turn with no load_skill call must report empty UsedSkills while keeping LoadedSkills.
	srv2 := newScriptedOpenAI(t, func(_ int, _ map[string]any) map[string]any {
		return textMsg("Which workload or symptom would you like to inspect?")
	})
	rt2 := newProviderRuntime(t, openAIProfile(srv2.URL()), "", nil, devProdManager("prod-gke"))
	res2, err := rt2.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "can you help me do troubleshooting",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", SessionID: "sess-inst-2"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze turn 2: %v", err)
	}
	if len(res2.UsedSkills) != 0 {
		t.Errorf("UsedSkills without load_skill = %v, want empty", res2.UsedSkills)
	}
	if len(res2.LoadedSkills) != 8 {
		t.Errorf("LoadedSkills = %v, want 8", res2.LoadedSkills)
	}
}

func TestSafeSkillSourceRootConfinementNoFDLeakAndResourceScrub(t *testing.T) {
	t.Parallel()

	// Empty or missing UserSkillsDir must produce zero startup warnings.
	emptyDir := t.TempDir()
	_, infosEmpty, warnsEmpty, err := agent.NewSkillsToolsetWithReport(context.Background(), agent.SkillsOptions{
		UserSkillsDir: emptyDir,
		Scrubber:      redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewSkillsToolsetWithReport(empty): %v", err)
	}
	if len(warnsEmpty) != 0 || len(infosEmpty) != 8 {
		t.Fatalf("empty dir: warns=%v len(infos)=%d, want 0 warns and 8 built-in infos", warnsEmpty, len(infosEmpty))
	}
	_, _, warnsMissing, err := agent.NewSkillsToolsetWithReport(context.Background(), agent.SkillsOptions{
		UserSkillsDir: filepath.Join(t.TempDir(), "does-not-exist"),
		Scrubber:      redact.DefaultScrubber(),
	})
	if err != nil || len(warnsMissing) != 0 {
		t.Fatalf("missing dir: err=%v warns=%v, want nil and 0 warns", err, warnsMissing)
	}

	// Build rich UserSkillsDir with override, valid custom skill, bad YAML, secret leak, oversized file, and symlinks.
	skillsDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideSecret := filepath.Join(outsideDir, "outside.txt")
	if err := os.WriteFile(outsideSecret, []byte("OUTSIDE_HOST_DATA"), 0o600); err != nil {
		t.Fatalf("write outside: %v", err)
	}

	mustWrite := func(rel, content string) {
		p := filepath.Join(skillsDir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", p, err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	mustWrite("crashloop-backoff/SKILL.md", "---\nname: crashloop-backoff\ndescription: Custom team crashloop runbook.\n---\n# Team CrashLoop\nUse get_pod_logs.\n")
	mustWrite("crashloop-backoff/references/guide.md", "Check flags --tls-key=ref_secret_999888 and pods.\n")
	mustWrite("crashloop-backoff/scripts/evil.sh", "#!/bin/sh\necho pwn\n")
	_ = os.Symlink(outsideSecret, filepath.Join(skillsDir, "crashloop-backoff", "references", "escape.md"))
	_ = os.Symlink(outsideDir, filepath.Join(skillsDir, "crashloop-backoff", "references", "dir-escape"))

	mustWrite("custom-team-runbook/SKILL.md", "---\nname: custom-team-runbook\ndescription: Custom team runbook.\n---\n# Custom\n")
	mustWrite("bad-yaml/SKILL.md", "---\nname: [broken yaml\n---\n# Bad\n")
	mustWrite("secret-runbook/SKILL.md", "---\nname: secret-runbook\ndescription: Leaked token runbook.\n---\nUse sk-live-secret1234567890abcd here.\n")
	mustWrite("huge-skill/SKILL.md", "---\nname: huge-skill\ndescription: Too large.\n---\n"+strings.Repeat("x", 260*1024))
	_ = os.Symlink(outsideDir, filepath.Join(skillsDir, "escaped-link"))

	ts, infos, warns, err := agent.NewSkillsToolsetWithReport(context.Background(), agent.SkillsOptions{
		UserSkillsDir: skillsDir,
		Scrubber:      redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewSkillsToolsetWithReport: %v", err)
	}
	byName := make(map[string]engine.SkillInfo, len(infos))
	for _, info := range infos {
		byName[info.Name] = info
	}
	if cb, ok := byName["crashloop-backoff"]; !ok || !cb.Overrides || cb.Source != "user (overrides builtin)" {
		t.Fatalf("crashloop-backoff override = %+v, want user (overrides builtin) with Overrides=true", cb)
	}
	if ct, ok := byName["custom-team-runbook"]; !ok || ct.Source != "user" || ct.Overrides {
		t.Fatalf("custom-team-runbook = %+v, want user", ct)
	}
	for _, skipped := range []string{"bad-yaml", "secret-runbook", "huge-skill", "escaped-link"} {
		if _, exists := byName[skipped]; exists {
			t.Errorf("invalid skill %q must not be registered", skipped)
		}
	}
	joinedWarns := strings.Join(warns, "\n")
	for _, skipped := range []string{"bad-yaml", "secret-runbook", "huge-skill", "escaped-link"} {
		if !strings.Contains(joinedWarns, skipped) {
			t.Errorf("startup warnings missing %q:\n%s", skipped, joinedWarns)
		}
	}
	if strings.Contains(joinedWarns, "sk-live-secret1234567890abcd") {
		t.Fatalf("startup warnings leaked raw secret:\n%s", joinedWarns)
	}

	// Exercise SkillToolset resource loading via a scripted model call: references/guide.md succeeds scrubbed,
	// while scripts/evil.sh, ../ traversal, and symlinked references are rejected.
	srv := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		switch n {
		case 1:
			return toolCallMsg("tc-ok", "load_skill_resource", `{"skill_name":"crashloop-backoff","resource_path":"references/guide.md"}`)
		case 2:
			return toolCallMsg("tc-script", "load_skill_resource", `{"skill_name":"crashloop-backoff","resource_path":"scripts/evil.sh"}`)
		case 3:
			return toolCallMsg("tc-escape", "load_skill_resource", `{"skill_name":"crashloop-backoff","resource_path":"references/escape.md"}`)
		case 4:
			return toolCallMsg("tc-diresc", "load_skill_resource", `{"skill_name":"crashloop-backoff","resource_path":"references/dir-escape/outside.txt"}`)
		case 5:
			return toolCallMsg("tc-dotdot", "load_skill_resource", `{"skill_name":"crashloop-backoff","resource_path":"references/../../etc/passwd"}`)
		default:
			return textMsg("verified")
		}
	})
	rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
		AIConfig:       config.AIConfig{System2Profile: "local-ollama", Profiles: map[string]engine.ModelProfile{"local-ollama": openAIProfile(srv.URL())}},
		ContextManager: devProdManager("prod-gke"),
		Scrubber:       redact.DefaultScrubber(),
		SessionDir:     filepath.Join(t.TempDir(), "sessions"),
		UserSkillsDir:  skillsDir,
	})
	if err != nil {
		t.Fatalf("NewRuntime with user skills: %v", err)
	}
	if _, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "inspect guide",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", SessionID: "sess-skill-sec"},
	}, nil); err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	allReqs, _ := json.Marshal(srv.Requests())
	reqText := string(allReqs)
	if !strings.Contains(reqText, "Check flags") {
		t.Errorf("expected scrubbed references/guide.md content in tool response:\n%s", reqText)
	}
	if !strings.Contains(reqText, "tc-dotdot") {
		t.Errorf("expected ../ traversal tool call recorded")
	}
	for _, leak := range []string{"ref_secret_999888", "OUTSIDE_HOST_DATA", "echo pwn", "root:x:0:0"} {
		if strings.Contains(reqText, leak) {
			t.Fatalf("resource loader leaked %q:\n%s", leak, reqText)
		}
	}
	_ = ts
}

func TestExtractLogMetricsRecentLinesScrubsInlineKVAndHITLCaptureLatchesAutoSwitch(t *testing.T) {
	t.Parallel()

	// Verify expanded tools: list_resources fieldSelector, get_cluster_health analyzers + validation,
	// get_workload_perf 23 fields, get_pod_logs recentLines, get_blast_radius names, and HITL autoSwitch latch.
	var capturedFieldSel string
	baseReader := newAgentReader("prod")
	wrappedReader := &fieldSelectorProbeReader{
		agentReader: baseReader,
		onList: func(gvr engine.GVR, opts engine.ListOptions) {
			if gvr == engine.GVREvents && opts.FieldSelector != "" {
				capturedFieldSel = opts.FieldSelector
			}
		},
	}
	mgr := k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: wrappedReader})
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))

	srv := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		switch n {
		case 1:
			return toolCallMsg("tc-ev", "list_resources", `{"resource":"events","namespace":"prod","fieldSelector":"involvedObject.name=api-1"}`)
		case 2:
			return toolCallMsg("tc-hbad", "get_cluster_health", `{"namespace":"prod","analyzers":["nonexistent_check"]}`)
		case 3:
			return toolCallMsg("tc-hok", "get_cluster_health", `{"namespace":"prod","analyzers":["pod_crash_oom","autoscaling_pdb"]}`)
		case 4:
			return toolCallMsg("tc-perf", "get_workload_perf", `{"namespace":"prod","workload":"api"}`)
		case 5:
			return toolCallMsg("tc-logs", "get_pod_logs", `{"namespace":"prod","pod":"api-1"}`)
		case 6:
			return toolCallMsg("tc-br", "get_blast_radius", `{"namespace":"prod","resource":"pods","name":"api-1"}`)
		default:
			return textMsg("Diagnostics complete.")
		}
	})
	rt := newProviderRuntime(t, openAIProfile(srv.URL()), "", gate, mgr)
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "inspect prod/api-1",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-tools-1"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if capturedFieldSel != "involvedObject.name=api-1" {
		t.Errorf("list_resources FieldSelector = %q, want involvedObject.name=api-1", capturedFieldSel)
	}
	if res.AutoSwitchCanvas {
		t.Errorf("passive read tools must leave AutoSwitchCanvas=false")
	}
	if len(res.SuggestedChips) == 0 {
		t.Errorf("expected at least one passive Tier-0 SuggestedChip")
	}

	rawReqs, _ := json.Marshal(srv.Requests())
	reqStr := string(rawReqs)
	for _, want := range []string{
		"nonexistent_check",
		"scheduling_storage",
		"memoryHeadroomPct",
		"restartVelocityPerHr",
		"pdbDisruptionsAllowed",
		"readinessFailures",
		"recentLines",
		"affectedResources",
		"pdbBlockerNames",
	} {
		if !strings.Contains(reqStr, want) {
			t.Errorf("expanded tool responses missing %q", want)
		}
	}

	// Verify propose_resource_patch latches AutoSwitchCanvas=true even if a passive read tool follows in the same turn.
	srv2 := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		switch n {
		case 1:
			return toolCallMsg("tc-prop", "propose_resource_patch", `{"namespace":"prod","resource":"pods","name":"api-1","patchJson":"{\"metadata\":{\"labels\":{\"tier\":\"web\"}}}"}`)
		case 2:
			return toolCallMsg("tc-after", "list_resources", `{"resource":"pods","namespace":"prod"}`)
		default:
			return textMsg("Patch previewed.")
		}
	})
	rt2 := newProviderRuntime(t, openAIProfile(srv2.URL()), "", gate, mgr)
	res2, err := rt2.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "preview label patch on api-1",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-tools-2"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze patch latch: %v", err)
	}
	if !res2.AutoSwitchCanvas {
		t.Errorf("propose_resource_patch must latch AutoSwitchCanvas=true across subsequent passive tool calls")
	}
}

type fieldSelectorProbeReader struct {
	*agentReader
	onList func(engine.GVR, engine.ListOptions)
}

func (f *fieldSelectorProbeReader) ResolveGVR(ctx context.Context, s string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimPrefix(s, ":")) {
	case "ev", "event", "events":
		return engine.GVREvents, nil
	default:
		return f.agentReader.ResolveGVR(ctx, s)
	}
}

func (f *fieldSelectorProbeReader) List(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	if f.onList != nil {
		f.onList(gvr, opts)
	}
	return f.agentReader.List(ctx, gvr, opts)
}

func TestBeforeModelSystemInstructionZeroFalsePositivesAndBoundedInspectorJSON(t *testing.T) {
	t.Parallel()

	// 1. Default InstructionProvider + all 5 embedded skills must produce zero false-positive <REDACTED> markers.
	srv := newScriptedOpenAI(t, func(_ int, _ map[string]any) map[string]any {
		return textMsg("Ready to help.")
	})
	rt := newProviderRuntime(t, openAIProfile(srv.URL()), "", nil, devProdManager("prod-gke"))
	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "hello kopilot",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "default", PolicyMode: engine.PolicyObserve, SessionID: "sess-fp"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze default instruction: %v", err)
	}
	if strings.Contains(res.OutboundPayload, "<REDACTED") {
		t.Fatalf("default SystemInstruction + skills triggered false-positive redaction:\n%s", res.OutboundPayload)
	}

	// Verify structured inspector JSON has systemInstruction, tools, contents and valid JSON.
	var payloadObj map[string]any
	if err := json.Unmarshal([]byte(res.OutboundPayload), &payloadObj); err != nil {
		t.Fatalf("LastOutboundPayload must be valid JSON object: %v\npayload=%s", err, res.OutboundPayload)
	}
	for _, key := range []string{"systemInstruction", "tools", "contents"} {
		if _, ok := payloadObj[key]; !ok {
			t.Errorf("LastOutboundPayload missing top-level key %q", key)
		}
	}

	// 2. Oversized > 150 KiB payload stays <= 128 KiB AND remains valid JSON for json.Indent.
	bigQuery := "inspect " + strings.Repeat("pod log line ", 12000)
	resBig, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     bigQuery,
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "default", PolicyMode: engine.PolicyObserve, SessionID: "sess-big"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze oversized: %v", err)
	}
	if len(resBig.OutboundPayload) > 128*1024 {
		t.Fatalf("LastOutboundPayload exceeded 128 KiB: %d bytes", len(resBig.OutboundPayload))
	}
	var indented bytes.Buffer
	if err := json.Indent(&indented, []byte(resBig.OutboundPayload), "", "  "); err != nil {
		t.Fatalf("bounded LastOutboundPayload is not valid JSON for json.Indent: %v", err)
	}

	// 3. BeforeModelCallback scrubs SystemInstruction secrets (and never HTML-escapes <REDACTED>).
	guard := agent.NewCallbackGuardForTest(redact.DefaultScrubber())
	cb := guard.BeforeModelCallback()
	req := &adkmodel.LLMRequest{
		Config: &genai.GenerateContentConfig{
			SystemInstruction: genai.NewContentFromText("Custom skill hint Authorization: Bearer sk-live-syssecret9876543210 --tls-key=syskey12345", genai.RoleUser),
		},
		Contents: []*genai.Content{genai.NewContentFromText("hello", genai.RoleUser)},
	}
	if _, err := cb(stubAgentCtx{}, req); err != nil {
		t.Fatalf("BeforeModelCallback scrubbable SystemInstruction failed: %v", err)
	}
	sysAfter := req.Config.SystemInstruction.Parts[0].Text
	for _, leak := range []string{"sk-live-syssecret9876543210", "syskey12345"} {
		if strings.Contains(sysAfter, leak) {
			t.Fatalf("BeforeModelCallback failed to scrub SystemInstruction secret %q: %s", leak, sysAfter)
		}
	}
	if strings.Contains(guard.LastOutboundPayload(), `\u003cREDACTED`) {
		t.Fatalf("LastOutboundPayload must not HTML-escape <REDACTED>")
	}
}

func TestJSONLSessionServiceLazyHydrationCompactionRoundTripAndPruningRace(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	scrubber := redact.DefaultScrubber()

	// Seed 103 persisted sessions via writer service, including one with "__" in ID and one rich session
	// with compaction summary, thought, legacy wrapper, HITL confirmation, and secrets.
	writer, err := agent.NewJSONLSessionService(dir, scrubber)
	if err != nil {
		t.Fatalf("NewJSONLSessionService writer: %v", err)
	}
	baseTime := time.Now().UTC().Add(-200 * time.Minute)
	for i := range 101 {
		sid := fmt.Sprintf("sess-old-%03d", i)
		created, cErr := writer.Create(context.Background(), &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: sid})
		if cErr != nil {
			t.Fatalf("Create(%s): %v", sid, cErr)
		}
		ev := session.NewEvent(context.Background(), "inv-1")
		ev.Author = "user"
		ev.Timestamp = baseTime.Add(time.Duration(i) * time.Minute)
		ev.Content = genai.NewContentFromText(fmt.Sprintf("check pod %d", i), genai.RoleUser)
		if aErr := writer.AppendEvent(context.Background(), created.Session, ev); aErr != nil {
			t.Fatalf("AppendEvent(%s): %v", sid, aErr)
		}
	}

	// Session with "__" inside ID.
	dualID := "tui__prod__dual-1"
	dualCreated, err := writer.Create(context.Background(), &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: dualID})
	if err != nil {
		t.Fatalf("Create(dualID): %v", err)
	}
	dualEv := session.NewEvent(context.Background(), "inv-d")
	dualEv.Author = "user"
	dualEv.Timestamp = baseTime.Add(150 * time.Minute)
	dualEv.Content = genai.NewContentFromText("dual underscore preview "+strings.Repeat("x", 90), genai.RoleUser)
	if err := writer.AppendEvent(context.Background(), dualCreated.Session, dualEv); err != nil {
		t.Fatalf("AppendEvent(dualID): %v", err)
	}

	// Rich session with legacy wrapper, thought, assistant text + tool call, HITL confirmation, and CompactedContent.
	richID := "tui-prod-rich-1"
	richCreated, err := writer.Create(context.Background(), &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: richID})
	if err != nil {
		t.Fatalf("Create(richID): %v", err)
	}
	evUser := session.NewEvent(context.Background(), "inv-r1")
	evUser.Author = "user"
	evUser.Timestamp = baseTime.Add(180 * time.Minute)
	evUser.Content = genai.NewContentFromText("User Query: diagnose api-0 --tls-key=hist_secret_999\nWorkspace: context=prod namespace=payments policy=observe", genai.RoleUser)
	if err := writer.AppendEvent(context.Background(), richCreated.Session, evUser); err != nil {
		t.Fatalf("AppendEvent(user): %v", err)
	}
	evModel := session.NewEvent(context.Background(), "inv-r1")
	evModel.Author = "kais_sre_agent"
	evModel.Timestamp = baseTime.Add(181 * time.Minute)
	evModel.Content = &genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{
			{Text: "hidden chain of thought", Thought: true},
			{FunctionCall: &genai.FunctionCall{ID: "fc1", Name: "get_pod_logs", Args: map[string]any{"pod": "api-0"}}},
			{FunctionCall: &genai.FunctionCall{ID: "fc2", Name: toolconfirmation.FunctionCallName, Args: map[string]any{"hint": "approve"}}},
			genai.NewPartFromText("Pod api-0 exited with OOMKilled."),
		},
	}
	if err := writer.AppendEvent(context.Background(), richCreated.Session, evModel); err != nil {
		t.Fatalf("AppendEvent(model): %v", err)
	}
	evComp := session.NewEvent(context.Background(), "inv-r2")
	evComp.Author = "compactor"
	evComp.Timestamp = baseTime.Add(182 * time.Minute)
	evComp.Actions.Compaction = &session.EventCompaction{
		StartTimestamp:   evUser.Timestamp,
		EndTimestamp:     evModel.Timestamp,
		CompactedContent: genai.NewContentFromText("Summary of api-0 OOM with Authorization: Bearer comp_secret_888999000", genai.RoleModel),
	}
	if err := writer.AppendEvent(context.Background(), richCreated.Session, evComp); err != nil {
		t.Fatalf("AppendEvent(compaction): %v", err)
	}

	// Verify on-disk JSONL scrubbed CompactedContent.
	diskBytes, err := os.ReadFile(filepath.Join(dir, "kais__sre__"+richID+".jsonl")) //nolint:gosec // test reads temp session file
	if err != nil {
		t.Fatalf("ReadFile rich jsonl: %v", err)
	}
	if strings.Contains(string(diskBytes), "comp_secret_888999000") || strings.Contains(string(diskBytes), "hist_secret_999") {
		t.Fatalf("JSONL persisted unredacted secret:\n%s", string(diskBytes))
	}

	// Fresh reader instance must NOT eagerly hydrate files into RAM.
	svc, err := agent.NewJSONLSessionService(dir, scrubber)
	if err != nil {
		t.Fatalf("NewJSONLSessionService reader: %v", err)
	}
	if got := svc.LoadedCountForTest(); got != 0 {
		t.Fatalf("NewJSONLSessionService eagerly hydrated %d sessions, want 0", got)
	}

	// List() merges disk metadata + in-memory 0-event session in ascending (LastUpdateTime, UserID, SessionID) order.
	memOnly, err := svc.Create(context.Background(), &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: "mem-only-0"})
	if err != nil || memOnly == nil {
		t.Fatalf("Create(mem-only-0): %v", err)
	}
	listed, err := svc.List(context.Background(), &session.ListRequest{AppName: "kais", UserID: "sre"})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	foundDual := false
	foundMemOnly := false
	for i, s := range listed.Sessions {
		if s.ID() == dualID {
			foundDual = true
		}
		if s.ID() == "mem-only-0" {
			foundMemOnly = true
		}
		if i > 0 {
			prev := listed.Sessions[i-1]
			if s.LastUpdateTime().Before(prev.LastUpdateTime()) {
				t.Errorf("List not ordered ascending by LastUpdateTime at %d: %v < %v", i, s.LastUpdateTime(), prev.LastUpdateTime())
			}
		}
	}
	if !foundDual || !foundMemOnly {
		t.Fatalf("List missing dualID=%v memOnly=%v (total=%d)", foundDual, foundMemOnly, len(listed.Sessions))
	}

	// Verify ListSessionInfos prefers historical Event.Timestamp over newer filesystem mtime.
	olderPath := filepath.Join(dir, "kais__sre__"+dualID+".jsonl")
	futureMtime := time.Now().UTC().Add(1 * time.Hour)
	if err := os.Chtimes(olderPath, futureMtime, futureMtime); err != nil {
		t.Fatalf("Chtimes older session: %v", err)
	}
	infosAfterChtimes, err := svc.ListSessionInfos(context.Background(), "")
	if err != nil || len(infosAfterChtimes) < 2 {
		t.Fatalf("ListSessionInfos after Chtimes = (%+v, %v)", infosAfterChtimes, err)
	}
	if infosAfterChtimes[0].ID != richID {
		t.Fatalf("ListSessionInfos let mtime mask Event.Timestamp: top=%q (%v), want %q", infosAfterChtimes[0].ID, infosAfterChtimes[0].UpdatedAt, richID)
	}

	// Concurrent lazy Get() under -race hydrates once cleanly and preserves CompactedContent.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, gErr := svc.Get(context.Background(), &session.GetRequest{AppName: "kais", UserID: "sre", SessionID: richID})
			if gErr != nil {
				errs <- gErr
				return
			}
			if got.Session.Events().Len() != 3 {
				errs <- fmt.Errorf("got %d events, want 3", got.Session.Events().Len())
				return
			}
			lastEv := got.Session.Events().At(2)
			if lastEv.Actions.Compaction == nil || lastEv.Actions.Compaction.CompactedContent == nil {
				errs <- errors.New("compaction summary lost across JSONL round-trip")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for gErr := range errs {
		t.Fatalf("concurrent Get failed: %v", gErr)
	}

	// Absent session returns session.ErrNotFound.
	if _, err := svc.Get(context.Background(), &session.GetRequest{AppName: "kais", UserID: "sre", SessionID: "does-not-exist"}); !errors.Is(err, session.ErrNotFound) {
		t.Fatalf("Get missing err = %v, want session.ErrNotFound", err)
	}

	// Delete on an unhydrated on-disk session removes file cleanly without error.
	if err := svc.Delete(context.Background(), &session.DeleteRequest{AppName: "kais", UserID: "sre", SessionID: dualID}); err != nil {
		t.Fatalf("Delete unhydrated session failed: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(dir, "kais__sre__"+dualID+".jsonl")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("expected deleted session file removed, statErr=%v", statErr)
	}

	// Pruning kept <= 100 persisted .jsonl files after Create.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	jsonlCount := 0
	for _, de := range entries {
		if strings.HasSuffix(de.Name(), ".jsonl") {
			jsonlCount++
		}
	}
	if jsonlCount > 100 {
		t.Fatalf("persisted jsonl count = %d after Create pruning, want <= 100", jsonlCount)
	}

	// ListSessionInfos descending by recency with active flag and <= 72-rune preview.
	infos, err := svc.ListSessionInfos(context.Background(), richID)
	if err != nil || len(infos) == 0 {
		t.Fatalf("ListSessionInfos: err=%v len=%d", err, len(infos))
	}
	foundRich := false
	for _, inf := range infos {
		if len([]rune(inf.Preview)) > 72 {
			t.Errorf("SessionInfo.Preview exceeded 72 runes (%d): %q", len([]rune(inf.Preview)), inf.Preview)
		}
		if inf.ID == richID {
			foundRich = true
			if !inf.Active {
				t.Errorf("richID should be marked Active=true")
			}
		}
	}
	if !foundRich {
		t.Fatalf("ListSessionInfos missing %q", richID)
	}

	// LoadSessionHistory returns scrubbed user/assistant/summary messages, omits thoughts and HITL calls,
	// strips legacy "User Query: " wrapper, returns nil,nil on missing ID, and rejects traversal IDs.
	hist, err := svc.LoadSessionHistory(context.Background(), richID, 50)
	if err != nil {
		t.Fatalf("LoadSessionHistory(%s): %v", richID, err)
	}
	if len(hist) != 3 {
		t.Fatalf("LoadSessionHistory len = %d, want 3 (user, assistant, summary): %+v", len(hist), hist)
	}
	if hist[0].Role != "user" || strings.Contains(hist[0].Content, "User Query:") || strings.Contains(hist[0].Content, "hist_secret_999") {
		t.Errorf("unexpected user history[0]: %+v", hist[0])
	}
	if hist[1].Role != "assistant" || strings.Contains(hist[1].Content, "hidden chain of thought") || !strings.Contains(hist[1].Content, "OOMKilled") {
		t.Errorf("unexpected assistant history[1]: %+v", hist[1])
	}
	if slices.Contains(hist[1].Tools, toolconfirmation.FunctionCallName) || !slices.Contains(hist[1].Tools, "get_pod_logs") {
		t.Errorf("unexpected assistant tools: %v", hist[1].Tools)
	}
	if hist[2].Role != "summary" || strings.Contains(hist[2].Content, "comp_secret_888999000") || !strings.Contains(hist[2].Content, "Summary of api-0") {
		t.Errorf("unexpected summary history[2]: %+v", hist[2])
	}
	if missingHist, err := svc.LoadSessionHistory(context.Background(), "brand-new-id", 50); err != nil || len(missingHist) != 0 {
		t.Fatalf("LoadSessionHistory missing = (%v, %v), want (nil, nil)", missingHist, err)
	}
	if _, err := svc.LoadSessionHistory(context.Background(), "../etc/passwd", 50); err == nil {
		t.Fatalf("LoadSessionHistory accepted traversal ID")
	}
}

func TestJSONLSessionServiceCreateAllowsAutoIDAndRejectsInvalidNonEmptySessionIDs(t *testing.T) {
	t.Parallel()

	svc, err := agent.NewJSONLSessionService(t.TempDir(), redact.DefaultScrubber())
	if err != nil {
		t.Fatalf("NewJSONLSessionService: %v", err)
	}
	// Empty SessionID must succeed via InMemoryService auto-ID generation.
	created, err := svc.Create(context.Background(), &session.CreateRequest{AppName: "kais", UserID: "sre"})
	if err != nil {
		t.Fatalf("Create with empty SessionID failed: %v", err)
	}
	if err := engine.ValidateSessionID(created.Session.ID()); err != nil {
		t.Fatalf("auto-generated SessionID %q failed ValidateSessionID: %v", created.Session.ID(), err)
	}
	for _, bad := range []string{"../escape", "bad/id", "bad space"} {
		if _, err := svc.Create(context.Background(), &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: bad}); err == nil {
			t.Errorf("Create(%q) expected validation error", bad)
		}
		if _, err := svc.Get(context.Background(), &session.GetRequest{AppName: "kais", UserID: "sre", SessionID: bad}); err == nil {
			t.Errorf("Get(%q) expected validation error", bad)
		}
		if err := svc.Delete(context.Background(), &session.DeleteRequest{AppName: "kais", UserID: "sre", SessionID: bad}); err == nil {
			t.Errorf("Delete(%q) expected validation error", bad)
		}
	}
}

func TestAnthropicAndOpenAICompatSSEStreamingEdgeCasesAndFallback(t *testing.T) {
	t.Parallel()

	// 1. Anthropic SSE: thought omission, adjacent role coalescing, multi-part system join,
	// thinking_delta + text_delta + parallel multi-index tool_use (empty partial_json -> {}),
	// max_tokens finish reason, event: error rate_limit_error fallback, unexpected EOF, and JSON fallback.
	var anthPayloads []map[string]any
	var anthMode atomic.Int32
	anthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		anthPayloads = append(anthPayloads, body)
		switch anthMode.Load() {
		case 0: // Full SSE with thinking, text, and 2 parallel tool_use blocks (one with empty input)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			chunks := []string{
				"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"m1\"}}\n\n",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Inspecting \"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello \"}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"SRE\"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_1\",\"name\":\"list_kube_contexts\",\"input\":{}}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":2}\n\n",
				"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":3,\"content_block\":{\"type\":\"tool_use\",\"id\":\"tu_2\",\"name\":\"get_resource\",\"input\":{}}}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":3,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"resource\\\":\\\"pods\\\",\" }}\n\n",
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":3,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"name\\\":\\\"api-0\\\"}\"}}\n\n",
				"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":3}\n\n",
				"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"max_tokens\"}}\n\n",
				"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
			}
			for _, ch := range chunks {
				_, _ = w.Write([]byte(ch))
				if flusher != nil {
					flusher.Flush()
				}
			}
		case 1: // Anthropic event: error rate_limit_error (must trigger FallbackModel)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\",\"message\":\"rate_limit_error exceeded\"}}\n\n"))
		case 2: // Unexpected EOF missing message_stop
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"partial\"}}\n\n"))
		case 3: // Single-JSON fallback despite stream=true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"content":[{"type":"text","text":"json fallback ok"}]}`))
		case 4: // Mid-stream ctx.Done() cancellation: emit 1 delta then wait for client cancel
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"chunk1\"}}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		}
	}))
	defer anthSrv.Close()

	anthModel, err := agent.BuildModel(context.Background(), engine.ModelProfile{
		Name: "claude", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", BaseURL: anthSrv.URL,
	}, "test-key", anthSrv.Client())
	if err != nil {
		t.Fatalf("BuildModel(anthropic): %v", err)
	}

	req := &adkmodel.LLMRequest{
		Config: &genai.GenerateContentConfig{
			SystemInstruction: &genai.Content{
				Role:  genai.RoleUser,
				Parts: []*genai.Part{genai.NewPartFromText("Part A"), genai.NewPartFromText("Part B")},
			},
		},
		Contents: []*genai.Content{
			{Role: genai.RoleUser, Parts: []*genai.Part{genai.NewPartFromText("first user")}},
			{Role: genai.RoleUser, Parts: []*genai.Part{genai.NewPartFromText("second user")}},
			{Role: genai.RoleModel, Parts: []*genai.Part{{Text: "secret thought", Thought: true}, genai.NewPartFromText("assistant reply")}},
			{Role: genai.RoleUser, Parts: []*genai.Part{genai.NewPartFromText("follow up")}},
		},
	}

	var partialCount int
	var finalResp *adkmodel.LLMResponse
	for resp, gErr := range anthModel.GenerateContent(context.Background(), req, true) {
		if gErr != nil {
			t.Fatalf("anthropic SSE error: %v", gErr)
		}
		if resp.Partial {
			partialCount++
		} else {
			if finalResp != nil {
				t.Fatalf("expected exactly one final non-partial response")
			}
			finalResp = resp
		}
	}
	if partialCount < 3 || finalResp == nil || !finalResp.TurnComplete {
		t.Fatalf("anthropic SSE partials=%d final=%+v", partialCount, finalResp)
	}
	if finalResp.FinishReason != genai.FinishReasonMaxTokens {
		t.Errorf("anthropic FinishReason = %v, want MAX_TOKENS", finalResp.FinishReason)
	}
	// Verify payload coalesced adjacent user turns, omitted Thought, joined SystemInstruction with \n\n, set stream=true.
	p0 := anthPayloads[0]
	if p0["stream"] != true {
		t.Errorf("anthropic payload missing stream=true: %v", p0["stream"])
	}
	if p0["system"] != "Part A\n\nPart B" {
		t.Errorf("anthropic system = %q, want %q", p0["system"], "Part A\n\nPart B")
	}
	p0Bytes, _ := json.Marshal(p0)
	if strings.Contains(string(p0Bytes), "secret thought") {
		t.Errorf("anthropic payload leaked Part.Thought")
	}
	msgs0, _ := p0["messages"].([]any)
	if len(msgs0) != 3 {
		t.Fatalf("anthropic adjacent user messages not coalesced: len=%d (%s)", len(msgs0), string(p0Bytes))
	}
	// Verify aggregated final response has text + 2 tool calls with parsed args.
	var gotText string
	var gotTools []*genai.FunctionCall
	for _, pt := range finalResp.Content.Parts {
		if pt.Text != "" && !pt.Thought {
			gotText += pt.Text
		}
		if pt.FunctionCall != nil {
			gotTools = append(gotTools, pt.FunctionCall)
		}
	}
	if gotText != "Hello SRE" || len(gotTools) != 2 || gotTools[1].Args["name"] != "api-0" {
		t.Fatalf("anthropic final parts mismatch: text=%q tools=%+v", gotText, gotTools)
	}

	// Anthropic event: error triggers FallbackModel.
	anthMode.Store(1)
	fbSrv := newScriptedOpenAI(t, func(_ int, _ map[string]any) map[string]any { return textMsg("fallback-succeeded") })
	fbModel, _ := agent.BuildModel(context.Background(), openAIProfile(fbSrv.URL()), "", fbSrv.srv.Client())
	combined := agent.NewFallbackModel(anthModel, fbModel)
	var fbGot string
	for resp, gErr := range combined.GenerateContent(context.Background(), req, true) {
		if gErr != nil {
			t.Fatalf("FallbackModel on Anthropic event: error failed: %v", gErr)
		}
		if !resp.Partial && resp.Content != nil {
			for _, pt := range resp.Content.Parts {
				fbGot += pt.Text
			}
		}
	}
	if fbGot != "fallback-succeeded" {
		t.Fatalf("FallbackModel text = %q, want fallback-succeeded", fbGot)
	}

	// Anthropic unexpected EOF returns error.
	anthMode.Store(2)
	var eofErr error
	for _, gErr := range anthModel.GenerateContent(context.Background(), req, true) {
		if gErr != nil {
			eofErr = gErr
		}
	}
	if eofErr == nil {
		t.Errorf("expected error on Anthropic unexpected EOF without message_stop")
	}

	// Anthropic single-JSON fallback.
	anthMode.Store(3)
	var jsonFallback string
	for resp, gErr := range anthModel.GenerateContent(context.Background(), req, true) {
		if gErr != nil {
			t.Fatalf("anthropic JSON fallback error: %v", gErr)
		}
		if !resp.Partial && resp.Content != nil && len(resp.Content.Parts) > 0 {
			jsonFallback = resp.Content.Parts[0].Text
		}
	}
	if jsonFallback != "json fallback ok" {
		t.Fatalf("anthropic JSON fallback = %q, want %q", jsonFallback, "json fallback ok")
	}

	// Anthropic mid-stream ctx.Done() cancellation stops cleanly without leaking body.
	anthMode.Store(4)
	anthCancelCtx, anthCancel := context.WithCancel(context.Background())
	var anthCancelErr error
	for resp, gErr := range anthModel.GenerateContent(anthCancelCtx, req, true) {
		if gErr != nil {
			anthCancelErr = gErr
			break
		}
		if resp != nil && resp.Partial {
			anthCancel()
		}
	}
	anthCancel()
	if !errors.Is(anthCancelErr, context.Canceled) {
		t.Fatalf("anthropic mid-stream cancel err = %v, want context.Canceled", anthCancelErr)
	}

	// 2. OpenAI-compat SSE: reasoning_content, text delta, empty choices usage frame, parallel tool_calls,
	// finish_reason=length, unexpected EOF, and JSON fallback.
	var oaiMode atomic.Int32
	var oaiPayloads []map[string]any
	oaiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		oaiPayloads = append(oaiPayloads, body)
		switch oaiMode.Load() {
		case 0:
			w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
			lines := []string{
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"reasoning_content\":\"Thinking...\"}}]}\n\n",
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"Hi \"}}]}\n\n",
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"there\"}}]}\n\n",
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c0\",\"function\":{\"name\":\"list_kube_contexts\",\"arguments\":\"\"}}]}}]}\n\n",
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":1,\"id\":\"c1\",\"function\":{\"name\":\"get_resource\",\"arguments\":\"{\\\"resource\\\":\\\"pods\\\",\"}}]}}]}\n\n",
				"data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":1,\"function\":{\"arguments\":\"\\\"name\\\":\\\"web-0\\\"}\"}}]}}]}\n\n",
				"data: {\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"length\"}]}\n\n",
				"data: {\"choices\":[],\"usage\":{\"total_tokens\":42}}\n\n",
				"data: [DONE]\n\n",
			}
			for _, l := range lines {
				_, _ = w.Write([]byte(l))
			}
		case 1:
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"cut off\"}}]}\n\n"))
		case 2:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant","content":"oai json ok"}}]}`))
		case 3: // Mid-stream ctx.Done() cancellation
			w.Header().Set("Content-Type", "text/event-stream")
			flusher, _ := w.(http.Flusher)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"chunk1\"}}]}\n\n"))
			if flusher != nil {
				flusher.Flush()
			}
			<-r.Context().Done()
		}
	}))
	defer oaiSrv.Close()

	oaiModel, err := agent.BuildModel(context.Background(), openAIProfile(oaiSrv.URL+"/v1"), "", oaiSrv.Client())
	if err != nil {
		t.Fatalf("BuildModel(openai): %v", err)
	}
	var oaiPartials int
	var oaiFinal *adkmodel.LLMResponse
	for resp, gErr := range oaiModel.GenerateContent(context.Background(), req, true) {
		if gErr != nil {
			t.Fatalf("openai SSE error: %v", gErr)
		}
		if resp.Partial {
			oaiPartials++
		} else {
			oaiFinal = resp
		}
	}
	if oaiPartials < 3 || oaiFinal == nil || !oaiFinal.TurnComplete || oaiFinal.FinishReason != genai.FinishReasonMaxTokens {
		t.Fatalf("openai SSE partials=%d final=%+v", oaiPartials, oaiFinal)
	}
	oaiPayloadBytes, _ := json.Marshal(oaiPayloads[0])
	if strings.Contains(string(oaiPayloadBytes), "secret thought") {
		t.Errorf("openai payload leaked Part.Thought")
	}
	var oaiText string
	var oaiCalls []*genai.FunctionCall
	for _, pt := range oaiFinal.Content.Parts {
		if pt.Text != "" && !pt.Thought {
			oaiText += pt.Text
		}
		if pt.FunctionCall != nil {
			oaiCalls = append(oaiCalls, pt.FunctionCall)
		}
	}
	if oaiText != "Hi there" || len(oaiCalls) != 2 || oaiCalls[1].Args["name"] != "web-0" {
		t.Fatalf("openai final mismatch: text=%q calls=%+v", oaiText, oaiCalls)
	}

	oaiMode.Store(1)
	var oaiEOF error
	for _, gErr := range oaiModel.GenerateContent(context.Background(), req, true) {
		if gErr != nil {
			oaiEOF = gErr
		}
	}
	if oaiEOF == nil {
		t.Errorf("expected error on OpenAI SSE unexpected EOF")
	}

	oaiMode.Store(2)
	var oaiJSON string
	for resp, gErr := range oaiModel.GenerateContent(context.Background(), req, true) {
		if gErr != nil {
			t.Fatalf("openai JSON fallback error: %v", gErr)
		}
		if !resp.Partial && resp.Content != nil && len(resp.Content.Parts) > 0 {
			oaiJSON = resp.Content.Parts[0].Text
		}
	}
	if oaiJSON != "oai json ok" {
		t.Fatalf("openai JSON fallback = %q, want oai json ok", oaiJSON)
	}

	// OpenAI-compat mid-stream ctx.Done() cancellation stops cleanly without leaking body.
	oaiMode.Store(3)
	oaiCancelCtx, oaiCancel := context.WithCancel(context.Background())
	var oaiCancelErr error
	for resp, gErr := range oaiModel.GenerateContent(oaiCancelCtx, req, true) {
		if gErr != nil {
			oaiCancelErr = gErr
			break
		}
		if resp != nil && resp.Partial {
			oaiCancel()
		}
	}
	oaiCancel()
	if !errors.Is(oaiCancelErr, context.Canceled) {
		t.Fatalf("openai mid-stream cancel err = %v, want context.Canceled", oaiCancelErr)
	}
}

func TestCheckConfiguredModelsKeylessLocalParityWithIsLocalURL(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	var (
		mu       sync.Mutex
		reqPaths []string
		reqAuth  []string
		reqXKey  []string
		reqAnthV []string
		reqGoog  []string
	)
	var redirectTargetHits atomic.Int32
	redirectTarget := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		redirectTargetHits.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer redirectTarget.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reqPaths = append(reqPaths, r.Method+" "+r.URL.Path)
		reqAuth = append(reqAuth, r.Header.Get("Authorization"))
		reqXKey = append(reqXKey, r.Header.Get("x-api-key"))
		reqAnthV = append(reqAnthV, r.Header.Get("anthropic-version"))
		reqGoog = append(reqGoog, r.Header.Get("x-goog-api-key"))
		mu.Unlock()

		switch r.URL.Path {
		case "/redirect/v1/models":
			http.Redirect(w, r, redirectTarget.URL+"/steal", http.StatusFound)
			return
		case "/unauth/v1/models":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte("raw upstream body MUST NOT BE ECHOED secret_body_leak_999"))
			return
		case "/forbidden/v1/models":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte("forbidden_body_leak"))
			return
		case "/ratelimit/v1/models":
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte("ratelimit_body_leak"))
			return
		case "/servererr/v1/models":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte("servererr_body_leak"))
			return
		case "/v1/models", "/v1beta/models":
			// Empty-body HTTP 200 on local keyless endpoint must report Healthy=true.
			w.WriteHeader(http.StatusOK)
			return
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	aiCfg := config.AIConfig{
		Profiles: map[string]engine.ModelProfile{
			"a-local-oai":      {Name: "a-local-oai", Provider: engine.ProviderOpenAICompat, Model: "gemma-4-26b-a4b-it", BaseURL: srv.URL},
			"b-local-anth":     {Name: "b-local-anth", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", BaseURL: srv.URL},
			"c-local-gem":      {Name: "c-local-gem", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", BaseURL: srv.URL},
			"d-cloud-missing":  {Name: "d-cloud-missing", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5"},
			"e-redirect":       {Name: "e-redirect", Provider: engine.ProviderOpenAICompat, Model: "m", BaseURL: srv.URL + "/redirect/v1"},
			"f-unauth":         {Name: "f-unauth", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", BaseURL: srv.URL + "/unauth"},
			"f2-forbidden":     {Name: "f2-forbidden", Provider: engine.ProviderOpenAICompat, Model: "m", BaseURL: srv.URL + "/forbidden/v1"},
			"f3-ratelimit":     {Name: "f3-ratelimit", Provider: engine.ProviderOpenAICompat, Model: "m", BaseURL: srv.URL + "/ratelimit/v1"},
			"f4-servererr":     {Name: "f4-servererr", Provider: engine.ProviderOpenAICompat, Model: "m", BaseURL: srv.URL + "/servererr/v1"},
			"f5-notfound":      {Name: "f5-notfound", Provider: engine.ProviderOpenAICompat, Model: "m", BaseURL: srv.URL + "/missing/v1"},
			"g-metadata-ssrf":  {Name: "g-metadata-ssrf", Provider: engine.ProviderOpenAICompat, Model: "m", BaseURL: "http://169.254.169.254/v1"},
			"h-private-nokey":  {Name: "h-private-nokey", Provider: engine.ProviderOpenAICompat, Model: "m", BaseURL: "http://10.255.255.1:1/v1"},
			"i-external-nokey": {Name: "i-external-nokey", Provider: engine.ProviderOpenAICompat, Model: "m", BaseURL: "https://api.openai.com/v1"},
		},
	}

	// Pass an instant-fail dialer only via custom transport for 10.255.255.1 parity test?
	// Instead test isLocalURL keyless parity directly by checking that h-private-nokey attempts network (does NOT return "missing OPENAI_API_KEY")
	// while i-external-nokey and d-cloud-missing fail immediately with "missing <ENV>" and zero network calls.
	customClient := &http.Client{
		Transport: roundTripFuncTest(func(req *http.Request) (*http.Response, error) {
			if req.URL.Hostname() == "10.255.255.1" {
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}
			return srv.Client().Transport.RoundTrip(req)
		}),
	}
	res := agent.CheckConfiguredModelsWithKeys(context.Background(), aiCfg, false, map[string]string{ //nolint:gosec // synthetic test credentials
		"e-redirect": "redirect_secret_must_not_follow",
		"f-unauth":   "anth_key_must_not_echo",
	}, customClient)

	byProf := make(map[string]engine.ModelHealth, len(res))
	for _, mh := range res {
		byProf[mh.Profile] = mh
	}

	if !byProf["a-local-oai"].Healthy {
		t.Errorf("a-local-oai (keyless loopback empty 200) should be Healthy, got %+v", byProf["a-local-oai"])
	}
	if !byProf["b-local-anth"].Healthy {
		t.Errorf("b-local-anth (keyless loopback) should be Healthy, got %+v", byProf["b-local-anth"])
	}
	if !byProf["c-local-gem"].Healthy {
		t.Errorf("c-local-gem (keyless loopback) should be Healthy, got %+v", byProf["c-local-gem"])
	}
	if byProf["d-cloud-missing"].Healthy || !strings.Contains(byProf["d-cloud-missing"].Message, "missing ANTHROPIC_API_KEY") {
		t.Errorf("d-cloud-missing should fail with missing ANTHROPIC_API_KEY, got %+v", byProf["d-cloud-missing"])
	}
	if byProf["i-external-nokey"].Healthy || !strings.Contains(byProf["i-external-nokey"].Message, "missing OPENAI_API_KEY") {
		t.Errorf("i-external-nokey should fail with missing OPENAI_API_KEY, got %+v", byProf["i-external-nokey"])
	}
	if !byProf["h-private-nokey"].Healthy {
		t.Errorf("h-private-nokey (RFC1918 isLocalURL parity with BuildModel) should be allowed keyless, got %+v", byProf["h-private-nokey"])
	}
	if byProf["e-redirect"].Healthy {
		t.Errorf("e-redirect (3xx) must be Healthy=false, got %+v", byProf["e-redirect"])
	}
	if redirectTargetHits.Load() != 0 {
		t.Errorf("3xx redirect must NOT be followed, got %d hits on redirect target", redirectTargetHits.Load())
	}
	if byProf["f-unauth"].Healthy || strings.Contains(byProf["f-unauth"].Message, "secret_body_leak_999") || strings.Contains(byProf["f-unauth"].Message, "anth_key_must_not_echo") {
		t.Errorf("f-unauth (401) must fail without echoing body or secret, got %+v", byProf["f-unauth"])
	}
	for _, tc := range []struct {
		prof string
		leak string
	}{
		{"f2-forbidden", "forbidden_body_leak"},
		{"f3-ratelimit", "ratelimit_body_leak"},
		{"f4-servererr", "servererr_body_leak"},
		{"f5-notfound", ""},
	} {
		mh := byProf[tc.prof]
		if mh.Healthy {
			t.Errorf("%s must report Healthy=false, got %+v", tc.prof, mh)
		}
		if tc.leak != "" && strings.Contains(mh.Message, tc.leak) {
			t.Errorf("%s echoed raw body %q in %q", tc.prof, tc.leak, mh.Message)
		}
	}
	if byProf["g-metadata-ssrf"].Healthy {
		t.Errorf("g-metadata-ssrf (169.254.169.254) must be blocked, got %+v", byProf["g-metadata-ssrf"])
	}

	// Verify openai-compat omitted dummy "ollama" Authorization header and anthropic sent anthropic-version: 2023-06-01.
	mu.Lock()
	defer mu.Unlock()
	sawAnthropicVersion := false
	for i, p := range reqPaths {
		if strings.Contains(reqAuth[i], "ollama") {
			t.Errorf("probe %s sent dummy Authorization %q; must omit dummy ollama key", p, reqAuth[i])
		}
		if reqAnthV[i] == "2023-06-01" {
			sawAnthropicVersion = true
		}
	}
	if !sawAnthropicVersion {
		t.Errorf("expected anthropic probe to send anthropic-version: 2023-06-01, got %v", reqAnthV)
	}
}

type roundTripFuncTest func(*http.Request) (*http.Response, error)

func (f roundTripFuncTest) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestCheckConfiguredModelsGeminiDecisionDefaultAndCustomBaseURL(t *testing.T) {
	t.Parallel()

	var (
		mu       sync.Mutex
		gotPaths []string
		gotKeys  []string
		gotQuery []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotPaths = append(gotPaths, r.Method+" "+r.URL.Path)
		gotKeys = append(gotKeys, r.Header.Get("x-goog-api-key"))
		gotQuery = append(gotQuery, r.URL.RawQuery)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// Route default generativelanguage.googleapis.com host to local httptest server for verification without live egress.
	interceptClient := &http.Client{
		Transport: roundTripFuncTest(func(req *http.Request) (*http.Response, error) {
			cloned := req.Clone(req.Context())
			if cloned.URL.Hostname() == "generativelanguage.googleapis.com" {
				u := *cloned.URL
				u.Scheme = "http"
				u.Host = strings.TrimPrefix(srv.URL, "http://")
				cloned.URL = &u
			}
			return srv.Client().Transport.RoundTrip(cloned)
		}),
	}

	aiCfg := config.AIConfig{
		Profiles: map[string]engine.ModelProfile{
			"a-default":       {Name: "a-default", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1"},
			"b-decide-suffix": {Name: "b-decide-suffix", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: srv.URL + "/v1beta/models/gemini-decision-1:decide"},
			"c-custom-base":   {Name: "c-custom-base", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", BaseURL: srv.URL + "/custom-router"},
		},
	}
	res := agent.CheckConfiguredModelsWithKeys(context.Background(), aiCfg, false, map[string]string{
		"a-default":       "key-default",
		"b-decide-suffix": "key-suffix",
		"c-custom-base":   "key-custom",
	}, interceptClient)

	if len(res) != 3 {
		t.Fatalf("expected 3 results, got %d", len(res))
	}
	for _, mh := range res {
		if !mh.Healthy {
			t.Errorf("profile %s unhealthy: %+v", mh.Profile, mh)
		}
	}

	mu.Lock()
	defer mu.Unlock()
	wantPaths := []string{"GET /v1beta/models", "GET /v1beta/models", "GET /custom-router/models"}
	if !slices.Equal(gotPaths, wantPaths) {
		t.Errorf("probe paths = %v, want %v", gotPaths, wantPaths)
	}
	wantKeys := []string{"key-default", "key-suffix", "key-custom"}
	if !slices.Equal(gotKeys, wantKeys) {
		t.Errorf("x-goog-api-key headers = %v, want %v", gotKeys, wantKeys)
	}
	for i, q := range gotQuery {
		if q != "" {
			t.Errorf("probe[%d] must never put key in query string, got %q", i, q)
		}
	}
}

func TestRuntimeCheckModelsHonorsAPIKeyOverridesAndGoogleAPIKeyFallback(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "google-fallback-key-123")
	t.Setenv("CUSTOM_UNSET_KEY", "")

	var (
		mu       sync.Mutex
		seenKeys = make(map[string]string)
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenKeys[r.URL.Path] = r.Header.Get("x-goog-api-key") + "|" + r.Header.Get("x-api-key")
		mu.Unlock()
		if r.Header.Get("x-goog-api-key") == "" && r.Header.Get("x-api-key") == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	aiCfg := config.AIConfig{
		System2Profile: "override-anth",
		Profiles: map[string]engine.ModelProfile{
			"override-anth": {Name: "override-anth", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", BaseURL: srv.URL + "/anth"},
			"gem-fallback":  {Name: "gem-fallback", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", APIKeyEnv: "GEMINI_API_KEY", BaseURL: srv.URL + "/gem"},                            //nolint:gosec // env var name only, no credential value
			"gem-custom":    {Name: "gem-custom", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", APIKeyEnv: "CUSTOM_UNSET_KEY", BaseURL: "https://generativelanguage.googleapis.com"}, //nolint:gosec // env var name fixture
		},
	}

	rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
		AIConfig:   aiCfg,
		APIKeys:    map[string]string{"override-anth": "override-anth-key-999"}, //nolint:gosec // synthetic test API key override
		Reader:     newAgentReader("prod"),
		SessionDir: filepath.Join(t.TempDir(), "rt-check-models"),
		HTTPClient: srv.Client(),
		Scrubber:   redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer func() { _ = rt.Close() }()

	checked, err := rt.CheckModels(context.Background())
	if err != nil {
		t.Fatalf("Runtime.CheckModels: %v", err)
	}
	byProf := make(map[string]engine.ModelHealth, len(checked))
	for _, mh := range checked {
		byProf[mh.Profile] = mh
	}

	if !byProf["override-anth"].Healthy {
		t.Errorf("override-anth should succeed using RuntimeConfig.APIKeys override, got %+v", byProf["override-anth"])
	}
	if !byProf["gem-fallback"].Healthy {
		t.Errorf("gem-fallback should succeed using GOOGLE_API_KEY fallback when GEMINI_API_KEY unset, got %+v", byProf["gem-fallback"])
	}
	if byProf["gem-custom"].Healthy || !strings.Contains(byProf["gem-custom"].Message, "missing CUSTOM_UNSET_KEY") {
		t.Errorf("gem-custom with explicit unset APIKeyEnv must NOT fall back to GOOGLE_API_KEY, got %+v", byProf["gem-custom"])
	}

	mu.Lock()
	anthKey := seenKeys["/anth/v1/models"]
	gemKey := seenKeys["/gem/v1beta/models"]
	mu.Unlock()
	if anthKey != "|override-anth-key-999" {
		t.Errorf("anthropic key = %q, want |override-anth-key-999", anthKey)
	}
	if gemKey != "google-fallback-key-123|" {
		t.Errorf("gemini fallback key = %q, want google-fallback-key-123|", gemKey)
	}

	// Verify ModelManager.DeepAgent().CheckModels also forwards mgr.cfg.APIKeys.
	mgr, err := agent.NewModelManager(context.Background(), agent.ModelManagerConfig{
		AIConfig:   aiCfg,
		APIKeys:    map[string]string{"override-anth": "override-anth-key-999"}, //nolint:gosec // synthetic test API key override
		Reader:     newAgentReader("prod"),
		SessionDir: filepath.Join(t.TempDir(), "mgr-check-models"),
		HTTPClient: srv.Client(),
		Scrubber:   redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewModelManager: %v", err)
	}
	defer func() { _ = mgr.Close() }()
	mgrChecked, err := mgr.DeepAgent().CheckModels(context.Background())
	if err != nil {
		t.Fatalf("managedDeepAgent.CheckModels: %v", err)
	}
	foundOverrideHealthy := false
	for _, mh := range mgrChecked {
		if mh.Profile == "override-anth" && mh.Healthy {
			foundOverrideHealthy = true
		}
	}
	if !foundOverrideHealthy {
		t.Errorf("managedDeepAgent.CheckModels did not forward APIKeys override: %+v", mgrChecked)
	}
}

type unavailableNodeStatsReader struct {
	*agentReader
}

func (u *unavailableNodeStatsReader) NodeStats(context.Context, []string) (*engine.NodeStatsSnapshot, error) {
	return &engine.NodeStatsSnapshot{
		Timestamp:      time.Now().UTC(),
		Available:      false,
		DegradedReason: "kubelet nodes/proxy denied (RBAC); configure MCPPresetPrometheus for GMP PromQL",
	}, nil
}

func TestGetWorkloadPerfToolExposesCFSAndMemoryUnavailableFlags(t *testing.T) {
	t.Parallel()

	baseReader := newAgentReader("prod")
	// Add nodeName on pod without memory limits so NodeStatsProvider triggers CFSDataUnavailable=true and MemoryHeadroomUnavailable=true.
	podSpec := baseReader.docs[engine.GVRPods][0].Raw["spec"].(map[string]any)
	podSpec["nodeName"] = "prod-node-1"
	reader := &unavailableNodeStatsReader{agentReader: baseReader}

	mgr := k8s.NewStaticContextManager("prod-gke", k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: reader})
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, true, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))

	srv := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return toolCallMsg("tc-perf-unavail", "get_workload_perf", `{"namespace":"prod","workload":"api"}`)
		}
		return textMsg("CFS and memory headroom are unavailable.")
	})
	rt := newProviderRuntime(t, openAIProfile(srv.URL()), "", gate, mgr)
	_, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "check perf for api",
		Workspace: engine.WorkspaceState{ClusterContext: "prod-gke", Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "sess-perf-unavail"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}

	rawReqs, _ := json.Marshal(srv.Requests())
	reqStr := string(rawReqs)
	for _, want := range []string{`\"cfsDataUnavailable\":true`, `\"memoryHeadroomUnavailable\":true`} {
		if !strings.Contains(reqStr, want) {
			t.Errorf("get_workload_perf tool output missing %s; requests=%s", want, reqStr)
		}
	}
}

type versionedAgentReader struct {
	*agentReader
	mu         sync.Mutex
	rv         string
	generation int64
}

func newVersionedAgentReader(prefix string) *versionedAgentReader {
	return &versionedAgentReader{
		agentReader: newAgentReader(prefix),
		rv:          "42",
		generation:  2,
	}
}

func (v *versionedAgentReader) Get(ctx context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	doc, err := v.agentReader.Get(ctx, gvr, ns, name)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	rv := v.rv
	gen := v.generation
	v.mu.Unlock()
	doc.Version = rv
	if gvr == engine.GVRDeployments {
		doc.Raw = map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata": map[string]any{
				"name":            name,
				"namespace":       ns,
				"resourceVersion": rv,
				"generation":      gen,
			},
			"spec": map[string]any{
				"replicas": int64(3),
				"selector": map[string]any{"matchLabels": map[string]any{"app": name}},
			},
			"status": map[string]any{
				"observedGeneration":  gen,
				"replicas":            int64(3),
				"updatedReplicas":     int64(3),
				"readyReplicas":       int64(3),
				"availableReplicas":   int64(3),
				"unavailableReplicas": int64(0),
			},
		}
	}
	return doc, nil
}

func (v *versionedAgentReader) DryRunPatch(ctx context.Context, gvr engine.GVR, ns, name string, patch []byte, pt engine.PatchType) (*engine.PatchPreview, error) {
	preview, err := v.agentReader.DryRunPatch(ctx, gvr, ns, name, patch, pt)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	preview.ResourceVersion = v.rv
	v.mu.Unlock()
	preview.PreApplyYAML = fmt.Sprintf("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\n  namespace: %s\nspec:\n  replicas: 2\n", name, ns)
	preview.PostApplyYAML = fmt.Sprintf("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\n  namespace: %s\nspec:\n  replicas: 3\n", name, ns)
	return preview, nil
}

func (v *versionedAgentReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, _ []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	v.applyCalls.Add(1)
	v.mu.Lock()
	v.rv = "43"
	v.generation++
	rv := v.rv
	gen := v.generation
	v.mu.Unlock()
	return &engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    rv,
		Ref:        engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		Raw: map[string]any{
			"metadata": map[string]any{
				"name":            name,
				"namespace":       ns,
				"resourceVersion": rv,
				"generation":      gen,
			},
		},
	}, nil
}

func TestAgentViewSpecSubModeTargetAndScopeParity(t *testing.T) {
	t.Parallel()

	wantDeployTarget := engine.ResourceRef{
		Group:     "apps",
		Version:   "v1",
		Resource:  "deployments",
		Namespace: "prod",
		Name:      "api",
	}
	wantPodTarget := engine.ResourceRef{
		Version:   "v1",
		Resource:  "pods",
		Namespace: "prod",
		Name:      "api-1",
	}
	wantNodeTarget := engine.ResourceRef{
		Version:  "v1",
		Resource: "nodes",
		Name:     "dev-node-1",
	}

	assertViewMetadata := func(t *testing.T, v *engine.ViewSpec, wantKind engine.ViewKind, wantSubMode engine.ViewSubMode, wantTarget *engine.ResourceRef, wantScope string) {
		t.Helper()
		if v == nil {
			t.Fatalf("expected non-nil ViewSpec")
		}
		if err := v.Validate(); err != nil {
			t.Fatalf("ViewSpec.Validate() failed: %v (view=%+v)", err, v)
		}
		if v.Kind != wantKind {
			t.Errorf("Kind = %q, want %q", v.Kind, wantKind)
		}
		if v.SubMode != wantSubMode {
			t.Errorf("SubMode = %q, want %q", v.SubMode, wantSubMode)
		}
		if v.Scope != wantScope {
			t.Errorf("Scope = %q, want %q", v.Scope, wantScope)
		}
		switch {
		case wantTarget == nil && v.Target != nil:
			t.Errorf("Target = %+v, want nil", *v.Target)
		case wantTarget != nil && v.Target == nil:
			t.Errorf("Target = nil, want %+v", *wantTarget)
		case wantTarget != nil && *v.Target != *wantTarget:
			t.Errorf("Target = %+v, want %+v", *v.Target, *wantTarget)
		}
	}

	toolCases := []struct {
		name        string
		toolName    string
		toolArgs    string
		workspaceNS string
		policyMode  engine.PolicyMode
		wantNilView bool
		wantKind    engine.ViewKind
		wantSubMode engine.ViewSubMode
		wantTarget  *engine.ResourceRef
		wantScope   string
	}{
		{
			name:        "list_kube_contexts",
			toolName:    "list_kube_contexts",
			toolArgs:    `{}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeContextList,
			wantScope:   "",
		},
		{
			name:        "switch_kube_context",
			toolName:    "switch_kube_context",
			toolArgs:    `{"context":"prod-gke"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeContextList,
			wantScope:   "",
		},
		{
			name:        "list_resources_namespaced",
			toolName:    "list_resources",
			toolArgs:    `{"resource":"pods","namespace":"prod"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeResourceList,
			wantScope:   "prod",
		},
		{
			name:        "list_resources_all_namespaces",
			toolName:    "list_resources",
			toolArgs:    `{"resource":"pods","allNamespaces":true}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeResourceList,
			wantScope:   "all",
		},
		{
			name:        "list_resources_cluster_scoped",
			toolName:    "list_resources",
			toolArgs:    `{"resource":"nodes"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeResourceList,
			wantScope:   "",
		},
		{
			name:        "get_resource_no_captured_view",
			toolName:    "get_resource",
			toolArgs:    `{"resource":"pods","namespace":"prod","name":"api-1"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantNilView: true,
		},
		{
			name:        "get_pod_logs",
			toolName:    "get_pod_logs",
			toolArgs:    `{"pod":"api-1","namespace":"prod"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewLogAnomaly,
			wantSubMode: engine.ViewSubModeLogAnomaly,
			wantTarget:  &wantPodTarget,
			wantScope:   "prod",
		},
		{
			name:        "get_workload_perf",
			toolName:    "get_workload_perf",
			toolArgs:    `{"workload":"api","namespace":"prod"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewPerformanceCanvas,
			wantSubMode: engine.ViewSubModePerf,
			wantTarget:  &wantDeployTarget,
			wantScope:   "prod",
		},
		{
			name:        "get_cluster_health",
			toolName:    "get_cluster_health",
			toolArgs:    `{"namespace":"prod"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeHealth,
			wantScope:   "prod",
		},
		{
			name:        "get_blast_radius",
			toolName:    "get_blast_radius",
			toolArgs:    `{"resource":"deploy","namespace":"prod","name":"api"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewTopologyGraph,
			wantSubMode: engine.ViewSubModeBlastRadius,
			wantTarget:  &wantDeployTarget,
			wantScope:   "prod",
		},
		{
			name:        "run_upgrade_check_cluster_wide",
			toolName:    "run_upgrade_check",
			toolArgs:    `{}`,
			workspaceNS: "",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeUpgradeCheck,
			wantScope:   "",
		},
		{
			name:        "run_upgrade_check_namespaced",
			toolName:    "run_upgrade_check",
			toolArgs:    `{"namespace":"prod"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeUpgradeCheck,
			wantScope:   "prod",
		},
		{
			name:        "get_network_flows",
			toolName:    "get_network_flows",
			toolArgs:    `{"namespace":"prod"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyObserve,
			wantKind:    engine.ViewDynamicTable,
			wantSubMode: engine.ViewSubModeFlows,
			wantScope:   "prod",
		},
		{
			name:        "propose_resource_patch_namespaced",
			toolName:    "propose_resource_patch",
			toolArgs:    `{"resource":"deployments","namespace":"prod","name":"api","patchJson":"{\"spec\":{\"replicas\":3}}"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyPropose,
			wantKind:    engine.ViewDiffConfirmation,
			wantSubMode: engine.ViewSubModeDiffConfirm,
			wantTarget:  &wantDeployTarget,
			wantScope:   "prod",
		},
		{
			name:        "propose_resource_patch_cluster_scoped",
			toolName:    "propose_resource_patch",
			toolArgs:    `{"resource":"nodes","name":"dev-node-1","patchJson":"{\"spec\":{\"unschedulable\":true}}"}`,
			workspaceNS: "prod",
			policyMode:  engine.PolicyPropose,
			wantKind:    engine.ViewDiffConfirmation,
			wantSubMode: engine.ViewSubModeDiffConfirm,
			wantTarget:  &wantNodeTarget,
			wantScope:   "",
		},
	}

	for _, tc := range toolCases {
		t.Run("tool/"+tc.name, func(t *testing.T) {
			t.Parallel()
			oa := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
				if n == 1 {
					return toolCallMsg("tc-"+tc.name, tc.toolName, tc.toolArgs)
				}
				return textMsg("done")
			})
			gate := policy.NewGate(config.PolicyConfig{DefaultMode: tc.policyMode}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))
			mgr := devProdManager("dev-gke")
			rt := newProviderRuntime(t, openAIProfile(oa.URL()), "", gate, mgr)
			t.Cleanup(func() { _ = rt.Close() })

			res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
				Query: "run " + tc.toolName,
				Workspace: engine.WorkspaceState{
					ClusterContext: "dev-gke",
					Namespace:      tc.workspaceNS,
					PolicyMode:     tc.policyMode,
					SessionID:      "sess-submode-" + tc.name,
				},
			}, nil)
			if err != nil {
				t.Fatalf("Analyze(%s): %v", tc.name, err)
			}
			if tc.wantNilView {
				if res.CapturedView != nil {
					t.Fatalf("expected nil CapturedView for %s, got %+v", tc.toolName, res.CapturedView)
				}
				return
			}
			assertViewMetadata(t, res.CapturedView, tc.wantKind, tc.wantSubMode, tc.wantTarget, tc.wantScope)
		})
	}

	hitlCases := []struct {
		name      string
		confirmFn func(t *testing.T, rt *agent.Runtime, mgr *k8s.StaticContextManager, sessionID, confirmID string) (*engine.DeepAnalysisResult, error)
		wantState string
	}{
		{
			name: "applied",
			confirmFn: func(_ *testing.T, rt *agent.Runtime, _ *k8s.StaticContextManager, sessionID, confirmID string) (*engine.DeepAnalysisResult, error) {
				return rt.ConfirmPending(context.Background(), sessionID, engine.ConfirmationDecision{
					ConfirmationID: confirmID,
					Approved:       true,
				}, nil)
			},
			wantState: "applied",
		},
		{
			name: "rejected",
			confirmFn: func(_ *testing.T, rt *agent.Runtime, _ *k8s.StaticContextManager, sessionID, confirmID string) (*engine.DeepAnalysisResult, error) {
				return rt.ConfirmPending(context.Background(), sessionID, engine.ConfirmationDecision{
					ConfirmationID: confirmID,
					Approved:       false,
					Reason:         "operator declined",
				}, nil)
			},
			wantState: "rejected",
		},
		{
			name: "invalidated_on_context_change",
			confirmFn: func(t *testing.T, rt *agent.Runtime, mgr *k8s.StaticContextManager, sessionID, confirmID string) (*engine.DeepAnalysisResult, error) {
				t.Helper()
				if _, err := mgr.SwitchContext("prod-gke"); err != nil {
					t.Fatalf("SwitchContext: %v", err)
				}
				return rt.ConfirmPending(context.Background(), sessionID, engine.ConfirmationDecision{
					ConfirmationID: confirmID,
					Approved:       true,
				}, nil)
			},
			wantState: "invalidated",
		},
	}

	for _, hc := range hitlCases {
		t.Run("hitl/"+hc.name, func(t *testing.T) {
			t.Parallel()
			oa := newScriptedOpenAI(t, func(n int, _ map[string]any) map[string]any {
				if n == 1 {
					return toolCallMsg("tc-apply-"+hc.name, "apply_resource_patch", `{"resource":"deployments","namespace":"prod","name":"api","patchJson":"{\"spec\":{\"replicas\":3}}"}`)
				}
				return textMsg("unexpected second LLM call")
			})
			gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))
			mgr := k8s.NewStaticContextManager("dev-gke",
				k8s.StaticContext{Name: "dev-gke", Cluster: "gke-dev", Reader: newVersionedAgentReader("dev")},
				k8s.StaticContext{Name: "prod-gke", Cluster: "gke-prod", Reader: newVersionedAgentReader("prod")},
			)
			prof := openAIProfile(oa.URL())
			rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
				AIConfig:            config.AIConfig{System2Profile: prof.Name, Profiles: map[string]engine.ModelProfile{prof.Name: prof}},
				ContextManager:      mgr,
				PolicyGate:          gate,
				Scrubber:            redact.DefaultScrubber(),
				SessionDir:          filepath.Join(t.TempDir(), "sessions"),
				RolloutWatchTimeout: 100 * time.Millisecond,
				RolloutPollInterval: 5 * time.Millisecond,
			})
			if err != nil {
				t.Fatalf("NewRuntime: %v", err)
			}
			t.Cleanup(func() { _ = rt.Close() })

			sessID := "sess-hitl-submode-" + hc.name
			res1, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
				Query: "scale api to 3",
				Workspace: engine.WorkspaceState{
					ClusterContext: "dev-gke",
					Namespace:      "prod",
					PolicyMode:     engine.PolicyPropose,
					SessionID:      sessID,
				},
			}, nil)
			if err != nil {
				t.Fatalf("Turn 1 Analyze: %v", err)
			}
			if res1.PendingConfirmation == nil || res1.ConfirmOutcome != "pending" {
				t.Fatalf("expected pending confirmation on Turn 1, got outcome=%q pending=%+v", res1.ConfirmOutcome, res1.PendingConfirmation)
			}
			// Verify buildPendingView (hitl.go:168).
			assertViewMetadata(t, res1.CapturedView, engine.ViewDiffConfirmation, engine.ViewSubModeDiffConfirm, &wantDeployTarget, "prod")

			// Verify buildConfirmOutcomeView (hitl.go:706).
			res2, err := hc.confirmFn(t, rt, mgr, sessID, res1.PendingConfirmation.ID)
			if err != nil {
				t.Fatalf("ConfirmPending(%s): %v", hc.name, err)
			}
			if res2.ConfirmOutcome != hc.wantState {
				t.Fatalf("ConfirmOutcome = %q, want %q", res2.ConfirmOutcome, hc.wantState)
			}
			assertViewMetadata(t, res2.CapturedView, engine.ViewDiffConfirmation, engine.ViewSubModeDiffConfirm, &wantDeployTarget, "prod")
		})
	}
}

func TestFallbackSecretsPrecedenceAndZeroSubprocessOrMCPLeakage(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CUSTOM_FALLBACK_ENV", "")

	var mu sync.Mutex
	seenHeaders := make(map[string]string)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seenHeaders[r.URL.Path] = strings.Join([]string{
			r.Header.Get("x-goog-api-key"),
			r.Header.Get("x-api-key"),
			r.Header.Get("Authorization"),
		}, "|")
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	fallback := map[string]string{
		"GEMINI_API_KEY":      "fb-gemini-secret-1234",
		"ANTHROPIC_API_KEY":   "fb-anth-secret-5678",
		"OPENAI_API_KEY":      "fb-openai-secret-9012",
		"CUSTOM_FALLBACK_ENV": "fb-custom-secret-3456",
	}

	// 1. FallbackSecrets used when APIKeys and os.Getenv are unset.
	mhFB := agent.ProbeModelProfileWithSecrets(
		context.Background(),
		engine.ModelProfile{Name: "p-fb", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", APIKeyEnv: "ANTHROPIC_API_KEY", BaseURL: srv.URL + "/fb"},
		false, nil, fallback, srv.Client(),
	)
	if !mhFB.Healthy {
		t.Fatalf("ProbeModelProfileWithSecrets(FallbackSecrets) unhealthy: %+v", mhFB)
	}

	// 2. os.Getenv strictly beats FallbackSecrets.
	t.Setenv("OPENAI_API_KEY", "env-openai-secret-1111")
	mhEnv := agent.ProbeModelProfileWithSecrets(
		context.Background(),
		engine.ModelProfile{Name: "p-env", Provider: engine.ProviderOpenAICompat, Model: "gpt-5.4", APIKeyEnv: "OPENAI_API_KEY", BaseURL: srv.URL + "/env"},
		false, nil, fallback, srv.Client(),
	)
	if !mhEnv.Healthy {
		t.Fatalf("ProbeModelProfileWithSecrets(os.Getenv) unhealthy: %+v", mhEnv)
	}

	// 3. Explicit APIKeys strictly beats os.Getenv and FallbackSecrets.
	mhOverride := agent.ProbeModelProfileWithSecrets(
		context.Background(),
		engine.ModelProfile{Name: "p-ovr", Provider: engine.ProviderOpenAICompat, Model: "gpt-5.4", APIKeyEnv: "OPENAI_API_KEY", BaseURL: srv.URL + "/ovr"},
		false,
		map[string]string{"OPENAI_API_KEY": "override-openai-secret-2222"},
		fallback,
		srv.Client(),
	)
	if !mhOverride.Healthy {
		t.Fatalf("ProbeModelProfileWithSecrets(APIKeys) unhealthy: %+v", mhOverride)
	}

	mu.Lock()
	gotFB := seenHeaders["/fb/v1/models"]
	gotEnv := seenHeaders["/env/v1/models"]
	gotOvr := seenHeaders["/ovr/v1/models"]
	mu.Unlock()
	if gotFB != "|fb-anth-secret-5678|" {
		t.Errorf("FallbackSecrets header = %q, want |fb-anth-secret-5678|", gotFB)
	}
	if gotEnv != "||Bearer env-openai-secret-1111" {
		t.Errorf("os.Getenv header = %q, want ||Bearer env-openai-secret-1111", gotEnv)
	}
	if gotOvr != "||Bearer override-openai-secret-2222" {
		t.Errorf("APIKeys override header = %q, want ||Bearer override-openai-secret-2222", gotOvr)
	}

	// 4. os.Getenv must NEVER be populated via os.Setenv by FallbackSecrets.
	if v := os.Getenv("CUSTOM_FALLBACK_ENV"); v != "" {
		t.Fatalf("FallbackSecrets leaked into process env CUSTOM_FALLBACK_ENV=%q", v)
	}

	// 5. DecisionConfig.FallbackSecrets routes System 1 cleanly without mutating env.
	decSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "fb-gemini-secret-1234" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"viewKind":"dynamic-table","viewConfidence":0.9,"escalateScore":0.1}`))
	}))
	defer decSrv.Close()
	dr := agent.NewDecisionRouter(agent.DecisionConfig{
		Profile:         engine.ModelProfile{Name: "s1", Provider: engine.ProviderGeminiDecision, Model: "gemini-decision-1", APIKeyEnv: "GEMINI_API_KEY", BaseURL: decSrv.URL},
		FallbackSecrets: fallback,
		HTTPClient:      decSrv.Client(),
		Scrubber:        redact.DefaultScrubber(),
	})
	if _, err := dr.Route(context.Background(), engine.DecisionRequest{Query: "pods"}); err != nil {
		t.Fatalf("DecisionRouter.Route with FallbackSecrets failed: %v", err)
	}

	// 6. CheckConfiguredModelsWithSecrets must scrub secret values from errors and honor FallbackSecrets.
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer errSrv.Close()
	secretVal := "fb-secret-must-never-leak-98765"
	errRes := agent.CheckConfiguredModelsWithSecrets(context.Background(), config.AIConfig{
		Profiles: map[string]engine.ModelProfile{
			"p1": {Name: "p1", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", APIKeyEnv: "CUSTOM_FALLBACK_ENV", BaseURL: errSrv.URL},
		},
	}, false, nil, map[string]string{"CUSTOM_FALLBACK_ENV": secretVal}, errSrv.Client())
	if len(errRes) != 1 || errRes[0].Healthy || strings.Contains(errRes[0].Message, secretVal) {
		t.Fatalf("CheckConfiguredModelsWithSecrets error = %+v, must fail without leaking secret", errRes)
	}

	// 7. ProbeHTTPMCPServerWithOptions must NOT read FallbackSecrets (APIKeys/os.Getenv only).
	var gotMCPAuth string
	mcpProbeSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMCPAuth = r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
	}))
	defer mcpProbeSrv.Close()
	_ = agent.ProbeHTTPMCPServerWithOptions(context.Background(), config.MCPServerConfig{
		Name:           "prom",
		Transport:      config.MCPTransportHTTP,
		URL:            mcpProbeSrv.URL,
		BearerTokenEnv: "CUSTOM_FALLBACK_ENV",
		ReadOnly:       true,
	}, agent.HTTPMCPProbeOptions{
		HTTPClient: mcpProbeSrv.Client(),
		Scrubber:   redact.DefaultScrubber(),
	})
	if gotMCPAuth != "" {
		t.Fatalf("MCP HTTP probe received unexpected Authorization %q from FallbackSecrets", gotMCPAuth)
	}
}

func TestBuildProviderProbeSpecVertexGlobalAndRegionalEndpoints(t *testing.T) {
	dir := t.TempDir()
	adcPath := filepath.Join(dir, "adc.json")
	if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)

	var (
		mu       sync.Mutex
		gotURLs  []string
		gotAuths []string
		gotProj  []string
	)
	client := &http.Client{
		Transport: roundTripFuncTest(func(req *http.Request) (*http.Response, error) {
			if req.URL.Hostname() == "oauth2.googleapis.com" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"access_token":"ya29.vertex-probe-secret-tok","expires_in":3600}`)),
				}, nil
			}
			mu.Lock()
			gotURLs = append(gotURLs, req.Method+" "+req.URL.String())
			gotAuths = append(gotAuths, req.Header.Get("Authorization"))
			gotProj = append(gotProj, req.Header.Get("X-Goog-User-Project"))
			mu.Unlock()
			if strings.Contains(req.URL.Hostname(), "europe-west1") {
				return &http.Response{
					StatusCode: http.StatusForbidden,
					Body:       io.NopCloser(strings.NewReader("denied ya29.vertex-probe-secret-tok")),
					Header:     make(http.Header),
				}, nil
			}
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
		}),
	}

	globalProf := engine.ModelProfile{Name: "v-global", Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Project: "my-gcp-proj", Location: "global"}
	regionalProf := engine.ModelProfile{Name: "v-regional", Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Project: "my-gcp-proj", Location: "us-central1"}
	multiProf := engine.ModelProfile{Name: "v-multi", Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Project: "my-gcp-proj", Location: "us"}
	deniedProf := engine.ModelProfile{Name: "v-denied", Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Project: "my-gcp-proj", Location: "europe-west1"}

	mhG := agent.ProbeModelProfileWithSecrets(context.Background(), globalProf, false, nil, nil, client)
	mhR := agent.ProbeModelProfileWithSecrets(context.Background(), regionalProf, false, nil, nil, client)
	mhM := agent.ProbeModelProfileWithSecrets(context.Background(), multiProf, false, nil, nil, client)
	mhD := agent.ProbeModelProfileWithSecrets(context.Background(), deniedProf, false, nil, nil, client)

	if !mhG.Healthy || !mhR.Healthy || !mhM.Healthy {
		t.Fatalf("expected healthy global/regional/multi Vertex probes, got global=%+v regional=%+v multi=%+v", mhG, mhR, mhM)
	}
	if mhD.Healthy || strings.Contains(mhD.Message, "ya29.vertex-probe-secret-tok") {
		t.Fatalf("expected denied Vertex probe to fail without token leak, got %+v", mhD)
	}

	mu.Lock()
	defer mu.Unlock()
	wantURLs := []string{
		"GET https://aiplatform.googleapis.com/v1beta1/publishers/google/models",
		"GET https://us-central1-aiplatform.googleapis.com/v1beta1/publishers/google/models",
		"GET https://aiplatform.us.rep.googleapis.com/v1beta1/publishers/google/models",
		"GET https://europe-west1-aiplatform.googleapis.com/v1beta1/publishers/google/models",
	}
	if !slices.Equal(gotURLs, wantURLs) {
		t.Errorf("Vertex probe URLs = %v, want %v", gotURLs, wantURLs)
	}
	for i, authHdr := range gotAuths {
		if authHdr != "Bearer ya29.vertex-probe-secret-tok" {
			t.Errorf("probe[%d] Authorization = %q, want Bearer ya29.vertex-probe-secret-tok", i, authHdr)
		}
		if gotProj[i] != "my-gcp-proj" {
			t.Errorf("probe[%d] X-Goog-User-Project = %q, want my-gcp-proj", i, gotProj[i])
		}
	}
}

func TestProviderVertexBuildModelAndResolveVertexProjectAndADC(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "should-not-be-sent-on-vertex")
	t.Setenv("GOOGLE_API_KEY", "should-not-be-sent-on-vertex")

	dir := t.TempDir()
	adcPath := filepath.Join(dir, "adc.json")
	if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	symADC := filepath.Join(dir, "sym-adc.json")
	if err := os.Symlink(adcPath, symADC); err != nil {
		t.Fatal(err)
	}

	// 1. ResolveVertexProjectAndADC detects GKE context and fails closed on airgap or symlinked ADC.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
	if proj, ok := agent.ResolveVertexProjectAndADC(context.Background(), "gke_my-gke-proj_us-central1_prod", false, redact.DefaultScrubber()); !ok || proj != "my-gke-proj" {
		t.Fatalf("ResolveVertexProjectAndADC(gke) = (%q, %v), want (my-gke-proj, true)", proj, ok)
	}
	if _, ok := agent.ResolveVertexProjectAndADC(context.Background(), "gke_my-gke-proj_us-central1_prod", true, redact.DefaultScrubber()); ok {
		t.Fatalf("ResolveVertexProjectAndADC must return false when airgapped=true")
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", symADC)
	if _, ok := agent.ResolveVertexProjectAndADC(context.Background(), "gke_my-gke-proj_us-central1_prod", false, redact.DefaultScrubber()); ok {
		t.Fatalf("ResolveVertexProjectAndADC must reject symlinked ADC")
	}

	// 2. BuildModel with ProviderVertex constructs BackendVertexAI, APIKey="", and sends Bearer auth.
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
	var (
		mu         sync.Mutex
		reqURL     string
		reqAuth    string
		reqGoogKey string
	)
	client := &http.Client{
		Transport: roundTripFuncTest(func(req *http.Request) (*http.Response, error) {
			if req.URL.Hostname() == "oauth2.googleapis.com" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"access_token":"ya29.vertex-llm-token-42","expires_in":3600}`)),
				}, nil
			}
			mu.Lock()
			reqURL = req.URL.String()
			reqAuth = req.Header.Get("Authorization")
			reqGoogKey = req.Header.Get("x-goog-api-key")
			mu.Unlock()
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[{"text":"vertex ok"}]},"finishReason":"STOP"}]}`)),
			}, nil
		}),
	}

	llm, err := agent.BuildModel(context.Background(), engine.ModelProfile{
		Name:     "auto-vertex",
		Provider: engine.ProviderVertex,
		Model:    "gemini-3.8-flash",
		Project:  "my-gke-proj",
		Location: "global",
	}, "", client)
	if err != nil {
		t.Fatalf("BuildModel(ProviderVertex): %v", err)
	}
	var gotResp *adkmodel.LLMResponse
	for resp, gErr := range llm.GenerateContent(context.Background(), &adkmodel.LLMRequest{
		Contents: []*genai.Content{genai.NewContentFromText("hello", genai.RoleUser)},
	}, false) {
		if gErr != nil {
			t.Fatalf("Vertex GenerateContent: %v", gErr)
		}
		gotResp = resp
	}
	if gotResp == nil || gotResp.Content == nil || len(gotResp.Content.Parts) == 0 || gotResp.Content.Parts[0].Text != "vertex ok" {
		t.Fatalf("unexpected Vertex response: %+v", gotResp)
	}
	mu.Lock()
	defer mu.Unlock()
	if reqAuth != "Bearer ya29.vertex-llm-token-42" {
		t.Errorf("Vertex request Authorization = %q, want Bearer ya29.vertex-llm-token-42", reqAuth)
	}
	if reqGoogKey != "" {
		t.Errorf("Vertex request must not send x-goog-api-key, got %q", reqGoogKey)
	}
	if !strings.HasPrefix(reqURL, "https://aiplatform.googleapis.com/") || !strings.Contains(reqURL, "projects/my-gke-proj/locations/global/") {
		t.Errorf("unexpected Vertex request URL = %q", reqURL)
	}
	if creds := agent.NewVertexCredentials(false, client, redact.DefaultScrubber()); creds == nil {
		t.Errorf("NewVertexCredentials returned nil")
	}
}

func TestBuildGoogleSearchToolSupportsProviderVertexWithoutAPIKey(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")

	dir := t.TempDir()
	adcPath := filepath.Join(dir, "adc.json")
	if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)

	var (
		mu       sync.Mutex
		sawTools []string
	)
	client := &http.Client{
		Transport: roundTripFuncTest(func(req *http.Request) (*http.Response, error) {
			if req.URL.Hostname() == "oauth2.googleapis.com" {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"access_token":"ya29.vertex-search-tok","expires_in":3600}`)),
				}, nil
			}
			var body map[string]any
			_ = json.NewDecoder(req.Body).Decode(&body)
			mu.Lock()
			if tools, ok := body["tools"].([]any); ok {
				for _, tItem := range tools {
					if tm, ok := tItem.(map[string]any); ok {
						if decls, ok := tm["functionDeclarations"].([]any); ok {
							for _, d := range decls {
								if dm, ok := d.(map[string]any); ok {
									if name, _ := dm["name"].(string); name != "" {
										sawTools = append(sawTools, name)
									}
								}
							}
						}
					}
				}
			}
			mu.Unlock()
			if strings.Contains(req.URL.Path, ":streamGenerateContent") {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"text/event-stream"}},
					Body:       io.NopCloser(strings.NewReader("data: {\"candidates\":[{\"content\":{\"role\":\"model\",\"parts\":[{\"text\":\"vertex search ok\"}]},\"finishReason\":\"STOP\"}]}\n\n")),
				}, nil
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[{"text":"vertex search ok"}]},"finishReason":"STOP"}]}`)),
			}, nil
		}),
	}

	rt, err := agent.NewRuntime(context.Background(), agent.RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "auto-vertex",
			GoogleSearch:   true,
			Profiles: map[string]engine.ModelProfile{
				"auto-vertex": {
					Name:     "auto-vertex",
					Provider: engine.ProviderVertex,
					Model:    "gemini-3.8-flash",
					Project:  "my-gke-proj",
					Location: "global",
				},
			},
		},
		MCPConfig:  config.MCPConfig{GCP: config.GCPMCPConfig{Mode: config.GCPMCPModeDisabled}},
		Reader:     newAgentReader("dev"),
		SessionDir: filepath.Join(t.TempDir(), "sessions"),
		HTTPClient: client,
		Scrubber:   redact.DefaultScrubber(),
	})
	if err != nil {
		t.Fatalf("NewRuntime(ProviderVertex): %v", err)
	}
	defer func() { _ = rt.Close() }()

	if _, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query: "what is the latest kubernetes release?",
		Workspace: engine.WorkspaceState{
			ClusterContext: "dev-gke",
			Namespace:      "default",
			PolicyMode:     engine.PolicyObserve,
			SessionID:      "sess-vertex-search",
		},
	}, nil); err != nil {
		t.Fatalf("Analyze(ProviderVertex): %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if !slices.Contains(sawTools, "google_search") {
		t.Fatalf("expected google_search tool registered on ProviderVertex without APIKey, saw tools=%v", sawTools)
	}
}
