package config_test

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
)

func TestLoadViewsExact64KiBBoundaryAndTrailingYAMLDoc(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	baseYAML := "views:\n  v1/pods:\n    sortColumn: CPU:desc\n    columns:\n      - NAME\n      - CPU\n      - AGE\n"
	if len(baseYAML) >= config.MaxViewsFileBytes {
		t.Fatalf("unexpected baseYAML size %d", len(baseYAML))
	}

	// 1. Exact 65536-byte file succeeds cleanly.
	exactPath := filepath.Join(dir, "exact.yaml")
	padExact := baseYAML + "#" + strings.Repeat("x", config.MaxViewsFileBytes-len(baseYAML)-1)
	if len(padExact) != config.MaxViewsFileBytes {
		t.Fatalf("padExact len = %d, want %d", len(padExact), config.MaxViewsFileBytes)
	}
	if err := os.WriteFile(exactPath, []byte(padExact), 0o600); err != nil {
		t.Fatalf("write exact.yaml: %v", err)
	}
	vcfg, warns, err := config.LoadViews(exactPath)
	if err != nil {
		t.Fatalf("LoadViews(65536 bytes) failed: %v (warns=%v)", err, warns)
	}
	if vcfg == nil || len(vcfg.Views["v1/pods"].Columns) != 3 || vcfg.Views["v1/pods"].SortColumn != "CPU:desc" {
		t.Fatalf("unexpected exact 64KiB decoded ViewsConfig: %+v", vcfg)
	}

	// 2. 65537-byte file fails closed.
	overPath := filepath.Join(dir, "over.yaml")
	padOver := padExact + "y"
	if err := os.WriteFile(overPath, []byte(padOver), 0o600); err != nil {
		t.Fatalf("write over.yaml: %v", err)
	}
	if _, _, err := config.LoadViews(overPath); err == nil {
		t.Errorf("LoadViews(65537 bytes) expected error, got nil")
	}

	// 3. Trailing YAML document fails closed.
	multiPath := filepath.Join(dir, "multi.yaml")
	multiYAML := baseYAML + "---\nviews:\n  v1/nodes:\n    columns:\n      - NAME\n"
	if err := os.WriteFile(multiPath, []byte(multiYAML), 0o600); err != nil {
		t.Fatalf("write multi.yaml: %v", err)
	}
	if _, _, err := config.LoadViews(multiPath); err == nil {
		t.Errorf("LoadViews(multi-doc YAML) expected error, got nil")
	}

	// 4. Unknown field in strict kais views.yaml fails closed.
	unknownPath := filepath.Join(dir, "unknown.yaml")
	unknownYAML := "views:\n  v1/pods:\n    extraField: true\n    columns:\n      - NAME\n"
	if err := os.WriteFile(unknownPath, []byte(unknownYAML), 0o600); err != nil {
		t.Fatalf("write unknown.yaml: %v", err)
	}
	if _, _, err := config.LoadViews(unknownPath); err == nil {
		t.Errorf("LoadViews(unknown field) expected error, got nil")
	}

	// 5. Malformed YAML fails closed.
	badPath := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(badPath, []byte("views:\n  v1/pods: [unclosed\n"), 0o600); err != nil {
		t.Fatalf("write bad.yaml: %v", err)
	}
	if _, _, err := config.LoadViews(badPath); err == nil {
		t.Errorf("LoadViews(malformed YAML) expected error, got nil")
	}
}

