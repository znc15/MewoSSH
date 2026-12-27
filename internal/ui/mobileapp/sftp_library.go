package mobileapp

import (
	"context"
	"errors"
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"mewossh/internal/ai/safety"
	"mewossh/internal/filesearch"
	mewosftp "mewossh/internal/sftp"
	"mewossh/internal/ui/theme"
	"mewossh/internal/vault"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/ui"
)

const (
	mobileSFTPPlacesKey = "mewossh.mobile.sftp_places"
	maxSFTPRecentPlaces = 40

	tailMaxLines     = 2000
	tailMaxBytes     = 512 << 10
	tailMaxLineBytes = 4096
)

// SFTPDirectoryVisits mirrors desktop library.go directoryVisits semantics per connection.
type SFTPDirectoryVisits struct {
	Favorites []string       `json:"favorites,omitempty"`
	Recent    []string       `json:"recent,omitempty"`
	Counts    map[string]int `json:"counts,omitempty"`
}

// Frequent returns up to 8 most frequently visited directories sorted descending by visit count.
func (v SFTPDirectoryVisits) Frequent() []string {
	rows := slices.Clone(v.Recent)
	slices.SortStableFunc(rows, func(a, b string) int {
		return v.Counts[b] - v.Counts[a]
	})
	if len(rows) > 8 {
		rows = rows[:8]
	}
	return rows
}

// IsFavorite reports whether cleaned dir is bookmarked.
func (v SFTPDirectoryVisits) IsFavorite(dir string) bool {
	if dir == "" {
		return false
	}
	return slices.Contains(v.Favorites, path.Clean(dir))
}

func cloneSFTPPlacesMap(src map[string]SFTPDirectoryVisits) map[string]SFTPDirectoryVisits {
	out := make(map[string]SFTPDirectoryVisits, len(src))
	for k, v := range src {
		out[k] = SFTPDirectoryVisits{
			Favorites: slices.Clone(v.Favorites),
			Recent:    slices.Clone(v.Recent),
			Counts:    maps.Clone(v.Counts),
		}
	}
	return out
}

func (c *Controller) loadSFTPPlaces(ctx context.Context) {
	c.SFTPPlaces = make(map[string]SFTPDirectoryVisits)
	if c.Store == nil {
		return
	}
	var loaded map[string]SFTPDirectoryVisits
	if found, err := c.Store.GetPreference(ctx, mobileSFTPPlacesKey, &loaded); err == nil && found && loaded != nil {
		c.SFTPPlaces = loaded
	}
}

func (c *Controller) saveSFTPPlacesAsync() {
	if c.Store == nil {
		return
	}
	snap := cloneSFTPPlacesMap(c.SFTPPlaces)
	c.sftpPlacesSaveMu.Lock()
	c.sftpPlacesSaveSeq++
	seq := c.sftpPlacesSaveSeq
	c.sftpPlacesPending = snap
	c.sftpPlacesSaveMu.Unlock()

	go func(targetSeq uint64) {
		c.sftpPlacesWriteMu.Lock()
		defer c.sftpPlacesWriteMu.Unlock()
		if c.closed.Load() {
			return
		}
		c.sftpPlacesSaveMu.Lock()
		if targetSeq != c.sftpPlacesSaveSeq {
			c.sftpPlacesSaveMu.Unlock()
			return
		}
		latest := c.sftpPlacesPending
		c.sftpPlacesSaveMu.Unlock()
		_ = c.Store.SetPreference(c.ctx, mobileSFTPPlacesKey, latest)
	}(seq)
}

func (c *Controller) placesForSession(sess *Session) SFTPDirectoryVisits {
	if sess == nil {
		return SFTPDirectoryVisits{}
	}
	if sess.ConnCfg.ID == "" {
		return sess.Visits
	}
	if c.SFTPPlaces == nil {
		return SFTPDirectoryVisits{}
	}
	return c.SFTPPlaces[sess.ConnCfg.ID]
}

func (c *Controller) storePlacesForSession(sess *Session, v SFTPDirectoryVisits) {
	if sess == nil {
		return
	}
	if sess.ConnCfg.ID == "" {
		sess.Visits = v
		return
	}
	if c.SFTPPlaces == nil {
		c.SFTPPlaces = make(map[string]SFTPDirectoryVisits)
	}
	c.SFTPPlaces[sess.ConnCfg.ID] = v
	c.saveSFTPPlacesAsync()
}

