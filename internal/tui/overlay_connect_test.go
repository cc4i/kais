package tui_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

type stubConnectorDispatcher struct {
	*fakeDispatcher
	connMu       sync.Mutex
	ollamaModels []string
	ollamaErr    error
	ollamaCalls  int
	connectCalls []engine.ConnectRequest
	connectFunc  func(ctx context.Context, req engine.ConnectRequest) (engine.ConnectResult, error)
}

func newStubConnectorDispatcher(clusterCtx, ns string) *stubConnectorDispatcher {
	return &stubConnectorDispatcher{
		fakeDispatcher: newFakeDispatcher(clusterCtx, ns),
	}
}

func (s *stubConnectorDispatcher) ProbeOllamaModels(ctx context.Context) ([]string, error) {
	s.connMu.Lock()
	s.ollamaCalls++
	models := append([]string(nil), s.ollamaModels...)
	err := s.ollamaErr
	s.connMu.Unlock()
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return models, err
}

func (s *stubConnectorDispatcher) ConnectKopilot(ctx context.Context, req engine.ConnectRequest) (engine.ConnectResult, error) {
	s.connMu.Lock()
	s.connectCalls = append(s.connectCalls, req)
	fn := s.connectFunc
	s.connMu.Unlock()
	if fn != nil {
		return fn(ctx, req)
	}
	prof := engine.ModelProfile{
		Name:      "connect-" + req.Provider,
		Provider:  req.Provider,
		Model:     req.Model,
		BaseURL:   req.BaseURL,
		APIKeyEnv: req.APIKeyEnv,
		Project:   req.Project,
		Location:  req.Location,
	}
	var routerProf *engine.ModelProfile
	s.mu.Lock()
	if req.Provider == engine.ProviderGeminiDecision {
		routerProf = &engine.ModelProfile{
			Name:      "connect-decision",
			Provider:  engine.ProviderGeminiDecision,
			Model:     req.Model,
			APIKeyEnv: req.APIKeyEnv,
		}
		s.ws.ActiveRouterModel = routerProf.Model
		prof = *routerProf
	} else {
		s.ws.ActiveKopilotProfile = prof.Name
		s.ws.ActiveKopilotModel = prof.Model
		if req.EnableDecisionRouter {
			decModel := req.DecisionModel
			if decModel == "" {
				decModel = config.DefaultAutoDecisionModel
			}
			routerProf = &engine.ModelProfile{
				Name:      "connect-decision",
				Provider:  engine.ProviderGeminiDecision,
				Model:     decModel,
				APIKeyEnv: req.DecisionAPIKeyEnv,
			}
			s.ws.ActiveRouterModel = routerProf.Model
		}
	}
	s.mu.Unlock()
	return engine.ConnectResult{
		Profile:          prof,
		RouterProfile:    routerProf,
		SavedCredentials: req.APIKey != "" || req.DecisionAPIKey != "",
		SavedConfig:      true,
		Workspace:        s.Workspace(),
	}, nil
}

func (s *stubConnectorDispatcher) snapshotConnectCalls() []engine.ConnectRequest {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	return append([]engine.ConnectRequest(nil), s.connectCalls...)
}

