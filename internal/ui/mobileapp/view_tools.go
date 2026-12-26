package mobileapp

import (
	"fmt"
	"strings"

	"mewossh/internal/core"
	"mewossh/internal/monitor"
	mewosftp "mewossh/internal/sftp"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
)

func (c *Controller) renderToolsTab(u *ui.Context, p theme.Palette) {
	ui.Column(u.Key("tools-header")).FillWidth().Padding(8, 12, 8, 12).Gap(8).Background(p.Chassis).Children(func() {
		ui.Row(u).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(u, "工具").Grow(1).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary)
			switch c.ActiveToolTab {
			case ToolSnippets:
				if mIconBtn(u, p, "tools-add-snip", "新建片段", theme.IconPlus, false).Clicked() {
					c.SnippetForm = SnippetFormState{Open: true, Category: "常用", AutoEnter: true}
				}
			case ToolTunnels:
				if mIconBtn(u, p, "tools-add-fwd", "新建转发", theme.IconPlus, false).Clicked() {
					c.ForwardForm = ForwardFormState{Open: true, BindAddr: "127.0.0.1"}
					if s := c.ActiveSession(); s != nil && s.ConnCfg.ID != "" {
						c.ForwardForm.ConnectionID = s.ConnCfg.ID
					} else if len(c.Connections) > 0 {
						c.ForwardForm.ConnectionID = c.Connections[0].ID
					}
				}
			case ToolKeys:
				if mIconBtn(u, p, "tools-add-key", "添加密钥", theme.IconPlus, false).Clicked() {
					c.KeyForm = KeyFormState{Open: true, Mode: 0}
				}
			case ToolMonitor:
				if s := c.ActiveSession(); s != nil && s.State == SessionConnected {
					if mIconBtn(u, p, "tools-mon-refresh", "刷新监控", theme.IconRefresh, false).Clicked() {
						c.RefreshMonitorNow(s)
						c.RefreshProcesses(s)
					}
				}
			}
		})
		if mSegmented(u, p, "tools-seg", []string{"监控", "片段", "转发", "密钥"}, &c.ActiveToolTab) {
			c.publishViewSnapshot()
			if c.ActiveToolTab == ToolMonitor {
				if s := c.ActiveSession(); s != nil && s.State == SessionConnected {
					c.RefreshMonitorNow(s)
				}
			}
		}
	})

	switch c.ActiveToolTab {
	case ToolMonitor:
		c.renderMonitorPanel(u, p)
	case ToolSnippets:
		c.renderSnippetsPanel(u, p)
	case ToolTunnels:
		c.renderTunnelsPanel(u, p)
	case ToolKeys:
		c.renderKeysPanel(u, p)
	}
}

// --- 1. Host Monitor & Process Management ---

