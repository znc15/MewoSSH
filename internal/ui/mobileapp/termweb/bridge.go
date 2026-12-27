package termweb

import (
	"context"
	"encoding/base64"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
)

const (
	defaultRingCapacity = 128 * 1024 // 128 KiB per session for instant replay on WebView reload
	flushInterval       = 12 * time.Millisecond
	flushChunkBytes     = 16 * 1024
)

// TermOutputEvent streams batched terminal output bytes (base64) to a WebView page.
type TermOutputEvent struct {
	SID  string `json:"sid"`
	Data string `json:"data"`
}

// TermTheme mirrors xterm.js ITheme fields.
type TermTheme struct {
	Background          string `json:"background,omitempty"`
	Foreground          string `json:"foreground,omitempty"`
	Cursor              string `json:"cursor,omitempty"`
	CursorAccent        string `json:"cursorAccent,omitempty"`
	SelectionBackground string `json:"selectionBackground,omitempty"`
	Black               string `json:"black,omitempty"`
	Red                 string `json:"red,omitempty"`
	Green               string `json:"green,omitempty"`
	Yellow              string `json:"yellow,omitempty"`
	Blue                string `json:"blue,omitempty"`
	Magenta             string `json:"magenta,omitempty"`
	Cyan                string `json:"cyan,omitempty"`
	White               string `json:"white,omitempty"`
	BrightBlack         string `json:"brightBlack,omitempty"`
	BrightRed           string `json:"brightRed,omitempty"`
	BrightGreen         string `json:"brightGreen,omitempty"`
	BrightYellow        string `json:"brightYellow,omitempty"`
	BrightBlue          string `json:"brightBlue,omitempty"`
	BrightMagenta       string `json:"brightMagenta,omitempty"`
	BrightCyan          string `json:"brightCyan,omitempty"`
	BrightWhite         string `json:"brightWhite,omitempty"`
}

// TermConfigEvent updates xterm.js typography, layout, cursor, scrollback, and theme palette.
type TermConfigEvent struct {
	SID           string    `json:"sid"`
	FontFamily    string    `json:"fontFamily,omitempty"`
	FontSize      int       `json:"fontSize,omitempty"`
	LineHeight    float64   `json:"lineHeight,omitempty"`
	LetterSpacing *float64  `json:"letterSpacing,omitempty"`
	PaddingX      *int      `json:"paddingX,omitempty"`
	PaddingY      *int      `json:"paddingY,omitempty"`
	CursorStyle   string    `json:"cursorStyle,omitempty"`
	CursorBlink   *bool     `json:"cursorBlink,omitempty"`
	Scrollback    int       `json:"scrollback,omitempty"`
	Theme         TermTheme `json:"theme,omitempty"`
}

// TermCommandEvent instructs the xterm.js page to perform a UI/terminal action.
type TermCommandEvent struct {
	SID         string `json:"sid"`
	Op          string `json:"op"`
	Ctrl        bool   `json:"ctrl,omitempty"`
	Alt         bool   `json:"alt,omitempty"`
	Query       string `json:"query,omitempty"`
	Incremental bool   `json:"incremental,omitempty"`
}

var (
	evTermOut    = mygo.NewEvent[TermOutputEvent]("mewo:term:out")
	evTermConfig = mygo.NewEvent[TermConfigEvent]("mewo:term:config")
	evTermCmd    = mygo.NewEvent[TermCommandEvent]("mewo:term:cmd")
)

// SessionHooks receives events originating from the xterm.js WebView for one session.
type SessionHooks struct {
	OnInput          func(data []byte)
	OnResize         func(cols, rows int)
	OnCWD            func(dir string)
	OnTitle          func(title string)
	OnOpenURL        func(rawURL string)
	OnClearModifiers func()
	OnFontSize       func(size int)
	OnCopy           func(text string)
	OnSearchResults  func(index, count int)
	InitialConfig    func() TermConfigEvent
}

// ringBuffer stores the most recent cap bytes of terminal output.
type ringBuffer struct {
	buf  []byte
	cap  int
	pos  int
	full bool
}

func newRingBuffer(capacity int) *ringBuffer {
	if capacity <= 0 {
		capacity = defaultRingCapacity
	}
	return &ringBuffer{buf: make([]byte, capacity), cap: capacity}
}

