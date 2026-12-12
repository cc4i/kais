package tui_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/cc4i/kais/internal/tui"
)

func keyMsg(s string) tea.KeyPressMsg {
	switch s {
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	case "ctrl+v":
		return tea.KeyPressMsg{Code: 'v', Mod: tea.ModCtrl}
	case "ctrl+t":
		return tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}
	case "ctrl+u":
		return tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl}
	case "ctrl+d":
		return tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl}
	case "ctrl+j":
		return tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl}
	case "ctrl+y":
		return tea.KeyPressMsg{Code: 'y', Mod: tea.ModCtrl}
	case "ctrl+l":
		return tea.KeyPressMsg{Code: 'l', Mod: tea.ModCtrl}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "shift+enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift}
	case "alt+enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModAlt}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "pgup":
		return tea.KeyPressMsg{Code: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyPressMsg{Code: tea.KeyPgDown}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "alt+left":
		return tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModAlt}
	case "alt+right":
		return tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModAlt}
	case "ctrl+left":
		return tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModCtrl}
	case "ctrl+right":
		return tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModCtrl}
	case "alt+b":
		return tea.KeyPressMsg{Code: 'b', Mod: tea.ModAlt}
	case "alt+f":
		return tea.KeyPressMsg{Code: 'f', Mod: tea.ModAlt}
	case "shift+e":
		return tea.KeyPressMsg{Code: 'e', Mod: tea.ModShift}
	case "shift+i":
		return tea.KeyPressMsg{Code: 'i', Mod: tea.ModShift}
	case "shift+g":
		return tea.KeyPressMsg{Code: 'g', Mod: tea.ModShift}
	case "shift+w":
		return tea.KeyPressMsg{Code: 'w', Mod: tea.ModShift}
	case "shift+j":
		return tea.KeyPressMsg{Code: 'j', Mod: tea.ModShift}
	case "shift+k":
		return tea.KeyPressMsg{Code: 'k', Mod: tea.ModShift}
	case "shift+s":
		return tea.KeyPressMsg{Code: 's', Mod: tea.ModShift}
	case "shift+r":
		return tea.KeyPressMsg{Code: 'r', Mod: tea.ModShift}
	case "shift+n":
		return tea.KeyPressMsg{Code: 'n', Mod: tea.ModShift}
	case "shift+b":
		return tea.KeyPressMsg{Code: 'b', Mod: tea.ModShift}
	case "shift+f":
		return tea.KeyPressMsg{Code: 'f', Mod: tea.ModShift}
	case "shift+d":
		return tea.KeyPressMsg{Code: 'd', Mod: tea.ModShift}
	case "shift+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModShift}
	case "shift+u":
		return tea.KeyPressMsg{Code: 'u', Mod: tea.ModShift}
	case "shift+t":
		return tea.KeyPressMsg{Code: 't', Mod: tea.ModShift}
	default:
		r := []rune(s)[0]
		return tea.KeyPressMsg{Code: r, Text: s}
	}
}

func TestKeyMapZeroCollisionMatrix(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()

	// Assert no duplicate keys across distinct bindings within each mode group.
	assertNoDuplicateKeys := func(modeName string, bindings ...key.Binding) {
		seen := make(map[string]string)
		for _, b := range bindings {
			desc := b.Help().Key + " " + b.Help().Desc
			for _, k := range b.Keys() {
				if prev, dup := seen[k]; dup {
					t.Errorf("%s duplicate key %q across bindings %q and %q", modeName, k, prev, desc)
				}
				seen[k] = desc
			}
		}
	}

	assertNoDuplicateKeys("FocusCanvas",
		km.CtrlC, km.OverlayPayload, km.ToggleDrawer, km.CanvasEsc, km.Enter,
		km.SwitchFocus, km.PageUp, km.PageDown, km.ScrollDown, km.ScrollUp,
		km.ScrollTop, km.ScrollBottom, km.Logs, km.Describe, km.YAML,
		km.Diagnose, km.ToggleTopo, km.ToggleGraphExpand, km.ToggleGraphEdges,
		km.ToggleWrap, km.OpenColumns, km.ToggleWide, km.CycleSort, km.AllNamespaces,
		km.ToggleLive, km.Refresh, km.Chip1, km.Chip2, km.Chip3,
		km.Chip4, km.OpenCommand, km.OpenFilter, km.FocusChat, km.OverlayHelp, km.Quit,
		km.ResizeLeft, km.ResizeRight, km.CanvasResizeLeft, km.CanvasResizeRight, km.ResizeReset,
		km.Copy,
	)
	assertNoDuplicateKeys("FocusChat",
		km.CtrlC, km.OverlayPayload, km.ToggleDrawer, km.ChatEsc,
		km.Enter, km.InsertNewline, km.SwitchFocus, km.PageUp, km.PageDown,
		km.ResizeLeft, km.ResizeRight, km.Copy,
	)

	type stateExpectation struct {
		name    string
		overlay tui.OverlayKind
		focus   tui.FocusMode
		want    map[string]tui.KeyAction
	}

	matrix := []stateExpectation{
		{
			name:    "OverlayPayload",
			overlay: tui.OverlayPayload,
			focus:   tui.FocusCanvas,
			want: map[string]tui.KeyAction{
				"ctrl+c":    tui.ActionCtrlC,
				"ctrl+v":    tui.ActionOverlayClose,
				"ctrl+t":    tui.ActionIgnore,
				"ctrl+y":    tui.ActionIgnore,
				"esc":       tui.ActionOverlayClose,
				"enter":     tui.ActionIgnore,
				"tab":       tui.ActionIgnore,
				"alt+left":  tui.ActionIgnore,
				"alt+right": tui.ActionIgnore,
				"[":         tui.ActionIgnore,
				"]":         tui.ActionIgnore,
				"=":         tui.ActionIgnore,
				"pgup":      tui.ActionPageUp,
				"pgdown":    tui.ActionPageDown,
				"ctrl+u":    tui.ActionPageUp,
				"ctrl+d":    tui.ActionPageDown,
				"j":         tui.ActionScrollDown,
				"k":         tui.ActionScrollUp,
				"up":        tui.ActionScrollUp,
				"down":      tui.ActionScrollDown,
				"g":         tui.ActionScrollTop,
				"G":         tui.ActionScrollBottom,
				"shift+g":   tui.ActionScrollBottom,
				"l":         tui.ActionIgnore,
				"I":         tui.ActionIgnore,
				"shift+i":   tui.ActionIgnore,
				"?":         tui.ActionIgnore,
				"q":         tui.ActionOverlayClose,
				"a":         tui.ActionIgnore,
			},
		},
		{
			name:    "OverlayHelp",
			overlay: tui.OverlayHelp,
			focus:   tui.FocusCanvas,
			want: map[string]tui.KeyAction{
				"ctrl+c":  tui.ActionCtrlC,
				"ctrl+v":  tui.ActionIgnore,
				"ctrl+t":  tui.ActionIgnore,
				"ctrl+y":  tui.ActionIgnore,
				"esc":     tui.ActionOverlayClose,
				"enter":   tui.ActionIgnore,
				"pgup":    tui.ActionPageUp,
				"pgdown":  tui.ActionPageDown,
				"ctrl+u":  tui.ActionPageUp,
				"ctrl+d":  tui.ActionPageDown,
				"j":       tui.ActionScrollDown,
				"k":       tui.ActionScrollUp,
				"up":      tui.ActionScrollUp,
				"down":    tui.ActionScrollDown,
				"g":       tui.ActionScrollTop,
				"G":       tui.ActionScrollBottom,
				"shift+g": tui.ActionScrollBottom,
				"?":       tui.ActionOverlayClose,
				"q":       tui.ActionOverlayClose,
				"a":       tui.ActionIgnore,
			},
		},
		{
			name:    "FocusCommand",
			overlay: tui.OverlayNone,
			focus:   tui.FocusCommand,
			want: map[string]tui.KeyAction{
				"ctrl+c":      tui.ActionCtrlC,
				"ctrl+v":      tui.ActionOverlayPayload,
				"ctrl+t":      tui.ActionIgnore,
				"ctrl+y":      tui.ActionIgnore,
				"esc":         tui.ActionCancelInput,
				"enter":       tui.ActionSubmit,
				"shift+enter": tui.ActionIgnore,
				"alt+enter":   tui.ActionIgnore,
				"ctrl+j":      tui.ActionIgnore,
				"tab":         tui.ActionCommandComplete,
				"alt+left":    tui.ActionDelegateInput,
				"alt+right":   tui.ActionDelegateInput,
				"[":           tui.ActionDelegateInput,
				"]":           tui.ActionDelegateInput,
				"=":           tui.ActionDelegateInput,
				"pgup":        tui.ActionIgnore,
				"pgdown":      tui.ActionIgnore,
				"ctrl+u":      tui.ActionIgnore,
				"ctrl+d":      tui.ActionIgnore,
				"j":           tui.ActionDelegateInput,
				"q":           tui.ActionDelegateInput,
				"1":           tui.ActionDelegateInput,
				"0":           tui.ActionDelegateInput,
				"I":           tui.ActionDelegateInput,
				"?":           tui.ActionDelegateInput,
				"a":           tui.ActionDelegateInput,
			},
		},
		{
			name:    "FocusFilter",
			overlay: tui.OverlayNone,
			focus:   tui.FocusFilter,
			want: map[string]tui.KeyAction{
				"ctrl+c":    tui.ActionCtrlC,
				"ctrl+v":    tui.ActionOverlayPayload,
				"ctrl+t":    tui.ActionIgnore,
				"ctrl+y":    tui.ActionIgnore,
				"esc":       tui.ActionCancelInput,
				"enter":     tui.ActionSubmit,
				"tab":       tui.ActionIgnore,
				"alt+left":  tui.ActionDelegateInput,
				"alt+right": tui.ActionDelegateInput,
				"[":         tui.ActionDelegateInput,
				"]":         tui.ActionDelegateInput,
				"=":         tui.ActionDelegateInput,
				"pgup":      tui.ActionIgnore,
				"pgdown":    tui.ActionIgnore,
				"j":         tui.ActionDelegateInput,
				"q":         tui.ActionDelegateInput,
				"1":         tui.ActionDelegateInput,
				"0":         tui.ActionDelegateInput,
				"shift+i":   tui.ActionDelegateInput,
				"a":         tui.ActionDelegateInput,
			},
		},
		{
			name:    "FocusChat",
			overlay: tui.OverlayNone,
			focus:   tui.FocusChat,
			want: map[string]tui.KeyAction{
				"ctrl+c":      tui.ActionCtrlC,
				"ctrl+v":      tui.ActionOverlayPayload,
				"ctrl+t":      tui.ActionToggleDrawer,
				"ctrl+y":      tui.ActionCopy,
				"esc":         tui.ActionBlurToCanvas,
				"enter":       tui.ActionSubmit,
				"shift+enter": tui.ActionInsertNewline,
				"alt+enter":   tui.ActionInsertNewline,
				"ctrl+j":      tui.ActionInsertNewline,
				"tab":         tui.ActionSwitchFocus,
				"pgup":        tui.ActionPageUp,
				"pgdown":      tui.ActionPageDown,
				"ctrl+u":      tui.ActionPageUp,
				"ctrl+d":      tui.ActionPageDown,
				"j":           tui.ActionDelegateInput,
				"k":           tui.ActionDelegateInput,
				"up":          tui.ActionChatArrowUp,
				"down":        tui.ActionChatArrowDown,
				"w":           tui.ActionDelegateInput,
				"g":           tui.ActionDelegateInput,
				"G":           tui.ActionDelegateInput,
				"l":           tui.ActionDelegateInput,
				"I":           tui.ActionDelegateInput,
				"1":           tui.ActionDelegateInput,
				"0":           tui.ActionDelegateInput,
				":":           tui.ActionDelegateInput,
				"?":           tui.ActionDelegateInput,
				"q":           tui.ActionDelegateInput,
				"a":           tui.ActionDelegateInput,
				"alt+left":    tui.ActionResizeLeft,
				"alt+right":   tui.ActionResizeRight,
				"ctrl+left":   tui.ActionDelegateInput,
				"ctrl+right":  tui.ActionDelegateInput,
				"alt+b":       tui.ActionDelegateInput,
				"alt+f":       tui.ActionDelegateInput,
				"[":           tui.ActionDelegateInput,
				"]":           tui.ActionDelegateInput,
				"=":           tui.ActionDelegateInput,
			},
		},
		{
			name:    "FocusCanvas",
			overlay: tui.OverlayNone,
			focus:   tui.FocusCanvas,
			want: map[string]tui.KeyAction{
				"ctrl+c":      tui.ActionCtrlC,
				"ctrl+v":      tui.ActionOverlayPayload,
				"ctrl+t":      tui.ActionToggleDrawer,
				"ctrl+y":      tui.ActionCopy,
				"esc":         tui.ActionCanvasEsc,
				"enter":       tui.ActionCanvasEnter,
				"shift+enter": tui.ActionIgnore,
				"alt+enter":   tui.ActionIgnore,
				"ctrl+j":      tui.ActionIgnore,
				"tab":         tui.ActionSwitchFocus,
				"pgup":        tui.ActionPageUp,
				"pgdown":      tui.ActionPageDown,
				"ctrl+u":      tui.ActionPageUp,
				"ctrl+d":      tui.ActionPageDown,
				"j":           tui.ActionScrollDown,
				"k":           tui.ActionScrollUp,
				"up":          tui.ActionScrollUp,
				"down":        tui.ActionScrollDown,
				"g":           tui.ActionScrollTop,
				"G":           tui.ActionScrollBottom,
				"shift+g":     tui.ActionScrollBottom,
				"l":           tui.ActionLogs,
				"d":           tui.ActionDescribe,
				"y":           tui.ActionYAML,
				"I":           tui.ActionDiagnose,
				"shift+i":     tui.ActionDiagnose,
				"t":           tui.ActionToggleTopo,
				"w":           tui.ActionToggleWrap,
				"p":           tui.ActionToggleLive,
				"r":           tui.ActionRefresh,
				"1":           tui.ActionChip1,
				"2":           tui.ActionChip2,
				"3":           tui.ActionChip3,
				"4":           tui.ActionChip4,
				"0":           tui.ActionAllNamespaces,
				":":           tui.ActionOpenCommand,
				"/":           tui.ActionOpenFilter,
				"i":           tui.ActionFocusChat,
				"?":           tui.ActionOverlayHelp,
				"q":           tui.ActionQuit,
				"a":           tui.ActionIgnore,
				"alt+left":    tui.ActionResizeLeft,
				"alt+right":   tui.ActionResizeRight,
				"[":           tui.ActionResizeLeft,
				"]":           tui.ActionResizeRight,
				"=":           tui.ActionResizeReset,
			},
		},
	}

	for _, st := range matrix {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			for k, wantAction := range st.want {
				got := tui.ResolveKey(st.overlay, st.focus, keyMsg(k), km)
				if got != wantAction {
					t.Errorf("ResolveKey(%v, %v, %q) = %v, want %v", st.overlay, st.focus, k, got, wantAction)
				}
			}
		})
	}

	sections := tui.HelpSections(km)
	if len(sections) != 5 {
		t.Errorf("HelpSections count = %d, want 5 (Navigation, Inspection & Topology, Kopilot, Operations & Remote, Overlays)", len(sections))
	}
}

