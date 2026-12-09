package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/model"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/toolutils"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	mcpProtocolVersion    = "2025-03-26"
	mcpDiscoveryTimeout   = 5 * time.Second
	mcpDiscoveryCooldown  = 30 * time.Second
	mcpCallTimeout        = 15 * time.Second
	maxMCPOutputBytes     = 32 * 1024
	maxMCPToolDescBytes   = 1024
	maxMCPToolSchemaBytes = 8 * 1024
	maxMCPSSELineBytes    = 2 * 1024 * 1024
	maxMCPSSETotalBytes   = 4 * 1024 * 1024
	maxMCPListPages       = 10
	devKnowledgeName      = "devknowledge"
	devKnowledgeEndpoint  = "https://developerknowledge.googleapis.com/mcp"
)

type mcpServerHint struct {
	server string
	preset string
}

type mcpBuildResult struct {
	toolsets        []tool.Toolset
	closers         []mcpToolsetCloser
	startupWarnings []string
	userHints       []mcpServerHint
	hasDevKnowledge bool
}

func buildMCPToolsets(cfg RuntimeConfig, activeProfile engine.ModelProfile) mcpBuildResult {
	scrubber := cfg.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	baseRedactor := newMCPSecretRedactor(scrubber, nil)
	var out mcpBuildResult
	addStartupWarning := func(msg string) {
		w := scrubAndTruncateMCPWarning(msg, baseRedactor)
		if w != "" {
			out.startupWarnings = appendUniqueString(out.startupWarnings, w)
		}
	}

	dk := cfg.MCPConfig.DeveloperKnowledge
	if dk.Enabled && !cfg.Airgapped {
		rawEndpoint := dk.Endpoint
		endpoint := strings.TrimSpace(rawEndpoint)
		if endpoint == "" {
			rawEndpoint = devKnowledgeEndpoint
			endpoint = devKnowledgeEndpoint
		}
		if validateRuntimeHTTPURL(rawEndpoint, false) == nil {
			if apiKey := resolveDeveloperKnowledgeAPIKey(dk.APIKeyEnv, activeProfile, cfg.APIKeys); apiKey != "" && !hasCRLFNUL(apiKey) {
				ts := newStreamableMCPToolset(streamableMCPConfig{
					name:           devKnowledgeName,
					preset:         config.MCPPresetCustom,
					isDevKnowledge: true,
					endpoint:       endpoint,
					headers:        map[string]string{"X-Goog-Api-Key": apiKey},
					exactSecrets:   []string{apiKey},
					timeout:        mcpCallTimeout,
					airgapped:      cfg.Airgapped,
					httpClient:     cfg.HTTPClient,
					scrubber:       scrubber,
				})
				out.toolsets = append(out.toolsets, ts)
				out.closers = append(out.closers, ts)
				out.hasDevKnowledge = true
			}
		}
	}

	configuredSecretEnvs := collectConfiguredSecretEnvs(cfg)
	profileNames := collectProfileNames(cfg.AIConfig.Profiles)
	seenServers := make(map[string]struct{}, len(cfg.MCPConfig.Servers))

	for _, srv := range cfg.MCPConfig.Servers {
		sanitized := config.SanitizeMCPIdentifier(srv.Name)
		if sanitized == "" {
			addStartupWarning("MCP server skipped: server name sanitizes to empty identifier")
			continue
		}
		if config.IsReservedMCPServerName(srv.Name) || config.IsReservedMCPServerName(sanitized) {
			addStartupWarning(fmt.Sprintf("MCP server %q skipped: reserved server name", sanitized))
			continue
		}
		if _, dup := seenServers[sanitized]; dup {
			addStartupWarning(fmt.Sprintf("MCP server %q skipped: duplicate sanitized server name", sanitized))
			continue
		}
		seenServers[sanitized] = struct{}{}

		transport := strings.TrimSpace(srv.Transport)
		if transport == "" {
			transport = config.MCPTransportHTTP
		}
		preset := strings.TrimSpace(srv.Preset)
		if preset == "" {
			preset = config.MCPPresetCustom
		}
		timeout := time.Duration(clampMCPTimeoutSeconds(srv.TimeoutSeconds)) * time.Second

		switch transport {
		case config.MCPTransportHTTP:
			ts, warn := buildHTTPMCPToolset(sanitized, preset, srv, timeout, cfg, configuredSecretEnvs, profileNames, scrubber)
			if warn != "" {
				addStartupWarning(warn)
				continue
			}
			out.toolsets = append(out.toolsets, ts)
			out.closers = append(out.closers, ts)
			out.userHints = append(out.userHints, mcpServerHint{server: sanitized, preset: preset})
		case config.MCPTransportStdio:
			ts, warn := buildStdioMCPToolset(sanitized, preset, srv, timeout, cfg, configuredSecretEnvs, profileNames, scrubber)
			if warn != "" {
				addStartupWarning(warn)
				continue
			}
			out.toolsets = append(out.toolsets, ts)
			out.closers = append(out.closers, ts)
			out.userHints = append(out.userHints, mcpServerHint{server: sanitized, preset: preset})
		default:
			addStartupWarning(fmt.Sprintf("MCP server %q skipped: unsupported transport %q", sanitized, transport))
		}
	}

	return out
}

