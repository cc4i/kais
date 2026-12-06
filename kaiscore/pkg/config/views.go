package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// MaxViewsFileBytes caps loaded and persisted views.yaml files at 64 KiB.
const MaxViewsFileBytes = 64 << 10

// ViewSetting defines custom column visibility/order and default sorting for one resource view.
type ViewSetting struct {
	Columns    []string `yaml:"columns,omitempty" json:"columns,omitempty"`
	SortColumn string   `yaml:"sortColumn,omitempty" json:"sortColumn,omitempty"`
}

// ViewsConfig holds per-view (or per-view@namespace) table preferences in views.yaml.
type ViewsConfig struct {
	Views map[string]ViewSetting `yaml:"views" json:"views"`
}

// Clone returns a deep copy of ViewsConfig safe for isolated mutation.
func (c *ViewsConfig) Clone() *ViewsConfig {
	if c == nil {
		return nil
	}
	out := &ViewsConfig{
		Views: make(map[string]ViewSetting, len(c.Views)),
	}
	for k, v := range c.Views {
		out.Views[k] = ViewSetting{
			Columns:    slices.Clone(v.Columns),
			SortColumn: v.SortColumn,
		}
	}
	return out
}

// LoadViews strictly loads, validates, and parses a kais views.yaml file.
func LoadViews(path string) (*ViewsConfig, []string, error) {
	return loadViewsWithOptions(path, true)
}

func loadViewsWithOptions(path string, strict bool) (*ViewsConfig, []string, error) {
	f, err := os.Open(path) //nolint:gosec // views.yaml path resolves under kais or legacy k9s config directory
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, MaxViewsFileBytes+1))
	if err != nil {
		return nil, nil, err
	}
	if len(data) > MaxViewsFileBytes {
		return nil, nil, fmt.Errorf("views file exceeds %d byte limit", MaxViewsFileBytes)
	}

	var parsed ViewsConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(strict)
	if err := dec.Decode(&parsed); err != nil {
		if errors.Is(err, io.EOF) {
			parsed.Views = make(map[string]ViewSetting)
			return &parsed, nil, nil
		}
		return nil, nil, fmt.Errorf("decode views YAML: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, nil, errors.New("views YAML contains unexpected trailing YAML document")
	}
	if parsed.Views == nil {
		parsed.Views = make(map[string]ViewSetting)
	}

	var warnings []string
	if !strict {
		cleaned := make(map[string]ViewSetting, len(parsed.Views))
		for rawKey, setting := range parsed.Views {
			if hasRegexNamespacePattern(rawKey) {
				warnings = append(warnings, fmt.Sprintf("skipped k9s regex views key %q (only exact <gvr>@<ns> supported)", sanitizeViewWarning(rawKey)))
				continue
			}
			single := &ViewsConfig{Views: map[string]ViewSetting{rawKey: setting}}
			if vErr := ValidateViewsConfig(single); vErr != nil {
				warnings = append(warnings, fmt.Sprintf("skipped k9s view %q: %s", sanitizeViewWarning(rawKey), sanitizeViewWarning(vErr.Error())))
				continue
			}
			cleaned[rawKey] = ViewSetting{
				Columns:    slices.Clone(setting.Columns),
				SortColumn: strings.TrimSpace(setting.SortColumn),
			}
		}
		parsed.Views = cleaned
		return &parsed, warnings, nil
	}

	if err := ValidateViewsConfig(&parsed); err != nil {
		return nil, warnings, err
	}
	return &parsed, warnings, nil
}

// ValidateViewsConfig validates view keys, column specifications, and Secret field allowlisting.
func ValidateViewsConfig(cfg *ViewsConfig) error {
	if cfg == nil {
		return nil
	}
	for rawKey, setting := range cfg.Views {
		trimmedKey := strings.TrimSpace(rawKey)
		if trimmedKey == "" {
			return errors.New("views map contains empty key")
		}
		baseKey, nsSuffix, hasNS := strings.Cut(trimmedKey, "@")
		if hasNS {
			if strings.TrimSpace(nsSuffix) == "" {
				return fmt.Errorf("view key %q has empty @namespace suffix", rawKey)
			}
			if hasRegexNamespacePattern(trimmedKey) {
				return fmt.Errorf("view key %q uses unsupported wildcard/regex namespace selector", rawKey)
			}
		}
		normBase := strings.ToLower(strings.TrimSpace(baseKey))
		if normBase == "" {
			return fmt.Errorf("view key %q has empty resource prefix", rawKey)
		}
		secretScope := isSecretViewKey(normBase)
		wildcardScope := normBase == "*"

		for _, rawCol := range setting.Columns {
			col := strings.TrimSpace(rawCol)
			if col == "" {
				return fmt.Errorf("view %q contains empty column name", rawKey)
			}
			if !strings.Contains(col, ":") {
				continue
			}
			_, path, err := engine.ParseCustomColumnSpec(col)
			if err != nil {
				return fmt.Errorf("view %q invalid custom column %q: %w", rawKey, sanitizeViewWarning(col), err)
			}
			if (secretScope || wildcardScope) && !engine.IsAllowedSecretPath(path) {
				return fmt.Errorf("view %q column %q blocked by Secret field allowlist", rawKey, sanitizeViewWarning(col))
			}
		}
	}
	return nil
}

