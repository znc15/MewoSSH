package mobileapp

import (
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"mewossh/internal/core"
	"mewossh/internal/monitor"
	mewosftp "mewossh/internal/sftp"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/storage"
	mewosync "mewossh/internal/sync"
	"mewossh/internal/ui/geetest"
	"mewossh/internal/ui/mobileapp/termweb"
	"mewossh/internal/vault"

	"github.com/egoist/mygo/plugins/biometrics"
	"github.com/egoist/mygo/ui"
	gossh "golang.org/x/crypto/ssh"
)

type mockBiometric struct {
	mu          sync.Mutex
	kind        biometrics.Kind
	authErr     error
	savedMaster []byte
	authCalls   int
}

func (m *mockBiometric) Available(_ context.Context) (biometrics.Kind, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.kind, nil
}

func (m *mockBiometric) Authenticate(_ context.Context, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.authCalls++
	return m.authErr
}

func (m *mockBiometric) SaveMasterPass(pass string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.savedMaster = append([]byte(nil), pass...)
	return nil
}

func (m *mockBiometric) LoadMasterPass() ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.savedMaster) == 0 {
		return nil, errors.New("not found")
	}
	return append([]byte(nil), m.savedMaster...), nil
}

func (m *mockBiometric) ClearMasterPass() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	clear(m.savedMaster)
	m.savedMaster = nil
	return nil
}

func newTestController(t *testing.T) *Controller {
	t.Helper()
	dir := t.TempDir()
	ctrl, err := NewController(context.Background(), dir, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(func() { ctrl.Close() })
	return ctrl
}

func waitUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", desc)
}

func joinedTexts(tt *ui.Tester) string {
	return strings.Join(tt.Texts(), "\n")
}

func TestMobileTabsTouchNavigationAndSafeArea(t *testing.T) {
	ctrl := newTestController(t)
	ctrl.HostForm = HostFormState{
		Open: true, Name: "生产网关", Host: "198.51.100.42", Port: "2222",
		Username: "deploy", GroupName: "生产", AuthTypeIdx: 1, PasswordInput: "secret-pass",
		TagsText: "prod, hk", JumpChainText: "bastion.example.test", MonitorOn: true,
	}
	if err := ctrl.SaveHostForm(); err != nil {
		t.Fatalf("SaveHostForm: %v", err)
	}

	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.SetInsets(44, 0, 34, 0)
	tt.Frame()

	// Verify host card renders with real endpoint when privacy mask is off.
	if got := joinedTexts(tt); !strings.Contains(got, "生产网关") || !strings.Contains(got, "198.51.100.42") {
		t.Fatalf("expected host in view, got: %s", got)
	}

	// Enable privacy mask and ensure raw IP & username do not leak.
	ctrl.Prefs.PrivacyMask = true
	tt.Frame()
	if got := joinedTexts(tt); strings.Contains(got, "198.51.100.42") || strings.Contains(got, "deploy@") {
		t.Fatalf("privacy mask leaked raw endpoint: %s", got)
	}

	// Touch-navigate through all 5 bottom navigation tabs and all 4 tool sub-tabs.
	for _, tab := range []int{TabTerminal, TabSFTP, TabTools, TabSettings, TabHosts} {
		ctrl.ActiveTab = tab
		tt.Frame()
	}
	ctrl.ActiveTab = TabTools
	for _, sub := range []int{ToolMonitor, ToolSnippets, ToolTunnels, ToolKeys} {
		ctrl.ActiveToolTab = sub
		tt.Frame()
	}

	// Verify real finger tap on bottom Settings tab using FingerDown / FingerUp.
	r, ok := tt.Find("设置")
	if !ok {
		t.Fatalf("expected bottom nav label 设置 to be rendered")
	}
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	tt.FingerDown(cx, cy)
	tt.FingerUp(cx, cy)
	tt.Frame()
	if ctrl.ActiveTab != TabSettings {
		t.Fatalf("expected Finger tap to switch to TabSettings (%d) at (%.1f,%.1f), got %d", TabSettings, cx, cy, ctrl.ActiveTab)
	}

	// Simulate Android soft keyboard raised (bottom inset > 120): bottom nav hides cleanly.
	tt.SetInsets(44, 0, 300, 0)
	ctrl.ActiveTab = TabTerminal
	tt.Frame()
}

func TestMobileKeyGenReferenceGuardAndBiometricVault(t *testing.T) {
	ctrl := newTestController(t)
	bio := &mockBiometric{kind: biometrics.TouchID}
	ctrl.Bio = bio
	ctrl.CheckBiometricAvailabilityAsync()
	waitUntil(t, 2*time.Second, func() bool { return ctrl.VaultState.BioAvailable }, "biometric availability")

	// Generate an Ed25519 key in background.
	ctrl.KeyForm = KeyFormState{Open: true, Mode: 0, Name: "主力密钥", AlgoIdx: 0, Comment: "android@mewo"}
	ctrl.SubmitKeyFormAsync()
	waitUntil(t, 5*time.Second, func() bool { return len(ctrl.SSHKeys) == 1 }, "generated SSH key")
	key := ctrl.SSHKeys[0]
	if !strings.HasPrefix(key.FingerprintSHA256, "SHA256:") {
		t.Fatalf("unexpected fingerprint: %s", key.FingerprintSHA256)
	}

	// Attach key to a host and verify reference guard blocks deletion.
	ctrl.HostForm = HostFormState{
		Open: true, Name: "应用服", Host: "10.0.0.8", Port: "22",
		Username: "ops", AuthTypeIdx: 0, SelectedKeyID: key.ID,
	}
	if err := ctrl.SaveHostForm(); err != nil {
		t.Fatalf("SaveHostForm: %v", err)
	}
	ctrl.DeleteSSHKey(key)
	if len(ctrl.SSHKeys) != 1 {
		t.Fatalf("expected referenced key deletion to be blocked")
	}

	// Switch to Master Password, enable biometric unlock, lock, then unlock via biometrics.
	ctrl.SwitchToMasterPasswordAsync("MySecretPass123", "MySecretPass123")
	waitUntil(t, 5*time.Second, func() bool { return ctrl.Vault.Mode() == vault.ModeMasterPassword }, "master password mode")

	ctrl.SetBiometricMasterUnlock(true, "MySecretPass123")
	waitUntil(t, 5*time.Second, func() bool { return ctrl.Prefs.BiometricUnlock }, "biometric master bind")

	ctrl.LockVaultNow()
	if !ctrl.IsLockScreenVisible() || !ctrl.Vault.IsLocked() {
		t.Fatalf("expected vault to be locked")
	}

	// Render lock screen on headless phone canvas.
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if !strings.Contains(joinedTexts(tt), "MewoSSH 保险箱已锁定") {
		t.Fatalf("expected lock screen overlay, got: %s", joinedTexts(tt))
	}

	// Unlock via biometrics.
	ctrl.UnlockWithBiometricAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.IsLockScreenVisible() && !ctrl.Vault.IsLocked() }, "biometric unlock")
	if bio.authCalls == 0 {
		t.Fatalf("expected biometric Authenticate call")
	}
}

func TestMobileSnippetsForwardsSyncAndSFTPViews(t *testing.T) {
	ctrl := newTestController(t)

	// Save a parameterized snippet and check variable extraction & danger detection.
	ctrl.SnippetForm = SnippetFormState{
		Open: true, Title: "重启服务", Category: "运维",
		Template: "systemctl restart {{svc=nginx}}", AutoEnter: true,
	}
	if err := ctrl.SaveSnippetForm(); err != nil {
		t.Fatalf("SaveSnippetForm: %v", err)
	}
	if len(ctrl.Snippets) == 0 {
		t.Fatalf("expected saved snippet")
	}

	// Save a -L port forward rule & SOCKS5 proxy.
	ctrl.ProxyForm = ProxyFormState{Open: true, Name: "本地代理", ProtoIdx: 0, Host: "127.0.0.1", Port: "1080"}
	if err := ctrl.SaveProxyForm(); err != nil {
		t.Fatalf("SaveProxyForm: %v", err)
	}
	ctrl.ForwardForm = ForwardFormState{
		Open: true, Name: "数据库隧道", KindIdx: 0, BindAddr: "127.0.0.1", BindPort: "13306",
		TargetHost: "127.0.0.1", TargetPort: "3306", Standalone: true,
	}
	if err := ctrl.SaveForwardForm(); err != nil {
		t.Fatalf("SaveForwardForm: %v", err)
	}
	if len(ctrl.Forwards) != 1 || len(ctrl.Proxies) != 1 {
		t.Fatalf("unexpected forwards=%d proxies=%d", len(ctrl.Forwards), len(ctrl.Proxies))
	}

	// Verify sync backend config persistence.
	ctrl.SwitchSyncBackendAsync(mewosync.BackendWebDAV)
	waitUntil(t, 2*time.Second, func() bool { return ctrl.SyncState.Config.Backend == mewosync.BackendWebDAV }, "switch sync backend")

	// Populate a synthetic connected session to exercise terminal, SFTP, monitor & editor UI rendering.
	sess := &Session{
		ID:      "sess-ui-1",
		Title:   "演示节点",
		ConnCfg: core.Connection{ID: "c1", Name: "演示节点", Host: "203.0.113.5", Port: 22, Username: "ops", MonitorEnabled: true},
		State:   SessionConnected,
		RTTText: "14 ms",
		RemoteCWD: "/etc/nginx",
		RemoteFiles: []mewosftp.FileEntry{
			{Name: "..", FullPath: "/etc", IsParent: true, IsDir: true, SizeText: "—"},
			{Name: "nginx.conf", FullPath: "/etc/nginx/nginx.conf", IsCode: true, SizeBytes: 2048, SizeText: "2.0 KiB", PermText: "-rw-r--r--", Octal: 0o644},
			{Name: ".hidden", FullPath: "/etc/nginx/.hidden", SizeBytes: 12, SizeText: "12 B", PermText: "-rw-------", Octal: 0o600},
		},
		Metrics: core.HostMetricsSnapshot{
			Hostname: "edge-01", PrettyOS: "Ubuntu 24.04", Arch: "amd64", CPUCores: 4,
			CPUPercent: 23.5, MemUsedBytes: 2 << 30, MemTotalBytes: 8 << 30,
			DiskMount: "/", DiskUsedBytes: 20 << 30, DiskTotalBytes: 100 << 30, DiskUsedPct: 20.0,
			NetInterface: "eth0", NetRxBps: 102400, NetTxBps: 51200, UptimeSec: 86400, LoadAvailable: true, Load1: 0.42,
		},
		Processes: []monitor.Process{
			{ProcessMetric: core.ProcessMetric{PID: 1024, User: "www-data", CPUPct: 2.5, MemPct: 1.1, Command: "nginx: worker"}},
		},
	}
	ctrl.Sessions = []*Session{sess}
	ctrl.ActiveSessionID = sess.ID
	ctrl.attachTerminalBridge(sess)
	sess.Bridge.WriteOutput([]byte("ops@edge-01:~$ uptime\r\n"))

	// Render terminal + search + snippets + monitor + SFTP + remote editor + transfers + settings.
	tt := ui.NewTester(ctrl.View, 390, 844)
	ctrl.ActiveTab = TabTerminal
	ctrl.TermSearchOpen = true
	tt.Frame()
	if !strings.Contains(joinedTexts(tt), "演示节点") || !strings.Contains(joinedTexts(tt), "Ctrl") {
		t.Fatalf("terminal view missing session/accessory bar")
	}

	// Sticky modifier toggles.
	ctrl.ToggleStickyCtrl()
	if !ctrl.StickyCtrl {
		t.Fatalf("expected StickyCtrl true")
	}
	ctrl.ToggleStickyAlt()
	if !ctrl.StickyAlt {
		t.Fatalf("expected StickyAlt true")
	}

	// Render Monitor with metrics & process table.
	ctrl.ActiveTab = TabTools
	ctrl.ActiveToolTab = ToolMonitor
	tt.Frame()
	if !strings.Contains(joinedTexts(tt), "23.5%") || !strings.Contains(joinedTexts(tt), "nginx: worker") {
		t.Fatalf("monitor view missing metrics/process: %s", joinedTexts(tt))
	}

	// Verify hidden file filter logic.
	if got := filterSFTPEntries(sess.RemoteFiles, "", false); len(got) != 2 {
		t.Fatalf("expected hidden file filtered out, got %d", len(got))
	}
	if got := filterSFTPEntries(sess.RemoteFiles, "", true); len(got) != 3 {
		t.Fatalf("expected hidden file visible, got %d", len(got))
	}

	// Render Remote Editor & Transfers sheet without panicking.
	ctrl.ActiveTab = TabSFTP
	ctrl.RemoteEditor = RemoteEditorState{Open: true, SessionID: sess.ID, FileName: "nginx.conf", RemotePath: "/etc/nginx/nginx.conf", Content: "worker_processes auto;"}
	tt.Frame()
	ctrl.RemoteEditor.Open = false
	ctrl.TransfersSheet = true
	tt.Frame()
}

func TestMobileEndToEndLoopbackSSHSession(t *testing.T) {
	// Start an in-memory pure-Go SSH server to verify full mobile DialChain -> TOFU -> PTY -> termweb flow.
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := gossh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	srvCfg := &gossh.ServerConfig{
		PasswordCallback: func(meta gossh.ConnMetadata, pass []byte) (*gossh.Permissions, error) {
			if meta.User() == "tester" && string(pass) == "pass123" {
				return &gossh.Permissions{}, nil
			}
			return nil, errors.New("denied")
		},
	}
	srvCfg.AddHostKey(hostSigner)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_, chans, reqs, err := gossh.NewServerConn(conn, srvCfg)
		if err != nil {
			return
		}
		go gossh.DiscardRequests(reqs)
		for nc := range chans {
			if nc.ChannelType() != "session" {
				_ = nc.Reject(gossh.UnknownChannelType, "unsupported")
				continue
			}
			ch, sReqs, err := nc.Accept()
			if err != nil {
				return
			}
			go func() {
				defer ch.Close()
				for req := range sReqs {
					switch req.Type {
					case "pty-req", "window-change":
						_ = req.Reply(true, nil)
					case "shell":
						_ = req.Reply(true, nil)
						_, _ = ch.Write([]byte("HELLO_ANDROID_MEWO\r\n"))
						buf := make([]byte, 64)
						if n, rErr := ch.Read(buf); rErr == nil && n > 0 {
							_, _ = ch.Write([]byte("ECHO:" + string(buf[:n])))
						}
						time.Sleep(80 * time.Millisecond)
						return
					default:
						_ = req.Reply(false, nil)
					}
				}
			}()
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)

	ctrl := newTestController(t)
	ctrl.Prefs.MonitorEnabled = false
	ctrl.Prefs.AutoReconnect = false
	ctrl.HostForm = HostFormState{
		Open: true, Name: "本地测试机", Host: host, Port: strconv.Itoa(port),
		Username: "tester", AuthTypeIdx: 1, PasswordInput: "pass123", MonitorOn: false,
	}
	if err := ctrl.SaveHostForm(); err != nil {
		t.Fatalf("SaveHostForm: %v", err)
	}

	sess := ctrl.ConnectHost(ctrl.Connections[0])
	if sess == nil {
		t.Fatal("ConnectHost returned nil")
	}

	// Auto-approve TOFU host key prompt as the mobile UI sheet would.
	waitUntil(t, 5*time.Second, func() bool { return ctrl.PendingHostKey != nil }, "TOFU host key prompt")
	ctrl.ResolveHostKeyPrompt(mewossh.HostKeyTrustPersist)

	waitUntil(t, 5*time.Second, func() bool { return sess.State == SessionConnected }, "SSH connected")
	waitUntil(t, 5*time.Second, func() bool {
		return strings.Contains(string(sess.Bridge.SnapshotBytes()), "HELLO_ANDROID_MEWO")
	}, "banner output in termweb bridge")

	// Send keystrokes through the mobile accessory pipeline and verify echo back.
	ctrl.SendBytesToActive([]byte("ping\n"))
	waitUntil(t, 5*time.Second, func() bool {
		return strings.Contains(string(sess.Bridge.SnapshotBytes()), "ECHO:ping")
	}, "echoed input in termweb bridge")

	ctrl.CloseSession(sess.ID)
	if len(ctrl.Sessions) != 0 {
		t.Fatalf("expected session closed")
	}
}

