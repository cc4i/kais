package doctor_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/doctor"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type fakeDoctorReader struct {
	caps      *engine.ServerCapabilities
	capsErr   error
	canIMap   map[string]bool
	canIErr   map[string]error
	closed    atomic.Bool
	airgapped atomic.Bool
}

func (f *fakeDoctorReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	if f.capsErr != nil {
		return nil, f.capsErr
	}
	if f.caps != nil {
		return f.caps, nil
	}
	return &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34, MetricsServer: true}, nil
}
func (f *fakeDoctorReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVR{}, nil
}
func (f *fakeDoctorReader) PreferredGVR(context.Context, ...engine.GVR) (engine.GVR, bool, error) {
	return engine.GVR{}, false, nil
}
func (f *fakeDoctorReader) Get(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (f *fakeDoctorReader) List(context.Context, engine.GVR, engine.ListOptions) ([]engine.ResourceDoc, error) {
	return nil, nil
}
func (f *fakeDoctorReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (f *fakeDoctorReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (f *fakeDoctorReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{Available: true}, nil
}
func (f *fakeDoctorReader) CanI(_ context.Context, _ string, gvr engine.GVR, _, verb string) (bool, error) {
	key := gvr.Resource + ":" + verb
	if err, ok := f.canIErr[key]; ok {
		return false, err
	}
	if v, ok := f.canIMap[key]; ok {
		return v, nil
	}
	return true, nil
}
func (f *fakeDoctorReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return nil, nil
}
func (f *fakeDoctorReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (f *fakeDoctorReader) Close()              { f.closed.Store(true) }
func (f *fakeDoctorReader) SetAirgapped(v bool) { f.airgapped.Store(v) }

type fakeDoctorCtxMgr struct {
	ctxName string
	reader  engine.ClusterReader
	closed  atomic.Bool
}

func (m *fakeDoctorCtxMgr) CurrentContext() string { return m.ctxName }
func (m *fakeDoctorCtxMgr) CurrentReader() (engine.ClusterReader, error) {
	return m.reader, nil
}
func (m *fakeDoctorCtxMgr) Current() (string, engine.ClusterReader, error) {
	return m.ctxName, m.reader, nil
}
func (m *fakeDoctorCtxMgr) ListContexts() ([]engine.ContextInfo, error) {
	return []engine.ContextInfo{{Name: m.ctxName, Cluster: "gke-prod", Active: true}}, nil
}
func (m *fakeDoctorCtxMgr) SwitchContext(string) (engine.ClusterReader, error) {
	return m.reader, nil
}
func (m *fakeDoctorCtxMgr) Close() {
	m.closed.Store(true)
	if m.reader != nil {
		m.reader.Close()
	}
}

func findCheck(t *testing.T, rep *engine.DoctorReport, name string) engine.DoctorCheck {
	t.Helper()
	for _, c := range rep.Checks {
		if c.Name == name {
			return c
		}
	}
	t.Fatalf("missing canonical check %q in report %+v", name, rep.Checks)
	return engine.DoctorCheck{}
}

func TestDoctorEnforcesAirgapSkipsStdioExecAndRedactsAllSecrets(t *testing.T) {
	const shortSecret = "s3cr3t" //nolint:gosec // synthetic test secret below high-entropy threshold
	t.Setenv("GEMINI_API_KEY", shortSecret)
	t.Setenv("DOCTOR_STDIO_TOKEN", shortSecret)

	// Create an executable sentinel script that writes a marker file if EVER executed.
	tmpDir := t.TempDir()
	markerFile := filepath.Join(tmpDir, "stdio-was-executed")
	scriptPath := filepath.Join(tmpDir, "fake-mcp-stdio.sh")
	scriptBody := "#!/bin/sh\necho executed > " + markerFile + "\n"
	if err := os.WriteFile(scriptPath, []byte(scriptBody), 0o700); err != nil { //nolint:gosec // G306: executable test fixture script
		t.Fatalf("write stdio script: %v", err)
	}

	// Create a user skill with a symlinked dir to exercise os.Root inspection.
	skillsDir := filepath.Join(tmpDir, "skills")
	if err := os.MkdirAll(filepath.Join(skillsDir, "good-skill"), 0o700); err != nil {
		t.Fatalf("mkdir good-skill: %v", err)
	}
	if err := os.WriteFile(filepath.Join(skillsDir, "good-skill", "SKILL.md"), []byte("---\nname: good-skill\ndescription: Valid diagnostic skill\n---\n# Steps\n"), 0o600); err != nil {
		t.Fatalf("write good SKILL.md: %v", err)
	}

	// Track ANY external network dials via a custom http.Client transport.
	var dialedCount atomic.Int32
	guardedClient := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			dialedCount.Add(1)
			return nil, errors.New("unexpected network dial in airgapped mode")
		}),
	}

	// Simulate an error containing the short secret, a URL with credentials/query, and a high-entropy token.
	reader := &fakeDoctorReader{
		capsErr: errors.New("failed with " + shortSecret + " at https://admin:pw_leaked@cluster.internal:6443/api?token=q_leaked_999 Bearer ghp_1234567890abcdefghijklmnopqrstuvwx"),
	}
	ctxMgr := &fakeDoctorCtxMgr{ctxName: "prod-airgap", reader: reader}

	cfg := &config.Config{
		APIVersion: config.APIVersionV1Alpha1,
		Airgapped:  true,
		ConfigDir:  tmpDir,
		Policy:     config.PolicyConfig{DefaultMode: engine.PolicyObserve},
		Redaction:  config.RedactionConfig{Mode: engine.RedactionSafeProjection},
		AI: config.AIConfig{
			DefaultProfile: "cloud-gem",
			System2Profile: "cloud-gem",
			Profiles: map[string]engine.ModelProfile{
				"cloud-gem": {Name: "cloud-gem", Provider: engine.ProviderGemini, Model: "gemini-3.8-flash", APIKeyEnv: "GEMINI_API_KEY"},
			},
		},
		MCP: config.MCPConfig{
			DeveloperKnowledge: config.DeveloperKnowledgeConfig{
				Enabled:   true,
				Endpoint:  config.DefaultDeveloperKnowledgeMCPEndpoint,
				APIKeyEnv: config.DefaultDeveloperKnowledgeAPIKeyEnv,
			},
			Servers: []config.MCPServerConfig{
				{Name: "ext-prom", Preset: config.MCPPresetPrometheus, Transport: config.MCPTransportHTTP, URL: "https://prom.example.com/mcp", ReadOnly: true},
				{Name: "local-stdio", Preset: config.MCPPresetCustom, Transport: config.MCPTransportStdio, Command: scriptPath, EnvFrom: []string{"DOCTOR_STDIO_TOKEN"}, ReadOnly: true},
			},
		},
	}

	rep := doctor.Run(context.Background(), doctor.Options{
		ConfigDir: tmpDir,
		Airgapped: true,
		Config:    cfg,
		ContextManagerFactory: func(_, _ string) (engine.ContextManager, error) {
			return ctxMgr, nil
		},
		HTTPClient: guardedClient,
		Timeout:    5 * time.Second,
	})

	// 1. Canonical 10 checks in exact order.
	wantOrder := []string{"config", "kubeconfig", "cluster-access", "metrics-server", "kubelet-proxy", "ai-profiles", "mcp-servers", "skills", "accelerators", "local-cli"}
	if len(rep.Checks) != len(wantOrder) {
		t.Fatalf("got %d checks (%+v), want %d", len(rep.Checks), rep.Checks, len(wantOrder))
	}
	for i, want := range wantOrder {
		if rep.Checks[i].Name != want {
			t.Errorf("check[%d].Name = %q, want %q", i, rep.Checks[i].Name, want)
		}
	}

	// 2. Zero network dials under airgapped mode; cloud AI skipped.
	if dialedCount.Load() != 0 {
		t.Errorf("airgapped doctor made %d network dial(s), want 0", dialedCount.Load())
	}
	aiCheck := findCheck(t, rep, "ai-profiles")
	if aiCheck.Status != engine.DoctorStatusSkip {
		t.Errorf("ai-profiles under airgapped cloud-only = %q (%s), want skip", aiCheck.Status, aiCheck.Summary)
	}

	// 3. Stdio MCP command was NEVER executed (marker file must not exist).
	if _, err := os.Stat(markerFile); err == nil {
		t.Fatalf("doctor executed stdio MCP command; must validate via LookPath + envFrom only")
	}

	// 4. ContextManager / ClusterReader were closed.
	if !ctxMgr.closed.Load() || !reader.closed.Load() {
		t.Errorf("expected doctor to close ContextManager and ClusterReader")
	}

	// 5. All secrets (including short 6-char secret "s3cr3t", URL userinfo/query, and GitHub token) are scrubbed from every Summary and Hint.
	for _, c := range rep.Checks {
		combined := c.Summary + " " + c.Hint
		for _, leak := range []string{shortSecret, "admin:pw_leaked", "q_leaked_999", "ghp_1234567890abcdefghijklmnopqrstuvwx"} {
			if strings.Contains(combined, leak) {
				t.Errorf("check %q leaked %q: summary=%q hint=%q", c.Name, leak, c.Summary, c.Hint)
			}
		}
	}

	// 6. Stdio MCP with forbidden envFrom (KUBECONFIG) fails without executing the binary; symlinked skill warns via os.Root.
	outsideSkill := filepath.Join(t.TempDir(), "outside-skill")
	if err := os.MkdirAll(outsideSkill, 0o700); err != nil {
		t.Fatalf("mkdir outside-skill: %v", err)
	}
	if err := os.Symlink(outsideSkill, filepath.Join(skillsDir, "sym-skill")); err != nil {
		t.Fatalf("symlink skill: %v", err)
	}
	forbidCfg := *cfg
	forbidCfg.MCP.Servers = []config.MCPServerConfig{
		{Name: "bad-stdio", Preset: config.MCPPresetCustom, Transport: config.MCPTransportStdio, Command: scriptPath, EnvFrom: []string{"KUBECONFIG"}, ReadOnly: true},
	}
	rep2 := doctor.Run(context.Background(), doctor.Options{
		ConfigDir: tmpDir,
		Airgapped: true,
		Config:    &forbidCfg,
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return &fakeDoctorReader{}, nil
		},
		HTTPClient: guardedClient,
	})
	if _, err := os.Stat(markerFile); err == nil {
		t.Fatalf("doctor executed stdio MCP command on forbidden envFrom check")
	}
	if mcp2 := findCheck(t, rep2, "mcp-servers"); mcp2.Status != engine.DoctorStatusFail {
		t.Errorf("mcp-servers with forbidden stdio envFrom = %q (%s), want fail", mcp2.Status, mcp2.Summary)
	}
	if sk2 := findCheck(t, rep2, "skills"); sk2.Status != engine.DoctorStatusWarn {
		t.Errorf("skills with symlinked dir = %q (%s), want warn", sk2.Status, sk2.Summary)
	}
}

