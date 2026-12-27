package mobileupdate

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func genTestKeyPair(t *testing.T) (pubB64 string, priv ed25519.PrivateKey) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	return base64.StdEncoding.EncodeToString(pub), priv
}

func TestCompareVersion(t *testing.T) {
	cases := []struct {
		a, b string
		want int
	}{
		{"2.0.16", "2.0.16", 0},
		{"v2.0.16", "2.0.16", 0},
		{"2.0.17", "2.0.16", 1},
		{"2.0.16", "2.0.17", -1},
		{"2.1.0", "2.0.99", 1},
		{"2.0.17-beta.1", "2.0.17", -1},
		{"2.0.17", "2.0.17-beta.1", 1},
		{"2.0.17-beta.2", "2.0.17-beta.1", 1},
		{"2.0.17-beta.10", "2.0.17-beta.2", 1},
		{"2.0.17-rc.1", "2.0.17-beta.9", 1},
		{"2.0.17+build.1", "2.0.17+build.99", 0},
	}
	for _, tc := range cases {
		if got := CompareVersion(tc.a, tc.b); got != tc.want {
			t.Errorf("CompareVersion(%q, %q) = %d, want %d", tc.a, tc.b, got, tc.want)
		}
	}
}

func TestManifestURLAndArchNormalization(t *testing.T) {
	if got := ManifestURL("https://ssh.mewoo.us/downloads/", "arm64"); got != "https://ssh.mewoo.us/downloads/update-android-arm64.json" {
		t.Fatalf("unexpected url: %s", got)
	}
	if got := ManifestURL("", "amd64"); got != DefaultFeedBaseURL+"/update-android-amd64.json" {
		t.Fatalf("unexpected default url: %s", got)
	}
	if got := ManifestURL("https://example.com/dl", "unknown-arch"); got != "https://example.com/dl/update-android-arm64.json" {
		t.Fatalf("expected fallback arm64, got: %s", got)
	}
	if got := ManifestURL("https://example.com/dl", "arm"); got != "https://example.com/dl/update-android-arm.json" {
		t.Fatalf("unexpected arm url: %s", got)
	}
}

func TestValidateUpdateURLAndRedirectEnforcement(t *testing.T) {
	valid := []string{
		"https://ssh.mewoo.us/downloads/update-android-arm64.json",
		"http://127.0.0.1:8080/update-android-arm64.json",
		"http://[::1]:8080/mewossh.apk",
		"http://localhost:9000/mewossh.apk",
	}
	for _, u := range valid {
		if err := ValidateUpdateURL(u); err != nil {
			t.Errorf("expected valid URL %q, got err: %v", u, err)
		}
	}

	invalid := []string{
		"",
		"http://ssh.mewoo.us/downloads/update-android-arm64.json",
		"http://192.168.1.2/update.json",
		"file:///etc/passwd",
		"javascript:alert(1)",
		"ftp://example.com/app.apk",
	}
	for _, u := range invalid {
		if err := ValidateUpdateURL(u); err == nil {
			t.Errorf("expected error for invalid URL %q", u)
		}
	}

	// Verify HTTPS -> HTTP downgrade redirect is rejected even to loopback.
	httpSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer httpSrv.Close()

	httpsSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, httpSrv.URL+"/downgraded.json", http.StatusFound)
	}))
	defer httpsSrv.Close()

	pubB64, _ := genTestKeyPair(t)
	client := &Client{
		HTTPClient:  httpsSrv.Client(),
		FeedBaseURL: httpsSrv.URL,
		PublicKey:   pubB64,
		Arch:        "arm64",
	}
	if _, err := client.Check(context.Background(), "2.0.16"); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected HTTPS->HTTP redirect downgrade rejection, got: %v", err)
	}
}

