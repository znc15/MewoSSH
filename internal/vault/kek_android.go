//go:build android

package vault

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
)

const androidDeviceKEKSecretKey = "vault-device-kek"

func deviceKEKPath(dir string) string {
	return filepath.Join(dir, "device.kek")
}

// loadDeviceKEK reads the 32-byte device KEK from Android's per-app FBE-encrypted
// files directory (0600, android:allowBackup="false"), migrating any readable
// legacy mygo.Secrets Keystore entry into device.kek on first read.
func loadDeviceKEK(dir string) ([]byte, error) {
	raw, err := os.ReadFile(deviceKEKPath(dir))
	if err == nil {
		return checkedDeviceKEK(raw)
	}
	if !os.IsNotExist(err) {
		return nil, err
	}
	// Migrate any readable legacy AndroidKeyStore entry written by earlier builds.
	legacy, ksErr := mygo.Secrets.Get(androidDeviceKEKSecretKey)
	if ksErr == nil {
		kek, chkErr := checkedDeviceKEK(legacy)
		if chkErr != nil {
			return nil, chkErr
		}
		if mkErr := os.MkdirAll(dir, 0o700); mkErr == nil {
			if saveErr := saveNewDeviceKEK(deviceKEKPath(dir), kek); saveErr == nil || os.IsExist(saveErr) {
				_ = mygo.Secrets.Delete(androidDeviceKEKSecretKey)
			}
		}
		return kek, nil
	}
	if errors.Is(ksErr, mygo.ErrSecretNotFound) || errors.Is(ksErr, errors.ErrUnsupported) {
		return nil, os.ErrNotExist
	}
	return nil, fmt.Errorf("读取 Android Keystore 设备密钥失败: %w", ksErr)
}

func loadOrCreateDeviceKEK(dir string) ([]byte, error) {
	if kek, err := loadDeviceKEK(dir); err == nil {
		return kek, nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	kek := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, kek); err != nil {
		return nil, err
	}
	if err := saveNewDeviceKEK(deviceKEKPath(dir), kek); err != nil {
		clear(kek)
		if os.IsExist(err) {
			return loadDeviceKEK(dir)
		}
		return nil, err
	}
	_ = mygo.Secrets.Delete(androidDeviceKEKSecretKey)
	return kek, nil
}

func removeDeviceKEK(dir string) error {
	secretErr := mygo.Secrets.Delete(androidDeviceKEKSecretKey)
	if errors.Is(secretErr, errors.ErrUnsupported) || errors.Is(secretErr, mygo.ErrSecretNotFound) {
		secretErr = nil
	}
	fileErr := os.Remove(deviceKEKPath(dir))
	if os.IsNotExist(fileErr) {
		fileErr = nil
	}
	if fileErr != nil {
		return fileErr
	}
	return secretErr
}
