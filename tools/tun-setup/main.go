//go:build windows

// MihomoLite-TUN-Setup is a separate, explicitly bootstrapped trusted program.
// Its public key is a build input, never accepted from arguments or a bundle.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
)

var releasePublicKeyBase64 string // go build -ldflags '-X main.releasePublicKeyBase64=...'
const domain = "MihomoLite TUN release manifest v1\x00"
const maxManifest = 16 << 10
const maxPayload = 95 << 20
const coreDigest = "5a0231811a80b27477ebdee15684b41946d01afbd2114534e9a4b256125ca147"

var errTrust = errors.New("TUN 组件验证失败；未安装组件")
var versionPattern = regexp.MustCompile(`^0\.[0-9]{1,4}\.[0-9]{1,4}$`)
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type releaseFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type manifest struct {
	Schema   int           `json:"schema"`
	Version  string        `json:"version"`
	Platform string        `json:"platform"`
	Files    []releaseFile `json:"files"`
}

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }
func run(args []string, out, diagnostic io.Writer) int {
	if err := lockSystemDLLDirectories(); err != nil {
		fmt.Fprintln(diagnostic, "无法锁定系统 DLL 搜索目录；未验证、未安装组件。")
		return 1
	}
	if len(args) != 2 || (args[0] != "-verify-bundle" && args[0] != "-install-bundle") || args[1] == "" {
		fmt.Fprintln(diagnostic, "仅支持 -verify-bundle <dir> 或 -install-bundle <dir>；首次受保护安装器仍须管理员手动准备。")
		return 2
	}
	key, err := base64.StdEncoding.Strict().DecodeString(releasePublicKeyBase64)
	if err != nil || len(key) != ed25519.PublicKeySize {
		fmt.Fprintln(diagnostic, "未配置可信发布公钥；未验证、未安装组件。")
		return 1
	}
	if args[0] == "-install-bundle" {
		if err := installBundle(args[1], ed25519.PublicKey(key), diagnostic); err != nil {
			fmt.Fprintln(diagnostic, err)
			return 1
		}
		fmt.Fprintln(out, "TUN 组件已安装并复核；未启动 TUN。")
		return 0
	}
	m, err := verifyBundle(args[1], ed25519.PublicKey(key))
	if err != nil {
		fmt.Fprintln(diagnostic, errTrust)
		return 1
	}
	fmt.Fprintf(out, "TUN 组件包 %s 验证通过；仅验证，未安装、未启动 TUN。\n", m.Version)
	return 0
}

func strictJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	var walk func() error
	walk = func() error {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		d, ok := t.(json.Delim)
		if !ok {
			return nil
		}
		if d == '{' {
			seen := map[string]bool{}
			for dec.More() {
				key, err := dec.Token()
				if err != nil {
					return err
				}
				s, ok := key.(string)
				if !ok || seen[s] {
					return errTrust
				}
				seen[s] = true
				if err := walk(); err != nil {
					return err
				}
			}
		} else if d == '[' {
			for dec.More() {
				if err := walk(); err != nil {
					return err
				}
			}
		} else {
			return errTrust
		}
		_, err = dec.Token()
		return err
	}
	if err := walk(); err != nil {
		return err
	}
	if _, err := dec.Token(); err != io.EOF {
		return errTrust
	}
	return nil
}
func verifyManifest(raw, sig []byte, key ed25519.PublicKey) (manifest, error) {
	return verifyManifestWithCore(raw, sig, key, true)
}

func verifyInstalledReceipt(raw, sig []byte, key ed25519.PublicKey) (manifest, error) {
	return verifyManifestWithCore(raw, sig, key, false)
}

func verifyManifestWithCore(raw, sig []byte, key ed25519.PublicKey, requireCurrentCore bool) (manifest, error) {
	var m manifest
	if len(raw) == 0 || len(raw) > maxManifest || len(sig) != ed25519.SignatureSize || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, append([]byte(domain), raw...), sig) || strictJSON(raw) != nil {
		return m, errTrust
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&m) != nil || m.Schema != 1 || m.Platform != "windows-amd64" || !versionPattern.MatchString(m.Version) || len(m.Files) != 3 {
		return manifest{}, errTrust
	}
	names := map[string]bool{"MihomoLite.exe": false, "mihomo.exe": false, "MihomoLite-TUN-Setup.exe": false}
	for _, f := range m.Files {
		seen, ok := names[f.Name]
		if !ok || seen || f.Size < 1 || f.Size > maxPayload || !digestPattern.MatchString(f.SHA256) || (requireCurrentCore && f.Name == "mihomo.exe" && f.SHA256 != coreDigest) {
			return manifest{}, errTrust
		}
		names[f.Name] = true
	}
	return m, nil
}
func verifyPayload(r io.Reader, f releaseFile) error {
	if f.Size < 1 || f.Size > maxPayload || !digestPattern.MatchString(f.SHA256) {
		return errTrust
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(r, f.Size+1))
	if err != nil || n != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return errTrust
	}
	return nil
}
func compareVersion(a, b string) int {
	x, y := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3; i++ {
		u, _ := strconv.Atoi(x[i])
		v, _ := strconv.Atoi(y[i])
		if u < v {
			return -1
		}
		if u > v {
			return 1
		}
	}
	return 0
}
