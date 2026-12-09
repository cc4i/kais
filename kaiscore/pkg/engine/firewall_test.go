package engine_test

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
)

type firewallViolation struct {
	rule       string
	file       string
	importPath string
}

func (v firewallViolation) String() string {
	return fmt.Sprintf("%s violated by %s importing %q", v.rule, v.file, v.importPath)
}

func checkImports(relPath string, imports []string) []firewallViolation {
	rel := filepath.ToSlash(relPath)
	var violations []firewallViolation

	rule1Denied := []string{
		"github.com/derailed/k9s",
		"github.com/derailed/tview",
		"github.com/derailed/tcell",
		"github.com/charmbracelet",
		"charm.land",
	}
	rule2Denied := []string{
		"k8s.io/api",
		"k8s.io/client-go",
	}
	rule3Denied := []string{
		"google.golang.org/adk",
		"google.golang.org/genai",
	}

	inK8sBoundary := strings.HasPrefix(rel, "pkg/k8s/") || strings.HasPrefix(rel, "pkg/remote/")
	inAgentBoundary := strings.HasPrefix(rel, "pkg/agent/")
	inOrchestratorBoundary := strings.HasPrefix(rel, "pkg/orchestrator/")
	isTestFile := strings.HasSuffix(rel, "_test.go")

	// Binary budget: production pkg/k8s files stay on dynamic + rest + clientcmd + tools/cache.
	k8sUmbrellaDenied := []string{
		"k8s.io/client-go/kubernetes",
		"k8s.io/client-go/discovery",
		"k8s.io/client-go/dynamic/dynamicinformer",
	}

	for _, imp := range imports {
		if inAgentBoundary && hasImportPrefix(imp, "github.com/cc4i/kais/kaiscore/pkg/orchestrator") {
			violations = append(violations, firewallViolation{rule: "Layering (pkg/agent must not import pkg/orchestrator)", file: rel, importPath: imp})
		}
		if inOrchestratorBoundary && hasImportPrefix(imp, "github.com/cc4i/kais/kaiscore/pkg/agent") {
			violations = append(violations, firewallViolation{rule: "Layering (pkg/orchestrator must not import pkg/agent)", file: rel, importPath: imp})
		}
		if inOrchestratorBoundary && hasImportPrefix(imp, "github.com/cc4i/kais/kaiscore/pkg/doctor") {
			violations = append(violations, firewallViolation{rule: "Layering (pkg/orchestrator must not import pkg/doctor)", file: rel, importPath: imp})
		}
		if hasImportPrefix(imp, "helm.sh/helm/v3") || hasImportPrefix(imp, "github.com/aws/aws-sdk-go-v2") || (hasImportPrefix(imp, "cloud.google.com/go/compute") && !hasImportPrefix(imp, "cloud.google.com/go/compute/metadata")) {
			violations = append(violations, firewallViolation{rule: "Binary budget (zero Helm/cloud SDK imports)", file: rel, importPath: imp})
		}
		if strings.HasPrefix(rel, "pkg/k8s/") && hasImportPrefix(imp, "github.com/cc4i/kais/kaiscore/pkg/remote") {
			violations = append(violations, firewallViolation{rule: "Layering (pkg/k8s must not import pkg/remote)", file: rel, importPath: imp})
		}
		if strings.HasPrefix(rel, "pkg/remote/") && hasImportPrefix(imp, "github.com/cc4i/kais/kaiscore/pkg/k8s") {
			violations = append(violations, firewallViolation{rule: "Layering (pkg/remote must not import pkg/k8s)", file: rel, importPath: imp})
		}
		if inK8sBoundary && !isTestFile {
			for _, denied := range k8sUmbrellaDenied {
				if hasImportPrefix(imp, denied) {
					violations = append(violations, firewallViolation{rule: "Binary budget (lean pkg/k8s and pkg/remote imports)", file: rel, importPath: imp})
				}
			}
		}
		for _, denied := range rule1Denied {
			if hasImportPrefix(imp, denied) {
				violations = append(violations, firewallViolation{rule: "Rule 1 (kaiscore isolation)", file: rel, importPath: imp})
			}
		}
		if strings.HasPrefix(rel, "pkg/") && !inK8sBoundary {
			for _, denied := range rule2Denied {
				if hasImportPrefix(imp, denied) {
					violations = append(violations, firewallViolation{rule: "Rule 2 (k8s.io boundary)", file: rel, importPath: imp})
				}
			}
		}
		if strings.HasPrefix(rel, "pkg/") && hasImportPrefix(imp, "github.com/spf13/cobra") {
			violations = append(violations, firewallViolation{rule: "CLI boundary (zero cobra in pkg/)", file: rel, importPath: imp})
		}
		if !inAgentBoundary {
			for _, denied := range rule3Denied {
				if hasImportPrefix(imp, denied) {
					violations = append(violations, firewallViolation{rule: "Rule 3 (adk/genai encapsulation)", file: rel, importPath: imp})
				}
			}
		}
	}
	return violations
}

