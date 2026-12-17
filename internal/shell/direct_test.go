package shell

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"slices"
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

func newDirect(t *testing.T) *directEnv { return startDirect(t, false) }

func startDirect(t *testing.T, legacy bool) *directEnv {
	t.Helper()
	e := newShell(t)
	if legacy {
		if err := os.MkdirAll(remoteDir(e.data), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(remoteDir(e.data), "state.json"), []byte(`{"direct":true}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if e.s.remote, err = openRemote(e.s); err != nil {
		t.Fatal(err)
	}
	localDirect(t, e.s.remote)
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

func localDirect(t *testing.T, rm *remote) {
	t.Helper()
	rm.directIP = "127.0.0.1"
	// Ports from one free now, not from directFirstPort, where a shell of the
	// computer's own may listen.
	free, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	rm.directFirst = free.Addr().(*net.TCPAddr).Port //nolint:forcetypeassert // a TCP listener's address
	_ = free.Close()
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
	Joined, On, Direct, DirectTLS bool
	Devices                       []*Device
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
// computer directly: its home by a port of its own, over HTTPS, paired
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
	if !d.view().Direct || !d.view().DirectTLS || homePort < d.s.remote.directFirst || d.port("demo") != 0 || d.fronts() != 1 {
		t.Fatalf("the home's port %d, demo's %d, %d listening", homePort, d.port("demo"), d.fronts())
	}
	home, host := "https://127.0.0.1:"+strconv.Itoa(homePort), "127.0.0.1:"+strconv.Itoa(homePort)

	for _, bad := range []string{`{}`, `{"apps":[]}`, `{"apps":["nope"]}`, `{"apps":["../x"]}`} {
		if res, _ := d.do("POST", "/shell/remote/code", bad, nil); res.StatusCode != 400 && res.StatusCode != 404 {
			t.Fatalf("a code for %s: %d", bad, res.StatusCode)
		}
	}
	res, b := d.do("POST", "/shell/remote/code", `{"apps":["demo"]}`, nil)
	var c struct {
		Code, DirectRoot, DirectCert string
		Links                        []struct{ Way, Link, QR string }
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &c) != nil || len(c.Links) != 1 || c.Links[0].Way != "direct" ||
		c.Links[0].Link != home+pairPath+"?code="+c.Code || !strings.HasPrefix(c.Links[0].QR, "data:image/png;base64,") {
		t.Fatalf("a code: %d %s", res.StatusCode, b)
	}

	// Only the certificate downloaded on the computer can establish trust.
	der, err := base64.StdEncoding.DecodeString(c.DirectCert)
	hash := sha256.Sum256(der)
	root, parseErr := x509.ParseCertificate(der)
	if err != nil || parseErr != nil || hex.EncodeToString(hash[:]) != c.DirectRoot {
		t.Fatal("missing or incorrect Wi-Fi certificate")
	}
	pool := x509.NewCertPool()
	d.device.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}}
	if _, err := d.get("GET", home, "/", "", nil); err == nil {
		t.Fatal("untrusted certificate accepted")
	}
	pool.AddCert(root)
	//nolint:gosec // G402: a TLS 1.2 client verifies the Wi-Fi listener rejects older protocols.
	d.device.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12}}
	if _, err := d.get("GET", home, "/", "", nil); err == nil {
		t.Fatal("accepted a TLS version below 1.3")
	}
	d.device.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13}}
	if res, err := d.get("GET", "http://"+host, "/", "", nil); err == nil && res.StatusCode != 400 {
		t.Fatal("accepted cleartext")
	}
	// Only by this computer's own names: a page elsewhere, by a name of its
	// own that points here, is answered nothing.
	for _, h := range []string{"my-computer.local:" + strconv.Itoa(homePort), "localhost:" + strconv.Itoa(homePort), "evil.example:" + strconv.Itoa(homePort), "a.b.local:" + strconv.Itoa(homePort), "127.0.0.1:1", "8.8.8.8:" + strconv.Itoa(homePort), "127.0.0.1"} {
		if res, err := d.get("GET", home, "/", "", map[string]string{"Host": h}); err != nil || res.StatusCode != 403 {
			t.Fatalf("by %s: %v %v", h, res, err)
		}
	}
	if res, err := d.get("GET", home, "/", "", nil); err != nil || res.StatusCode != 401 {
		t.Fatalf("no device yet: %v %v", res, err)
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
		if k.Name == "__Host-webapps-device" {
			cookie = k
		}
	}
	if cookie == nil || !cookie.Secure || !cookie.HttpOnly {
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
	base := "https://127.0.0.1:" + strconv.Itoa(port)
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
		if k.Name == "__Host-webapps-device-demo" {
			appCookie = k
		}
	}
	if appCookie == nil || !appCookie.Secure || !appCookie.HttpOnly {
		t.Fatalf("its cookie at demo: %v", entered.Cookies())
	}
	approved, err := d.get("GET", base, "/", "", nil)
	if err != nil || approved.StatusCode != 302 || !strings.HasPrefix(approved.Header.Get("Location"), "/apps/demo/#token=") {
		t.Fatalf("approved: %v %v", approved, err)
	}
	if res, err := d.get("GET", base, "/apps/demo/", "", nil); err != nil || res.StatusCode != 200 {
		t.Fatalf("its page: %v %v", res, err)
	} else {
		checkAppPolicy(t, res.Header, base, "frame-ancestors 'self' "+home)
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

// A legacy profile keeps serving its original devices until switched off.
// Its plaintext pairing secrets must not authorize the new encrypted service.
func TestDirectUpgrade(t *testing.T) {
	d := startDirect(t, true)
	rm := d.s.remote
	if v := d.view(); v.DirectTLS || !v.Direct {
		t.Fatal("legacy profile changed before the person opted in")
	}
	addr := "http://127.0.0.1:" + strconv.Itoa(d.port(deviceHome))
	code := rm.newCode(scope{All: true})
	form := url.Values{"code": {code.code}, "name": {"Phone"}}.Encode()
	res, err := d.get("POST", addr, pairPath, form, map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": addr})
	if err != nil || res.StatusCode != 303 || len(res.cookies) != 1 || res.cookies[0].Name != "webapps-device" || res.cookies[0].Secure {
		t.Fatal("existing HTTP pairing unavailable")
	}
	rm.mu.Lock()
	rm.devices["relay"] = &Device{ID: "relay", Revision: 1, Added: time.Now(), Approved: true}
	rm.mu.Unlock()
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":false}`, nil); res.StatusCode != 204 || d.fronts() != 0 {
		t.Fatal("legacy service did not stop")
	}
	off, err := openRemote(d.s)
	if err != nil || off.direct || off.directTLS || len(off.devices) != 2 {
		t.Fatal("lost upgrade warning or device while disabled")
	}
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatal("upgrade failed")
	}
	on, err := openRemote(d.s)
	if err != nil || !on.direct || !on.directTLS || len(on.devices) != 1 || on.devices["relay"] == nil {
		t.Fatal("upgrade did not retire exactly the HTTP devices")
	}
	fresh := rm.newCode(scope{All: true})
	if _, _, err := rm.redeem(fresh.code, "Late request", way{origin: addr, direct: true}); err == nil || !rm.codeLive(fresh.code) {
		t.Fatal("a request on the retired transport consumed a new code")
	}
	if got, err := d.get("GET", addr, "/", "", nil); err == nil && got.StatusCode != 400 {
		t.Fatal("HTTP service still available")
	}
}

func TestDirectPortUnavailable(t *testing.T) {
	d := newDirect(t)
	d.s.remote.directFirst = 65536 // exhaust the port range without binding a real port
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":true}`, nil); res.StatusCode != 500 || d.fronts() != 0 || d.view().Direct {
		t.Fatal("reported direct access without a listener")
	}
}

