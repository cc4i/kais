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
	// DefaultLiveRefreshInterval is the default auto-refresh cadence for live views.
	DefaultLiveRefreshInterval = 5 * time.Second
	// DefaultWatchDebounce coalesces bursty Informer watch notifications before refreshing.
	DefaultWatchDebounce = 500 * time.Millisecond
	// DefaultOllamaProbeTimeout bounds local Ollama tag discovery in OverlayConnect.
	DefaultOllamaProbeTimeout = 300 * time.Millisecond
	// DefaultConnectProbeTimeout bounds live provider validation and activation in OverlayConnect.
	DefaultConnectProbeTimeout = 3 * time.Second
	// MaxLogRingLines bounds lines retained in the TUI live streaming log ring buffer.
	MaxLogRingLines = 5000
	// MaxLogRingBytes bounds total bytes retained in the TUI live streaming log ring buffer (4 MiB).
	MaxLogRingBytes = 4 * 1024 * 1024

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

type logStreamOpenedMsg struct {
	reqID uint64
	ch    <-chan engine.LogStreamChunk
	err   error
}

type logChunkMsg struct {
	reqID  uint64
	chunks []engine.LogStreamChunk
	closed bool
}

type logStreamClosedMsg struct {
	reqID uint64
	err   error
}

type watchNotifyMsg struct {
	seq uint64
}

type secretDecodeDoneMsg struct {
	reqID  uint64
	decode *engine.LocalSecretDecode
	err    error
}

type secretIdleTickMsg struct {
	seq uint64
}

type remoteExecPreparedMsg struct {
	reqID    uint64
	mode     RemoteExecMode
	execReq  engine.ExecRequest
	debugReq engine.DebugRequest
	err      error
}

type ollamaTagsLoadedMsg struct {
	reqID  uint64
	models []string
	err    error
}

type connectProbeDoneMsg struct {
	reqID  uint64
	result engine.ConnectResult
	err    error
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

func scheduleLiveTickCmd(ctx context.Context, seq uint64, interval time.Duration) tea.Cmd {
	if interval <= 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		timer := time.NewTimer(interval)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			return liveTickMsg{seq: seq}
		}
	}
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

func runDrillDownCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	dd DrillDownProvider,
	target engine.ResourceRef,
	originCmd string,
	prevCluster string,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		view, err := dd.DrillDown(reqCtx, target)
		return tier0DoneMsg{
			reqID:        reqID,
			view:         view,
			err:          err,
			originCmd:    originCmd,
			originTarget: cloneResourceRef(&target),
			pushHistory:  true,
			prevCluster:  prevCluster,
		}
	}
}

func openLogStreamCmd(
	streamCtx context.Context,
	reqID uint64,
	reader engine.LogStreamReader,
	opts engine.LogStreamOptions,
) tea.Cmd {
	return func() tea.Msg {
		ch, err := reader.StreamLogs(streamCtx, opts)
		return logStreamOpenedMsg{
			reqID: reqID,
			ch:    ch,
			err:   err,
		}
	}
}

const maxLogChunkBatch = 128

func waitLogChunkCmd(reqID uint64, ch <-chan engine.LogStreamChunk) tea.Cmd {
	if ch == nil {
		return nil
	}
	return func() tea.Msg {
		first, ok := <-ch
		if !ok {
			return logStreamClosedMsg{reqID: reqID}
		}
		batch := make([]engine.LogStreamChunk, 1, 16)
		batch[0] = first
		closed := false
		for len(batch) < maxLogChunkBatch {
			select {
			case next, more := <-ch:
				if !more {
					closed = true
					return logChunkMsg{reqID: reqID, chunks: batch, closed: closed}
				}
				batch = append(batch, next)
			default:
				return logChunkMsg{reqID: reqID, chunks: batch}
			}
		}
		return logChunkMsg{reqID: reqID, chunks: batch}
	}
}

func waitWatchNotifyCmd(ctx context.Context, seq uint64, ch <-chan struct{}, debounce time.Duration) tea.Cmd {
	if ch == nil {
		return nil
	}
	if debounce <= 0 {
		debounce = DefaultWatchDebounce
	}
	return func() tea.Msg {
		select {
		case <-ctx.Done():
			return nil
		case _, ok := <-ch:
			if !ok {
				return nil
			}
		}
		timer := time.NewTimer(debounce)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return nil
			case _, ok := <-ch:
				if !ok {
					return watchNotifyMsg{seq: seq}
				}
			case <-timer.C:
				return watchNotifyMsg{seq: seq}
			}
		}
	}
}

func runSecretDecodeCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	decoder engine.LocalSecretDecoder,
	ns, name string,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		decode, err := decoder.DecodeSecretLocal(reqCtx, ns, name)
		return secretDecodeDoneMsg{
			reqID:  reqID,
			decode: decode,
			err:    err,
		}
	}
}

func scheduleSecretIdleTickCmd(ctx context.Context, seq uint64, ttl time.Duration) tea.Cmd {
	if ttl <= 0 {
		ttl = DefaultSecretOverlayIdleTTL
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return func() tea.Msg {
		timer := time.NewTimer(ttl)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil
		case <-timer.C:
			return secretIdleTickMsg{seq: seq}
		}
	}
}

func runPrepareRemoteExecCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	prep RemoteSessionPreparer,
	req engine.ExecRequest,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		mode := RemoteExecModeExec
		if req.AttachOnly {
			mode = RemoteExecModeAttach
		}
		resolved, err := prep.PrepareRemoteExec(reqCtx, req)
		return remoteExecPreparedMsg{
			reqID:   reqID,
			mode:    mode,
			execReq: resolved,
			err:     err,
		}
	}
}

func runPrepareRemoteDebugCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	prep RemoteSessionPreparer,
	req engine.DebugRequest,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		resolved, err := prep.PrepareRemoteDebug(reqCtx, req)
		return remoteExecPreparedMsg{
			reqID:    reqID,
			mode:     RemoteExecModeDebug,
			debugReq: resolved,
			err:      err,
		}
	}
}

func probeOllamaModelsCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	conn KopilotConnector,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		if conn == nil {
			return ollamaTagsLoadedMsg{reqID: reqID}
		}
		models, err := conn.ProbeOllamaModels(reqCtx)
		return ollamaTagsLoadedMsg{
			reqID:  reqID,
			models: models,
			err:    err,
		}
	}
}

func connectKopilotCmd(
	reqCtx context.Context,
	cancel context.CancelFunc,
	reqID uint64,
	conn KopilotConnector,
	req engine.ConnectRequest,
) tea.Cmd {
	return func() tea.Msg {
		defer cancel()
		if conn == nil {
			return connectProbeDoneMsg{
				reqID: reqID,
				err:   context.Canceled,
			}
		}
		res, err := conn.ConnectKopilot(reqCtx, req)
		return connectProbeDoneMsg{
			reqID:  reqID,
			result: res,
			err:    err,
		}
	}
}
