package mobileapp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"mewossh"
	"mewossh/internal/mobileupdate"
	"mewossh/internal/vault"

	"github.com/egoist/mygo"
)

const (
	mobileUpdateLastCheckKey = "mewossh.mobile.update_last_check"
	autoCheckThrottle        = 6 * time.Hour
	fallbackDownloadPageURL  = "https://ssh.mewoo.us/#download"
	aboutWebsiteURL          = "https://ssh.mewoo.us"
	aboutGitHubURL           = "https://github.com/znc15/MewoSSH"
)

// UpdatePhase tracks the lifecycle of native Android in-app updates.
type UpdatePhase uint8

const (
	UpdateIdle UpdatePhase = iota
	UpdateChecking
	UpdateUpToDate
	UpdateAvailable
	UpdateDownloading
	UpdateVerifying
	UpdateReady
	UpdateNeedPermission
	UpdateFailed
)

// UpdateUIState holds reactive UI state for Android update checks, downloads,
// signature verification, and installer handoff.
type UpdateUIState struct {
	Phase          UpdatePhase
	LatestVersion  string
	ReleaseNotes   string
	ReleaseDate    string
	DownloadURL    string
	DownloadSize   int64
	Signature      string
	DownloadedPath string
	Downloaded     int64
	Total          int64
	StatusText     string
	ErrorText      string
	LastCheckAt    time.Time
	SheetOpen      bool
	NotesExpanded  bool
}

func resolveUpdateCacheDir(dataDir string) string {
	if runtime.GOOS == "android" {
		if dir, err := mygo.App.Path(mygo.PathCache); err == nil && strings.TrimSpace(dir) != "" {
			return filepath.Join(dir, "updates")
		}
	}
	return filepath.Join(dataDir, "updates")
}

// SetAppVersion sets the fallback application version reported when
// mygo.App.Version() is empty (for example in development or tests).
func (c *Controller) SetAppVersion(v string) {
	c.appVersion = strings.TrimPrefix(strings.TrimSpace(v), "v")
}

// CurrentVersion returns the running app version without leading "v".
func (c *Controller) CurrentVersion() string {
	if v := strings.TrimPrefix(strings.TrimSpace(mygo.App.Version()), "v"); v != "" {
		return v
	}
	return strings.TrimPrefix(strings.TrimSpace(c.appVersion), "v")
}

// HasPendingUpdate reports whether a newer update is waiting for user action.
func (c *Controller) HasPendingUpdate() bool {
	switch c.UpdateState.Phase {
	case UpdateAvailable, UpdateReady, UpdateNeedPermission:
		return true
	default:
		return false
	}
}

// IsUpdateBusy reports whether a check, download, or verification is active.
func (c *Controller) IsUpdateBusy() bool {
	switch c.UpdateState.Phase {
	case UpdateChecking, UpdateDownloading, UpdateVerifying:
		return true
	default:
		return false
	}
}

// EffectiveReleaseNotes returns the version badge and release notes to display,
// preferring incoming update notes when a newer release is available.
func (c *Controller) EffectiveReleaseNotes() (badge, body string, isIncoming bool) {
	st := c.UpdateState
	cur := c.CurrentVersion()
	incoming := strings.TrimPrefix(strings.TrimSpace(st.LatestVersion), "v")
	if incoming != "" && (c.HasPendingUpdate() || st.Phase == UpdateDownloading || st.Phase == UpdateVerifying || mobileupdate.CompareVersion(incoming, cur) > 0) {
		badge = "v" + incoming
		body = strings.TrimSpace(st.ReleaseNotes)
		if body == "" {
			body = c.tr("本次更新暂未附带更新说明。")
		}
		return badge, body, true
	}
	if cur != "" {
		badge = "v" + cur
	}
	body = mewossh.ReleaseNotesFor(cur)
	if body == "" {
		body = c.tr("暂无当前版本更新说明")
	}
	return badge, body, false
}

func (c *Controller) loadUpdateState(ctx context.Context) {
	if c.Store == nil {
		return
	}
	var lastMS int64
	if found, err := c.Store.GetPreference(ctx, mobileUpdateLastCheckKey, &lastMS); err == nil && found && lastMS > 0 {
		c.UpdateState.LastCheckAt = time.UnixMilli(lastMS)
	}
}

