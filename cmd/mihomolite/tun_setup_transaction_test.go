package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func tunSetupFixture(t *testing.T) (tunReleaseManifest, map[string][]byte) {
	t.Helper()
	m := tunReleaseManifest{Schema: 1, Version: "0.6.41", Platform: "windows-amd64"}
	data := make(map[string][]byte)
	for _, name := range []string{"MihomoLite.exe", "mihomo.exe", "MihomoLite-TUN-Setup.exe"} {
		b := make([]byte, 777)
		if _, err := rand.Read(b); err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(b)
		m.Files = append(m.Files, tunReleaseFile{Name: name, Size: int64(len(b)), SHA256: hex.EncodeToString(h[:])})
		if name != "MihomoLite-TUN-Setup.exe" {
			data[name] = b
		}
	}
	return m, data
}
func tunSetupReaders(data map[string][]byte) map[string]io.Reader {
	r := make(map[string]io.Reader)
	for name, b := range data {
		r[name] = bytes.NewReader(b)
	}
	return r
}

func TestTunSetupTransactionActivatesCompleteVerifiedSlot(t *testing.T) {
	root := t.TempDir()
	m, data := tunSetupFixture(t)
	old := filepath.Join(root, "old-slot")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	active := old
	commit := func(ctx context.Context, slot string) error {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		entries, err := os.ReadDir(slot)
		if err != nil || len(entries) != 2 {
			t.Fatal("commit saw incomplete group")
		}
		for name, b := range data {
			actual, err := os.ReadFile(filepath.Join(slot, name))
			if err != nil || !bytes.Equal(actual, b) {
				t.Fatal("commit saw unverified payload")
			}
		}
		active = slot
		return nil
	}
	slot, err := stageAndCommitTunSetup(context.Background(), m, tunSetupReaders(data), root, commit)
	if err != nil || active != slot || slot == old || filepath.Dir(slot) != root {
		t.Fatalf("commit result slot=%q err=%v", slot, err)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatal("old slot was removed")
	}
	slot2, err := stageAndCommitTunSetup(context.Background(), m, tunSetupReaders(data), root, commit)
	if err != nil || slot2 == slot {
		t.Fatal("staging slot must be random and exclusive")
	}
}

func TestTunSetupTransactionFailureNeverActivates(t *testing.T) {
	for _, kind := range []string{"bad hash", "short payload", "long payload", "read error", "missing reader", "extra reader", "unknown manifest path", "duplicate manifest path", "cancelled", "cancel during copy", "commit failure"} {
		t.Run(kind, func(t *testing.T) {
			root := t.TempDir()
			m, data := tunSetupFixture(t)
			readers := tunSetupReaders(data)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			sentinel := errors.New("synthetic commit failure")
			active := "old-slot"
			commits := 0
			switch kind {
			case "bad hash":
				readers["mihomo.exe"] = bytes.NewReader(make([]byte, 777))
			case "short payload":
				readers["mihomo.exe"] = bytes.NewReader(data["mihomo.exe"][:776])
			case "long payload":
				readers["mihomo.exe"] = bytes.NewReader(append(data["mihomo.exe"], 0))
			case "read error":
				readers["mihomo.exe"] = iotestTunSetupError{}
			case "missing reader":
				delete(readers, "mihomo.exe")
			case "extra reader":
				readers["../escape.exe"] = bytes.NewReader(nil)
			case "unknown manifest path":
				m.Files[0].Name = "../MihomoLite.exe"
			case "duplicate manifest path":
				m.Files[1].Name = m.Files[0].Name
			case "cancelled":
				cancel()
			case "cancel during copy":
				readers["MihomoLite.exe"] = &tunSetupCancelReader{reader: bytes.NewReader(data["MihomoLite.exe"]), cancel: cancel}
			}
			slot, err := stageAndCommitTunSetup(ctx, m, readers, root, func(context.Context, string) error { commits++; return sentinel })
			if err == nil || slot != "" || active != "old-slot" {
				t.Fatal("failed transaction was activated")
			}
			if kind == "commit failure" {
				if !errors.Is(err, sentinel) || commits != 1 {
					t.Fatalf("commit failure: %v / %d", err, commits)
				}
			} else if commits != 0 {
				t.Fatal("invalid transaction reached commit")
			}
			if kind == "cancelled" || kind == "cancel during copy" {
				if !errors.Is(err, context.Canceled) {
					t.Fatal("lost cancellation")
				}
			}
		})
	}
}

type iotestTunSetupError struct{}

func (iotestTunSetupError) Read([]byte) (int, error) {
	return 0, errors.New("synthetic reader failure")
}

type tunSetupCancelReader struct {
	reader io.Reader
	cancel context.CancelFunc
}

func (r *tunSetupCancelReader) Read(p []byte) (int, error) {
	n, err := r.reader.Read(p)
	r.cancel()
	return n, err
}

func TestTunSetupTransactionRejectsSymbolicRoot(t *testing.T) {
	parent := t.TempDir()
	real := filepath.Join(parent, "real")
	link := filepath.Join(parent, "link")
	if err := os.Mkdir(real, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlink creation is unavailable for current test token")
	}
	m, data := tunSetupFixture(t)
	_, err := stageAndCommitTunSetup(context.Background(), m, tunSetupReaders(data), link, func(context.Context, string) error { t.Fatal("symlink reached commit"); return nil })
	if err == nil {
		t.Fatal("symlink root accepted")
	}
	entries, err := os.ReadDir(real)
	if err != nil || len(entries) != 0 {
		t.Fatal("symlink destination was written")
	}
}

func TestTunSetupTransactionRequiresCommitAndAbsoluteRoot(t *testing.T) {
	m, data := tunSetupFixture(t)
	if _, err := stageAndCommitTunSetup(context.Background(), m, tunSetupReaders(data), t.TempDir(), nil); err == nil {
		t.Fatal("nil commit accepted")
	}
	if _, err := stageAndCommitTunSetup(context.Background(), m, tunSetupReaders(data), "relative", func(context.Context, string) error { t.Fatal("relative root reached commit"); return nil }); err == nil {
		t.Fatal("relative root accepted")
	}
}
