package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/doctor"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/pkg/remote"
)

var version = tui.DefaultVersion

type readerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ClusterReader, string, error)

type contextManagerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ContextManager, error)

type contextManagerWithOptionsFactoryFunc func(kubeconfigPath, contextOverride string, opts k8s.KubeContextOptions) (engine.ContextManager, error)

type remoteLifecycle interface {
	DialHook() func(ctxName string) (func(context.Context, string, string) (net.Conn, error), io.Closer, error)
	RemoteExecutor() engine.RemoteExecutor
	PortForwardManager() engine.PortForwardManager
	CloseAll()
}

type remoteManagerFactoryFunc func(kubeconfigPath string, cfg config.RemoteConfig, airgapped bool, gate *policy.Gate, scrubber *redact.Scrubber) remoteLifecycle

type tuiDeps struct {
	stdin                            io.Reader
	stdout                           io.Writer
	stderr                           io.Writer
	auditPath                        string
	sessionDir                       string
	isTTY                            func() bool
	readPassword                     func() ([]byte, error)
	readerFactory                    readerFactoryFunc
	contextManagerFactory            contextManagerFactoryFunc
	contextManagerWithOptionsFactory contextManagerWithOptionsFactoryFunc
	remoteManagerFactory             remoteManagerFactoryFunc
	ollamaProbe                      func(context.Context) (string, bool)
	vertexProbe                      func(ctx context.Context, kubeContext string, airgapped bool, scrubber *redact.Scrubber) (string, bool)
	httpClient                       *http.Client
	runProgram                       func(model tea.Model) error
}

type tuiFlags struct {
	namespace  string
	context    string
	kubeconfig string
	configDir  string
	readOnly   bool
	airgapped  bool
	mouse      bool
	view       string
	session    string
	noRestore  bool
}

func newRootCmd(deps tuiDeps) *cobra.Command {
	var flags tuiFlags

	root := &cobra.Command{
		Use:           "kais",
		Version:       version,
		Short:         "kais — AI-powered, model-agnostic Kubernetes SRE terminal (Bubble Tea v2)",
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runTUI(cmd, deps, flags)
		},
	}
	if deps.stdout != nil {
		root.SetOut(deps.stdout)
	}
	if deps.stderr != nil {
		root.SetErr(deps.stderr)
	}

	root.PersistentFlags().StringVarP(&flags.namespace, "namespace", "n", "", "Kubernetes namespace scope (empty, \"all\", or \"-\" for all namespaces)")
	root.PersistentFlags().StringVar(&flags.context, "context", "", "kubeconfig context to start in (must exist in local kubeconfig)")
	root.PersistentFlags().StringVar(&flags.kubeconfig, "kubeconfig", "", "explicit kubeconfig file path")
	root.PersistentFlags().StringVar(&flags.configDir, "config", "", "kais config directory containing kais.yaml")
	root.PersistentFlags().BoolVar(&flags.readOnly, "readonly", false, "enforce read-only observe policy mode")
	root.PersistentFlags().BoolVar(&flags.airgapped, "airgapped", false, "block non-local AI endpoints (local Ollama remains allowed)")

	root.Flags().BoolVar(&flags.mouse, "mouse", true, "enable terminal mouse mode (overrides ui.mouse)")
	root.Flags().StringVar(&flags.view, "view", ":po", "initial Tier-0 view command (overridden to :ctx if current-context is unset)")
	root.Flags().StringVarP(&flags.session, "session", "s", "", "Kopilot JSONL session ID to resume (or \"last\" for most recent)")
	root.Flags().BoolVar(&flags.noRestore, "no-restore", false, "ignore saved session state (context, namespace, view, policy, models) for this run")
	root.Flags().SetNormalizeFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		switch name {
		case "session-id", "session_id":
			return pflag.NormalizedName("session")
		default:
			return pflag.NormalizedName(name)
		}
	})

	var initForce bool
	var initNonInteractive bool
	initCmd := &cobra.Command{
		Use:   "init",
		Short: "Interactive Kopilot setup on a TTY, or write a starter kais.yaml under --non-interactive",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if isTUIInitTTY(deps) && !initNonInteractive {
				in := deps.stdin
				if in == nil {
					in = os.Stdin
				}
				_, err := config.RunInteractiveInit(cmd.Context(), config.InitOptions{
					ConfigDir:    flags.configDir,
					Airgapped:    flags.airgapped,
					Force:        initForce,
					Stdin:        in,
					Stdout:       cmd.OutOrStdout(),
					Stderr:       cmd.ErrOrStderr(),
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
						return falseProject()
					},
				})
				return err
			}
			path, err := config.WriteStarterConfig(flags.configDir, initForce)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "Wrote %s (0600). Export GEMINI_API_KEY or ANTHROPIC_API_KEY and run 'kais doctor'.\n", path)
			return err
		},
	}
	initCmd.Flags().BoolVar(&initForce, "force", false, "atomically overwrite an existing regular kais.yaml")
	initCmd.Flags().BoolVar(&initNonInteractive, "non-interactive", false, "write starter kais.yaml without interactive TTY prompts")

	var doctorFormat string
	doctorCmd := &cobra.Command{
		Use:   "doctor",
		Short: "Run bounded, read-only pre-flight diagnostics for cluster access, RBAC, AI profiles, MCP, and skills",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := validateDoctorFormat(doctorFormat); err != nil {
				return err
			}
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
			if err := doctor.FormatReport(cmd.OutOrStdout(), rep, doctorFormat); err != nil {
				return err
			}
			if rep.HasFailures() {
				return errors.New("doctor found one or more failing checks")
			}
			return nil
		},
	}
	doctorCmd.Flags().StringVar(&doctorFormat, "format", "table", "output format: table | json | md")

	root.AddCommand(initCmd, doctorCmd)

	return root
}

