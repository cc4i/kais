package main

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/doctor"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/health"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

var version = "v0.2.0-dev"

// readerFactoryFunc builds a single reader (used for in-cluster access when no local kubeconfig exists).
type readerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ClusterReader, string, error)

// contextManagerFactoryFunc builds the single-owner local kubeconfig ContextManager.
type contextManagerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ContextManager, error)

type cliDeps struct {
	stdin                 io.Reader
	stdout                io.Writer
	stderr                io.Writer
	auditPath             string
	sessionDir            string
	isTTY                 func() bool
	stopSignal            func()
	rolloutWatchTimeout   time.Duration
	rolloutPollInterval   time.Duration
	readerFactory         readerFactoryFunc
	contextManagerFactory contextManagerFactoryFunc
	ollamaProbe           func(context.Context) (string, bool)
	httpClient            *http.Client
}

type hitlFlags struct {
	yes   bool
	no    bool
	force bool
}

type globalFlags struct {
	namespace     string
	allNamespaces bool
	context       string
	kubeconfig    string
	configDir     string
	format        string
	readOnly      bool
	airgapped     bool
}

type buildOptions struct {
	needDeep      bool
	autoBootstrap bool
	// allowInClusterFallback permits falling back to readerFactory when local kubeconfig has
	// zero contexts and no --kubeconfig/--context flag was given (never for `ctx`).
	allowInClusterFallback bool
	// allowNoCluster allows local audit/session inspection (`audit`, `undo --list`, `sessions`) to run without
	// any reachable cluster or kubeconfig.
	allowNoCluster bool
	// needSessionStore initializes the shared lazy JSONLSessionService without requiring System 2 or a cluster.
	needSessionStore bool
}

