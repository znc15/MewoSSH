package mobileapp

import (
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
			ui.Text(u, "终端").FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary)
		})
		mEmptyState(u, p, theme.IconTerminal, "当前无活跃终端会话", "选择主机连接", func() {
			c.ActiveTab = TabHosts
			c.publishViewSnapshot()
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
					AlignItems(ui.Center).Shrink(0)
				if selected {
					pill.Background(p.Island).Border(hairline, p.BorderStrong)
				} else {
					pill.Background(p.SubSheet).Border(hairline, p.BorderSubtle)
				}
				pill.Children(func() {
					dotColor := p.TextMuted
					switch s.State {
					case SessionConnected:
						dotColor = p.Live
					case SessionDisconnected:
						dotColor = p.Vermilion
					case SessionConnecting:
						dotColor = p.Accent
					}
					ui.Box(u).Size(7, 7).Radius(4).Background(dotColor).Shrink(0)

					displayTitle := c.MaskText(s.Title, s.ConnCfg.Username)
					selBtn := ui.ButtonBase(u.Key("tsess-sel-"+s.ID)).Label("切换到 " + displayTitle)
					selBtn.Children(func() {
						ui.Text(u, displayTitle).FontSize(fontCaption).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
					})
					if selBtn.Clicked() {
						c.ActiveSessionID = s.ID
						c.publishViewSnapshot()
						c.syncStickyModifiers(s)
					}

					if s.RTTText != "" && selected {
						ui.Text(u, s.RTTText).FontSize(fontCaption).TextColor(p.TextMuted).SingleLine()
					}

					closeBtn := ui.ButtonBase(u.Key("tsess-close-"+s.ID)).Size(24, 24).Radius(6).Label("关闭 " + displayTitle)
					closeBtn.Children(func() {
						ui.Icon(u, theme.IconClose).FontSize(13).TextColor(p.TextMuted)
					})
					if closeBtn.Clicked() {
						c.CloseSession(s.ID)
					}
				})
			}
		})

		if mIconBtn(u, p, "term-search-toggle", "终端查找", theme.IconSearch, c.TermSearchOpen).Clicked() {
			c.TermSearchOpen = !c.TermSearchOpen
			if !c.TermSearchOpen && sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "searchClear"})
			}
		}
		if mIconBtn(u, p, "term-snippets-btn", "快捷片段", theme.IconSnippet, c.TermSnippetsOpen).Clicked() {
			c.TermSnippetsOpen = true
		}
		if mIconBtn(u, p, "term-more-btn", "更多终端操作", theme.IconCommand, c.TermMoreOpen).Clicked() {
			c.TermMoreOpen = true
		}
	})

	// Optional terminal search bar
	if c.TermSearchOpen {
		ui.Row(u.Key("term-search-bar")).FillWidth().Padding(6, 10).Gap(6).AlignItems(ui.Center).
			Background(p.Island).BorderWidth(0, 0, hairline, 0).BorderColor(p.BorderSubtle).Children(func() {
			in := ui.TextInput(u.Key("term-search-in"), &c.TermSearchQuery).Grow(1).MinWidth(0).MinHeight(38).
				Placeholder("在终端输出中搜索").Label("终端搜索").Radius(radiusInner).
				Border(hairline, p.BorderStrong).Background(p.SubSheet).FontSize(fontBody)
			if in.Changed() && sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "searchNext", Query: c.TermSearchQuery, Incremental: true})
			}
			if mSecondaryBtn(u, p, "term-find-prev", "上一个", false).MinHeight(38).Clicked() && sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "searchPrev", Query: c.TermSearchQuery})
			}
			if mSecondaryBtn(u, p, "term-find-next", "下一个", false).MinHeight(38).Clicked() && sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "searchNext", Query: c.TermSearchQuery})
			}
		})
	}

	// Main terminal viewport (WebView with xterm.js) or connecting/disconnected status banner
	ui.Box(u.Key("term-viewport-"+sess.ID)).FillWidth().Grow(1).Basis(0).MinHeight(0).Background(p.Island).Children(func() {
		if sess.WebView != nil {
			ui.WebView(u.Key("term-wv-"+sess.ID), sess.WebView).Fill()
		} else {
			// Headless test or WebView initialization fallback
			ui.Column(u).Fill().Padding(14).Gap(8).Children(func() {
				ui.Text(u, c.MaskText(sess.Title, sess.ConnCfg.Username)+"  "+c.MaskEndpoint(sess.ConnCfg)).FontSize(fontCaption).
					Font(theme.ContextMono(u)).TextColor(p.TextMuted)
				if sess.WebViewError != "" {
					ui.Text(u, "终端渲染器不可用："+c.MaskText(sess.WebViewError, sess.ConnCfg.Username)).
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

		// Connecting / Disconnected overlay banner
		if sess.State == SessionConnecting {
			ui.Row(u.Key("term-conn-banner")).Absolute().Top(12).Left(12).Right(12).
				Padding(10, 12).Radius(radiusCard).Background(p.Dock).Border(hairline, p.BorderStrong).
				AlignItems(ui.Center).Gap(10).Children(func() {
				ui.Spinner(u).Size(16, 16)
				ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(u, sess.StepText).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary).SingleLine()
					ui.Text(u, c.MaskEndpoint(sess.ConnCfg)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
				})
				if mSecondaryBtn(u, p, "term-cancel-dial", "取消", false).MinHeight(34).Clicked() {
					c.CloseSession(sess.ID)
				}
			})
		} else if sess.State == SessionDisconnected {
			ui.Column(u.Key("term-disc-banner")).Absolute().Top(12).Left(12).Right(12).
				Padding(12).Radius(radiusCard).Background(p.Dock).Border(hairline, p.Vermilion).Gap(8).Children(func() {
				ui.Text(u, "连接已断开").FontSize(fontBody).FontWeight(600).TextColor(p.Vermilion)
				if sess.ErrorMsg != "" {
					ui.Text(u, c.MaskText(sess.ErrorMsg, sess.ConnCfg.Username)).FontSize(fontCaption).TextColor(p.TextSecondary).MaxLines(3)
				} else if sess.StepText != "" {
					ui.Text(u, sess.StepText).FontSize(fontCaption).TextColor(p.TextSecondary)
				}
				ui.Row(u).FillWidth().Gap(8).Children(func() {
					if mPrimaryBtn(u, p, "term-reconnect", "立即重连", false).Grow(1).MinHeight(38).Clicked() {
						c.ReconnectSession(sess)
					}
					if mSecondaryBtn(u, p, "term-close-disc", "关闭", false).MinHeight(38).Clicked() {
						c.CloseSession(sess.ID)
					}
				})
			})
		}
	})

	// Mobile accessory key bar directly above the soft keyboard / bottom nav
	c.renderTerminalAccessoryBar(u, p, sess)

	// Quick snippet picker sheet & More terminal actions sheet
	c.renderTerminalSnippetSheet(u, p)
	c.renderTerminalMoreSheet(u, p, sess)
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
		ui.ScrollHorizontal(u.Key("term-acc-scroll")).Grow(1).Basis(0).MinWidth(0).Gap(4).AlignItems(ui.Center).Children(func() {
			for _, k := range mobileAccessoryKeys {
				k := k
				if mChip(u, p, "acc-"+k.id, k.label, false).MinHeight(34).Clicked() {
					c.SendBytesToActive(k.seq)
				}
			}
			if mChip(u, p, "acc-paste", "粘贴", false).MinHeight(34).Clicked() {
				c.PasteClipboardToActive()
			}
			if mChip(u, p, "acc-copy", "复制", false).MinHeight(34).Clicked() {
				c.CopySelectionFromActive()
			}
		})
	})
}

