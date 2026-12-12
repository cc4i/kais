package config

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
)

const (
	maxCredentialsFileBytes = 64 * 1024
	credentialsHeader       = "# kais credential store (0600, pure-Go, never committed or synced to kais.yaml)\n" //nolint:gosec // file header comment, not a credential
)

var (
	reValidEnvVarName   = regexp.MustCompile(`^[A-Z_][A-Z0-9_]*$`)
	reValidProfileKey   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/+-]{0,63}$`)
	reValidGCPProjectID = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
)

// IsValidGCPProjectID reports whether project matches the canonical GCP project ID format.
func IsValidGCPProjectID(project string) bool {
	return reValidGCPProjectID.MatchString(strings.TrimSpace(project))
}

// DetectAPIKeyProvider infers the provider, env var name, default model, and baseURL from
// a pasted API key prefix (sk-ant-, AIza, or sk-).
func DetectAPIKeyProvider(apiKey string) (provider, apiKeyEnv, defaultModel, baseURL string, ok bool) {
	trimmed := strings.TrimSpace(apiKey)
	switch {
	case strings.HasPrefix(trimmed, "sk-ant-"):
		return engine.ProviderAnthropic, "ANTHROPIC_API_KEY", DefaultAutoAnthropicModel, "", true
	case strings.HasPrefix(trimmed, "AIza"):
		return engine.ProviderGemini, "GEMINI_API_KEY", DefaultAutoGeminiModel, "", true
	case strings.HasPrefix(trimmed, "sk-"):
		return engine.ProviderOpenAICompat, "OPENAI_API_KEY", DefaultAutoOpenAIModel, DefaultOpenAIBaseURL, true
	default:
		return "", "", "", "", false
	}
}

// LoadCredentials reads <configDir>/credentials.yaml with strict symlink and 0700/0600 checks.
// Missing credentials.yaml returns an empty map and nil error; symlinks, permissive modes,
// malformed YAML, invalid env-var keys, or non-string YAML nodes fail closed.
func LoadCredentials(configDir string) (map[string]string, error) {
	resolved := strings.TrimSpace(configDir)
	if resolved == "" {
		resolved = DefaultConfigDir()
	}
	if resolved == "" {
		return nil, errors.New("cannot resolve kais configuration directory")
	}
	resolved = filepath.Clean(resolved)

	dirInfo, err := os.Lstat(resolved)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect credentials directory %s: %w", resolved, err)
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, fmt.Errorf("refusing to read credentials from symlink or non-directory %s", resolved)
	}

	target := filepath.Join(resolved, CredentialsFileName)
	fileInfo, err := os.Lstat(target)
	if errors.Is(err, os.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("inspect %s: %w", target, err)
	}
	if runtime.GOOS != "windows" && dirInfo.Mode().Perm()&0o022 != 0 {
		return nil, fmt.Errorf("credentials directory %s has group/world writable mode %#o (require 0700 or non-writable)", resolved, dirInfo.Mode().Perm())
	}
	if fileInfo.Mode()&os.ModeSymlink != 0 || !fileInfo.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing to read symlink or non-regular credentials file %s", target)
	}
	if runtime.GOOS != "windows" && fileInfo.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("credentials file %s has permissive mode %#o (require 0600 or stricter)", target, fileInfo.Mode().Perm())
	}
	if fileInfo.Size() > maxCredentialsFileBytes {
		return nil, fmt.Errorf("credentials file %s exceeds %d byte limit", target, maxCredentialsFileBytes)
	}

	data, err := os.ReadFile(target) //nolint:gosec // target validated locally via os.Lstat
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", target, err)
	}
	return parseCredentialsYAML(data)
}

func parseCredentialsYAML(data []byte) (map[string]string, error) {
	if len(strings.TrimSpace(string(data))) == 0 {
		return map[string]string{}, nil
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("parse credentials.yaml: %w", err)
	}
	if doc.Kind == 0 || len(doc.Content) == 0 {
		return map[string]string{}, nil
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return map[string]string{}, nil
	}
	if root.Kind != yaml.MappingNode {
		return nil, errors.New("credentials.yaml must be a YAML mapping of ENV_VAR: string")
	}
	out := make(map[string]string, len(root.Content)/2)
	for i := 0; i+1 < len(root.Content); i += 2 {
		kNode := root.Content[i]
		vNode := root.Content[i+1]
		if kNode.Kind != yaml.ScalarNode || kNode.Tag != "!!str" || !reValidEnvVarName.MatchString(kNode.Value) {
			return nil, fmt.Errorf("credentials.yaml invalid env var key %q", kNode.Value)
		}
		if vNode.Kind != yaml.ScalarNode || vNode.Tag != "!!str" {
			return nil, fmt.Errorf("credentials.yaml value for %q must be a string", kNode.Value)
		}
		if containsCRLFNUL(vNode.Value) {
			return nil, fmt.Errorf("credentials.yaml value for %q contains control characters", kNode.Value)
		}
		if trimmed := strings.TrimSpace(vNode.Value); trimmed != "" {
			out[kNode.Value] = trimmed
		}
	}
	return out, nil
}

// SaveCredentials atomically merges updates into <configDir>/credentials.yaml under 0700/0600
// permissions, rejecting symlinks and wide group/other permissions. Empty values delete keys.
func SaveCredentials(configDir string, updates map[string]string) error {
	for k, v := range updates {
		if !reValidEnvVarName.MatchString(k) {
			return fmt.Errorf("invalid credential env var name %q", k)
		}
		if containsCRLFNUL(v) {
			return fmt.Errorf("credential value for %q must not contain CR, LF, or NUL", k)
		}
	}

	resolved, err := ensureSecureConfigDir(configDir, true)
	if err != nil {
		return err
	}

	existing, err := LoadCredentials(resolved)
	if err != nil {
		return err
	}
	merged := make(map[string]string, len(existing)+len(updates))
	maps.Copy(merged, existing)
	for k, v := range updates {
		if trimmed := strings.TrimSpace(v); trimmed == "" {
			delete(merged, k)
		} else {
			merged[k] = trimmed
		}
	}

	var body []byte
	if len(merged) == 0 {
		body = []byte("{}\n")
	} else {
		body, err = yaml.Marshal(merged)
		if err != nil {
			return fmt.Errorf("marshal credentials.yaml: %w", err)
		}
	}
	payload := append([]byte(credentialsHeader), body...)
	if len(payload) > maxCredentialsFileBytes {
		return fmt.Errorf("credentials.yaml exceeds %d byte limit", maxCredentialsFileBytes)
	}

	target := filepath.Join(resolved, CredentialsFileName)
	return writeFileAtomicSecure(resolved, target, ".credentials.yaml.tmp-*", payload)
}

// UpsertProfile inserts or updates a secret-free ModelProfile inside <configDir>/kais.yaml,
// validates the resulting config against kais.v1alpha1.json, and writes it atomically (0600).
func UpsertProfile(configDir string, profile engine.ModelProfile, setDefault bool) error {
	name := strings.TrimSpace(profile.Name)
	if name == "" || !reValidProfileKey.MatchString(name) {
		return fmt.Errorf("invalid profile name %q", profile.Name)
	}
	if !engine.ValidProvider(profile.Provider) {
		return fmt.Errorf("unsupported AI provider %q", profile.Provider)
	}
	model := strings.TrimSpace(profile.Model)
	if model == "" || containsCRLFNUL(model) {
		return errors.New("profile model must not be empty")
	}
	apiKeyEnv := strings.TrimSpace(profile.APIKeyEnv)
	if apiKeyEnv != "" && !reValidEnvVarName.MatchString(apiKeyEnv) {
		return fmt.Errorf("invalid apiKeyEnv %q (expected ENV_VAR name, never a raw secret)", profile.APIKeyEnv)
	}
	baseURL := strings.TrimSpace(profile.BaseURL)
	if containsCRLFNUL(baseURL) {
		return errors.New("profile baseURL must not contain control characters")
	}
	project := strings.TrimSpace(profile.Project)
	location := strings.TrimSpace(profile.Location)
	if profile.Provider == engine.ProviderVertex && location == "" {
		location = DefaultAutoVertexLocation
	}

	resolved, err := ensureSecureConfigDir(configDir, false)
	if err != nil {
		return err
	}

	target := filepath.Join(resolved, "kais.yaml")
	var doc map[string]any
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to overwrite symlink or non-regular file %s", target)
		}
		rawBytes, readErr := os.ReadFile(target) //nolint:gosec // target validated locally via os.Lstat
		if readErr != nil {
			return fmt.Errorf("read %s: %w", target, readErr)
		}
		var parsed any
		if yamlErr := yaml.Unmarshal(rawBytes, &parsed); yamlErr != nil {
			return fmt.Errorf("parse %s: %w", target, yamlErr)
		}
		if norm, ok := normalizeForJSONSchema(parsed).(map[string]any); ok && norm != nil {
			doc = norm
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", target, err)
	}

	if doc == nil {
		doc = map[string]any{
			"apiVersion": APIVersionV1Alpha1,
			"policy": map[string]any{
				"defaultMode": string(engine.PolicyObserve),
			},
			"redaction": map[string]any{
				"mode": string(engine.RedactionSafeProjection),
			},
		}
	}
	if _, ok := doc["apiVersion"]; !ok {
		doc["apiVersion"] = APIVersionV1Alpha1
	}

	aiMap, _ := doc["ai"].(map[string]any)
	if aiMap == nil {
		aiMap = map[string]any{}
	}
	profilesMap, _ := aiMap["profiles"].(map[string]any)
	if profilesMap == nil {
		profilesMap = map[string]any{}
	}

	entry := map[string]any{
		"provider": profile.Provider,
		"model":    model,
	}
	if baseURL != "" {
		entry["baseURL"] = baseURL
	}
	if apiKeyEnv != "" {
		entry["apiKeyEnv"] = apiKeyEnv
	}
	if project != "" {
		entry["project"] = project
	}
	if location != "" {
		entry["location"] = location
	}
	if fb := strings.TrimSpace(profile.FallbackProfile); fb != "" {
		entry["fallbackProfile"] = fb
	}
	profilesMap[name] = entry
	aiMap["profiles"] = profilesMap

	if setDefault {
		if profile.Provider == engine.ProviderGeminiDecision {
			aiMap["system1Profile"] = name
		} else {
			aiMap["defaultProfile"] = name
			aiMap["system2Profile"] = name
		}
	}
	doc["ai"] = aiMap

	encoded, err := yaml.Marshal(doc)
	if err != nil {
		return fmt.Errorf("marshal kais.yaml: %w", err)
	}
	if err := parseAndValidateYAML(encoded, defaultConfig()); err != nil {
		return err
	}

	return writeFileAtomicSecure(resolved, target, ".kais.yaml.tmp-*", encoded)
}

func ensureSecureConfigDir(configDir string, enforceMode bool) (string, error) {
	resolved := strings.TrimSpace(configDir)
	if resolved == "" {
		resolved = DefaultConfigDir()
	}
	if resolved == "" {
		return "", errors.New("cannot resolve kais configuration directory")
	}
	resolved = filepath.Clean(resolved)

	if info, err := os.Lstat(resolved); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return "", fmt.Errorf("refusing to write into symlink or non-directory path %s", resolved)
		}
		if enforceMode && runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0 {
			return "", fmt.Errorf("credentials directory %s has group/world writable mode %#o (require 0700 or non-writable)", resolved, info.Mode().Perm())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect config directory %s: %w", resolved, err)
	}

	if err := os.MkdirAll(resolved, 0o700); err != nil {
		return "", fmt.Errorf("create config directory %s: %w", resolved, err)
	}
	info, err := os.Lstat(resolved)
	if err != nil {
		return "", fmt.Errorf("verify config directory %s: %w", resolved, err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return "", fmt.Errorf("refusing to write into symlink or non-directory path %s", resolved)
	}
	if enforceMode && runtime.GOOS != "windows" && info.Mode().Perm()&0o022 != 0 {
		return "", fmt.Errorf("credentials directory %s has group/world writable mode %#o (require 0700 or non-writable)", resolved, info.Mode().Perm())
	}
	return resolved, nil
}

func writeFileAtomicSecure(dir, target, tempPattern string, data []byte) error {
	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("refusing to overwrite symlink or non-regular file %s", target)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", target, err)
	}

	tmp, err := os.CreateTemp(dir, tempPattern)
	if err != nil {
		return fmt.Errorf("create temp file in %s: %w", dir, err)
	}
	tmpPath := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
	}
	if err := tmp.Chmod(0o600); err != nil {
		cleanup()
		return fmt.Errorf("chmod temp file: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return fmt.Errorf("write temp file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("close temp file: %w", err)
	}

	if info, err := os.Lstat(target); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			_ = os.Remove(tmpPath)
			return fmt.Errorf("refusing to overwrite symlink or non-regular file %s", target)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("re-verify %s: %w", target, err)
	}

	if err := os.Rename(tmpPath, target); err != nil {
		_ = os.Remove(tmpPath)
		return fmt.Errorf("replace %s: %w", target, err)
	}
	return nil
}
