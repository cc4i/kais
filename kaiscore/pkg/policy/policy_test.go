package policy_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type stubReader struct {
	canIAllowed bool
	dryRunCalls int
	applyCalls  int
	lastPatch   []byte
	preYAML     string
	postYAML    string
	unifiedDiff string
	pdbWarnings []string
	liveDoc     *engine.ResourceDoc
	applyErr    error
}

func (s *stubReader) Capabilities(context.Context) (*engine.ServerCapabilities, error) {
	return &engine.ServerCapabilities{ServerSideDryRun: true}, nil
}
func (s *stubReader) ResolveGVR(context.Context, string) (engine.GVR, error) {
	return engine.GVRDeployments, nil
}
func (s *stubReader) PreferredGVR(context.Context, ...engine.GVR) (engine.GVR, bool, error) {
	return engine.GVRDeployments, true, nil
}
func (s *stubReader) Get(_ context.Context, _ engine.GVR, ns, name string) (*engine.ResourceDoc, error) {
	if s.liveDoc != nil {
		cp := *s.liveDoc
		return &cp, nil
	}
	return &engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    "42",
		Ref:        engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: ns, Name: name},
	}, nil
}
func (s *stubReader) List(context.Context, engine.GVR, engine.ListOptions) ([]engine.ResourceDoc, error) {
	return nil, nil
}
func (s *stubReader) Describe(context.Context, engine.GVR, string, string) (string, error) {
	return "", nil
}
func (s *stubReader) PodLogs(context.Context, string, string, string, engine.LogOptions) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader("")), nil
}
func (s *stubReader) Metrics(context.Context, string) (*engine.MetricsSnapshot, error) {
	return &engine.MetricsSnapshot{Available: false}, nil
}
func (s *stubReader) CanI(context.Context, string, engine.GVR, string, string) (bool, error) {
	return s.canIAllowed, nil
}
func (s *stubReader) DryRunPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, pt engine.PatchType) (*engine.PatchPreview, error) {
	s.dryRunCalls++
	s.lastPatch = append([]byte(nil), patch...)
	postYAML := s.postYAML
	if postYAML == "" && s.unifiedDiff == "" {
		postYAML = "spec:\n  replicas: 4\n"
	}
	diff := s.unifiedDiff
	if diff == "" {
		diff = "- replicas: 2\n+ replicas: 4\n"
	}
	return &engine.PatchPreview{
		Target:          engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
		PatchType:       pt,
		PreApplyYAML:    s.preYAML,
		PostApplyYAML:   postYAML,
		UnifiedDiff:     diff,
		AppliedPatch:    string(patch),
		PDBWarnings:     s.pdbWarnings,
		ResourceVersion: "42",
		DryRunPassed:    true,
	}, nil
}
func (s *stubReader) ApplyPatch(_ context.Context, gvr engine.GVR, ns, name string, patch []byte, _ engine.PatchType) (*engine.ResourceDoc, error) {
	s.applyCalls++
	s.lastPatch = append([]byte(nil), patch...)
	if s.applyErr != nil {
		return nil, s.applyErr
	}
	return &engine.ResourceDoc{
		APIVersion: "apps/v1",
		Kind:       "Deployment",
		Version:    "43",
		Ref:        engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: name},
	}, nil
}
func (s *stubReader) Close() {}

func TestPolicyGateObserveBlocksAndReadOnlyOverridesPropose(t *testing.T) {
	t.Parallel()

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(auditPath)
	cfg := config.PolicyConfig{
		DefaultMode: engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{
			"staging-gke": engine.PolicyPropose,
		},
	}

	gate := policy.NewGate(cfg, false, store)
	reader := &stubReader{canIAllowed: true, preYAML: "spec:\n  replicas: 2\n"}

	// prod-gke defaults to observe -> hard-blocked BEFORE any API call
	_, _, err := gate.ProposePatch(context.Background(), reader, "prod-gke", engine.GVRDeployments, "prod", "checkout-api", []byte(`{"spec":{"replicas":4}}`), engine.PatchMerge, "gemini-4-neon")
	var denied *policy.DeniedError
	if !errors.As(err, &denied) {
		t.Fatalf("expected *policy.DeniedError on observe context, got %v", err)
	}
	if reader.dryRunCalls != 0 || reader.applyCalls != 0 {
		t.Fatalf("expected zero K8s write/dry-run calls when denied, got dryRun=%d apply=%d", reader.dryRunCalls, reader.applyCalls)
	}

	// --readonly forces observe even on staging-gke (propose)
	roGate := policy.NewGate(cfg, true, store)
	if got := roGate.EffectiveMode("staging-gke"); got != engine.PolicyObserve {
		t.Fatalf("EffectiveMode under --readonly = %q, want %q", got, engine.PolicyObserve)
	}
	if err := roGate.CheckMutation("staging-gke", "patch"); !errors.As(err, &denied) {
		t.Fatalf("expected DeniedError under --readonly, got %v", err)
	}
}

