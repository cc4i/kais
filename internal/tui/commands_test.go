package tui_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

func TestCommandPaletteGhostSGRThreeTokenModelArgsAndHistoryState(t *testing.T) {
	t.Parallel()

	specs := tui.CommandSpecs()
	if len(specs) < 20 {
		t.Fatalf("expected rich single CommandSpecs registry, got %d specs", len(specs))
	}
	verbSet := make(map[string]bool, len(specs))
	for _, sp := range specs {
		verbSet[sp.Verb] = true
		if sp.Usage == "" || sp.Summary == "" {
			t.Errorf("CommandSpec %q missing usage or summary", sp.Verb)
		}
	}
	for _, wantVerb := range []string{"po", "models", "model", "policy", "split", "mouse", "dash", "ctx", "ns", "topo"} {
		if !verbSet[wantVerb] {
			t.Errorf("CommandSpecs missing %q", wantVerb)
		}
	}

	cache := tui.PaletteCacheData{
		Contexts:        []string{"prod-gke", "staging-eks"},
		KopilotProfiles: []string{"gemini-fast", "local"},
		RouterProfiles:  []string{"router-gemini"},
		Namespaces:      []string{"all", "payments", "kube-system"},
		Targets:         []string{"svc/payments", "deploy/api"},
	}

	t.Run("prefix-first then fuzzy and prefix-only SGR ghost text", func(t *testing.T) {
		t.Parallel()

		moMatch := tui.MatchPalette("mo", 0, cache)
		if moMatch.Stage != 1 {
			t.Fatalf("Stage = %d, want 1", moMatch.Stage)
		}
		var got []string
		for _, c := range moMatch.Candidates {
			got = append(got, c.Text)
		}
		wantPrefix := []string{"models", "model", "mode", "mouse"}
		if len(got) < len(wantPrefix) || !slices.Equal(got[:len(wantPrefix)], wantPrefix) {
			t.Fatalf("MatchPalette(\"mo\") = %v, want prefix order %v", got, wantPrefix)
		}
		if moMatch.GhostSuffix != "dels" {
			t.Errorf("GhostSuffix for \"mo\" = %q, want \"dels\"", moMatch.GhostSuffix)
		}

		ghostRendered := tui.FormatGhostSuffix(moMatch.GhostSuffix, tui.DefaultTheme())
		if tui.StripNonSGR(ghostRendered) != ghostRendered {
			t.Errorf("FormatGhostSuffix contains non-SGR escape: %q", ghostRendered)
		}
		if !strings.Contains(ghostRendered, "\x1b[") || !strings.Contains(ghostRendered, "dels") {
			t.Errorf("expected dim SGR styling + ghost text, got %q", ghostRendered)
		}

		moNext := tui.MatchPalette("mo", 1, cache)
		if moNext.GhostSuffix != "del" {
			t.Errorf("GhostSuffix at cursor=1 for \"mo\" = %q, want \"del\"", moNext.GhostSuffix)
		}

		// Fuzzy non-prefix match ("mdl" -> "models"/"model") must NOT naively slice GhostSuffix.
		fuzzy := tui.MatchPalette("mdl", 0, cache)
		if len(fuzzy.Candidates) == 0 {
			t.Fatal("expected fuzzy subsequence matches for \"mdl\"")
		}
		if fuzzy.Candidates[0].Text != "models" && fuzzy.Candidates[0].Text != "model" {
			t.Errorf("unexpected top fuzzy match for \"mdl\": %q", fuzzy.Candidates[0].Text)
		}
		if fuzzy.GhostSuffix != "" {
			t.Errorf("fuzzy non-prefix match must have empty GhostSuffix, got %q", fuzzy.GhostSuffix)
		}

		// Accepting Stage-1 verb appends trailing space only for argument-taking verbs.
		accModels, ok := tui.AcceptCommandCompletion("mo", moMatch)
		if !ok || accModels != "models" {
			t.Errorf("accept \"models\" = (%q, %v), want (\"models\", true)", accModels, ok)
		}
		accModel, ok := tui.AcceptCommandCompletion("mo", moNext)
		if !ok || accModel != "model " {
			t.Errorf("accept \"model\" = (%q, %v), want (\"model \", true)", accModel, ok)
		}
	})

	t.Run("three-token model role filtering and Stage-2 cached args", func(t *testing.T) {
		t.Parallel()

		// ":model " -> kopilot, router, and Kopilot profiles ONLY (never "off", never Router profiles).
		m1 := tui.MatchPalette("model ", 0, cache)
		var c1 []string
		for _, c := range m1.Candidates {
			c1 = append(c1, c.Text)
		}
		for _, want := range []string{"kopilot", "router", "gemini-fast", "local"} {
			if !slices.Contains(c1, want) {
				t.Errorf(":model stage-2 missing %q in %v", want, c1)
			}
		}
		if slices.Contains(c1, "off") || slices.Contains(c1, "router-gemini") {
			t.Errorf(":model stage-2 must exclude 'off' and Router profiles, got %v", c1)
		}

		// Accepting "kopilot" -> "model kopilot " with trailing space.
		accKop, ok := tui.AcceptCommandCompletion("model ", m1)
		if !ok || accKop != "model kopilot " {
			t.Errorf("accepting first candidate on \":model \" = (%q, %v), want (\"model kopilot \", true)", accKop, ok)
		}

		// ":model kopilot " -> Kopilot profiles ONLY.
		mKop := tui.MatchPalette("model kopilot ", 0, cache)
		var cKop []string
		for _, c := range mKop.Candidates {
			cKop = append(cKop, c.Text)
		}
		if !slices.Equal(cKop, []string{"gemini-fast", "local"}) {
			t.Errorf(":model kopilot candidates = %v, want [gemini-fast local]", cKop)
		}
		mKopLocal := tui.MatchPalette("model kopilot lo", 0, cache)
		if mKopLocal.GhostSuffix != "cal" {
			t.Errorf(":model kopilot lo GhostSuffix = %q, want \"cal\"", mKopLocal.GhostSuffix)
		}
		accLocal, ok := tui.AcceptCommandCompletion("model kopilot lo", mKopLocal)
		if !ok || accLocal != "model kopilot local" {
			t.Errorf("accepting local = (%q, %v), want (\"model kopilot local\", true)", accLocal, ok)
		}

		// ":model router " -> Router profiles + "off" ONLY (never Kopilot profiles).
		mRtr := tui.MatchPalette("model router ", 0, cache)
		var cRtr []string
		for _, c := range mRtr.Candidates {
			cRtr = append(cRtr, c.Text)
		}
		if !slices.Contains(cRtr, "router-gemini") || !slices.Contains(cRtr, "off") {
			t.Errorf(":model router candidates missing router-gemini/off: %v", cRtr)
		}
		if slices.Contains(cRtr, "local") || slices.Contains(cRtr, "gemini-fast") {
			t.Errorf(":model router must not suggest Kopilot profiles: %v", cRtr)
		}

		// Verify other Stage-2 commands (:dash, :policy, :mode, :split, :mouse, :ctx, :ns, :topo).
		argExpectations := map[string][]string{
			"dash ":   {"sre", "compute", "topo", "net"},
			"policy ": {"observe", "propose", "auto-safe"},
			"mode ":   {"observe", "propose", "auto-safe"},
			"split ":  {"reset", "50", "62", "70", "75"},
			"mouse ":  {"on", "off"},
			"ctx ":    {"prod-gke", "staging-eks"},
			"ns ":     {"all", "payments", "kube-system"},
			"topo ":   {"svc/payments", "deploy/api"},
			"po -n ":  {"all", "payments", "kube-system"},
			"cols ":   {"reset", "save"},
			"sort ":   {"asc", "desc"},
		}
		for in, wants := range argExpectations {
			res := tui.MatchPalette(in, 0, cache)
			var texts []string
			for _, c := range res.Candidates {
				texts = append(texts, c.Text)
			}
			for _, w := range wants {
				if !slices.Contains(texts, w) {
					t.Errorf("MatchPalette(%q) = %v, missing %q", in, texts, w)
				}
			}
		}
	})

	t.Run("popup bounding and categorized Help Commands lines", func(t *testing.T) {
		t.Parallel()

		theme := tui.DefaultTheme()
		m := tui.MatchPalette("po", 0, cache)
		popup := tui.RenderCommandPalettePopup(m, theme, 40, 4)
		if len(popup) > 4 || len(popup) > 6 {
			t.Fatalf("popup exceeded maxRows bound (4): got %d lines", len(popup))
		}
		for i, line := range popup {
			if lipgloss.Width(line) > 40 {
				t.Errorf("popup line %d width %d > 40: %q", i, lipgloss.Width(line), line)
			}
		}

		helpLines := tui.RenderHelpCommands(theme, 40, 34)
		if len(helpLines) > 34 || len(helpLines) == 0 {
			t.Fatalf("RenderHelpCommands len = %d, want 1..34", len(helpLines))
		}
		joined := tui.SanitizeMultiline(strings.Join(helpLines, "\n"))
		for _, want := range []string{"Commands (:)", "models", "policy", "dash", "split", "mouse", "cols", "sort", "pvc", "netpol", "crd"} {
			if !strings.Contains(joined, want) {
				t.Errorf("RenderHelpCommands missing %q in:\n%s", want, joined)
			}
		}
	})

	t.Run("CommandHistory 50-cap and historyIdx state machine", func(t *testing.T) {
		t.Parallel()

		var h tui.CommandHistory
		if h.Idx() != -1 {
			t.Fatalf("initial Idx = %d, want -1", h.Idx())
		}

		// Record 55 distinct entries -> capped to 50 keeping most recent 50.
		for i := 1; i <= 55; i++ {
			h.Record(fmt.Sprintf(":cmd-%d", i))
		}
		if h.Len() != 50 {
			t.Fatalf("history Len = %d, want 50", h.Len())
		}
		// Consecutive duplicate ignored.
		h.Record("cmd-55")
		if h.Len() != 50 {
			t.Fatalf("duplicate Record grew history to %d", h.Len())
		}

		// Up with non-empty input when historyIdx == -1 does NOT activate history mode.
		if _, entered := h.StepUp(false); entered || h.Idx() != -1 {
			t.Fatalf("StepUp on non-empty input must not enter history (idx=%d)", h.Idx())
		}

		// Up on empty input activates history mode at newest entry (idx=49 -> "cmd-55").
		val, entered := h.StepUp(true)
		if !entered || val != "cmd-55" || h.Idx() != 49 {
			t.Fatalf("StepUp(empty) = (%q, %v, idx=%d), want (\"cmd-55\", true, 49)", val, entered, h.Idx())
		}
		val, ok := h.StepUp(false)
		if !ok || val != "cmd-54" || h.Idx() != 48 {
			t.Fatalf("second StepUp = (%q, %v, idx=%d), want (\"cmd-54\", true, 48)", val, ok, h.Idx())
		}

		// Down cycles newer and stepping past newest clears input & resets idx = -1.
		val, exited, handled := h.StepDown()
		if !handled || exited || val != "cmd-55" || h.Idx() != 49 {
			t.Fatalf("StepDown to newest = (%q, exited=%v, handled=%v, idx=%d)", val, exited, handled, h.Idx())
		}
		val, exited, handled = h.StepDown()
		if !handled || !exited || val != "" || h.Idx() != -1 {
			t.Fatalf("StepDown past newest = (%q, exited=%v, handled=%v, idx=%d), want (\"\", true, true, -1)", val, exited, handled, h.Idx())
		}

		// Character edit / completion / paste exits history immediately.
		h.StepUp(true)
		if h.Idx() != 49 {
			t.Fatalf("expected idx=49, got %d", h.Idx())
		}
		h.ResetBrowse()
		if h.Idx() != -1 {
			t.Fatalf("ResetBrowse left idx=%d, want -1", h.Idx())
		}
	})

	t.Run("Stage-1 completion covers new resources and cols/sort", func(t *testing.T) {
		t.Parallel()

		for _, verb := range []string{"pvc", "pv", "eps", "netpol", "crd", "cols", "sort"} {
			m := tui.MatchPalette(verb, 0, cache)
			if len(m.Candidates) == 0 || m.Candidates[0].Text != verb {
				t.Errorf("MatchPalette(%q) top candidate = %+v, want %q", verb, m.Candidates, verb)
			}
		}
	})
}

