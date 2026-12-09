package agent

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"google.golang.org/adk/v2/tool/skilltoolset"
	"google.golang.org/adk/v2/tool/skilltoolset/skill"

	"github.com/cc4i/kais/kaiscore/pkg/engine"
	"github.com/cc4i/kais/kaiscore/pkg/redact"
	"github.com/cc4i/kais/kaiscore/skills"
)

const (
	maxSkillFileBytes = 256 * 1024

	kopilotSkillSystemInstruction = `You have access to specialized Kubernetes SRE and cloud SKILL.md runbooks via list_skills, load_skill, and load_skill_resource.
- Invoke load_skill only AFTER the user's symptom, workload, or technical task is clear. If a request is ambiguous or open-ended (such as "help me troubleshoot"), ask concise clarifying questions first instead of loading runbooks or running cluster scans.
- Execute runbook steps strictly through your declared read-only diagnostic, MCP, and policy-gated Kopilot tools (for example get_resource, get_pod_logs, list_resources, get_workload_perf, get_cluster_health, get_blast_radius, run_upgrade_check, get_dataplane_signals, get_network_flows, get_accelerator_signals, active GCP/user MCP connectors, propose_resource_patch / apply_resource_patch, or policy-gated run_local_command for allowlisted local CLIs). Never assume unrestricted shell execution.`
)

// SkillsOptions configures optional skill bundles merged into Kopilot's ADK-Go v2 SkillToolset.
type SkillsOptions struct {
	UserSkillsDir      string
	EnableDevKnowledge bool
	Scrubber           *redact.Scrubber
}

// NewSkillsToolset builds an ADK-Go v2 SkillToolset combining the 8 embedded
// built-in SRE SKILL.md runbooks with optional user/org skills under userSkillsDir.
func NewSkillsToolset(ctx context.Context, userSkillsDir string) (*skilltoolset.SkillToolset, []string, error) {
	return NewSkillsToolsetWithOptions(ctx, SkillsOptions{UserSkillsDir: userSkillsDir})
}

// NewSkillsToolsetWithOptions builds an ADK-Go v2 SkillToolset with the 8 core SRE runbooks,
// optional Developer Knowledge skill bundle (when EnableDevKnowledge is true), and optional user skills.
func NewSkillsToolsetWithOptions(ctx context.Context, opts SkillsOptions) (*skilltoolset.SkillToolset, []string, error) {
	ts, infos, _, err := NewSkillsToolsetWithReport(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	names := make([]string, 0, len(infos))
	for _, info := range infos {
		names = append(names, info.Name)
	}
	return ts, names, nil
}

// NewSkillsToolsetWithReport builds a fault-tolerant ADK-Go v2 SkillToolset using safeSkillSource,
// returning deterministic SkillInfo metadata and scrubbed startup warnings for skipped user skills.
func NewSkillsToolsetWithReport(ctx context.Context, opts SkillsOptions) (*skilltoolset.SkillToolset, []engine.SkillInfo, []string, error) {
	scrubber := opts.Scrubber
	if scrubber == nil {
		scrubber = redact.DefaultScrubber()
	}
	src := newSafeSkillSource(opts, scrubber)
	ts, err := skilltoolset.New(ctx, skilltoolset.Config{
		Source:            src,
		Name:              "kais-sre-skills",
		SystemInstruction: kopilotSkillSystemInstruction,
	})
	if err != nil {
		return nil, nil, nil, err
	}
	return ts, src.ListSkills(), src.Warnings(), nil
}

// InspectUserSkills inspects user SKILL.md runbooks under dir using the confined os.Root
// safe skill loader, returning sorted SkillInfo metadata and scrubbed warnings.
func InspectUserSkills(dir string) ([]engine.SkillInfo, []string) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return nil, nil
	}
	s := &safeSkillSource{
		entries:  make(map[string]loadedSkill),
		scrubber: redact.DefaultScrubber(),
	}
	s.loadUserDir(trimmed)
	s.order = make([]string, 0, len(s.entries))
	for name := range s.entries {
		s.order = append(s.order, name)
	}
	sort.Strings(s.order)
	return s.ListSkills(), s.Warnings()
}

type loadedSkill struct {
	info         engine.SkillInfo
	frontmatter  *skill.Frontmatter
	instructions string
	embedFS      fs.FS
	userBaseDir  string
	dirName      string
}

type safeSkillSource struct {
	mu       sync.RWMutex
	entries  map[string]loadedSkill
	order    []string
	warnings []string
	scrubber *redact.Scrubber
}

