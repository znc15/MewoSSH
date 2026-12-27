package mobileapp

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mewossh/internal/core"
	mewossh "mewossh/internal/ssh"
	"mewossh/internal/vault"

	"github.com/egoist/mygo"
)

type importKindOption struct {
	kind  core.ImportSourceKind
	label string
}

var mobileImportKindOptions = []importKindOption{
	{core.ImportSourceAuto, "自动识别"},
	{core.ImportSourceSSHConfig, "SSH Config"},
	{core.ImportSourceTermiusJSON, "Termius"},
	{core.ImportSourceXshell, "Xshell"},
	{core.ImportSourceFinalShell, "FinalShell"},
	{core.ImportSourceMobaXterm, "MobaXterm"},
	{core.ImportSourcePuTTYReg, "PuTTY"},
}

// OpenMultiImportSheet opens the batch SSH host import sheet with clean initial state.
func (c *Controller) OpenMultiImportSheet() {
	if c.MultiImport.busy() {
		return
	}
	c.MultiImport = MultiImportState{
		Open:           true,
		InputMode:      0,
		Kind:           core.ImportSourceAuto,
		TargetFolderID: c.SelectedFolderID,
	}
}

// PickMultiImportFileAsync opens the native file picker and scans the chosen config file.
func (c *Controller) PickMultiImportFileAsync(kind core.ImportSourceKind) {
	if c.MultiImport.busy() {
		return
	}
	if c.Win == nil {
		c.MultiImport.ErrorMsg = c.tr("当前环境无法打开文件选择器，请改用粘贴配置文本")
		return
	}
	if kind == "" {
		kind = core.ImportSourceAuto
	}
	c.MultiImport.Kind = kind
	c.MultiImport.Picking = true
	c.MultiImport.ErrorMsg = ""

	opts := mygo.OpenDialogOptions{
		Parent: c.Win,
		Title:  c.tr("选择配置文件"),
		Filters: []mygo.FileFilter{
			{
				Name:       c.tr("主机配置文件"),
				Extensions: []string{"config", "xsh", "json", "csv", "ini", "mxtsessions", "yaml", "yml", "reg"},
			},
			{
				Name:       c.tr("所有文件"),
				Extensions: []string{"*"},
			},
		},
	}
	go func() {
		paths, err := mygo.Dialog.Open(opts)
		c.PostUI(func() {
			c.MultiImport.Picking = false
			if err != nil {
				c.MultiImport.ErrorMsg = vault.SanitizeLogText(err.Error())
				return
			}
			if len(paths) > 0 {
				c.ScanMultiImportPathAsync(paths[0], kind)
			}
		})
	}()
}

// ScanMultiImportPathAsync parses an import file or directory on disk in a background worker.
func (c *Controller) ScanMultiImportPathAsync(path string, kind core.ImportSourceKind) {
	if c.MultiImport.busy() {
		return
	}
	path = strings.TrimSpace(path)
	if path == "" {
		c.MultiImport.ErrorMsg = c.tr("请先选择要导入的配置文件")
		return
	}
	if kind == "" {
		kind = core.ImportSourceAuto
	}
	c.MultiImport.Kind = kind
	c.MultiImport.SourcePath = path
	c.MultiImport.Scanning = true
	c.MultiImport.ErrorMsg = ""
	go func() {
		batch, err := readMobileImportBatch(path, kind)
		c.PostUI(func() {
			c.MultiImport.Scanning = false
			if err != nil {
				c.MultiImport.Sessions = nil
				c.MultiImport.Selected = nil
				c.MultiImport.Warnings = nil
				c.MultiImport.ErrorMsg = vault.SanitizeLogText(err.Error())
				return
			}
			c.applyMobileImportBatch(batch)
		})
	}()
}

