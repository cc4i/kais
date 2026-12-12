package agent

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// ModelManagerConfig configures the session-scoped live model manager for System 1 and System 2.
type ModelManagerConfig struct {
	AIConfig            config.AIConfig
	MCPConfig           config.MCPConfig
	LocalExecConfig     config.LocalExecConfig
	Airgapped           bool
	APIKeys             map[string]string
	FallbackSecrets     map[string]string
	ContextManager      engine.ContextManager
	Reader              engine.ClusterReader
	PolicyGate          *policy.Gate
	Scrubber            *redact.Scrubber
	ClusterContext      string
	KubeconfigPath      string
	SessionDir          string
	UserSkillsDir       string
	HTTPClient          *http.Client
	RolloutWatchTimeout time.Duration
	RolloutPollInterval time.Duration
}

// ModelManager owns the active System 1 DecisionRouter and System 2 ADK Runtime,
// providing allowlist-only atomic build-then-swap model switching and MCP lifecycle cleanup.
type ModelManager struct {
	cfg ModelManagerConfig

	swapMu sync.Mutex
	mu     sync.RWMutex

	activeRT             *Runtime
	activeKopilotProfile string
	kopilotKeyMissing    bool

	sharedSessSvc       *JSONLSessionService
	gcpAuth             *gcpAuthProvider
	baseSkillInfos      []engine.SkillInfo
	baseStartupWarnings []string

	activeRouter        *DecisionRouter
	activeRouterProfile string

	inFlight int64
	closed   bool

	postBuildHook func(*Runtime)
}

var (
	_ engine.ModelManager           = (*ModelManager)(nil)
	_ engine.KopilotUpserter        = (*ModelManager)(nil)
	_ engine.SkillCatalogProvider   = (*ModelManager)(nil)
	_ engine.SessionCatalogProvider = (*ModelManager)(nil)
)

// NewModelManager initializes the session ModelManager from configured kais.yaml AI profiles.
// When the default Kopilot profile lacks a required API key for a non-local endpoint, it returns
// a usable Tier-0 *ModelManager paired with wrapped ErrMissingAPIKey. Unsupported providers or
// --airgapped violations fail fast with (nil, err).
func NewModelManager(ctx context.Context, cfg ModelManagerConfig) (*ModelManager, error) {
	cloned := cloneManagerConfig(cfg)
	cloned.Scrubber.RegisterStaticSecrets(cloned.APIKeys)
	cloned.Scrubber.RegisterStaticSecrets(cloned.FallbackSecrets)

	sessSvc, err := NewJSONLSessionService(cloned.SessionDir, cloned.Scrubber)
	if err != nil {
		return nil, fmt.Errorf("create JSONLSessionService: %w", err)
	}
	_, baseSkills, baseSkillWarns, _ := NewSkillsToolsetWithReport(ctx, SkillsOptions{
		UserSkillsDir: cloned.UserSkillsDir,
		Scrubber:      cloned.Scrubber,
	})
	gcpAuth := newGCPAuthProvider(gcpAuthOptions{
		airgapped:  cloned.Airgapped,
		httpClient: cloned.HTTPClient,
		scrubber:   cloned.Scrubber,
	})
	m := &ModelManager{
		cfg:                 cloned,
		sharedSessSvc:       sessSvc,
		gcpAuth:             gcpAuth,
		baseSkillInfos:      baseSkills,
		baseStartupWarnings: baseSkillWarns,
	}

	s1Profile := strings.TrimSpace(cloned.AIConfig.System1Profile)
	if s1Profile != "" {
		if p, ok := cloned.AIConfig.Profiles[s1Profile]; ok && p.Provider == engine.ProviderGeminiDecision {
			ep := resolveDefaultEndpoint(p)
			if cloned.Airgapped && !isLocalURL(ep) {
				return nil, fmt.Errorf("airgapped: system1 profile %q endpoint %q is not a local or private address", s1Profile, sanitizeEndpointURL(ep))
			}
			apiKey := resolveProfileAPIKey(p, cloned.APIKeys, cloned.FallbackSecrets)
			if apiKey != "" || isLocalURL(ep) {
				m.activeRouter = NewDecisionRouter(DecisionConfig{
					Profile:         p,
					APIKey:          apiKey,
					FallbackSecrets: cloned.FallbackSecrets,
					Airgapped:       cloned.Airgapped,
					HTTPClient:      cloned.HTTPClient,
					Scrubber:        cloned.Scrubber,
				})
				m.activeRouterProfile = s1Profile
			}
		}
	}

	s2Profile := strings.TrimSpace(cloned.AIConfig.System2Profile)
	if s2Profile == "" {
		s2Profile = strings.TrimSpace(cloned.AIConfig.DefaultProfile)
	}
	if s2Profile != "" {
		rt, err := NewRuntime(ctx, m.runtimeConfigForProfile(s2Profile))
		switch {
		case err == nil:
			m.activeRT = rt
			m.activeKopilotProfile = s2Profile
		case errors.Is(err, ErrMissingAPIKey):
			m.kopilotKeyMissing = true
			return m, sanitizeAgentError(err)
		default:
			return nil, sanitizeAgentError(fmt.Errorf("initialize System 2 model profile %q: %w", s2Profile, err))
		}
	}

	return m, nil
}

