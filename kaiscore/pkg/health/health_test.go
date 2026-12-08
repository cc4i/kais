package health_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/health"
)

type canICall struct {
	ns   string
	gvr  engine.GVR
	verb string
}

type healthFakeReader struct {
	docs        map[engine.GVR][]engine.ResourceDoc
	deniedGVRs  map[engine.GVR]bool
	missingGVRs map[engine.GVR]bool
	caps        *engine.ServerCapabilities
	canIFn      func(ns string, gvr engine.GVR, name, verb string) (bool, error)
	mu          sync.Mutex
	canICalls   []canICall
}

func (f *healthFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	if f.caps != nil {
		cp := *f.caps
		return &cp, nil
	}
	return &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34, EndpointSlices: true}, nil
}
func (f *healthFakeReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVRPods, nil
}
func (f *healthFakeReader) PreferredGVR(_ context.Context, candidates ...engine.GVR) (engine.GVR, bool, error) {
	for _, c := range candidates {
		if f.missingGVRs[c] {
			continue
		}
		return c, true, nil
	}
	return engine.GVR{}, false, nil
}
func (f *healthFakeReader) Get(context.Context, engine.GVR, string, string) (*engine.ResourceDoc, error) {
	return nil, io.EOF
}
func (f *healthFakeReader) List(_ context.Context, gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
	var out []engine.ResourceDoc
	for _, d := range f.docs[gvr] {
		if opts.Namespace == "" || d.Ref.Namespace == "" || d.Ref.Namespace == opts.Namespace {
			out = append(out, d)
		}
	}
	return out, nil
}
func (f *healthFakeReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (f *healthFakeReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (f *healthFakeReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{}, nil
}
func (f *healthFakeReader) CanI(_ context.Context, ns string, gvr engine.GVR, name, verb string) (bool, error) {
	f.mu.Lock()
	f.canICalls = append(f.canICalls, canICall{ns: ns, gvr: gvr, verb: verb})
	f.mu.Unlock()
	if f.canIFn != nil {
		return f.canIFn(ns, gvr, name, verb)
	}
	return !f.deniedGVRs[gvr], nil
}
func (f *healthFakeReader) DryRunPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.PatchPreview, error) {
	return nil, nil
}
func (f *healthFakeReader) ApplyPatch(context.Context, engine.GVR, string, string, []byte, engine.PatchType) (*engine.ResourceDoc, error) {
	return nil, nil
}
func (f *healthFakeReader) Close() {}

func makeExpiringCertPEM(t *testing.T, notAfter time.Time) string {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "payments.example.com"},
		NotBefore:    time.Now().Add(-24 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

func makeHelmReleaseData(t *testing.T, name, status, manifest string) string {
	t.Helper()
	payload := map[string]any{
		"name":     name,
		"version":  3,
		"info":     map[string]any{"status": status},
		"config":   map[string]any{"dbPassword": "DO_NOT_LEAK_HELM_VALUE_999"}, //nolint:gosec // synthetic Helm fixture for redaction test
		"manifest": manifest,
	}
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal helm: %v", err)
	}
	var gzBuf bytes.Buffer
	gz := gzip.NewWriter(&gzBuf)
	_, _ = gz.Write(rawJSON)
	_ = gz.Close()
	// Helm v3 stores base64(gzip(json)) inside Secret.data["release"] which is itself base64 encoded in raw K8s JSON.
	inner := base64.StdEncoding.EncodeToString(gzBuf.Bytes())
	return base64.StdEncoding.EncodeToString([]byte(inner))
}

func TestAll13AnalyzersRBACIsolationAndIncidentCorrelation(t *testing.T) {
	t.Parallel()

	expiringCert := makeExpiringCertPEM(t, time.Now().Add(5*24*time.Hour))
	helmBlob := makeHelmReleaseData(t, "payments", "failed", "apiVersion: policy/v1beta1\nkind: PodDisruptionBudget\nmetadata:\n  name: legacy-pdb\n")

	reader := &healthFakeReader{
		deniedGVRs: map[engine.GVR]bool{
			engine.GVRClusterRoleBindings: true, // Forces security_posture RBAC skip without aborting other 12!
		},
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "payments-1"},
					Labels: map[string]string{"app": "payments"},
					Raw: map[string]any{
						"spec": map[string]any{
							"containers": []any{map[string]any{"name": "app"}}, // BestEffort QoS
						},
						"status": map[string]any{
							"phase": "Running",
							"containerStatuses": []any{
								map[string]any{
									"name":         "app",
									"restartCount": int64(6),
									"state":        map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
									"lastState":    map[string]any{"terminated": map[string]any{"exitCode": int64(137), "reason": "OOMKilled"}},
								},
							},
						},
					},
				},
				{
					APIVersion: "v1", Kind: "Pod",
					Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "pending-pod"},
					Raw: map[string]any{
						"status": map[string]any{
							"phase": "Pending",
							"conditions": []any{
								map[string]any{"type": "PodScheduled", "status": "False", "reason": "Unschedulable", "message": "0/3 nodes available"},
							},
						},
					},
				},
			},
			engine.GVRPersistentVolumeClaims: {
				{
					APIVersion: "v1", Kind: "PersistentVolumeClaim",
					Ref: engine.ResourceRef{Version: "v1", Resource: "persistentvolumeclaims", Namespace: "prod", Name: "data-pvc"},
					Raw: map[string]any{"status": map[string]any{"phase": "Pending"}},
				},
			},
			engine.GVRNodes: {
				{
					APIVersion: "v1", Kind: "Node",
					Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-1"},
					Raw: map[string]any{
						"status": map[string]any{
							"nodeInfo": map[string]any{"kubeletVersion": "v1.34.1"},
							"conditions": []any{
								map[string]any{"type": "DiskPressure", "status": "True", "message": "disk full"},
								map[string]any{"type": "Ready", "status": "True"},
							},
						},
					},
				},
				{
					APIVersion: "v1", Kind: "Node",
					Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-old"},
					Raw: map[string]any{
						"status": map[string]any{
							"nodeInfo":   map[string]any{"kubeletVersion": "v1.30.5"}, // skew = 4 > 2
							"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
						},
					},
				},
			},
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1", Kind: "Deployment",
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "payments"},
					Raw: map[string]any{
						"spec": map[string]any{
							"replicas": int64(3),
							"selector": map[string]any{"matchLabels": map[string]any{"app": "payments"}},
						},
						"status": map[string]any{
							"readyReplicas":       int64(1),
							"unavailableReplicas": int64(2),
							"conditions": []any{
								map[string]any{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded"},
							},
						},
					},
				},
			},
			engine.GVRServices: {
				{
					APIVersion: "v1", Kind: "Service",
					Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "payments-svc"},
					Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "payments"}}},
				},
			},
			engine.GVREndpointSlices: {
				{
					APIVersion: "discovery.k8s.io/v1", Kind: "EndpointSlice",
					Ref:    engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "prod", Name: "payments-svc-abc"},
					Labels: map[string]string{"kubernetes.io/service-name": "payments-svc"},
					Raw:    map[string]any{"endpoints": []any{}},
				},
			},
			engine.GVRNetworkPolicies: {
				{
					APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
					Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "prod", Name: "deny-all"},
					Raw: map[string]any{
						"spec": map[string]any{
							"podSelector": map[string]any{"matchLabels": map[string]any{"app": "payments"}},
							"policyTypes": []any{"Ingress"},
							"ingress":     []any{},
						},
					},
				},
			},
			engine.GVRHorizontalPodAutoscalers: {
				{
					APIVersion: "autoscaling/v2", Kind: "HorizontalPodAutoscaler",
					Ref: engine.ResourceRef{Group: "autoscaling", Version: "v2", Resource: "horizontalpodautoscalers", Namespace: "prod", Name: "payments-hpa"},
					Raw: map[string]any{
						"spec":   map[string]any{"maxReplicas": int64(5)},
						"status": map[string]any{"currentReplicas": int64(5)},
					},
				},
			},
			engine.GVRPodDisruptionBudgets: {
				{
					APIVersion: "policy/v1", Kind: "PodDisruptionBudget",
					Ref: engine.ResourceRef{Group: "policy", Version: "v1", Resource: "poddisruptionbudgets", Namespace: "prod", Name: "payments-pdb"},
					Raw: map[string]any{
						"spec":   map[string]any{"selector": map[string]any{"matchLabels": map[string]any{"app": "payments"}}},
						"status": map[string]any{"disruptionsAllowed": int64(0)},
					},
				},
			},
			engine.GVRResourceQuotas: {
				{
					APIVersion: "v1", Kind: "ResourceQuota",
					Ref: engine.ResourceRef{Version: "v1", Resource: "resourcequotas", Namespace: "prod", Name: "prod-quota"},
					Raw: map[string]any{
						"status": map[string]any{
							"hard": map[string]any{"pods": "10"},
							"used": map[string]any{"pods": "9"},
						},
					},
				},
			},
			engine.GVRSecrets: {
				{
					APIVersion: "v1", Kind: "Secret",
					Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "payments-tls"},
					Raw: map[string]any{
						"type": "kubernetes.io/tls",
						"data": map[string]any{
							"tls.crt": base64.StdEncoding.EncodeToString([]byte(expiringCert)),
							"tls.key": base64.StdEncoding.EncodeToString([]byte("PRIVATE_TLS_KEY_NEVER_READ_999")),
						},
					},
				},
				{
					APIVersion: "v1", Kind: "Secret",
					Ref:    engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "sh.helm.release.v1.payments.v3"},
					Labels: map[string]string{"owner": "helm"},
					Raw: map[string]any{
						"type": "helm.sh/release.v1",
						"data": map[string]any{"release": helmBlob},
					},
				},
			},
			engine.GVREvents: {
				{
					APIVersion: "v1", Kind: "Event",
					Ref: engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-storm"},
					Raw: map[string]any{
						"type":           "Warning",
						"reason":         "BackOff",
						"count":          int64(18),
						"message":        "Back-off restarting failed container",
						"involvedObject": map[string]any{"kind": "Pod", "name": "payments-1", "namespace": "prod"},
					},
				},
			},
			engine.GVRNamespaces: {
				{
					APIVersion: "v1", Kind: "Namespace",
					Ref:        engine.ResourceRef{Version: "v1", Resource: "namespaces", Name: "stuck-ns"},
					Finalizers: []string{"kubernetes", "custom.io/finalizer"},
					Raw:        map[string]any{"status": map[string]any{"phase": "Terminating"}},
				},
			},
			engine.GVRValidatingWebhooks: {
				{
					APIVersion: "admissionregistration.k8s.io/v1", Kind: "ValidatingWebhookConfiguration",
					Ref: engine.ResourceRef{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations", Name: "gatekeeper-hook"},
					Raw: map[string]any{
						"webhooks": []any{
							map[string]any{
								"name":          "validate.gatekeeper.sh",
								"failurePolicy": "Fail",
								"clientConfig": map[string]any{
									"caBundle": base64.StdEncoding.EncodeToString([]byte(expiringCert)),
								},
							},
						},
					},
				},
			},
		},
	}

	runner := health.NewRunner(reader, "prod-gke")
	report, err := runner.Run(context.Background(), "prod")
	if err != nil {
		t.Fatalf("health.Runner.Run: %v", err)
	}
	if err := report.Validate(); err != nil {
		t.Fatalf("report.Validate: %v", err)
	}

	// All 17 analyzers must be accounted for
	if len(report.Analyzers) != 17 {
		t.Fatalf("expected 17 analyzer summaries, got %d: %+v", len(report.Analyzers), report.Analyzers)
	}

	statusByName := make(map[string]engine.AnalyzerSummary)
	for _, a := range report.Analyzers {
		statusByName[a.Name] = a
	}

	if statusByName["security_posture"].Status != engine.AnalyzerSkippedRBAC {
		t.Errorf("expected security_posture status=%q, got %q", engine.AnalyzerSkippedRBAC, statusByName["security_posture"].Status)
	}

	wantFindings := []string{
		"pod_crash_oom",
		"scheduling_storage",
		"node_conditions",
		"workload_rollout",
		"networking_policy",
		"autoscaling_pdb",
		"quota_limits",
		"tls_cert_expiry",
		"event_storm",
		"helm_gitops",
		"control_plane_ns",
		"k8s_upgrade_readiness",
	}
	for _, name := range wantFindings {
		if statusByName[name].FindingCount == 0 {
			t.Errorf("expected analyzer %q to produce findings, got %+v", name, statusByName[name])
		}
	}

	// Zero secret leaks from tls.key or Helm config values
	serialized, _ := json.Marshal(report)
	if strings.Contains(string(serialized), "PRIVATE_TLS_KEY_NEVER_READ_999") {
		t.Fatalf("tls_cert_expiry leaked tls.key content!")
	}
	if strings.Contains(string(serialized), "DO_NOT_LEAK_HELM_VALUE_999") {
		t.Fatalf("helm_gitops leaked Helm release config value!")
	}

	// IncidentCorrelator must collapse cascading findings & score < 100
	if len(report.Incidents) == 0 {
		t.Errorf("expected correlated Incidents to be non-empty")
	}
	if report.Score >= 100 || report.Score < 0 {
		t.Errorf("expected degraded cluster score in [0, 99], got %d", report.Score)
	}

	// Standalone upgrade-check runner
	upRep, err := runner.RunUpgradeReadiness(context.Background(), "prod")
	if err != nil {
		t.Fatalf("RunUpgradeReadiness: %v", err)
	}
	if len(upRep.Findings) < 3 {
		t.Errorf("expected >=3 upgrade readiness findings (skew, deprecated Helm API, PDB, webhook), got %d", len(upRep.Findings))
	}
}

