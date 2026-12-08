package tui_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/cc4i/kais/internal/tui"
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

	// 4. Strictly preserve 40/40 HelpSections ceiling and 40x34 RenderHelpCommands budget.
	sections := tui.HelpSections(tui.DefaultKeyMap())
	totalHelpLines := 0
	for i, s := range sections {
		if i > 0 {
			totalHelpLines++
		}
		totalHelpLines += 1 + len(s.Bindings)
	}
	if totalHelpLines != 40 {
		t.Errorf("HelpSections total lines = %d, want exact 40/40 ceiling", totalHelpLines)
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
