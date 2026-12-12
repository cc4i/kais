// Package doctor implements bounded, read-only pre-flight diagnostics shared by kais and kais-cli.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/cc4i/kais/kaiscore/pkg/agent"
	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/k8s"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	maxDoctorTimeout    = 10 * time.Second
	minExactSecretLen   = 4
	doctorRedactedToken = "<REDACTED>"
)

// Options configures a bounded, read-only kais doctor diagnostic run.
type Options struct {
	ConfigDir             string
	Kubeconfig            string
	Context               string
	Airgapped             bool
	ReadOnly              bool
	Config                *config.Config
	ContextManagerFactory func(kubeconfig, kubeContext string) (engine.ContextManager, error)
	ReaderFactory         func(kubeconfig, kubeContext string) (engine.ClusterReader, error)
	OllamaProbe           func(context.Context) (string, bool)
	HTTPClient            *http.Client
	APIKeys               map[string]string
	FallbackSecrets       map[string]string
	CredentialsErr        error
	Timeout               time.Duration
}

// Run executes the 10 canonical bounded read-only pre-flight checks in order
// (config, kubeconfig, cluster-access, metrics-server, kubelet-proxy, ai-profiles,
// mcp-servers, skills, accelerators, local-cli) and scrubs every summary and hint against secrets and URL credentials.
func Run(ctx context.Context, opts Options) *engine.DoctorReport {
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := opts.Timeout
	if timeout <= 0 || timeout > maxDoctorTimeout {
		timeout = maxDoctorTimeout
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	rep := &engine.DoctorReport{
		GeneratedAt: time.Now().UTC(),
		Checks:      make([]engine.DoctorCheck, 0, 10),
	}

	// 1. config
	cfg, cfgCheck := checkConfig(opts)
	rep.Checks = append(rep.Checks, cfgCheck)

	effectiveAirgapped := opts.Airgapped
	if cfg != nil && cfg.Airgapped {
		effectiveAirgapped = true
	}

	scrubber := buildDoctorScrubber(cfg, opts.FallbackSecrets)
	exactSecrets := collectDoctorSecrets(cfg, opts.APIKeys, opts.FallbackSecrets)

	// 2. kubeconfig
	reader, activeCtx, cleanup, kubeCheck := checkKubeconfig(opts, effectiveAirgapped)
	defer cleanup()
	rep.Checks = append(rep.Checks, kubeCheck)

	// 3. cluster-access
	caps, accessCheck := checkClusterAccess(runCtx, reader)
	rep.Checks = append(rep.Checks, accessCheck)

	// 4. metrics-server
	rep.Checks = append(rep.Checks, checkMetricsServer(reader, caps))

	// 5. kubelet-proxy
	rep.Checks = append(rep.Checks, checkKubeletProxy(runCtx, reader, caps))

	// 6. ai-profiles
	rep.Checks = append(rep.Checks, checkAIProfiles(runCtx, cfg, effectiveAirgapped, opts))

	// 7. mcp-servers
	rep.Checks = append(rep.Checks, checkMCPServers(runCtx, cfg, activeCtx, effectiveAirgapped, opts, scrubber))

	// 8. skills
	rep.Checks = append(rep.Checks, checkSkills(cfg, opts.ConfigDir))

	// 9. accelerators
	rep.Checks = append(rep.Checks, checkAccelerators(runCtx, reader, caps, cfg))

	// 10. local-cli
	rep.Checks = append(rep.Checks, checkLocalCLI(cfg, effectiveAirgapped))

	// Final scrubbing pass across every check summary and hint.
	for i := range rep.Checks {
		rep.Checks[i].Summary = scrubDoctorText(rep.Checks[i].Summary, scrubber, exactSecrets)
		rep.Checks[i].Hint = scrubDoctorText(rep.Checks[i].Hint, scrubber, exactSecrets)
	}
	return rep
}

func checkConfig(opts Options) (*config.Config, engine.DoctorCheck) {
	if opts.Config != nil {
		cp := *opts.Config
		if opts.Airgapped {
			cp.Airgapped = true
		}
		if opts.ReadOnly {
			cp.Policy.DefaultMode = engine.PolicyObserve
		}
		summary := fmt.Sprintf("using in-memory config (policy=%s, airgapped=%v)", cp.Policy.DefaultMode, cp.Airgapped)
		if cp.SourceFile != "" {
			summary = fmt.Sprintf("loaded %s (policy=%s, airgapped=%v)", cp.SourceFile, cp.Policy.DefaultMode, cp.Airgapped)
		} else if cp.AI.AutoBootstrapped {
			summary = fmt.Sprintf("defaults with auto-bootstrapped AI profile (policy=%s, airgapped=%v)", cp.Policy.DefaultMode, cp.Airgapped)
		}
		return &cp, engine.DoctorCheck{
			Name:    "config",
			Status:  engine.DoctorStatusPass,
			Summary: summary,
		}
	}

	cfg, err := config.Load(config.LoadOptions{
		ConfigDir:       opts.ConfigDir,
		Airgapped:       opts.Airgapped,
		ReadOnly:        opts.ReadOnly,
		AutoBootstrap:   true,
		FallbackSecrets: opts.FallbackSecrets,
		OllamaProbe:     opts.OllamaProbe,
	})
	if err != nil {
		return nil, engine.DoctorCheck{
			Name:    "config",
			Status:  engine.DoctorStatusFail,
			Summary: err.Error(),
			Hint:    "fix kais.yaml or run 'kais init --force'",
		}
	}
	if cfg.SourceFile != "" {
		return cfg, engine.DoctorCheck{
			Name:    "config",
			Status:  engine.DoctorStatusPass,
			Summary: fmt.Sprintf("loaded %s (policy=%s, airgapped=%v)", cfg.SourceFile, cfg.Policy.DefaultMode, cfg.Airgapped),
		}
	}
	if cfg.AI.AutoBootstrapped {
		return cfg, engine.DoctorCheck{
			Name:    "config",
			Status:  engine.DoctorStatusPass,
			Summary: fmt.Sprintf("no kais.yaml; auto-bootstrapped %q (policy=%s, airgapped=%v)", cfg.AI.DefaultProfile, cfg.Policy.DefaultMode, cfg.Airgapped),
			Hint:    "run 'kais init' to persist a starter kais.yaml",
		}
	}
	return cfg, engine.DoctorCheck{
		Name:    "config",
		Status:  engine.DoctorStatusWarn,
		Summary: fmt.Sprintf("no kais.yaml found (using safe defaults; policy=%s, airgapped=%v)", cfg.Policy.DefaultMode, cfg.Airgapped),
		Hint:    "run 'kais init' to create a starter kais.yaml",
	}
}

func checkKubeconfig(opts Options, airgapped bool) (engine.ClusterReader, string, func(), engine.DoctorCheck) {
	noop := func() {}

	// Helper to inspect an initialized ContextManager safely without exposing server URLs/tokens/certs.
	inspectManager := func(mgr engine.ContextManager) (engine.ClusterReader, string, func(), engine.DoctorCheck) {
		if ac, ok := mgr.(engine.AirgapConfigurable); ok {
			ac.SetAirgapped(airgapped)
		}
		contexts, _ := mgr.ListContexts()
		activeCtx, reader, err := mgr.Current()
		if err != nil {
			mgr.Close()
			return nil, "", noop, engine.DoctorCheck{
				Name:    "kubeconfig",
				Status:  engine.DoctorStatusFail,
				Summary: err.Error(),
				Hint:    "pass --context <name> or set current-context in kubeconfig",
			}
		}
		return reader, activeCtx, mgr.Close, engine.DoctorCheck{
			Name:    "kubeconfig",
			Status:  engine.DoctorStatusPass,
			Summary: fmt.Sprintf("active context %q (%d local context(s))", activeCtx, len(contexts)),
		}
	}

	if opts.ContextManagerFactory != nil {
		mgr, err := opts.ContextManagerFactory(opts.Kubeconfig, opts.Context)
		if err == nil && mgr != nil {
			return inspectManager(mgr)
		}
		if errors.Is(err, k8s.ErrNoLocalContexts) && opts.Kubeconfig == "" && opts.Context == "" && opts.ReaderFactory != nil {
			r, rErr := opts.ReaderFactory(opts.Kubeconfig, opts.Context)
			if rErr == nil && r != nil {
				if ac, ok := r.(engine.AirgapConfigurable); ok {
					ac.SetAirgapped(airgapped)
				}
				return r, strings.TrimSpace(opts.Context), r.Close, engine.DoctorCheck{
					Name:    "kubeconfig",
					Status:  engine.DoctorStatusPass,
					Summary: "cluster reader initialized (in-cluster fallback)",
				}
			}
			if rErr != nil {
				err = rErr
			}
		}
		errMsg := "failed to initialize kubeconfig context manager"
		if err != nil {
			errMsg = err.Error()
		}
		return nil, "", noop, engine.DoctorCheck{
			Name:    "kubeconfig",
			Status:  engine.DoctorStatusFail,
			Summary: errMsg,
			Hint:    "check KUBECONFIG or pass --kubeconfig / --context",
		}
	}

	if opts.ReaderFactory != nil {
		r, err := opts.ReaderFactory(opts.Kubeconfig, opts.Context)
		if err != nil || r == nil {
			errMsg := "failed to initialize cluster reader"
			if err != nil {
				errMsg = err.Error()
			}
			return nil, "", noop, engine.DoctorCheck{
				Name:    "kubeconfig",
				Status:  engine.DoctorStatusFail,
				Summary: errMsg,
				Hint:    "check KUBECONFIG or pass --kubeconfig / --context",
			}
		}
		if ac, ok := r.(engine.AirgapConfigurable); ok {
			ac.SetAirgapped(airgapped)
		}
		ctxName := strings.TrimSpace(opts.Context)
		summary := "cluster reader initialized"
		if ctxName != "" {
			summary = fmt.Sprintf("active context %q", ctxName)
		}
		return r, ctxName, r.Close, engine.DoctorCheck{
			Name:    "kubeconfig",
			Status:  engine.DoctorStatusPass,
			Summary: summary,
		}
	}

	mgr, err := k8s.NewKubeContextManager(opts.Kubeconfig, opts.Context)
	if err == nil {
		return inspectManager(mgr)
	}
	if errors.Is(err, k8s.ErrNoLocalContexts) && opts.Kubeconfig == "" && opts.Context == "" {
		r, ctxName, rErr := k8s.NewDirectReaderFromKubeconfig("", "")
		if rErr == nil && r != nil {
			if ac, ok := r.(engine.AirgapConfigurable); ok {
				ac.SetAirgapped(airgapped)
			}
			return r, ctxName, r.Close, engine.DoctorCheck{
				Name:    "kubeconfig",
				Status:  engine.DoctorStatusPass,
				Summary: fmt.Sprintf("in-cluster configuration (%s)", ctxName),
			}
		}
	}
	return nil, "", noop, engine.DoctorCheck{
		Name:    "kubeconfig",
		Status:  engine.DoctorStatusFail,
		Summary: err.Error(),
		Hint:    "configure ~/.kube/config or pass --kubeconfig / --context",
	}
}

func checkClusterAccess(ctx context.Context, reader engine.ClusterReader) (*engine.ServerCapabilities, engine.DoctorCheck) {
	if reader == nil {
		return nil, engine.DoctorCheck{
			Name:    "cluster-access",
			Status:  engine.DoctorStatusSkip,
			Summary: "skipped (no active kube context)",
		}
	}
	caps, err := reader.Capabilities(ctx)
	if err != nil {
		return nil, engine.DoctorCheck{
			Name:    "cluster-access",
			Status:  engine.DoctorStatusFail,
			Summary: "cluster API unreachable: " + err.Error(),
			Hint:    "verify cluster connectivity and kubeconfig credentials",
		}
	}
	verLabel := "unknown version"
	if caps != nil && strings.TrimSpace(caps.ServerVersion) != "" {
		verLabel = strings.TrimSpace(caps.ServerVersion)
	}
	canPods, canErr := reader.CanI(ctx, "", engine.GVRPods, "", "list")
	if canErr != nil {
		return caps, engine.DoctorCheck{
			Name:    "cluster-access",
			Status:  engine.DoctorStatusWarn,
			Summary: fmt.Sprintf("connected to %s (RBAC check error: %s)", verLabel, canErr.Error()),
			Hint:    "verify SelfSubjectAccessReview permissions",
		}
	}
	if !canPods {
		return caps, engine.DoctorCheck{
			Name:    "cluster-access",
			Status:  engine.DoctorStatusWarn,
			Summary: fmt.Sprintf("connected to %s (cluster-wide pods list denied)", verLabel),
			Hint:    "pass -n <namespace> if your RBAC is namespace-scoped",
		}
	}
	return caps, engine.DoctorCheck{
		Name:    "cluster-access",
		Status:  engine.DoctorStatusPass,
		Summary: fmt.Sprintf("connected to %s (pods list allowed)", verLabel),
	}
}

func checkMetricsServer(reader engine.ClusterReader, caps *engine.ServerCapabilities) engine.DoctorCheck {
	if reader == nil || caps == nil {
		return engine.DoctorCheck{
			Name:    "metrics-server",
			Status:  engine.DoctorStatusSkip,
			Summary: "skipped (cluster unreachable)",
		}
	}
	if caps.MetricsServer {
		return engine.DoctorCheck{
			Name:    "metrics-server",
			Status:  engine.DoctorStatusPass,
			Summary: "metrics.k8s.io/v1beta1 API available",
		}
	}
	return engine.DoctorCheck{
		Name:    "metrics-server",
		Status:  engine.DoctorStatusWarn,
		Summary: "metrics.k8s.io API not detected",
		Hint:    "install metrics-server for live CPU/memory metrics and memory headroom",
	}
}

func checkKubeletProxy(ctx context.Context, reader engine.ClusterReader, caps *engine.ServerCapabilities) engine.DoctorCheck {
	if reader == nil || caps == nil {
		return engine.DoctorCheck{
			Name:    "kubelet-proxy",
			Status:  engine.DoctorStatusSkip,
			Summary: "skipped (cluster unreachable)",
		}
	}
	allowed, err := reader.CanI(ctx, "", engine.GVR{Version: "v1", Resource: "nodes/proxy"}, "", "get")
	if err != nil {
		return engine.DoctorCheck{
			Name:    "kubelet-proxy",
			Status:  engine.DoctorStatusWarn,
			Summary: "nodes/proxy RBAC check failed: " + err.Error(),
			Hint:    "CFS throttling renders 'n/a'; configure MCPPresetPrometheus for GMP PromQL",
		}
	}
	if !allowed {
		return engine.DoctorCheck{
			Name:    "kubelet-proxy",
			Status:  engine.DoctorStatusWarn,
			Summary: "cluster-scoped nodes/proxy get denied (typical on GKE Autopilot)",
			Hint:    "CFS throttling renders 'n/a'; configure MCPPresetPrometheus for GMP PromQL",
		}
	}
	return engine.DoctorCheck{
		Name:    "kubelet-proxy",
		Status:  engine.DoctorStatusPass,
		Summary: "nodes/proxy get allowed (kubelet /metrics/cadvisor CFS scraping enabled)",
	}
}

func mergeDoctorFallbackSecrets(cfg *config.Config, opts Options) map[string]string {
	var cfgMap map[string]string
	if cfg != nil {
		cfgMap = cfg.FallbackSecrets
	}
	if len(cfgMap) == 0 && len(opts.FallbackSecrets) == 0 {
		return nil
	}
	out := make(map[string]string, len(cfgMap)+len(opts.FallbackSecrets))
	for k, v := range cfgMap {
		out[k] = v
	}
	for k, v := range opts.FallbackSecrets {
		out[k] = v
	}
	return out
}

func checkAIProfiles(ctx context.Context, cfg *config.Config, airgapped bool, opts Options) engine.DoctorCheck {
	credWarn := ""
	if opts.CredentialsErr != nil {
		credWarn = "credentials.yaml warning: " + opts.CredentialsErr.Error()
	}
	if cfg == nil {
		if credWarn != "" {
			return engine.DoctorCheck{
				Name:    "ai-profiles",
				Status:  engine.DoctorStatusWarn,
				Summary: "skipped (config failed to load); " + credWarn,
				Hint:    "fix kais.yaml and credentials.yaml permissions (0600)",
			}
		}
		return engine.DoctorCheck{
			Name:    "ai-profiles",
			Status:  engine.DoctorStatusSkip,
			Summary: "skipped (config failed to load)",
		}
	}
	if len(cfg.AI.Profiles) == 0 {
		if credWarn != "" {
			return engine.DoctorCheck{
				Name:    "ai-profiles",
				Status:  engine.DoctorStatusWarn,
				Summary: "no AI profiles configured (Tier-0 deterministic mode only); " + credWarn,
				Hint:    "fix credentials.yaml (0600 regular file), run 'kais init', or use ':connect' in the TUI",
			}
		}
		return engine.DoctorCheck{
			Name:    "ai-profiles",
			Status:  engine.DoctorStatusWarn,
			Summary: "no AI profiles configured (Tier-0 deterministic mode only)",
			Hint:    "export GEMINI_API_KEY / ANTHROPIC_API_KEY, run 'kais init', or use ':connect' in the TUI",
		}
	}

	checked := agent.CheckConfiguredModelsWithSecrets(ctx, cfg.AI, airgapped, opts.APIKeys, mergeDoctorFallbackSecrets(cfg, opts), opts.HTTPClient)
	activeName := strings.TrimSpace(cfg.AI.System2Profile)
	if activeName == "" {
		activeName = strings.TrimSpace(cfg.AI.DefaultProfile)
	}

	var (
		healthyCount     int
		skippedCount     int
		failedParts      []string
		okParts          []string
		activeFailed     bool
		hasVertexFailure bool
	)
	for _, mh := range checked {
		if airgapped && !mh.AirgappedAllowed {
			skippedCount++
			continue
		}
		if mh.Healthy {
			healthyCount++
			okParts = append(okParts, fmt.Sprintf("%s (%s)", mh.Profile, mh.Message))
			continue
		}
		if mh.Profile == activeName {
			activeFailed = true
		}
		if mh.Provider == engine.ProviderVertex {
			hasVertexFailure = true
		}
		failedParts = append(failedParts, fmt.Sprintf("%s: %s", mh.Profile, mh.Message))
	}

	if airgapped && skippedCount == len(checked) {
		summary := fmt.Sprintf("skipped %d cloud AI profile(s) under --airgapped policy", skippedCount)
		status := engine.DoctorStatusSkip
		if credWarn != "" {
			summary += "; " + credWarn
			status = engine.DoctorStatusWarn
		}
		return engine.DoctorCheck{
			Name:    "ai-profiles",
			Status:  status,
			Summary: summary,
			Hint:    "configure a local openai-compat profile (e.g. Ollama) for air-gapped Kopilot",
		}
	}

	probed := len(checked) - skippedCount
	suffix := ""
	if skippedCount > 0 {
		suffix = fmt.Sprintf("; %d cloud skipped (--airgapped)", skippedCount)
	}
	if cfg.AI.AutoBootstrapped {
		suffix += " [auto-bootstrapped]"
	}
	if credWarn != "" {
		suffix += "; " + credWarn
	}

	failHint := "export required API key env vars, run 'kais init', or check 'kais-cli models --check'"
	if hasVertexFailure {
		failHint = "run 'gcloud auth application-default login' (and check roles/aiplatform.user) or run 'kais-cli models --check'"
	}

	if healthyCount == probed && probed > 0 {
		status := engine.DoctorStatusPass
		hint := ""
		if credWarn != "" {
			status = engine.DoctorStatusWarn
			hint = "fix credentials.yaml permissions (0600) or YAML syntax"
		}
		return engine.DoctorCheck{
			Name:    "ai-profiles",
			Status:  status,
			Summary: fmt.Sprintf("%d/%d AI profile(s) healthy: %s%s", healthyCount, probed, strings.Join(okParts, ", "), suffix),
			Hint:    hint,
		}
	}
	if healthyCount > 0 && !activeFailed {
		return engine.DoctorCheck{
			Name:    "ai-profiles",
			Status:  engine.DoctorStatusWarn,
			Summary: fmt.Sprintf("%d/%d AI profile(s) healthy; inactive issues: %s%s", healthyCount, probed, strings.Join(failedParts, "; "), suffix),
			Hint:    failHint,
		}
	}
	return engine.DoctorCheck{
		Name:    "ai-profiles",
		Status:  engine.DoctorStatusFail,
		Summary: fmt.Sprintf("%d/%d AI profile(s) healthy; failures: %s%s", healthyCount, probed, strings.Join(failedParts, "; "), suffix),
		Hint:    failHint,
	}
}

func checkMCPServers(ctx context.Context, cfg *config.Config, activeCtx string, airgapped bool, opts Options, scrubber *redact.Scrubber) engine.DoctorCheck {
	if cfg == nil {
		return engine.DoctorCheck{
			Name:    "mcp-servers",
			Status:  engine.DoctorStatusSkip,
			Summary: "skipped (config failed to load)",
		}
	}

	configuredSecretEnvs := make([]string, 0, len(cfg.AI.Profiles)+1)
	configuredSecretSet := make(map[string]struct{}, len(cfg.AI.Profiles)+1)
	profileNames := make([]string, 0, len(cfg.AI.Profiles))
	profileNameSet := make(map[string]struct{}, len(cfg.AI.Profiles))
	for name, prof := range cfg.AI.Profiles {
		if t := strings.TrimSpace(name); t != "" {
			profileNames = append(profileNames, t)
			profileNameSet[t] = struct{}{}
		}
		if k := strings.ToUpper(strings.TrimSpace(prof.APIKeyEnv)); k != "" {
			configuredSecretEnvs = append(configuredSecretEnvs, k)
			configuredSecretSet[k] = struct{}{}
		}
	}
	if k := strings.ToUpper(strings.TrimSpace(cfg.MCP.DeveloperKnowledge.APIKeyEnv)); k != "" {
		configuredSecretEnvs = append(configuredSecretEnvs, k)
		configuredSecretSet[k] = struct{}{}
	}

	var (
		passCount int
		warnCount int
		failCount int
		details   []string
	)

	// 1. Developer Knowledge MCP (skip with zero dials when disabled, airgapped, or API key unset).
	dk := cfg.MCP.DeveloperKnowledge
	if dk.Enabled {
		if airgapped {
			details = append(details, "devknowledge: skip (airgapped)")
		} else if dkKey := resolveDoctorDKKey(dk.APIKeyEnv, opts.APIKeys); dkKey == "" {
			details = append(details, "devknowledge: skip (API key unset)")
		} else if err := agent.ProbeDeveloperKnowledgeMCP(ctx, dk, dkKey, airgapped, opts.HTTPClient); err != nil {
			failCount++
			details = append(details, fmt.Sprintf("devknowledge: fail (%s)", err.Error()))
		} else {
			passCount++
			details = append(details, "devknowledge: ok")
		}
	}

	// 2. User-configured HTTP and stdio MCP servers.
	for _, srv := range cfg.MCP.Servers {
		name := strings.TrimSpace(srv.Name)
		if name == "" {
			name = "unnamed"
		}
		transport := strings.TrimSpace(srv.Transport)
		if transport == "" {
			transport = config.MCPTransportHTTP
		}
		switch transport {
		case config.MCPTransportHTTP:
			if airgapped && !isAirgappedAllowedHTTPURL(srv.URL) {
				details = append(details, fmt.Sprintf("%s: skip (airgapped)", name))
				continue
			}
			err := agent.ProbeHTTPMCPServerWithOptions(ctx, srv, agent.HTTPMCPProbeOptions{
				Airgapped:            airgapped,
				HTTPClient:           opts.HTTPClient,
				APIKeys:              opts.APIKeys,
				ConfiguredSecretEnvs: configuredSecretEnvs,
				ProfileNames:         profileNames,
				Scrubber:             scrubber,
			})
			if err != nil {
				failCount++
				details = append(details, fmt.Sprintf("%s: fail (%s)", name, err.Error()))
			} else {
				passCount++
				details = append(details, fmt.Sprintf("%s: ok", name))
			}

		case config.MCPTransportStdio:
			// Validate binary presence via exec.LookPath and envFrom against denylist WITHOUT executing the command.
			status, note := inspectStdioMCPServer(srv, configuredSecretSet, profileNameSet, opts.APIKeys)
			switch status {
			case engine.DoctorStatusPass:
				passCount++
			case engine.DoctorStatusWarn:
				warnCount++
			default:
				failCount++
			}
			details = append(details, fmt.Sprintf("%s: %s", name, note))

		default:
			failCount++
			details = append(details, fmt.Sprintf("%s: fail (unsupported transport %q)", name, transport))
		}
	}

	// 3. Default Google Cloud Managed Remote MCP 4-pack (local-only readiness check; zero live HTTP dials).
	gcpHint := ""
	gcpRep := agent.CheckGCPMCPReadiness(ctx, activeCtx, cfg.MCP.GCP, airgapped, scrubber)
	if !gcpRep.Active {
		details = append(details, fmt.Sprintf("gcp-mcp: skip (%s)", gcpRep.SkippedReason))
	} else if gcpRep.Project == "" {
		warnCount++
		gcpHint = "set mcp.gcp.project in kais.yaml or run 'gcloud config set project <id>'"
		details = append(details, fmt.Sprintf("gcp-mcp (mode=%s): warn (no valid GCP project resolved)", gcpRep.Mode))
	} else if !gcpRep.AuthReady {
		warnCount++
		gcpHint = "run 'gcloud auth application-default login' (and ensure roles/mcp.toolUser on the project)"
		details = append(details, fmt.Sprintf("gcp-mcp (%s, %s): warn (%s)", gcpRep.Project, strings.Join(gcpRep.Services, ","), gcpRep.AuthError))
	} else {
		passCount++
		details = append(details, fmt.Sprintf("gcp-mcp (%s, %s): ready (%s)", gcpRep.Project, strings.Join(gcpRep.Services, ","), gcpRep.AuthSource))
	}

	summary := strings.Join(details, "; ")
	if summary == "" {
		summary = "no MCP servers enabled"
	}

	switch {
	case failCount > 0:
		return engine.DoctorCheck{
			Name:    "mcp-servers",
			Status:  engine.DoctorStatusFail,
			Summary: summary,
			Hint:    "verify MCP server endpoints, credentials, and stdio binaries in kais.yaml",
		}
	case passCount == 0 && warnCount == 0:
		return engine.DoctorCheck{
			Name:    "mcp-servers",
			Status:  engine.DoctorStatusSkip,
			Summary: summary,
		}
	case warnCount > 0:
		hint := "export unset MCP envFrom variables if required by stdio servers"
		if gcpHint != "" {
			hint = gcpHint
		}
		return engine.DoctorCheck{
			Name:    "mcp-servers",
			Status:  engine.DoctorStatusWarn,
			Summary: summary,
			Hint:    hint,
		}
	default:
		return engine.DoctorCheck{
			Name:    "mcp-servers",
			Status:  engine.DoctorStatusPass,
			Summary: summary,
		}
	}
}

func inspectStdioMCPServer(
	srv config.MCPServerConfig,
	configuredSecretSet, profileNameSet map[string]struct{},
	apiKeys map[string]string,
) (engine.DoctorStatus, string) {
	if strings.ContainsAny(srv.Command, "\r\n\x00") {
		return engine.DoctorStatusFail, "fail (command contains CR/LF/NUL)"
	}
	cmd := strings.TrimSpace(srv.Command)
	if cmd == "" {
		return engine.DoctorStatusFail, "fail (empty stdio command)"
	}
	if _, err := exec.LookPath(cmd); err != nil {
		return engine.DoctorStatusFail, fmt.Sprintf("fail (binary %q not found in PATH)", cmd)
	}
	var unsetVars []string
	for _, rawEnv := range srv.EnvFrom {
		envName := strings.TrimSpace(rawEnv)
		if envName == "" {
			continue
		}
		if config.IsForbiddenMCPEnvVar(envName) {
			return engine.DoctorStatusFail, fmt.Sprintf("fail (forbidden envFrom variable %q)", envName)
		}
		if _, reserved := configuredSecretSet[strings.ToUpper(envName)]; reserved {
			return engine.DoctorStatusFail, fmt.Sprintf("fail (reserved envFrom variable %q)", envName)
		}
		val := lookupStdioEnv(envName, apiKeys, profileNameSet)
		if val == "" {
			unsetVars = append(unsetVars, envName)
		}
	}
	if len(unsetVars) > 0 {
		return engine.DoctorStatusWarn, fmt.Sprintf("stdio binary ready (not executed; unset envFrom: %s)", strings.Join(unsetVars, ", "))
	}
	return engine.DoctorStatusPass, "stdio binary ready (not executed)"
}

func lookupStdioEnv(envName string, apiKeys map[string]string, profileNameSet map[string]struct{}) string {
	if apiKeys != nil {
		if _, isProf := profileNameSet[envName]; !isProf {
			if v := strings.TrimSpace(apiKeys[envName]); v != "" {
				return v
			}
		}
	}
	return strings.TrimSpace(os.Getenv(envName))
}

func resolveDoctorDKKey(configuredEnv string, apiKeys map[string]string) string {
	candidates := []string{
		strings.TrimSpace(configuredEnv),
		config.DefaultDeveloperKnowledgeAPIKeyEnv,
		config.FallbackDeveloperKnowledgeAPIKeyEnv,
	}
	for _, env := range candidates {
		if env == "" {
			continue
		}
		if apiKeys != nil {
			if v := strings.TrimSpace(apiKeys[env]); v != "" {
				return v
			}
		}
		if v := strings.TrimSpace(os.Getenv(env)); v != "" {
			return v
		}
	}
	return ""
}

func isAirgappedAllowedHTTPURL(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return false
	}
	return config.IsAllowedAirgappedHost(u.Hostname())
}

