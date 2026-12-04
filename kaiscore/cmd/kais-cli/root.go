package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

// readerFactoryFunc builds a single reader (used for in-cluster access when no local kubeconfig exists).
type readerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ClusterReader, string, error)

// contextManagerFactoryFunc builds the single-owner local kubeconfig ContextManager.
type contextManagerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ContextManager, error)

type cliDeps struct {
	stdout                io.Writer
	stderr                io.Writer
	auditPath             string
	sessionDir            string
	readerFactory         readerFactoryFunc
	contextManagerFactory contextManagerFactoryFunc
}

type globalFlags struct {
	namespace  string
	context    string
	kubeconfig string
	configDir  string
	format     string
	readOnly   bool
	airgapped  bool
}

type buildOptions struct {
	needDeep bool
	// allowInClusterFallback permits falling back to readerFactory when local kubeconfig has
	// zero contexts and no --kubeconfig/--context flag was given (never for `ctx`).
	allowInClusterFallback bool
	// allowNoCluster allows local audit inspection (`audit`, `undo --list`) to run without
	// any reachable cluster or kubeconfig.
	allowNoCluster bool
}

func newRootCmd(deps cliDeps) *cobra.Command {
	var flags globalFlags

	root := &cobra.Command{
		Use:           "kais-cli",
		Short:         "kais — AI-native, model-agnostic Kubernetes SRE engine (headless CLI)",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVarP(&flags.namespace, "namespace", "n", "", "Kubernetes namespace scope (empty for all namespaces)")
	root.PersistentFlags().StringVar(&flags.context, "context", "", "kubeconfig context to start in (must exist in local kubeconfig)")
	root.PersistentFlags().StringVar(&flags.kubeconfig, "kubeconfig", "", "explicit kubeconfig file path")
	root.PersistentFlags().StringVar(&flags.configDir, "config", "", "kais config directory containing kais.yaml")
	root.PersistentFlags().StringVar(&flags.format, "format", "table", "output format: table | json | md")
	root.PersistentFlags().BoolVar(&flags.readOnly, "readonly", false, "enforce read-only observe policy mode")
	root.PersistentFlags().BoolVar(&flags.airgapped, "airgapped", false, "block non-local AI endpoints (local Ollama remains allowed)")

	resolveCluster := func(allowFallback bool) (engine.ContextManager, engine.ClusterReader, string, func(), error) {
		if deps.contextManagerFactory != nil {
			mgr, err := deps.contextManagerFactory(flags.kubeconfig, flags.context)
			if err == nil {
				return mgr, nil, mgr.CurrentContext(), mgr.Close, nil
			}
			fallback := allowFallback && deps.readerFactory != nil &&
				errors.Is(err, k8s.ErrNoLocalContexts) && flags.kubeconfig == "" && flags.context == ""
			if !fallback {
				return nil, nil, "", nil, err
			}
		}
		if deps.readerFactory == nil {
			return nil, nil, "", nil, errors.New("no cluster access configured")
		}
		reader, name, err := deps.readerFactory(flags.kubeconfig, flags.context)
		if err != nil {
			return nil, nil, "", nil, err
		}
		return nil, reader, name, reader.Close, nil
	}

	buildOrch := func(ctx context.Context, opts buildOptions) (*orchestrator.Orchestrator, func(), error) {
		cfg, err := config.Load(config.LoadOptions{
			ConfigDir: flags.configDir,
			Airgapped: flags.airgapped,
			ReadOnly:  flags.readOnly,
		})
		if err != nil {
			return nil, nil, err
		}
		scrubber, err := redact.NewScrubber(redact.Options{
			Mode:             cfg.Redaction.Mode,
			AllowDeepContext: cfg.Redaction.AllowDeepContext,
			CustomPatterns:   cfg.Redaction.CustomPatterns,
		})
		if err != nil {
			return nil, nil, err
		}

		mgr, reader, ctxName, cleanup, err := resolveCluster(opts.allowInClusterFallback)
		if err != nil {
			if !opts.allowNoCluster {
				return nil, nil, err
			}
			mgr, reader, ctxName, cleanup = nil, nil, strings.TrimSpace(flags.context), func() {}
		}

		auditPath := deps.auditPath
		if auditPath == "" {
			auditPath = policy.DefaultAuditPath()
		}
		gate := policy.NewGate(cfg.Policy, flags.readOnly, policy.NewAuditStore(auditPath)).WithScrubber(scrubber)

		var s1 engine.DecisionRouter
		if p, ok := cfg.AI.Profiles[cfg.AI.System1Profile]; ok && p.Provider == engine.ProviderGeminiDecision {
			s1 = agent.NewDecisionRouter(agent.DecisionConfig{Profile: p, Airgapped: cfg.Airgapped, Scrubber: scrubber})
		}

		var s2 engine.DeepAgent
		s2Profile := cfg.AI.System2Profile
		if s2Profile == "" {
			s2Profile = cfg.AI.DefaultProfile
		}
		if opts.needDeep && s2Profile != "" {
			sessDir := deps.sessionDir
			if sessDir == "" {
				sessDir = agent.DefaultSessionDir()
			}
			userSkills := ""
			if cfg.SourceFile != "" {
				userSkills = filepath.Join(filepath.Dir(cfg.SourceFile), "skills")
			}
			rt, rErr := agent.NewRuntime(ctx, agent.RuntimeConfig{
				AIConfig:       cfg.AI,
				MCPConfig:      cfg.MCP,
				Airgapped:      cfg.Airgapped,
				ContextManager: mgr,
				Reader:         reader,
				PolicyGate:     gate,
				Scrubber:       scrubber,
				ClusterContext: ctxName,
				SessionDir:     sessDir,
				UserSkillsDir:  userSkills,
			})
			if rErr != nil {
				cleanup()
				return nil, nil, fmt.Errorf("initialize System 2 model profile %q: %w", s2Profile, rErr)
			}
			prevCleanup := cleanup
			cleanup = func() {
				_ = rt.Close()
				prevCleanup()
			}
			if deps.stderr != nil {
				for _, w := range rt.StartupWarnings() {
					_, _ = fmt.Fprintf(deps.stderr, "warning: %s\n", w)
				}
			}
			s2 = rt
		}

		orch := orchestrator.New(orchestrator.Dependencies{
			ContextManager: mgr,
			Reader:         reader,
			DecisionRouter: s1,
			DeepAgent:      s2,
			PolicyGate:     gate,
			Scrubber:       scrubber,
			ClusterContext: ctxName,
			Namespace:      flags.namespace,
		})
		return orch, cleanup, nil
	}

	dispatch := func(cmd *cobra.Command, opts buildOptions, act engine.Action) (*engine.ViewSpec, error) {
		orch, cleanup, err := buildOrch(cmd.Context(), opts)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		act.Namespace = flags.namespace
		act.Format = flags.format
		return orch.Dispatch(cmd.Context(), act, nil)
	}
	tier0 := buildOptions{allowInClusterFallback: true}

	// 1. health
	healthCmd := &cobra.Command{
		Use:   "health",
		Short: "Run all 13 deterministic RBAC/API-isolated Tier-1 health analyzers (0 LLM tokens)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: "health"})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}

	// 2. upgrade-check
	var targetVersion string
	upgradeCmd := &cobra.Command{
		Use:   "upgrade-check",
		Short: "Audit Kubernetes upgrade readiness (kubelet skew, deprecated APIs, PDB blockers, webhooks)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: "upgrade-check"})
			if err != nil {
				return err
			}
			if targetVersion != "" {
				view.Subtitle = fmt.Sprintf("Target %s | %s", targetVersion, view.Subtitle)
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	upgradeCmd.Flags().StringVar(&targetVersion, "target-version", "", "optional target Kubernetes version label")

	// 3. perf
	perfCmd := &cobra.Command{
		Use:   "perf <workload>",
		Short: "Extract K8s-native deep application performance signals beyond CPU/Mem",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: "perf " + args[0]})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}

	// 4. diagnose
	var deepFlag bool
	diagnoseCmd := &cobra.Command{
		Use:   "diagnose <kind/name>",
		Short: "Correlate health, deep perf signals, blast-radius graph, and optional System 2 RCA",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			view, err := dispatch(cmd, buildOptions{needDeep: deepFlag, allowInClusterFallback: true},
				engine.Action{Kind: engine.ActionCLI, Input: "diagnose " + args[0], Deep: deepFlag})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	diagnoseCmd.Flags().BoolVar(&deepFlag, "deep", false, "escalate to System 2 ADK-Go v2 deep reasoning")

	// 5. ask (natural language -> LLM only)
	var sessionID string
	askCmd := &cobra.Command{
		Use:   "ask <query>",
		Short: "Answer a natural-language request with the configured System 2 model and structured cluster tools",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			view, err := dispatch(cmd, buildOptions{needDeep: true, allowInClusterFallback: true}, engine.Action{
				Kind:      engine.ActionNaturalLanguage,
				Input:     strings.Join(args, " "),
				SessionID: sessionID,
			})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	askCmd.Flags().StringVar(&sessionID, "session", "", "optional JSONL session ID to continue")

	// 6. ctx (local kubeconfig contexts only)
	ctxCmd := &cobra.Command{
		Use:   "ctx [name]",
		Short: "List contexts configured in local kubeconfig, or switch to one for this invocation",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			input := "ctx"
			if len(args) == 1 {
				input += " " + args[0]
			}
			view, err := dispatch(cmd, buildOptions{}, engine.Action{Kind: engine.ActionCLI, Input: input})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}

	// 7. models --check
	var checkFlag bool
	modelsCmd := &cobra.Command{
		Use:   "models",
		Short: "Inspect and probe configured System 1 / System 2 AI model profiles",
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, err := config.Load(config.LoadOptions{
				ConfigDir: flags.configDir,
				Airgapped: flags.airgapped,
				ReadOnly:  flags.readOnly,
			})
			if err != nil {
				return err
			}
			var results []engine.ModelHealth
			if checkFlag {
				client := &http.Client{Timeout: 3 * time.Second}
				results = agent.CheckConfiguredModels(cmd.Context(), cfg.AI, cfg.Airgapped, client)
			} else {
				results = agent.ListConfiguredModels(cfg.AI, cfg.Airgapped)
			}
			return renderModelHealth(deps.stdout, results, flags.format)
		},
	}
	modelsCmd.Flags().BoolVar(&checkFlag, "check", true, "probe reachability and airgap compliance for configured profiles")

	// 8. audit
	auditCmd := &cobra.Command{
		Use:   "audit",
		Short: "Inspect recorded patch and rollback entries in local audit.jsonl (works offline)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			view, err := dispatch(cmd, buildOptions{allowInClusterFallback: true, allowNoCluster: true}, engine.Action{Kind: engine.ActionCLI, Input: ":audit"})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}

	// 9. undo
	var undoDryRun bool
	var undoYes bool
	var undoList bool
	undoCmd := &cobra.Command{
		Use:   "undo [audit-id]",
		Short: "List audit history (--list) or preview/apply a Server-Side Dry-Run rollback from audit.jsonl",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if undoList {
				if len(args) > 0 || undoDryRun || undoYes {
					return errors.New("undo --list cannot be combined with an audit ID, --dry-run, or --yes")
				}
				view, err := dispatch(cmd, buildOptions{allowInClusterFallback: true, allowNoCluster: true}, engine.Action{Kind: engine.ActionUndo, Input: "--list"})
				if err != nil {
					return err
				}
				return renderViewSpec(deps.stdout, view, flags.format)
			}
			if len(args) != 1 {
				return errors.New("undo requires an <audit-id> (with --dry-run or --yes) or --list")
			}
			auditID := args[0]
			if strings.TrimSpace(auditID) == "" || strings.ContainsAny(auditID, " \t\r\n") || strings.HasPrefix(auditID, "-") {
				return fmt.Errorf("invalid audit ID %q", auditID)
			}
			if undoDryRun && undoYes {
				return errors.New("undo --dry-run and --yes are mutually exclusive")
			}
			if !undoDryRun && !undoYes {
				return fmt.Errorf("undo requires --dry-run to preview or --yes to apply rollback for audit %q", auditID)
			}
			input := auditID
			if undoDryRun {
				input += " --dry-run"
			} else {
				input += " --yes"
			}
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionUndo, Input: input})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	undoCmd.Flags().BoolVar(&undoList, "list", false, "list audit.jsonl entries and rollback eligibility (works offline)")
	undoCmd.Flags().BoolVar(&undoDryRun, "dry-run", false, "preview rollback diff without applying")
	undoCmd.Flags().BoolVar(&undoYes, "yes", false, "confirm rollback execution")

	// 10. dash [sre|compute|topo|net]
	var dashBottomUp bool
	dashCmd := &cobra.Command{
		Use:   "dash [sre|compute|topo|net] [target]",
		Short: "Render one of the 4 built-in SRE cockpits (sre, compute, topo, net) with zero LLM tokens",
		Args:  cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			input := "dash"
			if len(args) > 0 {
				input += " " + strings.Join(args, " ")
			}
			if dashBottomUp {
				input += " --bottom-up"
			}
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	dashCmd.Flags().BoolVar(&dashBottomUp, "bottom-up", false, "reverse blast-radius traversal direction for dash topo/net")

	root.AddCommand(healthCmd, upgradeCmd, perfCmd, diagnoseCmd, askCmd, ctxCmd, modelsCmd, auditCmd, undoCmd, dashCmd)
	return root
}
