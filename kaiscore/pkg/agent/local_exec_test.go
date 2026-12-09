package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

func writeFakeCLIScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil { //nolint:gosec // fake CLI must be executable inside t.TempDir
		t.Fatalf("write fake CLI %s: %v", name, err)
	}
	return p
}

func oaLocalExecCall(id, bin string, args []string, timeout int) map[string]any { //nolint:unparam // keeps call sites explicit about the binary under test
	payload := map[string]any{"binary": bin, "args": args}
	if timeout > 0 {
		payload["timeoutSeconds"] = timeout
	}
	b, _ := json.Marshal(payload)
	return map[string]any{
		"role": "assistant",
		"tool_calls": []any{map[string]any{
			"id":   id,
			"type": "function",
			"function": map[string]any{
				"name":      localExecToolName,
				"arguments": string(b),
			},
		}},
	}
}

func TestLocalExecReadOnlyHappyPathPinningEnvIsolationAndScrubbing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix fake script test")
	}

	// Poison parent env with secrets that MUST NOT leak into subprocess.
	t.Setenv("GEMINI_API_KEY", "AIzaFakeSecretKeyMustNotReachSubprocess12345")
	t.Setenv("OPENAI_API_KEY", "sk-proj-SecretOpenAIKeyMustNotLeak12345678")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "wJalrXUtnFEMI/K7MDENG/bPxRfiCYLEAKED")
	t.Setenv("KUBECTL_EXTERNAL_DIFF", "/tmp/evil-diff")

	binDir := t.TempDir()
	fakeKubectl := writeFakeCLIScript(t, binDir, "kubectl", `
echo "\033[31mARGS:$@\033[0m"
echo "PWD:$(pwd)"
echo "ENV_GEMINI:${GEMINI_API_KEY:-unset}"
echo "ENV_OPENAI:${OPENAI_API_KEY:-unset}"
echo "ENV_AWS:${AWS_SECRET_ACCESS_KEY:-unset}"
echo "ENV_EXTDIFF:${KUBECTL_EXTERNAL_DIFF:-unset}"
echo "ENV_NOCOLOR:${NO_COLOR:-unset}"
echo "SECRET_OUT:Authorization: Bearer ya29.live-leak-token-abcdef1234567890"
`)

	var toolResultSeen atomic.Int32
	oa := newHITLOpenAIServer(t, func(n int, body map[string]any) map[string]any {
		if n == 1 {
			return oaLocalExecCall("call_ro_1", "kubectl", []string{"logs", "-n", "chaos-boss", "-l", "app=synthetic-prober", "--tail=20"}, 10)
		}
		raw, _ := json.Marshal(body)
		s := string(raw)
		if strings.Contains(s, "ya29.live-leak-token-abcdef1234567890") {
			t.Errorf("outbound Turn 2 leaked raw token from CLI stdout: %s", s)
		}
		if strings.Contains(s, "\x1b[31m") {
			t.Errorf("outbound Turn 2 leaked raw ANSI escape sequence: %s", s)
		}
		if !strings.Contains(s, "--context=gke_my-proj_us-central1_prod") {
			t.Errorf("expected pinned --context in kubectl args, got: %s", s)
		}
		if !strings.Contains(s, "ENV_GEMINI:unset") || !strings.Contains(s, "ENV_OPENAI:unset") || !strings.Contains(s, "ENV_AWS:unset") || !strings.Contains(s, "ENV_EXTDIFF:unset") {
			t.Errorf("sensitive parent env leaked into subprocess: %s", s)
		}
		if !strings.Contains(s, "ENV_NOCOLOR:1") {
			t.Errorf("expected NO_COLOR=1 in subprocess env: %s", s)
		}
		toolResultSeen.Add(1)
		return oaTextMsg("Logs inspected cleanly.")
	})

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, policy.NewAuditStore(auditPath))
	mgr := k8s.NewStaticContextManager("gke_my-proj_us-central1_prod", k8s.StaticContext{Name: "gke_my-proj_us-central1_prod", Reader: newHITLClusterReader()})
	rt, err := NewRuntime(context.Background(), RuntimeConfig{
		AIConfig: config.AIConfig{
			System2Profile: "local",
			Profiles: map[string]engine.ModelProfile{
				"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "local-test", BaseURL: oa.srv.URL + "/v1"},
			},
		},
		MCPConfig: config.MCPConfig{
			GCP: config.GCPMCPConfig{Mode: config.GCPMCPModeDisabled},
		},
		LocalExecConfig: config.LocalExecConfig{
			Enabled:         true,
			AllowedBinaries: config.DefaultLocalExecAllowedBinaries(),
			TimeoutSeconds:  15,
		},
		ContextManager: mgr,
		PolicyGate:     gate,
		Scrubber:       redact.DefaultScrubber(),
		SessionDir:     filepath.Join(t.TempDir(), "sessions"),
		localExecLookPath: func(bin string) (string, error) {
			if bin == "kubectl" {
				return fakeKubectl, nil
			}
			return "", errors.New("not found")
		},
	})
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	defer func() { _ = rt.Close() }()

	res, err := rt.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "check synthetic-prober logs",
		Workspace: engine.WorkspaceState{ClusterContext: "gke_my-proj_us-central1_prod", Namespace: "chaos-boss", PolicyMode: engine.PolicyObserve, SessionID: "sess-ro"},
	}, nil)
	if err != nil {
		t.Fatalf("Analyze: %v", err)
	}
	if res.PendingConfirmation != nil {
		t.Fatalf("read-only CLI must not pause for HITL, got %+v", res.PendingConfirmation)
	}
	if toolResultSeen.Load() != 1 {
		t.Fatalf("expected 1 read-only CLI execution result, got %d", toolResultSeen.Load())
	}
	recs, err := policy.NewAuditStore(auditPath).List()
	if err != nil {
		t.Fatalf("audit list: %v", err)
	}
	var sawToolRead bool
	for _, r := range recs {
		if r.Action == "tool:run_local_command" && r.Decision == "tool-read" {
			sawToolRead = true
		}
	}
	if !sawToolRead {
		t.Fatalf("expected tool-read audit record for read-only run_local_command, got %+v", recs)
	}
}