func TestHealthSecurityPostureAuthorizedAndAPISkip(t *testing.T) {
	t.Parallel()

	reader := &healthFakeReader{
		missingGVRs: map[engine.GVR]bool{
			engine.GVRResourceQuotas: true, // Exercises AnalyzerSkippedAPI path
		},
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "priv-pod"},
					Raw: map[string]any{
						"spec": map[string]any{
							"hostNetwork": true,
							"containers":  []any{map[string]any{"name": "root", "securityContext": map[string]any{"privileged": true}}},
						},
					},
				},
			},
			engine.GVRClusterRoleBindings: {
				{
					APIVersion: "rbac.authorization.k8s.io/v1", Kind: "ClusterRoleBinding",
					Ref: engine.ResourceRef{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterrolebindings", Name: "dev-admin"},
					Raw: map[string]any{
						"roleRef":  map[string]any{"name": "cluster-admin"},
						"subjects": []any{map[string]any{"kind": "User", "name": "alice"}},
					},
				},
			},
			engine.GVRServices: {
				{
					APIVersion: "v1", Kind: "Service",
					Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "pending-lb"},
					Raw: map[string]any{"spec": map[string]any{"type": "LoadBalancer"}, "status": map[string]any{"loadBalancer": map[string]any{}}},
				},
			},
			engine.GVRIngresses: {
				{
					APIVersion: "networking.k8s.io/v1", Kind: "Ingress",
					Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "ingresses", Namespace: "prod", Name: "bad-ing"},
					Raw: map[string]any{
						"spec": map[string]any{
							"rules": []any{map[string]any{"http": map[string]any{"paths": []any{map[string]any{"backend": map[string]any{"service": map[string]any{"name": "missing-svc"}}}}}}},
						},
					},
				},
			},
			engine.GVRStatefulSets: {
				{
					APIVersion: "apps/v1", Kind: "StatefulSet",
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "prod", Name: "db"},
					Raw: map[string]any{"spec": map[string]any{"replicas": int64(3)}, "status": map[string]any{"readyReplicas": int64(1)}},
				},
			},
			engine.GVRJobs: {
				{
					APIVersion: "batch/v1", Kind: "Job",
					Ref: engine.ResourceRef{Group: "batch", Version: "v1", Resource: "jobs", Namespace: "prod", Name: "migrate"},
					Raw: map[string]any{"status": map[string]any{"failed": int64(2)}},
				},
			},
			engine.GVRArgoApplications: {
				{
					APIVersion: "argoproj.io/v1alpha1", Kind: "Application",
					Ref: engine.ResourceRef{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications", Namespace: "prod", Name: "payments-app"},
					Raw: map[string]any{"status": map[string]any{"sync": map[string]any{"status": "OutOfSync"}, "health": map[string]any{"status": "Degraded"}}},
				},
			},
			engine.GVRNodes: {
				{
					APIVersion: "v1", Kind: "Node",
					Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "cordoned-node"},
					Raw: map[string]any{
						"spec":   map[string]any{"unschedulable": true, "taints": []any{map[string]any{"key": "maint", "effect": "NoExecute"}}},
						"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False", "message": "kubelet stopped"}}},
					},
				},
			},
			engine.GVRPersistentVolumes: {
				{
					APIVersion: "v1", Kind: "PersistentVolume",
					Ref: engine.ResourceRef{Version: "v1", Resource: "persistentvolumes", Name: "pv-orphan"},
					Raw: map[string]any{"status": map[string]any{"phase": "Released"}},
				},
			},
		},
	}

	rep, err := health.NewRunner(reader, "prod").Run(context.Background(), "prod")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	byName := make(map[string]engine.AnalyzerSummary)
	for _, a := range rep.Analyzers {
		byName[a.Name] = a
	}
	if byName["quota_limits"].Status != engine.AnalyzerSkippedAPI {
		t.Errorf("expected quota_limits=%q, got %q", engine.AnalyzerSkippedAPI, byName["quota_limits"].Status)
	}
	if byName["security_posture"].FindingCount < 3 {
		t.Errorf("expected >=3 security_posture findings, got %d", byName["security_posture"].FindingCount)
	}
}

