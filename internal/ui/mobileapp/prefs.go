package mobileapp

import (
	"context"
	"strings"

	"mewossh/internal/storage"
	"mewossh/internal/ui/mobileapp/termweb"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
)

const mobilePrefsKey = "mewossh.mobile.prefs"

// MobilePrefs holds persistent mobile-specific preferences stored in SQLite.
type MobilePrefs struct {
	FollowSystemTheme bool              `json:"follow_system_theme"`
	Dark              bool              `json:"dark"`
	ColorScheme       theme.ColorScheme `json:"color_scheme"`
	TerminalFontSize  int               `json:"terminal_font_size"`
	PrivacyMask       bool              `json:"privacy_mask"`
	MonitorEnabled    bool              `json:"monitor_enabled"`
	AutoReconnect     bool              `json:"auto_reconnect"`
	SFTPFollowCWD     bool              `json:"sftp_follow_cwd"`
	ShowHiddenFiles   bool              `json:"show_hidden_files"`
	BiometricUnlock   bool              `json:"biometric_unlock"`
	RequireBioOnStart bool              `json:"require_bio_on_start"`
	IdleLockMinutes   int               `json:"idle_lock_minutes"`
	HapticsEnabled    bool              `json:"haptics_enabled"`
}

// DefaultPrefs returns balanced defaults for Android phones.
func DefaultPrefs() MobilePrefs {
	return MobilePrefs{
		FollowSystemTheme: true,
		Dark:              true,
		ColorScheme:       theme.SchemeJade,
		TerminalFontSize:  13,
		PrivacyMask:       false,
		MonitorEnabled:    true,
		AutoReconnect:     true,
		SFTPFollowCWD:     true,
		ShowHiddenFiles:   false,
		BiometricUnlock:   false,
		RequireBioOnStart: false,
		IdleLockMinutes:   15,
		HapticsEnabled:    true,
	}
}

func (p *MobilePrefs) normalize() {
	switch p.ColorScheme {
	case theme.SchemeJade, theme.SchemeGlacier, theme.SchemeIris, theme.SchemeAmber:
	default:
		p.ColorScheme = theme.SchemeJade
	}
	if p.TerminalFontSize < 10 || p.TerminalFontSize > 24 {
		p.TerminalFontSize = 13
	}
	if p.IdleLockMinutes < 0 {
		p.IdleLockMinutes = 0
	}
	if p.IdleLockMinutes > 120 {
		p.IdleLockMinutes = 120
	}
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

// TerminalConfigForPalette converts the active visual palette & font size into
// an xterm.js configuration payload so native chrome and terminal blend seamlessly.
func TerminalConfigForPalette(p theme.Palette, fontSize int) termweb.TermConfigEvent {
	if fontSize < 10 || fontSize > 24 {
		fontSize = 13
	}
	if p.Dark {
		return termweb.TermConfigEvent{
			FontSize: fontSize,
			Theme: termweb.TermTheme{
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
			},
		}
	}
	return termweb.TermConfigEvent{
		FontSize: fontSize,
		Theme: termweb.TermTheme{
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
		},
	}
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
