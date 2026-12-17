package shell

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"
)

func (rm *remote) codeLive(code string) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return rm.code.accepts(code, way{origin: "https://home.example.test"})
}

func guestFixture(t *testing.T, e *shellEnv, title string) string {
	t.Helper()
	res, b := e.do("POST", "/shell/webviews", `{"title":"`+title+`","items":[{"name":"Tea","detail":"Warm"}]}`, nil)
	var v webView
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &v) != nil || v.ID == "" {
		t.Fatalf("save WebView: %d", res.StatusCode)
	}
	return v.ID
}

func guestCode(t *testing.T, e *shellEnv, id string) string {
	t.Helper()
	res, b := e.do("POST", "/shell/remote/code", `{"guestView":"`+id+`"}`, nil)
	var c struct {
		Code  string
		Scope scope
		Links []struct{ Link string }
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &c) != nil || c.Code == "" || c.Scope.GuestView != id || c.Scope.All || c.Scope.Edit || len(c.Scope.Apps) != 0 || len(c.Links) == 0 {
		t.Fatalf("guest code: %d", res.StatusCode)
	}
	for _, l := range c.Links {
		if !strings.HasPrefix(l.Link, "https://") {
			t.Fatal("guest code in a plaintext link")
		}
	}
	return c.Code
}

func TestRemoteGuestView(t *testing.T) {
	r := newRemote(t)
	view := guestFixture(t, r.shellEnv, "Shared")
	other := guestFixture(t, r.shellEnv, "Private")
	for _, request := range []string{
		`{"guestView":null,"all":true}`, `{"guestView":"","apps":["demo"]}`, `{"GuestView":"` + view + `","all":true}`,
		`{"guestView":"` + view + `","all":true}`, `{"guestView":"` + view + `","apps":["demo"]}`, `{"guestView":"` + view + `","edit":true}`,
		`{"guestView":"` + view + `","apps":[]}`, `{"guestView":"` + view + `","guestView":"` + other + `"}`,
	} {
		if res, _ := r.do("POST", "/shell/remote/code", request, nil); res.StatusCode != 400 {
			t.Fatalf("mixed guest choice: %d", res.StatusCode)
		}
	}
	if res, _ := r.do("POST", "/shell/remote/code", `{"guestView":"`+randID()+`"}`, nil); res.StatusCode != 404 {
		t.Fatalf("unknown view: %d", res.StatusCode)
	}
	if r.pair(guestCode(t, r.shellEnv, view)) != 303 {
		t.Fatal("pair")
	}
	if st, _, _ := r.home("GET", "/shell/webviews", "", nil); st != 403 {
		t.Fatalf("pending guest: %d", st)
	}
	summary := func() Device {
		t.Helper()
		res, b := r.do("GET", "/shell/remote", "", nil)
		var v struct{ Devices []Device }
		if res.StatusCode != 200 || json.Unmarshal([]byte(b), &v) != nil || len(v.Devices) != 1 || v.Devices[0].GuestView != view || len(v.Devices[0].Keys) != 0 {
			t.Fatal("owner guest summary")
		}
		return v.Devices[0]
	}
	d := summary()
	if d.GuestTitle != "Shared" || d.Approved || d.Edit || d.All || len(d.Apps) != 0 {
		t.Fatal("wrong pending guest")
	}
	path := "/shell/remote/devices/" + d.ID
	if res, _ := r.do("PUT", path, `{"revision":1,"all":true}`, nil); res.StatusCode != 409 {
		t.Fatalf("pending upgrade: %d", res.StatusCode)
	}
	if res, _ := r.do("POST", path+"/approve", `{"revision":2,"code":"`+r.s.remote.confirmCode(d.ID)+`"}`, nil); res.StatusCode != 409 {
		t.Fatalf("stale approval: %d", res.StatusCode)
	}
	r.approve()
	if res, _ := r.do("PUT", path, `{"revision":2,"apps":["demo"],"edit":true}`, nil); res.StatusCode != 409 {
		t.Fatalf("approved upgrade: %d", res.StatusCode)
	}
	if res, _ := r.do("PUT", path, `{"guestView":"`+other+`"}`, nil); res.StatusCode != 400 {
		t.Fatalf("switch guest view: %d", res.StatusCode)
	}
	saved, err := openRemote(r.s)
	if err != nil || saved.devices[d.ID] == nil || saved.devices[d.ID].GuestView != view || saved.devices[d.ID].GuestTitle != "" || saved.devices[d.ID].reaches("demo") {
		t.Fatal("wrong persisted grant")
	}
	if st, _, h := r.home("GET", "/", "", nil); st != 200 || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("guest shell: %d", st)
	}
	st, b, h := r.home("GET", "/shell/seat", "", nil)
	var seat struct {
		Seat, GuestView, Token string
		Edit                   bool
	}
	if st != 200 || json.Unmarshal([]byte(b), &seat) != nil || seat.Seat != "device" || seat.GuestView != view || seat.Edit || len(seat.Token) != 64 || h.Get("Cache-Control") != "no-store" || strings.Contains(b, "Shared") {
		t.Fatal("invalid guest seat")
	}
	auth := map[string]string{"Authorization": "Bearer " + seat.Token}
	for _, headers := range []map[string]string{nil, {"Authorization": "Bearer " + r.token}, {"Authorization": auth["Authorization"], "Origin": "https://unrelated.example"}} {
		if st, _, _ := r.home("GET", "/shell/webviews", "", headers); st != 401 && st != 403 {
			t.Fatalf("unverified caller: %d", st)
		}
	}
	for _, p := range []string{openPath + "demo", iconPath + "demo", "/shell/remote", "/shell/apps", "/shell/views", "/shell/name", "/shell/apps/demo/state", "/apps/demo/", "/shell/connections", "/shell/turns", "/shell/work", "/boxes", roomsPath, "/shell/webviews/" + other, "/shell/webviews/convert"} {
		if st, _, _ := r.home("GET", p, "", auth); st != 404 {
			t.Errorf("guest GET %s: %d", p, st)
		}
	}
	for _, p := range []string{"/shell/webviews", "/shell/webviews/convert", "/shell/webviews/" + view, "/shell/views", "/shell/apps/demo/copy", "/shell/turns", "/shell/work", "/shell/remote/code"} {
		for _, method := range []string{"POST", "PUT", "DELETE"} {
			if st, _, _ := r.home(method, p, "{}", auth); st != 404 {
				t.Errorf("guest %s %s: %d", method, p, st)
			}
		}
	}
	st, b, h = r.home("GET", "/shell/webviews", "", auth)
	var got struct{ Views []webView }
	if st != 200 || json.Unmarshal([]byte(b), &got) != nil || len(got.Views) != 1 || got.Views[0].ID != view || got.Views[0].Title != "Shared" || len(got.Views[0].Items) != 1 || got.Views[0].Items[0].Detail != "Warm" || strings.Contains(b, other) || strings.Contains(b, "Private") || h.Get("Cache-Control") != "no-store" || h.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		t.Fatal("guest did not get exactly the shared WebView")
	}
	if res, _ := r.do("DELETE", "/shell/webviews/"+view, "", nil); res.StatusCode != 204 {
		t.Fatal("owner delete")
	}
	guestFixture(t, r.shellEnv, "Shared")
	if st, _, h := r.home("GET", "/shell/webviews", "", auth); st != 404 || h.Get("Cache-Control") != "no-store" || summary().GuestTitle != "" {
		t.Fatalf("deleted view or same-name replacement: %d", st)
	}
	if res, _ := r.do("DELETE", path, `{"revision":2}`, nil); res.StatusCode != 204 {
		t.Fatal("guest revoke")
	}
	if st, _, _ := r.home("GET", "/shell/webviews", "", auth); st != 401 {
		t.Fatalf("revoked guest: %d", st)
	}
}

