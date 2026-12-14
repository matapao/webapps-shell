package gates

// Text returned by the graph_* tools and by calls that reveal tools: short,
// one line per tool, readable without the full schema.

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

type resultPage struct {
	text, owner string
	expires     time.Time
}
type resultStore struct {
	mu   sync.Mutex
	data map[string]resultPage
	ord  []string
}

func (r *resultStore) Put(text, owner string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.data == nil {
		r.data = map[string]resultPage{}
	}
	id := "r-" + randID()
	r.data[id] = resultPage{text, owner, time.Now().Add(heldLifetime)}
	r.ord = append(r.ord, id)
	if len(r.ord) > 200 {
		delete(r.data, r.ord[0])
		r.ord = r.ord[1:]
	}
	return id
}

func (r *resultStore) Get(id, owner string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	t, ok := r.data[id]
	if !ok || t.owner != owner || !time.Now().Before(t.expires) {
		return "", false
	}
	return t.text, true
}

// signature: name(required, optional?)
func signature(n *graph.Node) string {
	props, _ := n.InputSchema["properties"].(map[string]any)
	req := map[string]bool{}
	switch r := n.InputSchema["required"].(type) {
	case []any:
		for _, x := range r {
			req[fmt.Sprint(x)] = true
		}
	case []string:
		for _, x := range r {
			req[x] = true
		}
	}
	keys := make([]string, 0, len(props))
	for k := range props {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if req[keys[i]] != req[keys[j]] {
			return req[keys[i]]
		}
		return keys[i] < keys[j]
	})
	for i, k := range keys {
		if !req[k] {
			keys[i] = k + "?"
		}
	}
	return n.Name + "(" + strings.Join(keys, ", ") + ")"
}

func hints(n *graph.Node) string {
	switch {
	case n.ReadOnly():
		return " [read-only]"
	case n.Annotations["destructiveHint"] == true:
		return " [destructive]"
	}
	return ""
}

func line(n *graph.Node) string {
	d := n.Summary()
	if d == "" {
		d = n.Title
	}
	return fmt.Sprintf("%s — %s%s", signature(n), d, hints(n))
}

func (s *Server) find(terms string, limit int) *mcp.CallToolResult {
	if limit <= 0 {
		limit = 15
	}
	var b strings.Builder
	q := graph.Terms(terms)
	if len(q) == 0 {
		roots := s.g.Roots()
		fmt.Fprintf(&b, "%d entry points of %d tools.\n", len(roots), s.g.Count())
		for _, r := range roots {
			if n := s.g.Node(r); n != nil {
				b.WriteString(line(n) + "\n")
			}
		}
		return TextResult(b.String())
	}
	hits, total := s.g.Find(terms, limit)
	exact := 0
	for _, h := range hits {
		if h.Exact {
			exact++
		}
	}
	fmt.Fprintf(&b, "{%s}: %d names contain every term; showing %d of %d results.\n", strings.Join(q, ", "), exact, len(hits), total)
	shownClose := false
	for _, h := range hits {
		if !h.Exact && !shownClose {
			b.WriteString("closest by name and description:\n")
			shownClose = true
		}
		if n := s.g.Node(h.Name); n != nil {
			b.WriteString(line(n) + "\n")
		}
	}
	if len(hits) == 0 {
		b.WriteString("Nothing matches. Try fewer terms.\n")
	}
	return TextResult(b.String())
}

func (s *Server) describeText(n *graph.Node) string {
	t := s.Tool(n)
	t.Meta = nil
	contract, _ := json.MarshalIndent(t, "", "  ")
	return fmt.Sprintf("%s\n\nTerms: {%s}\n\nContract:\n%s\n", line(n), strings.Join(n.Terms(), ", "), contract)
}

func (s *Server) describe(name string) *mcp.CallToolResult {
	n := s.g.Node(name)
	if n == nil {
		return s.notFound(name)
	}
	return TextResult(s.describeText(n))
}

func (s *Server) notFound(name string) *mcp.CallToolResult {
	hits, _ := s.g.Find(strings.ReplaceAll(name, "_", " "), 5)
	var near []string
	for _, h := range hits {
		near = append(near, h.Name)
	}
	if len(near) == 0 {
		return ErrorResult("No tool %q. Try graph_find.", name)
	}
	return ErrorResult("No tool %q. Closest: %s.", name, strings.Join(near, ", "))
}

func (s *Server) revealed(n *graph.Node, tools []*graph.Node) *mcp.CallToolResult {
	var b strings.Builder
	fmt.Fprintf(&b, "%s made %d tools available:\n", n.Name, len(tools))
	list := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		b.WriteString(line(t) + "\n")
		list = append(list, map[string]any{"name": t.Name, "title": t.Title, "description": t.Description})
	}
	r := TextResult(b.String())
	r.StructuredContent = map[string]any{"tools": list}
	return r
}

// Deliver prepares a result for the caller: long text is cut and the rest
// kept for graph_result. It runs after the inbox, so an approver always sees
// all of what the caller can read. Running it twice changes nothing.
func (s *Server) Deliver(r *mcp.CallToolResult) *mcp.CallToolResult { return s.deliver(r, "shell") }

func (s *Server) deliver(r *mcp.CallToolResult, owner string) *mcp.CallToolResult {
	if r == nil {
		return nil
	}
	out := *r
	out.Content = make([]mcp.Content, len(r.Content))
	for i, c := range r.Content {
		if t, ok := c.(*mcp.TextContent); ok && len(t.Text) > s.maxChars+200 {
			c = &mcp.TextContent{Text: s.cut(t.Text, owner)}
		}
		out.Content[i] = c
	}
	return &out
}

func (s *Server) cut(text, owner string) string {
	if len(text) <= s.maxChars+200 {
		return text
	}
	id := s.results.Put(text, owner)
	more := "continue with graph_result {\"id\": %q, \"offset\": %d}"
	if !s.graphTools {
		more = "result %q continues at offset %d"
	}
	return text[:s.maxChars] + fmt.Sprintf("\n… cut at %d of %d characters; "+more, s.maxChars, len(text), id, s.maxChars)
}

func (s *Server) page(id string, offset int, owner string) *mcp.CallToolResult {
	t, ok := s.results.Get(id, owner)
	if !ok {
		return ErrorResult("No result %q (the latest 200 are kept).", id)
	}
	if offset < 0 || offset >= len(t) {
		return ErrorResult("Offset %d is outside the result (%d characters).", offset, len(t))
	}
	end := offset + s.maxChars
	if end >= len(t) {
		return TextResult(t[offset:] + "\n(end of result)")
	}
	return TextResult(t[offset:end] + fmt.Sprintf("\n… continue: graph_result {\"id\": %q, \"offset\": %d}", id, end))
}
