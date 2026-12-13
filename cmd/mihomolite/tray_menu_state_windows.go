//go:build windows

package main

const (
	trayCommandLauncher uint32 = 1001 + iota
	trayCommandPanel
	trayCommandConnect
	trayCommandRestart
	_ // Retired ID 1005. Do not reassign it to a different action.
	trayCommandQuit
	// A distinct ID prevents the worker from toggling a newer connection state.
	trayCommandDisconnect
)

type trayMenuItem struct {
	id      uint32 // Zero is a separator.
	label   string
	icon    trayMenuIcon
	enabled bool
	danger  bool
}

func trayConnectionItem(st State) trayMenuItem {
	row := trayMenuItem{id: trayCommandDisconnect, icon: trayMenuIconConnect, enabled: st.CanDisconnect, danger: true}
	switch {
	case trayCanCancelTun(st):
		row.label = "取消 TUN 连接"
	case st.ConnectionRetry.Active:
		row.label = "取消自动连接"
	case st.Running:
		row.label = "断开连接"
	default:
		row.id, row.label, row.enabled, row.danger = trayCommandConnect, "连接", st.CanConnect && !st.Busy, false
		if st.ConnectionMode == connectionModeTun {
			row.label = "连接 TUN"
		}
	}
	return row
}

func trayCanRestart(st State) bool {
	return st.Running && !st.Busy && st.ConnectionMode != connectionModeTun
}

func trayMenuItems(st State) [7]trayMenuItem {
	return [7]trayMenuItem{
		{id: trayCommandLauncher, label: "打开启动器页面", icon: trayMenuIconLauncher, enabled: true},
		{id: trayCommandPanel, label: "打开节点面板 (Zashboard)", icon: trayMenuIconPanel, enabled: trayPanelReady(st)},
		{},
		trayConnectionItem(st),
		{id: trayCommandRestart, label: "重启连接", icon: trayMenuIconRestart, enabled: trayCanRestart(st)},
		{},
		{id: trayCommandQuit, label: "退出", icon: trayMenuIconQuit, enabled: true, danger: true},
	}
}

func trayMenuCommandAllowed(id uint32, st State) bool {
	switch id {
	case trayCommandLauncher, trayCommandQuit:
		return true
	case trayCommandPanel:
		return trayPanelReady(st)
	case trayCommandConnect, trayCommandDisconnect:
		row := trayConnectionItem(st)
		return row.enabled && id == row.id
	case trayCommandRestart:
		return trayCanRestart(st)
	default:
		return false
	}
}
