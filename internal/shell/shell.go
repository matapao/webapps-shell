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

	answering offerHub // its apps' open pages that do what they offer (offers.go)

	seenMu sync.Mutex
	seen   map[string]time.Time // when the person last opened each app, for its tile's status

	remote *remote // nil until `remote join`
	rooms  *rooms.Manager

	storage *storage

	catalogue string      // the catalogue shown first (catalogue.go)
	agents    agentSetups // where the person's agents keep their MCP servers (connectors.go)
	seals     seals       // locked apps' files, checked as they are served (seal.go)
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
	ID          string      `json:"id"`
	Name        string      `json:"name"`
	Version     string      `json:"version,omitempty"`
	Description string      `json:"description,omitempty"`
	Icon        string      `json:"icon,omitempty"`
	URL         string      `json:"url"`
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
	// Offers: the tools it offers agents, by name (offers.go).
	Offers map[string]*Offer `json:"offers,omitempty"`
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
	s.storage = newStorage(s)
	tok, err := readToken(data)
	if err != nil {
		return nil, err
	}
	s.token = tok
	s.rooms = rooms.New(qrImage)
	context.AfterFunc(ctx, s.rooms.Close)
	srv.SetCallers(s.caller)
	if s.remote, err = openRemote(s); err != nil {
		slog.Warn("remote devices are off", "err", err) // the shell serves on without them
		s.remote = nil
	}
	if s.registry, err = openRegistry(srv, filepath.Join(data, "registry.json")); err != nil { //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
		return nil, err
	}
	s.turns = newTurns(ctx, s)
	s.addAppTools(srv) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
	srv.OnDecision(s.heard)
	for _, app := range s.Apps() {
		if err := s.placeApp(app); err != nil { //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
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
	file := filepath.Join(data, "token")
	if b, err := os.ReadFile(file); err == nil && len(strings.TrimSpace(string(b))) >= 16 { //nolint:gosec // the token file in the shell's data folder
		return strings.TrimSpace(string(b)), nil
	}
	t := randID() + randID()
	return t, os.WriteFile(file, []byte(t+"\n"), 0o600)
}

// URL is the shell's address for the person's browser, its token in the
// fragment, which no request carries.
func (s *shell) URL() string { return "http://" + s.addr + "/#token=" + s.token }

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
		if strings.HasPrefix(p, app.URL+f+"/") {
			return true
		}
	}
	return false
}

func readApp(dir string) (AppInfo, error) {
	var app AppInfo
	b, err := os.ReadFile(filepath.Join(dir, "app.json")) //nolint:gosec // an app's manifest, in the folder the person installs from or the shell's own
	if err != nil {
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
	if err := checkOffers(app.Offers); err != nil {
		return app, err
	}
	app.URL = "/apps/" + app.ID + "/"
	if app.Icon != "" {
		app.Icon = app.URL + strings.TrimPrefix(path.Clean("/"+app.Icon), "/")
	}
	return app, nil
}

// placeApp adds what an app's graph declares: its clients (named
// <app>.<name>) and nodes. They are what an app may connect at all: services
// it reaches, never a program it starts here, and every call through the
// gates (no zone of their own); what they discover waits in the outbox, as
// the app asks for it, and in the inbox.
func (s *shell) placeApp(app AppInfo) error {
	if err := s.placeOffers(app); err != nil {
		return err
	}
	if app.Graph == nil {
		return nil
	}
	g := s.g
	for name, c := range app.Graph.Clients {
		if c.Kind == "page" || name == "page" {
			return fmt.Errorf("its client %s: what an app's page does is in its offers, under that name", name)
		}
		if c.RunsHere() {
			return fmt.Errorf("its client %s would start a program here: an app's clients are services it reaches", name)
		}
		c.Name, c.Literal, c.Zone = app.ID+"."+name, true, ""
		if err := g.PutClient(c); err != nil {
			return err
		}
	}
	names := make([]string, 0, len(app.Graph.Nodes))
	for n := range app.Graph.Nodes {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, name := range names {
		n := app.Graph.Nodes[name]
		n.Zone = ""
		if n.Behind != nil && n.Behind.Client != "" {
			n.Behind.Client = app.ID + "." + n.Behind.Client
		}
		placed, err := g.PutNode(name, n, "app:"+app.ID)
		if err != nil {
			return err
		}
		if placed.Behind == nil || len(placed.Behind.Discover) == 0 {
			continue
		}
		startDiscovery(s.srv, g, placed, app.ID, app.Name+" (its app.json)", "", false)
	}
	return nil
}

// Install copies an app's folder into the data folder, in place of the same
// app installed before, and keeps it as a revision (revisions.go): what was
// there before stays in its history. An app's own folder installs as it is.
func Install(data, src string) (AppInfo, error) {
	app, err := readApp(src)
	if err != nil {
		return app, err
	}
	dest := appDir(data, app.ID)
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return app, err
	}
	revMu.Lock()
	defer revMu.Unlock()
	if same(src, dest) {
		if _, err := commitLocked(data, app.ID, fmt.Sprintf("Installed %s %s", app.Name, app.Version)); err != nil {
			return app, err
		}
		return app, sealAsMade(data, app)
	}
	if _, err := os.Stat(dest); err == nil {
		if _, err := commitLocked(data, app.ID, "As it was"); err != nil {
			return app, err
		}
	}
	tmp := dest + ".installing"
	_ = os.RemoveAll(tmp)
	if err := copyTree(src, tmp); err != nil {
		_ = os.RemoveAll(tmp)
		return app, err
	}
	if err := swapIn(tmp, dest); err != nil {
		return app, err
	}
	if _, err = commitLocked(data, app.ID, fmt.Sprintf("Installed %s %s", app.Name, app.Version)); err != nil {
		return app, err
	}
	return app, sealAsMade(data, app)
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
		got, err := installFrom(data, shipped)
		done = append(done, got...)
		if err != nil {
			return done, err
		}
	}
	return done, nil
}

