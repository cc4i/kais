// Package config loads, validates, and resolves kais.yaml (kais.io/v1alpha1)
// alongside read-only discovery of legacy k9s user assets.
package config

import (
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"strings"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// APIVersionV1Alpha1 is the canonical schema apiVersion for kais.yaml.
const (
	APIVersionV1Alpha1 = "kais.io/v1alpha1"
	// DefaultDeveloperKnowledgeMCPEndpoint is the official Google Developer Knowledge Streamable HTTP MCP URL.
	DefaultDeveloperKnowledgeMCPEndpoint = "https://developerknowledge.googleapis.com/mcp"
	// DefaultDeveloperKnowledgeAPIKeyEnv is the default env var holding the Developer Knowledge API key.
	DefaultDeveloperKnowledgeAPIKeyEnv = "GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY"
	// FallbackDeveloperKnowledgeAPIKeyEnv is the upstream fallback env var holding the Developer Knowledge API key.
	FallbackDeveloperKnowledgeAPIKeyEnv = "DEVELOPERKNOWLEDGE_API_KEY"

	// MCP transport modes.
	MCPTransportHTTP  = "http"
	MCPTransportStdio = "stdio"

	// MCP connector presets.
	MCPPresetCustom     = "custom"
	MCPPresetPrometheus = "prometheus"
	MCPPresetLoki       = "loki"
	MCPPresetArgoCD     = "argocd"
	MCPPresetPagerDuty  = "pagerduty"
	MCPPresetHubble     = "hubble"

	// Managed Google Cloud MCP presets (internal/managed connectors only; not allowed on mcp.servers[].preset).
	MCPPresetGCPGKE        = "gcp-gke"
	MCPPresetGCPMonitoring = "gcp-monitoring"
	MCPPresetGCPLogging    = "gcp-logging"
	MCPPresetGCPCompute    = "gcp-compute"

	// Managed Google Cloud MCP activation modes.
	GCPMCPModeAuto     = "auto"
	GCPMCPModeEnabled  = "enabled"
	GCPMCPModeDisabled = "disabled"

	// DefaultMCPTimeoutSeconds is the default per-call MCP request timeout.
	DefaultMCPTimeoutSeconds = 15
	// DefaultLocalExecTimeoutSeconds is the default per-command local CLI execution timeout.
	DefaultLocalExecTimeoutSeconds = 15

	// Default auto-bootstrap models and local Ollama endpoints (used only when LoadOptions.AutoBootstrap is enabled).
	DefaultAutoDecisionModel  = "gemini-decision-1"
	DefaultAutoGeminiModel    = "gemini-3.8-flash"
	DefaultAutoAnthropicModel = "claude-sonnet-5"
	DefaultAutoOpenAIModel    = "gpt-5.4"
	DefaultOpenAIBaseURL      = "https://api.openai.com/v1"
	DefaultAutoVertexModel    = "gemini-3.8-flash"
	DefaultAutoVertexLocation = "global"
	DefaultOllamaBaseURL      = "http://127.0.0.1:11434/v1"
	DefaultOllamaTagsURL      = "http://127.0.0.1:11434/api/tags"
	CredentialsFileName       = "credentials.yaml"

	// Remote private transport modes configured per kube context.
	RemoteTransportDirect    = "direct"
	RemoteTransportSSH       = "ssh"
	RemoteTransportSOCKS5    = "socks5"
	RemoteTransportGCPIAP    = "gcp-iap"
	RemoteTransportAWSSSM    = "aws-ssm"
	RemoteTransportTailscale = "tailscale"

	// Default remote transport and debug settings.
	DefaultRemoteTimeoutSeconds = 15
	DefaultTailscaleSOCKS5Addr  = "127.0.0.1:1055"
	DefaultDebugImage           = "busybox:1.36"
)

// LoadOptions controls configuration paths and CLI security overrides.
type LoadOptions struct {
	ConfigDir       string // overrides KAIS_CONFIG_DIR / XDG_CONFIG_HOME/kais
	K9sConfigDir    string // overrides K9S_CONFIG_DIR / XDG_CONFIG_HOME/k9s
	Airgapped       bool   // CLI --airgapped override (OR'd with file airgapped)
	ReadOnly        bool   // CLI --readonly override (forces PolicyObserve)
	AutoBootstrap   bool   // opt-in ephemeral AI profile bootstrap when no profiles are configured
	FallbackSecrets map[string]string
	OllamaProbe     func(context.Context) (string, bool)
	VertexProbe     func() (project string, ok bool)
}

// PolicyConfig configures cluster write guardrails globally and per context.
type PolicyConfig struct {
	DefaultMode      engine.PolicyMode            `json:"defaultMode" yaml:"defaultMode"`
	ContextOverrides map[string]engine.PolicyMode `json:"contextOverrides,omitempty" yaml:"contextOverrides,omitempty"`
}

// ModeForContext returns the effective PolicyMode for contextName.
func (p PolicyConfig) ModeForContext(contextName string) engine.PolicyMode {
	if m, ok := p.ContextOverrides[contextName]; ok {
		return m
	}
	return p.DefaultMode
}

// RedactionConfig configures SafeProjection and custom redaction regexes.
type RedactionConfig struct {
	Mode             engine.RedactionMode `json:"mode" yaml:"mode"`
	AllowDeepContext bool                 `json:"allowDeepContext" yaml:"allowDeepContext"`
	CustomPatterns   []string             `json:"customPatterns,omitempty" yaml:"customPatterns,omitempty"`
}

// AIConfig configures System 1 decision routing, System 2 deep reasoning, and model profiles.
type AIConfig struct {
	DefaultProfile   string                         `json:"defaultProfile,omitempty" yaml:"defaultProfile,omitempty"`
	System1Profile   string                         `json:"system1Profile,omitempty" yaml:"system1Profile,omitempty"`
	System2Profile   string                         `json:"system2Profile,omitempty" yaml:"system2Profile,omitempty"`
	AsyncEnrichment  bool                           `json:"asyncEnrichment" yaml:"asyncEnrichment"`
	GoogleSearch     bool                           `json:"googleSearch" yaml:"googleSearch"`
	Profiles         map[string]engine.ModelProfile `json:"profiles,omitempty" yaml:"profiles,omitempty"`
	AutoBootstrapped bool                           `json:"autoBootstrapped,omitempty" yaml:"-"`
}

// DeveloperKnowledgeConfig configures the managed Google Developer Knowledge MCP connection.
type DeveloperKnowledgeConfig struct {
	Enabled   bool   `json:"enabled" yaml:"enabled"`
	Endpoint  string `json:"endpoint,omitempty" yaml:"endpoint,omitempty"`
	APIKeyEnv string `json:"apiKeyEnv,omitempty" yaml:"apiKeyEnv,omitempty"`
}

// MCPServerConfig configures an optional read-only Streamable HTTP or local stdio MCP server for System 2.
type MCPServerConfig struct {
	Name           string            `json:"name" yaml:"name"`
	Preset         string            `json:"preset,omitempty" yaml:"preset,omitempty"`
	Transport      string            `json:"transport,omitempty" yaml:"transport,omitempty"`
	URL            string            `json:"url,omitempty" yaml:"url,omitempty"`
	Command        string            `json:"command,omitempty" yaml:"command,omitempty"`
	Args           []string          `json:"args,omitempty" yaml:"args,omitempty"`
	EnvFrom        []string          `json:"envFrom,omitempty" yaml:"envFrom,omitempty"`
	APIKeyEnv      string            `json:"apiKeyEnv,omitempty" yaml:"apiKeyEnv,omitempty"`
	APIKeyHeader   string            `json:"apiKeyHeader,omitempty" yaml:"apiKeyHeader,omitempty"`
	AuthPrefix     string            `json:"authPrefix,omitempty" yaml:"authPrefix,omitempty"`
	BearerTokenEnv string            `json:"bearerTokenEnv,omitempty" yaml:"bearerTokenEnv,omitempty"`
	Headers        map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`
	ReadOnly       bool              `json:"readOnly" yaml:"readOnly"`
	TimeoutSeconds int               `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
}

// GCPMCPConfig configures Google Cloud's default 4-pack managed remote Streamable HTTP MCP servers.
type GCPMCPConfig struct {
	Mode           string   `json:"mode,omitempty" yaml:"mode,omitempty"`
	Project        string   `json:"project,omitempty" yaml:"project,omitempty"`
	Services       []string `json:"services,omitempty" yaml:"services,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
}

// LocalExecConfig configures policy-gated direct-argv execution of allowlisted local SRE CLI binaries.
type LocalExecConfig struct {
	Enabled         bool     `json:"enabled" yaml:"enabled"`
	AllowedBinaries []string `json:"allowedBinaries,omitempty" yaml:"allowedBinaries,omitempty"`
	TimeoutSeconds  int      `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
}

// DefaultGCPMCPServices returns the canonical default 4-pack Google Cloud managed MCP service names.
func DefaultGCPMCPServices() []string {
	return []string{"gke", "monitoring", "logging", "compute"}
}

// DefaultLocalExecAllowedBinaries returns the canonical 6-binary allowlist for run_local_command.
func DefaultLocalExecAllowedBinaries() []string {
	return []string{"kubectl", "gcloud", "helm", "istioctl", "cilium", "hubble"}
}

// IsReservedMCPServerName reports whether sanitized collides with a managed built-in MCP connector.
func IsReservedMCPServerName(sanitized string) bool {
	switch strings.ToLower(strings.TrimSpace(sanitized)) {
	case "devknowledge",
		"gcp_gke", "gcp-gke",
		"gcp_monitoring", "gcp-monitoring",
		"gcp_logging", "gcp-logging",
		"gcp_compute", "gcp-compute":
		return true
	default:
		return false
	}
}

// MCPConfig configures external MCP documentation and diagnostic toolsets.
type MCPConfig struct {
	DeveloperKnowledge DeveloperKnowledgeConfig `json:"developerKnowledge" yaml:"developerKnowledge"`
	GCP                GCPMCPConfig             `json:"gcp" yaml:"gcp"`
	Servers            []MCPServerConfig        `json:"servers,omitempty" yaml:"servers,omitempty"`
}

// K9sFallbackConfig controls read-only discovery of legacy ~/.config/k9s assets.
type K9sFallbackConfig struct {
	Enabled   bool   `json:"enabled" yaml:"enabled"`
	ConfigDir string `json:"configDir,omitempty" yaml:"configDir,omitempty"`
}

// FallbackPaths records existing readable paths discovered under a legacy k9s directory.
type FallbackPaths struct {
	K9sDir      string
	SkinsDir    string
	PluginsFile string
	AliasesFile string
	ViewsFile   string
	JumpsFile   string
}

// UIConfig configures optional TUI interaction settings.
type UIConfig struct {
	Mouse bool `json:"mouse" yaml:"mouse"`
}

// HubbleRemoteConfig configures Hubble Relay auto-port-forward and TLS/mTLS settings.
type HubbleRemoteConfig struct {
	AutoPortForward    bool   `json:"autoPortForward" yaml:"autoPortForward"`
	TLS                bool   `json:"tls" yaml:"tls"`
	AutoCerts          bool   `json:"autoCerts" yaml:"autoCerts"`
	CAFile             string `json:"caFile,omitempty" yaml:"caFile,omitempty"`
	CertFile           string `json:"certFile,omitempty" yaml:"certFile,omitempty"`
	KeyFile            string `json:"keyFile,omitempty" yaml:"keyFile,omitempty"`
	ServerName         string `json:"serverName,omitempty" yaml:"serverName,omitempty"`
	InsecureSkipVerify bool   `json:"insecureSkipVerify" yaml:"insecureSkipVerify"`
}

// SSHTransportConfig configures multi-hop SSH bastion tunneling for rest.Config.Dial.
type SSHTransportConfig struct {
	Bastion        string   `json:"bastion" yaml:"bastion"`
	JumpHosts      []string `json:"jumpHosts,omitempty" yaml:"jumpHosts,omitempty"`
	IdentityFile   string   `json:"identityFile,omitempty" yaml:"identityFile,omitempty"`
	KnownHostsFile string   `json:"knownHostsFile,omitempty" yaml:"knownHostsFile,omitempty"`
}

// SOCKS5TransportConfig configures SOCKS5 proxy tunneling using env-var auth references.
type SOCKS5TransportConfig struct {
	Address     string `json:"address" yaml:"address"`
	UsernameEnv string `json:"usernameEnv,omitempty" yaml:"usernameEnv,omitempty"`
	PasswordEnv string `json:"passwordEnv,omitempty" yaml:"passwordEnv,omitempty"`
}

// GCPIAPConfig configures zero-SDK gcloud IAP TCP tunneling parameters.
type GCPIAPConfig struct {
	Project    string `json:"project" yaml:"project"`
	Zone       string `json:"zone" yaml:"zone"`
	Instance   string `json:"instance" yaml:"instance"`
	RemotePort int    `json:"remotePort" yaml:"remotePort"`
}

// AWSSSMConfig configures zero-SDK AWS SSM port-forwarding session parameters.
type AWSSSMConfig struct {
	Target     string `json:"target" yaml:"target"`
	RemoteHost string `json:"remoteHost" yaml:"remoteHost"`
	RemotePort int    `json:"remotePort" yaml:"remotePort"`
	Region     string `json:"region,omitempty" yaml:"region,omitempty"`
	Profile    string `json:"profile,omitempty" yaml:"profile,omitempty"`
}

// TailscaleConfig configures local loopback Tailscale SOCKS5 tunneling.
type TailscaleConfig struct {
	SOCKS5Addr string `json:"socks5Addr,omitempty" yaml:"socks5Addr,omitempty"`
}

// RemoteContextConfig binds one kube context name to a private remote transport hook.
type RemoteContextConfig struct {
	Transport      string                 `json:"transport" yaml:"transport"`
	TimeoutSeconds int                    `json:"timeoutSeconds,omitempty" yaml:"timeoutSeconds,omitempty"`
	SSH            *SSHTransportConfig    `json:"ssh,omitempty" yaml:"ssh,omitempty"`
	SOCKS5         *SOCKS5TransportConfig `json:"socks5,omitempty" yaml:"socks5,omitempty"`
	GCPIAP         *GCPIAPConfig          `json:"gcpIAP,omitempty" yaml:"gcpIAP,omitempty"`
	AWSSSM         *AWSSSMConfig          `json:"awsSSM,omitempty" yaml:"awsSSM,omitempty"`
	Tailscale      *TailscaleConfig       `json:"tailscale,omitempty" yaml:"tailscale,omitempty"`
}

// RemoteConfig configures private cluster transports, ephemeral debug defaults, and Hubble Relay TLS/PF.
type RemoteConfig struct {
	DefaultDebugImage string                         `json:"defaultDebugImage,omitempty" yaml:"defaultDebugImage,omitempty"`
	Hubble            HubbleRemoteConfig             `json:"hubble" yaml:"hubble"`
	Contexts          map[string]RemoteContextConfig `json:"contexts,omitempty" yaml:"contexts,omitempty"`
}

// Config is the immutable, validated runtime configuration returned by Load.
type Config struct {
	APIVersion      string
	Airgapped       bool
	Policy          PolicyConfig
	Redaction       RedactionConfig
	AI              AIConfig
	MCP             MCPConfig
	LocalExec       LocalExecConfig
	K9sFallback     K9sFallbackConfig
	UI              UIConfig
	Remote          RemoteConfig
	Fallback        FallbackPaths
	FallbackSecrets map[string]string `json:"-" yaml:"-"`
	ConfigDir       string
	SourceFile      string
}

// ValidationError reports a schema or semantic validation failure on kais.yaml.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("kais.yaml validation error: %s", e.Message)
	}
	return fmt.Sprintf("kais.yaml validation error at %s: %s", e.Field, e.Message)
}

