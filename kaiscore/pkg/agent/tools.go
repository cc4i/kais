package agent

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"google.golang.org/adk/v2/agent"
	"google.golang.org/adk/v2/tool"
	"google.golang.org/adk/v2/tool/functiontool"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/graph"
	"github.com/cc4i/kais/kaiscore/pkg/health"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/signals"
)

const (
	maxListRowsForModel = 50
	maxResourceJSON     = 16 * 1024
	defaultTailLines    = 200
	maxTailLines        = 2000
	maxSummaryItems     = 10
)

// sessionContext is the per-runtime live state shared by tools and callbacks. The active
// context and reader are always read from the single-owner ContextManager when present.
type sessionContext struct {
	// toolMu serializes intra-turn tool execution (ADK runs parallel calls concurrently).
	toolMu sync.Mutex

	mu             sync.Mutex
	ctxMgr         engine.ContextManager
	reader         engine.ClusterReader
	clusterCtx     string
	defaultNS      string
	captured       *engine.ViewSpec
	autoSwitch     bool
	suggestedChips []engine.ActionChip
	patchLatched   bool
}

func (s *sessionContext) ContextEpoch() uint64 {
	if ep, ok := s.ctxMgr.(engine.ContextEpochProvider); ok {
		return ep.ContextEpoch()
	}
	return 0
}

func (s *sessionContext) Current() (string, engine.ClusterReader, error) {
	if s.ctxMgr != nil {
		return s.ctxMgr.Current()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reader == nil {
		return s.clusterCtx, nil, errors.New("no cluster reader configured")
	}
	return s.clusterCtx, s.reader, nil
}

func (s *sessionContext) ClusterContext() string {
	if s.ctxMgr != nil {
		return s.ctxMgr.CurrentContext()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clusterCtx
}

func (s *sessionContext) resetTurn(ns string, allowPatch bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaultNS = ns
	s.captured = nil
	s.autoSwitch = false
	s.suggestedChips = nil
	s.patchLatched = allowPatch
}

func (s *sessionContext) setPatchLatched(allow bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.patchLatched = allow
}

func (s *sessionContext) patchToolsLatched() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.patchLatched
}

func (s *sessionContext) namespace() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.defaultNS
}

func (s *sessionContext) setNamespace(ns string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaultNS = ns
}

func (s *sessionContext) capture(v *engine.ViewSpec, autoSwitch bool, chip *engine.ActionChip) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captured = v
	if autoSwitch {
		s.autoSwitch = true
	}
	if chip != nil && strings.TrimSpace(chip.Command) != "" {
		dup := false
		for _, existing := range s.suggestedChips {
			if existing.Command == chip.Command {
				dup = true
				break
			}
		}
		if !dup && len(s.suggestedChips) < 4 {
			cp := *chip
			cp.Hotkey = fmt.Sprintf("%d", len(s.suggestedChips)+1)
			s.suggestedChips = append(s.suggestedChips, cp)
		}
	}
}

func (s *sessionContext) clearCapturedKeepAutoSwitch(autoSwitch bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captured = nil
	if autoSwitch {
		s.autoSwitch = true
	}
}

func (s *sessionContext) takeCaptured() (*engine.ViewSpec, bool, []engine.ActionChip) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.captured
	auto := s.autoSwitch
	chips := append([]engine.ActionChip(nil), s.suggestedChips...)
	s.captured = nil
	s.autoSwitch = false
	s.suggestedChips = nil
	return v, auto, chips
}

type toolDeps struct {
	sc       *sessionContext
	scrubber *redact.Scrubber
	gate     *policy.Gate
	hitl     *hitlBridge
}

func (d toolDeps) policyFor(ctxName string) engine.PolicyMode {
	if d.gate == nil {
		return engine.PolicyObserve
	}
	return d.gate.EffectiveMode(ctxName)
}

func (d toolDeps) capture(v *engine.ViewSpec, autoSwitch bool, chip *engine.ActionChip) {
	if d.hitl != nil && d.hitl.hasPending() {
		return
	}
	scrubViewSpec(v, d.scrubber)
	d.sc.capture(v, autoSwitch, chip)
}

// scopedNamespace resolves the namespace for a tool call: cluster-scoped kinds clear it,
// otherwise the explicit argument wins over the turn's workspace namespace.
func (d toolDeps) scopedNamespace(gvr engine.GVR, explicit string, required bool) (string, error) {
	if engine.IsClusterScopedGVR(gvr) {
		return "", nil
	}
	ns := strings.TrimSpace(explicit)
	if ns == "" {
		ns = d.sc.namespace()
	}
	if required && ns == "" {
		return "", fmt.Errorf("namespace is required for namespaced resource %s", gvr.Resource)
	}
	return ns, nil
}

type emptyArgs struct{}

type switchContextArgs struct {
	Context string `json:"context" jsonschema:"name of a context already configured in local kubeconfig"`
}

type listResourcesArgs struct {
	Resource      string `json:"resource" jsonschema:"resource kind, plural, or short name (nodes, pods, deploy, svc, ...)"`
	Namespace     string `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace"`
	AllNamespaces bool   `json:"allNamespaces,omitempty" jsonschema:"list across all namespaces"`
	LabelSelector string `json:"labelSelector,omitempty" jsonschema:"optional Kubernetes label selector"`
	FieldSelector string `json:"fieldSelector,omitempty" jsonschema:"optional Kubernetes field selector (for example involvedObject.name=pod-0)"`
}

type getResourceArgs struct {
	Resource  string `json:"resource" jsonschema:"resource kind, plural, or short name"`
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace; ignored for cluster-scoped kinds"`
	Name      string `json:"name" jsonschema:"object name"`
}

