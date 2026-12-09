package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool/toolconfirmation"
	"google.golang.org/genai"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type jsonlSessionMeta struct {
	AppName   string `json:"appName"`
	UserID    string `json:"userId"`
	SessionID string `json:"sessionId"`
}

type jsonlEventLine struct {
	Meta  jsonlSessionMeta `json:"meta"`
	Event *session.Event   `json:"event"`
}

const (
	maxRetainedSessions    = 100
	defaultHistoryMaxMsgs  = 50
	maxSessionMessageBytes = 8 * 1024
	maxSessionPreviewRunes = 72
	defaultSessionAppName  = "kais"
	defaultSessionUserID   = "sre"
)

// JSONLSessionService implements ADK-Go v2 session.Service with lazy, bounded, strictly
// redacted JSONL persistence under XDG_STATE_HOME/kais/sessions/ (zero DB).
type JSONLSessionService struct {
	mem      session.Service
	dir      string
	scrubber *redact.Scrubber
	mu       sync.Mutex
	loaded   map[string]bool
}

// DefaultSessionDir returns $XDG_STATE_HOME/kais/sessions.
func DefaultSessionDir() string {
	if base := os.Getenv("XDG_STATE_HOME"); base != "" {
		return filepath.Join(base, "kais", "sessions")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".kais-sessions")
	}
	return filepath.Join(home, ".local", "state", "kais", "sessions")
}

// NewJSONLSessionService opens dir without eagerly loading historical JSONL files into RAM
// and enforces Scrubber on every persisted event.
func NewJSONLSessionService(dir string, scrubber *redact.Scrubber) (*JSONLSessionService, error) {
	if dir == "" {
		dir = DefaultSessionDir()
	}
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create session dir: %w", err)
	}
	return &JSONLSessionService{
		mem:      session.InMemoryService(),
		dir:      dir,
		scrubber: scrubber,
		loaded:   make(map[string]bool),
	}, nil
}

func sessionCacheKey(appName, userID, sessionID string) string {
	return appName + "\x00" + userID + "\x00" + sessionID
}

func (s *JSONLSessionService) loadedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.loaded)
}

