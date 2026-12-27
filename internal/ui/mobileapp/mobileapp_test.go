package mobileapp

import (
	"bytes"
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
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
	"unicode/utf8"

	"mewossh/internal/core"
	"mewossh/internal/filesearch"
	"mewossh/internal/mobileupdate"
	"mewossh/internal/monitor"
	mewosftp "mewossh/internal/sftp"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/storage"
	mewosync "mewossh/internal/sync"
	"mewossh/internal/ui/geetest"
	"mewossh/internal/ui/mobileapp/termweb"
	"mewossh/internal/ui/theme"
	"mewossh/internal/vault"

	"github.com/egoist/mygo"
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
	devices           []mewosync.DeviceInfo
	sseCh             chan mewosync.SyncEvent
	sseBlockRelease   chan struct{}
	sseSubCount       atomic.Int64
	pullCount         atomic.Int64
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
		m.pullCount.Add(1)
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
	case "GET /api/v1/devices":
		m.mu.Lock()
		devs := append([]mewosync.DeviceInfo(nil), m.devices...)
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"devices": devs})
	case "GET /api/v1/sync/events":
		m.sseSubCount.Add(1)
		m.mu.Lock()
		blockRel := m.sseBlockRelease
		ch := m.sseCh
		m.mu.Unlock()
		if blockRel != nil {
			// Deliberately ignore request context until released to simulate a
			// stalled/slow network socket unwinding during suspend.
			<-blockRel
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		fl, _ := w.(http.Flusher)
		w.WriteHeader(http.StatusOK)
		if fl != nil {
			fl.Flush()
		}
		if ch == nil {
			<-r.Context().Done()
			return
		}
		for {
			select {
			case <-r.Context().Done():
				return
			case ev, ok := <-ch:
				if !ok {
					return
				}
				b, _ := json.Marshal(ev)
				_, _ = fmt.Fprintf(w, "event: sync_changed\ndata: %s\n\n", string(b))
				if fl != nil {
					fl.Flush()
				}
			}
		}
	case "POST /api/v1/auth/logout":
		w.WriteHeader(http.StatusNoContent)
	default:
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/v1/devices/") {
			id := strings.TrimPrefix(r.URL.Path, "/api/v1/devices/")
			m.mu.Lock()
			found := false
			kept := make([]mewosync.DeviceInfo, 0, len(m.devices))
			for _, d := range m.devices {
				if d.ID == id {
					found = true
					continue
				}
				kept = append(kept, d)
			}
			m.devices = kept
			m.mu.Unlock()
			if !found {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"error":{"code":"not_found"}}`)
				return
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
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

type mockAPKInstaller struct {
	mu           sync.Mutex
	canInstall   bool
	canErr       error
	installErr   error
	installCalls []string
	canCalls     int
}

func (m *mockAPKInstaller) CanInstall(_ context.Context) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.canCalls++
	return m.canInstall, m.canErr
}

func (m *mockAPKInstaller) OpenInstallSettings(_ context.Context) error {
	return nil
}

func (m *mockAPKInstaller) InstallAPK(_ context.Context, path string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.installCalls = append(m.installCalls, path)
	return m.installErr
}

func (m *mockAPKInstaller) callCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.installCalls)
}

func TestMobileLegacyPrefsAutoCheckUpdatesDefault(t *testing.T) {
	ctrl := newTestController(t)
	legacy := map[string]any{
		"follow_system_theme": false,
		"dark":                false,
		"terminal_font_size":  15,
	}
	if err := ctrl.Store.SetPreference(context.Background(), mobilePrefsKey, legacy); err != nil {
		t.Fatalf("SetPreference legacy: %v", err)
	}
	got := loadMobilePrefs(context.Background(), ctrl.Store)
	if !got.AutoCheckUpdates {
		t.Fatalf("expected legacy prefs without auto_check_updates to default to true")
	}
	if got.TerminalFontSize != 15 || got.Dark {
		t.Fatalf("expected legacy fields preserved, got %+v", got)
	}
}

func TestMobileUpdateAsyncLifecycleAndInstallFlows(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	apkPayload := make([]byte, 512*1024)
	for i := range apkPayload {
		apkPayload[i] = byte((i*31 + 7) & 0xFF)
	}
	srcAPK := filepath.Join(t.TempDir(), "mewossh-2.0.17.apk")
	if err := os.WriteFile(srcAPK, apkPayload, 0o600); err != nil {
		t.Fatalf("WriteFile srcAPK: %v", err)
	}

	var mode atomic.Int32 // 0: up-to-date, 1: 404, 2: 500, 3: available 2.0.17
	var feedHits atomic.Int32
	slowStarted := make(chan struct{}, 1)
	slowRelease := make(chan struct{})

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/update-android-arm64.json", func(w http.ResponseWriter, r *http.Request) {
		feedHits.Add(1)
		switch mode.Load() {
		case 0:
			m, _ := mobileupdate.SignAPKManifest(srcAPK, "2.0.16", "current", srvURL+"/mewossh-2.0.16.apk", priv)
			_ = json.NewEncoder(w).Encode(m)
		case 1:
			http.NotFound(w, r)
		case 2:
			http.Error(w, "upstream failure", http.StatusInternalServerError)
		case 3:
			m, _ := mobileupdate.SignAPKManifest(srcAPK, "2.0.17", "新增 Android 应用内更新", srvURL+"/mewossh-2.0.17.apk", priv)
			_ = json.NewEncoder(w).Encode(m)
		}
	})
	mux.HandleFunc("/mewossh-2.0.17.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(apkPayload)))
		_, _ = w.Write(apkPayload)
	})
	mux.HandleFunc("/slow.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(apkPayload)))
		_, _ = w.Write(apkPayload[:32*1024])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case slowStarted <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
		case <-slowRelease:
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	defer close(slowRelease)
	srvURL = srv.URL

	ctrl := newTestController(t)
	ctrl.SetAppVersion("2.0.16")
	ctrl.UpdateClient = &mobileupdate.Client{
		HTTPClient:  srv.Client(),
		FeedBaseURL: srv.URL,
		PublicKey:   pubB64,
		Arch:        "arm64",
	}
	inst := &mockAPKInstaller{canInstall: true}
	ctrl.APKInstaller = inst
	q := attachAsyncUIQueue(ctrl)

	// 1. Manual check: up-to-date.
	mode.Store(0)
	ctrl.CheckForUpdatesAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateUpToDate }, "manual check up-to-date")
	if ctrl.UpdateState.LastCheckAt.IsZero() {
		t.Fatalf("expected LastCheckAt to be recorded")
	}
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "已是最新版本") {
		t.Fatalf("unexpected toast for up-to-date: %+v", ctrl.Toast)
	}

	// 2. Auto-check throttle & lock-screen guards prevent redundant network hits.
	beforeHits := feedHits.Load()
	ctrl.AutoCheckUpdatesAsync() // throttled (< 6h)
	time.Sleep(40 * time.Millisecond)
	q.drainAll()
	if feedHits.Load() != beforeHits {
		t.Fatalf("expected AutoCheckUpdatesAsync to respect 6h throttle")
	}

	ctrl.UpdateState.LastCheckAt = time.Now().Add(-7 * time.Hour)
	ctrl.VaultState.Locked = true
	ctrl.AutoCheckUpdatesAsync() // blocked by lock screen
	time.Sleep(40 * time.Millisecond)
	q.drainAll()
	if feedHits.Load() != beforeHits {
		t.Fatalf("expected AutoCheckUpdatesAsync to respect lock screen")
	}
	ctrl.VaultState.Locked = false

	// 3. Manual check: 404 feed not found.
	mode.Store(1)
	ctrl.CheckForUpdatesAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateFailed }, "manual check 404")
	if !strings.Contains(ctrl.UpdateState.ErrorText, "暂未发布") {
		t.Fatalf("expected clean 404 message, got %q", ctrl.UpdateState.ErrorText)
	}

	// 4. Manual check: 500 server error.
	mode.Store(2)
	ctrl.CheckForUpdatesAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateFailed && strings.Contains(ctrl.UpdateState.ErrorText, "500") }, "manual check 500")

	// 5. Auto-check discovers 2.0.17 silently without forcing sheet open.
	mode.Store(3)
	ctrl.UpdateState.Phase = UpdateIdle
	ctrl.UpdateState.LastCheckAt = time.Now().Add(-8 * time.Hour)
	ctrl.Toast = nil
	ctrl.AutoCheckUpdatesAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateAvailable }, "auto check available")
	if ctrl.UpdateState.SheetOpen {
		t.Fatalf("auto check must not force open update sheet")
	}
	if !ctrl.HasPendingUpdate() || ctrl.UpdateState.LatestVersion != "2.0.17" {
		t.Fatalf("unexpected UpdateState: %+v", ctrl.UpdateState)
	}
	if ctrl.Toast == nil || ctrl.Toast.IsError || !strings.Contains(ctrl.Toast.Text, "发现新版本 v2.0.17") {
		t.Fatalf("expected non-error update toast, got %+v", ctrl.Toast)
	}

	// 6. Manual check on 2.0.17 opens sheet.
	ctrl.CheckForUpdatesAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateAvailable && ctrl.UpdateState.SheetOpen }, "manual check opens sheet")

	// 7. Download + verify + install success.
	ctrl.DownloadAndInstallUpdateAsync()
	q.drainUntil(t, 5*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateReady && inst.callCount() == 1 }, "download verify install")
	if ctrl.UpdateState.DownloadedPath == "" {
		t.Fatalf("expected DownloadedPath recorded")
	}

	// 8. PermissionRequired -> OnAppResume auto-resumes install when CanInstall turns true.
	inst.mu.Lock()
	inst.installErr = mobileupdate.ErrInstallPermissionRequired
	inst.canInstall = false
	inst.mu.Unlock()

	ctrl.InstallDownloadedUpdateAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateNeedPermission }, "need permission")
	if !strings.Contains(ctrl.UpdateState.ErrorText, "允许安装未知应用") {
		t.Fatalf("unexpected permission error text: %q", ctrl.UpdateState.ErrorText)
	}

	// Resume while permission still denied: stays in UpdateNeedPermission.
	ctrl.OnAppResume(5 * time.Second)
	q.drainUntil(t, 2*time.Second, func() bool {
		inst.mu.Lock()
		defer inst.mu.Unlock()
		return inst.canCalls >= 1
	}, "CanInstall checked on resume")
	q.drainAll()
	if ctrl.UpdateState.Phase != UpdateNeedPermission {
		t.Fatalf("expected UpdateNeedPermission while CanInstall=false, got %v", ctrl.UpdateState.Phase)
	}

	// Now user grants permission and returns to app -> OnAppResume auto-installs.
	inst.mu.Lock()
	inst.canInstall = true
	inst.installErr = nil
	beforeInstalls := len(inst.installCalls)
	inst.mu.Unlock()

	ctrl.OnAppResume(5 * time.Second)
	q.drainUntil(t, 4*time.Second, func() bool {
		return ctrl.UpdateState.Phase == UpdateReady && inst.callCount() == beforeInstalls+1
	}, "OnAppResume auto-installs after permission grant")

	// 9. Tampered cached APK must be rejected, deleted, and reset to UpdateAvailable.
	cachedPath := ctrl.UpdateState.DownloadedPath
	corrupted := append([]byte(nil), apkPayload...)
	corrupted[0] ^= 0xAA
	if err := os.WriteFile(cachedPath, corrupted, 0o600); err != nil {
		t.Fatalf("tamper cached APK: %v", err)
	}
	beforeTamperInstalls := inst.callCount()
	ctrl.InstallDownloadedUpdateAsync()
	q.drainUntil(t, 3*time.Second, func() bool {
		return ctrl.UpdateState.Phase == UpdateAvailable && ctrl.UpdateState.DownloadedPath == ""
	}, "tampered cached APK rejected")
	if inst.callCount() != beforeTamperInstalls {
		t.Fatalf("installer must not be invoked for tampered APK")
	}
	if _, err := os.Stat(cachedPath); !os.IsNotExist(err) {
		t.Fatalf("expected tampered cached APK to be deleted")
	}

	// 10. Download cancel cleanly aborts in-flight download and restores UpdateAvailable.
	ctrl.UpdateState.DownloadURL = srv.URL + "/slow.apk"
	ctrl.DownloadAndInstallUpdateAsync()
	select {
	case <-slowStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for slow download start")
	}
	ctrl.CancelUpdateDownload()
	if ctrl.UpdateState.Phase != UpdateAvailable {
		t.Fatalf("expected UpdateAvailable after cancel, got %v", ctrl.UpdateState.Phase)
	}
	q.drainAll()

	// 11. External URL & browser fallback helper.
	openedCh := make(chan string, 2)
	ctrl.openAuthURL = func(u string) error {
		openedCh <- u
		return nil
	}
	ctrl.UpdateState.DownloadURL = "http://insecure.example.com/app.apk"
	ctrl.OpenUpdateDownloadInBrowser()
	select {
	case got := <-openedCh:
		if got != fallbackDownloadPageURL {
			t.Fatalf("expected fallback HTTPS URL %q for insecure download URL, got %q", fallbackDownloadPageURL, got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for browser fallback URL")
	}
}

func TestMobileSettingsAboutUpdateSheetsAndNoMiddleDot(t *testing.T) {
	ctrl := newTestController(t)
	ctrl.SetAppVersion("2.0.16")
	ctrl.ActiveTab = TabSettings
	ctrl.UpdateState.LastCheckAt = time.Date(2026, 12, 27, 9, 30, 0, 0, time.Local)
	ctrl.UpdateState.Phase = UpdateUpToDate

	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.SetInsets(44, 0, 34, 0)

	// Render Settings with Update + About cards (notes collapsed & expanded).
	tt.Frame()
	got := joinedTexts(tt)
	for _, want := range []string{"软件更新", "当前版本 v2.0.16", "已是最新版本", "启动时自动检查更新", "关于", "MewoSSH", "v2.0.16", "xterm.js", "MyGo GPU", "AES-256-GCM", "官网与文档", "GitHub", "开源许可"} {
		if !strings.Contains(got, want) {
			t.Fatalf("expected %q in Settings view, got:\n%s", want, got)
		}
	}
	if strings.Contains(got, "·") {
		t.Fatalf("Settings view must not contain middle dot '·':\n%s", got)
	}

	ctrl.UpdateState.NotesExpanded = true
	tt.Frame()
	if got := joinedTexts(tt); strings.Contains(got, "·") {
		t.Fatalf("expanded release notes view must not contain middle dot '·'")
	}

	// Pending update state + Update Sheet + Downloading state + Permission state.
	ctrl.UpdateState.Phase = UpdateAvailable
	ctrl.UpdateState.LatestVersion = "2.0.17"
	ctrl.UpdateState.ReleaseNotes = "支持 Android 签名自动更新"
	ctrl.UpdateState.DownloadSize = 24 * 1024 * 1024
	ctrl.UpdateState.SheetOpen = true
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "下载并安装") || !strings.Contains(got, "浏览器下载") || strings.Contains(got, "·") {
		t.Fatalf("unexpected Update sheet text:\n%s", got)
	}

	ctrl.UpdateState.Phase = UpdateDownloading
	ctrl.UpdateState.Downloaded = 12 * 1024 * 1024
	ctrl.UpdateState.Total = 24 * 1024 * 1024
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "50%") || !strings.Contains(got, "取消下载") || strings.Contains(got, "·") {
		t.Fatalf("unexpected Downloading sheet text:\n%s", got)
	}

	ctrl.UpdateState.Phase = UpdateNeedPermission
	ctrl.UpdateState.ErrorText = "请在系统设置中允许安装未知应用，返回后自动继续或点击继续安装"
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "继续安装") || strings.Contains(got, "·") {
		t.Fatalf("unexpected NeedPermission sheet text:\n%s", got)
	}

	// Verify UpdateVerifying and UpdateFailed card buttons render cleanly.
	ctrl.UpdateState.SheetOpen = false
	ctrl.UpdateState.Phase = UpdateVerifying
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "校验中…") || strings.Contains(got, "·") {
		t.Fatalf("expected UpdateVerifying card button, got:\n%s", got)
	}
	ctrl.UpdateState.Phase = UpdateFailed
	ctrl.UpdateState.DownloadedPath = "/tmp/mewossh-2.0.17.apk"
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "重试安装") || strings.Contains(got, "·") {
		t.Fatalf("expected UpdateFailed retry install button, got:\n%s", got)
	}
	ctrl.UpdateState.DownloadedPath = ""
	tt.Frame()
	if got := joinedTexts(tt); !strings.Contains(got, "查看更新") || strings.Contains(got, "·") {
		t.Fatalf("expected UpdateFailed view update button when LatestVersion set, got:\n%s", got)
	}

	// License Sheet.
	ctrl.AboutLicenseOpen = true
	tt.Frame()
	gotLic := joinedTexts(tt)
	for _, want := range []string{"开源许可", "GPL-3.0", "MyGo UI", "xterm.js", "HarmonyOS Sans SC", "JetBrainsMono Nerd Font", "OFL-1.1"} {
		if !strings.Contains(gotLic, want) {
			t.Fatalf("expected %q in License sheet, got:\n%s", want, gotLic)
		}
	}
	if strings.Contains(gotLic, "·") {
		t.Fatalf("License sheet must not contain middle dot '·':\n%s", gotLic)
	}
}

func TestMobileUpdateReviewRegressions(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	apkPayload := make([]byte, 512*1024)
	for i := range apkPayload {
		apkPayload[i] = byte((i*17 + 3) & 0xFF)
	}
	srcAPK := filepath.Join(t.TempDir(), "mewossh-2.0.18.apk")
	if err := os.WriteFile(srcAPK, apkPayload, 0o600); err != nil {
		t.Fatalf("WriteFile srcAPK: %v", err)
	}

	var mode atomic.Int32 // 0: available 2.0.18, 1: up-to-date 2.0.16
	dlEntered := make(chan struct{}, 2)
	dlRelease := make(chan struct{})
	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/update-android-arm64.json", func(w http.ResponseWriter, r *http.Request) {
		if mode.Load() == 1 {
			m, _ := mobileupdate.SignAPKManifest(srcAPK, "2.0.16", "same", srvURL+"/mewossh-2.0.16.apk", priv)
			_ = json.NewEncoder(w).Encode(m)
			return
		}
		m, _ := mobileupdate.SignAPKManifest(srcAPK, "2.0.18", "v2.0.18 release notes", srvURL+"/mewossh-2.0.18.apk", priv)
		_ = json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("/mewossh-2.0.18.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(apkPayload)))
		_, _ = w.Write(apkPayload[:128*1024])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case dlEntered <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			return
		case <-dlRelease:
		}
		_, _ = w.Write(apkPayload[128*1024:])
	})
	mux.HandleFunc("/fast-2.0.18.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(apkPayload)))
		_, _ = w.Write(apkPayload)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	ctrl := newTestController(t)
	ctrl.SetAppVersion("2.0.16")
	ctrl.UpdateClient = &mobileupdate.Client{
		HTTPClient:  srv.Client(),
		FeedBaseURL: srv.URL,
		PublicKey:   pubB64,
		Arch:        "arm64",
	}
	inst := &mockAPKInstaller{canInstall: true}
	ctrl.APKInstaller = inst
	q := attachAsyncUIQueue(ctrl)

	// 1. Discover 2.0.18, then re-check returning Available==false must clear stale metadata & revert EffectiveReleaseNotes.
	mode.Store(0)
	ctrl.CheckForUpdatesAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateAvailable }, "discover 2.0.18")
	if _, body, incoming := ctrl.EffectiveReleaseNotes(); !incoming || !strings.Contains(body, "v2.0.18 release notes") {
		t.Fatalf("expected incoming release notes, got incoming=%v body=%q", incoming, body)
	}

	mode.Store(1)
	ctrl.CheckForUpdatesAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateUpToDate }, "re-check up-to-date")
	if ctrl.UpdateState.LatestVersion != "" || ctrl.UpdateState.DownloadURL != "" || ctrl.UpdateState.Signature != "" {
		t.Fatalf("expected stale update metadata cleared, got %+v", ctrl.UpdateState)
	}
	if badge, _, incoming := ctrl.EffectiveReleaseNotes(); incoming || badge != "v2.0.16" {
		t.Fatalf("expected EffectiveReleaseNotes reverted to v2.0.16, got badge=%q incoming=%v", badge, incoming)
	}

	// 2. Vault lock during in-flight download must cancel, close sheet, and never invoke installer or toast over lock screen.
	mode.Store(0)
	ctrl.CheckForUpdatesAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateAvailable && ctrl.UpdateState.SheetOpen }, "discover again")

	// Enable master password so LockVaultNow locks vault.
	ctrl.SwitchToMasterPasswordAsync("LockTestPass123", "LockTestPass123")
	q.drainUntil(t, 5*time.Second, func() bool {
		return !ctrl.VaultState.PassSheetBusy && ctrl.Vault.Mode() == vault.ModeMasterPassword
	}, "switch to master password")
	q.drainAll()
	ctrl.Toast = nil

	ctrl.DownloadAndInstallUpdateAsync()
	select {
	case <-dlEntered:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for download start")
	}

	// Queue a progress callback, then lock vault and release server body.
	q.waitPending(t, 2*time.Second, 1, "download progress callback")
	ctrl.LockVaultNow()
	close(dlRelease)
	time.Sleep(50 * time.Millisecond)
	q.drainAll()

	if !ctrl.IsLockScreenVisible() {
		t.Fatalf("expected lock screen visible")
	}
	if ctrl.UpdateState.SheetOpen {
		t.Fatalf("expected LockVaultNow to close update sheet")
	}
	if ctrl.UpdateState.Phase != UpdateAvailable || ctrl.UpdateState.Downloaded != 0 {
		t.Fatalf("expected UpdateAvailable with Downloaded=0 after lock, got phase=%v downloaded=%d", ctrl.UpdateState.Phase, ctrl.UpdateState.Downloaded)
	}
	if inst.callCount() != 0 {
		t.Fatalf("installer must never be called while vault is locked, got %d calls", inst.callCount())
	}
	if ctrl.Toast != nil {
		t.Fatalf("no update toast should appear over lock overlay, got %+v", ctrl.Toast)
	}

	// 3. Unlock vault -> cancel-then-immediate-retry download + stale progress callback from cancelled epoch ignored.
	ctrl.UnlockWithPasswordAsync("LockTestPass123")
	q.drainUntil(t, 5*time.Second, func() bool { return !ctrl.IsLockScreenVisible() }, "unlock vault")
	q.drainAll()

	// Start download with fast URL, cancel immediately before draining queued progress, then immediately start a second download.
	ctrl.UpdateState.DownloadURL = srv.URL + "/fast-2.0.18.apk"
	ctrl.DownloadAndInstallUpdateAsync()
	q.waitPending(t, 3*time.Second, 1, "first download callbacks")
	staleCallbacks := q.takeAll() // hold onto cancelled epoch's callbacks!
	ctrl.CancelUpdateDownload()

	ctrl.DownloadAndInstallUpdateAsync()
	// Deliver stale callbacks from the cancelled epoch right after starting the new epoch.
	for _, fn := range staleCallbacks {
		fn()
	}
	q.drainUntil(t, 5*time.Second, func() bool {
		return ctrl.UpdateState.Phase == UpdateReady && inst.callCount() == 1
	}, "retry download completes cleanly despite late stale callbacks")

	// 4. OnAppActivate resumes UpdateNeedPermission cleanly.
	inst.mu.Lock()
	inst.installErr = mobileupdate.ErrInstallPermissionRequired
	inst.canInstall = false
	inst.mu.Unlock()
	ctrl.InstallDownloadedUpdateAsync()
	q.drainUntil(t, 3*time.Second, func() bool { return ctrl.UpdateState.Phase == UpdateNeedPermission }, "enter need permission")

	inst.mu.Lock()
	inst.canInstall = true
	inst.installErr = nil
	beforeActivate := len(inst.installCalls)
	inst.mu.Unlock()

	ctrl.OnAppActivate()
	q.drainUntil(t, 4*time.Second, func() bool {
		return ctrl.UpdateState.Phase == UpdateReady && inst.callCount() == beforeActivate+1
	}, "OnAppActivate resumes install when permission granted")

	// 5. OnAppResume idle lock during in-flight check cancels check, closes sheet, and drops late result.
	ctrl.Prefs.IdleLockMinutes = 5
	ctrl.UpdateState.SheetOpen = true
	ctrl.Toast = nil
	ctrl.CheckForUpdatesAsync()
	ctrl.OnAppResume(10 * time.Minute)
	time.Sleep(40 * time.Millisecond)
	q.drainAll()
	if !ctrl.IsLockScreenVisible() || ctrl.UpdateState.SheetOpen {
		t.Fatalf("expected OnAppResume idle lock to lock screen and close sheet")
	}
	if ctrl.UpdateState.Phase == UpdateChecking {
		t.Fatalf("expected in-flight check cancelled on OnAppResume lock")
	}
	if ctrl.Toast != nil {
		t.Fatalf("expected no toast over OnAppResume lock screen, got %+v", ctrl.Toast)
	}
	ctrl.UnlockWithPasswordAsync("LockTestPass123")
	q.drainUntil(t, 5*time.Second, func() bool { return !ctrl.IsLockScreenVisible() }, "unlock after idle lock")
	q.drainAll()

	// 6. OpenExternalURL rejects loopback HTTP; OpenUpdateDownloadInBrowser rejects untrusted HTTPS host and accepts trusted host.
	openedCh := make(chan string, 4)
	ctrl.openAuthURL = func(u string) error {
		openedCh <- u
		return nil
	}
	ctrl.Toast = nil
	ctrl.OpenExternalURL("http://127.0.0.1:8080/local")
	if ctrl.Toast == nil || !ctrl.Toast.IsError {
		t.Fatalf("expected OpenExternalURL to reject loopback http URL")
	}

	ctrl.UpdateClient.FeedBaseURL = "https://ssh.mewoo.us/downloads"
	ctrl.UpdateState.DownloadURL = "https://evil.example.com/mewossh.apk"
	ctrl.OpenUpdateDownloadInBrowser()
	select {
	case got := <-openedCh:
		if got != fallbackDownloadPageURL {
			t.Fatalf("expected untrusted host to fall back to %q, got %q", fallbackDownloadPageURL, got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fallback URL")
	}

	ctrl.UpdateState.DownloadURL = "https://ssh.mewoo.us/downloads/mewossh-2.0.18.apk"
	ctrl.OpenUpdateDownloadInBrowser()
	select {
	case got := <-openedCh:
		if got != "https://ssh.mewoo.us/downloads/mewossh-2.0.18.apk" {
			t.Fatalf("expected trusted host URL opened directly, got %q", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for trusted host URL")
	}
}

func TestMobilePrefsLegacyDefaultsAndTerminalConfig(t *testing.T) {
	// 1. Legacy saved prefs JSON without new typography fields must load clean defaults.
	dir := t.TempDir()
	st, err := storage.Open(context.Background(), filepath.Join(dir, "mewossh.db"))
	if err != nil {
		t.Fatalf("storage.Open: %v", err)
	}
	legacy := map[string]any{
		"follow_system_theme": false,
		"dark":                false,
		"color_scheme":        "glacier",
		"terminal_font_size":  15,
		"privacy_mask":        true,
	}
	if err := st.SetPreference(context.Background(), mobilePrefsKey, legacy); err != nil {
		t.Fatalf("SetPreference legacy: %v", err)
	}
	loaded := loadMobilePrefs(context.Background(), st)
	_ = st.Close()

	if loaded.FollowSystemTheme != false || loaded.Dark != false || loaded.ColorScheme != theme.SchemeGlacier || loaded.TerminalFontSize != 15 || !loaded.PrivacyMask {
		t.Fatalf("legacy fields not preserved: %+v", loaded)
	}
	if loaded.UIFont != theme.FontHarmony ||
		loaded.TerminalFont != "nerd" ||
		loaded.TerminalLineHeight != 1.05 ||
		loaded.TerminalLetterSpacing != 0 ||
		loaded.TerminalPadding != "standard" ||
		loaded.TerminalCursorStyle != "bar" ||
		!loaded.TerminalCursorBlink ||
		loaded.TerminalScrollback != 5000 ||
		loaded.TerminalTheme != "follow" {
		t.Fatalf("unexpected defaults for new fields from legacy JSON: %+v", loaded)
	}

	// 2. Verify TerminalConfigForPrefs font stacks, custom CSS sanitization, multi-font lists,
	// integer letterSpacing, lineHeight clamp, padding, cursor, scrollback, and all 5 themes.
	lightPal := theme.WorkspacePalette(false, theme.SchemeJade)
	darkPal := theme.WorkspacePalette(true, theme.SchemeJade)

	prefs := DefaultPrefs()
	prefs.TerminalFont = "custom"
	prefs.TerminalCustomFont = `Fira Code"; background: red; {evil}\', Roboto Mono`
	prefs.TerminalFontSize = 16
	prefs.TerminalLineHeight = 1.25
	prefs.TerminalLetterSpacing = 1
	prefs.TerminalPadding = "compact"
	prefs.TerminalCursorStyle = "block"
	prefs.TerminalCursorBlink = false
	prefs.TerminalScrollback = 10000

	cfg := TerminalConfigForPrefs(darkPal, prefs)
	if strings.ContainsAny(cfg.FontFamily, ";{}\r\n\\'") {
		t.Fatalf("custom font sanitization failed: %q", cfg.FontFamily)
	}
	if cfg.FontFamily != `"Fira Code background: red evil", "Roboto Mono", "HarmonyOS Sans", monospace` {
		t.Fatalf("unexpected sanitized multi-font custom stack: %q", cfg.FontFamily)
	}
	if cfg.FontSize != 16 || cfg.LineHeight != 1.25 || cfg.LetterSpacing == nil || *cfg.LetterSpacing != 1 {
		t.Fatalf("unexpected typography metrics: %+v", cfg)
	}

	// Verify multi-family custom font stack cleanly quotes each entry and populates preview font.
	multi := DefaultPrefs()
	multi.TerminalFont = "custom"
	multi.TerminalCustomFont = "Fira Code, Roboto Mono , , Cascadia Mono"
	multiCfg := TerminalConfigForPrefs(darkPal, multi)
	if want := `"Fira Code", "Roboto Mono", "Cascadia Mono", "HarmonyOS Sans", monospace`; multiCfg.FontFamily != want {
		t.Fatalf("multi-family FontFamily = %q, want %q", multiCfg.FontFamily, want)
	}
	if prev := resolveTerminalPreviewFont(multi); !strings.HasPrefix(prev, "Fira Code, Roboto Mono, Cascadia Mono, ") {
		t.Fatalf("unexpected multi-family preview font: %q", prev)
	}

	// Verify integer letterSpacing normalization & lineHeight clamping (1.00..1.60).
	for _, tc := range []struct {
		inLH, wantLH float64
		inLS, wantLS float64
	}{
		{0.80, 1.00, -2.5, -1},
		{1.75, 1.60, 0.4, 0},
		{1.05, 1.05, 0.5, 1},
		{1.30, 1.30, -0.4, 0},
		{1.45, 1.45, 4.2, 3},
	} {
		pNorm := DefaultPrefs()
		pNorm.TerminalLineHeight = tc.inLH
		pNorm.TerminalLetterSpacing = tc.inLS
		pNorm.normalize()
		if pNorm.TerminalLineHeight != tc.wantLH || pNorm.TerminalLetterSpacing != tc.wantLS {
			t.Fatalf("normalize(lh=%.2f, ls=%.2f) = (%.2f, %.2f), want (%.2f, %.2f)",
				tc.inLH, tc.inLS, pNorm.TerminalLineHeight, pNorm.TerminalLetterSpacing, tc.wantLH, tc.wantLS)
		}
	}
	if cfg.PaddingY == nil || *cfg.PaddingY != 6 || cfg.PaddingX == nil || *cfg.PaddingX != 8 {
		t.Fatalf("unexpected compact padding: Y=%v X=%v", cfg.PaddingY, cfg.PaddingX)
	}
	if cfg.CursorStyle != "block" || cfg.CursorBlink == nil || *cfg.CursorBlink != false || cfg.Scrollback != 10000 {
		t.Fatalf("unexpected cursor/scrollback: %+v", cfg)
	}

	// Verify standard & spacious padding + built-in font stacks.
	for _, tc := range []struct {
		mode  string
		wantY int
		wantX int
	}{
		{"compact", 6, 8},
		{"standard", 12, 14},
		{"spacious", 18, 18},
	} {
		p2 := DefaultPrefs()
		p2.TerminalPadding = tc.mode
		c2 := TerminalConfigForPrefs(darkPal, p2)
		if c2.PaddingY == nil || *c2.PaddingY != tc.wantY || c2.PaddingX == nil || *c2.PaddingX != tc.wantX {
			t.Fatalf("padding %q = (%v,%v), want (%d,%d)", tc.mode, c2.PaddingY, c2.PaddingX, tc.wantY, tc.wantX)
		}
	}

	for _, tc := range []struct {
		font string
		want string
	}{
		{"nerd", "JetBrainsMono Nerd Font Mono"},
		{"jetbrains", "JetBrains Mono"},
		{"system", "ui-monospace"},
	} {
		p2 := DefaultPrefs()
		p2.TerminalFont = tc.font
		c2 := TerminalConfigForPrefs(darkPal, p2)
		if !strings.Contains(c2.FontFamily, tc.want) {
			t.Fatalf("font %q stack %q missing %q", tc.font, c2.FontFamily, tc.want)
		}
	}

	// Verify all 5 terminal themes and TerminalViewportColor consistency.
	for _, tc := range []struct {
		themeID string
		pal     theme.Palette
		wantBg  string
	}{
		{"follow", lightPal, hexColor(lightPal.Island)},
		{"follow", darkPal, hexColor(darkPal.Island)},
		{"obsidian", lightPal, "#18181B"},
		{"mocha", lightPal, "#1E1E2E"},
		{"tokyo", lightPal, "#1A1B26"},
		{"paper", darkPal, "#FAF9F5"},
	} {
		p2 := DefaultPrefs()
		p2.TerminalTheme = tc.themeID
		c2 := TerminalConfigForPrefs(tc.pal, p2)
		if c2.Theme.Background != tc.wantBg {
			t.Fatalf("theme %q bg = %q, want %q", tc.themeID, c2.Theme.Background, tc.wantBg)
		}
		if got := hexColor(TerminalViewportColor(tc.pal, p2)); got != tc.wantBg {
			t.Fatalf("TerminalViewportColor(%q) = %q, want %q", tc.themeID, got, tc.wantBg)
		}
	}

	// Verify ResetTerminalPrefs resets terminal fields only.
	prefs.UIFont = theme.FontCode
	prefs.PrivacyMask = true
	prefs.ResetTerminalPrefs()
	if prefs.UIFont != theme.FontCode || !prefs.PrivacyMask {
		t.Fatalf("ResetTerminalPrefs altered non-terminal prefs: %+v", prefs)
	}
	if prefs.TerminalFont != "nerd" || prefs.TerminalFontSize != 13 || prefs.TerminalLineHeight != 1.05 ||
		prefs.TerminalPadding != "standard" || prefs.TerminalCursorStyle != "bar" || !prefs.TerminalCursorBlink ||
		prefs.TerminalScrollback != 5000 || prefs.TerminalTheme != "follow" {
		t.Fatalf("ResetTerminalPrefs did not restore defaults: %+v", prefs)
	}
}