func typeTextOverlay(t *testing.T, m *tui.Model, text string) {
	t.Helper()
	for _, r := range text {
		sendAndDrain(t, m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

func TestOverlayConnect3StepCloudFlowSmartPasteAndHotActivation(t *testing.T) {
	t.Parallel()

	disp := newStubConnectorDispatcher("prod-gke", "payments")
	m := tui.NewModel(tui.Options{
		Dispatcher:    disp,
		InitialView:   ":po",
		S2Label:       "unconfigured",
		StartupNotice: "System 2 disabled: missing API key",
	})
	initAndResize(t, m, 120, 34)

	// Pressing 'i' when unconfigured opens OverlayConnect (Step 1).
	sendAndDrain(t, m, keyMsg("i"))
	if m.Overlay() != tui.OverlayConnect {
		t.Fatalf("expected OverlayConnect on 'i', got %v", m.Overlay())
	}

	// Smart-paste an Anthropic key in Step 1 -> selects Claude, masks input, advances to Step 2.
	const secretKey = "sk-ant-api03-example-super-secret-value"
	sendAndDrain(t, m, tea.PasteMsg{Content: secretKey})
	viewStep2 := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(viewStep2, secretKey) {
		t.Fatalf("OverlayConnect Step 2 leaked raw API key in view:\n%s", viewStep2)
	}
	if !strings.Contains(viewStep2, "Claude") || !strings.Contains(viewStep2, "claude-sonnet-5") {
		t.Fatalf("OverlayConnect smart-paste did not select Claude + default model:\n%s", viewStep2)
	}

	// Confirm Step 2 -> Step 3 ("Test & Connect").
	sendAndDrain(t, m, keyMsg("enter"))
	viewStep3 := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(viewStep3, secretKey) {
		t.Fatalf("OverlayConnect Step 3 leaked raw API key in view:\n%s", viewStep3)
	}
	if !strings.Contains(viewStep3, "Test & Connect") {
		t.Fatalf("expected Step 3 Test & Connect screen, got:\n%s", viewStep3)
	}

	// Confirm Step 3 -> runs ConnectKopilot, closes overlay, clears startupNotice, focuses FocusChat.
	sendAndDrain(t, m, keyMsg("enter"))
	if m.Overlay() != tui.OverlayNone {
		t.Fatalf("expected OverlayConnect closed after successful connect, got %v (status=%q)", m.Overlay(), m.StatusMessage())
	}
	if !m.DrawerOpen() || m.Focus() != tui.FocusChat {
		t.Fatalf("expected drawer open & FocusChat after connect: drawer=%v focus=%v", m.DrawerOpen(), m.Focus())
	}
	calls := disp.snapshotConnectCalls()
	if len(calls) != 1 {
		t.Fatalf("ConnectKopilot call count = %d, want 1", len(calls))
	}
	if calls[0].Provider != engine.ProviderAnthropic || calls[0].Model != "claude-sonnet-5" || calls[0].APIKey != secretKey {
		t.Fatalf("unexpected ConnectRequest: %+v", calls[0])
	}
	plainAfter := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(plainAfter, "missing API key") || strings.Contains(plainAfter, "Tier-0 Only") {
		t.Fatalf("expected stale startup notice & Tier-0 Only badge cleared after connect:\n%s", plainAfter)
	}
	if !strings.Contains(plainAfter, "claude-sonnet-5") {
		t.Fatalf("expected active model badge claude-sonnet-5 after connect:\n%s", plainAfter)
	}
}

func TestOverlayConnectOllamaTagDiscoveryAndModelEdit(t *testing.T) {
	t.Parallel()

	disp := newStubConnectorDispatcher("dev-gke", "default")
	disp.ollamaModels = []string{"gemma-4-26b-a4b-it", "llama3.3:8b"}

	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "unconfigured",
	})
	initAndResize(t, m, 120, 34)

	typeCommand(t, m, "connect")
	if m.Overlay() != tui.OverlayConnect {
		t.Fatalf("expected OverlayConnect from :connect, got %v", m.Overlay())
	}

	// Move down 3 rows in provider list: Gemini (0) -> Claude (1) -> OpenAI (2) -> Local Ollama (3).
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("enter"))

	// Cycle down to second Ollama tag or edit model slug.
	sendAndDrain(t, m, keyMsg("down"))
	sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
	sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect

	calls := disp.snapshotConnectCalls()
	if len(calls) != 1 {
		t.Fatalf("ConnectKopilot call count = %d, want 1", len(calls))
	}
	if calls[0].Provider != engine.ProviderOpenAICompat || calls[0].APIKey != "" || calls[0].Model != "llama3.3:8b" {
		t.Fatalf("unexpected Ollama ConnectRequest: %+v", calls[0])
	}
}

