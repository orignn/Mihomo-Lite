package main

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	tunCloseConnectionsTimeout = 800 * time.Millisecond
	tunDisableTimeout          = 4 * time.Second
	tunGracefulStopMillis      = 3000
	tunForcedStopMillis        = 1600
	tunNetworkCleanupWait      = 10 * time.Second
	tunAdapterFallbackFirst    = 1500 * time.Millisecond
	tunAdapterFallbackRetry    = 4500 * time.Millisecond
	tunCleanupPoll             = 150 * time.Millisecond
	// Includes connection drain, graceful TUN disable, core stop waits,
	// Windows network confirmation, and margin for helper teardown.
	tunHelperCleanupWait = 24 * time.Second
	tunCleanupExitBase   = 0x40
)

type tunCleanupStatus uint32

const (
	tunCleanupCore tunCleanupStatus = 1 << iota
	tunCleanupAdapterPresent
	tunCleanupRoutesPresent
	tunCleanupAdapterQuery
	tunCleanupRoutesQuery
	tunCleanupStage
	tunCleanupNetworkMask = tunCleanupAdapterPresent | tunCleanupRoutesPresent | tunCleanupAdapterQuery | tunCleanupRoutesQuery
	tunCleanupMask        = tunCleanupCore | tunCleanupStage | tunCleanupNetworkMask
)

var errTunCleanup = errors.New("TUN 清理未获确认；不要重试，请先查看连接诊断")

func tunCleanupError(detail string) error {
	return fmt.Errorf("%w：%s", errTunCleanup, detail)
}

type tunSessionIdentity struct {
	adapter string
	luid    uint64
	guid    string
}

func (id tunSessionIdentity) valid() bool {
	return id.luid != 0 && tunAdapterPattern.MatchString(id.adapter)
}

// Only a classified helper result with no non-network failures qualifies for
// rechecking. An unavailable or unrecognized exit result is never sufficient.
type tunCleanupOutcome struct{ status tunCleanupStatus }

func (e tunCleanupOutcome) Error() string { return tunCleanupError(e.status.detail()).Error() }
func (e tunCleanupOutcome) Unwrap() error { return errTunCleanup }

func canRecheckTunNetwork(err error) bool {
	var outcome tunCleanupOutcome
	return errors.As(err, &outcome) && outcome.status != 0 && outcome.status&^tunCleanupNetworkMask == 0
}

type tunNetworkObservation struct {
	status tunCleanupStatus
	match  tunAdapterMatch
}

func probeTunSessionNetwork(id tunSessionIdentity) tunNetworkObservation {
	var obs tunNetworkObservation
	obs.status = tunNetworkCleanupStatus(
		func() (bool, error) {
			match, err := findTunAdapter(id, false)
			obs.match = match
			return match.kind != 0, err
		},
		func() (bool, error) {
			if obs.match.kind == 0 && tunLUIDRecycledByOtherAdapter(id) {
				return false, nil
			}
			present, _, err := tunRouteState(id.luid)
			return present, err
		},
	)
	return obs
}

func (s tunCleanupStatus) detail() string {
	var messages []string
	for _, item := range []struct {
		status  tunCleanupStatus
		message string
	}{
		{tunCleanupCore, "未确认 TUN 内核进程已退出"},
		{tunCleanupAdapterPresent, "确认期结束前仍检测到本次 TUN 虚拟网卡"},
		{tunCleanupRoutesPresent, "确认期结束前仍检测到本次 TUN 路由"},
		{tunCleanupAdapterQuery, "Windows 网卡查询失败，无法验证网卡是否已移除"},
		{tunCleanupRoutesQuery, "Windows 路由查询失败，无法验证路由是否已移除"},
		{tunCleanupStage, "未能移除辅助程序的临时工作目录"},
	} {
		if s&item.status != 0 {
			messages = append(messages, item.message)
		}
	}
	return strings.Join(messages, "；")
}

func (s tunCleanupStatus) exitCode() int { return tunCleanupExitBase | int(s) }

func tunCleanupFromExit(code uint32) tunCleanupStatus {
	code &^= tunExitForceAttempted
	bits := tunCleanupStatus(code &^ tunCleanupExitBase)
	if code&tunCleanupExitBase == 0 || bits == 0 || bits&^tunCleanupMask != 0 {
		return 0
	}
	return bits
}

func tunNetworkCleanupStatus(adapter, routes func() (bool, error)) tunCleanupStatus {
	var status tunCleanupStatus
	// Check both independently. An unavailable API must not hide a positively
	// identified residual from the other API, nor be read as absence.
	if found, err := adapter(); err != nil {
		status |= tunCleanupAdapterQuery
	} else if found {
		status |= tunCleanupAdapterPresent
	}
	if found, err := routes(); err != nil {
		status |= tunCleanupRoutesQuery
	} else if found {
		status |= tunCleanupRoutesPresent
	}
	return status
}

func tunCleanupPollInterval(elapsed time.Duration) time.Duration {
	if elapsed < 1500*time.Millisecond {
		return 50 * time.Millisecond
	}
	return tunCleanupPoll
}

func waitTunNetworkCleanup(probe func() tunCleanupStatus, now func() time.Time, pause func(time.Duration)) tunCleanupStatus {
	return waitTunNetworkCleanupWithFallback(probe, nil, now, pause)
}

func waitTunNetworkCleanupWithFallback(probe func() tunCleanupStatus, removeAdapter func(), now func() time.Time, pause func(time.Duration)) tunCleanupStatus {
	start := now()
	deadline := start.Add(tunNetworkCleanupWait)
	fallbackAttempts := 0
	for {
		status := probe()
		current := now()
		remaining := deadline.Sub(current)
		if status == 0 || remaining <= 0 {
			return status
		}
		elapsed := current.Sub(start)
		if removeAdapter != nil && status&tunCleanupAdapterPresent != 0 {
			if (fallbackAttempts == 0 && elapsed >= tunAdapterFallbackFirst) ||
				(fallbackAttempts == 1 && elapsed >= tunAdapterFallbackRetry) {
				fallbackAttempts++
				removeAdapter()
				current = now()
				remaining = deadline.Sub(current)
				if remaining <= 0 {
					return probe()
				}
			}
		}
		pause(min(tunCleanupPollInterval(current.Sub(start)), remaining))
	}
}