func hasImportPrefix(imp, prefix string) bool {
	return imp == prefix || strings.HasPrefix(imp, prefix+"/")
}

func kaiscoreRoot(t *testing.T) string {
	t.Helper()
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	// .../kaiscore/pkg/engine/firewall_test.go -> .../kaiscore
	return filepath.Clean(filepath.Join(filepath.Dir(thisFile), "..", ".."))
}

func TestArchitecturalFirewallOnKaiscoreSource(t *testing.T) {
	t.Parallel()

	root := kaiscoreRoot(t)
	fset := token.NewFileSet()
	var violations []firewallViolation
	scanned := 0

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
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
		var imports []string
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
		violations = append(violations, checkImports(rel, imports)...)
		return nil
	})
	if err != nil {
		t.Fatalf("walking kaiscore failed: %v", err)
	}
	if scanned == 0 {
		t.Fatal("expected to scan at least one .go file in kaiscore")
	}
	for _, v := range violations {
		t.Errorf("architectural firewall failure: %s", v)
	}
}

func TestKaiscoreGoModContainsZeroProhibitedModules(t *testing.T) {
	t.Parallel()

	goModPath := filepath.Join(kaiscoreRoot(t), "go.mod")
	data, err := os.ReadFile(goModPath) //nolint:gosec // test verifies repository go.mod
	if err != nil {
		t.Fatalf("reading kaiscore/go.mod: %v", err)
	}
	content := string(data)
	prohibitedPrefixes := []string{
		"github.com/derailed/k9s",
		"github.com/derailed/tview",
		"github.com/derailed/tcell",
		"github.com/charmbracelet",
		"charm.land",
		"helm.sh/helm/v3",
		"github.com/aws/aws-sdk-go-v2",
	}
	prohibitedExact := map[string]bool{
		"cloud.google.com/go/compute": true,
	}
	for _, rawLine := range strings.Split(content, "\n") {
		fields := strings.Fields(rawLine)
		if len(fields) == 0 {
			continue
		}
		mod := fields[0]
		if mod == "require" && len(fields) >= 2 {
			mod = fields[1]
		}
		if prohibitedExact[mod] {
			t.Errorf("kaiscore/go.mod must not depend on prohibited module %q", mod)
		}
		for _, prefix := range prohibitedPrefixes {
			if hasImportPrefix(mod, prefix) {
				t.Errorf("kaiscore/go.mod must not depend on prohibited module %q (matched prefix %q)", mod, prefix)
			}
		}
	}
}