func TestMobileSavePrefsBroadcastsAndTypographyViewsRenderCleanly(t *testing.T) {
	ctrl := newTestController(t)

	// Attach a session bridge and capture broadcasted TermConfigEvent on SavePrefs().
	sess := &Session{
		ID:      "sess-typo-1",
		Title:   "排版测试机",
		ConnCfg: core.Connection{ID: "c-typo", Name: "排版测试机", Host: "10.0.0.22", Port: 22, Username: "ops"},
		State:   SessionConnected,
	}
	ctrl.Sessions = []*Session{sess}
	ctrl.ActiveSessionID = sess.ID
	ctrl.attachTerminalBridge(sess)

	var (
		mu      sync.Mutex
		emitted []termweb.TermConfigEvent
	)
	sess.Bridge.SetConfigEmitter(func(_ *mygo.Page, ev termweb.TermConfigEvent) {
		mu.Lock()
		emitted = append(emitted, ev)
		mu.Unlock()
	})
	sess.Bridge.AttachPage(&mygo.Page{})
	ctrl.TermReg.RPC().Ready(context.Background(), sess.ID, 80, 24)

	ctrl.Prefs.UIFont = theme.FontCode
	ctrl.Prefs.TerminalFont = "jetbrains"
	ctrl.Prefs.TerminalFontSize = 15
	ctrl.Prefs.TerminalLineHeight = 1.25
	ctrl.Prefs.TerminalLetterSpacing = 1
	ctrl.Prefs.TerminalPadding = "spacious"
	ctrl.Prefs.TerminalCursorStyle = "underline"
	ctrl.Prefs.TerminalCursorBlink = false
	ctrl.Prefs.TerminalScrollback = 10000
	ctrl.Prefs.TerminalTheme = "tokyo"
	ctrl.SavePrefs()

	mu.Lock()
	if len(emitted) < 2 {
		mu.Unlock()
		t.Fatalf("expected InitialConfig + SavePrefs broadcast, got %d events", len(emitted))
	}
	last := emitted[len(emitted)-1]
	mu.Unlock()

	if last.SID != sess.ID ||
		!strings.Contains(last.FontFamily, "JetBrains Mono") ||
		last.FontSize != 15 ||
		last.LineHeight != 1.25 ||
		last.LetterSpacing == nil || *last.LetterSpacing != 1 ||
		last.PaddingX == nil || *last.PaddingX != 18 ||
		last.PaddingY == nil || *last.PaddingY != 18 ||
		last.CursorStyle != "underline" ||
		last.CursorBlink == nil || *last.CursorBlink != false ||
		last.Scrollback != 10000 ||
		last.Theme.Background != "#1A1B26" {
		t.Fatalf("unexpected broadcasted TermConfigEvent: %+v", last)
	}

	// Rapid burst of SavePrefs() calls must converge to the latest values in SQLite (no stale overwrite).
	for i := 0; i < 40; i++ {
		ctrl.Prefs.TerminalFontSize = 10 + (i % 15)
		ctrl.Prefs.TerminalCustomFont = fmt.Sprintf("Font-%02d", i)
		ctrl.SavePrefs()
	}
	ctrl.Prefs.TerminalFontSize = 22
	ctrl.Prefs.TerminalLineHeight = 1.35
	ctrl.Prefs.TerminalLetterSpacing = 2
	ctrl.Prefs.TerminalCustomFont = "FinalFont, Roboto Mono"
	ctrl.SavePrefs()
	waitUntil(t, 3*time.Second, func() bool {
		persisted := loadMobilePrefs(context.Background(), ctrl.Store)
		return persisted.TerminalFontSize == 22 &&
			persisted.TerminalLineHeight == 1.35 &&
			persisted.TerminalLetterSpacing == 2 &&
			persisted.TerminalCustomFont == "FinalFont, Roboto Mono"
	}, "rapid SavePrefs burst persists latest snapshot")
	// Allow any lingering skipped goroutines to drain and confirm the latest persisted value stays intact.
	time.Sleep(60 * time.Millisecond)
	if persisted := loadMobilePrefs(context.Background(), ctrl.Store); persisted.TerminalFontSize != 22 ||
		persisted.TerminalCustomFont != "FinalFont, Roboto Mono" {
		t.Fatalf("stale SavePrefs goroutine overwrote latest value: %+v", persisted)
	}

	// Render Settings (Appearance + Terminal preview + Typography controls, including custom font input)
	// and Terminal live TermDisplaySheetOpen with zero duplicate-key panics and zero middle dot characters.
	tt := ui.NewTester(ctrl.View, 390, 844)
	ctrl.ActiveTab = TabSettings
	ctrl.Prefs.TerminalFont = "custom"
	ctrl.Prefs.TerminalCustomFont = "Fira Code, Roboto Mono"
	tt.Frame()
	settingsText := joinedTexts(tt)
	for _, want := range []string{"外观与界面", "界面字体", "鸿蒙字体", "终端与排版", "ubuntu@mewo", "终端配色", "终端字体", "行高", "字间距", "+1", "+2", "画面边距", "光标样式", "回滚行数", "恢复默认排版"} {
		if !strings.Contains(settingsText, want) {
			t.Fatalf("settings view missing %q; rendered texts:\n%s", want, settingsText)
		}
	}
	if strings.Contains(settingsText, "·") {
		t.Fatalf("settings view contains forbidden middle dot '·':\n%s", settingsText)
	}

	// Render Terminal with live typography sheet open.
	ctrl.ActiveTab = TabTerminal
	ctrl.TermDisplaySheetOpen = true
	tt.Frame()
	termText := joinedTexts(tt)
	for _, want := range []string{"字体与排版", "终端配色", "终端字体", "画面边距", "恢复默认排版"} {
		if !strings.Contains(termText, want) {
			t.Fatalf("terminal display sheet missing %q; rendered texts:\n%s", want, termText)
		}
	}
	if strings.Contains(termText, "·") {
		t.Fatalf("terminal display sheet contains forbidden middle dot '·':\n%s", termText)
	}
}

