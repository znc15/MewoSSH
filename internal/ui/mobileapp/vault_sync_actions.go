package mobileapp

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"mewossh/internal/backup"
	"mewossh/internal/core"
	"mewossh/internal/mobileupdate"
	mewosftp "mewossh/internal/sftp"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/storage"
	mewosync "mewossh/internal/sync"
	"mewossh/internal/ui/geetest"
	"mewossh/internal/vault"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/biometrics"
)

// --- Hosts, Folders & Proxies ---

func (c *Controller) OpenNewHostForm() {
	c.cancelHostFormTest()
	c.HostForm = HostFormState{
		Open:         true,
		FolderID:     c.SelectedFolderID,
		Port:         "22",
		Username:     "root",
		AuthTypeIdx:  0,
		KeepAliveSec: strconv.Itoa(c.Prefs.DefaultKeepAliveSec),
		MonitorOn:    true,
	}
	if len(c.SSHKeys) > 0 {
		c.HostForm.SelectedKeyID = c.SSHKeys[0].ID
	} else {
		c.HostForm.AuthTypeIdx = 1
	}
}

func (c *Controller) OpenEditHostForm(conn core.Connection) {
	c.cancelHostFormTest()
	authIdx := 0
	switch conn.AuthType {
	case core.AuthPassword:
		authIdx = 1
	case core.AuthAgent:
		authIdx = 2
	}
	port := conn.Port
	if port <= 0 {
		port = 22
	}
	ka := conn.KeepAliveSec
	if ka < 0 {
		ka = c.Prefs.DefaultKeepAliveSec
	}
	c.HostForm = HostFormState{
		Open:          true,
		EditingID:     conn.ID,
		FolderID:      conn.FolderID,
		Name:          conn.Name,
		GroupName:     conn.GroupName,
		Host:          conn.Host,
		Port:          strconv.Itoa(port),
		Username:      conn.Username,
		AuthTypeIdx:   authIdx,
		SelectedKeyID: conn.KeyID,
		TOTPHintInput: conn.TOTPPromptHint,
		JumpChainText: strings.Join(conn.JumpChain, ", "),
		ProxyID:       conn.ProxyID,
		TagsText:      strings.Join(conn.Tags, ", "),
		InitialDir:    conn.InitialDir,
		KeepAliveSec:  strconv.Itoa(ka),
		Favorite:      conn.Favorite,
		LegacyCrypto:  conn.AllowLegacyCrypto,
		MonitorOn:     conn.MonitorEnabled,
	}
}

func (c *Controller) cancelHostFormTest() {
	c.hostTestEpoch++
	if c.hostTestCancel != nil {
		c.hostTestCancel()
		c.hostTestCancel = nil
	}
	c.HostForm.Testing = false
}

func (c *Controller) buildHostDraftFromForm() (core.Connection, string, string, error) {
	f := &c.HostForm
	host := strings.TrimSpace(f.Host)
	if host == "" || strings.ContainsAny(host, " \t\r\n") {
		return core.Connection{}, "", "", errors.New("请输入有效的主机地址")
	}
	port, err := strconv.Atoi(strings.TrimSpace(f.Port))
	if err != nil || port < 1 || port > 65535 {
		return core.Connection{}, "", "", errors.New("端口必须在 1 到 65535 之间")
	}
	kaStr := strings.TrimSpace(f.KeepAliveSec)
	ka := c.Prefs.DefaultKeepAliveSec
	if kaStr != "" {
		parsed, kaErr := strconv.Atoi(kaStr)
		if kaErr != nil || parsed < 0 {
			ka = c.Prefs.DefaultKeepAliveSec
		} else {
			ka = parsed
		}
	}
	name := strings.TrimSpace(f.Name)
	if name == "" {
		name = host
	}
	user := strings.TrimSpace(f.Username)
	if user == "" {
		user = "root"
	}

	var existing core.Connection
	if f.EditingID != "" {
		for _, it := range c.Connections {
			if it.ID == f.EditingID {
				existing = it
				break
			}
		}
	}

	authType := core.AuthKey
	switch f.AuthTypeIdx {
	case 1:
		authType = core.AuthPassword
	case 2:
		authType = core.AuthAgent
	}

	totpSeed := strings.TrimSpace(f.TOTPSeedInput)
	if totpSeed != "" {
		if _, err := mewossh.GenerateTOTP(totpSeed, time.Now()); err != nil {
			return core.Connection{}, "", "", errors.New("TOTP 密钥格式无效")
		}
	}

	conn := existing
	conn.ID = f.EditingID
	conn.FolderID = strings.TrimSpace(f.FolderID)
	conn.Name = name
	conn.GroupName = strings.TrimSpace(f.GroupName)
	if conn.GroupName == "" {
		conn.GroupName = "默认分组"
	}
	conn.Host = host
	conn.Port = port
	conn.Username = user
	conn.AuthType = authType
	conn.KeyID = f.SelectedKeyID
	conn.ProxyID = f.ProxyID
	conn.TOTPPromptHint = strings.TrimSpace(f.TOTPHintInput)
	conn.InitialDir = strings.TrimSpace(f.InitialDir)
	conn.KeepAliveSec = ka
	conn.Favorite = f.Favorite
	conn.AllowLegacyCrypto = f.LegacyCrypto
	conn.MonitorEnabled = f.MonitorOn
	conn.Tags = splitCSV(f.TagsText)
	conn.JumpChain = splitCSV(f.JumpChainText)

	return conn, f.PasswordInput, totpSeed, nil
}

// TestHostFormConnectionAsync dials the draft host configuration (including jump chain
// and unsaved draft credentials) with a 15s timeout, measures HandshakeRTT, and closes
// immediately without persisting temporary credentials.
func (c *Controller) TestHostFormConnectionAsync() {
	if c.HostForm.Testing || c.HostForm.Saving {
		return
	}
	if c.Vault.IsLocked() {
		c.HostForm.TestOK = false
		c.HostForm.TestMsg = c.tr("请先解锁凭据保险箱")
		return
	}
	conn, draftPass, draftTOTP, err := c.buildHostDraftFromForm()
	if err != nil {
		c.HostForm.TestOK = false
		c.HostForm.TestMsg = err.Error()
		return
	}

	c.cancelHostFormTest()
	epoch := c.hostTestEpoch
	testCtx, testCancel := context.WithTimeout(c.ctx, 15*time.Second)
	c.hostTestCancel = testCancel
	c.HostForm.Testing = true
	c.HostForm.TestOK = false
	c.HostForm.TestMsg = ""
	c.HostForm.ErrorMsg = ""

	assetsSnap := c.snapshotDialAssets()
	go func() {
		chain, resolveErr := c.resolveHopChainWithDraft(testCtx, assetsSnap, conn, draftPass, draftTOTP, map[string]bool{})
		var (
			ok      bool
			rttMs   int64
			errText string
		)
		if resolveErr != nil {
			errText = vault.SanitizeLogText(resolveErr.Error())
		} else {
			defer clearHopSecrets(chain)
			verifier := mewossh.NewHostKeyVerifier(c.Store, func(vCtx context.Context, prompt mewossh.HostKeyPrompt) (mewossh.HostKeyDecision, error) {
				return c.askHostKeyDecision(vCtx, prompt)
			})
			dialRes, dialErr := mewossh.DialChain(testCtx, chain, verifier, func(host, q string, echo bool) (string, error) {
				// Pass empty connID so test-mode interactive credentials are never written to Vault.
				return c.askInteractiveAuth(testCtx, host, q, echo, "")
			})
			if dialErr != nil {
				errText = vault.SanitizeLogText(dialErr.Error())
			} else if dialRes != nil {
				ok = true
				rttMs = max(1, dialRes.HandshakeRTT.Milliseconds())
				_ = dialRes.CloseAll()
			}
		}
		testCancel()

		c.PostUI(func() {
			if c.hostTestEpoch != epoch {
				return
			}
			c.hostTestCancel = nil
			c.HostForm.Testing = false
			c.HostForm.TestOK = ok
			if ok {
				c.HostForm.TestMsg = c.trf("连接成功 %d ms", rttMs)
			} else {
				c.HostForm.TestMsg = c.MaskText(errText, conn.Username)
			}
			c.Invalidate()
		})
	}()
}

func (c *Controller) saveHostFormInternal() (core.Connection, error) {
	f := &c.HostForm
	if f.Saving {
		return core.Connection{}, errors.New(c.tr("正在保存主机"))
	}
	f.Saving = true
	defer func() { f.Saving = false }()

	conn, draftPass, draftTOTP, err := c.buildHostDraftFromForm()
	if err != nil {
		f.ErrorMsg = err.Error()
		return core.Connection{}, err
	}

	if strings.TrimSpace(draftPass) != "" {
		if c.Vault.IsLocked() {
			f.ErrorMsg = c.tr("保险箱已锁定，无法保存密码")
			return core.Connection{}, errors.New(f.ErrorMsg)
		}
		raw := []byte(draftPass)
		sid, err := c.Store.PutSecret(c.ctx, c.Vault, conn.CredentialSecretID, core.SecretPassword, raw)
		clear(raw)
		if err != nil {
			f.ErrorMsg = vault.SanitizeLogText(err.Error())
			return core.Connection{}, err
		}
		conn.CredentialSecretID = sid
	}
	if draftTOTP != "" {
		if c.Vault.IsLocked() {
			f.ErrorMsg = c.tr("保险箱已锁定，无法保存 TOTP 密钥")
			return core.Connection{}, errors.New(f.ErrorMsg)
		}
		raw := []byte(draftTOTP)
		sid, err := c.Store.PutSecret(c.ctx, c.Vault, conn.TOTPSecretID, core.SecretTOTPSeed, raw)
		clear(raw)
		if err != nil {
			f.ErrorMsg = vault.SanitizeLogText(err.Error())
			return core.Connection{}, err
		}
		conn.TOTPSecretID = sid
	}

	if conn.ID == "" {
		conn.ID = storage.NewID("conn")
	}
	saved, err := c.Store.SaveConnection(c.ctx, conn)
	if err != nil {
		f.ErrorMsg = vault.SanitizeLogText(err.Error())
		return core.Connection{}, err
	}
	c.cancelHostFormTest()
	f.Open = false
	f.PasswordInput = ""
	f.TOTPSeedInput = ""
	f.ErrorMsg = ""
	f.TestMsg = ""
	f.TestOK = false
	c.ReloadAllFromDB(c.ctx)
	c.Notify(c.tr("已保存主机 ")+saved.Name, false)
	return saved, nil
}

func (c *Controller) SaveHostForm() error {
	_, err := c.saveHostFormInternal()
	return err
}

// SaveHostFormAndConnect persists the host draft, closes the form, and connects immediately.
func (c *Controller) SaveHostFormAndConnect() (*Session, error) {
	saved, err := c.saveHostFormInternal()
	if err != nil {
		return nil, err
	}
	return c.ConnectHost(saved), nil
}

func (c *Controller) ToggleHostFavorite(conn core.Connection) {
	conn.Favorite = !conn.Favorite
	if _, err := c.Store.SaveConnection(c.ctx, conn); err != nil {
		c.Notify("更新收藏失败："+err.Error(), true)
		return
	}
	c.ReloadAllFromDB(c.ctx)
}

