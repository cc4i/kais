package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
)

type s3CLIFakeReader struct {
	mu sync.Mutex

	docs        map[engine.GVR][]engine.ResourceDoc
	caps        *engine.ServerCapabilities
	applyCalls  int
	deleteCalls int
	createCalls int
	evictCalls  int
	pdbBlocker  bool
	pdbWarnings []string
	logStreams  map[string]func(context.Context, engine.LogOptions) (io.ReadCloser, error)
	podLogOpts  []engine.LogOptions
	canICalls   []string
}

func newS3CLIFakeReader() *s3CLIFakeReader {
	return &s3CLIFakeReader{
		docs:       make(map[engine.GVR][]engine.ResourceDoc),
		logStreams: make(map[string]func(context.Context, engine.LogOptions) (io.ReadCloser, error)),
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

func (r *s3CLIFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	cp := *r.caps
	return &cp, nil
}

func (r *s3CLIFakeReader) ResolveGVR(_ context.Context, kindOrShort string) (engine.GVR, error) {
	switch strings.ToLower(strings.TrimSpace(kindOrShort)) {
	case "po", "pod", "pods":
		return engine.GVRPods, nil
	case "deploy", "deployment", "deployments":
		return engine.GVRDeployments, nil
	case "sts", "statefulset", "statefulsets":
		return engine.GVRStatefulSets, nil
	case "ds", "daemonset", "daemonsets":
		return engine.GVRDaemonSets, nil
	case "no", "node", "nodes":
		return engine.GVRNodes, nil
	case "svc", "service", "services":
		return engine.GVRServices, nil
	case "sec", "secret", "secrets":
		return engine.GVRSecrets, nil
	case "cj", "cronjob", "cronjobs":
		return engine.GVRCronJobs, nil
	case "job", "jobs":
		return engine.GVRJobs, nil
	case "ns", "namespace", "namespaces":
		return engine.GVRNamespaces, nil
	default:
		return engine.GVR{}, fmt.Errorf("unknown resource %q", kindOrShort)
	}
}

func (r *s3CLIFakeReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	if len(candidates) == 0 {
		return engine.GVR{}, false, nil
	}
	return candidates[0], true, nil
}

func (r *s3CLIFakeReader) Get(_ context.Context, gvr engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range r.docs[gvr] {
		if d.Ref.Name == name && (ns == "" || d.Ref.Namespace == ns) {
			cp := d
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("%w: %s %s/%s", engine.ErrNotFound, gvr.String(), ns, name)
}

func (r *s3CLIFakeReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []engine.ResourceDoc
	for _, d := range r.docs[gvr] {
		if opts.Namespace != "" && d.Ref.Namespace != opts.Namespace {
			continue
		}
		out = append(out, d)
	}
	return out, nil
}

func (r *s3CLIFakeReader) Describe(_ context.Context, gvr engine.GVR, ns, name string) (string, error) {
	return fmt.Sprintf("%s %s/%s", gvr.String(), ns, name), nil
}

func (r *s3CLIFakeReader) PodLogs(ctx context.Context, ns, pod, container string, opts engine.LogOptions) (io.ReadCloser, error) {
	r.mu.Lock()
	r.podLogOpts = append(r.podLogOpts, opts)
	fn := r.logStreams[ns+"/"+pod+"/"+container]
	if fn == nil {
		fn = r.logStreams[ns+"/"+pod]
	}
	r.mu.Unlock()
	if fn != nil {
		return fn(ctx, opts)
	}
	return io.NopCloser(strings.NewReader(fmt.Sprintf("ok %s/%s\n", pod, container))), nil
}

func (r *s3CLIFakeReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{Available: false}, nil
}

func (r *s3CLIFakeReader) CanI(_ context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	r.mu.Lock()
	r.canICalls = append(r.canICalls, ns+"|"+gvr.String()+"|"+name+"|"+verb)
	r.mu.Unlock()
	return true, nil
}

func (r *s3CLIFakeReader) DryRunPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, patchType engine.PatchType) (*engine.PatchPreview, error) {
	pre := fmt.Sprintf("apiVersion: %s\nkind: Resource\nmetadata:\n  name: %s\n  namespace: %s\nspec:\n  replicas: 3\n", gvr.Version, name, ns)
	if gvr == engine.GVRNodes {
		pre = fmt.Sprintf("apiVersion: v1\nkind: Node\nmetadata:\n  name: %s\nspec:\n  unschedulable: false\n", name)
	}
	return &engine.PatchPreview{
		Target:          engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:       patchType,
		PreApplyYAML:    pre,
		PostApplyYAML:   pre + "# updated\n",
		UnifiedDiff:     "-old\n+patch: " + string(patch),
		AppliedPatch:    string(patch),
		ResourceVersion: "rv-1",
		DryRunPassed:    true,
	}, nil
}

func (r *s3CLIFakeReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, _ []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	r.mu.Lock()
	r.applyCalls++
	r.mu.Unlock()
	return &engine.ResourceDoc{
		Ref:     engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		Version: "rv-2",
	}, nil
}

func (r *s3CLIFakeReader) Delete(_ context.Context, _ engine.GVR, _, _ string, opts engine.DeleteOptions) error { //nolint:unparam // implements engine.ClusterMutator
	if opts.DryRun {
		return nil
	}
	r.mu.Lock()
	r.deleteCalls++
	r.mu.Unlock()
	return nil
}

func (r *s3CLIFakeReader) Create(_ context.Context, gvr engine.GVR, ns string, obj map[string]any, dryRun bool) (*engine.ResourceDoc, error) { //nolint:unparam // implements engine.ClusterMutator
	if !dryRun {
		r.mu.Lock()
		r.createCalls++
		r.mu.Unlock()
	}
	meta, _ := obj["metadata"].(map[string]any)
	return &engine.ResourceDoc{
		Ref: engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: fmt.Sprint(meta["name"])},
	}, nil
}

func (r *s3CLIFakeReader) EvictPod(_ context.Context, _, _ string, _ *int64, dryRun bool) error { //nolint:unparam // implements engine.ClusterMutator
	if !dryRun {
		r.mu.Lock()
		r.evictCalls++
		r.mu.Unlock()
	}
	return nil
}

func (r *s3CLIFakeReader) EvaluatePDBBlockers(_ context.Context, _ engine.GVR, _, _, _ string) ([]string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.pdbWarnings...), r.pdbBlocker
}

func (r *s3CLIFakeReader) Close() {}

type s3CLIFakeExec struct {
	mu        sync.Mutex
	execReqs  []engine.ExecRequest
	debugReqs []engine.DebugRequest
}

func (e *s3CLIFakeExec) Exec(_ context.Context, req engine.ExecRequest, streams engine.TTYStreams) error {
	e.mu.Lock()
	e.execReqs = append(e.execReqs, req)
	e.mu.Unlock()
	if streams.Stdout != nil {
		_, _ = fmt.Fprintf(streams.Stdout, "exec-ok %s/%s:%s\n", req.Namespace, req.Pod, req.Container)
	}
	return nil
}

func (e *s3CLIFakeExec) Debug(_ context.Context, req engine.DebugRequest, streams engine.TTYStreams) (string, error) {
	e.mu.Lock()
	e.debugReqs = append(e.debugReqs, req)
	e.mu.Unlock()
	if streams.Stdout != nil {
		_, _ = fmt.Fprintf(streams.Stdout, "debug-ok %s/%s:%s\n", req.Namespace, req.Pod, req.Image)
	}
	return "debugger-abc123", nil
}

type s3CLIFakePF struct {
	mu      sync.Mutex
	seq     int
	entries map[string]engine.PortForwardInfo
	closed  bool
}

func newS3CLIFakePF() *s3CLIFakePF {
	return &s3CLIFakePF{entries: make(map[string]engine.PortForwardInfo)}
}

func (p *s3CLIFakePF) Start(_ context.Context, req engine.PortForwardRequest) (engine.PortForwardInfo, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	id := fmt.Sprintf("pf-%d", p.seq)
	lp := req.LocalPort
	if lp == 0 {
		lp = 40000 + p.seq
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

func (p *s3CLIFakePF) Stop(id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, ok := p.entries[id]; !ok {
		return fmt.Errorf("not found: %s", id)
	}
	delete(p.entries, id)
	return nil
}

func (p *s3CLIFakePF) List(ctxName string) []engine.PortForwardInfo {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []engine.PortForwardInfo
	for _, info := range p.entries {
		if ctxName == "" || info.Context == ctxName {
			out = append(out, info)
		}
	}
	return out
}

func (p *s3CLIFakePF) CloseContext(string) {}
func (p *s3CLIFakePF) CloseAll() {
	p.mu.Lock()
	p.closed = true
	clear(p.entries)
	p.mu.Unlock()
}

func writeS3ConfigDir(t *testing.T, yamlContent string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "kais.yaml"), []byte(yamlContent), 0o600); err != nil {
		t.Fatalf("write kais.yaml: %v", err)
	}
	return dir
}

func encodeCLIHelmSecret(t *testing.T, secretName, ns string, payload map[string]any) engine.ResourceDoc {
	t.Helper()
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal helm: %v", err)
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write(rawJSON)
	_ = gz.Close()
	inner := base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	outer := base64.StdEncoding.EncodeToString([]byte(inner))
	return engine.ResourceDoc{
		APIVersion: "v1", Kind: "Secret",
		Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: ns, Name: secretName},
		Raw: map[string]any{"type": "helm.sh/release.v1", "data": map[string]any{"release": outer}},
	}
}

