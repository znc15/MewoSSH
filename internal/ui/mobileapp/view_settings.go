package mobileapp

import (
	"fmt"
	"math"
	"strings"
	"time"

	"mewossh/assets"
	mewosftp "mewossh/internal/sftp"
	mewosync "mewossh/internal/sync"
	"mewossh/internal/ui/theme"
	"mewossh/internal/vault"

	"github.com/egoist/mygo/ui"
)

var mobileCustomAccentPresets = []string{
	"#2DD4BF",
	"#3B82F6",
	"#8B5CF6",
	"#EC4899",
	"#F59E0B",
	"#10B981",
	"#EF4444",
	"#06B6D4",
}

func matchesSettingsSection(query string, keywords ...string) bool {
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return true
	}
	for _, kw := range keywords {
		if strings.Contains(strings.ToLower(kw), q) {
			return true
		}
	}
	return false
}

func (c *Controller) renderSettingsTab(u *ui.Context, p theme.Palette) {
	ui.Row(u.Key("settings-topbar")).FillWidth().MinHeight(54).Padding(6, 16).AlignItems(ui.Center).
		Background(p.Chassis).Children(func() {
		ui.Text(u, c.tr("设置与同步")).Grow(1).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary)
		if c.SyncState.Busy {
			ui.Spinner(u).Size(16, 16)
		}
	})

	// Settings search bar
	ui.Row(u.Key("settings-search-row")).FillWidth().Padding(0, 12, 8, 12).Gap(6).AlignItems(ui.Center).Children(func() {
		ui.TextInput(u.Key("settings-search"), &c.SettingsSearch).Grow(1).MinWidth(0).MinHeight(40).
			Placeholder(c.tr("搜索设置项…")).Label(c.tr("搜索设置项…")).
			Keyboard(ui.KeyboardSearch).Radius(radiusInner).Border(hairline, p.BorderStrong).
			Background(p.Island).FontSize(fontBody)
		if strings.TrimSpace(c.SettingsSearch) != "" {
			if mSecondaryBtn(u, p, "settings-search-clear", c.tr("清空"), false).MinHeight(40).Padding(6, 12).Clicked() {
				c.SettingsSearch = ""
			}
		}
	})

	showAppearance := matchesSettingsSection(c.SettingsSearch,
		"外观与界面", "跟随系统深浅外观", "深色主题", "强调色", "自定义强调色", "翡翠", "冰川", "鸢尾", "琥珀", "界面语言", "简体中文", "English", "界面字体", "鸿蒙字体", "系统默认", "等宽", "隐私脱敏模式", "触控振动反馈",
		"appearance", "interface", "theme", "dark", "light", "accent", "color", "hex", "language", "english", "chinese", "font", "privacy", "haptics",
	)
	showTerminal := matchesSettingsSection(c.SettingsSearch,
		"终端与排版", "终端配色", "终端字体", "字号", "行高", "字间距", "画面边距", "光标样式", "光标闪烁", "回滚行数", "恢复默认排版", "断线自动重连", "远端资源监控采集", "多行粘贴确认", "默认保活间隔", "SFTP 默认冲突策略", "每次询问", "覆盖", "跳过",
		"terminal", "typography", "font", "size", "line", "cursor", "scrollback", "reconnect", "monitor", "multiline", "paste", "keepalive", "sftp", "conflict", "overwrite", "skip",
	)
	showSync := matchesSettingsSection(c.SettingsSearch,
		"云端端到端同步", "同步", "MewoCloud", "S3", "WebDAV", "自动同步", "同步间隔", "自动创建快照", "立即同步", "快照", "冲突", "保留两份", "已授权设备", "网页控制台", "解除同步关联",
		"cloud", "sync", "auto", "interval", "snapshot", "conflict", "devices", "console", "detach",
	)
	showVault := matchesSettingsSection(c.SettingsSearch,
		"安全保险箱与生物识别", "安全", "保险箱", "当前模式", "主密码", "设备密钥", "生物识别", "指纹", "人脸", "立即锁定", "空闲自动锁定",
		"security", "vault", "biometric", "master", "password", "lock", "idle", "timeout", "device",
	)
	showNetwork := matchesSettingsSection(c.SettingsSearch,
		"网络、信任与备份", "代理配置", "已知指纹", "导出加密备份", "导入加密备份", "SOCKS5", "HTTP", "mwb",
		"network", "proxy", "known", "hosts", "fingerprint", "backup", "export", "import",
	)
	showUpdate := matchesSettingsSection(c.SettingsSearch,
		"软件更新", "当前版本", "检查更新", "启动时自动检查更新", "更新日志",
		"software", "update", "version", "release", "notes", "changelog",
	)
	showAbout := matchesSettingsSection(c.SettingsSearch,
		"关于", "MewoSSH", "官网与文档", "GitHub", "开源许可", "终端引擎", "运行框架", "本地加密",
		"about", "website", "docs", "license", "open source",
	)

	anyMatched := showAppearance || showTerminal || showSync || showVault || showNetwork || showUpdate || showAbout

	if !anyMatched {
		mEmptyState(u, p, theme.IconSearch, c.tr("未找到匹配的设置项"), c.tr("清空搜索"), func() {
			c.SettingsSearch = ""
		})
	} else {
		renderSection := func(id, title string, body func()) {
			sec := ui.Column(u.Key("set-sec-" + id)).FillWidth().Gap(8)
			if !u.Preferences().ReduceMotion {
				sec.Transition(theme.TransCollapseVertical())
			}
			sec.Children(func() {
				mSectionTitle(u, p, c.tr(title))
				body()
			})
		}

		ui.Scroll(u.Key("settings-scroll")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(4, 12, 24, 12).Gap(12).Children(func() {
				if showAppearance {
					renderSection("appearance", "外观与界面", func() {
						c.renderAppearanceSettingsCard(u, p)
					})
				}

				if showTerminal {
					renderSection("terminal", "终端与排版", func() {
						c.renderTerminalSettingsCard(u, p)
					})
				}

				if showSync {
					renderSection("sync", "云端端到端同步", func() {
						c.renderSyncSettingsCard(u, p)
					})
				}

				if showVault {
					renderSection("vault", "安全保险箱与生物识别", func() {
						c.renderVaultSettingsCard(u, p)
					})
				}

				if showNetwork {
					renderSection("network", "网络、信任与备份", func() {
						mCard(u.Key("set-network-card"), p, func() {
							ui.Row(u).FillWidth().Gap(8).Children(func() {
								if mSecondaryBtn(u, p, "set-proxies", c.trf("代理配置 (%d)", len(c.Proxies)), false).Grow(1).Clicked() {
									c.ProxySheetOpen = true
								}
								if mSecondaryBtn(u, p, "set-knownhosts", c.trf("已知指纹 (%d)", len(c.KnownHosts)), false).Grow(1).Clicked() {
									c.KnownHostsOpen = true
								}
							})
							ui.Row(u).FillWidth().Gap(8).Children(func() {
								if mSecondaryBtn(u, p, "set-backup-exp", c.tr("导出加密备份"), false).Grow(1).Clicked() {
									c.VaultState.BackupMode = 0
									c.VaultState.BackupError = ""
									c.VaultState.BackupSheetOpen = true
								}
								if mSecondaryBtn(u, p, "set-backup-imp", c.tr("导入加密备份"), false).Grow(1).Clicked() {
									c.VaultState.BackupMode = 1
									c.VaultState.BackupError = ""
									c.VaultState.BackupSheetOpen = true
								}
							})
						})
					})
				}

				if showUpdate {
					renderSection("update", "软件更新", func() {
						c.renderUpdateSettingsCard(u, p)
					})
				}

				if showAbout {
					renderSection("about", "关于", func() {
						c.renderAboutSettingsCard(u, p)
					})
				}
			})
		})
	}

	c.renderSyncModals(u, p)
	c.renderVaultModals(u, p)
	c.renderProxySheet(u, p)
	c.renderKnownHostsSheet(u, p)
	c.renderUpdateSheet(u, p)
	c.renderLicenseSheet(u, p)
}