type podLogsArgs struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"pod namespace; defaults to the workspace namespace"`
	Pod       string `json:"pod" jsonschema:"pod name"`
	Container string `json:"container,omitempty" jsonschema:"optional container name"`
	TailLines int64  `json:"tailLines,omitempty" jsonschema:"lines to tail (default 200, max 2000)"`
	Previous  bool   `json:"previous,omitempty" jsonschema:"read logs of the previous container instance"`
}

type namespaceArgs struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace (empty = all)"`
}

type healthToolArgs struct {
	Namespace string   `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace (empty = all)"`
	Analyzers []string `json:"analyzers,omitempty" jsonschema:"optional subset of canonical analyzer names to run instead of all 21 analyzers"`
}

type perfToolArgs struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace"`
	Workload  string `json:"workload" jsonschema:"workload (deployment/statefulset/daemonset) name"`
}

type blastToolArgs struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace"`
	Resource  string `json:"resource" jsonschema:"resource kind, plural, or short name"`
	Name      string `json:"name" jsonschema:"object name"`
	Direction string `json:"direction,omitempty" jsonschema:"top-down (default) or bottom-up"`
}

type patchToolArgs struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace"`
	Resource  string `json:"resource" jsonschema:"resource kind, plural, or short name"`
	Name      string `json:"name" jsonschema:"object name"`
	PatchJSON string `json:"patchJson" jsonschema:"JSON patch document (object for merge/strategic; RFC 6902 array for json)"`
	PatchType string `json:"patchType,omitempty" jsonschema:"patch strategy: merge (default RFC 7396), strategic (Strategic Merge Patch for built-in k8s array merges like containers/volumes/ports), or json (RFC 6902 JSON Patch array)"`
}

type dataplaneSignalsArgs struct {
	Namespace string   `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace"`
	Workload  string   `json:"workload,omitempty" jsonschema:"optional workload name to scope target pods and nodes"`
	NodeNames []string `json:"nodeNames,omitempty" jsonschema:"optional target node names"`
}

type networkFlowsArgs struct {
	Namespace string `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace"`
	Workload  string `json:"workload,omitempty" jsonschema:"optional workload name filter"`
	Pod       string `json:"pod,omitempty" jsonschema:"optional pod name filter"`
	Verdict   string `json:"verdict,omitempty" jsonschema:"optional verdict filter: DROPPED, FORWARDED, ERROR, or AUDIT"`
	Limit     int    `json:"limit,omitempty" jsonschema:"maximum flows to return (default 50, max 200)"`
}

type acceleratorSignalsArgs struct {
	Namespace string   `json:"namespace,omitempty" jsonschema:"namespace; defaults to the workspace namespace (empty = all)"`
	Kind      string   `json:"kind,omitempty" jsonschema:"optional accelerator kind filter: nvidia-gpu, nvidia-mig, google-tpu, amd-gpu, or habana-gaudi"`
	Workload  string   `json:"workload,omitempty" jsonschema:"optional workload name to scope target pods and nodes"`
	NodeNames []string `json:"nodeNames,omitempty" jsonschema:"optional target node names"`
}

func truncateUTF8(s string, limit int) (string, bool) {
	if len(s) <= limit {
		return s, false
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut], true
}

func resourceTitle(gvr engine.GVR, ns, ctxName string) string {
	name := strings.ToUpper(gvr.Resource)
	switch {
	case engine.IsClusterScopedGVR(gvr) && ctxName != "":
		return fmt.Sprintf("%s (%s)", name, ctxName)
	case engine.IsClusterScopedGVR(gvr):
		return name
	case ns == "":
		return name + " (all namespaces)"
	default:
		return fmt.Sprintf("%s (%s)", name, ns)
	}
}