// Create creates a new ADK session, allowing empty req.SessionID auto-generation while validating
// non-empty and generated session IDs and pruning oldest non-active persisted files beyond 100.
func (s *JSONLSessionService) Create(ctx context.Context, req *session.CreateRequest) (*session.CreateResponse, error) {
	if req == nil {
		return nil, errors.New("create session request is nil")
	}
	if req.SessionID != "" {
		if err := engine.ValidateSessionID(req.SessionID); err != nil {
			return nil, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	resp, err := s.mem.Create(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := engine.ValidateSessionID(resp.Session.ID()); err != nil {
		_ = s.mem.Delete(ctx, &session.DeleteRequest{
			AppName:   resp.Session.AppName(),
			UserID:    resp.Session.UserID(),
			SessionID: resp.Session.ID(),
		})
		return nil, err
	}
	key := sessionCacheKey(resp.Session.AppName(), resp.Session.UserID(), resp.Session.ID())
	s.loaded[key] = true
	s.pruneOldSessionsLocked(ctx)
	return resp, nil
}

// Get lazily hydrates a single requested JSONL session from disk into memory under lock,
// returning session.ErrNotFound when absent.
func (s *JSONLSessionService) Get(ctx context.Context, req *session.GetRequest) (*session.GetResponse, error) {
	if req == nil {
		return nil, errors.New("get session request is nil")
	}
	if err := engine.ValidateSessionID(req.SessionID); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	key := sessionCacheKey(req.AppName, req.UserID, req.SessionID)
	if !s.loaded[key] {
		found, err := s.hydrateOneLocked(ctx, req.AppName, req.UserID, req.SessionID)
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, session.ErrNotFound
		}
		s.loaded[key] = true
	}
	return s.mem.Get(ctx, req)
}

// List merges in-memory sessions with lightweight on-disk metadata sorted ascending by
// (LastUpdateTime, UserID, SessionID) without hydrating full event slices into RAM.
func (s *JSONLSessionService) List(ctx context.Context, req *session.ListRequest) (*session.ListResponse, error) {
	if req == nil {
		req = &session.ListRequest{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	memRes, err := s.mem.List(ctx, req)
	if err != nil {
		return nil, err
	}
	byKey := make(map[string]session.Session, len(memRes.Sessions))
	for _, ms := range memRes.Sessions {
		byKey[sessionCacheKey(ms.AppName(), ms.UserID(), ms.ID())] = ms
	}

	entries, rErr := os.ReadDir(s.dir)
	if rErr != nil && !errors.Is(rErr, os.ErrNotExist) {
		return nil, rErr
	}
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		meta, updated, ok := s.readSessionFileMeta(filepath.Join(s.dir, de.Name()), de.Name())
		if !ok {
			continue
		}
		if req.AppName != "" && meta.AppName != req.AppName {
			continue
		}
		if req.UserID != "" && meta.UserID != req.UserID {
			continue
		}
		k := sessionCacheKey(meta.AppName, meta.UserID, meta.SessionID)
		if _, exists := byKey[k]; exists {
			continue
		}
		byKey[k] = &jsonlSessionStub{
			appName:   meta.AppName,
			userID:    meta.UserID,
			sessionID: meta.SessionID,
			updatedAt: updated,
		}
	}

	out := make([]session.Session, 0, len(byKey))
	for _, sess := range byKey {
		out = append(out, sess)
	}
	sort.Slice(out, func(i, j int) bool {
		ti, tj := out[i].LastUpdateTime(), out[j].LastUpdateTime()
		if !ti.Equal(tj) {
			return ti.Before(tj)
		}
		if out[i].UserID() != out[j].UserID() {
			return out[i].UserID() < out[j].UserID()
		}
		return out[i].ID() < out[j].ID()
	})
	return &session.ListResponse{Sessions: out}, nil
}

// Delete removes both any in-memory session (ignoring ErrNotFound if unhydrated) and its on-disk JSONL file.
func (s *JSONLSessionService) Delete(ctx context.Context, req *session.DeleteRequest) error {
	if req == nil {
		return errors.New("delete session request is nil")
	}
	if err := engine.ValidateSessionID(req.SessionID); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.mem.Delete(ctx, req); err != nil && !errors.Is(err, session.ErrNotFound) {
		return err
	}
	delete(s.loaded, sessionCacheKey(req.AppName, req.UserID, req.SessionID))
	p := s.sessionFilePath(req.AppName, req.UserID, req.SessionID)
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// AppendEvent redacts sensitive text and CompactedContent in-place, guarantees a non-empty event ID,
// appends to in-memory ADK session state, and persists a redacted JSONL line.
func (s *JSONLSessionService) AppendEvent(ctx context.Context, sess session.Session, ev *session.Event) error {
	if ev == nil {
		return errors.New("event is nil")
	}
	if ev.ID == "" {
		ev.ID = newEventID()
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	scrubEventInPlace(ev, s.scrubber)

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.mem.AppendEvent(ctx, sess, ev); err != nil {
		return err
	}
	s.loaded[sessionCacheKey(sess.AppName(), sess.UserID(), sess.ID())] = true

	p := s.sessionFilePath(sess.AppName(), sess.UserID(), sess.ID())
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // session ID validated against allowlist before path join
	if err != nil {
		return fmt.Errorf("open session jsonl: %w", err)
	}
	defer func() { _ = f.Close() }()

	rec := jsonlEventLine{
		Meta: jsonlSessionMeta{
			AppName:   sess.AppName(),
			UserID:    sess.UserID(),
			SessionID: sess.ID(),
		},
		Event: ev,
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshal session event: %w", err)
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

func (s *JSONLSessionService) hydrateOneLocked(ctx context.Context, appName, userID, sessionID string) (bool, error) {
	p := s.sessionFilePath(appName, userID, sessionID)
	f, err := os.Open(p) //nolint:gosec // session ID validated via ValidateSessionID
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	defer func() { _ = f.Close() }()

	var sess session.Session
	if existing, gErr := s.mem.Get(ctx, &session.GetRequest{AppName: appName, UserID: userID, SessionID: sessionID}); gErr == nil {
		sess = existing.Session
	} else {
		created, cErr := s.mem.Create(ctx, &session.CreateRequest{
			AppName:   appName,
			UserID:    userID,
			SessionID: sessionID,
		})
		if cErr != nil {
			return false, cErr
		}
		sess = created.Session
	}

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec jsonlEventLine
		if uErr := json.Unmarshal([]byte(line), &rec); uErr != nil || rec.Event == nil {
			continue
		}
		_ = s.mem.AppendEvent(ctx, sess, rec.Event)
	}
	return true, nil
}

func (s *JSONLSessionService) pruneOldSessionsLocked(ctx context.Context) {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return
	}
	type fileEntry struct {
		name    string
		path    string
		modTime time.Time
		meta    jsonlSessionMeta
		hasMeta bool
		loaded  bool
	}
	files := make([]fileEntry, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		full := filepath.Join(s.dir, de.Name())
		info, iErr := de.Info()
		if iErr != nil {
			continue
		}
		meta, _, ok := s.readSessionFileMeta(full, de.Name())
		isLoaded := ok && s.loaded[sessionCacheKey(meta.AppName, meta.UserID, meta.SessionID)]
		files = append(files, fileEntry{
			name:    de.Name(),
			path:    full,
			modTime: info.ModTime(),
			meta:    meta,
			hasMeta: ok,
			loaded:  isLoaded,
		})
	}
	if len(files) <= maxRetainedSessions {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		if !files[i].modTime.Equal(files[j].modTime) {
			return files[i].modTime.Before(files[j].modTime)
		}
		return files[i].name < files[j].name
	})
	excess := len(files) - maxRetainedSessions
	for _, f := range files {
		if excess <= 0 {
			break
		}
		if f.loaded {
			continue
		}
		if rErr := os.Remove(f.path); rErr == nil || errors.Is(rErr, os.ErrNotExist) {
			if f.hasMeta {
				_ = s.mem.Delete(ctx, &session.DeleteRequest{
					AppName:   f.meta.AppName,
					UserID:    f.meta.UserID,
					SessionID: f.meta.SessionID,
				})
				delete(s.loaded, sessionCacheKey(f.meta.AppName, f.meta.UserID, f.meta.SessionID))
			}
			excess--
		}
	}
}

func (s *JSONLSessionService) readSessionFileMeta(fullPath, fileName string) (jsonlSessionMeta, time.Time, bool) {
	var updated time.Time
	if st, err := os.Stat(fullPath); err == nil {
		updated = st.ModTime().UTC()
	}
	f, err := os.Open(fullPath) //nolint:gosec // reads enumerated session file inside s.dir
	if err == nil {
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 16*1024), 4*1024*1024)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var rec jsonlEventLine
			if uErr := json.Unmarshal([]byte(line), &rec); uErr == nil && rec.Meta.SessionID != "" {
				_ = f.Close()
				return rec.Meta, updated, true
			}
			break
		}
		_ = f.Close()
	}
	base := strings.TrimSuffix(fileName, ".jsonl")
	parts := strings.SplitN(base, "__", 3)
	if len(parts) != 3 || parts[2] == "" {
		return jsonlSessionMeta{}, updated, false
	}
	return jsonlSessionMeta{AppName: parts[0], UserID: parts[1], SessionID: parts[2]}, updated, true
}

// ListSessionInfos scans persisted Kopilot sessions without hydrating full event streams,
// returning descending-by-recency SessionInfo summaries.
func (s *JSONLSessionService) ListSessionInfos(_ context.Context, activeSessionID string) ([]engine.SessionInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}

	infos := make([]engine.SessionInfo, 0, len(entries))
	for _, de := range entries {
		if de.IsDir() || !strings.HasSuffix(de.Name(), ".jsonl") {
			continue
		}
		full := filepath.Join(s.dir, de.Name())
		info, ok := s.scanSessionInfoFile(full, de.Name(), activeSessionID)
		if ok {
			infos = append(infos, info)
		}
	}
	sort.Slice(infos, func(i, j int) bool {
		if !infos[i].UpdatedAt.Equal(infos[j].UpdatedAt) {
			return infos[i].UpdatedAt.After(infos[j].UpdatedAt)
		}
		return infos[i].ID < infos[j].ID
	})
	return infos, nil
}