// RecordSFTPVisit records a successful remote directory visit for the session's host.
func (c *Controller) RecordSFTPVisit(sess *Session, dir string) {
	if sess == nil || strings.TrimSpace(dir) == "" {
		return
	}
	dir = path.Clean(strings.TrimSpace(dir))
	v := c.placesForSession(sess)
	if len(v.Recent) > 0 && v.Recent[0] == dir {
		if v.Counts == nil {
			v.Counts = map[string]int{dir: 1}
			c.storePlacesForSession(sess, v)
		}
		return
	}
	next := []string{dir}
	counts := map[string]int{dir: v.Counts[dir] + 1}
	for _, d := range v.Recent {
		if len(next) >= maxSFTPRecentPlaces {
			break
		}
		if d != dir {
			next = append(next, d)
			counts[d] = v.Counts[d]
		}
	}
	v.Recent = next
	v.Counts = counts
	c.storePlacesForSession(sess, v)
}

// ToggleSFTPFavorite bookmarks or unbookmarks dir for sess.
func (c *Controller) ToggleSFTPFavorite(sess *Session, dir string) {
	if sess == nil || strings.TrimSpace(dir) == "" {
		return
	}
	dir = path.Clean(strings.TrimSpace(dir))
	v := c.placesForSession(sess)
	if idx := slices.Index(v.Favorites, dir); idx >= 0 {
		v.Favorites = append(slices.Clone(v.Favorites[:idx]), v.Favorites[idx+1:]...)
		c.storePlacesForSession(sess, v)
		c.Notify(c.tr("已取消收藏路径"), false)
		return
	}
	v.Favorites = append([]string{dir}, slices.Clone(v.Favorites)...)
	c.storePlacesForSession(sess, v)
	c.Notify(c.tr("已收藏路径"), false)
}

// RemoveSFTPFavorite removes dir from sess's favorites.
func (c *Controller) RemoveSFTPFavorite(sess *Session, dir string) {
	if sess == nil || strings.TrimSpace(dir) == "" {
		return
	}
	dir = path.Clean(strings.TrimSpace(dir))
	v := c.placesForSession(sess)
	if idx := slices.Index(v.Favorites, dir); idx >= 0 {
		v.Favorites = append(slices.Clone(v.Favorites[:idx]), v.Favorites[idx+1:]...)
		c.storePlacesForSession(sess, v)
		c.Notify(c.tr("已取消收藏路径"), false)
	}
}

// CopyRemotePath writes remotePath to the system clipboard and emits toast feedback.
func (c *Controller) CopyRemotePath(remotePath string) {
	remotePath = strings.TrimSpace(remotePath)
	if remotePath == "" {
		return
	}
	if c.writeClipboard != nil {
		c.writeClipboard(remotePath)
	} else {
		mygo.Clipboard.WriteText(remotePath)
	}
	c.Notify(c.tr("已复制路径"), false)
}

// --- Remote Search (reusing internal/filesearch) ---

// RemoteSearchState backs the mobile remote file/content search sheet.
type RemoteSearchState struct {
	Open          bool
	SessionID     string
	Root          string
	NamePattern   string
	ContentQuery  string
	CaseSensitive bool
	UseRegex      bool
	MaxDepth      int // 2, 4, or 6
	Running       bool
	Stopped       bool
	Result        filesearch.Result
	ErrorMsg      string

	epoch  uint64
	cancel context.CancelFunc
}

// OpenRemoteSearch opens the remote search sheet scoped to sess.RemoteCWD.
func (c *Controller) OpenRemoteSearch(sess *Session) {
	if sess == nil || sess.SFTPSvc == nil {
		c.Notify(c.tr("SFTP 通道未就绪"), true)
		return
	}
	root := strings.TrimSpace(sess.RemoteCWD)
	if root == "" {
		root = "/"
	}
	if c.RemoteSearch.SessionID != sess.ID || c.RemoteSearch.Root != root {
		c.StopRemoteSearch()
		depth := c.RemoteSearch.MaxDepth
		if depth != 2 && depth != 4 && depth != 6 {
			depth = 4
		}
		c.RemoteSearch = RemoteSearchState{
			Open:      true,
			SessionID: sess.ID,
			Root:      root,
			MaxDepth:  depth,
		}
	} else {
		c.RemoteSearch.Open = true
		if c.RemoteSearch.MaxDepth != 2 && c.RemoteSearch.MaxDepth != 4 && c.RemoteSearch.MaxDepth != 6 {
			c.RemoteSearch.MaxDepth = 4
		}
	}
}

