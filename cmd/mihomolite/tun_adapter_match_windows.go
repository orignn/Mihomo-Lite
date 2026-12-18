package main

import (
	"strings"
	"unicode"
)

type tunAdapterMatchKind uint8

const (
	tunByName tunAdapterMatchKind = 1 << iota
	tunByLUID
	tunByPrefix // Conflict preflight only; never used to attribute cleanup.
)

type tunAdapterMatch struct {
	name string
	kind tunAdapterMatchKind
	luid uint64
}

func matchTunAdapter(id tunSessionIdentity, name string, luid uint64, otherTun bool) tunAdapterMatch {
	return matchTunAdapterWithGUID(id, name, luid, "", otherTun)
}

func matchTunAdapterWithGUID(id tunSessionIdentity, name string, luid uint64, adapterGUID string, otherTun bool) tunAdapterMatch {
	var kind tunAdapterMatchKind
	if strings.EqualFold(name, id.adapter) {
		kind |= tunByName
	}
	luidMatches := id.luid != 0 && luid == id.luid
	if luidMatches && id.guid != "" && validTunGUID(adapterGUID) && !strings.EqualFold(adapterGUID, id.guid) {
		// Windows reuses Wintun NetLuidIndex slots across consecutive adapters;
		// a different InterfaceGuid proves this LUID now belongs to another adapter.
		luidMatches = false
	}
	if luidMatches {
		kind |= tunByLUID
	}
	if kind == 0 && otherTun && len(name) >= len(tunAdapterPrefix) && strings.EqualFold(name[:len(tunAdapterPrefix)], tunAdapterPrefix) {
		kind = tunByPrefix
	}
	if kind == 0 {
		return tunAdapterMatch{}
	}
	return tunAdapterMatch{name: name, kind: kind, luid: luid}
}

func displayTunAdapterName(name string) string {
	var label strings.Builder
	count := 0
	for _, r := range strings.TrimSpace(name) {
		if count == 96 {
			label.WriteRune('…')
			break
		}
		// Display-only: never use a filtered alias for comparison. Strip control
		// and formatting characters that can obscure evidence (e.g. bidi marks).
		if !unicode.IsPrint(r) || unicode.Is(unicode.Cf, r) {
			r = '�'
		}
		label.WriteRune(r)
		count++
	}
	if label.Len() == 0 {
		return "（系统未返回可读名称）"
	}
	return "「" + label.String() + "」"
}

func (m tunAdapterMatch) detail() string {
	var why string
	switch m.kind {
	case tunByName:
		why = "精确会话名称"
	case tunByLUID:
		why = "Windows 接口 ID（LUID）"
	case tunByName | tunByLUID:
		why = "精确会话名称和 Windows 接口 ID（LUID）"
	default:
		return ""
	}
	return "匹配网卡：" + displayTunAdapterName(m.name) + "；命中方式：" + why + "。这不代表网卡由哪个应用创建。"
}

func tunStopAdapterDetail(match tunAdapterMatch, err error) string {
	if err != nil {
		return "。停止后补充读取 Windows 网卡清单失败，原有锁止状态不变。"
	}
	if detail := match.detail(); detail != "" {
		return "。停止后补充查询 · " + detail
	}
	return "。停止后补充查询已看不到匹配网卡；这不是完整的网卡与路由复查，原有锁止状态不变。"
}