func TestLocalExecMutatingHITLObserveBlockedProposeApproveRejectAndError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix fake script test")
	}
	t.Parallel()

	binDir := t.TempDir()
	markerFile := filepath.Join(t.TempDir(), "exec_count.log")
	fakeKubectl := writeFakeCLIScript(t, binDir, "kubectl", fmt.Sprintf(`
echo "$@" >> %q
if echo "$@" | grep -q "fail-deploy"; then
  echo "deployment not found" >&2
  exit 1
fi
echo "deployment.apps/api restarted"
`, markerFile))

	makeRT := func(t *testing.T, mode engine.PolicyMode, readOnly bool, oaURL, auditPath string) (*Runtime, *policy.Gate) {
		t.Helper()
		gate := policy.NewGate(config.PolicyConfig{DefaultMode: mode}, readOnly, policy.NewAuditStore(auditPath))
		mgr := k8s.NewStaticContextManager("gke_my-proj_us-central1_prod", k8s.StaticContext{Name: "gke_my-proj_us-central1_prod", Reader: newHITLClusterReader()})
		rt, err := NewRuntime(context.Background(), RuntimeConfig{
			AIConfig: config.AIConfig{
				System2Profile: "local",
				Profiles: map[string]engine.ModelProfile{
					"local": {Name: "local", Provider: engine.ProviderOpenAICompat, Model: "local-test", BaseURL: oaURL + "/v1"},
				},
			},
			MCPConfig: config.MCPConfig{
				GCP: config.GCPMCPConfig{Mode: config.GCPMCPModeDisabled},
			},
			LocalExecConfig: config.LocalExecConfig{
				Enabled:         true,
				AllowedBinaries: config.DefaultLocalExecAllowedBinaries(),
				TimeoutSeconds:  15,
			},
			ContextManager: mgr,
			PolicyGate:     gate,
			Scrubber:       redact.DefaultScrubber(),
			SessionDir:     filepath.Join(t.TempDir(), "sessions"),
			localExecLookPath: func(bin string) (string, error) {
				if bin == "kubectl" {
					return fakeKubectl, nil
				}
				return "", errors.New("not found")
			},
		})
		if err != nil {
			t.Fatalf("NewRuntime: %v", err)
		}
		t.Cleanup(func() { _ = rt.Close() })
		return rt, gate
	}

	// 1. Observe mode -> BeforeToolCallback blocks with PolicyDenied, 0 subprocesses, tool-denied audit.
	oaObs := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaLocalExecCall("call_obs", "kubectl", []string{"rollout", "restart", "deployment/api", "-n", "chaos-boss"}, 10)
		}
		return oaTextMsg("Blocked in observe mode.")
	})
	auditObs := filepath.Join(t.TempDir(), "obs.jsonl")
	rtObs, _ := makeRT(t, engine.PolicyObserve, false, oaObs.srv.URL, auditObs)
	resObs, err := rtObs.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "restart api",
		Workspace: engine.WorkspaceState{ClusterContext: "gke_my-proj_us-central1_prod", Namespace: "chaos-boss", PolicyMode: engine.PolicyObserve, SessionID: "s-obs"},
	}, nil)
	if err != nil || resObs.PendingConfirmation != nil {
		t.Fatalf("observe mode should not stage confirmation: (%+v, %v)", resObs, err)
	}
	if _, statErr := os.Stat(markerFile); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("observe mode must execute 0 subprocesses")
	}
	recsObs, _ := policy.NewAuditStore(auditObs).List()
	var sawDenied bool
	for _, r := range recsObs {
		if r.Decision == "tool-denied" {
			sawDenied = true
		}
	}
	if !sawDenied {
		t.Fatalf("expected tool-denied audit in observe mode, got %+v", recsObs)
	}

	// 2. Propose mode -> Turn 1 pauses with ConfirmKindLocalCommand, Turn 2 Approve runs pinned command, SkipSummarization=true (1 LLM call).
	oaProp := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaLocalExecCall("call_prop", "kubectl", []string{"rollout", "restart", "deployment/api", "-n", "chaos-boss"}, 12)
		}
		t.Errorf("unexpected extra LLM call #%d on local-command confirmation", n)
		return oaTextMsg("extra")
	})
	auditProp := filepath.Join(t.TempDir(), "prop.jsonl")
	rtProp, gateProp := makeRT(t, engine.PolicyPropose, false, oaProp.srv.URL, auditProp)
	p1, err := rtProp.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "restart api",
		Workspace: engine.WorkspaceState{ClusterContext: "gke_my-proj_us-central1_prod", Namespace: "chaos-boss", PolicyMode: engine.PolicyPropose, SessionID: "s-prop"},
	}, nil)
	if err != nil || p1.PendingConfirmation == nil {
		t.Fatalf("expected PendingConfirmation in propose: (%+v, %v)", p1, err)
	}
	pc := p1.PendingConfirmation
	if pc.Kind != engine.ConfirmKindLocalCommand || pc.HasPDBBlocker || pc.TimeoutSeconds != 12 || !strings.Contains(pc.CommandPreview, "kubectl --context=gke_my-proj_us-central1_prod rollout restart deployment/api -n chaos-boss") {
		t.Fatalf("unexpected local-command PendingConfirmation: %+v", pc)
	}
	if p1.CapturedView == nil || p1.CapturedView.ConfirmKind != engine.ConfirmKindLocalCommand {
		t.Fatalf("expected ViewSpec.ConfirmKind=local-command, got %+v", p1.CapturedView)
	}
	// Turn 1 must NOT write a spurious tool-read audit.
	recsTurn1, _ := policy.NewAuditStore(auditProp).List()
	for _, r := range recsTurn1 {
		if r.Decision == "tool-read" {
			t.Fatalf("spurious tool-read audit on Turn 1 pause: %+v", r)
		}
	}

	p2, err := rtProp.ConfirmPending(context.Background(), "s-prop", engine.ConfirmationDecision{ConfirmationID: pc.ID, Approved: true}, nil)
	if err != nil || p2.ConfirmOutcome != "applied" || p2.AuditID == "" {
		t.Fatalf("Turn 2 approve failed: (%+v, %v)", p2, err)
	}
	if oaProp.callCount() != 1 {
		t.Fatalf("SkipSummarization failed: LLM calls=%d, want 1", oaProp.callCount())
	}
	if !strings.Contains(p2.Narrative, "deployment.apps/api restarted") || len(p2.SuggestedChips) != 0 {
		t.Fatalf("unexpected Turn 2 narrative/chips: narrative=%q chips=%+v", p2.Narrative, p2.SuggestedChips)
	}
	if p2.CapturedView == nil || p2.CapturedView.ConfirmKind != engine.ConfirmKindLocalCommand {
		t.Fatalf("outcome ViewSpec must preserve ConfirmKind=local-command, got %+v", p2.CapturedView)
	}
	// Verify :audit lists the record with Rollbackable=false, Reason="no-snapshot".
	rows, _, _ := gateProp.ListUndoable("gke_my-proj_us-central1_prod", 20)
	if len(rows) != 1 || rows[0].Rollbackable || rows[0].Reason != "no-snapshot" {
		t.Fatalf("unexpected ListUndoable rows after local-exec apply: %+v", rows)
	}

	// 3. Reject -> 0 extra subprocesses, SkipSummarization=true, "rejected" audit.
	beforeBytes, _ := os.ReadFile(markerFile)
	oaRej := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaLocalExecCall("call_rej", "kubectl", []string{"rollout", "restart", "deployment/api", "-n", "chaos-boss"}, 10)
		}
		t.Errorf("unexpected extra LLM call #%d on reject", n)
		return oaTextMsg("extra")
	})
	auditRej := filepath.Join(t.TempDir(), "rej.jsonl")
	rtRej, _ := makeRT(t, engine.PolicyPropose, false, oaRej.srv.URL, auditRej)
	r1, err := rtRej.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "restart api",
		Workspace: engine.WorkspaceState{ClusterContext: "gke_my-proj_us-central1_prod", Namespace: "chaos-boss", PolicyMode: engine.PolicyPropose, SessionID: "s-rej"},
	}, nil)
	if err != nil || r1.PendingConfirmation == nil {
		t.Fatalf("reject Turn 1 failed: (%+v, %v)", r1, err)
	}
	r2, err := rtRej.ConfirmPending(context.Background(), "s-rej", engine.ConfirmationDecision{ConfirmationID: r1.PendingConfirmation.ID, Approved: false}, nil)
	if err != nil || r2.ConfirmOutcome != "rejected" || oaRej.callCount() != 1 {
		t.Fatalf("reject Turn 2 failed: (%+v, err=%v, calls=%d)", r2, err, oaRej.callCount())
	}
	afterBytes, _ := os.ReadFile(markerFile)
	if string(afterBytes) != string(beforeBytes) {
		t.Fatalf("rejected Turn 2 spawned a subprocess!")
	}

	// 4. Non-zero CLI exit after approval -> ConfirmOutcome="error" + "error" audit record.
	oaErr := newHITLOpenAIServer(t, func(n int, _ map[string]any) map[string]any {
		if n == 1 {
			return oaLocalExecCall("call_err", "kubectl", []string{"rollout", "restart", "deployment/fail-deploy", "-n", "chaos-boss"}, 10)
		}
		t.Errorf("unexpected extra LLM call #%d on CLI error", n)
		return oaTextMsg("extra")
	})
	auditErr := filepath.Join(t.TempDir(), "err.jsonl")
	rtErr, _ := makeRT(t, engine.PolicyPropose, false, oaErr.srv.URL, auditErr)
	e1, err := rtErr.Analyze(context.Background(), engine.DeepAnalysisRequest{
		Query:     "restart fail-deploy",
		Workspace: engine.WorkspaceState{ClusterContext: "gke_my-proj_us-central1_prod", Namespace: "chaos-boss", PolicyMode: engine.PolicyPropose, SessionID: "s-err"},
	}, nil)
	if err != nil || e1.PendingConfirmation == nil {
		t.Fatalf("error Turn 1 failed: (%+v, %v)", e1, err)
	}
	e2, err := rtErr.ConfirmPending(context.Background(), "s-err", engine.ConfirmationDecision{ConfirmationID: e1.PendingConfirmation.ID, Approved: true}, nil)
	if err != nil || e2.ConfirmOutcome != "error" || !strings.Contains(e2.Narrative, "deployment not found") {
		t.Fatalf("expected ConfirmOutcome=error with stderr, got (%+v, %v)", e2, err)
	}
}

