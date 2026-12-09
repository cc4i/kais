package tui

import (
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/lipgloss/v2"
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

// IsLight reports whether the theme's background color has relative sRGB luminance > 0.50.
// Unparseable or empty background tokens conservatively return false (dark).
func (t Theme) IsLight() bool {
	r, g, b, ok := parseSkinColorRGB(t.Bg)
	if !ok {
		return false
	}
	lum := 0.2126*float64(r)/255.0 + 0.7152*float64(g)/255.0 + 0.0722*float64(b)/255.0
	return lum > 0.50
}

// Palette returns the semantic surface, card, muted, and accent colors derived from the active Theme.
// DefaultTheme() returns its exact legacy hex palette bit-for-bit; custom light/dark k9s skins
// derive harmonious surfaces dynamically from the skin's tokens.
func (t Theme) Palette() Palette {
	def := DefaultTheme()
	if t == def {
		return Palette{
			MutedFg:    "#94a3b8",
			SubtleFg:   "#64748b",
			SurfaceBg:  "#0b1220",
			CardBg:     "#162032",
			SelectedBg: "#1e3a5f",
			AccentCyan: "#22d3ee",
			BadgeBg:    "#1e293b",
			PrimaryBg:  "#2563eb",
		}
	}

	bg := nonEmpty(t.Bg, def.Bg)
	fg := nonEmpty(t.Fg, def.Fg)
	light := t.IsLight()

	accent := t.BorderFocus
	if light && (accent == "" || accent == def.BorderFocus) {
		if t.TableCursorBg != "" && t.TableCursorBg != def.TableCursorBg {
			accent = t.TableCursorBg
		} else {
			accent = "#0284c7"
		}
	} else {
		accent = nonEmpty(accent, "#22d3ee")
	}

	selSource := accent
	if t.TableCursorBg != "" && !(light && t.TableCursorBg == def.TableCursorBg) {
		selSource = t.TableCursorBg
	}

	if light {
		surfaceBg := blendHexColor(bg, fg, 0.04, "#f1f5f9")
		cardBg := blendHexColor(bg, fg, 0.09, "#e2e8f0")
		selectedBg := blendHexColor(bg, selSource, 0.22, "#dbeafe")
		subtleFg := blendHexColor(fg, bg, 0.45, "#64748b")
		mutedFg := blendHexColor(fg, bg, 0.30, "#475569")
		if t.TableHeaderFg != "" && t.TableHeaderFg != def.TableHeaderFg {
			mutedFg = t.TableHeaderFg
		}
		badgeBg := cardBg
		if t.TitleBg != "" && t.TitleBg != def.TitleBg {
			badgeBg = t.TitleBg
		}
		return Palette{
			MutedFg:    mutedFg,
			SubtleFg:   subtleFg,
			SurfaceBg:  surfaceBg,
			CardBg:     cardBg,
			SelectedBg: selectedBg,
			AccentCyan: accent,
			BadgeBg:    badgeBg,
			PrimaryBg:  accent,
		}
	}

	surfaceBg := blendHexColor(bg, "#000000", 0.18, "#0b1220")
	cardBg := blendHexColor(bg, fg, 0.10, "#162032")
	selectedBg := blendHexColor(bg, selSource, 0.22, "#1e3a5f")
	subtleFg := blendHexColor(fg, bg, 0.45, "#64748b")
	mutedFg := blendHexColor(fg, bg, 0.35, nonEmpty(t.TableHeaderFg, "#94a3b8"))
	if t.TableHeaderFg != "" && t.TableHeaderFg != def.TableHeaderFg {
		mutedFg = t.TableHeaderFg
	}
	badgeBg := cardBg
	if t.TitleBg != "" && t.TitleBg != def.TitleBg {
		badgeBg = t.TitleBg
	}
	return Palette{
		MutedFg:    mutedFg,
		SubtleFg:   subtleFg,
		SurfaceBg:  surfaceBg,
		CardBg:     cardBg,
		SelectedBg: selectedBg,
		AccentCyan: accent,
		BadgeBg:    badgeBg,
		PrimaryBg:  nonEmpty(t.BorderFocus, "#2563eb"),
	}
}

// BuildTextInputStyles builds non-blinking single-line textinput styles derived from theme tokens.
func BuildTextInputStyles(theme Theme) textinput.Styles {
	return buildTextInputStyles(theme)
}

// BuildTextAreaStyles builds non-blinking multi-line Kopilot composer textarea styles derived from theme tokens.
func BuildTextAreaStyles(theme Theme) textarea.Styles {
	return buildTextAreaStyles(theme)
}

func buildTextInputStyles(theme Theme) textinput.Styles {
	def := DefaultTheme()
	pal := theme.Palette()
	light := theme.IsLight()
	st := textinput.DefaultStyles(!light)
	st.Cursor.Blink = false

	accentToken := nonEmpty(theme.BorderFocus, pal.AccentCyan)
	if light && theme.BorderFocus == def.BorderFocus {
		accentToken = pal.AccentCyan
	}
	accent := lipgloss.Color(accentToken)
	fg := lipgloss.Color(nonEmpty(theme.Fg, def.Fg))
	muted := lipgloss.Color(pal.MutedFg)
	subtle := lipgloss.Color(pal.SubtleFg)

	st.Cursor.Color = accent
	st.Focused.Prompt = lipgloss.NewStyle().Foreground(accent).Bold(true)
	st.Focused.Text = lipgloss.NewStyle().Foreground(fg)
	st.Focused.Placeholder = lipgloss.NewStyle().Foreground(muted)
	st.Focused.Suggestion = lipgloss.NewStyle().Foreground(subtle)

	st.Blurred.Prompt = lipgloss.NewStyle().Foreground(subtle)
	st.Blurred.Text = lipgloss.NewStyle().Foreground(fg)
	st.Blurred.Placeholder = lipgloss.NewStyle().Foreground(muted)
	st.Blurred.Suggestion = lipgloss.NewStyle().Foreground(subtle)
	return st
}

func buildTextAreaStyles(theme Theme) textarea.Styles {
	def := DefaultTheme()
	pal := theme.Palette()
	light := theme.IsLight()
	st := textarea.DefaultStyles(!light)
	st.Cursor.Blink = false

	accentToken := nonEmpty(theme.BorderFocus, pal.AccentCyan)
	if light && theme.BorderFocus == def.BorderFocus {
		accentToken = pal.AccentCyan
	}
	focusTextToken := nonEmpty(theme.TitleFg, nonEmpty(theme.Fg, def.TitleFg))
	if light && theme.TitleFg == def.TitleFg {
		focusTextToken = nonEmpty(theme.Fg, def.Fg)
	}

	cardBg := lipgloss.Color(pal.CardBg)
	surfBg := lipgloss.Color(pal.SurfaceBg)
	focusFg := lipgloss.Color(focusTextToken)
	blurFg := lipgloss.Color(nonEmpty(theme.Fg, def.Fg))
	placeholderFg := lipgloss.Color(pal.MutedFg)
	focusPromptFg := lipgloss.Color(accentToken)
	blurPromptFg := lipgloss.Color(pal.SubtleFg)

	st.Cursor.Color = focusPromptFg
	st.Focused.Base = lipgloss.NewStyle().Background(cardBg)
	st.Focused.Text = lipgloss.NewStyle().Foreground(focusFg).Background(cardBg)
	st.Focused.CursorLine = lipgloss.NewStyle().Foreground(focusFg).Background(cardBg)
	st.Focused.Placeholder = lipgloss.NewStyle().Foreground(placeholderFg).Background(cardBg)
	st.Focused.EndOfBuffer = lipgloss.NewStyle().Background(cardBg)
	st.Focused.Prompt = lipgloss.NewStyle().Foreground(focusPromptFg).Background(cardBg)

	st.Blurred.Base = lipgloss.NewStyle().Background(surfBg)
	st.Blurred.Text = lipgloss.NewStyle().Foreground(blurFg).Background(surfBg)
	st.Blurred.CursorLine = lipgloss.NewStyle().Foreground(blurFg).Background(surfBg)
	st.Blurred.Placeholder = lipgloss.NewStyle().Foreground(placeholderFg).Background(surfBg)
	st.Blurred.EndOfBuffer = lipgloss.NewStyle().Background(surfBg)
	st.Blurred.Prompt = lipgloss.NewStyle().Foreground(blurPromptFg).Background(surfBg)
	return st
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

// LoadTheme reads a k9s skin YAML file strictly read-only from skinsDir via confined os.OpenRoot
// and root.Lstat (rejecting symlinks and non-regular files), honoring default.yaml exclusively
// when present as a regular file and falling back per-field (or completely on missing/symlinked/
// oversized/malformed files) to DefaultTheme.
func LoadTheme(skinsDir string) Theme {
	def := DefaultTheme()
	dir := strings.TrimSpace(skinsDir)
	if dir == "" {
		return def
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		return def
	}
	defer func() { _ = root.Close() }()

	candidate, ok := pickSkinFile(root)
	if !ok {
		return def
	}

	f, err := root.Open(candidate)
	if err != nil {
		return def
	}
	defer func() { _ = f.Close() }()

	fi, statErr := f.Stat()
	if statErr != nil || !fi.Mode().IsRegular() {
		return def
	}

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

func pickSkinFile(root *os.Root) (string, bool) {
	if lst, err := root.Lstat("default.yaml"); err == nil {
		if lst.Mode()&os.ModeSymlink != 0 {
			return "", false
		}
		if lst.Mode().IsRegular() {
			return "default.yaml", true
		}
	}

	dirFile, err := root.Open(".")
	if err != nil {
		return "", false
	}
	defer func() { _ = dirFile.Close() }()

	entries, err := dirFile.ReadDir(-1)
	if err != nil {
		return "", false
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".yaml") {
			continue
		}
		lst, lErr := root.Lstat(name)
		if lErr != nil || lst.Mode()&os.ModeSymlink != 0 || !lst.Mode().IsRegular() {
			continue
		}
		return name, true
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

var ansi16RGB = [16][3]uint8{
	{0, 0, 0},
	{128, 0, 0},
	{0, 128, 0},
	{128, 128, 0},
	{0, 0, 128},
	{128, 0, 128},
	{0, 128, 128},
	{192, 192, 192},
	{128, 128, 128},
	{255, 0, 0},
	{0, 255, 0},
	{255, 255, 0},
	{0, 0, 255},
	{255, 0, 255},
	{0, 255, 255},
	{255, 255, 255},
}

var xtermCubeLevels = [6]uint8{0, 95, 135, 175, 215, 255}

var xtermGrayLevels = [24]uint8{
	8, 18, 28, 38, 48, 58, 68, 78, 88, 98, 108, 118,
	128, 138, 148, 158, 168, 178, 188, 198, 208, 218, 228, 238,
}

func parseSkinColorRGB(s string) (uint8, uint8, uint8, bool) {
	trimmed := strings.TrimSpace(s)
	if !isValidSkinColor(trimmed) {
		return 0, 0, 0, false
	}
	if len(trimmed) == 7 && trimmed[0] == '#' {
		rv, errR := strconv.ParseUint(trimmed[1:3], 16, 8)
		gv, errG := strconv.ParseUint(trimmed[3:5], 16, 8)
		bv, errB := strconv.ParseUint(trimmed[5:7], 16, 8)
		if errR != nil || errG != nil || errB != nil {
			return 0, 0, 0, false
		}
		return uint8(rv), uint8(gv), uint8(bv), true
	}
	n, err := strconv.Atoi(trimmed)
	if err != nil || n < 0 || n > 255 {
		return 0, 0, 0, false
	}
	switch {
	case n < 16:
		c := ansi16RGB[n]
		return c[0], c[1], c[2], true
	case n < 232:
		idx := n - 16
		return xtermCubeLevels[idx/36], xtermCubeLevels[(idx/6)%6], xtermCubeLevels[idx%6], true
	default:
		v := xtermGrayLevels[n-232]
		return v, v, v, true
	}
}

func blendHexColor(a, b string, ratio float64, fallback string) string {
	ar, ag, ab, okA := parseSkinColorRGB(a)
	br, bg, bb, okB := parseSkinColorRGB(b)
	if !okA || !okB {
		return fallback
	}
	t := min(max(ratio, 0.0), 1.0)
	blendChan := func(c1, c2 uint8) uint8 {
		v := int(math.Round(float64(c1)*(1.0-t) + float64(c2)*t))
		if v <= 0 {
			return 0
		}
		if v >= 255 {
			return 255
		}
		return uint8(v)
	}
	return fmt.Sprintf("#%02x%02x%02x", blendChan(ar, br), blendChan(ag, bg), blendChan(ab, bb))
}
