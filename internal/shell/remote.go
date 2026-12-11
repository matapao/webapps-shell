package shell

// Remote devices: another device's browser reaches an app of this shell from
// anywhere, through a public gateway that passes its TLS, unread, over the hub's
// subjects (internal/tunnel). The TLS ends here, with a certificate of the
// shell's own for the app's name. The person turns it on per app, shows a
// one-time code there (a QR), and approves each device that used one; a device
// then reaches the app as the app's own page does, and nothing else. Nothing
// is kept anywhere but here and on the device.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/matapao/webapps-shell/internal/tunnel"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"golang.org/x/crypto/acme/autocert"
)

const (
	codeLife     = 5 * time.Minute
	codeLetters  = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // none that read as another; 32, so a byte picks one evenly
	codeLen      = 8                                  // 40 bits, for 5 minutes, once: no guessing reaches one
	deviceCookie = "__Host-webapps-device"
	deviceLife   = 30 * 24 * time.Hour
	pendingLife  = 10 * time.Minute // a device not approved by then goes, and pairs again
	hubCA        = "hub-ca.pem"     // the hub's own CA, when join was given one
	pairPath     = "/.webapps/pair"
	waitPath     = "/.webapps/wait" // a waiting device hears here the moment it is decided
	keepAlive    = 25 * time.Second // a stream's comment, so no proxy on the way takes it for idle
)

// RemoteConf is how this shell is reached remotely, as `remote join` wrote it.
type RemoteConf struct {
	Hub   string            `json:"hub"`   // the NATS hub's URL
	Host  string            `json:"host"`  // this shell's name at the hub (its credentials')
	Names map[string]string `json:"names"` // the names apps are reached by, lower-case: name -> app
	// Public: served to anyone, with no device and no approval: the home (its
	// apps' icons, nothing of the person's) by its name, and each public app
	// by its own, as its files alone.
	Home   string            `json:"home,omitempty"`
	Public map[string]string `json:"public,omitempty"` // name -> app
}

// Device is a device that used a code for an app.
type Device struct {
	ID       string    `json:"id"`
	App      string    `json:"app"`
	Name     string    `json:"name"`            // its browser, as it said
	Label    string    `json:"label,omitempty"` // what the person called it, on the device
	Hash     string    `json:"hash,omitempty"`  // of its secret; the secret is the device's alone
	Added    time.Time `json:"added"`
	Seen     time.Time `json:"seen,omitzero"`
	Approved bool      `json:"approved"`
	PQ       bool      `json:"pq"`                  // its last TLS used a post-quantum key exchange
	Live     bool      `json:"connected,omitempty"` // connected now: the person's view only, never kept
}

// remoteState is what the person and the devices change: state.json.
type remoteState struct {
	Off     bool            `json:"off,omitempty"` // remote devices off: the shell isn't at the hub at all
	On      map[string]bool `json:"on"`            // apps turned on for remote devices
	Devices []*Device       `json:"devices"`
}

type pairCode struct {
	code  string
	until time.Time
}

type remote struct {
	s    *shell
	dir  string
	conf RemoteConf  // as joined; never changed while the shell serves
	tls  *tls.Config // nil: certificates from Let's Encrypt

	switching sync.Mutex // one connect or disconnect at a time
	ctx       context.Context
	next      http.Handler

	mu      sync.Mutex
	off     bool
	on      map[string]bool
	devices map[string]*Device
	codes   map[string]pairCode // app -> its one live code
	nc      *nats.Conn
	stop    context.CancelFunc  // ends the connection to the hub; nil while there is none
	stopped chan struct{}       // closed once the connection stop ends has closed
	expire  *time.Timer         // at the next device's end: it goes, and the person sees it go
	conns   map[net.Conn]string // a device's open connections -> the device
	live    map[string]int      // device -> its open connections
	ring    chan struct{}       // closed, and made anew, as anything the person sees changes
}

// gone says whether a device is no longer one: past its life, or not approved
// in time.
func gone(d *Device) bool {
	age := time.Since(d.Added)
	return age > deviceLife || (!d.Approved && age > pendingLife)
}