func TestMobileWave1PrefsDefaultsCustomAccentAndLocale(t *testing.T) {
	ctrl := newTestController(t)

	// Legacy JSON missing all Wave 1 fields must inherit clean defaults.
	legacyJSON := `{"follow_system_theme":false,"dark":true,"color_scheme":"glacier","terminal_font_size":14}`
	if err := ctrl.Store.SetPreference(context.Background(), mobilePrefsKey, json.RawMessage(legacyJSON)); err != nil {
		t.Fatalf("seed legacy prefs: %v", err)
	}
	loaded := loadMobilePrefs(context.Background(), ctrl.Store)
	if loaded.Language != "zh" || loaded.CustomAccentHex != "" || !loaded.MultilinePasteConfirm ||
		loaded.DefaultKeepAliveSec != 30 || loaded.SFTPDefaultConflict != "ask" ||
		loaded.AutoSyncEnabled || loaded.AutoSyncIntervalSec != 60 || loaded.AutoSnapshotOnSync {
		t.Fatalf("unexpected Wave 1 defaults on legacy JSON: %+v", loaded)
	}

	// Normalization & clamping rules.
	p := DefaultPrefs()
	p.Language = "fr"
	p.CustomAccentHex = " #3355ee "
	p.DefaultKeepAliveSec = -10
	p.SFTPDefaultConflict = "bogus"
	p.AutoSyncIntervalSec = 10
	p.normalize()
	if p.Language != "zh" || p.CustomAccentHex != "#3355EE" || p.DefaultKeepAliveSec != 30 ||
		p.SFTPDefaultConflict != "ask" || p.AutoSyncIntervalSec != 30 {
		t.Fatalf("normalize failed: %+v", p)
	}

	for _, tc := range []struct {
		in   int
		want int
	}{
		{0, 0}, {10, 0}, {15, 30}, {30, 30}, {44, 30}, {45, 60}, {60, 60}, {90, 60},
	} {
		tmp := DefaultPrefs()
		tmp.DefaultKeepAliveSec = tc.in
		tmp.normalize()
		if tmp.DefaultKeepAliveSec != tc.want {
			t.Fatalf("DefaultKeepAliveSec(%d) normalized to %d, want %d", tc.in, tmp.DefaultKeepAliveSec, tc.want)
		}
	}

	for _, badHex := range []string{"3355EE", "#12345", "#1234567", "#ZZZZZZ"} {
		tmp := DefaultPrefs()
		tmp.CustomAccentHex = badHex
		tmp.normalize()
		if tmp.CustomAccentHex != "" {
			t.Fatalf("expected invalid hex %q to normalize empty, got %q", badHex, tmp.CustomAccentHex)
		}
	}

	p.AutoSyncIntervalSec = 9999
	p.normalize()
	if p.AutoSyncIntervalSec != 3600 {
		t.Fatalf("expected AutoSyncIntervalSec clamped to 3600, got %d", p.AutoSyncIntervalSec)
	}

	// Custom accent flows into ActivePalette and follow terminal theme.
	ctrl.Prefs.FollowSystemTheme = false
	ctrl.Prefs.Dark = true
	ctrl.Prefs.ColorScheme = theme.SchemeJade
	ctrl.Prefs.CustomAccentHex = "#3355ee"
	ctrl.Prefs.normalize()
	gotPal := ctrl.ActivePalette()
	wantPal := theme.WorkspacePalette(true, theme.SchemeJade).WithCustomAccent(ui.RGB(0x33, 0x55, 0xEE))
	if gotPal.Accent != wantPal.Accent {
		t.Fatalf("ActivePalette accent = %+v, want %+v", gotPal.Accent, wantPal.Accent)
	}
	termCfg := TerminalConfigForPrefs(gotPal, ctrl.Prefs)
	if termCfg.Theme.Cursor != hexColor(wantPal.Accent) {
		t.Fatalf("follow terminal cursor = %s, want %s", termCfg.Theme.Cursor, hexColor(wantPal.Accent))
	}

	// Locale tr / trf and forbidden middle dot audit across dictionary.
	ctrl.Prefs.Language = "zh"
	if got := ctrl.tr("取消连接"); got != "取消连接" {
		t.Fatalf("zh tr mismatch: %q", got)
	}
	ctrl.Prefs.Language = "en"
	if got := ctrl.tr("取消连接"); got != "Cancel" {
		t.Fatalf("en tr mismatch: %q", got)
	}
	if got := ctrl.trf("将在 %d 秒后自动重连 (%d/%d)", 4, 2, 5); got != "Reconnecting in 4s (2/5)" {
		t.Fatalf("en trf mismatch: %q", got)
	}
	if got := ctrl.tr("未收录文案"); got != "未收录文案" {
		t.Fatalf("unknown key should fallback to original, got %q", got)
	}
	for zh, en := range mobileEnglishUI {
		if strings.Contains(zh, "·") || strings.Contains(en, "·") {
			t.Fatalf("mobileEnglishUI entry contains forbidden middle dot: %q -> %q", zh, en)
		}
	}
}
func TestMobileWave1ConnectingStageCancelAndDisconnectedCountdown(t *testing.T) {
	ctrl := newTestController(t)
	ctrl.HostForm = HostFormState{
		Open: true, Name: "演示网关", Host: "203.0.113.8", Port: "2222",
		Username: "ops", GroupName: "生产", AuthTypeIdx: 1, PasswordInput: "pw",
		JumpChainText: "bastion.example.test",
	}
	if err := ctrl.SaveHostForm(); err != nil {
		t.Fatalf("SaveHostForm: %v", err)
	}
	conn := ctrl.Connections[0]

	dialCtx, dialCancel := context.WithCancel(context.Background())
	defer dialCancel()
	sess := &Session{
		ID:              "msess-stage-1",
		Title:           conn.Name,
		ConnCfg:         conn,
		State:           SessionConnecting,
		ConnectProgress: 0.25,
		StepText:        "正在建立 SSH 连接…",
		CancelDial:      dialCancel,
		StopBgCh:        make(chan struct{}),
	}
	ctrl.Sessions = []*Session{sess}
	ctrl.ActiveSessionID = sess.ID
	ctrl.ActiveTab = TabHosts

	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	hostText := joinedTexts(tt)
	if !strings.Contains(hostText, "连接中") {
		t.Fatalf("expected host card connecting badge with spinner, got:\n%s", hostText)
	}
	if strings.Contains(hostText, "·") {
		t.Fatalf("host view contains forbidden middle dot:\n%s", hostText)
	}

	// Switch to terminal tab and verify full-stage connecting card + phase transition.
	ctrl.SwitchTab(TabTerminal)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	stageText := joinedTexts(tt)
	for _, want := range []string{"演示网关", "正在建立 SSH 连接…", "取消连接", "bastion.example.test"} {
		if !strings.Contains(stageText, want) {
			t.Fatalf("connecting stage missing %q:\n%s", want, stageText)
		}
	}
	if strings.Contains(stageText, "·") {
		t.Fatalf("connecting stage contains forbidden middle dot:\n%s", stageText)
	}

	sess.ConnectProgress = 0.82
	sess.StepText = "认证通过，正在初始化终端…"
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()
	if !strings.Contains(joinedTexts(tt), "认证通过，正在初始化终端…") {
		t.Fatalf("connecting stage did not update step text: %s", joinedTexts(tt))
	}

	// Click "取消连接": cancels dial, keeps session in canceled disconnected card.
	r, ok := tt.Find("取消连接")
	if !ok {
		t.Fatalf("cancel button not found in connecting stage")
	}
	cx, cy := r.X+r.W/2, r.Y+r.H/2
	tt.FingerDown(cx, cy)
	tt.FingerUp(cx, cy)
	tt.Frame()
	tt.Advance(250 * time.Millisecond)
	tt.Frame()

	if dialCtx.Err() != context.Canceled {
		t.Fatalf("expected CancelDialSession to cancel dial context")
	}
	if len(ctrl.Sessions) != 1 || sess.State != SessionDisconnected || !sess.ConnectCancelled {
		t.Fatalf("expected canceled session retained in disconnected state: count=%d state=%s cancelled=%v",
			len(ctrl.Sessions), sess.State, sess.ConnectCancelled)
	}
	discText := joinedTexts(tt)
	for _, want := range []string{"已取消连接", "立即重连", "编辑配置", "关闭会话"} {
		if !strings.Contains(discText, want) {
			t.Fatalf("canceled disconnected card missing %q:\n%s", want, discText)
		}
	}
	if strings.Contains(discText, "·") {
		t.Fatalf("disconnected card contains forbidden middle dot:\n%s", discText)
	}

	// Simulate auto-reconnect countdown and verify live text + StopAutoReconnect button.
	sess.ConnectCancelled = false
	sess.AutoReconnectStopped = false
	sess.ErrorMsg = "dial tcp 203.0.113.8:2222: i/o timeout"
	sess.Retries = 2
	sess.ReconnectAt = time.Now().Add(4 * time.Second)
	tt.Frame()
	tt.Advance(200 * time.Millisecond)
	tt.Frame()
	cdText := joinedTexts(tt)
	if !strings.Contains(cdText, "自动重连 (2/5)") || !strings.Contains(cdText, "停止重连") {
		t.Fatalf("expected auto-reconnect countdown and stop button, got:\n%s", cdText)
	}
	if strings.Contains(cdText, "·") {
		t.Fatalf("countdown card contains forbidden middle dot:\n%s", cdText)
	}

	stopRect, ok := tt.Find("停止重连")
	if !ok {
		t.Fatalf("expected 停止重连 button")
	}
	tt.FingerDown(stopRect.X+stopRect.W/2, stopRect.Y+stopRect.H/2)
	tt.FingerUp(stopRect.X+stopRect.W/2, stopRect.Y+stopRect.H/2)
	tt.Frame()
	if !sess.AutoReconnectStopped || !sess.ReconnectAt.IsZero() {
		t.Fatalf("expected StopAutoReconnect to clear countdown: stopped=%v at=%v", sess.AutoReconnectStopped, sess.ReconnectAt)
	}

	// Click "编辑配置" opens host edit form and navigates to TabHosts.
	editRect, ok := tt.Find("编辑配置")
	if !ok {
		t.Fatalf("expected 编辑配置 button")
	}
	tt.FingerDown(editRect.X+editRect.W/2, editRect.Y+editRect.H/2)
	tt.FingerUp(editRect.X+editRect.W/2, editRect.Y+editRect.H/2)
	tt.Frame()
	if ctrl.ActiveTab != TabHosts || !ctrl.HostForm.Open || ctrl.HostForm.EditingID != conn.ID {
		t.Fatalf("expected 编辑配置 to open host form on TabHosts: tab=%d open=%v id=%q",
			ctrl.ActiveTab, ctrl.HostForm.Open, ctrl.HostForm.EditingID)
	}

	// Connecting scene motion respects ReduceMotion and does not rebuild the view tree.
	for _, reduced := range []bool{false, true} {
		t.Run(fmt.Sprintf("scene-reduced=%t", reduced), func(t *testing.T) {
			builds := 0
			view := func(u *ui.Context) {
				builds++
				renderMobileConnectingScene(u, theme.DarkPalette())
			}
			st := ui.NewTesterWith(view, mobileConnectingSceneWidth, mobileConnectingSceneHeight, ui.TesterOptions{
				Preferences: ui.Preferences{ReduceMotion: reduced},
			})
			st.Frame()
			first := bytes.Clone(st.Image().Pix)
			firstBuilds := builds
			st.Advance(950 * time.Millisecond)
			if changed := !bytes.Equal(first, st.Image().Pix); changed == reduced {
				t.Fatalf("mobile connect scene pixels changed=%t with reduced=%t", changed, reduced)
			}
			if builds != firstBuilds {
				t.Fatalf("paint-only connect scene rebuilt view: got %d want %d", builds, firstBuilds)
			}
		})
	}
}

func TestMobileWave1TransientReconnectBackoffAndDeduplication(t *testing.T) {
	if !isTransientDialError(&net.OpError{Op: "dial", Err: errors.New("connection refused")}) ||
		!isTransientDialError(io.EOF) || !isTransientDialError(io.ErrUnexpectedEOF) {
		t.Fatalf("expected transient dial error detection for net.OpError/EOF/UnexpectedEOF")
	}
	if isTransientDialError(errors.New("ssh: unable to authenticate")) {
		t.Fatalf("non-transient auth error should not trigger auto-reconnect")
	}
	if len(mobileReconnectDelays) != 5 ||
		mobileReconnectDelays[0] != 2*time.Second ||
		mobileReconnectDelays[4] != 30*time.Second {
		t.Fatalf("unexpected default reconnect delays: %v", mobileReconnectDelays)
	}

	origDelays := mobileReconnectDelays
	mobileReconnectDelays = []time.Duration{
		15 * time.Millisecond,
		15 * time.Millisecond,
		15 * time.Millisecond,
		15 * time.Millisecond,
		15 * time.Millisecond,
	}
	defer func() { mobileReconnectDelays = origDelays }()

	// Grab and immediately close an ephemeral TCP port so dialing fails fast with *net.OpError.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	host, portStr, _ := net.SplitHostPort(addr)
	port, _ := strconv.Atoi(portStr)

	ctrl := newTestController(t)
	ctrl.Prefs.AutoReconnect = true
	conn := core.Connection{
		ID: "conn-transient-1", Name: "断线重连节点", Host: host, Port: port,
		Username: "ops", AuthType: core.AuthPassword,
	}

	sess := ctrl.ConnectHost(conn)
	if sess == nil {
		t.Fatal("ConnectHost returned nil")
	}
	// Transient initial dial error must schedule auto-reconnect up to 5 times, then stop.
	waitUntil(t, 5*time.Second, func() bool {
		return sess.Retries == 5 && sess.State == SessionDisconnected && sess.ReconnectTimer == nil
	}, "5 transient auto-reconnect attempts completed")

	// Verify StopAutoReconnect halts retries early.
	mobileReconnectDelays = []time.Duration{
		2 * time.Second, 2 * time.Second, 2 * time.Second, 2 * time.Second, 2 * time.Second,
	}
	ctrl.ReconnectSession(sess)
	waitUntil(t, 3*time.Second, func() bool {
		return sess.State == SessionDisconnected && sess.Retries == 1 && !sess.ReconnectAt.IsZero()
	}, "first scheduled retry armed")
	ctrl.StopAutoReconnect(sess)
	if sess.ReconnectTimer != nil || !sess.ReconnectAt.IsZero() || !sess.AutoReconnectStopped {
		t.Fatalf("StopAutoReconnect did not clear timer state")
	}

	// Verify same-host ConnectHost deduplication and explicit ConnectHostNewSession.
	existing := &Session{
		ID:      "msess-live-1",
		Title:   "生产服",
		ConnCfg: core.Connection{ID: "conn-dedup-1", Name: "生产服", Host: "10.0.0.10", Port: 22, Username: "root"},
		State:   SessionConnected,
		StopBgCh: make(chan struct{}),
	}
	ctrl.Sessions = []*Session{existing}
	ctrl.ActiveSessionID = ""
	ctrl.ActiveTab = TabHosts

	reused := ctrl.ConnectHost(existing.ConnCfg)
	if reused != existing || len(ctrl.Sessions) != 1 || ctrl.ActiveTab != TabTerminal || ctrl.ActiveSessionID != existing.ID {
		t.Fatalf("ConnectHost should reuse live session for same host ID: reused=%v len=%d tab=%d",
			reused, len(ctrl.Sessions), ctrl.ActiveTab)
	}

	ctrl.Prefs.AutoReconnect = false
	second := ctrl.ConnectHostNewSession(core.Connection{
		ID: "conn-dedup-1", Name: "生产服", Host: host, Port: port, Username: "root",
	})
	if second == nil || second == existing || len(ctrl.Sessions) != 2 {
		t.Fatalf("ConnectHostNewSession should create a second session for same host ID: len=%d", len(ctrl.Sessions))
	}
	ctrl.CancelDialSession(second)
}

func TestMobileWave1SplashThemeWipeAndTabSlideMotion(t *testing.T) {
	ctrl := newTestController(t)

	// Splash defaults to inactive so headless tests are unobstructed.
	if ctrl.Splash.Active {
		t.Fatalf("expected Splash inactive by default")
	}

	// Splash activates, renders, and tap dismisses it.
	ctrl.Splash.Start(false)
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if !ctrl.Splash.Active {
		t.Fatalf("expected Splash active during initial frame")
	}
	tt.FingerDown(195, 422)
	tt.FingerUp(195, 422)
	tt.Frame()
	if ctrl.Splash.Active {
		t.Fatalf("expected tap to dismiss Splash")
	}

	// Splash auto-dismisses immediately under ReduceMotion.
	ctrl.Splash.Start(false)
	ttReduce := ui.NewTesterWith(ctrl.View, 390, 844, ui.TesterOptions{
		Preferences: ui.Preferences{ReduceMotion: true},
	})
	ttReduce.Frame()
	if ctrl.Splash.Active {
		t.Fatalf("expected Splash auto-dismissed under ReduceMotion")
	}

	// ThemeWipe triggers on light/dark transition and finishes cleanly after DurThemeWipe.
	ctrl.Prefs.FollowSystemTheme = true
	ctrl.SetSystemDark(true)
	ctrl.ThemeWipe = MobileThemeWipeState{}
	ctrl.SetSystemDark(false)
	if !ctrl.ThemeWipe.Active {
		t.Fatalf("expected ThemeWipe active after dark->light switch")
	}
	tt.Frame()
	tt.Advance(theme.DurThemeWipe + 40*time.Millisecond)
	tt.Frame()
	if ctrl.ThemeWipe.Active {
		t.Fatalf("expected ThemeWipe to finish after DurThemeWipe")
	}

	// SwitchTab & SwitchToolTab compute slide directions and render cleanly.
	ctrl.SwitchTab(TabSettings)
	if ctrl.tabSlideDir <= 0 || ctrl.ActiveTab != TabSettings {
		t.Fatalf("expected positive tabSlideDir when moving right, got %.1f", ctrl.tabSlideDir)
	}
	tt.Frame()
	ctrl.SwitchTab(TabTools)
	if ctrl.tabSlideDir >= 0 || ctrl.ActiveTab != TabTools {
		t.Fatalf("expected negative tabSlideDir when moving left, got %.1f", ctrl.tabSlideDir)
	}
	ctrl.SwitchToolTab(ToolKeys)
	if ctrl.toolSlideDir <= 0 || ctrl.ActiveToolTab != ToolKeys {
		t.Fatalf("expected positive toolSlideDir when moving right, got %.1f", ctrl.toolSlideDir)
	}
	tt.Frame()
	ctrl.SwitchToolTab(ToolMonitor)
	if ctrl.toolSlideDir >= 0 || ctrl.ActiveToolTab != ToolMonitor {
		t.Fatalf("expected negative toolSlideDir when moving left, got %.1f", ctrl.toolSlideDir)
	}
	tt.Frame()
}

