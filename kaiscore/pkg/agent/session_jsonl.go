package agent

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/v2/session"
	"google.golang.org/genai"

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

// JSONLSessionService implements ADK-Go v2 session.Service with local, strictly
// redacted JSONL persistence under XDG_STATE_HOME/kais/sessions/ (zero DB).
type JSONLSessionService struct {
	mem      session.Service
	dir      string
	scrubber *redact.Scrubber
	mu       sync.Mutex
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

// NewJSONLSessionService opens dir, rehydrates existing JSONL sessions into memory,
// and enforces Scrubber on every newly appended event.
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
	s := &JSONLSessionService{
		mem:      session.InMemoryService(),
		dir:      dir,
		scrubber: scrubber,
	}
	if err := s.rehydrate(context.Background()); err != nil {
		return nil, err
	}
	return s, nil
}

// Create creates a new ADK session.
func (s *JSONLSessionService) Create(ctx context.Context, req *session.CreateRequest) (*session.CreateResponse, error) {
	return s.mem.Create(ctx, req)
}

// Get retrieves an existing ADK session.
func (s *JSONLSessionService) Get(ctx context.Context, req *session.GetRequest) (*session.GetResponse, error) {
	return s.mem.Get(ctx, req)
}

// List returns matching ADK sessions.
func (s *JSONLSessionService) List(ctx context.Context, req *session.ListRequest) (*session.ListResponse, error) {
	return s.mem.List(ctx, req)
}

// Delete removes a session from memory and deletes its JSONL file on disk.
func (s *JSONLSessionService) Delete(ctx context.Context, req *session.DeleteRequest) error {
	if err := s.mem.Delete(ctx, req); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.sessionFilePath(req.AppName, req.UserID, req.SessionID)
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// AppendEvent redacts sensitive text in-place, guarantees a non-empty event ID,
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

	if err := s.mem.AppendEvent(ctx, sess, ev); err != nil {
		return err
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.sessionFilePath(sess.AppName(), sess.UserID(), sess.ID())
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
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

func (s *JSONLSessionService) rehydrate(ctx context.Context) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".jsonl") {
			continue
		}
		f, err := os.Open(filepath.Join(s.dir, entry.Name()))
		if err != nil {
			continue
		}
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.TrimSpace(line) == "" {
				continue
			}
			var rec jsonlEventLine
			if err := json.Unmarshal([]byte(line), &rec); err != nil || rec.Event == nil {
				continue
			}
			getRes, err := s.mem.Get(ctx, &session.GetRequest{
				AppName:   rec.Meta.AppName,
				UserID:    rec.Meta.UserID,
				SessionID: rec.Meta.SessionID,
			})
			var sess session.Session
			if err != nil {
				created, cErr := s.mem.Create(ctx, &session.CreateRequest{
					AppName:   rec.Meta.AppName,
					UserID:    rec.Meta.UserID,
					SessionID: rec.Meta.SessionID,
				})
				if cErr != nil {
					continue
				}
				sess = created.Session
			} else {
				sess = getRes.Session
			}
			_ = s.mem.AppendEvent(ctx, sess, rec.Event)
		}
		_ = f.Close()
	}
	return nil
}

func (s *JSONLSessionService) sessionFilePath(appName, userID, sessionID string) string {
	clean := func(v string) string {
		r := strings.NewReplacer("/", "_", "\\", "_", "..", "_", " ", "_")
		return r.Replace(v)
	}
	return filepath.Join(s.dir, fmt.Sprintf("%s__%s__%s.jsonl", clean(appName), clean(userID), clean(sessionID)))
}

func scrubEventInPlace(ev *session.Event, scrubber *redact.Scrubber) {
	if ev == nil || scrubber == nil || ev.Content == nil {
		return
	}
	for _, part := range ev.Content.Parts {
		if part == nil {
			continue
		}
		if part.Text != "" {
			part.Text = scrubber.ScrubText(part.Text)
		}
		if part.FunctionResponse != nil && part.FunctionResponse.Response != nil {
			scrubMapInPlace(part.FunctionResponse.Response, scrubber)
		}
	}
}

func scrubMapInPlace(m map[string]any, scrubber *redact.Scrubber) {
	for k, v := range m {
		switch tv := v.(type) {
		case string:
			m[k] = scrubber.ScrubText(tv)
		case map[string]any:
			scrubMapInPlace(tv, scrubber)
		case []any:
			for i, item := range tv {
				if s, ok := item.(string); ok {
					tv[i] = scrubber.ScrubText(s)
				} else if sub, ok := item.(map[string]any); ok {
					scrubMapInPlace(sub, scrubber)
				}
			}
		}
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
