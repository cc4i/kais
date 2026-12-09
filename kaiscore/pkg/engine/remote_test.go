package engine_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestLocalSecretDecodeZeroWipesMutableBytes(t *testing.T) {
	t.Parallel()

	buf := []byte("KAIS_CANARY_SECRET_991827")
	dec := &engine.LocalSecretDecode{
		Ref:  engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "prod", Name: "app-creds"},
		Type: "Opaque",
		Entries: []engine.LocalSecretEntry{
			{Key: "api_token", Value: buf, ByteLength: len(buf)},
			{Key: "keystore.jks", Binary: true, ByteLength: 1024, SHA256Hex: "deadbeef"},
		},
	}

	dec.Zero()

	if !bytes.Equal(buf, make([]byte, len(buf))) {
		t.Fatalf("LocalSecretDecode.Zero() failed to wipe backing []byte buffer in place: %q", string(buf))
	}
	if len(dec.Entries) != 0 {
		t.Fatalf("expected Entries to be cleared after Zero(), got %d", len(dec.Entries))
	}
	// Nil receiver must not panic.
	var nilDec *engine.LocalSecretDecode
	nilDec.Zero()
}

func TestS3ViewSubModesAndFormatters(t *testing.T) {
	t.Parallel()

	for _, sm := range []engine.ViewSubMode{
		engine.ViewSubModeContainerList,
		engine.ViewSubModeHelmList,
		engine.ViewSubModeHelmHistory,
		engine.ViewSubModePortForwardList,
	} {
		if !sm.Valid() {
			t.Errorf("expected S3 ViewSubMode %q to be Valid()", sm)
		}
		if sm.IsLiveDash() {
			t.Errorf("S3 ViewSubMode %q must not report IsLiveDash()", sm)
		}
	}

	pfView := engine.FormatPortForwardsView([]engine.PortForwardInfo{
		{
			ID:          "pf-1",
			Context:     "staging",
			Namespace:   "prod",
			Target:      "svc/metrics-svc",
			ResolvedPod: "metrics-0",
			LocalAddr:   "127.0.0.1:18080",
			RemotePort:  8080,
			Status:      "Active",
			Reconnects:  2,
			StartedAt:   time.Now().Add(-5 * time.Minute),
		},
	}, "staging", engine.TierLocalFast, "local")
	if err := pfView.Validate(); err != nil {
		t.Fatalf("FormatPortForwardsView invalid: %v", err)
	}
	if pfView.SubMode != engine.ViewSubModePortForwardList || len(pfView.Rows) != 1 {
		t.Fatalf("unexpected FormatPortForwardsView: subMode=%q rows=%d", pfView.SubMode, len(pfView.Rows))
	}

	cView := engine.FormatContainersView(
		engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: "prod", Name: "api-0"},
		[]engine.ContainerRowInfo{
			{Name: "init-db", Type: "init", Image: "busybox:1.36", State: "Terminated (Completed)", Ready: true},
			{Name: "app", Type: "container", Image: "gcr.io/app:v1", State: "Running", Ready: true, Restarts: 1},
			{Name: "debugger-abc", Type: "ephemeral", Image: "busybox:1.36", State: "Running", Ready: true},
		},
		engine.TierLocalFast,
		"local",
	)
	if err := cView.Validate(); err != nil {
		t.Fatalf("FormatContainersView invalid: %v", err)
	}
	if cView.SubMode != engine.ViewSubModeContainerList || len(cView.Rows) != 3 {
		t.Fatalf("unexpected FormatContainersView: subMode=%q rows=%d", cView.SubMode, len(cView.Rows))
	}
}