func (c *Controller) saveUpdateLastCheck(ts time.Time) {
	c.UpdateState.LastCheckAt = ts
	if c.Store == nil {
		return
	}
	ms := ts.UnixMilli()
	go func() {
		if c.closed.Load() {
			return
		}
		saveCtx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
		defer cancel()
		_ = c.Store.SetPreference(saveCtx, mobileUpdateLastCheckKey, ms)
	}()
}

func (c *Controller) cancelUpdateOp() {
	if c.updateCancel != nil {
		c.updateCancel()
		c.updateCancel = nil
	}
}

func (c *Controller) beginUpdateOp() (epoch uint64, ctx context.Context, cancel context.CancelFunc) {
	c.cancelUpdateOp()
	c.updateEpoch++
	epoch = c.updateEpoch
	ctx, cancel = context.WithCancel(c.ctx)
	c.updateCancel = cancel
	return epoch, ctx, cancel
}

// onVaultLockedUpdate cancels any in-flight update task and dismisses the
// update sheet whenever the vault or biometric lock screen engages.
func (c *Controller) onVaultLockedUpdate() {
	c.cancelUpdateOp()
	c.updateEpoch++
	c.UpdateState.SheetOpen = false
	switch c.UpdateState.Phase {
	case UpdateChecking, UpdateDownloading, UpdateVerifying:
		c.UpdateState.Downloaded = 0
		c.UpdateState.ErrorText = ""
		if c.UpdateState.LatestVersion != "" {
			c.UpdateState.Phase = UpdateAvailable
			c.UpdateState.StatusText = "发现新版本 v" + c.UpdateState.LatestVersion
		} else {
			c.UpdateState.Phase = UpdateIdle
			c.UpdateState.StatusText = ""
		}
	}
}

// onVaultUnlocked resumes deferred permission-gated installs and triggers
// throttled automatic update checks once the lock overlay clears.
func (c *Controller) onVaultUnlocked() {
	if c.IsLockScreenVisible() {
		return
	}
	c.reconcileAutoSyncWatcher()
	if c.UpdateState.Phase == UpdateNeedPermission {
		c.resumePendingInstallPermissionAsync()
	}
	c.AutoCheckUpdatesAsync()
}

func (c *Controller) updateClient() *mobileupdate.Client {
	if c.UpdateClient != nil {
		return c.UpdateClient
	}
	return mobileupdate.NewClient()
}

func (c *Controller) apkInstaller() mobileupdate.APKInstaller {
	if c.APKInstaller != nil {
		return c.APKInstaller
	}
	return mobileupdate.NativeAPKInstaller{}
}

func (c *Controller) updateDestDir() string {
	if strings.TrimSpace(c.updateCacheDir) != "" {
		return c.updateCacheDir
	}
	return resolveUpdateCacheDir(c.DataDir)
}

// AutoCheckUpdatesAsync performs a throttled, silent background check when
// automatic updates are enabled and the app is unlocked.
func (c *Controller) AutoCheckUpdatesAsync() {
	if !c.Prefs.AutoCheckUpdates || c.IsLockScreenVisible() || c.IsUpdateBusy() || c.HasPendingUpdate() {
		return
	}
	if !c.UpdateState.LastCheckAt.IsZero() && time.Since(c.UpdateState.LastCheckAt) < autoCheckThrottle {
		return
	}
	c.checkForUpdatesAsync(false)
}

// CheckForUpdatesAsync immediately checks the signed update feed and surfaces
// clear user-visible status and toast feedback.
func (c *Controller) CheckForUpdatesAsync() {
	if c.IsUpdateBusy() || c.IsLockScreenVisible() {
		return
	}
	c.checkForUpdatesAsync(true)
}