// StopRemoteSearch cancels any in-flight remote search safely.
func (c *Controller) StopRemoteSearch() {
	c.RemoteSearch.epoch++
	if c.RemoteSearch.cancel != nil {
		c.RemoteSearch.cancel()
		c.RemoteSearch.cancel = nil
	}
	if c.RemoteSearch.Running {
		c.RemoteSearch.Running = false
		c.RemoteSearch.Stopped = true
	}
}

// StartRemoteSearch executes bounded SFTP traversal in a background goroutine (2m timeout).
func (c *Controller) StartRemoteSearch(sess *Session) {
	if sess == nil || sess.SFTPSvc == nil {
		c.RemoteSearch.ErrorMsg = c.tr("SFTP 通道未就绪")
		return
	}
	namePat := strings.TrimSpace(c.RemoteSearch.NamePattern)
	contentQ := strings.TrimSpace(c.RemoteSearch.ContentQuery)
	if namePat == "" && contentQ == "" {
		c.RemoteSearch.ErrorMsg = c.tr("请输入文件名或文件内容关键字")
		return
	}

	depth := c.RemoteSearch.MaxDepth
	if depth != 2 && depth != 4 && depth != 6 {
		depth = 4
		c.RemoteSearch.MaxDepth = 4
	}
	caseSensitive := c.RemoteSearch.CaseSensitive
	useRegex := c.RemoteSearch.UseRegex

	var (
		nameRe    *regexp.Regexp
		contentRe *regexp.Regexp
		plan      filesearch.Plan
		err       error
	)
	if useRegex {
		prefix := "(?i)"
		if caseSensitive {
			prefix = ""
		}
		if namePat != "" {
			if nameRe, err = regexp.Compile(prefix + namePat); err != nil {
				c.RemoteSearch.ErrorMsg = c.tr("文件名正则表达式无效")
				return
			}
		}
		if contentQ != "" {
			if contentRe, err = regexp.Compile(prefix + contentQ); err != nil {
				c.RemoteSearch.ErrorMsg = c.tr("内容正则表达式无效")
				return
			}
		}
		plan, err = filesearch.New(filesearch.Options{
			MaxDepth:         depth,
			MaxResults:       500,
			AllLines:         true,
			SkipInaccessible: true,
		})
	} else {
		plan, err = filesearch.New(filesearch.Options{
			NamePattern:      namePat,
			ContentQuery:     contentQ,
			MaxDepth:         depth,
			MaxResults:       200,
			CaseSensitive:    caseSensitive,
			AllLines:         true,
			SkipInaccessible: true,
		})
	}
	if err != nil {
		c.RemoteSearch.ErrorMsg = vault.SanitizeLogText(err.Error())
		return
	}

	c.StopRemoteSearch()
	epoch := c.RemoteSearch.epoch
	root := c.RemoteSearch.Root
	if root == "" {
		root = sess.RemoteCWD
	}
	if root == "" {
		root = "/"
	}
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Minute)
	c.RemoteSearch.cancel = cancel
	c.RemoteSearch.Running = true
	c.RemoteSearch.Stopped = false
	c.RemoteSearch.ErrorMsg = ""
	c.RemoteSearch.Result = filesearch.Result{}

	svc := sess.SFTPSvc
	go func() {
		var found filesearch.Result
		runErr := svc.WithTransfer(ctx, func(job context.Context, ftp *mewosftp.Service) error {
			raw, err := plan.Run(job, ftp, root, filesearch.View{})
			if err != nil {
				return err
			}
			if !useRegex {
				found = raw
				return nil
			}
			found, err = filterRegexSearchResult(job, ftp, raw, nameRe, contentRe, 200)
			return err
		})
		timedOut := errors.Is(runErr, context.DeadlineExceeded)
		canceled := errors.Is(runErr, context.Canceled)
		errMsg := ""
		if runErr != nil && !timedOut && !canceled {
			errMsg = vault.SanitizeLogText(runErr.Error())
		}
		cancel()

		posted := c.postUI(func() {
			if c.RemoteSearch.epoch != epoch || !c.RemoteSearch.Open || c.SessionByID(sess.ID) == nil || sess.SFTPSvc != svc {
				return
			}
			c.RemoteSearch.cancel = nil
			c.RemoteSearch.Running = false
			switch {
			case timedOut:
				c.RemoteSearch.ErrorMsg = c.tr("搜索超时，请缩小范围后重试")
			case canceled:
				c.RemoteSearch.Stopped = true
			case errMsg != "":
				c.RemoteSearch.ErrorMsg = errMsg
			default:
				c.RemoteSearch.Result = found
			}
			c.Invalidate()
		})
		if !posted {
			return
		}
	}()
}

