package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	windowTitle = "MihomoLite · TUN 首次部署"
	verifyFlag  = "--verify-zip"
	planFlag    = "--check-new-install"
	applyFlag   = "--deploy-verified"
	iconInfo    = 0x40
	iconWarning = 0x30
)

func message(text string, flags uintptr) uintptr {
	body, _ := windows.UTF16PtrFromString(text)
	title, _ := windows.UTF16PtrFromString(windowTitle)
	// MB_SETFOREGROUND | MB_TASKMODAL, with a real cancel button where needed.
	r, _, _ := windows.NewLazySystemDLL("user32.dll").NewProc("MessageBoxW").Call(0, uintptr(unsafe.Pointer(body)), uintptr(unsafe.Pointer(title)), flags|0x10000|0x2000)
	return r
}

type openFileName struct {
	size                         uint32
	owner, instance              windows.Handle
	filter, customFilter         *uint16
	maxCustomFilter, filterIndex uint32
	file                         *uint16
	maxFile                      uint32
	fileTitle                    *uint16
	maxFileTitle                 uint32
	initialDir, title            *uint16
	flags                        uint32
	fileOffset, extensionOffset  uint16
	defaultExt                   *uint16
	customData, hook             uintptr
	template                     *uint16
	reserved                     uintptr
	reservedFlags, flagsEx       uint32
}

func chooseZIP() (string, error) {
	buf := make([]uint16, 32768)
	filter := utf16.Encode([]rune("MihomoLite 完整发布包 (*.zip)\x00*.zip\x00\x00"))
	title, _ := windows.UTF16PtrFromString("选择 " + approvedBuild + " 的原始完整 ZIP（不需先解压）")
	o := openFileName{
		filter: &filter[0], filterIndex: 1, file: &buf[0], maxFile: uint32(len(buf)), title: title,
		// OFN_EXPLORER | OFN_NODEREFERENCELINKS | OFN_FILEMUSTEXIST |
		// OFN_PATHMUSTEXIST | OFN_NOCHANGEDIR | OFN_HIDEREADONLY.
		flags: 0x80000 | 0x100000 | 0x1000 | 0x800 | 0x8 | 0x4,
	}
	o.size = uint32(unsafe.Sizeof(o))
	comdlg := windows.NewLazySystemDLL("comdlg32.dll")
	if err := comdlg.Load(); err != nil {
		return "", errors.New("无法打开 Windows 文件选择器。")
	}
	r, _, _ := comdlg.NewProc("GetOpenFileNameW").Call(uintptr(unsafe.Pointer(&o)))
	runtime.KeepAlive(filter)
	if r == 0 {
		if code, _, _ := comdlg.NewProc("CommDlgExtendedError").Call(); code != 0 {
			return "", errors.New("Windows 文件选择器读取失败。")
		}
		return "", nil // closed by user
	}
	return windows.UTF16ToString(buf), nil
}

type shellExecuteInfo struct {
	size, mask                        uint32
	hwnd                              windows.Handle
	verb, file, parameters, directory *uint16
	show                              int32
	instance, idList                  windows.Handle
	class                             *uint16
	classKey                          windows.Handle
	hotKey                            uint32
	icon, process                     windows.Handle
}

func requestAdmin(archive string) error {
	self, err := os.Executable()
	if err != nil {
		return errInputPath
	}
	var pins dirPins
	defer pins.close()
	f, err := pinInput(&pins, self)
	if err != nil {
		return err
	}
	defer f.Close()
	sysDir, err := windows.GetSystemDirectory()
	if err != nil {
		return errDirectory
	}
	verb, _ := windows.UTF16PtrFromString("runas")
	file, _ := windows.UTF16PtrFromString(self)
	dir, _ := windows.UTF16PtrFromString(sysDir)
	args, err := windows.UTF16PtrFromString(windows.ComposeCommandLine([]string{applyFlag, archive}))
	if err != nil {
		return errInputPath
	}
	s := shellExecuteInfo{mask: 0x40 | 0x100, verb: verb, file: file, parameters: args, directory: dir}
	s.size = uint32(unsafe.Sizeof(s))
	r, _, err := windows.NewLazySystemDLL("shell32.dll").NewProc("ShellExecuteExW").Call(uintptr(unsafe.Pointer(&s)))
	if r == 0 {
		if errors.Is(err, windows.ERROR_CANCELLED) {
			return windows.ERROR_CANCELLED
		}
		return errors.New("Windows 未能启动管理员部署。请检查系统策略；不要关闭 UAC 或安全防护。")
	}
	if s.process == 0 {
		return errors.New("无法追踪管理员部署进程；请核对安装状态，不要重复提交。")
	}
	defer windows.CloseHandle(s.process)
	if event, err := windows.WaitForSingleObject(s.process, windows.INFINITE); event != windows.WAIT_OBJECT_0 || err != nil {
		return errors.New("无法确认管理员部署结束；请核对安装状态，不要重复提交。")
	}
	var code uint32
	if windows.GetExitCodeProcess(s.process, &code) != nil || (code != 0 && code != 4) {
		return errors.New("未能确认管理员部署结果；请核对安装状态。")
	}
	return nil // the elevated process presents either the verified result or its error
}

