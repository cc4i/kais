package policy_test

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

func TestIsSecretGVRMatchesAllCanonicalCoreFormsAndIgnoresCRDs(t *testing.T) {
	t.Parallel()

	yes := []engine.GVR{
		engine.GVRSecrets,
		{Group: "", Version: "v1", Resource: "secret"},
		{Group: "core", Version: "v1", Resource: "SECRETS"},
		{Group: "CORE", Version: "", Resource: "secrets/status"},
		{Group: "", Version: "", Resource: "secret"},
	}
	for _, gvr := range yes {
		if !policy.IsSecretGVR(gvr) {
			t.Errorf("IsSecretGVR(%+v) = false, want true", gvr)
		}
	}

	no := []engine.GVR{
		engine.GVRDeployments,
		engine.GVRConfigMaps,
		{Group: "external-secrets.io", Version: "v1beta1", Resource: "externalsecrets"},
		{Group: "custom.io", Version: "v1", Resource: "secrets"},
	}
	for _, gvr := range no {
		if policy.IsSecretGVR(gvr) {
			t.Errorf("IsSecretGVR(%+v) = true, want false", gvr)
		}
	}
}

func TestSanitizeManifestAndDiffPreserveStandardK8sSchemaKeys(t *testing.T) {
	t.Parallel()

	scrubber, err := redact.NewScrubber(redact.Options{
		CustomPatterns: []string{`ACME_TOK_[A-Z0-9]{6}`},
	})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}

	raw := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":                       "checkout-api",
			"namespace":                  "prod",
			"resourceVersion":            "123",
			"uid":                        "abc-uid",
			"generation":                 int64(7),
			"creationTimestamp":          "2026-12-01T00:00:00Z",
			"managedFields":              []any{map[string]any{"manager": "kubectl"}},
			"selfLink":                   "/apis/apps/v1/namespaces/prod/deployments/checkout-api",
			"deletionTimestamp":          "2026-12-03T00:00:00Z",
			"deletionGracePeriodSeconds": int64(30),
			"annotations": map[string]any{
				"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"raw"}`,
				"team":      "checkout",
				"api_token": "raw-ann-secret",
			},
		},
		"spec": map[string]any{
			"replicas": int64(2),
			"selector": map[string]any{
				"matchExpressions": []any{
					map[string]any{"key": "app.kubernetes.io/name", "operator": "In", "values": []any{"checkout"}},
				},
			},
			"template": map[string]any{
				"metadata": map[string]any{
					"annotations": map[string]any{
						"kubectl.kubernetes.io/last-applied-configuration": `{"x":1}`,
					},
				},
				"spec": map[string]any{
					"automountServiceAccountToken": false,
					"tolerations": []any{
						map[string]any{"key": "node-role.kubernetes.io/spot", "operator": "Exists"},
					},
					"topologySpreadConstraints": []any{
						map[string]any{"topologyKey": "topology.kubernetes.io/zone", "maxSkew": int64(1)},
					},
					"volumes": []any{
						map[string]any{
							"name": "tls",
							"secret": map[string]any{ //nolint:gosec // synthetic K8s Secret fixture for redaction test
								"secretName": "app-tls-cert",
								"items":      []any{map[string]any{"key": "tls.crt", "path": "tls.crt"}},
							},
						},
					},
					"initContainers": []any{
						map[string]any{
							"name":  "init",
							"image": "gcr.io/app@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
							"args":  []any{"--token", "split-secret-val", "--tls-key=inline-tls-val", "--custom=ACME_TOK_998877"},
						},
					},
					"containers": []any{
						map[string]any{
							"name":  "app",
							"image": "gcr.io/app@sha512:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
							"env": []any{
								map[string]any{"name": "LOG_LEVEL", "value": "info"},
								map[string]any{"name": "DB_PASSWORD", "value": "hunter2-live"},
								map[string]any{"name": "REF", "valueFrom": map[string]any{"secretKeyRef": map[string]any{"name": "db-sec", "key": "password"}}},
								map[string]any{"name": "CM_REF", "valueFrom": map[string]any{"configMapKeyRef": map[string]any{"name": "app-cm", "key": "config.yaml"}}},
							},
						},
					},
					"ephemeralContainers": []any{
						map[string]any{
							"name":    "debug",
							"command": []string{"sh", "-c", "curl -H 'Authorization: Bearer my-super-secret-token' http://localhost"},
						},
					},
				},
			},
		},
		"status": map[string]any{"readyReplicas": int64(2)},
	}

	gotYAML, err := policy.SanitizeManifestForAudit(engine.GVRDeployments, raw, scrubber)
	if err != nil {
		t.Fatalf("SanitizeManifestForAudit: %v", err)
	}

	// Server fields and last-applied-configuration stripped; template annotations removed because stripping emptied it.
	for _, stripped := range []string{"resourceVersion", "abc-uid", "generation:", "creationTimestamp", "managedFields", "selfLink", "deletionTimestamp", "deletionGracePeriodSeconds", "last-applied-configuration", "readyReplicas"} {
		if strings.Contains(gotYAML, stripped) {
			t.Errorf("sanitized YAML retained stripped field %q:\n%s", stripped, gotYAML)
		}
	}
	// Real secrets redacted.
	for _, leaked := range []string{"raw-ann-secret", "split-secret-val", "inline-tls-val", "ACME_TOK_998877", "hunter2-live", "my-super-secret-token"} {
		if strings.Contains(gotYAML, leaked) {
			t.Errorf("sanitized YAML leaked secret %q:\n%s", leaked, gotYAML)
		}
	}
	// Non-secret K8s schema keys and digests preserved.
	for _, kept := range []string{
		"automountServiceAccountToken: false",
		"secretName: app-tls-cert",
		"key: tls.crt",
		"key: password",
		"key: config.yaml",
		"key: node-role.kubernetes.io/spot",
		"topologyKey: topology.kubernetes.io/zone",
		"key: app.kubernetes.io/name",
		"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"sha512:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		"team: checkout",
	} {
		if !strings.Contains(gotYAML, kept) {
			t.Errorf("sanitized YAML lost non-secret K8s schema field %q:\n%s", kept, gotYAML)
		}
	}
	// 2-space indentation verified.
	if !strings.Contains(gotYAML, "\n  replicas: 2\n") {
		t.Errorf("expected 2-space YAML indent:\n%s", gotYAML)
	}

	// BuildUnifiedDiff preserves non-secret K8s keys while scrubbing leaked secrets.
	diff := policy.BuildUnifiedDiff(
		"automountServiceAccountToken: false\nsecretName: app-tls\ntoken: raw-token-1\n",
		"automountServiceAccountToken: true\nsecretName: app-tls\ntoken: raw-token-2\n",
		scrubber,
	)
	if !strings.Contains(diff, "automountServiceAccountToken: true") || !strings.Contains(diff, "automountServiceAccountToken: false") {
		t.Errorf("BuildUnifiedDiff corrupted automountServiceAccountToken:\n%s", diff)
	}
	if strings.Contains(diff, "raw-token-1") || strings.Contains(diff, "raw-token-2") {
		t.Errorf("BuildUnifiedDiff leaked secret:\n%s", diff)
	}
}

