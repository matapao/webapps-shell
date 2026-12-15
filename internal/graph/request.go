package graph

// The runtime: what calling a node does. A node opens other nodes, or plans a
// request through its client's kind; a planned request is sent exactly as
// planned. Discovery is a request too: what it finds is held as Discovered
// nodes and becomes part of the graph only when committed.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Outcome is what came back from a request.
type Outcome struct {
	Text string // what the caller reads
	Data any    // structured result, when there is one
}

// Request binds a display copy to an immutable wire payload. Settings and
// credentials are private to the client and never part of the display.
type Request struct {
	Node     string         `json:"node"`
	Title    string         `json:"title,omitempty"`
	Client   string         `json:"client"`
	Kind     string         `json:"kind"`
	Line     string         `json:"line"`
	Payload  map[string]any `json:"payload"`
	Headers  []string       `json:"headers,omitempty"` // header names only; values are never shown
	Discover bool           `json:"discover,omitempty"`
	// Arguments: what the caller gave the node, as it gave them (or as the
	// person approved them instead). Not part of the digest.
	Arguments map[string]any `json:"arguments,omitempty"`
	Effect    string         `json:"effect"` // read | write | destructive write
	Digest    string         `json:"digest"`

	// For people: what this is, in plain words. Not part of the digest.
	Service string   `json:"service"`
	Action  string   `json:"action"` // Look up | Change | Delete or overwrite | Send for processing | Discover tools
	Summary string   `json:"summary,omitempty"`
	Fields  []Field  `json:"fields,omitempty"`
	AskedBy string   `json:"askedBy,omitempty"`
	Chain   []string `json:"chain,omitempty"` // the calls this one is part of, outermost first, ending with this one

	// Where a call made in an app's turn comes from, and whether an answer
	// without a warning goes back to it with no one asked.
	Origin    *Origin `json:"-"`
	AutoInbox bool    `json:"-"`

	Owner   string `json:"owner,omitempty"` // the app providing this tool
	Caller  string `json:"-"`               // authenticated rule and quota scope
	Target  string `json:"-"`               // the precise tool, service and account
	Secret  bool   `json:"-"`
	graph   *Graph
	node    *Node
	client  *Client
	account string
	sharing *string
	wire    map[string]any
	conn    conn
	timeout time.Duration
	spec    json.RawMessage // discovery spec, for reading what was found
}

// Origin is where a call in the gates comes from: an app's turn.
type Origin struct {
	App, Folder, Turn string
	Installation      string // nonempty once an app has been replaced
	CanSend           func() bool
}

// A call chain travels with every request (as _meta for MCP, a header for
// HTTP), so a call that comes back through a processor is recognised: a node
// already in its own chain would loop, and a chain longer than MaxDepth is
// refused. Each entry is "<server instance>/<node>".
const (
	ChainMeta   = "webapps/chain"
	ChainHeader = "Webapps-Shell-Chain"
	MaxDepth    = 8
)

type chainCtx struct{}

func chainFrom(ctx context.Context) []string {
	c, _ := ctx.Value(chainCtx{}).([]string)
	return c
}

var pathParam = regexp.MustCompile(`\{([^}]+)\}`)

func expandEnv(s string) string { return os.Expand(s, os.Getenv) }