func TestProbeHTTPMCPServerEnforcesEnvDenylistExactSecretRedactionAndDoctorSkipsUnconfiguredDK(t *testing.T) {
	// Ensure DeveloperKnowledge env vars are unset so doctor skips DK with zero dials.
	t.Setenv(config.DefaultDeveloperKnowledgeAPIKeyEnv, "")
	t.Setenv(config.FallbackDeveloperKnowledgeAPIKeyEnv, "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("MCP_SHORT_TOK", "s3cr3t")

	// Part A: agent.ProbeHTTPMCPServer enforces env denylist and exact-secret redaction.
	err := agent.ProbeHTTPMCPServer(context.Background(), config.MCPServerConfig{
		Name:      "forbid-env",
		Transport: config.MCPTransportHTTP,
		URL:       "http://127.0.0.1:1/mcp",
		APIKeyEnv: "KUBECONFIG",
		ReadOnly:  true,
	}, false)
	if err == nil {
		t.Fatalf("ProbeHTTPMCPServer must reject forbidden KUBECONFIG env var")
	}

	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var rpc map[string]any
		_ = json.NewDecoder(r.Body).Decode(&rpc)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0", "id": rpc["id"],
			"error": map[string]any{"code": -32000, "message": "upstream failure s3cr3t https://u:pw@mcp.local?tok=secret_q"},
		})
	}))
	defer errSrv.Close()

	probeErr := agent.ProbeHTTPMCPServer(context.Background(), config.MCPServerConfig{
		Name:      "prom",
		Preset:    config.MCPPresetPrometheus,
		Transport: config.MCPTransportHTTP,
		URL:       errSrv.URL,
		APIKeyEnv: "MCP_SHORT_TOK", //nolint:gosec // synthetic env var name fixture
		ReadOnly:  true,
	}, false)
	if probeErr == nil {
		t.Fatalf("expected error from failing MCP server")
	}
	for _, leak := range []string{"s3cr3t", "u:pw", "secret_q"} {
		if strings.Contains(probeErr.Error(), leak) {
			t.Errorf("ProbeHTTPMCPServer leaked %q: %v", leak, probeErr)
		}
	}

	// Part B: doctor skips unconfigured DeveloperKnowledge (zero dials) and reports DoctorStatusSkip.
	var dkDials atomic.Int32
	client := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			dkDials.Add(1)
			return nil, errors.New("unexpected network dial to unconfigured DeveloperKnowledge")
		}),
	}
	reader := &fakeDoctorReader{
		caps:    &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34, MetricsServer: true},
		canIMap: map[string]bool{"pods:list": true, "nodes/proxy:get": false},
	}
	rep := doctor.Run(context.Background(), doctor.Options{
		ConfigDir: t.TempDir(),
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return reader, nil
		},
		HTTPClient: client,
	})

	if dkDials.Load() != 0 {
		t.Errorf("doctor dialed network %d time(s) for unconfigured DeveloperKnowledge, want 0", dkDials.Load())
	}
	mcpCheck := findCheck(t, rep, "mcp-servers")
	if mcpCheck.Status != engine.DoctorStatusSkip {
		t.Errorf("mcp-servers status with unconfigured DK and 0 user servers = %q (%s), want skip", mcpCheck.Status, mcpCheck.Summary)
	}
	kubeletCheck := findCheck(t, rep, "kubelet-proxy")
	if kubeletCheck.Status != engine.DoctorStatusWarn {
		t.Errorf("kubelet-proxy when nodes/proxy denied = %q (%s), want warn", kubeletCheck.Status, kubeletCheck.Summary)
	}
	if rep.HasFailures() {
		t.Errorf("expected zero failures when only warnings/skips exist, got %+v", rep.Checks)
	}
}