func TestMobileReviewRegressions(t *testing.T) {
	ctrl := newTestController(t)

	// 1. SFTP download path traversal guard (Critical #2).
	wantDir := filepath.Join(ctrl.DataDir, "downloads")
	for _, bad := range []string{"../mewossh.db", `..\device.kek`, "..", ".", "/etc/passwd", ""} {
		if _, err := safeLocalDownloadPath(wantDir, bad); err == nil {
			t.Fatalf("expected safeLocalDownloadPath to reject %q", bad)
		}
	}
	dlPath, err := safeLocalDownloadPath(wantDir, "report.log")
	if err != nil {
		t.Fatalf("safeLocalDownloadPath valid file: %v", err)
	}
	if filepath.Dir(dlPath) != wantDir {
		t.Fatalf("unexpected download path %q (want under %q)", dlPath, wantDir)
	}

	// 2. PrivacyMask covers host Name == IP & group named "all" causes no duplicate key panic.
	ctrl.HostForm = HostFormState{
		Open: true, Name: "198.51.100.77", Host: "198.51.100.77", Port: "22",
		Username: "alice", GroupName: "all", AuthTypeIdx: 1, PasswordInput: "pw",
	}
	if err := ctrl.SaveHostForm(); err != nil {
		t.Fatalf("SaveHostForm: %v", err)
	}
	ctrl.Prefs.PrivacyMask = true
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if got := joinedTexts(tt); strings.Contains(got, "198.51.100.77") || strings.Contains(got, "alice") {
		t.Fatalf("PrivacyMask leaked quick-connect host name or username: %s", got)
	}

	// 3. Persistent hostKeySheetOpen renders the blocking TOFU prompt sheet (Critical #1).
	decisionDone := make(chan mewossh.HostKeyDecision, 1)
	go func() {
		dec, _ := ctrl.askHostKeyDecision(context.Background(), mewossh.HostKeyPrompt{
			HostPort:    "203.0.113.9:22",
			KeyType:     "ssh-ed25519",
			Fingerprint: "SHA256:testfp123",
		})
		decisionDone <- dec
	}()
	waitUntil(t, 2*time.Second, func() bool { return ctrl.PendingHostKey != nil && ctrl.hostKeySheetOpen }, "host key sheet open")
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "确认主机指纹") || !strings.Contains(got, "SHA256:testfp123") {
		t.Fatalf("expected TOFU sheet content rendered, got: %s", got)
	}
	ctrl.ResolveHostKeyPrompt(mewossh.HostKeyTrustOnce)
	select {
	case dec := <-decisionDone:
		if dec != mewossh.HostKeyTrustOnce {
			t.Fatalf("unexpected decision: %v", dec)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for host key decision")
	}

	// 4. CancelTransfer on a paused transfer marks it canceled and deletes .mewopart (High #9).
	partPath := filepath.Join(wantDir, "paused.bin.mewopart")
	if err := os.MkdirAll(wantDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partPath, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	ctrl.TransfersMu.Lock()
	ctrl.Transfers = append(ctrl.Transfers, &TransferTask{
		Item: core.TransferItem{
			ID:        "xfer-paused-1",
			Direction: "download",
			LocalPath: filepath.Join(wantDir, "paused.bin"),
			Status:    core.TransferPaused,
		},
	})
	ctrl.TransfersMu.Unlock()
	ctrl.CancelTransfer("xfer-paused-1")
	items, _ := ctrl.TransferSnapshot()
	if len(items) == 0 || items[0].Status != core.TransferCanceled {
		t.Fatalf("expected paused transfer to become canceled, got %+v", items)
	}
	waitUntil(t, 2*time.Second, func() bool {
		_, statErr := os.Stat(partPath)
		return os.IsNotExist(statErr)
	}, ".mewopart removal on cancel")

	// 5. Sync backend switch via Off still enforces conflict-protected ResetSyncTracking (High #5).
	if err := ctrl.Store.SaveSyncState(context.Background(), storage.SyncState{
		Backend: string(mewosync.BackendMewoCloud), ServerRev: 3, DeviceID: "dev-1",
	}); err != nil {
		t.Fatalf("SaveSyncState: %v", err)
	}
	if err := ctrl.Store.SaveSyncConflict(context.Background(), storage.SyncConflict{
		ID:         "cf-test-1",
		EntityType: "connection",
		EntityID:   "c-1",
		LocalJSON:  `{"entity_type":"connection","payload":{"name":"Local","host":"10.0.0.1","port":22}}`,
		RemoteJSON: `{"entity_type":"connection","payload":{"name":"Remote","host":"10.0.0.2","port":2222}}`,
		RemoteRev:  4,
		CreatedAt:  time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("SaveSyncConflict: %v", err)
	}
	ctrl.LoadSyncState(context.Background())
	// Render Conflicts sheet and verify field-level diffs display safely (Low #20).
	ctrl.ActiveTab = TabSettings
	ctrl.SyncState.ConflictsOpen = true
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "端口") || !strings.Contains(got, "2222") {
		t.Fatalf("expected field-level conflict diff rendered, got: %s", got)
	}
	ctrl.SyncState.ConflictsOpen = false

	// Switching from Off to WebDAV while sync_state.backend=mewocloud has a pending conflict must be blocked.
	ctrl.SwitchSyncBackendAsync(mewosync.BackendWebDAV)
	waitUntil(t, 2*time.Second, func() bool { return !ctrl.SyncState.Busy }, "sync backend switch finish")
	if ctrl.SyncState.Config.Backend == mewosync.BackendWebDAV {
		t.Fatalf("expected conflict guard to block backend switch via Off")
	}

	// 6. Remote editor "改用远端最新" updates Snapshot.Content & Snapshot.ModTime (Medium #16).
	latestMT := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	ctrl.ActiveTab = TabSFTP
	ctrl.RemoteEditor = RemoteEditorState{
		Open:                  true,
		FileName:              "app.conf",
		RemotePath:            "/etc/app.conf",
		Content:               "old local edit",
		HasConflict:           true,
		ConflictLatest:        "fresh remote content",
		ConflictLatestModTime: latestMT,
		Snapshot:              mewosftp.RemoteTextSnapshot{Content: "original"},
	}
	tt.Frame()
	tt.Advance(600 * time.Millisecond)
	if r, ok := tt.Find("改用远端最新"); ok {
		cx, cy := r.X+r.W/2, r.Y+r.H/2
		tt.FingerDown(cx, cy)
		tt.FingerUp(cx, cy)
		tt.Frame()
		if ctrl.RemoteEditor.Content != "fresh remote content" ||
			ctrl.RemoteEditor.Snapshot.Content != "fresh remote content" ||
			!ctrl.RemoteEditor.Snapshot.ModTime.Equal(latestMT) ||
			ctrl.RemoteEditor.HasConflict {
			t.Fatalf("reload latest did not update editor snapshot cleanly: %+v", ctrl.RemoteEditor)
		}
	} else {
		t.Fatalf("expected 改用远端最新 button in remote editor sheet")
	}

	// 7. PostUI drops callbacks after Close() (High #8).
	ranAfterClose := false
	ctrl.Close()
	ctrl.PostUI(func() { ranAfterClose = true })
	if ranAfterClose {
		t.Fatalf("PostUI executed callback after Close()")
	}
}

func TestMobileMewoCloudAuthGeetestAndEmailCodeFlow(t *testing.T) {
	var (
		challengeCount atomic.Int32
		sendCodeCount  atomic.Int32
		registerCount  atomic.Int32
		openedMu       sync.Mutex
		openedURLs     []string
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/config":
			fmt.Fprint(w, `{"geetest":{"enabled":true,"captcha_id":"gt-test"},"oauth":{"github":true,"google":false},"email_verification":{"required":true,"smtp_configured":true,"cooldown_sec":60}}`)
		case "POST /api/v1/auth/captcha/challenge":
			var in map[string]string
			_ = json.NewDecoder(r.Body).Decode(&in)
			n := challengeCount.Add(1)
			if (n == 1 && in["purpose"] != "send_code") || (n == 2 && in["purpose"] != "register") {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"code":"invalid_purpose","message":"bad purpose"}}`)
				return
			}
			w.WriteHeader(http.StatusCreated)
			fmt.Fprintf(w, `{"challenge_id":"ch-%d","expires_in_sec":300}`, n)
		case "GET /api/v1/auth/captcha/status":
			fmt.Fprint(w, `{"status":"pending"}`)
		case "POST /api/v1/auth/email/send-code":
			var in struct {
				Email   string                  `json:"email"`
				Purpose string                  `json:"purpose"`
				Captcha *mewosync.CaptchaPayload `json:"captcha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Captcha == nil || in.Captcha.Ticket != "ticket-code-1" || in.Purpose != "register" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"code":"captcha_required","message":"captcha required"}}`)
				return
			}
			sendCodeCount.Add(1)
			fmt.Fprint(w, `{"sent":true,"delivery_status":"sent","cooldown_sec":60}`)
		case "POST /api/v1/auth/register":
			var in struct {
				Email            string                  `json:"email"`
				VerificationCode string                  `json:"verification_code"`
				Captcha          *mewosync.CaptchaPayload `json:"captcha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Captcha == nil || in.Captcha.Ticket != "ticket-reg-2" || in.VerificationCode != "123456" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"code":"captcha_required","message":"captcha required"}}`)
				return
			}
			registerCount.Add(1)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"access_token":"acc-1","refresh_token":"ref-1","device_id":"dev-mob-1","user":{"id":"u-1","email":"mobile@example.test"}}`)
		case "GET /api/v1/vault/key-envelope":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"not_found"}}`)
		case "GET /api/v1/snapshots":
			fmt.Fprint(w, `{"snapshots":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctrl := newTestController(t)
	ctrl.SyncState.AuthEndpoint = srv.URL
	ctrl.openAuthURL = func(raw string) error {
		openedMu.Lock()
		openedURLs = append(openedURLs, raw)
		openedMu.Unlock()
		return nil
	}

	// Open auth sheet in register mode -> loads /auth/config (geetest enabled).
	ctrl.OpenMewoCloudAuthSheet(true)
	waitUntil(t, 3*time.Second, func() bool {
		return !ctrl.SyncState.AuthConfigLoading && ctrl.SyncState.AuthConfig.Geetest.Enabled
	}, "auth config loaded with geetest enabled")

	// Send email verification code -> creates send_code challenge -> opens browser -> deep link completes send-code.
	ctrl.SyncState.AuthEmail = "mobile@example.test"
	ctrl.SendMewoCloudEmailCodeAsync()
	waitUntil(t, 3*time.Second, func() bool {
		return ctrl.SyncState.AuthCaptcha != nil && ctrl.SyncState.AuthCaptcha.challengeID == "ch-1"
	}, "send_code captcha challenge created")

	openedMu.Lock()
	if len(openedURLs) != 1 || !strings.Contains(openedURLs[0], "/auth/captcha?challenge=ch-1") {
		openedMu.Unlock()
		t.Fatalf("expected captcha URL opened, got %v", openedURLs)
	}
	openedMu.Unlock()

	ctrl.HandleDeepLinkURL("mewossh://auth/captcha?" + url.Values{"challenge": {"ch-1"}, "ticket": {"ticket-code-1"}}.Encode())
	waitUntil(t, 3*time.Second, func() bool {
		return sendCodeCount.Load() == 1 && !ctrl.SyncState.AuthSendingCode && time.Until(ctrl.SyncState.AuthCooldownUntil) > 0
	}, "email code sent with captcha ticket and cooldown active")

	// Submit registration -> creates register challenge -> deep link completes registration & signs in.
	ctrl.SyncState.AuthPassword = "StrongPassword123"
	ctrl.SyncState.AuthConfirmPass = "StrongPassword123"
	ctrl.SyncState.AuthCode = "123456"
	ctrl.SubmitMewoCloudAuthAsync()
	waitUntil(t, 3*time.Second, func() bool {
		return ctrl.SyncState.AuthCaptcha != nil && ctrl.SyncState.AuthCaptcha.challengeID == "ch-2"
	}, "register captcha challenge created")

	ctrl.HandleDeepLinkURL("mewossh://auth/captcha?" + url.Values{"challenge": {"ch-2"}, "ticket": {"ticket-reg-2"}}.Encode())
	waitUntil(t, 3*time.Second, func() bool {
		return registerCount.Load() == 1 && ctrl.SyncState.SignedIn && !ctrl.SyncState.AuthSheetOpen
	}, "registration completed after captcha ticket")
}

func TestMobileDeviceVaultAutoHealAndResetRecovery(t *testing.T) {
	// Case 1: 0 encrypted secrets + broken/missing device KEK -> auto-heals silently on restart.
	dir1 := t.TempDir()
	c1, err := NewController(context.Background(), dir1, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController 1: %v", err)
	}
	c1.Close()

	// Simulate lost/corrupted device KEK after reinstall.
	if err := vault.RemoveDeviceKEK(dir1); err != nil {
		t.Fatalf("RemoveDeviceKEK: %v", err)
	}
	c1Reopen, err := NewController(context.Background(), dir1, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController reopen 1: %v", err)
	}
	defer c1Reopen.Close()
	if c1Reopen.Vault.IsLocked() || c1Reopen.VaultState.DeviceUnlockFailed {
		t.Fatalf("expected empty device vault to auto-heal on restart, locked=%v failed=%v",
			c1Reopen.Vault.IsLocked(), c1Reopen.VaultState.DeviceUnlockFailed)
	}

	// Case 2: >=1 encrypted secret + broken/missing device KEK -> shows lock screen + reset button,
	// and ResetBrokenDeviceVaultAsync recovers cleanly while preserving host metadata.
	dir2 := t.TempDir()
	c2, err := NewController(context.Background(), dir2, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController 2: %v", err)
	}
	c2.HostForm = HostFormState{
		Open: true, Name: "保留主机", Host: "10.0.0.9", Port: "22",
		Username: "ops", AuthTypeIdx: 1, PasswordInput: "pw-secret",
	}
	if err := c2.SaveHostForm(); err != nil {
		t.Fatalf("SaveHostForm: %v", err)
	}
	c2.Close()

	if err := vault.RemoveDeviceKEK(dir2); err != nil {
		t.Fatalf("RemoveDeviceKEK 2: %v", err)
	}
	c2Reopen, err := NewController(context.Background(), dir2, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController reopen 2: %v", err)
	}
	defer c2Reopen.Close()
	if !c2Reopen.VaultState.Locked || !c2Reopen.VaultState.DeviceUnlockFailed {
		t.Fatalf("expected non-empty broken device vault to lock for explicit user recovery")
	}
	tt := ui.NewTester(c2Reopen.View, 390, 844)
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "重置本地设备保险箱") {
		t.Fatalf("expected reset recovery button on lock screen, got: %s", got)
	}

	c2Reopen.ResetBrokenDeviceVaultAsync()
	waitUntil(t, 3*time.Second, func() bool {
		return !c2Reopen.Vault.IsLocked() && !c2Reopen.VaultState.DeviceUnlockFailed
	}, "reset broken device vault")
	if len(c2Reopen.Connections) != 1 || c2Reopen.Connections[0].Name != "保留主机" {
		t.Fatalf("expected host metadata preserved after vault reset, got %+v", c2Reopen.Connections)
	}
	if c2Reopen.Connections[0].CredentialSecretID != "" {
		t.Fatalf("expected dangling credential secret reference cleared")
	}
}

func TestMobileInAppGeetestCaptchaFlow(t *testing.T) {
	var (
		sendCodeCount atomic.Int32
		registerCount atomic.Int32
		browserCalls  atomic.Int32
		openCalls     atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/config":
			fmt.Fprint(w, `{"geetest":{"enabled":true,"captcha_id":"gt-mobile-inapp"},"oauth":{"github":true,"google":false},"email_verification":{"required":true,"smtp_configured":true,"cooldown_sec":60}}`)
		case "POST /api/v1/auth/captcha/challenge":
			t.Errorf("in-app Geetest should not call /auth/captcha/challenge")
			w.WriteHeader(http.StatusBadRequest)
		case "POST /api/v1/auth/email/send-code":
			var in struct {
				Email   string                   `json:"email"`
				Purpose string                   `json:"purpose"`
				Captcha *mewosync.CaptchaPayload `json:"captcha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Captcha == nil || in.Captcha.LotNumber != "lot-code-1" || in.Captcha.PassToken != "tok-code-1" || in.Purpose != "register" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"code":"captcha_required"}}`)
				return
			}
			sendCodeCount.Add(1)
			fmt.Fprint(w, `{"sent":true,"delivery_status":"sent","cooldown_sec":60}`)
		case "POST /api/v1/auth/register":
			var in struct {
				Email            string                   `json:"email"`
				VerificationCode string                   `json:"verification_code"`
				Captcha          *mewosync.CaptchaPayload `json:"captcha"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.Captcha == nil || in.Captcha.LotNumber != "lot-reg-2" || in.VerificationCode != "654321" {
				w.WriteHeader(http.StatusBadRequest)
				fmt.Fprint(w, `{"error":{"code":"captcha_required"}}`)
				return
			}
			registerCount.Add(1)
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"access_token":"acc-inapp","refresh_token":"ref-inapp","device_id":"dev-inapp","user":{"id":"u-2","email":"inapp@example.test"}}`)
		case "GET /api/v1/vault/key-envelope":
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"not_found"}}`)
		case "GET /api/v1/snapshots":
			fmt.Fprint(w, `{"snapshots":[]}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctrl := newTestController(t)
	ctrl.SyncState.AuthEndpoint = srv.URL
	ctrl.openAuthURL = func(string) error {
		browserCalls.Add(1)
		return nil
	}

	var (
		cbMu     sync.Mutex
		lastOpts geetest.Options
		lastCB   func(geetest.Result)
	)
	ctrl.openInAppCaptcha = func(opts geetest.Options, onResult func(geetest.Result)) (*geetest.Session, error) {
		openCalls.Add(1)
		cbMu.Lock()
		lastOpts = opts
		lastCB = onResult
		cbMu.Unlock()
		return &geetest.Session{}, nil
	}

	ctrl.OpenMewoCloudAuthSheet(true)
	waitUntil(t, 3*time.Second, func() bool {
		return !ctrl.SyncState.AuthConfigLoading && ctrl.SyncState.AuthConfig.Geetest.CaptchaID == "gt-mobile-inapp"
	}, "auth config loaded")

	// 1. Send code opens in-app Geetest overlay (zero browser jump) and renders cleanly.
	ctrl.SyncState.AuthEmail = "inapp@example.test"
	ctrl.SendMewoCloudEmailCodeAsync()
	if ctrl.SyncState.AuthInAppCaptcha == nil || openCalls.Load() != 1 || browserCalls.Load() != 0 {
		t.Fatalf("expected in-app Geetest opened without browser, openCalls=%d browserCalls=%d", openCalls.Load(), browserCalls.Load())
	}
	cbMu.Lock()
	if lastOpts.CaptchaID != "gt-mobile-inapp" {
		cbMu.Unlock()
		t.Fatalf("unexpected captcha_id: %q", lastOpts.CaptchaID)
	}
	cb1 := lastCB
	cbMu.Unlock()

	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.SetInsets(44, 0, 34, 0)
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "安全验证") {
		t.Fatalf("expected in-app captcha overlay rendered, got: %s", got)
	}

	// Complete in-app Geetest -> automatically sends verification email with direct v4 payload.
	cb1(geetest.Result{
		Outcome: geetest.OutcomeSuccess,
		Payload: &mewosync.CaptchaPayload{
			LotNumber:     "lot-code-1",
			CaptchaOutput: "out-code-1",
			PassToken:     "tok-code-1",
			GenTime:       "1700000001",
		},
	})
	waitUntil(t, 3*time.Second, func() bool {
		return sendCodeCount.Load() == 1 && ctrl.SyncState.AuthInAppCaptcha == nil && !ctrl.SyncState.AuthSendingCode
	}, "email code sent via in-app Geetest")

	// 2. Submit registration -> opens in-app Geetest -> cancel first (no error) -> retry and complete.
	ctrl.SyncState.AuthPassword = "StrongPassword123"
	ctrl.SyncState.AuthConfirmPass = "StrongPassword123"
	ctrl.SyncState.AuthCode = "654321"
	ctrl.SubmitMewoCloudAuthAsync()
	if ctrl.SyncState.AuthInAppCaptcha == nil || openCalls.Load() != 2 {
		t.Fatalf("expected second in-app Geetest open for register")
	}
	cbMu.Lock()
	cbCancel := lastCB
	cbMu.Unlock()
	cbCancel(geetest.Result{Outcome: geetest.OutcomeCanceled})
	waitUntil(t, 2*time.Second, func() bool { return ctrl.SyncState.AuthInAppCaptcha == nil }, "cancel dismiss")
	if ctrl.SyncState.AuthError != "" {
		t.Fatalf("canceled captcha should not show error, got %q", ctrl.SyncState.AuthError)
	}

	ctrl.SubmitMewoCloudAuthAsync()
	if ctrl.SyncState.AuthInAppCaptcha == nil || openCalls.Load() != 3 {
		t.Fatalf("expected third in-app Geetest open for register")
	}
	cbMu.Lock()
	cb2 := lastCB
	cbMu.Unlock()
	cb2(geetest.Result{
		Outcome: geetest.OutcomeSuccess,
		Payload: &mewosync.CaptchaPayload{
			LotNumber:     "lot-reg-2",
			CaptchaOutput: "out-reg-2",
			PassToken:     "tok-reg-2",
			GenTime:       "1700000002",
		},
	})
	waitUntil(t, 3*time.Second, func() bool {
		return registerCount.Load() == 1 && ctrl.SyncState.SignedIn && !ctrl.SyncState.AuthSheetOpen
	}, "register completed via in-app Geetest")
	if browserCalls.Load() != 0 {
		t.Fatalf("browser should never be opened during in-app Geetest flow, got %d", browserCalls.Load())
	}
}

