package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/matapao/webapps-shell/internal/shell"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/nats-io/nuid"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestOfflineFiles(t *testing.T) {
	out := filepath.Join(t.TempDir(), "new")
	const ip = "10.25.0.7"
	for _, tt := range []struct{ domain, ip string }{
		{"bad.example\nEXTRA_ROUTES=bad", ip}, {"*.example", ip}, {"infra.example", "192.0.2.1"},
	} {
		if err := issue(out, tt.domain, tt.ip, false, false); err == nil {
			t.Fatalf("accepted %q or %q", tt.domain, tt.ip)
		}
	}
	check(t, issue(out, "infra.example", ip, false, false))
	if err := issue(out, "infra.example", ip, false, false); !errors.Is(err, os.ErrExist) {
		t.Fatal("issuer must refuse an existing destination", err)
	}
	root, err := os.OpenRoot(out)
	check(t, err)
	defer func() { _ = root.Close() }()
	for _, name := range []string{"offline/operator.seed", "offline/account.seed", "offline/system.seed", "enroll-service/signer.seed"} {
		seed, err := root.ReadFile(name)
		check(t, err)
		k, err := nkeys.FromSeed(seed)
		check(t, err)
		k.Wipe()
	}
	check(t, filepath.Walk(out, func(_ string, info os.FileInfo, err error) error {
		if err == nil && runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
			t.Errorf("unexpected permissions on %s", info.Name())
		}
		return err
	}))
	ec, err := shell.ReadEnroll(filepath.Join(out, "installer", "enroll.json"))
	check(t, err)
	if ec.Hub != "tls://hub.infra.example:4222" || !ec.Own || !ec.Control || ec.Zone != "d.infra.example" ||
		ec.Pair != "pair.infra.example" || ec.ConnZone != "c.infra.example" {
		t.Fatal("installer must select sealed names and control streams")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM([]byte(ec.CA)) {
		t.Fatal("missing installer trust root")
	}
	// The renewal hook publishes one private PEM bundle. Check that the
	// gateway can open a certificate and key from that same path.
	chain, err := root.ReadFile("nats/hub.pem")
	check(t, err)
	key, err := root.ReadFile("nats/hub-key.pem")
	check(t, err)
	check(t, root.WriteFile("edge-bundle.pem", append(chain, key...), 0o600))
	bundle := filepath.Join(out, "edge-bundle.pem")
	cert, err := transport.CertFiles(bundle, bundle)(nil)
	check(t, err)
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	check(t, err)
	for _, name := range []string{"hub.infra.example", ip, "127.0.0.1"} {
		_, err := leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: name})
		check(t, err)
	}
}

func TestApexHub(t *testing.T) {
	out := filepath.Join(t.TempDir(), "apex")
	check(t, issue(out, "infra.example", "10.25.0.7", false, true))
	ec, err := shell.ReadEnroll(filepath.Join(out, "installer", "enroll.json"))
	check(t, err)
	if ec.Hub != "tls://infra.example:4222" || ec.Zone != "d.infra.example" ||
		ec.Pair != "pair.infra.example" || ec.ConnZone != "c.infra.example" {
		t.Fatal("apex mode must change only the hub address")
	}
	cert, err := transport.CertFiles(filepath.Join(out, "nats", "hub.pem"), filepath.Join(out, "nats", "hub-key.pem"))(nil)
	check(t, err)
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	check(t, err)
	check(t, leaf.VerifyHostname("infra.example"))
	if leaf.VerifyHostname("hub.infra.example") == nil {
		t.Fatal("unexpected extra name on hub certificate")
	}
}