func TestViewsConfigRejectsSecretPathsWithNamespaceSuffixAndSavesAuditView(t *testing.T) {
	t.Parallel()

	badCases := []struct {
		name string
		key  string
		col  string
	}{
		{name: "v1/secrets@ns data leak", key: "v1/secrets@prod", col: "LEAK:.data.entryA"},
		{name: "sec@ns annotations leak", key: "sec@default", col: "ANN:.metadata.annotations.owner"},
		{name: "core/v1/secrets@ns sensitive label", key: "core/v1/secrets@kube-system", col: "LAB:metadata.labels.api-token"},
		{name: "wildcard@ns stringData leak", key: "*@prod", col: "STR:.stringData.cfg"},
		{name: "bare secrets root metadata", key: "secrets", col: "META:.metadata"},
	}

	for _, tc := range badCases {
		cfg := &config.ViewsConfig{
			Views: map[string]config.ViewSetting{
				tc.key: {Columns: []string{"NAME", tc.col}},
			},
		}
		if err := config.ValidateViewsConfig(cfg); err == nil {
			t.Errorf("%s: ValidateViewsConfig(%q -> %q) expected Secret allowlist error", tc.name, tc.key, tc.col)
		}
		if err := config.SaveViewsAtomic(t.TempDir(), cfg); err == nil {
			t.Errorf("%s: SaveViewsAtomic(%q -> %q) expected error", tc.name, tc.key, tc.col)
		}
	}

	// Allowed Secret metadata/label paths with @ns suffix AND "audit" key both validate and persist.
	dir := t.TempDir()
	valid := &config.ViewsConfig{
		Views: map[string]config.ViewSetting{
			"v1/secrets@prod": {
				SortColumn: "NAME:asc",
				Columns:    []string{"NAME", "TYPE", "TEAM:metadata.labels.env", "IMM:immutable", "AGE"},
			},
			"audit": {
				SortColumn: "TIME:desc",
				Columns:    []string{"AGE", "ID", "ACTION", "TARGET", "DECISION", "UNDO", "TIME"},
			},
		},
	}
	if err := config.ValidateViewsConfig(valid); err != nil {
		t.Fatalf("ValidateViewsConfig valid Secret+@ns & audit failed: %v", err)
	}
	if err := config.SaveViewsAtomic(dir, valid); err != nil {
		t.Fatalf("SaveViewsAtomic failed: %v", err)
	}
	reloaded, warns, err := config.LoadViews(filepath.Join(dir, "views.yaml"))
	if err != nil {
		t.Fatalf("LoadViews saved views.yaml failed: %v (warns=%v)", err, warns)
	}
	if len(reloaded.Views["audit"].Columns) != 7 || reloaded.Views["audit"].SortColumn != "TIME:desc" {
		t.Errorf("reloaded audit setting unexpected: %+v", reloaded.Views["audit"])
	}
	if len(reloaded.Views["v1/secrets@prod"].Columns) != 5 {
		t.Errorf("reloaded v1/secrets@prod unexpected: %+v", reloaded.Views["v1/secrets@prod"])
	}
}

