package rooms

// A browser service worker can encrypt fetches, but never a WebSocket.
// Each page keeps one streaming response. Its ordered POSTs carry the
// stream's random capability, a batch number and one or more frames.
// Neither a ticket nor the stream's address goes in a URL.

import (
	"bytes"
	"crypto/rand"
	"crypto/subtle"
	"encoding/binary"
	"io"
	"net/http"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	streamOpen  = 0 // 1 and 2 are WebSocket text and binary, respectively.
	streamClose = 3
	streamPing  = 4
	maxBatch    = 8 << 20
	maxFrames   = 128
)

type stream struct {
	binding string // the shell's verified device, key and grant revision
	key     [16]byte
	in      chan []frame
	post    sync.Mutex
	next    uint32
}

// ServeStream is for authenticated device requests admitted by the shell.
// The response reader and the WebSocket reader call the same client code.
func (m *Manager) ServeStream(w http.ResponseWriter, r *http.Request, app, origin, binding string, current func() bool) {
	if app == "" || origin == "" || binding == "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	switch {
	case r.Method == http.MethodPost && r.Header.Get("Content-Type") == "application/octet-stream":
		m.post(w, r, app, origin, binding, current)
	case r.Method == http.MethodGet && r.Header.Get("Accept") == "application/octet-stream":
		s := &stream{binding: binding, in: make(chan []frame)}
		_, _ = rand.Read(s.key[:])
		c := m.admit(w, app, origin, current, s)
		if c == nil {
			return
		}
		defer c.unregister()
		defer c.left()
		defer c.end(CloseNormal, "")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		c.pipe(w, r)
	default:
		http.NotFound(w, r)
	}
}

func (m *Manager) findStream(app, origin, binding string, key [16]byte, current func() bool) *client {
	m.mu.Lock()
	defer m.mu.Unlock()
	for c := range m.clients {
		if c.stream != nil && c.app == app && c.origin == origin && c.stream.binding == binding &&
			subtle.ConstantTimeCompare(c.stream.key[:], key[:]) == 1 && !m.closed &&
			m.apps[app] == c.group && (current == nil || current()) {
			return c
		}
	}
	return nil
}

func (m *Manager) post(w http.ResponseWriter, r *http.Request, app, origin, binding string, current func() bool) {
	var head [20]byte
	if _, err := io.ReadFull(r.Body, head[:]); err != nil {
		http.Error(w, "missing stream", http.StatusBadRequest)
		return
	}
	c := m.findStream(app, origin, binding, [16]byte(head[:16]), current)
	if c == nil {
		http.NotFound(w, r)
		return
	}
	s := c.stream
	if !s.post.TryLock() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	defer s.post.Unlock()
	if s.next != binary.BigEndian.Uint32(head[16:]) || s.next == ^uint32(0) {
		w.WriteHeader(http.StatusConflict)
		return
	}
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBatch))
	if err != nil {
		http.Error(w, "invalid room batch", http.StatusBadRequest)
		return
	}
	batch := parseBatch(b)
	if batch == nil {
		http.Error(w, "invalid room frames", http.StatusBadRequest)
		return
	}
	select {
	case <-r.Context().Done():
	case <-c.done:
		http.NotFound(w, r)
	case s.in <- batch:
		s.next++
		w.WriteHeader(http.StatusNoContent)
	}
}

// Every frame is a kind byte, a big-endian uint32 size and exactly that
// many bytes. Validate the whole batch before accepting its first event.
func parseBatch(b []byte) []frame {
	var frames []frame
	for len(b) != 0 {
		if len(b) < 5 || len(frames) == maxFrames {
			return nil
		}
		typ, n := websocket.MessageType(b[0]), binary.BigEndian.Uint32(b[1:])
		valid := typ == websocket.MessageText || typ == websocket.MessageBinary || typ == streamPing && n == 0
		if !valid || n > maxFrame || int(n) > len(b)-5 {
			return nil
		}
		body := b[5 : 5+n]
		if typ == websocket.MessageBinary {
			// Fanout can outlive the request. Keep only the bytes charged to its budget.
			body = bytes.Clone(body)
		}
		frames = append(frames, frame{typ: typ, b: body})
		b = b[5+n:]
	}
	return frames
}

func sendFrame(w http.ResponseWriter, typ byte, b []byte) error {
	h := [5]byte{typ}
	if len(b) > maxFrame {
		return io.ErrShortBuffer
	}
	binary.BigEndian.PutUint32(h[1:], uint32(len(b))) //nolint:gosec // G115: bounded by maxFrame above
	// Binary frames a script reads, sent as octet-stream with nosniff: never a page.
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
	if _, err := w.Write(h[:]); err != nil {
		return err
	}
	if len(b) > 0 {
		// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	return http.NewResponseController(w).Flush()
}

// Only this goroutine writes to the response or handles inbound frames.
// A lost reader stops answering pings even if a proxy keeps the GET open.
func (c *client) pipe(w http.ResponseWriter, r *http.Request) {
	if sendFrame(w, streamOpen, c.stream.key[:]) != nil {
		return
	}
	ticker := time.NewTicker(keepAlive)
	defer ticker.Stop()
	missed := 0
	for {
		select {
		case <-r.Context().Done():
			return
		case <-c.done:
			return
		case <-ticker.C:
			if missed >= 2 || sendFrame(w, streamPing, nil) != nil {
				return
			}
			missed++
		case batch := <-c.stream.in:
			missed = 0
			for _, f := range batch {
				if f.typ == streamPing {
					continue
				}
				if code, reason := c.receive(f.typ, f.b); code != 0 {
					sendClose(w, code, []byte(reason))
					return
				}
			}
		case f := <-c.out:
			c.release(len(f.b))
			if f.close != 0 {
				sendClose(w, f.close, f.b)
				return
			}
			if f.typ != websocket.MessageText && f.typ != websocket.MessageBinary {
				return
			}
			if sendFrame(w, byte(f.typ), f.b) != nil {
				return
			}
		}
	}
}

func sendClose(w http.ResponseWriter, code websocket.StatusCode, reason []byte) {
	if code >= 1000 && code < 5000 {
		b := binary.BigEndian.AppendUint16(nil, uint16(code))
		_ = sendFrame(w, streamClose, append(b, reason...))
	}
}