// confirmCode is what a device that asks to connect shows, and the person
// enters on this computer to approve it: so the device approved is the one in
// front of them, not whoever else got hold of the one-time code.
func (rm *remote) confirmCode(id string) string {
	m := hmac.New(sha256.New, []byte(rm.s.token))
	m.Write([]byte("confirm:" + id))
	n := binary.BigEndian.Uint32(m.Sum(nil)) % 1_000_000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

// changedLocked tells whoever waits on ring (a stream) that something changed.
func (rm *remote) changedLocked() {
	close(rm.ring)
	rm.ring = make(chan struct{})
}

// closeLocked closes the open connections of the devices which says (and of
// any no longer one), after the lock: closing a TLS connection writes to it.
func (rm *remote) closeLocked(which func(*Device) bool) {
	var cs []net.Conn
	for c, id := range rm.conns {
		if d := rm.devices[id]; d == nil || which(d) {
			cs = append(cs, c)
		}
	}
	if len(cs) > 0 {
		go func() {
			for _, c := range cs {
				_ = c.Close()
			}
		}()
	}
}

// ends is when d is no longer a device (gone).
func ends(d *Device) time.Time {
	if !d.Approved {
		return d.Added.Add(pendingLife)
	}
	return d.Added.Add(deviceLife)
}

// expireLocked sets the timer for the next device to go: then it goes, its
// connections close, and the person and a waiting device hear it.
func (rm *remote) expireLocked() {
	var next time.Time
	for _, d := range rm.devices {
		if t := ends(d); next.IsZero() || t.Before(next) {
			next = t
		}
	}
	if rm.expire != nil {
		rm.expire.Stop()
		rm.expire = nil
	}
	if next.IsZero() {
		return
	}
	rm.expire = time.AfterFunc(time.Until(next)+time.Second, func() {
		rm.mu.Lock()
		defer rm.mu.Unlock()
		if err := rm.saveLocked(); err != nil {
			slog.Warn("remote devices", "err", err)
		}
	})
}

func remoteDir(data string) string { return filepath.Join(data, "remote") }

// openRemote reads what `remote join` wrote, and the state since; nil when it
// hasn't run.
func openRemote(s *shell) (*remote, error) {
	dir := remoteDir(s.data)
	b, err := os.ReadFile(filepath.Join(dir, "remote.json")) //nolint:gosec // the shell's own data folder
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil //nolint:nilnil // not joined: no remote, and nothing wrong
	}
	if err != nil {
		return nil, err
	}
	rm := &remote{s: s, dir: dir, on: map[string]bool{}, devices: map[string]*Device{}, codes: map[string]pairCode{},
		conns: map[net.Conn]string{}, live: map[string]int{}, ring: make(chan struct{})}
	if err := json.Unmarshal(b, &rm.conf); err != nil {
		return nil, fmt.Errorf("remote.json: %w", err)
	}
	var st remoteState
	if b, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil { //nolint:gosec // the shell's own data folder
		if err := json.Unmarshal(b, &st); err != nil {
			return nil, fmt.Errorf("state.json: %w", err)
		}
	}
	rm.off = st.Off
	if st.On != nil {
		rm.on = st.On
	}
	for _, d := range st.Devices {
		rm.devices[d.ID] = d
	}
	rm.mu.Lock()
	rm.expireLocked()
	rm.mu.Unlock()
	return rm, nil
}

// RemoteJoin keeps the hub's address, the apps' names and this shell's
// credentials, for the shell to connect as it starts. The shell's name at the
// hub is its credentials' user. caFile, if given, is the hub's own CA: then it
// alone is trusted for the hub's TLS, not the system's.
func RemoteJoin(data string, conf RemoteConf, credsFile, caFile string) (RemoteConf, error) {
	creds, err := os.ReadFile(credsFile) //nolint:gosec // the file the person names
	if err != nil {
		return conf, err
	}
	var ca []byte
	if caFile != "" {
		if ca, err = os.ReadFile(caFile); err != nil { //nolint:gosec // the file the person names
			return conf, err
		}
		if !x509.NewCertPool().AppendCertsFromPEM(ca) {
			return conf, fmt.Errorf("%s: no PEM certificate", caFile)
		}
	}
	tok, err := jwt.ParseDecoratedJWT(creds)
	if err != nil {
		return conf, fmt.Errorf("credentials: %w", err)
	}
	uc, err := jwt.DecodeUserClaims(tok)
	if err != nil {
		return conf, fmt.Errorf("credentials: %w", err)
	}
	if !tunnel.ValidHost(uc.Name) {
		return conf, fmt.Errorf("credentials: the user %q is no host's name (8 to 32 of a-z and 0-9)", uc.Name)
	}
	conf.Host = uc.Name
	dir := remoteDir(data)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return conf, err
	}
	if err := writeAtomic(filepath.Join(dir, "host.creds"), creds); err != nil {
		return conf, err
	}
	pin := filepath.Join(dir, hubCA)
	if ca == nil {
		err = os.Remove(pin)
	} else {
		err = writeAtomic(pin, ca)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return conf, err
	}
	b, _ := json.MarshalIndent(conf, "", "  ")
	return conf, writeAtomic(filepath.Join(dir, "remote.json"), b)
}

