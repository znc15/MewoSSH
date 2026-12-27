package mobileapp

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"mewossh/internal/core"
	"mewossh/internal/monitor"
	mewosftp "mewossh/internal/sftp"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
)

// Server detail drawer tab indices (8-tab desktop parity).
const (
	DetailTabOverview   = 0
	DetailTabIPPurity   = 1
	DetailTabHistory    = 2
	DetailTabHardware   = 3
	DetailTabStorage    = 4
	DetailTabNetwork    = 5
	DetailTabProcesses  = 6
	DetailTabContainers = 7
)

var detailTabLabels = []string{
	"概览",
	"IP 纯净度",
	"历史曲线",
	"硬件系统",
	"存储挂载",
	"网络端口",
	"进程服务",
	"容器环境",
}

// IPPurityState owns the asynchronous IP purity lookup lifecycle inside Server Detail.
type IPPurityState struct {
	SessionID string
	QueryIP   string
	TargetIP  string
	Loading   bool
	Result    *core.NetworkRouteInfo
	ErrorMsg  string

	epoch  uint64
	cancel context.CancelFunc
}

// SwitchDetailTab switches the active server detail section and computes slide polarity.
func (c *Controller) SwitchDetailTab(tab int) {
	if tab < 0 || tab >= len(detailTabLabels) || tab == c.DetailTab {
		return
	}
	if tab > c.DetailTab {
		c.detailSlideDir = 1
	} else {
		c.detailSlideDir = -1
	}
	c.DetailTab = tab
}

// StopIPPurityLookup cancels any in-flight IP purity query safely.
func (c *Controller) StopIPPurityLookup() {
	c.IPPurity.epoch++
	if c.IPPurity.cancel != nil {
		c.IPPurity.cancel()
		c.IPPurity.cancel = nil
	}
	c.IPPurity.Loading = false
}

// LookupIPPurityAsync queries IP reputation, ASN, and DNSBL data in a background worker.
func (c *Controller) LookupIPPurityAsync(sess *Session, ip string, forceRefresh bool) {
	target := strings.TrimSpace(ip)
	if target == "" {
		c.IPPurity.ErrorMsg = c.tr("请输入有效的 IPv4 或 IPv6 地址")
		return
	}
	c.StopIPPurityLookup()
	epoch := c.IPPurity.epoch
	ctx, cancel := context.WithTimeout(c.ctx, 18*time.Second)
	c.IPPurity.cancel = cancel
	if sess != nil {
		c.IPPurity.SessionID = sess.ID
	}
	c.IPPurity.TargetIP = target
	c.IPPurity.Loading = true
	c.IPPurity.ErrorMsg = ""

	lookupFn := c.lookupIPPurityFn
	if lookupFn == nil {
		lookupFn = func(ctx context.Context, addr string, force bool) core.NetworkRouteInfo {
			return monitor.LookupIPPurity(ctx, addr, nil, force)
		}
	}

	go func() {
		info := lookupFn(ctx, target, forceRefresh)
		cancel()
		posted := c.postUI(func() {
			if c.IPPurity.epoch != epoch {
				return
			}
			c.IPPurity.cancel = nil
			c.IPPurity.Loading = false
			resCopy := info
			c.IPPurity.Result = &resCopy
			if info.Purity != nil && info.Purity.ErrorNote != "" {
				c.IPPurity.ErrorMsg = info.Purity.ErrorNote
			} else if info.LookupNote != "" && info.Purity == nil {
				c.IPPurity.ErrorMsg = info.LookupNote
			}
			c.Invalidate()
		})
		if !posted {
			return
		}
	}()
}

func detailPeerIP(sess *Session) string {
	if sess == nil {
		return ""
	}
	if ip := strings.TrimSpace(sess.Metrics.Route.PeerIP); ip != "" {
		return ip
	}
	return strings.TrimSpace(sess.ConnCfg.Host)
}

func detailEgressIPv4(sess *Session) string {
	if sess == nil {
		return ""
	}
	if sess.ServerDetail != nil && strings.TrimSpace(sess.ServerDetail.EgressIPv4) != "" {
		return strings.TrimSpace(sess.ServerDetail.EgressIPv4)
	}
	return strings.TrimSpace(sess.Metrics.Route.EgressIPv4)
}

func detailEgressIPv6(sess *Session) string {
	if sess == nil {
		return ""
	}
	if sess.ServerDetail != nil && strings.TrimSpace(sess.ServerDetail.EgressIPv6) != "" {
		return strings.TrimSpace(sess.ServerDetail.EgressIPv6)
	}
	return strings.TrimSpace(sess.Metrics.Route.EgressIPv6)
}

