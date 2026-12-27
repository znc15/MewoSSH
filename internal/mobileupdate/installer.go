package mobileupdate

import (
	"context"
	"errors"

	"github.com/egoist/mygo"
)

const installerPluginID = "apkinstaller"

// ErrInstallPermissionRequired indicates Android requires the user to enable
// "Install unknown apps" permission for MewoSSH before installing an APK.
var ErrInstallPermissionRequired = errors.New("mobileupdate: install permission required")

// APKInstaller abstracts Android native APK installation so unit tests can
// exercise permission flows and resume behavior headlessly.
type APKInstaller interface {
	CanInstall(ctx context.Context) (bool, error)
	OpenInstallSettings(ctx context.Context) error
	InstallAPK(ctx context.Context, path string) error
}

// NativeAPKInstaller delegates APK installation to the Android ApkInstallerPlugin
// registered via mygo-plugin.json.
type NativeAPKInstaller struct{}

func (NativeAPKInstaller) CanInstall(ctx context.Context) (bool, error) {
	var res struct {
		Allowed bool `json:"allowed"`
	}
	err := mygo.Native(installerPluginID).Call(ctx, "canInstall", nil, &res)
	return res.Allowed, err
}

func (NativeAPKInstaller) OpenInstallSettings(ctx context.Context) error {
	return mygo.Native(installerPluginID).Call(ctx, "openInstallSettings", nil, nil)
}

func (NativeAPKInstaller) InstallAPK(ctx context.Context, path string) error {
	var res struct {
		Launched bool `json:"launched"`
	}
	err := mygo.Native(installerPluginID).Call(ctx, "install", map[string]string{"path": path}, &res)
	var nativeErr *mygo.NativeError
	if errors.As(err, &nativeErr) && nativeErr.Code == "PermissionRequired" {
		return ErrInstallPermissionRequired
	}
	return err
}
