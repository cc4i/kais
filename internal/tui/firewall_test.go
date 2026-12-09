package tui_test

import (
	"fmt"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/cc4i/kais/internal/tui"
	"github.com/cc4i/kais/kaiscore/pkg/orchestrator"
)

// Compile-time check that *orchestrator.Orchestrator satisfies tui.Dispatcher.
var _ tui.Dispatcher = (*orchestrator.Orchestrator)(nil)

type firewallViolation struct {
	rule       string
	file       string
	importPath string
}

func (v firewallViolation) String() string {
	return fmt.Sprintf("%s violated by %s importing %q", v.rule, v.file, v.importPath)
}

func hasImportPrefix(imp, prefix string) bool {
	return imp == prefix || strings.HasPrefix(imp, prefix+"/")
}

func checkRootImports(relPath string, imports []string) []firewallViolation {
	rel := filepath.ToSlash(relPath)
	var violations []firewallViolation

	inInternal := strings.HasPrefix(rel, "internal/")
	inCmd := strings.HasPrefix(rel, "cmd/")
	inTUI := strings.HasPrefix(rel, "internal/tui/")

	sharedDenied := []struct {
		prefix string
		rule   string
	}{
		{prefix: "k8s.io", rule: "Rule 2 (zero k8s.io/* imports in internal/cmd)"},
		{prefix: "google.golang.org/adk", rule: "Rule 3 (zero adk imports in internal/cmd)"},
		{prefix: "google.golang.org/genai", rule: "Rule 3 (zero genai imports in internal/cmd)"},
		{prefix: "github.com/derailed", rule: "Rule 1 (zero derailed imports in internal/cmd)"},
	}

	tuiDenied := []struct {
		prefix string
		rule   string
	}{
		{prefix: "github.com/cc4i/kais/kaiscore/pkg/k8s", rule: "TUI boundary (zero kaiscore/pkg/k8s in internal/tui)"},
		{prefix: "github.com/cc4i/kais/kaiscore/pkg/agent", rule: "TUI boundary (zero kaiscore/pkg/agent in internal/tui)"},
		{prefix: "github.com/cc4i/kais/kaiscore/pkg/remote", rule: "TUI boundary (zero kaiscore/pkg/remote in internal/tui)"},
	}

	for _, imp := range imports {
		if inInternal || inCmd {
			for _, denied := range sharedDenied {
				if hasImportPrefix(imp, denied.prefix) {
					violations = append(violations, firewallViolation{
						rule:       denied.rule,
						file:       rel,
						importPath: imp,
					})
				}
			}
		}
		if inTUI {
			for _, denied := range tuiDenied {
				if hasImportPrefix(imp, denied.prefix) {
					violations = append(violations, firewallViolation{
						rule:       denied.rule,
						file:       rel,
						importPath: imp,
					})
				}
			}
		}
	}
	return violations
}

func repoRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// .../internal/tui/firewall_test.go -> .../<repoRoot>
	return filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
}

func scanSubtree(root, relSubtree string) (int, []firewallViolation, error) {
	dir := filepath.Join(root, relSubtree)
	if _, err := os.Stat(dir); err != nil {
		return 0, nil, err
	}

	fset := token.NewFileSet()
	var violations []firewallViolation
	scanned := 0

	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			if d.Name() == ".git" || d.Name() == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		scanned++
		fileAST, parseErr := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if parseErr != nil {
			return parseErr
		}
		imports := make([]string, 0, len(fileAST.Imports))
		for _, spec := range fileAST.Imports {
			unquoted, unqErr := strconv.Unquote(spec.Path.Value)
			if unqErr != nil {
				return unqErr
			}
			imports = append(imports, unquoted)
		}
		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return relErr
		}
		violations = append(violations, checkRootImports(rel, imports)...)
		return nil
	})
	return scanned, violations, err
}

func TestRootArchitecturalFirewall(t *testing.T) {
	t.Parallel()

	root := repoRoot(t)
	scannedInternal, violationsInternal, err := scanSubtree(root, "internal")
	if err != nil {
		t.Fatalf("scanning internal/ failed: %v", err)
	}
	if scannedInternal == 0 {
		t.Fatal("expected scannedInternal > 0")
	}

	var allViolations []firewallViolation
	allViolations = append(allViolations, violationsInternal...)

	scannedCmd, violationsCmd, cmdErr := scanSubtree(root, "cmd")
	if cmdErr != nil {
		t.Fatalf("scanning cmd/ failed: %v", cmdErr)
	}
	if scannedCmd == 0 {
		t.Fatal("expected scannedCmd > 0")
	}
	allViolations = append(allViolations, violationsCmd...)

	for _, v := range allViolations {
		t.Errorf("root architectural firewall failure: %s", v)
	}
}