func TestPolicyGateProposeApplyAuditAndUndoRollback(t *testing.T) {
	t.Parallel()

	auditPath := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(auditPath)
	cfg := config.PolicyConfig{
		DefaultMode: engine.PolicyObserve,
		ContextOverrides: map[string]engine.PolicyMode{
			"staging-gke": engine.PolicyPropose,
		},
	}
	gate := policy.NewGate(cfg, false, store)
	reader := &stubReader{
		canIAllowed: true,
		preYAML:     "spec:\n  replicas: 2\n",
	}

	patch := []byte(`{"spec":{"replicas":4}}`)
	preview, proposedRec, err := gate.ProposePatch(context.Background(), reader, "staging-gke", engine.GVRDeployments, "staging", "checkout-api", patch, engine.PatchMerge, "gemini-4-neon")
	if err != nil {
		t.Fatalf("ProposePatch failed: %v", err)
	}
	if !preview.DryRunPassed || reader.dryRunCalls != 1 || reader.applyCalls != 0 {
		t.Fatalf("unexpected dry-run preview state: dryRun=%d apply=%d passed=%v", reader.dryRunCalls, reader.applyCalls, preview.DryRunPassed)
	}
	if proposedRec.Decision != "proposed" || proposedRec.ID == "" {
		t.Fatalf("unexpected proposed audit record: %+v", proposedRec)
	}

	// Apply approved patch -> writes audit.jsonl with preApplyYAML & resourceVersion
	doc, appliedRec, err := gate.ApplyApprovedPatch(context.Background(), reader, "staging-gke", engine.GVRDeployments, "staging", "checkout-api", patch, engine.PatchMerge, preview, "gemini-4-neon")
	if err != nil {
		t.Fatalf("ApplyApprovedPatch failed: %v", err)
	}
	if doc.Version != "43" || reader.applyCalls != 1 {
		t.Fatalf("unexpected apply result: doc=%+v applyCalls=%d", doc, reader.applyCalls)
	}
	if appliedRec.PreApplyYAML != "spec:\n  replicas: 2\n" || appliedRec.ResourceVersion != "42" || !appliedRec.Approved {
		t.Fatalf("applied audit record missing rollback metadata: %+v", appliedRec)
	}

	// Verify audit.jsonl persisted and reloadable from disk
	records, err := store.List()
	if err != nil {
		t.Fatalf("store.List: %v", err)
	}
	if len(records) != 2 {
		t.Fatalf("expected 2 audit records on disk, got %d", len(records))
	}

	// Undo dry-run preview first
	undoPreview, _, err := gate.Undo(context.Background(), reader, appliedRec.ID, true)
	if err != nil {
		t.Fatalf("Undo dryRun failed: %v", err)
	}
	if !undoPreview.DryRunPassed || reader.applyCalls != 1 {
		t.Fatalf("Undo dryRun should not apply: applyCalls=%d", reader.applyCalls)
	}

	// Undo live rollback
	_, undoRec, err := gate.Undo(context.Background(), reader, appliedRec.ID, false)
	if err != nil {
		t.Fatalf("Undo apply failed: %v", err)
	}
	if reader.applyCalls != 2 || undoRec.Decision != "rollback" {
		t.Fatalf("unexpected rollback result: applyCalls=%d rec=%+v", reader.applyCalls, undoRec)
	}
	if !strings.Contains(string(reader.lastPatch), `"replicas":2`) {
		t.Errorf("expected rollback patch to restore replicas:2, got %s", string(reader.lastPatch))
	}
}

func TestPolicyEdgeCasesRBACDenialAndAuditLookup(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	defPath := policy.DefaultAuditPath()
	if !strings.HasSuffix(defPath, filepath.Join("kais", "audit.jsonl")) {
		t.Errorf("DefaultAuditPath = %q, expected kais/audit.jsonl suffix", defPath)
	}

	store := policy.NewAuditStore(defPath)
	if store.Path() != defPath {
		t.Errorf("store.Path() = %q, want %q", store.Path(), defPath)
	}
	// Missing file returns empty list without error
	if recs, err := store.List(); err != nil || len(recs) != 0 {
		t.Fatalf("empty store.List() = (%d, %v), want (0, nil)", len(recs), err)
	}
	if _, err := store.FindByID("missing-id"); err == nil {
		t.Errorf("expected error for missing audit ID")
	}

	cfg := config.PolicyConfig{DefaultMode: engine.PolicyPropose}
	gate := policy.NewGate(cfg, false, store)
	if gate.Store() != store {
		t.Errorf("gate.Store() mismatch")
	}

	// RBAC denied CanI blocks ProposePatch
	deniedReader := &stubReader{canIAllowed: false}
	var deniedErr *policy.DeniedError
	if _, _, err := gate.ProposePatch(context.Background(), deniedReader, "dev", engine.GVRDeployments, "dev", "app", []byte(`{}`), engine.PatchMerge, "m"); !errors.As(err, &deniedErr) {
		t.Fatalf("expected DeniedError when CanI=false, got %v", err)
	}
	if deniedErr.Error() == "" {
		t.Errorf("DeniedError.Error() should be non-empty")
	}

	// Nil reader errors cleanly
	if _, _, err := gate.ProposePatch(context.Background(), nil, "dev", engine.GVRDeployments, "dev", "app", []byte(`{}`), engine.PatchMerge, "m"); err == nil {
		t.Errorf("expected error for nil reader on ProposePatch")
	}
	if _, _, err := gate.ApplyApprovedPatch(context.Background(), nil, "dev", engine.GVRDeployments, "dev", "app", []byte(`{}`), engine.PatchMerge, nil, "m"); err == nil {
		t.Errorf("expected error for nil reader on ApplyApprovedPatch")
	}

	// Undo on record with empty PreApplyYAML fails cleanly
	_ = store.Append(policy.AuditRecord{ID: "aud-no-pre", Context: "dev", Decision: "applied"})
	if _, _, err := gate.Undo(context.Background(), deniedReader, "aud-no-pre", true); err == nil {
		t.Errorf("expected Undo error when PreApplyYAML is empty")
	}
	if _, _, err := policy.NewGate(cfg, false, nil).Undo(context.Background(), deniedReader, "aud-no-pre", true); err == nil {
		t.Errorf("expected Undo error when audit store is nil")
	}
	// Undo live apply blocked when readOnly=true or reader is nil
	_ = store.Append(policy.AuditRecord{ID: "aud-with-pre", Context: "dev", PreApplyYAML: "spec:\n  replicas: 1\n", Decision: "applied"})
	if _, _, err := policy.NewGate(cfg, true, store).Undo(context.Background(), deniedReader, "aud-with-pre", false); !errors.As(err, &deniedErr) {
		t.Errorf("expected DeniedError for live Undo under --readonly, got %v", err)
	}
	if _, _, err := gate.Undo(context.Background(), nil, "aud-with-pre", false); err == nil {
		t.Errorf("expected error for Undo with nil reader")
	}
	// Invalid PolicyMode defaults safely to observe
	if got := policy.NewGate(config.PolicyConfig{DefaultMode: "bad"}, false, store).EffectiveMode("any"); got != engine.PolicyObserve {
		t.Errorf("invalid DefaultMode = %q, want observe", got)
	}
}

