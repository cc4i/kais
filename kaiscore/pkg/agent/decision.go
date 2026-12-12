// Package agent is the ONLY package in kais permitted to import
// google.golang.org/adk/v2 and google.golang.org/genai (Firewall Rule 3).
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const defaultDecisionsEndpoint = "https://generativelanguage.googleapis.com/v1beta/models/gemini-decision-1:decide"

// ErrDecisionUnavailable aliases engine.ErrDecisionUnavailable so callers outside pkg/agent
// can test for it without importing ADK/genai.
var ErrDecisionUnavailable = engine.ErrDecisionUnavailable

// DecisionConfig configures the optional System 1 decision router (gemini-decision-1).
type DecisionConfig struct {
	Profile           engine.ModelProfile
	APIKey            string
	FallbackSecrets   map[string]string
	Airgapped         bool
	EscalateThreshold float64
	HTTPClient        *http.Client
	Scrubber          *redact.Scrubber
}

// DecisionRouter implements engine.DecisionRouter using a zero-output-token Decisions API
// prefill request. When the endpoint is offline, unconfigured, or blocked by --airgapped it
// returns engine.ErrDecisionUnavailable; it never guesses intent with local heuristics.
type DecisionRouter struct {
	cfg DecisionConfig

	mu                  sync.RWMutex
	lastOutboundPayload string
}

// LastOutboundPayload returns the scrubbed outbound request JSON encoded on the latest Route attempt.
func (r *DecisionRouter) LastOutboundPayload() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastOutboundPayload
}

// NewDecisionRouter creates a System 1 DecisionRouter.
func NewDecisionRouter(cfg DecisionConfig) *DecisionRouter {
	if cfg.EscalateThreshold <= 0 {
		cfg.EscalateThreshold = 0.60
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 4 * time.Second}
	}
	if cfg.Scrubber == nil {
		cfg.Scrubber = redact.DefaultScrubber()
	}
	return &DecisionRouter{cfg: cfg}
}

func (r *DecisionRouter) endpoint() string {
	if ep := strings.TrimSpace(r.cfg.Profile.BaseURL); ep != "" {
		return ep
	}
	return defaultDecisionsEndpoint
}

// Mode returns the routing mode configured for this router ("unavailable" when blocked).
func (r *DecisionRouter) Mode() string {
	if r.cfg.Airgapped && !isLocalURL(r.endpoint()) {
		return "unavailable"
	}
	switch {
	case r.cfg.Profile.Provider == engine.ProviderGeminiDecision:
		return "gemini-decision"
	case r.cfg.Profile.Provider != "":
		return r.cfg.Profile.Provider
	default:
		return "unavailable"
	}
}

type wireCandidateChip struct {
	ID      string `json:"id"`
	Label   string `json:"label"`
	Command string `json:"command"`
}

type decisionWireRequest struct {
	Model           string              `json:"model"`
	MaxOutputTokens int                 `json:"maxOutputTokens"`
	Query           string              `json:"query"`
	Context         map[string]any      `json:"context"`
	Choices         []string            `json:"choices"`
	Tools           []string            `json:"tools"`
	CandidateChips  []wireCandidateChip `json:"candidateChips,omitempty"`
}

type decisionWireResponse struct {
	ViewKind        string   `json:"viewKind"`
	ViewConfidence  float64  `json:"viewConfidence"`
	Tools           []string `json:"tools"`
	EscalateScore   float64  `json:"escalateScore"`
	MutationIntent  bool     `json:"mutationIntent"`
	SuggestedChipID []string `json:"suggestedChipID"`
}

func unavailable(reason string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrDecisionUnavailable, fmt.Sprintf(reason, args...))
}

