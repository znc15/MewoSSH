package mobileapp

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mewossh/internal/core"
	"mewossh/internal/mobileupdate"
	"mewossh/internal/monitor"
	mewosftp "mewossh/internal/sftp"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/storage"
	mewosync "mewossh/internal/sync"
	"mewossh/internal/tunnel"
	"mewossh/internal/ui/geetest"
	"mewossh/internal/ui/mobileapp/termweb"
	"mewossh/internal/ui/theme"
	"mewossh/internal/vault"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/plugins/biometrics"
)

// Bottom navigation tabs for the Android phone workbench.
const (
	TabHosts    = 0
	TabTerminal = 1
	TabSFTP     = 2
	TabTools    = 3
	TabSettings = 4
)

// Tool sub-tabs inside TabTools.
const (
	ToolMonitor  = 0
	ToolSnippets = 1
	ToolTunnels  = 2
	ToolKeys     = 3
)

const (
	defaultMewoCloudEndpoint = "https://ssh.mewoo.us"
	lastSyncPreferenceKey    = "mewossh.sync.last_result"
)

// SessionState describes the lifecycle of a mobile SSH session.
type SessionState string

const (
	SessionConnecting   SessionState = "connecting"
	SessionConnected    SessionState = "connected"
	SessionDisconnected SessionState = "disconnected"
)

// Session represents one active or reconnecting SSH connection on mobile.
type Session struct {
	ID                   string
	Title                string
	ConnCfg              core.Connection
	State                SessionState
	StepText             string
	ErrorMsg             string
	RTTText              string
	ConnectProgress      float32
	ConnectCancelled     bool
	Retries              int
	ReconnectAt          time.Time
	AutoReconnectStopped bool
	dialGen              uint64
	ReconnectTimer       *time.Timer
	CancelDial           context.CancelFunc
	stopBgMu             sync.Mutex
	StopBgCh             chan struct{}
	stopBgClosed         bool

	ioMu         sync.RWMutex
	DialRes      *mewossh.DialResult
	PTY          *mewossh.PTYConn
	Bridge       *termweb.SessionBridge
	WebView      *mygo.WebView
	WebViewError string
	SFTPSvc      *mewosftp.Service

	RemoteCWD       string
	RemoteFiles     []mewosftp.FileEntry
	SFTPLoading     bool
	SFTPError       string
	lastOSC         string
	Visits          SFTPDirectoryVisits

	SearchIndex int
	SearchCount int

	Metrics          core.HostMetricsSnapshot
	MetricHistory    MetricHistory
	ServerDetail     *core.ServerDetailSnapshot
	Processes        []monitor.Process
	ProcessLoading   bool
	ProcessError     string
	MetricsLoading   bool
	metricRefreshCh  chan struct{}
	DetailLoading    bool
}

func (s *Session) signalStopBg() {
	s.stopBgMu.Lock()
	defer s.stopBgMu.Unlock()
	if s.StopBgCh != nil && !s.stopBgClosed {
		close(s.StopBgCh)
		s.stopBgClosed = true
	}
}

func (s *Session) resetStopBg() {
	s.stopBgMu.Lock()
	defer s.stopBgMu.Unlock()
	if s.StopBgCh != nil && !s.stopBgClosed {
		close(s.StopBgCh)
	}
	s.StopBgCh = make(chan struct{})
	s.stopBgClosed = false
}

func (s *Session) bgStopCh() <-chan struct{} {
	s.stopBgMu.Lock()
	defer s.stopBgMu.Unlock()
	return s.StopBgCh
}

func (s *Session) currentPTY() *mewossh.PTYConn {
	s.ioMu.RLock()
	defer s.ioMu.RUnlock()
	return s.PTY
}

func (s *Session) setTransport(dr *mewossh.DialResult, pty *mewossh.PTYConn) {
	s.ioMu.Lock()
	s.DialRes = dr
	s.PTY = pty
	s.ioMu.Unlock()
}

// RemoteEditorState holds an in-memory remote file editing buffer on mobile.
type RemoteEditorState struct {
	Open                  bool
	SessionID             string
	FileName              string
	RemotePath            string
	Snapshot              mewosftp.RemoteTextSnapshot
	OriginalContent       string
	Content               string
	Loading               bool
	Saving                bool
	ShowDiff              bool
	DiscardConfirmOpen    bool
	HasConflict           bool
	ConflictLatest        string
	ConflictLatestModTime time.Time
	ErrorMsg              string
}

// TransferTask tracks one active or finished SFTP upload/download operation.
type TransferTask struct {
	Item   core.TransferItem
	cancel context.CancelCauseFunc
}

// PendingHostKeyPrompt blocks an SSH dial until the user verifies the fingerprint.
type PendingHostKeyPrompt struct {
	Prompt     mewossh.HostKeyPrompt
	RiskAck    bool
	DecisionCh chan mewossh.HostKeyDecision
}

// PendingAuthPrompt blocks keyboard-interactive auth until the user replies.
type PendingAuthPrompt struct {
	HostLabel   string
	PromptLabel string
	Echo        bool
	ConnID      string
	Input       string
	SaveToVault bool
	ReplyCh     chan authPromptReply
}

type authPromptReply struct {
	value string
	ok    bool
}

// PendingConflictPrompt blocks recursive transfer on file collision.
type PendingConflictPrompt struct {
	Prompt     mewosftp.ConflictPrompt
	ApplyToAll bool
	ReplyCh    chan conflictPromptReply
}

