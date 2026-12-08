package tui

import (
	"fmt"
	"slices"
	"strings"

	"charm.land/lipgloss/v2"
)

// MaxCommandHistory bounds in-memory session ":" command recall entries.
const MaxCommandHistory = 50

// MaxCommandPaletteRows bounds the inline Stage-1/Stage-2 completion popup height.
const MaxCommandPaletteRows = 6

// CommandCategory groups ":" commands into logical Help overlay sections.
type CommandCategory string

const (
	// CategoryResources groups Kubernetes resource table commands.
	CategoryResources CommandCategory = "Resources"
	// CategoryInspection groups diagnostics, logs, manifests, and health commands.
	CategoryInspection CommandCategory = "Inspection"
	// CategoryCockpits groups live :dash cockpit dashboards.
	CategoryCockpits CommandCategory = "Cockpits"
	// CategoryAIAndPolicy groups AI model, policy, context, and audit commands.
	CategoryAIAndPolicy CommandCategory = "AI & Policy"
	// CategoryWorkspace groups local TUI layout and interaction controls.
	CategoryWorkspace CommandCategory = "Workspace"
)

// CommandArgKind identifies Stage-2 completion behavior for a command.
type CommandArgKind string

const (
	// ArgNone marks commands that accept no positional arguments.
	ArgNone CommandArgKind = ""
	// ArgStatic completes against fixed StaticArgs subcommands/values.
	ArgStatic CommandArgKind = "static"
	// ArgModel handles 3-token ":model [kopilot|router] <profile|off>" completion.
	ArgModel CommandArgKind = "model"
	// ArgCtx completes against cached kubeconfig context names.
	ArgCtx CommandArgKind = "ctx"
	// ArgNS completes against cached namespace names.
	ArgNS CommandArgKind = "ns"
	// ArgTarget completes against cached workload/resource targets.
	ArgTarget CommandArgKind = "target"
	// ArgUndo completes ":undo" subcommands.
	ArgUndo CommandArgKind = "undo"
)

// CommandSpec declaratively defines a ":" command for both completion and Help documentation.
type CommandSpec struct {
	Verb       string
	Aliases    []string
	Category   CommandCategory
	Usage      string
	Summary    string
	TakesArgs  bool
	ArgKind    CommandArgKind
	StaticArgs []string
}

