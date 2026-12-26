package mobileapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"mewossh/internal/core"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/storage"
	"mewossh/internal/ui/mobileapp/termweb"
	"mewossh/internal/vault"

	"github.com/egoist/mygo"
)

// ConnectQuick parses a quick-connect string (e.g. "root@10.0.0.1:2222") and opens a session.
func (c *Controller) ConnectQuick(raw string) error {
	conn, err := core.ParseQuickConnect(strings.TrimSpace(raw))
	if err != nil {
		return err
	}
	if conn.Name == "" {
		conn.Name = conn.Host
	}
	conn.MonitorEnabled = c.Prefs.MonitorEnabled
	c.QuickConnectOpen = false
	c.QuickConnectErr = ""
	c.ConnectHost(conn)
	return nil
}

// ConnectHost creates a new mobile SSH session tab and starts dialing asynchronously.
func (c *Controller) ConnectHost(conn core.Connection) *Session {
	if c.Vault.IsLocked() {
		c.VaultState.Locked = true
		c.Notify("请先解锁凭据保险箱", true)
		return nil
	}
	sid := storage.NewID("msess")
	title := strings.TrimSpace(conn.Name)
	if title == "" {
		title = conn.Host
	}
	sess := &Session{
		ID:              sid,
		Title:           title,
		ConnCfg:         conn,
		State:           SessionConnecting,
		StepText:        "正在解析连接链…",
		StopBgCh:        make(chan struct{}),
		metricRefreshCh: make(chan struct{}, 1),
	}
	c.Sessions = append(c.Sessions, sess)
	c.ActiveSessionID = sid
	c.ActiveTab = TabTerminal
	c.publishViewSnapshot()
	c.attachTerminalBridge(sess)
	c.startDialSession(sess)
	c.Invalidate()
	return sess
}

func (c *Controller) attachTerminalBridge(sess *Session) {
	if c.TermReg == nil {
		return
	}
	sb := c.TermReg.Register(sess.ID, termweb.SessionHooks{
		OnInput: func(data []byte) {
			if pty := sess.currentPTY(); pty != nil {
				_, _ = pty.Write(data)
			}
		},
		OnResize: func(cols, rows int) {
			if pty := sess.currentPTY(); pty != nil && cols > 0 && rows > 0 {
				_ = pty.Resize(cols, rows)
			}
		},
		OnCWD: func(dir string) {
			c.PostUI(func() {
				if dir == "" || dir == sess.lastOSC {
					return
				}
				sess.lastOSC = dir
				if c.Prefs.SFTPFollowCWD && sess.SFTPSvc != nil && dir != sess.RemoteCWD {
					c.RefreshRemoteDir(sess, dir)
				}
			})
		},
		OnTitle: func(title string) {
			c.PostUI(func() {
				if title != "" && sess.ConnCfg.Name == "" {
					sess.Title = title
				}
			})
		},
		OnOpenURL: func(rawURL string) {
			_ = mygo.Shell.OpenExternal(rawURL)
		},
		OnClearModifiers: func() {
			c.PostUI(func() {
				c.StickyCtrl = false
				c.StickyAlt = false
			})
		},
		OnFontSize: func(size int) {
			c.PostUI(func() {
				if c.Prefs.TerminalFontSize != size {
					c.Prefs.TerminalFontSize = size
					c.SavePrefs()
				}
			})
		},
		OnCopy: func(text string) {
			if text == "" {
				c.PostUI(func() { c.Notify("未选中任何终端文本", false) })
				return
			}
			mygo.Clipboard.WriteText(text)
			c.PostUI(func() { c.Notify("已复制选中文本", false) })
		},
		InitialConfig: func() termweb.TermConfigEvent {
			return c.readTermConfigSnapshot()
		},
	})
	sess.Bridge = sb
	if c.Win != nil && !c.Win.IsDestroyed() && sess.WebView == nil {
		wv, err := c.Win.NewWebView(mygo.WebViewOptions{
			URL:             "/?sid=" + sess.ID,
			BackgroundColor: hexColor(c.ActivePalette().Island),
		})
		if err != nil {
			sess.WebViewError = vault.SanitizeLogText(err.Error())
			c.Notify("终端 WebView 初始化失败："+sess.WebViewError, true)
			return
		}
		wv.Page().OnWillNavigate(func(ev *mygo.NavigateEvent) {
			u := strings.ToLower(strings.TrimSpace(ev.URL))
			if !strings.HasPrefix(u, "https://mygo.localhost/") && !strings.HasPrefix(u, "mygo://localhost/") {
				ev.PreventDefault()
			}
		})
		sess.WebView = wv
		sess.WebViewError = ""
		sb.AttachPage(wv.Page())
	}
}