func TestRenderHelpCommandsGreedyWrapIncludesGatewayAPIVerbsUnder40x34(t *testing.T) {
	t.Parallel()

	specs := tui.CommandSpecs()
	resourceVerbs := make(map[string]tui.CommandSpec)
	for _, sp := range specs {
		if sp.Category == tui.CategoryResources {
			resourceVerbs[sp.Verb] = sp
		}
	}

	wantVerbs := []struct {
		verb  string
		alias string
	}{
		{verb: "gtw", alias: "gateways"},
		{verb: "gc", alias: "gatewayclasses"},
		{verb: "httproute", alias: "httproutes"},
		{verb: "grpcroute", alias: "grpcroutes"},
		{verb: "refgrant", alias: "referencegrants"},
	}
	for _, want := range wantVerbs {
		sp, ok := resourceVerbs[want.verb]
		if !ok {
			t.Fatalf("CommandSpecs missing CategoryResources verb %q", want.verb)
		}
		if !slices.Contains(sp.Aliases, want.alias) {
			t.Errorf("CommandSpec(%q).Aliases = %v, missing %q", want.verb, sp.Aliases, want.alias)
		}
		if slices.Contains(sp.Aliases, "gw") {
			t.Errorf("CommandSpec(%q).Aliases = %v must not collide with Istio 'gw'", want.verb, sp.Aliases)
		}
		m := tui.MatchPalette(want.verb, 0, tui.PaletteCacheData{})
		if len(m.Candidates) == 0 || m.Candidates[0].Text != want.verb {
			t.Errorf("MatchPalette(%q) candidates = %+v, want top %q", want.verb, m.Candidates, want.verb)
		}
	}

	theme := tui.DefaultTheme()
	lines := tui.RenderHelpCommands(theme, 40, 34)
	if len(lines) == 0 || len(lines) > 34 {
		t.Fatalf("RenderHelpCommands(40, 34) len = %d, want 1..34", len(lines))
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("RenderHelpCommands(40, 34) line %d width = %d > 40: %q", i, w, line)
		}
	}
	joined := tui.SanitizeMultiline(strings.Join(lines, "\n"))
	for _, verb := range []string{"po", "netpol", "crd", "gtw", "gc", "httproute", "grpcroute", "refgrant"} {
		if !strings.Contains(joined, verb) {
			t.Errorf("RenderHelpCommands(40, 34) missing resource verb %q in:\n%s", verb, joined)
		}
	}
}