func (c *Controller) checkForUpdatesAsync(manual bool) {
	prevPhase := c.UpdateState.Phase
	prevStatus := c.UpdateState.StatusText
	client := c.updateClient()
	curVer := c.CurrentVersion()

	epoch, opCtx, opCancel := c.beginUpdateOp()
	c.UpdateState.Phase = UpdateChecking
	if manual {
		c.UpdateState.StatusText = "正在检查更新"
		c.UpdateState.ErrorText = ""
	}
	c.Invalidate()

	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()

		reqCtx, reqCancel := context.WithTimeout(opCtx, 20*time.Second)
		res, err := client.Check(reqCtx, curVer)
		reqCancel()
		if opCtx.Err() != nil {
			return
		}

		now := time.Now()
		posted = c.postUI(func() {
			canceled := opCtx.Err() != nil
			opCancel()
			if canceled || c.updateEpoch != epoch || c.IsLockScreenVisible() {
				return
			}
			c.updateCancel = nil

			if err != nil {
				if !manual {
					if prevPhase == UpdateChecking {
						c.UpdateState.Phase = UpdateIdle
					} else {
						c.UpdateState.Phase = prevPhase
					}
					c.UpdateState.StatusText = prevStatus
					return
				}
				c.UpdateState.Phase = UpdateFailed
				if errors.Is(err, mobileupdate.ErrFeedNotFound) {
					c.UpdateState.StatusText = "暂未发布更新"
					c.UpdateState.ErrorText = "当前版本渠道暂未发布更新清单，请稍后再试"
					c.Notify("当前渠道暂未发布更新清单", true)
					return
				}
				if errors.Is(err, context.DeadlineExceeded) {
					c.UpdateState.StatusText = "检查失败"
					c.UpdateState.ErrorText = "连接更新服务超时，请稍后重试"
				} else {
					c.UpdateState.StatusText = "检查失败"
					c.UpdateState.ErrorText = vault.SanitizeLogText(err.Error())
				}
				c.Notify("检查更新失败："+c.UpdateState.ErrorText, true)
				return
			}

			c.saveUpdateLastCheck(now)
			if res != nil && res.Available {
				ver := strings.TrimPrefix(strings.TrimSpace(res.Manifest.Version), "v")
				if c.UpdateState.LatestVersion != ver {
					c.UpdateState.DownloadedPath = ""
				}
				c.UpdateState.Phase = UpdateAvailable
				c.UpdateState.LatestVersion = ver
				c.UpdateState.ReleaseNotes = res.Manifest.Notes
				c.UpdateState.ReleaseDate = res.Manifest.Date
				c.UpdateState.DownloadURL = res.Manifest.URL
				c.UpdateState.DownloadSize = res.Manifest.Size
				c.UpdateState.Signature = res.Manifest.Signature
				c.UpdateState.Downloaded = 0
				c.UpdateState.Total = res.Manifest.Size
				c.UpdateState.StatusText = "发现新版本 v" + ver
				c.UpdateState.ErrorText = ""
				c.Notify("发现新版本 v"+ver, false)
				if manual {
					c.UpdateState.SheetOpen = true
				}
				return
			}

			c.UpdateState.Phase = UpdateUpToDate
			c.UpdateState.LatestVersion = ""
			c.UpdateState.ReleaseNotes = ""
			c.UpdateState.ReleaseDate = ""
			c.UpdateState.DownloadURL = ""
			c.UpdateState.DownloadSize = 0
			c.UpdateState.Signature = ""
			c.UpdateState.Downloaded = 0
			c.UpdateState.Total = 0
			c.UpdateState.DownloadedPath = ""
			c.UpdateState.StatusText = "已是最新版本"
			c.UpdateState.ErrorText = ""
			if manual {
				c.Notify("已是最新版本", false)
			}
		})
	}()
}

// DownloadAndInstallUpdateAsync downloads the pending APK into cache, verifies
// its Ed25519 signature, and hands it off to the native Android installer.
func (c *Controller) DownloadAndInstallUpdateAsync() {
	if c.IsUpdateBusy() || c.IsLockScreenVisible() {
		return
	}
	st := &c.UpdateState
	if st.DownloadURL == "" || st.Signature == "" || st.LatestVersion == "" {
		c.CheckForUpdatesAsync()
		return
	}

	manifest := mobileupdate.Manifest{
		Version:   st.LatestVersion,
		Notes:     st.ReleaseNotes,
		Date:      st.ReleaseDate,
		URL:       st.DownloadURL,
		Size:      st.DownloadSize,
		Signature: st.Signature,
	}
	client := c.updateClient()
	destDir := c.updateDestDir()

	epoch, opCtx, opCancel := c.beginUpdateOp()
	st.Phase = UpdateDownloading
	st.Downloaded = 0
	st.Total = manifest.Size
	st.DownloadedPath = ""
	st.StatusText = "正在下载安装包"
	st.ErrorText = ""
	c.Invalidate()

	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()

		var lastEmit time.Time
		var lastBytes int64
		var path string
		var err error
		func() {
			c.updateFileMu.Lock()
			defer c.updateFileMu.Unlock()
			if opCtx.Err() != nil {
				return
			}
			path, err = client.DownloadAndVerify(opCtx, manifest, destDir, func(downloaded, total int64) {
				now := time.Now()
				done := total > 0 && downloaded >= total
				if !done && !lastEmit.IsZero() && now.Sub(lastEmit) < 150*time.Millisecond && downloaded-lastBytes < 256*1024 {
					return
				}
				lastEmit = now
				lastBytes = downloaded
				d, tot := downloaded, total
				c.postUI(func() {
					if c.updateEpoch != epoch || c.UpdateState.Phase != UpdateDownloading || c.IsLockScreenVisible() {
						return
					}
					c.UpdateState.Downloaded = d
					c.UpdateState.Total = tot
					c.Invalidate()
				})
			})
		}()
		if opCtx.Err() != nil {
			return
		}

		posted = c.postUI(func() {
			canceled := opCtx.Err() != nil
			opCancel()
			if canceled || c.updateEpoch != epoch || c.IsLockScreenVisible() {
				return
			}
			c.updateCancel = nil
			if err != nil {
				c.UpdateState.Phase = UpdateFailed
				c.UpdateState.StatusText = "下载失败"
				if errors.Is(err, mobileupdate.ErrDownloadStalled) {
					c.UpdateState.ErrorText = "下载长时间无响应，请检查网络后重试"
				} else {
					c.UpdateState.ErrorText = vault.SanitizeLogText(err.Error())
				}
				c.Notify("更新下载失败："+c.UpdateState.ErrorText, true)
				return
			}
			c.UpdateState.DownloadedPath = path
			if manifest.Size > 0 {
				c.UpdateState.Downloaded = manifest.Size
				c.UpdateState.Total = manifest.Size
			}
			c.UpdateState.Phase = UpdateReady
			c.UpdateState.StatusText = "安装包就绪"
			c.UpdateState.ErrorText = ""
			c.InstallDownloadedUpdateAsync()
		})
	}()
}

