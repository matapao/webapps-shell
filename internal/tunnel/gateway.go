package tunnel

// The gateway: a public listener for devices. It reads only the name a device
// asks for in its TLS hello, finds the host that name routes to, and passes the
// device's bytes there and back, still encrypted: the TLS ends at the host. It
// keeps nothing and logs nothing of a connection.

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// ValidHost is a host's name: 8 to 32 of a-z and 0-9.
func ValidHost(h string) bool {
	if len(h) < 8 || len(h) > 32 {
		return false
	}
	for _, r := range h {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// hello is how long a device has to say which name it wants.
const hello = 10 * time.Second

// Gateway passes each device that connects to ln to the host its name routes
// to (routes: lower-case name -> host), until ctx ends.
func Gateway(ctx context.Context, ln net.Listener, nc *nats.Conn, routes map[string]string) error {
	go func() { <-ctx.Done(); _ = ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // the listener closed because ctx ended: that is the gateway stopping, not failing
			}
			return err
		}
		go pass(ctx, c, nc, routes)
	}
}

// pass reads the device's TLS hello for its name, opens a stream to the host,
// and copies both ways until either end closes.
func pass(ctx context.Context, c net.Conn, nc *nats.Conn, routes map[string]string) {
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(hello))
	name, read := serverName(ctx, c)
	host := routes[strings.ToLower(name)]
	if host == "" {
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	dctx, cancel := context.WithTimeout(ctx, hello)
	t, err := Dial(dctx, nc, host)
	cancel()
	if err != nil {
		return
	}
	defer func() { _ = t.Close() }()
	if _, err := t.Write(read); err != nil {
		return
	}
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(t, c); done <- struct{}{} }()
	go func() { _, _ = io.Copy(c, t); done <- struct{}{} }()
	select {
	case <-done: // either end closed: both go
	case <-ctx.Done():
	}
}

// errPeeked stops the handshake once the hello is read.
var errPeeked = errors.New("peeked")

// serverName is the name in the TLS hello c starts with, and the bytes read
// for it, to be passed on as they came. Go's own TLS reads the hello (within
// c's read deadline); nothing is answered.
func serverName(ctx context.Context, c net.Conn) (string, []byte) {
	var read bytes.Buffer
	var name string
	_ = tls.Server(peek{c, io.TeeReader(c, &read)}, &tls.Config{
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			name = h.ServerName
			return nil, errPeeked
		},
	}).HandshakeContext(ctx)
	return name, read.Bytes()
}

// peek reads from r and writes nothing back: the device hears only its host.
type peek struct {
	net.Conn
	r io.Reader
}

func (p peek) Read(b []byte) (int, error)     { return p.r.Read(b) }
func (peek) Write([]byte) (int, error)        { return 0, io.ErrClosedPipe }
func (peek) Close() error                     { return nil }
func (peek) SetDeadline(time.Time) error      { return nil }
func (peek) SetWriteDeadline(time.Time) error { return nil }
