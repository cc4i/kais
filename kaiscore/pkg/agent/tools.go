package agent

import (
	"fmt"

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

type healthToolArgs struct {
	Namespace string `json:"namespace,omitempty"`
}

type perfToolArgs struct {
	Namespace string `json:"namespace"`
	Workload  string `json:"workload"`
}

type blastToolArgs struct {
	Namespace string `json:"namespace"`
	Resource  string `json:"resource"`
	Name      string `json:"name"`
	Direction string `json:"direction,omitempty"`
}

type patchToolArgs struct {
	Namespace string `json:"namespace"`
	Resource  string `json:"resource"`
	Name      string `json:"name"`
	PatchJSON string `json:"patchJson"`
}

// BuildTools constructs strongly-typed ADK-Go v2 functiontool.Tool instances backed
// by kaiscore's read-only SRE analyzers/signals and policy-gated mutation preview.
func BuildTools(
	reader engine.ClusterReader,
	scrubber *redact.Scrubber,
	gate *policy.Gate,
	clusterContext string,
) ([]tool.Tool, error) {
	healthTool, err := functiontool.New(functiontool.Config{
		Name:        "get_cluster_health",
		Description: "Run all 13 deterministic RBAC/API-isolated Tier-1 Kubernetes health analyzers and return correlated incidents.",
	}, func(ctx agent.Context, args healthToolArgs) (map[string]any, error) {
		if reader == nil {
			return map[string]any{"status": "no cluster reader"}, nil
		}
		rep, err := health.NewRunner(reader, clusterContext).Run(ctx, args.Namespace)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"score":     rep.Score,
			"findings":  len(rep.Findings),
			"incidents": len(rep.Incidents),
			"namespace": args.Namespace,
		}, nil
	})
	if err != nil {
		return nil, fmt.Errorf("build get_cluster_health tool: %w", err)
	}

	perfTool, err := functiontool.New(functiontool.Config{
		Name:        "get_workload_perf",
		Description: "Extract K8s-native deep performance signals (CFS throttling, OOM velocity, HPA/PDB headroom, probes, scrubbed log 5xx/p95).",
	}, func(ctx agent.Context, args perfToolArgs) (map[string]any, error) {
		if reader == nil {
			return map[string]any{"status": "no cluster reader"}, nil
		}
		rep, err := signals.NewCollector(reader, scrubber).AnalyzeWorkload(ctx, args.Namespace, args.Workload)
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"summary":        rep.Summary,
			"cfsThrottlePct": rep.CFSThrottlePct,
			"oomCount24h":    rep.OOMCount24h,
			"hpaSaturation":  rep.HPASaturationPct,
			"logErrPerMin":   rep.LogErrorRatePerMin,
			"latencyP95Ms":   rep.LatencyP95Ms,
		}, nil
	})
	if err != nil {
		return nil, fmt.Errorf("build get_workload_perf tool: %w", err)
	}

	graphTool, err := functiontool.New(functiontool.Config{
		Name:        "get_blast_radius",
		Description: "Compute top-down or bottom-up Kubernetes blast radius DAG including 0-endpoint Services and missing Secrets.",
	}, func(ctx agent.Context, args blastToolArgs) (map[string]any, error) {
		if reader == nil {
			return map[string]any{"status": "no cluster reader"}, nil
		}
		g, err := graph.NewBuilder(reader).Build(ctx, args.Namespace)
		if err != nil {
			return nil, err
		}
		ref := engine.ResourceRef{Version: "v1", Resource: args.Resource, Namespace: args.Namespace, Name: args.Name}
		var bv *engine.BlastRadiusView
		if args.Direction == "bottom-up" {
			bv = g.BottomUp(ref)
		} else {
			bv = g.TopDown(ref)
		}
		return map[string]any{
			"direction":   bv.Direction,
			"nodes":       len(bv.Nodes),
			"edges":       len(bv.Edges),
			"affected":    len(bv.Affected),
			"pdbBlockers": len(bv.PDBBlockers),
		}, nil
	})
	if err != nil {
		return nil, fmt.Errorf("build get_blast_radius tool: %w", err)
	}

	tools := []tool.Tool{healthTool, perfTool, graphTool}

	// Only expose mutating preview tool when PolicyGate is NOT in observe mode!
	if gate != nil && gate.EffectiveMode(clusterContext) != engine.PolicyObserve {
		patchTool, pErr := functiontool.New(functiontool.Config{
			Name:                "propose_resource_patch",
			Description:         "Preview a Server-Side DryRunAll patch on a Kubernetes resource (requires human confirmation).",
			RequireConfirmation: true,
		}, func(ctx agent.Context, args patchToolArgs) (map[string]any, error) {
			gvr, err := reader.ResolveGVR(ctx, args.Resource)
			if err != nil {
				return nil, err
			}
			preview, rec, err := gate.ProposePatch(ctx, reader, clusterContext, gvr, args.Namespace, args.Name, []byte(args.PatchJSON), engine.PatchMerge, "system2")
			if err != nil {
				return nil, err
			}
			return map[string]any{
				"auditId":      rec.ID,
				"dryRunPassed": preview.DryRunPassed,
				"unifiedDiff":  preview.UnifiedDiff,
			}, nil
		})
		if pErr != nil {
			return nil, fmt.Errorf("build propose_resource_patch tool: %w", pErr)
		}
		tools = append(tools, patchTool)
	}

	return tools, nil
}
