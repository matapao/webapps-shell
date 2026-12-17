package shell

// Enrolling: a shell that was never at a hub joins one as the person turns
// its hub switch on, with nothing to set up. It makes a key of its own, asks
// the hub's enrollment service (ServeEnroll, which the hub's owner runs) with
// public credentials that may ask that and nothing else, and is given its
// credentials: a random name of its own, which may take only the streams to
// that name. The seed of its key never leaves this computer. Nothing about
// the shell or the person is sent or kept: the key's public half alone.

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/matapao/webapps-shell/internal/hubconfig"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// enrollSubject is where the enrollment service hears.
const enrollSubject = "webapps.enroll"

// Empty in ordinary builds. The installer overlays only the validated public enrollment file.
//
//go:embed enroll.empty
var installerEnrollment []byte

// EnrollConf is where a shell enrolls: the hub, the domain its random names
// are under, the public credentials that may ask to enroll, and the hub's own
// CA when it has one (PEM).
type EnrollConf struct {
	Hub   string `json:"hub"`
	Zone  string `json:"zone"`
	Creds string `json:"creds"`
	CA    string `json:"ca,omitempty"`
	// Own: the zone's names are sealed, each ending its TLS at the shell with
	// a root of the shell's own; Pair: the gateway's pairing page.
	Own  bool   `json:"own,omitempty"`
	Pair string `json:"pair,omitempty"`
	// ConnZone: where the AI chats' connector is named, when not the
	// default (RemoteConf.connectorZone).
	ConnZone string `json:"connZone,omitempty"`
	// Control: the connector on the hub's control channel (RemoteConf.Control).
	Control bool `json:"control,omitempty"`
	// HostSigner pins the service's dedicated signing key for new hosts.
	HostSigner string `json:"hostSigner,omitempty"`
}

// ReadEnroll reads an EnrollConf from its file.
func ReadEnroll(file string) (*EnrollConf, error) {
	b, err := os.ReadFile(file) //nolint:gosec // the file the shell's owner names
	if err != nil {
		return nil, err
	}
	return decodeEnroll(file, b)
}

func (s *shell) loadEnrollment(file string, bundled []byte) error {
	var err error
	switch {
	case file != "":
		s.enroll, err = ReadEnroll(file)
	case len(bundled) != 0:
		s.enroll, err = decodeEnroll("installer enrollment", bundled)
	}
	return err
}

func decodeEnroll(file string, b []byte) (*EnrollConf, error) {
	var ec EnrollConf
	if err := json.Unmarshal(b, &ec); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if err := ec.check(); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return &ec, nil
}

func (ec *EnrollConf) check() error {
	if ec.Hub == "" || ec.Creds == "" {
		return errors.New("needs hub and creds")
	}
	if err := transport.CheckHub(ec.Hub); err != nil {
		return err
	}
	if ec.HostSigner != "" && !nkeys.IsValidPublicAccountKey(ec.HostSigner) {
		return errors.New("hostSigner must be a public account key")
	}
	ec.Zone = strings.ToLower(ec.Zone)
	return nil
}

var errNoEnroll = errors.New("this shell has no hub to join: webapps-shell remote join")

// hubTLS is the hub's own CA alone, when there is one.
func hubTLS(ca []byte) (nats.Option, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		return nil, errors.New("the hub's CA: no PEM certificate")
	}
	return nats.Secure(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}), nil
}

func (ec *EnrollConf) credentials() (string, []byte, error) {
	tok, err := jwt.ParseDecoratedJWT([]byte(ec.Creds))
	if err != nil {
		return "", nil, errors.New("invalid enrollment credentials")
	}
	kp, err := jwt.ParseDecoratedUserNKey([]byte(ec.Creds))
	if err != nil {
		return "", nil, errors.New("invalid enrollment key")
	}
	defer kp.Wipe()
	pubSeed, err := kp.Seed()
	if err != nil {
		return "", nil, errors.New("missing enrollment key")
	}
	return tok, pubSeed, nil
}

