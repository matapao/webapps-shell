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
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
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
	"rsc.io/qr"
)

const (
	codeLife     = 5 * time.Minute
	codeLetters  = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // none that read as another; 32, so a byte picks one evenly
	codeLen      = 8                                  // 40 bits, for 5 minutes, once: no guessing reaches one
	deviceCookie = "__Host-webapps-device"
	deviceLife   = 30 * 24 * time.Hour
	pairPath     = "/.webapps/pair"
)

// RemoteConf is how this shell is reached remotely, as `remote join` wrote it.
type RemoteConf struct {
	Hub   string            `json:"hub"`   // the NATS hub's URL
	Host  string            `json:"host"`  // this shell's name at the hub (its credentials')
	Names map[string]string `json:"names"` // the names apps are reached by, lower-case: name -> app
}

// Device is a device that used a code for an app.
type Device struct {
	ID       string    `json:"id"`
	App      string    `json:"app"`
	Name     string    `json:"name"`           // its browser, as it said
	Hash     string    `json:"hash,omitempty"` // of its secret; the secret is the device's alone
	Added    time.Time `json:"added"`
	Seen     time.Time `json:"seen,omitzero"`
	Approved bool      `json:"approved"`
	PQ       bool      `json:"pq"` // its last TLS used a post-quantum key exchange
}

// remoteState is what the person and the devices change: state.json.
type remoteState struct {
	On      map[string]bool `json:"on"` // apps turned on for remote devices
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

	mu      sync.Mutex
	on      map[string]bool
	devices map[string]*Device
	codes   map[string]pairCode // app -> its one live code
	nc      *nats.Conn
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
	rm := &remote{s: s, dir: dir, on: map[string]bool{}, devices: map[string]*Device{}, codes: map[string]pairCode{}}
	if err := json.Unmarshal(b, &rm.conf); err != nil {
		return nil, fmt.Errorf("remote.json: %w", err)
	}
	var st remoteState
	if b, err := os.ReadFile(filepath.Join(dir, "state.json")); err == nil { //nolint:gosec // the shell's own data folder
		if err := json.Unmarshal(b, &st); err != nil {
			return nil, fmt.Errorf("state.json: %w", err)
		}
	}
	if st.On != nil {
		rm.on = st.On
	}
	for _, d := range st.Devices {
		rm.devices[d.ID] = d
	}
	return rm, nil
}

// RemoteJoin keeps the hub's address, the apps' names and this shell's
// credentials, for the shell to connect as it starts. The shell's name at the
// hub is its credentials' user.
func RemoteJoin(data string, conf RemoteConf, credsFile string) (RemoteConf, error) {
	creds, err := os.ReadFile(credsFile) //nolint:gosec // the file the person names
	if err != nil {
		return conf, err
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
	b, _ := json.MarshalIndent(conf, "", "  ")
	return conf, writeAtomic(filepath.Join(dir, "remote.json"), b)
}

func (rm *remote) saveLocked() error {
	st := remoteState{On: rm.on, Devices: make([]*Device, 0, len(rm.devices))}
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

// ---------------------------------------------------------- serving ---

// start connects to the hub and serves the tunnel's streams until ctx ends.
func (rm *remote) start(ctx context.Context, next http.Handler) error {
	nc, err := nats.Connect(rm.conf.Hub, nats.UserCredentials(filepath.Join(rm.dir, "host.creds")),
		nats.MaxReconnects(-1), nats.Name("webapps-shell"), nats.RetryOnFailedConnect(true))
	if err != nil {
		return err
	}
	ln, err := tunnel.Listen(nc, rm.conf.Host)
	if err != nil {
		nc.Close()
		return err
	}
	rm.mu.Lock()
	rm.nc = nc
	rm.mu.Unlock()
	tc := rm.tls
	if tc == nil {
		// Let's Encrypt, whose check comes through the tunnel too, for the names
		// of apps turned on alone.
		m := &autocert.Manager{
			Prompt: autocert.AcceptTOS,
			Cache:  autocert.DirCache(filepath.Join(rm.dir, "certs")),
			HostPolicy: func(_ context.Context, name string) error {
				if rm.appFor(name) == "" {
					return errors.New("not a name of an app turned on")
				}
				return nil
			},
		}
		tc = m.TLSConfig()
		tc.MinVersion = tls.VersionTLS12
	}
	// A connection idle for 2 minutes goes: a gateway that went away says nothing.
	hs := &http.Server{Handler: rm.handler(next), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute}
	go func() {
		<-ctx.Done()
		_ = hs.Close()
		nc.Close()
	}()
	go func() {
		if err := hs.Serve(tls.NewListener(ln, tc)); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Printf("remote devices: %v", err)
		}
	}()
	log.Printf("remote devices: at the hub as %s", rm.conf.Host)
	return nil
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
		switch {
		case d == nil:
			devicePage(w, http.StatusUnauthorized, pageWords(r).scan, "", false)
			return
		case !d.Approved:
			devicePage(w, http.StatusForbidden, pageWords(r).waiting, "", true)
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
		// alone, which only the app's page on the device has.
		if p := path.Clean("/" + r.URL.Path); p != "/apps/"+app && !strings.HasPrefix(p, "/apps/"+app+"/") &&
			subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
			http.Error(w, "only the app's page asks this", http.StatusUnauthorized)
			return
		}
		o := r.Header.Get("Origin")
		if o != "" && o != "https://"+name {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		// As the app's own page asks, from this computer: every check after
		// this is the one its page gets.
		local := rm.s.appOrigin(app)
		q := r.Clone(r.Context())
		q.Host, q.RemoteAddr, q.TLS = strings.TrimPrefix(local, "http://"), "127.0.0.1:0", nil
		q.Header.Del("Cookie")
		q.Header.Set("Authorization", "Bearer "+rm.s.appToken(app))
		if o != "" {
			q.Header.Set("Origin", local)
		}
		next.ServeHTTP(noStore{w}, q)
	})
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

func (n noStore) Unwrap() http.ResponseWriter { return n.ResponseWriter } // http.ResponseController's flush and deadlines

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
	if d == nil || d.App != app || time.Since(d.Added) > deviceLife { // paired again after deviceLife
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
			log.Printf("remote devices: %v", err)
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
		devicePage(w, 200, words.pair, `<form method="post" action="`+pairPath+`"><input name="code" autocomplete="one-time-code" autocapitalize="characters" maxlength="8" value="`+html.EscapeString(code)+`"> <button>`+words.pairButton+`</button></form>`, false)
	case http.MethodPost:
		if o := r.Header.Get("Origin"); o != "" && o != "https://"+strings.ToLower(r.TLS.ServerName) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		code := strings.ToUpper(strings.TrimSpace(r.PostFormValue("code")))
		id, secret, err := rm.redeem(app, code, r.UserAgent())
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
	rm.mu.Unlock()
	return pc
}

// redeem uses app's code: a new device for app, waiting, and its secret.
func (rm *remote) redeem(app, code, agent string) (id, secret string, err error) {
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
	rm.devices[id] = &Device{ID: id, App: app, Name: agent, Hash: hex.EncodeToString(sum[:]), Added: time.Now()}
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
		rm := s.remote
		if rm == nil {
			writeJSON(w, 200, map[string]any{"joined": false})
			return
		}
		installed := s.Apps()
		rm.mu.Lock()
		defer rm.mu.Unlock()
		byApp := map[string][]*Device{}
		for _, d := range rm.devices {
			cp := *d
			cp.Hash = ""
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
		writeJSON(w, 200, map[string]any{"joined": true, "host": rm.conf.Host, "connected": connected, "apps": apps})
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
		png, err := qr.Encode(link, qr.M)
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		png.Scale = 8
		writeJSON(w, 200, map[string]any{
			"code": pc.code, "link": link, "until": pc.until,
			"qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(png.PNG()),
		})
	}))
	mux.HandleFunc("POST /shell/remote/devices/{d}/approve", joined(func(w http.ResponseWriter, r *http.Request) {
		s.remote.change(w, r.PathValue("d"), func(rm *remote, d *Device) { d.Approved = true })
	}))
	mux.HandleFunc("DELETE /shell/remote/devices/{d}", joined(func(w http.ResponseWriter, r *http.Request) {
		s.remote.change(w, r.PathValue("d"), func(rm *remote, d *Device) { delete(rm.devices, d.ID) })
	}))
}

