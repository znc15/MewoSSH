package mobileapp

import (
	"fmt"
	"time"

	mewosync "mewossh/internal/sync"
	"mewossh/internal/ui/theme"
	"mewossh/internal/vault"

	"github.com/egoist/mygo/ui"
)

func (c *Controller) renderSettingsTab(u *ui.Context, p theme.Palette) {
	ui.Row(u.Key("settings-topbar")).FillWidth().MinHeight(54).Padding(6, 16).AlignItems(ui.Center).
		Background(p.Chassis).Children(func() {
		ui.Text(u, "设置与同步").Grow(1).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary)
		if c.SyncState.Busy {
			ui.Spinner(u).Size(16, 16)
		}
	})

	ui.Scroll(u.Key("settings-scroll")).FillWidth().Grow(1).Basis(0).Children(func() {
		ui.Column(u).FillWidth().Padding(4, 12, 24, 12).Gap(12).Children(func() {
			// 1. Appearance & Terminal
			mSectionTitle(u, p, "外观与终端")
			mCard(u, p, func() {
				if mSwitchRow(u, p, "set-follow-sys", "跟随系统深浅外观", "", &c.Prefs.FollowSystemTheme) {
					c.SavePrefs()
				}
				if !c.Prefs.FollowSystemTheme {
					if mSwitchRow(u, p, "set-dark", "深色主题", "", &c.Prefs.Dark) {
						c.SavePrefs()
					}
				}
				schemeIdx := 0
				schemes := []theme.ColorScheme{theme.SchemeJade, theme.SchemeGlacier, theme.SchemeIris, theme.SchemeAmber}
				for i, sc := range schemes {
					if c.Prefs.ColorScheme == sc {
						schemeIdx = i
						break
					}
				}
				if mSegmented(u, p, "set-scheme", []string{"翡翠", "冰川", "鸢尾", "琥珀"}, &schemeIdx) {
					c.Prefs.ColorScheme = schemes[schemeIdx]
					c.SavePrefs()
				}
				ui.Row(u).FillWidth().Padding(4, 0).Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(u, fmt.Sprintf("终端字号 %d px", c.Prefs.TerminalFontSize)).Grow(1).FontSize(fontBody).TextColor(p.TextPrimary)
					if mSecondaryBtn(u, p, "set-font-dec", "A-", c.Prefs.TerminalFontSize <= 10).MinHeight(36).Clicked() {
						c.Prefs.TerminalFontSize--
						c.SavePrefs()
					}
					if mSecondaryBtn(u, p, "set-font-inc", "A+", c.Prefs.TerminalFontSize >= 24).MinHeight(36).Clicked() {
						c.Prefs.TerminalFontSize++
						c.SavePrefs()
					}
				})
				if mSwitchRow(u, p, "set-reconnect", "断线自动重连", "", &c.Prefs.AutoReconnect) {
					c.SavePrefs()
				}
				if mSwitchRow(u, p, "set-monitor", "远端资源监控采集", "", &c.Prefs.MonitorEnabled) {
					c.SavePrefs()
				}
				if mSwitchRow(u, p, "set-privacy", "隐私脱敏模式", "隐藏主机地址与用户名", &c.Prefs.PrivacyMask) {
					c.SavePrefs()
				}
				if mSwitchRow(u, p, "set-haptics", "触控振动反馈", "", &c.Prefs.HapticsEnabled) {
					c.SavePrefs()
				}
			})

			// 2. Cloud Sync (MewoCloud / S3 / WebDAV)
			mSectionTitle(u, p, "云端端到端同步")
			c.renderSyncSettingsCard(u, p)

			// 3. Security Vault & Biometrics
			mSectionTitle(u, p, "安全保险箱与生物识别")
			c.renderVaultSettingsCard(u, p)

			// 4. Network Proxies & Known Hosts & Backup
			mSectionTitle(u, p, "网络、信任与备份")
			mCard(u, p, func() {
				ui.Row(u).FillWidth().Gap(8).Children(func() {
					if mSecondaryBtn(u, p, "set-proxies", fmt.Sprintf("代理配置 (%d)", len(c.Proxies)), false).Grow(1).Clicked() {
						c.ProxySheetOpen = true
					}
					if mSecondaryBtn(u, p, "set-knownhosts", fmt.Sprintf("已知指纹 (%d)", len(c.KnownHosts)), false).Grow(1).Clicked() {
						c.KnownHostsOpen = true
					}
				})
				ui.Row(u).FillWidth().Gap(8).Children(func() {
					if mSecondaryBtn(u, p, "set-backup-exp", "导出加密备份", false).Grow(1).Clicked() {
						c.VaultState.BackupMode = 0
						c.VaultState.BackupError = ""
						c.VaultState.BackupSheetOpen = true
					}
					if mSecondaryBtn(u, p, "set-backup-imp", "导入加密备份", false).Grow(1).Clicked() {
						c.VaultState.BackupMode = 1
						c.VaultState.BackupError = ""
						c.VaultState.BackupSheetOpen = true
					}
				})
			})
		})
	})

	c.renderSyncModals(u, p)
	c.renderVaultModals(u, p)
	c.renderProxySheet(u, p)
	c.renderKnownHostsSheet(u, p)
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

	mCard(u, p, func() {
		if mSegmented(u, p, "sync-backend", []string{"关闭", "MewoCloud", "S3", "WebDAV"}, &modeIdx) {
			c.SwitchSyncBackendAsync(modes[modeIdx])
		}

		switch st.Config.Backend {
		case mewosync.BackendMewoCloud:
			if st.SignedIn {
				ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
						ui.Text(u, c.MaskText(st.UserEmail)).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
						statusText := "云端同步已就绪"
						statusColor := p.TextMuted
						switch {
						case st.KeyInitialized && !st.KeyUnlocked && !st.Busy:
							statusText = "请退出并使用邮箱密码重新登录以同步"
							statusColor = p.Vermilion
						case st.RemoteRev > 0:
							statusText = fmt.Sprintf("已同步 版本 #%d", st.RemoteRev)
						}
						ui.Text(u, statusText).FontSize(fontCaption).TextColor(statusColor)
					})
					if mDangerBtn(u, p, "sync-logout", "退出", st.Busy).MinHeight(36).Clicked() {
						c.LogoutMewoCloudAsync()
					}
				})
			} else {
				if mPrimaryBtn(u, p, "sync-open-auth", "登录或注册 MewoCloud", st.Busy).FillWidth().Clicked() {
					c.OpenMewoCloudAuthSheet(false)
				}
			}

		case mewosync.BackendS3:
			mField(u, p, "sync-s3-ep", "Endpoint", &st.S3Endpoint, "可选，如 R2 / MinIO 地址", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			ui.Row(u).FillWidth().Gap(8).Children(func() {
				ui.Column(u).Grow(1).MinWidth(0).Children(func() {
					mField(u, p, "sync-s3-reg", "Region", &st.S3Region, "auto", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
				})
				ui.Column(u).Grow(1).MinWidth(0).Children(func() {
					mField(u, p, "sync-s3-bkt", "Bucket", &st.S3Bucket, "mewossh-sync", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
				})
			})
			mField(u, p, "sync-s3-ak", "Access Key ID", &st.S3AccessKey, "AKIA...", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			mField(u, p, "sync-s3-sk", "Secret Access Key", &st.S3SecretKey, "留空保持已存密钥", true)
			mSwitchRow(u, p, "sync-s3-ps", "Path-Style 地址模式", "", &st.S3PathStyle)
			if mSecondaryBtn(u, p, "sync-s3-save", "保存 S3 配置", st.Busy).FillWidth().Clicked() {
				c.SaveS3SyncConfigAsync()
			}

		case mewosync.BackendWebDAV:
			mField(u, p, "sync-dav-url", "WebDAV 地址", &st.WebDAVURL, "https://dav.example.com/mewossh", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			mField(u, p, "sync-dav-user", "用户名", &st.WebDAVUser, "username", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			mField(u, p, "sync-dav-pass", "密码", &st.WebDAVPass, "留空保持已存密码", true)
			if mSecondaryBtn(u, p, "sync-dav-save", "保存 WebDAV 配置", st.Busy).FillWidth().Clicked() {
				c.SaveWebDAVSyncConfigAsync()
			}
		}

		if st.Config.Backend != mewosync.BackendOff && c.syncRemote != nil {
			ui.Row(u).FillWidth().Gap(8).Children(func() {
				if mPrimaryBtn(u, p, "sync-now-btn", "立即同步", st.Busy).Grow(1).Clicked() {
					c.SyncNowAsync()
				}
				if mSecondaryBtn(u, p, "sync-snaps-btn", fmt.Sprintf("快照 (%d)", len(st.Snapshots)), st.Busy).Clicked() {
					st.SnapshotsOpen = true
					c.RefreshSnapshotsAsync()
				}
			})
			if len(st.Conflicts) > 0 {
				if mDangerBtn(u, p, "sync-conflicts-btn", fmt.Sprintf("处理同步冲突 (%d)", len(st.Conflicts)), st.Busy).FillWidth().Clicked() {
					st.ConflictsOpen = true
				}
			}
		}
		if st.AssociatedBackend != "" {
			if mSecondaryBtn(u, p, "sync-detach-btn", "解除同步关联", st.Busy).FillWidth().MinHeight(38).Clicked() {
				c.RequestSyncConfirm(
					"detach",
					"确认解除同步关联",
					"将清除本地同步游标并关闭云端同步，本地资产保留。若存在未决冲突，请先完成冲突处理。",
					"",
				)
			}
		}

		if st.LastRecord.AtMS > 0 {
			when := time.UnixMilli(st.LastRecord.AtMS).Format("01-02 15:04")
			ui.Text(u, fmt.Sprintf("上次同步 %s  %s", when, st.LastRecord.Summary)).FontSize(fontCaption).TextColor(p.TextMuted)
		}
		if st.StatusText != "" && st.StatusIsError {
			ui.Text(u, st.StatusText).FontSize(fontCaption).TextColor(p.Vermilion)
		}
	})
}

func (c *Controller) renderVaultSettingsCard(u *ui.Context, p theme.Palette) {
	isMaster := c.Vault.Mode() == vault.ModeMasterPassword
	mCard(u, p, func() {
		modeLabel := "本机应用沙盒设备密钥"
		if isMaster {
			modeLabel = "Argon2id 主密码保护"
		}
		ui.Row(u).FillWidth().AlignItems(ui.Center).Gap(8).Children(func() {
			ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
				ui.Text(u, "当前模式").FontSize(fontCaption).TextColor(p.TextMuted)
				ui.Text(u, modeLabel).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary)
			})
			if isMaster || c.VaultState.BioAvailable {
				if mSecondaryBtn(u, p, "vault-lock-now", "立即锁定", false).MinHeight(36).Clicked() {
					c.LockVaultNow()
				}
			}
		})

		if !isMaster {
			if mPrimaryBtn(u, p, "vault-enable-master", "设置主密码保护", false).FillWidth().Clicked() {
				c.VaultState.PassSheetOpen = true
				c.VaultState.PassSheetError = ""
			}
			if c.VaultState.BioAvailable {
				if mSwitchRow(u, p, "vault-bio-start", "启动与切回前台验证"+biometricKindLabel(c.VaultState.BioKind), "", &c.Prefs.RequireBioOnStart) {
					c.SavePrefs()
				}
			}
		} else {
			if c.VaultState.BioAvailable {
				bioOn := c.Prefs.BiometricUnlock
				if !bioOn {
					mField(u, p, "vault-bio-bind-pass", "当前主密码", &c.VaultState.CurrentMasterPass, "验证后开启"+biometricKindLabel(c.VaultState.BioKind)+"解锁", true)
					if mSecondaryBtn(u, p, "vault-bio-enable", "绑定生物识别解锁", c.VaultState.BioBindBusy).FillWidth().Clicked() {
						c.SetBiometricMasterUnlock(true, c.VaultState.CurrentMasterPass)
					}
				} else {
					if mSecondaryBtn(u, p, "vault-bio-disable", "关闭生物识别解锁", c.VaultState.BioBindBusy).FillWidth().Clicked() {
						c.SetBiometricMasterUnlock(false, "")
					}
				}
			}
			if mSecondaryBtn(u, p, "vault-to-device", "切换回设备密钥模式", false).FillWidth().Clicked() {
				c.SwitchToDeviceModeAsync()
			}
		}
	})
}

