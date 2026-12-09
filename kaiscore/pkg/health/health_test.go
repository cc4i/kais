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
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
	"github.com/cc4i/kais/kaiscore/pkg/health"
)

type canICall struct {
	ns   string
	gvr  engine.GVR
	verb string
}

type healthFakeReader struct {
	docs           map[engine.GVR][]engine.ResourceDoc
	deniedGVRs     map[engine.GVR]bool
	missingGVRs    map[engine.GVR]bool
	listErrs       map[engine.GVR]error
	listFn         func(gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error)
	caps           *engine.ServerCapabilities
	canIFn         func(ns string, gvr engine.GVR, name, verb string) (bool, error)
	mu             sync.Mutex
	canICalls      []canICall
	capsCalls      int
	preferredCalls int
	listCalls      int
}

func (f *healthFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	f.mu.Lock()
	f.capsCalls++
	f.mu.Unlock()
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
	f.mu.Lock()
	f.preferredCalls++
	f.mu.Unlock()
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
	f.mu.Lock()
	f.listCalls++
	f.mu.Unlock()
	if f.listFn != nil {
		return f.listFn(gvr, opts)
	}
	if err := f.listErrs[gvr]; err != nil {
		return nil, err
	}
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

	// All 21 analyzers must be accounted for
	if len(report.Analyzers) != 21 {
		t.Fatalf("expected 21 analyzer summaries, got %d: %+v", len(report.Analyzers), report.Analyzers)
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
		if len(rep.Analyzers) != 21 {
			t.Fatalf("expected 21 analyzers, got %d", len(rep.Analyzers))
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

func TestRunnerAnalyzerNamesCanonical21(t *testing.T) {
	t.Parallel()

	r := health.NewRunner(nil, "test")
	names := r.AnalyzerNames()
	if len(names) != 21 {
		t.Fatalf("len(AnalyzerNames()) = %d, want 21 (%v)", len(names), names)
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
		"accel_hardware_health",
		"accel_utilization_waste",
		"accel_scheduling_queue",
		"ai_workload_runtime",
	} {
		if !seen[required] {
			t.Errorf("AnalyzerNames() missing canonical %q", required)
		}
	}
}

func TestQuotaLimitsMixedQuantitiesAndOptionalLimitRangeRBAC(t *testing.T) {
	t.Parallel()

	t.Run("parses CPU, memory, storage, decimal/SI counts and detects LimitRange violation", func(t *testing.T) {
		t.Parallel()

		created := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
		reader := &healthFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRResourceQuotas: {
					{
						APIVersion: "v1", Kind: "ResourceQuota",
						Ref:       engine.ResourceRef{Version: "v1", Resource: "resourcequotas", Namespace: "prod", Name: "prod-quota"},
						CreatedAt: created,
						Raw: map[string]any{
							"status": map[string]any{
								"hard": map[string]any{
									"limits.cpu":       "2",
									"requests.cpu":     "2",
									"limits.memory":    "4Gi",
									"requests.memory":  "1Gi",
									"requests.storage": "1Ti",
									"fast.storage":     "20Gi",
									"pods":             "10",
									"configmaps":       "2k",
									"nvidia.com/gpu":   "1.5",
									"services":         "10",
								},
								"used": map[string]any{
									"limits.cpu":       "1800m",  // 90% -> warn
									"requests.cpu":     "500m",   // 25% -> ok
									"limits.memory":    "3600Mi", // ~88% -> warn
									"requests.memory":  "512Mi",  // 50% -> ok
									"requests.storage": "900Gi",  // ~88% -> warn
									"fast.storage":     "10Gi",   // 50% -> ok
									"pods":             "9",      // 90% -> warn
									"configmaps":       "1800",   // 90% -> warn
									"nvidia.com/gpu":   "1.5",    // 100% -> warn
									"services":         "2",      // 20% -> ok
								},
							},
						},
					},
				},
				engine.GVRLimitRanges: {
					{
						APIVersion: "v1", Kind: "LimitRange",
						Ref: engine.ResourceRef{Version: "v1", Resource: "limitranges", Namespace: "prod", Name: "mem-limits"},
						Raw: map[string]any{
							"spec": map[string]any{
								"limits": []any{
									map[string]any{
										"type": "Container",
										"max":  map[string]any{"memory": "512Mi", "cpu": "1"},
									},
								},
							},
						},
					},
				},
				engine.GVRPods: {
					{
						APIVersion: "v1", Kind: "Pod",
						Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "oversized-pod"},
						CreatedAt: created,
						Raw: map[string]any{
							"spec": map[string]any{
								"containers": []any{
									map[string]any{
										"name": "worker",
										"resources": map[string]any{
											"requests": map[string]any{"memory": "1Gi", "cpu": "500m"},
										},
									},
								},
							},
						},
					},
					{
						APIVersion: "v1", Kind: "Pod",
						Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "besteffort-pod"},
						Raw: map[string]any{
							"spec": map[string]any{
								"containers": []any{map[string]any{"name": "app"}},
							},
						},
					},
				},
			},
		}

		rep, err := health.NewRunner(reader, "prod").RunAnalyzers(context.Background(), "prod", "quota_limits")
		if err != nil {
			t.Fatalf("RunAnalyzers: %v", err)
		}

		var quotaHits []string
		var sawLimitRangeViolation bool
		var sawBestEffortPosture bool
		for _, f := range rep.Findings {
			switch f.Title {
			case "ResourceQuota High Utilization":
				if f.Severity != engine.SeverityWarning {
					t.Errorf("expected Warning severity for quota finding, got %q", f.Severity)
				}
				quotaHits = append(quotaHits, f.Message)
			case "LimitRange Violation":
				sawLimitRangeViolation = true
			case "BestEffort QoS Pod":
				if f.Category != engine.FindingCategoryPosture {
					t.Errorf("BestEffort QoS Pod category = %q, want %q", f.Category, engine.FindingCategoryPosture)
				}
				if f.ObservedAt != nil {
					t.Errorf("BestEffort QoS Pod ObservedAt = %v, want nil (static posture)", f.ObservedAt)
				}
				sawBestEffortPosture = true
			}
		}

		joined := strings.Join(quotaHits, "\n")
		for _, want := range []string{"1800m/2", "3600Mi/4Gi", "900Gi/1Ti", "9/10", "1800/2k", "1.5/1.5"} {
			if !strings.Contains(joined, want) {
				t.Errorf("expected quota finding containing %q, got:\n%s", want, joined)
			}
		}
		for _, unwanted := range []string{"500m/2", "512Mi/1Gi", "10Gi/20Gi", "2/10"} {
			if strings.Contains(joined, unwanted) {
				t.Errorf("unexpected false quota finding containing %q in:\n%s", unwanted, joined)
			}
		}
		if len(quotaHits) != 6 {
			t.Errorf("expected exactly 6 high-utilization quota findings, got %d:\n%s", len(quotaHits), joined)
		}
		if !sawLimitRangeViolation {
			t.Errorf("expected LimitRange Violation finding for 1Gi > 512Mi max, got %+v", rep.Findings)
		}
		if !sawBestEffortPosture {
			t.Errorf("expected BestEffort QoS Pod posture finding, got %+v", rep.Findings)
		}
	})

	t.Run("optional LimitRange degrades silently on RBAC 403 or missing API without skipping quota_limits", func(t *testing.T) {
		t.Parallel()

		reader := &healthFakeReader{
			deniedGVRs:  map[engine.GVR]bool{engine.GVRLimitRanges: true},
			missingGVRs: map[engine.GVR]bool{engine.GVRLimitRanges: true},
			listErrs:    map[engine.GVR]error{engine.GVRLimitRanges: engine.ErrForbidden},
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRResourceQuotas: {
					{
						APIVersion: "v1", Kind: "ResourceQuota",
						Ref: engine.ResourceRef{Version: "v1", Resource: "resourcequotas", Namespace: "prod", Name: "q1"},
						Raw: map[string]any{
							"status": map[string]any{
								"hard": map[string]any{"limits.cpu": "2"},
								"used": map[string]any{"limits.cpu": "1800m"},
							},
						},
					},
				},
				engine.GVRPods: {
					{
						APIVersion: "v1", Kind: "Pod",
						Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "be-1"},
						Raw: map[string]any{"spec": map[string]any{"containers": []any{map[string]any{"name": "app"}}}},
					},
				},
			},
		}

		rep, err := health.NewRunner(reader, "prod").RunAnalyzers(context.Background(), "prod", "quota_limits")
		if err != nil {
			t.Fatalf("RunAnalyzers: %v", err)
		}
		if len(rep.Analyzers) != 1 || rep.Analyzers[0].Status != engine.AnalyzerFindings {
			t.Fatalf("expected quota_limits to run and produce findings despite LimitRange 403, got %+v", rep.Analyzers)
		}
		if len(rep.Findings) != 2 {
			t.Fatalf("expected 2 findings (ResourceQuota + BestEffort), got %+v", rep.Findings)
		}
	})
}

