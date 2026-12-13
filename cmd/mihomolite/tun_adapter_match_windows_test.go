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