func buildHTTPMCPToolset(
	sanitized, preset string,
	srv config.MCPServerConfig,
	timeout time.Duration,
	cfg RuntimeConfig,
	configuredSecretEnvs, profileNames map[string]struct{},
	scrubber *redact.Scrubber,
) (*streamableMCPToolset, string) {
	if err := validateRuntimeHTTPURL(srv.URL, cfg.Airgapped); err != nil {
		return nil, fmt.Sprintf("MCP server %q skipped: %s", sanitized, err.Error())
	}
	ep := strings.TrimSpace(srv.URL)

	hdrs := make(map[string]string, len(srv.Headers)+2)
	var exactSecrets []string

	if len(srv.Headers) > 0 {
		keys := make([]string, 0, len(srv.Headers))
		for k := range srv.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := srv.Headers[k]
			if hasCRLFNUL(k) || hasCRLFNUL(v) {
				return nil, fmt.Sprintf("MCP server %q skipped: header contains CR/LF/NUL", sanitized)
			}
			canon := http.CanonicalHeaderKey(strings.TrimSpace(k))
			if canon == "" || config.IsForbiddenMCPHeader(canon) {
				return nil, fmt.Sprintf("MCP server %q skipped: forbidden header %q", sanitized, canon)
			}
			hdrs[canon] = v
			if redact.IsSensitiveKey(canon) && len(v) >= minExactSecretChars {
				exactSecrets = append(exactSecrets, v)
			}
		}
	}

	if apiKeyEnv := strings.TrimSpace(srv.APIKeyEnv); apiKeyEnv != "" {
		if isBlockedMCPEnv(apiKeyEnv, configuredSecretEnvs) {
			return nil, fmt.Sprintf("MCP server %q skipped: forbidden credential env var %q", sanitized, apiKeyEnv)
		}
		apiKey := resolveMCPUserSecret(apiKeyEnv, cfg.APIKeys, profileNames)
		if apiKey == "" {
			return nil, fmt.Sprintf("MCP server %q skipped: environment variable %s is not set", sanitized, apiKeyEnv)
		}
		if hasCRLFNUL(apiKey) || hasCRLFNUL(srv.APIKeyHeader) || hasCRLFNUL(srv.AuthPrefix) {
			return nil, fmt.Sprintf("MCP server %q skipped: resolved API key or auth header contains CR/LF/NUL", sanitized)
		}
		hName := strings.TrimSpace(srv.APIKeyHeader)
		authPrefix := srv.AuthPrefix
		if hName == "" {
			defH, defP := defaultPresetAuth(preset)
			hName = defH
			if authPrefix == "" {
				authPrefix = defP
			}
		}
		hName = http.CanonicalHeaderKey(hName)
		if config.IsForbiddenMCPHeader(hName) {
			return nil, fmt.Sprintf("MCP server %q skipped: forbidden header %q", sanitized, hName)
		}
		hdrs[hName] = authPrefix + apiKey
		exactSecrets = append(exactSecrets, apiKey)
		if authPrefix != "" {
			exactSecrets = append(exactSecrets, authPrefix+apiKey)
		}
	}

	if bearerEnv := strings.TrimSpace(srv.BearerTokenEnv); bearerEnv != "" {
		if isBlockedMCPEnv(bearerEnv, configuredSecretEnvs) {
			return nil, fmt.Sprintf("MCP server %q skipped: forbidden credential env var %q", sanitized, bearerEnv)
		}
		bearer := resolveMCPUserSecret(bearerEnv, cfg.APIKeys, profileNames)
		if bearer == "" {
			return nil, fmt.Sprintf("MCP server %q skipped: environment variable %s is not set", sanitized, bearerEnv)
		}
		if hasCRLFNUL(bearer) {
			return nil, fmt.Sprintf("MCP server %q skipped: resolved bearer token contains CR/LF/NUL", sanitized)
		}
		hdrs["Authorization"] = "Bearer " + bearer
		exactSecrets = append(exactSecrets, bearer)
	}

	return newStreamableMCPToolset(streamableMCPConfig{
		name:         sanitized,
		preset:       preset,
		endpoint:     ep,
		headers:      hdrs,
		exactSecrets: exactSecrets,
		timeout:      timeout,
		airgapped:    cfg.Airgapped,
		httpClient:   cfg.HTTPClient,
		scrubber:     scrubber,
	}), ""
}

func defaultPresetAuth(preset string) (header, prefix string) {
	switch preset {
	case config.MCPPresetPrometheus, config.MCPPresetLoki, config.MCPPresetArgoCD, config.MCPPresetHubble:
		return "Authorization", "Bearer "
	case config.MCPPresetPagerDuty:
		return "Authorization", "Token token="
	default:
		return "X-Goog-Api-Key", ""
	}
}

func clampMCPTimeoutSeconds(sec int) int {
	if sec <= 0 {
		return config.DefaultMCPTimeoutSeconds
	}
	if sec > 60 {
		return 60
	}
	return sec
}

func collectConfiguredSecretEnvs(cfg RuntimeConfig) map[string]struct{} {
	out := make(map[string]struct{}, len(cfg.AIConfig.Profiles)+1)
	for _, p := range cfg.AIConfig.Profiles {
		if k := strings.ToUpper(strings.TrimSpace(p.APIKeyEnv)); k != "" {
			out[k] = struct{}{}
		}
	}
	if k := strings.ToUpper(strings.TrimSpace(cfg.MCPConfig.DeveloperKnowledge.APIKeyEnv)); k != "" {
		out[k] = struct{}{}
	}
	return out
}

func collectProfileNames(profiles map[string]engine.ModelProfile) map[string]struct{} {
	out := make(map[string]struct{}, len(profiles))
	for name := range profiles {
		if trimmed := strings.TrimSpace(name); trimmed != "" {
			out[trimmed] = struct{}{}
		}
	}
	return out
}

func isBlockedMCPEnv(name string, configuredSecretEnvs map[string]struct{}) bool {
	if config.IsForbiddenMCPEnvVar(name) {
		return true
	}
	_, blocked := configuredSecretEnvs[strings.ToUpper(strings.TrimSpace(name))]
	return blocked
}

func hasCRLFNUL(s string) bool {
	return strings.ContainsAny(s, "\r\n\x00")
}

func validateRuntimeHTTPURL(rawURL string, airgapped bool) error {
	if hasCRLFNUL(rawURL) {
		return errors.New("HTTP endpoint URL contains CR/LF/NUL")
	}
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return errors.New("empty HTTP endpoint URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return errors.New("invalid HTTP endpoint URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("unsupported URL scheme %q", u.Scheme)
	}
	if u.User != nil {
		return errors.New("URL must not embed credentials (userinfo)")
	}
	host := u.Hostname()
	if host == "" {
		return errors.New("URL missing hostname")
	}
	if config.IsCloudMetadataHost(host) {
		return fmt.Errorf("cloud metadata host %q is blocked", host)
	}
	if airgapped && !config.IsAllowedAirgappedHost(host) {
		return fmt.Errorf("host %q blocked by --airgapped policy", host)
	}
	return nil
}