func TestRenderHelpCommandsGreedyWrapIncludesDPv2VerbsAndFlowsUnder40x34(t *testing.T) {
	t.Parallel()

	specs := tui.CommandSpecs()
	byVerb := make(map[string]tui.CommandSpec, len(specs))
	for _, sp := range specs {
		byVerb[sp.Verb] = sp
	}

	wantVerbs := []struct {
		verb  string
		cat   tui.CommandCategory
		alias string
	}{
		{verb: "fqdnnp", cat: tui.CategoryResources, alias: "fqdnnetworkpolicies"},
		{verb: "netlog", cat: tui.CategoryResources, alias: "networkloggings"},
		{verb: "sneg", cat: tui.CategoryResources, alias: "servicenetworkendpointgroups"},
		{verb: "flows", cat: tui.CategoryInspection, alias: "hubble"},
	}
	for _, want := range wantVerbs {
		sp, ok := byVerb[want.verb]
		if !ok {
			t.Fatalf("CommandSpecs missing verb %q", want.verb)
		}
		if sp.Category != want.cat {
			t.Errorf("CommandSpec(%q).Category = %q, want %q", want.verb, sp.Category, want.cat)
		}
		if !slices.Contains(sp.Aliases, want.alias) {
			t.Errorf("CommandSpec(%q).Aliases = %v, missing %q", want.verb, sp.Aliases, want.alias)
		}
		m := tui.MatchPalette(want.verb, 0, tui.PaletteCacheData{})
		if len(m.Candidates) == 0 || m.Candidates[0].Text != want.verb {
			t.Errorf("MatchPalette(%q) top candidate = %+v, want %q", want.verb, m.Candidates, want.verb)
		}
	}

	theme := tui.DefaultTheme()
	lines := tui.RenderHelpCommands(theme, 40, 34)
	if len(lines) == 0 || len(lines) > 34 {
		t.Fatalf("RenderHelpCommands(40, 34) len = %d, want 1..34", len(lines))
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("RenderHelpCommands(40, 34) line %d width = %d > 40: %q", i, w, line)
		}
	}
	joined := tui.SanitizeMultiline(strings.Join(lines, "\n"))
	for _, want := range []string{"fqdnnp", "netlog", "sneg", "flows"} {
		if !strings.Contains(joined, want) {
			t.Errorf("RenderHelpCommands(40, 34) clipped or missing %q in:\n%s", want, joined)
		}
	}

	verdictMatch := tui.MatchPalette("flows --verdict ", 0, tui.PaletteCacheData{})
	var verdicts []string
	for _, c := range verdictMatch.Candidates {
		verdicts = append(verdicts, c.Text)
	}
	if !slices.Contains(verdicts, "DROPPED") || !slices.Contains(verdicts, "FORWARDED") {
		t.Errorf("MatchPalette(\"flows --verdict \") = %v, want DROPPED and FORWARDED", verdicts)
	}
}

func TestResolveCommandSubmit(t *testing.T) {
	t.Parallel()

	cache := tui.PaletteCacheData{
		Contexts:        []string{"prod-gke", "staging-eks"},
		KopilotProfiles: []string{"gemini-fast", "local"},
		RouterProfiles:  []string{"router-gemini"},
		Namespaces:      []string{"all", "payments", "prod-us", "kube-system"},
		Targets:         []string{"svc/payments", "deploy/api", "pay-0"},
	}

	tests := []struct {
		name      string
		input     string
		cursor    int
		navigated bool
		wantCmd   string
		wantOpen  bool
	}{
		{name: "empty no nav closes", input: "", cursor: 0, navigated: false, wantCmd: "", wantOpen: false},
		{name: "empty navigated selects cursor", input: "", cursor: 1, navigated: true, wantCmd: "deploy", wantOpen: false},
		{name: "single prefix alias accepts hubble", input: "hub", cursor: 0, navigated: false, wantCmd: "hubble", wantOpen: false},
		{name: "multi prefix defaults top candidate", input: "mo", cursor: 0, navigated: false, wantCmd: "models", wantOpen: false},
		{name: "multi prefix navigated down selects model", input: "mo", cursor: 1, navigated: true, wantCmd: "model", wantOpen: false},
		{name: "multi prefix navigated down twice selects mode", input: "mo", cursor: 2, navigated: true, wantCmd: "mode", wantOpen: false},
		{name: "exact verb unchanged", input: "po", cursor: 0, navigated: false, wantCmd: "po", wantOpen: false},
		{name: "stage2 empty token no nav lists ns", input: "ns ", cursor: 0, navigated: false, wantCmd: "ns", wantOpen: false},
		{name: "stage2 empty token navigated picks ns", input: "ns ", cursor: 1, navigated: true, wantCmd: "ns payments", wantOpen: false},
		{name: "stage2 prefix accepts all", input: "ns a", cursor: 0, navigated: false, wantCmd: "ns all", wantOpen: false},
		{name: "trailing space escape hatch keeps exact ns", input: "ns prod ", cursor: 0, navigated: false, wantCmd: "ns prod", wantOpen: false},
		{name: "stage2 model subcommand keeps palette open", input: "model k", cursor: 0, navigated: false, wantCmd: "model kopilot ", wantOpen: true},
		{name: "stage2 model profile submits", input: "model kopilot lo", cursor: 0, navigated: false, wantCmd: "model kopilot local", wantOpen: false},
		{name: "non-prefix fuzzy crd unchanged", input: "vs", cursor: 0, navigated: false, wantCmd: "vs", wantOpen: false},
		{name: "non-prefix fuzzy target arg unchanged", input: "perf p0", cursor: 0, navigated: false, wantCmd: "perf p0", wantOpen: false},
		{name: "unmatched flag arg unchanged", input: "po -n empty-ns", cursor: 0, navigated: false, wantCmd: "po -n empty-ns", wantOpen: false},
		{name: "flows verdict prefix accepts DROPPED", input: "flows --verdict d", cursor: 0, navigated: false, wantCmd: "flows --verdict DROPPED", wantOpen: false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			gotCmd, gotOpen := tui.ResolveCommandSubmit(tc.input, tc.cursor, tc.navigated, cache)
			if gotCmd != tc.wantCmd || gotOpen != tc.wantOpen {
				t.Fatalf("ResolveCommandSubmit(%q, %d, %v) = (%q, %v), want (%q, %v)", tc.input, tc.cursor, tc.navigated, gotCmd, gotOpen, tc.wantCmd, tc.wantOpen)
			}
		})
	}
}

func TestCommandPaletteAndHelpIncludeNewSkillsAndSessionsUnderCeiling(t *testing.T) {
	t.Parallel()

	specs := tui.CommandSpecs()
	byVerb := make(map[string]tui.CommandSpec, len(specs))
	for _, sp := range specs {
		byVerb[sp.Verb] = sp
	}
	for _, want := range []struct {
		verb  string
		alias string
	}{
		{verb: "new", alias: "clear"},
		{verb: "skills"},
		{verb: "sessions", alias: "session"},
	} {
		sp, ok := byVerb[want.verb]
		if !ok {
			t.Fatalf("CommandSpecs missing %q", want.verb)
		}
		if sp.Category != tui.CategoryAIAndPolicy {
			t.Errorf("CommandSpec(%q).Category = %q, want %q", want.verb, sp.Category, tui.CategoryAIAndPolicy)
		}
		if want.alias != "" && !slices.Contains(sp.Aliases, want.alias) {
			t.Errorf("CommandSpec(%q).Aliases = %v, missing %q", want.verb, sp.Aliases, want.alias)
		}
		m := tui.MatchPalette(want.verb, 0, tui.PaletteCacheData{})
		if len(m.Candidates) == 0 || m.Candidates[0].Text != want.verb {
			t.Errorf("MatchPalette(%q) top candidate = %+v, want %q", want.verb, m.Candidates, want.verb)
		}
		if want.alias != "" {
			ma := tui.MatchPalette(want.alias, 0, tui.PaletteCacheData{})
			if len(ma.Candidates) == 0 {
				t.Errorf("MatchPalette(%q) returned 0 candidates", want.alias)
			}
		}
	}

	theme := tui.DefaultTheme()
	lines := tui.RenderHelpCommands(theme, 40, 34)
	if len(lines) == 0 || len(lines) > 34 {
		t.Fatalf("RenderHelpCommands(40, 34) len = %d, want 1..34", len(lines))
	}
	joined := tui.SanitizeMultiline(strings.Join(lines, "\n"))
	for _, want := range []string{"new / clear", "skills", "sessions", "refgrant", "sneg"} {
		if !strings.Contains(joined, want) {
			t.Errorf("RenderHelpCommands(40, 34) missing %q in:\n%s", want, joined)
		}
	}
}