// InstallerEnrollment releases only a public enrollment user's credentials.
// Never copy an unchecked file, comments, extra seeds or private PEM blocks.
func InstallerEnrollment(b []byte) ([]byte, error) {
	invalid := errors.New("expected an enrollment-only public user and public hub settings")
	var ec EnrollConf
	if jsonv2.Unmarshal(b, &ec, jsonv2.RejectUnknownMembers(true)) != nil || ec.check() != nil {
		return nil, invalid
	}
	for _, name := range []string{ec.Zone, ec.Pair, ec.ConnZone} {
		if name != "" && !transport.ValidName(strings.ToLower(name)) {
			return nil, invalid
		}
	}
	if ec.CA != "" {
		block, rest := pem.Decode([]byte(ec.CA))
		if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || len(rest) != 0 {
			return nil, invalid
		}
		if cert, err := x509.ParseCertificate(block.Bytes); err != nil || !cert.IsCA {
			return nil, invalid
		}
		ec.CA = string(pem.EncodeToMemory(block))
	}
	tok, seed, err := ec.credentials()
	if err != nil {
		return nil, invalid
	}
	defer clear(seed)
	uc, err := jwt.DecodeUserClaims(tok)
	if err != nil || uc.BearerToken {
		return nil, invalid
	}
	validation := jwt.CreateValidationResults()
	uc.Validate(validation)
	want, err := hubconfig.Permissions("enroll-public")
	if err != nil || validation.IsBlocking(true) || !reflect.DeepEqual(uc.Permissions, want) {
		return nil, invalid
	}
	creds, err := jwt.FormatUserConfig(tok, seed)
	if err != nil || string(creds) != ec.Creds {
		return nil, invalid
	}
	return json.Marshal(ec)
}