func (c *Controller) renderMonitorPanel(u *ui.Context, p theme.Palette) {
	sess := c.ActiveSession()
	if sess == nil || sess.State != SessionConnected {
		mEmptyState(u, p, theme.IconActivity, "连接 SSH 主机后可查看实时资源监控", "选择主机", func() {
			c.ActiveTab = TabHosts
			c.publishViewSnapshot()
		})
		return
	}
	if !c.Prefs.MonitorEnabled {
		mEmptyState(u, p, theme.IconActivity, "全局主机监控采集已关闭", "开启监控", func() {
			c.Prefs.MonitorEnabled = true
			c.SavePrefs()
			c.RefreshMonitorNow(sess)
		})
		return
	}

	m := sess.Metrics
	ui.Scroll(u.Key("mon-scroll")).FillWidth().Grow(1).Basis(0).Children(func() {
		ui.Column(u).FillWidth().Padding(4, 12, 20, 12).Gap(10).Children(func() {
			// System overview card
			mCard(u, p, func() {
				ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
						hostTitle := c.MaskText(m.Hostname, sess.ConnCfg.Username)
						if hostTitle == "" {
							hostTitle = c.MaskText(sess.Title, sess.ConnCfg.Username)
						}
						ui.Text(u, hostTitle).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
						osText := strings.TrimSpace(m.PrettyOS + " " + m.Arch)
						if osText == "" {
							osText = "正在采集主机信息…"
						}
						ui.Text(u, osText).FontSize(fontCaption).TextColor(p.TextMuted).SingleLine()
					})
					if mSecondaryBtn(u, p, "mon-detail-btn", "详情", sess.DetailLoading).MinHeight(36).Clicked() {
						c.DetailSheetOpen = true
						c.RefreshServerDetail(sess)
					}
				})
				if m.UptimeSec > 0 || m.LoadAvailable {
					ui.Text(u, fmt.Sprintf("运行 %s  负载 %.2f / %.2f / %.2f",
						monitor.FormatUptime(m.UptimeSec), m.Load1, m.Load5, m.Load15)).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
				}
			})

			// CPU & Memory metrics
			mCard(u, p, func() {
				cpuPct := m.CPUPercent / 100.0
				ui.Row(u).FillWidth().AlignItems(ui.Center).Children(func() {
					ui.Text(u, fmt.Sprintf("CPU (%d 核)", max(1, m.CPUCores))).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
					ui.Text(u, fmt.Sprintf("%.1f%%", m.CPUPercent)).FontSize(fontBody).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
				})
				ui.Progress(u, clamp01(cpuPct)).FillWidth()

				var memPct float64
				if m.MemTotalBytes > 0 {
					memPct = float64(m.MemUsedBytes) / float64(m.MemTotalBytes)
				}
				ui.Row(u).FillWidth().AlignItems(ui.Center).Padding(6, 0, 0, 0).Children(func() {
					ui.Text(u, "内存").Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
					ui.Text(u, fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(int64(m.MemUsedBytes)), mewosftp.FormatIECBytes(int64(m.MemTotalBytes)))).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
				})
				ui.Progress(u, clamp01(memPct)).FillWidth()

				if m.SwapTotalBytes > 0 {
					swapPct := float64(m.SwapUsedBytes) / float64(m.SwapTotalBytes)
					ui.Row(u).FillWidth().AlignItems(ui.Center).Padding(4, 0, 0, 0).Children(func() {
						ui.Text(u, "Swap").Grow(1).FontSize(fontCaption).TextColor(p.TextMuted)
						ui.Text(u, fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(int64(m.SwapUsedBytes)), mewosftp.FormatIECBytes(int64(m.SwapTotalBytes)))).
							FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted)
					})
					ui.Progress(u, clamp01(swapPct)).FillWidth()
				}
			})

			// Storage & Network
			mCard(u, p, func() {
				ui.Row(u).FillWidth().AlignItems(ui.Center).Children(func() {
					mount := m.DiskMount
					if mount == "" {
						mount = "/"
					}
					ui.Text(u, "磁盘 "+mount).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
					ui.Text(u, fmt.Sprintf("%.1f%%  %s / %s", m.DiskUsedPct,
						mewosftp.FormatIECBytes(int64(m.DiskUsedBytes)), mewosftp.FormatIECBytes(int64(m.DiskTotalBytes)))).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
				})
				ui.Progress(u, clamp01(m.DiskUsedPct/100.0)).FillWidth()

				iface := m.NetInterface
				if iface == "" {
					iface = "eth"
				}
				ui.Row(u).FillWidth().Padding(6, 0, 0, 0).AlignItems(ui.Center).Children(func() {
					ui.Text(u, "网络 "+iface).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
					ui.Text(u, fmt.Sprintf("↓ %s/s  ↑ %s/s",
						mewosftp.FormatIECBytes(int64(m.NetRxBps)), mewosftp.FormatIECBytes(int64(m.NetTxBps)))).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.Live)
				})
			})

			// Process list
			mCard(u, p, func() {
				ui.Row(u).FillWidth().AlignItems(ui.Center).Children(func() {
					ui.Text(u, "远端进程").Grow(1).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary)
					if mSecondaryBtn(u, p, "mon-load-procs", "拉取进程", sess.ProcessLoading).MinHeight(34).Clicked() {
						c.RefreshProcesses(sess)
					}
				})
				if sess.ProcessError != "" {
					ui.Text(u, sess.ProcessError).FontSize(fontCaption).TextColor(p.Vermilion)
				}
				limit := min(len(sess.Processes), 20)
				for i := 0; i < limit; i++ {
					proc := sess.Processes[i]
					ui.Row(u.Key("proc-"+itoa(proc.PID))).FillWidth().Padding(6, 0).Gap(8).AlignItems(ui.Center).
						BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle).Children(func() {
						ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Text(u, proc.Command).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
							ui.Text(u, fmt.Sprintf("PID %d  %s  CPU %.1f%%  MEM %.1f%%", proc.PID, proc.User, proc.CPUPct, proc.MemPct)).
								FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
						})
						if proc.PID > 1 {
							if mDangerBtn(u, p, "proc-kill-"+itoa(proc.PID), "结束", false).MinHeight(32).Padding(4, 10).Clicked() {
								cp := proc
								c.PendingEndProc = &cp
								c.PendingEndProcOpen = true
							}
						}
					})
				}
			})
		})
	})

	// End process confirmation sheet
	if c.PendingEndProc != nil {
		proc := *c.PendingEndProc
		mSheet(u, p, &c.PendingEndProcOpen, "确认结束进程", []float32{0.4}, func() {
			ui.Text(u, fmt.Sprintf("向 PID %d (%s) 发送 SIGTERM？", proc.PID, proc.Command)).FontSize(fontBody).TextColor(p.TextPrimary)
			ui.Row(u).FillWidth().Gap(8).Children(func() {
				if mSecondaryBtn(u, p, "proc-end-cancel", "取消", false).Grow(1).Clicked() {
					c.PendingEndProcOpen = false
				}
				if mDangerBtn(u, p, "proc-end-ok", "确认结束", false).Grow(1).Clicked() {
					c.PendingEndProcOpen = false
					c.EndRemoteProcess(sess, proc)
				}
			})
		})
	}

	// Server detail sheet
	mSheet(u, p, &c.DetailSheetOpen, "服务器详细信息", []float32{0.8}, func() {
		if sess.DetailLoading {
			ui.Row(u).FillWidth().Padding(20).Justify(ui.Center).Gap(8).Children(func() {
				ui.Spinner(u).Size(18, 18)
				ui.Text(u, "正在采集详细信息…").FontSize(fontBody).TextColor(p.TextSecondary)
			})
			return
		}
		d := sess.ServerDetail
		if d == nil {
			ui.Text(u, "暂无详细信息").FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		mCard(u, p, func() {
			ui.Text(u, fmt.Sprintf("核心 %d 核  虚拟化 %s", d.CPUPhysicalCores, d.Virtualization)).FontSize(fontCaption).TextColor(p.TextSecondary)
			ui.Text(u, fmt.Sprintf("时区 %s  拥塞控制 %s", d.Timezone, d.TCPCongestion)).FontSize(fontCaption).TextColor(p.TextSecondary)
			if d.EgressIPv4 != "" {
				ui.Text(u, "出口 IPv4 "+c.MaskText(d.EgressIPv4)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary)
			}
		})
		if len(d.ListeningPorts) > 0 {
			mSectionTitle(u, p, "监听端口")
			mCard(u, p, func() {
				for idx, lp := range d.ListeningPorts {
					if idx >= 15 {
						break
					}
					ui.Text(u.Key("lp-"+itoa(idx)), fmt.Sprintf("%s %s:%d  %s", lp.Proto, c.MaskText(lp.LocalAddr), lp.Port, lp.Process)).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary).SingleLine()
				}
			})
		}
	})
}