func TestNetworkingPolicyEndpointSlicesErrorVsEmptySlice(t *testing.T) {
	t.Parallel()

	makeServices := func(n int) []engine.ResourceDoc {
		svcs := make([]engine.ResourceDoc, 0, n)
		for i := 0; i < n; i++ {
			svcs = append(svcs, engine.ResourceDoc{
				APIVersion: "v1", Kind: "Service",
				Ref: engine.ResourceRef{Version: "v1", Resource: "services", Namespace: "prod", Name: fmt.Sprintf("svc-%d", i)},
				Raw: map[string]any{"spec": map[string]any{"selector": map[string]any{"app": fmt.Sprintf("app-%d", i)}}},
			})
		}
		return svcs
	}

	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "403 forbidden", err: engine.ErrForbidden},
		{name: "non-403 api error", err: errors.New("apiserver timeout")},
	} {
		t.Run("suppresses false Criticals on EndpointSlices "+tc.name, func(t *testing.T) {
			t.Parallel()
			reader := &healthFakeReader{
				listErrs: map[engine.GVR]error{engine.GVREndpointSlices: tc.err},
				docs: map[engine.GVR][]engine.ResourceDoc{
					engine.GVRServices: makeServices(5),
				},
			}
			rep, err := health.NewRunner(reader, "prod").RunAnalyzers(context.Background(), "prod", "networking_policy")
			if err != nil {
				t.Fatalf("RunAnalyzers: %v", err)
			}
			var infoCount int
			for _, f := range rep.Findings {
				if f.Title == "Service Zero Ready Endpoints" || f.Severity == engine.SeverityCritical {
					t.Fatalf("unexpected false Critical finding when EndpointSlices failed: %+v", f)
				}
				if f.Severity == engine.SeverityInfo && strings.Contains(strings.ToLower(f.Title+f.Message), "endpointslice") {
					infoCount++
				}
			}
			if infoCount != 1 {
				t.Errorf("expected exactly 1 SeverityInfo EndpointSlices diagnostic, got %d (%+v)", infoCount, rep.Findings)
			}
		})
	}

	t.Run("emits Critical on clean empty EndpointSlices and tags default-deny NetworkPolicy as posture", func(t *testing.T) {
		t.Parallel()
		reader := &healthFakeReader{
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRServices:       makeServices(1),
				engine.GVREndpointSlices: {},
				engine.GVRNetworkPolicies: {
					{
						APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
						Ref: engine.ResourceRef{Group: "networking.k8s.io", Version: "v1", Resource: "networkpolicies", Namespace: "prod", Name: "deny-egress"},
						Raw: map[string]any{
							"spec": map[string]any{
								"policyTypes": []any{"Egress"},
								"egress":      []any{},
							},
						},
					},
				},
			},
		}
		rep, err := health.NewRunner(reader, "prod").RunAnalyzers(context.Background(), "prod", "networking_policy")
		if err != nil {
			t.Fatalf("RunAnalyzers: %v", err)
		}
		var sawCritSvc, sawPostureNP bool
		for _, f := range rep.Findings {
			if f.Title == "Service Zero Ready Endpoints" && f.Severity == engine.SeverityCritical {
				sawCritSvc = true
			}
			if f.Title == "NetworkPolicy Default-Deny Egress" {
				if f.Category != engine.FindingCategoryPosture || f.ObservedAt != nil {
					t.Errorf("default-deny NetworkPolicy should be posture with nil ObservedAt, got cat=%q obs=%v", f.Category, f.ObservedAt)
				}
				sawPostureNP = true
			}
		}
		if !sawCritSvc {
			t.Errorf("expected Service Zero Ready Endpoints Critical finding, got %+v", rep.Findings)
		}
		if !sawPostureNP {
			t.Errorf("expected NetworkPolicy Default-Deny Egress posture finding, got %+v", rep.Findings)
		}
	})
}

func TestPodCrashOOMAndSignalsDistinguish139And137AcrossStates(t *testing.T) {
	t.Parallel()

	t1 := "2026-12-08T10:00:00Z"
	makeTermPod := func(name, stateField string, exitCode int64, reason string) engine.ResourceDoc {
		return engine.ResourceDoc{
			APIVersion: "v1", Kind: "Pod",
			Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: name},
			Raw: map[string]any{
				"status": map[string]any{
					"containerStatuses": []any{
						map[string]any{
							"name":         "app",
							"restartCount": int64(2),
							stateField: map[string]any{
								"terminated": map[string]any{
									"exitCode":   exitCode,
									"reason":     reason,
									"finishedAt": t1,
								},
							},
						},
					},
				},
			},
		}
	}

	reader := &healthFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRPods: {
				makeTermPod("segv-last", "lastState", 139, "Error"),
				makeTermPod("segv-cur", "state", 139, "Error"),
				makeTermPod("oom-last", "lastState", 137, "OOMKilled"),
				makeTermPod("oom-cur", "state", 137, "OOMKilled"),
				makeTermPod("kill-last", "lastState", 137, "Error"),
				makeTermPod("kill-cur", "state", 137, "Error"),
				{
					APIVersion: "v1", Kind: "Pod",
					Ref: engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "oom-both"},
					Raw: map[string]any{
						"status": map[string]any{
							"containerStatuses": []any{
								map[string]any{
									"name":         "app",
									"restartCount": int64(3),
									"state":        map[string]any{"terminated": map[string]any{"exitCode": int64(137), "reason": "OOMKilled", "finishedAt": t1}},
									"lastState":    map[string]any{"terminated": map[string]any{"exitCode": int64(137), "reason": "OOMKilled", "finishedAt": t1}},
								},
							},
						},
					},
				},
			},
		},
	}

	rep, err := health.NewRunner(reader, "prod").RunAnalyzers(context.Background(), "prod", "pod_crash_oom")
	if err != nil {
		t.Fatalf("RunAnalyzers: %v", err)
	}

	byPod := make(map[string][]engine.Finding)
	for _, f := range rep.Findings {
		byPod[f.Resource.Name] = append(byPod[f.Resource.Name], f)
	}

	wantTitle := map[string]string{
		"segv-last": "Container Segmentation Fault (SIGSEGV)",
		"segv-cur":  "Container Segmentation Fault (SIGSEGV)",
		"oom-last":  "OOMKilled",
		"oom-cur":   "OOMKilled",
		"kill-last": "Container Killed (SIGKILL / Possible OOM)",
		"kill-cur":  "Container Killed (SIGKILL / Possible OOM)",
		"oom-both":  "OOMKilled",
	}
	for podName, want := range wantTitle {
		fs := byPod[podName]
		if len(fs) != 1 {
			t.Fatalf("pod %s: got %d findings (%+v), want 1", podName, len(fs), fs)
		}
		if fs[0].Title != want {
			t.Errorf("pod %s: title = %q, want %q", podName, fs[0].Title, want)
		}
		if (podName == "segv-last" || podName == "segv-cur") && strings.Contains(fs[0].Title+fs[0].Message, "OOMKilled") {
			t.Errorf("pod %s (SIGSEGV 139) must not conflate with OOMKilled: %+v", podName, fs[0])
		}
		if fs[0].ObservedAt == nil {
			t.Errorf("pod %s: expected non-nil ObservedAt from finishedAt", podName)
		}
	}
}

