//go:build ignore

// Run explicitly with go run tools/tun-release-sign.go. Private material is
// supplied by a release operator, never generated or stored by this tool.
package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
)

var releaseVersionPattern = regexp.MustCompile(`^0\.[0-9]{1,4}\.[0-9]{1,4}$`)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "Release signing failed:", err)
		os.Exit(1)
	}
}
func run() error {
	version := flag.String("version", "", "release semantic version")
	root := flag.String("payload-dir", "", "directory containing the three fixed release files")
	privatePath := flag.String("private-key-file", "", "external Base64 Ed25519 private key file (never printed)")
	public := flag.String("expected-public-key", "", "Base64 public key already trusted by the installer")
	output := flag.String("output-dir", "", "new output directory; must not exist")
	flag.Parse()
	if *version == "" || *root == "" || *privatePath == "" || *public == "" || *output == "" {
		return fmt.Errorf("all five flags are required")
	}
	if !releaseVersionPattern.MatchString(*version) {
		return fmt.Errorf("invalid semantic version format (expected 0.x.y)")
	}
	pub, err := base64.StdEncoding.Strict().DecodeString(*public)
	if err != nil || len(pub) != ed25519.PublicKeySize {
		return fmt.Errorf("invalid expected public key")
	}
	keyBytes, err := os.ReadFile(*privatePath)
	if err != nil {
		return fmt.Errorf("cannot read external signing key")
	}
	defer clear(keyBytes)
	key, err := base64.StdEncoding.Strict().DecodeString(string(keyBytes))
	if err != nil || len(key) != ed25519.PrivateKeySize {
		return fmt.Errorf("invalid external signing key")
	}
	defer clear(key)
	if !ed25519.PublicKey(pub).Equal(ed25519.PrivateKey(key).Public()) {
		return fmt.Errorf("signer does not match independently configured public key")
	}
	type file struct {
		Name   string `json:"name"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
	}
	manifest := struct {
		Schema   int    `json:"schema"`
		Version  string `json:"version"`
		Platform string `json:"platform"`
		Files    []file `json:"files"`
	}{Schema: 1, Version: *version, Platform: "windows-amd64"}
	for _, name := range []string{"MihomoLite.exe", "mihomo.exe", "MihomoLite-TUN-Setup.exe"} {
		full := filepath.Join(*root, name)
		linfo, e := os.Lstat(full)
		if e != nil || !linfo.Mode().IsRegular() || linfo.Size() < 1 || linfo.Size() > 95<<20 {
			return fmt.Errorf("missing or non-regular fixed release payload %s", name)
		}
		f, e := os.Open(full)
		if e != nil {
			return fmt.Errorf("missing fixed release payload %s", name)
		}
		info, e := f.Stat()
		if e != nil || !info.Mode().IsRegular() || !os.SameFile(linfo, info) || info.Size() < 1 || info.Size() > 95<<20 {
			f.Close()
			return fmt.Errorf("invalid payload %s", name)
		}
		hash := sha256.New()
		n, e := io.Copy(hash, io.LimitReader(f, 95<<20+1))
		f.Close()
		if e != nil || n != info.Size() {
			return fmt.Errorf("cannot digest payload %s", name)
		}
		manifest.Files = append(manifest.Files, file{name, n, hex.EncodeToString(hash.Sum(nil))})
	}
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		return err
	}
	sig := ed25519.Sign(ed25519.PrivateKey(key), append([]byte("MihomoLite TUN release manifest v1\x00"), raw...))
	if err = os.Mkdir(*output, 0700); err != nil {
		return fmt.Errorf("output must be a new directory: %w", err)
	}
	if err = os.WriteFile(filepath.Join(*output, "tun-release.json"), raw, 0600); err != nil {
		return err
	}
	if err = os.WriteFile(filepath.Join(*output, "tun-release.sig"), sig, 0600); err != nil {
		return err
	}
	fmt.Println("Signed release manifest created. No installation or payload execution performed.")
	return nil
}
