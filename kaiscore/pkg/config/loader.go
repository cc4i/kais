package config

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"net/http"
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
	UI          rawUIConfig          `yaml:"ui"`
}

type rawUIConfig struct {
	Mouse *bool `yaml:"mouse"`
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
	Preset         string            `yaml:"preset"`
	Transport      string            `yaml:"transport"`
	URL            string            `yaml:"url"`
	Command        string            `yaml:"command"`
	Args           []string          `yaml:"args"`
	EnvFrom        []string          `yaml:"envFrom"`
	APIKeyEnv      string            `yaml:"apiKeyEnv"`
	APIKeyHeader   string            `yaml:"apiKeyHeader"`
	AuthPrefix     *string           `yaml:"authPrefix"`
	BearerTokenEnv string            `yaml:"bearerTokenEnv"`
	Headers        map[string]string `yaml:"headers"`
	ReadOnly       *bool             `yaml:"readOnly"`
	TimeoutSeconds *int              `yaml:"timeoutSeconds"`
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
	cfg.ConfigDir = cfgDir
	cfgPath := filepath.Join(cfgDir, "kais.yaml")

	data, err := os.ReadFile(cfgPath) //nolint:gosec // cfgPath resolves locally via resolveKaisConfigDir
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
		UI: UIConfig{
			Mouse: true,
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
		dkEndpoint := strings.TrimSpace(raw.MCP.DeveloperKnowledge.Endpoint)
		if err := validateMCPHTTPURL("mcp.developerKnowledge.endpoint", raw.MCP.DeveloperKnowledge.Endpoint); err != nil {
			return err
		}
		cfg.MCP.DeveloperKnowledge.Endpoint = dkEndpoint
	}
	if strings.TrimSpace(raw.MCP.DeveloperKnowledge.APIKeyEnv) != "" {
		cfg.MCP.DeveloperKnowledge.APIKeyEnv = strings.TrimSpace(raw.MCP.DeveloperKnowledge.APIKeyEnv)
	}
	if len(raw.MCP.Servers) > 0 {
		servers, err := parseAndValidateMCPServers(raw.MCP.Servers, cfg.AI.Profiles, cfg.MCP.DeveloperKnowledge.APIKeyEnv)
		if err != nil {
			return err
		}
		cfg.MCP.Servers = servers
	}

	if raw.K9sFallback.Enabled != nil {
		cfg.K9sFallback.Enabled = *raw.K9sFallback.Enabled
	}
	cfg.K9sFallback.ConfigDir = raw.K9sFallback.ConfigDir
	if raw.UI.Mouse != nil {
		cfg.UI.Mouse = *raw.UI.Mouse
	}

	return nil
}

