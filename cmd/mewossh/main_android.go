//go:build android

package main

import (
	"context"
	"log"
	"os"
	"path/filepath"
	"time"

	"mewossh/assets"
	"mewossh/internal/ui/mobileapp"
	"mewossh/internal/ui/mobileapp/termweb"

	"github.com/egoist/mygo"
	_ "github.com/egoist/mygo/locales/zh-Hans"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/mobile"
)

func init() {
	// Android 14+ stores updated system root CAs under the Conscrypt APEX mount,
	// which Go's default android certDirectories list does not include yet.
	if os.Getenv("SSL_CERT_DIR") == "" {
		if info, err := os.Stat("/apex/com.android.conscrypt/cacerts"); err == nil && info.IsDir() {
			_ = os.Setenv("SSL_CERT_DIR", "/apex/com.android.conscrypt/cacerts:/system/etc/security/cacerts:/data/misc/keychain/certs-added")
		}
	}
}

func resolveAndroidDataDir() string {
	if dir, err := mygo.App.Path(mygo.PathUserData); err == nil && dir != "" {
		return dir
	}
	if dir, err := os.UserConfigDir(); err == nil && dir != "" {
		return filepath.Join(dir, "MewoSSH")
	}
	return filepath.Join(os.TempDir(), "mewossh")
}

func main() {
	assets.RegisterDesktopFonts()
	mobile.SetLook(mobile.Material)

	termReg := termweb.NewRegistry()
	mygo.BindAs("MobileTerm", termReg.RPC())
	mygo.SetFrontend(termweb.FS())

	var ctrl *mobileapp.Controller
	var startupErr error

	mygo.App.WhenReady(func() {
		ctx := context.Background()
		dataDir := resolveAndroidDataDir()
		ctrl, startupErr = mobileapp.NewController(ctx, dataDir, termReg)
		if startupErr != nil {
			log.Printf("mewossh android startup failed: %v", startupErr)
			win := mygo.NewWindow(mygo.WindowOptions{
				Title: "MewoSSH",
				Content: ui.View(func(c *ui.Context) {
					ui.Column(c).Fill().Padding(24).Gap(12).Justify(ui.Center).Children(func() {
						ui.Text(c, "MewoSSH 启动失败").FontSize(16).FontWeight(600)
						ui.Text(c, startupErr.Error()).FontSize(14)
					})
				}),
			})
			_ = win
			return
		}

		ctrl.SetAppVersion(appVersion)

		refreshTheme := func() {
			ctrl.SetSystemDark(mygo.Theme.IsDark())
		}
		refreshTheme()
		ctrl.ThemeWipe = mobileapp.MobileThemeWipeState{}
		ctrl.Splash.Start(false)
		stopTheme := mygo.Theme.OnUpdated(refreshTheme)

		win := mygo.NewWindow(mygo.WindowOptions{
			Title:           "MewoSSH",
			BackgroundColor: ctrl.BackgroundHex(),
			Content:         ui.View(ctrl.View),
		})
		ctrl.AttachWindow(win)
		ctrl.CheckBiometricAvailabilityAsync()
		ctrl.RefreshSyncStatusAsync()
		ctrl.AutoCheckUpdatesAsync()

		var suspendedAt time.Time
		stopSuspend := mygo.Power.OnSuspend(func() {
			suspendedAt = time.Now()
			ctrl.OnAppSuspend()
		})
		stopResume := mygo.Power.OnResume(func() {
			elapsed := time.Duration(0)
			if !suspendedAt.IsZero() {
				elapsed = time.Since(suspendedAt)
				suspendedAt = time.Time{}
			}
			ctrl.OnAppResume(elapsed)
		})
		stopActivate := mygo.App.OnActivate(func(_ bool) {
			ctrl.OnAppActivate()
		})
		stopOpenURL := mygo.App.OnOpenURL(func(u string) {
			ctrl.HandleDeepLinkURL(u)
		})

		win.OnClosed(func() {
			stopTheme()
			stopSuspend()
			stopResume()
			stopActivate()
			stopOpenURL()
			ctrl.Close()
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}
