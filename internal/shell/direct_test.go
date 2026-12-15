package shell

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// directEnv is a shell joined to no hub, its apps' direct listeners on
// 127.0.0.1, and a device's browser.
type directEnv struct {
	*shellEnv
	device *http.Client
	stop   context.CancelFunc
}

func newDirect(t *testing.T) *directEnv {
	t.Helper()
	e := newShell(t)
	var err error
	if e.s.remote, err = openRemote(e.s); err != nil {
		t.Fatal(err)
	}
	e.s.remote.directIP = "127.0.0.1"
	// Ports from one free now, not from directFirstPort, where a shell of the
	// computer's own may listen.
	free, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	e.s.remote.directFirst = free.Addr().(*net.TCPAddr).Port //nolint:forcetypeassert // a TCP listener's address
	_ = free.Close()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-e.s.remote.done })
	if err := e.s.remote.start(ctx, e.h); err != nil {
		t.Fatal(err)
	}
	jar, _ := cookiejar.New(nil)
	device := &http.Client{Jar: jar, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	t.Cleanup(device.CloseIdleConnections)
	return &directEnv{shellEnv: e, device: device, stop: cancel}
}

// fronts is how many direct listeners listen.
func (d *directEnv) fronts() int {
	d.s.remote.switching.Lock()
	defer d.s.remote.switching.Unlock()
	return len(d.s.remote.fronts)
}

// port is the direct port key (an app, or deviceHome) was given, 0 for none.
func (d *directEnv) port(key string) int {
	d.s.remote.mu.Lock()
	defer d.s.remote.mu.Unlock()
	return d.s.remote.ports[key]
}

// view is the person's view of devices.
func (d *directEnv) view() (v struct {
	Joined, On, Direct bool
	Devices            []*Device
},
) {
	d.t.Helper()
	res, b := d.do("GET", "/shell/remote", "", nil)
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &v) != nil {
		d.t.Fatalf("the view: %d %s", res.StatusCode, b)
	}
	return v
}

// got is what a device got: its status, headers and cookies.
type got struct {
	StatusCode int
	Header     http.Header
	cookies    []*http.Cookie
}

func (g *got) Cookies() []*http.Cookie { return g.cookies }

