package mobileapp

import (
	"fmt"
	"strings"

	"mewossh/internal/ai/safety"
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
		title := c.tr("文件")
		if sess != nil {
			title = c.MaskText(sess.Title, sess.ConnCfg.Username)
		}
		ui.Text(u, title).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")

		if sess != nil && sess.SFTPSvc != nil {
			if mIconBtn(u, p, "sftp-search", c.tr("远端搜索"), theme.IconSearch, c.RemoteSearch.Open).Clicked() {
				c.OpenRemoteSearch(sess)
			}
			if mIconBtn(u, p, "sftp-upload", c.tr("上传文件"), theme.IconUpload, c.SFTPUploadMenuOpen).Clicked() {
				c.SFTPUploadMenuOpen = true
			}
			if mIconBtn(u, p, "sftp-mkdir", c.tr("新建文件夹"), theme.IconFolderPlus, false).Clicked() {
				c.SFTPCreateIsDir = true
				c.SFTPCreateName = ""
				c.SFTPCreateOpen = true
			}
			if mIconBtn(u, p, "sftp-refresh", c.tr("刷新"), theme.IconRefresh, false).Clicked() {
				c.RefreshRemoteDir(sess, sess.RemoteCWD)
			}
		}
		if mIconBtn(u, p, "sftp-xfers", c.tr("传输队列"), theme.IconTransfer, c.TransfersSheet || activeTransfers > 0).Clicked() {
			c.TransfersSheet = true
		}
	})

	if sess == nil {
		mEmptyState(u, p, theme.IconFolder, c.tr("连接主机后即可浏览远端文件"), c.tr("前往主机列表"), func() {
			c.SwitchTab(TabHosts)
		})
		c.renderRemoteEditorSheet(u, p)
		c.renderTransfersSheet(u, p)
		return
	}
	if sess.SFTPSvc == nil {
		msg := c.tr("SFTP 通道正在初始化…")
		if sess.SFTPError != "" {
			msg = c.tr("SFTP 初始化失败：") + c.MaskText(sess.SFTPError, sess.ConnCfg.Username)
		} else if sess.State != SessionConnected {
			msg = c.tr("当前会话未连接")
		}
		mEmptyState(u, p, theme.IconFolder, msg, c.tr("切换终端"), func() {
			c.SwitchTab(TabTerminal)
		})
		c.renderRemoteEditorSheet(u, p)
		c.renderTransfersSheet(u, p)
		return
	}

	// Path bar (editable + bookmarks + copy) + filter + quick toggles
	cwd := sess.RemoteCWD
	if cwd == "" {
		cwd = "/"
	}
	places := c.placesForSession(sess)
	isFavPath := places.IsFavorite(cwd)

	ui.Column(u.Key("sftp-controls")).FillWidth().Padding(0, 12, 8, 12).Gap(8).Children(func() {
		if c.SFTPPathEditing {
			editRow := ui.Row(u.Key("sftp-path-edit-row")).FillWidth().Gap(6).AlignItems(ui.Center)
			if !u.Preferences().ReduceMotion {
				editRow.Transition(theme.TransCollapseVertical())
			}
			editRow.Children(func() {
				in := ui.TextInput(u.Key("sftp-path-in"), &c.SFTPPathInput).Grow(1).MinWidth(0).MinHeight(38).
					Placeholder(c.tr("输入远端路径")).Label(c.tr("输入远端路径")).
					Font(theme.ContextMono(u)).FontSize(fontCaption).
					Autocorrect(false).Capitalize(ui.CapitalizeNone).ReturnKey(ui.ReturnGo).
					Radius(radiusInner).Border(hairline, p.BorderStrong).Background(p.Island)
				if in.Submitted() {
					target := strings.TrimSpace(c.SFTPPathInput)
					c.SFTPPathEditing = false
					if target != "" {
						c.RefreshRemoteDir(sess, target)
					}
				}
				if mPrimaryBtn(u, p, "sftp-path-go", c.tr("前往"), false).MinHeight(38).Padding(6, 12).Clicked() {
					target := strings.TrimSpace(c.SFTPPathInput)
					c.SFTPPathEditing = false
					if target != "" {
						c.RefreshRemoteDir(sess, target)
					}
				}
				if mSecondaryBtn(u, p, "sftp-path-cancel", c.tr("取消"), false).MinHeight(38).Padding(6, 10).Clicked() {
					c.SFTPPathEditing = false
				}
			})
		} else {
			ui.Row(u.Key("sftp-path-row")).FillWidth().Gap(4).AlignItems(ui.Center).Children(func() {
				if mIconBtn(u, p, "sftp-up", c.tr("返回上级"), theme.IconFolderUp, false).Size(38, 38).Clicked() {
					c.NavigateRemoteParent(sess)
				}
				pathBtn := applyMobilePressMicro(u, ui.ButtonBase(u.Key("sftp-path-pill")).Grow(1).Basis(0).MinWidth(0).MinHeight(38).
					Padding(6, 10).Radius(radiusInner).Background(p.Island).Border(hairline, p.BorderSubtle).Label(c.tr("输入远端路径")))
				pathBtn.Children(func() {
					ui.Text(u, c.MaskText(cwd, sess.ConnCfg.Username)).Grow(1).MinWidth(0).FontSize(fontCaption).Font(theme.ContextMono(u)).
						TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				})
				if pathBtn.Clicked() {
					c.SFTPPathInput = cwd
					c.SFTPPathEditing = true
				}
				if mIconBtn(u, p, "sftp-fav-toggle", c.tr("收藏当前路径"), theme.IconStar, isFavPath).Size(36, 36).Clicked() {
					c.ToggleSFTPFavorite(sess, cwd)
				}
				if mIconBtn(u, p, "sftp-places-btn", c.tr("路径书签"), theme.IconArchive, c.SFTPPlacesSheetOpen).Size(36, 36).Clicked() {
					c.SFTPPlacesSheetOpen = true
				}
				if mIconBtn(u, p, "sftp-copy-path", c.tr("复制路径"), theme.IconCopy, false).Size(36, 36).Clicked() {
					c.CopyRemotePath(cwd)
				}
				if mChip(u, p, "sftp-newfile", c.tr("+文件"), false).MinHeight(36).Padding(4, 10).Clicked() {
					c.SFTPCreateIsDir = false
					c.SFTPCreateName = ""
					c.SFTPCreateOpen = true
				}
			})
		}
		ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
			ui.TextInput(u.Key("sftp-filter"), &c.SFTPFilter).Grow(1).MinWidth(0).MinHeight(38).
				Placeholder(c.tr("过滤当前目录文件")).Label(c.tr("过滤文件")).Radius(radiusInner).
				Border(hairline, p.BorderStrong).Background(p.Island).FontSize(fontBody)
			if mChip(u, p, "sftp-hidden", c.tr("隐藏文件"), c.Prefs.ShowHiddenFiles).MinHeight(38).Clicked() {
				c.Prefs.ShowHiddenFiles = !c.Prefs.ShowHiddenFiles
				c.SavePrefs()
			}
			if mChip(u, p, "sftp-follow", c.tr("跟随终端"), c.Prefs.SFTPFollowCWD).MinHeight(38).Clicked() {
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
			ui.Text(u, c.tr("正在读取目录…")).FontSize(fontCaption).TextColor(p.TextMuted)
		})
	} else if len(entries) == 0 {
		mEmptyState(u, p, theme.IconFolder, c.tr("当前目录为空"), c.tr("上传文件"), func() {
			c.PickAndUploadFiles(sess)
		})
	} else {
		ui.Scroll(u.Key("sftp-list")).FillWidth().Grow(1).Basis(0).Children(func() {
			ui.Column(u).FillWidth().Padding(0, 12, 16, 12).Gap(6).Children(func() {
				for idx, entry := range entries {
					entry := entry
					c.renderSFTPRow(u, p, sess, entry, idx)
				}
			})
		})
	}

	c.renderSFTPUploadMenu(u, p, sess)
	c.renderSFTPPlacesSheet(u, p, sess)
	c.renderRemoteSearchSheet(u, p, sess)
	c.renderTailViewerSheet(u, p)
	c.renderSFTPActionSheet(u, p, sess)
	c.renderSFTPCreateSheet(u, p, sess)
	c.renderSFTPRenameSheet(u, p, sess)
	c.renderSFTPChmodSheet(u, p, sess)
	c.renderRemoteEditorSheet(u, p)
	c.renderTransfersSheet(u, p)
}