func TestMarkdownCacheAndNoEnvProbe(t *testing.T) {
	t.Parallel()

	cache := tui.NewMarkdownCache()
	md := "# Pod Incident\n\nInspect **payments-api** via [docs](https://example.com) and run `kubectl get po`."

	out1 := cache.Render("entry-1", md, 80)
	plain1 := tui.SanitizeMultiline(out1)
	if !strings.Contains(plain1, "Pod Incident") || !strings.Contains(plain1, "payments-api") || !strings.Contains(plain1, "docs") {
		t.Fatalf("unexpected markdown output: plain=%q raw=%q", plain1, out1)
	}
	if !strings.Contains(out1, "\x1b[") {
		t.Errorf("expected Glamour SGR styling in output: %q", out1)
	}
	if strings.Contains(out1, "\x1b]8;") {
		t.Errorf("expected OSC 8 hyperlinks stripped from Glamour output: %q", out1)
	}
	assertNoUnsafeTerminalBytes(t, out1, true, true)
	if cache.RenderCount() != 1 || cache.CacheHits() != 0 {
		t.Errorf("after 1st render: renders=%d hits=%d, want 1/0", cache.RenderCount(), cache.CacheHits())
	}

	// Identical call hits cache.
	out2 := cache.Render("entry-1", md, 80)
	if out2 != out1 {
		t.Errorf("cache hit output diverged")
	}
	if cache.RenderCount() != 1 || cache.CacheHits() != 1 {
		t.Errorf("after cache hit: renders=%d hits=%d, want 1/1", cache.RenderCount(), cache.CacheHits())
	}

	// Width or entryID change misses cache and re-renders.
	_ = cache.Render("entry-1", md, 60)
	_ = cache.Render("entry-2", md, 60)
	if cache.RenderCount() != 3 {
		t.Errorf("after width/entry change: renders=%d, want 3", cache.RenderCount())
	}

	// Tiny widths must not panic or error.
	if small := cache.Render("entry-3", "hello", 0); !strings.Contains(tui.SanitizeMultiline(small), "hello") {
		t.Errorf("width=0 output = %q", small)
	}
	if narrow := cache.Render("entry-4", "hello", 5); !strings.Contains(tui.SanitizeMultiline(narrow), "hello") {
		t.Errorf("width=5 output = %q", narrow)
	}

	// AST ban on WithAutoStyle and WithEnvironmentConfig across non-test internal/tui/*.go.
	root := repoRoot(t)
	matches, err := filepath.Glob(filepath.Join(root, "internal", "tui", "*.go"))
	if err != nil {
		t.Fatalf("glob internal/tui/*.go: %v", err)
	}
	fset := token.NewFileSet()
	for _, path := range matches {
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		fileAST, parseErr := parser.ParseFile(fset, path, nil, 0)
		if parseErr != nil {
			t.Fatalf("parse %s: %v", path, parseErr)
		}
		ast.Inspect(fileAST, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				name := sel.Sel.Name
				if name == "WithAutoStyle" || name == "WithEnvironmentConfig" {
					t.Errorf("%s calls prohibited glamour.%s", path, name)
				}
			}
			if id, ok := n.(*ast.Ident); ok {
				if id.Name == "WithAutoStyle" || id.Name == "WithEnvironmentConfig" {
					t.Errorf("%s references prohibited identifier %s", path, id.Name)
				}
			}
			return true
		})
	}
}

