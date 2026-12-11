package shell

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"html"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/matapao/webapps-shell/internal/tunnel"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

const (
	remoteName = "gw.example.test"
	homeName   = "home.example.test" // the public home
	pubName    = "pub.example.test"  // the public app "other"
)

// remoteEnv is a shell joined to a hub on 127.0.0.1, with a gateway in front,
// and a device's browser that reaches the gateway by remoteName.
type remoteEnv struct {
	*shellEnv
	device *http.Client
}

func newRemote(t *testing.T) *remoteEnv {
	t.Helper()
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	if err := os.WriteFile(filepath.Join(e.data, "apps", "other", "index.html"), []byte("<p>other</p>"), 0o600); err != nil {
		t.Fatal(err)
	}

	// The hub, its TLS from a CA of its own, which the shell and the gateway
	// pin.
	dir := t.TempDir()
	hubKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	hubTmpl := &x509.Certificate{SerialNumber: big.NewInt(9), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, IsCA: true,
		BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		NotBefore:   time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	hubDer, _ := x509.CreateCertificate(rand.Reader, hubTmpl, hubTmpl, &hubKey.PublicKey, hubKey)
	caFile := filepath.Join(dir, "hub-ca.pem")
	_ = os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: hubDer}), 0o600)
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, TLS: true,
		TLSConfig: &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{hubDer}, PrivateKey: hubKey}}, MinVersion: tls.VersionTLS12}})
	if err != nil {
		t.Fatal(err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server not ready")
	}
	t.Cleanup(ns.Shutdown)

	// The shell's credentials: a user named as the host (the test server
	// checks none, as the hub checks them).
	akp, _ := nkeys.CreateAccount()
	ukp, _ := nkeys.CreateUser()
	upub, _ := ukp.PublicKey()
	uc := jwt.NewUserClaims(upub)
	uc.Name = "h1testhost"
	ujwt, err := uc.Encode(akp)
	if err != nil {
		t.Fatal(err)
	}
	seed, _ := ukp.Seed()
	creds, _ := jwt.FormatUserConfig(ujwt, seed)
	credsFile := filepath.Join(dir, "host.creds")
	_ = os.WriteFile(credsFile, creds, 0o600)

	// A certificate for the name, and a device that trusts it.
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(7), DNSNames: []string{remoteName, homeName, pubName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	hubURL := strings.Replace(ns.ClientURL(), "nats://", "tls://", 1)
	conf, err := RemoteJoin(e.data, RemoteConf{Hub: hubURL, Names: map[string]string{remoteName: "demo"}, Home: homeName, Public: map[string]string{pubName: "other"}}, credsFile, caFile)
	if err != nil || conf.Host != "h1testhost" {
		t.Fatalf("join: %v %+v", err, conf)
	}
	if e.s.remote, err = openRemote(e.s); err != nil {
		t.Fatal(err)
	}
	e.s.remote.tls = &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if err := e.s.remote.start(ctx, e.h); err != nil {
		t.Fatal(err)
	}

	gw, err := nats.Connect(hubURL, nats.CustomInboxPrefix("_INBOX.gateway"), nats.RootCAs(caFile))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(gw.Close)
	pub, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = tunnel.Gateway(ctx, pub, gw, map[string]string{remoteName: "h1testhost", homeName: "h1testhost", pubName: "h1testhost"})
	}()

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
	return &remoteEnv{shellEnv: e, device: device}
}

// get is what the device gets at path, by the name or another host header.
func (r *remoteEnv) get(method, path, body string, header map[string]string) (int, string, http.Header) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(r.t.Context(), method, "https://"+remoteName+path, strings.NewReader(body))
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
		r.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer func() { _ = res.Body.Close() }()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(b), res.Header
}

func (r *remoteEnv) code() (code, link string) {
	r.t.Helper()
	res, b := r.do("POST", "/shell/remote/apps/demo/code", "", nil)
	var c struct{ Code, Link, QR string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &c) != nil || !strings.HasPrefix(c.QR, "data:image/png;base64,") {
		r.t.Fatalf("a code: %d %s", res.StatusCode, b)
	}
	return c.Code, c.Link
}