// AirgappedViolationError reports a model profile that violates --airgapped network boundaries.
type AirgappedViolationError struct {
	Profile  string
	Endpoint string
	Reason   string
}

func (e *AirgappedViolationError) Error() string {
	return fmt.Sprintf("airgapped violation in profile %q (endpoint %q): %s", e.Profile, e.Endpoint, e.Reason)
}

// SanitizeMCPIdentifier normalizes an MCP server or tool name segment to lowercase
// ASCII [a-z0-9_-], collapsing consecutive underscores to a single underscore and
// trimming leading/trailing underscores so "__" never appears inside a segment.
func SanitizeMCPIdentifier(raw string) string {
	var b strings.Builder
	lastUnderscore := false
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
			lastUnderscore = false
		default:
			if !lastUnderscore {
				b.WriteByte('_')
				lastUnderscore = true
			}
		}
	}
	return strings.Trim(b.String(), "_")
}

var (
	forbiddenMCPEnvExact = map[string]struct{}{
		"KUBECONFIG":                         {},
		"GOOGLE_APPLICATION_CREDENTIALS":     {},
		"GOOGLE_OAUTH_ACCESS_TOKEN":          {},
		"GOOGLE_CREDENTIALS":                 {},
		"GOOGLE_IMPERSONATE_SERVICE_ACCOUNT": {},
		"MSI_SECRET":                         {},
		"IDENTITY_HEADER":                    {},
		"DOCKER_AUTH_CONFIG":                 {},
		"GEMINI_API_KEY":                     {},
		"GOOGLE_API_KEY":                     {},
		"GOOGLE_DEVELOPER_KNOWLEDGE_API_KEY": {},
		"DEVELOPERKNOWLEDGE_API_KEY":         {},
		"ANTHROPIC_API_KEY":                  {},
		"OPENAI_API_KEY":                     {},
		"SSH_AUTH_SOCK":                      {},
		"SSH_AGENT_PID":                      {},
		"GPG_AGENT_INFO":                     {},
		"BASH_ENV":                           {},
		"ENV":                                {},
		"ZDOTDIR":                            {},
		"PROMPT_COMMAND":                     {},
		"IFS":                                {},
		"NODE_OPTIONS":                       {},
		"NODE_PATH":                          {},
		"PYTHONPATH":                         {},
		"PYTHONSTARTUP":                      {},
		"PYTHONHOME":                         {},
		"PYTHONUSERBASE":                     {},
		"PERL5OPT":                           {},
		"PERL5LIB":                           {},
		"RUBYOPT":                            {},
		"RUBYLIB":                            {},
		"JAVA_TOOL_OPTIONS":                  {},
		"_JAVA_OPTIONS":                      {},
		"JDK_JAVA_OPTIONS":                   {},
		"DOTNET_STARTUP_HOOKS":               {},
		"GOFLAGS":                            {},
		"GOPATH":                             {},
		"GIT_EXEC_PATH":                      {},
		"GIT_CONFIG_PARAMETERS":              {},
		"OPENSSL_CONF":                       {},
		"OPENSSL_ENGINES":                    {},
		"GCONV_PATH":                         {},
	}
	forbiddenMCPEnvPrefixes = []string{
		"KUBE_",
		"KUBERNETES_",
		"AWS_",
		"GOOGLE_CLOUD_",
		"GOOGLE_AUTH_",
		"CLOUDSDK_",
		"GCLOUD_",
		"GCP_",
		"AZURE_",
		"ARM_",
		"VAULT_",
		"KAIS_",
		"LD_",
		"DYLD_",
		"BASH_FUNC_",
		"CORECLR_PROFILER",
		"GIT_SSH",
	}
	forbiddenMCPHeaders = map[string]struct{}{
		"Host":                 {},
		"Content-Length":       {},
		"Transfer-Encoding":    {},
		"Connection":           {},
		"Upgrade":              {},
		"Te":                   {},
		"Trailer":              {},
		"Proxy-Authorization":  {},
		"Content-Type":         {},
		"Accept":               {},
		"Mcp-Protocol-Version": {},
		"Mcp-Session-Id":       {},
	}
	ipv4UnspecifiedPrefix = netip.MustParsePrefix("0.0.0.0/8")
	ipv4LinkLocalPrefix   = netip.MustParsePrefix("169.254.0.0/16")
	ipv6LinkLocalPrefix   = netip.MustParsePrefix("fe80::/10")
	awsIPv6MetadataAddr   = netip.MustParseAddr("fd00:ec2::254")
)

