package rooms

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func streamRecord(t *testing.T, typ byte, body []byte) []byte {
	t.Helper()
	w := httptest.NewRecorder()
	if err := sendFrame(w, typ, body); err != nil {
		t.Fatal(err)
	}
	return w.Body.Bytes()
}

func readRecord(t *testing.T, r io.Reader) (byte, []byte) {
	t.Helper()
	var header [5]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		t.Fatal(err)
	}
	body := make([]byte, binary.BigEndian.Uint32(header[1:]))
	if _, err := io.ReadFull(r, body); err != nil {
		t.Fatal(err)
	}
	return header[0], body
}

// The signed channel supplies an immutable page, app, and device binding.
// A captured batch cannot be used by another device or after replacement.
func TestStreamScope(t *testing.T) {
	m, wsURL := serve(t)
	screen := dial(t, wsURL)
	open := opened(t, screen, nil)
	id := screen.send(TypeJoin, map[string]string{"room": open.Room, "owner": open.Owner})
	if e, _ := screen.next(TypeWelcome); e.InReplyTo != id {
		t.Fatal("owner not joined")
	}

	const device = "one"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.ServeStream(w, r, "games", origin, device, nil)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	get, err := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	get.Header.Set("Accept", "application/octet-stream")
	resp, err := srv.Client().Do(get)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	kind, key := readRecord(t, resp.Body)
	if resp.StatusCode != 200 || kind != streamOpen || len(key) != 16 || resp.Header.Get("X-Content-Type-Options") != "nosniff" {
		t.Fatal("no stream")
	}
	post := func(key []byte, n uint32, body []byte, app, page, binding string, current bool, want int) {
		t.Helper()
		b := binary.BigEndian.AppendUint32(bytes.Clone(key), n)
		req := httptest.NewRequestWithContext(ctx, "POST", "/", bytes.NewReader(append(b, body...)))
		req.Header.Set("Content-Type", "application/octet-stream")
		w := httptest.NewRecorder()
		m.ServeStream(w, req, app, page, binding, func() bool { return current })
		if w.Code != want {
			t.Fatalf("post %d: got %d, want %d", n, w.Code, want)
		}
	}
	payload, _ := json.Marshal(map[string]string{"room": open.Room, "invite": open.Invite})
	event, _ := json.Marshal(wire{SpecVersion: "1.0", ID: "j", Source: "/test", Type: TypeJoin, Data: payload})
	join := streamRecord(t, 1, event)
	post(key, 0, join, "other", origin, device, true, 404)
	post(key, 0, join, "games", origin, "two", true, 404)
	post(key, 0, join, "games", "https://elsewhere.test", device, true, 404)
	post(key, 0, join, "games", origin, device, false, 404)
	post(make([]byte, 16), 0, join, "games", origin, device, true, 404)
	post(key, 1, join, "games", origin, device, true, 409)
	post(key, 0, append(bytes.Clone(join), 0), "games", origin, device, true, 400)
	post(key, 0, join, "games", origin, device, true, 204)
	post(key, 0, join, "games", origin, device, true, 409)
	kind, body := readRecord(t, resp.Body)
	var welcome wire
	if kind != 1 || json.Unmarshal(body, &welcome) != nil || welcome.Type != TypeWelcome || welcome.InReplyTo != "j" {
		t.Fatal("expected one successful join")
	}
	batch := streamRecord(t, streamPing, nil)
	for i := byte(1); i <= 2; i++ {
		batch = append(batch, streamRecord(t, 2, []byte{3, 255, 0, i})...)
	}
	post(key, 1, batch, "games", origin, device, true, 204)
	for i := byte(1); i <= 2; i++ {
		for {
			typ, b := screen.msg()
			if typ == websocket.MessageBinary {
				if !bytes.Equal(b, []byte{3, 2, 0, i}) {
					t.Fatalf("out of order: %v", b)
				}
				break
			}
		}
	}
	// The socket beside it answers its close, as a page does. Forget waits for that.
	go func() {
		for {
			if _, _, err := screen.ws.Read(ctx); err != nil {
				return
			}
		}
	}()
	m.Forget("games")
	if _, err := io.Copy(io.Discard, resp.Body); err != nil {
		t.Fatal(err)
	}
	post(key, 2, join, "games", origin, device, true, 404)
}

func TestStreamMalformed(t *testing.T) {
	for _, b := range [][]byte{
		nil, {1}, {1, 0, 0, 0, 1}, {0, 0, 0, 0, 0}, {3, 0, 0, 0, 0}, {4, 0, 0, 0, 1, 1},
		{2, 255, 255, 255, 255}, bytes.Repeat([]byte{4, 0, 0, 0, 0}, maxFrames+1),
	} {
		if parseBatch(b) != nil {
			t.Errorf("accepted malformed batch of length %d", len(b))
		}
	}
	m := New(nil)
	defer m.Close()
	for _, req := range []*http.Request{
		httptest.NewRequestWithContext(t.Context(), "GET", "/", nil),
		httptest.NewRequestWithContext(t.Context(), "HEAD", "/", nil),
		httptest.NewRequestWithContext(t.Context(), "POST", "/", strings.NewReader("unframed")),
		httptest.NewRequestWithContext(t.Context(), "POST", "/?key=x", nil),
	} {
		w := httptest.NewRecorder()
		m.ServeStream(w, req, "games", origin, "device", nil)
		if w.Code != 404 {
			t.Fatalf("unexpected request: %d", w.Code)
		}
	}
}

func FuzzStreamBatch(f *testing.F) {
	f.Add([]byte{4, 0, 0, 0, 0, 1, 0, 0, 0, 2, '{', '}', 2, 0, 0, 0, 3, 1, 2, 3})
	f.Add([]byte{2, 255, 255, 255, 255})
	f.Fuzz(func(t *testing.T, input []byte) {
		frames := parseBatch(input)
		if frames == nil {
			return
		}
		if len(frames) == 0 || len(frames) > maxFrames {
			t.Fatal("invalid batch size")
		}
		var encoded []byte
		for _, frame := range frames {
			kind := input[len(encoded)]
			if frame.typ != websocket.MessageType(kind) {
				t.Fatal("unexpected frame type")
			}
			encoded = append(encoded, streamRecord(t, kind, frame.b)...)
		}
		if !bytes.Equal(encoded, input) {
			t.Fatal("ambiguous framing")
		}
	})
}