var commandSpecs = []CommandSpec{
	// Workloads & cluster resources
	{Verb: "po", Aliases: []string{"pods"}, Category: CategoryResources, Usage: ":po [-n ns|-A]", Summary: "Pods resource table"},
	{Verb: "deploy", Aliases: []string{"deployments"}, Category: CategoryResources, Usage: ":deploy [-n ns]", Summary: "Deployments table"},
	{Verb: "svc", Aliases: []string{"services"}, Category: CategoryResources, Usage: ":svc [-n ns]", Summary: "Services table"},
	{Verb: "no", Aliases: []string{"nodes"}, Category: CategoryResources, Usage: ":no", Summary: "Cluster nodes"},
	{Verb: "ns", Aliases: []string{"namespace", "namespaces"}, Category: CategoryResources, Usage: ":ns [name|all]", Summary: "Switch or pick namespace", TakesArgs: true, ArgKind: ArgNS},
	{Verb: "ev", Aliases: []string{"events"}, Category: CategoryResources, Usage: ":ev [-n ns]", Summary: "Cluster events"},
	{Verb: "ing", Aliases: []string{"ingress", "ingresses"}, Category: CategoryResources, Usage: ":ing [-n ns]", Summary: "Ingresses table"},
	{Verb: "sts", Aliases: []string{"statefulsets"}, Category: CategoryResources, Usage: ":sts [-n ns]", Summary: "StatefulSets table"},
	{Verb: "ds", Aliases: []string{"daemonsets"}, Category: CategoryResources, Usage: ":ds [-n ns]", Summary: "DaemonSets table"},
	{Verb: "rs", Aliases: []string{"replicasets"}, Category: CategoryResources, Usage: ":rs [-n ns]", Summary: "ReplicaSets table"},
	{Verb: "job", Aliases: []string{"jobs"}, Category: CategoryResources, Usage: ":job [-n ns]", Summary: "Jobs table"},
	{Verb: "cj", Aliases: []string{"cronjobs"}, Category: CategoryResources, Usage: ":cj [-n ns]", Summary: "CronJobs table"},
	{Verb: "cm", Aliases: []string{"configmaps"}, Category: CategoryResources, Usage: ":cm [-n ns]", Summary: "ConfigMaps table"},
	{Verb: "sec", Aliases: []string{"secrets"}, Category: CategoryResources, Usage: ":sec [-n ns]", Summary: "Secrets (metadata only)"},
	{Verb: "pvc", Aliases: []string{"persistentvolumeclaim", "persistentvolumeclaims"}, Category: CategoryResources, Usage: ":pvc [-n ns]", Summary: "PersistentVolumeClaims"},
	{Verb: "pv", Aliases: []string{"persistentvolume", "persistentvolumes"}, Category: CategoryResources, Usage: ":pv", Summary: "PersistentVolumes"},
	{Verb: "eps", Aliases: []string{"endpointslice", "endpointslices"}, Category: CategoryResources, Usage: ":eps [-n ns]", Summary: "EndpointSlices table"},
	{Verb: "netpol", Aliases: []string{"networkpolicy", "networkpolicies"}, Category: CategoryResources, Usage: ":netpol [-n ns]", Summary: "NetworkPolicies"},
	{Verb: "fqdnnp", Aliases: []string{"fqdnnetworkpolicy", "fqdnnetworkpolicies"}, Category: CategoryResources, Usage: ":fqdnnp [-n ns]", Summary: "FQDNNetworkPolicies (DPv2)"},
	{Verb: "netlog", Aliases: []string{"networklogging", "networkloggings"}, Category: CategoryResources, Usage: ":netlog", Summary: "NetworkLoggings (DPv2)"},
	{Verb: "sneg", Aliases: []string{"servicenetworkendpointgroup", "servicenetworkendpointgroups"}, Category: CategoryResources, Usage: ":sneg [-n ns]", Summary: "ServiceNetworkEndpointGroups"},
	{Verb: "pdb", Aliases: []string{"poddisruptionbudget", "poddisruptionbudgets"}, Category: CategoryResources, Usage: ":pdb [-n ns]", Summary: "PodDisruptionBudgets"},
	{Verb: "hpa", Aliases: []string{"horizontalpodautoscaler", "horizontalpodautoscalers"}, Category: CategoryResources, Usage: ":hpa [-n ns]", Summary: "HorizontalPodAutoscalers"},
	{Verb: "crd", Aliases: []string{"crds", "customresourcedefinition", "customresourcedefinitions"}, Category: CategoryResources, Usage: ":crd", Summary: "CustomResourceDefinitions"},
	{Verb: "gtw", Aliases: []string{"gateway", "gateways"}, Category: CategoryResources, Usage: ":gtw [-n ns]", Summary: "Gateways (Gateway API)"},
	{Verb: "gc", Aliases: []string{"gatewayclass", "gatewayclasses"}, Category: CategoryResources, Usage: ":gc", Summary: "GatewayClasses (Gateway API)"},
	{Verb: "httproute", Aliases: []string{"httproutes"}, Category: CategoryResources, Usage: ":httproute [-n ns]", Summary: "HTTPRoutes (Gateway API)"},
	{Verb: "grpcroute", Aliases: []string{"grpcroutes"}, Category: CategoryResources, Usage: ":grpcroute [-n ns]", Summary: "GRPCRoutes (Gateway API)"},
	{Verb: "refgrant", Aliases: []string{"referencegrant", "referencegrants"}, Category: CategoryResources, Usage: ":refgrant [-n ns]", Summary: "ReferenceGrants (Gateway API)"},

	// Inspection & diagnostics
	{Verb: "topo", Aliases: []string{"graph"}, Category: CategoryInspection, Usage: ":topo <target>", Summary: "Blast-radius topology", TakesArgs: true, ArgKind: ArgTarget},
	{Verb: "perf", Category: CategoryInspection, Usage: ":perf <target>", Summary: "CPU/MEM/log saturation", TakesArgs: true, ArgKind: ArgTarget},
	{Verb: "diagnose", Category: CategoryInspection, Usage: ":diagnose <target>", Summary: "Multi-signal diagnostics", TakesArgs: true, ArgKind: ArgTarget},
	{Verb: "describe", Category: CategoryInspection, Usage: ":describe <target>", Summary: "Redacted summary & YAML", TakesArgs: true, ArgKind: ArgTarget},
	{Verb: "yaml", Category: CategoryInspection, Usage: ":yaml <target>", Summary: "Redacted YAML manifest", TakesArgs: true, ArgKind: ArgTarget},
	{Verb: "logs", Category: CategoryInspection, Usage: ":logs <target>", Summary: "Redacted pod/container logs", TakesArgs: true, ArgKind: ArgTarget},
	{Verb: "flows", Aliases: []string{"hubble"}, Category: CategoryInspection, Usage: ":flows [target] [--verdict DROPPED]", Summary: "Live Hubble eBPF flows", TakesArgs: true, ArgKind: ArgTarget},
	{Verb: "health", Category: CategoryInspection, Usage: ":health", Summary: "Cluster health report"},
	{Verb: "upgrade-check", Category: CategoryInspection, Usage: ":upgrade-check", Summary: "K8s upgrade readiness"},

	// Live cockpits
	{Verb: "dash", Aliases: []string{"dashboard"}, Category: CategoryCockpits, Usage: ":dash [sre|compute|topo|net]", Summary: "Live SRE cockpit", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"sre", "compute", "topo", "net"}},

	// AI, Policy, Context & Audit (ordered so "mo" completes models -> model -> mode -> mouse)
	{Verb: "models", Category: CategoryAIAndPolicy, Usage: ":models", Summary: "AI model profiles picker"},
	{Verb: "model", Category: CategoryAIAndPolicy, Usage: ":model [kopilot|router] <p|off>", Summary: "Switch active Kopilot/Router", TakesArgs: true, ArgKind: ArgModel},
	{Verb: "policy", Aliases: []string{"mode"}, Category: CategoryAIAndPolicy, Usage: ":policy [observe|propose|auto-safe]", Summary: "Session policy mode", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"observe", "propose", "auto-safe"}},
	{Verb: "ctx", Aliases: []string{"context", "contexts"}, Category: CategoryAIAndPolicy, Usage: ":ctx [name]", Summary: "Switch kubeconfig context", TakesArgs: true, ArgKind: ArgCtx},
	{Verb: "audit", Category: CategoryAIAndPolicy, Usage: ":audit", Summary: "Mutation & policy audit log"},
	{Verb: "undo", Category: CategoryAIAndPolicy, Usage: ":undo [<id>|--list]", Summary: "Dry-run or apply rollback", TakesArgs: true, ArgKind: ArgUndo, StaticArgs: []string{"--list"}},
	{Verb: "new", Aliases: []string{"clear"}, Category: CategoryAIAndPolicy, Usage: ":new | :clear", Summary: "Start fresh Kopilot session"},
	{Verb: "skills", Category: CategoryAIAndPolicy, Usage: ":skills", Summary: "Loaded Kopilot skills"},
	{Verb: "sessions", Aliases: []string{"session"}, Category: CategoryAIAndPolicy, Usage: ":sessions | :session <id>", Summary: "List or switch Kopilot session"},

	// Workspace layout controls
	{Verb: "split", Category: CategoryWorkspace, Usage: ":split <25..80|reset>", Summary: "Resize left/right split", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"reset", "50", "62", "70", "75"}},
	{Verb: "mouse", Category: CategoryWorkspace, Usage: ":mouse [on|off]", Summary: "Toggle terminal mouse mode", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"on", "off"}},
	{Verb: "cols", Category: CategoryWorkspace, Usage: ":cols [+col|-col|set|reset|save]", Summary: "Customize or save table columns", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"reset", "save"}},
	{Verb: "sort", Category: CategoryWorkspace, Usage: ":sort <col> [asc|desc]", Summary: "Sort table by column", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"asc", "desc"}},
	{Verb: "copy", Category: CategoryWorkspace, Usage: ":copy [code|last|all|view]", Summary: "Copy pane/reply/code", TakesArgs: true, ArgKind: ArgStatic, StaticArgs: []string{"code", "last", "all", "view"}},
}

