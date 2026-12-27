package mobileapp

import (
	"fmt"

	"mewossh/internal/ui/mobileapp/termweb"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
)

type accessoryKey struct {
	id    string
	label string
	seq   []byte
}

var mobileAccessoryKeys = []accessoryKey{
	{"esc", "Esc", []byte{0x1b}},
	{"tab", "Tab", []byte{'\t'}},
	{"up", "↑", []byte("\x1b[A")},
	{"down", "↓", []byte("\x1b[B")},
	{"left", "←", []byte("\x1b[D")},
	{"right", "→", []byte("\x1b[C")},
	{"pipe", "|", []byte("|")},
	{"slash", "/", []byte("/")},
	{"dash", "-", []byte("-")},
	{"tilde", "~", []byte("~")},
	{"ctrlc", "^C", []byte{0x03}},
	{"ctrld", "^D", []byte{0x04}},
	{"ctrlz", "^Z", []byte{0x1a}},
	{"ctrll", "^L", []byte{0x0c}},
	{"home", "Home", []byte("\x1b[H")},
	{"end", "End", []byte("\x1b[F")},
	{"pgup", "PgUp", []byte("\x1b[5~")},
	{"pgdn", "PgDn", []byte("\x1b[6~")},
}

func (c *Controller) renderTerminalTab(u *ui.Context, p theme.Palette) {
	sess := c.ActiveSession()
	if sess == nil {
		ui.Row(u.Key("term-empty-bar")).FillWidth().MinHeight(52).Padding(6, 16).AlignItems(ui.Center).
			Background(p.Chassis).Children(func() {
			ui.Text(u, c.tr("终端")).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary)
		})
		mEmptyState(u, p, theme.IconTerminal, c.tr("当前无活跃终端会话"), c.tr("选择主机连接"), func() {
			c.SwitchTab(TabHosts)
		})
		return
	}

	// Session strip + quick action buttons
	ui.Row(u.Key("term-topbar")).FillWidth().MinHeight(50).Padding(4, 8).Gap(4).AlignItems(ui.Center).
		Background(p.Chassis).BorderWidth(0, 0, hairline, 0).BorderColor(p.BorderSubtle).Children(func() {
		ui.ScrollHorizontal(u.Key("term-sess-strip")).Grow(1).Basis(0).MinWidth(0).Gap(6).AlignItems(ui.Center).Children(func() {
			for _, s := range c.Sessions {
				s := s
				selected := s.ID == sess.ID
				pill := ui.Row(u.Key("tsess-"+s.ID)).MinHeight(36).Padding(4, 10).Gap(6).Radius(radiusInner).
					AlignItems(ui.Center).Shrink(0).Transition(theme.TransMicro())
				if selected {
					pill.Background(p.Island).Border(hairline, p.BorderStrong)
				} else {
					pill.Background(p.SubSheet).Border(hairline, p.BorderSubtle)
				}
				pill.Children(func() {
					if s.State == SessionConnecting {
						ui.Spinner(u.Key("tsess-spin-" + s.ID)).Size(12, 12).TextColor(p.Accent).Shrink(0)
					} else {
						dotColor := p.TextMuted
						switch s.State {
						case SessionConnected:
							dotColor = p.Live
						case SessionDisconnected:
							dotColor = p.Vermilion
						}
						ui.Box(u.Key("tsess-dot-"+s.ID)).Size(7, 7).Radius(4).Background(dotColor).Shrink(0).Transition(theme.TransMicro())
					}

					displayTitle := c.MaskText(s.Title, s.ConnCfg.Username)
					selBtn := applyMobilePressMicro(u, ui.ButtonBase(u.Key("tsess-sel-"+s.ID)).Label(c.tr("切换到")+" "+displayTitle))
					selBtn.Children(func() {
						ui.Text(u, displayTitle).FontSize(fontCaption).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
					})
					if selBtn.Clicked() {
						c.ActiveSessionID = s.ID
						c.publishViewSnapshot()
						c.syncStickyModifiers(s)
					}

					if s.RTTText != "" && selected {
						mNumericText(u, "tsess-rtt-"+s.ID, s.RTTText).FontSize(fontCaption).TextColor(p.TextMuted)
					}

					closeBtn := applyMobilePressMicro(u, ui.ButtonBase(u.Key("tsess-close-"+s.ID)).Size(24, 24).Radius(6).Label(c.tr("关闭")+" "+displayTitle))
					closeBtn.Children(func() {
						ui.Icon(u, theme.IconClose).FontSize(13).TextColor(p.TextMuted)
					})
					if closeBtn.Clicked() {
						c.CloseSession(s.ID)
					}
				})
			}
		})

		if mIconBtn(u, p, "term-search-toggle", c.tr("终端查找"), theme.IconSearch, c.TermSearchOpen).Clicked() {
			c.TermSearchOpen = !c.TermSearchOpen
			if !c.TermSearchOpen {
				sess.SearchIndex = -1
				sess.SearchCount = 0
				if sess.Bridge != nil {
					sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "searchClear"})
				}
			}
		}
		if mIconBtn(u, p, "term-broadcast-btn", c.tr("群发广播"), theme.IconBroadcast, c.BroadcastEnabled).Clicked() {
			c.BroadcastSheetOpen = true
		}
		if mIconBtn(u, p, "term-snippets-btn", c.tr("快捷片段"), theme.IconSnippet, c.TermSnippetsOpen).Clicked() {
			c.TermSnippetsOpen = true
		}
		if mIconBtn(u, p, "term-more-btn", c.tr("更多终端操作"), theme.IconCommand, c.TermMoreOpen).Clicked() {
			c.TermMoreOpen = true
		}
	})

	// Optional terminal search bar with live match count
	if c.TermSearchOpen {
		searchBar := ui.Row(u.Key("term-search-bar")).FillWidth().Padding(6, 10).Gap(6).AlignItems(ui.Center).
			Background(p.Island).BorderWidth(0, 0, hairline, 0).BorderColor(p.BorderSubtle)
		if !u.Preferences().ReduceMotion {
			searchBar.Transition(theme.TransCollapseVertical())
		}
		searchBar.Children(func() {
			in := ui.TextInput(u.Key("term-search-in"), &c.TermSearchQuery).Grow(1).MinWidth(0).MinHeight(38).
				Placeholder(c.tr("在终端输出中搜索")).Label(c.tr("终端搜索")).Radius(radiusInner).
				Border(hairline, p.BorderStrong).Background(p.SubSheet).FontSize(fontBody)
			if in.Changed() {
				if c.TermSearchQuery == "" {
					sess.SearchIndex = -1
					sess.SearchCount = 0
				}
				if sess.Bridge != nil {
					sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "searchNext", Query: c.TermSearchQuery, Incremental: true})
				}
			}
			matchText := "0/0"
			if sess.SearchCount > 0 && sess.SearchIndex >= 0 {
				matchText = fmt.Sprintf("%d/%d", sess.SearchIndex+1, sess.SearchCount)
			}
			mNumericText(u, "term-search-cnt-"+sess.ID, matchText).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted)
			if mSecondaryBtn(u, p, "term-find-prev", c.tr("上一个"), false).MinHeight(38).Padding(6, 10).Clicked() && sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "searchPrev", Query: c.TermSearchQuery})
			}
			if mSecondaryBtn(u, p, "term-find-next", c.tr("下一个"), false).MinHeight(38).Padding(6, 10).Clicked() && sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "searchNext", Query: c.TermSearchQuery})
			}
		})
	}

	// Broadcast active status strip above terminal viewport
	if c.BroadcastEnabled {
		bcBar := ui.Row(u.Key("term-broadcast-bar")).FillWidth().Padding(6, 10).Gap(8).AlignItems(ui.Center).
			Background(p.VermilionSoft).BorderWidth(0, 0, hairline, 0).BorderColor(p.Vermilion)
		if !u.Preferences().ReduceMotion {
			bcBar.Transition(theme.TransCollapseVertical())
		}
		bcBar.Children(func() {
			ui.Icon(u, theme.IconBroadcast).FontSize(14).TextColor(p.Vermilion)
			ui.Row(u.Key("term-bc-lbl-wrap")).Grow(1).MinWidth(0).AlignItems(ui.Center).Children(func() {
				mNumericText(u, "term-bc-count", c.trf("广播中 %d 台主机", len(c.activeBroadcastTargets()))).
					FontSize(fontCaption).FontWeight(600).TextColor(p.Vermilion)
			})
			if mSecondaryBtn(u, p, "term-bc-edit", c.tr("调整目标"), false).MinHeight(32).Padding(4, 10).Clicked() {
				c.BroadcastSheetOpen = true
			}
			if mDangerBtn(u, p, "term-bc-exit", c.tr("退出"), false).MinHeight(32).Padding(4, 10).Clicked() {
				c.SetBroadcastEnabled(false)
			}
		})
	}

	// Main terminal viewport (WebView with xterm.js) or full-stage connecting / disconnected view
	ui.Box(u.Key("term-viewport-"+sess.ID)).FillWidth().Grow(1).Basis(0).MinHeight(0).Background(TerminalViewportColor(p, c.Prefs)).Children(func() {
		if sess.WebView != nil {
			ui.WebView(u.Key("term-wv-"+sess.ID), sess.WebView).Fill()
		} else {
			// Headless test or WebView initialization fallback
			ui.Column(u).Fill().Padding(14).Gap(8).Children(func() {
				ui.Text(u, c.MaskText(sess.Title, sess.ConnCfg.Username)+"  "+c.MaskEndpoint(sess.ConnCfg)).FontSize(fontCaption).
					Font(theme.ContextMono(u)).TextColor(p.TextMuted)
				if sess.WebViewError != "" {
					ui.Text(u, c.tr("终端渲染器不可用：")+c.MaskText(sess.WebViewError, sess.ConnCfg.Username)).
						FontSize(fontCaption).TextColor(p.Vermilion)
				}
				if sess.Bridge != nil {
					snap := string(sess.Bridge.SnapshotBytes())
					if snap != "" {
						ui.Text(u, snap).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary)
					}
				}
			})
		}

		// Full-stage connecting animation or disconnected / canceled recovery card
		if sess.State == SessionConnecting {
			c.renderMobileConnectingStage(u, p, sess)
		} else if sess.State == SessionDisconnected {
			c.renderMobileDisconnectedStage(u, p, sess)
		}
	})

	// Optional quick command input bar with history recall
	if c.TermCmdBarOpen {
		c.renderQuickCommandBar(u, p)
	}

	// Mobile accessory key bar directly above the soft keyboard / bottom nav
	c.renderTerminalAccessoryBar(u, p, sess)

	// Quick snippet picker sheet, broadcast targets, multiline paste confirm, More & typography sheets
	c.renderTerminalSnippetSheet(u, p)
	c.renderBroadcastSheet(u, p)
	c.renderPendingPasteSheet(u, p)
	c.renderTerminalMoreSheet(u, p, sess)
	c.renderTerminalDisplaySheet(u, p)
}