type conflictPromptReply struct {
	action   mewosftp.ConflictAction
	applyAll bool
}

// HostFormState backs the create/edit host bottom sheet.
type HostFormState struct {
	Open          bool
	EditingID     string
	FolderID      string
	Name          string
	GroupName     string
	Host          string
	Port          string
	Username      string
	AuthTypeIdx   int // 0: 密钥, 1: 密码, 2: Agent
	SelectedKeyID string
	PasswordInput string
	TOTPSeedInput string
	TOTPHintInput string
	JumpChainText string
	ProxyID       string
	TagsText      string
	InitialDir    string
	KeepAliveSec  string
	Favorite      bool
	LegacyCrypto  bool
	MonitorOn     bool
	Testing       bool
	TestOK        bool
	TestMsg       string
	Saving        bool
	ErrorMsg      string
}

// FolderFormState backs creating or renaming a host folder (depth <= 3).
type FolderFormState struct {
	Open      bool
	EditingID string
	Name      string
	ParentID  string
	ErrorMsg  string
}

// MultiImportState backs ~/.ssh/config and multi-client batch session import.
type MultiImportState struct {
	Open           bool
	InputMode      int // 0: 粘贴配置文本, 1: 从文件选择
	Kind           core.ImportSourceKind
	PasteText      string
	SourcePath     string
	TargetFolderID string
	Picking        bool
	Scanning       bool
	Importing      bool
	Sessions       []core.ImportedSession
	Selected       []bool
	Warnings       []string
	ErrorMsg       string
}

func (m *MultiImportState) busy() bool {
	return m.Picking || m.Scanning || m.Importing
}

// PendingPasteState backs multiline clipboard paste confirmation.
type PendingPasteState struct {
	Open                 bool
	Text                 string
	LineCount            int
	StripTrailingNewline bool
}

// KeyFormState backs generating or importing SSH keys on mobile.
type KeyFormState struct {
	Open           bool
	Mode           int // 0: 生成密钥, 1: 粘贴/文件导入
	GroupID        string
	Name           string
	AlgoIdx        int // 0: Ed25519, 1: RSA 3072, 2: RSA 4096, 3: ECDSA P-256
	Comment        string
	Passphrase     string
	RawPrivate     string
	ImportFilePath string
	Busy           bool
	ErrorMsg       string
}

// KeyGroupFormState backs creating or renaming an SSH key group.
type KeyGroupFormState struct {
	Open      bool
	EditingID string
	Name      string
	ErrorMsg  string
}

// SnippetFormState backs creating/editing command snippets.
type SnippetFormState struct {
	Open           bool
	EditingID      string
	Title          string
	Category       string
	Template       string
	AutoEnter      bool
	RequireConfirm bool
	Favorite       bool
	ErrorMsg       string
}

// SnippetRunModal prompts for snippet template variables or dangerous command confirmation.
type SnippetRunModal struct {
	Open             bool
	Snippet          core.Snippet
	Vars             []core.TemplateVar
	Values           map[string]string
	Dangerous        bool
	Preview          string
	TargetMode       int // 0: 当前会话, 1: 广播目标, 2: 自定义多选
	SelectedSessions map[string]bool
}

// ForwardFormState backs creating/editing -L/-R/-D port forward rules.
type ForwardFormState struct {
	Open         bool
	EditingID    string
	Name         string
	ConnectionID string
	KindIdx      int // 0: L, 1: R, 2: D
	BindAddr     string
	BindPort     string
	TargetHost   string
	TargetPort   string
	Standalone   bool
	AutoStart    bool
	ErrorMsg     string
}

// ProxyFormState backs creating/editing outbound SOCKS5/HTTP proxies.
type ProxyFormState struct {
	Open      bool
	EditingID string
	Name      string
	ProtoIdx  int // 0: socks5, 1: http
	Host      string
	Port      string
	Username  string
	Password  string
	ErrorMsg  string
}

// SyncLastRecord is persisted under lastSyncPreferenceKey to interoperate with desktop.
type SyncLastRecord struct {
	AtMS            int64  `json:"at_ms"`
	Backend         string `json:"backend"`
	Outcome         string `json:"outcome"`
	ServerRev       int64  `json:"server_rev"`
	PushedCount     int    `json:"pushed_count"`
	PulledCount     int    `json:"pulled_count"`
	ConflictCount   int    `json:"conflict_count"`
	SnapshotCreated bool   `json:"snapshot_created"`
	SnapshotID      string `json:"snapshot_id,omitempty"`
	Summary         string `json:"summary"`
}

type mobileCaptchaWait struct {
	action      string // "send_code" | "login" | "register"
	challengeID string
	ctx         context.Context
	cancel      context.CancelFunc
}

type mobileInAppCaptcha struct {
	action  string
	session *geetest.Session
	cancel  context.CancelFunc
}

type mobileSyncPKCE struct {
	verifier   string
	state      string
	serverURL  string
	deviceName string
	expires    time.Time
}