func (c *Controller) startDialSession(sess *Session) {
	if sess.CancelDial != nil {
		sess.CancelDial()
	}
	if sess.ReconnectTimer != nil {
		sess.ReconnectTimer.Stop()
		sess.ReconnectTimer = nil
	}
	sess.resetStopBg()
	sess.dialGen++
	gen := sess.dialGen

	dialCtx, cancel := context.WithCancel(c.ctx)
	sess.CancelDial = cancel
	sess.State = SessionConnecting
	sess.ErrorMsg = ""
	sess.StepText = "正在建立 SSH 连接…"

	connCopy := sess.ConnCfg
	assetsSnap := c.snapshotDialAssets()
	forwardsSnap := append([]core.PortForwardRule(nil), c.Forwards...)
	go func() {
		chain, err := c.resolveHopChain(dialCtx, assetsSnap, connCopy, map[string]bool{})
		if err != nil {
			c.finishDialFailure(sess, gen, err)
			return
		}
		defer clearHopSecrets(chain)

		verifier := mewossh.NewHostKeyVerifier(c.Store, func(vCtx context.Context, prompt mewossh.HostKeyPrompt) (mewossh.HostKeyDecision, error) {
			return c.askHostKeyDecision(vCtx, prompt)
		})
		verifier.OnPersisted = func(rec core.KnownHostRecord) {
			c.PostUI(func() { c.ReloadAllFromDB(c.ctx) })
		}

		c.PostUI(func() {
			if sess.dialGen != gen {
				return
			}
			if len(chain) > 1 {
				sess.StepText = fmt.Sprintf("正在穿越 %d 级跳板链握手…", len(chain))
			} else {
				sess.StepText = "正在验证主机指纹与身份认证…"
			}
		})

		dialRes, err := mewossh.DialChain(dialCtx, chain, verifier, func(host, q string, echo bool) (string, error) {
			return c.askInteractiveAuth(dialCtx, host, q, echo, connCopy.ID)
		})
		if err != nil {
			c.finishDialFailure(sess, gen, err)
			return
		}

		cols, rows := 80, 24
		if sess.Bridge != nil {
			if bc, br := sess.Bridge.Size(); bc > 0 && br > 0 {
				cols, rows = bc, br
			}
		}
		ptyConn, err := mewossh.OpenPTYSession(dialRes.Client, cols, rows, connCopy.InitialDir)
		if err != nil {
			_ = dialRes.CloseAll()
			c.finishDialFailure(sess, gen, err)
			return
		}

		if connCopy.ID != "" {
			_ = c.Store.TouchConnectionConnected(c.ctx, connCopy.ID)
		}

		c.PostUI(func() {
			if c.closed.Load() || c.SessionByID(sess.ID) == nil || sess.dialGen != gen || dialCtx.Err() != nil {
				_ = ptyConn.Close()
				_ = dialRes.CloseAll()
				return
			}
			sess.setTransport(dialRes, ptyConn)
			sess.State = SessionConnected
			sess.Retries = 0
			sess.StepText = ""
			sess.ErrorMsg = ""
			sess.RTTText = fmt.Sprintf("%d ms", max(1, dialRes.HandshakeRTT.Milliseconds()))
			c.publishViewSnapshot()
			if sess.Bridge != nil {
				sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "fit"})
			}
			go c.pumpSessionPTY(sess, gen, ptyConn, dialRes)
			go c.initSessionSFTP(dialCtx, sess, dialRes)
			go c.startSessionMonitor(sess, dialRes)
			go c.startAutoPortForwards(sess, dialRes, forwardsSnap)
		})
	}()
}