func (c *Controller) renderSFTPRow(u *ui.Context, p theme.Palette, sess *Session, entry mewosftp.FileEntry, idx int) {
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

	row := ui.Row(u.Key("sftp-row-"+entry.FullPath)).FillWidth().Padding(6, 8, 6, 12).Gap(6).Radius(radiusInner).
		Background(p.Island).Border(hairline, p.BorderIsland).AlignItems(ui.Center)
	if !u.Preferences().ReduceMotion {
		row.Transition(theme.TransListItem(idx))
	} else {
		row.Transition(theme.TransSurface())
	}
	row.Children(func() {
		mainBtn := applyMobileCardPressMicro(u, ui.ButtonBase(u.Key("sftp-open-"+entry.FullPath)).Grow(1).MinWidth(0).Padding(4, 4, 4, 0).
			Radius(6).Label(entry.Name))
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
			more := mIconBtn(u, p, "sftp-more-"+entry.FullPath, c.tr("文件操作"), theme.IconEdit, false)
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
		actions = append(actions,
			mobile.Action{
				Label: c.tr("查看与编辑文本"),
				OnTap: func() { c.OpenRemoteEditor(sess, entry) },
			},
			mobile.Action{
				Label: c.tr("实时日志"),
				OnTap: func() { c.OpenTailViewer(sess, entry) },
			},
		)
	} else {
		actions = append(actions, mobile.Action{
			Label: c.tr("打开目录"),
			OnTap: func() { c.RefreshRemoteDir(sess, entry.FullPath) },
		})
	}
	actions = append(actions,
		mobile.Action{Label: c.tr("复制路径"), OnTap: func() { c.CopyRemotePath(entry.FullPath) }},
		mobile.Action{Label: c.tr("下载到手机"), OnTap: func() { c.QueueDownload(sess, entry) }},
		mobile.Action{Label: c.tr("重命名"), OnTap: func() {
			c.SFTPRenameFrom = entry.FullPath
			c.SFTPRenameTo = entry.Name
			c.SFTPRenameOpen = true
		}},
		mobile.Action{Label: c.tr("修改权限 (chmod)"), OnTap: func() {
			c.SFTPChmodPath = entry.FullPath
			c.SFTPChmodOctal = fmt.Sprintf("%03o", entry.Octal)
			c.SFTPChmodOpen = true
		}},
		mobile.Action{Label: c.tr("删除"), Destructive: true, OnTap: func() { c.DeleteRemoteEntry(sess, entry) }},
	)
	mobile.ActionSheet(u, &c.SFTPActionOpen, mobile.ActionSheetOptions{
		Title:   entry.Name,
		Message: c.MaskText(entry.FullPath, sess.ConnCfg.Username),
		Cancel:  c.tr("取消"),
	}, actions...)
}

func (c *Controller) renderSFTPUploadMenu(u *ui.Context, p theme.Palette, sess *Session) {
	mobile.ActionSheet(u, &c.SFTPUploadMenuOpen, mobile.ActionSheetOptions{
		Title:   c.tr("上传文件"),
		Message: c.MaskText(sess.RemoteCWD, sess.ConnCfg.Username),
		Cancel:  c.tr("取消"),
	},
		mobile.Action{Label: c.tr("上传文件"), OnTap: func() { c.PickAndUploadFiles(sess) }},
		mobile.Action{Label: c.tr("上传目录"), OnTap: func() { c.PickAndUploadDirectory(sess) }},
	)
}

func (c *Controller) renderSFTPPlacesSheet(u *ui.Context, p theme.Palette, sess *Session) {
	c.mSheet(u, p, &c.SFTPPlacesSheetOpen, c.tr("路径书签"), []float32{0.68, 0.88}, func() {
		mSegmented(u, p, "sftp-places-seg", []string{c.tr("收藏"), c.tr("常用"), c.tr("最近")}, &c.SFTPPlacesTab)
		places := c.placesForSession(sess)
		var list []string
		var emptyLabel string
		switch c.SFTPPlacesTab {
		case 0:
			list = places.Favorites
			emptyLabel = c.tr("暂无收藏路径")
		case 1:
			list = places.Frequent()
			emptyLabel = c.tr("暂无常用路径")
		default:
			list = places.Recent
			emptyLabel = c.tr("暂无最近访问路径")
		}
		if len(list) == 0 {
			ui.Text(u, emptyLabel).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		for i, dir := range list {
			dir := dir
			isFav := places.IsFavorite(dir)
			ui.Row(u.Key("place-row-"+itoa(c.SFTPPlacesTab)+"-"+itoa(i))).FillWidth().Padding(6, 8, 6, 12).Gap(6).Radius(radiusInner).
				Background(p.SubSheet).Border(hairline, p.BorderSubtle).AlignItems(ui.Center).Children(func() {
				btn := applyMobileCardPressMicro(u, ui.ButtonBase(u.Key("place-go-"+itoa(c.SFTPPlacesTab)+"-"+itoa(i))).
					Grow(1).MinWidth(0).Padding(4, 4, 4, 0).Radius(6).Label(dir))
				btn.Children(func() {
					ui.Row(u).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
						ui.Icon(u, theme.IconFolder).FontSize(16).TextColor(p.Accent)
						ui.Text(u, c.MaskText(dir, sess.ConnCfg.Username)).Grow(1).MinWidth(0).FontSize(fontCaption).
							Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
						if c.SFTPPlacesTab == 1 && places.Counts[dir] > 0 {
							mBadge(u, p, itoa(places.Counts[dir]), false, false)
						}
					})
				})
				if btn.Clicked() {
					c.SFTPPlacesSheetOpen = false
					c.SFTPPathEditing = false
					c.RefreshRemoteDir(sess, dir)
				}
				if mIconBtn(u, p, "place-star-"+itoa(c.SFTPPlacesTab)+"-"+itoa(i), c.tr("收藏当前路径"), theme.IconStar, isFav).Size(34, 34).Clicked() {
					if isFav {
						c.RemoveSFTPFavorite(sess, dir)
					} else {
						c.ToggleSFTPFavorite(sess, dir)
					}
				}
			})
		}
	})
}

