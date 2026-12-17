package shell

// The relay: another device's browser reaches an app of this shell from
// anywhere, through a public gateway and the hub's subjects (indre/transport),
// once `remote join` ran. The devices' home, and each app as a device first
// opens it, gets a random name under the gateway's zone, which says nothing of the app, the shell or the person: the
// gateway ends the device's TLS with the zone's certificate and passes what
// the device sent here, as it came, with the name and nothing else. The AI
// chats' connector has a random name the same way. Public names (the home,
// public apps) are fixed, and their TLS passes the gateway unread, to end here
// with a certificate of this shell's own. Nothing of a device's connection is
// logged. This is the one part of the shell that knows of the hub.

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"golang.org/x/crypto/acme/autocert"
)

// relayConn is the remote's connection to the hub; its mu is held.
type relayConn struct {
	nc          *nats.Conn
	stop        context.CancelFunc // ends the connection to the hub; nil while there is none
	stopped     chan struct{}      // closed once the connection stop ends has closed
	publicRooms map[net.Conn]bool  // public room connections handed off by HTTP
}

// atHubLocked says whether the shell is at the hub now.
func (rm *remote) atHubLocked() bool { return rm.nc != nil && rm.nc.IsConnected() }

// RemoteJoin keeps the hub's address, the apps' names and this shell's
// credentials, for the shell to connect as it starts. The shell's name at the
// hub is its credentials' user. caFile, if given, is the hub's own CA: then it
// alone is trusted for the hub's TLS, not the system's.
func RemoteJoin(data string, conf RemoteConf, credsFile, caFile string) (RemoteConf, error) {
	lock, err := lockProfile(data)
	if err != nil {
		return conf, err
	}
	defer func() { _ = lock.Close() }()
	creds, err := os.ReadFile(credsFile) //nolint:gosec // the file the person names
	if err != nil {
		return conf, err
	}
	defer clear(creds)
	var ca []byte
	if caFile != "" {
		if ca, err = os.ReadFile(caFile); err != nil { //nolint:gosec // the file the person names
			return conf, err
		}
	}
	return joinWith(data, conf, creds, ca)
}

// joinWith is RemoteJoin with the credentials and the CA as they are.
func joinWith(data string, conf RemoteConf, creds, ca []byte) (RemoteConf, error) {
	if err := transport.CheckHub(conf.Hub); err != nil {
		return conf, err
	}
	conf.Zone = strings.ToLower(conf.Zone)
	conf.Pinned = ca != nil
	if ca != nil && !x509.NewCertPool().AppendCertsFromPEM(ca) {
		return conf, errors.New("the hub's CA: no PEM certificate")
	}
	tok, err := jwt.ParseDecoratedJWT(creds)
	if err != nil {
		return conf, errors.New("missing credential token")
	}
	uc, err := jwt.DecodeUserClaims(tok)
	if err != nil {
		return conf, errors.New("invalid credential token")
	}
	validation := jwt.CreateValidationResults()
	uc.Validate(validation)
	if validation.IsBlocking(true) {
		return conf, errors.New("invalid or expired credentials")
	}
	key, err := jwt.ParseDecoratedUserNKey(creds)
	if err != nil {
		return conf, errors.New("credentials need a user key")
	}
	defer key.Wipe()
	seed, err := key.Seed()
	if err != nil {
		return conf, errors.New("credentials need a user seed")
	}
	defer clear(seed)
	// The SDK verifies the public subject against the seed, then formats
	// exactly one credential pair as the NATS client will read it.
	creds, err = jwt.FormatUserConfig(tok, seed)
	if err != nil {
		return conf, errors.New("the key does not match the credentials")
	}
	defer clear(creds)
	if !transport.ValidHost(uc.Name) {
		return conf, errors.New("credentials: the user is no host's name (8 to 32 of a-z and 0-9)")
	}
	if conf.HostSigner != "" && !scopedHost(uc, uc.Name, conf.HostSigner) {
		return conf, errors.New("the hub returned unexpected host credentials")
	}
	conf.Host = uc.Name
	dir := remoteDir(data)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return conf, err
	}
	// Write the inactive credential pair first. Replacing remote.json is the
	// single publication point, including after a crash. Existing profiles
	// and first enrollments use the original filenames.
	config := filepath.Join(dir, "remote.json")
	var old RemoteConf
	b, err := os.ReadFile(config) //nolint:gosec // fixed remote.json inside the selected profile
	switch {
	case err == nil:
		if json.Unmarshal(b, &old) != nil {
			return conf, errors.New("cannot read the existing relay settings")
		}
		conf.Alternate = !old.Alternate
	case errors.Is(err, os.ErrNotExist):
		conf.Alternate = false
	default:
		return conf, err
	}
	for _, pair := range []RemoteConf{old, conf} {
		for _, file := range []string{"host.creds", hubCA} {
			fi, err := os.Lstat(pair.hubFile(dir, file))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return conf, err
			}
			if !fi.Mode().IsRegular() {
				return conf, errors.New("unexpected file in the relay settings")
			}
		}
	}
	conf.Installations = map[string]string{}
	for _, app := range conf.Public {
		if !appID.MatchString(app) {
			return conf, errors.New("invalid public app id")
		}
		conf.Installations[app] = metaOf(data, app).Installation
	}
	if err := writeAtomic(conf.hubFile(dir, "host.creds"), creds); err != nil {
		return conf, err
	}
	pin := conf.hubFile(dir, hubCA)
	if ca != nil {
		if err := writeAtomic(pin, ca); err != nil {
			return conf, err
		}
	} else if err := os.Remove(pin); err != nil && !errors.Is(err, os.ErrNotExist) {
		return conf, err
	}
	b, err = json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return conf, err
	}
	return conf, writeAtomic(config, b)
}