// Plan builds the request a call would send, or nil when the call sends
// nothing: opening configured nodes, or a discovery already in the graph.
func (g *Graph) Plan(n *Node, args map[string]any) (*Request, error) {
	g.mu.RLock()
	if g.closed || n == nil || g.nodes[n.Name] != n {
		g.mu.RUnlock()
		return nil, fmt.Errorf("tool changed or no longer available")
	}
	b := n.Behind
	if b == nil || len(b.Opens) > 0 || (len(b.Discover) > 0 && g.revealed[n.Name]) {
		g.mu.RUnlock()
		return nil, nil //nolint:nilnil // no request is the call that sends nothing, and its callers check for it
	}
	c := g.clients[b.Client]
	g.mu.RUnlock()
	if c == nil {
		return nil, fmt.Errorf("%s: nothing reachable behind it", n.Name)
	}
	account := accountOf(c)
	r := &Request{graph: g, node: n, client: c, account: account, Owner: g.AppOf(n), Target: digest([]any{n.Name, n.importer, n, c.Name, account}), Node: n.Name, Title: n.Title, Client: c.Name, Kind: c.Kind, conn: c.conn, timeout: timeoutOf(c),
		Service: c.Service(), Summary: n.Summary()}
	r.Arguments, _ = Redact(args).(map[string]any)
	r.Fields = fieldsOf(n, r.Arguments)
	r.Secret = digest(args) != digest(r.Arguments)
	for k := range c.Headers {
		r.Headers = append(r.Headers, k)
	}
	sort.Strings(r.Headers)
	var p planned
	var err error
	switch {
	case len(b.Discover) > 0:
		p, err = c.conn.PlanDiscover(b.Discover)
		r.Discover, r.spec = true, b.Discover
	case b.Template != "":
		p, err = c.conn.Plan(b.Call, map[string]any{"input": fillTemplate(b.Template, args)})
	default:
		p, err = c.conn.Plan(b.Call, args)
	}
	if err != nil {
		return nil, err
	}
	r.wire = p.Payload
	if wireArgs, ok := r.wire["arguments"]; ok {
		r.wire["arguments"] = copyValue(wireArgs, false)
	}
	r.Payload = maps.Clone(p.Payload)
	r.Line = p.Line
	if h, ok := c.conn.(*httpConn); ok {
		u, _ := p.Payload["url"].(string)
		display := h.display(u)
		if r.Secret {
			display = displayEndpoint(u)
		}
		r.Payload["url"] = display
		r.Line = fmt.Sprint(p.Payload["method"]) + " " + display
		if body, ok := p.Payload["body"].(string); ok {
			var v any
			if json.Unmarshal([]byte(body), &v) == nil && digest(v) != digest(Redact(v)) {
				r.Secret = true
			}
		}
	}
	if _, ok := p.Payload["arguments"]; ok {
		r.Payload["arguments"] = Redact(p.Payload["arguments"])
	}
	if prompt, ok := p.Payload["prompt"].(string); ok {
		r.Payload["prompt"] = Redact(prompt)
	}
	if r.Secret {
		for _, k := range []string{"body", "prompt", "arguments"} {
			if _, ok := p.Payload[k]; ok {
				r.Payload[k] = "[redacted]"
			}
		}
	}
	r.Effect = effectOf(n, p.ReadOnly || r.Discover)
	switch {
	case r.Discover:
		r.Action, r.Summary = "Discover tools", "Ask "+r.Service+" what it offers and make those tools available."
	case b.Template != "":
		r.Action = "Send for processing"
	default:
		r.Action = map[string]string{"read": "Look up", "write": "Change", "destructive write": "Delete or overwrite"}[r.Effect]
	}
	r.Digest = digest([]any{r.Target, r.wire})
	return r, nil
}

func accountOf(c *Client) string {
	// ConfigDigest already includes a literal endpoint. If it is a
	// template, bind the actual destination the client opened too.
	if c.endpoint != "" {
		return digest([]any{c.ConfigDigest(), c.headers, c.endpoint})
	}
	return digest([]any{c.ConfigDigest(), c.headers})
}

// BindCaller ties a standing permission to this install and, for borrowed
// tools, to the grant that lets it use the tool. Sharing changes leave the
// owner's own calls unaffected.
func (r *Request) BindCaller(shared bool) {
	if r.Origin == nil {
		return
	}
	if shared && r.client != nil && r.client.SharingRevision != nil {
		revision := r.client.SharingRevision()
		r.sharing = &revision
	}
	if r.Origin.Installation == "" && r.sharing == nil {
		return
	}
	r.Target = digest([]any{r.Target, r.Origin.Installation, r.sharing})
	r.Digest = digest([]any{r.Target, r.wire})
}

