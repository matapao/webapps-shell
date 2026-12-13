package shell

// Connections an app registers while it runs: each one a client of the
// graph, with the nodes it brings (an http client's calls, as the app
// describes them) or discovers (an MCP server's tools, which wait in the
// inbox like any other discovery). The registry is kept in the data folder
// with the secrets it was given; a secret is written and used, never read
// back. A connection that is off has no client and no nodes in the graph.
//
// A connection is its owner's: the app that registered it, or the person's
// own (yours), added in Settings, by the Assistant or from what their Claude
// Code or Codex reaches (connectors.go). The person lets other apps use it on
// their behalf (Apps): a turn of one of those apps may be given its tools,
// and what it sends waits for the person, as the app's own rule for a tool is
// for its own tools alone.

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
)

// connection is one connection an app registered.
type connection struct {
	App      string                 `json:"app"`
	ID       string                 `json:"id"`
	Kind     string                 `json:"kind"` // mcp | http
	Title    string                 `json:"title,omitempty"`
	URL      string                 `json:"url,omitempty"`      // mcp: the server's address
	BaseURL  string                 `json:"base_url,omitempty"` // http: the API's base address
	Headers  map[string]string      `json:"headers,omitempty"`  // secrets: never shown
	Nodes    map[string]*graph.Node `json:"nodes,omitempty"`    // http: the calls it offers, by the app's names
	Enabled  bool                   `json:"enabled"`
	Revision int                    `json:"revision"`
	// Inputs: an API's values, each filled in where its headers and
	// addresses say {name}; secrets, never shown.
	Inputs map[string]string `json:"inputs,omitempty"`
	// Meta: the app's own notes on it, kept and shown back as they came.
	Meta json.RawMessage `json:"meta,omitempty"`
	// Auth: how an HTTP API signs in (oauth.go), and the token it got.
	Auth        *authSpec `json:"auth,omitempty"`
	Token       *token    `json:"token,omitempty"`
	SignInError string    `json:"-"`
	// Names: what its tools' names begin with, chosen once (named).
	Names string `json:"names,omitempty"`
	// Apps: the other apps the person lets use it on their behalf.
	Apps []string `json:"apps,omitempty"`
	// From: where one of the person's own came from: "" added in Settings,
	// assistant, claude-code or codex.
	From string `json:"from,omitempty"`
}

// yours owns the person's own connections: no app's id begins with "_".
const yours = "_you"

// fill puts the connection's inputs in a value; ok is false while one it
// names has none.
func (c *connection) fill(v string) (string, bool) {
	ok := true
	out := inputRef.ReplaceAllStringFunc(v, func(m string) string {
		if x, has := c.Inputs[m[1:len(m)-1]]; has {
			return x
		}
		ok = false
		return m
	})
	return out, ok
}

var inputRef = regexp.MustCompile(`\{[A-Za-z_][A-Za-z0-9_]*\}`)

// address is where the connection's calls go, its inputs filled in.
func (c *connection) address() string {
	at, _ := c.fill(c.URL)
	base, _ := c.fill(c.BaseURL)
	return at + " " + base
}

// moved forgets what was given for the connection's old address, once its
// inputs point it elsewhere: secrets go only where they were given for. It
// keeps the inputs just given, and the headers that are only inputs' places.
func (c *connection) moved(given map[string]string) {
	kept := map[string]string{}
	for k, v := range given {
		if v != "" {
			kept[k] = v
		}
	}
	c.Inputs, c.Token = kept, nil
	for k, v := range c.Headers {
		if !inputRef.MatchString(v) { // a value given as it is: a secret for the old address
			delete(c.Headers, k)
		}
	}
}

// client is the graph's name for the connection's client, and the node that
// discovers an MCP server's tools.
func (c *connection) client() string { return c.App + "." + c.ID }
func (c *connection) prefix() string { return cmp.Or(c.Names, graph.Canon(c.ID)) }