func TestOverlayConnectVertexAIValidationAndSubmit(t *testing.T) {
	t.Parallel()

	disp := newStubConnectorDispatcher("dev-gke", "default")
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "unconfigured",
	})
	initAndResize(t, m, 120, 34)

	typeCommand(t, m, "setup")
	if m.Overlay() != tui.OverlayConnect {
		t.Fatalf("expected OverlayConnect from :setup, got %v", m.Overlay())
	}

	// Select Vertex AI (index 4).
	for range 4 {
		sendAndDrain(t, m, keyMsg("down"))
	}
	sendAndDrain(t, m, keyMsg("enter"))

	// Invalid project ID stays on Step 2 with validation feedback.
	typeTextOverlay(t, m, "BAD")
	sendAndDrain(t, m, keyMsg("enter"))
	if len(disp.snapshotConnectCalls()) != 0 || m.Overlay() != tui.OverlayConnect {
		t.Fatalf("invalid GCP project must not submit")
	}

	// Clear invalid project, enter valid project ID.
	for range 3 {
		sendAndDrain(t, m, keyMsg("backspace"))
	}
	typeTextOverlay(t, m, "my-gcp-prod-1")
	sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
	sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect

	calls := disp.snapshotConnectCalls()
	if len(calls) != 1 {
		t.Fatalf("ConnectKopilot call count = %d, want 1", len(calls))
	}
	if calls[0].Provider != engine.ProviderVertex || calls[0].Project != "my-gcp-prod-1" || calls[0].Location != "global" || calls[0].Model != "gemini-3.8-flash" {
		t.Fatalf("unexpected Vertex ConnectRequest: %+v", calls[0])
	}
}

func TestOverlayConnectAirgapBlocksCloudAndMetadataURL(t *testing.T) {
	t.Parallel()

	disp := newStubConnectorDispatcher("airgap-gke", "default")
	disp.ollamaModels = []string{"gemma-4-26b-a4b-it"}
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "airgap-blocked",
		Airgapped:   true,
	})
	initAndResize(t, m, 120, 34)

	typeCommand(t, m, "connect")
	if m.Overlay() != tui.OverlayConnect {
		t.Fatalf("expected OverlayConnect, got %v", m.Overlay())
	}

	// Smart-pasting a cloud API key in --airgapped mode fails closed.
	sendAndDrain(t, m, tea.PasteMsg{Content: "AIzaSyAirgapBlockedTestKey123"})
	view := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(strings.ToLower(view), "airgap") {
		t.Fatalf("expected airgap rejection message when pasting cloud key:\n%s", view)
	}

	// Local Ollama remains usable in --airgapped mode.
	sendAndDrain(t, m, keyMsg("enter")) // Step 1 (Local Ollama selected by default) -> Step 2
	sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
	sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect

	calls := disp.snapshotConnectCalls()
	if len(calls) != 1 || calls[0].APIKey != "" {
		t.Fatalf("expected Local Ollama connect under airgap, got %+v", calls)
	}
}

func TestOverlayConnectPasteTruncationAndControlCharSanitization(t *testing.T) {
	t.Parallel()

	disp := newStubConnectorDispatcher("dev-gke", "default")
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "unconfigured",
	})
	initAndResize(t, m, 120, 34)

	sendAndDrain(t, m, keyMsg("i"))
	sendAndDrain(t, m, keyMsg("enter")) // Gemini Step 2

	longPaste := "AIza\n\r\x1b[31m" + strings.Repeat("A", tui.MaxInputPasteBytes+500)
	sendAndDrain(t, m, tea.PasteMsg{Content: longPaste})
	sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
	sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect

	calls := disp.snapshotConnectCalls()
	if len(calls) != 1 {
		t.Fatalf("ConnectKopilot call count = %d, want 1", len(calls))
	}
	if len(calls[0].APIKey) > tui.MaxInputPasteBytes {
		t.Fatalf("pasted APIKey len = %d > MaxInputPasteBytes (%d)", len(calls[0].APIKey), tui.MaxInputPasteBytes)
	}
	if strings.ContainsAny(calls[0].APIKey, "\n\r\x1b") {
		t.Fatalf("pasted APIKey retained control/escape chars: %q", calls[0].APIKey[:min(len(calls[0].APIKey), 32)])
	}
}