func runInteractive() error {
	if windows.GetCurrentProcessToken().IsElevated() {
		return errors.New("请先以普通权限双击部署工具。选包并核验通过后，工具才请求管理员授权。")
	}
	path, err := chooseZIP()
	if err != nil || path == "" {
		return err
	}
	var pins dirPins
	defer pins.close()
	f, err := pinInput(&pins, path)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err = readPinnedBundle(f); err != nil {
		return err
	}
	d, err := openDestination()
	if err != nil {
		return err
	}
	defer d.locks.close()
	if err = d.checkFresh(); err != nil {
		return err
	}
	text := "已核对完整 ZIP 和五项 TUN 组件的固定 SHA-256：\n" + approvedBuild +
		"\n\n将在此电脑的 Program Files 固定目录首次部署受保护组件。" +
		"不启动 TUN，不改系统代理或配置。\n\n点击确定后再核对 Windows 管理员提示。此工具未做 Windows 发布者签名；只有已独立核对工具摘要时才继续。"
	// OK/Cancel with Cancel as the default. In particular Enter on initial
	// focus never initiates an installation.
	if message(text, 0x1|0x100|iconInfo) != 1 {
		return nil
	}
	return requestAdmin(f.Name())
}

func run(args []string) int {
	if err := windows.SetDefaultDllDirectories(windows.LOAD_LIBRARY_SEARCH_SYSTEM32); err != nil {
		fmt.Fprintln(os.Stderr, "Cannot enforce system-only DLL lookup.")
		return 2
	}
	if len(args) == 0 {
		if err := runInteractive(); err != nil {
			if errors.Is(err, windows.ERROR_CANCELLED) {
				message("你取消了管理员授权；本工具没有安装任何组件。", iconInfo)
				return 0
			}
			message(err.Error(), iconWarning)
			return 2
		}
		return 0
	}
	if len(args) != 2 {
		return 2
	}
	switch args[0] {
	case verifyFlag, planFlag:
		// Read-only diagnostics. Only the plan check consults destinations.
		var pins dirPins
		defer pins.close()
		path, err := filepath.Abs(args[1])
		if err != nil {
			return 2
		}
		f, err := pinInput(&pins, path)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 2
		}
		defer f.Close()
		if _, err := readPinnedBundle(f); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 3
		}
		if args[0] == planFlag {
			d, err := openDestination()
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 6
			}
			defer d.locks.close()
			if err := d.checkFresh(); err != nil {
				fmt.Fprintln(os.Stderr, err)
				if errors.Is(err, errExisting) {
					fmt.Fprintln(os.Stderr, "existing-tun-destination")
				}
				return 6
			}
		}
		fmt.Printf("verified %s zip=%s components=%d; read-only\n", approvedBuild, zipSHA, len(approvedFiles))
		return 0
	case applyFlag:
		// Internal handoff. Require a real elevated token before opening input
		// or inspecting any destination, and recheck the same fixed trust pins.
		if !windows.GetCurrentProcessToken().IsElevated() {
			fmt.Fprintln(os.Stderr, "administrator token required; no installation")
			return 5
		}
		keep, err := installFresh(args[1])
		if err != nil {
			text := err.Error()
			if keep {
				text += "\n\n本次已生成的受保护文件或暂存将保留供核对，不会覆盖或自动清理。请勿直接删除目录。"
			}
			message(text, iconWarning)
			return 4
		}
		text := "TUN 组件已部署并复核，未启动 TUN。\n\n请完整解压同一个 ZIP，以普通权限启动 MihomoLite，再按需选择并连接 TUN。"
		if keep {
			text += "\n\n本次部分管理员暂存无法清理，已保留，不影响核验通过的安装。"
		}
		message(text, iconInfo)
		return 0
	default:
		return 2
	}
}

func main() {
	runtime.LockOSThread() // one UI thread for the native file and consent dialogs
	os.Exit(run(os.Args[1:]))
}
