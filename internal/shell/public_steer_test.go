package shell

import (
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matapao/webapps-shell/internal/rooms"
)

func TestPublicSteering(t *testing.T) {
	r := newRemote(t)
	visitor := *r.device
	visitor.Timeout = 0
	const path = "/shell/steer"
	const socket = "wss://" + homeName + path
	const home = "https://" + homeName
	const app = "https://" + pubName
	for _, origins := range [][]string{nil, {""}, {"null"}, {app}, {home, home}, {home, app}, {home + "/"}, {home + ":443"}, {"http://" + homeName}} {
		if _, st := roomsAt(t, &visitor, socket, origins...); st != http.StatusForbidden {
			t.Fatalf("steering from %q: %d", origins, st)
		}
	}
	if _, st := roomsAt(t, &visitor, "wss://"+pubName+path, app); st != http.StatusNotFound {
		t.Fatalf("steering on the app: %d", st)
	}
	if res, _ := r.do("GET", path, "", nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("steering on the local shell: %d", res.StatusCode)
	}
	code, _ := r.code()
	if r.pair(code) != http.StatusSeeOther {
		t.Fatal("pair")
	}
	r.approve()
	if st, _, _ := r.home("GET", path, "", r.seat()); st != http.StatusNotFound {
		t.Fatalf("steering on an approved device: %d", st)
	}

	screen, st := roomsAt(t, &visitor, socket, home)
	if st != http.StatusSwitchingProtocols {
		t.Fatalf("screen handshake: %d", st)
	}
	phone, st := roomsAt(t, &visitor, socket, home)
	if st != http.StatusSwitchingProtocols {
		t.Fatalf("phone handshake: %d", st)
	}
	game, st := roomsAt(t, &visitor, "wss://"+pubName+roomsPath, app)
	if st != http.StatusSwitchingProtocols {
		t.Fatalf("app handshake: %d", st)
	}
	// Even with an invitation, a room is invisible outside its own namespace.
	opened := say(t, screen, rooms.TypeOpen, map[string]bool{"listed": true}, rooms.TypeOpened)
	if got := say(t, game, rooms.TypeList, nil, rooms.TypeRooms); len(got.Rooms) != 0 {
		t.Fatal("app listed a steering room")
	}
	other := say(t, game, rooms.TypeOpen, struct{}{}, rooms.TypeOpened)
	say(t, phone, rooms.TypeJoin, map[string]string{"room": other.Room, "invite": other.Invite}, rooms.TypeError)
	join := map[string]string{"room": opened.Room, "invite": opened.Invite}
	say(t, game, rooms.TypeJoin, join, rooms.TypeError)
	say(t, screen, rooms.TypeJoin, map[string]string{"room": opened.Room, "owner": opened.Owner}, rooms.TypeWelcome)
	say(t, phone, rooms.TypeJoin, join, rooms.TypeWelcome)
	hear(t, screen, rooms.TypeMembers)
	if res, _ := r.do("PUT", "/shell/remote", `{"on":false}`, nil); res.StatusCode != http.StatusNoContent {
		t.Fatalf("relay off: %d", res.StatusCode)
	}
	requireRoomClosed(t, screen)
	requireRoomClosed(t, phone)
}

func TestPublicAppHomeOrigin(t *testing.T) {
	r := newRemote(t)
	if err := os.Mkdir(filepath.Join(appDir(r.data, "other"), "games"), 0o700); err != nil {
		t.Fatal(err)
	}
	r.touch("other", "games/catalog.json", "{}")
	const catalog = "/apps/other/games/catalog.json"
	const origin = "https://" + homeName
	for _, path := range []string{"/apps/other/", catalog} {
		st, _, h := r.fetch("GET", pubName, path)
		if st != 200 || h.Get("WebApps-Home") != origin || h.Get("Content-Security-Policy") != "frame-ancestors 'self' "+origin {
			t.Fatalf("public app %s: %d %v", path, st, h)
		}
	}
	if _, _, h := r.fetch("GET", homeName, "/shell/public"); h.Get("WebApps-Home") != "" {
		t.Fatal("public home advertised a parent")
	}
	host := strings.TrimPrefix(r.s.appOrigin("other"), "http://")
	if res, _ := r.do("GET", catalog, "", map[string]string{"Host": host}); res.StatusCode != 200 || res.Header.Get("WebApps-Home") != "" {
		t.Fatalf("local app: %d %v", res.StatusCode, res.Header)
	}
}
