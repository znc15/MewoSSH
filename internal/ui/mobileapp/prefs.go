package mobileapp

import (
	"context"
	"math"
	"strings"

	"mewossh/assets"
	"mewossh/internal/storage"
	"mewossh/internal/ui/mobileapp/termweb"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
)

const mobilePrefsKey = "mewossh.mobile.prefs"

// MobilePrefs holds persistent mobile-specific preferences stored in SQLite.
type MobilePrefs struct {
	Language              string            `json:"language"`
	FollowSystemTheme     bool              `json:"follow_system_theme"`
	Dark                  bool              `json:"dark"`
	ColorScheme           theme.ColorScheme `json:"color_scheme"`
	CustomAccentHex       string            `json:"custom_accent_hex"`
	UIFont                theme.FontChoice  `json:"ui_font"`
	TerminalFont          string            `json:"terminal_font"`
	TerminalCustomFont    string            `json:"terminal_custom_font"`
	TerminalFontSize      int               `json:"terminal_font_size"`
	TerminalLineHeight    float64           `json:"terminal_line_height"`
	TerminalLetterSpacing float64           `json:"terminal_letter_spacing"`
	TerminalPadding       string            `json:"terminal_padding"`
	TerminalCursorStyle   string            `json:"terminal_cursor_style"`
	TerminalCursorBlink   bool              `json:"terminal_cursor_blink"`
	TerminalScrollback    int               `json:"terminal_scrollback"`
	TerminalTheme         string            `json:"terminal_theme"`
	MultilinePasteConfirm bool              `json:"multiline_paste_confirm"`
	DefaultKeepAliveSec   int               `json:"default_keepalive_sec"`
	SFTPDefaultConflict   string            `json:"sftp_default_conflict"`
	AutoSyncEnabled       bool              `json:"auto_sync_enabled"`
	AutoSyncIntervalSec   int               `json:"auto_sync_interval_sec"`
	AutoSnapshotOnSync    bool              `json:"auto_snapshot_on_sync"`
	PrivacyMask           bool              `json:"privacy_mask"`
	MonitorEnabled        bool              `json:"monitor_enabled"`
	AutoReconnect         bool              `json:"auto_reconnect"`
	SFTPFollowCWD         bool              `json:"sftp_follow_cwd"`
	ShowHiddenFiles       bool              `json:"show_hidden_files"`
	BiometricUnlock       bool              `json:"biometric_unlock"`
	RequireBioOnStart     bool              `json:"require_bio_on_start"`
	IdleLockMinutes       int               `json:"idle_lock_minutes"`
	HapticsEnabled        bool              `json:"haptics_enabled"`
	AutoCheckUpdates      bool              `json:"auto_check_updates"`
}

// DefaultPrefs returns balanced defaults for Android phones.
func DefaultPrefs() MobilePrefs {
	return MobilePrefs{
		Language:              "zh",
		FollowSystemTheme:     true,
		Dark:                  true,
		ColorScheme:           theme.SchemeJade,
		CustomAccentHex:       "",
		UIFont:                theme.FontHarmony,
		TerminalFont:          "nerd",
		TerminalCustomFont:    "",
		TerminalFontSize:      13,
		TerminalLineHeight:    1.05,
		TerminalLetterSpacing: 0,
		TerminalPadding:       "standard",
		TerminalCursorStyle:   "bar",
		TerminalCursorBlink:   true,
		TerminalScrollback:    5000,
		TerminalTheme:         "follow",
		MultilinePasteConfirm: true,
		DefaultKeepAliveSec:   30,
		SFTPDefaultConflict:   "ask",
		AutoSyncEnabled:       false,
		AutoSyncIntervalSec:   60,
		AutoSnapshotOnSync:    false,
		PrivacyMask:           false,
		MonitorEnabled:        true,
		AutoReconnect:         true,
		SFTPFollowCWD:         true,
		ShowHiddenFiles:       false,
		BiometricUnlock:       false,
		RequireBioOnStart:     false,
		IdleLockMinutes:       15,
		HapticsEnabled:        true,
		AutoCheckUpdates:      true,
	}
}