func TestOverlayConnectProbeFailurePreservesDraftAndSanitizesError(t *testing.T) {
	t.Parallel()

	const rawSecret = "sk-proj-secret-fail-12345"
	disp := newStubConnectorDispatcher("dev-gke", "default")
	attempts := 0
	disp.connectFunc = func(_ context.Context, req engine.ConnectRequest) (engine.ConnectResult, error) {
		attempts++
		if attempts == 1 {
			return engine.ConnectResult{}, errors.New("401 unauthorized for \x1b[31m" + rawSecret + "\x1b[0m")
		}
		return engine.ConnectResult{
			Profile: engine.ModelProfile{Name: "connect-openai", Provider: req.Provider, Model: req.Model},
			Workspace: engine.WorkspaceState{
				ClusterContext:     "dev-gke",
				Namespace:          "default",
				PolicyMode:         engine.PolicyObserve,
				ActiveKopilotModel: req.Model,
			},
		}, nil
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "unconfigured",
	})
	initAndResize(t, m, 120, 34)

	sendAndDrain(t, m, keyMsg("i"))
	sendAndDrain(t, m, tea.PasteMsg{Content: rawSecret})
	sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
	sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Probe (fails)

	if m.Overlay() != tui.OverlayConnect {
		t.Fatalf("OverlayConnect must stay open on probe error, got %v", m.Overlay())
	}
	errView := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(errView, rawSecret) {
		t.Fatalf("probe error view leaked raw secret:\n%s", errView)
	}
	if !strings.Contains(errView, "401 unauthorized") {
		t.Fatalf("expected sanitized probe error in view:\n%s", errView)
	}

	// Retry directly with preserved draft succeeds without re-typing key.
	sendAndDrain(t, m, keyMsg("enter"))
	if m.Overlay() != tui.OverlayNone {
		t.Fatalf("expected OverlayConnect closed on retry success, got %v", m.Overlay())
	}
	calls := disp.snapshotConnectCalls()
	if len(calls) != 2 || calls[1].APIKey != rawSecret {
		t.Fatalf("retry lost preserved draft APIKey: %+v", calls)
	}
}

func TestOverlayConnectEscCancelsInFlightProbeAndRestoresPriorFocus(t *testing.T) {
	t.Parallel()

	started := make(chan struct{})
	canceled := make(chan struct{})
	disp := newStubConnectorDispatcher("dev-gke", "default")
	disp.connectFunc = func(ctx context.Context, _ engine.ConnectRequest) (engine.ConnectResult, error) {
		close(started)
		<-ctx.Done()
		close(canceled)
		return engine.ConnectResult{}, ctx.Err()
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "unconfigured",
	})
	initAndResize(t, m, 120, 34)

	sendAndDrain(t, m, keyMsg("i"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "AIzaSyInFlightCancelTest123"})
	sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3

	_, cmd := m.Update(keyMsg("enter")) // starts in-flight probe cmd
	if cmd == nil {
		t.Fatal("expected non-nil connect probe cmd")
	}
	doneMsgCh := make(chan tea.Msg, 1)
	go func() {
		doneMsgCh <- cmd()
	}()
	<-started

	// Press Esc while probe is in-flight -> cancels connectCancel & restores FocusCanvas.
	sendAndDrain(t, m, keyMsg("esc"))
	<-canceled
	if m.Overlay() != tui.OverlayNone || m.Focus() != tui.FocusCanvas {
		t.Fatalf("Esc during in-flight probe: overlay=%v focus=%v", m.Overlay(), m.Focus())
	}

	// Deliver stale canceled result -> ignored cleanly without reopening or overwriting focus.
	sendAndDrain(t, m, <-doneMsgCh)
	if m.Overlay() != tui.OverlayNone || m.Focus() != tui.FocusCanvas {
		t.Fatalf("stale canceled connect msg mutated state: overlay=%v focus=%v", m.Overlay(), m.Focus())
	}
}

func TestOverlayConnectViewPurityUnderRace(t *testing.T) {
	t.Parallel()

	disp := newStubConnectorDispatcher("dev-gke", "default")
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S2Label:     "unconfigured",
	})
	initAndResize(t, m, 120, 34)
	sendAndDrain(t, m, keyMsg("i"))
	sendAndDrain(t, m, tea.PasteMsg{Content: "AIzaSyRacePurityTest123"})

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 30 {
			_ = m.View()
		}
	}()
	for range 30 {
		_ = m.View()
	}
	<-done
}

