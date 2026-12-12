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
	"strconv"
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
	LocalExec   rawLocalExecConfig   `yaml:"localExec"`
	K9sFallback rawK9sFallbackConfig `yaml:"k9sFallback"`
	UI          rawUIConfig          `yaml:"ui"`
	Remote      rawRemoteConfig      `yaml:"remote"`
}

type rawLocalExecConfig struct {
	Enabled         *bool    `yaml:"enabled"`
	AllowedBinaries []string `yaml:"allowedBinaries"`
	TimeoutSeconds  *int     `yaml:"timeoutSeconds"`
}

type rawUIConfig struct {
	Mouse *bool `yaml:"mouse"`
}

type rawRemoteConfig struct {
	DefaultDebugImage string                            `yaml:"defaultDebugImage"`
	Hubble            rawHubbleRemoteConfig             `yaml:"hubble"`
	Contexts          map[string]rawRemoteContextConfig `yaml:"contexts"`
}

type rawHubbleRemoteConfig struct {
	AutoPortForward    *bool  `yaml:"autoPortForward"`
	TLS                bool   `yaml:"tls"`
	AutoCerts          bool   `yaml:"autoCerts"`
	CAFile             string `yaml:"caFile"`
	CertFile           string `yaml:"certFile"`
	KeyFile            string `yaml:"keyFile"`
	ServerName         string `yaml:"serverName"`
	InsecureSkipVerify bool   `yaml:"insecureSkipVerify"`
}

type rawRemoteContextConfig struct {
	Transport      string                 `yaml:"transport"`
	TimeoutSeconds *int                   `yaml:"timeoutSeconds"`
	SSH            *SSHTransportConfig    `yaml:"ssh"`
	SOCKS5         *SOCKS5TransportConfig `yaml:"socks5"`
	GCPIAP         *GCPIAPConfig          `yaml:"gcpIAP"`
	AWSSSM         *AWSSSMConfig          `yaml:"awsSSM"`
	Tailscale      *TailscaleConfig       `yaml:"tailscale"`
}

type rawMCPConfig struct {
	DeveloperKnowledge rawDevKnowledgeConfig `yaml:"developerKnowledge"`
	GCP                rawGCPMCPConfig       `yaml:"gcp"`
	Servers            []rawMCPServerConfig  `yaml:"servers"`
}

