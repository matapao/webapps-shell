package shell

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/matapao/webapps-shell/internal/hubconfig"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/nats-io/nuid"
)

func checkHubOperation(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func hubKey(t *testing.T, create func() (nkeys.KeyPair, error)) (nkeys.KeyPair, string) {
	t.Helper()
	key, err := create()
	checkHubOperation(t, err)
	t.Cleanup(key.Wipe)
	pub, err := key.PublicKey()
	checkHubOperation(t, err)
	return key, pub
}

type operatorHub struct {
	url, caFile string
	account     nkeys.KeyPair
	users       map[string]nats.Option
	channel     *EnrollmentSigner
	public      map[string]string
}

// Each test owns the hub's CA, operator, system and application accounts.
// Only users signed for this hub can connect, even on the loopback interface.
func newOperatorHub(t *testing.T) *operatorHub {
	t.Helper()
	return testOperatorHub(t, false)
}

func testOperatorHub(t *testing.T, withChannel bool) *operatorHub {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	checkHubOperation(t, err)
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		NotBefore:   time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	checkHubOperation(t, err)
	caFile := filepath.Join(t.TempDir(), "hub-ca.pem")
	checkHubOperation(t, os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))

	op, opID := hubKey(t, nkeys.CreateOperator)
	_, sysID := hubKey(t, nkeys.CreateAccount)
	account, accountID := hubKey(t, nkeys.CreateAccount)
	claims := jwt.NewOperatorClaims(opID)
	claims.SystemAccount = sysID
	opJWT, err := claims.Encode(op)
	checkHubOperation(t, err)
	h := &operatorHub{caFile: caFile, account: account, users: make(map[string]nats.Option), public: make(map[string]string)}
	roles := []string{"gateway", "control-gateway", "enroll-public", "enroll-service", "tap"}
	ac := jwt.NewAccountClaims(accountID)
	var signer nkeys.KeyPair
	if withChannel {
		roles = append(roles, "channel-enroll-public", "channel-enroll-service")
		var pub string
		signer, pub = hubKey(t, nkeys.CreateAccount)
		ac.SigningKeys.AddScopedSigner(ChannelSignerScope(pub))
	}
	resolver := &server.MemAccResolver{}
	systemJWT, err := jwt.NewAccountClaims(sysID).Encode(op)
	checkHubOperation(t, err)
	accountJWT, err := ac.Encode(op)
	checkHubOperation(t, err)
	checkHubOperation(t, resolver.Store(sysID, systemJWT))
	checkHubOperation(t, resolver.Store(accountID, accountJWT))
	if withChannel {
		h.channel, err = NewEnrollmentSigner(signer, accountID, testJWTFile(t, opJWT), testJWTFile(t, accountJWT))
		checkHubOperation(t, err)
	}
	ns, err := server.NewServer(&server.Options{
		Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true, TLS: true,
		TLSConfig:        &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}, MinVersion: tls.VersionTLS12},
		TrustedOperators: []*jwt.OperatorClaims{claims}, SystemAccount: sysID, AccountResolver: resolver,
	})
	checkHubOperation(t, err)
	t.Cleanup(ns.Shutdown)
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("operator hub did not start")
	}
	h.url = strings.Replace(ns.ClientURL(), "nats://", "tls://", 1)
	for _, role := range roles {
		key, id := hubKey(t, nkeys.CreateUser)
		user := jwt.NewUserClaims(id)
		user.Name = role
		if role == "tap" {
			user.Sub.Allow.Add(">")
			user.Pub.Allow.Add("test.barrier")
		} else {
			user.Permissions, err = hubconfig.Permissions(role)
			checkHubOperation(t, err)
		}
		token, err := user.Encode(account)
		checkHubOperation(t, err)
		h.users[role] = nats.UserJWT(func() (string, error) { return token, nil }, key.Sign)
		if withChannel && strings.HasSuffix(role, "-public") {
			seed, err := key.Seed()
			checkHubOperation(t, err)
			creds, err := jwt.FormatUserConfig(token, seed)
			checkHubOperation(t, err)
			h.public[role] = string(creds)
		}
	}
	return h
}

