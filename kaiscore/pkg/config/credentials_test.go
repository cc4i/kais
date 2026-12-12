package config_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestLoadAndSaveCredentialsSymlinkPermAndValidation(t *testing.T) {
	t.Parallel()

	// 1. Missing credentials.yaml returns empty map and nil error without creating files.
	emptyDir := t.TempDir()
	got, err := config.LoadCredentials(emptyDir)
	if err != nil {
		t.Fatalf("LoadCredentials(emptyDir) error = %v", err)
	}
	if len(got) != 0 {
		t.Fatalf("LoadCredentials(emptyDir) = %v, want empty", got)
	}
	if _, statErr := os.Stat(filepath.Join(emptyDir, config.CredentialsFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("LoadCredentials created credentials.yaml unexpectedly: %v", statErr)
	}

	// 2. SaveCredentials creates 0700 dir and 0600 regular file, merges updates, and deletes empty values.
	cfgDir := filepath.Join(t.TempDir(), "kais-cfg")
	if err := config.SaveCredentials(cfgDir, map[string]string{
		"OPENAI_API_KEY":    "sk-test-openai-secret-123456",
		"ANTHROPIC_API_KEY": "sk-ant-test-secret-123456",
	}); err != nil {
		t.Fatalf("SaveCredentials create: %v", err)
	}
	if runtime.GOOS != "windows" {
		if di, err := os.Lstat(cfgDir); err != nil || di.Mode().Perm() != 0o700 {
			t.Fatalf("config dir perm = %v (err=%v), want 0700", di.Mode().Perm(), err)
		}
		if fi, err := os.Lstat(filepath.Join(cfgDir, config.CredentialsFileName)); err != nil || !fi.Mode().IsRegular() || fi.Mode().Perm() != 0o600 {
			t.Fatalf("credentials.yaml stat = (%v, %v), want regular 0600", fi, err)
		}
	}
	if err := config.SaveCredentials(cfgDir, map[string]string{
		"GEMINI_API_KEY":    "AIzaSyTestGeminiKey1234567890",
		"ANTHROPIC_API_KEY": "",
	}); err != nil {
		t.Fatalf("SaveCredentials merge/delete: %v", err)
	}
	loaded, err := config.LoadCredentials(cfgDir)
	if err != nil {
		t.Fatalf("LoadCredentials reload: %v", err)
	}
	if loaded["OPENAI_API_KEY"] != "sk-test-openai-secret-123456" ||
		loaded["GEMINI_API_KEY"] != "AIzaSyTestGeminiKey1234567890" {
		t.Fatalf("loaded secrets mismatch: %+v", loaded)
	}
	if _, exists := loaded["ANTHROPIC_API_KEY"]; exists {
		t.Fatalf("expected empty-value update to delete ANTHROPIC_API_KEY, got %+v", loaded)
	}

	// 3. Reject invalid env keys and control chars on SaveCredentials.
	if err := config.SaveCredentials(cfgDir, map[string]string{"bad-key": "val"}); err == nil {
		t.Fatalf("SaveCredentials accepted invalid env key")
	}
	if err := config.SaveCredentials(cfgDir, map[string]string{"OPENAI_API_KEY": "line1\nline2"}); err == nil {
		t.Fatalf("SaveCredentials accepted newline in secret")
	}

	if runtime.GOOS == "windows" {
		return
	}

	// 4. Fail closed on symlinked credentials.yaml or symlinked config dir.
	symDir := t.TempDir()
	victim := filepath.Join(t.TempDir(), "victim.yaml")
	if err := os.WriteFile(victim, []byte("OPENAI_API_KEY: untouched\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(symDir, config.CredentialsFileName)); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadCredentials(symDir); err == nil {
		t.Fatalf("LoadCredentials must reject symlinked credentials.yaml")
	}
	if err := config.SaveCredentials(symDir, map[string]string{"OPENAI_API_KEY": "overwrite"}); err == nil {
		t.Fatalf("SaveCredentials must reject symlinked credentials.yaml")
	}
	if raw, _ := os.ReadFile(victim); string(raw) != "OPENAI_API_KEY: untouched\n" {
		t.Fatalf("symlink target was modified: %q", string(raw))
	}

	realDir := t.TempDir()
	linkedDir := filepath.Join(t.TempDir(), "linked-kais")
	if err := os.Symlink(realDir, linkedDir); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadCredentials(linkedDir); err == nil {
		t.Fatalf("LoadCredentials must reject symlinked config dir")
	}
	if err := config.SaveCredentials(linkedDir, map[string]string{"OPENAI_API_KEY": "x"}); err == nil {
		t.Fatalf("SaveCredentials must reject symlinked config dir")
	}

	// 5. Fail closed on permissive file/dir permissions (0644 / 0755) and malformed YAML / non-string nodes.
	permFileDir := t.TempDir()
	permCredPath := filepath.Join(permFileDir, config.CredentialsFileName)
	if err := os.WriteFile(permCredPath, []byte("OPENAI_API_KEY: abc\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadCredentials(permFileDir); err == nil {
		t.Fatalf("LoadCredentials must reject 0644 credentials.yaml")
	}
	if err := config.SaveCredentials(permFileDir, map[string]string{"OPENAI_API_KEY": "new"}); err == nil {
		t.Fatalf("SaveCredentials must reject 0644 credentials.yaml")
	}

	permDir := filepath.Join(t.TempDir(), "wide-dir")
	if err := os.Mkdir(permDir, 0o775); err != nil { //nolint:gosec // intentionally permissive dir mode to test fail-closed check
		t.Fatal(err)
	}
	if err := os.Chmod(permDir, 0o775); err != nil { //nolint:gosec // intentionally permissive dir mode to test fail-closed check
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(permDir, config.CredentialsFileName), []byte("OPENAI_API_KEY: abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := config.LoadCredentials(permDir); err == nil {
		t.Fatalf("LoadCredentials must reject 0775 group-writable config dir")
	}
	if err := config.SaveCredentials(permDir, map[string]string{"OPENAI_API_KEY": "new"}); err == nil {
		t.Fatalf("SaveCredentials must reject 0775 group-writable config dir")
	}

	badYAMLDir := t.TempDir()
	for _, badContent := range []string{
		"not: [valid: yaml",
		"lowercase_key: value\n",
		"OPENAI_API_KEY:\n  nested: map\n",
		"OPENAI_API_KEY: 12345\n",
	} {
		if err := os.WriteFile(filepath.Join(badYAMLDir, config.CredentialsFileName), []byte(badContent), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := config.LoadCredentials(badYAMLDir); err == nil {
			t.Fatalf("LoadCredentials accepted invalid credentials content: %q", badContent)
		}
	}
}

func TestUpsertProfileWritesSecretFreeSchemaValidConfig(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	// Start from existing config with policy & mcp preserved.
	initial := `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: propose
mcp:
  developerKnowledge:
    enabled: false
`
	if err := os.WriteFile(filepath.Join(cfgDir, "kais.yaml"), []byte(initial), 0o600); err != nil {
		t.Fatal(err)
	}

	err := config.UpsertProfile(cfgDir, engine.ModelProfile{
		Name:      "connect-openai",
		Provider:  engine.ProviderOpenAICompat,
		Model:     config.DefaultAutoOpenAIModel,
		BaseURL:   config.DefaultOpenAIBaseURL,
		APIKeyEnv: "OPENAI_API_KEY",
	}, true)
	if err != nil {
		t.Fatalf("UpsertProfile openai: %v", err)
	}

	cfg, err := config.Load(config.LoadOptions{ConfigDir: cfgDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load after UpsertProfile: %v", err)
	}
	if cfg.Policy.DefaultMode != engine.PolicyPropose || cfg.MCP.DeveloperKnowledge.Enabled {
		t.Fatalf("UpsertProfile clobbered unrelated config fields: policy=%+v mcp=%+v", cfg.Policy, cfg.MCP)
	}
	if cfg.AI.DefaultProfile != "connect-openai" || cfg.AI.System2Profile != "connect-openai" {
		t.Fatalf("default/system2 not updated: %+v", cfg.AI)
	}
	prof := cfg.AI.Profiles["connect-openai"]
	if prof.Provider != engine.ProviderOpenAICompat || prof.Model != "gpt-5.4" || prof.APIKeyEnv != "OPENAI_API_KEY" {
		t.Fatalf("unexpected upserted profile: %+v", prof)
	}

	// Reject raw secret accidentally passed as APIKeyEnv.
	if err := config.UpsertProfile(cfgDir, engine.ModelProfile{
		Name:      "bad",
		Provider:  engine.ProviderOpenAICompat,
		Model:     "gpt-5.4",
		APIKeyEnv: "sk-proj-raw-secret-key-here",
	}, true); err == nil {
		t.Fatalf("UpsertProfile must reject raw secret in APIKeyEnv")
	}

	// Vertex profile defaults location to global and validates against schema.
	if err := config.UpsertProfile(cfgDir, engine.ModelProfile{
		Name:     "connect-vertex",
		Provider: engine.ProviderVertex,
		Model:    config.DefaultAutoVertexModel,
		Project:  "my-gke-prod-123",
	}, true); err != nil {
		t.Fatalf("UpsertProfile vertex: %v", err)
	}
	cfg2, err := config.Load(config.LoadOptions{ConfigDir: cfgDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load vertex after UpsertProfile: %v", err)
	}
	if v := cfg2.AI.Profiles["connect-vertex"]; v.Project != "my-gke-prod-123" || v.Location != config.DefaultAutoVertexLocation {
		t.Fatalf("unexpected vertex profile: %+v", v)
	}
}

func TestDetectAPIKeyProvider(t *testing.T) {
	t.Parallel()

	cases := []struct {
		key      string
		wantOK   bool
		provider string
		env      string
		model    string
		baseURL  string
	}{
		{"sk-ant-api03-example", true, engine.ProviderAnthropic, "ANTHROPIC_API_KEY", config.DefaultAutoAnthropicModel, ""},
		{"AIzaSyTestKey1234567890", true, engine.ProviderGemini, "GEMINI_API_KEY", config.DefaultAutoGeminiModel, ""},
		{"sk-proj-example12345", true, engine.ProviderOpenAICompat, "OPENAI_API_KEY", config.DefaultAutoOpenAIModel, config.DefaultOpenAIBaseURL},
		{"unknown-token-value", false, "", "", "", ""},
		{"", false, "", "", "", ""},
	}
	for _, tc := range cases {
		prov, env, model, baseURL, ok := config.DetectAPIKeyProvider(tc.key)
		if ok != tc.wantOK || prov != tc.provider || env != tc.env || model != tc.model || baseURL != tc.baseURL {
			t.Errorf("DetectAPIKeyProvider(%q) = (%q, %q, %q, %q, %v), want (%q, %q, %q, %q, %v)",
				tc.key, prov, env, model, baseURL, ok, tc.provider, tc.env, tc.model, tc.baseURL, tc.wantOK)
		}
	}
}

func TestRunInteractiveInitSuccessAndProbeFailureAbort(t *testing.T) {
	t.Parallel()

	// 1. Happy path: select OpenAI (3), enter secret via ReadPassword, accept default model, probe passes -> writes 0600 credentials.yaml & secret-free kais.yaml.
	cfgDir := t.TempDir()
	var stdout, stderr bytes.Buffer
	res, err := config.RunInteractiveInit(context.Background(), config.InitOptions{
		ConfigDir:    cfgDir,
		Stdin:        strings.NewReader("3\n\n\nn\n"),
		Stdout:       &stdout,
		Stderr:       &stderr,
		ReadPassword: func() ([]byte, error) { return []byte("sk-proj-init-secret-999999"), nil },
		Probe: func(_ context.Context, prof engine.ModelProfile, fb map[string]string) error {
			if prof.Provider != engine.ProviderOpenAICompat || prof.Model != config.DefaultAutoOpenAIModel {
				t.Fatalf("unexpected probe profile: %+v", prof)
			}
			if fb["OPENAI_API_KEY"] != "sk-proj-init-secret-999999" {
				t.Fatalf("expected transient fallback secret during probe, got %+v", fb)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunInteractiveInit happy path: %v (stderr=%s)", err, stderr.String())
	}
	if !res.SavedCredentials || res.Profile.Model != config.DefaultAutoOpenAIModel {
		t.Fatalf("unexpected InitResult: %+v", res)
	}
	creds, err := config.LoadCredentials(cfgDir)
	if err != nil || creds["OPENAI_API_KEY"] != "sk-proj-init-secret-999999" {
		t.Fatalf("saved credentials mismatch: creds=%+v err=%v", creds, err)
	}
	rawKais, err := os.ReadFile(filepath.Join(cfgDir, "kais.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rawKais), "sk-proj-init-secret-999999") {
		t.Fatalf("kais.yaml must never contain raw API key: %s", rawKais)
	}
	if strings.Contains(stdout.String(), "sk-proj-init-secret-999999") {
		t.Fatalf("stdout leaked raw API key: %s", stdout.String())
	}

	// 2. Probe failure + user declines saving -> zero files created.
	abortDir := t.TempDir()
	var abortOut, abortErr bytes.Buffer
	_, err = config.RunInteractiveInit(context.Background(), config.InitOptions{
		ConfigDir:    abortDir,
		Stdin:        strings.NewReader("1\n\nn\nn\n"),
		Stdout:       &abortOut,
		Stderr:       &abortErr,
		ReadPassword: func() ([]byte, error) { return []byte("AIzaBadSecretValue1234567890"), nil },
		Probe: func(context.Context, engine.ModelProfile, map[string]string) error {
			return errors.New("probe failed for AIzaBadSecretValue1234567890")
		},
	})
	if err == nil {
		t.Fatalf("expected error when probe failed and user declined save")
	}
	if strings.Contains(err.Error(), "AIzaBadSecretValue1234567890") || strings.Contains(abortOut.String(), "AIzaBadSecretValue1234567890") {
		t.Fatalf("probe failure leaked API key: err=%v out=%s", err, abortOut.String())
	}
	if _, statErr := os.Stat(filepath.Join(abortDir, config.CredentialsFileName)); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("aborted init must not write credentials.yaml")
	}
	if _, statErr := os.Stat(filepath.Join(abortDir, "kais.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("aborted init must not write kais.yaml")
	}
}

func TestRunInteractiveInitDecisionRouterPromptsAndRollback(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")

	// 1. Gemini defaults S1 ON ([Y/n]) and reuses entered GEMINI_API_KEY without extra probe.
	gemDir := t.TempDir()
	var gemOut, gemErr bytes.Buffer
	var probedProfiles []string
	resGem, err := config.RunInteractiveInit(context.Background(), config.InitOptions{
		ConfigDir:    gemDir,
		Stdin:        strings.NewReader("1\n\n\n\n"),
		Stdout:       &gemOut,
		Stderr:       &gemErr,
		ReadPassword: func() ([]byte, error) { return []byte("AIzaGeminiInitPrimary123456"), nil },
		Probe: func(_ context.Context, prof engine.ModelProfile, fb map[string]string) error {
			probedProfiles = append(probedProfiles, prof.Name)
			if fb["GEMINI_API_KEY"] != "AIzaGeminiInitPrimary123456" {
				t.Fatalf("missing GEMINI_API_KEY during probe: %+v", fb)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Gemini init with default-ON S1: %v (stderr=%s)", err, gemErr.String())
	}
	if resGem.RouterProfile == nil || resGem.RouterProfile.Name != "connect-decision" || resGem.RouterProfile.Model != config.DefaultAutoDecisionModel {
		t.Fatalf("unexpected RouterProfile: %+v", resGem.RouterProfile)
	}
	if len(probedProfiles) != 1 || probedProfiles[0] != "connect-gemini" {
		t.Fatalf("expected single probe for reused Gemini key, got %v", probedProfiles)
	}
	loadedGem, err := config.Load(config.LoadOptions{ConfigDir: gemDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load after Gemini init: %v", err)
	}
	if loadedGem.AI.System2Profile != "connect-gemini" || loadedGem.AI.System1Profile != "connect-decision" {
		t.Fatalf("unexpected AI profiles after Gemini init: %+v", loadedGem.AI)
	}

	// 2. Gemini with explicit "n" disables S1.
	gemOffDir := t.TempDir()
	resGemOff, err := config.RunInteractiveInit(context.Background(), config.InitOptions{
		ConfigDir:    gemOffDir,
		Stdin:        strings.NewReader("1\n\nn\n"),
		Stdout:       &bytes.Buffer{},
		Stderr:       &bytes.Buffer{},
		ReadPassword: func() ([]byte, error) { return []byte("AIzaGeminiInitNoRouter12345"), nil },
	})
	if err != nil {
		t.Fatalf("Gemini init with S1 off: %v", err)
	}
	if resGemOff.RouterProfile != nil {
		t.Fatalf("expected nil RouterProfile when declined, got %+v", resGemOff.RouterProfile)
	}

	// 3. Non-Gemini (Anthropic) defaults S1 OFF ([y/N]); enabling with missing GEMINI_API_KEY prompts hidden, probes connect-decision, and saves both.
	anthDir := t.TempDir()
	pwCalls := 0
	var anthProbes []string
	resAnth, err := config.RunInteractiveInit(context.Background(), config.InitOptions{
		ConfigDir: anthDir,
		Stdin:     strings.NewReader("2\n\ny\ngemini-decision-1\n"),
		Stdout:    &bytes.Buffer{},
		Stderr:    &bytes.Buffer{},
		ReadPassword: func() ([]byte, error) {
			pwCalls++
			if pwCalls == 1 {
				return []byte("sk-ant-init-primary-123456"), nil
			}
			return []byte("AIzaDecisionSeparateKey12345"), nil
		},
		Probe: func(_ context.Context, prof engine.ModelProfile, fb map[string]string) error {
			anthProbes = append(anthProbes, prof.Name)
			if prof.Name == "connect-decision" && fb["GEMINI_API_KEY"] != "AIzaDecisionSeparateKey12345" {
				t.Fatalf("connect-decision probe missing separate GEMINI_API_KEY: %+v", fb)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatalf("Anthropic init with S1 enabled: %v", err)
	}
	if resAnth.RouterProfile == nil || resAnth.RouterProfile.Model != "gemini-decision-1" {
		t.Fatalf("unexpected Anthropic RouterProfile: %+v", resAnth.RouterProfile)
	}
	if len(anthProbes) != 2 || anthProbes[0] != "connect-anthropic" || anthProbes[1] != "connect-decision" {
		t.Fatalf("expected probes [connect-anthropic connect-decision], got %v", anthProbes)
	}
	credsAnth, err := config.LoadCredentials(anthDir)
	if err != nil || credsAnth["ANTHROPIC_API_KEY"] != "sk-ant-init-primary-123456" || credsAnth["GEMINI_API_KEY"] != "AIzaDecisionSeparateKey12345" {
		t.Fatalf("saved credentials mismatch: creds=%+v err=%v", credsAnth, err)
	}

	// 4. Rollback of BOTH kais.yaml and credentials.yaml when connect-decision UpsertProfile fails.
	rbDir := t.TempDir()
	priorKais := "apiVersion: kais.io/v1alpha1\npolicy:\n  defaultMode: propose\n"
	priorCreds := "OPENAI_API_KEY: sk-prior-123456\n"
	if err := os.WriteFile(filepath.Join(rbDir, "kais.yaml"), []byte(priorKais), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(rbDir, config.CredentialsFileName), []byte(priorCreds), 0o600); err != nil {
		t.Fatal(err)
	}
	_, rbErr := config.RunInteractiveInit(context.Background(), config.InitOptions{
		ConfigDir:    rbDir,
		Stdin:        strings.NewReader("1\n\ny\nbad\x00model\n"),
		Stdout:       &bytes.Buffer{},
		Stderr:       &bytes.Buffer{},
		ReadPassword: func() ([]byte, error) { return []byte("AIzaRollbackTestKey123456"), nil },
	})
	if rbErr == nil {
		t.Fatalf("expected UpsertProfile failure on NUL-containing router model")
	}
	gotKais, _ := os.ReadFile(filepath.Join(rbDir, "kais.yaml"))
	if string(gotKais) != priorKais {
		t.Fatalf("kais.yaml not rolled back:\ngot:\n%s\nwant:\n%s", string(gotKais), priorKais)
	}
	gotCreds, _ := os.ReadFile(filepath.Join(rbDir, config.CredentialsFileName))
	if string(gotCreds) != priorCreds {
		t.Fatalf("credentials.yaml not rolled back:\ngot:\n%s\nwant:\n%s", string(gotCreds), priorCreds)
	}
}