// --- 2. Command Snippets ---

func (c *Controller) renderSnippetsPanel(u *ui.Context, p theme.Palette) {
	ui.Row(u.Key("snip-search-row")).FillWidth().Padding(0, 12, 8, 12).Children(func() {
		ui.TextInput(u.Key("snip-search"), &c.SnippetSearch).FillWidth().MinHeight(40).
			Placeholder("搜索片段标题、分组或命令").Label("搜索片段").Radius(radiusInner).
			Border(hairline, p.BorderStrong).Background(p.Island).FontSize(fontBody)
	})

	q := strings.ToLower(strings.TrimSpace(c.SnippetSearch))
	var list []core.Snippet
	for _, sn := range c.Snippets {
		if q != "" && !strings.Contains(strings.ToLower(sn.Title+" "+sn.Category+" "+sn.Template), q) {
			continue
		}
		list = append(list, sn)
	}

	if len(list) == 0 {
		mEmptyState(u, p, theme.IconSnippet, "暂无命令片段", "新建片段", func() {
			c.SnippetForm = SnippetFormState{Open: true, Category: "常用", AutoEnter: true}
		})
	} else {
		ui.Scroll(u.Key("snip-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(2, 12, 16, 12).Gap(8).Children(func() {
				for _, sn := range list {
					sn := sn
					mCard(u.Key("snip-card-"+sn.ID), p, func() {
						ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Text(u, sn.Title).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
							mBadge(u, p, sn.Category, false, false)
						})
						ui.Text(u, sn.Template).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary).MaxLines(2)
						ui.Row(u).FillWidth().Gap(6).Children(func() {
							if mPrimaryBtn(u, p, "snip-run-"+sn.ID, "发送执行", false).Grow(1).MinHeight(36).Clicked() {
								c.TriggerSnippet(sn)
							}
							if mSecondaryBtn(u, p, "snip-edit-"+sn.ID, "编辑", false).MinHeight(36).Clicked() {
								c.SnippetForm = SnippetFormState{
									Open: true, EditingID: sn.ID, Title: sn.Title, Category: sn.Category,
									Template: sn.Template, AutoEnter: sn.AutoEnter, RequireConfirm: sn.RequireConfirm, Favorite: sn.Favorite,
								}
							}
							if mDangerBtn(u, p, "snip-del-"+sn.ID, "删除", false).MinHeight(36).Clicked() {
								c.DeleteSnippet(sn.ID)
							}
						})
					})
				}
			})
		})
	}

	// Create/Edit snippet sheet
	f := &c.SnippetForm
	title := "新建片段"
	if f.EditingID != "" {
		title = "编辑片段"
	}
	mSheet(u, p, &f.Open, title, []float32{0.78}, func() {
		mField(u, p, "sf-title", "标题", &f.Title, "查看 Nginx 错误日志", false)
		mField(u, p, "sf-cat", "分类", &f.Category, "运维", false)
		ui.Text(u, "命令模板").FontSize(fontCaption).TextColor(p.TextSecondary)
		ui.TextArea(u.Key("sf-tmpl"), &f.Template).FillWidth().Height(120).
			Placeholder("支持 {{变量=默认值}}").
			Font(theme.ContextMono(u)).FontSize(fontBody).Radius(radiusInner).
			Border(hairline, p.BorderStrong).Background(p.SubSheet).Label("命令模板")
		mSwitchRow(u, p, "sf-enter", "发送后自动回车执行", "", &f.AutoEnter)
		mSwitchRow(u, p, "sf-confirm", "执行前要求确认", "", &f.RequireConfirm)
		if f.ErrorMsg != "" {
			ui.Text(u, f.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "sf-save", "保存片段", false).FillWidth().Clicked() {
			_ = c.SaveSnippetForm()
		}
	})

	c.renderSnippetRunSheet(u, p)
}