func TestUpgradeCheckTargetVersionFailsBeforeClusterNoDoubleSubtitleAndGuardsDowngrade(t *testing.T) {
	t.Parallel()

	t.Run("invalid target versions fail before any cluster calls with exact format hint", func(t *testing.T) {
		t.Parallel()
		for _, bad := range []string{"not-a-version", "v1.34.2", "2.0", "1.100", "1.-2"} {
			if _, _, _, err := health.ParseTargetK8sVersion(bad); err == nil || !strings.Contains(err.Error(), `expected "1.XX" or "v1.XX"`) {
				t.Errorf("ParseTargetK8sVersion(%q) err = %v, want error containing expected \"1.XX\" or \"v1.XX\"", bad, err)
			}
			reader := &healthFakeReader{}
			_, err := health.NewRunner(reader, "prod").RunUpgradeReadinessWithTarget(context.Background(), "prod", bad)
			if err == nil || !strings.Contains(err.Error(), `expected "1.XX" or "v1.XX"`) {
				t.Errorf("RunUpgradeReadinessWithTarget(%q) err = %v, want format error", bad, err)
			}
			if reader.capsCalls != 0 || reader.listCalls != 0 || reader.preferredCalls != 0 || len(reader.canICalls) != 0 {
				t.Errorf("RunUpgradeReadinessWithTarget(%q) made cluster API calls before validation: caps=%d list=%d pref=%d cani=%d",
					bad, reader.capsCalls, reader.listCalls, reader.preferredCalls, len(reader.canICalls))
			}
		}
		maj, minor, norm, err := health.ParseTargetK8sVersion("1.34")
		if err != nil || maj != 1 || minor != 34 || norm != "v1.34" {
			t.Fatalf("ParseTargetK8sVersion(\"1.34\") = (%d, %d, %q, %v), want (1, 34, \"v1.34\", nil)", maj, minor, norm, err)
		}
		maj, minor, norm, err = health.ParseTargetK8sVersion("v1.34")
		if err != nil || maj != 1 || minor != 34 || norm != "v1.34" {
			t.Fatalf("ParseTargetK8sVersion(\"v1.34\") = (%d, %d, %q, %v), want (1, 34, \"v1.34\", nil)", maj, minor, norm, err)
		}
	})

	t.Run("rejects downgrade and same-version target when caps.Minor > 0", func(t *testing.T) {
		t.Parallel()
		for _, target := range []string{"1.30", "v1.32"} {
			reader := &healthFakeReader{
				caps: &engine.ServerCapabilities{ServerVersion: "v1.32.4", Major: 1, Minor: 32},
			}
			_, err := health.NewRunner(reader, "prod").RunUpgradeReadinessWithTarget(context.Background(), "prod", target)
			if err == nil {
				t.Fatalf("expected error rejecting non-upgrade target %q against v1.32", target)
			}
			if reader.listCalls != 0 {
				t.Errorf("downgrade rejection should not list cluster resources, got listCalls=%d", reader.listCalls)
			}
		}
	})

	t.Run("evaluates target skew, multi-minor jump, and version-gated API removals", func(t *testing.T) {
		t.Parallel()
		helmV1Beta3 := makeHelmReleaseData(t, "fc-rel", "deployed", "apiVersion: flowcontrol.apiserver.k8s.io/v1beta3\nkind: FlowSchema\n")
		helmPolicy := makeHelmReleaseData(t, "pdb-rel", "deployed", "apiVersion: policy/v1beta1\nkind: PodDisruptionBudget\n")

		// Cluster v1.30: omitting target checks current+1 = v1.31 -> v1beta3 (removed in 32) NOT flagged, policy/v1beta1 (removed in 25) IS flagged.
		reader30 := &healthFakeReader{
			caps: &engine.ServerCapabilities{ServerVersion: "v1.30.2", Major: 1, Minor: 30},
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRNodes: {
					{
						APIVersion: "v1", Kind: "Node",
						Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "n-30"},
						Raw: map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.30.2"}}},
					},
				},
				engine.GVRSecrets: {
					{
						APIVersion: "v1", Kind: "Secret",
						Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "sh.helm.release.v1.fc.v1"},
						Raw: map[string]any{"type": "helm.sh/release.v1", "data": map[string]any{"release": helmV1Beta3}},
					},
					{
						APIVersion: "v1", Kind: "Secret",
						Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "sh.helm.release.v1.pdb.v1"},
						Raw: map[string]any{"type": "helm.sh/release.v1", "data": map[string]any{"release": helmPolicy}},
					},
				},
			},
		}
		rep31, err := health.NewRunner(reader30, "prod").RunUpgradeReadiness(context.Background(), "prod")
		if err != nil {
			t.Fatalf("RunUpgradeReadiness: %v", err)
		}
		var sawPolicy31, sawV1Beta3At31 bool
		for _, f := range rep31.Findings {
			if strings.Contains(f.Message, "policy/v1beta1") {
				sawPolicy31 = true
			}
			if strings.Contains(f.Message, "flowcontrol.apiserver.k8s.io/v1beta3") {
				sawV1Beta3At31 = true
			}
		}
		if !sawPolicy31 || sawV1Beta3At31 {
			t.Errorf("at v1.30 default target (v1.31): sawPolicy=%v (want true), sawV1Beta3=%v (want false)", sawPolicy31, sawV1Beta3At31)
		}

		// Cluster v1.32 with node v1.31 -> target v1.34: flags skew (34-31=3 > 2), multi-minor jump (34-32=2 > 1), and v1beta3 (32 <= 34).
		reader32 := &healthFakeReader{
			caps: &engine.ServerCapabilities{ServerVersion: "v1.32.0", Major: 1, Minor: 32},
			docs: map[engine.GVR][]engine.ResourceDoc{
				engine.GVRNodes: {
					{
						APIVersion: "v1", Kind: "Node",
						Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-31"},
						Raw: map[string]any{"status": map[string]any{"nodeInfo": map[string]any{"kubeletVersion": "v1.31.4"}}},
					},
				},
				engine.GVRSecrets: {
					{
						APIVersion: "v1", Kind: "Secret",
						Ref: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "sh.helm.release.v1.fc.v1"},
						Raw: map[string]any{"type": "helm.sh/release.v1", "data": map[string]any{"release": helmV1Beta3}},
					},
				},
			},
		}
		rep34, err := health.NewRunner(reader32, "prod").RunUpgradeReadinessWithTarget(context.Background(), "prod", "1.34")
		if err != nil {
			t.Fatalf("RunUpgradeReadinessWithTarget(1.34): %v", err)
		}
		var sawSkew, sawJump, sawV1Beta3 bool
		for _, f := range rep34.Findings {
			if f.Category != engine.FindingCategoryUpgrade {
				t.Errorf("upgrade finding category = %q, want %q: %+v", f.Category, engine.FindingCategoryUpgrade, f)
			}
			if f.ObservedAt != nil {
				t.Errorf("upgrade finding ObservedAt = %v, want nil", f.ObservedAt)
			}
			if strings.Contains(strings.ToLower(f.Title), "skew") && f.Severity == engine.SeverityCritical {
				sawSkew = true
			}
			if strings.Contains(strings.ToLower(f.Title), "jump") && f.Severity == engine.SeverityCritical {
				sawJump = true
			}
			if strings.Contains(f.Message, "flowcontrol.apiserver.k8s.io/v1beta3") && f.Severity == engine.SeverityCritical {
				sawV1Beta3 = true
			}
		}
		if !sawSkew || !sawJump || !sawV1Beta3 {
			t.Errorf("target 1.34 findings missing expected checks: skew=%v jump=%v v1beta3=%v; findings=%+v", sawSkew, sawJump, sawV1Beta3, rep34.Findings)
		}
		view := engine.FormatHealthView(rep34, "Kubernetes Upgrade Readiness", engine.TierLocalFast, "tier0", nil)
		if strings.Count(view.Subtitle, "Target v1.34") > 1 {
			t.Errorf("double Target v1.34 subtitle prefix detected: %q", view.Subtitle)
		}
	})
}