// ResetTerminalPrefs restores only terminal display and typography preferences to clean defaults.
func (p *MobilePrefs) ResetTerminalPrefs() {
	def := DefaultPrefs()
	p.TerminalFont = def.TerminalFont
	p.TerminalCustomFont = def.TerminalCustomFont
	p.TerminalFontSize = def.TerminalFontSize
	p.TerminalLineHeight = def.TerminalLineHeight
	p.TerminalLetterSpacing = def.TerminalLetterSpacing
	p.TerminalPadding = def.TerminalPadding
	p.TerminalCursorStyle = def.TerminalCursorStyle
	p.TerminalCursorBlink = def.TerminalCursorBlink
	p.TerminalScrollback = def.TerminalScrollback
	p.TerminalTheme = def.TerminalTheme
}

func (p *MobilePrefs) normalize() {
	switch p.Language {
	case "zh", "en":
	default:
		p.Language = "zh"
	}
	switch p.ColorScheme {
	case theme.SchemeJade, theme.SchemeGlacier, theme.SchemeIris, theme.SchemeAmber:
	default:
		p.ColorScheme = theme.SchemeJade
	}
	p.CustomAccentHex = normalizeHexColor(p.CustomAccentHex)
	switch p.UIFont {
	case theme.FontHarmony, theme.FontSystem, theme.FontCode:
	default:
		p.UIFont = theme.FontHarmony
	}
	switch p.TerminalFont {
	case "nerd", "jetbrains", "system", "custom":
	default:
		p.TerminalFont = "nerd"
	}
	if len([]rune(p.TerminalCustomFont)) > 128 {
		p.TerminalCustomFont = string([]rune(p.TerminalCustomFont)[:128])
	}
	if p.TerminalFontSize < 10 || p.TerminalFontSize > 24 {
		p.TerminalFontSize = 13
	}
	if math.IsNaN(p.TerminalLineHeight) || math.IsInf(p.TerminalLineHeight, 0) || p.TerminalLineHeight <= 0 {
		p.TerminalLineHeight = 1.05
	} else {
		p.TerminalLineHeight = math.Round(max(1.00, min(1.60, p.TerminalLineHeight))*100) / 100
	}
	if math.IsNaN(p.TerminalLetterSpacing) || math.IsInf(p.TerminalLetterSpacing, 0) {
		p.TerminalLetterSpacing = 0
	} else {
		p.TerminalLetterSpacing = math.Round(max(-1.0, min(3.0, p.TerminalLetterSpacing)))
		if p.TerminalLetterSpacing == 0 {
			p.TerminalLetterSpacing = 0
		}
	}
	switch p.TerminalPadding {
	case "compact", "standard", "spacious":
	default:
		p.TerminalPadding = "standard"
	}
	switch p.TerminalCursorStyle {
	case "bar", "block", "underline":
	default:
		p.TerminalCursorStyle = "bar"
	}
	if p.TerminalScrollback <= 0 {
		p.TerminalScrollback = 5000
	} else if p.TerminalScrollback < 1000 {
		p.TerminalScrollback = 1000
	} else if p.TerminalScrollback > 20000 {
		p.TerminalScrollback = 20000
	}
	switch p.TerminalTheme {
	case "follow", "obsidian", "mocha", "tokyo", "paper":
	default:
		p.TerminalTheme = "follow"
	}
	switch p.DefaultKeepAliveSec {
	case 0, 30, 60:
	default:
		if p.DefaultKeepAliveSec < 0 {
			p.DefaultKeepAliveSec = 30
		} else if p.DefaultKeepAliveSec < 15 {
			p.DefaultKeepAliveSec = 0
		} else if p.DefaultKeepAliveSec < 45 {
			p.DefaultKeepAliveSec = 30
		} else {
			p.DefaultKeepAliveSec = 60
		}
	}
	switch p.SFTPDefaultConflict {
	case "ask", "overwrite", "skip":
	default:
		p.SFTPDefaultConflict = "ask"
	}
	if p.AutoSyncIntervalSec <= 0 {
		p.AutoSyncIntervalSec = 60
	} else if p.AutoSyncIntervalSec < 30 {
		p.AutoSyncIntervalSec = 30
	} else if p.AutoSyncIntervalSec > 3600 {
		p.AutoSyncIntervalSec = 3600
	}
	if p.IdleLockMinutes < 0 {
		p.IdleLockMinutes = 0
	}
	if p.IdleLockMinutes > 120 {
		p.IdleLockMinutes = 120
	}
}