// buildTools constructs the static read-only and context-switching ADK function tools.
// Patch tools (propose_resource_patch and apply_resource_patch) are exposed dynamically
// by policyPatchToolset.
func buildTools(d toolDeps) ([]tool.Tool, error) {
	var tools []tool.Tool
	add := func(t tool.Tool, err error) error {
		if err != nil {
			return err
		}
		tools = append(tools, t)
		return nil
	}

	contextsView := func(infos []engine.ContextInfo) *engine.ViewSpec {
		return engine.FormatContextsView("Kube Contexts", "Local kubeconfig contexts (switching is limited to these)", infos, d.policyFor, engine.TierSystem2Deep, "")
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "list_kube_contexts",
		Description: "List contexts already configured in the user's local kubeconfig, with the active context and effective policy mode. Never returns credentials.",
	}, func(_ agent.Context, _ emptyArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		if d.sc.ctxMgr == nil {
			cur := d.sc.ClusterContext()
			return map[string]any{"activeContext": cur, "contexts": []any{map[string]any{"name": cur, "active": true, "policyMode": string(d.policyFor(cur))}}, "switchingAvailable": false}, nil
		}
		infos, err := d.sc.ctxMgr.ListContexts()
		if err != nil {
			return nil, err
		}
		out := make([]any, 0, len(infos))
		for _, i := range infos {
			out = append(out, map[string]any{"name": i.Name, "cluster": i.Cluster, "active": i.Active, "policyMode": string(d.policyFor(i.Name))})
		}
		d.capture(contextsView(infos), false, &engine.ActionChip{Label: "Contexts", Command: ":ctx", Tier: engine.TierLocalFast})
		return map[string]any{"activeContext": d.sc.ClusterContext(), "contexts": out, "switchingAvailable": true}, nil
	})); err != nil {
		return nil, fmt.Errorf("build list_kube_contexts tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "switch_kube_context",
		Description: "Switch the active Kubernetes context to one already configured in local kubeconfig. Arbitrary URLs or unknown names are rejected. Policy mode is re-evaluated for the new context.",
	}, func(_ agent.Context, args switchContextArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		if d.sc.ctxMgr == nil {
			return nil, errors.New("context switching unavailable: no local kubeconfig context manager configured")
		}
		if _, err := d.sc.ctxMgr.SwitchContext(args.Context); err != nil {
			return nil, err
		}
		if d.hitl != nil {
			d.hitl.invalidate("context-switched")
		}
		name := d.sc.ctxMgr.CurrentContext()
		d.sc.setNamespace("")
		d.sc.clearCapturedKeepAutoSwitch(true)
		if infos, err := d.sc.ctxMgr.ListContexts(); err == nil {
			d.capture(contextsView(infos), true, nil)
		}
		return map[string]any{"switched": true, "activeContext": name, "policyMode": string(d.policyFor(name))}, nil
	})); err != nil {
		return nil, fmt.Errorf("build switch_kube_context tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "list_resources",
		Description: "List Kubernetes resources (nodes, pods, deployments, services, events, or any kind) in the active context with optional labelSelector and fieldSelector. Cluster-scoped kinds ignore namespace.",
	}, func(ctx agent.Context, args listResourcesArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		ctxName, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		gvr, err := reader.ResolveGVR(ctx, args.Resource)
		if err != nil {
			return nil, err
		}
		ns := ""
		if !args.AllNamespaces {
			ns, _ = d.scopedNamespace(gvr, args.Namespace, false)
		}
		docs, err := reader.List(ctx, gvr, engine.ListOptions{
			Namespace:     ns,
			LabelSelector: args.LabelSelector,
			FieldSelector: args.FieldSelector,
		})
		if err != nil {
			return nil, err
		}
		view := engine.FormatResourceTableWithOptions(resourceTitle(gvr, ns, ctxName), gvr, docs, engine.ResourceTableOptions{
			Tier:          engine.TierSystem2Deep,
			AllNamespaces: ns == "" && !engine.IsClusterScopedGVR(gvr),
			Namespace:     ns,
			ScrubCell: func(_, val string) string {
				if d.scrubber == nil {
					return val
				}
				return d.scrubber.ScrubText(val)
			},
		})
		chipCmd := ":" + gvr.Resource
		if !engine.IsClusterScopedGVR(gvr) {
			if ns != "" {
				chipCmd += " -n " + ns
			} else if args.AllNamespaces {
				chipCmd += " -A"
			}
		}
		d.capture(view, false, &engine.ActionChip{Label: "View " + gvr.Resource, Command: chipCmd, Tier: engine.TierLocalFast})
		cols := make([]string, 0, len(view.Columns))
		for _, c := range view.Columns {
			cols = append(cols, c.Name)
		}
		rows := make([][]string, 0, maxListRowsForModel)
		for i, r := range view.Rows {
			if i >= maxListRowsForModel {
				break
			}
			scrubbed := make([]string, len(r.Cells))
			for j, cell := range r.Cells {
				if d.scrubber != nil {
					scrubbed[j] = d.scrubber.ScrubText(cell)
				} else {
					scrubbed[j] = cell
				}
			}
			rows = append(rows, scrubbed)
		}
		return map[string]any{
			"context": ctxName, "resource": gvr.String(), "namespace": ns,
			"columns": cols, "rows": rows,
			"totalCount": len(view.Rows), "truncated": len(view.Rows) > maxListRowsForModel,
		}, nil
	})); err != nil {
		return nil, fmt.Errorf("build list_resources tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_resource",
		Description: "Fetch one Kubernetes object as a redacted SafeProjection JSON document (secrets and env values removed).",
	}, func(ctx agent.Context, args getResourceArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		_, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		gvr, err := reader.ResolveGVR(ctx, args.Resource)
		if err != nil {
			return nil, err
		}
		ns, err := d.scopedNamespace(gvr, args.Namespace, true)
		if err != nil {
			return nil, err
		}
		doc, err := reader.Get(ctx, gvr, ns, args.Name)
		if err != nil {
			return nil, err
		}
		js, err := d.scrubber.ProjectJSON(*doc)
		if err != nil {
			return nil, err
		}
		js, truncated := truncateUTF8(js, maxResourceJSON)
		return map[string]any{"resource": gvr.String(), "namespace": ns, "name": args.Name, "object": js, "truncated": truncated}, nil
	})); err != nil {
		return nil, fmt.Errorf("build get_resource tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_pod_logs",
		Description: "Tail scrubbed container logs for a pod and summarize error rate, latency percentiles, and recurring error signatures.",
	}, func(ctx agent.Context, args podLogsArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		_, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		ns, err := d.scopedNamespace(engine.GVRPods, args.Namespace, true)
		if err != nil {
			return nil, err
		}
		tail := args.TailLines
		if tail <= 0 {
			tail = defaultTailLines
		}
		if tail > maxTailLines {
			tail = maxTailLines
		}
		rep, err := signals.NewCollector(reader, d.scrubber).AnalyzeLogs(ctx, ns, args.Pod, args.Container, engine.LogOptions{Container: args.Container, TailLines: tail, Previous: args.Previous})
		if err != nil {
			return nil, err
		}
		logsChipCmd := ":logs " + args.Pod
		if ns != "" {
			logsChipCmd += " -n " + ns
		}
		d.capture(engine.FormatLogAnomalyView(rep, engine.TierSystem2Deep, "", nil), false, &engine.ActionChip{Label: "Logs", Command: logsChipCmd, Tier: engine.TierLocalFast})
		clusters := make([]any, 0, maxSummaryItems)
		for i, c := range rep.Clusters {
			if i >= maxSummaryItems {
				break
			}
			clusters = append(clusters, map[string]any{"signature": c.Signature, "count": c.Count, "sample": c.SampleLine})
		}
		recentLines := make([]string, len(rep.RecentLines))
		for i, l := range rep.RecentLines {
			recentLines[i] = scrubTextFull(l, d.effectiveScrubber())
		}
		return map[string]any{
			"target": rep.Target.FQN(), "tailLines": tail, "totalLines": rep.TotalLines, "errorLines": rep.ErrorLines,
			"errorRatePerMin": rep.ErrorRatePerMin, "p50Ms": rep.P50Ms, "p95Ms": rep.P95Ms, "p99Ms": rep.P99Ms,
			"clusters": clusters, "recentLines": recentLines,
		}, nil
	})); err != nil {
		return nil, fmt.Errorf("build get_pod_logs tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_workload_perf",
		Description: "Extract K8s-native deep performance signals for a workload (CFS throttling, memory headroom, OOM/restart velocity, exit codes, HPA/PDB headroom, probes, endpoints, ingress backends, scrubbed log 5xx/latency, and DPv2 network signals).",
	}, func(ctx agent.Context, args perfToolArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		_, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		ns, _ := d.scopedNamespace(engine.GVRDeployments, args.Namespace, false)
		rep, err := signals.NewCollector(reader, d.scrubber).AnalyzeWorkload(ctx, ns, args.Workload)
		if err != nil {
			return nil, err
		}
		scrubPerformanceReportInPlace(rep, d.effectiveScrubber())
		perfCmd := ":perf " + args.Workload
		if ns != "" {
			perfCmd += " -n " + ns
		}
		d.capture(engine.FormatPerfView(rep, engine.TierSystem2Deep, "", nil), false, &engine.ActionChip{Label: "Perf", Command: perfCmd, Tier: engine.TierLocalFast})
		exitCodes := make(map[string]int, len(rep.ExitCodes))
		for code, count := range rep.ExitCodes {
			exitCodes[fmt.Sprintf("%d", code)] = count
		}
		out := map[string]any{
			"target":                    rep.Target.FQN(),
			"summary":                   rep.Summary,
			"cfsThrottlePct":            rep.CFSThrottlePct,
			"cfsDataUnavailable":        rep.CFSDataUnavailable,
			"memoryHeadroomPct":         rep.MemoryHeadroomPct,
			"memoryHeadroomUnavailable": rep.MemoryHeadroomUnavailable,
			"oomCount24h":               rep.OOMCount24h,
			"restartVelocityPerHr":      rep.RestartVelocityPerHr,
			"exitCodes":                 exitCodes,
			"hpaCurrentReplicas":        rep.HPACurrentReplicas,
			"hpaMaxReplicas":            rep.HPAMaxReplicas,
			"hpaSaturation":             rep.HPASaturationPct,
			"hasPDB":                    rep.HasPDB,
			"pdbDisruptionsAllowed":     rep.PDBDisruptionsAllowed,
			"readinessFailures":         rep.ReadinessFailures,
			"livenessFailures":          rep.LivenessFailures,
			"readyEndpoints":            rep.ReadyEndpoints,
			"totalEndpoints":            rep.TotalEndpoints,
			"ingressBackendsHealthy":    rep.IngressBackendsHealthy,
			"logErrPerMin":              rep.LogErrorRatePerMin,
			"latencyP50Ms":              rep.LatencyP50Ms,
			"latencyP95Ms":              rep.LatencyP95Ms,
			"latencyP99Ms":              rep.LatencyP99Ms,
			"logSamples":                rep.LogSamples,
			"degradedSources":           rep.DegradedSources,
		}
		if rep.NetworkSignals != nil {
			out["networkSignals"] = rep.NetworkSignals
		}
		return out, nil
	})); err != nil {
		return nil, fmt.Errorf("build get_workload_perf tool: %w", err)
	}

	healthSummary := func(rep *engine.HealthReport, ns string) map[string]any {
		scrubHealthReportInPlace(rep, d.effectiveScrubber())
		analyzers := make([]any, 0, len(rep.Analyzers))
		for _, a := range rep.Analyzers {
			analyzers = append(analyzers, map[string]any{
				"name":         a.Name,
				"status":       string(a.Status),
				"reason":       a.Reason,
				"findingCount": a.FindingCount,
			})
		}
		const maxTopFindings = 15
		top := make([]any, 0, min(len(rep.Findings), maxTopFindings))
		for i, f := range rep.Findings {
			if i >= maxTopFindings {
				break
			}
			top = append(top, map[string]any{
				"severity":    string(f.Severity),
				"analyzer":    f.Analyzer,
				"resource":    f.Resource.FQN(),
				"title":       f.Title,
				"message":     f.Message,
				"evidence":    f.Evidence,
				"remediation": f.Remediation,
			})
		}
		incidents := make([]any, 0, min(len(rep.Incidents), maxSummaryItems))
		for i, inc := range rep.Incidents {
			if i >= maxSummaryItems {
				break
			}
			affected := make([]string, 0, len(inc.Affected))
			for _, ref := range inc.Affected {
				affected = append(affected, ref.FQN())
			}
			incidents = append(incidents, map[string]any{
				"id":        inc.ID,
				"rootCause": inc.RootCause.FQN(),
				"severity":  string(inc.Severity),
				"summary":   inc.Summary,
				"affected":  affected,
			})
		}
		return map[string]any{
			"score":         rep.Score,
			"findings":      len(rep.Findings),
			"incidentCount": len(rep.Incidents),
			"incidents":     incidents,
			"analyzers":     analyzers,
			"namespace":     ns,
			"topFindings":   top,
		}
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_cluster_health",
		Description: "Run the 21 deterministic RBAC/API-isolated Kubernetes health analyzers (or a targeted subset via analyzers=[...]) and return correlated findings and incidents. Heavy when unscoped: avoid cluster-wide scans on vague prompts; pass a namespace and specific analyzers whenever possible.",
	}, func(ctx agent.Context, args healthToolArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		ctxName, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		ns, _ := d.scopedNamespace(engine.GVRPods, args.Namespace, false)
		runner := health.NewRunner(reader, ctxName)
		canonical := runner.AnalyzerNames()
		var rep *engine.HealthReport
		if len(args.Analyzers) > 0 {
			canonSet := make(map[string]string, len(canonical))
			for _, c := range canonical {
				canonSet[strings.ToLower(c)] = c
			}
			validated := make([]string, 0, len(args.Analyzers))
			for _, raw := range args.Analyzers {
				key := strings.ToLower(strings.TrimSpace(raw))
				canon, ok := canonSet[key]
				if key == "" || !ok {
					return nil, fmt.Errorf("unknown health analyzer %q; valid analyzers (%d): %s", raw, len(canonical), strings.Join(canonical, ", "))
				}
				validated = append(validated, canon)
			}
			rep, err = runner.RunAnalyzers(ctx, ns, validated...)
		} else {
			rep, err = runner.Run(ctx, ns)
		}
		if err != nil {
			return nil, err
		}
		healthCmd := ":health"
		if ns != "" {
			healthCmd += " -n " + ns
		}
		d.capture(engine.FormatHealthView(rep, "Cluster Health Report", engine.TierSystem2Deep, "", nil), false, &engine.ActionChip{Label: "Health Report", Command: healthCmd, Tier: engine.TierLocalFast})
		return healthSummary(rep, ns), nil
	})); err != nil {
		return nil, fmt.Errorf("build get_cluster_health tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_blast_radius",
		Description: "Compute top-down or bottom-up Kubernetes blast radius for a resource, including 0-endpoint Services and missing Secrets.",
	}, func(ctx agent.Context, args blastToolArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		_, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		gvr, err := reader.ResolveGVR(ctx, args.Resource)
		if err != nil {
			return nil, err
		}
		ns, _ := d.scopedNamespace(gvr, args.Namespace, false)
		g, err := graph.NewBuilder(reader).Build(ctx, ns)
		if err != nil {
			return nil, err
		}
		ref := engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: args.Name}
		bv := g.TopDown(ref)
		if strings.EqualFold(args.Direction, "bottom-up") {
			bv = g.BottomUp(ref)
		}
		scrubBlastRadiusInPlace(bv, d.effectiveScrubber())
		topoCmd := fmt.Sprintf(":topo %s/%s", gvr.Resource, args.Name)
		if ns != "" {
			topoCmd += " -n " + ns
		}
		d.capture(engine.FormatGraphView(bv, engine.TierSystem2Deep, "", nil), false, &engine.ActionChip{Label: "Blast Radius", Command: topoCmd, Tier: engine.TierLocalFast})
		const maxAffectedNames = 25
		affectedNames := make([]string, 0, min(len(bv.Affected), maxAffectedNames))
		for i, a := range bv.Affected {
			if i >= maxAffectedNames {
				break
			}
			affectedNames = append(affectedNames, scrubTextFull(a.FQN(), d.effectiveScrubber()))
		}
		pdbNames := make([]string, 0, min(len(bv.PDBBlockers), maxSummaryItems))
		for i, b := range bv.PDBBlockers {
			if i >= maxSummaryItems {
				break
			}
			pdbNames = append(pdbNames, scrubTextFull(b.FQN(), d.effectiveScrubber()))
		}
		return map[string]any{
			"direction":         bv.Direction,
			"root":              bv.Root.FQN(),
			"nodes":             len(bv.Nodes),
			"edges":             len(bv.Edges),
			"affected":          len(bv.Affected),
			"affectedResources": affectedNames,
			"pdbBlockers":       len(bv.PDBBlockers),
			"pdbBlockerNames":   pdbNames,
		}, nil
	})); err != nil {
		return nil, fmt.Errorf("build get_blast_radius tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "run_upgrade_check",
		Description: "Audit Kubernetes upgrade readiness (kubelet skew, deprecated APIs, PDB blockers, webhooks).",
	}, func(ctx agent.Context, args namespaceArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		ctxName, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		ns, _ := d.scopedNamespace(engine.GVRPods, args.Namespace, false)
		rep, err := health.NewRunner(reader, ctxName).RunUpgradeReadiness(ctx, ns)
		if err != nil {
			return nil, err
		}
		upgCmd := ":upgrade-check"
		if ns != "" {
			upgCmd += " -n " + ns
		}
		view := engine.FormatHealthView(rep, "Kubernetes Upgrade Readiness", engine.TierSystem2Deep, "", nil)
		view.SubMode = engine.ViewSubModeUpgradeCheck
		d.capture(view, false, &engine.ActionChip{Label: "Upgrade Check", Command: upgCmd, Tier: engine.TierLocalFast})
		return healthSummary(rep, ns), nil
	})); err != nil {
		return nil, fmt.Errorf("build run_upgrade_check tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_dataplane_signals",
		Description: "Inspect read-only GKE Dataplane V2 / Cilium eBPF kernel telemetry (policy drops, TCP RST rate, conntrack usage, anetd health) with graceful GMP fallback guidance on Autopilot.",
	}, func(ctx agent.Context, args dataplaneSignalsArgs) (map[string]any, error) {
		return d.runDataplaneSignalsTool(ctx, args)
	})); err != nil {
		return nil, fmt.Errorf("build get_dataplane_signals tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_network_flows",
		Description: "Inspect bounded, sanitized live Hubble eBPF network flow verdicts (FORWARDED/DROPPED/ERROR) without packet payloads or query strings.",
	}, func(ctx agent.Context, args networkFlowsArgs) (map[string]any, error) {
		return d.runNetworkFlowsTool(ctx, args)
	})); err != nil {
		return nil, fmt.Errorf("build get_network_flows tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_accelerator_signals",
		Description: "Inspect read-only AI-accelerator signals across NVIDIA GPU/MIG, AMD ROCm, and GKE TPU slices/Dynamic Slicing plus optional bounded DCGM/ROCm/libtpu/LLM serving metrics (with honest GMP MCP fallback guidance on Autopilot).",
	}, func(ctx agent.Context, args acceleratorSignalsArgs) (map[string]any, error) {
		return d.runAcceleratorSignalsTool(ctx, args)
	})); err != nil {
		return nil, fmt.Errorf("build get_accelerator_signals tool: %w", err)
	}

	return tools, nil
}

