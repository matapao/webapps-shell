package shell

// Who a request is from. The shell's own page is served at 127.0.0.1 (or
// localhost) and holds the shell's token: the person's. Each app is served on
// an origin of its own under localhost, which no other app's
// page can script or read, and its page is given a token of its own, which
// the shell's API takes only from that origin and only for that app: its
// document, folders, connections, turns and held calls. Any other name is
// refused, so a website whose name is rebound to this computer reaches
// nothing.

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path"
	"strings"
	"sync"

	"github.com/matapao/webapps-shell/internal/gates"
)

// Keep the original URLs of profiles already opened in a browser. New
// profiles get a stable namespace even if they use the same port and owner
// token. Moving the data folder or rotating the token leaves URLs intact.
func browserProfile(data string) (string, error) {
	root, err := os.OpenRoot(data)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	const marker = "profile-origin"
	f, err := treeFile(root, marker)
	if errors.Is(err, fs.ErrNotExist) {
		for _, name := range []string{"token", "mcp-tokens"} {
			if _, err := root.Lstat(name); !errors.Is(err, fs.ErrNotExist) {
				return "", err
			}
		}
		label := randID()
		return label, atomicUpload(root, marker, strings.NewReader(label))
	}
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	b, err := readLimit(f, 32)
	if err != nil || len(b) != 32 {
		return "", errors.New("invalid browser profile identifier")
	}
	return string(b), nil
}

func (s *shell) browserHost(id string, m appMeta) string {
	host := m.host(id)
	if s.profile == "" || host == id+".unavailable" {
		return host
	}
	sum := sha256.Sum256([]byte(s.profile + "\x00" + host))
	return id + "." + hex.EncodeToString(sum[:16])
}

// hostApp is the app whose origin a request's host is, "" for the shell's
// own; known is false for a name that is neither.
func (s *shell) hostApp(host string) (app string, known bool) {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	id, ok := gates.LocalName(name)
	if !ok || id == "" {
		return "", ok
	}
	id, _, _ = strings.Cut(id, ".")
	if _, ok := s.installed(id); !ok {
		return id, false
	}
	hostID := s.browserHost(id, metaOf(s.data, id))
	return id, hostID != id+".unavailable" && strings.EqualFold(name, hostID+".localhost")
}

type originKey struct{}

type origin struct {
	app   string
	known bool
}

// origin is hostApp of the request, as hosts found it once.
func (s *shell) origin(r *http.Request) (app string, known bool) {
	if o, ok := r.Context().Value(originKey{}).(origin); ok {
		return o.app, o.known
	}
	return s.hostApp(r.Host)
}

// Derive the app address and credential from the same installation.
func (s *shell) appAddress(id string, settings appMeta) (origin, token string) {
	host := s.browserHost(id, settings)
	m := hmac.New(sha256.New, []byte(s.token))
	m.Write([]byte("app:" + host))
	_, port, _ := net.SplitHostPort(s.addr)
	return "http://" + host + ".localhost:" + port, hex.EncodeToString(m.Sum(nil))
}

func (s *shell) appToken(id string) string {
	_, token := s.appAddress(id, metaOf(s.data, id))
	return token
}

func (s *shell) appOrigin(id string) string {
	origin, _ := s.appAddress(id, metaOf(s.data, id))
	return origin
}

// A serialized origin uses ASCII. EqualFold alone also accepts Unicode
// equivalents of some ASCII letters, such as the long s.
func sameOrigin(got, expected string) bool {
	for i := range len(got) {
		if got[i] >= 0x80 {
			return false
		}
	}
	return strings.EqualFold(got, expected)
}

// Check the entire header before any proxy rewrites the origin.
func originMatchesOrAbsent(r *http.Request, expected string) bool {
	values, sent := r.Header["Origin"]
	return !sent || len(values) == 1 && sameOrigin(values[0], expected)
}

// caller is who a request of the API is from: "" for the person, on the
// shell's own origin with its token, or the app on its own origin with its
// own token; ok is false for anyone else, and for a page of another origin.
func (s *shell) caller(r *http.Request) (string, bool) {
	app, known := s.origin(r)
	if !known {
		return "", false
	}
	want := s.token
	if app != "" {
		want = s.appToken(app)
	}
	if subtle.ConstantTimeCompare([]byte(gates.Bearer(r)), []byte(want)) != 1 {
		return "", false
	}
	if !originMatchesOrAbsent(r, "http://"+r.Host) {
		return "", false
	}
	if app != "" && (!s.deviceCurrent(r, app) || !s.activeApp(app)) {
		return "", false
	}
	return app, true
}

type callerKey struct{}

// guard lets a request of the API through when caller knows who it is from.
func (s *shell) guard(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if app, ok := s.srv.Approver(w, r); ok {
			h(w, r.WithContext(context.WithValue(r.Context(), callerKey{}, app)))
		}
	}
}

// personal is h for the person alone: an app is told there is no such page.
func (s *shell) personal(h http.HandlerFunc) http.HandlerFunc {
	return s.guard(func(w http.ResponseWriter, r *http.Request) {
		if callerOf(r) != "" {
			http.NotFound(w, r)
			return
		}
		h(w, r)
	})
}