func cloneStringMap(src map[string]string) map[string]string {
	if len(src) == 0 {
		return nil
	}
	out := make(map[string]string, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
}

func mergeStringMaps(base, override map[string]string) map[string]string {
	if len(base) == 0 && len(override) == 0 {
		return nil
	}
	out := make(map[string]string, len(base)+len(override))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range override {
		out[k] = v
	}
	return out
}

func cloneManagerConfig(cfg ModelManagerConfig) ModelManagerConfig {
	out := cfg
	if len(cfg.AIConfig.Profiles) > 0 {
		profiles := make(map[string]engine.ModelProfile, len(cfg.AIConfig.Profiles))
		for k, v := range cfg.AIConfig.Profiles {
			if v.Name == "" {
				v.Name = k
			}
			profiles[k] = v
		}
		out.AIConfig.Profiles = profiles
	}
	out.APIKeys = cloneStringMap(cfg.APIKeys)
	out.FallbackSecrets = cloneStringMap(cfg.FallbackSecrets)
	if out.Scrubber == nil {
		out.Scrubber = redact.DefaultScrubber()
	}
	return out
}

func runtimeConfigFromSnapshot(cfg ModelManagerConfig, profileName string, sessSvc *JSONLSessionService) RuntimeConfig {
	aiCfg := cfg.AIConfig
	aiCfg.System2Profile = profileName
	return RuntimeConfig{
		AIConfig:            aiCfg,
		MCPConfig:           cfg.MCPConfig,
		LocalExecConfig:     cfg.LocalExecConfig,
		Airgapped:           cfg.Airgapped,
		APIKeys:             cfg.APIKeys,
		FallbackSecrets:     cfg.FallbackSecrets,
		ContextManager:      cfg.ContextManager,
		Reader:              cfg.Reader,
		PolicyGate:          cfg.PolicyGate,
		Scrubber:            cfg.Scrubber,
		ClusterContext:      cfg.ClusterContext,
		KubeconfigPath:      cfg.KubeconfigPath,
		SessionDir:          cfg.SessionDir,
		SessionService:      sessSvc,
		UserSkillsDir:       cfg.UserSkillsDir,
		HTTPClient:          cfg.HTTPClient,
		RolloutWatchTimeout: cfg.RolloutWatchTimeout,
		RolloutPollInterval: cfg.RolloutPollInterval,
	}
}

func (m *ModelManager) runtimeConfigForProfile(profileName string) RuntimeConfig {
	m.mu.RLock()
	cfgSnap := cloneManagerConfig(m.cfg)
	sessSvc := m.sharedSessSvc
	m.mu.RUnlock()
	return runtimeConfigFromSnapshot(cfgSnap, profileName, sessSvc)
}

// StartupWarnings returns scrubbed startup warnings for explicit user mcp.servers[] and user skill issues,
// including pre-loaded user skill warnings during degraded ErrMissingAPIKey startup.
func (m *ModelManager) StartupWarnings() []string {
	var out []string
	for _, w := range m.baseStartupWarnings {
		out = appendUniqueString(out, w)
	}
	if rt := m.currentRT(); rt != nil {
		for _, w := range rt.StartupWarnings() {
			out = appendUniqueString(out, w)
		}
	}
	return out
}

// ListSkills returns loaded Kopilot skills even when activeRT is nil (degraded ErrMissingAPIKey startup).
func (m *ModelManager) ListSkills() []engine.SkillInfo {
	if rt := m.currentRT(); rt != nil {
		return rt.ListSkills()
	}
	if len(m.baseSkillInfos) == 0 {
		return nil
	}
	out := make([]engine.SkillInfo, len(m.baseSkillInfos))
	copy(out, m.baseSkillInfos)
	return out
}

// ListSessions implements engine.SessionCatalogProvider using the shared lazy JSONLSessionService.
func (m *ModelManager) ListSessions(ctx context.Context, activeSessionID string) ([]engine.SessionInfo, error) {
	if m == nil || m.sharedSessSvc == nil {
		return nil, nil
	}
	return m.sharedSessSvc.ListSessions(ctx, activeSessionID)
}

// LoadSessionHistory implements engine.SessionCatalogProvider using the shared lazy JSONLSessionService.
func (m *ModelManager) LoadSessionHistory(ctx context.Context, sessionID string, maxMessages int) ([]engine.SessionMessage, error) {
	if m == nil || m.sharedSessSvc == nil {
		return nil, nil
	}
	return m.sharedSessSvc.LoadSessionHistory(ctx, sessionID, maxMessages)
}

// ListModels returns deterministic metadata for all configured kais.yaml profiles plus synthetic "router / off".
// Sensitive endpoint credentials, query parameters, and fragments are stripped from Endpoint.
func (m *ModelManager) ListModels() []engine.ModelProfileInfo {
	m.mu.RLock()
	activeKopilot := m.activeKopilotProfile
	activeRouter := m.activeRouterProfile
	hasRT := !m.closed && m.activeRT != nil
	hasRouter := !m.closed && m.activeRouter != nil
	closed := m.closed
	cfgSnap := cloneManagerConfig(m.cfg)
	gcpAuth := m.gcpAuth
	m.mu.RUnlock()

	names := make([]string, 0, len(cfgSnap.AIConfig.Profiles))
	for name := range cfgSnap.AIConfig.Profiles {
		names = append(names, name)
	}
	sort.Strings(names)

	out := make([]engine.ModelProfileInfo, 0, len(names)+1)
	for _, name := range names {
		p := cfgSnap.AIConfig.Profiles[name]
		role := engine.ModelRoleKopilot
		if p.Provider == engine.ProviderGeminiDecision {
			role = engine.ModelRoleRouter
		}
		supported := isSupportedProfileProvider(p.Provider)
		ep := resolveDefaultEndpoint(p)
		airOK := profileAirgapAllowed(cfgSnap.Airgapped, cfgSnap.AIConfig.Profiles, p)

		active := (role == engine.ModelRoleKopilot && hasRT && name == activeKopilot) ||
			(role == engine.ModelRoleRouter && hasRouter && name == activeRouter)

		var hasCreds bool
		var notReadyReason string
		if p.Provider == engine.ProviderVertex {
			if active {
				hasCreds = true
			} else if airOK {
				hasCreds, notReadyReason = checkVertexLocalReadiness(gcpAuth, p)
			}
		} else {
			hasCreds = isLocalURL(ep) || resolveProfileAPIKey(p, cfgSnap.APIKeys, cfgSnap.FallbackSecrets) != ""
			if !hasCreds {
				notReadyReason = fmt.Sprintf("missing key (%s)", profileAPIKeyEnvName(p))
			}
		}

		ready := !closed && supported && airOK && hasCreds

		status := "ready"
		switch {
		case closed:
			status = "closed"
		case active:
			status = "active"
		case !supported:
			status = "unsupported provider"
		case !airOK:
			status = "blocked (--airgapped)"
		case !hasCreds:
			status = notReadyReason
		}

		out = append(out, engine.ModelProfileInfo{
			Profile:          name,
			Role:             role,
			Provider:         p.Provider,
			Model:            p.Model,
			Endpoint:         sanitizeEndpointURL(ep),
			Active:           active,
			Ready:            ready,
			AirgappedAllowed: airOK,
			Status:           status,
		})
	}

	offStatus := "disabled"
	if closed {
		offStatus = "closed"
	}
	out = append(out, engine.ModelProfileInfo{
		Profile:          "off",
		Role:             engine.ModelRoleRouter,
		Provider:         "none",
		Model:            "off",
		Active:           !hasRouter,
		Ready:            !closed,
		AirgappedAllowed: true,
		Status:           offStatus,
	})
	return out
}

func profileAirgapAllowed(airgapped bool, profiles map[string]engine.ModelProfile, p engine.ModelProfile) bool {
	if !airgapped {
		return true
	}
	if err := airgapCheck(p); err != nil {
		return false
	}
	if p.FallbackProfile != "" {
		if fb, ok := profiles[p.FallbackProfile]; ok {
			if err := airgapCheck(fb); err != nil {
				return false
			}
		}
	}
	return true
}

func isSupportedProfileProvider(provider string) bool {
	switch provider {
	case engine.ProviderGemini, engine.ProviderAnthropic, engine.ProviderOpenAICompat, engine.ProviderGeminiDecision, engine.ProviderVertex:
		return true
	default:
		return false
	}
}

func profileAPIKeyEnvName(p engine.ModelProfile) string {
	if env := strings.TrimSpace(p.APIKeyEnv); env != "" {
		return env
	}
	return defaultAPIKeyEnv(p.Provider)
}

// ActiveKopilot returns the active Kopilot profile name, display model label, and status.
func (m *ModelManager) ActiveKopilot() (profile, model, status string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return "", "unconfigured", "closed"
	}
	if m.activeRT == nil {
		if m.kopilotKeyMissing {
			return "", "key missing", "missing key"
		}
		return "", "unconfigured", "unconfigured"
	}
	prof := m.cfg.AIConfig.Profiles[m.activeKopilotProfile]
	modelLabel := strings.TrimSpace(prof.Model)
	if modelLabel == "" {
		modelLabel = m.activeKopilotProfile
	}
	return m.activeKopilotProfile, modelLabel, "active"
}

