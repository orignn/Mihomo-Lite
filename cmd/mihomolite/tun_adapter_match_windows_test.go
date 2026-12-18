package main

import (
	"strings"
	"testing"
)

func TestTunAdapterMatchProvenance(t *testing.T) {
	id := tunSessionIdentity{adapter: "MihomoLite-abcdef012345", luid: 42}
	for _, tc := range []struct {
		name      string
		luid      uint64
		preflight bool
		want      tunAdapterMatchKind
		reason    string
	}{
		{"mihomolite-ABCDEF012345", 81, false, tunByName, "命中方式：精确会话名称。"},
		{"Renamed Tunnel", 42, false, tunByLUID, "命中方式：Windows 接口 ID（LUID）。"},
		{id.adapter, 42, false, tunByName | tunByLUID, "精确会话名称和 Windows 接口 ID（LUID）"},
		{"Clash Verge", 1337, false, 0, ""},
		{"MihomoLite-000000000000", 1337, false, 0, ""},
		{"MihomoLite-000000000000", 1337, true, tunByPrefix, ""},
		{"", 42, false, tunByLUID, "系统未返回可读名称"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := matchTunAdapter(id, tc.name, tc.luid, tc.preflight)
			if got.kind != tc.want || got.kind != 0 && got.name != tc.name {
				t.Fatalf("match=%+v, want kind=%d", got, tc.want)
			}
			detail := got.detail()
			if tc.reason == "" && detail != "" || tc.reason != "" && (!strings.Contains(detail, tc.reason) || !strings.Contains(detail, "不代表网卡由哪个应用创建")) {
				t.Fatalf("display=%q, want %q", detail, tc.reason)
			}
		})
	}
}

func TestTunAdapterDiagnosticNameBounded(t *testing.T) {
	name := "\t测试\n\u202e网卡 " + strings.Repeat("名", 200)
	label := displayTunAdapterName(name)
	if strings.ContainsAny(label, "\t\n\u202e") || !strings.HasPrefix(label, "「测试��网卡 ") || !strings.HasSuffix(label, "…」") || len([]rune(label)) != 99 {
		t.Fatalf("unexpected sanitized and bounded name: %q", label)
	}
}

func TestTunAdapterPresenceAndRecycledLUID(t *testing.T) {
	for _, tc := range []struct {
		oper uint32
		want bool
	}{
		{1, true},  // Up
		{2, true},  // Down (e.g. force-killed residual)
		{4, true},  // Unknown
		{5, true},  // Dormant
		{6, false}, // IfOperStatusNotPresent (already removed tombstone)
		{7, true},  // LowerLayerDown
	} {
		if got := tunAdapterPresenceRelevant(tc.oper); got != tc.want {
			t.Fatalf("tunAdapterPresenceRelevant(%d) = %v, want %v", tc.oper, got, tc.want)
		}
	}

	const ownGUID = "{D22C84D0-5C98-1CF8-FD6A-75849B9B5FE0}"
	const otherGUID = "{0AFD3ED9-02C8-0811-124D-1682118B6574}"
	id := tunSessionIdentity{adapter: "MihomoLite-181534b4a1a0", luid: 14918723538255872, guid: ownGUID}

	// Same LUID but a different live Wintun adapter GUID (e.g. Clash Verge "Meta") must not match.
	if got := matchTunAdapterWithGUID(id, "Meta", id.luid, otherGUID, false); got.kind != 0 {
		t.Fatalf("recycled LUID from another adapter falsely matched: %+v", got)
	}
	if !tunLUIDRecycledByOther(id, otherGUID) {
		t.Fatal("expected recycled LUID detection for different valid GUID")
	}
	if tunLUIDRecycledByOther(id, ownGUID) {
		t.Fatal("same GUID must not be treated as recycled")
	}
	if tunLUIDRecycledByOther(tunSessionIdentity{adapter: id.adapter, luid: id.luid}, otherGUID) {
		t.Fatal("missing session GUID must stay fail-closed")
	}

	// Same LUID and same GUID (even if renamed) still matches by LUID.
	if got := matchTunAdapterWithGUID(id, "Renamed Tunnel", id.luid, ownGUID, false); got.kind != tunByLUID {
		t.Fatalf("same GUID renamed adapter: got %+v, want tunByLUID", got)
	}
	// Exact session name still matches even if GUID differs.
	if got := matchTunAdapterWithGUID(id, id.adapter, id.luid, otherGUID, false); got.kind != tunByName {
		t.Fatalf("exact session name: got %+v, want tunByName", got)
	}
}