// SyncUIState holds state for MewoCloud / S3 / WebDAV sync settings and actions.
type SyncUIState struct {
	Config            mewosync.SyncConfig
	AssociatedBackend string
	SignedIn          bool
	UserEmail         string
	KeyInitialized    bool
	KeyUnlocked       bool
	RemoteRev         int64
	PendingLocal      int
	Conflicts         []storage.SyncConflict
	Snapshots         []mewosync.SnapshotMeta
	LastRecord        SyncLastRecord
	Busy              bool
	StatusText        string
	StatusIsError     bool

	// High-risk confirmation state
	ConfirmOpen       bool
	ConfirmTitle      string
	ConfirmMessage    string
	ConfirmActionKind string // "use_all_remote" | "restore_snapshot" | "detach" | "revoke_device"
	ConfirmTargetID   string

	// Authorized devices (MewoCloud)
	Devices          []mewosync.DeviceInfo
	DevicesOpen      bool
	DevicesLoading   bool
	DevicesError     string
	DeviceRevokingID string

	// Auth form fields & verification workflow
	AuthSheetOpen     bool
	AuthRegister      bool
	AuthEmail         string
	AuthPassword      string
	AuthConfirmPass   string
	AuthName          string
	AuthCode          string
	AuthEndpoint      string
	AuthError         string
	AuthConfig        mewosync.AuthConfig
	AuthConfigLoading bool
	AuthNeedsVerify   bool
	AuthSendingCode   bool
	AuthCooldownUntil time.Time
	AuthCaptcha       *mobileCaptchaWait
	AuthInAppCaptcha  *mobileInAppCaptcha
	pendingPKCE       mobileSyncPKCE

	// Backend form fields
	S3Endpoint  string
	S3Region    string
	S3Bucket    string
	S3Prefix    string
	S3AccessKey string
	S3SecretKey string
	S3PathStyle bool

	WebDAVURL  string
	WebDAVUser string
	WebDAVPass string

	ConflictsOpen    bool
	SnapshotsOpen    bool
	SnapshotsLoading bool
	SnapshotsError   string
}

// VaultUIState manages lock screen, master password switch, and backup sheets.
type VaultUIState struct {
	Locked              bool
	DeviceUnlockFailed  bool
	DeviceResetConfirm  bool
	BioGateLocked       bool
	BioAvailable        bool
	BioKind             biometrics.Kind
	BioBindBusy         bool
	UnlockPassInput     string
	UnlockBusy          bool
	UnlockError         string

	PassSheetOpen       bool
	NewMasterPass       string
	ConfirmMasterPass   string
	CurrentMasterPass   string
	PassSheetError      string
	PassSheetBusy       bool

	BackupSheetOpen     bool
	BackupMode          int // 0: 导出 .mwb, 1: 导入 .mwb
	BackupPassphrase    string
	BackupBusy          bool
	BackupError         string
}

// ToastMessage is a compact transient status pill at the top of the screen.
type ToastMessage struct {
	Text    string
	IsError bool
	Until   time.Time
}