func (c *Controller) CloneConnection(conn core.Connection) {
	clone := conn
	clone.ID = ""
	clone.Name = conn.Name + " 副本"
	clone.LastConnectedAt = 0
	// Clone does not copy credential secrets directly; keep key/proxy references.
	clone.CredentialSecretID = ""
	clone.TOTPSecretID = ""
	if _, err := c.Store.SaveConnection(c.ctx, clone); err != nil {
		c.Notify("克隆主机失败："+err.Error(), true)
		return
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已克隆 "+clone.Name, false)
}

func (c *Controller) DeleteConnection(id string) {
	if err := c.Store.DeleteConnection(c.ctx, id); err != nil {
		c.Notify("删除主机失败："+err.Error(), true)
		return
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已删除主机", false)
}

func (c *Controller) OpenEditProxyForm(prx core.ProxyConfig) {
	protoIdx := 0
	if strings.EqualFold(prx.Protocol, "http") {
		protoIdx = 1
	}
	c.ProxyForm = ProxyFormState{
		Open:      true,
		EditingID: prx.ID,
		Name:      prx.Name,
		ProtoIdx:  protoIdx,
		Host:      prx.Host,
		Port:      strconv.Itoa(prx.Port),
		Username:  prx.Username,
		Password:  "",
	}
}

func (c *Controller) SaveProxyForm() error {
	f := &c.ProxyForm
	host := strings.TrimSpace(f.Host)
	port, err := strconv.Atoi(strings.TrimSpace(f.Port))
	if host == "" || err != nil || port < 1 || port > 65535 {
		f.ErrorMsg = c.tr("请填写有效的代理地址与端口")
		return errors.New(f.ErrorMsg)
	}
	name := strings.TrimSpace(f.Name)
	if name == "" {
		name = host + ":" + strconv.Itoa(port)
	}
	proto := "socks5"
	if f.ProtoIdx == 1 {
		proto = "http"
	}
	prx := core.ProxyConfig{
		ID:       f.EditingID,
		Name:     name,
		Protocol: proto,
		Host:     host,
		Port:     port,
		Username: strings.TrimSpace(f.Username),
	}
	for _, old := range c.Proxies {
		if old.ID == f.EditingID {
			prx.PasswordSecretID = old.PasswordSecretID
			break
		}
	}
	if strings.TrimSpace(f.Password) != "" {
		raw := []byte(f.Password)
		sid, err := c.Store.PutSecret(c.ctx, c.Vault, prx.PasswordSecretID, core.SecretProxyPassword, raw)
		clear(raw)
		if err != nil {
			f.ErrorMsg = vault.SanitizeLogText(err.Error())
			return err
		}
		prx.PasswordSecretID = sid
	}
	if _, err := c.Store.SaveProxy(c.ctx, prx); err != nil {
		f.ErrorMsg = vault.SanitizeLogText(err.Error())
		return err
	}
	f.Open = false
	f.Password = ""
	f.ErrorMsg = ""
	c.ReloadAllFromDB(c.ctx)
	c.Notify(c.tr("已保存代理 ")+name, false)
	return nil
}

func (c *Controller) DeleteProxy(id string) {
	if err := c.Store.DeleteProxy(c.ctx, id); err != nil {
		c.Notify(c.tr("删除代理失败：")+err.Error(), true)
		return
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify(c.tr("已删除代理"), false)
}

// --- SSH Keys ---

func (c *Controller) SubmitKeyFormAsync() {
	if c.Vault.IsLocked() {
		c.KeyForm.ErrorMsg = c.tr("请先解锁保险箱")
		return
	}
	if c.KeyForm.Busy {
		return
	}
	f := c.KeyForm
	name := strings.TrimSpace(f.Name)
	if name == "" {
		c.KeyForm.ErrorMsg = "请输入密钥名称"
		return
	}
	c.KeyForm.Busy = true
	c.KeyForm.ErrorMsg = ""

	go func() {
		var rec core.SSHKeyRecord
		var privBytes, passBytes []byte
		if f.Mode == 0 {
			algo := "ed25519"
			switch f.AlgoIdx {
			case 1:
				algo = "rsa-3072"
			case 2:
				algo = "rsa-4096"
			case 3:
				algo = "ecdsa-p256"
			}
			gen, err := mewossh.GenerateKeyPair(algo, strings.TrimSpace(f.Comment), f.Passphrase)
			if err != nil {
				c.PostUI(func() {
					c.KeyForm.Busy = false
					c.KeyForm.ErrorMsg = vault.SanitizeLogText(err.Error())
				})
				return
			}
			rec = core.SSHKeyRecord{
				GroupID:           f.GroupID,
				Name:              name,
				Algorithm:         gen.Algorithm,
				Bits:              gen.Bits,
				FingerprintSHA256: gen.Fingerprint,
				PublicKey:         gen.PublicKey,
			}
			privBytes = []byte(gen.PrivatePEM)
			if f.Passphrase != "" {
				passBytes = []byte(f.Passphrase)
			}
		} else {
			raw := []byte(strings.TrimSpace(f.RawPrivate))
			if len(raw) == 0 {
				c.PostUI(func() {
					c.KeyForm.Busy = false
					c.KeyForm.ErrorMsg = "请粘贴 PEM、OpenSSH 或 PuTTY PPK 私钥内容"
				})
				return
			}
			passBytes = []byte(f.Passphrase)
			signer, pubLine, fp, bits, err := mewossh.ParsePrivateKeyAny(raw, passBytes)
			if err != nil {
				clear(raw)
				clear(passBytes)
				c.PostUI(func() {
					c.KeyForm.Busy = false
					c.KeyForm.ErrorMsg = vault.SanitizeLogText(err.Error())
				})
				return
			}
			rec = core.SSHKeyRecord{
				GroupID:           f.GroupID,
				Name:              name,
				Algorithm:         signer.PublicKey().Type(),
				Bits:              bits,
				FingerprintSHA256: fp,
				PublicKey:         pubLine,
			}
			privBytes = raw
		}

		defer clear(privBytes)
		defer clear(passBytes)

		saved, err := c.Store.CreateSSHKey(c.ctx, c.Vault, rec, privBytes, passBytes)
		c.PostUI(func() {
			c.KeyForm.Busy = false
			if err != nil {
				c.KeyForm.ErrorMsg = vault.SanitizeLogText(err.Error())
				return
			}
			c.KeyForm = KeyFormState{}
			c.ReloadAllFromDB(c.ctx)
			c.Notify("已保存密钥 "+saved.Name, false)
		})
	}()
}

const maxMobilePrivateKeyBytes = 256 << 10

// LoadPrivateKeyFileForForm validates size (<= 256 KiB) and format of a local private key file
// and loads it into KeyForm without logging any key material.
func (c *Controller) LoadPrivateKeyFileForForm(filePath string) error {
	filePath = strings.TrimSpace(filePath)
	if filePath == "" {
		return errors.New(c.tr("私钥文件为空或无效"))
	}
	info, err := os.Stat(filePath)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New(c.tr("私钥文件为空或无效"))
	}
	if info.Size() == 0 {
		return errors.New(c.tr("私钥文件为空或无效"))
	}
	if info.Size() > maxMobilePrivateKeyBytes {
		return errors.New(c.tr("私钥文件超过 256 KiB 上限"))
	}
	fh, err := os.Open(filePath)
	if err != nil {
		return errors.New(c.tr("私钥文件为空或无效"))
	}
	defer fh.Close()
	raw, err := io.ReadAll(io.LimitReader(fh, maxMobilePrivateKeyBytes+1))
	if err != nil || len(raw) == 0 {
		clear(raw)
		return errors.New(c.tr("私钥文件为空或无效"))
	}
	if len(raw) > maxMobilePrivateKeyBytes {
		clear(raw)
		return errors.New(c.tr("私钥文件超过 256 KiB 上限"))
	}
	if !utf8.Valid(raw) {
		clear(raw)
		return errors.New(c.tr("私钥文件为空或无效"))
	}
	text := strings.TrimSpace(string(raw))
	clear(raw)
	if !strings.Contains(text, "PRIVATE KEY") && !strings.HasPrefix(text, "PuTTY-User-Key-File-") {
		return errors.New(c.tr("私钥文件为空或无效"))
	}
	c.KeyForm.Mode = 1
	c.KeyForm.RawPrivate = text
	c.KeyForm.ImportFilePath = filepath.Base(filePath)
	c.KeyForm.ErrorMsg = ""
	if strings.TrimSpace(c.KeyForm.Name) == "" {
		base := filepath.Base(filePath)
		c.KeyForm.Name = strings.TrimSuffix(base, filepath.Ext(base))
	}
	return nil
}

// PickKeyPrivateFileAsync opens the system file picker for .pem / .ppk / OpenSSH private keys.
func (c *Controller) PickKeyPrivateFileAsync() {
	if c.KeyForm.Busy {
		return
	}
	if c.Win == nil {
		c.KeyForm.ErrorMsg = c.tr("当前环境无法打开文件选择器，请直接粘贴私钥文本")
		return
	}
	opts := mygo.OpenDialogOptions{
		Parent: c.Win,
		Title:  c.tr("选择私钥文件"),
		Filters: []mygo.FileFilter{
			{Name: c.tr("SSH 私钥文件"), Extensions: []string{"pem", "ppk", "key", "pub"}},
			{Name: c.tr("所有文件"), Extensions: []string{"*"}},
		},
	}
	go func() {
		paths, err := mygo.Dialog.Open(opts)
		if err != nil {
			c.PostUI(func() { c.KeyForm.ErrorMsg = vault.SanitizeLogText(err.Error()) })
			return
		}
		if len(paths) == 0 {
			return
		}
		picked := paths[0]
		c.PostUI(func() {
			if loadErr := c.LoadPrivateKeyFileForForm(picked); loadErr != nil {
				c.KeyForm.ErrorMsg = loadErr.Error()
			}
		})
	}()
}

// MobilePublicKeyDeployCommand builds a safe, idempotent POSIX single-line command
// to append publicKey to ~/.ssh/authorized_keys, matching desktop views.go.
func MobilePublicKeyDeployCommand(publicKey string) string {
	return fmt.Sprintf(`(umask 077; key=%s; mkdir -p ~/.ssh && chmod 700 ~/.ssh && touch ~/.ssh/authorized_keys && chmod 600 ~/.ssh/authorized_keys && { grep -Fqx -- "$key" ~/.ssh/authorized_keys || printf '%%s\n' "$key" >> ~/.ssh/authorized_keys; })`,
		mewosftp.ShellQuotePOSIX(strings.TrimSpace(publicKey)))
}

func (c *Controller) CopyKeyPublicKey(k core.SSHKeyRecord) {
	pub := strings.TrimSpace(k.PublicKey)
	if pub == "" {
		c.Notify("该密钥没有公钥文本", true)
		return
	}
	if c.writeClipboard != nil {
		c.writeClipboard(pub)
	} else {
		mygo.Clipboard.WriteText(pub)
	}
	c.Notify("已复制公钥到剪贴板", false)
}

func (c *Controller) CopyKeyDeployCommand(k core.SSHKeyRecord) {
	pub := strings.TrimSpace(k.PublicKey)
	if pub == "" {
		c.Notify("该密钥没有公钥文本", true)
		return
	}
	cmd := MobilePublicKeyDeployCommand(pub)
	if c.writeClipboard != nil {
		c.writeClipboard(cmd)
	} else {
		mygo.Clipboard.WriteText(cmd)
	}
	c.Notify(c.tr("已复制部署命令"), false)
}

// --- SSH Key Groups ---

func (c *Controller) SaveKeyGroupForm() error {
	f := &c.KeyGroupForm
	name := strings.TrimSpace(f.Name)
	if name == "" {
		f.ErrorMsg = "请输入分组名称"
		return errors.New(f.ErrorMsg)
	}
	if _, err := c.Store.SaveSSHKeyGroup(c.ctx, core.SSHKeyGroup{ID: f.EditingID, Name: name}); err != nil {
		f.ErrorMsg = vault.SanitizeLogText(err.Error())
		return err
	}
	f.Open = false
	f.ErrorMsg = ""
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已保存分组 "+name, false)
	return nil
}

func (c *Controller) DeleteKeyGroup(id string) {
	if id == "" {
		return
	}
	if err := c.Store.DeleteSSHKeyGroup(c.ctx, id); err != nil {
		c.Notify(vault.SanitizeLogText(err.Error()), true)
		return
	}
	if c.SelectedKeyGroupID == id {
		c.SelectedKeyGroupID = ""
	}
	if c.KeyForm.GroupID == id {
		c.KeyForm.GroupID = ""
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已删除密钥分组", false)
}

func (c *Controller) MoveSSHKeyToGroup(keyID, groupID string) error {
	if keyID == "" {
		return errors.New("密钥标识为空")
	}
	if err := c.Store.MoveSSHKey(c.ctx, keyID, groupID); err != nil {
		c.Notify(vault.SanitizeLogText(err.Error()), true)
		return err
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已更新密钥分组", false)
	return nil
}

func (c *Controller) DeleteSSHKey(k core.SSHKeyRecord) {
	refs, err := c.Store.CountKeyReferences(c.ctx, k.ID)
	if err != nil {
		c.Notify("检查密钥引用失败："+err.Error(), true)
		return
	}
	if len(refs) > 0 {
		c.Notify("无法删除，仍被主机引用："+strings.Join(refs, "、"), true)
		return
	}
	if err := c.Store.DeleteSSHKey(c.ctx, k.ID); err != nil {
		c.Notify("删除密钥失败："+err.Error(), true)
		return
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已删除密钥 "+k.Name, false)
}

// --- Snippets ---

func (c *Controller) SaveSnippetForm() error {
	f := &c.SnippetForm
	title := strings.TrimSpace(f.Title)
	tmpl := strings.TrimSpace(f.Template)
	if title == "" || tmpl == "" {
		f.ErrorMsg = "请填写片段标题与命令内容"
		return errors.New(f.ErrorMsg)
	}
	cat := strings.TrimSpace(f.Category)
	if cat == "" {
		cat = "常用"
	}
	sn := core.Snippet{
		ID:             f.EditingID,
		Title:          title,
		Category:       cat,
		Template:       tmpl,
		AutoEnter:      f.AutoEnter,
		RequireConfirm: f.RequireConfirm,
		Favorite:       f.Favorite,
	}
	if _, err := c.Store.SaveSnippet(c.ctx, sn); err != nil {
		f.ErrorMsg = vault.SanitizeLogText(err.Error())
		return err
	}
	f.Open = false
	f.ErrorMsg = ""
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已保存片段 "+title, false)
	return nil
}

func (c *Controller) DeleteSnippet(id string) {
	if err := c.Store.DeleteSnippet(c.ctx, id); err != nil {
		c.Notify("删除片段失败："+err.Error(), true)
		return
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已删除命令片段", false)
}

func (c *Controller) TriggerSnippet(sn core.Snippet) {
	connected := c.connectedSessions()
	if len(connected) == 0 {
		c.Notify("请先连接一台主机再发送片段", true)
		return
	}
	vars := core.ExtractSnippetVars(sn.Template)
	rendered := core.RenderSnippet(sn.Template, nil)
	dangerous := core.IsDangerousCommand(rendered)
	if len(vars) == 0 && !sn.RequireConfirm && !dangerous && len(connected) < 2 {
		c.executeRenderedSnippetToSessions(sn, rendered, c.defaultInputTargets())
		return
	}
	vals := make(map[string]string, len(vars))
	for _, v := range vars {
		vals[v.Name] = v.Default
	}
	targetMode := 0
	if c.BroadcastEnabled && len(c.activeBroadcastTargets()) > 0 {
		targetMode = 1
	}
	selected := make(map[string]bool, len(connected))
	if active := c.ActiveSession(); active != nil && active.State == SessionConnected && active.currentPTY() != nil {
		selected[active.ID] = true
	} else {
		selected[connected[0].ID] = true
	}
	c.SnippetRun = SnippetRunModal{
		Open:             true,
		Snippet:          sn,
		Vars:             vars,
		Values:           vals,
		Dangerous:        dangerous,
		Preview:          core.RenderSnippet(sn.Template, vals),
		TargetMode:       targetMode,
		SelectedSessions: selected,
	}
}

func (c *Controller) ConfirmSnippetRun() {
	m := &c.SnippetRun
	if !m.Open {
		return
	}
	rendered := core.RenderSnippet(m.Snippet.Template, m.Values)
	sn := m.Snippet
	var targets []*Session
	switch m.TargetMode {
	case 1:
		targets = c.activeBroadcastTargets()
		if len(targets) == 0 {
			if s := c.ActiveSession(); s != nil && s.currentPTY() != nil {
				targets = []*Session{s}
			}
		}
	case 2:
		for _, s := range c.connectedSessions() {
			if m.SelectedSessions[s.ID] {
				targets = append(targets, s)
			}
		}
	default:
		if s := c.ActiveSession(); s != nil && s.currentPTY() != nil {
			targets = []*Session{s}
		}
	}
	m.Open = false
	c.executeRenderedSnippetToSessions(sn, rendered, targets)
}

func (c *Controller) executeRenderedSnippetToSessions(sn core.Snippet, cmd string, targets []*Session) {
	if len(targets) == 0 {
		c.Notify("活跃 SSH 会话已断开", true)
		return
	}
	payload := cmd
	if sn.AutoEnter && !strings.HasSuffix(payload, "\n") && !strings.HasSuffix(payload, "\r") {
		payload += "\r"
	}
	sent := c.writeBytesToSessions([]byte(payload), targets)
	if sent == 0 {
		c.Notify("活跃 SSH 会话已断开", true)
		return
	}
	c.TermSnippetsOpen = false
	c.SwitchTab(TabTerminal)
	if sent > 1 {
		c.Notify(c.trf("已发送到 %d 台主机", sent), false)
	} else {
		c.Notify("已发送："+sn.Title, false)
	}
}

// --- Port Forwards (-L / -R / -D) ---

func (c *Controller) OpenEditForwardForm(rule core.PortForwardRule) {
	kindIdx := 0
	switch rule.Kind {
	case "R":
		kindIdx = 1
	case "D":
		kindIdx = 2
	}
	targetPort := ""
	if rule.TargetPort > 0 {
		targetPort = strconv.Itoa(rule.TargetPort)
	}
	c.ForwardForm = ForwardFormState{
		Open:         true,
		EditingID:    rule.ID,
		Name:         rule.Name,
		ConnectionID: rule.ConnectionID,
		KindIdx:      kindIdx,
		BindAddr:     rule.BindAddr,
		BindPort:     strconv.Itoa(rule.BindPort),
		TargetHost:   rule.TargetHost,
		TargetPort:   targetPort,
		Standalone:   rule.Standalone,
		AutoStart:    rule.AutoStart,
	}
}

func (c *Controller) SaveForwardForm() error {
	f := &c.ForwardForm
	bindPort, err := strconv.Atoi(strings.TrimSpace(f.BindPort))
	if err != nil || bindPort < 1 || bindPort > 65535 {
		f.ErrorMsg = "监听端口必须在 1 到 65535 之间"
		return errors.New(f.ErrorMsg)
	}
	kind := "L"
	switch f.KindIdx {
	case 1:
		kind = "R"
	case 2:
		kind = "D"
	}
	targetHost := strings.TrimSpace(f.TargetHost)
	targetPort := 0
	if kind != "D" {
		targetPort, err = strconv.Atoi(strings.TrimSpace(f.TargetPort))
		if targetHost == "" || err != nil || targetPort < 1 || targetPort > 65535 {
			f.ErrorMsg = "请填写有效的目标主机与端口"
			return errors.New(f.ErrorMsg)
		}
	}
	bindAddr := strings.TrimSpace(f.BindAddr)
	if bindAddr == "" {
		bindAddr = "127.0.0.1"
	}
	name := strings.TrimSpace(f.Name)
	if name == "" {
		name = fmt.Sprintf("-%s %s:%d", kind, bindAddr, bindPort)
	}
	wasActive := f.EditingID != "" && c.Tunnels.Stats(f.EditingID).Active
	if wasActive {
		c.StopPortForward(f.EditingID)
	}
	rule := core.PortForwardRule{
		ID:           f.EditingID,
		ConnectionID: f.ConnectionID,
		Name:         name,
		Kind:         kind,
		BindAddr:     bindAddr,
		BindPort:     bindPort,
		TargetHost:   targetHost,
		TargetPort:   targetPort,
		Standalone:   f.Standalone,
		AutoStart:    f.AutoStart,
	}
	if _, err := c.Store.SavePortForward(c.ctx, rule); err != nil {
		f.ErrorMsg = vault.SanitizeLogText(err.Error())
		return err
	}
	f.Open = false
	f.ErrorMsg = ""
	c.ReloadAllFromDB(c.ctx)
	if wasActive {
		c.Notify("已更新并停止原转发，可重新启动", false)
	} else {
		c.Notify("已保存端口转发 "+name, false)
	}
	return nil
}

func (c *Controller) DeletePortForward(id string) {
	c.StopPortForward(id)
	if err := c.Store.DeletePortForward(c.ctx, id); err != nil {
		c.Notify("删除转发失败："+err.Error(), true)
		return
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify("已删除转发规则", false)
}

func (c *Controller) StopPortForward(ruleID string) {
	c.Tunnels.Stop(ruleID)
	c.standaloneMu.Lock()
	if dr := c.standaloneConns[ruleID]; dr != nil {
		_ = dr.CloseAll()
		delete(c.standaloneConns, ruleID)
	}
	c.standaloneMu.Unlock()
	c.Invalidate()
}

func (c *Controller) TogglePortForward(rule core.PortForwardRule) {
	if c.Tunnels.Stats(rule.ID).Active {
		c.StopPortForward(rule.ID)
		c.Notify("已停止转发 "+rule.Name, false)
		return
	}
	// Try reusing a connected session matching ConnectionID first (run off UI thread
	// because remote -R forwards send a blocking SSH tcpip-forward request).
	if !rule.Standalone {
		for _, s := range c.Sessions {
			if s.State == SessionConnected && s.DialRes != nil && (rule.ConnectionID == "" || s.ConnCfg.ID == rule.ConnectionID) {
				client := s.DialRes.Client
				go func() {
					err := c.Tunnels.Start(rule, client)
					c.PostUI(func() {
						if err != nil {
							c.Notify("启动转发失败："+c.MaskText(err.Error()), true)
						} else {
							c.Notify("转发已运行："+rule.Name, false)
						}
					})
				}()
				return
			}
		}
	}
	// Dial a dedicated standalone SSH transport for this tunnel.
	var targetConn core.Connection
	found := false
	for _, conn := range c.Connections {
		if conn.ID == rule.ConnectionID {
			targetConn = conn
			found = true
			break
		}
	}
	if !found {
		c.Notify("请先为此转发规则绑定有效主机", true)
		return
	}
	c.Notify("正在建立独立隧道连接…", false)
	assetsSnap := c.snapshotDialAssets()
	go func() {
		chain, err := c.resolveHopChain(c.ctx, assetsSnap, targetConn, map[string]bool{})
		if err != nil {
			c.PostUI(func() { c.Notify("隧道解析失败："+c.MaskText(err.Error()), true) })
			return
		}
		defer clearHopSecrets(chain)
		verifier := mewossh.NewHostKeyVerifier(c.Store, func(vCtx context.Context, prompt mewossh.HostKeyPrompt) (mewossh.HostKeyDecision, error) {
			return c.askHostKeyDecision(vCtx, prompt)
		})
		dr, err := mewossh.DialChain(c.ctx, chain, verifier, func(host, q string, echo bool) (string, error) {
			return c.askInteractiveAuth(c.ctx, host, q, echo, targetConn.ID)
		})
		if err != nil {
			c.PostUI(func() { c.Notify("独立隧道建连失败："+c.MaskText(err.Error()), true) })
			return
		}
		if c.closed.Load() {
			_ = dr.CloseAll()
			return
		}
		if err := c.Tunnels.Start(rule, dr.Client); err != nil {
			_ = dr.CloseAll()
			c.PostUI(func() { c.Notify("启动转发失败："+c.MaskText(err.Error()), true) })
			return
		}
		c.standaloneMu.Lock()
		if c.closed.Load() {
			c.standaloneMu.Unlock()
			c.Tunnels.Stop(rule.ID)
			_ = dr.CloseAll()
			return
		}
		if prev := c.standaloneConns[rule.ID]; prev != nil {
			_ = prev.CloseAll()
		}
		c.standaloneConns[rule.ID] = dr
		c.standaloneMu.Unlock()
		c.PostUI(func() {
			ruleStillExists := false
			for _, f := range c.Forwards {
				if f.ID == rule.ID {
					ruleStillExists = true
					break
				}
			}
			if !ruleStillExists {
				c.StopPortForward(rule.ID)
				return
			}
			c.Notify("独立隧道已启动："+rule.Name, false)
		})
	}()
}

func (c *Controller) startAutoPortForwards(sess *Session, dialRes *mewossh.DialResult, forwards []core.PortForwardRule) {
	if sess == nil || dialRes == nil || sess.ConnCfg.ID == "" {
		return
	}
	for _, rule := range forwards {
		if rule.AutoStart && !rule.Standalone && rule.ConnectionID == sess.ConnCfg.ID {
			_ = c.Tunnels.Start(rule, dialRes.Client)
		}
	}
}

// --- Vault, Biometrics & Encrypted .mwb Backup ---

func (c *Controller) CheckBiometricAvailabilityAsync() {
	if c.Bio == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 3*time.Second)
		defer cancel()
		kind, err := c.Bio.Available(ctx)
		c.PostUI(func() {
			c.VaultState.BioKind = kind
			c.VaultState.BioAvailable = err == nil && kind != biometrics.None
			// Prevent permanent lockout if biometrics were disabled or unsupported on Android 8.x.
			if !c.VaultState.BioAvailable && !c.VaultState.Locked && c.VaultState.BioGateLocked {
				c.VaultState.BioGateLocked = false
				if c.syncEngine == nil {
					c.LoadSyncState(c.ctx)
				}
				c.RefreshSyncStatusAsync()
				c.onVaultUnlocked()
			}
		})
	}()
}

func (c *Controller) UnlockWithPasswordAsync(passphrase string) {
	if c.VaultState.UnlockBusy {
		return
	}
	if passphrase == "" {
		c.VaultState.UnlockError = "请输入主密码"
		return
	}
	c.VaultState.UnlockBusy = true
	c.VaultState.UnlockError = ""
	go func() {
		meta, ok, err := c.Store.LoadVaultMeta(c.ctx)
		if err != nil || !ok {
			c.PostUI(func() {
				c.VaultState.UnlockBusy = false
				c.VaultState.UnlockError = "无法加载保险箱配置"
			})
			return
		}
		err = c.Vault.UnlockWithPassword(meta, passphrase)
		c.PostUI(func() {
			c.VaultState.UnlockBusy = false
			if err != nil {
				c.VaultState.UnlockError = vault.SanitizeLogText(err.Error())
				return
			}
			c.VaultState.Locked = false
			c.VaultState.DeviceUnlockFailed = false
			c.VaultState.BioGateLocked = false
			c.VaultState.UnlockPassInput = ""
			c.VaultState.UnlockError = ""
			c.LoadSyncState(c.ctx)
			c.RefreshSyncStatusAsync()
			c.onVaultUnlocked()
			c.Notify("保险箱已解锁", false)
		})
	}()
}

func (c *Controller) UnlockWithBiometricAsync() {
	if c.VaultState.UnlockBusy || c.Bio == nil {
		return
	}
	c.VaultState.UnlockBusy = true
	c.VaultState.UnlockError = ""
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 30*time.Second)
		defer cancel()
		if err := c.Bio.Authenticate(ctx, "验证身份以解锁 MewoSSH 凭据保险箱"); err != nil {
			c.PostUI(func() {
				c.VaultState.UnlockBusy = false
				if !errors.Is(err, biometrics.ErrCanceled) {
					c.VaultState.UnlockError = vault.SanitizeLogText(err.Error())
				}
			})
			return
		}
		if !c.Vault.IsLocked() {
			c.PostUI(func() {
				c.VaultState.UnlockBusy = false
				c.VaultState.BioGateLocked = false
				c.VaultState.UnlockError = ""
				c.LoadSyncState(c.ctx)
				c.RefreshSyncStatusAsync()
				c.onVaultUnlocked()
			})
			return
		}
		passRaw, err := c.Bio.LoadMasterPass()
		if err != nil {
			c.PostUI(func() {
				c.VaultState.UnlockBusy = false
				c.VaultState.UnlockError = "请先使用主密码解锁并在设置中开启生物识别解锁"
			})
			return
		}
		pass := string(passRaw)
		clear(passRaw)
		meta, ok, err := c.Store.LoadVaultMeta(c.ctx)
		if err != nil || !ok {
			c.PostUI(func() {
				c.VaultState.UnlockBusy = false
				c.VaultState.UnlockError = "无法读取保险箱元数据"
			})
			return
		}
		err = c.Vault.UnlockWithPassword(meta, pass)
		c.PostUI(func() {
			c.VaultState.UnlockBusy = false
			if err != nil {
				c.VaultState.UnlockError = vault.SanitizeLogText(err.Error())
				return
			}
			c.VaultState.Locked = false
			c.VaultState.DeviceUnlockFailed = false
			c.VaultState.BioGateLocked = false
			c.VaultState.UnlockError = ""
			c.LoadSyncState(c.ctx)
			c.RefreshSyncStatusAsync()
			c.onVaultUnlocked()
			c.Notify("生物识别解锁成功", false)
		})
	}()
}

func (c *Controller) SwitchToMasterPasswordAsync(pass, confirm string) {
	if c.VaultState.PassSheetBusy {
		return
	}
	if len(pass) < 6 {
		c.VaultState.PassSheetError = "主密码长度至少 6 位"
		return
	}
	if pass != confirm {
		c.VaultState.PassSheetError = "两次输入的主密码不一致"
		return
	}
	c.VaultState.PassSheetBusy = true
	c.VaultState.PassSheetError = ""
	idleSec := c.Prefs.IdleLockMinutes * 60
	wantBio := c.Prefs.BiometricUnlock
	go func() {
		_, err := c.Vault.SwitchToMasterPassword(pass, c.DataDir, idleSec, func(m vault.Meta) error {
			return c.Store.SaveVaultMeta(c.ctx, m)
		})
		var bioErr error
		if err == nil && wantBio && c.Bio != nil {
			bioErr = c.Bio.SaveMasterPass(pass)
		}
		c.PostUI(func() {
			c.VaultState.PassSheetBusy = false
			if err != nil {
				c.VaultState.PassSheetError = vault.SanitizeLogText(err.Error())
				return
			}
			c.VaultState.PassSheetOpen = false
			c.VaultState.NewMasterPass = ""
			c.VaultState.ConfirmMasterPass = ""
			if bioErr != nil {
				c.Prefs.BiometricUnlock = false
				c.SavePrefs()
				c.Notify("已启用主密码，但绑定生物识别失败："+bioErr.Error(), true)
				return
			}
			c.Notify("已启用主密码保护", false)
		})
	}()
}

func (c *Controller) SwitchToDeviceModeAsync() {
	if c.Vault.IsLocked() {
		c.Notify("请先解锁保险箱", true)
		return
	}
	go func() {
		_, err := c.Vault.SwitchToDeviceMode(c.DataDir, func(m vault.Meta) error {
			return c.Store.SaveVaultMeta(c.ctx, m)
		})
		if err == nil && c.Bio != nil {
			_ = c.Bio.ClearMasterPass()
		}
		c.PostUI(func() {
			if err != nil {
				c.Notify("切换失败："+err.Error(), true)
				return
			}
			c.Prefs.BiometricUnlock = false
			c.SavePrefs()
			c.Notify("已切换为设备密钥模式", false)
		})
	}()
}

func (c *Controller) LockVaultNow() {
	if c.Vault.Mode() == vault.ModeMasterPassword {
		c.Vault.Lock()
		c.VaultState.Locked = true
		c.syncVaultLocked()
		c.onVaultLockedUpdate()
		c.clearSensitiveUIState()
		c.Invalidate()
		return
	}
	if !c.VaultState.BioAvailable {
		c.Notify("当前设备未启用生物识别，请先设置主密码后再锁定", true)
		return
	}
	c.VaultState.BioGateLocked = true
	c.syncVaultLocked()
	c.onVaultLockedUpdate()
	c.clearSensitiveUIState()
	c.Invalidate()
}

func (c *Controller) SetBiometricMasterUnlock(enable bool, masterPass string) {
	if c.VaultState.BioBindBusy {
		return
	}
	if !enable {
		c.Prefs.BiometricUnlock = false
		c.SavePrefs()
		if c.Bio != nil {
			go func() { _ = c.Bio.ClearMasterPass() }()
		}
		c.Notify("已关闭生物识别解锁主密码", false)
		return
	}
	if masterPass == "" {
		c.Notify("请输入当前主密码以绑定生物识别", true)
		return
	}
	c.VaultState.BioBindBusy = true
	go func() {
		meta, ok, err := c.Store.LoadVaultMeta(c.ctx)
		if err != nil || !ok {
			c.PostUI(func() {
				c.VaultState.BioBindBusy = false
				c.Notify("无法验证主密码", true)
			})
			return
		}
		if err := c.Vault.UnlockWithPassword(meta, masterPass); err != nil {
			c.PostUI(func() {
				c.VaultState.BioBindBusy = false
				c.Notify("主密码不正确", true)
			})
			return
		}
		if err := c.Bio.SaveMasterPass(masterPass); err != nil {
			c.PostUI(func() {
				c.VaultState.BioBindBusy = false
				c.Notify("写入 Android Keystore 失败："+err.Error(), true)
			})
			return
		}
		c.PostUI(func() {
			c.VaultState.BioBindBusy = false
			c.Prefs.BiometricUnlock = true
			c.VaultState.CurrentMasterPass = ""
			c.SavePrefs()
			c.Notify("已开启生物识别解锁", false)
		})
	}()
}

func (c *Controller) RunBackupActionAsync() {
	if c.Vault.IsLocked() {
		c.VaultState.BackupError = "请先解锁保险箱"
		return
	}
	pass := strings.TrimSpace(c.VaultState.BackupPassphrase)
	if len(pass) < 6 {
		c.VaultState.BackupError = "备份口令至少 6 位"
		return
	}
	mode := c.VaultState.BackupMode
	c.VaultState.BackupBusy = true
	c.VaultState.BackupError = ""
	go func() {
		if mode == 0 {
			raw, err := backup.ExportBundle(c.ctx, c.Store, c.Vault, pass)
			if err != nil {
				c.PostUI(func() {
					c.VaultState.BackupBusy = false
					c.VaultState.BackupError = vault.SanitizeLogText(err.Error())
				})
				return
			}
			tmp := filepath.Join(c.DataDir, fmt.Sprintf("mewossh-backup-%s.mwb", time.Now().Format("20060102-150405")))
			if err := os.WriteFile(tmp, raw, 0o600); err != nil {
				c.PostUI(func() {
					c.VaultState.BackupBusy = false
					c.VaultState.BackupError = err.Error()
				})
				return
			}
			defer os.Remove(tmp)
			saved, saveErr := mygo.Dialog.SaveCopy(tmp, filepath.Base(tmp))
			c.PostUI(func() {
				c.VaultState.BackupBusy = false
				if saveErr != nil {
					c.VaultState.BackupError = vault.SanitizeLogText(saveErr.Error())
					return
				}
				if saved == "" {
					c.Notify("已取消导出备份", false)
					return
				}
				c.VaultState.BackupSheetOpen = false
				c.VaultState.BackupPassphrase = ""
				c.Notify("已导出加密备份包", false)
			})
			return
		}

		paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{Title: "选择 .mwb 备份文件"})
		if err != nil || len(paths) == 0 {
			c.PostUI(func() { c.VaultState.BackupBusy = false })
			return
		}
		raw, err := os.ReadFile(paths[0])
		if err != nil {
			c.PostUI(func() {
				c.VaultState.BackupBusy = false
				c.VaultState.BackupError = err.Error()
			})
			return
		}
		stats, err := backup.ImportBundle(c.ctx, c.Store, c.Vault, raw, pass)
		c.PostUI(func() {
			c.VaultState.BackupBusy = false
			if err != nil {
				c.VaultState.BackupError = vault.SanitizeLogText(err.Error())
				return
			}
			c.VaultState.BackupSheetOpen = false
			c.VaultState.BackupPassphrase = ""
			c.ReloadAllFromDB(c.ctx)
			c.Notify(fmt.Sprintf("导入完成：主机 %d / 密钥 %d / 片段 %d", stats.Connections, stats.SSHKeys, stats.Snippets), false)
		})
	}()
}

// --- Cloud Sync (MewoCloud / S3 / WebDAV) ---

func (c *Controller) cancelSyncRefresh() {
	if c.syncRefreshCancel != nil {
		c.syncRefreshCancel()
		c.syncRefreshCancel = nil
	}
	c.SyncState.SnapshotsLoading = false
}

func (c *Controller) cancelSyncOperations() {
	c.cancelSyncRefresh()
	if c.syncOpCancel != nil {
		c.syncOpCancel()
		c.syncOpCancel = nil
	}
}

func (c *Controller) beginSyncOperation() (epoch uint64, ctx context.Context, cancel context.CancelFunc) {
	c.cancelSyncOperations()
	c.syncEpoch++
	epoch = c.syncEpoch
	ctx, cancel = context.WithCancel(c.ctx)
	c.syncOpCancel = cancel
	c.SyncState.Busy = true
	return epoch, ctx, cancel
}

func (c *Controller) finishSyncOp(epoch uint64, opCtx context.Context, opCancel context.CancelFunc, fn func()) bool {
	return c.postUI(func() {
		canceled := opCtx.Err() != nil
		opCancel()
		if c.syncEpoch != epoch {
			return
		}
		c.SyncState.Busy = false
		c.syncOpCancel = nil
		if canceled || c.Vault.IsLocked() {
			return
		}
		if fn != nil {
			fn()
		}
		if c.syncAutoQueued && !c.SyncState.Busy && !c.SyncState.ConflictsOpen && !c.SyncState.ConfirmOpen && c.canAutoSync() {
			c.syncAutoQueued = false
			c.syncNowInternal(true)
		}
	})
}

func (c *Controller) syncVaultLocked() {
	c.cancelSyncOperations()
	c.cancelSyncDevices()
	c.stopAutoSyncWatcher(false)
	c.syncEpoch++
	c.CancelMobileCaptcha()
	c.syncRemote = nil
	c.syncEngine = nil
	c.SyncState.KeyUnlocked = false
	c.SyncState.KeyInitialized = false
	c.SyncState.PendingLocal = 0
	c.SyncState.Conflicts = nil
	c.SyncState.Snapshots = nil
	c.SyncState.SnapshotsLoading = false
	c.SyncState.SnapshotsError = ""
	c.SyncState.Devices = nil
	c.SyncState.DevicesOpen = false
	c.SyncState.DevicesLoading = false
	c.SyncState.DevicesError = ""
	c.SyncState.DeviceRevokingID = ""
	c.SyncState.pendingPKCE = mobileSyncPKCE{}
	c.SyncState.Busy = false
	c.SyncState.StatusText = ""
	c.SyncState.StatusIsError = false
}

func sameSyncTarget(a, b mewosync.SyncConfig) bool {
	if a.Backend != b.Backend {
		return false
	}
	switch a.Backend {
	case mewosync.BackendMewoCloud:
		return normalizeMobileSyncServer(a.MewoCloud.Endpoint) == normalizeMobileSyncServer(b.MewoCloud.Endpoint) &&
			a.MewoCloud.UserID == b.MewoCloud.UserID &&
			a.MewoCloud.AccessTokenSecretID == b.MewoCloud.AccessTokenSecretID
	case mewosync.BackendS3:
		return a.S3.Endpoint == b.S3.Endpoint &&
			a.S3.Bucket == b.S3.Bucket &&
			a.S3.Prefix == b.S3.Prefix &&
			a.S3.PathStyle == b.S3.PathStyle &&
			(a.S3.Endpoint != "" || a.S3.Region == b.S3.Region) &&
			a.S3.AccessKeyID == b.S3.AccessKeyID &&
			a.S3.SecretID == b.S3.SecretID
	case mewosync.BackendWebDAV:
		return a.WebDAV.Endpoint == b.WebDAV.Endpoint &&
			a.WebDAV.Username == b.WebDAV.Username &&
			a.WebDAV.Prefix == b.WebDAV.Prefix &&
			a.WebDAV.SecretID == b.WebDAV.SecretID
	default:
		return true
	}
}

func (c *Controller) LoadSyncState(ctx context.Context) {
	if c.Store == nil {
		return
	}
	var last SyncLastRecord
	if found, err := c.Store.GetPreference(ctx, lastSyncPreferenceKey, &last); err == nil && found {
		c.SyncState.LastRecord = last
	}
	cfg := mewosync.SyncConfig{Backend: mewosync.BackendOff, SyncIntervalSec: 60}
	_, _ = c.Store.GetPreference(ctx, mewosync.ConfigPreferenceKey, &cfg)
	if cfg.Backend == "" {
		cfg.Backend = mewosync.BackendOff
	}
	if cfg.DeviceID == "" {
		cfg.DeviceID = storage.NewID("android")
	}
	if cfg.MewoCloud.Endpoint == "" {
		cfg.MewoCloud.Endpoint = defaultMewoCloudEndpoint
	}
	prevCfg := c.SyncState.Config
	targetChanged := !sameSyncTarget(prevCfg, cfg)
	c.applySyncConfigToUI(cfg)
	if targetChanged {
		c.SyncState.KeyInitialized = false
		c.SyncState.KeyUnlocked = false
		c.SyncState.Snapshots = nil
		c.SyncState.SnapshotsLoading = false
		c.SyncState.SnapshotsError = ""
		c.SyncState.PendingLocal = 0
		c.SyncState.RemoteRev = 0
		c.SyncState.StatusText = ""
		c.SyncState.StatusIsError = false
	}
	if sState, err := c.Store.LoadSyncState(ctx); err == nil {
		if isAssociatedSyncBackend(sState.Backend) {
			c.SyncState.AssociatedBackend = sState.Backend
		} else {
			c.SyncState.AssociatedBackend = ""
		}
		c.SyncState.RemoteRev = sState.ServerRev
	}
	remote, err := c.buildSyncRemote(ctx, cfg)
	if err != nil {
		c.SyncState.StatusText = mobileSyncErrorText(cfg.Backend, err)
		c.SyncState.StatusIsError = true
	}
	c.syncRemote = remote
	if remote == nil {
		c.SyncState.KeyInitialized = false
		c.SyncState.KeyUnlocked = false
		c.SyncState.Snapshots = nil
		c.SyncState.SnapshotsLoading = false
		c.SyncState.SnapshotsError = ""
		c.SyncState.PendingLocal = 0
		if err == nil {
			c.SyncState.StatusText = ""
			c.SyncState.StatusIsError = false
		}
	}
	c.syncEngine = mewosync.NewEngine(c.Store, c.Vault, cfg, remote)
	if remote != nil && !c.Vault.IsLocked() {
		if has, hErr := c.syncEngine.HasCachedKey(ctx); hErr == nil && has {
			c.SyncState.KeyInitialized = true
			c.SyncState.KeyUnlocked = true
		} else {
			c.SyncState.KeyUnlocked = false
		}
	} else {
		c.SyncState.KeyUnlocked = false
	}
	if c.Vault.IsLocked() {
		c.SyncState.Conflicts = nil
	} else if conflicts, err := c.Store.ListSyncConflicts(ctx); err == nil {
		c.SyncState.Conflicts = conflicts
	}
}

type sealedSyncWrappingKey struct {
	Nonce      []byte `json:"nonce"`
	Ciphertext []byte `json:"ciphertext"`
}

func normalizeMobileSyncServer(server string) string {
	server = strings.TrimRight(strings.TrimSpace(server), "/")
	if server == "" {
		server = defaultMewoCloudEndpoint
	}
	return strings.TrimSuffix(server, "/api/v1")
}

func mobileSyncWrappingKeyID(cfg mewosync.SyncConfig) string {
	parts := []string{string(cfg.Backend)}
	switch cfg.Backend {
	case mewosync.BackendMewoCloud:
		parts = append(parts, normalizeMobileSyncServer(cfg.MewoCloud.Endpoint), cfg.MewoCloud.UserID)
	case mewosync.BackendS3:
		s := cfg.S3
		region := ""
		if s.Endpoint == "" {
			region = s.Region
		}
		parts = append(parts, s.Endpoint, s.Bucket, s.Prefix, region, fmt.Sprint(s.PathStyle))
	case mewosync.BackendWebDAV:
		w := cfg.WebDAV
		parts = append(parts, w.Endpoint, w.Username, w.Prefix)
	}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return "mewossh.sync.wrap." + base64.RawURLEncoding.EncodeToString(digest[:])
}

func mobileSyncCredentialKey(credential string, cfg mewosync.SyncConfig) string {
	if credential == "" {
		return ""
	}
	password := []byte(credential)
	defer clear(password)
	mac := hmac.New(sha256.New, password)
	domain := "mewossh.sync.wrap.v1\x00" + string(cfg.Backend)
	if cfg.Backend == mewosync.BackendMewoCloud {
		domain += "\x00" + cfg.MewoCloud.UserID
	}
	mac.Write([]byte(domain))
	out := mac.Sum(nil)
	defer clear(out)
	return base64.RawURLEncoding.EncodeToString(out)
}

func (c *Controller) readSyncSecret(ctx context.Context, id string, kind core.SecretKind) (string, error) {
	if id == "" {
		return "", nil
	}
	b, err := c.Store.GetSecret(ctx, c.Vault, id, kind)
	defer clear(b)
	return string(b), err
}

func (c *Controller) readSyncWrappingKey(ctx context.Context, id string) (string, error) {
	var entry sealedSyncWrappingKey
	found, err := c.Store.GetPreference(ctx, id, &entry)
	if err != nil {
		var synErr *json.SyntaxError
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &synErr) || errors.As(err, &typeErr) {
			_ = c.Store.DeletePreference(ctx, id)
			return "", nil
		}
		return "", err
	}
	if !found {
		return "", nil
	}
	raw, err := c.Vault.Open(id, core.SecretSyncKeyMaterial, entry.Nonce, entry.Ciphertext)
	defer clear(raw)
	if err != nil {
		if !errors.Is(err, vault.ErrVaultLocked) && !c.Vault.IsLocked() {
			_ = c.Store.DeletePreference(ctx, id)
			return "", nil
		}
		return "", err
	}
	return string(raw), nil
}

func (c *Controller) saveSyncWrappingKey(ctx context.Context, id, value string) error {
	raw := []byte(value)
	defer clear(raw)
	nonce, ciphertext, err := c.Vault.Seal(id, core.SecretSyncKeyMaterial, raw)
	if err != nil {
		return err
	}
	return c.Store.SetPreference(ctx, id, sealedSyncWrappingKey{Nonce: nonce, Ciphertext: ciphertext})
}

func (c *Controller) prepareSyncKey(ctx context.Context, cfg mewosync.SyncConfig, eng *mewosync.Engine,
	accountPassword string) (initialized, unlocked bool, err error) {
	id := mobileSyncWrappingKeyID(cfg)
	candidate := mobileSyncCredentialKey(accountPassword, cfg)
	var saved string
	if candidate != "" {
		saved, err = c.readSyncWrappingKey(ctx, id)
		if err != nil {
			return false, false, err
		}
		if saved == "" {
			if err := c.saveSyncWrappingKey(ctx, id, candidate); err != nil {
				return false, false, err
			}
			saved = candidate
		}
	}
	initialized, unlocked, err = eng.KeyStatus(ctx)
	if err != nil || unlocked {
		return initialized, unlocked, err
	}
	if candidate == "" {
		saved, err = c.readSyncWrappingKey(ctx, id)
		if err != nil {
			return initialized, false, err
		}
		var credential string
		switch cfg.Backend {
		case mewosync.BackendS3:
			credential, err = c.readSyncSecret(ctx, cfg.S3.SecretID, core.SecretSyncS3Secret)
		case mewosync.BackendWebDAV:
			credential, err = c.readSyncSecret(ctx, cfg.WebDAV.SecretID, core.SecretSyncWebDAVPass)
		}
		if err != nil {
			return initialized, false, err
		}
		candidate = mobileSyncCredentialKey(credential, cfg)
	}
	if !initialized {
		state, err := c.Store.LoadSyncState(ctx)
		if err != nil {
			return false, false, err
		}
		if state.Backend != string(mewosync.BackendOff) {
			return false, false, errors.New("sync: 远端同步凭据缺失，请检查原同步服务")
		}
		if saved == "" {
			saved = candidate
			if saved == "" {
				saved = rand.Text()
			}
			if err := c.saveSyncWrappingKey(ctx, id, saved); err != nil {
				return false, false, err
			}
		}
		if _, err := eng.Initialize(ctx, saved); !errors.Is(err, mewosync.ErrRemoteConflict) {
			return err == nil, err == nil, err
		}
	}
	for _, material := range []string{saved, candidate} {
		if material == "" {
			continue
		}
		err := eng.UnlockWithPassphrase(ctx, material)
		if err == nil {
			if material != saved {
				err = c.saveSyncWrappingKey(ctx, id, material)
			}
			return true, true, err
		}
		if !errors.Is(err, mewosync.ErrUnlockFailed) {
			return true, false, err
		}
		if saved == candidate {
			break
		}
	}
	return true, false, mewosync.ErrSyncKeyLocked
}

func mobileSyncErrorText(backend mewosync.BackendMode, err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, mewosync.ErrSyncKeyLocked), errors.Is(err, mewosync.ErrUnlockFailed):
		if backend == mewosync.BackendMewoCloud {
			return "当前设备缺少账号同步凭据，请退出后使用邮箱与密码重新登录"
		}
		return "当前设备缺少原同步凭据，请重新填写存储密钥或检查远端配置"
	case errors.Is(err, mewosync.ErrUnauthorized):
		if backend == mewosync.BackendMewoCloud {
			return "MewoCloud 登录已失效，请退出后重新登录"
		}
		return "远端认证已失效，请检查凭据后重试"
	case errors.Is(err, context.DeadlineExceeded):
		return "同步请求超时，请检查网络后重试"
	case errors.Is(err, vault.ErrVaultLocked):
		return "请先解锁保险箱"
	}
	msg := vault.SanitizeLogText(err.Error())
	return strings.TrimPrefix(msg, "sync: ")
}