func resolveDeveloperKnowledgeAPIKey(configuredEnv string, activeProfile engine.ModelProfile, overrides map[string]string) string {
	candidates := []string{
		strings.TrimSpace(configuredEnv),
		config.DefaultDeveloperKnowledgeAPIKeyEnv,
		config.FallbackDeveloperKnowledgeAPIKeyEnv,
		"GOOGLE_API_KEY",
	}
	if activeProfile.Provider == engine.ProviderGemini || activeProfile.Provider == engine.ProviderGeminiDecision {
		candidates = append(candidates, strings.TrimSpace(activeProfile.APIKeyEnv), "GEMINI_API_KEY")
	}
	for _, env := range candidates {
		if v := resolveSecretFromEnvOrMap(env, overrides); v != "" {
			return v
		}
	}
	return ""
}

// resolveMCPUserSecret resolves an MCP secret or envFrom value from cfg.APIKeys (skipping
// keys that match a configured AIConfig.Profiles name) or os.Getenv without stripping internal
// CR/LF so callers can reject control characters fail-closed.
func resolveMCPUserSecret(key string, overrides map[string]string, profileNames map[string]struct{}) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if overrides != nil {
		if _, isProfile := profileNames[k]; !isProfile {
			if v, ok := overrides[k]; ok && strings.TrimSpace(v) != "" {
				return v
			}
		}
	}
	if v, ok := os.LookupEnv(k); ok && strings.TrimSpace(v) != "" {
		return v
	}
	return ""
}

func resolveSecretFromEnvOrMap(key string, overrides map[string]string) string {
	k := strings.TrimSpace(key)
	if k == "" {
		return ""
	}
	if overrides != nil {
		if v := strings.TrimSpace(overrides[k]); v != "" {
			return v
		}
	}
	return strings.TrimSpace(os.Getenv(k))
}

func appendUniqueString(slice []string, item string) []string {
	for _, existing := range slice {
		if existing == item {
			return slice
		}
	}
	return append(slice, item)
}

func effectiveURLPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if strings.EqualFold(u.Scheme, "https") {
		return "443"
	}
	return "80"
}

func checkMCPDialIP(addr netip.Addr, airgapped bool) error {
	unmapped := addr.WithZone("").Unmap()
	if config.IsCloudMetadataHost(unmapped.String()) {
		return fmt.Errorf("cloud metadata IP %s blocked", unmapped)
	}
	if airgapped && !unmapped.IsLoopback() && !unmapped.IsPrivate() {
		return fmt.Errorf("non-private IP %s blocked under --airgapped", unmapped)
	}
	return nil
}

func cloneMCPHTTPClient(base *http.Client, endpoint string, airgapped bool) *http.Client {
	var client http.Client
	if base != nil {
		client = *base
	}
	// Enforce timeout strictly via per-call context.WithTimeout so timeoutSeconds 31..60 are never clipped.
	client.Timeout = 0

	origURL, _ := url.Parse(endpoint)
	client.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("stopped after 5 MCP redirects")
		}
		if req.URL == nil {
			return errors.New("invalid redirect URL")
		}
		if req.URL.User != nil {
			return errors.New("blocked MCP redirect containing credentials")
		}
		if config.IsCloudMetadataHost(req.URL.Hostname()) {
			return errors.New("blocked MCP redirect to cloud metadata host")
		}
		ref := origURL
		if ref == nil && len(via) > 0 {
			ref = via[0].URL
		}
		if ref != nil {
			if !strings.EqualFold(req.URL.Scheme, ref.Scheme) ||
				!strings.EqualFold(req.URL.Hostname(), ref.Hostname()) ||
				effectiveURLPort(req.URL) != effectiveURLPort(ref) {
				return errors.New("blocked cross-origin MCP redirect")
			}
		}
		return nil
	}

	switch tr := client.Transport.(type) {
	case nil:
		if def, ok := http.DefaultTransport.(*http.Transport); ok {
			cloned := def.Clone()
			cloned.DialContext = wrapMCPDialContext(cloned.DialContext, airgapped)
			client.Transport = cloned
		}
	case *http.Transport:
		cloned := tr.Clone()
		cloned.DialContext = wrapMCPDialContext(cloned.DialContext, airgapped)
		client.Transport = cloned
	default:
		client.Transport = &mcpGuardRoundTripper{base: tr, airgapped: airgapped}
	}
	return &client
}

func wrapMCPDialContext(baseDial func(ctx context.Context, network, addr string) (net.Conn, error), airgapped bool) func(ctx context.Context, network, addr string) (net.Conn, error) {
	if baseDial == nil {
		baseDial = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		if config.IsCloudMetadataHost(host) {
			return nil, fmt.Errorf("cloud metadata host %q blocked", host)
		}
		if parsed, parseErr := netip.ParseAddr(strings.Trim(host, "[]")); parseErr == nil {
			if err := checkMCPDialIP(parsed, airgapped); err != nil {
				return nil, err
			}
			return baseDial(ctx, network, addr)
		}
		ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, err
		}
		var allowed []netip.Addr
		for _, ip := range ips {
			parsed, ok := netip.AddrFromSlice(ip.IP)
			if !ok {
				continue
			}
			if ip.Zone != "" {
				parsed = parsed.WithZone(ip.Zone)
			}
			if err := checkMCPDialIP(parsed, airgapped); err != nil {
				return nil, err
			}
			allowed = append(allowed, parsed.Unmap())
		}
		if len(allowed) == 0 {
			return nil, fmt.Errorf("no permitted IP addresses resolved for %q", host)
		}
		var lastErr error
		for _, ip := range allowed {
			conn, dialErr := baseDial(ctx, network, net.JoinHostPort(ip.String(), port))
			if dialErr == nil {
				return conn, nil
			}
			lastErr = dialErr
		}
		return nil, lastErr
	}
}

type mcpGuardRoundTripper struct {
	base      http.RoundTripper
	airgapped bool
}

func (g *mcpGuardRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil && req.URL != nil {
		if err := validateRuntimeHTTPURL(req.URL.String(), g.airgapped); err != nil {
			return nil, err
		}
	}
	return g.base.RoundTrip(req)
}

