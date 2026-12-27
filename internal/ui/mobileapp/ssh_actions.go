package mobileapp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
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

// mobileReconnectDelays matches desktop session_recovery.go exponential backoff (5 attempts).
var mobileReconnectDelays = []time.Duration{
	2 * time.Second,
	4 * time.Second,
	8 * time.Second,
	16 * time.Second,
	30 * time.Second,
}

func isTransientDialError(err error) bool {
	if err == nil {
		return false
	}
	var netErr *net.OpError
	return errors.As(err, &netErr) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
}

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

// ConnectHost activates an existing connecting/connected session for conn.ID if one exists;
// otherwise it creates a new mobile SSH session and starts dialing asynchronously.
func (c *Controller) ConnectHost(conn core.Connection) *Session {
	if c.Vault.IsLocked() {
		c.VaultState.Locked = true
		c.Notify(c.tr("请先解锁凭据保险箱"), true)
		return nil
	}
	if conn.ID != "" {
		for _, existing := range c.Sessions {
			if existing.ConnCfg.ID == conn.ID && (existing.State == SessionConnecting || existing.State == SessionConnected) {
				c.ActiveSessionID = existing.ID
				c.SwitchTab(TabTerminal)
				c.syncStickyModifiers(existing)
				c.Invalidate()
				return existing
			}
		}
	}
	return c.openNewHostSession(conn)
}

// ConnectHostNewSession explicitly opens a fresh SSH session for conn even if
// another session for the same host is already connecting or connected.
func (c *Controller) ConnectHostNewSession(conn core.Connection) *Session {
	if c.Vault.IsLocked() {
		c.VaultState.Locked = true
		c.Notify(c.tr("请先解锁凭据保险箱"), true)
		return nil
	}
	return c.openNewHostSession(conn)
}