func (c *Controller) renderAppearanceSettingsCard(u *ui.Context, p theme.Palette) {
	mCard(u.Key("set-appearance-card"), p, func() {
		// Interface language
		ui.Column(u.Key("set-lang-sec")).FillWidth().Gap(6).Children(func() {
			ui.Text(u, c.tr("界面语言")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			langIdx := 0
			if c.Prefs.Language == "en" {
				langIdx = 1
			}
			if mSegmented(u, p, "set-lang", []string{"简体中文", "English"}, &langIdx) {
				if langIdx == 1 {
					c.Prefs.Language = "en"
				} else {
					c.Prefs.Language = "zh"
				}
				c.SavePrefs()
			}
		})

		prevDarkFollow := c.EffectiveDark()
		prevPalFollow := c.ActivePalette()
		if mSwitchRow(u, p, "set-follow-sys", c.tr("跟随系统深浅外观"), "", &c.Prefs.FollowSystemTheme) {
			if c.EffectiveDark() != prevDarkFollow {
				c.ThemeWipe.Trigger(prevPalFollow, c.EffectiveDark(), false)
			}
			c.SavePrefs()
		}
		if !c.Prefs.FollowSystemTheme {
			prevDarkManual := c.EffectiveDark()
			prevPalManual := c.ActivePalette()
			if mSwitchRow(u, p, "set-dark", c.tr("深色主题"), "", &c.Prefs.Dark) {
				if c.EffectiveDark() != prevDarkManual {
					c.ThemeWipe.Trigger(prevPalManual, c.EffectiveDark(), false)
				}
				c.SavePrefs()
			}
		}

		// Built-in 4 color schemes
		ui.Column(u.Key("set-scheme-sec")).FillWidth().Gap(6).Children(func() {
			ui.Text(u, c.tr("强调色")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			schemeIdx := 0
			schemes := []theme.ColorScheme{theme.SchemeJade, theme.SchemeGlacier, theme.SchemeIris, theme.SchemeAmber}
			for i, sc := range schemes {
				if c.Prefs.ColorScheme == sc {
					schemeIdx = i
					break
				}
			}
			if mSegmented(u, p, "set-scheme", []string{c.tr("翡翠"), c.tr("冰川"), c.tr("鸢尾"), c.tr("琥珀")}, &schemeIdx) {
				c.Prefs.ColorScheme = schemes[schemeIdx]
				c.Prefs.CustomAccentHex = ""
				c.CustomAccentInput = ""
				c.SavePrefs()
			}
		})

		// Custom accent color: 8 presets + #RRGGBB Hex input + Reset default
		ui.Column(u.Key("set-custom-accent-sec")).FillWidth().Gap(8).Children(func() {
			ui.Text(u, c.tr("自定义强调色")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			ui.Row(u.Key("set-accent-swatches")).FillWidth().Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
				for _, hex := range mobileCustomAccentPresets {
					hex := hex
					active := strings.EqualFold(c.Prefs.CustomAccentHex, hex)
					sw := applyMobilePressMicro(u, ui.ButtonBase(u.Key("set-accent-sw-"+hex)).Size(32, 32).Radius(radiusInner).
						Background(ui.Hex(hex)).Label(hex).AccessSelected(active))
					if active {
						sw.Border(1.5, p.TextPrimary)
					} else {
						sw.Border(hairline, p.BorderStrong)
					}
					sw.Children(func() {
						if active {
							ui.Icon(u, theme.IconCheck).FontSize(14).TextColor(ui.RGB(255, 255, 255))
						}
					})
					if sw.Clicked() {
						c.Prefs.CustomAccentHex = hex
						c.CustomAccentInput = hex
						c.SavePrefs()
					}
				}
			})

			ui.Row(u.Key("set-accent-hex-row")).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				in := ui.TextInput(u.Key("set-accent-hex"), &c.CustomAccentInput).Grow(1).MinWidth(0).MinHeight(38).
					Placeholder("#2DD4BF").Label(c.tr("自定义强调色")).
					Font(theme.ContextMono(u)).FontSize(fontCaption).
					Autocorrect(false).Capitalize(ui.CapitalizeNone).
					Radius(radiusInner).Border(hairline, p.BorderStrong).Background(p.SubSheet)
				if in.Changed() || in.Submitted() {
					trimmed := strings.TrimSpace(c.CustomAccentInput)
					if trimmed == "" {
						if c.Prefs.CustomAccentHex != "" {
							c.Prefs.CustomAccentHex = ""
							c.SavePrefs()
						}
					} else if norm := normalizeHexColor(trimmed); norm != "" {
						c.Prefs.CustomAccentHex = norm
						c.SavePrefs()
					}
				}
				resetDisabled := c.Prefs.CustomAccentHex == "" && strings.TrimSpace(c.CustomAccentInput) == ""
				if mSecondaryBtn(u, p, "set-accent-reset", c.tr("恢复默认"), resetDisabled).MinHeight(38).Padding(6, 12).Clicked() {
					c.Prefs.CustomAccentHex = ""
					c.CustomAccentInput = ""
					c.SavePrefs()
				}
			})
			if raw := strings.TrimSpace(c.CustomAccentInput); raw != "" && normalizeHexColor(raw) == "" {
				ui.Text(u, c.tr("请输入有效的 #RRGGBB 色值")).FontSize(fontCaption).TextColor(p.Vermilion)
			}
		})

		ui.Column(u.Key("set-uifont-sec")).FillWidth().Gap(6).Children(func() {
			ui.Text(u, c.tr("界面字体")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			uiFonts := []theme.FontChoice{theme.FontHarmony, theme.FontSystem, theme.FontCode}
			uiFontIdx := 0
			for i, f := range uiFonts {
				if c.Prefs.UIFont == f {
					uiFontIdx = i
					break
				}
			}
			if mSegmented(u, p, "set-ui-font", []string{c.tr("鸿蒙字体"), c.tr("系统默认"), c.tr("等宽")}, &uiFontIdx) {
				c.Prefs.UIFont = uiFonts[uiFontIdx]
				c.SavePrefs()
			}
		})
		if mSwitchRow(u, p, "set-privacy", c.tr("隐私脱敏模式"), c.tr("隐藏主机地址与用户名"), &c.Prefs.PrivacyMask) {
			c.SavePrefs()
		}
		if mSwitchRow(u, p, "set-haptics", c.tr("触控振动反馈"), "", &c.Prefs.HapticsEnabled) {
			c.SavePrefs()
		}
	})
}

func (c *Controller) renderTerminalSettingsCard(u *ui.Context, p theme.Palette) {
	mCard(u.Key("set-terminal-card"), p, func() {
		c.renderTerminalPreview(u, p, "set-term-preview")
		c.renderTerminalTypographyControls(u, p, "set")
		ui.Divider(u)
		if mSwitchRow(u, p, "set-reconnect", c.tr("断线自动重连"), "", &c.Prefs.AutoReconnect) {
			c.SavePrefs()
		}
		if mSwitchRow(u, p, "set-monitor", c.tr("远端资源监控采集"), "", &c.Prefs.MonitorEnabled) {
			c.SavePrefs()
		}
		if mSwitchRow(u, p, "set-multiline-paste", c.tr("多行粘贴确认"), "", &c.Prefs.MultilinePasteConfirm) {
			c.SavePrefs()
		}

		// Default keep-alive interval (Off / 30s / 60s)
		ui.Column(u.Key("set-keepalive-sec")).FillWidth().Gap(6).Children(func() {
			ui.Text(u, c.tr("默认保活间隔")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			kaVals := []int{0, 30, 60}
			kaIdx := 1
			for i, v := range kaVals {
				if c.Prefs.DefaultKeepAliveSec == v {
					kaIdx = i
					break
				}
			}
			if mSegmented(u, p, "set-keepalive", []string{c.tr("关闭"), c.tr("30 秒"), c.tr("60 秒")}, &kaIdx) {
				c.Prefs.DefaultKeepAliveSec = kaVals[kaIdx]
				c.SavePrefs()
			}
		})

		// SFTP default conflict policy (Ask / Overwrite / Skip)
		ui.Column(u.Key("set-sftp-conflict-sec")).FillWidth().Gap(6).Children(func() {
			ui.Text(u, c.tr("SFTP 默认冲突策略")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			cfVals := []string{"ask", "overwrite", "skip"}
			cfIdx := 0
			for i, v := range cfVals {
				if c.Prefs.SFTPDefaultConflict == v {
					cfIdx = i
					break
				}
			}
			if mSegmented(u, p, "set-sftp-conflict", []string{c.tr("每次询问"), c.tr("覆盖"), c.tr("跳过")}, &cfIdx) {
				c.Prefs.SFTPDefaultConflict = cfVals[cfIdx]
				c.SavePrefs()
			}
		})
	})
}

func (c *Controller) renderTerminalPreview(u *ui.Context, p theme.Palette, key string) {
	cfg := TerminalConfigForPrefs(p, c.Prefs)
	bg := TerminalViewportColor(p, c.Prefs)
	padY, padX := terminalPaddingPx(c.Prefs.TerminalPadding)
	fontFam := resolveTerminalPreviewFont(c.Prefs)
	sz := float32(c.Prefs.TerminalFontSize)
	lh := float32(c.Prefs.TerminalLineHeight) * 1.32

	fg := ui.Hex(cfg.Theme.Foreground)
	green := ui.Hex(cfg.Theme.Green)
	blue := ui.Hex(cfg.Theme.Blue)
	cyan := ui.Hex(cfg.Theme.Cyan)
	muted := ui.Hex(cfg.Theme.BrightBlack)
	cursor := ui.Hex(cfg.Theme.Cursor)

	ui.Column(u.Key(key)).FillWidth().Padding(float32(padY), float32(padX)).Radius(radiusInner).
		Background(bg).Border(hairline, p.BorderStrong).Clip().Children(func() {
		ui.Row(u.Key(key + "-l1")).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(u, "ubuntu@mewo").FontSize(sz).LineHeight(lh).Font(fontFam).FontWeight(600).TextColor(green).SingleLine()
			ui.Text(u, ":").FontSize(sz).LineHeight(lh).Font(fontFam).TextColor(fg).SingleLine()
			ui.Text(u, "~").FontSize(sz).LineHeight(lh).Font(fontFam).FontWeight(600).TextColor(blue).SingleLine()
			ui.Text(u, "$ ls -la").FontSize(sz).LineHeight(lh).Font(fontFam).TextColor(fg).SingleLine()
			switch c.Prefs.TerminalCursorStyle {
			case "block":
				ui.Box(u.Key(key+"-cur")).Margin(0, 0, 0, 2).Size(max(float32(6), sz*0.55), sz*1.05).Background(cursor)
			case "underline":
				ui.Box(u.Key(key+"-cur")).Margin(sz*0.85, 0, 0, 2).Size(max(float32(6), sz*0.55), 2).Background(cursor)
			default:
				ui.Box(u.Key(key+"-cur")).Margin(0, 0, 0, 2).Size(2, sz*1.05).Background(cursor)
			}
		})
		ui.Row(u.Key(key + "-l2")).FillWidth().Children(func() {
			ui.Text(u, "drwxr-xr-x  4 ubuntu  4096 ").FontSize(sz).LineHeight(lh).Font(fontFam).TextColor(muted).SingleLine()
			ui.Text(u, "deploy/").FontSize(sz).LineHeight(lh).Font(fontFam).FontWeight(600).TextColor(cyan).SingleLine()
		})
		ui.Text(u.Key(key+"-l3"), "-rw-r--r--  1 ubuntu  1842 docker-compose.yml").
			FontSize(sz).LineHeight(lh).Font(fontFam).TextColor(fg).SingleLine().Ellipsis("…")
	})
}