func (conf RemoteConf) hubFile(dir, name string) string {
	if conf.Alternate {
		name = "alternate-" + name
	}
	return filepath.Join(dir, name)
}

// Remember the CA of a pre-existing enrollment before the first connection.
// From then on, losing the file cannot silently change the trust roots.
func (rm *remote) checkHub() error {
	rm.conf.Zone = strings.ToLower(rm.conf.Zone)
	if err := transport.CheckHub(rm.conf.Hub); err != nil {
		return err
	}
	if rm.conf.Pinned {
		return nil
	}
	_, err := os.Stat(rm.conf.hubFile(rm.dir, hubCA))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	rm.conf.Pinned = true
	b, err := json.MarshalIndent(rm.conf, "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(filepath.Join(rm.dir, "remote.json"), b)
}

// ours says whether n is a name of this shell under its zone: one made before
// a join to another zone or as another host is none.
func (rm *remote) ours(n string) bool {
	conf, _ := rm.confNow()
	parse := transport.HostOf
	if conf.Own {
		parse = transport.SealedHostOf
	}
	host, ok := parse(n, conf.Zone)
	return ok && host == conf.Host
}

// connectorOurs says whether n is this shell's connector name as its
// settings name it now: under connectorZone, for this host. One made under
// another zone (as the own-root variant once made under its sealed zone,
// which no public certificate covers) is none, and the next AI chat added
// makes a new one.
// On the control channel, it is also the name of the key kept for it.
func (rm *remote) connectorOurs(n string) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return rm.connectorOursLocked(n)
}

// connectorOursLocked is connectorOurs, with mu held (and so the settings,
// which change only with it too).
func (rm *remote) connectorOursLocked(n string) bool {
	host, ok := transport.HostOf(n, rm.conf.connectorZone())
	if !ok || host != rm.conf.Host || n != strings.ToLower(n) {
		return false
	}
	if rm.conf.Control {
		if rm.connPin == nil || rm.connPin.name != n {
			ck, err := loadConnectorKey(rm.dir, rm.conf.Host, rm.conf.connectorZone())
			if err != nil || ck.name != n {
				return false
			}
			rm.connPin = ck
		}
	}
	return true
}

// confNow is the hub's settings as joined, and whether the shell is: for
// what doesn't hold mu (enroll changes them while the shell serves).
func (rm *remote) confNow() (RemoteConf, bool) {
	rm.confMu.RLock()
	defer rm.confMu.RUnlock()
	return rm.conf, rm.joined
}

// nameLocked makes key's random name (an app's, or deviceHome's), if it has
// none and there is a zone.
func (rm *remote) nameLocked(key string) {
	if rm.names[key] == "" && rm.conf.Zone != "" {
		if rm.conf.Own {
			rm.names[key] = transport.NewSealedName(rm.conf.Host, rm.conf.Zone)
		} else {
			rm.names[key] = transport.NewName(rm.conf.Host, rm.conf.Zone)
		}
	}
}

// keyFor looks up an assigned name. Only HTTP requests need app file checks.
func (rm *remote) keyFor(name string) string {
	name = strings.ToLower(name)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	for key, n := range rm.names {
		if n == name {
			return key
		}
	}
	return ""
}

// publicFor is what a public name serves: the home, or an installed app.
func (rm *remote) publicFor(name string) (app string, home, ok bool) {
	name = strings.ToLower(name)
	conf, _ := rm.confNow()
	if conf.Home != "" && name == conf.Home {
		return "", true, true
	}
	app = conf.Public[name]
	if app == "" || metaOf(rm.s.data, app).Installation != conf.Installations[app] {
		return "", false, false
	}
	if _, installed := rm.s.verifiedApp(app); !installed {
		return "", false, false
	}
	return app, false, true
}