// get is what the device gets at base+path, with the Host and other headers given.
func (d *directEnv) get(method, base, path, body string, header map[string]string) (*got, error) {
	d.t.Helper()
	req, err := http.NewRequestWithContext(d.t.Context(), method, base+path, strings.NewReader(body))
	if err != nil {
		d.t.Fatal(err)
	}
	for k, v := range header {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	res, err := d.device.Do(req)
	if err != nil {
		return nil, err
	}
	_ = res.Body.Close()
	return &got{StatusCode: res.StatusCode, Header: res.Header, cookies: res.Cookies()}, nil
}

// With no hub at all, a device on this computer's network reaches this
// computer directly: its home by a port of its own, over plain HTTP, paired
// and approved as through the relay, and by this computer's own names alone;
// and from there each app it may open, on the app's own port.
func TestDirectDevice(t *testing.T) {
	d := newDirect(t)

	if v := d.view(); v.Joined || v.On || v.Direct {
		t.Fatalf("a shell joined to no hub: %+v", v)
	}
	if res, _ := d.do("PUT", "/shell/remote", `{"on":true}`, nil); res.StatusCode != 409 {
		t.Fatalf("the relay on, joined to no hub: %d", res.StatusCode)
	}
	if res, _ := d.do("POST", "/shell/remote/code", `{"all":true}`, nil); res.StatusCode != 409 {
		t.Fatalf("a code with no way on: %d", res.StatusCode)
	}
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":true}`, d.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app turning direct on: %d", res.StatusCode)
	}
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("direct on: %d", res.StatusCode)
	}
	homePort := d.port(deviceHome)
	if !d.view().Direct || homePort < d.s.remote.directFirst || d.port("demo") != 0 || d.fronts() != 1 {
		t.Fatalf("the home's port %d, demo's %d, %d listening", homePort, d.port("demo"), d.fronts())
	}
	home, host := "http://127.0.0.1:"+strconv.Itoa(homePort), "127.0.0.1:"+strconv.Itoa(homePort)

	for _, bad := range []string{`{}`, `{"apps":[]}`, `{"apps":["nope"]}`, `{"apps":["../x"]}`} {
		if res, _ := d.do("POST", "/shell/remote/code", bad, nil); res.StatusCode != 400 && res.StatusCode != 404 {
			t.Fatalf("a code for %s: %d", bad, res.StatusCode)
		}
	}
	res, b := d.do("POST", "/shell/remote/code", `{"apps":["demo"]}`, nil)
	var c struct {
		Code  string
		Links []struct{ Way, Link, QR string }
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &c) != nil || len(c.Links) != 1 || c.Links[0].Way != "direct" ||
		c.Links[0].Link != home+pairPath+"?code="+c.Code || !strings.HasPrefix(c.Links[0].QR, "data:image/png;base64,") {
		t.Fatalf("a code: %d %s", res.StatusCode, b)
	}

	// Only by this computer's own names: a page elsewhere, by a name of its
	// own that points here, is answered nothing.
	for _, h := range []string{"evil.example:" + strconv.Itoa(homePort), "a.b.local:" + strconv.Itoa(homePort), "127.0.0.1:1", "8.8.8.8:" + strconv.Itoa(homePort), "127.0.0.1"} {
		if res, err := d.get("GET", home, "/", "", map[string]string{"Host": h}); err != nil || res.StatusCode != 403 {
			t.Fatalf("by %s: %v %v", h, res, err)
		}
	}
	for _, h := range []string{"localhost:" + strconv.Itoa(homePort), "my-computer.local:" + strconv.Itoa(homePort), host} {
		if res, err := d.get("GET", home, "/", "", map[string]string{"Host": h}); err != nil || res.StatusCode != 401 {
			t.Fatalf("by %s, no device yet: %v %v", h, res, err)
		}
	}

	// No name, no device: the person names it, and the code is still good.
	noName := url.Values{"code": {c.Code}, "name": {"   "}}.Encode()
	if res, err := d.get("POST", home, pairPath, noName, map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": home}); err != nil || res.StatusCode != 400 {
		t.Fatalf("paired with no name: %v %v", res, err)
	}
	// Paired from another site's page: nothing.
	form := url.Values{"code": {c.Code}, "name": {"Phone"}}.Encode()
	ct := map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example"}
	if res, err := d.get("POST", home, pairPath, form, ct); err != nil || res.StatusCode != 403 {
		t.Fatalf("paired from another page: %v %v", res, err)
	}
	ct["Origin"] = home
	paired, err := d.get("POST", home, pairPath, form, ct)
	if err != nil || paired.StatusCode != 303 {
		t.Fatalf("pairing: %v %v", paired, err)
	}
	var cookie *http.Cookie
	for _, k := range paired.Cookies() {
		if k.Name == "webapps-device" {
			cookie = k
		}
	}
	if cookie == nil || cookie.Secure || !cookie.HttpOnly || paired.Header.Get("Strict-Transport-Security") != "" {
		t.Fatalf("the device's cookie: %v, HSTS %q", paired.Cookies(), paired.Header.Get("Strict-Transport-Security"))
	}
	devs := d.view().Devices
	if len(devs) != 1 || !devs[0].Direct || devs[0].Approved || devs[0].Label != "Phone" || devs[0].All || len(devs[0].Apps) != 1 {
		t.Fatalf("the waiting device: %+v", devs)
	}
	id := devs[0].ID
	if res, _ := d.do("POST", "/shell/remote/devices/"+id+"/approve", `{"revision":1,"code":"`+d.s.remote.confirmCode(id)+`"}`, nil); res.StatusCode != 204 {
		t.Fatalf("approving: %d", res.StatusCode)
	}

	// Its home: the app it may open, and a pass to it at the app's own port.
	if res, err := d.get("GET", home, "/", "", nil); err != nil || res.StatusCode != 200 {
		t.Fatalf("its home: %v %v", res, err)
	}
	if res, err := d.get("GET", home, openPath+"other", "", nil); err != nil || res.StatusCode != 303 || res.Header.Get("Location") != "/" {
		t.Fatalf("an app it may not open: %v %v", res, err)
	}
	opened, err := d.get("GET", home, openPath+"demo", "", nil)
	port := d.port("demo")
	base := "http://127.0.0.1:" + strconv.Itoa(port)
	pass, ok := strings.CutPrefix(opened.Header.Get("Location"), base+enterPath+"?pass=")
	if err != nil || opened.StatusCode != 303 || !ok || port == homePort || port == 0 {
		t.Fatalf("opening demo: %v %v, its port %d", opened, err, port)
	}
	// At the app's port without its cookie: home, for a pass.
	if res, err := d.get("GET", base, "/", "", nil); err != nil || res.StatusCode != 303 || res.Header.Get("Location") != home+openPath+"demo" {
		t.Fatalf("demo before its pass: %v %v", res, err)
	}
	entered, err := d.get("GET", base, enterPath+"?pass="+pass, "", nil)
	if err != nil || entered.StatusCode != 303 {
		t.Fatalf("its pass: %v %v", entered, err)
	}
	if again, err := d.get("GET", base, enterPath+"?pass="+pass, "", nil); err != nil || again.StatusCode != 403 {
		t.Fatalf("its pass again: %v %v", again, err)
	}
	var appCookie *http.Cookie
	for _, k := range entered.Cookies() {
		if k.Name == "webapps-device-demo" {
			appCookie = k
		}
	}
	if appCookie == nil || appCookie.Secure || !appCookie.HttpOnly {
		t.Fatalf("its cookie at demo: %v", entered.Cookies())
	}
	approved, err := d.get("GET", base, "/", "", nil)
	if err != nil || approved.StatusCode != 302 || !strings.HasPrefix(approved.Header.Get("Location"), "/apps/demo/#token=") {
		t.Fatalf("approved: %v %v", approved, err)
	}
	if res, err := d.get("GET", base, "/apps/demo/", "", nil); err != nil || res.StatusCode != 200 {
		t.Fatalf("its page: %v %v", res, err)
	}
	token := "Bearer " + strings.TrimPrefix(approved.Header.Get("Location"), "/apps/demo/#token=")
	if res, err := d.get("GET", base, "/apps/other/", "", map[string]string{"Authorization": token}); err != nil || res.StatusCode != 404 {
		t.Fatalf("another app's page: %v %v", res, err)
	}

	// The app's page on the device runs its tasks as on this computer: the
	// turn routes answer it as the app (here: no such runtime, its own list).
	if res, err := d.get("POST", base, "/shell/turns", `{"app":"demo","runtime":"not-installed","prompt":"x"}`, map[string]string{"Authorization": token}); err != nil || res.StatusCode != 400 {
		t.Fatalf("its task on a device: %v %v", res, err)
	}
	if res, err := d.get("GET", base, "/shell/turns", "", map[string]string{"Authorization": token}); err != nil || res.StatusCode != 200 {
		t.Fatalf("its tasks on a device: %v %v", res, err)
	}
	// The device is one directly alone: its cookie, sent through the relay, is
	// no device there.
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://x.test/", nil)
	req.AddCookie(&http.Cookie{Name: deviceCookie, Value: appCookie.Value, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	if d.s.remote.deviceOf(req, "demo", way{origin: "https://x.test"}) != nil {
		t.Fatal("a direct device's cookie through the relay")
	}

	device := *d.device
	device.Timeout = 0
	ws, status := roomsAt(t, &device, "ws"+strings.TrimPrefix(base, "http")+roomsPath, base)
	if status != 101 {
		t.Fatalf("direct room: %d", status)
	}
	// Off: nothing listens; on again, the same ports.
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":false}`, nil); res.StatusCode != 204 {
		t.Fatalf("direct off: %d", res.StatusCode)
	}
	requireRoomClosed(t, ws)
	if n := d.fronts(); n != 0 {
		t.Fatalf("%d still listening, direct off", n)
	}
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":true}`, nil); res.StatusCode != 204 || d.port("demo") != port || d.port(deviceHome) != homePort || d.fronts() != 2 {
		t.Fatalf("direct on again: %d, ports %d %d", res.StatusCode, d.port(deviceHome), d.port("demo"))
	}
	if res, err := d.get("GET", base, "/apps/demo/", "", nil); err != nil || res.StatusCode != 200 {
		t.Fatalf("its page again: %v %v", res, err)
	}
	// What it reaches changed: demo no longer, and its home lists none.
	if res, _ := d.do("PUT", "/shell/remote/devices/"+id, `{"revision":2,"apps":["other"]}`, nil); res.StatusCode != 404 {
		t.Fatalf("an app not installed: %d", res.StatusCode)
	}
	installAnother(t, d.shellEnv, `{"id":"other","name":"Other"}`)
	if res, _ := d.do("PUT", "/shell/remote/devices/"+id, `{"revision":2,"apps":["other"]}`, nil); res.StatusCode != 204 {
		t.Fatalf("changing what it reaches: %d", res.StatusCode)
	}
	if res, err := d.get("GET", base, "/apps/demo/", "", nil); err != nil || res.StatusCode != 303 {
		t.Fatalf("demo, no longer its: %v %v", res, err)
	}
	if res, err := d.get("GET", base, "/shell/apps/demo/state", "", map[string]string{"Authorization": token}); err != nil || res.StatusCode != 401 {
		t.Fatalf("demo's API, no longer its: %v %v", res, err)
	}
	// Forgotten: nothing, at home or at the app.
	if res, _ := d.do("DELETE", "/shell/remote/devices/"+id, `{"revision":3}`, nil); res.StatusCode != 204 {
		t.Fatalf("forgetting: %d", res.StatusCode)
	}
	if res, err := d.get("GET", home, "/", "", nil); err != nil || res.StatusCode != 401 {
		t.Fatalf("its home, forgotten: %v %v", res, err)
	}
}