func TestLoadThemeReadOnlyAndFallbacks(t *testing.T) {
	t.Parallel()

	def := tui.DefaultTheme()
	if got := tui.LoadTheme(""); got != def {
		t.Errorf("empty dir returned %+v, want %+v", got, def)
	}
	if got := tui.LoadTheme(filepath.Join(t.TempDir(), "missing")); got != def {
		t.Errorf("missing dir returned %+v, want %+v", got, def)
	}

	t.Run("default.yaml overrides all 16 k9s fields", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		yamlText := `k9s:
  body:
    fgColor: "#c0caf5"
    bgColor: "235"
  frame:
    border:
      fgColor: "#3b4261"
      focusColor: "39"
    title:
      fgColor: "#7aa2f7"
      bgColor: "#1a1b26"
    status:
      errorColor: "#f7768e"
      highlightColor: "214"
      addColor: "#9ece6a"
      modifyColor: "#e0af68"
  views:
    table:
      fgColor: "252"
      bgColor: "#16161e"
      cursorFgColor: "0"
      cursorBgColor: "#7dcfff"
      header:
        fgColor: "#bb9af7"
        bgColor: "236"
`
		if err := os.WriteFile(filepath.Join(dir, "default.yaml"), []byte(yamlText), 0o600); err != nil {
			t.Fatal(err)
		}
		got := tui.LoadTheme(dir)
		want := tui.Theme{
			Fg:              "#c0caf5",
			Bg:              "235",
			BorderFg:        "#3b4261",
			BorderFocus:     "39",
			TitleFg:         "#7aa2f7",
			TitleBg:         "#1a1b26",
			StatusError:     "#f7768e",
			StatusHighlight: "214",
			StatusAdd:       "#9ece6a",
			StatusModify:    "#e0af68",
			TableFg:         "252",
			TableBg:         "#16161e",
			TableCursorFg:   "0",
			TableCursorBg:   "#7dcfff",
			TableHeaderFg:   "#bb9af7",
			TableHeaderBg:   "236",
		}
		if got != want {
			t.Errorf("LoadTheme got %+v, want %+v", got, want)
		}
	})

	t.Run("invalid default.yaml does not fall through to alpha.yaml", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "default.yaml"), []byte(":::bad yaml [[["), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "alpha.yaml"), []byte("k9s:\n  body:\n    fgColor: \"#ffffff\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := tui.LoadTheme(dir); got != def {
			t.Errorf("invalid default.yaml fell through: got %+v, want %+v", got, def)
		}
	})

	t.Run("oversized default.yaml does not fall through to alpha.yaml", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		oversized := strings.Repeat("#", (64<<10)+1)
		if err := os.WriteFile(filepath.Join(dir, "default.yaml"), []byte(oversized), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "alpha.yaml"), []byte("k9s:\n  body:\n    fgColor: \"#ffffff\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := tui.LoadTheme(dir); got != def {
			t.Errorf("oversized default.yaml fell through: got %+v, want %+v", got, def)
		}
	})

	t.Run("skips directory named default.yaml and 000-dir.yaml, picks alpha.yaml alphabetically", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "default.yaml"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "000-dir.yaml"), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "alpha.yaml"), []byte("k9s:\n  body:\n    fgColor: \"#112233\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "zeta.yaml"), []byte("k9s:\n  body:\n    fgColor: \"#445566\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := tui.LoadTheme(dir)
		if got.Fg != "#112233" {
			t.Errorf("alphabetical pick got Fg=%q, want #112233", got.Fg)
		}
	})

	t.Run("size boundary 65536 allowed and 65537 rejected", func(t *testing.T) {
		t.Parallel()
		dirOK := t.TempDir()
		header := "k9s:\n  body:\n    fgColor: \"#abcdef\"\n"
		exact := header + strings.Repeat(" ", (64<<10)-len(header))
		if len(exact) != 64<<10 {
			t.Fatalf("len(exact) = %d", len(exact))
		}
		if err := os.WriteFile(filepath.Join(dirOK, "alpha.yaml"), []byte(exact), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := tui.LoadTheme(dirOK); got.Fg != "#abcdef" {
			t.Errorf("exact 64 KiB failed: Fg=%q", got.Fg)
		}

		dirBig := t.TempDir()
		tooBig := header + strings.Repeat(" ", (64<<10)+1-len(header))
		if err := os.WriteFile(filepath.Join(dirBig, "alpha.yaml"), []byte(tooBig), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := tui.LoadTheme(dirBig); got != def {
			t.Errorf("64 KiB + 1 byte should fall back to default theme, got %+v", got)
		}
	})

	t.Run("per-field fallback preserves valid sibling colors", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		yamlText := `k9s:
  body:
    fgColor: "default"
    bgColor: "#202124"
  frame:
    border:
      fgColor: "#fff"
      focusColor: "256"
    title:
      fgColor: "-1"
      bgColor: "42"
    status:
      errorColor: "red"
      highlightColor: ""
      addColor: "120"
`
		if err := os.WriteFile(filepath.Join(dir, "default.yaml"), []byte(yamlText), 0o600); err != nil {
			t.Fatal(err)
		}
		got := tui.LoadTheme(dir)
		if got.Fg != def.Fg {
			t.Errorf("Fg default fallback: got %q, want %q", got.Fg, def.Fg)
		}
		if got.Bg != "#202124" {
			t.Errorf("valid sibling Bg lost: got %q, want #202124", got.Bg)
		}
		if got.BorderFg != def.BorderFg || got.BorderFocus != def.BorderFocus {
			t.Errorf("invalid #fff / 256 should fall back: got %q / %q", got.BorderFg, got.BorderFocus)
		}
		if got.TitleFg != def.TitleFg || got.TitleBg != "42" {
			t.Errorf("Title got %q / %q, want %q / 42", got.TitleFg, got.TitleBg, def.TitleFg)
		}
		if got.StatusError != def.StatusError || got.StatusHighlight != def.StatusHighlight || got.StatusAdd != "120" {
			t.Errorf("Status got %q / %q / %q", got.StatusError, got.StatusHighlight, got.StatusAdd)
		}
	})
}

func TestResolveKeyWrapAndChatArrows(t *testing.T) {
	t.Parallel()
	km := tui.DefaultKeyMap()

	cases := []struct {
		focus tui.FocusMode
		key   string
		want  tui.KeyAction
	}{
		{tui.FocusCanvas, "w", tui.ActionToggleWrap},
		{tui.FocusCommand, "w", tui.ActionDelegateInput},
		{tui.FocusFilter, "w", tui.ActionDelegateInput},
		{tui.FocusChat, "w", tui.ActionDelegateInput},
		{tui.FocusChat, "up", tui.ActionChatArrowUp},
		{tui.FocusChat, "down", tui.ActionChatArrowDown},
		{tui.FocusChat, "j", tui.ActionDelegateInput},
		{tui.FocusChat, "k", tui.ActionDelegateInput},
	}

	for _, tc := range cases {
		if got := tui.ResolveKey(tui.OverlayNone, tc.focus, keyMsg(tc.key), km); got != tc.want {
			t.Errorf("ResolveKey(OverlayNone, %v, %q) = %v, want %v", tc.focus, tc.key, got, tc.want)
		}
	}
}

func TestKeyMapColumnsWideSortAndOverlayMatrix(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()
	canvasCases := []struct {
		key  string
		want tui.KeyAction
	}{
		{"c", tui.ActionOpenColumns},
		{"W", tui.ActionToggleWide},
		{"shift+w", tui.ActionToggleWide},
		{"w", tui.ActionToggleWrap},
		{"s", tui.ActionCycleSort},
	}
	for _, tc := range canvasCases {
		if got := tui.ResolveKey(tui.OverlayNone, tui.FocusCanvas, keyMsg(tc.key), km); got != tc.want {
			t.Errorf("Canvas %q = %v, want %v", tc.key, got, tc.want)
		}
	}

	// Ensure c, W, and s still delegate text normally inside input modes.
	for _, focus := range []tui.FocusMode{tui.FocusCommand, tui.FocusFilter, tui.FocusChat} {
		for _, k := range []string{"c", "W", "s", "w"} {
			if got := tui.ResolveKey(tui.OverlayNone, focus, keyMsg(k), km); got != tui.ActionDelegateInput {
				t.Errorf("focus %v key %q = %v, want ActionDelegateInput", focus, k, got)
			}
		}
	}

	// Zero duplicate single-key bindings across FocusCanvas.
	seenCanvas := make(map[string]tui.KeyAction)
	for _, probe := range []string{"q", "i", ":", "/", "?", "j", "k", "g", "G", "t", "l", "d", "y", "I", "r", "p", "w", "W", "c", "s", "0", "1", "2", "3", "4", "[", "]", "="} {
		act := tui.ResolveKey(tui.OverlayNone, tui.FocusCanvas, keyMsg(probe), km)
		if act == tui.ActionIgnore {
			t.Errorf("expected FocusCanvas key %q to map to an action", probe)
		}
		if prev, dup := seenCanvas[probe]; dup && prev != act {
			t.Errorf("duplicate FocusCanvas key %q mapped to %v and %v", probe, prev, act)
		}
		seenCanvas[probe] = act
	}

	// OverlayColumns modal key matrix.
	overlayCases := []struct {
		key  string
		want tui.KeyAction
	}{
		{"ctrl+c", tui.ActionCtrlC},
		{"esc", tui.ActionOverlayClose},
		{"c", tui.ActionOverlayClose},
		{"q", tui.ActionOverlayClose},
		{"up", tui.ActionScrollUp},
		{"k", tui.ActionScrollUp},
		{"down", tui.ActionScrollDown},
		{"j", tui.ActionScrollDown},
		{"space", tui.ActionColumnsToggle},
		{"J", tui.ActionColumnsMoveDown},
		{"shift+j", tui.ActionColumnsMoveDown},
		{"K", tui.ActionColumnsMoveUp},
		{"shift+k", tui.ActionColumnsMoveUp},
		{"enter", tui.ActionColumnsApply},
		{"S", tui.ActionColumnsSave},
		{"shift+s", tui.ActionColumnsSave},
		{"R", tui.ActionColumnsReset},
		{"shift+r", tui.ActionColumnsReset},
	}
	for _, tc := range overlayCases {
		if got := tui.ResolveKey(tui.OverlayColumns, tui.FocusCanvas, keyMsg(tc.key), km); got != tc.want {
			t.Errorf("OverlayColumns %q = %v, want %v", tc.key, got, tc.want)
		}
	}
	for _, ov := range []tui.OverlayKind{tui.OverlayHelp, tui.OverlayPayload, tui.OverlayColumns} {
		if got := tui.ResolveKey(ov, tui.FocusCanvas, keyMsg("0"), km); got != tui.ActionIgnore {
			t.Errorf("overlay %v key '0' = %v, want ActionIgnore", ov, got)
		}
	}
}