func (c *Controller) bindMewoCloudRefresh(cloud *mewosync.MewoCloudProvider, m mewosync.MewoCloudConfig) {
	cloud.SetRefreshCallback(func(rCtx context.Context, sess mewosync.AuthSession) error {
		persistCtx, cancel := context.WithTimeout(context.WithoutCancel(rCtx), 5*time.Second)
		defer cancel()
		r := []byte(sess.RefreshToken)
		defer clear(r)
		a := []byte(sess.AccessToken)
		defer clear(a)
		// Persist rotated refresh token first to prevent losing session on interruption.
		_, err1 := c.Store.PutSecret(persistCtx, c.Vault, m.RefreshTokenSecretID, core.SecretSyncRefreshToken, r)
		_, err2 := c.Store.PutSecret(persistCtx, c.Vault, m.AccessTokenSecretID, core.SecretSyncAccessToken, a)
		return errors.Join(err1, err2)
	})
}

func (c *Controller) applySyncConfigToUI(cfg mewosync.SyncConfig) {
	st := &c.SyncState
	st.Config = cfg
	st.AuthEndpoint = cfg.MewoCloud.Endpoint
	st.SignedIn = cfg.MewoCloud.AccessTokenSecretID != "" && cfg.MewoCloud.UserEmail != ""
	st.UserEmail = cfg.MewoCloud.UserEmail
	st.S3Endpoint = cfg.S3.Endpoint
	st.S3Region = cfg.S3.Region
	st.S3Bucket = cfg.S3.Bucket
	st.S3Prefix = cfg.S3.Prefix
	st.S3AccessKey = cfg.S3.AccessKeyID
	st.S3PathStyle = cfg.S3.PathStyle
	st.WebDAVURL = cfg.WebDAV.Endpoint
	st.WebDAVUser = cfg.WebDAV.Username
}