// LoadEffectiveViews loads kais <ConfigDir>/views.yaml strictly and optional read-only k9s views.yaml permissively.
// Invalid or oversized files degrade gracefully with scrubbed warnings instead of aborting startup.
func LoadEffectiveViews(cfg *Config) (kaisViews, k9sViews *ViewsConfig, warnings []string) {
	if cfg == nil {
		return nil, nil, nil
	}
	cfgDir := strings.TrimSpace(cfg.ConfigDir)
	if cfgDir == "" {
		cfgDir = DefaultConfigDir()
	}
	if cfgDir != "" {
		kaisPath := filepath.Join(cfgDir, "views.yaml")
		kv, kWarns, err := loadViewsWithOptions(kaisPath, true)
		warnings = append(warnings, kWarns...)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf("ignored kais views.yaml: %s", sanitizeViewWarning(err.Error())))
		} else if err == nil {
			kaisViews = kv
		}
	}

	if k9sPath := strings.TrimSpace(cfg.Fallback.ViewsFile); k9sPath != "" && cfg.K9sFallback.Enabled {
		legacy, lWarns, err := loadViewsWithOptions(k9sPath, false)
		warnings = append(warnings, lWarns...)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			warnings = append(warnings, fmt.Sprintf("ignored legacy k9s views.yaml: %s", sanitizeViewWarning(err.Error())))
		} else if err == nil {
			k9sViews = legacy
		}
	}
	return kaisViews, k9sViews, warnings
}

// SaveViewsAtomic validates cfg and writes it atomically (0700 dir, 0600 file) to <configDir>/views.yaml.
func SaveViewsAtomic(configDir string, cfg *ViewsConfig) error {
	if err := ValidateViewsConfig(cfg); err != nil {
		return err
	}
	dir := strings.TrimSpace(configDir)
	if dir == "" {
		dir = DefaultConfigDir()
	}
	if dir == "" {
		return errors.New("cannot resolve kais configuration directory")
	}
	payload := cfg
	if payload == nil {
		payload = &ViewsConfig{Views: map[string]ViewSetting{}}
	}
	if payload.Views == nil {
		payload = &ViewsConfig{Views: map[string]ViewSetting{}}
	}
	data, err := yaml.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal views.yaml: %w", err)
	}
	if len(data) > MaxViewsFileBytes {
		return fmt.Errorf("views.yaml exceeds %d byte limit", MaxViewsFileBytes)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}

	tmp, err := os.CreateTemp(dir, ".views-*.yaml.tmp")
	if err != nil {
		return fmt.Errorf("create temp views.yaml: %w", err)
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
		return fmt.Errorf("chmod temp views.yaml: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp views.yaml: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp views.yaml: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp views.yaml: %w", err)
	}
	target := filepath.Join(dir, "views.yaml")
	if err := os.Rename(tmpName, target); err != nil {
		return fmt.Errorf("rename temp views.yaml: %w", err)
	}
	cleanup = false
	return nil
}

// ResolveViewSetting selects effective view settings using precedence:
// kais@namespace > kais > k9s@namespace > k9s.
func ResolveViewSetting(gvrKey, namespace string, kaisViews, k9sViews *ViewsConfig) (ViewSetting, bool) {
	candidates := viewKeyCandidates(gvrKey)
	ns := strings.TrimSpace(namespace)

	lookup := func(cfg *ViewsConfig) (ViewSetting, bool) {
		if cfg == nil || len(cfg.Views) == 0 {
			return ViewSetting{}, false
		}
		if ns != "" {
			for _, cand := range candidates {
				if s, ok := cfg.Views[cand+"@"+ns]; ok {
					return cloneViewSetting(s), true
				}
			}
		}
		for _, cand := range candidates {
			if s, ok := cfg.Views[cand]; ok {
				return cloneViewSetting(s), true
			}
		}
		return ViewSetting{}, false
	}

	if s, ok := lookup(kaisViews); ok {
		return s, true
	}
	if s, ok := lookup(k9sViews); ok {
		return s, true
	}
	return ViewSetting{}, false
}

// MergeViewSetting returns a cloned copy of base with key updated (or deleted if setting is empty).
func MergeViewSetting(base *ViewsConfig, key string, setting *ViewSetting) *ViewsConfig {
	out := base.Clone()
	if out == nil {
		out = &ViewsConfig{Views: make(map[string]ViewSetting)}
	}
	if out.Views == nil {
		out.Views = make(map[string]ViewSetting)
	}
	if setting == nil || (len(setting.Columns) == 0 && strings.TrimSpace(setting.SortColumn) == "") {
		delete(out.Views, key)
		return out
	}
	out.Views[key] = cloneViewSetting(*setting)
	return out
}

func cloneViewSetting(s ViewSetting) ViewSetting {
	return ViewSetting{
		Columns:    slices.Clone(s.Columns),
		SortColumn: strings.TrimSpace(s.SortColumn),
	}
}

func viewKeyCandidates(gvrKey string) []string {
	k := strings.TrimSpace(gvrKey)
	if k == "" {
		return nil
	}
	seen := make(map[string]bool)
	var out []string
	add := func(s string) {
		if s != "" && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	add(k)
	add(strings.ToLower(k))
	if strings.HasPrefix(strings.ToLower(k), "core/v1/") {
		add("v1/" + k[len("core/v1/"):])
	}
	if idx := strings.LastIndex(k, "/"); idx >= 0 && idx+1 < len(k) {
		add(k[idx+1:])
	} else if !strings.EqualFold(k, "audit") {
		add("v1/" + strings.ToLower(k))
	}
	return out
}

func hasRegexNamespacePattern(key string) bool {
	_, suffix, ok := strings.Cut(key, "@")
	if !ok {
		return false
	}
	return strings.ContainsAny(suffix, "*?[|(^$")
}

func isSecretViewKey(base string) bool {
	switch base {
	case "v1/secrets", "core/v1/secrets", "secrets", "secret", "sec":
		return true
	default:
		return false
	}
}

func sanitizeViewWarning(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.TrimSpace(s))
}