func checkSkills(cfg *config.Config, configDir string) engine.DoctorCheck {
	dir := strings.TrimSpace(configDir)
	if cfg != nil && strings.TrimSpace(cfg.ConfigDir) != "" {
		dir = strings.TrimSpace(cfg.ConfigDir)
	}
	var skillsDir string
	if dir != "" {
		skillsDir = filepath.Join(dir, "skills")
	}
	loaded, warnings := agent.InspectUserSkills(skillsDir)
	if len(warnings) > 0 {
		return engine.DoctorCheck{
			Name:    "skills",
			Status:  engine.DoctorStatusWarn,
			Summary: fmt.Sprintf("%d user skill(s) valid, %d warning(s): %s", len(loaded), len(warnings), strings.Join(warnings, "; ")),
			Hint:    "fix or remove invalid or symlinked SKILL.md entries under " + skillsDir,
		}
	}
	return engine.DoctorCheck{
		Name:    "skills",
		Status:  engine.DoctorStatusPass,
		Summary: fmt.Sprintf("%d user skill(s) validated (os.Root safe)", len(loaded)),
	}
}

func checkAccelerators(ctx context.Context, reader engine.ClusterReader, caps *engine.ServerCapabilities, cfg *config.Config) engine.DoctorCheck {
	if reader == nil || caps == nil {
		return engine.DoctorCheck{
			Name:    "accelerators",
			Status:  engine.DoctorStatusSkip,
			Summary: "skipped (cluster unreachable)",
		}
	}

	var sig *engine.AcceleratorSignals
	if prov, ok := engine.AsAcceleratorTelemetryProvider(reader); ok {
		if s, err := prov.AcceleratorSignals(ctx, engine.AcceleratorSignalsQuery{IncludeTierB: false}); err == nil {
			sig = s
		}
	}

	var detected []string
	seen := make(map[string]bool)
	addDet := func(label string) {
		if label != "" && !seen[label] {
			seen[label] = true
			detected = append(detected, label)
		}
	}

	if sig != nil && sig.Detected {
		kindOrder := []struct {
			kind  engine.AcceleratorKind
			label string
		}{
			{engine.AccelNVIDIAGPU, "NVIDIA GPU"},
			{engine.AccelNVIDIAMIG, "NVIDIA MIG"},
			{engine.AccelGoogleTPU, "GKE TPU"},
			{engine.AccelAMDGPU, "AMD ROCm"},
			{engine.AccelGaudi, "Intel Gaudi"},
		}
		for _, k := range kindOrder {
			if tot, ok := sig.Summary.ByKind[k.kind]; ok && (tot.Capacity > 0 || tot.Requested > 0) {
				addDet(fmt.Sprintf("%s (%d cap)", k.label, tot.Capacity))
			}
		}
		if len(detected) == 0 && sig.Summary.TotalCapacity > 0 {
			addDet(fmt.Sprintf("accelerators (%d cap)", sig.Summary.TotalCapacity))
		}
	}

	if caps.NVIDIAGPU && !hasDetectedPrefix(detected, "NVIDIA") {
		addDet("NVIDIA GPU")
	}
	if caps.GoogleTPU && !hasDetectedPrefix(detected, "GKE TPU") {
		addDet("GKE TPU")
	}
	if caps.AMDGPU && !hasDetectedPrefix(detected, "AMD") {
		addDet("AMD ROCm")
	}
	if caps.DCGMExporter {
		addDet("DCGM")
	}
	if caps.DRA {
		addDet("DRA")
	}
	if caps.Kueue {
		addDet("Kueue")
	}
	if caps.JobSet {
		addDet("JobSet")
	}
	if caps.LeaderWorkerSet {
		addDet("LWS")
	}
	if caps.ProvisioningRequest {
		addDet("DWS-ProvReq")
	}
	if caps.InferenceExtension {
		addDet("InferencePool")
	}

	if (sig == nil || !sig.Detected) && len(detected) == 0 {
		return engine.DoctorCheck{
			Name:    "accelerators",
			Status:  engine.DoctorStatusSkip,
			Summary: "no GPU/TPU accelerators detected",
		}
	}

	hasPromMCP := false
	if cfg != nil {
		for _, srv := range cfg.MCP.Servers {
			if strings.EqualFold(strings.TrimSpace(srv.Preset), config.MCPPresetPrometheus) {
				hasPromMCP = true
				break
			}
		}
	}

	canProxy, proxyErr := reader.CanI(ctx, "", engine.GVR{Version: "v1", Resource: "pods/proxy"}, "", "get")
	summaryPrefix := "detected " + strings.Join(detected, ", ")
	if proxyErr == nil && canProxy {
		summary := summaryPrefix + "; pods/proxy get allowed (Tier-B DCGM/ROCm/libtpu/LLM scraping enabled)"
		if hasPromMCP {
			summary += "; Prometheus MCP configured"
		}
		return engine.DoctorCheck{
			Name:    "accelerators",
			Status:  engine.DoctorStatusPass,
			Summary: summary,
		}
	}

	reason := "pods/proxy get denied (typical on GKE Autopilot — Tier-A active, utilization renders 'n/a')"
	if proxyErr != nil {
		reason = "pods/proxy RBAC check failed (" + proxyErr.Error() + "; Tier-A active, utilization renders 'n/a')"
	}
	hint := "configure MCPPresetPrometheus for GMP PromQL (kubernetes.io/container/accelerator/*, kubernetes.io/node/accelerator/duty_cycle, DCGM_FI_DEV_*)"
	if hasPromMCP {
		hint = "Tier-C MCPPresetPrometheus configured for GMP PromQL (kubernetes.io/container/accelerator/*, kubernetes.io/node/accelerator/duty_cycle, DCGM_FI_DEV_*)"
	}
	return engine.DoctorCheck{
		Name:    "accelerators",
		Status:  engine.DoctorStatusWarn,
		Summary: summaryPrefix + "; " + reason,
		Hint:    hint,
	}
}