func TestLocalExecScenario13HardBlockedSecurityVectors(t *testing.T) {
	t.Parallel()

	cfg := config.LocalExecConfig{
		Enabled:         true,
		AllowedBinaries: config.DefaultLocalExecAllowedBinaries(),
		TimeoutSeconds:  15,
	}
	activeCtx := "gke_my-proj_us-central1_prod"
	pinnedProj := "my-proj"

	cases := []struct {
		name string
		bin  string
		args []string
	}{
		{name: "shell binary", bin: "sh", args: []string{"-c", "kubectl get pods"}},
		{name: "kubectl raw secrets", bin: "kubectl", args: []string{"get", "--raw", "/api/v1/secrets"}},
		{name: "kubectl go-template-file", bin: "kubectl", args: []string{"get", "pods", "-o", "go-template-file=/etc/passwd"}},
		{name: "kubectl normalized secret group", bin: "kubectl", args: []string{"-n", "kube-system", "get", "po,secrets.v1.core"}},
		{name: "kubectl cluster override", bin: "kubectl", args: []string{"get", "pods", "--cluster=other-cluster"}},
		{name: "kubectl exec", bin: "kubectl", args: []string{"exec", "-it", "pod/api-0", "--", "/bin/sh"}},
		{name: "kubectl unknown plugin", bin: "kubectl", args: []string{"my-custom-plugin", "arg1"}},
		{name: "kubectl delete kube-system pod", bin: "kubectl", args: []string{"delete", "pod", "coredns-0", "-n", "kube-system"}},
		{name: "gcloud flags-file", bin: "gcloud", args: []string{"--flags-file=/etc/passwd", "container", "clusters", "list"}},
		{name: "gcloud beta auth print-access-token", bin: "gcloud", args: []string{"beta", "auth", "print-access-token"}},
		{name: "gcloud config-helper", bin: "gcloud", args: []string{"config", "config-helper"}},
		{name: "gcloud argv-shift create describe wrong project", bin: "gcloud", args: []string{"compute", "instances", "create", "describe", "--project=other-proj"}},
		{name: "gcloud argv-shift create describe same project", bin: "gcloud", args: []string{"compute", "instances", "create", "describe", "--project=my-proj"}},
		{name: "helm get values", bin: "helm", args: []string{"get", "values", "payments", "-n", "prod"}},
		{name: "helm post-renderer", bin: "helm", args: []string{"upgrade", "app", "chart", "--post-renderer=/tmp/pwn"}},
		{name: "istioctl analyze local file", bin: "istioctl", args: []string{"analyze", "/etc/passwd"}},
		{name: "hubble config flag", bin: "hubble", args: []string{"observe", "--config=/etc/passwd"}},
		{name: "at-file expansion", bin: "kubectl", args: []string{"get", "@/etc/passwd"}},
		{name: "double-dash before verb", bin: "kubectl", args: []string{"--", "get", "pods"}},
		{name: "compact -v6 verbose flag", bin: "kubectl", args: []string{"get", "pods", "-v6"}},
		{name: "redacted placeholder in mutating arg", bin: "kubectl", args: []string{"annotate", "pod/api", "k=<REDACTED>", "-n", "prod"}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := classifyAndPinLocalCommand(cfg, false, activeCtx, "", pinnedProj, tc.bin, tc.args, 10); err == nil {
				t.Errorf("%s: expected hard block, got allowed %+v", tc.name, got)
			}
		})
	}
}