func TestRemoteGuestDeletionBeforeApproval(t *testing.T) {
	r := newRemote(t)
	for _, pending := range []bool{false, true} {
		id := guestFixture(t, r.shellEnv, "Today")
		code := guestCode(t, r.shellEnv, id)
		if pending && r.pair(code) != 303 {
			t.Fatal("pair")
		}
		if res, _ := r.do("DELETE", "/shell/webviews/"+id, "", nil); res.StatusCode != 204 {
			t.Fatal("delete")
		}
		if !pending {
			if r.pair(code) != 403 {
				t.Fatal("redeemed deleted view")
			}
			continue
		}
		summary, _ := r.s.remoteView()
		devices, _ := summary["devices"].([]*Device)
		if len(devices) != 1 {
			t.Fatal("expected one pending guest")
		}
		did := devices[0].ID
		if res, _ := r.do("POST", "/shell/remote/devices/"+did+"/approve", `{"revision":1,"code":"`+r.s.remote.confirmCode(did)+`"}`, nil); res.StatusCode != 409 {
			t.Fatalf("approved deleted view: %d", res.StatusCode)
		}
	}
}

func TestRemoteGuestHTTPS(t *testing.T) {
	d := startDirect(t, true)
	view := guestFixture(t, d.shellEnv, "Guest")
	if res, _ := d.do("POST", "/shell/remote/code", `{"guestView":"`+view+`"}`, nil); res.StatusCode != 409 {
		t.Fatalf("HTTP only: %d", res.StatusCode)
	}
	rm := d.s.remote
	pair := func(base, code string) int {
		t.Helper()
		form := url.Values{"code": {code}, "name": {"Guest"}}.Encode()
		got, err := d.get("POST", base, pairPath, form, map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": base})
		if err != nil {
			t.Fatal(err)
		}
		return got.StatusCode
	}
	// A live code issued through another route must not work on legacy HTTP.
	pc := rm.newCode(scope{GuestView: view})
	if pair("http://127.0.0.1:"+strconv.Itoa(d.port(deviceHome)), pc.code) != 403 || !rm.codeLive(pc.code) {
		t.Fatal("guest code consumed on HTTP")
	}
	for _, on := range []string{"false", "true"} {
		if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":`+on+`}`, nil); res.StatusCode != 204 {
			t.Fatal("set direct")
		}
	}
	code := guestCode(t, d.shellEnv, view)
	home := "https://127.0.0.1:" + strconv.Itoa(d.port(deviceHome))
	cert, err := x509.ParseCertificate(rm.wifi.DER())
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	d.device.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13}}
	if pair(home, code) != 303 {
		t.Fatal("HTTPS guest pairing")
	}
	devices := d.view().Devices
	if len(devices) != 1 || !devices[0].Direct || devices[0].GuestView != view {
		t.Fatal("direct guest")
	}
	id := devices[0].ID
	if res, _ := d.do("POST", "/shell/remote/devices/"+id+"/approve", `{"revision":1,"code":"`+rm.confirmCode(id)+`"}`, nil); res.StatusCode != 204 {
		t.Fatal("approve")
	}
	if res, err := d.get("GET", home, "/shell/seat", "", nil); err != nil || res.StatusCode != 200 {
		t.Fatal("HTTPS guest seat")
	}
	rm.mu.Lock()
	rm.devices[id].Added = time.Now().Add(-2 * deviceLife)
	err = rm.saveLocked()
	rm.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if res, err := d.get("GET", home, "/shell/seat", "", nil); err != nil || res.StatusCode != 401 {
		t.Fatal("expired guest")
	}
}