// Controller owns all state and asynchronous workflows for the Android mobile app.
type Controller struct {
	DataDir string
	Store   *storage.Store
	Vault   *vault.EnvelopeVault
	TermReg *termweb.Registry
	Tunnels *tunnel.Manager
	Bio     BiometricProvider

	Win        *mygo.Window
	SystemDark bool
	Prefs      MobilePrefs

	// Navigation & native motion
	ActiveTab     int
	ActiveToolTab int
	prevActiveTab int
	tabSlideDir   float32
	prevToolTab   int
	toolSlideDir  float32
	Splash        MobileSplashState
	ThemeWipe     MobileThemeWipeState

	// Assets loaded from SQLite
	Connections []core.Connection
	Folders     []core.Folder
	SSHKeys     []core.SSHKeyRecord
	KeyGroups   []core.SSHKeyGroup
	Forwards    []core.PortForwardRule
	Proxies     []core.ProxyConfig
	Snippets    []core.Snippet
	KnownHosts  []core.KnownHostRecord

	// Hosts filter, folders, quick connect & batch import
	HostSearch        string
	SelectedFolderID  string
	SelectedGroup     string
	SelectedTag       string
	FolderSheetOpen   bool
	FolderForm        FolderFormState
	MultiImport       MultiImportState
	QuickConnectOpen  bool
	QuickConnectInput string
	QuickConnectErr   string
	HostActionTarget  *core.Connection
	HostActionOpen    bool
	HostForm          HostFormState
	hostTestEpoch     uint64
	hostTestCancel    context.CancelFunc

	// Active SSH sessions & mobile terminal toolbar state
	Sessions             []*Session
	ActiveSessionID      string
	StickyCtrl           bool
	StickyAlt            bool
	TermSearchOpen       bool
	TermSearchQuery      string
	TermSnippetsOpen     bool
	TermMoreOpen         bool
	TermDisplaySheetOpen bool
	PendingPaste         PendingPasteState
	BroadcastEnabled     bool
	BroadcastTargets     map[string]bool
	BroadcastSheetOpen   bool
	TermCmdBarOpen       bool
	TermCmdInput         string
	TermCmdHistory       []string
	TermCmdHistIdx       int

	// SFTP & Remote Editor, Places, Search, Tail & Transfers
	SFTPFilter          string
	SFTPPathEditing     bool
	SFTPPathInput       string
	SFTPPlacesSheetOpen bool
	SFTPPlacesTab       int // 0: 收藏, 1: 常用, 2: 最近
	SFTPUploadMenuOpen  bool
	SFTPPlaces          map[string]SFTPDirectoryVisits
	sftpPlacesSaveMu    sync.Mutex
	sftpPlacesWriteMu   sync.Mutex
	sftpPlacesSaveSeq   uint64
	sftpPlacesPending   map[string]SFTPDirectoryVisits
	RemoteSearch        RemoteSearchState
	TailViewer          TailViewerState
	SFTPActionTarget    *mewosftp.FileEntry
	SFTPActionOpen      bool
	SFTPCreateOpen      bool
	SFTPCreateIsDir     bool
	SFTPCreateName      string
	SFTPRenameOpen      bool
	SFTPRenameFrom      string
	SFTPRenameTo        string
	SFTPChmodOpen       bool
	SFTPChmodPath       string
	SFTPChmodOctal      string
	RemoteEditor        RemoteEditorState
	TransfersSheet      bool
	TransfersMu         sync.Mutex
	Transfers           []*TransferTask

	// Tools modals, monitor history, process table, 8-tab server detail & key groups
	KeyForm            KeyFormState
	SelectedKeyGroupID string
	KeyGroupSheetOpen  bool
	KeyGroupForm       KeyGroupFormState
	KeyDetailOpen      bool
	KeyDetailID        string
	SnippetSearch      string
	SnippetFavOnly     bool
	SnippetCategory    string
	SnippetForm        SnippetFormState
	SnippetRun         SnippetRunModal
	ForwardForm        ForwardFormState
	ProxySheetOpen     bool
	ProxyForm          ProxyFormState
	KnownHostsOpen     bool
	HistoryExpanded    bool
	ProcessSearch      string
	ProcessSortIdx     int // 0: CPU, 1: 内存, 2: PID
	ProcessPage        int
	PendingEndProc     *monitor.Process
	PendingEndProcOpen bool
	DetailSheetOpen    bool
	DetailTab          int
	detailSlideDir     float32
	DetailPortFilter   string
	IPPurity           IPPurityState

	// Sync & Vault UI state
	SyncState                SyncUIState
	VaultState               VaultUIState
	syncEngine               *mewosync.Engine
	syncRemote               mewosync.RemoteProvider
	syncEpoch                uint64
	syncRefreshCancel        context.CancelFunc
	syncOpCancel             context.CancelFunc
	syncWorkerMu             sync.Mutex
	syncDevicesEpoch         uint64
	syncDevicesCancel        context.CancelFunc
	syncAutoCancel           context.CancelFunc
	syncAutoDone             chan struct{}
	syncAutoQueued           bool
	syncAutoIntervalOverride time.Duration
	appSuspended             bool

	// Settings search & custom accent input state
	SettingsSearch    string
	CustomAccentInput string

	// In-app Android updates & About
	UpdateState      UpdateUIState
	UpdateClient     *mobileupdate.Client
	APKInstaller     mobileupdate.APKInstaller
	appVersion       string
	updateEpoch      uint64
	updateCancel     context.CancelFunc
	updateFileMu     sync.Mutex
	updateCacheDir   string
	AboutLicenseOpen bool

	// Standalone tunnel SSH connections (keyed by rule ID)
	standaloneMu    sync.Mutex
	standaloneConns map[string]*mewossh.DialResult

	// Thread-safe view snapshot for background monitor & RPC goroutines
	viewSnapMu           sync.RWMutex
	snapActiveSessID     string
	snapActiveTab        int
	snapToolTab          int
	snapMonitorOn        bool
	snapTermConfig       termweb.TermConfigEvent
	snapBroadcastOn      bool
	snapBroadcastTargets []*Session

	// Serialized preference writer
	prefsSaveMu  sync.Mutex
	prefsWriteMu sync.Mutex
	prefsSaveSeq uint64
	prefsPending MobilePrefs

	// Blocking modal prompt FIFO queues with persistent sheet open flags
	hostKeyQueue      []*PendingHostKeyPrompt
	PendingHostKey    *PendingHostKeyPrompt
	hostKeySheetOpen  bool
	authQueue         []*PendingAuthPrompt
	PendingAuth       *PendingAuthPrompt
	authSheetOpen     bool
	conflictQueue     []*PendingConflictPrompt
	PendingConflict   *PendingConflictPrompt
	conflictSheetOpen bool

	// Transient toast notification
	Toast *ToastMessage

	// Testing hooks
	postUIMu           sync.Mutex
	onPostUI           func()
	postUITest         func(func())
	mobileAuthTimeout  time.Duration
	syncRefreshTimeout time.Duration
	openAuthURL        func(string) error
	openInAppCaptcha   func(geetest.Options, func(geetest.Result)) (*geetest.Session, error)
	readClipboard      func() string
	writeClipboard     func(string)
	lookupIPPurityFn   func(context.Context, string, bool) core.NetworkRouteInfo

	ctx       context.Context
	cancel    context.CancelFunc
	closed    atomic.Bool
	closeOnce sync.Once
}

