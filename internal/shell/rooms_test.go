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
func roomsAt(t *testing.T, client *http.Client, url string, origins ...string) (*websocket.Conn, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	h := http.Header{}
	for _, origin := range origins {
		h.Add("Origin", origin)
	}
	ws, res, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPClient: client, Subprotocols: []string{rooms.Protocol},
		HTTPHeader: h})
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
	Room, Owner, Code, QR, Invite, Ticket, Resume string
	Rooms                                         []struct{ Room string }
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
			Type      string
			InReplyTo string
			Data      json.RawMessage
		}
		_ = json.Unmarshal(b, &e)
		if e.Type == want {
			var d heard
			_ = json.Unmarshal(e.Data, &d)
			return d
		}
		if want == rooms.TypeError && e.InReplyTo != "" {
			t.Fatalf("expected refusal, got %s", e.Type)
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
	// The module, or the classic script for older browsers, which sets webappsRooms.
	want := "export async function connect"
	if strings.HasSuffix(url, roomsLegacy) {
		want = "webappsRooms"
	}
	if res.StatusCode != 200 || !strings.Contains(string(b), want) ||
		!strings.HasPrefix(res.Header.Get("Content-Type"), "text/javascript") {
		t.Fatalf("%s: %d %s", url, res.StatusCode, res.Header.Get("Content-Type"))
	}
}

func localRoomClient(t *testing.T, e *shellEnv) *http.Client {
	t.Helper()
	local := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", strings.TrimPrefix(e.base, "http://"))
	}}}
	t.Cleanup(local.CloseIdleConnections)
	return local
}