func TestMobileCloudflareChallengeErrorDiagnostic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=UTF-8")
		w.Header().Set("Cf-Mitigated", "challenge")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprint(w, "<!DOCTYPE html><title>Just a moment...</title>")
	}))
	defer srv.Close()

	ctrl := newTestController(t)
	ctrl.SyncState.AuthEndpoint = srv.URL
	ctrl.OpenMewoCloudAuthSheet(false)
	waitUntil(t, 3*time.Second, func() bool {
		return !ctrl.SyncState.AuthConfigLoading && ctrl.SyncState.AuthError != ""
	}, "cloudflare challenge error surfaced")

	if !strings.Contains(ctrl.SyncState.AuthError, "Cloudflare") || !strings.Contains(ctrl.SyncState.AuthError, "403") {
		t.Fatalf("expected explicit Cloudflare 403 diagnostic, got %q", ctrl.SyncState.AuthError)
	}
}

type mockMewoCloudServer struct {
	t                 *testing.T
	srv               *httptest.Server
	mu                sync.Mutex
	userID            string
	email             string
	password          string
	envelope          mewosync.KeyEnvelope
	rev               int64
	records           []mewosync.SyncRecord
	snaps             []mewosync.SnapshotMeta
	snapPayloads      map[string]mewosync.SnapshotPayload
	putCalls          int
	forceUnauthorized atomic.Bool
}

func newMockMewoCloudServer(t *testing.T, userID, email, password string) *mockMewoCloudServer {
	t.Helper()
	m := &mockMewoCloudServer{
		t:            t,
		userID:       userID,
		email:        email,
		password:     password,
		snapPayloads: make(map[string]mewosync.SnapshotPayload),
	}
	m.srv = httptest.NewServer(http.HandlerFunc(m.handle))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *mockMewoCloudServer) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	if m.forceUnauthorized.Load() && r.URL.Path != "/api/v1/auth/config" && r.URL.Path != "/api/v1/auth/login" && r.URL.Path != "/api/v1/auth/desktop/exchange" {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"error":{"code":"unauthorized","message":"token expired"}}`)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /api/v1/auth/config":
		fmt.Fprint(w, `{"geetest":{"enabled":false},"oauth":{"github":true,"google":false},"email_verification":{"required":false}}`)
	case "POST /api/v1/auth/login":
		var in struct {
			Email    string `json:"email"`
			Password string `json:"password"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Email != m.email || in.Password != m.password {
			w.WriteHeader(http.StatusUnauthorized)
			fmt.Fprint(w, `{"error":{"code":"invalid_credentials","message":"bad credentials"}}`)
			return
		}
		_ = json.NewEncoder(w).Encode(mewosync.AuthSession{
			AccessToken:  "acc-mobile-sync",
			RefreshToken: "ref-mobile-sync",
			DeviceID:     "dev-mobile-1",
			User:         mewosync.AccountUser{ID: m.userID, Email: m.email},
		})
	case "POST /api/v1/auth/desktop/exchange":
		_ = json.NewEncoder(w).Encode(mewosync.AuthSession{
			AccessToken:  "acc-oauth-sync",
			RefreshToken: "ref-oauth-sync",
			DeviceID:     "dev-mobile-oauth",
			User:         mewosync.AccountUser{ID: m.userID, Email: m.email},
		})
	case "GET /api/v1/vault/key-envelope":
		m.mu.Lock()
		env := m.envelope
		m.mu.Unlock()
		if env.KeyVersion == 0 {
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"not_found"}}`)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"envelope": env})
	case "PUT /api/v1/vault/key-envelope":
		var in struct {
			Envelope        mewosync.KeyEnvelope `json:"envelope"`
			ExpectedVersion int64                `json:"expected_version"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		defer m.mu.Unlock()
		if in.ExpectedVersion != m.envelope.KeyVersion {
			w.WriteHeader(http.StatusConflict)
			fmt.Fprint(w, `{"error":{"code":"conflict"}}`)
			return
		}
		m.envelope = in.Envelope
		m.putCalls++
		_ = json.NewEncoder(w).Encode(map[string]any{"envelope": m.envelope})
	case "POST /api/v1/sync/pull":
		var in struct {
			SinceRev int64 `json:"since_rev"`
			Limit    int   `json:"limit"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		m.mu.Lock()
		var out []mewosync.SyncRecord
		for _, rec := range m.records {
			if rec.Rev > in.SinceRev {
				out = append(out, rec)
			}
		}
		rev := m.rev
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(mewosync.PullResponse{
			ServerRev: rev,
			HasMore:   false,
			Records:   out,
		})
	case "POST /api/v1/sync/push":
		var in struct {
			Records []mewosync.PushRecord `json:"records"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		var accepted []mewosync.PushAccepted
		for _, pr := range in.Records {
			m.rev++
			rec := mewosync.SyncRecord{
				EntityType:    pr.EntityType,
				EntityID:      pr.EntityID,
				Rev:           m.rev,
				Deleted:       pr.Deleted,
				UpdatedAtMS:   pr.UpdatedAtMS,
				DeviceID:      "dev-sync",
				NonceB64:      pr.NonceB64,
				CiphertextB64: pr.CiphertextB64,
				ContentHash:   pr.ContentHash,
			}
			replaced := false
			for i := range m.records {
				if m.records[i].EntityType == rec.EntityType && m.records[i].EntityID == rec.EntityID {
					m.records[i] = rec
					replaced = true
					break
				}
			}
			if !replaced {
				m.records = append(m.records, rec)
			}
			accepted = append(accepted, mewosync.PushAccepted{
				EntityType: pr.EntityType,
				EntityID:   pr.EntityID,
				NewRev:     m.rev,
			})
		}
		rev := m.rev
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(mewosync.PushResponse{
			ServerRev: rev,
			Accepted:  accepted,
		})
	case "GET /api/v1/snapshots":
		m.mu.Lock()
		snaps := append([]mewosync.SnapshotMeta(nil), m.snaps...)
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"snapshots": snaps})
	case "POST /api/v1/snapshots":
		var in mewosync.CreateSnapshotRequest
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		meta := mewosync.SnapshotMeta{
			ID:          fmt.Sprintf("snap-%d", len(m.snaps)+1),
			Label:       in.Label,
			ServerRev:   in.ServerRev,
			EntityCount: in.EntityCount,
			DeviceID:    "dev-sync",
			CreatedAt:   time.Now().UTC(),
		}
		m.snaps = append(m.snaps, meta)
		m.snapPayloads[meta.ID] = mewosync.SnapshotPayload{
			Snapshot:      meta,
			NonceB64:      in.NonceB64,
			CiphertextB64: in.CiphertextB64,
		}
		m.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"snapshot": meta})
	case "POST /api/v1/auth/logout":
		w.WriteHeader(http.StatusNoContent)
	default:
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/api/v1/snapshots/") {
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/snapshots/")
			m.mu.Lock()
			payload, ok := m.snapPayloads[id]
			m.mu.Unlock()
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":"not_found"}}`)
				return
			}
			_ = json.NewEncoder(w).Encode(payload)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}
}

func desktopMewoCloudWrappingKey(password, userID string) string {
	mac := hmac.New(sha256.New, []byte(password))
	mac.Write([]byte("mewossh.sync.wrap.v1\x00mewocloud\x00" + userID))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func seedDesktopSyncHost(t *testing.T, cloudURL, userID, email, password string, conn core.Connection) {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := storage.Open(ctx, filepath.Join(dir, "desktop.db"))
	if err != nil {
		t.Fatalf("desktop storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	v := vault.New()
	meta, err := v.InitDeviceMode(dir)
	if err != nil {
		t.Fatalf("desktop InitDeviceMode: %v", err)
	}
	if err := st.SaveVaultMeta(ctx, meta); err != nil {
		t.Fatalf("desktop SaveVaultMeta: %v", err)
	}
	if _, err := st.SaveConnection(ctx, conn); err != nil {
		t.Fatalf("desktop SaveConnection: %v", err)
	}
	cloud, err := mewosync.NewMewoCloudProvider(cloudURL, nil)
	if err != nil {
		t.Fatalf("desktop NewMewoCloudProvider: %v", err)
	}
	cloud.SetSession(mewosync.AuthSession{
		AccessToken:  "acc-desktop",
		RefreshToken: "ref-desktop",
		DeviceID:     "dev-desktop-1",
		User:         mewosync.AccountUser{ID: userID, Email: email},
	})
	cfg := mewosync.SyncConfig{
		Backend:  mewosync.BackendMewoCloud,
		DeviceID: "dev-desktop-1",
		MewoCloud: mewosync.MewoCloudConfig{
			Endpoint:  cloudURL,
			UserID:    userID,
			UserEmail: email,
			DeviceID:  "dev-desktop-1",
		},
	}
	eng := mewosync.NewEngine(st, v, cfg, cloud)
	wrapKey := desktopMewoCloudWrappingKey(password, userID)
	if _, err := eng.Initialize(ctx, wrapKey); err != nil {
		t.Fatalf("desktop eng.Initialize: %v", err)
	}
	if _, err := eng.SyncWithSnapshot(ctx, ""); err != nil {
		t.Fatalf("desktop SyncWithSnapshot: %v", err)
	}
}

func TestMobileSyncAutoUnlockFromDesktopEnvelope(t *testing.T) {
	const (
		userID   = "user-desktop-42"
		email    = "sync@example.test"
		password = "DesktopPassword#2026"
	)
	cloud := newMockMewoCloudServer(t, userID, email, password)
	seedDesktopSyncHost(t, cloud.srv.URL, userID, email, password, core.Connection{
		Name:     "桌面生产机",
		Host:     "203.0.113.88",
		Port:     2222,
		Username: "ops",
		AuthType: core.AuthPassword,
	})

	ctrl := newTestController(t)
	ctrl.SyncState.AuthEndpoint = cloud.srv.URL
	ctrl.OpenMewoCloudAuthSheet(false)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config loaded")

	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()

	waitUntil(t, 5*time.Second, func() bool {
		return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy && !ctrl.SyncState.AuthSheetOpen
	}, "mobile sign-in and auto-unlock completed")

	if !ctrl.SyncState.KeyInitialized || !ctrl.SyncState.KeyUnlocked {
		t.Fatalf("expected desktop envelope auto-unlocked on mobile, initialized=%v unlocked=%v status=%q",
			ctrl.SyncState.KeyInitialized, ctrl.SyncState.KeyUnlocked, ctrl.SyncState.StatusText)
	}

	// Verify the wrapping key is sealed in the local vault under the exact desktop-compatible preference key.
	wrapID := mobileSyncWrappingKeyID(ctrl.SyncState.Config)
	savedWrap, err := ctrl.readSyncWrappingKey(context.Background(), wrapID)
	if err != nil {
		t.Fatalf("readSyncWrappingKey: %v", err)
	}
	wantWrap := desktopMewoCloudWrappingKey(password, userID)
	if savedWrap != wantWrap {
		t.Fatalf("saved wrapping key mismatch: got %q, want %q", savedWrap, wantWrap)
	}
	var rawEntry sealedSyncWrappingKey
	found, err := ctrl.Store.GetPreference(context.Background(), wrapID, &rawEntry)
	if err != nil || !found || len(rawEntry.Nonce) == 0 || len(rawEntry.Ciphertext) == 0 {
		t.Fatalf("expected sealed wrapping key preference persisted, found=%v err=%v", found, err)
	}
	if strings.Contains(string(rawEntry.Ciphertext), password) || strings.Contains(string(rawEntry.Ciphertext), wantWrap) {
		t.Fatalf("wrapping key preference must store ciphertext only")
	}

	// Verify Settings UI renders ready status and direct sync action without manual key prompts.
	ctrl.ActiveTab = TabSettings
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "立即同步") || !strings.Contains(got, "云端同步已就绪") ||
		strings.Contains(got, "同步密钥未解锁") || strings.Contains(got, "解锁同步密钥") || strings.Contains(got, "初始化同步密钥") {
		t.Fatalf("unexpected settings sync UI text: %s", got)
	}

	// SyncNowAsync pulls the host created on desktop.
	ctrl.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && len(ctrl.Connections) == 1
	}, "pull desktop host via SyncNowAsync")

	if ctrl.SyncState.StatusIsError {
		t.Fatalf("unexpected sync error: %s", ctrl.SyncState.StatusText)
	}
	gotConn := ctrl.Connections[0]
	if gotConn.Name != "桌面生产机" || gotConn.Host != "203.0.113.88" || gotConn.Port != 2222 || gotConn.Username != "ops" {
		t.Fatalf("pulled host mismatch: %+v", gotConn)
	}

	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "已同步 版本 #") {
		t.Fatalf("expected synced version label after pull, got: %s", got)
	}
}