// Direct listeners take connections from this computer's own kinds of network
// alone: private, link-local, loopback, and a VPN's shared space.
func TestDirectPeer(t *testing.T) {
	for addr, want := range map[string]bool{
		"127.0.0.1:1": true, "[::1]:1": true, "192.168.1.20:1": true, "10.0.0.2:1": true, "172.20.1.1:1": true,
		"169.254.3.4:1": true, "[fe80::1]:1": true, "[fd7a:115c:a1e0::1]:1": true, "100.101.102.103:1": true,
		"8.8.8.8:1": false, "[2001:db8::1]:1": false, "100.128.0.1:1": false, "[::ffff:8.8.8.8]:1": false,
	} {
		a, err := net.ResolveTCPAddr("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		if got := directPeer(a); got != want {
			t.Errorf("%s: %v", addr, got)
		}
	}
}

func TestDirectInstallation(t *testing.T) {
	d := newDirect(t)
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("direct on: %d", res.StatusCode)
	}
	rm := d.s.remote
	old := rm.frontFor("demo")
	if old == 0 {
		t.Fatal("missing initial address")
	}
	replaceFromFile(t, d.shellEnv, "demo")
	if d.port("demo") != 0 || d.fronts() != 1 {
		t.Fatal("old listener stayed open")
	}
	if fresh := rm.frontFor("demo"); fresh == 0 || fresh == old {
		t.Fatalf("new app reused port %d", old)
	}
}

