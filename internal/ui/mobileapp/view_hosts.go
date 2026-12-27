package mobileapp

import (
	"fmt"
	"slices"
	"strconv"
	"strings"

	"mewossh/assets"
	"mewossh/internal/core"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
)

func (c *Controller) renderHostsTab(u *ui.Context, p theme.Palette) {
	// Top bar
	ui.Row(u.Key("hosts-topbar")).FillWidth().MinHeight(54).Padding(6, 12, 6, 16).Gap(8).AlignItems(ui.Center).
		Background(p.Chassis).Children(func() {
		ui.Image(u, assets.AppLogo()).Size(24, 24).Fit(ui.Contain).Shrink(0)
		title := "MewoSSH"
		ink := p.TextPrimary
		if c.Prefs.PrivacyMask {
			title = c.tr("已脱敏")
			ink = p.Vermilion
		}
		ui.Text(u, title).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(ink).SingleLine()

		eyeIcon := theme.IconEye
		if c.Prefs.PrivacyMask {
			eyeIcon = theme.IconEyeOff
		}
		if mIconBtn(u, p, "hosts-privacy", c.tr("隐私模式"), eyeIcon, c.Prefs.PrivacyMask).Clicked() {
			c.Prefs.PrivacyMask = !c.Prefs.PrivacyMask
			c.SavePrefs()
		}
		if mIconBtn(u, p, "hosts-quick", c.tr("快速连接"), theme.IconZap, c.QuickConnectOpen).Clicked() {
			c.QuickConnectOpen = true
			c.QuickConnectErr = ""
		}
		if mIconBtn(u, p, "hosts-import", c.tr("导入"), theme.IconDownload, c.MultiImport.Open).Clicked() {
			c.OpenMultiImportSheet()
		}
		if mIconBtn(u, p, "hosts-add", c.tr("新建主机"), theme.IconPlus, false).Clicked() {
			c.OpenNewHostForm()
		}
	})

	// Search bar
	ui.Row(u.Key("hosts-search-row")).FillWidth().Padding(0, 12, 8, 12).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.TextInput(u.Key("hosts-search"), &c.HostSearch).FillWidth().MinHeight(42).
			Placeholder(c.tr("搜索主机名、地址、分组或标签")).Label(c.tr("搜索主机")).
			Keyboard(ui.KeyboardSearch).Radius(radiusInner).Border(hairline, p.BorderStrong).
			Background(p.Island).FontSize(fontBody)
	})

	// Folder filter & folder management bar
	folderItems := orderedFolderItems(c.Folders, c.Connections)
	ui.ScrollHorizontal(u.Key("hosts-folder-chips")).FillWidth().Shrink(0).Padding(0, 12, 8, 12).Gap(6).Children(func() {
		if mChip(u, p, "fld-all", fmt.Sprintf("%s (%d)", c.tr("全部"), len(c.Connections)), c.SelectedFolderID == "").Clicked() {
			c.SelectedFolderID = ""
		}
		for _, item := range folderItems {
			item := item
			lbl := fmt.Sprintf("%s (%d)", item.PathLabel, item.HostCount)
			if mChip(u, p, "fld-item-"+item.Folder.ID, lbl, c.SelectedFolderID == item.Folder.ID).Clicked() {
				if c.SelectedFolderID == item.Folder.ID {
					c.SelectedFolderID = ""
				} else {
					c.SelectedFolderID = item.Folder.ID
				}
			}
		}
		if mChip(u, p, "fld-manage", c.tr("文件夹"), c.FolderSheetOpen).Clicked() {
			c.FolderSheetOpen = true
		}
	})

	// Group & tag filter chips
	groups, tags := c.collectHostGroupsAndTags()
	if len(groups) > 0 || len(tags) > 0 {
		ui.ScrollHorizontal(u.Key("hosts-filter-chips")).FillWidth().Shrink(0).Padding(0, 12, 8, 12).Gap(6).Children(func() {
			if mChip(u, p, "grp-all", c.tr("全部"), c.SelectedGroup == "" && c.SelectedTag == "").Clicked() {
				c.SelectedGroup = ""
				c.SelectedTag = ""
			}
			for _, g := range groups {
				g := g
				if mChip(u, p, "grp-item-"+g, g, c.SelectedGroup == g).Clicked() {
					if c.SelectedGroup == g {
						c.SelectedGroup = ""
					} else {
						c.SelectedGroup = g
					}
				}
			}
			for _, tag := range tags {
				tag := tag
				if mChip(u, p, "tag-"+tag, "#"+tag, c.SelectedTag == tag).Clicked() {
					if c.SelectedTag == tag {
						c.SelectedTag = ""
					} else {
						c.SelectedTag = tag
					}
				}
			}
		})
	}

	// Host list
	filtered := c.filteredConnections()
	if len(filtered) == 0 {
		if len(c.Connections) == 0 {
			mEmptyState(u, p, theme.IconServer, c.tr("暂无主机配置"), c.tr("新建主机"), c.OpenNewHostForm)
		} else {
			mEmptyState(u, p, theme.IconSearch, c.tr("未找到匹配的主机"), c.tr("清除筛选"), func() {
				c.HostSearch = ""
				c.SelectedFolderID = ""
				c.SelectedGroup = ""
				c.SelectedTag = ""
			})
		}
	} else {
		ui.Scroll(u.Key("hosts-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(2, 12, 16, 12).Gap(8).Children(func() {
				for idx, conn := range filtered {
					conn := conn
					c.renderHostCard(u, p, conn, idx)
				}
			})
		})
	}

	c.renderQuickConnectSheet(u, p)
	c.renderHostFormSheet(u, p)
	c.renderHostActionSheet(u, p)
	c.renderFolderManagerSheet(u, p)
	c.renderMultiImportSheet(u, p)
}