func TestKeyMapCtrlYAllSevenModesIncludingOverlayColumns(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()
	if got := km.Copy.Help(); got.Key != "ctrl+y" || got.Desc != "copy reply / row / view" {
		t.Errorf("Copy.Help() = %+v, want {Key:ctrl+y Desc:copy reply / row / view}", got)
	}

	modes := []struct {
		name    string
		overlay tui.OverlayKind
		focus   tui.FocusMode
		want    tui.KeyAction
	}{
		{name: "OverlayPayload", overlay: tui.OverlayPayload, focus: tui.FocusCanvas, want: tui.ActionIgnore},
		{name: "OverlayHelp", overlay: tui.OverlayHelp, focus: tui.FocusCanvas, want: tui.ActionIgnore},
		{name: "OverlayColumns", overlay: tui.OverlayColumns, focus: tui.FocusCanvas, want: tui.ActionIgnore},
		{name: "FocusCommand", overlay: tui.OverlayNone, focus: tui.FocusCommand, want: tui.ActionIgnore},
		{name: "FocusFilter", overlay: tui.OverlayNone, focus: tui.FocusFilter, want: tui.ActionIgnore},
		{name: "FocusChat", overlay: tui.OverlayNone, focus: tui.FocusChat, want: tui.ActionCopy},
		{name: "FocusCanvas", overlay: tui.OverlayNone, focus: tui.FocusCanvas, want: tui.ActionCopy},
	}

	for _, tc := range modes {
		if got := tui.ResolveKey(tc.overlay, tc.focus, keyMsg("ctrl+y"), km); got != tc.want {
			t.Errorf("%s: ResolveKey(%v, %v, ctrl+y) = %v, want %v", tc.name, tc.overlay, tc.focus, got, tc.want)
		}
		if got := tui.ResolveKey(tc.overlay, tc.focus, keyMsg("ctrl+c"), km); got != tui.ActionCtrlC {
			t.Errorf("%s: ResolveKey(%v, %v, ctrl+c) = %v, want ActionCtrlC", tc.name, tc.overlay, tc.focus, got)
		}
	}

	// Verify overlays ignore ctrl+y even if prior focus was FocusChat.
	for _, ov := range []tui.OverlayKind{tui.OverlayPayload, tui.OverlayHelp, tui.OverlayColumns} {
		if got := tui.ResolveKey(ov, tui.FocusChat, keyMsg("ctrl+y"), km); got != tui.ActionIgnore {
			t.Errorf("ResolveKey(%v, FocusChat, ctrl+y) = %v, want ActionIgnore", ov, got)
		}
	}

	// Existing canvas single-key bindings and ctrl+c remain untouched.
	untouched := []struct {
		key  string
		want tui.KeyAction
	}{
		{key: "y", want: tui.ActionYAML},
		{key: "c", want: tui.ActionOpenColumns},
		{key: "w", want: tui.ActionToggleWrap},
		{key: "W", want: tui.ActionToggleWide},
		{key: "shift+w", want: tui.ActionToggleWide},
		{key: "s", want: tui.ActionCycleSort},
		{key: "ctrl+c", want: tui.ActionCtrlC},
	}
	for _, tc := range untouched {
		if got := tui.ResolveKey(tui.OverlayNone, tui.FocusCanvas, keyMsg(tc.key), km); got != tc.want {
			t.Errorf("FocusCanvas %q = %v, want %v", tc.key, got, tc.want)
		}
	}

	// Uncapped scrollable HelpSections includes e/E topology keys, merged enter/shift+enter, and ctrl+y.
	sections := tui.HelpSections(km)
	totalLines := 0
	var foundMerged, foundCopy, foundExpand, foundEdges bool
	for i, sec := range sections {
		if i > 0 {
			totalLines++
		}
		totalLines++ // section title
		for _, b := range sec.Bindings {
			totalLines++
			h := b.Help()
			if sec.Title == "Kopilot" {
				if strings.Contains(h.Key, "shift+enter") && len(h.Key) <= 18 {
					foundMerged = true
				}
				if h.Key == "ctrl+y" {
					foundCopy = true
				}
			}
			if h.Key == "e" && strings.Contains(strings.ToLower(h.Desc), "topology") {
				foundExpand = true
			}
			if h.Key == "E" && strings.Contains(strings.ToLower(h.Desc), "edge") {
				foundEdges = true
			}
		}
	}
	if totalLines <= 40 {
		t.Errorf("HelpSections total lines = %d, want > 40 (uncapped scrollable Help)", totalLines)
	}
	if !foundMerged {
		t.Errorf("Kopilot HelpSection missing merged enter/shift+enter binding with key len <= 18")
	}
	if !foundCopy {
		t.Errorf("Kopilot HelpSection missing ctrl+y Copy binding")
	}
	if !foundExpand {
		t.Errorf("HelpSections missing 'e' topology expand/collapse binding")
	}
	if !foundEdges {
		t.Errorf("HelpSections missing 'E' wire edges toggle binding")
	}
}