func newRootCmd(deps cliDeps) *cobra.Command {
	var flags globalFlags

	root := &cobra.Command{
		Use:           "kais-cli",
		Version:       version,
		Short:         "kais — AI-native, model-agnostic Kubernetes SRE engine (headless CLI)",
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if flags.allNamespaces && cmd.Flags().Changed("namespace") && strings.TrimSpace(flags.namespace) != "" {
				return errors.New("--all-namespaces (-A) cannot be combined with --namespace (-n)")
			}
			return validateFormat(flags.format)
		},
	}
	if deps.stdout != nil {
		root.SetOut(deps.stdout)
	}
	if deps.stderr != nil {
		root.SetErr(deps.stderr)
	}

	root.PersistentFlags().StringVarP(&flags.namespace, "namespace", "n", "", "Kubernetes namespace scope (empty for all namespaces)")
	root.PersistentFlags().BoolVarP(&flags.allNamespaces, "all-namespaces", "A", false, "list resources across all namespaces")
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
			ConfigDir:     flags.configDir,
			Airgapped:     flags.airgapped,
			ReadOnly:      flags.readOnly,
			AutoBootstrap: opts.autoBootstrap,
			OllamaProbe:   deps.ollamaProbe,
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
		if ac, ok := mgr.(engine.AirgapConfigurable); ok {
			ac.SetAirgapped(cfg.Airgapped)
		}
		if ac, ok := reader.(engine.AirgapConfigurable); ok {
			ac.SetAirgapped(cfg.Airgapped)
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

		var sessSvc *agent.JSONLSessionService
		if opts.needDeep || opts.needSessionStore {
			sessDir := deps.sessionDir
			if sessDir == "" {
				sessDir = agent.DefaultSessionDir()
			}
			svc, sErr := agent.NewJSONLSessionService(sessDir, scrubber)
			if sErr != nil {
				cleanup()
				return nil, nil, fmt.Errorf("initialize session store: %w", sErr)
			}
			sessSvc = svc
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
			if cfg.ConfigDir != "" {
				userSkills = filepath.Join(cfg.ConfigDir, "skills")
			}
			rt, rErr := agent.NewRuntime(ctx, agent.RuntimeConfig{
				AIConfig:            cfg.AI,
				MCPConfig:           cfg.MCP,
				Airgapped:           cfg.Airgapped,
				ContextManager:      mgr,
				Reader:              reader,
				PolicyGate:          gate,
				Scrubber:            scrubber,
				ClusterContext:      ctxName,
				SessionDir:          sessDir,
				SessionService:      sessSvc,
				UserSkillsDir:       userSkills,
				RolloutWatchTimeout: deps.rolloutWatchTimeout,
				RolloutPollInterval: deps.rolloutPollInterval,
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

		kaisViews, k9sViews, viewWarns := config.LoadEffectiveViews(cfg)
		if deps.stderr != nil {
			for _, w := range viewWarns {
				_, _ = fmt.Fprintf(deps.stderr, "warning: %s\n", w)
			}
		}

		orch := orchestrator.New(orchestrator.Dependencies{
			ContextManager: mgr,
			Reader:         reader,
			DecisionRouter: s1,
			DeepAgent:      s2,
			SessionCatalog: sessSvc,
			PolicyGate:     gate,
			Scrubber:       scrubber,
			ClusterContext: ctxName,
			Namespace:      effectiveCLINamespace(flags),
			ViewsConfig:    kaisViews,
			K9sViews:       k9sViews,
			ViewsDir:       cfg.ConfigDir,
		})
		return orch, cleanup, nil
	}

	dispatch := func(cmd *cobra.Command, opts buildOptions, act engine.Action) (*engine.ViewSpec, error) {
		orch, cleanup, err := buildOrch(cmd.Context(), opts)
		if err != nil {
			return nil, err
		}
		defer cleanup()
		act.Namespace = effectiveCLINamespace(flags)
		act.Format = flags.format
		return orch.Dispatch(cmd.Context(), act, nil)
	}
	dispatchWithHITL := func(cmd *cobra.Command, opts buildOptions, act engine.Action, hf hitlFlags, wantLast bool) error {
		orch, cleanup, err := buildOrch(cmd.Context(), opts)
		if err != nil {
			return err
		}
		defer cleanup()

		startCtx := orch.Workspace().ClusterContext
		act.Namespace = effectiveCLINamespace(flags)
		act.Format = flags.format

		isJSON := strings.EqualFold(strings.TrimSpace(flags.format), "json")
		if opts.needDeep {
			if wantLast {
				sessions, lErr := orch.ListSessions(cmd.Context(), "")
				if lErr != nil {
					return lErr
				}
				if len(sessions) > 0 {
					act.SessionID = sessions[0].ID
				} else {
					act.SessionID = ""
					if !isJSON && deps.stderr != nil {
						_, _ = fmt.Fprintln(deps.stderr, "No previous Kopilot sessions found; starting a new session")
					}
				}
			}
			if strings.TrimSpace(act.SessionID) == "" {
				act.SessionID = newCLISessionID(startCtx)
			}
		}

		var onDelta func(engine.StreamDelta)
		if !isJSON && deps.stderr != nil {
			onDelta = func(d engine.StreamDelta) {
				if status := sanitizeCLIStatus(d.Status); status != "" {
					_, _ = fmt.Fprintln(deps.stderr, status)
				}
			}
		}

		view, err := orch.Dispatch(cmd.Context(), act, onDelta)
		if err != nil {
			return err
		}
		var runErr error
		if view == nil || view.PendingConfirmation == nil {
			runErr = renderViewSpec(deps.stdout, view, flags.format)
		} else {
			runErr = handleCLIPendingConfirmation(cmd.Context(), orch, deps, flags, startCtx, view, hf, isJSON, onDelta)
		}
		if runErr != nil {
			return runErr
		}
		if opts.needDeep && !isJSON && deps.stderr != nil {
			sid := strings.TrimSpace(act.SessionID)
			if sid == "" && view != nil {
				sid = strings.TrimSpace(view.SessionID)
			}
			if sid != "" {
				printCLISessionResumeHints(deps.stderr, flags, startCtx, orch.Workspace().ClusterContext, sid)
			}
		}
		return nil
	}
	tier0 := buildOptions{allowInClusterFallback: true}

	// 1. health
	healthCmd := &cobra.Command{
		Use:   "health",
		Short: "Run all 17 deterministic RBAC/API-isolated Tier-1 health analyzers (0 LLM tokens)",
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
			input := "upgrade-check"
			if strings.TrimSpace(targetVersion) != "" {
				_, _, norm, err := health.ParseTargetK8sVersion(targetVersion)
				if err != nil {
					return err
				}
				input += " --target-version " + norm
			}
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	upgradeCmd.Flags().StringVar(&targetVersion, "target-version", "", "optional target Kubernetes version (e.g. 1.35 or v1.35)")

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
	var diagSessionID string
	var diagHITL hitlFlags
	diagnoseCmd := &cobra.Command{
		Use:   "diagnose <kind/name>",
		Short: "Correlate health, deep perf signals, blast-radius graph, and optional System 2 RCA",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sessID, wantLast, err := validateCLISessionFlag(diagSessionID)
			if err != nil {
				return err
			}
			if !deepFlag && sessID != "" {
				return errors.New("--session on diagnose requires --deep")
			}
			if err := validateHITLFlags(diagHITL, flags.readOnly, deepFlag, true); err != nil {
				return err
			}
			return dispatchWithHITL(cmd, buildOptions{needDeep: deepFlag, autoBootstrap: deepFlag, allowInClusterFallback: true},
				engine.Action{Kind: engine.ActionCLI, Input: "diagnose " + args[0], Deep: deepFlag, SessionID: sessID}, diagHITL, wantLast)
		},
	}
	diagnoseCmd.Flags().BoolVar(&deepFlag, "deep", false, "escalate to System 2 ADK-Go v2 deep reasoning")
	diagnoseCmd.Flags().StringVarP(&diagSessionID, "session", "s", "", "optional Kopilot JSONL session ID to continue (requires --deep; or \"last\")")
	diagnoseCmd.Flags().BoolVar(&diagHITL.yes, "yes", false, "approve a pending remediation patch proposed by --deep")
	diagnoseCmd.Flags().BoolVar(&diagHITL.no, "no", false, "reject any pending remediation patch proposed by --deep")
	diagnoseCmd.Flags().BoolVar(&diagHITL.force, "force", false, "override PDB blockers when combined with --yes")
	normalizeSessionFlags(diagnoseCmd.Flags())

	// 5. ask (natural language -> LLM only)
	var sessionID string
	var askHITL hitlFlags
	askCmd := &cobra.Command{
		Use:   "ask <query>",
		Short: "Answer a natural-language request with the configured System 2 model and structured cluster tools",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			sessID, wantLast, err := validateCLISessionFlag(sessionID)
			if err != nil {
				return err
			}
			if err := validateHITLFlags(askHITL, flags.readOnly, true, false); err != nil {
				return err
			}
			return dispatchWithHITL(cmd, buildOptions{needDeep: true, autoBootstrap: true, allowInClusterFallback: true}, engine.Action{
				Kind:      engine.ActionNaturalLanguage,
				Input:     strings.Join(args, " "),
				SessionID: sessID,
			}, askHITL, wantLast)
		},
	}
	askCmd.Flags().StringVarP(&sessionID, "session", "s", "", "optional JSONL session ID to continue (or \"last\" for most recent)")
	askCmd.Flags().BoolVar(&askHITL.yes, "yes", false, "approve a pending remediation patch")
	askCmd.Flags().BoolVar(&askHITL.no, "no", false, "reject any pending remediation patch")
	askCmd.Flags().BoolVar(&askHITL.force, "force", false, "override PDB blockers when combined with --yes")
	normalizeSessionFlags(askCmd.Flags())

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
				ConfigDir:     flags.configDir,
				Airgapped:     flags.airgapped,
				ReadOnly:      flags.readOnly,
				AutoBootstrap: checkFlag,
				OllamaProbe:   deps.ollamaProbe,
			})
			if err != nil {
				return err
			}
			var results []engine.ModelHealth
			if checkFlag {
				client := deps.httpClient
				if client == nil {
					client = &http.Client{Timeout: 3 * time.Second}
				}
				results = agent.CheckConfiguredModels(cmd.Context(), cfg.AI, cfg.Airgapped, client)
			} else {
				results = agent.ListConfiguredModels(cfg.AI, cfg.Airgapped)
			}
			return renderModelHealth(deps.stdout, results, flags.format)
		},
	}
	modelsCmd.Flags().BoolVar(&checkFlag, "check", true, "probe reachability and airgap compliance for configured profiles")

	// 8. audit
	var auditWide bool
	var auditSort string
	var auditCols string
	auditCmd := &cobra.Command{
		Use:   "audit",
		Short: "Inspect recorded patch and rollback entries in local audit.jsonl (works offline)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			input := buildTableFlagsInput(":audit", auditWide, auditSort, auditCols)
			view, err := dispatch(cmd, buildOptions{allowInClusterFallback: true, allowNoCluster: true}, engine.Action{Kind: engine.ActionCLI, Input: input})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	auditCmd.Flags().BoolVar(&auditWide, "wide", false, "include extra audit columns (TIME, CONTEXT, MODEL)")
	auditCmd.Flags().StringVar(&auditSort, "sort", "", "sort by column[:asc|:desc]")
	auditCmd.Flags().StringVar(&auditCols, "cols", "", "comma-separated columns to display")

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
	var dashAll bool
	dashCmd := &cobra.Command{
		Use:   "dash [sre|compute|topo|net] [target]",
		Short: "Render one of the 4 built-in SRE cockpits (sre, compute, topo, net) with zero LLM tokens",
		Args:  cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if dashAll {
				if len(args) > 1 {
					return errors.New("--all is only supported on 'dash' or 'dash sre'")
				}
				if len(args) == 1 && !strings.EqualFold(strings.TrimSpace(args[0]), "sre") {
					return fmt.Errorf("--all is only supported on 'dash sre', not 'dash %s'", strings.TrimSpace(args[0]))
				}
			}
			input := "dash"
			if len(args) > 0 {
				input += " " + strings.Join(args, " ")
			}
			if dashBottomUp {
				input += " --bottom-up"
			}
			if dashAll {
				input += " --all"
			}
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	dashCmd.Flags().BoolVar(&dashBottomUp, "bottom-up", false, "reverse blast-radius traversal direction for dash topo/net")
	dashCmd.Flags().BoolVar(&dashAll, "all", false, "include posture and upgrade advisories on dash sre")

	// 11. flows
	var flowsVerdict, flowsSort string
	var flowsLimit int
	flowsCmd := &cobra.Command{
		Use:   "flows [pod|ns/pod]",
		Short: "Inspect bounded Hubble L3/L4/L7 eBPF network flows (--verdict, --limit)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			normNS := effectiveCLINamespace(flags)
			var b strings.Builder
			b.WriteString("flows")
			if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
				b.WriteString(" ")
				b.WriteString(strings.TrimSpace(args[0]))
			}
			if flags.allNamespaces || normNS == "" {
				b.WriteString(" -A")
			} else {
				b.WriteString(" -n ")
				b.WriteString(normNS)
			}
			if v := strings.TrimSpace(flowsVerdict); v != "" {
				b.WriteString(" --verdict=")
				b.WriteString(v)
			}
			if c.Flags().Changed("limit") || flowsLimit > 0 {
				b.WriteString(" --limit=")
				b.WriteString(strconv.Itoa(flowsLimit))
			}
			if s := strings.TrimSpace(flowsSort); s != "" {
				b.WriteString(" --sort=")
				b.WriteString(s)
			}
			view, err := dispatch(c, tier0, engine.Action{Kind: engine.ActionCLI, Input: b.String(), Namespace: normNS})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	flowsCmd.Flags().StringVar(&flowsVerdict, "verdict", "", "filter by flow verdict (DROPPED, FORWARDED, ERROR, AUDIT)")
	flowsCmd.Flags().IntVar(&flowsLimit, "limit", 0, "maximum flow records to retrieve (<= 200)")
	flowsCmd.Flags().StringVar(&flowsSort, "sort", "", "sort flows by column[:asc|:desc]")

	// 12. sessions (offline persisted JSONL session listing)
	sessionsCmd := &cobra.Command{
		Use:   "sessions",
		Short: "List persisted Kopilot JSONL sessions (works offline without cluster or API key)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			view, err := dispatch(cmd, buildOptions{allowNoCluster: true, needSessionStore: true}, engine.Action{
				Kind:  engine.ActionCLI,
				Input: ":sessions",
			})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}

	// 13. init
	var initForce bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Write a schema-valid starter kais.yaml (0600, env-var references only)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			path, err := config.WriteStarterConfig(flags.configDir, initForce)
			if err != nil {
				return err
			}
			out := deps.stdout
			if out == nil {
				out = cmd.OutOrStdout()
			}
			_, err = fmt.Fprintf(out, "Wrote %s (0600). Export GEMINI_API_KEY or ANTHROPIC_API_KEY and run 'kais doctor'.\n", path)
			return err
		},
	}
	initCmd.Flags().BoolVar(&initForce, "force", false, "atomically overwrite an existing regular kais.yaml")

	// 14. doctor
	doctorCmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run bounded, read-only pre-flight diagnostics for cluster access, RBAC, AI profiles, MCP, and skills",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var readerFn func(kubeconfig, kubeContext string) (engine.ClusterReader, error)
			if deps.readerFactory != nil {
				readerFn = func(kubeconfig, kubeContext string) (engine.ClusterReader, error) {
					r, _, err := deps.readerFactory(kubeconfig, kubeContext)
					return r, err
				}
			}
			rep := doctor.Run(cmd.Context(), doctor.Options{
				ConfigDir:             flags.configDir,
				Kubeconfig:            flags.kubeconfig,
				Context:               flags.context,
				Airgapped:             flags.airgapped,
				ReadOnly:              flags.readOnly,
				ContextManagerFactory: deps.contextManagerFactory,
				ReaderFactory:         readerFn,
				OllamaProbe:           deps.ollamaProbe,
				HTTPClient:            deps.httpClient,
			})
			out := deps.stdout
			if out == nil {
				out = cmd.OutOrStdout()
			}
			if err := doctor.FormatReport(out, rep, flags.format); err != nil {
				return err
			}
			if rep.HasFailures() {
				return errors.New("doctor found one or more failing checks")
			}
			return nil
		},
	}

	root.AddCommand(healthCmd, upgradeCmd, perfCmd, diagnoseCmd, askCmd, ctxCmd, modelsCmd, auditCmd, undoCmd, dashCmd, flowsCmd, sessionsCmd, initCmd, doctorCmd)

	registerResourceCLI := func(kind string, aliases []string, short string) {
		var wide bool
		var sortFlag, colsFlag string
		cmd := &cobra.Command{
			Use:     kind,
			Aliases: aliases,
			Short:   short,
			Args:    cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				normNS := effectiveCLINamespace(flags)
				input := buildResourceCLIInput(kind, normNS, flags.allNamespaces || normNS == "", wide, sortFlag, colsFlag)
				view, err := dispatch(c, tier0, engine.Action{Kind: engine.ActionCLI, Input: input, Namespace: normNS})
				if err != nil {
					return err
				}
				return renderViewSpec(deps.stdout, view, flags.format)
			},
		}
		cmd.Flags().BoolVar(&wide, "wide", false, "show additional wide columns")
		cmd.Flags().StringVar(&sortFlag, "sort", "", "sort by column[:asc|:desc]")
		cmd.Flags().StringVar(&colsFlag, "cols", "", "comma-separated column names or HEADER:.path specs")
		root.AddCommand(cmd)
	}

	type resourceSubSpec struct {
		use     string
		aliases []string
		short   string
	}
	for _, spec := range []resourceSubSpec{
		{"po", []string{"pod", "pods"}, "List Pods with compact CPU/MEM usage"},
		{"no", []string{"node", "nodes"}, "List cluster Nodes with status, CPU/MEM, and version"},
		{"deploy", []string{"deployment", "deployments"}, "List Deployments with replica readiness"},
		{"sts", []string{"statefulset", "statefulsets"}, "List StatefulSets"},
		{"ds", []string{"daemonset", "daemonsets"}, "List DaemonSets"},
		{"rs", []string{"replicaset", "replicasets"}, "List ReplicaSets"},
		{"job", []string{"jobs"}, "List batch Jobs"},
		{"cj", []string{"cronjob", "cronjobs"}, "List CronJobs"},
		{"svc", []string{"service", "services"}, "List Services"},
		{"ing", []string{"ingress", "ingresses"}, "List Ingresses"},
		{"eps", []string{"endpointslice", "endpointslices"}, "List EndpointSlices"},
		{"ep", []string{"endpoint", "endpoints"}, "List legacy Endpoints"},
		{"netpol", []string{"networkpolicy", "networkpolicies"}, "List NetworkPolicies"},
		{"ev", []string{"event", "events"}, "List cluster Events"},
		{"cm", []string{"configmap", "configmaps"}, "List ConfigMaps"},
		{"sec", []string{"secret", "secrets"}, "List Secrets (metadata and key counts only)"},
		{"pvc", []string{"persistentvolumeclaim", "persistentvolumeclaims"}, "List PersistentVolumeClaims"},
		{"pv", []string{"persistentvolume", "persistentvolumes"}, "List PersistentVolumes"},
		{"hpa", []string{"horizontalpodautoscaler", "horizontalpodautoscalers"}, "List HorizontalPodAutoscalers"},
		{"pdb", []string{"poddisruptionbudget", "poddisruptionbudgets"}, "List PodDisruptionBudgets"},
		{"ns", []string{"namespace", "namespaces"}, "List Namespaces"},
		{"crd", []string{"crds", "customresourcedefinition", "customresourcedefinitions"}, "List CustomResourceDefinitions"},
		{"gtw", []string{"gateway", "gateways"}, "List Gateway API Gateways"},
		{"gc", []string{"gatewayclass", "gatewayclasses"}, "List Gateway API GatewayClasses"},
		{"httproute", []string{"httproutes"}, "List Gateway API HTTPRoutes"},
		{"grpcroute", []string{"grpcroutes"}, "List Gateway API GRPCRoutes"},
		{"refgrant", []string{"referencegrant", "referencegrants"}, "List Gateway API ReferenceGrants"},
		{"fqdnnp", []string{"fqdnnetworkpolicy", "fqdnnetworkpolicies"}, "List GKE Dataplane V2 FQDNNetworkPolicies"},
		{"netlog", []string{"networklogging", "networkloggings"}, "List GKE Dataplane V2 NetworkLoggings"},
		{"sneg", []string{"servicenetworkendpointgroup", "servicenetworkendpointgroups"}, "List GKE ServiceNetworkEndpointGroups"},
	} {
		registerResourceCLI(spec.use, spec.aliases, spec.short)
	}

	var getWide bool
	var getSort, getCols string
	getCmd := &cobra.Command{
		Use:   "get <kind>",
		Short: "List any Kubernetes resource kind (including CRDs) with --wide, --sort, or --cols",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			normNS := effectiveCLINamespace(flags)
			input := buildResourceCLIInput(args[0], normNS, flags.allNamespaces || normNS == "", getWide, getSort, getCols)
			view, err := dispatch(c, tier0, engine.Action{Kind: engine.ActionCLI, Input: input, Namespace: normNS})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	getCmd.Flags().BoolVar(&getWide, "wide", false, "show additional wide columns")
	getCmd.Flags().StringVar(&getSort, "sort", "", "sort by column[:asc|:desc]")
	getCmd.Flags().StringVar(&getCols, "cols", "", "comma-separated column names or HEADER:.path specs")
	root.AddCommand(getCmd)

	return root
}