// CommandSpecs returns a defensive copy of the declarative ":" command registry.
func CommandSpecs() []CommandSpec {
	out := make([]CommandSpec, len(commandSpecs))
	for i, sp := range commandSpecs {
		cp := sp
		cp.Aliases = slices.Clone(sp.Aliases)
		cp.StaticArgs = slices.Clone(sp.StaticArgs)
		out[i] = cp
	}
	return out
}

// PaletteCacheData holds in-memory completion data sampled without network calls.
type PaletteCacheData struct {
	Contexts        []string
	KopilotProfiles []string
	RouterProfiles  []string
	Namespaces      []string
	Targets         []string
}

// PaletteCandidate represents one completion item in Stage 1 (verb) or Stage 2 (argument).
type PaletteCandidate struct {
	Text                  string
	Usage                 string
	Description           string
	Category              CommandCategory
	TakesArgs             bool
	NeedsSpaceAfterAccept bool
}

// PaletteMatch holds ranked completion candidates, selection index, and prefix-safe ghost suffix.
type PaletteMatch struct {
	Stage       int
	ActiveToken string
	Candidates  []PaletteCandidate
	Selected    int
	GhostSuffix string
}

type candidateSeed struct {
	text       string
	usage      string
	desc       string
	category   CommandCategory
	takesArgs  bool
	needsSpace bool
}