type mcpHTTPStatusError struct {
	statusCode int
	body       string
}

func (e *mcpHTTPStatusError) Error() string {
	return fmt.Sprintf("MCP HTTP %d: %s", e.statusCode, e.body)
}

type streamableMCPConfig struct {
	name           string
	preset         string
	isDevKnowledge bool
	endpoint       string
	headers        map[string]string
	headerProvider func(ctx context.Context) (map[string]string, error)
	toolFilter     func(mt mcpListedTool) (allow bool, wrap func(*remoteMCPTool) tool.Tool)
	exactSecrets   []string
	timeout        time.Duration
	airgapped      bool
	httpClient     *http.Client
	scrubber       *redact.Scrubber
	now            func() time.Time
}

type streamableMCPToolset struct {
	cfg              streamableMCPConfig
	client           *http.Client
	nextID           atomic.Int64
	mu               sync.Mutex
	closed           bool
	inited           bool
	activeSessionKey string
	failByKey        map[string]time.Time
	sessID           string
	cached           []tool.Tool
	warnings         []string
	scrubber         *redact.Scrubber
	redactor         *mcpSecretRedactor
	nowFn            func() time.Time
}

func newStreamableMCPToolset(cfg streamableMCPConfig) *streamableMCPToolset {
	sc := cfg.scrubber
	if sc == nil {
		sc = redact.DefaultScrubber()
	}
	if cfg.timeout <= 0 {
		cfg.timeout = mcpCallTimeout
	}
	if cfg.timeout > 60*time.Second {
		cfg.timeout = 60 * time.Second
	}
	// Streamable HTTP MCP toolsets enforce read-only filtering unconditionally in Tools() and BeforeToolCallback
	// unless an explicit managed toolFilter is supplied (e.g. policy-coupled default GCP MCPs).
	nowFn := cfg.now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &streamableMCPToolset{
		cfg:       cfg,
		client:    cloneMCPHTTPClient(cfg.httpClient, cfg.endpoint, cfg.airgapped),
		failByKey: make(map[string]time.Time),
		scrubber:  sc,
		redactor:  newMCPSecretRedactor(sc, cfg.exactSecrets),
		nowFn:     nowFn,
	}
}

// setSessionKey switches the active (endpoint, project) cache key. When the key changes,
// MCP-Session-Id and cached tool declarations are reset while preserving per-key failure cooldowns.
func (ts *streamableMCPToolset) setSessionKey(key string) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.activeSessionKey == key {
		return
	}
	ts.activeSessionKey = key
	ts.sessID = ""
	ts.inited = false
	ts.cached = nil
}

func (ts *streamableMCPToolset) Name() string {
	return "mcp-" + ts.cfg.name
}

func (ts *streamableMCPToolset) Warnings() []string {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if len(ts.warnings) == 0 {
		return nil
	}
	out := make([]string, len(ts.warnings))
	copy(out, ts.warnings)
	return out
}

func (ts *streamableMCPToolset) recordWarningLocked(msg string) {
	w := scrubAndTruncateMCPWarning(msg, ts.redactor)
	if w != "" {
		ts.warnings = appendUniqueString(ts.warnings, w)
	}
}

func (ts *streamableMCPToolset) Close() error {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return nil
	}
	ts.closed = true
	sessID := ts.sessID
	ts.sessID = ""
	ts.mu.Unlock()

	if sessID != "" && ts.cfg.headerProvider == nil {
		delCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if req, err := http.NewRequestWithContext(delCtx, http.MethodDelete, ts.cfg.endpoint, nil); err == nil {
			ts.applyHeaders(req, sessID)
			if resp, err := ts.client.Do(req); err == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
				_ = resp.Body.Close()
			}
		}
	}
	return nil
}

// Tools lazily discovers read-only tools from the remote Streamable HTTP MCP server.
// Any transport, auth, or timeout failure caches a 30s cooldown, records a scrubbed warning,
// and degrades gracefully by returning zero tools.
func (ts *streamableMCPToolset) Tools(ctx agent.ReadonlyContext) ([]tool.Tool, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()

	if ts.closed {
		return nil, nil
	}
	if ts.inited {
		return append([]tool.Tool(nil), ts.cached...), nil
	}
	key := ts.activeSessionKey
	if lastFail := ts.failByKey[key]; !lastFail.IsZero() && ts.nowFn().Sub(lastFail) < mcpDiscoveryCooldown {
		return nil, nil
	}

	discTimeout := min(ts.cfg.timeout, mcpDiscoveryTimeout)
	discCtx, cancel := context.WithTimeout(ctx, discTimeout)
	defer cancel()

	if err := ts.initializeLocked(discCtx); err != nil {
		ts.failByKey[key] = ts.nowFn()
		ts.recordWarningLocked(fmt.Sprintf("MCP server %q discovery failed: %s", ts.cfg.name, err.Error()))
		return nil, nil
	}
	listed, err := ts.listToolsLocked(discCtx)
	if err != nil {
		ts.failByKey[key] = ts.nowFn()
		ts.recordWarningLocked(fmt.Sprintf("MCP server %q tools/list failed: %s", ts.cfg.name, err.Error()))
		return nil, nil
	}

	tools := make([]tool.Tool, 0, len(listed))
	seenExposed := make(map[string]struct{}, len(listed))
	for _, mt := range listed {
		var wrapFn func(*remoteMCPTool) tool.Tool
		if ts.cfg.toolFilter != nil {
			var allow bool
			allow, wrapFn = ts.cfg.toolFilter(mt)
			if !allow {
				continue
			}
		} else if isUnsafeMCPToolForPreset(mt.Name, mt.Annotations, ts.cfg.preset) {
			continue
		}
		exposedName, ok := formatMCPToolName(ts.cfg.name, ts.cfg.isDevKnowledge, mt.Name)
		if !ok {
			continue
		}
		if _, dup := seenExposed[exposedName]; dup {
			ts.recordWarningLocked(fmt.Sprintf("MCP server %q: duplicate tool %q ignored", ts.cfg.name, exposedName))
			continue
		}
		seenExposed[exposedName] = struct{}{}

		cleanDesc := truncateUTF8Bytes(redact.StripANSI(ts.redactor.ScrubString(mt.Description)), maxMCPToolDescBytes, "...")
		var cleanSchema any
		if mt.InputSchema != nil {
			cleanSchema = capMCPToolSchema(deepScrubJSONSchema(mt.InputSchema, ts.scrubber, ts.redactor))
		}
		decl := &genai.FunctionDeclaration{
			Name:        exposedName,
			Description: cleanDesc,
		}
		if cleanSchema != nil {
			decl.ParametersJsonSchema = cleanSchema
		}
		baseTool := &remoteMCPTool{
			name:        exposedName,
			remoteName:  mt.Name,
			preset:      ts.cfg.preset,
			description: cleanDesc,
			annotations: mt.Annotations,
			decl:        decl,
			caller:      ts,
		}
		if wrapFn != nil {
			tools = append(tools, wrapFn(baseTool))
		} else {
			tools = append(tools, baseTool)
		}
	}
	ts.cached = tools
	ts.inited = true
	delete(ts.failByKey, key)
	return append([]tool.Tool(nil), ts.cached...), nil
}