func TestRunnerRunAnalyzersSubsetAndIsolation(t *testing.T) {
	t.Parallel()

	crtB64 := base64.StdEncoding.EncodeToString([]byte(makeExpiringCertPEM(t, time.Now().Add(48*time.Hour))))
	reader := &healthFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRServices: {
				{
					APIVersion: "v1", Kind: "Service",
					Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "payments", Name: "pay-svc"},
					Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "pay"}}},
				},
			},
			engine.GVRSecrets: {
				{
					APIVersion: "v1", Kind: "Secret",
					Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "payments", Name: "pay-tls"},
					Raw: map[string]any{
						"type": "kubernetes.io/tls",
						"data": map[string]any{
							"tls.crt": crtB64,
							"tls.key": base64.StdEncoding.EncodeToString([]byte("PRIVATE-KEY-DO-NOT-LEAK")),
						},
					},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "payments", Name: "crash-0"},
					Raw: map[string]any{
						"status": map[string]any{
							"containerStatuses": []any{
								map[string]any{
									"name":  "app",
									"ready": false,
									"state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
								},
							},
						},
					},
				},
			},
		},
	}

	rep, err := health.NewRunner(reader, "prod-gke").RunAnalyzers(context.Background(), "payments", "networking_policy", "tls_cert_expiry")
	if err != nil {
		t.Fatalf("RunAnalyzers: %v", err)
	}
	if len(rep.Analyzers) != 2 {
		t.Fatalf("RunAnalyzers executed %d analyzers, want 2: %+v", len(rep.Analyzers), rep.Analyzers)
	}
	for _, f := range rep.Findings {
		if f.Analyzer == "pod_crash_oom" {
			t.Fatalf("unexpected non-network analyzer finding: %+v", f)
		}
		if strings.Contains(f.Message+f.Evidence+f.Remediation, "PRIVATE-KEY-DO-NOT-LEAK") {
			t.Fatalf("tls.key leaked into finding: %+v", f)
		}
	}
	if len(rep.Findings) < 2 {
		t.Fatalf("expected 0-endpoint service and expiring TLS findings, got %+v", rep.Findings)
	}
}

