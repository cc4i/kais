package orchestrator_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// s3FullReader is a concurrency-safe pure-Go ClusterReader stub implementing the optional
// S3 contracts (BoundedListReader, ClusterMutator, PDBEvaluator, NetworkTelemetryProvider,
// HubbleProbeProvider) for behavioral Wave 3 orchestrator tests.
type s3FullReader struct {
	mu sync.Mutex

	docs           map[engine.GVR][]engine.ResourceDoc
	getDocs        map[string]*engine.ResourceDoc
	caps           *engine.ServerCapabilities
	canI           func(ns string, gvr engine.GVR, name, verb string) (bool, error)
	canICalls      []string
	listCalls      map[string]int
	listOptsSeen   []engine.ListOptions
	getCalls       int
	applyCalls     int
	deleteCalls    int
	createCalls    int
	evictCalls     int
	evictErrByPod  map[string]error
	pdbWarnings    []string
	pdbBlocker     bool
	boundedMeta    *engine.ListMeta
	netSignals     *engine.NetworkSignals
	netSignalCalls int
	hubbleDetected bool
	hubbleCalls    int
	logStreams     map[string]func(ctx context.Context, opts engine.LogOptions) (io.ReadCloser, error)
	podLogCalls    []s3PodLogCall
	openedStreams  []*s3TrackCloser
	listErrByGVR   map[engine.GVR]error
}

type s3PodLogCall struct {
	ns        string
	pod       string
	container string
	opts      engine.LogOptions
}

type s3TrackCloser struct {
	r      io.Reader
	closed atomic.Bool
	onDone chan struct{}
	once   sync.Once
}

func newS3TrackCloser(data string) *s3TrackCloser {
	return &s3TrackCloser{r: strings.NewReader(data), onDone: make(chan struct{})}
}

func newBlockingTrackCloser(firstLine string) *s3TrackCloser {
	pr, pw := io.Pipe()
	tc := &s3TrackCloser{r: pr, onDone: make(chan struct{})}
	go func() {
		_, _ = io.WriteString(pw, firstLine)
		<-tc.onDone
		_ = pw.Close()
	}()
	return tc
}

func (c *s3TrackCloser) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

func (c *s3TrackCloser) Close() error {
	c.closed.Store(true)
	c.once.Do(func() { close(c.onDone) })
	if cl, ok := c.r.(io.Closer); ok {
		return cl.Close()
	}
	return nil
}

func newS3FullReader() *s3FullReader {
	return &s3FullReader{
		docs:         make(map[engine.GVR][]engine.ResourceDoc),
		getDocs:      make(map[string]*engine.ResourceDoc),
		listCalls:    make(map[string]int),
		logStreams:   make(map[string]func(ctx context.Context, opts engine.LogOptions) (io.ReadCloser, error)),
		listErrByGVR: make(map[engine.GVR]error),
		caps: &engine.ServerCapabilities{
			ServerVersion:       "v1.31.2",
			Major:               1,
			Minor:               31,
			EphemeralContainers: true,
			EndpointSlices:      true,
			SPDYOverWebSocket:   true,
			ServerSideDryRun:    true,
		},
	}
}

func (r *s3FullReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.caps == nil {
		return &engine.ServerCapabilities{}, nil
	}
	cp := *r.caps
	return &cp, nil
}

func (r *s3FullReader) ResolveGVR(_ context.Context, kindOrShort string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimSpace(kindOrShort)) {
	case "po", "pod", "pods":
		return engine.GVRPods, nil
	case "deploy", "deployment", "deployments":
		return engine.GVRDeployments, nil
	case "sts", "statefulset", "statefulsets":
		return engine.GVRStatefulSets, nil
	case "ds", "daemonset", "daemonsets":
		return engine.GVRDaemonSets, nil
	case "rs", "replicaset", "replicasets":
		return engine.GVRReplicaSets, nil
	case "job", "jobs":
		return engine.GVRJobs, nil
	case "cj", "cronjob", "cronjobs":
		return engine.GVRCronJobs, nil
	case "no", "node", "nodes":
		return engine.GVRNodes, nil
	case "svc", "service", "services":
		return engine.GVRServices, nil
	case "ing", "ingress", "ingresses":
		return engine.GVRIngresses, nil
	case "sec", "secret", "secrets":
		return engine.GVRSecrets, nil
	case "ns", "namespace", "namespaces":
		return engine.GVRNamespaces, nil
	case "ev", "event", "events":
		return engine.GVREvents, nil
	case "crd", "crds", "customresourcedefinition", "customresourcedefinitions":
		return engine.GVRCustomResourceDefs, nil
	case "cm", "configmap", "configmaps":
		return engine.GVRConfigMaps, nil
	default:
		return engine.GVR{}, fmt.Errorf("unknown resource %q", kindOrShort)
	}
}

func (r *s3FullReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	if len(candidates) == 0 {
		return engine.GVR{}, false, nil
	}
	return candidates[0], true, nil
}