// MatchPalette computes Stage-1 verb or Stage-2 argument candidates purely from in-memory data.
func MatchPalette(input string, cursor int, cache PaletteCacheData) PaletteMatch {
	raw := strings.TrimPrefix(strings.TrimLeft(input, " \t"), ":")
	hasLeadingSpaceOnly := strings.TrimSpace(raw) == ""
	hasSpace := strings.ContainsAny(raw, " \t")

	if hasLeadingSpaceOnly || !hasSpace {
		token := strings.TrimSpace(raw)
		cands := matchStage1(token)
		sel := clampIndex(cursor, len(cands))
		ghost := ""
		if len(cands) > 0 && (token != "" || sel > 0) {
			ghost = computeGhostSuffix(cands[sel].Text, token)
		}
		return PaletteMatch{
			Stage:       1,
			ActiveToken: token,
			Candidates:  cands,
			Selected:    sel,
			GhostSuffix: ghost,
		}
	}

	words := strings.Fields(raw)
	hasTrailingSpace := len(raw) > 0 && (raw[len(raw)-1] == ' ' || raw[len(raw)-1] == '\t')
	verb := strings.ToLower(words[0])
	args := words[1:]
	if hasTrailingSpace {
		args = append(args, "")
	}
	activeToken := args[len(args)-1]
	prevArgs := args[:len(args)-1]

	seeds := stage2SeedPool(verb, prevArgs, cache)
	cands := rankCandidateSeeds(seeds, activeToken)
	sel := clampIndex(cursor, len(cands))
	ghost := ""
	if len(cands) > 0 {
		ghost = computeGhostSuffix(cands[sel].Text, activeToken)
	}
	return PaletteMatch{
		Stage:       2,
		ActiveToken: activeToken,
		Candidates:  cands,
		Selected:    sel,
		GhostSuffix: ghost,
	}
}

func computeGhostSuffix(candidate, token string) string {
	if candidate == "" {
		return ""
	}
	if token == "" {
		return candidate
	}
	if len(candidate) <= len(token) {
		return ""
	}
	if !strings.HasPrefix(strings.ToLower(candidate), strings.ToLower(token)) {
		return ""
	}
	// Commands and cached identifiers are ASCII/UTF-8 prefixes; guard rune parity for slicing safety.
	candRunes := []rune(candidate)
	tokRunes := []rune(token)
	if len(candRunes) <= len(tokRunes) {
		return ""
	}
	if !strings.EqualFold(string(candRunes[:len(tokRunes)]), token) {
		return ""
	}
	return string(candRunes[len(tokRunes):])
}

func matchStage1(query string) []PaletteCandidate {
	var seeds []candidateSeed
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		seeds = make([]candidateSeed, 0, len(commandSpecs))
		for _, sp := range commandSpecs {
			seeds = append(seeds, candidateSeed{
				text:      sp.Verb,
				usage:     sp.Usage,
				desc:      sp.Summary,
				category:  sp.Category,
				takesArgs: sp.TakesArgs,
			})
		}
		return rankCandidateSeeds(seeds, "")
	}

	seen := make(map[string]bool, len(commandSpecs))
	for _, sp := range commandSpecs {
		_, _, okVerb := fuzzyMatchScore(sp.Verb, q)
		if okVerb {
			if !seen[sp.Verb] {
				seen[sp.Verb] = true
				seeds = append(seeds, candidateSeed{
					text:      sp.Verb,
					usage:     sp.Usage,
					desc:      sp.Summary,
					category:  sp.Category,
					takesArgs: sp.TakesArgs,
				})
			}
			continue
		}
		for _, alias := range sp.Aliases {
			if _, _, okAlias := fuzzyMatchScore(alias, q); okAlias {
				if !seen[alias] {
					seen[alias] = true
					seeds = append(seeds, candidateSeed{
						text:      alias,
						usage:     sp.Usage,
						desc:      fmt.Sprintf("%s (alias for :%s)", sp.Summary, sp.Verb),
						category:  sp.Category,
						takesArgs: sp.TakesArgs,
					})
				}
				break
			}
		}
	}
	return rankCandidateSeeds(seeds, q)
}