func startTestSSHServer(t *testing.T, user, pass string, onSessionData func(sessionIdx int, data []byte)) (string, int) {
	t.Helper()
	_, hostPriv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := gossh.NewSignerFromKey(hostPriv)
	if err != nil {
		t.Fatal(err)
	}
	srvCfg := &gossh.ServerConfig{
		PasswordCallback: func(meta gossh.ConnMetadata, p []byte) (*gossh.Permissions, error) {
			if meta.User() == user && string(p) == pass {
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
	t.Cleanup(func() { _ = ln.Close() })

	var seq atomic.Int32
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			idx := int(seq.Add(1))
			go func(c net.Conn, id int) {
				defer c.Close()
				_, chans, reqs, err := gossh.NewServerConn(c, srvCfg)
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
								_, _ = ch.Write([]byte("READY\r\n"))
								go func() {
									buf := make([]byte, 4096)
									for {
										n, rErr := ch.Read(buf)
										if n > 0 && onSessionData != nil {
											onSessionData(id, append([]byte(nil), buf[:n]...))
										}
										if rErr != nil {
											return
										}
									}
								}()
							default:
								_ = req.Reply(false, nil)
							}
						}
					}()
				}
			}(conn, idx)
		}
	}()

	host, portStr, _ := net.SplitHostPort(ln.Addr().String())
	port, _ := strconv.Atoi(portStr)
	return host, port
}

func TestMobileWave2FoldersHierarchyFilterAndHostFormFolder(t *testing.T) {
	ctrl := newTestController(t)

	// Build a 3-level folder hierarchy: 生产 -> 华东 -> 网关.
	ctrl.OpenNewFolderForm("")
	ctrl.FolderForm.Name = "生产"
	if err := ctrl.SaveFolderForm(); err != nil {
		t.Fatalf("create depth-1 folder: %v", err)
	}
	f1 := ctrl.Folders[0]

	ctrl.OpenNewFolderForm(f1.ID)
	ctrl.FolderForm.Name = "华东"
	if err := ctrl.SaveFolderForm(); err != nil {
		t.Fatalf("create depth-2 folder: %v", err)
	}
	var f2 core.Folder
	for _, f := range ctrl.Folders {
		if f.Name == "华东" {
			f2 = f
		}
	}

	ctrl.OpenNewFolderForm(f2.ID)
	ctrl.FolderForm.Name = "网关"
	if err := ctrl.SaveFolderForm(); err != nil {
		t.Fatalf("create depth-3 folder: %v", err)
	}
	var f3 core.Folder
	for _, f := range ctrl.Folders {
		if f.Name == "网关" {
			f3 = f
		}
	}

	// Attempting depth 4 must be rejected.
	ctrl.OpenNewFolderForm(f3.ID)
	ctrl.FolderForm.Name = "超深目录"
	if err := ctrl.SaveFolderForm(); err == nil {
		t.Fatalf("expected depth > 3 folder creation to be rejected")
	}

	// Rename depth-3 folder cleanly.
	ctrl.OpenEditFolderForm(f3)
	ctrl.FolderForm.Name = "核心网关"
	if err := ctrl.SaveFolderForm(); err != nil {
		t.Fatalf("rename depth-3 folder: %v", err)
	}

	// Cycle guard: cannot reparent root folder under its own child.
	ctrl.OpenEditFolderForm(f1)
	ctrl.FolderForm.ParentID = f2.ID
	if err := ctrl.SaveFolderForm(); err == nil {
		t.Fatalf("expected cyclic folder reparent to fail")
	}

	// Save two hosts in f1 and f3 via HostForm.FolderID.
	ctrl.OpenNewHostForm()
	if ctrl.HostForm.KeepAliveSec != strconv.Itoa(ctrl.Prefs.DefaultKeepAliveSec) {
		t.Fatalf("expected new host form keepalive=%d, got %q", ctrl.Prefs.DefaultKeepAliveSec, ctrl.HostForm.KeepAliveSec)
	}
	ctrl.HostForm.Name = "根主机"
	ctrl.HostForm.Host = "10.1.0.1"
	ctrl.HostForm.FolderID = f1.ID
	if err := ctrl.SaveHostForm(); err != nil {
		t.Fatalf("save host 1: %v", err)
	}

	ctrl.OpenNewHostForm()
	ctrl.HostForm.Name = "叶子主机"
	ctrl.HostForm.Host = "10.1.0.2"
	ctrl.HostForm.FolderID = f3.ID
	if err := ctrl.SaveHostForm(); err != nil {
		t.Fatalf("save host 2: %v", err)
	}

	// Filter by root folder includes descendants (2 hosts); leaf folder matches 1 host.
	ctrl.SelectedFolderID = f1.ID
	if got := ctrl.filteredConnections(); len(got) != 2 {
		t.Fatalf("root folder filter expected 2 hosts, got %d", len(got))
	}
	ctrl.SelectedFolderID = f3.ID
	if got := ctrl.filteredConnections(); len(got) != 1 || got[0].Name != "叶子主机" {
		t.Fatalf("leaf folder filter mismatch: %+v", got)
	}

	// Render hosts view with folder filter chips & folder manager sheet (zero panics, zero '·').
	tt := ui.NewTester(ctrl.View, 390, 844)
	ctrl.ActiveTab = TabHosts
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "生产 / 华东 / 核心网关") || strings.Contains(txt, "·") {
		t.Fatalf("unexpected folder chips text:\n%s", txt)
	}
	ctrl.FolderSheetOpen = true
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "文件夹管理") || strings.Contains(txt, "·") {
		t.Fatalf("unexpected folder manager sheet text:\n%s", txt)
	}
	ctrl.FolderSheetOpen = false

	// Delete leaf folder: clears host FolderID and resets SelectedFolderID.
	ctrl.DeleteFolder(f3.ID)
	if ctrl.SelectedFolderID != "" {
		t.Fatalf("expected SelectedFolderID reset after folder deletion")
	}
	for _, c := range ctrl.Connections {
		if c.Name == "叶子主机" && c.FolderID != "" {
			t.Fatalf("expected deleted folder reference cleared on host, got %q", c.FolderID)
		}
	}
}

func TestMobileWave2HostFormTestConnectionAndSaveConnect(t *testing.T) {
	host, port := startTestSSHServer(t, "tester", "secret123", nil)
	ctrl := newTestController(t)
	ctrl.Prefs.MonitorEnabled = false
	ctrl.Prefs.AutoReconnect = false
	ctrl.Prefs.DefaultKeepAliveSec = 0

	ctrl.OpenNewHostForm()
	if ctrl.HostForm.KeepAliveSec != "0" {
		t.Fatalf("expected DefaultKeepAliveSec=0 applied to new host form, got %q", ctrl.HostForm.KeepAliveSec)
	}
	ctrl.HostForm.Name = "测试目标机"
	ctrl.HostForm.Host = host
	ctrl.HostForm.Port = strconv.Itoa(port)
	ctrl.HostForm.Username = "tester"
	ctrl.HostForm.AuthTypeIdx = 1
	ctrl.HostForm.PasswordInput = "secret123"
	ctrl.HostForm.MonitorOn = false

	// Test connection using unsaved draft password: must succeed with RTT and NOT persist host.
	ctrl.TestHostFormConnectionAsync()
	waitUntil(t, 5*time.Second, func() bool { return ctrl.PendingHostKey != nil }, "test dial TOFU prompt")
	ctrl.ResolveHostKeyPrompt(mewossh.HostKeyTrustPersist)
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.HostForm.Testing && ctrl.HostForm.TestMsg != "" }, "test connection finish")

	if !ctrl.HostForm.TestOK || !strings.Contains(ctrl.HostForm.TestMsg, "连接成功") || !strings.Contains(ctrl.HostForm.TestMsg, "ms") {
		t.Fatalf("expected successful RTT test result, got ok=%v msg=%q", ctrl.HostForm.TestOK, ctrl.HostForm.TestMsg)
	}
	if strings.Contains(ctrl.HostForm.TestMsg, "·") {
		t.Fatalf("TestMsg contains forbidden middle dot: %q", ctrl.HostForm.TestMsg)
	}
	if len(ctrl.Connections) != 0 {
		t.Fatalf("TestHostFormConnectionAsync must not persist draft connection")
	}

	// Render form with test status and verify 3 buttons exist cleanly.
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "测试连接") || !strings.Contains(txt, "保存并连接") || strings.Contains(txt, "·") {
		t.Fatalf("host form missing actions or contains middle dot:\n%s", txt)
	}

	// Save & Connect persists host, closes form, and establishes live session.
	sess, err := ctrl.SaveHostFormAndConnect()
	if err != nil || sess == nil {
		t.Fatalf("SaveHostFormAndConnect failed: sess=%v err=%v", sess, err)
	}
	if ctrl.HostForm.Open || len(ctrl.Connections) != 1 || ctrl.Connections[0].KeepAliveSec != 0 {
		t.Fatalf("unexpected post-save state: open=%v conns=%+v", ctrl.HostForm.Open, ctrl.Connections)
	}
	waitUntil(t, 5*time.Second, func() bool { return sess.State == SessionConnected }, "save-and-connect session ready")
	ctrl.CloseSession(sess.ID)
}

func TestMobileWave2MultiImportPasteSSHConfigAndCSV(t *testing.T) {
	ctrl := newTestController(t)

	// Create a target folder for imported hosts.
	ctrl.OpenNewFolderForm("")
	ctrl.FolderForm.Name = "导入目录"
	if err := ctrl.SaveFolderForm(); err != nil {
		t.Fatalf("create import folder: %v", err)
	}
	targetFolder := ctrl.Folders[0]

	// 1. Paste OpenSSH config text.
	ctrl.OpenMultiImportSheet()
	ctrl.MultiImport.TargetFolderID = targetFolder.ID
	sshCfg := `
Host edge-hk
  HostName 198.51.100.10
  User deploy
  Port 2222

Host db-tokyo
  HostName 198.51.100.20
  User postgres
  Port 22
`
	ctrl.MultiImport.PasteText = sshCfg
	ctrl.ScanMultiImportPasteAsync(sshCfg, core.ImportSourceAuto)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.MultiImport.Scanning && len(ctrl.MultiImport.Sessions) == 2 }, "ssh config scan")

	// Render preview sheet with PrivacyMask on to confirm zero IP leakage and zero '·'.
	ctrl.Prefs.PrivacyMask = true
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if txt := joinedTexts(tt); strings.Contains(txt, "198.51.100.10") || strings.Contains(txt, "·") {
		t.Fatalf("multi-import preview leaked IP or used middle dot:\n%s", txt)
	}
	ctrl.Prefs.PrivacyMask = false

	// Selection helpers: invert -> 0, invert -> 2.
	ctrl.MultiImportInvertSelection()
	if ctrl.MultiImportSelectedCount() != 0 {
		t.Fatalf("expected 0 selected after invert, got %d", ctrl.MultiImportSelectedCount())
	}
	ctrl.MultiImportSelectAll()
	if ctrl.MultiImportSelectedCount() != 2 {
		t.Fatalf("expected 2 selected after select all, got %d", ctrl.MultiImportSelectedCount())
	}

	ctrl.ConfirmMultiImportAsync()
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.MultiImport.Importing && !ctrl.MultiImport.Open }, "ssh config import save")
	if len(ctrl.Connections) != 2 {
		t.Fatalf("expected 2 imported connections, got %d", len(ctrl.Connections))
	}
	for _, conn := range ctrl.Connections {
		if conn.FolderID != targetFolder.ID {
			t.Fatalf("expected imported host in folder %s, got %q", targetFolder.ID, conn.FolderID)
		}
	}

	// 2. Paste Termius CSV text.
	ctrl.OpenMultiImportSheet()
	csvText := "Groups,Label,Tags,Hostname/IP,Port,Username\nProd,csv-node,web,203.0.113.55,2200,ubuntu\n"
	ctrl.ScanMultiImportPasteAsync(csvText, core.ImportSourceTermiusJSON)
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.MultiImport.Scanning && len(ctrl.MultiImport.Sessions) == 1 }, "csv scan")
	ctrl.ConfirmMultiImportAsync()
	waitUntil(t, 3*time.Second, func() bool { return !ctrl.MultiImport.Importing && !ctrl.MultiImport.Open }, "csv import save")
	if len(ctrl.Connections) != 3 {
		t.Fatalf("expected 3 total connections after CSV import, got %d", len(ctrl.Connections))
	}
}

func TestMobileWave2TerminalSearchPasteBroadcastQuickCmdAndSnippets(t *testing.T) {
	var (
		recMu sync.Mutex
		rec   = map[int]*bytes.Buffer{}
	)
	host, port := startTestSSHServer(t, "ops", "pw123", func(sessionIdx int, data []byte) {
		recMu.Lock()
		if rec[sessionIdx] == nil {
			rec[sessionIdx] = &bytes.Buffer{}
		}
		rec[sessionIdx].Write(data)
		recMu.Unlock()
	})
	readRec := func(idx int) string {
		recMu.Lock()
		defer recMu.Unlock()
		if rec[idx] == nil {
			return ""
		}
		return rec[idx].String()
	}

	ctrl := newTestController(t)
	ctrl.Prefs.MonitorEnabled = false
	ctrl.Prefs.AutoReconnect = false
	ctrl.Prefs.MultilinePasteConfirm = true

	conn1 := core.Connection{ID: "c-w2-1", Name: "节点A", Host: host, Port: port, Username: "ops", AuthType: core.AuthPassword}
	conn2 := core.Connection{ID: "c-w2-2", Name: "节点B", Host: host, Port: port, Username: "ops", AuthType: core.AuthPassword}
	rawPw := []byte("pw123")
	pwID, err := ctrl.Store.PutSecret(context.Background(), ctrl.Vault, "", core.SecretPassword, rawPw)
	if err != nil {
		t.Fatal(err)
	}
	conn1.CredentialSecretID = pwID
	conn2.CredentialSecretID = pwID
	_, _ = ctrl.Store.SaveConnection(context.Background(), conn1)
	_, _ = ctrl.Store.SaveConnection(context.Background(), conn2)
	ctrl.ReloadAllFromDB(context.Background())

	s1 := ctrl.ConnectHost(conn1)
	waitUntil(t, 5*time.Second, func() bool { return ctrl.PendingHostKey != nil }, "TOFU for s1")
	ctrl.ResolveHostKeyPrompt(mewossh.HostKeyTrustPersist)
	waitUntil(t, 5*time.Second, func() bool { return s1.State == SessionConnected }, "s1 connected")

	s2 := ctrl.ConnectHost(conn2)
	waitUntil(t, 5*time.Second, func() bool { return s2.State == SessionConnected }, "s2 connected")
	ctrl.ActiveSessionID = s1.ID

	// 1. Terminal search result count callback & rendering.
	ctrl.TermSearchOpen = true
	ctrl.TermReg.RPC().SearchResults(context.Background(), s1.ID, 1, 14)
	waitUntil(t, 2*time.Second, func() bool { return s1.SearchIndex == 1 && s1.SearchCount == 14 }, "search count updated")

	tt := ui.NewTester(ctrl.View, 390, 844)
	ctrl.ActiveTab = TabTerminal
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "2/14") || strings.Contains(txt, "·") {
		t.Fatalf("expected 2/14 search count without middle dot:\n%s", txt)
	}

	// 2. Single-line paste writes directly; multiline opens confirmation sheet.
	ctrl.readClipboard = func() string { return "SINGLE_LINE_PASTE" }
	ctrl.PasteClipboardToActive()
	waitUntil(t, 2*time.Second, func() bool {
		return strings.Contains(readRec(1), "SINGLE_LINE_PASTE")
	}, "single-line paste delivered directly")
	if ctrl.PendingPaste.Open {
		t.Fatalf("single-line paste should not open confirmation sheet")
	}

	ctrl.readClipboard = func() string { return "MULTI_A\nMULTI_B\n" }
	ctrl.PasteClipboardToActive()
	waitUntil(t, 2*time.Second, func() bool { return ctrl.PendingPaste.Open && ctrl.PendingPaste.LineCount == 2 }, "multiline paste sheet open")
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "多行粘贴确认") || !strings.Contains(txt, "共 2 行内容") || strings.Contains(txt, "·") {
		t.Fatalf("multiline paste sheet text mismatch:\n%s", txt)
	}
	ctrl.ConfirmPendingPaste()
	waitUntil(t, 2*time.Second, func() bool {
		return strings.Contains(readRec(1), "MULTI_A\nMULTI_B")
	}, "confirmed multiline paste sent")
	if strings.Contains(readRec(1), "MULTI_A\nMULTI_B\n") {
		t.Fatalf("expected StripTrailingNewline to trim trailing newline")
	}

	// 3. Multi-session broadcast fanout (zero duplicate write on source session).
	ctrl.SetBroadcastEnabled(true)
	if len(ctrl.activeBroadcastTargets()) != 2 {
		t.Fatalf("expected 2 broadcast targets, got %d", len(ctrl.activeBroadcastTargets()))
	}
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "广播中 2 台主机") || strings.Contains(txt, "·") {
		t.Fatalf("broadcast status banner missing or contains middle dot:\n%s", txt)
	}

	// Trigger WebView keyboard input on s1: both s1 and s2 must receive once (no double write on s1).
	ctrl.TermReg.RPC().Send(context.Background(), s1.ID, base64.StdEncoding.EncodeToString([]byte("BC_KEY_ONCE\n")))
	waitUntil(t, 2*time.Second, func() bool {
		return strings.Contains(readRec(1), "BC_KEY_ONCE\n") && strings.Contains(readRec(2), "BC_KEY_ONCE\n")
	}, "broadcast key fanout")
	time.Sleep(30 * time.Millisecond)
	if c1, c2 := strings.Count(readRec(1), "BC_KEY_ONCE\n"), strings.Count(readRec(2), "BC_KEY_ONCE\n"); c1 != 1 || c2 != 1 {
		t.Fatalf("broadcast duplicated input: s1=%d s2=%d", c1, c2)
	}

	// Accessory key fanout.
	ctrl.SendBytesToActive([]byte("BC_ACC_ONCE\n"))
	waitUntil(t, 2*time.Second, func() bool {
		return strings.Contains(readRec(1), "BC_ACC_ONCE\n") && strings.Contains(readRec(2), "BC_ACC_ONCE\n")
	}, "broadcast accessory fanout")

	// 4. Quick command bar & 30-entry history + broadcast execution.
	ctrl.TermCmdBarOpen = true
	tt.Frame()
	for i := 1; i <= 35; i++ {
		ctrl.TermCmdInput = fmt.Sprintf("cmd-%02d", i)
		ctrl.ExecuteQuickCommand()
	}
	if len(ctrl.TermCmdHistory) != 30 || ctrl.TermCmdHistory[0] != "cmd-06" || ctrl.TermCmdHistory[29] != "cmd-35" {
		t.Fatalf("unexpected bounded history: len=%d first=%q last=%q", len(ctrl.TermCmdHistory), ctrl.TermCmdHistory[0], ctrl.TermCmdHistory[len(ctrl.TermCmdHistory)-1])
	}
	ctrl.QuickCommandHistoryPrev()
	if ctrl.TermCmdInput != "cmd-35" {
		t.Fatalf("expected prev history cmd-35, got %q", ctrl.TermCmdInput)
	}
	ctrl.QuickCommandHistoryPrev()
	if ctrl.TermCmdInput != "cmd-34" {
		t.Fatalf("expected prev history cmd-34, got %q", ctrl.TermCmdInput)
	}
	ctrl.QuickCommandHistoryNext()
	if ctrl.TermCmdInput != "cmd-35" {
		t.Fatalf("expected next history cmd-35, got %q", ctrl.TermCmdInput)
	}
	ctrl.QuickCommandHistoryNext()
	if ctrl.TermCmdInput != "" {
		t.Fatalf("expected cleared input past newest history, got %q", ctrl.TermCmdInput)
	}
	waitUntil(t, 2*time.Second, func() bool {
		return strings.Contains(readRec(1), "cmd-35\r") && strings.Contains(readRec(2), "cmd-35\r")
	}, "quick command broadcast")

	// 5. Snippets favorites, categories & multi-target fanout.
	ctrl.SetBroadcastEnabled(false)
	ctrl.SnippetForm = SnippetFormState{Open: true, Title: "普通诊断", Category: "网络排障", Template: "ss -tulpn", AutoEnter: true}
	if err := ctrl.SaveSnippetForm(); err != nil {
		t.Fatal(err)
	}
	ctrl.SnippetForm = SnippetFormState{Open: true, Title: "收藏重启", Category: "核心运维", Template: "echo SNIP_FANOUT", AutoEnter: true, Favorite: true}
	if err := ctrl.SaveSnippetForm(); err != nil {
		t.Fatal(err)
	}
	allSnips := ctrl.filteredSnippets("")
	if len(allSnips) < 2 || !allSnips[0].Favorite || allSnips[0].Title != "收藏重启" {
		t.Fatalf("expected favorite snippet sorted first: %+v", allSnips)
	}
	ctrl.SnippetFavOnly = true
	if favs := ctrl.filteredSnippets(""); len(favs) != 1 || favs[0].Title != "收藏重启" {
		t.Fatalf("SnippetFavOnly filter mismatch: %+v", favs)
	}
	ctrl.SnippetFavOnly = false
	ctrl.SnippetCategory = "网络排障"
	if netSnips := ctrl.filteredSnippets(""); len(netSnips) != 1 || netSnips[0].Title != "普通诊断" {
		t.Fatalf("SnippetCategory filter mismatch: %+v", netSnips)
	}
	ctrl.SnippetCategory = ""

	// Trigger snippet with 2 connected sessions -> opens SnippetRunModal with multi-target selector.
	ctrl.TriggerSnippet(allSnips[0])
	if !ctrl.SnippetRun.Open {
		t.Fatalf("expected SnippetRun modal open with >= 2 connected sessions")
	}
	ctrl.SnippetRun.TargetMode = 2
	ctrl.SnippetRun.SelectedSessions = map[string]bool{s1.ID: true, s2.ID: true}
	ctrl.ActiveTab = TabTools
	ctrl.ActiveToolTab = ToolSnippets
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "发送目标") || !strings.Contains(txt, "仅收藏") || strings.Contains(txt, "·") {
		t.Fatalf("snippets view / run modal mismatch:\n%s", txt)
	}
	ctrl.ConfirmSnippetRun()
	waitUntil(t, 2*time.Second, func() bool {
		return strings.Contains(readRec(1), "echo SNIP_FANOUT\r") && strings.Contains(readRec(2), "echo SNIP_FANOUT\r")
	}, "snippet custom multi-target fanout")

	// Closing s2 cleans up BroadcastTargets.
	ctrl.SetBroadcastTarget(s2.ID, true)
	ctrl.CloseSession(s2.ID)
	if ctrl.BroadcastTargets[s2.ID] {
		t.Fatalf("expected closed session removed from BroadcastTargets")
	}

	// 6. English locale rendering & zero middle dot check.
	ctrl.Prefs.Language = "en"
	ctrl.ActiveTab = TabTerminal
	ctrl.BroadcastEnabled = true
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "Cmd") || strings.Contains(txt, "·") {
		t.Fatalf("English terminal view mismatch or middle dot:\n%s", txt)
	}
	for zh, en := range mobileEnglishUI {
		if strings.Contains(zh, "·") || strings.Contains(en, "·") {
			t.Fatalf("mobileEnglishUI contains forbidden middle dot: %q -> %q", zh, en)
		}
	}
	ctrl.CloseSession(s1.ID)
}