func (h *operatorHub) hostCreds(t *testing.T, name string) string {
	t.Helper()
	key, id := hubKey(t, nkeys.CreateUser)
	token, err := hostClaims(id, name).Encode(h.account)
	checkHubOperation(t, err)
	seed, err := key.Seed()
	checkHubOperation(t, err)
	defer clear(seed)
	creds, err := jwt.FormatUserConfig(token, seed)
	checkHubOperation(t, err)
	defer clear(creds)
	path := filepath.Join(t.TempDir(), "host.creds")
	checkHubOperation(t, os.WriteFile(path, creds, 0o600))
	return path
}

func (h *operatorHub) connect(t *testing.T, role string) *nats.Conn {
	t.Helper()
	if h.users[role] == nil {
		t.Fatalf("no user for %s", role)
	}
	inbox := "_INBOX." + strings.TrimSuffix(role, "-gateway")
	nc, err := transport.ConnectHub(h.url, h.users[role], nats.NoReconnect(), nats.RootCAs(h.caFile), nats.CustomInboxPrefix(inbox))
	checkHubOperation(t, err)
	t.Cleanup(nc.Close)
	return nc
}

func TestChannelEnrollmentPermissions(t *testing.T) {
	h := testOperatorHub(t, true)
	const subject = "webapps.enroll.channel"
	for _, probe := range []struct{ role, target string }{
		{"channel-enroll-public", "webapps.enroll"},
		{"channel-enroll-public", "_INBOX.enroll-public.test"},
		{"channel-enroll-public", "control.other.open"},
		{"channel-enroll-service", "webapps.enroll"},
		{"channel-enroll-service", subject}, // only the assigned queue may receive
		{"enroll-public", subject},
		{"enroll-public", "_INBOX.channel-enroll-public.test"},
		{"enroll-service", subject},
	} {
		pub, sub := h.connect(t, probe.role), h.connect(t, probe.role)
		checkHubOperation(t, pub.Publish(probe.target, nil))
		checkPermission(t, pub, "publish", probe.target, false)
		_, err := sub.SubscribeSync(probe.target)
		checkHubOperation(t, err)
		checkPermission(t, sub, "subscribe", probe.target, false)
	}
	wrong := h.connect(t, "channel-enroll-service")
	_, err := wrong.QueueSubscribeSync(subject, "enroll")
	checkHubOperation(t, err)
	checkPermission(t, wrong, "subscribe", subject, false)
}

func TestHubPermissions(t *testing.T) {
	h := newOperatorHub(t)
	name, credentials := enrollAtHub(t, h.account, h.connect(t, "enroll-service"), h.connect(t, "enroll-public"))
	h.users["host"] = credentials
	checkHubStream(t, name, h.connect(t, "host"), h.connect(t, "gateway"), "tunnel", transport.Listen)
	checkHubStream(t, name, h.connect(t, "host"), h.connect(t, "control-gateway"), "control", transport.ListenControl)

	// The expectations here are independent of the policies used to issue credentials.
	data, control := "tunnel."+name+".", "control."+name+"."
	for _, role := range []string{"gateway", "control-gateway", "enroll-public", "enroll-service", "host"} {
		t.Run(role, func(t *testing.T) {
			for _, row := range []struct{ subject, publish, subscribe string }{
				{"webapps.enroll", "enroll-public", "enroll-service"},
				{"webapps.other", "", ""},
				{data + "open", "gateway", "host"},
				{data + "s.up", "gateway", "host"},
				{data + "s.down", "host", "gateway"},
				{"tunnel.other.open", "gateway", ""},
				{"tunnel.other.s.up", "gateway", ""},
				{"tunnel.other.s.down", "", "gateway"},
				{control + "open", "control-gateway", "host"},
				{control + "s.up", "control-gateway", "host"},
				{control + "s.down", "host", "control-gateway"},
				{"control.other.open", "control-gateway", ""},
				{"control.other.s.up", "control-gateway", ""},
				{"control.other.s.down", "", "control-gateway"},
				{"_INBOX.gateway.test", "", "gateway"},
				{"_INBOX.control.test", "", "control-gateway"},
				{"_INBOX.other.test", "", ""},
				{"_INBOX.enroll-public.test", "", "enroll-public"},
				{"unrelated", "", ""},
			} {
				// Each operation gets a fresh connection so a stale denial
				// can never satisfy a later check.
				p := h.connect(t, role)
				checkHubOperation(t, p.Publish(row.subject, nil))
				checkPermission(t, p, "publish", row.subject, row.publish == role)
				s := h.connect(t, role)
				_, err := s.SubscribeSync(row.subject)
				checkHubOperation(t, err)
				checkPermission(t, s, "subscribe", row.subject, slices.Contains(strings.Fields(row.subscribe), role))
			}
		})
	}
}