func TestUpgradeWebhookBackendHACrossNamespaceRBAC403AndClientConfigURLAirgap(t *testing.T) {
	t.Parallel()

	var urlDialed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		urlDialed.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	makeWebhookConfig := func(name, svcNS, svcName, rawURL, failurePolicy string) engine.ResourceDoc {
		cc := map[string]any{}
		if svcName != "" {
			cc["service"] = map[string]any{"namespace": svcNS, "name": svcName}
		}
		if rawURL != "" {
			cc["url"] = rawURL
		}
		rules := []any{
			map[string]any{"apiGroups": []any{"kueue.x-k8s.io"}, "resources": []any{"workloads"}},
		}
		return engine.ResourceDoc{
			APIVersion: "admissionregistration.k8s.io/v1",
			Kind:       "ValidatingWebhookConfiguration",
			Ref:        engine.ResourceRef{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations", Name: name},
			Raw: map[string]any{
				"webhooks": []any{
					map[string]any{
						"name":          name + ".example.io",
						"failurePolicy": failurePolicy,
						"rules":         rules,
						"namespaceSelector": map[string]any{
							"matchExpressions": []any{
								map[string]any{"key": "kubernetes.io/metadata.name", "operator": "NotIn", "values": []any{"kube-system"}},
							},
						},
						"clientConfig": cc,
					},
				},
			},
		}
	}

	reader := &healthFakeReader{
		canIFn: func(ns string, gvr engine.GVR, _, verb string) (bool, error) {
			if gvr == engine.GVREndpointSlices && ns == "restricted-ns" && verb == "list" {
				return false, nil
			}
			return true, nil
		},
		listFn: func(gvr engine.GVR, opts engine.ListOptions) ([]engine.ResourceDoc, error) {
			if gvr == engine.GVREndpointSlices {
				switch opts.Namespace {
				case "err-ns":
					return nil, errors.New("apiserver error")
				case "webhook-ha":
					return []engine.ResourceDoc{
						{
							Ref:    engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "webhook-ha", Name: "ha-svc-1"},
							Labels: map[string]string{"kubernetes.io/service-name": "ha-svc"},
							Raw: map[string]any{
								"endpoints": []any{
									map[string]any{"conditions": map[string]any{"ready": true}},
									map[string]any{"conditions": map[string]any{"ready": true}},
								},
							},
						},
					}, nil
				case "webhook-single":
					return []engine.ResourceDoc{
						{
							Ref:    engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "webhook-single", Name: "single-svc-1"},
							Labels: map[string]string{"kubernetes.io/service-name": "single-svc"},
							Raw: map[string]any{
								"endpoints": []any{
									map[string]any{"conditions": map[string]any{"ready": true}},
								},
							},
						},
					}, nil
				case "webhook-down":
					return []engine.ResourceDoc{
						{
							Ref:    engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "webhook-down", Name: "dead-svc-1"},
							Labels: map[string]string{"kubernetes.io/service-name": "dead-svc"},
							Raw:    map[string]any{"endpoints": []any{}},
						},
					}, nil
				default:
					return nil, nil
				}
			}
			if gvr == engine.GVRValidatingWebhooks {
				return []engine.ResourceDoc{
					makeWebhookConfig("wh-ha", "webhook-ha", "ha-svc", "", "Fail"),
					makeWebhookConfig("wh-single", "webhook-single", "single-svc", "", "Fail"),
					makeWebhookConfig("wh-single-ignore", "webhook-single", "single-svc", "", "Ignore"),
					makeWebhookConfig("wh-down", "webhook-down", "dead-svc", "", "Fail"),
					makeWebhookConfig("wh-rbac403", "restricted-ns", "secret-svc", "", "Fail"),
					makeWebhookConfig("wh-listerr", "err-ns", "err-svc", "", "Fail"),
					makeWebhookConfig("wh-url", "", "", srv.URL+"/validate", "Fail"),
				}, nil
			}
			return nil, nil
		},
	}

	rep, err := health.NewRunner(reader, "airgap").RunUpgradeReadiness(context.Background(), "prod")
	if err != nil {
		t.Fatalf("RunUpgradeReadiness: %v", err)
	}
	if urlDialed.Load() != 0 {
		t.Fatalf("upgradeReadinessAnalyzer dialed clientConfig.url %d times; must never probe URL over network", urlDialed.Load())
	}

	byConfig := make(map[string][]engine.Finding)
	for _, f := range rep.Findings {
		byConfig[f.Resource.Name] = append(byConfig[f.Resource.Name], f)
	}

	if len(byConfig["wh-ha"]) != 0 {
		t.Errorf("wh-ha (2 ready endpoints) should have 0 findings, got %+v", byConfig["wh-ha"])
	}
	if len(byConfig["wh-single"]) != 1 || byConfig["wh-single"][0].Severity != engine.SeverityWarning {
		t.Errorf("wh-single (1 ready endpoint) should emit 1 Warning finding, got %+v", byConfig["wh-single"])
	}
	if len(byConfig["wh-single-ignore"]) != 0 {
		t.Errorf("wh-single-ignore (1 ready endpoint with failurePolicy=Ignore) should emit 0 findings, got %+v", byConfig["wh-single-ignore"])
	}
	if len(byConfig["wh-down"]) != 1 || byConfig["wh-down"][0].Severity != engine.SeverityCritical {
		t.Errorf("wh-down (0 ready endpoints) should emit 1 Critical finding, got %+v", byConfig["wh-down"])
	}
	if len(byConfig["wh-rbac403"]) != 0 {
		t.Errorf("wh-rbac403 (CanI denied on restricted-ns) must degrade silently with 0 findings, got %+v", byConfig["wh-rbac403"])
	}
	if len(byConfig["wh-listerr"]) != 0 {
		t.Errorf("wh-listerr (EndpointSlices list error) must degrade silently with 0 findings, got %+v", byConfig["wh-listerr"])
	}
	if len(byConfig["wh-url"]) != 0 {
		t.Errorf("wh-url (non-core CRD with clientConfig.url) should emit 0 findings, got %+v", byConfig["wh-url"])
	}

	var checkedRestrictedNS bool
	for _, c := range reader.canICalls {
		if c.gvr == engine.GVREndpointSlices && c.ns == "restricted-ns" && c.verb == "list" {
			checkedRestrictedNS = true
		}
	}
	if !checkedRestrictedNS {
		t.Errorf("expected per-svcNS CanI check for restricted-ns endpointslices list; calls=%+v", reader.canICalls)
	}
}

