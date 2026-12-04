// Package policy enforces observe/propose/auto-safe mutation guardrails,
// JSONL audit logging, and Server-Side Dry-Run rollback (kais undo).
package policy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// AuditAPIVersion tags JSONL audit records for forward schema migrations.
const AuditAPIVersion = "kais.io/v1alpha1"

// AuditRecord captures every proposed, applied, denied, or rolled-back action.
type AuditRecord struct {
	APIVersion      string             `json:"apiVersion"`
	ID              string             `json:"id"`
	Timestamp       time.Time          `json:"timestamp"`
	Context         string             `json:"context"`
	PolicyMode      engine.PolicyMode  `json:"policyMode"`
	Action          string             `json:"action"`
	Target          engine.ResourceRef `json:"target"`
	PatchType       engine.PatchType   `json:"patchType,omitempty"`
	AppliedPatch    string             `json:"appliedPatch,omitempty"`
	PreApplyYAML    string             `json:"preApplyYAML,omitempty"`
	ResourceVersion string             `json:"resourceVersion,omitempty"`
	Model           string             `json:"model,omitempty"`
	Decision        string             `json:"decision"` // proposed | applied | denied | rollback | tool-read
	Approved        bool               `json:"approved"`
	DryRunPassed    bool               `json:"dryRunPassed"`
	Error           string             `json:"error,omitempty"`
}

// AuditStore appends and retrieves AuditRecord entries from a local JSONL file.
type AuditStore struct {
	mu   sync.Mutex
	path string
}

// NewAuditStore creates an AuditStore backed by path.
func NewAuditStore(path string) *AuditStore {
	return &AuditStore{path: path}
}

// DefaultAuditPath returns $XDG_STATE_HOME/kais/audit.jsonl (falling back to ~/.local/state/kais/audit.jsonl).
func DefaultAuditPath() string {
	if base := os.Getenv("XDG_STATE_HOME"); base != "" {
		return filepath.Join(base, "kais", "audit.jsonl")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".kais-audit.jsonl")
	}
	return filepath.Join(home, ".local", "state", "kais", "audit.jsonl")
}

// Path returns the backing JSONL file path.
func (s *AuditStore) Path() string {
	return s.path
}

// Append writes one JSONL record atomically under a mutex with 0600 permissions.
func (s *AuditStore) Append(rec AuditRecord) error {
	if s == nil || s.path == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if rec.APIVersion == "" {
		rec.APIVersion = AuditAPIVersion
	}
	if rec.Timestamp.IsZero() {
		rec.Timestamp = time.Now().UTC()
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return fmt.Errorf("create audit directory: %w", err)
	}
	f, err := os.OpenFile(s.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open audit file: %w", err)
	}
	defer func() { _ = f.Close() }()

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(rec); err != nil {
		return fmt.Errorf("marshal audit record: %w", err)
	}
	if _, err := f.Write(buf.Bytes()); err != nil {
		return fmt.Errorf("write audit record: %w", err)
	}
	return nil
}

// List reads all AuditRecord lines persisted in the JSONL store, failing closed
// on any malformed line or scanner error without echoing raw line bytes.
func (s *AuditStore) List() ([]AuditRecord, error) {
	records, warnings, err := s.ListWithWarnings()
	if err != nil {
		return nil, err
	}
	if len(warnings) > 0 {
		return nil, fmt.Errorf("audit log contains %d corrupt record(s): %s", len(warnings), warnings[0])
	}
	return records, nil
}

// ListWithWarnings reads all valid AuditRecord entries from the JSONL store, skipping
// corrupt JSONL lines while recording sanitized 1-based line-number warnings (never
// echoing raw line content). I/O and 4 MiB scanner errors still return an error.
func (s *AuditStore) ListWithWarnings() ([]AuditRecord, []string, error) {
	if s == nil || s.path == "" {
		return nil, nil, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	f, err := os.Open(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("open audit file: %w", err)
	}
	defer func() { _ = f.Close() }()

	var (
		records  []AuditRecord
		warnings []string
		lineNum  int
	)
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		lineNum++
		text := strings.TrimSpace(scanner.Text())
		if text == "" {
			continue
		}
		var rec AuditRecord
		if err := json.Unmarshal([]byte(text), &rec); err != nil {
			warnings = append(warnings, fmt.Sprintf("skipped corrupt audit.jsonl line %d", lineNum))
			continue
		}
		records = append(records, rec)
	}
	if err := scanner.Err(); err != nil {
		return nil, warnings, fmt.Errorf("scan audit file: %w", err)
	}
	return records, warnings, nil
}

// FindByID returns the matching AuditRecord or an error when empty, corrupt, or missing.
func (s *AuditStore) FindByID(id string) (*AuditRecord, error) {
	trimmed := strings.TrimSpace(id)
	if trimmed == "" {
		return nil, errors.New("audit ID must not be empty")
	}
	records, err := s.List()
	if err != nil {
		return nil, err
	}
	for i := len(records) - 1; i >= 0; i-- {
		if records[i].ID == trimmed {
			rec := records[i]
			return &rec, nil
		}
	}
	return nil, fmt.Errorf("audit record %q not found", trimmed)
}