func TestAuditStoreAppendDisablesHTMLEscapingForRedactedMarkers(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(path)
	if err := store.Append(policy.AuditRecord{
		ID:           "aud-redacted-1",
		Context:      "dev",
		Action:       "patch",
		AppliedPatch: `{"data":{"DB_PASSWORD":"<REDACTED>"}}`,
		PreApplyYAML: "data:\n  DB_PASSWORD: \"<REDACTED>\"\n",
		Decision:     "applied",
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	raw, err := os.ReadFile(path) //nolint:gosec // test reads temp audit.jsonl path
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if strings.Contains(string(raw), `\u003cREDACTED`) || strings.Contains(string(raw), `\u003e`) {
		t.Fatalf("audit.jsonl HTML-escaped <REDACTED>:\n%s", string(raw))
	}
	if !strings.Contains(string(raw), "<REDACTED>") {
		t.Fatalf("audit.jsonl missing literal <REDACTED>:\n%s", string(raw))
	}
	if _, err := store.FindByID(""); err == nil {
		t.Errorf("FindByID(\"\") must fail closed")
	}
}

func TestAuditWarningsAndPolicyErrorsNeverLeakRawSecrets(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(path)
	_ = store.Append(policy.AuditRecord{ID: "aud-ok", Context: "dev", Decision: "applied", PreApplyYAML: "spec:\n  replicas: 2\n"})
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600) //nolint:gosec // test appends corrupt line to temp audit file
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	_, _ = f.WriteString("{corrupt ghp_1234567890abcdefghij1234567890ab\n")
	_ = f.Close()

	if _, err := store.List(); err == nil {
		t.Fatalf("List() must fail closed on corrupt line")
	} else if strings.Contains(err.Error(), "ghp_1234567890") {
		t.Fatalf("List() error leaked raw corrupt line secret: %v", err)
	}

	recs, warnings, err := store.ListWithWarnings()
	if err != nil {
		t.Fatalf("ListWithWarnings: %v", err)
	}
	if len(recs) != 1 || recs[0].ID != "aud-ok" || len(warnings) != 1 {
		t.Fatalf("unexpected ListWithWarnings: recs=%d warnings=%v", len(recs), warnings)
	}
	if strings.Contains(warnings[0], "ghp_1234567890") {
		t.Fatalf("ListWithWarnings leaked raw secret in warning: %q", warnings[0])
	}

	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store).WithScrubber(nil)
	reader := &stubReader{
		canIAllowed: true,
		applyErr:    errors.Join(engine.ErrConflict, errors.New("conflict with ghp_1234567890abcdefghij1234567890ab")),
	}
	_, _, err = gate.ApplyApprovedPatch(context.Background(), reader, "dev", engine.GVRDeployments, "dev", "api", []byte(`{"spec":{"replicas":3}}`), engine.PatchMerge, nil, "m")
	if !errors.Is(err, engine.ErrConflict) {
		t.Fatalf("ApplyApprovedPatch lost engine.ErrConflict sentinel: %v", err)
	}
	if strings.Contains(err.Error(), "ghp_1234567890") {
		t.Fatalf("ApplyApprovedPatch error leaked secret: %v", err)
	}
}