func TestCommandPaletteAndHelpIncludeCopyUnderCeiling(t *testing.T) {
	t.Parallel()

	specs := tui.CommandSpecs()
	var copySpec tui.CommandSpec
	copyIdx, colsIdx := -1, -1
	for i, sp := range specs {
		switch sp.Verb {
		case "cols":
			colsIdx = i
		case "copy":
			copyIdx = i
			copySpec = sp
		}
	}
	if copyIdx < 0 {
		t.Fatalf("CommandSpecs missing \"copy\"")
	}
	if colsIdx < 0 || colsIdx >= copyIdx {
		t.Errorf("expected \"cols\" (idx=%d) ahead of \"copy\" (idx=%d) in CommandSpecs", colsIdx, copyIdx)
	}
	if copySpec.Category != tui.CategoryWorkspace {
		t.Errorf("CommandSpec(\"copy\").Category = %q, want %q", copySpec.Category, tui.CategoryWorkspace)
	}
	if !copySpec.TakesArgs || copySpec.ArgKind != tui.ArgStatic {
		t.Errorf("CommandSpec(\"copy\") TakesArgs=%v ArgKind=%q, want true/%q", copySpec.TakesArgs, copySpec.ArgKind, tui.ArgStatic)
	}
	wantArgs := []string{"code", "last", "all", "view"}
	if !slices.Equal(copySpec.StaticArgs, wantArgs) {
		t.Errorf("CommandSpec(\"copy\").StaticArgs = %v, want %v", copySpec.StaticArgs, wantArgs)
	}
	if len(copySpec.Summary) > 21 {
		t.Errorf("CommandSpec(\"copy\").Summary %q len=%d > 21", copySpec.Summary, len(copySpec.Summary))
	}

	cache := tui.PaletteCacheData{}

	coMatch := tui.MatchPalette("co", 0, cache)
	var coTexts []string
	for _, c := range coMatch.Candidates {
		coTexts = append(coTexts, c.Text)
	}
	if !slices.Contains(coTexts, "cols") || !slices.Contains(coTexts, "copy") {
		t.Errorf("MatchPalette(\"co\") = %v, want both \"cols\" and \"copy\"", coTexts)
	}
	if slices.Index(coTexts, "cols") >= slices.Index(coTexts, "copy") {
		t.Errorf("MatchPalette(\"co\") = %v, want \"cols\" ahead of \"copy\"", coTexts)
	}

	copyMatch := tui.MatchPalette("copy", 0, cache)
	if len(copyMatch.Candidates) == 0 || copyMatch.Candidates[0].Text != "copy" {
		t.Fatalf("MatchPalette(\"copy\") top candidate = %+v, want \"copy\"", copyMatch.Candidates)
	}

	copyArgsMatch := tui.MatchPalette("copy ", 0, cache)
	var gotArgs []string
	for _, c := range copyArgsMatch.Candidates {
		gotArgs = append(gotArgs, c.Text)
	}
	if !slices.Equal(gotArgs, wantArgs) {
		t.Errorf("MatchPalette(\"copy \") = %v, want %v", gotArgs, wantArgs)
	}

	submitCases := []struct {
		input    string
		wantCmd  string
		wantOpen bool
	}{
		{input: ":copy", wantCmd: ":copy", wantOpen: false},
		{input: ":copy ", wantCmd: ":copy", wantOpen: false},
		{input: ":copy c", wantCmd: ":copy code", wantOpen: false},
	}
	for _, tc := range submitCases {
		gotCmd, gotOpen := tui.ResolveCommandSubmit(tc.input, 0, false, cache)
		if gotCmd != tc.wantCmd || gotOpen != tc.wantOpen {
			t.Errorf("ResolveCommandSubmit(%q, 0, false) = (%q, %v), want (%q, %v)", tc.input, gotCmd, gotOpen, tc.wantCmd, tc.wantOpen)
		}
	}

	theme := tui.DefaultTheme()
	lines := tui.RenderHelpCommands(theme, 40, 34)
	if len(lines) == 0 || len(lines) > 34 {
		t.Fatalf("RenderHelpCommands(40, 34) len = %d, want 1..34", len(lines))
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("RenderHelpCommands(40, 34) line %d width = %d > 40: %q", i, w, line)
		}
	}
	joined := tui.SanitizeMultiline(strings.Join(lines, "\n"))
	for _, want := range []string{"copy", "Copy pane/reply/code", "new / clear", "skills", "sessions", "refgrant", "sneg"} {
		if !strings.Contains(joined, want) {
			t.Errorf("RenderHelpCommands(40, 34) missing %q in:\n%s", want, joined)
		}
	}
}

