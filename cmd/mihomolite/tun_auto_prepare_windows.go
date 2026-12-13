package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"golang.org/x/sys/windows"
)

// Provisioned by release engineering; never taken from an update bundle.
var tunReleasePublicKeyBase64 string

const tunSetupDir = "MihomoLite-TUN-Setup"
const tunSetupExe = "MihomoLite-TUN-Setup.exe"
const tunReleaseJSON = "tun-release.json"
const tunReleaseSIG = "tun-release.sig"

// The previously approved v1 installer. Other existing installers are only
// eligible for replacement when identified by a matching older signed receipt.
const legacyTunSetupSHA = "430b5432e8c3c02d9a6d5b5073af877706e374ed730f2fc748939c8c98f16a21"
const retentionTunSetupSHA = "a13129f3590820efb65e93d7a1195b6ae81f58e73b1fe7a2418b6ba4ff847f6b"

var errTunReleaseKey = errors.New("此启动器没有配置可信 TUN 发布公钥；请使用完整可信发布包，未请求安装权限")
var errTunSetupInstall = errors.New("TUN 组件安装失败；保持断开，请检查受保护目录或未完成的安装事务")
var errTunSetupVersion = errors.New("已安装的 TUN 发布记录无效、版本更新或同版本摘要不同；拒绝覆盖")

func readTunReleaseFile(f *os.File, max int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil || int64(len(b)) > max {
		return nil, errTunReleaseTrust
	}
	return b, nil
}

func openTunBundle(bundle string, key ed25519.PublicKey, ownHash string) (_ *tunInstall, _ tunReleaseManifest, outErr error) {
	p, err := pinTunDirectory(bundle, false)
	if err != nil {
		return nil, tunReleaseManifest{}, errTunReleaseTrust
	}
	defer func() {
		if outErr != nil {
			p.close()
		}
	}()
	open := func(name string) (*os.File, error) {
		path := filepath.Join(bundle, name)
		h, err := openTunObject(path, false, false, false)
		if err != nil {
			return nil, errTunReleaseTrust
		}
		p.pins = append(p.pins, h)
		f, err := readPinnedTunObject(path, false)
		if err != nil {
			return nil, errTunReleaseTrust
		}
		return f, nil
	}
	read := func(name string, max int64) ([]byte, error) {
		f, err := open(name)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return readTunReleaseFile(f, max)
	}
	raw, err := read(tunReleaseJSON, tunReleaseMaxBytes)
	if err != nil {
		return nil, tunReleaseManifest{}, err
	}
	sig, err := read(tunReleaseSIG, ed25519.SignatureSize)
	if err != nil {
		return nil, tunReleaseManifest{}, err
	}
	m, err := verifyTunReleaseManifest(raw, sig, key, AppVersion, ownHash)
	if err != nil {
		return nil, tunReleaseManifest{}, err
	}
	for _, meta := range m.Files {
		f, err := open(meta.Name)
		if err != nil {
			return nil, tunReleaseManifest{}, err
		}
		err = verifyTunReleasePayload(f, meta)
		f.Close()
		if err != nil {
			return nil, tunReleaseManifest{}, err
		}
	}
	return p, m, nil
}

func tunPathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func installedTunReceipt(programFiles string, key ed25519.PublicKey) (tunReleaseManifest, error) {
	runtimeDir := filepath.Join(programFiles, tunInstallDir)
	if exists, err := tunPathExists(runtimeDir); err != nil || !exists {
		if err != nil {
			return tunReleaseManifest{}, errTunSetupVersion
		}
		return tunReleaseManifest{}, nil
	}
	i, err := openProtectedTunFiles(tunInstallDir)
	if err != nil {
		return tunReleaseManifest{}, errTunSetupVersion
	}
	defer i.close()
	if err = checkTunInstallJournal(i.dir); err != nil {
		return tunReleaseManifest{}, err
	}
	jsonPath, sigPath := filepath.Join(i.dir, tunReleaseJSON), filepath.Join(i.dir, tunReleaseSIG)
	hasJSON, err1 := tunPathExists(jsonPath)
	hasSig, err2 := tunPathExists(sigPath)
	if err1 != nil || err2 != nil || hasJSON != hasSig {
		return tunReleaseManifest{}, errTunSetupVersion
	}
	if !hasJSON {
		return tunReleaseManifest{}, nil
	}
	read := func(path string, max int64) ([]byte, error) {
		f, err := readPinnedTunObject(path, true)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		return readTunReleaseFile(f, max)
	}
	raw, err1 := read(jsonPath, tunReleaseMaxBytes)
	sig, err2 := read(sigPath, ed25519.SignatureSize)
	m, err := parseSignedTunReceipt(raw, sig, key)
	if err1 != nil || err2 != nil || err != nil {
		return tunReleaseManifest{}, errTunSetupVersion
	}
	return m, nil
}