func (c *Controller) buildSyncRemote(ctx context.Context, cfg mewosync.SyncConfig) (mewosync.RemoteProvider, error) {
	if c.Vault.IsLocked() {
		return nil, nil
	}
	switch cfg.Backend {
	case mewosync.BackendMewoCloud:
		m := cfg.MewoCloud
		if m.AccessTokenSecretID == "" || m.RefreshTokenSecretID == "" {
			return nil, nil
		}
		acc, err := c.Store.GetSecret(ctx, c.Vault, m.AccessTokenSecretID, core.SecretSyncAccessToken)
		if err != nil {
			return nil, err
		}
		defer clear(acc)
		ref, err := c.Store.GetSecret(ctx, c.Vault, m.RefreshTokenSecretID, core.SecretSyncRefreshToken)
		if err != nil {
			return nil, err
		}
		defer clear(ref)
		ep := normalizeMobileSyncServer(m.Endpoint)
		cloud, err := mewosync.NewMewoCloudProvider(ep, nil)
		if err != nil {
			return nil, err
		}
		cloud.SetSession(mewosync.AuthSession{
			AccessToken:  string(acc),
			RefreshToken: string(ref),
			DeviceID:     m.DeviceID,
			User:         mewosync.AccountUser{ID: m.UserID, Email: m.UserEmail},
		})
		c.bindMewoCloudRefresh(cloud, m)
		return cloud, nil
	case mewosync.BackendS3:
		s3 := cfg.S3
		if s3.Bucket == "" || s3.SecretID == "" {
			return nil, nil
		}
		sec, err := c.Store.GetSecret(ctx, c.Vault, s3.SecretID, core.SecretSyncS3Secret)
		if err != nil {
			return nil, err
		}
		s3.SecretKey = string(sec)
		clear(sec)
		return mewosync.NewS3Provider(s3, cfg.DeviceID, nil)
	case mewosync.BackendWebDAV:
		dav := cfg.WebDAV
		if dav.Endpoint == "" {
			return nil, nil
		}
		if dav.SecretID != "" {
			pw, err := c.Store.GetSecret(ctx, c.Vault, dav.SecretID, core.SecretSyncWebDAVPass)
			if err != nil {
				return nil, err
			}
			dav.Password = string(pw)
			clear(pw)
		}
		return mewosync.NewWebDAVProvider(dav, cfg.DeviceID, nil)
	default:
		return nil, nil
	}
}

func (c *Controller) RefreshSyncStatusAsync() {
	c.refreshSyncStatusAsync(false)
}

func (c *Controller) RefreshSnapshotsAsync() {
	c.refreshSyncStatusAsync(true)
}

func (c *Controller) refreshSyncStatusAsync(interactive bool) {
	if c.SyncState.Busy || c.syncEngine == nil || c.syncRemote == nil || c.IsLockScreenVisible() {
		return
	}
	c.cancelSyncRefresh()
	epoch := c.syncEpoch
	eng := c.syncEngine
	cfg := c.SyncState.Config
	timeout := c.syncRefreshTimeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	if interactive {
		c.SyncState.SnapshotsLoading = true
		c.SyncState.SnapshotsError = ""
	}
	refreshCtx, refreshCancel := context.WithCancel(c.ctx)
	c.syncRefreshCancel = refreshCancel
	go func() {
		posted := false
		defer func() {
			if !posted {
				refreshCancel()
			}
		}()
		var (
			inited, unlocked bool
			keyErr           error
			pending          int
			conflicts        []storage.SyncConflict
			conflictsErr     error
			snaps            []mewosync.SnapshotMeta
			snapsErr         error
			snapsOK          bool
			sState           storage.SyncState
			sStateErr        error
			workErr          error
			aborted          bool
		)
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			workCtx, workCancel := context.WithTimeout(refreshCtx, timeout)
			defer workCancel()
			if refreshCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			inited, unlocked, keyErr = c.prepareSyncKey(workCtx, cfg, eng, "")
			if refreshCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			if unlocked && workCtx.Err() == nil {
				pending, _ = eng.PendingLocalChanges(workCtx)
			}
			if workCtx.Err() == nil {
				conflicts, conflictsErr = eng.ListConflicts(workCtx)
			}
			if unlocked && workCtx.Err() == nil {
				snaps, snapsErr = eng.ListSnapshots(workCtx)
				snapsOK = snapsErr == nil
			}
			if workCtx.Err() == nil {
				sState, sStateErr = c.Store.LoadSyncState(workCtx)
			}
			workErr = workCtx.Err()
		}()
		if aborted || refreshCtx.Err() != nil {
			return
		}
		posted = c.postUI(func() {
			canceled := refreshCtx.Err() != nil
			refreshCancel()
			if canceled || c.syncEpoch != epoch || c.syncEngine != eng || c.IsLockScreenVisible() {
				return
			}
			c.syncRefreshCancel = nil
			c.SyncState.SnapshotsLoading = false
			if keyErr == nil || errors.Is(keyErr, mewosync.ErrSyncKeyLocked) {
				c.SyncState.KeyInitialized = inited
				c.SyncState.KeyUnlocked = unlocked
			}
			if sStateErr == nil && workErr == nil {
				if isAssociatedSyncBackend(sState.Backend) {
					c.SyncState.AssociatedBackend = sState.Backend
				} else {
					c.SyncState.AssociatedBackend = ""
				}
				c.SyncState.RemoteRev = sState.ServerRev
			}
			if unlocked && workErr == nil {
				c.SyncState.PendingLocal = pending
			}
			if conflictsErr == nil && workErr == nil {
				c.SyncState.Conflicts = conflicts
			}
			if snapsOK {
				c.SyncState.Snapshots = snaps
				c.SyncState.SnapshotsError = ""
			} else if interactive || c.SyncState.SnapshotsOpen {
				snapFail := snapsErr
				if snapFail == nil {
					snapFail = keyErr
				}
				if snapFail == nil {
					snapFail = workErr
				}
				if snapFail != nil {
					c.SyncState.SnapshotsError = mobileSyncErrorText(cfg.Backend, snapFail)
				}
			}
			if keyErr == nil && workErr == nil && len(c.SyncState.Conflicts) == 0 {
				if !c.SyncState.StatusIsError ||
					(unlocked && c.SyncState.StatusText == mobileSyncErrorText(cfg.Backend, mewosync.ErrSyncKeyLocked)) {
					c.SyncState.StatusText = ""
					c.SyncState.StatusIsError = false
				}
			}
		})
	}()
}