// NewController initializes SQLite storage, unlocks/locks the envelope vault,
// loads persisted preferences and assets, and prepares the mobile workbench.
func NewController(ctx context.Context, dataDir string, termReg *termweb.Registry) (*Controller, error) {
	if dataDir == "" {
		return nil, errors.New("mobileapp: empty data directory")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "mewossh.db")
	st, err := storage.Open(ctx, dbPath)
	if err != nil {
		return nil, fmt.Errorf("打开本地数据库失败: %w", err)
	}
	if termReg == nil {
		termReg = termweb.NewRegistry()
	}

	appCtx, cancel := context.WithCancel(context.Background())
	prefs := loadMobilePrefs(ctx, st)
	c := &Controller{
		DataDir:           dataDir,
		Store:             st,
		Vault:             vault.New(),
		TermReg:           termReg,
		Tunnels:           tunnel.NewManager(),
		Bio:               nativeBiometricProvider{},
		UpdateClient:      mobileupdate.NewClient(),
		APKInstaller:      mobileupdate.NativeAPKInstaller{},
		updateCacheDir:    resolveUpdateCacheDir(dataDir),
		SystemDark:        true,
		Prefs:             prefs,
		CustomAccentInput: prefs.CustomAccentHex,
		standaloneConns:   make(map[string]*mewossh.DialResult),
		BroadcastTargets:  make(map[string]bool),
		TermCmdHistIdx:    -1,
		HistoryExpanded:   true,
		ctx:               appCtx,
		cancel:            cancel,
	}

	if err := c.initVault(ctx); err != nil {
		_ = st.Close()
		cancel()
		return nil, err
	}

	c.ReloadAllFromDB(ctx)
	c.LoadSyncState(ctx)
	c.loadUpdateState(ctx)
	c.loadSFTPPlaces(ctx)
	c.publishViewSnapshot()
	if !c.IsLockScreenVisible() {
		c.reconcileAutoSyncWatcher()
	}
	return c, nil
}

func (c *Controller) initVault(ctx context.Context) error {
	meta, exists, err := c.Store.LoadVaultMeta(ctx)
	if err != nil {
		return fmt.Errorf("读取保险箱配置失败: %w", err)
	}
	if !exists {
		created, err := c.Vault.InitDeviceMode(c.DataDir)
		if err != nil {
			return fmt.Errorf("初始化设备保险箱失败: %w", err)
		}
		if err := c.Store.SaveVaultMeta(ctx, created); err != nil {
			return fmt.Errorf("保存保险箱元数据失败: %w", err)
		}
		c.VaultState.Locked = false
		return nil
	}
	if meta.Mode == vault.ModeMasterPassword {
		c.VaultState.Locked = true
		return nil
	}
	if err := c.Vault.UnlockWithDevice(meta, c.DataDir); err != nil {
		// If no encrypted secrets exist yet (e.g. broken Android Keystore after reinstall),
		// auto-heal cleanly in place with zero data loss.
		if cnt, cntErr := c.Store.CountActiveSecrets(ctx); cntErr == nil && cnt == 0 {
			_ = vault.RemoveDeviceKEK(c.DataDir)
			if created, initErr := c.Vault.InitDeviceMode(c.DataDir); initErr == nil {
				if saveErr := c.Store.SaveVaultMeta(ctx, created); saveErr == nil {
					_ = c.Store.DeleteSyncWrappingKeyPreferences(ctx)
					c.VaultState.Locked = false
					c.VaultState.DeviceUnlockFailed = false
					if c.Prefs.RequireBioOnStart {
						c.VaultState.BioGateLocked = true
					}
					return nil
				}
			}
		}
		c.VaultState.Locked = true
		c.VaultState.DeviceUnlockFailed = true
		c.VaultState.UnlockError = vault.SanitizeLogText(err.Error())
		return nil
	}
	c.VaultState.Locked = false
	c.VaultState.DeviceUnlockFailed = false
	if c.Prefs.RequireBioOnStart {
		c.VaultState.BioGateLocked = true
	}
	return nil
}

// RetryDeviceUnlockAsync attempts to re-open the device-mode vault after a transient keystore error.
func (c *Controller) RetryDeviceUnlockAsync() {
	if c.VaultState.UnlockBusy {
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
		err = c.Vault.UnlockWithDevice(meta, c.DataDir)
		c.PostUI(func() {
			c.VaultState.UnlockBusy = false
			if err != nil {
				c.VaultState.UnlockError = vault.SanitizeLogText(err.Error())
				return
			}
			c.VaultState.Locked = false
			c.VaultState.DeviceUnlockFailed = false
			c.VaultState.DeviceResetConfirm = false
			c.VaultState.UnlockError = ""
			c.LoadSyncState(c.ctx)
			c.RefreshSyncStatusAsync()
			c.onVaultUnlocked()
			c.Notify("设备保险箱已解锁", false)
		})
	}()
}

// ResetBrokenDeviceVaultAsync rebuilds an unrecoverable device-mode vault after clearing
// undecryptable local secret blobs while preserving host lists, snippets, and settings.
func (c *Controller) ResetBrokenDeviceVaultAsync() {
	if c.VaultState.UnlockBusy {
		return
	}
	c.VaultState.UnlockBusy = true
	c.VaultState.UnlockError = ""
	go func() {
		if err := c.Store.ResetUnreadableLocalSecrets(c.ctx); err != nil {
			c.PostUI(func() {
				c.VaultState.UnlockBusy = false
				c.VaultState.UnlockError = "重置本地凭据失败：" + vault.SanitizeLogText(err.Error())
			})
			return
		}
		var cfg mewosync.SyncConfig
		if found, err := c.Store.GetPreference(c.ctx, mewosync.ConfigPreferenceKey, &cfg); err == nil && found {
			cfg.MewoCloud.AccessTokenSecretID = ""
			cfg.MewoCloud.RefreshTokenSecretID = ""
			cfg.S3.SecretID = ""
			cfg.WebDAV.SecretID = ""
			_ = c.Store.SetPreference(c.ctx, mewosync.ConfigPreferenceKey, cfg)
		}
		_ = vault.RemoveDeviceKEK(c.DataDir)
		created, err := c.Vault.InitDeviceMode(c.DataDir)
		if err == nil {
			err = c.Store.SaveVaultMeta(c.ctx, created)
		}
		c.PostUI(func() {
			c.VaultState.UnlockBusy = false
			if err != nil {
				c.VaultState.UnlockError = "重建设备保险箱失败：" + vault.SanitizeLogText(err.Error())
				return
			}
			c.VaultState.Locked = false
			c.VaultState.DeviceUnlockFailed = false
			c.VaultState.DeviceResetConfirm = false
			c.VaultState.UnlockError = ""
			c.ReloadAllFromDB(c.ctx)
			c.LoadSyncState(c.ctx)
			c.onVaultUnlocked()
			c.Notify("已重置本地设备保险箱", false)
		})
	}()
}