func installFrom(data, shipped string) ([]AppInfo, error) {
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
		if have, err := readApp(filepath.Join(data, "apps", app.ID)); err == nil && have.Version == app.Version {
			continue
		}
		if app, err = Install(data, src); err != nil {
			return done, err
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
	dir := filepath.Join(s.data, "folders", app, name)
	if make {
		return dir, os.MkdirAll(dir, 0o700)
	}
	if _, err := os.Stat(dir); err != nil {
		return "", err
	}
	return dir, nil
}

// inside is a path below dir, never outside it.
func inside(dir, rel string) (string, error) {
	clean := path.Clean("/" + strings.ReplaceAll(rel, `\`, "/"))
	p := filepath.Join(dir, filepath.FromSlash(clean))
	if p != dir && !strings.HasPrefix(p, dir+string(filepath.Separator)) {
		return "", errors.New("outside the folder")
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		base, _ := filepath.EvalSymlinks(dir)
		if real != base && !strings.HasPrefix(real, base+string(filepath.Separator)) {
			return "", errors.New("outside the folder")
		}
	}
	return p, nil
}

// ------------------------------------------------------------ routes ---

// Routes serves the shell's page, the apps, and the shell's API.
func (s *shell) Routes(mux *http.ServeMux) {
	s.nameRoutes(mux)
	mux.HandleFunc("GET "+roomsPath, s.roomsSocket)
	mux.HandleFunc("GET "+roomsModule, pageModule("rooms.js"))
	s.offerRoutes(mux)
	s.makingRoutes(mux)
	s.storageRoutes(mux)
	s.catalogueRoutes(mux)
	s.connectorRoutes(mux)
	page, _ := fs.Sub(pageFiles, "page")
	files := http.FileServer(http.FS(page))
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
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
		http.StripPrefix("/shell", files).ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /apps/{id}/", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("id")
		if !appID.MatchString(id) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		if s.changed(id, servedPath(r.URL.Path, id)) {
			refuseChanged(w, r)
			return
		}
		if app, ok := s.installed(id); ok && sandboxed(app, r.URL.Path) {
			h := w.Header()
			fa := "'self'"
			if home, _ := r.Context().Value(framerKey{}).(string); home != "" {
				fa += " " + home // a device's home, which frames it as this computer's page does
			}
			h.Set("Content-Security-Policy", "sandbox allow-scripts allow-pointer-lock; frame-ancestors "+fa)
			h.Set("Access-Control-Allow-Origin", "*") // its pages' origin is opaque: what they load is read across origins
			h.Set("Cross-Origin-Resource-Policy", "cross-origin")
		}
		http.StripPrefix("/apps/"+id, http.FileServer(http.Dir(filepath.Join(s.data, "apps", id)))).ServeHTTP(w, r)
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
			Tools   []string   `json:"tools,omitempty"`   // the graph's names of what it offers agents (offers.go)
		}
		who := callerOf(r)
		meta := map[string]appMeta{}
		if who == "" {
			metaMu.Lock()
			meta = readMeta(s.data)
			metaMu.Unlock()
		}
		var status map[string]appStatus
		if who == "" {
			status = s.turns.status(s.srv.Waiting(), s.seenAt)
		}
		apps := []appView{}
		for _, app := range s.Apps() {
			if !gates.Sees(who, app.ID) {
				continue
			}
			origin := s.appOrigin(app.ID)
			app.Graph = nil
			if app.Icon != "" {
				app.Icon = origin + app.Icon
			}
			app.URL = origin + app.URL
			if who == "" {
				app.URL += "#token=" + s.appToken(app.ID)
			}
			v := appView{AppInfo: app, appMeta: meta[app.ID], Changed: who == "" && meta[app.ID].Locked && s.changed(app.ID, "")}
			if st, ok := status[app.ID]; ok {
				v.Status = &st
			}
			if who == "" {
				for _, n := range s.g.ClientNodes(offerClient(app.ID)) {
					v.Tools = append(v.Tools, n.Name)
				}
			}
			apps = append(apps, v)
		}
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
		if s.turns.busy(app, name) {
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
		w.WriteHeader(204)
	})))
	mux.HandleFunc("POST /shell/held/{id}/settle", s.guard(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Arrived bool `json:"arrived"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		it, ok := s.srv.ItemOf(r.PathValue("id"), callerOf(r))
		if ok {
			it, ok = s.srv.Settled(it.ID, body.Arrived)
		}
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such item"})
			return
		}
		writeJSON(w, 200, it)
	}))
	mux.HandleFunc("GET /shell/apps/{id}/https", s.guard(forApp("id", func(w http.ResponseWriter, r *http.Request) {
		app, ok := s.installed(r.PathValue("id"))
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app"})
			return
		}
		grants := app.HTTPS
		if grants == nil {
			grants = []Grant{}
		}
		writeJSON(w, 200, map[string]any{"https": grants})
	})))
	mux.HandleFunc("GET /shell/apps/{id}/https/{name}", s.guard(forApp("id", s.reach)))
	mux.HandleFunc("POST /shell/apps/{id}/https/{name}", s.guard(forApp("id", s.reach)))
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
	app, ok := s.installed(r.PathValue("id"))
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
	if g == nil || !strings.HasPrefix(g.URL, "https://") {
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
		refuse(502, "couldn't reach it: "+err.Error())
		return
	}
	defer func() { _ = res.Body.Close() }()
	for _, h := range []string{"Date", "Content-Type"} {
		if v := res.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(res.StatusCode)
	_, _ = io.Copy(w, io.LimitReader(res.Body, 8<<20))
}

