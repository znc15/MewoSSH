package mobileupdate

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	DefaultFeedBaseURL           = "https://ssh.mewoo.us/downloads"
	DefaultPublicKey             = "juxxfTPSYEooE+ygyaq9/CoZIQv5r38CZWwisbPE4I4="
	MaxManifestSize              = 1 << 20   // 1 MiB
	MaxAPKSize                   = 256 << 20 // 256 MiB
	maxRedirects                 = 10
	defaultResponseHeaderTimeout = 30 * time.Second
	defaultDownloadStallTimeout  = 60 * time.Second
	maxVersionFilenameLen        = 64
)

// ErrFeedNotFound is returned when the target manifest URL returns HTTP 404.
var ErrFeedNotFound = errors.New("mobileupdate: update feed not found")

// ErrDownloadStalled is returned when an APK download receives no bytes within
// the stall watchdog interval.
var ErrDownloadStalled = errors.New("mobileupdate: download stalled")

// Manifest matches MyGo's signed update manifest JSON schema.
// Signature is the base64-encoded Ed25519 signature over the 32-byte SHA-256
// digest of the APK bytes.
type Manifest struct {
	Version   string `json:"version"`
	Notes     string `json:"notes,omitempty"`
	Date      string `json:"date,omitempty"`
	URL       string `json:"url"`
	Size      int64  `json:"size"`
	Signature string `json:"signature"`
}

// CheckResult describes the outcome of comparing the signed manifest with the
// currently running version.
type CheckResult struct {
	Available      bool
	CurrentVersion string
	Manifest       Manifest
}

// Client fetches signed Android update manifests and downloads/verifies APKs.
type Client struct {
	HTTPClient   *http.Client
	FeedBaseURL  string
	PublicKey    string
	Arch         string
	stallTimeout time.Duration
}

// NewClient constructs a Client using MewoSSH's production feed and public key.
func NewClient() *Client {
	return &Client{
		FeedBaseURL: DefaultFeedBaseURL,
		PublicKey:   DefaultPublicKey,
		Arch:        NormalizeArch(runtime.GOARCH),
	}
}

// NormalizeArch maps Android ABI and Go arch names onto canonical update target
// architectures ("arm64", "arm", "amd64"), defaulting to "arm64".
func NormalizeArch(arch string) string {
	switch strings.ToLower(strings.TrimSpace(arch)) {
	case "arm64", "aarch64", "arm64-v8a":
		return "arm64"
	case "arm", "armeabi-v7a":
		return "arm"
	case "amd64", "x86_64":
		return "amd64"
	default:
		return "arm64"
	}
}

// ManifestURL builds the per-architecture Android manifest URL.
func ManifestURL(baseURL, arch string) string {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = DefaultFeedBaseURL
	}
	return fmt.Sprintf("%s/update-android-%s.json", base, NormalizeArch(arch))
}

// ParsePublicKey decodes a base64-encoded 32-byte Ed25519 public key.
func ParsePublicKey(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("mobileupdate: invalid Ed25519 public key")
	}
	return ed25519.PublicKey(b), nil
}

// ParsePrivateKey decodes a base64-encoded 64-byte Ed25519 private key
// matching the format emitted by `mygo keygen`.
func ParsePrivateKey(s string) (ed25519.PrivateKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PrivateKeySize {
		return nil, errors.New("mobileupdate: invalid Ed25519 private key")
	}
	return ed25519.PrivateKey(b), nil
}

func decodeSignature(signatureB64 string) ([]byte, error) {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(signatureB64))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return nil, errors.New("mobileupdate: invalid Ed25519 signature")
	}
	return sig, nil
}

// ValidateHTTPSURL strictly requires an absolute https:// URL with a non-empty host.
func ValidateHTTPSURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("mobileupdate: empty URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || !u.IsAbs() || u.Hostname() == "" {
		return fmt.Errorf("mobileupdate: invalid URL %q", trimmed)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return fmt.Errorf("mobileupdate: URL must use HTTPS: %q", trimmed)
	}
	return nil
}

