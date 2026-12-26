package mobileapp

import (
	"fmt"
	"strings"

	"mewossh/internal/core"
	mewosftp "mewossh/internal/sftp"
	"mewossh/internal/ui/theme"

	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
)

func (c *Controller) renderSFTPTab(u *ui.Context, p theme.Palette) {
	sess := c.ActiveSession()
	_, activeTransfers := c.TransferSnapshot()

	// Top bar
	ui.Row(u.Key("sftp-topbar")).FillWidth().MinHeight(54).Padding(6, 10, 6, 16).Gap(6).AlignItems(ui.Center).
		Background(p.Chassis).Children(func() {
		title := "文件"
		if sess != nil {
			title = c.MaskText(sess.Title, sess.ConnCfg.Username)
		}
		ui.Text(u, title).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")

		if sess != nil && sess.SFTPSvc != nil {
			if mIconBtn(u, p, "sftp-upload", "上传文件", theme.IconUpload, false).Clicked() {
				c.PickAndUploadFiles(sess)
			}
			if mIconBtn(u, p, "sftp-mkdir", "新建文件夹", theme.IconFolderPlus, false).Clicked() {
				c.SFTPCreateIsDir = true
				c.SFTPCreateName = ""
				c.SFTPCreateOpen = true
			}
			if mIconBtn(u, p, "sftp-refresh", "刷新目录", theme.IconRefresh, false).Clicked() {
				c.RefreshRemoteDir(sess, sess.RemoteCWD)
			}
		}
		if mIconBtn(u, p, "sftp-xfers", "传输队列", theme.IconTransfer, c.TransfersSheet || activeTransfers > 0).Clicked() {
			c.TransfersSheet = true
		}
	})

	if sess == nil {
		mEmptyState(u, p, theme.IconFolder, "连接主机后即可浏览远端文件", "前往主机列表", func() {
			c.ActiveTab = TabHosts
			c.publishViewSnapshot()
		})
		c.renderRemoteEditorSheet(u, p)
		c.renderTransfersSheet(u, p)
		return
	}
	if sess.SFTPSvc == nil {
		msg := "SFTP 通道正在初始化…"
		if sess.SFTPError != "" {
			msg = "SFTP 初始化失败：" + c.MaskText(sess.SFTPError, sess.ConnCfg.Username)
		} else if sess.State != SessionConnected {
			msg = "当前会话未连接"
		}
		mEmptyState(u, p, theme.IconFolder, msg, "切换终端", func() {
			c.ActiveTab = TabTerminal
			c.publishViewSnapshot()
		})
		c.renderRemoteEditorSheet(u, p)
		c.renderTransfersSheet(u, p)
		return
	}

	// Path bar + filter + quick toggles
	ui.Column(u.Key("sftp-controls")).FillWidth().Padding(0, 12, 8, 12).Gap(8).Children(func() {
		ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			if mIconBtn(u, p, "sftp-up", "返回上级", theme.IconFolderUp, false).Size(38, 38).Clicked() {
				c.NavigateRemoteParent(sess)
			}
			ui.Row(u).Grow(1).MinWidth(0).MinHeight(38).Padding(6, 10).Radius(radiusInner).
				Background(p.Island).Border(hairline, p.BorderSubtle).AlignItems(ui.Center).Children(func() {
				cwd := sess.RemoteCWD
				if cwd == "" {
					cwd = "/"
				}
				ui.Text(u, cwd).Grow(1).MinWidth(0).FontSize(fontCaption).Font(theme.ContextMono(u)).
					TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
			})
			if mChip(u, p, "sftp-newfile", "+文件", false).MinHeight(38).Clicked() {
				c.SFTPCreateIsDir = false
				c.SFTPCreateName = ""
				c.SFTPCreateOpen = true
			}
		})
		ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			ui.TextInput(u.Key("sftp-filter"), &c.SFTPFilter).Grow(1).MinWidth(0).MinHeight(38).
				Placeholder("过滤当前目录文件").Label("过滤文件").Radius(radiusInner).
				Border(hairline, p.BorderStrong).Background(p.Island).FontSize(fontBody)
			if mChip(u, p, "sftp-hidden", "隐藏文件", c.Prefs.ShowHiddenFiles).MinHeight(38).Clicked() {
				c.Prefs.ShowHiddenFiles = !c.Prefs.ShowHiddenFiles
				c.SavePrefs()
			}
			if mChip(u, p, "sftp-follow", "跟随终端", c.Prefs.SFTPFollowCWD).MinHeight(38).Clicked() {
				c.Prefs.SFTPFollowCWD = !c.Prefs.SFTPFollowCWD
				c.SavePrefs()
			}
		})
	})

	if sess.SFTPError != "" {
		ui.Row(u).FillWidth().Padding(0, 12, 8, 12).Children(func() {
			ui.Text(u, sess.SFTPError).FontSize(fontCaption).TextColor(p.Vermilion)
		})
	}

	// File list
	entries := filterSFTPEntries(sess.RemoteFiles, c.SFTPFilter, c.Prefs.ShowHiddenFiles)
	if sess.SFTPLoading && len(entries) == 0 {
		ui.Column(u).FillWidth().Grow(1).AlignItems(ui.Center).Justify(ui.Center).Gap(8).Children(func() {
			ui.Spinner(u).Size(22, 22)
			ui.Text(u, "正在读取目录…").FontSize(fontCaption).TextColor(p.TextMuted)
		})
	} else if len(entries) == 0 {
		mEmptyState(u, p, theme.IconFolder, "当前目录为空", "上传文件", func() {
			c.PickAndUploadFiles(sess)
		})
	} else {
		ui.Scroll(u.Key("sftp-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(0, 12, 16, 12).Gap(6).Children(func() {
				for _, entry := range entries {
					entry := entry
					c.renderSFTPRow(u, p, sess, entry)
				}
			})
		})
	}

	c.renderSFTPActionSheet(u, p, sess)
	c.renderSFTPCreateSheet(u, p, sess)
	c.renderSFTPRenameSheet(u, p, sess)
	c.renderSFTPChmodSheet(u, p, sess)
	c.renderRemoteEditorSheet(u, p)
	c.renderTransfersSheet(u, p)
}

