package agent

import (
	"encoding/json"
	"errors"
	"fmt"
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

	mu         sync.Mutex
	ctxMgr     engine.ContextManager
	reader     engine.ClusterReader
	clusterCtx string
	defaultNS  string
	captured   *engine.ViewSpec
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

func (s *sessionContext) resetTurn(ns string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.defaultNS = ns
	s.captured = nil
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

func (s *sessionContext) capture(v *engine.ViewSpec) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.captured = v
}

func (s *sessionContext) takeCaptured() *engine.ViewSpec {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := s.captured
	s.captured = nil
	return v
}

type toolDeps struct {
	sc       *sessionContext
	scrubber *redact.Scrubber
	gate     *policy.Gate
}

func (d toolDeps) policyFor(ctxName string) engine.PolicyMode {
	if d.gate == nil {
		return engine.PolicyObserve
	}
	return d.gate.EffectiveMode(ctxName)
}

func (d toolDeps) capture(v *engine.ViewSpec) {
	scrubViewSpec(v, d.scrubber)
	d.sc.capture(v)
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
	PatchJSON string `json:"patchJson" jsonschema:"JSON merge patch document"`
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

// buildTools constructs the ADK function tools. propose_resource_patch is registered only when
// registerPatch is true (PolicyGate present and the initial context is not in observe mode).
func buildTools(d toolDeps, registerPatch bool) ([]tool.Tool, error) {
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
		d.capture(contextsView(infos))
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
		name := d.sc.ctxMgr.CurrentContext()
		d.sc.setNamespace("")
		d.sc.capture(nil)
		if infos, err := d.sc.ctxMgr.ListContexts(); err == nil {
			d.capture(contextsView(infos))
		}
		return map[string]any{"switched": true, "activeContext": name, "policyMode": string(d.policyFor(name))}, nil
	})); err != nil {
		return nil, fmt.Errorf("build switch_kube_context tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "list_resources",
		Description: "List Kubernetes resources (nodes, pods, deployments, services, or any kind) in the active context. Cluster-scoped kinds ignore namespace.",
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
		docs, err := reader.List(ctx, gvr, engine.ListOptions{Namespace: ns, LabelSelector: args.LabelSelector})
		if err != nil {
			return nil, err
		}
		view := engine.FormatResourceTable(resourceTitle(gvr, ns, ctxName), gvr, docs, engine.TierSystem2Deep)
		d.capture(view)
		cols := make([]string, 0, len(view.Columns))
		for _, c := range view.Columns {
			cols = append(cols, c.Name)
		}
		rows := make([][]string, 0, maxListRowsForModel)
		for i, r := range view.Rows {
			if i >= maxListRowsForModel {
				break
			}
			rows = append(rows, append([]string(nil), r.Cells...))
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
		d.capture(engine.FormatLogAnomalyView(rep, engine.TierSystem2Deep, "", nil))
		clusters := make([]any, 0, maxSummaryItems)
		for i, c := range rep.Clusters {
			if i >= maxSummaryItems {
				break
			}
			clusters = append(clusters, map[string]any{"signature": c.Signature, "count": c.Count, "sample": c.SampleLine})
		}
		return map[string]any{
			"target": rep.Target.FQN(), "tailLines": tail, "totalLines": rep.TotalLines, "errorLines": rep.ErrorLines,
			"errorRatePerMin": rep.ErrorRatePerMin, "p50Ms": rep.P50Ms, "p95Ms": rep.P95Ms, "p99Ms": rep.P99Ms, "clusters": clusters,
		}, nil
	})); err != nil {
		return nil, fmt.Errorf("build get_pod_logs tool: %w", err)
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_workload_perf",
		Description: "Extract K8s-native deep performance signals for a workload (CFS throttling, OOM velocity, HPA/PDB headroom, probes, scrubbed log 5xx/p95).",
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
		d.capture(engine.FormatPerfView(rep, engine.TierSystem2Deep, "", nil))
		return map[string]any{
			"target": rep.Target.FQN(), "summary": rep.Summary, "cfsThrottlePct": rep.CFSThrottlePct,
			"oomCount24h": rep.OOMCount24h, "hpaSaturation": rep.HPASaturationPct,
			"logErrPerMin": rep.LogErrorRatePerMin, "latencyP95Ms": rep.LatencyP95Ms,
		}, nil
	})); err != nil {
		return nil, fmt.Errorf("build get_workload_perf tool: %w", err)
	}

	healthSummary := func(rep *engine.HealthReport, ns string) map[string]any {
		top := make([]any, 0, maxSummaryItems)
		for i, f := range rep.Findings {
			if i >= maxSummaryItems {
				break
			}
			top = append(top, map[string]any{"severity": string(f.Severity), "analyzer": f.Analyzer, "resource": f.Resource.FQN(), "title": f.Title})
		}
		return map[string]any{"score": rep.Score, "findings": len(rep.Findings), "incidents": len(rep.Incidents), "namespace": ns, "topFindings": top}
	}

	if err := add(functiontool.New(functiontool.Config{
		Name:        "get_cluster_health",
		Description: "Run the 13 deterministic RBAC/API-isolated Kubernetes health analyzers and return correlated findings.",
	}, func(ctx agent.Context, args namespaceArgs) (map[string]any, error) {
		d.sc.toolMu.Lock()
		defer d.sc.toolMu.Unlock()
		ctxName, reader, err := d.sc.Current()
		if err != nil {
			return nil, err
		}
		ns, _ := d.scopedNamespace(engine.GVRPods, args.Namespace, false)
		rep, err := health.NewRunner(reader, ctxName).Run(ctx, ns)
		if err != nil {
			return nil, err
		}
		d.capture(engine.FormatHealthView(rep, "Cluster Health Report", engine.TierSystem2Deep, "", nil))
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
		d.capture(engine.FormatGraphView(bv, engine.TierSystem2Deep, "", nil))
		return map[string]any{"direction": bv.Direction, "root": bv.Root.FQN(), "nodes": len(bv.Nodes), "edges": len(bv.Edges), "affected": len(bv.Affected), "pdbBlockers": len(bv.PDBBlockers)}, nil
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
		d.capture(engine.FormatHealthView(rep, "Kubernetes Upgrade Readiness", engine.TierSystem2Deep, "", nil))
		return healthSummary(rep, ns), nil
	})); err != nil {
		return nil, fmt.Errorf("build run_upgrade_check tool: %w", err)
	}

	if registerPatch {
		if err := add(functiontool.New(functiontool.Config{
			Name:        "propose_resource_patch",
			Description: "Preview a JSON merge patch with Server-Side DryRunAll (read-only; nothing is applied). Blocked in observe mode.",
		}, func(ctx agent.Context, args patchToolArgs) (map[string]any, error) {
			d.sc.toolMu.Lock()
			defer d.sc.toolMu.Unlock()
			if d.gate == nil {
				return nil, errors.New("policy gate not configured")
			}
			if !json.Valid([]byte(args.PatchJSON)) {
				return nil, errors.New("patchJson must be a valid JSON merge patch document")
			}
			ctxName, reader, err := d.sc.Current()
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
			preview, rec, err := d.gate.ProposePatch(ctx, reader, ctxName, gvr, ns, args.Name, []byte(args.PatchJSON), engine.PatchMerge, "system2")
			if err != nil {
				return nil, err
			}
			d.capture(&engine.ViewSpec{
				Kind:        engine.ViewDiffConfirmation,
				Title:       fmt.Sprintf("Dry-Run Patch Preview: %s", preview.Target.FQN()),
				Subtitle:    fmt.Sprintf("DryRunPassed=%v | audit=%s | read-only preview, nothing applied", preview.DryRunPassed, rec.ID),
				Tier:        engine.TierSystem2Deep,
				DiffPreview: preview,
			})
			return map[string]any{"auditId": rec.ID, "dryRunPassed": preview.DryRunPassed, "unifiedDiff": preview.UnifiedDiff}, nil
		})); err != nil {
			return nil, fmt.Errorf("build propose_resource_patch tool: %w", err)
		}
	}
	return tools, nil
}
