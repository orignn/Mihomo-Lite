package main

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
)

// Offline trust anchors for the exact, already published self-use release.
// Neither a selected archive nor a command-line switch can supply these values.
const (
	approvedBuild = "v0.6.58-df4bbedcd050"
	zipSize       = 68487680
	zipSHA        = "49e3c1fde80a6ae9c47dd742dce3003b3b1663ad4a101f0c9c636b56f805d465"
	bundlePrefix  = "MihomoLite/tun-update/"
	setupExe      = "MihomoLite-TUN-Setup.exe"
)

type payload struct {
	name string
	size int64
	sha  string
}

var approvedFiles = [...]payload{
	{setupExe, 2747904, "a13129f3590820efb65e93d7a1195b6ae81f58e73b1fe7a2418b6ba4ff847f6b"},
	{"MihomoLite.exe", 10361856, "df4bbedcd050220ca772695b24bd7751775be9c8364243180dae3dc5f1f04798"},
	{"mihomo.exe", 61192704, "5a0231811a80b27477ebdee15684b41946d01afbd2114534e9a4b256125ca147"},
	{"tun-release.json", 549, "eb89cfd1df4d59044c1a32a798b5b00b8a09eac767eb3ba8c42e06a267c5d6fc"},
	{"tun-release.sig", 64, "eac12afdd32c2f3f6a75ca9bd8b631707d67fe56d4c7d61e19c5413cff5fefcd"},
}

var (
	errZIP     = errors.New("只接受已核验的 " + approvedBuild + " Windows x64 原始完整 ZIP；文件不匹配或已损坏。")
	errPayload = errors.New("TUN 组件与固定发行摘要不一致；已停止。")
)

type bundle struct{ members map[string]*zip.File }

func checkBytes(dst io.Writer, src io.Reader, want payload) error {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(dst, h), io.LimitReader(src, want.size+1))
	if err != nil || n != want.size || hex.EncodeToString(h.Sum(nil)) != want.sha {
		return errPayload
	}
	return nil
}

func readBundle(r io.ReaderAt, size int64) (*bundle, error) {
	// Authenticate the entire archive before trying to interpret ZIP metadata.
	if size != zipSize || checkBytes(io.Discard, io.NewSectionReader(r, 0, size), payload{size: zipSize, sha: zipSHA}) != nil {
		return nil, errZIP
	}
	z, err := zip.NewReader(r, size)
	if err != nil {
		return nil, errZIP
	}
	result := &bundle{members: make(map[string]*zip.File, len(approvedFiles))}
	for _, f := range z.File {
		if !strings.HasPrefix(strings.ToLower(f.Name), strings.ToLower(bundlePrefix)) {
			continue
		}
		name := f.Name[len(bundlePrefix):]
		if f.Name != bundlePrefix+name || result.members[name] != nil || !f.Mode().IsRegular() {
			return nil, errPayload
		}
		result.members[name] = f
	}
	if len(result.members) != len(approvedFiles) {
		return nil, errPayload
	}
	for _, want := range approvedFiles {
		if err := result.copyMember(io.Discard, want); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (b *bundle) copyMember(dst io.Writer, want payload) error {
	f := b.members[want.name]
	if f == nil || f.UncompressedSize64 != uint64(want.size) {
		return errPayload
	}
	r, err := f.Open()
	if err != nil {
		return errPayload
	}
	defer r.Close()
	return checkBytes(dst, r, want)
}