func (c *Controller) renderSnippetRunSheet(u *ui.Context, p theme.Palette) {
	m := &c.SnippetRun
	mSheet(u, p, &m.Open, "确认发送 "+m.Snippet.Title, []float32{0.65}, func() {
		if m.Values == nil {
			m.Values = map[string]string{}
		}
		for _, v := range m.Vars {
			v := v
			val := m.Values[v.Name]
			in := mField(u, p, "srun-var-"+v.Name, v.Name, &val, v.Default, false)
			if in.Changed() {
				m.Values[v.Name] = val
			}
		}
		preview := core.RenderSnippet(m.Snippet.Template, m.Values)
		m.Preview = preview
		mCard(u, p, func() {
			ui.Text(u, preview).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary)
		})
		if m.Dangerous || core.IsDangerousCommand(preview) {
			ui.Text(u, "检测到高危系统命令，请确认目标服务器后再执行").FontSize(fontCaption).FontWeight(600).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "srun-confirm", "发送到终端", false).FillWidth().Clicked() {
			c.ConfirmSnippetRun()
		}
	})
}

// --- 3. Port Forwarding (-L / -R / -D) ---

func (c *Controller) renderTunnelsPanel(u *ui.Context, p theme.Palette) {
	if len(c.Forwards) == 0 {
		mEmptyState(u, p, theme.IconRoute, "暂无端口转发规则", "新建转发", func() {
			c.ForwardForm = ForwardFormState{Open: true, BindAddr: "127.0.0.1"}
			if len(c.Connections) > 0 {
				c.ForwardForm.ConnectionID = c.Connections[0].ID
			}
		})
	} else {
		ui.Scroll(u.Key("fwd-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(4, 12, 16, 12).Gap(8).Children(func() {
				for _, rule := range c.Forwards {
					rule := rule
					stats := c.Tunnels.Stats(rule.ID)
					mCard(u.Key("fwd-card-"+rule.ID), p, func() {
						ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
							mBadge(u, p, "-"+rule.Kind, true, false)
							ui.Text(u, c.MaskText(rule.Name)).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
							if stats.Active {
								mBadge(u, p, "运行中", true, false)
							}
						})
						routeDesc := fmt.Sprintf("%s:%d", rule.BindAddr, rule.BindPort)
						if rule.Kind != "D" {
							routeDesc += fmt.Sprintf(" -> %s:%d", rule.TargetHost, rule.TargetPort)
						} else {
							routeDesc += " SOCKS5"
						}
						ui.Text(u, c.MaskText(routeDesc)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
						if stats.Active {
							ui.Text(u, fmt.Sprintf("连接数 %d  已转发 %s  速率 %s/s",
								stats.ActiveConns, mewosftp.FormatIECBytes(stats.TotalBytes), mewosftp.FormatIECBytes(stats.BytesPerSec))).
								FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.Live)
						} else if stats.LastError != "" {
							ui.Text(u, c.MaskText(stats.LastError)).FontSize(fontCaption).TextColor(p.Vermilion)
						}
						ui.Row(u).FillWidth().Gap(6).Children(func() {
							toggleLabel := "启动"
							if stats.Active {
								toggleLabel = "停止"
							}
							if mPrimaryBtn(u, p, "fwd-toggle-"+rule.ID, toggleLabel, false).Grow(1).MinHeight(36).Clicked() {
								c.TogglePortForward(rule)
							}
							if mDangerBtn(u, p, "fwd-del-"+rule.ID, "删除", false).MinHeight(36).Clicked() {
								c.DeletePortForward(rule.ID)
							}
						})
					})
				}
			})
		})
	}

	f := &c.ForwardForm
	mSheet(u, p, &f.Open, "端口转发规则", []float32{0.82}, func() {
		mField(u, p, "ff-name", "规则名称", &f.Name, "本地数据库映射", false)
		mSegmented(u, p, "ff-kind", []string{"本地 -L", "远程 -R", "动态 -D"}, &f.KindIdx)
		if len(c.Connections) > 0 {
			ui.Text(u, "绑定主机").FontSize(fontCaption).TextColor(p.TextSecondary)
			ui.ScrollHorizontal(u.Key("ff-conn-pick")).FillWidth().Gap(6).Children(func() {
				for _, conn := range c.Connections {
					conn := conn
					if mChip(u, p, "ff-c-"+conn.ID, c.MaskText(conn.Name, conn.Username), f.ConnectionID == conn.ID).Clicked() {
						f.ConnectionID = conn.ID
					}
				}
			})
		}
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(2).MinWidth(0).Children(func() {
				mField(u, p, "ff-baddr", "监听地址", &f.BindAddr, "127.0.0.1", false)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "ff-bport", "监听端口", &f.BindPort, "13306", false).Keyboard(ui.KeyboardNumber)
			})
		})
		if f.KindIdx != 2 {
			ui.Row(u).FillWidth().Gap(8).Children(func() {
				ui.Column(u).Grow(2).MinWidth(0).Children(func() {
					mField(u, p, "ff-thost", "目标地址", &f.TargetHost, "127.0.0.1", false)
				})
				ui.Column(u).Grow(1).MinWidth(0).Children(func() {
					mField(u, p, "ff-tport", "目标端口", &f.TargetPort, "3306", false).Keyboard(ui.KeyboardNumber)
				})
			})
		}
		mSwitchRow(u, p, "ff-standalone", "使用独立后台 SSH 隧道", "", &f.Standalone)
		mSwitchRow(u, p, "ff-autostart", "连接主机时自动拉起", "", &f.AutoStart)
		if f.ErrorMsg != "" {
			ui.Text(u, f.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "ff-save", "保存转发规则", false).FillWidth().Clicked() {
			_ = c.SaveForwardForm()
		}
	})
}