func (c *Controller) SwitchSyncBackendAsync(mode mewosync.BackendMode) {
	if c.SyncState.Busy {
		return
	}
	cfg := c.SyncState.Config
	if cfg.Backend == mode {
		return
	}
	c.stopAutoSyncWatcher(false)
	c.cancelSyncDevices()
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var err error
		var errPrefix string
		aborted := false
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil {
				aborted = true
				return
			}
			// Inspect persisted sync_state.backend so switching A -> Off -> B still
			// triggers conflict-protected ResetSyncTracking.
			sState, loadErr := c.Store.LoadSyncState(opCtx)
			if loadErr != nil {
				err = loadErr
				errPrefix = "读取同步状态失败："
				return
			}
			if mode != mewosync.BackendOff && isAssociatedSyncBackend(sState.Backend) && sState.Backend != string(mode) {
				if resetErr := c.Store.ResetSyncTracking(opCtx); resetErr != nil {
					err = resetErr
					errPrefix = "切换同步后端失败（请先处理未决冲突）："
					return
				}
			}
			cfg.Backend = mode
			if saveErr := c.Store.SetPreference(opCtx, mewosync.ConfigPreferenceKey, cfg); saveErr != nil {
				err = saveErr
				errPrefix = "保存同步模式失败："
				return
			}
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if err != nil {
				c.Notify(errPrefix+mobileSyncErrorText(mode, err), true)
				return
			}
			c.LoadSyncState(c.ctx)
			c.reconcileAutoSyncWatcher()
			c.RefreshSyncStatusAsync()
			c.Notify(c.tr("已切换同步后端"), false)
		})
	}()
}

// DetachSyncAsync unlinks the current sync tracking cursor (blocked if unresolved conflicts exist).
func (c *Controller) DetachSyncAsync() {
	if c.SyncState.Busy {
		return
	}
	cfg := c.SyncState.Config
	c.stopAutoSyncWatcher(false)
	c.cancelSyncDevices()
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var err error
		var errPrefix string
		aborted := false
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil {
				aborted = true
				return
			}
			if resetErr := c.Store.ResetSyncTracking(opCtx); resetErr != nil {
				err = resetErr
				errPrefix = "解除关联失败（请先处理冲突）："
				return
			}
			cfg.Backend = mewosync.BackendOff
			if saveErr := c.Store.SetPreference(opCtx, mewosync.ConfigPreferenceKey, cfg); saveErr != nil {
				err = saveErr
				errPrefix = "保存同步配置失败："
				return
			}
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if err != nil {
				c.Notify(errPrefix+mobileSyncErrorText(cfg.Backend, err), true)
				return
			}
			c.LoadSyncState(c.ctx)
			c.reconcileAutoSyncWatcher()
			c.Notify(c.tr("已解除云端同步关联"), false)
		})
	}()
}

// RequestSyncConfirm opens a two-step confirmation sheet for destructive sync operations.
func (c *Controller) RequestSyncConfirm(kind, title, message, targetID string) {
	c.SyncState.ConfirmActionKind = kind
	c.SyncState.ConfirmTitle = title
	c.SyncState.ConfirmMessage = message
	c.SyncState.ConfirmTargetID = targetID
	c.SyncState.ConfirmOpen = true
}

// ExecuteConfirmedSyncAction runs the confirmed high-risk sync operation.
func (c *Controller) ExecuteConfirmedSyncAction() {
	kind := c.SyncState.ConfirmActionKind
	target := c.SyncState.ConfirmTargetID
	c.SyncState.ConfirmOpen = false
	switch kind {
	case "use_all_remote":
		c.ResolveAllSyncConflictsAsync(mewosync.ResolveUseRemote)
	case "restore_snapshot":
		c.RestoreSyncSnapshotAsync(target)
	case "detach":
		c.DetachSyncAsync()
	case "revoke_device":
		c.RevokeSyncDeviceAsync(target)
	}
}

func (c *Controller) authBrowser() func(string) error {
	if c.openAuthURL != nil {
		return c.openAuthURL
	}
	return mygo.Shell.OpenExternal
}

func (c *Controller) mewoCloudEndpoint() string {
	return normalizeMobileSyncServer(c.SyncState.AuthEndpoint)
}

func (c *Controller) mobileDeviceName() string {
	if hn, err := os.Hostname(); err == nil && hn != "" {
		return "Android-" + hn
	}
	return "Android"
}

func validMobileAuthEmail(value string) bool {
	email := strings.TrimSpace(value)
	if len(email) > 254 || strings.ContainsAny(email, "<>") || strings.IndexFunc(email, unicode.IsSpace) >= 0 {
		return false
	}
	addr, err := mail.ParseAddress(email)
	return err == nil && addr.Name == "" && addr.Address == email
}

func mobileCloudAuthError(err error) string {
	var status *mewosync.HTTPError
	if errors.As(err, &status) {
		switch status.Code {
		case "email_not_verified", "email_verification_required":
			return "请先验证邮箱"
		case "captcha_required":
			return "请完成安全验证后再试"
		case "captcha_failed":
			return "安全验证失败，请重试"
		case "cooldown_active":
			return "验证码已发送，请稍后重试"
		case "invalid_verification_code", "verification_code_expired":
			return "验证码有误或已过期"
		case "verification_attempts_exceeded":
			return "尝试次数过多，请重新发送验证码"
		case "email_delivery_failed":
			return "验证码发送失败，请重试"
		case "cloudflare_challenge":
			return "云端接口被 Cloudflare 人机校验拦截（HTTP 403），请在服务端放行 /api/v1/* 或切换网络后重试"
		}
		switch status.StatusCode {
		case http.StatusConflict:
			return "该邮箱已注册，请直接登录"
		case http.StatusUnauthorized:
			return "邮箱或密码错误"
		case http.StatusForbidden:
			return "云端服务拒绝访问（HTTP 403），请检查服务端防护配置"
		case http.StatusBadRequest:
			if msg := strings.TrimSpace(status.ServerMessage); msg != "" {
				return msg
			}
			return "请求参数有误，请检查邮箱、密码或验证码格式"
		default:
			return fmt.Sprintf("云端认证服务暂不可用（HTTP %d），请稍后重试", status.StatusCode)
		}
	}
	switch {
	case errors.Is(err, vault.ErrVaultLocked):
		return "请先解锁保险箱"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, mewosync.ErrRemoteUnavailable):
		return "无法连接云端服务，请检查网络后重试"
	default:
		return vault.SanitizeLogText(err.Error())
	}
}

// CancelMobileCaptcha cancels any in-app or browser Geetest verification wait.
func (c *Controller) CancelMobileCaptcha() {
	if c.SyncState.AuthCaptcha != nil {
		c.SyncState.AuthCaptcha.cancel()
		c.SyncState.AuthCaptcha = nil
	}
	if c.SyncState.AuthInAppCaptcha != nil {
		if c.SyncState.AuthInAppCaptcha.cancel != nil {
			c.SyncState.AuthInAppCaptcha.cancel()
		}
		c.SyncState.AuthInAppCaptcha.session.Close()
		c.SyncState.AuthInAppCaptcha = nil
	}
}

func (c *Controller) canOpenInAppCaptcha() bool {
	return c.openInAppCaptcha != nil || geetest.Available(c.Win)
}

// OpenMewoCloudAuthSheet opens the MewoCloud sign-in/register sheet and fetches /auth/config.
func (c *Controller) OpenMewoCloudAuthSheet(register bool) {
	st := &c.SyncState
	c.CancelMobileCaptcha()
	st.pendingPKCE = mobileSyncPKCE{}
	st.AuthSheetOpen = true
	st.AuthRegister = register
	st.AuthPassword = ""
	st.AuthConfirmPass = ""
	st.AuthCode = ""
	st.AuthNeedsVerify = false
	st.AuthCooldownUntil = time.Time{}
	st.AuthError = ""
	c.LoadMewoCloudAuthConfigAsync()
}

// LoadMewoCloudAuthConfigAsync fetches public auth configuration (Geetest, email verification, OAuth).
func (c *Controller) LoadMewoCloudAuthConfigAsync() {
	st := &c.SyncState
	if st.AuthConfigLoading {
		return
	}
	ep := c.mewoCloudEndpoint()
	st.AuthConfigLoading = true
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 8*time.Second)
		defer cancel()
		var cfg mewosync.AuthConfig
		cloud, err := mewosync.NewMewoCloudProvider(ep, nil)
		if err == nil {
			cfg, err = cloud.GetAuthConfig(ctx)
		}
		c.PostUI(func() {
			c.SyncState.AuthConfigLoading = false
			if err == nil {
				c.SyncState.AuthConfig = cfg
			} else if !errors.Is(err, mewosync.ErrRemoteNotFound) {
				c.SyncState.AuthError = mobileCloudAuthError(err)
			}
		})
	}()
}

// SendMewoCloudEmailCodeAsync sends a verification code, triggering Geetest first if required.
func (c *Controller) SendMewoCloudEmailCodeAsync() {
	c.submitMobileAuthAction("send_code", "")
}

// SubmitMewoCloudAuthAsync logs in or registers on MewoCloud, triggering Geetest first if required.
func (c *Controller) SubmitMewoCloudAuthAsync() {
	action := "login"
	if c.SyncState.AuthRegister {
		action = "register"
	}
	c.submitMobileAuthAction(action, "")
}

func (c *Controller) submitMobileAuthAction(action, ticket string) {
	var captcha *mewosync.CaptchaPayload
	if ticket != "" {
		captcha = &mewosync.CaptchaPayload{Ticket: ticket}
	}
	c.submitMobileAuthActionWithCaptcha(action, captcha)
}

func (c *Controller) submitMobileAuthActionWithCaptcha(action string, captcha *mewosync.CaptchaPayload) {
	st := &c.SyncState
	if st.Busy || st.AuthSendingCode || st.AuthConfigLoading || st.AuthCaptcha != nil || st.AuthInAppCaptcha != nil {
		return
	}
	if action != "send_code" && c.Vault.IsLocked() {
		st.AuthError = "请先解锁保险箱"
		return
	}
	email := strings.TrimSpace(st.AuthEmail)
	if !validMobileAuthEmail(email) {
		st.AuthError = "请输入有效的邮箱地址"
		return
	}
	if action == "send_code" {
		if time.Now().Before(st.AuthCooldownUntil) {
			return
		}
	} else {
		isReg := action == "register"
		if isReg && utf8.RuneCountInString(st.AuthPassword) < 8 {
			st.AuthError = "密码至少需要 8 个字符"
			return
		}
		if !isReg && st.AuthPassword == "" {
			st.AuthError = "请输入密码"
			return
		}
		if isReg && st.AuthConfirmPass != st.AuthPassword {
			st.AuthError = "两次输入的密码不一致"
			return
		}
		code := strings.TrimSpace(st.AuthCode)
		needCode := st.AuthNeedsVerify || (isReg && st.AuthConfig.EmailVerification.Required) || code != ""
		if needCode && (len(code) != 6 || strings.Trim(code, "0123456789") != "") {
			st.AuthError = "请输入 6 位邮箱验证码"
			return
		}
	}
	st.AuthError = ""
	st.pendingPKCE = mobileSyncPKCE{}

	if st.AuthConfig.Geetest.Enabled && captcha == nil {
		c.startMobileCaptchaForAction(action)
		return
	}
	if action == "send_code" {
		purpose := "login"
		if st.AuthRegister {
			purpose = "register"
		}
		c.sendMobileEmailCode(email, purpose, captcha)
		return
	}
	c.runMobileDirectAuth(action == "register", email, st.AuthPassword, strings.TrimSpace(st.AuthName), strings.TrimSpace(st.AuthCode), captcha)
}

func (c *Controller) startMobileCaptchaForAction(action string) {
	if c.canOpenInAppCaptcha() {
		if strings.TrimSpace(c.SyncState.AuthConfig.Geetest.CaptchaID) != "" {
			c.beginMobileInAppCaptcha(action)
			return
		}
		c.fetchMobileConfigAndBeginCaptcha(action)
		return
	}
	c.beginMobileCaptcha(action)
}

func (c *Controller) fetchMobileConfigAndBeginCaptcha(action string) {
	c.CancelMobileCaptcha()
	ep := c.mewoCloudEndpoint()
	timeout := c.mobileAuthTimeout
	if timeout <= 0 {
		timeout = 8 * time.Second
	}
	ctx, cancel := context.WithTimeout(c.ctx, timeout)
	wait := &mobileInAppCaptcha{action: action, cancel: cancel}
	c.SyncState.AuthInAppCaptcha = wait
	c.SyncState.AuthError = ""
	go func() {
		var cfg mewosync.AuthConfig
		cloud, err := mewosync.NewMewoCloudProvider(ep, nil)
		if err == nil {
			cfg, err = cloud.GetAuthConfig(ctx)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return
		}
		if !c.postUI(func() {
			cancel()
			if c.SyncState.AuthInAppCaptcha != wait {
				return
			}
			c.CancelMobileCaptcha()
			if err == nil && strings.TrimSpace(cfg.Geetest.CaptchaID) != "" {
				c.SyncState.AuthConfig = cfg
				c.beginMobileInAppCaptcha(action)
				return
			}
			if err == nil || errors.Is(err, mewosync.ErrRemoteNotFound) {
				c.beginMobileCaptcha(action)
				return
			}
			c.SyncState.AuthError = mobileCloudAuthError(err)
		}) {
			cancel()
		}
	}()
}

func (c *Controller) beginMobileInAppCaptcha(action string) {
	c.CancelMobileCaptcha()
	p := c.ActivePalette()
	opts := geetest.Options{
		CaptchaID:   strings.TrimSpace(c.SyncState.AuthConfig.Geetest.CaptchaID),
		OriginURL:   c.mewoCloudEndpoint(),
		Dark:        p.Dark,
		Background:  geetest.ColorHex(p.Island),
		TextColor:   geetest.ColorHex(p.TextPrimary),
		MutedColor:  geetest.ColorHex(p.TextSecondary),
		AccentColor: geetest.ColorHex(p.Accent),
		Language:    "zho",
	}
	wait := &mobileInAppCaptcha{action: action}
	onResult := func(res geetest.Result) {
		c.PostUI(func() {
			if c.SyncState.AuthInAppCaptcha != wait {
				return
			}
			c.CancelMobileCaptcha()
			switch res.Outcome {
			case geetest.OutcomeSuccess:
				c.submitMobileAuthActionWithCaptcha(wait.action, res.Payload)
			case geetest.OutcomeCanceled:
				// User dismissed the in-app verification cleanly.
			case geetest.OutcomeError:
				msg := strings.TrimSpace(res.Message)
				if msg == "" {
					msg = "安全验证加载失败，请检查网络后重试"
				}
				c.SyncState.AuthError = msg
			}
		})
	}
	var (
		sess *geetest.Session
		err  error
	)
	if c.openInAppCaptcha != nil {
		sess, err = c.openInAppCaptcha(opts, onResult)
	} else {
		sess, err = geetest.Open(c.Win, opts, onResult)
	}
	if err != nil {
		c.beginMobileCaptcha(action)
		return
	}
	wait.session = sess
	c.SyncState.AuthInAppCaptcha = wait
	c.Invalidate()
}

func (c *Controller) sendMobileEmailCode(email, purpose string, captcha *mewosync.CaptchaPayload) {
	ep := c.mewoCloudEndpoint()
	c.SyncState.AuthSendingCode = true
	c.SyncState.AuthError = ""
	go func() {
		ctx, cancel := context.WithTimeout(c.ctx, 15*time.Second)
		defer cancel()
		var resp mewosync.EmailCodeResponse
		cloud, err := mewosync.NewMewoCloudProvider(ep, nil)
		if err == nil {
			resp, err = cloud.SendEmailCode(ctx, email, purpose, captcha)
		}
		c.PostUI(func() {
			c.SyncState.AuthSendingCode = false
			if err != nil {
				var status *mewosync.HTTPError
				if errors.As(err, &status) {
					switch status.Code {
					case "captcha_required", "captcha_failed":
						c.SyncState.AuthConfig.Geetest.Enabled = true
						if captcha == nil && c.SyncState.AuthSheetOpen {
							c.startMobileCaptchaForAction("send_code")
							return
						}
					case "cooldown_active":
						c.SyncState.AuthCooldownUntil = time.Now().Add(time.Minute)
					}
				}
				c.SyncState.AuthError = mobileCloudAuthError(err)
				return
			}
			if !resp.Sent || resp.DeliveryStatus == "failed" {
				c.SyncState.AuthError = "验证码发送失败，请重试"
				return
			}
			cooldown := resp.CooldownSec
			if cooldown <= 0 {
				cooldown = 60
			}
			c.SyncState.AuthCooldownUntil = time.Now().Add(time.Duration(cooldown) * time.Second)
			c.SyncState.AuthNeedsVerify = true
			c.Notify("验证码已发送至邮箱", false)
		})
	}()
}