// named chooses, once, what a new connection's tools' names begin with: its
// id, or, where another app's connection has that id, its app and its id,
// so neither takes the other's names. The caller holds the lock.
func (r *registry) named(c *connection) string {
	plain := graph.Canon(c.ID)
	n := r.g.Node(plain)
	taken := n != nil && r.g.AppOf(n) != c.App
	for _, o := range r.conns {
		taken = taken || (o.App != c.App && o.prefix() == plain)
	}
	if taken {
		return graph.Canon(c.App + " " + c.ID)
	}
	return plain
}

// startDiscovery sends node n's discovery for app, asked by askedBy: its
// outbox decided by by, or by the person when by is ""; with autoInbox what
// it finds comes in unasked, unless the shell finds something in it to ask
// about. Whoever placed n runs its discovery, not the startup pass.
func startDiscovery(srv *gates.Server, g *graph.Graph, n *graph.Node, app, askedBy, by string, autoInbox bool) {
	srv.ClaimDiscovery(n.Name)
	if req, err := g.Plan(n, nil); err == nil && req != nil {
		req.AskedBy, req.Origin, req.AutoInbox = askedBy, &graph.Origin{App: app}, autoInbox
		srv.Start(n, req, by)
	}
}

type registry struct {
	mu      sync.Mutex
	authMu  sync.Mutex // one token got at a time
	signIns map[string]*signIn
	file    string
	conns   map[string]*connection // by client name
	srv     *gates.Server
	g       *graph.Graph
}

// openRegistry reads the connections kept in file and places those that are
// on in a's graph.
func openRegistry(srv *gates.Server, file string) (*registry, error) {
	r := &registry{file: file, conns: map[string]*connection{}, srv: srv, g: srv.Graph(), signIns: map[string]*signIn{}}
	if b, err := os.ReadFile(file); err == nil { //nolint:gosec // the connections file the shell keeps in its data folder
		var list []*connection
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		for _, c := range list {
			r.conns[c.client()] = c
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	for _, c := range r.sorted() {
		if c.Enabled {
			if err := r.place(c); err != nil {
				c.Enabled = false
			}
		}
	}
	return r, nil
}

func (r *registry) sorted() []*connection {
	out := make([]*connection, 0, len(r.conns))
	for _, c := range r.conns {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].client() < out[j].client() })
	return out
}

func (r *registry) save() error {
	b, err := json.MarshalIndent(r.sorted(), "", "  ")
	if err != nil {
		return err
	}
	return writeAtomic(r.file, b)
}

// writeAtomic writes a file whole or not at all: a crash midway leaves the one
// before. CreateTemp makes it 0600.
func writeAtomic(file string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+"-*")
	if err != nil {
		return err
	}
	_, err = tmp.Write(b)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), file)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
	}
	return err
}

