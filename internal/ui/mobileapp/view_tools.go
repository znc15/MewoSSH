package mobileapp

import (
	"fmt"
	"slices"
	"strconv"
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
			ui.Text(u, c.tr("工具")).Grow(1).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary)
			switch c.ActiveToolTab {
			case ToolSnippets:
				if mIconBtn(u, p, "tools-add-snip", c.tr("新建片段"), theme.IconPlus, false).Clicked() {
					c.SnippetForm = SnippetFormState{Open: true, Category: "常用", AutoEnter: true}
				}
			case ToolTunnels:
				if mIconBtn(u, p, "tools-add-fwd", c.tr("新建转发"), theme.IconPlus, false).Clicked() {
					c.ForwardForm = ForwardFormState{Open: true, BindAddr: "127.0.0.1"}
					if s := c.ActiveSession(); s != nil && s.ConnCfg.ID != "" {
						c.ForwardForm.ConnectionID = s.ConnCfg.ID
					} else if len(c.Connections) > 0 {
						c.ForwardForm.ConnectionID = c.Connections[0].ID
					}
				}
			case ToolKeys:
				if mIconBtn(u, p, "tools-add-key", c.tr("添加密钥"), theme.IconPlus, false).Clicked() {
					c.KeyForm = KeyFormState{Open: true, Mode: 0}
				}
			case ToolMonitor:
				if s := c.ActiveSession(); s != nil && s.State == SessionConnected {
					if mIconBtn(u, p, "tools-mon-refresh", c.tr("刷新监控"), theme.IconRefresh, false).Clicked() {
						c.RefreshMonitorNow(s)
						c.RefreshProcesses(s)
					}
				}
			}
		})
		nextToolTab := c.ActiveToolTab
		if mSegmented(u, p, "tools-seg", []string{c.tr("监控"), c.tr("片段"), c.tr("转发"), c.tr("密钥")}, &nextToolTab) {
			c.SwitchToolTab(nextToolTab)
			if c.ActiveToolTab == ToolMonitor {
				if s := c.ActiveSession(); s != nil && s.State == SessionConnected {
					c.RefreshMonitorNow(s)
				}
			}
		}
	})

	toolPage := ui.Column(u.Key("mobile-tool-page-" + itoa(c.ActiveToolTab))).FillWidth().Grow(1).Basis(0).MinHeight(0)
	if !u.Preferences().ReduceMotion {
		toolPage.Transition(theme.TransPage(c.toolSlideDir))
	}
	toolPage.Children(func() {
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
	})
}

// --- 1. Host Monitor & Process Management ---