func (c *Controller) beginMobileCaptcha(action string) {
	c.CancelMobileCaptcha()
	ep := c.mewoCloudEndpoint()
	ctx, cancel := context.WithTimeout(c.ctx, 3*time.Minute)
	wait := &mobileCaptchaWait{action: action, ctx: ctx, cancel: cancel}
	c.SyncState.AuthCaptcha = wait
	c.SyncState.AuthError = ""
	go func() {
		cloud, err := mewosync.NewMewoCloudProvider(ep, nil)
		var ch mewosync.CaptchaChallenge
		if err == nil {
			ch, err = cloud.CreateCaptchaChallenge(ctx, action)
		}
		if err != nil {
			c.finishMobileCaptchaError(wait, err)
			return
		}
		id := ch.ChallengeID
		if !c.postUI(func() {
			if c.SyncState.AuthCaptcha == wait && ctx.Err() == nil {
				wait.challengeID = id
				c.ReopenMobileCaptchaPage()
			}
		}) {
			cancel()
			return
		}
		ticker := time.NewTicker(1500 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				c.finishMobileCaptchaError(wait, ctx.Err())
				return
			case <-ticker.C:
				status, err := cloud.GetCaptchaStatus(ctx, id)
				switch {
				case ctx.Err() != nil:
					c.finishMobileCaptchaError(wait, ctx.Err())
					return
				case errors.Is(err, mewosync.ErrRemoteUnavailable):
					continue
				case err != nil:
					c.finishMobileCaptchaError(wait, err)
					return
				case status.Status == "expired" || status.Status == "failed":
					c.finishMobileCaptchaError(wait, context.DeadlineExceeded)
					return
				case status.Status == "verified" && strings.TrimSpace(status.Ticket) != "":
					ticket := strings.TrimSpace(status.Ticket)
					if !c.postUI(func() {
						if c.SyncState.AuthCaptcha == wait {
							c.acceptMobileCaptchaTicket(id, ticket)
						}
					}) {
						cancel()
					}
					return
				}
			}
		}
	}()
}

// ReopenMobileCaptchaPage opens the active Geetest verification challenge in the phone's browser.
func (c *Controller) ReopenMobileCaptchaPage() {
	wait := c.SyncState.AuthCaptcha
	if wait == nil || wait.challengeID == "" {
		return
	}
	target := c.mewoCloudEndpoint() + "/auth/captcha?" + url.Values{"challenge": {wait.challengeID}}.Encode()
	open := c.authBrowser()
	c.SyncState.AuthError = ""
	go func() {
		if wait.ctx.Err() == nil && open(target) != nil {
			c.PostUI(func() {
				if c.SyncState.AuthCaptcha == wait {
					c.SyncState.AuthError = "无法打开浏览器，请重新打开验证页"
				}
			})
		}
	}()
}

func (c *Controller) finishMobileCaptchaError(wait *mobileCaptchaWait, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	if !c.postUI(func() {
		if c.SyncState.AuthCaptcha == wait {
			c.CancelMobileCaptcha()
			if errors.Is(err, context.DeadlineExceeded) {
				c.SyncState.AuthError = "安全验证已过期，请重试"
			} else {
				c.SyncState.AuthError = mobileCloudAuthError(err)
			}
		}
	}) {
		wait.cancel()
	}
}

func (c *Controller) acceptMobileCaptchaTicket(id, ticket string) bool {
	wait := c.SyncState.AuthCaptcha
	if wait == nil {
		return false
	}
	if !c.SyncState.AuthSheetOpen {
		c.CancelMobileCaptcha()
		return false
	}
	if id == "" || wait.challengeID != id || strings.TrimSpace(ticket) == "" {
		return false
	}
	if wait.ctx.Err() != nil {
		c.CancelMobileCaptcha()
		c.SyncState.AuthError = "安全验证已过期，请重试"
		return false
	}
	action := wait.action
	c.CancelMobileCaptcha()
	c.submitMobileAuthAction(action, strings.TrimSpace(ticket))
	return true
}

// StartMewoCloudBrowserLogin opens browser or OAuth sign-in using PKCE and awaits mewossh://auth/callback.
func (c *Controller) StartMewoCloudBrowserLogin(provider string) {
	if provider != "" && provider != "github" && provider != "google" {
		return
	}
	if c.SyncState.Busy || c.Vault.IsLocked() {
		return
	}
	ep := c.mewoCloudEndpoint()
	device := c.mobileDeviceName()
	open := c.authBrowser()
	c.CancelMobileCaptcha()
	c.SyncState.AuthPassword = ""
	c.SyncState.AuthConfirmPass = ""
	c.SyncState.AuthCode = ""
	c.SyncState.AuthError = ""
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		verifier, challenge, state, err := mewosync.GeneratePKCE()
		if opCtx.Err() != nil {
			return
		}
		if err != nil {
			posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
				c.SyncState.AuthError = mobileCloudAuthError(err)
			})
			return
		}
		query := url.Values{
			"state":          {state},
			"code_challenge": {challenge},
			"device_name":    {device},
			"os":             {runtime.GOOS},
		}
		next := "/auth/desktop?" + query.Encode()
		target := ep + next
		if provider != "" {
			target = ep + "/api/v1/auth/oauth/" + provider + "/start?" + url.Values{"next": {next}}.Encode()
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			c.SyncState.pendingPKCE = mobileSyncPKCE{
				verifier:   verifier,
				state:      state,
				serverURL:  ep,
				deviceName: device,
				expires:    time.Now().Add(10 * time.Minute),
			}
			go func() {
				if open(target) != nil {
					c.PostUI(func() {
						if c.syncEpoch != epoch || c.Vault.IsLocked() || c.SyncState.pendingPKCE.state != state {
							return
						}
						c.SyncState.pendingPKCE = mobileSyncPKCE{}
						c.SyncState.AuthError = "无法打开浏览器，请使用邮箱登录"
					})
				} else {
					c.PostUI(func() {
						if c.syncEpoch != epoch || c.Vault.IsLocked() || c.SyncState.pendingPKCE.state != state {
							return
						}
						c.Notify("请在浏览器中完成授权", false)
					})
				}
			}()
		})
	}()
}

// HandleDeepLinkURL processes mewossh://auth/captcha and mewossh://auth/callback redirects on Android.
func (c *Controller) HandleDeepLinkURL(rawURL string) {
	if len(rawURL) > 8192 {
		return
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "mewossh" || u.Host != "auth" ||
		u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return
	}
	if u.EscapedPath() == "/captcha" {
		if len(query["challenge"]) == 1 && len(query["ticket"]) == 1 {
			challenge, ticket := query.Get("challenge"), query.Get("ticket")
			c.PostUI(func() {
				c.acceptMobileCaptchaTicket(challenge, ticket)
			})
		}
		return
	}
	if u.EscapedPath() != "/callback" || len(query["state"]) != 1 || len(query["code"]) != 1 || query.Get("code") == "" {
		return
	}
	stateIn, codeIn := query.Get("state"), query.Get("code")
	c.PostUI(func() {
		p := c.SyncState.pendingPKCE
		if p.state == "" || c.SyncState.Busy {
			return
		}
		if time.Now().After(p.expires) {
			c.SyncState.pendingPKCE = mobileSyncPKCE{}
			c.SyncState.AuthError = "浏览器授权已过期，请重新登录"
			return
		}
		if subtle.ConstantTimeCompare([]byte(stateIn), []byte(p.state)) != 1 {
			c.SyncState.AuthError = "浏览器授权状态不匹配，请重新发起登录"
			return
		}
		c.SyncState.pendingPKCE = mobileSyncPKCE{}
		c.completeMewoCloudAuthSession(p.serverURL, "", func(ctx context.Context, cloud *mewosync.MewoCloudProvider) (mewosync.AuthSession, error) {
			return cloud.ExchangeDesktopCode(ctx, codeIn, p.verifier, p.deviceName, runtime.GOOS)
		}, "", nil)
	})
}

func (c *Controller) runMobileDirectAuth(isReg bool, email, pass, displayName, code string, captcha *mewosync.CaptchaPayload) {
	ep := c.mewoCloudEndpoint()
	deviceName := c.mobileDeviceName()
	opts := mewosync.AuthOptions{VerificationCode: code, Captcha: captcha}
	action := "login"
	if isReg {
		action = "register"
	}
	c.completeMewoCloudAuthSession(ep, pass, func(ctx context.Context, cloud *mewosync.MewoCloudProvider) (mewosync.AuthSession, error) {
		if isReg {
			return cloud.RegisterWithOptions(ctx, email, pass, displayName, deviceName, runtime.GOOS, opts)
		}
		return cloud.LoginWithOptions(ctx, email, pass, deviceName, runtime.GOOS, opts)
	}, action, captcha)
}

func (c *Controller) completeMewoCloudAuthSession(
	ep string,
	accountPassword string,
	doAuth func(context.Context, *mewosync.MewoCloudProvider) (mewosync.AuthSession, error),
	retryAction string,
	usedCaptcha *mewosync.CaptchaPayload,
) {
	if c.SyncState.Busy || c.Vault.IsLocked() {
		return
	}
	ep = normalizeMobileSyncServer(ep)
	cfgCopy := c.SyncState.Config
	epoch, opCtx, opCancel := c.beginSyncOperation()
	c.SyncState.AuthError = ""

	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		authCtx, authCancel := context.WithTimeout(opCtx, 20*time.Second)
		defer authCancel()
		cloud, err := mewosync.NewMewoCloudProvider(ep, nil)
		var sess mewosync.AuthSession
		if err == nil {
			sess, err = doAuth(authCtx, cloud)
		}
		if err != nil {
			if opCtx.Err() != nil {
				return
			}
			posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
				keepPassword := false
				var status *mewosync.HTTPError
				if errors.As(err, &status) {
					switch status.Code {
					case "email_not_verified", "email_verification_required", "invalid_verification_code":
						c.SyncState.AuthNeedsVerify = true
						keepPassword = true
					case "captcha_required", "captcha_failed":
						c.SyncState.AuthConfig.Geetest.Enabled = true
						if usedCaptcha == nil && retryAction != "" && c.SyncState.AuthSheetOpen {
							c.startMobileCaptchaForAction(retryAction)
							return
						}
					case "cooldown_active":
						c.SyncState.AuthCooldownUntil = time.Now().Add(time.Minute)
					}
				}
				if !keepPassword {
					c.SyncState.AuthPassword = ""
					c.SyncState.AuthConfirmPass = ""
				}
				c.SyncState.AuthError = mobileCloudAuthError(err)
			})
			return
		}

		rollbackLogout := func() {
			lCtx, lCancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer lCancel()
			_ = cloud.Logout(lCtx)
		}

		var (
			cfg              = cfgCopy
			eng              *mewosync.Engine
			inited, unlocked bool
			keyErr           error
			pending          int
			conflicts        []storage.SyncConflict
			conflictsErr     error
			snaps            []mewosync.SnapshotMeta
			snapsOK          bool
			sState           storage.SyncState
			sStateErr        error
			stageErr         string
			aborted          bool
		)

		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				rollbackLogout()
				aborted = true
				return
			}

			oldAccessID := cfg.MewoCloud.AccessTokenSecretID
			oldRefreshID := cfg.MewoCloud.RefreshTokenSecretID

			curState, curErr := c.Store.LoadSyncState(opCtx)
			if curErr != nil {
				rollbackLogout()
				stageErr = "读取同步状态失败：" + vault.SanitizeLogText(curErr.Error())
				return
			}
			if isAssociatedSyncBackend(curState.Backend) {
				endpointChanged := cfg.MewoCloud.Endpoint != "" && normalizeMobileSyncServer(cfg.MewoCloud.Endpoint) != ep
				userChanged := cfg.MewoCloud.UserID != "" && cfg.MewoCloud.UserID != sess.User.ID
				if curState.Backend != string(mewosync.BackendMewoCloud) || userChanged || endpointChanged {
					if resetErr := c.Store.ResetSyncTracking(opCtx); resetErr != nil {
						rollbackLogout()
						stageErr = "切换同步账号前请先处理未决冲突：" + mobileSyncErrorText(mewosync.BackendMewoCloud, resetErr)
						return
					}
				}
			}

			accRaw := []byte(sess.AccessToken)
			refRaw := []byte(sess.RefreshToken)
			accID, err1 := c.Store.PutSecret(opCtx, c.Vault, "", core.SecretSyncAccessToken, accRaw)
			clear(accRaw)
			var refID string
			var err2 error
			if err1 == nil {
				refID, err2 = c.Store.PutSecret(opCtx, c.Vault, "", core.SecretSyncRefreshToken, refRaw)
			}
			clear(refRaw)
			if putErr := errors.Join(err1, err2); putErr != nil {
				if accID != "" {
					_ = c.Store.DeleteSecret(context.Background(), accID, core.SecretSyncAccessToken)
				}
				if refID != "" {
					_ = c.Store.DeleteSecret(context.Background(), refID, core.SecretSyncRefreshToken)
				}
				rollbackLogout()
				stageErr = vault.SanitizeLogText(putErr.Error())
				return
			}

			if cfg.DeviceID == "" {
				cfg.DeviceID = storage.NewID("android")
			}
			cfg.Backend = mewosync.BackendMewoCloud
			cfg.MewoCloud.Endpoint = ep
			cfg.MewoCloud.UserID = sess.User.ID
			cfg.MewoCloud.UserEmail = sess.User.Email
			cfg.MewoCloud.DeviceID = sess.DeviceID
			cfg.MewoCloud.AccessTokenSecretID = accID
			cfg.MewoCloud.RefreshTokenSecretID = refID
			if saveErr := c.Store.SetPreference(opCtx, mewosync.ConfigPreferenceKey, cfg); saveErr != nil {
				_ = c.Store.DeleteSecret(context.Background(), accID, core.SecretSyncAccessToken)
				_ = c.Store.DeleteSecret(context.Background(), refID, core.SecretSyncRefreshToken)
				rollbackLogout()
				stageErr = "保存同步配置失败：" + vault.SanitizeLogText(saveErr.Error())
				return
			}
			if oldAccessID != "" && oldAccessID != accID {
				_ = c.Store.DeleteSecret(context.Background(), oldAccessID, core.SecretSyncAccessToken)
			}
			if oldRefreshID != "" && oldRefreshID != refID {
				_ = c.Store.DeleteSecret(context.Background(), oldRefreshID, core.SecretSyncRefreshToken)
			}

			c.bindMewoCloudRefresh(cloud, cfg.MewoCloud)
			eng = mewosync.NewEngine(c.Store, c.Vault, cfg, cloud)
			prepCtx, prepCancel := context.WithTimeout(opCtx, 30*time.Second)
			defer prepCancel()
			inited, unlocked, keyErr = c.prepareSyncKey(prepCtx, cfg, eng, accountPassword)
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			if unlocked {
				pending, _ = eng.PendingLocalChanges(prepCtx)
			}
			conflicts, conflictsErr = eng.ListConflicts(prepCtx)
			if unlocked {
				if s, err := eng.ListSnapshots(prepCtx); err == nil {
					snaps = s
					snapsOK = true
				}
			}
			sState, sStateErr = c.Store.LoadSyncState(opCtx)
		}()

		if aborted {
			return
		}
		if stageErr != "" {
			posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
				c.SyncState.AuthPassword = ""
				c.SyncState.AuthConfirmPass = ""
				c.SyncState.AuthError = stageErr
			})
			return
		}

		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			c.SyncState.AuthSheetOpen = false
			c.SyncState.AuthPassword = ""
			c.SyncState.AuthConfirmPass = ""
			c.SyncState.AuthCode = ""
			c.SyncState.AuthNeedsVerify = false
			c.SyncState.AuthCooldownUntil = time.Time{}
			c.CancelMobileCaptcha()

			c.applySyncConfigToUI(cfg)
			c.syncRemote = cloud
			c.syncEngine = eng
			if sStateErr == nil {
				if isAssociatedSyncBackend(sState.Backend) {
					c.SyncState.AssociatedBackend = sState.Backend
				} else {
					c.SyncState.AssociatedBackend = ""
				}
				c.SyncState.RemoteRev = sState.ServerRev
			}
			c.SyncState.KeyInitialized = inited
			c.SyncState.KeyUnlocked = unlocked
			c.SyncState.PendingLocal = pending
			if conflictsErr == nil {
				c.SyncState.Conflicts = conflicts
			}
			if snapsOK {
				c.SyncState.Snapshots = snaps
			} else {
				c.SyncState.Snapshots = nil
			}
			if keyErr != nil && !errors.Is(keyErr, mewosync.ErrSyncKeyLocked) {
				c.SyncState.StatusText = mobileSyncErrorText(cfg.Backend, keyErr)
				c.SyncState.StatusIsError = true
			} else {
				c.SyncState.StatusText = ""
				c.SyncState.StatusIsError = false
			}
			c.reconcileAutoSyncWatcher()
			c.Notify(c.tr("已登录 MewoCloud：")+c.MaskText(sess.User.Email), false)
		})
	}()
}

