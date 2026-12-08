package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
	"github.com/cc4i/kais/kaiscore/pkg/policy"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

var version = tui.DefaultVersion

type readerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ClusterReader, string, error)

type contextManagerFactoryFunc func(kubeconfigPath, contextOverride string) (engine.ContextManager, error)

type tuiDeps struct {
	stdout                io.Writer
	stderr                io.Writer
	auditPath             string
	sessionDir            string
	readerFactory         readerFactoryFunc
	contextManagerFactory contextManagerFactoryFunc
	runProgram            func(model tea.Model) error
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

	root.Flags().StringVarP(&flags.namespace, "namespace", "n", "", "Kubernetes namespace scope (empty, \"all\", or \"-\" for all namespaces)")
	root.Flags().StringVar(&flags.context, "context", "", "kubeconfig context to start in (must exist in local kubeconfig)")
	root.Flags().StringVar(&flags.kubeconfig, "kubeconfig", "", "explicit kubeconfig file path")
	root.Flags().StringVar(&flags.configDir, "config", "", "kais config directory containing kais.yaml")
	root.Flags().BoolVar(&flags.readOnly, "readonly", false, "enforce read-only observe policy mode")
	root.Flags().BoolVar(&flags.airgapped, "airgapped", false, "block non-local AI endpoints (local Ollama remains allowed)")
	root.Flags().BoolVar(&flags.mouse, "mouse", true, "enable terminal mouse mode (overrides ui.mouse)")
	root.Flags().StringVar(&flags.view, "view", ":po", "initial Tier-0 view command (overridden to :ctx if current-context is unset)")
	root.Flags().StringVarP(&flags.session, "session", "s", "", "Kopilot JSONL session ID to resume (or \"last\" for most recent)")
	root.Flags().SetNormalizeFunc(func(_ *pflag.FlagSet, name string) pflag.NormalizedName {
		switch name {
		case "session-id", "session_id":
			return pflag.NormalizedName("session")
		default:
			return pflag.NormalizedName(name)
		}
	})

	return root
}

func runTUI(cmd *cobra.Command, deps tuiDeps, flags tuiFlags) error {
	reqSession := strings.TrimSpace(flags.session)
	wantLast := strings.EqualFold(reqSession, "last") || strings.EqualFold(reqSession, "latest")
	if reqSession != "" && !wantLast {
		if err := engine.ValidateSessionID(reqSession); err != nil {
			return fmt.Errorf("invalid --session %q: %w", reqSession, err)
		}
	}

	cfg, err := config.Load(config.LoadOptions{
		ConfigDir: flags.configDir,
		Airgapped: flags.airgapped,
		ReadOnly:  flags.readOnly,
	})
	if err != nil {
		return err
	}

	scrubber, err := redact.NewScrubber(redact.Options{
		Mode:             cfg.Redaction.Mode,
		AllowDeepContext: cfg.Redaction.AllowDeepContext,
		CustomPatterns:   cfg.Redaction.CustomPatterns,
	})
	if err != nil {
		return err
	}

	mgr, reader, ctxName, cleanup, err := resolveTUICluster(deps, flags)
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

	auditPath := deps.auditPath
	if auditPath == "" {
		auditPath = policy.DefaultAuditPath()
	}
	gate := policy.NewGate(cfg.Policy, flags.readOnly, policy.NewAuditStore(auditPath)).WithScrubber(scrubber)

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

	orch := orchestrator.New(orchestrator.Dependencies{
		ContextManager: mgr,
		Reader:         reader,
		ModelManager:   modelMgr,
		PolicyGate:     gate,
		Scrubber:       scrubber,
		ClusterContext: ctxName,
		Namespace:      flags.namespace,
		ViewsConfig:    kaisViews,
		K9sViews:       k9sViews,
		ViewsDir:       cfg.ConfigDir,
	})

	initialView := strings.TrimSpace(flags.view)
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
		BaseCtx:               cmd.Context(),
		MouseEnabled:          mouseEnabled,
		InitialSessionID:      initSessionID,
		InitialSessionHistory: initSessionHistory,
		InitialSessionResumed: initSessionResumed,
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

func resolveTUICluster(deps tuiDeps, flags tuiFlags) (engine.ContextManager, engine.ClusterReader, string, func(), error) {
	if deps.contextManagerFactory != nil {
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