// ListSessions implements engine.SessionCatalogProvider.
func (s *JSONLSessionService) ListSessions(ctx context.Context, activeSessionID string) ([]engine.SessionInfo, error) {
	return s.ListSessionInfos(ctx, activeSessionID)
}

func (s *JSONLSessionService) scanSessionInfoFile(fullPath, fileName, activeID string) (engine.SessionInfo, bool) {
	f, err := os.Open(fullPath) //nolint:gosec // reads enumerated session file inside s.dir
	if err != nil {
		return engine.SessionInfo{}, false
	}
	defer func() { _ = f.Close() }()

	var modTime time.Time
	if st, sErr := f.Stat(); sErr == nil {
		modTime = st.ModTime().UTC()
	}

	var meta jsonlSessionMeta
	var latestEventTS time.Time
	eventCount := 0
	preview := ""

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 32*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var rec jsonlEventLine
		if uErr := json.Unmarshal([]byte(line), &rec); uErr != nil || rec.Event == nil {
			continue
		}
		eventCount++
		if meta.SessionID == "" && rec.Meta.SessionID != "" {
			meta = rec.Meta
		}
		if !rec.Event.Timestamp.IsZero() && rec.Event.Timestamp.After(latestEventTS) {
			latestEventTS = rec.Event.Timestamp.UTC()
		}
		if preview == "" && isUserDisplayEvent(rec.Event) {
			if txt := extractCleanUserEventText(rec.Event, s.scrubber); txt != "" {
				preview = truncateRunes(singleLinePreview(txt), maxSessionPreviewRunes)
			}
		}
	}
	updated := latestEventTS
	if updated.IsZero() {
		updated = modTime
	}
	if meta.SessionID == "" {
		base := strings.TrimSuffix(fileName, ".jsonl")
		parts := strings.SplitN(base, "__", 3)
		if len(parts) != 3 || parts[2] == "" {
			return engine.SessionInfo{}, false
		}
		meta = jsonlSessionMeta{AppName: parts[0], UserID: parts[1], SessionID: parts[2]}
	}
	if meta.AppName != "" && meta.AppName != defaultSessionAppName {
		return engine.SessionInfo{}, false
	}
	return engine.SessionInfo{
		ID:         meta.SessionID,
		UpdatedAt:  updated,
		EventCount: eventCount,
		Preview:    preview,
		Active:     activeID != "" && meta.SessionID == activeID,
	}, true
}