func (c *Controller) renderRemoteSearchSheet(u *ui.Context, p theme.Palette, sess *Session) {
	rs := &c.RemoteSearch
	c.mSheet(u, p, &rs.Open, c.tr("远端搜索"), []float32{0.82, 0.94}, func() {
		ui.Text(u, c.MaskText(rs.Root, sess.ConnCfg.Username)).FontSize(fontCaption).Font(theme.ContextMono(u)).
			TextColor(p.TextMuted).SingleLine().Ellipsis("…")

		nameIn := mField(u, p, "rsearch-name", c.tr("文件名"), &rs.NamePattern, c.tr("名称或通配符，如 *.conf"), false).
			Autocorrect(false).Capitalize(ui.CapitalizeNone).ReturnKey(ui.ReturnSearch)
		contentIn := mField(u, p, "rsearch-content", c.tr("文件内容"), &rs.ContentQuery, c.tr("输入要搜索的文本"), false).
			Autocorrect(false).Capitalize(ui.CapitalizeNone).ReturnKey(ui.ReturnSearch)
		if (nameIn.Submitted() || contentIn.Submitted()) && !rs.Running {
			c.StartRemoteSearch(sess)
		}

		ui.Row(u.Key("rsearch-opts")).FillWidth().Gap(6).Wrap().AlignItems(ui.Center).Children(func() {
			if mChip(u, p, "rsearch-case", c.tr("区分大小写"), rs.CaseSensitive).Clicked() {
				rs.CaseSensitive = !rs.CaseSensitive
			}
			if mChip(u, p, "rsearch-regex", c.tr("正则表达式"), rs.UseRegex).Clicked() {
				rs.UseRegex = !rs.UseRegex
			}
		})

		ui.Column(u.Key("rsearch-depth-sec")).FillWidth().Gap(4).Children(func() {
			ui.Text(u, c.tr("搜索深度")).FontSize(fontCaption).FontWeight(500).TextColor(p.TextSecondary)
			depths := []int{2, 4, 6}
			depthIdx := 1
			for i, d := range depths {
				if rs.MaxDepth == d {
					depthIdx = i
					break
				}
			}
			if mSegmented(u, p, "rsearch-depth", []string{c.tr("2 层"), c.tr("4 层"), c.tr("6 层")}, &depthIdx) {
				rs.MaxDepth = depths[depthIdx]
			}
		})

		if rs.Running {
			ui.Row(u.Key("rsearch-running")).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
				ui.Spinner(u.Key("rsearch-spin")).Size(16, 16).TextColor(p.Accent)
				ui.Text(u, c.tr("正在搜索…")).Grow(1).FontSize(fontCaption).TextColor(p.TextSecondary)
				if mDangerBtn(u, p, "rsearch-stop", c.tr("停止搜索"), false).MinHeight(38).Clicked() {
					c.StopRemoteSearch()
				}
			})
		} else {
			disabled := strings.TrimSpace(rs.NamePattern) == "" && strings.TrimSpace(rs.ContentQuery) == ""
			if mPrimaryBtn(u, p, "rsearch-go", c.tr("开始搜索"), disabled).FillWidth().Clicked() {
				c.StartRemoteSearch(sess)
			}
		}

		if rs.ErrorMsg != "" {
			ui.Text(u, c.MaskText(rs.ErrorMsg, sess.ConnCfg.Username)).FontSize(fontCaption).TextColor(p.Vermilion)
		} else if rs.Stopped {
			ui.Text(u, c.tr("已停止搜索")).FontSize(fontCaption).TextColor(p.TextMuted)
		} else if rs.Result.Matches != nil {
			if len(rs.Result.Matches) == 0 {
				ui.Text(u, c.tr("未找到匹配项")).FontSize(fontCaption).TextColor(p.TextMuted)
			} else {
				ui.Row(u.Key("rsearch-cnt-row")).FillWidth().AlignItems(ui.Center).Gap(6).Children(func() {
					mNumericText(u, "rsearch-cnt", c.trf("共 %d 条命中", len(rs.Result.Matches))).
						FontSize(fontCaption).FontWeight(600).TextColor(p.TextSecondary)
				})
				for i, hit := range rs.Result.Matches {
					hit := hit
					loc := c.MaskText(hit.Path, sess.ConnCfg.Username)
					if hit.Line > 0 {
						loc += fmt.Sprintf(":%d", hit.Line)
					}
					card := applyMobileCardPressMicro(u, ui.ButtonBase(u.Key("rsearch-hit-"+itoa(i))).FillWidth().
						Padding(8, 10).Radius(radiusInner).Background(p.SubSheet).Border(hairline, p.BorderSubtle).Label(loc))
					card.Children(func() {
						ui.Column(u).FillWidth().Gap(3).Children(func() {
							ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
								badge := c.tr("文件")
								if hit.IsDir {
									badge = c.tr("目录")
								}
								mBadge(u, p, badge, hit.IsDir, false)
								ui.Text(u, loc).Grow(1).MinWidth(0).FontSize(fontCaption).FontWeight(600).
									Font(theme.ContextMono(u)).TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
							})
							if hit.Snippet != "" && !c.Prefs.PrivacyMask {
								ui.Text(u, strings.TrimSpace(hit.Snippet)).FillWidth().FontSize(fontCaption).
									Font(theme.ContextMono(u)).TextColor(p.TextSecondary).MaxLines(2)
							}
						})
					})
					if card.Clicked() {
						c.OpenRemoteSearchHit(sess, hit)
					}
				}
			}
		}
	})
	if !rs.Open && rs.Running {
		c.StopRemoteSearch()
	}
}