func (c *Controller) finishDialFailure(sess *Session, gen uint64, err error) {
	if errors.Is(err, context.Canceled) {
		return
	}
	clean := vault.SanitizeLogText(err.Error())
	c.PostUI(func() {
		if c.SessionByID(sess.ID) == nil || sess.dialGen != gen {
			return
		}
		sess.State = SessionDisconnected
		sess.ErrorMsg = clean
		sess.StepText = ""
		c.Notify("连接失败："+c.MaskText(clean, sess.ConnCfg.Username), true)
	})
}

func (c *Controller) pumpSessionPTY(sess *Session, gen uint64, ptyConn *mewossh.PTYConn, dialRes *mewossh.DialResult) {
	buf := make([]byte, 8192)
	for {
		n, err := ptyConn.Read(buf)
		if n > 0 && sess.Bridge != nil {
			sess.Bridge.WriteOutput(buf[:n])
		}
		if err != nil {
			if err != io.EOF {
				clean := vault.SanitizeLogText(err.Error())
				if sess.Bridge != nil {
					sess.Bridge.WriteOutput([]byte("\r\n[连接已断开: " + clean + "]\r\n"))
				}
			} else if sess.Bridge != nil {
				sess.Bridge.WriteOutput([]byte("\r\n[远端会话已结束]\r\n"))
			}
			break
		}
	}

	c.PostUI(func() {
		if c.closed.Load() || c.SessionByID(sess.ID) == nil || sess.dialGen != gen || sess.currentPTY() != ptyConn {
			return
		}
		sess.signalStopBg()
		c.Tunnels.StopClient(dialRes.Client)
		if sess.SFTPSvc != nil {
			_ = sess.SFTPSvc.Close()
			sess.SFTPSvc = nil
		}
		_ = ptyConn.Close()
		_ = dialRes.CloseAll()
		sess.setTransport(nil, nil)
		sess.State = SessionDisconnected
		sess.RTTText = ""

		if c.Prefs.AutoReconnect && sess.Retries < 3 {
			sess.Retries++
			delay := time.Duration(3<<uint(sess.Retries-1)) * time.Second
			sess.StepText = fmt.Sprintf("%d 秒后自动重连 (%d/3)…", int(delay.Seconds()), sess.Retries)
			sess.ReconnectTimer = time.AfterFunc(delay, func() {
				c.PostUI(func() {
					if !c.closed.Load() && c.SessionByID(sess.ID) != nil && sess.dialGen == gen && sess.State == SessionDisconnected {
						c.startDialSession(sess)
					}
				})
			})
		}
	})
}

// ReconnectSession triggers an immediate manual reconnect for a disconnected session.
func (c *Controller) ReconnectSession(sess *Session) {
	if sess == nil {
		return
	}
	sess.Retries = 0
	if pty := sess.currentPTY(); pty != nil {
		_ = pty.Close()
	}
	if sess.SFTPSvc != nil {
		_ = sess.SFTPSvc.Close()
		sess.SFTPSvc = nil
	}
	if sess.DialRes != nil {
		c.Tunnels.StopClient(sess.DialRes.Client)
		_ = sess.DialRes.CloseAll()
	}
	sess.setTransport(nil, nil)
	sess.resetStopBg()
	c.startDialSession(sess)
}

// CloseSession closes an SSH session, releases its WebView, SFTP, monitor and tunnels.
func (c *Controller) CloseSession(id string) {
	idx := slices.IndexFunc(c.Sessions, func(s *Session) bool { return s.ID == id })
	if idx < 0 {
		return
	}
	sess := c.Sessions[idx]
	c.Sessions = append(c.Sessions[:idx], c.Sessions[idx+1:]...)
	c.cleanupSessionResources(sess)
	if c.ActiveSessionID == id {
		if len(c.Sessions) > 0 {
			next := min(idx, len(c.Sessions)-1)
			c.ActiveSessionID = c.Sessions[next].ID
		} else {
			c.ActiveSessionID = ""
		}
	}
	if c.RemoteEditor.SessionID == id {
		c.RemoteEditor = RemoteEditorState{}
	}
	c.Invalidate()
}