// A corrupt identity must never lead to a plaintext listener.
func TestDirectRootDamaged(t *testing.T) {
	d := newDirect(t)
	dir := filepath.Join(remoteDir(d.data), "direct-root")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "root-key.pem"), []byte("invalid"), 0600); err != nil {
		t.Fatal(err)
	}
	if res, _ := d.do("PUT", "/shell/remote/direct", `{"on":true}`, nil); res.StatusCode != 500 || d.fronts() != 0 || d.view().Direct {
		t.Fatal("enabled Wi-Fi with damaged credentials")
	}
}

// The two roots and their links have different scopes even when both use TLS.
func TestDirectAndSealedRelay(t *testing.T) {
	r := newRemoteOn(t, newOperatorHub(t), "h1testhost", RemoteConf{Own: true})
	rm := r.s.remote
	r.pairSealed(t, map[string]string{})
	localDirect(t, rm)
	if res, _ := r.do("PUT", "/shell/remote/direct", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatal("direct access failed")
	}
	v, _ := r.s.remoteView()
	if v["sealedRelay"] != true || v["directTLS"] != true {
		t.Fatal("incorrect device transport status")
	}
	res, body := r.do("POST", "/shell/remote/code", `{"apps":["demo"]}`, nil)
	var c struct {
		Root, DirectRoot string
		Links            []struct{ Way, Link string }
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(body), &c) != nil || len(c.Links) != 2 ||
		c.Root != rm.own.Fingerprint() || c.DirectRoot != rm.wifi.Fingerprint() || c.Root == c.DirectRoot ||
		c.Links[0].Way != "relay" || !strings.HasPrefix(c.Links[0].Link, "https://pair."+zone+"/#r=") ||
		c.Links[1].Way != "direct" || !strings.HasPrefix(c.Links[1].Link, "https://127.0.0.1:") {
		t.Fatal("direct and relay identities crossed")
	}
	pairRootFits(t, c.Links[0].Link)
	if status, _, _ := r.home("GET", "/", "", nil); status != 200 {
		t.Fatal("enabling direct access invalidated a relay pairing")
	}
	// Losing a local address must not prevent a device using the relay.
	rm.directIP = "unavailable"
	code, link := r.code()
	if !strings.HasPrefix(link, "https://pair."+zone+"/#r=") {
		t.Fatal("lost the sealed relay when the network changed")
	}
	if res, _ := r.do("PUT", "/shell/remote/direct", `{"on":false}`, nil); res.StatusCode != 204 || rm.codeLive(code) {
		t.Fatal("a code survived the transport change")
	}
}