func (r *ringBuffer) Write(p []byte) {
	if len(p) == 0 {
		return
	}
	if len(p) >= r.cap {
		copy(r.buf, p[len(p)-r.cap:])
		r.pos = 0
		r.full = true
		return
	}
	n := copy(r.buf[r.pos:], p)
	if n < len(p) {
		copy(r.buf, p[n:])
		r.pos = len(p) - n
		r.full = true
		return
	}
	r.pos += n
	if r.pos >= r.cap {
		r.pos = 0
		r.full = true
	}
}

func (r *ringBuffer) Bytes() []byte {
	if !r.full {
		out := make([]byte, r.pos)
		copy(out, r.buf[:r.pos])
		return out
	}
	out := make([]byte, r.cap)
	n := copy(out, r.buf[r.pos:])
	copy(out[n:], r.buf[:r.pos])
	return out
}

func (r *ringBuffer) Reset() {
	r.pos = 0
	r.full = false
}

// SessionBridge bridges one SSH session's byte stream to its xterm.js WebView page.
// emitMu strictly serializes ordered byte delivery (replay -> chunks) to xterm.js.
type SessionBridge struct {
	sid   string
	hooks SessionHooks

	mu       sync.Mutex
	emitMu   sync.Mutex
	page     *mygo.Page
	ready    bool
	closed   bool
	ring     *ringBuffer
	pending  []byte
	timer    *time.Timer
	emitOut  func(page *mygo.Page, ev TermOutputEvent)
	emitCfg  func(page *mygo.Page, ev TermConfigEvent)
	emitCmd  func(page *mygo.Page, ev TermCommandEvent)
	lastCols int
	lastRows int
}

// AttachPage associates a mygo WebView page with this session bridge.
func (s *SessionBridge) AttachPage(page *mygo.Page) {
	s.mu.Lock()
	if !s.closed {
		s.page = page
		s.ready = false
	}
	s.mu.Unlock()
}

// WriteOutput buffers remote terminal output and flushes it in coalesced, ordered batches.
func (s *SessionBridge) WriteOutput(p []byte) {
	if len(p) == 0 {
		return
	}
	s.emitMu.Lock()
	defer s.emitMu.Unlock()

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.ring.Write(p)
	if !s.ready || s.page == nil {
		s.mu.Unlock()
		return
	}
	s.pending = append(s.pending, p...)
	if len(s.pending) >= flushChunkBytes {
		page, data := s.page, s.takePendingLocked()
		s.mu.Unlock()
		s.deliverOutputLocked(page, data)
		return
	}
	if s.timer == nil {
		s.timer = time.AfterFunc(flushInterval, s.flush)
	}
	s.mu.Unlock()
}

func (s *SessionBridge) takePendingLocked() []byte {
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	data := s.pending
	s.pending = nil
	return data
}

func (s *SessionBridge) flush() {
	s.emitMu.Lock()
	defer s.emitMu.Unlock()

	s.mu.Lock()
	if s.closed || !s.ready || s.page == nil || len(s.pending) == 0 {
		s.timer = nil
		s.mu.Unlock()
		return
	}
	page, data := s.page, s.takePendingLocked()
	s.mu.Unlock()
	s.deliverOutputLocked(page, data)
}

func (s *SessionBridge) deliverOutputLocked(page *mygo.Page, data []byte) {
	if page == nil || len(data) == 0 {
		return
	}
	ev := TermOutputEvent{
		SID:  s.sid,
		Data: base64.StdEncoding.EncodeToString(data),
	}
	if s.emitOut != nil {
		s.emitOut(page, ev)
		return
	}
	evTermOut.EmitPage(page, ev)
}

// SetConfigEmitter overrides the WebView config event emitter (used by tests).
func (s *SessionBridge) SetConfigEmitter(fn func(page *mygo.Page, ev TermConfigEvent)) {
	s.mu.Lock()
	s.emitCfg = fn
	s.mu.Unlock()
}

// SendConfig pushes updated font size and theme colors to the WebView.
func (s *SessionBridge) SendConfig(cfg TermConfigEvent) {
	cfg.SID = s.sid
	s.mu.Lock()
	page, ready, emitCfg := s.page, s.ready && !s.closed, s.emitCfg
	s.mu.Unlock()
	if !ready || page == nil {
		return
	}
	if emitCfg != nil {
		emitCfg(page, cfg)
		return
	}
	evTermConfig.EmitPage(page, cfg)
}

