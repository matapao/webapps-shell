package shell

import (
	"encoding/binary"
	"net"
	"os"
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
	client, _ := conn.LocalAddr().(*net.TCPAddr)
	server, _ := conn.RemoteAddr().(*net.TCPAddr)
	pid, bound := windowsTCPPeer(windowsConnections(), client.Port, server.Port)
	if int(pid) != os.Getpid() || !sameWindowsOwner(pid, bound) {
		t.Fatal("Windows did not identify the loopback client and its account")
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