func TestSanitizeConfigMapBinaryDataMultiDocAndRedactedDetection(t *testing.T) {
	t.Parallel()

	scrubber := redact.DefaultScrubber()

	// ConfigMap binaryData containing base64-encoded secret must be redacted.
	secretB64 := base64.StdEncoding.EncodeToString([]byte("ghp_1234567890abcdefghij1234567890ab"))
	safeB64 := base64.StdEncoding.EncodeToString([]byte("hello-world-config"))
	cm := map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "app-cfg", "namespace": "prod"},
		"data": map[string]any{
			"LOG_LEVEL":   "info",
			"DB_PASSWORD": "plain-db-pass",
		},
		"binaryData": map[string]any{
			"leak.bin": secretB64,
			"safe.bin": safeB64,
		},
	}
	gotCM, err := policy.SanitizeManifestForAudit(engine.GVRConfigMaps, cm, scrubber)
	if err != nil {
		t.Fatalf("SanitizeManifestForAudit ConfigMap: %v", err)
	}
	if strings.Contains(gotCM, "plain-db-pass") || strings.Contains(gotCM, secretB64) {
		t.Fatalf("ConfigMap sanitization leaked secret:\n%s", gotCM)
	}
	if !strings.Contains(gotCM, safeB64) || !strings.Contains(gotCM, "LOG_LEVEL: info") {
		t.Errorf("ConfigMap sanitization dropped safe entries:\n%s", gotCM)
	}

	// Single-doc leading "---" accepted; multi-doc rejected.
	singleYAML, err := policy.SanitizeYAMLForAudit(engine.GVRDeployments, "---\nspec:\n  replicas: 2\n", scrubber)
	if err != nil || !strings.Contains(singleYAML, "replicas: 2") {
		t.Fatalf("single-doc leading --- failed: yaml=%q err=%v", singleYAML, err)
	}
	if _, err := policy.SanitizeYAMLForAudit(engine.GVRDeployments, "spec:\n  replicas: 1\n---\nspec:\n  replicas: 2\n", scrubber); err == nil {
		t.Errorf("expected multi-document YAML to be rejected")
	}

	// Empty YAML returns ("", nil).
	if s, err := policy.SanitizeYAMLForAudit(engine.GVRDeployments, "   ", scrubber); err != nil || s != "" {
		t.Errorf("empty YAML = (%q, %v), want (\"\", nil)", s, err)
	}

	// PatchHasStructuralSecret allows RFC 7396 null tombstones on sensitive keys and distinguishes already-redacted values.
	if has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, []byte(`{"data":{"DB_PASSWORD":null}}`), scrubber); err != nil || has {
		t.Errorf("null tombstone on sensitive key = (%v, %v), want (false, nil)", has, err)
	}
	if has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, []byte(`{"data":{"DB_PASSWORD":"<REDACTED>"}}`), scrubber); err != nil || has {
		t.Errorf("already-redacted value = (%v, %v), want (false, nil)", has, err)
	}
	if has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, []byte(`{"data":{"DB_PASSWORD":"live-secret"}}`), scrubber); err != nil || !has {
		t.Errorf("plaintext secret patch = (%v, %v), want (true, nil)", has, err)
	}
	if has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, []byte(`{"binaryData":{"k":"`+secretB64+`"}}`), scrubber); err != nil || !has {
		t.Errorf("base64 secret binaryData patch = (%v, %v), want (true, nil)", has, err)
	}

	// JSONContainsRedacted catches both raw <REDACTED and HTML-escaped \u003cREDACTED.
	if !policy.JSONContainsRedacted([]byte(`{"data":{"a":"prefix <REDACTED> suffix"}}`)) {
		t.Errorf("JSONContainsRedacted missed raw <REDACTED>")
	}
	if !policy.JSONContainsRedacted([]byte(`{"data":{"a":"\u003cREDACTED\u003e"}}`)) {
		t.Errorf("JSONContainsRedacted missed HTML-escaped \\u003cREDACTED\\u003e")
	}
	if policy.JSONContainsRedacted([]byte(`{"spec":{"replicas":3}}`)) {
		t.Errorf("JSONContainsRedacted false positive on clean patch")
	}

	// ScrubPatchForAudit preserves JSON without HTML escaping and normalizes malformed/non-object JSON to "{}".
	scrubbedPatch := policy.ScrubPatchForAudit(engine.GVRConfigMaps, []byte(`{"data":{"DB_PASSWORD":"secret123","REMOVED":null}}`), scrubber)
	if strings.Contains(scrubbedPatch, `\u003cREDACTED`) || !strings.Contains(scrubbedPatch, `"<REDACTED>"`) || !strings.Contains(scrubbedPatch, `"REMOVED":null`) {
		t.Errorf("ScrubPatchForAudit unexpected output: %s", scrubbedPatch)
	}
	for _, bad := range []string{"not-json", `["array"]`, `123`, ""} {
		if got := policy.ScrubPatchForAudit(engine.GVRDeployments, []byte(bad), scrubber); got != "{}" {
			t.Errorf("ScrubPatchForAudit(%q) = %q, want {}", bad, got)
		}
	}
}

