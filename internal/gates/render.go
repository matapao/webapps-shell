package gates

// Text returned by the graph_* tools and by calls that reveal tools: short,
// one line per tool, readable without the full schema.

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

type resultPage struct {
	text, owner string
	expires     time.Time
}
type resultStore struct {
	mu    sync.Mutex
	data  map[string]resultPage
	ord   []string
	bytes int
}

const (
	maxPages       = 200
	maxResultBytes = 64 << 20
)

func (r *resultStore) Put(text, owner string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(text) > maxResultBytes {
		return ""
	}
	if r.data == nil {
		r.data = map[string]resultPage{}
	}
	now := time.Now()
	for len(r.ord) != 0 {
		first := r.ord[0]
		page := r.data[first]
		if len(r.ord) < maxPages && r.bytes+len(text) <= maxResultBytes && now.Before(page.expires) {
			break
		}
		r.bytes -= len(page.text)
		delete(r.data, first)
		r.ord = r.ord[1:]
	}
	id := "r-" + randID()
	r.data[id] = resultPage{text, owner, now.Add(heldLifetime)}
	r.ord = append(r.ord, id)
	r.bytes += len(text)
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

// DeliverForTurn keeps continuations private to the originating turn, even
// when its agent runs with the shell's own set of connectors.
func (s *Server) DeliverForTurn(r *mcp.CallToolResult, turn string) *mcp.CallToolResult {
	return s.deliver(r, "turn:"+turn)
}

// ForgetTurnResults releases the remaining pages once this turn and all
// its nested agents have stopped. No other caller can retrieve these pages.
func (s *Server) ForgetTurnResults(turn string) {
	r := &s.results
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ord = slices.DeleteFunc(r.ord, func(id string) bool {
		page := r.data[id]
		if page.owner != "turn:"+turn {
			return false
		}
		r.bytes -= len(page.text)
		delete(r.data, id)
		return true
	})
}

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
	if strings.HasPrefix(owner, "turn:") && out.StructuredContent != nil {
		// A discovery also carries full tool definitions. Keep those
		// pageable rather than overflowing the turn's replay buffer.
		if data, err := json.Marshal(out.StructuredContent); err == nil && len(data) > s.maxChars+200 {
			out.Content = append(out.Content, &mcp.TextContent{Text: s.cut(string(data), owner)})
			out.StructuredContent = nil
		}
	}
	return &out
}

func (s *Server) cut(text, owner string) string {
	if len(text) <= s.maxChars+200 {
		return text
	}
	id := s.results.Put(text, owner)
	end := pageSize(text, s.maxChars)
	if id == "" {
		return text[:end] + fmt.Sprintf("\n… the result exceeds the %d MiB paging limit.", maxResultBytes>>20)
	}
	more := "continue with graph_result {\"id\": %q, \"offset\": %d}"
	if !s.graphTools && !strings.HasPrefix(owner, "turn:") {
		more = "result %q continues at offset %d"
	}
	return text[:end] + fmt.Sprintf("\n… cut at %d of %d bytes; "+more, end, len(text), id, end)
}

// Offsets are bytes. Even a very small page must fit one whole character.
func pageSize(text string, limit int) int {
	if len(text) <= limit {
		return len(text)
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	if limit == 0 {
		_, limit = utf8.DecodeRuneInString(text)
	}
	return limit
}

func (s *Server) page(id string, offset int, owner string) *mcp.CallToolResult {
	t, ok := s.results.Get(id, owner)
	if !ok {
		return ErrorResult("No result %q (up to %d recent results are kept).", id, maxPages)
	}
	if offset < 0 || offset >= len(t) || !utf8.RuneStart(t[offset]) {
		return ErrorResult("Offset %d is not a character boundary in the result (%d bytes).", offset, len(t))
	}
	end := offset + pageSize(t[offset:], s.maxChars)
	if end >= len(t) {
		return TextResult(t[offset:] + "\n(end of result)")
	}
	return TextResult(t[offset:end] + fmt.Sprintf("\n… continue: graph_result {\"id\": %q, \"offset\": %d}", id, end))
}
