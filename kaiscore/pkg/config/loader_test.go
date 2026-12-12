package config_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	if err := os.Mkdir(skinsDir, 0o750); err != nil {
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
	if len(ovCfg.MCP.Servers) != 1 {
		t.Fatalf("len(MCP.Servers) = %d, want 1", len(ovCfg.MCP.Servers))
	}
	if !ovCfg.MCP.Servers[0].ReadOnly || ovCfg.MCP.Servers[0].APIKeyHeader != "X-Custom-Key" || ovCfg.MCP.Servers[0].Headers["X-Scope"] != "gke" {
		t.Errorf("unexpected MCP.Servers[0]: %+v", ovCfg.MCP.Servers[0])
	}

	// 2b. readOnly: false must fail closed with *config.ValidationError.
	mutDir := t.TempDir()
	writeKaisYAML(t, mutDir, `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: writable-local
      url: http://localhost:9091/mcp
      readOnly: false
`)
	_, mutErr := config.Load(config.LoadOptions{ConfigDir: mutDir, K9sConfigDir: t.TempDir()})
	var mutVErr *config.ValidationError
	if !errors.As(mutErr, &mutVErr) {
		t.Fatalf("expected ValidationError for readOnly: false, got %T (%v)", mutErr, mutErr)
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

func TestConfigLoadMCPTransportSchemaHeadersMetadataAndURLSanitization(t *testing.T) {
	t.Parallel()

	// 1. Valid HTTP presets + stdio server + airgapped=true with local HTTP and stdio.
	okDir := t.TempDir()
	writeKaisYAML(t, okDir, `apiVersion: kais.io/v1alpha1
airgapped: true
mcp:
  servers:
    - name: pd-ops
      preset: pagerduty
      url: http://127.0.0.1:9090/mcp
      apiKeyEnv: PD_API_TOKEN
    - name: prom-http
      preset: prometheus
      url: http://127.0.0.1:9091/mcp
      apiKeyEnv: PROM_TOKEN
      timeoutSeconds: 45
    - name: loki-custom-hdr
      preset: loki
      url: http://localhost:9092/mcp
      apiKeyEnv: LOKI_TOKEN
      apiKeyHeader: x-loki-key
    - name: argocd-empty-prefix
      preset: argocd
      url: http://10.0.0.5:8080/mcp
      apiKeyEnv: ARGO_TOKEN
      authPrefix: ""
    - name: custom-def
      url: http://127.0.0.1:9093/mcp
      apiKeyEnv: CUSTOM_TOKEN
    - name: prom-stdio
      preset: prometheus
      transport: stdio
      command: /usr/local/bin/prometheus-mcp
      args: ["--readonly", "--url", "http://127.0.0.1:9090"]
      envFrom: ["PROMETHEUS_URL", "PROMETHEUS_TOKEN"]
`)
	cfg, err := config.Load(config.LoadOptions{ConfigDir: okDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load() valid MCP presets + stdio failed: %v", err)
	}
	if len(cfg.MCP.Servers) != 6 {
		t.Fatalf("len(Servers) = %d, want 6", len(cfg.MCP.Servers))
	}
	pd := cfg.MCP.Servers[0]
	if pd.Transport != config.MCPTransportHTTP || pd.Preset != config.MCPPresetPagerDuty || !pd.ReadOnly ||
		pd.APIKeyHeader != "Authorization" || pd.AuthPrefix != "Token token=" || pd.TimeoutSeconds != config.DefaultMCPTimeoutSeconds {
		t.Errorf("pagerduty preset defaults wrong: %+v", pd)
	}
	promHTTP := cfg.MCP.Servers[1]
	if promHTTP.APIKeyHeader != "Authorization" || promHTTP.AuthPrefix != "Bearer " || promHTTP.TimeoutSeconds != 45 {
		t.Errorf("prometheus preset defaults wrong: %+v", promHTTP)
	}
	loki := cfg.MCP.Servers[2]
	if loki.APIKeyHeader != "X-Loki-Key" || loki.AuthPrefix != "" {
		t.Errorf("overridden apiKeyHeader must suppress preset authPrefix: %+v", loki)
	}
	argo := cfg.MCP.Servers[3]
	if argo.APIKeyHeader != "Authorization" || argo.AuthPrefix != "" {
		t.Errorf("explicit empty authPrefix must suppress preset authPrefix: %+v", argo)
	}
	customSrv := cfg.MCP.Servers[4]
	if customSrv.Preset != config.MCPPresetCustom || customSrv.APIKeyHeader != "X-Goog-Api-Key" || customSrv.AuthPrefix != "" {
		t.Errorf("custom preset defaults wrong: %+v", customSrv)
	}
	promStdio := cfg.MCP.Servers[5]
	if promStdio.Transport != config.MCPTransportStdio || promStdio.Command != "/usr/local/bin/prometheus-mcp" ||
		len(promStdio.Args) != 3 || len(promStdio.EnvFrom) != 2 || promStdio.TimeoutSeconds != config.DefaultMCPTimeoutSeconds {
		t.Errorf("stdio server wrong: %+v", promStdio)
	}

	// 2. Helper invariants: SanitizeMCPIdentifier, IsCloudMetadataHost, IsAllowedAirgappedHost.
	if got := config.SanitizeMCPIdentifier("  Prom__Main/v1  "); got != "prom_main_v1" {
		t.Errorf("SanitizeMCPIdentifier = %q, want prom_main_v1", got)
	}
	if got := config.SanitizeMCPIdentifier("___"); got != "" {
		t.Errorf("SanitizeMCPIdentifier(___) = %q, want empty", got)
	}
	for _, metaHost := range []string{"metadata.google.internal", "METADATA.GOOG.", "169.254.169.254", "fe80::1", "fd00:ec2::254", "::ffff:169.254.169.254"} {
		if !config.IsCloudMetadataHost(metaHost) {
			t.Errorf("IsCloudMetadataHost(%q) = false, want true", metaHost)
		}
		if config.IsAllowedAirgappedHost(metaHost) {
			t.Errorf("IsAllowedAirgappedHost(%q) = true, want false", metaHost)
		}
	}
	for _, badAirHost := range []string{"", ".internal", "..internal", ".local", "mcp.public.example"} {
		if config.IsAllowedAirgappedHost(badAirHost) {
			t.Errorf("IsAllowedAirgappedHost(%q) = true, want false", badAirHost)
		}
	}
	for _, okAirHost := range []string{"localhost", "127.0.0.1", "::1", "10.1.2.3", "prom.corp.internal", "loki.mesh.local"} {
		if !config.IsAllowedAirgappedHost(okAirHost) {
			t.Errorf("IsAllowedAirgappedHost(%q) = false, want true", okAirHost)
		}
	}

	// 3. Fail-closed schema & semantic rejections.
	validationCases := []struct {
		name        string
		yaml        string
		wantField   string
		mustNotLeak []string
	}{
		{
			name: "http missing url",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: no-url
`,
			wantField: "url",
		},
		{
			name: "stdio missing command",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: no-cmd
      transport: stdio
`,
			wantField: "command",
		},
		{
			name: "stdio whitespace-only command",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: ws-cmd
      transport: stdio
      command: "   "
`,
			wantField: "command",
		},
		{
			name: "stdio rejects mixed http url via Draft-07 properties:false",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: mixed-stdio
      transport: stdio
      command: /bin/true
      url: http://127.0.0.1:9090/mcp
`,
			wantField: "url",
		},
		{
			name: "stdio rejects mixed headers via Draft-07 properties:false",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: mixed-stdio-hdr
      transport: stdio
      command: /bin/true
      headers:
        X-Test: "1"
`,
			wantField: "headers",
		},
		{
			name: "http rejects mixed command via Draft-07 properties:false",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: mixed-http
      url: http://127.0.0.1:9090/mcp
      command: /bin/true
`,
			wantField: "command",
		},
		{
			name: "http rejects mixed envFrom via Draft-07 properties:false",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: mixed-http-env
      url: http://127.0.0.1:9090/mcp
      envFrom: ["PROM_URL"]
`,
			wantField: "envFrom",
		},
		{
			name: "http non-http scheme rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: bad-scheme
      url: ftp://127.0.0.1/mcp
`,
			wantField: "url",
		},
		{
			name: "http embedded userinfo rejected without leaking secret",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: userinfo-url
      url: https://alice:super_secret_pw@mcp.example.com/v1?api_key=leak_query_99
`,
			wantField:   "url",
			mustNotLeak: []string{"super_secret_pw", "leak_query_99"},
		},
		{
			name: "malformed URI format error sanitized in toValidationError",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: malformed-uri
      url: "https://bob:format_secret_pw@mcp.example.com/v1?token=format_query_leak bad space"
`,
			wantField:   "url",
			mustNotLeak: []string{"format_secret_pw", "format_query_leak"},
		},
		{
			name: "cloud metadata endpoint rejected even when airgapped=false",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: gcp-meta
      url: http://metadata.google.internal/computeMetadata/v1
`,
			wantField: "url",
		},
		{
			name: "aws ipv6 metadata endpoint rejected even when airgapped=false",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: aws-meta
      url: http://[fd00:ec2::254]/latest/meta-data
`,
			wantField: "url",
		},
		{
			name: "developerKnowledge overridden endpoint rejects userinfo",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  developerKnowledge:
    endpoint: https://u:dk_secret_pw@developerknowledge.googleapis.com/mcp?k=dk_q_leak
`,
			wantField:   "developerKnowledge.endpoint",
			mustNotLeak: []string{"dk_secret_pw", "dk_q_leak"},
		},
		{
			name: "developerKnowledge overridden endpoint rejects metadata host",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  developerKnowledge:
    endpoint: http://169.254.169.254/latest/meta-data
`,
			wantField: "developerKnowledge.endpoint",
		},
		{
			name: "developerKnowledge overridden endpoint rejects non-http scheme",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  developerKnowledge:
    endpoint: ftp://developerknowledge.googleapis.com/mcp
`,
			wantField: "developerKnowledge.endpoint",
		},
		{
			name: "stdio arg with LF rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: bad-arg
      transport: stdio
      command: /bin/echo
      args: ["ok", "bad\nline"]
`,
			wantField: "args",
		},
		{
			name: "stdio command with NUL rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: bad-cmd-nul
      transport: stdio
      command: "/bin/echo\x00evil"
`,
			wantField: "command",
		},
		{
			name: "reserved name devknowledge rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: DevKnowledge
      url: http://127.0.0.1:9090/mcp
`,
			wantField: "name",
		},
		{
			name: "empty sanitized name rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: "___"
      url: http://127.0.0.1:9090/mcp
`,
			wantField: "name",
		},
		{
			name: "duplicate sanitized names rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: "Prom__Main"
      url: http://127.0.0.1:9090/mcp
    - name: "prom_main"
      url: http://127.0.0.1:9091/mcp
`,
			wantField: "name",
		},
		{
			name: "CRLF in header value rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: crlf-hdr
      url: http://127.0.0.1:9090/mcp
      headers:
        X-Trace: "ok\r\nX-Injected: evil"
`,
			wantField: "headers",
		},
		{
			name: "CRLF in authPrefix rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: crlf-prefix
      url: http://127.0.0.1:9090/mcp
      apiKeyEnv: MY_TOKEN
      authPrefix: "Bearer\r\n"
`,
			wantField: "authPrefix",
		},
		{
			name: "forbidden protocol header MCP-Session-Id rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: proto-hdr
      url: http://127.0.0.1:9090/mcp
      headers:
        mcp-session-id: forged
`,
			wantField: "headers",
		},
		{
			name: "forbidden framing header Host rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: host-hdr
      url: http://127.0.0.1:9090/mcp
      headers:
        Host: evil.example
`,
			wantField: "headers",
		},
		{
			name: "case-insensitive collision between headers and bearerTokenEnv rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: hdr-collide
      url: http://127.0.0.1:9090/mcp
      bearerTokenEnv: MY_BEARER
      headers:
        authorization: "Bearer static"
`,
			wantField: "bearerTokenEnv",
		},
		{
			name: "collision between preset Authorization apiKeyEnv and bearerTokenEnv rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: preset-collide
      preset: prometheus
      url: http://127.0.0.1:9090/mcp
      apiKeyEnv: PROM_KEY
      bearerTokenEnv: PROM_BEARER
`,
			wantField: "bearerTokenEnv",
		},
		{
			name: "timeoutSeconds above 60 rejected",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: slow-srv
      url: http://127.0.0.1:9090/mcp
      timeoutSeconds: 61
`,
			wantField: "timeoutSeconds",
		},
	}

	for _, tc := range validationCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeKaisYAML(t, dir, tc.yaml)
			_, err := config.Load(config.LoadOptions{ConfigDir: dir, K9sConfigDir: t.TempDir()})
			var verr *config.ValidationError
			if !errors.As(err, &verr) {
				t.Fatalf("err = %T (%v), want *config.ValidationError", err, err)
			}
			if !strings.Contains(verr.Error(), tc.wantField) {
				t.Errorf("ValidationError = %q, want substring %q", verr.Error(), tc.wantField)
			}
			for _, secret := range tc.mustNotLeak {
				if strings.Contains(verr.Error(), secret) {
					t.Errorf("ValidationError leaked secret %q: %s", secret, verr.Error())
				}
			}
		})
	}

	// 4. Airgapped rejections on bare .internal and public MCP endpoints.
	for _, badURL := range []string{"http://.internal/mcp", "https://mcp.public.example/mcp"} {
		t.Run("airgapped rejects "+badURL, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeKaisYAML(t, dir, "apiVersion: kais.io/v1alpha1\nairgapped: true\nmcp:\n  servers:\n    - name: bad-air\n      url: "+badURL+"\n")
			_, err := config.Load(config.LoadOptions{ConfigDir: dir, K9sConfigDir: t.TempDir()})
			var aerr *config.AirgappedViolationError
			if !errors.As(err, &aerr) {
				t.Fatalf("err = %T (%v), want *config.AirgappedViolationError", err, err)
			}
		})
	}
}

func TestConfigMCPCredentialDenylistAcrossBothTransports(t *testing.T) {
	t.Parallel()

	forbidden := []string{
		"KUBECONFIG", "kubeconfig", "KUBE_TOKEN", "KUBERNETES_SERVICE_HOST",
		"AWS_SECRET_ACCESS_KEY", "GOOGLE_APPLICATION_CREDENTIALS", "GOOGLE_CLOUD_PROJECT",
		"GOOGLE_OAUTH_ACCESS_TOKEN", "GOOGLE_CREDENTIALS", "GOOGLE_IMPERSONATE_SERVICE_ACCOUNT",
		"GOOGLE_AUTH_TOKEN", "CLOUDSDK_AUTH_ACCESS_TOKEN", "GCLOUD_TOKEN", "GCP_KEY",
		"AZURE_CLIENT_SECRET", "ARM_CLIENT_SECRET", "VAULT_TOKEN", "MSI_SECRET",
		"IDENTITY_HEADER", "DOCKER_AUTH_CONFIG", "GEMINI_API_KEY", "GOOGLE_API_KEY",
		"GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY", "DEVELOPERKNOWLEDGE_API_KEY", "ANTHROPIC_API_KEY", "OPENAI_API_KEY",
		"KAIS_API_TOKEN", "SSH_AUTH_SOCK", "SSH_AGENT_PID", "GPG_AGENT_INFO",
		"LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "BASH_ENV", "BASH_FUNC_foo", "ENV",
		"ZDOTDIR", "PROMPT_COMMAND", "IFS", "NODE_OPTIONS", "NODE_PATH",
		"PYTHONPATH", "PYTHONSTARTUP", "PYTHONHOME", "PYTHONUSERBASE",
		"PERL5OPT", "PERL5LIB", "RUBYOPT", "RUBYLIB",
		"JAVA_TOOL_OPTIONS", "_JAVA_OPTIONS", "JDK_JAVA_OPTIONS",
		"DOTNET_STARTUP_HOOKS", "CORECLR_PROFILER", "CORECLR_PROFILER_PATH",
		"GOFLAGS", "GOPATH", "GIT_SSH", "GIT_SSH_COMMAND", "GIT_EXEC_PATH",
		"GIT_CONFIG_PARAMETERS", "OPENSSL_CONF", "OPENSSL_ENGINES", "GCONV_PATH",
	}
	for _, envVar := range forbidden {
		if !config.IsForbiddenMCPEnvVar(envVar) {
			t.Errorf("IsForbiddenMCPEnvVar(%q) = false, want true", envVar)
		}
	}
	for _, allowed := range []string{"PROMETHEUS_URL", "PROMETHEUS_TOKEN", "LOKI_API_KEY", "PAGERDUTY_TOKEN", "LOG_LEVEL", "HOME"} {
		if config.IsForbiddenMCPEnvVar(allowed) {
			t.Errorf("IsForbiddenMCPEnvVar(%q) = true, want false", allowed)
		}
	}

	cases := []struct {
		name      string
		yaml      string
		wantField string
	}{
		{
			name: "stdio envFrom blocks KUBECONFIG",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: s-kube
      transport: stdio
      command: /bin/true
      envFrom: ["KUBECONFIG"]
`,
			wantField: "envFrom",
		},
		{
			name: "stdio envFrom blocks LD_PRELOAD",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: s-ld
      transport: stdio
      command: /bin/true
      envFrom: ["LD_PRELOAD"]
`,
			wantField: "envFrom",
		},
		{
			name: "stdio envFrom blocks configured ai profile apiKeyEnv",
			yaml: `apiVersion: kais.io/v1alpha1
ai:
  profiles:
    deep:
      provider: gemini
      model: gemini-3-flash
      apiKeyEnv: CUSTOM_TEAM_LLM_KEY
mcp:
  servers:
    - name: s-llm
      transport: stdio
      command: /bin/true
      envFrom: ["CUSTOM_TEAM_LLM_KEY"]
`,
			wantField: "envFrom",
		},
		{
			name: "stdio envFrom blocks configured developerKnowledge apiKeyEnv",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  developerKnowledge:
    apiKeyEnv: CUSTOM_DK_SECRET
  servers:
    - name: s-dk
      transport: stdio
      command: /bin/true
      envFrom: ["CUSTOM_DK_SECRET"]
`,
			wantField: "envFrom",
		},
		{
			name: "http apiKeyEnv blocks GEMINI_API_KEY",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: h-gem
      url: http://127.0.0.1:9090/mcp
      apiKeyEnv: GEMINI_API_KEY
`,
			wantField: "apiKeyEnv",
		},
		{
			name: "http bearerTokenEnv blocks AWS_SECRET_ACCESS_KEY",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: h-aws
      url: http://127.0.0.1:9090/mcp
      bearerTokenEnv: AWS_SECRET_ACCESS_KEY
`,
			wantField: "bearerTokenEnv",
		},
		{
			name: "http apiKeyEnv blocks configured ai profile apiKeyEnv",
			yaml: `apiVersion: kais.io/v1alpha1
ai:
  profiles:
    deep:
      provider: anthropic
      model: claude-opus-5
      apiKeyEnv: TEAM_CLAUDE_KEY
mcp:
  servers:
    - name: h-llm
      url: http://127.0.0.1:9090/mcp
      apiKeyEnv: TEAM_CLAUDE_KEY
`,
			wantField: "apiKeyEnv",
		},
		{
			name: "http bearerTokenEnv blocks configured developerKnowledge apiKeyEnv",
			yaml: `apiVersion: kais.io/v1alpha1
mcp:
  developerKnowledge:
    apiKeyEnv: CUSTOM_DK_SECRET
  servers:
    - name: h-dk
      url: http://127.0.0.1:9090/mcp
      bearerTokenEnv: CUSTOM_DK_SECRET
`,
			wantField: "bearerTokenEnv",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeKaisYAML(t, dir, tc.yaml)
			_, err := config.Load(config.LoadOptions{ConfigDir: dir, K9sConfigDir: t.TempDir()})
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

func TestLoadUIMouseAndInvalidAirgapURLSanitization(t *testing.T) {
	t.Parallel()

	// 1. Default ui.mouse is true when config is absent or ui block is omitted.
	missingCfg, err := config.Load(config.LoadOptions{ConfigDir: t.TempDir(), K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load() missing config failed: %v", err)
	}
	if !missingCfg.UI.Mouse {
		t.Errorf("default UI.Mouse = false, want true")
	}

	omittedDir := t.TempDir()
	writeKaisYAML(t, omittedDir, "apiVersion: kais.io/v1alpha1\n")
	omittedCfg, err := config.Load(config.LoadOptions{ConfigDir: omittedDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load() omitted ui failed: %v", err)
	}
	if !omittedCfg.UI.Mouse {
		t.Errorf("omitted UI.Mouse = false, want true")
	}

	// 2. Explicit ui.mouse: false and ui.mouse: true both decode cleanly.
	falseDir := t.TempDir()
	writeKaisYAML(t, falseDir, "apiVersion: kais.io/v1alpha1\nui:\n  mouse: false\n")
	falseCfg, err := config.Load(config.LoadOptions{ConfigDir: falseDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load() ui.mouse=false failed: %v", err)
	}
	if falseCfg.UI.Mouse {
		t.Errorf("UI.Mouse = true, want false")
	}

	trueDir := t.TempDir()
	writeKaisYAML(t, trueDir, "apiVersion: kais.io/v1alpha1\nui:\n  mouse: true\n")
	trueCfg, err := config.Load(config.LoadOptions{ConfigDir: trueDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load() ui.mouse=true failed: %v", err)
	}
	if !trueCfg.UI.Mouse {
		t.Errorf("UI.Mouse = false, want true")
	}

	// 3. Unknown ui.* fields and non-bool ui.mouse fail schema validation.
	for _, tc := range []struct {
		name      string
		yaml      string
		wantField string
	}{
		{
			name:      "unknown ui field",
			yaml:      "apiVersion: kais.io/v1alpha1\nui:\n  extraToggle: true\n",
			wantField: "extraToggle",
		},
		{
			name:      "non-bool ui.mouse",
			yaml:      "apiVersion: kais.io/v1alpha1\nui:\n  mouse: \"yes\"\n",
			wantField: "mouse",
		},
	} {
		dir := t.TempDir()
		writeKaisYAML(t, dir, tc.yaml)
		_, err := config.Load(config.LoadOptions{ConfigDir: dir, K9sConfigDir: t.TempDir()})
		var verr *config.ValidationError
		if !errors.As(err, &verr) {
			t.Fatalf("%s: err = %T (%v), want *config.ValidationError", tc.name, err, err)
		}
		if !strings.Contains(verr.Error(), tc.wantField) {
			t.Errorf("%s: ValidationError = %q, want substring %q", tc.name, verr.Error(), tc.wantField)
		}
	}

	// 4. Invalid-hostname airgap baseURL and fragment-bearing URLs must sanitize credentials, queries, and fragments.
	for _, tc := range []struct {
		name    string
		baseURL string
	}{
		{
			name:    "empty host baseURL strips userinfo query and fragment",
			baseURL: "http://alice:pw_secret_1@/v1?api_key=query_secret_1#frag_secret_1",
		},
		{ //nolint:gosec // synthetic credential URL fixture for redaction test
			name:    "public host baseURL strips userinfo query and fragment",
			baseURL: "https://bob:pw_secret_2@api.openai.com/v1?token=query_secret_2#frag_secret_2",
		},
	} {
		dir := t.TempDir()
		writeKaisYAML(t, dir, "apiVersion: kais.io/v1alpha1\nairgapped: true\nai:\n  profiles:\n    bad:\n      provider: openai-compat\n      model: m\n      baseURL: "+tc.baseURL+"\n")
		_, err := config.Load(config.LoadOptions{ConfigDir: dir, K9sConfigDir: t.TempDir()})
		var aerr *config.AirgappedViolationError
		if !errors.As(err, &aerr) {
			t.Fatalf("%s: err = %T (%v), want *config.AirgappedViolationError", tc.name, err, err)
		}
		for _, leak := range []string{"pw_secret", "query_secret", "frag_secret"} {
			if strings.Contains(aerr.Error(), leak) || strings.Contains(aerr.Endpoint, leak) {
				t.Errorf("%s: airgap error leaked %q: %v", tc.name, leak, aerr)
			}
		}
	}
}

func TestConfigMCPPresetHubbleHTTPAndStdio(t *testing.T) {
	t.Parallel()

	if config.MCPPresetHubble != "hubble" {
		t.Fatalf("MCPPresetHubble = %q, want hubble", config.MCPPresetHubble)
	}

	// 1. Valid HTTP and stdio Hubble presets under airgapped=true.
	dir := t.TempDir()
	writeKaisYAML(t, dir, `apiVersion: kais.io/v1alpha1
airgapped: true
mcp:
  servers:
    - name: hubble-http
      preset: hubble
      url: http://127.0.0.1:4245/mcp
      apiKeyEnv: HUBBLE_MCP_TOKEN
    - name: hubble-cli
      preset: hubble
      transport: stdio
      command: hubble
      args: ["observe", "-o", "json"]
      envFrom: ["HUBBLE_SERVER"]
`)
	cfg, err := config.Load(config.LoadOptions{ConfigDir: dir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load valid Hubble presets failed: %v", err)
	}
	if len(cfg.MCP.Servers) != 2 {
		t.Fatalf("servers len = %d, want 2", len(cfg.MCP.Servers))
	}
	h0 := cfg.MCP.Servers[0]
	if h0.Preset != config.MCPPresetHubble || h0.APIKeyHeader != "Authorization" || h0.AuthPrefix != "Bearer " || !h0.ReadOnly {
		t.Errorf("http hubble preset defaults = %+v", h0)
	}
	h1 := cfg.MCP.Servers[1]
	if h1.Preset != config.MCPPresetHubble || h1.Transport != config.MCPTransportStdio || h1.Command != "hubble" || !h1.ReadOnly {
		t.Errorf("stdio hubble preset = %+v", h1)
	}

	// 2. Public HTTP Hubble endpoint fails closed under airgapped=true; KUBECONFIG blocked in envFrom.
	badAirDir := t.TempDir()
	writeKaisYAML(t, badAirDir, `apiVersion: kais.io/v1alpha1
airgapped: true
mcp:
  servers:
    - name: hubble-pub
      preset: hubble
      url: https://hubble.public.example/mcp
`)
	_, err = config.Load(config.LoadOptions{ConfigDir: badAirDir, K9sConfigDir: t.TempDir()})
	var aerr *config.AirgappedViolationError
	if !errors.As(err, &aerr) {
		t.Fatalf("airgap public hubble err = %T (%v), want *config.AirgappedViolationError", err, err)
	}

	badEnvDir := t.TempDir()
	writeKaisYAML(t, badEnvDir, `apiVersion: kais.io/v1alpha1
mcp:
  servers:
    - name: hubble-kube
      preset: hubble
      transport: stdio
      command: hubble
      envFrom: ["KUBECONFIG"]
`)
	_, err = config.Load(config.LoadOptions{ConfigDir: badEnvDir, K9sConfigDir: t.TempDir()})
	var verr *config.ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("forbidden envFrom err = %T (%v), want *config.ValidationError", err, err)
	}
}

func TestAutoBootstrapRespectsAirgapAndExternalEgressIsolation(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")

	emptyDir := t.TempDir()
	k9sDir := t.TempDir()

	// 1. Default AutoBootstrap=false remains pure even when GEMINI_API_KEY is exported.
	t.Setenv("GEMINI_API_KEY", "test-gem-key")
	cfgPure, err := config.Load(config.LoadOptions{ConfigDir: emptyDir, K9sConfigDir: k9sDir})
	if err != nil {
		t.Fatalf("pure Load: %v", err)
	}
	if len(cfgPure.AI.Profiles) != 0 || cfgPure.AI.AutoBootstrapped {
		t.Fatalf("default Load should not auto-bootstrap: profiles=%v auto=%v", cfgPure.AI.Profiles, cfgPure.AI.AutoBootstrapped)
	}

	// 2. AutoBootstrap=true synthesizes auto-gemini (gemini-3.8-flash) without writing files.
	cfgGem, err := config.Load(config.LoadOptions{ConfigDir: emptyDir, K9sConfigDir: k9sDir, AutoBootstrap: true})
	if err != nil {
		t.Fatalf("auto-gemini Load: %v", err)
	}
	if !cfgGem.AI.AutoBootstrapped || cfgGem.AI.System2Profile != "auto-gemini" {
		t.Fatalf("auto-gemini = %+v", cfgGem.AI)
	}
	if p := cfgGem.AI.Profiles["auto-gemini"]; p.Provider != engine.ProviderGemini || p.Model != config.DefaultAutoGeminiModel || p.APIKeyEnv != "GEMINI_API_KEY" {
		t.Fatalf("unexpected auto-gemini profile: %+v", p)
	}
	if _, statErr := os.Stat(filepath.Join(emptyDir, "kais.yaml")); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("auto-bootstrap must not write kais.yaml on disk, stat err=%v", statErr)
	}

	// 3. GOOGLE_API_KEY fallback sets APIKeyEnv="GOOGLE_API_KEY".
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "test-google-key")
	cfgGoog, err := config.Load(config.LoadOptions{ConfigDir: emptyDir, K9sConfigDir: k9sDir, AutoBootstrap: true})
	if err != nil {
		t.Fatalf("auto-google Load: %v", err)
	}
	if p := cfgGoog.AI.Profiles["auto-gemini"]; p.APIKeyEnv != "GOOGLE_API_KEY" {
		t.Fatalf("GOOGLE_API_KEY fallback APIKeyEnv = %q, want GOOGLE_API_KEY", p.APIKeyEnv)
	}

	// 4. ANTHROPIC_API_KEY synthesizes auto-anthropic (claude-sonnet-5).
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "test-anth-key")
	cfgAnth, err := config.Load(config.LoadOptions{ConfigDir: emptyDir, K9sConfigDir: k9sDir, AutoBootstrap: true})
	if err != nil {
		t.Fatalf("auto-anthropic Load: %v", err)
	}
	if !cfgAnth.AI.AutoBootstrapped || cfgAnth.AI.System2Profile != "auto-anthropic" {
		t.Fatalf("auto-anthropic = %+v", cfgAnth.AI)
	}
	if p := cfgAnth.AI.Profiles["auto-anthropic"]; p.Provider != engine.ProviderAnthropic || p.Model != config.DefaultAutoAnthropicModel || p.APIKeyEnv != "ANTHROPIC_API_KEY" {
		t.Fatalf("unexpected auto-anthropic profile: %+v", p)
	}

	// 5. Effective airgapped (YAML airgapped: true OR CLI --airgapped) blocks cloud synthesis and falls back to OllamaProbe.
	airDir := t.TempDir()
	writeKaisYAML(t, airDir, "apiVersion: kais.io/v1alpha1\nairgapped: true\n")
	t.Setenv("GEMINI_API_KEY", "test-gem-key")
	cfgAirNoOllama, err := config.Load(config.LoadOptions{
		ConfigDir:     airDir,
		K9sConfigDir:  k9sDir,
		AutoBootstrap: true,
		OllamaProbe:   func(context.Context) (string, bool) { return "", false },
	})
	if err != nil {
		t.Fatalf("airgap Load: %v", err)
	}
	if len(cfgAirNoOllama.AI.Profiles) != 0 || cfgAirNoOllama.AI.AutoBootstrapped {
		t.Fatalf("airgapped YAML must block cloud env auto-bootstrap: %+v", cfgAirNoOllama.AI)
	}

	cfgAirOllama, err := config.Load(config.LoadOptions{
		ConfigDir:     airDir,
		K9sConfigDir:  k9sDir,
		AutoBootstrap: true,
		OllamaProbe:   func(context.Context) (string, bool) { return "gemma-4-26b-a4b-it", true },
	})
	if err != nil {
		t.Fatalf("airgap ollama Load: %v", err)
	}
	if !cfgAirOllama.AI.AutoBootstrapped || cfgAirOllama.AI.System2Profile != "auto-ollama" {
		t.Fatalf("auto-ollama = %+v", cfgAirOllama.AI)
	}
	if p := cfgAirOllama.AI.Profiles["auto-ollama"]; p.Provider != engine.ProviderOpenAICompat || p.Model != "gemma-4-26b-a4b-it" || p.BaseURL != "http://127.0.0.1:11434/v1" {
		t.Fatalf("unexpected auto-ollama profile: %+v", p)
	}
}

func TestProbeOllamaTagsEndpointSelectsSortedModelAndRejectsRedirects(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/tags" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"models":[{"name":"z-model:latest"},{"name":"alpha-model:7b"}]}`))
	}))
	defer srv.Close()

	model, ok := config.ProbeOllamaTagsURL(context.Background(), srv.URL+"/api/tags")
	if !ok || model != "alpha-model:7b" {
		t.Fatalf("ProbeOllamaTagsURL = (%q, %v), want (alpha-model:7b, true)", model, ok)
	}

	// Probe via localhost (which may resolve to both ::1 and 127.0.0.1 while httptest listens on IPv4)
	// must iterate verified loopback IPs until one connects.
	parsedSrv, parseErr := url.Parse(srv.URL)
	if parseErr != nil {
		t.Fatalf("parse srv.URL: %v", parseErr)
	}
	localhostURL := "http://localhost:" + parsedSrv.Port() + "/api/tags"
	if model, ok := config.ProbeOllamaTagsURL(context.Background(), localhostURL); !ok || model != "alpha-model:7b" {
		t.Fatalf("ProbeOllamaTagsURL(localhost) = (%q, %v), want (alpha-model:7b, true)", model, ok)
	}

	redirSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, srv.URL+"/api/tags", http.StatusFound)
	}))
	defer redirSrv.Close()
	if model, ok := config.ProbeOllamaTagsURL(context.Background(), redirSrv.URL+"/api/tags"); ok || model != "" {
		t.Fatalf("ProbeOllamaTagsURL should reject redirects, got (%q, %v)", model, ok)
	}
}

