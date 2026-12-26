package mobileapp

import (
	"fmt"
	"time"

	"mewossh/assets"
	mewosftp "mewossh/internal/sftp"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
)

type navItemDef struct {
	tab   int
	label string
	icon  *ui.SVG
}

var mobileNavItems = []navItemDef{
	{TabHosts, "主机", theme.IconServer},
	{TabTerminal, "终端", theme.IconTerminal},
	{TabSFTP, "文件", theme.IconFolder},
	{TabTools, "工具", theme.IconActivity},
	{TabSettings, "设置", theme.IconSettings},
}

// View renders the entire Android mobile workbench inside a single full-screen surface.
// MyGo lays out root native UI content inside the system safe area (status bar,
// display cutout, navigation bar, and soft keyboard). Edge-to-edge header and
// bottom bar backgrounds extend cleanly under the system bars with zero seam.
func (c *Controller) View(u *ui.Context) {
	p := theme.ApplyWorkspace(u, c.EffectiveDark(), c.Prefs.ColorScheme, theme.FontHarmony)
	top, right, bottom, left := u.SafeArea()
	keyboardOpen := bottom > 120

	ui.Column(u.Key("mobile-root")).Fill().Background(p.Chassis).Children(func() {
		// Edge-to-edge background bleed behind system status bar / display cutout without shifting flex bounds.
		if top > 0 {
			ui.Box(u.Key("safe-top-bleed")).Absolute().Top(-top).Left(-left).Right(-right).Height(top).Background(p.Chassis)
		}
		// Active tab stage
		ui.Column(u.Key("mobile-stage")).FillWidth().Grow(1).Basis(0).MinHeight(0).Children(func() {
			switch c.ActiveTab {
			case TabHosts:
				c.renderHostsTab(u, p)
			case TabTerminal:
				c.renderTerminalTab(u, p)
			case TabSFTP:
				c.renderSFTPTab(u, p)
			case TabTools:
				c.renderToolsTab(u, p)
			case TabSettings:
				c.renderSettingsTab(u, p)
			default:
				c.renderHostsTab(u, p)
			}
		})

		// Hide bottom bar while soft keyboard is raised so terminal accessory bar stays flush above IME.
		if !keyboardOpen {
			c.renderBottomNavBar(u, p, bottom, left, right)
		}
	})

	// Global sheets, blocking prompts, in-app captcha, lock screen & snackbar toast
	c.renderHostKeyPrompt(u, p)
	c.renderAuthPrompt(u, p)
	c.renderConflictPrompt(u, p)
	c.renderMobileCaptchaOverlay(u, p)
	c.renderLockOverlay(u, p)
	c.renderToastOverlay(u, p, bottom, keyboardOpen)
}

func navExtraBottom(bottomInset float32) float32 {
	return max(float32(8), 18-bottomInset)
}

