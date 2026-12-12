package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/cc4i/kais/kaiscore/pkg/config"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	for {
		if _, errMod := os.Stat(filepath.Join(dir, "go.mod")); errMod == nil {
			if _, errMake := os.Stat(filepath.Join(dir, "Makefile")); errMake == nil {
				return dir
			}
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not locate repository root from %s", dir)
		}
		dir = parent
	}
}

func readRepoFile(t *testing.T, rel string) string {
	t.Helper()
	full := filepath.Join(repoRoot(t), rel)
	data, err := os.ReadFile(full) //nolint:gosec // test reads repository files anchored to verified repoRoot
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(data)
}

func writeStubExecutable(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatalf("mkdir %s: %v", filepath.Dir(path), err)
	}
	if err := os.WriteFile(path, []byte(content), 0o700); err != nil { //nolint:gosec // hermetic executable stub inside t.TempDir()
		t.Fatalf("write stub %s: %v", path, err)
	}
}

func runExternalCmd(dir string, env []string, bin string, args ...string) (string, int, error) {
	cmd := exec.Command(bin, args...) //nolint:gosec // test runs resolved local tool or hermetic t.TempDir() stub
	cmd.Dir = dir
	if env != nil {
		cmd.Env = env
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	if err == nil {
		return out.String(), 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return out.String(), exitErr.ExitCode(), err
	}
	return out.String(), -1, err
}

func TestMakefileVersionLdflagsAndSnapshotMissingSyft(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	mk := readRepoFile(t, "Makefile")

	// Assert build / build-cli version injection & -trimpath, POSIX init, clean __pycache__, release-snapshot.
	ldflagsFragment := `-trimpath -tags=$(GO_TAGS) -ldflags "-w -s -X main.version=$(VERSION)"`
	if got := strings.Count(mk, ldflagsFragment); got < 2 {
		t.Errorf("Makefile expected both build and build-cli to include %q, got %d match(es)", ldflagsFragment, got)
	}
	for _, want := range []string{
		"release-snapshot",
		".sdlc/scripts/*.sh .sdlc/scripts/*.py",
		`find .sdlc scripts evals -type d -name "__pycache__"`,
	} {
		if !strings.Contains(mk, want) {
			t.Errorf("Makefile missing expected fragment %q", want)
		}
	}
	for _, forbidden := range []string{
		"{sh,py}",
		".gemini/skills",
		".claude/commands",
		".cursor/rules",
		`-ldflags "-w -s" -o "../$(CLI_BIN)"`,
	} {
		if strings.Contains(mk, forbidden) {
			t.Errorf("Makefile still contains forbidden legacy fragment %q", forbidden)
		}
	}

	makeBin, err := exec.LookPath("make")
	if err != nil {
		t.Fatalf("make not found on PATH: %v", err)
	}

	t.Run("missing goreleaser exits non-zero with v2.19 hint", func(t *testing.T) {
		t.Parallel()
		fakeBin := t.TempDir()
		env := []string{"PATH=" + fakeBin, "HOME=" + fakeBin}
		out, code, runErr := runExternalCmd(root, env, makeBin, "release-snapshot")
		if runErr == nil || code == 0 {
			t.Fatalf("expected non-zero exit when goreleaser absent, got code=%d out:\n%s", code, out)
		}
		if !strings.Contains(out, ">= v2.19") {
			t.Errorf("missing goreleaser output should mention >= v2.19, got:\n%s", out)
		}
	})

	t.Run("goreleaser without syft passes --skip=sbom with explicit notice", func(t *testing.T) {
		t.Parallel()
		fakeBin := t.TempDir()
		writeStubExecutable(t, filepath.Join(fakeBin, "goreleaser"), "#!/bin/sh\necho \"GORELEASER_ARGS:$*\"\n")
		env := []string{"PATH=" + fakeBin, "HOME=" + fakeBin}
		out, code, runErr := runExternalCmd(root, env, makeBin, "release-snapshot")
		if runErr != nil || code != 0 {
			t.Fatalf("release-snapshot without syft failed (code=%d, err=%v):\n%s", code, runErr, out)
		}
		if !strings.Contains(out, "GORELEASER_ARGS:release --snapshot --clean --skip=sbom") {
			t.Errorf("expected goreleaser --skip=sbom invocation, got:\n%s", out)
		}
		if !strings.Contains(strings.ToLower(out), "syft") {
			t.Errorf("expected explicit notice about missing syft, got:\n%s", out)
		}
	})

	t.Run("goreleaser with syft runs full SBOM snapshot", func(t *testing.T) {
		t.Parallel()
		fakeBin := t.TempDir()
		writeStubExecutable(t, filepath.Join(fakeBin, "goreleaser"), "#!/bin/sh\necho \"GORELEASER_ARGS:$*\"\n")
		writeStubExecutable(t, filepath.Join(fakeBin, "syft"), "#!/bin/sh\necho \"syft 1.0.0\"\n")
		env := []string{"PATH=" + fakeBin, "HOME=" + fakeBin}
		out, code, runErr := runExternalCmd(root, env, makeBin, "release-snapshot")
		if runErr != nil || code != 0 {
			t.Fatalf("release-snapshot with syft failed (code=%d, err=%v):\n%s", code, runErr, out)
		}
		if !strings.Contains(out, "GORELEASER_ARGS:release --snapshot --clean\n") {
			t.Errorf("expected full snapshot args without --skip=sbom, got:\n%s", out)
		}
		if strings.Contains(out, "--skip=sbom") {
			t.Errorf("unexpected --skip=sbom when syft is present:\n%s", out)
		}
	})
}

func TestReleaseScriptVerifyPathAndMessaging(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	script := readRepoFile(t, "scripts/release.sh")

	if !strings.Contains(script, "./.sdlc/scripts/verify.sh") {
		t.Errorf("scripts/release.sh must invoke ./.sdlc/scripts/verify.sh")
	}
	if strings.Contains(script, "./scripts/verify.sh") {
		t.Errorf("scripts/release.sh still cites nonexistent ./scripts/verify.sh")
	}
	for _, misleading := range []string{
		"Release workflow triggered",
		"trigger release workflow",
	} {
		if strings.Contains(strings.ToLower(script), strings.ToLower(misleading)) {
			t.Errorf("scripts/release.sh still contains misleading tag-trigger phrase %q", misleading)
		}
	}
	if !strings.Contains(script, "release-please") {
		t.Errorf("scripts/release.sh should note that automated GitHub releases are driven by release-please on main")
	}

	bashBin, err := exec.LookPath("bash")
	if err != nil {
		t.Fatalf("bash not found on PATH: %v", err)
	}
	scriptPath := filepath.Join(root, "scripts", "release.sh")
	workDir := t.TempDir()

	out, code, runErr := runExternalCmd(workDir, nil, bashBin, scriptPath, "v0.2.0", "--dry-run")
	if runErr != nil || code != 0 {
		t.Fatalf("scripts/release.sh v0.2.0 --dry-run failed (code=%d, err=%v):\n%s", code, runErr, out)
	}
	if !strings.Contains(out, "v0.2.0") {
		t.Errorf("dry-run output missing v0.2.0:\n%s", out)
	}

	badOut, badCode, badErr := runExternalCmd(workDir, nil, bashBin, scriptPath, "0.2.0", "--dry-run")
	if badErr == nil || badCode != 1 {
		t.Fatalf("scripts/release.sh 0.2.0 expected exit 1, got code=%d err=%v out:\n%s", badCode, badErr, badOut)
	}
}

func TestReleasePipelineTestGosecCompliance(t *testing.T) {
	t.Parallel()

	src := readRepoFile(t, "cmd/kais-tui/release_pipeline_test.go")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "release_pipeline_test.go", src, parser.ParseComments)
	if err != nil {
		t.Fatalf("parse release_pipeline_test.go: %v", err)
	}

	nolintLines := make(map[int]bool)
	for _, cg := range file.Comments {
		for _, c := range cg.List {
			if strings.Contains(c.Text, "nolint:gosec") {
				nolintLines[fset.Position(c.Pos()).Line] = true
			}
		}
	}

	ast.Inspect(file, func(n ast.Node) bool {
		switch node := n.(type) {
		case *ast.BasicLit:
			if node.Kind == token.INT {
				const forbiddenPerm = (7 << 6) | (5 << 3) | 5 // 0o755
				if val, parseErr := strconv.ParseInt(node.Value, 0, 64); parseErr == nil && val == forbiddenPerm {
					line := fset.Position(node.Pos()).Line
					t.Errorf("line %d: forbidden world-readable executable permission literal (%s)", line, node.Value)
				}
			}
		case *ast.CallExpr:
			sel, ok := node.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkgIdent, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			line := fset.Position(node.Pos()).Line
			callName := pkgIdent.Name + "." + sel.Sel.Name
			switch callName {
			case "exec.Command", "exec.CommandContext":
				if !nolintLines[line] {
					t.Errorf("line %d: %s must carry explicit //nolint:gosec annotation", line, callName)
				}
			case "os.ReadFile", "os.Open", "os.OpenFile":
				if len(node.Args) > 0 {
					if _, isLit := node.Args[0].(*ast.BasicLit); !isLit && !nolintLines[line] {
						t.Errorf("line %d: variable-path %s must carry explicit //nolint:gosec annotation", line, callName)
					}
				}
			case "os.WriteFile":
				if len(node.Args) >= 3 {
					if lit, isLit := node.Args[2].(*ast.BasicLit); isLit {
						if perm, parseErr := strconv.ParseInt(lit.Value, 0, 64); parseErr == nil && perm > 0o600 && !nolintLines[line] {
							t.Errorf("line %d: executable os.WriteFile(%s) must carry explicit //nolint:gosec annotation", line, lit.Value)
						}
					}
				}
			case "os.Chmod":
				if !nolintLines[line] {
					t.Errorf("line %d: os.Chmod must carry explicit //nolint:gosec annotation", line)
				}
			}
		}
		return true
	})
}

