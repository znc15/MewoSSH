package termweb

import (
	"bytes"
	"context"
	"encoding/base64"
	"io/fs"
	"sync"
	"testing"
	"time"

	"github.com/egoist/mygo"
)

func TestEmbeddedFSContainsBundle(t *testing.T) {
	sub := FS()
	for _, name := range []string{"index.html", "term.js", "term.css"} {
		data, err := fs.ReadFile(sub, name)
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		if len(data) == 0 {
			t.Fatalf("%s is empty", name)
		}
	}
}

func TestBindMobileTermRPCSafe(t *testing.T) {
	reg := NewRegistry()
	// Ensure mygo.BindAs accepts MobileTerm without panicking on non-JSON methods.
	mygo.BindAs("MobileTerm", reg.RPC())
}

func TestRingBufferWrapAround(t *testing.T) {
	rb := newRingBuffer(8)
	rb.Write([]byte("abcd"))
	if got := string(rb.Bytes()); got != "abcd" {
		t.Fatalf("got %q want abcd", got)
	}
	rb.Write([]byte("efghij"))
	if got := string(rb.Bytes()); got != "cdefghij" {
		t.Fatalf("got %q want cdefghij", got)
	}
	rb.Write([]byte("0123456789"))
	if got := string(rb.Bytes()); got != "23456789" {
		t.Fatalf("got %q want 23456789", got)
	}
}

func TestMobileTermBridgeRoundTripAndReplay(t *testing.T) {
	reg := NewRegistry()
	mt := reg.RPC()
	var (
		mu        sync.Mutex
		gotInput  []byte
		gotCols   int
		gotRows   int
		gotCWD    string
		gotURL    string
		outChunks []byte
	)
	sb := reg.Register("s1", SessionHooks{
		OnInput:   func(b []byte) { mu.Lock(); gotInput = append(gotInput, b...); mu.Unlock() },
		OnResize:  func(c, r int) { mu.Lock(); gotCols, gotRows = c, r; mu.Unlock() },
		OnCWD:     func(d string) { mu.Lock(); gotCWD = d; mu.Unlock() },
		OnOpenURL: func(u string) { mu.Lock(); gotURL = u; mu.Unlock() },
	})
	defer reg.Unregister("s1")

	dummyPage := &mygo.Page{}
	sb.emitOut = func(_ *mygo.Page, ev TermOutputEvent) {
		raw, err := base64.StdEncoding.DecodeString(ev.Data)
		if err != nil {
			t.Errorf("decode output: %v", err)
			return
		}
		mu.Lock()
		outChunks = append(outChunks, raw...)
		mu.Unlock()
	}

	// Output before Ready is buffered and replayed on Ready.
	sb.AttachPage(dummyPage)
	sb.WriteOutput([]byte("welcome\r\n"))
	mt.Ready(context.Background(), "s1", 90, 30)

	// Subsequent output is coalesced and flushed.
	sb.WriteOutput([]byte("$ ls\r\n"))
	time.Sleep(40 * time.Millisecond)

	mu.Lock()
	if !bytes.Equal(outChunks, []byte("welcome\r\n$ ls\r\n")) {
		t.Fatalf("unexpected output chunks: %q", string(outChunks))
	}
	if gotCols != 90 || gotRows != 30 {
		t.Fatalf("unexpected size: %dx%d", gotCols, gotRows)
	}
	mu.Unlock()

	mt.Send(context.Background(), "s1", base64.StdEncoding.EncodeToString([]byte("uname -a\r")))
	mt.CWD(context.Background(), "s1", "/var/log")
	mt.OpenURL(context.Background(), "s1", "javascript:alert(1)")
	mt.OpenURL(context.Background(), "s1", "https://ssh.mewoo.us")

	mu.Lock()
	defer mu.Unlock()
	if string(gotInput) != "uname -a\r" {
		t.Fatalf("gotInput = %q", string(gotInput))
	}
	if gotCWD != "/var/log" {
		t.Fatalf("gotCWD = %q", gotCWD)
	}
	if gotURL != "https://ssh.mewoo.us" {
		t.Fatalf("gotURL = %q", gotURL)
	}
}

func TestMobileTermBridgeCloseNoResurrectionAndSecurityGuards(t *testing.T) {
	reg := NewRegistry()
	mt := reg.RPC()

	var (
		mu       sync.Mutex
		gotURLs  []string
		gotSizes []int
		emitted  int
	)
	sb := reg.Register("s-guard", SessionHooks{
		OnOpenURL:  func(u string) { mu.Lock(); gotURLs = append(gotURLs, u); mu.Unlock() },
		OnFontSize: func(sz int) { mu.Lock(); gotSizes = append(gotSizes, sz); mu.Unlock() },
	})
	defer reg.Unregister("s-guard")

	ownerPage := &mygo.Page{}
	otherPage := &mygo.Page{}
	sb.AttachPage(ownerPage)
	sb.emitOut = func(_ *mygo.Page, _ TermOutputEvent) {
		mu.Lock()
		emitted++
		mu.Unlock()
	}

	// Cross-page ownership isolation check.
	if !sb.ownedBy(ownerPage) {
		t.Fatalf("expected ownerPage to own bridge")
	}
	if sb.ownedBy(otherPage) {
		t.Fatalf("expected otherPage to be rejected by ownedBy")
	}

	// OpenURL rejects empty hosts and non-http(s) schemes.
	for _, bad := range []string{"javascript:alert(1)", "file:///etc/passwd", "https:///nohost", "http://", "ftp://example.com"} {
		mt.OpenURL(context.Background(), "s-guard", bad)
	}
	mt.OpenURL(context.Background(), "s-guard", "https://ssh.mewoo.us/docs")

	// FontSizeChanged enforces 10..24 range.
	mt.FontSizeChanged(context.Background(), "s-guard", 9)
	mt.FontSizeChanged(context.Background(), "s-guard", 25)
	mt.FontSizeChanged(context.Background(), "s-guard", 10)
	mt.FontSizeChanged(context.Background(), "s-guard", 18)

	mu.Lock()
	if len(gotURLs) != 1 || gotURLs[0] != "https://ssh.mewoo.us/docs" {
		t.Fatalf("unexpected allowed URLs: %v", gotURLs)
	}
	if len(gotSizes) != 2 || gotSizes[0] != 10 || gotSizes[1] != 18 {
		t.Fatalf("unexpected font sizes: %v", gotSizes)
	}
	mu.Unlock()

	// Closing the bridge must prevent Ready from resurrecting it or replaying output.
	sb.WriteOutput([]byte("before-close"))
	sb.Close()
	mt.Ready(context.Background(), "s-guard", 80, 24)
	sb.WriteOutput([]byte("after-close"))
	time.Sleep(25 * time.Millisecond)

	mu.Lock()
	if emitted != 0 {
		t.Fatalf("closed bridge must not emit output, got %d", emitted)
	}
	mu.Unlock()
}
