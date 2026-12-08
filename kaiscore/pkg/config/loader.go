package config

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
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

	if opts.AutoBootstrap && len(cfg.AI.Profiles) == 0 {
		applyAutoBootstrap(cfg, opts.OllamaProbe)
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
	return redact.SanitizeURLsInText(raw)
}

func sanitizeURLsInText(s string) string {
	return redact.SanitizeURLsInText(s)
}

const (
	ollamaProbeTimeout      = 300 * time.Millisecond
	ollamaProbeMaxBodyBytes = 64 * 1024
)

func applyAutoBootstrap(cfg *Config, probe func(context.Context) (string, bool)) {
	if cfg == nil || len(cfg.AI.Profiles) > 0 {
		return
	}
	if !cfg.Airgapped {
		if strings.TrimSpace(os.Getenv("GEMINI_API_KEY")) != "" {
			setAutoProfile(cfg, engine.ModelProfile{
				Name:      "auto-gemini",
				Provider:  engine.ProviderGemini,
				Model:     DefaultAutoGeminiModel,
				APIKeyEnv: "GEMINI_API_KEY",
			})
			return
		}
		if strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")) != "" {
			setAutoProfile(cfg, engine.ModelProfile{
				Name:      "auto-gemini",
				Provider:  engine.ProviderGemini,
				Model:     DefaultAutoGeminiModel,
				APIKeyEnv: "GOOGLE_API_KEY",
			})
			return
		}
		if strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY")) != "" {
			setAutoProfile(cfg, engine.ModelProfile{
				Name:      "auto-anthropic",
				Provider:  engine.ProviderAnthropic,
				Model:     DefaultAutoAnthropicModel,
				APIKeyEnv: "ANTHROPIC_API_KEY",
			})
			return
		}
	}
	if probe != nil {
		ctx, cancel := context.WithTimeout(context.Background(), ollamaProbeTimeout)
		defer cancel()
		if model, ok := probe(ctx); ok && strings.TrimSpace(model) != "" {
			setAutoProfile(cfg, engine.ModelProfile{
				Name:     "auto-ollama",
				Provider: engine.ProviderOpenAICompat,
				Model:    strings.TrimSpace(model),
				BaseURL:  DefaultOllamaBaseURL,
			})
		}
	}
}

func setAutoProfile(cfg *Config, prof engine.ModelProfile) {
	if cfg.AI.Profiles == nil {
		cfg.AI.Profiles = make(map[string]engine.ModelProfile, 1)
	}
	cfg.AI.Profiles[prof.Name] = prof
	cfg.AI.DefaultProfile = prof.Name
	cfg.AI.System2Profile = prof.Name
	cfg.AI.AutoBootstrapped = true
}

// DefaultOllamaProbe probes the loopback Ollama /api/tags endpoint with strict bounds.
func DefaultOllamaProbe(ctx context.Context) (string, bool) {
	return ProbeOllamaTagsURL(ctx, DefaultOllamaTagsURL)
}

// ProbeOllamaTagsURL probes an Ollama /api/tags endpoint strictly on loopback with zero redirects,
// a 300ms bound, and a 64 KiB body cap, returning the lexicographically first model name.
func ProbeOllamaTagsURL(ctx context.Context, tagsURL string) (string, bool) {
	u, err := url.Parse(strings.TrimSpace(tagsURL))
	if err != nil {
		return "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", false
	}
	host := normalizeHost(u.Hostname())
	if host == "" {
		return "", false
	}
	if host != "localhost" {
		addr, parseErr := netip.ParseAddr(host)
		if parseErr != nil || !addr.WithZone("").Unmap().IsLoopback() {
			return "", false
		}
	}

	probeCtx, cancel := context.WithTimeout(ctx, ollamaProbeTimeout)
	defer cancel()

	dialer := &net.Dialer{Timeout: ollamaProbeTimeout}
	transport := &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(dctx context.Context, network, addr string) (net.Conn, error) {
			h, port, splitErr := net.SplitHostPort(addr)
			if splitErr != nil {
				return nil, splitErr
			}
			ips, lookupErr := net.DefaultResolver.LookupNetIP(dctx, "ip", h)
			if lookupErr != nil || len(ips) == 0 {
				return nil, errors.New("loopback lookup failed")
			}
			for _, ip := range ips {
				unmapped := ip.WithZone("").Unmap()
				if !unmapped.IsLoopback() {
					return nil, errors.New("non-loopback ollama target blocked")
				}
			}
			var lastErr error
			for _, ip := range ips {
				conn, dialErr := dialer.DialContext(dctx, network, net.JoinHostPort(ip.WithZone("").Unmap().String(), port))
				if dialErr == nil {
					return conn, nil
				}
				lastErr = dialErr
				if dctx.Err() != nil {
					return nil, dctx.Err()
				}
			}
			return nil, lastErr
		},
	}
	defer transport.CloseIdleConnections()

	client := &http.Client{
		Timeout:   ollamaProbeTimeout,
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", false
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", false
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return "", false
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ollamaProbeMaxBodyBytes+1))
	if err != nil || len(body) > ollamaProbeMaxBodyBytes {
		return "", false
	}

	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", false
	}
	names := make([]string, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		if n := strings.TrimSpace(m.Name); n != "" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return "", false
	}
	sort.Strings(names)
	return names[0], true
}