func TestOverlayConnectGeminiDefaultS1OnFirstConnectAndToggleOff(t *testing.T) {
	t.Parallel()

	// Verify Open() signature accepts routerActive bool cleanly.
	var direct tui.ConnectOverlayState
	direct.Open(tui.DefaultTheme(), false, false)
	direct.Close()

	t.Run("first_connect_defaults_s1_on", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("prod-gke", "default")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 34)

		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, keyMsg("enter")) // Gemini Step 2

		step2 := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step2, "[x] Enabled") || !strings.Contains(step2, config.DefaultAutoDecisionModel) {
			t.Fatalf("expected Gemini first-connect Step 2 to default S1 ON (%s):\n%s", config.DefaultAutoDecisionModel, step2)
		}

		typeTextOverlay(t, m, "AIzaSyGeminiFirstConnect123")
		sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3

		step3 := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step3, "Decision (S1): "+config.DefaultAutoDecisionModel+" (enabled)") {
			t.Fatalf("expected Step 3 to show enabled Decision (S1):\n%s", step3)
		}

		sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect
		calls := disp.snapshotConnectCalls()
		if len(calls) != 1 {
			t.Fatalf("ConnectKopilot call count = %d, want 1", len(calls))
		}
		if !calls[0].EnableDecisionRouter || calls[0].DecisionModel != config.DefaultAutoDecisionModel || calls[0].DecisionAPIKeyEnv != "GEMINI_API_KEY" {
			t.Fatalf("expected EnableDecisionRouter=true with %s, got %+v", config.DefaultAutoDecisionModel, calls[0])
		}
		if !strings.Contains(m.StatusMessage(), "+ S1 "+config.DefaultAutoDecisionModel) {
			t.Fatalf("expected statusMsg to include + S1 %s, got %q", config.DefaultAutoDecisionModel, m.StatusMessage())
		}
		plainAfter := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(plainAfter, config.DefaultAutoDecisionModel) {
			t.Fatalf("expected header/view to display active S1 %s:\n%s", config.DefaultAutoDecisionModel, plainAfter)
		}
	})

	t.Run("active_router_defaults_gemini_s1_off", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("prod-gke", "default")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     config.DefaultAutoDecisionModel,
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 34)

		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, keyMsg("enter")) // Gemini Step 2

		step2 := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step2, "[ ] Disabled") {
			t.Fatalf("expected Gemini Step 2 to default S1 OFF when routerActive=true:\n%s", step2)
		}
	})

	t.Run("toggle_s1_off_on_gemini", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("prod-gke", "default")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 34)

		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, keyMsg("enter")) // Gemini Step 2
		typeTextOverlay(t, m, "AIzaSyGeminiNoDecision123")

		// Tab from apikey -> model -> decision_toggle, then Space to disable.
		sendAndDrain(t, m, keyMsg("tab"))
		sendAndDrain(t, m, keyMsg("tab"))
		sendAndDrain(t, m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})

		step2 := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step2, "[ ] Disabled") || strings.Contains(step2, "S1 Model Slug:") {
			t.Fatalf("expected S1 toggled OFF and decision_model hidden:\n%s", step2)
		}

		sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
		step3 := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step3, "Decision (S1): off") {
			t.Fatalf("expected Step 3 to show Decision (S1): off:\n%s", step3)
		}

		sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect
		calls := disp.snapshotConnectCalls()
		if len(calls) != 1 {
			t.Fatalf("ConnectKopilot call count = %d, want 1", len(calls))
		}
		if calls[0].EnableDecisionRouter || calls[0].DecisionModel != "" || calls[0].DecisionAPIKey != "" {
			t.Fatalf("expected S1 disabled in ConnectRequest, got %+v", calls[0])
		}
		if strings.Contains(m.StatusMessage(), "+ S1") {
			t.Fatalf("did not expect + S1 in statusMsg when S1 disabled, got %q", m.StatusMessage())
		}
	})
}

func TestOverlayConnectSmartPasteAIzaDefaultsS1On(t *testing.T) {
	t.Parallel()

	t.Run("step1_smart_paste", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("dev-gke", "default")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 34)

		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, tea.PasteMsg{Content: "AIzaSySmartPasteStep1Key123"})

		step2 := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step2, "[x] Enabled") || !strings.Contains(step2, config.DefaultAutoDecisionModel) {
			t.Fatalf("expected Step 1 AIza smart-paste to default S1 ON:\n%s", step2)
		}

		sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
		sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect

		calls := disp.snapshotConnectCalls()
		if len(calls) != 1 || !calls[0].EnableDecisionRouter || calls[0].DecisionModel != config.DefaultAutoDecisionModel {
			t.Fatalf("expected smart-paste AIza to enable S1 router, got %+v", calls)
		}
	})

	t.Run("step2_switch_from_claude_smart_paste", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("dev-gke", "default")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 34)

		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, keyMsg("j"))     // Claude
		sendAndDrain(t, m, keyMsg("enter")) // Claude Step 2
		sendAndDrain(t, m, tea.PasteMsg{Content: "AIzaSySmartPasteSwitch123"})

		step2 := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step2, "Gemini (Google AI)") || !strings.Contains(step2, "[x] Enabled") {
			t.Fatalf("expected Step 2 AIza smart-paste to switch to Gemini and default S1 ON:\n%s", step2)
		}
	})
}