func TestCLIS3Tier0OpsWithZeroAIKeysAndPolicyGuards(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	observeDir := writeS3ConfigDir(t, "apiVersion: kais.io/v1alpha1\npolicy:\n  defaultMode: observe\n")
	proposeDir := writeS3ConfigDir(t, "apiVersion: kais.io/v1alpha1\npolicy:\n  defaultMode: propose\n")

	seedReader := func() *s3CLIFakeReader {
		r := newS3CLIFakeReader()
		r.docs[engine.GVRDeployments] = []engine.ResourceDoc{{
			APIVersion: "apps/v1", Kind: "Deployment",
			Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"},
			Raw: map[string]any{"spec": map[string]any{"replicas": int64(3)}},
		}}
		r.docs[engine.GVRPods] = []engine.ResourceDoc{
			{
				APIVersion: "v1", Kind: "Pod",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "default", Name: "app-0"},
				Raw:       map[string]any{"spec": map[string]any{"nodeName": "worker-1"}},
				OwnerRefs: []engine.OwnerRef{{Kind: "ReplicaSet", Name: "app-rs"}},
			},
			{
				APIVersion: "v1", Kind: "Pod",
				Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "ds-0"},
				Raw:       map[string]any{"spec": map[string]any{"nodeName": "worker-1"}},
				OwnerRefs: []engine.OwnerRef{{Kind: "DaemonSet", Name: "ds"}},
			},
		}
		r.docs[engine.GVRNodes] = []engine.ResourceDoc{{
			APIVersion: "v1", Kind: "Node",
			Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "worker-1"},
			Raw: map[string]any{"spec": map[string]any{}},
		}}
		r.docs[engine.GVRCronJobs] = []engine.ResourceDoc{{
			APIVersion: "batch/v1", Kind: "CronJob", UID: "cj-1",
			Ref: engine.ResourceRef{Group: "batch", Version: "v1", Resource: "cronjobs", Namespace: "prod", Name: "nightly"},
			Raw: map[string]any{"spec": map[string]any{"jobTemplate": map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{}}}}}},
		}}
		return r
	}

	// 1. Observe mode & --readonly fail closed with 0 mutations.
	rObs := seedReader()
	for _, args := range [][]string{
		{"--config", observeDir, "scale", "deploy/api", "5", "-n", "prod", "--yes"},
		{"--config", proposeDir, "--readonly", "restart", "deploy/api", "-n", "prod"},
		{"--config", observeDir, "delete", "pod/app-0", "-n", "default", "--yes"},
		{"--config", observeDir, "cordon", "worker-1", "--yes"},
		{"--config", observeDir, "uncordon", "worker-1", "--yes"},
		{"--config", observeDir, "drain", "worker-1", "--ignore-daemonsets", "--yes"},
		{"--config", observeDir, "trigger", "cj/nightly", "-n", "prod", "--yes"},
	} {
		var stdout, stderr bytes.Buffer
		err := runMain(ctx, cliDeps{
			stdout:        &stdout,
			stderr:        &stderr,
			auditPath:     filepath.Join(t.TempDir(), "audit.jsonl"),
			readerFactory: func(_, _ string) (engine.ClusterReader, string, error) { return rObs, "prod", nil },
		}, args)
		var denied *policy.DeniedError
		if !errors.As(err, &denied) {
			t.Errorf("args=%v expected *policy.DeniedError, got %v", args, err)
		}
	}
	if rObs.applyCalls != 0 || rObs.deleteCalls != 0 || rObs.createCalls != 0 || rObs.evictCalls != 0 {
		t.Fatalf("blocked ops mutated cluster: apply=%d del=%d create=%d evict=%d", rObs.applyCalls, rObs.deleteCalls, rObs.createCalls, rObs.evictCalls)
	}

	// 2. Propose mode with ZERO AI keys: scale/restart/delete/cordon/uncordon/drain/trigger + PDB --force.
	rProp := seedReader()
	auditPath := filepath.Join(t.TempDir(), "audit-propose.jsonl")
	runPropose := func(args ...string) (string, error) {
		var stdout, stderr bytes.Buffer
		fullArgs := append([]string{"--config", proposeDir}, args...)
		err := runMain(ctx, cliDeps{
			stdout:        &stdout,
			stderr:        &stderr,
			auditPath:     auditPath,
			readerFactory: func(_, _ string) (engine.ClusterReader, string, error) { return rProp, "staging", nil },
		}, fullArgs)
		return stdout.String(), err
	}

	outJSON, err := runPropose("scale", "deploy/api", "5", "-n", "prod", "--yes", "--format", "json")
	if err != nil {
		t.Fatalf("scale --yes --format json failed: %v", err)
	}
	var spec engine.ViewSpec
	if err := json.Unmarshal([]byte(outJSON), &spec); err != nil {
		t.Fatalf("invalid JSON from scale: %v\n%s", err, outJSON)
	}
	if spec.ConfirmOutcome != "applied" || spec.AuditID == "" {
		t.Fatalf("expected applied outcome with auditId, got %+v", spec)
	}

	// Reject via --no.
	rejJSON, err := runPropose("scale", "deploy/api", "4", "-n", "prod", "--no", "--format", "json")
	if err != nil {
		t.Fatalf("scale --no failed: %v", err)
	}
	var rejSpec engine.ViewSpec
	if err := json.Unmarshal([]byte(rejJSON), &rejSpec); err != nil || rejSpec.ConfirmOutcome != "rejected" {
		t.Fatalf("expected rejected outcome, got %+v err=%v", rejSpec, err)
	}

	// PDB blocker requires --force under --yes.
	rProp.pdbBlocker = true
	rProp.pdbWarnings = []string{"PDB prod/api-pdb disruptionsAllowed=0"}
	if _, err := runPropose("scale", "deploy/api", "1", "-n", "prod", "--yes"); err == nil {
		t.Fatalf("expected PDB blocker refusal without --force")
	}
	if _, err := runPropose("scale", "deploy/api", "1", "-n", "prod", "--yes", "--force"); err != nil {
		t.Fatalf("expected scale --yes --force to succeed: %v", err)
	}
	rProp.pdbBlocker = false
	rProp.pdbWarnings = nil

	// Cluster-scoped cordon works even when -n prod is provided.
	for _, cmdArgs := range [][]string{
		{"restart", "deploy/api", "-n", "prod", "--yes"},
		{"delete", "pod/app-0", "-n", "default", "--yes"},
		{"cordon", "worker-1", "-n", "prod", "--yes"},
		{"uncordon", "worker-1", "--yes"},
		{"drain", "worker-1", "--ignore-daemonsets", "--timeout", "100ms", "--yes"},
		{"trigger", "cj/nightly", "-n", "prod", "--yes"},
	} {
		if _, err := runPropose(cmdArgs...); err != nil {
			t.Errorf("%v failed: %v", cmdArgs, err)
		}
	}
	if rProp.deleteCalls != 1 || rProp.createCalls != 1 || rProp.evictCalls != 1 {
		t.Fatalf("unexpected mutation counts: del=%d create=%d evict=%d", rProp.deleteCalls, rProp.createCalls, rProp.evictCalls)
	}

	// Protected delete fails closed even in propose mode.
	_, err = runPropose("delete", "secret/db-creds", "-n", "prod", "--yes")
	var denied *policy.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *policy.DeniedError for delete secret, got %v", err)
	}
}