// SendCommand dispatches a control command to xterm.js.
func (s *SessionBridge) SendCommand(cmd TermCommandEvent) {
	cmd.SID = s.sid
	s.mu.Lock()
	page, ready := s.page, s.ready && !s.closed
	s.mu.Unlock()
	if !ready || page == nil {
		return
	}
	if s.emitCmd != nil {
		s.emitCmd(page, cmd)
		return
	}
	evTermCmd.EmitPage(page, cmd)
}

// Size returns the last reported xterm.js grid size.
func (s *SessionBridge) Size() (cols, rows int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.lastCols, s.lastRows
}

// SnapshotBytes returns the raw buffered output currently retained for replay.
func (s *SessionBridge) SnapshotBytes() []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ring.Bytes()
}

// ClearBuffer resets the replay ring buffer and instructs xterm.js to clear.
func (s *SessionBridge) ClearBuffer() {
	s.emitMu.Lock()
	s.mu.Lock()
	s.ring.Reset()
	s.pending = nil
	s.mu.Unlock()
	s.emitMu.Unlock()
	s.SendCommand(TermCommandEvent{Op: "clear"})
}

// Close stops timers and detaches the page permanently.
func (s *SessionBridge) Close() {
	s.mu.Lock()
	s.closed = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer = nil
	}
	s.pending = nil
	s.page = nil
	s.ready = false
	s.mu.Unlock()
}