func TestComputeRFC7396RollbackPatchNumericEquivalenceAndEmptyRV(t *testing.T) {
	t.Parallel()

	// Live unstructured has int64; YAML before has int -> equal manifests must return "{}".
	liveEqual := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": "api", "namespace": "prod"},
		"spec": map[string]any{
			"replicas": int64(2),
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{"name": "app", "ports": []any{map[string]any{"containerPort": int64(8080)}}}},
				},
			},
		},
	}
	beforeEqual := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata":   map[string]any{"name": "api", "namespace": "prod"},
		"spec": map[string]any{
			"replicas": int(2),
			"template": map[string]any{
				"spec": map[string]any{
					"containers": []any{map[string]any{"name": "app", "ports": []any{map[string]any{"containerPort": float64(8080)}}}},
				},
			},
		},
	}
	eqPatch, err := policy.ComputeRFC7396RollbackPatch(liveEqual, beforeEqual)
	if err != nil {
		t.Fatalf("ComputeRFC7396RollbackPatch equal: %v", err)
	}
	if string(eqPatch) != "{}" {
		t.Fatalf("equal live/before across int64/int/float64 = %s, want {}", string(eqPatch))
	}

	// Added keys must produce RFC 7396 null tombstones; changed fields must revert.
	liveChanged := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":        "api",
			"annotations": map[string]any{"existing": "v1", "added-by-patch": "oops"},
		},
		"spec": map[string]any{"replicas": int64(5)},
	}
	beforeChanged := map[string]any{
		"apiVersion": "apps/v1",
		"kind":       "Deployment",
		"metadata": map[string]any{
			"name":        "api",
			"annotations": map[string]any{"existing": "v1"},
		},
		"spec": map[string]any{"replicas": int(2)},
	}
	rbPatch, err := policy.ComputeRFC7396RollbackPatch(liveChanged, beforeChanged)
	if err != nil {
		t.Fatalf("ComputeRFC7396RollbackPatch diff: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(rbPatch, &decoded); err != nil {
		t.Fatalf("unmarshal rollback patch: %v", err)
	}
	meta, _ := decoded["metadata"].(map[string]any)
	anns, _ := meta["annotations"].(map[string]any)
	val, exists := anns["added-by-patch"]
	if !exists || val != nil {
		t.Fatalf("expected RFC 7396 null tombstone for added-by-patch, got %s", string(rbPatch))
	}
	if _, hasExisting := anns["existing"]; hasExisting {
		t.Errorf("unchanged key 'existing' should be omitted from diff: %s", string(rbPatch))
	}

	// InjectResourceVersion injects non-empty RV and strips RV cleanly when expectedRV is empty.
	withRV, err := policy.InjectResourceVersion(rbPatch, "99")
	if err != nil || !strings.Contains(string(withRV), `"resourceVersion":"99"`) {
		t.Fatalf("InjectResourceVersion(99) = (%s, %v)", string(withRV), err)
	}
	noRV, err := policy.InjectResourceVersion([]byte(`{"metadata":{"resourceVersion":"old"},"spec":{"replicas":2}}`), "")
	if err != nil || strings.Contains(string(noRV), "resourceVersion") || strings.Contains(string(noRV), `"metadata"`) {
		t.Fatalf("InjectResourceVersion(\"\") should strip stale RV and emptied metadata, got (%s, %v)", string(noRV), err)
	}
	if _, err := policy.InjectResourceVersion([]byte(`{"metadata":"not-an-object"}`), "10"); err == nil {
		t.Fatalf("expected InjectResourceVersion error when metadata is not a JSON object")
	}
}

