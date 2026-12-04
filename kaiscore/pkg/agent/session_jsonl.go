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
	"reflect"
	"regexp"
	"strings"
	"sync"
	"time"

	"google.golang.org/adk/v2/session"
	"google.golang.org/adk/v2/tool/toolconfirmation"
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
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // p resolves via SHA-256 hex filename inside session root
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
	if ev == nil || scrubber == nil {
		return
	}
	if ev.Content != nil {
		scrubContentInPlace(ev.Content, scrubber)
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
			part.Text = scrubber.ScrubText(part.Text)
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
		cleaned := scrubValueWith(v, scrubStr, false, sensitive)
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
	return scrubValueWith(v, scrubStr, true, false)
}

// scrubValue returns a scrubbed copy (or in-place scrubbed value) of v covering strings,
// []byte, maps, typed slices ([]string, []map[string]any, [][]string, ...), and structs.
func scrubValue(v any, scrubber *redact.Scrubber) any {
	if scrubber == nil {
		return v
	}
	return scrubValueWith(v, func(s string) string { return scrubTextFull(s, scrubber) }, false, false)
}

func scrubValueWith(v any, scrubStr func(string) string, clone, forceRedact bool) any {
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
			sensitive := forceRedact || redact.IsSensitiveKey(k) || redact.IsSensitiveKey(ck)
			if !clone && ck != k {
				delete(out, k)
			}
			out[ck] = scrubValueWith(val, scrubStr, clone, sensitive)
		}
		return out
	case []any:
		out := tv
		if clone {
			out = make([]any, len(tv))
		}
		for i, item := range tv {
			out[i] = scrubValueWith(item, scrubStr, clone, forceRedact)
		}
		return out
	case []string:
		out := make([]string, len(tv))
		for i, s := range tv {
			out[i] = scrubValueWith(s, scrubStr, clone, forceRedact).(string)
		}
		return out
	case []map[string]any:
		out := tv
		if clone {
			out = make([]map[string]any, len(tv))
		}
		for i, item := range tv {
			out[i] = scrubValueWith(item, scrubStr, clone, forceRedact).(map[string]any)
		}
		return out
	case [][]string:
		out := make([][]string, len(tv))
		for i, row := range tv {
			out[i] = scrubValueWith(row, scrubStr, clone, forceRedact).([]string)
		}
		return out
	}

	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range rv.Len() {
			out[i] = scrubValueWith(rv.Index(i).Interface(), scrubStr, true, forceRedact)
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
		return scrubValueWith(generic, scrubStr, true, forceRedact)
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