// ActiveRouter returns the active Router profile name, display model label ("off" when disabled), and status.
func (m *ModelManager) ActiveRouter() (profile, model, status string) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return "", "off", "closed"
	}
	if m.activeRouter == nil {
		return "", "off", "disabled"
	}
	prof := m.cfg.AIConfig.Profiles[m.activeRouterProfile]
	modelLabel := strings.TrimSpace(prof.Model)
	if modelLabel == "" {
		modelLabel = m.activeRouterProfile
	}
	return m.activeRouterProfile, modelLabel, "active"
}

// DeepAgent returns an in-flight-tracked DeepAgent facade for the active Kopilot runtime,
// or nil when no Kopilot runtime is active (unconfigured, degraded ErrMissingAPIKey, or closed).
func (m *ModelManager) DeepAgent() engine.DeepAgent {
	m.mu.RLock()
	active := !m.closed && m.activeRT != nil
	m.mu.RUnlock()
	if !active {
		return nil
	}
	return &managedDeepAgent{mgr: m}
}

// DecisionRouter returns the active System 1 DecisionRouter, or nil when disabled or closed.
func (m *ModelManager) DecisionRouter() engine.DecisionRouter {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed || m.activeRouter == nil {
		return nil
	}
	return m.activeRouter
}

// SwitchKopilot validates allowlist profileName, builds the full new ADK Runtime before swapping,
// atomically replaces the active runtime under lock, and closes the prior runtime outside lock.
func (m *ModelManager) SwitchKopilot(ctx context.Context, profileName string) error {
	m.swapMu.Lock()
	defer m.swapMu.Unlock()

	target := strings.TrimSpace(profileName)
	if target == "" {
		return errors.New("kopilot profile name must not be empty")
	}
	if target == "off" {
		return errors.New("kopilot cannot be turned off (select a configured kopilot profile)")
	}

	m.mu.RLock()
	closed := m.closed
	inFlight := m.inFlight
	activeRT := m.activeRT
	activeProfile := m.activeKopilotProfile
	hook := m.postBuildHook
	cfgSnap := cloneManagerConfig(m.cfg)
	sessSvc := m.sharedSessSvc
	m.mu.RUnlock()

	prof, ok := cfgSnap.AIConfig.Profiles[target]
	if !ok {
		return fmt.Errorf("unknown model profile %q", target)
	}
	if prof.Provider == engine.ProviderGeminiDecision {
		return fmt.Errorf("profile %q is a router profile (use :model router %s)", target, target)
	}
	if !isSupportedProfileProvider(prof.Provider) {
		return fmt.Errorf("unsupported Kopilot provider %q on profile %q", prof.Provider, target)
	}

	if closed {
		return errors.New("model manager is closed")
	}
	if inFlight > 0 || (activeRT != nil && activeRT.IsBusy()) {
		return errors.New("cannot switch Kopilot model while an AI turn or confirmation is in progress")
	}
	if activeRT != nil && activeProfile == target {
		return nil
	}

	if cfgSnap.Airgapped {
		if err := airgapCheck(prof); err != nil {
			return err
		}
		if prof.FallbackProfile != "" {
			if fb, exists := cfgSnap.AIConfig.Profiles[prof.FallbackProfile]; exists {
				if err := airgapCheck(fb); err != nil {
					return fmt.Errorf("fallback: %w", err)
				}
			}
		}
	}

	if prof.Provider != engine.ProviderVertex {
		ep := resolveDefaultEndpoint(prof)
		if !isLocalURL(ep) && resolveProfileAPIKey(prof, cfgSnap.APIKeys, cfgSnap.FallbackSecrets) == "" {
			return fmt.Errorf("%w: profile %q requires an API key for non-local endpoint %q (set %s or apiKeyEnv in kais.yaml)",
				ErrMissingAPIKey, target, sanitizeEndpointURL(ep), profileAPIKeyEnvName(prof))
		}
	}

	newRT, err := NewRuntime(ctx, runtimeConfigFromSnapshot(cfgSnap, target, sessSvc))
	if err != nil {
		return sanitizeAgentError(err)
	}
	if hook != nil {
		hook(newRT)
	}

	m.mu.Lock()
	if m.closed || m.inFlight > 0 || (m.activeRT != nil && m.activeRT.IsBusy()) {
		isClosed := m.closed
		m.mu.Unlock()
		_ = newRT.Close()
		if isClosed {
			return errors.New("model manager is closed")
		}
		return errors.New("cannot switch Kopilot model while an AI turn or confirmation is in progress")
	}
	oldRT := m.activeRT
	m.activeRT = newRT
	m.activeKopilotProfile = target
	m.kopilotKeyMissing = false
	m.mu.Unlock()

	if oldRT != nil {
		_ = oldRT.InvalidatePending("kopilot-model-switched")
		_ = oldRT.Close()
	}
	return nil
}