func normalizeSessionFlags(fs *pflag.FlagSet) {
	if fs == nil {
		return
	}
	fs.SetNormalizeFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		switch name {
		case "session-id", "session_id":
			return pflag.NormalizedName("session")
		default:
			return pflag.NormalizedName(name)
		}
	})
}

func validateCLISessionFlag(raw string) (trimmed string, wantLast bool, err error) {
	trimmed = strings.TrimSpace(raw)
	if trimmed == "" {
		return "", false, nil
	}
	if strings.EqualFold(trimmed, "last") || strings.EqualFold(trimmed, "latest") {
		return trimmed, true, nil
	}
	if err := engine.ValidateSessionID(trimmed); err != nil {
		return "", false, fmt.Errorf("invalid --session %q: %w", trimmed, err)
	}
	return trimmed, false, nil
}

func newCLISessionID(ctxName string) string {
	seg := engine.SanitizeSessionIDSegment(ctxName, 64)
	var rnd [3]byte
	if _, err := rand.Read(rnd[:]); err != nil {
		return fmt.Sprintf("cli-%s-%x", seg, time.Now().UnixNano()&0xffffff)
	}
	return fmt.Sprintf("cli-%s-%s", seg, hex.EncodeToString(rnd[:]))
}

func printCLISessionResumeHints(w io.Writer, flags globalFlags, startCtx, activeCtx, sid string) {
	if w == nil || strings.TrimSpace(sid) == "" {
		return
	}
	ctxArg := strings.TrimSpace(flags.context)
	active := strings.TrimSpace(activeCtx)
	switch {
	case ctxArg != "" && active != "":
		ctxArg = active
	case ctxArg == "" && active != "" && active != strings.TrimSpace(startCtx):
		ctxArg = active
	}
	baseOpts := engine.ResumeCommandOptions{
		SessionID:     sid,
		Context:       ctxArg,
		Namespace:     strings.TrimSpace(flags.namespace),
		AllNamespaces: flags.allNamespaces,
		Kubeconfig:    strings.TrimSpace(flags.kubeconfig),
		ConfigDir:     strings.TrimSpace(flags.configDir),
		ReadOnly:      flags.readOnly,
		Airgapped:     flags.airgapped,
	}
	cliOpts := baseOpts
	cliOpts.Binary = "kais-cli"
	cliOpts.Subcommand = "ask"
	cliOpts.QueryHint = "<follow-up>"

	tuiOpts := baseOpts
	tuiOpts.Binary = "kais"
	if tuiOpts.AllNamespaces {
		tuiOpts.AllNamespaces = false
		tuiOpts.Namespace = "all"
	}

	cliCmd := engine.FormatSessionResumeCommand(cliOpts)
	tuiCmd := engine.FormatSessionResumeCommand(tuiOpts)
	if cliCmd != "" && tuiCmd != "" {
		_, _ = fmt.Fprintf(w, "\nResume Kopilot session: %s\nOpen in TUI:            %s\n", cliCmd, tuiCmd)
	}
}