func (r *s3FullReader) Get(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.getCalls++
	key := gvr.String() + "|" + ns + "|" + name
	if doc, ok := r.getDocs[key]; ok {
		cp := *doc
		return &cp, nil
	}
	for _, d := range r.docs[gvr] {
		if d.Ref.Name == name && (ns == "" || d.Ref.Namespace == ns) {
			cp := d
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("%w: %s %s/%s", engine.ErrNotFound, gvr.String(), ns, name)
}

func (r *s3FullReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := gvr.String() + "|" + opts.Namespace + "|" + opts.FieldSelector + "|" + opts.LabelSelector
	r.listCalls[key]++
	r.listOptsSeen = append(r.listOptsSeen, opts)
	if err, ok := r.listErrByGVR[gvr]; ok && err != nil {
		return nil, err
	}
	var out []engine.ResourceDoc
	for _, d := range r.docs[gvr] {
		if opts.Namespace != "" && d.Ref.Namespace != opts.Namespace {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

func (r *s3FullReader) ListBounded(ctx context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, engine.ListMeta, error) {
	docs, err := r.List(ctx, gvr, opts)
	if err != nil {
		return nil, engine.ListMeta{}, err
	}
	r.mu.Lock()
	bm := r.boundedMeta
	r.mu.Unlock()
	if bm != nil {
		return docs, *bm, nil
	}
	return docs, engine.ListMeta{ItemCount: len(docs)}, nil
}

func (r *s3FullReader) Describe(_ context.Context, gvr engine.GVR, ns, name string) (string, error) {
	return fmt.Sprintf("%s %s/%s", gvr.String(), ns, name), nil
}

func (r *s3FullReader) PodLogs(ctx context.Context, ns, pod, container string, opts engine.LogOptions) (io.ReadCloser, error) {
	r.mu.Lock()
	r.podLogCalls = append(r.podLogCalls, s3PodLogCall{ns: ns, pod: pod, container: container, opts: opts})
	fn := r.logStreams[ns+"/"+pod+"/"+container]
	if fn == nil {
		fn = r.logStreams[ns+"/"+pod]
	}
	r.mu.Unlock()
	if fn != nil {
		rc, err := fn(ctx, opts)
		if err != nil {
			return nil, err
		}
		if tc, ok := rc.(*s3TrackCloser); ok {
			r.mu.Lock()
			r.openedStreams = append(r.openedStreams, tc)
			r.mu.Unlock()
		}
		return rc, nil
	}
	tc := newS3TrackCloser(fmt.Sprintf("INFO ok from %s/%s\n", pod, container))
	r.mu.Lock()
	r.openedStreams = append(r.openedStreams, tc)
	r.mu.Unlock()
	return tc, nil
}

func (r *s3FullReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{Available: false}, nil
}

func (r *s3FullReader) CanI(_ context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	r.mu.Lock()
	r.canICalls = append(r.canICalls, fmt.Sprintf("%s|%s|%s|%s", ns, gvr.String(), name, verb))
	fn := r.canI
	r.mu.Unlock()
	if fn != nil {
		return fn(ns, gvr, name, verb)
	}
	return true, nil
}

func (r *s3FullReader) DryRunPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, patchType engine.PatchType) (*engine.PatchPreview, error) {
	pre := fmt.Sprintf("apiVersion: %s\nkind: Deployment\nmetadata:\n  name: %s\n  namespace: %s\nspec:\n  replicas: 3\n", gvr.Version, name, ns)
	switch gvr {
	case engine.GVRDeployments:
		pre = fmt.Sprintf("apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: %s\n  namespace: %s\nspec:\n  replicas: 3\n", name, ns)
	case engine.GVRNodes:
		pre = fmt.Sprintf("apiVersion: v1\nkind: Node\nmetadata:\n  name: %s\nspec:\n  unschedulable: false\n", name)
	}
	post := pre + "# patched\n"
	return &engine.PatchPreview{
		Target:          engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:       patchType,
		PreApplyYAML:    pre,
		PostApplyYAML:   post,
		UnifiedDiff:     "-replicas: 3\n+patch: " + string(patch),
		AppliedPatch:    string(patch),
		ResourceVersion: "rv-101",
		DryRunPassed:    true,
	}, nil
}

func (r *s3FullReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, _ []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	r.mu.Lock()
	r.applyCalls++
	r.mu.Unlock()
	return &engine.ResourceDoc{
		Ref:     engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		Version: "rv-102",
	}, nil
}

func (r *s3FullReader) Delete(_ context.Context, _ engine.GVR, _, _ string, opts engine.DeleteOptions) error {
	if opts.DryRun {
		return nil
	}
	r.mu.Lock()
	r.deleteCalls++
	r.mu.Unlock()
	return nil
}

func (r *s3FullReader) Create(_ context.Context, gvr engine.GVR, ns string, obj map[string]any, dryRun bool) (*engine.ResourceDoc, error) {
	if !dryRun {
		r.mu.Lock()
		r.createCalls++
		r.mu.Unlock()
	}
	meta, _ := obj["metadata"].(map[string]any)
	name := fmt.Sprint(meta["name"])
	return &engine.ResourceDoc{
		Ref: engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
	}, nil
}

func (r *s3FullReader) EvictPod(_ context.Context, ns, pod string, _ *int64, dryRun bool) error {
	r.mu.Lock()
	if !dryRun {
		r.evictCalls++
	}
	err := r.evictErrByPod[ns+"/"+pod]
	r.mu.Unlock()
	return err
}

func (r *s3FullReader) EvaluatePDBBlockers(_ context.Context, _ engine.GVR, _, _, _ string) ([]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.pdbWarnings...), r.pdbBlocker
}

func (r *s3FullReader) NetworkSignals(_ context.Context, _ engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	r.mu.Lock()
	r.netSignalCalls++
	sig := r.netSignals
	r.mu.Unlock()
	if sig == nil {
		return &engine.NetworkSignals{Available: false, Source: "unavailable"}, nil
	}
	cp := *sig
	return &cp, nil
}

func (r *s3FullReader) DetectHubbleRelay(context.Context) (bool, error) {
	r.mu.Lock()
	r.hubbleCalls++
	ok := r.hubbleDetected
	r.mu.Unlock()
	return ok, nil
}

func (r *s3FullReader) Close() {}

type s3SwitchableCtxMgr struct {
	mu      sync.Mutex
	cur     string
	epoch   uint64
	readers map[string]engine.ClusterReader
}

func (m *s3SwitchableCtxMgr) ListContexts() ([]engine.ContextInfo, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []engine.ContextInfo
	for name := range m.readers {
		out = append(out, engine.ContextInfo{Name: name, Cluster: name, Active: name == m.cur})
	}
	return out, nil
}

func (m *s3SwitchableCtxMgr) CurrentContext() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cur
}

func (m *s3SwitchableCtxMgr) ContextEpoch() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.epoch
}

func (m *s3SwitchableCtxMgr) Current() (string, engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cur, m.readers[m.cur], nil
}

func (m *s3SwitchableCtxMgr) CurrentReader() (engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.readers[m.cur], nil
}

func (m *s3SwitchableCtxMgr) SwitchContext(name string) (engine.ClusterReader, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	r, ok := m.readers[name]
	if !ok {
		return nil, fmt.Errorf("unknown context %q", name)
	}
	if m.cur != name {
		m.cur = name
		m.epoch++
	}
	return r, nil
}

func (m *s3SwitchableCtxMgr) Close() {}

type s3FakePFMgr struct {
	mu      sync.Mutex
	seq     int
	entries map[string]engine.PortForwardInfo
}

func newS3FakePFMgr() *s3FakePFMgr {
	return &s3FakePFMgr{entries: make(map[string]engine.PortForwardInfo)}
}

func (p *s3FakePFMgr) Start(_ context.Context, req engine.PortForwardRequest) (engine.PortForwardInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	id := fmt.Sprintf("pf-%d", p.seq)
	lp := req.LocalPort
	if lp == 0 {
		lp = 45000 + p.seq
	}
	info := engine.PortForwardInfo{
		ID:         id,
		Context:    req.ContextName,
		Namespace:  req.Namespace,
		Target:     req.TargetKind + "/" + req.TargetName,
		LocalAddr:  fmt.Sprintf("127.0.0.1:%d", lp),
		RemotePort: req.RemotePort,
		Status:     "Active",
		StartedAt:  time.Now().UTC(),
	}
	p.entries[id] = info
	return info, nil
}

func (p *s3FakePFMgr) Stop(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.entries[id]; !ok {
		return fmt.Errorf("port-forward %q not found", id)
	}
	delete(p.entries, id)
	return nil
}

func (p *s3FakePFMgr) List(contextName string) []engine.PortForwardInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []engine.PortForwardInfo
	for _, info := range p.entries {
		if contextName == "" || info.Context == contextName {
			out = append(out, info)
		}
	}
	return out
}

func (p *s3FakePFMgr) CloseContext(contextName string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for id, info := range p.entries {
		if info.Context == contextName {
			delete(p.entries, id)
		}
	}
}

func (p *s3FakePFMgr) CloseAll() {
	p.mu.Lock()
	defer p.mu.Unlock()
	clear(p.entries)
}

func encodeTestHelmSecret(t *testing.T, secretName, ns string, payload map[string]any) engine.ResourceDoc {
	t.Helper()
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal helm payload: %v", err)
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	if _, err := gz.Write(rawJSON); err != nil {
		t.Fatalf("gzip helm payload: %v", err)
	}
	if err := gz.Close(); err != nil {
		t.Fatalf("close gzip: %v", err)
	}
	// Helm v3 double-encodes base64(base64(gzip(json))).
	innerB64 := base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	outerB64 := base64.StdEncoding.EncodeToString([]byte(innerB64))
	return engine.ResourceDoc{
		APIVersion: "v1",
		Kind:       "Secret",
		Ref:        engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: ns, Name: secretName},
		Raw: map[string]any{
			"type": "helm.sh/release.v1",
			"data": map[string]any{"release": outerB64},
		},
	}
}

