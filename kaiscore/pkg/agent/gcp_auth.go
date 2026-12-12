package agent

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"cloud.google.com/go/auth"

	"github.com/cc4i/kais/kaiscore/pkg/config"
	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
)

const (
	gcpCloudPlatformScope   = "https://www.googleapis.com/auth/cloud-platform"
	gcpDefaultTokenEndpoint = "https://oauth2.googleapis.com/token" //nolint:gosec // well-known Google OAuth2 token endpoint URL, not a credential
	gcpTokenRefreshWindow   = 3*time.Minute + 45*time.Second
	gcpAuthNegCooldown      = 30 * time.Second
	gcpGcloudTokenTimeout   = 3 * time.Second
	gcpGcloudProjTimeout    = 2 * time.Second
	gcpGcloudProjCacheTTL   = 5 * time.Minute
	gcpDefaultTokenTTL      = 45 * time.Minute
	maxADCJSONBytes         = 256 * 1024
	maxTokenResponseBytes   = 64 * 1024
)

type gcpADCCredType string

const (
	gcpCredAuthorizedUser gcpADCCredType = "authorized_user"
	gcpCredServiceAccount gcpADCCredType = "service_account"
)

type gcpOAuthToken struct {
	Value  string
	Expiry time.Time
}

var (
	reGCPProjectID   = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	reGKEContext     = regexp.MustCompile(`^gke_([a-z][a-z0-9-]{4,28}[a-z0-9])_[^_]+_.+$`)
	reVertexLocation = regexp.MustCompile(`^[a-z0-9-]+$`)
)

// IsValidGCPProjectID reports whether project is a valid Google Cloud project ID
// free of CR/LF/NUL control characters.
func IsValidGCPProjectID(project string) bool {
	if hasCRLFNUL(project) {
		return false
	}
	return reGCPProjectID.MatchString(strings.TrimSpace(project))
}

// IsValidVertexLocation reports whether loc is a valid Vertex AI location slug
// free of CR/LF/NUL control characters.
func IsValidVertexLocation(loc string) bool {
	if hasCRLFNUL(loc) {
		return false
	}
	return reVertexLocation.MatchString(strings.TrimSpace(loc))
}

// gcpAuthTokenProvider adapts gcpAuthProvider to cloud.google.com/go/auth.TokenProvider.
type gcpAuthTokenProvider struct {
	provider *gcpAuthProvider
}

func (tp *gcpAuthTokenProvider) Token(ctx context.Context) (*auth.Token, error) {
	if tp == nil || tp.provider == nil {
		return nil, errors.New("GCP auth provider is nil")
	}
	tok, err := tp.provider.BearerToken(ctx)
	if err != nil {
		return nil, err
	}
	return &auth.Token{
		Value: tok,
		Type:  "Bearer",
	}, nil
}

// NewVertexCredentials wraps a hardened gcpAuthProvider in cloud.google.com/go/auth.Credentials
// for genai.BackendVertexAI authentication without ambient ADC bypasses.
func NewVertexCredentials(airgapped bool, httpClient *http.Client, scrubber *redact.Scrubber) *auth.Credentials {
	return newVertexCredentialsFromProvider(newGCPAuthProvider(gcpAuthOptions{
		airgapped:  airgapped,
		httpClient: httpClient,
		scrubber:   scrubber,
	}))
}

func newVertexCredentialsFromProvider(p *gcpAuthProvider) *auth.Credentials {
	if p == nil {
		return nil
	}
	return auth.NewCredentials(&auth.CredentialsOptions{
		TokenProvider: &gcpAuthTokenProvider{provider: p},
	})
}

// ResolveVertexProjectAndADC resolves a GCP project ID from kubeContext (gke_*),
// GOOGLE_CLOUD_PROJECT, CLOUDSDK_CORE_PROJECT, or local gcloud config, and verifies
// local ADC or gcloud token readiness without dialing GCE IMDS or leaking tokens.
func ResolveVertexProjectAndADC(ctx context.Context, kubeContext string, airgapped bool, scrubber *redact.Scrubber) (string, bool) {
	if airgapped {
		return "", false
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p := newGCPAuthProvider(gcpAuthOptions{
		airgapped: airgapped,
		scrubber:  scrubber,
		gceTokenFn: func(_ context.Context) (string, time.Duration, error) {
			return "", 0, errors.New("IMDS skipped in local Vertex readiness check")
		},
	})
	return resolveVertexProjectAndADCWithProvider(ctx, kubeContext, p)
}

func resolveVertexProjectAndADCWithProvider(ctx context.Context, kubeContext string, p *gcpAuthProvider) (string, bool) {
	if p == nil || p.airgapped {
		return "", false
	}
	proj := ""
	if gkeProj, ok := ExtractGKEProjectFromContext(kubeContext); ok {
		proj = gkeProj
	} else if envProj := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT")); IsValidGCPProjectID(envProj) {
		proj = envProj
	} else if envProj := strings.TrimSpace(os.Getenv("CLOUDSDK_CORE_PROJECT")); IsValidGCPProjectID(envProj) {
		proj = envProj
	} else if gcProj := p.cachedGcloudProject(ctx); IsValidGCPProjectID(gcProj) {
		proj = gcProj
	}
	if !IsValidGCPProjectID(proj) {
		return "", false
	}

	if adcPath := strings.TrimSpace(p.adcPathFn()); adcPath != "" {
		if _, _, err := readAndValidateADCJSON(adcPath); err == nil {
			return proj, true
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", false
		}
	}

	if p.gcloudTokenFn != nil {
		if _, lookErr := exec.LookPath("gcloud"); lookErr == nil {
			gCtx, cancel := context.WithTimeout(ctx, gcpGcloudTokenTimeout)
			tok, err := p.gcloudTokenFn(gCtx)
			cancel()
			if err == nil && strings.TrimSpace(tok) != "" && !hasCRLFNUL(tok) {
				if p.scrubber != nil {
					p.scrubber.RegisterExactSecret(strings.TrimSpace(tok))
				}
				return proj, true
			}
		}
	}
	return "", false
}