func (c *Controller) renderHostCard(u *ui.Context, p theme.Palette, conn core.Connection, idx int) {
	isLive := false
	isDialing := false
	for _, s := range c.Sessions {
		if s.ConnCfg.ID != conn.ID {
			continue
		}
		switch s.State {
		case SessionConnected:
			isLive = true
		case SessionConnecting:
			isDialing = true
		}
	}
	displayName := c.MaskText(conn.Name, conn.Username)

	card := ui.Row(u.Key("host-card-"+conn.ID)).FillWidth().Padding(8, 8, 8, 12).Gap(6).Radius(radiusCard).
		Background(p.Island).Border(hairline, p.BorderIsland).AlignItems(ui.Center)
	if !u.Preferences().ReduceMotion {
		card.Transition(theme.TransListItem(idx))
	}
	card.Children(func() {
		mainBtn := applyMobileCardPressMicro(u, ui.ButtonBase(u.Key("host-open-"+conn.ID)).Grow(1).MinWidth(0).Padding(4, 4, 4, 0).
			Radius(radiusInner).Label(c.tr("连接")+" "+displayName))
		mainBtn.Children(func() {
			ui.Row(u).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				dotBg := p.SubSheet
				iconInk := p.TextSecondary
				if isLive {
					dotBg = p.LiveSoft
					iconInk = p.Live
				} else if isDialing {
					dotBg = p.AccentSoft
					iconInk = p.Accent
				}
				ui.Box(u).Size(40, 40).Radius(radiusInner).Background(dotBg).Shrink(0).Center().Children(func() {
					ui.Icon(u, theme.IconServer).FontSize(18).TextColor(iconInk)
				})

				ui.Column(u).Grow(1).MinWidth(0).Gap(3).Children(func() {
					ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
						ui.Text(u, displayName).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).
							TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
						if conn.Favorite {
							ui.Icon(u, theme.IconStar).FontSize(14).TextColor(p.Accent)
						}
						if isDialing && !isLive {
							ui.Row(u.Key("host-dialing-"+conn.ID)).Padding(2, 8).Gap(4).Radius(6).Background(p.AccentSoft).
								Shrink(0).AlignItems(ui.Center).Children(func() {
								ui.Spinner(u.Key("host-spin-" + conn.ID)).Size(11, 11).TextColor(p.Accent)
								ui.Text(u, c.tr("连接中")).FontSize(fontCaption).FontWeight(500).TextColor(p.Accent).SingleLine()
							})
						} else if isLive {
							mBadge(u, p, c.tr("已连接"), true, false)
						}
					})
					ui.Text(u, c.MaskEndpoint(conn)).FontSize(fontCaption).Font(theme.ContextMono(u)).
						TextColor(p.TextSecondary).SingleLine().Ellipsis("…")

					if conn.GroupName != "" || len(conn.JumpChain) > 0 || conn.ProxyID != "" || len(conn.Tags) > 0 {
						ui.Row(u).FillWidth().Gap(4).Wrap().Children(func() {
							if conn.GroupName != "" {
								mBadge(u, p, conn.GroupName, false, false)
							}
							if len(conn.JumpChain) > 0 {
								mBadge(u, p, c.trf("%d 跳", len(conn.JumpChain)), true, false)
							}
							if conn.ProxyID != "" {
								mBadge(u, p, c.tr("代理"), false, false)
							}
							for _, tag := range conn.Tags {
								mBadge(u, p, "#"+tag, false, false)
							}
						})
					}
				})
			})
		})

		moreBtn := mIconBtn(u, p, "host-more-"+conn.ID, c.tr("更多操作"), theme.IconEdit, false)
		if moreBtn.Clicked() {
			cp := conn
			c.HostActionTarget = &cp
			c.HostActionOpen = true
		}

		if mainBtn.LongPressed() {
			cp := conn
			c.HostActionTarget = &cp
			c.HostActionOpen = true
		} else if mainBtn.Clicked() {
			c.ConnectHost(conn)
		}
	})
}