func TestCheckFeedNotFoundAndValidManifest(t *testing.T) {
	pubB64, priv := genTestKeyPair(t)
	apkBytes := bytes.Repeat([]byte("PK\x03\x04mewossh-apk"), 1024)
	tmpAPK := filepath.Join(t.TempDir(), "mewossh-2.0.17.apk")
	if err := os.WriteFile(tmpAPK, apkBytes, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var srvURL string
	mux := http.NewServeMux()
	mux.HandleFunc("/missing/update-android-arm64.json", func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	mux.HandleFunc("/feed/update-android-arm64.json", func(w http.ResponseWriter, r *http.Request) {
		m, err := SignAPKManifest(tmpAPK, "2.0.17", "### 新增\n- 手机端自动更新", srvURL+"/feed/mewossh-2.0.17.apk", priv)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(m)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL = srv.URL

	c404 := &Client{HTTPClient: srv.Client(), FeedBaseURL: srv.URL + "/missing", PublicKey: pubB64, Arch: "arm64"}
	if _, err := c404.Check(context.Background(), "2.0.16"); !errors.Is(err, ErrFeedNotFound) {
		t.Fatalf("expected ErrFeedNotFound on 404, got: %v", err)
	}

	cOK := &Client{HTTPClient: srv.Client(), FeedBaseURL: srv.URL + "/feed", PublicKey: pubB64, Arch: "arm64"}
	res, err := cOK.Check(context.Background(), "2.0.16")
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !res.Available || res.Manifest.Version != "2.0.17" || !strings.Contains(res.Manifest.Notes, "自动更新") {
		t.Fatalf("unexpected CheckResult: %+v", res)
	}

	resSame, err := cOK.Check(context.Background(), "2.0.17")
	if err != nil {
		t.Fatalf("Check same version: %v", err)
	}
	if resSame.Available {
		t.Fatalf("expected Available=false when current equals manifest version")
	}
}

func TestDownloadAndVerifySuccessTamperedAndSizeMismatch(t *testing.T) {
	pubB64, priv := genTestKeyPair(t)
	apkBytes := bytes.Repeat([]byte("MewoSSH-Android-Payload-0123456789abcdef"), 2048)
	tmpAPK := filepath.Join(t.TempDir(), "mewossh-2.1.0.apk")
	if err := os.WriteFile(tmpAPK, apkBytes, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	tamperedBytes := append([]byte(nil), apkBytes...)
	tamperedBytes[len(tamperedBytes)/2] ^= 0xFF
	shortBytes := apkBytes[:len(apkBytes)-128]

	mux := http.NewServeMux()
	mux.HandleFunc("/ok.apk", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(apkBytes)
	})
	mux.HandleFunc("/tampered.apk", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(tamperedBytes)
	})
	mux.HandleFunc("/short.apk", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(shortBytes)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	manifest, err := SignAPKManifest(tmpAPK, "2.1.0", "release notes", srv.URL+"/ok.apk", priv)
	if err != nil {
		t.Fatalf("SignAPKManifest: %v", err)
	}

	client := &Client{HTTPClient: srv.Client(), FeedBaseURL: srv.URL, PublicKey: pubB64, Arch: "arm64"}
	destDir := filepath.Join(t.TempDir(), "updates")
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	staleAPK := filepath.Join(destDir, "mewossh-2.0.15.apk")
	if err := os.WriteFile(staleAPK, []byte("stale"), 0o600); err != nil {
		t.Fatalf("WriteFile stale: %v", err)
	}

	var progressCalls int
	var lastDownloaded, lastTotal int64
	gotPath, err := client.DownloadAndVerify(context.Background(), manifest, destDir, func(d, tot int64) {
		progressCalls++
		lastDownloaded = d
		lastTotal = tot
	})
	if err != nil {
		t.Fatalf("DownloadAndVerify valid: %v", err)
	}
	if filepath.Base(gotPath) != "mewossh-2.1.0.apk" {
		t.Fatalf("unexpected filename: %s", gotPath)
	}
	if _, err := os.Stat(staleAPK); !os.IsNotExist(err) {
		t.Fatalf("expected stale APK to be cleaned up")
	}
	if progressCalls == 0 || lastDownloaded != int64(len(apkBytes)) || lastTotal != int64(len(apkBytes)) {
		t.Fatalf("unexpected progress: calls=%d downloaded=%d total=%d", progressCalls, lastDownloaded, lastTotal)
	}

	// VerifyAPKFile succeeds on intact file and fails after tampering.
	if err := VerifyAPKFile(gotPath, pubB64, manifest.Signature, manifest.Size); err != nil {
		t.Fatalf("VerifyAPKFile intact: %v", err)
	}
	if err := os.WriteFile(gotPath, tamperedBytes, 0o600); err != nil {
		t.Fatalf("tamper cached file: %v", err)
	}
	if err := VerifyAPKFile(gotPath, pubB64, manifest.Signature, manifest.Size); err == nil {
		t.Fatalf("expected VerifyAPKFile to reject tampered APK")
	}

	// Tampered download must fail and leave no .part or .apk file.
	tamperedManifest := manifest
	tamperedManifest.URL = srv.URL + "/tampered.apk"
	tamperedDir := filepath.Join(t.TempDir(), "tampered")
	if _, err := client.DownloadAndVerify(context.Background(), tamperedManifest, tamperedDir, nil); err == nil {
		t.Fatalf("expected tampered download to fail signature check")
	}
	entries, _ := os.ReadDir(tamperedDir)
	if len(entries) != 0 {
		t.Fatalf("expected .part cleanup after tampered download, found %d files", len(entries))
	}

	// Size mismatch download must fail and clean up .part.
	shortManifest := manifest
	shortManifest.URL = srv.URL + "/short.apk"
	shortDir := filepath.Join(t.TempDir(), "short")
	if _, err := client.DownloadAndVerify(context.Background(), shortManifest, shortDir, nil); err == nil {
		t.Fatalf("expected size mismatch download to fail")
	}
	entries, _ = os.ReadDir(shortDir)
	if len(entries) != 0 {
		t.Fatalf("expected .part cleanup after size mismatch, found %d files", len(entries))
	}
}

func TestParsePrivateKeyAndSignatureCompatibility(t *testing.T) {
	pubB64, priv := genTestKeyPair(t)
	privB64 := base64.StdEncoding.EncodeToString(priv)

	parsedPriv, err := ParsePrivateKey(privB64)
	if err != nil {
		t.Fatalf("ParsePrivateKey: %v", err)
	}
	parsedPub, err := ParsePublicKey(pubB64)
	if err != nil {
		t.Fatalf("ParsePublicKey: %v", err)
	}

	payload := []byte("apk-bytes")
	digest := sha256.Sum256(payload)
	sig := ed25519.Sign(parsedPriv, digest[:])
	if !ed25519.Verify(parsedPub, digest[:], sig) {
		t.Fatalf("Ed25519 round-trip verification failed")
	}
	if _, err := ParsePrivateKey("not-base64"); err == nil {
		t.Fatalf("expected invalid private key error")
	}
}

func TestHTTPSFeedRejectsLoopbackHTTPDownloadURL(t *testing.T) {
	pubB64, priv := genTestKeyPair(t)
	apkBytes := bytes.Repeat([]byte("MewoSSH"), 256)
	tmpAPK := filepath.Join(t.TempDir(), "mewossh-2.2.0.apk")
	if err := os.WriteFile(tmpAPK, apkBytes, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	httpAPK := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(apkBytes)
	}))
	defer httpAPK.Close()

	httpsFeed := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m, err := SignAPKManifest(tmpAPK, "2.2.0", "notes", httpAPK.URL+"/mewossh-2.2.0.apk", priv)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(m)
	}))
	defer httpsFeed.Close()

	client := &Client{
		HTTPClient:  httpsFeed.Client(),
		FeedBaseURL: httpsFeed.URL,
		PublicKey:   pubB64,
		Arch:        "arm64",
	}
	if _, err := client.Check(context.Background(), "2.0.16"); err == nil || !strings.Contains(err.Error(), "downgrade") {
		t.Fatalf("expected HTTPS feed to reject http:// loopback download URL, got: %v", err)
	}

	// ValidateHTTPSURL must reject loopback HTTP as well.
	if err := ValidateHTTPSURL("http://127.0.0.1:8080/a.apk"); err == nil {
		t.Fatalf("expected ValidateHTTPSURL to reject loopback http")
	}
	if err := ValidateHTTPSURL("https://ssh.mewoo.us/downloads/mewossh-2.2.0.apk"); err != nil {
		t.Fatalf("expected ValidateHTTPSURL to accept https: %v", err)
	}
}