func (c *Controller) renderTailViewerSheet(u *ui.Context, p theme.Palette) {
	tv := &c.TailViewer
	bg := p.Island
	mobile.Sheet(u, &tv.Open, mobile.SheetOptions{
		Detents:    []float32{0.88, 0.96},
		Background: &bg,
		Label:      c.tr("实时日志") + " " + tv.FileName,
	}, func() {
		ui.Column(u).Fill().Children(func() {
			ui.Row(u).FillWidth().MinHeight(48).Padding(4, 12, 8, 16).Gap(8).AlignItems(ui.Center).
				BorderWidth(0, 0, hairline, 0).BorderColor(p.BorderSubtle).Children(func() {
				ui.Icon(u, theme.IconActivity).FontSize(16).TextColor(p.Accent)
				ui.Text(u, tv.FileName).Grow(1).MinWidth(0).FontSize(fontTitle).FontWeight(600).
					TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
				if tv.Paused {
					mBadge(u, p, c.tr("已暂停"), false, true)
				}
				if mIconBtn(u, p, "tail-close", c.tr("关闭"), theme.IconClose, false).Clicked() {
					c.CloseTailViewer()
				}
			})

			ui.Column(u).FillWidth().Grow(1).Basis(0).MinHeight(0).Padding(8, 14, 14, 14).Gap(8).Children(func() {
				ui.Text(u, c.MaskText(tv.RemotePath)).FontSize(fontCaption).Font(theme.ContextMono(u)).
					TextColor(p.TextMuted).SingleLine().Ellipsis("…")

				ui.Row(u.Key("tail-toolbar")).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					ui.TextInput(u.Key("tail-query"), &tv.Query).Grow(1).MinWidth(0).MinHeight(38).
						Placeholder(c.tr("筛选日志关键字")).Label(c.tr("筛选日志关键字")).
						Radius(radiusInner).Border(hairline, p.BorderStrong).Background(p.SubSheet).FontSize(fontBody)
					pauseLbl := c.tr("暂停")
					if tv.Paused {
						pauseLbl = c.tr("继续")
					}
					if mSecondaryBtn(u, p, "tail-pause", pauseLbl, false).MinHeight(38).Padding(6, 10).Clicked() {
						tv.SetPaused(!tv.Paused)
					}
					if mSecondaryBtn(u, p, "tail-clear", c.tr("清空"), false).MinHeight(38).Padding(6, 10).Clicked() {
						tv.Clear()
					}
				})

				if tv.ErrorMsg != "" {
					ui.Text(u, c.MaskText(tv.ErrorMsg)).FontSize(fontCaption).TextColor(p.Vermilion)
				}

				lines := tv.FilteredVisible()
				if !tv.Loaded && tv.ErrorMsg == "" {
					ui.Row(u).FillWidth().Grow(1).AlignItems(ui.Center).Justify(ui.Center).Gap(8).Children(func() {
						ui.Spinner(u.Key("tail-spin")).Size(18, 18).TextColor(p.Accent)
						ui.Text(u, c.tr("正在加载日志…")).FontSize(fontBody).TextColor(p.TextSecondary)
					})
				} else if len(lines) == 0 {
					ui.Row(u).FillWidth().Grow(1).AlignItems(ui.Center).Justify(ui.Center).Children(func() {
						ui.Text(u, c.tr("暂无日志内容")).FontSize(fontBody).TextColor(p.TextMuted)
					})
				} else {
					ui.Scroll(u.Key("tail-scroll")).FillWidth().Grow(1).Basis(0).Radius(radiusInner).
						Background(p.SubSheet).Border(hairline, p.BorderSubtle).Children(func() {
						ui.Column(u).FillWidth().Padding(8, 10).Gap(2).Children(func() {
							for i, raw := range lines {
								clean := strings.TrimRight(raw, "\r")
								clean, _ = safety.SanitizeContext(clean, c.Prefs.PrivacyMask)
								if c.Prefs.PrivacyMask {
									clean = c.MaskText(clean)
								}
								ui.RichText(u.Key("tail-ln-"+itoa(i)), tailHighlightSpans(clean, tv.Query, p)...).
									FillWidth().Font(theme.ContextMono(u)).FontSize(fontCaption).LineHeight(1.4).TextColor(p.TextPrimary)
							}
						})
					})
				}

				ui.Row(u.Key("tail-footer")).FillWidth().AlignItems(ui.Center).Children(func() {
					mNumericText(u, "tail-line-cnt", c.trf("缓冲区 %d 行", len(lines))).
						FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted)
				})
			})
		})
	})
	if !tv.Open && tv.cancel != nil {
		c.CloseTailViewer()
	}
}