func yamlMapVal(node *yaml.Node, key string) *yaml.Node {
	if node == nil {
		return nil
	}
	if node.Kind == yaml.DocumentNode && len(node.Content) > 0 {
		node = node.Content[0]
	}
	if node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}

func yamlSeqStrings(node *yaml.Node) []string {
	if node == nil || node.Kind != yaml.SequenceNode {
		return nil
	}
	out := make([]string, 0, len(node.Content))
	for _, item := range node.Content {
		out = append(out, item.Value)
	}
	return out
}

// splitShlex mimics GoReleaser's shlex command splitting (single/double quotes, whitespace).
func splitShlex(cmd string) ([]string, error) {
	var args []string
	var cur strings.Builder
	inSingle := false
	inDouble := false
	inToken := false

	for i := 0; i < len(cmd); i++ {
		c := cmd[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			} else {
				cur.WriteByte(c)
			}
		case inDouble:
			if c == '"' {
				inDouble = false
			} else if c == '\\' && i+1 < len(cmd) {
				i++
				cur.WriteByte(cmd[i])
			} else {
				cur.WriteByte(c)
			}
		case c == '\'':
			inSingle = true
			inToken = true
		case c == '"':
			inDouble = true
			inToken = true
		case c == ' ' || c == '\t' || c == '\n':
			if inToken {
				args = append(args, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteByte(c)
			inToken = true
		}
	}
	if inSingle || inDouble {
		return nil, errors.New("unterminated quote in command")
	}
	if inToken {
		args = append(args, cur.String())
	}
	return args, nil
}

func TestReleaseWorkflowTokensForkGuardAndSyftPath(t *testing.T) {
	t.Parallel()

	// 1. Verbatim Apache-2.0 LICENSE.
	license := readRepoFile(t, "LICENSE")
	if len(license) < 10000 {
		t.Errorf("LICENSE looks truncated (%d bytes < 10000)", len(license))
	}
	for _, want := range []string{
		"Apache License",
		"Version 2.0, January 2004",
		"http://www.apache.org/licenses/",
		"TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION",
		"END OF TERMS AND CONDITIONS",
	} {
		if !strings.Contains(license, want) {
			t.Errorf("LICENSE missing verbatim Apache-2.0 clause %q", want)
		}
	}

	// 2. release-please-config.json contract (PR-based GitHub release notes prevent merge-commit duplicates).
	var rpCfg struct {
		Schema            string `json:"$schema"`
		ReleaseType       string `json:"release-type"`
		ChangelogType     string `json:"changelog-type"`
		IncludeVInTag     bool   `json:"include-v-in-tag"`
		BumpMinorPreMajor bool   `json:"bump-minor-pre-major"`
		ExtraFiles        []any  `json:"extra-files"`
		Packages          map[string]struct {
			ChangelogPath string `json:"changelog-path"`
			ExtraFiles    []any  `json:"extra-files"`
		} `json:"packages"`
		ChangelogSections []any `json:"changelog-sections"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "release-please-config.json")), &rpCfg); err != nil {
		t.Fatalf("parse release-please-config.json: %v", err)
	}
	if !strings.Contains(rpCfg.Schema, "release-please") {
		t.Errorf("release-please-config.json missing $schema URL")
	}
	if rpCfg.ReleaseType != "go" || rpCfg.ChangelogType != "github" || !rpCfg.IncludeVInTag || !rpCfg.BumpMinorPreMajor {
		t.Errorf("unexpected release-please flags: type=%q changelog-type=%q include-v=%v bump-minor=%v", rpCfg.ReleaseType, rpCfg.ChangelogType, rpCfg.IncludeVInTag, rpCfg.BumpMinorPreMajor)
	}
	if len(rpCfg.ChangelogSections) != 0 {
		t.Errorf("release-please-config.json must not define changelog-sections when changelog-type is github")
	}
	if len(rpCfg.ExtraFiles) != 0 {
		t.Errorf("release-please-config.json must not declare top-level extra-files")
	}
	rootPkg, ok := rpCfg.Packages["."]
	if !ok || rootPkg.ChangelogPath != "CHANGELOG.md" || len(rootPkg.ExtraFiles) != 0 {
		t.Errorf("release-please-config.json packages['.'] invalid: %+v", rootPkg)
	}

	// 2b. .github/release.yml GitHub native release-notes categories and exclusions.
	var ghRelCfg struct {
		Changelog struct {
			Exclude struct {
				Labels  []string `yaml:"labels"`
				Authors []string `yaml:"authors"`
			} `yaml:"exclude"`
			Categories []struct {
				Title  string   `yaml:"title"`
				Labels []string `yaml:"labels"`
			} `yaml:"categories"`
		} `yaml:"changelog"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github/release.yml")), &ghRelCfg); err != nil {
		t.Fatalf("parse .github/release.yml: %v", err)
	}
	for _, wantLabel := range []string{"skip-changelog", "autorelease: pending", "autorelease: tagged"} {
		if !slices.Contains(ghRelCfg.Changelog.Exclude.Labels, wantLabel) {
			t.Errorf(".github/release.yml changelog.exclude.labels missing %q", wantLabel)
		}
	}
	for _, wantAuthor := range []string{"dependabot[bot]", "kais-app[bot]"} {
		if !slices.Contains(ghRelCfg.Changelog.Exclude.Authors, wantAuthor) {
			t.Errorf(".github/release.yml changelog.exclude.authors missing %q", wantAuthor)
		}
	}
	var catLabels []string
	for _, cat := range ghRelCfg.Changelog.Categories {
		if strings.TrimSpace(cat.Title) == "" {
			t.Errorf(".github/release.yml category missing title")
		}
		catLabels = append(catLabels, cat.Labels...)
	}
	for _, wantCatLabel := range []string{"enhancement", "bug", "perf", "documentation", "*"} {
		if !slices.Contains(catLabels, wantCatLabel) {
			t.Errorf(".github/release.yml categories missing label %q", wantCatLabel)
		}
	}

	// 3. .release-please-manifest.json semver regex (never pin literal 0.1.0).
	var manifest map[string]string
	if err := json.Unmarshal([]byte(readRepoFile(t, ".release-please-manifest.json")), &manifest); err != nil {
		t.Fatalf("parse .release-please-manifest.json: %v", err)
	}
	semverRe := regexp.MustCompile(`^\d+\.\d+\.\d+$`)
	if !semverRe.MatchString(manifest["."]) {
		t.Errorf(".release-please-manifest.json['.'] = %q, must match ^\\d+\\.\\d+\\.\\d+$", manifest["."])
	}

	// 4. .github/workflows/release.yml structure, fork guard, scoped App tokens, fail-fast, Syft PATH, smoke-test.
	relRaw := readRepoFile(t, ".github/workflows/release.yml")
	if strings.Contains(relRaw, "|| github.token") || strings.Contains(relRaw, "|| secrets.GITHUB_TOKEN") {
		t.Errorf("release.yml must never fall back to github.token for release-please or homebrew tap")
	}

	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(relRaw), &doc); err != nil {
		t.Fatalf("parse release.yml: %v", err)
	}

	// Verify zero secrets.* references inside any `if:` expression in release.yml.
	var checkIfNodes func(n *yaml.Node)
	checkIfNodes = func(n *yaml.Node) {
		if n == nil {
			return
		}
		if n.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == "if" && strings.Contains(n.Content[i+1].Value, "secrets.") {
					t.Errorf("release.yml line %d: if expression must not reference secrets.* (%q)", n.Content[i+1].Line, n.Content[i+1].Value)
				}
			}
		}
		for _, child := range n.Content {
			checkIfNodes(child)
		}
	}
	checkIfNodes(&doc)

	perms := yamlMapVal(&doc, "permissions")
	if perms == nil || perms.Kind != yaml.MappingNode || len(perms.Content) != 0 {
		t.Errorf("release.yml must declare empty top-level permissions: {}")
	}

	jobs := yamlMapVal(&doc, "jobs")
	for _, jobName := range []string{"release-please", "verify-release", "publish", "smoke-test"} {
		if yamlMapVal(jobs, jobName) == nil {
			t.Fatalf("release.yml missing required job %q", jobName)
		}
	}

	rpJob := yamlMapVal(jobs, "release-please")
	if ifNode := yamlMapVal(rpJob, "if"); ifNode == nil || !strings.Contains(ifNode.Value, "github.repository == 'cc4i/kais'") {
		t.Errorf("release-please job missing fork guard github.repository == 'cc4i/kais'")
	}
	rpPerms := yamlMapVal(rpJob, "permissions")
	if v := yamlMapVal(rpPerms, "contents"); v == nil || v.Value != "write" {
		t.Errorf("release-please job missing permissions.contents: write")
	}
	if v := yamlMapVal(rpPerms, "pull-requests"); v == nil || v.Value != "write" {
		t.Errorf("release-please job missing permissions.pull-requests: write")
	}

	for _, want := range []string{
		"actions/create-github-app-token@v",
		"vars.RELEASE_PLEASE_APP_ID != ''",
		"permission-contents: write",
		"permission-pull-requests: write",
		"googleapis/release-please-action@v4",
		"RP_TOKEN",
		"go-version-file: go.mod",
		"golangci/golangci-lint-action@v9",
		"install-only: true",
		"command -v golangci-lint",
		"make verify",
		"make eval",
		"make check-bands",
		"anchore/sbom-action/download-syft@v0",
		"GITHUB_PATH",
		`PATH="$SYFT_DIR:$PATH" syft version`,
		"repositories: homebrew-tap",
		"HOMEBREW_TAP_TOKEN",
		"goreleaser/goreleaser-action@v6",
		"actions/attest-build-provenance@v",
		"dist/*.tar.gz",
		"dist/checksums.txt",
		"python3 scripts/release_notes.py --tag \"$TAG\" --repo \"$REPO\" --publish",
		"GEMINI_API_KEY: ${{ secrets.GEMINI_API_KEY }}",
		"KAIS_RELEASE_NOTES_MODEL: ${{ vars.KAIS_RELEASE_NOTES_MODEL }}",
		"macos-latest",
		"ubuntu-latest",
		"brew shellenv",
		"brew install --cask cc4i/tap/kais",
		`"$(kais --version)" = "kais version ${TAG}"`,
		`"$(kais-cli --version)" = "kais-cli version ${TAG}"`,
	} {
		if !strings.Contains(relRaw, want) {
			t.Errorf("release.yml missing required fragment %q", want)
		}
	}

	// 4b. Manual release-notes regeneration workflow reuses the same script and secrets.
	notesRaw := readRepoFile(t, ".github/workflows/release-notes.yml")
	for _, want := range []string{
		"workflow_dispatch:",
		"permissions: {}",
		"contents: write",
		"fetch-depth: 0",
		"GEMINI_API_KEY: ${{ secrets.GEMINI_API_KEY }}",
		"python3 scripts/release_notes.py --tag \"$TAG\" --repo \"$REPO\" --publish",
	} {
		if !strings.Contains(notesRaw, want) {
			t.Errorf("release-notes.yml missing required fragment %q", want)
		}
	}

	// Assert both release-please and publish jobs include explicit non-empty token fail-fast steps.
	for _, tc := range []struct {
		jobName  string
		tokenVar string
	}{
		{jobName: "release-please", tokenVar: "RP_TOKEN"},
		{jobName: "publish", tokenVar: "TAP_TOKEN"},
	} {
		steps := yamlMapVal(yamlMapVal(jobs, tc.jobName), "steps")
		foundGuard := false
		if steps != nil {
			for _, st := range steps.Content {
				runNode := yamlMapVal(st, "run")
				if runNode != nil && strings.Contains(runNode.Value, tc.tokenVar) && strings.Contains(runNode.Value, "exit 1") {
					foundGuard = true
				}
			}
		}
		if !foundGuard {
			t.Errorf("release.yml job %q missing fail-fast empty-token guard checking %s", tc.jobName, tc.tokenVar)
		}
	}
}