func parseAndValidateMCPServers(rawServers []rawMCPServerConfig, profiles map[string]engine.ModelProfile, devKnowledgeAPIKeyEnv string) ([]MCPServerConfig, error) {
	configuredSecretEnvs := make(map[string]struct{}, len(profiles)+1)
	for _, prof := range profiles {
		if k := strings.ToUpper(strings.TrimSpace(prof.APIKeyEnv)); k != "" {
			configuredSecretEnvs[k] = struct{}{}
		}
	}
	if k := strings.ToUpper(strings.TrimSpace(devKnowledgeAPIKeyEnv)); k != "" {
		configuredSecretEnvs[k] = struct{}{}
	}

	seenNames := make(map[string]struct{}, len(rawServers))
	out := make([]MCPServerConfig, 0, len(rawServers))
	for i, rs := range rawServers {
		prefix := fmt.Sprintf("mcp.servers[%d]", i)
		name := strings.TrimSpace(rs.Name)
		sanitized := SanitizeMCPIdentifier(name)
		if sanitized == "" {
			return nil, &ValidationError{Field: prefix + ".name", Message: "server name sanitizes to empty identifier"}
		}
		if sanitized == "devknowledge" {
			return nil, &ValidationError{Field: prefix + ".name", Message: `server name "devknowledge" is reserved`}
		}
		if _, dup := seenNames[sanitized]; dup {
			return nil, &ValidationError{Field: prefix + ".name", Message: fmt.Sprintf("duplicate sanitized server name %q", sanitized)}
		}
		seenNames[sanitized] = struct{}{}

		if rs.ReadOnly != nil && !*rs.ReadOnly {
			return nil, &ValidationError{Field: prefix + ".readOnly", Message: "mutating MCP servers (readOnly: false) are unsupported"}
		}

		preset := strings.TrimSpace(rs.Preset)
		if preset == "" {
			preset = MCPPresetCustom
		}
		switch preset {
		case MCPPresetCustom, MCPPresetPrometheus, MCPPresetLoki, MCPPresetArgoCD, MCPPresetPagerDuty, MCPPresetHubble:
		default:
			return nil, &ValidationError{Field: prefix + ".preset", Message: fmt.Sprintf("unsupported preset %q", preset)}
		}

		transport := strings.TrimSpace(rs.Transport)
		if transport == "" {
			transport = MCPTransportHTTP
		}
		switch transport {
		case MCPTransportHTTP, MCPTransportStdio:
		default:
			return nil, &ValidationError{Field: prefix + ".transport", Message: fmt.Sprintf("unsupported transport %q", transport)}
		}

		timeoutSeconds := DefaultMCPTimeoutSeconds
		if rs.TimeoutSeconds != nil {
			if *rs.TimeoutSeconds < 1 || *rs.TimeoutSeconds > 60 {
				return nil, &ValidationError{Field: prefix + ".timeoutSeconds", Message: "must be between 1 and 60"}
			}
			timeoutSeconds = *rs.TimeoutSeconds
		}

		if transport == MCPTransportStdio {
			if rs.URL != "" || rs.APIKeyEnv != "" || rs.APIKeyHeader != "" || rs.AuthPrefix != nil || rs.BearerTokenEnv != "" || len(rs.Headers) > 0 {
				return nil, &ValidationError{Field: prefix, Message: "stdio MCP servers must not configure HTTP fields"}
			}
			if containsCRLFNUL(rs.Command) {
				return nil, &ValidationError{Field: prefix + ".command", Message: "must not contain CR, LF, or NUL characters"}
			}
			cmd := strings.TrimSpace(rs.Command)
			if cmd == "" {
				return nil, &ValidationError{Field: prefix + ".command", Message: "command must not be empty for stdio transport"}
			}
			var args []string
			if len(rs.Args) > 0 {
				args = make([]string, len(rs.Args))
				for j, arg := range rs.Args {
					if containsCRLFNUL(arg) {
						return nil, &ValidationError{Field: fmt.Sprintf("%s.args[%d]", prefix, j), Message: "must not contain CR, LF, or NUL characters"}
					}
					args[j] = arg
				}
			}
			var envFrom []string
			if len(rs.EnvFrom) > 0 {
				envFrom = make([]string, len(rs.EnvFrom))
				for j, envName := range rs.EnvFrom {
					envClean := strings.TrimSpace(envName)
					if err := validateMCPEnvRef(fmt.Sprintf("%s.envFrom[%d]", prefix, j), envClean, configuredSecretEnvs); err != nil {
						return nil, err
					}
					envFrom[j] = envClean
				}
			}
			out = append(out, MCPServerConfig{
				Name:           name,
				Preset:         preset,
				Transport:      MCPTransportStdio,
				Command:        cmd,
				Args:           args,
				EnvFrom:        envFrom,
				ReadOnly:       true,
				TimeoutSeconds: timeoutSeconds,
			})
			continue
		}

		if rs.Command != "" || len(rs.Args) > 0 || len(rs.EnvFrom) > 0 {
			return nil, &ValidationError{Field: prefix, Message: "http MCP servers must not configure stdio fields"}
		}
		if err := validateMCPHTTPURL(prefix+".url", rs.URL); err != nil {
			return nil, err
		}

		apiKeyEnv := strings.TrimSpace(rs.APIKeyEnv)
		if apiKeyEnv != "" {
			if err := validateMCPEnvRef(prefix+".apiKeyEnv", apiKeyEnv, configuredSecretEnvs); err != nil {
				return nil, err
			}
		}
		bearerTokenEnv := strings.TrimSpace(rs.BearerTokenEnv)
		if bearerTokenEnv != "" {
			if err := validateMCPEnvRef(prefix+".bearerTokenEnv", bearerTokenEnv, configuredSecretEnvs); err != nil {
				return nil, err
			}
		}

		if containsCRLFNUL(rs.APIKeyHeader) {
			return nil, &ValidationError{Field: prefix + ".apiKeyHeader", Message: "must not contain CR, LF, or NUL characters"}
		}
		if rs.AuthPrefix != nil && containsCRLFNUL(*rs.AuthPrefix) {
			return nil, &ValidationError{Field: prefix + ".authPrefix", Message: "must not contain CR, LF, or NUL characters"}
		}

		apiKeyHeader := strings.TrimSpace(rs.APIKeyHeader)
		headerOverridden := apiKeyHeader != ""
		authPrefix := ""
		if rs.AuthPrefix != nil {
			authPrefix = *rs.AuthPrefix
		}
		defaultHeader, defaultPrefix := presetAuthDefaults(preset)
		if apiKeyEnv != "" {
			if apiKeyHeader == "" {
				apiKeyHeader = defaultHeader
			}
			if rs.AuthPrefix == nil && (!headerOverridden || strings.EqualFold(apiKeyHeader, defaultHeader)) {
				authPrefix = defaultPrefix
			}
		}

		usedHeaders := make(map[string]string, len(rs.Headers)+2)
		var hdrs map[string]string
		if len(rs.Headers) > 0 {
			keys := make([]string, 0, len(rs.Headers))
			for k := range rs.Headers {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			hdrs = make(map[string]string, len(rs.Headers))
			for _, k := range keys {
				v := rs.Headers[k]
				if containsCRLFNUL(k) || !isValidHTTPHeaderName(strings.TrimSpace(k)) {
					return nil, &ValidationError{Field: prefix + ".headers", Message: fmt.Sprintf("invalid HTTP header name %q", k)}
				}
				if containsCRLFNUL(v) {
					return nil, &ValidationError{Field: prefix + ".headers." + k, Message: "header value must not contain CR, LF, or NUL characters"}
				}
				canon := http.CanonicalHeaderKey(strings.TrimSpace(k))
				if IsForbiddenMCPHeader(canon) {
					return nil, &ValidationError{Field: prefix + ".headers." + k, Message: fmt.Sprintf("header %q is forbidden", canon)}
				}
				if prev, exists := usedHeaders[canon]; exists {
					return nil, &ValidationError{Field: prefix + ".headers." + k, Message: fmt.Sprintf("case-insensitive header collision on %q (already set by %s)", canon, prev)}
				}
				usedHeaders[canon] = "headers"
				hdrs[canon] = v
			}
		}

		if apiKeyHeader != "" {
			if !isValidHTTPHeaderName(apiKeyHeader) {
				return nil, &ValidationError{Field: prefix + ".apiKeyHeader", Message: fmt.Sprintf("invalid HTTP header name %q", apiKeyHeader)}
			}
			apiKeyHeader = http.CanonicalHeaderKey(apiKeyHeader)
			if IsForbiddenMCPHeader(apiKeyHeader) {
				return nil, &ValidationError{Field: prefix + ".apiKeyHeader", Message: fmt.Sprintf("header %q is forbidden", apiKeyHeader)}
			}
			if prev, exists := usedHeaders[apiKeyHeader]; exists {
				return nil, &ValidationError{Field: prefix + ".apiKeyHeader", Message: fmt.Sprintf("header collision on %q (already set by %s)", apiKeyHeader, prev)}
			}
			usedHeaders[apiKeyHeader] = "apiKeyHeader"
		}

		if bearerTokenEnv != "" {
			const authHeader = "Authorization"
			if prev, exists := usedHeaders[authHeader]; exists {
				return nil, &ValidationError{Field: prefix + ".bearerTokenEnv", Message: fmt.Sprintf("header collision on %q (already set by %s)", authHeader, prev)}
			}
			usedHeaders[authHeader] = "bearerTokenEnv"
		}

		out = append(out, MCPServerConfig{
			Name:           name,
			Preset:         preset,
			Transport:      MCPTransportHTTP,
			URL:            strings.TrimSpace(rs.URL),
			APIKeyEnv:      apiKeyEnv,
			APIKeyHeader:   apiKeyHeader,
			AuthPrefix:     authPrefix,
			BearerTokenEnv: bearerTokenEnv,
			Headers:        hdrs,
			ReadOnly:       true,
			TimeoutSeconds: timeoutSeconds,
		})
	}
	return out, nil
}

func presetAuthDefaults(preset string) (header, prefix string) {
	switch preset {
	case MCPPresetPrometheus, MCPPresetLoki, MCPPresetArgoCD, MCPPresetHubble:
		return "Authorization", "Bearer "
	case MCPPresetPagerDuty:
		return "Authorization", "Token token="
	default:
		return "X-Goog-Api-Key", ""
	}
}

func validateMCPEnvRef(field, envName string, configuredSecretEnvs map[string]struct{}) error {
	if IsForbiddenMCPEnvVar(envName) {
		return &ValidationError{Field: field, Message: fmt.Sprintf("environment variable %q is forbidden for MCP servers", envName)}
	}
	if _, blocked := configuredSecretEnvs[strings.ToUpper(envName)]; blocked {
		return &ValidationError{Field: field, Message: fmt.Sprintf("environment variable %q is reserved for configured AI/DeveloperKnowledge credentials", envName)}
	}
	return nil
}

func validateMCPHTTPURL(field, rawURL string) error {
	if containsCRLFNUL(rawURL) {
		return &ValidationError{Field: field, Message: "URL must not contain CR, LF, or NUL characters"}
	}
	trimmed := strings.TrimSpace(rawURL)
	u, err := url.Parse(trimmed)
	if err != nil {
		return &ValidationError{Field: field, Message: fmt.Sprintf("invalid URL %q", sanitizeURLForError(trimmed))}
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return &ValidationError{Field: field, Message: fmt.Sprintf("URL scheme %q is unsupported; only http and https are allowed", u.Scheme)}
	}
	if u.User != nil {
		return &ValidationError{Field: field, Message: fmt.Sprintf("URL %q must not embed credentials (userinfo)", sanitizeURLForError(trimmed))}
	}
	if u.Hostname() == "" {
		return &ValidationError{Field: field, Message: "URL must include a hostname"}
	}
	if IsCloudMetadataHost(u.Hostname()) {
		return &ValidationError{Field: field, Message: fmt.Sprintf("cloud metadata host %q is blocked", u.Hostname())}
	}
	return nil
}

func containsCRLFNUL(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func isValidHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		c := name[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			continue
		}
		switch c {
		case '!', '#', '$', '%', '&', '\'', '*', '+', '-', '.', '^', '_', '`', '|', '~':
			continue
		default:
			return false
		}
	}
	return true
}