type remoteSmallTextReader interface {
	ReadSmallRemoteText(remotePath string, maxBytes int64) (string, error)
}

func filterRegexSearchResult(ctx context.Context, ftp remoteSmallTextReader, raw filesearch.Result, nameRe, contentRe *regexp.Regexp, limit int) (filesearch.Result, error) {
	out := filesearch.Result{Root: raw.Root, Matches: []filesearch.Match{}, Skipped: raw.Skipped, Truncated: raw.Truncated}
	for _, m := range raw.Matches {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		if nameRe != nil && !nameRe.MatchString(m.Name) {
			continue
		}
		if contentRe == nil {
			out.Matches = append(out.Matches, m)
			if len(out.Matches) >= limit {
				out.Truncated = true
				break
			}
			continue
		}
		if m.IsDir {
			continue
		}
		if m.Size > filesearch.MaxText {
			out.Skipped++
			continue
		}
		text, err := ftp.ReadSmallRemoteText(m.Path, filesearch.MaxText)
		if err != nil {
			out.Skipped++
			continue
		}
		lines := strings.Split(text, "\n")
		for idx, ln := range lines {
			clean := strings.TrimRight(ln, "\r")
			if contentRe.MatchString(clean) {
				snippet := truncateUTF8Bytes(strings.TrimSpace(clean), 256)
				hit := m
				hit.Line = idx + 1
				hit.Snippet = snippet
				out.Matches = append(out.Matches, hit)
				if len(out.Matches) >= limit {
					out.Truncated = true
					return out, nil
				}
			}
		}
	}
	return out, nil
}

// truncateUTF8Bytes truncates s to at most maxBytes without splitting a multi-byte
// UTF-8 rune, appending an ellipsis when truncated.
func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 || len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	for cut > 0 && !utf8.ValidString(s[:cut]) {
		cut--
	}
	return s[:cut] + "…"
}

// OpenRemoteSearchHit navigates SFTP to a directory hit or opens a file hit in the remote editor.
func (c *Controller) OpenRemoteSearchHit(sess *Session, hit filesearch.Match) {
	if sess == nil {
		return
	}
	c.StopRemoteSearch()
	c.RemoteSearch.Open = false
	if hit.IsDir {
		c.SFTPFilter = ""
		c.SFTPPathEditing = false
		c.RefreshRemoteDir(sess, hit.Path)
		return
	}
	c.OpenRemoteEditor(sess, mewosftp.FileEntry{
		Name:      hit.Name,
		FullPath:  hit.Path,
		SizeBytes: hit.Size,
	})
}

// --- Real-time Log Tail (reusing svc.FollowText + safety.StripANSI) ---

// TailViewerState backs the mobile tail -f drawer with bounded UTF-8-safe buffering.
type TailViewerState struct {
	Open       bool
	SessionID  string
	FileName   string
	RemotePath string
	Query      string
	Paused     bool
	Loaded     bool
	ErrorMsg   string
	Rows       []string
	Visible    []string

	epoch  uint64
	cancel context.CancelFunc
}