type mcpListedTool struct {
	Name        string              `json:"name"`
	Description string              `json:"description"`
	InputSchema any                 `json:"inputSchema"`
	Annotations *mcpToolAnnotations `json:"annotations,omitempty"`
}

type mcpRPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

func jsonRPCIDMatches(rawID json.RawMessage, want int64) bool {
	trimmed := bytes.TrimSpace(rawID)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return false
	}
	var idInt int64
	if err := json.Unmarshal(trimmed, &idInt); err == nil {
		return idInt == want
	}
	var idFloat float64
	if err := json.Unmarshal(trimmed, &idFloat); err == nil && math.Trunc(idFloat) == idFloat {
		return int64(idFloat) == want
	}
	return false
}

func (ts *streamableMCPToolset) initializeLocked(ctx context.Context) error {
	reqID := ts.nextID.Add(1)
	reqBody := map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo": map[string]any{
				"name":    "kais",
				"version": "0.2.0-dev",
			},
		},
	}
	_, sessID, err := ts.postJSONRPC(ctx, reqBody, reqID, true, "")
	if err != nil {
		return err
	}
	ts.sessID = sessID
	// Send initialized notification best-effort; Streamable HTTP allows empty 202/204/405.
	_, _, _ = ts.postJSONRPC(ctx, map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	}, 0, false, ts.sessID)
	return nil
}

func (ts *streamableMCPToolset) listToolsLocked(ctx context.Context) ([]mcpListedTool, error) {
	var all []mcpListedTool
	cursor := ""
	seenCursors := make(map[string]struct{})
	for range maxMCPListPages {
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		reqID := ts.nextID.Add(1)
		reqBody := map[string]any{
			"jsonrpc": "2.0",
			"id":      reqID,
			"method":  "tools/list",
			"params":  params,
		}
		raw, _, err := ts.postJSONRPC(ctx, reqBody, reqID, true, ts.sessID)
		if err != nil {
			return nil, err
		}
		var res struct {
			Tools      []mcpListedTool `json:"tools"`
			NextCursor string          `json:"nextCursor"`
		}
		if err := json.Unmarshal(raw, &res); err != nil {
			return nil, err
		}
		all = append(all, res.Tools...)
		next := strings.TrimSpace(res.NextCursor)
		if next == "" {
			break
		}
		if _, loop := seenCursors[next]; loop {
			break
		}
		seenCursors[next] = struct{}{}
		cursor = next
	}
	return all, nil
}

func (ts *streamableMCPToolset) callTool(ctx context.Context, remoteName string, args any) (map[string]any, error) {
	ts.mu.Lock()
	if ts.closed {
		ts.mu.Unlock()
		return nil, errors.New("MCP toolset closed")
	}
	sessID := ts.sessID
	ts.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, ts.cfg.timeout)
	defer cancel()

	cleanArgs := deepScrubValue(args, ts.scrubber, ts.redactor)
	if cleanArgs == nil {
		cleanArgs = map[string]any{}
	}

	invoke := func(sid string) (json.RawMessage, error) {
		reqID := ts.nextID.Add(1)
		raw, _, err := ts.postJSONRPC(callCtx, map[string]any{
			"jsonrpc": "2.0",
			"id":      reqID,
			"method":  "tools/call",
			"params": map[string]any{
				"name":      remoteName,
				"arguments": cleanArgs,
			},
		}, reqID, true, sid)
		return raw, err
	}

	raw, err := invoke(sessID)
	if err != nil && sessID != "" {
		var statusErr *mcpHTTPStatusError
		if errors.As(err, &statusErr) && statusErr.statusCode == http.StatusNotFound {
			// Recover once from HTTP 404 session expiry via serialized re-init.
			newSessID, reinitErr := ts.reinitializeSession(callCtx, sessID)
			if reinitErr == nil {
				raw, err = invoke(newSessID)
			} else {
				err = reinitErr
			}
		}
	}
	if err != nil {
		return nil, errors.New(scrubAndTruncateMCPError(err.Error(), ts.redactor))
	}
	return decodeMCPCallResult(raw, ts.redactor)
}

func (ts *streamableMCPToolset) reinitializeSession(ctx context.Context, expiredSessID string) (string, error) {
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.closed {
		return "", errors.New("MCP toolset closed")
	}
	if ts.sessID != expiredSessID && ts.sessID != "" {
		return ts.sessID, nil
	}
	if err := ts.initializeLocked(ctx); err != nil {
		return "", err
	}
	return ts.sessID, nil
}

func decodeMCPCallResult(raw json.RawMessage, redactor *mcpSecretRedactor) (map[string]any, error) {
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StructuredContent any  `json:"structuredContent"`
		IsError           bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("decode MCP tools/call result: %s", scrubAndTruncateMCPError(err.Error(), redactor))
	}

	var parts []string
	for _, c := range res.Content {
		if strings.TrimSpace(c.Text) != "" {
			parts = append(parts, c.Text)
		}
	}
	text := strings.Join(parts, "\n")
	if text == "" && res.StructuredContent != nil {
		var sc *redact.Scrubber
		if redactor != nil {
			sc = redactor.scrubber
		}
		cleanedStructured := deepScrubValue(res.StructuredContent, sc, redactor)
		if b, mErr := json.Marshal(cleanedStructured); mErr == nil {
			text = string(b)
		}
	}
	if res.IsError {
		errText := scrubAndTruncateMCPError(text, redactor)
		if errText == "" {
			errText = "MCP tool returned an error"
		}
		return nil, errors.New(errText)
	}
	return map[string]any{"output": scrubAndTruncateMCPOutput(text, redactor)}, nil
}