// CO-2: Tier-0 ActionConfirm works with DeepAgent == nil, enforces single-use,
// invalidates on context/policy change, and enforces PDB blocker until Force=true.
func TestOrchestratorTier0ConfirmWorksWithoutDeepAgentAndInvalidatesStale(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(auditPath)
	gate := policy.NewGate(config.PolicyConfig{
		DefaultMode: engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{
			"staging": engine.PolicyPropose,
			"other":   engine.PolicyPropose,
		},
	}, false, store)

	rStaging := newS3FullReader()
	rStaging.docs[engine.GVRDeployments] = []engine.ResourceDoc{{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    "rv-102",
		Ref:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
		Raw: map[string]any{
			"apiVersion": "apps/v1",
			"kind":       "Deployment",
			"metadata":   map[string]any{"name": "api", "namespace": "prod"},
			"spec":       map[string]any{"replicas": int64(5)},
		},
	}}
	rOther := newS3FullReader()
	ctxMgr := &s3SwitchableCtxMgr{
		cur:     "staging",
		epoch:   1,
		readers: map[string]engine.ClusterReader{"staging": rStaging, "other": rOther},
	}

	// DeepAgent is intentionally nil (Tier-0-only mode).
	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: ctxMgr,
		PolicyGate:     gate,
		DeepAgent:      nil,
		Namespace:      "prod",
	})

	// 1. Preview :scale deploy/api 5 -> ViewDiffConfirmation with PendingConfirmation (t0c-*) and 0 writes.
	previewView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":scale deploy/api 5 -n prod"}, nil)
	if err != nil {
		t.Fatalf(":scale preview failed: %v", err)
	}
	if previewView.Kind != engine.ViewDiffConfirmation || previewView.PendingConfirmation == nil {
		t.Fatalf("expected ViewDiffConfirmation with PendingConfirmation, got kind=%q pending=%+v", previewView.Kind, previewView.PendingConfirmation)
	}
	confID := previewView.PendingConfirmation.ID
	if !strings.HasPrefix(confID, "t0c-") {
		t.Fatalf("expected tier-0 confirmation ID prefix t0c-, got %q", confID)
	}
	if rStaging.applyCalls != 0 {
		t.Fatalf("preview must not mutate cluster: applyCalls=%d", rStaging.applyCalls)
	}

	// 2. Approve with DeepAgent == nil -> executes ApplyPatch, records PreApplyYAML for undo.
	appliedView, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: confID, Approved: true},
	}, nil)
	if err != nil {
		t.Fatalf("Tier-0 confirm with DeepAgent==nil failed: %v", err)
	}
	if appliedView.ConfirmOutcome != "applied" || appliedView.AuditID == "" || rStaging.applyCalls != 1 {
		t.Fatalf("unexpected applied result: outcome=%q audit=%q applyCalls=%d", appliedView.ConfirmOutcome, appliedView.AuditID, rStaging.applyCalls)
	}
	// Verify undo dry-run works on the recorded Tier-0 patch audit entry.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":undo " + appliedView.AuditID + " --dry-run"}, nil); err != nil {
		t.Fatalf("undo dry-run for tier-0 patch failed: %v", err)
	}

	// 3. Re-submitting the consumed confirmation ID fails closed (single-use).
	if _, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: confID, Approved: true},
	}, nil); err == nil {
		t.Fatalf("expected single-use rejection on replay of %q", confID)
	}
	if rStaging.applyCalls != 1 {
		t.Fatalf("replayed confirmation must not execute ApplyPatch: applyCalls=%d", rStaging.applyCalls)
	}

	// 4. Context switch invalidates pending Tier-0 confirmation and records "invalidated" audit entry.
	prev2, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":scale deploy/api 4 -n prod"}, nil)
	if err != nil || prev2.PendingConfirmation == nil {
		t.Fatalf("second preview failed: view=%+v err=%v", prev2, err)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ctx other"}, nil); err != nil {
		t.Fatalf(":ctx other failed: %v", err)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: prev2.PendingConfirmation.ID, Approved: true},
	}, nil); err == nil {
		t.Fatalf("expected stale confirmation rejection after context switch")
	}
	if rStaging.applyCalls != 1 || rOther.applyCalls != 0 {
		t.Fatalf("stale confirm mutated cluster: staging=%d other=%d", rStaging.applyCalls, rOther.applyCalls)
	}

	// 5. Policy switch (:policy observe) invalidates pending Tier-0 confirmation.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":ctx staging"}, nil); err != nil {
		t.Fatalf(":ctx staging failed: %v", err)
	}
	prev3, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":scale deploy/api 6 -n prod"}, nil)
	if err != nil || prev3.PendingConfirmation == nil {
		t.Fatalf("third preview failed: err=%v", err)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":policy observe"}, nil); err != nil {
		t.Fatalf(":policy observe failed: %v", err)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: prev3.PendingConfirmation.ID, Approved: true},
	}, nil); err == nil {
		t.Fatalf("expected stale confirmation rejection after :policy observe")
	}
	if rStaging.applyCalls != 1 {
		t.Fatalf("policy-invalidated confirm mutated cluster: applyCalls=%d", rStaging.applyCalls)
	}

	recs, err := store.List()
	if err != nil {
		t.Fatalf("store.List: %v", err)
	}
	invalidatedCount := 0
	for _, rec := range recs {
		if rec.Decision == "invalidated" {
			invalidatedCount++
		}
	}
	if invalidatedCount < 2 {
		t.Fatalf("expected >= 2 invalidated audit records (ctx switch + policy switch), got %d", invalidatedCount)
	}

	// 6. Zero-budget PDB blocks non-force approval and allows explicit Force=true approval.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":policy propose"}, nil); err != nil {
		t.Fatalf(":policy propose failed: %v", err)
	}
	rStaging.mu.Lock()
	rStaging.pdbBlocker = true
	rStaging.pdbWarnings = []string{"PDB prod/api-pdb has disruptionsAllowed=0"}
	rStaging.mu.Unlock()

	pdbPrev, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":scale deploy/api 1 -n prod"}, nil)
	if err != nil || pdbPrev.PendingConfirmation == nil || !pdbPrev.PendingConfirmation.HasPDBBlocker {
		t.Fatalf("expected HasPDBBlocker=true on PDB-protected scale preview, got %+v err=%v", pdbPrev, err)
	}
	if _, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: pdbPrev.PendingConfirmation.ID, Approved: true, Force: false},
	}, nil); err == nil {
		t.Fatalf("expected PDB blocker refusal when Force=false")
	}
	if rStaging.applyCalls != 1 {
		t.Fatalf("PDB-blocked non-force confirm must not apply: applyCalls=%d", rStaging.applyCalls)
	}
	forcedView, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: pdbPrev.PendingConfirmation.ID, Approved: true, Force: true},
	}, nil)
	if err != nil || forcedView.ConfirmOutcome != "applied" || rStaging.applyCalls != 2 {
		t.Fatalf("expected Force=true confirm to succeed, view=%+v err=%v applyCalls=%d", forcedView, err, rStaging.applyCalls)
	}
}