// The version format has already been verified, and each component has at most
// four digits. Treat zero-padded spelling as the same version as the installer.
func compareTunVersions(a, b string) int {
	if a == "" && b == "" {
		return 0
	}
	if a == "" {
		return -1
	}
	if b == "" {
		return 1
	}
	pa, pb := strings.Split(a, "."), strings.Split(b, ".")
	for i := 0; i < 3 && i < len(pa) && i < len(pb); i++ {
		u, _ := strconv.Atoi(pa[i])
		v, _ := strconv.Atoi(pb[i])
		if u < v {
			return -1
		}
		if u > v {
			return 1
		}
	}
	return 0
}

func admitsTunRelease(old, current tunReleaseManifest) bool {
	cmp := compareTunVersions(old.Version, current.Version)
	if cmp > 0 {
		return false
	}
	if cmp == 0 {
		for _, f := range current.Files {
			if old.file(f.Name) != f {
				return false
			}
		}
	}
	return true
}

func currentTunSetupSHA(programFiles string) (string, error) {
	setupDir := filepath.Join(programFiles, tunSetupDir)
	exists, err := tunPathExists(setupDir)
	if err != nil {
		return "", errTunSetupChanged
	}
	if !exists {
		return "", nil
	}
	i, err := openProtectedTunFiles(tunSetupDir)
	if err != nil {
		return "", errTunSetupChanged
	}
	defer i.close()
	path := filepath.Join(i.dir, tunSetupExe)
	exists, err = tunPathExists(path)
	if err != nil {
		return "", errTunSetupChanged
	}
	if !exists {
		return "", nil
	}
	f, err := readPinnedTunObject(path, true)
	if err != nil {
		return "", errTunSetupChanged
	}
	defer f.Close()
	hash, err := tunFileDigest(path)
	if err != nil {
		return "", errTunSetupChanged
	}
	return hash, nil
}

func nativeTunRuntimeMatches(ownHash string, key ed25519.PublicKey, programFiles, digest string) bool {
	receipt, err := installedTunReceipt(programFiles, key)
	if err != nil || receipt.digest != digest {
		return false
	}
	i, err := openTunInstall()
	if err != nil {
		return false
	}
	defer i.close()
	h, err := tunFileDigest(i.helper)
	return err == nil && h == ownHash && i.checkCore() == nil
}

// The same coordinator is used for first install, reinstall after removal,
// migration of the known legacy installer, and already-current components.
// Neither privileged operation starts a core or modifies connection intent.
func completeTunRepair(ctx context.Context, bootstrapNeeded bool, bootstrap, install func(context.Context) error, setupReady func() error, runtimeReady func() bool) error {
	if ctx.Err() != nil {
		return errTunSetupCancelled
	}
	if bootstrapNeeded {
		if err := bootstrap(ctx); err != nil {
			return err
		}
	}
	if ctx.Err() != nil {
		return errTunSetupCancelled
	}
	if err := setupReady(); err != nil {
		return err
	}
	if !runtimeReady() {
		if err := install(ctx); err != nil {
			return err
		}
		if !runtimeReady() {
			return errTunSetupInstall
		}
	}
	return nil
}

type tunRepairRelease struct {
	self    *os.File
	input   *tunInstall
	key     ed25519.PublicKey
	ownHash string
	release tunReleaseManifest
}

func (r *tunRepairRelease) close() {
	r.self.Close()
	r.input.close()
}