// connect goes to the hub and serves the tunnel's streams, until disconnect or
// ctx (the shell's) ends. switching is held.
func (rm *remote) connect(ctx context.Context) error {
	if rm.next == nil || rm.stop != nil {
		return nil // not serving yet, or already at the hub
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	status := func(*nats.Conn) {
		rm.mu.Lock()
		if ctx.Err() == nil {
			rm.changedLocked()
		}
		rm.mu.Unlock()
	}
	conf, _ := rm.confNow()
	opts := []nats.Option{nats.UserCredentials(conf.hubFile(rm.dir, "host.creds")),
		nats.MaxReconnects(-1), nats.Name("webapps-shell"), nats.RetryOnFailedConnect(true),
		nats.ConnectHandler(status), nats.ReconnectHandler(status),
		nats.DisconnectErrHandler(func(c *nats.Conn, _ error) { status(c) })}
	ca, err := os.ReadFile(conf.hubFile(rm.dir, hubCA))
	if err == nil {
		o, err := hubTLS(ca)
		if err != nil {
			return err
		}
		opts = append(opts, o)
	} else if conf.Pinned || !errors.Is(err, os.ErrNotExist) {
		return errors.New("cannot read the hub's CA")
	}
	nc, err := transport.ConnectHub(conf.Hub, opts...)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		nc.Close()
		return err
	}
	ln, err := transport.Listen(nc, conf.Host)
	if err != nil {
		nc.Close()
		return err
	}
	var cl net.Listener
	var ctl *http.Server
	if conf.Control {
		if cl, err = rm.listenControl(conf, func(host string) (net.Listener, error) { return transport.ListenControl(nc, host) }); err != nil {
			_ = ln.Close()
			nc.Close()
			return err
		}
	}
	tc := rm.tls
	if tc == nil {
		// Let's Encrypt, whose check comes through the tunnel too, for the public
		// names alone: the random ones' TLS ends at the gateway.
		m := &autocert.Manager{
			Prompt: autocert.AcceptTOS,
			Cache:  autocert.DirCache(filepath.Join(rm.dir, "certs")),
			HostPolicy: func(_ context.Context, name string) error {
				if _, _, public := rm.publicFor(name); !public {
					return errors.New("not a public name")
				}
				return nil
			},
		}
		tc = m.TLSConfig()
		tc.MinVersion = tls.VersionTLS12
	}
	if conf.Own && conf.Zone != "" {
		own, err := loadOwnRoot(filepath.Join(rm.dir, "root"), conf.Host, conf.Zone)
		if err != nil {
			if cl != nil {
				_ = cl.Close()
			}
			_ = ln.Close()
			nc.Close()
			return fmt.Errorf("the shell's own root: %w", err)
		}
		rm.mu.Lock()
		rm.own = own
		rm.mu.Unlock()
		tc = tc.Clone()
		public := tc.GetCertificate
		tc.GetCertificate = func(h *tls.ClientHelloInfo) (*tls.Certificate, error) {
			name := strings.ToLower(h.ServerName)
			if rm.ours(name) {
				// A matching suffix alone must not grow the certificate cache.
				if rm.keyFor(name) == "" {
					return nil, errors.New("unassigned device name")
				}
				return own.cert(name)
			}
			if public == nil {
				return nil, errors.New("no certificate for " + name)
			}
			return public(h)
		}
	}
	// A connection idle for 2 minutes goes: a gateway that went away says nothing.
	// What the gateway ended TLS for comes as it came, HTTP/1.1 or HTTP/2.
	// Nothing of a connection is logged, its errors neither.
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetHTTP2(true)
	protocols.SetUnencryptedHTTP2(true)
	relayCtx, stop := context.WithCancel(ctx)
	if cl != nil {
		ctl = rm.controlServer(relayCtx)
	}
	hs := rm.deviceServer(relayCtx, rm.relayHandler(rm.next))
	hs.Protocols = protocols
	stopped := make(chan struct{})
	rm.mu.Lock()
	rm.nc, rm.stop, rm.stopped = nc, stop, stopped
	rm.publicRooms = make(map[net.Conn]bool)
	rm.changedLocked()
	rm.mu.Unlock()
	// Each stream to its server: what the gateway ended TLS for as it is, a
	// public name's TLS to end here.
	plain, sealed := newConnQueue(ln.Addr()), newConnQueue(ln.Addr())
	var serving sync.WaitGroup
	serving.Go(func() {
		defer func() { _ = plain.Close(); _ = sealed.Close() }()
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			q := sealed
			if transport.NameOf(c) != "" {
				q = plain
			}
			if !q.put(c) {
				_ = c.Close()
			}
		}
	})
	for _, l := range []net.Listener{plain, tls.NewListener(sealed, tc)} {
		serving.Go(func() {
			if err := hs.Serve(l); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				slog.Warn("relay", "err", err)
			}
		})
	}
	if ctl != nil {
		serving.Go(func() {
			if err := ctl.Serve(cl); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
				slog.Warn("control channel", "err", err)
			}
		})
	}
	go func() {
		<-relayCtx.Done()
		_ = hs.Close()
		if ctl != nil {
			_ = ctl.Close()
			_ = cl.Close()
		}
		_ = ln.Close()
		_ = plain.Close()
		_ = sealed.Close()
		serving.Wait()
		rm.closeRelaySockets()
		if nc.IsConnected() {
			_ = nc.FlushTimeout(2 * time.Second)
		}
		nc.Close()
		close(stopped)
	}()
	slog.Info("relay: at the hub", "control", ctl != nil)
	return nil
}