type dpv2FakeReader struct {
	*healthFakeReader
	sig            *engine.NetworkSignals
	sigErr         error
	hubbleDetected bool
	hubbleErr      error
	hubbleCalls    int
}

func (d *dpv2FakeReader) NetworkSignals(_ context.Context, _ engine.NetworkSignalsQuery) (*engine.NetworkSignals, error) {
	d.mu.Lock()
	sig, err := d.sig, d.sigErr
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return sig, nil
}

func (d *dpv2FakeReader) DetectHubbleRelay(_ context.Context) (bool, error) {
	d.mu.Lock()
	d.hubbleCalls++
	ok, err := d.hubbleDetected, d.hubbleErr
	d.mu.Unlock()
	if err != nil {
		return false, err
	}
	return ok, nil
}

func (d *dpv2FakeReader) probeCallCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.hubbleCalls
}

func TestDPv2AnalyzersCrossNamespaceAndNonDPv2Skip(t *testing.T) {
	t.Parallel()

	t.Run("non-DPv2 cluster skips all 4 DPv2 analyzers as AnalyzerSkippedAPI", func(t *testing.T) {
		t.Parallel()

		reader := &healthFakeReader{
			caps: &engine.ServerCapabilities{ServerVersion: "v1.34.0", Major: 1, Minor: 34, DataplaneV2: false},
			missingGVRs: map[engine.GVR]bool{
				engine.GVRFQDNNetworkPolicies:                 true,
				engine.GVRFQDNNetworkPoliciesV1Alpha1:         true,
				engine.GVRNetworkLoggings:                     true,
				engine.GVRServiceNetworkEndpointGroups:        true,
				engine.GVRServiceNetworkEndpointGroupsV1Beta1: true,
			},
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRPods: {
					{
						APIVersion: "v1", Kind: "Pod",
						Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "ok-pod"},
						Raw: map[string]any{
							"spec":   map[string]any{"containers": []any{map[string]any{"name": "app", "resources": map[string]any{"requests": map[string]any{"cpu": "10m"}}}}},
							"status": map[string]any{"phase": "Running"},
						},
					},
				},
			},
		}

		rep, err := health.NewRunner(reader, "non-dpv2").Run(context.Background(), "prod")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(rep.Analyzers) != 17 {
			t.Fatalf("expected 17 analyzers, got %d", len(rep.Analyzers))
		}
		byName := make(map[string]engine.AnalyzerSummary, len(rep.Analyzers))
		for _, a := range rep.Analyzers {
			byName[a.Name] = a
			if a.Status == engine.AnalyzerError {
				t.Errorf("unexpected AnalyzerError on %s: %s", a.Name, a.Reason)
			}
		}
		for _, name := range []string{"anetd_datapath_health", "fqdn_network_policy_audit", "dpv2_observability_readiness", "dpv2_drop_anomaly"} {
			if byName[name].Status != engine.AnalyzerSkippedAPI {
				t.Errorf("non-DPv2 %s status = %q, want %q (reason=%q)", name, byName[name].Status, engine.AnalyzerSkippedAPI, byName[name].Reason)
			}
		}
		if rep.Score != 100 {
			t.Errorf("non-DPv2 healthy cluster score = %d, want 100", rep.Score)
		}
	})

	t.Run("cross-namespace kube-system RBAC 403 and cluster-scoped CanI normalization", func(t *testing.T) {
		t.Parallel()

		base := &healthFakeReader{
			caps: &engine.ServerCapabilities{
				ServerVersion:     "v1.34.0",
				Major:             1,
				Minor:             34,
				DataplaneV2:       true,
				FQDNNetworkPolicy: true,
				NetworkLogging:    true,
			},
			missingGVRs: map[engine.GVR]bool{
				// v1alpha3 absent so RequiredGVRGroups must resolve v1alpha1 fallback.
				engine.GVRFQDNNetworkPolicies: true,
			},
			canIFn: func(ns string, gvr engine.GVR, _, _ string) (bool, error) {
				if ns == "kube-system" {
					return false, nil
				}
				// Cluster-scoped NetworkLogging must receive ns=="" after normalization.
				if gvr == engine.GVRNetworkLoggings {
					if ns != "" {
						return false, nil
					}
					return false, nil
				}
				return true, nil
			},
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRPods: {
					{
						APIVersion: "v1", Kind: "Pod",
						Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "checkout-0"},
						Labels: map[string]string{"app": "checkout"},
						Raw: map[string]any{
							"spec": map[string]any{
								"containers": []any{map[string]any{"name": "app", "resources": map[string]any{"requests": map[string]any{"cpu": "50m"}}}},
							},
							"status": map[string]any{
								"phase": "Running",
								"containerStatuses": []any{
									map[string]any{
										"name":  "app",
										"ready": false,
										"state": map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
									},
								},
							},
						},
					},
				},
				engine.GVRFQDNNetworkPoliciesV1Alpha1: {
					{
						APIVersion: "networking.gke.io/v1alpha1", Kind: "FQDNNetworkPolicy",
						Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "checkout-egress"},
						Raw: map[string]any{
							"spec": map[string]any{
								"podSelector": map[string]any{"matchLabels": map[string]any{"app": "checkout"}},
								"egress": []any{
									map[string]any{
										"to":    []any{map[string]any{"fqdns": []any{"api.stripe.com"}}},
										"ports": []any{map[string]any{"protocol": "TCP", "port": int64(443)}},
									},
								},
							},
						},
					},
				},
			},
		}

		reader := &dpv2FakeReader{
			healthFakeReader: base,
			sig: &engine.NetworkSignals{
				Available:      false,
				Source:         "unavailable",
				DegradedReason: "kube-system pods/proxy denied (Autopilot RBAC); configure MCPPresetPrometheus",
			},
		}

		rep, err := health.NewRunner(reader, "autopilot-gke").Run(context.Background(), "prod")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		byName := make(map[string]engine.AnalyzerSummary, len(rep.Analyzers))
		for _, a := range rep.Analyzers {
			byName[a.Name] = a
			if a.Status == engine.AnalyzerError {
				t.Errorf("unexpected AnalyzerError on %s: %s", a.Name, a.Reason)
			}
		}
		if byName["anetd_datapath_health"].Status != engine.AnalyzerSkippedRBAC {
			t.Errorf("anetd_datapath_health = %+v, want skipped-rbac", byName["anetd_datapath_health"])
		}
		if byName["dpv2_observability_readiness"].Status != engine.AnalyzerSkippedRBAC {
			t.Errorf("dpv2_observability_readiness = %+v, want skipped-rbac", byName["dpv2_observability_readiness"])
		}
		if byName["dpv2_drop_anomaly"].Status != engine.AnalyzerSkippedRBAC {
			t.Errorf("dpv2_drop_anomaly = %+v, want skipped-rbac", byName["dpv2_drop_anomaly"])
		}
		if byName["pod_crash_oom"].Status != engine.AnalyzerFindings || byName["pod_crash_oom"].FindingCount == 0 {
			t.Errorf("pod_crash_oom should still run in prod: %+v", byName["pod_crash_oom"])
		}
		if byName["fqdn_network_policy_audit"].Status != engine.AnalyzerFindings || byName["fqdn_network_policy_audit"].FindingCount == 0 {
			t.Errorf("fqdn_network_policy_audit (v1alpha1 fallback) should run in prod: %+v", byName["fqdn_network_policy_audit"])
		}

		// Verify cluster-scoped CanI calls normalized ns to "".
		var sawNormalizedNetLog, sawNormalizedNodes bool
		for _, c := range base.canICalls {
			if c.gvr == engine.GVRNetworkLoggings && c.ns == "" {
				sawNormalizedNetLog = true
			}
			if c.gvr == engine.GVRNetworkLoggings && c.ns != "" {
				t.Errorf("cluster-scoped NetworkLogging CanI received non-empty ns=%q", c.ns)
			}
			if c.gvr == engine.GVRNodes && c.ns == "" {
				sawNormalizedNodes = true
			}
			if c.gvr == engine.GVRNodes && c.ns != "" {
				t.Errorf("cluster-scoped Nodes CanI received non-empty ns=%q", c.ns)
			}
		}
		if !sawNormalizedNetLog || !sawNormalizedNodes {
			t.Errorf("expected normalized CanI calls with ns=\"\" (netlog=%v nodes=%v)", sawNormalizedNetLog, sawNormalizedNodes)
		}
	})
}