func (c *Controller) openNewHostSession(conn core.Connection) *Session {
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
		ConnectProgress: 0.25,
		StepText:        c.tr("正在建立 SSH 连接…"),
		SearchIndex:     -1,
		StopBgCh:        make(chan struct{}),
		metricRefreshCh: make(chan struct{}, 1),
	}
	c.Sessions = append(c.Sessions, sess)
	c.ActiveSessionID = sid
	c.SwitchTab(TabTerminal)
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
			if len(data) == 0 {
				return
			}
			if pty := sess.currentPTY(); pty != nil {
				_, _ = pty.Write(data)
			}
			for _, target := range c.readBroadcastTargets() {
				if target == sess {
					continue
				}
				if pty := target.currentPTY(); pty != nil {
					_, _ = pty.Write(data)
				}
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
				c.PostUI(func() { c.Notify(c.tr("未选中任何终端文本"), false) })
				return
			}
			mygo.Clipboard.WriteText(text)
			c.PostUI(func() { c.Notify(c.tr("已复制选中文本"), false) })
		},
		OnSearchResults: func(index, count int) {
			c.PostUI(func() {
				if c.SessionByID(sess.ID) == nil {
					return
				}
				sess.SearchIndex = index
				sess.SearchCount = count
			})
		},
		InitialConfig: func() termweb.TermConfigEvent {
			return c.readTermConfigSnapshot()
		},
	})
	sess.Bridge = sb
	if c.Win != nil && !c.Win.IsDestroyed() && sess.WebView == nil {
		cfg := TerminalConfigForPrefs(c.ActivePalette(), c.Prefs)
		bg := cfg.Theme.Background
		if bg == "" {
			bg = hexColor(TerminalViewportColor(c.ActivePalette(), c.Prefs))
		}
		wv, err := c.Win.NewWebView(mygo.WebViewOptions{
			URL:             "/?sid=" + sess.ID,
			BackgroundColor: bg,
		})
		if err != nil {
			sess.WebViewError = vault.SanitizeLogText(err.Error())
			c.Notify(c.tr("终端 WebView 初始化失败：")+sess.WebViewError, true)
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
	sess.ReconnectAt = time.Time{}
	sess.ConnectCancelled = false
	sess.AutoReconnectStopped = false
	sess.resetStopBg()
	sess.dialGen++
	gen := sess.dialGen

	dialCtx, cancel := context.WithCancel(c.ctx)
	sess.CancelDial = cancel
	sess.State = SessionConnecting
	sess.ConnectProgress = 0.25
	sess.ErrorMsg = ""
	sess.StepText = c.tr("正在建立 SSH 连接…")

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

		if len(chain) > 1 {
			jumpCount := len(chain) - 1
			c.PostUI(func() {
				if c.SessionByID(sess.ID) == nil || sess.dialGen != gen || sess.State != SessionConnecting {
					return
				}
				sess.ConnectProgress = 0.45
				sess.StepText = c.trf("正在通过 %d 级 SSH 跳板…", jumpCount)
			})
		}

		dialRes, err := mewossh.DialChain(dialCtx, chain, verifier, func(host, q string, echo bool) (string, error) {
			return c.askInteractiveAuth(dialCtx, host, q, echo, connCopy.ID)
		})
		if err != nil {
			c.finishDialFailure(sess, gen, err)
			return
		}

		c.PostUI(func() {
			if c.SessionByID(sess.ID) == nil || sess.dialGen != gen || sess.State != SessionConnecting {
				return
			}
			sess.ConnectProgress = 0.82
			sess.StepText = c.tr("认证通过，正在初始化终端…")
		})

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
			if c.closed.Load() || c.SessionByID(sess.ID) == nil || sess.dialGen != gen || sess.ConnectCancelled {
				_ = ptyConn.Close()
				_ = dialRes.CloseAll()
				return
			}
			sess.setTransport(dialRes, ptyConn)
			sess.State = SessionConnected
			sess.ConnectProgress = 1.0
			sess.ConnectCancelled = false
			sess.AutoReconnectStopped = false
			sess.Retries = 0
			sess.ReconnectAt = time.Time{}
			sess.StepText = ""
			sess.ErrorMsg = ""
			sess.RTTText = fmt.Sprintf("%d ms", max(1, dialRes.HandshakeRTT.Milliseconds()))
			c.publishViewSnapshot()
			c.Notify(c.trf("已连接 %s (%s)", c.MaskText(sess.Title, sess.ConnCfg.Username), sess.RTTText), false)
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
	transient := isTransientDialError(err)
	clean := vault.SanitizeLogText(err.Error())
	c.PostUI(func() {
		if c.SessionByID(sess.ID) == nil || sess.dialGen != gen || sess.ConnectCancelled {
			return
		}
		sess.State = SessionDisconnected
		sess.ConnectProgress = 0
		sess.ErrorMsg = clean
		sess.StepText = ""
		c.Notify(c.tr("连接失败：")+c.MaskText(clean, sess.ConnCfg.Username), true)
		if transient && c.Prefs.AutoReconnect && !sess.ConnectCancelled && !sess.AutoReconnectStopped {
			c.scheduleAutoReconnect(sess, gen)
		}
	})
}

func (c *Controller) scheduleAutoReconnect(sess *Session, gen uint64) {
	if sess == nil || !c.Prefs.AutoReconnect || sess.ConnectCancelled || sess.AutoReconnectStopped ||
		sess.Retries >= len(mobileReconnectDelays) || c.Vault.IsLocked() || c.closed.Load() {
		return
	}
	if sess.ReconnectTimer != nil {
		sess.ReconnectTimer.Stop()
		sess.ReconnectTimer = nil
	}
	delay := mobileReconnectDelays[sess.Retries]
	sess.Retries++
	deadline := time.Now().Add(delay)
	sess.ReconnectAt = deadline
	sec := max(1, int((delay+time.Second-1)/time.Second))
	sess.StepText = c.trf("将在 %d 秒后自动重连 (%d/%d)", sec, sess.Retries, len(mobileReconnectDelays))
	sess.ReconnectTimer = time.AfterFunc(delay, func() {
		c.PostUI(func() {
			if c.closed.Load() || c.SessionByID(sess.ID) == nil || sess.dialGen != gen ||
				sess.State != SessionDisconnected || sess.ConnectCancelled || sess.AutoReconnectStopped ||
				!sess.ReconnectAt.Equal(deadline) || !c.Prefs.AutoReconnect || c.Vault.IsLocked() {
				return
			}
			sess.ReconnectTimer = nil
			sess.ReconnectAt = time.Time{}
			c.startDialSession(sess)
		})
	})
}

// CancelDialSession aborts an in-progress dial and keeps the session open in a
// canceled disconnected card so the user can retry or edit host settings.
func (c *Controller) CancelDialSession(sess *Session) {
	if sess == nil {
		return
	}
	sess.dialGen++
	if sess.CancelDial != nil {
		sess.CancelDial()
		sess.CancelDial = nil
	}
	if sess.ReconnectTimer != nil {
		sess.ReconnectTimer.Stop()
		sess.ReconnectTimer = nil
	}
	sess.ReconnectAt = time.Time{}
	sess.AutoReconnectStopped = true
	sess.ConnectCancelled = true
	sess.ConnectProgress = 0
	sess.State = SessionDisconnected
	sess.StepText = ""
	sess.ErrorMsg = ""
	c.publishViewSnapshot()
	c.Notify(c.tr("已取消连接"), false)
	c.Invalidate()
}

// StopAutoReconnect cancels any pending auto-reconnect timer on sess.
func (c *Controller) StopAutoReconnect(sess *Session) {
	if sess == nil {
		return
	}
	if sess.ReconnectTimer != nil {
		sess.ReconnectTimer.Stop()
		sess.ReconnectTimer = nil
	}
	sess.ReconnectAt = time.Time{}
	sess.AutoReconnectStopped = true
	sess.StepText = ""
	c.Notify(c.tr("已停止自动重连"), false)
	c.Invalidate()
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
		if c.RemoteSearch.SessionID == sess.ID {
			c.StopRemoteSearch()
		}
		if c.TailViewer.SessionID == sess.ID {
			c.CloseTailViewer()
		}
		if c.IPPurity.SessionID == sess.ID {
			c.StopIPPurityLookup()
		}
		_ = ptyConn.Close()
		_ = dialRes.CloseAll()
		sess.setTransport(nil, nil)
		sess.State = SessionDisconnected
		sess.ConnectProgress = 0
		sess.RTTText = ""
		c.publishViewSnapshot()

		c.scheduleAutoReconnect(sess, gen)
	})
}