// Run the generated NATS configuration with the real enrollment service. The
// public enrollment credential can get a host signed by the delegated key,
// and that host can take both edges' streams.
func TestLabHub(t *testing.T) {
	out := filepath.Join(t.TempDir(), "lab")
	check(t, issue(out, "infra.example", "", true, false))
	opts, err := server.ProcessConfigFile(filepath.Join(out, "nats", "nats.conf"))
	check(t, err)
	if opts.Host != "127.0.0.1" || opts.HTTPHost != "127.0.0.1" || opts.TLSConfig == nil || len(opts.TrustedOperators) != 1 {
		t.Fatal("expected an isolated TLS operator hub")
	}
	opts.Port, opts.HTTPPort, opts.NoSigs, opts.NoLog = -1, 0, true, true
	ns, err := server.NewServer(opts)
	check(t, err)
	t.Cleanup(ns.Shutdown)
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("hub did not start")
	}
	ec, err := shell.ReadEnroll(filepath.Join(out, "installer", "enroll.json"))
	check(t, err)
	if ec.Hub != "tls://127.0.0.1:4222" {
		t.Fatal("lab enrollment must stay on loopback")
	}
	connect := func(auth nats.Option, inbox string) *nats.Conn {
		t.Helper()
		nc, err := transport.ConnectHub(strings.Replace(ns.ClientURL(), "nats:", "tls:", 1), auth,
			nats.RootCAs(filepath.Join(out, "offline", "hub-ca.pem")), nats.NoReconnect(), nats.CustomInboxPrefix("_INBOX."+inbox))
		check(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
	service := func(role, inbox string) *nats.Conn {
		return connect(nats.UserCredentials(filepath.Join(out, role, role+".creds")), inbox)
	}
	root, err := os.OpenRoot(out)
	check(t, err)
	defer func() { _ = root.Close() }()
	seed, err := root.ReadFile("enroll-service/signer.seed")
	check(t, err)
	signer, err := nkeys.FromSeed(seed)
	check(t, err)
	defer signer.Wipe()
	settings, err := root.ReadFile("enroll-service/settings")
	check(t, err)
	account := strings.TrimPrefix(strings.TrimSpace(string(settings)), "ACCOUNT=")
	svc := service("enroll-service", "service")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	go func() { done <- shell.ServeEnroll(ctx, svc, signer, account) }()
	defer func() { cancel(); check(t, <-done) }()

	pubFile := filepath.Join(t.TempDir(), "public.creds")
	check(t, os.WriteFile(pubFile, []byte(ec.Creds), 0o600))
	public := connect(nats.UserCredentials(pubFile), "enroll-public")
	key, err := nkeys.CreateUser()
	check(t, err)
	defer key.Wipe()
	id, err := key.PublicKey()
	check(t, err)
	ask, err := json.Marshal(map[string]string{"key": id})
	check(t, err)
	var reply *nats.Msg
	for {
		reply, err = public.RequestWithContext(ctx, "webapps.enroll", ask)
		if !errors.Is(err, nats.ErrNoResponders) {
			break
		}
	}
	check(t, err)
	var issued struct{ JWT string }
	check(t, json.Unmarshal(reply.Data, &issued))
	claim, err := jwt.DecodeUserClaims(issued.JWT)
	check(t, err)
	if claim.IssuerAccount != account || claim.Subject != id {
		t.Fatal("wrong account or host key")
	}
	host := connect(nats.UserJWT(func() (string, error) { return issued.JWT, nil }, key.Sign), "host")
	for _, edge := range []struct {
		role, inbox, channel string
		listen               func(*nats.Conn, string) (*transport.Listener, error)
	}{
		{"gateway", "gateway", "tunnel", transport.Listen},
		{"control-gateway", "control", "control", transport.ListenControl},
	} {
		ln, err := edge.listen(host, claim.Name)
		check(t, err)
		gw := service(edge.role, edge.inbox)
		msg, err := gw.RequestWithContext(ctx, edge.channel+"."+claim.Name+".open", []byte(nuid.Next()))
		check(t, err)
		check(t, ln.Close())
		if string(msg.Data) != "ok" {
			t.Errorf("host refused %s", edge.role)
		}
	}
}