// An app's pages meet in its rooms however they reach the shell: here on
// its own origin, on an approved device, on its public name; and no other
// origin's page, or another app's, gets in.
func TestRooms(t *testing.T) {
	r := newRemote(t)
	local := localRoomClient(t, r.shellEnv)
	demo := r.s.appOrigin("demo")
	socket := "ws://" + strings.TrimPrefix(demo, "http://") + roomsPath

	// Here: the app's own page alone.
	if _, st := roomsAt(t, local, socket, r.s.appOrigin("other")); st != 403 {
		t.Fatalf("another app's page: %d", st)
	}
	if _, st := roomsAt(t, local, "ws"+strings.TrimPrefix(r.base, "http")+roomsPath, r.base); st != 404 {
		t.Fatalf("the shell's own page: %d", st)
	}
	client(t, local, demo+roomsModule)
	client(t, local, demo+roomsLegacy)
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
	client(t, &device, "https://"+remoteName+roomsLegacy)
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
	client(t, &device, "https://"+pubName+roomsLegacy)
	for _, p := range []string{roomsModule, roomsLegacy} {
		if st, _, _ := r.fetch("GET", homeName, p); st != 404 {
			t.Fatalf("the home's client %s: %d", p, st)
		}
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

func TestRoomAdmissionDuringReplacement(t *testing.T) {
	e := newShell(t)
	local := localRoomClient(t, e)
	open := func() (*websocket.Conn, int) {
		t.Helper()
		origin := e.s.appOrigin("demo")
		return roomsAt(t, local, "ws"+strings.TrimPrefix(origin, "http")+roomsPath, origin)
	}
	before, status := open()
	if status != http.StatusSwitchingProtocols {
		t.Fatalf("opening rooms: %d", status)
	}
	say(t, before, rooms.TypeOpen, map[string]bool{"listed": true}, rooms.TypeOpened)

	// Pause a replacement after publishing the host and before retiring rooms.
	lease := e.s.appAccess("demo")
	if !lease.TryLock() {
		t.Fatal("an open socket blocked replacement")
	}
	id := randID()
	if err := writeAtomic(installationFile(e.data, "demo"), []byte(id)); err != nil {
		t.Fatal(err)
	}
	if err := setMeta(e.data, "demo", func(m *appMeta) { m.Installation = id }); err != nil {
		t.Fatal(err)
	}
	app, ok := e.s.installed("demo")
	if !ok || e.s.activeApp("demo") {
		t.Fatal("replacement inherited previous network approval")
	}
	if err := approveReach(e.data, app); err != nil {
		t.Fatal(err)
	}
	_, status = open()
	e.s.rooms.Forget("demo")
	lease.Unlock()
	if status != http.StatusServiceUnavailable {
		t.Fatalf("rooms during replacement: %d", status)
	}
	requireRoomClosed(t, before)
	after, status := open()
	if status != http.StatusSwitchingProtocols || len(say(t, after, rooms.TypeList, nil, rooms.TypeRooms).Rooms) != 0 {
		t.Fatalf("replacement did not start with empty rooms: %d", status)
	}
}

func TestRoomCapabilities(t *testing.T) {
	r := newRemote(t)
	device := *r.device
	device.Timeout = 0
	local := localRoomClient(t, r.shellEnv)
	origin := r.s.appOrigin("demo")
	socket := "ws" + strings.TrimPrefix(origin, "http") + roomsPath
	const remote = "wss://" + remoteName + roomsPath
	const public = "wss://" + pubName + roomsPath
	if _, status := roomsAt(t, &device, remote); status != http.StatusUnauthorized {
		t.Fatalf("private address without a device: %d", status)
	}
	code, _ := r.code()
	if r.pair(code) != http.StatusSeeOther {
		t.Fatal("pair")
	}
	r.approve()
	if r.open("demo") != remoteName {
		t.Fatal("open")
	}
	for _, tc := range []struct {
		client      *http.Client
		url, origin string
	}{{local, socket, origin}, {&device, remote, "https://" + remoteName}, {&device, public, "https://" + pubName}} {
		for _, headers := range [][]string{{""}, {"null"}, {"https://other.example"}, {tc.origin, "https://other.example"}, {tc.origin, tc.origin}} {
			if _, status := roomsAt(t, tc.client, tc.url, headers...); status != http.StatusForbidden {
				t.Errorf("%s with Origin %q: %d", tc.url, headers, status)
			}
		}
	}
	connect := func(client *http.Client, url string, origins ...string) *websocket.Conn {
		t.Helper()
		c, status := roomsAt(t, client, url, origins...)
		if status != http.StatusSwitchingProtocols {
			t.Fatalf("rooms socket at %s: %d", url, status)
		}
		return c
	}
	page := connect(local, socket, origin)
	room := say(t, page, rooms.TypeOpen, map[string]bool{"open": true, "code": true, "listed": true}, rooms.TypeOpened)
	owner := map[string]string{"room": room.Room, "owner": room.Owner}
	link := say(t, page, rooms.TypeLink, owner, rooms.TypeLinked)
	ticket := map[string]string{"room": room.Room, "ticket": link.Ticket}
	other := connect(&device, public)
	say(t, other, rooms.TypeJoin, ticket, rooms.TypeError)
	say(t, other, rooms.TypeOpen, nil, rooms.TypeError)

	guest := connect(local, socket)
	for _, d := range []map[string]string{{"room": room.Room}, owner, {"room": room.Room, "invite": "bad"}} {
		say(t, guest, rooms.TypeJoin, d, rooms.TypeError)
	}
	say(t, guest, rooms.TypeTime, nil, rooms.TypeError)
	joined := say(t, guest, rooms.TypeJoin, ticket, rooms.TypeWelcome)
	if joined.Room != room.Room || joined.Resume == "" {
		t.Fatal("the ticket did not admit this room's member")
	}
	// Even the first participant (the leader) has no page authority.
	for typ, data := range map[string]any{
		rooms.TypeOpen: nil, rooms.TypeList: nil, rooms.TypeClose: owner, rooms.TypeLink: nil,
		rooms.TypeMeta: map[string]string{"meta": "updated"}, rooms.TypeQR: map[string]string{"text": "/"},
	} {
		say(t, guest, typ, data, rooms.TypeError)
	}
	say(t, guest, rooms.TypeState, map[string]string{"name": "guest"}, rooms.TypeState)
	reconnected := connect(&device, remote)
	say(t, reconnected, rooms.TypeJoin, ticket, rooms.TypeError)
	say(t, reconnected, rooms.TypeJoin, map[string]string{"room": room.Room, "resume": joined.Resume}, rooms.TypeWelcome)
	say(t, reconnected, rooms.TypeOpen, nil, rooms.TypeError)
	say(t, reconnected, rooms.TypeLeave, nil, rooms.TypeOK)
	say(t, reconnected, rooms.TypeTime, nil, rooms.TypeError)
	say(t, reconnected, rooms.TypeJoin, map[string]string{"code": room.Code}, rooms.TypeWelcome)
	say(t, reconnected, rooms.TypeLeave, nil, rooms.TypeOK)
	say(t, reconnected, rooms.TypeJoin, map[string]string{"room": room.Room, "invite": room.Invite}, rooms.TypeWelcome)
	// An ordinary same-origin page can still join an open room by ID.
	say(t, page, rooms.TypeJoin, map[string]string{"room": room.Room}, rooms.TypeWelcome)
}

func TestRoomsRejectChangedApp(t *testing.T) {
	e := newShell(t)
	if res, _ := e.do("PUT", "/shell/apps/demo/lock", `{"locked":true}`, nil); res.StatusCode != 200 {
		t.Fatalf("lock: %d", res.StatusCode)
	}
	e.touch("demo", "index.html", "changed")
	origin := e.s.appOrigin("demo")
	headers := map[string]string{"Host": strings.TrimPrefix(origin, "http://")}
	for range 2 {
		if res, _ := e.do("GET", roomsPath, "", headers); res.StatusCode != http.StatusConflict {
			t.Fatalf("changed app reached the socket handshake: %d", res.StatusCode)
		}
		headers["Origin"] = origin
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
	if res.StatusCode != 200 || res.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("sandboxed: %d %v", res.StatusCode, res.Header)
	}
	checkAppPolicy(t, res.Header, e.s.appOrigin("host"), "sandbox allow-scripts allow-pointer-lock; frame-ancestors 'self'")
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
