package shell

import (
	"encoding/binary"
	"io"
	"net"
	"os"
	"syscall"
	"testing"
	"time"
)

func TestWindowsBrowserPeer(t *testing.T) {
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	conn, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(t.Context(), "tcp4", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	// The browser handler looks up an accepted connection after reading a request.
	peer, err := ln.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = peer.Close() }()
	if err := peer.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte{1}); err != nil {
		t.Fatal(err)
	}
	var request [1]byte
	if _, err := io.ReadFull(peer, request[:]); err != nil {
		t.Fatal(err)
	}
	client, clientOK := peer.RemoteAddr().(*net.TCPAddr)
	server, serverOK := peer.LocalAddr().(*net.TCPAddr)
	if !clientOK || !serverOK {
		t.Fatal("expected a TCP connection")
	}
	table := windowsConnections()
	pid, bound := windowsTCPPeer(table, client.Port, server.Port)
	if int(pid) != os.Getpid() {
		t.Fatalf("loopback client PID mismatch (table bytes %d, missing %t)", len(table), pid == 0)
	}
	if bound == 0 {
		t.Fatal("missing TCP bind time")
	}
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		t.Fatal(err)
	}
	if sid, _ := windowsAccount(self); sid == "" {
		t.Fatal("could not read the current process account and session")
	}
	if !sameWindowsOwner(pid, bound) {
		t.Fatal("process identity or start time did not match the established connection")
	}
	if sameWindowsOwner(pid, 1) {
		t.Fatal("accepted a process newer than the socket")
	}
	if browserPeer(nil, client, server) {
		t.Fatal("the shell's own connection counted as a browser")
	}
}

func TestWindowsTCPPeer(t *testing.T) {
	// A matching record follows another established connection.
	table := make([]byte, 8+2*160)
	table[0] = 2
	row := table[8+160:]
	row[0], row[4], row[7], row[12], row[15] = 5, 127, 1, 127, 1
	binary.BigEndian.PutUint16(row[8:], 50001)
	binary.BigEndian.PutUint16(row[16:], 1234)
	binary.LittleEndian.PutUint32(row[20:], 6789)
	binary.LittleEndian.PutUint64(row[24:], 1<<60)
	copy(table[8:], row)
	table[8+9]++
	if pid, bound := windowsTCPPeer(table, 50001, 1234); pid != 6789 || bound != 1<<60 {
		t.Fatalf("wrong endpoint: %d, %d", pid, bound)
	}
	for _, field := range []int{0, 4, 8, 12, 16} {
		row[field]++
		if pid, _ := windowsTCPPeer(table, 50001, 1234); pid != 0 {
			t.Errorf("trusted a different connection at offset %d", field)
		}
		row[field]--
	}
	copy(table[8:], row)
	for _, invalid := range [][]byte{nil, table[:7], table[:len(table)-1], table} {
		if pid, _ := windowsTCPPeer(invalid, 50001, 1234); pid != 0 {
			t.Error("trusted a truncated or ambiguous table")
		}
	}
}
