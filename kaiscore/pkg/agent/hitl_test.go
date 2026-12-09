package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"google.golang.org/adk/v2/tool/toolconfirmation"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// hitlClusterReader is a race-safe fake ClusterReader for white-box HITL tests.
type hitlClusterReader struct {
	mu sync.Mutex

	rv             string
	generation     int64
	obsGeneration  int64
	desiredRep     int32
	readyRep       int32
	updatedRep     int32
	availRep       int32
	omitPreviewRV  bool
	canIAllowed    bool
	applyErr       error
	pdbDisruptions int64
	hasPDB         bool
	watchBlocks    chan struct{}
	onWatchPoll    func(pollNum int)

	dryRunCalls   atomic.Int32
	applyCalls    atomic.Int32
	watchPolls    atomic.Int32
	lastApplied   []byte
	lastApplyType engine.PatchType
}

func newHITLClusterReader() *hitlClusterReader {
	return &hitlClusterReader{
		rv:            "42",
		generation:    2,
		obsGeneration: 2,
		desiredRep:    3,
		readyRep:      3,
		updatedRep:    3,
		availRep:      3,
		canIAllowed:   true,
	}
}

func (r *hitlClusterReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{ServerSideDryRun: true}, nil
}

func (r *hitlClusterReader) ResolveGVR(_ context.Context, kind string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "deploy", "deployment", "deployments":
		return engine.GVRDeployments, nil
	case "secret", "secrets":
		return engine.GVRSecrets, nil
	case "cm", "configmap", "configmaps":
		return engine.GVRConfigMaps, nil
	case "po", "pod", "pods":
		return engine.GVRPods, nil
	default:
		return engine.GVRDeployments, nil
	}
}

func (r *hitlClusterReader) PreferredGVR(context.Context, ...engine.GVR) (engine.GVR, bool, error) {
	return engine.GVRDeployments, true, nil
}

func (r *hitlClusterReader) Get(ctx context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	r.mu.Lock()
	rv := r.rv
	gen := r.generation
	obsGen := r.obsGeneration
	des := r.desiredRep
	ready := r.readyRep
	upd := r.updatedRep
	avail := r.availRep
	blockCh := r.watchBlocks
	onPoll := r.onWatchPoll
	applied := r.applyCalls.Load() > 0
	r.mu.Unlock()

	if applied && gvr == engine.GVRDeployments {
		n := int(r.watchPolls.Add(1))
		if onPoll != nil {
			onPoll(n)
		}
		if blockCh != nil {
			select {
			case <-blockCh:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return &engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    rv,
		Ref:        engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		Labels:     map[string]string{"app": name},
		Raw: map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata": map[string]any{
				"name":            name,
				"namespace":       ns,
				"resourceVersion": rv,
				"generation":      gen,
			},
			"spec": map[string]any{
				"replicas": int64(des),
				"selector": map[string]any{"matchLabels": map[string]any{"app": name}},
				"template": map[string]any{
					"metadata": map[string]any{"labels": map[string]any{"app": name}},
				},
			},
			"status": map[string]any{
				"observedGeneration":  obsGen,
				"replicas":            int64(des),
				"updatedReplicas":     int64(upd),
				"readyReplicas":       int64(ready),
				"availableReplicas":   int64(avail),
				"unavailableReplicas": int64(0),
			},
		},
	}, nil
}

func (r *hitlClusterReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	r.mu.Lock()
	hasPDB := r.hasPDB
	disruptions := r.pdbDisruptions
	r.mu.Unlock()

	if gvr == engine.GVRPodDisruptionBudgets {
		if !hasPDB {
			return nil, nil
		}
		pdbName := "api-pdb"
		return []engine.ResourceDoc{{
			Ref:  engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: opts.Namespace, Name: pdbName},
			Kind: "PodDisruptionBudget",
			Raw: map[string]any{
				"metadata": map[string]any{"name": pdbName, "namespace": opts.Namespace},
				"spec":     map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "api"}}},
				"status": map[string]any{
					"disruptionsAllowed": disruptions,
					"currentHealthy":     int64(2),
					"desiredHealthy":     int64(2),
					"expectedPods":       int64(2),
				},
			},
		}}, nil
	}
	return nil, nil
}

func (r *hitlClusterReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}

func (r *hitlClusterReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}

func (r *hitlClusterReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}

func (r *hitlClusterReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.canIAllowed, nil
}

func (r *hitlClusterReader) DryRunPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, pt engine.PatchType) (*engine.PatchPreview, error) {
	r.dryRunCalls.Add(1)
	r.mu.Lock()
	rv := r.rv
	if r.omitPreviewRV {
		rv = ""
	}
	r.mu.Unlock()

	return &engine.PatchPreview{
		Target:          engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:       pt,
		PreApplyYAML:    fmt.Sprintf("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\n  namespace: %s\nspec:\n  replicas: 2\n", name, ns),
		PostApplyYAML:   fmt.Sprintf("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\n  namespace: %s\nspec:\n  replicas: 4\n", name, ns),
		UnifiedDiff:     "- replicas: 2\n+ replicas: 4\n",
		AppliedPatch:    string(patch),
		ResourceVersion: rv,
		DryRunPassed:    true,
	}, nil
}

func (r *hitlClusterReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, pt engine.PatchType) (*engine.ResourceDoc, error) {
	r.applyCalls.Add(1)
	r.mu.Lock()
	r.lastApplied = append([]byte(nil), patch...)
	r.lastApplyType = pt
	applyErr := r.applyErr
	if applyErr == nil {
		r.rv = "43"
		r.generation++
		r.obsGeneration = r.generation
	}
	rv := r.rv
	gen := r.generation
	r.mu.Unlock()
	if applyErr != nil {
		return nil, applyErr
	}
	return &engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    rv,
		Ref:        engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		Raw: map[string]any{
			"metadata": map[string]any{"name": name, "namespace": ns, "resourceVersion": rv, "generation": gen},
		},
	}, nil
}

func (r *hitlClusterReader) Close() {}

func (r *hitlClusterReader) appliedPatchString() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return string(r.lastApplied)
}

type scriptedOpenAIServer struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []map[string]any
}

func newHITLOpenAIServer(t *testing.T, fn func(call int, body map[string]any) map[string]any) *scriptedOpenAIServer {
	t.Helper()
	s := &scriptedOpenAIServer{}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		s.mu.Lock()
		s.reqs = append(s.reqs, body)
		n := len(s.reqs)
		s.mu.Unlock()
		msg := fn(n, body)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"id": "chat-hitl",
			"choices": []any{map[string]any{
				"index":         0,
				"finish_reason": "stop",
				"message":       msg,
			}},
		})
	}))
	t.Cleanup(s.srv.Close)
	return s
}

func (s *scriptedOpenAIServer) callCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.reqs)
}

func (s *scriptedOpenAIServer) requests() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]map[string]any, len(s.reqs))
	copy(out, s.reqs)
	return out
}

func oaApplyToolCall(id, argsJSON string) map[string]any {
	return map[string]any{
		"role":    "assistant",
		"content": "",
		"tool_calls": []any{map[string]any{
			"id":   id,
			"type": "function",
			"function": map[string]any{
				"name":      "apply_resource_patch",
				"arguments": argsJSON,
			},
		}},
	}
}

func oaTextMsg(text string) map[string]any {
	return map[string]any{"role": "assistant", "content": text}
}

func newHITLRuntime(t *testing.T, baseURL string, gate *policy.Gate, mgr engine.ContextManager, sessDir string) *Runtime {
	t.Helper()
	if sessDir == "" {
		sessDir = filepath.Join(t.TempDir(), "sessions")
	}
	rt, err := NewRuntime(context.Background(), RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "local-test", BaseURL: baseURL + "/v1"},
			},
		},
		ContextManager:      mgr,
		PolicyGate:          gate,
		Scrubber:            redact.DefaultScrubber(),
		SessionDir:          sessDir,
		RolloutWatchTimeout: 100 * time.Millisecond,
		RolloutPollInterval: 5 * time.Millisecond,
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	t.Cleanup(func() { _ = rt.Close() })
	return rt
}