func (rm *remote) saveLocked() error {
	rm.changedLocked()
	for id, d := range rm.devices {
		if gone(d) {
			delete(rm.devices, id)
		}
	}
	rm.closeLocked(func(*Device) bool { return false }) // those of devices just gone
	rm.expireLocked()
	st := remoteState{Off: rm.off, On: rm.on, Devices: make([]*Device, 0, len(rm.devices))}
	for _, d := range rm.devices {
		st.Devices = append(st.Devices, d)
	}
	sort.Slice(st.Devices, func(i, j int) bool { return st.Devices[i].Added.Before(st.Devices[j].Added) })
	b, _ := json.Marshal(st)
	return writeAtomic(filepath.Join(rm.dir, "state.json"), b)
}

// names are the names app is reached by.
func (rm *remote) names(app string) []string {
	names := []string{}
	for n, a := range rm.conf.Names {
		if a == app {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

// appFor is the app a name reaches, "" unless that app is installed and on.
func (rm *remote) appFor(name string) string {
	app := rm.conf.Names[strings.ToLower(name)]
	rm.mu.Lock()
	on := rm.on[app]
	rm.mu.Unlock()
	if !on {
		return ""
	}
	if _, ok := rm.s.installed(app); !ok {
		return ""
	}
	return app
}

// publicFor is what a public name serves: the home, or an installed app.
func (rm *remote) publicFor(name string) (app string, home, ok bool) {
	name = strings.ToLower(name)
	if rm.conf.Home != "" && name == rm.conf.Home {
		return "", true, true
	}
	app = rm.conf.Public[name]
	if app == "" {
		return "", false, false
	}
	if _, installed := rm.s.installed(app); !installed {
		return "", false, false
	}
	return app, false, true
}

// ---------------------------------------------------------- serving ---

// start serves remote devices until ctx ends: at the hub unless the person
// turned them off.
func (rm *remote) start(ctx context.Context, next http.Handler) error {
	rm.switching.Lock()
	defer rm.switching.Unlock()
	rm.ctx, rm.next = ctx, next
	rm.mu.Lock()
	off := rm.off
	rm.mu.Unlock()
	if off {
		return nil
	}
	return rm.connect(ctx)
}

// connect goes to the hub and serves the tunnel's streams, until disconnect or
// ctx (the shell's) ends. switching is held.
func (rm *remote) connect(ctx context.Context) error {
	if rm.next == nil || rm.stop != nil {
		return nil // not serving yet, or already at the hub
	}
	status := func(*nats.Conn) {
		rm.mu.Lock()
		rm.changedLocked()
		rm.mu.Unlock()
	}
	opts := []nats.Option{nats.UserCredentials(filepath.Join(rm.dir, "host.creds")),
		nats.MaxReconnects(-1), nats.Name("webapps-shell"), nats.RetryOnFailedConnect(true),
		nats.ConnectHandler(status), nats.ReconnectHandler(status),
		nats.DisconnectErrHandler(func(c *nats.Conn, _ error) { status(c) })}
	if pin := filepath.Join(rm.dir, hubCA); exists(pin) {
		opts = append(opts, nats.RootCAs(pin)) // the hub's own CA, and no other
	}
	nc, err := nats.Connect(rm.conf.Hub, opts...)
	if err != nil {
		return err
	}
	ln, err := tunnel.Listen(nc, rm.conf.Host)
	if err != nil {
		nc.Close()
		return err
	}
	tc := rm.tls
	if tc == nil {
		// Let's Encrypt, whose check comes through the tunnel too, for the names
		// of apps turned on alone.
		m := &autocert.Manager{
			Prompt: autocert.AcceptTOS,
			Cache:  autocert.DirCache(filepath.Join(rm.dir, "certs")),
			HostPolicy: func(_ context.Context, name string) error {
				if _, _, public := rm.publicFor(name); !public && rm.appFor(name) == "" {
					return errors.New("not a name of an app turned on, nor a public one")
				}
				return nil
			},
		}
		tc = m.TLSConfig()
		tc.MinVersion = tls.VersionTLS12
	}
	// A connection idle for 2 minutes goes: a gateway that went away says nothing.
	hs := &http.Server{Handler: rm.handler(rm.next), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) },
		ConnState: func(c net.Conn, st http.ConnState) {
			if st == http.StateClosed || st == http.StateHijacked {
				rm.detach(c)
			}
		}}
	ctx, stop := context.WithCancel(ctx)
	stopped := make(chan struct{})
	rm.mu.Lock()
	rm.nc, rm.stop, rm.stopped = nc, stop, stopped
	rm.changedLocked()
	rm.mu.Unlock()
	go func() {
		<-ctx.Done()
		_ = hs.Close()
		nc.Close()
		close(stopped)
	}()
	go func() {
		if err := hs.Serve(tls.NewListener(ln, tc)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("remote devices", "err", err)
		}
	}()
	slog.Info("remote devices: at the hub", "host", rm.conf.Host)
	return nil
}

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
		slog.Info("remote devices: off, not at the hub")
	}
}