func TestGoReleaserV2SchemaSizeGuardAndCaskSteps(t *testing.T) {
	t.Parallel()

	var cfg struct {
		Version     int    `yaml:"version"`
		ProjectName string `yaml:"project_name"`
		Release     struct {
			GitHub struct {
				Owner string `yaml:"owner"`
				Name  string `yaml:"name"`
			} `yaml:"github"`
			Mode                     string `yaml:"mode"`
			ReplaceExistingArtifacts bool   `yaml:"replace_existing_artifacts"`
		} `yaml:"release"`
		Changelog struct {
			Disable bool `yaml:"disable"`
		} `yaml:"changelog"`
		Builds []struct {
			ID      string   `yaml:"id"`
			Dir     string   `yaml:"dir"`
			Main    string   `yaml:"main"`
			Binary  string   `yaml:"binary"`
			Env     []string `yaml:"env"`
			Flags   []string `yaml:"flags"`
			Tags    []string `yaml:"tags"`
			Ldflags []string `yaml:"ldflags"`
			GOOS    []string `yaml:"goos"`
			GOARCH  []string `yaml:"goarch"`
			Hooks   struct {
				Post []struct {
					Cmd string `yaml:"cmd"`
				} `yaml:"post"`
			} `yaml:"hooks"`
		} `yaml:"builds"`
		Archives []struct {
			ID           string   `yaml:"id"`
			IDs          []string `yaml:"ids"`
			Formats      []string `yaml:"formats"`
			NameTemplate string   `yaml:"name_template"`
			Files        []string `yaml:"files"`
		} `yaml:"archives"`
		Checksum struct {
			NameTemplate string `yaml:"name_template"`
		} `yaml:"checksum"`
		SBOMs []struct {
			ID        string   `yaml:"id"`
			Artifacts string   `yaml:"artifacts"`
			Cmd       string   `yaml:"cmd"`
			Args      []string `yaml:"args"`
			Documents []string `yaml:"documents"`
		} `yaml:"sboms"`
		HomebrewCasks []struct {
			Name        string   `yaml:"name"`
			IDs         []string `yaml:"ids"`
			Binaries    []string `yaml:"binaries"`
			Homepage    string   `yaml:"homepage"`
			Description string   `yaml:"description"`
			License     string   `yaml:"license"`
			Directory   string   `yaml:"directory"`
			Repository  struct {
				Owner  string `yaml:"owner"`
				Name   string `yaml:"name"`
				Branch string `yaml:"branch"`
				Token  string `yaml:"token"`
			} `yaml:"repository"`
			Hooks struct {
				Post struct {
					InstallSteps string `yaml:"install_steps"`
				} `yaml:"post"`
			} `yaml:"hooks"`
			Zap struct {
				Trash []string `yaml:"trash"`
			} `yaml:"zap"`
		} `yaml:"homebrew_casks"`
	}

	raw := readRepoFile(t, ".goreleaser.yaml")
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatalf("parse .goreleaser.yaml: %v", err)
	}
	if cfg.Version != 2 || cfg.ProjectName != "kais" {
		t.Errorf("unexpected version=%d project_name=%q", cfg.Version, cfg.ProjectName)
	}
	if cfg.Release.GitHub.Owner != "cc4i" || cfg.Release.GitHub.Name != "kais" || cfg.Release.Mode != "keep-existing" || !cfg.Release.ReplaceExistingArtifacts {
		t.Errorf("release block mismatch: %+v", cfg.Release)
	}
	if !cfg.Changelog.Disable {
		t.Errorf("changelog.disable must be true")
	}

	var kaisCLIHookCmd string
	if len(cfg.Builds) != 2 {
		t.Fatalf("expected 2 builds, got %d", len(cfg.Builds))
	}
	for _, b := range cfg.Builds {
		if !slices.Contains(b.Env, "CGO_ENABLED=0") || !slices.Contains(b.Flags, "-trimpath") || !slices.Contains(b.Tags, "netgo") {
			t.Errorf("build %q missing static/trimpath/netgo settings: %+v", b.ID, b)
		}
		if !slices.Contains(b.Ldflags, "-s -w -X main.version=v{{.Version}}") {
			t.Errorf("build %q missing version ldflag: %+v", b.ID, b.Ldflags)
		}
		if !slices.Contains(b.GOOS, "darwin") || !slices.Contains(b.GOOS, "linux") || !slices.Contains(b.GOARCH, "amd64") || !slices.Contains(b.GOARCH, "arm64") {
			t.Errorf("build %q missing darwin/linux x amd64/arm64 targets: %v / %v", b.ID, b.GOOS, b.GOARCH)
		}
		switch b.ID {
		case "kais":
			if b.Dir != "." || b.Main != "./cmd/kais-tui" || b.Binary != "kais" {
				t.Errorf("build kais paths mismatch: %+v", b)
			}
		case "kais-cli":
			if b.Dir != "kaiscore" || b.Main != "./cmd/kais-cli" || b.Binary != "kais-cli" || !slices.Contains(b.Env, "GOWORK=off") {
				t.Errorf("build kais-cli settings mismatch: %+v", b)
			}
			if len(b.Hooks.Post) == 0 {
				t.Fatalf("build kais-cli missing post size-budget hook")
			}
			kaisCLIHookCmd = b.Hooks.Post[0].Cmd
		default:
			t.Errorf("unexpected build id %q", b.ID)
		}
	}

	if len(cfg.Archives) != 1 || cfg.Archives[0].ID != "default" || !slices.Contains(cfg.Archives[0].Formats, "tar.gz") ||
		!slices.Contains(cfg.Archives[0].IDs, "kais") || !slices.Contains(cfg.Archives[0].IDs, "kais-cli") ||
		cfg.Archives[0].NameTemplate != "{{ .ProjectName }}_{{ .Version }}_{{ .Os }}_{{ .Arch }}" ||
		!slices.Contains(cfg.Archives[0].Files, "LICENSE") || !slices.Contains(cfg.Archives[0].Files, "README.md") {
		t.Errorf("archives config invalid: %+v", cfg.Archives)
	}
	if cfg.Checksum.NameTemplate != "checksums.txt" {
		t.Errorf("checksum.name_template = %q, want checksums.txt", cfg.Checksum.NameTemplate)
	}
	if len(cfg.SBOMs) != 1 || cfg.SBOMs[0].ID != "archive-sbom" || cfg.SBOMs[0].Artifacts != "archive" || cfg.SBOMs[0].Cmd != "syft" ||
		!slices.Contains(cfg.SBOMs[0].Args, "spdx-json=$document") || !slices.Contains(cfg.SBOMs[0].Documents, "${artifact}.spdx.json") {
		t.Errorf("sboms config invalid: %+v", cfg.SBOMs)
	}
	if len(cfg.HomebrewCasks) != 1 {
		t.Fatalf("expected 1 homebrew_casks entry, got %d", len(cfg.HomebrewCasks))
	}
	cask := cfg.HomebrewCasks[0]
	if cask.Name != "kais" || !slices.Contains(cask.IDs, "default") || cask.License != "Apache-2.0" || cask.Directory != "Casks" ||
		cask.Homepage != "https://github.com/cc4i/kais" || strings.TrimSpace(cask.Description) == "" ||
		!slices.Contains(cask.Binaries, "kais") || !slices.Contains(cask.Binaries, "kais-cli") ||
		cask.Repository.Owner != "cc4i" || cask.Repository.Name != "homebrew-tap" || cask.Repository.Branch != "main" ||
		cask.Repository.Token != "{{ .Env.HOMEBREW_TAP_TOKEN }}" {
		t.Errorf("homebrew_casks metadata invalid: %+v", cask)
	}
	for _, want := range []string{
		"on_macos do",
		`"/usr/bin/xattr"`,
		"com.apple.quarantine",
		"{{ .StagedPath }}/kais\"",
		"{{ .StagedPath }}/kais-cli\"",
	} {
		if !strings.Contains(cask.Hooks.Post.InstallSteps, want) {
			t.Errorf("homebrew_casks hooks.post.install_steps missing %q:\n%s", want, cask.Hooks.Post.InstallSteps)
		}
	}
	for _, wantTrash := range []string{"~/.config/kais", "~/.local/state/kais"} {
		if !slices.Contains(cask.Zap.Trash, wantTrash) {
			t.Errorf("homebrew_casks zap.trash missing %q (omitting zap emits zap :not_required, breaking Homebrew < 7.0.11): %v", wantTrash, cask.Zap.Trash)
		}
	}

	// Execute parsed kais-cli sh -c size-guard hook against two sparse files (36700159 pass, 36700160 fail).
	if !strings.Contains(kaisCLIHookCmd, "36700160") || !strings.Contains(kaisCLIHookCmd, "{{ .Path }}") {
		t.Fatalf("kais-cli post hook missing 36700160 or {{ .Path }}: %q", kaisCLIHookCmd)
	}
	tmp := t.TempDir()
	underFile := filepath.Join(tmp, "kais-cli-under")
	overFile := filepath.Join(tmp, "kais-cli-over")
	if err := os.WriteFile(underFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(underFile, 36700159); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(overFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(overFile, 36700160); err != nil {
		t.Fatal(err)
	}

	runParsedHook := func(targetPath string) (string, int, error) {
		rendered := strings.ReplaceAll(kaisCLIHookCmd, "{{ .Path }}", targetPath)
		argv, splitErr := splitShlex(rendered)
		if splitErr != nil || len(argv) < 2 {
			t.Fatalf("shlex parse failed on %q: argv=%v err=%v", rendered, argv, splitErr)
		}
		binPath, lookErr := exec.LookPath(argv[0])
		if lookErr != nil {
			t.Fatalf("lookup %q: %v", argv[0], lookErr)
		}
		return runExternalCmd(tmp, nil, binPath, argv[1:]...)
	}

	if out, code, runErr := runParsedHook(underFile); runErr != nil || code != 0 {
		t.Errorf("size guard rejected 36700159-byte file (code=%d, err=%v): %s", code, runErr, out)
	}
	if out, code, runErr := runParsedHook(overFile); runErr == nil || code == 0 {
		t.Errorf("size guard accepted 36700160-byte file (code=%d): %s", code, out)
	}
}

func TestAllWorkflowsLeastPrivilegeGolangciV9AndPaths(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	wfDir := filepath.Join(root, ".github", "workflows")
	entries, err := os.ReadDir(wfDir)
	if err != nil {
		t.Fatalf("readdir %s: %v", wfDir, err)
	}

	found := make(map[string]bool)
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".yml") {
			continue
		}
		rel := filepath.Join(".github", "workflows", e.Name())
		found[e.Name()] = true
		raw := readRepoFile(t, rel)

		if strings.Contains(raw, "skip-build") {
			t.Errorf("%s contains invalid golangci-lint option skip-build", rel)
		}
		if strings.Contains(raw, "pull_request_target") {
			t.Errorf("%s contains unsafe pull_request_target trigger", rel)
		}

		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(raw), &doc); err != nil {
			t.Fatalf("parse %s: %v", rel, err)
		}
		perms := yamlMapVal(&doc, "permissions")
		if perms == nil || perms.Kind != yaml.MappingNode {
			t.Errorf("%s missing explicit top-level permissions mapping", rel)
		}

		switch e.Name() {
		case "artifact-integrity.yml":
			for _, want := range []string{
				"golangci/golangci-lint-action@v9",
				"version: v2.13.2",
				"install-only: true",
				"command -v golangci-lint",
			} {
				if !strings.Contains(raw, want) {
					t.Errorf("%s missing %q", rel, want)
				}
			}
		case "ai-pr-review.yml":
			if v := yamlMapVal(perms, "contents"); v == nil || v.Value != "read" {
				t.Errorf("%s must declare permissions.contents: read", rel)
			}
		case "ai-evals.yml":
			if v := yamlMapVal(perms, "contents"); v == nil || v.Value != "read" {
				t.Errorf("%s must declare permissions.contents: read", rel)
			}
			onNode := yamlMapVal(&doc, "on")
			prNode := yamlMapVal(onNode, "pull_request")
			paths := yamlSeqStrings(yamlMapVal(prNode, "paths"))
			if !slices.Contains(paths, "docs/REVIEW.md") {
				t.Errorf("%s on.pull_request.paths missing docs/REVIEW.md: %v", rel, paths)
			}
			for _, stale := range []string{"REVIEW.md", ".gemini/**"} {
				if slices.Contains(paths, stale) {
					t.Errorf("%s on.pull_request.paths still contains stale %q: %v", rel, stale, paths)
				}
			}
		case "commit-lint.yml":
			if v := yamlMapVal(perms, "contents"); v == nil || v.Value != "read" {
				t.Errorf("%s must declare permissions.contents: read", rel)
			}
			if v := yamlMapVal(perms, "pull-requests"); v == nil || v.Value != "read" {
				t.Errorf("%s must declare permissions.pull-requests: read", rel)
			}
			onNode := yamlMapVal(&doc, "on")
			if yamlMapVal(onNode, "pull_request") == nil {
				t.Errorf("%s must trigger on pull_request", rel)
			}
			for _, want := range []string{
				"Semantic PR Title",
				"amannn/action-semantic-pull-request@v6",
				"GITHUB_TOKEN",
			} {
				if !strings.Contains(raw, want) {
					t.Errorf("%s missing %q", rel, want)
				}
			}
		case "pr-labeler.yml":
			if len(perms.Content) != 0 {
				t.Errorf("%s must declare empty top-level permissions: {}", rel)
			}
			onNode := yamlMapVal(&doc, "on")
			if yamlMapVal(onNode, "pull_request") == nil {
				t.Errorf("%s must trigger on pull_request", rel)
			}
			jobs := yamlMapVal(&doc, "jobs")
			labelJob := yamlMapVal(jobs, "label-pr")
			if labelJob == nil {
				t.Fatalf("%s missing label-pr job", rel)
			}
			if ifNode := yamlMapVal(labelJob, "if"); ifNode == nil || !strings.Contains(ifNode.Value, "github.event.pull_request.head.repo.full_name == github.repository") {
				t.Errorf("%s label-pr missing fork guard", rel)
			}
			jobPerms := yamlMapVal(labelJob, "permissions")
			if v := yamlMapVal(jobPerms, "pull-requests"); v == nil || v.Value != "write" {
				t.Errorf("%s label-pr missing permissions.pull-requests: write", rel)
			}
			if v := yamlMapVal(jobPerms, "issues"); v == nil || v.Value != "write" {
				t.Errorf("%s label-pr missing permissions.issues: write", rel)
			}
			steps := yamlMapVal(labelJob, "steps")
			if steps == nil || len(steps.Content) == 0 {
				t.Fatalf("%s label-pr missing steps", rel)
			}
			envNode := yamlMapVal(steps.Content[0], "env")
			prTitleEnv := yamlMapVal(envNode, "PR_TITLE")
			if prTitleEnv == nil || prTitleEnv.Value != "${{ github.event.pull_request.title }}" {
				t.Errorf("%s must pass PR_TITLE via env", rel)
			}
			runNode := yamlMapVal(steps.Content[0], "run")
			if runNode == nil || strings.Contains(runNode.Value, "github.event.pull_request.title") {
				t.Errorf("%s run script must not interpolate github.event.pull_request.title directly", rel)
			}
		}
	}

	for _, req := range []string{"artifact-integrity.yml", "ai-pr-review.yml", "ai-evals.yml", "commit-lint.yml", "pr-labeler.yml", "release.yml"} {
		if !found[req] {
			t.Errorf("missing required workflow .github/workflows/%s", req)
		}
	}
}