func TestOversizedManifestOversizedChunkedAPKAndStallTimeout(t *testing.T) {
	pubB64, priv := genTestKeyPair(t)
	smallAPK := bytes.Repeat([]byte("A"), 4096)
	tmpAPK := filepath.Join(t.TempDir(), "mewossh-2.2.0.apk")
	if err := os.WriteFile(tmpAPK, smallAPK, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	stallRelease := make(chan struct{})
	defer close(stallRelease)

	mux := http.NewServeMux()
	mux.HandleFunc("/big/update-android-arm64.json", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bytes.Repeat([]byte(" "), MaxManifestSize+64))
	})
	mux.HandleFunc("/chunked-oversize.apk", func(w http.ResponseWriter, r *http.Request) {
		// Flush immediately so Go uses chunked transfer encoding with no Content-Length.
		flusher, _ := w.(http.Flusher)
		chunk := bytes.Repeat([]byte("X"), 1024)
		for range 8 {
			_, _ = w.Write(chunk)
			if flusher != nil {
				flusher.Flush()
			}
		}
	})
	mux.HandleFunc("/stalled.apk", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "4096")
		_, _ = w.Write(smallAPK[:512])
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-stallRelease:
		}
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	// 1. Oversized manifest (> MaxManifestSize) must be rejected.
	cBig := &Client{HTTPClient: srv.Client(), FeedBaseURL: srv.URL + "/big", PublicKey: pubB64, Arch: "arm64"}
	if _, err := cBig.Check(context.Background(), "2.0.16"); err == nil || !strings.Contains(err.Error(), "exceeds maximum") {
		t.Fatalf("expected oversized manifest rejection, got: %v", err)
	}

	// 2. Oversized chunked APK stream (no Content-Length, exceeds m.Size) must fail & clean up temp file.
	mChunked, err := SignAPKManifest(tmpAPK, "2.2.0", "", srv.URL+"/chunked-oversize.apk", priv)
	if err != nil {
		t.Fatalf("SignAPKManifest: %v", err)
	}
	cChunked := &Client{HTTPClient: srv.Client(), FeedBaseURL: srv.URL, PublicKey: pubB64, Arch: "arm64"}
	chunkDir := filepath.Join(t.TempDir(), "chunked")
	if _, err := cChunked.DownloadAndVerify(context.Background(), mChunked, chunkDir, nil); err == nil || !strings.Contains(err.Error(), "exceeds expected size") {
		t.Fatalf("expected chunked oversize rejection, got: %v", err)
	}
	if entries, _ := os.ReadDir(chunkDir); len(entries) != 0 {
		t.Fatalf("expected temp cleanup after chunked oversize, found %d files", len(entries))
	}

	// 3. Stalled download watchdog must cancel and return ErrDownloadStalled cleanly.
	mStall, err := SignAPKManifest(tmpAPK, "2.2.0", "", srv.URL+"/stalled.apk", priv)
	if err != nil {
		t.Fatalf("SignAPKManifest stall: %v", err)
	}
	cStall := &Client{
		HTTPClient:   srv.Client(),
		FeedBaseURL:  srv.URL,
		PublicKey:    pubB64,
		Arch:         "arm64",
		stallTimeout: 120 * time.Millisecond,
	}
	stallDir := filepath.Join(t.TempDir(), "stalled")
	if _, err := cStall.DownloadAndVerify(context.Background(), mStall, stallDir, nil); !errors.Is(err, ErrDownloadStalled) {
		t.Fatalf("expected ErrDownloadStalled, got: %v", err)
	}
	if entries, _ := os.ReadDir(stallDir); len(entries) != 0 {
		t.Fatalf("expected temp cleanup after stalled download, found %d files", len(entries))
	}

	// 4. Zero-size manifest must be rejected by DownloadAndVerify.
	mZero := mChunked
	mZero.Size = 0
	if _, err := cChunked.DownloadAndVerify(context.Background(), mZero, chunkDir, nil); err == nil {
		t.Fatalf("expected m.Size=0 to be rejected")
	}
}