func (c *Controller) renderQuickCommandBar(u *ui.Context, p theme.Palette) {
	bar := ui.Row(u.Key("term-cmd-bar")).FillWidth().Shrink(0).Padding(6, 10).Gap(6).AlignItems(ui.Center).
		Background(p.Island).BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle)
	if !u.Preferences().ReduceMotion {
		bar.Transition(theme.TransCollapseVertical())
	}
	bar.Children(func() {
		in := ui.TextInput(u.Key("term-cmd-in"), &c.TermCmdInput).Grow(1).MinWidth(0).MinHeight(38).
			Placeholder(c.tr("输入快捷命令并回车执行")).Label(c.tr("命令")).
			Font(theme.ContextMono(u)).FontSize(fontBody).
			Autocorrect(false).Capitalize(ui.CapitalizeNone).ReturnKey(ui.ReturnGo).
			Radius(radiusInner).Border(hairline, p.BorderStrong).Background(p.SubSheet)
		if in.Submitted() {
			c.ExecuteQuickCommand()
		}
		if mSecondaryBtn(u, p, "term-cmd-prev", "↑", len(c.TermCmdHistory) == 0).MinHeight(38).Padding(6, 10).Clicked() {
			c.QuickCommandHistoryPrev()
		}
		if mSecondaryBtn(u, p, "term-cmd-next", "↓", len(c.TermCmdHistory) == 0 || c.TermCmdHistIdx < 0).MinHeight(38).Padding(6, 10).Clicked() {
			c.QuickCommandHistoryNext()
		}
		if mPrimaryBtn(u, p, "term-cmd-send", c.tr("发送"), false).MinHeight(38).Padding(6, 12).Clicked() {
			c.ExecuteQuickCommand()
		}
	})
}