func loadTunRepairRelease() (_ *tunRepairRelease, outErr error) {
	key, err := base64.StdEncoding.Strict().DecodeString(tunReleasePublicKeyBase64)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return nil, errTunReleaseKey
	}
	path, err := os.Executable()
	if err != nil {
		return nil, errTunReleaseTrust
	}
	bundle := filepath.Join(filepath.Dir(path), "tun-update")
	// Pin ancestors before opening the executable or reading manifest bytes.
	parent, err := pinTunDirectory(filepath.Dir(path), false)
	if err != nil {
		return nil, errTunReleaseTrust
	}
	defer parent.close()
	self, err := readPinnedTunObject(path, false)
	if err != nil {
		return nil, errTunReleaseTrust
	}
	defer func() {
		if outErr != nil {
			self.Close()
		}
	}()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(self, (95<<20)+1))
	if err != nil || n < 1 || n > 95<<20 {
		return nil, errTunReleaseTrust
	}
	if _, err = self.Seek(0, io.SeekStart); err != nil {
		return nil, errTunReleaseTrust
	}
	ownHash := hex.EncodeToString(h.Sum(nil))
	pins, release, err := openTunBundle(bundle, ed25519.PublicKey(key), ownHash)
	if err != nil {
		return nil, err
	}
	return &tunRepairRelease{self: self, input: pins, key: ed25519.PublicKey(key), ownHash: ownHash, release: release}, nil
}

func inspectTunRepairDestination(programFiles string, key ed25519.PublicKey, release tunReleaseManifest) (string, error) {
	receipt, err := installedTunReceipt(programFiles, key)
	if err != nil {
		return "", err
	}
	if !admitsTunRelease(receipt, release) {
		return "", errTunSetupVersion
	}
	previous, err := currentTunSetupSHA(programFiles)
	if err != nil {
		return "", err
	}
	if !admitsTunSetupReplacement(previous, receipt, release) {
		return "", errTunSetupChanged
	}
	return previous, nil
}

func admitsTunSetupReplacement(previous string, receipt, release tunReleaseManifest) bool {
	next := release.file(tunSetupExe).SHA256
	if previous == retentionTunSetupSHA && next == legacyTunSetupSHA {
		return false
	}
	return previous == "" || previous == next || previous == legacyTunSetupSHA || previous == retentionTunSetupSHA ||
		compareTunVersions(receipt.Version, release.Version) < 0 && receipt.file(tunSetupExe).SHA256 == previous
}

func repairNativeTunComponents(ctx context.Context) error {
	if ctx.Err() != nil {
		return errTunSetupCancelled
	}
	if windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("请用普通权限运行主启动器，再点击安装／修复 TUN 组件")
	}
	in, err := loadTunRepairRelease()
	if err != nil {
		return err
	}
	defer in.close()
	if !tunUACPending.CompareAndSwap(false, true) {
		return errTunSetupBusy
	}
	defer tunUACPending.Store(false)
	parent, err := openProtectedTunFiles("")
	if err != nil {
		return errTunSetupChanged
	}
	defer parent.close()
	previous, err := inspectTunRepairDestination(parent.dir, in.key, in.release)
	if err != nil {
		return err
	}
	setup := in.release.file(tunSetupExe)
	var installer *tunInstall
	defer func() {
		if installer != nil {
			installer.close()
		}
	}()
	return completeTunRepair(ctx, previous != setup.SHA256,
		func(ctx context.Context) error {
			return bootstrapProtectedTunSetup(ctx, in.self, parent.dir, in.release)
		},
		func(ctx context.Context) error {
			path := filepath.Join(installer.dir, tunSetupExe)
			code, err := runElevatedTunSetup(ctx, path, "-install-bundle "+windows.EscapeArg(in.input.dir), installer.dir, errTunSetupInstall)
			if err != nil {
				return err
			}
			if code != 0 {
				return errTunSetupInstall
			}
			return nil
		},
		func() error {
			var openErr error
			installer, openErr = openProtectedTunFiles(tunSetupDir, tunSetupExe)
			if openErr != nil {
				return errTunSetupChanged
			}
			path := filepath.Join(installer.dir, tunSetupExe)
			hash, err := tunFileDigest(path)
			if err != nil || hash != setup.SHA256 {
				return errTunSetupChanged
			}
			return nil
		},
		func() bool { return nativeTunRuntimeMatches(in.ownHash, in.key, parent.dir, in.release.digest) },
	)
}