// CO-5 + Scenario 5.2 + Scenario 5.4: observe/--readonly fail-closed, replica bounds,
// protected delete targets, and drain DaemonSet/429-timeout behavior.
func TestOrchestratorTier0OpsPolicyGuardsAndValidation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. Observe mode AND --readonly mode must block all Tier-0 mutations with 0 cluster calls.
	for _, tc := range []struct {
		name     string
		mode     engine.PolicyMode
		readOnly bool
	}{
		{name: "observe", mode: engine.PolicyObserve, readOnly: false},
		{name: "readonly", mode: engine.PolicyPropose, readOnly: true},
	} {
		r := newS3FullReader()
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: tc.mode}, tc.readOnly, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl")))
		orch := orchestrator.New(orchestrator.Dependencies{
			Reader:         r,
			PolicyGate:     gate,
			ClusterContext: "prod",
			Namespace:      "prod",
		})
		cmds := []string{
			":scale deploy/api 5 -n prod",
			":restart deploy/api -n prod",
			":rollout restart deploy/api -n prod",
			":delete pod/app-0 -n default",
			":cordon worker-1",
			":uncordon worker-1",
			":drain worker-1 --ignore-daemonsets",
			":trigger cj/nightly -n prod",
		}
		for _, c := range cmds {
			_, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: c}, nil)
			var denied *policy.DeniedError
			if !errors.As(err, &denied) {
				t.Errorf("[%s] %q expected *policy.DeniedError, got %v", tc.name, c, err)
			}
		}
		if r.applyCalls != 0 || r.deleteCalls != 0 || r.createCalls != 0 || r.evictCalls != 0 || r.getCalls != 0 {
			t.Errorf("[%s] blocked Tier-0 commands made cluster calls: apply=%d del=%d create=%d evict=%d get=%d",
				tc.name, r.applyCalls, r.deleteCalls, r.createCalls, r.evictCalls, r.getCalls)
		}
	}

	// 2. Propose mode: bounds validation, protected delete targets, allowed ops, drain DS + 429 timeout.
	r := newS3FullReader()
	r.docs[engine.GVRPods] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "default", Name: "app-0"},
			Raw: map[string]any{"spec": map[string]any{"nodeName": "worker-1"}},
			OwnerRefs: []engine.OwnerRef{{
				Kind: "ReplicaSet", Name: "app-rs",
			}},
		},
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "pdb-stuck-0"},
			Raw: map[string]any{"spec": map[string]any{"nodeName": "worker-1"}},
			OwnerRefs: []engine.OwnerRef{{
				Kind: "ReplicaSet", Name: "pdb-rs",
			}},
		},
		{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "fluentd-abc"},
			Raw: map[string]any{"spec": map[string]any{"nodeName": "worker-1"}},
			OwnerRefs: []engine.OwnerRef{{
				Kind: "DaemonSet", Name: "fluentd",
			}},
		},
	}
	r.docs[engine.GVRNodes] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Node",
		Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "worker-1"},
		Raw: map[string]any{"spec": map[string]any{}},
	}}
	r.docs[engine.GVRCronJobs] = []engine.ResourceDoc{{
		APIVersion: "batch/v1", Kind: "CronJob", UID: "cj-uid-1",
		Ref: engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "nightly"},
		Raw: map[string]any{
			"spec": map[string]any{
				"jobTemplate": map[string]any{
					"spec": map[string]any{
						"template": map[string]any{
							"spec": map[string]any{
								"containers": []any{map[string]any{"name": "job", "image": "busybox:1.36"}},
							},
						},
					},
				},
			},
		},
	}}
	r.evictErrByPod = map[string]error{
		"prod/pdb-stuck-0": errors.New("429 TooManyRequests: Cannot evict pod as it would violate the pod's disruption budget"),
	}

	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, policy.NewAuditStore(filepath.Join(t.TempDir(), "audit-propose.jsonl")))
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		PolicyGate:     gate,
		ClusterContext: "staging",
		Namespace:      "prod",
	})

	// Out-of-range replicas fail BEFORE any cluster call.
	for _, badScale := range []string{":scale deploy/api -1 -n prod", ":scale deploy/api 1001 -n prod"} {
		if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: badScale}, nil); err == nil {
			t.Errorf("expected out-of-range error for %q", badScale)
		}
	}
	if r.getCalls != 0 || r.applyCalls != 0 {
		t.Fatalf("out-of-range :scale must not call cluster API: get=%d apply=%d", r.getCalls, r.applyCalls)
	}

	// Protected deletes fail closed with *policy.DeniedError and 0 deletes.
	for _, blockedDel := range []string{
		":delete secret/db-creds -n prod",
		":delete ns/default",
		":delete ns/kube-system",
		":delete pod/coredns-0 -n kube-system",
	} {
		_, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: blockedDel}, nil)
		var denied *policy.DeniedError
		if !errors.As(err, &denied) {
			t.Errorf("expected *policy.DeniedError for %q, got %v", blockedDel, err)
		}
	}
	if r.deleteCalls != 0 {
		t.Fatalf("protected delete must never execute: deleteCalls=%d", r.deleteCalls)
	}

	// Deleting a normal Pod inside "default" namespace IS permitted under propose + confirm.
	delPrev, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":delete pod/app-0 -n default"}, nil)
	if err != nil || delPrev.PendingConfirmation == nil {
		t.Fatalf(":delete pod/app-0 -n default preview failed: view=%+v err=%v", delPrev, err)
	}
	delRes, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: delPrev.PendingConfirmation.ID, Approved: true},
	}, nil)
	if err != nil || delRes.ConfirmOutcome != "applied" || r.deleteCalls != 1 {
		t.Fatalf("expected delete pod/app-0 applied, view=%+v err=%v deleteCalls=%d", delRes, err, r.deleteCalls)
	}

	// Cordon, uncordon, rollout restart, and cronjob trigger all preview + confirm cleanly.
	for _, opCmd := range []string{
		":cordon worker-1",
		":uncordon worker-1",
		":rollout restart deploy/api -n prod",
		":trigger cj/nightly -n prod",
	} {
		pv, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: opCmd}, nil)
		if err != nil || pv.PendingConfirmation == nil {
			t.Fatalf("%q preview failed: view=%+v err=%v", opCmd, pv, err)
		}
		res, err := orch.Dispatch(ctx, engine.Action{
			Kind:    engine.ActionConfirm,
			Confirm: &engine.ConfirmationDecision{ConfirmationID: pv.PendingConfirmation.ID, Approved: true},
		}, nil)
		if err != nil || res.ConfirmOutcome != "applied" {
			t.Fatalf("%q confirm failed: view=%+v err=%v", opCmd, res, err)
		}
	}
	if r.createCalls != 1 {
		t.Fatalf("expected :trigger to create 1 Job, got %d", r.createCalls)
	}

	// :drain without --ignore-daemonsets refuses when DaemonSet pods exist.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":drain worker-1"}, nil); err == nil || !strings.Contains(strings.ToLower(err.Error()), "daemonset") {
		t.Fatalf("expected DaemonSet refusal on :drain without --ignore-daemonsets, got %v", err)
	}

	// :drain with --ignore-daemonsets and short timeout stops cleanly on 429, keeps node cordoned, reports evicted vs blocked.
	drainPrev, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":drain worker-1 --ignore-daemonsets --timeout=120ms"}, nil)
	if err != nil || drainPrev.PendingConfirmation == nil {
		t.Fatalf(":drain preview failed: view=%+v err=%v", drainPrev, err)
	}
	drainRes, err := orch.Dispatch(ctx, engine.Action{
		Kind:    engine.ActionConfirm,
		Confirm: &engine.ConfirmationDecision{ConfirmationID: drainPrev.PendingConfirmation.ID, Approved: true},
	}, nil)
	if err != nil {
		t.Fatalf(":drain confirm failed: %v", err)
	}
	if !strings.Contains(drainRes.Narrative, "default/app-0") || !strings.Contains(drainRes.Narrative, "prod/pdb-stuck-0") || !strings.Contains(drainRes.Narrative, "cordoned=true") {
		t.Fatalf("drain narrative must report cordoned=true, evicted default/app-0, and blocked prod/pdb-stuck-0; got:\n%s", drainRes.Narrative)
	}
}