func (c *Controller) renderSyncModals(u *ui.Context, p theme.Palette) {
	st := &c.SyncState
	authTitle := "登录 MewoCloud"
	if st.AuthRegister {
		authTitle = "注册 MewoCloud"
	}
	mSheet(u, p, &st.AuthSheetOpen, authTitle, []float32{0.84}, func() {
		authBusy := st.Busy || st.AuthSendingCode || st.AuthCaptcha != nil || st.AuthInAppCaptcha != nil
		regIdx := 0
		if st.AuthRegister {
			regIdx = 1
		}
		if mSegmented(u, p, "auth-mode-seg", []string{"登录", "注册"}, &regIdx) {
			c.CancelMobileCaptcha()
			st.AuthRegister = regIdx == 1
			st.AuthNeedsVerify = false
			st.AuthCooldownUntil = time.Time{}
			st.AuthPassword = ""
			st.AuthConfirmPass = ""
			st.AuthCode = ""
			st.AuthError = ""
		}
		emailIn := mField(u, p, "auth-email", "邮箱", &st.AuthEmail, "you@example.com", false).Keyboard(ui.KeyboardEmail).Autocorrect(false).Capitalize(ui.CapitalizeNone).Disabled(authBusy)
		if emailIn.Changed() && !authBusy {
			st.AuthCode = ""
			st.AuthCooldownUntil = time.Time{}
		}
		mField(u, p, "auth-pass", "密码", &st.AuthPassword, "输入账号密码", true).Disabled(authBusy)
		if st.AuthRegister {
			mField(u, p, "auth-confirm-pass", "确认密码", &st.AuthConfirmPass, "再次输入密码", true).Disabled(authBusy)
			mField(u, p, "auth-name", "昵称", &st.AuthName, "可选", false).Disabled(authBusy)
		}
		if st.AuthRegister || st.AuthNeedsVerify {
			ui.Row(u).FillWidth().Gap(8).AlignItems(ui.End).Children(func() {
				ui.Column(u).Grow(1).MinWidth(0).Children(func() {
					mField(u, p, "auth-code", "邮箱验证码", &st.AuthCode, "6 位数字验证码", false).Keyboard(ui.KeyboardNumber).Disabled(authBusy)
				})
				sendLabel := "发送验证码"
				left := time.Until(st.AuthCooldownUntil)
				switch {
				case st.AuthSendingCode:
					sendLabel = "发送中…"
				case left > 0:
					sendLabel = fmt.Sprintf("%d 秒后重发", (left+time.Second-1)/time.Second)
					u.After(min(left, time.Second))
				case !st.AuthCooldownUntil.IsZero():
					sendLabel = "重新发送"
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
					ui.Text(u, "等待极验安全验证…").FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary)
				})
				ui.Row(u).FillWidth().Gap(8).Children(func() {
					if mSecondaryBtn(u, p, "auth-cap-reopen", "重新打开验证页", st.AuthCaptcha.challengeID == "").Grow(1).MinHeight(38).Clicked() {
						c.ReopenMobileCaptchaPage()
					}
					if mSecondaryBtn(u, p, "auth-cap-cancel", "取消等待", false).MinHeight(38).Clicked() {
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
			submitLabel = "正在加载配置…"
		} else if !st.AuthRegister && st.AuthNeedsVerify {
			submitLabel = "验证并登录"
		}
		if mPrimaryBtn(u, p, "auth-submit-btn", submitLabel, authBusy || st.AuthConfigLoading).FillWidth().Clicked() {
			c.SubmitMewoCloudAuthAsync()
		}
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if st.AuthConfig.OAuth.GitHub {
				if mSecondaryBtn(u, p, "auth-oauth-github", "GitHub 登录", authBusy).Grow(1).MinHeight(40).Clicked() {
					c.StartMewoCloudBrowserLogin("github")
				}
			}
			if st.AuthConfig.OAuth.Google {
				if mSecondaryBtn(u, p, "auth-oauth-google", "Google 登录", authBusy).Grow(1).MinHeight(40).Clicked() {
					c.StartMewoCloudBrowserLogin("google")
				}
			}
			if mSecondaryBtn(u, p, "auth-browser-login", "浏览器登录", authBusy).Grow(1).MinHeight(40).Clicked() {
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

	mSheet(u, p, &st.ConflictsOpen, "处理同步冲突", []float32{0.8}, func() {
		if len(st.Conflicts) == 0 {
			ui.Text(u, "当前没有待处理冲突").FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "cf-all-local", "全部保留本地", st.Busy).Grow(1).MinHeight(36).Clicked() {
				c.ResolveAllSyncConflictsAsync(mewosync.ResolveKeepLocal)
			}
			if mDangerBtn(u, p, "cf-all-remote", "全部采用云端", st.Busy).Grow(1).MinHeight(36).Clicked() {
				c.RequestSyncConfirm(
					"use_all_remote",
					"确认全部采用云端",
					"将使用云端数据覆盖全部存在冲突的本地条目，确认继续吗？",
					"",
				)
			}
		})
		for _, cf := range st.Conflicts {
			cf := cf
			mCard(u.Key("scf-"+cf.ID), p, func() {
				ui.Text(u, cf.EntityType+"  "+c.MaskText(cf.EntityID)).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				diffs := mewosync.ComputeEntityFieldDiffs(cf.EntityType, cf.LocalJSON, cf.RemoteJSON)
				if len(diffs) > 0 {
					limit := min(len(diffs), 6)
					for idx := 0; idx < limit; idx++ {
						d := diffs[idx]
						ui.Text(u.Key("scfd-"+cf.ID+"-"+itoa(idx)), fmt.Sprintf("%s：本地 %s  ->  云端 %s", d.Label, c.MaskText(d.LocalValue), c.MaskText(d.RemoteValue))).
							FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextSecondary).MaxLines(2)
					}
				}
				ui.Row(u).FillWidth().Gap(6).Children(func() {
					if mSecondaryBtn(u, p, "scf-l-"+cf.ID, "保留本地", false).Grow(1).MinHeight(36).Clicked() {
						c.ResolveSyncConflictAsync(cf.ID, mewosync.ResolveKeepLocal)
					}
					if mPrimaryBtn(u, p, "scf-r-"+cf.ID, "采用云端", false).Grow(1).MinHeight(36).Clicked() {
						c.ResolveSyncConflictAsync(cf.ID, mewosync.ResolveUseRemote)
					}
				})
			})
		}
	})

	mSheet(u, p, &st.SnapshotsOpen, "云端加密快照", []float32{0.75}, func() {
		if mPrimaryBtn(u, p, "snap-create", "立即创建快照", st.Busy).FillWidth().Clicked() {
			c.CreateSyncSnapshotAsync()
		}
		if st.SnapshotsError != "" {
			ui.Text(u, st.SnapshotsError).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if st.SnapshotsLoading && len(st.Snapshots) == 0 {
			ui.Row(u).FillWidth().Padding(8, 0).Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(u).Size(16, 16)
				ui.Text(u, "正在加载云端快照…").FontSize(fontBody).TextColor(p.TextMuted)
			})
			return
		}
		if len(st.Snapshots) == 0 {
			if st.SnapshotsError == "" {
				ui.Text(u, "暂无云端快照").FontSize(fontBody).TextColor(p.TextMuted)
			}
			return
		}
		for _, sn := range st.Snapshots {
			sn := sn
			mCard(u.Key("snap-"+sn.ID), p, func() {
				lbl := sn.Label
				if lbl == "" {
					lbl = "快照 #" + itoa(int(sn.ServerRev))
				}
				ui.Text(u, lbl).FontSize(fontBody).FontWeight(600).TextColor(p.TextPrimary).SingleLine()
				ui.Text(u, fmt.Sprintf("版本 %d  %d 条目  %s", sn.ServerRev, sn.EntityCount, sn.CreatedAt.Format("01-02 15:04"))).
					FontSize(fontCaption).TextColor(p.TextMuted)
				if mDangerBtn(u, p, "snap-rest-"+sn.ID, "恢复此快照", st.Busy).MinHeight(36).Clicked() {
					c.RequestSyncConfirm(
						"restore_snapshot",
						"确认恢复云端快照",
						fmt.Sprintf("将恢复快照「%s」，覆盖当前本地同步条目，确认继续吗？", lbl),
						sn.ID,
					)
				}
			})
		}
	})

	mSheet(u, p, &st.ConfirmOpen, st.ConfirmTitle, []float32{0.44}, func() {
		ui.Text(u, st.ConfirmMessage).FontSize(fontBody).TextColor(p.TextPrimary)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			if mSecondaryBtn(u, p, "sync-cf-cancel", "取消", false).Grow(1).Clicked() {
				st.ConfirmOpen = false
			}
			if mDangerBtn(u, p, "sync-cf-ok", "确认执行", st.Busy).Grow(1).Clicked() {
				c.ExecuteConfirmedSyncAction()
			}
		})
	})
}

