package config_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestLoadMissingConfigReturnsSafeDefaults(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	k9sDir := t.TempDir()

	cfg, err := config.Load(config.LoadOptions{
		ConfigDir:    cfgDir,
		K9sConfigDir: k9sDir,
	})
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.APIVersion != config.APIVersionV1Alpha1 {
		t.Errorf("APIVersion = %q, want %q", cfg.APIVersion, config.APIVersionV1Alpha1)
	}
	if cfg.Policy.DefaultMode != engine.PolicyObserve {
		t.Errorf("Policy.DefaultMode = %q, want %q", cfg.Policy.DefaultMode, engine.PolicyObserve)
	}
	if cfg.Redaction.Mode != engine.RedactionSafeProjection {
		t.Errorf("Redaction.Mode = %q, want %q", cfg.Redaction.Mode, engine.RedactionSafeProjection)
	}
	if !cfg.AI.AsyncEnrichment {
		t.Errorf("AI.AsyncEnrichment = false, want true by default")
	}
	if !cfg.K9sFallback.Enabled {
		t.Errorf("K9sFallback.Enabled = false, want true by default")
	}
	entries, err := os.ReadDir(k9sDir)
	if err != nil {
		t.Fatalf("ReadDir(k9sDir): %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("Load() modified k9sDir, found %d entries", len(entries))
	}
}

func TestLoadSchemaValidationRejectsInvalidConfigs(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		yaml      string
		wantField string
	}{
		{
			name: "unknown top-level field",
			yaml: `apiVersion: kais.io/v1alpha1
unknownField: true
`,
			wantField: "unknownField",
		},
		{
			name: "unsupported apiVersion",
			yaml: `apiVersion: kais.io/v99
`,
			wantField: "apiVersion",
		},
		{
			name: "plaintext apiKey rejected",
			yaml: `apiVersion: kais.io/v1alpha1
ai:
  profiles:
    deep:
      provider: gemini
      model: gemini-4-neon
      apiKey: "super-secret-plaintext"
`,
			wantField: "apiKey",
		},
		{
			name: "invalid provider rejected",
			yaml: `apiVersion: kais.io/v1alpha1
ai:
  profiles:
    bad:
      provider: unsupported-cloud
      model: some-model
`,
			wantField: "provider",
		},
		{
			name: "invalid apiKeyEnv format rejected",
			yaml: `apiVersion: kais.io/v1alpha1
ai:
  profiles:
    deep:
      provider: gemini
      model: gemini-4-neon
      apiKeyEnv: lowercase_env
`,
			wantField: "apiKeyEnv",
		},
		{
			name: "invalid custom regex pattern rejected",
			yaml: `apiVersion: kais.io/v1alpha1
redaction:
  customPatterns:
    - "[unclosed-regex"
`,
			wantField: "customPatterns",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfgDir := t.TempDir()
			writeKaisYAML(t, cfgDir, tc.yaml)

			cfg, err := config.Load(config.LoadOptions{
				ConfigDir:    cfgDir,
				K9sConfigDir: t.TempDir(),
			})
			if err == nil {
				t.Fatalf("Load() succeeded with %+v, want ValidationError", cfg)
			}
			var verr *config.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("err = %T (%v), want *config.ValidationError", err, err)
			}
			if !strings.Contains(verr.Error(), tc.wantField) {
				t.Errorf("ValidationError = %q, want substring %q", verr.Error(), tc.wantField)
			}
		})
	}
}