// ReconnectSession triggers an immediate manual reconnect for a disconnected session.
func (c *Controller) ReconnectSession(sess *Session) {
	if sess == nil {
		return
	}
	sess.Retries = 0
	sess.ConnectCancelled = false
	sess.AutoReconnectStopped = false
	sess.ReconnectAt = time.Time{}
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
	delete(c.BroadcastTargets, id)
	if c.SnippetRun.SelectedSessions != nil {
		delete(c.SnippetRun.SelectedSessions, id)
	}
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
	if c.RemoteSearch.SessionID == id {
		c.StopRemoteSearch()
		c.RemoteSearch.Open = false
	}
	if c.TailViewer.SessionID == id {
		c.CloseTailViewer()
	}
	if c.IPPurity.SessionID == id {
		c.StopIPPurityLookup()
	}
	c.publishViewSnapshot()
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

func (c *Controller) connectedSessions() []*Session {
	out := make([]*Session, 0, len(c.Sessions))
	for _, s := range c.Sessions {
		if s.State == SessionConnected && s.currentPTY() != nil {
			out = append(out, s)
		}
	}
	return out
}

func (c *Controller) activeBroadcastTargets() []*Session {
	if !c.BroadcastEnabled || len(c.BroadcastTargets) == 0 {
		return nil
	}
	out := make([]*Session, 0, len(c.BroadcastTargets))
	for _, s := range c.Sessions {
		if s.State == SessionConnected && s.currentPTY() != nil && c.BroadcastTargets[s.ID] {
			out = append(out, s)
		}
	}
	return out
}

func (c *Controller) defaultInputTargets() []*Session {
	if targets := c.activeBroadcastTargets(); len(targets) > 0 {
		return targets
	}
	if sess := c.ActiveSession(); sess != nil && sess.currentPTY() != nil {
		return []*Session{sess}
	}
	return nil
}

func (c *Controller) writeBytesToSessions(data []byte, targets []*Session) int {
	if len(data) == 0 || len(targets) == 0 {
		return 0
	}
	seen := make(map[string]bool, len(targets))
	sent := 0
	for _, s := range targets {
		if s == nil || seen[s.ID] {
			continue
		}
		seen[s.ID] = true
		if pty := s.currentPTY(); pty != nil {
			_, _ = pty.Write(data)
			sent++
		}
	}
	return sent
}

// SetBroadcastEnabled toggles multi-session broadcast mode. When enabling with no
// targets chosen yet, all currently connected sessions are selected by default.
func (c *Controller) SetBroadcastEnabled(on bool) {
	if c.BroadcastTargets == nil {
		c.BroadcastTargets = make(map[string]bool)
	}
	c.BroadcastEnabled = on
	if on && len(c.activeBroadcastTargets()) == 0 {
		for _, s := range c.connectedSessions() {
			c.BroadcastTargets[s.ID] = true
		}
	}
	c.publishViewSnapshot()
	c.Invalidate()
}

// SetBroadcastTarget adds or removes one session from the broadcast target set.
func (c *Controller) SetBroadcastTarget(sessionID string, selected bool) {
	if c.BroadcastTargets == nil {
		c.BroadcastTargets = make(map[string]bool)
	}
	if selected {
		c.BroadcastTargets[sessionID] = true
	} else {
		delete(c.BroadcastTargets, sessionID)
	}
	c.publishViewSnapshot()
	c.Invalidate()
}

// SelectAllBroadcastTargets selects all currently connected sessions for broadcast.
func (c *Controller) SelectAllBroadcastTargets() {
	if c.BroadcastTargets == nil {
		c.BroadcastTargets = make(map[string]bool)
	}
	for _, s := range c.connectedSessions() {
		c.BroadcastTargets[s.ID] = true
	}
	c.publishViewSnapshot()
	c.Invalidate()
}

// ClearBroadcastTargets clears all broadcast selections.
func (c *Controller) ClearBroadcastTargets() {
	c.BroadcastTargets = make(map[string]bool)
	c.publishViewSnapshot()
	c.Invalidate()
}

// SendBytesToActive writes raw bytes (e.g. from mobile accessory keys) to the active PTY,
// or fans out to all selected broadcast targets when broadcast mode is active.
func (c *Controller) SendBytesToActive(data []byte) {
	targets := c.defaultInputTargets()
	if len(targets) == 0 || len(data) == 0 {
		return
	}
	sess := c.ActiveSession()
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
	c.writeBytesToSessions(out, targets)
	if sess != nil && sess.WebView != nil && !sess.WebView.IsDestroyed() {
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

func isMultilineText(s string) bool {
	return strings.ContainsAny(s, "\r\n")
}

func countPasteLines(s string) int {
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	norm = strings.ReplaceAll(norm, "\r", "\n")
	trimmed := strings.TrimSuffix(norm, "\n")
	if trimmed == "" {
		return 1
	}
	return strings.Count(trimmed, "\n") + 1
}

// PasteClipboardToActive pastes text from Android clipboard into the active SSH terminal
// (or selected broadcast targets). Multiline text triggers a safety confirmation sheet
// when MultilinePasteConfirm is enabled.
func (c *Controller) PasteClipboardToActive() {
	if len(c.defaultInputTargets()) == 0 {
		return
	}
	reader := c.readClipboard
	if reader == nil {
		reader = mygo.Clipboard.ReadText
	}
	go func() {
		text := reader()
		c.PostUI(func() {
			if text == "" {
				c.Notify(c.tr("剪贴板为空"), false)
				return
			}
			if c.Prefs.MultilinePasteConfirm && isMultilineText(text) {
				c.PendingPaste = PendingPasteState{
					Open:                 true,
					Text:                 text,
					LineCount:            countPasteLines(text),
					StripTrailingNewline: true,
				}
				c.Invalidate()
				return
			}
			c.writeBytesToSessions([]byte(text), c.defaultInputTargets())
		})
	}()
}

// ConfirmPendingPaste writes the confirmed multiline clipboard payload to target PTYs.
func (c *Controller) ConfirmPendingPaste() {
	if !c.PendingPaste.Open {
		return
	}
	text := c.PendingPaste.Text
	if c.PendingPaste.StripTrailingNewline {
		text = strings.TrimRight(text, "\r\n")
	}
	c.PendingPaste = PendingPasteState{}
	if text != "" {
		c.writeBytesToSessions([]byte(text), c.defaultInputTargets())
	}
	c.Invalidate()
}

// CancelPendingPaste dismisses the multiline paste confirmation sheet without sending.
func (c *Controller) CancelPendingPaste() {
	c.PendingPaste = PendingPasteState{}
	c.Invalidate()
}

// ExecuteQuickCommand sends TermCmdInput followed by carriage return to active/broadcast targets
// and appends it to the bounded 30-entry command history.
func (c *Controller) ExecuteQuickCommand() {
	cmd := strings.TrimRight(c.TermCmdInput, "\r\n")
	if strings.TrimSpace(cmd) == "" {
		return
	}
	targets := c.defaultInputTargets()
	if len(targets) == 0 {
		c.Notify(c.tr("活跃 SSH 会话已断开"), true)
		return
	}
	if len(c.TermCmdHistory) == 0 || c.TermCmdHistory[len(c.TermCmdHistory)-1] != cmd {
		c.TermCmdHistory = append(c.TermCmdHistory, cmd)
		if len(c.TermCmdHistory) > 30 {
			c.TermCmdHistory = c.TermCmdHistory[len(c.TermCmdHistory)-30:]
		}
	}
	c.TermCmdHistIdx = -1
	c.TermCmdInput = ""
	sent := c.writeBytesToSessions([]byte(cmd+"\r"), targets)
	if sent > 1 {
		c.Notify(c.trf("已发送到 %d 台主机", sent), false)
	}
	c.Invalidate()
}

// QuickCommandHistoryPrev recalls the previous command from TermCmdHistory.
func (c *Controller) QuickCommandHistoryPrev() {
	if len(c.TermCmdHistory) == 0 {
		return
	}
	if c.TermCmdHistIdx < 0 || c.TermCmdHistIdx >= len(c.TermCmdHistory) {
		c.TermCmdHistIdx = len(c.TermCmdHistory) - 1
	} else if c.TermCmdHistIdx > 0 {
		c.TermCmdHistIdx--
	}
	c.TermCmdInput = c.TermCmdHistory[c.TermCmdHistIdx]
}

// QuickCommandHistoryNext steps forward through TermCmdHistory toward a fresh prompt.
func (c *Controller) QuickCommandHistoryNext() {
	if len(c.TermCmdHistory) == 0 || c.TermCmdHistIdx < 0 {
		return
	}
	if c.TermCmdHistIdx < len(c.TermCmdHistory)-1 {
		c.TermCmdHistIdx++
		c.TermCmdInput = c.TermCmdHistory[c.TermCmdHistIdx]
	} else {
		c.TermCmdHistIdx = -1
		c.TermCmdInput = ""
	}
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
	return c.resolveHopChainWithDraft(ctx, snap, target, "", "", visited)
}

func (c *Controller) resolveHopChainWithDraft(ctx context.Context, snap dialAssetsSnapshot, target core.Connection, draftPass, draftTOTP string, visited map[string]bool) ([]mewossh.ResolvedHop, error) {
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
		sub, err := c.resolveHopChainWithDraft(ctx, snap, jumpConn, "", "", visited)
		if err != nil {
			return nil, err
		}
		hops = append(hops, sub...)
	}

	hop, err := c.resolveSingleHop(ctx, snap, target, draftPass, draftTOTP)
	if err != nil {
		return nil, err
	}
	hops = append(hops, hop)
	return hops, nil
}

func (c *Controller) resolveSingleHop(ctx context.Context, snap dialAssetsSnapshot, conn core.Connection, draftPass, draftTOTP string) (mewossh.ResolvedHop, error) {
	hop := mewossh.ResolvedHop{Conn: conn}
	if draftPass != "" {
		hop.Password = draftPass
	} else if conn.CredentialSecretID != "" {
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
	if draftTOTP != "" {
		hop.TOTPSeed = draftTOTP
	} else if conn.TOTPSecretID != "" {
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
