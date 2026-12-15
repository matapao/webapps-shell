// Command deploy builds a new hub's files offline. It never opens a socket,
// edits a running system, replaces existing credentials or prints a key.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/matapao/webapps-shell/internal/hubconfig"
	"github.com/matapao/webapps-shell/internal/shell"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

func main() {
	out := flag.String("out", "", "new directory for the offline archive and separate service directories")
	domain := flag.String("domain", "", "base domain for hub, d, c and pair")
	apex := flag.Bool("apex", false, "use the base domain itself for the hub instead of its hub subdomain")
	private := flag.String("private-ip", "", "hub's private IPv4 address for the control edge")
	lab := flag.Bool("lab", false, "use loopback and local paths for an isolated test")
	flag.Parse()
	if *out == "" || flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := issue(*out, strings.ToLower(*domain), *private, *lab, *apex); err != nil {
		fmt.Fprintln(os.Stderr, "deploy:", err)
		os.Exit(1)
	}
}

func validDomain(name string) bool {
	// Leave room for a sealed name, a 32-byte host label and the d label.
	if len(name) > 191 || !strings.Contains(name, ".") || net.ParseIP(name) != nil {
		return false
	}
	for label := range strings.SplitSeq(name, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' ||
			strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	return true
}

type config struct {
	Listen, Cert, Key, Operator, Store     string
	System, Account, SystemJWT, AccountJWT string
}

// The listener is fixed and the keys and tokens are generated. Quote every filesystem path,
// including the absolute output directory chosen for a lab.
func (c config) render() []byte {
	return fmt.Appendf(nil, `# Render with go run ./deploy. Only the monitoring endpoint is loopback-only in production.
listen: "%s:4222"
http: "127.0.0.1:8222"

tls {
  cert_file: %q
  key_file: %q
}
operator: %q
system_account: "%s"
resolver: { type: full, dir: %q }
resolver_preload: {
  %s: "%s"
  %s: "%s"
}
`, c.Listen, c.Cert, c.Key, c.Operator, c.System, c.Store,
		c.System, c.SystemJWT, c.Account, c.AccountJWT)
}

type files map[string][]byte

func issue(out, domain, private string, lab, apex bool) error {
	if !validDomain(domain) {
		return errors.New("give a base domain in ASCII")
	}
	dir, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	host := domain
	if !apex {
		host = "hub." + domain
	}
	endpoint := host
	conf := config{Listen: "0.0.0.0", Store: "/var/lib/webapps-nats/jwt"}
	base := "/etc/webapps/nats"
	if lab {
		if private != "" {
			return errors.New("use -lab without -private-ip")
		}
		private, conf.Listen, endpoint = "127.0.0.1", "127.0.0.1", "127.0.0.1"
		base = filepath.ToSlash(filepath.Join(dir, "nats"))
		conf.Store = path.Join(base, "jwt")
	} else if ip, err := netip.ParseAddr(private); err != nil || !ip.Is4() || !ip.IsPrivate() {
		return errors.New("give a private IPv4 address for -private-ip")
	}
	conf.Cert, conf.Key = path.Join(base, "hub.pem"), path.Join(base, "hub-key.pem")
	conf.Operator = path.Join(base, "operator.jwt")
	f := files{}
	if err := f.certificates(host, private); err != nil {
		return err
	}
	ec := shell.EnrollConf{
		Hub: "tls://" + endpoint + ":4222", CA: string(f["offline/hub-ca.pem"]),
		Own: true, Zone: "d." + domain, Pair: "pair." + domain,
		Control: true, ConnZone: "c." + domain,
	}
	if err := f.credentials(&conf, &ec); err != nil {
		return err
	}
	f["nats/nats.conf"] = conf.render()
	f["enroll-service/settings"] = []byte("ACCOUNT=" + conf.Account + "\n")
	f["gateway/settings"] = []byte("ZONE=" + ec.Zone + "\nPAIR=" + ec.Pair + "\nEXTRA_ROUTES=\n")
	f["control-gateway/settings"] = []byte("HUB=tls://" + private + ":4222\nZONE=" + ec.ConnZone + "\n")
	f["installer/enroll.json"], err = json.Marshal(ec)
	if err != nil {
		return err
	}

	// Reserve a private, new destination before writing any secret.
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for name, b := range f {
		if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			return err
		}
		if err := root.WriteFile(name, b, 0o600); err != nil {
			return err
		}
	}
	return nil
}