func TestLoadSystem1AndSystem2ProfileReferences(t *testing.T) {
	t.Parallel()

	t.Run("valid S1 gemini-decision-1 and S2 deep profiles resolve", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		writeKaisYAML(t, cfgDir, `apiVersion: kais.io/v1alpha1
ai:
  system1Profile: s1-decision
  system2Profile: deep-neon
  asyncEnrichment: false
  profiles:
    s1-decision:
      provider: gemini-decision
      model: gemini-decision-1
      apiKeyEnv: GEMINI_API_KEY
    deep-neon:
      provider: gemini
      model: gemini-4-neon
      apiKeyEnv: GEMINI_API_KEY
      fallbackProfile: deep-opus
    deep-opus:
      provider: anthropic
      model: claude-opus-5-5
      apiKeyEnv: ANTHROPIC_API_KEY
`)
		cfg, err := config.Load(config.LoadOptions{ConfigDir: cfgDir, K9sConfigDir: t.TempDir()})
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.AI.System1Profile != "s1-decision" {
			t.Errorf("System1Profile = %q, want s1-decision", cfg.AI.System1Profile)
		}
		if cfg.AI.System2Profile != "deep-neon" {
			t.Errorf("System2Profile = %q, want deep-neon", cfg.AI.System2Profile)
		}
		if cfg.AI.AsyncEnrichment {
			t.Errorf("AsyncEnrichment = true, want false when explicitly disabled")
		}
		s1, ok := cfg.AI.Profiles["s1-decision"]
		if !ok || s1.Provider != engine.ProviderGeminiDecision || s1.Model != "gemini-decision-1" || s1.Name != "s1-decision" {
			t.Errorf("unexpected s1 profile: %+v", s1)
		}
	})

	t.Run("dangling system2Profile returns ValidationError", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		writeKaisYAML(t, cfgDir, `apiVersion: kais.io/v1alpha1
ai:
  system1Profile: s1-decision
  system2Profile: missing-deep
  profiles:
    s1-decision:
      provider: gemini-decision
      model: gemini-decision-1
`)
		_, err := config.Load(config.LoadOptions{ConfigDir: cfgDir, K9sConfigDir: t.TempDir()})
		var verr *config.ValidationError
		if !errors.As(err, &verr) {
			t.Fatalf("err = %T (%v), want *config.ValidationError", err, err)
		}
		if !strings.Contains(verr.Field, "ai.system2Profile") {
			t.Errorf("ValidationError.Field = %q, want ai.system2Profile", verr.Field)
		}
	})

	t.Run("dangling fallbackProfile returns ValidationError", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		writeKaisYAML(t, cfgDir, `apiVersion: kais.io/v1alpha1
ai:
  system2Profile: deep
  profiles:
    deep:
      provider: gemini
      model: gemini-4-hydrogen
      fallbackProfile: ghost
`)
		_, err := config.Load(config.LoadOptions{ConfigDir: cfgDir, K9sConfigDir: t.TempDir()})
		var verr *config.ValidationError
		if !errors.As(err, &verr) {
			t.Fatalf("err = %T (%v), want *config.ValidationError", err, err)
		}
		if !strings.Contains(verr.Field, "fallbackProfile") {
			t.Errorf("ValidationError.Field = %q, want fallbackProfile", verr.Field)
		}
	})
}

func TestLoadReadOnlyOverridesPolicyAndContextOverrides(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	writeKaisYAML(t, cfgDir, `apiVersion: kais.io/v1alpha1
policy:
  defaultMode: propose
  contextOverrides:
    dev-cluster: auto-safe
    prod-eu-west: propose
`)

	cfg, err := config.Load(config.LoadOptions{
		ConfigDir:    cfgDir,
		K9sConfigDir: t.TempDir(),
		ReadOnly:     true,
	})
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	if cfg.Policy.DefaultMode != engine.PolicyObserve {
		t.Errorf("DefaultMode = %q, want observe", cfg.Policy.DefaultMode)
	}
	for _, ctxName := range []string{"dev-cluster", "prod-eu-west", "unknown-ctx"} {
		if got := cfg.Policy.ModeForContext(ctxName); got != engine.PolicyObserve {
			t.Errorf("ModeForContext(%q) = %q, want observe under --readonly", ctxName, got)
		}
	}
}

