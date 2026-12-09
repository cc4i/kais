package engine_test

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func encodeHelmSecret(t *testing.T, payload any, doubleBase64, gzipped bool) engine.ResourceDoc {
	t.Helper()
	rawJSON, err := json.Marshal(payload)
	if err != nil {
		t.Fatalf("marshal helm payload: %v", err)
	}
	data := rawJSON
	if gzipped {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		if _, err := gz.Write(rawJSON); err != nil {
			t.Fatalf("gzip write: %v", err)
		}
		if err := gz.Close(); err != nil {
			t.Fatalf("gzip close: %v", err)
		}
		data = buf.Bytes()
	}
	encoded := base64.StdEncoding.EncodeToString(data)
	if doubleBase64 {
		encoded = base64.StdEncoding.EncodeToString([]byte(encoded))
	}
	return engine.ResourceDoc{
		Ref:  engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "sh.helm.release.v1.payments.v3"},
		Kind: "Secret",
		Raw: map[string]any{
			"type": "helm.sh/release.v1",
			"data": map[string]any{
				"release": encoded,
			},
		},
	}
}

func TestDecodeHelmReleaseMetadataDoubleAndSingleBase64ZeroConfigLeakage(t *testing.T) {
	t.Parallel()

	canary := "HELM_SECRET_VALUE_CANARY_88421"
	payload := map[string]any{
		"name":      "payments",
		"namespace": "prod",
		"version":   3,
		"config": map[string]any{
			"dbPassword": canary,
			"apiKey":     canary,
		},
		"info": map[string]any{
			"status":         "deployed",
			"first_deployed": "2026-12-01T10:00:00Z",
			"last_deployed":  "2026-12-09T01:00:00Z",
			"description":    "Upgrade complete",
		},
		"chart": map[string]any{
			"metadata": map[string]any{
				"name":       "payments-chart",
				"version":    "1.4.2",
				"appVersion": "2.9.0",
			},
		},
		"manifest": strings.Join([]string{
			"---",
			"apiVersion: apps/v1",
			"kind: Deployment",
			"metadata:",
			"  name: payments-api",
			"  namespace: prod",
			"spec:",
			"  template:",
			"    metadata:",
			"      name: ignored-nested-pod",
			"---",
			"apiVersion: v1",
			"kind: Service",
			"metadata:",
			"  name: payments-svc",
			"---",
			"apiVersion: v1",
			"kind: Secret",
			"metadata:",
			"  name: payments-env",
			"data:",
			"  token: " + canary,
		}, "\n"),
	}

	for _, tc := range []struct {
		name   string
		double bool
		gzip   bool
	}{
		{"double-base64-gzip", true, true},
		{"single-base64-gzip", false, true},
		{"single-base64-plain", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			doc := encodeHelmSecret(t, payload, tc.double, tc.gzip)
			meta, ok := engine.DecodeHelmReleaseMetadata(doc)
			if !ok || meta == nil {
				t.Fatalf("DecodeHelmReleaseMetadata failed for %s", tc.name)
			}
			if meta.Name != "payments" || meta.Version != 3 || meta.Namespace != "prod" {
				t.Fatalf("unexpected identity: %+v", meta)
			}
			if meta.Info.Status != "deployed" || meta.Chart.Metadata.Name != "payments-chart" || meta.Chart.Metadata.Version != "1.4.2" || meta.Chart.Metadata.AppVersion != "2.9.0" {
				t.Fatalf("unexpected metadata: %+v", meta)
			}
			if len(meta.ManifestResources) != 3 {
				t.Fatalf("expected 3 manifest resources, got %+v", meta.ManifestResources)
			}
			if meta.ManifestResources[0].Name != "payments-api" || meta.ManifestResources[0].Resource != "deployments" {
				t.Fatalf("unexpected first manifest resource: %+v", meta.ManifestResources[0])
			}
			if meta.ManifestResources[1].Namespace != "prod" || meta.ManifestResources[1].Name != "payments-svc" {
				t.Fatalf("expected service to inherit release namespace: %+v", meta.ManifestResources[1])
			}

			// Verify zero config/values or Secret data canary ever serialized in HelmReleaseMeta or formatted views.
			rawMeta, _ := json.Marshal(meta)
			if strings.Contains(string(rawMeta), canary) {
				t.Fatalf("canary secret leaked into HelmReleaseMeta JSON!")
			}
			listView := engine.FormatHelmView([]*engine.HelmReleaseMeta{meta}, "prod", 0, engine.TierLocalFast, "local")
			if err := listView.Validate(); err != nil {
				t.Fatalf("FormatHelmView invalid: %v", err)
			}
			if listView.SubMode != engine.ViewSubModeHelmList {
				t.Fatalf("FormatHelmView SubMode = %q, want %q", listView.SubMode, engine.ViewSubModeHelmList)
			}
			rawListView, _ := json.Marshal(listView)
			if strings.Contains(string(rawListView), canary) {
				t.Fatalf("canary secret leaked into FormatHelmView!")
			}

			histView := engine.FormatHelmHistoryView("payments", "prod", []*engine.HelmReleaseMeta{meta}, engine.TierLocalFast, "local")
			if err := histView.Validate(); err != nil {
				t.Fatalf("FormatHelmHistoryView invalid: %v", err)
			}
			if histView.SubMode != engine.ViewSubModeHelmHistory {
				t.Fatalf("FormatHelmHistoryView SubMode = %q, want %q", histView.SubMode, engine.ViewSubModeHelmHistory)
			}
			rawHistView, _ := json.Marshal(histView)
			if strings.Contains(string(rawHistView), canary) {
				t.Fatalf("canary secret leaked into FormatHelmHistoryView!")
			}
		})
	}
}

func TestDecodeHelmReleaseMetadataRejectsNonHelmAndCorruptSecrets(t *testing.T) {
	t.Parallel()

	if meta, ok := engine.DecodeHelmReleaseMetadata(engine.ResourceDoc{
		Raw: map[string]any{"type": "Opaque", "data": map[string]any{"release": "abc"}},
	}); ok || meta != nil {
		t.Fatalf("expected non-Helm Secret to be rejected")
	}

	if meta, ok := engine.DecodeHelmReleaseMetadata(engine.ResourceDoc{
		Raw: map[string]any{"type": "helm.sh/release.v1", "data": map[string]any{"release": "not-valid-base64!!!"}},
	}); ok || meta != nil {
		t.Fatalf("expected corrupt Helm Secret to return (nil, false)")
	}
}
