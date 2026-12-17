package shell

import (
	"net"
	"net/http"
)

// Proof is about the other end of this live connection, never its headers.
// Limit OS queries (which may involve a process table walk) under load.
var browserChecks = make(chan struct{}, 4)

func sameBrowserUser(r *http.Request) bool {
	c, _ := r.Context().Value(browserConnKey{}).(*net.TCPConn)
	if c == nil {
		return false
	}
	server, _ := c.LocalAddr().(*net.TCPAddr)
	client, _ := c.RemoteAddr().(*net.TCPAddr)
	if server == nil || client == nil || client.IP.String() != "127.0.0.1" ||
		server.IP.String() != "127.0.0.1" || client.Port == server.Port {
		return false
	}
	select {
	case browserChecks <- struct{}{}:
		defer func() { <-browserChecks }()
		return browserPeer(r, client, server) && r.Context().Err() == nil
	default:
		return false
	}
}