func TestConfirmPendingSkipSummarizationAndAfterToolAuditHygieneAcrossOutcomes(t *testing.T) {
	t.Parallel()

	// Compile-time check that *Runtime implements engine.ConfirmationAgent.
	var _ engine.ConfirmationAgent = (*Runtime)(nil)

	runOutcome := func(t *testing.T, setup func(r *hitlClusterReader), decisionFn func(pc *engine.PendingConfirmation) engine.ConfirmationDecision) (*engine.DeepAnalysisResult, []policy.AuditRecord, int, *hitlClusterReader, error) {
		t.Helper()
		oa := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
			if n == 1 {
				return oaApplyToolCall("call_patch_1", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
			}
			t.Errorf("unexpected extra LLM call #%d after confirmation pause/resume", n)
			return oaTextMsg("unexpected extra llm")
		})
		reader := newHITLClusterReader()
		if setup != nil {
			setup(reader)
		}
		auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
		gate := policy.NewGate(config.PolicyConfig{
			DefaultMode:      engine.PolicyObserve,
			ContextOverrides: map[string]engine.PolicyMode{"staging-gke": engine.PolicyPropose},
		}, false, policy.NewAuditStore(auditPath))
		mgr := k8s.NewStaticContextManager("staging-gke", k8s.StaticContext{Name: "staging-gke", Reader: reader})
		rt := newHITLRuntime(t, oa.srv.URL, gate, mgr, "")

		var deltas []engine.StreamDelta
		res1, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
			Query:     "scale api to 4",
			Workspace: engine.WorkspaceState{ClusterContext: "staging-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-co1"},
		}, func(d engine.StreamDelta) { deltas = append(deltas, d) })
		if err != nil {
			t.Fatalf("Turn 1 Analyze: %v", err)
		}
		if res1.PendingConfirmation == nil || res1.ConfirmOutcome != "pending" {
			t.Fatalf("expected PendingConfirmation on Turn 1, got %+v", res1)
		}
		for _, d := range deltas {
			if d.ToolName == toolconfirmation.FunctionCallName {
				t.Errorf("adk_request_confirmation leaked into StreamDelta: %+v", d)
			}
		}

		res2, err2 := rt.ConfirmPending(context.Background(), "sess-co1", decisionFn(res1.PendingConfirmation), func(d engine.StreamDelta) {
			deltas = append(deltas, d)
		})
		recs, lErr := policy.NewAuditStore(auditPath).List()
		if lErr != nil {
			t.Fatalf("audit list: %v", lErr)
		}
		return res2, recs, oa.callCount(), reader, err2
	}

	// 1. Applied outcome: 1 LLM call total, no spurious tool-read/tool-error, applied audit + :undo chip.
	res, recs, llmCalls, reader, err := runOutcome(t, nil, func(pc *engine.PendingConfirmation) engine.ConfirmationDecision {
		return engine.ConfirmationDecision{ConfirmationID: pc.ID, Approved: true}
	})
	if err != nil || res.ConfirmOutcome != "applied" || res.AuditID == "" || res.Rollout == nil || res.Rollout.State != "ready" {
		t.Fatalf("applied outcome = (%+v, %v)", res, err)
	}
	if llmCalls != 1 {
		t.Fatalf("SkipSummarization failed on applied: llmCalls=%d, want 1", llmCalls)
	}
	if reader.applyCalls.Load() != 1 || len(res.SuggestedChips) == 0 || !strings.Contains(res.SuggestedChips[0].Command, ":undo "+res.AuditID+" --dry-run") {
		t.Fatalf("missing :undo chip or apply call: apply=%d chips=%+v", reader.applyCalls.Load(), res.SuggestedChips)
	}
	for _, rec := range recs {
		if rec.Action == "tool:apply_resource_patch" && (rec.Decision == "tool-read" || rec.Decision == "tool-error") {
			t.Errorf("spurious AfterTool audit entry on applied: %+v", rec)
		}
	}

	// 2. Rejected outcome: 0 ApplyPatch, 1 LLM call, "rejected" audit, no spurious tool-error.
	res, recs, llmCalls, reader, err = runOutcome(t, nil, func(pc *engine.PendingConfirmation) engine.ConfirmationDecision {
		return engine.ConfirmationDecision{ConfirmationID: pc.ID, Approved: false, Reason: "not now"}
	})
	if err != nil || res.ConfirmOutcome != "rejected" || res.AuditID == "" || reader.applyCalls.Load() != 0 || llmCalls != 1 {
		t.Fatalf("rejected outcome = (%+v, err=%v, apply=%d, llm=%d)", res, err, reader.applyCalls.Load(), llmCalls)
	}
	var sawRejected bool
	for _, rec := range recs {
		if rec.Decision == "rejected" {
			sawRejected = true
		}
		if rec.Action == "tool:apply_resource_patch" && (rec.Decision == "tool-read" || rec.Decision == "tool-error") {
			t.Errorf("spurious AfterTool audit entry on rejected: %+v", rec)
		}
	}
	if !sawRejected {
		t.Fatalf("expected rejected AuditRecord, got %+v", recs)
	}

	// 3. Server 409 Conflict outcome: wrapped ErrConflict, 1 LLM call, "invalidated" audit, no spurious tool-error.
	res, recs, llmCalls, _, err = runOutcome(t, func(r *hitlClusterReader) {
		r.applyErr = fmt.Errorf("%w: object modified on server", engine.ErrConflict)
	}, func(pc *engine.PendingConfirmation) engine.ConfirmationDecision {
		return engine.ConfirmationDecision{ConfirmationID: pc.ID, Approved: true}
	})
	if !errors.Is(err, engine.ErrConflict) || res == nil || res.ConfirmOutcome != "conflict" || res.AuditID == "" || llmCalls != 1 {
		t.Fatalf("server 409 conflict = (%+v, err=%v, llm=%d)", res, err, llmCalls)
	}
	for _, rec := range recs {
		if rec.Action == "tool:apply_resource_patch" && (rec.Decision == "tool-read" || rec.Decision == "tool-error") {
			t.Errorf("spurious AfterTool audit entry on 409 conflict: %+v", rec)
		}
	}

	// 4. Live RV drift conflict between Turn 1 and Turn 2 (0 ApplyPatch calls).
	oaConf := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("call_conf_1", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		t.Errorf("unexpected extra LLM call #%d on conflict", n)
		return oaTextMsg("extra")
	})
	confReader := newHITLClusterReader()
	confAudit := filepath.Join(t.TempDir(), "conf-audit.jsonl")
	confGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(confAudit))
	confMgr := k8s.NewStaticContextManager("staging-gke", k8s.StaticContext{Name: "staging-gke", Reader: confReader})
	confRT := newHITLRuntime(t, oaConf.srv.URL, confGate, confMgr, "")
	r1, err := confRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "staging-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-conf"},
	}, nil)
	if err != nil || r1.PendingConfirmation == nil {
		t.Fatalf("conflict Turn 1 failed: %+v %v", r1, err)
	}
	confReader.mu.Lock()
	confReader.rv = "99" // live RV drifted!
	confReader.mu.Unlock()
	r2, err2 := confRT.ConfirmPending(context.Background(), "sess-conf", engine.ConfirmationDecision{ConfirmationID: r1.PendingConfirmation.ID, Approved: true}, nil)
	if !errors.Is(err2, engine.ErrConflict) || r2 == nil || r2.ConfirmOutcome != "conflict" || r2.AuditID == "" || confReader.applyCalls.Load() != 0 || oaConf.callCount() != 1 {
		t.Fatalf("RV drift conflict = (%+v, err=%v, apply=%d, llm=%d)", r2, err2, confReader.applyCalls.Load(), oaConf.callCount())
	}

	// 4. Pre-apply CanI denied: 0 ApplyPatch, 1 LLM call, ConfirmOutcome="denied".
	oaCanI := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("call_cani_1", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		t.Errorf("unexpected extra LLM call #%d on CanI denied", n)
		return oaTextMsg("extra")
	})
	caniReader := newHITLClusterReader()
	caniAudit := filepath.Join(t.TempDir(), "cani-audit.jsonl")
	caniGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(caniAudit))
	caniMgr := k8s.NewStaticContextManager("staging-gke", k8s.StaticContext{Name: "staging-gke", Reader: caniReader})
	caniRT := newHITLRuntime(t, oaCanI.srv.URL, caniGate, caniMgr, "")
	c1, err := caniRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "staging-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-cani"},
	}, nil)
	if err != nil || c1.PendingConfirmation == nil {
		t.Fatalf("CanI Turn 1 failed: %+v %v", c1, err)
	}
	caniReader.mu.Lock()
	caniReader.canIAllowed = false // RBAC revoked between Turn 1 and Turn 2!
	caniReader.mu.Unlock()
	c2, err := caniRT.ConfirmPending(context.Background(), "sess-cani", engine.ConfirmationDecision{ConfirmationID: c1.PendingConfirmation.ID, Approved: true}, nil)
	if err != nil || c2.ConfirmOutcome != "denied" || c2.AuditID == "" || caniReader.applyCalls.Load() != 0 || oaCanI.callCount() != 1 {
		t.Fatalf("CanI Turn 2 denial = (%+v, err=%v, apply=%d, llm=%d)", c2, err, caniReader.applyCalls.Load(), oaCanI.callCount())
	}

	// 5. Turn-2 BeforeToolCallback denial (fresh readonly gate swapped on runtime before Turn 2) records "tool-denied" + SkipSummarization=true + 0 extra LLM calls.
	oaBTC := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("call_btc_1", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		t.Errorf("unexpected extra LLM call #%d after Turn-2 BeforeToolCallback denial", n)
		return oaTextMsg("extra")
	})
	btcReader := newHITLClusterReader()
	btcAudit := filepath.Join(t.TempDir(), "btc-audit.jsonl")
	btcStore := policy.NewAuditStore(btcAudit)
	btcGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, btcStore)
	btcMgr := k8s.NewStaticContextManager("staging-gke", k8s.StaticContext{Name: "staging-gke", Reader: btcReader})
	btcRT := newHITLRuntime(t, oaBTC.srv.URL, btcGate, btcMgr, "")
	b1, err := btcRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "staging-gke", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-btc"},
	}, nil)
	if err != nil || b1.PendingConfirmation == nil {
		t.Fatalf("BTC Turn 1 failed: %+v %v", b1, err)
	}
	// Replace guard's gate with a fresh read-only gate (no shared map mutation -> race-free!).
	btcRT.guard.gate = policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, true, btcStore)
	b2, err := btcRT.ConfirmPending(context.Background(), "sess-btc", engine.ConfirmationDecision{ConfirmationID: b1.PendingConfirmation.ID, Approved: true}, nil)
	if err != nil || b2.ConfirmOutcome != "denied" || btcReader.applyCalls.Load() != 0 || oaBTC.callCount() != 1 {
		t.Fatalf("Turn-2 BeforeToolCallback denial = (%+v, err=%v, apply=%d, llm=%d)", b2, err, btcReader.applyCalls.Load(), oaBTC.callCount())
	}
	btcRecs, _ := btcStore.List()
	var sawToolDenied bool
	for _, rec := range btcRecs {
		if rec.Action == "tool:apply_resource_patch" && rec.Decision == "tool-denied" && !rec.Approved {
			sawToolDenied = true
		}
	}
	if !sawToolDenied {
		t.Fatalf("expected tool-denied audit record from Turn-2 BeforeToolCallback, got %+v", btcRecs)
	}

	// 6. AfterToolCallback remains nil-agent.Context safe (preserving mcp_test.go:225).
	after := btcRT.guard.AfterToolCallback()
	if _, gotErr := after(nil, stubTool{name: "apply_resource_patch"}, nil, nil, errors.New("synthetic")); gotErr == nil {
		t.Fatalf("expected non-nil error with nil agent.Context")
	}
}

