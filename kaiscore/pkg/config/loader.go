package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

//go:embed schema/kais.v1alpha1.json
var v1Alpha1SchemaBytes []byte

var (
	compiledSchemaOnce sync.Once
	compiledSchema     *jsonschema.Schema
	compiledSchemaErr  error
)

func getCompiledSchema() (*jsonschema.Schema, error) {
	compiledSchemaOnce.Do(func() {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(v1Alpha1SchemaBytes))
		if err != nil {
			compiledSchemaErr = fmt.Errorf("parse embedded kais.v1alpha1.json: %w", err)
			return
		}
		c := jsonschema.NewCompiler()
		c.AssertFormat()
		if err := c.AddResource("kais.v1alpha1.json", doc); err != nil {
			compiledSchemaErr = fmt.Errorf("register embedded schema: %w", err)
			return
		}
		compiledSchema, compiledSchemaErr = c.Compile("kais.v1alpha1.json")
	})
	return compiledSchema, compiledSchemaErr
}

type rawConfig struct {
	APIVersion  string               `yaml:"apiVersion"`
	Airgapped   bool                 `yaml:"airgapped"`
	Policy      rawPolicyConfig      `yaml:"policy"`
	Redaction   rawRedactionConfig   `yaml:"redaction"`
	AI          rawAIConfig          `yaml:"ai"`
	MCP         rawMCPConfig         `yaml:"mcp"`
	K9sFallback rawK9sFallbackConfig `yaml:"k9sFallback"`
}

type rawMCPConfig struct {
	DeveloperKnowledge rawDevKnowledgeConfig `yaml:"developerKnowledge"`
	Servers            []rawMCPServerConfig  `yaml:"servers"`
}

type rawDevKnowledgeConfig struct {
	Enabled   *bool  `yaml:"enabled"`
	Endpoint  string `yaml:"endpoint"`
	APIKeyEnv string `yaml:"apiKeyEnv"`
}

type rawMCPServerConfig struct {
	Name           string            `yaml:"name"`
	URL            string            `yaml:"url"`
	APIKeyEnv      string            `yaml:"apiKeyEnv"`
	APIKeyHeader   string            `yaml:"apiKeyHeader"`
	BearerTokenEnv string            `yaml:"bearerTokenEnv"`
	Headers        map[string]string `yaml:"headers"`
	ReadOnly       *bool             `yaml:"readOnly"`
}

type rawPolicyConfig struct {
	DefaultMode      engine.PolicyMode            `yaml:"defaultMode"`
	ContextOverrides map[string]engine.PolicyMode `yaml:"contextOverrides"`
}

type rawRedactionConfig struct {
	Mode             engine.RedactionMode `yaml:"mode"`
	AllowDeepContext bool                 `yaml:"allowDeepContext"`
	CustomPatterns   []string             `yaml:"customPatterns"`
}

type rawAIConfig struct {
	DefaultProfile  string                         `yaml:"defaultProfile"`
	System1Profile  string                         `yaml:"system1Profile"`
	System2Profile  string                         `yaml:"system2Profile"`
	AsyncEnrichment *bool                          `yaml:"asyncEnrichment"`
	GoogleSearch    *bool                          `yaml:"googleSearch"`
	Profiles        map[string]engine.ModelProfile `yaml:"profiles"`
}

type rawK9sFallbackConfig struct {
	Enabled   *bool  `yaml:"enabled"`
	ConfigDir string `yaml:"configDir"`
}

// Load reads, validates, and returns the effective kais configuration.
func Load(opts LoadOptions) (*Config, error) {
	cfg := defaultConfig()

	cfgDir := resolveKaisConfigDir(opts.ConfigDir)
	cfgPath := filepath.Join(cfgDir, "kais.yaml")

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("read %s: %w", cfgPath, err)
		}
	} else {
		cfg.SourceFile = cfgPath
		if err := parseAndValidateYAML(data, cfg); err != nil {
			return nil, err
		}
	}

	if opts.ReadOnly {
		cfg.Policy.DefaultMode = engine.PolicyObserve
		for ctxName := range cfg.Policy.ContextOverrides {
			cfg.Policy.ContextOverrides[ctxName] = engine.PolicyObserve
		}
	}

	if opts.Airgapped {
		cfg.Airgapped = true
	}
	if cfg.Airgapped {
		if err := validateAirgappedProfiles(cfg.AI.Profiles); err != nil {
			return nil, err
		}
		if err := validateAirgappedMCPServers(cfg.MCP.Servers); err != nil {
			return nil, err
		}
	}

	if cfg.K9sFallback.Enabled {
		k9sDir := resolveK9sConfigDir(opts.K9sConfigDir, cfg.K9sFallback.ConfigDir)
		cfg.Fallback = discoverK9sFallbackReadOnly(k9sDir)
	}

	return cfg, nil
}

