package rooms

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"time"

	"github.com/cloudevents/sdk-go/v2/event"
	"github.com/coder/websocket"

	"github.com/matapao/indre/group"
	"github.com/matapao/indre/port"
)

// frame is a message to send: text, binary, or the socket's close.
type frame struct {
	typ   websocket.MessageType
	b     []byte
	close websocket.StatusCode
}

type client struct {
	m        *Manager
	app      string
	origin   string
	source   string
	ws       *websocket.Conn
	stream   *stream
	out      port.Queue[frame]
	done     chan struct{}
	gone     sync.Once
	group    *appRooms
	traffic  traffic
	stopping bool // guarded by flowMu

	// The manager's lock guards these.
	room    *room
	me      *member
	wrong   int
	refresh bool // send a fresh membership snapshot when shared capacity returns
}

// traffic counts both directions, including each copy in a broadcast. A
// separate limit on queued bytes prevents a slow reader retaining a burst.
type traffic struct {
	since                time.Time
	count, bytes, queued int
}

func (t *traffic) fits(now time.Time, count, n, queued int, limit group.Limit) bool {
	if now.Sub(t.since) >= time.Second {
		t.since, t.count, t.bytes = now, 0, 0
	}
	return limit.Allows(t.count+count, t.bytes+n, t.queued+queued)
}

func (c *client) sharedFits(now time.Time, count, n, queued int) bool {
	return c.group.traffic.fits(now, count, n, queued, group.Application) && c.m.traffic.fits(now, count, n, queued, group.Host)
}

func (c *client) account(n, queued int) {
	for _, t := range []*traffic{&c.traffic, &c.group.traffic, &c.m.traffic} {
		t.count++
		t.bytes += n
		t.queued += queued
	}
}

func (c *client) charge(n, queued int) bool {
	now := time.Now()
	if !c.traffic.fits(now, 1, n, queued, group.Connection) || !c.sharedFits(now, 1, n, queued) {
		return false
	}
	c.account(n, queued)
	return true
}

func (c *client) accept(n int) bool {
	c.m.flowMu.Lock()
	defer c.m.flowMu.Unlock()
	return !c.stopping && c.charge(n, 0)
}

func (c *client) release(n int) {
	c.m.flowMu.Lock()
	defer c.m.flowMu.Unlock()
	c.releaseLocked(n)
}

func (c *client) releaseLocked(n int) {
	n = min(n, c.traffic.queued) // end may already have released the whole queue
	c.traffic.queued -= n
	c.group.traffic.queued -= n
	c.m.traffic.queued -= n
}

// fanout reserves shared capacity for all copies before delivering any.
// Only a reader hitting its own limit is slow. A full app or manager
// instead refuses the broadcast to its sender. All targets share an app.
func (m *Manager) fanout(targets []*client, f frame, droppable bool) bool {
	_, ok := m.enqueue(targets, f, droppable)
	return ok
}

// enqueue returns how many copies were queued and whether shared capacity sufficed.
func (m *Manager) enqueue(targets []*client, f frame, droppable bool) (int, bool) {
	m.flowMu.Lock()
	defer m.flowMu.Unlock()
	now, n := time.Now(), len(f.b)
	ready := targets[:0]
	for _, c := range targets {
		if c.stopping || droppable && len(c.out) > behind {
			continue
		}
		if len(c.out) == cap(c.out) || !c.traffic.fits(now, 1, n, n, group.Connection) {
			if !droppable {
				c.stopping = true
				go c.end(ClosePolicy, "room traffic limit")
			}
			continue
		}
		ready = append(ready, c)
	}
	total := n * len(ready)
	if len(ready) > 0 && !ready[0].sharedFits(now, len(ready), total, total) {
		return 0, false
	}
	// Each reader appears once. flowMu excludes other writers, so after
	// preflight only a reader freeing space can change a queue.
	for i, c := range ready {
		if err := c.out.Offer(f, false); err != nil {
			return i, false
		}
		c.account(n, n)
		if f.close != 0 {
			c.stopping = true
		}
	}
	return len(ready), true
}

func (c *client) send(f frame) bool {
	n, ok := c.m.enqueue([]*client{c}, f, false)
	if !ok {
		go c.end(ClosePolicy, "room traffic limit")
	}
	return n != 0
}

func eventFrame(e event.Event) frame {
	b, _ := json.Marshal(e)
	return frame{typ: websocket.MessageText, b: b}
}

func (c *client) sendEvent(e event.Event) bool {
	return c.send(eventFrame(e))
}

// closeAfter closes the socket once what is queued before it is sent.
func (c *client) closeAfter(code websocket.StatusCode, reason string) {
	c.send(frame{close: code, b: []byte(reason)})
}

// end closes the socket, saying why.
func (c *client) end(code websocket.StatusCode, reason string) {
	c.gone.Do(func() {
		c.m.flowMu.Lock()
		c.stopping = true
		c.releaseLocked(c.traffic.queued)
		close(c.done)
		c.m.flowMu.Unlock()
		if c.ws != nil {
			_ = c.ws.Close(code, reason)
		}
	})
}

func (c *client) writer(ctx context.Context) {
	t := time.NewTicker(keepAlive)
	defer t.Stop()
	for {
		var err error
		select {
		case f := <-c.out:
			c.release(len(f.b))
			if f.close != 0 {
				c.end(f.close, string(f.b))
				return
			}
			ctx, cancel := context.WithTimeout(ctx, writeWait)
			err = c.ws.Write(ctx, f.typ, f.b)
			cancel()
		case <-t.C:
			ctx, cancel := context.WithTimeout(ctx, writeWait)
			err = c.ws.Ping(ctx)
			cancel()
		case <-c.done:
			return
		}
		if err != nil {
			c.end(websocket.StatusGoingAway, "")
			return
		}
	}
}

// reader handles the page's messages until the socket ends, and says how
// to close it.
func (c *client) reader(ctx context.Context) (websocket.StatusCode, string) {
	for {
		typ, msg, err := c.ws.Read(ctx)
		if err != nil {
			return CloseNormal, "" // what the peer did wrong, the library has answered
		}
		if code, reason := c.receive(typ, msg); code != 0 {
			return code, reason
		}
	}
}

// receive enforces the same protocol and budgets on both transports.
func (c *client) receive(typ websocket.MessageType, msg []byte) (websocket.StatusCode, string) {
	if typ == websocket.MessageText && len(msg) > maxText {
		return CloseTooBig, "text message too large"
	}
	if !c.accept(len(msg)) {
		return ClosePolicy, "room traffic limit"
	}
	if typ == websocket.MessageBinary {
		if err := c.binary(msg); err != nil {
			return ClosePolicy, err.Error()
		}
		return 0, ""
	}
	e, err := readEvent(msg)
	if errors.Is(err, errNotJSON) {
		return CloseData, err.Error()
	}
	if err != nil {
		c.sendEvent(c.answer(e, TypeError, map[string]string{"code": "invalid", "message": err.Error()}))
	} else {
		c.handle(e)
	}
	return 0, ""
}

func (c *client) answer(to event.Event, typ string, data any) event.Event {
	e := newEvent(c.source, typ, data)
	if to.ID() != "" {
		e.SetExtension(extReplyTo, to.ID())
	}
	return e
}

func (c *client) fail(to event.Event, code, message string) {
	c.sendEvent(c.answer(to, TypeError, map[string]string{"code": code, "message": message}))
}