func TestOverlayConnectNonGeminiToggleS1OnWithMaskedKey(t *testing.T) {
	t.Parallel()

	const anthropicKey = "sk-ant-api03-main-secret-123"
	const decisionSecret = "AIzaSyDecisionRouterSecret987"

	t.Run("claude_toggle_s1_on_with_masked_key_and_error_scrub", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("prod-gke", "payments")
		attempts := 0
		disp.connectFunc = func(_ context.Context, req engine.ConnectRequest) (engine.ConnectResult, error) {
			attempts++
			if attempts == 1 {
				return engine.ConnectResult{}, errors.New("403 forbidden for " + decisionSecret)
			}
			rProf := &engine.ModelProfile{
				Name:      "connect-decision",
				Provider:  engine.ProviderGeminiDecision,
				Model:     req.DecisionModel,
				APIKeyEnv: req.DecisionAPIKeyEnv,
			}
			return engine.ConnectResult{
				Profile:       engine.ModelProfile{Name: "connect-anthropic", Provider: req.Provider, Model: req.Model},
				RouterProfile: rProf,
				Workspace: engine.WorkspaceState{
					ClusterContext:     "prod-gke",
					Namespace:          "payments",
					PolicyMode:         engine.PolicyObserve,
					ActiveKopilotModel: req.Model,
					ActiveRouterModel:  req.DecisionModel,
				},
			}, nil
		}

		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 36)

		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, keyMsg("j"))     // Claude
		sendAndDrain(t, m, keyMsg("enter")) // Step 2

		step2Initial := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step2Initial, "[ ] Disabled") {
			t.Fatalf("expected non-Gemini provider to default S1 OFF:\n%s", step2Initial)
		}
		typeTextOverlay(t, m, anthropicKey)

		// Tab to decision_toggle, toggle ON via right arrow.
		sendAndDrain(t, m, keyMsg("tab")) // model
		sendAndDrain(t, m, keyMsg("tab")) // decision_toggle
		sendAndDrain(t, m, keyMsg("right"))

		step2Enabled := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step2Enabled, "[x] Enabled") || !strings.Contains(step2Enabled, config.DefaultAutoDecisionModel) || !strings.Contains(step2Enabled, "GEMINI_API_KEY") {
			t.Fatalf("expected enabling S1 on Claude to reveal decision_model and decision_apikey:\n%s", step2Enabled)
		}

		// Tab to decision_model, then decision_apikey, and type secret.
		sendAndDrain(t, m, keyMsg("tab"))
		sendAndDrain(t, m, keyMsg("tab"))
		typeTextOverlay(t, m, decisionSecret)

		step2WithKey := tui.SanitizeMultiline(m.View().Content)
		if strings.Contains(step2WithKey, decisionSecret) || strings.Contains(step2WithKey, anthropicKey) {
			t.Fatalf("Step 2 leaked raw secret:\n%s", step2WithKey)
		}

		// Concurrent View() check while decisionModelInput and decisionKeyInput are populated.
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range 20 {
				_ = m.View()
			}
		}()
		for range 20 {
			_ = m.View()
		}
		<-done

		sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
		step3 := tui.SanitizeMultiline(m.View().Content)
		if strings.Contains(step3, decisionSecret) || !strings.Contains(step3, "Decision (S1): "+config.DefaultAutoDecisionModel+" (enabled)") {
			t.Fatalf("unexpected Step 3 view:\n%s", step3)
		}

		sendAndDrain(t, m, keyMsg("enter")) // Probe fails -> decisionSecret must be scrubbed
		errView := tui.SanitizeMultiline(m.View().Content)
		if strings.Contains(errView, decisionSecret) {
			t.Fatalf("error view leaked decisionSecret:\n%s", errView)
		}
		if !strings.Contains(errView, "<REDACTED>") {
			t.Fatalf("expected <REDACTED> in sanitized error view:\n%s", errView)
		}

		sendAndDrain(t, m, keyMsg("enter")) // Retry succeeds
		if m.Overlay() != tui.OverlayNone {
			t.Fatalf("expected overlay closed on retry success, got %v", m.Overlay())
		}
		calls := disp.snapshotConnectCalls()
		if len(calls) != 2 {
			t.Fatalf("expected 2 ConnectKopilot calls, got %d", len(calls))
		}
		if !calls[1].EnableDecisionRouter || calls[1].DecisionModel != config.DefaultAutoDecisionModel || calls[1].DecisionAPIKey != decisionSecret || calls[1].DecisionAPIKeyEnv != "GEMINI_API_KEY" {
			t.Fatalf("unexpected non-Gemini S1 ConnectRequest: %+v", calls[1])
		}
	})

	t.Run("close_wipes_decision_apikey", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("prod-gke", "payments")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 34)

		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, keyMsg("j"))     // Claude
		sendAndDrain(t, m, keyMsg("enter")) // Step 2
		typeTextOverlay(t, m, anthropicKey)
		sendAndDrain(t, m, keyMsg("tab"))
		sendAndDrain(t, m, keyMsg("tab"))
		sendAndDrain(t, m, keyMsg("left"))
		sendAndDrain(t, m, keyMsg("tab"))
		sendAndDrain(t, m, keyMsg("tab"))
		typeTextOverlay(t, m, decisionSecret)

		// Cancel via Esc -> Close() wipes both keys.
		sendAndDrain(t, m, keyMsg("esc"))
		if m.Overlay() != tui.OverlayNone {
			t.Fatalf("expected OverlayNone after Esc, got %v", m.Overlay())
		}

		// Re-open, select Claude, enable S1 without entering decision_apikey -> must submit empty DecisionAPIKey.
		sendAndDrain(t, m, keyMsg("i"))
		sendAndDrain(t, m, keyMsg("j"))
		sendAndDrain(t, m, keyMsg("enter"))
		typeTextOverlay(t, m, anthropicKey)
		sendAndDrain(t, m, keyMsg("tab"))
		sendAndDrain(t, m, keyMsg("tab"))
		sendAndDrain(t, m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
		sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3
		sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect

		calls := disp.snapshotConnectCalls()
		if len(calls) != 1 || calls[0].DecisionAPIKey != "" {
			t.Fatalf("expected wiped DecisionAPIKey after Close(), got %+v", calls)
		}
	})
}

