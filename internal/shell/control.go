package shell

// The control channel, the shell's end (indre/transport/control.go has the hub's and
// the gateway's). Control streams use a shell key pinned by the hostname.
// Wrapped devices share this one listener with OAuth and MCP. They also
// require an independently pinned gateway and end-to-end browser encryption.

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

// connectorKeyFile is where the connector's key is kept, in the remote folder:
// readable by the shell's user alone, as the own root's key and the hub's
// credentials are.
const connectorKeyFile = "connector-key.pem"

// connectorKey is the connector's key, and its certificate for the name made
// from it.
type connectorKey struct {
	name string
	cert *tls.Certificate
}

// Called with mu held. Wrapped devices need an address even before a chat
// signs in. Opening a second connection must never replace that identity.
func (rm *remote) ensureConnectorLocked() error {
	if rm.conn != "" && rm.connectorOursLocked(rm.conn) {
		return nil
	}
	name, err := rm.newConnectorLocked()
	if err != nil {
		return err
	}
	rm.conn = name
	if err := rm.saveLocked(); err != nil {
		rm.conn, rm.connPin = "", nil
		return err
	}
	return nil
}

// newConnectorLocked makes a new connector name: a random one, or, on the
// control channel, one made from a new key, which it keeps. mu is held.
func (rm *remote) newConnectorLocked() (string, error) {
	zone := rm.conf.connectorZone()
	if !rm.conf.Control {
		return transport.NewName(rm.conf.Host, zone), nil
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	ck, err := connectorKeyFor(key, rm.conf.Host, zone)
	if err != nil {
		return "", err
	}
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return "", err
	}
	if err := writeAtomic(filepath.Join(rm.dir, connectorKeyFile), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})); err != nil {
		return "", err
	}
	rm.connPin = ck
	return ck.name, nil
}

// connectorKeyFor is key's name for host under zone, and a certificate naming
// it: self-signed, as the gateway trusts its key by the name alone.
func connectorKeyFor(key *ecdsa.PrivateKey, host, zone string) (*connectorKey, error) {
	spki, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	name := transport.PinnedName(spki, host, zone)
	t := &x509.Certificate{
		SerialNumber: randSerial(), Subject: pkix.Name{CommonName: name},
		DNSNames: []string{name}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().AddDate(1, 0, 0),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	return &connectorKey{name: name, cert: &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}}, nil
}

// Read the same confined PEM format used for the host identity.
func loadConnectorKey(dir, host, zone string) (*connectorKey, error) {
	root, err := confinedRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	b, err := privatePEM(root, connectorKeyFile, "EC PRIVATE KEY")
	if err != nil {
		return nil, err
	}
	defer clear(b)
	key, err := x509.ParseECPrivateKey(b)
	if err != nil {
		return nil, err
	}
	return connectorKeyFor(key, host, zone)
}

// controlAllowed says whether the hub's credentials in file let host take
// control streams: a host enrolled before there was a control channel has to
// join again.
func controlAllowed(file, host string) error {
	return checkControl(file, host, "")
}

// A scoped user's permissions live in its account. Trust only the dedicated
// key pinned by this installation, never a role or tag in the user JWT.
func scopedHost(uc *jwt.UserClaims, host, signer string) bool {
	if !nkeys.IsValidPublicAccountKey(signer) || uc.Issuer != signer || uc.IssuerAccount == signer ||
		uc.IssuerAccount == "" || uc.Name != host || !transport.ValidHost(host) || !uc.HasEmptyPermissions() {
		return false
	}
	results := jwt.CreateValidationResults()
	uc.Validate(results)
	return !results.IsBlocking(true)
}

func (conf RemoteConf) checkControlCredentials(dir string) error {
	if conf.Wrap != "" && conf.HostSigner == "" {
		return errors.New("wrapped access requires a pinned host signer")
	}
	return checkControl(conf.hubFile(dir, "host.creds"), conf.Host, conf.HostSigner)
}

func checkControl(file, host, signer string) error {
	b, err := readStored(file, 1<<20)
	if err != nil {
		return err
	}
	defer clear(b)
	tok, err := jwt.ParseDecoratedJWT(b)
	if err != nil {
		return err
	}
	uc, err := jwt.DecodeUserClaims(tok)
	if err != nil {
		return err
	}
	if signer != "" {
		if !scopedHost(uc, host, signer) {
			return errors.New("the hub's credentials do not match the pinned host signer")
		}
		return nil
	}
	open, up, down := transport.ControlSubjects(host)
	if !uc.Sub.Allow.Contains(open) || !uc.Sub.Allow.Contains(up) || !uc.Pub.Allow.Contains(down) {
		return errors.New("the hub's credentials for this shell have no control channel: join the hub again")
	}
	return nil
}

// controlTLS ends the gateway's TLS on a control stream: with the connector's
// key, for its name alone, as the stream was opened for it.
func (rm *remote) controlTLS() *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, NextProtos: []string{"h2", "http/1.1"},
		GetCertificate: func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := strings.ToLower(h.ServerName)
			rm.mu.Lock()
			defer rm.mu.Unlock()
			ck := rm.connPin
			if ck == nil || name != rm.conn || name != ck.name || name != transport.NameOf(h.Conn) {
				return nil, errors.New("not this shell's connector")
			}
			return ck.cert, nil
		}}
	if conf, _ := rm.confNow(); conf.Wrap != "" {
		cfg.NextProtos = []string{"http/1.1"}
		cfg.ClientAuth = tls.RequireAnyClientCert
		cfg.VerifyConnection = conf.verifyGateway
	}
	return cfg
}

// Control handlers share the device server's cancellation and shutdown tracking.
func (rm *remote) controlServer(ctx context.Context) *http.Server {
	conf, _ := rm.confNow()
	return rm.deviceServer(ctx, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || !rm.isConnector(r.TLS.ServerName) {
			http.NotFound(w, r)
			return
		}
		if conf.Wrap != "" {
			rm.serveChannel(w, r, r.TLS.ServerName)
			return
		}
		rm.serveAssistant(w, r, strings.ToLower(r.TLS.ServerName))
	}))
}

// listenControl takes the control streams for host on the hub, for settings
// with the control channel.
func (rm *remote) listenControl(conf RemoteConf, take func(host string) (net.Listener, error)) (net.Listener, error) {
	if err := conf.checkControlCredentials(rm.dir); err != nil {
		return nil, err
	}
	l, err := take(conf.Host)
	if err != nil {
		return nil, fmt.Errorf("the control channel: %w", err)
	}
	return tls.NewListener(l, rm.controlTLS()), nil
}
