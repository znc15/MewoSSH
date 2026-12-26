package mobileapp

import (
	"slices"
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
			title = "已脱敏"
			ink = p.Vermilion
		}
		ui.Text(u, title).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(ink).SingleLine()

		eyeIcon := theme.IconEye
		if c.Prefs.PrivacyMask {
			eyeIcon = theme.IconEyeOff
		}
		if mIconBtn(u, p, "hosts-privacy", "隐私模式", eyeIcon, c.Prefs.PrivacyMask).Clicked() {
			c.Prefs.PrivacyMask = !c.Prefs.PrivacyMask
			c.SavePrefs()
		}
		if mIconBtn(u, p, "hosts-quick", "快速连接", theme.IconZap, c.QuickConnectOpen).Clicked() {
			c.QuickConnectOpen = true
			c.QuickConnectErr = ""
		}
		if mIconBtn(u, p, "hosts-add", "新建主机", theme.IconPlus, false).Clicked() {
			c.OpenNewHostForm()
		}
	})

	// Search bar
	ui.Row(u.Key("hosts-search-row")).FillWidth().Padding(0, 12, 8, 12).Gap(8).AlignItems(ui.Center).Children(func() {
		ui.TextInput(u.Key("hosts-search"), &c.HostSearch).FillWidth().MinHeight(42).
			Placeholder("搜索主机名、地址、分组或标签").Label("搜索主机").
			Keyboard(ui.KeyboardSearch).Radius(radiusInner).Border(hairline, p.BorderStrong).
			Background(p.Island).FontSize(fontBody)
	})

	// Group & tag filter chips
	groups, tags := c.collectHostGroupsAndTags()
	if len(groups) > 0 || len(tags) > 0 {
		ui.ScrollHorizontal(u.Key("hosts-filter-chips")).FillWidth().Shrink(0).Padding(0, 12, 8, 12).Gap(6).Children(func() {
			if mChip(u, p, "grp-all", "全部", c.SelectedGroup == "" && c.SelectedTag == "").Clicked() {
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
			mEmptyState(u, p, theme.IconServer, "暂无主机配置", "新建主机", c.OpenNewHostForm)
		} else {
			mEmptyState(u, p, theme.IconSearch, "未找到匹配的主机", "清除筛选", func() {
				c.HostSearch = ""
				c.SelectedGroup = ""
				c.SelectedTag = ""
			})
		}
	} else {
		ui.Scroll(u.Key("hosts-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(2, 12, 16, 12).Gap(8).Children(func() {
				for _, conn := range filtered {
					conn := conn
					c.renderHostCard(u, p, conn)
				}
			})
		})
	}

	c.renderQuickConnectSheet(u, p)
	c.renderHostFormSheet(u, p)
	c.renderHostActionSheet(u, p)
}

func (c *Controller) renderHostCard(u *ui.Context, p theme.Palette, conn core.Connection) {
	isLive := false
	for _, s := range c.Sessions {
		if s.ConnCfg.ID == conn.ID && s.State == SessionConnected {
			isLive = true
			break
		}
	}
	displayName := c.MaskText(conn.Name, conn.Username)

	ui.Row(u.Key("host-card-"+conn.ID)).FillWidth().Padding(8, 8, 8, 12).Gap(6).Radius(radiusCard).
		Background(p.Island).Border(hairline, p.BorderIsland).AlignItems(ui.Center).Children(func() {
		mainBtn := ui.ButtonBase(u.Key("host-open-"+conn.ID)).Grow(1).MinWidth(0).Padding(4, 4, 4, 0).
			Radius(radiusInner).Label("连接 " + displayName)
		mainBtn.Children(func() {
			ui.Row(u).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				dotBg := p.SubSheet
				iconInk := p.TextSecondary
				if isLive {
					dotBg = p.LiveSoft
					iconInk = p.Live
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
						if isLive {
							mBadge(u, p, "已连接", true, false)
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
								mBadge(u, p, itoa(len(conn.JumpChain))+" 跳", true, false)
							}
							if conn.ProxyID != "" {
								mBadge(u, p, "代理", false, false)
							}
							for _, tag := range conn.Tags {
								mBadge(u, p, "#"+tag, false, false)
							}
						})
					}
				})
			})
		})

		moreBtn := mIconBtn(u, p, "host-more-"+conn.ID, "更多操作", theme.IconEdit, false)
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
	favLabel := "设为收藏"
	if conn.Favorite {
		favLabel = "取消收藏"
	}
	mobile.ActionSheet(u, &c.HostActionOpen, mobile.ActionSheetOptions{
		Title:   c.MaskText(conn.Name, conn.Username),
		Message: c.MaskEndpoint(conn),
		Cancel:  "取消",
	},
		mobile.Action{Label: "连接终端", OnTap: func() { c.ConnectHost(conn) }},
		mobile.Action{Label: "编辑配置", OnTap: func() { c.OpenEditHostForm(conn) }},
		mobile.Action{Label: favLabel, OnTap: func() { c.ToggleHostFavorite(conn) }},
		mobile.Action{Label: "克隆主机", OnTap: func() { c.CloneConnection(conn) }},
		mobile.Action{Label: "删除主机", Destructive: true, OnTap: func() { c.DeleteConnection(conn.ID) }},
	)
}