// Route dispatches a single zero-output-token prefill decision request to gemini-decision-1.
// Context cancellation is propagated unchanged; every other failure wraps ErrDecisionUnavailable.
func (r *DecisionRouter) Route(ctx context.Context, req engine.DecisionRequest) (*engine.DecisionResult, error) {
	r.mu.Lock()
	r.lastOutboundPayload = ""
	r.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	start := time.Now()
	thresh := req.EscalateThreshold
	if thresh <= 0 {
		thresh = r.cfg.EscalateThreshold
	}

	endpoint := r.endpoint()
	if r.cfg.Airgapped && !isLocalURL(endpoint) {
		return nil, unavailable("--airgapped blocks non-local decision endpoint")
	}
	apiKey := r.cfg.APIKey
	if apiKey == "" {
		apiKey = resolveProfileAPIKey(r.cfg.Profile, nil, r.cfg.FallbackSecrets)
	}
	if apiKey == "" && !isLocalURL(endpoint) {
		return nil, unavailable("no API key configured for decision endpoint")
	}

	modelName := r.cfg.Profile.Model
	if modelName == "" {
		modelName = "gemini-decision-1"
	}
	ctxMap := map[string]any{
		"clusterContext": req.Workspace.ClusterContext,
		"namespace":      req.Workspace.Namespace,
		"policyMode":     req.Workspace.PolicyMode,
		"activeView":     req.Workspace.ActiveView,
	}
	if req.Workspace.ActiveResource != nil && req.Workspace.ActiveResource.Name != "" {
		ctxMap["activeResource"] = r.cfg.Scrubber.ScrubText(req.Workspace.ActiveResource.FQN())
	}
	var candWire []wireCandidateChip
	for _, c := range req.CandidateChips {
		candWire = append(candWire, wireCandidateChip{
			ID:      c.Hotkey,
			Label:   r.cfg.Scrubber.ScrubText(c.Label),
			Command: r.cfg.Scrubber.ScrubText(c.Command),
		})
	}
	var bodyBuf bytes.Buffer
	enc := json.NewEncoder(&bodyBuf)
	enc.SetEscapeHTML(false)
	err := enc.Encode(decisionWireRequest{
		Model:           modelName,
		MaxOutputTokens: 0,
		Query:           r.cfg.Scrubber.ScrubText(req.Query),
		Context:         ctxMap,
		Choices: []string{
			string(engine.ViewDynamicTable),
			string(engine.ViewPerformanceCanvas),
			string(engine.ViewTopologyGraph),
			string(engine.ViewLogAnomaly),
			string(engine.ViewDiffConfirmation),
		},
		Tools:          req.AvailableTools,
		CandidateChips: candWire,
	})
	if err != nil {
		return nil, unavailable("encode request: %v", err)
	}
	payload := strings.TrimSpace(bodyBuf.String())
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	r.mu.Lock()
	r.lastOutboundPayload = payload
	r.mu.Unlock()

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader([]byte(payload)))
	if err != nil {
		return nil, unavailable("build request: %v", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		httpReq.Header.Set("x-goog-api-key", apiKey)
	}

	resp, err := r.cfg.HTTPClient.Do(httpReq)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		return nil, unavailable("request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, unavailable("HTTP %d", resp.StatusCode)
	}
	var wireResp decisionWireResponse
	if err := json.NewDecoder(resp.Body).Decode(&wireResp); err != nil {
		return nil, unavailable("decode response: %v", err)
	}

	vk := engine.ViewKind(wireResp.ViewKind)
	if !vk.Valid() {
		vk = engine.ViewDynamicTable
	}
	return &engine.DecisionResult{
		ViewKind:        vk,
		ViewConfidence:  wireResp.ViewConfidence,
		Tools:           wireResp.Tools,
		EscalateSystem2: wireResp.EscalateScore >= thresh,
		EscalateScore:   wireResp.EscalateScore,
		MutationIntent:  wireResp.MutationIntent,
		Chips:           selectChips(req, wireResp.SuggestedChipID),
		RouterMode:      "gemini-decision",
		LatencyMs:       time.Since(start).Milliseconds(),
		OutboundPayload: payload,
	}, nil
}

// selectChips maps suggested chip IDs onto caller-provided candidates; nil when none match.
func selectChips(req engine.DecisionRequest, ids []string) []engine.ActionChip {
	if len(req.CandidateChips) == 0 || len(ids) == 0 {
		return nil
	}
	byID := make(map[string]engine.ActionChip, len(req.CandidateChips))
	for _, c := range req.CandidateChips {
		byID[c.Hotkey] = c
	}
	var chosen []engine.ActionChip
	for _, id := range ids {
		if c, ok := byID[id]; ok && len(chosen) < 4 {
			chosen = append(chosen, c)
		}
	}
	return chosen
}