// ValidateUpdateURL enforces HTTPS for all remote update URLs while permitting
// loopback HTTP endpoints for local unit tests.
func ValidateUpdateURL(raw string) error {
	return validateUpdateURL(raw)
}

func validateUpdateURL(raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return errors.New("mobileupdate: empty URL")
	}
	u, err := url.Parse(trimmed)
	if err != nil || !u.IsAbs() || u.Hostname() == "" {
		return fmt.Errorf("mobileupdate: invalid URL %q", trimmed)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme == "https" {
		return nil
	}
	if scheme == "http" {
		host := strings.ToLower(u.Hostname())
		if host == "127.0.0.1" || host == "::1" || host == "localhost" {
			return nil
		}
	}
	return fmt.Errorf("mobileupdate: URL must use HTTPS: %q", trimmed)
}

// CompareVersion compares two SemVer strings (stripping leading "v" and "+build"
// metadata). Numbers compare numerically and prereleases sort before releases,
// matching mygo/internal/update.Compare.
func CompareVersion(a, b string) int {
	a = strings.TrimPrefix(strings.TrimSpace(a), "v")
	b = strings.TrimPrefix(strings.TrimSpace(b), "v")
	a, _, _ = strings.Cut(a, "+")
	b, _, _ = strings.Cut(b, "+")
	ar, apre, _ := strings.Cut(a, "-")
	br, bpre, _ := strings.Cut(b, "-")
	if c := compareFields(ar, br); c != 0 {
		return c
	}
	switch {
	case apre == bpre:
		return 0
	case apre == "":
		return 1
	case bpre == "":
		return -1
	}
	return compareFields(apre, bpre)
}

func compareFields(a, b string) int {
	af, bf := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < len(af) || i < len(bf); i++ {
		var x, y string
		if i < len(af) {
			x = af[i]
		}
		if i < len(bf) {
			y = bf[i]
		}
		switch {
		case x == y:
			continue
		case x == "":
			return -1
		case y == "":
			return 1
		}
		xnum, ynum := isDecimal(x), isDecimal(y)
		switch {
		case xnum && ynum:
			return compareDecimal(x, y)
		case xnum:
			return -1
		case ynum:
			return 1
		}
		return strings.Compare(x, y)
	}
	return 0
}

func isDecimal(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func compareDecimal(a, b string) int {
	a, b = strings.TrimLeft(a, "0"), strings.TrimLeft(b, "0")
	if a == "" {
		a = "0"
	}
	if b == "" {
		b = "0"
	}
	if len(a) != len(b) {
		if len(a) < len(b) {
			return -1
		}
		return 1
	}
	return strings.Compare(a, b)
}

func (c *Client) httpClient(defaultTimeout time.Duration, forDownload bool) *http.Client {
	var base http.Client
	if c != nil && c.HTTPClient != nil {
		base = *c.HTTPClient
	} else {
		base = http.Client{Timeout: defaultTimeout}
	}
	if forDownload {
		// Prevent a short client-level timeout from aborting large APK transfers;
		// rely on ResponseHeaderTimeout + per-read stall watchdog + caller ctx.
		base.Timeout = 0
		if base.Transport == nil {
			if dt, ok := http.DefaultTransport.(*http.Transport); ok {
				tr := dt.Clone()
				tr.ResponseHeaderTimeout = defaultResponseHeaderTimeout
				base.Transport = tr
			}
		}
	}
	prevCheck := base.CheckRedirect
	base.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("mobileupdate: too many redirects")
		}
		if err := validateUpdateURL(req.URL.String()); err != nil {
			return err
		}
		if len(via) > 0 {
			prevScheme := strings.ToLower(via[len(via)-1].URL.Scheme)
			nextScheme := strings.ToLower(req.URL.Scheme)
			if prevScheme == "https" && nextScheme != "https" {
				return errors.New("mobileupdate: refused HTTPS to HTTP redirect downgrade")
			}
		}
		if prevCheck != nil {
			return prevCheck(req, via)
		}
		return nil
	}
	return &base
}

