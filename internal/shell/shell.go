// Package shell is the shell the person uses: web apps served beside the
// graph, each with its one document and its folders, its turns of the
// person's agent, its connections and their sign-in, and the shell's own page.
package shell

// The shell: web apps served beside the graph, for the person at this
// computer. Its own page (page/) shows the installed apps as icons and,
// beside them, a chat, what happened, and the outbox and inbox. Each app is a
// folder of static files with an app.json, served at /apps/<id>/, with one
// JSON document of its own and folders its turns work in. Everything but the
// pages needs the shell's token, which only the person's browser is given
// (in the address's fragment), and a local connection.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/matapao/webapps-shell/internal/agentruntimes"
	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/rooms"
)

//go:embed all:page
var pageFiles embed.FS

// shell is the shell's state beside the graph's.
type shell struct {
	access   sync.Map // app id -> *sync.RWMutex guarding requests across replacement
	exports  packageCache
	launches launches
	srv      *gates.Server
	g        *graph.Graph
	data     string
	token    string
	registry *registry
	turns    *turns
	addr     string

	amu        sync.Mutex
	activities []activity

	smu    sync.Mutex
	states map[string]*appState

	rmu     sync.Mutex
	rtCache []runtimeStatus
	rtAt    time.Time

	namer *namer

	vmu sync.Mutex // the saved views (views.go)

	enroll *EnrollConf // where it enrolls at a hub, when it was never at one (enroll.go)

	seenMu sync.Mutex
	seen   map[string]time.Time // when the person last opened each app, for its tile's status

	remoteUnavailable bool
	remote            *remote // nil until `remote join`
	rooms             *rooms.Manager

	storage *storage

	// The program it runs as, kept as it started, and how it steps down for
	// a newer one (launch.go). stepDown is nil where nothing serves it.
	exe, program string
	stepDown     func()

	catalogue string      // the catalogue shown first (catalogue.go)
	agents    agentSetups // where the person's agents keep their MCP servers (connectors.go)
	offers    offers      // packages unpacked aside, waiting for the person's word
}

// activity is one thing that happened, for the person.
type activity struct {
	At     time.Time `json:"at"`
	Kind   string    `json:"kind"` // turn | decision | call | app
	App    string    `json:"app,omitempty"`
	Folder string    `json:"folder,omitempty"`
	Text   string    `json:"text"`
}

// AppInfo is an installed app, as its app.json says.
type AppInfo struct {
	manifestSum [32]byte
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Version     string      `json:"version,omitempty"`
	Description string      `json:"description,omitempty"`
	Icon        string      `json:"icon,omitempty"`
	URL         string      `json:"url"`
	LocalTools  bool        `json:"localTools,omitempty"`
	Graph       *graph.File `json:"graph,omitempty"`
	// HTTPS: the addresses the app's page may reach through the shell, each
	// one exact address and method, by the app's name for it.
	HTTPS []Grant `json:"https,omitempty"`
	// Sandboxed: the app's folders whose pages are content it hosts and
	// doesn't trust (a game, a document): each is served sandboxed, its own
	// opaque origin, which the app's own pages alone may frame and which may
	// read its folder's files.
	Sandboxed []string `json:"sandboxed,omitempty"`
	// Editable: false when its maker keeps it as it is (seal.go): it is
	// installed locked, and stays so.
	Editable *bool `json:"editable,omitempty"`
}

// Grant is one address an app may reach: its own plumbing (a licence, its
// feedback), not an agent's call, which goes through the graph's gates.
type Grant struct {
	Name   string `json:"name"`
	Method string `json:"method"` // GET | POST
	URL    string `json:"url"`
}

var appID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)

// folderName is what an app's folder may be named: one plain name, never a
// path ("." and ".." are refused besides).
var folderName = regexp.MustCompile(`^[^/\\\x00]{1,128}$`)

