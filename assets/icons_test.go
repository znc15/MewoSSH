package assets

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"os"
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestRuntimeIconsKeepCanonicalArtwork(t *testing.T) {
	if unsupported := AppLogo().Unsupported(); len(unsupported) != 0 {
		t.Fatalf("logo uses unsupported SVG features: %v", unsupported)
	}
	for _, tc := range []struct {
		name string
		size int
		data []byte
	}{{"window", 256, AppIconPNG()}, {"tray", 32, TrayIconPNG()}} {
		t.Run(tc.name, func(t *testing.T) {
			img, err := png.Decode(bytes.NewReader(tc.data))
			if err != nil {
				t.Fatal(err)
			}
			if want := image.Rect(0, 0, tc.size, tc.size); img.Bounds() != want {
				t.Fatalf("logo bounds = %v, want %v", img.Bounds(), want)
			}
			sample := func(x, y int) color.NRGBA {
				return color.NRGBAModel.Convert(img.At(x*tc.size/512, y*tc.size/512)).(color.NRGBA)
			}
			if got := sample(0, 0); got.A != 0 {
				t.Errorf("outer corner (0, 0) alpha = %d, want transparent", got.A)
			}
			if got := sample(256, 64); got.A != 0xFF || got.R > 0x38 || got.G > 0x3C || got.B > 0x48 {
				t.Errorf("obsidian plate (256, 64) = %v, want opaque dark obsidian", got)
			}
			if got := sample(256, 178); got.A != 0xFF || got.R < 0xD0 || got.G < 0xD6 || got.B < 0xE0 {
				t.Errorf("aluminum cat shell (256, 178) = %v, want bright aluminum", got)
			}
			if got := sample(256, 240); got.A != 0xFF || got.R > 0x2C || got.G > 0x32 || got.B > 0x3E {
				t.Errorf("terminal visor (256, 240) = %v, want dark recessed visor", got)
			}
			if got := sample(296, 308); got.A != 0xFF || got.G < 0x90 || int(got.G)-int(got.R) < 0x40 {
				t.Errorf("jade cursor (296, 308) = %v, want opaque jade green", got)
			}
		})
	}
}

func assertPNGMatchesSVG(t *testing.T, pngPath string, svg *ui.SVG) {
	t.Helper()
	if unsupported := svg.Unsupported(); len(unsupported) != 0 {
		t.Fatalf("%s source SVG uses unsupported features: %v", pngPath, unsupported)
	}
	f, err := os.Open(pngPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	configured, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	var wantBuf bytes.Buffer
	if err := png.Encode(&wantBuf, svg.Image(1024, 1024, nil)); err != nil {
		t.Fatal(err)
	}
	expected, err := png.Decode(bytes.NewReader(wantBuf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	want := image.NewRGBA(expected.Bounds())
	draw.Draw(want, want.Bounds(), expected, want.Bounds().Min, draw.Src)
	got := image.NewRGBA(configured.Bounds())
	draw.Draw(got, got.Bounds(), configured, configured.Bounds().Min, draw.Src)
	if got.Bounds() != want.Bounds() || !bytes.Equal(got.Pix, want.Pix) {
		t.Fatalf("%s is stale; run go generate ./assets", pngPath)
	}
}

func TestBundleLogoMatchesTheCanonicalSVG(t *testing.T) {
	assertPNGMatchesSVG(t, "mewossh_icon.png", AppLogo())

	androidSVGBytes, err := os.ReadFile("android_icon_foreground.svg")
	if err != nil {
		t.Fatal(err)
	}
	androidSVG := ui.MustParseSVG(androidSVGBytes)
	assertPNGMatchesSVG(t, "android_icon_foreground.png", androidSVG)

	fg := androidSVG.Image(256, 256, nil)
	if corner := color.NRGBAModel.Convert(fg.At(0, 0)).(color.NRGBA); corner.A != 0 {
		t.Errorf("android adaptive foreground corner alpha = %d, want 0 (no outer plate)", corner.A)
	}
}