func (c *Controller) renderBottomNavBar(u *ui.Context, p theme.Palette, bottomInset, leftInset, rightInset float32) {
	_, activeTransfers := c.TransferSnapshot()
	accentInk := u.Theme().AccentText
	extraBottom := navExtraBottom(bottomInset)
	const (
		dockRadius float32 = 24
		dockPad    float32 = 5
		tabRadius  float32 = dockRadius - dockPad // 19px concentric inner radius
	)

	ui.Box(u.Key("mobile-bottom-nav-wrap")).FillWidth().Shrink(0).Background(p.Chassis).
		Padding(6, 12, extraBottom, 12).Children(func() {
		if bottomInset > 0 {
			ui.Box(u.Key("safe-bottom-bleed")).Absolute().Bottom(-bottomInset).Left(-leftInset).Right(-rightInset).Height(bottomInset).Background(p.Chassis)
		}
		ui.Row(u.Key("mobile-bottom-nav")).FillWidth().Padding(dockPad).Gap(2).Radius(dockRadius).
			Background(p.Island).Border(hairline, p.BorderIsland).Role(ui.RoleTabList).Children(func() {
			for _, item := range mobileNavItems {
				selected := c.ActiveTab == item.tab
				fg := p.TextMuted
				if selected {
					fg = p.Accent
				}
				btn := ui.ButtonBase(u.Key("nav-tab-"+itoa(item.tab))).Grow(1).Basis(0).MinHeight(50).Radius(tabRadius).
					Role(ui.RoleTab).Label(item.label).Checked(selected)
				if selected {
					btn.Background(p.AccentSoft)
				}
				btn.Children(func() {
					ui.Column(u).Fill().AlignItems(ui.Center).Justify(ui.Center).Gap(3).Children(func() {
						ui.Box(u).Size(24, 22).Center().Children(func() {
							ui.Icon(u, item.icon).FontSize(18).TextColor(fg)
							var badge int
							if item.tab == TabTerminal && len(c.Sessions) > 0 {
								badge = len(c.Sessions)
							} else if item.tab == TabSFTP && activeTransfers > 0 {
								badge = activeTransfers
							} else if item.tab == TabSettings && len(c.SyncState.Conflicts) > 0 {
								badge = len(c.SyncState.Conflicts)
							}
							if badge > 0 {
								bg, ink := p.Accent, accentInk
								if item.tab == TabSettings {
									bg = p.Vermilion
									ink = ui.RGB(255, 255, 255)
									if p.Dark {
										ink = ui.RGB(17, 17, 19)
									}
								}
								ui.Row(u).Absolute().Top(-4).Right(-10).Padding(0, 4).Radius(7).Background(bg).Children(func() {
									ui.Text(u, itoa(badge)).FontSize(fontCaption).FontWeight(600).TextColor(ink)
								})
							}
						})
						ui.Text(u, item.label).FontSize(fontCaption).FontWeight(600).TextColor(fg).SingleLine()
					})
				})
				if btn.Clicked() {
					c.ActiveTab = item.tab
					c.publishViewSnapshot()
					if item.tab == TabSFTP {
						if s := c.ActiveSession(); s != nil && s.SFTPSvc != nil && len(s.RemoteFiles) == 0 && !s.SFTPLoading {
							c.RefreshRemoteDir(s, s.RemoteCWD)
						}
					}
					if item.tab == TabTools && c.ActiveToolTab == ToolMonitor {
						if s := c.ActiveSession(); s != nil && s.State == SessionConnected {
							c.RefreshMonitorNow(s)
						}
					}
				}
			}
		})
	})
}

func (c *Controller) renderToastOverlay(u *ui.Context, p theme.Palette, bottomInset float32, keyboardOpen bool) {
	if c.Toast == nil || time.Now().After(c.Toast.Until) {
		return
	}
	bg, fg, border := p.Dock, p.TextPrimary, p.BorderStrong
	if c.Toast.IsError {
		bg, fg, border = p.VermilionSoft, p.Vermilion, p.Vermilion
	}
	anchorBottom := bottomInset + navExtraBottom(bottomInset) + 74
	if keyboardOpen {
		anchorBottom = bottomInset + 54
	}
	ui.Overlay(u, func() {
		ui.Row(u.Key("mobile-toast")).Absolute().Bottom(anchorBottom).Left(16).Right(16).
			Padding(10, 14).Radius(radiusCard).Background(bg).Border(hairline, border).
			AlignItems(ui.Center).Gap(8).Children(func() {
			icon := theme.IconCheck
			if c.Toast.IsError {
				icon = theme.IconAlert
			}
			ui.Icon(u, icon).FontSize(16).TextColor(fg)
			ui.Text(u, c.MaskText(c.Toast.Text)).Grow(1).MinWidth(0).FontSize(fontBody).TextColor(fg).MaxLines(2)
		})
	})
}