func detailPrimaryServerIP(sess *Session) string {
	if v4 := detailEgressIPv4(sess); v4 != "" {
		return v4
	}
	if v6 := detailEgressIPv6(sess); v6 != "" {
		return v6
	}
	return detailPeerIP(sess)
}

func (c *Controller) renderServerDetailSheet(u *ui.Context, p theme.Palette, sess *Session) {
	if sess == nil {
		return
	}
	bg := p.Island
	mobile.Sheet(u, &c.DetailSheetOpen, mobile.SheetOptions{
		Detents:    []float32{0.84, 0.96},
		Background: &bg,
		Label:      c.tr("服务器详细信息"),
	}, func() {
		ui.Column(u).Fill().Children(func() {
			// Header
			ui.Row(u.Key("det-header")).FillWidth().MinHeight(48).Padding(4, 12, 8, 16).Gap(8).AlignItems(ui.Center).
				BorderWidth(0, 0, hairline, 0).BorderColor(p.BorderSubtle).Children(func() {
				ui.Text(u, c.tr("服务器详细信息")).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).
					TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				if mIconBtn(u, p, "det-refresh", c.tr("刷新"), theme.IconRefresh, sess.DetailLoading).Size(36, 36).Clicked() {
					c.RefreshServerDetail(sess)
				}
				if mIconBtn(u, p, "det-close", c.tr("关闭"), theme.IconClose, false).Size(36, 36).Clicked() {
					c.DetailSheetOpen = false
				}
			})

			// 8-tab horizontal chip bar
			ui.ScrollHorizontal(u.Key("det-tabs")).FillWidth().Shrink(0).Padding(8, 12, 8, 12).Gap(6).Children(func() {
				for idx, lbl := range detailTabLabels {
					idx := idx
					if mChip(u, p, "det-tab-"+itoa(idx), c.tr(lbl), c.DetailTab == idx).Clicked() {
						c.SwitchDetailTab(idx)
					}
				}
			})

			// Body scroll with directional page transition
			_, _, bottom, _ := u.SafeArea()
			bottomPad := max(float32(20), 28-bottom)
			ui.Scroll(u.Key("det-scroll")).FillWidth().Grow(1).Basis(0).Children(func() {
				page := ui.Column(u.Key("det-page-" + itoa(c.DetailTab))).FillWidth().Padding(4, 14, bottomPad, 14).Gap(10)
				if !u.Preferences().ReduceMotion {
					page.Transition(theme.TransPage(c.detailSlideDir))
				}
				page.Children(func() {
					switch c.DetailTab {
					case DetailTabOverview:
						c.renderDetailOverviewTab(u, p, sess)
					case DetailTabIPPurity:
						c.renderDetailIPPurityTab(u, p, sess)
					case DetailTabHistory:
						c.renderMobileHistoryCharts(u, p, sess, "det-hist")
					case DetailTabHardware:
						c.renderDetailHardwareTab(u, p, sess)
					case DetailTabStorage:
						c.renderDetailStorageTab(u, p, sess)
					case DetailTabNetwork:
						c.renderDetailNetworkTab(u, p, sess)
					case DetailTabProcesses:
						c.renderDetailProcessesTab(u, p, sess)
					case DetailTabContainers:
						c.renderDetailContainersTab(u, p, sess)
					}
				})
			})
		})
	})
	if !c.DetailSheetOpen && c.IPPurity.Loading {
		c.StopIPPurityLookup()
	}
}

func detailKVRow(u *ui.Context, p theme.Palette, key, label, val string, mono bool) {
	if strings.TrimSpace(val) == "" {
		return
	}
	ui.Row(u.Key(key)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
		ui.Text(u, label).FontSize(fontCaption).TextColor(p.TextMuted).Shrink(0)
		t := ui.Text(u, val).Grow(1).MinWidth(0).FontSize(fontCaption).TextColor(p.TextPrimary).TextAlign(ui.End).MaxLines(2)
		if mono {
			t.Font(theme.ContextMono(u))
		}
	})
}