// AttachWindow binds the host mygo.Window used for UI dispatch and WebViews.
func (c *Controller) AttachWindow(win *mygo.Window) {
	c.Win = win
	c.SyncSystemBars()
}

// SyncSystemBars aligns Android status and navigation bar icon contrast with the active theme.
func (c *Controller) SyncSystemBars() {
	if c.Win == nil {
		return
	}
	if c.EffectiveDark() {
		mygo.SystemBars.SetStyle(mygo.BarStyleLight)
	} else {
		mygo.SystemBars.SetStyle(mygo.BarStyleDark)
	}
}

// PostUI schedules fn onto the UI goroutine safely. Callbacks arriving after
// Close or window destruction are dropped instead of running off-thread.
func (c *Controller) PostUI(fn func()) {
	_ = c.postUI(fn)
}

func (c *Controller) postUI(fn func()) bool {
	if fn == nil || c.closed.Load() {
		return false
	}
	if c.Win != nil {
		if c.Win.IsDestroyed() {
			return false
		}
		c.Win.Update(func() {
			if !c.closed.Load() {
				fn()
			}
		})
		return true
	}
	c.postUIMu.Lock()
	testDispatch := c.postUITest
	if testDispatch != nil {
		cb := c.onPostUI
		c.postUIMu.Unlock()
		testDispatch(func() {
			if !c.closed.Load() {
				fn()
			}
			if cb != nil {
				cb()
			}
		})
		return true
	}
	if !c.closed.Load() {
		fn()
	}
	cb := c.onPostUI
	c.postUIMu.Unlock()
	if cb != nil {
		cb()
	}
	return true
}

// Invalidate triggers a window repaint when attached.
func (c *Controller) Invalidate() {
	if c.Win != nil && !c.Win.IsDestroyed() {
		c.Win.Invalidate()
	}
}

// SwitchTab changes the active bottom navigation tab and computes directional slide polarity.
func (c *Controller) SwitchTab(tab int) {
	if tab == c.ActiveTab {
		return
	}
	if tab > c.ActiveTab {
		c.tabSlideDir = 1
	} else {
		c.tabSlideDir = -1
	}
	c.prevActiveTab = c.ActiveTab
	c.ActiveTab = tab
	c.publishViewSnapshot()
}

// SwitchToolTab changes the active tool sub-tab and computes directional slide polarity.
func (c *Controller) SwitchToolTab(sub int) {
	if sub == c.ActiveToolTab {
		return
	}
	if sub > c.ActiveToolTab {
		c.toolSlideDir = 1
	} else {
		c.toolSlideDir = -1
	}
	c.prevToolTab = c.ActiveToolTab
	c.ActiveToolTab = sub
	c.publishViewSnapshot()
}

// SetSystemDark updates the OS dark-mode flag and syncs active xterm.js themes.
func (c *Controller) SetSystemDark(dark bool) {
	prevDark := c.EffectiveDark()
	prevPalette := c.ActivePalette()
	c.SystemDark = dark
	nextDark := c.EffectiveDark()
	if prevDark != nextDark {
		c.ThemeWipe.Trigger(prevPalette, nextDark, false)
	}
	c.publishViewSnapshot()
	c.syncTerminalTheme()
	c.SyncSystemBars()
	c.Invalidate()
}

// EffectiveDark returns whether dark mode is currently active.
func (c *Controller) EffectiveDark() bool {
	if c.Prefs.FollowSystemTheme {
		return c.SystemDark
	}
	return c.Prefs.Dark
}

// ActivePalette returns the current theme palette matching desktop MewoSSH.
func (c *Controller) ActivePalette() theme.Palette {
	p := theme.WorkspacePalette(c.EffectiveDark(), c.Prefs.ColorScheme)
	if col, ok := parseHexColor(c.Prefs.CustomAccentHex); ok {
		p = p.WithCustomAccent(col)
	}
	return p
}

// BackgroundHex returns the hex background color for window chrome initialization.
func (c *Controller) BackgroundHex() string {
	return hexColor(c.ActivePalette().Chassis)
}

// SavePrefs persists preferences to SQLite in order and updates live components.
func (c *Controller) SavePrefs() {
	c.Prefs.normalize()
	c.publishViewSnapshot()

	c.prefsSaveMu.Lock()
	c.prefsSaveSeq++
	seq := c.prefsSaveSeq
	c.prefsPending = c.Prefs
	c.prefsSaveMu.Unlock()

	go func(targetSeq uint64) {
		c.prefsWriteMu.Lock()
		defer c.prefsWriteMu.Unlock()
		if c.closed.Load() {
			return
		}
		c.prefsSaveMu.Lock()
		if targetSeq != c.prefsSaveSeq {
			c.prefsSaveMu.Unlock()
			return
		}
		latest := c.prefsPending
		c.prefsSaveMu.Unlock()
		_ = saveMobilePrefs(c.ctx, c.Store, latest)
	}(seq)
	c.syncTerminalTheme()
	c.SyncSystemBars()
	c.Invalidate()
}