func TestMarkdownCacheRenderSelectableSoftWrapMetadata(t *testing.T) {
	t.Parallel()

	cache := tui.NewMarkdownCache()
	md := strings.Join([]string{
		"Inspect **payments-api** pod in namespace `payments` and check [docs](https://example.com) for rollout guidance across the cluster.",
		"",
		"```bash",
		"kubectl get pods -n payments",
		"kubectl describe pod checkout-0 -n payments",
		"```",
		"",
		"- Check pod restart counts",
		"- Inspect cluster warning events",
	}, "\n")

	// Render populates cache; RenderSelectable must reuse the exact same cache entry (zero extra Glamour renders).
	rendered := cache.Render("entry-wrap-1", md, 40)
	if cache.RenderCount() != 1 || cache.CacheHits() != 0 {
		t.Fatalf("after Render: renders=%d hits=%d, want 1/0", cache.RenderCount(), cache.CacheHits())
	}

	lines := cache.RenderSelectable("entry-wrap-1", md, 40)
	if len(lines) == 0 {
		t.Fatalf("RenderSelectable returned 0 lines (rendered=%q)", rendered)
	}
	if cache.RenderCount() != 1 || cache.CacheHits() < 1 {
		t.Errorf("RenderSelectable must hit cache: renders=%d hits=%d, want 1/>=1", cache.RenderCount(), cache.CacheHits())
	}

	// Verify defensive copy: mutating returned slice does not corrupt cached metadata.
	origFirst := lines[0]
	lines[0].Styled = "MUTATED"
	lines[0].WrapJoin = tui.WrapJoinHard
	lines2 := cache.RenderSelectable("entry-wrap-1", md, 40)
	if len(lines2) != len(lines) || lines2[0] != origFirst {
		t.Errorf("RenderSelectable did not return defensive copy: got %+v, want %+v", lines2[0], origFirst)
	}
	lines = lines2

	var (
		proseContCount int
		codeLine1Idx   = -1
		codeLine2Idx   = -1
		bulletLineIdxs []int
		blankLineCount int
	)
	for i, ln := range lines {
		assertNoUnsafeTerminalBytes(t, ln.Styled, true, true)
		if tui.StripNonSGR(ln.Styled) != ln.Styled {
			t.Errorf("line %d contains non-SGR bytes: %q", i, ln.Styled)
		}
		plain := tui.SanitizeMultiline(ln.Styled)
		trim := strings.TrimSpace(plain)

		if trim == "" {
			blankLineCount++
			if ln.WrapJoin != tui.WrapJoinNewline {
				t.Errorf("blank line %d WrapJoin = %v, want WrapJoinNewline", i, ln.WrapJoin)
			}
			continue
		}

		if strings.Contains(trim, "kubectl get pods -n payments") {
			codeLine1Idx = i
		}
		if strings.Contains(trim, "kubectl describe pod") {
			codeLine2Idx = i
		}
		if strings.HasPrefix(trim, "•") || strings.HasPrefix(trim, "-") {
			bulletLineIdxs = append(bulletLineIdxs, i)
			if ln.WrapJoin != tui.WrapJoinNewline {
				t.Errorf("bullet line %d (%q) WrapJoin = %v, want WrapJoinNewline", i, trim, ln.WrapJoin)
			}
		}
		if ln.WrapJoin == tui.WrapJoinSpace {
			proseContCount++
			leadSpaces := len(plain) - len(strings.TrimLeft(plain, " "))
			if ln.ContPrefixCols != leadSpaces || ln.ContPrefixCols <= 0 {
				t.Errorf("prose continuation line %d (%q) ContPrefixCols=%d, want Glamour left margin %d (>0)", i, plain, ln.ContPrefixCols, leadSpaces)
			}
		}
	}

	if proseContCount == 0 {
		t.Errorf("expected wrapped prose paragraph continuation rows with WrapJoinSpace, got 0 across lines:\n%#v", lines)
	}
	// Verify every continuation row of the first prose paragraph rejoins cleanly into a single logical line.
	var firstParaLogical []string
	for i, ln := range lines {
		plain := strings.TrimRight(tui.SanitizeMultiline(ln.Styled), " ")
		if i == 0 || ln.WrapJoin == tui.WrapJoinNewline {
			firstParaLogical = append(firstParaLogical, plain)
			continue
		}
		body := plain
		if ln.ContPrefixCols > 0 && ln.ContPrefixCols <= len(body) {
			body = body[ln.ContPrefixCols:]
		}
		sep := ""
		if ln.WrapJoin == tui.WrapJoinSpace {
			sep = " "
		}
		firstParaLogical[len(firstParaLogical)-1] += sep + body
	}
	foundFullFirstPara := false
	for _, line := range firstParaLogical {
		if strings.Contains(line, "Inspect payments-api pod in namespace") &&
			strings.Contains(line, "for rollout guidance across the cluster.") {
			foundFullFirstPara = true
			break
		}
	}
	if !foundFullFirstPara {
		t.Errorf("wrapped prose paragraph with bold/inline-code/link did not rejoin into one logical line:\n%q", firstParaLogical)
	}
	if codeLine1Idx < 0 || codeLine2Idx < 0 {
		t.Fatalf("missing fenced bash commands in RenderSelectable output: codeLine1=%d codeLine2=%d", codeLine1Idx, codeLine2Idx)
	}
	if lines[codeLine2Idx].WrapJoin != tui.WrapJoinNewline {
		t.Errorf("second bash code line %d WrapJoin = %v, want WrapJoinNewline", codeLine2Idx, lines[codeLine2Idx].WrapJoin)
	}
	if len(bulletLineIdxs) < 2 {
		t.Errorf("expected at least 2 bullet lines, got %v", bulletLineIdxs)
	}
	if blankLineCount == 0 {
		t.Errorf("expected blank lines preserved with WrapJoinNewline")
	}

	// Nil receiver fallback must return non-nil SGR-clean SelectableLine slice.
	var nilCache *tui.MarkdownCache
	nilLines := nilCache.RenderSelectable("nil-id", "alpha\x1b]8;;https://evil\x07\nbeta", 40)
	if len(nilLines) != 2 {
		t.Fatalf("nil RenderSelectable len = %d, want 2", len(nilLines))
	}
	for i, ln := range nilLines {
		if ln.WrapJoin != tui.WrapJoinNewline {
			t.Errorf("nil line %d WrapJoin = %v, want WrapJoinNewline", i, ln.WrapJoin)
		}
		assertNoUnsafeTerminalBytes(t, ln.Styled, true, true)
	}

	t.Run("rejoining prose, hyphenated K8s token, heading, blockquote, numbered list, and tilde fence", func(t *testing.T) {
		t.Parallel()
		c := tui.NewMarkdownCache()
		doc := strings.Join([]string{
			"# Incident Summary",
			"",
			"Inspect pod payments-checkout-processor-canary-7d9f8b6c4-x2k9p with *high* _burst_ ~~old~~ metric container_cpu_usage_seconds_total in namespace payments right away.",
			"",
			"---",
			"",
			"> Warning: high memory pressure on node gke-prod-pool-1",
			"",
			"1. Drain affected node",
			"2. Verify pod rescheduling",
			"",
			"~~~sh",
			"kubectl top pods -n payments",
			"kubectl get events -n payments",
			"~~~",
			"",
			"| Pod | Status |",
			"| --- | --- |",
			"| api-0 | Ready |",
			"| web-1 | CrashLoopBackOff |",
		}, "\n")

		sl := c.RenderSelectable("entry-wrap-2", doc, 36)
		if len(sl) == 0 {
			t.Fatal("RenderSelectable returned empty slice")
		}

		// Reconstruct logical lines from SelectableLine metadata to verify exact round-trip fidelity.
		var logical []string
		for i, ln := range sl {
			assertNoUnsafeTerminalBytes(t, ln.Styled, true, true)
			plain := strings.TrimRight(tui.SanitizeMultiline(ln.Styled), " ")
			if i == 0 || ln.WrapJoin == tui.WrapJoinNewline {
				logical = append(logical, plain)
				continue
			}
			body := plain
			if ln.ContPrefixCols > 0 && ln.ContPrefixCols <= len(body) {
				body = body[ln.ContPrefixCols:]
			}
			sep := ""
			if ln.WrapJoin == tui.WrapJoinSpace {
				sep = " "
			}
			logical[len(logical)-1] += sep + body
		}

		var foundProse, foundHeading, foundQuote, foundNum1, foundNum2, foundCmd1, foundCmd2, foundRow1, foundRow2 bool
		for _, line := range logical {
			trim := strings.TrimSpace(line)
			switch {
			case strings.Contains(trim, "Incident Summary"):
				foundHeading = true
			case strings.Contains(trim, "payments-checkout-processor-canary-7d9f8b6c4-x2k9p") &&
				strings.Contains(trim, "container_cpu_usage_seconds_total") &&
				strings.Contains(trim, "in namespace payments right away."):
				foundProse = true
			case strings.Contains(trim, "Warning: high memory pressure"):
				foundQuote = true
			case strings.Contains(trim, "Drain affected node"):
				foundNum1 = true
			case strings.Contains(trim, "Verify pod rescheduling"):
				foundNum2 = true
			case strings.Contains(trim, "kubectl top pods -n payments") && !strings.Contains(trim, "kubectl get events"):
				foundCmd1 = true
			case strings.Contains(trim, "kubectl get events -n payments") && !strings.Contains(trim, "kubectl top pods"):
				foundCmd2 = true
			case strings.Contains(trim, "api-0") && strings.Contains(trim, "Ready") && !strings.Contains(trim, "web-1"):
				foundRow1 = true
			case strings.Contains(trim, "web-1") && strings.Contains(trim, "CrashLoopBackOff") && !strings.Contains(trim, "api-0"):
				foundRow2 = true
			}
		}
		if !foundHeading || !foundProse || !foundQuote || !foundNum1 || !foundNum2 || !foundCmd1 || !foundCmd2 || !foundRow1 || !foundRow2 {
			t.Errorf("rejoined logical lines mismatch (heading=%v prose=%v quote=%v num1=%v num2=%v cmd1=%v cmd2=%v row1=%v row2=%v):\n%q",
				foundHeading, foundProse, foundQuote, foundNum1, foundNum2, foundCmd1, foundCmd2, foundRow1, foundRow2, logical)
		}
	})
}

// TestLoadThemeRejectsEscapingSymlinksViaOpenRoot verifies CO-1:
// LoadTheme opens skinsDir strictly via os.OpenRoot + root.Lstat, rejecting symlinks
// (both escaping and intra-directory) and non-regular files while falling back safely.
func TestLoadThemeRejectsEscapingSymlinksViaOpenRoot(t *testing.T) {
	t.Parallel()

	def := tui.DefaultTheme()
	externalSkin := "k9s:\n  body:\n    fgColor: \"#112233\"\n    bgColor: \"#f8fafc\"\n"

	t.Run("rejects default.yaml symlink escaping outside skinsDir", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "secret-skin.yaml")
		if err := os.WriteFile(outsideFile, []byte(externalSkin), 0o600); err != nil {
			t.Fatal(err)
		}
		skinsDir := t.TempDir()
		if err := os.Symlink(outsideFile, filepath.Join(skinsDir, "default.yaml")); err != nil {
			t.Skipf("symlink unsupported on host: %v", err)
		}
		if got := tui.LoadTheme(skinsDir); got != def {
			t.Errorf("escaping default.yaml symlink was followed: got %+v, want DefaultTheme", got)
		}
	})

	t.Run("rejects symlinked default.yaml without falling through to alpha.yaml", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "escape.yaml")
		if err := os.WriteFile(outsideFile, []byte(externalSkin), 0o600); err != nil {
			t.Fatal(err)
		}
		skinsDir := t.TempDir()
		if err := os.Symlink(outsideFile, filepath.Join(skinsDir, "default.yaml")); err != nil {
			t.Skipf("symlink unsupported on host: %v", err)
		}
		if err := os.WriteFile(filepath.Join(skinsDir, "alpha.yaml"), []byte("k9s:\n  body:\n    fgColor: \"#abcdef\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := tui.LoadTheme(skinsDir); got != def {
			t.Errorf("tampered symlink default.yaml fell through: got %+v, want DefaultTheme", got)
		}
	})

	t.Run("skips escaping alphabetical yaml symlink and loads next regular yaml", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "escape.yaml")
		if err := os.WriteFile(outsideFile, []byte(externalSkin), 0o600); err != nil {
			t.Fatal(err)
		}
		skinsDir := t.TempDir()
		if err := os.Symlink(outsideFile, filepath.Join(skinsDir, "000-escape.yaml")); err != nil {
			t.Skipf("symlink unsupported on host: %v", err)
		}
		if err := os.WriteFile(filepath.Join(skinsDir, "beta.yaml"), []byte("k9s:\n  body:\n    fgColor: \"#654321\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		got := tui.LoadTheme(skinsDir)
		if got.Fg != "#654321" {
			t.Errorf("expected regular beta.yaml after skipping symlink, got Fg=%q", got.Fg)
		}
	})

	t.Run("rejects lone escaping yaml symlink and intra-directory symlink", func(t *testing.T) {
		t.Parallel()
		outsideDir := t.TempDir()
		outsideFile := filepath.Join(outsideDir, "outside.yaml")
		if err := os.WriteFile(outsideFile, []byte(externalSkin), 0o600); err != nil {
			t.Fatal(err)
		}
		skinsDir := t.TempDir()
		if err := os.Symlink(outsideFile, filepath.Join(skinsDir, "escape.yaml")); err != nil {
			t.Skipf("symlink unsupported on host: %v", err)
		}
		if got := tui.LoadTheme(skinsDir); got != def {
			t.Errorf("lone escaping symlink followed: got %+v, want DefaultTheme", got)
		}

		intraDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(intraDir, "target.txt"), []byte(externalSkin), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("target.txt", filepath.Join(intraDir, "default.yaml")); err != nil {
			t.Skipf("symlink unsupported on host: %v", err)
		}
		if got := tui.LoadTheme(intraDir); got != def {
			t.Errorf("intra-directory symlink followed: got %+v, want DefaultTheme", got)
		}
	})

	t.Run("rejects malformed and ANSI-injected skin color tokens without modifying skinsDir", func(t *testing.T) {
		t.Parallel()
		skinsDir := t.TempDir()
		malformed := "k9s:\n  body:\n    fgColor: \"\\x1b[31mred\"\n    bgColor: \"rgb(1,2,3)\"\n  frame:\n    border:\n      focusColor: \"javascript:alert(1)\"\n"
		if err := os.WriteFile(filepath.Join(skinsDir, "default.yaml"), []byte(malformed), 0o600); err != nil {
			t.Fatal(err)
		}
		got := tui.LoadTheme(skinsDir)
		if got != def {
			t.Errorf("malformed color tokens accepted: got %+v, want DefaultTheme", got)
		}
		entries, err := os.ReadDir(skinsDir)
		if err != nil || len(entries) != 1 || entries[0].Name() != "default.yaml" {
			t.Errorf("LoadTheme modified skinsDir entries: %v (err=%v)", entries, err)
		}
	})
}