func newSafeSkillSource(opts SkillsOptions, scrubber *redact.Scrubber) *safeSkillSource {
	s := &safeSkillSource{
		entries:  make(map[string]loadedSkill),
		scrubber: scrubber,
	}
	s.loadEmbedded(skills.BuiltinFS, "builtin")
	if opts.EnableDevKnowledge {
		s.loadEmbedded(skills.DevKnowledgeFS, "devknowledge")
	}
	if dir := strings.TrimSpace(opts.UserSkillsDir); dir != "" {
		s.loadUserDir(dir)
	}

	s.order = make([]string, 0, len(s.entries))
	for name := range s.entries {
		s.order = append(s.order, name)
	}
	sort.Strings(s.order)
	return s
}

func (s *safeSkillSource) ListSkills() []engine.SkillInfo {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]engine.SkillInfo, 0, len(s.order))
	for _, name := range s.order {
		out = append(out, s.entries[name].info)
	}
	return out
}

func (s *safeSkillSource) Warnings() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.warnings) == 0 {
		return nil
	}
	out := make([]string, len(s.warnings))
	copy(out, s.warnings)
	return out
}

func (s *safeSkillSource) loadEmbedded(fsys fs.FS, sourceLabel string) {
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		dirName := entry.Name()
		raw, rErr := fs.ReadFile(fsys, path.Join(dirName, "SKILL.md"))
		if rErr != nil {
			continue
		}
		fm, body, pErr := skill.ParseBytes(raw)
		if pErr != nil || fm == nil || skill.Validate(fm) != nil {
			continue
		}
		s.entries[fm.Name] = loadedSkill{
			info: engine.SkillInfo{
				Name:        fm.Name,
				Description: fm.Description,
				Source:      sourceLabel,
			},
			frontmatter:  fm,
			instructions: body,
			embedFS:      fsys,
			dirName:      dirName,
		}
	}
}

func (s *safeSkillSource) addWarning(dirName, reason string) {
	safeDir := scrubTextFull(strings.TrimSpace(dirName), s.scrubber)
	safeReason := scrubTextFull(strings.TrimSpace(reason), s.scrubber)
	s.warnings = append(s.warnings, fmt.Sprintf("skipped user skill %q: %s", safeDir, safeReason))
}

func (s *safeSkillSource) loadUserDir(userDir string) {
	info, err := os.Stat(userDir)
	if err != nil || !info.IsDir() {
		return
	}
	dirEntries, err := os.ReadDir(userDir)
	if err != nil || len(dirEntries) == 0 {
		return
	}
	baseRoot, err := os.OpenRoot(userDir)
	if err != nil {
		s.addWarning(filepath.Base(userDir), "cannot open user skills directory")
		return
	}
	defer func() { _ = baseRoot.Close() }()

	for _, de := range dirEntries {
		dirName := de.Name()
		if strings.HasPrefix(dirName, ".") {
			continue
		}
		lst, lErr := baseRoot.Lstat(dirName)
		if lErr != nil {
			s.addWarning(dirName, "cannot stat skill entry")
			continue
		}
		if lst.Mode()&os.ModeSymlink != 0 {
			s.addWarning(dirName, "symlinked skill directory rejected")
			continue
		}
		if !lst.IsDir() {
			continue
		}
		s.loadSingleUserSkill(baseRoot, userDir, dirName)
	}
}

func (s *safeSkillSource) loadSingleUserSkill(baseRoot *os.Root, userDir, dirName string) {
	skillRoot, err := baseRoot.OpenRoot(dirName)
	if err != nil {
		s.addWarning(dirName, "cannot open skill directory")
		return
	}
	defer func() { _ = skillRoot.Close() }()

	st, err := skillRoot.Lstat("SKILL.md")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return
		}
		s.addWarning(dirName, "cannot stat SKILL.md")
		return
	}
	if st.Mode()&os.ModeSymlink != 0 {
		s.addWarning(dirName, "symlinked SKILL.md rejected")
		return
	}
	if st.Size() > maxSkillFileBytes {
		s.addWarning(dirName, "SKILL.md exceeds 256 KiB limit")
		return
	}
	f, err := skillRoot.Open("SKILL.md")
	if err != nil {
		s.addWarning(dirName, "cannot read SKILL.md")
		return
	}
	raw, readErr := io.ReadAll(io.LimitReader(f, maxSkillFileBytes+1))
	_ = f.Close()
	if readErr != nil {
		s.addWarning(dirName, "failed reading SKILL.md")
		return
	}
	if len(raw) > maxSkillFileBytes {
		s.addWarning(dirName, "SKILL.md exceeds 256 KiB limit")
		return
	}
	rawStr := string(raw)
	if s.scrubber.HasUnredactedSecret(rawStr) || scrubTextFull(rawStr, s.scrubber) != rawStr {
		s.addWarning(dirName, "unredacted secret detected in SKILL.md")
		return
	}
	fm, body, err := skill.ParseBytes(raw)
	if err != nil || fm == nil {
		s.addWarning(dirName, "malformed YAML frontmatter")
		return
	}
	if err := skill.Validate(fm); err != nil {
		s.addWarning(dirName, "invalid skill frontmatter")
		return
	}
	if fm.Name != dirName {
		s.addWarning(dirName, fmt.Sprintf("frontmatter name %q does not match directory name", fm.Name))
		return
	}

	sourceLabel := "user"
	overrides := false
	if prev, existed := s.entries[fm.Name]; existed {
		sourceLabel = fmt.Sprintf("user (overrides %s)", prev.info.Source)
		overrides = true
	}
	s.entries[fm.Name] = loadedSkill{
		info: engine.SkillInfo{
			Name:        fm.Name,
			Description: fm.Description,
			Source:      sourceLabel,
			Overrides:   overrides,
		},
		frontmatter:  fm,
		instructions: body,
		userBaseDir:  userDir,
		dirName:      dirName,
	}
}

