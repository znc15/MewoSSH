//go:build ignore

// Rebuild the MyGo bundle's PNGs from the canonical SVG artwork with go generate ./assets.
package main

import (
	"image/png"
	"log"
	"os"

	"github.com/egoist/mygo/ui"

	"mewossh/assets"
)

func writePNG(path string, svg *ui.SVG, size int) {
	if unsup := svg.Unsupported(); len(unsup) > 0 {
		log.Fatalf("%s uses unsupported SVG features: %v", path, unsup)
	}
	out, err := os.Create(path)
	if err != nil {
		log.Fatal(err)
	}
	if err := png.Encode(out, svg.Image(size, size, nil)); err != nil {
		log.Fatal(err)
	}
	if err := out.Close(); err != nil {
		log.Fatal(err)
	}
}

func main() {
	writePNG("mewossh_icon.png", assets.AppLogo(), 1024)

	androidSVGBytes, err := os.ReadFile("android_icon_foreground.svg")
	if err != nil {
		log.Fatal(err)
	}
	writePNG("android_icon_foreground.png", ui.MustParseSVG(androidSVGBytes), 1024)
}