func TestMobileSyncFirstLoginAutoInitializesEnvelope(t *testing.T) {
	const (
		userID   = "user-fresh-99"
		email    = "fresh@example.test"
		password = "FreshPassword#2026"
	)
	cloud := newMockMewoCloudServer(t, userID, email, password)

	ctrl := newTestController(t)
	ctrl.SyncState.AuthEndpoint = cloud.srv.URL + "/api/v1/"
	ctrl.OpenMewoCloudAuthSheet(false)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config loaded")

	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()

	waitUntil(t, 5*time.Second, func() bool {
		return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy && !ctrl.SyncState.AuthSheetOpen
	}, "first login auto-initialize completed")

	if !ctrl.SyncState.KeyInitialized || !ctrl.SyncState.KeyUnlocked {
		t.Fatalf("expected first login to auto-initialize and unlock envelope, initialized=%v unlocked=%v status=%q",
			ctrl.SyncState.KeyInitialized, ctrl.SyncState.KeyUnlocked, ctrl.SyncState.StatusText)
	}

	cloud.mu.Lock()
	env := cloud.envelope
	puts := cloud.putCalls
	cloud.mu.Unlock()
	if puts != 1 || env.KeyVersion != 1 {
		t.Fatalf("expected remote envelope initialized once with version 1, puts=%d version=%d", puts, env.KeyVersion)
	}

	// Verify a desktop client deriving the wrapping key from the same password & userID unlocks mobile's envelope.
	dek, err := mewosync.UnlockWithPassphrase(env, desktopMewoCloudWrappingKey(password, userID))
	if err != nil || len(dek) == 0 {
		t.Fatalf("desktop wrapping key failed to unlock mobile-created envelope: %v", err)
	}
	clear(dek)

	ctrl.ActiveTab = TabSettings
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "立即同步") || !strings.Contains(got, "云端同步已就绪") ||
		strings.Contains(got, "初始化同步密钥") || strings.Contains(got, "解锁同步密钥") || strings.Contains(got, "恢复密钥") {
		t.Fatalf("unexpected settings UI after first login: %s", got)
	}
}

func TestMobileSyncMissingWrappingKeyPrompt(t *testing.T) {
	const (
		userID   = "user-oauth-7"
		email    = "oauth@example.test"
		password = "DesktopOnlyPassword#7"
	)
	cloud := newMockMewoCloudServer(t, userID, email, password)
	seedDesktopSyncHost(t, cloud.srv.URL, userID, email, password, core.Connection{
		Name:     "桌面主机",
		Host:     "198.51.100.10",
		Port:     22,
		Username: "root",
		AuthType: core.AuthPassword,
	})

	ctrl := newTestController(t)
	ctrl.SyncState.AuthEndpoint = cloud.srv.URL
	ctrl.openAuthURL = func(string) error { return nil }

	// Sign in via browser/OAuth callback so no password-derived wrapping key is present on this device.
	ctrl.StartMewoCloudBrowserLogin("")
	waitUntil(t, 3*time.Second, func() bool {
		return ctrl.SyncState.pendingPKCE.state != "" && !ctrl.SyncState.Busy
	}, "pkce state prepared")

	state := ctrl.SyncState.pendingPKCE.state
	ctrl.HandleDeepLinkURL("mewossh://auth/callback?" + url.Values{"state": {state}, "code": {"oauth-code-1"}}.Encode())
	waitUntil(t, 5*time.Second, func() bool {
		return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy
	}, "oauth sign-in completed")

	if !ctrl.SyncState.KeyInitialized || ctrl.SyncState.KeyUnlocked {
		t.Fatalf("expected existing remote envelope locked on passwordless OAuth session, initialized=%v unlocked=%v",
			ctrl.SyncState.KeyInitialized, ctrl.SyncState.KeyUnlocked)
	}

	// Render Settings UI: concise re-login subtitle + direct sync button, no manual key modal or jargon.
	ctrl.ActiveTab = TabSettings
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "请退出并使用邮箱密码重新登录以同步") ||
		!strings.Contains(got, "立即同步") ||
		strings.Contains(got, "解锁同步密钥") ||
		strings.Contains(got, "同步口令") ||
		strings.Contains(got, "恢复密钥") {
		t.Fatalf("unexpected settings UI for missing wrapping key: %s", got)
	}

	// Trigger SyncNowAsync: returns clear re-login prompt with no crash and no legacy key wording.
	ctrl.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.StatusIsError
	}, "sync error reported for missing wrapping key")

	const wantCloudMsg = "当前设备缺少账号同步凭据，请退出后使用邮箱与密码重新登录"
	if ctrl.SyncState.StatusText != wantCloudMsg {
		t.Fatalf("unexpected StatusText: got %q, want %q", ctrl.SyncState.StatusText, wantCloudMsg)
	}
	if strings.Contains(ctrl.SyncState.StatusText, "同步口令") || strings.Contains(ctrl.SyncState.StatusText, "恢复密钥") {
		t.Fatalf("status message leaked legacy sync key wording: %q", ctrl.SyncState.StatusText)
	}

	const wantObjMsg = "当前设备缺少原同步凭据，请重新填写存储密钥或检查远端配置"
	for _, backend := range []mewosync.BackendMode{mewosync.BackendS3, mewosync.BackendWebDAV} {
		if got := mobileSyncErrorText(backend, mewosync.ErrSyncKeyLocked); got != wantObjMsg {
			t.Fatalf("mobileSyncErrorText(%s) = %q, want %q", backend, got, wantObjMsg)
		}
	}
}

func TestMobileSyncRecoveryAfterCorruptWrappingKeyAndVaultReset(t *testing.T) {
	const (
		userID   = "user-recover-1"
		email    = "recover@example.test"
		password = "RecoverPassword#2026"
	)
	cloud := newMockMewoCloudServer(t, userID, email, password)
	seedDesktopSyncHost(t, cloud.srv.URL, userID, email, password, core.Connection{
		Name:     "灾备主机",
		Host:     "198.51.100.55",
		Port:     22,
		Username: "ops",
		AuthType: core.AuthPassword,
	})

	// Part A: A corrupted mewossh.sync.wrap.* preference is self-healed on login without permanently locking sync.
	dir := t.TempDir()
	ctrl, err := NewController(context.Background(), dir, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	targetCfg := mewosync.SyncConfig{
		Backend: mewosync.BackendMewoCloud,
		MewoCloud: mewosync.MewoCloudConfig{
			Endpoint: cloud.srv.URL,
			UserID:   userID,
		},
	}
	wrapID := mobileSyncWrappingKeyID(targetCfg)
	if err := ctrl.Store.SetPreference(context.Background(), wrapID, sealedSyncWrappingKey{
		Nonce:      []byte("bad-nonce-12"),
		Ciphertext: []byte("corrupted-ciphertext-bytes"),
	}); err != nil {
		t.Fatalf("seed corrupt wrap key: %v", err)
	}

	ctrl.SyncState.AuthEndpoint = cloud.srv.URL
	ctrl.OpenMewoCloudAuthSheet(false)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config loaded")
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()
	waitUntil(t, 5*time.Second, func() bool {
		return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy && !ctrl.SyncState.AuthSheetOpen
	}, "login with corrupt wrapping key")
	if !ctrl.SyncState.KeyUnlocked {
		t.Fatalf("expected corrupt wrapping key self-healed on login, status=%q", ctrl.SyncState.StatusText)
	}
	ctrl.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && len(ctrl.Connections) == 1 }, "pull host after corrupt wrap heal")
	if ctrl.Connections[0].Name != "灾备主机" {
		t.Fatalf("unexpected pulled host: %+v", ctrl.Connections[0])
	}

	// Part B: ResetBrokenDeviceVaultAsync clears mewossh.sync.wrap.*, unreadable sync_conflicts,
	// and sync_merge_* backups (while keeping normal prefs & workspace layout), and re-logging in
	// recovers automatic unlock, sync, and ResetSyncTracking without getting stuck on stale conflicts.
	if err := ctrl.Store.SetPreference(context.Background(), "custom.keep.pref", "alive"); err != nil {
		t.Fatalf("set custom pref: %v", err)
	}
	if err := ctrl.Store.SaveSyncConflict(context.Background(), storage.SyncConflict{
		ID:         "cf-old-vault-1",
		EntityType: "connection",
		EntityID:   "c-old",
		LocalJSON:  `{"sealed":"old-dek"}`,
		RemoteJSON: `{"sealed":"old-dek"}`,
		RemoteRev:  2,
		CreatedAt:  time.Now().UnixMilli(),
	}); err != nil {
		t.Fatalf("seed unreadable sync conflict: %v", err)
	}
	if err := ctrl.Store.SaveLocalSyncSnapshot(context.Background(), storage.LocalSyncSnapshotPrefix+"old_1", []byte(`{"snapshot":{"id":"sync_merge_old_1"}}`)); err != nil {
		t.Fatalf("seed local sync merge snapshot: %v", err)
	}
	if err := ctrl.Store.SaveWorkspaceSnapshot(context.Background(), core.WorkspaceSnapshot{ActiveTabIdx: 2, ShowWing: true}); err != nil {
		t.Fatalf("seed workspace layout snapshot: %v", err)
	}
	ctrl.Close()

	if err := vault.RemoveDeviceKEK(dir); err != nil {
		t.Fatalf("RemoveDeviceKEK: %v", err)
	}
	reopened, err := NewController(context.Background(), dir, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController reopen: %v", err)
	}
	defer reopened.Close()
	if !reopened.VaultState.Locked || !reopened.VaultState.DeviceUnlockFailed {
		t.Fatalf("expected broken device vault lock state")
	}

	reopened.ResetBrokenDeviceVaultAsync()
	waitUntil(t, 3*time.Second, func() bool {
		return !reopened.Vault.IsLocked() && !reopened.VaultState.DeviceUnlockFailed
	}, "reset broken device vault")

	var staleWrap sealedSyncWrappingKey
	if found, err := reopened.Store.GetPreference(context.Background(), wrapID, &staleWrap); err != nil || found {
		t.Fatalf("expected mewossh.sync.wrap.* deleted on vault reset, found=%v err=%v", found, err)
	}
	var kept string
	if found, err := reopened.Store.GetPreference(context.Background(), "custom.keep.pref", &kept); err != nil || !found || kept != "alive" {
		t.Fatalf("expected unrelated preference preserved, found=%v kept=%q err=%v", found, kept, err)
	}
	if cfs, err := reopened.Store.ListSyncConflicts(context.Background()); err != nil || len(cfs) != 0 {
		t.Fatalf("expected unreadable sync_conflicts cleared on vault reset, len=%d err=%v", len(cfs), err)
	}
	if metas, err := reopened.Store.ListLocalSyncSnapshotMetadata(context.Background()); err != nil || len(metas) != 0 {
		t.Fatalf("expected sync_merge_* snapshots cleared on vault reset, len=%d err=%v", len(metas), err)
	}
	if ws, found, err := reopened.Store.LoadWorkspaceSnapshot(context.Background()); err != nil || !found || ws.ActiveTabIdx != 2 || !ws.ShowWing {
		t.Fatalf("expected normal workspace snapshot preserved, found=%v ws=%+v err=%v", found, ws, err)
	}
	if err := reopened.Store.ResetSyncTracking(context.Background()); err != nil {
		t.Fatalf("expected ResetSyncTracking unblocked after vault reset, err=%v", err)
	}

	reopened.SyncState.AuthEndpoint = cloud.srv.URL
	reopened.OpenMewoCloudAuthSheet(false)
	waitUntil(t, 3*time.Second, func() bool { return !reopened.SyncState.AuthConfigLoading }, "auth config after reset")
	reopened.SyncState.AuthEmail = email
	reopened.SyncState.AuthPassword = password
	reopened.SubmitMewoCloudAuthAsync()
	waitUntil(t, 5*time.Second, func() bool {
		return reopened.SyncState.SignedIn && !reopened.SyncState.Busy && !reopened.SyncState.AuthSheetOpen
	}, "re-login after vault reset")
	if !reopened.SyncState.KeyUnlocked {
		t.Fatalf("expected automatic unlock after vault reset re-login, status=%q", reopened.SyncState.StatusText)
	}
	reopened.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool { return !reopened.SyncState.Busy }, "sync after vault reset")
	if reopened.SyncState.StatusIsError {
		t.Fatalf("unexpected sync error after vault reset: %s", reopened.SyncState.StatusText)
	}

	// Part C: Empty-secrets auto-heal in initVault also clears unreadable mewossh.sync.wrap.* preferences.
	dirHeal := t.TempDir()
	cHeal, err := NewController(context.Background(), dirHeal, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController heal: %v", err)
	}
	if err := cHeal.Store.SetPreference(context.Background(), "mewossh.sync.wrap.stale_empty_heal", sealedSyncWrappingKey{
		Nonce: []byte("123456789012"), Ciphertext: []byte("old-dek-blob"),
	}); err != nil {
		t.Fatalf("seed wrap pref: %v", err)
	}
	cHeal.Close()
	if err := vault.RemoveDeviceKEK(dirHeal); err != nil {
		t.Fatalf("RemoveDeviceKEK heal: %v", err)
	}
	cHealed, err := NewController(context.Background(), dirHeal, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController healed reopen: %v", err)
	}
	defer cHealed.Close()
	if found, err := cHealed.Store.GetPreference(context.Background(), "mewossh.sync.wrap.stale_empty_heal", &staleWrap); err != nil || found {
		t.Fatalf("expected empty-vault auto-heal to purge mewossh.sync.wrap.*, found=%v err=%v", found, err)
	}
}

func TestMobileSyncLockVaultClearsStateAndBlocksStaleCallbacks(t *testing.T) {
	const (
		userID   = "user-lock-1"
		email    = "lock@example.test"
		password = "LockPassword#2026"
	)

	var (
		blockPull   atomic.Bool
		pullEntered = make(chan struct{}, 2)
		releasePull = make(chan struct{})
	)
	baseCloud := newMockMewoCloudServer(t, userID, email, password)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/sync/pull" && blockPull.Load() {
			select {
			case pullEntered <- struct{}{}:
			default:
			}
			select {
			case <-releasePull:
			case <-r.Context().Done():
				return
			}
		}
		baseCloud.handle(w, r)
	}))
	defer proxySrv.Close()

	ctrl := newTestController(t)
	ctrl.SwitchToMasterPasswordAsync("MasterPass#2026", "MasterPass#2026")
	waitUntil(t, 5*time.Second, func() bool { return ctrl.Vault.Mode() == vault.ModeMasterPassword }, "master password mode")

	// Sign in and create one host + sync so snapshots and unlocked state exist.
	ctrl.SyncState.AuthEndpoint = proxySrv.URL
	ctrl.OpenMewoCloudAuthSheet(false)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config loaded")

	// Wrong password clears AuthPassword & AuthConfirmPass promptly (Low #7).
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = "wrong-password"
	ctrl.SyncState.AuthConfirmPass = "wrong-password"
	ctrl.SubmitMewoCloudAuthAsync()
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.Busy && ctrl.SyncState.AuthError != "" }, "wrong password failed")
	if ctrl.SyncState.AuthPassword != "" || ctrl.SyncState.AuthConfirmPass != "" {
		t.Fatalf("expected failed login to clear AuthPassword/AuthConfirmPass")
	}

	// Browser login clears form password & code inputs promptly (Low #7).
	ctrl.openAuthURL = func(string) error { return nil }
	ctrl.SyncState.AuthPassword = "draft-secret"
	ctrl.SyncState.AuthConfirmPass = "draft-secret"
	ctrl.SyncState.AuthCode = "123456"
	ctrl.StartMewoCloudBrowserLogin("")
	if ctrl.SyncState.AuthPassword != "" || ctrl.SyncState.AuthConfirmPass != "" || ctrl.SyncState.AuthCode != "" {
		t.Fatalf("expected StartMewoCloudBrowserLogin to clear password/code immediately")
	}
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.Busy && ctrl.SyncState.pendingPKCE.state != "" }, "pkce ready")

	// Complete real password login.
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()
	waitUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy }, "login succeeded")
	if !ctrl.SyncState.KeyUnlocked || ctrl.syncRemote == nil {
		t.Fatalf("expected unlocked sync state after login")
	}

	ctrl.SyncState.Conflicts = []storage.SyncConflict{{ID: "cf-ui-1", EntityType: "connection", EntityID: "c1"}}
	ctrl.SyncState.Snapshots = []mewosync.SnapshotMeta{{ID: "snap-ui-1", ServerRev: 1}}

	// Start an in-flight SyncNowAsync paused on the mock server, then lock the vault mid-flight.
	blockPull.Store(true)
	ctrl.SyncNowAsync()
	select {
	case <-pullEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight sync pull")
	}

	ctrl.LockVaultNow()
	if !ctrl.Vault.IsLocked() {
		t.Fatal("expected vault locked")
	}
	if ctrl.syncRemote != nil || ctrl.syncEngine != nil ||
		ctrl.SyncState.KeyUnlocked || ctrl.SyncState.KeyInitialized ||
		len(ctrl.SyncState.Conflicts) != 0 || len(ctrl.SyncState.Snapshots) != 0 ||
		ctrl.SyncState.pendingPKCE.state != "" || ctrl.SyncState.Busy ||
		ctrl.SyncState.StatusText != "" || ctrl.SyncState.StatusIsError {
		t.Fatalf("LockVaultNow did not clear in-memory sync state cleanly: remote=%v engine=%v state=%+v",
			ctrl.syncRemote != nil, ctrl.syncEngine != nil, ctrl.SyncState)
	}

	// Release the in-flight server handler and verify stale callbacks never repopulate sync state.
	close(releasePull)
	time.Sleep(120 * time.Millisecond)
	if ctrl.syncRemote != nil || ctrl.syncEngine != nil ||
		ctrl.SyncState.KeyUnlocked || ctrl.SyncState.KeyInitialized ||
		len(ctrl.SyncState.Conflicts) != 0 || len(ctrl.SyncState.Snapshots) != 0 ||
		ctrl.SyncState.Busy || ctrl.SyncState.StatusText != "" {
		t.Fatalf("stale sync callback wrote back state after vault lock: remote=%v engine=%v state=%+v",
			ctrl.syncRemote != nil, ctrl.syncEngine != nil, ctrl.SyncState)
	}
}