// LoadSessionHistory lazily hydrates one validated session and returns trailing scrubbed display
// messages (user, assistant excluding Part.Thought, and compaction summary), never resurrecting
// historical PendingConfirmation state.
func (s *JSONLSessionService) LoadSessionHistory(ctx context.Context, sessionID string, maxMessages int) ([]engine.SessionMessage, error) {
	if err := engine.ValidateSessionID(sessionID); err != nil {
		return nil, err
	}
	if maxMessages <= 0 {
		maxMessages = defaultHistoryMaxMsgs
	}

	got, err := s.Get(ctx, &session.GetRequest{
		AppName:   defaultSessionAppName,
		UserID:    defaultSessionUserID,
		SessionID: sessionID,
	})
	if err != nil {
		if errors.Is(err, session.ErrNotFound) {
			return nil, nil
		}
		return nil, err
	}
	if got == nil || got.Session == nil {
		return nil, nil
	}

	var msgs []engine.SessionMessage
	for ev := range got.Session.Events().All() {
		if ev == nil {
			continue
		}
		if ev.Actions.Compaction != nil && ev.Actions.Compaction.CompactedContent != nil {
			if txt := extractPlainContentText(ev.Actions.Compaction.CompactedContent, s.scrubber); txt != "" {
				msgs = append(msgs, engine.SessionMessage{
					Role:      "summary",
					Content:   clampMessageBytes(txt),
					Timestamp: ev.Timestamp,
				})
			}
			continue
		}
		if ev.Content == nil {
			continue
		}
		if isUserDisplayEvent(ev) {
			if txt := extractCleanUserEventText(ev, s.scrubber); txt != "" {
				msgs = append(msgs, engine.SessionMessage{
					Role:      "user",
					Content:   clampMessageBytes(txt),
					Timestamp: ev.Timestamp,
				})
			}
			continue
		}
		if ev.Author == "user" || ev.Content.Role == genai.RoleUser {
			continue
		}
		var textParts []string
		var tools []string
		for _, p := range ev.Content.Parts {
			if p == nil {
				continue
			}
			if p.FunctionCall != nil && p.FunctionCall.Name != "" && p.FunctionCall.Name != toolconfirmation.FunctionCallName {
				tools = appendUniqueString(tools, scrubTextFull(p.FunctionCall.Name, s.scrubber))
			}
			if p.Thought || strings.TrimSpace(p.Text) == "" {
				continue
			}
			textParts = append(textParts, scrubTextFull(strings.TrimSpace(p.Text), s.scrubber))
		}
		body := strings.Join(textParts, "\n\n")
		if body == "" && len(tools) == 0 {
			continue
		}
		if len(msgs) > 0 && msgs[len(msgs)-1].Role == "assistant" {
			prev := &msgs[len(msgs)-1]
			if body != "" {
				if prev.Content != "" {
					prev.Content = clampMessageBytes(prev.Content + "\n\n" + body)
				} else {
					prev.Content = clampMessageBytes(body)
				}
			}
			for _, tn := range tools {
				prev.Tools = appendUniqueString(prev.Tools, tn)
			}
			if !ev.Timestamp.IsZero() {
				prev.Timestamp = ev.Timestamp
			}
			continue
		}
		msgs = append(msgs, engine.SessionMessage{
			Role:      "assistant",
			Content:   clampMessageBytes(body),
			Tools:     tools,
			Timestamp: ev.Timestamp,
		})
	}

	if len(msgs) > maxMessages {
		msgs = append([]engine.SessionMessage(nil), msgs[len(msgs)-maxMessages:]...)
	}
	return msgs, nil
}