func (c *Controller) renderHostActionSheet(u *ui.Context, p theme.Palette) {
	if c.HostActionTarget == nil {
		return
	}
	conn := *c.HostActionTarget
	favLabel := c.tr("设为收藏")
	if conn.Favorite {
		favLabel = c.tr("取消收藏")
	}
	mobile.ActionSheet(u, &c.HostActionOpen, mobile.ActionSheetOptions{
		Title:   c.MaskText(conn.Name, conn.Username),
		Message: c.MaskEndpoint(conn),
		Cancel:  c.tr("取消"),
	},
		mobile.Action{Label: c.tr("连接终端"), OnTap: func() { c.ConnectHost(conn) }},
		mobile.Action{Label: c.tr("新建同主机连接"), OnTap: func() { c.ConnectHostNewSession(conn) }},
		mobile.Action{Label: c.tr("编辑配置"), OnTap: func() { c.OpenEditHostForm(conn) }},
		mobile.Action{Label: favLabel, OnTap: func() { c.ToggleHostFavorite(conn) }},
		mobile.Action{Label: c.tr("克隆主机"), OnTap: func() { c.CloneConnection(conn) }},
		mobile.Action{Label: c.tr("删除主机"), Destructive: true, OnTap: func() { c.DeleteConnection(conn.ID) }},
	)
}

func (c *Controller) renderQuickConnectSheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.QuickConnectOpen, c.tr("快速连接"), []float32{0.48}, func() {
		in := mField(u, p, "qc-input", c.tr("连接命令或地址"), &c.QuickConnectInput, c.tr("root@192.168.1.10:2222 或 ssh -p 2222 -J bastion user@host"), false)
		in.Autocorrect(false).Capitalize(ui.CapitalizeNone).ReturnKey(ui.ReturnGo)
		if c.QuickConnectErr != "" {
			ui.Text(u, c.QuickConnectErr).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if in.Submitted() || mPrimaryBtn(u, p, "qc-go", c.tr("立即连接"), false).FillWidth().Clicked() {
			if err := c.ConnectQuick(c.QuickConnectInput); err != nil {
				c.QuickConnectErr = err.Error()
			}
		}
	})
}