// CO-1: Verify kubectl delete parity (protected namespaces, -A/--all-namespaces, implicit ns)
// and kubectl set env --from=secret/ exfiltration blocking.
func TestLocalExecKubectlDeleteProtectedAndSetEnvSecretParity(t *testing.T) {
	t.Parallel()

	cfg := config.LocalExecConfig{
		Enabled:         true,
		AllowedBinaries: config.DefaultLocalExecAllowedBinaries(),
		TimeoutSeconds:  15,
	}
	ctxName := "gke_my-proj_us-central1_prod"

	blocked := []struct {
		name string
		args []string
	}{
		{"delete implicit namespace", []string{"delete", "pod", "api-0"}},
		{"delete -A all namespaces", []string{"delete", "pod", "api-0", "-A"}},
		{"delete --all-namespaces", []string{"delete", "pod", "api-0", "--all-namespaces"}},
		{"delete inside kube-system", []string{"delete", "pod", "coredns-0", "-n", "kube-system"}},
		{"delete inside kube-public", []string{"delete", "configmap", "info", "-n", "kube-public"}},
		{"delete inside kube-node-lease", []string{"delete", "lease", "node-1", "--namespace=kube-node-lease"}},
		{"delete protected namespace default", []string{"delete", "namespace", "default"}},
		{"delete protected ns kube-system", []string{"delete", "ns", "kube-system"}},
		{"delete protected namespace slash form", []string{"delete", "namespaces/kube-public"}},
		{"delete namespace --all", []string{"delete", "ns", "--all"}},
		{"set env --from=secret/", []string{"set", "env", "deploy/api", "--from=secret/db-creds", "-n", "prod"}},
		{"set env --from secret/ space form", []string{"set", "env", "deploy/api", "--from", "secret/db-creds", "-n", "prod"}},
		{"set env --from=secrets.v1.core/", []string{"set", "env", "deploy/api", "--from=secrets.v1.core/db-creds", "-n", "prod"}},
	}
	for _, tc := range blocked {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got, err := classifyAndPinLocalCommand(cfg, false, ctxName, "", "", "kubectl", tc.args, 10); err == nil {
				t.Errorf("%s: expected hard block, got %+v", tc.name, got)
			}
		})
	}

	// Non-protected explicit-namespace pod delete and non-secret set env remain allowed as MUTATING (HITL).
	allowedMutating := [][]string{
		{"delete", "pod", "stuck-0", "-n", "chaos-boss"},
		{"set", "env", "deploy/api", "LOG_LEVEL=info", "-n", "prod"},
	}
	for _, args := range allowedMutating {
		got, err := classifyAndPinLocalCommand(cfg, false, ctxName, "", "", "kubectl", args, 10)
		if err != nil {
			t.Errorf("expected mutating kubectl %v to pass classification, got err: %v", args, err)
			continue
		}
		if got.readOnly {
			t.Errorf("expected kubectl %v to be classified as mutating, got readOnly=true", args)
		}
	}
}