func TestStructuralSecretDetectionContainersCronJobsAndBinaryData(t *testing.T) {
	t.Parallel()
	scrubber := redact.DefaultScrubber()

	// Container args/command flags (--token=val, --password val, inline KV) in PatchHasStructuralSecret & YAMLHasStructuralSecret.
	secretPatches := []struct {
		name  string
		gvr   engine.GVR
		patch string
	}{
		{"arg equals flag", engine.GVRDeployments, `{"spec":{"template":{"spec":{"containers":[{"name":"app","args":["--token=supersecret123"]}]}}}}`},
		{"arg next token", engine.GVRDeployments, `{"spec":{"template":{"spec":{"containers":[{"name":"app","command":["/bin/app","--password","hunter2"]}]}}}}`},
		{"arg inline kv", engine.GVRDeployments, `{"spec":{"template":{"spec":{"containers":[{"name":"app","args":["db_password=mysecretval"]}]}}}}`},
		{"pod direct env", engine.GVRPods, `{"spec":{"containers":[{"name":"app","env":[{"name":"API_TOKEN","value":"raw-tok-1"}]}]}}`},
		{"cronjob template annotation", engine.GVR{Group: "batch", Version: "v1", Resource: "cronjobs"}, `{"spec":{"jobTemplate":{"spec":{"template":{"metadata":{"annotations":{"auth-token":"raw-cron-tok"}}}}}}}`},
		{"cronjob template container arg", engine.GVR{Group: "batch", Version: "v1", Resource: "cronjobs"}, `{"spec":{"jobTemplate":{"spec":{"template":{"spec":{"containers":[{"name":"job","args":["--secret-key=cron-sec-99"]}]}}}}}}`},
		{"configmap binaryData base64 secret", engine.GVRConfigMaps, `{"binaryData":{"cfg.env":"REJfUEFTU1dPUkQ9c3VwZXJzZWNyZXQ="}}`},
		{"configmap data sensitive key", engine.GVRConfigMaps, `{"data":{"tls.key":"raw-key-material"}}`},
		{"secret stringData", engine.GVR{Version: "v1", Resource: "secrets"}, `{"kind":"Secret","stringData":{"k":"v"}}`},
	}
	for _, tc := range secretPatches {
		has, err := policy.PatchHasStructuralSecret(tc.gvr, []byte(tc.patch), scrubber)
		if err != nil || !has {
			t.Errorf("%s: PatchHasStructuralSecret = (%v, %v), want (true, nil)", tc.name, has, err)
		}
	}

	// Already-redacted args and null tombstones must NOT trigger PatchHasStructuralSecret.
	cleanPatches := []string{
		`{"spec":{"template":{"spec":{"containers":[{"name":"app","args":["--token=<REDACTED>","--password","<REDACTED>","--port=8080"]}]}}}}`,
		`{"data":{"DB_PASSWORD":null,"MODE":"strict"}}`,
		`{"binaryData":{"plain.txt":"aGVsbG8gd29ybGQ="}}`,
	}
	for _, p := range cleanPatches {
		has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, []byte(p), scrubber)
		if err != nil || has {
			t.Errorf("clean patch %s: PatchHasStructuralSecret = (%v, %v), want (false, nil)", p, has, err)
		}
	}

	// SanitizeManifestForAudit on CronJob strips jobTemplate last-applied-configuration and scrubs nested container args + annotations.
	cronRaw := map[string]any{
		"apiVersion": "batch/v1",
		"kind":       "CronJob",
		"metadata":   map[string]any{"name": "nightly", "namespace": "prod"},
		"spec": map[string]any{
			"jobTemplate": map[string]any{
				"spec": map[string]any{
					"template": map[string]any{
						"metadata": map[string]any{
							"annotations": map[string]any{ //nolint:gosec // synthetic CronJob annotation fixture for redaction test
								"kubectl.kubernetes.io/last-applied-configuration": `{"secret":"drop"}`,
								"auth-token": "cron-raw-token",
							},
						},
						"spec": map[string]any{
							"containers": []any{map[string]any{
								"name": "worker",
								"args": []string{"--password", "cron-pw-123", "--mode=fast"},
							}},
						},
					},
				},
			},
		},
	}
	sanitizedCron, err := policy.SanitizeManifestForAudit(engine.GVR{Group: "batch", Version: "v1", Resource: "cronjobs"}, cronRaw, nil)
	if err != nil {
		t.Fatalf("SanitizeManifestForAudit(CronJob): %v", err)
	}
	for _, forbidden := range []string{"last-applied-configuration", "cron-raw-token", "cron-pw-123"} {
		if strings.Contains(sanitizedCron, forbidden) {
			t.Errorf("sanitized CronJob leaked %q:\n%s", forbidden, sanitizedCron)
		}
	}
	if !strings.Contains(sanitizedCron, "--mode=fast") {
		t.Errorf("sanitized CronJob dropped non-secret arg:\n%s", sanitizedCron)
	}

	// SanitizeYAMLForAudit empty input returns ("", nil); YAMLHasStructuralSecret catches Secret kind & CronJob secrets.
	if empty, err := policy.SanitizeYAMLForAudit(engine.GVRDeployments, "   \n", nil); err != nil || empty != "" {
		t.Fatalf("SanitizeYAMLForAudit empty = (%q, %v), want (\"\", nil)", empty, err)
	}
	if has, err := policy.YAMLHasStructuralSecret(engine.GVRDeployments, "   ", nil); err != nil || has {
		t.Fatalf("YAMLHasStructuralSecret empty = (%v, %v), want (false, nil)", has, err)
	}
	if has, err := policy.YAMLHasStructuralSecret(engine.GVR{Group: "batch", Version: "v1", Resource: "cronjobs"}, "apiVersion: batch/v1\nkind: CronJob\nspec:\n  jobTemplate:\n    spec:\n      template:\n        spec:\n          containers:\n            - name: c\n              args:\n                - --token=leak123\n", scrubber); err != nil || !has {
		t.Fatalf("YAMLHasStructuralSecret(CronJob) = (%v, %v), want (true, nil)", has, err)
	}

	// JSONContainsRedacted covers nested arrays, keys, empty bytes, and malformed JSON fallback.
	if policy.JSONContainsRedacted(nil) {
		t.Errorf("JSONContainsRedacted(nil) = true, want false")
	}
	if !policy.JSONContainsRedacted([]byte(`{"items":["ok","<REDACTED>"]}`)) {
		t.Errorf("JSONContainsRedacted missed redacted element in array")
	}
	if !policy.JSONContainsRedacted([]byte(`{"<REDACTED>":"x"}`)) {
		t.Errorf("JSONContainsRedacted missed redacted key")
	}
	if !policy.JSONContainsRedacted([]byte(`{malformed \u003cREDACTED\u003e`)) {
		t.Errorf("JSONContainsRedacted missed malformed JSON fallback")
	}
}