func (d toolDeps) runDataplaneSignalsTool(ctx agent.Context, args dataplaneSignalsArgs) (map[string]any, error) {
	d.sc.toolMu.Lock()
	defer d.sc.toolMu.Unlock()
	_, reader, err := d.sc.Current()
	if err != nil {
		return nil, err
	}
	ns, _ := d.scopedNamespace(engine.GVRPods, args.Namespace, false)
	ntp, ok := reader.(engine.NetworkTelemetryProvider)
	if !ok {
		return map[string]any{
			"available":      false,
			"source":         "unavailable",
			"namespace":      ns,
			"degradedReason": "cluster reader does not implement NetworkTelemetryProvider (configure MCPPresetPrometheus for GMP PromQL)",
		}, nil
	}
	nodeNames := normalizeUniqueStrings(args.NodeNames)
	var podNames []string
	if len(nodeNames) == 0 && strings.TrimSpace(args.Workload) != "" {
		nodeNames, podNames = resolveWorkloadNodeAndPodScope(ctx, reader, ns, strings.TrimSpace(args.Workload))
	}
	sig, err := ntp.NetworkSignals(ctx, engine.NetworkSignalsQuery{
		Namespace: ns,
		NodeNames: nodeNames,
		PodNames:  podNames,
	})
	if err != nil {
		return nil, err
	}
	if sig == nil {
		return map[string]any{
			"available":      false,
			"source":         "unavailable",
			"namespace":      ns,
			"degradedReason": "dataplane signals unavailable",
		}, nil
	}
	clean := cloneScrubbedNetworkSignals(sig, d.effectiveScrubber())
	reasons := make([]map[string]any, 0, min(len(clean.TopDropReasons), maxSummaryItems))
	for i, r := range clean.TopDropReasons {
		if i >= maxSummaryItems {
			break
		}
		reasons = append(reasons, map[string]any{
			"reason":     r.Reason,
			"direction":  r.Direction,
			"ratePerSec": r.RatePerS,
			"total":      r.Total,
		})
	}
	out := map[string]any{
		"available":          clean.Available,
		"source":             clean.Source,
		"namespace":          ns,
		"egressFlowsPerSec":  clean.EgressFlowsPerS,
		"ingressFlowsPerSec": clean.IngressFlowsPerS,
		"dropRatePerSec":     clean.DropRatePerS,
		"tcpRstRatePerSec":   clean.TCPRSTRatePerS,
		"icmpRatePerSec":     clean.ICMPRatePerS,
		"conntrackUsagePct":  clean.ConntrackUsagePct,
		"bpfMapPressurePct":  clean.BPFMapPressurePct,
		"healthyAnetdPods":   clean.HealthyAnetdPods,
		"totalAnetdPods":     clean.TotalAnetdPods,
		"scrapedNodes":       clean.ScrapedNodes,
		"dnsAvailable":       clean.DNSAvailable,
		"httpL7Available":    clean.HTTPL7Available,
		"topDropReasons":     reasons,
	}
	if clean.DNSAvailable {
		out["dnsErrorRatePerSec"] = clean.DNSErrorRatePerS
	} else {
		out["dnsStatus"] = "n/a (DNS off)"
	}
	if clean.HTTPL7Available {
		out["http5xxRatePerSec"] = clean.HTTP5xxRatePerS
		out["httpP95Ms"] = clean.HTTPP95Ms
	} else {
		out["httpL7Status"] = "n/a (L7 off)"
	}
	if clean.DegradedReason != "" {
		out["degradedReason"] = clean.DegradedReason
	}
	return out, nil
}