// pairRootFits: the gateway's pairing page (Indre's pair.js) offers a root
// only as one vouching for the shell the link goes to alone, and no other
// site: a critical limit to that host's names, and no IP address of either
// family. The root in a relay link is one.
func pairRootFits(t *testing.T, link string) {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	fragment, err := url.ParseQuery(u.EscapedFragment())
	if err != nil {
		t.Fatal(err)
	}
	der, err := base64.RawURLEncoding.DecodeString(fragment.Get("r"))
	if err != nil {
		t.Fatal(err)
	}
	root, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	next, err := url.Parse(fragment.Get("n"))
	if err != nil {
		t.Fatal(err)
	}
	_, scope, _ := strings.Cut(next.Hostname(), ".")
	var excluded []string
	for _, r := range root.ExcludedIPRanges {
		excluded = append(excluded, r.String())
	}
	others := len(root.ExcludedDNSDomains) + len(root.PermittedIPRanges) + len(root.PermittedEmailAddresses) +
		len(root.ExcludedEmailAddresses) + len(root.PermittedURIDomains) + len(root.ExcludedURIDomains)
	if !root.PermittedDNSDomainsCritical || !slices.Equal(root.PermittedDNSDomains, []string{scope}) || others != 0 ||
		!slices.Equal(excluded, []string{"0.0.0.0/0", "::/0"}) {
		t.Fatalf("the pairing page would refuse the root for %s: %v %v %v", scope, root.PermittedDNSDomains, excluded, others)
	}
}

func TestDirectRootScope(t *testing.T) {
	dir := t.TempDir()
	name := "computer.local"
	ip := netip.MustParseAddr("192.168.1.15")
	ip6 := netip.MustParseAddr("fd01::2")
	load := func(ips ...netip.Addr) *ownRoot {
		t.Helper()
		o, err := loadWiFiRoot(dir, name, ips)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	o := load(ip, ip6)
	if load(ip, ip6).Fingerprint() != o.Fingerprint() {
		t.Fatal("a restart changed the direct identity")
	}
	roots := x509.NewCertPool()
	roots.AddCert(o.root)
	verify := func(name string) error {
		t.Helper()
		leaf, err := o.cert(name)
		if err != nil {
			t.Fatal(err)
		}
		if len(leaf.Leaf.IPAddresses) != 0 && (leaf.Leaf.Subject.CommonName != "" || len(leaf.Leaf.DNSNames) != 0) {
			t.Fatal("an IP identity must not be interpreted as a DNS name by OpenSSL")
		}
		chain := x509.NewCertPool()
		chain.AddCert(o.inter)
		_, err = leaf.Leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: chain, DNSName: name})
		return err
	}
	for _, host := range []string{name, ip.String(), ip6.String()} {
		if err := verify(host); err != nil {
			t.Fatalf("%s: %v", host, err)
		}
	}
	local := net.TCPAddrFromAddrPort(netip.AddrPortFrom(ip, 1))
	if o.directName(local, "") != ip.String() || o.directName(local, name) != name || o.directName(local, "other.local") != "" {
		t.Fatal("incorrect socket name or SNI binding")
	}
	// Even a leaf issued in violation of the signing policy must fail
	// verification by the device. The actual CA constraints stay unchanged.
	for _, host := range []string{"other.local", "app.computer.local", "example.test", "192.168.1.16", "fd01::3", "192.0.2.5", "2001:db8::1"} {
		if _, err := o.cert(host); err == nil {
			t.Fatalf("issued for %s", host)
		}
		if a, err := netip.ParseAddr(host); err == nil {
			o.addresses = append(o.addresses, a)
		} else {
			o.scope = host
		}
		if err := verify(host); err == nil {
			t.Fatalf("verified outside the direct scope: %s", host)
		}
	}
	next := load(ip)
	if next.Fingerprint() == o.Fingerprint() || len(next.root.ExcludedIPRanges) != 1 || next.root.ExcludedIPRanges[0].String() != "::/0" {
		t.Fatal("address changes did not constrain the new root")
	}
	for _, invalid := range []struct {
		name string
		ips  []netip.Addr
	}{
		{"a.b.local", []netip.Addr{ip}}, {"outside.test", []netip.Addr{ip}}, {name, nil}, {name, []netip.Addr{netip.MustParseAddr("203.0.113.1")}},
	} {
		if _, err := loadWiFiRoot(dir, invalid.name, invalid.ips); err == nil {
			t.Fatalf("accepted %s %v", invalid.name, invalid.ips)
		}
	}
}
