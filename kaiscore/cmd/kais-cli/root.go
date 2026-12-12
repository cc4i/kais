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
	"github.com/cc4i/kais/kaiscore/pkg/remote"
)

var version = "v0.2.0-dev"

// readerFactoryFunc builds a single reader (used for in-cluster access when no local kubeconfig exists).
type readerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ClusterReader, string, error)

// contextManagerFactoryFunc builds the single-owner local kubeconfig ContextManager.
type contextManagerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ContextManager, error)

// contextManagerWithOptsFactoryFunc builds a ContextManager with explicit KubeContextOptions.
type contextManagerWithOptsFactoryFunc func(kubeconfigPath, contextOverride string, opts k8s.KubeContextOptions) (engine.ContextManager, error)

type cliDeps struct {
	stdin                         io.Reader
	stdout                        io.Writer
	stderr                        io.Writer
	auditPath                     string
	sessionDir                    string
	isTTY                         func() bool
	readPassword                  func() ([]byte, error)
	stopSignal                    func()
	rolloutWatchTimeout           time.Duration
	rolloutPollInterval           time.Duration
	readerFactory                 readerFactoryFunc
	contextManagerFactory         contextManagerFactoryFunc
	contextManagerWithOptsFactory contextManagerWithOptsFactoryFunc
	remoteExecutor                engine.RemoteExecutor
	portForwardManager            engine.PortForwardManager
	ollamaProbe                   func(context.Context) (string, bool)
	vertexProbe                   func(ctx context.Context, kubeContext string, airgapped bool, scrubber *redact.Scrubber) (string, bool)
	httpClient                    *http.Client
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

	resolveCluster := func(allowFallback bool, k8sOpts k8s.KubeContextOptions) (engine.ContextManager, engine.ClusterReader, string, func(), error) {
		if deps.contextManagerWithOptsFactory != nil || deps.contextManagerFactory != nil {
			var (
				mgr engine.ContextManager
				err error
			)
			if deps.contextManagerWithOptsFactory != nil {
				mgr, err = deps.contextManagerWithOptsFactory(flags.kubeconfig, flags.context, k8sOpts)
			} else {
				mgr, err = deps.contextManagerFactory(flags.kubeconfig, flags.context)
			}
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
		if dr, ok := reader.(*k8s.DirectReader); ok && dr != nil {
			dr.SetPortForwardManager(k8sOpts.PortForwardManager)
			if k8sOpts.HubbleConfig != nil {
				dr.SetHubbleConfig(*k8sOpts.HubbleConfig)
			}
		}
		return nil, reader, name, reader.Close, nil
	}

	buildOrch := func(ctx context.Context, opts buildOptions) (*orchestrator.Orchestrator, func(), error) {
		fallbackSecrets, credErr := config.LoadCredentials(flags.configDir)
		if credErr != nil {
			fallbackSecrets = nil
		}

		cfg, err := config.Load(config.LoadOptions{
			ConfigDir:       flags.configDir,
			Airgapped:       flags.airgapped,
			ReadOnly:        flags.readOnly,
			AutoBootstrap:   false,
			FallbackSecrets: fallbackSecrets,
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
		scrubber.RegisterStaticSecrets(fallbackSecrets)
		if credErr != nil && deps.stderr != nil {
			_, _ = fmt.Fprintf(deps.stderr, "warning: credentials.yaml: %s\n", scrubber.ScrubText(redact.SanitizeURLsInText(credErr.Error())))
		}

		auditPath := deps.auditPath
		if auditPath == "" {
			auditPath = policy.DefaultAuditPath()
		}
		gate := policy.NewGate(cfg.Policy, flags.readOnly, policy.NewAuditStore(auditPath)).WithScrubber(scrubber)

		remoteMgr := remote.NewManager(flags.kubeconfig, cfg.Remote, cfg.Airgapped, gate, scrubber)
		remoteExec := remoteMgr.RemoteExecutor()
		if deps.remoteExecutor != nil {
			remoteExec = deps.remoteExecutor
		}
		pfMgr := remoteMgr.PortForwardManager()
		if deps.portForwardManager != nil {
			pfMgr = deps.portForwardManager
		}

		hubbleCfg := cfg.Remote.Hubble
		k8sOpts := k8s.KubeContextOptions{
			UseInformers:       false,
			DialHook:           remoteMgr.DialHook(),
			PortForwardManager: pfMgr,
			HubbleConfig:       &hubbleCfg,
		}

		mgr, reader, ctxName, baseCleanup, err := resolveCluster(opts.allowInClusterFallback, k8sOpts)
		if err != nil {
			if !opts.allowNoCluster {
				remoteMgr.CloseAll()
				return nil, nil, err
			}
			mgr, reader, ctxName, baseCleanup = nil, nil, strings.TrimSpace(flags.context), func() {}
		}
		cleanup := func() {
			baseCleanup()
			remoteMgr.CloseAll()
		}
		if ac, ok := mgr.(engine.AirgapConfigurable); ok {
			ac.SetAirgapped(cfg.Airgapped)
		}
		if ac, ok := reader.(engine.AirgapConfigurable); ok {
			ac.SetAirgapped(cfg.Airgapped)
		}

		if opts.autoBootstrap && len(cfg.AI.Profiles) == 0 {
			var vertexProbe func() (string, bool)
			if deps.vertexProbe != nil {
				vertexProbe = func() (string, bool) {
					return deps.vertexProbe(ctx, ctxName, cfg.Airgapped, scrubber)
				}
			}
			bootCfg, bootErr := config.Load(config.LoadOptions{
				ConfigDir:       flags.configDir,
				Airgapped:       flags.airgapped,
				ReadOnly:        flags.readOnly,
				AutoBootstrap:   true,
				FallbackSecrets: fallbackSecrets,
				OllamaProbe:     deps.ollamaProbe,
				VertexProbe:     vertexProbe,
			})
			if bootErr != nil {
				cleanup()
				return nil, nil, bootErr
			}
			cfg.AI = bootCfg.AI
		}

		var s1 engine.DecisionRouter
		if p, ok := cfg.AI.Profiles[cfg.AI.System1Profile]; ok && p.Provider == engine.ProviderGeminiDecision {
			s1 = agent.NewDecisionRouter(agent.DecisionConfig{Profile: p, FallbackSecrets: fallbackSecrets, Airgapped: cfg.Airgapped, HTTPClient: deps.httpClient, Scrubber: scrubber})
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
				LocalExecConfig:     cfg.LocalExec,
				Airgapped:           cfg.Airgapped,
				FallbackSecrets:     fallbackSecrets,
				ContextManager:      mgr,
				Reader:              reader,
				PolicyGate:          gate,
				Scrubber:            scrubber,
				ClusterContext:      ctxName,
				KubeconfigPath:      flags.kubeconfig,
				SessionDir:          sessDir,
				SessionService:      sessSvc,
				UserSkillsDir:       userSkills,
				HTTPClient:          deps.httpClient,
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

		var orchOllamaProbe func(context.Context) ([]string, error)
		if deps.ollamaProbe != nil {
			orchOllamaProbe = func(pCtx context.Context) ([]string, error) {
				if m, ok := deps.ollamaProbe(pCtx); ok && strings.TrimSpace(m) != "" {
					return []string{m}, nil
				}
				return nil, nil
			}
		}

		orch := orchestrator.New(orchestrator.Dependencies{
			ContextManager:     mgr,
			Reader:             reader,
			DecisionRouter:     s1,
			DeepAgent:          s2,
			SessionCatalog:     sessSvc,
			PolicyGate:         gate,
			Scrubber:           scrubber,
			ClusterContext:     ctxName,
			Namespace:          effectiveCLINamespace(flags),
			ViewsConfig:        kaisViews,
			K9sViews:           k9sViews,
			ViewsDir:           cfg.ConfigDir,
			RemoteExecutor:     remoteExec,
			PortForwardManager: pfMgr,
			DefaultDebugImage:  cfg.Remote.DefaultDebugImage,
			ConfigDir:          cfg.ConfigDir,
			Airgapped:          cfg.Airgapped,
			FallbackSecrets:    fallbackSecrets,
			OllamaProbe:        orchOllamaProbe,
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
		Short: "Run all 21 deterministic RBAC/API-isolated Tier-1 health analyzers (0 LLM tokens)",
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
			fallbackSecrets, credErr := config.LoadCredentials(flags.configDir)
			if credErr != nil {
				if deps.stderr != nil {
					_, _ = fmt.Fprintf(deps.stderr, "warning: credentials.yaml: %s\n", redact.DefaultScrubber().ScrubText(redact.SanitizeURLsInText(credErr.Error())))
				}
				fallbackSecrets = nil
			}
			var vertexProbe func() (string, bool)
			if deps.vertexProbe != nil {
				vertexProbe = func() (string, bool) {
					return deps.vertexProbe(cmd.Context(), flags.context, flags.airgapped, nil)
				}
			}
			cfg, err := config.Load(config.LoadOptions{
				ConfigDir:       flags.configDir,
				Airgapped:       flags.airgapped,
				ReadOnly:        flags.readOnly,
				AutoBootstrap:   checkFlag,
				FallbackSecrets: fallbackSecrets,
				OllamaProbe:     deps.ollamaProbe,
				VertexProbe:     vertexProbe,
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
				results = agent.CheckConfiguredModelsWithSecrets(cmd.Context(), cfg.AI, cfg.Airgapped, nil, fallbackSecrets, client)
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

	// 10. dash [sre|compute|topo|net|accel]
	var dashBottomUp bool
	var dashAll bool
	dashCmd := &cobra.Command{
		Use:   "dash [sre|compute|topo|net|accel] [target]",
		Short: "Render one of the 5 built-in SRE cockpits (sre, compute, topo, net, accel) with zero LLM tokens",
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
	var initNonInteractive bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Interactive Kopilot setup on a TTY, or write a starter kais.yaml under --non-interactive",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if isStdinTTY(deps) && !initNonInteractive {
				in := deps.stdin
				if in == nil {
					in = os.Stdin
				}
				out := deps.stdout
				if out == nil {
					out = cmd.OutOrStdout()
				}
				errOut := deps.stderr
				if errOut == nil {
					errOut = cmd.ErrOrStderr()
				}
				_, err := config.RunInteractiveInit(cmd.Context(), config.InitOptions{
					ConfigDir:    flags.configDir,
					Airgapped:    flags.airgapped,
					Force:        initForce,
					Stdin:        in,
					Stdout:       out,
					Stderr:       errOut,
					ReadPassword: deps.readPassword,
					Probe: func(pCtx context.Context, profile engine.ModelProfile, fb map[string]string) error {
						h := agent.ProbeModelProfileWithSecrets(pCtx, profile, flags.airgapped, nil, fb, deps.httpClient)
						if !h.Healthy {
							return errors.New(h.Message)
						}
						return nil
					},
					OllamaModels: func(oCtx context.Context) ([]string, error) {
						if deps.ollamaProbe != nil {
							if m, ok := deps.ollamaProbe(oCtx); ok && strings.TrimSpace(m) != "" {
								return []string{m}, nil
							}
							return nil, nil
						}
						tagsURL, _, ok := config.ResolveOllamaTagsURL()
						if !ok {
							return nil, errors.New("invalid or blocked OLLAMA_HOST")
						}
						return config.ProbeOllamaModelsURL(oCtx, tagsURL)
					},
					VertexProject: func() (string, bool) {
						if deps.vertexProbe != nil {
							return deps.vertexProbe(cmd.Context(), flags.context, flags.airgapped, nil)
						}
						return "", false
					},
				})
				return err
			}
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
	initCmd.Flags().BoolVar(&initNonInteractive, "non-interactive", false, "write starter kais.yaml without interactive TTY prompts")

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
			fallbackSecrets, credErr := config.LoadCredentials(flags.configDir)
			if credErr != nil {
				fallbackSecrets = nil
			}
			rep := doctor.Run(cmd.Context(), doctor.Options{
				ConfigDir:             flags.configDir,
				Kubeconfig:            flags.kubeconfig,
				Context:               flags.context,
				Airgapped:             flags.airgapped,
				ReadOnly:              flags.readOnly,
				FallbackSecrets:       fallbackSecrets,
				CredentialsErr:        credErr,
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

	// 15. logs (live -f multi-pod streaming + snapshot flags)
	var (
		logsFollow        bool
		logsPrevious      bool
		logsSince         string
		logsTail          int64
		logsContainer     string
		logsTimestamps    bool
		logsAllContainers bool
	)
	logsCmd := &cobra.Command{
		Use:   "logs <pod|kind/name>",
		Short: "Fetch or live-stream (-f) scrubbed single-pod or multi-pod workload logs",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			normNS := effectiveCLINamespace(flags)
			if logsFollow {
				orch, cleanup, err := buildOrch(cmd.Context(), tier0)
				if err != nil {
					return err
				}
				defer cleanup()

				ref, err := parseCLILogTarget(args[0], normNS)
				if err != nil {
					return err
				}
				var sinceSecs int64
				if strings.TrimSpace(logsSince) != "" {
					d, dErr := time.ParseDuration(strings.TrimSpace(logsSince))
					if dErr != nil || d < time.Second || d > 7*24*time.Hour {
						return fmt.Errorf("invalid --since duration %q (must be between 1s and 168h)", logsSince)
					}
					sinceSecs = int64(d / time.Second)
				}
				if cmd.Flags().Changed("tail") && (logsTail < 1 || logsTail > 2000) {
					return fmt.Errorf("invalid --tail %d (must be between 1 and 2000)", logsTail)
				}
				ch, err := orch.StreamLogs(cmd.Context(), engine.LogStreamOptions{
					Target:        ref,
					Container:     logsContainer,
					TailLines:     logsTail,
					SinceSeconds:  sinceSecs,
					Previous:      logsPrevious,
					Follow:        true,
					Timestamps:    logsTimestamps,
					AllContainers: logsAllContainers,
				})
				if err != nil {
					return err
				}
				out := deps.stdout
				if out == nil {
					out = cmd.OutOrStdout()
				}
				for chunk := range ch {
					if err := renderLogStreamChunk(out, chunk, flags.format); err != nil {
						return err
					}
				}
				return nil
			}

			var b strings.Builder
			b.WriteString("logs ")
			b.WriteString(strings.TrimSpace(args[0]))
			if normNS != "" {
				b.WriteString(" -n ")
				b.WriteString(normNS)
			}
			if strings.TrimSpace(logsContainer) != "" {
				b.WriteString(" -c ")
				b.WriteString(strings.TrimSpace(logsContainer))
			}
			if logsPrevious {
				b.WriteString(" -p")
			}
			if strings.TrimSpace(logsSince) != "" {
				b.WriteString(" --since=")
				b.WriteString(strings.TrimSpace(logsSince))
			}
			if cmd.Flags().Changed("tail") {
				b.WriteString(" --tail=")
				b.WriteString(strconv.FormatInt(logsTail, 10))
			}
			if logsTimestamps {
				b.WriteString(" --timestamps")
			}
			if logsAllContainers {
				b.WriteString(" --all-containers")
			}
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: b.String(), Namespace: normNS})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}
	logsCmd.Flags().BoolVarP(&logsFollow, "follow", "f", false, "stream logs live (bounded <= 8 pods for workloads)")
	logsCmd.Flags().BoolVarP(&logsPrevious, "previous", "p", false, "retrieve logs from previous terminated container instance")
	logsCmd.Flags().StringVar(&logsSince, "since", "", "return logs newer than a relative duration (1s..168h)")
	logsCmd.Flags().Int64Var(&logsTail, "tail", 0, "number of trailing log lines to show (1..2000)")
	logsCmd.Flags().StringVarP(&logsContainer, "container", "c", "", "container name")
	logsCmd.Flags().BoolVar(&logsTimestamps, "timestamps", false, "include RFC3339 timestamps on each log line")
	logsCmd.Flags().BoolVar(&logsAllContainers, "all-containers", false, "include logs from all containers in target pod(s)")

	// 16. helm [release]
	helmCmd := &cobra.Command{
		Use:   "helm [release]",
		Short: "Inspect Helm v3 release metadata and revision history (zero config/values exposure)",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			normNS := effectiveCLINamespace(flags)
			input := "helm"
			if len(args) == 1 && strings.TrimSpace(args[0]) != "" {
				input += " " + strings.TrimSpace(args[0])
			}
			if flags.allNamespaces || normNS == "" {
				input += " -A"
			} else {
				input += " -n " + normNS
			}
			view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input, Namespace: normNS})
			if err != nil {
				return err
			}
			return renderViewSpec(deps.stdout, view, flags.format)
		},
	}

	// 17. scale <target> <replicas>
	var scaleHITL hitlFlags
	scaleCmd := &cobra.Command{
		Use:   "scale <target> <replicas>",
		Short: "Scale a Deployment, StatefulSet, or ReplicaSet (0..1000, propose mode required)",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateHITLFlags(scaleHITL, flags.readOnly, true, false); err != nil {
				return err
			}
			normNS := effectiveCLINamespace(flags)
			input := fmt.Sprintf("scale %s %s", strings.TrimSpace(args[0]), strings.TrimSpace(args[1]))
			if normNS != "" {
				input += " -n " + normNS
			}
			return dispatchWithHITL(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input, Namespace: normNS}, scaleHITL, false)
		},
	}
	addHITLFlags(scaleCmd, &scaleHITL)

	// 18. restart <target>
	var restartHITL hitlFlags
	restartCmd := &cobra.Command{
		Use:   "restart <target>",
		Short: "Trigger a rolling restart on a Deployment, StatefulSet, or DaemonSet (propose mode required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateHITLFlags(restartHITL, flags.readOnly, true, false); err != nil {
				return err
			}
			normNS := effectiveCLINamespace(flags)
			input := "restart " + strings.TrimSpace(args[0])
			if normNS != "" {
				input += " -n " + normNS
			}
			return dispatchWithHITL(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input, Namespace: normNS}, restartHITL, false)
		},
	}
	addHITLFlags(restartCmd, &restartHITL)

	// 19. delete <target>
	var (
		deleteHITL        hitlFlags
		deleteGracePeriod int64
		deletePropagation string
	)
	deleteCmd := &cobra.Command{
		Use:   "delete <kind/name>",
		Short: "Delete a Kubernetes resource with dry-run confirmation (blocks Secrets and system namespaces)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateHITLFlags(deleteHITL, flags.readOnly, true, false); err != nil {
				return err
			}
			normNS := effectiveCLINamespace(flags)
			var b strings.Builder
			b.WriteString("delete ")
			b.WriteString(strings.TrimSpace(args[0]))
			if normNS != "" {
				b.WriteString(" -n ")
				b.WriteString(normNS)
			}
			if cmd.Flags().Changed("grace-period") {
				b.WriteString(" --grace-period=")
				b.WriteString(strconv.FormatInt(deleteGracePeriod, 10))
			}
			if p := strings.TrimSpace(deletePropagation); p != "" {
				b.WriteString(" --propagation=")
				b.WriteString(p)
			}
			return dispatchWithHITL(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: b.String(), Namespace: normNS}, deleteHITL, false)
		},
	}
	addHITLFlags(deleteCmd, &deleteHITL)
	deleteCmd.Flags().Int64Var(&deleteGracePeriod, "grace-period", -1, "grace period seconds before termination (0..3600)")
	deleteCmd.Flags().StringVar(&deletePropagation, "propagation", "", "deletion propagation policy (Background, Foreground, Orphan)")

	// 20. cordon <node>
	var cordonHITL hitlFlags
	cordonCmd := &cobra.Command{
		Use:   "cordon <node>",
		Short: "Mark a Kubernetes node unschedulable (propose mode required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateHITLFlags(cordonHITL, flags.readOnly, true, false); err != nil {
				return err
			}
			input := "cordon " + strings.TrimSpace(args[0])
			return dispatchWithHITL(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input}, cordonHITL, false)
		},
	}
	addHITLFlags(cordonCmd, &cordonHITL)

	// 21. uncordon <node>
	var uncordonHITL hitlFlags
	uncordonCmd := &cobra.Command{
		Use:   "uncordon <node>",
		Short: "Mark a Kubernetes node schedulable (propose mode required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateHITLFlags(uncordonHITL, flags.readOnly, true, false); err != nil {
				return err
			}
			input := "uncordon " + strings.TrimSpace(args[0])
			return dispatchWithHITL(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input}, uncordonHITL, false)
		},
	}
	addHITLFlags(uncordonCmd, &uncordonHITL)

	// 22. drain <node>
	var (
		drainHITL             hitlFlags
		drainIgnoreDaemonSets bool
		drainDeleteEmptyDir   bool
		drainForce            bool
		drainTimeout          string
		drainGracePeriod      int64
	)
	drainCmd := &cobra.Command{
		Use:   "drain <node>",
		Short: "Cordon a node and evict pods respecting PodDisruptionBudgets (propose mode required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			effHITL := drainHITL
			if drainForce && drainHITL.yes {
				effHITL.force = true
			}
			if err := validateHITLFlags(effHITL, flags.readOnly, true, false); err != nil {
				return err
			}
			var b strings.Builder
			b.WriteString("drain ")
			b.WriteString(strings.TrimSpace(args[0]))
			if drainIgnoreDaemonSets {
				b.WriteString(" --ignore-daemonsets")
			}
			if drainDeleteEmptyDir {
				b.WriteString(" --delete-emptydir-data")
			}
			if drainForce {
				b.WriteString(" --force")
			}
			if t := strings.TrimSpace(drainTimeout); t != "" {
				b.WriteString(" --timeout=")
				b.WriteString(t)
			}
			if cmd.Flags().Changed("grace-period") {
				b.WriteString(" --grace-period=")
				b.WriteString(strconv.FormatInt(drainGracePeriod, 10))
			}
			return dispatchWithHITL(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: b.String()}, effHITL, false)
		},
	}
	drainCmd.Flags().BoolVar(&drainHITL.yes, "yes", false, "approve pending drain confirmation")
	drainCmd.Flags().BoolVar(&drainHITL.no, "no", false, "reject pending drain confirmation")
	drainCmd.Flags().BoolVar(&drainIgnoreDaemonSets, "ignore-daemonsets", false, "ignore DaemonSet-managed pods during drain")
	drainCmd.Flags().BoolVar(&drainDeleteEmptyDir, "delete-emptydir-data", false, "evict pods using local emptyDir storage")
	drainCmd.Flags().BoolVar(&drainForce, "force", false, "evict unmanaged standalone pods and override PDB blockers when paired with --yes")
	drainCmd.Flags().StringVar(&drainTimeout, "timeout", "", "eviction wait timeout (e.g. 60s)")
	drainCmd.Flags().Int64Var(&drainGracePeriod, "grace-period", -1, "pod eviction grace period seconds (0..3600)")

	// 23. trigger <cronjob>
	var triggerHITL hitlFlags
	triggerCmd := &cobra.Command{
		Use:   "trigger <cronjob>",
		Short: "Create a manual batch/v1 Job from a CronJob template (propose mode required)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := validateHITLFlags(triggerHITL, flags.readOnly, true, false); err != nil {
				return err
			}
			normNS := effectiveCLINamespace(flags)
			input := "trigger " + strings.TrimSpace(args[0])
			if normNS != "" {
				input += " -n " + normNS
			}
			return dispatchWithHITL(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: input, Namespace: normNS}, triggerHITL, false)
		},
	}
	addHITLFlags(triggerCmd, &triggerHITL)

	// 24. exec <pod> [-- cmd...]
	var (
		execContainer string
		execTTY       bool
		execAttach    bool
	)
	execCmd := &cobra.Command{
		Use:   "exec <pod> [-- command...]",
		Short: "Execute an interactive or non-interactive command in a container via in-process remotecommand (propose mode required)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orch, cleanup, err := buildOrch(cmd.Context(), tier0)
			if err != nil {
				return err
			}
			defer cleanup()

			ns, pod, err := parseCLIPodTarget(args[0], effectiveCLINamespace(flags))
			if err != nil {
				return err
			}
			var remoteArgs []string
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				remoteArgs = append([]string(nil), args[dash:]...)
			} else if len(args) > 1 {
				remoteArgs = append([]string(nil), args[1:]...)
			}
			useTTY := isStdinTTY(deps)
			if cmd.Flags().Changed("tty") {
				useTTY = execTTY
			}
			req, err := orch.PrepareRemoteExec(cmd.Context(), engine.ExecRequest{
				Namespace:  ns,
				Pod:        pod,
				Container:  execContainer,
				Command:    remoteArgs,
				TTY:        useTTY,
				AttachOnly: execAttach,
			})
			if err != nil {
				return err
			}
			execImpl := orch.RemoteExecutor()
			if execImpl == nil {
				return errors.New("remote executor unavailable")
			}
			return execImpl.Exec(cmd.Context(), req, engine.TTYStreams{
				Stdin:  deps.stdin,
				Stdout: deps.stdout,
				Stderr: deps.stderr,
			})
		},
	}
	execCmd.Flags().StringVarP(&execContainer, "container", "c", "", "target container name")
	execCmd.Flags().BoolVarP(&execTTY, "tty", "t", false, "allocate a pseudo-TTY (defaults to auto-detected stdin TTY)")
	execCmd.Flags().BoolVar(&execAttach, "attach", false, "attach to running container process instead of exec")

	// 25. debug <pod> [-- cmd...]
	var (
		debugImage   string
		debugTarget  string
		debugProfile string
	)
	debugCmd := &cobra.Command{
		Use:   "debug <pod> [-- command...]",
		Short: "Attach a non-privileged v1.EphemeralContainer debugger to a Pod (propose mode required)",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			orch, cleanup, err := buildOrch(cmd.Context(), tier0)
			if err != nil {
				return err
			}
			defer cleanup()

			ns, pod, err := parseCLIPodTarget(args[0], effectiveCLINamespace(flags))
			if err != nil {
				return err
			}
			var remoteArgs []string
			if dash := cmd.ArgsLenAtDash(); dash >= 0 {
				remoteArgs = append([]string(nil), args[dash:]...)
			} else if len(args) > 1 {
				remoteArgs = append([]string(nil), args[1:]...)
			}
			req, err := orch.PrepareRemoteDebug(cmd.Context(), engine.DebugRequest{
				Namespace:       ns,
				Pod:             pod,
				TargetContainer: debugTarget,
				Image:           debugImage,
				Profile:         debugProfile,
				Command:         remoteArgs,
			})
			if err != nil {
				return err
			}
			execImpl := orch.RemoteExecutor()
			if execImpl == nil {
				return errors.New("remote executor unavailable")
			}
			ephemName, err := execImpl.Debug(cmd.Context(), req, engine.TTYStreams{
				Stdin:  deps.stdin,
				Stdout: deps.stdout,
				Stderr: deps.stderr,
			})
			if err != nil {
				return err
			}
			if ephemName != "" && deps.stderr != nil {
				_, _ = fmt.Fprintf(deps.stderr, "ephemeral debug container %s exited\n", ephemName)
			}
			return nil
		},
	}
	debugCmd.Flags().StringVar(&debugImage, "image", "", "ephemeral debug container image (defaults to remote.defaultDebugImage or busybox:1.36)")
	debugCmd.Flags().StringVar(&debugTarget, "target", "", "target container name for process namespace sharing")
	debugCmd.Flags().StringVar(&debugProfile, "profile", "restricted", "security profile: restricted | general | netadmin")

	// 26. pf [list | stop <id> | <pod|svc>/<name> <local:remote|remote>]
	pfCmd := &cobra.Command{
		Use:     "pf [list | stop <id> | <pod|svc>/<name> <local:remote|remote>]",
		Aliases: []string{"port-forward", "portforward"},
		Short:   "Start, list, or stop auto-reconnecting loopback (127.0.0.1) port-forward tunnels",
		Args:    cobra.RangeArgs(0, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			normNS := effectiveCLINamespace(flags)
			if len(args) == 0 || (len(args) == 1 && strings.EqualFold(strings.TrimSpace(args[0]), "list")) {
				view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: "pf", Namespace: normNS})
				if err != nil {
					return err
				}
				return renderViewSpec(deps.stdout, view, flags.format)
			}
			if len(args) == 2 && strings.EqualFold(strings.TrimSpace(args[0]), "stop") {
				view, err := dispatch(cmd, tier0, engine.Action{Kind: engine.ActionCLI, Input: "pf stop " + strings.TrimSpace(args[1]), Namespace: normNS})
				if err != nil {
					return err
				}
				return renderViewSpec(deps.stdout, view, flags.format)
			}
			if len(args) != 2 {
				return errors.New("usage: pf [list | stop <id> | <pod|svc>/<name> <local:remote|remote>]")
			}

			orch, cleanup, err := buildOrch(cmd.Context(), tier0)
			if err != nil {
				return err
			}
			defer cleanup()

			input := fmt.Sprintf("pf %s %s", strings.TrimSpace(args[0]), strings.TrimSpace(args[1]))
			if normNS != "" {
				input += " -n " + normNS
			}
			view, err := orch.Dispatch(cmd.Context(), engine.Action{
				Kind:      engine.ActionCLI,
				Input:     input,
				Namespace: normNS,
				Format:    flags.format,
			}, nil)
			if err != nil {
				return err
			}
			if err := renderViewSpec(deps.stdout, view, flags.format); err != nil {
				return err
			}
			<-cmd.Context().Done()
			return nil
		},
	}

	root.AddCommand(
		healthCmd, upgradeCmd, perfCmd, diagnoseCmd, askCmd, ctxCmd, modelsCmd,
		auditCmd, undoCmd, dashCmd, flowsCmd, sessionsCmd, initCmd, doctorCmd,
		logsCmd, helmCmd, scaleCmd, restartCmd, deleteCmd, cordonCmd, uncordonCmd,
		drainCmd, triggerCmd, execCmd, debugCmd, pfCmd,
	)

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
		{"rclaim", []string{"resourceclaim", "resourceclaims"}, "List DRA ResourceClaims"},
		{"rslice", []string{"resourceslice", "resourceslices"}, "List DRA ResourceSlices"},
		{"dclass", []string{"deviceclass", "deviceclasses"}, "List DRA DeviceClasses"},
		{"cq", []string{"clusterqueue", "clusterqueues"}, "List Kueue ClusterQueues"},
		{"lq", []string{"localqueue", "localqueues"}, "List Kueue LocalQueues"},
		{"wl", []string{"workload", "workloads"}, "List Kueue Workloads"},
		{"provreq", []string{"provisioningrequest", "provisioningrequests"}, "List DWS ProvisioningRequests"},
		{"jobset", []string{"jobsets"}, "List JobSet gang training workloads"},
		{"lws", []string{"leaderworkerset", "leaderworkersets"}, "List LeaderWorkerSet multi-node inference workloads"},
		{"infpool", []string{"inferencepool", "inferencepools"}, "List Gateway API InferencePools"},
		{"infmodel", []string{"inferencemodel", "inferencemodels"}, "List Gateway API InferenceModels"},
	} {
		registerResourceCLI(spec.use, spec.aliases, spec.short)
	}

	registerAccelCLI := func(verb string, aliases []string, short string) {
		var sortFlag string
		cmd := &cobra.Command{
			Use:     verb,
			Aliases: aliases,
			Short:   short,
			Args:    cobra.NoArgs,
			RunE: func(c *cobra.Command, _ []string) error {
				normNS := effectiveCLINamespace(flags)
				var b strings.Builder
				b.WriteString(verb)
				if flags.allNamespaces || normNS == "" {
					b.WriteString(" -A")
				} else {
					b.WriteString(" -n ")
					b.WriteString(normNS)
				}
				if s := strings.TrimSpace(sortFlag); s != "" {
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
		cmd.Flags().StringVar(&sortFlag, "sort", "", "sort by column[:asc|:desc]")
		root.AddCommand(cmd)
	}
	registerAccelCLI("accel", []string{"accelerators"}, "List AI-accelerator nodes across NVIDIA GPU/MIG, AMD ROCm, and GKE TPU")
	registerAccelCLI("gpu", []string{"gpus"}, "List NVIDIA GPU/MIG and AMD ROCm nodes with utilization and hardware health")
	registerAccelCLI("tpu", []string{"tpus"}, "List GKE Cloud TPU slices, multi-host readiness, and Dynamic Slicing partitions")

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
	return config.IsTerminalReader(deps.stdin)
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

	kind := engine.NormalizeConfirmationKind(pending.Kind)
	if hf.yes {
		if startCtx != "" && pending.Context != startCtx {
			return rejectAndRender("context changed mid-turn under --yes",
				fmt.Errorf("refusing --yes: pending context %q differs from starting context %q", pending.Context, startCtx))
		}
		normNS := effectiveCLINamespace(flags)
		switch kind {
		case engine.ConfirmKindLocalCommand:
			if normNS != "" && strings.TrimSpace(pending.Target.Namespace) != normNS {
				return rejectAndRender("local command namespace outside -n scope under --yes",
					fmt.Errorf("refusing --yes: local command namespace %q does not match requested namespace %q", pending.Target.Namespace, normNS))
			}
		case engine.ConfirmKindMCPCall:
			if normNS != "" && strings.TrimSpace(pending.Target.Namespace) != normNS {
				return rejectAndRender("GCP MCP namespace outside -n scope under --yes",
					fmt.Errorf("refusing --yes: MCP call namespace %q does not match requested namespace %q", pending.Target.Namespace, normNS))
			}
		default:
			targetGVR := engine.GVR{Group: pending.Target.Group, Version: pending.Target.Version, Resource: pending.Target.Resource}
			if normNS != "" && !engine.IsClusterScopedGVR(targetGVR) && pending.Target.Namespace != normNS {
				return rejectAndRender("target namespace outside -n scope under --yes",
					fmt.Errorf("refusing --yes: target %s is outside requested namespace %q", pending.Target.FQN(), normNS))
			}
			if pending.HasPDBBlocker && !hf.force {
				return rejectAndRender("PDB blocker requires --force under --yes",
					fmt.Errorf("refusing --yes: PDB blocker active on %s (re-run with --yes --force to override)", pending.Target.FQN()))
			}
		}
		allowForce := kind == engine.ConfirmKindPatch && hf.force
		return approveAndRender(allowForce, "approved via --yes")
	}

	if isJSON || !isStdinTTY(deps) {
		return rejectAndRender("non-interactive confirmation refused",
			errors.New("refusing pending confirmation: non-interactive stdin or --format json requires --yes or --no"))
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
	if kind == engine.ConfirmKindPatch && pending.HasPDBBlocker {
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
	switch engine.NormalizeConfirmationKind(pending.Kind) {
	case engine.ConfirmKindLocalCommand:
		_, _ = fmt.Fprintf(w, "\nPending Local Command Confirmation (context=%s, timeout=%ds)\n", sanitizeCLIStatus(pending.Context), max(pending.TimeoutSeconds, 1))
		_, _ = fmt.Fprintf(w, "Command: %s\n", sanitizeCLIStatus(pending.CommandPreview))
		_, _ = fmt.Fprint(w, "Run local command? [y/N]: ")
		return
	case engine.ConfirmKindMCPCall:
		_, _ = fmt.Fprintf(w, "\nPending GCP MCP Confirmation: %s/%s (context=%s, project=%s)\n",
			sanitizeCLIStatus(pending.MCPServer), sanitizeCLIStatus(pending.MCPTool),
			sanitizeCLIStatus(pending.Context), sanitizeCLIStatus(pending.GCPProject))
		if pending.MCPEndpoint != "" {
			_, _ = fmt.Fprintf(w, "Endpoint: %s\n", sanitizeCLIStatus(pending.MCPEndpoint))
		}
		if strings.TrimSpace(pending.ArgsSummary) != "" {
			_, _ = fmt.Fprintf(w, "Arguments:\n%s\n", sanitizeCLIStatus(pending.ArgsSummary))
		}
		_, _ = fmt.Fprintf(w, "Execute GCP MCP tool %s/%s? [y/N]: ", sanitizeCLIStatus(pending.MCPServer), sanitizeCLIStatus(pending.MCPTool))
		return
	default:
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
}

func checkConfirmExitError(view *engine.ViewSpec, approved bool) error {
	if view == nil {
		return nil
	}
	switch view.ConfirmOutcome {
	case "conflict":
		return fmt.Errorf("patch not applied: resourceVersion conflict (audit=%s)", view.AuditID)
	case "denied":
		return fmt.Errorf("action denied by policy or guard (audit=%s)", view.AuditID)
	case "invalidated":
		return fmt.Errorf("pending confirmation invalidated (audit=%s)", view.AuditID)
	case "error":
		return fmt.Errorf("confirmed action execution failed (audit=%s)", view.AuditID)
	case "applied":
		if view.Rollout != nil && (view.Rollout.State == "degraded" || view.Rollout.State == "timed-out") {
			return fmt.Errorf("patch applied (audit=%s) but rollout %s: %s", view.AuditID, view.Rollout.State, view.Rollout.Message)
		}
		return nil
	case "rejected":
		if approved {
			return fmt.Errorf("action rejected (audit=%s)", view.AuditID)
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

func addHITLFlags(cmd *cobra.Command, hf *hitlFlags) {
	cmd.Flags().BoolVar(&hf.yes, "yes", false, "approve pending confirmation without interactive prompt")
	cmd.Flags().BoolVar(&hf.no, "no", false, "reject pending confirmation without applying")
	cmd.Flags().BoolVar(&hf.force, "force", false, "override PDB blockers when combined with --yes")
}

func parseCLILogTarget(raw, defaultNS string) (engine.ResourceRef, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return engine.ResourceRef{}, errors.New("logs target must not be empty")
	}
	parts := strings.Split(s, "/")
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			return engine.ResourceRef{}, fmt.Errorf("invalid logs target %q", raw)
		}
	}
	ns := strings.TrimSpace(defaultNS)
	switch len(parts) {
	case 1:
		return engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ns, Name: parts[0]}, nil
	case 2:
		gvr, ok := parseCLIKnownLogKind(parts[0])
		if ok {
			return engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: parts[1]}, nil
		}
		if ns == "" {
			ns = parts[0]
		}
		return engine.ResourceRef{Version: "v1", Resource: "pods", Namespace: ns, Name: parts[1]}, nil
	case 3:
		gvr, ok := parseCLIKnownLogKind(parts[0])
		if !ok {
			return engine.ResourceRef{}, fmt.Errorf("unsupported logs resource kind %q", parts[0])
		}
		if ns == "" {
			ns = parts[1]
		}
		return engine.ResourceRef{Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource, Namespace: ns, Name: parts[2]}, nil
	default:
		return engine.ResourceRef{}, fmt.Errorf("invalid logs target %q (expected pod, kind/name, or kind/namespace/name)", raw)
	}
}

func parseCLIKnownLogKind(kind string) (engine.GVR, bool) {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "po", "pod", "pods":
		return engine.GVRPods, true
	case "deploy", "deployment", "deployments":
		return engine.GVRDeployments, true
	case "sts", "statefulset", "statefulsets":
		return engine.GVRStatefulSets, true
	case "ds", "daemonset", "daemonsets":
		return engine.GVRDaemonSets, true
	case "rs", "replicaset", "replicasets":
		return engine.GVRReplicaSets, true
	case "job", "jobs":
		return engine.GVRJobs, true
	default:
		return engine.GVR{}, false
	}
}

func parseCLIPodTarget(raw, defaultNS string) (ns, pod string, err error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", "", errors.New("pod target must not be empty")
	}
	parts := strings.Split(s, "/")
	for _, p := range parts {
		if strings.TrimSpace(p) == "" {
			return "", "", fmt.Errorf("invalid pod target %q", raw)
		}
	}
	ns = strings.TrimSpace(defaultNS)
	switch len(parts) {
	case 1:
		pod = parts[0]
	case 2:
		switch strings.ToLower(parts[0]) {
		case "po", "pod", "pods":
			pod = parts[1]
		default:
			if ns == "" {
				ns = parts[0]
			}
			pod = parts[1]
		}
	case 3:
		switch strings.ToLower(parts[0]) {
		case "po", "pod", "pods":
			if ns == "" {
				ns = parts[1]
			}
			pod = parts[2]
		default:
			return "", "", fmt.Errorf("target %q must reference a Pod", raw)
		}
	default:
		return "", "", fmt.Errorf("invalid pod target %q (expected pod, pod/name, ns/pod, or pod/ns/name)", raw)
	}
	if ns == "" {
		ns = "default"
	}
	return ns, pod, nil
}