func (c *Controller) renderTerminalTypographyControls(u *ui.Context, p theme.Palette, prefix string) {
	// Terminal theme
	ui.Column(u.Key(prefix + "-theme-sec")).FillWidth().Gap(6).Children(func() {
		ui.Text(u, c.tr("终端配色")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		themeOpts := []struct {
			id    string
			label string
		}{
			{"follow", "跟随外观"},
			{"obsidian", "曜石黑"},
			{"mocha", "Mocha"},
			{"tokyo", "Tokyo"},
			{"paper", "暖石浅"},
		}
		ui.ScrollHorizontal(u.Key(prefix + "-theme-scroll")).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			for _, opt := range themeOpts {
				opt := opt
				selected := c.Prefs.TerminalTheme == opt.id
				if mChip(u, p, prefix+"-theme-"+opt.id, c.tr(opt.label), selected).Clicked() && !selected {
					c.Prefs.TerminalTheme = opt.id
					c.SavePrefs()
				}
			}
		})
	})

	// Terminal font
	ui.Column(u.Key(prefix + "-font-sec")).FillWidth().Gap(6).Children(func() {
		ui.Text(u, c.tr("终端字体")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		fontIDs := []string{"nerd", "jetbrains", "system", "custom"}
		fontIdx := 0
		for i, id := range fontIDs {
			if c.Prefs.TerminalFont == id {
				fontIdx = i
				break
			}
		}
		if mSegmented(u, p, prefix+"-term-font", []string{"JB Nerd", "JB Mono", c.tr("系统等宽"), c.tr("自定义")}, &fontIdx) {
			c.Prefs.TerminalFont = fontIDs[fontIdx]
			c.SavePrefs()
		}
		if c.Prefs.TerminalFont == "custom" {
			in := mField(u, p, prefix+"-custom-font", c.tr("字体名称"), &c.Prefs.TerminalCustomFont, c.tr("例如 Fira Code, Roboto Mono"), false).
				Autocorrect(false).Capitalize(ui.CapitalizeNone)
			if in.Changed() || in.Submitted() {
				c.SavePrefs()
			}
		}
	})

	// Font size
	ui.Column(u.Key(prefix + "-size-sec")).FillWidth().Gap(6).Children(func() {
		ui.Row(u.Key(prefix+"-size-row")).FillWidth().Padding(2, 0).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(u, c.trf("字号 %d px", c.Prefs.TerminalFontSize)).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
			if mSecondaryBtn(u, p, prefix+"-font-dec", "A-", c.Prefs.TerminalFontSize <= 10).MinHeight(36).Clicked() {
				c.Prefs.TerminalFontSize--
				c.SavePrefs()
			}
			if mSecondaryBtn(u, p, prefix+"-font-inc", "A+", c.Prefs.TerminalFontSize >= 24).MinHeight(36).Clicked() {
				c.Prefs.TerminalFontSize++
				c.SavePrefs()
			}
		})
		ui.Row(u.Key(prefix + "-size-chips")).FillWidth().Gap(6).Children(func() {
			for _, sz := range []int{11, 13, 15, 17} {
				sz := sz
				selected := c.Prefs.TerminalFontSize == sz
				if mChip(u, p, prefix+"-fs-"+itoa(sz), itoa(sz)+" px", selected).Grow(1).Basis(0).Clicked() && !selected {
					c.Prefs.TerminalFontSize = sz
					c.SavePrefs()
				}
			}
		})
	})

	// Line height
	ui.Row(u.Key(prefix+"-lh-row")).FillWidth().Padding(2, 0).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(u, c.trf("行高 %.2f", c.Prefs.TerminalLineHeight)).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
		if mSecondaryBtn(u, p, prefix+"-lh-dec", "-", c.Prefs.TerminalLineHeight <= 1.001).MinHeight(36).Clicked() {
			c.Prefs.TerminalLineHeight = math.Round((c.Prefs.TerminalLineHeight-0.05)*100) / 100
			c.SavePrefs()
		}
		if mSecondaryBtn(u, p, prefix+"-lh-inc", "+", c.Prefs.TerminalLineHeight >= 1.599).MinHeight(36).Clicked() {
			c.Prefs.TerminalLineHeight = math.Round((c.Prefs.TerminalLineHeight+0.05)*100) / 100
			c.SavePrefs()
		}
	})

	// Letter spacing
	ui.Column(u.Key(prefix + "-ls-sec")).FillWidth().Gap(6).Children(func() {
		ui.Text(u, c.tr("字间距")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		lsVals := []float64{-1, 0, 1, 2}
		lsIdx := 1
		bestDiff := math.MaxFloat64
		for i, v := range lsVals {
			if d := math.Abs(c.Prefs.TerminalLetterSpacing - v); d < bestDiff {
				bestDiff = d
				lsIdx = i
			}
		}
		if mSegmented(u, p, prefix+"-ls", []string{"-1", "0", "+1", "+2"}, &lsIdx) {
			c.Prefs.TerminalLetterSpacing = lsVals[lsIdx]
			c.SavePrefs()
		}
	})

	// Viewport padding
	ui.Column(u.Key(prefix + "-pad-sec")).FillWidth().Gap(6).Children(func() {
		ui.Text(u, c.tr("画面边距")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		padVals := []string{"compact", "standard", "spacious"}
		padIdx := 1
		for i, v := range padVals {
			if c.Prefs.TerminalPadding == v {
				padIdx = i
				break
			}
		}
		if mSegmented(u, p, prefix+"-pad", []string{c.tr("紧凑"), c.tr("标准"), c.tr("宽松")}, &padIdx) {
			c.Prefs.TerminalPadding = padVals[padIdx]
			c.SavePrefs()
		}
	})

	// Cursor style & blink
	ui.Column(u.Key(prefix + "-cur-sec")).FillWidth().Gap(6).Children(func() {
		ui.Text(u, c.tr("光标样式")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		curVals := []string{"bar", "block", "underline"}
		curIdx := 0
		for i, v := range curVals {
			if c.Prefs.TerminalCursorStyle == v {
				curIdx = i
				break
			}
		}
		if mSegmented(u, p, prefix+"-cur-style", []string{c.tr("竖线"), c.tr("块状"), c.tr("下划线")}, &curIdx) {
			c.Prefs.TerminalCursorStyle = curVals[curIdx]
			c.SavePrefs()
		}
		if mSwitchRow(u, p, prefix+"-cur-blink", c.tr("光标闪烁"), "", &c.Prefs.TerminalCursorBlink) {
			c.SavePrefs()
		}
	})

	// Scrollback
	ui.Column(u.Key(prefix + "-sb-sec")).FillWidth().Gap(6).Children(func() {
		ui.Text(u, c.tr("回滚行数")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		sbVals := []int{2000, 5000, 10000}
		sbIdx := 1
		bestDiff := 1 << 30
		for i, v := range sbVals {
			d := c.Prefs.TerminalScrollback - v
			if d < 0 {
				d = -d
			}
			if d < bestDiff {
				bestDiff = d
				sbIdx = i
			}
		}
		if mSegmented(u, p, prefix+"-scrollback", []string{"2000", "5000", "10000"}, &sbIdx) {
			c.Prefs.TerminalScrollback = sbVals[sbIdx]
			c.SavePrefs()
		}
	})

	if mSecondaryBtn(u, p, prefix+"-term-reset", c.tr("恢复默认排版"), false).FillWidth().MinHeight(40).Clicked() {
		c.Prefs.ResetTerminalPrefs()
		c.SavePrefs()
		c.Notify(c.tr("已恢复默认终端排版"), false)
	}
}

func (c *Controller) renderSyncSettingsCard(u *ui.Context, p theme.Palette) {
	st := &c.SyncState
	modes := []mewosync.BackendMode{mewosync.BackendOff, mewosync.BackendMewoCloud, mewosync.BackendS3, mewosync.BackendWebDAV}
	modeIdx := 0
	for i, m := range modes {
		if st.Config.Backend == m {
			modeIdx = i
			break
		}
	}

	mCard(u.Key("set-sync-card"), p, func() {
		if mSegmented(u, p, "sync-backend", []string{c.tr("关闭"), "MewoCloud", "S3", "WebDAV"}, &modeIdx) {
			c.SwitchSyncBackendAsync(modes[modeIdx])
		}

		switch st.Config.Backend {
		case mewosync.BackendMewoCloud:
			if st.SignedIn {
				ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(u, c.MaskText(st.UserEmail)).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
						statusText := c.tr("云端同步已就绪")
						statusColor := p.TextMuted
						switch {
						case st.KeyInitialized && !st.KeyUnlocked && !st.Busy:
							statusText = c.tr("请退出并使用邮箱密码重新登录以同步")
							statusColor = p.Vermilion
						case st.RemoteRev > 0:
							statusText = c.trf("已同步 版本 #%d", st.RemoteRev)
						}
						ui.Text(u, statusText).FontSize(fontCaption).TextColor(statusColor)
					})
					if mDangerBtn(u, p, "sync-logout", c.tr("退出"), st.Busy).MinHeight(36).Clicked() {
						c.LogoutMewoCloudAsync()
					}
				})
				ui.Row(u.Key("sync-cloud-extra")).FillWidth().Gap(8).Children(func() {
					if mSecondaryBtn(u, p, "sync-devices-btn", c.tr("已授权设备"), st.Busy).Grow(1).MinHeight(38).Clicked() {
						c.OpenSyncDevicesSheet()
					}
					if mSecondaryBtn(u, p, "sync-console-btn", c.tr("网页控制台"), false).Grow(1).MinHeight(38).Clicked() {
						c.OpenMewoCloudWebConsole()
					}
				})
			} else {
				if mPrimaryBtn(u, p, "sync-open-auth", c.tr("登录或注册 MewoCloud"), st.Busy).FillWidth().Clicked() {
					c.OpenMewoCloudAuthSheet(false)
				}
			}

		case mewosync.BackendS3:
			mField(u, p, "sync-s3-ep", "Endpoint", &st.S3Endpoint, c.tr("可选，如 R2 / MinIO 地址"), false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			ui.Row(u).FillWidth().Gap(8).Children(func() {
				ui.Column(u).Grow(1).MinWidth(0).Children(func() {
					mField(u, p, "sync-s3-reg", "Region", &st.S3Region, "auto", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
				})
				ui.Column(u).Grow(1).MinWidth(0).Children(func() {
					mField(u, p, "sync-s3-bkt", "Bucket", &st.S3Bucket, "mewossh-sync", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
				})
			})
			mField(u, p, "sync-s3-ak", "Access Key ID", &st.S3AccessKey, "AKIA...", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			mField(u, p, "sync-s3-sk", "Secret Access Key", &st.S3SecretKey, c.tr("留空保持已存密钥"), true)
			mSwitchRow(u, p, "sync-s3-ps", c.tr("Path-Style 地址模式"), "", &st.S3PathStyle)
			if mSecondaryBtn(u, p, "sync-s3-save", c.tr("保存 S3 配置"), st.Busy).FillWidth().Clicked() {
				c.SaveS3SyncConfigAsync()
			}

		case mewosync.BackendWebDAV:
			mField(u, p, "sync-dav-url", c.tr("WebDAV 地址"), &st.WebDAVURL, "https://dav.example.com/mewossh", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			mField(u, p, "sync-dav-user", c.tr("用户名"), &st.WebDAVUser, "username", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			mField(u, p, "sync-dav-pass", c.tr("密码"), &st.WebDAVPass, c.tr("留空保持已存密码"), true)
			if mSecondaryBtn(u, p, "sync-dav-save", c.tr("保存 WebDAV 配置"), st.Busy).FillWidth().Clicked() {
				c.SaveWebDAVSyncConfigAsync()
			}
		}

		if st.Config.Backend != mewosync.BackendOff && c.syncRemote != nil {
			ui.Divider(u)
			if mSwitchRow(u, p, "sync-auto-sw", c.tr("自动同步"), "", &c.Prefs.AutoSyncEnabled) {
				c.SaveAutoSyncPrefs()
			}
			ui.Column(u.Key("sync-interval-sec")).FillWidth().Gap(6).Children(func() {
				ui.Text(u, c.tr("同步间隔")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
				ivVals := []int{30, 60, 300}
				ivIdx := 1
				bestDiff := 1 << 30
				for i, v := range ivVals {
					d := c.Prefs.AutoSyncIntervalSec - v
					if d < 0 {
						d = -d
					}
					if d < bestDiff {
						bestDiff = d
						ivIdx = i
					}
				}
				if mSegmented(u, p, "sync-interval", []string{c.tr("30 秒"), c.tr("60 秒"), c.tr("300 秒")}, &ivIdx) {
					c.Prefs.AutoSyncIntervalSec = ivVals[ivIdx]
					c.SaveAutoSyncPrefs()
				}
			})
			if mSwitchRow(u, p, "sync-auto-snap-sw", c.tr("自动创建快照"), "", &c.Prefs.AutoSnapshotOnSync) {
				c.SaveAutoSyncPrefs()
			}

			ui.Row(u).FillWidth().Gap(8).Children(func() {
				if mPrimaryBtn(u, p, "sync-now-btn", c.tr("立即同步"), st.Busy).Grow(1).Clicked() {
					c.SyncNowAsync()
				}
				if mSecondaryBtn(u, p, "sync-snaps-btn", c.trf("快照 (%d)", len(st.Snapshots)), st.Busy).Clicked() {
					st.SnapshotsOpen = true
					c.RefreshSnapshotsAsync()
				}
			})
			if len(st.Conflicts) > 0 {
				if mDangerBtn(u, p, "sync-conflicts-btn", c.trf("处理同步冲突 (%d)", len(st.Conflicts)), st.Busy).FillWidth().Clicked() {
					st.ConflictsOpen = true
				}
			}
		}
		if st.AssociatedBackend != "" {
			if mSecondaryBtn(u, p, "sync-detach-btn", c.tr("解除同步关联"), st.Busy).FillWidth().MinHeight(38).Clicked() {
				c.RequestSyncConfirm(
					"detach",
					c.tr("确认解除同步关联"),
					c.tr("将清除本地同步游标并关闭云端同步，本地资产保留。若存在未决冲突，请先完成冲突处理。"),
					"",
				)
			}
		}

		if st.LastRecord.AtMS > 0 {
			when := time.UnixMilli(st.LastRecord.AtMS).Format("01-02 15:04")
			ui.Text(u, c.trf("上次同步 %s  %s", when, st.LastRecord.Summary)).FontSize(fontCaption).TextColor(p.TextMuted)
		}
		if st.StatusText != "" && st.StatusIsError {
			ui.Text(u, st.StatusText).FontSize(fontCaption).TextColor(p.Vermilion)
		}
	})
}

func (c *Controller) renderVaultSettingsCard(u *ui.Context, p theme.Palette) {
	isMaster := c.Vault.Mode() == vault.ModeMasterPassword
	mCard(u.Key("set-vault-card"), p, func() {
		modeLabel := c.tr("本机应用沙盒设备密钥")
		if isMaster {
			modeLabel = c.tr("Argon2id 主密码保护")
		}
		ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(u, c.tr("当前模式")).FontSize(fontCaption).TextColor(p.TextMuted)
				ui.Text(u, modeLabel).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary)
			})
			if isMaster || c.VaultState.BioAvailable {
				if mSecondaryBtn(u, p, "vault-lock-now", c.tr("立即锁定"), false).MinHeight(36).Clicked() {
					c.LockVaultNow()
				}
			}
		})

		// Idle auto-lock duration (Off / 5m / 15m / 30m / 60m)
		ui.Column(u.Key("vault-idle-sec")).FillWidth().Gap(6).Children(func() {
			ui.Text(u, c.tr("空闲自动锁定")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			idleVals := []int{0, 5, 15, 30, 60}
			idleIdx := 2
			bestDiff := 1 << 30
			for i, v := range idleVals {
				d := c.Prefs.IdleLockMinutes - v
				if d < 0 {
					d = -d
				}
				if d < bestDiff {
					bestDiff = d
					idleIdx = i
				}
			}
			if mSegmented(u, p, "vault-idle-lock", []string{c.tr("关闭"), c.tr("5 分"), c.tr("15 分"), c.tr("30 分"), c.tr("60 分")}, &idleIdx) {
				c.Prefs.IdleLockMinutes = idleVals[idleIdx]
				c.SavePrefs()
			}
		})

		bioLbl := c.biometricKindText(c.VaultState.BioKind)
		if !isMaster {
			if mPrimaryBtn(u, p, "vault-enable-master", c.tr("设置主密码保护"), false).FillWidth().Clicked() {
				c.VaultState.PassSheetOpen = true
				c.VaultState.PassSheetError = ""
			}
			if c.VaultState.BioAvailable {
				if mSwitchRow(u, p, "vault-bio-start", c.trf("启动与切回前台验证%s", bioLbl), "", &c.Prefs.RequireBioOnStart) {
					c.SavePrefs()
				}
			}
		} else {
			if c.VaultState.BioAvailable {
				bioOn := c.Prefs.BiometricUnlock
				if !bioOn {
					mField(u, p, "vault-bio-bind-pass", c.tr("当前主密码"), &c.VaultState.CurrentMasterPass, c.trf("验证后开启%s解锁", bioLbl), true)
					if mSecondaryBtn(u, p, "vault-bio-enable", c.tr("绑定生物识别解锁"), c.VaultState.BioBindBusy).FillWidth().Clicked() {
						c.SetBiometricMasterUnlock(true, c.VaultState.CurrentMasterPass)
					}
				} else {
					if mSecondaryBtn(u, p, "vault-bio-disable", c.tr("关闭生物识别解锁"), c.VaultState.BioBindBusy).FillWidth().Clicked() {
						c.SetBiometricMasterUnlock(false, "")
					}
				}
			}
			if mSecondaryBtn(u, p, "vault-to-device", c.tr("切换回设备密钥模式"), false).FillWidth().Clicked() {
				c.SwitchToDeviceModeAsync()
			}
		}
	})
}

func (c *Controller) renderSyncModals(u *ui.Context, p theme.Palette) {
	st := &c.SyncState
	authTitle := c.tr("登录 MewoCloud")
	if st.AuthRegister {
		authTitle = c.tr("注册 MewoCloud")
	}
	c.mSheet(u, p, &st.AuthSheetOpen, authTitle, []float32{0.84}, func() {
		authBusy := st.Busy || st.AuthSendingCode || st.AuthCaptcha != nil || st.AuthInAppCaptcha != nil
		regIdx := 0
		if st.AuthRegister {
			regIdx = 1
		}
		if mSegmented(u, p, "auth-mode-seg", []string{c.tr("登录"), c.tr("注册")}, &regIdx) {
			c.CancelMobileCaptcha()
			st.AuthRegister = regIdx == 1
			st.AuthNeedsVerify = false
			st.AuthCooldownUntil = time.Time{}
			st.AuthPassword = ""
			st.AuthConfirmPass = ""
			st.AuthCode = ""
			st.AuthError = ""
		}
		emailIn := mField(u, p, "auth-email", c.tr("邮箱"), &st.AuthEmail, "you@example.com", false).Keyboard(ui.KeyboardEmail).Autocorrect(false).Capitalize(ui.CapitalizeNone).Disabled(authBusy)
		if emailIn.Changed() && !authBusy {
			st.AuthCode = ""
			st.AuthCooldownUntil = time.Time{}
		}
		mField(u, p, "auth-pass", c.tr("密码"), &st.AuthPassword, c.tr("输入账号密码"), true).Disabled(authBusy)
		if st.AuthRegister {
			mField(u, p, "auth-confirm-pass", c.tr("确认密码"), &st.AuthConfirmPass, c.tr("再次输入密码"), true).Disabled(authBusy)
			mField(u, p, "auth-name", c.tr("昵称"), &st.AuthName, c.tr("可选"), false).Disabled(authBusy)
		}
		if st.AuthRegister || st.AuthNeedsVerify {
			ui.Row(u).FillWidth().Gap(8).AlignItems(ui.End).Children(func() {
				ui.Column(u).Grow(1).MinWidth(0).Children(func() {
					mField(u, p, "auth-code", c.tr("邮箱验证码"), &st.AuthCode, c.tr("6 位数字验证码"), false).Keyboard(ui.KeyboardNumber).Disabled(authBusy)
				})
				sendLabel := c.tr("发送验证码")
				left := time.Until(st.AuthCooldownUntil)
				switch {
				case st.AuthSendingCode:
					sendLabel = c.tr("发送中…")
				case left > 0:
					sendLabel = c.trf("%d 秒后重发", (left+time.Second-1)/time.Second)
					u.After(min(left, time.Second))
				case !st.AuthCooldownUntil.IsZero():
					sendLabel = c.tr("重新发送")
				}
				if mSecondaryBtn(u, p, "auth-send-code", sendLabel, authBusy || st.AuthConfigLoading || left > 0).MinHeight(44).Clicked() {
					c.SendMewoCloudEmailCodeAsync()
				}
			})
		}
		if st.AuthCaptcha != nil {
			ui.Column(u.Key("auth-captcha-wait")).FillWidth().Padding(10, 12).Gap(8).Radius(radiusInner).
				Background(p.AccentSoft).Border(hairline, p.Accent).Children(func() {
				ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Spinner(u).Size(16, 16)
					ui.Text(u, c.tr("等待极验安全验证…")).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
				})
				ui.Row(u).FillWidth().Gap(8).Children(func() {
					if mSecondaryBtn(u, p, "auth-cap-reopen", c.tr("重新打开验证页"), st.AuthCaptcha.challengeID == "").Grow(1).MinHeight(38).Clicked() {
						c.ReopenMobileCaptchaPage()
					}
					if mSecondaryBtn(u, p, "auth-cap-cancel", c.tr("取消等待"), false).MinHeight(38).Clicked() {
						c.CancelMobileCaptcha()
						st.AuthError = ""
					}
				})
			})
		}
		if st.AuthError != "" {
			ui.Text(u, st.AuthError).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		submitLabel := authTitle
		if st.AuthConfigLoading {
			submitLabel = c.tr("正在加载配置…")
		} else if !st.AuthRegister && st.AuthNeedsVerify {
			submitLabel = c.tr("验证并登录")
		}
		if mPrimaryBtn(u, p, "auth-submit-btn", submitLabel, authBusy || st.AuthConfigLoading).FillWidth().Clicked() {
			c.SubmitMewoCloudAuthAsync()
		}
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if st.AuthConfig.OAuth.GitHub {
				if mSecondaryBtn(u, p, "auth-oauth-github", c.tr("GitHub 登录"), authBusy).Grow(1).MinHeight(40).Clicked() {
					c.StartMewoCloudBrowserLogin("github")
				}
			}
			if st.AuthConfig.OAuth.Google {
				if mSecondaryBtn(u, p, "auth-oauth-google", c.tr("Google 登录"), authBusy).Grow(1).MinHeight(40).Clicked() {
					c.StartMewoCloudBrowserLogin("google")
				}
			}
			if mSecondaryBtn(u, p, "auth-browser-login", c.tr("浏览器登录"), authBusy).Grow(1).MinHeight(40).Clicked() {
				c.StartMewoCloudBrowserLogin("")
			}
		})
	})
	if !st.AuthSheetOpen {
		c.CancelMobileCaptcha()
		st.AuthPassword = ""
		st.AuthConfirmPass = ""
		st.AuthCode = ""
	}

	c.mSheet(u, p, &st.ConflictsOpen, c.tr("处理同步冲突"), []float32{0.8}, func() {
		if len(st.Conflicts) == 0 {
			ui.Text(u, c.tr("当前没有待处理冲突")).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		ui.Row(u.Key("cf-batch-row")).FillWidth().Gap(6).Children(func() {
			if mSecondaryBtn(u, p, "cf-all-local", c.tr("保留本地"), st.Busy).Grow(1).MinHeight(36).Padding(6, 8).Clicked() {
				c.ResolveAllSyncConflictsAsync(mewosync.ResolveKeepLocal)
			}
			if mSecondaryBtn(u, p, "cf-all-both", c.tr("保留两份"), st.Busy).Grow(1).MinHeight(36).Padding(6, 8).Clicked() {
				c.ResolveAllSyncConflictsAsync(mewosync.ResolveKeepBoth)
			}
			if mDangerBtn(u, p, "cf-all-remote", c.tr("采用云端"), st.Busy).Grow(1).MinHeight(36).Padding(6, 8).Clicked() {
				c.RequestSyncConfirm(
					"use_all_remote",
					c.tr("确认全部采用云端"),
					c.tr("将使用云端数据覆盖全部存在冲突的本地条目，确认继续吗？"),
					"",
				)
			}
		})
		for _, cf := range st.Conflicts {
			cf := cf
			canKeepBoth := cf.EntityType != "known_host" && cf.EntityType != "preference"
			mCard(u.Key("scf-"+cf.ID), p, func() {
				ui.Text(u, cf.EntityType+"  "+c.MaskText(cf.EntityID)).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				diffs := mewosync.ComputeEntityFieldDiffs(cf.EntityType, cf.LocalJSON, cf.RemoteJSON)
				if len(diffs) > 0 {
					limit := min(len(diffs), 6)
					for idx := 0; idx < limit; idx++ {
						d := diffs[idx]
						ui.Text(u.Key("scfd-"+cf.ID+"-"+itoa(idx)), c.trf("%s：本地 %s  ->  云端 %s", d.Label, c.MaskText(d.LocalValue), c.MaskText(d.RemoteValue))).
							FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary).MaxLines(2)
					}
				}
				ui.Row(u).FillWidth().Gap(6).Children(func() {
					if mSecondaryBtn(u, p, "scf-l-"+cf.ID, c.tr("保留本地"), st.Busy).Grow(1).MinHeight(36).Padding(6, 6).Clicked() {
						c.ResolveSyncConflictAsync(cf.ID, mewosync.ResolveKeepLocal)
					}
					if mSecondaryBtn(u, p, "scf-b-"+cf.ID, c.tr("保留两份"), st.Busy || !canKeepBoth).Grow(1).MinHeight(36).Padding(6, 6).Clicked() {
						c.ResolveSyncConflictAsync(cf.ID, mewosync.ResolveKeepBoth)
					}
					if mPrimaryBtn(u, p, "scf-r-"+cf.ID, c.tr("采用云端"), st.Busy).Grow(1).MinHeight(36).Padding(6, 6).Clicked() {
						c.ResolveSyncConflictAsync(cf.ID, mewosync.ResolveUseRemote)
					}
				})
			})
		}
	})

	c.mSheet(u, p, &st.SnapshotsOpen, c.tr("云端加密快照"), []float32{0.75}, func() {
		if mPrimaryBtn(u, p, "snap-create", c.tr("立即创建快照"), st.Busy).FillWidth().Clicked() {
			c.CreateSyncSnapshotAsync()
		}
		if st.SnapshotsError != "" {
			ui.Text(u, st.SnapshotsError).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if st.SnapshotsLoading && len(st.Snapshots) == 0 {
			ui.Row(u).FillWidth().Padding(8, 0).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(u).Size(16, 16)
				ui.Text(u, c.tr("正在加载云端快照…")).FontSize(fontBody).TextColor(p.TextMuted)
			})
			return
		}
		if len(st.Snapshots) == 0 {
			if st.SnapshotsError == "" {
				ui.Text(u, c.tr("暂无云端快照")).FontSize(fontBody).TextColor(p.TextMuted)
			}
			return
		}
		for _, sn := range st.Snapshots {
			sn := sn
			mCard(u.Key("snap-"+sn.ID), p, func() {
				lbl := sn.Label
				if lbl == "" {
					lbl = c.trf("快照 #%d", sn.ServerRev)
				}
				ui.Text(u, lbl).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
				ui.Text(u, c.trf("版本 %d  %d 条目  %s", sn.ServerRev, sn.EntityCount, sn.CreatedAt.Format("01-02 15:04"))).
					FontSize(fontCaption).TextColor(p.TextMuted)
				if mDangerBtn(u, p, "snap-rest-"+sn.ID, c.tr("恢复此快照"), st.Busy).MinHeight(36).Clicked() {
					c.RequestSyncConfirm(
						"restore_snapshot",
						c.tr("确认恢复云端快照"),
						c.trf("将恢复快照「%s」，覆盖当前本地同步条目，确认继续吗？", lbl),
						sn.ID,
					)
				}
			})
		}
	})

	// Authorized devices sheet (MewoCloud)
	c.mSheet(u, p, &st.DevicesOpen, c.tr("已授权设备"), []float32{0.72, 0.88}, func() {
		ui.Row(u.Key("dev-top-actions")).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "dev-refresh", c.tr("刷新"), st.DevicesLoading || st.DeviceRevokingID != "").Grow(1).MinHeight(38).Clicked() {
				c.RefreshSyncDevicesAsync()
			}
			if mSecondaryBtn(u, p, "dev-console", c.tr("网页控制台"), false).Grow(1).MinHeight(38).Clicked() {
				c.OpenMewoCloudWebConsole()
			}
		})
		if st.DevicesError != "" {
			ui.Text(u, st.DevicesError).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if st.DevicesLoading && len(st.Devices) == 0 {
			ui.Row(u.Key("dev-loading")).FillWidth().Padding(8, 0).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(u.Key("dev-spin")).Size(16, 16)
				ui.Text(u, c.tr("正在加载已授权设备…")).FontSize(fontBody).TextColor(p.TextMuted)
			})
			return
		}
		if len(st.Devices) == 0 {
			if st.DevicesError == "" {
				ui.Text(u, c.tr("暂无已授权设备")).FontSize(fontBody).TextColor(p.TextMuted)
			}
			return
		}
		for _, dev := range st.Devices {
			dev := dev
			mCard(u.Key("sdev-"+dev.ID), p, func() {
				ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					name := strings.TrimSpace(dev.Name)
					if name == "" {
						name = dev.ID
					}
					ui.Text(u, name).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					if dev.Current {
						mBadge(u, p, c.tr("当前设备"), true, false)
					}
					if dev.OS != "" {
						mBadge(u, p, dev.OS, false, false)
					}
				})
				lastSeen := c.tr("未知")
				if !dev.LastSeenAt.IsZero() {
					lastSeen = dev.LastSeenAt.Local().Format("01-02 15:04")
				}
				ui.Text(u, c.trf("最近活跃 %s", lastSeen)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted)
				if !dev.Current {
					revoking := st.DeviceRevokingID == dev.ID
					btnLbl := c.tr("撤销授权")
					if revoking {
						btnLbl = c.tr("撤销中…")
					}
					if mDangerBtn(u, p, "sdev-rev-"+dev.ID, btnLbl, st.DeviceRevokingID != "").MinHeight(36).Clicked() {
						devName := strings.TrimSpace(dev.Name)
						if devName == "" {
							devName = dev.ID
						}
						c.RequestSyncConfirm(
							"revoke_device",
							c.tr("确认撤销设备授权"),
							c.trf("将撤销设备「%s」的同步授权，该设备需要重新登录。确认继续吗？", devName),
							dev.ID,
						)
					}
				}
			})
		}
	})
	if !st.DevicesOpen && st.DevicesLoading {
		c.cancelSyncDevices()
	}

	c.mSheet(u, p, &st.ConfirmOpen, st.ConfirmTitle, []float32{0.44}, func() {
		ui.Text(u, st.ConfirmMessage).FontSize(fontBody).TextColor(p.TextPrimary)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "sync-cf-cancel", c.tr("取消"), false).Grow(1).Clicked() {
				st.ConfirmOpen = false
			}
			if mDangerBtn(u, p, "sync-cf-ok", c.tr("确认执行"), st.Busy).Grow(1).Clicked() {
				c.ExecuteConfirmedSyncAction()
			}
		})
	})
}

