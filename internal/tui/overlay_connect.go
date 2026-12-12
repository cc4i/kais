package tui

import (
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type connectStep int

const (
	connectStepProvider connectStep = iota
	connectStepConfigure
	connectStepProbe
)

type connectProviderKind int

const (
	connectProviderGemini connectProviderKind = iota
	connectProviderAnthropic
	connectProviderOpenAI
	connectProviderOllama
	connectProviderVertex
	connectProviderDecision
)

type connectProviderSpec struct {
	kind            connectProviderKind
	label           string
	engineProvider  string
	apiKeyEnv       string
	defaultModel    string
	defaultBaseURL  string
	defaultLocation string
	cloud           bool
	hint            string
}

var connectProviders = []connectProviderSpec{
	{ //nolint:gosec // apiKeyEnv stores env var names, not secrets
		kind:           connectProviderGemini,
		label:          "Gemini (Google AI)",
		engineProvider: engine.ProviderGemini,
		apiKeyEnv:      "GEMINI_API_KEY",
		defaultModel:   config.DefaultAutoGeminiModel,
		cloud:          true,
		hint:           "AIza... API key",
	},
	{ //nolint:gosec // apiKeyEnv stores env var names, not secrets
		kind:           connectProviderAnthropic,
		label:          "Claude (Anthropic)",
		engineProvider: engine.ProviderAnthropic,
		apiKeyEnv:      "ANTHROPIC_API_KEY",
		defaultModel:   config.DefaultAutoAnthropicModel,
		cloud:          true,
		hint:           "sk-ant-... API key",
	},
	{ //nolint:gosec // apiKeyEnv stores env var names, not secrets
		kind:           connectProviderOpenAI,
		label:          "OpenAI / Compatible",
		engineProvider: engine.ProviderOpenAICompat,
		apiKeyEnv:      "OPENAI_API_KEY",
		defaultModel:   config.DefaultAutoOpenAIModel,
		defaultBaseURL: config.DefaultOpenAIBaseURL,
		cloud:          true,
		hint:           "sk-... key & endpoint URL",
	},
	{
		kind:           connectProviderOllama,
		label:          "Local Ollama",
		engineProvider: engine.ProviderOpenAICompat,
		defaultBaseURL: config.DefaultOllamaBaseURL,
		cloud:          false,
		hint:           "Local tags on 127.0.0.1:11434 (airgap-safe)",
	},
	{
		kind:            connectProviderVertex,
		label:           "Vertex AI (GCP ADC)",
		engineProvider:  engine.ProviderVertex,
		defaultModel:    config.DefaultAutoVertexModel,
		defaultLocation: config.DefaultAutoVertexLocation,
		cloud:           true,
		hint:            "Pure-Go ADC / gcloud login (no API key)",
	},
	{ //nolint:gosec // apiKeyEnv stores env var names, not secrets
		kind:           connectProviderDecision,
		label:          "Gemini Decision Router (S1)",
		engineProvider: engine.ProviderGeminiDecision,
		apiKeyEnv:      "GEMINI_API_KEY",
		defaultModel:   config.DefaultAutoDecisionModel,
		cloud:          true,
		hint:           "AIza... API key (fast System 1 classifier)",
	},
}

// ConnectOverlayState owns the 3-step :connect wizard state, masked text inputs,
// Update-managed input view snapshots, and asynchronous probe/error state.
type ConnectOverlayState struct {
	step            connectStep
	providerCursor  int
	airgapped       bool
	hasActiveRouter bool
	fieldCursor     int

	apiKeyInput        textinput.Model
	modelInput         textinput.Model
	baseURLInput       textinput.Model
	projectInput       textinput.Model
	locationInput      textinput.Model
	decisionModelInput textinput.Model
	decisionKeyInput   textinput.Model

	apiKeyView        string
	modelView         string
	baseURLView       string
	projectView       string
	locationView      string
	decisionModelView string
	decisionKeyView   string

	modelCustomized      bool
	decisionEnabled      bool
	decisionDefaultedFor connectProviderKind

	ollamaModels  []string
	ollamaCursor  int
	ollamaLoading bool
	ollamaErr     string

	probing bool
	errMsg  string
	infoMsg string
}

// Open resets and initializes the 3-step :connect overlay state.
func (c *ConnectOverlayState) Open(theme Theme, airgapped bool, routerActive bool) {
	styles := BuildTextInputStyles(theme)
	newInput := func(placeholder string, masked bool) textinput.Model {
		ti := textinput.New()
		ti.Prompt = ""
		ti.Placeholder = placeholder
		ti.CharLimit = MaxInputPasteBytes
		ti.SetStyles(styles)
		if masked {
			ti.EchoMode = textinput.EchoPassword
			ti.EchoCharacter = '•'
		}
		return ti
	}

	c.step = connectStepProvider
	c.airgapped = airgapped
	c.hasActiveRouter = routerActive
	c.providerCursor = int(connectProviderGemini)
	if airgapped {
		c.providerCursor = int(connectProviderOllama)
	}
	c.fieldCursor = 0
	c.apiKeyInput = newInput("Paste or type API key...", true)
	c.modelInput = newInput("Model slug...", false)
	c.baseURLInput = newInput("https://api.openai.com/v1", false)
	c.projectInput = newInput("my-gcp-project", false)
	c.locationInput = newInput(config.DefaultAutoVertexLocation, false)
	c.decisionModelInput = newInput(config.DefaultAutoDecisionModel, false)
	c.decisionModelInput.SetValue(config.DefaultAutoDecisionModel)
	c.decisionKeyInput = newInput("Optional if GEMINI_API_KEY already set...", true)

	c.apiKeyView = ""
	c.modelView = ""
	c.baseURLView = ""
	c.projectView = ""
	c.locationView = ""
	c.decisionModelView = ""
	c.decisionKeyView = ""
	c.modelCustomized = false
	c.decisionEnabled = false

	c.ollamaModels = nil
	c.ollamaCursor = 0
	c.ollamaLoading = false
	c.ollamaErr = ""

	c.probing = false
	c.errMsg = ""
	c.infoMsg = ""
	c.applyProviderDefaults(true)
	c.syncFieldFocus()
}

// Close wipes any sensitive draft key bytes and blurs all inputs.
func (c *ConnectOverlayState) Close() {
	c.apiKeyInput.SetValue("")
	c.apiKeyInput.Blur()
	c.decisionKeyInput.SetValue("")
	c.decisionKeyInput.Blur()
	c.modelInput.Blur()
	c.baseURLInput.Blur()
	c.projectInput.Blur()
	c.locationInput.Blur()
	c.decisionModelInput.Blur()
	c.apiKeyView = ""
	c.modelView = ""
	c.baseURLView = ""
	c.projectView = ""
	c.locationView = ""
	c.decisionModelView = ""
	c.decisionKeyView = ""
	c.decisionEnabled = false
	c.probing = false
	c.ollamaLoading = false
	c.errMsg = ""
	c.infoMsg = ""
}

func (c *ConnectOverlayState) selectedProvider() connectProviderKind {
	if c.providerCursor < 0 || c.providerCursor >= len(connectProviders) {
		return connectProviderGemini
	}
	return connectProviders[c.providerCursor].kind
}

func (c *ConnectOverlayState) selectedSpec() connectProviderSpec {
	return connectProviders[clampIndex(c.providerCursor, len(connectProviders))]
}

func (c *ConnectOverlayState) isProviderDisabled(spec connectProviderSpec) bool {
	return c.airgapped && spec.cloud
}

func (c *ConnectOverlayState) applyProviderDefaults(forceModel bool) {
	spec := c.selectedSpec()
	if forceModel || !c.modelCustomized || strings.TrimSpace(c.modelInput.Value()) == "" {
		defModel := spec.defaultModel
		if spec.kind == connectProviderOllama && len(c.ollamaModels) > 0 {
			defModel = c.ollamaModels[clampIndex(c.ollamaCursor, len(c.ollamaModels))]
		}
		c.modelInput.SetValue(defModel)
		c.modelCustomized = false
	}
	switch spec.kind {
	case connectProviderOllama:
		baseURL := config.DefaultOllamaBaseURL
		if _, resolvedBase, ok := config.ResolveOllamaTagsURL(); ok && strings.TrimSpace(resolvedBase) != "" {
			baseURL = resolvedBase
		}
		c.baseURLInput.SetValue(baseURL)
		c.apiKeyInput.SetValue("")
	case connectProviderOpenAI:
		c.baseURLInput.SetValue(spec.defaultBaseURL)
	case connectProviderVertex:
		c.baseURLInput.SetValue("")
		if strings.TrimSpace(c.locationInput.Value()) == "" {
			c.locationInput.SetValue(config.DefaultAutoVertexLocation)
		}
	default:
		c.baseURLInput.SetValue("")
	}
	if forceModel || c.decisionDefaultedFor != spec.kind {
		c.applyDecisionDefault()
	}
}

func (c *ConnectOverlayState) applyDecisionDefault() {
	spec := c.selectedSpec()
	c.decisionEnabled = spec.kind == connectProviderGemini && !c.airgapped && !c.hasActiveRouter
	c.decisionDefaultedFor = spec.kind
	if strings.TrimSpace(c.decisionModelInput.Value()) == "" {
		c.decisionModelInput.SetValue(config.DefaultAutoDecisionModel)
	}
}

func (c *ConnectOverlayState) fieldIDs() []string {
	var ids []string
	switch c.selectedProvider() {
	case connectProviderOpenAI:
		ids = []string{"apikey", "model", "baseurl"}
	case connectProviderOllama:
		ids = []string{"model", "baseurl"}
	case connectProviderVertex:
		ids = []string{"project", "location", "model"}
	case connectProviderDecision:
		return []string{"apikey", "model"}
	default:
		ids = []string{"apikey", "model"}
	}
	if !c.airgapped {
		ids = append(ids, "decision_toggle")
		if c.decisionEnabled {
			ids = append(ids, "decision_model")
			if c.selectedProvider() != connectProviderGemini {
				ids = append(ids, "decision_apikey")
			}
		}
	}
	return ids
}

func (c *ConnectOverlayState) activeFieldInput() (*textinput.Model, string) {
	ids := c.fieldIDs()
	if len(ids) == 0 {
		return nil, ""
	}
	id := ids[clampIndex(c.fieldCursor, len(ids))]
	switch id {
	case "apikey":
		return &c.apiKeyInput, id
	case "model":
		return &c.modelInput, id
	case "baseurl":
		return &c.baseURLInput, id
	case "project":
		return &c.projectInput, id
	case "location":
		return &c.locationInput, id
	case "decision_model":
		return &c.decisionModelInput, id
	case "decision_apikey":
		return &c.decisionKeyInput, id
	default:
		return nil, id
	}
}

func (c *ConnectOverlayState) syncFieldFocus() {
	c.apiKeyInput.Blur()
	c.modelInput.Blur()
	c.baseURLInput.Blur()
	c.projectInput.Blur()
	c.locationInput.Blur()
	c.decisionModelInput.Blur()
	c.decisionKeyInput.Blur()
	if c.step != connectStepConfigure {
		return
	}
	if in, _ := c.activeFieldInput(); in != nil {
		in.Focus()
	}
}

func (c *ConnectOverlayState) syncInputSnapshots(overlayW int) {
	fieldW := max(min(overlayW-26, 48), 12)
	syncOne := func(in *textinput.Model) string {
		in.SetWidth(fieldW)
		return SanitizeInline(in.View())
	}
	c.apiKeyView = syncOne(&c.apiKeyInput)
	c.modelView = syncOne(&c.modelInput)
	c.baseURLView = syncOne(&c.baseURLInput)
	c.projectView = syncOne(&c.projectInput)
	c.locationView = syncOne(&c.locationInput)
	c.decisionModelView = syncOne(&c.decisionModelInput)
	c.decisionKeyView = syncOne(&c.decisionKeyInput)
}

func (c *ConnectOverlayState) setOllamaModels(models []string, err error) {
	c.ollamaLoading = false
	if err != nil {
		c.ollamaModels = nil
		c.ollamaErr = SanitizeInline(err.Error())
		return
	}
	c.ollamaErr = ""
	c.ollamaModels = slices.Clone(models)
	c.ollamaCursor = 0
	if c.selectedProvider() == connectProviderOllama && len(c.ollamaModels) > 0 && !c.modelCustomized {
		c.modelInput.SetValue(c.ollamaModels[0])
	}
}

func (c *ConnectOverlayState) applySmartDetectFromKey(allowSwitch bool) {
	val := strings.TrimSpace(c.apiKeyInput.Value())
	if val == "" {
		return
	}
	detProv, _, detModel, detBaseURL, ok := config.DetectAPIKeyProvider(val)
	if !ok {
		return
	}
	var target connectProviderKind
	switch detProv {
	case engine.ProviderAnthropic:
		target = connectProviderAnthropic
	case engine.ProviderGemini:
		target = connectProviderGemini
	case engine.ProviderOpenAICompat:
		target = connectProviderOpenAI
	default:
		return
	}
	if c.airgapped {
		c.errMsg = "Cloud API keys are blocked in --airgapped mode (use Local Ollama)"
		return
	}
	if c.selectedProvider() == connectProviderDecision && target == connectProviderGemini {
		if strings.TrimSpace(c.modelInput.Value()) == "" {
			c.modelInput.SetValue(config.DefaultAutoDecisionModel)
		}
		return
	}
	if allowSwitch && target != c.selectedProvider() {
		c.providerCursor = int(target)
		c.modelInput.SetValue(detModel)
		c.baseURLInput.SetValue(detBaseURL)
		c.modelCustomized = false
		c.applyDecisionDefault()
		c.infoMsg = "Smart-paste detected " + c.selectedSpec().label
		c.errMsg = ""
		c.syncFieldFocus()
		return
	}
	if strings.TrimSpace(c.modelInput.Value()) == "" {
		c.modelInput.SetValue(detModel)
	}
	if target == connectProviderOpenAI && strings.TrimSpace(c.baseURLInput.Value()) == "" {
		c.baseURLInput.SetValue(detBaseURL)
	}
}

func (c *ConnectOverlayState) sanitizeErrorText(raw string) string {
	clean := SanitizeInline(raw)
	for _, key := range []string{
		strings.TrimSpace(c.apiKeyInput.Value()),
		strings.TrimSpace(c.decisionKeyInput.Value()),
	} {
		if len(key) >= 4 {
			clean = strings.ReplaceAll(clean, key, "<REDACTED>")
		}
	}
	return clean
}

func (c *ConnectOverlayState) buildConnectRequest() (engine.ConnectRequest, error) {
	spec := c.selectedSpec()
	if c.isProviderDisabled(spec) {
		return engine.ConnectRequest{}, errors.New("cloud providers are disabled in --airgapped mode (use Local Ollama)")
	}
	model := strings.TrimSpace(c.modelInput.Value())
	if model == "" && spec.kind == connectProviderOllama && len(c.ollamaModels) > 0 {
		model = c.ollamaModels[clampIndex(c.ollamaCursor, len(c.ollamaModels))]
	}
	if model == "" {
		if spec.kind == connectProviderOllama {
			return engine.ConnectRequest{}, errors.New("enter or select an Ollama chat model slug")
		}
		return engine.ConnectRequest{}, errors.New("model slug must not be empty")
	}

	req := engine.ConnectRequest{
		Provider:  spec.engineProvider,
		Model:     model,
		APIKeyEnv: spec.apiKeyEnv,
	}

	switch spec.kind {
	case connectProviderGemini, connectProviderAnthropic, connectProviderDecision:
		key := strings.TrimSpace(c.apiKeyInput.Value())
		if key == "" {
			return engine.ConnectRequest{}, fmt.Errorf("enter or paste %s", spec.apiKeyEnv)
		}
		req.APIKey = key
	case connectProviderOpenAI:
		baseURL := strings.TrimSpace(c.baseURLInput.Value())
		if baseURL == "" {
			baseURL = config.DefaultOpenAIBaseURL
		}
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" {
			return engine.ConnectRequest{}, errors.New("enter a valid http/https Base URL")
		}
		if config.IsCloudMetadataHost(u.Hostname()) {
			return engine.ConnectRequest{}, errors.New("cloud metadata host is blocked")
		}
		if c.airgapped && !config.IsAllowedAirgappedHost(u.Hostname()) {
			return engine.ConnectRequest{}, errors.New("non-local endpoint is blocked in --airgapped mode")
		}
		key := strings.TrimSpace(c.apiKeyInput.Value())
		if key == "" && !config.IsAllowedAirgappedHost(u.Hostname()) {
			return engine.ConnectRequest{}, fmt.Errorf("enter or paste %s", spec.apiKeyEnv)
		}
		req.BaseURL = baseURL
		req.APIKey = key
		if key == "" {
			req.APIKeyEnv = ""
		}
	case connectProviderOllama:
		baseURL := strings.TrimSpace(c.baseURLInput.Value())
		if baseURL == "" {
			baseURL = config.DefaultOllamaBaseURL
		}
		u, err := url.Parse(baseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Hostname() == "" {
			return engine.ConnectRequest{}, errors.New("enter a valid Ollama Base URL")
		}
		if config.IsCloudMetadataHost(u.Hostname()) {
			return engine.ConnectRequest{}, errors.New("cloud metadata host is blocked")
		}
		req.BaseURL = baseURL
		req.APIKeyEnv = ""
	case connectProviderVertex:
		proj := strings.TrimSpace(c.projectInput.Value())
		if !config.IsValidGCPProjectID(proj) {
			return engine.ConnectRequest{}, errors.New("enter a valid GCP project ID (6-30 lowercase letters, digits, hyphens)")
		}
		loc := strings.TrimSpace(c.locationInput.Value())
		if loc == "" {
			loc = config.DefaultAutoVertexLocation
		}
		req.Project = proj
		req.Location = loc
	}
	if spec.kind != connectProviderDecision && !c.airgapped && c.decisionEnabled {
		decModel := strings.TrimSpace(c.decisionModelInput.Value())
		if decModel == "" {
			decModel = config.DefaultAutoDecisionModel
		}
		req.EnableDecisionRouter = true
		req.DecisionModel = decModel
		req.DecisionAPIKeyEnv = "GEMINI_API_KEY"
		if spec.kind != connectProviderGemini {
			req.DecisionAPIKey = strings.TrimSpace(c.decisionKeyInput.Value())
		}
	}
	return req, nil
}

func (c *ConnectOverlayState) renderReadOnly(theme Theme, width, height, scrollOffset int) RenderResult {
	if width <= 0 || height <= 0 {
		return RenderResult{}
	}
	pal := theme.Palette()
	headStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true)
	selStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TableCursorFg)).Background(lipgloss.Color(theme.BorderFocus)).Bold(true)
	mutedStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))
	errStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusError)).Bold(true)
	infoStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.StatusAdd)).Bold(true)
	labelStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Bold(true)

	innerW := width
	if width >= 12 && height >= 5 {
		innerW = width - 2
	}

	stepNum := int(c.step) + 1
	subtitle := fmt.Sprintf("Step %d/3 · %s · Pure-Go 0600 credentials.yaml", stepNum, c.selectedSpec().label)
	if c.airgapped {
		subtitle += " · AIRGAPPED"
	}

	var body []string
	var footer string

	switch c.step {
	case connectStepProvider:
		body = append(body, headStyle.Render("1. Select Kopilot Provider (or paste an API key now):"), "")
		for i, sp := range connectProviders {
			prefix := "  "
			if i == c.providerCursor {
				prefix = "▸ "
			}
			line := fmt.Sprintf("%s%-27s  %s", prefix, sp.label, sp.hint)
			if c.isProviderDisabled(sp) {
				line = fmt.Sprintf("%s%-27s  [disabled: --airgapped]", prefix, sp.label)
			}
			switch {
			case c.isProviderDisabled(sp):
				body = append(body, mutedStyle.Render(clipToWidth(line, innerW)))
			case i == c.providerCursor:
				body = append(body, selStyle.Render(fitPlainCell(line, innerW)))
			default:
				body = append(body, clipToWidth(line, innerW))
			}
		}
		body = append(body, "", mutedStyle.Render("Smart-paste: AIza... -> Gemini | sk-ant-... -> Claude | sk-... -> OpenAI"))
		footer = "j/k or ↑/↓ select | Paste key auto-detects | Enter next | Esc cancel"

	case connectStepConfigure:
		spec := c.selectedSpec()
		body = append(body, headStyle.Render("2. Configure "+spec.label), "")
		ids := c.fieldIDs()
		for idx, id := range ids {
			active := idx == c.fieldCursor
			marker := "  "
			if active {
				marker = "▸ "
			}
			var lbl, valView string
			switch id {
			case "apikey":
				lbl = fmt.Sprintf("API Key (%s):", spec.apiKeyEnv)
				valView = c.apiKeyView
			case "model":
				lbl = "Model Slug:"
				valView = c.modelView
			case "baseurl":
				lbl = "Base URL:"
				valView = c.baseURLView
			case "project":
				lbl = "GCP Project ID:"
				valView = c.projectView
			case "location":
				lbl = "Location:"
				valView = c.locationView
			case "decision_toggle":
				lbl = "Decision (S1):"
				if c.decisionEnabled {
					valView = "[x] Enabled  (Space/←/→ to toggle)"
				} else {
					valView = "[ ] Disabled (Space/←/→ to toggle)"
				}
			case "decision_model":
				lbl = "S1 Model Slug:"
				valView = c.decisionModelView
			case "decision_apikey":
				lbl = "S1 Key (GEMINI_API_KEY):"
				valView = c.decisionKeyView
			}
			if active {
				body = append(body, labelStyle.Render(marker+lbl)+" "+valView)
			} else {
				body = append(body, mutedStyle.Render(marker+lbl)+" "+valView)
			}
		}

		switch spec.kind {
		case connectProviderOllama:
			body = append(body, "")
			switch {
			case c.ollamaLoading:
				body = append(body, mutedStyle.Render("  Probing local Ollama /api/tags (300ms)..."))
			case len(c.ollamaModels) > 0:
				body = append(body, labelStyle.Render("  Discovered Ollama chat tags (↑/↓ to pick, or type above):"))
				for i, tag := range c.ollamaModels {
					if i == c.ollamaCursor {
						body = append(body, selStyle.Render(fitPlainCell("  ▸ "+tag, innerW)))
					} else {
						body = append(body, mutedStyle.Render("    "+tag))
					}
				}
			case c.ollamaErr != "":
				body = append(body, mutedStyle.Render("  Ollama tags unavailable ("+c.ollamaErr+"); type model slug above."))
			default:
				body = append(body, mutedStyle.Render("  No chat models found via /api/tags; type model slug above (e.g. gemma-4-26b-a4b-it)."))
			}
		case connectProviderVertex:
			body = append(body, "", mutedStyle.Render("  Uses Application Default Credentials (gcloud auth application-default login); no API key."))
		case connectProviderDecision:
			body = append(body, "", mutedStyle.Render("  Configures standalone System 1 decision router (gemini-decision-1) without replacing Kopilot (S2)."))
		}
		if !c.airgapped && spec.kind != connectProviderDecision {
			footer = "Tab next field | Shift+Tab back | Space toggle S1 | Enter review & probe | Esc cancel"
		} else {
			footer = "Tab next field | Shift+Tab back | Enter review & probe | Esc cancel"
		}

	case connectStepProbe:
		spec := c.selectedSpec()
		body = append(body, headStyle.Render("3. Test & Connect (3s SSRF-guarded probe)"), "")
		body = append(body, labelStyle.Render("  Provider: ")+spec.engineProvider+" ("+spec.label+")")
		body = append(body, labelStyle.Render("  Model:    ")+strings.TrimSpace(c.modelInput.Value()))
		if base := strings.TrimSpace(c.baseURLInput.Value()); base != "" {
			body = append(body, labelStyle.Render("  Base URL: ")+SanitizeInline(base))
		}
		if spec.kind == connectProviderVertex {
			body = append(body, labelStyle.Render("  Project:  ")+SanitizeInline(strings.TrimSpace(c.projectInput.Value())))
			loc := strings.TrimSpace(c.locationInput.Value())
			if loc == "" {
				loc = config.DefaultAutoVertexLocation
			}
			body = append(body, labelStyle.Render("  Location: ")+SanitizeInline(loc))
		} else if spec.kind != connectProviderOllama {
			keyLen := len(strings.TrimSpace(c.apiKeyInput.Value()))
			body = append(body, labelStyle.Render("  API Key:  ")+fmt.Sprintf("•••••••• (%d chars, masked)", keyLen))
		}
		if spec.kind != connectProviderDecision {
			if !c.airgapped && c.decisionEnabled {
				decModel := strings.TrimSpace(c.decisionModelInput.Value())
				if decModel == "" {
					decModel = config.DefaultAutoDecisionModel
				}
				body = append(body, labelStyle.Render("  Decision (S1): ")+SanitizeInline(decModel)+" (enabled)")
				if spec.kind != connectProviderGemini {
					if decKeyLen := len(strings.TrimSpace(c.decisionKeyInput.Value())); decKeyLen > 0 {
						body = append(body, labelStyle.Render("  S1 API Key:    ")+fmt.Sprintf("•••••••• (%d chars, masked)", decKeyLen))
					} else {
						body = append(body, labelStyle.Render("  S1 API Key:    ")+"existing GEMINI_API_KEY (env/credentials)")
					}
				}
			} else {
				body = append(body, labelStyle.Render("  Decision (S1): ")+"off")
			}
		}
		body = append(body, "")
		switch {
		case c.probing:
			body = append(body, infoStyle.Render("  ▸ Probing endpoint & activating runtime (3s timeout)..."))
		case c.errMsg != "":
			body = append(body, infoStyle.Render("  Ready to retry — draft fields preserved."))
		case spec.kind == connectProviderDecision:
			body = append(body, infoStyle.Render("  Press Enter to Test & Connect (writes 0600 credentials.yaml + activates Decision Router)."))
		default:
			body = append(body, infoStyle.Render("  Press Enter to Test & Connect (writes 0600 credentials.yaml + hot-swaps Kopilot)."))
		}
		footer = "Enter Test & Connect | b / Shift+Tab edit fields | Esc cancel"
	}

	if c.infoMsg != "" {
		body = append(body, "", infoStyle.Render(SanitizeInline(c.infoMsg)))
	}
	if c.errMsg != "" {
		body = append(body, "")
		for _, wl := range wrapPlainLinesWithMeta("Error: "+c.errMsg, max(innerW-2, 16)) {
			body = append(body, errStyle.Render(wl.Styled))
		}
	}

	return renderOverlayBox(
		"Connect Kopilot Model (:connect)",
		subtitle,
		body,
		footer,
		scrollOffset,
		theme,
		width,
		height,
	)
}

