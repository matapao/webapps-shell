// Package tunnel carries a byte stream over NATS subjects, as a net.Conn on
// both ends: a gateway opens a stream to a host, and the host takes it as a
// connection of its listener (Listen). A stream is one of two kinds:
//
//   - a device's own TLS (Dial), for a fixed name whose certificate the host
//     holds: only the host ends it, and the gateway and the NATS server carry
//     ciphertext;
//   - what a device sent inside the TLS the gateway ended (DialName), for a
//     random name under the gateway's zone: the host gets those bytes as they
//     came, and the name the device asked for, and nothing else.
//
// Subjects, for a host named h and a stream s: the gateway asks tunnel.h.open
// with s and either the stream's first bytes (the device's TLS hello, so the
// host's answer comes with the open's, a round trip sooner) or "/" and the
// name, then sends on tunnel.h.s.up, and hears on tunnel.h.s.down. An empty
// message ends a direction. Nothing in either is the device's but its bytes.
package tunnel

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
)

// chunk is the most a message carries: well within the server's payload.
const chunk = 32 * 1024

// addr is a tunnel's end, for net.Conn's addresses: the device's own is the
// gateway's to know, never the host's.
type addr string

func (addr) Network() string  { return "nats" }
func (a addr) String() string { return string(a) }

// conn is one direction sent on `out` and the other heard on `in`.
type conn struct {
	nc         *nats.Conn
	out        string
	in         *nats.Subscription
	name       string // the name a device asked the gateway for, when the gateway ended its TLS
	status     chan nats.Status
	reconnects uint64

	readMu, writeMu sync.Mutex
	mu              sync.Mutex
	writeDeadline   time.Time
	buf             []byte
	eof             bool
	deadline        time.Time
	wake            context.CancelFunc
	closed          bool
}

func newConn(nc *nats.Conn, out string, in *nats.Subscription, first []byte) *conn {
	// Core NATS does not replay missed chunks or EOF. Keep the listener,
	// but end each stream as soon as its subscription can have a gap.
	c := &conn{nc: nc, out: out, in: in, buf: first, reconnects: nc.Stats().Reconnects,
		status: nc.StatusChanged(nats.RECONNECTING, nats.DISCONNECTED, nats.CLOSED)}
	go func() {
		if _, interrupted := <-c.status; interrupted {
			_ = c.Close()
		}
	}()
	return c
}

func (c *conn) Read(p []byte) (int, error) {
	c.readMu.Lock()
	defer c.readMu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	for {
		switch {
		case c.closed:
			return 0, net.ErrClosed
		case c.eof:
			return 0, io.EOF
		case !c.deadline.IsZero() && !time.Now().Before(c.deadline):
			return 0, os.ErrDeadlineExceeded
		}
		if len(c.buf) > 0 || len(p) == 0 {
			break
		}
		// A new deadline wakes the read (net/http ends a pending read so), which
		// then looks at it again.
		var ctx context.Context
		var cancel context.CancelFunc
		if c.deadline.IsZero() {
			ctx, cancel = context.WithCancel(context.Background())
		} else {
			ctx, cancel = context.WithDeadline(context.Background(), c.deadline)
		}
		c.wake = cancel
		sub := c.in
		c.mu.Unlock()
		m, err := sub.NextMsgWithContext(ctx)
		cancel()
		// A message on a fast reconnect can beat the status goroutine.
		if err == nil && c.nc.Stats().Reconnects != c.reconnects {
			err = net.ErrClosed
		}
		// A subscription reports a dropped message only once. Never let a
		// retry read past that gap, or continue writing on a broken stream.
		if err != nil && !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, context.Canceled) {
			_ = c.Close()
		}
		c.mu.Lock()
		c.wake = nil
		if err != nil {
			continue // recheck closure or a changed deadline
		}
		if len(m.Data) == 0 {
			c.eof = true
		} else {
			c.buf = m.Data
		}
	}
	n := copy(p, c.buf)
	c.buf = c.buf[n:]
	return n, nil
}

func (c *conn) Write(p []byte) (int, error) {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	n := 0
	for {
		c.mu.Lock()
		closed, deadline := c.closed, c.writeDeadline
		c.mu.Unlock()
		if closed || !c.nc.IsConnected() || c.nc.Stats().Reconnects != c.reconnects {
			return n, net.ErrClosed
		}
		if !deadline.IsZero() && !time.Now().Before(deadline) {
			return n, os.ErrDeadlineExceeded
		}
		if len(p) == 0 {
			break
		}
		k := min(len(p), chunk)
		if err := c.nc.Publish(c.out, p[:k]); err != nil {
			return n, err
		}
		n += k
		p = p[k:]
	}
	return n, nil
}

