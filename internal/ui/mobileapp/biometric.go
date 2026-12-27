package mobileapp

import (
	"context"
	"errors"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/biometrics"
)

const biometricMasterSecretKey = "vault-bio-master-pass"

// BiometricProvider abstracts Android BiometricPrompt and Android Keystore
// secret storage so unit tests can exercise lock/unlock flows headlessly.
type BiometricProvider interface {
	Available(ctx context.Context) (biometrics.Kind, error)
	Authenticate(ctx context.Context, reason string) error
	SaveMasterPass(pass string) error
	LoadMasterPass() ([]byte, error)
	ClearMasterPass() error
}

type nativeBiometricProvider struct{}

func (nativeBiometricProvider) Available(ctx context.Context) (biometrics.Kind, error) {
	return biometrics.Available(ctx)
}

func (nativeBiometricProvider) Authenticate(ctx context.Context, reason string) error {
	return biometrics.Authenticate(ctx, reason)
}

func (nativeBiometricProvider) SaveMasterPass(pass string) error {
	raw := []byte(pass)
	defer clear(raw)
	if err := mygo.Secrets.Set(biometricMasterSecretKey, raw); err != nil {
		return err
	}
	// Verify Keystore round-trip immediately so broken OEM Keystores fail at bind time.
	got, err := mygo.Secrets.Get(biometricMasterSecretKey)
	if err != nil {
		_ = mygo.Secrets.Delete(biometricMasterSecretKey)
		return err
	}
	ok := string(got) == pass
	clear(got)
	if !ok {
		_ = mygo.Secrets.Delete(biometricMasterSecretKey)
		return errors.New("设备密钥库回读校验失败")
	}
	return nil
}

func (nativeBiometricProvider) LoadMasterPass() ([]byte, error) {
	return mygo.Secrets.Get(biometricMasterSecretKey)
}

func (nativeBiometricProvider) ClearMasterPass() error {
	err := mygo.Secrets.Delete(biometricMasterSecretKey)
	if errors.Is(err, errors.ErrUnsupported) {
		return nil
	}
	return err
}

func biometricKindLabel(k biometrics.Kind) string {
	switch k {
	case biometrics.FaceID:
		return "人脸识别"
	case biometrics.TouchID:
		return "指纹识别"
	case biometrics.Iris:
		return "虹膜识别"
	case biometrics.DeviceCode:
		return "设备锁屏密码"
	case biometrics.Biometric:
		return "生物识别"
	default:
		return "不可用"
	}
}

func (c *Controller) biometricKindText(k biometrics.Kind) string {
	return c.tr(biometricKindLabel(k))
}
