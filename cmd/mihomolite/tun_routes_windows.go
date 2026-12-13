package main

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"unsafe"

	"golang.org/x/sys/windows"
)

type tunRouteRow struct {
	luid                                               uint64
	index                                              uint32
	prefix                                             [28]byte // SOCKADDR_INET: sockaddr_in or sockaddr_in6.
	prefixLength                                       byte
	_                                                  [3]byte
	nextHop                                            [28]byte
	sitePrefixLength                                   byte
	_                                                  [3]byte
	validLifetime, preferredLifetime, metric, protocol uint32
	_                                                  [4]byte
	age, origin                                        uint32
}

type tunRouteTable struct {
	size  uint32
	_     uint32
	first tunRouteRow
}

var (
	tunIPv4        = netip.MustParsePrefix("198.18.0.1/30")
	tunIPHelper    = windows.NewLazySystemDLL("iphlpapi.dll")
	tunGetRoutes   = tunIPHelper.NewProc("GetIpForwardTable2")
	tunFreeRoutes  = tunIPHelper.NewProc("FreeMibTable")
	tunIndexToLUID = tunIPHelper.NewProc("ConvertInterfaceIndexToLuid")
)

// A zero LUID searches only for the fixed TUN default-route fingerprint.
// Readiness always requires a matching nonzero LUID and the expected metric.
func tunRouteState(luid uint64) (present, defaultV4 bool, err error) {
	var table *tunRouteTable
	code, _, _ := tunGetRoutes.Call(windows.AF_UNSPEC, uintptr(unsafe.Pointer(&table)))
	if code != 0 || table == nil {
		return false, false, errors.New("无法确认 TUN 路由")
	}
	defer tunFreeRoutes.Call(uintptr(unsafe.Pointer(table)))
	if table.size > 1<<20 {
		return false, false, errors.New("TUN 路由表大小无效")
	}
	for _, row := range unsafe.Slice(&table.first, int(table.size)) {
		fingerprint := row.prefixLength == 0 && row.prefix[0] == windows.AF_INET && row.prefix[1] == 0 && [4]byte(row.prefix[4:8]) == [4]byte{} && row.nextHop[0] == windows.AF_INET && row.nextHop[1] == 0 && [4]byte(row.nextHop[4:8]) == [4]byte{198, 18, 0, 2}
		if luid == 0 && fingerprint {
			return true, false, nil
		}
		if luid != 0 && row.luid == luid {
			present = true
			defaultV4 = defaultV4 || fingerprint && row.metric == 0
		}
	}
	return present, defaultV4, nil
}

// net.Interfaces omits interfaces that are no longer bound to TCP/IP. For
// cleanup and conflict checks, include those interfaces by name or saved LUID.
func tunAdapterExists(adapter string, luid uint64, otherTun bool) (bool, error) {
	match, err := findTunAdapter(tunSessionIdentity{adapter: adapter, luid: luid}, otherTun)
	return match.kind != 0, err
}

func findTunAdapter(id tunSessionIdentity, otherTun bool) (tunAdapterMatch, error) {
	var empty tunAdapterMatch
	size := uint32(16 << 10)
	for range 4 {
		if size == 0 || size > 4<<20 {
			break
		}
		buffer := make([]byte, size)
		first := (*windows.IpAdapterAddresses)(unsafe.Pointer(&buffer[0]))
		err := windows.GetAdaptersAddresses(windows.AF_UNSPEC, windows.GAA_FLAG_INCLUDE_ALL_INTERFACES|windows.GAA_FLAG_SKIP_UNICAST|windows.GAA_FLAG_SKIP_ANYCAST|windows.GAA_FLAG_SKIP_MULTICAST|windows.GAA_FLAG_SKIP_DNS_SERVER, 0, first, &size)
		if errors.Is(err, windows.ERROR_BUFFER_OVERFLOW) {
			continue
		}
		if errors.Is(err, windows.ERROR_NO_DATA) {
			return empty, nil
		}
		if err != nil {
			return empty, err
		}
		for a := first; a != nil; a = a.Next {
			name := windows.UTF16PtrToString(a.FriendlyName)
			if match := matchTunAdapter(id, name, a.Luid, otherTun); match.kind != 0 {
				return match, nil
			}
		}
		return empty, nil
	}
	return empty, errors.New("无法确认 TUN 适配器")
}

func readTunInterfaces(adapter string, conflicts bool) (luid uint64, addressReady, found bool, err error) {
	list, err := net.Interfaces()
	if err != nil {
		return 0, false, false, err
	}
	for _, iface := range list {
		sameName := strings.EqualFold(iface.Name, adapter)
		named := len(iface.Name) >= len(tunAdapterPrefix) && strings.EqualFold(iface.Name[:len(tunAdapterPrefix)], tunAdapterPrefix)
		if !sameName && conflicts && named {
			return 0, false, true, nil
		}
		if !sameName && !conflicts {
			continue
		}
		if sameName {
			found = true
			if conflicts {
				return 0, false, true, nil
			}
			code, _, _ := tunIndexToLUID.Call(uintptr(iface.Index), uintptr(unsafe.Pointer(&luid)))
			if code != 0 {
				return 0, false, true, errors.New("无法读取 TUN 接口标识")
			}
		}
		addrs, err := iface.Addrs()
		if err != nil {
			return 0, false, false, err
		}
		for _, addr := range addrs {
			block, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			ip, ok := netip.AddrFromSlice(block.IP)
			if !ok {
				continue
			}
			ip = ip.Unmap()
			bits, size := block.Mask.Size()
			if sameName && ip == tunIPv4.Addr() && bits == tunIPv4.Bits() && size == 32 && iface.Flags&net.FlagUp != 0 {
				addressReady = true
			}
			if conflicts && tunIPv4.Contains(ip) {
				return 0, false, true, nil
			}
		}
		if sameName {
			return luid, addressReady, true, nil
		}
	}
	return luid, addressReady, found, nil
}