func defaultConfig() *Config {
	return &Config{
		APIVersion: APIVersionV1Alpha1,
		Policy: PolicyConfig{
			DefaultMode:      engine.PolicyObserve,
			ContextOverrides: map[string]engine.PolicyMode{},
		},
		Redaction: RedactionConfig{
			Mode: engine.RedactionSafeProjection,
		},
		AI: AIConfig{
			AsyncEnrichment: true,
			GoogleSearch:    true,
			Profiles:        map[string]engine.ModelProfile{},
		},
		MCP: MCPConfig{
			DeveloperKnowledge: DeveloperKnowledgeConfig{
				Enabled:   true,
				Endpoint:  DefaultDeveloperKnowledgeMCPEndpoint,
				APIKeyEnv: DefaultDeveloperKnowledgeAPIKeyEnv,
			},
		},
		K9sFallback: K9sFallbackConfig{
			Enabled: true,
		},
	}
}

func parseAndValidateYAML(data []byte, cfg *Config) error {
	var generic any
	if err := yaml.Unmarshal(data, &generic); err != nil {
		return &ValidationError{Field: "", Message: fmt.Sprintf("invalid YAML syntax: %v", err)}
	}
	normalized := normalizeForJSONSchema(generic)

	schema, err := getCompiledSchema()
	if err != nil {
		return err
	}
	if err := schema.Validate(normalized); err != nil {
		return toValidationError(err)
	}

	var raw rawConfig
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return &ValidationError{Field: "", Message: fmt.Sprintf("decode YAML: %v", err)}
	}

	cfg.APIVersion = raw.APIVersion
	cfg.Airgapped = raw.Airgapped
	if raw.Policy.DefaultMode != "" {
		cfg.Policy.DefaultMode = raw.Policy.DefaultMode
	}
	if len(raw.Policy.ContextOverrides) > 0 {
		cfg.Policy.ContextOverrides = make(map[string]engine.PolicyMode, len(raw.Policy.ContextOverrides))
		for k, v := range raw.Policy.ContextOverrides {
			cfg.Policy.ContextOverrides[k] = v
		}
	}

	if raw.Redaction.Mode != "" {
		cfg.Redaction.Mode = raw.Redaction.Mode
	}
	cfg.Redaction.AllowDeepContext = raw.Redaction.AllowDeepContext
	if len(raw.Redaction.CustomPatterns) > 0 {
		cfg.Redaction.CustomPatterns = make([]string, len(raw.Redaction.CustomPatterns))
		for i, pat := range raw.Redaction.CustomPatterns {
			if _, compileErr := regexp.Compile(pat); compileErr != nil {
				return &ValidationError{
					Field:   fmt.Sprintf("redaction.customPatterns[%d]", i),
					Message: fmt.Sprintf("invalid regular expression: %v", compileErr),
				}
			}
			cfg.Redaction.CustomPatterns[i] = pat
		}
	}

	cfg.AI.DefaultProfile = raw.AI.DefaultProfile
	cfg.AI.System1Profile = raw.AI.System1Profile
	cfg.AI.System2Profile = raw.AI.System2Profile
	if raw.AI.AsyncEnrichment != nil {
		cfg.AI.AsyncEnrichment = *raw.AI.AsyncEnrichment
	}
	if raw.AI.GoogleSearch != nil {
		cfg.AI.GoogleSearch = *raw.AI.GoogleSearch
	}
	if len(raw.AI.Profiles) > 0 {
		cfg.AI.Profiles = make(map[string]engine.ModelProfile, len(raw.AI.Profiles))
		for name, prof := range raw.AI.Profiles {
			prof.Name = name
			cfg.AI.Profiles[name] = prof
		}
	}

	if err := validateProfileReferences(cfg.AI); err != nil {
		return err
	}

	if raw.MCP.DeveloperKnowledge.Enabled != nil {
		cfg.MCP.DeveloperKnowledge.Enabled = *raw.MCP.DeveloperKnowledge.Enabled
	}
	if strings.TrimSpace(raw.MCP.DeveloperKnowledge.Endpoint) != "" {
		cfg.MCP.DeveloperKnowledge.Endpoint = strings.TrimSpace(raw.MCP.DeveloperKnowledge.Endpoint)
	}
	if strings.TrimSpace(raw.MCP.DeveloperKnowledge.APIKeyEnv) != "" {
		cfg.MCP.DeveloperKnowledge.APIKeyEnv = strings.TrimSpace(raw.MCP.DeveloperKnowledge.APIKeyEnv)
	}
	if len(raw.MCP.Servers) > 0 {
		cfg.MCP.Servers = make([]MCPServerConfig, len(raw.MCP.Servers))
		for i, rs := range raw.MCP.Servers {
			readOnly := true
			if rs.ReadOnly != nil {
				readOnly = *rs.ReadOnly
			}
			var hdrs map[string]string
			if len(rs.Headers) > 0 {
				hdrs = make(map[string]string, len(rs.Headers))
				for k, v := range rs.Headers {
					hdrs[k] = v
				}
			}
			cfg.MCP.Servers[i] = MCPServerConfig{
				Name:           strings.TrimSpace(rs.Name),
				URL:            strings.TrimSpace(rs.URL),
				APIKeyEnv:      strings.TrimSpace(rs.APIKeyEnv),
				APIKeyHeader:   strings.TrimSpace(rs.APIKeyHeader),
				BearerTokenEnv: strings.TrimSpace(rs.BearerTokenEnv),
				Headers:        hdrs,
				ReadOnly:       readOnly,
			}
		}
	}

	if raw.K9sFallback.Enabled != nil {
		cfg.K9sFallback.Enabled = *raw.K9sFallback.Enabled
	}
	cfg.K9sFallback.ConfigDir = raw.K9sFallback.ConfigDir

	return nil
}