func TestOverlayConnectStandaloneDecisionRouterS1(t *testing.T) {
	t.Parallel()

	const s1Key = "AIzaSyStandaloneDecisionRouter123"

	t.Run("unconfigured_kopilot_keeps_drawer_closed_and_updates_s1", func(t *testing.T) {
		t.Parallel()
		disp := newStubConnectorDispatcher("prod-gke", "default")
		m := tui.NewModel(tui.Options{
			Dispatcher:  disp,
			InitialView: ":po",
			S1Label:     "off",
			S2Label:     "unconfigured",
		})
		initAndResize(t, m, 120, 34)
		// Close the auto-opened wide drawer so we verify standalone S1 does not re-open it.
		sendAndDrain(t, m, keyMsg("ctrl+t"))
		if m.DrawerOpen() {
			t.Fatalf("expected drawer closed after ctrl+t")
		}

		typeCommand(t, m, "connect")
		if m.Overlay() != tui.OverlayConnect {
			t.Fatalf("expected OverlayConnect, got %v", m.Overlay())
		}

		// Navigate to 6th provider: Gemini Decision Router (S1).
		for range 5 {
			sendAndDrain(t, m, keyMsg("j"))
		}
		sendAndDrain(t, m, keyMsg("enter")) // Step 2

		step2 := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(step2, "Gemini Decision Router (S1)") || !strings.Contains(step2, config.DefaultAutoDecisionModel) {
			t.Fatalf("expected standalone S1 Step 2 with %s:\n%s", config.DefaultAutoDecisionModel, step2)
		}
		if strings.Contains(step2, "Decision (S1):") {
			t.Fatalf("standalone S1 Step 2 must not duplicate decision_toggle:\n%s", step2)
		}

		typeTextOverlay(t, m, s1Key)
		sendAndDrain(t, m, keyMsg("enter")) // Step 2 -> Step 3

		step3 := tui.SanitizeMultiline(m.View().Content)
		if strings.Contains(step3, s1Key) || !strings.Contains(step3, engine.ProviderGeminiDecision) || !strings.Contains(step3, config.DefaultAutoDecisionModel) || !strings.Contains(step3, "masked") {
			t.Fatalf("unexpected standalone S1 Step 3 review:\n%s", step3)
		}

		sendAndDrain(t, m, keyMsg("enter")) // Step 3 -> Connect
		if m.Overlay() != tui.OverlayNone {
			t.Fatalf("expected OverlayNone after standalone S1 connect, got %v (status=%q)", m.Overlay(), m.StatusMessage())
		}
		if m.DrawerOpen() {
			t.Fatalf("standalone S1 connect must NOT open Kopilot chat drawer while Kopilot is unconfigured")
		}
		if m.Focus() != tui.FocusCanvas {
			t.Fatalf("expected FocusCanvas after standalone S1 connect with unconfigured Kopilot, got %v", m.Focus())
		}
		if !strings.Contains(m.StatusMessage(), "+ S1 "+config.DefaultAutoDecisionModel) {
			t.Fatalf("expected statusMsg to include + S1 %s, got %q", config.DefaultAutoDecisionModel, m.StatusMessage())
		}

		calls := disp.snapshotConnectCalls()
		if len(calls) != 1 {
			t.Fatalf("ConnectKopilot call count = %d, want 1", len(calls))
		}
		if calls[0].Provider != engine.ProviderGeminiDecision || calls[0].Model != config.DefaultAutoDecisionModel || calls[0].APIKey != s1Key || calls[0].APIKeyEnv != "GEMINI_API_KEY" {
			t.Fatalf("unexpected standalone S1 ConnectRequest: %+v", calls[0])
		}

		plain := tui.SanitizeMultiline(m.View().Content)
		if !strings.Contains(plain, config.DefaultAutoDecisionModel) || !strings.Contains(plain, "unconfigured") {
			t.Fatalf("expected header to show S1=%s and S2=unconfigured:\n%s", config.DefaultAutoDecisionModel, plain)
		}
	})
}