func (c *Controller) renderTerminalAccessoryBar(u *ui.Context, p theme.Palette, sess *Session) {
	ui.Row(u.Key("term-acc-bar")).FillWidth().MinHeight(44).Shrink(0).
		Background(p.SubSheet).BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle).
		Padding(4, 10).Gap(4).AlignItems(ui.Center).Children(func() {
		// Sticky Ctrl & Alt pinned on the left for one-hand thumb combos
		if mChip(u, p, "acc-ctrl", "Ctrl", c.StickyCtrl).MinHeight(34).Clicked() {
			c.ToggleStickyCtrl()
		}
		if mChip(u, p, "acc-alt", "Alt", c.StickyAlt).MinHeight(34).Clicked() {
			c.ToggleStickyAlt()
		}
		if mChip(u, p, "acc-cmd-bar", c.tr("命令"), c.TermCmdBarOpen).MinHeight(34).Clicked() {
			c.TermCmdBarOpen = !c.TermCmdBarOpen
		}
		ui.ScrollHorizontal(u.Key("term-acc-scroll")).Grow(1).Basis(0).MinWidth(0).Gap(4).AlignItems(ui.Center).Children(func() {
			for _, k := range mobileAccessoryKeys {
				k := k
				if mChip(u, p, "acc-"+k.id, k.label, false).MinHeight(34).Clicked() {
					c.SendBytesToActive(k.seq)
				}
			}
			if mChip(u, p, "acc-paste", c.tr("粘贴"), false).MinHeight(34).Clicked() {
				c.PasteClipboardToActive()
			}
			if mChip(u, p, "acc-copy", c.tr("复制"), false).MinHeight(34).Clicked() {
				c.CopySelectionFromActive()
			}
		})
	})
}

func (c *Controller) renderTerminalSnippetSheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.TermSnippetsOpen, c.tr("发送命令片段"), []float32{0.6, 0.85}, func() {
		if len(c.Snippets) == 0 {
			ui.Text(u, c.tr("暂无命令片段，可在工具页新建")).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		c.renderSnippetFilterChips(u, p, "tsn-flt")
		list := c.filteredSnippets("")
		if len(list) == 0 {
			ui.Text(u, c.tr("未找到匹配的命令片段")).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		for _, sn := range list {
			sn := sn
			btn := applyMobileCardPressMicro(u, ui.ButtonBase(u.Key("tsn-"+sn.ID)).FillWidth().Padding(10, 12).Radius(radiusInner).
				Background(p.SubSheet).Border(hairline, p.BorderSubtle).Label(sn.Title))
			btn.Children(func() {
				ui.Column(u).FillWidth().Gap(3).Children(func() {
					ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						if sn.Favorite {
							ui.Icon(u, theme.IconStar).FontSize(13).TextColor(p.Accent)
						}
						ui.Text(u, sn.Title).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
						mBadge(u, p, sn.Category, false, false)
					})
					ui.Text(u, sn.Template).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary).SingleLine().Ellipsis("…")
				})
			})
			if btn.Clicked() {
				c.TriggerSnippet(sn)
			}
		}
	})
	c.renderSnippetRunSheet(u, p)
}

func (c *Controller) renderBroadcastSheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.BroadcastSheetOpen, c.tr("广播目标设置"), []float32{0.62, 0.85}, func() {
		bcOn := c.BroadcastEnabled
		if mSwitchRow(u, p, "bc-enable-sw", c.tr("开启群发广播"), "", &bcOn) {
			c.SetBroadcastEnabled(bcOn)
		}
		connected := c.connectedSessions()
		if len(connected) == 0 {
			ui.Text(u, c.tr("暂无已连接的会话可广播")).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		ui.Row(u.Key("bc-actions-row")).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "bc-sel-all", c.tr("全选"), false).Grow(1).MinHeight(36).Clicked() {
				c.SelectAllBroadcastTargets()
			}
			if mSecondaryBtn(u, p, "bc-sel-clear", c.tr("清空"), false).Grow(1).MinHeight(36).Clicked() {
				c.ClearBroadcastTargets()
			}
		})
		for _, s := range connected {
			s := s
			selected := c.BroadcastTargets[s.ID]
			row := applyMobileCardPressMicro(u, ui.ButtonBase(u.Key("bc-sess-"+s.ID)).FillWidth().
				Padding(10, 12).Radius(radiusInner).Label(c.MaskText(s.Title, s.ConnCfg.Username)).AccessSelected(selected))
			if selected {
				row.Background(p.AccentSoft).Border(hairline, p.Accent)
			} else {
				row.Background(p.SubSheet).Border(hairline, p.BorderSubtle)
			}
			row.Children(func() {
				ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					boxBg, boxBorder := p.Island, p.BorderStrong
					if selected {
						boxBg, boxBorder = p.Accent, p.Accent
					}
					ui.Box(u).Size(18, 18).Radius(5).Background(boxBg).Border(hairline, boxBorder).Shrink(0).Center().Children(func() {
						if selected {
							ui.Icon(u, theme.IconCheck).FontSize(12).TextColor(u.Theme().AccentText)
						}
					})
					ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(u, c.MaskText(s.Title, s.ConnCfg.Username)).FontSize(fontBody).FontWeight(600).
							TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
						ui.Text(u, c.MaskEndpoint(s.ConnCfg)).FontSize(fontCaption).Font(theme.ContextMono(u)).
							TextColor(p.TextSecondary).SingleLine().Ellipsis("…")
					})
				})
			})
			if row.Clicked() {
				c.SetBroadcastTarget(s.ID, !selected)
			}
		}
	})
}