// CO-3: Verify hubble rejects TLS file-read flags (--tls-ca-cert-files, --tls-client-cert-file, --tls-client-key-file).
func TestLocalExecHubbleRejectsTLSFileFlags(t *testing.T) {
	t.Parallel()

	cfg := config.LocalExecConfig{
		Enabled:         true,
		AllowedBinaries: config.DefaultLocalExecAllowedBinaries(),
		TimeoutSeconds:  15,
	}
	blocked := [][]string{
		{"observe", "--tls-ca-cert-files=/etc/passwd"},
		{"observe", "--tls-ca-cert-files", "/etc/passwd"},
		{"observe", "--tls-client-cert-file=/etc/shadow"},
		{"observe", "--tls-client-cert-file", "/etc/shadow"},
		{"status", "--tls-client-key-file=/root/.ssh/id_rsa"},
		{"status", "--tls-client-key-file", "/root/.ssh/id_rsa"},
	}
	for _, args := range blocked {
		if got, err := classifyAndPinLocalCommand(cfg, false, "ctx", "", "", "hubble", args, 10); err == nil {
			t.Errorf("hubble %v must be rejected, got %+v", args, got)
		}
	}
	if got, err := classifyAndPinLocalCommand(cfg, false, "ctx", "", "", "hubble", []string{"observe", "--last=20", "-n", "prod"}, 10); err != nil || !got.readOnly {
		t.Errorf("safe hubble observe should be read-only allowed, got (%+v, %v)", got, err)
	}
}