func (c *Controller) renderDetailOverviewTab(u *ui.Context, p theme.Palette, sess *Session) {
	m := sess.Metrics
	mCard(u.Key("det-ov-host"), p, func() {
		hostName := m.Hostname
		if hostName == "" {
			hostName = sess.Title
		}
		detailKVRow(u, p, "ov-host", c.tr("主机名"), c.MaskText(hostName, sess.ConnCfg.Username), true)
		detailKVRow(u, p, "ov-ep", c.tr("连接端点"), c.MaskEndpoint(sess.ConnCfg), true)
		detailKVRow(u, p, "ov-route", c.tr("连接路由"), c.connectionRouteLabel(sess.ConnCfg), false)
		osLine := strings.TrimSpace(m.PrettyOS)
		if osLine == "" {
			osLine = m.OSRelease
		}
		detailKVRow(u, p, "ov-os", c.tr("操作系统"), osLine, false)
		detailKVRow(u, p, "ov-arch", c.tr("系统架构"), m.Arch, true)
		if m.UptimeSec > 0 {
			detailKVRow(u, p, "ov-up", c.tr("运行时间"), c.formatUptime(m.UptimeSec), true)
		}
		if m.LoadAvailable {
			detailKVRow(u, p, "ov-load", c.tr("系统负载"), fmt.Sprintf("%.2f / %.2f / %.2f", m.Load1, m.Load5, m.Load15), true)
		}
	})

	mCard(u.Key("det-ov-res"), p, func() {
		ui.Row(u).FillWidth().AlignItems(ui.Center).Children(func() {
			ui.Text(u, c.trf("CPU (%d 核)", max(1, m.CPUCores))).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
			mNumericText(u, "det-ov-cpu", fmt.Sprintf("%.1f%%", m.CPUPercent)).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
		})
		mAnimatedTrack(u, "det-ov-cpu-bar", p.SubSheet, p.Accent, float32(clamp01(m.CPUPercent/100)), 4)

		var memPct float64
		if m.MemTotalBytes > 0 {
			memPct = float64(m.MemUsedBytes) / float64(m.MemTotalBytes)
		}
		ui.Row(u).FillWidth().AlignItems(ui.Center).Padding(4, 0, 0, 0).Children(func() {
			ui.Text(u, c.tr("内存")).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
			mNumericText(u, "det-ov-mem", fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(int64(m.MemUsedBytes)), mewosftp.FormatIECBytes(int64(m.MemTotalBytes)))).
				FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
		})
		mAnimatedTrack(u, "det-ov-mem-bar", p.SubSheet, p.Accent, float32(clamp01(memPct)), 4)

		ui.Row(u).FillWidth().AlignItems(ui.Center).Padding(4, 0, 0, 0).Children(func() {
			ui.Text(u, c.tr("磁盘")).Grow(1).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
			mNumericText(u, "det-ov-disk", fmt.Sprintf("%.1f%%", m.DiskUsedPct)).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
		})
		mAnimatedTrack(u, "det-ov-disk-bar", p.SubSheet, p.Accent, float32(clamp01(m.DiskUsedPct/100)), 4)
	})
}