// ProbeModelProfile validates and probes profile with temporary fallbackSecrets (3s, no redirects,
// dial-guarded, scrubbed errors) without mutating ModelManager state.
func (m *ModelManager) ProbeModelProfile(ctx context.Context, profile engine.ModelProfile, fallbackSecrets map[string]string) error {
	m.mu.RLock()
	closed := m.closed
	cfgSnap := cloneManagerConfig(m.cfg)
	m.mu.RUnlock()

	if closed {
		return errors.New("model manager is closed")
	}
	if strings.TrimSpace(profile.Model) == "" {
		return errors.New("kopilot model must not be empty")
	}
	if !isSupportedProfileProvider(profile.Provider) {
		return fmt.Errorf("unsupported provider %q", profile.Provider)
	}

	cfgSnap.Scrubber.RegisterStaticSecrets(fallbackSecrets)
	mergedFallback := mergeStringMaps(cfgSnap.FallbackSecrets, fallbackSecrets)
	mh := ProbeModelProfileWithSecrets(ctx, profile, cfgSnap.Airgapped, cfgSnap.APIKeys, mergedFallback, cfgSnap.HTTPClient)
	if !mh.Healthy {
		if cfgSnap.Airgapped && !mh.AirgappedAllowed {
			return fmt.Errorf("airgapped: %s", mh.Message)
		}
		return errors.New(scrubTextFull(mh.Message, cfgSnap.Scrubber))
	}
	return nil
}