func TestWriteStarterConfigRejectsSymlinkTargetAndSymlinkConfigDir(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	written, err := config.WriteStarterConfig(dir, false)
	if err != nil {
		t.Fatalf("WriteStarterConfig create: %v", err)
	}
	info, err := os.Lstat(written)
	if err != nil {
		t.Fatalf("Lstat written: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("written perm = %o, want 0600", info.Mode().Perm())
	}
	// Starter config must validate cleanly against embedded v1alpha1 schema.
	cfg, err := config.Load(config.LoadOptions{ConfigDir: dir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("starter config failed schema validation: %v", err)
	}
	if cfg.Policy.DefaultMode != engine.PolicyObserve || len(cfg.AI.Profiles) == 0 {
		t.Fatalf("unexpected starter config: %+v", cfg)
	}
	// Without --force, existing file must fail non-destructively.
	if _, err := config.WriteStarterConfig(dir, false); err == nil {
		t.Fatalf("WriteStarterConfig without force should fail when kais.yaml exists")
	}
	// With --force, regular file overwrite succeeds atomically.
	if _, err := config.WriteStarterConfig(dir, true); err != nil {
		t.Fatalf("WriteStarterConfig with force on regular file: %v", err)
	}

	// Dangling or live symlink at kais.yaml MUST be rejected both with and without --force.
	symDir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "victim.yaml")
	if err := os.Symlink(outside, filepath.Join(symDir, "kais.yaml")); err != nil {
		t.Fatalf("symlink target: %v", err)
	}
	if _, err := config.WriteStarterConfig(symDir, false); err == nil {
		t.Fatalf("WriteStarterConfig(!force) must reject dangling symlink target")
	}
	if _, err := config.WriteStarterConfig(symDir, true); err == nil {
		t.Fatalf("WriteStarterConfig(force) must reject symlink target")
	}
	if _, statErr := os.Stat(outside); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("symlink target leaked file creation to %s", outside)
	}

	// Leaf config directory that is itself a symlink MUST be rejected.
	realTargetDir := t.TempDir()
	linkConfigDir := filepath.Join(t.TempDir(), "linked-config")
	if err := os.Symlink(realTargetDir, linkConfigDir); err != nil {
		t.Fatalf("symlink dir: %v", err)
	}
	if _, err := config.WriteStarterConfig(linkConfigDir, false); err == nil {
		t.Fatalf("WriteStarterConfig must reject symlink leaf config directory")
	}
	if _, err := config.WriteStarterConfig(linkConfigDir, true); err == nil {
		t.Fatalf("WriteStarterConfig(force) must reject symlink leaf config directory")
	}
}