// ListFrontmatters returns validated frontmatters sorted deterministically by skill name.
func (s *safeSkillSource) ListFrontmatters(_ context.Context) ([]*skill.Frontmatter, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	out := make([]*skill.Frontmatter, 0, len(s.order))
	for _, name := range s.order {
		fm := *s.entries[name].frontmatter
		out = append(out, &fm)
	}
	return out, nil
}

// LoadFrontmatter returns the validated frontmatter for one skill.
func (s *safeSkillSource) LoadFrontmatter(_ context.Context, name string) (*skill.Frontmatter, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.entries[name]
	if !ok {
		return nil, skill.ErrSkillNotFound
	}
	fm := *entry.frontmatter
	return &fm, nil
}

// LoadInstructions returns the validated instruction markdown body for one skill.
func (s *safeSkillSource) LoadInstructions(_ context.Context, name string) (string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	entry, ok := s.entries[name]
	if !ok {
		return "", skill.ErrSkillNotFound
	}
	return entry.instructions, nil
}

func validateAllowedSkillSubpath(rel string, allowExactRoot bool) (string, error) {
	if strings.TrimSpace(rel) == "" || strings.Contains(rel, `\`) || strings.HasPrefix(rel, "/") {
		return "", skill.ErrInvalidResourcePath
	}
	for _, seg := range strings.Split(rel, "/") {
		if seg == ".." || seg == "." || seg == "" {
			return "", skill.ErrInvalidResourcePath
		}
	}
	cleaned := path.Clean(rel)
	if cleaned == "." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "..") {
		return "", skill.ErrInvalidResourcePath
	}
	if allowExactRoot && (cleaned == "references" || cleaned == "assets") {
		return cleaned, nil
	}
	if strings.HasPrefix(cleaned, "references/") || strings.HasPrefix(cleaned, "assets/") {
		return cleaned, nil
	}
	return "", skill.ErrInvalidResourcePath
}

// ListResources returns relative resource paths restricted strictly to references/ and assets/.
func (s *safeSkillSource) ListResources(_ context.Context, name, subpath string) ([]string, error) {
	s.mu.RLock()
	entry, ok := s.entries[name]
	s.mu.RUnlock()
	if !ok {
		return nil, skill.ErrSkillNotFound
	}
	cleanSub, err := validateAllowedSkillSubpath(subpath, true)
	if err != nil {
		return nil, err
	}
	if entry.embedFS != nil {
		root := path.Join(entry.dirName, cleanSub)
		var out []string
		err := fs.WalkDir(entry.embedFS, root, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				if errors.Is(wErr, fs.ErrNotExist) {
					return nil
				}
				return wErr
			}
			if d.IsDir() {
				return nil
			}
			rel := strings.TrimPrefix(p, entry.dirName+"/")
			out = append(out, rel)
			return nil
		})
		if err != nil {
			return nil, err
		}
		sort.Strings(out)
		return out, nil
	}

	baseRoot, err := os.OpenRoot(entry.userBaseDir)
	if err != nil {
		return nil, skill.ErrResourceNotFound
	}
	defer func() { _ = baseRoot.Close() }()
	if dirSt, lErr := baseRoot.Lstat(entry.dirName); lErr != nil || dirSt.Mode()&os.ModeSymlink != 0 || !dirSt.IsDir() {
		return nil, skill.ErrInvalidResourcePath
	}
	skillRoot, err := baseRoot.OpenRoot(entry.dirName)
	if err != nil {
		return nil, skill.ErrResourceNotFound
	}
	defer func() { _ = skillRoot.Close() }()

	if err := ensureNoSymlinkPrefix(skillRoot, cleanSub); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	subRoot, err := skillRoot.OpenRoot(cleanSub)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, skill.ErrInvalidResourcePath
	}
	defer func() { _ = subRoot.Close() }()

	var out []string
	walkErr := walkConfinedRoot(subRoot, cleanSub, &out)
	if walkErr != nil {
		return nil, walkErr
	}
	sort.Strings(out)
	return out, nil
}

func walkConfinedRoot(cur *os.Root, relPrefix string, out *[]string) error {
	dir, err := cur.Open(".")
	if err != nil {
		return err
	}
	entries, rErr := dir.ReadDir(-1)
	_ = dir.Close()
	if rErr != nil {
		return rErr
	}
	for _, de := range entries {
		name := de.Name()
		st, lErr := cur.Lstat(name)
		if lErr != nil || st.Mode()&os.ModeSymlink != 0 {
			continue
		}
		nextRel := path.Join(relPrefix, name)
		if st.IsDir() {
			child, cErr := cur.OpenRoot(name)
			if cErr != nil {
				continue
			}
			wErr := walkConfinedRoot(child, nextRel, out)
			_ = child.Close()
			if wErr != nil {
				return wErr
			}
			continue
		}
		if st.Size() <= maxSkillFileBytes {
			*out = append(*out, nextRel)
		}
	}
	return nil
}

func ensureNoSymlinkPrefix(root *os.Root, rel string) error {
	parts := strings.Split(rel, "/")
	cur := ""
	for _, p := range parts {
		if cur == "" {
			cur = p
		} else {
			cur = cur + "/" + p
		}
		st, err := root.Lstat(cur)
		if err != nil {
			return err
		}
		if st.Mode()&os.ModeSymlink != 0 {
			return skill.ErrInvalidResourcePath
		}
	}
	return nil
}

// LoadResource opens a confined resource under references/ or assets/, enforces <= 256 KiB cap,
// blocks symlinks/escapes, and returns scrubbed bytes.
func (s *safeSkillSource) LoadResource(_ context.Context, name, resourcePath string) (io.ReadCloser, error) {
	s.mu.RLock()
	entry, ok := s.entries[name]
	s.mu.RUnlock()
	if !ok {
		return nil, skill.ErrSkillNotFound
	}
	cleanPath, err := validateAllowedSkillSubpath(resourcePath, false)
	if err != nil {
		return nil, err
	}

	var raw []byte
	if entry.embedFS != nil {
		f, oErr := entry.embedFS.Open(path.Join(entry.dirName, cleanPath))
		if oErr != nil {
			if errors.Is(oErr, fs.ErrNotExist) {
				return nil, skill.ErrResourceNotFound
			}
			return nil, oErr
		}
		raw, err = io.ReadAll(io.LimitReader(f, maxSkillFileBytes+1))
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	} else {
		baseRoot, oErr := os.OpenRoot(entry.userBaseDir)
		if oErr != nil {
			return nil, skill.ErrResourceNotFound
		}
		defer func() { _ = baseRoot.Close() }()
		if dirSt, lErr := baseRoot.Lstat(entry.dirName); lErr != nil || dirSt.Mode()&os.ModeSymlink != 0 || !dirSt.IsDir() {
			return nil, skill.ErrInvalidResourcePath
		}
		skillRoot, oErr := baseRoot.OpenRoot(entry.dirName)
		if oErr != nil {
			return nil, skill.ErrResourceNotFound
		}
		defer func() { _ = skillRoot.Close() }()

		if err := ensureNoSymlinkPrefix(skillRoot, cleanPath); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil, skill.ErrResourceNotFound
			}
			return nil, skill.ErrInvalidResourcePath
		}
		st, sErr := skillRoot.Lstat(cleanPath)
		if sErr != nil {
			if errors.Is(sErr, os.ErrNotExist) {
				return nil, skill.ErrResourceNotFound
			}
			return nil, skill.ErrInvalidResourcePath
		}
		if st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return nil, skill.ErrInvalidResourcePath
		}
		if st.Size() > maxSkillFileBytes {
			return nil, fmt.Errorf("skill resource %q exceeds 256 KiB cap", cleanPath)
		}
		f, oErr := skillRoot.Open(cleanPath)
		if oErr != nil {
			return nil, skill.ErrInvalidResourcePath
		}
		raw, err = io.ReadAll(io.LimitReader(f, maxSkillFileBytes+1))
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}

	if len(raw) > maxSkillFileBytes {
		return nil, fmt.Errorf("skill resource %q exceeds 256 KiB cap", cleanPath)
	}
	scrubbed := scrubTextFull(string(raw), s.scrubber)
	return io.NopCloser(bytes.NewReader([]byte(scrubbed))), nil
}

var _ skill.Source = (*safeSkillSource)(nil)
