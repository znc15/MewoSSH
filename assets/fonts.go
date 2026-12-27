package assets

import (
	"bytes"
	_ "embed"
	"io"
	"io/fs"
	"sync"
	"time"

	"github.com/egoist/mygo/ui"
)

// TerminalFontName is the fixed, single-cell Nerd Fonts face used by the terminal.
const TerminalFontName = "JetBrainsMono Nerd Font Mono"

// Keep these TTFs raw: the Windows installer's solid LZMA compresses them
// better than pre-deflated data, and registration can use them in place.
//
//go:embed fonts/HarmonyOS_Sans_SC_Regular.ttf
var harmonyRegularTTF []byte

//go:embed fonts/HarmonyOS_Sans_SC_Bold.ttf
var harmonyBoldTTF []byte

//go:embed fonts/JetBrainsMono-Regular.ttf
var jbMonoRegularTTF []byte

//go:embed fonts/JetBrainsMonoNerdFontMono-Regular.ttf
var jbNerdMonoRegularTTF []byte

var desktopOnce, scAliasOnce sync.Once

// RegisterDesktopFonts loads each embedded face once. All desktop stacks use
// HarmonyOS Sans first; the SC name remains a system fallback in those stacks.
func RegisterDesktopFonts() {
	desktopOnce.Do(func() {
		_ = ui.RegisterFont(harmonyRegularTTF, "HarmonyOS Sans")
		_ = ui.RegisterFont(harmonyBoldTTF, "HarmonyOS Sans")
		_ = ui.RegisterFont(jbMonoRegularTTF, "JetBrains Mono")
		_ = ui.RegisterFont(jbNerdMonoRegularTTF, TerminalFontName)
	})
}

// RegisterFonts also exposes the legacy named alias for family pickers and
// gallery callers. MyGo lists only names explicitly passed to RegisterFont.
func RegisterFonts() {
	RegisterDesktopFonts()
	scAliasOnce.Do(func() {
		_ = ui.RegisterFont(harmonyRegularTTF, "HarmonyOS Sans SC")
		_ = ui.RegisterFont(harmonyBoldTTF, "HarmonyOS Sans SC")
	})
}

var embeddedFontEntries = []struct {
	name string
	data []byte
}{
	{"HarmonyOS_Sans_SC_Bold.ttf", harmonyBoldTTF},
	{"HarmonyOS_Sans_SC_Regular.ttf", harmonyRegularTTF},
	{"JetBrainsMono-Regular.ttf", jbMonoRegularTTF},
	{"JetBrainsMonoNerdFontMono-Regular.ttf", jbNerdMonoRegularTTF},
}

// EmbeddedFontsFS returns a read-only in-memory fs.FS backed directly by the
// already-embedded TTF slices with zero duplicate binary payload.
func EmbeddedFontsFS() fs.FS {
	return memFontsFS{}
}

type memFontsFS struct{}

func (memFontsFS) lookup(name string) ([]byte, bool) {
	for _, e := range embeddedFontEntries {
		if e.name == name {
			return e.data, true
		}
	}
	return nil, false
}

func (m memFontsFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if name == "." {
		return &memFontsDir{}, nil
	}
	data, ok := m.lookup(name)
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &memFontFile{name: name, size: int64(len(data)), Reader: bytes.NewReader(data)}, nil
}

func (m memFontsFS) ReadFile(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	if name == "." {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	data, ok := m.lookup(name)
	if !ok {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return bytes.Clone(data), nil
}

func (m memFontsFS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	if name == "." {
		return memFontInfo{name: ".", dir: true}, nil
	}
	data, ok := m.lookup(name)
	if !ok {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
	}
	return memFontInfo{name: name, size: int64(len(data))}, nil
}

func (memFontsFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	if name != "." {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	out := make([]fs.DirEntry, len(embeddedFontEntries))
	for i, e := range embeddedFontEntries {
		out[i] = fs.FileInfoToDirEntry(memFontInfo{name: e.name, size: int64(len(e.data))})
	}
	return out, nil
}

type memFontInfo struct {
	name string
	size int64
	dir  bool
}

func (i memFontInfo) Name() string { return i.name }
func (i memFontInfo) Size() int64  { return i.size }
func (i memFontInfo) Mode() fs.FileMode {
	if i.dir {
		return fs.ModeDir | 0o555
	}
	return 0o444
}
func (i memFontInfo) ModTime() time.Time { return time.Time{} }
func (i memFontInfo) IsDir() bool        { return i.dir }
func (i memFontInfo) Sys() any           { return nil }

type memFontFile struct {
	name string
	size int64
	*bytes.Reader
}

func (f *memFontFile) Stat() (fs.FileInfo, error) {
	return memFontInfo{name: f.name, size: f.size}, nil
}
func (f *memFontFile) Close() error { return nil }

type memFontsDir struct {
	offset int
}

func (d *memFontsDir) Stat() (fs.FileInfo, error) { return memFontInfo{name: ".", dir: true}, nil }
func (d *memFontsDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: ".", Err: fs.ErrInvalid}
}
func (d *memFontsDir) Close() error { return nil }
func (d *memFontsDir) ReadDir(n int) ([]fs.DirEntry, error) {
	total := len(embeddedFontEntries)
	if n <= 0 {
		out := make([]fs.DirEntry, 0, total-d.offset)
		for ; d.offset < total; d.offset++ {
			e := embeddedFontEntries[d.offset]
			out = append(out, fs.FileInfoToDirEntry(memFontInfo{name: e.name, size: int64(len(e.data))}))
		}
		return out, nil
	}
	if d.offset >= total {
		return nil, io.EOF
	}
	end := min(d.offset+n, total)
	out := make([]fs.DirEntry, 0, end-d.offset)
	for ; d.offset < end; d.offset++ {
		e := embeddedFontEntries[d.offset]
		out = append(out, fs.FileInfoToDirEntry(memFontInfo{name: e.name, size: int64(len(e.data))}))
	}
	return out, nil
}