func (c *Controller) renderSFTPRow(u *ui.Context, p theme.Palette, sess *Session, entry mewosftp.FileEntry) {
	icon := theme.IconFile
	iconColor := p.TextSecondary
	if entry.IsParent {
		icon = theme.IconFolderUp
	} else if entry.IsDir {
		icon = theme.IconFolder
		iconColor = p.Accent
	} else if entry.IsCode {
		icon = theme.IconFileCode
	}

	ui.Row(u.Key("sftp-row-"+entry.FullPath)).FillWidth().Padding(6, 8, 6, 12).Gap(6).Radius(radiusInner).
		Background(p.Island).Border(hairline, p.BorderIsland).AlignItems(ui.Center).Children(func() {
		mainBtn := ui.ButtonBase(u.Key("sftp-open-"+entry.FullPath)).Grow(1).MinWidth(0).Padding(4, 4, 4, 0).
			Radius(6).Label(entry.Name)
		mainBtn.Children(func() {
			ui.Row(u).FillWidth().Gap(10).AlignItems(ui.Center).Children(func() {
				ui.Icon(u, icon).FontSize(18).TextColor(iconColor)
				ui.Column(u).Grow(1).MinWidth(0).Gap(2).Children(func() {
					ui.Text(u, entry.Name).FontSize(fontBody).FontWeight(500).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					meta := entry.SizeText
					if !entry.IsParent {
						meta = entry.SizeText + "  " + entry.PermText + "  " + entry.ModText
					}
					ui.Text(u, meta).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
				})
			})
		})
		if !entry.IsParent {
			more := mIconBtn(u, p, "sftp-more-"+entry.FullPath, "文件操作", theme.IconEdit, false)
			if more.Clicked() {
				cp := entry
				c.SFTPActionTarget = &cp
				c.SFTPActionOpen = true
			}
		}

		if mainBtn.LongPressed() && !entry.IsParent {
			cp := entry
			c.SFTPActionTarget = &cp
			c.SFTPActionOpen = true
		} else if mainBtn.Clicked() {
			if entry.IsParent || entry.IsDir {
				c.RefreshRemoteDir(sess, entry.FullPath)
			} else {
				c.OpenRemoteEditor(sess, entry)
			}
		}
	})
}

func (c *Controller) renderSFTPActionSheet(u *ui.Context, p theme.Palette, sess *Session) {
	if c.SFTPActionTarget == nil {
		return
	}
	entry := *c.SFTPActionTarget
	var actions []mobile.Action
	if !entry.IsDir {
		actions = append(actions, mobile.Action{
			Label: "查看与编辑文本",
			OnTap: func() { c.OpenRemoteEditor(sess, entry) },
		})
	} else {
		actions = append(actions, mobile.Action{
			Label: "打开目录",
			OnTap: func() { c.RefreshRemoteDir(sess, entry.FullPath) },
		})
	}
	actions = append(actions,
		mobile.Action{Label: "下载到手机", OnTap: func() { c.QueueDownload(sess, entry) }},
		mobile.Action{Label: "重命名", OnTap: func() {
			c.SFTPRenameFrom = entry.FullPath
			c.SFTPRenameTo = entry.Name
			c.SFTPRenameOpen = true
		}},
		mobile.Action{Label: "修改权限 (chmod)", OnTap: func() {
			c.SFTPChmodPath = entry.FullPath
			c.SFTPChmodOctal = fmt.Sprintf("%03o", entry.Octal)
			c.SFTPChmodOpen = true
		}},
		mobile.Action{Label: "删除", Destructive: true, OnTap: func() { c.DeleteRemoteEntry(sess, entry) }},
	)
	mobile.ActionSheet(u, &c.SFTPActionOpen, mobile.ActionSheetOptions{
		Title:   entry.Name,
		Message: entry.FullPath,
		Cancel:  "取消",
	}, actions...)
}

