package termweb

import (
	"embed"
	"io"
	"io/fs"
	"mime"
	"slices"
	"strings"

	"mewossh/assets"
)

//go:embed dist/*
var embedded embed.FS

func init() {
	_ = mime.AddExtensionType(".ttf", "font/ttf")
}

// FS returns the embedded offline xterm.js frontend bundle rooted at dist/,
// with /fonts/* served directly from assets.EmbeddedFontsFS().
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic("termweb: missing dist assets: " + err.Error())
	}
	return &compositeFS{
		dist:  sub,
		fonts: assets.EmbeddedFontsFS(),
	}
}

type compositeFS struct {
	dist  fs.FS
	fonts fs.FS
}

func (c *compositeFS) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if name == "." {
		entries, err := c.ReadDir(".")
		if err != nil {
			return nil, err
		}
		info, err := fs.Stat(c.dist, ".")
		if err != nil {
			return nil, err
		}
		return &compositeDir{info: info, entries: entries}, nil
	}
	if name == "fonts" {
		f, err := c.fonts.Open(".")
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		return &renamedDirFile{File: f, name: "fonts"}, nil
	}
	if strings.HasPrefix(name, "fonts/") {
		f, err := c.fonts.Open(strings.TrimPrefix(name, "fonts/"))
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		}
		return f, nil
	}
	return c.dist.Open(name)
}

func (c *compositeFS) ReadFile(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	if name == "fonts" {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	if strings.HasPrefix(name, "fonts/") {
		data, err := fs.ReadFile(c.fonts, strings.TrimPrefix(name, "fonts/"))
		if err != nil {
			return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
		}
		return data, nil
	}
	return fs.ReadFile(c.dist, name)
}

func (c *compositeFS) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	if name == "fonts" {
		info, err := fs.Stat(c.fonts, ".")
		if err != nil {
			return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
		}
		return renamedFileInfo{FileInfo: info, name: "fonts"}, nil
	}
	if strings.HasPrefix(name, "fonts/") {
		info, err := fs.Stat(c.fonts, strings.TrimPrefix(name, "fonts/"))
		if err != nil {
			return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
		}
		return info, nil
	}
	return fs.Stat(c.dist, name)
}

func (c *compositeFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	if name == "fonts" {
		return fs.ReadDir(c.fonts, ".")
	}
	if strings.HasPrefix(name, "fonts/") {
		return fs.ReadDir(c.fonts, strings.TrimPrefix(name, "fonts/"))
	}
	entries, err := fs.ReadDir(c.dist, name)
	if err != nil {
		return nil, err
	}
	if name == "." {
		hasFonts := false
		for _, e := range entries {
			if e.Name() == "fonts" {
				hasFonts = true
				break
			}
		}
		if !hasFonts {
			if info, statErr := fs.Stat(c.fonts, "."); statErr == nil {
				entries = append(entries, fs.FileInfoToDirEntry(renamedFileInfo{FileInfo: info, name: "fonts"}))
				slices.SortFunc(entries, func(a, b fs.DirEntry) int {
					return strings.Compare(a.Name(), b.Name())
				})
			}
		}
	}
	return entries, nil
}

type renamedFileInfo struct {
	fs.FileInfo
	name string
}

func (r renamedFileInfo) Name() string { return r.name }

type renamedDirFile struct {
	fs.File
	name string
}

func (r *renamedDirFile) Stat() (fs.FileInfo, error) {
	info, err := r.File.Stat()
	if err != nil {
		return nil, err
	}
	return renamedFileInfo{FileInfo: info, name: r.name}, nil
}

func (r *renamedDirFile) ReadDir(n int) ([]fs.DirEntry, error) {
	if rd, ok := r.File.(fs.ReadDirFile); ok {
		return rd.ReadDir(n)
	}
	return nil, &fs.PathError{Op: "readdir", Path: r.name, Err: fs.ErrInvalid}
}

type compositeDir struct {
	info    fs.FileInfo
	entries []fs.DirEntry
	offset  int
}

func (d *compositeDir) Stat() (fs.FileInfo, error) { return d.info, nil }
func (d *compositeDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.info.Name(), Err: fs.ErrInvalid}
}
func (d *compositeDir) Close() error { return nil }
func (d *compositeDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 {
		out := d.entries[d.offset:]
		d.offset = len(d.entries)
		return out, nil
	}
	if d.offset >= len(d.entries) {
		return nil, io.EOF
	}
	end := min(d.offset+n, len(d.entries))
	out := d.entries[d.offset:end]
	d.offset = end
	return out, nil
}