// CO-4 + Scenario 5.3: Isolated local-only Secret decode with live CanI, binary sha256,
// zero canary leakage to Workspace/Palette/EnrichView/audit.jsonl, and in-place []byte Zero().
func TestOrchestratorDecodeSecretLocalCanaryIsolation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const canary = "KAIS_CANARY_SECRET_991827"
	binaryBlob := []byte{0xff, 0xfe, 0x00, 0x01}
	wantBinHash := sha256.Sum256(binaryBlob)

	r := newS3FullReader()
	r.docs[engine.GVRSecrets] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Secret",
		Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "app-creds"},
		Raw: map[string]any{
			"type": "Opaque",
			"data": map[string]any{
				"api_token":    base64.StdEncoding.EncodeToString([]byte(canary)),
				"keystore.jks": base64.StdEncoding.EncodeToString(binaryBlob),
			},
		},
	}}

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(auditPath)
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, true, store)
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		PolicyGate:     gate,
		ClusterContext: "prod",
		Namespace:      "prod",
	})

	// 1. Live CanI denial blocks Get with *policy.DeniedError.
	r.canI = func(_ string, gvr engine.GVR, _, verb string) (bool, error) {
		if gvr == engine.GVRSecrets && verb == "get" {
			return false, nil
		}
		return true, nil
	}
	if _, err := orch.DecodeSecretLocal(ctx, "prod", "app-creds"); err == nil {
		t.Fatalf("expected RBAC denial when CanI(secrets, get)=false")
	}
	if r.getCalls != 0 {
		t.Fatalf("CanI-denied DecodeSecretLocal must not call Get: getCalls=%d", r.getCalls)
	}

	// 2. Live CanI allowed decodes UTF-8 canary and binary blob safely.
	r.canI = nil
	dec, err := orch.DecodeSecretLocal(ctx, "prod", "app-creds")
	if err != nil {
		t.Fatalf("DecodeSecretLocal failed: %v", err)
	}
	if dec.Type != "Opaque" || len(dec.Entries) != 2 {
		t.Fatalf("unexpected decoded secret: %+v", dec)
	}
	var tokenEntry *engine.LocalSecretEntry
	var binEntry *engine.LocalSecretEntry
	for i := range dec.Entries {
		switch dec.Entries[i].Key {
		case "api_token":
			tokenEntry = &dec.Entries[i]
		case "keystore.jks":
			binEntry = &dec.Entries[i]
		}
	}
	if tokenEntry == nil || tokenEntry.Binary || string(tokenEntry.Value) != canary {
		t.Fatalf("unexpected UTF-8 entry: %+v", tokenEntry)
	}
	if binEntry == nil || !binEntry.Binary || binEntry.Value != nil || binEntry.ByteLength != len(binaryBlob) || binEntry.SHA256Hex != hex.EncodeToString(wantBinHash[:]) {
		t.Fatalf("unexpected binary entry: %+v", binEntry)
	}

	// 3. Canary MUST NEVER appear in Workspace, PaletteCache, EnrichView, or audit.jsonl (nor key names in audit.jsonl).
	poView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n prod"}, nil)
	if err != nil {
		t.Fatalf(":po after secret decode failed: %v", err)
	}
	enrichRes, err := orch.EnrichView(ctx, poView)
	if err != nil {
		t.Fatalf("EnrichView failed: %v", err)
	}
	wsBytes, _ := json.Marshal(orch.Workspace())
	palBytes, _ := json.Marshal(orch.CachedPaletteData())
	enrichBytes, _ := json.Marshal(enrichRes)
	auditBytes, err := os.ReadFile(auditPath) //nolint:gosec // test fixture in t.TempDir
	if err != nil {
		t.Fatalf("read audit.jsonl: %v", err)
	}
	for label, blob := range map[string]string{
		"Workspace":   string(wsBytes),
		"Palette":     string(palBytes),
		"EnrichView":  string(enrichBytes),
		"audit.jsonl": string(auditBytes),
	} {
		if strings.Contains(blob, canary) {
			t.Errorf("%s leaked decoded secret canary %q!", label, canary)
		}
	}
	if strings.Contains(string(auditBytes), "api_token") || strings.Contains(string(auditBytes), "keystore.jks") {
		t.Errorf("audit.jsonl leaked secret key names: %s", string(auditBytes))
	}
	if !strings.Contains(string(auditBytes), `"decision":"local-read"`) {
		t.Errorf("expected metadata-only local-read audit record, got: %s", string(auditBytes))
	}
	undoRows, _, err := gate.ListUndoable("prod", 50)
	if err != nil {
		t.Fatalf("ListUndoable: %v", err)
	}
	for _, row := range undoRows {
		if row.Decision == "local-read" || row.Decision == "session-started" {
			t.Errorf("non-mutation decision %q must be excluded from ListUndoable, got %+v", row.Decision, row)
		}
	}

	// 4. Zero() wipes the backing mutable []byte buffer in place.
	backing := tokenEntry.Value
	dec.Zero()
	for i, b := range backing {
		if b != 0 {
			t.Fatalf("expected backing byte[%d] == 0 after Zero(), got %d", i, b)
		}
	}
}

// Scenario 2.1: :dash net builds graph ONCE and calls List(pods), NetworkSignals, and DetectHubbleRelay at most once.
func TestOrchestratorDashNetSingleGraphAndSingleNetworkSignals(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newS3FullReader()
	r.caps.DataplaneV2 = true
	r.caps.FQDNNetworkPolicy = true
	r.caps.NetworkLogging = true
	r.hubbleDetected = true
	r.netSignals = &engine.NetworkSignals{
		Available:        true,
		Source:           "anetd-metrics",
		DropRatePerS:     4.2,
		HealthyAnetdPods: 1,
		TotalAnetdPods:   1,
	}
	r.docs[engine.GVRPods] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Pod",
		Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
		Raw: map[string]any{
			"spec":   map[string]any{"nodeName": "node-1"},
			"status": map[string]any{"phase": "Running"},
		},
	}}
	r.docs[engine.GVRServices] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Service",
		Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "api-svc"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "api"}}},
	}}

	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		ClusterContext: "prod-gke",
		Namespace:      "prod",
	})

	view, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash net -n prod"}, nil)
	if err != nil {
		t.Fatalf(":dash net failed: %v", err)
	}
	if view.Cockpit == nil || view.Cockpit.Kind != "net" {
		t.Fatalf("expected net cockpit, got %+v", view.Cockpit)
	}

	r.mu.Lock()
	podListCount := r.listCalls[engine.GVRPods.String()+"|prod||"]
	svcListCount := r.listCalls[engine.GVRServices.String()+"|prod||"]
	netSigCount := r.netSignalCalls
	hubbleCount := r.hubbleCalls
	r.mu.Unlock()

	if podListCount != 1 {
		t.Errorf(":dash net List(pods, prod) = %d, want 1", podListCount)
	}
	if svcListCount != 1 {
		t.Errorf(":dash net List(services, prod) = %d, want 1 (single graph build)", svcListCount)
	}
	if netSigCount != 1 {
		t.Errorf(":dash net NetworkSignals calls = %d, want 1", netSigCount)
	}
	if hubbleCount != 1 {
		t.Errorf(":dash net DetectHubbleRelay calls = %d, want 1", hubbleCount)
	}

	// Also confirm :dash sre shares SnapshotCacheReader (List(pods, prod) == 1).
	r.mu.Lock()
	r.listCalls = make(map[string]int)
	r.mu.Unlock()
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":dash sre -n prod"}, nil); err != nil {
		t.Fatalf(":dash sre failed: %v", err)
	}
	r.mu.Lock()
	srePodCalls := r.listCalls[engine.GVRPods.String()+"|prod||"]
	r.mu.Unlock()
	if srePodCalls != 1 {
		t.Errorf(":dash sre List(pods, prod) = %d, want 1", srePodCalls)
	}
}