func (c *Controller) renderVaultModals(u *ui.Context, p theme.Palette) {
	v := &c.VaultState
	c.mSheet(u, p, &v.PassSheetOpen, c.tr("设置主密码"), []float32{0.58}, func() {
		mField(u, p, "vp-new", c.tr("新主密码"), &v.NewMasterPass, c.tr("至少 6 位"), true)
		mField(u, p, "vp-confirm", c.tr("确认主密码"), &v.ConfirmMasterPass, c.tr("再次输入主密码"), true)
		if v.PassSheetError != "" {
			ui.Text(u, v.PassSheetError).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "vp-ok", c.tr("启用主密码保护"), v.PassSheetBusy).FillWidth().Clicked() {
			c.SwitchToMasterPasswordAsync(v.NewMasterPass, v.ConfirmMasterPass)
		}
	})
	if !v.PassSheetOpen {
		v.NewMasterPass = ""
		v.ConfirmMasterPass = ""
	}

	bTitle := c.tr("导出 .mwb 加密备份")
	if v.BackupMode == 1 {
		bTitle = c.tr("导入 .mwb 加密备份")
	}
	c.mSheet(u, p, &v.BackupSheetOpen, bTitle, []float32{0.5}, func() {
		mField(u, p, "vb-pass", c.tr("备份加密口令"), &v.BackupPassphrase, c.tr("至少 6 位口令"), true)
		if v.BackupError != "" {
			ui.Text(u, v.BackupError).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "vb-run", bTitle, v.BackupBusy).FillWidth().Clicked() {
			c.RunBackupActionAsync()
		}
	})
	if !v.BackupSheetOpen {
		v.BackupPassphrase = ""
	}
}