func (c *Controller) renderSFTPCreateSheet(u *ui.Context, p theme.Palette, sess *Session) {
	title := c.tr("新建文件")
	if c.SFTPCreateIsDir {
		title = c.tr("新建文件夹")
	}
	c.mSheet(u, p, &c.SFTPCreateOpen, title, []float32{0.42}, func() {
		mField(u, p, "sftp-create-name", c.tr("名称"), &c.SFTPCreateName, c.tr("输入名称"), false).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)
		if mPrimaryBtn(u, p, "sftp-create-ok", c.tr("创建"), false).FillWidth().Clicked() {
			c.CreateRemoteEntry(sess, c.SFTPCreateName, c.SFTPCreateIsDir)
		}
	})
}

func (c *Controller) renderSFTPRenameSheet(u *ui.Context, p theme.Palette, sess *Session) {
	c.mSheet(u, p, &c.SFTPRenameOpen, c.tr("重命名"), []float32{0.42}, func() {
		mField(u, p, "sftp-rename-to", c.tr("新名称"), &c.SFTPRenameTo, c.tr("输入新名称"), false).
			Autocorrect(false).Capitalize(ui.CapitalizeNone)
		if mPrimaryBtn(u, p, "sftp-rename-ok", c.tr("确认重命名"), false).FillWidth().Clicked() {
			c.RenameRemoteEntry(sess, c.SFTPRenameFrom, c.SFTPRenameTo)
		}
	})
}