// ScanMultiImportPasteAsync writes pasted config text to a restricted temporary file,
// scans it through core.ImportSessionsFromPath, and immediately removes the temp file.
func (c *Controller) ScanMultiImportPasteAsync(text string, kind core.ImportSourceKind) {
	if c.MultiImport.busy() {
		return
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		c.MultiImport.ErrorMsg = c.tr("请先粘贴要导入的配置内容")
		return
	}
	if kind == "" {
		kind = core.ImportSourceAuto
	}
	c.MultiImport.Kind = kind
	c.MultiImport.Scanning = true
	c.MultiImport.ErrorMsg = ""
	rawText := text

	go func() {
		rawBytes := []byte(rawText)
		rawText = ""
		defer clear(rawBytes)

		tmpDir, err := os.MkdirTemp("", "mewo-mobile-import-*")
		if err != nil {
			c.PostUI(func() {
				c.MultiImport.Scanning = false
				c.MultiImport.ErrorMsg = vault.SanitizeLogText(err.Error())
			})
			return
		}
		defer os.RemoveAll(tmpDir)

		fileName := inferImportTempFilename(trimmed, kind)
		tmpFile := filepath.Join(tmpDir, fileName)
		if err := os.WriteFile(tmpFile, rawBytes, 0o600); err != nil {
			c.PostUI(func() {
				c.MultiImport.Scanning = false
				c.MultiImport.ErrorMsg = vault.SanitizeLogText(err.Error())
			})
			return
		}

		batch, scanErr := readMobileImportBatch(tmpFile, kind)
		c.PostUI(func() {
			c.MultiImport.Scanning = false
			if scanErr != nil {
				c.MultiImport.Sessions = nil
				c.MultiImport.Selected = nil
				c.MultiImport.Warnings = nil
				c.MultiImport.ErrorMsg = vault.SanitizeLogText(scanErr.Error())
				return
			}
			c.applyMobileImportBatch(batch)
		})
	}()
}

func (c *Controller) applyMobileImportBatch(batch core.ImportBatchResult) {
	c.MultiImport.Sessions = batch.Sessions
	c.MultiImport.Warnings = batch.Warnings
	c.MultiImport.Selected = make([]bool, len(batch.Sessions))
	for i := range c.MultiImport.Selected {
		c.MultiImport.Selected[i] = true
	}
	if len(batch.Sessions) == 0 {
		c.MultiImport.ErrorMsg = c.tr("未在配置中找到可导入的 SSH 主机")
	} else {
		c.MultiImport.ErrorMsg = ""
	}
}

func inferImportTempFilename(trimmed string, kind core.ImportSourceKind) string {
	switch kind {
	case core.ImportSourceSSHConfig:
		return "config"
	case core.ImportSourceXshell:
		return "session.xsh"
	case core.ImportSourceFinalShell:
		return "finalshell.json"
	case core.ImportSourceMobaXterm:
		return "sessions.mxtsessions"
	case core.ImportSourcePuTTYReg:
		return "putty.reg"
	case core.ImportSourceTermiusCSV:
		return "termius.csv"
	case core.ImportSourceTermiusJSON:
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			return "termius.json"
		}
		if looksLikeCSVHeader(trimmed) {
			return "termius.csv"
		}
		return "config"
	default:
		if strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[") {
			return "import.json"
		}
		upper := strings.ToUpper(trimmed)
		if strings.HasPrefix(upper, "WINDOWS REGISTRY EDITOR") || strings.HasPrefix(upper, "REGEDIT4") {
			return "import.reg"
		}
		if strings.Contains(trimmed, "[Bookmarks") {
			return "import.mxtsessions"
		}
		if strings.Contains(upper, "[CONNECTION]") {
			return "import.xsh"
		}
		if looksLikeCSVHeader(trimmed) {
			return "import.csv"
		}
		return "config"
	}
}

func looksLikeCSVHeader(trimmed string) bool {
	firstLine := trimmed
	if idx := strings.IndexAny(firstLine, "\r\n"); idx >= 0 {
		firstLine = firstLine[:idx]
	}
	if !strings.Contains(firstLine, ",") {
		return false
	}
	lower := strings.ToLower(firstLine)
	for _, token := range []string{"host", "address", "hostname", "ip", "label", "groups"} {
		if strings.Contains(lower, token) {
			return true
		}
	}
	return false
}