func (c *Controller) renderDetailIPPurityTab(u *ui.Context, p theme.Palette, sess *Session) {
	peerIP := detailPeerIP(sess)
	egressV4 := detailEgressIPv4(sess)
	egressV6 := detailEgressIPv6(sess)
	primaryIP := detailPrimaryServerIP(sess)

	mCard(u.Key("det-ip-addrs"), p, func() {
		if peerIP != "" {
			detailKVRow(u, p, "ip-peer", c.tr("SSH 对端"), c.MaskText(peerIP, sess.ConnCfg.Username), true)
		}
		if egressV4 != "" {
			detailKVRow(u, p, "ip-v4", c.tr("出口 IPv4"), c.MaskText(egressV4, sess.ConnCfg.Username), true)
		}
		if egressV6 != "" {
			detailKVRow(u, p, "ip-v6", c.tr("出口 IPv6"), c.MaskText(egressV6, sess.ConnCfg.Username), true)
		}
		ui.Row(u.Key("det-ip-quick")).FillWidth().Gap(6).Wrap().Children(func() {
			if primaryIP != "" {
				if mChip(u, p, "ip-btn-self", c.tr("测本服务器"), false).Clicked() {
					c.LookupIPPurityAsync(sess, primaryIP, true)
				}
			}
			if peerIP != "" {
				if mChip(u, p, "ip-btn-peer", c.tr("测 SSH 对端"), false).Clicked() {
					c.LookupIPPurityAsync(sess, peerIP, true)
				}
			}
			if egressV4 != "" {
				if mChip(u, p, "ip-btn-v4", c.tr("测出口 IPv4"), false).Clicked() {
					c.LookupIPPurityAsync(sess, egressV4, true)
				}
			}
			if egressV6 != "" {
				if mChip(u, p, "ip-btn-v6", c.tr("测出口 IPv6"), false).Clicked() {
					c.LookupIPPurityAsync(sess, egressV6, true)
				}
			}
		})
	})

	// Manual IP lookup bar
	mCard(u.Key("det-ip-manual"), p, func() {
		ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			in := ui.TextInput(u.Key("det-ip-in"), &c.IPPurity.QueryIP).Grow(1).MinWidth(0).MinHeight(40).
				Placeholder(c.tr("输入任意 IPv4 或 IPv6")).Label(c.tr("IP 纯净度")).
				Font(theme.ContextMono(u)).FontSize(fontCaption).
				Autocorrect(false).Capitalize(ui.CapitalizeNone).ReturnKey(ui.ReturnSearch).
				Radius(radiusInner).Border(hairline, p.BorderStrong).Background(p.SubSheet)
			if c.Prefs.PrivacyMask {
				in.Password()
			}
			if in.Submitted() && !c.IPPurity.Loading {
				c.LookupIPPurityAsync(sess, c.IPPurity.QueryIP, true)
			}
			if mPrimaryBtn(u, p, "det-ip-go", c.tr("查询"), c.IPPurity.Loading).MinHeight(40).Padding(6, 14).Clicked() {
				c.LookupIPPurityAsync(sess, c.IPPurity.QueryIP, true)
			}
		})
		if c.IPPurity.Loading {
			ui.Row(u.Key("det-ip-loading")).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(u.Key("det-ip-spin")).Size(14, 14).TextColor(p.Accent)
				ui.Text(u, c.tr("正在检测 IP 纯净度与黑名单…")).FontSize(fontCaption).TextColor(p.TextSecondary)
			})
		}
		if c.IPPurity.ErrorMsg != "" {
			ui.Text(u, c.MaskText(c.IPPurity.ErrorMsg)).FontSize(fontCaption).TextColor(p.Vermilion)
		}
	})

	if res := c.IPPurity.Result; res != nil {
		mCard(u.Key("det-ip-res"), p, func() {
			targetDisp := res.PeerIP
			if res.Purity != nil && res.Purity.TargetIP != "" {
				targetDisp = res.Purity.TargetIP
			}
			if targetDisp == "" {
				targetDisp = c.IPPurity.TargetIP
			}
			ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Text(u, c.MaskText(targetDisp)).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).
					Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				if res.Purity != nil && res.Purity.Grade != "" {
					mBadge(u, p, res.Purity.Grade, res.Purity.Score >= 70, res.Purity.Score < 50)
				}
				if res.Purity != nil && res.Purity.Score > 0 {
					mNumericText(u, "det-ip-score", fmt.Sprintf("%d/100", res.Purity.Score)).
						FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
				}
			})

			detailKVRow(u, p, "ipr-asn", "ASN", c.maskSensitiveField(res.ASN), true)
			detailKVRow(u, p, "ipr-isp", "ISP", c.maskSensitiveField(res.ISP), false)
			detailKVRow(u, p, "ipr-org", c.tr("组织"), c.maskSensitiveField(res.Organization), false)
			loc := res.Location
			if loc == "" {
				parts := make([]string, 0, 3)
				for _, s := range []string{res.Country, res.Region, res.City} {
					if s != "" {
						parts = append(parts, s)
					}
				}
				loc = strings.Join(parts, " ")
			}
			detailKVRow(u, p, "ipr-loc", c.tr("归属地"), c.maskSensitiveField(loc), false)
			detailKVRow(u, p, "ipr-rdns", "PTR", c.MaskText(res.ReverseDNS), true)
			detailKVRow(u, p, "ipr-bgp", "BGP", c.MaskText(res.BGPPrefix), true)

			if pr := res.Purity; pr != nil {
				detailKVRow(u, p, "ipr-usage", c.tr("使用类型"), pr.UsageType, false)
				detailKVRow(u, p, "ipr-native", c.tr("原生属性"), pr.NativeIPHint, false)

				// Risk tags
				riskTags := collectPurityRiskTags(pr, c.tr)
				if len(riskTags) > 0 {
					ui.Row(u.Key("ipr-risks")).FillWidth().Gap(4).Wrap().Children(func() {
						for idx, tag := range riskTags {
							ui.Row(u.Key("ipr-rk-" + itoa(idx))).Children(func() {
								mBadge(u, p, tag.label, !tag.danger, tag.danger)
							})
						}
					})
				}

				// DNSBL results
				if pr.DNSBLChecked > 0 || len(pr.DNSBLResults) > 0 {
					ui.Divider(u)
					ui.Row(u.Key("ipr-dnsbl-hdr")).FillWidth().AlignItems(ui.Center).Children(func() {
						ui.Text(u, "DNSBL").Grow(1).FontSize(fontCaption).FontWeight(600).TextColor(p.TextPrimary)
						mNumericText(u, "ipr-dnsbl-cnt", c.trf("命中 %d / 已检 %d", pr.DNSBLListed, pr.DNSBLChecked)).
							FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary)
					})
					for idx, hit := range pr.DNSBLResults {
						lbl := hit.Label
						if lbl == "" {
							lbl = hit.Zone
						}
						ui.Row(u.Key("ipr-bl-"+itoa(idx))).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
							ui.Text(u, lbl).Grow(1).MinWidth(0).FontSize(fontCaption).TextColor(p.TextSecondary).SingleLine().Ellipsis("…")
							status := c.tr("正常")
							if !hit.Checked {
								status = c.tr("未响应")
							} else if hit.Listed {
								status = c.tr("已收录")
							}
							mBadge(u, p, status, hit.Checked && !hit.Listed, hit.Listed)
						})
					}
				}
			}
		})
	}
}

