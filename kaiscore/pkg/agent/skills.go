package agent

import (
	"context"
	"io/fs"
	"os"
	"sort"

	"google.golang.org/adk/v2/tool/skilltoolset"
	"google.golang.org/adk/v2/tool/skilltoolset/skill"

	"github.com/cc4i/kais/kaiscore/skills"
)

// SkillsOptions configures optional skill bundles merged into Kopilot's ADK-Go v2 SkillToolset.
type SkillsOptions struct {
	UserSkillsDir      string
	EnableDevKnowledge bool
}

// NewSkillsToolset builds an ADK-Go v2 SkillToolset combining the 5 embedded
// built-in SRE SKILL.md runbooks with optional user/org skills under userSkillsDir.
func NewSkillsToolset(ctx context.Context, userSkillsDir string) (*skilltoolset.SkillToolset, []string, error) {
	return NewSkillsToolsetWithOptions(ctx, SkillsOptions{UserSkillsDir: userSkillsDir})
}

// NewSkillsToolsetWithOptions builds an ADK-Go v2 SkillToolset with the 5 core SRE runbooks,
// optional Developer Knowledge skill bundle (when EnableDevKnowledge is true), and optional user skills.
func NewSkillsToolsetWithOptions(ctx context.Context, opts SkillsOptions) (*skilltoolset.SkillToolset, []string, error) {
	sources := []skill.Source{skill.NewFileSystemSource(skills.BuiltinFS)}
	nameSet := make(map[string]bool)
	collectSkillNames(skills.BuiltinFS, nameSet)

	if opts.EnableDevKnowledge {
		sources = append(sources, skill.NewFileSystemSource(skills.DevKnowledgeFS))
		collectSkillNames(skills.DevKnowledgeFS, nameSet)
	}

	if opts.UserSkillsDir != "" {
		if info, err := os.Stat(opts.UserSkillsDir); err == nil && info.IsDir() {
			userFS := os.DirFS(opts.UserSkillsDir)
			sources = append(sources, skill.NewFileSystemSource(userFS))
			collectSkillNames(userFS, nameSet)
		}
	}

	var source skill.Source
	if len(sources) == 1 {
		source = sources[0]
	} else {
		source = skill.NewMergedSource(sources...)
	}

	ts, err := skilltoolset.New(ctx, skilltoolset.Config{
		Source: source,
		Name:   "kais-sre-skills",
	})
	if err != nil {
		return nil, nil, err
	}

	names := make([]string, 0, len(nameSet))
	for n := range nameSet {
		names = append(names, n)
	}
	sort.Strings(names)
	return ts, names, nil
}

func collectSkillNames(fsys fs.FS, out map[string]bool) {
	_ = fs.WalkDir(fsys, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || d.Name() != "SKILL.md" {
			return nil
		}
		data, rErr := fs.ReadFile(fsys, path)
		if rErr != nil {
			return nil
		}
		fm, _, pErr := skill.ParseBytes(data)
		if pErr == nil && fm != nil && fm.Name != "" {
			if skill.Validate(fm) == nil {
				out[fm.Name] = true
			}
		}
		return nil
	})
}