func (m *Model) openConnectOverlay() (tea.Model, tea.Cmd) {
	if m.aiStreaming {
		m.statusMsg = "AI stream active — press Ctrl-C to cancel first"
		return m, nil
	}
	airgap := m.airgapped || strings.Contains(strings.ToLower(m.activeKopilotLabel()), "airgap-blocked")
	routerActive := m.s1Label != "" && m.s1Label != "off"
	m.overlays.connect.Open(m.theme, airgap, routerActive)
	m.openOverlay(OverlayConnect)

	if conn, ok := m.disp.(KopilotConnector); ok && conn != nil {
		return m, m.startOllamaProbe(conn)
	}
	return m, nil
}

func (m *Model) handleConnectOverlayPaste(raw string) (tea.Model, tea.Cmd) {
	c := &m.overlays.connect
	if c.probing {
		return m, nil
	}
	c.errMsg = ""

	switch c.step {
	case connectStepProvider:
		safe := strings.TrimSpace(TruncateUTF8Bytes(SanitizeInline(raw), MaxInputPasteBytes, ""))
		if safe == "" {
			return m, nil
		}
		detProv, _, detModel, detBaseURL, ok := config.DetectAPIKeyProvider(safe)
		if !ok {
			c.errMsg = "Paste an API key (AIza..., sk-ant-..., sk-...) or press Enter to pick a provider"
			return m, nil
		}
		if c.airgapped {
			c.errMsg = "Cloud API keys are blocked in --airgapped mode (use Local Ollama)"
			return m, nil
		}
		switch detProv {
		case engine.ProviderAnthropic:
			c.providerCursor = int(connectProviderAnthropic)
		case engine.ProviderGemini:
			c.providerCursor = int(connectProviderGemini)
		case engine.ProviderOpenAICompat:
			c.providerCursor = int(connectProviderOpenAI)
		}
		c.step = connectStepConfigure
		c.fieldCursor = 0
		c.apiKeyInput.SetValue("")
		c.modelInput.SetValue(detModel)
		c.baseURLInput.SetValue(detBaseURL)
		c.modelCustomized = false
		c.applyDecisionDefault()
		c.syncFieldFocus()
		m.insertSingleLinePaste(&c.apiKeyInput, safe)
		c.infoMsg = "Smart-paste detected " + c.selectedSpec().label
		return m, nil

	case connectStepConfigure:
		in, id := c.activeFieldInput()
		if in == nil {
			return m, nil
		}
		before := in.Value()
		m.insertSingleLinePaste(in, raw)
		if id == "model" && in.Value() != before {
			c.modelCustomized = true
		}
		if id == "apikey" {
			c.applySmartDetectFromKey(true)
		}
		return m, nil
	default:
		return m, nil
	}
}