func effectiveCLINamespace(flags globalFlags) string {
	if flags.allNamespaces {
		return ""
	}
	return normalizeCLINamespace(flags.namespace)
}

func buildResourceCLIInput(kind, normNS string, allNS, wide bool, sortSpec, colsSpec string) string {
	base := strings.TrimSpace(kind)
	if allNS || normNS == "" {
		base += " -A"
	} else {
		base += " -n " + normNS
	}
	return buildTableFlagsInput(base, wide, sortSpec, colsSpec)
}

func buildTableFlagsInput(base string, wide bool, sortSpec, colsSpec string) string {
	var b strings.Builder
	b.WriteString(base)
	if wide {
		b.WriteString(" --wide")
	}
	if s := strings.TrimSpace(sortSpec); s != "" {
		b.WriteString(" --sort=")
		b.WriteString(s)
	}
	if c := strings.TrimSpace(colsSpec); c != "" {
		b.WriteString(" --cols=")
		b.WriteString(c)
	}
	return b.String()
}

func validateHITLFlags(hf hitlFlags, readOnly, needDeep, isDiagnose bool) error {
	if isDiagnose && !needDeep && (hf.yes || hf.no || hf.force) {
		return errors.New("--yes, --no, and --force on diagnose require --deep")
	}
	if hf.yes && hf.no {
		return errors.New("--yes and --no are mutually exclusive")
	}
	if hf.force && hf.no {
		return errors.New("--force and --no are mutually exclusive")
	}
	if hf.force && !hf.yes {
		return errors.New("--force requires --yes")
	}
	if hf.yes && readOnly {
		return errors.New("--yes cannot be combined with --readonly (observe mode forbids mutations)")
	}
	return nil
}