func TestDoctorFormatReportTableJSONMarkdownAndRejectsInvalid(t *testing.T) {
	t.Parallel()

	rep := &engine.DoctorReport{
		GeneratedAt: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
		Checks: []engine.DoctorCheck{
			{Name: "config", Status: engine.DoctorStatusPass, Summary: "loaded kais.yaml"},
			{Name: "kubelet-proxy", Status: engine.DoctorStatusWarn, Summary: "nodes/proxy denied", Hint: "configure MCPPresetPrometheus"},
			{Name: "ai-profiles", Status: engine.DoctorStatusFail, Summary: "missing GEMINI_API_KEY", Hint: "export GEMINI_API_KEY"},
			{Name: "mcp-servers", Status: engine.DoctorStatusSkip, Summary: "devknowledge skipped (unset)"},
		},
	}

	for _, fmtName := range []string{"", "table"} {
		var buf bytes.Buffer
		if err := doctor.FormatReport(&buf, rep, fmtName); err != nil {
			t.Fatalf("FormatReport(%q) error: %v", fmtName, err)
		}
		out := buf.String()
		for _, want := range []string{"CHECK", "STATUS", "SUMMARY", "config", "pass", "kubelet-proxy", "warn", "ai-profiles", "fail", "mcp-servers", "skip"} {
			if !strings.Contains(out, want) {
				t.Errorf("FormatReport(%q) missing %q in:\n%s", fmtName, want, out)
			}
		}
	}

	var jsonBuf bytes.Buffer
	if err := doctor.FormatReport(&jsonBuf, rep, "json"); err != nil {
		t.Fatalf("FormatReport(json) error: %v", err)
	}
	var decoded engine.DoctorReport
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("invalid JSON output: %v\n%s", err, jsonBuf.String())
	}
	if len(decoded.Checks) != 4 || !decoded.HasFailures() {
		t.Errorf("decoded JSON report mismatch: %+v", decoded)
	}

	var mdBuf bytes.Buffer
	if err := doctor.FormatReport(&mdBuf, rep, "md"); err != nil {
		t.Fatalf("FormatReport(md) error: %v", err)
	}
	mdOut := mdBuf.String()
	if !strings.Contains(mdOut, "| Check | Status | Summary | Hint |") || !strings.Contains(mdOut, "| ai-profiles | fail |") {
		t.Errorf("FormatReport(md) unexpected markdown:\n%s", mdOut)
	}

	for _, bad := range []string{"xml", "yaml", "csv"} {
		var badBuf bytes.Buffer
		if err := doctor.FormatReport(&badBuf, rep, bad); err == nil {
			t.Errorf("FormatReport(%q) succeeded, want unsupported format error", bad)
		}
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type accelDoctorReader struct {
	fakeDoctorReader
	sig        *engine.AcceleratorSignals
	seenTierB  atomic.Bool
	accelCalls atomic.Int32
}

func (r *accelDoctorReader) AcceleratorSignals(_ context.Context, q engine.AcceleratorSignalsQuery) (*engine.AcceleratorSignals, error) {
	r.accelCalls.Add(1)
	if q.IncludeTierB {
		r.seenTierB.Store(true)
	}
	if r.sig == nil {
		return &engine.AcceleratorSignals{Detected: false}, nil
	}
	return engine.CloneAcceleratorSignals(r.sig), nil
}

func TestDoctorAcceleratorsCheckSkipPassWarnAndAirgap(t *testing.T) {
	t.Parallel()

	// 1. CPU-only cluster reports skip with zero failures.
	cpuReader := &accelDoctorReader{
		fakeDoctorReader: fakeDoctorReader{
			caps: &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34, MetricsServer: true},
		},
		sig: &engine.AcceleratorSignals{Detected: false},
	}
	cpuRep := doctor.Run(context.Background(), doctor.Options{
		ConfigDir: t.TempDir(),
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return cpuReader, nil
		},
	})
	cpuCheck := findCheck(t, cpuRep, "accelerators")
	if cpuCheck.Status != engine.DoctorStatusSkip {
		t.Fatalf("CPU-only accelerators status = %q (%s), want skip", cpuCheck.Status, cpuCheck.Summary)
	}
	if cpuRep.HasFailures() {
		t.Fatalf("CPU-only doctor unexpectedly failed: %+v", cpuRep.Checks)
	}
	if cpuReader.seenTierB.Load() {
		t.Fatalf("doctor must query AcceleratorSignals with IncludeTierB=false")
	}

	// 2. GPU/TPU Standard cluster with pods/proxy allowed -> pass.
	stdReader := &accelDoctorReader{
		fakeDoctorReader: fakeDoctorReader{
			caps: &engine.ServerCapabilities{
				ServerVersion:      "v1.34.0-gke.100",
				Major:              1,
				Minor:              34,
				MetricsServer:      true,
				NVIDIAGPU:          true,
				GoogleTPU:          true,
				DRA:                true,
				Kueue:              true,
				InferenceExtension: true,
			},
			canIMap: map[string]bool{"pods:list": true, "nodes/proxy:get": true, "pods/proxy:get": true},
		},
		sig: &engine.AcceleratorSignals{
			Detected: true,
			Summary: engine.AcceleratorFleetSummary{
				TotalCapacity:    16,
				TotalAllocatable: 16,
				ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
					engine.AccelNVIDIAGPU: {Capacity: 8, Allocatable: 8},
					engine.AccelGoogleTPU: {Capacity: 8, Allocatable: 8},
				},
			},
		},
	}
	stdRep := doctor.Run(context.Background(), doctor.Options{
		ConfigDir: t.TempDir(),
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return stdReader, nil
		},
	})
	stdCheck := findCheck(t, stdRep, "accelerators")
	if stdCheck.Status != engine.DoctorStatusPass {
		t.Fatalf("Standard GPU/TPU accelerators status = %q (%s), want pass", stdCheck.Status, stdCheck.Summary)
	}
	for _, want := range []string{"NVIDIA", "TPU", "DRA", "Kueue", "InferencePool"} {
		if !strings.Contains(stdCheck.Summary, want) {
			t.Errorf("accelerators pass summary missing %q: %s", want, stdCheck.Summary)
		}
	}
	if stdReader.seenTierB.Load() {
		t.Fatalf("doctor must NOT trigger Tier-B scraping (IncludeTierB must be false)")
	}

	// 3. GKE Autopilot cluster with pods/proxy denied + secret/URL in error under airgap -> warn with GMP hint, 0 leaks, 0 dials.
	var dialed atomic.Int32
	guardedHTTP := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			dialed.Add(1)
			return nil, errors.New("unexpected dial")
		}),
	}
	autoReader := &accelDoctorReader{
		fakeDoctorReader: fakeDoctorReader{
			caps: &engine.ServerCapabilities{
				ServerVersion:       "v1.34.0-gke.200",
				Major:               1,
				Minor:               34,
				MetricsServer:       true,
				GoogleTPU:           true,
				ProvisioningRequest: true,
			},
			canIMap: map[string]bool{"pods:list": true, "nodes/proxy:get": false},
			canIErr: map[string]error{"pods/proxy:get": errors.New("403 forbidden at https://u:pw_leak@api.gke.internal?token=secret_tok_99")},
		},
		sig: &engine.AcceleratorSignals{
			Detected: true,
			Summary: engine.AcceleratorFleetSummary{
				TotalCapacity:    8,
				TotalAllocatable: 8,
				ByKind: map[engine.AcceleratorKind]engine.AcceleratorKindTotals{
					engine.AccelGoogleTPU: {Capacity: 8, Allocatable: 8},
				},
			},
		},
	}
	autoRep := doctor.Run(context.Background(), doctor.Options{
		ConfigDir:  t.TempDir(),
		Airgapped:  true,
		HTTPClient: guardedHTTP,
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return autoReader, nil
		},
	})
	autoCheck := findCheck(t, autoRep, "accelerators")
	if autoCheck.Status != engine.DoctorStatusWarn {
		t.Fatalf("Autopilot accelerators status = %q (%s), want warn", autoCheck.Status, autoCheck.Summary)
	}
	if !strings.Contains(autoCheck.Hint, "MCPPresetPrometheus") {
		t.Errorf("Autopilot accelerators hint missing MCPPresetPrometheus: %q", autoCheck.Hint)
	}
	combined := autoCheck.Summary + " " + autoCheck.Hint
	for _, leak := range []string{"u:pw_leak", "secret_tok_99"} {
		if strings.Contains(combined, leak) {
			t.Errorf("accelerators check leaked %q: %s", leak, combined)
		}
	}
	if dialed.Load() != 0 {
		t.Errorf("airgapped doctor dialed network %d times, want 0", dialed.Load())
	}
}