// IsForbiddenMCPEnvVar reports whether name is a blocked ambient credential or
// code-execution environment variable that MCP connectors may never inherit or reference.
func IsForbiddenMCPEnvVar(name string) bool {
	upper := strings.ToUpper(strings.TrimSpace(name))
	if upper == "" {
		return false
	}
	if _, blocked := forbiddenMCPEnvExact[upper]; blocked {
		return true
	}
	for _, prefix := range forbiddenMCPEnvPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return true
		}
	}
	return false
}

// IsForbiddenMCPHeader reports whether an HTTP header name is a framing, hop-by-hop,
// or MCP protocol header that user server configs must not override.
func IsForbiddenMCPHeader(name string) bool {
	canon := http.CanonicalHeaderKey(strings.TrimSpace(name))
	_, blocked := forbiddenMCPHeaders[canon]
	return blocked
}

// IsCloudMetadataHost reports whether host or IP targets a cloud instance metadata service.
func IsCloudMetadataHost(host string) bool {
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	if h == "metadata.google.internal" || strings.HasSuffix(h, ".metadata.google.internal") ||
		h == "metadata.goog" || strings.HasSuffix(h, ".metadata.goog") {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		unmapped := addr.WithZone("").Unmap()
		if unmapped.IsUnspecified() || ipv4UnspecifiedPrefix.Contains(unmapped) ||
			ipv4LinkLocalPrefix.Contains(unmapped) || ipv6LinkLocalPrefix.Contains(unmapped) ||
			unmapped == awsIPv6MetadataAddr {
			return true
		}
	}
	return false
}