func TestPolicyGateProposeAndApplyRejectSecretGVRAndInvalidOrRedactedPatches(t *testing.T) {
	t.Parallel()

	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	scrubber, err := redact.NewScrubber(redact.Options{CustomPatterns: []string{`CORP_KEY_[0-9]{6}`}})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store).WithScrubber(scrubber)
	reader := &stubReader{canIAllowed: true, preYAML: "spec:\n  replicas: 2\n"}

	var denied *policy.DeniedError
	if _, _, err := gate.ProposePatch(context.Background(), reader, "dev", engine.GVRSecrets, "dev", "db-creds", []byte(`{"data":{"a":"b"}}`), engine.PatchMerge, "m"); !errors.As(err, &denied) {
		t.Fatalf("ProposePatch on v1/secrets = %v, want *policy.DeniedError", err)
	}
	if _, _, err := gate.ApplyApprovedPatch(context.Background(), reader, "dev", engine.GVR{Group: "core", Version: "v1", Resource: "secret"}, "dev", "db-creds", []byte(`{"data":{"a":"b"}}`), engine.PatchMerge, nil, "m"); !errors.As(err, &denied) {
		t.Fatalf("ApplyApprovedPatch on core/v1/secret = %v, want *policy.DeniedError", err)
	}

	badPatches := []string{
		`not-json`,
		`[{"op":"replace","path":"/spec/replicas","value":3}]`,
		`{"metadata":null,"spec":{"replicas":3}}`,
		`{"metadata":"bad","spec":{"replicas":3}}`,
		`{"data":{"DB_PASSWORD":"raw-password"}}`,
		`{"data":{"note":"CORP_KEY_123456"}}`,
		`{"data":{"k":"<REDACTED>"}}`,
		`{"data":{"k":"\u003cREDACTED\u003e"}}`,
	}
	for _, bp := range badPatches {
		if _, _, err := gate.ProposePatch(context.Background(), reader, "dev", engine.GVRConfigMaps, "dev", "cfg", []byte(bp), engine.PatchMerge, "m"); err == nil {
			t.Errorf("ProposePatch should reject bad patch %s", bp)
		}
		if _, _, err := gate.ApplyApprovedPatch(context.Background(), reader, "dev", engine.GVRConfigMaps, "dev", "cfg", []byte(bp), engine.PatchMerge, nil, "m"); err == nil {
			t.Errorf("ApplyApprovedPatch should reject bad patch %s", bp)
		}
	}
	if reader.dryRunCalls != 0 || reader.applyCalls != 0 {
		t.Fatalf("rejected patches must trigger zero cluster calls, got dryRun=%d apply=%d", reader.dryRunCalls, reader.applyCalls)
	}
	if recs, _ := store.List(); len(recs) != 0 {
		t.Fatalf("rejected patches must write zero audit records, got %d", len(recs))
	}
}

func TestApplyApprovedPatchSanitizesPreApplyBeforeClusterWrite(t *testing.T) {
	t.Parallel()

	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store)
	reader := &stubReader{canIAllowed: true}

	badPreview := &engine.PatchPreview{
		PreApplyYAML: "spec:\n  replicas: 1\n---\nspec:\n  replicas: 2\n",
		DryRunPassed: true,
	}
	if _, _, err := gate.ApplyApprovedPatch(context.Background(), reader, "dev", engine.GVRDeployments, "dev", "api", []byte(`{"spec":{"replicas":3}}`), engine.PatchMerge, badPreview, "m"); err == nil {
		t.Fatalf("expected error for multi-doc PreApplyYAML in preview")
	}
	if reader.applyCalls != 0 {
		t.Fatalf("malformed PreApplyYAML must fail BEFORE ApplyPatch, got applyCalls=%d", reader.applyCalls)
	}
}

func TestPolicyGateScrubPreviewPreservesFallbackDiffWhenPreOrPostEmpty(t *testing.T) {
	t.Parallel()

	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store)
	reader := &stubReader{
		canIAllowed: true,
		preYAML:     "",
		postYAML:    "",
		unifiedDiff: "- token: secret-before-1\n+ token: secret-after-2\n+ replicas: 4\n",
	}

	preview, _, err := gate.ProposePatch(context.Background(), reader, "dev", engine.GVRDeployments, "dev", "api", []byte(`{"spec":{"replicas":4}}`), engine.PatchMerge, "m")
	if err != nil {
		t.Fatalf("ProposePatch: %v", err)
	}
	if strings.Contains(preview.UnifiedDiff, "secret-before-1") || strings.Contains(preview.UnifiedDiff, "secret-after-2") {
		t.Fatalf("fallback UnifiedDiff leaked secret:\n%s", preview.UnifiedDiff)
	}
	if !strings.Contains(preview.UnifiedDiff, "+ replicas: 4") {
		t.Fatalf("fallback UnifiedDiff was overwritten instead of preserved:\n%s", preview.UnifiedDiff)
	}

	// Important #5 regression: YAML-parse fallback & PDBWarnings scrub inline KV secrets (not just explicit tokens).
	badYAMLReader := &stubReader{
		canIAllowed: true,
		preYAML:     ":::malformed\ndb_password: hunter2-pre\n",
		postYAML:    ":::malformed\ndb_password: hunter2-post\n",
		pdbWarnings: []string{"pdb blocked while password=pdb-secret-val"},
	}
	badPrev, _, err := gate.ProposePatch(context.Background(), badYAMLReader, "dev", engine.GVRDeployments, "dev", "api", []byte(`{"spec":{"replicas":4}}`), engine.PatchMerge, "m")
	if err != nil {
		t.Fatalf("ProposePatch(malformed preview): %v", err)
	}
	if strings.Contains(badPrev.PreApplyYAML, "hunter2-pre") || strings.Contains(badPrev.PostApplyYAML, "hunter2-post") {
		t.Fatalf("malformed YAML fallback leaked inline KV secret: pre=%q post=%q", badPrev.PreApplyYAML, badPrev.PostApplyYAML)
	}
	if len(badPrev.PDBWarnings) == 0 || strings.Contains(badPrev.PDBWarnings[0], "pdb-secret-val") {
		t.Fatalf("PDBWarnings leaked inline KV secret: %v", badPrev.PDBWarnings)
	}
}