func (c *Controller) renderSFTPCreateSheet(u *ui.Context, p theme.Palette, sess *Session) {
	title := "新建文件"
	if c.SFTPCreateIsDir {
		title = "新建文件夹"
	}
	mSheet(u, p, &c.SFTPCreateOpen, title, []float32{0.42}, func() {
		mField(u, p, "sftp-create-name", "名称", &c.SFTPCreateName, "输入名称", false).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)
		if mPrimaryBtn(u, p, "sftp-create-ok", "创建", false).FillWidth().Clicked() {
			c.CreateRemoteEntry(sess, c.SFTPCreateName, c.SFTPCreateIsDir)
		}
	})
}

func (c *Controller) renderSFTPRenameSheet(u *ui.Context, p theme.Palette, sess *Session) {
	mSheet(u, p, &c.SFTPRenameOpen, "重命名", []float32{0.42}, func() {
		mField(u, p, "sftp-rename-to", "新名称", &c.SFTPRenameTo, "输入新名称", false).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)
		if mPrimaryBtn(u, p, "sftp-rename-ok", "确认重命名", false).FillWidth().Clicked() {
			c.RenameRemoteEntry(sess, c.SFTPRenameFrom, c.SFTPRenameTo)
		}
	})
}

func (c *Controller) renderSFTPChmodSheet(u *ui.Context, p theme.Palette, sess *Session) {
	mSheet(u, p, &c.SFTPChmodOpen, "修改文件权限", []float32{0.42}, func() {
		mField(u, p, "sftp-chmod-in", "八进制权限", &c.SFTPChmodOctal, "例如 644 或 755", false).
			Keyboard(ui.KeyboardNumber)
		if mPrimaryBtn(u, p, "sftp-chmod-ok", "应用权限", false).FillWidth().Clicked() {
			c.ChmodRemoteEntry(sess, c.SFTPChmodPath, c.SFTPChmodOctal)
		}
	})
}

func (c *Controller) renderRemoteEditorSheet(u *ui.Context, p theme.Palette) {
	ed := &c.RemoteEditor
	bg := p.Island
	mobile.Sheet(u, &ed.Open, mobile.SheetOptions{
		Detents:    []float32{0.92},
		Background: &bg,
		Label:      ed.FileName,
	}, func() {
		ui.Column(u).Fill().Children(func() {
			ui.Row(u).FillWidth().MinHeight(48).Padding(4, 12, 8, 16).Gap(8).AlignItems(ui.Center).
				BorderWidth(0, 0, hairline, 0).BorderColor(p.BorderSubtle).Children(func() {
				ui.Text(u, ed.FileName).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				if mIconBtn(u, p, "sheet-close-remote-editor", "关闭", theme.IconClose, false).Clicked() {
					ed.Open = false
				}
			})

			ui.Column(u).FillWidth().Grow(1).Basis(0).MinHeight(0).Padding(10, 16, 12, 16).Gap(8).Children(func() {
				ui.Text(u, ed.RemotePath).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
				if ed.Loading {
					ui.Row(u).FillWidth().Grow(1).Padding(24).AlignItems(ui.Center).Justify(ui.Center).Gap(8).Children(func() {
						ui.Spinner(u).Size(18, 18)
						ui.Text(u, "正在读取远端文件…").FontSize(fontBody).TextColor(p.TextSecondary)
					})
					return
				}
				if ed.ErrorMsg != "" {
					ui.Text(u, ed.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
				}
				ui.TextArea(u.Key("remote-editor-ta"), &ed.Content).FillWidth().Grow(1).Basis(0).MinHeight(160).
					Font(theme.ContextMono(u)).FontSize(fontBody).Radius(radiusInner).
					Border(hairline, p.BorderStrong).Background(p.SubSheet).Label("文件内容")
			})

			if !ed.Loading {
				_, _, bottom, _ := u.SafeArea()
				footerBottom := max(float32(14), 24-bottom)
				ui.Row(u).FillWidth().Shrink(0).Padding(8, 16, footerBottom, 16).Gap(8).
					BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle).Children(func() {
					if ed.HasConflict {
						if mSecondaryBtn(u, p, "ed-reload-latest", "改用远端最新", false).Grow(1).Clicked() {
							ed.Content = ed.ConflictLatest
							ed.Snapshot.Content = ed.ConflictLatest
							ed.Snapshot.ModTime = ed.ConflictLatestModTime
							ed.HasConflict = false
							ed.ErrorMsg = ""
						}
						if mDangerBtn(u, p, "ed-force-save", "强制覆盖保存", ed.Saving).Grow(1).Clicked() {
							c.SaveRemoteEditor(true)
						}
					} else {
						if mPrimaryBtn(u, p, "ed-save", "保存到远端", ed.Saving).FillWidth().Clicked() {
							c.SaveRemoteEditor(false)
						}
					}
				})
			}
		})
	})
}