// UpsertAndActivateKopilot atomically builds a new ADK Runtime for profile (with merged fallbackSecrets),
// swaps it in under lock, commits the updated AIConfig/FallbackSecrets, and closes the old Runtime.
// On busy or build failure, the previously active Runtime and config remain completely untouched.
func (m *ModelManager) UpsertAndActivateKopilot(ctx context.Context, profile engine.ModelProfile, fallbackSecrets map[string]string) error {
	target := strings.TrimSpace(profile.Name)
	if target == "" {
		return errors.New("kopilot profile name must not be empty")
	}
	if target == "off" {
		return errors.New("kopilot profile name cannot be \"off\"")
	}
	if profile.Provider == engine.ProviderGeminiDecision {
		return fmt.Errorf("profile %q is a router profile (cannot activate as Kopilot)", target)
	}
	if !isSupportedProfileProvider(profile.Provider) {
		return fmt.Errorf("unsupported Kopilot provider %q on profile %q", profile.Provider, target)
	}
	if strings.TrimSpace(profile.Model) == "" {
		return fmt.Errorf("kopilot profile %q model must not be empty", target)
	}
	profile.Name = target
	if profile.Provider == engine.ProviderVertex && strings.TrimSpace(profile.Location) == "" {
		profile.Location = config.DefaultAutoVertexLocation
	}

	m.swapMu.Lock()
	defer m.swapMu.Unlock()

	m.mu.RLock()
	closed := m.closed
	inFlight := m.inFlight
	activeRT := m.activeRT
	hook := m.postBuildHook
	cfgSnap := cloneManagerConfig(m.cfg)
	sessSvc := m.sharedSessSvc
	m.mu.RUnlock()

	if closed {
		return errors.New("model manager is closed")
	}
	if inFlight > 0 || (activeRT != nil && activeRT.IsBusy()) {
		return errors.New("cannot activate Kopilot model while an AI turn or confirmation is in progress")
	}

	if cfgSnap.Airgapped {
		if err := airgapCheck(profile); err != nil {
			return err
		}
		if profile.FallbackProfile != "" {
			if fb, exists := cfgSnap.AIConfig.Profiles[profile.FallbackProfile]; exists {
				if err := airgapCheck(fb); err != nil {
					return fmt.Errorf("fallback: %w", err)
				}
			}
		}
	}

	cfgSnap.Scrubber.RegisterStaticSecrets(fallbackSecrets)
	mergedFallback := mergeStringMaps(cfgSnap.FallbackSecrets, fallbackSecrets)

	if profile.Provider != engine.ProviderVertex {
		ep := resolveDefaultEndpoint(profile)
		if !isLocalURL(ep) && resolveProfileAPIKey(profile, cfgSnap.APIKeys, mergedFallback) == "" {
			return fmt.Errorf("%w: profile %q requires an API key for non-local endpoint %q (set %s or apiKeyEnv in kais.yaml)",
				ErrMissingAPIKey, target, sanitizeEndpointURL(ep), profileAPIKeyEnvName(profile))
		}
	}

	if cfgSnap.AIConfig.Profiles == nil {
		cfgSnap.AIConfig.Profiles = make(map[string]engine.ModelProfile, 1)
	}
	cfgSnap.AIConfig.Profiles[target] = profile
	cfgSnap.AIConfig.DefaultProfile = target
	cfgSnap.AIConfig.System2Profile = target
	cfgSnap.FallbackSecrets = mergedFallback

	newRT, err := NewRuntime(ctx, runtimeConfigFromSnapshot(cfgSnap, target, sessSvc))
	if err != nil {
		return sanitizeAgentError(err)
	}
	if hook != nil {
		hook(newRT)
	}

	m.mu.Lock()
	if m.closed || m.inFlight > 0 || (m.activeRT != nil && m.activeRT.IsBusy()) {
		isClosed := m.closed
		m.mu.Unlock()
		_ = newRT.Close()
		if isClosed {
			return errors.New("model manager is closed")
		}
		return errors.New("cannot activate Kopilot model while an AI turn or confirmation is in progress")
	}
	oldRT := m.activeRT
	if m.cfg.AIConfig.Profiles == nil {
		m.cfg.AIConfig.Profiles = make(map[string]engine.ModelProfile, 1)
	}
	m.cfg.AIConfig.Profiles[target] = profile
	m.cfg.AIConfig.DefaultProfile = target
	m.cfg.AIConfig.System2Profile = target
	m.cfg.FallbackSecrets = cloneStringMap(mergedFallback)
	m.activeRT = newRT
	m.activeKopilotProfile = target
	m.kopilotKeyMissing = false
	m.mu.Unlock()

	if oldRT != nil {
		_ = oldRT.InvalidatePending("kopilot-model-switched")
		_ = oldRT.Close()
	}
	return nil
}