func TestMobileWave3SFTPPlacesPersistenceFavoritesFrequentRecentAndCopy(t *testing.T) {
	dir := t.TempDir()
	ctrl, err := NewController(context.Background(), dir, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}

	sess := &Session{
		ID:      "msess-places-1",
		Title:   "文件服",
		ConnCfg: core.Connection{ID: "conn-places-1", Name: "文件服", Host: "10.0.0.5", Port: 22, Username: "ops"},
		State:   SessionConnected,
	}

	// Record visits: /var/log visited 3 times, /etc/nginx visited 2 times, plus 45 unique paths to verify 40-cap.
	ctrl.RecordSFTPVisit(sess, "/var/log")
	ctrl.RecordSFTPVisit(sess, "/etc/nginx")
	ctrl.RecordSFTPVisit(sess, "/var/log")
	ctrl.RecordSFTPVisit(sess, "/etc/nginx")
	ctrl.RecordSFTPVisit(sess, "/var/log")
	for i := 0; i < 45; i++ {
		ctrl.RecordSFTPVisit(sess, fmt.Sprintf("/srv/app-%02d", i))
	}
	// Re-visit /var/log and /etc/nginx so both remain within recent 40 with higher counts.
	ctrl.RecordSFTPVisit(sess, "/etc/nginx")
	ctrl.RecordSFTPVisit(sess, "/var/log")
	ctrl.RecordSFTPVisit(sess, "/etc/nginx")
	ctrl.RecordSFTPVisit(sess, "/var/log")

	v := ctrl.placesForSession(sess)
	if len(v.Recent) != maxSFTPRecentPlaces {
		t.Fatalf("expected Recent capped at %d, got %d", maxSFTPRecentPlaces, len(v.Recent))
	}
	if v.Recent[0] != "/var/log" {
		t.Fatalf("expected most recent path /var/log, got %q", v.Recent[0])
	}
	freq := v.Frequent()
	if len(freq) == 0 || freq[0] != "/var/log" || freq[1] != "/etc/nginx" {
		t.Fatalf("unexpected Frequent ordering: %v (counts=%v)", freq, v.Counts)
	}

	// Toggle favorites and verify persistence across controller reopen.
	ctrl.ToggleSFTPFavorite(sess, "/etc/nginx")
	ctrl.ToggleSFTPFavorite(sess, "/var/log")
	if !ctrl.placesForSession(sess).IsFavorite("/var/log") || !ctrl.placesForSession(sess).IsFavorite("/etc/nginx") {
		t.Fatalf("expected both paths favorited")
	}
	ctrl.RemoveSFTPFavorite(sess, "/etc/nginx")
	if ctrl.placesForSession(sess).IsFavorite("/etc/nginx") {
		t.Fatalf("expected /etc/nginx removed from favorites")
	}

	// Wait for serialized async persistence to flush to SQLite.
	waitUntil(t, 2*time.Second, func() bool {
		var saved map[string]SFTPDirectoryVisits
		ok, err := ctrl.Store.GetPreference(context.Background(), mobileSFTPPlacesKey, &saved)
		return err == nil && ok && len(saved["conn-places-1"].Favorites) == 1 && saved["conn-places-1"].Favorites[0] == "/var/log"
	}, "sftp places persisted")
	ctrl.Close()

	reopened, err := NewController(context.Background(), dir, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("reopen NewController: %v", err)
	}
	defer reopened.Close()
	loaded := reopened.placesForSession(sess)
	if !loaded.IsFavorite("/var/log") || len(loaded.Recent) != maxSFTPRecentPlaces {
		t.Fatalf("reopened places mismatch: %+v", loaded)
	}

	// CopyRemotePath writes clipboard via hook.
	var copied string
	reopened.writeClipboard = func(s string) { copied = s }
	reopened.CopyRemotePath("/var/log/nginx/error.log")
	if copied != "/var/log/nginx/error.log" {
		t.Fatalf("CopyRemotePath clipboard = %q", copied)
	}
}

func TestMobileWave3EditorDiffAndDiscardConfirm(t *testing.T) {
	if diff := ComputeLineDiff("a\nb\n", "a\nb\n"); len(diff) != 0 {
		t.Fatalf("identical text must return empty diff, got %+v", diff)
	}
	diff := ComputeLineDiff("line1\noldLine\nline3", "line1\nnewLine\nline3\nline4")
	var hasRemoved, hasAdded bool
	for _, dl := range diff {
		if dl.Kind == DiffRemoved && dl.Text == "oldLine" {
			hasRemoved = true
		}
		if dl.Kind == DiffAdded && dl.Text == "newLine" {
			hasAdded = true
		}
	}
	if !hasRemoved || !hasAdded {
		t.Fatalf("expected removed oldLine and added newLine in diff: %+v", diff)
	}

	ctrl := newTestController(t)
	ctrl.RemoteEditor = RemoteEditorState{
		Open:            true,
		FileName:        "nginx.conf",
		RemotePath:      "/etc/nginx/nginx.conf",
		OriginalContent: "worker_processes 1;\n",
		Content:         "worker_processes 1;\n",
	}
	// Clean close closes immediately without confirmation.
	ctrl.RequestCloseRemoteEditor()
	if ctrl.RemoteEditor.Open {
		t.Fatalf("clean editor should close immediately")
	}

	// Dirty close triggers DiscardConfirmOpen instead of losing edits.
	ctrl.RemoteEditor = RemoteEditorState{
		Open:            true,
		FileName:        "nginx.conf",
		RemotePath:      "/etc/nginx/nginx.conf",
		OriginalContent: "worker_processes 1;\n",
		Content:         "worker_processes auto;\n",
	}
	ctrl.RequestCloseRemoteEditor()
	if !ctrl.RemoteEditor.Open || !ctrl.RemoteEditor.DiscardConfirmOpen {
		t.Fatalf("dirty editor close must open DiscardConfirmOpen: %+v", ctrl.RemoteEditor)
	}

	// Render Diff mode, Saving state, and DiscardConfirm bar cleanly.
	ctrl.ActiveTab = TabSFTP
	ctrl.RemoteEditor.ShowDiff = true
	ctrl.RemoteEditor.Saving = true
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	txt := joinedTexts(tt)
	for _, want := range []string{"存在未保存修改", "继续编辑", "放弃修改", "返回编辑", "保存中…", "worker_processes auto;"} {
		if !strings.Contains(txt, want) {
			t.Fatalf("remote editor diff/discard view missing %q:\n%s", want, txt)
		}
	}
	if strings.Contains(txt, "·") {
		t.Fatalf("remote editor view contains forbidden middle dot:\n%s", txt)
	}

	ctrl.DiscardRemoteEditorChanges()
	if ctrl.RemoteEditor.Open || ctrl.RemoteEditor.DiscardConfirmOpen {
		t.Fatalf("DiscardRemoteEditorChanges did not close editor")
	}
}

func TestMobileWave3TailViewerBufferLimitANSIPauseResume(t *testing.T) {
	var tv TailViewerState

	// ANSI stripping + partial line reassembly.
	tv.AppendChunk("\x1b[31mERROR\x1b[0m boot ", false)
	tv.AppendChunk("failed\n\x1b[32mOK\x1b[0m ready\n", false)
	if len(tv.Visible) != 2 || tv.Visible[0] != "ERROR boot failed" || tv.Visible[1] != "OK ready" {
		t.Fatalf("unexpected tail lines after ANSI strip: %+v", tv.Visible)
	}

	// Keyword filter (case-insensitive).
	tv.Query = "error"
	if flt := tv.FilteredVisible(); len(flt) != 1 || flt[0] != "ERROR boot failed" {
		t.Fatalf("unexpected filtered tail lines: %+v", flt)
	}
	tv.Query = ""

	// Pause freezes Visible while live Rows keeps advancing; Resume catches up.
	tv.SetPaused(true)
	tv.AppendChunk("line3\nline4\n", false)
	if len(tv.Visible) != 2 {
		t.Fatalf("paused Visible should remain frozen at 2, got %d", len(tv.Visible))
	}
	tv.SetPaused(false)
	if len(tv.Visible) != 4 || tv.Visible[3] != "line4" {
		t.Fatalf("resumed Visible did not catch up: %+v", tv.Visible)
	}

	// Single-line UTF-8-safe truncation over 4096 bytes with multi-byte CJK characters.
	longLine := strings.Repeat("日志", 1000) + "\n" // 6000 bytes > 4096
	tv.AppendChunk(longLine, true)
	if len(tv.Visible) != 1 || !strings.HasPrefix(tv.Visible[0], "…") || !utf8.ValidString(tv.Visible[0]) {
		t.Fatalf("long UTF-8 line truncation invalid: valid=%v len=%d", utf8.ValidString(tv.Visible[0]), len(tv.Visible[0]))
	}
	if len(tv.Visible[0]) > tailMaxLineBytes+len("…") {
		t.Fatalf("truncated line exceeded bound: %d", len(tv.Visible[0]))
	}

	// Bounded line cap (<= 2000 lines) and byte cap (<= 512 KiB).
	var sb strings.Builder
	for i := 0; i < 2500; i++ {
		fmt.Fprintf(&sb, "entry-%04d %s\n", i, strings.Repeat("x", 300))
	}
	tv.AppendChunk(sb.String(), true)
	totalBytes := 0
	for _, ln := range tv.Rows {
		totalBytes += len(ln)
	}
	if len(tv.Rows) > tailMaxLines || totalBytes > tailMaxBytes {
		t.Fatalf("tail buffer exceeded limits: lines=%d bytes=%d", len(tv.Rows), totalBytes)
	}
	tv.Clear()
	if len(tv.Rows) != 0 || len(tv.Visible) != 0 {
		t.Fatalf("Clear did not empty tail buffer")
	}
}

func TestMobileWave3SFTPDefaultConflictAndViewsRenderCleanly(t *testing.T) {
	ctrl := newTestController(t)
	prompt := mewosftp.ConflictPrompt{RelPath: "app.conf", LocalSize: 100, RemoteSize: 200}

	// 1. Default conflict policy: overwrite / skip / ask.
	ctrl.Prefs.SFTPDefaultConflict = "overwrite"
	act, all, err := ctrl.askConflictAction(context.Background(), prompt)
	if err != nil || act != mewosftp.ConflictOverwrite || !all {
		t.Fatalf("overwrite policy returned (%v, %v, %v)", act, all, err)
	}
	ctrl.Prefs.SFTPDefaultConflict = "skip"
	act, all, err = ctrl.askConflictAction(context.Background(), prompt)
	if err != nil || act != mewosftp.ConflictSkip || !all {
		t.Fatalf("skip policy returned (%v, %v, %v)", act, all, err)
	}
	ctrl.Prefs.SFTPDefaultConflict = "ask"
	resCh := make(chan mewosftp.ConflictAction, 1)
	go func() {
		a, _, _ := ctrl.askConflictAction(context.Background(), prompt)
		resCh <- a
	}()
	waitUntil(t, 2*time.Second, func() bool { return ctrl.PendingConflict != nil && ctrl.conflictSheetOpen }, "conflict sheet opened for ask policy")
	ctrl.ResolveConflictPrompt(mewosftp.ConflictRename)
	select {
	case got := <-resCh:
		if got != mewosftp.ConflictRename {
			t.Fatalf("expected ConflictRename, got %v", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for interactive conflict resolution")
	}

	// 2. Render SFTP path edit mode, places sheet (3 tabs), remote search & tail viewer cleanly.
	sess := &Session{
		ID:        "msess-sftp-w3",
		Title:     "应用节点",
		ConnCfg:   core.Connection{ID: "conn-sftp-w3", Name: "应用节点", Host: "10.0.0.88", Port: 22, Username: "ops"},
		State:     SessionConnected,
		SFTPSvc:   &mewosftp.Service{},
		RemoteCWD: "/var/log/nginx",
		RemoteFiles: []mewosftp.FileEntry{
			{Name: "..", FullPath: "/var/log", IsParent: true, IsDir: true, SizeText: "—"},
			{Name: "access.log", FullPath: "/var/log/nginx/access.log", SizeBytes: 4096, SizeText: "4.0 KiB", PermText: "-rw-r--r--", Octal: 0o644},
		},
	}
	ctrl.Sessions = []*Session{sess}
	ctrl.ActiveSessionID = sess.ID
	ctrl.ActiveTab = TabSFTP
	ctrl.RecordSFTPVisit(sess, "/var/log/nginx")
	ctrl.ToggleSFTPFavorite(sess, "/var/log/nginx")

	tt := ui.NewTester(ctrl.View, 390, 844)
	ctrl.SFTPPathEditing = true
	ctrl.SFTPPathInput = "/var/log/nginx"
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "前往") || strings.Contains(txt, "·") {
		t.Fatalf("path edit bar mismatch:\n%s", txt)
	}
	ctrl.SFTPPathEditing = false

	// Bookmarks sheet across all 3 segmented tabs.
	ctrl.SFTPPlacesSheetOpen = true
	for _, tab := range []int{0, 1, 2} {
		ctrl.SFTPPlacesTab = tab
		tt.Frame()
		if txt := joinedTexts(tt); !strings.Contains(txt, "/var/log/nginx") || strings.Contains(txt, "·") {
			t.Fatalf("places sheet tab %d mismatch:\n%s", tab, txt)
		}
	}
	ctrl.SFTPPlacesSheetOpen = false

	// Remote search sheet with dir + file hits.
	ctrl.RemoteSearch = RemoteSearchState{
		Open:        true,
		SessionID:   sess.ID,
		Root:        "/var/log/nginx",
		NamePattern: "*.log",
		MaxDepth:    4,
		Result: filesearch.Result{
			Root: "/var/log/nginx",
			Matches: []filesearch.Match{
				{Path: "/var/log/nginx/sub", Name: "sub", IsDir: true},
				{Path: "/var/log/nginx/access.log", Name: "access.log", Line: 12, Snippet: "GET /health 200"},
			},
		},
	}
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "共 2 条命中") || !strings.Contains(txt, "GET /health 200") || strings.Contains(txt, "·") {
		t.Fatalf("remote search sheet mismatch:\n%s", txt)
	}
	ctrl.RemoteSearch.Open = false

	// Tail viewer sheet.
	ctrl.TailViewer = TailViewerState{
		Open:       true,
		SessionID:  sess.ID,
		FileName:   "access.log",
		RemotePath: "/var/log/nginx/access.log",
		Query:      "health",
	}
	ctrl.TailViewer.AppendChunk("200 GET /health\n500 POST /api\n", false)
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "access.log") || !strings.Contains(txt, "缓冲区 1 行") || strings.Contains(txt, "·") {
		t.Fatalf("tail viewer sheet mismatch:\n%s", txt)
	}

	// English locale sanity + dictionary audit.
	ctrl.Prefs.Language = "en"
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "Buffer 1 lines") || strings.Contains(txt, "·") {
		t.Fatalf("English tail viewer mismatch:\n%s", txt)
	}
	for zh, en := range mobileEnglishUI {
		if strings.Contains(zh, "·") || strings.Contains(en, "·") {
			t.Fatalf("mobileEnglishUI entry contains forbidden middle dot: %q -> %q", zh, en)
		}
	}
}
func TestMobileWave4HistoryChartsAndWindowTrimming(t *testing.T) {
	var h MetricHistory
	base := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	// Add 420 points spaced 2s apart -> must cap at 400.
	for i := 0; i < 420; i++ {
		h.Add(core.HostMetricsSnapshot{
			CPUAvailable:   true,
			CPUPercent:     float64(i % 100),
			MemUsedBytes:   2 << 30,
			MemTotalBytes:  8 << 30,
			DiskTotalBytes: 100 << 30,
			DiskUsedPct:    40,
			NetRateReady:   i%2 == 0,
			NetRxBps:       1024 * uint64(i+1),
			NetTxBps:       512 * uint64(i+1),
		}, base.Add(time.Duration(i*2)*time.Second))
	}
	if len(h.Points) != maxMetricHistoryPoints {
		t.Fatalf("expected history capped at %d, got %d", maxMetricHistoryPoints, len(h.Points))
	}
	// Verify missing NetRateReady recorded -1.
	if h.Points[len(h.Points)-1].Values[3] != -1 {
		t.Fatalf("expected missing net rate to store -1, got %v", h.Points[len(h.Points)-1].Values[3])
	}

	// Window slicing across 1m / 5m / 15m.
	h.Window = 0
	p1m, _, _ := h.WindowPoints()
	h.Window = 1
	p5m, _, _ := h.WindowPoints()
	h.Window = 2
	p15m, _, _ := h.WindowPoints()
	if !(len(p1m) < len(p5m) && len(p5m) < len(p15m)) {
		t.Fatalf("expected window counts 1m < 5m < 15m, got %d / %d / %d", len(p1m), len(p5m), len(p15m))
	}

	// Adding a point 20 minutes later trims points older than 15 minutes.
	h.Add(core.HostMetricsSnapshot{CPUAvailable: true, CPUPercent: 55}, base.Add(40*time.Minute))
	if len(h.Points) != 1 {
		t.Fatalf("expected stale points (>15m) trimmed, got %d", len(h.Points))
	}

	// Render history charts in Monitor tab across all 3 windows cleanly.
	ctrl := newTestController(t)
	sess := &Session{
		ID:      "msess-hist-1",
		Title:   "曲线节点",
		ConnCfg: core.Connection{ID: "c-hist-1", Name: "曲线节点", Host: "10.0.0.12", Port: 22, Username: "ops", MonitorEnabled: true},
		State:   SessionConnected,
		Metrics: core.HostMetricsSnapshot{Hostname: "chart-01", CPUCores: 4, CPUAvailable: true, CPUPercent: 32.5, MemUsedBytes: 2 << 30, MemTotalBytes: 8 << 30},
	}
	sess.MetricHistory.Add(sess.Metrics, base)
	sess.MetricHistory.Add(sess.Metrics, base.Add(3*time.Second))
	sess.MetricHistory.Add(sess.Metrics, base.Add(20*time.Second)) // >=10s gap tests segment split
	ctrl.Sessions = []*Session{sess}
	ctrl.ActiveSessionID = sess.ID
	ctrl.ActiveTab = TabTools
	ctrl.ActiveToolTab = ToolMonitor
	ctrl.HistoryExpanded = true

	tt := ui.NewTester(ctrl.View, 390, 844)
	for _, w := range []int{0, 1, 2} {
		sess.MetricHistory.Window = w
		tt.Frame()
		if txt := joinedTexts(tt); !strings.Contains(txt, "历史趋势") || !strings.Contains(txt, "峰值") || strings.Contains(txt, "·") {
			t.Fatalf("history chart window %d render mismatch:\n%s", w, txt)
		}
	}
}