func (c *Client) effectivePublicKey() (ed25519.PublicKey, error) {
	pub := DefaultPublicKey
	if c != nil && strings.TrimSpace(c.PublicKey) != "" {
		pub = c.PublicKey
	}
	return ParsePublicKey(pub)
}

func (c *Client) effectiveFeedBaseURL() string {
	if c != nil && strings.TrimSpace(c.FeedBaseURL) != "" {
		return c.FeedBaseURL
	}
	return DefaultFeedBaseURL
}

func (c *Client) effectiveArch() string {
	if c != nil && strings.TrimSpace(c.Arch) != "" {
		return NormalizeArch(c.Arch)
	}
	return NormalizeArch(runtime.GOARCH)
}

func (c *Client) effectiveStallTimeout() time.Duration {
	if c != nil && c.stallTimeout > 0 {
		return c.stallTimeout
	}
	return defaultDownloadStallTimeout
}

// Check fetches and validates the signed Android update manifest and compares
// its version against currentVersion.
func (c *Client) Check(ctx context.Context, currentVersion string) (*CheckResult, error) {
	if _, err := c.effectivePublicKey(); err != nil {
		return nil, err
	}
	feedURL := ManifestURL(c.effectiveFeedBaseURL(), c.effectiveArch())
	if err := validateUpdateURL(feedURL); err != nil {
		return nil, err
	}
	feedParsed, _ := url.Parse(feedURL)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, feedURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	uaVer := strings.TrimPrefix(strings.TrimSpace(currentVersion), "v")
	if uaVer == "" {
		uaVer = "unknown"
	}
	req.Header.Set("User-Agent", "MewoSSH-Mobile/"+uaVer)

	resp, err := c.httpClient(20*time.Second, false).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound {
		return nil, ErrFeedNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("mobileupdate: manifest HTTP %d", resp.StatusCode)
	}

	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxManifestSize+1))
	if err != nil {
		return nil, err
	}
	if len(body) > MaxManifestSize {
		return nil, errors.New("mobileupdate: manifest exceeds maximum allowed size")
	}

	var m Manifest
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, fmt.Errorf("mobileupdate: invalid manifest JSON: %w", err)
	}
	m.Version = strings.TrimPrefix(strings.TrimSpace(m.Version), "v")
	m.URL = strings.TrimSpace(m.URL)
	m.Signature = strings.TrimSpace(m.Signature)
	m.Notes = strings.TrimSpace(m.Notes)
	m.Date = strings.TrimSpace(m.Date)

	if m.Version == "" {
		return nil, errors.New("mobileupdate: manifest missing version")
	}
	if err := validateUpdateURL(m.URL); err != nil {
		return nil, err
	}
	if feedParsed != nil && strings.EqualFold(feedParsed.Scheme, "https") {
		if err := ValidateHTTPSURL(m.URL); err != nil {
			return nil, errors.New("mobileupdate: refused HTTPS feed downgrade to non-HTTPS download URL")
		}
	}
	if m.Size <= 0 || m.Size > MaxAPKSize {
		return nil, fmt.Errorf("mobileupdate: invalid manifest APK size %d", m.Size)
	}
	if _, err := decodeSignature(m.Signature); err != nil {
		return nil, err
	}

	return &CheckResult{
		Available:      CompareVersion(m.Version, currentVersion) > 0,
		CurrentVersion: strings.TrimPrefix(strings.TrimSpace(currentVersion), "v"),
		Manifest:       m,
	}, nil
}

func sanitizeVersionFilename(version string) string {
	v := strings.TrimPrefix(strings.TrimSpace(version), "v")
	var b strings.Builder
	b.Grow(min(len(v), maxVersionFilenameLen))
	for i := range len(v) {
		if b.Len() >= maxVersionFilenameLen {
			break
		}
		ch := v[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') ||
			(ch >= '0' && ch <= '9') || ch == '.' || ch == '_' || ch == '-' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('_')
		}
	}
	safe := strings.Trim(b.String(), "._-")
	if safe == "" {
		return "update"
	}
	return safe
}