func checkPermission(t *testing.T, nc *nats.Conn, op, subject string, allowed bool) {
	t.Helper()
	// Flush waits for the broker's response. A timeout is never proof of denial.
	checkHubOperation(t, nc.FlushTimeout(5*time.Second))
	err := nc.LastError()
	if allowed && err != nil || !allowed && !errors.Is(err, nats.ErrPermissionViolation) {
		t.Errorf("%s %s, allowed %t, got %v", op, subject, allowed, err)
	}
}

func enrollAtHub(t *testing.T, account nkeys.KeyPair, service, public *nats.Conn) (string, nats.Option) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan error, 1)
	go func() { done <- ServeEnroll(ctx, service, account, "") }()
	defer func() {
		cancel()
		checkHubOperation(t, <-done)
	}()
	key, id := hubKey(t, nkeys.CreateUser)
	ask, err := json.Marshal(map[string]string{"key": id})
	checkHubOperation(t, err)
	var reply *nats.Msg
	for { // Until ServeEnroll has subscribed the broker returns no responders.
		reply, err = public.RequestWithContext(ctx, "webapps.enroll", ask)
		if !errors.Is(err, nats.ErrNoResponders) {
			break
		}
	}
	checkHubOperation(t, err)
	var issued struct{ JWT string }
	checkHubOperation(t, json.Unmarshal(reply.Data, &issued))
	claim, err := jwt.DecodeUserClaims(issued.JWT)
	checkHubOperation(t, err)
	denySecondReply(t, service, reply.Subject)
	return claim.Name, nats.UserJWT(func() (string, error) { return issued.JWT, nil }, key.Sign)
}

func checkHubStream(t *testing.T, name string, host, gateway *nats.Conn, channel string, listen func(*nats.Conn, string) (*transport.Listener, error)) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	listener, err := listen(host, name)
	checkHubOperation(t, err)
	defer func() { _ = listener.Close() }()
	// Make the open request here to keep the reply subject for a second reply.
	prefix, id := channel+"."+name+".", nuid.Next()
	down, err := gateway.SubscribeSync(prefix + id + ".down")
	checkHubOperation(t, err)
	reply, err := gateway.RequestWithContext(ctx, prefix+"open", []byte(id))
	checkHubOperation(t, err)
	if string(reply.Data) != "ok" {
		t.Fatal("the host refused its own stream")
	}
	conn, err := listener.Accept()
	checkHubOperation(t, err)
	defer func() { _ = conn.Close() }()
	checkHubOperation(t, conn.SetDeadline(time.Now().Add(5*time.Second)))
	checkHubOperation(t, gateway.Publish(prefix+id+".up", []byte("up")))
	var buf [2]byte
	_, err = io.ReadFull(conn, buf[:])
	checkHubOperation(t, err)
	_, err = conn.Write([]byte("down"))
	checkHubOperation(t, err)
	msg, err := down.NextMsgWithContext(ctx)
	checkHubOperation(t, err)
	if string(buf[:]) != "up" || string(msg.Data) != "down" {
		t.Fatal("the stream did not carry both messages")
	}
	denySecondReply(t, host, reply.Subject)
}

func denySecondReply(t *testing.T, nc *nats.Conn, inbox string) {
	t.Helper()
	checkHubOperation(t, nc.LastError())
	checkHubOperation(t, nc.Publish(inbox, nil))
	checkHubOperation(t, nc.FlushTimeout(5*time.Second))
	if err := nc.LastError(); !errors.Is(err, nats.ErrPermissionViolation) {
		t.Errorf("second reply on %s, want permission violation, got %v", inbox, err)
	}
}