func (c *Controller) renderTransfersSheet(u *ui.Context, p theme.Palette) {
	mSheet(u, p, &c.TransfersSheet, "传输队列", []float32{0.68, 0.9}, func() {
		items, _ := c.TransferSnapshot()
		if len(items) == 0 {
			ui.Text(u, "暂无传输记录").FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		ui.Row(u).FillWidth().Justify(ui.End).Children(func() {
			if mSecondaryBtn(u, p, "xfer-clear", "清理已完成", false).MinHeight(36).Clicked() {
				c.ClearFinishedTransfers()
			}
		})
		for _, it := range items {
			it := it
			mCard(u.Key("xfer-card-"+it.ID), p, func() {
				dirLabel := "上传"
				if it.Direction == "download" {
					dirLabel = "下载"
				}
				ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					mBadge(u, p, dirLabel, it.Direction == "upload", false)
					ui.Text(u, it.RemotePath).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(500).
						TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					mBadge(u, p, transferStatusLabel(it.Status), it.Status == core.TransferDone, it.Status == core.TransferFailed)
				})
				var pct float64
				if it.TotalBytes > 0 {
					pct = float64(it.DoneBytes) / float64(it.TotalBytes)
				} else if it.Status == core.TransferDone {
					pct = 1
				}
				ui.Progress(u, pct).FillWidth()
				stat := fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(it.DoneBytes), mewosftp.FormatIECBytes(it.TotalBytes))
				if it.SpeedBps > 0 {
					stat += "  " + mewosftp.FormatIECBytes(it.SpeedBps) + "/s"
				}
				if it.Resumed {
					stat += "  断点续传"
				}
				ui.Text(u, stat).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted)
				if it.ErrorMsg != "" {
					ui.Text(u, it.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
				}
				ui.Row(u).FillWidth().Gap(6).Children(func() {
					if it.Status == core.TransferRunning {
						if mSecondaryBtn(u, p, "xfer-pause-"+it.ID, "暂停", false).MinHeight(34).Clicked() {
							c.PauseTransfer(it.ID)
						}
						if mDangerBtn(u, p, "xfer-cancel-"+it.ID, "取消", false).MinHeight(34).Clicked() {
							c.CancelTransfer(it.ID)
						}
					} else if it.Status == core.TransferPaused || it.Status == core.TransferFailed {
						if mPrimaryBtn(u, p, "xfer-resume-"+it.ID, "继续", false).MinHeight(34).Clicked() {
							c.ResumeTransfer(it.ID)
						}
						if mDangerBtn(u, p, "xfer-cancel2-"+it.ID, "取消", false).MinHeight(34).Clicked() {
							c.CancelTransfer(it.ID)
						}
					}
				})
			})
		}
	})
}

func filterSFTPEntries(entries []mewosftp.FileEntry, filter string, showHidden bool) []mewosftp.FileEntry {
	q := strings.ToLower(strings.TrimSpace(filter))
	out := make([]mewosftp.FileEntry, 0, len(entries))
	for _, e := range entries {
		if e.IsParent {
			out = append(out, e)
			continue
		}
		if !showHidden && strings.HasPrefix(e.Name, ".") {
			continue
		}
		if q != "" && !strings.Contains(strings.ToLower(e.Name), q) {
			continue
		}
		out = append(out, e)
	}
	return out
}

func transferStatusLabel(st core.TransferStatus) string {
	switch st {
	case core.TransferQueued:
		return "排队中"
	case core.TransferRunning:
		return "传输中"
	case core.TransferPaused:
		return "已暂停"
	case core.TransferDone:
		return "已完成"
	case core.TransferFailed:
		return "失败"
	case core.TransferCanceled:
		return "已取消"
	default:
		return string(st)
	}
}
