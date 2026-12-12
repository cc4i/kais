package tui_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/internal/tui"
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
	s.mu.Lock()
	s.ws.ActiveKopilotProfile = prof.Name
	s.ws.ActiveKopilotModel = prof.Model
	s.mu.Unlock()
	return engine.ConnectResult{
		Profile:          prof,
		SavedCredentials: req.APIKey != "",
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