func TestMobileSyncAccountSwitchAfterLogoutResetsTracking(t *testing.T) {
	type acctData struct {
		userID   string
		email    string
		password string
		token    string
		envelope mewosync.KeyEnvelope
		rev      int64
		records  []mewosync.SyncRecord
		snaps    []mewosync.SnapshotMeta
	}
	accounts := map[string]*acctData{
		"a@example.test": {userID: "user-A", email: "a@example.test", password: "PassA#2026", token: "tok-A"},
		"b@example.test": {userID: "user-B", email: "b@example.test", password: "PassB#2026", token: "tok-B"},
	}
	byToken := map[string]*acctData{
		"Bearer tok-A": accounts["a@example.test"],
		"Bearer tok-B": accounts["b@example.test"],
	}
	var mu sync.Mutex
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/config":
			fmt.Fprint(w, `{"geetest":{"enabled":false},"oauth":{"github":false,"google":false},"email_verification":{"required":false}}`)
			return
		case "POST /api/v1/auth/login":
			var in struct {
				Email    string `json:"email"`
				Password string `json:"password"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			acc := accounts[in.Email]
			if acc == nil || acc.password != in.Password {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error":{"code":"invalid_credentials"}}`)
				return
			}
			_ = json.NewEncoder(w).Encode(mewosync.AuthSession{
				AccessToken:  acc.token,
				RefreshToken: "ref-" + acc.userID,
				DeviceID:     "dev-" + acc.userID,
				User:         mewosync.AccountUser{ID: acc.userID, Email: acc.email},
			})
			return
		case "POST /api/v1/auth/logout":
			w.WriteHeader(http.StatusNoContent)
			return
		}
		acc := byToken[r.Header.Get("Authorization")]
		if acc == nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/vault/key-envelope":
			if acc.envelope.KeyVersion == 0 {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"envelope": acc.envelope})
		case "PUT /api/v1/vault/key-envelope":
			var in struct {
				Envelope        mewosync.KeyEnvelope `json:"envelope"`
				ExpectedVersion int64                `json:"expected_version"`
			}
			_ = json.NewDecoder(r.Body).Decode(&in)
			if in.ExpectedVersion != acc.envelope.KeyVersion {
				w.WriteHeader(http.StatusConflict)
				return
			}
			acc.envelope = in.Envelope
			_ = json.NewEncoder(w).Encode(map[string]any{"envelope": acc.envelope})
		case "POST /api/v1/sync/pull":
			var in struct{ SinceRev int64 `json:"since_rev"` }
			_ = json.NewDecoder(r.Body).Decode(&in)
			var out []mewosync.SyncRecord
			for _, rec := range acc.records {
				if rec.Rev > in.SinceRev {
					out = append(out, rec)
				}
			}
			_ = json.NewEncoder(w).Encode(mewosync.PullResponse{ServerRev: acc.rev, Records: out})
		case "POST /api/v1/sync/push":
			var in struct{ Records []mewosync.PushRecord `json:"records"` }
			_ = json.NewDecoder(r.Body).Decode(&in)
			var accepted []mewosync.PushAccepted
			for _, pr := range in.Records {
				acc.rev++
				acc.records = append(acc.records, mewosync.SyncRecord{
					EntityType: pr.EntityType, EntityID: pr.EntityID, Rev: acc.rev,
					Deleted: pr.Deleted, UpdatedAtMS: pr.UpdatedAtMS, DeviceID: "dev",
					NonceB64: pr.NonceB64, CiphertextB64: pr.CiphertextB64, ContentHash: pr.ContentHash,
				})
				accepted = append(accepted, mewosync.PushAccepted{EntityType: pr.EntityType, EntityID: pr.EntityID, NewRev: acc.rev})
			}
			_ = json.NewEncoder(w).Encode(mewosync.PushResponse{ServerRev: acc.rev, Accepted: accepted})
		case "GET /api/v1/snapshots":
			_ = json.NewEncoder(w).Encode(map[string]any{"snapshots": acc.snaps})
		case "POST /api/v1/snapshots":
			var in mewosync.CreateSnapshotRequest
			_ = json.NewDecoder(r.Body).Decode(&in)
			meta := mewosync.SnapshotMeta{ID: fmt.Sprintf("snap-%d", len(acc.snaps)+1), Label: in.Label, ServerRev: in.ServerRev, CreatedAt: time.Now().UTC()}
			acc.snaps = append(acc.snaps, meta)
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"snapshot": meta})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	// Seed Account A and Account B envelopes + distinct desktop hosts.
	seedAccount := func(acc *acctData, hostName, hostIP string) {
		ctx := context.Background()
		dir := t.TempDir()
		st, err := storage.Open(ctx, filepath.Join(dir, "d.db"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.Close() })
		v := vault.New()
		meta, err := v.InitDeviceMode(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.SaveVaultMeta(ctx, meta); err != nil {
			t.Fatal(err)
		}
		if _, err := st.SaveConnection(ctx, core.Connection{
			Name: hostName, Host: hostIP, Port: 22, Username: "ops", AuthType: core.AuthPassword,
		}); err != nil {
			t.Fatal(err)
		}
		cloud, err := mewosync.NewMewoCloudProvider(srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		cloud.SetSession(mewosync.AuthSession{
			AccessToken: acc.token, RefreshToken: "ref-" + acc.userID, DeviceID: "desk-" + acc.userID,
			User: mewosync.AccountUser{ID: acc.userID, Email: acc.email},
		})
		eng := mewosync.NewEngine(st, v, mewosync.SyncConfig{
			Backend: mewosync.BackendMewoCloud, DeviceID: "desk-" + acc.userID,
			MewoCloud: mewosync.MewoCloudConfig{Endpoint: srv.URL, UserID: acc.userID, UserEmail: acc.email},
		}, cloud)
		if _, err := eng.Initialize(ctx, desktopMewoCloudWrappingKey(acc.password, acc.userID)); err != nil {
			t.Fatal(err)
		}
		if _, err := eng.SyncWithSnapshot(ctx, ""); err != nil {
			t.Fatal(err)
		}
	}
	seedAccount(accounts["a@example.test"], "账号A主机", "198.51.100.11")
	seedAccount(accounts["b@example.test"], "账号B主机", "198.51.100.22")

	ctrl := newTestController(t)
	ctrl.SyncState.AuthEndpoint = srv.URL

	// 1. Login as Account A and sync.
	ctrl.OpenMewoCloudAuthSheet(false)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config A")
	ctrl.SyncState.AuthEmail = "a@example.test"
	ctrl.SyncState.AuthPassword = "PassA#2026"
	ctrl.SubmitMewoCloudAuthAsync()
	waitUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy }, "login A")
	if !ctrl.SyncState.KeyUnlocked {
		t.Fatalf("expected account A unlocked")
	}
	ctrl.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && len(ctrl.Connections) == 1 }, "sync A")

	// 2. Logout Account A -> preserves UserID, clears tokens/email/deviceID and status.
	ctrl.SyncState.StatusText = "stale error"
	ctrl.SyncState.StatusIsError = true
	ctrl.LogoutMewoCloudAsync()
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy }, "logout A")
	if ctrl.SyncState.Config.MewoCloud.UserID != "user-A" {
		t.Fatalf("expected LogoutMewoCloudAsync to retain UserID for account-switch detection, got %q", ctrl.SyncState.Config.MewoCloud.UserID)
	}
	if ctrl.SyncState.Config.MewoCloud.AccessTokenSecretID != "" ||
		ctrl.SyncState.Config.MewoCloud.RefreshTokenSecretID != "" ||
		ctrl.SyncState.Config.MewoCloud.UserEmail != "" ||
		ctrl.SyncState.Config.MewoCloud.DeviceID != "" ||
		ctrl.SyncState.StatusText != "" || ctrl.SyncState.StatusIsError {
		t.Fatalf("logout left stale session fields or status: cfg=%+v status=%q err=%v",
			ctrl.SyncState.Config.MewoCloud, ctrl.SyncState.StatusText, ctrl.SyncState.StatusIsError)
	}

	// 3. Login as Account B -> automatically triggers ResetSyncTracking and unlocks Account B without ErrDestinationChanged.
	ctrl.OpenMewoCloudAuthSheet(false)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config B")
	ctrl.SyncState.AuthEmail = "b@example.test"
	ctrl.SyncState.AuthPassword = "PassB#2026"
	ctrl.SubmitMewoCloudAuthAsync()
	waitUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy }, "login B")
	if !ctrl.SyncState.KeyUnlocked || ctrl.SyncState.StatusIsError || ctrl.SyncState.Config.MewoCloud.UserID != "user-B" {
		t.Fatalf("expected clean account switch to B, unlocked=%v err=%v status=%q userID=%q",
			ctrl.SyncState.KeyUnlocked, ctrl.SyncState.StatusIsError, ctrl.SyncState.StatusText, ctrl.SyncState.Config.MewoCloud.UserID)
	}
	ctrl.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && len(ctrl.Connections) >= 2 }, "sync B pulls host B")
	foundB := false
	for _, conn := range ctrl.Connections {
		if conn.Name == "账号B主机" && conn.Host == "198.51.100.22" {
			foundB = true
		}
	}
	if !foundB {
		t.Fatalf("expected host from Account B after account switch, got %+v", ctrl.Connections)
	}
}

func TestMobileSyncS3WebDAVTargetIsolationAndNoLegacyErrorLeak(t *testing.T) {
	ctrl := newTestController(t)
	ctx := context.Background()

	// Part A: S3 secret isolation, immediate secret clearing, and Region/PathStyle destChanged detection.
	ctrl.SyncState.S3Endpoint = ""
	ctrl.SyncState.S3Region = "us-east-1"
	ctrl.SyncState.S3Bucket = "mewo-bkt"
	ctrl.SyncState.S3AccessKey = "AKIA-TEST-1"
	ctrl.SyncState.S3SecretKey = "s3-secret-1"
	ctrl.SyncState.S3PathStyle = false
	ctrl.SaveS3SyncConfigAsync()
	if ctrl.SyncState.S3SecretKey != "" {
		t.Fatalf("expected SaveS3SyncConfigAsync to clear S3SecretKey immediately")
	}
	waitUntil(t, 3*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.Config.Backend == mewosync.BackendS3 && ctrl.SyncState.Config.S3.SecretID != ""
	}, "initial S3 save")
	origS3SecretID := ctrl.SyncState.Config.S3.SecretID

	// Changing S3 endpoint without re-entering SecretKey must NOT reuse origS3SecretID.
	ctrl.SyncState.S3Endpoint = "https://r2.example.invalid"
	ctrl.SyncState.S3SecretKey = ""
	ctrl.SaveS3SyncConfigAsync()
	if ctrl.SyncState.Busy || ctrl.SyncState.Config.S3.Endpoint != "" || ctrl.SyncState.Config.S3.SecretID != origS3SecretID {
		t.Fatalf("expected S3 endpoint change without secret to be blocked without reusing old SecretID")
	}
	if ctrl.Toast == nil || !strings.Contains(ctrl.Toast.Text, "请输入 S3 Secret Access Key") {
		t.Fatalf("expected missing S3 secret toast, got %+v", ctrl.Toast)
	}

	// Seed associated S3 sync_state + conflict to verify Region (when Endpoint=="") and PathStyle trigger destChanged.
	if err := ctrl.Store.SaveSyncState(ctx, storage.SyncState{Backend: string(mewosync.BackendS3), ServerRev: 2, DeviceID: "dev-1"}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Store.SaveSyncConflict(ctx, storage.SyncConflict{
		ID: "cf-s3-1", EntityType: "connection", EntityID: "c-1",
		LocalJSON: `{}`, RemoteJSON: `{}`, RemoteRev: 3, CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	ctrl.SyncState.S3Endpoint = ""
	ctrl.SyncState.S3Region = "eu-west-1"
	ctrl.SaveS3SyncConfigAsync()
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.Busy }, "S3 region change blocked")
	if ctrl.SyncState.Config.S3.Region != "us-east-1" || !ctrl.SyncState.StatusIsError {
		t.Fatalf("expected S3 Region change (empty Endpoint) to trigger destChanged conflict guard, cfg=%+v", ctrl.SyncState.Config.S3)
	}

	ctrl.SyncState.S3Region = "us-east-1"
	ctrl.SyncState.S3PathStyle = true
	ctrl.SyncState.StatusIsError = false
	ctrl.SaveS3SyncConfigAsync()
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.Busy }, "S3 PathStyle change blocked")
	if ctrl.SyncState.Config.S3.PathStyle || !ctrl.SyncState.StatusIsError {
		t.Fatalf("expected S3 PathStyle change to trigger destChanged conflict guard, cfg=%+v", ctrl.SyncState.Config.S3)
	}

	// Clear conflict and switch to WebDAV to test Username destChanged and Endpoint secret isolation.
	if err := ctrl.Store.DeleteSyncConflict(ctx, "cf-s3-1"); err != nil {
		t.Fatal(err)
	}
	ctrl.SyncState.WebDAVURL = "https://dav1.example.invalid/sync"
	ctrl.SyncState.WebDAVUser = "alice"
	ctrl.SyncState.WebDAVPass = "dav-pass-1"
	ctrl.SaveWebDAVSyncConfigAsync()
	if ctrl.SyncState.WebDAVPass != "" {
		t.Fatalf("expected SaveWebDAVSyncConfigAsync to clear WebDAVPass immediately")
	}
	waitUntil(t, 3*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.Config.Backend == mewosync.BackendWebDAV && ctrl.SyncState.Config.WebDAV.SecretID != ""
	}, "initial WebDAV save")
	origDavSecretID := ctrl.SyncState.Config.WebDAV.SecretID

	if err := ctrl.Store.SaveSyncState(ctx, storage.SyncState{Backend: string(mewosync.BackendWebDAV), ServerRev: 2, DeviceID: "dev-1"}); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.Store.SaveSyncConflict(ctx, storage.SyncConflict{
		ID: "cf-dav-1", EntityType: "connection", EntityID: "c-1",
		LocalJSON: `{}`, RemoteJSON: `{}`, RemoteRev: 3, CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	ctrl.SyncState.WebDAVUser = "bob"
	ctrl.SyncState.StatusIsError = false
	ctrl.SaveWebDAVSyncConfigAsync()
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.Busy }, "WebDAV username change blocked")
	if ctrl.SyncState.Config.WebDAV.Username != "alice" || !ctrl.SyncState.StatusIsError {
		t.Fatalf("expected WebDAV Username change to trigger destChanged conflict guard, cfg=%+v", ctrl.SyncState.Config.WebDAV)
	}

	if err := ctrl.Store.DeleteSyncConflict(ctx, "cf-dav-1"); err != nil {
		t.Fatal(err)
	}
	ctrl.SyncState.WebDAVURL = "https://dav2.example.invalid/sync"
	ctrl.SyncState.WebDAVUser = "alice"
	ctrl.SyncState.WebDAVPass = ""
	ctrl.SaveWebDAVSyncConfigAsync()
	waitUntil(t, 3*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.Config.WebDAV.Endpoint == "https://dav2.example.invalid/sync"
	}, "WebDAV endpoint change saved")
	if ctrl.SyncState.Config.WebDAV.SecretID != "" {
		t.Fatalf("expected WebDAV endpoint change not to reuse old SecretID %q, got %q", origDavSecretID, ctrl.SyncState.Config.WebDAV.SecretID)
	}

	// Part C: Snapshot & conflict operations on locked MewoCloud never leak legacy sync passphrase/recovery wording.
	cloud := newMockMewoCloudServer(t, "user-locked-ops", "locked-ops@example.test", "DesktopOnly#9")
	seedDesktopSyncHost(t, cloud.srv.URL, "user-locked-ops", "locked-ops@example.test", "DesktopOnly#9", core.Connection{
		Name: "锁态测试机", Host: "198.51.100.99", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	})
	ctrl2 := newTestController(t)
	ctrl2.SyncState.AuthEndpoint = cloud.srv.URL
	ctrl2.openAuthURL = func(string) error { return nil }
	ctrl2.StartMewoCloudBrowserLogin("")
	waitUntil(t, 3*time.Second, func() bool { return !ctrl2.SyncState.Busy && ctrl2.SyncState.pendingPKCE.state != "" }, "pkce locked-ops")
	ctrl2.HandleDeepLinkURL("mewossh://auth/callback?" + url.Values{"state": {ctrl2.SyncState.pendingPKCE.state}, "code": {"c-1"}}.Encode())
	waitUntil(t, 5*time.Second, func() bool { return ctrl2.SyncState.SignedIn && !ctrl2.SyncState.Busy }, "oauth signed in locked-ops")

	assertCleanLockedErr := func(op string) {
		t.Helper()
		const want = "当前设备缺少账号同步凭据，请退出后使用邮箱与密码重新登录"
		if !ctrl2.SyncState.StatusIsError || ctrl2.SyncState.StatusText != want {
			t.Fatalf("%s: got StatusIsError=%v StatusText=%q, want %q", op, ctrl2.SyncState.StatusIsError, ctrl2.SyncState.StatusText, want)
		}
		if strings.Contains(ctrl2.SyncState.StatusText, "同步口令") ||
			strings.Contains(ctrl2.SyncState.StatusText, "恢复密钥") ||
			strings.Contains(ctrl2.SyncState.StatusText, "sync: ") {
			t.Fatalf("%s leaked legacy wording: %q", op, ctrl2.SyncState.StatusText)
		}
	}

	ctrl2.CreateSyncSnapshotAsync()
	waitUntil(t, 3*time.Second, func() bool { return !ctrl2.SyncState.Busy && ctrl2.SyncState.StatusIsError }, "CreateSyncSnapshotAsync locked error")
	assertCleanLockedErr("CreateSyncSnapshotAsync")

	ctrl2.SyncState.StatusIsError = false
	ctrl2.SyncState.StatusText = ""
	ctrl2.RestoreSyncSnapshotAsync("snap-1")
	waitUntil(t, 3*time.Second, func() bool { return !ctrl2.SyncState.Busy && ctrl2.SyncState.StatusIsError }, "RestoreSyncSnapshotAsync locked error")
	assertCleanLockedErr("RestoreSyncSnapshotAsync")

	// Seed a real encrypted conflict row so ResolveConflict / ResolveAllConflicts hit ErrSyncKeyLocked.
	if err := ctrl2.Store.SaveSyncConflict(ctx, storage.SyncConflict{
		ID: "cf-locked-1", EntityType: "connection", EntityID: "c-locked",
		LocalJSON: `{"entity_type":"connection","entity_id":"c-locked","payload":{"name":"L"}}`,
		RemoteJSON: `{"entity_type":"connection","entity_id":"c-locked","payload":{"name":"R"}}`,
		RemoteRev: 2, CreatedAt: time.Now().UnixMilli(),
	}); err != nil {
		t.Fatal(err)
	}
	ctrl2.SyncState.StatusIsError = false
	ctrl2.SyncState.StatusText = ""
	ctrl2.ResolveSyncConflictAsync("cf-locked-1", mewosync.ResolveKeepLocal)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl2.SyncState.Busy && ctrl2.SyncState.StatusIsError }, "ResolveSyncConflictAsync locked error")
	assertCleanLockedErr("ResolveSyncConflictAsync")

	ctrl2.SyncState.StatusIsError = false
	ctrl2.SyncState.StatusText = ""
	ctrl2.ResolveAllSyncConflictsAsync(mewosync.ResolveKeepLocal)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl2.SyncState.Busy && ctrl2.SyncState.StatusIsError }, "ResolveAllSyncConflictsAsync locked error")
	assertCleanLockedErr("ResolveAllSyncConflictsAsync")
}