func TestPolicyGateListUndoableReasonsNoiseExclusionAndFullRFC7396Undo(t *testing.T) {
	t.Parallel()

	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store)
	if gate.ReadOnly() {
		t.Errorf("ReadOnly() = true, want false")
	}
	if !policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, true, store).ReadOnly() {
		t.Errorf("ReadOnly() = false for readOnly gate, want true")
	}

	fullPre := "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\n  namespace: dev\n  annotations:\n    keep: v1\nspec:\n  replicas: 2\n"
	seed := []policy.AuditRecord{
		{ID: "aud-noise-1", Context: "dev", Decision: "tool-read"},
		{ID: "aud-noise-2", Context: "dev", Decision: "tool-error"},
		{ID: "aud-noise-3", Context: "dev", Decision: "proposed"},
		{ID: "aud-denied", Context: "dev", Decision: "denied"},
		{ID: "aud-done", Context: "dev", Decision: "applied", Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"}, PreApplyYAML: fullPre},
		{ID: "aud-done-rb", Context: "dev", Action: "undo:aud-done", Decision: "rollback"},
		{ID: "aud-other-ctx", Context: "prod", Decision: "applied", PreApplyYAML: fullPre},
		{ID: "aud-no-ctx", Context: "", Decision: "applied", PreApplyYAML: fullPre},
		{ID: "aud-secret", Context: "dev", Decision: "applied", Target: engine.ResourceRef{Version: "v1", Resource: "secrets", Namespace: "dev", Name: "s"}, PreApplyYAML: "data:\n  k: v\n"},
		{ID: "aud-no-snap", Context: "dev", Decision: "applied", Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"}},
		{ID: "aud-raw-secret", Context: "dev", Decision: "applied", Target: engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "dev", Name: "cm"}, PreApplyYAML: "data:\n  DB_PASSWORD: raw-password\n"},
		{ID: "aud-redacted", Context: "dev", Decision: "applied", Target: engine.ResourceRef{Version: "v1", Resource: "configmaps", Namespace: "dev", Name: "cm"}, PreApplyYAML: "data:\n  DB_PASSWORD: \"<REDACTED>\"\n"},
		{ID: "aud-invalid", Context: "dev", Decision: "applied", Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"}, PreApplyYAML: "spec:\n  a: 1\n---\nspec:\n  b: 2\n"},
		{ID: "aud-good", Context: "dev", Action: "patch", Decision: "applied", Target: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"}, PreApplyYAML: fullPre, Model: "gemini-4-neon"},
	}
	for _, r := range seed {
		if err := store.Append(r); err != nil {
			t.Fatalf("seed %s: %v", r.ID, err)
		}
	}

	rows, warnings, err := gate.ListUndoable("dev", 0)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("ListUndoable: err=%v warnings=%v", err, warnings)
	}
	byID := make(map[string]engine.AuditSummaryRow, len(rows))
	for _, r := range rows {
		if r.Decision == "tool-read" || r.Decision == "tool-error" || r.Decision == "proposed" {
			t.Errorf("noise decision %q leaked into ListUndoable", r.Decision)
		}
		byID[r.ID] = r
	}
	wantReasons := map[string]string{
		"aud-denied":     "not-applied",
		"aud-done":       "already-rolled-back",
		"aud-other-ctx":  "context-mismatch",
		"aud-no-ctx":     "no-context",
		"aud-secret":     "secret-blocked",
		"aud-no-snap":    "no-snapshot",
		"aud-raw-secret": "secret-in-snapshot",
		"aud-redacted":   "redacted-snapshot",
		"aud-invalid":    "invalid-snapshot",
		"aud-good":       "",
	}
	for id, wantReason := range wantReasons {
		r, ok := byID[id]
		if !ok {
			t.Fatalf("missing row %q in ListUndoable", id)
		}
		if r.Reason != wantReason || r.Rollbackable != (wantReason == "") {
			t.Errorf("row %q = (rollbackable=%v, reason=%q), want (rollbackable=%v, reason=%q)", id, r.Rollbackable, r.Reason, wantReason == "", wantReason)
		}
	}

	liveReader := &stubReader{
		canIAllowed: true,
		liveDoc: &engine.ResourceDoc{
			APIVersion: "apps/v1", Kind: "Deployment", Version: "99",
			Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"},
			Raw: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata": map[string]any{
					"name":            "api",
					"namespace":       "dev",
					"resourceVersion": "99",
					"annotations":     map[string]any{"keep": "v1", "added-key": "remove-me"},
				},
				"spec": map[string]any{"replicas": int64(5)},
			},
		},
	}
	_, rbRec, err := gate.UndoForContext(context.Background(), liveReader, "dev", "aud-good", false)
	if err != nil {
		t.Fatalf("full-manifest UndoForContext: %v", err)
	}
	if rbRec.Decision != "rollback" || rbRec.Action != "undo:aud-good" {
		t.Fatalf("unexpected rollback record: %+v", rbRec)
	}
	patchStr := string(liveReader.lastPatch)
	if !strings.Contains(patchStr, `"added-key":null`) || !strings.Contains(patchStr, `"replicas":2`) || !strings.Contains(patchStr, `"resourceVersion":"99"`) {
		t.Fatalf("expected RFC 7396 tombstone + replicas:2 + RV 99, got: %s", patchStr)
	}

	_ = store.Append(policy.AuditRecord{
		ID: "aud-eq", Context: "dev", Decision: "applied",
		Target:       engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"},
		PreApplyYAML: fullPre,
	})
	eqReader := &stubReader{
		canIAllowed: true,
		liveDoc: &engine.ResourceDoc{
			APIVersion: "apps/v1", Kind: "Deployment", Version: "100",
			Ref: engine.ResourceRef{Group: "apps", Version: "v1", Resource: "deployments", Namespace: "dev", Name: "api"},
			Raw: map[string]any{
				"apiVersion": "apps/v1",
				"kind":       "Deployment",
				"metadata":   map[string]any{"name": "api", "namespace": "dev", "resourceVersion": "100", "annotations": map[string]any{"keep": "v1"}},
				"spec":       map[string]any{"replicas": int64(2)},
			},
		},
	}
	if _, _, err := gate.UndoForContext(context.Background(), eqReader, "dev", "aud-eq", false); err == nil || !strings.Contains(err.Error(), "already matches pre-apply state") {
		t.Fatalf("equal-state undo err = %v, want 'already matches pre-apply state'", err)
	}
	if eqReader.applyCalls != 0 {
		t.Fatalf("equal-state undo must not call ApplyPatch")
	}
}

