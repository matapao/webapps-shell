package graph

// The runtime: what calling a node does. A node opens other nodes, or plans a
// request through its client's kind; a planned request is sent exactly as
// planned. Discovery is a request too: what it finds is held as Discovered
// nodes and becomes part of the graph only when committed.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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

// Request is one planned request: what approvers see and approve, and the
// only thing Send reads.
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

	conn    conn
	timeout time.Duration
	spec    json.RawMessage // discovery spec, for reading what was found
}

// Origin is where a call in the gates comes from: an app's turn.
type Origin struct{ App, Folder, Turn string }

// A call chain travels with every request (as _meta for MCP, a header for
// HTTP), so a call that comes back through a processor is recognised: a node
// already in its own chain would loop, and a chain longer than MaxDepth is
// refused. Each entry is "<server instance>/<node>".
const (
	ChainMeta   = "io.webapps-shell/chain"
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
	b := n.Behind
	if b == nil || len(b.Opens) > 0 || (len(b.Discover) > 0 && g.Revealed(n.Name)) {
		return nil, nil //nolint:nilnil // no request is the call that sends nothing, and its callers check for it
	}
	c := g.Client(b.Client)
	if c == nil {
		return nil, fmt.Errorf("%s: nothing reachable behind it", n.Name)
	}
	r := &Request{Node: n.Name, Title: n.Title, Client: c.Name, Kind: c.Kind, conn: c.conn, timeout: timeoutOf(c),
		Service: c.Service(), Summary: n.Summary(), Fields: fieldsOf(n, args)}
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
	r.Payload, r.Line = p.Payload, p.Line
	r.Effect = effectOf(n, p.ReadOnly || r.Discover)
	switch {
	case r.Discover:
		r.Action, r.Summary = "Discover tools", "Ask "+r.Service+" what it offers and make those tools available."
	case b.Template != "":
		r.Action = "Send for processing"
	default:
		r.Action = map[string]string{"read": "Look up", "write": "Change", "destructive write": "Delete or overwrite"}[r.Effect]
	}
	raw, _ := json.Marshal([]any{r.Node, r.Client, r.Kind, r.Payload})
	sum := sha256.Sum256(raw)
	r.Digest = hex.EncodeToString(sum[:])[:16]
	return r, nil
}

// effectOf: annotations decide when the node has them; otherwise what the
// kind says about the call; anything unknown counts as a write.
func effectOf(n *Node, kindReadOnly bool) string {
	if v, ok := n.Annotations["readOnlyHint"].(bool); ok {
		if v {
			return "read"
		}
	} else if kindReadOnly {
		return "read"
	}
	if n.Annotations["destructiveHint"] == true {
		return "destructive write"
	}
	return "write"
}

// Send transmits the request, exactly.
func (r *Request) Send() (*Outcome, error) {
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), chainCtx{}, r.Chain), r.timeout)
	defer cancel()
	return r.conn.Send(ctx, r.Payload)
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
	return r.conn.Tools(r.spec, out)
}

// Commit makes discovered nodes part of the graph, under the names their
// source gives them, replacing what an earlier discovery by n added. An edge
// that would close a cycle is dropped.
func (g *Graph) Commit(n *Node, found []Discovered) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for name, m := range g.nodes {
		if m.importer == n.Name {
			delete(g.nodes, name)
			delete(g.keys, m.key)
			g.stale.Store(true)
		}
	}
	delete(g.edges, n.Name)
	for _, d := range found {
		name := Canon(d.Name)
		if name == "" {
			continue
		}
		if other, taken := g.keys[setKey(Terms(name))]; taken && g.nodes[other].importer != n.Name {
			name = name + "_" + n.Name // names are identities: disambiguate, never replace
		}
		d.Node.Behind.Client = n.Behind.Client
		if _, err := g.add(name, d.Node, n.Name); err != nil {
			continue
		}
		if err := g.addEdge(n.Name, d.Node.Name); err != nil {
			delete(g.nodes, d.Node.Name)
			delete(g.keys, d.Node.key)
		}
	}
	g.revealed[n.Name] = true
	if g.changed != nil {
		go g.changed("tools") // after the lock is released
	}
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
