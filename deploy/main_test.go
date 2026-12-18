package main

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/matapao/webapps-shell/internal/hubconfig"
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
		if err := issue(out, tt.domain, "", "", tt.ip, false, false); err == nil {
			t.Fatalf("accepted %q or %q", tt.domain, tt.ip)
		}
	}
	check(t, issue(out, "infra.example", "", "", ip, false, false))
	if err := issue(out, "infra.example", "", "", ip, false, false); !errors.Is(err, os.ErrExist) {
		t.Fatal("issuer must refuse an existing destination", err)
	}
	root, err := os.OpenRoot(out)
	check(t, err)
	defer func() { _ = root.Close() }()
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

func TestConnectorZone(t *testing.T) {
	out := filepath.Join(t.TempDir(), "new")
	const domain, ip = "infra.example", "10.25.0.7"
	if err := issue(out, "shared.infra.example", domain, "", ip, false, true); err == nil {
		t.Fatal("connector wildcard would cover the hub")
	}
	for _, zone := range []string{"*.product.example", "bad.example\nHUB=other", domain, "hub.infra.example",
		"pair.infra.example", "d.infra.example", "connect.d.infra.example"} {
		if err := issue(out, domain, zone, "", ip, false, true); err == nil {
			t.Fatalf("accepted connector zone %q", zone)
		}
	}
	check(t, issue(out, domain, "connect.product.example", "", ip, false, true))
	ec, err := shell.ReadEnroll(filepath.Join(out, "installer", "enroll.json"))
	check(t, err)
	if !ec.Control || ec.ConnZone != "connect.product.example" || ec.Hub != "tls://infra.example:4222" ||
		!ec.Own || ec.Zone != "d.infra.example" || ec.Pair != "pair.infra.example" {
		t.Fatal("wrong installer routing")
	}
	root, err := os.OpenRoot(out)
	check(t, err)
	defer func() { _ = root.Close() }()
	for name, want := range map[string]string{
		"control-gateway": "HUB=tls://10.25.0.7:4222\nZONE=connect.product.example\n",
		"gateway":         "ZONE=d.infra.example\nPAIR=pair.infra.example\nEXTRA_ROUTES=\n",
	} {
		got, err := root.ReadFile(filepath.Join(name, "settings"))
		check(t, err)
		if string(got) != want {
			t.Errorf("wrong settings for %s", name)
		}
	}
}