// HTTP handed WebSockets off to rooms. Send their EOF and flush it before
// closing NATS, otherwise the gateway can wait indefinitely.
func (rm *remote) closeRelaySockets() {
	rm.mu.Lock()
	active := rm.deviceConnsLocked(func(d *Device) bool { return !d.Direct })
	for c := range rm.publicRooms {
		active = append(active, c)
	}
	rm.publicRooms = nil
	rm.mu.Unlock()
	closeDeviceConns(active)
}

// connQueue is a listener of the connections put on it.
type connQueue struct {
	addr  net.Addr
	conns chan net.Conn
	done  chan struct{}
	once  sync.Once
}

func newConnQueue(a net.Addr) *connQueue {
	return &connQueue{addr: a, conns: make(chan net.Conn), done: make(chan struct{})}
}

func (q *connQueue) put(c net.Conn) bool {
	select {
	case q.conns <- c:
		return true
	case <-q.done:
		return false
	}
}

func (q *connQueue) Accept() (net.Conn, error) {
	select {
	case c := <-q.conns:
		return c, nil
	case <-q.done:
		return nil, net.ErrClosed
	}
}

func (q *connQueue) Close() error {
	q.once.Do(func() { close(q.done) })
	return nil
}

func (q *connQueue) Addr() net.Addr { return q.addr }

// disconnect leaves the hub, and returns once it has: no device's connection
// stays, and nothing listens. switching is held.
func (rm *remote) disconnect() {
	rm.mu.Lock()
	stop, stopped := rm.stop, rm.stopped
	rm.nc, rm.stop, rm.stopped = nil, nil, nil
	rm.changedLocked()
	rm.mu.Unlock()
	if stop != nil {
		stop()
		<-stopped
		slog.Info("relay: off, not at the hub")
	}
}

// relayHandler serves what comes through the relay: the public names, the AI
// chats' connector, and the devices' home and apps by their random names.
func (rm *remote) relayHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The name the device asked for: in its TLS here, for a public name; as
		// the gateway passed it on, for a random one, whose TLS it ended.
		name, sealed := "", r.TLS != nil
		if sealed {
			name = strings.ToLower(r.TLS.ServerName)
		} else if c, _ := r.Context().Value(connKey{}).(net.Conn); c != nil {
			name = transport.NameOf(c)
		}
		if name == "" {
			http.NotFound(w, r)
			return
		}
		if app, home, ok := rm.publicFor(name); ok {
			if host, _, _ := strings.Cut(r.Host, ":"); !strings.EqualFold(host, name) {
				http.Error(w, "misdirected", http.StatusMisdirectedRequest)
				return
			}
			rm.public(w, r, next, name, app, home)
			return
		}
		conf, _ := rm.confNow()
		if rm.isConnector(name) {
			if sealed || conf.Control {
				http.NotFound(w, r) // on the control channel alone
				return
			}
			rm.serveAssistant(w, r, name)
			return
		}
		// A stream name supplied by the gateway is not proof of device TLS.
		// The shell must terminate TLS itself for every sealed device name.
		if sealed != conf.Own {
			http.NotFound(w, r)
			return
		}
		key := rm.keyFor(name)
		if key == "" {
			http.NotFound(w, r)
			return
		}
		// The name it asked TLS for is the one it asks HTTP for: one app's
		// connection never reaches another's (421: a browser asks again on a
		// connection of the name's own, as after HTTP/2 used one connection to
		// the gateway for two names of its certificate).
		if host, _, _ := strings.Cut(r.Host, ":"); !strings.EqualFold(host, name) {
			http.Error(w, "misdirected", http.StatusMisdirectedRequest)
			return
		}
		w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		if key == deviceHome {
			rm.serveHome(w, r, way{origin: "https://" + name})
			return
		}
		app, ok := rm.s.verifiedApp(key)
		if !ok {
			http.NotFound(w, r)
			return
		}
		rm.serveApp(w, r, next, app.ID, way{origin: "https://" + name})
	})
}
