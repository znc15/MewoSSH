//go:build ignore

package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"mewossh"
	"mewossh/internal/mobileupdate"
)

func main() {
	apkPath := flag.String("apk", "", "path to built Android APK file")
	version := flag.String("version", "", "application version (e.g. 2.0.16)")
	arch := flag.String("arch", "arm64", "Android architecture (arm64, arm, amd64)")
	baseURL := flag.String("base-url", mobileupdate.DefaultFeedBaseURL, "base download URL for update assets")
	pubKeyFlag := flag.String("public-key", mobileupdate.DefaultPublicKey, "expected base64 Ed25519 public key")
	outPath := flag.String("out", "", "output manifest JSON path")
	flag.Parse()

	if strings.TrimSpace(*apkPath) == "" {
		fatal("missing -apk flag")
	}
	if strings.TrimSpace(*version) == "" {
		fatal("missing -version flag")
	}

	privRaw := strings.TrimSpace(os.Getenv("MYGO_UPDATER_PRIVATE_KEY"))
	if privRaw == "" {
		fatal("MYGO_UPDATER_PRIVATE_KEY environment variable is not set")
	}
	privKey, err := mobileupdate.ParsePrivateKey(privRaw)
	if err != nil {
		fatal("invalid MYGO_UPDATER_PRIVATE_KEY")
	}

	expectedPub := strings.TrimSpace(*pubKeyFlag)
	if expectedPub != "" {
		derivedPub := base64.StdEncoding.EncodeToString(privKey.Public().(ed25519.PublicKey))
		if derivedPub != expectedPub {
			fatal("MYGO_UPDATER_PRIVATE_KEY does not match -public-key")
		}
	}

	normArch := mobileupdate.NormalizeArch(*arch)
	dlBase := strings.TrimRight(strings.TrimSpace(*baseURL), "/")
	if dlBase == "" {
		dlBase = mobileupdate.DefaultFeedBaseURL
	}
	dlURL := dlBase + "/" + url.PathEscape(filepath.Base(*apkPath))
	notes := mewossh.ReleaseNotesFor(*version)

	manifest, err := mobileupdate.SignAPKManifest(*apkPath, *version, notes, dlURL, privKey)
	if err != nil {
		fatal(err.Error())
	}

	dest := strings.TrimSpace(*outPath)
	if dest == "" {
		dest = filepath.Join(filepath.Dir(*apkPath), fmt.Sprintf("update-android-%s.json", normArch))
	}

	data, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		fatal(err.Error())
	}
	data = append(data, '\n')
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		fatal(err.Error())
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		fatal(err.Error())
	}
	fmt.Printf("Signed Android update manifest: %s (v%s, %d bytes)\n", dest, manifest.Version, manifest.Size)
}

func fatal(msg string) {
	fmt.Fprintln(os.Stderr, "gen_android_manifest:", msg)
	os.Exit(1)
}