func (c *Controller) LogoutMewoCloudAsync() {
	if c.SyncState.Busy {
		return
	}
	c.stopAutoSyncWatcher(false)
	c.cancelSyncDevices()
	remote := c.syncRemote
	cfg := c.SyncState.Config
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		if cloud, ok := remote.(*mewosync.MewoCloudProvider); ok {
			logoutCtx, cancel := context.WithTimeout(opCtx, 8*time.Second)
			_ = cloud.Logout(logoutCtx)
			cancel()
		}
		var err error
		aborted := false
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil {
				aborted = true
				return
			}
			oldAccessID := cfg.MewoCloud.AccessTokenSecretID
			oldRefreshID := cfg.MewoCloud.RefreshTokenSecretID
			cfg.MewoCloud.AccessTokenSecretID = ""
			cfg.MewoCloud.RefreshTokenSecretID = ""
			cfg.MewoCloud.UserEmail = ""
			cfg.MewoCloud.DeviceID = ""
			// Preserve cfg.MewoCloud.UserID so signing into another account triggers ResetSyncTracking.
			if saveErr := c.Store.SetPreferenceRemovingSecret(opCtx, mewosync.ConfigPreferenceKey, cfg, oldAccessID, core.SecretSyncAccessToken); saveErr != nil {
				err = saveErr
				return
			}
			if oldRefreshID != "" {
				_ = c.Store.DeleteSecret(context.Background(), oldRefreshID, core.SecretSyncRefreshToken)
			}
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if err != nil {
				c.Notify("更新同步配置失败："+mobileSyncErrorText(mewosync.BackendMewoCloud, err), true)
				return
			}
			c.SyncState.KeyInitialized = false
			c.SyncState.KeyUnlocked = false
			c.SyncState.Snapshots = nil
			c.SyncState.Devices = nil
			c.SyncState.DevicesOpen = false
			c.SyncState.StatusText = ""
			c.SyncState.StatusIsError = false
			c.LoadSyncState(c.ctx)
			c.reconcileAutoSyncWatcher()
			c.Notify(c.tr("已退出 MewoCloud 账号"), false)
		})
	}()
}

func (c *Controller) SaveS3SyncConfigAsync() {
	secretInput := c.SyncState.S3SecretKey
	c.SyncState.S3SecretKey = ""
	if c.SyncState.Busy {
		return
	}
	if c.Vault.IsLocked() {
		c.Notify(c.tr("请先解锁保险箱"), true)
		return
	}
	if strings.TrimSpace(c.SyncState.S3Bucket) == "" || strings.TrimSpace(c.SyncState.S3AccessKey) == "" {
		c.Notify("请填写 S3 Bucket 与 Access Key", true)
		return
	}
	prevCfg := c.SyncState.Config
	cfg := prevCfg
	cfg.Backend = mewosync.BackendS3
	cfg.S3.Endpoint = strings.TrimRight(strings.TrimSpace(c.SyncState.S3Endpoint), "/")
	cfg.S3.Region = strings.TrimSpace(c.SyncState.S3Region)
	cfg.S3.Bucket = strings.TrimSpace(c.SyncState.S3Bucket)
	cfg.S3.Prefix = strings.Trim(strings.TrimSpace(c.SyncState.S3Prefix), "/")
	cfg.S3.AccessKeyID = strings.TrimSpace(c.SyncState.S3AccessKey)
	cfg.S3.PathStyle = c.SyncState.S3PathStyle

	oldSecretID := prevCfg.S3.SecretID
	if prevCfg.S3.Endpoint == cfg.S3.Endpoint && prevCfg.S3.AccessKeyID == cfg.S3.AccessKeyID {
		cfg.S3.SecretID = oldSecretID
	} else {
		cfg.S3.SecretID = ""
	}
	if secretInput == "" && cfg.S3.SecretID == "" {
		c.Notify("请输入 S3 Secret Access Key", true)
		return
	}

	destChanged := prevCfg.S3.Endpoint != cfg.S3.Endpoint ||
		prevCfg.S3.Bucket != cfg.S3.Bucket ||
		prevCfg.S3.Prefix != cfg.S3.Prefix ||
		prevCfg.S3.PathStyle != cfg.S3.PathStyle ||
		(cfg.S3.Endpoint == "" && prevCfg.S3.Region != cfg.S3.Region)

	c.stopAutoSyncWatcher(false)
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var err error
		var errPrefix string
		aborted := false
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			sState, sErr := c.Store.LoadSyncState(opCtx)
			if sErr != nil {
				err = sErr
				errPrefix = "读取同步状态失败："
				return
			}
			if isAssociatedSyncBackend(sState.Backend) && (sState.Backend != string(mewosync.BackendS3) || destChanged) {
				if resetErr := c.Store.ResetSyncTracking(opCtx); resetErr != nil {
					err = resetErr
					errPrefix = "目标变更受冲突保护阻断："
					return
				}
			}
			newSecretID := cfg.S3.SecretID
			createdNew := false
			if secretInput != "" {
				raw := []byte(secretInput)
				sid, putErr := c.Store.PutSecret(opCtx, c.Vault, "", core.SecretSyncS3Secret, raw)
				clear(raw)
				if putErr != nil {
					err = putErr
					errPrefix = "保存 S3 Secret 失败："
					return
				}
				newSecretID = sid
				createdNew = true
			}
			cfg.S3.SecretID = newSecretID
			removeOldID := ""
			if oldSecretID != "" && oldSecretID != newSecretID {
				removeOldID = oldSecretID
			}
			if saveErr := c.Store.SetPreferenceRemovingSecret(opCtx, mewosync.ConfigPreferenceKey, cfg, removeOldID, core.SecretSyncS3Secret); saveErr != nil {
				if createdNew {
					_ = c.Store.DeleteSecret(context.Background(), newSecretID, core.SecretSyncS3Secret)
				}
				err = saveErr
				errPrefix = "保存 S3 配置失败："
				return
			}
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if err != nil {
				msg := mobileSyncErrorText(mewosync.BackendS3, err)
				c.SyncState.StatusText = msg
				c.SyncState.StatusIsError = true
				c.Notify(errPrefix+msg, true)
				return
			}
			c.LoadSyncState(c.ctx)
			c.reconcileAutoSyncWatcher()
			c.RefreshSyncStatusAsync()
			c.Notify(c.tr("已保存 S3 同步配置"), false)
		})
	}()
}

func (c *Controller) SaveWebDAVSyncConfigAsync() {
	passInput := c.SyncState.WebDAVPass
	c.SyncState.WebDAVPass = ""
	if c.SyncState.Busy {
		return
	}
	if c.Vault.IsLocked() {
		c.Notify(c.tr("请先解锁保险箱"), true)
		return
	}
	if strings.TrimSpace(c.SyncState.WebDAVURL) == "" {
		c.Notify("请填写 WebDAV 地址", true)
		return
	}
	prevCfg := c.SyncState.Config
	cfg := prevCfg
	cfg.Backend = mewosync.BackendWebDAV
	cfg.WebDAV.Endpoint = strings.TrimRight(strings.TrimSpace(c.SyncState.WebDAVURL), "/")
	cfg.WebDAV.Username = strings.TrimSpace(c.SyncState.WebDAVUser)

	oldSecretID := prevCfg.WebDAV.SecretID
	if prevCfg.WebDAV.Endpoint == cfg.WebDAV.Endpoint && prevCfg.WebDAV.Username == cfg.WebDAV.Username {
		cfg.WebDAV.SecretID = oldSecretID
	} else {
		cfg.WebDAV.SecretID = ""
	}

	destChanged := prevCfg.WebDAV.Endpoint != cfg.WebDAV.Endpoint ||
		prevCfg.WebDAV.Username != cfg.WebDAV.Username ||
		prevCfg.WebDAV.Prefix != cfg.WebDAV.Prefix

	c.stopAutoSyncWatcher(false)
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var err error
		var errPrefix string
		aborted := false
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			sState, sErr := c.Store.LoadSyncState(opCtx)
			if sErr != nil {
				err = sErr
				errPrefix = "读取同步状态失败："
				return
			}
			if isAssociatedSyncBackend(sState.Backend) && (sState.Backend != string(mewosync.BackendWebDAV) || destChanged) {
				if resetErr := c.Store.ResetSyncTracking(opCtx); resetErr != nil {
					err = resetErr
					errPrefix = "目标变更受冲突保护阻断："
					return
				}
			}
			newSecretID := cfg.WebDAV.SecretID
			createdNew := false
			if passInput != "" {
				raw := []byte(passInput)
				sid, putErr := c.Store.PutSecret(opCtx, c.Vault, "", core.SecretSyncWebDAVPass, raw)
				clear(raw)
				if putErr != nil {
					err = putErr
					errPrefix = "保存 WebDAV 密码失败："
					return
				}
				newSecretID = sid
				createdNew = true
			}
			cfg.WebDAV.SecretID = newSecretID
			removeOldID := ""
			if oldSecretID != "" && oldSecretID != newSecretID {
				removeOldID = oldSecretID
			}
			if saveErr := c.Store.SetPreferenceRemovingSecret(opCtx, mewosync.ConfigPreferenceKey, cfg, removeOldID, core.SecretSyncWebDAVPass); saveErr != nil {
				if createdNew {
					_ = c.Store.DeleteSecret(context.Background(), newSecretID, core.SecretSyncWebDAVPass)
				}
				err = saveErr
				errPrefix = "保存 WebDAV 配置失败："
				return
			}
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if err != nil {
				msg := mobileSyncErrorText(mewosync.BackendWebDAV, err)
				c.SyncState.StatusText = msg
				c.SyncState.StatusIsError = true
				c.Notify(errPrefix+msg, true)
				return
			}
			c.LoadSyncState(c.ctx)
			c.reconcileAutoSyncWatcher()
			c.RefreshSyncStatusAsync()
			c.Notify(c.tr("已保存 WebDAV 同步配置"), false)
		})
	}()
}

type syncKeyPrepResult struct {
	ran      bool
	inited   bool
	unlocked bool
	err      error
}

func (c *Controller) runWithPreparedSyncKey(
	ctx context.Context,
	cfg mewosync.SyncConfig,
	eng *mewosync.Engine,
	needPrepare bool,
	fn func(context.Context) error,
) (prep syncKeyPrepResult, err error) {
	if needPrepare {
		prep.ran = true
		prep.inited, prep.unlocked, prep.err = c.prepareSyncKey(ctx, cfg, eng, "")
		err = prep.err
	}
	if err == nil && ctx.Err() == nil && !c.Vault.IsLocked() {
		err = fn(ctx)
		if errors.Is(err, mewosync.ErrSyncKeyLocked) && !prep.ran && ctx.Err() == nil && !c.Vault.IsLocked() {
			prep.ran = true
			prep.inited, prep.unlocked, prep.err = c.prepareSyncKey(ctx, cfg, eng, "")
			err = prep.err
			if err == nil && ctx.Err() == nil && !c.Vault.IsLocked() {
				err = fn(ctx)
			}
		}
	}
	if err == nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return prep, err
}

func (c *Controller) applyPreparedSyncKeyResult(prep syncKeyPrepResult, opErr error) {
	switch {
	case errors.Is(opErr, mewosync.ErrSyncKeyLocked):
		c.SyncState.KeyInitialized = !prep.ran || prep.inited
		c.SyncState.KeyUnlocked = false
	case prep.ran && prep.err == nil:
		c.SyncState.KeyInitialized = prep.inited
		c.SyncState.KeyUnlocked = prep.unlocked
	case opErr == nil:
		c.SyncState.KeyInitialized = true
		c.SyncState.KeyUnlocked = true
	}
}

func (c *Controller) SyncNowAsync() {
	c.syncNowInternal(false)
}

func (c *Controller) syncNowInternal(auto bool) {
	if c.SyncState.Busy || c.syncEngine == nil || c.syncRemote == nil || c.Vault.IsLocked() {
		return
	}
	eng := c.syncEngine
	cfg := c.SyncState.Config
	backend := cfg.Backend
	needPrepare := !c.SyncState.KeyUnlocked
	autoSnap := c.Prefs.AutoSnapshotOnSync
	epoch, opCtx, opCancel := c.beginSyncOperation()
	if !auto {
		c.SyncState.StatusText = c.tr("正在同步…")
		c.SyncState.StatusIsError = false
	}

	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var (
			res          mewosync.SyncResult
			err          error
			prep         syncKeyPrepResult
			rec          SyncLastRecord
			conflicts    []storage.SyncConflict
			conflictsErr error
			sState       storage.SyncState
			sStateErr    error
			aborted      bool
		)
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			ctx, cancel := context.WithTimeout(opCtx, 30*time.Second)
			defer cancel()
			prep, err = c.runWithPreparedSyncKey(ctx, cfg, eng, needPrepare, func(runCtx context.Context) error {
				var sErr error
				if autoSnap {
					label := "Android " + time.Now().Format("01-02 15:04")
					res, sErr = eng.SyncWithSnapshot(runCtx, label)
				} else {
					res, sErr = eng.SyncDelta(runCtx)
				}
				return sErr
			})
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			conflicts, conflictsErr = eng.ListConflicts(opCtx)
			sState, sStateErr = c.Store.LoadSyncState(opCtx)
			conflictCount := res.ConflictCount
			if !autoSnap && conflictsErr == nil {
				conflictCount = len(conflicts)
			}
			rec = SyncLastRecord{
				AtMS:            time.Now().UnixMilli(),
				Backend:         string(backend),
				Outcome:         "success",
				ServerRev:       res.ServerRevAfter,
				PushedCount:     res.PushedCount,
				PulledCount:     res.PulledCount,
				ConflictCount:   conflictCount,
				SnapshotCreated: res.SnapshotCreated,
			}
			if res.Snapshot != nil && len(res.Snapshot.ID) <= 256 &&
				strings.Trim(res.Snapshot.ID, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-") == "" {
				rec.SnapshotID = vault.SanitizeLogText(res.Snapshot.ID)
			}
			switch {
			case errors.Is(err, mewosync.ErrPendingConflicts), err == nil && rec.ConflictCount > 0:
				rec.Outcome = "conflict"
			case err != nil:
				rec.Outcome = "error"
			}
			summary := fmt.Sprintf("推送 %d 项，拉取 %d 项", rec.PushedCount, rec.PulledCount)
			switch {
			case rec.Outcome == "error":
				summary += "，同步未完成"
			case rec.ConflictCount > 0:
				summary += fmt.Sprintf("，待合并 %d 项", rec.ConflictCount)
			case rec.SnapshotCreated:
				summary += "，已创建快照"
			}
			rec.Summary = vault.SanitizeLogText(summary)
			_ = c.Store.SetPreference(opCtx, lastSyncPreferenceKey, rec)
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if c.syncEngine != eng {
				return
			}
			c.SyncState.LastRecord = rec
			if conflictsErr == nil {
				c.SyncState.Conflicts = conflicts
			}
			c.applyPreparedSyncKeyResult(prep, err)
			if sStateErr == nil {
				if isAssociatedSyncBackend(sState.Backend) {
					c.SyncState.AssociatedBackend = sState.Backend
				}
				c.SyncState.RemoteRev = sState.ServerRev
			}
			c.ReloadAllFromDB(c.ctx)
			if err != nil {
				clean := mobileSyncErrorText(backend, err)
				c.SyncState.StatusText = clean
				c.SyncState.StatusIsError = true
				if !auto {
					c.Notify(c.tr("同步提示：")+clean, true)
				}
				return
			}
			if rec.Outcome == "conflict" {
				c.SyncState.StatusText = rec.Summary
				c.SyncState.StatusIsError = true
				c.Notify(c.tr("同步存在待合并冲突：")+rec.Summary, true)
				c.RefreshSyncStatusAsync()
				return
			}
			c.SyncState.StatusText = rec.Summary
			c.SyncState.StatusIsError = false
			if !auto {
				c.Notify(c.tr("同步完成：")+rec.Summary, false)
			}
			c.RefreshSyncStatusAsync()
		})
	}()
}

func (c *Controller) ResolveSyncConflictAsync(id string, choice mewosync.ConflictResolution) {
	if c.SyncState.Busy || c.syncEngine == nil || c.Vault.IsLocked() {
		return
	}
	eng := c.syncEngine
	cfg := c.SyncState.Config
	backend := cfg.Backend
	needPrepare := !c.SyncState.KeyUnlocked
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var (
			err          error
			prep         syncKeyPrepResult
			conflicts    []storage.SyncConflict
			conflictsErr error
			aborted      bool
		)
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			ctx, cancel := context.WithTimeout(opCtx, 30*time.Second)
			defer cancel()
			prep, err = c.runWithPreparedSyncKey(ctx, cfg, eng, needPrepare, func(runCtx context.Context) error {
				return eng.ResolveConflict(runCtx, id, choice)
			})
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			conflicts, conflictsErr = eng.ListConflicts(opCtx)
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if c.syncEngine != eng {
				return
			}
			c.applyPreparedSyncKeyResult(prep, err)
			if conflictsErr == nil {
				c.SyncState.Conflicts = conflicts
			}
			if err != nil {
				msg := mobileSyncErrorText(backend, err)
				c.SyncState.StatusText = msg
				c.SyncState.StatusIsError = true
				c.Notify("处理冲突失败："+msg, true)
				return
			}
			c.ReloadAllFromDB(c.ctx)
			c.Notify("已处理同步冲突", false)
		})
	}()
}