type connKey struct{}

// attach counts the request's connection as the device's: it is connected.
// False when the device was forgotten, or its app turned off, since it was
// read: the request goes no further.
func (rm *remote) attach(r *http.Request, id string) bool {
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if d := rm.devices[id]; d == nil || gone(d) || !d.Approved || !rm.on[d.App] {
		return false
	}
	if c == nil {
		return true
	}
	if _, ok := rm.conns[c]; ok {
		return true
	}
	rm.conns[c] = id
	if rm.live[id]++; rm.live[id] == 1 {
		rm.changedLocked()
	}
	return true
}

func (rm *remote) detach(c net.Conn) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	id, ok := rm.conns[c]
	if !ok {
		return
	}
	delete(rm.conns, c)
	if rm.live[id]--; rm.live[id] <= 0 {
		delete(rm.live, id)
		rm.changedLocked()
	}
}

// deviceToken is the token the app's page on a device asks the API with, as
// the app's local page asks with the app's own: a link from another site,
// which the device's cookie goes with, has none.
func (rm *remote) deviceToken(id string) string {
	m := hmac.New(sha256.New, []byte(rm.s.token))
	m.Write([]byte("device:" + id))
	return hex.EncodeToString(m.Sum(nil))
}

// handler serves a device: pairing, waiting, and once approved, the app as
// its own page is served here (next is the shell's own handler).
func (rm *remote) handler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil {
			http.NotFound(w, r)
			return
		}
		name := strings.ToLower(r.TLS.ServerName)
		if app, home, ok := rm.publicFor(name); ok {
			if host, _, _ := strings.Cut(r.Host, ":"); !strings.EqualFold(host, name) {
				http.Error(w, "misdirected", http.StatusMisdirectedRequest)
				return
			}
			rm.public(w, r, next, name, app, home)
			return
		}
		app := rm.appFor(name)
		if app == "" {
			http.NotFound(w, r)
			return
		}
		// The name it asked TLS for is the one it asks HTTP for: one app's
		// connection never reaches another's (421: a browser asks again on a
		// connection of the name's own).
		if host, _, _ := strings.Cut(r.Host, ":"); !strings.EqualFold(host, name) {
			http.Error(w, "misdirected", http.StatusMisdirectedRequest)
			return
		}
		h := w.Header()
		h.Set("Strict-Transport-Security", "max-age=31536000")
		h.Set("Referrer-Policy", "same-origin") // not no-referrer: with it a form's POST says Origin: null
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		h.Set("Cache-Control", "no-store")
		if r.URL.Path == pairPath {
			rm.pair(w, r, app)
			return
		}
		d := rm.deviceOf(r, app)
		if r.URL.Path == waitPath {
			rm.wait(w, r, app, d)
			return
		}
		switch {
		case d == nil:
			devicePage(w, http.StatusUnauthorized, pageWords(r).scan, "", false)
			return
		case !d.Approved:
			devicePage(w, http.StatusForbidden, rm.fill(pageWords(r).waiting, app),
				`<p class="confirm">`+rm.confirmCode(d.ID)+`</p>`, true)
			return
		}
		if !rm.attach(r, d.ID) {
			devicePage(w, http.StatusUnauthorized, pageWords(r).scan, "", false)
			return
		}
		rm.saw(d, r.TLS.CurveID)
		token := rm.deviceToken(d.ID)
		if r.URL.Path == "/" {
			// The app's page, as the shell opens it, with the device's token.
			http.Redirect(w, r, "/apps/"+app+"/#token="+token, http.StatusFound)
			return
		}
		// Past the app's own files, the API: asked with the device's token
		// alone, which only the app's page on the device has. Its rooms'
		// socket, which a browser opens with no token, from its page alone.
		p := path.Clean("/" + r.URL.Path)
		if p != "/apps/"+app && !strings.HasPrefix(p, "/apps/"+app+"/") && p != roomsPath && p != roomsModule &&
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "only the app's page asks this", http.StatusUnauthorized)
			return
		}
		o := r.Header.Get("Origin")
		if (o != "" || r.URL.Path == roomsPath) && o != "https://"+name {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		// As the app's own page asks, from this computer: every check after
		// this is the one its page gets.
		local := rm.s.appOrigin(app)
		q := r.Clone(context.WithValue(r.Context(), pageOriginKey{}, "https://"+name))
		q.Host, q.RemoteAddr, q.TLS = strings.TrimPrefix(local, "http://"), "127.0.0.1:0", nil
		q.Header.Del("Cookie")
		q.Header.Set("Authorization", "Bearer "+rm.s.appToken(app))
		if o != "" {
			q.Header.Set("Origin", local)
		}
		next.ServeHTTP(noStore{w}, q)
	})
}