func TestLoadAirgappedMode(t *testing.T) {
	t.Parallel()

	blockedCases := []struct {
		name string
		yaml string
		opts config.LoadOptions
	}{
		{
			name: "public openai baseURL rejected",
			yaml: `apiVersion: kais.io/v1alpha1
airgapped: true
ai:
  profiles:
    pub:
      provider: openai-compat
      model: gpt-custom
      baseURL: https://api.openai.com/v1
`,
		},
		{
			name: "gemini-decision without local baseURL rejected under CLI --airgapped",
			yaml: `apiVersion: kais.io/v1alpha1
ai:
  system1Profile: s1
  profiles:
    s1:
      provider: gemini-decision
      model: gemini-decision-1
`,
			opts: config.LoadOptions{Airgapped: true},
		},
		{
			name: "public IP rejected",
			yaml: `apiVersion: kais.io/v1alpha1
airgapped: true
ai:
  profiles:
    pubip:
      provider: openai-compat
      model: local-llm
      baseURL: http://8.8.8.8:8000/v1
`,
		},
		{
			name: "spoofed suffix rejected",
			yaml: `apiVersion: kais.io/v1alpha1
airgapped: true
ai:
  profiles:
    spoof:
      provider: openai-compat
      model: local-llm
      baseURL: https://vllm.internal.attacker.com/v1
`,
		},
	}

	for _, tc := range blockedCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfgDir := t.TempDir()
			writeKaisYAML(t, cfgDir, tc.yaml)
			opts := tc.opts
			opts.ConfigDir = cfgDir
			opts.K9sConfigDir = t.TempDir()

			_, err := config.Load(opts)
			var aerr *config.AirgappedViolationError
			if !errors.As(err, &aerr) {
				t.Fatalf("err = %T (%v), want *config.AirgappedViolationError", err, err)
			}
			if !strings.Contains(aerr.Error(), "airgapped violation") {
				t.Errorf("AirgappedViolationError.Error() = %q, want prefix", aerr.Error())
			}
		})
	}

	t.Run("localhost, IPv6 loopback, RFC1918, .local, and .internal permitted", func(t *testing.T) {
		t.Parallel()
		cfgDir := t.TempDir()
		writeKaisYAML(t, cfgDir, `apiVersion: kais.io/v1alpha1
airgapped: true
ai:
  system1Profile: local-s1
  system2Profile: vpc-s2
  profiles:
    local-s1:
      provider: openai-compat
      model: ollama/local
      baseURL: http://127.0.0.1:11434/v1
    ipv6-loop:
      provider: openai-compat
      model: ollama/local
      baseURL: http://[::1]:11434/v1
    localhost-named:
      provider: openai-compat
      model: ollama/local
      baseURL: http://localhost:11434/v1
    vpc-s2:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: https://vllm.internal.corp.local/v1
    rfc1918-ip:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: http://10.20.30.40:8000/v1
    internal-host:
      provider: openai-compat
      model: gemma-4-26b-a4b-it
      baseURL: https://llm-gateway.corp.internal/v1
`)
		cfg, err := config.Load(config.LoadOptions{ConfigDir: cfgDir, K9sConfigDir: t.TempDir()})
		if err != nil {
			t.Fatalf("Load() unexpected error for valid airgapped endpoints: %v", err)
		}
		if !cfg.Airgapped {
			t.Errorf("cfg.Airgapped = false, want true")
		}
	})
}

