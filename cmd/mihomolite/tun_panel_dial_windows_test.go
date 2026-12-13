package main

import (
	"context"
	"encoding/binary"
	"net"
	"os"
	"testing"
	"time"
)

func TestTunPanelCoreDialAuthenticatesConnection(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan net.Conn, 2)
	acceptDone := make(chan struct{})
	go func() {
		defer close(acceptDone)
		for i := 0; i < 2; i++ {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- conn
		}
	}()
	defer func() {
		_ = ln.Close()
		<-acceptDone
		close(accepted)
		for conn := range accepted {
			_ = conn.Close()
		}
	}()
	port := ln.Addr().(*net.TCPAddr).Port
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := tunPanelCoreDial(ctx, port, os.Getpid())
	if err != nil {
		t.Fatalf("current process server rejected: %v", err)
	}
	_ = conn.Close()
	wrong, err := tunPanelCoreDial(ctx, port, os.Getpid()+1)
	if err == nil || wrong != nil {
		if wrong != nil {
			_ = wrong.Close()
		}
		t.Fatal("wrong server PID accepted")
	}
}

func TestTunPanelConnectionOwnedBy(t *testing.T) {
	valid := func() []byte {
		table := make([]byte, 28)
		binary.LittleEndian.PutUint32(table[:4], 1)
		row := table[4:]
		binary.LittleEndian.PutUint32(row[0:4], 5)
		binary.LittleEndian.PutUint32(row[4:8], 0x0100007f)
		binary.BigEndian.PutUint16(row[8:10], 12345)
		binary.LittleEndian.PutUint32(row[12:16], 0x0100007f)
		binary.BigEndian.PutUint16(row[16:18], 54321)
		binary.LittleEndian.PutUint32(row[20:24], 987)
		return table
	}
	for _, tc := range []struct {
		name    string
		change  func([]byte) []byte
		want    bool
		wantErr bool
	}{
		{"exact server tuple", func(b []byte) []byte { return b }, true, false},
		{"empty", func([]byte) []byte { return nil }, false, true},
		{"short header", func(b []byte) []byte { return b[:3] }, false, true},
		{"short row", func(b []byte) []byte { return b[:27] }, false, true},
		{"huge count", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[:4], ^uint32(0)); return b }, false, true},
		{"wrong state", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[4:8], 2); return b }, false, false},
		{"wildcard local", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[8:12], 0); return b }, false, false},
		{"wrong remote", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[16:20], 0); return b }, false, false},
		{"wrong server port", func(b []byte) []byte { binary.BigEndian.PutUint16(b[12:14], 12346); return b }, false, false},
		{"wrong client port", func(b []byte) []byte { binary.BigEndian.PutUint16(b[20:22], 54322); return b }, false, false},
		{"wrong PID", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[24:28], 988); return b }, false, false},
		{"no rows", func(b []byte) []byte { binary.LittleEndian.PutUint32(b[:4], 0); return b[:4] }, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tunPanelConnectionOwnedBy(tc.change(valid()), 12345, 54321, 987)
			if got != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("got (%v,%v), want (%v,error=%v)", got, err, tc.want, tc.wantErr)
			}
		})
	}
	// A matching client-side row must never authorize the server side.
	table := valid()
	row := table[4:]
	binary.BigEndian.PutUint16(row[8:10], 54321)
	binary.BigEndian.PutUint16(row[16:18], 12345)
	if got, err := tunPanelConnectionOwnedBy(table, 12345, 54321, 987); got || err != nil {
		t.Fatalf("client row authorized server: %v %v", got, err)
	}
}