func TestRemoteCancellation(t *testing.T) {
	d := newDirect(t)
	rm := d.s.remote
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatal("direct listener setup")
	}
	rm.mu.Lock()
	rm.devices["d"] = &Device{ID: "d", Approved: true, Added: time.Now(), Seen: time.Now()}
	rm.expireLocked()
	rm.persistFailed = true
	rm.retryLocked()
	rm.mu.Unlock()

	d.stop()
	if rm.frontFor("demo") != 0 {
		t.Error("opened a listener after cancellation")
	}
	<-rm.done
	if err := rm.flushSeen(); err != nil {
		t.Fatal(err)
	}
	rm.switching.Lock()
	rm.syncDirect()
	rm.switching.Unlock()
	if rm.expire != nil || rm.retry != nil {
		t.Error("timer rearmed after shutdown")
	}
	if d.fronts() != 0 || rm.frontFor("demo") != 0 {
		t.Error("opened a listener after shutdown")
	}
}

func TestRemoteShutdownJoinsRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		rm, err := openRemote(&shell{data: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		if err := rm.start(ctx, http.NotFoundHandler()); err != nil {
			t.Fatal(err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		hs := rm.deviceServer(ctx, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			close(entered)
			<-release
		}))
		go hs.Handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(ctx, "GET", "/", nil))
		<-entered
		cancel()
		synctest.Wait()
		select {
		case <-rm.done:
			t.Error("shutdown returned with a device request in flight")
		default:
		}
		if err := rm.waitShutdown(ctx); err == nil {
			t.Error("ignored the drain deadline")
		}
		close(release)
		if err := rm.waitShutdown(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
}