func (c *Controller) renderHostFormSheet(u *ui.Context, p theme.Palette) {
	f := &c.HostForm
	title := c.tr("新建主机")
	if f.EditingID != "" {
		title = c.tr("编辑主机")
	}
	c.mSheet(u, p, &f.Open, title, []float32{0.88}, func() {
		mField(u, p, "hf-name", c.tr("名称"), &f.Name, c.tr("生产节点 01"), false)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(3).MinWidth(0).Children(func() {
				mField(u, p, "hf-host", c.tr("主机地址"), &f.Host, c.tr("10.0.0.1 或 example.com"), false).
					Autocorrect(false).Capitalize(ui.CapitalizeNone)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "hf-port", c.tr("端口"), &f.Port, "22", false).Keyboard(ui.KeyboardNumber)
			})
		})
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "hf-user", c.tr("用户名"), &f.Username, "root", false).
					Autocorrect(false).Capitalize(ui.CapitalizeNone)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "hf-group", c.tr("分组"), &f.GroupName, c.tr("默认分组"), false)
			})
		})

		folderItems := orderedFolderItems(c.Folders, c.Connections)
		if len(folderItems) > 0 {
			ui.Text(u, c.tr("所属文件夹")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			ui.ScrollHorizontal(u.Key("hf-folder-pick")).FillWidth().Gap(6).Children(func() {
				if mChip(u, p, "hf-fld-none", c.tr("无文件夹"), f.FolderID == "").Clicked() {
					f.FolderID = ""
				}
				for _, item := range folderItems {
					item := item
					if mChip(u, p, "hf-fld-"+item.Folder.ID, item.PathLabel, f.FolderID == item.Folder.ID).Clicked() {
						f.FolderID = item.Folder.ID
					}
				}
			})
		}

		mSectionTitle(u, p, c.tr("身份认证"))
		mSegmented(u, p, "hf-auth-seg", []string{c.tr("SSH 密钥"), c.tr("密码"), "Agent"}, &f.AuthTypeIdx)

		if f.AuthTypeIdx == 0 {
			if len(c.SSHKeys) == 0 {
				ui.Text(u, c.tr("密钥库暂无私钥，可在工具页生成或导入")).FontSize(fontCaption).TextColor(p.TextMuted)
			} else {
				ui.ScrollHorizontal(u.Key("hf-key-pick")).FillWidth().Gap(6).Children(func() {
					for _, k := range c.SSHKeys {
						k := k
						if mChip(u, p, "hf-k-"+k.ID, k.Name, f.SelectedKeyID == k.ID).Clicked() {
							f.SelectedKeyID = k.ID
						}
					}
				})
			}
		}
		if f.AuthTypeIdx == 1 {
			mField(u, p, "hf-pass", c.tr("密码"), &f.PasswordInput, c.tr("留空保持原密码或连接时询问"), true)
		}

		mField(u, p, "hf-totp", c.tr("TOTP 密钥"), &f.TOTPSeedInput, c.tr("Base32 密钥，留空保持不变"), true).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)

		mSectionTitle(u, p, c.tr("路由与高级选项"))
		mField(u, p, "hf-jump", c.tr("跳板机链"), &f.JumpChainText, c.tr("逗号分隔，如 bastion, ops@relay:2222"), false).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)

		if len(c.Proxies) > 0 {
			ui.Text(u, c.tr("出站代理")).FontSize(fontCaption).TextColor(p.TextSecondary)
			ui.ScrollHorizontal(u.Key("hf-proxy-pick")).FillWidth().Gap(6).Children(func() {
				if mChip(u, p, "hf-prx-none", c.tr("直连"), f.ProxyID == "").Clicked() {
					f.ProxyID = ""
				}
				for _, prx := range c.Proxies {
					prx := prx
					if mChip(u, p, "hf-prx-"+prx.ID, prx.Name, f.ProxyID == prx.ID).Clicked() {
						f.ProxyID = prx.ID
					}
				}
			})
		}

		mField(u, p, "hf-tags", c.tr("标签"), &f.TagsText, c.tr("逗号分隔，如 prod, hk"), false)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(2).MinWidth(0).Children(func() {
				mField(u, p, "hf-dir", c.tr("初始目录"), &f.InitialDir, "/var/www", false).
					Autocorrect(false).Capitalize(ui.CapitalizeNone)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "hf-ka", c.tr("保活秒数"), &f.KeepAliveSec, strconv.Itoa(c.Prefs.DefaultKeepAliveSec), false).Keyboard(ui.KeyboardNumber)
			})
		})

		mSwitchRow(u, p, "hf-fav", c.tr("收藏置顶"), "", &f.Favorite)
		mSwitchRow(u, p, "hf-mon", c.tr("启用主机监控"), "", &f.MonitorOn)
		mSwitchRow(u, p, "hf-legacy", c.tr("允许老旧加密算法"), "", &f.LegacyCrypto)

		if f.Testing || f.TestMsg != "" {
			statusInk := p.Vermilion
			if f.Testing {
				statusInk = p.TextSecondary
			} else if f.TestOK {
				statusInk = p.Live
			}
			ui.Row(u.Key("hf-test-status")).FillWidth().Padding(8, 10).Gap(8).Radius(radiusInner).
				Background(p.SubSheet).Border(hairline, p.BorderSubtle).AlignItems(ui.Center).Children(func() {
				if f.Testing {
					ui.Spinner(u.Key("hf-test-spin")).Size(14, 14).TextColor(p.Accent)
					ui.Text(u, c.tr("测试中…")).FontSize(fontCaption).TextColor(statusInk)
				} else {
					icon := theme.IconAlert
					if f.TestOK {
						icon = theme.IconCheck
					}
					ui.Icon(u, icon).FontSize(14).TextColor(statusInk)
					ui.Text(u, f.TestMsg).Grow(1).MinWidth(0).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(statusInk).MaxLines(3)
				}
			})
		}

		if f.ErrorMsg != "" {
			ui.Text(u, f.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		busy := f.Testing || f.Saving
		testLabel := c.tr("测试连接")
		if f.Testing {
			testLabel = c.tr("测试中…")
		}
		ui.Row(u.Key("hf-actions-row1")).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "hf-test", testLabel, busy).Grow(1).Clicked() {
				c.TestHostFormConnectionAsync()
			}
			if mSecondaryBtn(u, p, "hf-save", c.tr("保存主机"), busy).Grow(1).Clicked() {
				_ = c.SaveHostForm()
			}
		})
		if mPrimaryBtn(u, p, "hf-save-connect", c.tr("保存并连接"), busy).FillWidth().Clicked() {
			_, _ = c.SaveHostFormAndConnect()
		}
	})
	if !f.Open {
		c.cancelHostFormTest()
		f.PasswordInput = ""
		f.TOTPSeedInput = ""
	}
}