func (c *Controller) renderTerminalSnippetSheet(u *ui.Context, p theme.Palette) {
	mSheet(u, p, &c.TermSnippetsOpen, "发送命令片段", []float32{0.6, 0.85}, func() {
		if len(c.Snippets) == 0 {
			ui.Text(u, "暂无命令片段，可在工具页新建").FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		for _, sn := range c.Snippets {
			sn := sn
			btn := ui.ButtonBase(u.Key("tsn-"+sn.ID)).FillWidth().Padding(10, 12).Radius(radiusInner).
				Background(p.SubSheet).Border(hairline, p.BorderSubtle).Label(sn.Title)
			btn.Children(func() {
				ui.Column(u).FillWidth().Gap(3).Children(func() {
					ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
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

func (c *Controller) renderTerminalMoreSheet(u *ui.Context, p theme.Palette, sess *Session) {
	mobile.ActionSheet(u, &c.TermMoreOpen, mobile.ActionSheetOptions{
		Title:   c.MaskText(sess.Title, sess.ConnCfg.Username),
		Message: c.MaskEndpoint(sess.ConnCfg),
		Cancel:  "取消",
	},
		mobile.Action{Label: "打开 SFTP 文件浏览", OnTap: func() {
			c.ActiveTab = TabSFTP
			c.publishViewSnapshot()
			if sess.SFTPSvc != nil {
				c.RefreshRemoteDir(sess, sess.RemoteCWD)
			}
		}},
		mobile.Action{Label: "查看主机实时监控", OnTap: func() {
			c.ActiveTab = TabTools
			c.ActiveToolTab = ToolMonitor
			c.publishViewSnapshot()
			c.RefreshMonitorNow(sess)
		}},
		mobile.Action{Label: "粘贴剪贴板", OnTap: c.PasteClipboardToActive},
		mobile.Action{Label: "复制选中文本", OnTap: c.CopySelectionFromActive},
		mobile.Action{Label: "滚动到底部", OnTap: func() {
			if sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "scrollBottom"})
			}
		}},
		mobile.Action{Label: "清空终端屏幕", OnTap: func() {
			if sess.Bridge != nil {
				sess.Bridge.ClearBuffer()
			}
		}},
		mobile.Action{Label: "重新连接", OnTap: func() { c.ReconnectSession(sess) }},
		mobile.Action{Label: "关闭当前会话", Destructive: true, OnTap: func() { c.CloseSession(sess.ID) }},
	)
}