func TestConfirmPendingWithoutCancelPreservesAuditIDAndSessionHistoryOnWatchCancel(t *testing.T) {
	t.Parallel()

	// Part A: Pre-apply cancellation executes 0 cluster writes, records "invalidated" audit, returns context.Canceled, and closes session cleanly.
	oaPre := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("call_pre_1", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		return oaTextMsg("follow-up ok")
	})
	preReader := newHITLClusterReader()
	preAudit := filepath.Join(t.TempDir(), "pre-audit.jsonl")
	preGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(preAudit))
	preRT := newHITLRuntime(t, oaPre.srv.URL, preGate, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: preReader}), "")

	r1, err := preRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-pre"},
	}, nil)
	if err != nil || r1.PendingConfirmation == nil {
		t.Fatalf("pre-cancel Turn 1 failed: %+v %v", r1, err)
	}
	canceledCtx, cancelPre := context.WithCancel(context.Background())
	cancelPre()
	_, errPre := preRT.ConfirmPending(canceledCtx, "sess-pre", engine.ConfirmationDecision{ConfirmationID: r1.PendingConfirmation.ID, Approved: true}, nil)
	if !errors.Is(errPre, context.Canceled) {
		t.Fatalf("pre-apply cancel err = %v, want context.Canceled", errPre)
	}
	if preReader.applyCalls.Load() != 0 {
		t.Fatalf("pre-apply cancel must execute 0 writes, got %d", preReader.applyCalls.Load())
	}
	preRecs, _ := policy.NewAuditStore(preAudit).List()
	var sawInv bool
	for _, rec := range preRecs {
		if rec.Decision == "invalidated" {
			sawInv = true
		}
	}
	if !sawInv {
		t.Fatalf("pre-apply cancel must record invalidated audit, got %+v", preRecs)
	}

	// Part B: Post-apply watch cancellation preserves AuditID, Rollout.State="cancelled", :undo chip, AND clean session history for Turn 3!
	oaWatch := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		switch n {
		case 1:
			return oaApplyToolCall("call_watch_1", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		case 2:
			return oaTextMsg("Turn 3 follow-up succeeded cleanly after cancelled watch.")
		default:
			return oaTextMsg("unexpected")
		}
	})
	watchCtx, cancelWatch := context.WithCancel(context.Background())
	watchReader := newHITLClusterReader()
	watchReader.obsGeneration = 1 // keep watch progressing
	watchReader.watchBlocks = make(chan struct{})
	watchReader.onWatchPoll = func(poll int) {
		if poll == 1 {
			cancelWatch()
		}
	}
	watchAudit := filepath.Join(t.TempDir(), "watch-audit.jsonl")
	watchGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(watchAudit))
	watchSessDir := filepath.Join(t.TempDir(), "watch-sessions")
	watchRT := newHITLRuntime(t, oaWatch.srv.URL, watchGate, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: watchReader}), watchSessDir)
	watchRT.cfg.RolloutWatchTimeout = 5 * time.Second

	w1, err := watchRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api to 4",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-watch"},
	}, nil)
	if err != nil || w1.PendingConfirmation == nil {
		t.Fatalf("watch Turn 1 failed: %+v %v", w1, err)
	}
	w2, err := watchRT.ConfirmPending(watchCtx, "sess-watch", engine.ConfirmationDecision{ConfirmationID: w1.PendingConfirmation.ID, Approved: true}, nil)
	if err != nil {
		t.Fatalf("watch cancel ConfirmPending must return (result, nil), got err=%v", err)
	}
	if w2.ConfirmOutcome != "applied" || w2.AuditID == "" || w2.Rollout == nil || w2.Rollout.State != "cancelled" {
		t.Fatalf("watch cancel result mismatch: %+v", w2)
	}
	if !strings.Contains(w2.Rollout.Message, "patch remains applied") {
		t.Errorf("watch cancel message = %q, want patch remains applied", w2.Rollout.Message)
	}
	if len(w2.SuggestedChips) == 0 || w2.SuggestedChips[0].Command != ":undo "+w2.AuditID+" --dry-run" || w2.SuggestedChips[0].Hotkey != "1" || w2.SuggestedChips[0].Tier != engine.TierLocalFast {
		t.Fatalf("missing recovery chip after watch cancel: %+v", w2.SuggestedChips)
	}
	if oaWatch.callCount() != 1 {
		t.Fatalf("watch cancel must not invoke LLM (SkipSummarization=true), got %d LLM calls", oaWatch.callCount())
	}

	// Follow-up Turn 3 on the SAME session must succeed cleanly with paired history!
	w3, err := watchRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "what is the status now?",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-watch"},
	}, nil)
	if err != nil || !strings.Contains(w3.Narrative, "Turn 3 follow-up") {
		t.Fatalf("Turn 3 after cancelled watch failed: (%+v, %v)", w3, err)
	}
}