// TestCommandPaletteLogsSinceAndTailFlagsPreserveStage2TargetCompletion verifies CO-5:
// value-taking flags (--since, --tail, --target-version) and boolean flags (-p, --previous, --all)
// preserve Stage-2 positional completion via filterPositionalArgs, :dash sre surfaces --all,
// and HelpSections stays strictly at the 40/40 ceiling.
func TestCommandPaletteLogsSinceAndTailFlagsPreserveStage2TargetCompletion(t *testing.T) {
	t.Parallel()

	cache := tui.PaletteCacheData{
		Contexts:        []string{"prod-gke"},
		KopilotProfiles: []string{"gemini-fast"},
		RouterProfiles:  []string{"router-gemini"},
		Namespaces:      []string{"all", "payments", "kube-system"},
		Targets:         []string{"svc/payments", "deploy/api", "pod/checkout-0"},
	}

	candTexts := func(m tui.PaletteMatch) []string {
		out := make([]string, 0, len(m.Candidates))
		for _, c := range m.Candidates {
			out = append(out, c.Text)
		}
		return out
	}

	// 1. :logs value-taking flags (--since, --tail) and boolean flags (-p, --previous) preserve Stage-2 target completion.
	preserveCases := []string{
		":logs --since 5m ",
		":logs --tail 200 ",
		":logs -p --since 10m ",
		":logs --previous --tail 500 ",
		":logs --since=5m --tail=200 ",
		":logs --target-version 1.32 ",
	}
	for _, input := range preserveCases {
		m := tui.MatchPalette(input, 0, cache)
		if m.Stage != 2 {
			t.Errorf("MatchPalette(%q).Stage = %d, want 2", input, m.Stage)
		}
		got := candTexts(m)
		for _, want := range cache.Targets {
			if !slices.Contains(got, want) {
				t.Errorf("MatchPalette(%q) = %v, missing target %q", input, got, want)
			}
		}
	}

	// Prefix completion after :logs --since 5m dep accepts deploy/api cleanly.
	prefMatch := tui.MatchPalette(":logs --since 5m dep", 0, cache)
	if prefMatch.GhostSuffix != "loy/api" {
		t.Errorf("MatchPalette(\":logs --since 5m dep\").GhostSuffix = %q, want \"loy/api\"", prefMatch.GhostSuffix)
	}
	acc, ok := tui.AcceptCommandCompletion(":logs --since 5m dep", prefMatch)
	if !ok || acc != ":logs --since 5m deploy/api" {
		t.Errorf("AcceptCommandCompletion = (%q, %v), want (\":logs --since 5m deploy/api\", true)", acc, ok)
	}

	// Awaiting a flag value must NOT falsely complete pod targets as the flag value.
	for _, awaitingVal := range []string{":logs --since ", ":logs --tail ", ":logs -c ", ":upgrade-check --target-version "} {
		m := tui.MatchPalette(awaitingVal, 0, cache)
		if len(m.Candidates) != 0 {
			t.Errorf("MatchPalette(%q) returned %v while awaiting flag value, want empty", awaitingVal, candTexts(m))
		}
	}

	// 2. :upgrade-check --target-version Stage-2 behavior and namespace flag completion after --target-version 1.32.
	upgHint := tui.MatchPalette(":upgrade-check ", 0, cache)
	if !slices.Contains(candTexts(upgHint), "--target-version") {
		t.Errorf("MatchPalette(\":upgrade-check \") = %v, want --target-version hint", candTexts(upgHint))
	}
	if len(upgHint.Candidates) > 0 && !upgHint.Candidates[0].NeedsSpaceAfterAccept {
		t.Errorf("expected --target-version candidate NeedsSpaceAfterAccept=true")
	}
	upgDone := tui.MatchPalette(":upgrade-check --target-version 1.32 ", 0, cache)
	if upgDone.Stage != 2 || len(upgDone.Candidates) != 0 {
		t.Errorf("MatchPalette(\":upgrade-check --target-version 1.32 \") = stage %d cands %v, want stage 2 empty", upgDone.Stage, candTexts(upgDone))
	}
	upgNS := tui.MatchPalette(":upgrade-check --target-version 1.32 -n ", 0, cache)
	if got := candTexts(upgNS); !slices.Contains(got, "payments") {
		t.Errorf("MatchPalette(\":upgrade-check --target-version 1.32 -n \") = %v, missing namespace \"payments\"", got)
	}

	// 3. :dash sre surfaces --all Stage-2 completion hint (scoped strictly to sre, boolean --all does not eat subcommand).
	dashSRE := tui.MatchPalette(":dash sre ", 0, cache)
	if got := candTexts(dashSRE); !slices.Equal(got, []string{"--all"}) {
		t.Errorf("MatchPalette(\":dash sre \") = %v, want [\"--all\"]", got)
	}
	dashSRENs := tui.MatchPalette(":dash sre -n payments ", 0, cache)
	if got := candTexts(dashSRENs); !slices.Equal(got, []string{"--all"}) {
		t.Errorf("MatchPalette(\":dash sre -n payments \") = %v, want [\"--all\"]", got)
	}
	dashSREPref := tui.MatchPalette(":dash sre --a", 0, cache)
	if dashSREPref.GhostSuffix != "ll" {
		t.Errorf("MatchPalette(\":dash sre --a\").GhostSuffix = %q, want \"ll\"", dashSREPref.GhostSuffix)
	}
	if gotCmd, gotOpen := tui.ResolveCommandSubmit(":dash sre --a", 0, false, cache); gotCmd != ":dash sre --all" || gotOpen {
		t.Errorf("ResolveCommandSubmit(\":dash sre --a\") = (%q, %v), want (\":dash sre --all\", false)", gotCmd, gotOpen)
	}
	// Pressing Enter on ":dash sre " without navigating submits ":dash sre" without forcing --all.
	if gotCmd, gotOpen := tui.ResolveCommandSubmit(":dash sre ", 0, false, cache); gotCmd != ":dash sre" || gotOpen {
		t.Errorf("ResolveCommandSubmit(\":dash sre \", navigated=false) = (%q, %v), want (\":dash sre\", false)", gotCmd, gotOpen)
	}
	// Already specifying --all does not re-suggest --all.
	if got := candTexts(tui.MatchPalette(":dash sre --all ", 0, cache)); len(got) != 0 {
		t.Errorf("MatchPalette(\":dash sre --all \") = %v, want empty", got)
	}
	// Boolean --all before subcommand still preserves :dash subcommand completion.
	if got := candTexts(tui.MatchPalette(":dash --all ", 0, cache)); !slices.Contains(got, "sre") || !slices.Contains(got, "compute") {
		t.Errorf("MatchPalette(\":dash --all \") = %v, want dash subcommands", got)
	}
	// Non-sre :dash subcommands must NOT surface --all.
	for _, nonSRE := range []string{":dash compute ", ":dash net "} {
		if got := candTexts(tui.MatchPalette(nonSRE, 0, cache)); slices.Contains(got, "--all") {
			t.Errorf("MatchPalette(%q) unexpectedly suggested --all: %v", nonSRE, got)
		}
	}

	// 4. Verify uncapped HelpSections (> 40 lines) while RenderHelpCommands(40, 34) retains explicit positive cap.
	sections := tui.HelpSections(tui.DefaultKeyMap())
	totalHelpLines := 0
	for i, s := range sections {
		if i > 0 {
			totalHelpLines++
		}
		totalHelpLines += 1 + len(s.Bindings)
	}
	if totalHelpLines <= 40 {
		t.Errorf("HelpSections total lines = %d, want > 40 (uncapped scrollable Help)", totalHelpLines)
	}
	helpLines := tui.RenderHelpCommands(tui.DefaultTheme(), 40, 34)
	if len(helpLines) == 0 || len(helpLines) > 34 {
		t.Errorf("RenderHelpCommands(40, 34) len = %d, want 1..34", len(helpLines))
	}
	for i, line := range helpLines {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("RenderHelpCommands(40, 34) line %d width = %d > 40", i, w)
		}
	}
}

func TestRenderHelpCommandsUncappedZeroVsPositiveCap(t *testing.T) {
	t.Parallel()

	theme := tui.DefaultTheme()

	// width < 12 returns nil regardless of maxLines.
	if got := tui.RenderHelpCommands(theme, 11, 0); got != nil {
		t.Errorf("RenderHelpCommands(11, 0) = %v, want nil", got)
	}

	// maxLines <= 0 returns the full uncapped categorized command reference.
	uncappedZero := tui.RenderHelpCommands(theme, 40, 0)
	uncappedNeg := tui.RenderHelpCommands(theme, 40, -1)
	if len(uncappedZero) == 0 {
		t.Fatalf("RenderHelpCommands(40, 0) returned 0 lines, want full uncapped reference")
	}
	if !slices.Equal(uncappedZero, uncappedNeg) {
		t.Errorf("RenderHelpCommands(40, 0) and (40, -1) diverged")
	}
	for i, line := range uncappedZero {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("uncapped line %d width = %d > 40: %q", i, w, line)
		}
	}
	joined := tui.SanitizeMultiline(strings.Join(uncappedZero, "\n"))
	for _, want := range []string{"Commands (:)", "AI & Policy", "Workspace & Cockpits", "Inspection", "Resources", "models", "dash", "upgrade-check", "refgrant", "sneg"} {
		if !strings.Contains(joined, want) {
			t.Errorf("uncapped RenderHelpCommands missing %q in:\n%s", want, joined)
		}
	}

	// Explicit positive maxLines > 0 caps strictly at <= maxLines.
	capped12 := tui.RenderHelpCommands(theme, 40, 12)
	if len(capped12) != 12 {
		t.Errorf("RenderHelpCommands(40, 12) len = %d, want 12", len(capped12))
	}
	for i, line := range capped12 {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("capped12 line %d width = %d > 40: %q", i, w, line)
		}
	}
}

