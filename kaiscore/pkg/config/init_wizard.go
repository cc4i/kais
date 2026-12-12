package config

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/term"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const initProbeTimeout = 3 * time.Second

// IsTerminalReader reports whether r is backed by an interactive terminal file descriptor.
func IsTerminalReader(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return false
	}
	return term.IsTerminal(int(f.Fd()))
}

// InitOptions configures the interactive TTY setup wizard for `kais init` and `kais-cli init`.
type InitOptions struct {
	ConfigDir     string
	Airgapped     bool
	Force         bool
	Stdin         io.Reader
	Stdout        io.Writer
	Stderr        io.Writer
	ReadPassword  func() ([]byte, error)
	Probe         func(ctx context.Context, profile engine.ModelProfile, fallbackSecrets map[string]string) error
	OllamaModels  func(ctx context.Context) ([]string, error)
	VertexProject func() (string, bool)
}

// InitResult summarizes the profile and files created by RunInteractiveInit.
type InitResult struct {
	Profile          engine.ModelProfile
	RouterProfile    *engine.ModelProfile
	ConfigPath       string
	CredentialsPath  string
	SavedCredentials bool
}

// RunInteractiveInit executes the 3-step interactive Kopilot onboarding flow on a TTY:
// provider selection, masked credential/model entry, and a 3s probe before atomic 0600 saves.
func RunInteractiveInit(ctx context.Context, opts InitOptions) (InitResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	stdin := opts.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	cfgDir := strings.TrimSpace(opts.ConfigDir)
	if cfgDir == "" {
		cfgDir = DefaultConfigDir()
	}
	if cfgDir == "" {
		return InitResult{}, errors.New("cannot resolve kais configuration directory")
	}

	reader := bufio.NewReader(stdin)
	readLine := func(prompt string) (string, error) {
		_, _ = fmt.Fprint(stdout, prompt)
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", err
		}
		if errors.Is(err, io.EOF) && strings.TrimSpace(line) == "" {
			return "", io.EOF
		}
		return strings.TrimSpace(line), nil
	}

	readSecret := opts.ReadPassword
	if readSecret == nil {
		if f, ok := stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
			fd := int(f.Fd())
			readSecret = func() ([]byte, error) {
				return term.ReadPassword(fd)
			}
		} else {
			readSecret = func() ([]byte, error) {
				s, err := readLine("")
				return []byte(s), err
			}
		}
	}

	_, _ = fmt.Fprintln(stdout, "Kopilot interactive setup (0600 credentials.yaml + secret-free kais.yaml)")
	if opts.Airgapped {
		_, _ = fmt.Fprintln(stdout, "Airgapped mode active: cloud providers are disabled.")
		_, _ = fmt.Fprintln(stdout, "  4) Local Ollama / private OpenAI-compatible endpoint")
	} else {
		_, _ = fmt.Fprintln(stdout, "  1) Gemini (GEMINI_API_KEY)")
		_, _ = fmt.Fprintln(stdout, "  2) Claude (ANTHROPIC_API_KEY)")
		_, _ = fmt.Fprintln(stdout, "  3) OpenAI / Compatible (OPENAI_API_KEY)")
		_, _ = fmt.Fprintln(stdout, "  4) Local Ollama (127.0.0.1:11434)")
		_, _ = fmt.Fprintln(stdout, "  5) Vertex AI Gemini (GCP ADC)")
	}

	defaultChoice := "1"
	if opts.Airgapped {
		defaultChoice = "4"
	}
	choiceRaw, err := readLine(fmt.Sprintf("Select provider [%s]: ", defaultChoice))
	if err != nil {
		return InitResult{}, err
	}
	if choiceRaw == "" {
		choiceRaw = defaultChoice
	}

	var profile engine.ModelProfile
	var secretVal string
	scrubber := redact.DefaultScrubber()

	switch strings.ToLower(choiceRaw) {
	case "1", "gemini":
		if opts.Airgapped {
			return InitResult{}, errors.New("cloud provider gemini is blocked in --airgapped mode")
		}
		profile = engine.ModelProfile{ //nolint:gosec // env var name only, no credential value
			Name:      "connect-gemini",
			Provider:  engine.ProviderGemini,
			Model:     DefaultAutoGeminiModel,
			APIKeyEnv: "GEMINI_API_KEY",
		}
	case "2", "claude", "anthropic":
		if opts.Airgapped {
			return InitResult{}, errors.New("cloud provider anthropic is blocked in --airgapped mode")
		}
		profile = engine.ModelProfile{ //nolint:gosec // env var name only, no credential value
			Name:      "connect-anthropic",
			Provider:  engine.ProviderAnthropic,
			Model:     DefaultAutoAnthropicModel,
			APIKeyEnv: "ANTHROPIC_API_KEY",
		}
	case "3", "openai", "openai-compat":
		if opts.Airgapped {
			return InitResult{}, errors.New("cloud provider openai is blocked in --airgapped mode")
		}
		profile = engine.ModelProfile{ //nolint:gosec // env var name only, no credential value
			Name:      "connect-openai",
			Provider:  engine.ProviderOpenAICompat,
			Model:     DefaultAutoOpenAIModel,
			BaseURL:   DefaultOpenAIBaseURL,
			APIKeyEnv: "OPENAI_API_KEY",
		}
	case "4", "ollama", "local":
		_, defaultBase, ok := ResolveOllamaTagsURL()
		if !ok || defaultBase == "" {
			defaultBase = DefaultOllamaBaseURL
		}
		defaultModel := "gemma-4-26b-a4b-it"
		if opts.OllamaModels != nil {
			octx, cancel := context.WithTimeout(ctx, ollamaProbeTimeout)
			models, mErr := opts.OllamaModels(octx)
			cancel()
			if mErr == nil && len(models) > 0 {
				filtered := FilterChatOllamaModels(models)
				if len(filtered) > 0 {
					defaultModel = filtered[0]
					_, _ = fmt.Fprintf(stdout, "Detected Ollama chat models: %s\n", strings.Join(filtered, ", "))
				}
			}
		}
		baseInput, bErr := readLine(fmt.Sprintf("Ollama / OpenAI-compatible BaseURL [%s]: ", defaultBase))
		if bErr != nil {
			return InitResult{}, bErr
		}
		if baseInput == "" {
			baseInput = defaultBase
		}
		if opts.Airgapped {
			u, uErr := url.Parse(baseInput)
			if uErr != nil || !IsAllowedAirgappedHost(u.Hostname()) {
				return InitResult{}, fmt.Errorf("endpoint %q is blocked in --airgapped mode", sanitizeURLForError(baseInput))
			}
		}
		profile = engine.ModelProfile{
			Name:     "connect-ollama",
			Provider: engine.ProviderOpenAICompat,
			Model:    defaultModel,
			BaseURL:  baseInput,
		}
	case "5", "vertex":
		if opts.Airgapped {
			return InitResult{}, errors.New("vertex AI provider is blocked in --airgapped mode")
		}
		defaultProj := ""
		if opts.VertexProject != nil {
			if p, ok := opts.VertexProject(); ok {
				defaultProj = p
			}
		}
		projPrompt := "GCP Project ID: "
		if defaultProj != "" {
			projPrompt = fmt.Sprintf("GCP Project ID [%s]: ", defaultProj)
		}
		projInput, pErr := readLine(projPrompt)
		if pErr != nil {
			return InitResult{}, pErr
		}
		if projInput == "" {
			projInput = defaultProj
		}
		if !IsValidGCPProjectID(projInput) {
			return InitResult{}, fmt.Errorf("invalid GCP project ID %q", projInput)
		}
		locInput, lErr := readLine(fmt.Sprintf("Vertex AI Location [%s]: ", DefaultAutoVertexLocation))
		if lErr != nil {
			return InitResult{}, lErr
		}
		if locInput == "" {
			locInput = DefaultAutoVertexLocation
		}
		profile = engine.ModelProfile{
			Name:     "connect-vertex",
			Provider: engine.ProviderVertex,
			Model:    DefaultAutoVertexModel,
			Project:  projInput,
			Location: locInput,
		}
	default:
		// Support direct API key paste on Step 1 as a shortcut.
		if prov, envName, defModel, defBase, ok := DetectAPIKeyProvider(choiceRaw); ok && !opts.Airgapped {
			secretVal = choiceRaw
			scrubber.RegisterStaticSecret(secretVal)
			profile = engine.ModelProfile{
				Name:      "connect-" + prov,
				Provider:  prov,
				Model:     defModel,
				BaseURL:   defBase,
				APIKeyEnv: envName,
			}
			if prov == engine.ProviderOpenAICompat {
				profile.Name = "connect-openai"
			}
		} else {
			return InitResult{}, fmt.Errorf("invalid provider choice %q", choiceRaw)
		}
	}

	if profile.APIKeyEnv != "" && secretVal == "" {
		_, _ = fmt.Fprintf(stdout, "Enter %s (input hidden): ", profile.APIKeyEnv)
		rawSec, sErr := readSecret()
		_, _ = fmt.Fprintln(stdout)
		if sErr != nil {
			return InitResult{}, sErr
		}
		secretVal = strings.TrimSpace(string(rawSec))
		for i := range rawSec {
			rawSec[i] = 0
		}
		if secretVal == "" {
			return InitResult{}, fmt.Errorf("%s must not be empty", profile.APIKeyEnv)
		}
		scrubber.RegisterStaticSecret(secretVal)
	}

	if profile.Provider == engine.ProviderOpenAICompat && profile.APIKeyEnv != "" {
		baseIn, bErr := readLine(fmt.Sprintf("BaseURL [%s]: ", profile.BaseURL))
		if bErr != nil {
			return InitResult{}, bErr
		}
		if baseIn != "" {
			profile.BaseURL = baseIn
		}
	}

	modelInput, mErr := readLine(fmt.Sprintf("Model slug [%s]: ", profile.Model))
	if mErr != nil {
		return InitResult{}, mErr
	}
	if modelInput != "" {
		profile.Model = modelInput
	}

	transientSecrets := map[string]string{}
	if profile.APIKeyEnv != "" && secretVal != "" {
		transientSecrets[profile.APIKeyEnv] = secretVal
	}

	var routerProfile *engine.ModelProfile
	var separateDecisionKey bool
	var routerAPIKeyEnv string
	if !opts.Airgapped {
		defaultDecisionOn := profile.Provider == engine.ProviderGemini
		s1Prompt := fmt.Sprintf("Enable System 1 decision router (%s)? [y/N]: ", DefaultAutoDecisionModel)
		if defaultDecisionOn {
			s1Prompt = fmt.Sprintf("Enable System 1 decision router (%s)? [Y/n]: ", DefaultAutoDecisionModel)
		}
		s1Ans, s1Err := readLine(s1Prompt)
		if s1Err != nil {
			return InitResult{}, s1Err
		}
		enableS1 := defaultDecisionOn
		if s1Ans != "" {
			lowerAns := strings.ToLower(s1Ans)
			enableS1 = lowerAns == "y" || lowerAns == "yes"
		}
		if enableS1 {
			switch {
			case profile.Provider == engine.ProviderGemini && secretVal != "":
				routerAPIKeyEnv = profile.APIKeyEnv
			default:
				if envName, found := findExistingGeminiKey(cfgDir); found {
					routerAPIKeyEnv = envName
				} else {
					_, _ = fmt.Fprint(stdout, "Enter GEMINI_API_KEY for System 1 (input hidden): ")
					rawDec, dErr := readSecret()
					_, _ = fmt.Fprintln(stdout)
					if dErr != nil {
						return InitResult{}, dErr
					}
					decSecret := strings.TrimSpace(string(rawDec))
					for i := range rawDec {
						rawDec[i] = 0
					}
					if decSecret == "" {
						return InitResult{}, errors.New("GEMINI_API_KEY for System 1 must not be empty")
					}
					scrubber.RegisterStaticSecret(decSecret)
					routerAPIKeyEnv = "GEMINI_API_KEY" //nolint:gosec // env var name only, no credential value
					transientSecrets[routerAPIKeyEnv] = decSecret
					separateDecisionKey = true
				}
			}

			routerModel, rmErr := readLine(fmt.Sprintf("Decision router model slug [%s]: ", DefaultAutoDecisionModel))
			if rmErr != nil {
				return InitResult{}, rmErr
			}
			if routerModel == "" {
				routerModel = DefaultAutoDecisionModel
			}
			routerProfile = &engine.ModelProfile{ //nolint:gosec // env var name only, no credential value
				Name:      "connect-decision",
				Provider:  engine.ProviderGeminiDecision,
				Model:     routerModel,
				APIKeyEnv: routerAPIKeyEnv,
			}
		}
	}

	if opts.Probe != nil {
		_, _ = fmt.Fprintln(stdout, "Verifying connection (3s timeout)...")
		pctx, cancel := context.WithTimeout(ctx, initProbeTimeout)
		probeErr := opts.Probe(pctx, profile, transientSecrets)
		cancel()
		if probeErr != nil {
			cleanErr := scrubber.ScrubText(sanitizeURLsInText(probeErr.Error()))
			_, _ = fmt.Fprintf(stderr, "Probe failed: %s\n", cleanErr)
			ans, aErr := readLine("Save configuration anyway? [y/N]: ")
			if aErr != nil || (strings.ToLower(ans) != "y" && strings.ToLower(ans) != "yes") {
				return InitResult{}, fmt.Errorf("aborted: %s", cleanErr)
			}
		}
		if routerProfile != nil && separateDecisionKey {
			_, _ = fmt.Fprintln(stdout, "Verifying System 1 decision router connection (3s timeout)...")
			rctx, rcancel := context.WithTimeout(ctx, initProbeTimeout)
			rProbeErr := opts.Probe(rctx, *routerProfile, transientSecrets)
			rcancel()
			if rProbeErr != nil {
				cleanErr := scrubber.ScrubText(sanitizeURLsInText(rProbeErr.Error()))
				_, _ = fmt.Fprintf(stderr, "System 1 probe failed: %s\n", cleanErr)
				ans, aErr := readLine("Save System 1 decision router anyway? [y/N]: ")
				if aErr != nil || (strings.ToLower(ans) != "y" && strings.ToLower(ans) != "yes") {
					routerProfile = nil
					if routerAPIKeyEnv != profile.APIKeyEnv {
						delete(transientSecrets, routerAPIKeyEnv)
					}
				}
			}
		}
	}

	credPath := filepath.Join(cfgDir, CredentialsFileName)
	cfgPath := filepath.Join(cfgDir, "kais.yaml")
	prevCreds, hadCreds := snapshotRegularFile(credPath)
	prevKais, hadKais := snapshotRegularFile(cfgPath)
	rollback := func() {
		if len(transientSecrets) > 0 {
			restoreFileSnapshot(cfgDir, credPath, ".credentials.yaml.tmp-*", prevCreds, hadCreds)
		}
		restoreFileSnapshot(cfgDir, cfgPath, ".kais.yaml.tmp-*", prevKais, hadKais)
	}

	if len(transientSecrets) > 0 {
		if err := SaveCredentials(cfgDir, transientSecrets); err != nil {
			return InitResult{}, err
		}
	}

	if err := UpsertProfile(cfgDir, profile, true); err != nil {
		rollback()
		return InitResult{}, err
	}
	if routerProfile != nil {
		if err := UpsertProfile(cfgDir, *routerProfile, true); err != nil {
			rollback()
			return InitResult{}, err
		}
	}

	_, _ = fmt.Fprintf(stdout, "Wrote %s (0600, secret-free)", cfgPath)
	if len(transientSecrets) > 0 {
		_, _ = fmt.Fprintf(stdout, " and %s (0600)", credPath)
	}
	_, _ = fmt.Fprintln(stdout, ". Run 'kais' or 'kais doctor'.")

	return InitResult{
		Profile:          profile,
		RouterProfile:    routerProfile,
		ConfigPath:       cfgPath,
		CredentialsPath:  credPath,
		SavedCredentials: len(transientSecrets) > 0,
	}, nil
}

func findExistingGeminiKey(cfgDir string) (string, bool) {
	creds, _ := LoadCredentials(cfgDir)
	for _, envName := range []string{"GEMINI_API_KEY", "GOOGLE_API_KEY"} {
		if strings.TrimSpace(os.Getenv(envName)) != "" {
			return envName, true
		}
		if strings.TrimSpace(creds[envName]) != "" {
			return envName, true
		}
	}
	return "", false
}

func snapshotRegularFile(path string) ([]byte, bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, false
	}
	raw, err := os.ReadFile(path) //nolint:gosec // path is validated regular file in local config dir
	if err != nil {
		return nil, false
	}
	return raw, true
}

func restoreFileSnapshot(dir, path, tmpPattern string, prev []byte, existed bool) {
	if existed {
		_ = writeFileAtomicSecure(dir, path, tmpPattern, prev)
		return
	}
	_ = os.Remove(path)
}