// wait tells a waiting device, as a server-sent event, the moment the person
// decides it (or it goes, or its app does): its page then asks again.
func (rm *remote) wait(w http.ResponseWriter, r *http.Request, app string, d *Device) {
	events(w, r, func() (string, <-chan struct{}, bool) {
		rm.mu.Lock()
		defer rm.mu.Unlock()
		if d == nil {
			return "decided", nil, true
		}
		if kept := rm.devices[d.ID]; kept == nil || gone(kept) || kept.Approved || !rm.on[app] {
			return "decided", nil, true
		}
		return "", rm.ring, false
	})
}

// events writes server-sent events: each event() is the data to send now ("" for
// none), the ring to wait on for the next, and whether it was the last. A
// comment every keepAlive keeps a proxy on the way from taking it for idle.
func events(w http.ResponseWriter, r *http.Request, event func() (data string, ring <-chan struct{}, last bool)) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	flush := func() {
		if fl != nil {
			fl.Flush()
		}
	}
	tick := time.NewTicker(keepAlive)
	defer tick.Stop()
	for {
		data, ring, last := event()
		if data != "" {
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return
			}
		}
		flush()
		if last {
			return
		}
	wait:
		for {
			select {
			case <-ring:
				break wait
			case <-tick.C:
				if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
					return
				}
				flush()
			case <-r.Context().Done():
				return
			}
		}
	}
}

// noStore keeps what a device is sent out of its disk: whatever the handler
// said of caching, the response is no-store.
type noStore struct{ http.ResponseWriter }

func (n noStore) WriteHeader(code int) {
	n.Header().Set("Cache-Control", "no-store")
	n.ResponseWriter.WriteHeader(code)
}

func (n noStore) Write(b []byte) (int, error) {
	n.Header().Set("Cache-Control", "no-store") // as Write's own WriteHeader(200) would
	return n.ResponseWriter.Write(b)
}

// FlushError passes a stream's events on as they come (the API's server-sent
// events), no-store too when it is what sends the header.
func (n noStore) FlushError() error {
	n.Header().Set("Cache-Control", "no-store")
	return http.NewResponseController(n.ResponseWriter).Flush()
}

func (n noStore) Flush() { _ = n.FlushError() }

func (n noStore) Unwrap() http.ResponseWriter { return n.ResponseWriter } // http.ResponseController's deadlines

// deviceOf is the device the request's cookie is, for app.
func (rm *remote) deviceOf(r *http.Request, app string) *Device {
	c, err := r.Cookie(deviceCookie)
	if err != nil {
		return nil
	}
	id, secret, ok := strings.Cut(c.Value, ".")
	if !ok {
		return nil
	}
	sum := sha256.Sum256([]byte(secret))
	rm.mu.Lock()
	defer rm.mu.Unlock()
	d := rm.devices[id]
	if d == nil || d.App != app || gone(d) {
		return nil
	}
	if subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(d.Hash)) != 1 {
		return nil
	}
	cp := *d
	return &cp
}

func (rm *remote) saw(d *Device, curve tls.CurveID) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	kept := rm.devices[d.ID]
	if kept == nil {
		return
	}
	now, pq := time.Now(), curve == tls.X25519MLKEM768
	// Kept on disk the first time, when its key exchange changes, and hourly:
	// not on every request.
	save := kept.Seen.IsZero() || kept.PQ != pq || now.Sub(kept.Seen) > time.Hour
	kept.Seen, kept.PQ = now, pq
	if save {
		if err := rm.saveLocked(); err != nil {
			slog.Warn("remote devices", "err", err)
		}
	}
}