func cleanStaleUpdateFiles(dir, keepName string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == keepName {
			continue
		}
		lower := strings.ToLower(e.Name())
		if strings.HasSuffix(lower, ".apk") || strings.HasSuffix(lower, ".part") {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

// DownloadAndVerify downloads the APK described by m into destDir using a
// per-attempt temp file, verifies its exact size and Ed25519 signature over the
// SHA-256 digest before renaming into place, cleans stale files only after
// success, and deletes only its own temp file on error or cancel.
func (c *Client) DownloadAndVerify(ctx context.Context, m Manifest, destDir string, onProgress func(downloaded, total int64)) (string, error) {
	pubKey, err := c.effectivePublicKey()
	if err != nil {
		return "", err
	}
	sigBytes, err := decodeSignature(m.Signature)
	if err != nil {
		return "", err
	}
	if err := validateUpdateURL(m.URL); err != nil {
		return "", err
	}
	if m.Size <= 0 || m.Size > MaxAPKSize {
		return "", fmt.Errorf("mobileupdate: invalid APK size %d", m.Size)
	}
	if strings.TrimSpace(destDir) == "" {
		return "", errors.New("mobileupdate: empty destination directory")
	}
	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", err
	}

	finalName := fmt.Sprintf("mewossh-%s.apk", sanitizeVersionFilename(m.Version))
	finalPath := filepath.Join(destDir, finalName)

	reqCtx, reqCancel := context.WithCancelCause(ctx)
	defer reqCancel(nil)

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, m.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "MewoSSH-Mobile")

	resp, err := c.httpClient(0, true).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("mobileupdate: download HTTP %d", resp.StatusCode)
	}

	if resp.ContentLength > MaxAPKSize {
		return "", fmt.Errorf("mobileupdate: download exceeds max APK size (%d)", resp.ContentLength)
	}
	if resp.ContentLength > 0 && resp.ContentLength != m.Size {
		return "", fmt.Errorf("mobileupdate: APK size mismatch (header %d, expected %d)", resp.ContentLength, m.Size)
	}

	f, err := os.CreateTemp(destDir, "mewossh-*.apk.part")
	if err != nil {
		return "", err
	}
	partPath := f.Name()
	_ = f.Chmod(0o600)
	cleanupPart := func() {
		_ = f.Close()
		_ = os.Remove(partPath)
	}

	stallDur := c.effectiveStallTimeout()
	var stallTimer *time.Timer
	if stallDur > 0 {
		stallTimer = time.AfterFunc(stallDur, func() {
			reqCancel(ErrDownloadStalled)
		})
		defer stallTimer.Stop()
	}

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, MaxAPKSize+1)
	buf := make([]byte, 32*1024)
	var downloaded int64
	if onProgress != nil {
		onProgress(0, m.Size)
	}
	for {
		n, readErr := limited.Read(buf)
		if n > 0 {
			if stallTimer != nil {
				stallTimer.Reset(stallDur)
			}
			downloaded += int64(n)
			if downloaded > MaxAPKSize {
				cleanupPart()
				return "", errors.New("mobileupdate: downloaded APK exceeds maximum allowed size")
			}
			if downloaded > m.Size {
				cleanupPart()
				return "", fmt.Errorf("mobileupdate: downloaded APK exceeds expected size %d", m.Size)
			}
			if _, wErr := f.Write(buf[:n]); wErr != nil {
				cleanupPart()
				return "", wErr
			}
			_, _ = hasher.Write(buf[:n])
			if onProgress != nil {
				onProgress(downloaded, m.Size)
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			cleanupPart()
			if errors.Is(context.Cause(reqCtx), ErrDownloadStalled) {
				return "", ErrDownloadStalled
			}
			return "", readErr
		}
	}
	if stallTimer != nil {
		stallTimer.Stop()
	}

	if err := reqCtx.Err(); err != nil {
		cleanupPart()
		if errors.Is(context.Cause(reqCtx), ErrDownloadStalled) {
			return "", ErrDownloadStalled
		}
		return "", err
	}
	if downloaded != m.Size {
		cleanupPart()
		return "", fmt.Errorf("mobileupdate: downloaded size %d does not match manifest size %d", downloaded, m.Size)
	}

	digest := hasher.Sum(nil)
	if !ed25519.Verify(pubKey, digest, sigBytes) {
		cleanupPart()
		return "", errors.New("mobileupdate: APK signature verification failed")
	}

	if err := f.Sync(); err != nil {
		cleanupPart()
		return "", err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(partPath)
		return "", err
	}
	if err := os.Rename(partPath, finalPath); err != nil {
		_ = os.Remove(partPath)
		return "", err
	}
	cleanStaleUpdateFiles(destDir, finalName)
	return finalPath, nil
}