func TestThemePaletteDerivesLightAndDarkSurfacesAndPreservesDefault(t *testing.T) {
	t.Parallel()

	// 1. DefaultTheme().Palette() preserves exact legacy hex values bit-for-bit.
	def := tui.DefaultTheme()
	wantDefPal := tui.Palette{
		MutedFg:    "#94a3b8",
		SubtleFg:   "#64748b",
		SurfaceBg:  "#0b1220",
		CardBg:     "#162032",
		SelectedBg: "#1e3a5f",
		AccentCyan: "#22d3ee",
		BadgeBg:    "#1e293b",
		PrimaryBg:  "#2563eb",
	}
	if def.IsLight() {
		t.Errorf("DefaultTheme().IsLight() = true, want false")
	}
	if got := def.Palette(); got != wantDefPal {
		t.Errorf("DefaultTheme().Palette() = %+v, want exact %+v", got, wantDefPal)
	}

	// 2. Partial custom light k9s skin derives light surfaces (zero hardcoded dark slate).
	lightSkin := def
	lightSkin.Bg = "#f8fafc"
	lightSkin.Fg = "#0f172a"
	lightSkin.TableCursorBg = "#2563eb"
	lightSkin.TableCursorFg = "#ffffff"
	if !lightSkin.IsLight() {
		t.Fatalf("lightSkin.IsLight() = false, want true")
	}
	lightPal := lightSkin.Palette()
	for name, val := range map[string]string{
		"SurfaceBg":  lightPal.SurfaceBg,
		"CardBg":     lightPal.CardBg,
		"SelectedBg": lightPal.SelectedBg,
		"BadgeBg":    lightPal.BadgeBg,
		"SubtleFg":   lightPal.SubtleFg,
		"MutedFg":    lightPal.MutedFg,
		"AccentCyan": lightPal.AccentCyan,
		"PrimaryBg":  lightPal.PrimaryBg,
	} {
		if val == "" {
			t.Errorf("lightSkin.Palette().%s is empty", name)
		}
		if val == "#0b1220" || val == "#162032" || val == "#1e293b" {
			t.Errorf("lightSkin.Palette().%s leaked hardcoded dark slate %q", name, val)
		}
	}
	if lightPal.SurfaceBg == lightPal.CardBg {
		t.Errorf("lightSkin SurfaceBg (%q) and CardBg (%q) should be distinct", lightPal.SurfaceBg, lightPal.CardBg)
	}
	// Check derived light surfaces are themselves light.
	for name, bg := range map[string]string{
		"SurfaceBg":  lightPal.SurfaceBg,
		"CardBg":     lightPal.CardBg,
		"BadgeBg":    lightPal.BadgeBg,
		"SelectedBg": lightPal.SelectedBg,
	} {
		probe := tui.Theme{Bg: bg}
		if !probe.IsLight() {
			t.Errorf("lightSkin.Palette().%s = %q is not light", name, bg)
		}
	}

	// 3. Custom dark k9s skin derives distinct dark surfaces from skin tokens.
	darkSkin := def
	darkSkin.Bg = "#1a1b26"
	darkSkin.Fg = "#c0caf5"
	darkSkin.BorderFocus = "#7aa2f7"
	if darkSkin.IsLight() {
		t.Errorf("darkSkin.IsLight() = true, want false")
	}
	darkPal := darkSkin.Palette()
	if darkPal.SurfaceBg == "#0b1220" || darkPal.CardBg == "#162032" {
		t.Errorf("darkSkin.Palette() fell back to hardcoded DefaultTheme slate: %+v", darkPal)
	}
	if darkPal.AccentCyan != "#7aa2f7" || darkPal.PrimaryBg != "#7aa2f7" {
		t.Errorf("darkSkin accents = (%q, %q), want #7aa2f7", darkPal.AccentCyan, darkPal.PrimaryBg)
	}

	// 4. ANSI 256 numeric colors map cleanly to luminance and valid Palette tokens.
	ansiLight := def
	ansiLight.Bg = "255"
	ansiLight.Fg = "16"
	ansiLight.BorderFocus = "33"
	if !ansiLight.IsLight() {
		t.Errorf("ANSI 255 Bg should be light")
	}
	ansiLightPal := ansiLight.Palette()
	if ansiLightPal.SurfaceBg == "#0b1220" || ansiLightPal.CardBg == "#162032" || ansiLightPal.AccentCyan != "33" {
		t.Errorf("unexpected ANSI-256 light palette: %+v", ansiLightPal)
	}

	for _, tc := range []struct {
		bg   string
		want bool
	}{
		{"15", true},
		{"231", true},
		{"255", true},
		{"0", false},
		{"16", false},
		{"235", false},
		{"", false},
		{"invalid", false},
	} {
		if got := (tui.Theme{Bg: tc.bg}).IsLight(); got != tc.want {
			t.Errorf("Theme{Bg:%q}.IsLight() = %v, want %v", tc.bg, got, tc.want)
		}
	}

	// 5. Extracted input/textarea style builders disable blink and honor light skins.
	tiStyles := tui.BuildTextInputStyles(lightSkin)
	if tiStyles.Cursor.Blink {
		t.Errorf("BuildTextInputStyles cursor blink should be disabled")
	}
	taStyles := tui.BuildTextAreaStyles(lightSkin)
	if taStyles.Cursor.Blink {
		t.Errorf("BuildTextAreaStyles cursor blink should be disabled")
	}
	if got := taStyles.Focused.Base.GetBackground(); got == nil {
		t.Errorf("BuildTextAreaStyles Focused.Base missing background")
	}
}

func TestThemeIsLightAndNewMarkdownCacheForThemeRespectsASTBan(t *testing.T) {
	t.Parallel()

	darkTheme := tui.DefaultTheme()
	lightTheme := tui.DefaultTheme()
	lightTheme.Bg = "#f8fafc"
	lightTheme.Fg = "#0f172a"

	darkCache := tui.NewMarkdownCacheForTheme(darkTheme)
	lightCache := tui.NewMarkdownCacheForTheme(lightTheme)

	if darkCache.Style() != "dark" {
		t.Errorf("darkCache.Style() = %q, want \"dark\"", darkCache.Style())
	}
	if lightCache.Style() != "light" {
		t.Errorf("lightCache.Style() = %q, want \"light\"", lightCache.Style())
	}
	if defCache := tui.NewMarkdownCache(); defCache.Style() != "dark" {
		t.Errorf("NewMarkdownCache().Style() = %q, want \"dark\"", defCache.Style())
	}

	md := "# Cluster Report\n\nInspect **payments-api** and `kubectl get po` with [link](https://example.com)."
	darkOut := darkCache.Render("id-1", md, 72)
	lightOut := lightCache.Render("id-1", md, 72)

	for name, out := range map[string]string{"dark": darkOut, "light": lightOut} {
		plain := tui.SanitizeMultiline(out)
		if !strings.Contains(plain, "Cluster Report") || !strings.Contains(plain, "payments-api") {
			t.Errorf("%s markdown missing expected text: %q", name, plain)
		}
		if !strings.Contains(out, "\x1b[") {
			t.Errorf("%s markdown missing SGR styling: %q", name, out)
		}
		if strings.Contains(out, "\x1b]8;") {
			t.Errorf("%s markdown leaked OSC 8 hyperlink: %q", name, out)
		}
		assertNoUnsafeTerminalBytes(t, out, true, true)
	}
	if darkOut == lightOut {
		t.Errorf("expected distinct static SGR styling between dark and light Glamour styles")
	}
	// Cache hit check on light cache.
	if lightOut2 := lightCache.Render("id-1", md, 72); lightOut2 != lightOut || lightCache.CacheHits() != 1 || lightCache.RenderCount() != 1 {
		t.Errorf("light cache hit check failed: hits=%d renders=%d", lightCache.CacheHits(), lightCache.RenderCount())
	}
}