func TestSanitizeBlocksRedactedPrefixBypassCRDSecretsLargeBinaryDataAndPreservesEmptyStrings(t *testing.T) {
	t.Parallel()
	scrubber := redact.DefaultScrubber()

	// 1. Blocker #1 regression: "<REDACTED>" prefix followed by live secrets MUST NOT bypass scrubbing or detection.
	cmSmuggled := map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name": "app-cfg",
			"annotations": map[string]any{
				"note": "<REDACTED>\npassword=live-ann-secret\ntoken=ghp_1234567890abcdefghij1234567890ab",
			},
		},
		"data": map[string]any{
			"app.conf": "<REDACTED>\npassword=live-cm-secret\ntoken=ghp_1234567890abcdefghij1234567890ab",
		},
	}
	cleanCM, err := policy.SanitizeManifestForAudit(engine.GVRConfigMaps, cmSmuggled, scrubber)
	if err != nil {
		t.Fatalf("SanitizeManifestForAudit(smuggled): %v", err)
	}
	for _, leak := range []string{"live-ann-secret", "live-cm-secret", "ghp_1234567890"} {
		if strings.Contains(cleanCM, leak) {
			t.Fatalf("<REDACTED> prefix bypassed sanitization and leaked %q:\n%s", leak, cleanCM)
		}
	}
	smuggledPatch := `{"data":{"app.conf":"<REDACTED>\npassword=live-cm-secret"}}`
	if has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, []byte(smuggledPatch), scrubber); err != nil || !has {
		t.Fatalf("PatchHasStructuralSecret missed <REDACTED> prefix bypass: (%v, %v)", has, err)
	}
	if has, err := policy.YAMLHasStructuralSecret(engine.GVRConfigMaps, "apiVersion: v1\nkind: ConfigMap\ndata:\n  app.conf: \"<REDACTED>\\npassword=live-cm-secret\"\n", scrubber); err != nil || !has {
		t.Fatalf("YAMLHasStructuralSecret missed <REDACTED> prefix bypass: (%v, %v)", has, err)
	}

	// 2. Important #3 regression: CRD arbitrary fields (inline KV + credential keys + labels) are caught and scrubbed.
	crdGVR := engine.GVR{Group: "acme.io", Version: "v1", Resource: "databases"}
	crdPatch := `{"metadata":{"labels":{"db_pwd":"raw-lbl-pw"}},"spec":{"config":"db_password=hunter2","connectionString":"Server=db;Pwd=ConnSecret","accessKey":"raw-ak","tlsKey":"raw-tls","session_id":"raw-sess"}}`
	if has, err := policy.PatchHasStructuralSecret(crdGVR, []byte(crdPatch), scrubber); err != nil || !has {
		t.Fatalf("PatchHasStructuralSecret missed CRD secrets: (%v, %v)", has, err)
	}
	scrubbedCRD := policy.ScrubPatchForAudit(crdGVR, []byte(crdPatch), scrubber)
	for _, leak := range []string{"raw-lbl-pw", "hunter2", "ConnSecret", "raw-ak", "raw-tls", "raw-sess"} {
		if strings.Contains(scrubbedCRD, leak) {
			t.Fatalf("ScrubPatchForAudit(CRD) leaked %q: %s", leak, scrubbedCRD)
		}
	}

	// 3. Important #4 regression: Empty strings on sensitive keys stay "" (never "<REDACTED>") so clean resources stay rollbackable.
	cleanEmpty := map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name":        "empty-opt",
			"annotations": map[string]any{"auth-path": ""},
		},
		"data":       map[string]any{"OPTIONAL_API_KEY": "", "MODE": "prod"},
		"binaryData": map[string]any{"OPTIONAL_TLS_KEY": ""},
	}
	cleanEmptyYAML, err := policy.SanitizeManifestForAudit(engine.GVRConfigMaps, cleanEmpty, scrubber)
	if err != nil {
		t.Fatalf("SanitizeManifestForAudit(empty): %v", err)
	}
	if strings.Contains(cleanEmptyYAML, "<REDACTED") {
		t.Fatalf("empty string on sensitive key was turned into <REDACTED>:\n%s", cleanEmptyYAML)
	}

	// 4. Important #6 regression: ConfigMap.binaryData > 64 KiB secret is caught, and > 1 MiB oversized entry fails closed.
	large80K := strings.Repeat("a", 80*1024) + "\npassword=secret-past-64k\n"
	large80KB64 := base64.StdEncoding.EncodeToString([]byte(large80K))
	cm80K := map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata":   map[string]any{"name": "large-bin"},
		"binaryData": map[string]any{"payload.bin": large80KB64},
	}
	clean80K, err := policy.SanitizeManifestForAudit(engine.GVRConfigMaps, cm80K, scrubber)
	if err != nil || !strings.Contains(clean80K, "<REDACTED>") {
		t.Fatalf("expected 80 KiB binaryData secret to be redacted, got err=%v len=%d", err, len(clean80K))
	}
	if has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, []byte(`{"binaryData":{"payload.bin":"`+large80KB64+`"}}`), scrubber); err != nil || !has {
		t.Fatalf("PatchHasStructuralSecret missed 80 KiB binaryData secret: (%v, %v)", has, err)
	}
	oversizedB64 := base64.StdEncoding.EncodeToString(make([]byte, (1<<20)+1024))
	if has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, []byte(`{"binaryData":{"huge.bin":"`+oversizedB64+`"}}`), scrubber); err != nil || !has {
		t.Fatalf("oversized >1 MiB binaryData must fail closed as potential secret: (%v, %v)", has, err)
	}
}