func TestFirewallRejectsProhibitedImports(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		relPath   string
		src       string
		wantCount int
	}{
		{
			name:      "Rule 1 rejects derailed/k9s in pkg/engine",
			relPath:   "pkg/engine/bad.go",
			src:       `package engine; import _ "github.com/derailed/k9s/internal/dao"`,
			wantCount: 1,
		},
		{
			name:      "Rule 1 rejects charmbracelet bubbletea in pkg/config",
			relPath:   "pkg/config/bad.go",
			src:       `package config; import _ "github.com/charmbracelet/bubbletea"`,
			wantCount: 1,
		},
		{
			name:      "Rule 1 rejects charm.land/bubbletea/v2 in pkg/engine",
			relPath:   "pkg/engine/bad.go",
			src:       `package engine; import _ "charm.land/bubbletea/v2"`,
			wantCount: 1,
		},
		{
			name:      "Rule 2 rejects k8s.io/client-go in pkg/config",
			relPath:   "pkg/config/bad.go",
			src:       `package config; import _ "k8s.io/client-go/kubernetes"`,
			wantCount: 1,
		},
		{
			name:      "Rule 2 permits lean k8s.io/client-go/dynamic in pkg/k8s",
			relPath:   "pkg/k8s/reader.go",
			src:       `package k8s; import _ "k8s.io/client-go/dynamic"`,
			wantCount: 0,
		},
		{
			name:      "Binary budget rejects umbrella kubernetes clientset in non-test pkg/k8s",
			relPath:   "pkg/k8s/reader.go",
			src:       `package k8s; import _ "k8s.io/client-go/kubernetes"`,
			wantCount: 1,
		},
		{
			name:      "Binary budget rejects discovery and dynamicinformer in non-test pkg/k8s",
			relPath:   "pkg/k8s/discovery.go",
			src:       `package k8s; import (_ "k8s.io/client-go/discovery"; _ "k8s.io/client-go/dynamic/dynamicinformer")`,
			wantCount: 2,
		},
		{
			name:      "Binary budget permits fake clientsets in pkg/k8s tests",
			relPath:   "pkg/k8s/k8s_test.go",
			src:       `package k8s_test; import (_ "k8s.io/client-go/kubernetes/fake"; _ "k8s.io/client-go/discovery/fake")`,
			wantCount: 0,
		},
		{
			name:      "Rule 3 rejects adk/v2 in pkg/engine",
			relPath:   "pkg/engine/bad.go",
			src:       `package engine; import _ "google.golang.org/adk/v2/agent"`,
			wantCount: 1,
		},
		{
			name:      "Rule 3 rejects genai in pkg/config",
			relPath:   "pkg/config/bad.go",
			src:       `package config; import _ "google.golang.org/genai"`,
			wantCount: 1,
		},
		{
			name:      "Rule 3 permits adk/v2 and genai in pkg/agent",
			relPath:   "pkg/agent/runtime.go",
			src:       `package agent; import (_ "google.golang.org/adk/v2/agent"; _ "google.golang.org/genai")`,
			wantCount: 0,
		},
		{
			name:      "Layering rejects pkg/orchestrator import in pkg/agent",
			relPath:   "pkg/agent/decision.go",
			src:       `package agent; import _ "github.com/cc4i/kais/kaiscore/pkg/orchestrator"`,
			wantCount: 1,
		},
		{
			name:      "CLI boundary rejects cobra in pkg/orchestrator",
			relPath:   "pkg/orchestrator/bad.go",
			src:       `package orchestrator; import _ "github.com/spf13/cobra"`,
			wantCount: 1,
		},
		{
			name:      "CLI boundary permits cobra in cmd/kais-cli",
			relPath:   "cmd/kais-cli/root.go",
			src:       `package main; import _ "github.com/spf13/cobra"`,
			wantCount: 0,
		},
		{
			name:      "Binary budget rejects umbrella kubernetes clientset in non-test pkg/remote",
			relPath:   "pkg/remote/exec.go",
			src:       `package remote; import _ "k8s.io/client-go/kubernetes"`,
			wantCount: 1,
		},
		{
			name:      "Binary budget rejects discovery and dynamicinformer in non-test pkg/remote",
			relPath:   "pkg/remote/debug.go",
			src:       `package remote; import (_ "k8s.io/client-go/discovery"; _ "k8s.io/client-go/dynamic/dynamicinformer")`,
			wantCount: 2,
		},
		{
			name:      "Binary budget permits remotecommand and portforward in non-test pkg/remote",
			relPath:   "pkg/remote/exec.go",
			src:       `package remote; import (_ "k8s.io/client-go/tools/remotecommand"; _ "k8s.io/client-go/tools/portforward")`,
			wantCount: 0,
		},
		{
			name:      "Layering rejects pkg/k8s importing pkg/remote",
			relPath:   "pkg/k8s/hubble_flows.go",
			src:       `package k8s; import _ "github.com/cc4i/kais/kaiscore/pkg/remote"`,
			wantCount: 1,
		},
		{
			name:      "Layering rejects pkg/remote importing pkg/k8s",
			relPath:   "pkg/remote/manager.go",
			src:       `package remote; import _ "github.com/cc4i/kais/kaiscore/pkg/k8s"`,
			wantCount: 1,
		},
		{
			name:      "Layering rejects pkg/agent import in pkg/orchestrator",
			relPath:   "pkg/orchestrator/bad.go",
			src:       `package orchestrator; import _ "github.com/cc4i/kais/kaiscore/pkg/agent"`,
			wantCount: 1,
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
			var imports []string
			for _, spec := range fileAST.Imports {
				unquoted, err := strconv.Unquote(spec.Path.Value)
				if err != nil {
					t.Fatalf("unquote: %v", err)
				}
				imports = append(imports, unquoted)
			}
			got := checkImports(tc.relPath, imports)
			if len(got) != tc.wantCount {
				t.Errorf("checkImports(%s) returned %d violations (%v), want %d", tc.relPath, len(got), got, tc.wantCount)
			}
		})
	}
}