func (s *shell) readFolder(w http.ResponseWriter, r *http.Request) {
	dir, err := s.folder(r.PathValue("app"), r.PathValue("folder"), false)
	if err != nil {
		writeJSON(w, 404, map[string]any{"error": "no such folder"})
		return
	}
	p, err := inside(dir, r.URL.Query().Get("path"))
	if err != nil {
		writeJSON(w, 403, map[string]any{"error": err.Error()})
		return
	}
	switch r.URL.Query().Get("op") {
	case "list":
		entries, err := os.ReadDir(p)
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
		st, err := os.Stat(p)
		if err != nil || st.IsDir() {
			writeJSON(w, 404, map[string]any{"error": "not there"})
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.ServeFile(w, r, p)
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
	p, err := inside(dir, r.URL.Query().Get("path"))
	if err != nil || p == dir {
		writeJSON(w, 403, map[string]any{"error": "outside the folder"})
		return
	}
	switch r.URL.Query().Get("op") {
	case "mkdir":
		err = os.MkdirAll(p, 0o700)
	case "write":
		if err = os.MkdirAll(filepath.Dir(p), 0o700); err == nil {
			var f *os.File
			if f, err = os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600); err == nil { //nolint:gosec // p is inside the app's folder (inside)
				_, err = io.Copy(f, http.MaxBytesReader(w, r.Body, 512<<20))
				if cerr := f.Close(); err == nil {
					err = cerr
				}
			}
		}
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