func (f files) signingKey(name string, create func() (nkeys.KeyPair, error)) (nkeys.KeyPair, string, error) {
	key, err := create()
	if err != nil {
		return nil, "", err
	}
	id, err := key.PublicKey()
	if err == nil {
		f[name], err = key.Seed()
	}
	if err != nil {
		key.Wipe()
		return nil, "", err
	}
	return key, id, nil
}

func (f files) credentials(conf *config, ec *shell.EnrollConf) error {
	op, id, err := f.signingKey("offline/operator.seed", nkeys.CreateOperator)
	if err != nil {
		return err
	}
	defer op.Wipe()
	account, accountID, err := f.signingKey("offline/account.seed", nkeys.CreateAccount)
	if err != nil {
		return err
	}
	defer account.Wipe()
	sys, sysID, err := f.signingKey("offline/system.seed", nkeys.CreateAccount)
	if err != nil {
		return err
	}
	defer sys.Wipe()
	signer, signerID, err := f.signingKey("enroll-service/signer.seed", nkeys.CreateAccount)
	if err != nil {
		return err
	}
	defer signer.Wipe()
	conf.Account, conf.System = accountID, sysID

	operator := jwt.NewOperatorClaims(id)
	operator.SystemAccount = conf.System
	token, err := operator.Encode(op)
	if err != nil {
		return err
	}
	f["nats/operator.jwt"] = []byte(token)
	app := jwt.NewAccountClaims(conf.Account)
	app.SigningKeys.Add(signerID)
	if conf.AccountJWT, err = app.Encode(op); err != nil {
		return err
	}
	if conf.SystemJWT, err = jwt.NewAccountClaims(conf.System).Encode(op); err != nil {
		return err
	}
	for _, role := range []string{"gateway", "control-gateway", "enroll-service", "enroll-public"} {
		creds, err := userCredentials(role, account)
		if err != nil {
			return err
		}
		if role == "enroll-public" {
			ec.Creds = string(creds)
			continue
		}
		f[role+"/"+role+".creds"] = creds
		f[role+"/hub-ca.pem"] = f["offline/hub-ca.pem"]
	}
	return nil
}

func userCredentials(role string, account nkeys.KeyPair) ([]byte, error) {
	k, err := nkeys.CreateUser()
	if err != nil {
		return nil, err
	}
	defer k.Wipe()
	id, err := k.PublicKey()
	if err != nil {
		return nil, err
	}
	user := jwt.NewUserClaims(id)
	user.Name = role
	if user.Permissions, err = hubconfig.Permissions(role); err != nil {
		return nil, err
	}
	token, err := user.Encode(account)
	if err != nil {
		return nil, err
	}
	seed, err := k.Seed()
	if err != nil {
		return nil, err
	}
	defer clear(seed)
	return jwt.FormatUserConfig(token, seed)
}

func (f files) certificates(host, private string) error {
	now := time.Now()
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: "Offline CA for " + host},
		IsCA:    true, BasicConstraintsValid: true, MaxPathLenZero: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(10, 0, 0),
	}
	server := &x509.Certificate{
		DNSNames: []string{host}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		NotBefore: now.Add(-time.Hour), NotAfter: now.AddDate(0, 0, 364),
	}
	if private != "127.0.0.1" {
		server.IPAddresses = append(server.IPAddresses, net.ParseIP(private))
	}
	var signer *ecdsa.PrivateKey
	for _, item := range []struct {
		base string
		cert *x509.Certificate
	}{
		{"offline/hub-ca", ca}, {"nats/hub", server},
	} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			return err
		}
		if signer == nil {
			signer = key
		}
		der, err := x509.CreateCertificate(rand.Reader, item.cert, ca, &key.PublicKey, signer)
		if err != nil {
			return err
		}
		raw, err := x509.MarshalPKCS8PrivateKey(key)
		if err != nil {
			return err
		}
		f[item.base+".pem"] = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		f[item.base+"-key.pem"] = pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})
		clear(raw)
	}
	return nil
}