func TestCLIS3LogsFollowStreamingAndSnapshotFlags(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newS3CLIFakeReader()
	r.docs[engine.GVRDeployments] = []engine.ResourceDoc{{
		APIVersion: "apps/v1", Kind: "Deployment",
		Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "web"},
		Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "web"}}}},
	}}
	r.docs[engine.GVRPods] = []engine.ResourceDoc{
		{
			APIVersion: "v1", Kind: "Pod",
			Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-0"},
			Labels: map[string]string{"app": "web"},
			Raw: map[string]any{
				"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}, map[string]any{"name": "sidecar"}}},
			},
		},
	}
	r.logStreams["prod/web-0/app"] = func(context.Context, engine.LogOptions) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("Authorization: Bearer secret-cli-tok-123\nready\n")), nil
	}
	r.logStreams["prod/web-0/sidecar"] = func(context.Context, engine.LogOptions) (io.ReadCloser, error) {
		return io.NopCloser(strings.NewReader("sidecar ok\n")), nil
	}

	cfgDir := writeS3ConfigDir(t, "apiVersion: kais.io/v1alpha1\n")

	// 1. Live follow streaming with scrubbing.
	var stdout, stderr bytes.Buffer
	err := runMain(ctx, cliDeps{
		stdout:        &stdout,
		stderr:        &stderr,
		auditPath:     filepath.Join(t.TempDir(), "audit.jsonl"),
		readerFactory: func(_, _ string) (engine.ClusterReader, string, error) { return r, "prod", nil },
	}, []string{"--config", cfgDir, "logs", "deploy/web", "-n", "prod", "-f"})
	if err != nil {
		t.Fatalf("logs -f failed: %v", err)
	}
	if strings.Contains(stdout.String(), "secret-cli-tok-123") {
		t.Fatalf("logs -f leaked bearer token: %s", stdout.String())
	}
	if !strings.Contains(stdout.String(), "[web-0/app]") {
		t.Fatalf("logs -f missing [pod/container] prefix: %s", stdout.String())
	}

	// 2. JSON streaming NDJSON output.
	stdout.Reset()
	err = runMain(ctx, cliDeps{
		stdout:        &stdout,
		stderr:        &stderr,
		auditPath:     filepath.Join(t.TempDir(), "audit.jsonl"),
		readerFactory: func(_, _ string) (engine.ClusterReader, string, error) { return r, "prod", nil },
	}, []string{"--config", cfgDir, "logs", "deploy/web", "-n", "prod", "-f", "--format", "json"})
	if err != nil {
		t.Fatalf("logs -f --format json failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	if len(lines) == 0 {
		t.Fatalf("expected NDJSON chunks")
	}
	var firstChunk engine.LogStreamChunk
	if err := json.Unmarshal([]byte(lines[0]), &firstChunk); err != nil {
		t.Fatalf("invalid NDJSON chunk %q: %v", lines[0], err)
	}

	// 3. Snapshot logs with --timestamps --all-containers --tail 50 --format md.
	stdout.Reset()
	err = runMain(ctx, cliDeps{
		stdout:        &stdout,
		stderr:        &stderr,
		auditPath:     filepath.Join(t.TempDir(), "audit.jsonl"),
		readerFactory: func(_, _ string) (engine.ClusterReader, string, error) { return r, "prod", nil },
	}, []string{"--config", cfgDir, "logs", "web-0", "-n", "prod", "--timestamps", "--all-containers", "--tail", "50", "--format", "md"})
	if err != nil {
		t.Fatalf("logs snapshot --timestamps --all-containers failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "[web-0/app]") || !strings.Contains(stdout.String(), "[web-0/sidecar]") {
		t.Fatalf("expected all-containers output, got:\n%s", stdout.String())
	}
}

func TestCLIS3HelmListAndHistoryFormats(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	const helmSecret = "HELM_CLI_SECRET_4412"
	r := newS3CLIFakeReader()
	r.docs[engine.GVRSecrets] = []engine.ResourceDoc{
		encodeCLIHelmSecret(t, "sh.helm.release.v1.payments.v2", "prod", map[string]any{
			"name":      "payments",
			"version":   2,
			"namespace": "prod",
			"info":      map[string]any{"status": "deployed"},
			"chart":     map[string]any{"metadata": map[string]any{"name": "payments", "version": "1.2.0", "appVersion": "2.2.0"}},
			"config":    map[string]any{"token": helmSecret},
			"manifest":  "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: payments-api\n",
		}),
	}
	cfgDir := writeS3ConfigDir(t, "apiVersion: kais.io/v1alpha1\n")

	for _, format := range []string{"table", "json", "md"} {
		var stdout, stderr bytes.Buffer
		err := runMain(ctx, cliDeps{
			stdout:        &stdout,
			stderr:        &stderr,
			auditPath:     filepath.Join(t.TempDir(), "audit.jsonl"),
			readerFactory: func(_, _ string) (engine.ClusterReader, string, error) { return r, "prod", nil },
		}, []string{"--config", cfgDir, "helm", "-n", "prod", "--format", format})
		if err != nil {
			t.Fatalf("helm --format %s failed: %v", format, err)
		}
		if !strings.Contains(stdout.String(), "payments") || strings.Contains(stdout.String(), helmSecret) {
			t.Errorf("helm --format %s unexpected output:\n%s", format, stdout.String())
		}
	}

	var histOut, stderr bytes.Buffer
	if err := runMain(ctx, cliDeps{
		stdout:        &histOut,
		stderr:        &stderr,
		auditPath:     filepath.Join(t.TempDir(), "audit.jsonl"),
		readerFactory: func(_, _ string) (engine.ClusterReader, string, error) { return r, "prod", nil },
	}, []string{"--config", cfgDir, "helm", "payments", "-n", "prod"}); err != nil {
		t.Fatalf("helm payments history failed: %v", err)
	}
	if !strings.Contains(histOut.String(), "payments-api") {
		t.Fatalf("expected manifest inventory in helm history:\n%s", histOut.String())
	}
}

func TestCLIS3PortForwardAndRemoteContextOptionsWiring(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r := newS3CLIFakeReader()
	r.docs[engine.GVRServices] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Service",
		Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "api-svc"},
	}}
	pf := newS3CLIFakePF()
	cfgDir := writeS3ConfigDir(t, "apiVersion: kais.io/v1alpha1\nremote:\n  hubble:\n    autoPortForward: true\n    tls: false\n")

	// Verify KubeContextOptions wiring (UseInformers=false, non-nil DialHook, PortForwardManager, HubbleConfig).
	var gotOpts k8s.KubeContextOptions
	var gotOptsCalled bool
	var listOut, stderr bytes.Buffer
	err := runMain(ctx, cliDeps{
		stdout:             &listOut,
		stderr:             &stderr,
		auditPath:          filepath.Join(t.TempDir(), "audit.jsonl"),
		portForwardManager: pf,
		contextManagerWithOptsFactory: func(_, _ string, opts k8s.KubeContextOptions) (engine.ContextManager, error) {
			gotOptsCalled = true
			gotOpts = opts
			return &fakeCLICtxMgr{cur: "prod", reader: r}, nil
		},
	}, []string{"--config", cfgDir, "pf", "list", "--format", "json"})
	if err != nil {
		t.Fatalf("pf list failed: %v", err)
	}
	if !gotOptsCalled || gotOpts.UseInformers || gotOpts.DialHook == nil || gotOpts.PortForwardManager == nil || gotOpts.HubbleConfig == nil {
		t.Fatalf("unexpected KubeContextOptions wiring: called=%v opts=%+v", gotOptsCalled, gotOpts)
	}

	// Start port-forward with a short-lived context so wait loop exits cleanly on cancel.
	pfCtx, pfCancel := context.WithTimeout(ctx, 80*time.Millisecond)
	defer pfCancel()
	var startOut bytes.Buffer
	err = runMain(pfCtx, cliDeps{
		stdout:             &startOut,
		stderr:             &stderr,
		auditPath:          filepath.Join(t.TempDir(), "audit.jsonl"),
		portForwardManager: pf,
		readerFactory:      func(_, _ string) (engine.ClusterReader, string, error) { return r, "prod", nil },
	}, []string{"--config", cfgDir, "pf", "svc/api-svc", "18080:8080", "-n", "prod"})
	if err != nil {
		t.Fatalf("pf start failed: %v", err)
	}
	if !strings.Contains(startOut.String(), "127.0.0.1:18080") {
		t.Fatalf("expected 127.0.0.1:18080 in pf output:\n%s", startOut.String())
	}

	// pf stop <id> stops the active tunnel.
	active := pf.List("prod")
	if len(active) != 1 {
		t.Fatalf("expected 1 active pf entry from start, got %d", len(active))
	}
	var stopOut bytes.Buffer
	err = runMain(ctx, cliDeps{
		stdout:             &stopOut,
		stderr:             &stderr,
		auditPath:          filepath.Join(t.TempDir(), "audit.jsonl"),
		portForwardManager: pf,
		readerFactory:      func(_, _ string) (engine.ClusterReader, string, error) { return r, "prod", nil },
	}, []string{"--config", cfgDir, "pf", "stop", active[0].ID})
	if err != nil {
		t.Fatalf("pf stop failed: %v", err)
	}
	if len(pf.List("prod")) != 0 {
		t.Fatalf("expected 0 active port-forwards after stop")
	}
}