func readMobileImportBatch(path string, kind core.ImportSourceKind) (core.ImportBatchResult, error) {
	if kind != core.ImportSourceTermiusJSON {
		return core.ImportSessionsFromPath(path, kind)
	}
	info, _ := os.Stat(path)
	ext := strings.ToLower(filepath.Ext(path))
	switch {
	case info != nil && info.IsDir():
		kind = core.ImportSourceAuto
	case ext == ".csv":
		kind = core.ImportSourceTermiusCSV
	case ext == ".json":
		// Keep ImportSourceTermiusJSON for explicit JSON exports.
	default:
		kind = core.ImportSourceAuto
	}
	batch, err := core.ImportSessionsFromPath(path, kind)
	if kind == core.ImportSourceAuto {
		batch.Sessions = slices.DeleteFunc(batch.Sessions, func(s core.ImportedSession) bool {
			return s.Source != core.ImportSourceTermiusJSON &&
				s.Source != core.ImportSourceTermiusCSV &&
				s.Source != core.ImportSourceSSHConfig
		})
	}
	return batch, err
}

// MultiImportSelectedCount returns the number of currently checked import rows.
func (c *Controller) MultiImportSelectedCount() int {
	n := 0
	for i := 0; i < len(c.MultiImport.Sessions) && i < len(c.MultiImport.Selected); i++ {
		if c.MultiImport.Selected[i] {
			n++
		}
	}
	return n
}

// MultiImportSelectAll selects all scanned sessions.
func (c *Controller) MultiImportSelectAll() {
	for i := range c.MultiImport.Selected {
		c.MultiImport.Selected[i] = true
	}
}

// MultiImportInvertSelection inverts all checked rows.
func (c *Controller) MultiImportInvertSelection() {
	for i := range c.MultiImport.Selected {
		c.MultiImport.Selected[i] = !c.MultiImport.Selected[i]
	}
}

// ConfirmMultiImportAsync persists all checked imported sessions into SQLite.
func (c *Controller) ConfirmMultiImportAsync() {
	if c.MultiImport.busy() {
		return
	}
	selected := make([]core.ImportedSession, 0, len(c.MultiImport.Sessions))
	for i, s := range c.MultiImport.Sessions {
		if i < len(c.MultiImport.Selected) && c.MultiImport.Selected[i] {
			selected = append(selected, s)
		}
	}
	if len(selected) == 0 {
		c.MultiImport.ErrorMsg = c.tr("请至少勾选一项要导入的主机")
		return
	}
	c.MultiImport.Importing = true
	c.MultiImport.ErrorMsg = ""

	folderID := c.MultiImport.TargetFolderID
	existingKeys := slices.Clone(c.SSHKeys)
	defaultKA := c.Prefs.DefaultKeepAliveSec

	go func() {
		ctx := c.ctx
		keyIDs := make(map[string]string, len(existingKeys))
		for _, key := range existingKeys {
			if key.PrivateKeySecretID != "" {
				keyIDs[key.FingerprintSHA256] = key.ID
			}
		}
		added, updated, failed, skippedKeys := 0, 0, 0, 0
		for _, session := range selected {
			conn := session.ToConnection()
			conn.FolderID = folderID
			if session.KeepAliveSec <= 0 {
				conn.KeepAliveSec = defaultKA
			}
			if session.IdentityFile != "" {
				conn.KeyID = c.importMobileSessionIdentity(ctx, session, conn.Name, keyIDs)
				if conn.KeyID == "" {
					skippedKeys++
				} else {
					conn.AuthType = core.AuthKey
				}
			}
			if conn.AuthType == core.AuthKey && conn.KeyID == "" {
				conn.AuthType = core.AuthAgent
			}
			_, isNew, err := c.Store.UpsertImportedConnection(ctx, conn)
			switch {
			case err != nil:
				failed++
			case isNew:
				added++
			default:
				updated++
			}
		}
		conns, connErr := c.Store.ListConnections(ctx)
		keys, keyErr := c.Store.ListSSHKeys(ctx)

		c.PostUI(func() {
			c.MultiImport.Importing = false
			if connErr == nil {
				c.Connections = conns
			}
			if keyErr == nil {
				c.SSHKeys = keys
			}
			summary := c.trf("导入完成：新增 %d 更新 %d", added, updated)
			if skippedKeys > 0 {
				summary += c.trf(" 跳过 %d 项私钥", skippedKeys)
			}
			if failed > 0 {
				summary += c.trf(" 失败 %d", failed)
			}
			if failed > 0 || connErr != nil || keyErr != nil {
				c.MultiImport.ErrorMsg = summary
				c.Notify(summary, true)
				return
			}
			c.MultiImport.PasteText = ""
			c.MultiImport.Open = false
			c.Notify(summary, false)
		})
	}()
}