func validateAirgappedMCPServers(servers []MCPServerConfig) error {
	for _, srv := range servers {
		if strings.TrimSpace(srv.URL) == "" {
			return &AirgappedViolationError{
				Profile:  "mcp:" + srv.Name,
				Endpoint: "",
				Reason:   "missing URL on MCP server in airgapped mode",
			}
		}
		u, err := url.Parse(srv.URL)
		if err != nil || u.Hostname() == "" {
			return &AirgappedViolationError{
				Profile:  "mcp:" + srv.Name,
				Endpoint: srv.URL,
				Reason:   "invalid MCP server URL or missing hostname",
			}
		}
		if !isAllowedAirgappedHost(u.Hostname()) {
			return &AirgappedViolationError{
				Profile:  "mcp:" + srv.Name,
				Endpoint: srv.URL,
				Reason:   fmt.Sprintf("host %q is not localhost, loopback, RFC1918/ULA private IP, or .local/.internal", u.Hostname()),
			}
		}
	}
	return nil
}

func validateProfileReferences(ai AIConfig) error {
	refs := []struct {
		field string
		name  string
	}{
		{"ai.defaultProfile", ai.DefaultProfile},
		{"ai.system1Profile", ai.System1Profile},
		{"ai.system2Profile", ai.System2Profile},
	}
	for _, r := range refs {
		if r.name == "" {
			continue
		}
		if _, ok := ai.Profiles[r.name]; !ok {
			return &ValidationError{
				Field:   r.field,
				Message: fmt.Sprintf("references undefined profile %q", r.name),
			}
		}
	}

	names := sortedProfileNames(ai.Profiles)
	for _, name := range names {
		fb := ai.Profiles[name].FallbackProfile
		if fb == "" {
			continue
		}
		if _, ok := ai.Profiles[fb]; !ok {
			return &ValidationError{
				Field:   fmt.Sprintf("ai.profiles.%s.fallbackProfile", name),
				Message: fmt.Sprintf("references undefined fallback profile %q", fb),
			}
		}
	}
	return nil
}