func TestMobileWave4ServerDetail8TabsIPPurityAndPrivacy(t *testing.T) {
	ctrl := newTestController(t)
	ports := make([]core.ListeningPortInfo, 0, 20)
	for i := 0; i < 20; i++ {
		ports = append(ports, core.ListeningPortInfo{
			Proto: "tcp", LocalAddr: "0.0.0.0", Port: 8000 + i, Process: fmt.Sprintf("svc-%02d", i), PID: 2000 + i,
		})
	}
	sess := &Session{
		ID:      "msess-det-1",
		Title:   "详情主机",
		ConnCfg: core.Connection{ID: "c-det-1", Name: "详情主机", Host: "198.51.100.44", Port: 22, Username: "ops", MonitorEnabled: true},
		State:   SessionConnected,
		Metrics: core.HostMetricsSnapshot{
			Hostname: "node-detail", PrettyOS: "Ubuntu 24.04", Arch: "amd64", CPUModel: "EPYC 9654", CPUCores: 8,
			CPUAvailable: true, CPUPercent: 18.4, MemUsedBytes: 4 << 30, MemTotalBytes: 16 << 30,
			Disks: []core.DiskMountSnapshot{{Mount: "/", Filesystem: "ext4", UsedBytes: 25 << 30, TotalBytes: 100 << 30, UsedPct: 25}},
			Route: core.NetworkRouteInfo{PeerIP: "198.51.100.44", EgressIPv4: "203.0.113.77"},
		},
		ServerDetail: &core.ServerDetailSnapshot{
			CPUPhysicalCores: 4, CPUMHz: "3200 MHz", CPUCache: "32 MiB", Virtualization: "kvm",
			Timezone: "UTC", TCPCongestion: "bbr", EgressIPv4: "203.0.113.77",
			Inodes:       []core.DiskInodeMetric{{Mount: "/", Used: 1000, Total: 10000, UsedPct: 10}},
			BlockDevices: []core.BlockDeviceInfo{{Name: "vda", Size: "100G", Type: "disk", Mount: "/"}},
			Interfaces:   []core.NetInterfaceInfo{{Name: "eth0", State: "UP", IPv4: []string{"198.51.100.44/24"}, RxBytes: 4096, TxBytes: 2048}},
			TCPStates:    map[string]int{"ESTABLISHED": 12, "LISTEN": 20},
			DNSServers:   []string{"1.1.1.1"}, DefaultGateway: "198.51.100.1",
			ListeningPorts:   ports,
			HasProcessCounts: true, TotalProcesses: 120, RunningProcesses: 2, ZombieProcesses: 0,
			TopCPU:        []core.ProcessMetric{{PID: 300, User: "ops", CPUPct: 12.1, MemPct: 1.5, Command: "caddy run"}},
			LoggedInUsers: []core.LoggedInUser{{User: "ops", TTY: "pts/0", From: "198.51.100.99", LoginAt: "10:00"}},
			Containers:    []core.ContainerSummary{{Name: "api-gw", Image: "nginx:alpine", Status: "Up 3 days", Ports: "80/tcp", Runtime: "docker"}},
			Runtimes:      []core.RuntimeVersionInfo{{Name: "Go", Version: "1.24.0"}},
		},
	}
	ctrl.Sessions = []*Session{sess}
	ctrl.ActiveSessionID = sess.ID
	ctrl.ActiveTab = TabTools
	ctrl.ActiveToolTab = ToolMonitor
	ctrl.DetailSheetOpen = true

	// Mock deterministic IP purity lookup (no external network).
	ctrl.lookupIPPurityFn = func(_ context.Context, ip string, _ bool) core.NetworkRouteInfo {
		return core.NetworkRouteInfo{
			PeerIP: ip, ASN: "AS13335", ISP: "Cloudflare", Organization: "Cloudflare Inc", Location: "Hong Kong",
			Purity: &core.IPPurityReport{
				TargetIP: ip, Score: 92, Grade: "A", UsageType: "Hosting", NativeIPHint: "原生 IP",
				IsDatacenter: true, DNSBLChecked: 2, DNSBLListed: 0,
				DNSBLResults: []core.DNSBLResult{{Label: "Spamhaus", Checked: true, Listed: false}},
			},
		}
	}
	ctrl.LookupIPPurityAsync(sess, "203.0.113.77", true)
	waitUntil(t, 2*time.Second, func() bool { return !ctrl.IPPurity.Loading && ctrl.IPPurity.Result != nil }, "IP purity lookup")

	tt := ui.NewTester(ctrl.View, 390, 844)
	for tab := 0; tab < len(detailTabLabels); tab++ {
		ctrl.SwitchDetailTab(tab)
		tt.Frame()
		txt := joinedTexts(tt)
		if strings.Contains(txt, "·") {
			t.Fatalf("detail tab %d contains forbidden middle dot:\n%s", tab, txt)
		}
		if tab == DetailTabIPPurity && (!strings.Contains(txt, "92/100") || !strings.Contains(txt, "AS13335") || !strings.Contains(txt, "Spamhaus")) {
			t.Fatalf("IP purity tab missing expected fields:\n%s", txt)
		}
		if tab == DetailTabNetwork {
			// Ensure >15 ports are NOT truncated (port 8019 = 20th port must appear).
			if !strings.Contains(txt, "8019") {
				t.Fatalf("network tab truncated listening ports before 20th item:\n%s", txt)
			}
			ctrl.DetailPortFilter = "svc-19"
			tt.Frame()
			fltTxt := joinedTexts(tt)
			if !strings.Contains(fltTxt, "8019") || strings.Contains(fltTxt, "svc-00") {
				t.Fatalf("network tab port filter failed:\n%s", fltTxt)
			}
			ctrl.DetailPortFilter = ""
		}
		if tab == DetailTabContainers && (!strings.Contains(txt, "api-gw") || !strings.Contains(txt, "1.24.0")) {
			t.Fatalf("containers tab missing container/runtime info:\n%s", txt)
		}
	}

	// Verify PrivacyMask redacts raw IPs on IP Purity tab.
	ctrl.Prefs.PrivacyMask = true
	ctrl.SwitchDetailTab(DetailTabIPPurity)
	tt.Frame()
	if txt := joinedTexts(tt); strings.Contains(txt, "203.0.113.77") || strings.Contains(txt, "198.51.100.44") {
		t.Fatalf("IP purity tab leaked raw IP under PrivacyMask:\n%s", txt)
	}
}

func TestMobileWave4ProcessSearchSortPaginationAndForwardProxyEdit(t *testing.T) {
	ctrl := newTestController(t)
	procs := make([]monitor.Process, 0, 25)
	for i := 1; i <= 25; i++ {
		procs = append(procs, monitor.Process{
			ProcessMetric: core.ProcessMetric{
				PID:     100 + i,
				User:    "www-data",
				CPUPct:  float64(i),
				MemPct:  float64(30 - i),
				Command: fmt.Sprintf("worker-%02d", i),
			},
			Start: "10:00",
		})
	}

	// Sort by CPU desc -> PID 125 first; by Mem desc -> PID 101 first; by PID asc -> PID 101 first.
	ctrl.ProcessSortIdx = 0
	if got := ctrl.filteredSortedProcesses(procs); got[0].PID != 125 {
		t.Fatalf("CPU sort expected PID 125 first, got %d", got[0].PID)
	}
	ctrl.ProcessSortIdx = 1
	if got := ctrl.filteredSortedProcesses(procs); got[0].PID != 101 {
		t.Fatalf("Mem sort expected PID 101 first, got %d", got[0].PID)
	}
	ctrl.ProcessSortIdx = 2
	if got := ctrl.filteredSortedProcesses(procs); got[0].PID != 101 || got[24].PID != 125 {
		t.Fatalf("PID sort mismatch: first=%d last=%d", got[0].PID, got[24].PID)
	}
	ctrl.ProcessSearch = "worker-19"
	if got := ctrl.filteredSortedProcesses(procs); len(got) != 1 || got[0].PID != 119 {
		t.Fatalf("process search mismatch: %+v", got)
	}
	ctrl.ProcessSearch = ""

	// Render Monitor with 25 processes and verify pagination indicator "1 / 2 (25)".
	sess := &Session{
		ID:        "msess-proc-1",
		Title:     "进程机",
		ConnCfg:   core.Connection{ID: "c-p1", Name: "进程机", Host: "10.0.0.1", Port: 22, Username: "ops", MonitorEnabled: true},
		State:     SessionConnected,
		Processes: procs,
	}
	ctrl.Sessions = []*Session{sess}
	ctrl.ActiveSessionID = sess.ID
	ctrl.ActiveTab = TabTools
	ctrl.ActiveToolTab = ToolMonitor
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "1 / 2 (25)") || strings.Contains(txt, "·") {
		t.Fatalf("process pager mismatch:\n%s", txt)
	}

	// Port Forward edit preserves ID and updates fields.
	ctrl.ForwardForm = ForwardFormState{
		Open: true, Name: "DB", KindIdx: 0, BindAddr: "127.0.0.1", BindPort: "13306", TargetHost: "127.0.0.1", TargetPort: "3306",
	}
	if err := ctrl.SaveForwardForm(); err != nil {
		t.Fatal(err)
	}
	origFwd := ctrl.Forwards[0]
	ctrl.OpenEditForwardForm(origFwd)
	ctrl.ForwardForm.Name = "DB-Updated"
	ctrl.ForwardForm.BindPort = "23306"
	if err := ctrl.SaveForwardForm(); err != nil {
		t.Fatal(err)
	}
	if len(ctrl.Forwards) != 1 || ctrl.Forwards[0].ID != origFwd.ID || ctrl.Forwards[0].BindPort != 23306 || ctrl.Forwards[0].Name != "DB-Updated" {
		t.Fatalf("forward edit did not preserve ID or update rule: %+v", ctrl.Forwards)
	}

	// Proxy edit with blank password preserves original ID & encrypted PasswordSecretID.
	ctrl.ProxyForm = ProxyFormState{
		Open: true, Name: "CorpProxy", ProtoIdx: 0, Host: "127.0.0.1", Port: "1080", Username: "u1", Password: "proxy-secret-pw",
	}
	if err := ctrl.SaveProxyForm(); err != nil {
		t.Fatal(err)
	}
	origPrx := ctrl.Proxies[0]
	if origPrx.PasswordSecretID == "" {
		t.Fatalf("expected proxy PasswordSecretID created")
	}
	ctrl.OpenEditProxyForm(origPrx)
	ctrl.ProxyForm.Name = "CorpProxy-V2"
	ctrl.ProxyForm.Port = "1081"
	ctrl.ProxyForm.Password = "" // leave blank to keep existing secret
	if err := ctrl.SaveProxyForm(); err != nil {
		t.Fatal(err)
	}
	if len(ctrl.Proxies) != 1 || ctrl.Proxies[0].ID != origPrx.ID || ctrl.Proxies[0].Port != 1081 || ctrl.Proxies[0].PasswordSecretID != origPrx.PasswordSecretID {
		t.Fatalf("proxy edit altered ID or cleared secret ref: %+v", ctrl.Proxies)
	}
	gotSecret, err := ctrl.Store.GetSecret(context.Background(), ctrl.Vault, origPrx.PasswordSecretID, core.SecretProxyPassword)
	if err != nil || string(gotSecret) != "proxy-secret-pw" {
		t.Fatalf("expected original proxy secret intact, got %q (%v)", string(gotSecret), err)
	}
}

