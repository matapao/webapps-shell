package shell

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

func testJWTFile(t *testing.T, token string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "claim.jwt")
	checkHubOperation(t, os.WriteFile(file, []byte(token+"\n"), 0o600))
	return file
}

func TestEnrollmentSignerAuthority(t *testing.T) {
	op, id := hubKey(t, nkeys.CreateOperator)
	other, otherID := hubKey(t, nkeys.CreateOperator)
	_, account := hubKey(t, nkeys.CreateAccount)
	signer, pub := hubKey(t, nkeys.CreateAccount)
	_, wrong := hubKey(t, nkeys.CreateAccount)
	operator := jwt.NewOperatorClaims(id)
	token, err := operator.Encode(op)
	checkHubOperation(t, err)
	opFile := testJWTFile(t, token)
	accountFile := func(key nkeys.KeyPair, change func(*jwt.AccountClaims, *jwt.UserScope)) string {
		ac := jwt.NewAccountClaims(account)
		scope := HostSignerScope(pub)
		ac.SigningKeys.AddScopedSigner(scope)
		change(ac, scope)
		token, err := ac.Encode(key)
		checkHubOperation(t, err)
		return testJWTFile(t, token)
	}
	valid := accountFile(op, func(_ *jwt.AccountClaims, s *jwt.UserScope) { slices.Reverse(s.Template.Sub.Allow) })
	scoped, err := NewEnrollmentSigner(signer, account, opFile, valid)
	checkHubOperation(t, err)
	if !scoped.scoped {
		t.Fatal("missed scoped signer")
	}
	legacy, err := NewEnrollmentSigner(signer, account, "", "")
	checkHubOperation(t, err)
	if legacy.scoped {
		t.Fatal("an ordinary key would issue bare users")
	}
	deny := func(name, account, operatorFile, accountFile string) {
		t.Helper()
		if _, err := NewEnrollmentSigner(signer, account, operatorFile, accountFile); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
	deny("missing account", "", opFile, valid)
	deny("missing account file", account, opFile, "")
	deny("missing operator", account, "", valid)
	deny("different account", wrong, opFile, valid)
	deny("account as signer", pub, opFile, valid)
	deny("invalid operator", account, valid, valid)
	delegated := accountFile(other, func(_ *jwt.AccountClaims, _ *jwt.UserScope) {})
	deny("different operator", account, opFile, delegated)
	operator.SigningKeys.Add(otherID)
	operator.StrictSigningKeyUsage = true
	strictJWT, err := operator.Encode(op)
	checkHubOperation(t, err)
	strict := testJWTFile(t, strictJWT)
	deny("direct signature under strict operator", account, strict, valid)
	_, err = NewEnrollmentSigner(signer, account, strict, delegated)
	checkHubOperation(t, err)
	for name, change := range map[string]func(*jwt.AccountClaims, *jwt.UserScope){
		"ordinary signer":    func(ac *jwt.AccountClaims, _ *jwt.UserScope) { ac.SigningKeys.Add(pub) },
		"absent signer":      func(ac *jwt.AccountClaims, _ *jwt.UserScope) { ac.SigningKeys.Remove(pub) },
		"expired account":    func(ac *jwt.AccountClaims, _ *jwt.UserScope) { ac.Expires = 1 },
		"different role":     func(_ *jwt.AccountClaims, s *jwt.UserScope) { s.Role = "other" },
		"extra subscription": func(_ *jwt.AccountClaims, s *jwt.UserScope) { s.Template.Sub.Allow.Add(">") },
		"broad publish":      func(_ *jwt.AccountClaims, s *jwt.UserScope) { s.Template.Pub.Allow[0] = "tunnel.*.*.down" },
		"extra replies":      func(_ *jwt.AccountClaims, s *jwt.UserScope) { s.Template.Resp.MaxMsgs = 2 },
		"bearer":             func(_ *jwt.AccountClaims, s *jwt.UserScope) { s.Template.BearerToken = true },
		"other protocols":    func(_ *jwt.AccountClaims, s *jwt.UserScope) { s.Template.AllowedConnectionTypes = nil },
	} {
		deny(name, account, opFile, accountFile(op, change))
	}
}

// Exercise the account template on the broker, including the reply exception.
func TestScopedHostEnrollment(t *testing.T) {
	op, opID := hubKey(t, nkeys.CreateOperator)
	_, sysID := hubKey(t, nkeys.CreateAccount)
	acc, account := hubKey(t, nkeys.CreateAccount)
	key, pub := hubKey(t, nkeys.CreateAccount)
	operator := jwt.NewOperatorClaims(opID)
	operator.SystemAccount = sysID
	opJWT, err := operator.Encode(op)
	checkHubOperation(t, err)
	ac := jwt.NewAccountClaims(account)
	ac.SigningKeys.AddScopedSigner(HostSignerScope(pub))
	accountJWT, err := ac.Encode(op)
	checkHubOperation(t, err)
	sign, err := NewEnrollmentSigner(key, account, testJWTFile(t, opJWT), testJWTFile(t, accountJWT))
	checkHubOperation(t, err)
	systemJWT, err := jwt.NewAccountClaims(sysID).Encode(op)
	checkHubOperation(t, err)
	resolver := &server.MemAccResolver{}
	checkHubOperation(t, resolver.Store(account, accountJWT))
	checkHubOperation(t, resolver.Store(sysID, systemJWT))
	ns, err := server.NewServer(&server.Options{
		Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true,
		TrustedOperators: []*jwt.OperatorClaims{operator}, SystemAccount: sysID, AccountResolver: resolver,
	})
	checkHubOperation(t, err)
	t.Cleanup(ns.Shutdown)
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("local test hub did not start")
	}
	connect := func(token string, k nkeys.KeyPair) *nats.Conn {
		t.Helper()
		nc, err := transport.ConnectHub(ns.ClientURL(), nats.NoReconnect(), nats.UserJWT(func() (string, error) { return token, nil }, k.Sign))
		checkHubOperation(t, err)
		t.Cleanup(nc.Close)
		return nc
	}
	// The local test driver requests enrollment and opens each stream.
	driver, driverID := hubKey(t, nkeys.CreateUser)
	driverJWT, err := jwt.NewUserClaims(driverID).Encode(acc)
	checkHubOperation(t, err)
	service, driverConn := connect(driverJWT, driver), connect(driverJWT, driver)
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	done := make(chan error, 1)
	go func() { done <- sign.Serve(ctx, service) }()
	defer func() { stop(); checkHubOperation(t, <-done) }()
	user, id := hubKey(t, nkeys.CreateUser)
	request, err := json.Marshal(map[string]string{"key": id, "name": "untrusted"})
	checkHubOperation(t, err)
	var reply *nats.Msg
	for {
		reply, err = driverConn.RequestWithContext(ctx, enrollSubject, request)
		if !errors.Is(err, nats.ErrNoResponders) {
			break
		}
	}
	checkHubOperation(t, err)
	var issued struct{ JWT string }
	checkHubOperation(t, json.Unmarshal(reply.Data, &issued))
	uc, err := jwt.DecodeUserClaims(issued.JWT)
	checkHubOperation(t, err)
	if uc.Subject != id || uc.IssuerAccount != account || uc.Name == "untrusted" || !scopedHost(uc, uc.Name, pub) {
		t.Fatal("wrong scoped host identity")
	}
	host := func() *nats.Conn { return connect(issued.JWT, user) }
	checkHubStream(t, uc.Name, host(), driverConn, "tunnel", transport.Listen)
	checkHubStream(t, uc.Name, host(), driverConn, "control", transport.ListenControl)
	for _, subject := range []string{"tunnel.otherhost.open", "tunnel.otherhost.s.up", "tunnel.otherhost.s.down",
		"control.otherhost.open", "control.otherhost.s.up", "control.otherhost.s.down", enrollSubject, "_INBOX.other"} {
		p, sub := host(), host()
		checkHubOperation(t, p.Publish(subject, nil))
		checkPermission(t, p, "publish", subject, false)
		_, err := sub.SubscribeSync(subject)
		checkHubOperation(t, err)
		checkPermission(t, sub, "subscribe", subject, false)
	}
	seed, err := user.Seed()
	checkHubOperation(t, err)
	defer clear(seed)
	creds, err := jwt.FormatUserConfig(issued.JWT, seed)
	checkHubOperation(t, err)
	defer clear(creds)
	file := filepath.Join(t.TempDir(), "host.creds")
	checkHubOperation(t, os.WriteFile(file, creds, 0o600))
	checkHubOperation(t, checkControl(file, uc.Name, pub))
	if controlAllowed(file, uc.Name) == nil || checkControl(file, uc.Name, account) == nil || checkControl(file, "otherhost", pub) == nil {
		t.Fatal("accepted an unpinned or mismatched host identity")
	}
	// A role label cannot turn a data-only credential into a scoped one.
	uc.Tags.Add("webapps-host")
	open, up, down := transport.DataSubjects(uc.Name)
	uc.Sub.Allow.Add(open, up)
	uc.Pub.Allow.Add(down)
	token, err := uc.Encode(key)
	checkHubOperation(t, err)
	old, err := jwt.FormatUserConfig(token, seed)
	checkHubOperation(t, err)
	defer clear(old)
	checkHubOperation(t, os.WriteFile(file, old, 0o600))
	if controlAllowed(file, uc.Name) == nil || checkControl(file, uc.Name, pub) == nil {
		t.Fatal("a user tag granted control")
	}
}