func TestCLIS3ExecAndDebugPolicyAndPreflightAndExecution(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	observeDir := writeS3ConfigDir(t, "apiVersion: kais.io/v1alpha1\npolicy:\n  defaultMode: observe\n")
	proposeDir := writeS3ConfigDir(t, "apiVersion: kais.io/v1alpha1\npolicy:\n  defaultMode: propose\nremote:\n  defaultDebugImage: busybox:1.36\n")

	r := newS3CLIFakeReader()
	r.docs[engine.GVRPods] = []engine.ResourceDoc{{
		APIVersion: "v1", Kind: "Pod",
		Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
		Raw: map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}}},
	}}

	// 1. Blocked in observe and --readonly with 0 executor calls.
	execStub := &s3CLIFakeExec{}
	for _, args := range [][]string{
		{"--config", observeDir, "exec", "pod/api-0", "-n", "prod"},
		{"--config", proposeDir, "--readonly", "exec", "pod/api-0", "-n", "prod"},
		{"--config", observeDir, "debug", "pod/api-0", "-n", "prod", "--image", "busybox:1.36"},
		{"--config", proposeDir, "--readonly", "debug", "pod/api-0", "-n", "prod"},
	} {
		var stdout, stderr bytes.Buffer
		err := runMain(ctx, cliDeps{
			stdout:         &stdout,
			stderr:         &stderr,
			auditPath:      filepath.Join(t.TempDir(), "audit.jsonl"),
			remoteExecutor: execStub,
			readerFactory:  func(_, _ string) (engine.ClusterReader, string, error) { return r, "staging", nil },
		}, args)
		var denied *policy.DeniedError
		if !errors.As(err, &denied) {
			t.Errorf("args=%v expected *policy.DeniedError, got %v", args, err)
		}
	}
	if len(execStub.execReqs) != 0 || len(execStub.debugReqs) != 0 {
		t.Fatalf("denied exec/debug must never invoke RemoteExecutor")
	}

	// 2. Malformed image fails before executor.
	var stdout, stderr bytes.Buffer
	if err := runMain(ctx, cliDeps{
		stdout:         &stdout,
		stderr:         &stderr,
		auditPath:      filepath.Join(t.TempDir(), "audit.jsonl"),
		remoteExecutor: execStub,
		readerFactory:  func(_, _ string) (engine.ClusterReader, string, error) { return r, "staging", nil },
	}, []string{"--config", proposeDir, "debug", "pod/api-0", "-n", "prod", "--image", "bad image;id"}); err == nil {
		t.Fatalf("expected invalid image error")
	}

	// 3. Propose mode invokes RemoteExecutor for exec and debug.
	stdout.Reset()
	if err := runMain(ctx, cliDeps{
		stdout:         &stdout,
		stderr:         &stderr,
		auditPath:      filepath.Join(t.TempDir(), "audit.jsonl"),
		remoteExecutor: execStub,
		readerFactory:  func(_, _ string) (engine.ClusterReader, string, error) { return r, "staging", nil },
	}, []string{"--config", proposeDir, "exec", "pod/api-0", "-n", "prod", "-c", "app", "--", "echo", "hi"}); err != nil {
		t.Fatalf("exec failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "exec-ok prod/api-0:app") || len(execStub.execReqs) != 1 || strings.Join(execStub.execReqs[0].Command, " ") != "echo hi" {
		t.Fatalf("unexpected exec invocation: out=%q reqs=%+v", stdout.String(), execStub.execReqs)
	}

	stdout.Reset()
	if err := runMain(ctx, cliDeps{
		stdout:         &stdout,
		stderr:         &stderr,
		auditPath:      filepath.Join(t.TempDir(), "audit.jsonl"),
		remoteExecutor: execStub,
		readerFactory:  func(_, _ string) (engine.ClusterReader, string, error) { return r, "staging", nil },
	}, []string{"--config", proposeDir, "debug", "pod/api-0", "-n", "prod", "--target", "app", "--profile", "restricted"}); err != nil {
		t.Fatalf("debug failed: %v", err)
	}
	if !strings.Contains(stdout.String(), "debug-ok prod/api-0:busybox:1.36") || len(execStub.debugReqs) != 1 {
		t.Fatalf("unexpected debug invocation: out=%q reqs=%+v", stdout.String(), execStub.debugReqs)
	}
}