func TestApexHub(t *testing.T) {
	out := filepath.Join(t.TempDir(), "apex")
	check(t, issue(out, "infra.example", "", "", "10.25.0.7", false, true))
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

func TestWrappedGatewayUsesHubDNS(t *testing.T) {
	const domain, wrap = "infra.example", "p.product.example"
	out := filepath.Join(t.TempDir(), "dns")
	if issue(out, domain, "", "", "", false, true) == nil || issue(out, domain, "", wrap, "192.0.2.1", false, true) == nil {
		t.Fatal("missing legacy private address or invalid override accepted")
	}
	check(t, issue(out, domain, "", wrap, "", false, true))
	root, err := os.OpenRoot(out)
	check(t, err)
	defer func() { _ = root.Close() }()
	settings, err := root.ReadFile("control-gateway/settings")
	check(t, err)
	if !strings.HasPrefix(string(settings), "HUB=tls://infra.example:4222\n") {
		t.Fatal("gateway must use the public hub name")
	}
	cert, err := tls.LoadX509KeyPair(filepath.Join(out, "nats", "hub.pem"), filepath.Join(out, "nats", "hub-key.pem"))
	check(t, err)
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	check(t, err)
	check(t, leaf.VerifyHostname(domain))
	check(t, leaf.VerifyHostname("127.0.0.1"))
	if len(leaf.IPAddresses) != 1 || len(leaf.DNSNames) != 1 {
		t.Fatal("certificate must cover only hub DNS and local enrollment")
	}
}

// Run the generated NATS configuration with the real enrollment service. The
// public enrollment credential can get a host signed by the delegated key,
// and that host can take both edges' streams.
func TestLabHub(t *testing.T) {
	t.Run("legacy", func(t *testing.T) { testLabHub(t, "") })
	t.Run("one-channel", func(t *testing.T) { testLabHub(t, "p.product.example") })
}

// Read the offline backup exactly as a future operator would. A working broker
// alone cannot prove the archived signing keys can reissue its credentials.
func checkAuthority(t *testing.T, root *os.Root, ec *shell.EnrollConf, account string) nkeys.KeyPair {
	t.Helper()
	read := func(name string) []byte {
		b, err := root.ReadFile(name)
		check(t, err)
		t.Cleanup(func() { clear(b) })
		return b
	}
	identity := func(name string) (nkeys.KeyPair, string) {
		key, err := nkeys.FromSeed(read("offline/" + name + ".seed"))
		check(t, err)
		t.Cleanup(key.Wipe)
		id, err := key.PublicKey()
		check(t, err)
		return key, id
	}
	_, operatorID := identity("operator")
	_, operatorSigner := identity("operator-signer")
	principal, accountID := identity("account")
	_, accountSigner := identity("account-signer")
	_, systemID := identity("system")
	op, err := jwt.DecodeOperatorClaims(string(read("offline/operator.jwt")))
	check(t, err)
	if op.Subject != operatorID || op.Issuer != operatorID || !op.StrictSigningKeyUsage ||
		op.SystemAccount != systemID || len(op.SigningKeys) != 1 || op.SigningKeys[0] != operatorSigner || operatorSigner == operatorID {
		t.Fatal("operator must delegate account issuance to the archived signing key")
	}
	app, err := jwt.DecodeAccountClaims(string(read("offline/account.jwt")))
	check(t, err)
	system, err := jwt.DecodeAccountClaims(string(read("offline/system.jwt")))
	check(t, err)
	if !op.DidSign(app) || !op.DidSign(system) || app.Subject != accountID || app.Subject != account || system.Subject != systemID ||
		!app.StrictSigningKeyUsage || len(app.SigningKeys) != 2 || app.SigningKeys[ec.HostSigner] == nil || accountSigner == accountID {
		t.Fatal("unexpected account delegation")
	}
	route := hubconfig.EnrollmentFor(ec.Wrap != "")
	creds := map[string][]byte{
		route.Public:      []byte(ec.Creds),
		route.Service:     read("enroll-service/enroll-service.creds"),
		"control-gateway": read("control-gateway/control-gateway.creds"),
	}
	if ec.Wrap == "" {
		creds["gateway"] = read("gateway/gateway.creds")
	}
	for role, data := range creds {
		token, err := jwt.ParseDecoratedJWT(data)
		check(t, err)
		claim, err := jwt.DecodeUserClaims(token)
		check(t, err)
		want, err := hubconfig.Permissions(role)
		check(t, err)
		if claim.Name != role || claim.Issuer != accountSigner || claim.IssuerAccount != account || !app.DidSign(claim) ||
			claim.BearerToken || !reflect.DeepEqual(claim.Permissions, want) {
			t.Fatalf("wrong signer or permissions for %s", role)
		}
	}
	return principal
}

func testLabHub(t *testing.T, wrap string) {
	out := filepath.Join(t.TempDir(), "lab")
	check(t, issue(out, "infra.example", "", wrap, "", true, false))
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
	defer clear(seed)
	signer, err := nkeys.FromSeed(seed)
	check(t, err)
	defer signer.Wipe()
	settings, err := root.ReadFile("enroll-service/settings")
	check(t, err)
	first, _, _ := strings.Cut(string(settings), "\n")
	account := strings.TrimPrefix(first, "ACCOUNT=")
	principal := checkAuthority(t, root, ec, account)
	if !strings.Contains(string(settings), "ENROLL_POLICY=") {
		t.Fatal("missing enrollment signing policy")
	}
	if wrap != "" {
		if ec.Wrap != wrap || ec.Zone != "" || ec.Own || !ec.Control || ec.Pair != "" || ec.GatewayPin == "" {
			t.Fatal("incorrect single-channel settings")
		}
		for _, field := range []string{"hostSigner", "gatewayPin", "wrap", "control"} {
			raw, err := json.Marshal(ec)
			check(t, err)
			var config map[string]json.RawMessage
			check(t, json.Unmarshal(raw, &config))
			delete(config, field)
			bad, err := json.Marshal(config)
			check(t, err)
			if _, err := shell.InstallerEnrollment(bad); err == nil {
				t.Fatalf("accepted missing %s", field)
			}
		}
		if _, err := root.Stat("gateway"); !errors.Is(err, os.ErrNotExist) {
			t.Fatal("created a second gateway")
		}
		gateway, err := root.ReadFile("control-gateway/settings")
		check(t, err)
		if !strings.Contains(string(gateway), "CLIENT_IDENTITY=") {
			t.Fatal("missing gateway authentication")
		}
		cert, err := tls.LoadX509KeyPair(filepath.Join(out, "control-gateway", "client.pem"), filepath.Join(out, "control-gateway", "client-key.pem"))
		check(t, err)
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		check(t, err)
		digest := sha256.Sum256(leaf.RawSubjectPublicKeyInfo)
		if hex.EncodeToString(digest[:]) != ec.GatewayPin {
			t.Fatal("installer does not pin the generated gateway identity")
		}
	}
	operatorFile := filepath.Join(out, "enroll-service", "operator.jwt")
	accountFile := filepath.Join(out, "enroll-service", "account.jwt")
	grant, err := shell.NewEnrollmentSigner(signer, account, operatorFile, accountFile)
	check(t, err)
	svc := service("enroll-service", "service")
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	go func() { done <- grant.Serve(ctx, svc) }()
	defer func() { cancel(); check(t, <-done) }()

	pubFile := filepath.Join(t.TempDir(), "public.creds")
	check(t, os.WriteFile(pubFile, []byte(ec.Creds), 0o600))
	inbox, subject := "enroll-public", "webapps.enroll"
	if wrap != "" {
		inbox, subject = "channel-enroll-public", "webapps.enroll.channel"
	}
	public := connect(nats.UserCredentials(pubFile), inbox)
	key, err := nkeys.CreateUser()
	check(t, err)
	defer key.Wipe()
	id, err := key.PublicKey()
	check(t, err)
	// A valid signature from the account identity itself must be refused.
	direct, err := jwt.NewUserClaims(id).Encode(principal)
	check(t, err)
	nc, err := transport.ConnectHub(strings.Replace(ns.ClientURL(), "nats:", "tls:", 1),
		nats.UserJWT(func() (string, error) { return direct, nil }, key.Sign), nats.NoReconnect(),
		nats.RootCAs(filepath.Join(out, "offline", "hub-ca.pem")))
	if nc != nil {
		nc.Close()
	}
	if !errors.Is(err, nats.ErrAuthorization) {
		t.Fatalf("expected strict operator to reject a direct account signature, got %v", err)
	}
	ask, err := json.Marshal(map[string]string{"key": id})
	check(t, err)
	var reply *nats.Msg
	for {
		reply, err = public.RequestWithContext(ctx, subject, ask)
		if !errors.Is(err, nats.ErrNoResponders) {
			break
		}
	}
	check(t, err)
	var issued struct{ JWT string }
	check(t, json.Unmarshal(reply.Data, &issued))
	claim, err := jwt.DecodeUserClaims(issued.JWT)
	check(t, err)
	if claim.IssuerAccount != account || claim.Subject != id || claim.Issuer != ec.HostSigner || !claim.HasEmptyPermissions() {
		t.Fatal("wrong account or scoped host identity")
	}
	// The shell must accept the scoped host even on the legacy two-edge path.
	hostSeed, err := key.Seed()
	check(t, err)
	defer clear(hostSeed)
	creds, err := jwt.FormatUserConfig(issued.JWT, hostSeed)
	check(t, err)
	defer clear(creds)
	hostFile := filepath.Join(t.TempDir(), "host.creds")
	check(t, os.WriteFile(hostFile, creds, 0o600))
	joined, err := shell.RemoteJoin(t.TempDir(), shell.RemoteConf{
		Hub: ec.Hub, Zone: ec.Zone, Own: ec.Own, Pair: ec.Pair, ConnZone: ec.ConnZone,
		Control: ec.Control, Wrap: ec.Wrap, GatewayPin: ec.GatewayPin, HostSigner: ec.HostSigner,
	}, hostFile, filepath.Join(out, "offline", "hub-ca.pem"))
	check(t, err)
	if joined.Host != claim.Name || !joined.Pinned {
		t.Fatal("shell did not retain the host and hub trust root")
	}
	auth := nats.UserJWT(func() (string, error) { return issued.JWT, nil }, key.Sign)
	host := connect(auth, "host")
	for _, edge := range []struct {
		role, inbox, channel string
		listen               func(*nats.Conn, string) (*transport.Listener, error)
	}{
		{"gateway", "gateway", "tunnel", transport.Listen},
		{"control-gateway", "control", "control", transport.ListenControl},
	} {
		if wrap != "" && edge.channel == "tunnel" {
			denied := connect(auth, "host")
			_, err := denied.SubscribeSync("tunnel." + claim.Name + ".open")
			check(t, err)
			check(t, denied.FlushTimeout(5*time.Second))
			if !errors.Is(denied.LastError(), nats.ErrPermissionViolation) {
				t.Fatal("wrapped host could open the legacy channel")
			}
			continue
		}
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