func TestDoctorGCPMCPReadinessActiveCtxAmbientIsolationAndLocalCLICheck(t *testing.T) {
	// Export ambient GOOGLE_CLOUD_PROJECT to verify non-GKE mode="auto" STILL skips with 0 dials/warnings.
	t.Setenv("GOOGLE_CLOUD_PROJECT", "ambient-proj-should-ignore")
	t.Setenv(config.DefaultDeveloperKnowledgeAPIKeyEnv, "")
	t.Setenv(config.FallbackDeveloperKnowledgeAPIKeyEnv, "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "nonexistent-adc.json"))

	var dialed atomic.Int32
	guardedHTTP := &http.Client{
		Transport: roundTripFunc(func(_ *http.Request) (*http.Response, error) {
			dialed.Add(1)
			return nil, errors.New("doctor must perform zero live HTTP dials for local GCP MCP readiness")
		}),
	}

	// 1. Non-GKE context + default mode="auto" -> mcp-servers skips cleanly (0 dials, not warn/fail).
	nonGKECfg := &config.Config{
		Policy:    config.PolicyConfig{DefaultMode: engine.PolicyObserve},
		MCP:       config.MCPConfig{GCP: config.GCPMCPConfig{Mode: config.GCPMCPModeAuto, Services: config.DefaultGCPMCPServices()}},
		LocalExec: config.LocalExecConfig{Enabled: false},
	}
	repNonGKE := doctor.Run(context.Background(), doctor.Options{
		ConfigDir:  t.TempDir(),
		Config:     nonGKECfg,
		HTTPClient: guardedHTTP,
		ContextManagerFactory: func(_, _ string) (engine.ContextManager, error) {
			return &fakeDoctorCtxMgr{
				ctxName: "kind-local",
				reader:  &fakeDoctorReader{caps: &engine.ServerCapabilities{ServerVersion: "v1.34.0"}},
			}, nil
		},
	})
	if len(repNonGKE.Checks) != 10 {
		t.Fatalf("expected 10 checks, got %d", len(repNonGKE.Checks))
	}
	mcpNonGKE := findCheck(t, repNonGKE, "mcp-servers")
	if mcpNonGKE.Status != engine.DoctorStatusSkip || !strings.Contains(mcpNonGKE.Summary, "gcp-mcp: skip") {
		t.Errorf("non-GKE mcp-servers = (%q, %q), want skip with gcp-mcp: skip", mcpNonGKE.Status, mcpNonGKE.Summary)
	}
	cliDisabled := findCheck(t, repNonGKE, "local-cli")
	if cliDisabled.Status != engine.DoctorStatusSkip {
		t.Errorf("local-cli with enabled=false = (%q, %q), want skip", cliDisabled.Status, cliDisabled.Summary)
	}

	// 2. GKE context with valid local ADC JSON file -> mcp-servers reports ready (pass), 0 HTTP dials!
	adcPath := filepath.Join(t.TempDir(), "adc.json")
	if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r"}`), 0o600); err != nil {
		t.Fatalf("write adc: %v", err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)
	gkeCfg := &config.Config{
		Policy:    config.PolicyConfig{DefaultMode: engine.PolicyObserve},
		MCP:       config.MCPConfig{GCP: config.GCPMCPConfig{Mode: config.GCPMCPModeAuto, Services: config.DefaultGCPMCPServices()}},
		LocalExec: config.LocalExecConfig{Enabled: true, AllowedBinaries: config.DefaultLocalExecAllowedBinaries()},
	}
	repGKE := doctor.Run(context.Background(), doctor.Options{
		ConfigDir:  t.TempDir(),
		Config:     gkeCfg,
		HTTPClient: guardedHTTP,
		ContextManagerFactory: func(_, _ string) (engine.ContextManager, error) {
			return &fakeDoctorCtxMgr{
				ctxName: "gke_prod-fleet-1_us-central1_primary",
				reader:  &fakeDoctorReader{caps: &engine.ServerCapabilities{ServerVersion: "v1.34.0"}},
			}, nil
		},
	})
	mcpGKE := findCheck(t, repGKE, "mcp-servers")
	if mcpGKE.Status != engine.DoctorStatusPass || !strings.Contains(mcpGKE.Summary, "prod-fleet-1") || !strings.Contains(mcpGKE.Summary, "ready") {
		t.Errorf("GKE mcp-servers with ADC = (%q, %q), want pass with prod-fleet-1 ready", mcpGKE.Status, mcpGKE.Summary)
	}

	// 3. GKE context with empty PATH (no gcloud, no local CLIs) + missing ADC ->
	// mcp-servers reports WARN (not fail), local-cli reports WARN (never fail), airgap annotates gcloud!
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", filepath.Join(t.TempDir(), "missing.json"))
	t.Setenv("PATH", t.TempDir())
	repMissing := doctor.Run(context.Background(), doctor.Options{
		ConfigDir:  t.TempDir(),
		Config:     gkeCfg,
		HTTPClient: guardedHTTP,
		ContextManagerFactory: func(_, _ string) (engine.ContextManager, error) {
			return &fakeDoctorCtxMgr{
				ctxName: "gke_prod-fleet-1_us-central1_primary",
				reader:  &fakeDoctorReader{caps: &engine.ServerCapabilities{ServerVersion: "v1.34.0"}},
			}, nil
		},
	})
	mcpMissing := findCheck(t, repMissing, "mcp-servers")
	if mcpMissing.Status != engine.DoctorStatusWarn {
		t.Errorf("GKE mcp-servers missing auth in auto = (%q, %q), want warn (not fail)", mcpMissing.Status, mcpMissing.Summary)
	}
	cliMissing := findCheck(t, repMissing, "local-cli")
	if cliMissing.Status != engine.DoctorStatusWarn {
		t.Errorf("local-cli with 0 binaries on PATH = (%q, %q), want warn (never fail)", cliMissing.Status, cliMissing.Summary)
	}

	// Airgapped local-cli annotates gcloud as airgap-blocked.
	repAir := doctor.Run(context.Background(), doctor.Options{
		ConfigDir:  t.TempDir(),
		Airgapped:  true,
		Config:     gkeCfg,
		HTTPClient: guardedHTTP,
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return &fakeDoctorReader{caps: &engine.ServerCapabilities{ServerVersion: "v1.34.0"}}, nil
		},
	})
	cliAir := findCheck(t, repAir, "local-cli")
	if !strings.Contains(cliAir.Summary, "gcloud (airgap-blocked)") {
		t.Errorf("airgapped local-cli summary missing gcloud airgap note: %q", cliAir.Summary)
	}
	if dialed.Load() != 0 {
		t.Errorf("local GCP doctor checks made %d HTTP dials, want 0", dialed.Load())
	}
}

