package tui

import (
	"context"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	// DefaultTier0Timeout bounds individual local Tier-0 RPC dispatches.
	DefaultTier0Timeout = 15 * time.Second
	// MaxChatPasteBytes caps sanitized text accepted by the multi-line chat composer.
	MaxChatPasteBytes = 64 * 1024
	// MaxInputPasteBytes caps sanitized single-line command and filter pastes.
	MaxInputPasteBytes = 4 * 1024
	// DefaultEnrichTimeout bounds background System-1 enrichment calls.
	DefaultEnrichTimeout = 2 * time.Second
	// DefaultLiveRefreshInterval is the default auto-refresh cadence for :dash views.
	DefaultLiveRefreshInterval = 5 * time.Second

	aiStreamBufferSize = 64
)

type tier0DoneMsg struct {
	reqID         uint64
	view          *engine.ViewSpec
	err           error
	originCmd     string
	originTarget  *engine.ResourceRef
	pushHistory   bool
	prevCluster   string
	isLiveRefresh bool
}

type clipboardDoneMsg struct {
	reqID         uint64
	text          string
	truncated     bool
	fallbackOSC52 bool
	err           error
}

type aiDeltaMsg struct {
	reqID uint64
	delta engine.StreamDelta
}

type aiDoneMsg struct {
	reqID       uint64
	view        *engine.ViewSpec
	err         error
	prevCluster string
}

type aiClosedMsg struct {
	reqID uint64
}

type enrichDoneMsg struct {
	reqID       uint64
	gen         uint64
	result      *engine.EnrichmentResult
	err         error
	prevCluster string
}

type liveTickMsg struct {
	seq uint64
}

type sessionHistoryLoadedMsg struct {
	reqID     uint64
	sessionID string
	messages  []engine.SessionMessage
	existed   bool
	err       error
}

func runTier0Cmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	disp Dispatcher,
	act engine.Action,
	originCmd string,
	originTarget *engine.ResourceRef,
	pushHistory bool,
	prevCluster string,
	isLiveRefresh bool,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		view, err := disp.Dispatch(reqCtx, act, nil)
		return tier0DoneMsg{
			reqID:         reqID,
			view:          view,
			err:           err,
			originCmd:     originCmd,
			originTarget:  cloneResourceRef(originTarget),
			pushHistory:   pushHistory,
			prevCluster:   prevCluster,
			isLiveRefresh: isLiveRefresh,
		}
	}
}

func runLocalClipboardCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	writer ClipboardWriter,
	text string,
	truncated bool,
	fallbackOSC52 bool,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		if writer == nil {
			return clipboardDoneMsg{
				reqID:         reqID,
				text:          text,
				truncated:     truncated,
				fallbackOSC52: fallbackOSC52,
				err:           ErrClipboardUnavailable,
			}
		}
		err := writer.WriteLocal(reqCtx, text)
		return clipboardDoneMsg{
			reqID:         reqID,
			text:          text,
			truncated:     truncated,
			fallbackOSC52: fallbackOSC52,
			err:           err,
		}
	}
}

func startAIStreamCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	disp Dispatcher,
	act engine.Action,
	prevCluster string,
) (<-chan tea.Msg, tea.Cmd) {
	ch := make(chan tea.Msg, aiStreamBufferSize)
	go func() {
		defer cancel()
		defer close(ch)

		view, err := disp.Dispatch(reqCtx, act, func(d engine.StreamDelta) {
			if d.Text == "" && d.Thought == "" && d.ToolName == "" && !d.ToolDone && d.Status == "" {
				return
			}
			select {
			case ch <- aiDeltaMsg{reqID: reqID, delta: d}:
			case <-reqCtx.Done():
			}
		})

		done := aiDoneMsg{
			reqID:       reqID,
			view:        view,
			err:         err,
			prevCluster: prevCluster,
		}
		for {
			select {
			case ch <- done:
				return
			default:
				select {
				case <-ch:
				default:
				}
			}
		}
	}()

	return ch, waitAIMsg(reqID, ch)
}

func waitAIMsg(reqID uint64, ch <-chan tea.Msg) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		msg, ok := <-ch
		if !ok {
			return aiClosedMsg{reqID: reqID}
		}
		return msg
	}
}

func cloneResourceRef(ref *engine.ResourceRef) *engine.ResourceRef {
	if ref == nil {
		return nil
	}
	cp := *ref
	return &cp
}

func runEnrichCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	gen uint64,
	disp Dispatcher,
	view *engine.ViewSpec,
	prevCluster string,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		res, err := disp.EnrichView(reqCtx, view)
		return enrichDoneMsg{
			reqID:       reqID,
			gen:         gen,
			result:      res,
			err:         err,
			prevCluster: prevCluster,
		}
	}
}

func scheduleLiveTickCmd(seq uint64, interval time.Duration) tea.Cmd {
	if interval <= 0 {
		return nil
	}
	return tea.Tick(interval, func(time.Time) tea.Msg {
		return liveTickMsg{seq: seq}
	})
}

func loadSessionHistoryCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	catalog engine.SessionCatalogProvider,
	sessionID string,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		if catalog == nil {
			return sessionHistoryLoadedMsg{reqID: reqID, sessionID: sessionID}
		}
		msgs, err := catalog.LoadSessionHistory(reqCtx, sessionID, 50)
		existed := len(msgs) > 0
		if err == nil && !existed {
			if list, lErr := catalog.ListSessions(reqCtx, sessionID); lErr == nil {
				for _, s := range list {
					if s.ID == sessionID {
						existed = true
						break
					}
				}
			}
		}
		return sessionHistoryLoadedMsg{
			reqID:     reqID,
			sessionID: sessionID,
			messages:  msgs,
			existed:   existed,
			err:       err,
		}
	}
}
