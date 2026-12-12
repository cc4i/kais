// Package engine defines pure-domain types and contracts for kaiscore with zero
// dependencies on TUI frameworks, Kubernetes client libraries, or AI SDKs.
package engine

import (
	"errors"
	"fmt"
	"strings"
)

// PolicyMode defines the cluster mutation guardrail for a context.
type PolicyMode string

// Policy modes enforcing read-only vs. guarded mutation execution.
const (
	PolicyObserve  PolicyMode = "observe"
	PolicyPropose  PolicyMode = "propose"
	PolicyAutoSafe PolicyMode = "auto-safe"
)

// Valid reports whether m is a recognized PolicyMode.
func (m PolicyMode) Valid() bool {
	switch m {
	case PolicyObserve, PolicyPropose, PolicyAutoSafe:
		return true
	default:
		return false
	}
}

// RedactionMode defines how cluster objects are projected before model egress.
type RedactionMode string

// Redaction modes controlling object projection before model egress.
const (
	RedactionSafeProjection RedactionMode = "safe-projection"
	RedactionDeepScrubbed   RedactionMode = "deep-scrubbed"
)

// Valid reports whether m is a recognized RedactionMode.
func (m RedactionMode) Valid() bool {
	switch m {
	case RedactionSafeProjection, RedactionDeepScrubbed:
		return true
	default:
		return false
	}
}

// RoutingTier identifies which tier of the centralized orchestrator handles an action.
type RoutingTier string

// Orchestrator routing tiers ordered from local deterministic to deep analysis.
const (
	TierLocalFast   RoutingTier = "tier0-local"
	TierSystem1Fast RoutingTier = "system1-fast"
	TierSystem2Deep RoutingTier = "system2-deep"
)

// Valid reports whether t is a recognized RoutingTier.
func (t RoutingTier) Valid() bool {
	switch t {
	case TierLocalFast, TierSystem1Fast, TierSystem2Deep:
		return true
	default:
		return false
	}
}

// ViewKind identifies a typed generative terminal view emitted by the orchestrator.
type ViewKind string

// Supported generative view kinds emitted by the orchestrator.
const (
	ViewDynamicTable      ViewKind = "dynamic-table"
	ViewPerformanceCanvas ViewKind = "performance-canvas"
	ViewTopologyGraph     ViewKind = "topology-graph"
	ViewLogAnomaly        ViewKind = "log-anomaly"
	ViewDiffConfirmation  ViewKind = "diff-confirmation"
)

// Valid reports whether k is a recognized ViewKind.
func (k ViewKind) Valid() bool {
	switch k {
	case ViewDynamicTable,
		ViewPerformanceCanvas,
		ViewTopologyGraph,
		ViewLogAnomaly,
		ViewDiffConfirmation:
		return true
	default:
		return false
	}
}

// ViewSubMode provides an explicit, typed semantic discriminator for every ViewSpec
// so TUI and CLI renderers never sniff column headers or English title prefixes.
type ViewSubMode string

// Supported semantic sub-modes attached to typed ViewSpecs.
const (
	ViewSubModeUnspecified     ViewSubMode = ""
	ViewSubModeResourceList    ViewSubMode = "resource-list"
	ViewSubModeContextList     ViewSubMode = "context-list"
	ViewSubModeModelList       ViewSubMode = "model-list"
	ViewSubModePolicyList      ViewSubMode = "policy-list"
	ViewSubModeSkillList       ViewSubMode = "skill-list"
	ViewSubModeSessionList     ViewSubMode = "session-list"
	ViewSubModeDetailYAML      ViewSubMode = "detail-yaml"
	ViewSubModeDescribe        ViewSubMode = "describe"
	ViewSubModeHealth          ViewSubMode = "health"
	ViewSubModeUpgradeCheck    ViewSubMode = "upgrade-check"
	ViewSubModeAudit           ViewSubMode = "audit"
	ViewSubModeFlows           ViewSubMode = "flows"
	ViewSubModeDashSRE         ViewSubMode = "dash-sre"
	ViewSubModeDashCompute     ViewSubMode = "dash-compute"
	ViewSubModeDashTopo        ViewSubMode = "dash-topo"
	ViewSubModeDashNet         ViewSubMode = "dash-net"
	ViewSubModeDashAccel       ViewSubMode = "dash-accel"
	ViewSubModeAccelList       ViewSubMode = "accel-list"
	ViewSubModeGPUList         ViewSubMode = "gpu-list"
	ViewSubModeTPUList         ViewSubMode = "tpu-list"
	ViewSubModeBlastRadius     ViewSubMode = "blast-radius"
	ViewSubModePerf            ViewSubMode = "perf"
	ViewSubModeLogAnomaly      ViewSubMode = "log-anomaly"
	ViewSubModeDiffConfirm     ViewSubMode = "diff-confirm"
	ViewSubModeDiagnose        ViewSubMode = "diagnose"
	ViewSubModeAIResponse      ViewSubMode = "ai-response"
	ViewSubModeContainerList   ViewSubMode = "container-list"
	ViewSubModeHelmList        ViewSubMode = "helm-list"
	ViewSubModeHelmHistory     ViewSubMode = "helm-history"
	ViewSubModePortForwardList ViewSubMode = "port-forward-list"
)