// callerOf is who a guarded request is from: "" for the person.
func callerOf(r *http.Request) string {
	app, _ := r.Context().Value(callerKey{}).(string)
	return app
}

// mine says whether the request may act for app: the person for any, an app
// for itself alone; if not, it has answered that there is no such app.
func mine(w http.ResponseWriter, r *http.Request, app string) bool {
	if !gates.Sees(callerOf(r), app) {
		writeJSON(w, 404, map[string]any{"error": "no such app"})
		return false
	}
	return true
}

// forApp is h for the app the path value names, when the request may act
// for it (mine).
func forApp(value string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if mine(w, r, r.PathValue(value)) {
			h(w, r)
		}
	}
}

// The installed app's static SDK modules are separate from the wire socket.
func installedModule(p string) bool {
	return p == actionsModule || p == resourcesModule || p == wiresModule
}

// hosts serves each origin its own: the shell's everything but the apps'
// pages; an app's its own page, the API under /shell/ (but the shell's page
// there, which its route refuses), /boxes and its rooms, never another app's page, the
// shell's MCP servers or the rules; and no other name. It finds the origin
// once, for the handlers after it (origin).
func (s *shell) hosts(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		app, known := s.hostApp(r.Host)
		if app != "" && known && r.URL.Path != roomsPath && r.URL.Path != wiresPath {
			// A replacement never waits on a streaming request while holding the turn lock.
			lease := s.appAccess(app)
			lease.RLock()
			defer lease.RUnlock()
			app, known = s.hostApp(r.Host)
		}
		r = r.WithContext(context.WithValue(r.Context(), originKey{}, origin{app, known}))
		p := path.Clean("/" + r.URL.Path)
		under := func(prefix string) bool { return p == prefix || strings.HasPrefix(p, prefix+"/") }
		switch {
		case !known:
			http.Error(w, "this is the shell at 127.0.0.1", http.StatusMisdirectedRequest)
		case app == "" && under("/apps"):
			http.NotFound(w, r)
		case app != "" && !under("/apps/"+app) && !under("/shell") && !under("/boxes") &&
			p != roomsPath && p != roomsModule && p != roomsLegacy && p != wiresPath && !installedModule(p):
			http.NotFound(w, r)
		default:
			// A worker has the policy of its own response. Cover shell
			// modules and folder files as well as the app's own files.
			if app != "" && !under("/apps") && p != roomsPath && p != wiresPath && (r.Method == "GET" || r.Method == "HEAD") {
				s.appPolicy(w.Header(), r, app)
			}
			next.ServeHTTP(w, r)
		}
	})
}

// Only the app's own origin can carry its requests and sockets. In particular
// an HTTPS grant stays an exact method and URL through the shell. It never
// grants the browser direct access to the rest of that host.
func (s *shell) appPolicy(h http.Header, r *http.Request, app string) {
	page, forwarded := r.Context().Value(pageOriginKey{}).(string)
	if !forwarded {
		page = s.appOrigin(app)
	} else if r.Context().Value(deviceKey{}) == nil {
		return // the public player serves files and rooms alone
	}
	// Keep inline apps and their self-contained game frames, including
	// in-memory modules, workers and WebAssembly. Some browsers need the
	// socket origin explicitly even when it is the page's own.
	const policy = "default-src 'self'; base-uri 'self'; form-action 'self'; object-src 'none'; " +
		"script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval' data: blob:; style-src 'self' 'unsafe-inline' data: blob:; " +
		"img-src 'self' data: blob:; media-src 'self' data: blob:; font-src 'self' data: blob:; " +
		"worker-src 'self' blob:; frame-src 'self' blob:; connect-src 'self' data: blob: ws"
	csp := h.Get("Content-Security-Policy")
	if csp != "" {
		csp += "; "
	}
	h.Set("Content-Security-Policy", csp+policy+strings.TrimPrefix(page, "http"))
	h.Set("Referrer-Policy", "same-origin")
	h.Set("X-DNS-Prefetch-Control", "off")
}

func (s *shell) appHost(id string) string {
	return metaOf(s.data, id).host(id)
}

func (m appMeta) host(id string) string {
	if m.Installation != "" {
		return id + "." + m.Installation
	}
	return id
}

type appAccess struct {
	sync.RWMutex        // protects requests across installation replacement
	build        string // protected by revMu, independent of the app's installation and token
}

func (s *shell) appAccess(id string) *appAccess {
	entry, ok := s.access.Load(id)
	if !ok {
		entry, _ = s.access.LoadOrStore(id, &appAccess{build: randID()})
	}
	return entry.(*appAccess) //nolint:forcetypeassert // appAccess is the only writer and stores only *appAccess values
}

// Under revMu, mark only a published change to the app's files. The two
// homes can compare builds without reading history or exposing commit IDs.
func (s *shell) published(id, revision string, err error) {
	if s != nil && err == nil && revision != "" {
		s.appAccess(id).build = randID()
	}
}