type rawGCPMCPConfig struct {
	Mode           string   `yaml:"mode"`
	Project        string   `yaml:"project"`
	Services       []string `yaml:"services"`
	TimeoutSeconds *int     `yaml:"timeoutSeconds"`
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
		if err := validateAirgappedRemote(cfg.Remote); err != nil {
			return nil, err
		}
	}

	if len(opts.FallbackSecrets) > 0 {
		cfg.FallbackSecrets = make(map[string]string, len(opts.FallbackSecrets))
		for k, v := range opts.FallbackSecrets {
			cfg.FallbackSecrets[k] = v
		}
	}

	if opts.AutoBootstrap && len(cfg.AI.Profiles) == 0 {
		applyAutoBootstrap(cfg, opts.OllamaProbe, opts.VertexProbe)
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
			GCP: GCPMCPConfig{
				Mode:           GCPMCPModeAuto,
				Services:       DefaultGCPMCPServices(),
				TimeoutSeconds: DefaultMCPTimeoutSeconds,
			},
		},
		LocalExec: LocalExecConfig{
			Enabled:         true,
			AllowedBinaries: DefaultLocalExecAllowedBinaries(),
			TimeoutSeconds:  DefaultLocalExecTimeoutSeconds,
		},
		K9sFallback: K9sFallbackConfig{
			Enabled: true,
		},
		UI: UIConfig{
			Mouse: true,
		},
		Remote: RemoteConfig{
			Hubble: HubbleRemoteConfig{
				AutoPortForward: true,
			},
			Contexts: map[string]RemoteContextConfig{},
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
			if prof.Provider == engine.ProviderVertex && strings.TrimSpace(prof.Location) == "" {
				prof.Location = DefaultAutoVertexLocation
			}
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
	if mode := strings.ToLower(strings.TrimSpace(raw.MCP.GCP.Mode)); mode != "" {
		switch mode {
		case GCPMCPModeAuto, GCPMCPModeEnabled, GCPMCPModeDisabled:
			cfg.MCP.GCP.Mode = mode
		default:
			return &ValidationError{Field: "mcp.gcp.mode", Message: fmt.Sprintf("unsupported mode %q", raw.MCP.GCP.Mode)}
		}
	}
	if proj := strings.TrimSpace(raw.MCP.GCP.Project); proj != "" {
		cfg.MCP.GCP.Project = proj
	}
	if raw.MCP.GCP.Services != nil {
		svcs := make([]string, 0, len(raw.MCP.GCP.Services))
		seen := make(map[string]struct{}, len(raw.MCP.GCP.Services))
		for _, s := range raw.MCP.GCP.Services {
			clean := strings.ToLower(strings.TrimSpace(s))
			if clean == "" {
				continue
			}
			if _, dup := seen[clean]; dup {
				continue
			}
			seen[clean] = struct{}{}
			svcs = append(svcs, clean)
		}
		cfg.MCP.GCP.Services = svcs
	}
	if raw.MCP.GCP.TimeoutSeconds != nil {
		if *raw.MCP.GCP.TimeoutSeconds < 1 || *raw.MCP.GCP.TimeoutSeconds > 60 {
			return &ValidationError{Field: "mcp.gcp.timeoutSeconds", Message: "must be between 1 and 60"}
		}
		cfg.MCP.GCP.TimeoutSeconds = *raw.MCP.GCP.TimeoutSeconds
	}
	if raw.LocalExec.Enabled != nil {
		cfg.LocalExec.Enabled = *raw.LocalExec.Enabled
	}
	if raw.LocalExec.AllowedBinaries != nil {
		bins := make([]string, 0, len(raw.LocalExec.AllowedBinaries))
		seen := make(map[string]struct{}, len(raw.LocalExec.AllowedBinaries))
		for _, b := range raw.LocalExec.AllowedBinaries {
			clean := strings.ToLower(strings.TrimSpace(b))
			if clean == "" {
				continue
			}
			if _, dup := seen[clean]; dup {
				continue
			}
			seen[clean] = struct{}{}
			bins = append(bins, clean)
		}
		cfg.LocalExec.AllowedBinaries = bins
	}
	if raw.LocalExec.TimeoutSeconds != nil {
		if *raw.LocalExec.TimeoutSeconds < 1 || *raw.LocalExec.TimeoutSeconds > 60 {
			return &ValidationError{Field: "localExec.timeoutSeconds", Message: "must be between 1 and 60"}
		}
		cfg.LocalExec.TimeoutSeconds = *raw.LocalExec.TimeoutSeconds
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

	remoteCfg, err := parseAndValidateRemote(raw.Remote, cfg.AI.Profiles, cfg.MCP.DeveloperKnowledge.APIKeyEnv)
	if err != nil {
		return err
	}
	cfg.Remote = remoteCfg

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
		if IsReservedMCPServerName(sanitized) {
			return nil, &ValidationError{Field: prefix + ".name", Message: fmt.Sprintf("server name %q is reserved", sanitized)}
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

func applyAutoBootstrap(cfg *Config, probe func(context.Context) (string, bool), vertexProbe func() (string, bool)) {
	if cfg == nil || len(cfg.AI.Profiles) > 0 {
		return
	}
	lookup := func(envName string) bool {
		if strings.TrimSpace(os.Getenv(envName)) != "" {
			return true
		}
		return strings.TrimSpace(cfg.FallbackSecrets[envName]) != ""
	}

	var priority []string
	register := func(prof engine.ModelProfile) {
		if cfg.AI.Profiles == nil {
			cfg.AI.Profiles = make(map[string]engine.ModelProfile, 4)
		}
		cfg.AI.Profiles[prof.Name] = prof
		priority = append(priority, prof.Name)
	}

	if !cfg.Airgapped {
		var geminiEnv string
		switch {
		case lookup("GEMINI_API_KEY"):
			geminiEnv = "GEMINI_API_KEY"
		case lookup("GOOGLE_API_KEY"):
			geminiEnv = "GOOGLE_API_KEY"
		}
		if geminiEnv != "" {
			register(engine.ModelProfile{ //nolint:gosec // env var name only, no credential value
				Name:      "auto-gemini",
				Provider:  engine.ProviderGemini,
				Model:     DefaultAutoGeminiModel,
				APIKeyEnv: geminiEnv,
			})
			cfg.AI.Profiles["auto-decision"] = engine.ModelProfile{ //nolint:gosec // env var name only, no credential value
				Name:      "auto-decision",
				Provider:  engine.ProviderGeminiDecision,
				Model:     DefaultAutoDecisionModel,
				APIKeyEnv: geminiEnv,
			}
			cfg.AI.System1Profile = "auto-decision"
		}
		if lookup("ANTHROPIC_API_KEY") {
			register(engine.ModelProfile{ //nolint:gosec // env var name only, no credential value
				Name:      "auto-anthropic",
				Provider:  engine.ProviderAnthropic,
				Model:     DefaultAutoAnthropicModel,
				APIKeyEnv: "ANTHROPIC_API_KEY",
			})
		}
		if lookup("OPENAI_API_KEY") {
			register(engine.ModelProfile{ //nolint:gosec // env var name only, no credential value
				Name:      "auto-openai",
				Provider:  engine.ProviderOpenAICompat,
				Model:     DefaultAutoOpenAIModel,
				BaseURL:   DefaultOpenAIBaseURL,
				APIKeyEnv: "OPENAI_API_KEY",
			})
		}
	}

	if probe != nil {
		if _, baseURL, ok := ResolveOllamaTagsURL(); ok {
			ctx, cancel := context.WithTimeout(context.Background(), ollamaProbeTimeout)
			model, found := probe(ctx)
			cancel()
			if found && strings.TrimSpace(model) != "" {
				if baseURL == "" {
					baseURL = DefaultOllamaBaseURL
				}
				register(engine.ModelProfile{
					Name:     "auto-ollama",
					Provider: engine.ProviderOpenAICompat,
					Model:    strings.TrimSpace(model),
					BaseURL:  baseURL,
				})
			}
		}
	}

	if !cfg.Airgapped && vertexProbe != nil {
		if project, ok := vertexProbe(); ok && IsValidGCPProjectID(project) {
			register(engine.ModelProfile{
				Name:     "auto-vertex",
				Provider: engine.ProviderVertex,
				Model:    DefaultAutoVertexModel,
				Project:  strings.TrimSpace(project),
				Location: DefaultAutoVertexLocation,
			})
		}
	}

	if len(priority) > 0 {
		primary := priority[0]
		cfg.AI.DefaultProfile = primary
		cfg.AI.System2Profile = primary
		cfg.AI.AutoBootstrapped = true
	}
}

// ResolveOllamaTagsURL resolves OLLAMA_HOST (or DefaultOllamaTagsURL when unset), validates
// scheme and loopback/private host safety, and returns normalized /api/tags and /v1 URLs.
func ResolveOllamaTagsURL() (tagsURL, baseURL string, ok bool) {
	raw := strings.TrimSpace(os.Getenv("OLLAMA_HOST"))
	if raw == "" {
		return DefaultOllamaTagsURL, DefaultOllamaBaseURL, true
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.User != nil {
		return "", "", false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", "", false
	}
	host := u.Hostname()
	if host == "" || !IsAllowedAirgappedHost(host) {
		return "", "", false
	}
	root := scheme + "://" + u.Host
	return root + "/api/tags", root + "/v1", true
}

// FilterChatOllamaModels sorts candidate Ollama model tags lexicographically and strips
// embedding-only model families so auto-bootstrap never binds an embedding model as chat.
func FilterChatOllamaModels(models []string) []string {
	out := make([]string, 0, len(models))
	seen := make(map[string]struct{}, len(models))
	for _, m := range models {
		trimmed := strings.TrimSpace(m)
		if trimmed == "" || isEmbeddingOllamaModel(trimmed) {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	sort.Strings(out)
	return out
}

func isEmbeddingOllamaModel(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	base := lower
	if idx := strings.IndexByte(lower, ':'); idx >= 0 {
		base = lower[:idx]
	}
	for _, candidate := range []string{lower, base} {
		if strings.Contains(candidate, "embed") {
			return true
		}
		for _, prefix := range []string{"bge-", "all-minilm", "mxbai-", "snowflake-arctic-embed"} {
			if strings.HasPrefix(candidate, prefix) {
				return true
			}
		}
	}
	return false
}

// DefaultOllamaProbe probes the resolved Ollama /api/tags endpoint with strict bounds.
func DefaultOllamaProbe(ctx context.Context) (string, bool) {
	tagsURL, _, ok := ResolveOllamaTagsURL()
	if !ok {
		return "", false
	}
	return ProbeOllamaTagsURL(ctx, tagsURL)
}

// ProbeOllamaModelsURL probes an Ollama /api/tags endpoint on a validated loopback or RFC1918/ULA
// host with zero redirects, a 300ms bound, and a 64 KiB body cap, returning filtered chat models.
func ProbeOllamaModelsURL(ctx context.Context, tagsURL string) ([]string, error) {
	u, err := url.Parse(strings.TrimSpace(tagsURL))
	if err != nil {
		return nil, err
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	host := normalizeHost(u.Hostname())
	if host == "" || !IsAllowedAirgappedHost(host) {
		return nil, fmt.Errorf("blocked non-local ollama host %q", u.Hostname())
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
				return nil, errors.New("ollama host lookup failed")
			}
			for _, ip := range ips {
				unmapped := ip.WithZone("").Unmap()
				if IsCloudMetadataHost(unmapped.String()) || (!unmapped.IsLoopback() && !unmapped.IsPrivate()) {
					return nil, errors.New("non-local ollama target blocked")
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
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("ollama returned status %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, ollamaProbeMaxBodyBytes+1))
	if err != nil || len(body) > ollamaProbeMaxBodyBytes {
		return nil, errors.New("ollama response unreadable or too large")
	}

	var parsed struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(parsed.Models))
	for _, m := range parsed.Models {
		if n := strings.TrimSpace(m.Name); n != "" {
			names = append(names, n)
		}
	}
	return FilterChatOllamaModels(names), nil
}

// ProbeOllamaTagsURL probes an Ollama /api/tags endpoint and returns the lexicographically first
// non-embedding chat model name.
func ProbeOllamaTagsURL(ctx context.Context, tagsURL string) (string, bool) {
	models, err := ProbeOllamaModelsURL(ctx, tagsURL)
	if err != nil || len(models) == 0 {
		return "", false
	}
	return models[0], true
}

const starterKaisYAML = `apiVersion: kais.io/v1alpha1
airgapped: false
policy:
  defaultMode: observe
redaction:
  mode: safe-projection
ai:
  defaultProfile: gemini
  system1Profile: gemini-decision
  system2Profile: gemini
  asyncEnrichment: true
  googleSearch: true
  profiles:
    gemini-decision:
      provider: gemini-decision
      model: ` + DefaultAutoDecisionModel + `
      apiKeyEnv: GEMINI_API_KEY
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

var (
	reSSHUser       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	reHostnameLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
	reDebugImageRef = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@-]{0,255}$`)
)

// ParseSSHEndpoint parses and validates an SSH [user@]host[:port] endpoint,
// rejecting cloud metadata/unspecified hosts, control characters, and out-of-range ports.
func ParseSSHEndpoint(raw string) (user, host, port string, err error) {
	if containsCRLFNUL(raw) {
		return "", "", "", errors.New("SSH endpoint must not contain CR, LF, or NUL characters")
	}
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", "", errors.New("SSH endpoint must not be empty")
	}
	if strings.ContainsAny(s, " \t") {
		return "", "", "", errors.New("SSH endpoint must not contain whitespace")
	}
	hostPort := s
	if u, rest, hasUser := strings.Cut(s, "@"); hasUser {
		if !reSSHUser.MatchString(u) {
			return "", "", "", fmt.Errorf("invalid SSH username %q", u)
		}
		if strings.Contains(rest, "@") {
			return "", "", "", errors.New("SSH endpoint must contain at most one '@'")
		}
		user = u
		hostPort = rest
	}
	if hostPort == "" {
		return "", "", "", errors.New("SSH endpoint missing host")
	}

	switch {
	case strings.HasPrefix(hostPort, "["):
		if strings.Contains(hostPort, "]:") {
			h, p, splitErr := net.SplitHostPort(hostPort)
			if splitErr != nil {
				return "", "", "", fmt.Errorf("invalid SSH host:port: %w", splitErr)
			}
			host, port = h, p
		} else if strings.HasSuffix(hostPort, "]") {
			host = hostPort[1 : len(hostPort)-1]
			port = "22"
		} else {
			return "", "", "", errors.New("invalid bracketed IPv6 SSH endpoint")
		}
	case strings.Count(hostPort, ":") == 1:
		h, p, splitErr := net.SplitHostPort(hostPort)
		if splitErr != nil {
			return "", "", "", fmt.Errorf("invalid SSH host:port: %w", splitErr)
		}
		host, port = h, p
	case strings.Count(hostPort, ":") == 0:
		host = hostPort
		port = "22"
	default:
		if _, parseErr := netip.ParseAddr(hostPort); parseErr != nil {
			return "", "", "", errors.New("invalid IPv6 SSH endpoint (wrap host:port in brackets)")
		}
		host = hostPort
		port = "22"
	}

	if err := validateRemoteHost("SSH host", host); err != nil {
		return "", "", "", err
	}
	if err := validatePortString(port); err != nil {
		return "", "", "", err
	}
	return user, host, port, nil
}

func validatePortString(port string) error {
	p, err := strconv.Atoi(strings.TrimSpace(port))
	if err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("port %q must be between 1 and 65535", port)
	}
	return nil
}

func validateRemoteHost(label, host string) error {
	if containsCRLFNUL(host) {
		return fmt.Errorf("%s must not contain CR, LF, or NUL characters", label)
	}
	h := normalizeHost(host)
	if h == "" {
		return fmt.Errorf("%s must not be empty", label)
	}
	if strings.HasPrefix(h, "-") {
		return fmt.Errorf("%s %q must not start with '-'", label, host)
	}
	if IsCloudMetadataHost(h) {
		return fmt.Errorf("%s %q targets a blocked cloud metadata or unspecified address", label, host)
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return nil
	}
	labels := strings.Split(h, ".")
	for _, lbl := range labels {
		if !reHostnameLabel.MatchString(lbl) {
			return fmt.Errorf("%s %q is not a valid IP or hostname", label, host)
		}
	}
	return nil
}

func expandHomePath(p string) (string, error) {
	cleaned := strings.TrimSpace(p)
	if strings.HasPrefix(cleaned, "~/") || cleaned == "~" {
		home, err := os.UserHomeDir()
		if err != nil || strings.TrimSpace(home) == "" {
			return "", errors.New("cannot resolve user home directory for '~' path")
		}
		if cleaned == "~" {
			return home, nil
		}
		return filepath.Join(home, cleaned[2:]), nil
	}
	return cleaned, nil
}

func validateRemoteFilePath(field, rawPath string, requirePrivateMode0600 bool) (string, error) {
	if containsCRLFNUL(rawPath) {
		return "", &ValidationError{Field: field, Message: "path must not contain CR, LF, or NUL characters"}
	}
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		return "", nil
	}
	expanded, err := expandHomePath(trimmed)
	if err != nil {
		return "", &ValidationError{Field: field, Message: err.Error()}
	}
	info, err := os.Lstat(expanded)
	if err != nil {
		return "", &ValidationError{Field: field, Message: fmt.Sprintf("cannot inspect file %q: %v", trimmed, err)}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", &ValidationError{Field: field, Message: fmt.Sprintf("symlink %q is not permitted", trimmed)}
	}
	if !info.Mode().IsRegular() {
		return "", &ValidationError{Field: field, Message: fmt.Sprintf("path %q must be a regular file", trimmed)}
	}
	if requirePrivateMode0600 && info.Mode().Perm()&0o077 != 0 {
		return "", &ValidationError{Field: field, Message: fmt.Sprintf("private key %q has permissive mode %#o (require 0600 or stricter)", trimmed, info.Mode().Perm())}
	}
	return expanded, nil
}

func parseAndValidateRemote(raw rawRemoteConfig, profiles map[string]engine.ModelProfile, devKnowledgeAPIKeyEnv string) (RemoteConfig, error) {
	out := RemoteConfig{
		Hubble: HubbleRemoteConfig{
			AutoPortForward:    true,
			TLS:                raw.Hubble.TLS,
			AutoCerts:          raw.Hubble.AutoCerts,
			ServerName:         strings.TrimSpace(raw.Hubble.ServerName),
			InsecureSkipVerify: raw.Hubble.InsecureSkipVerify,
		},
		Contexts: map[string]RemoteContextConfig{},
	}

	if img := strings.TrimSpace(raw.DefaultDebugImage); img != "" {
		if containsCRLFNUL(raw.DefaultDebugImage) || !reDebugImageRef.MatchString(img) {
			return RemoteConfig{}, &ValidationError{Field: "remote.defaultDebugImage", Message: fmt.Sprintf("invalid debug container image reference %q", img)}
		}
		out.DefaultDebugImage = img
	}

	if raw.Hubble.AutoPortForward != nil {
		out.Hubble.AutoPortForward = *raw.Hubble.AutoPortForward
	}
	if containsCRLFNUL(raw.Hubble.ServerName) || strings.ContainsAny(out.Hubble.ServerName, " \t") {
		return RemoteConfig{}, &ValidationError{Field: "remote.hubble.serverName", Message: "invalid TLS serverName"}
	}
	var err error
	if out.Hubble.CAFile, err = validateRemoteFilePath("remote.hubble.caFile", raw.Hubble.CAFile, false); err != nil {
		return RemoteConfig{}, err
	}
	if out.Hubble.CertFile, err = validateRemoteFilePath("remote.hubble.certFile", raw.Hubble.CertFile, false); err != nil {
		return RemoteConfig{}, err
	}
	if out.Hubble.KeyFile, err = validateRemoteFilePath("remote.hubble.keyFile", raw.Hubble.KeyFile, true); err != nil {
		return RemoteConfig{}, err
	}
	if (out.Hubble.CertFile == "") != (out.Hubble.KeyFile == "") {
		return RemoteConfig{}, &ValidationError{Field: "remote.hubble", Message: "certFile and keyFile must both be configured together for mTLS"}
	}

	if len(raw.Contexts) == 0 {
		return out, nil
	}

	configuredSecretEnvs := make(map[string]struct{}, len(profiles)+1)
	for _, prof := range profiles {
		if k := strings.ToUpper(strings.TrimSpace(prof.APIKeyEnv)); k != "" {
			configuredSecretEnvs[k] = struct{}{}
		}
	}
	if k := strings.ToUpper(strings.TrimSpace(devKnowledgeAPIKeyEnv)); k != "" {
		configuredSecretEnvs[k] = struct{}{}
	}

	ctxNames := make([]string, 0, len(raw.Contexts))
	for name := range raw.Contexts {
		ctxNames = append(ctxNames, name)
	}
	sort.Strings(ctxNames)

	for _, name := range ctxNames {
		rc := raw.Contexts[name]
		prefix := fmt.Sprintf("remote.contexts.%s", name)
		timeout := DefaultRemoteTimeoutSeconds
		if rc.TimeoutSeconds != nil {
			if *rc.TimeoutSeconds < 1 || *rc.TimeoutSeconds > 60 {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".timeoutSeconds", Message: "must be between 1 and 60"}
			}
			timeout = *rc.TimeoutSeconds
		}

		if err := validateTransportBlockExclusivity(prefix, rc); err != nil {
			return RemoteConfig{}, err
		}

		parsed := RemoteContextConfig{
			Transport:      rc.Transport,
			TimeoutSeconds: timeout,
		}
		switch rc.Transport {
		case RemoteTransportDirect:
		case RemoteTransportSSH:
			sshCfg := *rc.SSH
			if _, _, _, pErr := ParseSSHEndpoint(sshCfg.Bastion); pErr != nil {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".ssh.bastion", Message: pErr.Error()}
			}
			sshCfg.Bastion = strings.TrimSpace(sshCfg.Bastion)
			if len(sshCfg.JumpHosts) > 0 {
				jumps := make([]string, len(sshCfg.JumpHosts))
				for i, jh := range sshCfg.JumpHosts {
					if _, _, _, pErr := ParseSSHEndpoint(jh); pErr != nil {
						return RemoteConfig{}, &ValidationError{Field: fmt.Sprintf("%s.ssh.jumpHosts[%d]", prefix, i), Message: pErr.Error()}
					}
					jumps[i] = strings.TrimSpace(jh)
				}
				sshCfg.JumpHosts = jumps
			}
			if sshCfg.IdentityFile, err = validateRemoteFilePath(prefix+".ssh.identityFile", sshCfg.IdentityFile, true); err != nil {
				return RemoteConfig{}, err
			}
			if sshCfg.KnownHostsFile, err = validateRemoteFilePath(prefix+".ssh.knownHostsFile", sshCfg.KnownHostsFile, false); err != nil {
				return RemoteConfig{}, err
			}
			parsed.SSH = &sshCfg
		case RemoteTransportSOCKS5:
			s5 := *rc.SOCKS5
			s5.Address = strings.TrimSpace(s5.Address)
			h, p, splitErr := net.SplitHostPort(s5.Address)
			if splitErr != nil {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".socks5.address", Message: fmt.Sprintf("invalid host:port %q", s5.Address)}
			}
			if err := validateRemoteHost("SOCKS5 host", h); err != nil {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".socks5.address", Message: err.Error()}
			}
			if err := validatePortString(p); err != nil {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".socks5.address", Message: err.Error()}
			}
			if uEnv := strings.TrimSpace(s5.UsernameEnv); uEnv != "" {
				if err := validateMCPEnvRef(prefix+".socks5.usernameEnv", uEnv, configuredSecretEnvs); err != nil {
					return RemoteConfig{}, err
				}
				s5.UsernameEnv = uEnv
			}
			if pEnv := strings.TrimSpace(s5.PasswordEnv); pEnv != "" {
				if err := validateMCPEnvRef(prefix+".socks5.passwordEnv", pEnv, configuredSecretEnvs); err != nil {
					return RemoteConfig{}, err
				}
				s5.PasswordEnv = pEnv
			}
			parsed.SOCKS5 = &s5
		case RemoteTransportGCPIAP:
			iap := *rc.GCPIAP
			if containsCRLFNUL(iap.Project) || containsCRLFNUL(iap.Zone) || containsCRLFNUL(iap.Instance) {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".gcpIAP", Message: "fields must not contain CR, LF, or NUL"}
			}
			if iap.RemotePort < 1 || iap.RemotePort > 65535 {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".gcpIAP.remotePort", Message: "must be between 1 and 65535"}
			}
			parsed.GCPIAP = &iap
		case RemoteTransportAWSSSM:
			ssm := *rc.AWSSSM
			if containsCRLFNUL(ssm.Target) || containsCRLFNUL(ssm.RemoteHost) || containsCRLFNUL(ssm.Region) || containsCRLFNUL(ssm.Profile) {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".awsSSM", Message: "fields must not contain CR, LF, or NUL"}
			}
			if err := validateRemoteHost("awsSSM.remoteHost", ssm.RemoteHost); err != nil {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".awsSSM.remoteHost", Message: err.Error()}
			}
			if ssm.RemotePort < 1 || ssm.RemotePort > 65535 {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".awsSSM.remotePort", Message: "must be between 1 and 65535"}
			}
			if strings.HasPrefix(ssm.Profile, "-") {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".awsSSM.profile", Message: "profile must not start with '-'"}
			}
			parsed.AWSSSM = &ssm
		case RemoteTransportTailscale:
			ts := TailscaleConfig{SOCKS5Addr: DefaultTailscaleSOCKS5Addr}
			if rc.Tailscale != nil && strings.TrimSpace(rc.Tailscale.SOCKS5Addr) != "" {
				ts.SOCKS5Addr = strings.TrimSpace(rc.Tailscale.SOCKS5Addr)
			}
			h, p, splitErr := net.SplitHostPort(ts.SOCKS5Addr)
			if splitErr != nil {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".tailscale.socks5Addr", Message: fmt.Sprintf("invalid host:port %q", ts.SOCKS5Addr)}
			}
			if !isStrictLoopbackHost(h) {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".tailscale.socks5Addr", Message: fmt.Sprintf("host %q must be loopback (127.0.0.1, ::1, or localhost)", h)}
			}
			if err := validatePortString(p); err != nil {
				return RemoteConfig{}, &ValidationError{Field: prefix + ".tailscale.socks5Addr", Message: err.Error()}
			}
			parsed.Tailscale = &ts
		default:
			return RemoteConfig{}, &ValidationError{Field: prefix + ".transport", Message: fmt.Sprintf("unsupported remote transport %q", rc.Transport)}
		}
		out.Contexts[name] = parsed
	}
	return out, nil
}