func TestBuildUnifiedDiffOrderedSwapAndJSONPatchHandling(t *testing.T) {
	t.Parallel()

	scrubber := redact.DefaultScrubber()
	before := "ports:\n  - containerPort: 8080\n    name: http-rpc\n  - containerPort: 8090\n    name: http-metrics\n"
	after := "ports:\n  - containerPort: 8080\n    name: http-metrics\n  - containerPort: 8090\n    name: http-rpc\n"

	diff := policy.BuildUnifiedDiff(before, after, scrubber)
	if strings.TrimSpace(diff) == "" {
		t.Fatal("BuildUnifiedDiff returned empty diff on swapped port names")
	}
	if !strings.Contains(diff, "-     name: http-rpc") || !strings.Contains(diff, "+     name: http-rpc") {
		t.Fatalf("expected ordered swap hunk in diff, got:\n%s", diff)
	}

	// RFC 6902 JSON Patch RV pinning prepends atomic test op.
	rawJP := []byte(`[{"op":"add","path":"/spec/template/spec/volumes/-","value":{"name":"audit-cache","emptyDir":{}}}]`)
	pinned, err := policy.InjectResourceVersion(rawJP, "12345")
	if err != nil {
		t.Fatalf("InjectResourceVersion(json patch): %v", err)
	}
	if !strings.HasPrefix(string(pinned), `[{"op":"test","path":"/metadata/resourceVersion","value":"12345"},`) {
		t.Fatalf("unexpected RV-pinned JSON patch: %s", string(pinned))
	}

	// JSON Patch structural secret check and audit scrubbing.
	secretJP := []byte(`[{"op":"replace","path":"/data/password","value":"supersecret123"}]`)
	if has, err := policy.PatchHasStructuralSecret(engine.GVRConfigMaps, secretJP, scrubber); err != nil || !has {
		t.Fatalf("expected PatchHasStructuralSecret=true for sensitive JSON Patch path, got (%v, %v)", has, err)
	}
	cleanJP := []byte(`[{"op":"add","path":"/spec/template/spec/volumes/-","value":{"name":"cache","emptyDir":{}}}]`)
	if has, err := policy.PatchHasStructuralSecret(engine.GVRDeployments, cleanJP, scrubber); err != nil || has {
		t.Fatalf("expected clean JSON Patch to pass secret check, got (%v, %v)", has, err)
	}
	scrubbedJP := policy.ScrubPatchForAudit(engine.GVRConfigMaps, []byte(`[{"op":"replace","path":"/data/note","value":"token=ghp_1234567890abcdefghij1234567890ab"}]`), scrubber)
	if strings.Contains(scrubbedJP, "ghp_1234567890") {
		t.Fatalf("ScrubPatchForAudit leaked secret in JSON patch: %s", scrubbedJP)
	}
}
