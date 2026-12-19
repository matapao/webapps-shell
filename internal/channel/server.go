package channel

import (
	"crypto/cipher"
	"crypto/ecdsa"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"net/http"
	"sync"
	"time"
)

const (
	maxPending = 512
	maxActive  = 128
	maxBytes   = 128 << 20
	lifetime   = 45 * time.Second
	overhead   = 1 + sha256.Size + pointSize + sigSize + tagSize
)

type pending struct {
	*exchange
	until time.Time
	timer *time.Timer
}

// Server holds single-use, short-lived challenges. Its zero value is ready
// to use. An instance must be shared by both POSTs, and never copied.
type Server struct {
	mu       sync.Mutex
	waiting  map[digest]*pending
	active   int
	buffered int64
}

func (s *Server) remember(id digest, x *exchange) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.waiting == nil {
		s.waiting = make(map[digest]*pending)
	}
	if len(s.waiting) >= maxPending || s.waiting[id] != nil {
		return false
	}
	p := &pending{exchange: x, until: time.Now().Add(lifetime)}
	p.timer = time.AfterFunc(lifetime, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.waiting[id] == p {
			delete(s.waiting, id)
		}
	})
	s.waiting[id] = p
	return true
}

// Consume before authentication. No two requests can use the same reply
// nonce, even if an observer races two copies of a valid request.
func (s *Server) take(id, bound digest) *exchange {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.waiting[id]
	if p == nil || p.binding != bound {
		return nil
	}
	delete(s.waiting, id)
	p.timer.Stop()
	if !time.Now().Before(p.until) {
		return nil
	}
	return p.exchange
}

// Serve handles one leg of an exchange. The caller checks the endpoint,
// exact allowed Origin and CORS. Returning an error from handle aborts the
// stream without a final record. Finish all calls to send before returning.
func (s *Server) Serve(w http.ResponseWriter, r *http.Request, key *ecdsa.PrivateKey,
	handle func(device, data []byte, send func([]byte) error) error) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	reject := func() { w.WriteHeader(http.StatusBadRequest) }
	n := r.ContentLength
	origin := r.Header.Get("Origin")
	if r.Method != http.MethodPost || r.Host == "" || origin == "" || origin == "null" || len(r.Header.Values("Origin")) != 1 ||
		r.Header.Get("Content-Type") != "application/octet-stream" || len(r.Header.Values("Content-Type")) != 1 ||
		len(r.Header.Values("Authorization"))+len(r.Header.Values("Cookie"))+len(r.Header.Values("Content-Encoding")) != 0 ||
		r.URL.RawQuery != "" || r.URL.ForceQuery || n != 1+pointSize && (n < overhead || n > overhead+maxRequest) {
		reject()
		return
	}
	s.mu.Lock()
	if s.active >= maxActive || s.buffered+n > maxBytes {
		s.mu.Unlock()
		reject()
		return
	}
	s.active++
	s.buffered += n
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		s.active--
		s.buffered -= n
		s.mu.Unlock()
	}()
	bound, err := binding(key, r.Host, r.URL.EscapedPath(), origin)
	if err != nil {
		reject()
		return
	}
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(time.Now().Add(lifetime))
	body := make([]byte, n)
	_, err = io.ReadFull(r.Body, body)
	_ = rc.SetReadDeadline(time.Time{})
	if err != nil || r.Context().Err() != nil {
		reject()
		return
	}
	if n == 1+pointSize && body[0] == 1 {
		id, x, answer, err := newExchange(key, bound, body[1:])
		if err != nil || !s.remember(id, x) {
			reject()
			return
		}
		// The only clear response is a fresh public point and signature.
		// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
		if _, err := w.Write(answer); err != nil { //nolint:gosec // G705: fixed binary handshake, nosniff, no reflected input
			s.take(id, bound)
		}
		return
	}
	if n < overhead || body[0] != 2 {
		reject()
		return
	}
	id := digest(body[1:])
	x := s.take(id, bound)
	if x == nil {
		reject()
		return
	}
	device, data, ok := x.open(id, body[1+sha256.Size:])
	if !ok {
		reject()
		return
	}
	out := reply{w: w, key: x.reply}
	out.finish(handle(device, data, out.send))
}

type reply struct {
	mu     sync.Mutex
	w      http.ResponseWriter
	key    cipher.AEAD
	count  uint32
	total  int
	closed bool
}

func (r *reply) send(data []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for len(data) > 0 {
		n := min(len(data), recordSize)
		if err := r.record(data[:n]); err != nil {
			return err
		}
		data = data[n:]
	}
	return nil
}

func (r *reply) finish(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if err == nil && !r.closed {
		_ = r.record(nil)
	}
	r.closed = true
}

func (r *reply) record(data []byte) error {
	n := len(data)
	if n > recordSize {
		r.closed = true
		return io.ErrShortBuffer
	}
	if r.closed || r.count >= maxRecords || r.total+n > maxReply {
		r.closed = true
		return io.ErrClosedPipe
	}
	r.total += n
	var header [4]byte
	binary.BigEndian.PutUint32(header[:], uint32(n))
	buf := make([]byte, 4, 4+n+tagSize)
	copy(buf, header[:])
	buf = r.key.Seal(buf, nonce(r.count), data, header[:])
	r.count++
	written, err := r.w.Write(buf)
	if err == nil && written != len(buf) {
		err = io.ErrShortWrite
	}
	if err == nil {
		err = http.NewResponseController(r.w).Flush()
	}
	r.closed = err != nil
	return err
}