// Close ends this direction (the other end reads EOF) and stops hearing.
func (c *conn) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	if c.wake != nil {
		c.wake()
	}
	c.mu.Unlock()
	c.nc.RemoveStatusListener(c.status)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	_ = c.nc.Publish(c.out, nil)
	return c.in.Unsubscribe()
}

func (c *conn) LocalAddr() net.Addr  { return addr(c.out) }
func (c *conn) RemoteAddr() net.Addr { return addr(c.in.Subject) }

// A publish queues one chunk; the next one checks the current deadline.
func (c *conn) SetDeadline(t time.Time) error {
	if err := c.SetWriteDeadline(t); err != nil {
		return err
	}
	return c.SetReadDeadline(t)
}
func (c *conn) SetReadDeadline(t time.Time) error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return net.ErrClosed
	}
	c.deadline = t
	if c.wake != nil {
		c.wake()
	}
	c.mu.Unlock()
	return nil
}
func (c *conn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return net.ErrClosed
	}
	c.writeDeadline = t
	return nil
}

// Dial opens a stream to host, its first bytes sent with the open: the host
// reads them first. What else is written goes once the host has the stream.
func Dial(ctx context.Context, nc *nats.Conn, host string, first []byte) (net.Conn, error) {
	if len(first) > 0 && first[0] == '/' {
		return nil, errors.New("a stream's first bytes are a TLS record") // "/" begins a name
	}
	return dial(ctx, nc, host, first)
}

// DialName opens a stream to host for what a device sent inside a TLS the
// gateway ended, asking for name: the host gets the name with the open.
func DialName(ctx context.Context, nc *nats.Conn, host, name string) (net.Conn, error) {
	if !ValidName(name) {
		return nil, errors.New("not a name")
	}
	return dial(ctx, nc, host, []byte("/"+name))
}

// NameOf is the name a stream was opened for by DialName, "" for any other
// connection.
func NameOf(c net.Conn) string {
	if t, ok := c.(*conn); ok {
		return t.name
	}
	return ""
}

func dial(ctx context.Context, nc *nats.Conn, host string, first []byte) (net.Conn, error) {
	s := nuid.Next()
	prefix := "tunnel." + host + "." + s
	in, err := nc.SubscribeSync(prefix + ".down")
	if err != nil {
		return nil, err
	}
	c := newConn(nc, prefix+".up", in, nil)
	res, err := nc.RequestWithContext(ctx, "tunnel."+host+".open", append([]byte(s), first...))
	if err == nil && string(res.Data) != "ok" {
		err = errors.New("host refused: " + string(res.Data))
	}
	if err != nil {
		_ = c.Close()
		return nil, err
	}
	return c, nil
}

// Listener is a host's end: each stream a gateway opens is a connection.
type Listener struct {
	nc    *nats.Conn
	host  string
	open  *nats.Subscription
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

// Listen takes the streams gateways open to host.
func Listen(nc *nats.Conn, host string) (*Listener, error) {
	l := &Listener{nc: nc, host: host, conns: make(chan net.Conn), done: make(chan struct{})}
	sub, err := nc.Subscribe("tunnel."+host+".open", l.opened)
	if err != nil {
		return nil, err
	}
	l.open = sub
	// Once the server has it an open comes; while the hub is away, the client
	// subscribes again as it reconnects.
	_ = nc.Flush()
	return l, nil
}

func (l *Listener) opened(m *nats.Msg) {
	if len(m.Data) < streamLen || !validStream(string(m.Data[:streamLen])) {
		_ = m.Respond([]byte("bad open"))
		return
	}
	prefix := "tunnel." + l.host + "." + string(m.Data[:streamLen])
	in, err := l.nc.SubscribeSync(prefix + ".up")
	if err != nil {
		_ = m.Respond([]byte("no stream"))
		return
	}
	first, name := m.Data[streamLen:], ""
	if len(first) > 0 && first[0] == '/' {
		if name, first = string(first[1:]), nil; !ValidName(name) {
			_ = in.Unsubscribe()
			_ = m.Respond([]byte("bad open"))
			return
		}
	}
	c := newConn(l.nc, prefix+".down", in, first)
	c.name = name
	if err := m.Respond([]byte("ok")); err != nil {
		_ = c.Close()
		return
	}
	select {
	case l.conns <- c:
	case <-l.done:
		_ = c.Close()
	}
}

func (l *Listener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *Listener) Close() error {
	l.once.Do(func() {
		close(l.done)
		_ = l.open.Unsubscribe()
	})
	return nil
}

func (l *Listener) Addr() net.Addr { return addr("tunnel." + l.host) }

// streamLen is a stream id's length: a NUID's.
const streamLen = 22

// validStream is a stream id as Dial makes them: a NUID, 22 of 0-9, A-Z, a-z.
func validStream(s string) bool {
	if len(s) != streamLen {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'A' || r > 'Z') && (r < 'a' || r > 'z') {
			return false
		}
	}
	return true
}