// AppendChunk strips ANSI escape codes, enforces UTF-8-safe 4096-byte line truncation,
// and bounds total retained buffer to 2000 lines / 512 KiB.
func (t *TailViewerState) AppendChunk(raw string, reset bool) {
	text := safety.StripANSI(raw)
	if reset {
		t.Rows = nil
	}
	if n := len(t.Rows); n > 0 {
		text = t.Rows[n-1] + text
		t.Rows = t.Rows[:n-1]
	}
	t.Rows = append(t.Rows, strings.Split(text, "\n")...)
	totalBytes := 0
	for i := len(t.Rows) - 1; i >= 0; i-- {
		line := t.Rows[i]
		if len(line) > tailMaxLineBytes {
			j := len(line) - tailMaxLineBytes
			for j < len(line) && !utf8.RuneStart(line[j]) {
				j++
			}
			t.Rows[i] = "…" + line[j:]
		}
		totalBytes += len(t.Rows[i])
		if len(t.Rows)-i > tailMaxLines || totalBytes > tailMaxBytes {
			t.Rows = t.Rows[i+1:]
			break
		}
	}
	t.Loaded = true
	if !t.Paused {
		t.ShowLatest()
	}
}

// ShowLatest refreshes Visible from the live Rows buffer.
func (t *TailViewerState) ShowLatest() {
	t.Visible = append(t.Visible[:0], t.Rows...)
	if n := len(t.Visible); n > 0 && t.Visible[n-1] == "" {
		t.Visible = t.Visible[:n-1]
	}
}

// SetPaused toggles frozen view while allowing background tailing to continue.
func (t *TailViewerState) SetPaused(paused bool) {
	t.Paused = paused
	if !paused {
		t.ShowLatest()
	}
}

// Clear resets visible and buffered tail lines.
func (t *TailViewerState) Clear() {
	t.Rows = nil
	t.Visible = nil
}

// FilteredVisible returns visible lines matching Query (case-insensitive) when Query is set.
func (t *TailViewerState) FilteredVisible() []string {
	q := strings.ToLower(strings.TrimSpace(t.Query))
	if q == "" {
		return t.Visible
	}
	out := make([]string, 0, len(t.Visible))
	for _, ln := range t.Visible {
		if strings.Contains(strings.ToLower(ln), q) {
			out = append(out, ln)
		}
	}
	return out
}

func tailHighlightSpans(line, query string, p theme.Palette) []ui.Span {
	q := strings.TrimSpace(query)
	if q == "" {
		return []ui.Span{{Text: line}}
	}
	re, err := regexp.Compile("(?i)" + regexp.QuoteMeta(q))
	if err != nil {
		return []ui.Span{{Text: line}}
	}
	matches := re.FindAllStringIndex(line, 64)
	if len(matches) == 0 {
		return []ui.Span{{Text: line}}
	}
	spans := make([]ui.Span, 0, len(matches)*2+1)
	start := 0
	for _, hit := range matches {
		if hit[0] > start {
			spans = append(spans, ui.Span{Text: line[start:hit[0]]})
		}
		spans = append(spans, ui.Span{Text: line[hit[0]:hit[1]], Color: p.Accent, Weight: 700})
		start = hit[1]
	}
	if start < len(line) {
		spans = append(spans, ui.Span{Text: line[start:]})
	}
	return spans
}

// CloseTailViewer cancels any running FollowText worker and closes the tail drawer.
func (c *Controller) CloseTailViewer() {
	c.TailViewer.epoch++
	if c.TailViewer.cancel != nil {
		c.TailViewer.cancel()
		c.TailViewer.cancel = nil
	}
	c.TailViewer.Open = false
}

// OpenTailViewer starts background tail -f streaming for entry on sess.
func (c *Controller) OpenTailViewer(sess *Session, entry mewosftp.FileEntry) {
	if sess == nil || sess.SFTPSvc == nil || entry.IsDir {
		return
	}
	c.CloseTailViewer()
	epoch := c.TailViewer.epoch
	ctx, cancel := context.WithCancel(c.ctx)
	c.TailViewer = TailViewerState{
		Open:       true,
		SessionID:  sess.ID,
		FileName:   entry.Name,
		RemotePath: entry.FullPath,
		epoch:      epoch,
		cancel:     cancel,
	}
	svc := sess.SFTPSvc
	targetPath := entry.FullPath
	go func() {
		err := svc.FollowText(ctx, targetPath, func(chunk string, reset bool) {
			posted := c.postUI(func() {
				if c.TailViewer.epoch != epoch || !c.TailViewer.Open || c.SessionByID(sess.ID) == nil || sess.SFTPSvc != svc {
					return
				}
				c.TailViewer.AppendChunk(chunk, reset)
				c.Invalidate()
			})
			if !posted {
				cancel()
			}
		})
		canceled := errors.Is(err, context.Canceled)
		errMsg := ""
		if err != nil && !canceled {
			errMsg = vault.SanitizeLogText(err.Error())
		}
		cancel()
		if errMsg != "" {
			_ = c.postUI(func() {
				if c.TailViewer.epoch != epoch || !c.TailViewer.Open {
					return
				}
				c.TailViewer.cancel = nil
				c.TailViewer.ErrorMsg = errMsg
				c.Invalidate()
			})
		}
	}()
}