func hasDetectedPrefix(items []string, prefix string) bool {
	for _, it := range items {
		if strings.HasPrefix(it, prefix) {
			return true
		}
	}
	return false
}

func buildDoctorScrubber(cfg *config.Config, fallbackSecrets map[string]string) *redact.Scrubber {
	var sc *redact.Scrubber
	if cfg != nil {
		if created, err := redact.NewScrubber(redact.Options{
			Mode:             cfg.Redaction.Mode,
			AllowDeepContext: cfg.Redaction.AllowDeepContext,
			CustomPatterns:   cfg.Redaction.CustomPatterns,
		}); err == nil {
			sc = created
		}
	}
	if sc == nil {
		sc = redact.DefaultScrubber()
	}
	if cfg != nil {
		sc.RegisterStaticSecrets(cfg.FallbackSecrets)
	}
	sc.RegisterStaticSecrets(fallbackSecrets)
	return sc
}

func collectDoctorSecrets(cfg *config.Config, apiKeys, fallbackSecrets map[string]string) []string {
	seen := make(map[string]struct{})
	add := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if len(trimmed) < minExactSecretLen {
			return
		}
		seen[trimmed] = struct{}{}
	}
	addEnv := func(envName string) {
		k := strings.TrimSpace(envName)
		if k == "" {
			return
		}
		if v := os.Getenv(k); v != "" {
			add(v)
		}
	}

	for _, v := range apiKeys {
		add(v)
	}
	for _, v := range fallbackSecrets {
		add(v)
	}
	for _, defaultEnv := range []string{
		"GEMINI_API_KEY",
		"GOOGLE_API_KEY",
		"ANTHROPIC_API_KEY",
		"OPENAI_API_KEY",
		config.DefaultDeveloperKnowledgeAPIKeyEnv,
		config.FallbackDeveloperKnowledgeAPIKeyEnv,
	} {
		addEnv(defaultEnv)
	}
	if cfg != nil {
		for _, v := range cfg.FallbackSecrets {
			add(v)
		}
		for _, prof := range cfg.AI.Profiles {
			addEnv(prof.APIKeyEnv)
		}
		addEnv(cfg.MCP.DeveloperKnowledge.APIKeyEnv)
		for _, srv := range cfg.MCP.Servers {
			addEnv(srv.APIKeyEnv)
			addEnv(srv.BearerTokenEnv)
			for _, envName := range srv.EnvFrom {
				if redact.IsSensitiveKey(envName) {
					addEnv(envName)
				}
			}
			for hk, hv := range srv.Headers {
				if redact.IsSensitiveKey(hk) {
					add(hv)
				}
			}
		}
	}

	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if len(out[i]) != len(out[j]) {
			return len(out[i]) > len(out[j])
		}
		return out[i] < out[j]
	})
	return out
}