func TestDPv2AnalyzersPositiveFindingsAndCorrelation(t *testing.T) {
	t.Parallel()

	t.Run("anetd outage correlates to node workloads, fqdnnp catches missing DNS & zero pods, observability invokes Hubble probe, and drop anomaly respects L7 flags", func(t *testing.T) {
		t.Parallel()

		base := &healthFakeReader{
			caps: &engine.ServerCapabilities{
				ServerVersion:     "v1.34.0",
				Major:             1,
				Minor:             34,
				DataplaneV2:       true,
				FQDNNetworkPolicy: true,
				NetworkLogging:    true,
				HubbleRelay:       false, // Must trigger HubbleProbeProvider.DetectHubbleRelay!
			},
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRNodes: {
					{
						APIVersion: "v1", Kind: "Node",
						Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gke-node-1"},
						Raw: map[string]any{
							"status": map[string]any{
								"nodeInfo":   map[string]any{"kubeletVersion": "v1.34.0"},
								"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
							},
						},
					},
				},
				engine.GVRDeployments: {
					{
						APIVersion: "apps/v1", Kind: "Deployment",
						Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "payments"},
						Raw: map[string]any{
							"spec":   map[string]any{"replicas": int64(1), "selector": map[string]any{"matchLabels": map[string]any{"app": "payments"}}},
							"status": map[string]any{"readyReplicas": int64(1)},
						},
					},
				},
				engine.GVRServices: {
					{
						APIVersion: "v1", Kind: "Service",
						Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: "payments-svc"},
						Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": "payments"}}},
					},
				},
				engine.GVREndpointSlices: {
					{
						APIVersion: "discovery.k8s.io/v1", Kind: "EndpointSlice",
						Ref:    engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "prod", Name: "payments-svc-1"},
						Labels: map[string]string{"kubernetes.io/service-name": "payments-svc"},
						Raw:    map[string]any{"endpoints": []any{map[string]any{"conditions": map[string]any{"ready": true}}}},
					},
				},
				engine.GVRPods: {
					{
						APIVersion: "v1", Kind: "Pod",
						Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "payments-1"},
						Labels:    map[string]string{"app": "payments"},
						OwnerRefs: []engine.OwnerRef{{Kind: "Deployment", Name: "payments"}},
						Raw: map[string]any{
							"spec": map[string]any{
								"nodeName":   "gke-node-1",
								"containers": []any{map[string]any{"name": "app", "resources": map[string]any{"requests": map[string]any{"cpu": "100m"}}}},
							},
							"status": map[string]any{"phase": "Running"},
						},
					},
					{
						APIVersion: "v1", Kind: "Pod",
						Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "anetd-node1"},
						Labels: map[string]string{"k8s-app": "anetd"},
						Raw: map[string]any{
							"spec": map[string]any{"nodeName": "gke-node-1"},
							"status": map[string]any{
								"phase": "Running",
								"containerStatuses": []any{
									map[string]any{
										"name":         "cilium-agent",
										"ready":        false,
										"restartCount": int64(6),
										"state":        map[string]any{"waiting": map[string]any{"reason": "CrashLoopBackOff"}},
									},
								},
							},
						},
					},
					{
						APIVersion: "v1", Kind: "Pod",
						Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "kube-system", Name: "anetd-node2"},
						Labels: map[string]string{"k8s-app": "anetd"},
						Raw: map[string]any{
							"spec": map[string]any{"nodeName": "gke-node-2"},
							"status": map[string]any{
								"phase": "Running",
								"containerStatuses": []any{
									map[string]any{"name": "cilium-agent", "ready": true, "restartCount": int64(5)},
								},
							},
						},
					},
				},
				engine.GVRFQDNNetworkPolicies: {
					{
						APIVersion: "networking.gke.io/v1alpha3", Kind: "FQDNNetworkPolicy",
						Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "api-egress"},
						Raw: map[string]any{
							"spec": map[string]any{
								"podSelector": map[string]any{"matchLabels": map[string]any{"app": "payments"}},
								"egress": []any{
									map[string]any{
										"to":    []any{map[string]any{"fqdns": []any{"api.stripe.com"}}},
										"ports": []any{map[string]any{"protocol": "TCP", "port": int64(443)}},
									},
								},
							},
						},
					},
					{
						APIVersion: "networking.gke.io/v1alpha3", Kind: "FQDNNetworkPolicy",
						Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "unused-fqdn"},
						Raw: map[string]any{
							"spec": map[string]any{
								"podSelector": map[string]any{"matchLabels": map[string]any{"app": "ghost"}},
								"egress": []any{
									map[string]any{
										"to":    []any{map[string]any{"fqdns": []any{"kube-dns.kube-system.svc.cluster.local"}}},
										"ports": []any{map[string]any{"protocol": "UDP", "port": int64(53)}},
									},
								},
							},
						},
					},
				},
				engine.GVRNetworkLoggings: {
					{
						APIVersion: "networking.gke.io/v1alpha1", Kind: "NetworkLogging",
						Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "default"},
						Raw: map[string]any{
							"spec": map[string]any{
								"cluster": map[string]any{
									"allow": map[string]any{"log": true},
									"deny":  map[string]any{"log": false},
								},
							},
							"status": map[string]any{
								"conditions": []any{map[string]any{"type": "Ready", "status": "True"}},
							},
						},
					},
				},
			},
		}

		reader := &dpv2FakeReader{
			healthFakeReader: base,
			hubbleDetected:   false,
			sig: &engine.NetworkSignals{
				Available:        true,
				Source:           "anetd-metrics",
				DropRatePerS:     12.5,
				TCPRSTRatePerS:   8.4,
				DNSAvailable:     false,
				DNSErrorRatePerS: 9.0, // Must NOT trigger when DNSAvailable==false
				HTTPL7Available:  false,
				HTTP5xxRatePerS:  5.0, // Must NOT trigger when HTTPL7Available==false
				TopDropReasons: []engine.DropReasonCount{
					{Reason: "POLICY_DENIED", Direction: "egress", RatePerS: 4.5, Total: 45},
					{Reason: "CT_MAP_FULL", Direction: "egress", RatePerS: 1.0, Total: 10},
				},
			},
		}

		rep, err := health.NewRunner(reader, "dpv2-gke").Run(context.Background(), "prod")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if reader.probeCallCount() == 0 {
			t.Fatalf("expected dpv2_observability_readiness to invoke DetectHubbleRelay when HubbleRelay==false")
		}

		byAnalyzer := make(map[string][]engine.Finding)
		for _, f := range rep.Findings {
			byAnalyzer[f.Analyzer] = append(byAnalyzer[f.Analyzer], f)
		}

		if len(byAnalyzer["anetd_datapath_health"]) != 2 {
			t.Fatalf("expected 2 anetd_datapath_health findings (critical outage + warning restarts), got %+v", byAnalyzer["anetd_datapath_health"])
		}
		// Verify correlation from gke-node-1 to workload payments-1 via BlastRadiusGraph.
		var sawNodeIncident bool
		for _, inc := range rep.Incidents {
			if inc.RootCause.Resource == "nodes" && inc.RootCause.Name == "gke-node-1" && inc.Severity == engine.SeverityCritical {
				affected := make(map[string]bool)
				for _, a := range inc.Affected {
					affected[a.Name] = true
				}
				if affected["payments-1"] && affected["payments"] && affected["anetd-node1"] {
					sawNodeIncident = true
				}
			}
		}
		if !sawNodeIncident {
			t.Fatalf("expected critical Incident on nodes/gke-node-1 correlated to payments-1, payments, and anetd-node1; got %+v", rep.Incidents)
		}

		if len(byAnalyzer["fqdn_network_policy_audit"]) != 2 {
			t.Fatalf("expected 2 fqdn_network_policy_audit findings (missing CoreDNS + zero pods), got %+v", byAnalyzer["fqdn_network_policy_audit"])
		}
		if len(byAnalyzer["dpv2_observability_readiness"]) != 1 {
			t.Fatalf("expected 1 dpv2_observability_readiness warning for deny.log=false (since metrics active), got %+v", byAnalyzer["dpv2_observability_readiness"])
		}

		dropTitles := make(map[string]engine.Severity)
		for _, f := range byAnalyzer["dpv2_drop_anomaly"] {
			dropTitles[f.Title] = f.Severity
		}
		if dropTitles["Dataplane V2 Conntrack/BPF Map Exhaustion"] != engine.SeverityCritical ||
			dropTitles["Dataplane V2 Policy Denied Drops"] != engine.SeverityCritical ||
			dropTitles["Dataplane V2 Elevated TCP RST Rate"] != engine.SeverityWarning {
			t.Fatalf("unexpected dpv2_drop_anomaly findings: %+v", byAnalyzer["dpv2_drop_anomaly"])
		}
		if _, hasDNS := dropTitles["Dataplane V2 DNS Error Spike"]; hasDNS {
			t.Fatalf("unexpected DNS finding when DNSAvailable==false: %+v", byAnalyzer["dpv2_drop_anomaly"])
		}
		if _, hasHTTP := dropTitles["Dataplane V2 HTTP 5xx Spike"]; hasHTTP {
			t.Fatalf("unexpected HTTP finding when HTTPL7Available==false: %+v", byAnalyzer["dpv2_drop_anomaly"])
		}
	})

	t.Run("companion NetworkPolicy covers CoreDNS, healthy observability records pass reason, and active L7 emits DNS/HTTP warnings", func(t *testing.T) {
		t.Parallel()

		base := &healthFakeReader{
			caps: &engine.ServerCapabilities{
				ServerVersion:     "v1.34.0",
				Major:             1,
				Minor:             34,
				DataplaneV2:       true,
				FQDNNetworkPolicy: true,
				NetworkLogging:    true,
				HubbleRelay:       false,
			},
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRPods: {
					{
						APIVersion: "v1", Kind: "Pod",
						Ref:    engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-0"},
						Labels: map[string]string{"app": "web"},
					},
				},
				engine.GVRNetworkPolicies: {
					{
						APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
						Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "prod", Name: "allow-coredns"},
						Raw: map[string]any{
							"spec": map[string]any{
								"podSelector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
								"policyTypes": []any{"Egress"},
								"egress": []any{
									map[string]any{"ports": []any{map[string]any{"protocol": "UDP", "port": int64(53)}}},
								},
							},
						},
					},
				},
				engine.GVRFQDNNetworkPolicies: {
					{
						APIVersion: "networking.gke.io/v1alpha3", Kind: "FQDNNetworkPolicy",
						Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha3", Resource: "fqdnnetworkpolicies", Namespace: "prod", Name: "web-fqdn"},
						Raw: map[string]any{
							"spec": map[string]any{
								"podSelector": map[string]any{"matchLabels": map[string]any{"app": "web"}},
								"egress": []any{
									map[string]any{
										"to":    []any{map[string]any{"fqdns": []any{"api.github.com"}}},
										"ports": []any{map[string]any{"protocol": "TCP", "port": int64(443)}},
									},
								},
							},
						},
					},
				},
				engine.GVRNetworkLoggings: {
					{
						APIVersion: "networking.gke.io/v1alpha1", Kind: "NetworkLogging",
						Ref: engine.ResourceRef{Group: "networking.gke.io", Version: "v1alpha1", Resource: "networkloggings", Name: "default"},
						Raw: map[string]any{
							"spec": map[string]any{
								"cluster": map[string]any{
									"allow": map[string]any{"log": true},
									"deny":  map[string]any{"log": true},
								},
							},
							"status": map[string]any{
								"conditions": []any{map[string]any{"type": "Error", "status": "False"}},
							},
						},
					},
				},
			},
		}

		reader := &dpv2FakeReader{
			healthFakeReader: base,
			hubbleDetected:   true,
			sig: &engine.NetworkSignals{
				Available:        true,
				Source:           "anetd-metrics",
				DNSAvailable:     true,
				DNSErrorRatePerS: 2.0,
				HTTPL7Available:  true,
				HTTP5xxRatePerS:  1.5,
			},
		}

		rep, err := health.NewRunner(reader, "dpv2-healthy").RunAnalyzers(
			context.Background(),
			"prod",
			"fqdn_network_policy_audit",
			"dpv2_observability_readiness",
			"dpv2_drop_anomaly",
		)
		if err != nil {
			t.Fatalf("RunAnalyzers: %v", err)
		}
		if calls := reader.probeCallCount(); calls != 1 {
			t.Errorf("DetectHubbleRelay calls = %d, want 1", calls)
		}
		byName := make(map[string]engine.AnalyzerSummary, len(rep.Analyzers))
		for _, a := range rep.Analyzers {
			byName[a.Name] = a
		}
		if byName["fqdn_network_policy_audit"].Status != engine.AnalyzerPassed {
			t.Errorf("fqdn_network_policy_audit with companion DNS NetPol = %+v, want passed", byName["fqdn_network_policy_audit"])
		}
		if byName["dpv2_observability_readiness"].Status != engine.AnalyzerPassed || !strings.Contains(byName["dpv2_observability_readiness"].Reason, "hubbleRelay=true") {
			t.Errorf("dpv2_observability_readiness = %+v, want passed with hubbleRelay=true reason", byName["dpv2_observability_readiness"])
		}
		if byName["dpv2_drop_anomaly"].FindingCount != 2 {
			t.Errorf("expected 2 L7 DNS/HTTP findings when enabled, got %+v", rep.Findings)
		}
	})

	t.Run("dpv2_observability_readiness emits SeverityInfo when both metrics and Hubble unavailable", func(t *testing.T) {
		t.Parallel()

		base := &healthFakeReader{
			caps: &engine.ServerCapabilities{
				ServerVersion:  "v1.34.0",
				Major:          1,
				Minor:          34,
				DataplaneV2:    true,
				NetworkLogging: true,
				HubbleRelay:    false,
			},
		}
		reader := &dpv2FakeReader{
			healthFakeReader: base,
			hubbleDetected:   false,
			sig:              &engine.NetworkSignals{Available: false, DegradedReason: "metrics disabled"},
		}
		rep, err := health.NewRunner(reader, "dpv2-no-telemetry").RunAnalyzers(context.Background(), "prod", "dpv2_observability_readiness")
		if err != nil {
			t.Fatalf("RunAnalyzers: %v", err)
		}
		if len(rep.Findings) != 1 || rep.Findings[0].Severity != engine.SeverityInfo {
			t.Fatalf("expected single SeverityInfo telemetry gap finding, got %+v", rep.Findings)
		}
	})

	t.Run("dpv2_drop_anomaly skips when DataplaneV2 false and anetd DaemonSet deficit fires without pods", func(t *testing.T) {
		t.Parallel()

		base := &healthFakeReader{
			caps: &engine.ServerCapabilities{
				ServerVersion: "v1.34.0",
				Major:         1,
				Minor:         34,
				DataplaneV2:   false,
			},
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRDaemonSets: {
					{
						APIVersion: "apps/v1", Kind: "DaemonSet",
						Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "daemonsets", Namespace: "kube-system", Name: "anetd"},
						Raw: map[string]any{
							"status": map[string]any{
								"desiredNumberScheduled": int64(3),
								"numberReady":            int64(2),
								"numberUnavailable":      int64(1),
							},
						},
					},
				},
			},
		}
		reader := &dpv2FakeReader{
			healthFakeReader: base,
			sig:              &engine.NetworkSignals{Available: true, DropRatePerS: 9.0},
		}
		rep, err := health.NewRunner(reader, "mixed").RunAnalyzers(context.Background(), "prod", "dpv2_drop_anomaly", "anetd_datapath_health")
		if err != nil {
			t.Fatalf("RunAnalyzers: %v", err)
		}
		byName := make(map[string]engine.AnalyzerSummary, len(rep.Analyzers))
		for _, a := range rep.Analyzers {
			byName[a.Name] = a
		}
		if byName["dpv2_drop_anomaly"].Status != engine.AnalyzerSkippedAPI {
			t.Errorf("dpv2_drop_anomaly with DataplaneV2=false = %+v, want skipped-api", byName["dpv2_drop_anomaly"])
		}
		if byName["anetd_datapath_health"].Status != engine.AnalyzerFindings || byName["anetd_datapath_health"].FindingCount != 1 {
			t.Errorf("anetd_datapath_health DaemonSet deficit = %+v, want 1 finding", byName["anetd_datapath_health"])
		}
	})
}

func TestRunnerAnalyzerNamesCanonical17(t *testing.T) {
	t.Parallel()

	r := health.NewRunner(nil, "test")
	names := r.AnalyzerNames()
	if len(names) != 17 {
		t.Fatalf("len(AnalyzerNames()) = %d, want 17 (%v)", len(names), names)
	}
	seen := make(map[string]bool, len(names))
	for _, n := range names {
		if strings.TrimSpace(n) == "" {
			t.Fatalf("empty analyzer name in %v", names)
		}
		if seen[n] {
			t.Fatalf("duplicate analyzer name %q in %v", n, names)
		}
		seen[n] = true
	}
	for _, required := range []string{
		"pod_crash_oom",
		"scheduling_storage",
		"node_conditions",
		"autoscaling_pdb",
		"quota_limits",
		"k8s_upgrade_readiness",
		"anetd_datapath_health",
		"dpv2_drop_anomaly",
	} {
		if !seen[required] {
			t.Errorf("AnalyzerNames() missing canonical %q", required)
		}
	}
}