func TestPolicyGateProposeRejectsCallerRVWhileApplyApprovedAcceptsInjectedRV(t *testing.T) {
	t.Parallel()

	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store)
	reader := &stubReader{canIAllowed: true, preYAML: "spec:\n  replicas: 2\n"}

	proposeRejected := []struct {
		name  string
		patch string
	}{
		{name: "caller resourceVersion", patch: `{"metadata":{"resourceVersion":"42"},"spec":{"replicas":4}}`},
		{name: "caller empty resourceVersion", patch: `{"metadata":{"resourceVersion":""},"spec":{"replicas":4}}`},
		{name: "caller null resourceVersion", patch: `{"metadata":{"resourceVersion":null},"spec":{"replicas":4}}`},
		{name: "caller uid", patch: `{"metadata":{"uid":"abc-123"},"spec":{"replicas":4}}`},
		{name: "mismatched namespace", patch: `{"metadata":{"namespace":"other"},"spec":{"replicas":4}}`},
		{name: "mismatched name", patch: `{"metadata":{"name":"other-api"},"spec":{"replicas":4}}`},
		{name: "non-string namespace", patch: `{"metadata":{"namespace":123},"spec":{"replicas":4}}`},
		{name: "non-string name", patch: `{"metadata":{"name":null},"spec":{"replicas":4}}`},
	}
	for _, tc := range proposeRejected {
		if _, _, err := gate.ProposePatch(context.Background(), reader, "staging", engine.GVRDeployments, "staging", "checkout-api", []byte(tc.patch), engine.PatchMerge, "m"); err == nil {
			t.Errorf("ProposePatch should reject %s: %s", tc.name, tc.patch)
		}
	}
	if reader.dryRunCalls != 0 {
		t.Fatalf("rejected proposals must not call DryRunPatch, got %d", reader.dryRunCalls)
	}

	// Matching metadata.namespace and metadata.name without resourceVersion/uid is allowed.
	matchingPatch := []byte(`{"metadata":{"namespace":"staging","name":"checkout-api"},"spec":{"replicas":4}}`)
	preview, _, err := gate.ProposePatch(context.Background(), reader, "staging", engine.GVRDeployments, "staging", "checkout-api", matchingPatch, engine.PatchMerge, "m")
	if err != nil {
		t.Fatalf("ProposePatch with matching target metadata failed: %v", err)
	}
	if reader.dryRunCalls != 1 {
		t.Fatalf("expected 1 DryRunPatch call, got %d", reader.dryRunCalls)
	}

	// ApplyApprovedPatch must still reject uid and mismatched namespace/name.
	applyRejected := []string{
		`{"metadata":{"uid":"abc-123"},"spec":{"replicas":4}}`,
		`{"metadata":{"namespace":"other"},"spec":{"replicas":4}}`,
		`{"metadata":{"name":"other-api"},"spec":{"replicas":4}}`,
	}
	for _, bp := range applyRejected {
		if _, _, err := gate.ApplyApprovedPatch(context.Background(), reader, "staging", engine.GVRDeployments, "staging", "checkout-api", []byte(bp), engine.PatchMerge, preview, "m"); err == nil {
			t.Errorf("ApplyApprovedPatch should reject %s", bp)
		}
	}
	if reader.applyCalls != 0 {
		t.Fatalf("rejected apply patches must not call ApplyPatch, got %d", reader.applyCalls)
	}

	// ApplyApprovedPatch MUST accept metadata.resourceVersion injected via policy.InjectResourceVersion.
	injected, err := policy.InjectResourceVersion(matchingPatch, preview.ResourceVersion)
	if err != nil {
		t.Fatalf("InjectResourceVersion: %v", err)
	}
	doc, appliedRec, err := gate.ApplyApprovedPatch(context.Background(), reader, "staging", engine.GVRDeployments, "staging", "checkout-api", injected, engine.PatchMerge, preview, "m")
	if err != nil {
		t.Fatalf("ApplyApprovedPatch with injected resourceVersion failed: %v", err)
	}
	if doc == nil || appliedRec == nil || reader.applyCalls != 1 {
		t.Fatalf("expected successful live apply with injected RV, got doc=%v rec=%v applyCalls=%d", doc, appliedRec, reader.applyCalls)
	}
	if !strings.Contains(string(reader.lastPatch), `"resourceVersion":"42"`) {
		t.Errorf("expected injected resourceVersion in applied patch, got %s", string(reader.lastPatch))
	}
}