func (c *Controller) renderHostKeyPrompt(u *ui.Context, p theme.Palette) {
	pr := c.PendingHostKey
	if pr == nil {
		c.hostKeySheetOpen = false
		return
	}
	title := "确认主机指纹"
	if pr.Prompt.Mismatch {
		title = "主机指纹变更告警"
	}
	mSheet(u, p, &c.hostKeySheetOpen, title, []float32{0.62, 0.85}, func() {
		ui.Text(u, c.MaskText(pr.Prompt.HostPort)).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary)
		mCard(u, p, func() {
			ui.Text(u, "算法 "+pr.Prompt.KeyType).FontSize(fontCaption).TextColor(p.TextMuted)
			ui.Text(u, pr.Prompt.Fingerprint).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextPrimary)
			if pr.Prompt.Mismatch && pr.Prompt.OldFingerprint != "" {
				ui.Divider(u)
				ui.Text(u, "原有指纹").FontSize(fontCaption).TextColor(p.Vermilion)
				ui.Text(u, pr.Prompt.OldFingerprint).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.Vermilion)
			}
		})
		if pr.Prompt.Mismatch {
			mSwitchRow(u, p, "hk-risk-ack", "我已核实指纹变更，承担连接风险", "", &pr.RiskAck)
		}
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "hk-reject", "拒绝", false).Grow(1).Clicked() {
				c.ResolveHostKeyPrompt(mewossh.HostKeyReject)
			}
			if mSecondaryBtn(u, p, "hk-once", "仅本次信任", pr.Prompt.Mismatch && !pr.RiskAck).Grow(1).Clicked() {
				c.ResolveHostKeyPrompt(mewossh.HostKeyTrustOnce)
			}
		})
		if mPrimaryBtn(u, p, "hk-persist", "信任并保存", pr.Prompt.Mismatch && !pr.RiskAck).FillWidth().Clicked() {
			c.ResolveHostKeyPrompt(mewossh.HostKeyTrustPersist)
		}
	})
	if !c.hostKeySheetOpen && c.PendingHostKey == pr {
		c.ResolveHostKeyPrompt(mewossh.HostKeyReject)
	}
}

func (c *Controller) renderAuthPrompt(u *ui.Context, p theme.Palette) {
	pr := c.PendingAuth
	if pr == nil {
		c.authSheetOpen = false
		return
	}
	mSheet(u, p, &c.authSheetOpen, "身份验证 "+c.MaskText(pr.HostLabel), []float32{0.55}, func() {
		mField(u, p, "auth-prompt-in", pr.PromptLabel, &pr.Input, "请输入验证信息", !pr.Echo)
		if pr.ConnID != "" && !pr.Echo {
			mSwitchRow(u, p, "auth-save-vault", "保存到本地加密保险箱", "", &pr.SaveToVault)
		}
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "auth-cancel", "取消", false).Grow(1).Clicked() {
				c.ResolveAuthPrompt(false)
			}
			if mPrimaryBtn(u, p, "auth-submit", "提交", false).Grow(1).Clicked() {
				c.ResolveAuthPrompt(true)
			}
		})
	})
	if !c.authSheetOpen && c.PendingAuth == pr {
		c.ResolveAuthPrompt(false)
	}
}