func (c *Controller) maskSensitiveField(val string) string {
	if c.Prefs.PrivacyMask && strings.TrimSpace(val) != "" {
		return "•••"
	}
	return val
}

type purityRiskTag struct {
	label  string
	danger bool
}

func collectPurityRiskTags(pr *core.IPPurityReport, tr func(string) string) []purityRiskTag {
	var out []purityRiskTag
	add := func(flag bool, label string, danger bool) {
		if flag {
			out = append(out, purityRiskTag{label: tr(label), danger: danger})
		}
	}
	add(pr.IsProxy, "代理", true)
	add(pr.IsVPN, "VPN", true)
	add(pr.IsTor, "Tor", true)
	add(pr.IsAbuser, "滥用风险", true)
	add(pr.IsBogon, "保留地址", true)
	add(pr.IsDatacenter, "数据中心", false)
	add(pr.IsCrawler, "爬虫", false)
	add(pr.IsRelay, "中继节点", false)
	add(pr.IsMobile, "移动网络", false)
	return out
}

func (c *Controller) renderDetailHardwareTab(u *ui.Context, p theme.Palette, sess *Session) {
	if sess.DetailLoading && sess.ServerDetail == nil {
		c.renderDetailLoadingBox(u, p)
		return
	}
	m := sess.Metrics
	d := sess.ServerDetail
	mCard(u.Key("det-hw-cpu"), p, func() {
		detailKVRow(u, p, "hw-model", c.tr("CPU 型号"), m.CPUModel, false)
		detailKVRow(u, p, "hw-lcores", c.tr("逻辑核心"), strconv.Itoa(max(1, m.CPUCores)), true)
		if d != nil {
			if d.CPUPhysicalCores > 0 {
				detailKVRow(u, p, "hw-pcores", c.tr("物理核心"), strconv.Itoa(d.CPUPhysicalCores), true)
			}
			detailKVRow(u, p, "hw-mhz", c.tr("主频"), d.CPUMHz, true)
			detailKVRow(u, p, "hw-cache", c.tr("缓存"), d.CPUCache, true)
		}
		detailKVRow(u, p, "hw-sys", c.tr("硬件型号"), m.SystemModel, false)
	})
	mCard(u.Key("det-hw-mem"), p, func() {
		if m.MemTotalBytes > 0 {
			detailKVRow(u, p, "hw-mtot", c.tr("总内存"), mewosftp.FormatIECBytes(int64(m.MemTotalBytes)), true)
		}
		if m.SwapTotalBytes > 0 {
			detailKVRow(u, p, "hw-swap", "Swap", fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(int64(m.SwapUsedBytes)), mewosftp.FormatIECBytes(int64(m.SwapTotalBytes))), true)
		}
		if d != nil {
			if d.HasMemAvailable {
				detailKVRow(u, p, "hw-mavail", c.tr("可用内存"), mewosftp.FormatIECBytes(int64(d.MemAvailableBytes)), true)
			}
			if d.HasMemCached {
				detailKVRow(u, p, "hw-mcache", c.tr("页面缓存"), mewosftp.FormatIECBytes(int64(d.MemCachedBytes)), true)
			}
			if d.HasMemBuffers {
				detailKVRow(u, p, "hw-mbuf", c.tr("缓冲区"), mewosftp.FormatIECBytes(int64(d.MemBuffersBytes)), true)
			}
		}
	})
	if d != nil {
		mCard(u.Key("det-hw-sys"), p, func() {
			detailKVRow(u, p, "hw-virt", c.tr("虚拟化"), d.Virtualization, false)
			detailKVRow(u, p, "hw-tz", c.tr("时区"), d.Timezone, true)
			detailKVRow(u, p, "hw-time", c.tr("系统时间"), d.SystemTime, true)
			detailKVRow(u, p, "hw-tcp", c.tr("拥塞控制"), d.TCPCongestion, true)
			detailKVRow(u, p, "hw-selinux", "SELinux", d.SELinuxStatus, true)
			detailKVRow(u, p, "hw-fd", c.tr("文件句柄上限"), d.FileLimit, true)
			detailKVRow(u, p, "hw-fw", c.tr("防火墙"), d.FirewallStatus, false)
		})
	}
}