var (
	reURLUserinfo = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s'"]+@`)
	reURLQuery    = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s'"]+?)\?[^\s'"]*`)
	reURLFragment = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s'"]*?)#[^\s'"]*`)
)

func sanitizeURLForError(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Scheme != "" {
		clone := *u
		if clone.User != nil {
			clone.User = url.User("<redacted>")
		}
		if clone.RawQuery != "" {
			clone.RawQuery = "<redacted>"
		}
		clone.Fragment = ""
		clone.RawFragment = ""
		return clone.String()
	}
	return sanitizeURLsInText(raw)
}

func sanitizeURLsInText(s string) string {
	s = reURLUserinfo.ReplaceAllString(s, "${1}<redacted>@")
	s = reURLQuery.ReplaceAllString(s, "${1}?<redacted>")
	s = reURLFragment.ReplaceAllString(s, "${1}")
	return s
}

func validateAirgappedMCPServers(servers []MCPServerConfig) error {
	for _, srv := range servers {
		if srv.Transport == MCPTransportStdio {
			continue
		}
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
				Endpoint: sanitizeURLForError(srv.URL),
				Reason:   "invalid MCP server URL or missing hostname",
			}
		}
		if !IsAllowedAirgappedHost(u.Hostname()) {
			return &AirgappedViolationError{
				Profile:  "mcp:" + srv.Name,
				Endpoint: sanitizeURLForError(srv.URL),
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
				Endpoint: sanitizeURLForError(prof.BaseURL),
				Reason:   "invalid baseURL or missing hostname",
			}
		}
		if !IsAllowedAirgappedHost(u.Hostname()) {
			return &AirgappedViolationError{
				Profile:  name,
				Endpoint: sanitizeURLForError(prof.BaseURL),
				Reason:   fmt.Sprintf("host %q is not localhost, loopback, RFC1918/ULA private IP, or .local/.internal", u.Hostname()),
			}
		}
	}
	return nil
}

// DefaultConfigDir returns the resolved kais configuration directory using KAIS_CONFIG_DIR, XDG_CONFIG_HOME, or ~/.config/kais.
func DefaultConfigDir() string {
	return resolveKaisConfigDir("")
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
		return &ValidationError{Message: sanitizeURLsInText(err.Error())}
	}
	leaf := verr
	for len(leaf.Causes) > 0 {
		leaf = leaf.Causes[0]
	}
	field := strings.Join(leaf.InstanceLocation, ".")
	msg := leaf.Error()
	if isURLField(field) && (strings.Contains(msg, "not valid 'uri'") || strings.Contains(msg, `not valid "uri"`)) {
		msg = "invalid URI format"
	} else {
		msg = sanitizeURLsInText(msg)
	}
	return &ValidationError{
		Field:   field,
		Message: msg,
	}
}

func isURLField(field string) bool {
	lower := strings.ToLower(field)
	return lower == "url" || strings.HasSuffix(lower, ".url") ||
		lower == "endpoint" || strings.HasSuffix(lower, ".endpoint") ||
		lower == "baseurl" || strings.HasSuffix(lower, ".baseurl")
}