func normalizeCLINamespace(ns string) string {
	trimmed := strings.TrimSpace(ns)
	if strings.EqualFold(trimmed, "all") || trimmed == "-" {
		return ""
	}
	return trimmed
}

func isStdinTTY(deps cliDeps) bool {
	if deps.isTTY != nil {
		return deps.isTTY()
	}
	f, ok := deps.stdin.(*os.File)
	if !ok || f == nil {
		return false
	}
	info, err := f.Stat()
	if err != nil {
		return false
	}
	return (info.Mode() & os.ModeCharDevice) != 0
}

type promptLineResult struct {
	line string
	err  error
}

func readPromptLine(ctx context.Context, r io.Reader) (string, bool, error) {
	if r == nil {
		return "", false, io.EOF
	}
	ch := make(chan promptLineResult, 1)
	go func() {
		br := bufio.NewReader(r)
		line, err := br.ReadString('\n')
		ch <- promptLineResult{line: line, err: err}
	}()
	select {
	case res := <-ch:
		return res.line, false, res.err
	case <-ctx.Done():
		return "", true, ctx.Err()
	}
}

func handleCLIPendingConfirmation(
	ctx context.Context,
	orch *orchestrator.Orchestrator,
	deps cliDeps,
	flags globalFlags,
	startCtx string,
	pendingView *engine.ViewSpec,
	hf hitlFlags,
	isJSON bool,
	onDelta func(engine.StreamDelta),
) error {
	pending := pendingView.PendingConfirmation
	confirmSessionID := strings.TrimSpace(pending.SessionID)
	if confirmSessionID == "" {
		confirmSessionID = orch.Workspace().SessionID
	}

	rejectAndRender := func(reason string, exitErr error) error {
		rejCtx, rejCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer rejCancel()
		rejView, rErr := orch.Dispatch(rejCtx, engine.Action{
			Kind:      engine.ActionConfirm,
			SessionID: confirmSessionID,
			Namespace: flags.namespace,
			Format:    flags.format,
			Confirm: &engine.ConfirmationDecision{
				ConfirmationID: pending.ID,
				Approved:       false,
				Reason:         reason,
			},
		}, nil)
		if rErr != nil {
			return rErr
		}
		if wErr := renderViewSpec(deps.stdout, rejView, flags.format); wErr != nil {
			return wErr
		}
		if exitErr != nil {
			return exitErr
		}
		return checkConfirmExitError(rejView, false)
	}

	approveAndRender := func(force bool, reason string) error {
		if deps.stopSignal != nil {
			stopHook := context.AfterFunc(ctx, deps.stopSignal)
			defer stopHook()
		}
		resView, aErr := orch.Dispatch(ctx, engine.Action{
			Kind:      engine.ActionConfirm,
			SessionID: confirmSessionID,
			Namespace: flags.namespace,
			Format:    flags.format,
			Confirm: &engine.ConfirmationDecision{
				ConfirmationID: pending.ID,
				Approved:       true,
				Force:          force,
				Reason:         reason,
			},
		}, onDelta)
		if aErr != nil {
			return aErr
		}
		if wErr := renderViewSpec(deps.stdout, resView, flags.format); wErr != nil {
			return wErr
		}
		return checkConfirmExitError(resView, true)
	}

	if hf.no {
		return rejectAndRender("rejected via --no", nil)
	}

	if hf.yes {
		if startCtx != "" && pending.Context != startCtx {
			return rejectAndRender("context changed mid-turn under --yes",
				fmt.Errorf("refusing --yes: pending context %q differs from starting context %q", pending.Context, startCtx))
		}
		if normNS := effectiveCLINamespace(flags); normNS != "" && pending.Target.Namespace != normNS {
			return rejectAndRender("target namespace outside -n scope under --yes",
				fmt.Errorf("refusing --yes: target %s is outside requested namespace %q", pending.Target.FQN(), normNS))
		}
		if pending.HasPDBBlocker && !hf.force {
			return rejectAndRender("PDB blocker requires --force under --yes",
				fmt.Errorf("refusing --yes: PDB blocker active on %s (re-run with --yes --force to override)", pending.Target.FQN()))
		}
		return approveAndRender(hf.force, "approved via --yes")
	}

	if isJSON || !isStdinTTY(deps) {
		return rejectAndRender("non-interactive confirmation refused",
			errors.New("refusing pending patch: non-interactive stdin or --format json requires --yes or --no"))
	}

	writeCLIPrompt(deps.stderr, pendingView)
	line, interrupted, rErr := readPromptLine(ctx, deps.stdin)
	if interrupted {
		if deps.stopSignal != nil {
			deps.stopSignal()
		}
		return rejectAndRender("interrupted at confirmation prompt", fmt.Errorf("confirmation interrupted: %w", rErr))
	}
	if rErr != nil && strings.TrimSpace(line) == "" {
		return rejectAndRender("stdin EOF at confirmation prompt", errors.New("confirmation aborted: unexpected EOF on stdin"))
	}

	ans := strings.ToLower(strings.TrimSpace(line))
	if pending.HasPDBBlocker {
		if ans == "f" || ans == "force" {
			return approveAndRender(true, "force-approved via interactive prompt")
		}
		return rejectAndRender("rejected at interactive PDB prompt", nil)
	}
	if ans == "y" || ans == "yes" {
		return approveAndRender(false, "approved via interactive prompt")
	}
	return rejectAndRender("rejected at interactive prompt", nil)
}