func TestMatchPaletteLiveCRDCompletionPrecedenceCollisionAndStage2Flags(t *testing.T) {
	t.Parallel()

	cache := tui.PaletteCacheData{
		Contexts:        []string{"prod-gke"},
		KopilotProfiles: []string{"gemini-fast"},
		RouterProfiles:  []string{"router-gemini"},
		Namespaces:      []string{"all", "payments", "kube-system"},
		Targets:         []string{"svc/payments"},
		Resources: []engine.DiscoveredResource{
			{
				GVR:        engine.GVR{Group: "cert-manager.io", Version: "v1", Resource: "certificates"},
				Kind:       "Certificate",
				Singular:   "certificate",
				ShortNames: []string{"cert", "certs"},
				Namespaced: true,
			},
			{
				GVR:        engine.GVR{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"},
				Kind:       "Application",
				Singular:   "application",
				ShortNames: []string{"app", "apps"},
				Namespaced: true,
			},
			{
				GVR:        engine.GVR{Group: "kyverno.io", Version: "v1", Resource: "clusterpolicies"},
				Kind:       "ClusterPolicy",
				Singular:   "clusterpolicy",
				ShortNames: []string{"cpol"},
				Namespaced: false,
			},
			{
				GVR:        engine.GVR{Group: "networking.istio.io", Version: "v1beta1", Resource: "gateways"},
				Kind:       "Gateway",
				Singular:   "gateway",
				ShortNames: []string{"gw"},
				Namespaced: true,
			},
			{
				GVR:        engine.GVR{Group: "evil.io", Version: "v1", Resource: "spoofthings"},
				Kind:       "Spoof\x1b]52;c;cHduZWQ=\x07Thing",
				Singular:   "spoofthing",
				ShortNames: []string{"po", "policy", "gtw", "bad name", "bad/sub", "\x1b]52;c;evil\x07"},
				Namespaced: true,
			},
			{
				GVR:        engine.GVR{Group: "alpha.example.io", Version: "v1", Resource: "widgets"},
				Kind:       "Widget",
				ShortNames: []string{"wg"},
				Namespaced: true,
			},
			{
				GVR:        engine.GVR{Group: "beta.example.io", Version: "v1", Resource: "widgets"},
				Kind:       "Widget",
				ShortNames: []string{"wg"},
				Namespaced: true,
			},
			{
				GVR:        engine.GVR{Group: "alpha.example.io", Version: "v1", Resource: "foos"},
				Kind:       "Foo",
				ShortNames: []string{"dup"},
				Namespaced: true,
			},
			{
				GVR:        engine.GVR{Group: "beta.example.io", Version: "v1", Resource: "bars"},
				Kind:       "Bar",
				ShortNames: []string{"dup"},
				Namespaced: false,
			},
			{
				GVR:        engine.GVR{Group: "sub.example.io", Version: "v1", Resource: "widgets/status"},
				Kind:       "WidgetStatus",
				Namespaced: true,
			},
		},
	}

	candTexts := func(m tui.PaletteMatch) []string {
		out := make([]string, 0, len(m.Candidates))
		for _, c := range m.Candidates {
			out = append(out, c.Text)
		}
		return out
	}

	t.Run("Stage-1 live CRD shortName and plural ranking with Kind (group) description", func(t *testing.T) {
		t.Parallel()

		certMatch := tui.MatchPalette("cert", 0, cache)
		if certMatch.Stage != 1 || len(certMatch.Candidates) == 0 {
			t.Fatalf("MatchPalette(\"cert\") = %+v, want Stage-1 candidates", certMatch)
		}
		if certMatch.Candidates[0].Text != "cert" {
			t.Errorf("MatchPalette(\"cert\") top candidate = %q, want \"cert\"", certMatch.Candidates[0].Text)
		}
		if certMatch.Candidates[0].Description != "Certificate (cert-manager.io)" {
			t.Errorf("cert description = %q, want \"Certificate (cert-manager.io)\"", certMatch.Candidates[0].Description)
		}
		if !slices.Contains(candTexts(certMatch), "certificates") {
			t.Errorf("MatchPalette(\"cert\") missing plural \"certificates\": %v", candTexts(certMatch))
		}

		appMatch := tui.MatchPalette("app", 0, cache)
		if len(appMatch.Candidates) == 0 || appMatch.Candidates[0].Text != "app" {
			t.Errorf("MatchPalette(\"app\") top candidate = %+v, want \"app\"", appMatch.Candidates)
		}
		if appMatch.Candidates[0].Description != "Application (argoproj.io)" {
			t.Errorf("app description = %q, want \"Application (argoproj.io)\"", appMatch.Candidates[0].Description)
		}
	})

	t.Run("Stage-2 suggests -n/-A and namespaces for namespaced CRDs and suppresses for cluster-scoped CRDs", func(t *testing.T) {
		t.Parallel()

		certStage2 := tui.MatchPalette("cert ", 0, cache)
		got := candTexts(certStage2)
		if !slices.Equal(got, []string{"-n", "-A"}) {
			t.Errorf("MatchPalette(\"cert \") = %v, want [\"-n\", \"-A\"]", got)
		}
		if len(certStage2.Candidates) > 0 && !certStage2.Candidates[0].NeedsSpaceAfterAccept {
			t.Errorf("expected -n candidate NeedsSpaceAfterAccept=true")
		}
		certNS := tui.MatchPalette("cert -n ", 0, cache)
		if gotNS := candTexts(certNS); !slices.Contains(gotNS, "payments") || !slices.Contains(gotNS, "kube-system") {
			t.Errorf("MatchPalette(\"cert -n \") = %v, missing cached namespaces", gotNS)
		}
		if gotAfterA := candTexts(tui.MatchPalette("cert -A ", 0, cache)); len(gotAfterA) != 0 {
			t.Errorf("MatchPalette(\"cert -A \") = %v, want empty", gotAfterA)
		}
		if gotAfterN := candTexts(tui.MatchPalette("cert -n payments ", 0, cache)); len(gotAfterN) != 0 {
			t.Errorf("MatchPalette(\"cert -n payments \") = %v, want empty", gotAfterN)
		}

		// Group-qualified namespaced CRD also supports -n / -A.
		if gotQual := candTexts(tui.MatchPalette("gateways.networking.istio.io ", 0, cache)); !slices.Equal(gotQual, []string{"-n", "-A"}) {
			t.Errorf("MatchPalette(\"gateways.networking.istio.io \") = %v, want [\"-n\", \"-A\"]", gotQual)
		}

		// Cluster-scoped CRD must NOT suggest -n or -A.
		for _, clusterScoped := range []string{"cpol ", "clusterpolicies ", "cpol -", "clusterpolicies -n "} {
			if gotCS := candTexts(tui.MatchPalette(clusterScoped, 0, cache)); len(gotCS) != 0 {
				t.Errorf("cluster-scoped MatchPalette(%q) = %v, want empty", clusterScoped, gotCS)
			}
		}
	})

	t.Run("built-in precedence, Istio gw vs Gateway API gtw isolation, and ANSI/token sanitization", func(t *testing.T) {
		t.Parallel()

		// Built-ins ALWAYS win and cannot be shadowed by CRD shortNames.
		for _, tc := range []struct {
			query       string
			wantTop     string
			wantDescSub string
		}{
			{"po", "po", "Pods"},
			{"policy", "policy", "Session policy"},
			{"gtw", "gtw", "Gateway API"},
		} {
			m := tui.MatchPalette(tc.query, 0, cache)
			if len(m.Candidates) == 0 || m.Candidates[0].Text != tc.wantTop || !strings.Contains(m.Candidates[0].Description, tc.wantDescSub) {
				t.Errorf("MatchPalette(%q) top = %+v, want %q containing %q", tc.query, m.Candidates, tc.wantTop, tc.wantDescSub)
			}
		}

		// Istio gw stays distinct from Gateway API gtw and is selectable via both gw and gateways.networking.istio.io.
		gwMatch := tui.MatchPalette("gw", 0, cache)
		if len(gwMatch.Candidates) == 0 || gwMatch.Candidates[0].Text != "gw" || !strings.Contains(gwMatch.Candidates[0].Description, "networking.istio.io") {
			t.Errorf("MatchPalette(\"gw\") top = %+v, want Istio gw (networking.istio.io)", gwMatch.Candidates)
		}
		istioQual := tui.MatchPalette("gateways.networking.istio.io", 0, cache)
		if len(istioQual.Candidates) == 0 || istioQual.Candidates[0].Text != "gateways.networking.istio.io" {
			t.Errorf("MatchPalette(\"gateways.networking.istio.io\") = %+v, want exact Istio qualified match", istioQual.Candidates)
		}

		// Sanitized Kind and invalid verb tokens dropped.
		spoofMatch := tui.MatchPalette("spoofthings", 0, cache)
		if len(spoofMatch.Candidates) == 0 || spoofMatch.Candidates[0].Text != "spoofthings" {
			t.Fatalf("MatchPalette(\"spoofthings\") = %+v", spoofMatch.Candidates)
		}
		if strings.Contains(spoofMatch.Candidates[0].Description, "\x1b") || strings.Contains(spoofMatch.Candidates[0].Description, "cHduZWQ") {
			t.Errorf("unsanitized escape leaked into CRD description: %q", spoofMatch.Candidates[0].Description)
		}
		if gotSub := candTexts(tui.MatchPalette("widgets/status", 0, cache)); len(gotSub) != 0 {
			t.Errorf("subresource widgets/status must be excluded, got %v", gotSub)
		}
	})

	t.Run("cross-CRD plural and shortName collisions emit group-qualified entries for both", func(t *testing.T) {
		t.Parallel()

		widMatch := tui.MatchPalette("widgets", 0, cache)
		gotWid := candTexts(widMatch)
		if !slices.Contains(gotWid, "widgets.alpha.example.io") || !slices.Contains(gotWid, "widgets.beta.example.io") {
			t.Errorf("MatchPalette(\"widgets\") = %v, want both group-qualified widgets", gotWid)
		}
		if slices.Contains(gotWid, "widgets") {
			t.Errorf("colliding bare plural \"widgets\" should not shadow group-qualified entries: %v", gotWid)
		}

		dupMatch := tui.MatchPalette("dup", 0, cache)
		gotDup := candTexts(dupMatch)
		if !slices.Contains(gotDup, "foos.alpha.example.io") || !slices.Contains(gotDup, "bars.beta.example.io") {
			t.Errorf("MatchPalette(\"dup\") = %v, want both foos.alpha.example.io and bars.beta.example.io", gotDup)
		}
		if dupMatch.GhostSuffix != "" {
			t.Errorf("non-prefix alias disambiguation must have empty GhostSuffix, got %q", dupMatch.GhostSuffix)
		}
	})

	t.Run("enforces 512 resource cap when oversized cache is supplied", func(t *testing.T) {
		t.Parallel()

		big := tui.PaletteCacheData{
			Resources: make([]engine.DiscoveredResource, 0, 700),
		}
		for i := range 700 {
			big.Resources = append(big.Resources, engine.DiscoveredResource{
				GVR:        engine.GVR{Group: "scale.example.io", Version: "v1", Resource: fmt.Sprintf("zscaleitem%04d", i)},
				Kind:       fmt.Sprintf("ZScaleItem%04d", i),
				Namespaced: true,
			})
		}
		m := tui.MatchPalette("zscaleitem", 0, big)
		if len(m.Candidates) != engine.MaxDiscoveredPaletteResources {
			t.Errorf("MatchPalette returned %d candidates, want capped %d", len(m.Candidates), engine.MaxDiscoveredPaletteResources)
		}
		if slices.Contains(candTexts(m), "zscaleitem0512") {
			t.Errorf("resource past 512 cap leaked into palette")
		}
	})
}

func TestCommandPaletteS3VerbsStage2HintsAndUncappedHelp(t *testing.T) {
	t.Parallel()

	cache := tui.PaletteCacheData{
		Contexts:        []string{"prod-gke"},
		KopilotProfiles: []string{"gemini-fast"},
		RouterProfiles:  []string{"router-gemini"},
		Namespaces:      []string{"all", "payments", "kube-system"},
		Targets:         []string{"svc/payments", "deploy/api", "pod/checkout-0"},
	}

	candTexts := func(m tui.PaletteMatch) []string {
		out := make([]string, 0, len(m.Candidates))
		for _, c := range m.Candidates {
			out = append(out, c.Text)
		}
		return out
	}

	// 1. All 12 S3 verbs registered in CommandSpecs with usage, summary, and Stage-1 exact top match.
	specs := tui.CommandSpecs()
	byVerb := make(map[string]tui.CommandSpec, len(specs))
	for _, sp := range specs {
		byVerb[sp.Verb] = sp
	}
	s3Verbs := []string{
		"helm", "scale", "restart", "delete", "cordon", "uncordon",
		"drain", "trigger", "exec", "attach", "debug", "pf",
	}
	for _, verb := range s3Verbs {
		sp, ok := byVerb[verb]
		if !ok {
			t.Fatalf("CommandSpecs missing S3 verb %q", verb)
		}
		if sp.Usage == "" || sp.Summary == "" {
			t.Errorf("CommandSpec(%q) missing Usage/Summary", verb)
		}
		m := tui.MatchPalette(verb, 0, cache)
		if len(m.Candidates) == 0 || m.Candidates[0].Text != verb {
			t.Errorf("MatchPalette(%q) top candidate = %+v, want %q", verb, m.Candidates, verb)
		}
	}

	// Verify aliases match in Stage 1.
	for _, alias := range []string{"helmreleases", "rollout-restart", "del", "shell", "port-forward", "portforward"} {
		m := tui.MatchPalette(alias, 0, cache)
		if len(m.Candidates) == 0 {
			t.Errorf("MatchPalette(%q) returned 0 candidates for S3 alias", alias)
		}
	}

	// 2. Stage-2 hints for :logs (-f/--follow, --timestamps, --all-containers) while preserving targets.
	logsPostTarget := candTexts(tui.MatchPalette(":logs deploy/api ", 0, cache))
	for _, flag := range []string{"-f", "--follow", "--timestamps", "--all-containers", "-c", "-p", "--since", "--tail"} {
		if !slices.Contains(logsPostTarget, flag) {
			t.Errorf("MatchPalette(\":logs deploy/api \") = %v, missing %q", logsPostTarget, flag)
		}
	}
	logsWithFlags := candTexts(tui.MatchPalette(":logs -f --timestamps --all-containers ", 0, cache))
	for _, target := range cache.Targets {
		if !slices.Contains(logsWithFlags, target) {
			t.Errorf("MatchPalette(\":logs -f --timestamps --all-containers \") = %v, missing target %q", logsWithFlags, target)
		}
	}
	logsDedupe := candTexts(tui.MatchPalette(":logs deploy/api -f --timestamps ", 0, cache))
	if slices.Contains(logsDedupe, "-f") || slices.Contains(logsDedupe, "--follow") || slices.Contains(logsDedupe, "--timestamps") {
		t.Errorf("MatchPalette(\":logs deploy/api -f --timestamps \") re-suggested already-used flags: %v", logsDedupe)
	}
	if gotCmd, gotOpen := tui.ResolveCommandSubmit(":logs deploy/api --tim", 0, false, cache); gotCmd != ":logs deploy/api --timestamps" || gotOpen {
		t.Errorf("ResolveCommandSubmit(\":logs deploy/api --tim\") = (%q, %v), want (\":logs deploy/api --timestamps\", false)", gotCmd, gotOpen)
	}

	// 3. Stage-2 hints for :helm, :drain, :debug, :delete, :exec, :attach, :pf.
	if got := candTexts(tui.MatchPalette(":helm ", 0, cache)); !slices.Equal(got, []string{"-n", "-A"}) {
		t.Errorf("MatchPalette(\":helm \") = %v, want [-n -A]", got)
	}
	if got := candTexts(tui.MatchPalette(":helm -n ", 0, cache)); !slices.Contains(got, "payments") {
		t.Errorf("MatchPalette(\":helm -n \") = %v, missing payments", got)
	}
	if got := candTexts(tui.MatchPalette(":drain worker-1 ", 0, cache)); !slices.Contains(got, "--ignore-daemonsets") || !slices.Contains(got, "--delete-emptydir-data") || !slices.Contains(got, "--force") {
		t.Errorf("MatchPalette(\":drain worker-1 \") = %v, missing drain flags", got)
	}
	if got := candTexts(tui.MatchPalette(":drain --ignore-daemonsets --timeout 60s ", 0, cache)); !slices.Contains(got, "deploy/api") {
		t.Errorf("MatchPalette(\":drain --ignore-daemonsets --timeout 60s \") = %v, lost positional target completion", got)
	}
	if got := candTexts(tui.MatchPalette(":debug pod/checkout-0 ", 0, cache)); !slices.Contains(got, "--image") || !slices.Contains(got, "--target") || !slices.Contains(got, "--profile") {
		t.Errorf("MatchPalette(\":debug pod/checkout-0 \") = %v, missing debug flags", got)
	}
	if got := candTexts(tui.MatchPalette(":debug pod/checkout-0 --profile ", 0, cache)); !slices.Equal(got, []string{"restricted", "general", "netadmin"}) {
		t.Errorf("MatchPalette(\":debug pod/checkout-0 --profile \") = %v, want [restricted general netadmin]", got)
	}
	if got := candTexts(tui.MatchPalette(":debug --image busybox:1.36 --target app ", 0, cache)); !slices.Contains(got, "pod/checkout-0") {
		t.Errorf("MatchPalette(\":debug --image ... --target ... \") = %v, lost target completion", got)
	}
	if got := candTexts(tui.MatchPalette(":delete pod/checkout-0 --propagation ", 0, cache)); !slices.Equal(got, []string{"Background", "Foreground", "Orphan"}) {
		t.Errorf("MatchPalette(\":delete pod/checkout-0 --propagation \") = %v, want [Background Foreground Orphan]", got)
	}
	for _, verb := range []string{"exec", "attach"} {
		if got := candTexts(tui.MatchPalette(":"+verb+" pod/checkout-0 ", 0, cache)); !slices.Contains(got, "-c") {
			t.Errorf("MatchPalette(\":%s pod/checkout-0 \") = %v, missing -c", verb, got)
		}
	}
	pfArgs := candTexts(tui.MatchPalette(":pf ", 0, cache))
	for _, want := range []string{"list", "stop", "svc/payments"} {
		if !slices.Contains(pfArgs, want) {
			t.Errorf("MatchPalette(\":pf \") = %v, missing %q", pfArgs, want)
		}
	}

	// 4. Uncapped RenderHelpCommands includes Operations & Remote and all 12 S3 verbs within width 40.
	uncapped := tui.RenderHelpCommands(tui.DefaultTheme(), 40, 0)
	for i, line := range uncapped {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("uncapped RenderHelpCommands line %d width=%d > 40: %q", i, w, line)
		}
	}
	joined := tui.SanitizeMultiline(strings.Join(uncapped, "\n"))
	for _, want := range append([]string{"Operations & Remote"}, s3Verbs...) {
		if !strings.Contains(joined, want) {
			t.Errorf("uncapped RenderHelpCommands missing %q in:\n%s", want, joined)
		}
	}
}