const (
	maxToolAccelSlices    = 20
	maxToolAccelNodes     = 25
	maxToolAccelDevices   = 32
	maxToolAccelInference = 20
	maxToolAccelLogs      = 20
	maxToolAccelDegraded  = 10
)

func (d toolDeps) runAcceleratorSignalsTool(ctx agent.Context, args acceleratorSignalsArgs) (map[string]any, error) {
	d.sc.toolMu.Lock()
	defer d.sc.toolMu.Unlock()
	_, reader, err := d.sc.Current()
	if err != nil {
		return nil, err
	}
	ns, _ := d.scopedNamespace(engine.GVRPods, args.Namespace, false)
	kindStr := strings.TrimSpace(args.Kind)
	var kind engine.AcceleratorKind
	if kindStr != "" {
		kind = engine.AcceleratorKind(kindStr)
		if !kind.Valid() {
			return nil, fmt.Errorf("invalid accelerator kind %q (supported: nvidia-gpu, nvidia-mig, google-tpu, amd-gpu, habana-gaudi)", args.Kind)
		}
	}

	prov, ok := engine.AsAcceleratorTelemetryProvider(reader)
	if !ok {
		return map[string]any{
			"detected":        false,
			"source":          "unavailable",
			"namespace":       ns,
			"degradedSources": []string{"cluster reader does not implement AcceleratorTelemetryProvider (configure MCPPresetPrometheus for GMP PromQL)"},
		}, nil
	}

	workload := strings.TrimSpace(args.Workload)
	nodeNames := normalizeUniqueStrings(args.NodeNames)
	var podNames []string
	if len(nodeNames) == 0 && workload != "" {
		nodeNames, podNames = resolveWorkloadNodeAndPodScope(ctx, reader, ns, workload)
	}

	sig, err := prov.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{
		Namespace:    ns,
		Kind:         kind,
		Workload:     workload,
		NodeNames:    nodeNames,
		PodNames:     podNames,
		IncludeTierB: true,
	})
	if err != nil {
		return nil, err
	}
	if sig == nil {
		return map[string]any{
			"detected":  false,
			"source":    "unavailable",
			"namespace": ns,
		}, nil
	}

	clean := cloneScrubbedAcceleratorSignals(sig, d.effectiveScrubber())
	dashCmd := ":dash accel"
	if ns != "" {
		dashCmd += " -n " + ns
	}
	view := engine.FormatDashAccelView(clean, ns, "")
	d.capture(view, false, &engine.ActionChip{Label: "Dash Accel", Command: dashCmd, Tier: engine.TierLocalFast})

	slicesOut := clean.TPUSlices
	if len(slicesOut) > maxToolAccelSlices {
		slicesOut = slicesOut[:maxToolAccelSlices]
	}
	nodesOut := clean.Nodes
	if len(nodesOut) > maxToolAccelNodes {
		nodesOut = nodesOut[:maxToolAccelNodes]
	}
	devsOut := clean.Devices
	if len(devsOut) > maxToolAccelDevices {
		devsOut = devsOut[:maxToolAccelDevices]
	}
	infOut := clean.Inference
	if len(infOut) > maxToolAccelInference {
		infOut = infOut[:maxToolAccelInference]
	}
	logsOut := clean.AILogSignals
	if len(logsOut) > maxToolAccelLogs {
		logsOut = logsOut[:maxToolAccelLogs]
	}
	degOut := clean.DegradedSources
	if len(degOut) > maxToolAccelDegraded {
		degOut = degOut[:maxToolAccelDegraded]
	}

	out := map[string]any{
		"detected":             clean.Detected,
		"source":               clean.Source,
		"namespace":            ns,
		"summary":              clean.Summary,
		"utilizationAvailable": clean.Summary.UtilizationAvailable,
		"tpuSlices":            slicesOut,
		"nodes":                nodesOut,
		"devices":              devsOut,
		"inference":            infOut,
		"aiLogSignals":         logsOut,
		"degradedSources":      degOut,
	}
	if !clean.Summary.UtilizationAvailable {
		out["utilizationStatus"] = "n/a"
	}
	return out, nil
}