func isUserDisplayEvent(ev *session.Event) bool {
	if ev == nil || ev.Content == nil {
		return false
	}
	if ev.Author != "user" && ev.Content.Role != genai.RoleUser {
		return false
	}
	for _, p := range ev.Content.Parts {
		if p != nil && !p.Thought && strings.TrimSpace(p.Text) != "" {
			return true
		}
	}
	return false
}

func extractCleanUserEventText(ev *session.Event, scrubber *redact.Scrubber) string {
	if ev == nil || ev.Content == nil {
		return ""
	}
	var parts []string
	for _, p := range ev.Content.Parts {
		if p == nil || p.Thought || strings.TrimSpace(p.Text) == "" {
			continue
		}
		parts = append(parts, p.Text)
	}
	text := strings.TrimSpace(strings.Join(parts, "\n"))
	if strings.HasPrefix(text, "User Query: ") {
		text = strings.TrimPrefix(text, "User Query: ")
		if idx := strings.Index(text, "\nWorkspace: "); idx >= 0 {
			text = text[:idx]
		}
		text = strings.TrimSpace(text)
	}
	return scrubTextFull(text, scrubber)
}

func extractPlainContentText(c *genai.Content, scrubber *redact.Scrubber) string {
	if c == nil {
		return ""
	}
	var parts []string
	for _, p := range c.Parts {
		if p == nil || p.Thought || strings.TrimSpace(p.Text) == "" {
			continue
		}
		parts = append(parts, scrubTextFull(strings.TrimSpace(p.Text), scrubber))
	}
	return strings.Join(parts, "\n\n")
}

func clampMessageBytes(s string) string {
	if len(s) <= maxSessionMessageBytes {
		return s
	}
	cut, _ := truncateUTF8(s, maxSessionMessageBytes)
	return cut
}