func resolveVertexProject(ctx context.Context, profile engine.ModelProfile, p *gcpAuthProvider) (string, error) {
	if explicit := strings.TrimSpace(profile.Project); explicit != "" {
		if !IsValidGCPProjectID(explicit) {
			return "", fmt.Errorf("vertex profile %q has invalid GCP project ID %q", profile.Name, explicit)
		}
		return explicit, nil
	}
	if envProj := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT")); IsValidGCPProjectID(envProj) {
		return envProj, nil
	}
	if envProj := strings.TrimSpace(os.Getenv("CLOUDSDK_CORE_PROJECT")); IsValidGCPProjectID(envProj) {
		return envProj, nil
	}
	if p != nil {
		if gcProj := p.cachedGcloudProject(ctx); IsValidGCPProjectID(gcProj) {
			return gcProj, nil
		}
	}
	return "", fmt.Errorf("vertex profile %q requires a valid GCP project ID (set project in kais.yaml or GOOGLE_CLOUD_PROJECT)", profile.Name)
}

func checkVertexLocalReadiness(p *gcpAuthProvider, profile engine.ModelProfile) (bool, string) {
	if p == nil || p.airgapped {
		return false, "blocked (--airgapped)"
	}
	proj := strings.TrimSpace(profile.Project)
	if proj == "" {
		if envProj := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT")); IsValidGCPProjectID(envProj) {
			proj = envProj
		} else if envProj := strings.TrimSpace(os.Getenv("CLOUDSDK_CORE_PROJECT")); IsValidGCPProjectID(envProj) {
			proj = envProj
		}
	}
	if !IsValidGCPProjectID(proj) {
		return false, "missing GCP project"
	}
	if adcPath := strings.TrimSpace(p.adcPathFn()); adcPath != "" {
		if _, _, err := readAndValidateADCJSON(adcPath); err == nil {
			return true, "ready"
		} else if !errors.Is(err, os.ErrNotExist) {
			return false, "invalid ADC credentials"
		}
	}
	p.mu.Lock()
	cached := p.cachedToken != "" && p.now().Add(gcpTokenRefreshWindow).Before(p.tokenExpiry)
	p.mu.Unlock()
	if cached {
		return true, "ready"
	}
	if p.gcloudTokenFn != nil {
		if _, lookErr := exec.LookPath("gcloud"); lookErr == nil {
			gCtx, cancel := context.WithTimeout(context.Background(), gcpGcloudTokenTimeout)
			tok, err := p.gcloudTokenFn(gCtx)
			cancel()
			if err == nil && strings.TrimSpace(tok) != "" && !hasCRLFNUL(tok) {
				if p.scrubber != nil {
					p.scrubber.RegisterExactSecret(strings.TrimSpace(tok))
				}
				return true, "ready"
			}
		}
	}
	return false, "ADC not configured (run gcloud auth application-default login)"
}

// ExtractGKEProjectFromContext parses the GCP project ID from a standard GKE kube context
// name ("gke_<project>_<location>_<cluster>").
func ExtractGKEProjectFromContext(ctxName string) (string, bool) {
	trimmed := strings.TrimSpace(ctxName)
	if trimmed == "" || hasCRLFNUL(trimmed) {
		return "", false
	}
	m := reGKEContext.FindStringSubmatch(trimmed)
	if len(m) != 2 || !IsValidGCPProjectID(m[1]) {
		return "", false
	}
	return m[1], true
}

// GCPReadinessReport summarizes local-only GCP MCP activation, project resolution, and auth
// readiness for diagnostics (kais doctor #7 mcp-servers). Never contains raw token bytes.
type GCPReadinessReport struct {
	Mode          string
	Active        bool
	SkippedReason string
	Project       string
	ProjectSource string
	AuthReady     bool
	AuthSource    string
	AuthError     string
	Services      []string
}

