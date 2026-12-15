// Package graph is the shell's graph of tools: nodes with names that are
// sets of terms, the clients behind them (HTTP APIs, MCP servers, agent
// runtimes), the requests a call would send, and search over them.
package graph

// The graph has one kind of thing: a node. A node is an MCP tool — a name, a
// description, an input schema, an output schema and annotations — and
// nothing else is visible from outside. Calling it activates whatever is
// behind it (private configuration): a REST call, an upstream MCP tool, a
// process given templated input, or revealing other nodes. The caller sees
// only the result: data, or more tools.
//
// A node's name is a set of terms written like a path with "_" separators:
// "shop_orders_get" = {shop, orders, get}. The name is identity and meaning
// for whoever reads it or searches for it. It says nothing about structure:
// a node may reveal nodes with entirely different names.
//
// Structure is only the "reveals" edges. They are kept acyclic: an edge that
// would close a cycle is refused, at load time for configured edges and at
// call time for edges an import creates. The graph can keep growing as
// imports run, without bound, while each step adds a finite set of nodes.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Version is the program's version, as its MCP clients and servers give it.
const Version = "3.0.0"

// Client is whatever is on the other side of a node. Its kind (http, mcp,
// and more later) decides how requests are built and sent; the fields below
// are common to every kind, and the rest of the client's JSON belongs to the
// kind (base_url for http, url for mcp, ...).
type Client struct {
	Name            string `json:"-"`
	Revision        string `json:"-"` // credential/configuration generation
	group           string
	CanSend         func() bool       `json:"-"` // current service owner is still allowed to use this definition
	SharingRevision func() string     `json:"-"` // current generation of access by other apps
	Kind            string            `json:"kind"`
	Title           string            `json:"title,omitempty"`       // how people name this service, e.g. "Customer database"
	Description     string            `json:"description,omitempty"` // shown to approvers
	Headers         map[string]string `json:"headers,omitempty"`     // values may use ${ENV}; never shown, never in a request's payload
	TimeoutSec      int               `json:"timeout_sec,omitempty"`
	// Zone says whether traffic to this client leaves the system: "external"
	// (the default) passes the outbox and inbox; "internal" does not.
	Zone string `json:"zone,omitempty"`

	// Literal: its values are used as given, never with ${ENV} filled in
	// from the shell's own environment (a client an app registered).
	Literal bool `json:"-"`
	// auth gives the headers a signed-in client's calls carry now (a token
	// got, or refreshed, as it is needed); authFailed says the service
	// refused the last one.
	auth       func(context.Context) (map[string]string, error)
	authFailed func()

	raw      json.RawMessage // the whole client object, for the kind
	conn     conn
	endpoint string            // private expansion of an endpoint template, if any
	headers  map[string]string // resolved when the client opens
	lifetime context.Context   // cancelled when this client generation is withdrawn
	retire   context.CancelFunc
}

// RunsHere reports whether the client starts a program on this computer: an
// agent runtime, or an MCP server it runs (command).
func (c *Client) RunsHere() bool {
	if c.Kind == "runtime" {
		return true
	}
	var f struct {
		Command json.RawMessage `json:"command"`
	}
	_ = json.Unmarshal(c.raw, &f)
	return len(f.Command) > 0 && string(f.Command) != "null"
}

// expand is a value of the client's as it is sent.
func (c *Client) expand(s string) string {
	if c.Literal {
		return s
	}
	return expandEnv(s)
}

func (c *Client) openEndpoint(template string) string {
	resolved := c.expand(template)
	if resolved != template {
		c.endpoint = resolved
	}
	return resolved
}

func (c *Client) resolvedHeaders() map[string]string {
	headers := make(map[string]string, len(c.Headers))
	for k, v := range c.Headers {
		headers[k] = c.expand(v)
	}
	return headers
}

// SetAuth signs the client's calls in: auth gives the headers each call
// carries now, and failed is told when the service refuses them.
func (c *Client) SetAuth(auth func(context.Context) (map[string]string, error), failed func()) {
	c.auth, c.authFailed = auth, failed
}

// Service is how people name the client: its title, or its name in words.
func (c *Client) Service() string {
	if c.Title != "" {
		return c.Title
	}
	return humanize(c.Name)
}