func validateDoctorFormat(format string) error {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "table", "json", "md", "markdown":
		return nil
	default:
		return fmt.Errorf("unsupported output format %q (expected table, json, or md)", format)
	}
}

var stdLogSilenceMu sync.Mutex

func silenceStdLog() func() {
	stdLogSilenceMu.Lock()
	prev := log.Writer()
	log.SetOutput(io.Discard)
	stdLogSilenceMu.Unlock()

	var once sync.Once
	return func() {
		once.Do(func() {
			stdLogSilenceMu.Lock()
			log.SetOutput(prev)
			stdLogSilenceMu.Unlock()
		})
	}
}

func runTUI(cmd *cobra.Command, deps tuiDeps, flags tuiFlags) error {
	restoreK8sLogs := k8s.SilenceClientGoLogs()
	defer restoreK8sLogs()
	restoreStdLog := silenceStdLog()
	defer restoreStdLog()

	reqSession := strings.TrimSpace(flags.session)
	wantLast := strings.EqualFold(reqSession, "last") || strings.EqualFold(reqSession, "latest")
	if reqSession != "" && !wantLast {
		if err := engine.ValidateSessionID(reqSession); err != nil {
			return fmt.Errorf("invalid --session %q: %w", reqSession, err)
		}
	}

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
		return err
	}

	// Session state (state.yaml) is always recorded; --no-restore only skips applying it.
	stateStore, stateWarns := config.LoadStateStore(cfg.ConfigDir)
	var savedState config.SessionState
	if !flags.noRestore {
		savedState = stateStore.Snapshot()
	}
	restoredNotices := config.ApplyPersistedConfig(cfg, savedState, flags.readOnly)

	scrubber, err := redact.NewScrubber(redact.Options{
		Mode:             cfg.Redaction.Mode,
		AllowDeepContext: cfg.Redaction.AllowDeepContext,
		CustomPatterns:   cfg.Redaction.CustomPatterns,
	})
	if err != nil {
		return err
	}
	scrubber.RegisterStaticSecrets(fallbackSecrets)

	auditPath := deps.auditPath
	if auditPath == "" {
		auditPath = policy.DefaultAuditPath()
	}
	gate := policy.NewGate(cfg.Policy, flags.readOnly, policy.NewAuditStore(auditPath)).WithScrubber(scrubber)

	var remoteMgr remoteLifecycle
	if deps.remoteManagerFactory != nil {
		remoteMgr = deps.remoteManagerFactory(flags.kubeconfig, cfg.Remote, cfg.Airgapped, gate, scrubber)
	} else {
		remoteMgr = remote.NewManager(flags.kubeconfig, cfg.Remote, cfg.Airgapped, gate, scrubber)
	}
	if remoteMgr != nil {
		defer remoteMgr.CloseAll()
	}

	var (
		remoteExec engine.RemoteExecutor
		pfMgr      engine.PortForwardManager
	)
	ctxOpts := k8s.KubeContextOptions{
		UseInformers: true,
		HubbleConfig: &cfg.Remote.Hubble,
	}
	if remoteMgr != nil {
		remoteExec = remoteMgr.RemoteExecutor()
		pfMgr = remoteMgr.PortForwardManager()
		ctxOpts.DialHook = remoteMgr.DialHook()
		ctxOpts.PortForwardManager = pfMgr
	}

	explicitContext := cmd.Flags().Changed("context")
	var savedCtxNotice string
	mgr, reader, ctxName, cleanup, err := resolveRestoredTUICluster(deps, flags, ctxOpts, savedState.LastContext, explicitContext, &savedCtxNotice)
	if err != nil {
		return err
	}
	defer func() { cleanup() }()
	if ac, ok := mgr.(engine.AirgapConfigurable); ok {
		ac.SetAirgapped(cfg.Airgapped)
	}
	if ac, ok := reader.(engine.AirgapConfigurable); ok {
		ac.SetAirgapped(cfg.Airgapped)
	}

	if len(cfg.AI.Profiles) == 0 {
		var vertexProbe func() (string, bool)
		if deps.vertexProbe != nil {
			vertexProbe = func() (string, bool) {
				return deps.vertexProbe(cmd.Context(), ctxName, cfg.Airgapped, scrubber)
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
			return bootErr
		}
		cfg.AI = bootCfg.AI
		restoredNotices = config.ApplyPersistedConfig(cfg, savedState, flags.readOnly)
	}

	sessDir := deps.sessionDir
	if sessDir == "" {
		sessDir = agent.DefaultSessionDir()
	}
	var userSkills string
	if cfg.ConfigDir != "" {
		userSkills = filepath.Join(cfg.ConfigDir, "skills")
	}

	s2Profile := cfg.AI.System2Profile
	if s2Profile == "" {
		s2Profile = cfg.AI.DefaultProfile
	}

	modelMgr, mgrErr := agent.NewModelManager(cmd.Context(), agent.ModelManagerConfig{
		AIConfig:        cfg.AI,
		MCPConfig:       cfg.MCP,
		LocalExecConfig: cfg.LocalExec,
		Airgapped:       cfg.Airgapped,
		FallbackSecrets: fallbackSecrets,
		ContextManager:  mgr,
		Reader:          reader,
		PolicyGate:      gate,
		Scrubber:        scrubber,
		ClusterContext:  ctxName,
		KubeconfigPath:  flags.kubeconfig,
		SessionDir:      sessDir,
		UserSkillsDir:   userSkills,
		HTTPClient:      deps.httpClient,
	})
	if modelMgr != nil {
		prevCleanup := cleanup
		cleanup = func() {
			_ = modelMgr.Close()
			prevCleanup()
		}
	}

	var startupNotice string
	appendNotice := func(parts ...string) {
		for _, p := range parts {
			p = strings.TrimSpace(p)
			if p == "" {
				continue
			}
			if startupNotice == "" {
				startupNotice = p
			} else {
				startupNotice += "; " + p
			}
		}
	}

	kaisViews, k9sViews, viewWarns := config.LoadEffectiveViews(cfg)
	appendNotice(viewWarns...)
	appendNotice(stateWarns...)
	appendNotice(savedCtxNotice)
	if credErr != nil {
		appendNotice("credentials.yaml warning: " + scrubber.ScrubText(redact.SanitizeURLsInText(credErr.Error())))
	}

	restoredWS := config.RestoreWorkspace(savedState, ctxName, config.RestoreOptions{
		ReadOnly:     flags.readOnly,
		ExplicitNS:   cmd.Flags().Changed("namespace"),
		ExplicitView: cmd.Flags().Changed("view"),
	})
	startNS := flags.namespace
	if restoredWS.HasNS {
		startNS = restoredWS.Namespace
	}
	var restoredParts []string
	if !explicitContext && savedState.LastContext != "" && savedState.LastContext == ctxName {
		restoredParts = append(restoredParts, "ctx "+ctxName)
	}
	restoredParts = append(restoredParts, restoredWS.Notices...)
	restoredParts = append(restoredParts, restoredNotices...)
	if len(restoredParts) > 0 {
		appendNotice("Restored: " + strings.Join(restoredParts, ", ") + " (state.yaml; --no-restore to skip)")
	}

	switch {
	case mgrErr == nil:
		appendNotice(modelMgr.StartupWarnings()...)
	case errors.Is(mgrErr, agent.ErrMissingAPIKey):
		envName := missingAPIKeyEnv(cfg.AI.Profiles[s2Profile])
		appendNotice(fmt.Sprintf("Tier-0 mode: S2 profile %q disabled (set %s)", s2Profile, envName))
		if modelMgr != nil {
			appendNotice(modelMgr.StartupWarnings()...)
		}
	default:
		return fmt.Errorf("initialize System 2 model profile %q: %w", s2Profile, mgrErr)
	}

	_, s1Label, _ := modelMgr.ActiveRouter()
	_, s2Label, _ := modelMgr.ActiveKopilot()
	if strings.TrimSpace(s1Label) == "" {
		s1Label = "off"
	}
	if strings.TrimSpace(s2Label) == "" {
		s2Label = "unconfigured"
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
		ModelManager:       modelMgr,
		PolicyGate:         gate,
		Scrubber:           scrubber,
		ClusterContext:     ctxName,
		Namespace:          startNS,
		ViewsConfig:        kaisViews,
		K9sViews:           k9sViews,
		ViewsDir:           cfg.ConfigDir,
		RemoteExecutor:     remoteExec,
		PortForwardManager: pfMgr,
		DefaultDebugImage:  cfg.Remote.DefaultDebugImage,
		StateStore:         stateStore,
		ConfigDir:          cfg.ConfigDir,
		Airgapped:          cfg.Airgapped,
		FallbackSecrets:    fallbackSecrets,
		OllamaProbe:        orchOllamaProbe,
	})

	initialView := strings.TrimSpace(flags.view)
	if restoredWS.View != "" {
		initialView = restoredWS.View
	}
	if initialView == "" {
		initialView = ":po"
	}
	if mgr != nil && mgr.CurrentContext() == "" && strings.TrimSpace(flags.context) == "" {
		initialView = ":ctx"
	}

	mouseEnabled := cfg.UI.Mouse
	if cmd.Flags().Changed("mouse") {
		mouseEnabled = flags.mouse
	}

	var (
		initSessionID      string
		initSessionHistory []engine.SessionMessage
		initSessionResumed bool
	)
	if reqSession != "" && modelMgr != nil {
		if wantLast {
			sessions, lErr := modelMgr.ListSessions(cmd.Context(), "")
			switch {
			case lErr != nil:
				appendNotice("Unable to list prior sessions: " + lErr.Error())
			case len(sessions) == 0:
				appendNotice("No previous Kopilot sessions found; starting a new session")
			default:
				initSessionID = sessions[0].ID
				initSessionResumed = true
			}
		} else {
			initSessionID = reqSession
			if sessions, lErr := modelMgr.ListSessions(cmd.Context(), reqSession); lErr == nil {
				for _, s := range sessions {
					if s.ID == reqSession {
						initSessionResumed = true
						break
					}
				}
			}
		}
		if initSessionID != "" {
			hist, hErr := modelMgr.LoadSessionHistory(cmd.Context(), initSessionID, 50)
			if hErr != nil {
				appendNotice(fmt.Sprintf("Unable to load session %q history: %v", initSessionID, hErr))
			} else {
				initSessionHistory = hist
				if len(hist) > 0 {
					initSessionResumed = true
				}
			}
		}
	}

	model := tui.NewModel(tui.Options{
		Dispatcher:            orch,
		InitialView:           initialView,
		RedactionMode:         cfg.Redaction.Mode,
		S1Label:               s1Label,
		S2Label:               s2Label,
		Version:               version,
		K9sSkinsDir:           cfg.Fallback.SkinsDir,
		ViewsDir:              cfg.ConfigDir,
		StartupNotice:         startupNotice,
		AsyncEnrichment:       cfg.AI.AsyncEnrichment,
		AutoRefreshInterval:   tui.DefaultLiveRefreshInterval,
		ConfirmReturnDelay:    tui.DefaultConfirmReturnDelay,
		BaseCtx:               cmd.Context(),
		MouseEnabled:          mouseEnabled,
		InitialSessionID:      initSessionID,
		InitialSessionHistory: initSessionHistory,
		InitialSessionResumed: initSessionResumed,
		RemoteExecutor:        remoteExec,
		PortForwardManager:    pfMgr,
		ContextManager:        mgr,
		DefaultDebugImage:     cfg.Remote.DefaultDebugImage,
		Airgapped:             cfg.Airgapped,
	})

	runFn := deps.runProgram
	if runFn == nil {
		runFn = func(m tea.Model) error {
			_, err := tea.NewProgram(m).Run()
			return err
		}
	}
	if err := runFn(model); err != nil {
		return err
	}
	if sid := model.ResumableSessionID(); sid != "" {
		activeCtx := strings.TrimSpace(orch.Workspace().ClusterContext)
		ctxArg := strings.TrimSpace(flags.context)
		switch {
		case ctxArg != "" && activeCtx != "":
			ctxArg = activeCtx
		case ctxArg == "" && activeCtx != "" && activeCtx != strings.TrimSpace(ctxName):
			ctxArg = activeCtx
		}
		resumeCmd := engine.FormatSessionResumeCommand(engine.ResumeCommandOptions{
			Binary:     "kais",
			SessionID:  sid,
			Context:    ctxArg,
			Namespace:  strings.TrimSpace(flags.namespace),
			Kubeconfig: strings.TrimSpace(flags.kubeconfig),
			ConfigDir:  strings.TrimSpace(flags.configDir),
			ReadOnly:   flags.readOnly,
			Airgapped:  flags.airgapped,
		})
		if resumeCmd != "" {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "Resume Kopilot session: %s\n", resumeCmd)
		}
	}
	return nil
}