// UpsertAndActivateRouter atomically configures or swaps the live System 1 DecisionRouter
// with merged fallbackSecrets, enforcing airgap and missing-API-key guards without disturbing
// the active Kopilot Runtime.
func (m *ModelManager) UpsertAndActivateRouter(profile engine.ModelProfile, fallbackSecrets map[string]string) error {
	target := strings.TrimSpace(profile.Name)
	if target == "" {
		return errors.New("router profile name must not be empty")
	}
	if target == "off" {
		return errors.New("router profile name cannot be \"off\"")
	}
	if profile.Provider != engine.ProviderGeminiDecision {
		return fmt.Errorf("profile %q has provider %q (router requires %q)", target, profile.Provider, engine.ProviderGeminiDecision)
	}
	if strings.TrimSpace(profile.Model) == "" {
		return fmt.Errorf("router profile %q model must not be empty", target)
	}
	profile.Name = target

	m.swapMu.Lock()
	defer m.swapMu.Unlock()

	m.mu.RLock()
	closed := m.closed
	inFlight := m.inFlight
	activeRT := m.activeRT
	cfgSnap := cloneManagerConfig(m.cfg)
	m.mu.RUnlock()

	if closed {
		return errors.New("model manager is closed")
	}
	if inFlight > 0 || (activeRT != nil && activeRT.IsBusy()) {
		return errors.New("cannot activate router model while an AI turn or confirmation is in progress")
	}

	ep := resolveDefaultEndpoint(profile)
	if cfgSnap.Airgapped && !isLocalURL(ep) {
		return fmt.Errorf("airgapped: profile %q endpoint %q is not a local or private address", target, sanitizeEndpointURL(ep))
	}

	cfgSnap.Scrubber.RegisterStaticSecrets(fallbackSecrets)
	mergedFallback := mergeStringMaps(cfgSnap.FallbackSecrets, fallbackSecrets)
	apiKey := resolveProfileAPIKey(profile, cfgSnap.APIKeys, mergedFallback)
	if apiKey == "" && !isLocalURL(ep) {
		return fmt.Errorf("%w: router profile %q requires an API key for non-local endpoint %q (set %s or apiKeyEnv in kais.yaml)",
			ErrMissingAPIKey, target, sanitizeEndpointURL(ep), profileAPIKeyEnvName(profile))
	}

	newRouter := NewDecisionRouter(DecisionConfig{
		Profile:         profile,
		APIKey:          apiKey,
		FallbackSecrets: mergedFallback,
		Airgapped:       cfgSnap.Airgapped,
		HTTPClient:      cfgSnap.HTTPClient,
		Scrubber:        cfgSnap.Scrubber,
	})

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("model manager is closed")
	}
	if m.inFlight > 0 || (m.activeRT != nil && m.activeRT.IsBusy()) {
		m.mu.Unlock()
		return errors.New("cannot activate router model while an AI turn or confirmation is in progress")
	}
	if m.cfg.AIConfig.Profiles == nil {
		m.cfg.AIConfig.Profiles = make(map[string]engine.ModelProfile, 1)
	}
	m.cfg.AIConfig.Profiles[target] = profile
	m.cfg.AIConfig.System1Profile = target
	m.cfg.FallbackSecrets = cloneStringMap(mergedFallback)
	m.activeRouter = newRouter
	m.activeRouterProfile = target
	m.mu.Unlock()
	return nil
}