// DefaultData is where the shell keeps its data when not told: the person's
// config folder, and on Windows their local one, which never roams to a
// network folder (an agent's folder there wouldn't start in cmd.exe).
func DefaultData() string {
	where := os.UserConfigDir
	if runtime.GOOS == "windows" {
		where = os.UserCacheDir // %LocalAppData%
	}
	dir, err := where()
	if err != nil {
		dir = os.TempDir()
	}
	return filepath.Join(dir, "webapps-shell")
}

// openShell readies the data folder: its token, its registry and its apps'
// graphs. Its turns end when ctx does.
func openShell(ctx context.Context, srv *gates.Server, data, addr string) (*shell, error) {
	for _, d := range []string{data, filepath.Join(data, "apps"), filepath.Join(data, "state"), filepath.Join(data, "folders")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	s := &shell{srv: srv, g: srv.Graph(), data: data, addr: addr, states: map[string]*appState{}, namer: newNamer(data), catalogue: DefaultCatalogue, agents: defaultSetups()}
	tok, err := readToken(data)
	if err != nil {
		return nil, err
	}
	s.token = tok
	s.storage = newStorage(s)
	if err := initMCPTokens(data); err != nil {
		return nil, err
	}
	srv.SetMCPAuth(s.mcpAuth)
	s.rooms = rooms.New(qrImage)
	context.AfterFunc(ctx, s.rooms.Close)
	srv.SetCallers(s.caller)
	if s.remote, err = openRemote(s); err != nil {
		slog.Warn("remote devices are off", "err", err) // the shell serves on without them
		s.remote = nil
		s.remoteUnavailable = true
	}
	if s.registry, err = openRegistry(ctx, srv, filepath.Join(data, "registry.json"), s.activeApp); err != nil {
		return nil, err
	}
	s.turns = newTurns(ctx, s)
	s.addAppTools(srv)
	srv.OnDecision(s.heard)
	for _, app := range s.Apps() {
		if s.changed(app.ID, "") {
			continue
		}
		if err := s.placeApp(app); err != nil {
			s.note(activity{Kind: "turn", App: app.ID, Text: "Its graph couldn't be added: " + err.Error()})
		}
	}
	return s, nil
}

// readToken is the shell's token, made once and kept in the data folder.
func readToken(data string) (string, error) {
	if t := os.Getenv("WEBAPPS_SHELL_APPROVER_TOKEN"); t != "" {
		_ = os.Unsetenv("WEBAPPS_SHELL_APPROVER_TOKEN")
		return t, nil
	}
	tok, err := storedToken(data)
	if !errors.Is(err, fs.ErrNotExist) {
		return tok, err
	}
	// Only the serving process owns the profile lock. Publish a complete
	// token in one rename so a racing launcher cannot read a partial one.
	t := randID() + randID()
	return t, writeAtomic(filepath.Join(data, "token"), []byte(t+"\n"))
}

func storedToken(data string) (string, error) {
	root, err := os.OpenRoot(data)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile("token")
	if err != nil {
		return "", err
	}
	tok := strings.TrimSpace(string(b))
	if len(tok) < 16 {
		return "", errors.New("invalid owner token in the data folder")
	}
	return tok, nil
}

func (s *shell) note(a activity) {
	if a.At.IsZero() {
		a.At = time.Now()
	}
	s.amu.Lock()
	s.activities = append(s.activities, a)
	if len(s.activities) > 200 {
		s.activities = s.activities[len(s.activities)-200:]
	}
	s.amu.Unlock()
}

// heard is what the gates tell: each decision, as activity.
func (s *shell) heard(it gates.BoxItem) {
	verb := map[bool]string{true: "approved", false: "declined"}[it.Status == "approved"]
	text := fmt.Sprintf("%s %s in the %s (%s), by %s", it.Node, verb, it.Box, it.ID, it.DecidedBy)
	s.note(activity{Kind: "decision", App: it.App, Folder: it.Folder, Text: text})
}

// ------------------------------------------------------------- apps ---

// Apps are the installed apps, by name.
func (s *shell) Apps() []AppInfo {
	entries, _ := os.ReadDir(filepath.Join(s.data, "apps"))
	var out []AppInfo
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if app, ok := s.installed(e.Name()); ok {
			out = append(out, app)
		}
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// installed is the app installed as id.
func (s *shell) installed(id string) (AppInfo, bool) {
	if !appID.MatchString(id) {
		return AppInfo{}, false
	}
	app, err := readApp(filepath.Join(s.data, "apps", id))
	return app, err == nil && app.ID == id
}

// sandboxed says whether p, a path of app's, is in one of its sandboxed folders.
func sandboxed(app AppInfo, p string) bool {
	p = path.Clean("/" + p)
	for _, f := range app.Sandboxed {
		if p == app.URL+f || strings.HasPrefix(p, app.URL+f+"/") {
			return true
		}
	}
	return false
}

func readApp(dir string) (AppInfo, error) {
	var app AppInfo
	b, err := readAppFile(dir, "app.json")
	app.manifestSum = sha256.Sum256(b)
	if err != nil {
		return app, err
	}
	if err := manifestIdentity(b); err != nil {
		return app, err
	}
	if err := json.Unmarshal(b, &app); err != nil {
		return app, fmt.Errorf("app.json: %w", err)
	}
	if !appID.MatchString(app.ID) {
		return app, fmt.Errorf("app.json: id %q must be lowercase letters, digits and dashes", app.ID)
	}
	if app.ID == "shell" { // the shell's own: its chat is the person's own agent
		return app, errors.New(`app.json: the id "shell" is WebApps' own`)
	}
	if app.Name == "" {
		app.Name = app.ID
	}
	for _, f := range app.Sandboxed {
		if !folderName.MatchString(f) || f == "." || f == ".." {
			return app, fmt.Errorf("app.json: sandboxed %q must be one of its folders, by its name", f)
		}
	}
	if app.Graph != nil {
		for _, c := range app.Graph.Clients {
			if c == nil {
				return app, errors.New("missing client in app.json")
			}
		}
		for _, n := range app.Graph.Nodes {
			if n == nil {
				return app, errors.New("missing node in app.json")
			}
		}
	}
	app.URL = "/apps/" + app.ID + "/"
	if app.Icon != "" {
		app.Icon = app.URL + strings.TrimPrefix(path.Clean("/"+app.Icon), "/")
	}
	return app, nil
}

// placeApp adds what an app's graph declares: its clients (named
// <app>.manifest.<name>) and nodes. They are what an app may connect at all: services
// it reaches, never a program it starts here, and every call through the
// gates (no zone of their own); what they discover waits in the outbox, as
// the app asks for it, and in the inbox.
func (s *shell) placeApp(app AppInfo) error {
	if err := s.updateGraph(app, true); err != nil {
		return err
	}
	s.discoverApp(app)
	return nil
}
func (s *shell) validateAppGraph(app AppInfo) error { return s.updateGraph(app, false) }

func (s *shell) updateGraph(app AppInfo, live bool) error {
	clients := map[string]*graph.Client{}
	nodes := map[string]*graph.Node{}
	if app.Graph != nil {
		for name, original := range app.Graph.Clients {
			if original == nil || name == "" || original.RunsHere() {
				return fmt.Errorf("invalid app service %q", name)
			}
			c := *original
			c.Name, c.Literal, c.Zone = app.ID+".manifest."+name, true, ""
			generation := s.appHost(app.ID)
			_, c.Revision, _ = strings.Cut(generation, ".")
			c.CanSend = func() bool { return generation == s.appHost(app.ID) && s.activeApp(app.ID) }
			clients[c.Name] = &c
		}
		for name, original := range app.Graph.Nodes {
			if original == nil {
				return fmt.Errorf("missing app node %q", name)
			}
			n := *original
			if app.LocalTools {
				n.LocalName = graph.Canon(name)
			}
			n.Zone = ""
			if n.Behind != nil {
				b := *n.Behind
				if b.Client != "" {
					b.Client = app.ID + ".manifest." + b.Client
				}
				b.Opens = slices.Clone(b.Opens)
				for i, key := range b.Opens {
					b.Opens[i] = app.nodeName(key)
				}
				n.Behind = &b
			}
			key := app.nodeName(name)
			if canon := graph.Canon(name); nodes[key] != nil || canon == "" || len(canon) > 56 {
				return fmt.Errorf("invalid or duplicate tool name %q", name)
			}
			nodes[key] = &n
		}
	}
	group := "app:" + app.ID
	if !live {
		return s.g.ValidateReplacement(group, clients, nodes)
	}
	return s.g.Replace(group, clients, nodes)
}

func (s *shell) discoverApp(app AppInfo) {
	if s.srv == nil || app.Graph == nil {
		return
	}
	for name, n := range app.Graph.Nodes {
		if n.Behind != nil && len(n.Behind.Discover) > 0 {
			if placed := s.g.Node(app.nodeName(name)); placed != nil {
				startDiscovery(s.srv, s.g, placed, app.ID, app.Name+" (its app.json)", "", false)
			}
		}
	}
}

func (app AppInfo) nodeName(name string) string {
	if app.LocalTools {
		return copyNodeName(app.ID, name)
	}
	return name
}

// A registered name is private to the copy. Hashing the two parts avoids
// collisions when graph normalization merges repeated terms across them.
func copyNodeName(id, name string) string {
	sum := sha256.Sum256([]byte(id + "\x00" + graph.Canon(name)))
	return fmt.Sprintf("copy_%x", sum[:16])
}

// same says whether two paths are one folder.
func same(a, b string) bool {
	sa, errA := os.Stat(a)
	sb, errB := os.Stat(b)
	return errA == nil && errB == nil && os.SameFile(sa, sb)
}

// InstallShipped installs each app shipped with the program, in apps/ next
// to it or, in a macOS bundle, in its Resources (an installer that carries an
// app puts it there: a bundle's Helpers holds code alone), that isn't
// installed at the version shipped; and says which it installed.
func InstallShipped(data string) ([]AppInfo, error) {
	lock, err := lockProfile(data)
	if err != nil {
		return nil, err
	}
	defer func() { _ = lock.Close() }()
	return shippedApps(data, true, nil)
}

func shippedApps(data string, apply bool, base []byte) ([]AppInfo, error) {
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	if real, err := filepath.EvalSymlinks(self); err == nil {
		self = real
	}
	dir := filepath.Dir(self)
	places := []string{filepath.Join(dir, "apps")}
	// The macOS app carries it in its Resources, beside Helpers where the
	// program is: only there, never a folder beside some other program's.
	if runtime.GOOS == "darwin" && filepath.Base(dir) == "Helpers" && strings.HasSuffix(filepath.Dir(filepath.Dir(dir)), ".app") {
		places = append(places, filepath.Join(dir, "..", "Resources", "apps"))
	}
	var done []AppInfo
	for _, shipped := range places {
		got, err := scanShipped(data, shipped, apply, base)
		done = append(done, got...)
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

func installFrom(data, shipped string) ([]AppInfo, error) {
	return scanShipped(data, shipped, true, nil)
}
func scanShipped(data, shipped string, apply bool, base []byte) ([]AppInfo, error) {
	entries, err := os.ReadDir(shipped)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var done []AppInfo
	for _, e := range entries {
		src := filepath.Join(shipped, e.Name())
		app, err := readApp(src)
		if !e.IsDir() || err != nil {
			continue
		}
		if app.ID != e.Name() {
			return done, errors.New("a bundled app's directory does not match its id")
		}
		if have, err := readApp(appDir(data, app.ID)); err == nil {
			m := metaOf(data, app.ID)
			// One kept before WebApps recorded where apps come from starts over (install.go).
			kept := m == (appMeta{})
			if !newer(app.Version, have.Version) || !kept && (m.Kind != "shipped" || m.Source != nil || m.Locked && !m.Maker) {
				continue
			}
		}
		if apply {
			plan := installation{kind: "shipped", id: app.ID, check: func(a AppInfo) error { return validateOffline(data, a, base) }}
			app, err = plan.install(data, src)
			if err != nil {
				return done, err
			}
		}
		done = append(done, app)
	}
	return done, nil
}

func (s *shell) state(id string) *appState {
	if !appID.MatchString(id) {
		return nil
	}
	s.smu.Lock()
	defer s.smu.Unlock()
	if s.states == nil {
		s.states = map[string]*appState{}
	}
	st := s.states[id]
	if st == nil {
		st = &appState{file: filepath.Join(s.data, "state", id+".json"), saved: func() { s.storage.changed(id) }}
		s.states[id] = st
	}
	return st
}

// ------------------------------------------------------------ agents ---

// seenAt is when the person last opened the app (zero: not since the shell started).
func (s *shell) seenAt(app string) time.Time {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	return s.seen[app]
}

// runtimeStatus is an agent the shell runs turns on, as it is here now.
type runtimeStatus struct {
	Runtime   string `json:"runtime"` // claude-code | codex
	Name      string `json:"name"`
	Installed bool   `json:"installed"`
	SignedIn  bool   `json:"signedIn"`
	Version   string `json:"version,omitempty"`
	Program   string `json:"program,omitempty"`
	Login     string `json:"login"`
	Install   string `json:"install"`
	Detail    string `json:"detail,omitempty"`
}

// runtimeName is how people name the runtime a turn names.
func runtimeName(name string) string {
	rt, _ := agentruntimes.ForTurn(name)
	return rt.Name
}

// Runtimes says which agents are here, looked at again after half a minute.
func (s *shell) Runtimes(ctx context.Context) []runtimeStatus {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if s.rtCache != nil && time.Since(s.rtAt) < 30*time.Second {
		return s.rtCache
	}
	var out []runtimeStatus
	for _, name := range []string{"claude-code", "codex"} {
		rt, _ := agentruntimes.ForTurn(name)
		st := runtimeStatus{Runtime: name, Name: rt.Name, Login: rt.Login, Install: rt.InstallLine()}
		if p, err := rt.Locate(); err != nil {
			st.Detail = rt.Name + " isn't installed: run " + st.Install
		} else {
			st.Installed, st.Program = true, p
			st.Version = rt.Version(ctx, p)
			if rt.SignedIn(ctx, p) {
				st.SignedIn = true
			} else {
				st.Detail = rt.Name + " isn't signed in: run " + rt.Login
			}
		}
		out = append(out, st)
	}
	s.rtCache, s.rtAt = out, time.Now()
	return out
}

// ----------------------------------------------------------- folders ---

// folder is an app's folder on disk, made when asked to.
func (s *shell) folder(app, name string, make bool) (string, error) {
	if !appID.MatchString(app) { // the shell's own ("shell") is one too
		return "", errors.New("no such app")
	}
	if !folderName.MatchString(name) || name == "." || name == ".." {
		return "", errors.New("a folder is named by one plain name")
	}
	dir := s.data
	for _, component := range []string{"folders", app, name} {
		dir = filepath.Join(dir, component)
		if make {
			if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
				return "", err
			}
		}
		st, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !st.IsDir() {
			return "", fs.ErrPermission
		}
	}
	return dir, nil
}

func folderPath(r *http.Request) string {
	p := strings.ReplaceAll(r.URL.Query().Get("path"), "\\", "/")
	if p == "" {
		return "."
	}
	if !fs.ValidPath(p) || !filepath.IsLocal(filepath.FromSlash(p)) {
		return ""
	}
	return filepath.FromSlash(p)
}

// ------------------------------------------------------------ routes ---

// Routes serves the shell's page, the apps, and the shell's API.
func (s *shell) Routes(mux *http.ServeMux) {
	s.nameRoutes(mux)
	mux.HandleFunc("GET "+roomsPath, s.roomsSocket)
	mux.HandleFunc("GET "+roomsModule, pageModule("rooms.js"))
	s.makingRoutes(mux)
	s.storageRoutes(mux)
	s.catalogueRoutes(mux)
	s.connectorRoutes(mux)
	page, _ := fs.Sub(pageFiles, "page")
	files := http.FileServer(http.FS(page))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		files.ServeHTTP(w, r)
	})
	// The shell's page shares /shell/ with its API, which an app's origin is
	// served: the page itself is the shell's origin's alone.
	mux.HandleFunc("GET /shell/", func(w http.ResponseWriter, r *http.Request) {
		if app, _ := s.origin(r); app != "" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'none'")
		http.StripPrefix("/shell", files).ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /apps/{id}/", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !appID.MatchString(id) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		s.serveAppFile(w, r, id)
	})
	mux.HandleFunc("GET /apps/{id}", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/apps/"+r.PathValue("id")+"/", http.StatusFound)
	})
	mux.HandleFunc("GET /shell/apps", s.guard(func(w http.ResponseWriter, r *http.Request) {
		// Each app at its own origin; the person's page frames it there with
		// its own token. An app sees only itself.
		// The person's page is told too what the shell keeps of each: its lock, and the app it is a copy of.
		type appView struct {
			AppInfo
			appMeta
			Changed bool       `json:"changed,omitempty"` // locked, and changed outside WebApps since (seal.go)
			Status  *appStatus `json:"status,omitempty"`  // what waits for the person, works or ended since they last looked
		}
		who := callerOf(r)
		var status map[string]appStatus
		if who == "" {
			status = s.turns.status(s.srv.Waiting(), s.seenAt)
		}
		// The URL, its token and the editor's installation identifier all
		// have to describe the same version of the profile.
		revMu.RLock()
		meta := map[string]appMeta{}
		if who == "" {
			metaMu.Lock()
			meta = readMeta(s.data)
			metaMu.Unlock()
		}
		apps := []appView{}
		for _, app := range s.Apps() {
			if !gates.Sees(who, app.ID) {
				continue
			}
			origin := s.appOrigin(app.ID)
			app.Graph = nil
			for i := range app.HTTPS {
				app.HTTPS[i].URL = displayAddress(app.HTTPS[i].URL)
			}
			if app.Icon != "" {
				app.Icon = origin + app.Icon
			}
			app.URL = origin + app.URL
			if who == "" {
				app.URL += "#token=" + s.appToken(app.ID)
			}
			settings := meta[app.ID]
			settings.Source = nil // the listing address is private to the update check
			v := appView{AppInfo: app, appMeta: settings, Changed: who == "" && s.changed(app.ID, "")}
			if st, ok := status[app.ID]; ok {
				v.Status = &st
			}
			apps = append(apps, v)
		}
		revMu.RUnlock()
		writeJSON(w, 200, map[string]any{"apps": apps})
	}))
	// The person opened the app: how its last turn ended is seen.
	mux.HandleFunc("POST /shell/apps/{id}/seen", s.guard(personOnly(func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if _, ok := s.installed(id); !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		s.seenMu.Lock()
		if s.seen == nil {
			s.seen = map[string]time.Time{}
		}
		s.seen[id] = time.Now()
		s.seenMu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})))
	mux.HandleFunc("GET /shell/apps/{id}/state", s.guard(forApp("id", func(w http.ResponseWriter, r *http.Request) {
		if st := s.state(r.PathValue("id")); st != nil {
			st.get(w)
			return
		}
		http.NotFound(w, r)
	})))
	mux.HandleFunc("PUT /shell/apps/{id}/state", s.guard(forApp("id", func(w http.ResponseWriter, r *http.Request) {
		if st := s.state(r.PathValue("id")); st != nil {
			st.put(w, r)
			return
		}
		http.NotFound(w, r)
	})))
	mux.HandleFunc("GET /shell/runtimes", s.guard(func(w http.ResponseWriter, r *http.Request) {
		// What is found is kept for every window a while, so one request going
		// away doesn't cut the checks short.
		writeJSON(w, 200, map[string]any{"runtimes": s.Runtimes(context.WithoutCancel(r.Context()))})
	}))
	mux.HandleFunc("GET /shell/activity", s.guard(func(w http.ResponseWriter, r *http.Request) {
		who := callerOf(r)
		s.amu.Lock()
		items := []activity{}
		for _, a := range slices.Backward(s.activities) {
			if gates.Sees(who, a.App) {
				items = append(items, a)
			}
		}
		s.amu.Unlock()
		writeJSON(w, 200, map[string]any{"items": items})
	}))
	mux.HandleFunc("GET /shell/folders/{app}/{folder}", s.guard(forApp("app", s.readFolder)))
	mux.HandleFunc("POST /shell/folders/{app}/{folder}", s.guard(forApp("app", s.writeFolder)))
	mux.HandleFunc("DELETE /shell/folders/{app}/{folder}", s.guard(forApp("app", func(w http.ResponseWriter, r *http.Request) {
		app, name := r.PathValue("app"), r.PathValue("folder")
		s.turns.mu.Lock()
		defer s.turns.mu.Unlock()
		if s.turns.busyLocked(app, name) {
			writeJSON(w, 409, map[string]any{"error": "a turn still works there"})
			return
		}
		dir, err := s.folder(app, name, false)
		if err != nil {
			writeJSON(w, 404, map[string]any{"error": "no such folder"})
			return
		}
		if err := os.RemoveAll(dir); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		s.storage.changed(app)
		w.WriteHeader(204)
	})))
	mux.HandleFunc("POST /shell/held/{id}/settle", s.guard(func(w http.ResponseWriter, r *http.Request) {
		it, ok := s.srv.ItemOf(r.PathValue("id"), callerOf(r))
		if ok {
			arrived, valid := gates.DecodeSettlement(w, r)
			if !valid {
				http.Error(w, "an arrival decision is required", http.StatusBadRequest)
				return
			}
			it, ok = s.srv.Settled(it.ID, arrived)
		}
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such item"})
			return
		}
		writeJSON(w, 200, it)
	}))
	mux.HandleFunc("GET /shell/apps/{id}/https", s.guard(forApp("id", func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.verifiedApp(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		grants := app.HTTPS
		for i := range grants {
			grants[i].URL = displayAddress(grants[i].URL)
		}
		if grants == nil {
			grants = []Grant{}
		}
		writeJSON(w, 200, map[string]any{"https": grants})
	})))
	mux.HandleFunc("GET /shell/apps/{id}/https/{name}", s.guard(forApp("id", s.reach)))
	mux.HandleFunc("POST /shell/apps/{id}/https/{name}", s.guard(forApp("id", s.reach)))
	mux.HandleFunc("POST /shell/launch", s.launch)
	s.registryRoutes(mux)
	s.turns.Routes(mux)
}