// Scenarios 3.1, 3.3, 3.4: Multi-pod live log fan-in capped at 8, unhealthy prioritized,
// "[pod/container] " prefix, scrubbed tokens, leak-free cancel, 403 error, and --timestamps/--all-containers.
func TestOrchestratorStreamLogsMultiPodCapPrioritizeUnhealthyAndScrub(t *testing.T) {
	t.Parallel()

	r := newS3FullReader()
	r.docs[engine.GVRDeployments] = []engine.ResourceDoc{{
		APIVersion: "apps/v1", Kind: "Deployment",
		Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "web"},
		Raw: map[string]any{
			"spec": map[string]any{
				"selector": map[string]any{
					"matchLabels": map[string]any{"app": "web"},
				},
			},
		},
	}}

	// Create 10 pods: 8 healthy (web-01..web-08) and 2 unhealthy (web-09 CrashLoopBackOff, web-10 Failed).
	var pods []engine.ResourceDoc
	for i := 1; i <= 8; i++ {
		name := fmt.Sprintf("web-%02d", i)
		pods = append(pods, engine.ResourceDoc{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: name},
			Labels: map[string]string{"app": "web"},
			Raw: map[string]any{
				"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}},
				"status": map[string]any{
					"phase": "Running",
					"containerStatuses": []any{
						map[string]any{"name": "app", "ready": true, "restartCount": int64(0)},
					},
				},
			},
		})
	}
	pods = append(pods,
		engine.ResourceDoc{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-09"},
			Labels: map[string]string{"app": "web"},
			Raw: map[string]any{
				"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}},
				"status": map[string]any{
					"phase": "Running",
					"containerStatuses": []any{
						map[string]any{
							"name": "app", "ready": false, "restartCount": int64(7),
							"state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
						},
					},
				},
			},
		},
		engine.ResourceDoc{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-10"},
			Labels: map[string]string{"app": "web"},
			Raw: map[string]any{
				"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}},
				"status": map[string]any{
					"phase": "Failed",
				},
			},
		},
	)
	r.docs[engine.GVRPods] = pods

	for _, p := range pods {
		podName := p.Ref.Name
		r.logStreams["prod/"+podName] = func(_ context.Context, _ engine.LogOptions) (io.ReadCloser, error) {
			return newBlockingTrackCloser(fmt.Sprintf("Authorization: Bearer secret-tok-999 from %s\n", podName)), nil
		}
	}

	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		Scrubber:       redact.DefaultScrubber(),
		ClusterContext: "prod",
		Namespace:      "prod",
	})

	streamCtx, cancel := context.WithCancel(context.Background())
	ch, err := orch.StreamLogs(streamCtx, engine.LogStreamOptions{
		Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "web"},
		Follow: true,
	})
	if err != nil {
		cancel()
		t.Fatalf("StreamLogs failed: %v", err)
	}

	seenWarning := false
	seenLines := 0
	seenUnhealthy := map[string]bool{}
	deadline := time.After(3 * time.Second)
	for seenLines < 8 || !seenWarning {
		select {
		case chunk, ok := <-ch:
			if !ok {
				goto doneCollect
			}
			if strings.Contains(chunk.Line, "secret-tok-999") {
				t.Errorf("streamed log line leaked bearer token: %q", chunk.Line)
			}
			if strings.Contains(chunk.Line, "streaming 8 of 10 pods (unhealthy prioritized)") {
				seenWarning = true
				continue
			}
			if chunk.Pod != "" && !chunk.EOF {
				if !strings.HasPrefix(chunk.Line, "["+chunk.Pod+"/app] ") {
					t.Errorf("expected prefix '[%s/app] ', got %q", chunk.Pod, chunk.Line)
				}
				seenLines++
				if chunk.Pod == "web-09" || chunk.Pod == "web-10" {
					seenUnhealthy[chunk.Pod] = true
				}
			}
		case <-deadline:
			t.Fatalf("timed out waiting for 8 pod lines + cap warning (lines=%d warn=%v)", seenLines, seenWarning)
		}
	}

doneCollect:
	cancel()
	// Drain channel until closed to confirm clean goroutine exit.
	drainDeadline := time.After(2 * time.Second)
	for {
		select {
		case _, ok := <-ch:
			if !ok {
				goto drained
			}
		case <-drainDeadline:
			t.Fatalf("StreamLogs channel did not close cleanly after context cancel")
		}
	}

drained:
	if !seenWarning {
		t.Errorf("expected pod-cap warning 'streaming 8 of 10 pods (unhealthy prioritized)'")
	}
	if !seenUnhealthy["web-09"] || !seenUnhealthy["web-10"] {
		t.Errorf("expected both unhealthy pods prioritized first, got %+v", seenUnhealthy)
	}
	r.mu.Lock()
	openedCount := len(r.openedStreams)
	allClosed := true
	for _, s := range r.openedStreams {
		if !s.closed.Load() {
			allClosed = false
		}
	}
	r.mu.Unlock()
	if openedCount != 8 {
		t.Errorf("expected exactly 8 capped pod streams, got %d", openedCount)
	}
	if !allClosed {
		t.Errorf("expected all %d opened log streams closed on cancel", openedCount)
	}

	// Single-pod 403 Forbidden fails immediately without spinning.
	r.logStreams["prod/forbidden-0"] = func(context.Context, engine.LogOptions) (io.ReadCloser, error) {
		return nil, fmt.Errorf("%w: pods/log denied", engine.ErrForbidden)
	}
	if _, err := orch.StreamLogs(context.Background(), engine.LogStreamOptions{
		Target: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "forbidden-0"},
		Follow: true,
	}); !errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on 403 pod log stream, got %v", err)
	}

	// Snapshot :logs supports --timestamps and --all-containers.
	r.docs[engine.GVRPods] = append(r.docs[engine.GVRPods], engine.ResourceDoc{
		APIVersion: "v1", Kind: "Pod",
		Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "multi-0"},
		Raw: map[string]any{
			"spec": map[string]any{
				"initContainers": []any{map[string]any{"name": "init-db"}},
				"containers":     []any{map[string]any{"name": "api"}, map[string]any{"name": "sidecar"}},
			},
		},
	})
	r.logStreams["prod/multi-0/init-db"] = func(_ context.Context, _ engine.LogOptions) (io.ReadCloser, error) {
		return newS3TrackCloser("init ready\n"), nil
	}
	r.logStreams["prod/multi-0/api"] = func(_ context.Context, _ engine.LogOptions) (io.ReadCloser, error) {
		return newS3TrackCloser("api listening\n"), nil
	}
	r.logStreams["prod/multi-0/sidecar"] = func(_ context.Context, _ engine.LogOptions) (io.ReadCloser, error) {
		return newS3TrackCloser("proxy up\n"), nil
	}
	snapView, err := orch.Dispatch(context.Background(), engine.Action{
		Kind:  engine.ActionCLI,
		Input: ":logs multi-0 -n prod --timestamps --all-containers",
	}, nil)
	if err != nil {
		t.Fatalf(":logs --timestamps --all-containers failed: %v", err)
	}
	if !strings.Contains(snapView.Narrative, "[multi-0/init-db]") || !strings.Contains(snapView.Narrative, "[multi-0/api]") || !strings.Contains(snapView.Narrative, "[multi-0/sidecar]") {
		t.Errorf("expected all containers prefixed in narrative, got:\n%s", snapView.Narrative)
	}
	r.mu.Lock()
	sawTS := false
	for _, c := range r.podLogCalls {
		if c.pod == "multi-0" && c.opts.Timestamps {
			sawTS = true
		}
	}
	r.mu.Unlock()
	if !sawTS {
		t.Errorf("expected Timestamps=true passed to PodLogs")
	}
}