func stage2SeedPool(verb string, prevArgs []string, cache PaletteCacheData) []candidateSeed {
	if len(prevArgs) > 0 {
		last := prevArgs[len(prevArgs)-1]
		if last == "-n" || last == "--namespace" {
			return stringPoolSeeds(cache.Namespaces, CategoryResources, "Namespace scope")
		}
		if (verb == "flows" || verb == "hubble") && last == "--verdict" {
			return stringPoolSeeds([]string{"DROPPED", "FORWARDED", "AUDIT", "ERROR"}, CategoryInspection, "Hubble flow verdict")
		}
		if isValueTakingFlag(last) {
			return nil
		}
	}

	sp, ok := lookupCommandSpec(verb)
	if !ok {
		return nil
	}

	posArgs := filterPositionalArgs(prevArgs)
	switch sp.ArgKind {
	case ArgModel:
		switch len(posArgs) {
		case 0:
			seeds := []candidateSeed{
				{text: "kopilot", desc: "Switch System-2 Kopilot profile", category: sp.Category, needsSpace: true},
				{text: "router", desc: "Switch System-1 Router profile or off", category: sp.Category, needsSpace: true},
			}
			seeds = append(seeds, stringPoolSeeds(cache.KopilotProfiles, sp.Category, "Kopilot profile")...)
			return seeds
		case 1:
			switch strings.ToLower(posArgs[0]) {
			case "kopilot":
				return stringPoolSeeds(cache.KopilotProfiles, sp.Category, "Kopilot profile")
			case "router":
				seeds := stringPoolSeeds(cache.RouterProfiles, sp.Category, "Router profile")
				seeds = append(seeds, candidateSeed{text: "off", desc: "Disable System-1 Router", category: sp.Category})
				return seeds
			}
		}
		return nil
	case ArgStatic:
		if len(posArgs) == 0 {
			return stringPoolSeeds(sp.StaticArgs, sp.Category, sp.Summary)
		}
		if sp.Verb == "dash" && len(posArgs) == 1 && strings.EqualFold(posArgs[0], "topo") {
			return stringPoolSeeds(cache.Targets, CategoryInspection, "Topology target")
		}
		if sp.Verb == "dash" && len(posArgs) == 1 && strings.EqualFold(posArgs[0], "sre") && !hasFlagInArgs(prevArgs, "--all") {
			return []candidateSeed{
				{text: "--all", desc: "Include posture & upgrade advisories", category: sp.Category},
			}
		}
		return nil
	case ArgNone:
		if sp.Verb == "upgrade-check" && len(posArgs) == 0 && !hasFlagInArgs(prevArgs, "--target-version") {
			return []candidateSeed{
				{text: "--target-version", desc: "Target Kubernetes minor version (e.g. 1.34)", category: sp.Category, needsSpace: true},
			}
		}
	case ArgCtx:
		if len(posArgs) == 0 {
			return stringPoolSeeds(cache.Contexts, sp.Category, "Kubeconfig context")
		}
	case ArgNS:
		if len(posArgs) == 0 {
			return stringPoolSeeds(cache.Namespaces, sp.Category, "Cluster namespace")
		}
	case ArgTarget:
		if len(posArgs) == 0 {
			return stringPoolSeeds(cache.Targets, sp.Category, "Target resource")
		}
	case ArgUndo:
		if len(posArgs) == 0 {
			return stringPoolSeeds(sp.StaticArgs, sp.Category, "List undoable records")
		}
	}
	return nil
}

func lookupCommandSpec(verb string) (CommandSpec, bool) {
	v := strings.ToLower(strings.TrimSpace(verb))
	for _, sp := range commandSpecs {
		if sp.Verb == v {
			return sp, true
		}
		for _, al := range sp.Aliases {
			if al == v {
				return sp, true
			}
		}
	}
	return CommandSpec{}, false
}

func isValueTakingFlag(tok string) bool {
	switch tok {
	case "-n", "--namespace", "-c", "--container",
		"--since", "--tail", "--target-version",
		"--verdict", "--limit", "--sort", "--cols":
		return true
	default:
		return false
	}
}

func hasFlagInArgs(args []string, flag string) bool {
	prefix := flag + "="
	for _, tok := range args {
		if tok == flag || strings.HasPrefix(tok, prefix) {
			return true
		}
	}
	return false
}

func filterPositionalArgs(prevArgs []string) []string {
	var pos []string
	skipNext := false
	for _, tok := range prevArgs {
		if skipNext {
			skipNext = false
			continue
		}
		if isValueTakingFlag(tok) {
			skipNext = true
			continue
		}
		if strings.HasPrefix(tok, "-") {
			continue
		}
		pos = append(pos, tok)
	}
	return pos
}

func stringPoolSeeds(items []string, cat CommandCategory, desc string) []candidateSeed {
	seen := make(map[string]bool, len(items))
	out := make([]candidateSeed, 0, len(items))
	for _, raw := range items {
		clean := strings.TrimSpace(SanitizeInline(raw))
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		out = append(out, candidateSeed{
			text:     clean,
			desc:     desc,
			category: cat,
		})
	}
	return out
}