func TestPolicyGateRecordDecisionAllowlistAndInlineKVScrub(t *testing.T) {
	t.Parallel()

	store := policy.NewAuditStore(filepath.Join(t.TempDir(), "audit.jsonl"))
	scrubber, err := redact.NewScrubber(redact.Options{CustomPatterns: []string{`CORP_SECRET_[0-9]{4}`}})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store).WithScrubber(scrubber)

	for _, bad := range []string{"", "applied", "rollback", "proposed", "tool-read", "unknown"} {
		if _, err := gate.RecordDecision("staging", engine.GVRDeployments, "prod", "api", []byte(`{"spec":{"replicas":3}}`), engine.PatchMerge, "42", "m", bad, "reason"); err == nil {
			t.Errorf("RecordDecision should reject disallowed decision %q", bad)
		}
	}
	if recs, _ := store.List(); len(recs) != 0 {
		t.Fatalf("disallowed decisions must not append audit records, got %d", len(recs))
	}

	rawPatch := []byte(`{"data":{"DB_PASSWORD":"raw-db-secret","note":"CORP_SECRET_9876"}}`)
	rawReason := "operator rejected: password=hunter2-inline token=ghp_1234567890abcdefghij1234567890ab CORP_SECRET_9876"

	for _, dec := range []string{"rejected", "invalidated", "denied"} {
		rec, err := gate.RecordDecision("staging", engine.GVRConfigMaps, "prod", "cfg", rawPatch, engine.PatchMerge, "42", "gemini-3-flash", dec, rawReason)
		if err != nil {
			t.Fatalf("RecordDecision(%q) failed: %v", dec, err)
		}
		if rec.Decision != dec {
			t.Errorf("rec.Decision = %q, want %q", rec.Decision, dec)
		}
		if rec.Approved {
			t.Errorf("RecordDecision(%q) must force Approved=false", dec)
		}
		if rec.ID == "" || rec.Context != "staging" || rec.Target.Name != "cfg" {
			t.Errorf("unexpected RecordDecision metadata: %+v", rec)
		}
		for _, leak := range []string{"raw-db-secret", "hunter2-inline", "ghp_1234567890", "CORP_SECRET_9876"} {
			if strings.Contains(rec.AppliedPatch, leak) || strings.Contains(rec.Error, leak) {
				t.Errorf("RecordDecision(%q) leaked %q: patch=%q err=%q", dec, leak, rec.AppliedPatch, rec.Error)
			}
		}
	}

	rawFile, err := os.ReadFile(store.Path())
	if err != nil {
		t.Fatalf("ReadFile(audit.jsonl): %v", err)
	}
	for _, leak := range []string{"raw-db-secret", "hunter2-inline", "ghp_1234567890", "CORP_SECRET_9876"} {
		if strings.Contains(string(rawFile), leak) {
			t.Fatalf("audit.jsonl on disk leaked %q:\n%s", leak, string(rawFile))
		}
	}
	recs, err := store.List()
	if err != nil || len(recs) != 3 {
		t.Fatalf("expected 3 persisted records, got len=%d err=%v", len(recs), err)
	}
}

func TestPolicyGateSetContextModeSessionOverrideReadOnlyHardBlockAndConcurrentSafety(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := policy.NewAuditStore(filepath.Join(dir, "audit.jsonl"))
	callerOverrides := map[string]engine.PolicyMode{
		"prod-gke": engine.PolicyObserve,
	}
	cfg := config.PolicyConfig{
		DefaultMode:      engine.PolicyObserve,
		ContextOverrides: callerOverrides,
	}
	gate := policy.NewGate(cfg, false, store)

	// Empty context and invalid mode fail closed.
	if err := gate.SetContextMode("   ", engine.PolicyPropose); err == nil {
		t.Errorf("SetContextMode with empty context must fail")
	}
	if err := gate.SetContextMode("dev-gke", engine.PolicyMode("unsafe")); err == nil {
		t.Errorf("SetContextMode with invalid mode must fail")
	}

	// Session override trims context name and never mutates caller's PolicyConfig map or disk.
	if err := gate.SetContextMode("  dev-gke  ", engine.PolicyPropose); err != nil {
		t.Fatalf("SetContextMode(dev-gke, propose): %v", err)
	}
	if got := gate.EffectiveMode("dev-gke"); got != engine.PolicyPropose {
		t.Errorf("EffectiveMode(dev-gke) = %q, want propose", got)
	}
	if got := gate.EffectiveMode(" dev-gke "); got != engine.PolicyPropose {
		t.Errorf("EffectiveMode(' dev-gke ') = %q, want propose", got)
	}
	if _, leaked := callerOverrides["dev-gke"]; leaked {
		t.Errorf("SetContextMode mutated caller ContextOverrides map: %+v", callerOverrides)
	}
	if err := gate.SetContextMode("prod-gke", engine.PolicyAutoSafe); err != nil {
		t.Fatalf("SetContextMode(prod-gke, auto-safe): %v", err)
	}
	if callerOverrides["prod-gke"] != engine.PolicyObserve {
		t.Errorf("SetContextMode mutated caller prod-gke override: %+v", callerOverrides)
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Errorf("SetContextMode must not write to disk, dir entries=%v err=%v", entries, err)
	}

	// Nil ContextOverrides input map must not panic on SetContextMode.
	nilMapGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, false, store)
	if err := nilMapGate.SetContextMode("ctx-a", engine.PolicyPropose); err != nil {
		t.Fatalf("SetContextMode on nil-map Gate failed: %v", err)
	}

	// --readonly hard-blocks any elevation above observe with *policy.DeniedError.
	roGate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyObserve}, true, store)
	for _, target := range []engine.PolicyMode{engine.PolicyPropose, engine.PolicyAutoSafe} {
		err := roGate.SetContextMode("dev-gke", target)
		var denied *policy.DeniedError
		if !errors.As(err, &denied) {
			t.Fatalf("SetContextMode(%s) under --readonly = %T (%v), want *policy.DeniedError", target, err, err)
		}
		if got := roGate.EffectiveMode("dev-gke"); got != engine.PolicyObserve {
			t.Errorf("EffectiveMode(dev-gke) under --readonly = %q, want observe", got)
		}
	}
	if err := roGate.SetContextMode("dev-gke", engine.PolicyObserve); err != nil {
		t.Errorf("SetContextMode(observe) under --readonly = %v, want nil", err)
	}

	// Concurrent SetContextMode + EffectiveMode must pass cleanly under -race.
	var wg sync.WaitGroup
	modes := []engine.PolicyMode{engine.PolicyObserve, engine.PolicyPropose, engine.PolicyAutoSafe}
	for i := range 16 {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			for j := range 50 {
				m := modes[(idx+j)%len(modes)]
				_ = gate.SetContextMode("race-ctx", m)
				_ = gate.EffectiveMode("race-ctx")
			}
		}(i)
	}
	wg.Wait()
}