func (c *Controller) renderProxySheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.ProxySheetOpen, c.tr("出站代理管理"), []float32{0.78}, func() {
		if mPrimaryBtn(u, p, "prx-new-btn", c.tr("新增代理"), false).FillWidth().Clicked() {
			c.ProxyForm = ProxyFormState{Open: true, Port: "1080"}
		}
		for _, prx := range c.Proxies {
			prx := prx
			mCard(u.Key("prx-card-"+prx.ID), p, func() {
				ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(u, prx.Name).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
						ui.Text(u, fmt.Sprintf("%s %s", prx.Protocol, c.MaskText(fmt.Sprintf("%s:%d", prx.Host, prx.Port)))).
							FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted)
					})
					if mSecondaryBtn(u, p, "prx-edit-"+prx.ID, c.tr("编辑"), false).MinHeight(34).Clicked() {
						c.OpenEditProxyForm(prx)
					}
					if mDangerBtn(u, p, "prx-del-"+prx.ID, c.tr("删除"), false).MinHeight(34).Clicked() {
						c.DeleteProxy(prx.ID)
					}
				})
			})
		}
	})

	pf := &c.ProxyForm
	prxTitle := c.tr("配置代理服务器")
	if pf.EditingID != "" {
		prxTitle = c.tr("编辑代理服务器")
	}
	c.mSheet(u, p, &pf.Open, prxTitle, []float32{0.72}, func() {
		mField(u, p, "pf-name", c.tr("名称"), &pf.Name, c.tr("公司代理"), false)
		mSegmented(u, p, "pf-proto", []string{"SOCKS5", "HTTP"}, &pf.ProtoIdx)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(2).MinWidth(0).Children(func() {
				mField(u, p, "pf-host", c.tr("主机"), &pf.Host, "127.0.0.1", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "pf-port", c.tr("端口"), &pf.Port, "1080", false).Keyboard(ui.KeyboardNumber)
			})
		})
		mField(u, p, "pf-user", c.tr("用户名"), &pf.Username, c.tr("可选"), false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
		mField(u, p, "pf-pass", c.tr("密码"), &pf.Password, c.tr("可选"), true)
		if pf.ErrorMsg != "" {
			ui.Text(u, pf.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "pf-save", c.tr("保存代理"), false).FillWidth().Clicked() {
			_ = c.SaveProxyForm()
		}
	})
	if !pf.Open {
		pf.Password = ""
	}
}