func rankCandidateSeeds(seeds []candidateSeed, query string) []PaletteCandidate {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		out := make([]PaletteCandidate, 0, len(seeds))
		for _, sd := range seeds {
			out = append(out, PaletteCandidate{
				Text:                  sd.text,
				Usage:                 sd.usage,
				Description:           sd.desc,
				Category:              sd.category,
				TakesArgs:             sd.takesArgs,
				NeedsSpaceAfterAccept: sd.needsSpace,
			})
		}
		return out
	}

	type scoredFuzzy struct {
		cand  PaletteCandidate
		score int
	}
	var exact []PaletteCandidate
	var prefix []PaletteCandidate
	var fuzzy []scoredFuzzy

	for _, sd := range seeds {
		isPrefix, score, ok := fuzzyMatchScore(sd.text, q)
		if !ok {
			continue
		}
		c := PaletteCandidate{
			Text:                  sd.text,
			Usage:                 sd.usage,
			Description:           sd.desc,
			Category:              sd.category,
			TakesArgs:             sd.takesArgs,
			NeedsSpaceAfterAccept: sd.needsSpace,
		}
		switch {
		case strings.EqualFold(sd.text, q):
			exact = append(exact, c)
		case isPrefix:
			prefix = append(prefix, c)
		default:
			fuzzy = append(fuzzy, scoredFuzzy{cand: c, score: score})
		}
	}

	slices.SortStableFunc(fuzzy, func(a, b scoredFuzzy) int {
		if a.score != b.score {
			return b.score - a.score
		}
		return 0
	})

	out := make([]PaletteCandidate, 0, len(exact)+len(prefix)+len(fuzzy))
	out = append(out, exact...)
	out = append(out, prefix...)
	for _, f := range fuzzy {
		out = append(out, f.cand)
	}
	return out
}

func fuzzyMatchScore(candidate, lowerQuery string) (bool, int, bool) {
	cand := strings.ToLower(candidate)
	if lowerQuery == "" {
		return true, 0, true
	}
	if strings.HasPrefix(cand, lowerQuery) {
		return true, 1000, true
	}
	candRunes := []rune(cand)
	qRunes := []rune(lowerQuery)
	qi := 0
	score := 0
	prevMatch := -2
	for ci, r := range candRunes {
		if qi >= len(qRunes) {
			break
		}
		if r == qRunes[qi] {
			if ci == prevMatch+1 {
				score += 15
			} else {
				score += 5
			}
			if ci == 0 || candRunes[ci-1] == '-' || candRunes[ci-1] == '/' {
				score += 10
			}
			score -= ci
			prevMatch = ci
			qi++
		}
	}
	if qi < len(qRunes) {
		return false, 0, false
	}
	return false, score, true
}

// AcceptCommandCompletion applies the selected completion candidate into input cleanly.
func AcceptCommandCompletion(input string, match PaletteMatch) (string, bool) {
	if len(match.Candidates) == 0 {
		return input, false
	}
	sel := clampIndex(match.Selected, len(match.Candidates))
	cand := match.Candidates[sel]

	trimmedLeft := strings.TrimLeft(input, " \t")
	hasColon := strings.HasPrefix(trimmedLeft, ":")
	colonPrefix := ""
	if hasColon {
		colonPrefix = ":"
	}

	if match.Stage == 1 {
		out := colonPrefix + cand.Text
		if cand.TakesArgs {
			out += " "
		}
		return out, true
	}

	raw := strings.TrimPrefix(trimmedLeft, ":")
	hasTrailingSpace := len(raw) > 0 && (raw[len(raw)-1] == ' ' || raw[len(raw)-1] == '\t')
	words := strings.Fields(raw)
	if len(words) == 0 {
		return input, false
	}

	prefixTokens := words
	if !hasTrailingSpace {
		prefixTokens = words[:len(words)-1]
	}
	out := colonPrefix + strings.Join(prefixTokens, " ") + " " + cand.Text
	if cand.NeedsSpaceAfterAccept {
		out += " "
	}
	return out, true
}