func normalizeHexColor(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) != 7 || s[0] != '#' {
		return ""
	}
	var out [7]byte
	out[0] = '#'
	for i := 1; i < 7; i++ {
		c := s[i]
		switch {
		case c >= '0' && c <= '9':
			out[i] = c
		case c >= 'a' && c <= 'f':
			out[i] = c - 'a' + 'A'
		case c >= 'A' && c <= 'F':
			out[i] = c
		default:
			return ""
		}
	}
	return string(out[:])
}

func parseHexColor(raw string) (ui.Color, bool) {
	norm := normalizeHexColor(raw)
	if norm == "" {
		return ui.Color{}, false
	}
	hexNibble := func(b byte) uint8 {
		if b >= '0' && b <= '9' {
			return b - '0'
		}
		return b - 'A' + 10
	}
	r := hexNibble(norm[1])<<4 | hexNibble(norm[2])
	g := hexNibble(norm[3])<<4 | hexNibble(norm[4])
	b := hexNibble(norm[5])<<4 | hexNibble(norm[6])
	return ui.RGB(r, g, b), true
}

func loadMobilePrefs(ctx context.Context, st *storage.Store) MobilePrefs {
	p := DefaultPrefs()
	if st == nil {
		return p
	}
	if found, err := st.GetPreference(ctx, mobilePrefsKey, &p); err == nil && found {
		p.normalize()
	}
	return p
}

func saveMobilePrefs(ctx context.Context, st *storage.Store, p MobilePrefs) error {
	if st == nil {
		return nil
	}
	p.normalize()
	return st.SetPreference(ctx, mobilePrefsKey, p)
}