// asyncUIQueue replicates real Android mygo.Window.Update by enqueueing PostUI
// callbacks onto a buffered channel and returning immediately so worker goroutines
// exit and run all their defers BEFORE the UI thread drains the callback.
type asyncUIQueue struct {
	ch chan func()
}

func attachAsyncUIQueue(ctrl *Controller) *asyncUIQueue {
	q := &asyncUIQueue{ch: make(chan func(), 256)}
	ctrl.postUIMu.Lock()
	ctrl.postUITest = func(fn func()) {
		q.ch <- fn
	}
	ctrl.postUIMu.Unlock()
	return q
}

func (q *asyncUIQueue) waitPending(t *testing.T, timeout time.Duration, minCount int, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if len(q.ch) >= minCount {
			// Give the worker goroutine time to return and run all defers
			// before the UI callback executes, matching real Android scheduling.
			time.Sleep(10 * time.Millisecond)
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %d queued UI callback(s) (%s), got %d", minCount, desc, len(q.ch))
}

func (q *asyncUIQueue) drainOne() bool {
	select {
	case fn := <-q.ch:
		fn()
		return true
	default:
		return false
	}
}

func (q *asyncUIQueue) drainAll() int {
	n := 0
	for q.drainOne() {
		n++
	}
	return n
}

func (q *asyncUIQueue) takeAll() []func() {
	var out []func()
	for {
		select {
		case fn := <-q.ch:
			out = append(out, fn)
		default:
			return out
		}
	}
}

func (q *asyncUIQueue) drainUntil(t *testing.T, timeout time.Duration, cond func() bool, desc string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		select {
		case fn := <-q.ch:
			// Brief pause ensures the posting worker goroutine has exited and run
			// all defers before executing fn on the simulated UI thread.
			time.Sleep(5 * time.Millisecond)
			fn()
		case <-time.After(10 * time.Millisecond):
		}
	}
	if cond() {
		return
	}
	t.Fatalf("timeout draining async UI queue for %s", desc)
}

func TestMobileSyncAsyncPostUIDispatchAllOperations(t *testing.T) {
	const (
		userID   = "user-android-async-1"
		email    = "android-async@example.test"
		password = "AndroidAsyncPass#2026"
	)
	cloud := newMockMewoCloudServer(t, userID, email, password)

	// Set up a desktop client sharing the same MewoCloud account so we can seed
	// hosts, create real conflicts, and verify snapshots end-to-end.
	ctx := context.Background()
	deskDir := t.TempDir()
	deskStore, err := storage.Open(ctx, filepath.Join(deskDir, "desk.db"))
	if err != nil {
		t.Fatalf("desk storage.Open: %v", err)
	}
	t.Cleanup(func() { _ = deskStore.Close() })
	deskVault := vault.New()
	deskMeta, err := deskVault.InitDeviceMode(deskDir)
	if err != nil {
		t.Fatalf("desk InitDeviceMode: %v", err)
	}
	if err := deskStore.SaveVaultMeta(ctx, deskMeta); err != nil {
		t.Fatalf("desk SaveVaultMeta: %v", err)
	}
	deskHost1, err := deskStore.SaveConnection(ctx, core.Connection{
		Name: "桌面主机-1", Host: "203.0.113.101", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	})
	if err != nil {
		t.Fatalf("desk SaveConnection 1: %v", err)
	}
	deskHost2, err := deskStore.SaveConnection(ctx, core.Connection{
		Name: "桌面主机-2", Host: "203.0.113.102", Port: 2222, Username: "admin", AuthType: core.AuthPassword,
	})
	if err != nil {
		t.Fatalf("desk SaveConnection 2: %v", err)
	}
	deskCloud, err := mewosync.NewMewoCloudProvider(cloud.srv.URL, nil)
	if err != nil {
		t.Fatalf("desk NewMewoCloudProvider: %v", err)
	}
	deskCloud.SetSession(mewosync.AuthSession{
		AccessToken:  "acc-desktop-async",
		RefreshToken: "ref-desktop-async",
		DeviceID:     "dev-desktop-async",
		User:         mewosync.AccountUser{ID: userID, Email: email},
	})
	deskEng := mewosync.NewEngine(deskStore, deskVault, mewosync.SyncConfig{
		Backend:  mewosync.BackendMewoCloud,
		DeviceID: "dev-desktop-async",
		MewoCloud: mewosync.MewoCloudConfig{
			Endpoint: cloud.srv.URL, UserID: userID, UserEmail: email, DeviceID: "dev-desktop-async",
		},
	}, deskCloud)
	if _, err := deskEng.Initialize(ctx, desktopMewoCloudWrappingKey(password, userID)); err != nil {
		t.Fatalf("desk Initialize: %v", err)
	}
	if _, err := deskEng.SyncWithSnapshot(ctx, ""); err != nil {
		t.Fatalf("desk SyncWithSnapshot: %v", err)
	}
	if _, err := deskEng.CreateSnapshot(ctx, "Desktop Seed"); err != nil {
		t.Fatalf("desk CreateSnapshot: %v", err)
	}

	ctrl := newTestController(t)
	q := attachAsyncUIQueue(ctrl)
	ctrl.SyncState.AuthEndpoint = cloud.srv.URL
	ctrl.openAuthURL = func(string) error { return nil }

	// 1. SubmitMewoCloudAuthAsync: failed auth must set AuthError under async PostUI.
	ctrl.OpenMewoCloudAuthSheet(false)
	q.drainUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config loaded")

	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = "wrong-password"
	ctrl.SubmitMewoCloudAuthAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.Busy }, "failed auth finishes")
	if ctrl.SyncState.AuthError == "" || ctrl.SyncState.SignedIn || !ctrl.SyncState.AuthSheetOpen {
		t.Fatalf("failed auth callback dropped under async PostUI: err=%q signedIn=%v open=%v",
			ctrl.SyncState.AuthError, ctrl.SyncState.SignedIn, ctrl.SyncState.AuthSheetOpen)
	}

	// 2. SubmitMewoCloudAuthAsync: successful login closes AuthSheetOpen, installs remote/engine, unlocks key, notifies.
	ctrl.Toast = nil
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()
	q.drainUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy }, "successful login finishes")
	if ctrl.SyncState.AuthSheetOpen || !ctrl.SyncState.SignedIn ||
		ctrl.syncRemote == nil || ctrl.syncEngine == nil ||
		!ctrl.SyncState.KeyInitialized || !ctrl.SyncState.KeyUnlocked ||
		ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已登录 MewoCloud") {
		t.Fatalf("successful login callback dropped under async PostUI: open=%v signedIn=%v remote=%v eng=%v init=%v unlock=%v toast=%+v",
			ctrl.SyncState.AuthSheetOpen, ctrl.SyncState.SignedIn, ctrl.syncRemote != nil, ctrl.syncEngine != nil,
			ctrl.SyncState.KeyInitialized, ctrl.SyncState.KeyUnlocked, ctrl.Toast)
	}

	// 3. RefreshSyncStatusAsync: updates KeyInitialized, KeyUnlocked, RemoteRev, Snapshots.
	cloud.mu.Lock()
	wantSnaps := len(cloud.snaps)
	cloud.mu.Unlock()
	if wantSnaps == 0 {
		t.Fatal("expected seeded snapshots on mock cloud")
	}
	ctrl.SyncState.KeyInitialized = false
	ctrl.SyncState.KeyUnlocked = false
	ctrl.SyncState.Snapshots = nil
	ctrl.SyncState.RemoteRev = -1
	ctrl.RefreshSyncStatusAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return ctrl.SyncState.KeyInitialized && ctrl.SyncState.KeyUnlocked &&
			len(ctrl.SyncState.Snapshots) == wantSnaps && ctrl.SyncState.RemoteRev == 0 &&
			ctrl.syncRefreshCancel == nil
	}, "RefreshSyncStatusAsync unlocked")

	// 4. SyncNowAsync success: pulls desktop hosts, reloads Connections, updates LastRecord & RemoteRev, non-error Toast.
	ctrl.Toast = nil
	ctrl.SyncNowAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.LastRecord.AtMS > 0 && len(ctrl.Connections) == 2
	}, "SyncNowAsync success")
	if ctrl.SyncState.StatusIsError || ctrl.SyncState.RemoteRev == 0 ||
		ctrl.SyncState.LastRecord.Outcome != "success" || ctrl.SyncState.LastRecord.PulledCount < 2 ||
		ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "同步完成") {
		t.Fatalf("SyncNowAsync success UI update incomplete: err=%v rev=%d rec=%+v toast=%+v",
			ctrl.SyncState.StatusIsError, ctrl.SyncState.RemoteRev, ctrl.SyncState.LastRecord, ctrl.Toast)
	}
	// Drain follow-up RefreshSyncStatusAsync queued by SyncNowAsync.
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.syncRefreshCancel == nil }, "follow-up refresh after sync")

	// 5. CreateSyncSnapshotAsync under async PostUI.
	ctrl.Toast = nil
	prevSnaps := len(ctrl.SyncState.Snapshots)
	ctrl.CreateSyncSnapshotAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.Toast != nil && strings.Contains(ctrl.Toast.Text, "已创建云端快照")
	}, "CreateSyncSnapshotAsync")
	q.drainUntil(t, 5*time.Second, func() bool {
		return len(ctrl.SyncState.Snapshots) == prevSnaps+1
	}, "snapshots refreshed after CreateSyncSnapshotAsync")
	var snapID string
	for _, s := range ctrl.SyncState.Snapshots {
		if strings.HasPrefix(s.Label, "Android ") {
			snapID = s.ID
			break
		}
	}
	if snapID == "" {
		t.Fatalf("expected newly created Android snapshot in %+v", ctrl.SyncState.Snapshots)
	}

	// 6. RestoreSyncSnapshotAsync under async PostUI: delete a host locally, restore snapshot, verify host returns.
	ctrl.DeleteConnection(deskHost2.ID)
	if len(ctrl.Connections) != 1 {
		t.Fatalf("expected 1 host after delete, got %d", len(ctrl.Connections))
	}
	ctrl.Toast = nil
	ctrl.SyncState.SnapshotsOpen = true
	ctrl.RestoreSyncSnapshotAsync(snapID)
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && !ctrl.SyncState.SnapshotsOpen && len(ctrl.Connections) == 2
	}, "RestoreSyncSnapshotAsync")
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已恢复所选云端快照") {
		t.Fatalf("RestoreSyncSnapshotAsync toast mismatch: %+v", ctrl.Toast)
	}

	// 7. Real conflicts -> ResolveSyncConflictAsync & ResolveAllSyncConflictsAsync under async PostUI.
	// Modify both hosts locally on mobile and remotely on desktop to generate 2 conflicts.
	for _, conn := range ctrl.Connections {
		conn.Name += "-mobile"
		if _, err := ctrl.Store.SaveConnection(ctx, conn); err != nil {
			t.Fatalf("mobile edit %s: %v", conn.ID, err)
		}
	}
	deskHost1.Name = "桌面主机-1-remote"
	if _, err := deskStore.SaveConnection(ctx, deskHost1); err != nil {
		t.Fatalf("desk edit 1: %v", err)
	}
	deskHost2.Name = "桌面主机-2-remote"
	if _, err := deskStore.SaveConnection(ctx, deskHost2); err != nil {
		t.Fatalf("desk edit 2: %v", err)
	}
	if _, err := deskEng.SyncWithSnapshot(ctx, ""); err != nil {
		t.Fatalf("desk push edits: %v", err)
	}

	ctrl.SyncNowAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && len(ctrl.SyncState.Conflicts) == 2
	}, "SyncNowAsync surfaces 2 conflicts")
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.syncRefreshCancel == nil }, "refresh after conflict sync")

	firstConflictID := ctrl.SyncState.Conflicts[0].ID
	ctrl.Toast = nil
	ctrl.ResolveSyncConflictAsync(firstConflictID, mewosync.ResolveUseRemote)
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && len(ctrl.SyncState.Conflicts) == 1
	}, "ResolveSyncConflictAsync")
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已处理同步冲突") {
		t.Fatalf("ResolveSyncConflictAsync toast mismatch: %+v", ctrl.Toast)
	}

	ctrl.Toast = nil
	ctrl.ResolveAllSyncConflictsAsync(mewosync.ResolveKeepLocal)
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && len(ctrl.SyncState.Conflicts) == 0
	}, "ResolveAllSyncConflictsAsync")
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已处理 1 条冲突") {
		t.Fatalf("ResolveAllSyncConflictsAsync toast mismatch: %+v", ctrl.Toast)
	}

	// 8. SyncNowAsync failure path: ErrUnauthorized maps to clear MewoCloud re-login error & toast.
	cloud.forceUnauthorized.Store(true)
	ctrl.Toast = nil
	ctrl.SyncNowAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.StatusIsError
	}, "SyncNowAsync ErrUnauthorized")
	const wantUnauthCloud = "MewoCloud 登录已失效，请退出后重新登录"
	if ctrl.SyncState.StatusText != wantUnauthCloud ||
		ctrl.Toast == nil || !ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, wantUnauthCloud) {
		t.Fatalf("SyncNowAsync ErrUnauthorized mismatch: status=%q toast=%+v", ctrl.SyncState.StatusText, ctrl.Toast)
	}
	cloud.forceUnauthorized.Store(false)

	// Verify mobileSyncErrorText mappings for non-MewoCloud ErrUnauthorized, DeadlineExceeded, and ErrVaultLocked.
	if got := mobileSyncErrorText(mewosync.BackendS3, mewosync.ErrUnauthorized); got != "远端认证已失效，请检查凭据后重试" {
		t.Fatalf("mobileSyncErrorText(S3, ErrUnauthorized) = %q", got)
	}
	if got := mobileSyncErrorText(mewosync.BackendMewoCloud, context.DeadlineExceeded); got != "同步请求超时，请检查网络后重试" {
		t.Fatalf("mobileSyncErrorText(DeadlineExceeded) = %q", got)
	}
	if got := mobileSyncErrorText(mewosync.BackendMewoCloud, vault.ErrVaultLocked); got != "请先解锁保险箱" {
		t.Fatalf("mobileSyncErrorText(ErrVaultLocked) = %q", got)
	}

	// 9. LogoutMewoCloudAsync under async PostUI.
	ctrl.Toast = nil
	ctrl.LogoutMewoCloudAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && !ctrl.SyncState.SignedIn
	}, "LogoutMewoCloudAsync")
	if ctrl.SyncState.KeyUnlocked || ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已退出 MewoCloud 账号") {
		t.Fatalf("LogoutMewoCloudAsync UI update mismatch: unlocked=%v toast=%+v", ctrl.SyncState.KeyUnlocked, ctrl.Toast)
	}

	// 10. DetachSyncAsync under async PostUI.
	ctrl.Toast = nil
	ctrl.DetachSyncAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.Config.Backend == mewosync.BackendOff && ctrl.SyncState.AssociatedBackend == ""
	}, "DetachSyncAsync")
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已解除云端同步关联") {
		t.Fatalf("DetachSyncAsync toast mismatch: %+v", ctrl.Toast)
	}

	// 11. SwitchSyncBackendAsync under async PostUI.
	ctrl.Toast = nil
	ctrl.SwitchSyncBackendAsync(mewosync.BackendWebDAV)
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.Config.Backend == mewosync.BackendWebDAV
	}, "SwitchSyncBackendAsync")
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已切换同步后端") {
		t.Fatalf("SwitchSyncBackendAsync toast mismatch: %+v", ctrl.Toast)
	}

	// 12. SaveS3SyncConfigAsync under async PostUI.
	ctrl.Toast = nil
	ctrl.SyncState.S3Endpoint = "https://s3.example.invalid"
	ctrl.SyncState.S3Region = "auto"
	ctrl.SyncState.S3Bucket = "async-bkt"
	ctrl.SyncState.S3AccessKey = "AKIA-ASYNC"
	ctrl.SyncState.S3SecretKey = "secret-async"
	ctrl.SaveS3SyncConfigAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.Config.Backend == mewosync.BackendS3 && ctrl.SyncState.Config.S3.Bucket == "async-bkt"
	}, "SaveS3SyncConfigAsync")
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已保存 S3 同步配置") {
		t.Fatalf("SaveS3SyncConfigAsync toast mismatch: %+v", ctrl.Toast)
	}
	ctrl.cancelSyncRefresh()
	q.drainAll()

	// 13. SaveWebDAVSyncConfigAsync under async PostUI.
	ctrl.Toast = nil
	ctrl.SyncState.WebDAVURL = "https://dav.example.invalid/mewo"
	ctrl.SyncState.WebDAVUser = "davuser"
	ctrl.SyncState.WebDAVPass = "davpass"
	ctrl.SaveWebDAVSyncConfigAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.Config.Backend == mewosync.BackendWebDAV && ctrl.SyncState.Config.WebDAV.Endpoint == "https://dav.example.invalid/mewo"
	}, "SaveWebDAVSyncConfigAsync")
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已保存 WebDAV 同步配置") {
		t.Fatalf("SaveWebDAVSyncConfigAsync toast mismatch: %+v", ctrl.Toast)
	}
	ctrl.cancelSyncRefresh()
	q.drainAll()

	// 14. StartMewoCloudBrowserLogin + RefreshSyncStatusAsync missing wrapping key + SyncNowAsync ErrSyncKeyLocked under async PostUI.
	ctrlLocked := newTestController(t)
	qLocked := attachAsyncUIQueue(ctrlLocked)
	ctrlLocked.SyncState.AuthEndpoint = cloud.srv.URL
	ctrlLocked.openAuthURL = func(string) error { return nil }

	ctrlLocked.StartMewoCloudBrowserLogin("")
	qLocked.drainUntil(t, 5*time.Second, func() bool {
		return !ctrlLocked.SyncState.Busy && ctrlLocked.SyncState.pendingPKCE.state != "" &&
			ctrlLocked.Toast != nil && strings.Contains(ctrlLocked.Toast.Text, "请在浏览器中完成授权")
	}, "StartMewoCloudBrowserLogin under async PostUI")

	state := ctrlLocked.SyncState.pendingPKCE.state
	ctrlLocked.HandleDeepLinkURL("mewossh://auth/callback?" + url.Values{"state": {state}, "code": {"async-oauth-code"}}.Encode())
	qLocked.drainUntil(t, 5*time.Second, func() bool {
		return ctrlLocked.SyncState.SignedIn && !ctrlLocked.SyncState.Busy
	}, "OAuth callback completes under async PostUI")

	// Reset flags and run RefreshSyncStatusAsync to confirm it detects missing wrapping key (KeyInitialized=true, KeyUnlocked=false).
	ctrlLocked.SyncState.KeyInitialized = false
	ctrlLocked.SyncState.KeyUnlocked = true
	ctrlLocked.RefreshSyncStatusAsync()
	qLocked.drainUntil(t, 5*time.Second, func() bool {
		return ctrlLocked.SyncState.KeyInitialized && !ctrlLocked.SyncState.KeyUnlocked && ctrlLocked.syncRefreshCancel == nil
	}, "RefreshSyncStatusAsync detects missing wrapping key")

	// SyncNowAsync failure path: ErrSyncKeyLocked sets StatusIsError, StatusText, and error Toast.
	ctrlLocked.Toast = nil
	ctrlLocked.SyncNowAsync()
	qLocked.drainUntil(t, 5*time.Second, func() bool {
		return !ctrlLocked.SyncState.Busy && ctrlLocked.SyncState.StatusIsError
	}, "SyncNowAsync ErrSyncKeyLocked under async PostUI")
	const wantLockedMsg = "当前设备缺少账号同步凭据，请退出后使用邮箱与密码重新登录"
	if ctrlLocked.SyncState.StatusText != wantLockedMsg ||
		ctrlLocked.Toast == nil || !ctrlLocked.Toast.IsError || !strings.Contains(ctrlLocked.Toast.Text, wantLockedMsg) {
		t.Fatalf("SyncNowAsync ErrSyncKeyLocked mismatch: status=%q toast=%+v", ctrlLocked.SyncState.StatusText, ctrlLocked.Toast)
	}
}

