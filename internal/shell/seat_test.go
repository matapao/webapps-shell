package shell

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSeatEditChecksCurrentGrant(t *testing.T) {
	e := newShell(t)
	rm := e.s.remote
	d := Device{ID: "phone", Revision: 1, Added: time.Now(), Apps: []string{"demo"}, Approved: true, Edit: true}
	copyOfDevice := d
	rm.devices[d.ID] = &copyOfDevice
	const allowed = "/shell/apps/demo/revisions"
	rm.next = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != allowed || r.Host != e.s.addr || r.Header.Get("Authorization") != "Bearer "+e.s.token {
			t.Fatal("forwarded an unreviewed path or wrong credentials")
		}
		w.WriteHeader(204)
	})
	for _, want := range []int{204, 404} {
		req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/shell/apps/demo/./%72evisions", nil)
		w := httptest.NewRecorder()
		rm.seatEdit(w, req, &d, allowed)
		if w.Code != want {
			t.Fatalf("current grant: got %d, want %d", w.Code, want)
		}
		copyOfDevice.Revision++
	}
}

// A device's page at its home asks the shell what a device may: the apps it
// reaches, and the views saved of them; never the devices, the settings or
// the name. An editor may manage its apps and copy them.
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
	for _, bad := range []map[string]string{nil, {"Authorization": "Bearer " + r.s.token}, {"Authorization": "Bearer " + r.s.remote.deviceToken(id, "demo", false)}} {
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

	// Let change its apps: their versions, their lock and copies of them.
	// Never a turn: no assistant, no maker, no agent of this computer's.
	if res, _ := r.do("PUT", "/shell/remote/devices/"+id, `{"revision":2,"apps":["demo"],"edit":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("letting it change apps: %d", res.StatusCode)
	}
	seat = r.seat()
	for _, c := range [][2]string{{"GET", "/shell/runtimes"}, {"POST", "/shell/turns"}, {"GET", "/shell/turns"}, {"GET", "/shell/turns?turn=nope"},
		{"POST", "/shell/turns/answer"}, {"POST", "/shell/turns/stop"}, {"POST", "/shell/apps/new"},
		{"POST", "/shell/apps/other/copy"}, {"GET", "/shell/apps/other/revisions"}, {"GET", "/boxes"}, {"PUT", "/shell/name"}} {
		if st, _, _ := r.home(c[0], c[1], `{"app":"shell","runtime":"codex","prompt":"x"}`, seat); st != 404 {
			t.Fatalf("%s %s from a device that changes apps: %d", c[0], c[1], st)
		}
	}
	if st, b, _ := r.home("GET", "/shell/apps/demo/revisions", "", seat); st != 200 {
		t.Fatalf("its app's versions: %d %s", st, b)
	}
	if st, _, _ := r.home("GET", "/shell/apps/demo/revisions", "", with(map[string]string{"X-WebApps-Installation": "old"})); st != 409 {
		t.Fatalf("stale editor on a device: %d", st)
	}
	if err := setMeta(r.data, "demo", func(m *appMeta) { m.Storage = "private/path"; m.CopyOf = "other" }); err != nil {
		t.Fatal(err)
	}
	if st, b, _ := r.home("GET", "/shell/apps", "", seat); st != 200 || !strings.Contains(b, `"edit":true`) || strings.Contains(b, "private/path") || strings.Contains(b, "copyOf") {
		t.Fatalf("device metadata: %d %s", st, b)
	}
	if err := setMeta(r.data, "demo", func(m *appMeta) { m.Storage = ""; m.CopyOf = "" }); err != nil {
		t.Fatal(err)
	}
	// A copy it makes is its own too.
	st, b, _ := r.home("POST", "/shell/apps/demo/copy", `{"name":"Demo again"}`, seat)
	var copied struct{ ID string }
	if st != 200 || json.Unmarshal([]byte(b), &copied) != nil || copied.ID == "" {
		t.Fatalf("copying its app: %d %s", st, b)
	}
	if got := r.seatApps(); !slices.Contains(got, copied.ID) || slices.Contains(got, "other") {
		t.Fatalf("its apps after making: %v", got)
	}
	r.s.remote.mu.Lock()
	kept := slices.Clone(r.s.remote.devices[id].Apps)
	r.s.remote.mu.Unlock()
	if !slices.Contains(kept, copied.ID) {
		t.Fatalf("kept: %v", kept)
	}

	// Forgotten: its views go with it; the computer's stay.
	if res, _ := r.do("DELETE", "/shell/remote/devices/"+id, `{"revision":4}`, nil); res.StatusCode != 204 {
		t.Fatalf("forgetting it: %d", res.StatusCode)
	}
	r.s.vmu.Lock()
	left, _ := r.s.viewsLocked()
	r.s.vmu.Unlock()
	if len(left) != 1 || left[0].Device != "" {
		t.Fatalf("views left: %+v", left)
	}
}

func TestFailedCopyGrantRollsBack(t *testing.T) {
	e := newShell(t)
	rm := e.s.remote
	rm.next = e.h
	d := Device{ID: "phone", Approved: true, Apps: []string{"demo"}, Edit: true, Added: time.Now(), Revision: 1}
	kept := d
	rm.devices[d.ID] = &kept
	if err := os.MkdirAll(filepath.Join(rm.dir, "state.json"), 0700); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/shell/apps/demo/copy", strings.NewReader(`{"name":"Copied"}`))
	w := httptest.NewRecorder()
	rm.seatEdit(w, req, &d, req.URL.Path)
	if w.Code != 500 {
		t.Fatalf("copy returned %d", w.Code)
	}
	if _, ok := e.s.installed("demo-copy"); ok || kept.reaches("demo-copy") || kept.Revision != 1 || e.exists("revisions", "demo-copy") {
		t.Error("copy or grant survived failed save")
	}
}

// Revoke the device after admission, while the editor is still reading the change.
type revokeBody struct {
	*strings.Reader
	revoke func()
}

func (b revokeBody) Read(p []byte) (int, error) {
	b.revoke()
	return b.Reader.Read(p)
}

func TestSeatEditRevokedDuringRead(t *testing.T) {
	for _, tc := range []struct{ method, action, body string }{
		{http.MethodPut, "lock", `{"locked":true}`},
		{http.MethodPost, "restore", `{"hash":"old"}`},
		{http.MethodPost, "copy", `{"name":"Copy"}`},
	} {
		t.Run(tc.action, func(t *testing.T) {
			e := newShell(t)
			rm := e.s.remote
			rm.next = e.h
			d := Device{ID: "phone", Approved: true, Apps: []string{"demo"}, Edit: true, Added: time.Now(), Revision: 1}
			current := d
			rm.devices[d.ID] = &current
			body := revokeBody{strings.NewReader(tc.body), func() {
				rm.mu.Lock()
				delete(rm.devices, d.ID)
				rm.mu.Unlock()
			}}
			r := httptest.NewRequestWithContext(t.Context(), tc.method, "/shell/apps/demo/"+tc.action, body)
			w := httptest.NewRecorder()
			rm.seatEdit(w, r, &d, r.URL.Path)
			if w.Code != 404 || metaOf(e.data, "demo").Locked {
				t.Errorf("revoked edit returned %d", w.Code)
			}
		})
	}
}
