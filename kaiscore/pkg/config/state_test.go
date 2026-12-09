package config_test

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestStateStoreRoundTripPermissionsAndNoOp(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "kais")
	st, warns := config.LoadStateStore(dir)
	if len(warns) != 0 {
		t.Fatalf("missing state.yaml must load cleanly, warns=%v", warns)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(st.SetLastContext("gke_p_asia-southeast1_c"))
	must(st.SetContextPolicy("gke_p_asia-southeast1_c", engine.PolicyPropose))
	must(st.SetContextNamespace("gke_p_asia-southeast1_c", "chaos-boss"))
	must(st.SetContextView("gke_p_asia-southeast1_c", ":deploy"))
	must(st.SetContextNamespace("kind-dev", ""))
	must(st.SetKopilotProfile("gemini"))
	must(st.SetRouterProfile("off"))

	path := filepath.Join(dir, config.StateFileName)
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi.Mode().Perm() != 0o600 {
			t.Fatalf("state.yaml perm = %v, want 0600", fi.Mode().Perm())
		}
		if di, _ := os.Stat(dir); di.Mode().Perm() != 0o700 {
			t.Fatalf("config dir perm = %v, want 0700", di.Mode().Perm())
		}
	}

	reloaded, warns := config.LoadStateStore(dir)
	if len(warns) != 0 {
		t.Fatalf("reload warns = %v", warns)
	}
	snap := reloaded.Snapshot()
	cs := snap.Contexts["gke_p_asia-southeast1_c"]
	if snap.LastContext != "gke_p_asia-southeast1_c" || snap.KopilotProfile != "gemini" || snap.RouterProfile != "off" ||
		cs.Policy != engine.PolicyPropose || cs.Namespace != "chaos-boss" || cs.View != ":deploy" ||
		snap.Contexts["kind-dev"].Namespace != config.StateNamespaceAll {
		t.Fatalf("round-trip mismatch: %+v", snap)
	}

	// Unchanged values never rewrite the file.
	before, _ := os.Stat(path)
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	must(reloaded.SetContextView("gke_p_asia-southeast1_c", ":deploy"))
	must(reloaded.SetKopilotProfile("gemini"))
	after, _ := os.Stat(path)
	if !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("unchanged value rewrote state.yaml")
	}
}

func TestStateStoreRejectsUnsafeValues(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	st, _ := config.LoadStateStore(dir)
	// auto-safe is session-only; mutating/argument-bearing views and invalid namespaces are never stored.
	_ = st.SetContextPolicy("ctx-a", engine.PolicyAutoSafe)
	for _, v := range []string{":scale deploy/x 3", ":delete po/x", ":exec", ":po -n kube-system", ":logs x", "po", ":dash bogus"} {
		_ = st.SetContextView("ctx-a", v)
	}
	_ = st.SetContextNamespace("ctx-a", "Bad_NS")
	if cs := st.Context("ctx-a"); cs != (config.ContextState{}) {
		t.Fatalf("unsafe values persisted: %+v", cs)
	}
	for _, v := range []string{":po", ":deploy", ":dash sre", ":dash accel", ":helm", ":jobsets.jobset.x-k8s.io"} {
		if !config.IsPersistableView(v) {
			t.Errorf("IsPersistableView(%q) = false, want true", v)
		}
	}
	for _, v := range []string{":scale deploy/x 3", ":po -A", ":dash sre --all", ":", ":exec", ":ctx", ":policy"} {
		if config.IsPersistableView(v) {
			t.Errorf("IsPersistableView(%q) = true, want false", v)
		}
	}
}

