package shell

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/matapao/webapps-shell/internal/rooms"
)

// roomsAt opens a page's rooms socket at url, its Origin origin, through
// client; status is the answer when it isn't one.
func roomsAt(t *testing.T, client *http.Client, url, origin string) (*websocket.Conn, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	ws, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{rooms.Protocol},
		HTTPHeader: http.Header{"Origin": {origin}}})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		if res == nil {
			t.Fatalf("%s: %v", url, err)
		}
		return nil, res.StatusCode
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	return ws, 101
}

// heard is what the tests read of the rooms' answers.
type heard struct {
	Room, Owner, Code, QR string
	Rooms                 []struct{ Room string }
}

// say sends an event, as a page does, and reads to the first answer of typ.
func say(t *testing.T, ws *websocket.Conn, typ string, data any, want string) heard {
	t.Helper()
	e, _ := json.Marshal(map[string]any{"specversion": "1.0", "type": typ, "source": "/test", "id": "1", "data": data})
	if err := ws.Write(t.Context(), websocket.MessageText, e); err != nil {
		t.Fatal(err)
	}
	return hear(t, ws, want)
}

func hear(t *testing.T, ws *websocket.Conn, want string) heard {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		_, b, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("waiting for %s: %v", want, err)
		}
		var e struct {
			Type string
			Data json.RawMessage
		}
		_ = json.Unmarshal(b, &e)
		if e.Type == want {
			var d heard
			_ = json.Unmarshal(e.Data, &d)
			return d
		}
		if e.Type == rooms.TypeError {
			t.Fatalf("waiting for %s: %s", want, e.Data)
		}
	}
}

// An app's pages meet in its rooms however they reach the shell: here on
// its own origin, on an approved device, on its public name; and no other
// origin's page, or another app's, gets in.
func TestRooms(t *testing.T) {
	r := newRemote(t)
	_, port, _ := net.SplitHostPort(strings.TrimPrefix(r.base, "http://"))
	local := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", "127.0.0.1:"+port)
	}}}
	t.Cleanup(local.CloseIdleConnections)
	demo := "http://demo.localhost:" + port

	// Here: the app's own page alone.
	if _, st := roomsAt(t, local, "ws://demo.localhost:"+port+"/.webapps/rooms", "http://other.localhost:"+port); st != 403 {
		t.Fatalf("another app's page: %d", st)
	}
	if _, st := roomsAt(t, local, "ws://127.0.0.1:"+port+"/.webapps/rooms", "http://127.0.0.1:"+port); st != 404 {
		t.Fatalf("the shell's own page: %d", st)
	}
	screen, _ := roomsAt(t, local, "ws://demo.localhost:"+port+"/.webapps/rooms", demo)
	opened := say(t, screen, rooms.TypeOpen, map[string]any{"code": true}, rooms.TypeOpened)
	say(t, screen, rooms.TypeJoin, map[string]any{"room": opened.Room, "owner": opened.Owner, "observer": true}, rooms.TypeWelcome)
	if qr := say(t, screen, rooms.TypeQR, map[string]string{"text": demo + "/apps/demo/#webapps.room=x"}, rooms.TypeQRCode); !strings.HasPrefix(qr.QR, "data:image/png;base64,") {
		t.Fatalf("qr: %v", qr)
	}

	// A device: once approved, from the app's page on it alone.
	if res, _ := r.do("PUT", "/shell/remote/apps/demo", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("on: %d", res.StatusCode)
	}
	device := *r.device
	device.Timeout = 0 // the socket's context ends it
	wss := "wss://" + remoteName + roomsPath
	if _, st := roomsAt(t, &device, wss, "https://"+remoteName); st != 401 {
		t.Fatalf("no device: %d", st)
	}
	code, _ := r.code()
	if st := r.pair(code); st != 303 {
		t.Fatalf("pair: %d", st)
	}
	r.s.remote.mu.Lock()
	var id string
	for d := range r.s.remote.devices {
		id = d
	}
	r.s.remote.mu.Unlock()
	if res, _ := r.do("POST", "/shell/remote/devices/"+id+"/approve", `{"code":"`+r.s.remote.confirmCode(id)+`"}`, nil); res.StatusCode != 204 {
		t.Fatalf("approve: %d", res.StatusCode)
	}
	for _, o := range []string{"https://evil.example", "", "https://" + pubName} {
		if _, st := roomsAt(t, &device, wss, o); st != 403 {
			t.Fatalf("a device's socket from %q: %d", o, st)
		}
	}
	pad, _ := roomsAt(t, &device, wss, "https://"+remoteName)
	say(t, pad, rooms.TypeJoin, map[string]any{"code": opened.Code, "role": "pad"}, rooms.TypeWelcome)
	hear(t, screen, rooms.TypeMembers)
	if err := pad.Write(t.Context(), websocket.MessageBinary, []byte{0, 255, 7}); err != nil {
		t.Fatal(err)
	}
	// Its QR codes are of its own name's links.
	if qr := say(t, pad, rooms.TypeQR, map[string]string{"text": "https://" + remoteName + "/apps/demo/"}, rooms.TypeQRCode); qr.QR == "" {
		t.Fatalf("its qr: %v", qr)
	}

	// The public app: its page on its public name, and nothing else.
	pubWS := "wss://" + pubName + roomsPath
	for _, o := range []string{"https://evil.example", "", "https://" + homeName} {
		if _, st := roomsAt(t, &device, pubWS, o); st != 403 {
			t.Fatalf("a public socket from %q: %d", o, st)
		}
	}
	if _, st := roomsAt(t, &device, "wss://"+homeName+roomsPath, "https://"+homeName); st != 404 {
		t.Fatalf("the home's socket: %d", st)
	}
	visitor, _ := roomsAt(t, &device, pubWS, "https://"+pubName)
	o := say(t, visitor, rooms.TypeOpen, map[string]any{"listed": true}, rooms.TypeOpened)
	// The other app's rooms are its own: the demo's code opens nothing here.
	say(t, visitor, rooms.TypeJoin, map[string]any{"code": opened.Code}, rooms.TypeError)
	got := say(t, visitor, rooms.TypeList, nil, rooms.TypeRooms)
	if len(got.Rooms) != 1 || got.Rooms[0].Room != o.Room {
		t.Fatalf("its list: %v", got)
	}
}
