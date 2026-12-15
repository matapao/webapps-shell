package shell

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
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

// client checks the rooms' client is served at url.
func client(t *testing.T, c *http.Client, url string) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), "GET", url, nil)
	res, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	if res.StatusCode != 200 || !strings.Contains(string(b), "export async function connect") ||
		!strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") {
		t.Fatalf("%s: %d %s", url, res.StatusCode, res.Header.Get("Content-Type"))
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
	demo := r.s.appOrigin("demo")
	socket := "ws://" + strings.TrimPrefix(demo, "http://") + roomsPath

	// Here: the app's own page alone.
	if _, st := roomsAt(t, local, socket, r.s.appOrigin("other")); st != 403 {
		t.Fatalf("another app's page: %d", st)
	}
	if _, st := roomsAt(t, local, "ws://127.0.0.1:"+port+"/.webapps/rooms", "http://127.0.0.1:"+port); st != 404 {
		t.Fatalf("the shell's own page: %d", st)
	}
	client(t, local, demo+roomsModule)
	screen, _ := roomsAt(t, local, socket, demo)
	opened := say(t, screen, rooms.TypeOpen, map[string]any{"code": true}, rooms.TypeOpened)
	say(t, screen, rooms.TypeJoin, map[string]any{"room": opened.Room, "owner": opened.Owner, "observer": true}, rooms.TypeWelcome)
	if qr := say(t, screen, rooms.TypeQR, map[string]string{"text": demo + "/apps/demo/#webapps.room=x"}, rooms.TypeQRCode); !strings.HasPrefix(qr.QR, "data:image/png;base64,") {
		t.Fatalf("qr: %v", qr)
	}

	// A device: once approved, from the app's page on it alone.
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
	pairedID := r.approve()
	if r.open("demo") != remoteName {
		t.Fatal("opening demo")
	}
	for _, o := range []string{"https://evil.example", "", "https://" + pubName} {
		if _, st := roomsAt(t, &device, wss, o); st != 403 {
			t.Fatalf("a device's socket from %q: %d", o, st)
		}
	}
	client(t, &device, "https://"+remoteName+roomsModule)
	pad, _ := roomsAt(t, &device, wss, "https://"+remoteName)
	say(t, pad, rooms.TypeJoin, map[string]any{"code": opened.Code, "role": "pad"}, rooms.TypeWelcome)
	hear(t, screen, rooms.TypeMembers)
	if err := pad.Write(t.Context(), websocket.MessageBinary, []byte{0, 255, 0, 7}); err != nil {
		t.Fatal(err)
	}
	// Its QR codes are of its own name's links.
	if qr := say(t, pad, rooms.TypeQR, map[string]string{"text": "https://" + remoteName + "/apps/demo/"}, rooms.TypeQRCode); qr.QR == "" {
		t.Fatalf("its qr: %v", qr)
	}

	if res, _ := r.do("PUT", "/shell/remote/devices/"+pairedID, `{"revision":2,"apps":["other"]}`, nil); res.StatusCode != 204 {
		t.Fatalf("scope: %d", res.StatusCode)
	}
	requireRoomClosed(t, pad)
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
	client(t, &device, "https://"+pubName+roomsModule)
	if st, _, _ := r.fetch("GET", homeName, roomsModule); st != 404 {
		t.Fatalf("the home's client: %d", st)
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

func TestRoomsRejectChangedApp(t *testing.T) {
	e := newShell(t)
	if res, _ := e.do("PUT", "/shell/apps/demo/lock", `{"locked":true}`, nil); res.StatusCode != 200 {
		t.Fatalf("lock: %d", res.StatusCode)
	}
	e.touch("demo", "index.html", "changed")
	origin := e.s.appOrigin("demo")
	headers := map[string]string{"Host": strings.TrimPrefix(origin, "http://"), "Origin": origin}
	if res, _ := e.do("GET", roomsPath, "", headers); res.StatusCode != http.StatusConflict {
		t.Fatalf("changed app reached the socket handshake: %d", res.StatusCode)
	}
}

// An app's sandboxed folders are served as content it doesn't trust: their
// own opaque origin, framed by the app's pages alone, their files readable
// from it; the app's other files as they were.
func TestSandboxed(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"host","name":"Host","sandboxed":["game"]}`)
	dir := filepath.Join(e.data, "apps", "host", "game")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{filepath.Join(dir, "a.js"), filepath.Join(e.data, "apps", "host", "b.js")} {
		if err := os.WriteFile(f, []byte("<p>x</p>"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	host := map[string]string{"Host": strings.TrimPrefix(e.s.appOrigin("host"), "http://")}
	res, _ := e.do("GET", "/apps/host/game/a.js", "", host)
	if res.StatusCode != 200 || res.Header.Get("Content-Security-Policy") != "sandbox allow-scripts allow-pointer-lock; frame-ancestors 'self'" ||
		res.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("sandboxed: %d %v", res.StatusCode, res.Header)
	}
	if res, _ := e.do("GET", "/apps/host/b.js", "", host); res.StatusCode != 200 || res.Header.Get("Access-Control-Allow-Origin") != "" ||
		strings.Contains(res.Header.Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("its own page: %d %v", res.StatusCode, res.Header)
	}
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "app.json"), []byte(`{"id":"bad","sandboxed":["../x"]}`), 0o600)
	if _, err := installFolder(e.data, src, nil); err == nil {
		t.Fatal("a sandboxed folder outside the app")
	}
}

func requireRoomClosed(t *testing.T, ws *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for {
		if _, _, err := ws.Read(ctx); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("socket still connected")
			}
			return
		}
	}
}

func TestExpiredDeviceLeavesRoomsAndViews(t *testing.T) {
	r := newRemote(t)
	code, _ := r.code()
	if r.pair(code) != 303 {
		t.Fatal("pair")
	}
	id := r.approve()
	if r.open("demo") != remoteName {
		t.Fatal("open")
	}
	if st, _, _ := r.home("POST", "/shell/views", `{"view":"app=demo","name":"Mine"}`, r.seat()); st != 200 {
		t.Fatal("save view")
	}
	device := *r.device
	device.Timeout = 0
	ws, st := roomsAt(t, &device, "wss://"+remoteName+roomsPath, "https://"+remoteName)
	if st != 101 {
		t.Fatalf("open socket: %d", st)
	}
	say(t, ws, rooms.TypeTime, nil, rooms.TypeTime)
	rm := r.s.remote
	rm.mu.Lock()
	rm.devices[id].Added = time.Now().Add(-2 * deviceLife)
	err := rm.saveLocked()
	rm.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	requireRoomClosed(t, ws)
	if views, err := r.s.viewsLocked(); err != nil || len(views) != 0 {
		t.Fatal("kept expired views")
	}
}

func TestDeviceSocketShutdown(t *testing.T) {
	for _, action := range []string{"forget", "disconnect", "narrow", "replace"} {
		t.Run(action, func(t *testing.T) {
			r := newRemote(t)
			res, b := r.do("POST", "/shell/remote/code", `{"apps":["demo","other"],"edit":true}`, nil)
			var code struct{ Code string }
			if res.StatusCode != 200 || json.Unmarshal([]byte(b), &code) != nil || r.pair(code.Code) != 303 {
				t.Fatal("pair")
			}
			id := r.approve()
			seat := r.seat()
			if r.open("demo") != remoteName {
				t.Fatal("open")
			}
			device := *r.device
			device.Timeout = 0
			ws, st := roomsAt(t, &device, "wss://"+remoteName+roomsPath, "https://"+remoteName)
			if st != 101 {
				t.Fatalf("open socket: %d", st)
			}
			say(t, ws, rooms.TypeTime, nil, rooms.TypeTime)
			if action == "replace" {
				replaceFromFile(t, r.shellEnv, "demo")
			} else {
				method, path, body := "DELETE", "/shell/remote/devices/"+id, `{"revision":2}`
				switch action {
				case "disconnect":
					method, path, body = "PUT", "/shell/remote", `{"on":false}`
				case "narrow":
					method, body = "PUT", `{"revision":2,"apps":["other"],"edit":true}`
				}
				if res, _ := r.do(method, path, body, nil); res.StatusCode != 204 {
					t.Fatalf("revoke: %d", res.StatusCode)
				}
			}
			requireRoomClosed(t, ws)
			if action == "narrow" || action == "replace" {
				if got := r.seatApps(); len(got) != 1 || got[0] != "other" || r.open("demo") != "" {
					t.Fatalf("device retained demo or lost other: %v", got)
				}
				for app, want := range map[string]int{"demo": 404, "other": 200} {
					if st, _, _ := r.home("GET", "/shell/apps/"+app+"/revisions", "", seat); st != want {
						t.Fatalf("editing %s: got %d, want %d", app, st, want)
					}
				}
			}
		})
	}
}

func TestPublicRoomRelayShutdown(t *testing.T) {
	r := newRemote(t)
	visitor := *r.device
	visitor.Timeout = 0
	ws, st := roomsAt(t, &visitor, "wss://"+pubName+roomsPath, "https://"+pubName)
	if st != http.StatusSwitchingProtocols {
		t.Fatalf("room handshake: %d", st)
	}
	say(t, ws, rooms.TypeTime, nil, rooms.TypeTime)
	if res, _ := r.do("PUT", "/shell/remote", `{"on":false}`, nil); res.StatusCode != 204 {
		t.Fatalf("relay off: %d", res.StatusCode)
	}
	requireRoomClosed(t, ws)
}