func capMCPToolSchema(schema any) any {
	if schema == nil {
		return nil
	}
	raw, err := json.Marshal(schema)
	if err != nil || len(raw) > maxMCPToolSchemaBytes {
		return map[string]any{"type": "object"}
	}
	return schema
}

func (ts *streamableMCPToolset) applyHeaders(req *http.Request, sessID string) {
	ts.applyHeadersWithDynamic(req, sessID, nil)
}

func (ts *streamableMCPToolset) applyHeadersWithDynamic(req *http.Request, sessID string, dynHeaders map[string]string) {
	// Apply static and dynamic auth headers FIRST so MCP protocol framing headers always take precedence.
	for k, v := range ts.cfg.headers {
		if config.IsForbiddenMCPHeader(k) {
			continue
		}
		req.Header.Set(k, v)
	}
	for k, v := range dynHeaders {
		if config.IsForbiddenMCPHeader(k) || hasCRLFNUL(k) || hasCRLFNUL(v) {
			continue
		}
		req.Header.Set(k, v)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("MCP-Protocol-Version", mcpProtocolVersion)
	if sessID != "" {
		req.Header.Set("MCP-Session-Id", sessID)
	}
}

func (ts *streamableMCPToolset) postJSONRPC(ctx context.Context, payload map[string]any, reqID int64, expectReply bool, sessID string) (json.RawMessage, string, error) {
	var dynHeaders map[string]string
	if ts.cfg.headerProvider != nil {
		var hErr error
		dynHeaders, hErr = ts.cfg.headerProvider(ctx)
		if hErr != nil {
			return nil, "", hErr
		}
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.cfg.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, "", err
	}
	ts.applyHeadersWithDynamic(req, sessID, dynHeaders)

	resp, err := ts.client.Do(req)
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = resp.Body.Close() }()

	respSessID := strings.TrimSpace(resp.Header.Get("MCP-Session-Id"))
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusAccepted {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return nil, respSessID, nil
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		errBody, _ := io.ReadAll(io.LimitReader(resp.Body, 16*1024))
		return nil, respSessID, &mcpHTTPStatusError{
			statusCode: resp.StatusCode,
			body:       scrubAndTruncateMCPError(string(errBody), ts.redactor),
		}
	}

	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		rpc, sseErr := readSSEResponseByID(resp.Body, reqID, expectReply)
		if sseErr != nil {
			return nil, respSessID, sseErr
		}
		if rpc == nil {
			return nil, respSessID, nil
		}
		if rpc.Error != nil {
			return nil, respSessID, fmt.Errorf("MCP error %d: %s", rpc.Error.Code, scrubAndTruncateMCPError(rpc.Error.Message, ts.redactor))
		}
		return rpc.Result, respSessID, nil
	}

	rawResp, err := io.ReadAll(io.LimitReader(resp.Body, maxMCPSSETotalBytes))
	if err != nil {
		return nil, respSessID, err
	}
	if len(bytes.TrimSpace(rawResp)) == 0 {
		return nil, respSessID, nil
	}

	var rpc mcpRPCResponse
	if err := json.Unmarshal(rawResp, &rpc); err != nil {
		return nil, respSessID, fmt.Errorf("parse MCP JSON-RPC response: %w", err)
	}
	if rpc.Error != nil {
		return nil, respSessID, fmt.Errorf("MCP error %d: %s", rpc.Error.Code, scrubAndTruncateMCPError(rpc.Error.Message, ts.redactor))
	}
	if expectReply && len(bytes.TrimSpace(rpc.ID)) > 0 && !jsonRPCIDMatches(rpc.ID, reqID) {
		return nil, respSessID, fmt.Errorf("mismatched MCP JSON-RPC response id")
	}
	return rpc.Result, respSessID, nil
}

func readSSEResponseByID(body io.Reader, reqID int64, expectReply bool) (*mcpRPCResponse, error) {
	scanner := bufio.NewScanner(io.LimitReader(body, maxMCPSSETotalBytes))
	scanner.Buffer(make([]byte, 0, 64*1024), maxMCPSSELineBytes)

	var cur []string
	var lastEvent *mcpRPCResponse

	parseEvent := func() (*mcpRPCResponse, bool) {
		if len(cur) == 0 {
			return nil, false
		}
		joined := strings.TrimSpace(strings.Join(cur, "\n"))
		cur = nil
		if joined == "" || !strings.HasPrefix(joined, "{") {
			return nil, false
		}
		var rpc mcpRPCResponse
		if err := json.Unmarshal([]byte(joined), &rpc); err != nil {
			return nil, false
		}
		if expectReply {
			if jsonRPCIDMatches(rpc.ID, reqID) {
				return &rpc, true
			}
			// Ignore server notifications or unrelated messages.
			return nil, false
		}
		lastEvent = &rpc
		return nil, false
	}

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if matched, done := parseEvent(); done {
				return matched, nil
			}
			continue
		}
		if after, ok := strings.CutPrefix(line, "data:"); ok {
			cur = append(cur, strings.TrimSpace(after))
		}
	}
	if matched, done := parseEvent(); done {
		return matched, nil
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if expectReply {
		return nil, errors.New("SSE stream ended without matching JSON-RPC response")
	}
	return lastEvent, nil
}

type mcpToolCaller interface {
	callTool(ctx context.Context, remoteName string, args any) (map[string]any, error)
}

type remoteMCPTool struct {
	name        string
	remoteName  string
	preset      string
	description string
	annotations *mcpToolAnnotations
	decl        *genai.FunctionDeclaration
	caller      mcpToolCaller
}