// enroll joins the hub ec names, as a new host.
func (rm *remote) enroll(ctx context.Context, ec *EnrollConf) error {
	if ec == nil {
		return errNoEnroll
	}
	tok, pubSeed, err := ec.credentials()
	if err != nil {
		return err
	}
	defer clear(pubSeed)
	opts := []nats.Option{nats.UserJWTAndSeed(tok, string(pubSeed)), nats.Name("webapps-shell"),
		nats.CustomInboxPrefix(hubconfig.EnrollInbox), nats.Timeout(15 * time.Second)}
	if ec.CA != "" {
		o, err := hubTLS([]byte(ec.CA))
		if err != nil {
			return err
		}
		opts = append(opts, o)
	}
	nc, err := transport.ConnectHub(ec.Hub, opts...)
	if err != nil {
		return fmt.Errorf("the hub: %w", err)
	}
	defer nc.Close()
	user, err := nkeys.CreateUser()
	if err != nil {
		return err
	}
	defer user.Wipe()
	pub, err := user.PublicKey()
	if err != nil {
		return errors.New("cannot create enrollment key")
	}
	seed, err := user.Seed()
	if err != nil {
		return errors.New("cannot create enrollment seed")
	}
	defer clear(seed)
	ask, _ := json.Marshal(map[string]string{"key": pub})
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	msg, err := nc.RequestWithContext(ctx, enrollSubject, ask)
	if err != nil {
		return fmt.Errorf("the hub's enrollment: %w", err)
	}
	var got struct {
		JWT   string `json:"jwt"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(msg.Data, &got); err != nil || got.Error != "" || got.JWT == "" {
		return errors.New("the hub refused enrollment")
	}
	creds, err := jwt.FormatUserConfig(got.JWT, seed)
	if err != nil {
		return errors.New("the hub returned invalid credentials")
	}
	defer clear(creds)
	var ca []byte
	if ec.CA != "" {
		ca = []byte(ec.CA)
	}
	conf, err := joinWith(rm.s.data, RemoteConf{Hub: ec.Hub, Zone: ec.Zone, Own: ec.Own, Pair: ec.Pair, ConnZone: ec.ConnZone, Control: ec.Control, HostSigner: ec.HostSigner}, creds, ca)
	if err != nil {
		return err
	}
	rm.mu.Lock()
	rm.confMu.Lock()
	rm.conf, rm.joined = conf, true
	rm.confMu.Unlock()
	rm.changedLocked()
	rm.mu.Unlock()
	return nil
}

// hostLetters are a host's name's: ValidHost's.
const hostLetters = "abcdefghijklmnopqrstuvwxyz0123456789"

// newHost is a random host name: 20 of hostLetters (about 103 bits).
func newHost() string {
	b := make([]byte, 20)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = hostLetters[int(b[i])%len(hostLetters)]
	}
	return string(b)
}

// hostClaims are a new host's: its name, and the streams to it alone.
func hostClaims(key, host string) *jwt.UserClaims {
	uc := jwt.NewUserClaims(key)
	uc.Name = host
	uc.Permissions = hostPermissions(host)
	return uc
}

func hostPermissions(host string) jwt.Permissions {
	dataOpen, dataUp, dataDown := transport.DataSubjects(host)
	open, up, down := transport.ControlSubjects(host)
	var p jwt.Permissions
	p.Sub.Allow.Add(dataOpen, dataUp, open, up)
	p.Pub.Allow.Add(dataDown, down)
	p.Resp = &jwt.ResponsePermission{MaxMsgs: 1} // its answer to each open
	return p
}

// HostSignerScope is the account's policy for a dedicated enrollment key.
// The service chooses the name. The template itself cannot guarantee uniqueness.
func HostSignerScope(key string) *jwt.UserScope {
	s := jwt.NewUserScope()
	s.Key, s.Role = key, "webapps-host"
	s.Template.Permissions = hostPermissions("{{name()}}")
	s.Template.AllowedConnectionTypes.Add(jwt.ConnectionTypeStandard)
	return s
}

// EnrollmentSigner binds a signing decision to the key and account we checked.
type EnrollmentSigner struct {
	key     nkeys.KeyPair
	account string
	scoped  bool
	expires int64
}

// NewEnrollmentSigner uses explicit permissions unless both trusted local JWT
// files are supplied. A bare user signed by an ordinary key can be unrestricted.
func NewEnrollmentSigner(key nkeys.KeyPair, account, operatorFile, accountFile string) (*EnrollmentSigner, error) {
	s := &EnrollmentSigner{key: key, account: account}
	if operatorFile == "" && accountFile == "" {
		return s, nil
	}
	pub, err := key.PublicKey()
	if operatorFile == "" || accountFile == "" || err != nil || !nkeys.IsValidPublicAccountKey(account) || account == pub {
		return nil, errors.New("scoped enrollment requires both JWTs, the account and a separate signing key")
	}
	data, err := readStored(operatorFile, 1<<20)
	if err != nil {
		return nil, err
	}
	op, err := jwt.DecodeOperatorClaims(strings.TrimSpace(string(data)))
	if err != nil || op.Issuer != op.Subject {
		return nil, errors.New("invalid enrollment operator JWT")
	}
	data, err = readStored(accountFile, 1<<20)
	if err != nil {
		return nil, err
	}
	claim, err := jwt.DecodeWithResolver(strings.TrimSpace(string(data)), op.ResolveKey)
	ac, ok := claim.(*jwt.AccountClaims)
	if err != nil || !ok || ac.Subject != account || !op.DidSign(ac) {
		return nil, errors.New("the operator did not sign this enrollment account")
	}
	results := jwt.CreateValidationResults()
	op.Validate(results)
	ac.Validate(results)
	scope, ok := ac.SigningKeys[pub].(*jwt.UserScope)
	if results.IsBlocking(true) || !ok || ac.PrincipalID() == pub || !matchesHostScope(scope, pub) {
		return nil, errors.New("the enrollment account needs a valid scoped host signer")
	}
	s.scoped = true
	s.expires = ac.Expires
	if op.Expires != 0 && (s.expires == 0 || op.Expires < s.expires) {
		s.expires = op.Expires
	}
	return s, nil
}

func matchesHostScope(scope *jwt.UserScope, pub string) bool {
	want := HostSignerScope(pub)
	for _, s := range []*jwt.UserScope{scope, want} {
		slices.Sort(s.Template.Sub.Allow)
		slices.Sort(s.Template.Pub.Allow)
	}
	return scope.Key == pub && scope.Role == want.Role && reflect.DeepEqual(scope.Template, want.Template)
}

// ServeEnroll is the hub's enrollment service: each ask with a user's public
// key is answered with credentials for a new host, signed by signer (the
// account's key, or one of its signing keys; account is then the account's
// public key). It keeps and logs nothing of an ask. It serves until ctx ends.
func ServeEnroll(ctx context.Context, nc *nats.Conn, signer nkeys.KeyPair, account string) error {
	return (&EnrollmentSigner{key: signer, account: account}).Serve(ctx, nc)
}

// Serve signs a host's public user key only. Its name is generated here, never
// taken from a request or a user tag.
func (s *EnrollmentSigner) Serve(ctx context.Context, nc *nats.Conn) error {
	// Unsubscribe alone does not wait for a callback. The caller can erase
	// the signing key as soon as Serve returns.
	var signing sync.Mutex
	sub, err := nc.QueueSubscribe(enrollSubject, "enroll", func(m *nats.Msg) {
		signing.Lock()
		defer signing.Unlock()
		if ctx.Err() != nil {
			return
		}
		var ask struct {
			Key string `json:"key"`
		}
		answer := func(v map[string]string) {
			b, _ := json.Marshal(v)
			_ = m.Respond(b)
		}
		if json.Unmarshal(m.Data, &ask) != nil || !nkeys.IsValidPublicUserKey(ask.Key) {
			answer(map[string]string{"error": "send a user's public key"})
			return
		}
		uc := hostClaims(ask.Key, newHost())
		if s.scoped {
			if s.expires != 0 && time.Now().Unix() >= s.expires {
				answer(map[string]string{"error": "enrollment authority expired"})
				return
			}
			uc.SetScoped(true)
			uc.Expires = s.expires
		}
		if pub, _ := s.key.PublicKey(); s.account != "" && s.account != pub {
			uc.IssuerAccount = s.account
		}
		tok, err := uc.Encode(s.key)
		if err != nil {
			answer(map[string]string{"error": "couldn't sign"})
			return
		}
		answer(map[string]string{"jwt": tok})
	})
	if err != nil {
		return err
	}
	<-ctx.Done()
	signing.Lock()
	defer signing.Unlock()
	return sub.Unsubscribe()
}