const starterKaisYAML = `apiVersion: kais.io/v1alpha1
airgapped: false
policy:
  defaultMode: observe
redaction:
  mode: safe-projection
ai:
  defaultProfile: gemini
  system2Profile: gemini
  asyncEnrichment: true
  googleSearch: true
  profiles:
    gemini:
      provider: gemini
      model: ` + DefaultAutoGeminiModel + `
      apiKeyEnv: GEMINI_API_KEY
    anthropic:
      provider: anthropic
      model: ` + DefaultAutoAnthropicModel + `
      apiKeyEnv: ANTHROPIC_API_KEY
    # Uncomment for local Ollama (works in --airgapped mode):
    # local-ollama:
    #   provider: openai-compat
    #   model: gemma-4-26b-a4b-it
    #   baseURL: ` + DefaultOllamaBaseURL + `
mcp:
  developerKnowledge:
    enabled: true
`

// WriteStarterConfig writes a schema-valid starter kais.yaml (mode 0600, apiKeyEnv names only)
// into dir, rejecting symlinked leaf config directories and symlink/non-regular target paths.
func WriteStarterConfig(dir string, force bool) (string, error) {
	resolved := strings.TrimSpace(dir)
	if resolved == "" {
		resolved = DefaultConfigDir()
	}
	if resolved == "" {
		return "", errors.New("cannot resolve kais config directory")
	}
	resolved = filepath.Clean(resolved)

	if info, err := os.Lstat(resolved); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return "", fmt.Errorf("refusing to write starter config into symlinked config directory %s", resolved)
		}
		if !info.IsDir() {
			return "", fmt.Errorf("config path %s is not a directory", resolved)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect config directory %s: %w", resolved, err)
	}

	if err := os.MkdirAll(resolved, 0o700); err != nil {
		return "", fmt.Errorf("create config directory %s: %w", resolved, err)
	}
	if info, err := os.Lstat(resolved); err != nil {
		return "", fmt.Errorf("verify config directory %s: %w", resolved, err)
	} else if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("refusing to write starter config into symlinked or non-directory path %s", resolved)
	}

	target := filepath.Join(resolved, "kais.yaml")
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", fmt.Errorf("refusing to overwrite symlink or non-regular file %s", target)
		}
		if !force {
			return "", fmt.Errorf("starter config already exists at %s (re-run with --force to overwrite)", target)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect %s: %w", target, err)
	}

	if !force {
		f, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // target validated locally against symlinks
		if err != nil {
			return "", fmt.Errorf("create %s: %w", target, err)
		}
		if _, err := f.WriteString(starterKaisYAML); err != nil {
			_ = f.Close()
			_ = os.Remove(target)
			return "", fmt.Errorf("write %s: %w", target, err)
		}
		if err := f.Sync(); err != nil {
			_ = f.Close()
			_ = os.Remove(target)
			return "", fmt.Errorf("sync %s: %w", target, err)
		}
		if err := f.Close(); err != nil {
			_ = os.Remove(target)
			return "", fmt.Errorf("close %s: %w", target, err)
		}
		return target, nil
	}

	tmp, err := os.CreateTemp(resolved, ".kais.yaml.tmp-*")
	if err != nil {
		return "", fmt.Errorf("create temp starter config in %s: %w", resolved, err)
	}
	tmpPath := tmp.Name()
	cleanupTmp := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanupTmp()
		return "", fmt.Errorf("chmod temp starter config: %w", err)
	}
	if _, err := tmp.WriteString(starterKaisYAML); err != nil {
		cleanupTmp()
		return "", fmt.Errorf("write temp starter config: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanupTmp()
		return "", fmt.Errorf("sync temp starter config: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("close temp starter config: %w", err)
	}
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			_ = os.Remove(tmpPath)
			return "", fmt.Errorf("refusing to overwrite symlink or non-regular file %s", target)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("re-verify %s: %w", target, err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("replace %s: %w", target, err)
	}
	return target, nil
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