func TestMobileSyncAsyncPostUIQueuedCancellationRace(t *testing.T) {
	const (
		userID   = "user-race-async-1"
		email    = "race-async@example.test"
		password = "RaceAsyncPass#2026"
	)

	var (
		blockPull   atomic.Bool
		pullEntered = make(chan struct{}, 4)
		pullDone    = make(chan struct{}, 4)
		snapsDone   = make(chan struct{}, 4)
		releasePull = make(chan struct{})
	)
	baseCloud := newMockMewoCloudServer(t, userID, email, password)
	seedDesktopSyncHost(t, baseCloud.srv.URL, userID, email, password, core.Connection{
		Name: "竞态测试机", Host: "198.51.100.200", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	})
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/sync/pull" && blockPull.Load() {
			select {
			case pullEntered <- struct{}{}:
			default:
			}
			select {
			case <-releasePull:
			case <-r.Context().Done():
				return
			}
		}
		baseCloud.handle(w, r)
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/sync/pull" {
			select {
			case pullDone <- struct{}{}:
			default:
			}
		}
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/snapshots" {
			select {
			case snapsDone <- struct{}{}:
			default:
			}
		}
	}))
	defer proxySrv.Close()

	drainCh := func(ch chan struct{}) {
		for {
			select {
			case <-ch:
			default:
				return
			}
		}
	}

	ctrl := newTestController(t)
	q := attachAsyncUIQueue(ctrl)
	ctrl.SwitchToMasterPasswordAsync("MasterRace#2026", "MasterRace#2026")
	q.drainUntil(t, 5*time.Second, func() bool { return ctrl.Vault.Mode() == vault.ModeMasterPassword }, "master password mode")

	// Sign in and unlock sync.
	ctrl.SyncState.AuthEndpoint = proxySrv.URL
	ctrl.OpenMewoCloudAuthSheet(false)
	q.drainUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config")
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()
	q.drainUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy }, "login")
	q.drainAll()

	// Case A: LockVaultNow() runs AFTER SyncNowAsync worker enqueues its PostUI callback and BEFORE UI queue drains.
	drainCh(pullDone)
	ctrl.Toast = nil
	ctrl.SyncNowAsync()
	select {
	case <-pullDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for SyncNowAsync pull to complete on server")
	}
	// Wait until worker exits syncWorkerMu and enqueues its finishSyncOp callback.
	ctrl.syncWorkerMu.Lock()
	ctrl.syncWorkerMu.Unlock()
	q.waitPending(t, 5*time.Second, 1, "SyncNowAsync queued before lock")
	if !ctrl.SyncState.Busy || ctrl.syncOpCancel == nil {
		t.Fatalf("expected Busy=true and syncOpCancel!=nil while callback is still queued")
	}

	// Lock vault before draining the queued callback.
	ctrl.LockVaultNow()
	ctrl.Toast = nil
	ctrl.Connections = nil

	// Drain the stale queued callback: must NOT clobber Busy, syncOpCancel, KeyUnlocked, StatusText, Connections, or Toast.
	if drained := q.drainAll(); drained == 0 {
		t.Fatal("expected at least one queued callback to drain")
	}
	if ctrl.SyncState.Busy || ctrl.syncOpCancel != nil ||
		ctrl.SyncState.KeyUnlocked || ctrl.SyncState.StatusText != "" ||
		ctrl.SyncState.StatusIsError || len(ctrl.Connections) != 0 || ctrl.Toast != nil {
		t.Fatalf("stale SyncNowAsync callback clobbered locked state: busy=%v cancel=%v unlock=%v status=%q err=%v conns=%d toast=%+v",
			ctrl.SyncState.Busy, ctrl.syncOpCancel != nil, ctrl.SyncState.KeyUnlocked,
			ctrl.SyncState.StatusText, ctrl.SyncState.StatusIsError, len(ctrl.Connections), ctrl.Toast)
	}

	// Case B: A newer in-flight sync op starts AFTER an earlier worker enqueues its PostUI callback and BEFORE UI drains.
	ctrl.UnlockWithPasswordAsync("MasterRace#2026")
	q.drainUntil(t, 5*time.Second, func() bool { return !ctrl.Vault.IsLocked() && !ctrl.VaultState.UnlockBusy }, "unlock vault")
	q.drainUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.KeyUnlocked && ctrl.syncRefreshCancel == nil }, "refresh after unlock")
	q.drainAll()

	// B1: RefreshSyncStatusAsync queues a callback, then SyncNowAsync (blocked on server) starts before drain.
	drainCh(snapsDone)
	ctrl.SyncState.StatusText = ""
	ctrl.Toast = nil
	ctrl.RefreshSyncStatusAsync()
	select {
	case <-snapsDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for RefreshSyncStatusAsync snapshots request")
	}
	ctrl.syncWorkerMu.Lock()
	ctrl.syncWorkerMu.Unlock()
	q.waitPending(t, 5*time.Second, 1, "RefreshSyncStatusAsync queued")
	staleRefreshCallbacks := q.takeAll()

	blockPull.Store(true)
	ctrl.SyncNowAsync()
	select {
	case <-pullEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for newer SyncNowAsync to enter pull")
	}
	if !ctrl.SyncState.Busy || ctrl.syncOpCancel == nil || ctrl.SyncState.StatusText != "正在同步…" {
		t.Fatalf("expected active newer sync op, busy=%v cancel=%v status=%q",
			ctrl.SyncState.Busy, ctrl.syncOpCancel != nil, ctrl.SyncState.StatusText)
	}

	// Execute stale refresh callbacks while newer SyncNowAsync is in flight.
	for _, fn := range staleRefreshCallbacks {
		fn()
	}
	if !ctrl.SyncState.Busy || ctrl.syncOpCancel == nil || ctrl.SyncState.StatusText != "正在同步…" || ctrl.Toast != nil {
		t.Fatalf("stale RefreshSyncStatusAsync callback clobbered in-flight sync op: busy=%v cancel=%v status=%q toast=%+v",
			ctrl.SyncState.Busy, ctrl.syncOpCancel != nil, ctrl.SyncState.StatusText, ctrl.Toast)
	}

	// B2: Enqueue a stale finishSyncOp callback from an older epoch and drain it while the newer op is still in flight.
	staleOpCtx, staleOpCancel := context.WithCancel(context.Background())
	oldEpoch := ctrl.syncEpoch - 1
	posted := ctrl.finishSyncOp(oldEpoch, staleOpCtx, staleOpCancel, func() {
		ctrl.SyncState.KeyUnlocked = false
		ctrl.SyncState.StatusText = "stale-clobber"
		ctrl.Connections = nil
		ctrl.Notify("stale-toast", true)
	})
	if !posted {
		t.Fatal("expected stale finishSyncOp to enqueue")
	}
	for _, fn := range q.takeAll() {
		fn()
	}
	if staleOpCtx.Err() == nil {
		t.Fatal("expected stale finishSyncOp to cancel its own opCtx to avoid leaks")
	}
	if !ctrl.SyncState.Busy || ctrl.syncOpCancel == nil ||
		!ctrl.SyncState.KeyUnlocked || ctrl.SyncState.StatusText != "正在同步…" || ctrl.Toast != nil {
		t.Fatalf("stale finishSyncOp callback clobbered newer op: busy=%v cancel=%v unlock=%v status=%q toast=%+v",
			ctrl.SyncState.Busy, ctrl.syncOpCancel != nil, ctrl.SyncState.KeyUnlocked, ctrl.SyncState.StatusText, ctrl.Toast)
	}

	// Release newer SyncNowAsync and verify it finishes cleanly.
	close(releasePull)
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.LastRecord.Outcome == "success" && len(ctrl.Connections) == 1
	}, "newer SyncNowAsync finishes cleanly")
	if ctrl.Toast == nil || ctrl.Toast.IsError || ctrl.SyncState.StatusIsError {
		t.Fatalf("newer SyncNowAsync failed unexpectedly: err=%v status=%q toast=%+v",
			ctrl.SyncState.StatusIsError, ctrl.SyncState.StatusText, ctrl.Toast)
	}
}

func TestMobileSyncAsyncOverlappingRefreshAndInteractiveErrors(t *testing.T) {
	const (
		userID   = "user-overlap-1"
		email    = "overlap@example.test"
		password = "OverlapPass#2026"
	)

	var (
		blockSnaps   atomic.Bool
		stallSnaps   atomic.Bool
		snapsEntered = make(chan struct{}, 4)
		snapsDone    = make(chan struct{}, 4)
		releaseSnaps = make(chan struct{})
	)
	baseCloud := newMockMewoCloudServer(t, userID, email, password)
	seedDesktopSyncHost(t, baseCloud.srv.URL, userID, email, password, core.Connection{
		Name: "快照主机", Host: "198.51.100.210", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	})
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/snapshots" {
			if stallSnaps.Load() {
				select {
				case <-time.After(300 * time.Millisecond):
				case <-r.Context().Done():
					return
				}
			}
			if blockSnaps.Load() {
				select {
				case snapsEntered <- struct{}{}:
				default:
				}
				select {
				case <-releaseSnaps:
				case <-r.Context().Done():
					return
				}
			}
		}
		baseCloud.handle(w, r)
		if r.Method == http.MethodGet && r.URL.Path == "/api/v1/snapshots" {
			select {
			case snapsDone <- struct{}{}:
			default:
			}
		}
	}))
	defer proxySrv.Close()

	ctrl := newTestController(t)
	q := attachAsyncUIQueue(ctrl)
	ctrl.SyncState.AuthEndpoint = proxySrv.URL
	ctrl.OpenMewoCloudAuthSheet(false)
	q.drainUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config")
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()
	q.drainUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy }, "login")
	q.drainAll()

	// 1. Overlapping RefreshSyncStatusAsync under the SAME syncEpoch:
	// Refresh #1 finishes and queues its callback; Refresh #2 starts (blocked) before #1 drains.
	for len(snapsDone) > 0 {
		<-snapsDone
	}
	ctrl.SyncState.Snapshots = nil
	epochBefore := ctrl.syncEpoch
	ctrl.RefreshSyncStatusAsync()
	select {
	case <-snapsDone:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for refresh #1 snapshots")
	}
	ctrl.syncWorkerMu.Lock()
	ctrl.syncWorkerMu.Unlock()
	q.waitPending(t, 5*time.Second, 1, "refresh #1 callback queued")
	staleRefresh1 := q.takeAll()

	blockSnaps.Store(true)
	ctrl.RefreshSyncStatusAsync()
	if ctrl.syncEpoch != epochBefore {
		t.Fatalf("expected overlapping RefreshSyncStatusAsync to share syncEpoch %d, got %d", epochBefore, ctrl.syncEpoch)
	}
	select {
	case <-snapsEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for refresh #2 to enter snapshots")
	}
	// Draining refresh #1's stale callback must NOT nil refresh #2's syncRefreshCancel or apply stale snapshots.
	for _, fn := range staleRefresh1 {
		fn()
	}
	if ctrl.syncRefreshCancel == nil {
		t.Fatal("stale refresh #1 callback nil'd refresh #2's syncRefreshCancel under same syncEpoch")
	}
	if len(ctrl.SyncState.Snapshots) != 0 {
		t.Fatalf("stale refresh #1 callback applied snapshots while refresh #2 is active: %+v", ctrl.SyncState.Snapshots)
	}
	close(releaseSnaps)
	q.drainUntil(t, 5*time.Second, func() bool {
		return ctrl.syncRefreshCancel == nil && len(ctrl.SyncState.Snapshots) > 0
	}, "refresh #2 completes and applies snapshots")

	// 2. Interactive RefreshSnapshotsAsync timeout clears syncRefreshCancel & surfaces SnapshotsError (not "暂无云端快照").
	ctrl.SyncState.Snapshots = nil
	ctrl.SyncState.SnapshotsOpen = true
	ctrl.syncRefreshTimeout = 40 * time.Millisecond
	blockSnaps.Store(false)
	stallSnaps.Store(true)
	ctrl.RefreshSnapshotsAsync()
	if !ctrl.SyncState.SnapshotsLoading {
		t.Fatal("expected SnapshotsLoading=true when RefreshSnapshotsAsync starts")
	}
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.SnapshotsLoading && ctrl.syncRefreshCancel == nil
	}, "RefreshSnapshotsAsync timeout cleans up")
	const wantTimeoutMsg = "同步请求超时，请检查网络后重试"
	if ctrl.SyncState.SnapshotsError != wantTimeoutMsg {
		t.Fatalf("expected SnapshotsError=%q, got %q", wantTimeoutMsg, ctrl.SyncState.SnapshotsError)
	}
	ctrl.ActiveTab = TabSettings
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, wantTimeoutMsg) || strings.Contains(got, "暂无云端快照") {
		t.Fatalf("snapshots sheet should show timeout error instead of empty state, got: %s", got)
	}

	// Recover server and verify RefreshSnapshotsAsync clears SnapshotsError and loads snapshots.
	stallSnaps.Store(false)
	ctrl.syncRefreshTimeout = 0
	ctrl.RefreshSnapshotsAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.SnapshotsLoading && ctrl.syncRefreshCancel == nil && len(ctrl.SyncState.Snapshots) > 0
	}, "RefreshSnapshotsAsync recovers")
	if ctrl.SyncState.SnapshotsError != "" {
		t.Fatalf("expected SnapshotsError cleared on success, got %q", ctrl.SyncState.SnapshotsError)
	}

	// 3. BioGateLocked blocks RefreshSyncStatusAsync, and CheckBiometricAvailabilityAsync restores sync when biometrics unavailable.
	ctrl.VaultState.BioGateLocked = true
	ctrl.syncVaultLocked()
	ctrl.RefreshSyncStatusAsync()
	if ctrl.syncRefreshCancel != nil {
		t.Fatal("RefreshSyncStatusAsync should not start while BioGateLocked is true")
	}
	ctrl.Bio = &mockBiometric{kind: biometrics.None}
	ctrl.CheckBiometricAvailabilityAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.VaultState.BioGateLocked && ctrl.syncEngine != nil && ctrl.SyncState.KeyUnlocked && ctrl.syncRefreshCancel == nil
	}, "BioGateLocked clear restores syncEngine and refreshes status")

	// 4. Cold-start BioGateLocked=true with already-initialized non-nil syncEngine still triggers RefreshSyncStatusAsync on dismiss.
	ctrl.VaultState.BioGateLocked = true
	ctrl.SyncState.Snapshots = nil
	if ctrl.syncEngine == nil {
		t.Fatal("expected non-nil syncEngine for cold-start BioGateLocked test")
	}
	ctrl.CheckBiometricAvailabilityAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.VaultState.BioGateLocked && len(ctrl.SyncState.Snapshots) > 0 && ctrl.syncRefreshCancel == nil
	}, "cold-start BioGateLocked dismissal with non-nil syncEngine triggers RefreshSyncStatusAsync")
}