type gcpTokenCall struct {
	done chan struct{}
	tok  string
	err  error
}

type gcpAuthProvider struct {
	airgapped  bool
	httpClient *http.Client
	scrubber   *redact.Scrubber
	now        func() time.Time

	adcPathFn       func() string
	adcCredsTokenFn func(ctx context.Context, credType gcpADCCredType, raw []byte, client *http.Client) (*gcpOAuthToken, error)
	gcloudTokenFn   func(ctx context.Context) (string, error)
	gcloudProjFn    func(ctx context.Context) (string, error)
	gceTokenFn      func(ctx context.Context) (string, time.Duration, error)

	mu               sync.Mutex
	cachedToken      string
	tokenExpiry      time.Time
	negUntil         time.Time
	negErr           error
	inFlight         *gcpTokenCall
	gcloudProjCached bool
	gcloudProjVal    string
	gcloudProjExp    time.Time
}

type gcpAuthOptions struct {
	airgapped       bool
	httpClient      *http.Client
	scrubber        *redact.Scrubber
	now             func() time.Time
	adcPathFn       func() string
	adcCredsTokenFn func(ctx context.Context, credType gcpADCCredType, raw []byte, client *http.Client) (*gcpOAuthToken, error)
	gcloudTokenFn   func(ctx context.Context) (string, error)
	gcloudProjFn    func(ctx context.Context) (string, error)
	gceTokenFn      func(ctx context.Context) (string, time.Duration, error)
}

func newGCPAuthProvider(opts gcpAuthOptions) *gcpAuthProvider {
	sc := opts.scrubber
	if sc == nil {
		sc = redact.DefaultScrubber()
	}
	nowFn := opts.now
	if nowFn == nil {
		nowFn = time.Now
	}
	p := &gcpAuthProvider{
		airgapped:       opts.airgapped,
		httpClient:      buildGCPAuthHTTPClient(opts.httpClient),
		scrubber:        sc,
		now:             nowFn,
		adcPathFn:       opts.adcPathFn,
		adcCredsTokenFn: opts.adcCredsTokenFn,
		gcloudTokenFn:   opts.gcloudTokenFn,
		gcloudProjFn:    opts.gcloudProjFn,
		gceTokenFn:      opts.gceTokenFn,
	}
	if p.adcPathFn == nil {
		p.adcPathFn = defaultADCFilePath
	}
	if p.adcCredsTokenFn == nil {
		p.adcCredsTokenFn = exchangeValidatedADCToken
	}
	if p.gcloudTokenFn == nil {
		p.gcloudTokenFn = defaultGcloudAccessToken
	}
	if p.gcloudProjFn == nil {
		p.gcloudProjFn = defaultGcloudProject
	}
	if p.gceTokenFn == nil {
		p.gceTokenFn = defaultGCEMetadataToken
	}
	return p
}

// buildGCPAuthHTTPClient creates a hardened no-redirect, dial-guarded HTTP client for
// OAuth2 token exchange so malicious ADC files cannot follow redirects or hit metadata IPs.
func buildGCPAuthHTTPClient(base *http.Client) *http.Client {
	var client http.Client
	if base != nil {
		client = *base
	}
	client.Timeout = 10 * time.Second
	client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
		return errors.New("HTTP redirects are disabled for GCP authentication")
	}
	switch tr := client.Transport.(type) {
	case nil:
		if def, ok := http.DefaultTransport.(*http.Transport); ok {
			cloned := def.Clone()
			cloned.DialContext = wrapMCPDialContext(cloned.DialContext, false)
			client.Transport = cloned
		}
	case *http.Transport:
		cloned := tr.Clone()
		cloned.DialContext = wrapMCPDialContext(cloned.DialContext, false)
		client.Transport = cloned
	default:
		client.Transport = &mcpGuardRoundTripper{base: tr, airgapped: false}
	}
	return &client
}

// ResolveProject resolves whether GCP MCPs are active for (liveCtx, cfg) and returns a
// validated project ID and source. Short-circuits immediately under --airgapped or mode=disabled.
func (p *gcpAuthProvider) ResolveProject(ctx context.Context, liveCtx string, cfg config.GCPMCPConfig) (project string, active bool, source string) {
	mode := normalizeGCPMCPMode(cfg.Mode)
	if p.airgapped || mode == config.GCPMCPModeDisabled {
		return "", false, "disabled"
	}

	if explicit := strings.TrimSpace(cfg.Project); explicit != "" {
		if IsValidGCPProjectID(explicit) {
			return explicit, true, "config"
		}
		return "", false, "invalid-config-project"
	}

	if gkeProj, ok := ExtractGKEProjectFromContext(liveCtx); ok {
		return gkeProj, true, "gke-context"
	}

	// Under mode="auto", non-GKE contexts with no explicit mcp.gcp.project stay silent/inactive
	// regardless of ambient GOOGLE_CLOUD_PROJECT or gcloud defaults.
	if mode != config.GCPMCPModeEnabled {
		return "", false, "non-gke-auto"
	}

	if envProj := strings.TrimSpace(os.Getenv("GOOGLE_CLOUD_PROJECT")); IsValidGCPProjectID(envProj) {
		return envProj, true, "env:GOOGLE_CLOUD_PROJECT"
	}
	if envProj := strings.TrimSpace(os.Getenv("CLOUDSDK_CORE_PROJECT")); IsValidGCPProjectID(envProj) {
		return envProj, true, "env:CLOUDSDK_CORE_PROJECT"
	}

	if proj := p.cachedGcloudProject(ctx); IsValidGCPProjectID(proj) {
		return proj, true, "gcloud"
	}
	return "", true, "missing-project"
}

