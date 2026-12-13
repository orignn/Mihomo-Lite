package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
)

// A release signature authenticates exact bytes, including formatting. Keys
// must come from an independently trusted installer/build, never this manifest,
// the payload directory, a command argument, or ordinary-user settings.
const tunReleaseDomain = "MihomoLite TUN release manifest v1\x00"
const tunReleaseMaxBytes = 16 << 10

var errTunReleaseTrust = errors.New("TUN 发布包缺失或未通过签名校验；请使用与启动器同一版本的完整可信发布包")
var tunReleaseVersionPattern = regexp.MustCompile(`^0\.[0-9]{1,4}\.[0-9]{1,4}$`)
var tunReleaseDigestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

type tunReleaseFile struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}
type tunReleaseManifest struct {
	Schema   int              `json:"schema"`
	Version  string           `json:"version"`
	Platform string           `json:"platform"`
	Files    []tunReleaseFile `json:"files"`
	digest   string           // SHA-256 of the authenticated original bytes.
}

func verifyTunReleaseManifest(raw, signature []byte, trustedKey ed25519.PublicKey, expectedVersion, expectedLauncher string) (tunReleaseManifest, error) {
	result, err := parseSignedTunRelease(raw, signature, trustedKey)
	if err != nil || result.Version != expectedVersion || result.file("MihomoLite.exe").SHA256 != expectedLauncher {
		return tunReleaseManifest{}, errTunReleaseTrust
	}
	return result, nil
}

func (m tunReleaseManifest) file(name string) tunReleaseFile {
	for _, f := range m.Files {
		if f.Name == name {
			return f
		}
	}
	return tunReleaseFile{}
}

func parseSignedTunRelease(raw, signature []byte, trustedKey ed25519.PublicKey) (tunReleaseManifest, error) {
	return parseSignedTunReleaseCore(raw, signature, trustedKey, true)
}

func parseSignedTunReceipt(raw, signature []byte, trustedKey ed25519.PublicKey) (tunReleaseManifest, error) {
	return parseSignedTunReleaseCore(raw, signature, trustedKey, false)
}

func parseSignedTunReleaseCore(raw, signature []byte, trustedKey ed25519.PublicKey, requireCurrentCore bool) (tunReleaseManifest, error) {
	var result tunReleaseManifest
	if len(raw) == 0 || len(raw) > tunReleaseMaxBytes || len(trustedKey) != ed25519.PublicKeySize || len(signature) != ed25519.SignatureSize || !ed25519.Verify(trustedKey, append([]byte(tunReleaseDomain), raw...), signature) {
		return result, errTunReleaseTrust
	}
	if rejectDuplicateJSONKeys(raw) != nil {
		return result, errTunReleaseTrust
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&result) != nil {
		return tunReleaseManifest{}, errTunReleaseTrust
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF || result.Schema != 1 || result.Platform != "windows-amd64" || !tunReleaseVersionPattern.MatchString(result.Version) || len(result.Files) != 3 {
		return tunReleaseManifest{}, errTunReleaseTrust
	}
	names := map[string]bool{"MihomoLite.exe": false, "mihomo.exe": false, "MihomoLite-TUN-Setup.exe": false}
	for _, file := range result.Files {
		seen, ok := names[file.Name]
		if !ok || seen || file.Size < 1 || file.Size > 95<<20 || !tunReleaseDigestPattern.MatchString(file.SHA256) {
			return tunReleaseManifest{}, errTunReleaseTrust
		}
		names[file.Name] = true
		if requireCurrentCore && file.Name == "mihomo.exe" && file.SHA256 != tunCoreSHA256 {
			return tunReleaseManifest{}, errTunReleaseTrust
		}
	}
	hash := sha256.Sum256(raw)
	result.digest = hex.EncodeToString(hash[:])
	return result, nil
}

// Consume only an already-opened, pinned payload handle. Installation must copy
// into an administrator-only stage and validate the copied handle again.
func verifyTunReleasePayload(reader io.Reader, file tunReleaseFile) error {
	if file.Size < 1 || file.Size > 95<<20 || !tunReleaseDigestPattern.MatchString(file.SHA256) {
		return errTunReleaseTrust
	}
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(reader, file.Size+1))
	if err != nil || n != file.Size || hex.EncodeToString(hash.Sum(nil)) != file.SHA256 {
		return errTunReleaseTrust
	}
	return nil
}