// Valid reports whether s is empty (legacy untyped backward compatibility) or a known ViewSubMode.
func (s ViewSubMode) Valid() bool {
	switch s {
	case ViewSubModeUnspecified,
		ViewSubModeResourceList,
		ViewSubModeContextList,
		ViewSubModeModelList,
		ViewSubModePolicyList,
		ViewSubModeSkillList,
		ViewSubModeSessionList,
		ViewSubModeDetailYAML,
		ViewSubModeDescribe,
		ViewSubModeHealth,
		ViewSubModeUpgradeCheck,
		ViewSubModeAudit,
		ViewSubModeFlows,
		ViewSubModeDashSRE,
		ViewSubModeDashCompute,
		ViewSubModeDashTopo,
		ViewSubModeDashNet,
		ViewSubModeDashAccel,
		ViewSubModeAccelList,
		ViewSubModeGPUList,
		ViewSubModeTPUList,
		ViewSubModeBlastRadius,
		ViewSubModePerf,
		ViewSubModeLogAnomaly,
		ViewSubModeDiffConfirm,
		ViewSubModeDiagnose,
		ViewSubModeAIResponse,
		ViewSubModeContainerList,
		ViewSubModeHelmList,
		ViewSubModeHelmHistory,
		ViewSubModePortForwardList:
		return true
	default:
		return false
	}
}

// IsLiveDash reports whether s identifies one of the five 5s auto-refresh :dash cockpits.
func (s ViewSubMode) IsLiveDash() bool {
	switch s {
	case ViewSubModeDashSRE, ViewSubModeDashCompute, ViewSubModeDashTopo, ViewSubModeDashNet, ViewSubModeDashAccel:
		return true
	default:
		return false
	}
}

// ActionChip represents a hotkey-accessible next-step guidance action rendered by the TUI.
type ActionChip struct {
	Hotkey  string      `json:"hotkey" yaml:"hotkey"`
	Label   string      `json:"label" yaml:"label"`
	Command string      `json:"command" yaml:"command"`
	Tier    RoutingTier `json:"tier" yaml:"tier"`
}

// ChipCommandDeepRCASelected is a live-target Deep RCA chip command expanded at click time against
// the currently selected resource (Action.Target or WorkspaceState.ActiveResource).
const ChipCommandDeepRCASelected = "Explain issues for selected resource"

// ExpandSelectedTargetCommand rewrites ChipCommandDeepRCASelected into a concrete query for target
// ("Explain issues for <resource>/<namespace>/<name>"); any other command is returned unchanged.
func ExpandSelectedTargetCommand(cmd string, target *ResourceRef) string {
	if strings.TrimSpace(cmd) != ChipCommandDeepRCASelected || target == nil || strings.TrimSpace(target.Name) == "" {
		return cmd
	}
	id := target.FQN()
	if res := strings.TrimSpace(target.Resource); res != "" {
		id = res + "/" + id
	}
	return "Explain issues for " + id
}

// Validate checks that required fields on ActionChip are populated and valid.
func (c ActionChip) Validate() error {
	if strings.TrimSpace(c.Label) == "" {
		return errors.New("action chip label must not be empty")
	}
	if strings.TrimSpace(c.Command) == "" {
		return errors.New("action chip command must not be empty")
	}
	if !c.Tier.Valid() {
		return fmt.Errorf("invalid action chip routing tier %q", c.Tier)
	}
	return nil
}

// ResourceRef uniquely identifies a Kubernetes resource without importing k8s.io types.
type ResourceRef struct {
	Group     string `json:"group,omitempty" yaml:"group,omitempty"`
	Version   string `json:"version" yaml:"version"`
	Resource  string `json:"resource" yaml:"resource"`
	Namespace string `json:"namespace,omitempty" yaml:"namespace,omitempty"`
	Name      string `json:"name" yaml:"name"`
}

// FQN returns "namespace/name" for namespaced resources or "name" for cluster-scoped resources.
func (r ResourceRef) FQN() string {
	if r.Namespace == "" {
		return r.Name
	}
	return r.Namespace + "/" + r.Name
}

// GVRString returns "group/version/resource" or "version/resource" for core API resources.
func (r ResourceRef) GVRString() string {
	if r.Group == "" {
		return r.Version + "/" + r.Resource
	}
	return r.Group + "/" + r.Version + "/" + r.Resource
}

// Supported model provider identifiers configured in kais.yaml.
const (
	ProviderGeminiDecision = "gemini-decision"
	ProviderGemini         = "gemini"
	ProviderAnthropic      = "anthropic"
	ProviderOpenAICompat   = "openai-compat"
	ProviderVertex         = "vertex"
)

// ValidProvider reports whether provider is a supported kais.yaml AI provider.
func ValidProvider(provider string) bool {
	switch provider {
	case ProviderGeminiDecision, ProviderGemini, ProviderAnthropic, ProviderOpenAICompat, ProviderVertex:
		return true
	default:
		return false
	}
}

// ModelProfile configures a named System 1 or System 2 AI model endpoint.
type ModelProfile struct {
	Name            string `json:"name" yaml:"name"`
	Provider        string `json:"provider" yaml:"provider"` // gemini-decision | gemini | anthropic | openai-compat | vertex
	Model           string `json:"model" yaml:"model"`
	BaseURL         string `json:"baseURL,omitempty" yaml:"baseURL,omitempty"`
	APIKeyEnv       string `json:"apiKeyEnv,omitempty" yaml:"apiKeyEnv,omitempty"`
	Project         string `json:"project,omitempty" yaml:"project,omitempty"`
	Location        string `json:"location,omitempty" yaml:"location,omitempty"`
	FallbackProfile string `json:"fallbackProfile,omitempty" yaml:"fallbackProfile,omitempty"`
}
