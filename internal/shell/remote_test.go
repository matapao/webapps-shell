package shell

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"html"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

const (
	zone       = "zone.example.test"                                      // the gateway's, for random names
	remoteName = "aaaaaaaaaaaaaaaaaaaaaaaaaah1testhost.zone.example.test" // the app "demo"'s random name
	deviceName = "cccccccccccccccccccccccccch1testhost.zone.example.test" // the devices' home's
	aiName     = "bbbbbbbbbbbbbbbbbbbbbbbbbbh1testhost.zone.example.test" // the connector's, for AI chats
	homeName   = "home.example.test"                                      // the public home, a fixed name
	pubName    = "pub.example.test"                                       // the public app "other"
)

func grantDemoDevice(rm *remote) way {
	rm.names["demo"] = remoteName
	digest := sha256.Sum256([]byte("fixture"))
	rm.devices["phone"] = &Device{ID: "phone", Keys: map[string]string{"demo": hex.EncodeToString(digest[:])},
		Approved: true, Added: time.Now(), savedSeen: time.Now(), Apps: []string{"demo", "other"}, Revision: 1}
	return way{origin: "https://" + remoteName}
}

func TestDeviceAppDispatch(t *testing.T) {
	s := &shell{data: t.TempDir(), addr: "127.0.0.1:1", token: "fixture"}
	rm, err := openRemote(s)
	if err != nil {
		t.Fatal(err)
	}
	wy := grantDemoDevice(rm)
	const api = "/shell/apps/demo/state"
	for _, test := range []struct {
		path, token, origin, forwarded string
		status                         int
	}{
		{"/apps/%64emo/", "", "", "/apps/demo/", 204},
		{roomsModule, "other", wy.origin, roomsModule, 204},
		{roomsPath, "", wy.origin, roomsPath, 204},
		{roomsPath, "", "https://" + pubName, "", 403},
		{api, "", wy.origin, "", 401},
		{api, "other", wy.origin, "", 401},
		{api, "demo", wy.origin, api, 204},
	} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, wy.origin+test.path, nil)
		r.Header.Set("Cookie", deviceCookie+"=phone.fixture")
		if test.origin != "" {
			r.Header.Set("Origin", test.origin)
		}
		if test.token != "" {
			r.Header.Set("Authorization", "Bearer "+rm.deviceToken("phone", test.token, false))
		}
		if test.forwarded == roomsPath {
			c, peer := net.Pipe()
			t.Cleanup(func() {
				_ = c.Close()
				_ = peer.Close()
			})
			r = r.WithContext(context.WithValue(r.Context(), connKey{}, c))
			r.Header.Set("Upgrade", "example, websocket")
		}
		w := httptest.NewRecorder()
		rm.serveApp(w, r, http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
			var auth string
			if test.path == api {
				auth = "Bearer " + s.appToken("demo")
			}
			if q.URL.EscapedPath() != test.forwarded || q.Header.Get("Authorization") != auth || q.Header.Get("Cookie") != "" {
				t.Errorf("%s: wrong path or credentials at the local handler", test.path)
			}
			if test.forwarded == roomsPath && rm.live["phone"] != 1 {
				t.Error("room lost its device before the socket closed")
			}
			w.WriteHeader(204)
		}), "demo", wy)
		if w.Code != test.status || len(rm.conns) != 0 {
			t.Errorf("%s: status %d, want %d, tracked sockets %d", test.path, w.Code, test.status, len(rm.conns))
		}
	}
}

// An app has a cookie of its own. If the browser loses that cookie, home
// can still issue passes, so following the old redirect would never end.
func TestDeviceAppLaunch(t *testing.T) {
	r := newRemote(t)
	code, _ := r.code()
	if r.pair(code) != http.StatusSeeOther {
		t.Fatal("pair")
	}
	r.approve()
	st, _, head := r.home("HEAD", openPath+"demo", "", nil)
	if st != 303 || head.Get("Location") != "https://"+remoteName+launchPath || head.Get("Set-Cookie") != "" {
		t.Fatal("connection check should only point at the app address")
	}
	if st, b, h := r.get("HEAD", launchPath, "", nil); st != 204 || b != "" || h.Get("Set-Cookie") != "" || h.Get("Location") != "" {
		t.Fatal("connection check issued credentials")
	}
	if st, _, h := r.home("HEAD", openPath+"other", "", nil); st != 404 || h.Get("Location") != "" {
		t.Fatal("connection check disclosed another app")
	}
	st, _, opened := r.home("GET", openPath+"demo", "", nil)
	link, err := url.Parse(opened.Get("Location"))
	if st != 303 || err != nil || link.Host != remoteName || opened.Get("Content-Security-Policy") != "frame-ancestors 'self'" {
		t.Fatal("home could not frame its app launch")
	}
	st, _, entered := r.get("GET", link.RequestURI(), "", nil)
	check := entered.Get("Location")
	const frame = "frame-ancestors 'self' https://" + deviceName
	if st != 303 || check == "" || check == "/" || entered.Get("Content-Security-Policy") != frame {
		t.Fatal("pass did not lead to a framed cookie check")
	}
	if st, _, h := r.get("GET", check, "", nil); st != 302 || !strings.HasPrefix(h.Get("Location"), "/apps/demo/#token=") {
		t.Fatal("app cookie did not open the app")
	}
	r.device.Jar.SetCookies(link, []*http.Cookie{{Name: deviceCookie, Path: "/", MaxAge: -1,
		Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}})
	st, body, h := r.get("GET", check, "", nil)
	if st != 401 || h.Get("Location") != "" || !strings.Contains(h.Get("Content-Security-Policy"), frame) ||
		!strings.Contains(body, "Retry") || strings.Contains(body, "#token=") || strings.Contains(body, "pass=") {
		t.Fatal("missing app cookie must stop in the frame without a new pass or token")
	}
	if r.open("demo") != remoteName {
		t.Fatal("retry lost the pairing")
	}
}

func TestRepairedBrowserConnection(t *testing.T) {
	s := &shell{data: t.TempDir(), addr: "127.0.0.1:1", token: "fixture"}
	rm, err := openRemote(s)
	if err != nil {
		t.Fatal(err)
	}
	wy := grantDemoDevice(rm)
	rm.names[deviceHome] = deviceName
	d := rm.devices["phone"]
	d.Keys[deviceHome] = d.Keys["demo"]
	c, peer := net.Pipe()
	defer func() { _ = c.Close(); _ = peer.Close() }()
	rm.conns[c] = "previous"
	ctx := context.WithValue(t.Context(), connKey{}, c)
	for _, home := range []bool{true, false} {
		target := wy.origin + launchPath
		if home {
			target = "https://" + deviceName + "/"
		}
		req := httptest.NewRequestWithContext(ctx, "GET", target, nil)
		req.Header.Set("Cookie", deviceCookie+"=phone.fixture")
		w := httptest.NewRecorder()
		if home {
			rm.serveHome(w, req, way{origin: "https://" + deviceName})
		} else {
			rm.serveApp(w, req, http.NotFoundHandler(), "demo", wy)
		}
		if w.Code != 421 || w.Header().Get("Location") != "" || rm.conns[c] != "previous" {
			t.Fatal("a reused connection must not switch devices or start another sign-in")
		}
	}
}

func (e *shellEnv) writeOnDevice(method, path, body string, withdraw bool, want int) string {
	e.t.Helper()
	rm := e.s.remote
	wy := way{origin: "https://" + remoteName}
	input := revokeBody{strings.NewReader(body), func() {
		if withdraw {
			rm.mu.Lock()
			rm.devices["phone"].Revision++
			rm.mu.Unlock()
			withdraw = false
		}
	}}
	r := httptest.NewRequestWithContext(e.t.Context(), method, wy.origin+path, input)
	r.Header.Set("Cookie", deviceCookie+"=phone.fixture")
	r.Header.Set("Origin", wy.origin)
	r.Header.Set("Authorization", "Bearer "+rm.deviceToken("phone", "demo", false))
	if method == "PUT" {
		r.Header.Set("If-Match", documentETag([]byte("null")))
	}
	w := httptest.NewRecorder()
	rm.serveApp(w, r, e.h, "demo", wy)
	if w.Code != want {
		e.t.Errorf("%s returned %d, want %d", path, w.Code, want)
	}
	return w.Body.String()
}