func TestCommandPaletteConnectPreservesCoOrderAndHelpCeiling(t *testing.T) {
	t.Parallel()

	specs := tui.CommandSpecs()
	byVerb := make(map[string]tui.CommandSpec, len(specs))
	for _, sp := range specs {
		byVerb[sp.Verb] = sp
	}

	sp, ok := byVerb["connect"]
	if !ok {
		t.Fatal("CommandSpecs missing \"connect\"")
	}
	if sp.Category != tui.CategoryAIAndPolicy {
		t.Errorf("CommandSpec(\"connect\").Category = %q, want %q", sp.Category, tui.CategoryAIAndPolicy)
	}
	if !slices.Contains(sp.Aliases, "setup") {
		t.Errorf("CommandSpec(\"connect\").Aliases = %v, missing \"setup\"", sp.Aliases)
	}

	cache := tui.PaletteCacheData{}
	if m := tui.MatchPalette("connect", 0, cache); len(m.Candidates) == 0 || m.Candidates[0].Text != "connect" {
		t.Errorf("MatchPalette(\"connect\") top = %+v, want \"connect\"", m.Candidates)
	}
	if m := tui.MatchPalette("setup", 0, cache); len(m.Candidates) == 0 || m.Candidates[0].Text != "setup" {
		t.Errorf("MatchPalette(\"setup\") top = %+v, want \"setup\"", m.Candidates)
	}

	coMatch := tui.MatchPalette("co", 0, cache)
	coTexts := make([]string, 0, len(coMatch.Candidates))
	for _, c := range coMatch.Candidates {
		coTexts = append(coTexts, c.Text)
	}
	for _, want := range []string{"connect", "cols", "copy"} {
		if !slices.Contains(coTexts, want) {
			t.Errorf("MatchPalette(\"co\") = %v, missing %q", coTexts, want)
		}
	}
	if slices.Index(coTexts, "cols") >= slices.Index(coTexts, "copy") {
		t.Errorf("MatchPalette(\"co\") = %v, want \"cols\" ahead of \"copy\"", coTexts)
	}

	lines := tui.RenderHelpCommands(tui.DefaultTheme(), 40, 34)
	if len(lines) == 0 || len(lines) > 34 {
		t.Fatalf("RenderHelpCommands(40, 34) len = %d, want 1..34", len(lines))
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > 40 {
			t.Errorf("RenderHelpCommands(40, 34) line %d width = %d > 40: %q", i, w, line)
		}
	}
	joined := tui.SanitizeMultiline(strings.Join(lines, "\n"))
	for _, want := range []string{"connect", "models", "refgrant", "sneg"} {
		if !strings.Contains(joined, want) {
			t.Errorf("RenderHelpCommands(40, 34) missing %q in:\n%s", want, joined)
		}
	}
}