func cloneScrubbedAcceleratorSignals(sig *engine.AcceleratorSignals, s *redact.Scrubber) *engine.AcceleratorSignals {
	if sig == nil {
		return nil
	}
	cp := engine.CloneAcceleratorSignals(sig)
	scrubAcceleratorSignalsInPlace(cp, s)
	return cp
}

func (d toolDeps) runNetworkFlowsTool(ctx agent.Context, args networkFlowsArgs) (map[string]any, error) {
	d.sc.toolMu.Lock()
	defer d.sc.toolMu.Unlock()
	_, reader, err := d.sc.Current()
	if err != nil {
		return nil, err
	}
	ns, _ := d.scopedNamespace(engine.GVRPods, args.Namespace, false)
	verdict := strings.ToUpper(strings.TrimSpace(args.Verdict))
	switch verdict {
	case "", "DROPPED", "FORWARDED", "ERROR", "AUDIT":
	default:
		return nil, fmt.Errorf("invalid verdict %q (supported: DROPPED, FORWARDED, ERROR, AUDIT)", args.Verdict)
	}
	limit := args.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	workload := strings.TrimSpace(args.Workload)
	pod := strings.TrimSpace(args.Pod)
	targetLabel := pod
	if targetLabel == "" {
		targetLabel = workload
	}

	fp, ok := reader.(engine.NetworkFlowProvider)
	if !ok {
		snap := &engine.FlowSnapshot{
			Available:      false,
			Source:         "unavailable",
			DegradedReason: "cluster reader does not implement NetworkFlowProvider (configure Hubble Relay or MCPPresetHubble)",
		}
		flowsChipCmd := ":flows"
		if ns != "" {
			flowsChipCmd += " -n " + ns
		}
		d.capture(engine.FormatFlowsView(snap, ns, targetLabel, engine.TierSystem2Deep, "", nil), false, &engine.ActionChip{Label: "Flows", Command: flowsChipCmd, Tier: engine.TierLocalFast})
		return map[string]any{
			"available":       false,
			"source":          "unavailable",
			"namespace":       ns,
			"dnsAvailable":    false,
			"httpL7Available": false,
			"flows":           []any{},
			"totalCount":      0,
			"truncated":       false,
			"degradedReason":  snap.DegradedReason,
		}, nil
	}

	snap, err := fp.GetFlows(ctx, engine.FlowQuery{
		Namespace: ns,
		Workload:  workload,
		Pod:       pod,
		Verdict:   verdict,
		Limit:     limit,
	})
	if err != nil {
		return nil, err
	}
	if snap == nil {
		snap = &engine.FlowSnapshot{Available: false, Source: "unavailable"}
	}
	clean := cloneScrubbedFlowSnapshot(snap, d.effectiveScrubber())
	flowsChipCmd := ":flows"
	if ns != "" {
		flowsChipCmd += " -n " + ns
	}
	d.capture(engine.FormatFlowsView(clean, ns, targetLabel, engine.TierSystem2Deep, "", nil), false, &engine.ActionChip{Label: "Flows", Command: flowsChipCmd, Tier: engine.TierLocalFast})

	flowRows := make([]map[string]any, 0, min(len(clean.Flows), maxListRowsForModel))
	for i, f := range clean.Flows {
		if i >= maxListRowsForModel {
			break
		}
		row := map[string]any{
			"verdict":     f.Verdict,
			"direction":   f.Direction,
			"source":      f.Source,
			"destination": f.Destination,
			"protocol":    f.Protocol,
			"port":        f.Port,
		}
		if !f.Timestamp.IsZero() {
			row["timestamp"] = f.Timestamp.UTC().Format("2006-01-02T15:04:05Z")
		}
		switch {
		case f.L7Summary != "":
			row["l7Summary"] = f.L7Summary
		case !clean.HTTPL7Available && strings.EqualFold(f.Protocol, "HTTP"):
			row["l7Summary"] = "n/a (L7 off)"
		case !clean.DNSAvailable && strings.EqualFold(f.Protocol, "DNS"):
			row["l7Summary"] = "n/a (DNS off)"
		}
		if f.DropReason != "" {
			row["dropReason"] = f.DropReason
		}
		flowRows = append(flowRows, row)
	}
	out := map[string]any{
		"available":       clean.Available,
		"source":          clean.Source,
		"namespace":       ns,
		"dnsAvailable":    clean.DNSAvailable,
		"httpL7Available": clean.HTTPL7Available,
		"flows":           flowRows,
		"totalCount":      len(clean.Flows),
		"truncated":       len(clean.Flows) > maxListRowsForModel,
	}
	if clean.DegradedReason != "" {
		out["degradedReason"] = clean.DegradedReason
	}
	return out, nil
}

