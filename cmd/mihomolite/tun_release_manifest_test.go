package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
)

func TestTunReleaseManifestTrust(t *testing.T) {
	key, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	launcher := strings.Repeat("a", 64)
	valid := tunReleaseManifest{Schema: 1, Version: "0.6.41", Platform: "windows-amd64", Files: []tunReleaseFile{
		{Name: "MihomoLite.exe", Size: 100, SHA256: launcher},
		{Name: "mihomo.exe", Size: 200, SHA256: tunCoreSHA256},
		{Name: "MihomoLite-TUN-Setup.exe", Size: 300, SHA256: strings.Repeat("b", 64)},
	}}
	encode := func(m tunReleaseManifest) []byte {
		b, e := json.Marshal(m)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	sign := func(b []byte) []byte { return ed25519.Sign(private, append([]byte(tunReleaseDomain), b...)) }
	raw := encode(valid)
	for _, tc := range []struct {
		name              string
		raw, sig          []byte
		key               ed25519.PublicKey
		version, launcher string
		pass              bool
	}{
		{"valid", raw, sign(raw), key, "0.6.41", launcher, true},
		{"no trust root", raw, sign(raw), nil, "0.6.41", launcher, false},
		{"invalid signature", raw, make([]byte, 64), key, "0.6.41", launcher, false},
		{"wrong domain", raw, ed25519.Sign(private, raw), key, "0.6.41", launcher, false},
		{"modified exact bytes", append(append([]byte{}, raw...), ' '), sign(raw), key, "0.6.41", launcher, false},
		{"version replay", raw, sign(raw), key, "0.6.42", launcher, false},
		{"different launcher", raw, sign(raw), key, "0.6.41", strings.Repeat("c", 64), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, e := verifyTunReleaseManifest(tc.raw, tc.sig, tc.key, tc.version, tc.launcher)
			if (e == nil) != tc.pass {
				t.Fatalf("pass=%t, err=%v", tc.pass, e)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		mutate func(*tunReleaseManifest)
	}{
		{"path traversal", func(m *tunReleaseManifest) { m.Files[0].Name = "../MihomoLite.exe" }},
		{"alternate stream", func(m *tunReleaseManifest) { m.Files[0].Name = "MihomoLite.exe:payload" }},
		{"duplicate file", func(m *tunReleaseManifest) { m.Files[1] = m.Files[0] }},
		{"other core", func(m *tunReleaseManifest) { m.Files[1].SHA256 = strings.Repeat("d", 64) }},
		{"zero file", func(m *tunReleaseManifest) { m.Files[0].Size = 0 }},
		{"large file", func(m *tunReleaseManifest) { m.Files[0].Size = 96 << 20 }},
		{"other platform", func(m *tunReleaseManifest) { m.Platform = "windows-arm64" }},
		{"other schema", func(m *tunReleaseManifest) { m.Schema = 2 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := valid
			m.Files = append([]tunReleaseFile{}, valid.Files...)
			tc.mutate(&m)
			b := encode(m)
			if _, e := verifyTunReleaseManifest(b, sign(b), key, valid.Version, launcher); e == nil {
				t.Fatal("malformed signed release accepted")
			}
		})
	}
	for _, bad := range []string{strings.Replace(string(raw), `"schema":1`, `"schema":1,"schema":1`, 1), strings.Replace(string(raw), `"schema":1`, `"unexpected":1,"schema":1`, 1), string(raw) + "{}", strings.Repeat(" ", tunReleaseMaxBytes+1)} {
		b := []byte(bad)
		if _, e := verifyTunReleaseManifest(b, sign(b), key, valid.Version, launcher); e == nil {
			t.Fatal("invalid signed JSON accepted")
		}
	}
}

func TestTunReleasePayloadBoundaries(t *testing.T) {
	content := []byte("synthetic fixed payload")
	digest := sha256.Sum256(content)
	file := tunReleaseFile{Name: "MihomoLite.exe", Size: int64(len(content)), SHA256: hex.EncodeToString(digest[:])}
	if err := verifyTunReleasePayload(bytes.NewReader(content), file); err != nil {
		t.Fatal(err)
	}
	for _, bad := range [][]byte{content[:len(content)-1], append(append([]byte{}, content...), 'x'), bytes.Repeat([]byte{'x'}, len(content))} {
		if verifyTunReleasePayload(bytes.NewReader(bad), file) == nil {
			t.Fatal("changed or wrong-length payload accepted")
		}
	}
}