func TestLoadReadOnlyK9sFallbackDiscoveryDoesNotMutateMtimes(t *testing.T) {
	t.Parallel()

	cfgDir := t.TempDir()
	k9sDir := t.TempDir()

	skinsDir := filepath.Join(k9sDir, "skins")
	if err := os.Mkdir(skinsDir, 0o755); err != nil {
		t.Fatalf("mkdir skins: %v", err)
	}
	pluginsPath := filepath.Join(k9sDir, "plugins.yaml")
	aliasesPath := filepath.Join(k9sDir, "aliases.yaml")
	for _, p := range []string{pluginsPath, aliasesPath} {
		if err := os.WriteFile(p, []byte("items: []\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}

	past := time.Date(2025, 1, 15, 10, 0, 0, 0, time.UTC)
	for _, p := range []string{pluginsPath, aliasesPath, skinsDir, k9sDir} {
		if err := os.Chtimes(p, past, past); err != nil {
			t.Fatalf("chtimes %s: %v", p, err)
		}
	}

	cfg, err := config.Load(config.LoadOptions{
		ConfigDir:    cfgDir,
		K9sConfigDir: k9sDir,
	})
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}

	if cfg.Fallback.K9sDir != k9sDir {
		t.Errorf("Fallback.K9sDir = %q, want %q", cfg.Fallback.K9sDir, k9sDir)
	}
	if cfg.Fallback.SkinsDir != skinsDir {
		t.Errorf("Fallback.SkinsDir = %q, want %q", cfg.Fallback.SkinsDir, skinsDir)
	}
	if cfg.Fallback.PluginsFile != pluginsPath {
		t.Errorf("Fallback.PluginsFile = %q, want %q", cfg.Fallback.PluginsFile, pluginsPath)
	}
	if cfg.Fallback.AliasesFile != aliasesPath {
		t.Errorf("Fallback.AliasesFile = %q, want %q", cfg.Fallback.AliasesFile, aliasesPath)
	}
	if cfg.Fallback.ViewsFile != "" || cfg.Fallback.JumpsFile != "" {
		t.Errorf("unexpected non-existent fallback files populated: %+v", cfg.Fallback)
	}

	for _, p := range []string{pluginsPath, aliasesPath, skinsDir, k9sDir} {
		info, statErr := os.Stat(p)
		if statErr != nil {
			t.Fatalf("stat %s: %v", p, statErr)
		}
		if !info.ModTime().Equal(past) {
			t.Errorf("%s mtime changed from %v to %v", p, past, info.ModTime())
		}
	}
}

func TestLoadEnvDirResolution(t *testing.T) {
	cfgDir := t.TempDir()
	k9sDir := t.TempDir()
	viewsPath := filepath.Join(k9sDir, "views.yaml")
	jumpsPath := filepath.Join(k9sDir, "jumps.yaml")
	for _, p := range []string{viewsPath, jumpsPath} {
		if err := os.WriteFile(p, []byte("{}\n"), 0o600); err != nil {
			t.Fatalf("write %s: %v", p, err)
		}
	}
	writeKaisYAML(t, cfgDir, `apiVersion: kais.io/v1alpha1
redaction:
  mode: deep-scrubbed
  allowDeepContext: true
  customPatterns:
    - "(?i)internal-token-[a-z0-9]+"
`)
	t.Setenv("KAIS_CONFIG_DIR", cfgDir)
	t.Setenv("K9S_CONFIG_DIR", k9sDir)

	cfg, err := config.Load(config.LoadOptions{})
	if err != nil {
		t.Fatalf("Load() via env vars failed: %v", err)
	}
	if cfg.Redaction.Mode != engine.RedactionDeepScrubbed || !cfg.Redaction.AllowDeepContext {
		t.Errorf("unexpected redaction config: %+v", cfg.Redaction)
	}
	if cfg.Fallback.ViewsFile != viewsPath || cfg.Fallback.JumpsFile != jumpsPath {
		t.Errorf("unexpected fallback views/jumps: %+v", cfg.Fallback)
	}
}

func writeKaisYAML(t *testing.T, dir, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "kais.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write kais.yaml: %v", err)
	}
}

