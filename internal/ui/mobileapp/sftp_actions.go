package mobileapp

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"mewossh/internal/core"
	mewosftp "mewossh/internal/sftp"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/storage"
	"mewossh/internal/vault"

	"github.com/egoist/mygo"
)

var errMobileTransferPaused = errors.New("mobile transfer paused")

func (c *Controller) initSessionSFTP(ctx context.Context, sess *Session, dialRes *mewossh.DialResult) {
	svc, err := mewosftp.NewSessionService(ctx, dialRes.Client)
	if err != nil {
		c.PostUI(func() {
			if c.SessionByID(sess.ID) != nil && sess.DialRes == dialRes {
				sess.SFTPError = vault.SanitizeLogText(err.Error())
			}
		})
		return
	}
	startDir := strings.TrimSpace(sess.ConnCfg.InitialDir)
	if startDir == "" {
		if wd, wdErr := svc.Getwd(); wdErr == nil && wd != "" {
			startDir = wd
		} else {
			startDir = "/"
		}
	}
	c.PostUI(func() {
		if c.closed.Load() || c.SessionByID(sess.ID) == nil || sess.DialRes != dialRes {
			_ = svc.Close()
			return
		}
		sess.SFTPSvc = svc
		sess.SFTPError = ""
		c.RefreshRemoteDir(sess, startDir)
	})
}

// RefreshRemoteDir lists a remote directory asynchronously and updates the session.
func (c *Controller) RefreshRemoteDir(sess *Session, dir string) {
	if sess == nil || sess.SFTPSvc == nil {
		return
	}
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = sess.RemoteCWD
	}
	if dir == "" {
		dir = "/"
	}
	sess.SFTPLoading = true
	sess.SFTPError = ""
	svc := sess.SFTPSvc
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 15*time.Second)
		defer cancel()
		entries, err := svc.ListRemoteDirContext(ctx, dir)
		c.PostUI(func() {
			if c.SessionByID(sess.ID) == nil || sess.SFTPSvc != svc {
				return
			}
			sess.SFTPLoading = false
			if err != nil {
				sess.SFTPError = vault.SanitizeLogText(err.Error())
				return
			}
			sess.RemoteCWD = dir
			sess.RemoteFiles = entries
			sess.SFTPError = ""
			c.RecordSFTPVisit(sess, dir)
		})
	}()
}

// NavigateRemoteParent jumps up one directory in SFTP.
func (c *Controller) NavigateRemoteParent(sess *Session) {
	if sess == nil || sess.RemoteCWD == "" || sess.RemoteCWD == "/" {
		return
	}
	parent := path.Dir(strings.TrimRight(sess.RemoteCWD, "/"))
	if parent == "" {
		parent = "/"
	}
	c.RefreshRemoteDir(sess, parent)
}