func (c *Controller) renderMonitorPanel(u *ui.Context, p theme.Palette) {
	sess := c.ActiveSession()
	if sess == nil || sess.State != SessionConnected {
		mEmptyState(u, p, theme.IconActivity, c.tr("连接 SSH 主机后可查看实时资源监控"), c.tr("选择主机"), func() {
			c.SwitchTab(TabHosts)
		})
		return
	}
	if !c.Prefs.MonitorEnabled {
		mEmptyState(u, p, theme.IconActivity, c.tr("全局主机监控采集已关闭"), c.tr("开启监控"), func() {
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
							osText = c.tr("正在采集主机信息…")
						}
						ui.Text(u, osText).FontSize(fontCaption).TextColor(p.TextMuted).SingleLine()
					})
					if mSecondaryBtn(u, p, "mon-detail-btn", c.tr("详情"), sess.DetailLoading).MinHeight(36).Clicked() {
						c.DetailSheetOpen = true
						c.RefreshServerDetail(sess)
					}
				})
				if m.UptimeSec > 0 || m.LoadAvailable {
					ui.Text(u, c.trf("运行 %s  负载 %.2f / %.2f / %.2f",
						c.formatUptime(m.UptimeSec), m.Load1, m.Load5, m.Load15)).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
				}
			})

			// CPU & Memory metrics
			mCard(u.Key("mon-cpu-mem-card"), p, func() {
				cpuPct := m.CPUPercent / 100.0
				ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(u, c.trf("CPU (%d 核)", max(1, m.CPUCores))).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
					mNumericText(u, "mon-cpu-pct", fmt.Sprintf("%.1f%%", m.CPUPercent)).FontSize(fontBody).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
				})
				mAnimatedTrack(u, "mon-cpu-track", p.SubSheet, p.Accent, float32(clamp01(cpuPct)), 5)

				var memPct float64
				if m.MemTotalBytes > 0 {
					memPct = float64(m.MemUsedBytes) / float64(m.MemTotalBytes)
				}
				ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Padding(6, 0, 0, 0).Children(func() {
					ui.Text(u, c.tr("内存")).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
					ui.Text(u, fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(int64(m.MemUsedBytes)), mewosftp.FormatIECBytes(int64(m.MemTotalBytes)))).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
					mNumericText(u, "mon-mem-pct", fmt.Sprintf("%.0f%%", clamp01(memPct)*100)).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
				})
				mAnimatedTrack(u, "mon-mem-track", p.SubSheet, p.Accent, float32(clamp01(memPct)), 5)

				if m.SwapTotalBytes > 0 {
					swapPct := float64(m.SwapUsedBytes) / float64(m.SwapTotalBytes)
					ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Padding(4, 0, 0, 0).Children(func() {
						ui.Text(u, "Swap").Grow(1).FontSize(fontCaption).TextColor(p.TextMuted)
						ui.Text(u, fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(int64(m.SwapUsedBytes)), mewosftp.FormatIECBytes(int64(m.SwapTotalBytes)))).
							FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted)
					})
					mAnimatedTrack(u, "mon-swap-track", p.SubSheet, p.TextMuted, float32(clamp01(swapPct)), 4)
				}
			})

			// Storage & Network
			mCard(u.Key("mon-disk-net-card"), p, func() {
				ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					mount := m.DiskMount
					if mount == "" {
						mount = "/"
					}
					ui.Text(u, c.tr("磁盘")+" "+mount).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
					ui.Text(u, fmt.Sprintf("%s / %s",
						mewosftp.FormatIECBytes(int64(m.DiskUsedBytes)), mewosftp.FormatIECBytes(int64(m.DiskTotalBytes)))).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
					mNumericText(u, "mon-disk-pct", fmt.Sprintf("%.1f%%", m.DiskUsedPct)).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
				})
				mAnimatedTrack(u, "mon-disk-track", p.SubSheet, p.Accent, float32(clamp01(m.DiskUsedPct/100.0)), 5)

				iface := m.NetInterface
				if iface == "" {
					iface = "eth"
				}
				ui.Row(u).FillWidth().Padding(6, 0, 0, 0).AlignItems(ui.Center).Children(func() {
					ui.Text(u, c.tr("网络")+" "+iface).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
					ui.Text(u, fmt.Sprintf("↓ %s/s  ↑ %s/s",
						mewosftp.FormatIECBytes(int64(m.NetRxBps)), mewosftp.FormatIECBytes(int64(m.NetTxBps)))).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.Live)
				})
			})

			// History Trends (collapsible)
			mCard(u.Key("mon-history-card"), p, func() {
				ui.Row(u.Key("mon-hist-hdr")).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
					ui.Text(u, c.tr("历史趋势")).Grow(1).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary)
					toggleLbl := c.tr("展开")
					if c.HistoryExpanded {
						toggleLbl = c.tr("收起")
					}
					if mSecondaryBtn(u, p, "mon-hist-toggle", toggleLbl, false).MinHeight(34).Padding(4, 10).Clicked() {
						c.HistoryExpanded = !c.HistoryExpanded
					}
				})
				if c.HistoryExpanded {
					c.renderMobileHistoryCharts(u, p, sess, "mon-hist")
				}
			})

			// Process list with search, sort (CPU / Mem / PID), and pagination (20 per page)
			mCard(u.Key("mon-procs-card"), p, func() {
				ui.Row(u).FillWidth().AlignItems(ui.Center).Children(func() {
					ui.Text(u, c.tr("远端进程")).Grow(1).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary)
					if mSecondaryBtn(u, p, "mon-load-procs", c.tr("拉取进程"), sess.ProcessLoading).MinHeight(34).Clicked() {
						c.RefreshProcesses(sess)
					}
				})
				procIn := ui.TextInput(u.Key("mon-proc-search"), &c.ProcessSearch).FillWidth().MinHeight(38).
					Placeholder(c.tr("搜索进程名、用户或 PID")).Label(c.tr("搜索进程")).
					Radius(radiusInner).Border(hairline, p.BorderStrong).Background(p.SubSheet).FontSize(fontBody)
				if procIn.Changed() {
					c.ProcessPage = 0
				}
				if mSegmented(u, p, "mon-proc-sort", []string{"CPU", c.tr("内存"), "PID"}, &c.ProcessSortIdx) {
					c.ProcessPage = 0
				}
				if sess.ProcessError != "" {
					ui.Text(u, sess.ProcessError).FontSize(fontCaption).TextColor(p.Vermilion)
				}

				filteredProcs := c.filteredSortedProcesses(sess.Processes)
				const procPageSize = 20
				totalProcs := len(filteredProcs)
				totalPages := max(1, (totalProcs+procPageSize-1)/procPageSize)
				if c.ProcessPage >= totalPages {
					c.ProcessPage = totalPages - 1
				}
				if c.ProcessPage < 0 {
					c.ProcessPage = 0
				}
				startIdx := c.ProcessPage * procPageSize
				endIdx := min(startIdx+procPageSize, totalProcs)

				var procTarget monitor.ProcessTarget
				if sess.DialRes != nil {
					procTarget.Client = sess.DialRes.Client
				}
				for i := startIdx; i < endIdx; i++ {
					proc := filteredProcs[i]
					canEnd := procTarget.CanEnd(proc)
					ui.Row(u.Key("proc-"+itoa(proc.PID))).FillWidth().Padding(6, 0).Gap(8).AlignItems(ui.Center).
						BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle).Children(func() {
						ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
							ui.Text(u, proc.Command).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
							ui.Text(u, fmt.Sprintf("PID %d  %s  CPU %.1f%%  MEM %.1f%%", proc.PID, c.MaskText(proc.User), proc.CPUPct, proc.MemPct)).
								FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
						})
						if canEnd {
							if mDangerBtn(u, p, "proc-kill-"+itoa(proc.PID), c.tr("结束"), false).MinHeight(32).Padding(4, 10).Clicked() {
								cp := proc
								c.PendingEndProc = &cp
								c.PendingEndProcOpen = true
							}
						}
					})
				}

				if totalProcs > 0 {
					ui.Row(u.Key("mon-proc-pager")).FillWidth().Padding(6, 0, 0, 0).Gap(8).AlignItems(ui.Center).
						BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle).Children(func() {
						if mSecondaryBtn(u, p, "proc-prev-page", c.tr("上一页"), c.ProcessPage <= 0).MinHeight(34).Padding(4, 10).Clicked() {
							c.ProcessPage--
						}
						ui.Row(u.Key("proc-page-info")).Grow(1).Justify(ui.Center).AlignItems(ui.Center).Children(func() {
							mNumericText(u, "proc-page-num", fmt.Sprintf("%d / %d (%d)", c.ProcessPage+1, totalPages, totalProcs)).
								FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
						})
						if mSecondaryBtn(u, p, "proc-next-page", c.tr("下一页"), c.ProcessPage >= totalPages-1).MinHeight(34).Padding(4, 10).Clicked() {
							c.ProcessPage++
						}
					})
				}
			})
		})
	})

	// End process confirmation sheet
	if c.PendingEndProc != nil {
		proc := *c.PendingEndProc
		c.mSheet(u, p, &c.PendingEndProcOpen, c.tr("确认结束进程"), []float32{0.4}, func() {
			ui.Text(u, c.trf("向 PID %d (%s) 发送 SIGTERM？", proc.PID, proc.Command)).FontSize(fontBody).TextColor(p.TextPrimary)
			ui.Row(u).FillWidth().Gap(8).Children(func() {
				if mSecondaryBtn(u, p, "proc-end-cancel", c.tr("取消"), false).Grow(1).Clicked() {
					c.PendingEndProcOpen = false
				}
				if mDangerBtn(u, p, "proc-end-ok", c.tr("确认结束"), false).Grow(1).Clicked() {
					c.PendingEndProcOpen = false
					c.EndRemoteProcess(sess, proc)
				}
			})
		})
	}

	// 8-tab server detail & IP purity sheet
	c.renderServerDetailSheet(u, p, sess)
}