func TestPolicyGateRecordActionDecisionAuditVisibilityUndoRefusalAndTokenScrubbing(t *testing.T) {
	t.Parallel()

	ring := redact.NewExactSecretRing()
	liveTok := "opaque-gcp-dynamic-tok-99887766"
	ring.Add(liveTok)
	scrubber, err := redact.NewScrubber(redact.Options{Mode: engine.RedactionSafeProjection})
	if err != nil {
		t.Fatalf("NewScrubber: %v", err)
	}
	scrubber = scrubber.WithExactSecretRing(ring)

	storePath := filepath.Join(t.TempDir(), "audit.jsonl")
	store := policy.NewAuditStore(storePath)
	gate := policy.NewGate(config.PolicyConfig{DefaultMode: engine.PolicyPropose}, false, store).WithScrubber(scrubber)

	// Unsupported decision fails closed.
	if _, err := gate.RecordActionDecision("gke_proj_us-central1_c1", "local-exec:kubectl", engine.ResourceRef{}, "cmd", "gemini", "unknown", ""); err == nil {
		t.Fatalf("expected error on unsupported action decision")
	}

	// Record proposed, applied, rejected, and error entries containing ANSI + dynamic Bearer token.
	target := engine.ResourceRef{Resource: "local-command", Namespace: "prod", Name: "kubectl"}
	if _, err := gate.RecordActionDecision("gke_proj_us-central1_c1", "local-exec:kubectl", target, "staged", "gemini", "proposed", ""); err != nil {
		t.Fatalf("RecordActionDecision(proposed): %v", err)
	}
	appliedRec, err := gate.RecordActionDecision(
		"gke_proj_us-central1_c1",
		"local-exec:kubectl",
		target,
		"\x1b[31mkubectl rollout restart deploy/api --token="+liveTok+"\x1b[0m",
		"gemini",
		"applied",
		"Authorization: Bearer "+liveTok,
	)
	if err != nil {
		t.Fatalf("RecordActionDecision(applied): %v", err)
	}
	if !appliedRec.Approved || appliedRec.PreApplyYAML != "" {
		t.Fatalf("unexpected applied record: %+v", appliedRec)
	}
	if _, err := gate.RecordActionDecision("gke_proj_us-central1_c1", "mcp-call:gcp_gke/resize", engine.ResourceRef{Resource: "mcp-call", Name: "gcp_gke/resize"}, "args", "gemini", "rejected", "operator rejected"); err != nil {
		t.Fatalf("RecordActionDecision(rejected): %v", err)
	}
	if _, err := gate.RecordActionDecision("gke_proj_us-central1_c1", "local-exec:helm", engine.ResourceRef{Resource: "local-command", Name: "helm"}, "helm rollback app 1", "gemini", "error", "exit status 1"); err != nil {
		t.Fatalf("RecordActionDecision(error): %v", err)
	}

	// Raw audit.jsonl must never contain the Bearer token or raw ANSI escape codes.
	rawBytes, err := os.ReadFile(storePath) //nolint:gosec // test fixture in t.TempDir
	if err != nil {
		t.Fatalf("read audit.jsonl: %v", err)
	}
	rawStr := string(rawBytes)
	if strings.Contains(rawStr, liveTok) || strings.Contains(rawStr, "\x1b[31m") {
		t.Fatalf("audit.jsonl leaked secret or ANSI escape: %s", rawStr)
	}

	// ListUndoable must exclude "proposed", include applied/rejected/error, and mark applied as Rollbackable=false Reason="no-snapshot".
	rows, warnings, err := gate.ListUndoable("gke_proj_us-central1_c1", 20)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("ListUndoable: err=%v warnings=%v", err, warnings)
	}
	if len(rows) != 3 {
		t.Fatalf("len(rows) = %d, want 3 (applied, rejected, error): %+v", len(rows), rows)
	}
	var foundApplied bool
	for _, r := range rows {
		if r.ID == appliedRec.ID {
			foundApplied = true
			if r.Rollbackable || r.Reason != "no-snapshot" {
				t.Errorf("applied non-patch row = (rollbackable=%v, reason=%q), want (false, no-snapshot)", r.Rollbackable, r.Reason)
			}
		}
	}
	if !foundApplied {
		t.Fatalf("applied local-exec record missing from ListUndoable")
	}

	// UndoForContext must refuse rollback of non-patch applied records (no preApplyYAML).
	if _, _, err := gate.UndoForContext(context.Background(), &stubReader{canIAllowed: true}, "gke_proj_us-central1_c1", appliedRec.ID, false); err == nil || !strings.Contains(err.Error(), "no preApplyYAML") {
		t.Fatalf("UndoForContext err = %v, want 'no preApplyYAML'", err)
	}
}