// Scenarios 4.2 & 4.4: :helm lists latest revisions via FieldSelector type=helm.sh/release.v1,
// skips corrupt secrets with sanitized warning, never leaks config values, and :helm <release> renders history.
func TestOrchestratorHelmListHistoryCorruptSkipAndZeroValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const helmSecretVal = "SUPER_SECRET_HELM_VALUE_7731"
	r := newS3FullReader()
	r.docs[engine.GVRSecrets] = []engine.ResourceDoc{
		encodeTestHelmSecret(t, "sh.helm.release.v1.payments.v1", "prod", map[string]any{
			"name":      "payments",
			"version":   1,
			"namespace": "prod",
			"info":      map[string]any{"status": "superseded", "description": "Initial install"},
			"chart":     map[string]any{"metadata": map[string]any{"name": "payments", "version": "1.0.0", "appVersion": "2.0.0"}},
			"config":    map[string]any{"dbPassword": helmSecretVal},
			"manifest":  "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: payments-api\n",
		}),
		encodeTestHelmSecret(t, "sh.helm.release.v1.payments.v2", "prod", map[string]any{
			"name":      "payments",
			"version":   2,
			"namespace": "prod",
			"info":      map[string]any{"status": "deployed", "description": "Upgrade complete"},
			"chart":     map[string]any{"metadata": map[string]any{"name": "payments", "version": "1.1.0", "appVersion": "2.1.0"}},
			"config":    map[string]any{"dbPassword": helmSecretVal},
			"manifest":  "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: payments-api\n---\napiVersion: v1\nkind: Service\nmetadata:\n  name: payments-svc\n",
		}),
		{
			APIVersion: "v1", Kind: "Secret",
			Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "sh.helm.release.v1.corrupt.v1"},
			Raw: map[string]any{
				"type": "helm.sh/release.v1",
				"data": map[string]any{"release": "NOT_VALID_BASE64_OR_GZIP_$$$"},
			},
		},
	}

	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		ClusterContext: "prod",
		Namespace:      "prod",
	})

	listView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":helm -n prod"}, nil)
	if err != nil {
		t.Fatalf(":helm -n prod failed: %v", err)
	}
	if listView.SubMode != engine.ViewSubModeHelmList || len(listView.Rows) != 1 {
		t.Fatalf("expected 1 grouped release in ViewSubModeHelmList, got subMode=%q rows=%d", listView.SubMode, len(listView.Rows))
	}
	if !strings.Contains(strings.Join(listView.Rows[0].Cells, "|"), "payments|2|") {
		t.Errorf("expected latest revision 2 for payments, got cells=%v", listView.Rows[0].Cells)
	}
	if len(listView.Warnings) == 0 || !strings.Contains(listView.Warnings[0], "skipped 1 corrupt") {
		t.Errorf("expected corrupt skip count warning, got %v", listView.Warnings)
	}
	listJSON, _ := json.Marshal(listView)
	if strings.Contains(string(listJSON), helmSecretVal) || strings.Contains(string(listJSON), "NOT_VALID_BASE64") {
		t.Errorf(":helm list view leaked config values or raw corrupt payload: %s", string(listJSON))
	}

	// Verify FieldSelector type=helm.sh/release.v1 was passed.
	r.mu.Lock()
	sawFieldSel := false
	for _, opt := range r.listOptsSeen {
		if opt.FieldSelector == "type=helm.sh/release.v1" {
			sawFieldSel = true
		}
	}
	r.mu.Unlock()
	if !sawFieldSel {
		t.Errorf("expected :helm to list Secrets with FieldSelector=type=helm.sh/release.v1")
	}

	// History view via :helm payments -n prod.
	histView, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":helm payments -n prod"}, nil)
	if err != nil {
		t.Fatalf(":helm payments -n prod failed: %v", err)
	}
	if histView.SubMode != engine.ViewSubModeHelmHistory || len(histView.Rows) != 2 {
		t.Fatalf("expected 2 revisions in ViewSubModeHelmHistory, got subMode=%q rows=%d", histView.SubMode, len(histView.Rows))
	}
	if !strings.Contains(histView.Narrative, "payments-api") || !strings.Contains(histView.Narrative, "payments-svc") {
		t.Errorf("expected manifest resource inventory in narrative, got:\n%s", histView.Narrative)
	}
	histJSON, _ := json.Marshal(histView)
	if strings.Contains(string(histJSON), helmSecretVal) {
		t.Errorf(":helm history view leaked config values")
	}
}