// CancelUpdateDownload aborts an active APK download and returns to available state.
func (c *Controller) CancelUpdateDownload() {
	if c.UpdateState.Phase != UpdateDownloading && c.UpdateState.Phase != UpdateChecking {
		return
	}
	c.cancelUpdateOp()
	c.updateEpoch++
	if c.UpdateState.LatestVersion != "" {
		c.UpdateState.Phase = UpdateAvailable
		c.UpdateState.StatusText = "发现新版本 v" + c.UpdateState.LatestVersion
	} else {
		c.UpdateState.Phase = UpdateIdle
		c.UpdateState.StatusText = ""
	}
	c.UpdateState.Downloaded = 0
	c.UpdateState.ErrorText = ""
	c.Notify("已取消下载", false)
}

// InstallDownloadedUpdateAsync re-verifies the cached APK Ed25519 signature
// and triggers the native Android package installer.
func (c *Controller) InstallDownloadedUpdateAsync() {
	if c.IsUpdateBusy() || c.IsLockScreenVisible() {
		return
	}
	st := &c.UpdateState
	if strings.TrimSpace(st.DownloadedPath) == "" {
		if st.LatestVersion != "" {
			st.Phase = UpdateAvailable
		} else {
			st.Phase = UpdateFailed
		}
		st.ErrorText = "本地安装包不存在，请重新下载"
		c.Notify(st.ErrorText, true)
		return
	}

	path := st.DownloadedPath
	sig := st.Signature
	expectedSize := st.DownloadSize
	pubKey := mobileupdate.DefaultPublicKey
	if c.UpdateClient != nil && strings.TrimSpace(c.UpdateClient.PublicKey) != "" {
		pubKey = c.UpdateClient.PublicKey
	}
	installer := c.apkInstaller()

	epoch, opCtx, opCancel := c.beginUpdateOp()
	st.Phase = UpdateVerifying
	st.StatusText = "正在校验签名"
	st.ErrorText = ""
	c.Invalidate()

	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()

		var verifyErr error
		func() {
			c.updateFileMu.Lock()
			defer c.updateFileMu.Unlock()
			if opCtx.Err() != nil {
				return
			}
			verifyErr = mobileupdate.VerifyAPKFile(path, pubKey, sig, expectedSize)
			if verifyErr != nil {
				_ = os.Remove(path)
			}
		}()
		if opCtx.Err() != nil {
			return
		}
		if verifyErr != nil {
			posted = c.postUI(func() {
				canceled := opCtx.Err() != nil
				opCancel()
				if canceled || c.updateEpoch != epoch || c.IsLockScreenVisible() {
					return
				}
				c.updateCancel = nil
				c.UpdateState.DownloadedPath = ""
				if c.UpdateState.LatestVersion != "" {
					c.UpdateState.Phase = UpdateAvailable
				} else {
					c.UpdateState.Phase = UpdateFailed
				}
				c.UpdateState.StatusText = "校验失败"
				c.UpdateState.ErrorText = "本地安装包校验失败，请重新下载"
				c.Notify(c.UpdateState.ErrorText, true)
			})
			return
		}

		instCtx, instCancel := context.WithTimeout(opCtx, 15*time.Second)
		instErr := installer.InstallAPK(instCtx, path)
		instCancel()
		if opCtx.Err() != nil {
			return
		}

		posted = c.postUI(func() {
			canceled := opCtx.Err() != nil
			opCancel()
			if canceled || c.updateEpoch != epoch || c.IsLockScreenVisible() {
				return
			}
			c.updateCancel = nil
			if errors.Is(instErr, mobileupdate.ErrInstallPermissionRequired) {
				c.UpdateState.Phase = UpdateNeedPermission
				c.UpdateState.StatusText = "等待安装权限"
				c.UpdateState.ErrorText = "请在系统设置中允许安装未知应用，返回后自动继续或点击继续安装"
				c.Notify("请在系统设置中允许安装未知应用", false)
				return
			}
			if instErr != nil {
				c.UpdateState.Phase = UpdateFailed
				c.UpdateState.StatusText = "安装调起失败"
				c.UpdateState.ErrorText = vault.SanitizeLogText(instErr.Error())
				c.Notify("无法调起系统安装程序："+c.UpdateState.ErrorText, true)
				return
			}
			c.UpdateState.Phase = UpdateReady
			c.UpdateState.StatusText = "已调起系统安装程序"
			c.UpdateState.ErrorText = ""
			c.Notify("已调起系统安装程序", false)
		})
	}()
}