func TestUpgradeReadinessWebhookUniqueIDAcrossKindsAndServiceNamespaceLookup(t *testing.T) {
	t.Parallel()

	certSoon := makeExpiringCertPEM(t, time.Now().Add(10*24*time.Hour))
	certUrgent := makeExpiringCertPEM(t, time.Now().Add(2*24*time.Hour))
	certSoonB64 := base64.StdEncoding.EncodeToString([]byte(certSoon))
	certUrgentB64 := base64.StdEncoding.EncodeToString([]byte(certUrgent))

	makeMultiHookDoc := func(kind, resource string) engine.ResourceDoc {
		hooks := []any{}
		for i := 1; i <= 4; i++ {
			ca := ""
			switch i {
			case 1:
				ca = certSoonB64
			case 2:
				ca = certUrgentB64
			}
			cc := map[string]any{
				"service": map[string]any{"namespace": "webhook-sys", "name": "shared-svc"},
			}
			if ca != "" {
				cc["caBundle"] = ca
			}
			hooks = append(hooks, map[string]any{
				"name":          fmt.Sprintf("rule-%d.shared.io", i),
				"failurePolicy": "Fail",
				"rules":         []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
				"clientConfig":  cc,
			})
		}
		return engine.ResourceDoc{
			APIVersion: "admissionregistration.k8s.io/v1",
			Kind:       kind,
			Ref:        engine.ResourceRef{Group: "admissionregistration.k8s.io", Version: "v1", Resource: resource, Name: "shared-webhook"},
			Raw:        map[string]any{"webhooks": hooks},
		}
	}

	reader := &healthFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRValidatingWebhooks: {makeMultiHookDoc("ValidatingWebhookConfiguration", "validatingwebhookconfigurations")},
			engine.GVRMutatingWebhooks:   {makeMultiHookDoc("MutatingWebhookConfiguration", "mutatingwebhookconfigurations")},
			engine.GVREndpointSlices: {
				{
					Ref:    engine.ResourceRef{Group: "discovery.k8s.io", Version: "v1", Resource: "endpointslices", Namespace: "webhook-sys", Name: "shared-svc-1"},
					Labels: map[string]string{"kubernetes.io/service-name": "shared-svc"},
					Raw:    map[string]any{"endpoints": []any{}},
				},
			},
		},
	}

	rep, err := health.NewRunner(reader, "prod").RunUpgradeReadiness(context.Background(), "prod")
	if err != nil {
		t.Fatalf("RunUpgradeReadiness: %v", err)
	}

	// Each of the 2 configs emits 3 aggregated findings: Fail-Closed (1), CA Bundle Expiring (1), Zero Ready Endpoints (1) => 6 total.
	if len(rep.Findings) != 6 {
		t.Fatalf("expected 6 deduplicated findings (3 validating + 3 mutating), got %d: %+v", len(rep.Findings), rep.Findings)
	}

	seenIDs := make(map[string]bool, len(rep.Findings))
	var sawValidatingID, sawMutatingID bool
	for _, f := range rep.Findings {
		if seenIDs[f.ID] {
			t.Fatalf("duplicate Finding.ID across webhook kinds: %q", f.ID)
		}
		seenIDs[f.ID] = true
		if strings.Contains(f.ID, "validatingwebhookconfigurations") {
			sawValidatingID = true
		}
		if strings.Contains(f.ID, "mutatingwebhookconfigurations") {
			sawMutatingID = true
		}
		if f.Title == "Admission Webhook Fail-Closed" {
			if !strings.Contains(f.Message, "4") || !strings.Contains(f.Message, "+1 more") {
				t.Errorf("fail-closed aggregated message should report count 4 and max 3 names (+1 more), got %q", f.Message)
			}
		}
	}
	if !sawValidatingID || !sawMutatingID {
		t.Errorf("expected ref.Resource disambiguators in webhook Finding.IDs; IDs=%v", seenIDs)
	}

	rawJSON, _ := json.Marshal(rep)
	if strings.Contains(string(rawJSON), "BEGIN CERTIFICATE") || strings.Contains(string(rawJSON), certUrgentB64) {
		t.Fatalf("upgrade readiness report leaked raw caBundle PEM/base64 data")
	}
}

func TestUpgradeWebhookNamespaceSelectorExactKubeSystemExclusionSemantics(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		rules    []any
		nsSel    map[string]any
		wantWarn bool
	}{
		// Non-core CRDs -> benign
		{
			name:     "non-core kueue CRD",
			rules:    []any{map[string]any{"apiGroups": []any{"kueue.x-k8s.io"}, "resources": []any{"workloads"}}},
			wantWarn: false,
		},
		{
			name:     "non-core monitoring wildcard resource",
			rules:    []any{map[string]any{"apiGroups": []any{"monitoring.googleapis.com"}, "resources": []any{"*"}}},
			wantWarn: false,
		},
		// Mismatched (apiGroup, resource) tuples -> benign
		{
			name:     "mismatched apps+pods",
			rules:    []any{map[string]any{"apiGroups": []any{"apps"}, "resources": []any{"pods"}}},
			wantWarn: false,
		},
		{
			name:     "mismatched core+leases",
			rules:    []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"leases"}}},
			wantWarn: false,
		},
		// Valid core control-plane tuples (including /subresource and wildcards) -> warn
		{
			name:     "core pods/exec subresource",
			rules:    []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods/exec"}}},
			wantWarn: true,
		},
		{
			name:     "apps deployments/scale",
			rules:    []any{map[string]any{"apiGroups": []any{"apps"}, "resources": []any{"deployments/scale"}}},
			wantWarn: true,
		},
		{
			name:     "discovery endpointslices",
			rules:    []any{map[string]any{"apiGroups": []any{"discovery.k8s.io"}, "resources": []any{"endpointslices"}}},
			wantWarn: true,
		},
		{
			name:     "coordination leases",
			rules:    []any{map[string]any{"apiGroups": []any{"coordination.k8s.io"}, "resources": []any{"leases"}}},
			wantWarn: true,
		},
		{
			name:     "wildcard group + core pods",
			rules:    []any{map[string]any{"apiGroups": []any{"*"}, "resources": []any{"pods"}}},
			wantWarn: true,
		},
		// Exact LabelSelector kube-system exclusions -> benign (0 warn)
		{
			name:     "matchLabels metadata.name=prod excludes kube-system",
			rules:    []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel:    map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "prod"}},
			wantWarn: false,
		},
		{
			name:     "matchLabels name=prod excludes kube-system",
			rules:    []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel:    map[string]any{"matchLabels": map[string]any{"name": "prod"}},
			wantWarn: false,
		},
		{
			name:  "matchExpressions metadata.name NotIn kube-system excludes",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "kubernetes.io/metadata.name", "operator": "NotIn", "values": []any{"kube-system"}},
				},
			},
			wantWarn: false,
		},
		{
			name:  "matchExpressions name NotIn kube-system excludes",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "name", "operator": "NotIn", "values": []any{"kube-system"}},
				},
			},
			wantWarn: false,
		},
		{
			name:  "matchExpressions metadata.name In [prod] excludes kube-system",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "kubernetes.io/metadata.name", "operator": "In", "values": []any{"prod", "staging"}},
				},
			},
			wantWarn: false,
		},
		{
			name:  "matchExpressions metadata.name DoesNotExist excludes kube-system",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "kubernetes.io/metadata.name", "operator": "DoesNotExist"},
				},
			},
			wantWarn: false,
		},
		// Selectors that DO match kube-system -> MUST warn!
		{
			name:     "matchLabels metadata.name=kube-system TARGETS kube-system",
			rules:    []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel:    map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": "kube-system"}},
			wantWarn: true,
		},
		{
			name:  "matchExpressions metadata.name In [kube-system, prod] TARGETS kube-system",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "kubernetes.io/metadata.name", "operator": "In", "values": []any{"kube-system", "prod"}},
				},
			},
			wantWarn: true,
		},
		{
			name:  "matchExpressions metadata.name NotIn [default] still matches kube-system",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "kubernetes.io/metadata.name", "operator": "NotIn", "values": []any{"default"}},
				},
			},
			wantWarn: true,
		},
		{
			name:  "matchExpressions metadata.name Exists still matches kube-system",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "kubernetes.io/metadata.name", "operator": "Exists"},
				},
			},
			wantWarn: true,
		},
		{
			name:  "matchExpressions legacy name DoesNotExist still matches kube-system",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "name", "operator": "DoesNotExist"},
				},
			},
			wantWarn: true,
		},
		{
			name:  "matchExpressions unrelated key NotIn [kube-system] does NOT exclude kube-system",
			rules: []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}}},
			nsSel: map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "team", "operator": "NotIn", "values": []any{"kube-system"}},
				},
			},
			wantWarn: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wm := map[string]any{
				"name":          "hook.example.io",
				"failurePolicy": "Fail",
				"rules":         tc.rules,
			}
			if tc.nsSel != nil {
				wm["namespaceSelector"] = tc.nsSel
			}
			reader := &healthFakeReader{
				docs: map[engine.GVR][]engine.ResourceDoc{
					engine.GVRValidatingWebhooks: {
						{
							APIVersion: "admissionregistration.k8s.io/v1",
							Kind:       "ValidatingWebhookConfiguration",
							Ref:        engine.ResourceRef{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations", Name: "test-wh"},
							Raw:        map[string]any{"webhooks": []any{wm}},
						},
					},
				},
			}
			rep, err := health.NewRunner(reader, "prod").RunUpgradeReadiness(context.Background(), "prod")
			if err != nil {
				t.Fatalf("RunUpgradeReadiness: %v", err)
			}
			var gotWarn bool
			for _, f := range rep.Findings {
				if f.Title == "Admission Webhook Fail-Closed" {
					gotWarn = true
				}
			}
			if gotWarn != tc.wantWarn {
				t.Errorf("%s: gotWarn=%v, want %v (findings=%+v)", tc.name, gotWarn, tc.wantWarn, rep.Findings)
			}
		})
	}
}