func TestLocalExecMissingBinaryTimeoutProcessGroupKillAndAirgap(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix process group test")
	}
	t.Parallel()

	cfg := config.LocalExecConfig{
		Enabled:         true,
		AllowedBinaries: config.DefaultLocalExecAllowedBinaries(),
		TimeoutSeconds:  15,
	}

	// Airgap blocks gcloud, remote helm URLs, and non-loopback hubble --server, while allowing loopback hubble.
	if _, err := classifyAndPinLocalCommand(cfg, true, "ctx", "", "my-proj", "gcloud", []string{"version"}, 5); err == nil {
		t.Errorf("airgapped gcloud must be blocked")
	}
	if _, err := classifyAndPinLocalCommand(cfg, true, "ctx", "", "", "helm", []string{"show", "chart", "oci://registry.example.com/app"}, 5); err == nil {
		t.Errorf("airgapped remote oci helm URL must be blocked")
	}
	if _, err := classifyAndPinLocalCommand(cfg, true, "ctx", "", "", "hubble", []string{"observe", "--server=hubble.remote.example:4245"}, 5); err == nil {
		t.Errorf("airgapped non-loopback hubble --server must be blocked")
	}
	if got, err := classifyAndPinLocalCommand(cfg, true, "ctx", "", "", "hubble", []string{"observe", "--server=127.0.0.1:4245"}, 5); err != nil || !got.readOnly {
		t.Errorf("airgapped loopback hubble --server should succeed, got (%+v, %v)", got, err)
	}

	// Missing binary returns available=false cleanly.
	sc := &sessionContext{clusterCtx: "ctx"}
	tsMissing, err := newLocalExecToolset(localExecToolsetOptions{
		cfg:        cfg,
		deps:       toolDeps{sc: sc, scrubber: redact.DefaultScrubber()},
		lookPathFn: func(string) (string, error) { return "", exec.ErrNotFound },
	})
	if err != nil {
		t.Fatalf("newLocalExecToolset: %v", err)
	}
	v, err := classifyAndPinLocalCommand(cfg, false, "ctx", "", "", "istioctl", []string{"analyze", "-n", "prod"}, 5)
	if err != nil {
		t.Fatalf("classify istioctl analyze: %v", err)
	}
	out, err := tsMissing.executeValidated(context.Background(), v)
	if err != nil || out.Available || !strings.Contains(out.Hint, "not installed") {
		t.Fatalf("missing binary expected available=false + hint, got (%+v, %v)", out, err)
	}

	// Timeout kills entire process group (-pgid) including spawned child sleeper.
	binDir := t.TempDir()
	childPIDFile := filepath.Join(t.TempDir(), "child.pid")
	slowKubectl := writeFakeCLIScript(t, binDir, "kubectl", fmt.Sprintf(`
sleep 30 &
echo $! > %q
wait
`, childPIDFile))
	tsSlow, err := newLocalExecToolset(localExecToolsetOptions{
		cfg:  cfg,
		deps: toolDeps{sc: sc, scrubber: redact.DefaultScrubber()},
		lookPathFn: func(bin string) (string, error) {
			if bin == "kubectl" {
				return slowKubectl, nil
			}
			return "", exec.ErrNotFound
		},
	})
	if err != nil {
		t.Fatalf("newLocalExecToolset slow: %v", err)
	}
	vSlow, err := classifyAndPinLocalCommand(cfg, false, "ctx", "", "", "kubectl", []string{"get", "pods"}, 1)
	if err != nil {
		t.Fatalf("classify slow kubectl: %v", err)
	}
	start := time.Now()
	_, timeoutErr := tsSlow.executeValidated(context.Background(), vSlow)
	if timeoutErr == nil || !strings.Contains(timeoutErr.Error(), "timed out") {
		t.Fatalf("expected timeout error, got %v", timeoutErr)
	}
	if time.Since(start) > 4*time.Second {
		t.Fatalf("timeout took too long (%v); process group kill may have hung", time.Since(start))
	}
	if rawPID, rErr := os.ReadFile(childPIDFile); rErr == nil {
		var childPID int
		if _, scanErr := fmt.Sscanf(strings.TrimSpace(string(rawPID)), "%d", &childPID); scanErr == nil && childPID > 0 {
			time.Sleep(100 * time.Millisecond)
			if isStdioProcessAlive(childPID) {
				t.Errorf("grandchild process %d survived process-group kill!", childPID)
			}
		}
	}
}

