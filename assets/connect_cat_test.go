package assets

import (
	"testing"

	"github.com/egoist/mygo/ui"
)

func TestConnectCatWebPDecodes(t *testing.T) {
	raw := ConnectCatWebP()
	if len(raw) == 0 {
		t.Fatal("ConnectCatWebP returned empty bytes")
	}
	bmp, err := ui.DecodeBitmap(raw)
	if err != nil {
		t.Fatalf("DecodeBitmap(ConnectCatWebP()): %v", err)
	}
	w, h := bmp.Size()
	if w <= 0 || h <= 0 {
		t.Fatalf("invalid decoded bitmap size: %dx%d", w, h)
	}
}