func validateAirgappedProfiles(profiles map[string]engine.ModelProfile) error {
	for _, name := range sortedProfileNames(profiles) {
		prof := profiles[name]
		if strings.TrimSpace(prof.BaseURL) == "" {
			return &AirgappedViolationError{
				Profile:  name,
				Endpoint: "",
				Reason:   "missing baseURL; default public cloud endpoints are blocked in airgapped mode",
			}
		}
		u, err := url.Parse(prof.BaseURL)
		if err != nil || u.Hostname() == "" {
			return &AirgappedViolationError{
				Profile:  name,
				Endpoint: prof.BaseURL,
				Reason:   "invalid baseURL or missing hostname",
			}
		}
		if !isAllowedAirgappedHost(u.Hostname()) {
			return &AirgappedViolationError{
				Profile:  name,
				Endpoint: prof.BaseURL,
				Reason:   fmt.Sprintf("host %q is not localhost, loopback, RFC1918/ULA private IP, or .local/.internal", u.Hostname()),
			}
		}
	}
	return nil
}

func isAllowedAirgappedHost(host string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if h == "" {
		return false
	}
	if h == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		return addr.IsLoopback() || addr.IsPrivate()
	}
	if strings.HasSuffix(h, ".local") && len(h) > len(".local") {
		return true
	}
	if strings.HasSuffix(h, ".internal") && len(h) > len(".internal") {
		return true
	}
	return false
}

func resolveKaisConfigDir(override string) string {
	if override != "" {
		return override
	}
	if env := os.Getenv("KAIS_CONFIG_DIR"); env != "" {
		return env
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "kais")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "kais")
	}
	return ""
}

func resolveK9sConfigDir(optOverride, cfgOverride string) string {
	if optOverride != "" {
		return optOverride
	}
	if cfgOverride != "" {
		return cfgOverride
	}
	if env := os.Getenv("K9S_CONFIG_DIR"); env != "" {
		return env
	}
	if xdg := os.Getenv("XDG_CONFIG_HOME"); xdg != "" {
		return filepath.Join(xdg, "k9s")
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".config", "k9s")
	}
	return ""
}

func discoverK9sFallbackReadOnly(k9sDir string) FallbackPaths {
	if k9sDir == "" {
		return FallbackPaths{}
	}
	info, err := os.Stat(k9sDir)
	if err != nil || !info.IsDir() {
		return FallbackPaths{}
	}
	out := FallbackPaths{K9sDir: k9sDir}
	if st, err := os.Stat(filepath.Join(k9sDir, "skins")); err == nil && st.IsDir() {
		out.SkinsDir = filepath.Join(k9sDir, "skins")
	}
	if isReadableFile(filepath.Join(k9sDir, "plugins.yaml")) {
		out.PluginsFile = filepath.Join(k9sDir, "plugins.yaml")
	}
	if isReadableFile(filepath.Join(k9sDir, "aliases.yaml")) {
		out.AliasesFile = filepath.Join(k9sDir, "aliases.yaml")
	}
	if isReadableFile(filepath.Join(k9sDir, "views.yaml")) {
		out.ViewsFile = filepath.Join(k9sDir, "views.yaml")
	}
	if isReadableFile(filepath.Join(k9sDir, "jumps.yaml")) {
		out.JumpsFile = filepath.Join(k9sDir, "jumps.yaml")
	}
	return out
}

func isReadableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}

func sortedProfileNames(profiles map[string]engine.ModelProfile) []string {
	names := make([]string, 0, len(profiles))
	for name := range profiles {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

func normalizeForJSONSchema(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[k] = normalizeForJSONSchema(item)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			out[fmt.Sprint(k)] = normalizeForJSONSchema(item)
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = normalizeForJSONSchema(item)
		}
		return out
	default:
		return val
	}
}

func toValidationError(err error) *ValidationError {
	var verr *jsonschema.ValidationError
	if !errors.As(err, &verr) {
		return &ValidationError{Message: err.Error()}
	}
	leaf := verr
	for len(leaf.Causes) > 0 {
		leaf = leaf.Causes[0]
	}
	field := strings.Join(leaf.InstanceLocation, ".")
	return &ValidationError{
		Field:   field,
		Message: leaf.Error(),
	}
}
