package engine_test

import (
	"testing"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestPolicyModeValid(t *testing.T) {
	t.Parallel()

	cases := []struct {
		mode engine.PolicyMode
		want bool
	}{
		{engine.PolicyObserve, true},
		{engine.PolicyPropose, true},
		{engine.PolicyAutoSafe, true},
		{"", false},
		{"write-all", false},
		{"OBSERVE", false},
	}

	for _, tc := range cases {
		if got := tc.mode.Valid(); got != tc.want {
			t.Errorf("PolicyMode(%q).Valid() = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

func TestRedactionModeValid(t *testing.T) {
	t.Parallel()

	cases := []struct {
		mode engine.RedactionMode
		want bool
	}{
		{engine.RedactionSafeProjection, true},
		{engine.RedactionDeepScrubbed, true},
		{"", false},
		{"none", false},
	}

	for _, tc := range cases {
		if got := tc.mode.Valid(); got != tc.want {
			t.Errorf("RedactionMode(%q).Valid() = %v, want %v", tc.mode, got, tc.want)
		}
	}
}

func TestRoutingTierValid(t *testing.T) {
	t.Parallel()

	cases := []struct {
		tier engine.RoutingTier
		want bool
	}{
		{engine.TierLocalFast, true},
		{engine.TierSystem1Fast, true},
		{engine.TierSystem2Deep, true},
		{"", false},
		{"system3", false},
	}

	for _, tc := range cases {
		if got := tc.tier.Valid(); got != tc.want {
			t.Errorf("RoutingTier(%q).Valid() = %v, want %v", tc.tier, got, tc.want)
		}
	}
}

func TestViewKindValid(t *testing.T) {
	t.Parallel()

	cases := []struct {
		kind engine.ViewKind
		want bool
	}{
		{engine.ViewDynamicTable, true},
		{engine.ViewPerformanceCanvas, true},
		{engine.ViewTopologyGraph, true},
		{engine.ViewLogAnomaly, true},
		{engine.ViewDiffConfirmation, true},
		{"", false},
		{"raw-html", false},
	}

	for _, tc := range cases {
		if got := tc.kind.Valid(); got != tc.want {
			t.Errorf("ViewKind(%q).Valid() = %v, want %v", tc.kind, got, tc.want)
		}
	}
}

func TestResourceRefFQNAndGVR(t *testing.T) {
	t.Parallel()

	namespaced := engine.ResourceRef{
		Group:     "apps",
		Version:   "v1",
		Resource:  "deployments",
		Namespace: "payments",
		Name:      "payments-api",
	}
	if got, want := namespaced.FQN(), "payments/payments-api"; got != want {
		t.Errorf("namespaced.FQN() = %q, want %q", got, want)
	}
	if got, want := namespaced.GVRString(), "apps/v1/deployments"; got != want {
		t.Errorf("namespaced.GVRString() = %q, want %q", got, want)
	}

	clusterScoped := engine.ResourceRef{
		Version:  "v1",
		Resource: "nodes",
		Name:     "worker-03",
	}
	if got, want := clusterScoped.FQN(), "worker-03"; got != want {
		t.Errorf("clusterScoped.FQN() = %q, want %q", got, want)
	}
	if got, want := clusterScoped.GVRString(), "v1/nodes"; got != want {
		t.Errorf("clusterScoped.GVRString() = %q, want %q", got, want)
	}
}

func TestActionChipValidate(t *testing.T) {
	t.Parallel()

	valid := engine.ActionChip{
		Hotkey:  "1",
		Label:   "Open PerfCanvas",
		Command: "analyze payments-api performance",
		Tier:    engine.TierSystem1Fast,
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid.Validate() unexpected error: %v", err)
	}

	invalidCases := []struct {
		name string
		chip engine.ActionChip
	}{
		{"missing label", engine.ActionChip{Hotkey: "1", Command: ":po", Tier: engine.TierLocalFast}},
		{"missing command", engine.ActionChip{Hotkey: "1", Label: "Pods", Tier: engine.TierLocalFast}},
		{"invalid tier", engine.ActionChip{Hotkey: "1", Label: "Pods", Command: ":po", Tier: "unknown"}},
	}

	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := tc.chip.Validate(); err == nil {
				t.Errorf("Validate() = nil, want error for %s", tc.name)
			}
		})
	}
}

func TestValidProvider(t *testing.T) {
	t.Parallel()

	for _, p := range []string{
		engine.ProviderGeminiDecision,
		engine.ProviderGemini,
		engine.ProviderAnthropic,
		engine.ProviderOpenAICompat,
		engine.ProviderVertex,
	} {
		if !engine.ValidProvider(p) {
			t.Errorf("ValidProvider(%q) = false, want true", p)
		}
	}
	if engine.ValidProvider("unknown-provider") {
		t.Errorf("ValidProvider(%q) = true, want false", "unknown-provider")
	}
}