func (c *Controller) renderDetailStorageTab(u *ui.Context, p theme.Palette, sess *Session) {
	if sess.DetailLoading && sess.ServerDetail == nil {
		c.renderDetailLoadingBox(u, p)
		return
	}
	m := sess.Metrics
	disks := m.Disks
	if len(disks) == 0 && m.DiskTotalBytes > 0 {
		mnt := m.DiskMount
		if mnt == "" {
			mnt = "/"
		}
		disks = []core.DiskMountSnapshot{{
			Mount: mnt, UsedBytes: m.DiskUsedBytes, TotalBytes: m.DiskTotalBytes, UsedPct: m.DiskUsedPct,
		}}
	}
	if len(disks) > 0 {
		mSectionTitle(u, p, c.tr("挂载点"))
		for i, dk := range disks {
			mCard(u.Key("det-dk-"+itoa(i)), p, func() {
				ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(u, dk.Mount).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					mNumericText(u, "det-dk-pct-"+itoa(i), fmt.Sprintf("%.1f%%", dk.UsedPct)).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
				})
				mAnimatedTrack(u, "det-dk-trk-"+itoa(i), p.SubSheet, p.Accent, float32(clamp01(dk.UsedPct/100)), 4)
				meta := fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(int64(dk.UsedBytes)), mewosftp.FormatIECBytes(int64(dk.TotalBytes)))
				if dk.Filesystem != "" {
					meta = dk.Filesystem + "  " + meta
				}
				ui.Text(u, meta).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
			})
		}
	}
	if d := sess.ServerDetail; d != nil {
		if len(d.Inodes) > 0 {
			mSectionTitle(u, p, "Inode")
			for i, ino := range d.Inodes {
				mCard(u.Key("det-ino-"+itoa(i)), p, func() {
					ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(u, ino.Mount).Grow(1).MinWidth(0).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine()
						mNumericText(u, "det-ino-pct-"+itoa(i), fmt.Sprintf("%.1f%%", ino.UsedPct)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.Accent)
					})
					mAnimatedTrack(u, "det-ino-trk-"+itoa(i), p.SubSheet, p.Accent, float32(clamp01(ino.UsedPct/100)), 4)
					ui.Text(u, fmt.Sprintf("%d / %d", ino.Used, ino.Total)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted)
				})
			}
		}
		if len(d.BlockDevices) > 0 {
			mSectionTitle(u, p, c.tr("块设备"))
			mCard(u.Key("det-blks"), p, func() {
				for i, bd := range d.BlockDevices {
					ui.Row(u.Key("det-bd-"+itoa(i))).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Text(u, bd.Name).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).Shrink(0)
						desc := strings.TrimSpace(bd.Size + " " + bd.Type + " " + bd.Model + " " + bd.Mount)
						ui.Text(u, desc).Grow(1).MinWidth(0).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary).SingleLine().Ellipsis("…")
					})
				}
			})
		}
	}
	if len(disks) == 0 && (sess.ServerDetail == nil || (len(sess.ServerDetail.Inodes) == 0 && len(sess.ServerDetail.BlockDevices) == 0)) {
		ui.Text(u, c.tr("暂无存储信息")).FontSize(fontBody).TextColor(p.TextMuted)
	}
}