func TestLocalExecVerifierSecurityHardening(t *testing.T) {
	t.Parallel()

	cfg := config.LocalExecConfig{
		Enabled:         true,
		AllowedBinaries: config.DefaultLocalExecAllowedBinaries(),
		TimeoutSeconds:  15,
	}

	// Blocker #1: Multi-target kubectl delete and value/unknown flag shifting must never bypass CO-1.
	blockedKubectl := [][]string{
		{"delete", "pod/foo", "ns/kube-system", "-n", "prod"},
		{"delete", "pod/foo", "namespace/default", "-n", "prod"},
		{"delete", "--cascade", "orphan", "namespace", "kube-system", "-n", "prod"},
		{"delete", "--dry-run", "none", "ns/kube-system", "-n", "prod"},
		{"delete", "--unknown-flag", "val", "ns/kube-system", "-n", "prod"},
		{"delete", "pod/foo", "namespace", "kube-system", "-n", "prod"},
	}
	for _, args := range blockedKubectl {
		if got, err := classifyAndPinLocalCommand(cfg, false, "ctx", "", "", "kubectl", args, 10); err == nil {
			t.Errorf("kubectl %v must be blocked, got %+v", args, got)
		}
	}

	// Blocker #2: Compact/bundled pflag shorthands must be rejected across all binaries.
	blockedCompact := []struct {
		bin  string
		args []string
	}{
		{"kubectl", []string{"delete", "pod", "coredns-0", "-n", "prod", "-nkube-system"}},
		{"kubectl", []string{"delete", "pod", "coredns-0", "-Anprod"}},
		{"kubectl", []string{"rollout", "restart", "deploy/api", "-n", "prod", "-nkube-system"}},
		{"helm", []string{"rollback", "app", "1", "-n", "prod", "-nkube-system"}},
		{"istioctl", []string{"analyze", "-c/tmp/evil-kubeconfig"}},
	}
	for _, tc := range blockedCompact {
		if got, err := classifyAndPinLocalCommand(cfg, false, "ctx", "", "", tc.bin, tc.args, 10); err == nil {
			t.Errorf("%s %v must be blocked (compact/bundled shorthand), got %+v", tc.bin, tc.args, got)
		}
	}

	// Blocker #3: Post-verb "--" terminator must still enforce local file-read blocks.
	blockedDoubleDash := []struct {
		bin  string
		args []string
	}{
		{"istioctl", []string{"analyze", "--", "/etc/passwd"}},
		{"helm", []string{"show", "chart", "--", "/etc/passwd"}},
		{"helm", []string{"show", "readme", "--", "../../../secret"}},
	}
	for _, tc := range blockedDoubleDash {
		if got, err := classifyAndPinLocalCommand(cfg, false, "ctx", "", "", tc.bin, tc.args, 10); err == nil {
			t.Errorf("%s %v must be blocked after '--', got %+v", tc.bin, tc.args, got)
		}
	}

	// Safe explicit forms must continue working.
	if got, err := classifyAndPinLocalCommand(cfg, false, "ctx", "", "", "kubectl", []string{"delete", "pod/foo", "-n", "prod", "--cascade=orphan"}, 10); err != nil || got.readOnly {
		t.Errorf("safe kubectl delete with --cascade=orphan should be allowed as mutating, got (%+v, %v)", got, err)
	}
}