func (m *Model) handleConnectOverlayAction(action KeyAction, msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	c := &m.overlays.connect
	if c.probing {
		return m, nil
	}

	switch c.step {
	case connectStepProvider:
		switch {
		case action == ActionSubmit:
			spec := c.selectedSpec()
			if c.isProviderDisabled(spec) {
				c.errMsg = "Cloud providers are disabled in --airgapped mode (use Local Ollama)"
				return m, nil
			}
			c.errMsg = ""
			c.infoMsg = ""
			c.step = connectStepConfigure
			c.fieldCursor = 0
			c.applyProviderDefaults(false)
			c.syncFieldFocus()
			return m, nil
		case msg.String() == "j" || msg.String() == "down":
			c.providerCursor = clampIndex(c.providerCursor+1, len(connectProviders))
			c.errMsg = ""
			return m, nil
		case msg.String() == "k" || msg.String() == "up":
			c.providerCursor = clampIndex(c.providerCursor-1, len(connectProviders))
			c.errMsg = ""
			return m, nil
		}
		return m, nil

	case connectStepConfigure:
		ids := c.fieldIDs()
		switch {
		case action == ActionSubmit:
			if _, err := c.buildConnectRequest(); err != nil {
				c.errMsg = SanitizeInline(err.Error())
				return m, nil
			}
			c.errMsg = ""
			c.infoMsg = ""
			c.step = connectStepProbe
			c.syncFieldFocus()
			return m, nil

		case msg.String() == "tab":
			if c.fieldCursor+1 < len(ids) {
				c.fieldCursor++
			} else {
				c.fieldCursor = 0
			}
			c.syncFieldFocus()
			return m, nil

		case msg.String() == "shift+tab":
			if c.fieldCursor > 0 {
				c.fieldCursor--
				c.syncFieldFocus()
				return m, nil
			}
			c.errMsg = ""
			c.infoMsg = ""
			c.step = connectStepProvider
			c.syncFieldFocus()
			return m, nil

		case msg.String() == "ctrl+r" && c.selectedProvider() == connectProviderOllama:
			if conn, ok := m.disp.(KopilotConnector); ok && conn != nil {
				return m, m.startOllamaProbe(conn)
			}
			return m, nil

		case (msg.String() == "down" || msg.String() == "up") && c.selectedProvider() == connectProviderOllama && len(c.ollamaModels) > 0 && ids[clampIndex(c.fieldCursor, len(ids))] == "model":
			delta := 1
			if msg.String() == "up" {
				delta = -1
			}
			c.ollamaCursor = clampIndex(c.ollamaCursor+delta, len(c.ollamaModels))
			c.modelInput.SetValue(c.ollamaModels[c.ollamaCursor])
			c.modelCustomized = true
			c.errMsg = ""
			return m, nil

		case msg.String() == "down":
			if c.fieldCursor+1 < len(ids) {
				c.fieldCursor++
				c.syncFieldFocus()
			}
			return m, nil

		case msg.String() == "up":
			if c.fieldCursor > 0 {
				c.fieldCursor--
				c.syncFieldFocus()
			}
			return m, nil

		case ids[clampIndex(c.fieldCursor, len(ids))] == "decision_toggle" &&
			(msg.Code == tea.KeySpace || msg.String() == " " || msg.String() == "space" ||
				msg.String() == "left" || msg.String() == "right" ||
				msg.Code == tea.KeyLeft || msg.Code == tea.KeyRight):
			if !c.airgapped {
				c.decisionEnabled = !c.decisionEnabled
				if c.decisionEnabled && strings.TrimSpace(c.decisionModelInput.Value()) == "" {
					c.decisionModelInput.SetValue(config.DefaultAutoDecisionModel)
				}
				c.fieldCursor = clampIndex(c.fieldCursor, len(c.fieldIDs()))
				c.errMsg = ""
			}
			return m, nil
		}

		in, id := c.activeFieldInput()
		if in == nil {
			return m, nil
		}
		before := in.Value()
		updated, cmd := in.Update(msg)
		*in = updated
		if in.Value() != before {
			c.errMsg = ""
			if id == "model" {
				c.modelCustomized = true
			}
			if id == "apikey" {
				c.applySmartDetectFromKey(true)
			}
		}
		return m, cmd

	case connectStepProbe:
		switch {
		case action == ActionSubmit:
			req, err := c.buildConnectRequest()
			if err != nil {
				c.errMsg = SanitizeInline(err.Error())
				return m, nil
			}
			conn, ok := m.disp.(KopilotConnector)
			if !ok || conn == nil {
				c.errMsg = "Kopilot connector unavailable in this session"
				return m, nil
			}
			return m, m.startConnectProbe(conn, req)

		case msg.String() == "b" || msg.String() == "shift+tab" || msg.String() == "left":
			c.errMsg = ""
			c.infoMsg = ""
			c.step = connectStepConfigure
			c.fieldCursor = 0
			c.syncFieldFocus()
			return m, nil
		}
		return m, nil
	}

	return m, nil
}