func (c *Controller) renderDetailNetworkTab(u *ui.Context, p theme.Palette, sess *Session) {
	if sess.DetailLoading && sess.ServerDetail == nil {
		c.renderDetailLoadingBox(u, p)
		return
	}
	d := sess.ServerDetail
	if d == nil {
		ui.Text(u, c.tr("暂无网络详情")).FontSize(fontBody).TextColor(p.TextMuted)
		return
	}
	if len(d.Interfaces) > 0 {
		mSectionTitle(u, p, c.tr("网卡接口"))
		for i, nic := range d.Interfaces {
			mCard(u.Key("det-nic-"+itoa(i)), p, func() {
				ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(u, nic.Name).Grow(1).FontSize(fontBody).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.TextPrimary)
					if nic.State != "" {
						mBadge(u, p, nic.State, strings.EqualFold(nic.State, "UP"), false)
					}
				})
				if len(nic.IPv4) > 0 {
					detailKVRow(u, p, "nic-v4-"+itoa(i), "IPv4", c.MaskText(strings.Join(nic.IPv4, ", ")), true)
				}
				if len(nic.IPv6) > 0 {
					detailKVRow(u, p, "nic-v6-"+itoa(i), "IPv6", c.MaskText(strings.Join(nic.IPv6, ", ")), true)
				}
				if nic.RxBytes > 0 || nic.TxBytes > 0 {
					detailKVRow(u, p, "nic-io-"+itoa(i), c.tr("累计流量"),
						fmt.Sprintf("↓ %s  ↑ %s", mewosftp.FormatIECBytes(int64(nic.RxBytes)), mewosftp.FormatIECBytes(int64(nic.TxBytes))), true)
				}
			})
		}
	}
	if len(d.TCPStates) > 0 {
		mSectionTitle(u, p, c.tr("TCP 连接状态"))
		keys := make([]string, 0, len(d.TCPStates))
		for k := range d.TCPStates {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		mCard(u.Key("det-tcp-states"), p, func() {
			ui.Row(u).FillWidth().Gap(6).Wrap().Children(func() {
				for _, k := range keys {
					ui.Row(u.Key("tcpst-" + k)).Children(func() {
						mBadge(u, p, fmt.Sprintf("%s %d", k, d.TCPStates[k]), k == "ESTABLISHED", false)
					})
				}
			})
		})
	}
	if d.DefaultGateway != "" || len(d.DNSServers) > 0 {
		mCard(u.Key("det-net-gw"), p, func() {
			detailKVRow(u, p, "det-gw", c.tr("默认网关"), c.MaskText(d.DefaultGateway), true)
			if len(d.DNSServers) > 0 {
				detailKVRow(u, p, "det-dns", "DNS", c.MaskText(strings.Join(d.DNSServers, ", ")), true)
			}
		})
	}

	mSectionTitle(u, p, fmt.Sprintf("%s (%d)", c.tr("监听端口"), len(d.ListeningPorts)))
	ui.TextInput(u.Key("det-port-filter"), &c.DetailPortFilter).FillWidth().MinHeight(38).
		Placeholder(c.tr("筛选端口、协议或进程")).Label(c.tr("监听端口")).
		Radius(radiusInner).Border(hairline, p.BorderStrong).Background(p.SubSheet).FontSize(fontBody)

	q := strings.ToLower(strings.TrimSpace(c.DetailPortFilter))
	var matchedPorts []core.ListeningPortInfo
	for _, lp := range d.ListeningPorts {
		if q != "" {
			hay := strings.ToLower(fmt.Sprintf("%s %s %d %s %d", lp.Proto, lp.LocalAddr, lp.Port, lp.Process, lp.PID))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		matchedPorts = append(matchedPorts, lp)
	}
	if len(matchedPorts) == 0 {
		ui.Text(u, c.tr("暂无匹配端口")).FontSize(fontCaption).TextColor(p.TextMuted)
	} else {
		mCard(u.Key("det-ports-card"), p, func() {
			for idx, lp := range matchedPorts {
				proc := lp.Process
				if lp.PID > 0 {
					proc = fmt.Sprintf("%s (%d)", proc, lp.PID)
				}
				ui.Row(u.Key("det-lp-"+itoa(idx))).FillWidth().Padding(4, 0).Gap(6).AlignItems(ui.Center).
					BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle).Children(func() {
					mBadge(u, p, strings.ToUpper(lp.Proto), false, false)
					ui.Text(u, fmt.Sprintf("%s:%d", c.MaskText(lp.LocalAddr), lp.Port)).FontSize(fontCaption).
						Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine()
					ui.Text(u, proc).Grow(1).MinWidth(0).FontSize(fontCaption).Font(theme.ContextMono(u)).
						TextColor(p.TextMuted).TextAlign(ui.End).SingleLine().Ellipsis("…")
				})
			}
		})
	}
}