func validateTransportBlockExclusivity(prefix string, rc rawRemoteContextConfig) error {
	hasSSH := rc.SSH != nil
	hasS5 := rc.SOCKS5 != nil
	hasIAP := rc.GCPIAP != nil
	hasSSM := rc.AWSSSM != nil
	hasTS := rc.Tailscale != nil

	switch rc.Transport {
	case RemoteTransportDirect:
		if hasSSH || hasS5 || hasIAP || hasSSM || hasTS {
			return &ValidationError{Field: prefix, Message: "direct transport must not configure transport-specific sub-blocks"}
		}
	case RemoteTransportSSH:
		if !hasSSH {
			return &ValidationError{Field: prefix + ".ssh", Message: "ssh transport requires ssh configuration"}
		}
		if hasS5 || hasIAP || hasSSM || hasTS {
			return &ValidationError{Field: prefix, Message: "ssh transport must not configure non-ssh sub-blocks"}
		}
	case RemoteTransportSOCKS5:
		if !hasS5 {
			return &ValidationError{Field: prefix + ".socks5", Message: "socks5 transport requires socks5 configuration"}
		}
		if hasSSH || hasIAP || hasSSM || hasTS {
			return &ValidationError{Field: prefix, Message: "socks5 transport must not configure non-socks5 sub-blocks"}
		}
	case RemoteTransportGCPIAP:
		if !hasIAP {
			return &ValidationError{Field: prefix + ".gcpIAP", Message: "gcp-iap transport requires gcpIAP configuration"}
		}
		if hasSSH || hasS5 || hasSSM || hasTS {
			return &ValidationError{Field: prefix, Message: "gcp-iap transport must not configure non-gcpIAP sub-blocks"}
		}
	case RemoteTransportAWSSSM:
		if !hasSSM {
			return &ValidationError{Field: prefix + ".awsSSM", Message: "aws-ssm transport requires awsSSM configuration"}
		}
		if hasSSH || hasS5 || hasIAP || hasTS {
			return &ValidationError{Field: prefix, Message: "aws-ssm transport must not configure non-awsSSM sub-blocks"}
		}
	case RemoteTransportTailscale:
		if hasSSH || hasS5 || hasIAP || hasSSM {
			return &ValidationError{Field: prefix, Message: "tailscale transport must not configure non-tailscale sub-blocks"}
		}
	}
	return nil
}