func (c *Controller) renderKnownHostsSheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.KnownHostsOpen, c.tr("已知主机指纹"), []float32{0.75}, func() {
		if len(c.KnownHosts) == 0 {
			ui.Text(u, c.tr("暂无已信任的主机指纹")).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		for _, kh := range c.KnownHosts {
			kh := kh
			mCard(u.Key("kh-"+kh.HostPort), p, func() {
				ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(u, c.MaskText(kh.HostPort)).FontSize(fontBody).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine()
						ui.Text(u, kh.KeyType+" "+kh.FingerprintSHA256).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
					})
					if mDangerBtn(u, p, "kh-del-"+kh.HostPort, c.tr("移除"), false).MinHeight(34).Clicked() {
						c.DeleteKnownHost(kh.HostPort)
					}
				})
			})
		}
	})
}

func (c *Controller) renderUpdateProgressBar(u *ui.Context, p theme.Palette, key string, downloaded, total int64) {
	pct := updateDownloadPercent(downloaded, total)
	frac := float32(pct) / 100
	if frac < 0 {
		frac = 0
	}
	if frac > 1 {
		frac = 1
	}
	ui.Column(u.Key(key)).FillWidth().Gap(4).Children(func() {
		mAnimatedTrack(u, key+"-track", p.SubSheet, p.Accent, frac, 4)
		sizeCaption := c.trf("已下载 %s", mewosftp.FormatIECBytes(downloaded))
		if total > 0 {
			sizeCaption = c.trf("已下载 %s / %s", mewosftp.FormatIECBytes(downloaded), mewosftp.FormatIECBytes(total))
		}
		ui.Row(u.Key(key+"-meta")).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Text(u, sizeCaption).Grow(1).MinWidth(0).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
			mNumericText(u, key+"-pct", fmt.Sprintf("%d%%", pct)).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
		})
	})
}