func TestFirewallRejectsOrchestratorImportingAgent(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	src := `package orchestrator
import _ "github.com/cc4i/kais/kaiscore/pkg/agent"
`
	fileAST, err := parser.ParseFile(fset, "pkg/orchestrator/violation.go", src, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	var imports []string
	for _, spec := range fileAST.Imports {
		unquoted, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatalf("unquote: %v", err)
		}
		imports = append(imports, unquoted)
	}
	got := checkImports("pkg/orchestrator/violation.go", imports)
	if len(got) != 1 {
		t.Fatalf("checkImports(pkg/orchestrator/violation.go) = %v, want 1 violation", got)
	}
	if !strings.Contains(got[0].String(), "pkg/orchestrator must not import pkg/agent") {
		t.Errorf("violation message = %q, want pkg/orchestrator must not import pkg/agent", got[0].String())
	}
}

func TestFirewallRejectsOrchestratorImportingDoctor(t *testing.T) {
	t.Parallel()

	fset := token.NewFileSet()
	src := `package orchestrator
import _ "github.com/cc4i/kais/kaiscore/pkg/doctor"
`
	fileAST, err := parser.ParseFile(fset, "pkg/orchestrator/doctor_violation.go", src, parser.ImportsOnly)
	if err != nil {
		t.Fatalf("parse fixture: %v", err)
	}
	var imports []string
	for _, spec := range fileAST.Imports {
		unquoted, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatalf("unquote: %v", err)
		}
		imports = append(imports, unquoted)
	}
	got := checkImports("pkg/orchestrator/doctor_violation.go", imports)
	if len(got) != 1 {
		t.Fatalf("checkImports(pkg/orchestrator/doctor_violation.go) = %v, want 1 violation", got)
	}
	if !strings.Contains(got[0].String(), "pkg/orchestrator must not import pkg/doctor") {
		t.Errorf("violation message = %q, want pkg/orchestrator must not import pkg/doctor", got[0].String())
	}
}