func TestAgentsMDGeminiPartialBinAndClaudeSymlinks(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	pythonBin, err := exec.LookPath("python3")
	if err != nil {
		t.Fatalf("python3 not found on PATH: %v", err)
	}
	scriptPath := filepath.Join(root, ".sdlc", "scripts", "check_agents_md.py")

	// Build hermetic temp repo symlinking real top-level dirs (including scripts/) + partial bin/kais.
	tmp := t.TempDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("readdir %s: %v", root, err)
	}
	skipEntries := map[string]bool{
		".git":      true,
		"bin":       true,
		"dist":      true,
		"execs":     true,
		"reference": true,
		"GEMINI.md": true,
		"README.md": true,
		"AGENTS.md": true,
		"CLAUDE.md": true,
	}
	for _, e := range entries {
		if skipEntries[e.Name()] {
			continue
		}
		if err := os.Symlink(filepath.Join(root, e.Name()), filepath.Join(tmp, e.Name())); err != nil {
			t.Fatalf("symlink %s: %v", e.Name(), err)
		}
	}
	for _, doc := range []string{"AGENTS.md", "CLAUDE.md", "GEMINI.md", "README.md"} {
		if err := os.WriteFile(filepath.Join(tmp, doc), []byte(readRepoFile(t, doc)), 0o600); err != nil {
			t.Fatalf("copy %s: %v", doc, err)
		}
	}
	// Simulate partial local build: bin/kais exists, bin/kais-cli does not.
	if err := os.MkdirAll(filepath.Join(tmp, "bin"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "bin", "kais"), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1", "GIT_CEILING_DIRECTORIES="+filepath.Dir(tmp))

	// (a) Real AGENTS.md, CLAUDE.md, GEMINI.md, README.md pass even with partial bin/kais.
	out, code, runErr := runExternalCmd(tmp, env, pythonBin, "-B", scriptPath, "--repo", tmp)
	if runErr != nil || code != 0 {
		t.Fatalf("check_agents_md.py failed on hermetic partial-bin repo (code=%d, err=%v):\n%s", code, runErr, out)
	}
	if !strings.Contains(out, "4 files checked") {
		t.Errorf("expected check_agents_md.py to check 4 files (including GEMINI.md), got:\n%s", out)
	}

	// (b) Planted stale GEMINI.md citing `scripts/agent_guard.py` MUST fail.
	staleGemini := "# Stale GEMINI.md\n\nSee `AGENTS.md` and `scripts/agent_guard.py`.\n"
	if err := os.WriteFile(filepath.Join(tmp, "GEMINI.md"), []byte(staleGemini), 0o600); err != nil {
		t.Fatal(err)
	}
	failOut, failCode, failErr := runExternalCmd(tmp, env, pythonBin, "-B", scriptPath, "--repo", tmp)
	if failErr == nil || failCode == 0 {
		t.Fatalf("check_agents_md.py did not fail on stale GEMINI.md:\n%s", failOut)
	}
	if !strings.Contains(failOut, "GEMINI.md") || !strings.Contains(failOut, "scripts/agent_guard.py") {
		t.Errorf("expected failure mentioning GEMINI.md and scripts/agent_guard.py, got:\n%s", failOut)
	}

	// Verify GEMINI.md thin adapter contract & AGENTS.md alignment.
	gemini := readRepoFile(t, "GEMINI.md")
	if !strings.Contains(gemini, "AGENTS.md") {
		t.Errorf("GEMINI.md must defer to AGENTS.md")
	}
	for _, tok := range []string{"kaiscore", "SafeProjection", "observe", "depguard", "make verify"} {
		if !strings.Contains(gemini, tok) {
			t.Errorf("GEMINI.md missing required firewall token %q", tok)
		}
	}
	agents := readRepoFile(t, "AGENTS.md")
	if strings.Contains(agents, "Path C spike evaluation") {
		t.Errorf("AGENTS.md still contains stale Path C spike evaluation prose")
	}
	if !strings.Contains(agents, "charm.land") {
		t.Errorf("AGENTS.md Rule 1 missing charm.land")
	}

	// Verify .gitignore symlink tracking via git check-ignore --no-index and symlink targets.
	gitBin, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("git not found on PATH: %v", err)
	}
	for _, tc := range []struct {
		rel        string
		wantTarget string
	}{
		{rel: ".claude/skills", wantTarget: "../.agents/skills"},
		{rel: ".claude/agents", wantTarget: "../.agents/agents"},
	} {
		outIgn, codeIgn, _ := runExternalCmd(root, nil, gitBin, "check-ignore", "--no-index", tc.rel)
		if codeIgn != 1 {
			t.Errorf("git check-ignore --no-index %s exited %d (want 1 = not ignored): %s", tc.rel, codeIgn, outIgn)
		}
		info, lstatErr := os.Lstat(filepath.Join(root, tc.rel))
		if lstatErr != nil {
			t.Fatalf("lstat %s: %v", tc.rel, lstatErr)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("%s is not a symlink (mode=%v)", tc.rel, info.Mode())
		}
		target, rlErr := os.Readlink(filepath.Join(root, tc.rel))
		if rlErr != nil || target != tc.wantTarget {
			t.Errorf("readlink %s = %q (err=%v), want %q", tc.rel, target, rlErr, tc.wantTarget)
		}
	}
	if outLocal, codeLocal, _ := runExternalCmd(root, nil, gitBin, "check-ignore", "--no-index", ".claude/settings.local.json"); codeLocal != 0 {
		t.Errorf(".claude/settings.local.json must stay ignored (code=%d): %s", codeLocal, outLocal)
	}
}