func (c *Controller) filteredSortedProcesses(procs []monitor.Process) []monitor.Process {
	q := strings.ToLower(strings.TrimSpace(c.ProcessSearch))
	out := make([]monitor.Process, 0, len(procs))
	for _, pr := range procs {
		if q != "" {
			hay := strings.ToLower(pr.Command + " " + pr.User + " " + strconv.Itoa(pr.PID))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		out = append(out, pr)
	}
	slices.SortStableFunc(out, func(a, b monitor.Process) int {
		switch c.ProcessSortIdx {
		case 1: // Memory desc
			if a.MemPct != b.MemPct {
				if a.MemPct > b.MemPct {
					return -1
				}
				return 1
			}
		case 2: // PID asc
			if a.PID != b.PID {
				if a.PID < b.PID {
					return -1
				}
				return 1
			}
		default: // CPU desc
			if a.CPUPct != b.CPUPct {
				if a.CPUPct > b.CPUPct {
					return -1
				}
				return 1
			}
		}
		if a.PID < b.PID {
			return -1
		}
		if a.PID > b.PID {
			return 1
		}
		return 0
	})
	return out
}

// --- 2. Command Snippets ---

func (c *Controller) collectSnippetCategories() []string {
	seen := make(map[string]bool)
	var out []string
	for _, sn := range c.Snippets {
		if cat := strings.TrimSpace(sn.Category); cat != "" && !seen[cat] {
			seen[cat] = true
			out = append(out, cat)
		}
	}
	slices.Sort(out)
	return out
}

func (c *Controller) filteredSnippets(search string) []core.Snippet {
	q := strings.ToLower(strings.TrimSpace(search))
	out := make([]core.Snippet, 0, len(c.Snippets))
	for _, sn := range c.Snippets {
		if c.SnippetFavOnly && !sn.Favorite {
			continue
		}
		if c.SnippetCategory != "" && strings.TrimSpace(sn.Category) != c.SnippetCategory {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(sn.Title+" "+sn.Category+" "+sn.Template), q) {
			continue
		}
		out = append(out, sn)
	}
	slices.SortStableFunc(out, func(a, b core.Snippet) int {
		if a.Favorite != b.Favorite {
			if a.Favorite {
				return -1
			}
			return 1
		}
		return strings.Compare(strings.ToLower(a.Title), strings.ToLower(b.Title))
	})
	return out
}

func (c *Controller) renderSnippetFilterChips(u *ui.Context, p theme.Palette, prefix string) {
	cats := c.collectSnippetCategories()
	ui.ScrollHorizontal(u.Key(prefix+"-chips")).FillWidth().Shrink(0).Padding(0, 12, 8, 12).Gap(6).Children(func() {
		if mChip(u, p, prefix+"-all", c.tr("全部"), !c.SnippetFavOnly && c.SnippetCategory == "").Clicked() {
			c.SnippetFavOnly = false
			c.SnippetCategory = ""
		}
		if mChip(u, p, prefix+"-fav", c.tr("仅收藏"), c.SnippetFavOnly).Clicked() {
			c.SnippetFavOnly = !c.SnippetFavOnly
		}
		for _, cat := range cats {
			cat := cat
			if mChip(u, p, prefix+"-cat-"+cat, cat, c.SnippetCategory == cat).Clicked() {
				if c.SnippetCategory == cat {
					c.SnippetCategory = ""
				} else {
					c.SnippetCategory = cat
				}
			}
		}
	})
}

func (c *Controller) renderSnippetsPanel(u *ui.Context, p theme.Palette) {
	ui.Row(u.Key("snip-search-row")).FillWidth().Padding(0, 12, 8, 12).Children(func() {
		ui.TextInput(u.Key("snip-search"), &c.SnippetSearch).FillWidth().MinHeight(40).
			Placeholder(c.tr("搜索片段标题、分组或命令")).Label(c.tr("搜索片段")).Radius(radiusInner).
			Border(hairline, p.BorderStrong).Background(p.Island).FontSize(fontBody)
	})
	c.renderSnippetFilterChips(u, p, "snip-flt")

	list := c.filteredSnippets(c.SnippetSearch)
	if len(list) == 0 {
		mEmptyState(u, p, theme.IconSnippet, c.tr("暂无命令片段"), c.tr("新建片段"), func() {
			c.SnippetForm = SnippetFormState{Open: true, Category: "常用", AutoEnter: true}
		})
	} else {
		ui.Scroll(u.Key("snip-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(2, 12, 16, 12).Gap(8).Children(func() {
				for _, sn := range list {
					sn := sn
					mCard(u.Key("snip-card-"+sn.ID), p, func() {
						ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
							if sn.Favorite {
								ui.Icon(u, theme.IconStar).FontSize(14).TextColor(p.Accent)
							}
							ui.Text(u, sn.Title).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
							mBadge(u, p, sn.Category, false, false)
						})
						ui.Text(u, sn.Template).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary).MaxLines(2)
						ui.Row(u).FillWidth().Gap(6).Children(func() {
							if mPrimaryBtn(u, p, "snip-run-"+sn.ID, c.tr("发送执行"), false).Grow(1).MinHeight(36).Clicked() {
								c.TriggerSnippet(sn)
							}
							if mSecondaryBtn(u, p, "snip-edit-"+sn.ID, c.tr("编辑"), false).MinHeight(36).Clicked() {
								c.SnippetForm = SnippetFormState{
									Open: true, EditingID: sn.ID, Title: sn.Title, Category: sn.Category,
									Template: sn.Template, AutoEnter: sn.AutoEnter, RequireConfirm: sn.RequireConfirm, Favorite: sn.Favorite,
								}
							}
							if mDangerBtn(u, p, "snip-del-"+sn.ID, c.tr("删除"), false).MinHeight(36).Clicked() {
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
	title := c.tr("新建片段")
	if f.EditingID != "" {
		title = c.tr("编辑片段")
	}
	c.mSheet(u, p, &f.Open, title, []float32{0.82}, func() {
		mField(u, p, "sf-title", c.tr("标题"), &f.Title, c.tr("查看 Nginx 错误日志"), false)
		mField(u, p, "sf-cat", c.tr("分类"), &f.Category, c.tr("运维"), false)
		ui.Text(u, c.tr("命令模板")).FontSize(fontCaption).TextColor(p.TextSecondary)
		ui.TextArea(u.Key("sf-tmpl"), &f.Template).FillWidth().Height(120).
			Placeholder(c.tr("支持 {{变量=默认值}}")).
			Font(theme.ContextMono(u)).FontSize(fontBody).Radius(radiusInner).
			Border(hairline, p.BorderStrong).Background(p.SubSheet).Label(c.tr("命令模板"))
		mSwitchRow(u, p, "sf-fav", c.tr("设为收藏"), "", &f.Favorite)
		mSwitchRow(u, p, "sf-enter", c.tr("发送后自动回车执行"), "", &f.AutoEnter)
		mSwitchRow(u, p, "sf-confirm", c.tr("执行前要求确认"), "", &f.RequireConfirm)
		if f.ErrorMsg != "" {
			ui.Text(u, f.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "sf-save", c.tr("保存片段"), false).FillWidth().Clicked() {
			_ = c.SaveSnippetForm()
		}
	})

	c.renderSnippetRunSheet(u, p)
}

func (c *Controller) renderSnippetRunSheet(u *ui.Context, p theme.Palette) {
	m := &c.SnippetRun
	c.mSheet(u, p, &m.Open, c.tr("确认发送")+" "+m.Snippet.Title, []float32{0.72, 0.9}, func() {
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
		connected := c.connectedSessions()
		if len(connected) >= 2 {
			mSectionTitle(u, p, c.tr("发送目标"))
			mSegmented(u, p, "srun-target-mode", []string{c.tr("当前会话"), c.tr("广播目标"), c.tr("自定义多选")}, &m.TargetMode)
			if m.TargetMode == 2 {
				if m.SelectedSessions == nil {
					m.SelectedSessions = map[string]bool{}
				}
				ui.Row(u.Key("srun-target-chips")).FillWidth().Gap(6).Wrap().Children(func() {
					for _, s := range connected {
						s := s
						sel := m.SelectedSessions[s.ID]
						if mChip(u, p, "srun-s-"+s.ID, c.MaskText(s.Title, s.ConnCfg.Username), sel).Clicked() {
							if sel {
								delete(m.SelectedSessions, s.ID)
							} else {
								m.SelectedSessions[s.ID] = true
							}
						}
					}
				})
			}
		}
		preview := core.RenderSnippet(m.Snippet.Template, m.Values)
		m.Preview = preview
		mCard(u, p, func() {
			ui.Text(u, preview).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary)
		})
		if m.Dangerous || core.IsDangerousCommand(preview) {
			ui.Text(u, c.tr("检测到高危系统命令，请确认目标服务器后再执行")).FontSize(fontCaption).FontWeight(600).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "srun-confirm", c.tr("发送到终端"), false).FillWidth().Clicked() {
			c.ConfirmSnippetRun()
		}
	})
}

// --- 3. Port Forwarding (-L / -R / -D) ---

func (c *Controller) renderTunnelsPanel(u *ui.Context, p theme.Palette) {
	if len(c.Forwards) == 0 {
		mEmptyState(u, p, theme.IconRoute, c.tr("暂无端口转发规则"), c.tr("新建转发"), func() {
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
								mBadge(u, p, c.tr("运行中"), true, false)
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
							ui.Text(u, c.trf("连接数 %d  已转发 %s  速率 %s/s",
								stats.ActiveConns, mewosftp.FormatIECBytes(stats.TotalBytes), mewosftp.FormatIECBytes(stats.BytesPerSec))).
								FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.Live)
						} else if stats.LastError != "" {
							ui.Text(u, c.MaskText(stats.LastError)).FontSize(fontCaption).TextColor(p.Vermilion)
						}
						ui.Row(u).FillWidth().Gap(6).Children(func() {
							toggleLabel := c.tr("启动")
							if stats.Active {
								toggleLabel = c.tr("停止")
							}
							if mPrimaryBtn(u, p, "fwd-toggle-"+rule.ID, toggleLabel, false).Grow(1).MinHeight(36).Clicked() {
								c.TogglePortForward(rule)
							}
							if mSecondaryBtn(u, p, "fwd-edit-"+rule.ID, c.tr("编辑"), false).MinHeight(36).Clicked() {
								c.OpenEditForwardForm(rule)
							}
							if mDangerBtn(u, p, "fwd-del-"+rule.ID, c.tr("删除"), false).MinHeight(36).Clicked() {
								c.DeletePortForward(rule.ID)
							}
						})
					})
				}
			})
		})
	}

	f := &c.ForwardForm
	fwdTitle := c.tr("端口转发规则")
	if f.EditingID != "" {
		fwdTitle = c.tr("编辑端口转发")
	}
	c.mSheet(u, p, &f.Open, fwdTitle, []float32{0.82}, func() {
		mField(u, p, "ff-name", c.tr("规则名称"), &f.Name, c.tr("本地数据库映射"), false)
		mSegmented(u, p, "ff-kind", []string{c.tr("本地 -L"), c.tr("远程 -R"), c.tr("动态 -D")}, &f.KindIdx)
		if len(c.Connections) > 0 {
			ui.Text(u, c.tr("绑定主机")).FontSize(fontCaption).TextColor(p.TextSecondary)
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
				mField(u, p, "ff-baddr", c.tr("监听地址"), &f.BindAddr, "127.0.0.1", false)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "ff-bport", c.tr("监听端口"), &f.BindPort, "13306", false).Keyboard(ui.KeyboardNumber)
			})
		})
		if f.KindIdx != 2 {
			ui.Row(u).FillWidth().Gap(8).Children(func() {
				ui.Column(u).Grow(2).MinWidth(0).Children(func() {
					mField(u, p, "ff-thost", c.tr("目标地址"), &f.TargetHost, "127.0.0.1", false)
				})
				ui.Column(u).Grow(1).MinWidth(0).Children(func() {
					mField(u, p, "ff-tport", c.tr("目标端口"), &f.TargetPort, "3306", false).Keyboard(ui.KeyboardNumber)
				})
			})
		}
		mSwitchRow(u, p, "ff-standalone", c.tr("使用独立后台 SSH 隧道"), "", &f.Standalone)
		mSwitchRow(u, p, "ff-autostart", c.tr("连接主机时自动拉起"), "", &f.AutoStart)
		if f.ErrorMsg != "" {
			ui.Text(u, f.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "ff-save", c.tr("保存转发规则"), false).FillWidth().Clicked() {
			_ = c.SaveForwardForm()
		}
	})
}

