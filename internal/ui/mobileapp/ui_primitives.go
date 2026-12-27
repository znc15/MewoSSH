package mobileapp

import (
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
)

const (
	fontTitle   float32 = 16
	fontBody    float32 = 14
	fontCaption float32 = 12

	radiusCard  float32 = 12
	radiusInner float32 = 8
	hairline    float32 = 0.5
)

func mSectionTitle(u *ui.Context, p theme.Palette, title string) {
	ui.Text(u, title).FontSize(fontCaption).FontWeight(600).TextColor(p.TextMuted).Padding(4, 4, 2, 4)
}

func mCard(u *ui.Context, p theme.Palette, body func()) ui.Element {
	return ui.Column(u).FillWidth().Padding(12).Gap(8).Radius(radiusCard).
		Background(p.Island).Border(hairline, p.BorderIsland).Transition(theme.TransSurface()).Children(body)
}

func mIconBtn(u *ui.Context, p theme.Palette, key, label string, icon *ui.SVG, active bool) ui.Element {
	b := applyMobilePressMicro(u, ui.ButtonBase(u.Key(key)).Size(44, 44).Radius(radiusInner).Shrink(0).Label(label))
	fg := p.TextSecondary
	if active || b.Pressed() {
		b.Background(p.AccentSoft)
		fg = p.Accent
	} else if b.Hovered() {
		b.Background(p.Hover)
		fg = p.TextPrimary
	}
	b.Children(func() {
		ui.Icon(u, icon).FontSize(18).TextColor(fg)
	})
	return b
}

func mPrimaryBtn(u *ui.Context, p theme.Palette, key, label string, disabled bool) ui.Element {
	b := applyMobilePressMicro(u, ui.ButtonBase(u.Key(key)).MinHeight(44).Padding(10, 16).Radius(radiusCard).Label(label).Disabled(disabled))
	bg, fg := p.InvertBg, p.InvertFg
	if disabled {
		bg = p.Dock
		fg = p.TextMuted
	} else if b.Pressed() {
		bg = p.Accent
		fg = ui.RGB(17, 17, 19)
		if !p.Dark {
			fg = ui.RGB(255, 255, 255)
		}
	}
	b.Background(bg).Children(func() {
		ui.Text(u, label).FontSize(fontBody).FontWeight(600).TextColor(fg).SingleLine()
	})
	return b
}

func mSecondaryBtn(u *ui.Context, p theme.Palette, key, label string, disabled bool) ui.Element {
	b := applyMobilePressMicro(u, ui.ButtonBase(u.Key(key)).MinHeight(44).Padding(10, 14).Radius(radiusCard).Label(label).Disabled(disabled).
		Border(hairline, p.BorderStrong))
	bg, fg := p.SubSheet, p.TextPrimary
	if disabled {
		fg = p.TextMuted
	} else if b.Pressed() {
		bg = p.AccentSoft
		fg = p.Accent
	}
	b.Background(bg).Children(func() {
		ui.Text(u, label).FontSize(fontBody).FontWeight(500).TextColor(fg).SingleLine()
	})
	return b
}

func mDangerBtn(u *ui.Context, p theme.Palette, key, label string, disabled bool) ui.Element {
	b := applyMobilePressMicro(u, ui.ButtonBase(u.Key(key)).MinHeight(44).Padding(10, 14).Radius(radiusCard).Label(label).Disabled(disabled).
		Border(hairline, p.Vermilion))
	bg, fg := p.VermilionSoft, p.Vermilion
	if disabled {
		fg = p.TextMuted
	}
	b.Background(bg).Children(func() {
		ui.Text(u, label).FontSize(fontBody).FontWeight(600).TextColor(fg).SingleLine()
	})
	return b
}

func mChip(u *ui.Context, p theme.Palette, key, label string, selected bool) ui.Element {
	b := applyMobilePressMicro(u, ui.ButtonBase(u.Key(key)).MinHeight(34).Padding(6, 12).Radius(radiusInner).Shrink(0).Label(label).AccessSelected(selected))
	if selected {
		b.Background(p.AccentSoft).Border(hairline, p.Accent)
	} else {
		b.Background(p.SubSheet).Border(hairline, p.BorderSubtle)
	}
	fg := p.TextSecondary
	if selected {
		fg = p.Accent
	}
	b.Children(func() {
		ui.Text(u, label).FontSize(fontCaption).FontWeight(600).TextColor(fg).SingleLine()
	})
	return b
}