func TestDoctorFallbackSecretsProbeScrubbingAndVertexReadiness(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("CUSTOM_DOC_AI_KEY", "")

	dir := t.TempDir()
	adcPath := filepath.Join(dir, "adc.json")
	if err := os.WriteFile(adcPath, []byte(`{"type":"authorized_user","client_id":"cid","client_secret":"csec","refresh_token":"rtok"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOOGLE_APPLICATION_CREDENTIALS", adcPath)

	fbSecret := "fb-doctor-secret-leak-guard-9999" //nolint:gosec // synthetic test secret
	var sawAnthKey atomic.Value
	var sawVertexAuth atomic.Value

	client := &http.Client{
		Transport: roundTripFuncDoctor(func(req *http.Request) (*http.Response, error) {
			switch req.URL.Hostname() {
			case "oauth2.googleapis.com":
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": []string{"application/json"}},
					Body:       io.NopCloser(strings.NewReader(`{"access_token":"ya29.doc-vertex-tok","expires_in":3600}`)),
				}, nil
			case "aiplatform.googleapis.com":
				sawVertexAuth.Store(req.Header.Get("Authorization"))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
			case "api.anthropic.com":
				sawAnthKey.Store(req.Header.Get("x-api-key"))
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
			default:
				return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Header: make(http.Header)}, nil
			}
		}),
	}

	cfg := &config.Config{
		AI: config.AIConfig{
			DefaultProfile: "anth-fb",
			System2Profile: "anth-fb",
			Profiles: map[string]engine.ModelProfile{
				"anth-fb":     {Name: "anth-fb", Provider: engine.ProviderAnthropic, Model: "claude-sonnet-5", APIKeyEnv: "CUSTOM_DOC_AI_KEY"},
				"auto-vertex": {Name: "auto-vertex", Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Project: "my-gcp-proj", Location: "global"},
			},
		},
	}

	rep := doctor.Run(context.Background(), doctor.Options{
		ConfigDir:       dir,
		Config:          cfg,
		FallbackSecrets: map[string]string{"CUSTOM_DOC_AI_KEY": fbSecret},
		HTTPClient:      client,
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return &fakeDoctorReader{capsErr: errors.New("cluster failed with secret=" + fbSecret)}, nil
		},
	})

	aiChk := findCheck(t, rep, "ai-profiles")
	if aiChk.Status != engine.DoctorStatusPass {
		t.Fatalf("ai-profiles with FallbackSecrets + Vertex = (%q, %q), want pass", aiChk.Status, aiChk.Summary)
	}
	if got, _ := sawAnthKey.Load().(string); got != fbSecret {
		t.Errorf("anthropic probe key = %q, want FallbackSecrets value", got)
	}
	if got, _ := sawVertexAuth.Load().(string); got != "Bearer ya29.doc-vertex-tok" {
		t.Errorf("vertex probe auth = %q, want Bearer ya29.doc-vertex-tok", got)
	}
	for _, chk := range rep.Checks {
		if strings.Contains(chk.Summary, fbSecret) || strings.Contains(chk.Hint, fbSecret) {
			t.Fatalf("check %q leaked FallbackSecrets value: summary=%q hint=%q", chk.Name, chk.Summary, chk.Hint)
		}
	}

	// Corrupt/insecure CredentialsErr emits scrubbed warning without raw secret bytes.
	repWarn := doctor.Run(context.Background(), doctor.Options{
		ConfigDir:       dir,
		Config:          &config.Config{AI: config.AIConfig{Profiles: map[string]engine.ModelProfile{}}},
		FallbackSecrets: map[string]string{"CUSTOM_DOC_AI_KEY": fbSecret},
		CredentialsErr:  errors.New("credentials.yaml insecure perms 0644: " + fbSecret),
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return &fakeDoctorReader{caps: &engine.ServerCapabilities{ServerVersion: "v1.34.0"}}, nil
		},
	})
	warnAIChk := findCheck(t, repWarn, "ai-profiles")
	if warnAIChk.Status != engine.DoctorStatusWarn || !strings.Contains(warnAIChk.Summary, "credentials.yaml") {
		t.Fatalf("expected credentials.yaml warning in ai-profiles, got (%q, %q)", warnAIChk.Status, warnAIChk.Summary)
	}
	if strings.Contains(warnAIChk.Summary, fbSecret) || strings.Contains(warnAIChk.Hint, fbSecret) {
		t.Fatalf("CredentialsErr warning leaked FallbackSecrets value: %+v", warnAIChk)
	}

	// Airgapped skips ProviderVertex profile cleanly.
	repAir := doctor.Run(context.Background(), doctor.Options{
		ConfigDir: dir,
		Airgapped: true,
		Config: &config.Config{
			AI: config.AIConfig{
				Profiles: map[string]engine.ModelProfile{
					"auto-vertex": {Name: "auto-vertex", Provider: engine.ProviderVertex, Model: "gemini-3.8-flash", Project: "my-gcp-proj", Location: "global"},
				},
			},
		},
		HTTPClient: client,
		ReaderFactory: func(_, _ string) (engine.ClusterReader, error) {
			return &fakeDoctorReader{caps: &engine.ServerCapabilities{ServerVersion: "v1.34.0"}}, nil
		},
	})
	airAIChk := findCheck(t, repAir, "ai-profiles")
	if airAIChk.Status != engine.DoctorStatusSkip {
		t.Fatalf("airgapped Vertex ai-profiles = (%q, %q), want skip", airAIChk.Status, airAIChk.Summary)
	}
}

type roundTripFuncDoctor func(*http.Request) (*http.Response, error)

func (f roundTripFuncDoctor) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