func TestConfigLoadEffectiveViewsAndSaveViewsAtomicRespectsConfigDir(t *testing.T) {
	// Does NOT call t.Parallel because DefaultConfigDir tests env vars via t.Setenv.
	homeDir := t.TempDir()
	xdgDir := t.TempDir()
	kaisEnvDir := t.TempDir()

	t.Setenv("HOME", homeDir)
	t.Setenv("XDG_CONFIG_HOME", xdgDir)
	t.Setenv("KAIS_CONFIG_DIR", kaisEnvDir)
	if got := config.DefaultConfigDir(); got != kaisEnvDir {
		t.Errorf("DefaultConfigDir KAIS_CONFIG_DIR = %q, want %q", got, kaisEnvDir)
	}

	t.Setenv("KAIS_CONFIG_DIR", "")
	if got := config.DefaultConfigDir(); got != filepath.Join(xdgDir, "kais") {
		t.Errorf("DefaultConfigDir XDG_CONFIG_HOME = %q, want %q", got, filepath.Join(xdgDir, "kais"))
	}

	t.Setenv("XDG_CONFIG_HOME", "")
	if got := config.DefaultConfigDir(); got != filepath.Join(homeDir, ".config", "kais") {
		t.Errorf("DefaultConfigDir HOME fallback = %q, want %q", got, filepath.Join(homeDir, ".config", "kais"))
	}

	kaisDir := t.TempDir()
	k9sDir := t.TempDir()
	kaisYAMLBytes := []byte("apiVersion: kais.io/v1alpha1\npolicy:\n  defaultMode: observe\n")
	if err := os.WriteFile(filepath.Join(kaisDir, "kais.yaml"), kaisYAMLBytes, 0o600); err != nil {
		t.Fatalf("write kais.yaml: %v", err)
	}
	kaisViewsBytes := []byte("views:\n  v1/pods:\n    sortColumn: CPU:desc\n    columns:\n      - NAME\n      - CPU\n      - AGE\n  v1/pods@prod:\n    columns:\n      - NAME\n      - STATUS\n      - IP\n")
	if err := os.WriteFile(filepath.Join(kaisDir, "views.yaml"), kaisViewsBytes, 0o600); err != nil {
		t.Fatalf("write kais views.yaml: %v", err)
	}
	k9sViewsBytes := []byte("views:\n  v1/pods@staging:\n    columns:\n      - NAME\n      - NODE\n  v1/deployments:\n    columns:\n      - NAME\n      - READY\n  v1/pods@team-*:\n    columns:\n      - NAME\n  apps/v1/daemonsets:\n    extraK9sKey: ignored\n    columns:\n      - NAME\n      - READY\n")
	if err := os.WriteFile(filepath.Join(k9sDir, "views.yaml"), k9sViewsBytes, 0o600); err != nil {
		t.Fatalf("write k9s views.yaml: %v", err)
	}

	cfg, err := config.Load(config.LoadOptions{ConfigDir: kaisDir, K9sConfigDir: k9sDir})
	if err != nil {
		t.Fatalf("config.Load failed: %v", err)
	}
	if cfg.ConfigDir != kaisDir {
		t.Fatalf("cfg.ConfigDir = %q, want %q", cfg.ConfigDir, kaisDir)
	}

	kaisViews, k9sViews, warns := config.LoadEffectiveViews(cfg)
	if len(warns) == 0 {
		t.Fatalf("expected non-fatal regex skip warning for v1/pods@team-*, got 0 warnings")
	}
	// Precedence: kais@ns > kais > k9s@ns > k9s
	if s, ok := config.ResolveViewSetting("v1/pods", "prod", kaisViews, k9sViews); !ok || len(s.Columns) != 3 || s.Columns[2] != "IP" {
		t.Errorf("kais@ns precedence failed: ok=%v s=%+v", ok, s)
	}
	if s, ok := config.ResolveViewSetting("v1/pods", "dev", kaisViews, k9sViews); !ok || s.SortColumn != "CPU:desc" {
		t.Errorf("kais default precedence failed: ok=%v s=%+v", ok, s)
	}
	// Even when kais has v1/pods default, explicit kais@ns wasn't set for staging; wait:
	// spec precedence is: kais@ns > kais > k9s@ns > k9s
	if s, ok := config.ResolveViewSetting("v1/pods", "staging", kaisViews, k9sViews); !ok || s.SortColumn != "CPU:desc" {
		t.Errorf("kais global should beat k9s@ns: ok=%v s=%+v", ok, s)
	}
	if s, ok := config.ResolveViewSetting("v1/deployments", "prod", kaisViews, k9sViews); !ok || s.Columns[1] != "READY" {
		t.Errorf("k9s fallback failed for deployments: ok=%v s=%+v", ok, s)
	}
	if s, ok := config.ResolveViewSetting("apps/v1/daemonsets", "prod", kaisViews, k9sViews); !ok || s.Columns[1] != "READY" {
		t.Errorf("non-strict k9s tolerate extra field failed: ok=%v s=%+v", ok, s)
	}
	merged := config.MergeViewSetting(kaisViews, "v1/pods", &config.ViewSetting{Columns: []string{"NAME", "AGE"}})
	if len(merged.Views["v1/pods"].Columns) != 2 {
		t.Errorf("MergeViewSetting unexpected: %+v", merged.Views["v1/pods"])
	}

	// SaveViewsAtomic writes 0600 file to <kaisDir>/views.yaml inside 0700 dir without touching kais.yaml or k9s/views.yaml.
	targetSubdir := filepath.Join(kaisDir, "nested-cfg")
	if err := os.WriteFile(filepath.Join(kaisDir, "views.yaml"), kaisViewsBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	toSave := &config.ViewsConfig{
		Views: map[string]config.ViewSetting{
			"v1/pods": {SortColumn: "AGE:asc", Columns: []string{"NAME", "STATUS", "AGE"}},
		},
	}
	if err := config.SaveViewsAtomic(targetSubdir, toSave); err != nil {
		t.Fatalf("SaveViewsAtomic(nested-cfg): %v", err)
	}
	dirInfo, err := os.Stat(targetSubdir)
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Errorf("dir perm = %v (err=%v), want 0700", dirInfo.Mode().Perm(), err)
	}
	fileInfo, err := os.Stat(filepath.Join(targetSubdir, "views.yaml"))
	if err != nil || fileInfo.Mode().Perm() != 0o600 {
		t.Errorf("views.yaml perm = %v (err=%v), want 0600", fileInfo.Mode().Perm(), err)
	}

	if err := config.SaveViewsAtomic(kaisDir, toSave); err != nil {
		t.Fatalf("SaveViewsAtomic(kaisDir): %v", err)
	}
	afterKaisYAML, err := os.ReadFile(filepath.Join(kaisDir, "kais.yaml")) //nolint:gosec // test fixture in t.TempDir
	if err != nil || !bytes.Equal(afterKaisYAML, kaisYAMLBytes) {
		t.Errorf("kais.yaml was modified or unreadable: err=%v", err)
	}
	afterK9sViews, err := os.ReadFile(filepath.Join(k9sDir, "views.yaml")) //nolint:gosec // test fixture in t.TempDir
	if err != nil || !bytes.Equal(afterK9sViews, k9sViewsBytes) {
		t.Errorf("k9s/views.yaml was modified or unreadable: err=%v", err)
	}

	// Oversized/invalid kais views.yaml fails closed to nil + warning inside LoadEffectiveViews.
	if err := os.WriteFile(filepath.Join(kaisDir, "views.yaml"), []byte(strings.Repeat("x", config.MaxViewsFileBytes+5)), 0o600); err != nil {
		t.Fatal(err)
	}
	badKais, okK9s, effWarns := config.LoadEffectiveViews(cfg)
	if badKais != nil || okK9s == nil || len(effWarns) == 0 {
		t.Errorf("LoadEffectiveViews oversized kais should fallback cleanly: kais=%v k9s=%v warns=%v", badKais, okK9s, effWarns)
	}
}