func TestComputeScoreMixedAnalyzerCapsAndCombinedPostureCap(t *testing.T) {
	t.Parallel()

	// 1. 50 posture+upgrade warnings across 10 analyzers + 10 posture infos => combined -15 cap => score 85.
	var postureFlood []engine.Finding
	for i := 0; i < 10; i++ {
		cat := engine.FindingCategoryPosture
		if i%2 == 0 {
			cat = engine.FindingCategoryUpgrade
		}
		for j := 0; j < 5; j++ {
			postureFlood = append(postureFlood, engine.Finding{
				Analyzer: fmt.Sprintf("an-%d", i),
				Category: cat,
				Severity: engine.SeverityWarning,
			})
		}
		postureFlood = append(postureFlood, engine.Finding{
			Analyzer: fmt.Sprintf("an-%d", i),
			Category: cat,
			Severity: engine.SeverityInfo,
		})
	}
	if got := health.ComputeScore(postureFlood); got != 85 {
		t.Errorf("50 posture/upgrade warnings score = %d, want 85", got)
	}

	// 2. Mixed analyzer (networking_policy): 5 posture warnings (capped -6) + 2 runtime warnings (-10) => 84.
	var mixed []engine.Finding
	for i := 0; i < 5; i++ {
		mixed = append(mixed, engine.Finding{
			Analyzer: "networking_policy",
			Category: engine.FindingCategoryPosture,
			Severity: engine.SeverityWarning,
		})
	}
	for i := 0; i < 2; i++ {
		mixed = append(mixed, engine.Finding{
			Analyzer: "networking_policy",
			Category: engine.FindingCategoryRuntime,
			Severity: engine.SeverityWarning,
		})
	}
	if got := health.ComputeScore(mixed); got != 84 {
		t.Errorf("mixed analyzer score = %d, want 84", got)
	}

	// 3. Single runtime analyzer caps: 5 crit (-45) + 5 warn (-15) + 5 info (-3) => 37.
	var rtCap []engine.Finding
	for i := 0; i < 5; i++ {
		rtCap = append(rtCap,
			engine.Finding{Analyzer: "pod_crash_oom", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityCritical},
			engine.Finding{Analyzer: "pod_crash_oom", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityWarning},
			engine.Finding{Analyzer: "pod_crash_oom", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityInfo},
		)
	}
	if got := health.ComputeScore(rtCap); got != 37 {
		t.Errorf("single runtime analyzer capped score = %d, want 37", got)
	}

	// 4. Upgrade critical cap: 5 upgrade criticals from 1 analyzer => -20 cap => 80.
	var upCrit []engine.Finding
	for i := 0; i < 5; i++ {
		upCrit = append(upCrit, engine.Finding{
			Analyzer: "k8s_upgrade_readiness",
			Category: engine.FindingCategoryUpgrade,
			Severity: engine.SeverityCritical,
		})
	}
	if got := health.ComputeScore(upCrit); got != 80 {
		t.Errorf("upgrade critical capped score = %d, want 80", got)
	}

	// 5. RunRuntime skips k8s_upgrade_readiness, security_posture, dpv2_observability_readiness (18 analyzers).
	rtRep, err := health.NewRunner(&healthFakeReader{}, "prod").RunRuntime(context.Background(), "prod")
	if err != nil {
		t.Fatalf("RunRuntime: %v", err)
	}
	if len(rtRep.Analyzers) != 18 {
		t.Fatalf("RunRuntime executed %d analyzers, want 18", len(rtRep.Analyzers))
	}
	for _, a := range rtRep.Analyzers {
		if a.Name == "k8s_upgrade_readiness" || a.Name == "security_posture" || a.Name == "dpv2_observability_readiness" {
			t.Errorf("RunRuntime must skip %q, but it ran", a.Name)
		}
	}
}

