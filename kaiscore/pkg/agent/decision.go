// Package agent is the ONLY package in kais permitted to import
// google.golang.org/adk/v2 and google.golang.org/genai (Firewall Rule 3).
package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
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
	if apiKey == "" && r.cfg.Profile.APIKeyEnv != "" {
		apiKey = os.Getenv(r.cfg.Profile.APIKeyEnv)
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

var (
	reAgentURLUserinfo = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://)[^/\s'"]+@`)
	reAgentURLQuery    = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s'"]*?)\?[^\s'"]*`)
	reAgentURLFragment = regexp.MustCompile(`(?i)([a-z][a-z0-9+.-]*://[^\s'"]*?)#[^\s'"]*`)
)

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
	s = reAgentURLUserinfo.ReplaceAllString(s, "${1}")
	s = reAgentURLQuery.ReplaceAllString(s, "${1}")
	s = reAgentURLFragment.ReplaceAllString(s, "${1}")
	return s
}

func resolveProfileAPIKey(profile engine.ModelProfile, overrides map[string]string) string {
	if overrides != nil {
		if k, ok := overrides[profile.Name]; ok && k != "" {
			return k
		}
	}
	if profile.APIKeyEnv != "" {
		if v := os.Getenv(profile.APIKeyEnv); v != "" {
			return v
		}
	}
	switch profile.Provider {
	case engine.ProviderGemini, engine.ProviderGeminiDecision:
		if v := os.Getenv("GEMINI_API_KEY"); v != "" {
			return v
		}
		return os.Getenv("GOOGLE_API_KEY")
	case engine.ProviderAnthropic:
		return os.Getenv("ANTHROPIC_API_KEY")
	case engine.ProviderOpenAICompat:
		return os.Getenv("OPENAI_API_KEY")
	}
	return ""
}

func checkEndpointReachable(ctx context.Context, client *http.Client, endpoint string) (bool, int64, string) {
	if endpoint == "" {
		return false, 0, "no endpoint URL configured"
	}
	start := time.Now()
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, endpoint, nil)
	if err != nil {
		return false, 0, fmt.Sprintf("invalid endpoint URL: %s", sanitizeURLsInErrorText(err.Error()))
	}
	resp, err := client.Do(req)
	lat := time.Since(start).Milliseconds()
	if err != nil {
		return false, lat, sanitizeURLsInErrorText(err.Error())
	}
	_ = resp.Body.Close()
	// Any HTTP response (including 401/404/405 on HEAD) confirms network reachability to the host.
	return true, lat, fmt.Sprintf("HTTP %d", resp.StatusCode)
}