func TestOverlayConnectAirgapBlocksS1OptionAndToggle(t *testing.T) {
	t.Parallel()

	disp := newStubConnectorDispatcher("airgap-gke", "default")
	disp.ollamaModels = []string{"gemma-4-26b-a4b-it"}
	m := tui.NewModel(tui.Options{
		Dispatcher:  disp,
		InitialView: ":po",
		S1Label:     "off",
		S2Label:     "airgap-blocked",
		Airgapped:   true,
	})
	initAndResize(t, m, 120, 34)

	typeCommand(t, m, "connect")
	step1 := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(step1, "Gemini Decision Router (S1)") || !strings.Contains(step1, "[disabled: --airgapped]") {
		t.Fatalf("expected Step 1 to display disabled Gemini Decision Router (S1) under airgap:\n%s", step1)
	}

	// Select index 5 (Gemini Decision Router (S1)) -> blocked.
	// Note: cursor starts at index 3 (Ollama) under airgap; move down 2 to index 5.
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("j"))
	sendAndDrain(t, m, keyMsg("enter"))
	step1Err := tui.SanitizeMultiline(m.View().Content)
	if !strings.Contains(strings.ToLower(step1Err), "airgap") {
		t.Fatalf("expected airgap error when selecting Gemini Decision Router (S1):\n%s", step1Err)
	}

	// Move back up 2 to Ollama and enter Step 2 -> no decision_toggle shown.
	sendAndDrain(t, m, keyMsg("k"))
	sendAndDrain(t, m, keyMsg("k"))
	sendAndDrain(t, m, keyMsg("enter"))
	step2Ollama := tui.SanitizeMultiline(m.View().Content)
	if strings.Contains(step2Ollama, "Decision (S1)") {
		t.Fatalf("airgapped Ollama Step 2 must not show Decision (S1) toggle:\n%s", step2Ollama)
	}
}