func singleLinePreview(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func truncateRunes(s string, maxRunes int) string {
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	r := []rune(s)
	if maxRunes <= 1 {
		return string(r[:maxRunes])
	}
	return string(r[:maxRunes-1]) + "…"
}

type jsonlSessionStub struct {
	appName   string
	userID    string
	sessionID string
	updatedAt time.Time
}

func (j *jsonlSessionStub) ID() string                { return j.sessionID }
func (j *jsonlSessionStub) AppName() string           { return j.appName }
func (j *jsonlSessionStub) UserID() string            { return j.userID }
func (j *jsonlSessionStub) State() session.State      { return emptySessionState{} }
func (j *jsonlSessionStub) Events() session.Events    { return emptySessionEvents{} }
func (j *jsonlSessionStub) LastUpdateTime() time.Time { return j.updatedAt }

type emptySessionState struct{}

func (emptySessionState) Get(string) (any, error)     { return nil, session.ErrStateKeyNotExist }
func (emptySessionState) Set(string, any) error       { return nil }
func (emptySessionState) All() iter.Seq2[string, any] { return func(func(string, any) bool) {} }

type emptySessionEvents struct{}

func (emptySessionEvents) All() iter.Seq[*session.Event] { return func(func(*session.Event) bool) {} }
func (emptySessionEvents) Len() int                      { return 0 }
func (emptySessionEvents) At(int) *session.Event         { return nil }

func (s *JSONLSessionService) sessionFilePath(appName, userID, sessionID string) string {
	clean := func(v string) string {
		r := strings.NewReplacer("/", "_", "\\", "_", "..", "_", " ", "_")
		return r.Replace(v)
	}
	return filepath.Join(s.dir, fmt.Sprintf("%s__%s__%s.jsonl", clean(appName), clean(userID), clean(sessionID)))
}

func scrubEventInPlace(ev *session.Event, scrubber *redact.Scrubber) {
	if ev == nil || scrubber == nil {
		return
	}
	if ev.Content != nil {
		scrubContentInPlace(ev.Content, scrubber)
	}
	if ev.Actions.Compaction != nil && ev.Actions.Compaction.CompactedContent != nil {
		scrubContentInPlace(ev.Actions.Compaction.CompactedContent, scrubber)
	}
	scrubRequestedConfirmationsInPlace(&ev.Actions, scrubber)
}

func scrubRequestedConfirmationsInPlace(actions *session.EventActions, scrubber *redact.Scrubber) {
	if actions == nil || scrubber == nil || len(actions.RequestedToolConfirmations) == 0 {
		return
	}
	for fcID, tc := range actions.RequestedToolConfirmations {
		tc.Hint = scrubTextFull(tc.Hint, scrubber)
		tc.Payload = deepScrubValue(tc.Payload, scrubber, nil)
		actions.RequestedToolConfirmations[fcID] = tc
	}
}

// scrubContentInPlace scrubs text, function-call arguments, and function responses on a Content.
// For adk_request_confirmation calls, originalFunctionCall.{id,name} are preserved verbatim and
// mutated args are cloned so ADK's shared *genai.FunctionCall pointer is not corrupted.
func scrubContentInPlace(c *genai.Content, scrubber *redact.Scrubber) {
	if c == nil || scrubber == nil {
		return
	}
	for _, part := range c.Parts {
		if part == nil {
			continue
		}
		if part.Text != "" {
			part.Text = scrubTextFull(part.Text, scrubber)
		}
		if part.FunctionCall != nil && part.FunctionCall.Args != nil {
			if part.FunctionCall.Name == toolconfirmation.FunctionCallName {
				scrubConfirmationCallArgs(part.FunctionCall.Args, scrubber)
			} else {
				scrubMapInPlace(part.FunctionCall.Args, scrubber)
			}
		}
		if part.FunctionResponse != nil && part.FunctionResponse.Response != nil {
			scrubMapInPlace(part.FunctionResponse.Response, scrubber)
		}
		if part.ExecutableCode != nil && part.ExecutableCode.Code != "" {
			part.ExecutableCode.Code = scrubTextFull(part.ExecutableCode.Code, scrubber)
		}
		if part.CodeExecutionResult != nil && part.CodeExecutionResult.Output != "" {
			part.CodeExecutionResult.Output = scrubTextFull(part.CodeExecutionResult.Output, scrubber)
		}
		if part.FileData != nil {
			if part.FileData.FileURI != "" {
				part.FileData.FileURI = scrubTextFull(part.FileData.FileURI, scrubber)
			}
			if part.FileData.DisplayName != "" {
				part.FileData.DisplayName = scrubTextFull(part.FileData.DisplayName, scrubber)
			}
		}
	}
}

func scrubConfirmationCallArgs(args map[string]any, scrubber *redact.Scrubber) {
	for k, v := range args {
		switch k {
		case "originalFunctionCall":
			args[k] = scrubOriginalFunctionCall(v, scrubber)
		case "toolConfirmation":
			args[k] = scrubToolConfirmationValue(v, scrubber)
		default:
			args[k] = deepScrubValue(v, scrubber, nil)
		}
	}
}

func scrubOriginalFunctionCall(v any, scrubber *redact.Scrubber) any {
	switch fc := v.(type) {
	case *genai.FunctionCall:
		if fc == nil {
			return nil
		}
		cp := *fc
		if fc.Args != nil {
			if scrubbed, ok := deepScrubValue(fc.Args, scrubber, nil).(map[string]any); ok {
				cp.Args = scrubbed
			}
		}
		return &cp
	case map[string]any:
		out := make(map[string]any, len(fc))
		for k, val := range fc {
			if k == "id" || k == "name" {
				out[k] = val
				continue
			}
			out[k] = deepScrubValue(val, scrubber, nil)
		}
		return out
	default:
		return deepScrubValue(v, scrubber, nil)
	}
}

func scrubToolConfirmationValue(v any, scrubber *redact.Scrubber) any {
	switch tc := v.(type) {
	case toolconfirmation.ToolConfirmation:
		tc.Hint = scrubTextFull(tc.Hint, scrubber)
		tc.Payload = deepScrubValue(tc.Payload, scrubber, nil)
		return tc
	case *toolconfirmation.ToolConfirmation:
		if tc == nil {
			return nil
		}
		cp := *tc
		cp.Hint = scrubTextFull(cp.Hint, scrubber)
		cp.Payload = deepScrubValue(cp.Payload, scrubber, nil)
		return &cp
	default:
		return deepScrubValue(v, scrubber, nil)
	}
}

const redactedValue = "<REDACTED>"

var reExactRedacted = regexp.MustCompile(`^<REDACTED(?::[A-Za-z0-9_ .-]+)?>$`)

func isExactRedactedString(s string) bool {
	return reExactRedacted.MatchString(strings.TrimSpace(s))
}

func scrubTextFull(s string, scrubber *redact.Scrubber) string {
	if s == "" || scrubber == nil {
		return s
	}
	return scrubber.ScrubInlineKV(scrubber.ScrubText(s))
}

// scrubMapInPlace scrubs every key and value in m. Non-empty strings, []byte, and nested
// containers under credential-like key names are redacted (while preserving scalar bool/numeric
// values such as dryRunPassed); all other values are scrubbed recursively by scrubValue.
func scrubMapInPlace(m map[string]any, scrubber *redact.Scrubber) {
	if m == nil || scrubber == nil {
		return
	}
	scrubStr := func(s string) string { return scrubTextFull(s, scrubber) }
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for _, k := range keys {
		v := m[k]
		cleanKey := scrubStr(k)
		sensitive := redact.IsSensitiveKey(k) || redact.IsSensitiveKey(cleanKey)
		cleaned := scrubValueWithOpts(v, scrubStr, false, sensitive, true)
		if cleanKey != k {
			delete(m, k)
		}
		m[cleanKey] = cleaned
	}
}

// deepScrubValue returns a deep-cloned scrubbed copy of v without mutating the caller's input,
// applying both exact secret replacement (when exact != nil) and redact.Scrubber rules.
func deepScrubValue(v any, scrubber *redact.Scrubber, exact *mcpSecretRedactor) any {
	if scrubber == nil && exact == nil {
		return v
	}
	scrubStr := func(s string) string {
		if exact != nil {
			return exact.ScrubString(s)
		}
		return scrubTextFull(s, scrubber)
	}
	return scrubValueWithOpts(v, scrubStr, true, false, true)
}

// deepScrubJSONSchema returns a deep-cloned scrubbed copy of a JSON Schema descriptor
// (such as an MCP tool's inputSchema). It scrubs secret patterns and exact tokens inside
// all string fields (e.g. descriptions, defaults, titles) without letting property names
// like "pageToken", "secretName", or "kmsKeyName" force-redact structural schema fields
// like "type": "string".
func deepScrubJSONSchema(v any, scrubber *redact.Scrubber, exact *mcpSecretRedactor) any {
	if scrubber == nil && exact == nil {
		return v
	}
	scrubStr := func(s string) string {
		if exact != nil {
			return exact.ScrubString(s)
		}
		return scrubTextFull(s, scrubber)
	}
	return scrubValueWithOpts(v, scrubStr, true, false, false)
}

// scrubValue returns a scrubbed copy (or in-place scrubbed value) of v covering strings,
// []byte, maps, typed slices ([]string, []map[string]any, [][]string, ...), and structs.
func scrubValue(v any, scrubber *redact.Scrubber) any {
	if scrubber == nil {
		return v
	}
	return scrubValueWithOpts(v, func(s string) string { return scrubTextFull(s, scrubber) }, false, false, true)
}

func scrubValueWithOpts(v any, scrubStr func(string) string, clone, forceRedact, checkSensitiveKeys bool) any {
	switch tv := v.(type) {
	case nil:
		return nil
	case bool, int, int8, int16, int32, int64, uint, uint8, uint16, uint32, uint64, float32, float64, json.Number:
		return v
	case string:
		if forceRedact {
			if tv == "" || isExactRedactedString(tv) {
				return tv
			}
			return redactedValue
		}
		return scrubStr(tv)
	case []byte:
		if forceRedact {
			if len(tv) == 0 || isExactRedactedString(string(tv)) {
				if clone {
					return append([]byte(nil), tv...)
				}
				return tv
			}
			return redactedValue
		}
		return []byte(scrubStr(string(tv)))
	case map[string]any:
		out := tv
		if clone {
			out = make(map[string]any, len(tv))
		}
		keys := make([]string, 0, len(tv))
		for k := range tv {
			keys = append(keys, k)
		}
		for _, k := range keys {
			val := tv[k]
			ck := scrubStr(k)
			sensitive := forceRedact || (checkSensitiveKeys && (redact.IsSensitiveKey(k) || redact.IsSensitiveKey(ck)))
			if !clone && ck != k {
				delete(out, k)
			}
			out[ck] = scrubValueWithOpts(val, scrubStr, clone, sensitive, checkSensitiveKeys)
		}
		return out
	case []any:
		out := tv
		if clone {
			out = make([]any, len(tv))
		}
		for i, item := range tv {
			out[i] = scrubValueWithOpts(item, scrubStr, clone, forceRedact, checkSensitiveKeys)
		}
		return out
	case []string:
		out := make([]string, len(tv))
		for i, s := range tv {
			out[i] = scrubValueWithOpts(s, scrubStr, clone, forceRedact, checkSensitiveKeys).(string)
		}
		return out
	case []map[string]any:
		out := tv
		if clone {
			out = make([]map[string]any, len(tv))
		}
		for i, item := range tv {
			out[i] = scrubValueWithOpts(item, scrubStr, clone, forceRedact, checkSensitiveKeys).(map[string]any)
		}
		return out
	case [][]string:
		out := make([][]string, len(tv))
		for i, row := range tv {
			out[i] = scrubValueWithOpts(row, scrubStr, clone, forceRedact, checkSensitiveKeys).([]string)
		}
		return out
	}

	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range rv.Len() {
			out[i] = scrubValueWithOpts(rv.Index(i).Interface(), scrubStr, true, forceRedact, checkSensitiveKeys)
		}
		return out
	case reflect.Map, reflect.Struct, reflect.Pointer, reflect.Interface:
		if (rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface) && rv.IsNil() {
			return nil
		}
		b, err := json.Marshal(v)
		if err != nil {
			return redactedValue
		}
		var generic any
		if err := json.Unmarshal(b, &generic); err != nil {
			return redactedValue
		}
		return scrubValueWithOpts(generic, scrubStr, true, forceRedact, checkSensitiveKeys)
	default:
		if forceRedact {
			return redactedValue
		}
		return v
	}
}

func newEventID() string {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("evt-%d", time.Now().UTC().UnixNano())
	}
	return "evt-" + hex.EncodeToString(b[:])
}

var _ session.Service = (*JSONLSessionService)(nil)
var _ = genai.RoleUser