func (c *Controller) renderUpdateSettingsCard(u *ui.Context, p theme.Palette) {
	st := &c.UpdateState
	curVer := c.CurrentVersion()
	verLabel := c.tr("当前版本")
	if curVer != "" {
		verLabel = c.trf("当前版本 v%s", curVer)
	}

	var pillText string
	var pillAccent, pillDanger bool
	switch st.Phase {
	case UpdateUpToDate:
		pillText = c.tr("已是最新版本")
	case UpdateAvailable:
		pillText = c.trf("发现新版本 v%s", st.LatestVersion)
		pillAccent = true
	case UpdateDownloading:
		pillText = c.trf("下载中 %d%%", updateDownloadPercent(st.Downloaded, st.Total))
		pillAccent = true
	case UpdateVerifying:
		pillText = c.tr("正在校验")
		pillAccent = true
	case UpdateReady:
		pillText = c.tr("安装包就绪")
		pillAccent = true
	case UpdateNeedPermission:
		pillText = c.tr("等待安装权限")
		pillDanger = true
	case UpdateFailed:
		pillText = c.tr("检查失败")
		if st.StatusText != "" {
			pillText = c.tr(st.StatusText)
		}
		pillDanger = true
	}

	mCard(u.Key("set-update-card"), p, func() {
		ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Column(u).Grow(1).MinWidth(0).Gap(4).Children(func() {
				ui.Row(u).FillWidth().Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
					ui.Text(u, verLabel).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
					if pillText != "" {
						mBadge(u, p, pillText, pillAccent, pillDanger)
					}
				})
				if !st.LastCheckAt.IsZero() {
					ui.Text(u, c.trf("上次检查 %s", st.LastCheckAt.Local().Format("01-02 15:04"))).
						FontSize(fontCaption).TextColor(p.TextMuted).SingleLine()
				}
			})

			switch st.Phase {
			case UpdateDownloading:
				if mSecondaryBtn(u, p, "upd-card-cancel", c.tr("取消"), false).MinHeight(36).Clicked() {
					c.CancelUpdateDownload()
				}
			case UpdateVerifying:
				mSecondaryBtn(u, p, "upd-card-verifying", c.tr("校验中…"), true).MinHeight(36)
			case UpdateNeedPermission:
				if mPrimaryBtn(u, p, "upd-card-resume", c.tr("继续安装"), false).MinHeight(36).Clicked() {
					c.InstallDownloadedUpdateAsync()
				}
			case UpdateAvailable, UpdateReady:
				if mPrimaryBtn(u, p, "upd-card-view", c.tr("查看更新"), false).MinHeight(36).Clicked() {
					st.SheetOpen = true
				}
			case UpdateFailed:
				if st.DownloadedPath != "" {
					if mPrimaryBtn(u, p, "upd-card-retry-inst", c.tr("重试安装"), false).MinHeight(36).Clicked() {
						c.InstallDownloadedUpdateAsync()
					}
				} else if st.LatestVersion != "" {
					if mPrimaryBtn(u, p, "upd-card-view-fail", c.tr("查看更新"), false).MinHeight(36).Clicked() {
						st.SheetOpen = true
					}
				} else {
					if mSecondaryBtn(u, p, "upd-card-check-fail", c.tr("检查更新"), false).MinHeight(36).Clicked() {
						c.CheckForUpdatesAsync()
					}
				}
			default:
				lbl := c.tr("检查更新")
				if st.Phase == UpdateChecking {
					lbl = c.tr("检查中…")
				}
				if mSecondaryBtn(u, p, "upd-card-check", lbl, c.IsUpdateBusy()).MinHeight(36).Clicked() {
					c.CheckForUpdatesAsync()
				}
			}
		})

		if st.Phase == UpdateDownloading {
			c.renderUpdateProgressBar(u, p, "upd-card-prog", st.Downloaded, st.Total)
		}

		if (st.Phase == UpdateFailed || st.Phase == UpdateNeedPermission) && st.ErrorText != "" {
			ui.Text(u, st.ErrorText).FontSize(fontCaption).TextColor(p.Vermilion)
		}

		if mSwitchRow(u, p, "set-auto-update", c.tr("启动时自动检查更新"), "", &c.Prefs.AutoCheckUpdates) {
			c.SavePrefs()
		}

		badge, notesBody, _ := c.EffectiveReleaseNotes()
		toggleText := c.tr("查看")
		if st.NotesExpanded {
			toggleText = c.tr("收起")
		}
		ui.Row(u.Key("upd-notes-row")).FillWidth().Padding(4, 0).Gap(8).AlignItems(ui.Center).Children(func() {
			ui.Row(u).Grow(1).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(u, c.tr("更新日志")).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary).SingleLine()
				if badge != "" {
					mBadge(u, p, badge, false, false)
				}
			})
			if mSecondaryBtn(u, p, "upd-notes-toggle", toggleText, false).MinHeight(34).Clicked() {
				st.NotesExpanded = !st.NotesExpanded
			}
		})
		if st.NotesExpanded {
			ui.Column(u.Key("upd-notes-box")).FillWidth().Padding(10, 12).Radius(radiusInner).
				Background(p.SubSheet).Border(hairline, p.BorderSubtle).Children(func() {
				ui.Text(u, notesBody).FillWidth().MinWidth(0).FontSize(fontCaption).LineHeight(1.55).TextColor(p.TextSecondary)
			})
		}
	})
}