func TestLoadGCPMCPAndLocalExecDefaultsValidationAndReservedNames(t *testing.T) {
	t.Parallel()

	// Defaults on empty config dir.
	cfg, err := config.Load(config.LoadOptions{ConfigDir: t.TempDir(), K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load default: %v", err)
	}
	if cfg.MCP.GCP.Mode != config.GCPMCPModeAuto {
		t.Errorf("MCP.GCP.Mode = %q, want %q", cfg.MCP.GCP.Mode, config.GCPMCPModeAuto)
	}
	if len(cfg.MCP.GCP.Services) != 4 || cfg.MCP.GCP.TimeoutSeconds != config.DefaultMCPTimeoutSeconds {
		t.Errorf("unexpected MCP.GCP defaults: %+v", cfg.MCP.GCP)
	}
	if !cfg.LocalExec.Enabled || len(cfg.LocalExec.AllowedBinaries) != 6 || cfg.LocalExec.TimeoutSeconds != config.DefaultLocalExecTimeoutSeconds {
		t.Errorf("unexpected LocalExec defaults: %+v", cfg.LocalExec)
	}

	// Explicit valid mcp.gcp + localExec + non-reserved user gcp-billing server.
	dir := t.TempDir()
	validYAML := `apiVersion: kais.io/v1alpha1
mcp:
  gcp:
    mode: enabled
    project: my-prod-project-1
    services:
      - gke
      - monitoring
    timeoutSeconds: 25
  servers:
    - name: gcp-billing
      url: https://cloudbilling.googleapis.com/mcp
      readOnly: true
localExec:
  enabled: false
  allowedBinaries:
    - kubectl
    - helm
  timeoutSeconds: 30
`
	if err := os.WriteFile(filepath.Join(dir, "kais.yaml"), []byte(validYAML), 0o600); err != nil {
		t.Fatalf("write valid kais.yaml: %v", err)
	}
	cfg, err = config.Load(config.LoadOptions{ConfigDir: dir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load valid mcp.gcp/localExec: %v", err)
	}
	if cfg.MCP.GCP.Mode != config.GCPMCPModeEnabled || cfg.MCP.GCP.Project != "my-prod-project-1" || cfg.MCP.GCP.TimeoutSeconds != 25 || len(cfg.MCP.GCP.Services) != 2 {
		t.Errorf("unexpected parsed MCP.GCP: %+v", cfg.MCP.GCP)
	}
	if cfg.LocalExec.Enabled || cfg.LocalExec.TimeoutSeconds != 30 || len(cfg.LocalExec.AllowedBinaries) != 2 {
		t.Errorf("unexpected parsed LocalExec: %+v", cfg.LocalExec)
	}
	if len(cfg.MCP.Servers) != 1 || cfg.MCP.Servers[0].Name != "gcp-billing" {
		t.Errorf("expected non-reserved user server gcp-billing to be allowed, got %+v", cfg.MCP.Servers)
	}

	// Reserved exact 8 GCP managed connector names must be rejected in mcp.servers.
	for _, reserved := range []string{
		"gcp_gke", "gcp-gke", "gcp_monitoring", "gcp-monitoring",
		"gcp_logging", "gcp-logging", "gcp_compute", "gcp-compute",
	} {
		rDir := t.TempDir()
		raw := "apiVersion: kais.io/v1alpha1\nmcp:\n  servers:\n    - name: " + reserved + "\n      url: https://example.com/mcp\n"
		if err := os.WriteFile(filepath.Join(rDir, "kais.yaml"), []byte(raw), 0o600); err != nil {
			t.Fatalf("write %s: %v", reserved, err)
		}
		if _, err := config.Load(config.LoadOptions{ConfigDir: rDir, K9sConfigDir: t.TempDir()}); err == nil {
			t.Errorf("reserved server name %q should fail validation", reserved)
		}
	}

	// Invalid enum / project / binary / readOnly=false cases must fail schema validation.
	invalids := []struct {
		name string
		yaml string
	}{
		{
			name: "invalid mcp.gcp.mode",
			yaml: "apiVersion: kais.io/v1alpha1\nmcp:\n  gcp:\n    mode: always\n",
		},
		{
			name: "invalid mcp.gcp.project uppercase",
			yaml: "apiVersion: kais.io/v1alpha1\nmcp:\n  gcp:\n    project: Bad_Project\n",
		},
		{
			name: "invalid localExec binary sh",
			yaml: "apiVersion: kais.io/v1alpha1\nlocalExec:\n  allowedBinaries: [sh]\n",
		},
		{
			name: "mcp.servers readOnly=false still rejected",
			yaml: "apiVersion: kais.io/v1alpha1\nmcp:\n  servers:\n    - name: custom-rw\n      url: https://example.com/mcp\n      readOnly: false\n",
		},
	}
	for _, tc := range invalids {
		t.Run(tc.name, func(t *testing.T) {
			iDir := t.TempDir()
			if err := os.WriteFile(filepath.Join(iDir, "kais.yaml"), []byte(tc.yaml), 0o600); err != nil {
				t.Fatalf("write invalid yaml: %v", err)
			}
			if _, err := config.Load(config.LoadOptions{ConfigDir: iDir, K9sConfigDir: t.TempDir()}); err == nil {
				t.Errorf("%s: expected validation error, got nil", tc.name)
			}
		})
	}
}

func TestAutoBootstrapMultiProviderPriorityOllamaFilterAndVertex(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "sk-env-openai-key")
	t.Setenv("OLLAMA_HOST", "")

	// 1. Registers ALL detected providers (process env + FallbackSecrets + Ollama + Vertex) with deterministic priority.
	cfg, err := config.Load(config.LoadOptions{
		ConfigDir:     t.TempDir(),
		K9sConfigDir:  t.TempDir(),
		AutoBootstrap: true,
		FallbackSecrets: map[string]string{
			"ANTHROPIC_API_KEY": "sk-ant-fallback",
		},
		OllamaProbe: func(context.Context) (string, bool) { return "gemma-4-26b-a4b-it", true },
		VertexProbe: func() (string, bool) { return "my-gke-project-1", true },
	})
	if err != nil {
		t.Fatalf("Load multi-provider auto-bootstrap: %v", err)
	}
	if !cfg.AI.AutoBootstrapped {
		t.Fatalf("expected AutoBootstrapped=true")
	}
	if cfg.AI.DefaultProfile != "auto-anthropic" || cfg.AI.System2Profile != "auto-anthropic" {
		t.Fatalf("priority mismatch: default=%q system2=%q, want auto-anthropic", cfg.AI.DefaultProfile, cfg.AI.System2Profile)
	}
	if len(cfg.AI.Profiles) != 4 {
		t.Fatalf("expected all 4 detected profiles registered, got %d (%+v)", len(cfg.AI.Profiles), cfg.AI.Profiles)
	}
	if oa := cfg.AI.Profiles["auto-openai"]; oa.Provider != engine.ProviderOpenAICompat || oa.Model != config.DefaultAutoOpenAIModel || oa.BaseURL != config.DefaultOpenAIBaseURL || oa.APIKeyEnv != "OPENAI_API_KEY" {
		t.Fatalf("unexpected auto-openai profile: %+v", oa)
	}
	if vx := cfg.AI.Profiles["auto-vertex"]; vx.Provider != engine.ProviderVertex || vx.Model != config.DefaultAutoVertexModel || vx.Project != "my-gke-project-1" || vx.Location != config.DefaultAutoVertexLocation {
		t.Fatalf("unexpected auto-vertex profile: %+v", vx)
	}
	if cfg.FallbackSecrets["ANTHROPIC_API_KEY"] != "sk-ant-fallback" {
		t.Fatalf("expected LoadOptions.FallbackSecrets copied to Config.FallbackSecrets")
	}

	// 2. Priority falls through cleanly to auto-openai -> auto-ollama -> auto-vertex when higher-priority keys absent.
	t.Setenv("OPENAI_API_KEY", "")
	cfgVertexOnly, err := config.Load(config.LoadOptions{
		ConfigDir:     t.TempDir(),
		K9sConfigDir:  t.TempDir(),
		AutoBootstrap: true,
		VertexProbe:   func() (string, bool) { return "my-gke-project-1", true },
	})
	if err != nil {
		t.Fatalf("Load vertex-only bootstrap: %v", err)
	}
	if cfgVertexOnly.AI.DefaultProfile != "auto-vertex" || cfgVertexOnly.AI.System2Profile != "auto-vertex" {
		t.Fatalf("expected auto-vertex default, got %+v", cfgVertexOnly.AI)
	}

	// 3. Airgapped blocks auto-vertex and explicit provider: vertex even with local BaseURL.
	cfgAir, err := config.Load(config.LoadOptions{
		ConfigDir:     t.TempDir(),
		K9sConfigDir:  t.TempDir(),
		Airgapped:     true,
		AutoBootstrap: true,
		FallbackSecrets: map[string]string{
			"GEMINI_API_KEY": "AIzaFallback",
		},
		VertexProbe: func() (string, bool) { return "my-gke-project-1", true },
	})
	if err != nil {
		t.Fatalf("Load airgapped bootstrap: %v", err)
	}
	if len(cfgAir.AI.Profiles) != 0 {
		t.Fatalf("airgapped bootstrap must block cloud/vertex profiles, got %+v", cfgAir.AI.Profiles)
	}

	vDir := t.TempDir()
	writeKaisYAML(t, vDir, `apiVersion: kais.io/v1alpha1
airgapped: true
ai:
  profiles:
    vx:
      provider: vertex
      model: gemini-3.8-flash
      project: my-gke-project-1
      baseURL: http://127.0.0.1:8080
`)
	_, vxErr := config.Load(config.LoadOptions{ConfigDir: vDir, K9sConfigDir: t.TempDir()})
	var aerr *config.AirgappedViolationError
	if !errors.As(vxErr, &aerr) {
		t.Fatalf("expected AirgappedViolationError for vertex profile in airgap, got %T (%v)", vxErr, vxErr)
	}

	// 4. Vertex schema validation rejects bad project IDs and defaults omitted location to global.
	badVxDir := t.TempDir()
	writeKaisYAML(t, badVxDir, `apiVersion: kais.io/v1alpha1
ai:
  profiles:
    vx:
      provider: vertex
      model: gemini-3.8-flash
      project: Bad_Project
`)
	if _, err := config.Load(config.LoadOptions{ConfigDir: badVxDir, K9sConfigDir: t.TempDir()}); err == nil {
		t.Fatalf("expected schema ValidationError for invalid vertex project")
	}

	okVxDir := t.TempDir()
	writeKaisYAML(t, okVxDir, `apiVersion: kais.io/v1alpha1
ai:
  profiles:
    vx:
      provider: vertex
      model: gemini-3.8-flash
      project: my-gke-project-1
`)
	okVxCfg, err := config.Load(config.LoadOptions{ConfigDir: okVxDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load valid vertex profile: %v", err)
	}
	if okVxCfg.AI.Profiles["vx"].Location != config.DefaultAutoVertexLocation {
		t.Fatalf("vertex location = %q, want %q", okVxCfg.AI.Profiles["vx"].Location, config.DefaultAutoVertexLocation)
	}
}

func TestOllamaEmbeddingFilterAndOllamaHostValidation(t *testing.T) {
	// 1. Embedding-family models are excluded and chat models sorted lexicographically.
	filtered := config.FilterChatOllamaModels([]string{
		"nomic-embed-text:latest",
		"qwen3-embedding:8b",
		"bge-large:latest",
		"all-minilm:l6-v2",
		"mxbai-embed-large:latest",
		"snowflake-arctic-embed:latest",
		"qwen3:8b",
		"gemma-4-26b-a4b-it",
	})
	if len(filtered) != 2 || filtered[0] != "gemma-4-26b-a4b-it" || filtered[1] != "qwen3:8b" {
		t.Fatalf("FilterChatOllamaModels = %v, want [gemma-4-26b-a4b-it qwen3:8b]", filtered)
	}

	// 2. ProbeOllamaTagsURL skips embedding-only responses.
	embedSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"models":[{"name":"all-minilm:l6-v2"},{"name":"bge-large:latest"},{"name":"mxbai-embed-large:latest"},{"name":"snowflake-arctic-embed:latest"}]}`))
	}))
	defer embedSrv.Close()
	if model, ok := config.ProbeOllamaTagsURL(context.Background(), embedSrv.URL+"/api/tags"); ok || model != "" {
		t.Fatalf("ProbeOllamaTagsURL selected embedding model (%q, %v)", model, ok)
	}

	// 3. OLLAMA_HOST normalization and SSRF rejection.
	t.Setenv("OLLAMA_HOST", "localhost:11434")
	tagsURL, baseURL, ok := config.ResolveOllamaTagsURL()
	if !ok || tagsURL != "http://localhost:11434/api/tags" || baseURL != "http://localhost:11434/v1" {
		t.Fatalf("ResolveOllamaTagsURL(localhost:11434) = (%q, %q, %v)", tagsURL, baseURL, ok)
	}

	t.Setenv("OLLAMA_HOST", "http://169.254.169.254:11434/")
	if tagsURL, baseURL, ok := config.ResolveOllamaTagsURL(); ok || tagsURL != "" || baseURL != "" {
		t.Fatalf("ResolveOllamaTagsURL must reject cloud metadata IP, got (%q, %q, %v)", tagsURL, baseURL, ok)
	}
	if model, ok := config.ProbeOllamaTagsURL(context.Background(), "http://169.254.169.254:11434/api/tags"); ok || model != "" {
		t.Fatalf("ProbeOllamaTagsURL must reject metadata IP")
	}
}

func TestAutoBootstrapDecisionRouterDefaultOnAndStateOffOverride(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "AIzaEnvGeminiKey1234567890")
	t.Setenv("GOOGLE_API_KEY", "")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	// 1. Default-ON auto-decision when GEMINI_API_KEY is present, without changing System2Profile priority.
	cfg, err := config.Load(config.LoadOptions{
		ConfigDir:     t.TempDir(),
		K9sConfigDir:  t.TempDir(),
		AutoBootstrap: true,
	})
	if err != nil {
		t.Fatalf("Load(GEMINI_API_KEY): %v", err)
	}
	if cfg.AI.System2Profile != "auto-gemini" || cfg.AI.DefaultProfile != "auto-gemini" {
		t.Fatalf("System2/DefaultProfile = (%q, %q), want auto-gemini", cfg.AI.System2Profile, cfg.AI.DefaultProfile)
	}
	if cfg.AI.System1Profile != "auto-decision" {
		t.Fatalf("System1Profile = %q, want auto-decision", cfg.AI.System1Profile)
	}
	s1 := cfg.AI.Profiles["auto-decision"]
	if s1.Provider != engine.ProviderGeminiDecision || s1.Model != config.DefaultAutoDecisionModel || s1.APIKeyEnv != "GEMINI_API_KEY" {
		t.Fatalf("unexpected auto-decision profile: %+v", s1)
	}

	// 2. state.yaml routerProfile: "off" overrides default-ON auto-decision.
	notices := config.ApplyPersistedConfig(cfg, config.SessionState{RouterProfile: "off"}, false)
	if cfg.AI.System1Profile != "" || len(notices) == 0 {
		t.Fatalf("ApplyPersistedConfig(routerProfile=off) failed: sys1=%q notices=%v", cfg.AI.System1Profile, notices)
	}

	// 3. GOOGLE_API_KEY in FallbackSecrets also triggers auto-decision with APIKeyEnv="GOOGLE_API_KEY".
	t.Setenv("GEMINI_API_KEY", "")
	cfgFB, err := config.Load(config.LoadOptions{
		ConfigDir:       t.TempDir(),
		K9sConfigDir:    t.TempDir(),
		AutoBootstrap:   true,
		FallbackSecrets: map[string]string{"GOOGLE_API_KEY": "AIzaFallbackGoogleKey123"},
	})
	if err != nil {
		t.Fatalf("Load(FallbackSecrets GOOGLE_API_KEY): %v", err)
	}
	if cfgFB.AI.System1Profile != "auto-decision" {
		t.Fatalf("System1Profile = %q, want auto-decision", cfgFB.AI.System1Profile)
	}
	if p := cfgFB.AI.Profiles["auto-decision"]; p.APIKeyEnv != "GOOGLE_API_KEY" || p.Model != "gemini-decision-1" {
		t.Fatalf("unexpected FallbackSecrets auto-decision profile: %+v", p)
	}

	// 4. --airgapped blocks auto-decision even when GEMINI_API_KEY is present.
	t.Setenv("GEMINI_API_KEY", "AIzaEnvGeminiKey1234567890")
	cfgAir, err := config.Load(config.LoadOptions{
		ConfigDir:     t.TempDir(),
		K9sConfigDir:  t.TempDir(),
		Airgapped:     true,
		AutoBootstrap: true,
	})
	if err != nil {
		t.Fatalf("Load(Airgapped): %v", err)
	}
	if cfgAir.AI.System1Profile != "" {
		t.Fatalf("airgapped mode must leave System1Profile empty, got %q", cfgAir.AI.System1Profile)
	}
	if _, exists := cfgAir.AI.Profiles["auto-decision"]; exists {
		t.Fatalf("airgapped mode must not register auto-decision")
	}

	// 5. WriteStarterConfig includes system1Profile: gemini-decision and gemini-decision profile.
	starterDir := t.TempDir()
	if _, err := config.WriteStarterConfig(starterDir, false); err != nil {
		t.Fatalf("WriteStarterConfig: %v", err)
	}
	starterCfg, err := config.Load(config.LoadOptions{ConfigDir: starterDir, K9sConfigDir: t.TempDir()})
	if err != nil {
		t.Fatalf("Load starter kais.yaml: %v", err)
	}
	if starterCfg.AI.System1Profile != "gemini-decision" {
		t.Fatalf("starter System1Profile = %q, want gemini-decision", starterCfg.AI.System1Profile)
	}
	starterS1 := starterCfg.AI.Profiles["gemini-decision"]
	if starterS1.Provider != engine.ProviderGeminiDecision || starterS1.Model != config.DefaultAutoDecisionModel || starterS1.APIKeyEnv != "GEMINI_API_KEY" {
		t.Fatalf("unexpected starter gemini-decision profile: %+v", starterS1)
	}
}