func sanitizeCustomFontName(raw string) string {
	var b strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(raw) {
		switch r {
		case ';', '{', '}', '\r', '\n', '"', '\'', '\\':
			continue
		}
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
		count++
		if count >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

func sanitizeCustomFontList(raw string) []string {
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if clean := sanitizeCustomFontName(part); clean != "" {
			out = append(out, clean)
		}
		if len(out) >= 6 {
			break
		}
	}
	return out
}

func resolveTerminalFontFamily(prefs MobilePrefs) string {
	switch prefs.TerminalFont {
	case "jetbrains":
		return `"JetBrains Mono", "HarmonyOS Sans", monospace`
	case "system":
		return `ui-monospace, "Roboto Mono", "Droid Sans Mono", "HarmonyOS Sans", monospace`
	case "custom":
		if names := sanitizeCustomFontList(prefs.TerminalCustomFont); len(names) > 0 {
			quoted := make([]string, 0, len(names)+2)
			for _, n := range names {
				quoted = append(quoted, `"`+n+`"`)
			}
			quoted = append(quoted, `"HarmonyOS Sans"`, "monospace")
			return strings.Join(quoted, ", ")
		}
		return `"` + assets.TerminalFontName + `", "HarmonyOS Sans", monospace`
	default:
		return `"` + assets.TerminalFontName + `", "HarmonyOS Sans", monospace`
	}
}

func resolveTerminalPreviewFont(prefs MobilePrefs) string {
	switch prefs.TerminalFont {
	case "jetbrains":
		return "JetBrains Mono, " + theme.MonoFont
	case "system":
		return "monospace, " + theme.MonoFont
	case "custom":
		if names := sanitizeCustomFontList(prefs.TerminalCustomFont); len(names) > 0 {
			return strings.Join(names, ", ") + ", " + theme.MonoFont
		}
		return assets.TerminalFontName + ", " + theme.MonoFont
	default:
		return assets.TerminalFontName + ", " + theme.MonoFont
	}
}

func terminalPaddingPx(mode string) (padY, padX int) {
	switch mode {
	case "compact":
		return 6, 8
	case "spacious":
		return 18, 18
	default:
		return 12, 14
	}
}

// TerminalViewportColor returns the native viewport background color matching the active terminal theme.
func TerminalViewportColor(p theme.Palette, prefs MobilePrefs) ui.Color {
	prefs.normalize()
	switch prefs.TerminalTheme {
	case "obsidian":
		return ui.Hex("#18181B")
	case "mocha":
		return ui.Hex("#1E1E2E")
	case "tokyo":
		return ui.Hex("#1A1B26")
	case "paper":
		return ui.Hex("#FAF9F5")
	default:
		return p.Island
	}
}

func terminalThemeForPrefs(p theme.Palette, prefs MobilePrefs) termweb.TermTheme {
	prefs.normalize()
	switch prefs.TerminalTheme {
	case "obsidian":
		return termweb.TermTheme{
			Background:          "#18181B",
			Foreground:          "#F4F4F5",
			Cursor:              "#2DD4BF",
			CursorAccent:        "#18181B",
			SelectionBackground: "rgba(45,212,191,0.28)",
			Black:               "#27272A",
			Red:                 "#F87171",
			Green:               "#34D399",
			Yellow:              "#FBBF24",
			Blue:                "#60A5FA",
			Magenta:             "#C084FC",
			Cyan:                "#2DD4BF",
			White:               "#E4E4E7",
			BrightBlack:         "#71717A",
			BrightRed:           "#FCA5A5",
			BrightGreen:         "#6EE7B7",
			BrightYellow:        "#FDE68A",
			BrightBlue:          "#93C5FD",
			BrightMagenta:       "#D8B4FE",
			BrightCyan:          "#5EEAD4",
			BrightWhite:         "#FAFAFA",
		}
	case "mocha":
		return termweb.TermTheme{
			Background:          "#1E1E2E",
			Foreground:          "#CDD6F4",
			Cursor:              "#F5E0DC",
			CursorAccent:        "#1E1E2E",
			SelectionBackground: "rgba(137,180,250,0.26)",
			Black:               "#45475A",
			Red:                 "#F38BA8",
			Green:               "#A6E3A1",
			Yellow:              "#F9E2AF",
			Blue:                "#89B4FA",
			Magenta:             "#F5C2E7",
			Cyan:                "#94E2D5",
			White:               "#BAC2DE",
			BrightBlack:         "#585B70",
			BrightRed:           "#F38BA8",
			BrightGreen:         "#A6E3A1",
			BrightYellow:        "#F9E2AF",
			BrightBlue:          "#89B4FA",
			BrightMagenta:       "#F5C2E7",
			BrightCyan:          "#94E2D5",
			BrightWhite:         "#A6ADC8",
		}
	case "tokyo":
		return termweb.TermTheme{
			Background:          "#1A1B26",
			Foreground:          "#C0CAF5",
			Cursor:              "#7AA2F7",
			CursorAccent:        "#1A1B26",
			SelectionBackground: "rgba(122,162,247,0.28)",
			Black:               "#15161E",
			Red:                 "#F7768E",
			Green:               "#9ECE6A",
			Yellow:              "#E0AF68",
			Blue:                "#7AA2F7",
			Magenta:             "#BB9AF7",
			Cyan:                "#7DCFFF",
			White:               "#A9B1D6",
			BrightBlack:         "#414868",
			BrightRed:           "#F7768E",
			BrightGreen:         "#9ECE6A",
			BrightYellow:        "#E0AF68",
			BrightBlue:          "#7AA2F7",
			BrightMagenta:       "#BB9AF7",
			BrightCyan:          "#7DCFFF",
			BrightWhite:         "#C0CAF5",
		}
	case "paper":
		return termweb.TermTheme{
			Background:          "#FAF9F5",
			Foreground:          "#18181B",
			Cursor:              "#0D655D",
			CursorAccent:        "#FAF9F5",
			SelectionBackground: "rgba(13,101,93,0.22)",
			Black:               "#27272A",
			Red:                 "#DC2626",
			Green:               "#059669",
			Yellow:              "#D97706",
			Blue:                "#2563EB",
			Magenta:             "#9333EA",
			Cyan:                "#0D9488",
			White:               "#D4D4D8",
			BrightBlack:         "#71717A",
			BrightRed:           "#EF4444",
			BrightGreen:         "#10B981",
			BrightYellow:        "#F59E0B",
			BrightBlue:          "#3B82F6",
			BrightMagenta:       "#A855F7",
			BrightCyan:          "#14B8A6",
			BrightWhite:         "#F4F4F5",
		}
	default:
		if p.Dark {
			return termweb.TermTheme{
				Background:          hexColor(p.Island),
				Foreground:          hexColor(p.TextPrimary),
				Cursor:              hexColor(p.Accent),
				CursorAccent:        hexColor(p.Island),
				SelectionBackground: rgbaColor(p.Accent, 0.28),
				Black:               "#27272A",
				Red:                 "#F87171",
				Green:               "#34D399",
				Yellow:              "#FBBF24",
				Blue:                "#60A5FA",
				Magenta:             "#C084FC",
				Cyan:                "#2DD4BF",
				White:               "#E4E4E7",
				BrightBlack:         "#71717A",
				BrightRed:           "#FCA5A5",
				BrightGreen:         "#6EE7B7",
				BrightYellow:        "#FDE68A",
				BrightBlue:          "#93C5FD",
				BrightMagenta:       "#D8B4FE",
				BrightCyan:          "#5EEAD4",
				BrightWhite:         "#FAFAFA",
			}
		}
		return termweb.TermTheme{
			Background:          hexColor(p.Island),
			Foreground:          hexColor(p.TextPrimary),
			Cursor:              hexColor(p.Accent),
			CursorAccent:        hexColor(p.Island),
			SelectionBackground: rgbaColor(p.Accent, 0.22),
			Black:               "#27272A",
			Red:                 "#DC2626",
			Green:               "#059669",
			Yellow:              "#D97706",
			Blue:                "#2563EB",
			Magenta:             "#9333EA",
			Cyan:                "#0D9488",
			White:               "#D4D4D8",
			BrightBlack:         "#71717A",
			BrightRed:           "#EF4444",
			BrightGreen:         "#10B981",
			BrightYellow:        "#F59E0B",
			BrightBlue:          "#3B82F6",
			BrightMagenta:       "#A855F7",
			BrightCyan:          "#14B8A6",
			BrightWhite:         "#F4F4F5",
		}
	}
}

// TerminalConfigForPrefs converts the active visual palette and mobile terminal preferences
// into a complete xterm.js configuration payload.
func TerminalConfigForPrefs(p theme.Palette, prefs MobilePrefs) termweb.TermConfigEvent {
	prefs.normalize()
	padY, padX := terminalPaddingPx(prefs.TerminalPadding)
	ls := prefs.TerminalLetterSpacing
	blink := prefs.TerminalCursorBlink
	return termweb.TermConfigEvent{
		FontFamily:    resolveTerminalFontFamily(prefs),
		FontSize:      prefs.TerminalFontSize,
		LineHeight:    prefs.TerminalLineHeight,
		LetterSpacing: &ls,
		PaddingX:      &padX,
		PaddingY:      &padY,
		CursorStyle:   prefs.TerminalCursorStyle,
		CursorBlink:   &blink,
		Scrollback:    prefs.TerminalScrollback,
		Theme:         terminalThemeForPrefs(p, prefs),
	}
}

// TerminalConfigForPalette converts the active visual palette & font size into
// an xterm.js configuration payload with default terminal typography settings.
func TerminalConfigForPalette(p theme.Palette, fontSize int) termweb.TermConfigEvent {
	prefs := DefaultPrefs()
	prefs.TerminalFontSize = fontSize
	return TerminalConfigForPrefs(p, prefs)
}

func hexColor(c ui.Color) string {
	const digits = "0123456789ABCDEF"
	var out [7]byte
	out[0] = '#'
	out[1] = digits[(c.R>>4)&0xF]
	out[2] = digits[c.R&0xF]
	out[3] = digits[(c.G>>4)&0xF]
	out[4] = digits[c.G&0xF]
	out[5] = digits[(c.B>>4)&0xF]
	out[6] = digits[c.B&0xF]
	return string(out[:])
}

func rgbaColor(c ui.Color, alpha float32) string {
	var sb strings.Builder
	sb.WriteString("rgba(")
	sb.WriteString(itoa(int(c.R)))
	sb.WriteByte(',')
	sb.WriteString(itoa(int(c.G)))
	sb.WriteByte(',')
	sb.WriteString(itoa(int(c.B)))
	sb.WriteByte(',')
	if alpha <= 0 {
		sb.WriteString("0")
	} else if alpha >= 1 {
		sb.WriteString("1")
	} else {
		hundredths := int(alpha*100 + 0.5)
		sb.WriteString("0.")
		if hundredths < 10 {
			sb.WriteByte('0')
		}
		sb.WriteString(itoa(hundredths))
	}
	sb.WriteByte(')')
	return sb.String()
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		buf[i] = '-'
	}
	return string(buf[i:])
}