// SwitchRouter switches System 1 routing to a configured gemini-decision profile or "off".
// Kopilot Runtime and SessionID remain untouched.
func (m *ModelManager) SwitchRouter(profileName string) error {
	m.swapMu.Lock()
	defer m.swapMu.Unlock()

	target := strings.TrimSpace(profileName)
	if target == "" {
		return errors.New("router profile name must not be empty")
	}

	m.mu.RLock()
	closed := m.closed
	inFlight := m.inFlight
	activeRT := m.activeRT
	cfgSnap := cloneManagerConfig(m.cfg)
	m.mu.RUnlock()

	if closed {
		return errors.New("model manager is closed")
	}
	if inFlight > 0 || (activeRT != nil && activeRT.IsBusy()) {
		return errors.New("cannot switch router model while an AI turn or confirmation is in progress")
	}

	if target == "off" {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return errors.New("model manager is closed")
		}
		if m.inFlight > 0 || (m.activeRT != nil && m.activeRT.IsBusy()) {
			m.mu.Unlock()
			return errors.New("cannot switch router model while an AI turn or confirmation is in progress")
		}
		m.activeRouter = nil
		m.activeRouterProfile = ""
		m.mu.Unlock()
		return nil
	}

	prof, ok := cfgSnap.AIConfig.Profiles[target]
	if !ok {
		return fmt.Errorf("unknown router profile %q", target)
	}
	if prof.Provider != engine.ProviderGeminiDecision {
		return fmt.Errorf("profile %q has provider %q (router requires %q)", target, prof.Provider, engine.ProviderGeminiDecision)
	}

	ep := resolveDefaultEndpoint(prof)
	if cfgSnap.Airgapped && !isLocalURL(ep) {
		return fmt.Errorf("airgapped: profile %q endpoint %q is not a local or private address", target, sanitizeEndpointURL(ep))
	}
	apiKey := resolveProfileAPIKey(prof, cfgSnap.APIKeys, cfgSnap.FallbackSecrets)
	if apiKey == "" && !isLocalURL(ep) {
		return fmt.Errorf("%w: router profile %q requires an API key for non-local endpoint %q (set %s or apiKeyEnv in kais.yaml)",
			ErrMissingAPIKey, target, sanitizeEndpointURL(ep), profileAPIKeyEnvName(prof))
	}

	newRouter := NewDecisionRouter(DecisionConfig{
		Profile:         prof,
		APIKey:          apiKey,
		FallbackSecrets: cfgSnap.FallbackSecrets,
		Airgapped:       cfgSnap.Airgapped,
		HTTPClient:      cfgSnap.HTTPClient,
		Scrubber:        cfgSnap.Scrubber,
	})

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return errors.New("model manager is closed")
	}
	if m.inFlight > 0 || (m.activeRT != nil && m.activeRT.IsBusy()) {
		m.mu.Unlock()
		return errors.New("cannot switch router model while an AI turn or confirmation is in progress")
	}
	m.activeRouter = newRouter
	m.activeRouterProfile = target
	m.mu.Unlock()
	return nil
}