func (c *Controller) renderSFTPChmodSheet(u *ui.Context, p theme.Palette, sess *Session) {
	c.mSheet(u, p, &c.SFTPChmodOpen, c.tr("修改文件权限"), []float32{0.42}, func() {
		mField(u, p, "sftp-chmod-in", c.tr("八进制权限"), &c.SFTPChmodOctal, c.tr("例如 644 或 755"), false).
			Keyboard(ui.KeyboardNumber)
		if mPrimaryBtn(u, p, "sftp-chmod-ok", c.tr("应用权限"), false).FillWidth().Clicked() {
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
				if !ed.Loading {
					diffLbl := c.tr("对比修改")
					if ed.ShowDiff {
						diffLbl = c.tr("返回编辑")
					}
					if mChip(u, p, "ed-diff-toggle", diffLbl, ed.ShowDiff).MinHeight(34).Clicked() {
						ed.ShowDiff = !ed.ShowDiff
					}
				}
				if mIconBtn(u, p, "sheet-close-remote-editor", c.tr("关闭"), theme.IconClose, false).Clicked() {
					c.RequestCloseRemoteEditor()
				}
			})

			if ed.DiscardConfirmOpen {
				bar := ui.Column(u.Key("ed-discard-bar")).FillWidth().Padding(10, 16).Gap(8).
					Background(p.VermilionSoft).BorderWidth(0, 0, hairline, 0).BorderColor(p.Vermilion)
				if !u.Preferences().ReduceMotion {
					bar.Transition(theme.TransCollapseVertical())
				}
				bar.Children(func() {
					ui.Text(u, c.tr("存在未保存修改")).FontSize(fontBody).FontWeight(600).TextColor(p.Vermilion)
					ui.Row(u).FillWidth().Gap(8).Children(func() {
						if mSecondaryBtn(u, p, "ed-keep-editing", c.tr("继续编辑"), false).Grow(1).MinHeight(38).Clicked() {
							ed.DiscardConfirmOpen = false
						}
						if mDangerBtn(u, p, "ed-discard-ok", c.tr("放弃修改"), false).Grow(1).MinHeight(38).Clicked() {
							c.DiscardRemoteEditorChanges()
						}
					})
				})
			}

			ui.Column(u).FillWidth().Grow(1).Basis(0).MinHeight(0).Padding(10, 16, 12, 16).Gap(8).Children(func() {
				ui.Text(u, c.MaskText(ed.RemotePath)).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
				if ed.Loading {
					ui.Row(u).FillWidth().Grow(1).Padding(24).AlignItems(ui.Center).Justify(ui.Center).Gap(8).Children(func() {
						ui.Spinner(u).Size(18, 18)
						ui.Text(u, c.tr("正在读取远端文件…")).FontSize(fontBody).TextColor(p.TextSecondary)
					})
					return
				}
				if ed.ErrorMsg != "" {
					ui.Text(u, ed.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
				}
				if ed.ShowDiff {
					diffLines := ComputeLineDiff(ed.OriginalContent, ed.Content)
					if len(diffLines) == 0 {
						ui.Row(u.Key("ed-diff-empty")).FillWidth().Grow(1).AlignItems(ui.Center).Justify(ui.Center).
							Radius(radiusInner).Background(p.SubSheet).Border(hairline, p.BorderSubtle).Children(func() {
							ui.Text(u, c.tr("当前无未保存修改")).FontSize(fontBody).TextColor(p.TextMuted)
						})
					} else {
						ui.Scroll(u.Key("ed-diff-scroll")).FillWidth().Grow(1).Basis(0).Radius(radiusInner).
							Background(p.SubSheet).Border(hairline, p.BorderSubtle).Children(func() {
							ui.Column(u).FillWidth().Padding(8, 8).Gap(2).Children(func() {
								for i, dl := range diffLines {
									prefix := " "
									rowBg := ui.Transparent
									ink := p.TextSecondary
									switch dl.Kind {
									case DiffRemoved:
										prefix = "-"
										rowBg = p.VermilionSoft
										ink = p.Vermilion
									case DiffAdded:
										prefix = "+"
										rowBg = p.LiveSoft
										ink = p.Live
									}
									ui.Row(u.Key("ed-dl-"+itoa(i))).FillWidth().Padding(2, 6).Radius(4).Background(rowBg).Children(func() {
										ui.Text(u, prefix+" "+dl.Text).FillWidth().FontSize(fontCaption).
											Font(theme.ContextMono(u)).TextColor(ink)
									})
								}
							})
						})
					}
				} else {
					ui.TextArea(u.Key("remote-editor-ta"), &ed.Content).FillWidth().Grow(1).Basis(0).MinHeight(160).
						Font(theme.ContextMono(u)).FontSize(fontBody).Radius(radiusInner).
						Border(hairline, p.BorderStrong).Background(p.SubSheet).Label(c.tr("文件内容")).Disabled(ed.Saving)
				}
			})

			if !ed.Loading {
				_, _, bottom, _ := u.SafeArea()
				footerBottom := max(float32(14), 24-bottom)
				ui.Row(u).FillWidth().Shrink(0).Padding(8, 16, footerBottom, 16).Gap(8).AlignItems(ui.Center).
					BorderWidth(hairline, 0, 0, 0).BorderColor(p.BorderSubtle).Children(func() {
					if ed.Saving {
						ui.Spinner(u.Key("ed-save-spin")).Size(16, 16).TextColor(p.Accent)
					}
					if ed.HasConflict {
						if mSecondaryBtn(u, p, "ed-reload-latest", c.tr("改用远端最新"), ed.Saving).Grow(1).Clicked() {
							ed.Content = ed.ConflictLatest
							ed.OriginalContent = ed.ConflictLatest
							ed.Snapshot.Content = ed.ConflictLatest
							ed.Snapshot.ModTime = ed.ConflictLatestModTime
							ed.HasConflict = false
							ed.DiscardConfirmOpen = false
							ed.ErrorMsg = ""
						}
						if mDangerBtn(u, p, "ed-force-save", c.tr("强制覆盖保存"), ed.Saving).Grow(1).Clicked() {
							c.SaveRemoteEditor(true)
						}
					} else {
						saveLabel := c.tr("保存到远端")
						if ed.Saving {
							saveLabel = c.tr("保存中…")
						}
						if mPrimaryBtn(u, p, "ed-save", saveLabel, ed.Saving).Grow(1).Clicked() {
							c.SaveRemoteEditor(false)
						}
					}
				})
			}
		})
	})
	if !ed.Open && !ed.Loading && ed.RemotePath != "" && ed.Content != ed.OriginalContent {
		ed.Open = true
		ed.DiscardConfirmOpen = true
	}
}

