// Package config loads, validates, and resolves kais.yaml (kais.io/v1alpha1)
// alongside read-only discovery of legacy k9s user assets.
package config

import (
	"fmt"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

// APIVersionV1Alpha1 is the canonical schema apiVersion for kais.yaml.
const APIVersionV1Alpha1 = "kais.io/v1alpha1"

// LoadOptions controls configuration paths and CLI security overrides.
type LoadOptions struct {
	ConfigDir    string // overrides KAIS_CONFIG_DIR / XDG_CONFIG_HOME/kais
	K9sConfigDir string // overrides K9S_CONFIG_DIR / XDG_CONFIG_HOME/k9s
	Airgapped    bool   // CLI --airgapped override (OR'd with file airgapped)
	ReadOnly     bool   // CLI --readonly override (forces PolicyObserve)
}

// PolicyConfig configures cluster write guardrails globally and per context.
type PolicyConfig struct {
	DefaultMode      engine.PolicyMode            `json:"defaultMode" yaml:"defaultMode"`
	ContextOverrides map[string]engine.PolicyMode `json:"contextOverrides,omitempty" yaml:"contextOverrides,omitempty"`
}

// ModeForContext returns the effective PolicyMode for contextName.
func (p PolicyConfig) ModeForContext(contextName string) engine.PolicyMode {
	if m, ok := p.ContextOverrides[contextName]; ok {
		return m
	}
	return p.DefaultMode
}

// RedactionConfig configures SafeProjection and custom redaction regexes.
type RedactionConfig struct {
	Mode             engine.RedactionMode `json:"mode" yaml:"mode"`
	AllowDeepContext bool                 `json:"allowDeepContext" yaml:"allowDeepContext"`
	CustomPatterns   []string             `json:"customPatterns,omitempty" yaml:"customPatterns,omitempty"`
}

// AIConfig configures System 1 decision routing, System 2 deep reasoning, and model profiles.
type AIConfig struct {
	DefaultProfile  string                         `json:"defaultProfile,omitempty" yaml:"defaultProfile,omitempty"`
	System1Profile  string                         `json:"system1Profile,omitempty" yaml:"system1Profile,omitempty"`
	System2Profile  string                         `json:"system2Profile,omitempty" yaml:"system2Profile,omitempty"`
	AsyncEnrichment bool                           `json:"asyncEnrichment" yaml:"asyncEnrichment"`
	Profiles        map[string]engine.ModelProfile `json:"profiles,omitempty" yaml:"profiles,omitempty"`
}

// K9sFallbackConfig controls read-only discovery of legacy ~/.config/k9s assets.
type K9sFallbackConfig struct {
	Enabled   bool   `json:"enabled" yaml:"enabled"`
	ConfigDir string `json:"configDir,omitempty" yaml:"configDir,omitempty"`
}

// FallbackPaths records existing readable paths discovered under a legacy k9s directory.
type FallbackPaths struct {
	K9sDir      string
	SkinsDir    string
	PluginsFile string
	AliasesFile string
	ViewsFile   string
	JumpsFile   string
}

// Config is the immutable, validated runtime configuration returned by Load.
type Config struct {
	APIVersion  string
	Airgapped   bool
	Policy      PolicyConfig
	Redaction   RedactionConfig
	AI          AIConfig
	K9sFallback K9sFallbackConfig
	Fallback    FallbackPaths
	SourceFile  string
}

// ValidationError reports a schema or semantic validation failure on kais.yaml.
type ValidationError struct {
	Field   string
	Message string
}

func (e *ValidationError) Error() string {
	if e.Field == "" {
		return fmt.Sprintf("kais.yaml validation error: %s", e.Message)
	}
	return fmt.Sprintf("kais.yaml validation error at %s: %s", e.Field, e.Message)
}

// AirgappedViolationError reports a model profile that violates --airgapped network boundaries.
type AirgappedViolationError struct {
	Profile  string
	Endpoint string
	Reason   string
}

func (e *AirgappedViolationError) Error() string {
	return fmt.Sprintf("airgapped violation in profile %q (endpoint %q): %s", e.Profile, e.Endpoint, e.Reason)
}