func (d toolDeps) effectiveScrubber() *redact.Scrubber {
	if d.scrubber != nil {
		return d.scrubber
	}
	return redact.DefaultScrubber()
}

func cloneScrubbedNetworkSignals(sig *engine.NetworkSignals, s *redact.Scrubber) *engine.NetworkSignals {
	cp := *sig
	if len(sig.TopDropReasons) > 0 {
		cp.TopDropReasons = append([]engine.DropReasonCount(nil), sig.TopDropReasons...)
	}
	scrubNetworkSignalsInPlace(&cp, s)
	return &cp
}

func cloneScrubbedFlowSnapshot(snap *engine.FlowSnapshot, s *redact.Scrubber) *engine.FlowSnapshot {
	cp := *snap
	cp.Source = scrubTextFull(cp.Source, s)
	cp.DegradedReason = scrubTextFull(cp.DegradedReason, s)
	if len(snap.Flows) > 0 {
		cp.Flows = make([]engine.NetworkFlow, len(snap.Flows))
		for i, f := range snap.Flows {
			f.Verdict = scrubTextFull(f.Verdict, s)
			f.Direction = scrubTextFull(f.Direction, s)
			f.Source = scrubTextFull(f.Source, s)
			f.Destination = scrubTextFull(stripURLQueryAndFragment(f.Destination), s)
			f.Protocol = scrubTextFull(f.Protocol, s)
			f.L7Summary = scrubTextFull(stripURLQueryAndFragment(f.L7Summary), s)
			f.DropReason = scrubTextFull(f.DropReason, s)
			cp.Flows[i] = f
		}
	}
	return &cp
}