func (t *remoteMCPTool) Name() string                        { return t.name }
func (t *remoteMCPTool) Description() string                 { return t.description }
func (t *remoteMCPTool) IsLongRunning() bool                 { return false }
func (t *remoteMCPTool) mcpRemoteName() string               { return t.remoteName }
func (t *remoteMCPTool) mcpAnnotations() *mcpToolAnnotations { return t.annotations }
func (t *remoteMCPTool) mcpPreset() string                   { return t.preset }

var _ mcpPresetMeta = (*remoteMCPTool)(nil)

func (t *remoteMCPTool) ProcessRequest(_ agent.Context, req *model.LLMRequest) error {
	return toolutils.PackTool(req, t)
}

func (t *remoteMCPTool) Declaration() *genai.FunctionDeclaration {
	return t.decl
}

func (t *remoteMCPTool) Run(ctx agent.Context, args any) (map[string]any, error) {
	return t.caller.callTool(ctx, t.remoteName, args)
}

// HTTPMCPProbeOptions customizes ProbeHTTPMCPServerWithOptions for bounded read-only diagnostics.
type HTTPMCPProbeOptions struct {
	Airgapped            bool
	HTTPClient           *http.Client
	APIKeys              map[string]string
	ConfiguredSecretEnvs []string
	ProfileNames         []string
	Scrubber             *redact.Scrubber
}

// ProbeHTTPMCPServer executes a bounded, read-only initialize handshake against a configured
// Streamable HTTP MCP server, enforcing URL/airgap/metadata checks, env-var denylist,
// exact-secret + URL redaction, <= 4 KiB error body discard, and session DELETE cleanup.
func ProbeHTTPMCPServer(ctx context.Context, srv config.MCPServerConfig, airgapped bool) error {
	return ProbeHTTPMCPServerWithOptions(ctx, srv, HTTPMCPProbeOptions{Airgapped: airgapped})
}

// ProbeHTTPMCPServerWithOptions executes ProbeHTTPMCPServer with injectable HTTP client,
// API key overrides, and configured secret env isolation.
func ProbeHTTPMCPServerWithOptions(ctx context.Context, srv config.MCPServerConfig, opts HTTPMCPProbeOptions) error {
	if ctx == nil {
		ctx = context.Background()
	}
	scrubber := opts.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}

	transport := strings.TrimSpace(srv.Transport)
	if transport != "" && transport != config.MCPTransportHTTP {
		return fmt.Errorf("unsupported MCP probe transport %q", transport)
	}
	if err := validateRuntimeHTTPURL(srv.URL, opts.Airgapped); err != nil {
		return errors.New(scrubMCPProbeError(err.Error(), newMCPSecretRedactor(scrubber, nil)))
	}
	ep := strings.TrimSpace(srv.URL)
	preset := strings.TrimSpace(srv.Preset)
	if preset == "" {
		preset = config.MCPPresetCustom
	}

	configuredSecretEnvs := make(map[string]struct{}, len(opts.ConfiguredSecretEnvs))
	for _, k := range opts.ConfiguredSecretEnvs {
		if u := strings.ToUpper(strings.TrimSpace(k)); u != "" {
			configuredSecretEnvs[u] = struct{}{}
		}
	}
	profileNames := make(map[string]struct{}, len(opts.ProfileNames))
	for _, n := range opts.ProfileNames {
		if trimmed := strings.TrimSpace(n); trimmed != "" {
			profileNames[trimmed] = struct{}{}
		}
	}

	hdrs := make(map[string]string, len(srv.Headers)+2)
	var exactSecrets []string
	if len(srv.Headers) > 0 {
		keys := make([]string, 0, len(srv.Headers))
		for k := range srv.Headers {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			v := srv.Headers[k]
			if hasCRLFNUL(k) || hasCRLFNUL(v) {
				return errors.New("MCP header contains CR/LF/NUL")
			}
			canon := http.CanonicalHeaderKey(strings.TrimSpace(k))
			if canon == "" || config.IsForbiddenMCPHeader(canon) {
				return fmt.Errorf("forbidden MCP header %q", canon)
			}
			hdrs[canon] = v
			if redact.IsSensitiveKey(canon) && len(v) >= minExactSecretChars {
				exactSecrets = append(exactSecrets, v)
			}
		}
	}

	if apiKeyEnv := strings.TrimSpace(srv.APIKeyEnv); apiKeyEnv != "" {
		if isBlockedMCPEnv(apiKeyEnv, configuredSecretEnvs) {
			return fmt.Errorf("forbidden credential env var %q", apiKeyEnv)
		}
		apiKey := resolveMCPUserSecret(apiKeyEnv, opts.APIKeys, profileNames)
		if apiKey == "" {
			return fmt.Errorf("environment variable %s is not set", apiKeyEnv)
		}
		if hasCRLFNUL(apiKey) || hasCRLFNUL(srv.APIKeyHeader) || hasCRLFNUL(srv.AuthPrefix) {
			return errors.New("resolved API key or auth header contains CR/LF/NUL")
		}
		hName := strings.TrimSpace(srv.APIKeyHeader)
		authPrefix := srv.AuthPrefix
		if hName == "" {
			defH, defP := defaultPresetAuth(preset)
			hName = defH
			if authPrefix == "" {
				authPrefix = defP
			}
		}
		hName = http.CanonicalHeaderKey(hName)
		if config.IsForbiddenMCPHeader(hName) {
			return fmt.Errorf("forbidden MCP header %q", hName)
		}
		hdrs[hName] = authPrefix + apiKey
		exactSecrets = append(exactSecrets, apiKey)
		if authPrefix != "" {
			exactSecrets = append(exactSecrets, authPrefix+apiKey)
		}
	}

	if bearerEnv := strings.TrimSpace(srv.BearerTokenEnv); bearerEnv != "" {
		if isBlockedMCPEnv(bearerEnv, configuredSecretEnvs) {
			return fmt.Errorf("forbidden credential env var %q", bearerEnv)
		}
		bearer := resolveMCPUserSecret(bearerEnv, opts.APIKeys, profileNames)
		if bearer == "" {
			return fmt.Errorf("environment variable %s is not set", bearerEnv)
		}
		if hasCRLFNUL(bearer) {
			return errors.New("resolved bearer token contains CR/LF/NUL")
		}
		hdrs["Authorization"] = "Bearer " + bearer
		exactSecrets = append(exactSecrets, bearer)
	}

	name := config.SanitizeMCPIdentifier(srv.Name)
	if name == "" {
		name = "probe"
	}
	timeout := min(time.Duration(clampMCPTimeoutSeconds(srv.TimeoutSeconds))*time.Second, mcpDiscoveryTimeout)
	ts := newStreamableMCPToolset(streamableMCPConfig{
		name:         name,
		preset:       preset,
		endpoint:     ep,
		headers:      hdrs,
		exactSecrets: exactSecrets,
		timeout:      timeout,
		airgapped:    opts.Airgapped,
		httpClient:   opts.HTTPClient,
		scrubber:     scrubber,
	})
	defer func() { _ = ts.Close() }()

	probeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return ts.probeInitialize(probeCtx)
}