func TestCorrelateControllerCollapsePreservesNodeAndMissingDependencyRoots(t *testing.T) {
	t.Parallel()

	depRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api"}
	rsRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "replicasets", Namespace: "prod", Name: "api-rs"}
	podRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-1"}
	stsRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "statefulsets", Namespace: "prod", Name: "db"}
	stsPodRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "db-0"}
	dsRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "daemonsets", Namespace: "prod", Name: "agent"}
	dsPodRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "agent-1"}
	webDepRef := engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "web"}
	missingPodRef := engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "web-1"}
	nodeRef := engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "gke-node-1"}
	whRef := engine.ResourceRef{Group: "admissionregistration.k8s.io", Version: "v1", Resource: "validatingwebhookconfigurations", Name: "expiring-wh"}

	reader := &healthFakeReader{
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVRNodes: {
				{APIVersion: "v1", Kind: "Node", Ref: nodeRef},
			},
			engine.GVRDeployments: {
				{APIVersion: "apps/v1", Kind: "Deployment", Ref: depRef},
				{APIVersion: "apps/v1", Kind: "Deployment", Ref: webDepRef},
			},
			engine.GVRReplicaSets: {
				{
					APIVersion: "apps/v1", Kind: "ReplicaSet", Ref: rsRef,
					OwnerRefs: []engine.OwnerRef{{Kind: "Deployment", Name: "api"}},
				},
			},
			engine.GVRStatefulSets: {
				{APIVersion: "apps/v1", Kind: "StatefulSet", Ref: stsRef},
			},
			engine.GVRDaemonSets: {
				{APIVersion: "apps/v1", Kind: "DaemonSet", Ref: dsRef},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod", Ref: podRef,
					OwnerRefs: []engine.OwnerRef{{Kind: "ReplicaSet", Name: "api-rs"}},
					Raw:       map[string]any{"spec": map[string]any{"nodeName": "gke-node-1"}},
				},
				{
					APIVersion: "v1", Kind: "Pod", Ref: stsPodRef,
					OwnerRefs: []engine.OwnerRef{{Kind: "StatefulSet", Name: "db"}},
				},
				{
					APIVersion: "v1", Kind: "Pod", Ref: dsPodRef,
					OwnerRefs: []engine.OwnerRef{{Kind: "DaemonSet", Name: "agent"}},
				},
				{
					APIVersion: "v1", Kind: "Pod", Ref: missingPodRef,
					OwnerRefs: []engine.OwnerRef{{Kind: "Deployment", Name: "web"}},
					Raw: map[string]any{
						"spec": map[string]any{
							"volumes": []any{
								map[string]any{"secret": map[string]any{"secretName": "missing-creds"}},
							},
						},
					},
				},
			},
		},
	}

	g, err := graph.NewBuilder(reader).Build(context.Background(), "prod")
	if err != nil {
		t.Fatalf("graph.Build: %v", err)
	}

	findings := []engine.Finding{
		// Deployment + ReplicaSet + Pod findings -> must collapse into 1 incident rooted at deployments/prod/api
		{ID: "f1", Analyzer: "workload_rollout", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityCritical, Resource: depRef, Title: "ProgressDeadlineExceeded"},
		{ID: "f2", Analyzer: "pod_crash_oom", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityCritical, Resource: podRef, Title: "CrashLoopBackOff"},
		{ID: "f3", Analyzer: "event_storm", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityWarning, Resource: podRef, Title: "Warning Event Storm"},
		{ID: "f4", Analyzer: "event_storm", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityWarning, Resource: rsRef, Title: "Warning Event Storm"},
		// StatefulSet + Pod -> 1 incident rooted at statefulsets/prod/db
		{ID: "f5", Analyzer: "workload_rollout", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityWarning, Resource: stsRef, Title: "StatefulSet Degraded"},
		{ID: "f6", Analyzer: "pod_crash_oom", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityCritical, Resource: stsPodRef, Title: "OOMKilled"},
		// DaemonSet Pod -> rooted at daemonsets/prod/agent
		{ID: "f7", Analyzer: "pod_crash_oom", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityCritical, Resource: dsPodRef, Title: "CrashLoopBackOff"},
		// Pod with Missing Secret -> must preserve root secrets/prod/missing-creds (NOT web Deployment!)
		{ID: "f8", Analyzer: "pod_crash_oom", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityCritical, Resource: missingPodRef, Title: "CreateContainerConfigError"},
		// Node finding -> must preserve root nodes/gke-node-1
		{ID: "f9", Analyzer: "anetd_datapath_health", Category: engine.FindingCategoryRuntime, Severity: engine.SeverityCritical, Resource: nodeRef, Title: "Dataplane V2 anetd Unhealthy"},
		// Upgrade Critical -> MUST be retained as active incident
		{ID: "f10", Analyzer: "k8s_upgrade_readiness", Category: engine.FindingCategoryUpgrade, Severity: engine.SeverityCritical, Resource: whRef, Title: "Webhook CA Bundle Expiring"},
		// Posture/Upgrade Warning & Info -> MUST be excluded from active incidents
		{ID: "f11", Analyzer: "k8s_upgrade_readiness", Category: engine.FindingCategoryUpgrade, Severity: engine.SeverityWarning, Resource: whRef, Title: "Admission Webhook Fail-Closed"},
		{ID: "f12", Analyzer: "security_posture", Category: engine.FindingCategoryPosture, Severity: engine.SeverityWarning, Resource: podRef, Title: "Pod HostNetwork Enabled"},
		{ID: "f13", Analyzer: "quota_limits", Category: engine.FindingCategoryPosture, Severity: engine.SeverityInfo, Resource: podRef, Title: "BestEffort QoS Pod"},
	}

	incidents := health.Correlate(findings, g)
	byRoot := make(map[string]engine.Incident, len(incidents))
	for _, inc := range incidents {
		byRoot[graph.NodeID(inc.RootCause)] = inc
	}

	if len(incidents) != 6 {
		t.Fatalf("expected 6 incidents (api, db, agent, missing-creds, gke-node-1, expiring-wh), got %d: %+v", len(incidents), incidents)
	}
	if inc, ok := byRoot["deployments/prod/api"]; !ok || len(inc.Findings) != 4 {
		t.Errorf("expected deployments/prod/api incident with 4 collapsed findings, got %+v", inc)
	}
	if inc, ok := byRoot["statefulsets/prod/db"]; !ok || len(inc.Findings) != 2 {
		t.Errorf("expected statefulsets/prod/db incident with 2 collapsed findings, got %+v", inc)
	}
	if inc, ok := byRoot["daemonsets/prod/agent"]; !ok || len(inc.Findings) != 1 {
		t.Errorf("expected daemonsets/prod/agent incident with 1 collapsed finding, got %+v", inc)
	}
	if inc, ok := byRoot["secrets/prod/missing-creds"]; !ok || len(inc.Findings) != 1 {
		t.Errorf("expected Missing-dependency root secrets/prod/missing-creds preserved, got %+v (all=%v)", inc, byRoot)
	}
	if inc, ok := byRoot["nodes/gke-node-1"]; !ok || len(inc.Findings) != 1 {
		t.Errorf("expected node root nodes/gke-node-1 preserved, got %+v", inc)
	}
	if inc, ok := byRoot[graph.NodeID(whRef)]; !ok || len(inc.Findings) != 1 || inc.Findings[0].Severity != engine.SeverityCritical {
		t.Errorf("expected upgrade SeverityCritical finding retained (and upgrade warning excluded), got %+v", inc)
	}
}

