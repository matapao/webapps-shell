package shell

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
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

	"github.com/matapao/indre/transport"
	"github.com/nats-io/nats.go"
)

// Each test has a public gateway certificate, a separate gateway client
// identity, a private hub, a fresh enrollment and a browser trust store.
func channelCertificate(t *testing.T, usage x509.ExtKeyUsage, names ...string) *tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	checkHubOperation(t, err)
	cert := &x509.Certificate{DNSNames: names, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{usage}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	checkHubOperation(t, err)
	leaf, err := x509.ParseCertificate(der)
	checkHubOperation(t, err)
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
}

func channelConfig(client *tls.Certificate) RemoteConf {
	pin := sha256.Sum256(client.Leaf.RawSubjectPublicKeyInfo)
	return RemoteConf{Control: true, ConnZone: controlZone, Wrap: "p.product.example", GatewayPin: hex.EncodeToString(pin[:])}
}

func newWrappedRemote(t *testing.T) *remoteEnv {
	t.Helper()
	h := testOperatorHub(t, true)
	h.startEnrollment(t, true)
	e := newShell(t)
	client := channelCertificate(t, x509.ExtKeyUsageClientAuth)
	ec := h.enrollment(t, client)
	conf := enrollShell(t, e.s.remote, ec)
	rm, err := openRemote(e.s)
	checkHubOperation(t, err)
	e.s.remote = rm
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(func() { cancel(); <-rm.done })
	checkHubOperation(t, rm.start(ctx, e.h))
	rm.mu.Lock()
	rm.nameLocked(deviceHome)
	name := rm.names[deviceHome]
	err = rm.saveLocked()
	rm.mu.Unlock()
	checkHubOperation(t, err)

	// The scoped host must have no second listener.
	checkHubOperation(t, rm.nc.FlushTimeout(5*time.Second))
	gw := h.connect(t, "gateway")
	data, _, _ := transport.DataSubjects(conf.Host)
	_, err = gw.Request(data, []byte("test"), 2*time.Second)
	if !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("expected no data listener: %v", err)
	}

	edge := h.connect(t, "control-gateway")
	public := channelCertificate(t, x509.ExtKeyUsageServerAuth, "*."+controlZone)
	roots := x509.NewCertPool()
	roots.AddCert(public.Leaf)
	gateway := func(identity *tls.Certificate) *http.Client {
		t.Helper()
		cfg := transport.GatewayConf{
			Control: true, ConnZone: controlZone, ClientCertificate: identity,
			Cert: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return public, nil },
		}
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
		checkHubOperation(t, err)
		go func() { _ = transport.Gateway(ctx, ln, edge, cfg) }()
		c := &http.Client{Timeout: 15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS13},
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
				},
			}}
		t.Cleanup(c.CloseIdleConnections)
		return c
	}
	for _, identity := range []*tls.Certificate{nil, channelCertificate(t, x509.ExtKeyUsageClientAuth)} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuerOf(rm.conn)+asMetaPath, nil)
		checkHubOperation(t, err)
		if res, err := gateway(identity).Do(req); err == nil {
			_ = res.Body.Close()
			t.Fatal("an untrusted gateway reached the listener")
		}
	}
	return &remoteEnv{shellEnv: e, control: gateway(client), homeHost: name}
}

func TestChannelTransport(t *testing.T) {
	r := newWrappedRemote(t)
	rm := r.s.remote
	origin := "https://" + r.homeHost
	issuer := issuerOf(rm.conn)
	check := func(method, path string, want int, header http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, issuer+path, nil)
		checkHubOperation(t, err)
		if header != nil {
			req.Header = header
		}
		res, err := r.control.Do(req)
		checkHubOperation(t, err)
		defer func() { _ = res.Body.Close() }()
		_, err = io.Copy(io.Discard, res.Body)
		checkHubOperation(t, err)
		if res.StatusCode != want {
			t.Fatalf("%s %s: got %d, want %d", method, path, res.StatusCode, want)
		}
	}
	const path = "/.webapps/channel"
	check("OPTIONS", path, 204, http.Header{"Origin": {origin}, "Access-Control-Request-Method": {"POST"}, "Access-Control-Request-Headers": {"content-type"}})
	check("GET", asMetaPath, 200, nil)
	for _, p := range []string{"/", pairPath, waitPath, "/shell/seat", "/shell/apps", "/shell/tools", "/apps/demo/", "/shell/steer", roomsPath, assistantPath + "fake", "/%6dcp", "/mcp?x=y", "/oauth/%74oken", path} {
		check("GET", p, 404, nil)
	}
	for _, header := range []http.Header{
		{}, {"Origin": {origin, origin}}, {"Origin": {origin + ".example"}},
		{"Origin": {origin}, "Cookie": {"id=secret"}}, {"Origin": {origin}, "Authorization": {"Bearer secret"}},
	} {
		check("POST", path, 404, header)
	}
	check("POST", oauthResource, 404, http.Header{"Origin": {origin}})
	check("POST", oauthResource, 404, http.Header{"Authorization": {"Bearer one", "Bearer two"}})
	check("POST", tokenPath, 404, http.Header{"Authorization": {"Bearer secret"}})
	check("GET", tokenPath, 404, nil)
	check("POST", path+"?a=b", 404, http.Header{"Origin": {origin}})
	res, body := r.do("POST", "/shell/remote/assistants/connect", `{"label":"Local test","create":true}`, nil)
	var grant struct{ URL, Code string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(body), &grant) != nil || grant.URL != issuer+oauthResource {
		t.Fatal("MCP sign-in changed the pinned endpoint")
	}
	r.deployOverControl(t, grant.URL, grant.Code)

	reopened, err := openRemote(r.s)
	checkHubOperation(t, err)
	if reopened.conn != rm.conn || reopened.names[deviceHome] != r.homeHost || len(reopened.assistants) != 1 {
		t.Fatal("restart lost the authorized chat, gateway name or home origin")
	}
	conf, _ := rm.confNow()
	conf.GatewayPin = strings.Repeat("0", sha256.Size*2)
	data, err := json.Marshal(conf)
	checkHubOperation(t, err)
	checkHubOperation(t, os.WriteFile(filepath.Join(rm.dir, "remote.json"), data, 0o600))
	changed, err := openRemote(r.s)
	checkHubOperation(t, err)
	if len(changed.assistants)+len(changed.clients) != 0 {
		t.Fatal("chat grant survived changing the gateway key")
	}
}