func (c *Controller) renderFolderManagerSheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.FolderSheetOpen, c.tr("文件夹管理"), []float32{0.72, 0.9}, func() {
		if mPrimaryBtn(u, p, "fld-new-btn", c.tr("新建文件夹"), false).FillWidth().Clicked() {
			c.OpenNewFolderForm("")
		}
		items := orderedFolderItems(c.Folders, c.Connections)
		if len(items) == 0 {
			ui.Text(u, c.tr("暂无文件夹")).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		for _, item := range items {
			item := item
			indent := float32((item.Depth - 1) * 14)
			ui.Row(u.Key("fld-row-"+item.Folder.ID)).FillWidth().Padding(0, 0, 0, indent).Children(func() {
				mCard(u.Key("fld-card-"+item.Folder.ID), p, func() {
					ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Icon(u, theme.IconFolder).FontSize(16).TextColor(p.Accent)
						ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Text(u, item.Folder.Name).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
							if item.Depth > 1 {
								ui.Text(u, item.PathLabel).FontSize(fontCaption).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
							}
						})
						mBadge(u, p, itoa(item.HostCount), false, false)
					})
					ui.Row(u).FillWidth().Gap(6).Children(func() {
						if item.Depth < maxFolderDepth {
							if mSecondaryBtn(u, p, "fld-sub-"+item.Folder.ID, c.tr("新建文件夹"), false).MinHeight(34).Grow(1).Clicked() {
								c.OpenNewFolderForm(item.Folder.ID)
							}
						}
						if mSecondaryBtn(u, p, "fld-edit-"+item.Folder.ID, c.tr("编辑"), false).MinHeight(34).Clicked() {
							c.OpenEditFolderForm(item.Folder)
						}
						if mDangerBtn(u, p, "fld-del-"+item.Folder.ID, c.tr("删除"), false).MinHeight(34).Clicked() {
							c.DeleteFolder(item.Folder.ID)
						}
					})
				})
			})
		}
	})

	ff := &c.FolderForm
	formTitle := c.tr("新建文件夹")
	if ff.EditingID != "" {
		formTitle = c.tr("编辑文件夹")
	}
	c.mSheet(u, p, &ff.Open, formTitle, []float32{0.58}, func() {
		mField(u, p, "ffld-name", c.tr("文件夹名称"), &ff.Name, c.tr("生产环境"), false)
		ui.Text(u, c.tr("父文件夹")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		subHeight := 1
		var disallowed map[string]bool
		if ff.EditingID != "" {
			subHeight = folderSubtreeHeight(c.Folders, ff.EditingID)
			disallowed = folderDescendantSet(c.Folders, ff.EditingID)
		}
		ui.ScrollHorizontal(u.Key("ffld-parent-pick")).FillWidth().Gap(6).Children(func() {
			if mChip(u, p, "ffld-p-root", c.tr("根目录"), ff.ParentID == "").Clicked() {
				ff.ParentID = ""
			}
			for _, item := range orderedFolderItems(c.Folders, c.Connections) {
				item := item
				if disallowed[item.Folder.ID] || item.Depth+subHeight > maxFolderDepth {
					continue
				}
				if mChip(u, p, "ffld-p-"+item.Folder.ID, item.PathLabel, ff.ParentID == item.Folder.ID).Clicked() {
					ff.ParentID = item.Folder.ID
				}
			}
		})
		if ff.ErrorMsg != "" {
			ui.Text(u, ff.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "ffld-save", c.tr("保存"), false).FillWidth().Clicked() {
			_ = c.SaveFolderForm()
		}
	})
}

func (c *Controller) renderMultiImportSheet(u *ui.Context, p theme.Palette) {
	m := &c.MultiImport
	c.mSheet(u, p, &m.Open, c.tr("批量导入主机"), []float32{0.84, 0.94}, func() {
		mSegmented(u, p, "imp-mode-seg", []string{c.tr("粘贴配置文本"), c.tr("从文件选择")}, &m.InputMode)

		ui.Text(u, c.tr("来源格式")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
		ui.ScrollHorizontal(u.Key("imp-kind-chips")).FillWidth().Gap(6).Children(func() {
			for _, opt := range mobileImportKindOptions {
				opt := opt
				if mChip(u, p, "imp-kind-"+string(opt.kind), c.tr(opt.label), m.Kind == opt.kind).Clicked() {
					m.Kind = opt.kind
				}
			}
		})

		folderItems := orderedFolderItems(c.Folders, c.Connections)
		if len(folderItems) > 0 {
			ui.Text(u, c.tr("导入目标文件夹")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			ui.ScrollHorizontal(u.Key("imp-folder-chips")).FillWidth().Gap(6).Children(func() {
				if mChip(u, p, "imp-fld-none", c.tr("无文件夹"), m.TargetFolderID == "").Clicked() {
					m.TargetFolderID = ""
				}
				for _, item := range folderItems {
					item := item
					if mChip(u, p, "imp-fld-"+item.Folder.ID, item.PathLabel, m.TargetFolderID == item.Folder.ID).Clicked() {
						m.TargetFolderID = item.Folder.ID
					}
				}
			})
		}

		if m.InputMode == 0 {
			ui.TextArea(u.Key("imp-paste-ta"), &m.PasteText).FillWidth().Height(124).
				Placeholder("Host prod\n  HostName 10.0.0.1\n  User root\n  Port 22").
				Font(theme.ContextMono(u)).FontSize(fontCaption).Radius(radiusInner).
				Border(hairline, p.BorderStrong).Background(p.SubSheet).Label(c.tr("粘贴配置文本"))
			parseLabel := c.tr("解析配置")
			if m.Scanning {
				parseLabel = c.tr("解析中…")
			}
			if mSecondaryBtn(u, p, "imp-parse-btn", parseLabel, m.busy()).FillWidth().Clicked() {
				c.ScanMultiImportPasteAsync(m.PasteText, m.Kind)
			}
		} else {
			if mSecondaryBtn(u, p, "imp-pick-file-btn", c.tr("选择配置文件"), m.busy()).FillWidth().Clicked() {
				c.PickMultiImportFileAsync(m.Kind)
			}
			if m.SourcePath != "" {
				ui.Text(u, c.MaskText(m.SourcePath)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
			}
		}

		if m.ErrorMsg != "" {
			ui.Text(u, m.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}

		if len(m.Sessions) > 0 {
			selCount := c.MultiImportSelectedCount()
			ui.Row(u.Key("imp-sel-bar")).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
				ui.Text(u, c.trf("已选 %d / %d 项", selCount, len(m.Sessions))).Grow(1).MinWidth(0).
					FontSize(fontCaption).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
				if mChip(u, p, "imp-sel-all", c.tr("全选"), false).MinHeight(32).Clicked() {
					c.MultiImportSelectAll()
				}
				if mChip(u, p, "imp-sel-inv", c.tr("反选"), false).MinHeight(32).Clicked() {
					c.MultiImportInvertSelection()
				}
			})

			for i, item := range m.Sessions {
				idx := i
				checked := idx < len(m.Selected) && m.Selected[idx]
				conn := item.ToConnection()
				row := applyMobileCardPressMicro(u, ui.ButtonBase(u.Key("imp-row-"+itoa(idx))).FillWidth().
					Padding(8, 10).Radius(radiusInner).Label(conn.Name).AccessSelected(checked))
				if checked {
					row.Background(p.AccentSoft).Border(hairline, p.Accent)
				} else {
					row.Background(p.SubSheet).Border(hairline, p.BorderSubtle)
				}
				row.Children(func() {
					ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						boxBg, boxBorder := p.Island, p.BorderStrong
						if checked {
							boxBg, boxBorder = p.Accent, p.Accent
						}
						ui.Box(u).Size(18, 18).Radius(5).Background(boxBg).Border(hairline, boxBorder).Shrink(0).Center().Children(func() {
							if checked {
								ui.Icon(u, theme.IconCheck).FontSize(12).TextColor(u.Theme().AccentText)
							}
						})
						ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
								ui.Text(u, c.MaskText(conn.Name, conn.Username)).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).
									TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
								mBadge(u, p, c.tr(importAuthLabel(conn.AuthType)), false, false)
							})
							ui.Text(u, c.MaskEndpoint(conn)).FontSize(fontCaption).Font(theme.ContextMono(u)).
								TextColor(p.TextSecondary).SingleLine().Ellipsis("…")
						})
					})
				})
				if row.Clicked() && idx < len(m.Selected) {
					m.Selected[idx] = !m.Selected[idx]
				}
			}

			importLabel := c.trf("确认导入 (%d)", selCount)
			if m.Importing {
				importLabel = c.tr("导入中…")
			}
			if mPrimaryBtn(u, p, "imp-confirm-btn", importLabel, m.busy() || selCount == 0).FillWidth().Clicked() {
				c.ConfirmMultiImportAsync()
			}
		}
	})
	if !m.Open && !m.busy() {
		m.PasteText = ""
	}
}