func (c *Controller) cleanupSessionResources(sess *Session) {
	if sess == nil {
		return
	}
	if sess.ReconnectTimer != nil {
		sess.ReconnectTimer.Stop()
		sess.ReconnectTimer = nil
	}
	if sess.CancelDial != nil {
		sess.CancelDial()
	}
	sess.signalStopBg()
	if sess.DialRes != nil {
		c.Tunnels.StopClient(sess.DialRes.Client)
	}
	if sess.SFTPSvc != nil {
		_ = sess.SFTPSvc.Close()
		sess.SFTPSvc = nil
	}
	if pty := sess.currentPTY(); pty != nil {
		_ = pty.Close()
	}
	if sess.DialRes != nil {
		_ = sess.DialRes.CloseAll()
	}
	sess.setTransport(nil, nil)
	if c.TermReg != nil {
		c.TermReg.Unregister(sess.ID)
	}
	if sess.WebView != nil {
		sess.WebView.Destroy()
		sess.WebView = nil
	}
}

// SendBytesToActive writes raw bytes (e.g. from mobile accessory keys) to the active PTY.
func (c *Controller) SendBytesToActive(data []byte) {
	sess := c.ActiveSession()
	if sess == nil || len(data) == 0 {
		return
	}
	pty := sess.currentPTY()
	if pty == nil {
		return
	}
	out := data
	if len(data) == 1 && (c.StickyCtrl || c.StickyAlt) {
		b := data[0]
		if c.StickyCtrl {
			if b >= 'a' && b <= 'z' {
				b = b - 'a' + 1
			} else if b >= 'A' && b <= 'Z' {
				b = b - 'A' + 1
			}
			out = []byte{b}
		}
		if c.StickyAlt {
			out = append([]byte{0x1b}, out...)
		}
		c.StickyCtrl = false
		c.StickyAlt = false
		c.syncStickyModifiers(sess)
	}
	_, _ = pty.Write(out)
	if sess.WebView != nil && !sess.WebView.IsDestroyed() {
		sess.WebView.Focus()
	}
	if c.Prefs.HapticsEnabled {
		mygo.Haptics.Selection()
	}
}

// ToggleStickyCtrl toggles the sticky Ctrl state and synchronizes it to xterm.js.
func (c *Controller) ToggleStickyCtrl() {
	c.StickyCtrl = !c.StickyCtrl
	sess := c.ActiveSession()
	c.syncStickyModifiers(sess)
	if sess != nil && sess.WebView != nil && !sess.WebView.IsDestroyed() {
		sess.WebView.Focus()
	}
	if c.Prefs.HapticsEnabled {
		mygo.Haptics.Selection()
	}
}

// ToggleStickyAlt toggles the sticky Alt state and synchronizes it to xterm.js.
func (c *Controller) ToggleStickyAlt() {
	c.StickyAlt = !c.StickyAlt
	sess := c.ActiveSession()
	c.syncStickyModifiers(sess)
	if sess != nil && sess.WebView != nil && !sess.WebView.IsDestroyed() {
		sess.WebView.Focus()
	}
	if c.Prefs.HapticsEnabled {
		mygo.Haptics.Selection()
	}
}

func (c *Controller) syncStickyModifiers(sess *Session) {
	if sess == nil || sess.Bridge == nil {
		return
	}
	sess.Bridge.SendCommand(termweb.TermCommandEvent{
		Op:   "modifiers",
		Ctrl: c.StickyCtrl,
		Alt:  c.StickyAlt,
	})
}

// PasteClipboardToActive pastes text from Android clipboard into the active SSH terminal.
func (c *Controller) PasteClipboardToActive() {
	sess := c.ActiveSession()
	if sess == nil {
		return
	}
	pty := sess.currentPTY()
	if pty == nil {
		return
	}
	go func() {
		text := mygo.Clipboard.ReadText()
		if text == "" {
			c.PostUI(func() { c.Notify("剪贴板为空", false) })
			return
		}
		_, _ = pty.Write([]byte(text))
	}()
}