// importMobileSessionIdentity imports readable, unencrypted local private keys
// referenced by IdentityFile, deduplicating by SHA-256 fingerprint.
func (c *Controller) importMobileSessionIdentity(ctx context.Context, s core.ImportedSession, name string, keyIDs map[string]string) string {
	if c.Vault.IsLocked() {
		return ""
	}
	path := strings.TrimSpace(s.IdentityFile)
	if path == "" {
		return ""
	}
	if strings.HasPrefix(path, "~/") || strings.HasPrefix(path, `~\`) {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		path = filepath.Join(home, path[2:])
	} else if !filepath.IsAbs(path) && s.SourceFile != "" {
		path = filepath.Join(filepath.Dir(s.SourceFile), path)
	}
	const maxKeyBytes = 256 * 1024
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > maxKeyBytes {
		return ""
	}
	file, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxKeyBytes+1))
	defer clear(raw)
	if err != nil || len(raw) == 0 || len(raw) > maxKeyBytes {
		return ""
	}
	_, pub, fingerprint, bits, err := mewossh.ParsePrivateKeyAny(raw, nil)
	if err != nil {
		return ""
	}
	if id := keyIDs[fingerprint]; id != "" {
		return id
	}
	algo := "Ed25519"
	switch {
	case strings.HasPrefix(pub, "ssh-rsa"):
		algo = "RSA"
	case strings.HasPrefix(pub, "ecdsa-"):
		algo = "ECDSA"
	}
	key, err := c.Store.CreateSSHKey(ctx, c.Vault, core.SSHKeyRecord{
		Name:              name + "-key",
		Algorithm:         algo,
		Bits:              bits,
		FingerprintSHA256: fingerprint,
		PublicKey:         pub,
	}, raw, nil)
	if err != nil {
		return ""
	}
	keyIDs[fingerprint] = key.ID
	return key.ID
}

// --- Folder Management (Depth <= 3) ---

const maxFolderDepth = 3

type folderTreeItem struct {
	Folder    core.Folder
	Depth     int // 1..3
	PathLabel string
	HostCount int
}

func folderDepth(folders []core.Folder, id string) int {
	if id == "" {
		return 0
	}
	byID := make(map[string]core.Folder, len(folders))
	for _, f := range folders {
		byID[f.ID] = f
	}
	depth := 0
	seen := make(map[string]bool)
	curr := id
	for curr != "" {
		if seen[curr] {
			break
		}
		seen[curr] = true
		f, ok := byID[curr]
		if !ok {
			break
		}
		depth++
		curr = f.ParentID
	}
	return depth
}

func folderSubtreeHeight(folders []core.Folder, rootID string) int {
	children := make(map[string][]string)
	for _, f := range folders {
		if f.ParentID != "" {
			children[f.ParentID] = append(children[f.ParentID], f.ID)
		}
	}
	visited := make(map[string]bool)
	var height func(string) int
	height = func(id string) int {
		if visited[id] {
			return 0
		}
		visited[id] = true
		best := 1
		for _, ch := range children[id] {
			if h := 1 + height(ch); h > best {
				best = h
			}
		}
		return best
	}
	return height(rootID)
}

func folderDescendantSet(folders []core.Folder, rootID string) map[string]bool {
	out := map[string]bool{rootID: true}
	if rootID == "" {
		return out
	}
	changed := true
	for changed {
		changed = false
		for _, f := range folders {
			if f.ParentID != "" && out[f.ParentID] && !out[f.ID] {
				out[f.ID] = true
				changed = true
			}
		}
	}
	return out
}

func orderedFolderItems(folders []core.Folder, conns []core.Connection) []folderTreeItem {
	byID := make(map[string]core.Folder, len(folders))
	children := make(map[string][]core.Folder)
	for _, f := range folders {
		byID[f.ID] = f
	}
	for _, f := range folders {
		parent := f.ParentID
		if parent != "" {
			if _, ok := byID[parent]; !ok || parent == f.ID {
				parent = ""
			}
		}
		children[parent] = append(children[parent], f)
	}
	for k := range children {
		slices.SortStableFunc(children[k], func(a, b core.Folder) int {
			if a.SortOrder != b.SortOrder {
				if a.SortOrder < b.SortOrder {
					return -1
				}
				return 1
			}
			return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		})
	}

	directCounts := make(map[string]int, len(folders))
	for _, conn := range conns {
		if conn.FolderID != "" {
			directCounts[conn.FolderID]++
		}
	}

	var out []folderTreeItem
	visited := make(map[string]bool)
	var walk func(parentID string, depth int, prefix string) int
	walk = func(parentID string, depth int, prefix string) int {
		total := 0
		for _, f := range children[parentID] {
			if visited[f.ID] || depth > maxFolderDepth {
				continue
			}
			visited[f.ID] = true
			label := f.Name
			if prefix != "" {
				label = prefix + " / " + f.Name
			}
			idx := len(out)
			out = append(out, folderTreeItem{
				Folder:    f,
				Depth:     depth,
				PathLabel: label,
			})
			subCount := directCounts[f.ID] + walk(f.ID, depth+1, label)
			out[idx].HostCount = subCount
			total += subCount
		}
		return total
	}
	walk("", 1, "")
	return out
}

// OpenNewFolderForm opens the folder form in create mode.
func (c *Controller) OpenNewFolderForm(parentID string) {
	c.FolderForm = FolderFormState{
		Open:     true,
		ParentID: parentID,
	}
}

// OpenEditFolderForm opens the folder form in rename/reparent mode.
func (c *Controller) OpenEditFolderForm(f core.Folder) {
	c.FolderForm = FolderFormState{
		Open:      true,
		EditingID: f.ID,
		Name:      f.Name,
		ParentID:  f.ParentID,
	}
}

// SaveFolderForm validates hierarchy depth (<= 3) and saves the folder to SQLite.
func (c *Controller) SaveFolderForm() error {
	f := &c.FolderForm
	name := strings.TrimSpace(f.Name)
	if name == "" {
		f.ErrorMsg = c.tr("请输入文件夹名称")
		return errors.New(f.ErrorMsg)
	}
	parentID := strings.TrimSpace(f.ParentID)
	if parentID != "" {
		if f.EditingID != "" {
			desc := folderDescendantSet(c.Folders, f.EditingID)
			if desc[parentID] {
				f.ErrorMsg = c.tr("不能选择当前文件夹或其子文件夹作为父级")
				return errors.New(f.ErrorMsg)
			}
		}
		parentDepth := folderDepth(c.Folders, parentID)
		subHeight := 1
		if f.EditingID != "" {
			subHeight = folderSubtreeHeight(c.Folders, f.EditingID)
		}
		if parentDepth+subHeight > maxFolderDepth {
			f.ErrorMsg = c.tr("最多支持 3 级文件夹层级")
			return errors.New(f.ErrorMsg)
		}
	}

	rec := core.Folder{
		ID:       f.EditingID,
		ParentID: parentID,
		Name:     name,
	}
	if f.EditingID != "" {
		for _, existing := range c.Folders {
			if existing.ID == f.EditingID {
				rec.SortOrder = existing.SortOrder
				rec.CreatedAt = existing.CreatedAt
				break
			}
		}
	}
	if _, err := c.Store.SaveFolder(c.ctx, rec); err != nil {
		f.ErrorMsg = vault.SanitizeLogText(err.Error())
		return err
	}
	f.Open = false
	f.ErrorMsg = ""
	c.ReloadAllFromDB(c.ctx)
	c.Notify(c.trf("已保存文件夹 %s", name), false)
	return nil
}

// DeleteFolder removes a folder, clears associations in SQLite, and refreshes local memory.
func (c *Controller) DeleteFolder(id string) {
	if id == "" {
		return
	}
	if err := c.Store.DeleteFolder(c.ctx, id); err != nil {
		c.Notify(vault.SanitizeLogText(err.Error()), true)
		return
	}
	if c.SelectedFolderID == id {
		c.SelectedFolderID = ""
	}
	if c.HostForm.FolderID == id {
		c.HostForm.FolderID = ""
	}
	if c.MultiImport.TargetFolderID == id {
		c.MultiImport.TargetFolderID = ""
	}
	if c.FolderForm.EditingID == id {
		c.FolderForm = FolderFormState{}
	}
	c.ReloadAllFromDB(c.ctx)
	c.Notify(c.tr("已删除文件夹"), false)
}