func TestDeviceWritesRequireCurrentGrant(t *testing.T) {
	e := newShell(t)
	grantDemoDevice(e.s.remote)
	const state = "/shell/apps/demo/state"
	e.writeOnDevice("PUT", state, `{"value":1}`, true, 404)
	e.writeOnDevice("PUT", state, `{"value":2}`, false, 204)

	const file = "/shell/folders/demo/work?op=write&path=note"
	e.writeOnDevice("POST", file, "original", false, 204)
	e.writeOnDevice("POST", file, "replacement", true, 404)
	if _, body := e.do("GET", "/shell/folders/demo/work?op=read&path=note", "", nil); body != "original" {
		t.Error("a withdrawn device replaced a file")
	}

	const path = "/shell/connections"
	const spec = `{"app":"demo","id":"test","kind":"http","base_url":"http://127.0.0.1:9"}`
	e.writeOnDevice("POST", path, spec, true, 404)
	if own, _ := e.s.registry.forApp("demo"); len(own) != 0 {
		t.Error("a withdrawn device registered a connection")
	}
	e.writeOnDevice("POST", path, spec, false, 200)
	before, _ := e.s.registry.forApp("demo")
	for _, action := range []string{"meta", "headers", "inputs"} {
		e.writeOnDevice("POST", path+"/demo/test/"+action, `{"`+action+`":{"key":"value"}}`, true, 404)
	}
	if own, _ := e.s.registry.forApp("demo"); len(before) != 1 || len(own) != 1 || own[0].Revision != before[0].Revision {
		t.Error("a withdrawn device changed its app's connection")
	}
}

func TestDeviceAppGrantChangesDuringRead(t *testing.T) {
	e := newShell(t)
	grantDemoDevice(e.s.remote)
	post := func(path, body string, withdraw bool, want int) string {
		t.Helper()
		return e.writeOnDevice("POST", path, body, withdraw, want)
	}
	const path = "/shell/apps/demo/resources"
	var allocation struct{ ID string }
	b := post(path, `{"kind":"connector","name":"work","target":"demo_send"}`, false, 201)
	if json.Unmarshal([]byte(b), &allocation) != nil || allocation.ID == "" {
		t.Fatal("approved device could not allocate a connector")
	}
	post(path, `{"kind":"connector","name":"other","target":"demo_send"}`, true, 404)
	scope := e.s.resourceScope("demo")
	if len(e.s.resources.List(scope)) != 1 {
		t.Error("changed grant allocated a second instance")
	}
	// An empty prompt and an absent address must never reach a runtime or service.
	post("/shell/turns", `{"app":"demo","prompt":""}`, true, 404)
	post("/shell/apps/demo/https/absent", "body", true, 404)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tr := &turn{ID: "turn-test", spec: turnSpec{App: "demo"}, cancel: cancel,
		calls: map[string]chan funcAnswer{"turn-test-c1": make(chan funcAnswer, 1)}}
	e.s.turns.mu.Lock()
	e.s.turns.byID[tr.ID] = tr
	e.s.turns.mu.Unlock()
	post("/shell/turns/answer", `{"id":"turn-test-c1","result":"yes"}`, true, 404)
	post("/shell/turns/stop", `{"turn":"turn-test"}`, true, 404)
	if tr.calls["turn-test-c1"] == nil || ctx.Err() != nil {
		t.Fatal("changed grant affected a running turn")
	}

	n := e.s.g.Node("demo_send")
	req, err := e.s.g.Plan(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Origin = &graph.Origin{App: "demo", Turn: tr.ID, Installation: scope.Installation, Instance: allocation.ID}
	h, ok := e.s.srv.Held(e.s.srv.Start(n, req, "").ID)
	if !ok || h.Waiting == "" {
		t.Fatal("instance call was not held")
	}
	post("/boxes/"+h.Waiting+"/approve", "{}", true, 401)
	if it, ok := e.s.srv.ItemOf(h.Waiting, "demo"); !ok || it.Status != "pending" {
		t.Fatal("an expired grant decided a pending call")
	}
	post("/boxes/"+h.Waiting+"/reject", "{}", false, 200)
}

// remoteEnv is a shell joined to a hub on 127.0.0.1, with a gateway in front,
// and a device's browser that reaches the gateway by any name.
type remoteEnv struct {
	*shellEnv
	device   *http.Client
	homeHost string
	// control: a chat's client of the control edge, which serves the
	// connector alone (newRemoteControl), trusting public roots alone.
	control *http.Client
	// dataEdge opens a data edge with conf on the hub, as its NATS user, and
	// is a device's client of it.
	dataEdge func(conf transport.GatewayConf) *http.Client
}

// The product's connector domain is independent of the hub and device domain.
const controlZone = "connect.product.example"

func newRemote(t *testing.T) *remoteEnv {
	t.Helper()
	return newRemoteOn(t, newOperatorHub(t), "h1testhost", RemoteConf{})
}

// newRemoteControl is newRemote with the connector on the control channel: a
// control edge of its own in front of it, its NATS user allowed control
// streams alone, the data edge's user data streams alone, as the hub would
// have them; the shell enrolled with control streams; no connector name yet.
func newRemoteControl(t *testing.T) *remoteEnv {
	t.Helper()
	return newRemoteOn(t, newOperatorHub(t), "h1testhost", RemoteConf{Control: true})
}

func newRemoteOn(t *testing.T, h *operatorHub, host string, rc RemoteConf) *remoteEnv {
	t.Helper()
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	if err := os.WriteFile(filepath.Join(e.data, "apps", "other", "index.html"), []byte("<p>other</p>"), 0o600); err != nil {
		t.Fatal(err)
	}

	// A certificate for the name, and a device that trusts it.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), DNSNames: []string{"*." + zone, homeName, pubName, "*." + controlZone},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	rc.Hub, rc.Home = h.url, homeName
	if rc.Public == nil {
		rc.Public = map[string]string{pubName: "other"}
	}
	rc.Zone = zone
	if rc.Own {
		rc.Zone, rc.Pair = "d."+zone, "pair."+zone
	}
	if rc.Control {
		rc.ConnZone = strings.ToUpper(controlZone) // enrollments may spell DNS names in mixed case
	}
	conf, err := RemoteJoin(e.data, rc, h.hostCreds(t, host), h.caFile)
	if err != nil || conf.Host != host {
		t.Fatalf("join: %v", err)
	}
	if e.s.remote, err = openRemote(e.s); err != nil {
		t.Fatal(err)
	}
	// Names as the shell makes them, known here: the devices' home's, as the
	// first code is made, demo's, as a device first opens it, and the
	// connector's, as the first AI chat is added.
	if rc.Own {
		e.s.remote.nameLocked(deviceHome)
	} else {
		e.s.remote.names["demo"], e.s.remote.names[deviceHome] = remoteName, deviceName
	}
	if !rc.Control {
		e.s.remote.conn = aiName
	}
	homeHost := e.s.remote.names[deviceHome]
	cert := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	e.s.remote.tls = &tls.Config{Certificates: []tls.Certificate{*cert}, MinVersion: tls.VersionTLS12}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-e.s.remote.done })
	if err := e.s.remote.start(ctx, e.h); err != nil {
		t.Fatal(err)
	}

	gw := h.connect(t, "gateway")
	pub, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	data := transport.GatewayConf{Routes: map[string]string{homeName: host, pubName: host},
		Zone: rc.Zone, Pair: rc.Pair, Cert: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return cert, nil }}
	if rc.Own {
		delete(data.Routes, pubName)
		data.Edge = map[string]string{pubName: host}
		data.ConnZone = zone
	}
	go func() { _ = transport.Gateway(ctx, pub, gw, data) }()

	var chat *http.Client
	if rc.Control {
		cgw := h.connect(t, "control-gateway")
		edge, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			_ = transport.Gateway(ctx, edge, cgw, transport.GatewayConf{Control: true, ConnZone: controlZone,
				Cert: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return cert, nil }})
		}()
		chat = &http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}, ForceAttemptHTTP2: true,
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", edge.Addr().String())
			},
		}}
		t.Cleanup(chat.CloseIdleConnections)
	}

	jar, _ := cookiejar.New(nil)
	device := &http.Client{Jar: jar, Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse // the test follows what it means to
	}, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13},
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", pub.Addr().String())
		},
	}}
	t.Cleanup(device.CloseIdleConnections)
	dataEdge := func(conf transport.GatewayConf) *http.Client {
		nc := h.connect(t, "gateway")
		l, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		conf.Cert = func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return cert, nil }
		go func() { _ = transport.Gateway(ctx, l, nc, conf) }()
		c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", l.Addr().String())
			},
		}}
		t.Cleanup(c.CloseIdleConnections)
		return c
	}
	return &remoteEnv{shellEnv: e, homeHost: homeHost, device: device, control: chat, dataEdge: dataEdge}
}