// UnmarshalJSON reads a client, keeping its whole JSON for its kind.
func (c *Client) UnmarshalJSON(b []byte) error {
	type plain Client
	var p plain
	if err := json.Unmarshal(b, &p); err != nil {
		return err
	}
	*c = Client(p)
	c.raw = append(json.RawMessage(nil), b...)
	return nil
}

// Behind is private: it is never shown to a caller. A node does one of three
// things: opens other nodes, makes a call through its client, or discovers
// tools through its client.
type Behind struct {
	Client   string          `json:"client,omitempty"`
	Call     json.RawMessage `json:"call,omitempty"`     // the kind's own description of the call
	Template string          `json:"template,omitempty"` // when set, the call gets {"input": text built from the arguments}
	Discover json.RawMessage `json:"discover,omitempty"` // the kind's own description of where to find tools
	Opens    []string        `json:"opens,omitempty"`
}

// Node is one tool of the graph, and what is behind it.
type Node struct {
	LocalName    string         `json:"-"` // page-facing name when a copy has its own private registration
	Name         string         `json:"-"`
	Title        string         `json:"title,omitempty"`
	Description  string         `json:"description,omitempty"`
	InputSchema  map[string]any `json:"inputSchema,omitempty"`
	OutputSchema map[string]any `json:"outputSchema,omitempty"`
	Annotations  map[string]any `json:"annotations,omitempty"`
	Behind       *Behind        `json:"behind,omitempty"`
	Attach       *Attach        `json:"attach,omitempty"`
	Zone         string         `json:"zone,omitempty"` // overrides the client's zone for this node

	terms    []string
	key      string
	importer string // node whose activation imported this one
}

// Reveals reports whether activating the node can return nodes. It is used
// only to fill in a default output schema; callers still see just the schema.
func (n *Node) reveals() bool {
	b := n.Behind
	return b != nil && (len(b.Discover) > 0 || len(b.Opens) > 0)
}

// ReadOnly reports the conservative effect assigned when registering the node.
func (n *Node) ReadOnly() bool { return n.Annotations["readOnlyHint"] == true }

// Terms are the terms of the node's name, in their order.
func (n *Node) Terms() []string { return n.terms }

// Key is the node's term set, sorted: two names with one key name one node.
func (n *Node) Key() string { return n.key }

// Summary is the first sentence of the node's description.
func (n *Node) Summary() string { return firstSentence(n.Description) }

// External reports whether calling the node sends anything out of the system.
// Revealing configured nodes never does; everything else follows the node's
// zone, then its client's, and is external unless marked internal.
func (g *Graph) External(n *Node) bool {
	b := n.Behind
	if b == nil || len(b.Opens) > 0 {
		return false
	}
	zone := n.Zone
	if zone == "" {
		if c := g.Client(b.Client); c != nil {
			zone = c.Zone
		}
	}
	return zone != "internal"
}

// Attach carries extra MCP primitives with a node. Each is rendered only for
// clients whose protocol revision and declared capabilities support it.
type Attach struct {
	Resources []*AttachedResource `json:"resources,omitempty"` // resources; linked from call results
	Prompt    *AttachedPrompt     `json:"prompt,omitempty"`    // a prompt (a slash command in some hosts)
	Skill     *AttachedSkill      `json:"skill,omitempty"`     // Skills extension: SKILL.md and files
	UI        *AttachedUI         `json:"ui,omitempty"`        // MCP Apps extension: ui:// HTML
	Task      bool                `json:"task,omitempty"`      // Tasks extension: run asynchronously
}