// --- Remote Editor Line-Level Diff ---

type DiffLineKind int

const (
	DiffContext DiffLineKind = iota
	DiffRemoved
	DiffAdded
)

// EditorDiffLine represents one line in a read-only unified diff preview.
type EditorDiffLine struct {
	Kind    DiffLineKind
	OldLine int
	NewLine int
	Text    string
}

func splitEditorLines(s string) []string {
	if s == "" {
		return nil
	}
	norm := strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Split(norm, "\n")
}

// ComputeLineDiff produces a line-level diff between oldText and newText.
func ComputeLineDiff(oldText, newText string) []EditorDiffLine {
	if oldText == newText {
		return nil
	}
	a := splitEditorLines(oldText)
	b := splitEditorLines(newText)

	// Trim shared prefix and suffix to keep the DP matrix compact.
	prefix := 0
	for prefix < len(a) && prefix < len(b) && a[prefix] == b[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(a)-prefix && suffix < len(b)-prefix && a[len(a)-1-suffix] == b[len(b)-1-suffix] {
		suffix++
	}

	midA := a[prefix : len(a)-suffix]
	midB := b[prefix : len(b)-suffix]

	out := make([]EditorDiffLine, 0, len(a)+len(b))
	// Keep up to 2 context lines before changed hunk.
	ctxStart := max(0, prefix-2)
	for i := ctxStart; i < prefix; i++ {
		out = append(out, EditorDiffLine{Kind: DiffContext, OldLine: i + 1, NewLine: i + 1, Text: a[i]})
	}

	if len(midA)*len(midB) <= 250000 {
		m, n := len(midA), len(midB)
		dp := make([][]int, m+1)
		for i := range dp {
			dp[i] = make([]int, n+1)
		}
		for i := m - 1; i >= 0; i-- {
			for j := n - 1; j >= 0; j-- {
				if midA[i] == midB[j] {
					dp[i][j] = dp[i+1][j+1] + 1
				} else if dp[i+1][j] >= dp[i][j+1] {
					dp[i][j] = dp[i+1][j]
				} else {
					dp[i][j] = dp[i][j+1]
				}
			}
		}
		i, j := 0, 0
		for i < m && j < n {
			switch {
			case midA[i] == midB[j]:
				out = append(out, EditorDiffLine{Kind: DiffContext, OldLine: prefix + i + 1, NewLine: prefix + j + 1, Text: midA[i]})
				i++
				j++
			case dp[i+1][j] >= dp[i][j+1]:
				out = append(out, EditorDiffLine{Kind: DiffRemoved, OldLine: prefix + i + 1, Text: midA[i]})
				i++
			default:
				out = append(out, EditorDiffLine{Kind: DiffAdded, NewLine: prefix + j + 1, Text: midB[j]})
				j++
			}
		}
		for ; i < m; i++ {
			out = append(out, EditorDiffLine{Kind: DiffRemoved, OldLine: prefix + i + 1, Text: midA[i]})
		}
		for ; j < n; j++ {
			out = append(out, EditorDiffLine{Kind: DiffAdded, NewLine: prefix + j + 1, Text: midB[j]})
		}
	} else {
		for i, ln := range midA {
			out = append(out, EditorDiffLine{Kind: DiffRemoved, OldLine: prefix + i + 1, Text: ln})
		}
		for j, ln := range midB {
			out = append(out, EditorDiffLine{Kind: DiffAdded, NewLine: prefix + j + 1, Text: ln})
		}
	}

	// Keep up to 2 trailing context lines.
	ctxEnd := min(suffix, 2)
	for i := 0; i < ctxEnd; i++ {
		ai := len(a) - suffix + i
		bi := len(b) - suffix + i
		out = append(out, EditorDiffLine{Kind: DiffContext, OldLine: ai + 1, NewLine: bi + 1, Text: a[ai]})
	}
	return out
}