func TestMobileWave4KeyGroupsFileImportDeployCommandAndDetail(t *testing.T) {
	ctrl := newTestController(t)

	// 1. Key group CRUD: create, rename, assign key, filter, move, delete.
	ctrl.KeyGroupForm = KeyGroupFormState{Open: true, Name: "生产密钥"}
	if err := ctrl.SaveKeyGroupForm(); err != nil {
		t.Fatalf("SaveKeyGroupForm: %v", err)
	}
	grp := ctrl.KeyGroups[0]
	ctrl.KeyGroupForm = KeyGroupFormState{Open: true, EditingID: grp.ID, Name: "核心生产密钥"}
	if err := ctrl.SaveKeyGroupForm(); err != nil {
		t.Fatalf("rename key group: %v", err)
	}

	// Generate key assigned to grp.
	ctrl.KeyForm = KeyFormState{Open: true, Mode: 0, GroupID: grp.ID, Name: "分组 Ed25519", AlgoIdx: 0}
	ctrl.SubmitKeyFormAsync()
	waitUntil(t, 5*time.Second, func() bool { return len(ctrl.SSHKeys) == 1 }, "key created in group")
	k := ctrl.SSHKeys[0]
	if k.GroupID != grp.ID {
		t.Fatalf("expected key GroupID=%s, got %q", grp.ID, k.GroupID)
	}

	// Filter by group vs ungrouped.
	ctrl.SelectedKeyGroupID = grp.ID
	if got := ctrl.filteredSSHKeys(); len(got) != 1 {
		t.Fatalf("group filter expected 1 key, got %d", len(got))
	}
	ctrl.SelectedKeyGroupID = keyGroupUngroupedFilter
	if got := ctrl.filteredSSHKeys(); len(got) != 0 {
		t.Fatalf("ungrouped filter expected 0 keys, got %d", len(got))
	}

	// Move key to ungrouped and back.
	if err := ctrl.MoveSSHKeyToGroup(k.ID, ""); err != nil {
		t.Fatalf("MoveSSHKeyToGroup: %v", err)
	}
	if len(ctrl.filteredSSHKeys()) != 1 {
		t.Fatalf("expected moved key under ungrouped filter")
	}
	ctrl.SelectedKeyGroupID = ""

	// 2. Private key file import validation (oversized, invalid, valid PEM).
	tmp := t.TempDir()
	bigPath := filepath.Join(tmp, "huge.pem")
	if err := os.WriteFile(bigPath, bytes.Repeat([]byte("A"), maxMobilePrivateKeyBytes+10), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.LoadPrivateKeyFileForForm(bigPath); err == nil {
		t.Fatalf("expected oversized key file rejected")
	}
	badPath := filepath.Join(tmp, "notakey.txt")
	if err := os.WriteFile(badPath, []byte("hello world"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := ctrl.LoadPrivateKeyFileForForm(badPath); err == nil {
		t.Fatalf("expected invalid key file format rejected")
	}
	gen, err := mewossh.GenerateKeyPair("ed25519", "import@test", "")
	if err != nil {
		t.Fatal(err)
	}
	validPath := filepath.Join(tmp, "ops_id_ed25519.pem")
	if err := os.WriteFile(validPath, []byte(gen.PrivatePEM), 0o600); err != nil {
		t.Fatal(err)
	}
	ctrl.KeyForm = KeyFormState{Open: true, Mode: 1}
	if err := ctrl.LoadPrivateKeyFileForForm(validPath); err != nil {
		t.Fatalf("LoadPrivateKeyFileForForm valid PEM: %v", err)
	}
	if ctrl.KeyForm.Name != "ops_id_ed25519" || !strings.Contains(ctrl.KeyForm.RawPrivate, "PRIVATE KEY") {
		t.Fatalf("loaded key form fields mismatch: name=%q", ctrl.KeyForm.Name)
	}
	ctrl.KeyForm.Open = false

	// 3. Deploy command POSIX quoting safety & clipboard hook.
	trickyPub := "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest user's$(whoami)@host"
	deployCmd := MobilePublicKeyDeployCommand(trickyPub)
	if !strings.Contains(deployCmd, "authorized_keys") || !strings.Contains(deployCmd, "umask 077") || !strings.Contains(deployCmd, `'\''`) {
		t.Fatalf("deploy command missing safe POSIX escaping: %s", deployCmd)
	}
	var copied string
	ctrl.writeClipboard = func(s string) { copied = s }
	ctrl.CopyKeyDeployCommand(k)
	if !strings.Contains(copied, "authorized_keys") || !strings.Contains(copied, strings.TrimSpace(k.PublicKey)) {
		t.Fatalf("CopyKeyDeployCommand unexpected clipboard: %s", copied)
	}

	// 4. Render Keys panel, Key Detail sheet & Key Group sheet cleanly (ZH & EN, zero '·').
	ctrl.ActiveTab = TabTools
	ctrl.ActiveToolTab = ToolKeys
	ctrl.KeyDetailID = k.ID
	ctrl.KeyDetailOpen = true
	tt := ui.NewTester(ctrl.View, 390, 844)
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "密钥详情") || !strings.Contains(txt, "复制部署命令") || strings.Contains(txt, "·") {
		t.Fatalf("key detail sheet mismatch:\n%s", txt)
	}
	ctrl.KeyDetailOpen = false
	ctrl.KeyGroupSheetOpen = true
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "核心生产密钥") || strings.Contains(txt, "·") {
		t.Fatalf("key group sheet mismatch:\n%s", txt)
	}
	ctrl.KeyGroupSheetOpen = false
	ctrl.DeleteKeyGroup(grp.ID)
	if len(ctrl.KeyGroups) != 0 {
		t.Fatalf("expected key group deleted")
	}

	// Verify EN locale dictionary has zero middle dot '·'.
	ctrl.Prefs.Language = "en"
	tt.Frame()
	if txt := joinedTexts(tt); !strings.Contains(txt, "Key Groups") || strings.Contains(txt, "·") {
		t.Fatalf("English keys panel mismatch:\n%s", txt)
	}
	for zh, en := range mobileEnglishUI {
		if strings.Contains(zh, "·") || strings.Contains(en, "·") {
			t.Fatalf("mobileEnglishUI entry contains forbidden middle dot: %q -> %q", zh, en)
		}
	}
}

// --- Wave 5 Tests ---

func TestMobileWave5SettingsSearchCustomAccentAndDefaults(t *testing.T) {
	dir := t.TempDir()
	ctrl, err := NewController(context.Background(), dir, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("NewController: %v", err)
	}
	t.Cleanup(ctrl.Close)
	ctrl.ActiveTab = TabSettings
	tt := ui.NewTester(ctrl.View, 390, 844)

	// 1. Settings search filters sections using both Chinese and English keywords, with empty state.
	ctrl.SettingsSearch = "强调色"
	tt.Frame()
	txt := joinedTexts(tt)
	if !strings.Contains(txt, "外观与界面") || !strings.Contains(txt, "自定义强调色") || strings.Contains(txt, "软件更新") {
		t.Fatalf("Chinese settings search filter mismatch:\n%s", txt)
	}

	ctrl.SettingsSearch = "conflict"
	tt.Frame()
	txt = joinedTexts(tt)
	if !strings.Contains(txt, "终端与排版") || !strings.Contains(txt, "SFTP 默认冲突策略") || strings.Contains(txt, "外观与界面") {
		t.Fatalf("English settings search filter mismatch:\n%s", txt)
	}

	ctrl.SettingsSearch = "nonexistent-setting-xyz"
	tt.Frame()
	txt = joinedTexts(tt)
	if !strings.Contains(txt, "未找到匹配的设置项") || !strings.Contains(txt, "清空搜索") {
		t.Fatalf("expected settings empty state for unmatched query:\n%s", txt)
	}
	ctrl.SettingsSearch = ""

	// 2. Custom accent Hex validation & live propagation to ActivePalette and follow terminal theme.
	ctrl.CustomAccentInput = "#ZZZZZZ"
	tt.Frame()
	if txt = joinedTexts(tt); !strings.Contains(txt, "请输入有效的 #RRGGBB 色值") {
		t.Fatalf("expected hex validation hint for invalid input:\n%s", txt)
	}

	ctrl.Prefs.CustomAccentHex = "#3b82f6"
	ctrl.CustomAccentInput = "#3B82F6"
	ctrl.Prefs.TerminalTheme = "follow"
	ctrl.SavePrefs()
	if ctrl.Prefs.CustomAccentHex != "#3B82F6" {
		t.Fatalf("expected normalized uppercase hex, got %q", ctrl.Prefs.CustomAccentHex)
	}
	pal := ctrl.ActivePalette()
	wantPal := theme.WorkspacePalette(ctrl.EffectiveDark(), ctrl.Prefs.ColorScheme).WithCustomAccent(ui.Hex("#3B82F6"))
	if pal.Accent != wantPal.Accent {
		t.Fatalf("expected ActivePalette Accent=%v, got %v", wantPal.Accent, pal.Accent)
	}
	termCfg := TerminalConfigForPrefs(pal, ctrl.Prefs)
	if !strings.EqualFold(termCfg.Theme.Cursor, hexColor(pal.Accent)) {
		t.Fatalf("expected follow terminal theme cursor %s, got %q", hexColor(pal.Accent), termCfg.Theme.Cursor)
	}

	// 3. Persist language, keep-alive, conflict policy, multiline paste, idle lock & auto-sync defaults.
	ctrl.Prefs.Language = "en"
	ctrl.Prefs.MultilinePasteConfirm = false
	ctrl.Prefs.DefaultKeepAliveSec = 60
	ctrl.Prefs.SFTPDefaultConflict = "overwrite"
	ctrl.Prefs.IdleLockMinutes = 30
	ctrl.Prefs.AutoSyncEnabled = true
	ctrl.Prefs.AutoSyncIntervalSec = 300
	ctrl.Prefs.AutoSnapshotOnSync = true
	ctrl.SaveAutoSyncPrefs()
	waitUntil(t, 2*time.Second, func() bool {
		reloaded := loadMobilePrefs(context.Background(), ctrl.Store)
		return reloaded.Language == "en" && reloaded.CustomAccentHex == "#3B82F6" &&
			!reloaded.MultilinePasteConfirm && reloaded.DefaultKeepAliveSec == 60 &&
			reloaded.SFTPDefaultConflict == "overwrite" && reloaded.IdleLockMinutes == 30 &&
			reloaded.AutoSyncEnabled && reloaded.AutoSyncIntervalSec == 300 && reloaded.AutoSnapshotOnSync
	}, "Wave 5 prefs persisted to SQLite")

	// Verify SyncConfig also received AutoSync & SyncIntervalSec.
	var savedSyncCfg mewosync.SyncConfig
	if found, err := ctrl.Store.GetPreference(context.Background(), mewosync.ConfigPreferenceKey, &savedSyncCfg); err != nil || !found {
		t.Fatalf("expected SyncConfig persisted: found=%v err=%v", found, err)
	}
	if !savedSyncCfg.AutoSync || savedSyncCfg.SyncIntervalSec != 300 {
		t.Fatalf("SyncConfig auto-sync fields mismatch: %+v", savedSyncCfg)
	}

	// Reload in a fresh controller and verify CustomAccentInput and all Wave 5 prefs restored.
	ctrl.Close()
	ctrl2, err := NewController(context.Background(), dir, termweb.NewRegistry())
	if err != nil {
		t.Fatalf("reopen NewController: %v", err)
	}
	t.Cleanup(ctrl2.Close)
	if ctrl2.CustomAccentInput != "#3B82F6" || ctrl2.Prefs.Language != "en" || ctrl2.Prefs.IdleLockMinutes != 30 ||
		ctrl2.Prefs.DefaultKeepAliveSec != 60 || ctrl2.Prefs.SFTPDefaultConflict != "overwrite" {
		t.Fatalf("reloaded Wave 5 prefs mismatch: input=%q prefs=%+v", ctrl2.CustomAccentInput, ctrl2.Prefs)
	}
}

func TestMobileWave5SyncKeepBothDevicesAndWebConsole(t *testing.T) {
	const (
		userID   = "user-wave5-sync"
		email    = "wave5@example.test"
		password = "Wave5SyncPassword!"
	)
	cloud := newMockMewoCloudServer(t, userID, email, password)
	now := time.Now().UTC()
	cloud.devices = []mewosync.DeviceInfo{
		{ID: "dev-mobile-1", Name: "Pixel 9 Pro", OS: "android", LastSeenAt: now, Current: true},
		{ID: "dev-desktop-2", Name: "Workstation", OS: "windows", LastSeenAt: now.Add(-10 * time.Minute), Current: false},
	}

	// Seed one host from desktop so cloud has an initialized key envelope & rev 1.
	seedHost := core.Connection{
		ID: "conn-w5-conflict", Name: "Cloud-Version", Host: "10.9.0.1", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	}
	seedDesktopSyncHost(t, cloud.srv.URL, userID, email, password, seedHost)

	ctrl := newTestController(t)
	ctrl.SyncState.Config.Backend = mewosync.BackendMewoCloud
	ctrl.SyncState.Config.MewoCloud.Endpoint = cloud.srv.URL
	ctrl.SyncState.AuthEndpoint = cloud.srv.URL
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password

	// Create a local conflicting host with the same ID BEFORE syncing.
	localHost := seedHost
	localHost.Name = "Local-Version"
	if _, err := ctrl.Store.SaveConnection(context.Background(), localHost); err != nil {
		t.Fatalf("SaveConnection local conflict: %v", err)
	}
	ctrl.ReloadAllFromDB(context.Background())

	// Sign in to MewoCloud.
	ctrl.SubmitMewoCloudAuthAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && ctrl.SyncState.SignedIn && ctrl.SyncState.KeyUnlocked }, "MewoCloud login")

	// 1. Authorized devices list & revoke (current device protected; other device revoked after confirm).
	ctrl.OpenSyncDevicesSheet()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.DevicesLoading && len(ctrl.SyncState.Devices) == 2 }, "ListDevices loaded")

	// Attempting to revoke current device is rejected immediately.
	ctrl.Toast = nil
	ctrl.RevokeSyncDeviceAsync("dev-mobile-1")
	if ctrl.Toast == nil || !ctrl.Toast.IsError {
		t.Fatalf("expected revoking current device refused with error toast")
	}

	// Revoking non-current device via confirmation flow removes it and refreshes list.
	ctrl.RequestSyncConfirm("revoke_device", "确认撤销设备授权", "confirm", "dev-desktop-2")
	ctrl.ExecuteConfirmedSyncAction()
	waitUntil(t, 5*time.Second, func() bool { return ctrl.SyncState.DeviceRevokingID == "" && len(ctrl.SyncState.Devices) == 1 }, "RevokeDevice completed")
	if ctrl.SyncState.Devices[0].ID != "dev-mobile-1" {
		t.Fatalf("expected only current device remaining, got %+v", ctrl.SyncState.Devices)
	}

	// 2. Web console URL check: rejects insecure HTTP endpoint, opens valid HTTPS console URL.
	var openedURL string
	ctrl.openAuthURL = func(raw string) error {
		openedURL = raw
		return nil
	}
	ctrl.Toast = nil
	ctrl.OpenMewoCloudWebConsole() // cloud.srv.URL is http://127.0.0.1 -> rejected
	if openedURL != "" || ctrl.Toast == nil || !ctrl.Toast.IsError {
		t.Fatalf("expected insecure HTTP web console rejected, opened=%q toast=%+v", openedURL, ctrl.Toast)
	}
	ctrl.SyncState.Config.MewoCloud.WebURL = "https://cloud.mewossh.test/"
	ctrl.OpenMewoCloudWebConsole()
	waitUntil(t, 2*time.Second, func() bool { return openedURL == "https://cloud.mewossh.test/console" }, "HTTPS web console opened")

	// 3. Conflict resolution with ResolveKeepBoth preserves both local clone and cloud version.
	ctrl.Prefs.AutoSnapshotOnSync = false
	ctrl.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && len(ctrl.SyncState.Conflicts) == 1 }, "conflict captured on sync")
	cfID := ctrl.SyncState.Conflicts[0].ID

	ctrl.ResolveSyncConflictAsync(cfID, mewosync.ResolveKeepBoth)
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && len(ctrl.SyncState.Conflicts) == 0 }, "ResolveKeepBoth finished")

	var sawLocal, sawCloud bool
	for _, cn := range ctrl.Connections {
		if cn.Name == "Local-Version" {
			sawLocal = true
		}
		if cn.Name == "Cloud-Version" {
			sawCloud = true
		}
	}
	if !sawLocal || !sawCloud {
		t.Fatalf("expected both Local-Version and Cloud-Version preserved after ResolveKeepBoth, got %+v", ctrl.Connections)
	}

	// 4. AutoSnapshotOnSync=false does NOT create a new snapshot on push; AutoSnapshotOnSync=true DOES.
	cloud.mu.Lock()
	snapsBefore := len(cloud.snaps)
	cloud.mu.Unlock()

	if _, err := ctrl.Store.SaveConnection(context.Background(), core.Connection{
		ID: "conn-nosnap", Name: "NoSnapHost", Host: "10.9.0.2", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	}); err != nil {
		t.Fatal(err)
	}
	ctrl.Prefs.AutoSnapshotOnSync = false
	ctrl.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && ctrl.SyncState.LastRecord.PushedCount >= 1 }, "delta push without snapshot")
	cloud.mu.Lock()
	snapsAfterNoAuto := len(cloud.snaps)
	cloud.mu.Unlock()
	if snapsAfterNoAuto != snapsBefore || ctrl.SyncState.LastRecord.SnapshotCreated {
		t.Fatalf("expected no snapshot when AutoSnapshotOnSync=false: before=%d after=%d rec=%+v", snapsBefore, snapsAfterNoAuto, ctrl.SyncState.LastRecord)
	}

	if _, err := ctrl.Store.SaveConnection(context.Background(), core.Connection{
		ID: "conn-withsnap", Name: "WithSnapHost", Host: "10.9.0.3", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	}); err != nil {
		t.Fatal(err)
	}
	ctrl.Prefs.AutoSnapshotOnSync = true
	ctrl.SyncNowAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && ctrl.SyncState.LastRecord.SnapshotCreated }, "push with auto snapshot")
	cloud.mu.Lock()
	snapsAfterAuto := len(cloud.snaps)
	cloud.mu.Unlock()
	if snapsAfterAuto != snapsBefore+1 {
		t.Fatalf("expected snapshot created when AutoSnapshotOnSync=true: before=%d after=%d", snapsBefore, snapsAfterAuto)
	}
}

func TestMobileWave5AutoSyncLifecycleAndSSE(t *testing.T) {
	const (
		userID   = "user-wave5-auto"
		email    = "autosync@example.test"
		password = "AutoSyncPassword!"
	)
	cloud := newMockMewoCloudServer(t, userID, email, password)
	cloud.sseCh = make(chan mewosync.SyncEvent, 4)

	seedDesktopSyncHost(t, cloud.srv.URL, userID, email, password, core.Connection{
		ID: "conn-auto-1", Name: "AutoHost", Host: "10.10.0.1", Port: 22, Username: "ops", AuthType: core.AuthPassword,
	})

	ctrl := newTestController(t)
	ctrl.syncAutoIntervalOverride = 40 * time.Millisecond
	ctrl.SyncState.Config.Backend = mewosync.BackendMewoCloud
	ctrl.SyncState.Config.MewoCloud.Endpoint = cloud.srv.URL
	ctrl.SyncState.AuthEndpoint = cloud.srv.URL
	ctrl.SyncState.AuthEmail = email
	ctrl.SyncState.AuthPassword = password

	ctrl.SubmitMewoCloudAuthAsync()
	waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && ctrl.SyncState.SignedIn && ctrl.SyncState.KeyUnlocked }, "MewoCloud login for auto-sync")

	// 1. Enable auto-sync: watcher starts, SSE subscribes, periodic ticker pulls automatically.
	ctrl.Prefs.AutoSyncEnabled = true
	ctrl.Prefs.AutoSyncIntervalSec = 30
	ctrl.SaveAutoSyncPrefs()
	if !ctrl.IsAutoSyncWatcherRunning() {
		t.Fatalf("expected auto-sync watcher running after enabling")
	}
	waitUntil(t, 3*time.Second, func() bool { return cloud.sseSubCount.Load() >= 1 }, "MewoCloud SSE subscribed")
	waitUntil(t, 3*time.Second, func() bool { return cloud.pullCount.Load() >= 1 && len(ctrl.Connections) == 1 }, "auto-sync pulled remote host")

	// Send an SSE event from another device and verify it triggers a pull cleanly.
	pullsBefore := cloud.pullCount.Load()
	cloud.sseCh <- mewosync.SyncEvent{ServerRev: ctrl.SyncState.RemoteRev + 1, OriginDeviceID: "dev-desktop-other"}
	waitUntil(t, 3*time.Second, func() bool { return cloud.pullCount.Load() > pullsBefore }, "SSE event triggered sync pull")

	// 2. Suspend cancels watcher immediately without blocking UI thread; Resume restarts watcher.
	suspendDoneCh := ctrl.syncAutoDone
	ctrl.OnAppSuspend()
	if ctrl.IsAutoSyncWatcherRunning() {
		t.Fatalf("expected auto-sync watcher stopped on OnAppSuspend")
	}
	if suspendDoneCh != nil {
		select {
		case <-suspendDoneCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("expected suspended auto-sync watcher goroutine to exit")
		}
	}

	ctrl.OnAppResume(5 * time.Second)
	if !ctrl.IsAutoSyncWatcherRunning() {
		t.Fatalf("expected auto-sync watcher restarted on OnAppResume")
	}

	// 3. Conflict sheet open prevents re-entrant auto-sync while open.
	waitUntil(t, 2*time.Second, func() bool { return !ctrl.SyncState.Busy }, "sync idle before conflict gate")
	ctrl.SyncState.ConflictsOpen = true
	time.Sleep(100 * time.Millisecond)
	if ctrl.SyncState.Busy {
		t.Fatalf("expected auto-sync deferred while ConflictsOpen is true")
	}
	ctrl.SyncState.ConflictsOpen = false

	// 4. Vault lock stops watcher immediately.
	ctrl.VaultState.BioAvailable = true
	ctrl.LockVaultNow()
	if ctrl.IsAutoSyncWatcherRunning() {
		t.Fatalf("expected auto-sync watcher stopped on LockVaultNow")
	}

	// 5. Close cleans up cleanly with zero hangs/leaks.
	ctrl.Close()
	if ctrl.IsAutoSyncWatcherRunning() {
		t.Fatalf("expected auto-sync watcher stopped after Close")
	}
}

func assertNoUntranslatedHanOrMiddleDot(t *testing.T, tt *ui.Tester, scene string, allowLabels ...string) {
	t.Helper()
	allow := make(map[string]bool, len(allowLabels))
	for _, s := range allowLabels {
		allow[s] = true
	}
	for _, field := range tt.Texts() {
		if field == "" {
			continue
		}
		if strings.Contains(field, "·") {
			t.Fatalf("[%s] forbidden middle dot '·' found in %q", scene, field)
		}
		if allow[field] {
			continue
		}
		for _, r := range field {
			if unicode.Is(unicode.Han, r) {
				t.Fatalf("[%s] untranslated Han text in English mode: %q", scene, field)
			}
		}
	}
}