func (rm *remote) change(w http.ResponseWriter, id string, f func(*remote, *Device)) {
	rm.mu.Lock()
	d := rm.devices[id]
	if d == nil {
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
	scan, waiting, pair, pairButton, badCode string
}

// pageWords are the device's pages' words, in its browser's language.
func pageWords(r *http.Request) deviceWords {
	al := strings.ToLower(r.Header.Get("Accept-Language"))
	if strings.HasPrefix(al, "nn") {
		return deviceWords{
			scan:       "Skann koden i WebApps for å kople til denne eininga.",
			waiting:    "Ventar på at du godkjenner denne eininga i WebApps …",
			pair:       "Kople til denne eininga med eingongskoden frå WebApps.",
			pairButton: "Kople til",
			badCode:    "Koden verkar ikkje: han er brukt, gått ut eller feil. Lag ein ny i WebApps.",
		}
	}
	if strings.HasPrefix(al, "nb") || strings.HasPrefix(al, "no") {
		return deviceWords{
			scan:       "Skann koden i WebApps for å koble til denne enheten.",
			waiting:    "Venter på at du godkjenner denne enheten i WebApps …",
			pair:       "Koble til denne enheten med engangskoden fra WebApps.",
			pairButton: "Koble til",
			badCode:    "Koden virker ikke: den er brukt, utløpt eller feil. Lag en ny i WebApps.",
		}
	}
	return deviceWords{
		scan:       "Scan the code in WebApps to connect this device.",
		waiting:    "Waiting for you to approve this device in WebApps…",
		pair:       "Connect this device with the one-time code from WebApps.",
		pairButton: "Connect",
		badCode:    "That code doesn't work: it's used, expired or wrong. Make a new one in WebApps.",
	}
}

// devicePage is one of the device's own pages: fixed words, and form, the
// shell's own markup; refresh asks again every 3 seconds.
func devicePage(w http.ResponseWriter, status int, text, form string, refresh bool) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; frame-ancestors 'none'")
	w.WriteHeader(status)
	head := ""
	if refresh {
		head = `<meta http-equiv="refresh" content="3">`
	}
	_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">%s<title>WebApps</title>
<style>body{font:17px/1.5 system-ui,sans-serif;max-width:28rem;margin:18vh auto;padding:0 1.5rem;color:#222}input,button{font:inherit;padding:.5rem .75rem}input{letter-spacing:.2em;width:9ch;text-transform:uppercase}</style></head>
<body><p>%s</p>%s</body></html>`, head, text, form)
}
