//go:build windows

package main

import (
	"context"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Empty in releases; isolated integration builds set this with -ldflags -X.
var instanceNamespace string

func instanceObjectName(kind string) *uint16 {
	name := "Local\\MihomoLite"
	if instanceNamespace != "" {
		name += "-" + instanceNamespace
	}
	return windows.StringToUTF16Ptr(name + "-" + kind)
}

var (
	kernel32                = windows.NewLazySystemDLL("kernel32.dll")
	user32                  = windows.NewLazySystemDLL("user32.dll")
	procShowWindow          = user32.NewProc("ShowWindow")
	procSetForegroundWindow = user32.NewProc("SetForegroundWindow")
)

func acquireSingleInstance() (release func(), ok bool, err error) {
	handle, err := windows.CreateMutex(nil, false, instanceObjectName("SingleInstance"))
	if err == windows.ERROR_ALREADY_EXISTS {
		if handle != 0 {
			windows.CloseHandle(handle)
		}
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	return func() { windows.CloseHandle(handle) }, true, nil
}

func notifyExistingInstance() error {
	handle, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, instanceObjectName("ShowEvent"))
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return windows.SetEvent(handle)
}

func createShowEvent() (windows.Handle, error) {
	handle, err := windows.CreateEvent(nil, 0, 0, instanceObjectName("ShowEvent"))
	if err == windows.ERROR_ALREADY_EXISTS && handle != 0 {
		return handle, nil
	}
	return handle, err
}

func closeShowEvent(handle windows.Handle) {
	windows.CloseHandle(handle)
}

func watchShowEvent(ctx context.Context, handle windows.Handle, launcherURL string) {
	for ctx.Err() == nil {
		result, err := windows.WaitForSingleObject(handle, 250)
		if err != nil {
			return
		}
		if result == windows.WAIT_OBJECT_0 && ctx.Err() == nil {
			openURL(launcherURL)
		}
	}
}

func trayCanCancelTun(st State) bool {
	return st.ConnectionMode == connectionModeTun && st.Busy && !st.Running && st.CanDisconnect
}

func trayConnected(st State) bool {
	return st.Running && (st.ConnectionMode == connectionModeTun && st.TunEnabled || st.ConnectionMode != connectionModeTun && st.ProxyEnabled)
}

func trayPanelReady(st State) bool {
	return st.PanelReady && st.HasPanelURL && st.PanelURL != "" && (st.ConnectionMode != connectionModeTun || st.TunEnabled)
}

func trayStatusTooltip(st State) string {
	const title = "Mihomo Lite · "
	switch {
	case st.ConnectionRetry.Waiting:
		return title + "等待自动重连"
	case st.TunSetupRunning:
		return title + "正在准备 TUN 组件"
	case st.Busy || st.ConnectionRetry.Active:
		return title + "连接处理中"
	case st.TunCleanupPending:
		return title + "正在回收 TUN 网卡"
	case st.TunCleanupBlocked:
		return title + "TUN 清理待确认"
	case st.TunInstallRequired:
		return title + "需安装或更新 TUN 组件"
	case st.ConnectionError != "" || st.ConnectionMode != connectionModeTun && st.ProxyError != "":
		return title + "连接需要检查"
	case trayConnected(st) && st.ConnectionMode == connectionModeTun:
		return title + "TUN 已连接"
	case trayConnected(st):
		return title + "已连接"
	case st.Running:
		return title + "内核运行中，连接未就绪"
	default:
		return title + "未连接"
	}
}

var autoRunKey = `Software\Microsoft\Windows\CurrentVersion\Run`

const autoRunValue = "MihomoLite"

func setAutoStart(enabled bool) error {
	if !enabled {
		key, err := registry.OpenKey(registry.CURRENT_USER, autoRunKey, registry.SET_VALUE)
		if err == registry.ErrNotExist {
			return nil
		}
		if err != nil {
			return err
		}
		defer key.Close()
		err = key.DeleteValue(autoRunValue)
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	key, _, err := registry.CreateKey(registry.CURRENT_USER, autoRunKey, registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer key.Close()
	command, err := expectedAutoStartCommand()
	if err != nil {
		return err
	}
	return key.SetStringValue(autoRunValue, command)
}

func autoStartEnabled() bool { enabled, _ := readAutoStartEnabled(); return enabled }