func (r *remoteEnv) pair(code string) int {
	r.t.Helper()
	st, _, _ := r.get("POST", pairPath, url.Values{"code": {code}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://" + remoteName})
	return st
}

// A device reaches an app only once the person has turned it on, it has used
// a one-time code, and the person has approved it; then it is the app's own
// page, and nothing more: no other app, not the shell's page or its MCP.
func TestRemoteDevice(t *testing.T) {
	r := newRemote(t)

	if st, _, _ := r.get("GET", "/", "", nil); st != 404 {
		t.Fatalf("an app not turned on: %d", st)
	}
	if res, _ := r.do("POST", "/shell/remote/apps/demo/code", "", nil); res.StatusCode != 409 {
		t.Fatalf("a code for an app not turned on: %d", res.StatusCode)
	}
	if res, _ := r.do("PUT", "/shell/remote/apps/demo", `{"on":true}`, r.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app turning itself on: %d", res.StatusCode)
	}
	if res, _ := r.do("PUT", "/shell/remote/apps/demo", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("turning it on: %d", res.StatusCode)
	}
	if st, b, h := r.get("GET", "/", "", nil); st != 401 || !strings.Contains(b, "Scan the code") || !strings.Contains(h.Get("Content-Security-Policy"), "frame-ancestors 'none'") {
		t.Fatalf("no device yet: %d %s %v", st, b, h)
	}

	code, link := r.code()
	if link != "https://"+remoteName+pairPath+"?code="+code {
		t.Fatalf("link %s", link)
	}
	// Its pages keep the Origin a form's POST sends (no-referrer makes it null).
	if _, _, h := r.get("GET", pairPath, "", nil); h.Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("referrer policy %q", h.Get("Referrer-Policy"))
	}
	// Without the live code, the page names neither this computer nor the app.
	for _, q := range []string{"", "?code=AAAAAAAA"} {
		if st, b, _ := r.get("GET", pairPath+q, "", nil); st != 200 || strings.Contains(b, "<strong>") ||
			!strings.Contains(b, "Connect this device, with") {
			t.Fatalf("the page without the code%s: %d %s", q, st, b)
		}
	}
	// The link shows the code; only the person's tap uses it.
	// It says what it connects to: the app, on this computer by its name.
	if st, b, _ := r.get("GET", pairPath+"?code="+code, "", map[string]string{"Accept-Language": "nb-NO"}); st != 200 || !strings.Contains(b, `value="`+code+`"`) ||
		!strings.Contains(b, "Koble til") || !strings.Contains(b, "<strong>"+html.EscapeString(r.s.namer.Name())+"</strong>") {
		t.Fatalf("the code's page: %d %s", st, b)
	}
	// The device names itself as the person calls it.
	if st, _, _ := r.get("POST", pairPath, url.Values{"code": {code}, "name": {"  Kari's   <b>tablet</b> "}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://" + remoteName}); st != 303 {
		t.Fatalf("pairing: %d", st)
	}
	// Waiting, it shows the code the person enters on this computer.
	if st, b, _ := r.get("GET", "/", "", nil); st != 403 || !strings.Contains(b, "enter this code") {
		t.Fatalf("paired, waiting: %d %s", st, b)
	}
	if st := r.pair(code); st != 403 {
		t.Fatalf("a code used again: %d", st)
	}

	res, b := r.do("GET", "/shell/remote", "", nil)
	var got struct {
		Joined bool
		Host   string
		Apps   []remoteApp
	}
	_ = json.Unmarshal([]byte(b), &got)
	if res.StatusCode != 200 || !got.Joined || got.Host != "h1testhost" || strings.Contains(b, `"hash":"`) {
		t.Fatalf("the person's view: %d %s", res.StatusCode, b)
	}
	var dev *Device
	for _, a := range got.Apps {
		if a.ID == "demo" && len(a.Devices) == 1 && !a.Devices[0].Approved && a.Names[0] == remoteName && a.Code == "" {
			dev = a.Devices[0]
		}
	}
	if dev == nil || dev.Label != "Kari's <b>tablet</b>" {
		t.Fatalf("no waiting device, or the used code still live: %s", b)
	}
	confirm := r.s.remote.confirmCode(dev.ID)
	if _, page, _ := r.get("GET", "/", "", nil); !strings.Contains(page, `<p class="confirm">`+confirm+`</p>`) {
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
	for _, wrong := range []string{`{}`, `{"code":""}`, `{"code":"000 000"}`, `{"code":"` + r.s.remote.confirmCode("other") + `"}`} {
		if res, _ := r.do("POST", "/shell/remote/devices/"+dev.ID+"/approve", wrong, nil); res.StatusCode != 403 && res.StatusCode != 400 {
			t.Fatalf("approving with %s: %d", wrong, res.StatusCode)
		}
	}
	if st, _, _ := r.get("GET", "/", "", nil); st != 403 {
		t.Fatalf("approved by a wrong code: %d", st)
	}
	if res, _ := r.do("POST", "/shell/remote/devices/"+dev.ID+"/approve", `{"code":"`+strings.ReplaceAll(confirm, " ", "")+`"}`, nil); res.StatusCode != 204 {
		t.Fatalf("approving: %d", res.StatusCode)
	}

	// Approved: the app's page, with the device's token, and its API, as its
	// own page has them.
	st, _, h := r.get("GET", "/", "", nil)
	loc, ok := strings.CutPrefix(h.Get("Location"), "/apps/demo/#token=")
	if st != 302 || !ok || len(loc) != 64 {
		t.Fatalf("its page's address: %d %q", st, h.Get("Location"))
	}
	token := map[string]string{"Authorization": "Bearer " + loc}
	if st, b, h := r.get("GET", "/apps/demo/", "", nil); st != 200 || b != "<p>demo</p>" || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("its page: %d %q %v", st, b, h)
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
	for _, bad := range []string{"", "Bearer " + r.s.appToken("demo"), "Bearer " + r.s.token, "Bearer remote"} {
		if st, _, _ := r.get("GET", "/shell/apps/demo/state", "", map[string]string{"Authorization": bad}); st != 401 {
			t.Fatalf("its API asked with %q: %d", bad, st)
		}
	}
	for _, path := range []string{"/apps/other/", "/shell/apps/other/state", "/shell/index.html", "/mcp", "/rules", "/shell/remote", "/boxes/../mcp"} {
		if st, _, _ := r.get("GET", path, "", token); st != 404 && st != 301 {
			t.Fatalf("%s from a device: %d", path, st)
		}
	}
	if st, _, _ := r.get("PUT", "/shell/apps/demo/state", `{}`, map[string]string{"Origin": "https://evil.example", "Authorization": token["Authorization"]}); st != 403 {
		t.Fatalf("another site's page through the device: %d", st)
	}
	if st, _, _ := r.get("GET", "/apps/demo/", "", map[string]string{"Host": "other.example.test"}); st != 421 {
		t.Fatalf("another name over the same TLS: %d", st)
	}
	r.s.remote.mu.Lock()
	pq := r.s.remote.devices[dev.ID].PQ
	r.s.remote.mu.Unlock()
	if !pq {
		t.Error("the device's TLS didn't use X25519MLKEM768")
	}

	// The state a restart reads again; the hash alone of the device's secret.
	again, err := openRemote(r.s)
	if err != nil || !again.on["demo"] || again.devices[dev.ID] == nil || !again.devices[dev.ID].Approved || again.devices[dev.ID].Hash == "" {
		t.Fatalf("read again: %v %+v", err, again)
	}

	// Removed, or turned off: nothing.
	if res, _ := r.do("DELETE", "/shell/remote/devices/"+dev.ID, "", nil); res.StatusCode != 204 {
		t.Fatalf("removing: %d", res.StatusCode)
	}
	if st, _, _ := r.get("GET", "/shell/apps/demo/state", "", token); st != 401 {
		t.Fatalf("a removed device: %d", st)
	}
	_, _ = r.do("PUT", "/shell/remote/apps/demo", `{"on":false}`, nil)
	if st, _, _ := r.get("GET", "/", "", nil); st != 404 {
		t.Fatalf("turned off: %d", st)
	}
}

// One of another site's pages can't use a code; wrong codes take nothing from
// the right one (40 bits, for 5 minutes: guessing reaches none); a new code
// ends the one before.
func TestRemoteCodes(t *testing.T) {
	r := newRemote(t)
	_, _ = r.do("PUT", "/shell/remote/apps/demo", `{"on":true}`, nil)
	first, _ := r.code()
	code, _ := r.code()
	if r.pair(first) != 403 {
		t.Fatal("a code after a newer one")
	}
	st, _, _ := r.get("POST", pairPath, url.Values{"code": {code}}.Encode(),
		map[string]string{"Content-Type": "application/x-www-form-urlencoded", "Origin": "https://evil.example"})
	if st != 403 {
		t.Fatalf("a code from another site's page: %d", st)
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
	if _, err := RemoteJoin(e.data, RemoteConf{Hub: "nats://127.0.0.1:1", Names: map[string]string{"a.test": "demo"}}, file, ""); err == nil {
		t.Fatal("joined as a name that isn't a host's")
	}
	if _, err := RemoteJoin(e.data, RemoteConf{Hub: "nats://127.0.0.1:1", Names: map[string]string{"a.test": "demo"}}, file, file); err == nil {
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
	_, _ = r.do("PUT", "/shell/remote/apps/demo", `{"on":true}`, nil)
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
	_, page, _ := r.get("GET", "/", "", nil)
	if !strings.Contains(page, `new EventSource("`+waitPath+`")`) {
		t.Fatalf("the waiting page: %s", page)
	}
	device := stream(t, r.device, "https://"+remoteName+waitPath, nil)
	r.s.remote.mu.Lock()
	var id string
	for k := range r.s.remote.devices {
		id = k
	}
	r.s.remote.mu.Unlock()
	if res, _ := r.do("POST", "/shell/remote/devices/"+id+"/approve", `{"code":"`+r.s.remote.confirmCode(id)+`"}`, nil); res.StatusCode != 204 {
		t.Fatal("approving")
	}
	if d := device(); d != "decided" {
		t.Fatalf("the waiting device heard %q", d)
	}
	if st, _, _ := r.get("GET", "/apps/demo/", "", nil); st != 200 {
		t.Fatalf("its page: %d", st)
	}
	until(t, person, `"pq":true,"connected":true`)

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
	until(t, person, `"pq":true,"connected":true`)
	if res, _ := r.do("DELETE", "/shell/remote/devices/"+id, "", nil); res.StatusCode != 204 {
		t.Fatal("forgetting")
	}
	d := until(t, person, `"names":["`+remoteName+`"],"devices":[]`)
	if strings.Contains(d, `"pq":true,"connected":true`) {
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
	_, _ = r.do("PUT", "/shell/remote/apps/demo", `{"on":true}`, nil)
	code, _ := r.code()
	if r.pair(code) != 303 {
		t.Fatal("pairing")
	}
	person := stream(t, http.DefaultClient, r.base+"/shell/remote/events", map[string]string{"Authorization": "Bearer " + r.token})
	until(t, person, `"approved":false`)
	device := stream(t, r.device, "https://"+remoteName+waitPath, nil)
	r.s.remote.mu.Lock()
	var id string
	for k, d := range r.s.remote.devices {
		id = k
		d.Added = d.Added.Add(-pendingLife - time.Second)
	}
	r.s.remote.expireLocked() // as if the time had passed: it goes now
	r.s.remote.mu.Unlock()
	// Both hear it go: the person's list, and the device waiting.
	until(t, person, `"names":["`+remoteName+`"],"devices":[]`)
	if d := device(); d != "decided" {
		t.Fatalf("the waiting device heard %q", d)
	}
	if st, _, _ := r.get("GET", "/", "", nil); st != 401 {
		t.Fatalf("a device past its time to be approved: %d", st)
	}
	if res, _ := r.do("POST", "/shell/remote/devices/"+id+"/approve", `{"code":"`+r.s.remote.confirmCode(id)+`"}`, nil); res.StatusCode != 404 {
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
	if st, _, _ := r.fetch("GET", homeName, "/shell/shell.css"); st != 200 {
		t.Fatalf("its style: %d", st)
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