func (c *Controller) renderTransfersSheet(u *ui.Context, p theme.Palette) {
	c.mSheet(u, p, &c.TransfersSheet, c.tr("传输队列"), []float32{0.68, 0.9}, func() {
		items, _ := c.TransferSnapshot()
		if len(items) == 0 {
			ui.Text(u, c.tr("暂无传输记录")).FontSize(fontBody).TextColor(p.TextMuted)
			return
		}
		ui.Row(u).FillWidth().Justify(ui.End).Children(func() {
			if mSecondaryBtn(u, p, "xfer-clear", c.tr("清理已完成"), false).MinHeight(36).Clicked() {
				c.ClearFinishedTransfers()
			}
		})
		for _, it := range items {
			it := it
			mCard(u.Key("xfer-card-"+it.ID), p, func() {
				dirLabel := c.tr("上传")
				if it.Direction == "download" {
					dirLabel = c.tr("下载")
				}
				ui.Row(u).FillWidth().Gap(6).AlignItems(ui.Center).Children(func() {
					mBadge(u, p, dirLabel, it.Direction == "upload", false)
					ui.Text(u, it.RemotePath).Grow(1).MinWidth(0).FontSize(fontBody).FontWeight(500).
						TextColor(p.TextPrimary).SingleLine().Ellipsis("…")
					mBadge(u, p, c.tr(transferStatusLabel(it.Status)), it.Status == core.TransferDone, it.Status == core.TransferFailed)
				})
				var pct float64
				if it.TotalBytes > 0 {
					pct = float64(it.DoneBytes) / float64(it.TotalBytes)
				} else if it.Status == core.TransferDone {
					pct = 1
				}
				clampedPct := clamp01(pct)
				mAnimatedTrack(u, "xfer-track-"+it.ID, p.SubSheet, p.Accent, float32(clampedPct), 4)
				stat := fmt.Sprintf("%s / %s", mewosftp.FormatIECBytes(it.DoneBytes), mewosftp.FormatIECBytes(it.TotalBytes))
				if it.SpeedBps > 0 {
					stat += "  " + mewosftp.FormatIECBytes(it.SpeedBps) + "/s"
				}
				if it.Resumed {
					stat += "  " + c.tr("断点续传")
				}
				ui.Row(u.Key("xfer-stat-"+it.ID)).FillWidth().Gap(8).AlignItems(ui.Center).Children(func() {
					ui.Text(u, stat).Grow(1).MinWidth(0).FontSize(fontCaption).Font(theme.ContextMono(u)).TextColor(p.TextMuted).SingleLine().Ellipsis("…")
					mNumericText(u, "xfer-pct-"+it.ID, fmt.Sprintf("%d%%", int(clampedPct*100+0.5))).
						FontSize(fontCaption).FontWeight(600).Font(theme.ContextMono(u)).TextColor(p.Accent)
				})
				if it.ErrorMsg != "" {
					ui.Text(u, it.ErrorMsg).FontSize(fontCaption).TextColor(p.Vermilion)
				}
				ui.Row(u).FillWidth().Gap(6).Children(func() {
					if it.Status == core.TransferRunning {
						if mSecondaryBtn(u, p, "xfer-pause-"+it.ID, c.tr("暂停"), false).MinHeight(34).Clicked() {
							c.PauseTransfer(it.ID)
						}
						if mDangerBtn(u, p, "xfer-cancel-"+it.ID, c.tr("取消"), false).MinHeight(34).Clicked() {
							c.CancelTransfer(it.ID)
						}
					} else if it.Status == core.TransferPaused || it.Status == core.TransferFailed {
						if mPrimaryBtn(u, p, "xfer-resume-"+it.ID, c.tr("继续"), false).MinHeight(34).Clicked() {
							c.ResumeTransfer(it.ID)
						}
						if mDangerBtn(u, p, "xfer-cancel2-"+it.ID, c.tr("取消"), false).MinHeight(34).Clicked() {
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