func isStrictLoopbackHost(host string) bool {
	h := normalizeHost(host)
	if h == "" || IsCloudMetadataHost(h) {
		return false
	}
	if h == "localhost" {
		return true
	}
	addr, err := netip.ParseAddr(h)
	return err == nil && addr.WithZone("").Unmap().IsLoopback()
}

func validateAirgappedRemote(remote RemoteConfig) error {
	if len(remote.Contexts) == 0 {
		return nil
	}
	names := make([]string, 0, len(remote.Contexts))
	for name := range remote.Contexts {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		rc := remote.Contexts[name]
		switch rc.Transport {
		case RemoteTransportGCPIAP, RemoteTransportAWSSSM:
			return &AirgappedViolationError{
				Profile:  "remote:" + name,
				Endpoint: rc.Transport,
				Reason:   fmt.Sprintf("cloud tunnel transport %q is blocked in --airgapped mode", rc.Transport),
			}
		case RemoteTransportSSH:
			if rc.SSH == nil {
				continue
			}
			endpoints := append([]string{rc.SSH.Bastion}, rc.SSH.JumpHosts...)
			for _, ep := range endpoints {
				_, host, _, err := ParseSSHEndpoint(ep)
				if err != nil || !IsAllowedAirgappedHost(host) {
					return &AirgappedViolationError{
						Profile:  "remote:" + name,
						Endpoint: host,
						Reason:   fmt.Sprintf("SSH host %q is not localhost, loopback, RFC1918/ULA private IP, or .local/.internal", host),
					}
				}
			}
		case RemoteTransportSOCKS5:
			if rc.SOCKS5 == nil {
				continue
			}
			host, _, err := net.SplitHostPort(rc.SOCKS5.Address)
			if err != nil || !IsAllowedAirgappedHost(host) {
				return &AirgappedViolationError{
					Profile:  "remote:" + name,
					Endpoint: host,
					Reason:   fmt.Sprintf("SOCKS5 host %q is not localhost, loopback, RFC1918/ULA private IP, or .local/.internal", host),
				}
			}
		}
	}
	return nil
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
		if prof.Provider == engine.ProviderVertex {
			return &AirgappedViolationError{
				Profile:  name,
				Endpoint: prof.BaseURL,
				Reason:   "vertex AI provider is blocked in airgapped mode",
			}
		}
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