func (c *Controller) renderConflictPrompt(u *ui.Context, p theme.Palette) {
	pr := c.PendingConflict
	if pr == nil {
		c.conflictSheetOpen = false
		return
	}
	mSheet(u, p, &c.conflictSheetOpen, "文件冲突处理", []float32{0.6}, func() {
		ui.Text(u, pr.Prompt.RelPath).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary)
		ui.Text(u, fmt.Sprintf("本地 %s / 远端 %s", mewosftp.FormatIECBytes(pr.Prompt.LocalSize), mewosftp.FormatIECBytes(pr.Prompt.RemoteSize))).
			FontSize(fontCaption).TextColor(p.TextMuted)
		mSwitchRow(u, p, "conflict-all", "应用到剩余全部冲突", "", &pr.ApplyToAll)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if mPrimaryBtn(u, p, "cf-overwrite", "覆盖", false).Grow(1).Clicked() {
				c.ResolveConflictPrompt(mewosftp.ConflictOverwrite)
			}
			if mSecondaryBtn(u, p, "cf-resume", "续传", false).Grow(1).Clicked() {
				c.ResolveConflictPrompt(mewosftp.ConflictResume)
			}
		})
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "cf-rename", "重命名", false).Grow(1).Clicked() {
				c.ResolveConflictPrompt(mewosftp.ConflictRename)
			}
			if mSecondaryBtn(u, p, "cf-skip", "跳过", false).Grow(1).Clicked() {
				c.ResolveConflictPrompt(mewosftp.ConflictSkip)
			}
		})
		if mDangerBtn(u, p, "cf-abort", "中止任务", false).FillWidth().Clicked() {
			c.ResolveConflictPrompt(mewosftp.ConflictAbort)
		}
	})
	if !c.conflictSheetOpen && c.PendingConflict == pr {
		c.ResolveConflictPrompt(mewosftp.ConflictAbort)
	}
}

