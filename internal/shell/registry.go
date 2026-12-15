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
	"github.com/matapao/webapps-shell/internal/jsonutil"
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
	sharing   *atomic.Pointer[grants]
	discovery string // live discovery call ID, never persisted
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
	Apps   []string `json:"apps,omitempty"`
	Grants grants   `json:"grants,omitempty"`
	// From: where one of the person's own came from: "" added in Settings,
	// assistant, claude-code or codex.
	From string `json:"from,omitempty"`
}

// A grant lasts until this app loses access. Keep it through unrelated edits
// and restarts so another app's pending calls remain valid. Only Apps confers
// access, including when reading a registry written before per-app grants.
type grants map[string]string

func (c *connection) setGrants(previous grants) {
	c.Grants = make(grants, len(c.Apps))
	for _, app := range c.Apps {
		if id := previous[app]; id != "" {
			c.Grants[app] = id
		} else {
			c.Grants[app] = strconv.Itoa(c.Revision)
		}
	}
}

// Publish an immutable snapshot before cancelling withdrawn calls. The graph
// checks the snapshot while holding its own lock and must never take r.mu.
func (r *registry) publish(c, old *connection) {
	if c.sharing == nil {
		return
	}
	current := c.Grants
	c.sharing.Store(&current)
	for app := range old.Grants {
		if current[app] == "" {
			r.g.Revoke(c.client(), app)
		}
	}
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

// Reserve tool prefixes even for disabled connectors. Graph lookup ignores
// word order, so the app prefix itself can collide (e.g. north-east and
// east-north). Keep the chosen prefix for the life of the connection.
func (r *registry) named(c *connection) string {
	used := make(map[string]bool, len(r.conns))
	for _, other := range r.conns {
		prefix := other.prefix()
		used[graph.TermKey(prefix)] = true
		if other.Kind == "http" {
			for name := range other.Nodes {
				used[graph.TermKey(prefix+"_"+name)] = true
			}
		}
	}
	taken := func(name string) bool { return used[graph.TermKey(name)] || r.g.Node(name) != nil }
	available := func(prefix string) bool {
		if taken(prefix) {
			return false
		}
		for name := range c.Nodes {
			if taken(prefix + "_" + name) {
				return false
			}
		}
		return true
	}
	if plain := graph.Canon(c.ID); available(plain) {
		return plain
	}
	base := graph.Canon(c.App + " " + c.ID)
	for prefix, i := base, 2; ; i++ {
		if available(prefix) {
			return prefix
		}
		prefix = base + "_" + strconv.Itoa(i)
	}
}

// startDiscovery sends node n's discovery for app, asked by askedBy: its
// outbox decided by by, or by the person when by is ""; with autoInbox what
// it finds comes in unasked, unless the shell finds something in it to ask
// about. Whoever placed n runs its discovery, not the startup pass.
func startDiscovery(srv *gates.Server, g *graph.Graph, n *graph.Node, origin *graph.Origin, askedBy, by string, autoInbox bool) string {
	if req, err := g.Plan(n, nil); err == nil && req != nil {
		req.AskedBy, req.Origin, req.AutoInbox = askedBy, origin, autoInbox
		return srv.Start(n, req, by).ID
	}
	return ""
}

type registry struct {
	mu         sync.Mutex
	active     func(string) bool
	refreshing map[string]chan struct{} // one token request per connection
	signIns    map[string]*signIn
	file       string
	fallback   string
	ctx        context.Context
	retrying   bool
	conns      map[string]*connection // by client name
	srv        *gates.Server
	g          *graph.Graph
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
	b, err := readProfileFile(r.fallback)
	recovering := err == nil
	if errors.Is(err, os.ErrNotExist) {
		b, err = readProfileFile(file)
	}
	if err == nil {
		var list []*connection
		if err := jsonutil.Decode(b, &list); err != nil {
			return nil, false, fmt.Errorf("%s: %w", file, err)
		}
		for _, c := range list {
			if c == nil || !c.validID() || r.conns[c.client()] != nil {
				return nil, false, errors.New("invalid connection entry")
			}
			if c.Generation == "" {
				c.Generation = randID()
			}
			if c.Revision <= 0 {
				c.Revision = 1
			}
			c.setGrants(c.Grants)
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
	out := slices.AppendSeq(make([]*connection, 0, len(r.conns)), maps.Values(r.conns))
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
	owner := c.App
	cl.CanSend = func() bool { return r.active(owner) }
	sharing := new(atomic.Pointer[grants])
	current := c.Grants
	sharing.Store(&current)
	c.sharing = sharing
	cl.SharingRevision = func(app string) string { return (*sharing.Load())[app] }
	if c.Auth != nil && c.Kind == "http" {
		key, gen := c.client(), c.Generation
		cl.SetAuth(func(ctx context.Context) (map[string]string, func(), error) {
			return r.authHeaders(ctx, key, gen)
		})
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
			c.discovery = startDiscovery(r.srv, g, n, &graph.Origin{}, "you (your connector "+c.ID+")", "you", true)
		} else {
			c.discovery = startDiscovery(r.srv, g, n, &graph.Origin{App: c.App, Installation: metaOf(filepath.Dir(r.file), c.App).Installation}, c.App+" (its connection "+c.ID+")", c.App, true)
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
	App             string          `json:"app"`
	ID              string          `json:"id"`
	Kind            string          `json:"kind"`
	Title           string          `json:"title,omitempty"`
	URL             string          `json:"url,omitempty"`
	BaseURL         string          `json:"base_url,omitempty"`
	Headers         []string        `json:"headers"` // the names of those it holds
	Enabled         bool            `json:"enabled"`
	Revision        int             `json:"revision"`
	Discovering     bool            `json:"discovering,omitempty"`
	DiscoveryFailed bool            `json:"discoveryFailed,omitempty"`
	Tools           []connTool      `json:"tools"`
	Filled          []string        `json:"filled"`          // the inputs given a value
	Grant           string          `json:"grant,omitempty"` // how it signs in, where it does
	SignedIn        bool            `json:"signedIn"`
	SigningIn       bool            `json:"signingIn,omitempty"`
	SignInError     string          `json:"signInError,omitempty"`
	Meta            json.RawMessage `json:"meta,omitempty"`
	From            string          `json:"from,omitempty"`
	Apps            []string        `json:"apps,omitempty"` // the person's view: the other apps that may use it
}

// view is a connection as its owner sees it: the app, or the person for their
// own, who gave its address. Anyone else sees it shortened (seenByOthers).
func (r *registry) view(c *connection, tools map[string][]*graph.Node) connView {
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
	if c.Enabled && c.Kind == "mcp" && r.srv != nil {
		h, ok := r.srv.Held(c.discovery)
		if !r.g.Revealed(c.prefix()) {
			v.Discovering = ok && !h.Done
			v.DiscoveryFailed = !v.Discovering
		}
	}
	for _, n := range tools[c.client()] {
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
func (r *registry) seenByOthers(c *connection, tools map[string][]*graph.Node) connView {
	v := r.view(c, tools)
	v.URL, v.BaseURL = displayAddress(c.URL), displayAddress(c.BaseURL)
	return v
}

// Return both lists from one snapshot. A borrower sees neither its
// connector owner's notes nor which other apps also have access.
func (r *registry) forApp(app string) (own, shared []connView) {
	r.mu.Lock()
	defer r.mu.Unlock()
	tools := r.g.ClientNodes()
	own, shared = []connView{}, []connView{}
	for _, c := range r.sorted() {
		switch {
		case c.App == app:
			own = append(own, r.view(c, tools))
		case c.Grants[app] != "":
			v := r.seenByOthers(c, tools)
			v.Meta = nil
			shared = append(shared, v)
		}
	}
	return own, shared
}

// All is every connection, as the person sees them: which other apps may
// use each too.
func (r *registry) All() []connView {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := []connView{}
	tools := r.g.ClientNodes()
	for _, c := range r.sorted() {
		v := r.seenByOthers(c, tools)
		v.Apps = append([]string{}, c.Apps...)
		out = append(out, v)
	}
	return out
}

// An empty grant means this app may not borrow the connector.
func (r *registry) grant(client, app string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.conns[client]
	if c == nil || !c.Enabled || app == "" {
		return ""
	}
	return c.Grants[app]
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
	changed := old != nil && next != nil && !slices.Equal(old.Apps, next.Apps)
	switch {
	case old == nil && next != nil:
		next.Grants = nil // new connections have no sharing, regardless of input
	case changed:
		next.setGrants(old.Grants)
	case next != nil:
		next.Grants = old.Grants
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
	} else if changed {
		r.publish(next, old)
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
	if old.Revision != revision {
		return connView{}, errChanged
	}
	if !slices.Equal(old.Apps, expected) {
		visible := slices.DeleteFunc(slices.Clone(old.Apps), func(a string) bool { return !r.active(a) })
		if !slices.Equal(visible, expected) {
			return connView{}, errChanged
		}
	}
	c := *old
	c.Apps = slices.DeleteFunc(slices.Clone(apps), func(a string) bool { return a == owner })
	slices.Sort(c.Apps)
	c.Apps = slices.Compact(c.Apps)
	c.Revision++
	if err := r.commit(c.client(), &c, false); err != nil {
		return connView{}, err
	}
	v := r.seenByOthers(&c, r.g.ClientNodes())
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
	return r.view(c, r.g.ClientNodes()), nil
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
		return r.seenByOthers(&c, r.g.ClientNodes()), nil
	}
	return r.view(&c, r.g.ClientNodes()), nil
}

var errNotFound = fmt.Errorf("no such connection")

// registryRoutes: GET /shell/connections?app=A (its own, and those the person
// lets it use: shared), POST /shell/connections (a
// Connection), POST /shell/connections/{app}/{id}/{action}.
func (s *shell) registryRoutes(mux *http.ServeMux) {
	r := s.registry
	mux.HandleFunc("GET /shell/connections", s.guard(func(w http.ResponseWriter, req *http.Request) {
		if app := req.URL.Query().Get("app"); mine(w, req, app) {
			own, shared := r.forApp(app)
			writeJSON(w, 200, map[string]any{"connections": own, "shared": shared})
		}
	}))
	mux.HandleFunc("POST /shell/connections", s.guard(func(w http.ResponseWriter, req *http.Request) {
		var c connection
		if !readObject(w, req, 8<<20, &c) {
			return
		}
		if !mine(w, req, c.App) || !s.mayWrite(w, req) {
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
		action := req.PathValue("action")
		var values map[string]string
		var meta json.RawMessage
		switch action {
		case "headers", "inputs", "meta":
			var body map[string]json.RawMessage
			if !readObject(w, req, 1<<20, &body) {
				return
			}
			if action == "meta" {
				if body["meta"] == nil {
					writeJSON(w, 400, map[string]any{"error": "missing connection metadata"})
					return
				}
				meta = body["meta"]
				break
			}
			var edits map[string]*string
			if json.Unmarshal(body[action], &edits) != nil || edits == nil {
				writeJSON(w, 400, map[string]any{"error": "missing or invalid connection values"})
				return
			}
			values = make(map[string]string, len(edits))
			for k, v := range edits {
				if v == nil {
					writeJSON(w, 400, map[string]any{"error": "connection values must be strings"})
					return
				}
				values[k] = *v
			}
		}
		if !s.mayWrite(w, req) {
			return
		}
		if action == "signin" {
			u, err := r.SignIn(req.Context(), req.PathValue("app"), req.PathValue("id"))
			connectionReply(w, map[string]string{"url": u}, err)
			return
		}
		v, err := r.Change(req.PathValue("app"), req.PathValue("id"), action, values, meta) //nolint:contextcheck // held calls outlive the HTTP request and have independent timeouts
		connectionReply(w, v, err)
	})))
}

// App and Settings edits use the same statuses for stale and missing connections.
func connectionReply(w http.ResponseWriter, v any, err error) {
	if err == nil {
		writeJSON(w, 200, v)
		return
	}
	writeJSON(w, connectionStatus(err, http.StatusBadRequest), map[string]any{"error": err.Error()})
}

func connectionStatus(err error, fallback int) int {
	switch {
	case errors.Is(err, errChanged):
		return http.StatusConflict
	case errors.Is(err, errNotFound):
		return http.StatusNotFound
	}
	return fallback
}