// isLocalURL requires an http/https scheme and delegates host checks to config.IsAllowedAirgappedHost,
// blocking cloud metadata SSRF and IPv4-mapped IPv6 bypasses.
func isLocalURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	return config.IsAllowedAirgappedHost(u.Hostname())
}

var reAgentURLUserinfo = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s'"]+@`)

func sanitizeEndpointURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if u, err := url.Parse(trimmed); err == nil && u.Scheme != "" {
		clone := *u
		clone.User = nil
		clone.RawQuery = ""
		clone.ForceQuery = false
		clone.Fragment = ""
		clone.RawFragment = ""
		return clone.String()
	}
	out := reAgentURLUserinfo.ReplaceAllString(trimmed, "${1}")
	if idx := strings.IndexAny(out, "?#"); idx >= 0 {
		out = out[:idx]
	}
	return out
}

func sanitizeURLsInErrorText(s string) string {
	return redact.SanitizeURLsInText(s)
}

func defaultProviderAPIKeyEnvs(provider string) []string {
	switch provider {
	case engine.ProviderGemini, engine.ProviderGeminiDecision:
		return []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"}
	case engine.ProviderAnthropic:
		return []string{"ANTHROPIC_API_KEY"}
	case engine.ProviderOpenAICompat:
		return []string{"OPENAI_API_KEY"}
	default:
		return nil
	}
}

func resolveProfileAPIKey(profile engine.ModelProfile, overrides, fallbackSecrets map[string]string) string {
	if profile.Provider == engine.ProviderVertex {
		return ""
	}
	envName := strings.TrimSpace(profile.APIKeyEnv)
	isGemini := profile.Provider == engine.ProviderGemini || profile.Provider == engine.ProviderGeminiDecision

	// 1. Explicit APIKeys overrides (highest precedence).
	if overrides != nil {
		if k := strings.TrimSpace(overrides[profile.Name]); k != "" {
			return k
		}
		if envName != "" {
			if k := strings.TrimSpace(overrides[envName]); k != "" {
				return k
			}
			if isGemini && envName == "GEMINI_API_KEY" {
				if k := strings.TrimSpace(overrides["GOOGLE_API_KEY"]); k != "" {
					return k
				}
			}
		} else {
			for _, cand := range defaultProviderAPIKeyEnvs(profile.Provider) {
				if k := strings.TrimSpace(overrides[cand]); k != "" {
					return k
				}
			}
		}
	}

	// 2. Live process environment (os.Getenv).
	if envName != "" {
		if v := strings.TrimSpace(os.Getenv(envName)); v != "" {
			return v
		}
		if isGemini && envName == "GEMINI_API_KEY" {
			if v := strings.TrimSpace(os.Getenv("GOOGLE_API_KEY")); v != "" {
				return v
			}
		}
	} else {
		for _, cand := range defaultProviderAPIKeyEnvs(profile.Provider) {
			if v := strings.TrimSpace(os.Getenv(cand)); v != "" {
				return v
			}
		}
	}

	// 3. FallbackSecrets from 0600 credentials.yaml (lowest precedence).
	if fallbackSecrets != nil {
		if envName != "" {
			if k := strings.TrimSpace(fallbackSecrets[envName]); k != "" {
				return k
			}
			if isGemini && envName == "GEMINI_API_KEY" {
				if k := strings.TrimSpace(fallbackSecrets["GOOGLE_API_KEY"]); k != "" {
					return k
				}
			}
		} else {
			for _, cand := range defaultProviderAPIKeyEnvs(profile.Provider) {
				if k := strings.TrimSpace(fallbackSecrets[cand]); k != "" {
					return k
				}
			}
		}
	}
	return ""
}

const modelProbeTimeout = 3 * time.Second