func (c *Controller) publishViewSnapshot() {
	cfg := TerminalConfigForPrefs(c.ActivePalette(), c.Prefs)
	var bcTargets []*Session
	if c.BroadcastEnabled && len(c.BroadcastTargets) > 0 {
		for _, s := range c.Sessions {
			if s.State == SessionConnected && c.BroadcastTargets[s.ID] {
				bcTargets = append(bcTargets, s)
			}
		}
	}
	c.viewSnapMu.Lock()
	c.snapActiveSessID = c.ActiveSessionID
	c.snapActiveTab = c.ActiveTab
	c.snapToolTab = c.ActiveToolTab
	c.snapMonitorOn = c.Prefs.MonitorEnabled
	c.snapTermConfig = cfg
	c.snapBroadcastOn = c.BroadcastEnabled && len(bcTargets) > 0
	c.snapBroadcastTargets = bcTargets
	c.viewSnapMu.Unlock()
}

func (c *Controller) readBroadcastTargets() []*Session {
	c.viewSnapMu.RLock()
	defer c.viewSnapMu.RUnlock()
	if !c.snapBroadcastOn || len(c.snapBroadcastTargets) == 0 {
		return nil
	}
	return append([]*Session(nil), c.snapBroadcastTargets...)
}

func (c *Controller) readViewSnapshot() (activeSessID string, tab, toolTab int, monitorOn bool) {
	c.viewSnapMu.RLock()
	defer c.viewSnapMu.RUnlock()
	return c.snapActiveSessID, c.snapActiveTab, c.snapToolTab, c.snapMonitorOn
}

func (c *Controller) readTermConfigSnapshot() termweb.TermConfigEvent {
	c.viewSnapMu.RLock()
	defer c.viewSnapMu.RUnlock()
	return c.snapTermConfig
}

type dialAssetsSnapshot struct {
	connections []core.Connection
	sshKeys     []core.SSHKeyRecord
	proxies     []core.ProxyConfig
}

func (c *Controller) snapshotDialAssets() dialAssetsSnapshot {
	return dialAssetsSnapshot{
		connections: append([]core.Connection(nil), c.Connections...),
		sshKeys:     append([]core.SSHKeyRecord(nil), c.SSHKeys...),
		proxies:     append([]core.ProxyConfig(nil), c.Proxies...),
	}
}

func (c *Controller) syncTerminalTheme() {
	cfg := TerminalConfigForPrefs(c.ActivePalette(), c.Prefs)
	bg := cfg.Theme.Background
	if bg == "" {
		bg = hexColor(TerminalViewportColor(c.ActivePalette(), c.Prefs))
	}
	for _, s := range c.Sessions {
		if s.WebView != nil && !s.WebView.IsDestroyed() {
			_ = s.WebView.SetBackgroundColor(bg)
		}
	}
	if c.TermReg == nil {
		return
	}
	c.TermReg.BroadcastConfig(cfg)
}

func (c *Controller) clearSensitiveUIState() {
	c.cancelHostFormTest()
	c.HostForm.PasswordInput = ""
	c.HostForm.TOTPSeedInput = ""
	c.MultiImport.PasteText = ""
	c.KeyForm.RawPrivate = ""
	c.KeyForm.Passphrase = ""
	c.ProxyForm.Password = ""
	c.SyncState.AuthPassword = ""
	c.SyncState.AuthConfirmPass = ""
	c.SyncState.AuthCode = ""
	c.CancelMobileCaptcha()
	c.SyncState.S3SecretKey = ""
	c.SyncState.WebDAVPass = ""
	c.VaultState.UnlockPassInput = ""
	c.VaultState.NewMasterPass = ""
	c.VaultState.ConfirmMasterPass = ""
	c.VaultState.CurrentMasterPass = ""
	c.VaultState.BackupPassphrase = ""
}

// Notify shows a short toast banner at the top of the screen.
func (c *Controller) Notify(msg string, isErr bool) {
	clean := strings.TrimSpace(vault.SanitizeLogText(msg))
	if clean == "" {
		return
	}
	c.Toast = &ToastMessage{
		Text:    clean,
		IsError: isErr,
		Until:   time.Now().Add(3200 * time.Millisecond),
	}
	if c.Prefs.HapticsEnabled {
		if isErr {
			mygo.Haptics.Error()
		} else {
			mygo.Haptics.Light()
		}
	}
	c.Invalidate()
	go func(shown *ToastMessage) {
		timer := time.NewTimer(3300 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			c.PostUI(func() {
				if c.Toast == shown {
					c.Toast = nil
				}
			})
		case <-c.ctx.Done():
			return
		}
	}(c.Toast)
}

// MaskText applies global privacy masking to endpoints, IPs, and usernames.
func (c *Controller) MaskText(raw string, usernames ...string) string {
	return vault.RedactDisplay(raw, c.Prefs.PrivacyMask, usernames...)
}

// MaskEndpoint formats user@host:port while honoring PrivacyMask.
func (c *Controller) MaskEndpoint(conn core.Connection) string {
	port := conn.Port
	if port <= 0 {
		port = 22
	}
	user := strings.TrimSpace(conn.Username)
	host := strings.TrimSpace(conn.Host)
	ep := fmt.Sprintf("%s:%d", host, port)
	if user != "" {
		ep = user + "@" + ep
	}
	return c.MaskText(ep, user)
}

