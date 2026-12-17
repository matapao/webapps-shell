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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/matapao/webapps-shell/internal/hubconfig"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// enrollSubject is where the enrollment service hears.
const enrollSubject = "webapps.enroll"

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
}

// ReadEnroll reads an EnrollConf from its file.
func ReadEnroll(file string) (*EnrollConf, error) {
	b, err := os.ReadFile(file) //nolint:gosec // the file the shell's owner names
	if err != nil {
		return nil, err
	}
	var ec EnrollConf
	if err := json.Unmarshal(b, &ec); err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	if ec.Hub == "" || ec.Creds == "" {
		return nil, fmt.Errorf("%s: needs hub and creds", file)
	}
	if err := transport.CheckHub(ec.Hub); err != nil {
		return nil, err
	}
	ec.Zone = strings.ToLower(ec.Zone)
	return &ec, nil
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

// enroll joins the hub ec names, as a new host.
func (rm *remote) enroll(ctx context.Context, ec *EnrollConf) error {
	if ec == nil {
		return errNoEnroll
	}
	tok, err := jwt.ParseDecoratedJWT([]byte(ec.Creds))
	if err != nil {
		return errors.New("invalid enrollment credentials")
	}
	kp, err := jwt.ParseDecoratedUserNKey([]byte(ec.Creds))
	if err != nil {
		return errors.New("invalid enrollment key")
	}
	defer kp.Wipe()
	pubSeed, err := kp.Seed()
	if err != nil {
		return errors.New("missing enrollment key")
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
	conf, err := joinWith(rm.s.data, RemoteConf{Hub: ec.Hub, Zone: ec.Zone, Own: ec.Own, Pair: ec.Pair, ConnZone: ec.ConnZone, Control: ec.Control}, creds, ca)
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
	dataOpen, dataUp, dataDown := transport.DataSubjects(host)
	open, up, down := transport.ControlSubjects(host)
	uc.Sub.Allow.Add(dataOpen, dataUp, open, up)
	uc.Pub.Allow.Add(dataDown, down)
	uc.Resp = &jwt.ResponsePermission{MaxMsgs: 1} // its answer to each open
	return uc
}

// ServeEnroll is the hub's enrollment service: each ask with a user's public
// key is answered with credentials for a new host, signed by signer (the
// account's key, or one of its signing keys; account is then the account's
// public key). It keeps and logs nothing of an ask. It serves until ctx ends.
func ServeEnroll(ctx context.Context, nc *nats.Conn, signer nkeys.KeyPair, account string) error {
	sub, err := nc.QueueSubscribe(enrollSubject, "enroll", func(m *nats.Msg) {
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
		if pub, _ := signer.PublicKey(); account != "" && account != pub {
			uc.IssuerAccount = account
		}
		tok, err := uc.Encode(signer)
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
	return sub.Unsubscribe()
}