func cloneGuardedHTTPClient(base *http.Client, airgapped bool, timeout time.Duration) *http.Client {
	var client http.Client
	if base != nil {
		client = *base
	}
	client.Timeout = timeout
	client.CheckRedirect = func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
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

func cloneModelProbeHTTPClient(base *http.Client, airgapped bool) *http.Client {
	// Enforce per-profile 3s timeout via context.WithTimeout and refuse ALL 3xx redirects.
	return cloneGuardedHTTPClient(base, airgapped, 0)
}

func buildProviderProbeSpec(prof engine.ModelProfile, endpoint, apiKey string) (string, map[string]string, error) {
	u, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return "", nil, fmt.Errorf("invalid endpoint URL: %s", redact.SanitizeURLsInText(err.Error()))
	}
	baseURL := *u
	baseURL.User = nil
	baseURL.RawQuery = ""
	baseURL.ForceQuery = false
	baseURL.Fragment = ""
	baseURL.RawFragment = ""

	trimmedPath := strings.TrimRight(baseURL.Path, "/")
	origin := baseURL.Scheme + "://" + baseURL.Host
	headers := make(map[string]string, 2)

	switch prof.Provider {
	case engine.ProviderGemini:
		switch {
		case strings.HasSuffix(trimmedPath, "/models"):
			baseURL.Path = trimmedPath
		case strings.HasSuffix(trimmedPath, "/v1beta"), strings.HasSuffix(trimmedPath, "/v1"):
			baseURL.Path = trimmedPath + "/models"
		default:
			baseURL.Path = trimmedPath + "/v1beta/models"
		}
		if apiKey != "" {
			headers["x-goog-api-key"] = apiKey
		}
		return baseURL.String(), headers, nil

	case engine.ProviderGeminiDecision:
		var probeURL string
		switch {
		case strings.Contains(baseURL.Path, "/v1beta/"), strings.HasSuffix(trimmedPath, ":decide"):
			probeURL = origin + "/v1beta/models"
		case strings.HasSuffix(trimmedPath, "/models"):
			baseURL.Path = trimmedPath
			probeURL = baseURL.String()
		default:
			baseURL.Path = trimmedPath + "/models"
			probeURL = baseURL.String()
		}
		if apiKey != "" {
			headers["x-goog-api-key"] = apiKey
		}
		return probeURL, headers, nil

	case engine.ProviderAnthropic:
		switch {
		case strings.HasSuffix(trimmedPath, "/models"):
			baseURL.Path = trimmedPath
		case strings.HasSuffix(trimmedPath, "/v1"):
			baseURL.Path = trimmedPath + "/models"
		default:
			baseURL.Path = trimmedPath + "/v1/models"
		}
		headers["anthropic-version"] = "2023-06-01"
		if apiKey != "" {
			headers["x-api-key"] = apiKey
		}
		return baseURL.String(), headers, nil

	case engine.ProviderOpenAICompat:
		switch {
		case strings.HasSuffix(trimmedPath, "/models"):
			baseURL.Path = trimmedPath
		case strings.HasSuffix(trimmedPath, "/v1"), strings.Contains(trimmedPath, "/v1/"):
			baseURL.Path = trimmedPath + "/models"
		default:
			baseURL.Path = trimmedPath + "/v1/models"
		}
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}
		return baseURL.String(), headers, nil

	case engine.ProviderVertex:
		switch {
		case strings.HasSuffix(trimmedPath, "/models"):
			baseURL.Path = trimmedPath
		case strings.HasSuffix(trimmedPath, "/v1beta1"), strings.HasSuffix(trimmedPath, "/v1"):
			baseURL.Path = trimmedPath + "/publishers/google/models"
		default:
			baseURL.Path = trimmedPath + "/v1beta1/publishers/google/models"
		}
		if apiKey != "" {
			headers["Authorization"] = "Bearer " + apiKey
		}
		if proj := strings.TrimSpace(prof.Project); proj != "" {
			headers["X-Goog-User-Project"] = proj
		}
		return baseURL.String(), headers, nil

	default:
		return "", nil, fmt.Errorf("unsupported provider %q", prof.Provider)
	}
}

