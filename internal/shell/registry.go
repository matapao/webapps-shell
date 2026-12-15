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
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
)

// connection is one connection an app registered.
type connection struct {
	App        string                 `json:"app"`
	ID         string                 `json:"id"`
	Kind       string                 `json:"kind"` // mcp | http
	Title      string                 `json:"title,omitempty"`
	URL        string                 `json:"url,omitempty"`      // mcp: the server's address
	BaseURL    string                 `json:"base_url,omitempty"` // http: the API's base address
	Headers    map[string]string      `json:"headers,omitempty"`  // secrets: never shown
	Nodes      map[string]*graph.Node `json:"nodes,omitempty"`    // http: the calls it offers, by the app's names
	Enabled    bool                   `json:"enabled"`
	Generation string                 `json:"generation,omitempty"`
	Revision   int                    `json:"revision"`
	// Shared with the live graph client across edits that keep its tools.
	// A borrowed call can check its grant without taking the registry lock.
	sharing *atomic.Int64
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
	out := []string{at, base}
	if a := c.Auth; a != nil {
		for _, raw := range []string{a.AuthorizationURL, a.TokenURL, a.RevocationURL} {
			endpoint, _ := c.fill(raw)
			out = append(out, endpoint)
		}
	}
	return strings.Join(out, " ")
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
		if inputRef.FindString(v) != v || v == "" { // retain only a single placeholder, never literal credentials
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
	mu       sync.Mutex
	active   func(string) bool
	authMu   sync.Mutex // one token got at a time
	signIns  map[string]*signIn
	file     string
	fallback string
	ctx      context.Context
	retrying bool
	conns    map[string]*connection // by client name
	srv      *gates.Server
	g        *graph.Graph
}

// openRegistry reads the connections kept in file and places those that are
// on in a's graph.
func openRegistry(ctx context.Context, srv *gates.Server, file string, active func(string) bool) (*registry, error) {
	r, recovering, err := readRegistry(file)
	if err != nil {
		return nil, err
	}
	r.ctx, r.active, r.srv, r.g = ctx, active, srv, srv.Graph()
	if recovering {
		if err := r.save(); err != nil {
			r.retrySave()
		}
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

func readRegistry(file string) (*registry, bool, error) {
	r := &registry{file: file, fallback: file + ".revoked", conns: map[string]*connection{}, signIns: map[string]*signIn{}}
	b, err := os.ReadFile(r.fallback)
	recovering := err == nil
	if errors.Is(err, os.ErrNotExist) {
		b, err = os.ReadFile(file) //nolint:gosec // the connections file the shell keeps in its data folder
	}
	if err == nil {
		var list []*connection
		if err := json.Unmarshal(b, &list); err != nil {
			return nil, false, fmt.Errorf("%s: %w", file, err)
		}
		for _, c := range list {
			if c == nil || !c.validID() {
				return nil, false, errors.New("invalid connection entry")
			}
			if c.Generation == "" {
				c.Generation = randID()
			}
			if c.Revision <= 0 {
				c.Revision = 1
			}
			r.conns[c.client()] = c
		}
	} else if !os.IsNotExist(err) {
		return nil, false, err
	}
	return r, recovering, nil
}

// Mirror startup's connection names and tools before checking a candidate
// app. Offline validation never discovers tools, writes recovery files, or
// permits calls to any configured service.
func validateOfflineConnections(data string, g *graph.Graph) error {
	r, _, err := readRegistry(filepath.Join(data, "registry.json"))
	if err != nil {
		return err
	}
	r.g, r.active = g, func(string) bool { return false }
	for _, c := range r.sorted() {
		if c.Enabled {
			if err := r.place(c); err != nil {
				return fmt.Errorf("checking connection %q: %w", c.client(), err)
			}
		}
	}
	return nil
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
	if err := writeAtomic(r.file, b); err != nil {
		return err
	}
	if err := os.Remove(r.fallback); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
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

// Build the whole generation before publishing any tools.
func (r *registry) place(c *connection) error {
	if err := c.checkEndpoint(); err != nil {
		return err
	}
	g := r.g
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
	cl.Name, cl.Literal, cl.Revision = c.client(), true, c.Generation
	cl.CanSend = func() bool { return r.active(c.App) }
	revision := new(atomic.Int64)
	revision.Store(int64(c.Revision))
	c.sharing = revision
	cl.SharingRevision = func() string { return strconv.FormatInt(revision.Load(), 10) }
	if c.Auth != nil && c.Kind == "http" {
		key, gen := c.client(), c.Generation
		cl.SetAuth(func(ctx context.Context) (map[string]string, error) { return r.authHeaders(ctx, key, gen) },
			func() { r.authFailed(key, gen) })
	}
	nodes := map[string]*graph.Node{}
	if c.Kind == "http" {
		for name, original := range c.Nodes {
			if original == nil {
				return fmt.Errorf("missing connection tool %q", name)
			}
			n := *original
			b := graph.Behind{}
			if n.Behind != nil {
				b = *n.Behind
			}
			b.Client, b.Discover, b.Opens = cl.Name, nil, nil
			n.Behind, n.Zone = &b, ""
			nodes[c.prefix()+"_"+name] = &n
		}
	} else {
		nodes[c.prefix()] = &graph.Node{Title: c.Title, Description: "Everything " + c.Title + " offers.",
			Behind: &graph.Behind{Client: cl.Name, Discover: json.RawMessage(`{}`)}}
	}
	if err := g.Replace(cl.Name, map[string]*graph.Client{cl.Name: &cl}, nodes); err != nil {
		return err
	}
	if c.Kind == "mcp" && r.srv != nil {
		n := g.Node(c.prefix())
		if c.App == yours {
			startDiscovery(r.srv, g, n, "", "you (your connector "+c.ID+")", "you", true)
		} else {
			startDiscovery(r.srv, g, n, c.App, c.App+" (its connection "+c.ID+")", c.App, true)
		}
	}
	return nil
}

func displayAddress(raw string) string {
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return "[redacted]"
	}
	out := u.Scheme + "://" + u.Host
	if u.Path != "" && u.Path != "/" || u.RawQuery != "" {
		out += "/…"
	}
	return out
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

// view is a connection as its owner sees it: the app, or the person for their
// own, who gave its address. Anyone else sees it shortened (seenByOthers).
func (r *registry) view(c *connection) connView {
	v := connView{App: c.App, ID: c.ID, Kind: c.Kind, Title: c.Title, URL: c.URL, BaseURL: c.BaseURL, Headers: []string{},
		Enabled: c.Enabled, Revision: c.Revision, Tools: []connTool{}, Filled: []string{}, Meta: c.Meta, From: c.From}
	// The person supplied a manual address. An agent's import, including its
	// immediate create or change response, may contain private path values.
	if c.App == yours && c.From != "" && c.From != "assistant" {
		v.URL, v.BaseURL = displayAddress(c.URL), displayAddress(c.BaseURL)
	}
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

// seenByOthers is a connection as an app or agent other than its owner sees
// it, or the person among every app's: its address without the path or query
// that may hold a key.
func (r *registry) seenByOthers(c *connection) connView {
	v := r.view(c)
	v.URL, v.BaseURL = displayAddress(c.URL), displayAddress(c.BaseURL)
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
			v := r.seenByOthers(c)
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
		v := r.seenByOthers(c)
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
	return c != nil && c.Enabled && app != "" && slices.Contains(c.Apps, app)
}

var errChanged = errors.New("the connection changed, reload its settings")

func (c *connection) validID() bool {
	return (c.App == yours || appID.MatchString(c.App)) && len(graph.Terms(c.ID)) > 0 && !strings.HasPrefix(c.ID, "manifest.") && !strings.ContainsAny(c.ID, "/\\")
}

// Only the saved generation can grant access. A failed graph replacement
// leaves the old graph intact and restores the prior registry on disk.
func (r *registry) commit(key string, next *connection, place bool) error {
	old := r.conns[key]
	set := func(c *connection) {
		if c == nil {
			delete(r.conns, key)
		} else {
			r.conns[key] = c
		}
	}
	set(next)
	if err := r.save(); err != nil {
		set(old)
		return r.restrictOnFailure(key, old, next, err)
	}
	if place {
		var err error
		if next == nil || !next.Enabled {
			err = r.g.Replace(key, nil, nil)
		} else {
			err = r.place(next)
		}
		if err != nil {
			set(old)
			if restore := r.save(); restore != nil {
				return r.saveFallback(errors.Join(err, restore))
			}
			return err
		}
	} else if next != nil && next.sharing != nil {
		next.sharing.Store(int64(next.Revision))
	}
	if place || old != nil && next != nil && next.Revision != old.Revision {
		r.cancelSignIn(key)
	}
	return nil
}

func (r *registry) cancelSignIn(key string) {
	if pending := r.signIns[key]; pending != nil {
		delete(r.signIns, key)
		_ = pending.srv.Close()
	}
}

func (r *registry) SetApps(owner, id string, apps, expected []string, revision int) (connView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	old := r.conns[owner+"."+id]
	if old == nil {
		return connView{}, errNotFound
	}
	visible := slices.DeleteFunc(slices.Clone(old.Apps), func(a string) bool { return !r.active(a) })
	if old.Revision != revision || !slices.Equal(old.Apps, expected) && !slices.Equal(visible, expected) {
		return connView{}, errChanged
	}
	c := *old
	c.Apps = nil
	for _, a := range apps {
		if a != owner && !slices.Contains(c.Apps, a) {
			c.Apps = append(c.Apps, a)
		}
	}
	sort.Strings(c.Apps)
	c.Revision++
	if err := r.commit(c.client(), &c, false); err != nil {
		return connView{}, err
	}
	v := r.seenByOthers(&c)
	v.Apps = slices.Clone(c.Apps)
	return v, nil
}

// Only the public host input may appear in a host. Other input values
// are private and cannot be made visible by spelling them in the authority.
func (c *connection) checkEndpoint() error {
	raw := c.URL
	if c.Kind == "http" {
		raw = c.BaseURL
	}
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || scheme != "http" && scheme != "https" {
		return errors.New("invalid connection address")
	}
	authority, _, _ := strings.Cut(rest, "/")
	authority, _, _ = strings.Cut(authority, "?")
	if inputRef.MatchString(authority) {
		if authority != "{host}" {
			return errors.New("only the public host field can name the service host")
		}
		if c.Auth != nil && (c.Auth.ClientSecret == "host" || c.Auth.RefreshToken == "host") {
			return errors.New("a credential cannot be a service host")
		}
		if host := c.Inputs["host"]; strings.ContainsAny(host, "/?#@\\") {
			return errors.New("invalid service host")
		}
	}
	filled, complete := c.fill(raw)
	if !complete && c.Enabled {
		return errors.New("the service address needs its inputs")
	}
	if !complete {
		filled = inputRef.ReplaceAllString(filled, "placeholder")
	}
	return graph.ValidateAddress(filled)
}

// Put preserves existing authorization only for the same service, recipe,
// input values and headers. The API never accepts a token or sharing list.
func (r *registry) Put(c *connection) (connView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.putLocked(c)
}

func (r *registry) putLocked(c *connection) (connView, error) {
	if !c.validID() {
		return connView{}, errors.New("invalid or reserved app or connection id")
	}
	if c.Kind != "http" && c.Kind != "mcp" {
		return connView{}, errors.New("unknown connection kind")
	}
	for _, n := range c.Nodes {
		if n == nil {
			return connView{}, errors.New("missing connection tool")
		}
	}
	c.Token, c.Apps, c.Generation = nil, nil, randID()
	if old := r.conns[c.client()]; old != nil {
		c.Revision, c.Names = old.Revision+1, old.Names
		if c.From == "" {
			c.From = old.From
		}
		same := c.Kind == old.Kind && c.URL == old.URL && c.BaseURL == old.BaseURL && reflect.DeepEqual(c.Auth, old.Auth) && maps.Equal(c.Headers, old.Headers)
		if same && c.Inputs == nil {
			c.Inputs = old.Inputs
		}
		if same && maps.Equal(c.Inputs, old.Inputs) {
			c.Token, c.Apps, c.Generation = old.Token, old.Apps, old.Generation
		}
	} else {
		// A removed connector can later be recreated under the same name.
		rev, _ := strconv.ParseUint(c.Generation[:7], 16, 32)
		c.Revision, c.Names = int(rev)+1, r.named(c)
	}
	if err := c.checkEndpoint(); err != nil {
		return connView{}, err
	}
	if err := r.commit(c.client(), c, true); err != nil {
		return connView{}, err
	}
	return r.view(c), nil
}

func (r *registry) Change(app, id, action string, values map[string]string, meta json.RawMessage) (connView, error) {
	return r.change(app, id, action, values, meta, nil)
}

// Settings edits must still describe the connector on screen. An app may
// change its own connection directly, without a Settings revision.
func (r *registry) change(app, id, action string, values map[string]string, meta json.RawMessage, expected *int) (connView, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	key := app + "." + id
	old := r.conns[key]
	if old == nil {
		return connView{}, errNotFound
	}
	if expected != nil && (*expected <= 0 || old.Revision != *expected) {
		return connView{}, errChanged
	}
	c := *old
	c.Inputs, c.Headers = maps.Clone(old.Inputs), maps.Clone(old.Headers)
	switch action {
	case "enable", "rediscover":
		c.Enabled = true
	case "disable":
		c.Enabled = false
	case "remove":
		return connView{App: app, ID: id}, r.commit(key, nil, true)
	case "inputs", "headers":
		dest := &c.Inputs
		if action == "headers" {
			dest = &c.Headers
		}
		if *dest == nil {
			*dest = map[string]string{}
		}
		for k, v := range values {
			if v == "" {
				delete(*dest, k)
			} else {
				(*dest)[k] = v
			}
		}
		if c.address() != old.address() {
			c.moved(values)
		}
		if !maps.Equal(old.Inputs, c.Inputs) || !maps.Equal(old.Headers, c.Headers) {
			c.Token, c.Apps, c.Generation, c.SignInError = nil, nil, randID(), ""
		}
	case "meta":
		c.Meta = meta
	case "signout":
		c.Token, c.Apps, c.Generation, c.SignInError = nil, nil, randID(), ""
	default:
		return connView{}, fmt.Errorf("unknown change %q", action)
	}
	c.Revision++
	if err := r.commit(key, &c, action != "meta"); err != nil {
		return connView{}, err
	}
	if action == "signout" {
		r.revoke(old)
	}
	if expected != nil {
		// Settings also changes connections registered by an app. Its
		// response must hide the same address details as the list.
		return r.seenByOthers(&c), nil
	}
	return r.view(&c), nil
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
			c.Apps, c.From, c.Names = nil, "", ""
		}
		v, err := r.Put(&c)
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
