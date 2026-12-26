package termweb

import (
	"embed"
	"io/fs"
)

//go:embed dist/*
var embedded embed.FS

// FS returns the embedded offline xterm.js frontend bundle rooted at dist/.
func FS() fs.FS {
	sub, err := fs.Sub(embedded, "dist")
	if err != nil {
		panic("termweb: missing dist assets: " + err.Error())
	}
	return sub
}