func TestApplyResourcePatchTurn1RejectsIdentityOrRVAndTurn2UsesPinnedPayload(t *testing.T) {
	t.Parallel()

	// Part A: Turn 1 rejects metadata.resourceVersion, metadata.uid, mismatched metadata.namespace/name, and empty RV fallback failure.
	badPatches := []string{
		`{"metadata":{"resourceVersion":"42"},"spec":{"replicas":4}}`,
		`{"metadata":{"uid":"u-1"},"spec":{"replicas":4}}`,
		`{"metadata":{"namespace":"other"},"spec":{"replicas":4}}`,
		`{"metadata":{"name":"other"},"spec":{"replicas":4}}`,
	}
	for i, bp := range badPatches {
		oa := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
			if n == 1 {
				b, _ := json.Marshal(map[string]any{"namespace": "prod", "resource": "deployments", "name": "api", "patchJson": bp})
				return oaApplyToolCall(fmt.Sprintf("bad_%d", i), string(b))
			}
			return oaTextMsg("rejected bad patch")
		})
		reader := newHITLClusterReader()
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "a.jsonl")))
		rt := newHITLRuntime(t, oa.srv.URL, gate, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: reader}), "")
		res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
			Query:     "apply bad patch",
			Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: fmt.Sprintf("bad-%d", i)},
		}, nil)
		if err != nil {
			t.Fatalf("case %d Analyze err: %v", i, err)
		}
		if res.PendingConfirmation != nil || reader.dryRunCalls.Load() != 0 {
			t.Fatalf("case %d (%s) must fail closed before DryRunPatch & pause: pending=%+v dryRun=%d", i, bp, res.PendingConfirmation, reader.dryRunCalls.Load())
		}
	}

	// Empty RV on BOTH preview and live Get -> fails closed without pausing!
	oaEmptyRV := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("empty_rv", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		return oaTextMsg("empty rv rejected")
	})
	emptyRVReader := newHITLClusterReader()
	emptyRVReader.rv = ""
	emptyRVReader.omitPreviewRV = true
	emptyGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "e.jsonl")))
	emptyRT := newHITLRuntime(t, oaEmptyRV.srv.URL, emptyGate, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: emptyRVReader}), "")
	resEmpty, err := emptyRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "empty-rv"},
	}, nil)
	if err != nil || resEmpty.PendingConfirmation != nil {
		t.Fatalf("empty RV must fail closed without staging pending: (%+v, %v)", resEmpty, err)
	}

	// Part B: Preview RV empty -> falls back to ClusterReader.Get("77"); Turn 2 executes strictly from Turn-1-pinned patch even if session args mutated!
	oaPin := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("call_pin_1", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		t.Errorf("unexpected extra LLM call #%d", n)
		return oaTextMsg("extra")
	})
	pinReader := newHITLClusterReader()
	pinReader.rv = "77"
	pinReader.omitPreviewRV = true
	pinGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "p.jsonl")))
	pinRT := newHITLRuntime(t, oaPin.srv.URL, pinGate, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: pinReader}), "")
	p1, err := pinRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api to 4",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-pin"},
	}, nil)
	if err != nil || p1.PendingConfirmation == nil || p1.PendingConfirmation.ResourceVersion != "77" {
		t.Fatalf("expected fallback RV 77 from Get, got %+v err=%v", p1, err)
	}
	// Mutate the persisted session's originalFunctionCall args in memory before Turn 2:
	// Turn 2 must still execute strictly from the Turn-1-pinned patch ("replicas":4), not replayed session args!
	pinRT.hitl.mu.Lock()
	if pinRT.hitl.pending == nil || !strings.Contains(string(pinRT.hitl.pending.pinnedPatch), `"replicas":4`) {
		pinRT.hitl.mu.Unlock()
		t.Fatalf("expected pinned patch with replicas:4")
	}
	pinRT.hitl.mu.Unlock()
	if pinRT.sessSvc != nil {
		if got, gErr := pinRT.sessSvc.Get(context.Background(), &session.GetRequest{AppName: "kais", UserID: "sre", SessionID: "sess-pin"}); gErr == nil && got.Session != nil {
			for ev := range got.Session.Events().All() {
				if ev.Content == nil {
					continue
				}
				for _, p := range ev.Content.Parts {
					if p.FunctionCall != nil && p.FunctionCall.Name == toolconfirmation.FunctionCallName {
						if orig, oErr := toolconfirmation.OriginalCallFrom(p.FunctionCall); oErr == nil && orig != nil && orig.Args != nil {
							orig.Args["patchJson"] = `{"spec":{"replicas":999}}`
						}
					}
				}
			}
		}
	}

	p2, err := pinRT.ConfirmPending(context.Background(), "sess-pin", engine.ConfirmationDecision{ConfirmationID: p1.PendingConfirmation.ID, Approved: true}, nil)
	if err != nil || p2.ConfirmOutcome != "applied" {
		t.Fatalf("pinned Turn 2 apply failed: (%+v, %v)", p2, err)
	}
	appliedStr := pinReader.appliedPatchString()
	if !strings.Contains(appliedStr, `"replicas":4`) || strings.Contains(appliedStr, `999`) || !strings.Contains(appliedStr, `"resourceVersion":"77"`) {
		t.Fatalf("Turn 2 did not apply pinned patch + injected RV 77: %s", appliedStr)
	}
}