func (c *Controller) renderAboutSettingsCard(u *ui.Context, p theme.Palette) {
	curVer := c.CurrentVersion()
	mCard(u.Key("set-about-card"), p, func() {
		ui.Row(u).FillWidth().Gap(12).AlignItems(ui.Center).Children(func() {
			ui.Box(u.Key("about-logo-box")).Size(44, 44).Shrink(0).Radius(radiusCard).
				Background(p.SubSheet).Border(hairline, p.BorderSubtle).Center().Children(func() {
				ui.Image(u, assets.AppLogo()).Size(32, 32).Fit(ui.Contain)
			})
			ui.Column(u).Grow(1).MinWidth(0).Gap(3).Children(func() {
				ui.Row(u).Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
					ui.Text(u, "MewoSSH").FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
					if curVer != "" {
						ui.Row(u).Padding(2, 8).Radius(6).Background(p.AccentSoft).Shrink(0).AlignItems(ui.Center).Children(func() {
							ui.Text(u, "v"+curVer).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent).SingleLine()
						})
					}
				})
				ui.Text(u, c.tr("原生 GPU SSH 与 SFTP 工作台")).FontSize(fontCaption).TextColor(p.TextSecondary)
			})
		})

		specs := [][2]string{
			{c.tr("终端引擎"), "xterm.js"},
			{c.tr("运行框架"), "MyGo GPU"},
			{c.tr("本地加密"), "AES-256-GCM"},
		}
		ui.Row(u.Key("about-specs")).FillWidth().Padding(10, 0, 2, 0).
			BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle).AlignItems(ui.Stretch).Children(func() {
			for i, spec := range specs {
				col := ui.Column(u.Key("about-spec-"+itoa(i))).Grow(1).Basis(0).MinWidth(0).Gap(3).Padding(0, 8)
				if i == 0 {
					col.Padding(0, 8, 0, 2)
				} else {
					col.BorderWidth(0, 0, 0, hairline).BorderColor(p.BorderSubtle)
				}
				col.Children(func() {
					ui.Text(u, spec[0]).FontSize(fontCaption).TextColor(p.TextMuted).SingleLine()
					ui.Text(u, spec[1]).FontSize(fontCaption).FontWeight(500).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				})
			}
		})

		ui.Row(u.Key("about-actions")).FillWidth().Gap(8).Padding(4, 0, 0, 0).Children(func() {
			if mSecondaryBtn(u, p, "about-website", c.tr("官网与文档"), false).Grow(1).MinHeight(38).Clicked() {
				c.OpenExternalURL(aboutWebsiteURL)
			}
			if mSecondaryBtn(u, p, "about-github", "GitHub", false).Grow(1).MinHeight(38).Clicked() {
				c.OpenExternalURL(aboutGitHubURL)
			}
			if mSecondaryBtn(u, p, "about-license", c.tr("开源许可"), false).Grow(1).MinHeight(38).Clicked() {
				c.AboutLicenseOpen = true
			}
		})
	})
}

func (c *Controller) renderUpdateSheet(u *ui.Context, p theme.Palette) {
	st := &c.UpdateState
	c.mSheet(u, p, &st.SheetOpen, c.tr("软件更新"), []float32{0.72, 0.9}, func() {
		badge, notesBody, _ := c.EffectiveReleaseNotes()
		ui.Row(u).FillWidth().Gap(8).Wrap().AlignItems(ui.Center).Children(func() {
			if badge != "" {
				ui.Row(u).Padding(2, 8).Radius(6).Background(p.AccentSoft).Shrink(0).AlignItems(ui.Center).Children(func() {
					ui.Text(u, badge).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent).SingleLine()
				})
			}
			if st.DownloadSize > 0 {
				ui.Text(u, mewosftp.FormatIECBytes(st.DownloadSize)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
			}
		})

		ui.Column(u.Key("upd-sheet-notes")).FillWidth().Padding(12).Radius(radiusInner).
			Background(p.SubSheet).Border(hairline, p.BorderSubtle).Children(func() {
			ui.Text(u, notesBody).FillWidth().MinWidth(0).FontSize(fontBody).LineHeight(1.55).TextColor(p.TextPrimary)
		})

		if st.Phase == UpdateDownloading {
			c.renderUpdateProgressBar(u, p, "upd-sheet-prog", st.Downloaded, st.Total)
		}

		if st.ErrorText != "" && (st.Phase == UpdateFailed || st.Phase == UpdateNeedPermission) {
			ui.Text(u, st.ErrorText).FontSize(fontCaption).TextColor(p.Vermilion)
		}

		switch st.Phase {
		case UpdateDownloading:
			if mSecondaryBtn(u, p, "upd-sheet-cancel", c.tr("取消下载"), false).FillWidth().Clicked() {
				c.CancelUpdateDownload()
			}
		case UpdateVerifying:
			mPrimaryBtn(u, p, "upd-sheet-verifying", c.tr("正在校验签名…"), true).FillWidth()
		case UpdateNeedPermission:
			if mPrimaryBtn(u, p, "upd-sheet-resume", c.tr("继续安装"), false).FillWidth().Clicked() {
				c.InstallDownloadedUpdateAsync()
			}
		case UpdateReady:
			if mPrimaryBtn(u, p, "upd-sheet-install", c.tr("立即安装"), false).FillWidth().Clicked() {
				c.InstallDownloadedUpdateAsync()
			}
		case UpdateFailed:
			if st.DownloadedPath != "" {
				if mPrimaryBtn(u, p, "upd-sheet-retry-inst", c.tr("重试安装"), false).FillWidth().Clicked() {
					c.InstallDownloadedUpdateAsync()
				}
			} else {
				if mPrimaryBtn(u, p, "upd-sheet-dl-retry", c.tr("下载并安装"), false).FillWidth().Clicked() {
					c.DownloadAndInstallUpdateAsync()
				}
			}
		default:
			if mPrimaryBtn(u, p, "upd-sheet-dl", c.tr("下载并安装"), c.IsUpdateBusy()).FillWidth().Clicked() {
				c.DownloadAndInstallUpdateAsync()
			}
		}

		if mSecondaryBtn(u, p, "upd-sheet-browser", c.tr("浏览器下载"), false).FillWidth().Clicked() {
			c.OpenUpdateDownloadInBrowser()
		}
	})
}

func (c *Controller) renderLicenseSheet(u *ui.Context, p theme.Palette) {
	licenses := []struct {
		name    string
		license string
		desc    string
	}{
		{"MewoSSH", "GPL-3.0", c.tr("原生跨平台 SSH 与 SFTP 工作台")},
		{"MyGo UI", "MIT", c.tr("纯 Go 原生 GPU 界面与跨平台运行时")},
		{"xterm.js", "MIT", c.tr("移动端交互式终端仿真引擎")},
		{"HarmonyOS Sans SC", "HarmonyOS Sans", c.tr("界面默认无衬线中文字体")},
		{"JetBrainsMono Nerd Font", "OFL-1.1", c.tr("等宽代码与终端符号字体")},
	}

	c.mSheet(u, p, &c.AboutLicenseOpen, c.tr("开源许可"), []float32{0.68}, func() {
		for i, item := range licenses {
			mCard(u.Key("lic-card-"+itoa(i)), p, func() {
				ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(u, item.name).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
					mBadge(u, p, item.license, false, false)
				})
				ui.Text(u, item.desc).FontSize(fontCaption).TextColor(p.TextSecondary)
			})
		}
	})
}