func (p *gcpAuthProvider) cachedGcloudProject(ctx context.Context) string {
	if p.airgapped || p.gcloudProjFn == nil {
		return ""
	}
	now := p.now()
	p.mu.Lock()
	if p.gcloudProjCached && now.Before(p.gcloudProjExp) {
		val := p.gcloudProjVal
		p.mu.Unlock()
		return val
	}
	p.mu.Unlock()

	callCtx, cancel := context.WithTimeout(ctx, gcpGcloudProjTimeout)
	defer cancel()
	proj, err := p.gcloudProjFn(callCtx)
	proj = strings.TrimSpace(proj)
	if err != nil || !IsValidGCPProjectID(proj) {
		proj = ""
	}
	p.mu.Lock()
	p.gcloudProjCached = true
	p.gcloudProjVal = proj
	p.gcloudProjExp = p.now().Add(gcpGcloudProjCacheTTL)
	p.mu.Unlock()
	return proj
}

// BearerToken returns a valid OAuth2 Bearer token using singleflight coalescing,
// 30s negative failure cooldown, and exact-secret ring registration.
func (p *gcpAuthProvider) BearerToken(ctx context.Context) (string, error) {
	if p == nil || p.airgapped {
		return "", errors.New("GCP authentication disabled in --airgapped mode")
	}

	p.mu.Lock()
	now := p.now()
	if p.cachedToken != "" && now.Add(gcpTokenRefreshWindow).Before(p.tokenExpiry) {
		tok := p.cachedToken
		p.mu.Unlock()
		return tok, nil
	}
	if !p.negUntil.IsZero() && now.Before(p.negUntil) {
		err := p.negErr
		p.mu.Unlock()
		return "", err
	}
	if p.inFlight != nil {
		call := p.inFlight
		p.mu.Unlock()
		select {
		case <-call.done:
			return call.tok, call.err
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	call := &gcpTokenCall{done: make(chan struct{})}
	p.inFlight = call
	p.mu.Unlock()

	acqCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	tok, exp, err := p.acquireToken(acqCtx)
	cancel()

	p.mu.Lock()
	if err == nil && tok != "" {
		if exp.IsZero() {
			exp = p.now().Add(gcpDefaultTokenTTL)
		}
		p.cachedToken = tok
		p.tokenExpiry = exp
		p.negUntil = time.Time{}
		p.negErr = nil
		if p.scrubber != nil {
			p.scrubber.RegisterExactSecret(tok)
		}
		call.tok = tok
	} else {
		if err == nil {
			err = errors.New("GCP authentication returned empty token")
		}
		cleanErr := errors.New(scrubTextFull(redact.SanitizeURLsInText(err.Error()), p.scrubber))
		p.negUntil = p.now().Add(gcpAuthNegCooldown)
		p.negErr = cleanErr
		call.err = cleanErr
	}
	p.inFlight = nil
	close(call.done)
	p.mu.Unlock()

	select {
	case <-ctx.Done():
		if call.err != nil {
			return "", call.err
		}
		return "", ctx.Err()
	default:
		return call.tok, call.err
	}
}

func (p *gcpAuthProvider) acquireToken(ctx context.Context) (string, time.Time, error) {
	if p.airgapped {
		return "", time.Time{}, errors.New("GCP authentication disabled in --airgapped mode")
	}

	var errs []string

	// 1. Local ADC regular non-symlink JSON file validated in-memory before OAuth2 exchange.
	// Fail closed immediately when an existing ADC file fails security validation so a
	// rejected ADC file (symlink, external_account, non-Google universe_domain/token_uri)
	// can NEVER fall through to gcloud or GCE metadata.
	if adcPath := strings.TrimSpace(p.adcPathFn()); adcPath != "" {
		credType, rawJSON, err := readAndValidateADCJSON(adcPath)
		if err != nil {
			if !errors.Is(err, os.ErrNotExist) {
				return "", time.Time{}, fmt.Errorf("adc rejected: %w", err)
			}
		} else {
			tok, tErr := p.adcCredsTokenFn(ctx, credType, rawJSON, p.httpClient)
			if tErr == nil && tok != nil && strings.TrimSpace(tok.Value) != "" && !hasCRLFNUL(tok.Value) {
				val := strings.TrimSpace(tok.Value)
				if p.scrubber != nil {
					p.scrubber.RegisterExactSecret(val)
				}
				return val, tok.Expiry, nil
			}
			if tErr != nil {
				errs = append(errs, "adc token exchange failed: "+tErr.Error())
			}
		}
	}

	// 2. Local gcloud CLI token fallback (no interactive prompt, minimal env, 3s timeout).
	if p.gcloudTokenFn != nil {
		gCtx, gCancel := context.WithTimeout(ctx, gcpGcloudTokenTimeout)
		tok, gErr := p.gcloudTokenFn(gCtx)
		gCancel()
		tok = strings.TrimSpace(tok)
		if gErr == nil && tok != "" && !hasCRLFNUL(tok) {
			if p.scrubber != nil {
				p.scrubber.RegisterExactSecret(tok)
			}
			return tok, p.now().Add(gcpDefaultTokenTTL), nil
		}
		if gErr != nil {
			errs = append(errs, "gcloud: "+gErr.Error())
		}
	}

	// 3. GCE workload metadata fallback (only when GCE_METADATA_HOST is unset and running on GCE Linux).
	if p.gceTokenFn != nil {
		mCtx, mCancel := context.WithTimeout(ctx, 2*time.Second)
		tok, ttl, mErr := p.gceTokenFn(mCtx)
		mCancel()
		tok = strings.TrimSpace(tok)
		if mErr == nil && tok != "" && !hasCRLFNUL(tok) {
			if p.scrubber != nil {
				p.scrubber.RegisterExactSecret(tok)
			}
			if ttl <= 0 {
				ttl = gcpDefaultTokenTTL
			}
			return tok, p.now().Add(ttl), nil
		}
		if mErr != nil {
			errs = append(errs, "gce-metadata: "+mErr.Error())
		}
	}

	if len(errs) == 0 {
		return "", time.Time{}, errors.New("no GCP credentials found (run gcloud auth application-default login)")
	}
	return "", time.Time{}, errors.New("GCP credentials unavailable (" + strings.Join(errs, "; ") + ")")
}

func defaultADCFilePath() string {
	if p := strings.TrimSpace(os.Getenv("GOOGLE_APPLICATION_CREDENTIALS")); p != "" {
		return p
	}
	if cfgDir := strings.TrimSpace(os.Getenv("CLOUDSDK_CONFIG")); cfgDir != "" {
		return filepath.Join(cfgDir, "application_default_credentials.json")
	}
	if xdg := strings.TrimSpace(os.Getenv("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "gcloud", "application_default_credentials.json")
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return ""
	}
	return filepath.Join(home, ".config", "gcloud", "application_default_credentials.json")
}

type adcJSONHeader struct {
	Type           string `json:"type"`
	UniverseDomain string `json:"universe_domain"`
	TokenURI       string `json:"token_uri"`
}

// readAndValidateADCJSON performs a single-read, non-symlink, SameFile-verified read of path
// and validates credential type (authorized_user or service_account only), universe_domain,
// and Google-only token_uri before exchanging credentials.
func readAndValidateADCJSON(path string) (gcpADCCredType, []byte, error) {
	trimmed := strings.TrimSpace(path)
	if trimmed == "" || hasCRLFNUL(trimmed) {
		return "", nil, os.ErrNotExist
	}
	linfo, err := os.Lstat(trimmed)
	if err != nil {
		return "", nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", nil, errors.New("ADC credentials path must not be a symlink")
	}
	if !linfo.Mode().IsRegular() {
		return "", nil, errors.New("ADC credentials path must be a regular file")
	}
	if linfo.Size() > maxADCJSONBytes {
		return "", nil, errors.New("ADC credentials file exceeds 256 KiB limit")
	}

	f, err := os.Open(trimmed) //nolint:gosec // ADC path from GOOGLE_APPLICATION_CREDENTIALS/well-known location, validated as a non-symlink regular file
	if err != nil {
		return "", nil, err
	}
	defer func() { _ = f.Close() }()

	finfo, err := f.Stat()
	if err != nil {
		return "", nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		return "", nil, errors.New("ADC credentials file changed during open")
	}
	raw, err := io.ReadAll(io.LimitReader(f, maxADCJSONBytes+1))
	if err != nil {
		return "", nil, err
	}
	if len(raw) > maxADCJSONBytes {
		return "", nil, errors.New("ADC credentials file exceeds 256 KiB limit")
	}

	credType, err := validateADCJSONBytes(raw)
	if err != nil {
		return "", nil, err
	}
	return credType, raw, nil
}

func validateADCJSONBytes(raw []byte) (gcpADCCredType, error) {
	var hdr adcJSONHeader
	if err := json.Unmarshal(raw, &hdr); err != nil {
		return "", errors.New("ADC credentials JSON is malformed")
	}
	ud := strings.ToLower(strings.TrimSpace(hdr.UniverseDomain))
	if ud != "" && ud != "googleapis.com" {
		return "", fmt.Errorf("unsupported ADC universe_domain %q", hdr.UniverseDomain)
	}

	switch strings.TrimSpace(hdr.Type) {
	case string(gcpCredAuthorizedUser):
		if strings.TrimSpace(hdr.TokenURI) != "" {
			if err := validateGoogleTokenURI(hdr.TokenURI); err != nil {
				return "", err
			}
		}
		return gcpCredAuthorizedUser, nil
	case string(gcpCredServiceAccount):
		if err := validateGoogleTokenURI(hdr.TokenURI); err != nil {
			return "", err
		}
		return gcpCredServiceAccount, nil
	default:
		return "", fmt.Errorf("unsupported ADC credential type %q", hdr.Type)
	}
}

func validateGoogleTokenURI(rawURI string) error {
	trimmed := strings.TrimSpace(rawURI)
	if trimmed == "" || hasCRLFNUL(trimmed) {
		return errors.New("missing or invalid Google token_uri")
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return errors.New("malformed Google token_uri")
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return errors.New("ADC token_uri must use https")
	}
	if u.User != nil {
		return errors.New("ADC token_uri must not embed userinfo")
	}
	host := strings.ToLower(u.Hostname())
	if host != "oauth2.googleapis.com" && host != "sts.googleapis.com" {
		return fmt.Errorf("ADC token_uri host %q is not a permitted Google OAuth endpoint", host)
	}
	return nil
}

// exchangeValidatedADCToken exchanges pre-validated authorized_user or service_account JSON
// using pure Go stdlib crypto/HTTP over the hardened dial-guarded no-redirect client.
func exchangeValidatedADCToken(ctx context.Context, credType gcpADCCredType, raw []byte, client *http.Client) (*gcpOAuthToken, error) {
	if client == nil {
		client = buildGCPAuthHTTPClient(nil)
	}
	switch credType {
	case gcpCredAuthorizedUser:
		var u struct {
			ClientID     string `json:"client_id"`
			ClientSecret string `json:"client_secret"`
			RefreshToken string `json:"refresh_token"`
			TokenURI     string `json:"token_uri"`
		}
		if err := json.Unmarshal(raw, &u); err != nil {
			return nil, errors.New("parse authorized_user ADC JSON")
		}
		if strings.TrimSpace(u.ClientID) == "" || strings.TrimSpace(u.ClientSecret) == "" || strings.TrimSpace(u.RefreshToken) == "" {
			return nil, errors.New("authorized_user ADC missing client_id, client_secret, or refresh_token")
		}
		tokenURI := strings.TrimSpace(u.TokenURI)
		if tokenURI == "" {
			tokenURI = gcpDefaultTokenEndpoint
		}
		if err := validateGoogleTokenURI(tokenURI); err != nil {
			return nil, err
		}
		form := url.Values{
			"grant_type":    {"refresh_token"},
			"client_id":     {u.ClientID},
			"client_secret": {u.ClientSecret},
			"refresh_token": {u.RefreshToken},
		}
		return postGoogleOAuthForm(ctx, client, tokenURI, form)

	case gcpCredServiceAccount:
		var sa struct {
			ClientEmail  string `json:"client_email"`
			PrivateKey   string `json:"private_key"`
			PrivateKeyID string `json:"private_key_id"`
			TokenURI     string `json:"token_uri"`
		}
		if err := json.Unmarshal(raw, &sa); err != nil {
			return nil, errors.New("parse service_account ADC JSON")
		}
		if strings.TrimSpace(sa.ClientEmail) == "" || strings.TrimSpace(sa.PrivateKey) == "" {
			return nil, errors.New("service_account ADC missing client_email or private_key")
		}
		tokenURI := strings.TrimSpace(sa.TokenURI)
		if err := validateGoogleTokenURI(tokenURI); err != nil {
			return nil, err
		}
		assertion, err := signServiceAccountJWT(sa.ClientEmail, sa.PrivateKey, sa.PrivateKeyID, tokenURI, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		form := url.Values{
			"grant_type": {"urn:ietf:params:oauth:grant-type:jwt-bearer"},
			"assertion":  {assertion},
		}
		return postGoogleOAuthForm(ctx, client, tokenURI, form)

	default:
		return nil, fmt.Errorf("unsupported ADC credential type %q", credType)
	}
}

func signServiceAccountJWT(email, pemKey, keyID, audience string, now time.Time) (string, error) {
	block, _ := pem.Decode([]byte(pemKey))
	if block == nil {
		return "", errors.New("service_account private_key is not valid PEM")
	}
	var rsaKey *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rk, ok := k.(*rsa.PrivateKey)
		if !ok {
			return "", errors.New("service_account private_key is not an RSA key")
		}
		rsaKey = rk
	} else if rk, err2 := x509.ParsePKCS1PrivateKey(block.Bytes); err2 == nil {
		rsaKey = rk
	} else {
		return "", errors.New("failed to parse service_account RSA private key")
	}

	hdrMap := map[string]string{"alg": "RS256", "typ": "JWT"}
	if strings.TrimSpace(keyID) != "" {
		hdrMap["kid"] = strings.TrimSpace(keyID)
	}
	hdrJSON, err := json.Marshal(hdrMap)
	if err != nil {
		return "", err
	}
	claimsJSON, err := json.Marshal(map[string]any{
		"iss":   email,
		"scope": gcpCloudPlatformScope,
		"aud":   audience,
		"iat":   now.Unix(),
		"exp":   now.Add(time.Hour).Unix(),
	})
	if err != nil {
		return "", err
	}

	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(claimsJSON)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, sum[:])
	if err != nil {
		return "", fmt.Errorf("sign service_account JWT: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

func postGoogleOAuthForm(ctx context.Context, client *http.Client, tokenURI string, form url.Values) (*gcpOAuthToken, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("google OAuth2 token endpoint HTTP %d", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, errors.New("decode Google OAuth2 token response")
	}
	tok := strings.TrimSpace(out.AccessToken)
	if tok == "" || hasCRLFNUL(tok) {
		return nil, errors.New("google OAuth2 endpoint returned empty or invalid access_token")
	}
	ttl := time.Duration(out.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = gcpDefaultTokenTTL
	}
	return &gcpOAuthToken{Value: tok, Expiry: time.Now().Add(ttl)}, nil
}

func buildMinimalGcloudEnv() []string {
	// Intentionally omit GOOGLE_APPLICATION_CREDENTIALS so fallback gcloud calls
	// never parse an unvalidated or rejected ADC file outside readAndValidateADCJSON.
	keys := []string{
		"PATH", "HOME", "USER", "TMPDIR", "LANG", "LC_ALL", "TZ",
		"XDG_CONFIG_HOME", "CLOUDSDK_CONFIG",
	}
	env := make([]string, 0, len(keys)+2)
	for _, k := range keys {
		if v, ok := os.LookupEnv(k); ok && !hasCRLFNUL(v) {
			env = append(env, k+"="+v)
		}
	}
	env = append(env, "NO_COLOR=1", "TERM=dumb")
	return env
}

func runGcloudMinimal(ctx context.Context, args ...string) (string, error) {
	binPath, err := exec.LookPath("gcloud")
	if err != nil {
		return "", errors.New("gcloud binary not found on PATH")
	}
	cmd := exec.CommandContext(ctx, binPath, args...) //nolint:gosec // gcloud resolved via exec.LookPath with fixed, allowlisted args
	cmd.Stdin = nil
	cmd.Dir = os.TempDir()
	cmd.Env = buildMinimalGcloudEnv()
	configureStdioProcAttr(cmd)
	cmd.Cancel = func() error {
		if cmd.Process != nil {
			_ = signalStdioProcessGroup(cmd.Process.Pid, true)
		}
		return nil
	}
	cmd.WaitDelay = 500 * time.Millisecond

	var stdout, stderr bytes.Buffer
	cmd.Stdout = &cappedBuffer{buf: &stdout, limit: 8192}
	cmd.Stderr = &cappedBuffer{buf: &stderr, limit: 4096}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	return strings.TrimSpace(stdout.String()), nil
}

func defaultGcloudAccessToken(ctx context.Context) (string, error) {
	if tok, err := runGcloudMinimal(ctx, "auth", "application-default", "print-access-token", "--quiet"); err == nil && tok != "" && !hasCRLFNUL(tok) {
		return tok, nil
	}
	tok, err := runGcloudMinimal(ctx, "auth", "print-access-token", "--quiet")
	if err != nil {
		return "", err
	}
	if tok == "" || hasCRLFNUL(tok) {
		return "", errors.New("gcloud returned empty or invalid access token")
	}
	return tok, nil
}

func defaultGcloudProject(ctx context.Context) (string, error) {
	return runGcloudMinimal(ctx, "config", "get-value", "core/project", "--quiet")
}

func isRunningOnGCELinux() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	raw, err := os.ReadFile("/sys/class/dmi/id/product_name")
	if err != nil {
		return false
	}
	name := strings.TrimSpace(string(raw))
	return strings.Contains(name, "Google")
}

func defaultGCEMetadataToken(ctx context.Context) (string, time.Duration, error) {
	if strings.TrimSpace(os.Getenv("GCE_METADATA_HOST")) != "" {
		return "", 0, errors.New("GCE_METADATA_HOST override ignored")
	}
	if !isRunningOnGCELinux() {
		return "", 0, errors.New("not running on GCE")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://169.254.169.254/computeMetadata/v1/instance/service-accounts/default/token", nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	client := &http.Client{
		Timeout: 2 * time.Second,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return errors.New("redirects disabled for GCE metadata")
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK || !strings.EqualFold(strings.TrimSpace(resp.Header.Get("Metadata-Flavor")), "Google") {
		return "", 0, fmt.Errorf("GCE metadata HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxTokenResponseBytes))
	if err != nil {
		return "", 0, err
	}
	var res struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", 0, errors.New("parse GCE metadata token response")
	}
	tok := strings.TrimSpace(res.AccessToken)
	if tok == "" || hasCRLFNUL(tok) {
		return "", 0, errors.New("empty GCE metadata token")
	}
	ttl := time.Duration(res.ExpiresIn) * time.Second
	if ttl <= 0 {
		ttl = gcpDefaultTokenTTL
	}
	return tok, ttl, nil
}

func normalizeGCPMCPMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case config.GCPMCPModeEnabled:
		return config.GCPMCPModeEnabled
	case config.GCPMCPModeDisabled:
		return config.GCPMCPModeDisabled
	default:
		return config.GCPMCPModeAuto
	}
}

func normalizeGCPMCPServices(services []string) []string {
	if len(services) == 0 {
		return config.DefaultGCPMCPServices()
	}
	out := make([]string, 0, len(services))
	seen := make(map[string]struct{}, len(services))
	for _, s := range services {
		trimmed := strings.TrimSpace(s)
		switch trimmed {
		case "gke", "monitoring", "logging", "compute":
			if _, dup := seen[trimmed]; !dup {
				seen[trimmed] = struct{}{}
				out = append(out, trimmed)
			}
		}
	}
	return out
}

// CheckGCPMCPReadiness performs a strictly local-only readiness check (zero live HTTP dials,
// zero IMDS probes) for kais doctor check #7 (mcp-servers). Any acquired local token is
// immediately registered into scrubber's exact-secret ring and never returned in the report.
func CheckGCPMCPReadiness(ctx context.Context, liveCtx string, cfg config.GCPMCPConfig, airgapped bool, scrubber *redact.Scrubber) GCPReadinessReport {
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	mode := normalizeGCPMCPMode(cfg.Mode)
	rep := GCPReadinessReport{
		Mode:     mode,
		Services: normalizeGCPMCPServices(cfg.Services),
	}
	if airgapped {
		rep.SkippedReason = "disabled by --airgapped"
		return rep
	}
	if mode == config.GCPMCPModeDisabled {
		rep.SkippedReason = "disabled in config (mcp.gcp.mode=disabled)"
		return rep
	}

	authProv := newGCPAuthProvider(gcpAuthOptions{
		airgapped: airgapped,
		scrubber:  scrubber,
		gceTokenFn: func(_ context.Context) (string, time.Duration, error) {
			return "", 0, errors.New("IMDS skipped in local doctor check")
		},
	})
	proj, active, src := authProv.ResolveProject(ctx, liveCtx, cfg)
	rep.Active = active
	rep.Project = proj
	rep.ProjectSource = src
	if !active {
		rep.SkippedReason = "non-GKE context under mcp.gcp.mode=auto"
		return rep
	}

	if adcPath := strings.TrimSpace(authProv.adcPathFn()); adcPath != "" {
		if credType, _, err := readAndValidateADCJSON(adcPath); err == nil {
			rep.AuthReady = true
			rep.AuthSource = "adc:" + string(credType)
			return rep
		} else if !errors.Is(err, os.ErrNotExist) {
			// Fail closed immediately on rejected ADC files; never invoke gcloud fallback.
			rep.AuthError = scrubTextFull(err.Error(), scrubber)
			return rep
		}
	}

	if _, lookErr := exec.LookPath("gcloud"); lookErr == nil {
		gCtx, cancel := context.WithTimeout(ctx, gcpGcloudTokenTimeout)
		tok, err := authProv.gcloudTokenFn(gCtx)
		cancel()
		if err == nil && strings.TrimSpace(tok) != "" && !hasCRLFNUL(tok) {
			scrubber.RegisterExactSecret(strings.TrimSpace(tok))
			rep.AuthReady = true
			rep.AuthSource = "gcloud"
			rep.AuthError = ""
			return rep
		}
		if err != nil {
			clean := scrubTextFull(redact.SanitizeURLsInText(err.Error()), scrubber)
			if rep.AuthError == "" {
				rep.AuthError = clean
			}
		}
	}

	if rep.AuthError == "" {
		rep.AuthError = "no local ADC file or active gcloud credentials found"
	}
	return rep
}

type cappedBuffer struct {
	buf       *bytes.Buffer
	limit     int
	truncated bool
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	if c.limit <= 0 {
		c.truncated = true
		return len(p), nil
	}
	rem := c.limit - c.buf.Len()
	if rem <= 0 {
		c.truncated = true
		return len(p), nil
	}
	if len(p) > rem {
		_, _ = c.buf.Write(p[:rem])
		c.truncated = true
		return len(p), nil
	}
	_, _ = c.buf.Write(p)
	return len(p), nil
}