// place puts a connection's client and nodes in the graph, and starts an MCP
// server's discovery: sending it is the app's choice, made as it registered
// the connection, so the outbox is approved up front; what it finds waits in
// the inbox.
func (r *registry) place(c *connection) error {
	g := r.g
	g.RemoveClient(c.client())
	// A header waiting on a value it hasn't been given yet isn't sent.
	headers := map[string]string{}
	for k, v := range c.Headers {
		if f, ok := c.fill(v); ok {
			headers[k] = f
		}
	}
	spec := map[string]any{"kind": c.Kind, "title": c.Title, "headers": headers, "timeout_sec": 120}
	at, _ := c.fill(c.URL)
	base, _ := c.fill(c.BaseURL)
	switch c.Kind {
	case "mcp":
		spec["url"] = at
	case "http":
		spec["base_url"] = base
	default:
		return fmt.Errorf("a connection is mcp or http, not %q", c.Kind)
	}
	raw, _ := json.Marshal(spec)
	var cl graph.Client
	if err := json.Unmarshal(raw, &cl); err != nil {
		return err
	}
	cl.Name = c.client()
	cl.Literal = true
	if c.Auth != nil && c.Kind == "http" {
		key := c.client()
		cl.SetAuth(func(ctx context.Context) (map[string]string, error) { return r.authHeaders(ctx, key) },
			func() { r.authFailed(key) })
	}
	if err := g.PutClient(&cl); err != nil {
		return err
	}
	if c.Kind == "http" {
		names := make([]string, 0, len(c.Nodes))
		for name := range c.Nodes {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			n := *c.Nodes[name]
			b := graph.Behind{}
			if n.Behind != nil {
				b = *n.Behind
			}
			b.Client, b.Discover, b.Opens = cl.Name, nil, nil
			n.Behind, n.Zone = &b, "" // every call of an app's through the gates
			if _, err := g.PutNode(c.prefix()+"_"+name, &n, cl.Name); err != nil {
				g.RemoveClient(cl.Name)
				return err
			}
		}
		return nil
	}
	n, err := g.PutNode(c.prefix(), &graph.Node{Title: c.Title, Description: "Everything " + c.Title + " offers.",
		Behind: &graph.Behind{Client: cl.Name, Discover: json.RawMessage(`{}`)}}, cl.Name)
	if err != nil {
		g.RemoveClient(cl.Name)
		return err
	}
	// The person added it, in the app or in Settings: its tools come in with
	// no one asked, unless the shell finds something in the list to ask about.
	if c.App == yours {
		startDiscovery(r.srv, g, n, "", "you (your connector "+c.ID+")", "you", true)
		return nil
	}
	startDiscovery(r.srv, g, n, c.App, c.App+" (its connection "+c.ID+")", c.App, true)
	return nil
}