func mBadge(u *ui.Context, p theme.Palette, text string, accent, danger bool) {
	bg, fg := p.SubSheet, p.TextSecondary
	if danger {
		bg, fg = p.VermilionSoft, p.Vermilion
	} else if accent {
		bg, fg = p.AccentSoft, p.Accent
	}
	ui.Row(u).Padding(2, 8).Radius(6).Background(bg).Shrink(0).AlignItems(ui.Center).Children(func() {
		ui.Text(u, text).FontSize(fontCaption).FontWeight(500).TextColor(fg).SingleLine()
	})
}

func mField(u *ui.Context, p theme.Palette, key, label string, value *string, placeholder string, secret bool) ui.Element {
	var in ui.Element
	ui.Column(u.Key(key+"-wrap")).FillWidth().Gap(4).Children(func() {
		ui.Text(u, label).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		in = ui.TextInput(u.Key(key), value).FillWidth().MinHeight(44).Placeholder(placeholder).Label(label).
			Radius(radiusInner).Border(hairline, p.BorderStrong).Background(p.SubSheet).FontSize(fontBody)
		if secret {
			in.Password()
		}
	})
	return in
}

func mSwitchRow(u *ui.Context, p theme.Palette, key, title, sub string, val *bool) bool {
	prev := *val
	ui.Row(u.Key(key)).FillWidth().MinHeight(48).Padding(6, 2).Gap(12).AlignItems(ui.Center).Children(func() {
		ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
			ui.Text(u, title).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
			if sub != "" {
				ui.Text(u, sub).FontSize(fontCaption).TextColor(p.TextMuted)
			}
		})
		mobile.Switch(u.Key(key+"-sw"), val)
	})
	return *val != prev
}

func mSegmented(u *ui.Context, p theme.Palette, key string, labels []string, selected *int) bool {
	changed := false
	ui.Row(u.Key(key)).FillWidth().Padding(3).Gap(3).Radius(radiusInner).
		Background(p.SubSheet).Border(hairline, p.BorderSubtle).Transition(theme.TransSurface()).Children(func() {
		for i, lbl := range labels {
			on := i == *selected
			b := applyMobilePressMicro(u, ui.ButtonBase(u.Key(key+"-"+itoa(i))).Grow(1).Basis(0).MinHeight(36).Radius(6).Label(lbl).AccessSelected(on))
			fg := p.TextSecondary
			if on {
				b.Background(p.Island).Border(hairline, p.BorderStrong)
				fg = p.TextPrimary
			}
			b.Children(func() {
				ui.Text(u, lbl).FontSize(fontCaption).FontWeight(600).TextColor(fg).SingleLine().Ellipsis("…")
			})
			if b.Clicked() && !on {
				*selected = i
				changed = true
			}
		}
	})
	return changed
}

func mEmptyState(u *ui.Context, p theme.Palette, icon *ui.SVG, title string, actionLabel string, onAction func()) {
	ui.Column(u).FillWidth().Grow(1).Padding(24).Gap(12).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
		ui.Box(u).Size(52, 52).Radius(radiusCard).Background(p.SubSheet).Border(hairline, p.BorderSubtle).Center().Children(func() {
			ui.Icon(u, icon).FontSize(22).TextColor(p.TextMuted)
		})
		ui.Text(u, title).FontSize(fontBody).FontWeight(500).TextColor(p.TextSecondary)
		if actionLabel != "" && onAction != nil {
			if mPrimaryBtn(u, p, "empty-cta-"+title, actionLabel, false).Clicked() {
				onAction()
			}
		}
	})
}

func (c *Controller) mSheet(u *ui.Context, p theme.Palette, open *bool, title string, detents []float32, body func()) {
	bg := p.Island
	_, _, bottom, _ := u.SafeArea()
	bottomPad := max(float32(20), 28-bottom)
	mobile.Sheet(u, open, mobile.SheetOptions{
		Detents:    detents,
		Background: &bg,
		Label:      title,
	}, func() {
		ui.Column(u).Fill().Children(func() {
			ui.Row(u).FillWidth().MinHeight(48).Padding(4, 12, 8, 16).Gap(8).AlignItems(ui.Center).
				BorderWidth(0, 0, hairline, 0).BorderColor(p.BorderSubtle).Children(func() {
				ui.Text(u, title).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				if mIconBtn(u, p, "sheet-close-"+title, c.tr("关闭"), theme.IconClose, false).Clicked() {
					*open = false
				}
			})
			ui.Scroll(u.Key("sheet-scroll-" + title)).FillWidth().Grow(1).Basis(0).Children(func() {
				ui.Column(u).FillWidth().Padding(12, 16, bottomPad, 16).Gap(12).Children(body)
			})
		})
	})
}
