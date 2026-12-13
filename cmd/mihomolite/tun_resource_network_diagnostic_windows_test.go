package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows/registry"
)

// Single-resource opt-in diagnostic. All persisted values are enums, booleans,
// counts, or HTTP status; never persist a hostname, URL, error, or proxy address.
func TestTunResourceNetworkDiagnostic(t *testing.T) {
	source := os.Getenv("MIHOMO_TEST_TUN_SUBSCRIPTION")
	if source == "" {
		t.Skip("requires opt-in private subscription")
	}
	raw, e := os.ReadFile(source)
	if e != nil {
		t.Fatal("private subscription unavailable")
	}
	root, e := tunBundleDocument(raw)
	if e != nil {
		t.Fatal("private subscription invalid")
	}
	defs := mappingValue(root, "rule-providers")
	if defs == nil || len(defs.Content) < 2 {
		t.Fatal("private providers unavailable")
	}
	workspace, e := filepath.Abs(filepath.Join("..", ".."))
	if e != nil {
		t.Fatal("workspace unavailable")
	}
	audit := filepath.Join(workspace, ".cache", "tests", "opt012", "resource-audit-20261205")
	reportRaw, e := os.ReadFile(filepath.Join(audit, "report.json"))
	if e != nil {
		t.Fatal("resource audit required")
	}
	var previous []struct {
		Index          int  `json:"index"`
		DownloadPassed bool `json:"downloadPassed"`
	}
	if json.Unmarshal(reportRaw, &previous) != nil {
		t.Fatal("resource audit invalid")
	}
	index := 0
	for _, r := range previous {
		if !r.DownloadPassed {
			index = r.Index
			break
		}
	}
	if index < 1 || index*2 > len(defs.Content) {
		t.Fatal("no failed resource")
	}
	p, e := tunBundleParseSource(defs.Content[(index-1)*2+1])
	if e != nil {
		t.Fatal("resource source invalid")
	}
	u, e := url.Parse(p.url)
	if e != nil {
		t.Fatal("resource URL invalid")
	}
	result := struct {
		Index                       int    `json:"index"`
		HostClass                   string `json:"hostClass"`
		Category                    string `json:"category"`
		Timeout                     bool   `json:"timeout"`
		HTTPStatus                  int    `json:"httpStatus"`
		HTTPProxySet                bool   `json:"httpProxySet"`
		HTTPSProxySet               bool   `json:"httpsProxySet"`
		WinInetProxyEnabled         bool   `json:"winInetProxyEnabled"`
		WinInetProxyServerAvailable bool   `json:"winInetProxyServerAvailable"`
		CachedSameURLResource       bool   `json:"cachedSameURLResource"`
	}{Index: index, HostClass: "other", Category: "unknown", HTTPProxySet: os.Getenv("HTTP_PROXY") != "", HTTPSProxySet: os.Getenv("HTTPS_PROXY") != ""}
	switch strings.ToLower(u.Hostname()) {
	case "raw.githubusercontent.com":
		result.HostClass = "raw.github"
	case "github.com":
		result.HostClass = "github"
	}
	if key, e := registry.OpenKey(registry.CURRENT_USER, `Software\Microsoft\Windows\CurrentVersion\Internet Settings`, registry.QUERY_VALUE); e == nil {
		enabled, _, _ := key.GetIntegerValue("ProxyEnable")
		server, _, _ := key.GetStringValue("ProxyServer")
		result.WinInetProxyEnabled = enabled != 0
		result.WinInetProxyServerAvailable = strings.TrimSpace(server) != ""
		key.Close()
	}
	// The audit's index mapping is the only cache evidence with a proven source
	// binding. Never infer equal URLs from generic files or open runtime data.
	_, statErr := os.Stat(filepath.Join(audit, "private-resources", leftPadResourceIndex(index), "raw.bin"))
	result.CachedSameURLResource = statErr == nil
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatal("default transport unavailable")
	}
	transport := base.Clone()
	transport.Proxy = nil
	defer transport.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	req, e := http.NewRequestWithContext(ctx, http.MethodGet, p.url, nil)
	if e != nil {
		t.Fatal("request unavailable")
	}
	resp, e := (&http.Client{Transport: transport, CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }}).Do(req)
	if e == nil {
		result.HTTPStatus = resp.StatusCode
		result.Category = "http"
		resp.Body.Close()
	} else {
		var ne net.Error
		var dns *net.DNSError
		var cert *tls.CertificateVerificationError
		var authority x509.UnknownAuthorityError
		var op *net.OpError
		switch {
		case errors.As(e, &dns):
			result.Category = "dns"
		case errors.As(e, &cert) || errors.As(e, &authority):
			result.Category = "tls"
		case errors.As(e, &ne) && ne.Timeout():
			result.Category = "timeout"
		case errors.As(e, &op):
			result.Category = "network"
		default:
			result.Category = "other"
		}
		if errors.As(e, &ne) {
			result.Timeout = ne.Timeout()
		}
	}
	encoded, e := json.MarshalIndent(result, "", "  ")
	if e != nil || os.WriteFile(filepath.Join(audit, "network-diagnostic.json"), append(encoded, '\n'), 0600) != nil {
		t.Fatal("diagnostic persistence failed")
	}
	t.Logf("resource index %d: hostClass=%s category=%s timeout=%t HTTPStatus=%d; envHTTP=%t envHTTPS=%t WinInetEnabled=%t WinInetServerAvailable=%t boundCache=%t", result.Index, result.HostClass, result.Category, result.Timeout, result.HTTPStatus, result.HTTPProxySet, result.HTTPSProxySet, result.WinInetProxyEnabled, result.WinInetProxyServerAvailable, result.CachedSameURLResource)
}

func leftPadResourceIndex(index int) string {
	return string(rune('0'+index/10)) + string(rune('0'+index%10))
}