func (c *Controller) ResolveAllSyncConflictsAsync(choice mewosync.ConflictResolution) {
	if c.SyncState.Busy || c.syncEngine == nil || c.Vault.IsLocked() {
		return
	}
	eng := c.syncEngine
	cfg := c.SyncState.Config
	backend := cfg.Backend
	needPrepare := !c.SyncState.KeyUnlocked
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var (
			n            int
			skipped      int
			err          error
			prep         syncKeyPrepResult
			conflicts    []storage.SyncConflict
			conflictsErr error
			aborted      bool
		)
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			ctx, cancel := context.WithTimeout(opCtx, 30*time.Second)
			defer cancel()
			prep, err = c.runWithPreparedSyncKey(ctx, cfg, eng, needPrepare, func(runCtx context.Context) error {
				if choice == mewosync.ResolveKeepBoth {
					rows, listErr := eng.ListConflicts(runCtx)
					if listErr != nil {
						return listErr
					}
					slices.SortStableFunc(rows, func(a, b storage.SyncConflict) int {
						if (a.EntityType == "ssh_key_group") != (b.EntityType == "ssh_key_group") {
							if a.EntityType == "ssh_key_group" {
								return -1
							}
							return 1
						}
						return strings.Compare(a.ID, b.ID)
					})
					for _, row := range rows {
						if row.EntityType == "known_host" || row.EntityType == "preference" {
							skipped++
							continue
						}
						if rErr := eng.ResolveConflict(runCtx, row.ID, mewosync.ResolveKeepBoth); rErr != nil {
							return rErr
						}
						n++
					}
					if n == 0 && skipped > 0 {
						return errors.New("主机指纹与偏好设置不支持保留两份，请逐条选择")
					}
					return nil
				}
				var rErr error
				n, rErr = eng.ResolveAllConflicts(runCtx, choice)
				return rErr
			})
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			conflicts, conflictsErr = eng.ListConflicts(opCtx)
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if c.syncEngine != eng {
				return
			}
			c.applyPreparedSyncKeyResult(prep, err)
			if conflictsErr == nil {
				c.SyncState.Conflicts = conflicts
			}
			if err != nil {
				msg := mobileSyncErrorText(backend, err)
				c.SyncState.StatusText = msg
				c.SyncState.StatusIsError = true
				c.Notify(c.tr("批量处理失败：")+msg, true)
				return
			}
			c.ReloadAllFromDB(c.ctx)
			if skipped > 0 {
				c.Notify(c.trf("已处理 %d 条冲突，跳过 %d 条不支持保留两份的条目", n, skipped), false)
			} else {
				c.Notify(c.trf("已处理 %d 条冲突", n), false)
			}
		})
	}()
}

func (c *Controller) CreateSyncSnapshotAsync() {
	if c.SyncState.Busy || c.syncEngine == nil || c.Vault.IsLocked() {
		return
	}
	eng := c.syncEngine
	cfg := c.SyncState.Config
	backend := cfg.Backend
	needPrepare := !c.SyncState.KeyUnlocked
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var (
			err     error
			prep    syncKeyPrepResult
			aborted bool
		)
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			ctx, cancel := context.WithTimeout(opCtx, 30*time.Second)
			defer cancel()
			label := "Android " + time.Now().Format("01-02 15:04")
			prep, err = c.runWithPreparedSyncKey(ctx, cfg, eng, needPrepare, func(runCtx context.Context) error {
				_, sErr := eng.CreateSnapshot(runCtx, label)
				return sErr
			})
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if c.syncEngine != eng {
				return
			}
			c.applyPreparedSyncKeyResult(prep, err)
			if err != nil {
				msg := mobileSyncErrorText(backend, err)
				c.SyncState.StatusText = msg
				c.SyncState.StatusIsError = true
				c.Notify("创建快照失败："+msg, true)
				return
			}
			c.Notify("已创建云端快照", false)
			c.RefreshSyncStatusAsync()
		})
	}()
}

func (c *Controller) RestoreSyncSnapshotAsync(id string) {
	if c.SyncState.Busy || c.syncEngine == nil || c.Vault.IsLocked() {
		return
	}
	eng := c.syncEngine
	cfg := c.SyncState.Config
	backend := cfg.Backend
	needPrepare := !c.SyncState.KeyUnlocked
	epoch, opCtx, opCancel := c.beginSyncOperation()
	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		var (
			err     error
			prep    syncKeyPrepResult
			aborted bool
		)
		func() {
			c.syncWorkerMu.Lock()
			defer c.syncWorkerMu.Unlock()
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
			ctx, cancel := context.WithTimeout(opCtx, 30*time.Second)
			defer cancel()
			prep, err = c.runWithPreparedSyncKey(ctx, cfg, eng, needPrepare, func(runCtx context.Context) error {
				return eng.RestoreSnapshot(runCtx, id)
			})
			if opCtx.Err() != nil || c.Vault.IsLocked() {
				aborted = true
				return
			}
		}()
		if aborted {
			return
		}
		posted = c.finishSyncOp(epoch, opCtx, opCancel, func() {
			if c.syncEngine != eng {
				return
			}
			c.applyPreparedSyncKeyResult(prep, err)
			if err != nil {
				msg := mobileSyncErrorText(backend, err)
				c.SyncState.StatusText = msg
				c.SyncState.StatusIsError = true
				c.Notify("恢复快照失败："+msg, true)
				return
			}
			c.SyncState.SnapshotsOpen = false
			c.ReloadAllFromDB(c.ctx)
			c.Notify("已恢复所选云端快照", false)
		})
	}()
}

func (c *Controller) DeleteKnownHost(hostPort string) {
	if err := c.Store.DeleteKnownHost(c.ctx, hostPort); err != nil {
		c.Notify(c.tr("移除指纹失败：")+err.Error(), true)
		return
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify(c.tr("已移除已知主机指纹"), false)
}

// --- Auto-Sync Watcher, Authorized Devices & Web Console ---

const mobileSyncEventWindow = 350 * time.Millisecond

// SaveAutoSyncPrefs persists auto-sync interval, auto-sync toggle, and
// auto-snapshot toggle to both MobilePrefs and SyncConfig, then reconciles the
// foreground auto-sync watcher.
func (c *Controller) SaveAutoSyncPrefs() {
	c.Prefs.normalize()
	c.SyncState.Config.AutoSync = c.Prefs.AutoSyncEnabled
	c.SyncState.Config.SyncIntervalSec = c.Prefs.AutoSyncIntervalSec
	c.SavePrefs()
	if c.Store != nil && !c.closed.Load() {
		cfg := c.SyncState.Config
		_ = c.Store.SetPreference(c.ctx, mewosync.ConfigPreferenceKey, cfg)
	}
	c.stopAutoSyncWatcher(false)
	c.reconcileAutoSyncWatcher()
}

func (c *Controller) canAutoSync() bool {
	if c.closed.Load() || c.appSuspended || c.IsLockScreenVisible() || c.Vault == nil || c.Vault.IsLocked() {
		return false
	}
	if !c.Prefs.AutoSyncEnabled || c.syncRemote == nil || c.syncEngine == nil {
		return false
	}
	if c.SyncState.Config.Backend == mewosync.BackendOff || c.SyncState.Config.Backend == "" {
		return false
	}
	if c.SyncState.Config.Backend == mewosync.BackendMewoCloud && !c.SyncState.SignedIn {
		return false
	}
	if c.SyncState.KeyInitialized && !c.SyncState.KeyUnlocked {
		return false
	}
	return true
}

// IsAutoSyncWatcherRunning reports whether a foreground auto-sync watcher goroutine is active.
func (c *Controller) IsAutoSyncWatcherRunning() bool {
	return c.syncAutoCancel != nil
}

func (c *Controller) reconcileAutoSyncWatcher() {
	if !c.canAutoSync() {
		c.stopAutoSyncWatcher(false)
		return
	}
	c.startAutoSyncWatcher()
}

func (c *Controller) startAutoSyncWatcher() {
	if c.syncAutoCancel != nil || !c.canAutoSync() {
		return
	}
	remote := c.syncRemote
	eng := c.syncEngine
	interval := time.Duration(c.Prefs.AutoSyncIntervalSec) * time.Second
	if interval < 30*time.Second {
		interval = 60 * time.Second
	}
	if c.syncAutoIntervalOverride > 0 {
		interval = c.syncAutoIntervalOverride
	}

	watchCtx, watchCancel := context.WithCancel(c.ctx)
	done := make(chan struct{})
	prevDone := c.syncAutoDone
	c.syncAutoCancel = watchCancel
	c.syncAutoDone = done

	cloud, isCloud := remote.(*mewosync.MewoCloudProvider)
	queue := func(rev int64, periodic bool) {
		if watchCtx.Err() != nil {
			return
		}
		c.postUI(func() {
			if watchCtx.Err() != nil || c.syncEngine != eng || !c.canAutoSync() {
				return
			}
			if !periodic && rev > 0 && rev <= c.SyncState.RemoteRev {
				return
			}
			if c.SyncState.Busy || c.SyncState.ConflictsOpen || c.SyncState.ConfirmOpen {
				c.syncAutoQueued = true
				return
			}
			c.syncNowInternal(true)
		})
	}

	go func() {
		defer close(done)
		if prevDone != nil {
			select {
			case <-prevDone:
			case <-watchCtx.Done():
				return
			}
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		var stream <-chan error
		if isCloud {
			resCh := make(chan error, 1)
			go func() {
				resCh <- watchMobileCloudEvents(watchCtx, cloud, func(rev int64) { queue(rev, false) })
			}()
			stream = resCh
		}

		for {
			select {
			case <-watchCtx.Done():
				if stream != nil {
					<-stream
				}
				return
			case <-ticker.C:
				queue(0, true)
			case err := <-stream:
				if errors.Is(err, mewosync.ErrUnauthorized) && watchCtx.Err() == nil {
					c.postUI(func() {
						if watchCtx.Err() != nil || c.syncEngine != eng {
							return
						}
						c.stopAutoSyncWatcher(false)
						c.SyncState.KeyUnlocked = false
						msg := mobileSyncErrorText(mewosync.BackendMewoCloud, mewosync.ErrUnauthorized)
						c.SyncState.StatusText = msg
						c.SyncState.StatusIsError = true
						c.Notify(msg, true)
					})
				}
				return
			}
		}
	}()
}

func (c *Controller) stopAutoSyncWatcher(wait bool) {
	if c.syncAutoCancel != nil {
		c.syncAutoCancel()
		c.syncAutoCancel = nil
	}
	c.syncAutoQueued = false
	done := c.syncAutoDone
	if wait && done != nil {
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
			if c.syncAutoDone == done {
				c.syncAutoDone = nil
			}
		case <-timer.C:
		}
	}
}

func watchMobileCloudEvents(ctx context.Context, cloud *mewosync.MewoCloudProvider, queue func(int64)) error {
	delay := time.Second
	for ctx.Err() == nil {
		events, err := cloud.SubscribeEvents(ctx)
		if errors.Is(err, mewosync.ErrUnauthorized) {
			return err
		}
		if err == nil {
			delay = time.Second
			if err := debounceMobileSyncEvents(ctx, events, cloud, queue); err != nil {
				return err
			}
		}
		retry := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			retry.Stop()
			return ctx.Err()
		case <-retry.C:
		}
		delay = min(2*delay, 15*time.Second)
	}
	return ctx.Err()
}

func debounceMobileSyncEvents(ctx context.Context, events <-chan mewosync.SyncEvent, cloud *mewosync.MewoCloudProvider, queue func(int64)) error {
	timer := time.NewTimer(mobileSyncEventWindow)
	timer.Stop()
	defer timer.Stop()
	var ready <-chan time.Time
	var rev int64
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-events:
			if !ok {
				if ready != nil && ctx.Err() == nil {
					queue(rev)
				}
				return nil
			}
			if ev.OriginDeviceID != "" && ev.OriginDeviceID == cloud.Session().DeviceID {
				continue
			}
			rev = max(rev, ev.ServerRev)
			if ready == nil {
				timer.Reset(mobileSyncEventWindow)
				ready = timer.C
			}
		case <-ready:
			queue(rev)
			ready, rev = nil, 0
		}
	}
}

func mobileSyncWebURL(endpoint, webURL string) string {
	if w := strings.TrimRight(strings.TrimSpace(webURL), "/"); w != "" {
		return w
	}
	return normalizeMobileSyncServer(endpoint)
}

// OpenMewoCloudWebConsole opens the configured HTTPS MewoCloud web console in the system browser.
func (c *Controller) OpenMewoCloudWebConsole() {
	base := mobileSyncWebURL(c.SyncState.Config.MewoCloud.Endpoint, c.SyncState.Config.MewoCloud.WebURL)
	target := base + "/console"
	if err := mobileupdate.ValidateHTTPSURL(target); err != nil {
		c.Notify(c.tr("无法打开网页控制台，请检查安全 HTTPS 地址"), true)
		return
	}
	c.OpenExternalURL(target)
}

func (c *Controller) cancelSyncDevices() {
	c.syncDevicesEpoch++
	if c.syncDevicesCancel != nil {
		c.syncDevicesCancel()
		c.syncDevicesCancel = nil
	}
	c.SyncState.DevicesLoading = false
	c.SyncState.DeviceRevokingID = ""
}

// OpenSyncDevicesSheet opens the authorized devices sheet and refreshes the remote list.
func (c *Controller) OpenSyncDevicesSheet() {
	c.SyncState.DevicesOpen = true
	c.RefreshSyncDevicesAsync()
}

// RefreshSyncDevicesAsync loads authorized MewoCloud devices off the UI thread.
func (c *Controller) RefreshSyncDevicesAsync() {
	cloud, ok := c.syncRemote.(*mewosync.MewoCloudProvider)
	if !ok || cloud == nil || !c.SyncState.SignedIn || c.IsLockScreenVisible() {
		c.SyncState.DevicesLoading = false
		c.SyncState.DevicesError = c.tr("请先登录 MewoCloud")
		return
	}
	c.cancelSyncDevices()
	epoch := c.syncDevicesEpoch
	opCtx, opCancel := context.WithCancel(c.ctx)
	c.syncDevicesCancel = opCancel
	c.SyncState.DevicesLoading = true
	c.SyncState.DevicesError = ""

	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		reqCtx, reqCancel := context.WithTimeout(opCtx, 15*time.Second)
		devices, err := cloud.ListDevices(reqCtx)
		reqCancel()
		if opCtx.Err() != nil {
			return
		}
		posted = c.postUI(func() {
			canceled := opCtx.Err() != nil
			opCancel()
			if canceled || c.syncDevicesEpoch != epoch || c.IsLockScreenVisible() {
				return
			}
			c.syncDevicesCancel = nil
			c.SyncState.DevicesLoading = false
			if err != nil {
				c.SyncState.DevicesError = mobileSyncErrorText(mewosync.BackendMewoCloud, err)
				return
			}
			c.SyncState.Devices = devices
			c.SyncState.DevicesError = ""
		})
	}()
}

// RevokeSyncDeviceAsync revokes a non-current MewoCloud device and refreshes the list.
func (c *Controller) RevokeSyncDeviceAsync(deviceID string) {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" || c.SyncState.DeviceRevokingID != "" || c.IsLockScreenVisible() {
		return
	}
	for _, d := range c.SyncState.Devices {
		if d.ID == deviceID && d.Current {
			c.Notify(c.tr("无法撤销当前使用中的设备"), true)
			return
		}
	}
	cloud, ok := c.syncRemote.(*mewosync.MewoCloudProvider)
	if !ok || cloud == nil || !c.SyncState.SignedIn {
		return
	}
	c.cancelSyncDevices()
	epoch := c.syncDevicesEpoch
	opCtx, opCancel := context.WithCancel(c.ctx)
	c.syncDevicesCancel = opCancel
	c.SyncState.DeviceRevokingID = deviceID
	c.SyncState.DevicesError = ""

	go func() {
		posted := false
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		reqCtx, reqCancel := context.WithTimeout(opCtx, 15*time.Second)
		err := cloud.RevokeDevice(reqCtx, deviceID)
		var devices []mewosync.DeviceInfo
		var listErr error
		if err == nil && opCtx.Err() == nil {
			devices, listErr = cloud.ListDevices(reqCtx)
		}
		reqCancel()
		if opCtx.Err() != nil {
			return
		}
		posted = c.postUI(func() {
			canceled := opCtx.Err() != nil
			opCancel()
			if canceled || c.syncDevicesEpoch != epoch || c.IsLockScreenVisible() {
				return
			}
			c.syncDevicesCancel = nil
			c.SyncState.DeviceRevokingID = ""
			if err != nil {
				msg := mobileSyncErrorText(mewosync.BackendMewoCloud, err)
				c.SyncState.DevicesError = msg
				c.Notify(c.tr("撤销设备失败：")+msg, true)
				return
			}
			if listErr == nil {
				c.SyncState.Devices = devices
			} else {
				kept := make([]mewosync.DeviceInfo, 0, len(c.SyncState.Devices))
				for _, d := range c.SyncState.Devices {
					if d.ID != deviceID {
						kept = append(kept, d)
					}
				}
				c.SyncState.Devices = kept
			}
			c.SyncState.DevicesError = ""
			c.Notify(c.tr("已撤销设备授权"), false)
		})
	}()
}

func isAssociatedSyncBackend(backend string) bool {
	return backend != "" && backend != string(mewosync.BackendOff)
}

func splitCSV(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == '，' || r == ';'
	})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if t := strings.TrimSpace(p); t != "" {
			out = append(out, t)
		}
	}
	return out
}