func scrubDoctorText(s string, scrubber *redact.Scrubber, exactSecrets []string) string {
	if s == "" {
		return ""
	}
	out := s
	for _, sec := range exactSecrets {
		out = strings.ReplaceAll(out, sec, doctorRedactedToken)
	}
	out = redact.SanitizeURLsInText(out)
	if scrubber != nil {
		out = scrubber.ScrubText(out)
		out = scrubber.ScrubInlineKV(out)
	}
	for _, sec := range exactSecrets {
		out = strings.ReplaceAll(out, sec, doctorRedactedToken)
	}
	out = strings.ReplaceAll(out, "\r", " ")
	out = strings.ReplaceAll(out, "\n", " ")
	out = strings.ReplaceAll(out, "\x00", "")
	return strings.TrimSpace(out)
}

func checkLocalCLI(cfg *config.Config, airgapped bool) engine.DoctorCheck {
	if cfg == nil {
		return engine.DoctorCheck{
			Name:    "local-cli",
			Status:  engine.DoctorStatusSkip,
			Summary: "skipped (config failed to load)",
		}
	}
	if !cfg.LocalExec.Enabled {
		return engine.DoctorCheck{
			Name:    "local-cli",
			Status:  engine.DoctorStatusSkip,
			Summary: "disabled in config (localExec.enabled=false)",
		}
	}
	allowed := cfg.LocalExec.AllowedBinaries
	if len(allowed) == 0 {
		allowed = config.DefaultLocalExecAllowedBinaries()
	}
	var found, missing, airgapBlocked []string
	for _, bin := range allowed {
		b := strings.TrimSpace(bin)
		if b == "" {
			continue
		}
		if b == "gcloud" && airgapped {
			airgapBlocked = append(airgapBlocked, "gcloud (airgap-blocked)")
			continue
		}
		if _, err := exec.LookPath(b); err == nil {
			found = append(found, b)
		} else {
			missing = append(missing, b)
		}
	}

	var parts []string
	if len(found) > 0 {
		parts = append(parts, fmt.Sprintf("available (%d): %s", len(found), strings.Join(found, ", ")))
	}
	if len(missing) > 0 {
		parts = append(parts, fmt.Sprintf("missing (%d): %s", len(missing), strings.Join(missing, ", ")))
	}
	if len(airgapBlocked) > 0 {
		parts = append(parts, strings.Join(airgapBlocked, ", "))
	}
	summary := strings.Join(parts, "; ")
	if summary == "" {
		summary = "no allowlisted local CLIs configured"
	}

	if len(found) > 0 {
		return engine.DoctorCheck{
			Name:    "local-cli",
			Status:  engine.DoctorStatusPass,
			Summary: summary,
		}
	}
	return engine.DoctorCheck{
		Name:    "local-cli",
		Status:  engine.DoctorStatusWarn,
		Summary: summary,
		Hint:    "install kubectl or other allowlisted CLIs on PATH to enable run_local_command",
	}
}