func TestResolveKeyGraphExpandAndEdgesIsolatedToCanvas(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()

	// Active in FocusCanvas with OverlayNone.
	if got := tui.ResolveKey(tui.OverlayNone, tui.FocusCanvas, keyMsg("e"), km); got != tui.ActionToggleGraphExpand {
		t.Errorf("FocusCanvas 'e' = %v, want ActionToggleGraphExpand", got)
	}
	for _, k := range []string{"E", "shift+e"} {
		if got := tui.ResolveKey(tui.OverlayNone, tui.FocusCanvas, keyMsg(k), km); got != tui.ActionToggleGraphEdges {
			t.Errorf("FocusCanvas %q = %v, want ActionToggleGraphEdges", k, got)
		}
	}

	// Never hijack input modes (Command, Filter, Chat).
	for _, focus := range []tui.FocusMode{tui.FocusCommand, tui.FocusFilter, tui.FocusChat} {
		for _, k := range []string{"e", "E", "shift+e"} {
			if got := tui.ResolveKey(tui.OverlayNone, focus, keyMsg(k), km); got != tui.ActionDelegateInput {
				t.Errorf("ResolveKey(OverlayNone, %v, %q) = %v, want ActionDelegateInput", focus, k, got)
			}
		}
	}

	// Never hijack modal overlays.
	for _, ov := range []tui.OverlayKind{tui.OverlayHelp, tui.OverlayPayload, tui.OverlayColumns} {
		for _, k := range []string{"e", "E", "shift+e"} {
			if got := tui.ResolveKey(ov, tui.FocusCanvas, keyMsg(k), km); got != tui.ActionIgnore {
				t.Errorf("ResolveKey(%v, FocusCanvas, %q) = %v, want ActionIgnore", ov, k, got)
			}
		}
	}
}

func TestRenderHelpOverlayUncappedScrollableProgressAndDegenerateBounds(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()
	theme := tui.DefaultTheme()

	// 1. Wide 132x34 (innerW >= 92): uncapped 2-column merge with scroll progress & e/E bindings.
	wideTop := tui.RenderHelpOverlayWithVersion(km, 0, "v0.3.0", theme, 132, 34)
	if wideTop.TotalLines <= 40 {
		t.Fatalf("wide 132x34 TotalLines = %d, want > 40 (uncapped)", wideTop.TotalLines)
	}
	if wideTop.MaxScroll <= 0 {
		t.Fatalf("wide 132x34 MaxScroll = %d, want > 0", wideTop.MaxScroll)
	}
	plainTop := tui.SanitizeMultiline(wideTop.Content)
	for _, want := range []string{"Navigation", "Inspection", "expand/collapse topology", "all/selected wire edges", "Commands (:)", "AI & Policy", "Lines 1-"} {
		if !strings.Contains(plainTop, want) {
			t.Errorf("wide 132x34 top missing %q in:\n%s", want, plainTop)
		}
	}

	wideBot := tui.RenderHelpOverlayWithVersion(km, wideTop.MaxScroll, "v0.3.0", theme, 132, 34)
	plainBot := tui.SanitizeMultiline(wideBot.Content)
	for _, want := range []string{"Overlays", "ctrl+v"} {
		if !strings.Contains(plainBot, want) {
			t.Errorf("wide 132x34 bottom missing %q in:\n%s", want, plainBot)
		}
	}
	for _, want := range []string{"Resources", "refgrant"} {
		found := false
		for off := 0; off <= wideTop.MaxScroll && !found; off++ {
			found = strings.Contains(tui.SanitizeMultiline(tui.RenderHelpOverlayWithVersion(km, off, "v0.3.0", theme, 132, 34).Content), want)
		}
		if !found {
			t.Errorf("wide 132x34 missing %q across scroll range", want)
		}
	}

	// 2. Narrow 76x24 (innerW < 92): stacked uncapped layout with scroll progress.
	narrowTop := tui.RenderHelpOverlayWithVersion(km, 0, "v0.3.0", theme, 76, 24)
	if narrowTop.MaxScroll <= 0 || narrowTop.TotalLines <= 70 {
		t.Fatalf("narrow 76x24 expected uncapped stacked lines > 70 and MaxScroll > 0, got total=%d maxScroll=%d", narrowTop.TotalLines, narrowTop.MaxScroll)
	}
	narrowBot := tui.RenderHelpOverlayWithVersion(km, narrowTop.MaxScroll, "v0.3.0", theme, 76, 24)
	plainNarrowBot := tui.SanitizeMultiline(narrowBot.Content)
	for _, want := range []string{"Resources", "refgrant", "sneg"} {
		if !strings.Contains(plainNarrowBot, want) {
			t.Errorf("narrow 76x24 bottom missing %q in:\n%s", want, plainNarrowBot)
		}
	}

	// 3. Tall 132x60 fits without scroll (MaxScroll == 0).
	tall := tui.RenderHelpOverlayWithVersion(km, 0, "v0.3.0", theme, 132, 60)
	if tall.MaxScroll != 0 {
		t.Errorf("tall 132x60 MaxScroll = %d, want 0 (total=%d)", tall.MaxScroll, tall.TotalLines)
	}

	// 4. Degenerate viewports, out-of-range scroll offsets, and ANSI-injected version string.
	if zero := tui.RenderHelpOverlayWithVersion(km, 0, "v0.3.0", theme, 0, 0); zero.Content != "" {
		t.Errorf("0x0 expected empty content, got %q", zero.Content)
	}
	for _, tc := range []struct {
		w, h, scroll int
		ver          string
	}{
		{40, 10, -5, "v0.3.0"},
		{40, 10, 9999, "\x1b[2J\x1b]52;c;pwn\x07v0.3.0"},
		{20, 6, 0, "v0.3.0"},
		{10, 3, 2, "v0.3.0"},
	} {
		res := tui.RenderHelpOverlayWithVersion(km, tc.scroll, tc.ver, theme, tc.w, tc.h)
		assertNoUnsafeTerminalBytes(t, res.Content, true, true)
		lines := strings.Split(res.Content, "\n")
		if len(lines) > tc.h {
			t.Errorf("%dx%d lines = %d > %d", tc.w, tc.h, len(lines), tc.h)
		}
	}
}

// TestOverlayHelpAndPayloadSearchKeyRoutingAndEscPrecedence verifies CO-6:
// OverlayHelp and OverlayPayload route "/" and "n"/"N" cleanly, delegate typing while
// search input is active, and clear active search on Esc before closing the overlay.
func TestOverlayHelpAndPayloadSearchKeyRoutingAndEscPrecedence(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()

	for _, ov := range []tui.OverlayKind{tui.OverlayHelp, tui.OverlayPayload} {
		// Base ResolveKey routes "/", "n", "N", "shift+n" inside OverlayHelp and OverlayPayload.
		for k, want := range map[string]tui.KeyAction{
			"/":       tui.ActionOpenFilter,
			"n":       tui.ActionSearchNext,
			"N":       tui.ActionSearchPrev,
			"shift+n": tui.ActionSearchPrev,
		} {
			if got := tui.ResolveKey(ov, tui.FocusCanvas, keyMsg(k), km); got != want {
				t.Errorf("ResolveKey(%v, FocusCanvas, %q) = %v, want %v", ov, k, got, want)
			}
		}

		// Opening OverlayPayload/OverlayHelp from canvas FocusFilter must NOT break overlay Esc/q/scroll.
		if got := tui.ResolveKey(ov, tui.FocusFilter, keyMsg("esc"), km); got != tui.ActionOverlayClose {
			t.Errorf("ResolveKey(%v, FocusFilter, esc) = %v, want ActionOverlayClose", ov, got)
		}
		if got := tui.ResolveKey(ov, tui.FocusFilter, keyMsg("j"), km); got != tui.ActionScrollDown {
			t.Errorf("ResolveKey(%v, FocusFilter, j) = %v, want ActionScrollDown", ov, got)
		}

		// While typing inside overlay "/" search bar (searchInputActive=true):
		// printable keys delegate to input, Enter submits, Esc cancels input without closing overlay.
		for k, want := range map[string]tui.KeyAction{
			"ctrl+c": tui.ActionCtrlC,
			"esc":    tui.ActionCancelInput,
			"enter":  tui.ActionSubmit,
			"q":      tui.ActionDelegateInput,
			"?":      tui.ActionDelegateInput,
			"j":      tui.ActionDelegateInput,
			"n":      tui.ActionDelegateInput,
			"N":      tui.ActionDelegateInput,
			"/":      tui.ActionDelegateInput,
		} {
			if got := tui.ResolveOverlayKeyWithSearch(ov, keyMsg(k), km, true, false); got != want {
				t.Errorf("ResolveOverlayKeyWithSearch(%v, %q, inputActive=true) = %v, want %v", ov, k, got, want)
			}
		}

		// With an active committed search query (searchInputActive=false, searchQueryActive=true):
		// 1st Esc clears search (ActionOverlayClearSearch) instead of closing the overlay.
		if got := tui.ResolveOverlayKeyWithSearch(ov, keyMsg("esc"), km, false, true); got != tui.ActionOverlayClearSearch {
			t.Errorf("ResolveOverlayKeyWithSearch(%v, esc, queryActive=true) = %v, want ActionOverlayClearSearch", ov, got)
		}
		if got := tui.ResolveOverlayKeyWithSearch(ov, keyMsg("n"), km, false, true); got != tui.ActionSearchNext {
			t.Errorf("ResolveOverlayKeyWithSearch(%v, n, queryActive=true) = %v, want ActionSearchNext", ov, got)
		}
		if got := tui.ResolveOverlayKeyWithSearch(ov, keyMsg("N"), km, false, true); got != tui.ActionSearchPrev {
			t.Errorf("ResolveOverlayKeyWithSearch(%v, N, queryActive=true) = %v, want ActionSearchPrev", ov, got)
		}

		// After search is cleared (searchInputActive=false, searchQueryActive=false):
		// 2nd Esc closes the overlay.
		if got := tui.ResolveOverlayKeyWithSearch(ov, keyMsg("esc"), km, false, false); got != tui.ActionOverlayClose {
			t.Errorf("ResolveOverlayKeyWithSearch(%v, esc, queryActive=false) = %v, want ActionOverlayClose", ov, got)
		}
	}

	// OverlayColumns and OverlaySecretDecode do NOT intercept "/" or "n"/"N".
	for _, ov := range []tui.OverlayKind{tui.OverlayColumns, tui.OverlaySecretDecode} {
		for _, k := range []string{"/", "n", "N", "shift+n"} {
			if got := tui.ResolveKey(ov, tui.FocusCanvas, keyMsg(k), km); got != tui.ActionIgnore {
				t.Errorf("ResolveKey(%v, FocusCanvas, %q) = %v, want ActionIgnore", ov, k, got)
			}
		}
	}
}

