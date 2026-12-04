package main

import (
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/spf13/cobra"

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
	view       string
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
	root.Flags().StringVar(&flags.view, "view", ":po", "initial Tier-0 view command (overridden to :ctx if current-context is unset)")

	return root
}

func runTUI(cmd *cobra.Command, deps tuiDeps, flags tuiFlags) error {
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

	auditPath := deps.auditPath
	if auditPath == "" {
		auditPath = policy.DefaultAuditPath()
	}
	gate := policy.NewGate(cfg.Policy, flags.readOnly, policy.NewAuditStore(auditPath)).WithScrubber(scrubber)

	var s1 engine.DecisionRouter
	s1Label := "off"
	if p, ok := cfg.AI.Profiles[cfg.AI.System1Profile]; ok && p.Provider == engine.ProviderGeminiDecision {
		s1 = agent.NewDecisionRouter(agent.DecisionConfig{
			Profile:   p,
			Airgapped: cfg.Airgapped,
			Scrubber:  scrubber,
		})
		if label := strings.TrimSpace(p.Model); label != "" {
			s1Label = label
		} else {
			s1Label = cfg.AI.System1Profile
		}
	}

	var s2 engine.DeepAgent
	s2Label := "unconfigured"
	var startupNotice string

	s2Profile := cfg.AI.System2Profile
	if s2Profile == "" {
		s2Profile = cfg.AI.DefaultProfile
	}
	if s2Profile != "" {
		sessDir := deps.sessionDir
		if sessDir == "" {
			sessDir = agent.DefaultSessionDir()
		}
		var userSkills string
		if cfg.SourceFile != "" {
			userSkills = filepath.Join(filepath.Dir(cfg.SourceFile), "skills")
		}
		rt, rErr := agent.NewRuntime(cmd.Context(), agent.RuntimeConfig{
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
		switch {
		case rErr == nil:
			prevCleanup := cleanup
			cleanup = func() {
				_ = rt.Close()
				prevCleanup()
			}
			if ws := rt.StartupWarnings(); len(ws) > 0 {
				joined := strings.Join(ws, "; ")
				if startupNotice == "" {
					startupNotice = joined
				} else {
					startupNotice += "; " + joined
				}
			}
			s2 = rt
			if label := strings.TrimSpace(cfg.AI.Profiles[s2Profile].Model); label != "" {
				s2Label = label
			} else {
				s2Label = s2Profile
			}
		case errors.Is(rErr, agent.ErrMissingAPIKey):
			s2 = nil
			s2Label = "key missing"
			envName := missingAPIKeyEnv(cfg.AI.Profiles[s2Profile])
			startupNotice = fmt.Sprintf("Tier-0 mode: S2 profile %q disabled (set %s)", s2Profile, envName)
		default:
			return fmt.Errorf("initialize System 2 model profile %q: %w", s2Profile, rErr)
		}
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

	initialView := strings.TrimSpace(flags.view)
	if initialView == "" {
		initialView = ":po"
	}
	if mgr != nil && mgr.CurrentContext() == "" && strings.TrimSpace(flags.context) == "" {
		initialView = ":ctx"
	}

	model := tui.NewModel(tui.Options{
		Dispatcher:          orch,
		InitialView:         initialView,
		RedactionMode:       cfg.Redaction.Mode,
		S1Label:             s1Label,
		S2Label:             s2Label,
		Version:             version,
		K9sSkinsDir:         cfg.Fallback.SkinsDir,
		StartupNotice:       startupNotice,
		AsyncEnrichment:     cfg.AI.AsyncEnrichment,
		AutoRefreshInterval: tui.DefaultLiveRefreshInterval,
		BaseCtx:             cmd.Context(),
	})

	runFn := deps.runProgram
	if runFn == nil {
		runFn = func(m tea.Model) error {
			_, err := tea.NewProgram(m).Run()
			return err
		}
	}
	return runFn(model)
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