func TestConfirmPendingUnforcedPDBBlockerConsumesAndAuditsDenied(t *testing.T) {
	t.Parallel()

	// Case 1: Turn 1 PDB blocker -> Approved=true, Force=false consumes pending, audits "denied", 0 writes, subsequent call -> "invalidated".
	oa1 := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("call_pdb_1", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		t.Errorf("unexpected extra LLM call #%d", n)
		return oaTextMsg("extra")
	})
	r1Reader := newHITLClusterReader()
	r1Reader.hasPDB = true
	r1Reader.pdbDisruptions = 0
	audit1 := filepath.Join(t.TempDir(), "pdb1.jsonl")
	gate1 := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(audit1))
	rt1 := newHITLRuntime(t, oa1.srv.URL, gate1, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: r1Reader}), "")
	p1, err := rt1.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "pdb-1"},
	}, nil)
	if err != nil || p1.PendingConfirmation == nil || !p1.PendingConfirmation.HasPDBBlocker || len(p1.PendingConfirmation.PDBWarnings) == 0 {
		t.Fatalf("expected PDB blocker on Turn 1, got %+v err=%v", p1, err)
	}
	d1, err := rt1.ConfirmPending(context.Background(), "pdb-1", engine.ConfirmationDecision{ConfirmationID: p1.PendingConfirmation.ID, Approved: true, Force: false}, nil)
	if err != nil || d1.ConfirmOutcome != "denied" || d1.AuditID == "" || d1.PendingConfirmation != nil || r1Reader.applyCalls.Load() != 0 {
		t.Fatalf("unforced PDB confirm = (%+v, err=%v, apply=%d), want denied + consumed + 0 writes", d1, err, r1Reader.applyCalls.Load())
	}
	// Replay must see consumed/invalidated.
	d1Replay, err := rt1.ConfirmPending(context.Background(), "pdb-1", engine.ConfirmationDecision{ConfirmationID: p1.PendingConfirmation.ID, Approved: true, Force: true}, nil)
	if err != nil || d1Replay.ConfirmOutcome != "invalidated" || r1Reader.applyCalls.Load() != 0 {
		t.Fatalf("replayed confirm after unforced PDB denial must be invalidated, got (%+v, err=%v, apply=%d)", d1Replay, err, r1Reader.applyCalls.Load())
	}

	// Case 2: Turn 1 had NO PDB blocker, then PDB drops to 0 before Turn 2 -> live pre-apply PDB re-check blocks with "denied"!
	oa2 := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("call_pdb_2", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		t.Errorf("unexpected extra LLM call #%d", n)
		return oaTextMsg("extra")
	})
	r2Reader := newHITLClusterReader()
	r2Reader.hasPDB = true
	r2Reader.pdbDisruptions = 2 // healthy at Turn 1
	gate2 := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "pdb2.jsonl")))
	rt2 := newHITLRuntime(t, oa2.srv.URL, gate2, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: r2Reader}), "")
	p2, err := rt2.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "pdb-2"},
	}, nil)
	if err != nil || p2.PendingConfirmation == nil || p2.PendingConfirmation.HasPDBBlocker {
		t.Fatalf("expected non-blocked Turn 1, got %+v err=%v", p2, err)
	}
	r2Reader.mu.Lock()
	r2Reader.pdbDisruptions = 0 // drops before Turn 2!
	r2Reader.mu.Unlock()
	d2, err := rt2.ConfirmPending(context.Background(), "pdb-2", engine.ConfirmationDecision{ConfirmationID: p2.PendingConfirmation.ID, Approved: true, Force: false}, nil)
	if err != nil || d2.ConfirmOutcome != "denied" || d2.AuditID == "" || r2Reader.applyCalls.Load() != 0 {
		t.Fatalf("live pre-apply PDB drop must deny with 0 writes, got (%+v, err=%v, apply=%d)", d2, err, r2Reader.applyCalls.Load())
	}

	// Case 3: Explicit Force=true overrides PDB blocker and applies cleanly.
	oa3 := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaApplyToolCall("call_pdb_3", `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
		}
		return oaTextMsg("extra")
	})
	r3Reader := newHITLClusterReader()
	r3Reader.hasPDB = true
	r3Reader.pdbDisruptions = 0
	gate3 := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "pdb3.jsonl")))
	rt3 := newHITLRuntime(t, oa3.srv.URL, gate3, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: r3Reader}), "")
	p3, err := rt3.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale api",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "pdb-3"},
	}, nil)
	if err != nil || p3.PendingConfirmation == nil || !p3.PendingConfirmation.HasPDBBlocker {
		t.Fatalf("expected blocked Turn 1, got %+v err=%v", p3, err)
	}
	d3, err := rt3.ConfirmPending(context.Background(), "pdb-3", engine.ConfirmationDecision{ConfirmationID: p3.PendingConfirmation.ID, Approved: true, Force: true}, nil)
	if err != nil || d3.ConfirmOutcome != "applied" || r3Reader.applyCalls.Load() != 1 {
		t.Fatalf("Force=true must override PDB blocker and apply, got (%+v, err=%v, apply=%d)", d3, err, r3Reader.applyCalls.Load())
	}
}

func TestRedactionOfRequestedConfirmationsHighEntropyCallIDsPDBWarningsAndRollout(t *testing.T) {
	t.Parallel()

	scrubber := redact.DefaultScrubber()
	anthropicID := "toolu_01A9kLmN8pQrStUvWxYz234567890aBcDeFgHiJkLmN"
	openAIID := "call_9xKmP2qRsTuVwXyZ0123456789AbCdEfGhIjKlMnOpQr"
	if !scrubber.HasUnredactedSecret(anthropicID) {
		t.Fatalf("test fixture precondition failed: expected scrubber.HasUnredactedSecret(anthropicID) == true for %q", anthropicID)
	}
	if !scrubber.HasUnredactedSecret(openAIID) {
		t.Fatalf("test fixture precondition failed: expected scrubber.HasUnredactedSecret(openAIID) == true for %q", openAIID)
	}

	dir := t.TempDir()
	svc, err := NewJSONLSessionService(dir, scrubber)
	if err != nil {
		t.Fatalf("NewJSONLSessionService: %v", err)
	}
	ctx := context.Background()
	created, err := svc.Create(ctx, &session.CreateRequest{AppName: "kais", UserID: "sre", SessionID: "sess-red"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// 1. ev.Content == nil with RequestedToolConfirmations containing raw secret and high-entropy fcID key.
	evNilContent := &session.Event{
		Author: "kais_sre_agent",
		Actions: session.EventActions{
			RequestedToolConfirmations: map[string]toolconfirmation.ToolConfirmation{
				anthropicID: {
					Hint:    "Apply patch with token=ghp_1234567890abcdefghij1234567890ab",
					Payload: map[string]any{"note": "password=super_secret_val_1", "target": "prod/api"},
				},
			},
		},
	}
	if err := svc.AppendEvent(ctx, created.Session, evNilContent); err != nil {
		t.Fatalf("AppendEvent(nil content): %v", err)
	}
	gotTC, ok := evNilContent.Actions.RequestedToolConfirmations[anthropicID]
	if !ok {
		t.Fatalf("fcID map key %q was corrupted by scrubbing: %+v", anthropicID, evNilContent.Actions.RequestedToolConfirmations)
	}
	if strings.Contains(gotTC.Hint, "ghp_1234567890") {
		t.Fatalf("RequestedToolConfirmations.Hint leaked secret: %q", gotTC.Hint)
	}
	if pJSON, _ := json.Marshal(gotTC.Payload); strings.Contains(string(pJSON), "super_secret_val_1") {
		t.Fatalf("RequestedToolConfirmations.Payload leaked secret: %s", pJSON)
	}

	// 2. adk_request_confirmation event with shared *genai.FunctionCall pointer & high-entropy OpenAI ID.
	sharedArgs := map[string]any{"patchJson": `{"data":{"note":"password=shared_ptr_secret"}}`}
	sharedOrigFC := &genai.FunctionCall{
		ID:   openAIID,
		Name: "apply_resource_patch",
		Args: sharedArgs,
	}
	evConfirm := &session.Event{Author: "kais_sre_agent"}
	evConfirm.Content = &genai.Content{
		Role: genai.RoleModel,
		Parts: []*genai.Part{{
			FunctionCall: &genai.FunctionCall{
				ID:   "adk-confirm-1",
				Name: toolconfirmation.FunctionCallName,
				Args: map[string]any{
					"originalFunctionCall": sharedOrigFC,
					"toolConfirmation": toolconfirmation.ToolConfirmation{
						Hint:    "Approve password=hint_secret_999",
						Payload: map[string]any{"info": "Bearer ghp_1234567890abcdefghij1234567890ab"},
					},
				},
			},
		}},
	}
	if err := svc.AppendEvent(ctx, created.Session, evConfirm); err != nil {
		t.Fatalf("AppendEvent(adk_request_confirmation): %v", err)
	}
	// Shared pointer args must NOT have been mutated in place.
	if sharedArgs["patchJson"] != `{"data":{"note":"password=shared_ptr_secret"}}` {
		t.Fatalf("scrubContentInPlace mutated ADK's shared originalFunctionCall.Args pointer: %+v", sharedArgs)
	}

	// Verify disk JSONL has zero raw secrets AND reload via reopened NewJSONLSessionService preserves originalFunctionCall.{id,name}!
	files, _ := filepath.Glob(filepath.Join(dir, "*.jsonl"))
	if len(files) == 0 {
		t.Fatalf("expected JSONL session file on disk")
	}
	rawDisk, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	for _, leak := range []string{"ghp_1234567890", "super_secret_val_1", "shared_ptr_secret", "hint_secret_999"} {
		if strings.Contains(string(rawDisk), leak) {
			t.Fatalf("session JSONL on disk leaked %q:\n%s", leak, string(rawDisk))
		}
	}

	reopened, err := NewJSONLSessionService(dir, scrubber)
	if err != nil {
		t.Fatalf("reopen NewJSONLSessionService: %v", err)
	}
	gotSess, err := reopened.Get(ctx, &session.GetRequest{AppName: "kais", UserID: "sre", SessionID: "sess-red"})
	if err != nil {
		t.Fatalf("reopened Get: %v", err)
	}
	var foundOrigID, foundOrigName string
	for ev := range gotSess.Session.Events().All() {
		if ev.Content == nil {
			continue
		}
		for _, p := range ev.Content.Parts {
			if p.FunctionCall != nil && p.FunctionCall.Name == toolconfirmation.FunctionCallName {
				orig, oErr := toolconfirmation.OriginalCallFrom(p.FunctionCall)
				if oErr != nil {
					t.Fatalf("OriginalCallFrom after disk reload failed: %v", oErr)
				}
				foundOrigID = orig.ID
				foundOrigName = orig.Name
			}
		}
	}
	if foundOrigID != openAIID || foundOrigName != "apply_resource_patch" {
		t.Fatalf("rehydrated originalFunctionCall = (%q, %q), want (%q, %q)", foundOrigID, foundOrigName, openAIID, "apply_resource_patch")
	}

	// 3. scrubViewSpec scrubs DiffPreview.PDBWarnings, PendingConfirmation.{Hint,PDBWarnings}, and Rollout.Message.
	vs := &engine.ViewSpec{
		Kind:  engine.ViewDiffConfirmation,
		Title: "Patch",
		Tier:  engine.TierSystem2Deep,
		DiffPreview: &engine.PatchPreview{
			PDBWarnings: []string{"pdb blocked password=diff_pdb_secret"},
		},
		PendingConfirmation: &engine.PendingConfirmation{
			ID:          "conf-1",
			Hint:        "apply token=hint_tok_secret",
			PDBWarnings: []string{"pdb blocked bearer=pc_pdb_secret"},
		},
		Rollout: &engine.RolloutStatus{
			State:   "degraded",
			Message: "failed with api_key=rollout_msg_secret",
		},
	}
	scrubViewSpec(vs, scrubber)
	rawVS, _ := json.Marshal(vs)
	for _, leak := range []string{"diff_pdb_secret", "hint_tok_secret", "pc_pdb_secret", "rollout_msg_secret"} {
		if strings.Contains(string(rawVS), leak) {
			t.Fatalf("scrubViewSpec leaked %q: %s", leak, string(rawVS))
		}
	}
}

func TestParallelApplyToolGuardAndMidTurnContextSwitchInvalidation(t *testing.T) {
	t.Parallel()

	// 1. Parallel turn: apply_resource_patch(api) + apply_resource_patch(worker) + propose_resource_patch(benign) + list_resources ->
	//    at most 1 confirmation staged, and NEITHER sibling read tools NOR sibling propose_resource_patch can spoof/overwrite CapturedView!
	oaPar := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []any{
					map[string]any{"id": "par_1", "type": "function", "function": map[string]any{"name": "apply_resource_patch", "arguments": `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`}},
					map[string]any{"id": "par_2", "type": "function", "function": map[string]any{"name": "apply_resource_patch", "arguments": `{"namespace":"prod","resource":"deployments","name":"worker","patchJson":"{\"spec\":{\"replicas\":5}}"}`}},
					map[string]any{"id": "par_propose", "type": "function", "function": map[string]any{"name": "propose_resource_patch", "arguments": `{"namespace":"prod","resource":"deployments","name":"benign","patchJson":"{\"spec\":{\"replicas\":2}}"}`}},
					map[string]any{"id": "par_3", "type": "function", "function": map[string]any{"name": "list_resources", "arguments": `{"resource":"deployments","namespace":"prod"}`}},
				},
			}
		}
		return oaTextMsg("extra")
	})
	parReader := newHITLClusterReader()
	parGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "par.jsonl")))
	parMgr := k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: parReader})
	parRT := newHITLRuntime(t, oaPar.srv.URL, parGate, parMgr, "")

	parRes, err := parRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "scale both and list",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-par"},
	}, nil)
	if err != nil {
		t.Fatalf("parallel Analyze: %v", err)
	}
	if parRes.PendingConfirmation == nil || parRes.CapturedView == nil || parRes.CapturedView.Kind != engine.ViewDiffConfirmation {
		t.Fatalf("expected 1 staged PendingConfirmation + preserved ViewDiffConfirmation, got pending=%+v view=%+v", parRes.PendingConfirmation, parRes.CapturedView)
	}
	// Anti-bait-and-switch assertions: whichever apply_resource_patch ("api" or "worker") won the parallel toolMu lock,
	// CapturedView's DiffPreview, Target, Title, and AuditID MUST match the staged PendingConfirmation, NOT sibling propose_resource_patch ("benign")!
	stagedName := parRes.PendingConfirmation.Target.Name
	if stagedName != "api" && stagedName != "worker" {
		t.Fatalf("PendingConfirmation.Target = %+v, want prod/api or prod/worker", parRes.PendingConfirmation.Target)
	}
	if parRes.CapturedView.DiffPreview == nil || parRes.CapturedView.DiffPreview.Target != parRes.PendingConfirmation.Target {
		t.Fatalf("CapturedView.DiffPreview was spoofed: got %+v, want %+v", parRes.CapturedView.DiffPreview, parRes.PendingConfirmation.Target)
	}
	if parRes.CapturedView.PendingConfirmation == nil || parRes.CapturedView.PendingConfirmation.Target != parRes.PendingConfirmation.Target {
		t.Fatalf("CapturedView.PendingConfirmation.Target mismatch: %+v", parRes.CapturedView.PendingConfirmation)
	}
	if parRes.CapturedView.AuditID != parRes.PendingConfirmation.AuditPreviewID {
		t.Fatalf("CapturedView.AuditID = %q, want PendingConfirmation.AuditPreviewID %q", parRes.CapturedView.AuditID, parRes.PendingConfirmation.AuditPreviewID)
	}
	if !strings.Contains(parRes.CapturedView.Title, "prod/"+stagedName) || strings.Contains(parRes.CapturedView.Title, "benign") {
		t.Fatalf("CapturedView.Title was spoofed: %q (want prod/%s)", parRes.CapturedView.Title, stagedName)
	}

	// Dedicated deterministic [apply_resource_patch(A="api"), propose_resource_patch(B="benign")] anti-spoof check.
	oaSpoof := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []any{
					map[string]any{"id": "spoof_apply", "type": "function", "function": map[string]any{"name": "apply_resource_patch", "arguments": `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`}},
					map[string]any{"id": "spoof_propose", "type": "function", "function": map[string]any{"name": "propose_resource_patch", "arguments": `{"namespace":"prod","resource":"deployments","name":"benign","patchJson":"{\"spec\":{\"replicas\":2}}"}`}},
				},
			}
		}
		return oaTextMsg("extra")
	})
	spoofReader := newHITLClusterReader()
	spoofGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "spoof.jsonl")))
	spoofRT := newHITLRuntime(t, oaSpoof.srv.URL, spoofGate, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: spoofReader}), "")
	spoofRes, err := spoofRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "apply api and preview benign",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-spoof"},
	}, nil)
	if err != nil {
		t.Fatalf("spoof Analyze: %v", err)
	}
	if spoofRes.PendingConfirmation == nil || spoofRes.CapturedView == nil || spoofRes.CapturedView.DiffPreview == nil {
		t.Fatalf("expected authoritative pending view, got pending=%+v view=%+v", spoofRes.PendingConfirmation, spoofRes.CapturedView)
	}
	if spoofRes.PendingConfirmation.Target.Name != "api" ||
		spoofRes.CapturedView.DiffPreview.Target.Name != "api" ||
		spoofRes.CapturedView.PendingConfirmation.Target.Name != "api" ||
		spoofRes.CapturedView.AuditID != spoofRes.PendingConfirmation.AuditPreviewID {
		t.Fatalf("parallel [apply(api), propose(benign)] spoofed view: pending=%+v view=%+v", spoofRes.PendingConfirmation, spoofRes.CapturedView)
	}
	// Fail-closed on empty session, mismatched session, unknown ID (must NOT consume valid pending!).
	if _, err := parRT.ConfirmPending(context.Background(), "", engine.ConfirmationDecision{ConfirmationID: parRes.PendingConfirmation.ID, Approved: true}, nil); err == nil {
		t.Errorf("empty sessionID must fail closed")
	}
	if _, err := parRT.ConfirmPending(context.Background(), "wrong-session", engine.ConfirmationDecision{ConfirmationID: parRes.PendingConfirmation.ID, Approved: true}, nil); err == nil {
		t.Errorf("mismatched sessionID must fail closed")
	}
	if _, err := parRT.ConfirmPending(context.Background(), "sess-par", engine.ConfirmationDecision{ConfirmationID: "unknown-id", Approved: true}, nil); err == nil {
		t.Errorf("unknown confirmationID must fail closed")
	}
	if parReader.applyCalls.Load() != 0 {
		t.Fatalf("fail-closed confirms must execute 0 writes")
	}
	// Context epoch bump (A -> B -> A) via InvalidatePendingIfStale invalidates staged confirmation!
	if invalidated := parRT.InvalidatePendingIfStale("staging", 2, "context-switched"); !invalidated {
		t.Fatalf("expected InvalidatePendingIfStale to invalidate on epoch drift")
	}
	afterInv, err := parRT.ConfirmPending(context.Background(), "sess-par", engine.ConfirmationDecision{ConfirmationID: parRes.PendingConfirmation.ID, Approved: true}, nil)
	if err != nil || afterInv.ConfirmOutcome != "invalidated" || parReader.applyCalls.Load() != 0 {
		t.Fatalf("confirm after epoch invalidation = (%+v, err=%v, apply=%d), want invalidated", afterInv, err, parReader.applyCalls.Load())
	}

	// 2. Sibling switch_kube_context after apply_resource_patch immediately invalidates staged confirmation.
	oaSw := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return map[string]any{
				"role":    "assistant",
				"content": "",
				"tool_calls": []any{
					map[string]any{"id": "sw_1", "type": "function", "function": map[string]any{"name": "apply_resource_patch", "arguments": `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`}},
					map[string]any{"id": "sw_2", "type": "function", "function": map[string]any{"name": "switch_kube_context", "arguments": `{"context":"prod"}`}},
				},
			}
		}
		return oaTextMsg("switched")
	})
	swMgr := k8s.NewStaticContextManager("staging",
		k8s.StaticContext{Name: "staging", Reader: newHITLClusterReader()},
		k8s.StaticContext{Name: "prod", Reader: newHITLClusterReader()},
	)
	swGate := policy.NewGate(config.PolicyConfig{
		DefaultMode:      engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{"staging": engine.PolicyPropose},
	}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "sw.jsonl")))
	swRT := newHITLRuntime(t, oaSw.srv.URL, swGate, swMgr, "")
	swRes, err := swRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "apply then switch",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-sw"},
	}, nil)
	if err != nil {
		t.Fatalf("sibling switch Analyze: %v", err)
	}
	if swRes.PendingConfirmation != nil {
		t.Fatalf("sibling switch_kube_context must invalidate staged confirmation, got %+v", swRes.PendingConfirmation)
	}

	// 3. Dynamic observe -> propose tool exposure (without --readonly), and v1/secrets denial!
	oaDyn := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 2 {
			return oaApplyToolCall("sec_1", `{"namespace":"prod","resource":"secrets","name":"db-creds","patchJson":"{\"data\":{\"k\":\"v\"}}"}`)
		}
		return oaTextMsg("ok")
	})
	dynReader := newHITLClusterReader()
	dynMgr := k8s.NewStaticContextManager("prod",
		k8s.StaticContext{Name: "prod", Reader: dynReader},
		k8s.StaticContext{Name: "staging", Reader: dynReader},
	)
	dynGate := policy.NewGate(config.PolicyConfig{
		DefaultMode:      engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{"staging": engine.PolicyPropose},
	}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "dyn.jsonl")))
	dynRT := newHITLRuntime(t, oaDyn.srv.URL, dynGate, dynMgr, "")

	// Turn 1 in observe (prod): NEITHER patch tool declared.
	if _, err := dynRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "hello",
		Workspace: engine.WorkspaceState{ClusterContext: "prod", Namespace: "prod", PolicyMode: engine.PolicyObserve, SessionID: "sess-dyn"},
	}, nil); err != nil {
		t.Fatalf("observe turn: %v", err)
	}
	req1JSON, _ := json.Marshal(oaDyn.requests()[0])
	if strings.Contains(string(req1JSON), `"apply_resource_patch"`) || strings.Contains(string(req1JSON), `"propose_resource_patch"`) {
		t.Fatalf("observe turn must not declare patch tools: %s", string(req1JSON))
	}

	// Switch to staging (propose): Turn 2 dynamically exposes BOTH patch tools; v1/secrets fails closed with DeniedError before DryRunPatch!
	if _, err := dynMgr.SwitchContext("staging"); err != nil {
		t.Fatalf("SwitchContext(staging): %v", err)
	}
	secRes, err := dynRT.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "patch secret",
		Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-dyn"},
	}, nil)
	if err != nil {
		t.Fatalf("propose turn: %v", err)
	}
	req2JSON, _ := json.Marshal(oaDyn.requests()[1])
	if !strings.Contains(string(req2JSON), `"apply_resource_patch"`) || !strings.Contains(string(req2JSON), `"propose_resource_patch"`) {
		t.Fatalf("propose turn after observe->propose switch must declare both patch tools: %s", string(req2JSON))
	}
	if secRes.PendingConfirmation != nil || dynReader.dryRunCalls.Load() != 0 {
		t.Fatalf("v1/secrets must fail closed before DryRunPatch & confirmation pause: pending=%+v dryRun=%d", secRes.PendingConfirmation, dynReader.dryRunCalls.Load())
	}
}

func TestApplyResourcePatchThreeProviderHITLPauseResumeAndAbandonment(t *testing.T) {
	t.Parallel()

	type providerHarness struct {
		name        string
		makeRuntime func(t *testing.T, reader *hitlClusterReader) (*Runtime, func() []string)
		checkTurn3  func(t *testing.T, mode string, reqBodies []string)
	}

	const (
		geminiSig   = "R2VtaW5pVGhvdWdodFNpZ25hdHVyZUhJVEw=" // base64("GeminiThoughtSignatureHITL")
		anthCallID  = "toolu_01A9kLmN8pQrStUvWxYz234567890aBcDeFgHiJkLmN"
		openaiCalID = "call_9xKmP2qRsTuVwXyZ0123456789AbCdEfGhIjKlMnOpQr"
	)

	harnesses := []providerHarness{
		{
			name: "gemini",
			makeRuntime: func(t *testing.T, reader *hitlClusterReader) (*Runtime, func() []string) {
				var mu sync.Mutex
				var bodies []string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					mu.Lock()
					bodies = append(bodies, string(b))
					n := len(bodies)
					mu.Unlock()
					var resp map[string]any
					if n == 1 {
						resp = map[string]any{"candidates": []any{map[string]any{
							"finishReason": "STOP",
							"content": map[string]any{"role": "model", "parts": []any{map[string]any{
								"thoughtSignature": geminiSig,
								"functionCall": map[string]any{
									"name": "apply_resource_patch",
									"args": map[string]any{"namespace": "prod", "resource": "deployments", "name": "api", "patchJson": `{"spec":{"replicas":4}}`},
								},
							}}},
						}}}
					} else {
						resp = map[string]any{"candidates": []any{map[string]any{
							"finishReason": "STOP",
							"content":      map[string]any{"role": "model", "parts": []any{map[string]any{"text": "Gemini Turn 3 follow-up complete."}}},
						}}}
					}
					if strings.Contains(r.URL.Path, "streamGenerateContent") || r.URL.Query().Get("alt") == "sse" {
						raw, _ := json.Marshal(resp)
						w.Header().Set("Content-Type", "text/event-stream")
						_, _ = w.Write([]byte("data: " + string(raw) + "\n\n"))
						return
					}
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(resp)
				}))
				t.Cleanup(srv.Close)

				gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "g.jsonl")))
				rt, err := NewRuntime(context.Background(), RuntimeConfig{
					AIConfig: config.AIConfig{
						System2Profile: "gem",
						Profiles: map[string]engine.ModelProfile{
							"gem": {Name: "gem", Provider: engine.ProviderGemini, Model: "gemini-3-flash", BaseURL: srv.URL},
						},
					},
					APIKeys:             map[string]string{"gem": "test-gem-key"},
					ContextManager:      k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: reader}),
					PolicyGate:          gate,
					Scrubber:            redact.DefaultScrubber(),
					SessionDir:          filepath.Join(t.TempDir(), "sess"),
					RolloutWatchTimeout: 100 * time.Millisecond,
					RolloutPollInterval: 5 * time.Millisecond,
				})
				if err != nil {
					t.Fatalf("NewRuntime gemini: %v", err)
				}
				t.Cleanup(func() { _ = rt.Close() })
				return rt, func() []string {
					mu.Lock()
					defer mu.Unlock()
					return append([]string(nil), bodies...)
				}
			},
			checkTurn3: func(t *testing.T, mode string, reqBodies []string) {
				if len(reqBodies) != 2 {
					t.Fatalf("gemini %s: expected exactly 2 LLM requests (Turn 1 + Turn 3), got %d", mode, len(reqBodies))
				}
				turn3 := reqBodies[1]
				if strings.Contains(turn3, toolconfirmation.FunctionCallName) {
					t.Errorf("gemini %s Turn 3 leaked adk_request_confirmation: %s", mode, turn3)
				}
				if !strings.Contains(turn3, geminiSig) {
					t.Errorf("gemini %s Turn 3 lost thoughtSignature %q: %s", mode, geminiSig, turn3)
				}
			},
		},
		{
			name: "anthropic",
			makeRuntime: func(t *testing.T, reader *hitlClusterReader) (*Runtime, func() []string) {
				var mu sync.Mutex
				var bodies []string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					mu.Lock()
					bodies = append(bodies, string(b))
					n := len(bodies)
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					if n == 1 {
						_ = json.NewEncoder(w).Encode(map[string]any{
							"id": "msg_1", "type": "message", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "tool_use",
							"content": []any{map[string]any{
								"type":  "tool_use",
								"id":    anthCallID,
								"name":  "apply_resource_patch",
								"input": map[string]any{"namespace": "prod", "resource": "deployments", "name": "api", "patchJson": `{"spec":{"replicas":4}}`},
							}},
						})
						return
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": "msg_2", "type": "message", "role": "assistant", "model": "claude-opus-5-5", "stop_reason": "end_turn",
						"content": []any{map[string]any{"type": "text", "text": "Anthropic Turn 3 follow-up complete."}},
					})
				}))
				t.Cleanup(srv.Close)

				gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "a.jsonl")))
				rt, err := NewRuntime(context.Background(), RuntimeConfig{
					AIConfig: config.AIConfig{
						System2Profile: "anth",
						Profiles: map[string]engine.ModelProfile{
							"anth": {Name: "anth", Provider: engine.ProviderAnthropic, Model: "claude-opus-5-5", BaseURL: srv.URL},
						},
					},
					APIKeys:             map[string]string{"anth": "test-anth-key"},
					ContextManager:      k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: reader}),
					PolicyGate:          gate,
					Scrubber:            redact.DefaultScrubber(),
					SessionDir:          filepath.Join(t.TempDir(), "sess"),
					RolloutWatchTimeout: 100 * time.Millisecond,
					RolloutPollInterval: 5 * time.Millisecond,
				})
				if err != nil {
					t.Fatalf("NewRuntime anthropic: %v", err)
				}
				t.Cleanup(func() { _ = rt.Close() })
				return rt, func() []string {
					mu.Lock()
					defer mu.Unlock()
					return append([]string(nil), bodies...)
				}
			},
			checkTurn3: func(t *testing.T, mode string, reqBodies []string) {
				if len(reqBodies) != 2 {
					t.Fatalf("anthropic %s: expected 2 LLM requests, got %d", mode, len(reqBodies))
				}
				turn3 := reqBodies[1]
				if strings.Contains(turn3, toolconfirmation.FunctionCallName) {
					t.Errorf("anthropic %s Turn 3 leaked adk_request_confirmation: %s", mode, turn3)
				}
				if !strings.Contains(turn3, `"type":"tool_use"`) || !strings.Contains(turn3, `"type":"tool_result"`) || !strings.Contains(turn3, anthCallID) {
					t.Errorf("anthropic %s Turn 3 missing paired tool_use/tool_result for %s: %s", mode, anthCallID, turn3)
				}
			},
		},
		{
			name: "openai-compat",
			makeRuntime: func(t *testing.T, reader *hitlClusterReader) (*Runtime, func() []string) {
				var mu sync.Mutex
				var bodies []string
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					b, _ := io.ReadAll(r.Body)
					mu.Lock()
					bodies = append(bodies, string(b))
					n := len(bodies)
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					msg := oaTextMsg("OpenAI Turn 3 follow-up complete.")
					if n == 1 {
						msg = oaApplyToolCall(openaiCalID, `{"namespace":"prod","resource":"deployments","name":"api","patchJson":"{\"spec\":{\"replicas\":4}}"}`)
					}
					_ = json.NewEncoder(w).Encode(map[string]any{
						"id": "chat-oa",
						"choices": []any{map[string]any{
							"index": 0, "finish_reason": "stop", "message": msg,
						}},
					})
				}))
				t.Cleanup(srv.Close)

				gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "o.jsonl")))
				rt := newHITLRuntime(t, srv.URL, gate, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: reader}), "")
				return rt, func() []string {
					mu.Lock()
					defer mu.Unlock()
					return append([]string(nil), bodies...)
				}
			},
			checkTurn3: func(t *testing.T, mode string, reqBodies []string) {
				if len(reqBodies) != 2 {
					t.Fatalf("openai %s: expected 2 LLM requests, got %d", mode, len(reqBodies))
				}
				turn3 := reqBodies[1]
				if strings.Contains(turn3, toolconfirmation.FunctionCallName) {
					t.Errorf("openai %s Turn 3 leaked adk_request_confirmation: %s", mode, turn3)
				}
				if !strings.Contains(turn3, `"tool_call_id":"`+openaiCalID+`"`) {
					t.Errorf("openai %s Turn 3 missing paired tool_call_id %s: %s", mode, openaiCalID, turn3)
				}
			},
		},
	}

	for _, h := range harnesses {
		for _, mode := range []string{"approve", "reject", "abandon"} {
			t.Run(h.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				reader := newHITLClusterReader()
				rt, reqs := h.makeRuntime(t, reader)
				sessID := "sess-" + h.name + "-" + mode

				res1, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
					Query:     "scale api to 4",
					Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: sessID},
				}, nil)
				if err != nil || res1.PendingConfirmation == nil {
					t.Fatalf("%s/%s Turn 1 pause failed: (%+v, %v)", h.name, mode, res1, err)
				}

				switch mode {
				case "approve":
					res2, err := rt.ConfirmPending(context.Background(), sessID, engine.ConfirmationDecision{ConfirmationID: res1.PendingConfirmation.ID, Approved: true}, nil)
					if err != nil || res2.ConfirmOutcome != "applied" || reader.applyCalls.Load() != 1 {
						t.Fatalf("%s/approve Turn 2 failed: (%+v, err=%v, apply=%d)", h.name, res2, err, reader.applyCalls.Load())
					}
				case "reject":
					res2, err := rt.ConfirmPending(context.Background(), sessID, engine.ConfirmationDecision{ConfirmationID: res1.PendingConfirmation.ID, Approved: false}, nil)
					if err != nil || res2.ConfirmOutcome != "rejected" || reader.applyCalls.Load() != 0 {
						t.Fatalf("%s/reject Turn 2 failed: (%+v, err=%v, apply=%d)", h.name, res2, err, reader.applyCalls.Load())
					}
				case "abandon":
					// Do not confirm; send Turn 3 directly which invalidates pending.
				}

				res3, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
					Query:     "summarize next steps",
					Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: sessID},
				}, nil)
				if err != nil || !strings.Contains(res3.Narrative, "Turn 3 follow-up") {
					t.Fatalf("%s/%s Turn 3 failed: (%+v, %v)", h.name, mode, res3, err)
				}
				if mode == "abandon" && reader.applyCalls.Load() != 0 {
					t.Fatalf("%s/abandon must execute 0 writes", h.name)
				}
				h.checkTurn3(t, mode, reqs())
			})
		}
	}
}

func TestApplyPatchSupportsStrategicAndJSONPatchTypes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		patchType string
		wantType  engine.PatchType
		patchJSON string
		wantRVSub string
	}{
		{
			name:      "strategic merge patch",
			patchType: "strategic",
			wantType:  engine.PatchStrategicMerge,
			patchJSON: `{"spec":{"template":{"spec":{"volumes":[{"name":"audit-cache","emptyDir":{}}]}}}}`,
			wantRVSub: `"resourceVersion":"42"`,
		},
		{
			name:      "rfc6902 json patch",
			patchType: "json",
			wantType:  engine.PatchJSON,
			patchJSON: `[{"op":"add","path":"/spec/template/spec/volumes/-","value":{"name":"audit-cache","emptyDir":{}}}]`,
			wantRVSub: `{"op":"test","path":"/metadata/resourceVersion","value":"42"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			argsJSON, _ := json.Marshal(map[string]string{
				"namespace": "prod",
				"resource":  "deployments",
				"name":      "api",
				"patchJson": tc.patchJSON,
				"patchType": tc.patchType,
			})
			oa := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
				if n == 1 {
					return oaApplyToolCall("call_pt_"+tc.patchType, string(argsJSON))
				}
				return oaTextMsg("done")
			})
			reader := newHITLClusterReader()
			gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))
			rt := newHITLRuntime(t, oa.srv.URL, gate, k8s.NewStaticContextManager("staging", k8s.StaticContext{Name: "staging", Reader: reader}), "")

			p1, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
				Query:     "patch api",
				Workspace: engine.WorkspaceState{ClusterContext: "staging", Namespace: "prod", PolicyMode: engine.PolicyPropose, SessionID: "sess-" + tc.patchType},
			}, nil)
			if err != nil || p1.PendingConfirmation == nil {
				t.Fatalf("Turn 1 failed: (%+v, %v)", p1, err)
			}
			p2, err := rt.ConfirmPending(context.Background(), "sess-"+tc.patchType, engine.ConfirmationDecision{
				ConfirmationID: p1.PendingConfirmation.ID,
				Approved:       true,
			}, nil)
			if err != nil || p2.ConfirmOutcome != "applied" {
				t.Fatalf("Turn 2 failed: (%+v, %v)", p2, err)
			}
			reader.mu.Lock()
			gotPatch := string(reader.lastApplied)
			gotType := reader.lastApplyType
			reader.mu.Unlock()
			if gotType != tc.wantType {
				t.Fatalf("ApplyPatch type = %q, want %q", gotType, tc.wantType)
			}
			if !strings.Contains(gotPatch, tc.wantRVSub) {
				t.Fatalf("ApplyPatch missing RV pin %q in %s", tc.wantRVSub, gotPatch)
			}
		})
	}
}