// CreateRemoteEntry creates a new file or folder in the current remote directory.
func (c *Controller) CreateRemoteEntry(sess *Session, name string, isDir bool) {
	name = strings.TrimSpace(name)
	if sess == nil || sess.SFTPSvc == nil || name == "" {
		return
	}
	if strings.ContainsAny(name, `/\`) {
		c.Notify("名称不能包含路径分隔符", true)
		return
	}
	target := path.Join(sess.RemoteCWD, name)
	svc := sess.SFTPSvc
	go func() {
		var err error
		if isDir {
			err = svc.MkdirRemote(target)
		} else {
			err = svc.CreateEmptyRemoteFile(target)
		}
		c.PostUI(func() {
			if err != nil {
				c.Notify("创建失败："+err.Error(), true)
				return
			}
			c.SFTPCreateOpen = false
			c.SFTPCreateName = ""
			c.Notify("已创建 "+name, false)
			c.RefreshRemoteDir(sess, sess.RemoteCWD)
		})
	}()
}

// RenameRemoteEntry renames a remote file or directory.
func (c *Controller) RenameRemoteEntry(sess *Session, oldPath, newName string) {
	newName = strings.TrimSpace(newName)
	if sess == nil || sess.SFTPSvc == nil || oldPath == "" || newName == "" {
		return
	}
	if strings.ContainsAny(newName, `/\`) {
		c.Notify("新名称不能包含路径分隔符", true)
		return
	}
	newPath := path.Join(path.Dir(oldPath), newName)
	svc := sess.SFTPSvc
	go func() {
		err := svc.RenameRemote(oldPath, newPath)
		c.PostUI(func() {
			if err != nil {
				c.Notify("重命名失败："+err.Error(), true)
				return
			}
			c.SFTPRenameOpen = false
			c.Notify("已重命名为 "+newName, false)
			c.RefreshRemoteDir(sess, sess.RemoteCWD)
		})
	}()
}

// ChmodRemoteEntry updates octal file permissions (e.g. 0755 or 644).
func (c *Controller) ChmodRemoteEntry(sess *Session, remotePath, octalText string) {
	if sess == nil || sess.SFTPSvc == nil || remotePath == "" {
		return
	}
	parsed, err := strconv.ParseUint(strings.TrimSpace(octalText), 8, 32)
	if err != nil || parsed > 0o7777 {
		c.Notify("权限格式无效，请输入 3 到 4 位八进制数字（如 644）", true)
		return
	}
	svc := sess.SFTPSvc
	go func() {
		err := svc.ChmodRemote(remotePath, os.FileMode(parsed))
		c.PostUI(func() {
			if err != nil {
				c.Notify("修改权限失败："+err.Error(), true)
				return
			}
			c.SFTPChmodOpen = false
			c.Notify("权限已更新", false)
			c.RefreshRemoteDir(sess, sess.RemoteCWD)
		})
	}()
}

// DeleteRemoteEntry removes a remote file or directory recursively.
func (c *Controller) DeleteRemoteEntry(sess *Session, entry mewosftp.FileEntry) {
	if sess == nil || sess.SFTPSvc == nil || entry.IsParent {
		return
	}
	svc := sess.SFTPSvc
	go func() {
		var err error
		if entry.IsDir {
			err = svc.RemoveRemoteRecursive(entry.FullPath)
		} else {
			err = svc.RemoveRemote(entry.FullPath)
		}
		c.PostUI(func() {
			if err != nil {
				c.Notify("删除失败："+err.Error(), true)
				return
			}
			c.Notify("已删除 "+entry.Name, false)
			c.RefreshRemoteDir(sess, sess.RemoteCWD)
		})
	}()
}

// OpenRemoteEditor loads a remote text file into the mobile editor sheet.
func (c *Controller) OpenRemoteEditor(sess *Session, entry mewosftp.FileEntry) {
	if sess == nil || sess.SFTPSvc == nil || entry.IsDir {
		return
	}
	c.RemoteEditor = RemoteEditorState{
		Open:       true,
		SessionID:  sess.ID,
		FileName:   entry.Name,
		RemotePath: entry.FullPath,
		Loading:    true,
	}
	svc := sess.SFTPSvc
	go func() {
		snap, err := svc.LoadRemoteTextFile(entry.FullPath)
		c.PostUI(func() {
			if c.RemoteEditor.RemotePath != entry.FullPath {
				return
			}
			c.RemoteEditor.Loading = false
			if err != nil {
				c.RemoteEditor.ErrorMsg = vault.SanitizeLogText(err.Error())
				return
			}
			c.RemoteEditor.Snapshot = snap
			c.RemoteEditor.OriginalContent = snap.Content
			c.RemoteEditor.Content = snap.Content
			c.RemoteEditor.ShowDiff = false
			c.RemoteEditor.DiscardConfirmOpen = false
			c.RemoteEditor.ErrorMsg = ""
			c.RemoteEditor.HasConflict = false
		})
	}()
}

// RequestCloseRemoteEditor guards against accidental loss of unsaved changes.
func (c *Controller) RequestCloseRemoteEditor() {
	ed := &c.RemoteEditor
	if !ed.Open {
		return
	}
	if !ed.Loading && ed.Content != ed.OriginalContent {
		ed.DiscardConfirmOpen = true
		ed.Open = true
		c.Invalidate()
		return
	}
	c.RemoteEditor = RemoteEditorState{}
	c.Invalidate()
}

// DiscardRemoteEditorChanges closes the remote editor discarding unsaved edits.
func (c *Controller) DiscardRemoteEditorChanges() {
	c.RemoteEditor = RemoteEditorState{}
	c.Invalidate()
}

// SaveRemoteEditor writes edited content back to the remote host with mtime conflict detection.
func (c *Controller) SaveRemoteEditor(forceOverwrite bool) {
	ed := c.RemoteEditor
	if !ed.Open || ed.Loading || ed.Saving {
		return
	}
	sess := c.SessionByID(ed.SessionID)
	if sess == nil || sess.SFTPSvc == nil {
		c.RemoteEditor.ErrorMsg = "SSH 会话已断开，无法保存"
		return
	}
	c.RemoteEditor.Saving = true
	c.RemoteEditor.ErrorMsg = ""
	svc := sess.SFTPSvc
	snap := ed.Snapshot
	content := ed.Content
	go func() {
		nextSnap, err := svc.SaveRemoteTextFile(snap, content, forceOverwrite)
		c.PostUI(func() {
			if c.RemoteEditor.RemotePath != ed.RemotePath || c.RemoteEditor.SessionID != ed.SessionID {
				return
			}
			c.RemoteEditor.Saving = false
			if err != nil {
				var conflict *mewosftp.TextConflictError
				if errors.As(err, &conflict) {
					c.RemoteEditor.HasConflict = true
					c.RemoteEditor.ConflictLatest = conflict.LatestContent
					c.RemoteEditor.ConflictLatestModTime = conflict.LatestModTime
					c.RemoteEditor.ErrorMsg = "远端文件已被修改，可改用远端最新或强制覆盖"
					return
				}
				c.RemoteEditor.ErrorMsg = vault.SanitizeLogText(err.Error())
				return
			}
			c.RemoteEditor.Snapshot = nextSnap
			c.RemoteEditor.OriginalContent = nextSnap.Content
			c.RemoteEditor.HasConflict = false
			c.RemoteEditor.DiscardConfirmOpen = false
			c.RemoteEditor.ConflictLatest = ""
			c.Notify("已保存 "+ed.FileName, false)
			c.RefreshRemoteDir(sess, sess.RemoteCWD)
		})
	}()
}

// PickAndUploadFiles opens Android's document picker and queues uploads into RemoteCWD.
func (c *Controller) PickAndUploadFiles(sess *Session) {
	if sess == nil || sess.SFTPSvc == nil {
		c.Notify("当前会话未就绪", true)
		return
	}
	targetDir := sess.RemoteCWD
	if targetDir == "" {
		targetDir = "/"
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Title:    "选择要上传的文件",
			Multiple: true,
		})
		if err != nil {
			c.PostUI(func() { c.Notify("打开文件选择器失败："+err.Error(), true) })
			return
		}
		if len(paths) == 0 {
			return
		}
		c.PostUI(func() {
			if c.SessionByID(sess.ID) == nil || sess.SFTPSvc == nil {
				return
			}
			for _, localPath := range paths {
				c.QueueUpload(sess, localPath, targetDir)
			}
		})
	}()
}

// PickAndUploadDirectory opens the directory picker and queues a recursive upload into RemoteCWD.
func (c *Controller) PickAndUploadDirectory(sess *Session) {
	if sess == nil || sess.SFTPSvc == nil {
		c.Notify("当前会话未就绪", true)
		return
	}
	targetDir := sess.RemoteCWD
	if targetDir == "" {
		targetDir = "/"
	}
	go func() {
		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
			Title:     c.tr("选择要上传的目录"),
			Directory: true,
		})
		if err != nil {
			c.PostUI(func() { c.Notify("打开目录选择器失败："+err.Error(), true) })
			return
		}
		if len(paths) == 0 {
			return
		}
		c.PostUI(func() {
			if c.SessionByID(sess.ID) == nil || sess.SFTPSvc == nil {
				return
			}
			for _, localDir := range paths {
				c.QueueUpload(sess, localDir, targetDir)
			}
		})
	}()
}

// QueueUpload adds a local file or directory upload to the mobile transfer queue.
func (c *Controller) QueueUpload(sess *Session, localPath, remoteDir string) {
	if sess == nil || sess.SFTPSvc == nil || localPath == "" {
		return
	}
	base := filepath.Base(localPath)
	remotePath := path.Join(remoteDir, base)
	task := &TransferTask{
		Item: core.TransferItem{
			ID:         storage.NewID("xfer"),
			SessionID:  sess.ID,
			HostName:   sess.Title,
			Direction:  "upload",
			LocalPath:  localPath,
			RemotePath: remotePath,
			Status:     core.TransferQueued,
		},
	}
	c.TransfersMu.Lock()
	c.Transfers = append([]*TransferTask{task}, c.Transfers...)
	c.TransfersMu.Unlock()
	c.Notify("已加入上传队列："+base, false)
	go func() {
		info, err := os.Stat(localPath)
		if err != nil {
			c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
				it.Status = core.TransferFailed
				it.ErrorMsg = "无法读取本地文件：" + vault.SanitizeLogText(err.Error())
			})
			return
		}
		c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
			it.IsDir = info.IsDir()
			it.TotalBytes = info.Size()
		})
		c.PostUI(func() {
			if c.SessionByID(sess.ID) != nil && sess.SFTPSvc != nil {
				c.runTransferTask(sess, task, false)
			}
		})
	}()
}

// safeLocalDownloadPath validates remote file names to prevent directory traversal
// outside c.DataDir/downloads.
func safeLocalDownloadPath(dlDir, name string) (string, error) {
	if !mewosftp.LocalEntryName(name) {
		return "", errors.New("远端文件名包含非法路径字符")
	}
	absDir, err := filepath.Abs(dlDir)
	if err != nil {
		return "", err
	}
	dest, err := filepath.Abs(filepath.Join(absDir, name))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(absDir, dest)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return "", errors.New("下载目标路径超出安全目录")
	}
	return dest, nil
}

// QueueDownload downloads a remote file or directory and offers Android SaveCopy on completion.
func (c *Controller) QueueDownload(sess *Session, entry mewosftp.FileEntry) {
	if sess == nil || sess.SFTPSvc == nil || entry.IsParent {
		return
	}
	dlDir := filepath.Join(c.DataDir, "downloads")
	localDest, err := safeLocalDownloadPath(dlDir, entry.Name)
	if err != nil {
		c.Notify("拒绝下载不安全文件名："+err.Error(), true)
		return
	}
	task := &TransferTask{
		Item: core.TransferItem{
			ID:         storage.NewID("xfer"),
			SessionID:  sess.ID,
			HostName:   sess.Title,
			Direction:  "download",
			IsDir:      entry.IsDir,
			LocalPath:  localDest,
			RemotePath: entry.FullPath,
			TotalBytes: entry.SizeBytes,
			Status:     core.TransferQueued,
		},
	}
	c.TransfersMu.Lock()
	c.Transfers = append([]*TransferTask{task}, c.Transfers...)
	c.TransfersMu.Unlock()
	c.Notify("开始下载："+entry.Name, false)
	go func() {
		if mkErr := os.MkdirAll(dlDir, 0o700); mkErr != nil {
			c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
				it.Status = core.TransferFailed
				it.ErrorMsg = vault.SanitizeLogText(mkErr.Error())
			})
			return
		}
		c.PostUI(func() {
			if c.SessionByID(sess.ID) != nil && sess.SFTPSvc != nil {
				c.runTransferTask(sess, task, !entry.IsDir)
			}
		})
	}()
}

func (c *Controller) runTransferTask(sess *Session, task *TransferTask, offerSaveCopy bool) {
	svc := sess.SFTPSvc
	if svc == nil {
		c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
			it.Status = core.TransferFailed
			it.ErrorMsg = "SFTP 通道未连接"
		})
		return
	}
	tCtx, cancel := context.WithCancelCause(c.ctx)
	c.TransfersMu.Lock()
	task.cancel = cancel
	task.Item.Status = core.TransferRunning
	task.Item.Paused = false
	task.Item.ErrorMsg = ""
	c.TransfersMu.Unlock()
	c.Invalidate()

	go func() {
		defer cancel(nil)
		defer func() {
			c.TransfersMu.Lock()
			if task.cancel != nil {
				task.cancel = nil
			}
			c.TransfersMu.Unlock()
		}()
		var lastBytes int64
		lastAt := time.Now()
		onProgress := func(done, total int64) {
			now := time.Now()
			dt := now.Sub(lastAt).Seconds()
			var bps int64
			if dt >= 0.25 {
				bps = int64(float64(done-lastBytes) / dt)
				lastBytes, lastAt = done, now
			}
			c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
				it.DoneBytes = done
				if total > 0 {
					it.TotalBytes = total
				}
				if bps > 0 {
					it.SpeedBps = bps
				}
			})
		}

		var err error
		var resumed bool
		opts := mewosftp.TransferOptions{Resume: true, KeepPartOnCancel: true}
		resolver := func(rCtx context.Context, p mewosftp.ConflictPrompt) (mewosftp.ConflictAction, bool, error) {
			return c.askConflictAction(rCtx, p)
		}

		if task.Item.Direction == "upload" {
			if task.Item.IsDir {
				var tp mewosftp.TreeProgress
				tp, err = svc.UploadTree(tCtx, task.Item.LocalPath, task.Item.RemotePath, opts, resolver, func(p mewosftp.TreeProgress) {
					c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
						it.DoneBytes = p.DoneBytes
						it.TotalBytes = p.TotalBytes
						it.DoneFiles = p.DoneFiles
						it.TotalFiles = p.TotalFiles
						it.CurrentFile = p.CurrentFile
						it.Resumed = p.ResumedAny
					})
				})
				resumed = tp.ResumedAny
			} else {
				resumed, err = svc.UploadFileOpts(tCtx, task.Item.LocalPath, task.Item.RemotePath, opts, onProgress)
			}
		} else {
			if task.Item.IsDir {
				var tp mewosftp.TreeProgress
				tp, err = svc.DownloadTree(tCtx, task.Item.RemotePath, task.Item.LocalPath, opts, resolver, func(p mewosftp.TreeProgress) {
					c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
						it.DoneBytes = p.DoneBytes
						it.TotalBytes = p.TotalBytes
						it.DoneFiles = p.DoneFiles
						it.TotalFiles = p.TotalFiles
						it.CurrentFile = p.CurrentFile
						it.Resumed = p.ResumedAny
					})
				})
				resumed = tp.ResumedAny
			} else {
				resumed, err = svc.DownloadFileOpts(tCtx, task.Item.RemotePath, task.Item.LocalPath, opts, onProgress)
			}
		}

		cause := context.Cause(tCtx)
		if errors.Is(cause, errMobileTransferPaused) {
			c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
				it.Status = core.TransferPaused
				it.Paused = true
				it.SpeedBps = 0
			})
			return
		}
		if errors.Is(err, context.Canceled) || errors.Is(cause, context.Canceled) {
			if task.Item.Direction == "download" && !task.Item.IsDir {
				_ = os.Remove(task.Item.LocalPath + ".mewopart")
			}
			c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
				it.Status = core.TransferCanceled
				it.Paused = false
				it.SpeedBps = 0
			})
			return
		}
		if err != nil {
			clean := vault.SanitizeLogText(err.Error())
			c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
				it.Status = core.TransferFailed
				it.ErrorMsg = clean
				it.SpeedBps = 0
			})
			c.PostUI(func() { c.Notify("传输失败："+clean, true) })
			return
		}

		c.updateTransfer(task.Item.ID, func(it *core.TransferItem) {
			it.Status = core.TransferDone
			it.DoneBytes = it.TotalBytes
			it.Resumed = resumed
			it.SpeedBps = 0
		})
		if task.Item.Direction == "upload" {
			c.PostUI(func() {
				c.Notify("上传完成："+path.Base(task.Item.RemotePath), false)
				c.RefreshRemoteDir(sess, sess.RemoteCWD)
			})
			return
		}
		if offerSaveCopy {
			_, _ = mygo.Dialog.SaveCopy(task.Item.LocalPath, filepath.Base(task.Item.LocalPath))
		}
		c.PostUI(func() {
			c.Notify("下载完成："+filepath.Base(task.Item.LocalPath), false)
		})
	}()
}

func (c *Controller) updateTransfer(id string, mutate func(*core.TransferItem)) {
	c.TransfersMu.Lock()
	for _, tr := range c.Transfers {
		if tr.Item.ID == id {
			mutate(&tr.Item)
			break
		}
	}
	c.TransfersMu.Unlock()
	c.PostUI(func() {})
}

// PauseTransfer pauses a running transfer (preserving .mewopart for resume).
func (c *Controller) PauseTransfer(id string) {
	c.TransfersMu.Lock()
	for _, tr := range c.Transfers {
		if tr.Item.ID == id && tr.cancel != nil && tr.Item.Status == core.TransferRunning {
			tr.cancel(errMobileTransferPaused)
			break
		}
	}
	c.TransfersMu.Unlock()
}

// CancelTransfer cancels a queued, running, paused, or failed transfer.
func (c *Controller) CancelTransfer(id string) {
	var cleanLocalPart string
	c.TransfersMu.Lock()
	for _, tr := range c.Transfers {
		if tr.Item.ID == id {
			if tr.cancel != nil && tr.Item.Status == core.TransferRunning {
				tr.cancel(context.Canceled)
			} else {
				tr.cancel = nil
				tr.Item.Status = core.TransferCanceled
				tr.Item.Paused = false
				tr.Item.SpeedBps = 0
				if tr.Item.Direction == "download" && !tr.Item.IsDir && tr.Item.LocalPath != "" {
					cleanLocalPart = tr.Item.LocalPath + ".mewopart"
				}
			}
			break
		}
	}
	c.TransfersMu.Unlock()
	if cleanLocalPart != "" {
		go func(p string) { _ = os.Remove(p) }(cleanLocalPart)
	}
	c.Invalidate()
}

// ResumeTransfer retries or resumes a paused/failed transfer.
func (c *Controller) ResumeTransfer(id string) {
	var target *TransferTask
	c.TransfersMu.Lock()
	for _, tr := range c.Transfers {
		if tr.Item.ID == id {
			target = tr
			break
		}
	}
	c.TransfersMu.Unlock()
	if target == nil {
		return
	}
	sess := c.SessionByID(target.Item.SessionID)
	if sess == nil || sess.SFTPSvc == nil {
		c.Notify("对应 SSH 会话已断开，无法续传", true)
		return
	}
	c.runTransferTask(sess, target, target.Item.Direction == "download" && !target.Item.IsDir)
}

// ClearFinishedTransfers removes completed/canceled items from the transfer queue.
func (c *Controller) ClearFinishedTransfers() {
	c.TransfersMu.Lock()
	kept := c.Transfers[:0]
	for _, tr := range c.Transfers {
		if tr.Item.Status == core.TransferRunning || tr.Item.Status == core.TransferQueued || tr.Item.Status == core.TransferPaused {
			kept = append(kept, tr)
		}
	}
	c.Transfers = kept
	c.TransfersMu.Unlock()
	c.Invalidate()
}

// TransferSnapshot returns a safe copy of current transfers and count of active items.
func (c *Controller) TransferSnapshot() (items []core.TransferItem, activeCount int) {
	c.TransfersMu.Lock()
	defer c.TransfersMu.Unlock()
	items = make([]core.TransferItem, 0, len(c.Transfers))
	for _, tr := range c.Transfers {
		items = append(items, tr.Item)
		if tr.Item.Status == core.TransferRunning || tr.Item.Status == core.TransferQueued {
			activeCount++
		}
	}
	return items, activeCount
}

func (c *Controller) askConflictAction(ctx context.Context, prompt mewosftp.ConflictPrompt) (mewosftp.ConflictAction, bool, error) {
	switch c.Prefs.SFTPDefaultConflict {
	case "overwrite":
		return mewosftp.ConflictOverwrite, true, nil
	case "skip":
		return mewosftp.ConflictSkip, true, nil
	}
	ch := make(chan conflictPromptReply, 1)
	item := &PendingConflictPrompt{Prompt: prompt, ReplyCh: ch}
	c.PostUI(func() {
		if c.PendingConflict == nil {
			c.PendingConflict = item
			c.conflictSheetOpen = true
		} else {
			c.conflictQueue = append(c.conflictQueue, item)
		}
	})
	select {
	case rep := <-ch:
		return rep.action, rep.applyAll, nil
	case <-ctx.Done():
		c.PostUI(func() {
			if c.PendingConflict == item {
				c.advanceConflictQueue()
			} else {
				c.conflictQueue = slices.DeleteFunc(c.conflictQueue, func(p *PendingConflictPrompt) bool { return p == item })
			}
		})
		return mewosftp.ConflictAbort, false, ctx.Err()
	}
}

func (c *Controller) advanceConflictQueue() {
	if len(c.conflictQueue) > 0 {
		c.PendingConflict = c.conflictQueue[0]
		c.conflictQueue = c.conflictQueue[1:]
		c.conflictSheetOpen = true
		return
	}
	c.PendingConflict = nil
	c.conflictSheetOpen = false
}

// ResolveConflictPrompt submits the user's file conflict resolution choice.
func (c *Controller) ResolveConflictPrompt(action mewosftp.ConflictAction) {
	p := c.PendingConflict
	if p == nil {
		return
	}
	applyAll := p.ApplyToAll
	c.advanceConflictQueue()
	select {
	case p.ReplyCh <- conflictPromptReply{action: action, applyAll: applyAll}:
	default:
	}
}