func writeCLIPrompt(w io.Writer, view *engine.ViewSpec) {
	if w == nil || view == nil || view.PendingConfirmation == nil {
		return
	}
	pending := view.PendingConfirmation
	_, _ = fmt.Fprintf(w, "\nPending Patch Confirmation: %s (context=%s)\n", pending.Target.FQN(), pending.Context)
	if view.DiffPreview != nil && view.DiffPreview.UnifiedDiff != "" {
		_, _ = fmt.Fprintf(w, "%s\n", view.DiffPreview.UnifiedDiff)
	}
	if warnings := viewPDBWarnings(view); len(warnings) > 0 {
		_, _ = fmt.Fprintln(w, "PDB Warnings:")
		for _, warn := range warnings {
			_, _ = fmt.Fprintf(w, "- %s\n", sanitizeCLIStatus(warn))
		}
	}
	if pending.HasPDBBlocker {
		_, _ = fmt.Fprintf(w, "PDB blocker active! Plain 'y' rejects. Force-apply patch to %s? [f/N]: ", pending.Target.FQN())
		return
	}
	_, _ = fmt.Fprintf(w, "Apply patch to %s? [y/N]: ", pending.Target.FQN())
}

func checkConfirmExitError(view *engine.ViewSpec, approved bool) error {
	if view == nil {
		return nil
	}
	switch view.ConfirmOutcome {
	case "conflict":
		return fmt.Errorf("patch not applied: resourceVersion conflict (audit=%s)", view.AuditID)
	case "denied":
		return fmt.Errorf("patch denied by policy or PDB guard (audit=%s)", view.AuditID)
	case "invalidated":
		return fmt.Errorf("pending confirmation invalidated (audit=%s)", view.AuditID)
	case "applied":
		if view.Rollout != nil && (view.Rollout.State == "degraded" || view.Rollout.State == "timed-out") {
			return fmt.Errorf("patch applied (audit=%s) but rollout %s: %s", view.AuditID, view.Rollout.State, view.Rollout.Message)
		}
		return nil
	case "rejected":
		if approved {
			return fmt.Errorf("patch rejected (audit=%s)", view.AuditID)
		}
		return nil
	default:
		return nil
	}
}

func sanitizeCLIStatus(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == 0x1b {
			if i+1 < len(s) && s[i+1] == '[' {
				i += 2
				for i < len(s) && (s[i] < 0x40 || s[i] > 0x7e) {
					i++
				}
				continue
			}
			if i+1 < len(s) && s[i+1] == ']' {
				i += 2
				for i < len(s) {
					if s[i] == 0x07 {
						break
					}
					if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '\\' {
						i++
						break
					}
					i++
				}
				continue
			}
			continue
		}
		if c < 0x20 || c == 0x7f {
			if c == '\t' {
				b.WriteByte(' ')
			}
			continue
		}
		b.WriteByte(c)
	}
	return strings.TrimSpace(b.String())
}