func (c *Controller) renderPendingPasteSheet(u *ui.Context, p theme.Palette) {
	pp := &c.PendingPaste
	c.mSheet(u, p, &pp.Open, c.tr("多行粘贴确认"), []float32{0.62, 0.85}, func() {
		ui.Text(u, c.trf("共 %d 行内容", pp.LineCount)).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary)
		ui.Scroll(u.Key("paste-preview-scroll")).FillWidth().MaxHeight(200).Radius(radiusInner).
			Background(p.SubSheet).Border(hairline, p.BorderSubtle).Children(func() {
			ui.Column(u).FillWidth().Padding(10, 12).Children(func() {
				ui.Text(u, pp.Text).FillWidth().FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary)
			})
		})
		mSwitchRow(u, p, "paste-strip-nl", c.tr("去除末尾换行"), "", &pp.StripTrailingNewline)
		ui.Row(u.Key("paste-actions")).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "paste-cancel", c.tr("取消"), false).Grow(1).Clicked() {
				c.CancelPendingPaste()
			}
			if mPrimaryBtn(u, p, "paste-confirm", c.tr("发送粘贴"), false).Grow(1).Clicked() {
				c.ConfirmPendingPaste()
			}
		})
	})
	if !pp.Open && pp.Text != "" {
		c.CancelPendingPaste()
	}
}

func (c *Controller) renderTerminalMoreSheet(u *ui.Context, p theme.Palette, sess *Session) {
	mobile.ActionSheet(u, &c.TermMoreOpen, mobile.ActionSheetOptions{
		Title:   c.MaskText(sess.Title, sess.ConnCfg.Username),
		Message: c.MaskEndpoint(sess.ConnCfg),
		Cancel:  c.tr("取消"),
	},
		mobile.Action{Label: c.tr("群发广播"), OnTap: func() {
			c.BroadcastSheetOpen = true
		}},
		mobile.Action{Label: c.tr("字体与排版"), OnTap: func() {
			c.TermDisplaySheetOpen = true
		}},
		mobile.Action{Label: c.tr("打开 SFTP 文件浏览"), OnTap: func() {
			c.SwitchTab(TabSFTP)
			if sess.SFTPSvc != nil {
				c.RefreshRemoteDir(sess, sess.RemoteCWD)
			}
		}},
		mobile.Action{Label: c.tr("查看主机实时监控"), OnTap: func() {
			c.SwitchTab(TabTools)
			c.SwitchToolTab(ToolMonitor)
			c.RefreshMonitorNow(sess)
		}},
		mobile.Action{Label: c.tr("粘贴剪贴板"), OnTap: c.PasteClipboardToActive},
		mobile.Action{Label: c.tr("复制选中文本"), OnTap: c.CopySelectionFromActive},
		mobile.Action{Label: c.tr("滚动到底部"), OnTap: func() {
			if sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "scrollBottom"})
			}
		}},
		mobile.Action{Label: c.tr("清空终端屏幕"), OnTap: func() {
			if sess.Bridge != nil {
				sess.Bridge.ClearBuffer()
			}
		}},
		mobile.Action{Label: c.tr("重新连接"), OnTap: func() { c.ReconnectSession(sess) }},
		mobile.Action{Label: c.tr("关闭当前会话"), Destructive: true, OnTap: func() { c.CloseSession(sess.ID) }},
	)
}

func (c *Controller) renderTerminalDisplaySheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.TermDisplaySheetOpen, c.tr("字体与排版"), []float32{0.62, 0.88}, func() {
		c.renderTerminalTypographyControls(u, p, "tdsp")
	})
}