func TestLoadStateStoreSanitizesAndRefusesSymlinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, config.StateFileName)
	raw := `version: 1
lastContext: "ok-ctx"
kopilotProfile: "bad profile name"
contexts:
  ok-ctx:
    policy: auto-safe
    namespace: prod
    view: ":scale deploy/api 0"
  good:
    policy: propose
`
	if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	st, warns := config.LoadStateStore(dir)
	snap := st.Snapshot()
	if len(warns) != 3 || snap.KopilotProfile != "" || snap.Contexts["ok-ctx"].Policy != "" || snap.Contexts["ok-ctx"].View != "" ||
		snap.Contexts["ok-ctx"].Namespace != "prod" || snap.Contexts["good"].Policy != engine.PolicyPropose {
		t.Fatalf("sanitize: warns=%v snap=%+v", warns, snap)
	}

	if runtime.GOOS == "windows" {
		return
	}
	linkDir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere.yaml")
	if err := os.WriteFile(target, []byte("version: 1\nlastContext: evil\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(linkDir, config.StateFileName)); err != nil {
		t.Fatal(err)
	}
	linked, warns := config.LoadStateStore(linkDir)
	if linked.Snapshot().LastContext != "" || len(warns) != 1 || !strings.Contains(warns[0], "not a regular file") {
		t.Fatalf("symlinked state.yaml must be ignored: warns=%v", warns)
	}
	if err := linked.SetLastContext("ctx"); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("symlinked state.yaml must not be overwritten, err=%v", err)
	}
	if data, _ := os.ReadFile(target); !strings.Contains(string(data), "evil") { //nolint:gosec // test fixture in t.TempDir
		t.Fatalf("symlink target was modified: %s", data)
	}

	bigDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(bigDir, config.StateFileName), []byte(strings.Repeat("#", config.MaxStateFileBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, warns := config.LoadStateStore(bigDir); len(warns) != 1 || !strings.Contains(warns[0], "exceeds") {
		t.Fatalf("oversized state.yaml warns=%v", warns)
	}
}

func TestNilStateStoreIsNoOp(t *testing.T) {
	t.Parallel()
	var st *config.StateStore
	if err := st.SetLastContext("x"); err != nil {
		t.Fatal(err)
	}
	if st.Context("x") != (config.ContextState{}) || st.Snapshot().LastContext != "" {
		t.Fatal("nil store must be empty")
	}
}

func TestApplyPersistedConfigAndRestoreWorkspacePrecedence(t *testing.T) {
	t.Parallel()
	newCfg := func() *config.Config {
		return &config.Config{
			Policy: config.PolicyConfig{DefaultMode: engine.PolicyObserve},
			AI: config.AIConfig{
				System1Profile: "router-a",
				System2Profile: "gemini",
				Profiles: map[string]engine.ModelProfile{
					"gemini":   {Provider: engine.ProviderGemini},
					"claude":   {Provider: engine.ProviderAnthropic},
					"router-a": {Provider: engine.ProviderGeminiDecision},
					"router-b": {Provider: engine.ProviderGeminiDecision},
				},
			},
		}
	}
	st := config.SessionState{
		KopilotProfile: "claude",
		RouterProfile:  "router-b",
		Contexts: map[string]config.ContextState{
			"prod":  {Policy: engine.PolicyPropose, Namespace: "chaos-boss", View: ":deploy"},
			"other": {Policy: engine.PolicyPropose},
		},
	}

	cfg := newCfg()
	notices := config.ApplyPersistedConfig(cfg, st, false)
	if cfg.Policy.ModeForContext("prod") != engine.PolicyPropose || cfg.Policy.ModeForContext("other") != engine.PolicyPropose ||
		cfg.Policy.ModeForContext("never-set") != engine.PolicyObserve {
		t.Fatalf("policy merge: %+v", cfg.Policy)
	}
	if cfg.AI.System2Profile != "claude" || cfg.AI.System1Profile != "router-b" || len(notices) != 2 {
		t.Fatalf("profiles: ai=%+v notices=%v", cfg.AI, notices)
	}
	ws := config.RestoreWorkspace(st, "prod", config.RestoreOptions{})
	if !ws.HasNS || ws.Namespace != "chaos-boss" || ws.View != ":deploy" || len(ws.Notices) != 3 {
		t.Fatalf("restore workspace: %+v", ws)
	}

	// --readonly skips policy; explicit -n / --view win.
	cfg = newCfg()
	config.ApplyPersistedConfig(cfg, st, true)
	if cfg.Policy.ModeForContext("prod") != engine.PolicyObserve {
		t.Fatalf("--readonly must skip persisted policy: %+v", cfg.Policy)
	}
	ws = config.RestoreWorkspace(st, "prod", config.RestoreOptions{ReadOnly: true, ExplicitNS: true, ExplicitView: true})
	if ws.HasNS || ws.View != "" || len(ws.Notices) != 0 {
		t.Fatalf("explicit/readonly precedence: %+v", ws)
	}

	// Unknown or wrong-role profiles are ignored with a notice; router "off" disables System 1.
	cfg = newCfg()
	notices = config.ApplyPersistedConfig(cfg, config.SessionState{KopilotProfile: "router-a", RouterProfile: "off"}, false)
	if cfg.AI.System2Profile != "gemini" || cfg.AI.System1Profile != "" {
		t.Fatalf("profile validation: ai=%+v", cfg.AI)
	}
	if !strings.Contains(strings.Join(notices, ";"), `ignored saved kopilot "router-a"`) {
		t.Fatalf("expected ignored-kopilot notice, got %v", notices)
	}
}