func stripMarkdownCode(src string) string {
	var out strings.Builder
	inFence := false
	fenceChar := byte(0)
	for _, line := range strings.Split(src, "\n") {
		trimmed := strings.TrimSpace(line)
		if !inFence {
			if strings.HasPrefix(trimmed, "```") {
				inFence = true
				fenceChar = '`'
				continue
			}
			if strings.HasPrefix(trimmed, "~~~") {
				inFence = true
				fenceChar = '~'
				continue
			}
		} else {
			if (fenceChar == '`' && strings.HasPrefix(trimmed, "```")) || (fenceChar == '~' && strings.HasPrefix(trimmed, "~~~")) {
				inFence = false
				fenceChar = 0
			}
			continue
		}
		// Strip inline backtick spans on non-fenced lines.
		var clean strings.Builder
		inTick := false
		for i := 0; i < len(line); i++ {
			if line[i] == '`' {
				inTick = !inTick
				continue
			}
			if !inTick {
				clean.WriteByte(line[i])
			}
		}
		out.WriteString(clean.String())
		out.WriteByte('\n')
	}
	return out.String()
}

func TestMarkdownLinksHomePathRegexAndActiveDocsHygiene(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	linkRe := regexp.MustCompile(`!?\[[^\]]*\]\(([^)\s]+)`)
	homePathRe := regexp.MustCompile(`/(Users|home)/[A-Za-z0-9_][A-Za-z0-9._-]*`)
	deprecatedRe := regexp.MustCompile(`(?i)\b(gemini-[12]\.[05]|palm-?2|claude-(?:1|2|3(?:\.[057])?|opus-4|sonnet-4|haiku-4)|argon-[abc]|argon-sum)\b`)

	skipDirs := map[string]bool{
		".git":        true,
		"reference":   true,
		".codegraph":  true,
		"bin":         true,
		"dist":        true,
		"execs":       true,
		"__pycache__": true,
	}

	// (a) Relative Markdown link validation across all *.md files outside docs/templates/*.template.md.
	walkErr := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipDirs[d.Name()] {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		rel = filepath.ToSlash(rel)
		if strings.HasPrefix(rel, "docs/templates/") && strings.HasSuffix(rel, ".template.md") {
			return nil
		}
		data, readErr := os.ReadFile(path) //nolint:gosec // test walks repository markdown files under verified repoRoot
		if readErr != nil {
			return readErr
		}
		stripped := stripMarkdownCode(string(data))
		for _, m := range linkRe.FindAllStringSubmatch(stripped, -1) {
			target := m[1]
			if target == "" || strings.HasPrefix(target, "#") ||
				strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") ||
				strings.HasPrefix(target, "mailto:") {
				continue
			}
			if idx := strings.IndexByte(target, '#'); idx >= 0 {
				target = target[:idx]
			}
			if target == "" {
				continue
			}
			resolved := filepath.Clean(filepath.Join(filepath.Dir(path), filepath.FromSlash(target)))
			relResolved, rErr := filepath.Rel(root, resolved)
			if rErr != nil || strings.HasPrefix(relResolved, "..") {
				t.Errorf("%s: relative link %q escapes repo root", rel, m[1])
				continue
			}
			if _, statErr := os.Stat(resolved); statErr != nil {
				t.Errorf("%s: broken relative link %q (resolved %s)", rel, m[1], filepath.ToSlash(relResolved))
			}
		}
		return nil
	})
	if walkErr != nil {
		t.Fatalf("walk markdown files: %v", walkErr)
	}

	// (b) Home-path regex, file-URI, and deprecated-model scan across all non-binary files in .claude/, .agents/, docs/.
	for _, sub := range []string{".claude", ".agents", "docs"} {
		base := filepath.Join(root, sub)
		if _, statErr := os.Stat(base); statErr != nil {
			continue
		}
		if err := filepath.WalkDir(base, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if skipDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			data, readErr := os.ReadFile(path) //nolint:gosec // test audits non-binary files inside .claude/.agents/docs under repoRoot
			if readErr != nil {
				return readErr
			}
			probe := data
			if len(probe) > 8192 {
				probe = probe[:8192]
			}
			if bytes.IndexByte(probe, 0) >= 0 {
				return nil // skip binary files matching git grep -I
			}
			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}
			rel = filepath.ToSlash(rel)
			text := string(data)
			if hit := homePathRe.FindString(text); hit != "" {
				t.Errorf("%s: workstation home path leak %q", rel, hit)
			}
			if strings.Contains(text, "file://") {
				t.Errorf("%s: local file-URI leak", rel)
			}
			if hit := deprecatedRe.FindString(text); hit != "" {
				t.Errorf("%s: deprecated model slug %q", rel, hit)
			}
			return nil
		}); err != nil {
			t.Fatalf("walk %s: %v", sub, err)
		}
	}

	// (c) Active docs hygiene assertions (Spec §3.4).
	report := readRepoFile(t, "docs/references/kais_architecture_and_roadmap_report.md")
	reportLines := strings.Split(report, "\n")
	reportTop := strings.Join(reportLines[:min(15, len(reportLines))], "\n")
	if !strings.Contains(reportTop, "[!NOTE]") || !strings.Contains(strings.ToLower(reportTop), "archived") {
		t.Errorf("kais_architecture_and_roadmap_report.md missing top archival [!NOTE] banner")
	}
	if !strings.Contains(report, "Baseline Verification") {
		t.Errorf("kais_architecture_and_roadmap_report.md altered historical body")
	}

	readme := readRepoFile(t, "README.md")
	for _, want := range []string{"brew install cc4i/tap/kais", "kais.yaml", "mode: safe-projection", "LICENSE", "Apache-2.0", "v3.0"} {
		if !strings.Contains(readme, want) {
			t.Errorf("README.md missing %q", want)
		}
	}
	for _, stale := range []string{"Path C vs Path D", "Phase 0+", "`bin/"} {
		if strings.Contains(readme, stale) {
			t.Errorf("README.md contains stale or partial-bin fragment %q", stale)
		}
	}
	// Validate the README.md kais.yaml quickstart snippet against the live JSON Schema via config.Load.
	yamlBlockRe := regexp.MustCompile("(?s)```yaml\\n(.*?)\\n```")
	yamlMatch := yamlBlockRe.FindStringSubmatch(readme)
	if len(yamlMatch) < 2 || !strings.Contains(yamlMatch[1], "apiVersion: kais.io/v1alpha1") {
		t.Fatalf("README.md missing fenced yaml kais.yaml quickstart snippet")
	}
	readmeCfgDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(readmeCfgDir, "kais.yaml"), []byte(yamlMatch[1]+"\n"), 0o600); err != nil {
		t.Fatalf("write README quickstart kais.yaml: %v", err)
	}
	loadedCfg, loadErr := config.Load(config.LoadOptions{ConfigDir: readmeCfgDir})
	if loadErr != nil {
		t.Errorf("README.md kais.yaml snippet failed schema validation via config.Load: %v", loadErr)
	} else if string(loadedCfg.Redaction.Mode) != "safe-projection" {
		t.Errorf("README.md kais.yaml redaction.mode = %q, want safe-projection", loadedCfg.Redaction.Mode)
	}

	checks := []struct {
		file      string
		mustHave  []string
		mustAvoid []string
	}{
		{
			file:      "docs/references/README.md",
			mustHave:  []string{"v3.0"},
			mustAvoid: []string{"(v2.1)", "Path C"},
		},
		{
			file:      "docs/references/lessons.md",
			mustHave:  []string{"CLAUDE.md", "GEMINI.md"},
			mustAvoid: []string{"DSH.md"},
		},
		{
			file:      "docs/reviews/README.md",
			mustHave:  []string{"docs/REVIEW.md"},
			mustAvoid: []string{"`REVIEW.md`"},
		},
		{
			file:      "docs/REVIEW.md",
			mustHave:  []string{"kaiscore", "SafeProjection", "observe", "depguard", "make verify", "YYYY-MM-DD-"},
			mustAvoid: []string{"docs/plans/NNN-", "docs/reviews/NNN-"},
		},
		{
			file:      "docs/architecture/SCALING_AND_CODEGRAPH.md",
			mustHave:  []string{"../../.sdlc/scripts/verify.sh", "kaiscore/", "YYYY-MM-DD-"},
			mustAvoid: []string{"../../scripts/verify.sh", "ReviewAgent.review_files", "src/models/", "src/cli.py", "docs/plans/NNN-"},
		},
		{
			file:      ".agents/agents/verifier.md",
			mustHave:  []string{"check_agents_md.py"},
			mustAvoid: []string{"agent_surfaces.py check"},
		},
		{
			file:      ".agents/agents/architect.md",
			mustHave:  []string{"kaiscore/"},
			mustAvoid: []string{"`src/`"},
		},
		{
			file:      ".agents/skills/verifier-loop/SKILL.md",
			mustHave:  []string{"./.sdlc/scripts/verify.sh"},
			mustAvoid: []string{"./scripts/verify.sh"},
		},
		{
			file:      ".agents/skills/pr-review/SKILL.md",
			mustHave:  []string{"make verify", "ai-pr-review.yml"},
			mustAvoid: []string{"make review-pr", "src.cli"},
		},
		{
			file:      ".agents/skills/intent-capture/SKILL.md",
			mustHave:  []string{"docs/intent/YYYY-MM-DD-"},
			mustAvoid: []string{"docs/intent/NNN-"},
		},
		{
			file:      ".agents/skills/spec-architect/SKILL.md",
			mustHave:  []string{"docs/specs/YYYY-MM-DD-"},
			mustAvoid: []string{"docs/specs/NNN-", "docs/intent/NNN-"},
		},
		{
			file:      ".agents/skills/drift-report/SKILL.md",
			mustHave:  []string{"kaiscore/"},
			mustAvoid: []string{"src/"},
		},
	}
	for _, c := range checks {
		body := readRepoFile(t, c.file)
		for _, want := range c.mustHave {
			if !strings.Contains(body, want) {
				t.Errorf("%s missing expected text %q", c.file, want)
			}
		}
		for _, avoid := range c.mustAvoid {
			if strings.Contains(body, avoid) {
				t.Errorf("%s still contains stale text %q", c.file, avoid)
			}
		}
	}
}

