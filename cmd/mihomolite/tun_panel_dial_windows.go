package main

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"runtime"
	"strconv"
	"unsafe"

	"golang.org/x/sys/windows"
)

// tunPanelCoreDial authenticates the server end of this exact TCP connection
// before a caller can send the privileged controller credential. The caller
// must retain the expected core's process handle for the entire session so its
// PID cannot be reused. Port ownership alone is insufficient after a bind race.
func tunPanelCoreDial(ctx context.Context, port int, pid int) (net.Conn, error) {
	if port < 1 || port > 65535 || pid <= 0 || uint64(pid) > uint64(^uint32(0)) {
		return nil, errors.New("TUN controller endpoint identity is invalid")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		return nil, err
	}
	local, ok := conn.LocalAddr().(*net.TCPAddr)
	if !ok || !local.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		_ = conn.Close()
		return nil, errors.New("TUN controller client endpoint is invalid")
	}
	table, err := tunPanelTCPConnections(ctx)
	if err == nil {
		var owned bool
		owned, err = tunPanelConnectionOwnedBy(table, port, local.Port, pid)
		if err == nil && !owned {
			err = errors.New("TUN controller connection owner does not match the core")
		}
	}
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

func tunPanelTCPConnections(ctx context.Context) ([]byte, error) {
	const ownerPIDConnections = 4 // TCP_TABLE_OWNER_PID_CONNECTIONS
	var size uint32
	var table []byte
	for attempt := 0; attempt < 4; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var ptr uintptr
		if len(table) != 0 {
			ptr = uintptr(unsafe.Pointer(&table[0]))
		}
		code, _, _ := getExtendedTCPTable.Call(ptr, uintptr(unsafe.Pointer(&size)), 0, windows.AF_INET, ownerPIDConnections, 0)
		runtime.KeepAlive(table)
		if code == 0 {
			if size > uint32(len(table)) {
				return nil, errors.New("Windows TCP connection table size is invalid")
			}
			return table[:size], nil
		}
		if windows.Errno(code) == windows.ERROR_INSUFFICIENT_BUFFER && size >= 4 && size <= 16<<20 {
			table = make([]byte, size)
			continue
		}
		return nil, fmt.Errorf("read Windows TCP connection table: %w", windows.Errno(code))
	}
	return nil, errors.New("Windows TCP connection table changed repeatedly")
}

func tunPanelConnectionOwnedBy(table []byte, serverPort, clientPort, pid int) (bool, error) {
	const rowSize = 24 // MIB_TCPROW_OWNER_PID: state, local addr/port, remote addr/port, PID.
	if len(table) < 4 || uint64(binary.LittleEndian.Uint32(table[:4])) > uint64((len(table)-4)/rowSize) {
		return false, errors.New("Windows TCP connection table format is invalid")
	}
	if serverPort < 1 || serverPort > 65535 || clientPort < 1 || clientPort > 65535 || pid <= 0 || uint64(pid) > uint64(^uint32(0)) {
		return false, errors.New("TUN controller connection identity is invalid")
	}
	found := false
	for i, count := 0, int(binary.LittleEndian.Uint32(table[:4])); i < count; i++ {
		row := table[4+i*rowSize:][:rowSize]
		if binary.LittleEndian.Uint32(row[0:4]) != 5 || // MIB_TCP_STATE_ESTAB
			binary.LittleEndian.Uint32(row[4:8]) != 0x0100007f ||
			int(binary.BigEndian.Uint16(row[8:10])) != serverPort ||
			binary.LittleEndian.Uint32(row[12:16]) != 0x0100007f ||
			int(binary.BigEndian.Uint16(row[16:18])) != clientPort {
			continue
		}
		if binary.LittleEndian.Uint32(row[20:24]) != uint32(pid) {
			return false, nil
		}
		found = true
	}
	return found, nil
}
