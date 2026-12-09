package skills_test

import (
	"io/fs"
	"strings"
	"testing"

	"github.com/cc4i/kais/kaiscore/skills"
)

func TestBuiltinFSEmbedsAll8RunbooksWithValidFrontmatter(t *testing.T) {
	t.Parallel()

	want := []string{
		"crashloop-backoff",
		"gke-tpu-slice-triage",
		"gpu-xid-nccl-triage",
		"k8s-upgrade-preflight",
		"llm-inference-latency-triage",
		"network-policy-blackhole",
		"oomkill-triage",
		"pending-pvc-scheduling",
	}

	var found []string
	err := fs.WalkDir(skills.BuiltinFS, ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasSuffix(path, "/SKILL.md") {
			found = append(found, strings.TrimSuffix(path, "/SKILL.md"))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WalkDir BuiltinFS: %v", err)
	}
	if len(found) != len(want) {
		t.Fatalf("BuiltinFS skill count = %d (%v), want %d (%v)", len(found), found, len(want), want)
	}
	for _, name := range want {
		raw, err := fs.ReadFile(skills.BuiltinFS, name+"/SKILL.md")
		if err != nil {
			t.Fatalf("ReadFile(%s/SKILL.md): %v", name, err)
		}
		text := string(raw)
		if !strings.HasPrefix(text, "---\n") || !strings.Contains(text, "\nname: "+name+"\n") || !strings.Contains(text, "\ndescription: ") {
			t.Errorf("%s/SKILL.md missing required YAML frontmatter (name/description)", name)
		}
		if !strings.Contains(text, "## When to use") || !strings.Contains(text, "## When NOT to use") || !strings.Contains(text, "## Workflow") {
			t.Errorf("%s/SKILL.md missing canonical sections", name)
		}
	}
}