func TestCancelThenImmediateRetryConcurrentTempFiles(t *testing.T) {
	pubB64, priv := genTestKeyPair(t)
	apkBytes := bytes.Repeat([]byte("ConcurrentRetryAPK"), 4096)
	tmpAPK := filepath.Join(t.TempDir(), "mewossh-2.3.0.apk")
	if err := os.WriteFile(tmpAPK, apkBytes, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	firstStarted := make(chan struct{})
	firstGate := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/slow.apk", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(apkBytes[:1024])
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		close(firstStarted)
		<-firstGate
	})
	mux.HandleFunc("/fast.apk", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(apkBytes)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	mSlow, err := SignAPKManifest(tmpAPK, "2.3.0", "", srv.URL+"/slow.apk", priv)
	if err != nil {
		t.Fatalf("SignAPKManifest slow: %v", err)
	}
	mFast, err := SignAPKManifest(tmpAPK, "2.3.0", "", srv.URL+"/fast.apk", priv)
	if err != nil {
		t.Fatalf("SignAPKManifest fast: %v", err)
	}

	destDir := filepath.Join(t.TempDir(), "updates")
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	staleAPK := filepath.Join(destDir, "mewossh-2.0.10.apk")
	if err := os.WriteFile(staleAPK, []byte("old"), 0o600); err != nil {
		t.Fatalf("WriteFile stale: %v", err)
	}

	client := &Client{HTTPClient: srv.Client(), FeedBaseURL: srv.URL, PublicKey: pubB64, Arch: "arm64"}
	ctx1, cancel1 := context.WithCancel(context.Background())

	var wg sync.WaitGroup
	var err1 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, err1 = client.DownloadAndVerify(ctx1, mSlow, destDir, nil)
	}()

	<-firstStarted
	cancel1()

	// Start retry IMMEDIATELY while first attempt's goroutine may still be tearing down.
	gotPath, err2 := client.DownloadAndVerify(context.Background(), mFast, destDir, nil)
	close(firstGate)
	wg.Wait()

	if err1 == nil {
		t.Fatalf("expected cancelled first download to fail")
	}
	if err2 != nil {
		t.Fatalf("expected immediate retry download to succeed, got: %v", err2)
	}
	if err := VerifyAPKFile(gotPath, pubB64, mFast.Signature, mFast.Size); err != nil {
		t.Fatalf("VerifyAPKFile after retry: %v", err)
	}
	if _, err := os.Stat(staleAPK); !os.IsNotExist(err) {
		t.Fatalf("expected stale APK to be removed after retry succeeded")
	}
}

func TestDefaultsMatchMyGoConfigAndFilenameLengthCap(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "mygo.json"))
	if err != nil {
		t.Fatalf("read mygo.json: %v", err)
	}
	var cfg struct {
		Updates struct {
			PublicKey string `json:"publicKey"`
			URL       string `json:"url"`
		} `json:"updates"`
	}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		t.Fatalf("unmarshal mygo.json: %v", err)
	}
	if DefaultPublicKey != cfg.Updates.PublicKey {
		t.Fatalf("DefaultPublicKey %q != mygo.json %q", DefaultPublicKey, cfg.Updates.PublicKey)
	}
	if DefaultFeedBaseURL != cfg.Updates.URL {
		t.Fatalf("DefaultFeedBaseURL %q != mygo.json %q", DefaultFeedBaseURL, cfg.Updates.URL)
	}

	longVer := strings.Repeat("1234567890", 20)
	safe := sanitizeVersionFilename(longVer)
	if len(safe) > maxVersionFilenameLen {
		t.Fatalf("sanitizeVersionFilename exceeded cap %d: len=%d", maxVersionFilenameLen, len(safe))
	}
}