func TestAnalyzerObservedAtEventStormLatestAndDPv2NilFallback(t *testing.T) {
	t.Parallel()

	tOld := time.Date(2026, 12, 8, 9, 40, 0, 0, time.UTC)
	tMid := time.Date(2026, 12, 8, 9, 52, 0, 0, time.UTC)
	tLatest := time.Date(2026, 12, 8, 9, 58, 0, 0, time.UTC)
	tFallback := time.Date(2026, 12, 8, 9, 45, 0, 0, time.UTC)

	base := &healthFakeReader{
		caps: &engine.ServerCapabilities{
			ServerVersion:  "v1.34.0",
			Major:          1,
			Minor:          34,
			DataplaneV2:    true,
			NetworkLogging: true,
		},
		docs: map[engine.GVR][]engine.ResourceDoc{
			engine.GVREvents: {
				{
					APIVersion: "v1", Kind: "Event",
					Ref: engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-1"},
					Raw: map[string]any{
						"type":           "Warning",
						"reason":         "BackOff",
						"count":          int64(3),
						"firstTimestamp": tOld.Format(time.RFC3339),
						"involvedObject": map[string]any{"kind": "Pod", "name": "api-1", "namespace": "prod"},
					},
				},
				{
					APIVersion: "v1", Kind: "Event",
					Ref: engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-2"},
					Raw: map[string]any{
						"type":           "Warning",
						"reason":         "BackOff",
						"count":          int64(4),
						"series":         map[string]any{"lastObservedTime": tLatest.Format(time.RFC3339)},
						"involvedObject": map[string]any{"kind": "Pod", "name": "api-1", "namespace": "prod"},
					},
				},
				{
					APIVersion: "v1", Kind: "Event",
					Ref: engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-3"},
					Raw: map[string]any{
						"type":           "Warning",
						"reason":         "BackOff",
						"count":          int64(2),
						"lastTimestamp":  tMid.Format(time.RFC3339),
						"involvedObject": map[string]any{"kind": "Pod", "name": "api-1", "namespace": "prod"},
					},
				},
				{
					APIVersion: "v1", Kind: "Event",
					Ref:       engine.ResourceRef{Version: "v1", Resource: "events", Namespace: "prod", Name: "ev-fallback"},
					CreatedAt: tFallback,
					Raw: map[string]any{
						"type":           "Warning",
						"reason":         "FailedMount",
						"count":          int64(6),
						"involvedObject": map[string]any{"kind": "Pod", "name": "api-2", "namespace": "prod"},
					},
				},
			},
			engine.GVRPods: {
				{
					APIVersion: "v1", Kind: "Pod",
					Ref:       engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "priv-pod"},
					CreatedAt: tOld,
					Raw: map[string]any{
						"spec": map[string]any{
							"hostNetwork": true,
							"containers":  []any{map[string]any{"name": "app"}},
						},
					},
				},
			},
			engine.GVRPersistentVolumes: {
				{
					APIVersion: "v1", Kind: "PersistentVolume",
					Ref:       engine.ResourceRef{Version: "v1", Resource: "persistentvolumes", Name: "pv-released"},
					CreatedAt: tOld,
					Raw:       map[string]any{"status": map[string]any{"phase": "Released"}},
				},
			},
			engine.GVRNodes: {
				{
					APIVersion: "v1", Kind: "Node",
					Ref: engine.ResourceRef{Version: "v1", Resource: "nodes", Name: "node-cond"},
					Raw: map[string]any{
						"status": map[string]any{
							"conditions": []any{
								map[string]any{"type": "Ready", "status": "False", "lastTransitionTime": tMid.Format(time.RFC3339)},
							},
						},
					},
				},
			},
			engine.GVRDeployments: {
				{
					APIVersion: "apps/v1", Kind: "Deployment",
					Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "stuck-dep"},
					Raw: map[string]any{
						"status": map[string]any{
							"conditions": []any{
								map[string]any{"type": "Progressing", "status": "False", "reason": "ProgressDeadlineExceeded", "lastUpdateTime": tLatest.Format(time.RFC3339)},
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
						"spec": map[string]any{"cluster": map[string]any{"deny": map[string]any{"log": false}}},
					},
				},
			},
		},
	}

	reader := &dpv2FakeReader{
		healthFakeReader: base,
		sig: &engine.NetworkSignals{
			Available:    true,
			Source:       "anetd-metrics",
			DropRatePerS: 15.0,
		},
	}

	rep, err := health.NewRunner(reader, "dpv2").RunAnalyzers(
		context.Background(),
		"prod",
		"event_storm",
		"dpv2_drop_anomaly",
		"dpv2_observability_readiness",
		"security_posture",
		"scheduling_storage",
		"node_conditions",
		"workload_rollout",
	)
	if err != nil {
		t.Fatalf("RunAnalyzers: %v", err)
	}

	var sawLatest, sawFallback, sawDropNil, sawPostureStatic, sawOrphanPVPosture, sawNodeObs, sawDepObs bool
	for _, f := range rep.Findings {
		switch f.Analyzer {
		case "event_storm":
			if f.Resource.Name == "api-1" {
				if f.ObservedAt == nil || !f.ObservedAt.Equal(tLatest) {
					t.Errorf("event_storm api-1 ObservedAt = %v, want latest %v", f.ObservedAt, tLatest)
				}
				sawLatest = true
			}
			if f.Resource.Name == "api-2" {
				if f.ObservedAt == nil || !f.ObservedAt.Equal(tFallback) {
					t.Errorf("event_storm api-2 ObservedAt = %v, want CreatedAt fallback %v", f.ObservedAt, tFallback)
				}
				sawFallback = true
			}
		case "dpv2_drop_anomaly":
			if f.ObservedAt != nil {
				t.Errorf("dpv2_drop_anomaly ObservedAt = %v, want nil", f.ObservedAt)
			}
			sawDropNil = true
		case "dpv2_observability_readiness", "security_posture":
			if f.Category != engine.FindingCategoryPosture {
				t.Errorf("%s Category = %q, want %q", f.Analyzer, f.Category, engine.FindingCategoryPosture)
			}
			if f.ObservedAt != nil {
				t.Errorf("%s ObservedAt = %v, want nil (static posture)", f.Analyzer, f.ObservedAt)
			}
			sawPostureStatic = true
		case "scheduling_storage":
			if f.Title == "Orphaned Released PV" {
				if f.Category != engine.FindingCategoryPosture || f.ObservedAt != nil {
					t.Errorf("Orphaned Released PV should be posture with nil ObservedAt, got cat=%q obs=%v", f.Category, f.ObservedAt)
				}
				sawOrphanPVPosture = true
			}
		case "node_conditions":
			if f.ObservedAt == nil || !f.ObservedAt.Equal(tMid) {
				t.Errorf("node_conditions ObservedAt = %v, want %v", f.ObservedAt, tMid)
			}
			sawNodeObs = true
		case "workload_rollout":
			if f.ObservedAt == nil || !f.ObservedAt.Equal(tLatest) {
				t.Errorf("workload_rollout ObservedAt = %v, want %v", f.ObservedAt, tLatest)
			}
			sawDepObs = true
		}
	}
	if !sawLatest || !sawFallback || !sawDropNil || !sawPostureStatic || !sawOrphanPVPosture || !sawNodeObs || !sawDepObs {
		t.Fatalf("missing expected findings: latest=%v fallback=%v dropNil=%v postureStatic=%v orphanPV=%v nodeObs=%v depObs=%v; all=%+v",
			sawLatest, sawFallback, sawDropNil, sawPostureStatic, sawOrphanPVPosture, sawNodeObs, sawDepObs, rep.Findings)
	}

	// Verify FormatHealthView renders "static" for posture findings and "-" for dpv2_drop_anomaly.
	rep.GeneratedAt = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	view := engine.FormatHealthView(rep, "Health", engine.TierLocalFast, "tier0", nil)
	var sawRendered2m, sawRenderedDash, sawRenderedStatic bool
	for _, row := range view.Rows {
		if len(row.Cells) < 3 {
			continue
		}
		age, analyzer := row.Cells[1], row.Cells[2]
		if analyzer == "event_storm" && age == "2m" {
			sawRendered2m = true
		}
		if analyzer == "dpv2_drop_anomaly" && age == "-" {
			sawRenderedDash = true
		}
		if (analyzer == "security_posture" || analyzer == "dpv2_observability_readiness") && age == "static" {
			sawRenderedStatic = true
		}
	}
	if !sawRendered2m || !sawRenderedDash || !sawRenderedStatic {
		t.Errorf("FormatHealthView AGE rendering mismatch: 2m=%v dash=%v static=%v; rows=%+v",
			sawRendered2m, sawRenderedDash, sawRenderedStatic, view.Rows)
	}
}