// pair shows the code's page (GET: a link's preview uses nothing) and takes
// the code (POST): a device, waiting for the person's approval.
func (rm *remote) pair(w http.ResponseWriter, r *http.Request, app string) {
	words := pageWords(r)
	switch r.Method {
	case http.MethodGet:
		code := strings.ToUpper(r.URL.Query().Get("code"))
		if len(code) != codeLen || strings.Trim(code, codeLetters) != "" {
			code = ""
		}
		// This computer's and the app's names are for whoever has its live
		// code: the page itself is anyone's to ask for.
		text := words.pairPlain
		if rm.codeLive(app, code) {
			text = rm.fill(words.pair, app)
		}
		devicePage(w, 200, text, `<form method="post" action="`+pairPath+`">`+
			`<label>`+words.label+` <input name="name" maxlength="40" autocomplete="off"></label>`+
			`<label>`+words.codeLabel+` <input name="code" class="code" autocomplete="one-time-code" autocapitalize="characters" maxlength="8" value="`+html.EscapeString(code)+`"></label>`+
			`<button>`+words.pairButton+`</button></form>`, false)
	case http.MethodPost:
		if o := r.Header.Get("Origin"); o != "" && o != "https://"+strings.ToLower(r.TLS.ServerName) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		code := strings.ToUpper(strings.TrimSpace(r.PostFormValue("code")))
		id, secret, err := rm.redeem(app, code, r.UserAgent(), r.PostFormValue("name"))
		if err != nil {
			devicePage(w, http.StatusForbidden, words.badCode, "", false)
			return
		}
		http.SetCookie(w, &http.Cookie{Name: deviceCookie, Value: id + "." + secret, Path: "/", MaxAge: int(deviceLife.Seconds()),
			Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		http.Redirect(w, r, "/", http.StatusSeeOther)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// newCode is app's one-time code, in place of any before: good once, for
// codeLife.
func (rm *remote) newCode(app string) pairCode {
	b := make([]byte, codeLen)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = codeLetters[int(b[i])%len(codeLetters)]
	}
	pc := pairCode{code: string(b), until: time.Now().Add(codeLife)}
	rm.mu.Lock()
	rm.codes[app] = pc
	rm.changedLocked()
	rm.mu.Unlock()
	return pc
}

// codeLive says whether code is app's live one-time code, leaving it unused.
func (rm *remote) codeLive(app, code string) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	pc, ok := rm.codes[app]
	return ok && code != "" && time.Now().Before(pc.until) && subtle.ConstantTimeCompare([]byte(code), []byte(pc.code)) == 1
}

// redeem uses app's code: a new device for app, waiting, and its secret.
func (rm *remote) redeem(app, code, agent, label string) (id, secret string, err error) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	pc, ok := rm.codes[app]
	if !ok || time.Now().After(pc.until) || subtle.ConstantTimeCompare([]byte(code), []byte(pc.code)) != 1 {
		return "", "", errors.New("no such code")
	}
	delete(rm.codes, app)
	id, secret = randID(), randID()+randID()
	sum := sha256.Sum256([]byte(secret))
	if len(agent) > 160 {
		agent = agent[:160]
	}
	label = strings.Join(strings.Fields(label), " ")
	if r := []rune(label); len(r) > 40 {
		label = string(r[:40])
	}
	rm.devices[id] = &Device{ID: id, App: app, Name: agent, Label: label, Hash: hex.EncodeToString(sum[:]), Added: time.Now()}
	return id, secret, rm.saveLocked()
}

// ------------------------------------------------- the person's API ---

// remoteApp is an app as the person's page shows it for remote devices.
type remoteApp struct {
	ID      string    `json:"id"`
	Name    string    `json:"name"`
	On      bool      `json:"on"`
	Names   []string  `json:"names"`
	Code    string    `json:"code,omitempty"` // its live one-time code
	Devices []*Device `json:"devices"`
}

// remoteView is what the person's page shows, and the ring that rings when it
// changes (nil when not joined).
func (s *shell) remoteView() (map[string]any, <-chan struct{}) {
	rm := s.remote
	if rm == nil {
		return map[string]any{"joined": false}, nil
	}
	installed := s.Apps()
	rm.mu.Lock()
	defer rm.mu.Unlock()
	byApp := map[string][]*Device{}
	for _, d := range rm.devices {
		if gone(d) {
			continue
		}
		cp := *d
		cp.Hash, cp.Live = "", rm.live[d.ID] > 0
		byApp[d.App] = append(byApp[d.App], &cp)
	}
	apps := []remoteApp{}
	for _, a := range installed {
		ra := remoteApp{ID: a.ID, Name: a.Name, On: rm.on[a.ID], Names: rm.names(a.ID), Devices: byApp[a.ID]}
		if pc, ok := rm.codes[a.ID]; ok && time.Now().Before(pc.until) {
			ra.Code = pc.code
		}
		if ra.Devices == nil {
			ra.Devices = []*Device{}
		}
		sort.Slice(ra.Devices, func(i, j int) bool { return ra.Devices[i].Added.Before(ra.Devices[j].Added) })
		apps = append(apps, ra)
	}
	connected := rm.nc != nil && rm.nc.IsConnected()
	return map[string]any{"joined": true, "on": !rm.off, "host": rm.conf.Host, "connected": connected, "apps": apps}, rm.ring
}

func (s *shell) remoteRoutes(mux *http.ServeMux) {
	joined := func(h http.HandlerFunc) http.HandlerFunc {
		return s.personal(func(w http.ResponseWriter, r *http.Request) {
			if s.remote == nil {
				writeJSON(w, 409, map[string]any{"error": "not joined to a hub: webapps-shell remote join"})
				return
			}
			h(w, r)
		})
	}
	mux.HandleFunc("GET /shell/remote", s.personal(func(w http.ResponseWriter, r *http.Request) {
		v, _ := s.remoteView()
		writeJSON(w, 200, v)
	}))
	// The same, as server-sent events: now, and again each time it changes
	// (once, when not joined).
	mux.HandleFunc("GET /shell/remote/events", s.personal(func(w http.ResponseWriter, r *http.Request) {
		events(w, r, func() (string, <-chan struct{}, bool) {
			v, ring := s.remoteView()
			b, _ := json.Marshal(v)
			return string(b), ring, ring == nil
		})
	}))
	// The switch for all of it: off, the shell leaves the hub and nothing listens.
	mux.HandleFunc("PUT /shell/remote", joined(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			On bool `json:"on"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		rm := s.remote
		rm.switching.Lock()
		defer rm.switching.Unlock()
		rm.mu.Lock()
		rm.off = !body.On
		if rm.off {
			clear(rm.codes)
		}
		err := rm.saveLocked()
		rm.mu.Unlock()
		if err == nil && body.On {
			if err = rm.connect(rm.ctx); err != nil { //nolint:contextcheck // the hub's connection lasts as the shell does, not as this request
				// Not at the hub: the switch says so, to be tried again.
				rm.mu.Lock()
				rm.off = true
				_ = rm.saveLocked()
				rm.mu.Unlock()
			}
		}
		if !body.On {
			rm.disconnect()
		}
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("PUT /shell/remote/apps/{id}", joined(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, ok := s.installed(id); !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		var body struct {
			On bool `json:"on"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		rm := s.remote
		rm.mu.Lock()
		rm.on[id] = body.On
		if !body.On {
			delete(rm.codes, id)
			rm.closeLocked(func(d *Device) bool { return d.App == id })
		}
		err := rm.saveLocked()
		rm.mu.Unlock()
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		w.WriteHeader(204)
	}))
	mux.HandleFunc("POST /shell/remote/apps/{id}/code", joined(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		rm := s.remote
		names := rm.names(id)
		rm.mu.Lock()
		on := rm.on[id]
		rm.mu.Unlock()
		if !on || len(names) == 0 {
			writeJSON(w, 409, map[string]any{"error": "remote devices aren't on for this app"})
			return
		}
		pc := rm.newCode(id)
		link := "https://" + names[0] + pairPath + "?code=" + pc.code
		img, err := qrImage(link)
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"code": pc.code, "link": link, "until": pc.until, "qr": img})
	}))
	// Approved with the code the device shows: the person has it in front of them.
	mux.HandleFunc("POST /shell/remote/devices/{d}/approve", joined(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Code string `json:"code"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<10)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		rm, id := s.remote, r.PathValue("d")
		digits := strings.Join(strings.Fields(body.Code), "")
		if subtle.ConstantTimeCompare([]byte(digits), []byte(strings.ReplaceAll(rm.confirmCode(id), " ", ""))) != 1 {
			writeJSON(w, 403, map[string]any{"error": "that isn't the code the device shows"})
			return
		}
		rm.change(w, id, func(rm *remote, d *Device) { d.Approved = true })
	}))
	mux.HandleFunc("DELETE /shell/remote/devices/{d}", joined(func(w http.ResponseWriter, r *http.Request) {
		s.remote.change(w, r.PathValue("d"), func(rm *remote, d *Device) {
			rm.closeLocked(func(o *Device) bool { return o.ID == d.ID })
			delete(rm.devices, d.ID)
		})
	}))
}

func (rm *remote) change(w http.ResponseWriter, id string, f func(*remote, *Device)) {
	rm.mu.Lock()
	d := rm.devices[id]
	if d == nil || gone(d) {
		rm.mu.Unlock()
		writeJSON(w, 404, map[string]any{"error": "no such device"})
		return
	}
	f(rm, d)
	err := rm.saveLocked()
	rm.mu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	w.WriteHeader(204)
}

// ------------------------------------------------- the device's pages ---

type deviceWords struct {
	scan, waiting, pair, pairPlain, label, codeLabel, pairButton, badCode string
}

// fill puts the app's and this computer's names in words, as text.
func (rm *remote) fill(words, app string) string {
	name := app
	if a, ok := rm.s.installed(app); ok && a.Name != "" {
		name = a.Name
	}
	return strings.NewReplacer("{app}", html.EscapeString(name), "{shell}", html.EscapeString(rm.s.namer.Name())).Replace(words)
}

// pageWords are the device's pages' words, in its browser's language: {app}
// and {shell} are filled in (fill).
func pageWords(r *http.Request) deviceWords {
	al := strings.ToLower(r.Header.Get("Accept-Language"))
	if strings.HasPrefix(al, "nn") {
		return deviceWords{
			scan:       "Skann koden i WebApps for å kople til denne eininga.",
			waiting:    "På <strong>{shell}</strong>: skriv inn denne koden for å godkjenne eininga. Kjem ikkje koden fram der, så godkjenn ikkje.",
			pair:       "Kople denne eininga til <strong>{app}</strong> på <strong>{shell}</strong>, med eingongskoden derifrå.",
			pairPlain:  "Kople denne eininga til, med eingongskoden frå WebApps.",
			label:      "Kva kallar du eininga?",
			codeLabel:  "Eingongskode",
			pairButton: "Kople til",
			badCode:    "Koden verkar ikkje: han er brukt, gått ut eller feil. Lag ein ny i WebApps.",
		}
	}
	if strings.HasPrefix(al, "nb") || strings.HasPrefix(al, "no") {
		return deviceWords{
			scan:       "Skann koden i WebApps for å koble til denne enheten.",
			waiting:    "På <strong>{shell}</strong>: skriv inn denne koden for å godkjenne enheten. Kommer ikke koden fram der, så ikke godkjenn.",
			pair:       "Koble denne enheten til <strong>{app}</strong> på <strong>{shell}</strong>, med engangskoden derfra.",
			pairPlain:  "Koble til denne enheten, med engangskoden fra WebApps.",
			label:      "Hva kaller du enheten?",
			codeLabel:  "Engangskode",
			pairButton: "Koble til",
			badCode:    "Koden virker ikke: den er brukt, utløpt eller feil. Lag en ny i WebApps.",
		}
	}
	return deviceWords{
		scan:       "Scan the code in WebApps to connect this device.",
		waiting:    "On <strong>{shell}</strong>, enter this code to approve this device. If it doesn't ask for one there, don't approve it.",
		pair:       "Connect this device to <strong>{app}</strong> on <strong>{shell}</strong>, with the one-time code from there.",
		pairPlain:  "Connect this device, with the one-time code from WebApps.",
		label:      "What do you call this device?",
		codeLabel:  "One-time code",
		pairButton: "Connect",
		badCode:    "That code doesn't work: it's used, expired or wrong. Make a new one in WebApps.",
	}
}

// devicePage is one of the device's own pages: fixed words, and form, the
// shell's own markup; wait: the page asks again the moment the person
// decides (waitPath), its one script.
func devicePage(w http.ResponseWriter, status int, text, form string, wait bool) {
	csp, head := "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'", ""
	if wait {
		nonce := randID()
		csp += "; script-src 'nonce-" + nonce + "'; connect-src 'self'"
		head = `<script nonce="` + nonce + `">new EventSource("` + waitPath + `").onmessage = () => location.reload();</script>`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", csp)
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">%s<title>WebApps</title>
<style>body{font:17px/1.5 system-ui,sans-serif;max-width:28rem;margin:18vh auto;padding:0 1.5rem;color:#222}input,button{font:inherit;padding:.5rem .75rem}form{display:flex;flex-direction:column;gap:.9rem;align-items:flex-start}label{display:flex;flex-direction:column;gap:.3rem}.code{letter-spacing:.2em;width:14ch;text-transform:uppercase}.confirm{font:600 2.4rem/1.2 ui-monospace,monospace;letter-spacing:.12em}</style></head>
<body><p>%s</p>%s</body></html>`, head, text, form)
}