func (s *SessionBridge) ownedBy(caller *mygo.Page) bool {
	if caller == nil {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	return s.page == nil || s.page == caller
}

// Registry tracks active mobile terminal bridges in Go without exposing
// non-JSON-serializable methods to mygo.Bind.
type Registry struct {
	mu       sync.RWMutex
	sessions map[string]*SessionBridge
}

// NewRegistry creates a new mobile terminal session registry.
func NewRegistry() *Registry {
	return &Registry{sessions: make(map[string]*SessionBridge)}
}

// RPC returns the JSON-safe service object to register with mygo.BindAs("MobileTerm", reg.RPC()).
func (r *Registry) RPC() *MobileTerm {
	return &MobileTerm{reg: r}
}

// Register creates and registers a SessionBridge for sid.
func (r *Registry) Register(sid string, hooks SessionHooks) *SessionBridge {
	sb := &SessionBridge{
		sid:      sid,
		hooks:    hooks,
		ring:     newRingBuffer(defaultRingCapacity),
		lastCols: 80,
		lastRows: 24,
	}
	r.mu.Lock()
	if prev := r.sessions[sid]; prev != nil {
		prev.Close()
	}
	r.sessions[sid] = sb
	r.mu.Unlock()
	return sb
}

// Unregister closes and removes the SessionBridge for sid.
func (r *Registry) Unregister(sid string) {
	r.mu.Lock()
	sb := r.sessions[sid]
	delete(r.sessions, sid)
	r.mu.Unlock()
	if sb != nil {
		sb.Close()
	}
}

// Session looks up a registered SessionBridge by ID.
func (r *Registry) Session(sid string) *SessionBridge {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.sessions[sid]
}

// BroadcastConfig pushes updated theme/font settings to all active terminals.
func (r *Registry) BroadcastConfig(cfg TermConfigEvent) {
	r.mu.RLock()
	list := make([]*SessionBridge, 0, len(r.sessions))
	for _, sb := range r.sessions {
		list = append(list, sb)
	}
	r.mu.RUnlock()
	for _, sb := range list {
		sb.SendConfig(cfg)
	}
}

// MobileTerm exposes only JSON-safe RPC methods to embedded xterm.js WebViews
// via mygo.BindAs("MobileTerm", reg.RPC()).
type MobileTerm struct {
	reg *Registry
}

func (m *MobileTerm) sessionFor(ctx context.Context, sid string) *SessionBridge {
	sb := m.reg.Session(sid)
	if sb == nil || !sb.ownedBy(mygo.CallerPage(ctx)) {
		return nil
	}
	return sb
}

// Ready is called by xterm.js once DOM & event listeners are mounted.
func (m *MobileTerm) Ready(ctx context.Context, sid string, cols, rows int) {
	sb := m.sessionFor(ctx, sid)
	if sb == nil {
		return
	}
	page := mygo.CallerPage(ctx)

	sb.emitMu.Lock()
	sb.mu.Lock()
	if sb.closed {
		sb.mu.Unlock()
		sb.emitMu.Unlock()
		return
	}
	if page != nil && sb.page == nil {
		sb.page = page
	}
	if cols > 0 && rows > 0 {
		sb.lastCols, sb.lastRows = cols, rows
	}
	targetPage := sb.page
	replay := sb.ring.Bytes()
	sb.pending = nil
	if sb.timer != nil {
		sb.timer.Stop()
		sb.timer = nil
	}
	sb.ready = true
	sb.mu.Unlock()

	if sb.hooks.InitialConfig != nil && targetPage != nil {
		sb.SendConfig(sb.hooks.InitialConfig())
	}
	if len(replay) > 0 && targetPage != nil {
		sb.deliverOutputLocked(targetPage, replay)
	}
	sb.emitMu.Unlock()

	if cols > 0 && rows > 0 && sb.hooks.OnResize != nil {
		sb.hooks.OnResize(cols, rows)
	}
}

// Send forwards base64-encoded user keystrokes from xterm.js to the SSH PTY.
func (m *MobileTerm) Send(ctx context.Context, sid string, b64 string) {
	sb := m.sessionFor(ctx, sid)
	if sb == nil || sb.hooks.OnInput == nil || b64 == "" {
		return
	}
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil || len(data) == 0 {
		return
	}
	sb.hooks.OnInput(data)
}

// Resize reports terminal grid changes after FitAddon recalculation.
func (m *MobileTerm) Resize(ctx context.Context, sid string, cols, rows int) {
	if cols <= 0 || rows <= 0 {
		return
	}
	sb := m.sessionFor(ctx, sid)
	if sb == nil {
		return
	}
	sb.mu.Lock()
	sb.lastCols, sb.lastRows = cols, rows
	sb.mu.Unlock()
	if sb.hooks.OnResize != nil {
		sb.hooks.OnResize(cols, rows)
	}
}

// CWD reports OSC 7 working directory updates from the remote shell.
func (m *MobileTerm) CWD(ctx context.Context, sid string, dir string) {
	sb := m.sessionFor(ctx, sid)
	if sb == nil || sb.hooks.OnCWD == nil {
		return
	}
	dir = strings.TrimSpace(dir)
	if dir != "" {
		sb.hooks.OnCWD(dir)
	}
}

// Title reports OSC 0/2 terminal title updates.
func (m *MobileTerm) Title(ctx context.Context, sid string, title string) {
	sb := m.sessionFor(ctx, sid)
	if sb == nil || sb.hooks.OnTitle == nil {
		return
	}
	sb.hooks.OnTitle(strings.TrimSpace(title))
}

// OpenURL handles clicked hyperlinks, restricting schemes to http/https with non-empty host.
func (m *MobileTerm) OpenURL(ctx context.Context, sid string, rawURL string) {
	sb := m.sessionFor(ctx, sid)
	if sb == nil || sb.hooks.OnOpenURL == nil {
		return
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return
	}
	sb.hooks.OnOpenURL(u.String())
}

// ClearModifiers notifies native UI when a sticky Ctrl/Alt press was consumed.
func (m *MobileTerm) ClearModifiers(ctx context.Context, sid string) {
	sb := m.sessionFor(ctx, sid)
	if sb == nil || sb.hooks.OnClearModifiers == nil {
		return
	}
	sb.hooks.OnClearModifiers()
}

// FontSizeChanged persists pinch-to-zoom font changes initiated in WebView.
func (m *MobileTerm) FontSizeChanged(ctx context.Context, sid string, size int) {
	if size < 10 || size > 24 {
		return
	}
	sb := m.sessionFor(ctx, sid)
	if sb == nil || sb.hooks.OnFontSize == nil {
		return
	}
	sb.hooks.OnFontSize(size)
}

// CopyResult delivers selected terminal text back to native clipboard handling.
func (m *MobileTerm) CopyResult(ctx context.Context, sid string, text string) {
	sb := m.sessionFor(ctx, sid)
	if sb == nil || sb.hooks.OnCopy == nil {
		return
	}
	sb.hooks.OnCopy(text)
}

// SearchResults delivers active match index (0-based or -1) and total match count from SearchAddon.
func (m *MobileTerm) SearchResults(ctx context.Context, sid string, index, count int) {
	sb := m.sessionFor(ctx, sid)
	if sb == nil || sb.hooks.OnSearchResults == nil {
		return
	}
	if count < 0 {
		count = 0
	}
	if index < -1 {
		index = -1
	}
	sb.hooks.OnSearchResults(index, count)
}