// --- 4. SSH Key Vault ---

const keyGroupUngroupedFilter = "__ungrouped__"

func (c *Controller) keyGroupName(groupID string) string {
	for _, g := range c.KeyGroups {
		if g.ID == groupID {
			return g.Name
		}
	}
	return ""
}

func (c *Controller) filteredSSHKeys() []core.SSHKeyRecord {
	out := make([]core.SSHKeyRecord, 0, len(c.SSHKeys))
	for _, k := range c.SSHKeys {
		switch c.SelectedKeyGroupID {
		case "":
			out = append(out, k)
		case keyGroupUngroupedFilter:
			if k.GroupID == "" {
				out = append(out, k)
			}
		default:
			if k.GroupID == c.SelectedKeyGroupID {
				out = append(out, k)
			}
		}
	}
	return out
}

func (c *Controller) countKeyHostRefs(keyID string) int {
	n := 0
	for _, conn := range c.Connections {
		if conn.KeyID == keyID {
			n++
		}
	}
	return n
}

func (c *Controller) renderKeysPanel(u *ui.Context, p theme.Palette) {
	// Key group filter bar
	ungroupedCnt := 0
	groupCnts := make(map[string]int, len(c.KeyGroups))
	for _, k := range c.SSHKeys {
		if k.GroupID == "" {
			ungroupedCnt++
		} else {
			groupCnts[k.GroupID]++
		}
	}
	ui.ScrollHorizontal(u.Key("keys-group-chips")).FillWidth().Shrink(0).Padding(0, 12, 8, 12).Gap(6).Children(func() {
		if mChip(u, p, "kgrp-all", fmt.Sprintf("%s (%d)", c.tr("全部"), len(c.SSHKeys)), c.SelectedKeyGroupID == "").Clicked() {
			c.SelectedKeyGroupID = ""
		}
		if mChip(u, p, "kgrp-none", fmt.Sprintf("%s (%d)", c.tr("未分组"), ungroupedCnt), c.SelectedKeyGroupID == keyGroupUngroupedFilter).Clicked() {
			c.SelectedKeyGroupID = keyGroupUngroupedFilter
		}
		for _, g := range c.KeyGroups {
			g := g
			lbl := fmt.Sprintf("%s (%d)", g.Name, groupCnts[g.ID])
			if mChip(u, p, "kgrp-"+g.ID, lbl, c.SelectedKeyGroupID == g.ID).Clicked() {
				if c.SelectedKeyGroupID == g.ID {
					c.SelectedKeyGroupID = ""
				} else {
					c.SelectedKeyGroupID = g.ID
				}
			}
		}
		if mChip(u, p, "kgrp-manage", c.tr("分组管理"), c.KeyGroupSheetOpen).Clicked() {
			c.KeyGroupSheetOpen = true
		}
	})

	visibleKeys := c.filteredSSHKeys()
	if len(visibleKeys) == 0 {
		mEmptyState(u, p, theme.IconKey, c.tr("密钥库为空"), c.tr("生成或导入密钥"), func() {
			c.KeyForm = KeyFormState{Open: true, Mode: 0}
			if c.SelectedKeyGroupID != "" && c.SelectedKeyGroupID != keyGroupUngroupedFilter {
				c.KeyForm.GroupID = c.SelectedKeyGroupID
			}
		})
	} else {
		ui.Scroll(u.Key("keys-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(4, 12, 16, 12).Gap(8).Children(func() {
				for idx, k := range visibleKeys {
					k := k
					card := mCard(u.Key("key-card-"+k.ID), p, func() {
						openBtn := applyMobileCardPressMicro(u, ui.ButtonBase(u.Key("key-open-"+k.ID)).FillWidth().Radius(radiusInner).Label(k.Name))
						openBtn.Children(func() {
							ui.Column(u).FillWidth().Gap(4).Children(func() {
								ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
									ui.Icon(u, theme.IconKey).FontSize(16).TextColor(p.Accent)
									ui.Text(u, k.Name).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
									if gName := c.keyGroupName(k.GroupID); gName != "" {
										mBadge(u, p, gName, true, false)
									}
									mBadge(u, p, k.Algorithm, false, false)
								})
								ui.Text(u, k.FingerprintSHA256).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
							})
						})
						if openBtn.Clicked() {
							c.KeyDetailID = k.ID
							c.KeyDetailOpen = true
						}
						ui.Row(u).FillWidth().Gap(6).Children(func() {
							if mSecondaryBtn(u, p, "key-copy-"+k.ID, c.tr("复制公钥"), false).Grow(1).MinHeight(36).Clicked() {
								c.CopyKeyPublicKey(k)
							}
							if mSecondaryBtn(u, p, "key-deploy-"+k.ID, c.tr("复制部署命令"), strings.TrimSpace(k.PublicKey) == "").Grow(1).MinHeight(36).Clicked() {
								c.CopyKeyDeployCommand(k)
							}
							if mDangerBtn(u, p, "key-del-"+k.ID, c.tr("删除"), false).MinHeight(36).Clicked() {
								c.DeleteSSHKey(k)
							}
						})
					})
					if !u.Preferences().ReduceMotion {
						card.Transition(theme.TransListItem(idx))
					}
				}
			})
		})
	}

	f := &c.KeyForm
	c.mSheet(u, p, &f.Open, c.tr("SSH 密钥管理"), []float32{0.84, 0.94}, func() {
		mSegmented(u, p, "kf-mode", []string{c.tr("本地生成"), c.tr("粘贴或文件导入")}, &f.Mode)
		mField(u, p, "kf-name", c.tr("密钥名称"), &f.Name, c.tr("主力 Ed25519"), false)
		if len(c.KeyGroups) > 0 {
			ui.Text(u, c.tr("所属分组")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			ui.ScrollHorizontal(u.Key("kf-grp-pick")).FillWidth().Gap(6).Children(func() {
				if mChip(u, p, "kf-grp-none", c.tr("未分组"), f.GroupID == "").Clicked() {
					f.GroupID = ""
				}
				for _, g := range c.KeyGroups {
					g := g
					if mChip(u, p, "kf-grp-"+g.ID, g.Name, f.GroupID == g.ID).Clicked() {
						f.GroupID = g.ID
					}
				}
			})
		}
		if f.Mode == 0 {
			mSegmented(u, p, "kf-algo", []string{"Ed25519", "RSA 3072", "RSA 4096", "ECDSA"}, &f.AlgoIdx)
			mField(u, p, "kf-comment", c.tr("备注"), &f.Comment, c.tr("可选，如 android@mewossh"), false)
			mField(u, p, "kf-pass", c.tr("私钥口令"), &f.Passphrase, c.tr("可选，留空无口令"), true)
		} else {
			if mSecondaryBtn(u, p, "kf-pick-file", c.tr("选择私钥文件"), f.Busy).FillWidth().MinHeight(40).Clicked() {
				c.PickKeyPrivateFileAsync()
			}
			if f.ImportFilePath != "" {
				ui.Text(u, f.ImportFilePath).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.Accent).SingleLine().Ellipsis("…")
			}
			ui.Text(u, c.tr("私钥文本")).FontSize(fontCaption).TextColor(p.TextSecondary)
			ui.TextArea(u.Key("kf-raw"), &f.RawPrivate).FillWidth().Height(140).
				Placeholder(c.tr("粘贴 OpenSSH、PEM 或 PuTTY PPK 私钥")).
				Font(theme.ContextMono(u)).FontSize(fontCaption).Radius(radiusInner).
				Border(hairline, p.BorderStrong).Background(p.SubSheet).Label(c.tr("私钥文本"))
			mField(u, p, "kf-import-pass", c.tr("私钥解密口令"), &f.Passphrase, c.tr("加密私钥时填写"), true)
		}
		if f.ErrorMsg != "" {
			ui.Text(u, f.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		btnLabel := c.tr("生成并存入保险箱")
		if f.Mode == 1 {
			btnLabel = c.tr("验证并导入保险箱")
		}
		if mPrimaryBtn(u, p, "kf-submit", btnLabel, f.Busy).FillWidth().Clicked() {
			c.SubmitKeyFormAsync()
		}
	})
	if !f.Open {
		f.RawPrivate = ""
		f.Passphrase = ""
		f.ImportFilePath = ""
	}

	c.renderKeyDetailSheet(u, p)
	c.renderKeyGroupSheet(u, p)
}

func (c *Controller) renderKeyDetailSheet(u *ui.Context, p theme.Palette) {
	var target *core.SSHKeyRecord
	for i := range c.SSHKeys {
		if c.SSHKeys[i].ID == c.KeyDetailID {
			target = &c.SSHKeys[i]
			break
		}
	}
	if target == nil {
		c.KeyDetailOpen = false
		return
	}
	k := *target
	c.mSheet(u, p, &c.KeyDetailOpen, c.tr("密钥详情"), []float32{0.76, 0.92}, func() {
		mCard(u.Key("kdet-meta"), p, func() {
			ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(u, k.Name).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
				algo := k.Algorithm
				if k.Bits > 0 {
					algo = fmt.Sprintf("%s %d", k.Algorithm, k.Bits)
				}
				mBadge(u, p, algo, true, false)
			})
			detailKVRow(u, p, "kdet-fp", c.tr("指纹"), k.FingerprintSHA256, true)
			detailKVRow(u, p, "kdet-refs", c.tr("引用主机"), strconv.Itoa(c.countKeyHostRefs(k.ID)), true)
		})

		if len(c.KeyGroups) > 0 {
			ui.Text(u, c.tr("所属分组")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			ui.ScrollHorizontal(u.Key("kdet-grp-pick")).FillWidth().Gap(6).Children(func() {
				if mChip(u, p, "kdet-grp-none", c.tr("未分组"), k.GroupID == "").Clicked() && k.GroupID != "" {
					_ = c.MoveSSHKeyToGroup(k.ID, "")
				}
				for _, g := range c.KeyGroups {
					g := g
					if mChip(u, p, "kdet-grp-"+g.ID, g.Name, k.GroupID == g.ID).Clicked() && k.GroupID != g.ID {
						_ = c.MoveSSHKeyToGroup(k.ID, g.ID)
					}
				}
			})
		}

		if strings.TrimSpace(k.PublicKey) != "" {
			ui.Text(u, c.tr("公钥内容")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			mCard(u.Key("kdet-pub"), p, func() {
				ui.Text(u, strings.TrimSpace(k.PublicKey)).FillWidth().FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
			})
		}

		ui.Row(u.Key("kdet-actions")).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "kdet-copy-pub", c.tr("复制公钥"), strings.TrimSpace(k.PublicKey) == "").Grow(1).Clicked() {
				c.CopyKeyPublicKey(k)
			}
			if mPrimaryBtn(u, p, "kdet-copy-dep", c.tr("复制部署命令"), strings.TrimSpace(k.PublicKey) == "").Grow(1).Clicked() {
				c.CopyKeyDeployCommand(k)
			}
		})
	})
}