// Scenarios 4.1, 4.2, 4.4, 7.1-7.3, 8.1: Contextual DrillDown chains, :pf management,
// and PrepareRemoteExec / PrepareRemoteDebug policy + RBAC + input + capability guards.
func TestOrchestratorDrillDownChainsAndPortForwardAndRemoteExecAuth(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newS3FullReader()
	r.docs[engine.GVRDeployments] = []engine.ResourceDoc{{
		APIVersion: "apps/v1", Kind: "Deployment",
		Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "api"}}}},
	}}
	r.docs[engine.GVRCronJobs] = []engine.ResourceDoc{{
		APIVersion: "batch/v1", Kind: "CronJob",
		Ref: engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "nightly"},
	}}
	r.docs[engine.GVRJobs] = []engine.ResourceDoc{{
		APIVersion: "batch/v1", Kind: "Job",
		Ref:       engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "prod", Name: "nightly-28900"},
		OwnerRefs: []engine.OwnerRef{{Kind: "CronJob", Name: "nightly"}},
	}}
	r.docs[engine.GVRPods] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
			Labels: map[string]string{"app": "api"},
			Raw: map[string]any{
				"spec": map[string]any{
					"nodeName":            "worker-1",
					"initContainers":      []any{map[string]any{"name": "init-cfg", "image": "busybox:1.36"}},
					"containers":          []any{map[string]any{"name": "app", "image": "api:v1"}},
					"ephemeralContainers": []any{map[string]any{"name": "debugger-1", "image": "busybox:1.36"}},
				},
				"status": map[string]any{
					"phase":             "Running",
					"containerStatuses": []any{map[string]any{"name": "app", "ready": true, "restartCount": int64(1), "state": map[string]any{"running": map[string]any{}}}},
				},
			},
		},
		{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "ep-only-pod"},
			Labels: map[string]string{"app": "other"},
			Raw:    map[string]any{"spec": map[string]any{"nodeName": "worker-2"}},
		},
	}
	r.docs[engine.GVRServices] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Service",
		Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "api-svc"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "api"}}},
	}}
	r.docs[engine.GVREndpointSlices] = []engine.ResourceDoc{{
		APIVersion: "discovery.k8s.io/v1", Kind: "EndpointSlice",
		Ref:    engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "prod", Name: "api-svc-123"},
		Labels: map[string]string{"kubernetes.io/service-name": "api-svc"},
		Raw: map[string]any{
			"endpoints": []any{
				map[string]any{"targetRef": map[string]any{"kind": "Pod", "name": "ep-only-pod"}},
			},
		},
	}}
	r.docs[engine.GVRIngresses] = []engine.ResourceDoc{{
		APIVersion: "networking.k8s.io/v1", Kind: "Ingress",
		Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "prod", Name: "api-ing"},
		Raw: map[string]any{
			"spec": map[string]any{
				"rules": []any{
					map[string]any{
						"http": map[string]any{
							"paths": []any{
								map[string]any{
									"backend": map[string]any{
										"service": map[string]any{"name": "api-svc"},
									},
								},
							},
						},
					},
				},
			},
		},
	}}
	widgetGVR := engine.GVR{Group: "acme.io", Version: "v1", Resource: "widgets"}
	r.docs[engine.GVRCustomResourceDefs] = []engine.ResourceDoc{{
		APIVersion: "apiextensions.k8s.io/v1", Kind: "CustomResourceDefinition",
		Ref: engine.ResourceRef{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions", Name: "widgets.acme.io"},
		Raw: map[string]any{
			"spec": map[string]any{
				"group": "acme.io",
				"scope": "Namespaced",
				"names": map[string]any{"plural": "widgets"},
				"versions": []any{
					map[string]any{"name": "v1", "served": true, "storage": true},
				},
			},
		},
	}}
	r.docs[widgetGVR] = []engine.ResourceDoc{{
		APIVersion: "acme.io/v1", Kind: "Widget",
		Ref: engine.ResourceRef{Group: "acme.io", Version: "v1", Resource: "widgets", Namespace: "prod", Name: "w-1"},
	}}
	r.docs[engine.GVREvents] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Event",
			Ref: engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-live"},
			Raw: map[string]any{
				"involvedObject": map[string]any{"apiVersion": "v1", "kind": "Pod", "namespace": "prod", "name": "api-0"},
			},
		},
		{
			APIVersion: "v1", Kind: "Event",
			Ref: engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-gone"},
			Raw: map[string]any{
				"involvedObject": map[string]any{"apiVersion": "v1", "kind": "Pod", "namespace": "prod", "name": "deleted-pod"},
			},
		},
	}

	pfMgr := newS3FakePFMgr()
	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(auditPath))
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:             r,
		PolicyGate:         gate,
		PortForwardManager: pfMgr,
		ClusterContext:     "staging",
		Namespace:          "prod",
	})

	// 1. Deployment -> Pods.
	vDep, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"})
	if err != nil || len(vDep.Rows) != 1 || vDep.Rows[0].Ref == nil || vDep.Rows[0].Ref.Name != "api-0" {
		t.Fatalf("Deploy->Pods drill-down failed: view=%+v err=%v", vDep, err)
	}
	// 2. CronJob -> Jobs.
	vCJ, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "nightly"})
	if err != nil || len(vCJ.Rows) != 1 || vCJ.Rows[0].Ref.Name != "nightly-28900" {
		t.Fatalf("CronJob->Jobs drill-down failed: view=%+v err=%v", vCJ, err)
	}
	// 3. Pod -> Containers (init + regular + ephemeral).
	vCont, err := orch.DrillDown(ctx, engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"})
	if err != nil || vCont.SubMode != engine.ViewSubModeContainerList || len(vCont.Rows) != 3 {
		t.Fatalf("Pod->Containers drill-down failed: sub=%q rows=%d err=%v", vCont.SubMode, len(vCont.Rows), err)
	}
	// 4. Node -> Pods (only worker-1 pod).
	vNode, err := orch.DrillDown(ctx, engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "worker-1"})
	if err != nil || len(vNode.Rows) != 1 || vNode.Rows[0].Ref.Name != "api-0" {
		t.Fatalf("Node->Pods drill-down failed: rows=%d err=%v", len(vNode.Rows), err)
	}
	// 5. Service -> Pods (EndpointSlices union selector -> both api-0 and ep-only-pod).
	vSvc, err := orch.DrillDown(ctx, engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "api-svc"})
	if err != nil || len(vSvc.Rows) != 2 {
		t.Fatalf("Service->Pods union drill-down failed: rows=%d err=%v", len(vSvc.Rows), err)
	}
	// 6. Ingress -> Backing Pods.
	vIng, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "prod", Name: "api-ing"})
	if err != nil || len(vIng.Rows) != 2 {
		t.Fatalf("Ingress->Pods drill-down failed: rows=%d err=%v", len(vIng.Rows), err)
	}
	// 7. CRD -> Live Instances + 403 RBAC denial.
	vCRD, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions", Name: "widgets.acme.io"})
	if err != nil || len(vCRD.Rows) != 1 || vCRD.Rows[0].Ref.Name != "w-1" {
		t.Fatalf("CRD->Instances drill-down failed: view=%+v err=%v", vCRD, err)
	}
	r.listErrByGVR[widgetGVR] = fmt.Errorf("%w: widgets forbidden", engine.ErrForbidden)
	if _, err := orch.DrillDown(ctx, engine.ResourceRef{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions", Name: "widgets.acme.io"}); !errors.Is(err, engine.ErrForbidden) {
		t.Fatalf("expected ErrForbidden on RBAC-denied CRD drill-down, got %v", err)
	}
	delete(r.listErrByGVR, widgetGVR)

	// 8. Event -> InvolvedObject (live + clean 404).
	vEv, err := orch.DrillDown(ctx, engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-live"})
	if err != nil || vEv.SubMode != engine.ViewSubModeDescribe || vEv.Target == nil || vEv.Target.Name != "api-0" {
		t.Fatalf("Event->InvolvedObject live drill-down failed: view=%+v err=%v", vEv, err)
	}
	if _, err := orch.DrillDown(ctx, engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-gone"}); !errors.Is(err, engine.ErrNotFound) {
		t.Fatalf("expected ErrNotFound for deleted Event involvedObject, got %v", err)
	}

	// 9. Port-forward :pf start, list, invalid port rejection, stop.
	if _, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":pf svc/api-svc 18080:70000 -n prod"}, nil); err == nil {
		t.Fatalf("expected invalid port error for 70000")
	}
	pfStart, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":pf svc/api-svc 18080:8080 -n prod"}, nil)
	if err != nil || pfStart.SubMode != engine.ViewSubModePortForwardList || len(pfStart.Rows) != 1 {
		t.Fatalf(":pf start failed: view=%+v err=%v", pfStart, err)
	}
	pfID := pfStart.Rows[0].ID
	pfStopped, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":pf stop " + pfID}, nil)
	if err != nil || len(pfStopped.Rows) != 0 {
		t.Fatalf(":pf stop failed: view=%+v err=%v", pfStopped, err)
	}

	// 10. PrepareRemoteExec / PrepareRemoteDebug guards.
	// Blocked in observe mode with *policy.DeniedError.
	_, err = orch.PrepareRemoteExec(ctx, engine.ExecRequest{Namespace: "prod", Pod: "api-0"})
	var denied *policy.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *policy.DeniedError for PrepareRemoteExec in observe mode, got %v", err)
	}
	// Invalid image ref rejected before cluster calls even in propose mode.
	if err := gate.SetContextMode("staging", engine.PolicyPropose); err != nil {
		t.Fatalf("SetContextMode: %v", err)
	}
	if _, err := orch.PrepareRemoteDebug(ctx, engine.DebugRequest{Namespace: "prod", Pod: "api-0", Image: "bad image;id"}); err == nil {
		t.Fatalf("expected malformed image ref rejection")
	}
	// Legacy cluster without EphemeralContainers rejected cleanly.
	r.caps.EphemeralContainers = false
	if _, err := orch.PrepareRemoteDebug(ctx, engine.DebugRequest{Namespace: "prod", Pod: "api-0", Image: "busybox:1.36"}); err == nil || !strings.Contains(strings.ToLower(err.Error()), "ephemeral") {
		t.Fatalf("expected unsupported EphemeralContainers error, got %v", err)
	}
	r.caps.EphemeralContainers = true

	// Propose + CanI allowed succeeds and records session-started audit.
	execReq, err := orch.PrepareRemoteExec(ctx, engine.ExecRequest{Namespace: "prod", Pod: "api-0"})
	if err != nil || execReq.Container != "app" || len(execReq.Command) == 0 {
		t.Fatalf("PrepareRemoteExec failed: req=%+v err=%v", execReq, err)
	}
	dbgReq, err := orch.PrepareRemoteDebug(ctx, engine.DebugRequest{Namespace: "prod", Pod: "api-0", Image: "busybox:1.36", TargetContainer: "app"})
	if err != nil || dbgReq.Profile != "restricted" {
		t.Fatalf("PrepareRemoteDebug failed: req=%+v err=%v", dbgReq, err)
	}
}

// Scenario 1.2: BoundedListReader truncation surfaces subtitle notice and persists across :sort.
func TestOrchestratorListBoundedTruncationSubtitle(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newS3FullReader()
	r.boundedMeta = &engine.ListMeta{Truncated: true, ItemCount: 5000}
	r.docs[engine.GVRPods] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Pod",
		Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
	}}
	orch := orchestrator.New(orchestrator.Dependencies{
		Reader:         r,
		ClusterContext: "prod",
		Namespace:      "prod",
	})

	view, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":po -n prod"}, nil)
	if err != nil {
		t.Fatalf(":po failed: %v", err)
	}
	wantSub := "showing 5000+ items — narrow namespace or filter"
	if !strings.Contains(view.Subtitle, wantSub) {
		t.Fatalf("expected truncation subtitle %q, got %q", wantSub, view.Subtitle)
	}
	sorted, err := orch.Dispatch(ctx, engine.Action{Kind: engine.ActionCLI, Input: ":sort name:desc"}, nil)
	if err != nil {
		t.Fatalf(":sort failed: %v", err)
	}
	if !strings.Contains(sorted.Subtitle, wantSub) {
		t.Fatalf("expected truncation subtitle preserved across :sort, got %q", sorted.Subtitle)
	}
}
