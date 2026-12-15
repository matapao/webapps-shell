package tunnel

// The gateway: a public listener for devices. It reads the name a device asks
// for in its TLS hello and finds the host that name routes to:
//
//   - a fixed name (Routes, such as a public home): it passes the device's
//     bytes there and back still encrypted, and the TLS ends at the host;
//   - a random name under its zone (names.go): it ends the TLS itself, with
//     one certificate for the whole zone, and passes what the device sent
//     inside it to the host as it came, reading none of it and adding nothing.
//     The host gets the name, to check the device asks HTTP for the same one;
//     HTTP/2's reuse of a connection for another name of the certificate is
//     answered there with 421, and the browser connects again.
//
// It keeps nothing and logs nothing of a connection, not even its address.

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"os"
	"strings"
	"sync"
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

// A vanished peer cannot send EOF. Bound the lifetime of either direction
// even when the surviving peer continues to write.
const streamLifetime = 12 * time.Hour

// GatewayConf is what a gateway routes.
type GatewayConf struct {
	Routes map[string]string // fixed names, lower-case: name -> host; TLS passes through
	Zone   string            // random names under it end their TLS here; "" for none
	// Cert is the zone's certificate (one for *.zone), as the device's hello
	// asks for it.
	Cert func(*tls.ClientHelloInfo) (*tls.Certificate, error)
}

// Gateway passes each device that connects to ln to the host its name routes
// to, until ctx ends.
func Gateway(ctx context.Context, ln net.Listener, nc *nats.Conn, conf GatewayConf) error {
	var tc *tls.Config
	if conf.Zone != "" && conf.Cert != nil {
		tc = &tls.Config{GetCertificate: conf.Cert, MinVersion: tls.VersionTLS12, NextProtos: []string{"h2", "http/1.1"}}
	}
	go func() { <-ctx.Done(); _ = ln.Close() }()
	for {
		c, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil //nolint:nilerr // the listener closed because ctx ended: that is the gateway stopping, not failing
			}
			return err
		}
		go pass(ctx, c, nc, conf, tc)
	}
}

// pass reads the device's TLS hello for its name, opens a stream to the host,
// and copies both ways until either end closes.
func pass(ctx context.Context, c net.Conn, nc *nats.Conn, conf GatewayConf, tc *tls.Config) {
	defer func() { _ = c.Close() }()
	_ = c.SetReadDeadline(time.Now().Add(hello))
	name, read := serverName(ctx, c)
	name = strings.ToLower(name)
	dev := c // what is copied to and from the host: the device's TLS, or what it carries
	open := func(dctx context.Context, host string) (net.Conn, error) { return Dial(dctx, nc, host, read) }
	host := conf.Routes[name]
	if host == "" {
		var ok bool
		if host, ok = HostOf(name, conf.Zone); !ok || tc == nil || !ValidName(name) {
			return
		}
		s := tls.Server(replay{c, io.MultiReader(bytes.NewReader(read), c)}, tc)
		hctx, cancel := context.WithTimeout(ctx, hello)
		err := s.HandshakeContext(hctx)
		cancel()
		if err != nil {
			return
		}
		dev, open = s, func(dctx context.Context, host string) (net.Conn, error) { return DialName(dctx, nc, host, name) }
	}
	_ = c.SetReadDeadline(time.Time{})
	dctx, cancel := context.WithTimeout(ctx, hello)
	t, err := open(dctx, host)
	cancel()
	if err != nil {
		return
	}
	defer func() { _ = t.Close() }()
	bridge(ctx, dev, t, streamLifetime)
}

func bridge(ctx context.Context, dev, t net.Conn, lifetime time.Duration) {
	timer := time.NewTimer(lifetime)
	defer timer.Stop()
	done := make(chan struct{}, 2)
	go func() { _, _ = io.Copy(t, dev); done <- struct{}{} }()
	go func() { _, _ = io.Copy(dev, t); done <- struct{}{} }()
	select {
	case <-done: // either end closed: both go
	case <-ctx.Done():
	case <-timer.C:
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
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			name = h.ServerName
			return nil, errPeeked
		},
	}).HandshakeContext(ctx)
	return name, read.Bytes()
}

// replay reads the hello already read, then the rest: the gateway's own TLS
// for a name of its zone.
type replay struct {
	net.Conn
	r io.Reader
}

func (p replay) Read(b []byte) (int, error) { return p.r.Read(b) }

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

// CertFiles is a zone's certificate from its files (PEM), read again once a
// minute at most when they changed: whatever renews them (an ACME client of
// the operator's) needs no restart. Until the first read works, no handshake
// does.
func CertFiles(certFile, keyFile string) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	var (
		mu      sync.Mutex
		cert    *tls.Certificate
		mod     time.Time
		checked time.Time
	)
	return func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		mu.Lock()
		defer mu.Unlock()
		if cert != nil && time.Since(checked) < time.Minute {
			return cert, nil
		}
		checked = time.Now()
		fi, err := os.Stat(certFile)
		if err != nil {
			if cert != nil {
				return cert, nil
			}
			return nil, err
		}
		if cert != nil && fi.ModTime().Equal(mod) {
			return cert, nil
		}
		c, err := tls.LoadX509KeyPair(certFile, keyFile)
		if err != nil {
			if cert != nil {
				return cert, nil // a renewal half written: the one before, until it is whole
			}
			return nil, err
		}
		cert, mod = &c, fi.ModTime()
		return cert, nil
	}
}