func (c *Controller) renderKeyGroupSheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.KeyGroupSheetOpen, c.tr("分组管理"), []float32{0.68, 0.88}, func() {
		if mPrimaryBtn(u, p, "kgrp-new-btn", c.tr("新建分组"), false).FillWidth().Clicked() {
			c.KeyGroupForm = KeyGroupFormState{Open: true}
		}
		if len(c.KeyGroups) == 0 {
			ui.Text(u, c.tr("暂无密钥分组")).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		for _, g := range c.KeyGroups {
			g := g
			mCard(u.Key("kgrp-card-"+g.ID), p, func() {
				ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(u, g.Name).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					if mSecondaryBtn(u, p, "kgrp-edit-"+g.ID, c.tr("编辑"), false).MinHeight(34).Clicked() {
						c.KeyGroupForm = KeyGroupFormState{Open: true, EditingID: g.ID, Name: g.Name}
					}
					if mDangerBtn(u, p, "kgrp-del-"+g.ID, c.tr("删除"), false).MinHeight(34).Clicked() {
						c.DeleteKeyGroup(g.ID)
					}
				})
			})
		}
	})

	gf := &c.KeyGroupForm
	gTitle := c.tr("新建分组")
	if gf.EditingID != "" {
		gTitle = c.tr("编辑分组")
	}
	c.mSheet(u, p, &gf.Open, gTitle, []float32{0.44}, func() {
		mField(u, p, "kgrpf-name", c.tr("分组名称"), &gf.Name, c.tr("生产环境密钥"), false)
		if gf.ErrorMsg != "" {
			ui.Text(u, gf.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "kgrpf-save", c.tr("保存"), false).FillWidth().Clicked() {
			_ = c.SaveKeyGroupForm()
		}
	})
}

func (c *Controller) formatUptime(sec int64) string {
	if c.Prefs.Language != "en" {
		return monitor.FormatUptime(sec)
	}
	if sec < 0 {
		sec = 0
	}
	if sec < 60 {
		return fmt.Sprintf("%ds", sec)
	}
	mins := (sec / 60) % 60
	hours := (sec / 3600) % 24
	days := sec / 86400
	switch {
	case days > 0:
		return fmt.Sprintf("%dd %dh %dm", days, hours, mins)
	case hours > 0:
		return fmt.Sprintf("%dh %dm", hours, mins)
	default:
		return fmt.Sprintf("%dm", mins)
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