func TestRootFirewallRejectsProhibitedImports(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		relPath   string
		src       string
		wantCount int
	}{
		{
			name:      "internal/tui rejects k8s.io/api",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "k8s.io/api/core/v1"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui rejects k8s.io/client-go",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "k8s.io/client-go/rest"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui rejects k8s.io/apimachinery",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "k8s.io/apimachinery/pkg/runtime/schema"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui rejects google.golang.org/adk",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "google.golang.org/adk/v2/agent"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui rejects google.golang.org/genai",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "google.golang.org/genai"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui rejects github.com/derailed",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "github.com/derailed/k9s/internal/dao"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui rejects kaiscore/pkg/k8s",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "github.com/cc4i/kais/kaiscore/pkg/k8s"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui rejects kaiscore/pkg/agent",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "github.com/cc4i/kais/kaiscore/pkg/agent"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui rejects kaiscore/pkg/remote",
			relPath:   "internal/tui/bad.go",
			src:       `package tui; import _ "github.com/cc4i/kais/kaiscore/pkg/remote"`,
			wantCount: 1,
		},
		{
			name:      "internal/tui permits engine, orchestrator, and bubbletea/v2",
			relPath:   "internal/tui/good.go",
			src:       `package tui; import (_ "github.com/cc4i/kais/kaiscore/pkg/engine"; _ "github.com/cc4i/kais/kaiscore/pkg/orchestrator"; _ "charm.land/bubbletea/v2")`,
			wantCount: 0,
		},
		{
			name:      "cmd/kais-tui rejects k8s.io/apimachinery",
			relPath:   "cmd/kais-tui/bad.go",
			src:       `package main; import _ "k8s.io/apimachinery/pkg/apis/meta/v1"`,
			wantCount: 1,
		},
		{
			name:      "cmd/kais-tui rejects k8s.io/client-go",
			relPath:   "cmd/kais-tui/bad.go",
			src:       `package main; import _ "k8s.io/client-go/tools/clientcmd"`,
			wantCount: 1,
		},
		{
			name:      "cmd/kais-tui rejects google.golang.org/adk",
			relPath:   "cmd/kais-tui/bad.go",
			src:       `package main; import _ "google.golang.org/adk/v2/agent"`,
			wantCount: 1,
		},
		{
			name:      "cmd/kais-tui rejects google.golang.org/genai",
			relPath:   "cmd/kais-tui/bad.go",
			src:       `package main; import _ "google.golang.org/genai"`,
			wantCount: 1,
		},
		{
			name:      "cmd/kais-tui rejects github.com/derailed",
			relPath:   "cmd/kais-tui/bad.go",
			src:       `package main; import _ "github.com/derailed/tview"`,
			wantCount: 1,
		},
		{
			name:      "cmd/kais-tui permits wiring kaiscore/pkg/{k8s,agent,orchestrator}, internal/tui, and cobra",
			relPath:   "cmd/kais-tui/good.go",
			src:       `package main; import (_ "github.com/cc4i/kais/kaiscore/pkg/k8s"; _ "github.com/cc4i/kais/kaiscore/pkg/agent"; _ "github.com/cc4i/kais/kaiscore/pkg/orchestrator"; _ "github.com/cc4i/kais/internal/tui"; _ "github.com/spf13/cobra")`,
			wantCount: 0,
		},
	}

	fset := token.NewFileSet()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fileAST, err := parser.ParseFile(fset, tc.relPath, tc.src, parser.ImportsOnly)
			if err != nil {
				t.Fatalf("parse fixture: %v", err)
			}
			imports := make([]string, 0, len(fileAST.Imports))
			for _, spec := range fileAST.Imports {
				unquoted, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					t.Fatalf("unquote: %v", err)
				}
				imports = append(imports, unquoted)
			}
			got := checkRootImports(tc.relPath, imports)
			if len(got) != tc.wantCount {
				t.Errorf("checkRootImports(%s) = %d violations (%v), want %d", tc.relPath, len(got), got, tc.wantCount)
			}
		})
	}
}
