package tui

import (
	"io"
	"io/fs"
	"os"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

const maxSkinBytes = 64 << 10

// Theme defines the palette tokens used across the Bubble Tea v2 canvas, Chrome, and tables.
type Theme struct {
	Fg              string
	Bg              string
	BorderFg        string
	BorderFocus     string
	TitleFg         string
	TitleBg         string
	StatusError     string
	StatusHighlight string
	StatusAdd       string
	StatusModify    string
	TableFg         string
	TableBg         string
	TableCursorFg   string
	TableCursorBg   string
	TableHeaderFg   string
	TableHeaderBg   string
}

// Palette defines extended mockup surface, card, muted, and semantic accent colors derived from a Theme.
type Palette struct {
	MutedFg    string
	SubtleFg   string
	SurfaceBg  string
	CardBg     string
	SelectedBg string
	AccentCyan string
	BadgeBg    string
	PrimaryBg  string
}

// Palette returns the semantic surface, card, muted, and accent colors derived from the active Theme.
func (t Theme) Palette() Palette {
	return Palette{
		MutedFg:    nonEmpty(t.TableHeaderFg, "#94a3b8"),
		SubtleFg:   "#64748b",
		SurfaceBg:  "#0b1220",
		CardBg:     "#162032",
		SelectedBg: "#1e3a5f",
		AccentCyan: "#22d3ee",
		BadgeBg:    nonEmpty(t.TitleBg, "#1e293b"),
		PrimaryBg:  "#2563eb",
	}
}

// DefaultTheme returns the built-in high-contrast dark theme.
func DefaultTheme() Theme {
	return Theme{
		Fg:              "#e2e8f0",
		Bg:              "#0f172a",
		BorderFg:        "#475569",
		BorderFocus:     "#38bdf8",
		TitleFg:         "#f8fafc",
		TitleBg:         "#1e293b",
		StatusError:     "#f87171",
		StatusHighlight: "#facc15",
		StatusAdd:       "#4ade80",
		StatusModify:    "#fb923c",
		TableFg:         "#e2e8f0",
		TableBg:         "#0f172a",
		TableCursorFg:   "#0f172a",
		TableCursorBg:   "#38bdf8",
		TableHeaderFg:   "#94a3b8",
		TableHeaderBg:   "#1e293b",
	}
}

type k9sSkinFile struct {
	K9s struct {
		Body struct {
			FgColor string `yaml:"fgColor"`
			BgColor string `yaml:"bgColor"`
		} `yaml:"body"`
		Frame struct {
			Border struct {
				FgColor    string `yaml:"fgColor"`
				FocusColor string `yaml:"focusColor"`
			} `yaml:"border"`
			Title struct {
				FgColor string `yaml:"fgColor"`
				BgColor string `yaml:"bgColor"`
			} `yaml:"title"`
			Status struct {
				ErrorColor     string `yaml:"errorColor"`
				HighlightColor string `yaml:"highlightColor"`
				AddColor       string `yaml:"addColor"`
				ModifyColor    string `yaml:"modifyColor"`
			} `yaml:"status"`
		} `yaml:"frame"`
		Views struct {
			Table struct {
				FgColor       string `yaml:"fgColor"`
				BgColor       string `yaml:"bgColor"`
				CursorFgColor string `yaml:"cursorFgColor"`
				CursorBgColor string `yaml:"cursorBgColor"`
				Header        struct {
					FgColor string `yaml:"fgColor"`
					BgColor string `yaml:"bgColor"`
				} `yaml:"header"`
			} `yaml:"table"`
		} `yaml:"views"`
	} `yaml:"k9s"`
}

// LoadTheme reads a k9s skin YAML file strictly read-only from skinsDir via os.DirFS,
// honoring default.yaml exclusively when present as a regular file and falling back per-field
// (or completely on missing/oversized/malformed files) to DefaultTheme.
func LoadTheme(skinsDir string) Theme {
	def := DefaultTheme()
	dir := strings.TrimSpace(skinsDir)
	if dir == "" {
		return def
	}

	rootFS := os.DirFS(dir)
	candidate, ok := pickSkinFile(rootFS)
	if !ok {
		return def
	}

	f, err := rootFS.Open(candidate)
	if err != nil {
		return def
	}
	defer func() { _ = f.Close() }()

	data, err := io.ReadAll(io.LimitReader(f, maxSkinBytes+1))
	if err != nil || len(data) > maxSkinBytes {
		return def
	}

	var skin k9sSkinFile
	if err := yaml.Unmarshal(data, &skin); err != nil {
		return def
	}

	theme := def
	pairs := []struct {
		dst *string
		src string
	}{
		{&theme.Fg, skin.K9s.Body.FgColor},
		{&theme.Bg, skin.K9s.Body.BgColor},
		{&theme.BorderFg, skin.K9s.Frame.Border.FgColor},
		{&theme.BorderFocus, skin.K9s.Frame.Border.FocusColor},
		{&theme.TitleFg, skin.K9s.Frame.Title.FgColor},
		{&theme.TitleBg, skin.K9s.Frame.Title.BgColor},
		{&theme.StatusError, skin.K9s.Frame.Status.ErrorColor},
		{&theme.StatusHighlight, skin.K9s.Frame.Status.HighlightColor},
		{&theme.StatusAdd, skin.K9s.Frame.Status.AddColor},
		{&theme.StatusModify, skin.K9s.Frame.Status.ModifyColor},
		{&theme.TableFg, skin.K9s.Views.Table.FgColor},
		{&theme.TableBg, skin.K9s.Views.Table.BgColor},
		{&theme.TableCursorFg, skin.K9s.Views.Table.CursorFgColor},
		{&theme.TableCursorBg, skin.K9s.Views.Table.CursorBgColor},
		{&theme.TableHeaderFg, skin.K9s.Views.Table.Header.FgColor},
		{&theme.TableHeaderBg, skin.K9s.Views.Table.Header.BgColor},
	}
	for _, p := range pairs {
		applySkinColor(p.dst, p.src)
	}
	return theme
}

func pickSkinFile(rootFS fs.FS) (string, bool) {
	if info, err := fs.Stat(rootFS, "default.yaml"); err == nil && info.Mode().IsRegular() {
		return "default.yaml", true
	}

	entries, err := fs.ReadDir(rootFS, ".")
	if err != nil {
		return "", false
	}
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".yaml") {
			continue
		}
		info, statErr := fs.Stat(rootFS, name)
		if statErr == nil && info.Mode().IsRegular() {
			return name, true
		}
	}
	return "", false
}

func applySkinColor(dst *string, val string) {
	trimmed := strings.TrimSpace(val)
	if isValidSkinColor(trimmed) {
		*dst = trimmed
	}
}

func isValidSkinColor(s string) bool {
	if len(s) == 7 && s[0] == '#' {
		for i := 1; i < len(s); i++ {
			c := s[i]
			isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
			if !isHex {
				return false
			}
		}
		return true
	}
	if len(s) >= 1 && len(s) <= 3 {
		for i := 0; i < len(s); i++ {
			if s[i] < '0' || s[i] > '9' {
				return false
			}
		}
		n, err := strconv.Atoi(s)
		return err == nil && n >= 0 && n <= 255
	}
	return false
}