func importAuthLabel(auth core.AuthMethod) string {
	switch auth {
	case core.AuthKey:
		return "SSH 密钥"
	case core.AuthPassword:
		return "密码"
	default:
		return "Agent"
	}
}

func (c *Controller) collectHostGroupsAndTags() (groups, tags []string) {
	gSeen := map[string]bool{}
	tSeen := map[string]bool{}
	for _, conn := range c.Connections {
		if g := strings.TrimSpace(conn.GroupName); g != "" && !gSeen[g] {
			gSeen[g] = true
			groups = append(groups, g)
		}
		for _, t := range conn.Tags {
			if t = strings.TrimSpace(t); t != "" && !tSeen[t] {
				tSeen[t] = true
				tags = append(tags, t)
			}
		}
	}
	slices.Sort(groups)
	slices.Sort(tags)
	return groups, tags
}

func (c *Controller) filteredConnections() []core.Connection {
	q := strings.ToLower(strings.TrimSpace(c.HostSearch))
	var folderSet map[string]bool
	if c.SelectedFolderID != "" {
		folderSet = folderDescendantSet(c.Folders, c.SelectedFolderID)
	}
	out := make([]core.Connection, 0, len(c.Connections))
	for _, conn := range c.Connections {
		if folderSet != nil && !folderSet[conn.FolderID] {
			continue
		}
		if c.SelectedGroup != "" && conn.GroupName != c.SelectedGroup {
			continue
		}
		if c.SelectedTag != "" && !slices.Contains(conn.Tags, c.SelectedTag) {
			continue
		}
		if q != "" {
			hay := strings.ToLower(conn.Name + " " + conn.Host + " " + conn.Username + " " + conn.GroupName + " " + strings.Join(conn.Tags, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, conn)
	}
	slices.SortStableFunc(out, func(a, b core.Connection) int {
		if a.Favorite != b.Favorite {
			if a.Favorite {
				return -1
			}
			return 1
		}
		if a.LastConnectedAt != b.LastConnectedAt {
			if a.LastConnectedAt > b.LastConnectedAt {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	return out
}
