package main

import (
	"context"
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
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

type readerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ClusterReader, string, error)

type cliDeps struct {
	stdout        io.Writer
	stderr        io.Writer
	auditPath     string
	sessionDir    string
	readerFactory readerFactoryFunc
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

func newRootCmd(deps cliDeps) *cobra.Command {
	var flags globalFlags

	root := &cobra.Command{
		Use:           "kais-cli",
		Short:         "kais — AI-native, model-agnostic Kubernetes SRE engine (headless CLI)",
		SilenceUsage:  true,
		SilenceErrors: true,
	}

	root.PersistentFlags().StringVarP(&flags.namespace, "namespace", "n", "", "Kubernetes namespace scope (empty for all namespaces)")
	root.PersistentFlags().StringVar(&flags.context, "context", "", "kubeconfig context override")
	root.PersistentFlags().StringVar(&flags.kubeconfig, "kubeconfig", "", "explicit kubeconfig file path")
	root.PersistentFlags().StringVar(&flags.configDir, "config", "", "kais config directory containing kais.yaml")
	root.PersistentFlags().StringVar(&flags.format, "format", "table", "output format: table | json | md")
	root.PersistentFlags().BoolVar(&flags.readOnly, "readonly", false, "enforce read-only observe policy mode")
	root.PersistentFlags().BoolVar(&flags.airgapped, "airgapped", false, "block external AI endpoints and use local/Tier-0 fallback")

	buildOrch := func(ctx context.Context, needDeep bool) (*orchestrator.Orchestrator, *config.Config, func(), error) {
		cfg, err := config.Load(config.LoadOptions{
			ConfigDir: flags.configDir,
			Airgapped: flags.airgapped,
			ReadOnly:  flags.readOnly,
		})
		if err != nil {
			return nil, nil, nil, err
		}
		scrubber, err := redact.NewScrubber(redact.Options{
			Mode:             cfg.Redaction.Mode,
			AllowDeepContext: cfg.Redaction.AllowDeepContext,
			CustomPatterns:   cfg.Redaction.CustomPatterns,
		})
		if err != nil {
			return nil, nil, nil, err
		}

		reader, ctxName, err := deps.readerFactory(flags.kubeconfig, flags.context)
		if err != nil {
			return nil, nil, nil, err
		}

		auditPath := deps.auditPath
		if auditPath == "" {
			auditPath = policy.DefaultAuditPath()
		}
		gate := policy.NewGate(cfg.Policy, flags.readOnly, policy.NewAuditStore(auditPath))

		var s1 engine.DecisionRouter
		if p, ok := cfg.AI.Profiles[cfg.AI.System1Profile]; ok {
			s1 = agent.NewDecisionRouter(agent.DecisionConfig{
				Profile:   p,
				Airgapped: cfg.Airgapped,
				Scrubber:  scrubber,
			})
		}

		var s2 engine.DeepAgent
		if needDeep && len(cfg.AI.Profiles) > 0 {
			sessDir := deps.sessionDir
			if sessDir == "" {
				sessDir = agent.DefaultSessionDir()
			}
			userSkills := ""
			if cfg.SourceFile != "" {
				userSkills = filepath.Join(filepath.Dir(cfg.SourceFile), "skills")
			}
			if rt, rErr := agent.NewRuntime(ctx, agent.RuntimeConfig{
				AIConfig:       cfg.AI,
				Airgapped:      cfg.Airgapped,
				Reader:         reader,
				PolicyGate:     gate,
				Scrubber:       scrubber,
				ClusterContext: ctxName,
				SessionDir:     sessDir,
				UserSkillsDir:  userSkills,
			}); rErr == nil {
				s2 = rt
			}
		}

		orch := orchestrator.New(orchestrator.Dependencies{
			Reader:         reader,
			DecisionRouter: s1,
			DeepAgent:      s2,
			PolicyGate:     gate,
			Scrubber:       scrubber,
			ClusterContext: ctxName,
			Namespace:      flags.namespace,
		})
		return orch, cfg, reader.Close, nil
	}

	// 1. health
	healthCmd := &cobra.Command{
		Use:   "health",
		Short: "Run all 13 deterministic RBAC/API-isolated Tier-1 health analyzers (0 LLM tokens)",
		RunE: func(cmd *cobra.Command, _ []string) error {
			orch, _, cleanup, err := buildOrch(cmd.Context(), false)
			if err != nil {
				return err
			}
			defer cleanup()
			view, err := orch.Dispatch(cmd.Context(), engine.Action{
				Kind:      engine.ActionCLI,
				Input:     "health",
				Namespace: flags.namespace,
				Format:    flags.format,
			}, nil)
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
			orch, _, cleanup, err := buildOrch(cmd.Context(), false)
			if err != nil {
				return err
			}
			defer cleanup()
			view, err := orch.Dispatch(cmd.Context(), engine.Action{
				Kind:      engine.ActionCLI,
				Input:     "upgrade-check",
				Namespace: flags.namespace,
				Format:    flags.format,
			}, nil)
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
			orch, _, cleanup, err := buildOrch(cmd.Context(), false)
			if err != nil {
				return err
			}
			defer cleanup()
			view, err := orch.Dispatch(cmd.Context(), engine.Action{
				Kind:      engine.ActionCLI,
				Input:     "perf " + args[0],
				Namespace: flags.namespace,
				Format:    flags.format,
			}, nil)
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
			orch, _, cleanup, err := buildOrch(cmd.Context(), deepFlag)
			if err != nil {
				return err
			}
			defer cleanup()
			view, err := orch.Dispatch(cmd.Context(), engine.Action{
				Kind:      engine.ActionCLI,
				Input:     "diagnose " + args[0],
				Namespace: flags.namespace,
				Format:    flags.format,
				Deep:      deepFlag,
			}, nil)
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	diagnoseCmd.Flags().BoolVar(&deepFlag, "deep", false, "escalate to System 2 ADK-Go v2 deep reasoning")

	// 5. ask
	var sessionID string
	askCmd := &cobra.Command{
		Use:   "ask <query>",
		Short: "Route a natural-language SRE query through the centralized System-1/System-2 orchestrator",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			query := strings.Join(args, " ")
			orch, _, cleanup, err := buildOrch(cmd.Context(), !flags.airgapped)
			if err != nil {
				return err
			}
			defer cleanup()
			view, err := orch.Dispatch(cmd.Context(), engine.Action{
				Kind:      engine.ActionNaturalLanguage,
				Input:     query,
				Namespace: flags.namespace,
				Format:    flags.format,
				SessionID: sessionID,
			}, nil)
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	askCmd.Flags().StringVar(&sessionID, "session", "", "optional JSONL session ID to continue")

	// 6. models --check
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

	// 7. undo
	var undoDryRun bool
	var undoYes bool
	undoCmd := &cobra.Command{
		Use:   "undo <audit-id>",
		Short: "Preview or apply a Server-Side Dry-Run rollback from audit.jsonl",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if !undoDryRun && !undoYes {
				return fmt.Errorf("undo requires --dry-run to preview or --yes to apply rollback for audit %q", args[0])
			}
			orch, _, cleanup, err := buildOrch(cmd.Context(), false)
			if err != nil {
				return err
			}
			defer cleanup()
			input := args[0]
			if undoDryRun {
				input += " --dry-run"
			}
			view, err := orch.Dispatch(cmd.Context(), engine.Action{
				Kind:      engine.ActionUndo,
				Input:     input,
				Namespace: flags.namespace,
				Format:    flags.format,
			}, nil)
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	undoCmd.Flags().BoolVar(&undoDryRun, "dry-run", false, "preview rollback diff without applying")
	undoCmd.Flags().BoolVar(&undoYes, "yes", false, "confirm rollback execution")

	root.AddCommand(healthCmd, upgradeCmd, perfCmd, diagnoseCmd, askCmd, modelsCmd, undoCmd)
	return root
}