// reachTransport is how granted addresses are reached (a test's own TLS).
var reachTransport http.RoundTripper = http.DefaultTransport

// reach sends an app's request to an address it was granted, exactly, and
// passes back the answer as it came: its status, its body, its Date and
// Content-Type. What the page gives as X-Authorization goes as
// Authorization. A refusal of the shell's own says so in X-Webapps-Shell.
func (s *shell) reach(w http.ResponseWriter, r *http.Request) {
	refuse := func(code int, why string) {
		w.Header().Set("X-Webapps-Shell", "refused")
		writeJSON(w, code, map[string]any{"error": why})
	}
	app, ok := s.verifiedApp(r.PathValue("id"))
	if !ok {
		refuse(404, "no such app")
		return
	}
	var g *Grant
	for i := range app.HTTPS {
		if app.HTTPS[i].Name == r.PathValue("name") {
			g = &app.HTTPS[i]
		}
	}
	if g == nil || !strings.HasPrefix(g.URL, "https://") || graph.ValidateAddress(g.URL) != nil {
		refuse(403, "the app has no such address")
		return
	}
	if !strings.EqualFold(r.Method, g.Method) {
		refuse(405, "that address takes "+g.Method)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		refuse(413, "at most 1 MiB")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	var in io.Reader
	if len(body) > 0 {
		in = strings.NewReader(string(body))
	}
	req, err := http.NewRequestWithContext(ctx, g.Method, g.URL, in)
	if err != nil {
		refuse(500, err.Error())
		return
	}
	if v := r.Header.Get("X-Authorization"); v != "" {
		req.Header.Set("Authorization", v)
	}
	if v := r.Header.Get("Content-Type"); v != "" && len(body) > 0 {
		req.Header.Set("Content-Type", v)
	}
	c := http.Client{Transport: reachTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		refuse(502, "couldn't reach the service")
		return
	}
	defer func() { _ = res.Body.Close() }()
	for _, h := range []string{"Date", "Content-Type"} {
		if v := res.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	raw, err := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	if err != nil || len(raw) > 8<<20 {
		refuse(http.StatusBadGateway, "incomplete or oversized service response")
		return
	}
	// Responses are fetched as data. They must never run as an app or shell page.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", "attachment")
	w.WriteHeader(res.StatusCode)
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
	_, _ = w.Write(raw)
}

func (s *shell) readFolder(w http.ResponseWriter, r *http.Request) {
	dir, err := s.folder(r.PathValue("app"), r.PathValue("folder"), false)
	if err != nil {
		writeJSON(w, 404, map[string]any{"error": "no such folder"})
		return
	}
	root, err := confinedRoot(dir)
	if err == nil {
		defer func() { _ = root.Close() }()
	}
	p := folderPath(r)
	if err != nil || p == "" {
		writeJSON(w, 403, map[string]any{"error": "outside the folder"})
		return
	}
	switch r.URL.Query().Get("op") {
	case "list":
		entries, err := fs.ReadDir(root.FS(), filepath.ToSlash(p))
		if err != nil {
			writeJSON(w, 404, map[string]any{"error": "not there"})
			return
		}
		out := []map[string]any{}
		for _, e := range entries {
			out = append(out, map[string]any{"name": e.Name(), "directory": e.IsDir()})
		}
		writeJSON(w, 200, out)
	case "read":
		st, err := root.Stat(p)
		if err != nil || !st.Mode().IsRegular() {
			writeJSON(w, 404, map[string]any{"error": "not there"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		file, err := root.Open(p)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		defer func() { _ = file.Close() }()
		http.ServeContent(w, r, st.Name(), st.ModTime(), file)
	default:
		writeJSON(w, 400, map[string]any{"error": "op is list or read"})
	}
}

func (s *shell) writeFolder(w http.ResponseWriter, r *http.Request) {
	dir, err := s.folder(r.PathValue("app"), r.PathValue("folder"), true)
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	root, err := confinedRoot(dir)
	if err == nil {
		defer func() { _ = root.Close() }()
	}
	p := folderPath(r)
	if err != nil || p == "" || p == "." {
		writeJSON(w, 403, map[string]any{"error": "outside the folder"})
		return
	}
	switch r.URL.Query().Get("op") {
	case "mkdir":
		err = root.MkdirAll(p, 0700)
	case "write":
		err = atomicUpload(root, p, http.MaxBytesReader(w, r.Body, 512<<20))
	default:
		writeJSON(w, 400, map[string]any{"error": "op is write or mkdir"})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]any{"error": err.Error()})
		return
	}
	s.storage.changed(r.PathValue("app"))
	w.WriteHeader(204)
}

// The gates' own answers, by the shell's short names.
var (
	writeJSON   = gates.WriteJSON
	textResult  = gates.TextResult
	errorResult = gates.ErrorResult
)

func randID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