// Close shuts down the active Kopilot runtime (reaping any stdio MCP subprocesses)
// and clears active references so subsequent DeepAgent() and DecisionRouter() calls return nil.
func (m *ModelManager) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	rt := m.activeRT
	m.activeRT = nil
	m.activeKopilotProfile = ""
	m.activeRouter = nil
	m.activeRouterProfile = ""
	m.mu.Unlock()

	if rt != nil {
		return rt.Close()
	}
	return nil
}

func (m *ModelManager) currentRT() *Runtime {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return nil
	}
	return m.activeRT
}

func (m *ModelManager) acquireActiveRT() (*Runtime, func(), error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || m.activeRT == nil {
		return nil, nil, errors.New("kopilot runtime is not configured or has been closed")
	}
	rt := m.activeRT
	m.inFlight++
	var once sync.Once
	return rt, func() {
		once.Do(func() {
			m.mu.Lock()
			m.inFlight--
			m.mu.Unlock()
		})
	}, nil
}

func sanitizeAgentError(err error) error {
	if err == nil {
		return nil
	}
	clean := sanitizeURLsInErrorText(err.Error())
	if errors.Is(err, ErrMissingAPIKey) {
		prefix := ErrMissingAPIKey.Error() + ": "
		clean = strings.TrimPrefix(clean, prefix)
		return fmt.Errorf("%w: %s", ErrMissingAPIKey, clean)
	}
	return errors.New(clean)
}

type managedDeepAgent struct {
	mgr *ModelManager
}

var _ engine.DeepAgent = (*managedDeepAgent)(nil)
var _ engine.ConfirmationAgent = (*managedDeepAgent)(nil)

func (a *managedDeepAgent) Analyze(ctx context.Context, req engine.DeepAnalysisRequest, onDelta func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	rt, release, err := a.mgr.acquireActiveRT()
	if err != nil {
		return nil, err
	}
	defer release()
	return rt.Analyze(ctx, req, onDelta)
}

func (a *managedDeepAgent) CheckModels(ctx context.Context) ([]engine.ModelHealth, error) {
	rt := a.mgr.currentRT()
	if rt == nil {
		a.mgr.mu.RLock()
		cfgSnap := cloneManagerConfig(a.mgr.cfg)
		a.mgr.mu.RUnlock()
		return CheckConfiguredModelsWithSecrets(ctx, cfgSnap.AIConfig, cfgSnap.Airgapped, cfgSnap.APIKeys, cfgSnap.FallbackSecrets, cfgSnap.HTTPClient), nil
	}
	return rt.CheckModels(ctx)
}

func (a *managedDeepAgent) LastOutboundPayload() string {
	rt := a.mgr.currentRT()
	if rt == nil {
		return ""
	}
	return rt.LastOutboundPayload()
}

func (a *managedDeepAgent) ConfirmPending(ctx context.Context, sessionID string, decision engine.ConfirmationDecision, onDelta func(engine.StreamDelta)) (*engine.DeepAnalysisResult, error) {
	rt, release, err := a.mgr.acquireActiveRT()
	if err != nil {
		return nil, err
	}
	defer release()
	return rt.ConfirmPending(ctx, sessionID, decision, onDelta)
}

func (a *managedDeepAgent) InvalidatePending(reason string) bool {
	rt := a.mgr.currentRT()
	if rt == nil {
		return false
	}
	return rt.InvalidatePending(reason)
}

func (a *managedDeepAgent) InvalidatePendingIfStale(liveContext string, liveEpoch uint64, reason string) bool {
	rt := a.mgr.currentRT()
	if rt == nil {
		return false
	}
	return rt.InvalidatePendingIfStale(liveContext, liveEpoch, reason)
}