func (c *Controller) renderMobileCaptchaOverlay(u *ui.Context, p theme.Palette) {
	cap := c.SyncState.AuthInAppCaptcha
	if cap == nil {
		return
	}
	top, right, bottom, left := u.SafeArea()
	_, winH := u.Size()
	bodyH := max(float32(340), min(float32(460), winH-top-bottom-110))
	scrim := ui.RGBA(0, 0, 0, 0.56)
	if !p.Dark {
		scrim = ui.RGBA(17, 17, 19, 0.42)
	}
	ui.Overlay(u, func() {
		ui.Box(u.Key("mobile-geetest-backdrop")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(scrim).Padding(top+16, right+14, bottom+16, left+14).
			AlignItems(ui.Center).Justify(ui.Center).Modal().Children(func() {
			ui.Column(u.Key("mobile-geetest-card")).FillWidth().MaxWidth(400).Radius(16).Clip().
				Background(p.Island).Border(hairline, p.BorderStrong).Children(func() {
				ui.Row(u).FillWidth().MinHeight(48).Padding(4, 10, 4, 16).Gap(8).AlignItems(ui.Center).
					BorderWidth(0, 0, hairline, 0).BorderColor(p.BorderSubtle).Children(func() {
					ui.Text(u, "安全验证").Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
					if mIconBtn(u, p, "mobile-geetest-close", "关闭安全验证", theme.IconClose, false).Clicked() {
						c.CancelMobileCaptcha()
					}
				})
				ui.Box(u.Key("mobile-geetest-stage")).FillWidth().Height(bodyH).Background(p.Island).Children(func() {
					if cap.session != nil && cap.session.WebView != nil {
						ui.WebView(u.Key("mobile-geetest-wv"), cap.session.WebView).Fill()
					} else {
						ui.Column(u).Fill().AlignItems(ui.Center).Justify(ui.Center).Gap(8).Children(func() {
							ui.Spinner(u).Size(20, 20)
							ui.Text(u, "正在加载安全验证…").FontSize(fontCaption).TextColor(p.TextSecondary)
						})
					}
				})
			})
		})
	})
}

func (c *Controller) renderLockOverlay(u *ui.Context, p theme.Palette) {
	if !c.IsLockScreenVisible() {
		return
	}
	top, right, bottom, left := u.SafeArea()
	ui.Overlay(u, func() {
		ui.Box(u.Key("vault-lock-screen")).Absolute().Left(0).Top(0).Right(0).Bottom(0).
			Background(p.Chassis).Padding(top, right, bottom, left).Modal().Children(func() {
			ui.Scroll(u.Key("vault-lock-scroll")).Fill().Children(func() {
				ui.Column(u).FillWidth().Padding(36, 24, 24, 24).Gap(16).AlignItems(ui.Center).Children(func() {
					ui.Image(u, assets.AppLogo()).Size(56, 56).Fit(ui.Contain)
					ui.Text(u, "MewoSSH 保险箱已锁定").FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary)

					if c.VaultState.Locked && c.VaultState.DeviceUnlockFailed {
						ui.Column(u).FillWidth().MaxWidth(360).Gap(12).Children(func() {
							if c.VaultState.UnlockError != "" {
								ui.Text(u, c.VaultState.UnlockError).FontSize(fontCaption).TextColor(p.Vermilion)
							}
							if mPrimaryBtn(u, p, "unlock-device-retry", "重试解锁设备保险箱", c.VaultState.UnlockBusy).FillWidth().Clicked() {
								c.RetryDeviceUnlockAsync()
							}
							if !c.VaultState.DeviceResetConfirm {
								if mDangerBtn(u, p, "unlock-device-reset-ask", "重置本地设备保险箱", c.VaultState.UnlockBusy).FillWidth().Clicked() {
									c.VaultState.DeviceResetConfirm = true
								}
							} else {
								mCard(u.Key("unlock-device-reset-card"), p, func() {
									ui.Text(u, "设备密钥已失效无法恢复。重置将重建本地设备密钥并清除无法解密的密码、私钥与登录令牌，主机列表和配置会保留。").
										FontSize(fontCaption).TextColor(p.TextSecondary)
									ui.Row(u).FillWidth().Gap(8).Children(func() {
										if mSecondaryBtn(u, p, "unlock-device-reset-cancel", "取消", c.VaultState.UnlockBusy).Grow(1).Clicked() {
											c.VaultState.DeviceResetConfirm = false
										}
										if mDangerBtn(u, p, "unlock-device-reset-confirm", "确认重置并进入", c.VaultState.UnlockBusy).Grow(1).Clicked() {
											c.ResetBrokenDeviceVaultAsync()
										}
									})
								})
							}
						})
					} else if c.VaultState.Locked {
						ui.Column(u).FillWidth().MaxWidth(360).Gap(12).Children(func() {
							in := mField(u, p, "unlock-master-pass", "主密码", &c.VaultState.UnlockPassInput, "输入主密码解锁", true)
							if in.Submitted() {
								c.UnlockWithPasswordAsync(c.VaultState.UnlockPassInput)
							}
							if c.VaultState.UnlockError != "" {
								ui.Text(u, c.VaultState.UnlockError).FontSize(fontCaption).TextColor(p.Vermilion)
							}
							if mPrimaryBtn(u, p, "unlock-pass-btn", "解锁保险箱", c.VaultState.UnlockBusy).FillWidth().Clicked() {
								c.UnlockWithPasswordAsync(c.VaultState.UnlockPassInput)
							}
							if c.VaultState.BioAvailable && c.Prefs.BiometricUnlock {
								if mSecondaryBtn(u, p, "unlock-bio-btn", "使用"+biometricKindLabel(c.VaultState.BioKind)+"解锁", c.VaultState.UnlockBusy).FillWidth().Clicked() {
									c.UnlockWithBiometricAsync()
								}
							}
						})
					} else if c.VaultState.BioGateLocked {
						ui.Column(u).FillWidth().MaxWidth(320).Gap(12).Children(func() {
							if c.VaultState.UnlockError != "" {
								ui.Text(u, c.VaultState.UnlockError).FontSize(fontCaption).TextColor(p.Vermilion)
							}
							if c.VaultState.BioAvailable {
								if mPrimaryBtn(u, p, "unlock-gate-bio", "验证"+biometricKindLabel(c.VaultState.BioKind), c.VaultState.UnlockBusy).FillWidth().Clicked() {
									c.UnlockWithBiometricAsync()
								}
							} else {
								if mPrimaryBtn(u, p, "unlock-gate-continue", "继续进入", false).FillWidth().Clicked() {
									c.VaultState.BioGateLocked = false
									if c.syncEngine == nil {
										c.LoadSyncState(c.ctx)
									}
									c.RefreshSyncStatusAsync()
								}
							}
						})
					}
				})
			})
		})
	})
}