func TestChannelPolicy(t *testing.T) {
	id := channelCertificate(t, x509.ExtKeyUsageClientAuth)
	conf := channelConfig(id)
	checkHubOperation(t, conf.checkChannel())
	checkHubOperation(t, (RemoteConf{Own: true, Control: true}).checkChannel())
	for _, alter := range []func(*RemoteConf){
		func(c *RemoteConf) { c.Control = false },
		func(c *RemoteConf) { c.Zone = "old.example" },
		func(c *RemoteConf) { c.Home = homeName },
		func(c *RemoteConf) { c.Own = true },
		func(c *RemoteConf) { c.Pair = "pair.example" },
		func(c *RemoteConf) { c.Public = map[string]string{"pub.example": "demo"} },
		func(c *RemoteConf) { c.ConnZone = "" },
		func(c *RemoteConf) { c.Wrap = "" },
		func(c *RemoteConf) { c.Wrap = "127.0.0.1" },
		func(c *RemoteConf) { c.Wrap = "bad..zone" },
		func(c *RemoteConf) { c.Wrap = "*.page.example" },
		func(c *RemoteConf) { c.Wrap = c.ConnZone },
		func(c *RemoteConf) { c.Wrap = "p." + c.ConnZone },
		func(c *RemoteConf) { c.GatewayPin = "" },
		func(c *RemoteConf) { c.GatewayPin = strings.Repeat("!", 64) },
	} {
		changed := conf
		alter(&changed)
		if changed.checkChannel() == nil {
			t.Error("accepted incompatible channel configuration")
		}
	}
	peer := tls.ConnectionState{NegotiatedProtocol: "http/1.1", PeerCertificates: []*x509.Certificate{id.Leaf}}
	checkHubOperation(t, conf.verifyGateway(peer))
	peer.NegotiatedProtocol = "h2"
	if conf.verifyGateway(peer) == nil {
		t.Error("accepted unnegotiated protocol")
	}
	peer.NegotiatedProtocol = "http/1.1"
	id.Leaf.NotAfter = time.Now().Add(-time.Hour)
	if conf.verifyGateway(peer) == nil {
		t.Error("accepted expired client identity")
	}
	wrong := channelCertificate(t, x509.ExtKeyUsageServerAuth)
	peer.PeerCertificates = []*x509.Certificate{wrong.Leaf}
	if channelConfig(wrong).verifyGateway(peer) == nil {
		t.Error("accepted server-only identity")
	}
}

func TestChannelPageOrigins(t *testing.T) {
	cfg := channelConfig(channelCertificate(t, x509.ExtKeyUsageClientAuth))
	cfg.Host = "samplehost"
	rm := &remote{conf: cfg, names: map[string]string{}}
	for _, key := range []string{deviceHome, "demo", "other"} {
		rm.nameLocked(key)
		if got := rm.names[key]; !rm.ours(got) || strings.Contains(got, cfg.Host) || rm.keyFor(got) != key {
			t.Fatal("origin does not identify exactly one private page")
		}
	}
	home, app := rm.names[deviceHome], rm.names["demo"]
	if !strings.HasPrefix(home, "h") || !strings.HasPrefix(app, "a") {
		t.Fatal("wrong framing role")
	}
	loaded := &remote{conf: cfg, names: map[string]string{}}
	checkHubOperation(t, loaded.loadNames(rm.names))
	if loaded.keyFor(home) != deviceHome || loaded.keyFor(app) != "demo" {
		t.Fatal("lost page association")
	}
	for _, names := range []map[string]string{
		{deviceHome: app}, {"demo": home}, {"demo": app, "other": app}, {"../demo": app},
	} {
		loaded.names = map[string]string{}
		if loaded.loadNames(names) == nil {
			t.Fatal("cross-role or duplicate origin accepted")
		}
	}
	for _, name := range []string{
		transport.NewName(cfg.Host, cfg.Wrap), transport.NewSealedName(cfg.Host, cfg.Wrap),
		home + ".example", "q" + home[1:], app[1:],
	} {
		if rm.ours(name) {
			t.Fatal("unassigned or malformed page name")
		}
	}
}