func stripURLQueryAndFragment(raw string) string {
	if raw == "" || !strings.ContainsAny(raw, "?#") {
		return raw
	}
	fields := strings.Fields(raw)
	for i, tok := range fields {
		if idx := strings.IndexAny(tok, "?#"); idx >= 0 {
			fields[i] = tok[:idx]
		}
	}
	return strings.Join(fields, " ")
}

func normalizeUniqueStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(items))
	var out []string
	for _, item := range items {
		t := strings.TrimSpace(item)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}

func resolveWorkloadNodeAndPodScope(ctx context.Context, reader engine.ClusterReader, ns, workload string) (nodeNames, podNames []string) {
	var selector map[string]string
	for _, gvr := range []engine.GVR{engine.GVRDeployments, engine.GVRStatefulSets, engine.GVRDaemonSets} {
		doc, err := reader.Get(ctx, gvr, ns, workload)
		if err != nil || doc == nil {
			continue
		}
		if spec, ok := doc.Raw["spec"].(map[string]any); ok {
			if sel, ok := spec["selector"].(map[string]any); ok {
				if ml, ok := sel["matchLabels"].(map[string]any); ok && len(ml) > 0 {
					selector = make(map[string]string, len(ml))
					for k, v := range ml {
						selector[k] = fmt.Sprint(v)
					}
					break
				}
			}
		}
	}
	pods, err := reader.List(ctx, engine.GVRPods, engine.ListOptions{Namespace: ns})
	if err != nil {
		return nil, nil
	}
	seenNodes := make(map[string]bool)
	seenPods := make(map[string]bool)
	for _, p := range pods {
		if !podMatchesWorkloadScope(p, selector, workload) {
			continue
		}
		if name := strings.TrimSpace(p.Ref.Name); name != "" && !seenPods[name] {
			seenPods[name] = true
			podNames = append(podNames, name)
		}
		if spec, ok := p.Raw["spec"].(map[string]any); ok {
			if nn, ok := spec["nodeName"].(string); ok {
				nn = strings.TrimSpace(nn)
				if nn != "" && !seenNodes[nn] {
					seenNodes[nn] = true
					nodeNames = append(nodeNames, nn)
				}
			}
		}
	}
	sort.Strings(nodeNames)
	sort.Strings(podNames)
	return nodeNames, podNames
}

func podMatchesWorkloadScope(pod engine.ResourceDoc, selector map[string]string, workload string) bool {
	if len(selector) > 0 {
		allMatch := true
		for k, v := range selector {
			if pod.Labels[k] != v {
				allMatch = false
				break
			}
		}
		if allMatch {
			return true
		}
	}
	return pod.Ref.Name == workload || strings.HasPrefix(pod.Ref.Name, workload+"-") || pod.Labels["app"] == workload
}