// Hints may increase caution. Only a known read operation can authorize a read.
func effectOf(n *Node, kindReadOnly bool) string {
	if n.Annotations["destructiveHint"] == true {
		return "destructive write"
	}
	if kindReadOnly && n.Annotations["readOnlyHint"] != false {
		return "read"
	}
	return "write"
}

// Current checks the original grant and generation, even when a new definition
// with the very same name now exists.
func (r *Request) Current() bool {
	if r.client == nil || r.account != accountOf(r.client) || !maps.Equal(r.client.headers, r.client.resolvedHeaders()) ||
		r.client.CanSend != nil && !r.client.CanSend() {
		return false
	}
	if r.sharing != nil && *r.sharing != r.client.SharingRevision() {
		return false
	}
	if r.Origin != nil && r.Origin.CanSend != nil && !r.Origin.CanSend() {
		return false
	}
	g := r.graph
	g.mu.RLock()
	defer g.mu.RUnlock()
	return !g.closed && g.nodes[r.Node] == r.node && g.clients[r.Client] == r.client && (!r.Discover || !g.revealed[r.Node])
}

// Send transmits only the plan whose bytes and target were approved.
func (r *Request) Send() (*Outcome, error) { return r.SendContext(context.Background()) }

func (r *Request) SendContext(parent context.Context) (*Outcome, error) {
	if !r.Current() || digest([]any{r.Target, r.wire}) != r.Digest {
		return nil, fmt.Errorf("grant or tool changed, request cancelled")
	}
	ctx, cancel := context.WithTimeout(context.WithValue(parent, chainCtx{}, r.Chain), r.timeout)
	defer cancel()
	stop := context.AfterFunc(r.client.lifetime, cancel) //nolint:contextcheck // withdrawal is a second cancellation source in addition to parent
	defer stop()
	if r.client.lifetime.Err() != nil {
		return nil, fmt.Errorf("the client was withdrawn")
	}
	return r.conn.Send(ctx, r.wire)
}

// Text is the request for a person: plain words first, then the exact
// technical request.
func (r *Request) Text() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s · %s", r.Action, r.Service)
	if r.Summary != "" {
		fmt.Fprintf(&b, "\n%s", r.Summary)
	}
	for _, f := range r.Fields {
		fmt.Fprintf(&b, "\n  %s: %s", f.Label, f.Value)
	}
	fmt.Fprintf(&b, "\n\nTechnical: %s (tool %s)", r.Line, r.Node)
	return b.String()
}

// Found is the result of a discovery, read from what came back. It is
// committed to the graph only when delivered.
func (r *Request) Found(out *Outcome) ([]Discovered, error) {
	found, err := r.conn.Tools(r.spec, out)
	if err != nil {
		return nil, err
	}
	// Freeze disambiguated names, default schemas and complete calls before
	// review. Commit must use these names or refuse a later collision.
	r.graph.mu.RLock()
	defer r.graph.mu.RUnlock()
	next := r.graph.copyIndexes()
	return next.prepare(r.node, found)
}

// Commit installs the complete discovery only if the same parent is active.
// Reject ambiguous results rather than silently replacing another tool.
func (g *Graph) Commit(n *Node, found []Discovered) error {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return fmt.Errorf("the graph is closed")
	}
	next := g.copyIndexes()
	_, err := next.prepare(n, found)
	if err == nil {
		g.publish(next)
	}
	changed := g.changed
	g.mu.Unlock()
	if err == nil && changed != nil {
		changed("tools")
	}
	return err
}

