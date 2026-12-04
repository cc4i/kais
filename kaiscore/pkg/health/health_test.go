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
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/health"
)

type healthFakeReader struct {
	docs        map[engine.GVR][]engine.ResourceDoc
	deniedGVRs  map[engine.GVR]bool
	missingGVRs map[engine.GVR]bool
}

func (f *healthFakeReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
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
func (f *healthFakeReader) CanI(_ context.Context, _ string, gvr engine.GVR, _, _ string) (bool, error) {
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

	// All 13 analyzers must be accounted for
	if len(report.Analyzers) != 13 {
		t.Fatalf("expected 13 analyzer summaries, got %d: %+v", len(report.Analyzers), report.Analyzers)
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