func (c *Controller) resumePendingInstallPermissionAsync() {
	if c.UpdateState.Phase != UpdateNeedPermission || c.IsLockScreenVisible() || strings.TrimSpace(c.UpdateState.DownloadedPath) == "" {
		return
	}
	epoch := c.updateEpoch
	installer := c.apkInstaller()
	opCtx, opCancel := context.WithTimeout(c.ctx, 5*time.Second)

	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()

		allowed, err := installer.CanInstall(opCtx)
		if opCtx.Err() != nil {
			return
		}
		posted = c.postUI(func() {
			canceled := opCtx.Err() != nil
			opCancel()
			if canceled || c.updateEpoch != epoch || c.IsLockScreenVisible() {
				return
			}
			if err == nil && allowed && c.UpdateState.Phase == UpdateNeedPermission {
				c.InstallDownloadedUpdateAsync()
			}
		})
	}()
}

func (c *Controller) trustedFeedHost() string {
	base := mobileupdate.DefaultFeedBaseURL
	if c.UpdateClient != nil && strings.TrimSpace(c.UpdateClient.FeedBaseURL) != "" {
		base = c.UpdateClient.FeedBaseURL
	}
	if u, err := url.Parse(strings.TrimSpace(base)); err == nil && u.Hostname() != "" {
		return u.Hostname()
	}
	return "ssh.mewoo.us"
}

// OpenUpdateDownloadInBrowser opens the APK URL directly only when it is a
// valid HTTPS URL on the trusted feed host; otherwise opens the official
// download page.
func (c *Controller) OpenUpdateDownloadInBrowser() {
	target := fallbackDownloadPageURL
	if raw := strings.TrimSpace(c.UpdateState.DownloadURL); raw != "" && mobileupdate.ValidateHTTPSURL(raw) == nil {
		if u, err := url.Parse(raw); err == nil && strings.EqualFold(u.Hostname(), c.trustedFeedHost()) {
			target = raw
		}
	}
	c.OpenExternalURL(target)
}

// OpenExternalURL safely opens a strictly validated HTTPS URL off the UI thread.
func (c *Controller) OpenExternalURL(rawURL string) {
	target := strings.TrimSpace(rawURL)
	if err := mobileupdate.ValidateHTTPSURL(target); err != nil {
		c.Notify("无效的外部链接", true)
		return
	}
	open := c.authBrowser()
	go func() {
		if err := open(target); err != nil {
			msg := fmt.Sprintf("无法打开链接：%s", vault.SanitizeLogText(err.Error()))
			c.PostUI(func() {
				c.Notify(msg, true)
			})
		}
	}()
}

func updateDownloadPercent(downloaded, total int64) int {
	if total <= 0 || downloaded <= 0 {
		return 0
	}
	if downloaded >= total {
		return 100
	}
	return int((downloaded * 100) / total)
}