func scrubModelProbeError(raw, apiKey string, scrubber *redact.Scrubber) string {
	out := raw
	if apiKey != "" {
		out = strings.ReplaceAll(out, apiKey, redactedValue)
	}
	out = redact.SanitizeURLsInText(out)
	var secrets []string
	if apiKey != "" {
		secrets = []string{apiKey}
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	redactor := newMCPSecretRedactor(scrubber, secrets)
	return scrubAndTruncateMCPError(out, redactor)
}

func probeModelProfileWithOptions(
	ctx context.Context,
	baseClient *http.Client,
	prof engine.ModelProfile,
	apiKey string,
	airgapped bool,
	gcpAuth *gcpAuthProvider,
	scrubber *redact.Scrubber,
) (bool, int64, string) {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	if !isSupportedProfileProvider(prof.Provider) {
		return false, 0, fmt.Sprintf("unsupported provider %q", prof.Provider)
	}
	if airgapped && prof.Provider == engine.ProviderVertex {
		return false, 0, "blocked by --airgapped policy"
	}
	ep := strings.TrimSpace(resolveDefaultEndpoint(prof))
	if ep == "" {
		return false, 0, "no endpoint URL configured"
	}
	if err := validateRuntimeHTTPURL(ep, airgapped); err != nil {
		return false, 0, scrubModelProbeError(err.Error(), apiKey, scrubber)
	}

	probeCtx, cancel := context.WithTimeout(ctx, modelProbeTimeout)
	defer cancel()

	if prof.Provider == engine.ProviderVertex {
		if gcpAuth == nil {
			gcpAuth = newGCPAuthProvider(gcpAuthOptions{
				airgapped:  airgapped,
				httpClient: baseClient,
				scrubber:   scrubber,
			})
		}
		proj, err := resolveVertexProject(probeCtx, prof, gcpAuth)
		if err != nil {
			return false, 0, scrubModelProbeError(err.Error(), "", scrubber)
		}
		prof.Project = proj
		if loc := strings.TrimSpace(prof.Location); loc != "" && !IsValidVertexLocation(loc) {
			return false, 0, fmt.Sprintf("invalid vertex location %q", loc)
		}
		tok, err := gcpAuth.BearerToken(probeCtx)
		if err != nil {
			return false, 0, scrubModelProbeError(err.Error(), "", scrubber)
		}
		apiKey = tok
	} else {
		if apiKey == "" && !isLocalURL(ep) {
			return false, 0, fmt.Sprintf("missing %s", profileAPIKeyEnvName(prof))
		}
		if hasCRLFNUL(apiKey) {
			return false, 0, "API key contains CR/LF/NUL characters"
		}
	}

	probeURL, headers, err := buildProviderProbeSpec(prof, ep, apiKey)
	if err != nil {
		return false, 0, scrubModelProbeError(err.Error(), apiKey, scrubber)
	}

	req, err := http.NewRequestWithContext(probeCtx, http.MethodGet, probeURL, nil)
	if err != nil {
		return false, 0, scrubModelProbeError(err.Error(), apiKey, scrubber)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}

	client := cloneModelProbeHTTPClient(baseClient, airgapped)
	start := time.Now()
	resp, err := client.Do(req)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return false, lat, scrubModelProbeError(err.Error(), apiKey, scrubber)
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	switch {
	case resp.StatusCode == http.StatusOK:
		return true, lat, "HTTP 200"
	case resp.StatusCode >= 300 && resp.StatusCode < 400:
		return false, lat, fmt.Sprintf("HTTP %d (redirect refused)", resp.StatusCode)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		if prof.Provider == engine.ProviderVertex {
			return false, lat, fmt.Sprintf("HTTP %d (Vertex AI authentication/IAM failed — run 'gcloud auth application-default login' and verify roles/aiplatform.user)", resp.StatusCode)
		}
		return false, lat, fmt.Sprintf("HTTP %d (authentication failed)", resp.StatusCode)
	case resp.StatusCode == http.StatusTooManyRequests:
		return false, lat, "HTTP 429 (rate limited)"
	default:
		return false, lat, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}
}