// IsAllowedAirgappedHost reports whether host is permitted under --airgapped mode
// (localhost, loopback, non-metadata RFC1918/ULA private IP, or non-empty .local/.internal host).
func IsAllowedAirgappedHost(host string) bool {
	h := normalizeHost(host)
	if h == "" || IsCloudMetadataHost(h) {
		return false
	}
	if h == "localhost" {
		return true
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		unmapped := addr.WithZone("").Unmap()
		return unmapped.IsLoopback() || unmapped.IsPrivate()
	}
	for _, suffix := range []string{".local", ".internal"} {
		if strings.HasSuffix(h, suffix) {
			prefix := strings.TrimSuffix(h, suffix)
			if isValidHostnamePrefix(prefix) {
				return true
			}
		}
	}
	return false
}

func normalizeHost(host string) string {
	h := strings.TrimSpace(host)
	if strings.HasPrefix(h, "[") && strings.HasSuffix(h, "]") {
		h = h[1 : len(h)-1]
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

func isValidHostnamePrefix(prefix string) bool {
	if prefix == "" || strings.HasPrefix(prefix, ".") || strings.HasSuffix(prefix, ".") {
		return false
	}
	labels := strings.Split(prefix, ".")
	for _, label := range labels {
		if label == "" || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return false
			}
		}
	}
	return true
}