// AttachedResource is a resource a node carries.
type AttachedResource struct {
	URI         string `json:"uri,omitempty"`
	Name        string `json:"name"`
	Title       string `json:"title,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
	Text        string `json:"text,omitempty"`
	File        string `json:"file,omitempty"`
}

// PromptArg is one argument of an attached prompt.
type PromptArg struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

// AttachedPrompt is a prompt a node carries.
type AttachedPrompt struct {
	Name        string      `json:"name,omitempty"`
	Title       string      `json:"title,omitempty"`
	Description string      `json:"description,omitempty"`
	Arguments   []PromptArg `json:"arguments,omitempty"`
	Template    string      `json:"template"` // {arg} filled from arguments
}

// AttachedSkill is a skill a node carries: its SKILL.md and files.
type AttachedSkill struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Body        string            `json:"body"`            // SKILL.md after the frontmatter
	Files       map[string]string `json:"files,omitempty"` // supporting files: relative path -> text
}

// AttachedUI is an MCP Apps view a node carries.
type AttachedUI struct {
	Title string `json:"title,omitempty"`
	HTML  string `json:"html,omitempty"`
	File  string `json:"file,omitempty"`
}

// Rule decides matching items in the outbox or inbox without asking. Deny
// rules win over allow rules. An allow rule never delivers inbox content that
// carries a warning.
type Rule struct {
	ID       string    `json:"id"`
	Caller   string    `json:"caller,omitempty"`
	Manual   bool      `json:"manual,omitempty"` // permission explicitly supplied by the person through /rules
	Target   string    `json:"target,omitempty"`
	Box      string    `json:"box"`              // outbox | inbox
	Node     string    `json:"node,omitempty"`   // a node name, or "*" / empty for any
	Client   string    `json:"client,omitempty"` // only requests to this client
	Effect   string    `json:"effect,omitempty"` // read | write | destructive write | "" (any)
	Digest   string    `json:"digest,omitempty"` // only this exact request
	Answer   string    `json:"answer,omitempty"` // inbox: only this exact answer (asked again when it changes)
	Decision string    `json:"decision"`         // allow | deny
	Note     string    `json:"note,omitempty"`
	By       string    `json:"by,omitempty"`
	Created  time.Time `json:"created,omitzero"`
	Uses     int       `json:"uses"`
	Fixed    bool      `json:"fixed,omitempty"`   // from the graph file
	Service  string    `json:"service,omitempty"` // for people
	Summary  string    `json:"summary,omitempty"`
}

// File is a graph as its JSON file describes it.
type File struct {
	Name         string             `json:"name"`
	Instructions string             `json:"instructions,omitempty"`
	Clients      map[string]*Client `json:"clients"`
	Nodes        map[string]*Node   `json:"nodes"`
	Rules        []Rule             `json:"rules,omitempty"` // standing approval rules, part of the configuration
}

// Graph is the nodes and clients the shell serves, and the edges by which
// nodes reveal others.
type Graph struct {
	mu       sync.RWMutex
	name     string
	extra    string
	clients  map[string]*Client
	nodes    map[string]*Node // by name
	keys     map[string]string
	exports  map[string]string          // resource URIs and prompt names -> owning node
	edges    map[string]map[string]bool // reveals: from -> to
	changed  func(kind string)          // called after nodes are added or removed
	closed   bool
	revealed map[string]bool // nodes whose discovery has been delivered
	rules    []Rule
	idx      *searchIndex // rebuilt when stale
	imu      sync.Mutex
	stale    atomic.Bool
}

var termRe = regexp.MustCompile(`[a-z0-9]+`)

// Terms reads a name as a set: "/Shop/orders get" -> [shop orders get].
// Order is kept for display; duplicates are dropped.
func Terms(s string) []string {
	seen := map[string]bool{}
	var out []string
	for _, t := range termRe.FindAllString(strings.ToLower(camelRe.ReplaceAllString(s, "${1}_${2}")), -1) {
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

var camelRe = regexp.MustCompile(`([a-z0-9])([A-Z])`)

func setKey(terms []string) string {
	c := append([]string(nil), terms...)
	sort.Strings(c)
	return strings.Join(c, "_")
}

// Load reads a graph from its file at path, or from raw when path is "".
func Load(path string, raw []byte) (*Graph, error) {
	if path != "" {
		b, err := os.ReadFile(path) //nolint:gosec // the graph file the shell's owner named
		if err != nil {
			return nil, err
		}
		raw = b
	}
	var f File
	if err := json.Unmarshal(raw, &f); err != nil {
		return nil, fmt.Errorf("graph: %w", err)
	}
	g := &Graph{name: f.Name, extra: f.Instructions, clients: map[string]*Client{}, nodes: map[string]*Node{},
		keys: map[string]string{}, exports: map[string]string{}, edges: map[string]map[string]bool{}, revealed: map[string]bool{}, rules: f.Rules}
	for name, c := range f.Clients {
		if c == nil {
			return nil, fmt.Errorf("missing client %q", name)
		}
		if strings.Contains(name, ".") {
			return nil, fmt.Errorf("client %s: a dot names an app's client (<app>.<name>)", name)
		}
		c.Name = name
		if err := g.PutClient(c); err != nil {
			return nil, err
		}
	}
	names := make([]string, 0, len(f.Nodes))
	for n := range f.Nodes {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		if _, err := g.add(n, f.Nodes[n], ""); err != nil {
			return nil, err
		}
	}
	for _, name := range g.sortedNames() {
		if err := g.check(g.nodes[name]); err != nil {
			return nil, err
		}
	}
	return g, nil
}

// add registers a node under the canonical spelling of its name.
func (g *Graph) add(raw string, n *Node, importer string) (*Node, error) {
	if n == nil {
		return nil, fmt.Errorf("missing node %q", raw)
	}
	if err := validateAttachments(n.Attach, importer == ""); err != nil {
		return nil, err
	}
	terms := Terms(raw)
	if len(terms) == 0 {
		return nil, fmt.Errorf("node %q: name has no terms", raw)
	}
	name := strings.Join(terms, "_")
	if len(name) > 56 {
		return nil, fmt.Errorf("node %q: name longer than 56 characters (keep %s_<name> under the 64-character tool-name limit)", raw, "mcp__server__")
	}
	key := setKey(terms)
	if importer != "" && (reservedTool(name) || reservedTool(n.LocalName)) {
		return nil, fmt.Errorf("reserved tool name %q", name)
	}
	if other, dup := g.keys[key]; dup {
		return nil, fmt.Errorf("node %q: same term set as %q", raw, other)
	}
	n.Name, n.terms, n.key, n.importer = name, terms, key, importer
	if n.InputSchema == nil {
		n.InputSchema = map[string]any{"type": "object", "properties": map[string]any{}}
	}
	// Schemas from other servers are not always tidy, and strict clients
	// (Claude Code validates tools/list) reject the whole list for one flaw.
	n.InputSchema["type"] = "object"
	for _, s := range []map[string]any{n.InputSchema, n.OutputSchema} {
		if r, ok := s["required"]; ok {
			if _, isList := r.([]any); !isList {
				if l, isStrings := r.([]string); !isStrings || len(l) == 0 {
					delete(s, "required")
				}
			}
		}
	}
	if n.Annotations == nil {
		n.Annotations = map[string]any{}
	}
	knownRead := n.Behind == nil || n.reveals()
	if !knownRead {
		if c := g.clients[n.Behind.Client]; c != nil && c.Kind == "http" {
			var call httpCall
			knownRead = json.Unmarshal(n.Behind.Call, &call) == nil && call.readOnly()
		}
	}
	if knownRead || n.Annotations["readOnlyHint"] != nil {
		n.Annotations["readOnlyHint"] = effectOf(n, knownRead) == "read"
	}
	if n.reveals() && n.OutputSchema == nil {
		n.OutputSchema = revealSchema
	}
	if n.Title == "" {
		n.Title = strings.Join(terms, " ")
	}
	if err := ValidateTool(&mcp.Tool{Name: name, InputSchema: n.InputSchema, OutputSchema: n.OutputSchema}); err != nil {
		return nil, err
	}
	for _, export := range n.exports() {
		if owner := g.exports[export]; owner != "" {
			return nil, fmt.Errorf("node %q: %s already belongs to %q", name, export, owner)
		}
		g.exports[export] = name
	}
	g.nodes[name] = n
	g.keys[key] = name
	g.stale.Store(true)
	return n, nil
}

var revealSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"tools": map[string]any{"type": "array", "description": "Tools this call made available (MCP Tool definitions)",
			"items": map[string]any{"type": "object"}},
	},
	"required": []string{"tools"},
}

func (g *Graph) check(n *Node) error {
	b := n.Behind
	if b == nil {
		return nil
	}
	if b.Client != "" && g.clients[b.Client] == nil {
		return fmt.Errorf("node %s: client %s not found", n.Name, b.Client)
	}
	if (len(b.Call) > 0 || len(b.Discover) > 0) && b.Client == "" {
		return fmt.Errorf("node %s: a call or a discovery needs a client", n.Name)
	}
	for _, o := range b.Opens {
		m := g.lookup(o)
		if m == nil {
			return fmt.Errorf("node %s opens %s: no such node", n.Name, o)
		}
		if err := g.addEdge(n.Name, m.Name); err != nil {
			return err
		}
	}
	return nil
}

// addEdge records that from reveals to, refusing any edge that would close a
// cycle (to already reaches from). Caller holds the write lock or is loading.
func (g *Graph) addEdge(from, to string) error {
	if from == to || g.reaches(to, from) {
		return fmt.Errorf("%s -> %s would make a cycle; the graph must stay acyclic", from, to)
	}
	if g.edges[from] == nil {
		g.edges[from] = map[string]bool{}
	}
	g.edges[from][to] = true
	return nil
}

func (g *Graph) reaches(from, to string) bool {
	seen := map[string]bool{}
	stack := []string{from}
	for len(stack) > 0 {
		x := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if x == to {
			return true
		}
		if seen[x] {
			continue
		}
		seen[x] = true
		for y := range g.edges[x] {
			stack = append(stack, y)
		}
	}
	return false
}

func (g *Graph) sortedNames() []string {
	out := make([]string, 0, len(g.nodes))
	for n := range g.nodes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

func (g *Graph) lookup(name string) *Node {
	if n := g.nodes[name]; n != nil {
		return n
	}
	if k, ok := g.keys[setKey(Terms(name))]; ok {
		return g.nodes[k]
	}
	return nil
}

// Node finds a node by name; any spelling of the same term set works
// ("orders_shop_get", "/shop/orders/get").
func (g *Graph) Node(name string) *Node {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.lookup(name)
}

// AppOf names the app a node is of: one an app's graph added
// ("app:<id>"), one of an app's clients ("<app>.<name>"), or one found by
// such a node; "" for the shell's own.
func (g *Graph) AppOf(n *Node) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for i := 0; n != nil && i < 64; i++ {
		if b := n.Behind; b != nil {
			if app, _, ok := strings.Cut(b.Client, "."); ok {
				return app
			}
		}
		if app, ok := strings.CutPrefix(n.importer, "app:"); ok {
			return app
		}
		if app, _, ok := strings.Cut(n.importer, "."); ok {
			return app
		}
		n = g.lookup(n.importer)
	}
	return ""
}

// ClientOf names the app's client a node is of, as AppOf finds its app: its
// own ("<app>.<name>"), or that of the node that found it; "" for none.
func (g *Graph) ClientOf(n *Node) string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	for i := 0; n != nil && i < 64; i++ {
		if b := n.Behind; b != nil && strings.Contains(b.Client, ".") {
			return b.Client
		}
		if strings.HasPrefix(n.importer, "app:") {
			return ""
		}
		if strings.Contains(n.importer, ".") {
			return n.importer
		}
		n = g.lookup(n.importer)
	}
	return ""
}

// Client is the client of that name, or nil.
func (g *Graph) Client(name string) *Client {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.clients[name]
}

// Names are the names of every node, sorted.
func (g *Graph) Names() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	out := make([]string, 0, len(g.nodes))
	for n := range g.nodes {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Roots are the entry points: nodes no other node reveals.
func (g *Graph) Roots() []string {
	g.mu.RLock()
	defer g.mu.RUnlock()
	in := map[string]bool{}
	for _, tos := range g.edges {
		for t := range tos {
			in[t] = true
		}
	}
	var out []string
	for name := range g.nodes {
		if !in[name] {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// Count is the number of nodes.
func (g *Graph) Count() int {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return len(g.nodes)
}

// Revealed reports whether the discovery of the node of that name has been
// delivered.
func (g *Graph) Revealed(name string) bool {
	g.mu.RLock()
	defer g.mu.RUnlock()
	return g.revealed[name]
}

// Name is the graph's name, as its file gives it.
func (g *Graph) Name() string { return g.name }

// Instructions are what the graph's file adds to the server's instructions.
func (g *Graph) Instructions() string { return g.extra }

// Rules are the standing rules of the graph's file.
func (g *Graph) Rules() []Rule { return g.rules }

// OnChange sets what is told after nodes are added or removed.
func (g *Graph) OnChange(fn func(kind string)) {
	g.mu.Lock()
	g.changed = fn
	g.mu.Unlock()
}

// ClientNodes are the nodes that call the client of that name (not those that
// discover its tools), by name.
func (g *Graph) ClientNodes(client string) []*Node {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var out []*Node
	for _, name := range g.sortedNames() {
		n := g.nodes[name]
		if n.Behind == nil || n.Behind.Client != client || len(n.Behind.Discover) > 0 {
			continue
		}
		out = append(out, n)
	}
	return out
}

// ------------------------------------------------- the graph, changed ---

// PutClient opens a client and puts it in the graph, in place of one of the
// same name.
func (g *Graph) PutClient(c *Client) error {
	if c == nil {
		return fmt.Errorf("missing client")
	}
	k := kinds[c.Kind]
	if k == nil {
		return fmt.Errorf("client %s: unknown kind %q (known: %s)", c.Name, c.Kind, strings.Join(kindNames(), ", "))
	}
	// Header names are case-insensitive on the wire. Reject ambiguous
	// credentials instead of choosing one according to map iteration order.
	if !c.RunsHere() {
		seen := map[string]bool{}
		for name := range c.Headers {
			key := strings.ToLower(name)
			if seen[key] {
				return fmt.Errorf("client %s: duplicate header name", c.Name)
			}
			seen[key] = true
		}
	}
	// Keep the old generation immutable even if its configuration is reused.
	next := *c
	next.Headers = maps.Clone(c.Headers)
	next.headers, next.endpoint = next.resolvedHeaders(), ""
	opened, err := k.Open(&next)
	if err != nil {
		return fmt.Errorf("client %s: %w", c.Name, err)
	}
	g.mu.Lock()
	old := g.clients[c.Name]
	if g.closed || (old != nil && old.Kind != c.Kind) {
		g.mu.Unlock()
		return fmt.Errorf("client %s: replace the graph and its tools together", c.Name)
	}
	next.conn = opened
	next.lifetime, next.retire = context.WithCancel(context.Background())
	if old != nil {
		next.group = old.group
		old.retire()
	}
	g.clients[c.Name] = &next
	g.mu.Unlock()
	if old != nil {
		old.close()
	}
	return nil
}

// Close stops new calls, cancels existing calls and closes upstream sessions.
// Never wait on the network while holding the graph lock.
func (g *Graph) Close() {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	var retired []*Client
	for _, c := range g.clients {
		c.retire()
		retired = append(retired, c)
	}
	g.mu.Unlock()
	for _, c := range retired {
		c.close()
	}
}

func (c *Client) close() {
	switch conn := c.conn.(type) {
	case *httpConn:
		conn.hc.CloseIdleConnections()
	case *mcpConn:
		conn.reset(nil)
	}
}

// Canon is a name as the graph spells it: its terms joined by "_".
func Canon(name string) string { return strings.Join(Terms(name), "_") }

// PutNode adds a node while the graph is served; importer marks it as
// another's (a connection's), so that it goes with it. A name another
// importer holds is theirs: names are identities, never taken over.
func (g *Graph) PutNode(raw string, n *Node, importer string) (*Node, error) {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return nil, fmt.Errorf("the graph is closed")
	}
	if old := g.lookup(raw); old != nil && old.importer != importer {
		g.mu.Unlock()
		return nil, fmt.Errorf("node %q is another's: give it another name", raw)
	}
	next := g.copyIndexes()
	m, err := next.add(raw, n, importer)
	if err == nil {
		err = next.check(m)
	}
	if err == nil {
		g.publish(next)
	}
	changed := g.changed
	g.mu.Unlock()
	if err == nil && changed != nil {
		changed("tools")
	}
	return m, err
}

// RemoveClient takes a client out of the graph with every node behind it.
func (g *Graph) RemoveClient(name string) {
	g.mu.Lock()
	old, had := g.clients[name]
	if old != nil {
		old.retire()
	}
	delete(g.clients, name)
	for key, n := range g.nodes {
		if (n.Behind != nil && n.Behind.Client == name) || n.importer == name {
			g.dropNode(key)
			g.stale.Store(true)
			had = true
		}
	}
	changed := g.changed
	g.mu.Unlock()
	if old != nil {
		old.close()
	}
	if had && changed != nil {
		changed("tools")
	}
}