// resolveRestoredTUICluster starts in the saved lastContext when --context was not given, falling
// back to kubeconfig current-context (with a notice) when the saved context no longer loads.
func resolveRestoredTUICluster(deps tuiDeps, flags tuiFlags, ctxOpts k8s.KubeContextOptions, savedCtx string, explicit bool, notice *string) (engine.ContextManager, engine.ClusterReader, string, func(), error) {
	savedCtx = strings.TrimSpace(savedCtx)
	if explicit || savedCtx == "" {
		return resolveTUICluster(deps, flags, ctxOpts)
	}
	restored := flags
	restored.context = savedCtx
	if mgr, reader, name, cleanup, err := resolveTUICluster(deps, restored, ctxOpts); err == nil {
		return mgr, reader, name, cleanup, nil
	}
	*notice = fmt.Sprintf("Saved context %q unavailable; using kubeconfig current-context", savedCtx)
	return resolveTUICluster(deps, flags, ctxOpts)
}

func resolveTUICluster(deps tuiDeps, flags tuiFlags, ctxOpts k8s.KubeContextOptions) (engine.ContextManager, engine.ClusterReader, string, func(), error) {
	if deps.contextManagerWithOptionsFactory != nil {
		mgr, err := deps.contextManagerWithOptionsFactory(flags.kubeconfig, flags.context, ctxOpts)
		if err == nil {
			return mgr, nil, mgr.CurrentContext(), mgr.Close, nil
		}
		fallback := deps.readerFactory != nil &&
			errors.Is(err, k8s.ErrNoLocalContexts) &&
			flags.kubeconfig == "" &&
			flags.context == ""
		if !fallback {
			return nil, nil, "", nil, err
		}
	} else if deps.contextManagerFactory != nil {
		mgr, err := deps.contextManagerFactory(flags.kubeconfig, flags.context)
		if err == nil {
			return mgr, nil, mgr.CurrentContext(), mgr.Close, nil
		}
		fallback := deps.readerFactory != nil &&
			errors.Is(err, k8s.ErrNoLocalContexts) &&
			flags.kubeconfig == "" &&
			flags.context == ""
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

func missingAPIKeyEnv(p engine.ModelProfile) string {
	if env := strings.TrimSpace(p.APIKeyEnv); env != "" {
		return env
	}
	switch p.Provider {
	case engine.ProviderGemini, engine.ProviderGeminiDecision:
		return "GEMINI_API_KEY"
	case engine.ProviderAnthropic:
		return "ANTHROPIC_API_KEY"
	case engine.ProviderOpenAICompat:
		return "OPENAI_API_KEY"
	default:
		return "API_KEY"
	}
}

func isTUIInitTTY(deps tuiDeps) bool {
	if deps.isTTY != nil {
		return deps.isTTY()
	}
	in := deps.stdin
	if in == nil {
		in = os.Stdin
	}
	return config.IsTerminalReader(in)
}

func falseProject() (string, bool) { return "", false }