func TestCLIS3ZeroK8sImportsInCmdKaisCLI(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("readdir: %v", err)
	}
	fset := token.NewFileSet()
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".go") {
			continue
		}
		f, err := parser.ParseFile(fset, ent.Name(), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("parse %s: %v", ent.Name(), err)
		}
		for _, imp := range f.Imports {
			path := strings.Trim(imp.Path.Value, `"`)
			if strings.HasPrefix(path, "k8s.io/") {
				t.Errorf("%s imports prohibited k8s.io package %q", ent.Name(), path)
			}
		}
	}
}

type fakeCLICtxMgr struct {
	cur    string
	reader engine.ClusterReader
}

func (f *fakeCLICtxMgr) ListContexts() ([]engine.ContextInfo, error) {
	return []engine.ContextInfo{{Name: f.cur, Cluster: f.cur, Active: true}}, nil
}
func (f *fakeCLICtxMgr) CurrentContext() string                         { return f.cur }
func (f *fakeCLICtxMgr) CurrentReader() (engine.ClusterReader, error)   { return f.reader, nil }
func (f *fakeCLICtxMgr) Current() (string, engine.ClusterReader, error) { return f.cur, f.reader, nil }
func (f *fakeCLICtxMgr) SwitchContext(name string) (engine.ClusterReader, error) {
	f.cur = name
	return f.reader, nil
}
func (f *fakeCLICtxMgr) Close() {}