func (c *Controller) renderQuickConnectSheet(u *ui.Context, p theme.Palette) {
	mSheet(u, p, &c.QuickConnectOpen, "快速连接", []float32{0.48}, func() {
		in := mField(u, p, "qc-input", "连接命令或地址", &c.QuickConnectInput, "root@192.168.1.10:2222 或 ssh -p 2222 -J bastion user@host", false)
		in.Autocorrect(false).Capitalize(ui.CapitalizeNone).ReturnKey(ui.ReturnGo)
		if c.QuickConnectErr != "" {
			ui.Text(u, c.QuickConnectErr).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if in.Submitted() || mPrimaryBtn(u, p, "qc-go", "立即连接", false).FillWidth().Clicked() {
			if err := c.ConnectQuick(c.QuickConnectInput); err != nil {
				c.QuickConnectErr = err.Error()
			}
		}
	})
}

func (c *Controller) renderHostFormSheet(u *ui.Context, p theme.Palette) {
	f := &c.HostForm
	title := "新建主机"
	if f.EditingID != "" {
		title = "编辑主机"
	}
	mSheet(u, p, &f.Open, title, []float32{0.88}, func() {
		mField(u, p, "hf-name", "名称", &f.Name, "生产节点 01", false)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(3).MinWidth(0).Children(func() {
				mField(u, p, "hf-host", "主机地址", &f.Host, "10.0.0.1 或 example.com", false).
					Autocorrect(false).Capitalize(ui.CapitalizeNone)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "hf-port", "端口", &f.Port, "22", false).Keyboard(ui.KeyboardNumber)
			})
		})
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "hf-user", "用户名", &f.Username, "root", false).
					Autocorrect(false).Capitalize(ui.CapitalizeNone)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "hf-group", "分组", &f.GroupName, "默认分组", false)
			})
		})

		mSectionTitle(u, p, "身份认证")
		mSegmented(u, p, "hf-auth-seg", []string{"SSH 密钥", "密码", "Agent"}, &f.AuthTypeIdx)

		if f.AuthTypeIdx == 0 {
			if len(c.SSHKeys) == 0 {
				ui.Text(u, "密钥库暂无私钥，可在工具页生成或导入").FontSize(fontCaption).TextColor(p.TextMuted)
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
			mField(u, p, "hf-pass", "密码", &f.PasswordInput, "留空保持原密码或连接时询问", true)
		}

		mField(u, p, "hf-totp", "TOTP 密钥", &f.TOTPSeedInput, "Base32 密钥，留空保持不变", true).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)

		mSectionTitle(u, p, "路由与高级选项")
		mField(u, p, "hf-jump", "跳板机链", &f.JumpChainText, "逗号分隔，如 bastion, ops@relay:2222", false).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)

		if len(c.Proxies) > 0 {
			ui.Text(u, "出站代理").FontSize(fontCaption).TextColor(p.TextSecondary)
			ui.ScrollHorizontal(u.Key("hf-proxy-pick")).FillWidth().Gap(6).Children(func() {
				if mChip(u, p, "hf-prx-none", "直连", f.ProxyID == "").Clicked() {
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

		mField(u, p, "hf-tags", "标签", &f.TagsText, "逗号分隔，如 prod, hk", false)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(2).MinWidth(0).Children(func() {
				mField(u, p, "hf-dir", "初始目录", &f.InitialDir, "/var/www", false).
					Autocorrect(false).Capitalize(ui.CapitalizeNone)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "hf-ka", "保活秒数", &f.KeepAliveSec, "15", false).Keyboard(ui.KeyboardNumber)
			})
		})

		mSwitchRow(u, p, "hf-fav", "收藏置顶", "", &f.Favorite)
		mSwitchRow(u, p, "hf-mon", "启用主机监控", "", &f.MonitorOn)
		mSwitchRow(u, p, "hf-legacy", "允许老旧加密算法", "", &f.LegacyCrypto)

		if f.ErrorMsg != "" {
			ui.Text(u, f.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "hf-save", "保存主机", false).FillWidth().Clicked() {
			_ = c.SaveHostForm()
		}
	})
	if !f.Open {
		f.PasswordInput = ""
		f.TOTPSeedInput = ""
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
	out := make([]core.Connection, 0, len(c.Connections))
	for _, conn := range c.Connections {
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