// VerifyAPKFile re-verifies a locally cached APK file against the expected
// Ed25519 public key, signature, and byte size before invoking the installer.
func VerifyAPKFile(path, publicKeyB64, signatureB64 string, expectedSize int64) error {
	pubKey, err := ParsePublicKey(publicKeyB64)
	if err != nil {
		return err
	}
	sigBytes, err := decodeSignature(signatureB64)
	if err != nil {
		return err
	}
	if strings.TrimSpace(path) == "" {
		return errors.New("mobileupdate: empty APK path")
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("mobileupdate: APK path is not a regular file")
	}
	if info.Size() <= 0 || info.Size() > MaxAPKSize {
		return fmt.Errorf("mobileupdate: APK file size %d out of range", info.Size())
	}
	if expectedSize > 0 && info.Size() != expectedSize {
		return fmt.Errorf("mobileupdate: APK file size %d does not match expected %d", info.Size(), expectedSize)
	}

	hasher := sha256.New()
	n, err := io.Copy(hasher, io.LimitReader(f, MaxAPKSize+1))
	if err != nil {
		return err
	}
	if n > MaxAPKSize {
		return errors.New("mobileupdate: APK file exceeds maximum allowed size")
	}
	if expectedSize > 0 && n != expectedSize {
		return fmt.Errorf("mobileupdate: APK bytes read %d does not match expected %d", n, expectedSize)
	}
	digest := hasher.Sum(nil)
	if !ed25519.Verify(pubKey, digest, sigBytes) {
		return errors.New("mobileupdate: cached APK signature verification failed")
	}
	return nil
}

// SignAPKManifest hashes apkPath with SHA-256 and signs the 32-byte digest
// using privKey, returning a MyGo-compatible update Manifest.
func SignAPKManifest(apkPath, version, notes, downloadURL string, privKey ed25519.PrivateKey) (Manifest, error) {
	if len(privKey) != ed25519.PrivateKeySize {
		return Manifest{}, errors.New("mobileupdate: invalid Ed25519 private key")
	}
	ver := strings.TrimPrefix(strings.TrimSpace(version), "v")
	if ver == "" {
		return Manifest{}, errors.New("mobileupdate: empty version")
	}
	dlURL := strings.TrimSpace(downloadURL)
	if err := validateUpdateURL(dlURL); err != nil {
		return Manifest{}, err
	}

	f, err := os.Open(apkPath)
	if err != nil {
		return Manifest{}, err
	}
	defer f.Close()

	hasher := sha256.New()
	size, err := io.Copy(hasher, io.LimitReader(f, MaxAPKSize+1))
	if err != nil {
		return Manifest{}, err
	}
	if size <= 0 || size > MaxAPKSize {
		return Manifest{}, fmt.Errorf("mobileupdate: APK size %d out of range", size)
	}

	digest := hasher.Sum(nil)
	sig := ed25519.Sign(privKey, digest)
	return Manifest{
		Version:   ver,
		Notes:     strings.TrimSpace(notes),
		Date:      time.Now().UTC().Format(time.RFC3339),
		URL:       dlURL,
		Size:      size,
		Signature: base64.StdEncoding.EncodeToString(sig),
	}, nil
}