// CopySelectionFromActive asks xterm.js to send the selected text back to native clipboard.
func (c *Controller) CopySelectionFromActive() {
	sess := c.ActiveSession()
	if sess == nil || sess.Bridge == nil {
		return
	}
	sess.Bridge.SendCommand(termweb.TermCommandEvent{Op: "copy"})
}

func (c *Controller) resolveHopChain(ctx context.Context, snap dialAssetsSnapshot, target core.Connection, visited map[string]bool) ([]mewossh.ResolvedHop, error) {
	if target.ID != "" {
		if visited[target.ID] {
			return nil, fmt.Errorf("检测到跳板循环引用 (%s)", target.Name)
		}
		visited[target.ID] = true
	}

	var hops []mewossh.ResolvedHop
	for _, jumpRef := range target.JumpChain {
		jumpRef = strings.TrimSpace(jumpRef)
		if jumpRef == "" {
			continue
		}
		var jumpConn core.Connection
		found := false
		for _, candidate := range snap.connections {
			if candidate.ID == jumpRef || candidate.Name == jumpRef {
				jumpConn = candidate
				found = true
				break
			}
		}
		if !found {
			parsed, err := core.ParseQuickConnect(jumpRef)
			if err != nil {
				return nil, fmt.Errorf("无法解析跳板机 %q: %w", jumpRef, err)
			}
			jumpConn = parsed
		}
		sub, err := c.resolveHopChain(ctx, snap, jumpConn, visited)
		if err != nil {
			return nil, err
		}
		hops = append(hops, sub...)
	}

	hop, err := c.resolveSingleHop(ctx, snap, target)
	if err != nil {
		return nil, err
	}
	hops = append(hops, hop)
	return hops, nil
}

func (c *Controller) resolveSingleHop(ctx context.Context, snap dialAssetsSnapshot, conn core.Connection) (mewossh.ResolvedHop, error) {
	hop := mewossh.ResolvedHop{Conn: conn}
	if conn.CredentialSecretID != "" {
		if b, err := c.Store.GetSecret(ctx, c.Vault, conn.CredentialSecretID, core.SecretPassword); err == nil {
			hop.Password = string(b)
			clear(b)
		}
	}
	if conn.KeyID != "" {
		for _, k := range snap.sshKeys {
			if k.ID == conn.KeyID {
				if priv, err := c.Store.GetSecret(ctx, c.Vault, k.PrivateKeySecretID, core.SecretPrivateKey); err == nil {
					hop.PrivateKey = priv
				}
				if k.PassphraseSecretID != "" {
					if pass, err := c.Store.GetSecret(ctx, c.Vault, k.PassphraseSecretID, core.SecretKeyPassphrase); err == nil {
						hop.Passphrase = pass
					}
				}
				break
			}
		}
	}
	if conn.TOTPSecretID != "" {
		if seed, err := c.Store.GetSecret(ctx, c.Vault, conn.TOTPSecretID, core.SecretTOTPSeed); err == nil {
			hop.TOTPSeed = string(seed)
			clear(seed)
		}
	}
	if conn.ProxyID != "" {
		for _, prx := range snap.proxies {
			if prx.ID == conn.ProxyID {
				pCopy := prx
				hop.Proxy = &pCopy
				if prx.PasswordSecretID != "" {
					if pass, err := c.Store.GetSecret(ctx, c.Vault, prx.PasswordSecretID, core.SecretProxyPassword); err == nil {
						hop.ProxyPass = string(pass)
						clear(pass)
					}
				}
				break
			}
		}
	}
	return hop, nil
}

func clearHopSecrets(chain []mewossh.ResolvedHop) {
	for i := range chain {
		clear(chain[i].PrivateKey)
		clear(chain[i].Passphrase)
		chain[i].Password = ""
		chain[i].TOTPSeed = ""
		chain[i].ProxyPass = ""
	}
}