func (c *Controller) renderDetailProcessesTab(u *ui.Context, p theme.Palette, sess *Session) {
	if sess.DetailLoading && sess.ServerDetail == nil {
		c.renderDetailLoadingBox(u, p)
		return
	}
	d := sess.ServerDetail
	if d == nil {
		ui.Text(u, c.tr("暂无进程与服务详情")).FontSize(fontBody).TextColor(p.TextMuted)
		return
	}
	if d.HasProcessCounts || d.HasActiveServices || len(d.FailedServices) > 0 {
		mCard(u.Key("det-proc-sum"), p, func() {
			if d.HasProcessCounts {
				detailKVRow(u, p, "det-pcnt", c.tr("进程总数"),
					c.trf("%d (运行 %d 僵尸 %d)", d.TotalProcesses, d.RunningProcesses, d.ZombieProcesses), true)
			}
			if d.HasActiveServices {
				detailKVRow(u, p, "det-svcs", c.tr("活跃服务"), strconv.Itoa(d.ActiveServices), true)
			}
			if len(d.FailedServices) > 0 {
				detailKVRow(u, p, "det-fsvcs", c.tr("异常服务"), strings.Join(d.FailedServices, ", "), true)
			}
		})
	}
	if len(d.TopCPU) > 0 {
		mSectionTitle(u, p, "Top CPU")
		mCard(u.Key("det-top-cpu"), p, func() {
			for i, pr := range d.TopCPU {
				ui.Column(u.Key("det-tcpu-"+itoa(i))).FillWidth().Padding(4, 0).Gap(2).Children(func() {
					ui.Text(u, pr.Command).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					ui.Text(u, fmt.Sprintf("PID %d  %s  CPU %.1f%%  MEM %.1f%%", pr.PID, c.MaskText(pr.User), pr.CPUPct, pr.MemPct)).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
				})
			}
		})
	}
	if len(d.TopMemory) > 0 {
		mSectionTitle(u, p, "Top Memory")
		mCard(u.Key("det-top-mem"), p, func() {
			for i, pr := range d.TopMemory {
				ui.Column(u.Key("det-tmem-"+itoa(i))).FillWidth().Padding(4, 0).Gap(2).Children(func() {
					ui.Text(u, pr.Command).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					ui.Text(u, fmt.Sprintf("PID %d  %s  MEM %.1f%%  CPU %.1f%%", pr.PID, c.MaskText(pr.User), pr.MemPct, pr.CPUPct)).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine()
				})
			}
		})
	}
	if len(d.LoggedInUsers) > 0 {
		mSectionTitle(u, p, c.tr("当前登录用户"))
		mCard(u.Key("det-users"), p, func() {
			for i, lu := range d.LoggedInUsers {
				ui.Row(u.Key("det-usr-"+itoa(i))).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(u, c.MaskText(lu.User)).FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.TextPrimary)
					ui.Text(u, fmt.Sprintf("%s  %s  %s", lu.TTY, c.MaskText(lu.From), lu.LoginAt)).
						Grow(1).MinWidth(0).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
				})
			}
		})
	}
}

func (c *Controller) renderDetailContainersTab(u *ui.Context, p theme.Palette, sess *Session) {
	if sess.DetailLoading && sess.ServerDetail == nil {
		c.renderDetailLoadingBox(u, p)
		return
	}
	d := sess.ServerDetail
	if d == nil || (len(d.Containers) == 0 && len(d.Runtimes) == 0) {
		ui.Row(u.Key("det-ct-empty")).FillWidth().Padding(20).Radius(radiusInner).
			Background(p.SubSheet).Border(hairline, p.BorderSubtle).Justify(ui.Center).Children(func() {
			ui.Text(u, c.tr("未检测到运行中的容器或开发运行时")).FontSize(fontBody).TextColor(p.TextMuted)
		})
		return
	}
	if len(d.Containers) > 0 {
		mSectionTitle(u, p, c.tr("容器列表"))
		for i, ct := range d.Containers {
			mCard(u.Key("det-ct-"+itoa(i)), p, func() {
				ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					ui.Text(u, ct.Name).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					if ct.Runtime != "" {
						mBadge(u, p, ct.Runtime, true, false)
					}
				})
				detailKVRow(u, p, "ct-img-"+itoa(i), c.tr("镜像"), ct.Image, true)
				detailKVRow(u, p, "ct-st-"+itoa(i), c.tr("状态"), ct.Status, false)
				detailKVRow(u, p, "ct-pt-"+itoa(i), c.tr("端口"), ct.Ports, true)
			})
		}
	}
	if len(d.Runtimes) > 0 {
		mSectionTitle(u, p, c.tr("系统运行时"))
		mCard(u.Key("det-rts"), p, func() {
			for i, rt := range d.Runtimes {
				detailKVRow(u, p, "det-rt-"+itoa(i), rt.Name, rt.Version, true)
			}
		})
	}
}

func (c *Controller) renderDetailLoadingBox(u *ui.Context, p theme.Palette) {
	ui.Row(u.Key("det-loading")).FillWidth().Padding(24).Justify(ui.Center).AlignItems(ui.Center).Gap(8).Children(func() {
		ui.Spinner(u.Key("det-load-spin")).Size(18, 18).TextColor(p.Accent)
		ui.Text(u, c.tr("正在采集详细信息…")).FontSize(fontBody).TextColor(p.TextSecondary)
	})
}
