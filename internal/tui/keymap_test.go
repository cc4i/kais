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
		km.Diagnose, km.ToggleTopo, km.ToggleLive, km.Refresh, km.Chip1, km.Chip2, km.Chip3,
		km.Chip4, km.OpenCommand, km.OpenFilter, km.FocusChat, km.OverlayHelp, km.Quit,
		km.ResizeLeft, km.ResizeRight, km.CanvasResizeLeft, km.CanvasResizeRight, km.ResizeReset,
	)
	assertNoDuplicateKeys("FocusChat",
		km.CtrlC, km.OverlayPayload, km.ToggleDrawer, km.ChatEsc,
		km.Enter, km.InsertNewline, km.SwitchFocus, km.PageUp, km.PageDown,
		km.ResizeLeft, km.ResizeRight,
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
	if len(sections) != 4 {
		t.Errorf("HelpSections count = %d, want 4 (Navigation, Inspection, Kopilot, Overlays)", len(sections))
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