func TestLoadGoogleSearchAndMCPDefaultsOverridesAndAirgap(t *testing.T) {
	t.Parallel()

	// 1. Default values when fields are omitted.
	cfgDir := t.TempDir()
	cfg, err := config.Load(config.LoadOptions{ConfigDir: cfgDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load() defaults failed: %v", err)
	}
	if !cfg.AI.GoogleSearch {
		t.Errorf("cfg.AI.GoogleSearch = false, want true by default")
	}
	if !cfg.MCP.DeveloperKnowledge.Enabled {
		t.Errorf("cfg.MCP.DeveloperKnowledge.Enabled = false, want true by default")
	}
	if cfg.MCP.DeveloperKnowledge.Endpoint != config.DefaultDeveloperKnowledgeMCPEndpoint {
		t.Errorf("DeveloperKnowledge.Endpoint = %q, want %q", cfg.MCP.DeveloperKnowledge.Endpoint, config.DefaultDeveloperKnowledgeMCPEndpoint)
	}
	if cfg.MCP.DeveloperKnowledge.APIKeyEnv != config.DefaultDeveloperKnowledgeAPIKeyEnv {
		t.Errorf("DeveloperKnowledge.APIKeyEnv = %q, want %q", cfg.MCP.DeveloperKnowledge.APIKeyEnv, config.DefaultDeveloperKnowledgeAPIKeyEnv)
	}

	// 2. Explicit overrides & custom MCP servers.
	ovDir := t.TempDir()
	writeKaisYAML(t, ovDir, `apiVersion: kais.io/v1alpha1
ai:
  googleSearch: false
mcp:
  developerKnowledge:
    enabled: false
    endpoint: https://developerknowledge.googleapis.com/mcp
    apiKeyEnv: CUSTOM_DEVKNOWLEDGE_KEY
  servers:
    - name: gcp-docs-local
      url: http://127.0.0.1:9090/mcp
      apiKeyEnv: LOCAL_MCP_KEY
      apiKeyHeader: X-Custom-Key
      bearerTokenEnv: LOCAL_MCP_BEARER
      headers:
        X-Scope: gke
    - name: writable-local
      url: http://localhost:9091/mcp
      readOnly: false
`)
	ovCfg, err := config.Load(config.LoadOptions{ConfigDir: ovDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load() overrides failed: %v", err)
	}
	if ovCfg.AI.GoogleSearch {
		t.Errorf("expected AI.GoogleSearch = false when overridden")
	}
	if ovCfg.MCP.DeveloperKnowledge.Enabled || ovCfg.MCP.DeveloperKnowledge.APIKeyEnv != "CUSTOM_DEVKNOWLEDGE_KEY" {
		t.Errorf("unexpected DeveloperKnowledge override: %+v", ovCfg.MCP.DeveloperKnowledge)
	}
	if len(ovCfg.MCP.Servers) != 2 {
		t.Fatalf("len(MCP.Servers) = %d, want 2", len(ovCfg.MCP.Servers))
	}
	if !ovCfg.MCP.Servers[0].ReadOnly || ovCfg.MCP.Servers[0].APIKeyHeader != "X-Custom-Key" || ovCfg.MCP.Servers[0].Headers["X-Scope"] != "gke" {
		t.Errorf("unexpected MCP.Servers[0]: %+v", ovCfg.MCP.Servers[0])
	}
	if ovCfg.MCP.Servers[1].ReadOnly {
		t.Errorf("expected MCP.Servers[1].ReadOnly = false when explicitly overridden")
	}

	// 3. Airgapped mode allows default developerKnowledge (disabled at runtime) + loopback mcp.servers,
	//    while rejecting explicit non-local mcp.servers URLs.
	airOKDir := t.TempDir()
	writeKaisYAML(t, airOKDir, `apiVersion: kais.io/v1alpha1
airgapped: true
mcp:
  servers:
    - name: loopback
      url: http://127.0.0.1:9090/mcp
`)
	if _, err := config.Load(config.LoadOptions{ConfigDir: airOKDir, K9sConfigDir: t.TempDir()}); err != nil {
		t.Fatalf("airgapped loopback MCP should load cleanly: %v", err)
	}

	airBadDir := t.TempDir()
	writeKaisYAML(t, airBadDir, `apiVersion: kais.io/v1alpha1
airgapped: true
mcp:
  servers:
    - name: external
      url: https://mcp.attacker.example/mcp
`)
	_, airErr := config.Load(config.LoadOptions{ConfigDir: airBadDir, K9sConfigDir: t.TempDir()})
	var aerr *config.AirgappedViolationError
	if !errors.As(airErr, &aerr) {
		t.Fatalf("expected AirgappedViolationError for external mcp.servers, got %T (%v)", airErr, airErr)
	}

	// 4. Schema rejects invalid apiKeyEnv pattern on developerKnowledge.
	badEnvDir := t.TempDir()
	writeKaisYAML(t, badEnvDir, `apiVersion: kais.io/v1alpha1
mcp:
  developerKnowledge:
    apiKeyEnv: bad-key-literal
`)
	_, schemaErr := config.Load(config.LoadOptions{ConfigDir: badEnvDir, K9sConfigDir: t.TempDir()})
	var verr *config.ValidationError
	if !errors.As(schemaErr, &verr) {
		t.Fatalf("expected ValidationError for invalid mcp apiKeyEnv, got %T (%v)", schemaErr, schemaErr)
	}
}
