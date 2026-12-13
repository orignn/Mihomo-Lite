//go:build windows

package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func fixture(t *testing.T) (ed25519.PublicKey, ed25519.PrivateKey, manifest, []byte, []byte) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	m := manifest{Schema: 1, Version: "0.6.41", Platform: "windows-amd64", Files: []releaseFile{{"MihomoLite.exe", 3, strings.Repeat("a", 64)}, {"mihomo.exe", 3, coreDigest}, {setupName, 3, strings.Repeat("b", 64)}}}
	raw, _ := json.Marshal(m)
	sig := ed25519.Sign(key, append([]byte(domain), raw...))
	return pub, key, m, raw, sig
}
func TestManifestExactBytesAndSchema(t *testing.T) {
	pub, key, _, raw, sig := fixture(t)
	if _, err := verifyManifest(raw, sig, pub); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyManifest(append(raw, ' '), sig, pub); err == nil {
		t.Fatal("reformatted manifest accepted")
	}
	other, _, _ := ed25519.GenerateKey(rand.Reader)
	if _, err := verifyManifest(raw, sig, other); err == nil {
		t.Fatal("wrong key accepted")
	}
	for _, change := range []func(string) string{
		func(s string) string { return strings.Replace(s, `"schema":1`, `"schema":1,"schema":1`, 1) },
		func(s string) string { return strings.Replace(s, `"schema":1`, `"schema":1,"unknown":true`, 1) },
		func(s string) string { return strings.Replace(s, `"size":3`, `"size":3,"size":3`, 1) },
		func(s string) string { return strings.Replace(s, `"size":3`, `"size":3,"extra":3`, 1) },
		func(s string) string { return strings.Replace(s, `"schema":1`, `"schema":2`, 1) },
		func(s string) string { return strings.Replace(s, `windows-amd64`, `linux-amd64`, 1) },
		func(s string) string { return strings.Replace(s, `0.6.41`, `../0.6.41`, 1) },
		func(s string) string { return strings.Replace(s, `MihomoLite.exe`, `../MihomoLite.exe`, 1) },
		func(s string) string { return strings.Replace(s, `MihomoLite.exe`, `mihomo.exe`, 1) },
		func(s string) string { return strings.Replace(s, coreDigest, strings.Repeat("0", 64), 1) },
		func(s string) string { return s + `{}` },
	} {
		b := []byte(change(string(raw)))
		signed := ed25519.Sign(key, append([]byte(domain), b...))
		if _, err := verifyManifest(b, signed, pub); err == nil {
			t.Fatalf("invalid signed schema accepted: %s", b)
		}
	}
}
func TestPayloadBoundsAndHashes(t *testing.T) {
	b := []byte("abc")
	sum := sha256.Sum256(b)
	record := releaseFile{Name: "MihomoLite.exe", Size: 3, SHA256: hex.EncodeToString(sum[:])}
	if verifyPayload(bytes.NewReader(b), record) != nil {
		t.Fatal("valid payload failed")
	}
	for _, payload := range [][]byte{[]byte("ab"), []byte("abcd"), []byte("abd")} {
		if verifyPayload(bytes.NewReader(payload), record) == nil {
			t.Fatal("invalid payload accepted")
		}
	}
	record.Size = 0
	if verifyPayload(bytes.NewReader(nil), record) == nil {
		t.Fatal("zero size accepted")
	}
}
func TestCLITrustAndNoInstall(t *testing.T) {
	old := releasePublicKeyBase64
	t.Cleanup(func() { releasePublicKeyBase64 = old })
	releasePublicKeyBase64 = ""
	var out, diagnostic bytes.Buffer
	if run([]string{"-verify-bundle", t.TempDir()}, &out, &diagnostic) == 0 || !strings.Contains(diagnostic.String(), "未配置可信发布公钥") {
		t.Fatal("missing compiled key accepted")
	}
	pub, _, _, raw, sig := fixture(t)
	releasePublicKeyBase64 = base64.StdEncoding.EncodeToString(pub)
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, manifestName), raw, 0600)
	os.WriteFile(filepath.Join(dir, signatureName), sig, 0600)
	if run([]string{"-verify-bundle", dir}, &out, &diagnostic) == 0 {
		t.Fatal("missing payload accepted")
	}
	if run([]string{"-install", dir}, &out, &diagnostic) != 2 {
		t.Fatal("unknown install alias accepted")
	}
	if run([]string{"-install-bundle", dir}, &out, &diagnostic) == 0 {
		t.Fatal("test executable installed components")
	}
}
func TestVersionOrdering(t *testing.T) {
	for _, x := range []struct {
		a, b string
		want int
	}{{"0.6.41", "0.6.40", 1}, {"0.6.41", "0.6.41", 0}, {"0.6.9", "0.6.41", -1}, {"0.7.0", "0.6.41", 1}} {
		if compareVersion(x.a, x.b) != x.want {
			t.Fatal("wrong semantic ordering")
		}
	}
}