func TestKeyMapS3BindingsZeroCollisionAndSecretOverlayMatrix(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()

	// Assert zero duplicate keys across ALL FocusCanvas bindings including S3 additions.
	allCanvasBindings := []key.Binding{
		km.CtrlC, km.OverlayPayload, km.ToggleDrawer, km.CanvasEsc, km.Enter,
		km.SwitchFocus, km.PageUp, km.PageDown, km.ScrollDown, km.ScrollUp,
		km.ScrollTop, km.ScrollBottom, km.Logs, km.LogFollow, km.Describe, km.YAML,
		km.SecretDecode, km.Diagnose, km.ToggleTopo, km.ToggleGraphExpand, km.ToggleGraphEdges,
		km.ToggleWrap, km.OpenColumns, km.ToggleWide, km.CycleSort, km.AllNamespaces,
		km.ToggleLive, km.Refresh, km.Chip1, km.Chip2, km.Chip3,
		km.Chip4, km.OpenCommand, km.OpenFilter, km.SearchNext, km.SearchPrev,
		km.FocusChat, km.OverlayHelp, km.Quit,
		km.ResizeLeft, km.ResizeRight, km.CanvasResizeLeft, km.CanvasResizeRight, km.ResizeReset,
		km.Copy,
		km.ExecShell, km.DebugPod, km.PortForward,
		km.RolloutRestart, km.DeleteResource, km.CordonNode, km.UncordonNode, km.TriggerCronJob,
	}
	seen := make(map[string]string, len(allCanvasBindings)*2)
	for _, b := range allCanvasBindings {
		desc := b.Help().Key + " " + b.Help().Desc
		for _, k := range b.Keys() {
			if prev, dup := seen[k]; dup {
				t.Errorf("FocusCanvas duplicate key %q across %q and %q", k, prev, desc)
			}
			seen[k] = desc
		}
	}

	// Verify every S3 FocusCanvas key resolves to its expected KeyAction.
	s3Canvas := map[string]tui.KeyAction{
		"n":       tui.ActionSearchNext,
		"N":       tui.ActionSearchPrev,
		"shift+n": tui.ActionSearchPrev,
		"f":       tui.ActionToggleLogFollow,
		"x":       tui.ActionSecretDecode,
		"S":       tui.ActionExecShell,
		"shift+s": tui.ActionExecShell,
		"B":       tui.ActionDebugPod,
		"shift+b": tui.ActionDebugPod,
		"F":       tui.ActionPortForward,
		"shift+f": tui.ActionPortForward,
		"R":       tui.ActionRolloutRestart,
		"shift+r": tui.ActionRolloutRestart,
		"D":       tui.ActionDeleteResource,
		"shift+d": tui.ActionDeleteResource,
		"C":       tui.ActionCordonNode,
		"shift+c": tui.ActionCordonNode,
		"U":       tui.ActionUncordonNode,
		"shift+u": tui.ActionUncordonNode,
		"T":       tui.ActionTriggerCronJob,
		"shift+t": tui.ActionTriggerCronJob,
	}
	for k, want := range s3Canvas {
		if got := tui.ResolveKey(tui.OverlayNone, tui.FocusCanvas, keyMsg(k), km); got != want {
			t.Errorf("FocusCanvas %q = %v, want %v", k, got, want)
		}
		// Never hijack input typing modes.
		for _, focus := range []tui.FocusMode{tui.FocusCommand, tui.FocusFilter, tui.FocusChat} {
			if got := tui.ResolveKey(tui.OverlayNone, focus, keyMsg(k), km); got != tui.ActionDelegateInput {
				t.Errorf("focus %v key %q = %v, want ActionDelegateInput", focus, k, got)
			}
		}
	}

	// OverlaySecretDecode modal key matrix (zero ctrl+y copy egress).
	secretCases := map[string]tui.KeyAction{
		"ctrl+c": tui.ActionCtrlC,
		"esc":    tui.ActionOverlayClose,
		"q":      tui.ActionOverlayClose,
		"x":      tui.ActionOverlayClose,
		"space":  tui.ActionSecretToggleReveal,
		"r":      tui.ActionSecretToggleReveal,
		"j":      tui.ActionScrollDown,
		"k":      tui.ActionScrollUp,
		"pgup":   tui.ActionPageUp,
		"pgdown": tui.ActionPageDown,
		"g":      tui.ActionScrollTop,
		"G":      tui.ActionScrollBottom,
		"ctrl+y": tui.ActionIgnore,
		"ctrl+v": tui.ActionIgnore,
		"S":      tui.ActionIgnore,
		"B":      tui.ActionIgnore,
		"F":      tui.ActionIgnore,
		"D":      tui.ActionIgnore,
	}
	for k, want := range secretCases {
		if got := tui.ResolveKey(tui.OverlaySecretDecode, tui.FocusCanvas, keyMsg(k), km); got != want {
			t.Errorf("OverlaySecretDecode %q = %v, want %v", k, got, want)
		}
	}

	// Verify HelpSections documents S3 keys clearly.
	var helpJoined strings.Builder
	for _, sec := range tui.HelpSections(km) {
		for _, b := range sec.Bindings {
			h := b.Help()
			helpJoined.WriteString(h.Key + " " + h.Desc + "\n")
		}
	}
	helpText := helpJoined.String()
	for _, want := range []string{"n/N", "decode secret", "log follow", "exec", "debug", "port-forward", "ctrl+l", "redraw screen"} {
		if !strings.Contains(strings.ToLower(helpText), strings.ToLower(want)) {
			t.Errorf("HelpSections missing %q in:\n%s", want, helpText)
		}
	}
}

func TestCtrlLRedrawKeyMatrixAndModelClearScreen(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()
	for _, overlay := range []tui.OverlayKind{tui.OverlayNone, tui.OverlayHelp, tui.OverlayPayload, tui.OverlayColumns, tui.OverlaySecretDecode, tui.OverlayConnect} {
		for _, focus := range []tui.FocusMode{tui.FocusCanvas, tui.FocusChat, tui.FocusCommand, tui.FocusFilter} {
			if got := tui.ResolveKey(overlay, focus, keyMsg("ctrl+l"), km); got != tui.ActionRedraw {
				t.Errorf("ResolveKey(overlay=%v, focus=%v, ctrl+l) = %v, want ActionRedraw", overlay, focus, got)
			}
		}
	}
	if got := tui.ResolveOverlayKeyWithSearch(tui.OverlayHelp, keyMsg("ctrl+l"), km, true, true); got != tui.ActionRedraw {
		t.Errorf("ResolveOverlayKeyWithSearch(ctrl+l) = %v, want ActionRedraw", got)
	}

	m := tui.NewModel(tui.Options{
		Dispatcher:  newFakeDispatcher("gke-test", "prod"),
		InitialView: ":po",
	})
	initAndResize(t, m, 120, 36)
	_, cmd := m.Update(keyMsg("ctrl+l"))
	if cmd == nil {
		t.Fatal("expected Ctrl+L to return non-nil Bubble Tea redraw command")
	}
	msgs := execCmd(t, cmd)
	if len(msgs) < 2 {
		t.Fatalf("expected Ctrl+L redraw batch to emit ClearScreen + RequestWindowSize messages, got %d (%#v)", len(msgs), msgs)
	}
}

func TestOverlayConnectKeyRoutingAndGlobalCtrlPreserved(t *testing.T) {
	t.Parallel()

	km := tui.DefaultKeyMap()
	cases := map[string]tui.KeyAction{
		"ctrl+c": tui.ActionCtrlC,
		"ctrl+l": tui.ActionRedraw,
		"esc":    tui.ActionOverlayClose,
		"enter":  tui.ActionSubmit,
		"tab":    tui.ActionDelegateInput,
		"i":      tui.ActionDelegateInput,
		"q":      tui.ActionDelegateInput,
		"/":      tui.ActionDelegateInput,
		"n":      tui.ActionDelegateInput,
		"ctrl+v": tui.ActionDelegateInput,
		"ctrl+t": tui.ActionDelegateInput,
	}
	for k, want := range cases {
		for _, focus := range []tui.FocusMode{tui.FocusCanvas, tui.FocusChat, tui.FocusCommand, tui.FocusFilter} {
			if got := tui.ResolveKey(tui.OverlayConnect, focus, keyMsg(k), km); got != want {
				t.Errorf("ResolveKey(OverlayConnect, %v, %q) = %v, want %v", focus, k, got, want)
			}
		}
		if got := tui.ResolveOverlayKeyWithSearch(tui.OverlayConnect, keyMsg(k), km, false, false); got != want {
			t.Errorf("ResolveOverlayKeyWithSearch(OverlayConnect, %q) = %v, want %v", k, got, want)
		}
	}
}