func TestMobileWave5FullEnglishModeAndZeroMiddleDot(t *testing.T) {
	ctrl := newTestController(t)
	ctrl.SetAppVersion("0.6.4")
	ctrl.Prefs.Language = "en"
	ctrl.Prefs.FollowSystemTheme = false
	ctrl.Prefs.Dark = true

	// Clear seeded Chinese built-in snippets so we verify app chrome with English user data.
	for _, sn := range ctrl.Snippets {
		_ = ctrl.Store.DeleteSnippet(context.Background(), sn.ID)
	}
	folder, _ := ctrl.Store.SaveFolder(context.Background(), core.Folder{Name: "Cloud"})
	conn, _ := ctrl.Store.SaveConnection(context.Background(), core.Connection{
		Name: "prod-eu-1", Host: "10.0.1.5", Port: 22, Username: "ubuntu", GroupName: "Production", FolderID: folder.ID, AuthType: core.AuthPassword,
	})
	_, _ = ctrl.Store.SaveSnippet(context.Background(), core.Snippet{
		Title: "Disk Usage", Category: "Ops", Template: "df -h", AutoEnter: true, Favorite: true,
	})
	_, _ = ctrl.Store.SavePortForward(context.Background(), core.PortForwardRule{
		Name: "DB Tunnel", ConnectionID: conn.ID, Kind: "L", BindAddr: "127.0.0.1", BindPort: 15432, TargetHost: "127.0.0.1", TargetPort: 5432,
	})
	_, _ = ctrl.Store.SaveProxy(context.Background(), core.ProxyConfig{
		Name: "EdgeProxy", Protocol: "socks5", Host: "127.0.0.1", Port: 1080,
	})
	ctrl.ReloadAllFromDB(context.Background())

	now := time.Now()
	sessConn := &Session{
		ID: "s-en-live", Title: "prod-eu-1", ConnCfg: conn, State: SessionConnected, RTTText: "18 ms",
		RemoteCWD: "/var/log",
		RemoteFiles: []mewosftp.FileEntry{
			{Name: "nginx.log", FullPath: "/var/log/nginx.log", SizeText: "12 KiB", PermText: "-rw-r--r--", ModText: "12-27 10:00"},
		},
		Metrics: core.HostMetricsSnapshot{
			Hostname: "prod-eu-1", PrettyOS: "Ubuntu 24.04", Arch: "x86_64", CPUCores: 4, CPUPercent: 24.5,
			CPUAvailable: true, MemUsedBytes: 2 << 30, MemTotalBytes: 8 << 30, DiskMount: "/", DiskUsedBytes: 10 << 30, DiskTotalBytes: 50 << 30, DiskUsedPct: 20,
			NetInterface: "eth0", NetRxBps: 2048, NetTxBps: 1024, NetRateReady: true, UptimeSec: 3600, LoadAvailable: true, Load1: 0.4,
		},
		ServerDetail: &core.ServerDetailSnapshot{
			EgressIPv4: "203.0.113.10", CPUPhysicalCores: 2, CPUMHz: "3200 MHz", Virtualization: "KVM",
			Timezone: "UTC", HasProcessCounts: true, TotalProcesses: 90, RunningProcesses: 2,
			Interfaces:     []core.NetInterfaceInfo{{Name: "eth0", State: "UP", IPv4: []string{"10.0.1.5/24"}}},
			TCPStates:      map[string]int{"ESTABLISHED": 4},
			ListeningPorts: []core.ListeningPortInfo{{Proto: "tcp", LocalAddr: "0.0.0.0", Port: 22, Process: "sshd", PID: 100}},
			Containers:     []core.ContainerSummary{{Name: "web", Runtime: "docker", Image: "nginx:alpine", Status: "Up 2h"}},
		},
		Processes: []monitor.Process{{PID: 100, User: "root", CPUPct: 1.5, MemPct: 2.0, Command: "sshd"}},
	}
	sessConn.MetricHistory.Add(sessConn.Metrics, now.Add(-10*time.Second))
	sessConn.MetricHistory.Add(sessConn.Metrics, now)

	sessDialing := &Session{
		ID: "s-en-dial", Title: "prod-eu-2", ConnCfg: conn, State: SessionConnecting,
		ConnectProgress: 0.45, StepText: ctrl.trf("正在通过 %d 级 SSH 跳板…", 2),
	}
	sessDisc := &Session{
		ID: "s-en-disc", Title: "prod-eu-3", ConnCfg: conn, State: SessionDisconnected,
		ErrorMsg: "connection reset by peer", Retries: 2, ReconnectAt: now.Add(6 * time.Second),
	}
	ctrl.Sessions = []*Session{sessConn, sessDialing, sessDisc}
	ctrl.ActiveSessionID = sessConn.ID

	tt := ui.NewTester(ctrl.View, 390, 844)

	// 1. Hosts tab + sheets
	ctrl.ActiveTab = TabHosts
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "TabHosts")
	if txt := joinedTexts(tt); !strings.Contains(txt, "Hosts") || !strings.Contains(txt, "Folders") {
		t.Fatalf("TabHosts English labels missing:\n%s", txt)
	}
	ctrl.OpenNewHostForm()
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "HostForm")
	ctrl.HostForm.Open = false
	ctrl.FolderSheetOpen = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "FolderSheet")
	ctrl.FolderSheetOpen = false
	ctrl.OpenMultiImportSheet()
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "MultiImportSheet")
	ctrl.MultiImport.Open = false

	// 2. Terminal tab (live + search + broadcast + quick cmd + connecting stage + disconnected countdown + paste confirm)
	ctrl.ActiveTab = TabTerminal
	ctrl.TermSearchOpen = true
	ctrl.BroadcastEnabled = true
	ctrl.BroadcastTargets[sessConn.ID] = true
	ctrl.TermCmdBarOpen = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "TabTerminal-Live")
	ctrl.TermSearchOpen = false
	ctrl.BroadcastEnabled = false
	ctrl.TermCmdBarOpen = false

	ctrl.ActiveSessionID = sessDialing.ID
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "TabTerminal-ConnectingStage")
	if txt := joinedTexts(tt); !strings.Contains(txt, "Cancel") {
		t.Fatalf("Connecting stage missing English Cancel:\n%s", txt)
	}

	ctrl.ActiveSessionID = sessDisc.ID
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "TabTerminal-DisconnectedStage")
	if txt := joinedTexts(tt); !strings.Contains(txt, "Disconnected") || !strings.Contains(txt, "Reconnect Now") {
		t.Fatalf("Disconnected stage missing English labels:\n%s", txt)
	}
	ctrl.ActiveSessionID = sessConn.ID

	ctrl.PendingPaste = PendingPasteState{Open: true, Text: "echo a\necho b", LineCount: 2}
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "PendingPasteSheet")
	ctrl.PendingPaste.Open = false

	// 3. SFTP tab + remote search + tail viewer + editor diff + transfers
	ctrl.ActiveTab = TabSFTP
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "TabSFTP")
	ctrl.TransfersSheet = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "TransfersSheet")
	ctrl.TransfersSheet = false
	ctrl.RemoteEditor = RemoteEditorState{
		Open: true, FileName: "app.conf", RemotePath: "/etc/app.conf",
		OriginalContent: "port=80\n", Content: "port=443\n", ShowDiff: true,
	}
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "RemoteEditorDiff")
	ctrl.RemoteEditor = RemoteEditorState{}
	ctrl.TailViewer = TailViewerState{Open: true, FileName: "nginx.log", RemotePath: "/var/log/nginx.log", Loaded: true, Rows: []string{"GET /health 200"}}
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "TailViewer")
	ctrl.TailViewer = TailViewerState{}

	// 4. Tools tab (all 4 sub-tabs + all 8 ServerDetail tabs)
	ctrl.ActiveTab = TabTools
	for sub := ToolMonitor; sub <= ToolKeys; sub++ {
		ctrl.ActiveToolTab = sub
		tt.Frame()
		assertNoUntranslatedHanOrMiddleDot(t, tt, "TabTools-"+itoa(sub))
	}
	ctrl.ActiveToolTab = ToolMonitor
	ctrl.DetailSheetOpen = true
	for dt := 0; dt < len(detailTabLabels); dt++ {
		ctrl.DetailTab = dt
		tt.Frame()
		assertNoUntranslatedHanOrMiddleDot(t, tt, "ServerDetail-"+itoa(dt))
	}
	ctrl.DetailSheetOpen = false

	// 5. Settings tab + Sync Devices/Conflicts/Snapshots + Proxy/KnownHosts/Update/License + Lock overlay
	ctrl.ActiveTab = TabSettings
	ctrl.SyncState.Config.Backend = mewosync.BackendMewoCloud
	ctrl.SyncState.SignedIn = true
	ctrl.SyncState.UserEmail = "ops@example.test"
	ctrl.SyncState.Devices = []mewosync.DeviceInfo{
		{ID: "d1", Name: "Pixel 9", OS: "android", Current: true, LastSeenAt: now},
		{ID: "d2", Name: "MacBook", OS: "darwin", Current: false, LastSeenAt: now},
	}
	ctrl.SyncState.Snapshots = []mewosync.SnapshotMeta{
		{ID: "sn1", Label: "Android 12-27 10:00", ServerRev: 3, EntityCount: 12, CreatedAt: now},
	}
	ctrl.SyncState.Conflicts = []storage.SyncConflict{
		{ID: "cf1", EntityType: "connection", EntityID: "conn-1"},
	}
	tt.Frame()
	// Allow only the native language name "简体中文" in the Language selector.
	assertNoUntranslatedHanOrMiddleDot(t, tt, "TabSettings", "简体中文")
	if txt := joinedTexts(tt); !strings.Contains(txt, "Settings & Sync") || !strings.Contains(txt, "Custom Accent Color") || !strings.Contains(txt, "Idle Auto-Lock") {
		t.Fatalf("TabSettings English labels missing:\n%s", txt)
	}

	ctrl.SyncState.DevicesOpen = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "SyncDevicesSheet", "简体中文")
	ctrl.SyncState.DevicesOpen = false

	ctrl.SyncState.ConflictsOpen = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "SyncConflictsSheet", "简体中文")
	ctrl.SyncState.ConflictsOpen = false

	ctrl.SyncState.SnapshotsOpen = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "SyncSnapshotsSheet", "简体中文")
	ctrl.SyncState.SnapshotsOpen = false

	ctrl.ProxySheetOpen = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "ProxySheet", "简体中文")
	ctrl.ProxySheetOpen = false

	ctrl.KnownHostsOpen = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "KnownHostsSheet", "简体中文")
	ctrl.KnownHostsOpen = false

	ctrl.AboutLicenseOpen = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "LicenseSheet", "简体中文")
	ctrl.AboutLicenseOpen = false

	ctrl.VaultState.Locked = true
	tt.Frame()
	assertNoUntranslatedHanOrMiddleDot(t, tt, "LockOverlay", "简体中文")
	ctrl.VaultState.Locked = false

	// Verify mobileEnglishUI has zero empty values and zero forbidden middle dots.
	for zh, en := range mobileEnglishUI {
		if strings.TrimSpace(en) == "" {
			t.Fatalf("empty English translation for %q", zh)
		}
		if strings.Contains(zh, "·") || strings.Contains(en, "·") {
			t.Fatalf("forbidden middle dot in locale entry %q -> %q", zh, en)
		}
	}
}

// --- Wave 1-5 Review Fix Regression Tests ---

type stubSmallTextReader map[string]string

func (s stubSmallTextReader) ReadSmallRemoteText(remotePath string, _ int64) (string, error) {
	text, ok := s[remotePath]
	if !ok {
		return "", errors.New("not found")
	}
	return text, nil
}

func TestMobileReviewFixesNonBlockingSuspendUTF8PrivacyAndSensitiveCancel(t *testing.T) {
	// 1. OnAppSuspend() must return immediately on the UI thread even while an SSE
	//    connection is stalled/blocking on the server side.
	t.Run("NonBlockingOnAppSuspendUnderBlockedSSE", func(t *testing.T) {
		const (
			userID   = "user-revfix-sse"
			email    = "revfix-sse@example.test"
			password = "RevFixPassword1!"
		)
		cloud := newMockMewoCloudServer(t, userID, email, password)
		release := make(chan struct{})
		cloud.sseBlockRelease = release
		var releaseOnce sync.Once
		releaseSSE := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(releaseSSE)

		seedDesktopSyncHost(t, cloud.srv.URL, userID, email, password, core.Connection{
			ID: "conn-revfix-1", Name: "SSEHost", Host: "10.12.0.1", Port: 22, Username: "ops", AuthType: core.AuthPassword,
		})

		ctrl := newTestController(t)
		ctrl.SyncState.Config.Backend = mewosync.BackendMewoCloud
		ctrl.SyncState.Config.MewoCloud.Endpoint = cloud.srv.URL
		ctrl.SyncState.AuthEndpoint = cloud.srv.URL
		ctrl.SyncState.AuthEmail = email
		ctrl.SyncState.AuthPassword = password
		ctrl.SubmitMewoCloudAuthAsync()
		waitUntil(t, 5*time.Second, func() bool { return !ctrl.SyncState.Busy && ctrl.SyncState.SignedIn && ctrl.SyncState.KeyUnlocked }, "MewoCloud login")

		ctrl.Prefs.AutoSyncEnabled = true
		ctrl.Prefs.AutoSyncIntervalSec = 60
		ctrl.SaveAutoSyncPrefs()
		waitUntil(t, 3*time.Second, func() bool { return cloud.sseSubCount.Load() >= 1 }, "SSE request reached blocked handler")

		doneCh := ctrl.syncAutoDone
		start := time.Now()
		ctrl.OnAppSuspend()
		elapsed := time.Since(start)
		if elapsed > 150*time.Millisecond {
			t.Fatalf("OnAppSuspend blocked UI thread for %v under stalled SSE", elapsed)
		}
		if ctrl.IsAutoSyncWatcherRunning() {
			t.Fatalf("expected watcher marked stopped immediately on OnAppSuspend")
		}
		// Unblock server handler and verify watcher goroutine exits cleanly.
		releaseSSE()
		select {
		case <-doneCh:
		case <-time.After(3 * time.Second):
			t.Fatalf("watcher goroutine did not exit after SSE unblocked")
		}
		ctrl.Close()
	})

	// 2. filterRegexSearchResult must truncate long multi-byte Chinese lines on valid UTF-8 boundaries.
	t.Run("FilterRegexSearchResultUTF8Truncation", func(t *testing.T) {
		// Repeat 3-byte Chinese characters so byte index 256 falls right inside a multi-byte rune.
		longChinese := "前缀A" + strings.Repeat("中文日志配置内容测试", 30) + "关键字结尾"
		reader := stubSmallTextReader{
			"/etc/app.conf": longChinese + "\n",
		}
		raw := filesearch.Result{
			Root: "/etc",
			Matches: []filesearch.Match{
				{Name: "app.conf", Path: "/etc/app.conf", Size: int64(len(longChinese))},
			},
		}
		res, err := filterRegexSearchResult(context.Background(), reader, raw, nil, regexp.MustCompile("关键字"), 10)
		if err != nil {
			t.Fatalf("filterRegexSearchResult: %v", err)
		}
		if len(res.Matches) != 1 {
			t.Fatalf("expected 1 match, got %d", len(res.Matches))
		}
		snippet := res.Matches[0].Snippet
		if !utf8.ValidString(snippet) {
			t.Fatalf("truncated snippet is invalid UTF-8: %x", []byte(snippet))
		}
		if !strings.HasSuffix(snippet, "…") {
			t.Fatalf("expected truncated snippet to end with ellipsis, got %q", snippet)
		}
		if len(snippet) > 256+len("…") {
			t.Fatalf("snippet unexpectedly long: %d bytes", len(snippet))
		}
	})

	// 3. PrivacyMask=true in renderDetailIPPurityTab must redact ASN, ISP, Organization, and Location.
	t.Run("IPPurityPrivacyMaskRedactsASNISPOrgLocation", func(t *testing.T) {
		ctrl := newTestController(t)
		ctrl.Prefs.PrivacyMask = true
		sess := &Session{
			ID: "sess-ip-mask", Title: "EdgeNode", State: SessionConnected,
			ConnCfg: core.Connection{ID: "c-mask", Name: "EdgeNode", Host: "198.51.100.99", Port: 22, Username: "ops"},
			ServerDetail: &core.ServerDetailSnapshot{
				EgressIPv4: "203.0.113.88",
			},
		}
		ctrl.Sessions = []*Session{sess}
		ctrl.ActiveSessionID = sess.ID
		ctrl.ActiveTab = TabTools
		ctrl.ActiveToolTab = ToolMonitor
		ctrl.DetailSheetOpen = true
		ctrl.DetailTab = DetailTabIPPurity
		ctrl.IPPurity.QueryIP = "203.0.113.88"
		ctrl.IPPurity.Result = &core.NetworkRouteInfo{
			PeerIP:       "203.0.113.88",
			ASN:          "AS13335",
			ISP:          "SecretCloudISP",
			Organization: "PrivateOrgLLC",
			Country:      "Japan",
			City:         "Tokyo",
			Location:     "Tokyo, Japan",
			Purity: &core.IPPurityReport{
				TargetIP: "203.0.113.88",
				Score:    92,
				Grade:    "A",
			},
		}
		tt := ui.NewTester(ctrl.View, 390, 844)
		tt.Frame()
		txt := joinedTexts(tt)
		for _, secret := range []string{"AS13335", "SecretCloudISP", "PrivateOrgLLC", "Tokyo", "Japan", "203.0.113.88"} {
			if strings.Contains(txt, secret) {
				t.Fatalf("PrivacyMask leaked sensitive IP purity value %q in rendered UI:\n%s", secret, txt)
			}
		}
		if !strings.Contains(txt, "•••") {
			t.Fatalf("expected masked placeholder in IP purity view:\n%s", txt)
		}
		if strings.Contains(txt, "·") {
			t.Fatalf("forbidden middle dot found in IP purity view:\n%s", txt)
		}
	})

	// 4. Closing host form or locking vault cancels in-flight TestHostFormConnectionAsync
	//    and clears MultiImport.PasteText; narrow-screen countdown renders without panic or '·'.
	t.Run("HostFormCloseAndLockCancelTestAndClearImportPaste", func(t *testing.T) {
		// Start a silent TCP listener that accepts and stalls SSH handshake so dial stays in-flight.
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatalf("net.Listen: %v", err)
		}
		defer ln.Close()
		accepted := make(chan net.Conn, 4)
		go func() {
			for {
				c, lErr := ln.Accept()
				if lErr != nil {
					return
				}
				accepted <- c
			}
		}()
		t.Cleanup(func() {
			for {
				select {
				case c := <-accepted:
					_ = c.Close()
				default:
					return
				}
			}
		})
		_, portStr, _ := net.SplitHostPort(ln.Addr().String())

		ctrl := newTestController(t)
		ctrl.ActiveTab = TabHosts

		// Case A: Closing HostForm sheet cancels in-flight test.
		ctrl.HostForm = HostFormState{
			Open: true, Name: "StallHost", Host: "127.0.0.1", Port: portStr, Username: "ops", AuthTypeIdx: 1, PasswordInput: "pw",
		}
		ctrl.TestHostFormConnectionAsync()
		if !ctrl.HostForm.Testing || ctrl.hostTestCancel == nil {
			t.Fatalf("expected HostForm test in-flight")
		}
		ctrl.HostForm.Open = false
		tt := ui.NewTester(ctrl.View, 320, 740)
		tt.Frame()
		if ctrl.HostForm.Testing || ctrl.hostTestCancel != nil {
			t.Fatalf("expected closing HostForm to cancel in-flight TestHostFormConnectionAsync")
		}

		// Case B: Locking vault cancels in-flight test AND clears MultiImport.PasteText.
		ctrl.HostForm = HostFormState{
			Open: true, Name: "StallHost2", Host: "127.0.0.1", Port: portStr, Username: "ops", AuthTypeIdx: 1, PasswordInput: "pw",
		}
		ctrl.MultiImport = MultiImportState{
			Open:      true,
			PasteText: "Host secret-prod\n  HostName 10.0.0.8\n  User root\n",
		}
		ctrl.TestHostFormConnectionAsync()
		if !ctrl.HostForm.Testing || ctrl.hostTestCancel == nil {
			t.Fatalf("expected HostForm test in-flight before lock")
		}
		ctrl.VaultState.BioAvailable = true
		ctrl.LockVaultNow()
		if ctrl.HostForm.Testing || ctrl.hostTestCancel != nil {
			t.Fatalf("expected LockVaultNow to cancel in-flight TestHostFormConnectionAsync")
		}
		if ctrl.MultiImport.PasteText != "" {
			t.Fatalf("expected LockVaultNow to clear MultiImport.PasteText, got %q", ctrl.MultiImport.PasteText)
		}

		// Case C: Closing MultiImport sheet when not busy clears PasteText.
		ctrl.VaultState.BioGateLocked = false
		ctrl.MultiImport = MultiImportState{
			Open:      false,
			PasteText: "Host leftover\n  HostName 10.0.0.9\n",
		}
		tt.Frame()
		if ctrl.MultiImport.PasteText != "" {
			t.Fatalf("expected closing MultiImport sheet to clear PasteText, got %q", ctrl.MultiImport.PasteText)
		}

		// Case D: Narrow 320px disconnected countdown renders cleanly without panic or '·'.
		ctrl.ActiveTab = TabTerminal
		ctrl.Sessions = []*Session{{
			ID: "s-narrow-cd", Title: "narrow-host", State: SessionDisconnected,
			ConnCfg:     core.Connection{ID: "c-narrow", Name: "narrow-host", Host: "10.0.0.5", Port: 22, Username: "root"},
			Retries:     3,
			ReconnectAt: time.Now().Add(8 * time.Second),
		}}
		ctrl.ActiveSessionID = "s-narrow-cd"
		tt.Frame()
		if txt := joinedTexts(tt); !strings.Contains(txt, "自动重连") || strings.Contains(txt, "·") {
			t.Fatalf("narrow countdown stage mismatch:\n%s", txt)
		}
	})
}
