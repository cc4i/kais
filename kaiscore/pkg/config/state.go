package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// StateFileName is the kais TUI session-state file stored next to kais.yaml.
const StateFileName = "state.yaml"

// MaxStateFileBytes caps state.yaml reads and writes.
const MaxStateFileBytes = 64 * 1024

// StateNamespaceAll is the persisted marker for "all namespaces".
const StateNamespaceAll = "all"

const stateVersion = 1

var (
	reStateView = regexp.MustCompile(`^:[a-z0-9][a-z0-9.-]{0,62}( (sre|compute|topo|net|accel))?$`)
	reStateName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/+-]{0,252}$`)
)

// ContextState is the per-kube-context slice of SessionState.
type ContextState struct {
	Policy    engine.PolicyMode `yaml:"policy,omitempty"`
	Namespace string            `yaml:"namespace,omitempty"`
	View      string            `yaml:"view,omitempty"`
}

// SessionState is the persisted kais TUI session (restored on the next launch).
type SessionState struct {
	Version        int                     `yaml:"version"`
	LastContext    string                  `yaml:"lastContext,omitempty"`
	KopilotProfile string                  `yaml:"kopilotProfile,omitempty"`
	RouterProfile  string                  `yaml:"routerProfile,omitempty"`
	Contexts       map[string]ContextState `yaml:"contexts,omitempty"`
}

// nonPersistableVerbs are mutating, interactive, target-bound, or workspace-control verbs that are
// never restored as a startup view.
var nonPersistableVerbs = map[string]bool{
	"exec": true, "attach": true, "debug": true, "scale": true, "delete": true, "restart": true,
	"rollout": true, "drain": true, "cordon": true, "uncordon": true, "trigger": true, "undo": true,
	"logs": true, "describe": true, "yaml": true, "diagnose": true, "perf": true, "topo": true, "graph": true,
	"drill": true, "containers": true, "pf": true, "port-forward": true, "policy": true, "mode": true,
	"model": true, "models": true, "router": true, "connect": true, "setup": true, "ctx": true, "context": true, "contexts": true,
	"ns": true, "namespace": true, "namespaces": true, "sessions": true, "session": true, "skills": true,
	"new": true, "clear": true, "q": true, "quit": true, "help": true,
}

// IsPersistableView reports whether view is a bare Tier-0 list/cockpit verb safe to restore.
func IsPersistableView(view string) bool {
	v := strings.TrimSpace(view)
	if !reStateView.MatchString(v) {
		return false
	}
	verb := strings.TrimPrefix(strings.Fields(v)[0], ":")
	return !nonPersistableVerbs[verb]
}

func validStateName(s string) bool {
	return reStateName.MatchString(s)
}

// sanitize drops invalid entries, returning one warning per dropped value.
func (s *SessionState) sanitize() []string {
	var warns []string
	drop := func(field, val string) {
		warns = append(warns, fmt.Sprintf("state.yaml: ignored invalid %s %q", field, truncateStateValue(val)))
	}
	if s.LastContext != "" && !validStateName(s.LastContext) {
		drop("lastContext", s.LastContext)
		s.LastContext = ""
	}
	if s.KopilotProfile != "" && !validStateName(s.KopilotProfile) {
		drop("kopilotProfile", s.KopilotProfile)
		s.KopilotProfile = ""
	}
	if s.RouterProfile != "" && !validStateName(s.RouterProfile) {
		drop("routerProfile", s.RouterProfile)
		s.RouterProfile = ""
	}
	clean := make(map[string]ContextState, len(s.Contexts))
	for name, cs := range s.Contexts {
		if !validStateName(name) {
			drop("context", name)
			continue
		}
		if cs.Policy != "" && cs.Policy != engine.PolicyObserve && cs.Policy != engine.PolicyPropose {
			drop("policy", string(cs.Policy))
			cs.Policy = ""
		}
		if cs.Namespace != "" && cs.Namespace != StateNamespaceAll && !reDNSLabel.MatchString(cs.Namespace) {
			drop("namespace", cs.Namespace)
			cs.Namespace = ""
		}
		if cs.View != "" && !IsPersistableView(cs.View) {
			drop("view", cs.View)
			cs.View = ""
		}
		if cs != (ContextState{}) {
			clean[name] = cs
		}
	}
	s.Contexts = clean
	return warns
}

var reDNSLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func truncateStateValue(v string) string {
	if len(v) > 64 {
		return v[:64] + "..."
	}
	return v
}

// StateStore loads and atomically persists SessionState under a config directory.
// A nil *StateStore is valid and every method is a no-op.
type StateStore struct {
	mu    sync.Mutex
	dir   string
	state SessionState
}

// LoadStateStore reads <dir>/state.yaml (missing file -> empty state). Invalid content never fails
// startup: it yields an empty or partially-sanitized state plus warnings.
func LoadStateStore(dir string) (*StateStore, []string) {
	d := strings.TrimSpace(dir)
	if d == "" {
		d = DefaultConfigDir()
	}
	st := &StateStore{dir: d, state: SessionState{Version: stateVersion}}
	if d == "" {
		return st, []string{"state.yaml: cannot resolve kais configuration directory; session state disabled"}
	}
	path := filepath.Join(d, StateFileName)
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err != nil {
		return st, []string{fmt.Sprintf("state.yaml: %v", err)}
	}
	if !fi.Mode().IsRegular() {
		return st, []string{"state.yaml: ignored (not a regular file)"}
	}
	if fi.Size() > MaxStateFileBytes {
		return st, []string{fmt.Sprintf("state.yaml: ignored (exceeds %d bytes)", MaxStateFileBytes)}
	}
	data, err := os.ReadFile(path) //nolint:gosec // path is <configDir>/state.yaml, Lstat-checked as a regular file above
	if err != nil {
		return st, []string{fmt.Sprintf("state.yaml: %v", err)}
	}
	var loaded SessionState
	if err := yaml.Unmarshal(data, &loaded); err != nil {
		return st, []string{"state.yaml: ignored (invalid YAML)"}
	}
	warns := loaded.sanitize()
	loaded.Version = stateVersion
	st.state = loaded
	return st, warns
}

// Snapshot returns a deep copy of the current state.
func (s *StateStore) Snapshot() SessionState {
	if s == nil {
		return SessionState{Version: stateVersion}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cp := s.state
	cp.Contexts = make(map[string]ContextState, len(s.state.Contexts))
	for k, v := range s.state.Contexts {
		cp.Contexts[k] = v
	}
	return cp
}

// Context returns the persisted ContextState for name.
func (s *StateStore) Context(name string) ContextState {
	if s == nil {
		return ContextState{}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.Contexts[strings.TrimSpace(name)]
}

func (s *StateStore) update(mutate func(st *SessionState) bool) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.Contexts = make(map[string]ContextState, len(s.state.Contexts)+1)
	for k, v := range s.state.Contexts {
		next.Contexts[k] = v
	}
	if !mutate(&next) {
		return nil
	}
	if err := saveStateAtomic(s.dir, next); err != nil {
		return err
	}
	s.state = next
	return nil
}

func (s *StateStore) updateContext(ctxName string, mutate func(cs *ContextState) bool) error {
	name := strings.TrimSpace(ctxName)
	if !validStateName(name) {
		return nil
	}
	return s.update(func(st *SessionState) bool {
		cs := st.Contexts[name]
		if !mutate(&cs) {
			return false
		}
		st.Contexts[name] = cs
		return true
	})
}

// SetLastContext records the most recently selected kube context.
func (s *StateStore) SetLastContext(ctxName string) error {
	name := strings.TrimSpace(ctxName)
	if !validStateName(name) {
		return nil
	}
	return s.update(func(st *SessionState) bool {
		if st.LastContext == name {
			return false
		}
		st.LastContext = name
		return true
	})
}

// SetContextPolicy records observe/propose for ctxName; auto-safe is never persisted.
func (s *StateStore) SetContextPolicy(ctxName string, mode engine.PolicyMode) error {
	if mode != engine.PolicyObserve && mode != engine.PolicyPropose {
		return nil
	}
	return s.updateContext(ctxName, func(cs *ContextState) bool {
		if cs.Policy == mode {
			return false
		}
		cs.Policy = mode
		return true
	})
}

// SetContextNamespace records the active namespace for ctxName ("" = all namespaces).
func (s *StateStore) SetContextNamespace(ctxName, ns string) error {
	val := strings.TrimSpace(ns)
	if val == "" {
		val = StateNamespaceAll
	}
	if val != StateNamespaceAll && !reDNSLabel.MatchString(val) {
		return nil
	}
	return s.updateContext(ctxName, func(cs *ContextState) bool {
		if cs.Namespace == val {
			return false
		}
		cs.Namespace = val
		return true
	})
}

// SetContextView records a bare Tier-0 list/cockpit verb (see IsPersistableView) for ctxName.
func (s *StateStore) SetContextView(ctxName, view string) error {
	v := strings.TrimSpace(view)
	if !IsPersistableView(v) {
		return nil
	}
	return s.updateContext(ctxName, func(cs *ContextState) bool {
		if cs.View == v {
			return false
		}
		cs.View = v
		return true
	})
}

// SetKopilotProfile records the active System 2 profile name.
func (s *StateStore) SetKopilotProfile(profile string) error {
	p := strings.TrimSpace(profile)
	if !validStateName(p) {
		return nil
	}
	return s.update(func(st *SessionState) bool {
		if st.KopilotProfile == p {
			return false
		}
		st.KopilotProfile = p
		return true
	})
}

// SetRouterProfile records the active System 1 profile name (or "off").
func (s *StateStore) SetRouterProfile(profile string) error {
	p := strings.TrimSpace(profile)
	if !validStateName(p) {
		return nil
	}
	return s.update(func(st *SessionState) bool {
		if st.RouterProfile == p {
			return false
		}
		st.RouterProfile = p
		return true
	})
}

func saveStateAtomic(dir string, st SessionState) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("cannot resolve kais configuration directory")
	}
	st.Version = stateVersion
	if len(st.Contexts) == 0 {
		st.Contexts = nil
	}
	data, err := yaml.Marshal(st)
	if err != nil {
		return fmt.Errorf("marshal state.yaml: %w", err)
	}
	if len(data) > MaxStateFileBytes {
		return fmt.Errorf("state.yaml exceeds %d byte limit", MaxStateFileBytes)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	path := filepath.Join(dir, StateFileName)
	if fi, err := os.Lstat(path); err == nil && !fi.Mode().IsRegular() {
		return errors.New("refusing to overwrite state.yaml: not a regular file")
	}
	tmp, err := os.CreateTemp(dir, ".state-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("create temp state.yaml: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp state.yaml: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp state.yaml: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp state.yaml: %w", err)
	}
	if err := os.Rename(tmpName, path); err != nil {
		return fmt.Errorf("replace state.yaml: %w", err)
	}
	cleanup = false
	return nil
}

// ApplyPersistedConfig merges persisted per-context policies (all contexts) and Kopilot/router
// profiles into cfg in place before the PolicyGate and ModelManager are built. --readonly skips
// policy entirely; profiles missing from kais.yaml or bound to the wrong role are ignored.
func ApplyPersistedConfig(cfg *Config, st SessionState, readOnly bool) []string {
	if cfg == nil {
		return nil
	}
	var notices []string
	if !readOnly {
		for name, cs := range st.Contexts {
			if cs.Policy == "" {
				continue
			}
			if cfg.Policy.ContextOverrides == nil {
				cfg.Policy.ContextOverrides = make(map[string]engine.PolicyMode)
			}
			cfg.Policy.ContextOverrides[name] = cs.Policy
		}
	}
	if p := st.KopilotProfile; p != "" {
		if prof, ok := cfg.AI.Profiles[p]; ok && prof.Provider != engine.ProviderGeminiDecision {
			if cfg.AI.System2Profile != p {
				cfg.AI.System2Profile = p
				notices = append(notices, fmt.Sprintf("kopilot %s", p))
			}
		} else {
			notices = append(notices, fmt.Sprintf("ignored saved kopilot %q (not in kais.yaml)", p))
		}
	}
	if p := st.RouterProfile; p != "" {
		prof, ok := cfg.AI.Profiles[p]
		switch {
		case p == "off":
			if cfg.AI.System1Profile != "" {
				cfg.AI.System1Profile = ""
				notices = append(notices, "router off")
			}
		case ok && prof.Provider == engine.ProviderGeminiDecision:
			if cfg.AI.System1Profile != p {
				cfg.AI.System1Profile = p
				notices = append(notices, fmt.Sprintf("router %s", p))
			}
		default:
			notices = append(notices, fmt.Sprintf("ignored saved router %q (not in kais.yaml)", p))
		}
	}
	return notices
}

// RestoreOptions carries explicit startup flags that always win over persisted state.
type RestoreOptions struct {
	ReadOnly     bool
	ExplicitNS   bool
	ExplicitView bool
}

// RestoredWorkspace is the namespace/view to restore for the resolved startup context.
type RestoredWorkspace struct {
	Namespace string
	HasNS     bool
	View      string
	Notices   []string
}

// RestoreWorkspace resolves the saved namespace and view for ctxName; explicit flags always win.
func RestoreWorkspace(st SessionState, ctxName string, opts RestoreOptions) RestoredWorkspace {
	var out RestoredWorkspace
	cs, ok := st.Contexts[strings.TrimSpace(ctxName)]
	if !ok {
		return out
	}
	if !opts.ExplicitNS && cs.Namespace != "" {
		out.HasNS = true
		out.Namespace = cs.Namespace
		out.Notices = append(out.Notices, fmt.Sprintf("ns %s", cs.Namespace))
	}
	if !opts.ExplicitView && cs.View != "" {
		out.View = cs.View
		out.Notices = append(out.Notices, fmt.Sprintf("view %s", cs.View))
	}
	if !opts.ReadOnly && cs.Policy != "" {
		out.Notices = append(out.Notices, fmt.Sprintf("policy %s", cs.Policy))
	}
	return out
}