// ProbeDeveloperKnowledgeMCP probes the managed Google Developer Knowledge Streamable HTTP
// MCP endpoint using hardened transport, exact-secret redaction, body discard, and session cleanup.
func ProbeDeveloperKnowledgeMCP(ctx context.Context, dk config.DeveloperKnowledgeConfig, apiKey string, airgapped bool, httpClient *http.Client) error {
	if ctx == nil {
		ctx = context.Background()
	}
	rawEndpoint := strings.TrimSpace(dk.Endpoint)
	if rawEndpoint == "" {
		rawEndpoint = devKnowledgeEndpoint
	}
	if err := validateRuntimeHTTPURL(rawEndpoint, airgapped); err != nil {
		return errors.New(scrubMCPProbeError(err.Error(), newMCPSecretRedactor(redact.DefaultScrubber(), []string{apiKey})))
	}
	if strings.TrimSpace(apiKey) == "" {
		return errors.New("Developer Knowledge API key is not set")
	}
	if hasCRLFNUL(apiKey) {
		return errors.New("Developer Knowledge API key contains CR/LF/NUL")
	}
	ts := newStreamableMCPToolset(streamableMCPConfig{
		name:           devKnowledgeName,
		preset:         config.MCPPresetCustom,
		isDevKnowledge: true,
		endpoint:       rawEndpoint,
		headers:        map[string]string{"X-Goog-Api-Key": apiKey},
		exactSecrets:   []string{apiKey},
		timeout:        mcpDiscoveryTimeout,
		airgapped:      airgapped,
		httpClient:     httpClient,
		scrubber:       redact.DefaultScrubber(),
	})
	defer func() { _ = ts.Close() }()

	probeCtx, cancel := context.WithTimeout(ctx, mcpDiscoveryTimeout)
	defer cancel()
	return ts.probeInitialize(probeCtx)
}

func (ts *streamableMCPToolset) probeInitialize(ctx context.Context) error {
	reqID := ts.nextID.Add(1)
	payload := map[string]any{
		"jsonrpc": "2.0",
		"id":      reqID,
		"method":  "initialize",
		"params": map[string]any{
			"protocolVersion": mcpProtocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo": map[string]any{
				"name":    "kais",
				"version": "0.2.0-dev",
			},
		},
	}
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return errors.New(scrubMCPProbeError(err.Error(), ts.redactor))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ts.cfg.endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return errors.New(scrubMCPProbeError(err.Error(), ts.redactor))
	}
	ts.applyHeaders(req, "")

	resp, err := ts.client.Do(req)
	if err != nil {
		return errors.New(scrubMCPProbeError(err.Error(), ts.redactor))
	}
	defer func() { _ = resp.Body.Close() }()

	respSessID := strings.TrimSpace(resp.Header.Get("MCP-Session-Id"))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("MCP HTTP %d", resp.StatusCode)
	}
	if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusAccepted {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	} else {
		ct := strings.ToLower(resp.Header.Get("Content-Type"))
		if strings.Contains(ct, "text/event-stream") {
			rpc, sseErr := readSSEResponseByID(resp.Body, reqID, true)
			if sseErr != nil {
				return errors.New(scrubMCPProbeError(sseErr.Error(), ts.redactor))
			}
			if rpc != nil && rpc.Error != nil {
				return fmt.Errorf("MCP error %d: %s", rpc.Error.Code, scrubMCPProbeError(rpc.Error.Message, ts.redactor))
			}
		} else {
			rawResp, rErr := io.ReadAll(io.LimitReader(resp.Body, maxMCPSSETotalBytes))
			if rErr != nil {
				return errors.New(scrubMCPProbeError(rErr.Error(), ts.redactor))
			}
			if len(bytes.TrimSpace(rawResp)) > 0 {
				var rpc mcpRPCResponse
				if uErr := json.Unmarshal(rawResp, &rpc); uErr != nil {
					return fmt.Errorf("parse MCP JSON-RPC response: %s", scrubMCPProbeError(uErr.Error(), ts.redactor))
				}
				if rpc.Error != nil {
					return fmt.Errorf("MCP error %d: %s", rpc.Error.Code, scrubMCPProbeError(rpc.Error.Message, ts.redactor))
				}
			}
		}
	}

	ts.mu.Lock()
	ts.sessID = respSessID
	ts.mu.Unlock()

	if notifBytes, nErr := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"method":  "notifications/initialized",
	}); nErr == nil {
		if notifReq, rErr := http.NewRequestWithContext(ctx, http.MethodPost, ts.cfg.endpoint, bytes.NewReader(notifBytes)); rErr == nil {
			ts.applyHeaders(notifReq, respSessID)
			if notifResp, dErr := ts.client.Do(notifReq); dErr == nil {
				_, _ = io.Copy(io.Discard, io.LimitReader(notifResp.Body, 4096))
				_ = notifResp.Body.Close()
			}
		}
	}
	return nil
}

func scrubMCPProbeError(raw string, r *mcpSecretRedactor) string {
	cleaned := redact.SanitizeURLsInText(raw)
	if r != nil {
		cleaned = r.ScrubString(cleaned)
	}
	cleaned = redact.SanitizeURLsInText(cleaned)
	return scrubAndTruncateMCPError(cleaned, r)
}