func TestMobileSyncAsyncFetchConfigTimeoutAndCancel(t *testing.T) {
	var (
		mode     atomic.Int32 // 0=stall, 1=404
		entered  = make(chan struct{}, 4)
		release  = make(chan struct{})
		opened   atomic.Int32
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v1/auth/config":
			select {
			case entered <- struct{}{}:
			default:
			}
			if mode.Load() == 0 {
				select {
				case <-release:
				case <-r.Context().Done():
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"error":{"code":"not_found"}}`)
		case "POST /api/v1/auth/captcha/challenge":
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"challenge_id":"ch-fallback-1","expires_in_sec":300}`)
		case "GET /api/v1/auth/captcha/status":
			fmt.Fprint(w, `{"status":"pending"}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	ctrl := newTestController(t)
	q := attachAsyncUIQueue(ctrl)
	ctrl.SyncState.AuthEndpoint = srv.URL
	ctrl.SyncState.AuthSheetOpen = true
	ctrl.openAuthURL = func(string) error {
		opened.Add(1)
		return nil
	}

	// 1. Timeout (DeadlineExceeded): clears AuthInAppCaptcha and surfaces AuthError without falling back to broken endpoint.
	ctrl.mobileAuthTimeout = 40 * time.Millisecond
	mode.Store(0)
	ctrl.fetchMobileConfigAndBeginCaptcha("login")
	if ctrl.SyncState.AuthInAppCaptcha == nil {
		t.Fatal("expected AuthInAppCaptcha pending during config fetch")
	}
	q.drainUntil(t, 3*time.Second, func() bool {
		return ctrl.SyncState.AuthInAppCaptcha == nil && ctrl.SyncState.AuthError != ""
	}, "fetchMobileConfigAndBeginCaptcha timeout clears spinner and sets AuthError")
	if ctrl.SyncState.AuthCaptcha != nil || opened.Load() != 0 {
		t.Fatalf("timeout should not retry broken endpoint via browser captcha, captcha=%v opened=%d",
			ctrl.SyncState.AuthCaptcha != nil, opened.Load())
	}
	if !strings.Contains(ctrl.SyncState.AuthError, "无法连接云端服务") {
		t.Fatalf("unexpected timeout AuthError: %q", ctrl.SyncState.AuthError)
	}

	// 2. Explicit Cancel (Canceled): early-returns cleanly with no AuthError and no browser fallback.
	for len(entered) > 0 {
		<-entered
	}
	ctrl.mobileAuthTimeout = 5 * time.Second
	ctrl.SyncState.AuthError = ""
	ctrl.fetchMobileConfigAndBeginCaptcha("login")
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for auth/config request")
	}
	ctrl.CancelMobileCaptcha()
	time.Sleep(40 * time.Millisecond)
	q.drainAll()
	if ctrl.SyncState.AuthInAppCaptcha != nil || ctrl.SyncState.AuthCaptcha != nil || ctrl.SyncState.AuthError != "" {
		t.Fatalf("canceled config fetch left stale state: inApp=%v cap=%v err=%q",
			ctrl.SyncState.AuthInAppCaptcha != nil, ctrl.SyncState.AuthCaptcha != nil, ctrl.SyncState.AuthError)
	}

	// 3. 404 (ErrRemoteNotFound): falls back to browser captcha; closing sheet cancels wait cleanly via acceptMobileCaptchaTicket.
	mode.Store(1)
	ctrl.fetchMobileConfigAndBeginCaptcha("login")
	q.drainUntil(t, 3*time.Second, func() bool {
		return ctrl.SyncState.AuthInAppCaptcha == nil && ctrl.SyncState.AuthCaptcha != nil && ctrl.SyncState.AuthCaptcha.challengeID == "ch-fallback-1"
	}, "404 fallback opens browser captcha")
	capCtx := ctrl.SyncState.AuthCaptcha.ctx
	ctrl.SyncState.AuthSheetOpen = false
	if ctrl.acceptMobileCaptchaTicket("ch-fallback-1", "some-ticket") {
		t.Fatal("expected acceptMobileCaptchaTicket to reject when AuthSheetOpen=false")
	}
	if ctrl.SyncState.AuthCaptcha != nil || capCtx.Err() == nil {
		t.Fatal("expected acceptMobileCaptchaTicket with closed sheet to cancel AuthCaptcha cleanly")
	}
	close(release)
}

func TestMobileSyncAsyncCloseCancelsContextsViaDefer(t *testing.T) {
	const (
		userID   = "user-close-1"
		email    = "close@example.test"
		password = "ClosePass#2026"
	)

	var (
		pullEntered = make(chan struct{}, 2)
		pullCtxCh   = make(chan context.Context, 2)
		releasePull = make(chan struct{})
	)
	baseCloud := newMockMewoCloudServer(t, userID, email, password)
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/api/v1/sync/pull" {
			// Drain POST body so net/http's HTTP/1.1 server starts its background
			// reader and cancels r.Context() promptly when the client closes.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case pullEntered <- struct{}{}:
			default:
			}
			select {
			case pullCtxCh <- r.Context():
			default:
			}
			select {
			case <-releasePull:
				return
			case <-r.Context().Done():
				return
			}
		}
		baseCloud.handle(w, r)
	}))
	defer proxySrv.Close()
	defer close(releasePull)

	ctrl := newTestController(t)
	q := attachAsyncUIQueue(ctrl)
	ctrl.SyncState.AuthEndpoint = proxySrv.URL
	ctrl.OpenMewoCloudAuthSheet(false)
	q.drainUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config")
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()
	q.drainUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy }, "login")
	q.drainAll()

	// Start SyncNowAsync, wait until it enters server, then Close() controller.
	ctrl.SyncNowAsync()
	select {
	case <-pullEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for SyncNowAsync pull")
	}
	reqCtx := <-pullCtxCh
	ctrl.Close()

	// Request context must be canceled promptly by Close() before releasePull closes.
	select {
	case <-reqCtx.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("expected Close() to cancel in-flight sync request context")
	}

	// Verify postUI & finishSyncOp return false after Close() so worker defer cancels opCtx/refreshCtx cleanly.
	opCtx, opCancel := context.WithCancel(context.Background())
	posted := false
	func() {
		defer func() {
			if !posted {
				opCancel()
			}
		}()
		posted = ctrl.finishSyncOp(ctrl.syncEpoch, opCtx, opCancel, func() {
			t.Error("finishSyncOp callback must not execute after Close()")
		})
	}()
	if posted {
		t.Fatal("expected finishSyncOp to return false after Close()")
	}
	if opCtx.Err() == nil {
		t.Fatal("expected worker defer to cancel opCtx when postUI returns false")
	}

	refCtx, refCancel := context.WithCancel(context.Background())
	refPosted := false
	func() {
		defer func() {
			if !refPosted {
				refCancel()
			}
		}()
		refPosted = ctrl.postUI(func() {
			t.Error("postUI callback must not execute after Close()")
		})
	}()
	if refPosted || refCtx.Err() == nil {
		t.Fatalf("expected postUI=false and refCtx canceled after Close(), posted=%v err=%v", refPosted, refCtx.Err())
	}
}

func TestMobileSyncAsyncAutoPrepareKeyAndConflictStatusPreserved(t *testing.T) {
	const (
		userID   = "user-prep-1"
		email    = "prep@example.test"
		password = "PrepPass#2026"
	)
	ctx := context.Background()
	cloud := newMockMewoCloudServer(t, userID, email, password)

	// Seed a desktop client & host.
	deskDir := t.TempDir()
	deskStore, err := storage.Open(ctx, filepath.Join(deskDir, "desk.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = deskStore.Close() })
	deskVault := vault.New()
	deskMeta, err := deskVault.InitDeviceMode(deskDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := deskStore.SaveVaultMeta(ctx, deskMeta); err != nil {
		t.Fatal(err)
	}
	deskConn, err := deskStore.SaveConnection(ctx, core.Connection{
		Name: "自动解锁测试机", Host: "203.0.113.220", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	})
	if err != nil {
		t.Fatal(err)
	}
	deskCloud, err := mewosync.NewMewoCloudProvider(cloud.srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	deskCloud.SetSession(mewosync.AuthSession{
		AccessToken: "acc-desk-prep", RefreshToken: "ref-desk-prep", DeviceID: "dev-desk-prep",
		User: mewosync.AccountUser{ID: userID, Email: email},
	})
	deskEng := mewosync.NewEngine(deskStore, deskVault, mewosync.SyncConfig{
		Backend: mewosync.BackendMewoCloud, DeviceID: "dev-desk-prep",
		MewoCloud: mewosync.MewoCloudConfig{Endpoint: cloud.srv.URL, UserID: userID, UserEmail: email},
	}, deskCloud)
	if _, err := deskEng.Initialize(ctx, desktopMewoCloudWrappingKey(password, userID)); err != nil {
		t.Fatal(err)
	}
	if _, err := deskEng.SyncWithSnapshot(ctx, ""); err != nil {
		t.Fatal(err)
	}

	ctrl := newTestController(t)
	q := attachAsyncUIQueue(ctrl)
	ctrl.SyncState.AuthEndpoint = cloud.srv.URL
	ctrl.OpenMewoCloudAuthSheet(false)
	q.drainUntil(t, 3*time.Second, func() bool { return !ctrl.SyncState.AuthConfigLoading }, "auth config")
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password
	ctrl.SubmitMewoCloudAuthAsync()
	q.drainUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.SignedIn && !ctrl.SyncState.Busy }, "login")

	// Initial sync pulls deskConn.
	ctrl.SyncNowAsync()
	q.drainUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && len(ctrl.Connections) == 1 }, "initial sync")
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.syncRefreshCancel == nil }, "follow-up refresh")

	// 1. Delete cached DEK secret & set KeyUnlocked=false, then CreateSyncSnapshotAsync auto-unlocks via prepareSyncKey.
	if err := ctrl.Store.DeleteSecret(ctx, "mewossh.sync.dek", core.SecretSyncKeyMaterial); err != nil {
		t.Fatalf("DeleteSecret cached DEK: %v", err)
	}
	ctrl.SyncState.KeyUnlocked = false
	ctrl.Toast = nil
	ctrl.CreateSyncSnapshotAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.KeyUnlocked && ctrl.Toast != nil && strings.Contains(ctrl.Toast.Text, "已创建云端快照")
	}, "CreateSyncSnapshotAsync auto-unlocks sync key")
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.syncRefreshCancel == nil }, "refresh after snapshot")

	// 2. Generate a conflict, run SyncNowAsync + its follow-up RefreshSyncStatusAsync, and verify conflict StatusText is NOT wiped!
	localConn := ctrl.Connections[0]
	localConn.Name = "本地改动"
	if _, err := ctrl.Store.SaveConnection(ctx, localConn); err != nil {
		t.Fatal(err)
	}
	deskConn.Name = "远端改动"
	if _, err := deskStore.SaveConnection(ctx, deskConn); err != nil {
		t.Fatal(err)
	}
	if _, err := deskEng.SyncWithSnapshot(ctx, ""); err != nil {
		t.Fatal(err)
	}

	ctrl.SyncNowAsync()
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && len(ctrl.SyncState.Conflicts) == 1
	}, "SyncNowAsync surfaces conflict")
	// Drain the follow-up RefreshSyncStatusAsync triggered by SyncNowAsync's conflict branch.
	q.drainUntil(t, 5*time.Second, func() bool {
		return ctrl.syncRefreshCancel == nil
	}, "follow-up RefreshSyncStatusAsync finishes after conflict")
	if !ctrl.SyncState.StatusIsError || !strings.Contains(ctrl.SyncState.StatusText, "待合并 1 项") {
		t.Fatalf("follow-up RefreshSyncStatusAsync wiped conflict StatusText: isErr=%v status=%q",
			ctrl.SyncState.StatusIsError, ctrl.SyncState.StatusText)
	}

	// 3. Wipe cached DEK again & set KeyUnlocked=false, then ResolveSyncConflictAsync auto-unlocks via prepareSyncKey.
	if err := ctrl.Store.DeleteSecret(ctx, "mewossh.sync.dek", core.SecretSyncKeyMaterial); err != nil {
		t.Fatalf("DeleteSecret cached DEK 2: %v", err)
	}
	ctrl.SyncState.KeyUnlocked = false
	conflictID := ctrl.SyncState.Conflicts[0].ID
	ctrl.Toast = nil
	ctrl.ResolveSyncConflictAsync(conflictID, mewosync.ResolveUseRemote)
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.SyncState.Busy && ctrl.SyncState.KeyUnlocked && len(ctrl.SyncState.Conflicts) == 0
	}, "ResolveSyncConflictAsync auto-unlocks sync key and resolves conflict")
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已处理同步冲突") {
		t.Fatalf("ResolveSyncConflictAsync toast mismatch: %+v", ctrl.Toast)
	}

	// 4. Verify applyPreparedSyncKeyResult separates prepErr from opErr cleanly.
	ctrl.SyncState.KeyInitialized = false
	ctrl.SyncState.KeyUnlocked = false
	ctrl.applyPreparedSyncKeyResult(syncKeyPrepResult{ran: true, inited: true, unlocked: true, err: nil}, context.DeadlineExceeded)
	if !ctrl.SyncState.KeyInitialized || !ctrl.SyncState.KeyUnlocked {
		t.Fatalf("prep OK + non-key op error should still reflect unlocked key: init=%v unlock=%v",
			ctrl.SyncState.KeyInitialized, ctrl.SyncState.KeyUnlocked)
	}
	ctrl.applyPreparedSyncKeyResult(syncKeyPrepResult{ran: true, inited: true, unlocked: true, err: nil}, mewosync.ErrSyncKeyLocked)
	if !ctrl.SyncState.KeyInitialized || ctrl.SyncState.KeyUnlocked {
		t.Fatalf("op returning ErrSyncKeyLocked must force KeyUnlocked=false: init=%v unlock=%v",
			ctrl.SyncState.KeyInitialized, ctrl.SyncState.KeyUnlocked)
	}
}