// ResolveCommandSubmit resolves raw input on Enter, accepting the highlighted candidate when the
// user navigated the palette or when a visible prefix match applies, and reports whether the
// command bar should stay open for multi-token Stage-2 arguments (e.g. ":model kopilot ").
func ResolveCommandSubmit(input string, cursor int, navigated bool, cache PaletteCacheData) (string, bool) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" && !navigated {
		return "", false
	}
	match := MatchPalette(input, cursor, cache)
	if len(match.Candidates) == 0 {
		return trimmed, false
	}
	sel := clampIndex(match.Selected, len(match.Candidates))
	cand := match.Candidates[sel]
	shouldAccept := navigated || (match.ActiveToken != "" &&
		!strings.EqualFold(cand.Text, match.ActiveToken) &&
		strings.HasPrefix(strings.ToLower(cand.Text), strings.ToLower(match.ActiveToken)))
	if !shouldAccept {
		return trimmed, false
	}
	next, ok := AcceptCommandCompletion(input, match)
	if !ok {
		return trimmed, false
	}
	if match.Stage == 2 && cand.NeedsSpaceAfterAccept {
		return next, true
	}
	return strings.TrimSpace(next), false
}

// FormatGhostSuffix styles the prefix-safe completion preview using dim SGR styling.
func FormatGhostSuffix(suffix string, theme Theme) string {
	clean := SanitizeInline(suffix)
	if clean == "" {
		return ""
	}
	return lipgloss.NewStyle().
		Foreground(lipgloss.Color(theme.Palette().SubtleFg)).
		Faint(true).
		Render(clean)
}

// RenderCommandPalettePopup renders a bounded completion popup capped at min(6, maxRows).
func RenderCommandPalettePopup(match PaletteMatch, theme Theme, width, maxRows int) []string {
	if len(match.Candidates) == 0 || width <= 0 || maxRows <= 0 {
		return nil
	}
	capRows := min(MaxCommandPaletteRows, maxRows)
	pal := theme.Palette()

	framed := width >= 24 && capRows >= 4
	itemCap := capRows
	innerW := width
	if framed {
		itemCap = capRows - 2
		innerW = width - 4
	}
	start := tableWindowStart(match.Selected, len(match.Candidates), itemCap)
	end := min(start+itemCap, len(match.Candidates))

	selStyle := lipgloss.NewStyle().
		Foreground(lipgloss.Color(theme.TableCursorFg)).
		Background(lipgloss.Color(theme.TableCursorBg)).
		Bold(true)
	nameStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true)
	descStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))

	rows := make([]string, 0, end-start)
	for i := start; i < end; i++ {
		c := match.Candidates[i]
		name := SanitizeInline(c.Text)
		if c.TakesArgs || c.NeedsSpaceAfterAccept {
			name += " "
		}
		desc := SanitizeInline(c.Description)
		var line string
		if i == match.Selected {
			txt := "▸ " + name
			if desc != "" && innerW >= 22 {
				txt += " — " + desc
			}
			line = selStyle.Render(fitPlainCell(txt, innerW))
		} else {
			left := nameStyle.Render("  " + name)
			if desc != "" && innerW >= 22 {
				rem := max(innerW-lipgloss.Width(left)-1, 0)
				if rem > 0 {
					left += " " + descStyle.Render(fitPlainCell(desc, rem))
				}
			}
			line = fitANSICell(left, innerW)
		}
		rows = append(rows, StripNonSGR(line))
	}

	if framed {
		title := fmt.Sprintf("Commands (Stage %d · %d)", match.Stage, len(match.Candidates))
		if match.Stage == 2 {
			title = fmt.Sprintf("Arguments (%d)", len(match.Candidates))
		}
		return renderBoxCard(title, rows, theme.BorderFocus, theme, width)
	}
	out := make([]string, len(rows))
	for i, r := range rows {
		out[i] = clipToWidth(r, width)
	}
	return out
}

