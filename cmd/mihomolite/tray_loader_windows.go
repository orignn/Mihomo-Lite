//go:build windows

package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"golang.org/x/sys/windows"
)

// Official Microsoft.Web.WebView2 1.0.2903.40 SDK redistributable (x64),
// not the browser Runtime. The launcher never downloads or installs WebView2.
//go:embed assets/webview2/WebView2Loader.dll
var trayLoaderBytes []byte

const trayLoaderSHA256 = "462b36fd1be6ca9f7563466a89e57c41ef4a4def3e0a84fa885d203aea4a3aaf"

func prepareTrayWebView2(dataDir string) (entry uintptr, profile string, err error) {
	if runtime.GOARCH != "amd64" {
		return 0, "", errors.New("托盘卡片需要 Windows x64")
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(trayLoaderBytes)); got != trayLoaderSHA256 {
		return 0, "", errors.New("内置 WebView2 加载器校验失败")
	}
	dataDir, err = filepath.Abs(dataDir)
	if err != nil {
		return 0, "", err
	}
	if len(filepath.VolumeName(dataDir)) != 2 || !filepath.IsAbs(dataDir) {
		return 0, "", errors.New("WebView2 缓存需要本机磁盘")
	}
	for ancestor := dataDir; ; ancestor = filepath.Dir(ancestor) {
		if err := trayCheckDirectory(ancestor); err != nil {
			return 0, "", err
		}
		if filepath.Dir(ancestor) == ancestor {
			break
		}
	}
	cache := filepath.Join(dataDir, "tray-webview2")
	profile = filepath.Join(cache, "profile")
	if configured := os.Getenv("WEBVIEW2_USER_DATA_FOLDER"); configured != "" && !strings.EqualFold(filepath.Clean(configured), profile) {
		return 0, "", errors.New("WebView2 用户数据目录被外部环境覆盖")
	}
	for _, envKey := range []string{"WEBVIEW2_BROWSER_EXECUTABLE_FOLDER", "WEBVIEW2_ADDITIONAL_BROWSER_ARGUMENTS", "WEBVIEW2_RELEASE_CHANNEL_PREFERENCE"} {
		if strings.TrimSpace(os.Getenv(envKey)) != "" {
			return 0, "", errors.New("WebView2 启动环境被外部变量覆盖，已回退原生菜单")
		}
	}
	for _, dir := range []string{cache, profile} {
		if err := os.Mkdir(dir, 0o700); err != nil && !os.IsExist(err) {
			return 0, "", err
		}
		if err := trayCheckDirectory(dir); err != nil {
			return 0, "", err
		}
	}
	path := filepath.Join(cache, "WebView2Loader-1.0.2903.40-x64.dll")
	if err := stageTrayLoader(path, trayLoaderBytes); err != nil {
		return 0, "", err
	}
	// Keep an exclusive-to-readers handle from verification through loading.
	// Use an absolute path and System32 for dependencies, never the cwd/PATH.
	path16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, "", err
	}
	handle, err := windows.CreateFile(path16, windows.GENERIC_READ, windows.FILE_SHARE_READ,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, "", err
	}
	file := os.NewFile(uintptr(handle), path)
	defer file.Close()
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return 0, "", err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 || info.NumberOfLinks != 1 ||
		info.FileSizeHigh != 0 || info.FileSizeLow != uint32(len(trayLoaderBytes)) {
		return 0, "", errors.New("WebView2 加载器缓存不是预期的普通文件")
	}
	final := make([]uint16, 32768)
	n, err := windows.GetFinalPathNameByHandle(handle, &final[0], uint32(len(final)), 0)
	if err != nil || n >= uint32(len(final)) || !strings.EqualFold(windows.UTF16ToString(final[:n]), `\\?\`+path) {
		return 0, "", errors.New("WebView2 加载器实际路径异常")
	}
	content, err := io.ReadAll(io.LimitReader(file, int64(len(trayLoaderBytes))+1))
	if err != nil || !bytes.Equal(content, trayLoaderBytes) {
		return 0, "", errors.New("WebView2 加载器缓存校验失败")
	}
	dll, err := windows.LoadLibraryEx(path, 0, windows.LOAD_LIBRARY_SEARCH_SYSTEM32)
	if err != nil {
		return 0, "", err
	}
	entry, err = windows.GetProcAddress(dll, "CreateCoreWebView2EnvironmentWithOptions")
	if err != nil {
		_ = windows.FreeLibrary(dll)
		return 0, "", err
	}
	// Async environment creation may still be completing during shutdown.
	// Keep the official loader mapped for the launcher lifetime.
	return entry, profile, nil
}

func stageTrayLoader(path string, content []byte) error {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil // Non-regular/reparse file is rejected by locked verification.
		}
		if info.Size() == int64(len(content)) {
			if existing, readErr := os.ReadFile(path); readErr == nil && bytes.Equal(existing, content) {
				return nil
			}
		}
		// Self-heal a partial/corrupted regular cache file via atomic replacement.
	} else if !os.IsNotExist(err) {
		return err
	}
	var suffix [8]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	tmpPath := path + ".tmp-" + hex.EncodeToString(suffix[:])
	f, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(content)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	src16, err := windows.UTF16PtrFromString(tmpPath)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	dst16, err := windows.UTF16PtrFromString(path)
	if err != nil {
		_ = os.Remove(tmpPath)
		return err
	}
	if err := windows.MoveFileEx(src16, dst16, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH); err != nil {
		_ = os.Remove(tmpPath)
		// Another instance may have won the race and locked the valid loader.
		if _, statErr := os.Lstat(path); statErr == nil {
			return nil
		}
		return err
	}
	return nil
}

func trayCheckDirectory(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attr, err := windows.GetFileAttributes(name)
	if err != nil {
		return err
	}
	if attr&windows.FILE_ATTRIBUTE_DIRECTORY == 0 || attr&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return errors.New("WebView2 缓存路径包含重解析点或非目录")
	}
	return nil
}