func (c *Controller) askHostKeyDecision(ctx context.Context, prompt mewossh.HostKeyPrompt) (mewossh.HostKeyDecision, error) {
	ch := make(chan mewossh.HostKeyDecision, 1)
	item := &PendingHostKeyPrompt{Prompt: prompt, DecisionCh: ch}
	c.PostUI(func() {
		if c.PendingHostKey == nil {
			c.PendingHostKey = item
			c.hostKeySheetOpen = true
		} else {
			c.hostKeyQueue = append(c.hostKeyQueue, item)
		}
	})
	select {
	case dec := <-ch:
		return dec, nil
	case <-ctx.Done():
		c.PostUI(func() {
			if c.PendingHostKey == item {
				c.advanceHostKeyQueue()
			} else {
				c.hostKeyQueue = slices.DeleteFunc(c.hostKeyQueue, func(p *PendingHostKeyPrompt) bool { return p == item })
			}
		})
		return mewossh.HostKeyReject, ctx.Err()
	}
}

func (c *Controller) advanceHostKeyQueue() {
	if len(c.hostKeyQueue) > 0 {
		c.PendingHostKey = c.hostKeyQueue[0]
		c.hostKeyQueue = c.hostKeyQueue[1:]
		c.hostKeySheetOpen = true
		return
	}
	c.PendingHostKey = nil
	c.hostKeySheetOpen = false
}

func (c *Controller) askInteractiveAuth(ctx context.Context, host, prompt string, echo bool, connID string) (string, error) {
	ch := make(chan authPromptReply, 1)
	item := &PendingAuthPrompt{
		HostLabel:   host,
		PromptLabel: prompt,
		Echo:        echo,
		ConnID:      connID,
		ReplyCh:     ch,
	}
	c.PostUI(func() {
		if c.PendingAuth == nil {
			c.PendingAuth = item
			c.authSheetOpen = true
		} else {
			c.authQueue = append(c.authQueue, item)
		}
	})
	select {
	case rep := <-ch:
		if !rep.ok {
			return "", errors.New("用户取消了身份验证")
		}
		return rep.value, nil
	case <-ctx.Done():
		c.PostUI(func() {
			if c.PendingAuth == item {
				c.advanceAuthQueue()
			} else {
				c.authQueue = slices.DeleteFunc(c.authQueue, func(p *PendingAuthPrompt) bool { return p == item })
			}
		})
		return "", ctx.Err()
	}
}

func (c *Controller) advanceAuthQueue() {
	if len(c.authQueue) > 0 {
		c.PendingAuth = c.authQueue[0]
		c.authQueue = c.authQueue[1:]
		c.authSheetOpen = true
		return
	}
	c.PendingAuth = nil
	c.authSheetOpen = false
}

// ResolveHostKeyPrompt delivers the user's host fingerprint decision.
func (c *Controller) ResolveHostKeyPrompt(dec mewossh.HostKeyDecision) {
	p := c.PendingHostKey
	if p == nil {
		return
	}
	c.advanceHostKeyQueue()
	select {
	case p.DecisionCh <- dec:
	default:
	}
}

// ResolveAuthPrompt delivers the user's interactive authentication answer.
func (c *Controller) ResolveAuthPrompt(ok bool) {
	p := c.PendingAuth
	if p == nil {
		return
	}
	val := p.Input
	p.Input = ""
	save := ok && p.SaveToVault && p.ConnID != "" && val != "" && !p.Echo
	connID := p.ConnID
	c.advanceAuthQueue()
	if save {
		conns := append([]core.Connection(nil), c.Connections...)
		go c.saveInteractivePasswordToVault(conns, connID, val)
	}
	select {
	case p.ReplyCh <- authPromptReply{value: val, ok: ok}:
	default:
	}
}

func (c *Controller) saveInteractivePasswordToVault(conns []core.Connection, connID, password string) {
	if c.Vault.IsLocked() {
		return
	}
	for _, conn := range conns {
		if conn.ID != connID {
			continue
		}
		raw := []byte(password)
		sid, err := c.Store.PutSecret(c.ctx, c.Vault, conn.CredentialSecretID, core.SecretPassword, raw)
		clear(raw)
		if err != nil {
			return
		}
		conn.CredentialSecretID = sid
		_, _ = c.Store.SaveConnection(c.ctx, conn)
		c.PostUI(func() { c.ReloadAllFromDB(c.ctx) })
		return
	}
}