// RenderHelpCommands builds categorized "Commands (:)" Help reference lines from CommandSpecs.
func RenderHelpCommands(theme Theme, width, maxLines int) []string {
	if width < 12 || maxLines <= 0 {
		return nil
	}
	pal := theme.Palette()
	headStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.TitleFg)).Background(lipgloss.Color(theme.TitleBg)).Bold(true)
	catStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.BorderFocus)).Bold(true)
	cmdStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(theme.Fg)).Bold(true)
	descStyle := lipgloss.NewStyle().Foreground(lipgloss.Color(pal.MutedFg))

	lines := []string{
		headStyle.Render(fitPlainCell("Commands (:)", width)),
	}

	appendEntry := func(usage, summary string) {
		leftW := min(17, max(width/2-1, 8))
		left := cmdStyle.Render(fitPlainCell("  "+usage, leftW))
		right := descStyle.Render(fitPlainCell(summary, max(width-leftW-1, 1)))
		lines = append(lines, fitANSICell(left+" "+right, width))
	}

	// Render curated groups backed dynamically by commandSpecs while staying concise for Help columns.
	lines = append(lines, catStyle.Render(fitPlainCell(string(CategoryAIAndPolicy), width)))
	for _, sp := range commandSpecs {
		if sp.Category == CategoryAIAndPolicy {
			name := sp.Verb
			switch sp.Verb {
			case "policy":
				name = "policy / mode"
			case "new":
				name = "new / clear"
			}
			appendEntry(name, sp.Summary)
		}
	}

	lines = append(lines, "", catStyle.Render(fitPlainCell(string(CategoryWorkspace)+" & "+string(CategoryCockpits), width)))
	for _, sp := range commandSpecs {
		if sp.Category == CategoryCockpits || sp.Category == CategoryWorkspace {
			appendEntry(sp.Verb, sp.Summary)
		}
	}

	lines = append(lines, "", catStyle.Render(fitPlainCell(string(CategoryInspection), width)))
	var insp []string
	for _, sp := range commandSpecs {
		if sp.Category == CategoryInspection {
			insp = append(insp, sp.Verb)
		}
	}
	for i := 0; i < len(insp); i += 4 {
		chunk := insp[i:min(i+4, len(insp))]
		lines = append(lines, fitANSICell("  "+descStyle.Render(strings.Join(chunk, "  ")), width))
	}

	lines = append(lines, "", catStyle.Render(fitPlainCell(string(CategoryResources), width)))
	var resVerbs []string
	for _, sp := range commandSpecs {
		if sp.Category == CategoryResources {
			resVerbs = append(resVerbs, sp.Verb)
		}
	}
	maxW := max(width-2, 1)
	var lineVerbs []string
	curW := 0
	for _, v := range resVerbs {
		addW := len(v)
		if curW > 0 {
			addW += 2
		}
		if curW > 0 && curW+addW > maxW {
			lines = append(lines, fitANSICell("  "+descStyle.Render(strings.Join(lineVerbs, "  ")), width))
			lineVerbs = lineVerbs[:0]
			curW = 0
		}
		lineVerbs = append(lineVerbs, v)
		if curW == 0 {
			curW = len(v)
		} else {
			curW += 2 + len(v)
		}
	}
	if len(lineVerbs) > 0 {
		lines = append(lines, fitANSICell("  "+descStyle.Render(strings.Join(lineVerbs, "  ")), width))
	}

	if len(lines) > maxLines {
		return lines[:maxLines]
	}
	return lines
}

// CommandHistory stores bounded in-memory session ":" command entries without disk persistence.
type CommandHistory struct {
	entries []string
	idx     int
	init    bool
}

func (h *CommandHistory) ensureInit() {
	if !h.init {
		h.idx = -1
		h.init = true
	}
}

// Idx returns the active history browsing index (-1 when not browsing history).
func (h *CommandHistory) Idx() int {
	h.ensureInit()
	return h.idx
}

// Len returns the number of stored session history entries.
func (h *CommandHistory) Len() int {
	return len(h.entries)
}

// ResetBrowse exits history recall mode cleanly without discarding recorded entries.
func (h *CommandHistory) ResetBrowse() {
	h.init = true
	h.idx = -1
}

// Record stores a normalized non-empty command, deduplicating consecutive repeats up to MaxCommandHistory.
func (h *CommandHistory) Record(raw string) {
	h.ensureInit()
	clean := strings.TrimSpace(SanitizeInline(raw))
	clean = strings.TrimPrefix(clean, ":")
	clean = strings.TrimSpace(clean)
	if clean == "" {
		h.idx = -1
		return
	}
	if n := len(h.entries); n > 0 && h.entries[n-1] == clean {
		h.idx = -1
		return
	}
	h.entries = append(h.entries, clean)
	if len(h.entries) > MaxCommandHistory {
		h.entries = append([]string(nil), h.entries[len(h.entries)-MaxCommandHistory:]...)
	}
	h.idx = -1
}

// StepUp enters history browsing on empty input or steps to an older entry when already browsing.
func (h *CommandHistory) StepUp(inputEmpty bool) (string, bool) {
	h.ensureInit()
	if len(h.entries) == 0 {
		return "", false
	}
	if h.idx == -1 {
		if !inputEmpty {
			return "", false
		}
		h.idx = len(h.entries) - 1
		return h.entries[h.idx], true
	}
	if h.idx > 0 {
		h.idx--
	}
	return h.entries[h.idx], true
}

// StepDown advances toward newer entries and clears to "" (idx = -1) when stepping past newest.
func (h *CommandHistory) StepDown() (val string, exited bool, handled bool) {
	h.ensureInit()
	if h.idx == -1 {
		return "", false, false
	}
	if h.idx+1 < len(h.entries) {
		h.idx++
		return h.entries[h.idx], false, true
	}
	h.idx = -1
	return "", true, true
}