// ReloadAllFromDB refreshes all in-memory asset lists from SQLite.
func (c *Controller) ReloadAllFromDB(ctx context.Context) {
	if c.Store == nil {
		return
	}
	if conns, err := c.Store.ListConnections(ctx); err == nil {
		c.Connections = conns
	}
	if folders, err := c.Store.ListFolders(ctx); err == nil {
		c.Folders = folders
	}
	if keys, err := c.Store.ListSSHKeys(ctx); err == nil {
		c.SSHKeys = keys
	}
	if groups, err := c.Store.ListSSHKeyGroups(ctx); err == nil {
		c.KeyGroups = groups
	}
	if fwds, err := c.Store.ListPortForwards(ctx); err == nil {
		c.Forwards = fwds
	}
	if proxies, err := c.Store.ListProxies(ctx); err == nil {
		c.Proxies = proxies
	}
	if snips, err := c.Store.ListSnippets(ctx); err == nil {
		c.Snippets = snips
	}
	if known, err := c.Store.ListKnownHosts(ctx); err == nil {
		c.KnownHosts = known
	}
}

// ActiveSession returns the currently selected SSH session or nil.
func (c *Controller) ActiveSession() *Session {
	for _, s := range c.Sessions {
		if s.ID == c.ActiveSessionID {
			return s
		}
	}
	if len(c.Sessions) > 0 {
		c.ActiveSessionID = c.Sessions[0].ID
		return c.Sessions[0]
	}
	return nil
}

// SessionByID finds a session by ID.
func (c *Controller) SessionByID(id string) *Session {
	for _, s := range c.Sessions {
		if s.ID == id {
			return s
		}
	}
	return nil
}

// IsLockScreenVisible reports whether the app must show the lock overlay.
func (c *Controller) IsLockScreenVisible() bool {
	return c.VaultState.Locked || c.VaultState.BioGateLocked
}

// OnAppSuspend marks activity time when Android moves the app to background
// and pauses foreground auto-sync watchers without blocking the UI thread.
func (c *Controller) OnAppSuspend() {
	c.appSuspended = true
	c.stopAutoSyncWatcher(false)
	c.Vault.TouchActivity()
}

// OnAppResume enforces idle master-password lock or biometric foreground gate,
// resumes pending APK installs after permission grant, restores foreground
// auto-sync watchers, and runs periodic update checks.
func (c *Controller) OnAppResume(elapsed time.Duration) {
	c.appSuspended = false
	if c.Vault.Mode() == vault.ModeMasterPassword && c.Prefs.IdleLockMinutes > 0 {
		if elapsed >= time.Duration(c.Prefs.IdleLockMinutes)*time.Minute ||
			c.Vault.CheckIdleTimeout(time.Duration(c.Prefs.IdleLockMinutes)*time.Minute) {
			c.Vault.Lock()
			c.VaultState.Locked = true
			c.syncVaultLocked()
			c.onVaultLockedUpdate()
			c.clearSensitiveUIState()
		}
	} else if c.Prefs.RequireBioOnStart && c.VaultState.BioAvailable && elapsed >= 30*time.Second {
		c.VaultState.BioGateLocked = true
		c.syncVaultLocked()
		c.onVaultLockedUpdate()
		c.clearSensitiveUIState()
	}
	if !c.IsLockScreenVisible() {
		c.reconcileAutoSyncWatcher()
		if c.UpdateState.Phase == UpdateNeedPermission {
			c.resumePendingInstallPermissionAsync()
		}
		if elapsed >= time.Hour && c.Prefs.AutoCheckUpdates {
			c.AutoCheckUpdatesAsync()
		}
	}
	c.Invalidate()
}

// OnAppActivate handles Android window focus return, resuming pending APK
// installation if the user just returned from unknown-sources settings.
func (c *Controller) OnAppActivate() {
	if !c.IsLockScreenVisible() && c.UpdateState.Phase == UpdateNeedPermission {
		c.resumePendingInstallPermissionAsync()
	}
	c.Invalidate()
}

// Close releases all SSH sessions, tunnels, timers, and the SQLite store.
func (c *Controller) Close() {
	c.closeOnce.Do(func() {
		c.closed.Store(true)
		if c.hostTestCancel != nil {
			c.hostTestCancel()
			c.hostTestCancel = nil
		}
		c.StopRemoteSearch()
		c.CloseTailViewer()
		c.StopIPPurityLookup()
		c.cancelSyncDevices()
		c.cancelUpdateOp()
		c.cancel()
		c.syncVaultLocked()
		c.stopAutoSyncWatcher(true)
		c.clearSensitiveUIState()
		for _, s := range c.Sessions {
			c.cleanupSessionResources(s)
		}
		c.Sessions = nil
		if c.Tunnels != nil {
			c.Tunnels.StopAll()
		}
		c.standaloneMu.Lock()
		for id, dr := range c.standaloneConns {
			if dr != nil {
				_ = dr.CloseAll()
			}
			delete(c.standaloneConns, id)
		}
		c.standaloneMu.Unlock()

		c.TransfersMu.Lock()
		for _, tr := range c.Transfers {
			if tr.cancel != nil {
				tr.cancel(context.Canceled)
			}
		}
		c.TransfersMu.Unlock()

		if c.Vault != nil {
			c.Vault.Lock()
		}
		if c.Store != nil {
			_ = c.Store.Close()
		}
	})
}