// at is what the device gets at https://name+path, with the Host and other
// headers given.
func (r *remoteEnv) at(name, method, path, body string, header map[string]string) (int, string, http.Header) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, "https://"+name+path, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	for k, v := range header {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	res, err := r.device.Do(req)
	if err != nil {
		r.t.Fatalf("%s %s%s: %v", method, name, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

// get is what the device gets at demo's name.
func (r *remoteEnv) get(method, path, body string, header map[string]string) (int, string, http.Header) {
	r.t.Helper()
	return r.at(remoteName, method, path, body, header)
}

// home is what the device gets at its home.
func (r *remoteEnv) home(method, path, body string, header map[string]string) (int, string, http.Header) {
	r.t.Helper()
	return r.at(r.homeHost, method, path, body, header)
}

// code is a one-time code for a device that reaches demo, and its link.
func (r *remoteEnv) code() (code, link string) {
	r.t.Helper()
	res, b := r.do("POST", "/shell/remote/code", `{"apps":["demo"]}`, nil)
	var c struct {
		Code  string
		Links []struct{ Way, Link, QR string }
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &c) != nil || len(c.Links) != 1 || c.Links[0].Way != "relay" ||
		!strings.HasPrefix(c.Links[0].QR, "data:image/png;base64,") {
		r.t.Fatalf("a code: %d %s", res.StatusCode, b)
	}
	return c.Code, c.Links[0].Link
}

func (r *remoteEnv) pair(code string) int {
	r.t.Helper()
	st, _, _ := r.home("POST", pairPath, url.Values{"code": {code}, "name": {"Tablet"}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://" + r.homeHost})
	return st
}

// open opens app from the device's home: its pass, taken at the app's own
// name, which it returns ("" if the home gave none).
func (r *remoteEnv) open(app string) string {
	r.t.Helper()
	st, _, h := r.home("GET", openPath+app, "", nil)
	u, err := url.Parse(h.Get("Location"))
	if st != 303 || err != nil || u.Scheme != "https" || u.Path != enterPath {
		return ""
	}
	if st, _, _ := r.at(u.Host, "GET", u.RequestURI(), "", nil); st != 303 {
		r.t.Fatalf("the pass to %s: %d", app, st)
	}
	return u.Host
}

// seat is the token the shell's page at the device's home asks its API with,
// as the home gives it to its page.
func (r *remoteEnv) seat() map[string]string {
	r.t.Helper()
	st, b, h := r.home("GET", "/shell/seat", "", nil)
	var got struct {
		Seat, Token string
	}
	if st != 200 || json.Unmarshal([]byte(b), &got) != nil || got.Seat != "device" || len(got.Token) != 64 ||
		h.Get("Cross-Origin-Resource-Policy") != "same-origin" {
		r.t.Fatalf("its seat: %d %s %v", st, b, h)
	}
	return map[string]string{"Authorization": "Bearer " + got.Token}
}

// seatApps are the ids of the apps the device's page at its home lists, each
// with its address there.
func (r *remoteEnv) seatApps() []string {
	r.t.Helper()
	st, b, _ := r.home("GET", "/shell/apps", "", r.seat())
	var got struct {
		Apps []struct{ ID, URL, Icon string }
	}
	if st != 200 || json.Unmarshal([]byte(b), &got) != nil {
		r.t.Fatalf("its apps: %d %s", st, b)
	}
	ids := []string{}
	for _, a := range got.Apps {
		if a.URL != "https://"+r.homeHost+openPath+a.ID {
			r.t.Fatalf("%s opens at %s", a.ID, a.URL)
		}
		ids = append(ids, a.ID)
	}
	return ids
}

// approve approves the one waiting device.
func (r *remoteEnv) approve() string {
	r.t.Helper()
	r.s.remote.mu.Lock()
	var id string
	for k, d := range r.s.remote.devices {
		if !d.Approved {
			id = k
		}
	}
	r.s.remote.mu.Unlock()
	if res, _ := r.do("POST", "/shell/remote/devices/"+id+"/approve", `{"revision":1,"code":"`+r.s.remote.confirmCode(id)+`"}`, nil); res.StatusCode != 204 {
		r.t.Fatalf("approving: %d", res.StatusCode)
	}
	return id
}

// A device reaches this computer only once it has used a one-time code and
// the person has approved it; then its home lists the apps it may open, and
// each is the app's own page at the app's own name, and nothing more: no
// other app, not the shell's page or its MCP.
func TestRemoteDevice(t *testing.T) {
	r := newRemote(t)

	if st, b, h := r.home("GET", "/", "", nil); st != 401 || !strings.Contains(b, "Scan the code") || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("no device yet: %d %s %v", st, b, h)
	}
	if res, _ := r.do("POST", "/shell/remote/code", `{"all":true}`, r.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app making a code: %d", res.StatusCode)
	}
	code, link := r.code()
	if link != "https://"+deviceName+pairPath+"?code="+code {
		t.Fatalf("link %s", link)
	}
	// Its pages keep the Origin a form's POST sends (no-referrer makes it null).
	if _, _, h := r.home("GET", pairPath, "", nil); h.Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("referrer policy %q", h.Get("Referrer-Policy"))
	}
	// Without the live code, the page doesn't name this computer.
	for _, q := range []string{"", "?code=AAAAAAAA"} {
		if st, b, _ := r.home("GET", pairPath+q, "", nil); st != 200 || strings.Contains(b, "<strong>") ||
			!strings.Contains(b, "Connect this device, with") {
			t.Fatalf("the page without the code%s: %d %s", q, st, b)
		}
	}
	// The link shows the code; only the person's tap uses it. It says what it
	// connects to: this computer, by its name.
	if st, b, _ := r.home("GET", pairPath+"?code="+code, "", map[string]string{"Accept-Language": "nb-NO"}); st != 200 || !strings.Contains(b, `value="`+code+`"`) ||
		!strings.Contains(b, "Koble til") || !strings.Contains(b, "<strong>"+html.EscapeString(r.s.namer.Name())+"</strong>") {
		t.Fatalf("the code's page: %d %s", st, b)
	}
	// Pairing is at the home alone.
	if st, _, _ := r.get("POST", pairPath, url.Values{"code": {code}, "name": {"x"}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://" + remoteName}); st != 401 {
		t.Fatalf("pairing at an app's name: %d", st)
	}
	// The device names itself as the person calls it.
	if st, _, _ := r.home("POST", pairPath, url.Values{"code": {code}, "name": {"  Kari's   <b>tablet</b> "}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://" + deviceName}); st != 303 {
		t.Fatalf("pairing: %d", st)
	}
	// Waiting, it shows its name and the code the person enters on this computer.
	if st, b, _ := r.home("GET", "/", "", nil); st != 403 || !strings.Contains(b, "enter this code") || !strings.Contains(b, "Kari&#39;s &lt;b&gt;tablet&lt;/b&gt;") {
		t.Fatalf("paired, waiting: %d %s", st, b)
	}
	if st := r.pair(code); st != 403 {
		t.Fatalf("a code used again: %d", st)
	}

	res, b := r.do("GET", "/shell/remote", "", nil)
	var got struct {
		Joined  bool
		Host    string
		Code    string
		Devices []*Device
	}
	_ = json.Unmarshal([]byte(b), &got)
	if res.StatusCode != 200 || !got.Joined || got.Host != "h1testhost" || strings.Contains(b, `"hash":"`) || strings.Contains(b, `"keys"`) {
		t.Fatalf("the person's view: %d %s", res.StatusCode, b)
	}
	if len(got.Devices) != 1 || got.Code != "" || got.Devices[0].Approved || got.Devices[0].Label != "Kari's <b>tablet</b>" ||
		got.Devices[0].All || len(got.Devices[0].Apps) != 1 || got.Devices[0].Apps[0] != "demo" {
		t.Fatalf("no waiting device, or the used code still live: %s", b)
	}
	dev := got.Devices[0]
	confirm := r.s.remote.confirmCode(dev.ID)
	if _, page, _ := r.home("GET", "/", "", nil); !strings.Contains(page, `<p class="confirm">`+confirm+`</p>`) {
		t.Fatalf("the waiting page doesn't show %s: %s", confirm, page)
	}
	if res, _ := r.do("GET", "/shell/remote", "", r.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app reading the devices: %d", res.StatusCode)
	}
	body := `{"code":"` + confirm + `"}`
	if res, _ := r.do("POST", "/shell/remote/devices/"+dev.ID+"/approve", body, r.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app approving a device: %d", res.StatusCode)
	}
	// Approving takes the code the device shows; no code, or another, approves nothing.
	for _, wrong := range []string{`{}`, `{"code":""}`, `{"code":"000 000 0"}`, `{"code":"` + r.s.remote.confirmCode("other") + `1"}`} {
		if res, _ := r.do("POST", "/shell/remote/devices/"+dev.ID+"/approve", wrong, nil); res.StatusCode != 403 && res.StatusCode != 400 {
			t.Fatalf("approving with %s: %d", wrong, res.StatusCode)
		}
	}
	if st, _, _ := r.home("GET", "/", "", nil); st != 403 {
		t.Fatalf("approved by a wrong code: %d", st)
	}
	if st, _, _ := r.home("GET", openPath+"demo", "", nil); st != 403 {
		t.Fatalf("opening an app, waiting: %d", st)
	}
	if res, _ := r.do("POST", "/shell/remote/devices/"+dev.ID+"/approve", `{"revision":1,"code":"`+strings.ReplaceAll(confirm, " ", "")+`"}`, nil); res.StatusCode != 204 {
		t.Fatalf("approving: %d", res.StatusCode)
	}

	// Approved: its home is the shell's own page, which lists the app it may
	// open, and no other.
	if st, b, h := r.home("GET", "/", "", nil); st != 200 || !strings.Contains(b, `src="/shell/js/shell.js"`) ||
		h.Get("Content-Security-Policy") != "frame-ancestors 'none'" {
		t.Fatalf("its home: %d %s %v", st, b, h)
	}
	if got := r.seatApps(); !slices.Equal(got, []string{"demo"}) {
		t.Fatalf("its apps: %v", got)
	}
	if st, _, h := r.home("GET", openPath+"other", "", nil); st != 303 || h.Get("Location") != "/" {
		t.Fatalf("opening an app it may not: %d %v", st, h)
	}
	// At the app's name without its cookie there: home, for a pass.
	if st, _, h := r.get("GET", "/", "", nil); st != 303 || h.Get("Location") != "https://"+deviceName+openPath+"demo" {
		t.Fatalf("the app before its pass: %d %v", st, h)
	}
	for _, bad := range []string{"", "?pass=", "?pass=nope"} {
		if st, _, _ := r.get("GET", enterPath+bad, "", nil); st != 403 {
			t.Fatalf("a pass %q: %d", bad, st)
		}
	}
	// A pass is for its app alone, once.
	_, _, h := r.home("GET", openPath+"demo", "", nil)
	pass := h.Get("Location")[len("https://"+remoteName+enterPath):]
	if st, _, _ := r.at(pubName, "GET", enterPath+pass, "", nil); st == 303 {
		t.Fatalf("its pass at another name: %d", st)
	}
	if st, _, _ := r.get("GET", enterPath+pass, "", nil); st != 303 {
		t.Fatalf("its pass: %d", st)
	}
	if st, _, _ := r.get("GET", enterPath+pass, "", nil); st != 403 {
		t.Fatalf("its pass again: %d", st)
	}

	// The app's page, with the device's token, and its API, as its own page
	// has them.
	st, _, h := r.get("GET", "/", "", nil)
	loc, ok := strings.CutPrefix(h.Get("Location"), "/apps/demo/#token=")
	if st != 302 || !ok || len(loc) != 64 {
		t.Fatalf("its page's address: %d %q", st, h.Get("Location"))
	}
	token := map[string]string{"Authorization": "Bearer " + loc}
	if st, b, h := r.get("GET", "/apps/demo/", "", nil); st != 200 || b != "<p>demo</p>" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("its page: %d %q %v", st, b, h)
	} else {
		checkAppPolicy(t, h, "https://"+remoteName, "frame-ancestors 'self' https://"+deviceName)
	}
	// Browser imports send the app cookie, but cannot set an Authorization header.
	for _, module := range []string{actionsModule, resourcesModule, wiresModule} {
		for _, method := range []string{"GET", "HEAD"} {
			status, body, headers := r.get(method, module, "", map[string]string{"Origin": "https://" + remoteName})
			if status != 200 || !strings.HasPrefix(headers.Get("Content-Type"), "text/javascript") || (body != "") != (method == "GET") {
				t.Fatalf("%s %s: status %d, %d bytes", method, module, status, len(body))
			}
			checkAppPolicy(t, headers, "https://"+remoteName, "frame-ancestors 'self' https://"+deviceName)
		}
	}
	if st, _, _ := r.get("GET", actionsModule, "", map[string]string{"Origin": "https://" + deviceName}); st != 403 {
		t.Fatalf("another origin imported the app module: %d", st)
	}
	if st, _, _ := r.get("POST", actionsModule, "", nil); st != 401 {
		t.Fatalf("module write bypassed authentication: %d", st)
	}
	for _, p := range []string{wiresPath, actionsModule + "/extra", "/.webapps/%61ctions.js", "/.webapps/unknown.js"} {
		if st, _, _ := r.get("GET", p, "", nil); st != 401 {
			t.Fatalf("treated %s as an app module: %d", p, st)
		}
	}
	if st, _, _ := r.get("GET", wiresPath, "", token); st != 403 {
		t.Fatalf("device reached a local wire: %d", st)
	}
	st, _, h = r.get("GET", "/shell/apps/demo/state", "", token)
	if st != 200 || h.Get("ETag") == "" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("its document: %d %v", st, h)
	}
	if st, _, _ := r.get("PUT", "/shell/apps/demo/state", `{"n":1}`, map[string]string{"If-Match": h.Get("ETag"), "Origin": "https://" + remoteName, "Authorization": token["Authorization"]}); st != 204 {
		t.Fatalf("its document saved: %d", st)
	}
	// Another site's link or page, which the device's cookie goes with, has no
	// token: the API answers it nothing.
	for _, bad := range []string{"", "Bearer " + r.s.appToken("demo"), "Bearer " + r.s.token, "Bearer remote", "Bearer " + r.s.remote.deviceToken(dev.ID, "other", false), "Bearer " + r.s.remote.deviceToken(dev.ID, "demo", true)} {
		if st, _, _ := r.get("GET", "/shell/apps/demo/state", "", map[string]string{"Authorization": bad}); st != 401 {
			t.Fatalf("its API asked with %q: %d", bad, st)
		}
	}
	for _, path := range []string{"/apps/other/", "/shell/apps/other/state", "/shell/index.html", "/mcp", "/rules", "/shell/remote", "/boxes/../mcp"} {
		if st, _, _ := r.get("GET", path, "", token); st != 404 && st != 301 {
			t.Fatalf("%s from a device: %d", path, st)
		}
	}
	// Its page's tasks, as on this computer: the turn routes answer it as the app.
	if st, _, _ := r.get("POST", "/shell/turns", `{"app":"demo","runtime":"not-installed","prompt":"x"}`, token); st != 400 {
		t.Fatalf("its task on a device: %d", st)
	}
	if st, _, _ := r.get("GET", "/shell/turns", "", token); st != 200 {
		t.Fatalf("its tasks on a device: %d", st)
	}
	// At its home, the app's token is none; the home's own reaches its page's
	// API alone.
	for _, path := range []string{"/apps/demo/", "/shell/apps/demo/state", "/shell/remote", "/mcp", "/shell/apps"} {
		if st, _, _ := r.home("GET", path, "", token); st != 401 {
			t.Fatalf("%s at its home with the app's token: %d", path, st)
		}
		if path != "/shell/apps" {
			if st, _, _ := r.home("GET", path, "", r.seat()); st != 404 {
				t.Fatalf("%s at its home: %d", path, st)
			}
		}
	}
	for _, bad := range []string{"https://evil.example", ""} {
		if st, _, _ := r.get("PUT", "/shell/apps/demo/state", `{}`, map[string]string{"Origin": bad, "Authorization": token["Authorization"]}); st != 403 {
			t.Fatalf("device app Origin %q: %d", bad, st)
		}
		seat := r.seat()
		seat["Origin"] = bad
		if st, _, _ := r.home("GET", "/shell/apps", "", seat); st != 403 {
			t.Fatalf("device home Origin %q: %d", bad, st)
		}
	}
	if st, _, _ := r.get("GET", "/apps/demo/", "", map[string]string{"Host": "other.example.test"}); st != 421 {
		t.Fatalf("another name over the same TLS: %d", st)
	}

	// The state a restart reads again; the hashes alone of the device's secrets.
	again, err := openRemote(r.s)
	if err != nil || again.devices[dev.ID] == nil || !again.devices[dev.ID].Approved ||
		again.devices[dev.ID].Keys[deviceHome] == "" || again.devices[dev.ID].Keys["demo"] == "" {
		t.Fatalf("read again: %v %+v", err, again)
	}

	// Every app: the one added later too, by a name of its own made as it is
	// first opened.
	if res, _ := r.do("PUT", "/shell/remote/devices/"+dev.ID, `{"revision":2,"all":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("every app: %d", res.StatusCode)
	}
	if got := r.seatApps(); !slices.Equal(got, []string{"demo", "other"}) {
		t.Fatalf("its apps, every app: %v", got)
	}
	if name := r.open("other"); name == "" || name == remoteName || name == deviceName || strings.Contains(name, "other") {
		t.Fatalf("other's name: %q", name)
	}
	// demo no longer: not at its name, nor its API.
	if res, _ := r.do("PUT", "/shell/remote/devices/"+dev.ID, `{"revision":3,"apps":["other"]}`, nil); res.StatusCode != 204 {
		t.Fatalf("other alone: %d", res.StatusCode)
	}
	if st, _, _ := r.get("GET", "/shell/apps/demo/state", "", token); st != 401 {
		t.Fatalf("demo, no longer its: %d", st)
	}

	// Forgotten: nothing, at home or anywhere.
	if res, _ := r.do("DELETE", "/shell/remote/devices/"+dev.ID, `{"revision":4}`, nil); res.StatusCode != 204 {
		t.Fatalf("removing: %d", res.StatusCode)
	}
	if st, _, _ := r.home("GET", "/", "", nil); st != 401 {
		t.Fatalf("a removed device at home: %d", st)
	}
}

// A device of one app, as one was kept before devices reached the computer,
// is one that reaches that app, at its name, with its secret there.
func TestRemoteOldDevice(t *testing.T) {
	e := newShell(t)
	dir := remoteDir(e.data)
	_ = os.MkdirAll(dir, 0o700)
	added := time.Now().UTC().Format(time.RFC3339)
	st := `{"on":{"demo":true},"devices":[{"id":"d1","app":"demo","label":"Phone","hash":"abc","added":"` + added + `","approved":true}]}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(st), 0o600); err != nil {
		t.Fatal(err)
	}
	rm, err := openRemote(e.s)
	if err != nil {
		t.Fatal(err)
	}
	d := rm.devices["d1"]
	if d == nil || d.App != "" || d.Hash != "" || d.All || len(d.Apps) != 1 || d.Apps[0] != "demo" || d.Keys["demo"] != "abc" || d.Keys[deviceHome] != "" {
		t.Fatalf("the old device: %+v", d)
	}
}

// One of another site's pages can't use a code; wrong codes take nothing from
// the right one (40 bits, for 5 minutes: guessing reaches none); a new code
// ends the one before.
func TestRemoteCodes(t *testing.T) {
	r := newRemote(t)
	first, _ := r.code()
	code, _ := r.code()
	if r.pair(first) != 403 {
		t.Fatal("a code after a newer one")
	}
	for _, bad := range []string{"https://evil.example", ""} {
		st, _, _ := r.home("POST", pairPath, url.Values{"code": {code}, "name": {"Tablet"}}.Encode(),
			map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": bad})
		if st != 403 {
			t.Fatalf("pairing Origin %q: %d", bad, st)
		}
	}
	for range 20 {
		if st := r.pair("AAAAAAAA"); st != 403 {
			t.Fatalf("a wrong code: %d", st)
		}
	}
	if st := r.pair(strings.ToLower(code)); st != 303 {
		t.Fatalf("the code, after wrong ones: %d", st)
	}
}

// A hub's user that is no host's name isn't joined; a state file that can't
// be read leaves the shell serving, without remote devices.
func TestRemoteJoinAndBadState(t *testing.T) {
	e := newShell(t)
	akp, _ := nkeys.CreateAccount()
	ukp, _ := nkeys.CreateUser()
	upub, _ := ukp.PublicKey()
	uc := jwt.NewUserClaims(upub)
	uc.Name = "Not.A.Host"
	ujwt, _ := uc.Encode(akp)
	seed, _ := ukp.Seed()
	creds, _ := jwt.FormatUserConfig(ujwt, seed)
	file := filepath.Join(t.TempDir(), "x.creds")
	_ = os.WriteFile(file, creds, 0o600)
	if _, err := RemoteJoin(e.data, RemoteConf{Hub: "nats://127.0.0.1:1", Zone: "a.test"}, file, ""); err == nil {
		t.Fatal("joined as a name that isn't a host's")
	}
	if _, err := RemoteJoin(e.data, RemoteConf{Hub: "nats://127.0.0.1:1", Zone: "a.test"}, file, file); err == nil {
		t.Fatal("joined with a CA that is no certificate")
	}
	dir := remoteDir(e.data)
	_ = os.MkdirAll(dir, 0o700)
	_ = os.WriteFile(filepath.Join(dir, "remote.json"), []byte(`{"hub":"nats://127.0.0.1:1","host":"h1testhost"}`), 0o600)
	_ = os.WriteFile(filepath.Join(dir, "state.json"), []byte(`{`), 0o600)
	s, err := openShell(t.Context(), e.s.srv, e.data, e.s.addr)
	if err != nil || s.remote != nil {
		t.Fatalf("a bad state.json: %v, remote %v", err, s != nil && s.remote != nil)
	}
}

// stream reads a server-sent event stream's data, an event at a time, each
// within 5 s.
func stream(t *testing.T, client *http.Client, url string, header map[string]string) func() string {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), "GET", url, nil)
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	if err != nil || res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("stream %s: %v %v", url, err, res)
	}
	t.Cleanup(func() { _ = res.Body.Close() })
	data := make(chan string, 64)
	go func() {
		defer close(data)
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(make([]byte, 0, 1<<16), 1<<20)
		for sc.Scan() {
			if d, ok := strings.CutPrefix(sc.Text(), "data: "); ok {
				data <- d
			}
		}
	}()
	return func() string {
		t.Helper()
		select {
		case d := <-data:
			return d
		case <-time.After(5 * time.Second):
			t.Fatal("no event within 5 s")
			return ""
		}
	}
}

// until is the first event that has want in it, of the next few.
func until(t *testing.T, next func() string, want string) string {
	t.Helper()
	for range 20 {
		if d := next(); strings.Contains(d, want) {
			return d
		}
	}
	t.Fatalf("no event with %s", want)
	return ""
}

// The person's page hears each change as it happens; a waiting device hears
// the moment it is approved; a device's open connection shows as connected;
// the switch for all of it takes the shell off the hub, and on again; a
// device forgotten loses its connection.
func TestRemotePush(t *testing.T) {
	r := newRemote(t)
	person := stream(t, http.DefaultClient, r.base+"/shell/remote/events", map[string]string{"Authorization": "Bearer " + r.token})
	until(t, person, `"connected":true`)
	if res, _ := r.do("GET", "/shell/remote/events", "", r.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app hearing the devices: %d", res.StatusCode)
	}

	code, _ := r.code()
	until(t, person, `"code":"`+code+`"`)
	if r.pair(code) != 303 {
		t.Fatal("pairing")
	}
	until(t, person, `"approved":false`)
	_, page, _ := r.home("GET", "/", "", nil)
	if !strings.Contains(page, `new EventSource("`+waitPath+`")`) {
		t.Fatalf("the waiting page: %s", page)
	}
	device := stream(t, r.device, "https://"+deviceName+waitPath, nil)
	id := r.approve()
	if d := device(); d != "decided" {
		t.Fatalf("the waiting device heard %q", d)
	}
	if r.open("demo") != remoteName {
		t.Fatal("opening demo")
	}
	if st, _, _ := r.get("GET", "/apps/demo/", "", nil); st != 200 {
		t.Fatalf("its page: %d", st)
	}
	until(t, person, `"approved":true,"connected":true`)

	// Off: not at the hub, nothing listens; kept so.
	if res, _ := r.do("PUT", "/shell/remote", `{"on":false}`, nil); res.StatusCode != 204 {
		t.Fatalf("off: %d", res.StatusCode)
	}
	until(t, person, `"on":false`)
	r.device.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://"+remoteName+"/apps/demo/", nil)
	if res, err := r.device.Do(req); err == nil {
		_ = res.Body.Close()
		t.Fatalf("reached while off: %d", res.StatusCode)
	}
	if again, err := openRemote(r.s); err != nil || !again.off {
		t.Fatalf("off, read again: %v", err)
	}
	if res, _ := r.do("PUT", "/shell/remote", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("on: %d", res.StatusCode)
	}
	until(t, person, `"on":true`)
	if st, _, _ := r.get("GET", "/apps/demo/", "", nil); st != 200 {
		t.Fatalf("on again: %d", st)
	}
	// Off and on again at once: one connection to the hub, which serves.
	for _, on := range []string{"false", "true", "false", "true"} {
		if res, _ := r.do("PUT", "/shell/remote", `{"on":`+on+`}`, nil); res.StatusCode != 204 {
			t.Fatalf("switching %s: %d", on, res.StatusCode)
		}
	}
	r.device.CloseIdleConnections()
	if st, _, _ := r.get("GET", "/apps/demo/", "", nil); st != 200 {
		t.Fatalf("switched quickly, on: %d", st)
	}

	// Forgotten: its connection goes with it.
	until(t, person, `"approved":true,"connected":true`)
	if res, _ := r.do("DELETE", "/shell/remote/devices/"+id, `{"revision":2}`, nil); res.StatusCode != 204 {
		t.Fatal("forgetting")
	}
	d := until(t, person, `"devices":[]`)
	if strings.Contains(d, `"approved":true,"connected":true`) {
		t.Fatalf("still connected: %s", d)
	}
	for { // its connection's end is heard as a change too
		r.s.remote.mu.Lock()
		n := len(r.s.remote.conns)
		r.s.remote.mu.Unlock()
		if n == 0 {
			break
		}
		person()
	}
}

// A device not approved within pendingLife is no longer one: it pairs again.
func TestRemotePendingExpires(t *testing.T) {
	r := newRemote(t)
	code, _ := r.code()
	if r.pair(code) != 303 {
		t.Fatal("pairing")
	}
	person := stream(t, http.DefaultClient, r.base+"/shell/remote/events", map[string]string{"Authorization": "Bearer " + r.token})
	until(t, person, `"approved":false`)
	device := stream(t, r.device, "https://"+deviceName+waitPath, nil)
	r.s.remote.mu.Lock()
	var id string
	for k, d := range r.s.remote.devices {
		id = k
		d.Added = d.Added.Add(-pendingLife - time.Second)
	}
	r.s.remote.expireLocked() // as if the time had passed: it goes now
	r.s.remote.mu.Unlock()
	// Both hear it go: the person's list, and the device waiting.
	until(t, person, `"devices":[]`)
	if d := device(); d != "decided" {
		t.Fatalf("the waiting device heard %q", d)
	}
	if st, _, _ := r.home("GET", "/", "", nil); st != 401 {
		t.Fatalf("a device past its time to be approved: %d", st)
	}
	if res, _ := r.do("POST", "/shell/remote/devices/"+id+"/approve", `{"revision":1,"code":"`+r.s.remote.confirmCode(id)+`"}`, nil); res.StatusCode != 404 {
		t.Fatalf("approving it late: %d", res.StatusCode)
	}
	if _, b := r.do("GET", "/shell/remote", "", nil); strings.Contains(b, id) {
		t.Fatalf("still listed: %s", b)
	}
}

// fetch is what the device gets at https://name/path, its own cookies with it.
func (r *remoteEnv) fetch(method, name, path string) (int, string, http.Header) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, "https://"+name+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	res, err := r.device.Do(req)
	if err != nil {
		r.t.Fatalf("%s %s%s: %v", method, name, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

// A public home and a public app serve anyone, as files: the home's page and
// its apps' icons, the app's own files, and nothing of the person's or the
// app's API; an app not public stays the person's devices' alone.
func TestRemotePublic(t *testing.T) {
	r := newRemote(t)
	if st, b, h := r.fetch("GET", homeName, "/"); st != 200 || !strings.Contains(b, `id="app-grid"`) ||
		h.Get("Content-Security-Policy") != "frame-ancestors 'none'" {
		t.Fatalf("the home: %d %v", st, h)
	}
	for _, file := range []string{"shell.css", "manifest.json", "apple-touch-icon.png", "icon-192.png", "icon-512.png", "icon-maskable-512.png", "license.html", "js/license.js", "notices.txt"} {
		if st, body, _ := r.fetch("GET", homeName, "/shell/"+file); st != 200 || body == "" {
			t.Errorf("home asset %s: %d", file, st)
		}
	}
	st, b, _ := r.fetch("GET", homeName, "/shell/public")
	if st != 200 || !strings.Contains(b, `"url":"https://`+pubName+`/apps/other/"`) || strings.Contains(b, `"demo"`) {
		t.Fatalf("its apps: %d %s", st, b)
	}
	for _, p := range []string{"/shell/apps", "/shell/remote", "/shell/name", "/mcp", "/boxes", "/apps/other/", "/apps/demo/"} {
		if st, _, _ := r.fetch("GET", homeName, p); st != 404 {
			t.Fatalf("the home served %s: %d", p, st)
		}
	}
	if st, _, h := r.fetch("GET", pubName, "/"); st != 302 || h.Get("Location") != "/apps/other/" {
		t.Fatalf("the app's name: %d %v", st, h)
	}
	if st, b, h := r.fetch("GET", pubName, "/apps/other/"); st != 200 || !strings.Contains(b, "other") ||
		h.Get("Content-Security-Policy") != "frame-ancestors 'self' https://"+homeName {
		t.Fatalf("the app's page: %d %s %v", st, b, h)
	}
	for _, p := range []string{"/apps/demo/", "/shell/apps", "/shell/apps/other/state", "/shell/turns", "/" + pairPath[1:]} {
		if st, _, _ := r.fetch("GET", pubName, p); st != 404 {
			t.Fatalf("the public app served %s: %d", p, st)
		}
	}
	if st, _, _ := r.fetch("POST", pubName, "/apps/other/"); st != 405 {
		t.Fatalf("a POST: %d", st)
	}
	if st, _, _ := r.fetch("GET", pubName+"/apps/other/../../shell", ""); st == 200 {
		t.Fatal("out of the app's folder")
	}
}

// A public home offers WebApps' installers its operator lists, in their order,
// one without an address as coming soon; a list with anything else offers none.
func TestRemotePublicInstallers(t *testing.T) {
	r := newRemote(t)
	installers := func() string {
		t.Helper()
		st, b, _ := r.fetch("GET", homeName, "/shell/public")
		if st != 200 {
			t.Fatalf("the home's list: %d", st)
		}
		var got struct {
			Installers json.RawMessage `json:"installers"`
		}
		if err := json.Unmarshal([]byte(b), &got); err != nil {
			t.Fatal(err)
		}
		return string(got.Installers)
	}
	if got := installers(); got != "[]" {
		t.Fatalf("with no list: %s", got)
	}
	file := filepath.Join(r.s.remote.dir, "installers.json")
	good := `[{"system":"macos","arch":"universal","url":"https://example.com/webapps.pkg"},{"system":"linux","arch":"arm64"},{"system":"windows"}]`
	if err := os.WriteFile(file, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := installers(); got != good {
		t.Fatalf("the operator's list: %s", got)
	}
	for _, bad := range []string{
		`{"system":"macos"}`,
		`[{"system":"ios"}]`,
		`[{"system":"linux","arch":"riscv64"}]`,
		`[{"system":"macos","url":"http://example.com/webapps.pkg"}]`,
		`[{"system":"macos","url":"https://user:secret@example.com/webapps.pkg"}]`,
		`[{"system":"macos","url":"javascript:alert(1)"}]`,
		`[{"system":"macos","url":"https://example.com/a.pkg"},{"system":"windows","url":"/setup.exe"}]`,
	} {
		if err := os.WriteFile(file, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := installers(); got != "[]" {
			t.Errorf("%s offered %s", bad, got)
		}
	}
}

// The devices' home gets a random name under the zone as the first code is
// made, and an app as a device first opens it, routed to this shell; each
// keeps it through a restart. A name kept for another host is dropped.
func TestRemoteRandomName(t *testing.T) {
	r := newRemote(t)
	r.s.remote.mu.Lock()
	delete(r.s.remote.names, deviceHome)
	r.s.remote.mu.Unlock()
	res, b := r.do("POST", "/shell/remote/code", `{"all":true}`, nil)
	var c struct {
		Code  string
		Links []struct{ Link string }
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &c) != nil || len(c.Links) != 1 {
		t.Fatalf("a code: %d %s", res.StatusCode, b)
	}
	u, _ := url.Parse(c.Links[0].Link)
	home := u.Host
	if host, ok := transport.HostOf(home, zone); !ok || host != "h1testhost" || home == deviceName {
		t.Fatalf("not a random name of this shell: %q", home)
	}
	if st, _, _ := r.at(home, "POST", pairPath, url.Values{"code": {c.Code}, "name": {"Tablet"}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://" + home}); st != 303 {
		t.Fatalf("pairing at %s: %d", home, st)
	}
	r.approve()
	st, _, h := r.at(home, "GET", openPath+"other", "", nil)
	loc, _ := url.Parse(h.Get("Location"))
	name := loc.Host
	if host, ok := transport.HostOf(name, zone); st != 303 || !ok || host != "h1testhost" || strings.Contains(name, "other") || name == home {
		t.Fatalf("not a random name of this shell: %d %q", st, name)
	}
	if st, _, _ := r.at(name, "GET", loc.RequestURI(), "", nil); st != 303 {
		t.Fatalf("by its name: %d", st)
	}
	if st, b, _ := r.at(name, "GET", "/apps/other/", "", nil); st != 200 || !strings.Contains(b, "other") {
		t.Fatalf("its page by its name: %d", st)
	}
	if reopened, err := openRemote(r.s); err != nil || reopened.names["other"] != name || reopened.names[deviceHome] != home {
		t.Fatalf("read again: %v %+v", err, reopened)
	}

	// Kept as another host's (a join as another): not this shell's, dropped.
	r.s.remote.mu.Lock()
	r.s.remote.names["other"] = transport.NewName("h2otherhost", zone)
	err := r.s.remote.saveLocked()
	r.s.remote.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if reopened, err := openRemote(r.s); err != nil || reopened.names["other"] != "" {
		t.Fatalf("another host's name kept: %v %+v", err, reopened.names)
	}
}

func TestRemoteStateFailures(t *testing.T) {
	r := newRemote(t)
	rm := r.s.remote
	if res, _ := r.do("PUT", "/shell/remote", `{"on":false}`, nil); res.StatusCode != 204 {
		t.Fatalf("switch off: %d", res.StatusCode)
	}
	state := filepath.Join(rm.dir, "state.json")
	for _, invalid := range []string{"null", `{"devices":[null]}`, `{"assistants":[null]}`} {
		if err := os.WriteFile(state, []byte(invalid), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := openRemote(r.s); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}
	if err := os.Rename(state, state+".invalid"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := openRemote(r.s); err == nil {
		t.Fatal("unreadable state treated as first run")
	}
}

func TestRemoteMissingCA(t *testing.T) {
	r := newRemote(t)
	if res, _ := r.do("PUT", "/shell/remote", `{"on":false}`, nil); res.StatusCode != 204 {
		t.Fatalf("switch off: %d", res.StatusCode)
	}
	pin := filepath.Join(r.s.remote.dir, hubCA)
	if err := os.Rename(pin, pin+".saved"); err != nil {
		t.Fatal(err)
	}
	if res, _ := r.do("PUT", "/shell/remote", `{"on":true}`, nil); res.StatusCode != 500 {
		t.Fatalf("missing CA: %d", res.StatusCode)
	}
	if view, _ := r.s.remoteView(); view["on"] != false {
		t.Fatal("relay enabled without pinned CA")
	}
}

func TestRemoteFailedWrite(t *testing.T) {
	r := newRemote(t)
	code, _ := r.code()
	if r.pair(code) != 303 {
		t.Fatal("pair")
	}
	id := r.approve()
	chat, _ := r.addAssistant("test")
	if res, _ := r.do("POST", "/shell/remote/assistants/"+chat+"/approve", `{"version":1,"code":"`+r.s.remote.assistantCode(chat)+`","manage":["demo"]}`, nil); res.StatusCode != 204 {
		t.Fatalf("approve: %d", res.StatusCode)
	}
	rm := r.s.remote
	state := filepath.Join(rm.dir, "state.json")
	if err := os.Rename(state, state+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	if res, _ := r.do("PUT", "/shell/remote/devices/"+id, `{"revision":2,"all":true,"edit":true}`, nil); res.StatusCode != 500 {
		t.Fatalf("failed grant: %d", res.StatusCode)
	}
	rm.mu.Lock()
	device := *rm.devices[id]
	rm.mu.Unlock()
	if device.All || device.Edit || device.reaches("other") {
		t.Fatal("failed grant active")
	}
	if res, _ := r.do("POST", "/shell/remote/assistants/"+chat+"/apps", `{"version":1,"manage":["other"],"create":true}`, nil); res.StatusCode != 500 {
		t.Fatalf("failed mixed change: %d", res.StatusCode)
	}
	if res, _ := r.do("DELETE", "/shell/remote/devices/"+id, `{"revision":3}`, nil); res.StatusCode != 500 {
		t.Fatalf("failed revoke: %d", res.StatusCode)
	}
	again, err := openRemote(r.s)
	if err != nil {
		t.Fatal(err)
	}
	for _, actual := range []*remote{rm, again} {
		actual.mu.Lock()
		granted := actual.devices[id] != nil
		actual.mu.Unlock()
		if granted || actual.canManage(chat, "demo", false) || actual.canManage(chat, "other", false) || actual.canManage(chat, "", true) {
			t.Fatal("grant remained active")
		}
	}
	if err := os.Rename(state, state+".blocked"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(state+".saved", state); err != nil {
		t.Fatal(err)
	}
	rm.mu.Lock()
	err = rm.saveLocked()
	rm.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if again, err = openRemote(r.s); err != nil || again.devices[id] != nil || again.persistFailed {
		t.Fatal("retry failed")
	}
}

func TestDeviceRevocationSurvivesViewCleanupFailure(t *testing.T) {
	r := newRemote(t)
	code, _ := r.code()
	if r.pair(code) != 303 {
		t.Fatal("pair")
	}
	id := r.approve()
	if st, _, _ := r.home("POST", "/shell/views", `{"view":"app=demo","name":"Mine"}`, r.seat()); st != 200 {
		t.Fatal("save view")
	}
	path := r.s.viewsFile()
	if err := os.Rename(path, path+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if res, _ := r.do("DELETE", "/shell/remote/devices/"+id, `{"revision":2}`, nil); res.StatusCode != 204 {
		t.Fatalf("forget: %d", res.StatusCode)
	}
	if st, _, _ := r.home("GET", "/", "", nil); st != 401 {
		t.Fatalf("revoked device: %d", st)
	}
	if view, _ := r.s.remoteView(); view["saveFailed"] != true {
		t.Fatal("cleanup failure was hidden")
	}
	if err := os.Rename(path, path+".blocked"); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".saved", path); err != nil {
		t.Fatal(err)
	}
	rm := r.s.remote
	rm.mu.Lock()
	err := rm.saveLocked()
	rm.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if vs, err := r.s.viewsLocked(); err != nil || len(vs) != 0 {
		t.Fatal("saved views not cleaned up")
	}
}

// A device picker can be open in more than one window. Even an approval
// must name the permission revision that the person actually reviewed.
func TestDeviceScopeRevision(t *testing.T) {
	r := newRemote(t)
	res, body := r.do("POST", "/shell/remote/code", `{"apps":["other","demo","other"],"edit":true}`, nil)
	var code struct {
		Code  string
		Scope scope
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(body), &code) != nil ||
		code.Scope.All || !code.Scope.Edit || !slices.Equal(code.Scope.Apps, []string{"demo", "other"}) {
		t.Fatal("pairing code did not give the precise selected access")
	}
	if r.pair(code.Code) != 303 {
		t.Fatal("pair")
	}
	view, _ := r.s.remoteView()
	devs, _ := view["devices"].([]*Device)
	if len(devs) != 1 || devs[0].Revision != 1 || devs[0].Approved {
		t.Fatal("missing pending scope revision")
	}
	id := devs[0].ID
	path := "/shell/remote/devices/" + id
	confirm := r.s.remote.confirmCode(id)
	for _, target := range []string{"/shell/remote", "/shell/remote/direct"} {
		if res, _ := r.do("PUT", target, `{"on":null}`, nil); res.StatusCode != 400 {
			t.Errorf("invalid switch %s: %d", target, res.StatusCode)
		}
	}
	if res, _ := r.do("DELETE", path, `{"revision":1} {}`, nil); res.StatusCode != 400 {
		t.Fatalf("trailing DELETE data: %d", res.StatusCode)
	}
	if res, _ := r.do("POST", path+"/approve", `{"code":"`+confirm+`"}`, nil); res.StatusCode != 409 {
		t.Fatalf("approval with no revision: %d", res.StatusCode)
	}
	if res, _ := r.do("PUT", path, `{"apps":["other"],"revision":1}`, nil); res.StatusCode != 204 {
		t.Fatalf("revoke demo: %d", res.StatusCode)
	}
	for _, req := range []struct{ method, sub, body string }{
		{"PUT", "", `{"apps":["demo","other"],"edit":true,"revision":1}`},
		{"DELETE", "", `{"revision":1}`},
		{"POST", "/approve", `{"code":"` + confirm + `","revision":1}`},
	} {
		if res, _ := r.do(req.method, path+req.sub, req.body, nil); res.StatusCode != 409 {
			t.Fatalf("stale %s %s: %d", req.method, req.sub, res.StatusCode)
		}
	}
	if res, _ := r.do("POST", path+"/approve", `{"code":"`+confirm+`","revision":2}`, nil); res.StatusCode != 204 {
		t.Fatalf("current approval: %d", res.StatusCode)
	}
	if got := r.seatApps(); !slices.Equal(got, []string{"other"}) {
		t.Fatalf("stale changes restored apps: %v", got)
	}
}

func TestRemoteForgetInstallation(t *testing.T) {
	e := newShell(t)
	rm := e.s.remote
	rm.mu.Lock()
	rm.assistants["chat"] = &Assistant{ID: "chat", Hash: "fixture", Approved: true, Version: 1, Manage: []string{"demo", "other"}, Create: true}
	rm.devices["selected"] = &Device{ID: "selected", Revision: 1, Approved: true, Apps: []string{"demo", "other"}, Added: time.Now()}
	rm.devices["pending"] = &Device{ID: "pending", Revision: 1, Apps: []string{"demo"}, Added: time.Now()}
	rm.devices["all"] = &Device{ID: "all", Revision: 1, All: true, Approved: true, Keys: map[string]string{"demo": "old"}, Added: time.Now()}
	rm.passes["old"] = pass{device: "all", app: "demo"}
	rm.ports["demo"] = 47888
	rm.names["demo"] = remoteName
	err := rm.saveLocked()
	rm.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	code := rm.newCode(scope{Apps: []string{"demo"}})
	if err := rm.forgetApp("demo"); err != nil {
		t.Fatal(err)
	}
	if rm.codeLive(code.code) || len(rm.passes) != 0 {
		t.Fatal("old pairing or app pass still live")
	}
	fresh, err := openRemote(e.s)
	if err != nil {
		t.Fatal(err)
	}
	for _, actual := range []*remote{rm, fresh} {
		actual.mu.Lock()
		chat, all, selected := actual.assistants["chat"], actual.devices["all"], actual.devices["selected"]
		if chat.Version <= 1 || !chat.Create || !slices.Equal(chat.Manage, []string{"other"}) ||
			!all.All || all.Keys["demo"] != "" || selected.Revision <= 1 || !slices.Equal(selected.Apps, []string{"other"}) ||
			actual.devices["pending"] != nil || actual.ports["demo"] != 0 || actual.names["demo"] != "" || !slices.Contains(actual.retired, 47888) {
			t.Error("old access survived or unrelated access was lost")
		}
		actual.mu.Unlock()
	}
	if res, _ := e.do("PUT", "/shell/remote/devices/selected", `{"apps":["demo"],"revision":1}`, nil); res.StatusCode != 409 {
		t.Fatalf("stale form after replacement: %d", res.StatusCode)
	}
}

func TestRemoteForgetRetry(t *testing.T) {
	e := newShell(t)
	rm := e.s.remote
	rm.mu.Lock()
	rm.devices["dev"] = &Device{ID: "dev", Revision: 1, Approved: true, Apps: []string{"demo"}, Added: time.Now()}
	err := rm.saveLocked()
	rm.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(rm.dir, "state.json")
	if err := os.Rename(state, state+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := rm.forgetApp("demo"); err == nil {
		t.Fatal("published after a write error")
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(state+".old", state); err != nil {
		t.Fatal(err)
	}
	recovery, err := openRemote(e.s)
	if err != nil || !recovery.persistFailed || recovery.devices["dev"].reaches("demo") {
		t.Fatalf("fallback didn't preserve revocation: %v", err)
	}
	if err := rm.forgetApp("demo"); err != nil {
		t.Fatal(err)
	}
	fresh, err := openRemote(e.s)
	if err != nil || fresh.persistFailed || fresh.devices["dev"].reaches("demo") {
		t.Fatalf("retry wasn't durable: %v", err)
	}
}

func TestRemoteLastSeen(t *testing.T) {
	for _, chat := range []bool{false, true} {
		e := newShell(t)
		rm := e.s.remote
		now := time.Now()
		old := now.Add(-2 * time.Hour)
		d := &Device{ID: "dev", Added: now, Approved: true, Seen: old}
		a := &Assistant{ID: "chat", Hash: "fixture", Client: "client", Seen: old}
		rm.mu.Lock()
		rm.devices[d.ID], rm.assistants[a.ID] = d, a
		err := rm.saveLocked()
		d.Seen, a.Seen = now.Add(-30*time.Minute), now.Add(-30*time.Minute)
		rm.mu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
		if chat {
			rm.sawAssistant(a.ID, a.Client)
		} else {
			rm.saw(d)
		}
		fresh, err := openRemote(e.s)
		if err != nil {
			t.Fatal(err)
		}
		if chat && fresh.assistants[a.ID].Seen.Before(now) || !chat && fresh.devices[d.ID].Seen.Before(now) {
			t.Fatal("frequent requests postponed the hourly save")
		}
		rm.saw(d)
		rm.sawAssistant(a.ID, a.Client)
		if err := rm.flushSeen(); err != nil {
			t.Fatal(err)
		}
		fresh, err = openRemote(e.s)
		if err != nil || !fresh.assistants[a.ID].Seen.Equal(a.Seen) || !fresh.devices[d.ID].Seen.Equal(d.Seen) {
			t.Fatalf("final observations not saved: %v", err)
		}
	}
}

func TestRemoteApprovalAfterReplacement(t *testing.T) {
	r := newRemote(t)
	id, _ := r.addAssistant("new chat")
	rm := r.s.remote
	if err := rm.forgetApp("demo"); err != nil {
		t.Fatal(err)
	}
	path := "/shell/remote/assistants/" + id + "/approve"
	body := `{"code":"` + rm.assistantCode(id) + `","manage":["demo"]`
	for _, version := range []string{"", `,"version":1`} {
		if res, _ := r.do("POST", path, body+version+"}", nil); res.StatusCode != 409 || rm.canManage(id, "demo", false) {
			t.Fatalf("stale approval restored management: %d", res.StatusCode)
		}
	}
	if res, _ := r.do("POST", path, body+`,"version":2}`, nil); res.StatusCode != 204 || !rm.canManage(id, "demo", false) {
		t.Fatalf("current approval: %d", res.StatusCode)
	}
}

func replaceFromFile(t *testing.T, e *shellEnv, id string) {
	t.Helper()
	pkg := zipOf(t, map[string]string{"app.json": `{"id":"` + id + `","name":"Incoming"}`, "index.html": "updated"})
	o, err := e.s.stage(found{pkg: pkg})
	if err != nil {
		t.Fatal(err)
	}
	if res, b := e.do("POST", "/shell/offers/"+o.ID, `{"keep":false,"confirmReplace":true}`, asJSON); res.StatusCode != 200 {
		t.Fatalf("replace: %d %s", res.StatusCode, b)
	}
}

func TestRemotePublicInstallation(t *testing.T) {
	r := newRemote(t)
	rm := r.s.remote
	old := rm.deviceToken("phone", "other", false)
	if _, _, ok := rm.publicFor(pubName); !ok || len(rm.publicApps()) != 1 {
		t.Fatal("missing initial public app")
	}
	replaceFromFile(t, r.shellEnv, "other")
	if _, _, ok := rm.publicFor(pubName); ok || len(rm.publicApps()) != 0 || old == rm.deviceToken("phone", "other", false) {
		t.Fatal("public access or token transferred to replacement")
	}
	if st, _, _ := r.at(pubName, "GET", "/apps/other/", "", nil); st != 404 {
		t.Fatalf("old public address: %d", st)
	}
	if st, b, _ := r.at(homeName, "GET", "/shell/public", "", nil); st != 200 || strings.Contains(b, "Incoming") {
		t.Fatalf("public home: %d %s", st, b)
	}
	if res, _ := r.do("POST", "/shell/remote/code", `{"apps":["other"]}`, nil); res.StatusCode != 409 {
		t.Fatalf("pairing code for a stale picker: %d", res.StatusCode)
	}
	current := metaOf(r.data, "other").Installation
	if res, _ := r.do("POST", "/shell/remote/code", `{"apps":["other"],"installations":{"other":"`+current+`"}}`, nil); res.StatusCode != 200 {
		t.Fatalf("new pairing code: %d", res.StatusCode)
	}
}