func (g *Graph) prepare(n *Node, found []Discovered) ([]Discovered, error) {
	if n == nil || n.Behind == nil || g.nodes[n.Name] != n || len(n.Behind.Discover) == 0 || g.revealed[n.Name] {
		return nil, fmt.Errorf("discovery source changed")
	}
	prepared := make([]Discovered, 0, len(found))
	for _, d := range found {
		name := Canon(d.Name)
		if name == "" || d.Node == nil || d.Node.Behind == nil {
			return nil, fmt.Errorf("invalid discovered tool")
		}
		if d.Node.Name == "" && (g.lookup(name) != nil || reservedTool(name)) {
			name += "_" + n.Name
		}
		raw, err := json.Marshal(d.Node)
		if err != nil {
			return nil, err
		}
		var child Node
		if err := json.Unmarshal(raw, &child); err != nil {
			return nil, err
		}
		child.Behind.Client = n.Behind.Client
		if _, err := g.add(name, &child, n.Name); err != nil {
			return nil, err
		}
		if err := g.addEdge(n.Name, child.Name); err != nil {
			return nil, err
		}
		prepared = append(prepared, Discovered{Name: child.Name, Node: &child})
	}
	g.revealed[n.Name] = true
	return prepared, nil
}

// Children are the nodes n reveals.
func (g *Graph) Children(n *Node) []*Node {
	g.mu.RLock()
	defer g.mu.RUnlock()
	var names []string
	for m := range g.edges[n.Name] {
		names = append(names, m)
	}
	sort.Strings(names)
	out := make([]*Node, 0, len(names))
	for _, m := range names {
		out = append(out, g.nodes[m])
	}
	return out
}

func fillTemplate(tmpl string, args map[string]any) string {
	out := pathParam.ReplaceAllStringFunc(tmpl, func(m string) string {
		if v, ok := args[m[1:len(m)-1]]; ok {
			return fmt.Sprint(v)
		}
		return m
	})
	return out
}

func joinText(r *mcp.CallToolResult) string {
	var sb strings.Builder
	for _, ct := range r.Content {
		if t, ok := ct.(*mcp.TextContent); ok {
			sb.WriteString(t.Text)
		} else {
			fmt.Fprintf(&sb, "[%T content]", ct)
		}
	}
	return sb.String()
}

// asMap turns any JSON-shaped value into a map.
func asMap(v any) map[string]any {
	if v == nil {
		return nil
	}
	b, _ := json.Marshal(v)
	var m map[string]any
	_ = json.Unmarshal(b, &m)
	return m
}

func clip(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Field is one argument as an approver reads it.
type Field struct {
	Label string `json:"label"`
	Value string `json:"value"`
	Hint  string `json:"hint,omitempty"`
}

// humanize turns "order_id" or "orderId" into "Order id".
func humanize(s string) string {
	s = strings.TrimSpace(strings.Join(Terms(s), " "))
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

func fieldsOf(n *Node, args map[string]any) []Field {
	props, _ := n.InputSchema["properties"].(map[string]any)
	keys := make([]string, 0, len(args))
	for k := range args {
		keys = append(keys, k)
	}
	// schema order is lost in JSON maps; required first, then alphabetical
	req := map[string]bool{}
	if r, ok := n.InputSchema["required"].([]any); ok {
		for _, x := range r {
			req[fmt.Sprint(x)] = true
		}
	}
	sort.Slice(keys, func(i, j int) bool {
		if req[keys[i]] != req[keys[j]] {
			return req[keys[i]]
		}
		return keys[i] < keys[j]
	})
	var out []Field
	for _, k := range keys {
		f := Field{Label: humanize(k)}
		if p, ok := props[k].(map[string]any); ok {
			if t, ok := p["title"].(string); ok && t != "" {
				f.Label = t
			}
			if d, ok := p["description"].(string); ok && d != "" {
				// a short description is a better label than the key
				if _, hasTitle := p["title"]; !hasTitle && len(d) <= 40 && !strings.Contains(strings.TrimSuffix(d, "."), ".") {
					f.Label = strings.TrimSuffix(d, ".")
				} else {
					f.Hint = d
				}
			}
		}
		switch v := args[k].(type) {
		case string:
			f.Value = v
		default:
			raw, _ := json.MarshalIndent(v, "", "  ")
			f.Value = string(raw)
		}
		out = append(out, f)
	}
	return out
}

func firstSentence(s string) string {
	s = strings.TrimSpace(strings.ReplaceAll(s, "\n", " "))
	if i := strings.Index(s, ". "); i > 0 && i < 160 {
		return s[:i+1]
	}
	return clip(s, 160)
}
