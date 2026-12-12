package shell

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"testing"
)

// A device's page at its home asks the shell what a device may: the apps it
// reaches, and the views saved of them; never the devices, the settings or
// the name. One the person lets make and change apps also has the
// assistant's turns and the maker, of its apps alone, and an app it makes
// joins them.
func TestDeviceSeat(t *testing.T) {
	r := newRemote(t)
	code, _ := r.code() // demo alone, changing nothing
	if st := r.pair(code); st != 303 {
		t.Fatalf("pairing: %d", st)
	}
	id := r.approve()
	seat := r.seat()
	with := func(h map[string]string) map[string]string {
		out := map[string]string{"Authorization": seat["Authorization"]}
		maps.Copy(out, h)
		return out
	}

	// Its page's API: with the token its home gives its page, and from that
	// page alone.
	for _, bad := range []map[string]string{nil, {"Authorization": "Bearer " + r.s.token}, {"Authorization": "Bearer " + r.s.remote.deviceToken(id)}} {
		if st, _, _ := r.home("GET", "/shell/apps", "", bad); st != 401 {
			t.Fatalf("its apps asked with %v: %d", bad, st)
		}
	}
	if st, _, _ := r.home("POST", "/shell/views", `{"name":"x","view":"app=demo"}`, with(map[string]string{"Origin": "https://evil.example"})); st != 403 {
		t.Fatalf("another site's page: %d", st)
	}
	if st, b, _ := r.home("GET", "/shell/name", "", seat); st != 200 || !strings.Contains(b, r.s.namer.Name()) {
		t.Fatalf("the computer's name: %d %s", st, b)
	}
	// The computer's own: none of it, and nothing of changing apps.
	for _, c := range [][2]string{{"PUT", "/shell/name"}, {"GET", "/shell/remote"}, {"POST", "/shell/remote/code"},
		{"GET", "/shell/settings"}, {"GET", "/boxes"}, {"GET", "/shell/activity"}, {"GET", "/shell/runtimes"},
		{"POST", "/shell/turns"}, {"POST", "/shell/apps/new"}, {"PUT", "/shell/apps/demo/lock"}, {"GET", "/shell/apps/demo/revisions"},
		{"GET", "/shell/catalogue"}, {"POST", "/shell/offers"}, {"GET", "/shell/updates"}, {"GET", "/shell/apps/demo/package"},
		{"GET", "/shell/connectors"}, {"GET", "/shell/connectors/found"}, {"POST", "/shell/connectors"}, {"POST", "/shell/connectors/_you/x/apps"}} {
		if st, _, _ := r.home(c[0], c[1], `{}`, seat); st != 404 {
			t.Fatalf("%s %s from a device: %d", c[0], c[1], st)
		}
	}

	// Views: its own alone, of its apps; none of this computer's, and this
	// computer none of its.
	if res, b := r.do("POST", "/shell/views", `{"name":"Desk","view":"app=demo"}`, nil); res.StatusCode != 200 {
		t.Fatalf("the person saving: %d %s", res.StatusCode, b)
	}
	names := func(header map[string]string, device bool) (names []string, ids map[string]string) {
		var st int
		var b string
		if device {
			st, b, _ = r.home("GET", "/shell/views", "", header)
		} else {
			res, body := r.do("GET", "/shell/views", "", nil)
			st, b = res.StatusCode, body
		}
		var got struct{ Views []savedView }
		if st != 200 || json.Unmarshal([]byte(b), &got) != nil {
			t.Fatalf("views: %d %s", st, b)
		}
		ids = map[string]string{}
		for _, v := range got.Views {
			names = append(names, v.Name)
			ids[v.Name] = v.ID
		}
		return names, ids
	}
	if got, _ := names(seat, true); len(got) != 0 {
		t.Fatalf("the computer's views on the device: %v", got)
	}
	for body, want := range map[string]int{
		`{"name":"Mine","view":"app=demo"}`:                     200,
		`{"name":"Desk","view":"app=demo"}`:                     200, // its own, by a name the computer has too
		`{"name":"Other","view":"app=other"}`:                   404,
		`{"name":"Made","view":"split=cols&p=demo,:make=demo"}`: 404,
	} {
		if st, b, _ := r.home("POST", "/shell/views", body, seat); st != want {
			t.Fatalf("saving %s: %d %s", body, st, b)
		}
	}
	mine, ids := names(seat, true)
	computer, theirs := names(nil, false)
	slices.Sort(mine)
	if !slices.Equal(mine, []string{"Desk", "Mine"}) || !slices.Equal(computer, []string{"Desk"}) || ids["Desk"] == theirs["Desk"] {
		t.Fatalf("the device's %v, the computer's %v", mine, computer)
	}
	if st, _, _ := r.home("DELETE", "/shell/views/"+theirs["Desk"], "", seat); st != 404 {
		t.Fatalf("removing the computer's: %d", st)
	}
	if res, _ := r.do("DELETE", "/shell/views/"+ids["Desk"], "", nil); res.StatusCode != 404 {
		t.Fatalf("the computer removing the device's: %d", res.StatusCode)
	}
	if st, _, _ := r.home("DELETE", "/shell/views/"+ids["Mine"], "", seat); st != 204 {
		t.Fatalf("removing its own: %d", st)
	}

	// Let make and change its apps: the assistant's turns of the shell's own,
	// and the maker's of its apps alone.
	if res, _ := r.do("PUT", "/shell/remote/devices/"+id, `{"apps":["demo"],"edit":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("letting it change apps: %d", res.StatusCode)
	}
	seat = r.seat()
	if st, _, _ := r.home("GET", "/shell/runtimes", "", seat); st != 200 {
		t.Fatalf("the runtimes: %d", st)
	}
	for _, body := range []string{`{"app":"demo","runtime":"codex","prompt":"x"}`, `{"app":"shell","make":"other","runtime":"codex","prompt":"x"}`,
		`{"app":"shell","folder":"elsewhere","runtime":"codex","prompt":"x"}`} {
		if st, _, _ := r.home("POST", "/shell/turns", body, seat); st != 404 {
			t.Fatalf("a turn %s: %d", body, st)
		}
	}
	// One it may start goes on to the shell's own checks: no such runtime here.
	if st, b, _ := r.home("POST", "/shell/turns", `{"app":"shell","runtime":"nope","prompt":"x"}`, seat); st != 400 {
		t.Fatalf("the assistant's turn: %d %s", st, b)
	}
	for _, c := range [][2]string{{"GET", "/shell/turns"}, {"GET", "/shell/turns?turn=nope"}, {"POST", "/shell/turns/stop"},
		{"POST", "/shell/apps/other/copy"}, {"GET", "/shell/apps/other/revisions"}, {"GET", "/boxes"}, {"PUT", "/shell/name"}} {
		if st, _, _ := r.home(c[0], c[1], `{}`, seat); st != 404 {
			t.Fatalf("%s %s from a device that changes apps: %d", c[0], c[1], st)
		}
	}
	if st, b, _ := r.home("GET", "/shell/apps/demo/revisions", "", seat); st != 200 {
		t.Fatalf("its app's versions: %d %s", st, b)
	}
	// An app it makes, and a copy, are its own too.
	st, b, _ := r.home("POST", "/shell/apps/new", `{"name":"Notes"}`, seat)
	var made struct{ ID string }
	if st != 200 || json.Unmarshal([]byte(b), &made) != nil || made.ID == "" {
		t.Fatalf("making an app: %d %s", st, b)
	}
	st, b, _ = r.home("POST", "/shell/apps/demo/copy", `{"name":"Demo again"}`, seat)
	var copied struct{ ID string }
	if st != 200 || json.Unmarshal([]byte(b), &copied) != nil || copied.ID == "" {
		t.Fatalf("copying its app: %d %s", st, b)
	}
	if got := r.seatApps(); !slices.Contains(got, made.ID) || !slices.Contains(got, copied.ID) || slices.Contains(got, "other") {
		t.Fatalf("its apps after making: %v", got)
	}
	r.s.remote.mu.Lock()
	kept := slices.Clone(r.s.remote.devices[id].Apps)
	r.s.remote.mu.Unlock()
	if !slices.Contains(kept, made.ID) || !slices.Contains(kept, copied.ID) {
		t.Fatalf("kept: %v", kept)
	}

	// Forgotten: its views go with it; the computer's stay.
	if res, _ := r.do("DELETE", "/shell/remote/devices/"+id, "", nil); res.StatusCode != 204 {
		t.Fatalf("forgetting it: %d", res.StatusCode)
	}
	r.s.vmu.Lock()
	left, _ := r.s.viewsLocked()
	r.s.vmu.Unlock()
	if len(left) != 1 || left[0].Device != "" {
		t.Fatalf("views left: %+v", left)
	}
}