// --- 4. SSH Key Vault ---

func (c *Controller) renderKeysPanel(u *ui.Context, p theme.Palette) {
	if len(c.SSHKeys) == 0 {
		mEmptyState(u, p, theme.IconKey, "密钥库为空", "生成或导入密钥", func() {
			c.KeyForm = KeyFormState{Open: true, Mode: 0}
		})
	} else {
		ui.Scroll(u.Key("keys-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(4, 12, 16, 12).Gap(8).Children(func() {
				for _, k := range c.SSHKeys {
					k := k
					mCard(u.Key("key-card-"+k.ID), p, func() {
						ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
							ui.Icon(u, theme.IconKey).FontSize(16).TextColor(p.Accent)
							ui.Text(u, k.Name).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
							mBadge(u, p, k.Algorithm, false, false)
						})
						ui.Text(u, k.FingerprintSHA256).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
						ui.Row(u).FillWidth().Gap(6).Children(func() {
							if mSecondaryBtn(u, p, "key-copy-"+k.ID, "复制公钥", false).Grow(1).MinHeight(36).Clicked() {
								c.CopyKeyPublicKey(k)
							}
							if mDangerBtn(u, p, "key-del-"+k.ID, "删除", false).MinHeight(36).Clicked() {
								c.DeleteSSHKey(k)
							}
						})
					})
				}
			})
		})
	}

	f := &c.KeyForm
	mSheet(u, p, &f.Open, "SSH 密钥管理", []float32{0.82}, func() {
		mSegmented(u, p, "kf-mode", []string{"本地生成", "粘贴导入"}, &f.Mode)
		mField(u, p, "kf-name", "密钥名称", &f.Name, "主力 Ed25519", false)
		if f.Mode == 0 {
			mSegmented(u, p, "kf-algo", []string{"Ed25519", "RSA 3072", "RSA 4096", "ECDSA"}, &f.AlgoIdx)
			mField(u, p, "kf-comment", "备注", &f.Comment, "可选，如 android@mewossh", false)
			mField(u, p, "kf-pass", "私钥口令", &f.Passphrase, "可选，留空无口令", true)
		} else {
			ui.Text(u, "私钥文本").FontSize(fontCaption).TextColor(p.TextSecondary)
			ui.TextArea(u.Key("kf-raw"), &f.RawPrivate).FillWidth().Height(140).
				Placeholder("粘贴 OpenSSH、PEM 或 PuTTY PPK 私钥").
				Font(theme.ContextMono(u)).FontSize(fontCaption).Radius(radiusInner).
				Border(hairline, p.BorderStrong).Background(p.SubSheet).Label("私钥文本")
			mField(u, p, "kf-import-pass", "私钥解密口令", &f.Passphrase, "加密私钥时填写", true)
		}
		if f.ErrorMsg != "" {
			ui.Text(u, f.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		btnLabel := "生成并存入保险箱"
		if f.Mode == 1 {
			btnLabel = "验证并导入保险箱"
		}
		if mPrimaryBtn(u, p, "kf-submit", btnLabel, f.Busy).FillWidth().Clicked() {
			c.SubmitKeyFormAsync()
		}
	})
	if !f.Open {
		f.RawPrivate = ""
		f.Passphrase = ""
	}
}

func clamp01(v float64) float64 {
	if v < 0 {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}