func (c *Controller) renderVaultModals(u *ui.Context, p theme.Palette) {
	v := &c.VaultState
	mSheet(u, p, &v.PassSheetOpen, "设置主密码", []float32{0.58}, func() {
		mField(u, p, "vp-new", "新主密码", &v.NewMasterPass, "至少 6 位", true)
		mField(u, p, "vp-confirm", "确认主密码", &v.ConfirmMasterPass, "再次输入主密码", true)
		if v.PassSheetError != "" {
			ui.Text(u, v.PassSheetError).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "vp-ok", "启用主密码保护", v.PassSheetBusy).FillWidth().Clicked() {
			c.SwitchToMasterPasswordAsync(v.NewMasterPass, v.ConfirmMasterPass)
		}
	})
	if !v.PassSheetOpen {
		v.NewMasterPass = ""
		v.ConfirmMasterPass = ""
	}

	bTitle := "导出 .mwb 加密备份"
	if v.BackupMode == 1 {
		bTitle = "导入 .mwb 加密备份"
	}
	mSheet(u, p, &v.BackupSheetOpen, bTitle, []float32{0.5}, func() {
		mField(u, p, "vb-pass", "备份加密口令", &v.BackupPassphrase, "至少 6 位口令", true)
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
	mSheet(u, p, &c.ProxySheetOpen, "出站代理管理", []float32{0.78}, func() {
		if mPrimaryBtn(u, p, "prx-new-btn", "新增代理", false).FillWidth().Clicked() {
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
					if mDangerBtn(u, p, "prx-del-"+prx.ID, "删除", false).MinHeight(34).Clicked() {
						c.DeleteProxy(prx.ID)
					}
				})
			})
		}
	})

	pf := &c.ProxyForm
	mSheet(u, p, &pf.Open, "配置代理服务器", []float32{0.72}, func() {
		mField(u, p, "pf-name", "名称", &pf.Name, "公司代理", false)
		mSegmented(u, p, "pf-proto", []string{"SOCKS5", "HTTP"}, &pf.ProtoIdx)
		ui.Row(u).FillWidth().Gap(8).Children(func() {
			ui.Column(u).Grow(2).MinWidth(0).Children(func() {
				mField(u, p, "pf-host", "主机", &pf.Host, "127.0.0.1", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
			})
			ui.Column(u).Grow(1).MinWidth(0).Children(func() {
				mField(u, p, "pf-port", "端口", &pf.Port, "1080", false).Keyboard(ui.KeyboardNumber)
			})
		})
		mField(u, p, "pf-user", "用户名", &pf.Username, "可选", false).Autocorrect(false).Capitalize(ui.CapitalizeNone)
		mField(u, p, "pf-pass", "密码", &pf.Password, "可选", true)
		if pf.ErrorMsg != "" {
			ui.Text(u, pf.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
		}
		if mPrimaryBtn(u, p, "pf-save", "保存代理", false).FillWidth().Clicked() {
			_ = c.SaveProxyForm()
		}
	})
	if !pf.Open {
		pf.Password = ""
	}
}

func (c *Controller) renderKnownHostsSheet(u *ui.Context, p theme.Palette) {
	mSheet(u, p, &c.KnownHostsOpen, "已知主机指纹", []float32{0.75}, func() {
		if len(c.KnownHosts) == 0 {
			ui.Text(u, "暂无已信任的主机指纹").FontSize(fontBody).TextColor(p.TextMuted)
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
					if mDangerBtn(u, p, "kh-del-"+kh.HostPort, "移除", false).MinHeight(34).Clicked() {
						c.DeleteKnownHost(kh.HostPort)
					}
				})
			})
		}
	})
}