func TestM007EvalsManifestBumpSafeAndAnchoredHygiene(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	pythonBin, err := exec.LookPath("python3")
	if err != nil {
		t.Fatalf("python3 not found on PATH: %v", err)
	}

	// Verify all 6 Milestone 007 eval IDs exist in evals/eval-config.json (47 total).
	var evalCfg struct {
		Evals []struct {
			ID string `json:"id"`
		} `json:"evals"`
	}
	if err := json.Unmarshal([]byte(readRepoFile(t, "evals/eval-config.json")), &evalCfg); err != nil {
		t.Fatalf("parse evals/eval-config.json: %v", err)
	}
	if len(evalCfg.Evals) != 47 {
		t.Errorf("evals/eval-config.json count = %d, want 47", len(evalCfg.Evals))
	}
	haveIDs := make(map[string]bool, len(evalCfg.Evals))
	for _, ev := range evalCfg.Evals {
		haveIDs[ev.ID] = true
	}
	for _, reqID := range []string{
		"eval-release-goreleaser",
		"eval-release-please",
		"eval-release-workflows",
		"eval-release-commit-lint",
		"eval-release-version-wiring",
		"eval-release-docs-hygiene",
	} {
		if !haveIDs[reqID] {
			t.Errorf("evals/eval-config.json missing required Milestone 007 eval %q", reqID)
		}
	}

	// Build hermetic temp repo with real evals/{run_evals.py,eval-config.json,manifest.json} and bumped 0.2.0 manifest.
	tmp := t.TempDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("readdir %s: %v", root, err)
	}
	skipEntries := map[string]bool{
		".git":                          true,
		"bin":                           true,
		"dist":                          true,
		"execs":                         true,
		"reference":                     true,
		"evals":                         true,
		".release-please-manifest.json": true,
		"GEMINI.md":                     true,
	}
	for _, e := range entries {
		if skipEntries[e.Name()] {
			continue
		}
		if err := os.Symlink(filepath.Join(root, e.Name()), filepath.Join(tmp, e.Name())); err != nil {
			t.Fatalf("symlink %s: %v", e.Name(), err)
		}
	}
	if err := os.MkdirAll(filepath.Join(tmp, "evals"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"run_evals.py", "eval-config.json", "manifest.json"} {
		body := readRepoFile(t, filepath.Join("evals", f))
		if err := os.WriteFile(filepath.Join(tmp, "evals", f), []byte(body), 0o600); err != nil {
			t.Fatalf("copy evals/%s: %v", f, err)
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, ".release-please-manifest.json"), []byte("{\n  \".\": \"0.2.0\"\n}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	baseGemini := readRepoFile(t, "GEMINI.md")
	if err := os.WriteFile(filepath.Join(tmp, "GEMINI.md"), []byte(baseGemini), 0o600); err != nil {
		t.Fatal(err)
	}

	env := append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	runner := filepath.Join(tmp, "evals", "run_evals.py")

	// (a) Full suite passes 47/47 + SHA-256 lock + 3/3 mutants against bumped 0.2.0 manifest.
	out, code, runErr := runExternalCmd(tmp, env, pythonBin, "-B", runner)
	if runErr != nil || code != 0 {
		t.Fatalf("hermetic run_evals.py failed against 0.2.0 manifest (code=%d, err=%v):\n%s", code, runErr, out)
	}
	for _, want := range []string{"47 Passed, 0 Failed", "3/3 planted-fault mutant(s) caught"} {
		if !strings.Contains(out, want) {
			t.Errorf("hermetic run_evals.py output missing %q:\n%s", want, out)
		}
	}

	// (b) Negative control: planting stale ./scripts/verify.sh & sdlc-guard.json in tmpDir/GEMINI.md MUST fail.
	plantedBad := baseGemini + "\nLegacy drift: `./scripts/verify.sh` and `sdlc-guard.json`.\n"
	if err := os.WriteFile(filepath.Join(tmp, "GEMINI.md"), []byte(plantedBad), 0o600); err != nil {
		t.Fatal(err)
	}
	badOut, badCode, badErr := runExternalCmd(tmp, env, pythonBin, "-B", runner)
	if badErr == nil || badCode == 0 {
		t.Fatalf("hermetic run_evals.py did not catch planted stale tokens in tmpDir/GEMINI.md:\n%s", badOut)
	}
	if !strings.Contains(badOut, "./scripts/verify.sh") || !strings.Contains(badOut, "sdlc-guard.json") {
		t.Errorf("expected planted stale token errors in output:\n%s", badOut)
	}

	// Anchored positive control: valid .sdlc/scripts/verify.sh MUST pass.
	plantedGood := baseGemini + "\nValid script reference: `.sdlc/scripts/verify.sh`.\n"
	if err := os.WriteFile(filepath.Join(tmp, "GEMINI.md"), []byte(plantedGood), 0o600); err != nil {
		t.Fatal(err)
	}
	goodOut, goodCode, goodErr := runExternalCmd(tmp, env, pythonBin, "-B", runner)
	if goodErr != nil || goodCode != 0 {
		t.Fatalf("hermetic run_evals.py false-failed on valid .sdlc/scripts/verify.sh (code=%d, err=%v):\n%s", goodCode, goodErr, goodOut)
	}
}