// connTool is one of a connection's tools: as its server or the app names it,
// and the graph's name for it, by which a turn is given it.
type connTool struct {
	Name        string         `json:"name"`
	GraphName   string         `json:"graphName"`
	Title       string         `json:"title,omitempty"`
	Description string         `json:"description,omitempty"`
	InputSchema map[string]any `json:"inputSchema,omitempty"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// connView is a connection as an app sees it: everything but its secrets.
type connView struct {
	App         string          `json:"app"`
	ID          string          `json:"id"`
	Kind        string          `json:"kind"`
	Title       string          `json:"title,omitempty"`
	URL         string          `json:"url,omitempty"`
	BaseURL     string          `json:"base_url,omitempty"`
	Headers     []string        `json:"headers"` // the names of those it holds
	Enabled     bool            `json:"enabled"`
	Revision    int             `json:"revision"`
	Discovering bool            `json:"discovering,omitempty"` // its tools wait in the inbox, or haven't come
	Tools       []connTool      `json:"tools"`
	Filled      []string        `json:"filled"`          // the inputs given a value
	Grant       string          `json:"grant,omitempty"` // how it signs in, where it does
	SignedIn    bool            `json:"signedIn"`
	SigningIn   bool            `json:"signingIn,omitempty"`
	SignInError string          `json:"signInError,omitempty"`
	Meta        json.RawMessage `json:"meta,omitempty"`
	From        string          `json:"from,omitempty"`
	Apps        []string        `json:"apps,omitempty"` // the person's view: the other apps that may use it
}

func (r *registry) view(c *connection) connView {
	v := connView{App: c.App, ID: c.ID, Kind: c.Kind, Title: c.Title, URL: c.URL, BaseURL: c.BaseURL, Headers: []string{},
		Enabled: c.Enabled, Revision: c.Revision, Tools: []connTool{}, Filled: []string{}, Meta: c.Meta, From: c.From}
	for k := range c.Inputs {
		v.Filled = append(v.Filled, k)
	}
	sort.Strings(v.Filled)
	if c.Auth != nil {
		v.Grant = c.Auth.grant()
		v.SignedIn = c.Token != nil && c.Token.Access != ""
		v.SigningIn = r.signIns[c.client()] != nil
		v.SignInError = c.SignInError
	}
	for h := range c.Headers {
		v.Headers = append(v.Headers, h)
	}
	sort.Strings(v.Headers)
	if c.Enabled && c.Kind == "mcp" {
		v.Discovering = !r.g.Revealed(c.prefix())
	}
	for _, n := range r.g.ClientNodes(c.client()) {
		own := strings.TrimPrefix(n.Name, c.prefix()+"_")
		if tool := n.MCPTool(); c.Kind == "mcp" && tool != "" {
			own = tool
		}
		v.Tools = append(v.Tools, connTool{Name: own, GraphName: n.Name, Title: n.Title, Description: n.Description,
			InputSchema: n.InputSchema, Annotations: n.Annotations})
	}
	return v
}

// List is an app's connections.
func (r *registry) List(app string) []connView {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []connView{}
	for _, c := range r.sorted() {
		if c.App == app {
			out = append(out, r.view(c))
		}
	}
	return out
}

// Shared is what the person lets app use of others' connections: each as an
// app sees it, without its owner's notes.
func (r *registry) Shared(app string) []connView {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []connView{}
	for _, c := range r.sorted() {
		if c.App != app && slices.Contains(c.Apps, app) {
			v := r.view(c)
			v.Meta = nil
			out = append(out, v)
		}
	}
	return out
}

// All is every connection, as the person sees them: which other apps may
// use each too.
func (r *registry) All() []connView {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []connView{}
	for _, c := range r.sorted() {
		v := r.view(c)
		v.Apps = append([]string{}, c.Apps...)
		out = append(out, v)
	}
	return out
}

// Lets says whether the connection of graph client name lets app use it on
// the person's behalf.
func (r *registry) Lets(client, app string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.conns[client]
	return c != nil && app != "" && slices.Contains(c.Apps, app)
}

// SetApps is the other apps the person lets use owner's connection id.
func (r *registry) SetApps(owner, id string, apps []string) (connView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.conns[owner+"."+id]
	if c == nil {
		return connView{}, errNotFound
	}
	c.Apps = []string{}
	for _, a := range apps {
		if a != owner && !slices.Contains(c.Apps, a) {
			c.Apps = append(c.Apps, a)
		}
	}
	sort.Strings(c.Apps)
	c.Revision++
	v := r.view(c)
	v.Apps = append([]string{}, c.Apps...)
	return v, r.save()
}

// Put adds a connection, or replaces the app's own of that id, its inputs
// kept: off until the app turns it on, unless it says it is on.
func (r *registry) Put(c *connection) (connView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c.App == "" || len(graph.Terms(c.ID)) == 0 {
		return connView{}, fmt.Errorf("a connection needs an app and an id")
	}
	if c.ID == "page" {
		return connView{}, fmt.Errorf("the id page is what the app offers (its page): give the connection another")
	}
	if old := r.conns[c.client()]; old != nil {
		c.Revision, c.Names, c.Apps = old.Revision+1, old.Names, old.Apps
		if c.From == "" {
			c.From = old.From
		}
		// An API described anew at the same address keeps the values it was
		// given, and its sign-in while it signs in alike: secrets go only
		// where they were given for.
		same := c.Kind == old.Kind && c.URL == old.URL && c.BaseURL == old.BaseURL
		if c.Inputs == nil && same {
			c.Inputs = old.Inputs
		}
		if c.Auth != nil && old.Auth != nil && same {
			ja, _ := json.Marshal(c.Auth)   //nolint:gosec // compared only; clientSecret names the input that holds it, not the secret
			jb, _ := json.Marshal(old.Auth) //nolint:gosec // compared only, as above
			if string(ja) == string(jb) {
				c.Token = old.Token
			}
		}
	} else {
		c.Revision, c.Names = 1, r.named(c)
	}
	if c.Enabled {
		if err := r.place(c); err != nil {
			return connView{}, err
		}
	} else {
		r.g.RemoveClient(c.client())
	}
	r.conns[c.client()] = c
	return r.view(c), r.save()
}

// Change turns a connection on or off, finds an MCP server's tools again,
// gives it new secrets or inputs (a value of "" takes one away), keeps the
// app's notes on it (meta), or removes it.
func (r *registry) Change(app, id, action string, headers map[string]string, meta json.RawMessage) (connView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.conns[app+"."+id]
	if c == nil {
		return connView{}, errNotFound
	}
	switch action {
	case "enable", "rediscover":
		c.Enabled = true
		if err := r.place(c); err != nil {
			c.Enabled = false
			return r.view(c), err
		}
	case "disable":
		c.Enabled = false
		r.g.RemoveClient(c.client())
	case "remove":
		r.g.RemoveClient(c.client())
		delete(r.conns, c.client())
		return connView{App: app, ID: id}, r.save()
	case "inputs":
		if c.Inputs == nil {
			c.Inputs = map[string]string{}
		}
		was := c.address()
		for k, v := range headers {
			if v == "" {
				delete(c.Inputs, k)
			} else {
				c.Inputs[k] = v
			}
		}
		if c.address() != was {
			c.moved(headers)
		}
		if c.Enabled {
			if err := r.place(c); err != nil {
				return r.view(c), err
			}
		}
	case "meta":
		c.Meta = meta
	case "signout":
		r.SignOut(c)
	case "headers":
		if c.Headers == nil {
			c.Headers = map[string]string{}
		}
		for k, v := range headers {
			if v == "" {
				delete(c.Headers, k)
			} else {
				c.Headers[k] = v
			}
		}
		if c.Enabled {
			if err := r.place(c); err != nil {
				return r.view(c), err
			}
		}
	default:
		return connView{}, fmt.Errorf("unknown change %q", action)
	}
	c.Revision++
	return r.view(c), r.save()
}

var errNotFound = fmt.Errorf("no such connection")

// registryRoutes: GET /shell/connections?app=A (its own, and those the person
// lets it use: shared), POST /shell/connections (a
// Connection), POST /shell/connections/{app}/{id}/{action}.
func (s *shell) registryRoutes(mux *http.ServeMux) {
	r := s.registry
	mux.HandleFunc("GET /shell/connections", s.guard(func(w http.ResponseWriter, req *http.Request) {
		if app := req.URL.Query().Get("app"); mine(w, req, app) {
			writeJSON(w, 200, map[string]any{"connections": r.List(app), "shared": r.Shared(app)})
		}
	}))
	mux.HandleFunc("POST /shell/connections", s.guard(func(w http.ResponseWriter, req *http.Request) {
		var c connection
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 8<<20)).Decode(&c); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		if !mine(w, req, c.App) {
			return
		}
		if callerOf(req) != "" {
			// Which other apps use it, and which of the person's agents it
			// came from, are the person's to say, never an app's.
			c.Apps, c.From = nil, ""
		}
		v, err := r.Put(&c) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, v)
	}))
	mux.HandleFunc("POST /shell/connections/{app}/{id}/{action}", s.guard(forApp("app", func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Headers map[string]string `json:"headers"`
			Inputs  map[string]string `json:"inputs"`
			Meta    json.RawMessage   `json:"meta"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20)).Decode(&body)
		if req.PathValue("action") == "signin" {
			u, err := r.SignIn(req.Context(), req.PathValue("app"), req.PathValue("id"))
			switch {
			case errors.Is(err, errNotFound):
				writeJSON(w, 404, map[string]any{"error": err.Error()})
			case err != nil:
				writeJSON(w, 400, map[string]any{"error": err.Error()})
			default:
				writeJSON(w, 200, map[string]any{"url": u})
			}
			return
		}
		values := body.Headers
		if req.PathValue("action") == "inputs" {
			values = body.Inputs
		}
		v, err := r.Change(req.PathValue("app"), req.PathValue("id"), req.PathValue("action"), values, body.Meta) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
		switch {
		case errors.Is(err, errNotFound):
			writeJSON(w, 404, map[string]any{"error": err.Error()})
		case err != nil:
			writeJSON(w, 400, map[string]any{"error": err.Error()})
		default:
			writeJSON(w, 200, v)
		}
	})))
}
