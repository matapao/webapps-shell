package tunnel

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// A name is random, says nothing but where it routes, and routes there alone.
func TestNames(t *testing.T) {
	a, b := NewName("h3h3h3h3", "zone.test"), NewName("h3h3h3h3", "zone.test")
	if a == b || !strings.HasSuffix(a, "h3h3h3h3.zone.test") || len(strings.Split(a, ".")[0]) != randLen+8 || !ValidName(a) {
		t.Fatalf("names %q %q", a, b)
	}
	if h, ok := HostOf(strings.ToUpper(a), "zone.test"); !ok || h != "h3h3h3h3" {
		t.Fatalf("host of %q: %q %v", a, h, ok)
	}
	for _, n := range []string{
		"zone.test", "h3h3h3h3.zone.test", // no random part
		strings.Repeat("1", randLen) + "h3h3h3h3.zone.test", // not rand.Text's letters
		strings.Repeat("a", randLen) + "h3.zone.test",       // no host's name
		"x." + a, // a label more
		strings.Replace(a, ".zone.test", ".other.test", 1), // another zone
	} {
		if h, ok := HostOf(n, "zone.test"); ok {
			t.Errorf("%q routes to %q", n, h)
		}
	}
	if _, ok := HostOf(a, ""); ok {
		t.Error("a gateway with no zone routes a zone's name")
	}
	for _, n := range []string{"", ".a", "a.", "a b", "a/b", strings.Repeat("a", 254)} {
		if ValidName(n) {
			t.Errorf("%q is a name", n)
		}
	}
}

// A random name under the zone: the gateway ends the device's TLS with the
// zone's certificate, and the host gets what the device sent, and the name, as
// it came, with nothing added (no X-Forwarded-For, Forwarded or Via); over
// HTTP/1.1 and HTTP/2 alike. Another shape of name, or a host
// the hub doesn't have, gets nothing.
func TestGatewayZone(t *testing.T) {
	connect := hub(t)
	host, gwc := connect(), connect()
	ln, err := Listen(host, "h3h3h3h3")
	if err != nil {
		t.Fatal(err)
	}
	name := NewName("h3h3h3h3", "zone.test")
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(3), DNSNames: []string{"*.zone.test"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, _ := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	leaf, _ := x509.ParseCertificate(der)
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	cert := &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}

	type seen struct{ name, host, proto, added string }
	var mu sync.Mutex
	var got []seen
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	type nameKey struct{}
	srv := &http.Server{
		Protocols: protocols,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			return context.WithValue(ctx, nameKey{}, NameOf(c))
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			added := ""
			for k := range r.Header {
				if k != "Accept-Encoding" && k != "User-Agent" { // the client's own
					added += k + " "
				}
			}
			n, _ := r.Context().Value(nameKey{}).(string)
			got = append(got, seen{n, r.Host, r.Proto, added})
			mu.Unlock()
			_, _ = io.WriteString(w, "ok")
		}),
		ReadHeaderTimeout: 5 * time.Second,
	}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })

	pub, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		_ = Gateway(ctx, pub, gwc, GatewayConf{Zone: "zone.test",
			Cert: func(*tls.ClientHelloInfo) (*tls.Certificate, error) { return cert, nil }})
	}()
	get := func(name string, h2 bool) (string, error) {
		tr := &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS13},
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "tcp", pub.Addr().String())
			},
			ForceAttemptHTTP2: h2,
		}
		if !h2 {
			tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
		}
		client := &http.Client{Timeout: 5 * time.Second, Transport: tr}
		defer client.CloseIdleConnections()
		req, _ := http.NewRequestWithContext(context.Background(), "GET", "https://"+name+"/", nil)
		res, err := client.Do(req)
		if err != nil {
			return "", err
		}
		defer func() { _ = res.Body.Close() }()
		b, err := io.ReadAll(res.Body)
		return string(b), err
	}
	for _, h2 := range []bool{false, true} {
		if body, err := get(name, h2); err != nil || body != "ok" {
			t.Fatalf("h2 %v: %q %v", h2, body, err)
		}
	}
	mu.Lock()
	if len(got) != 2 || got[0] != (seen{name, name, "HTTP/1.1", ""}) || got[1] != (seen{name, name, "HTTP/2.0", ""}) {
		t.Errorf("the host saw %+v", got)
	}
	mu.Unlock()
	for _, n := range []string{"plain.zone.test", NewName("h4h4h4h4", "zone.test")} {
		if body, err := get(n, false); err == nil {
			t.Errorf("%s was answered: %q", n, body)
		}
	}
}
