package graph

// Client kinds. A kind knows how to talk to one sort of thing on the other
// side of a node. Everything else (the graph, the gates, the approvals API,
// search, attachments) only ever sees what a kind returns:
//
//   - a payload: plain JSON that says exactly what will be sent. It is what
//     binds a request to the wire. Approvers see a display copy with private
//     fields removed. Credentials stay with the configured client.
//   - an Outcome: the text and data that came back.
//   - discovered tools: ordinary nodes whose "call" is the kind's own JSON.
//
// Three kinds exist now: http, mcp, and runtime (an agent runtime such as
// Claude Code or Codex, run headless with the input as its prompt). Another
// kind (a queue, a database, a process, a CLI) is one more type implementing
// clientKind and conn, registered in kinds; nothing else changes.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/agentruntimes"
	"github.com/matapao/webapps-shell/internal/jsonutil"
)

type clientKind interface {
	// Open prepares a client from its JSON in the graph file.
	Open(c *Client) (conn, error)
}

type conn interface {
	// Plan turns a node's call (the kind's JSON) and arguments into the
	// payload to send. planned.ReadOnly says whether the call only reads, when
	// the kind can tell (an HTTP GET); annotations may only increase caution.
	Plan(call json.RawMessage, args map[string]any) (p planned, err error)
	// PlanDiscover does the same for finding tools.
	PlanDiscover(spec json.RawMessage) (planned, error)
	// Send transmits a payload, exactly.
	Send(ctx context.Context, payload map[string]any) (*Outcome, error)
	// Tools reads the tools a discovery found. Each node's Behind.Call is
	// the kind's JSON for calling it; the runtime fills in the client.
	Tools(spec json.RawMessage, out *Outcome) ([]Discovered, error)
	close()
}

type planned struct {
	Payload  map[string]any
	Line     string // one line for people: "GET https://…", "MCP tools/call lookup at …"
	ReadOnly bool
	rename   map[string]string // service field names also determine which arguments are private
}

// Discovered is a tool a discovery found, under its source's name for it.
type Discovered struct {
	Name string
	Node *Node
}

var kinds = map[string]clientKind{"http": httpKind{}, "mcp": mcpKind{}, "runtime": runtimeKind{}}

func kindNames() []string { return slices.Sorted(maps.Keys(kinds)) }

func timeoutOf(c *Client) time.Duration {
	if c.TimeoutSec > 0 {
		return time.Duration(c.TimeoutSec) * time.Second
	}
	return 60 * time.Second
}

// ------------------------------------------------------------------ http ---

type httpKind struct{}

const maxServiceResponse = 16 << 20

type httpConn struct {
	c    *Client
	base string
	hc   *http.Client
}

type httpConfig struct {
	BaseURL string `json:"base_url"`
}

func (httpKind) Open(c *Client) (conn, error) {
	var cfg httpConfig
	if err := json.Unmarshal(c.raw, &cfg); err != nil {
		return nil, err
	}
	if cfg.BaseURL == "" {
		return nil, fmt.Errorf("http clients need base_url")
	}
	base := c.openEndpoint(cfg.BaseURL)
	if err := ValidateAddress(base); err != nil {
		return nil, err
	}
	return newHTTPConn(c, base), nil
}

func newHTTPConn(c *Client, base string) *httpConn {
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment, IdleConnTimeout: 90 * time.Second}
	return &httpConn{c: c, base: base, hc: &http.Client{Timeout: timeoutOf(c), Transport: tr, CheckRedirect: refuseRedirect}}
}

func (h *httpConn) close() { h.hc.CloseIdleConnections() }

// httpCall is the JSON of an http node's call.
type httpCall struct {
	Method string   `json:"method"`
	Path   string   `json:"path"`            // "/orders/{id}"; {x} filled from arguments
	Query  []string `json:"query,omitempty"` // arguments sent as query parameters; the rest go in the body
	// OpenAPI operations retain the body shape and required fields. A
	// property called "body" must not be mistaken for a whole JSON body.
	Body           string   `json:"body,omitempty"` // fields | value | none
	Required       []string `json:"required,omitempty"`
	BodyRequired   bool     `json:"bodyRequired,omitempty"`
	RequiredIfBody []string `json:"requiredIfBody,omitempty"`
	// Rename: the API's own name for an argument, where it differs.
	Rename map[string]string `json:"rename,omitempty"`
}

func (c httpCall) readOnly() bool {
	return strings.EqualFold(c.Method, "GET") || strings.EqualFold(c.Method, "HEAD")
}

func refuseRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func (h *httpConn) abs(path string) (string, error) {
	address := path
	if !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://") {
		if path != "" && !strings.HasPrefix(path, "/") && !strings.HasPrefix(path, "?") {
			return "", fmt.Errorf("a service path must begin with /")
		}
		address = strings.TrimRight(h.base, "/") + path
	}
	if !sameOrigin(h.base, address) {
		return "", fmt.Errorf("request must stay on the configured service origin")
	}
	return address, nil
}

func (h *httpConn) display(address string) string {
	base := strings.TrimRight(h.base, "/")
	path, ok := strings.CutPrefix(address, base)
	if !ok || strings.Contains(base, "?") {
		return DisplayEndpoint(address)
	}
	return DisplayEndpoint(base) + privateText.ReplaceAllString(path, "[redacted]")
}

// paramText is an argument as a URL's path or query carries it: a string,
// a number as it was written, or true or false; never a list, an object or
// null in Go's print form.
func paramText(v any) (string, bool) {
	switch v := v.(type) {
	case string:
		return v, true
	case json.Number:
		return v.String(), true
	case bool:
		return strconv.FormatBool(v), true
	case float64:
		return strconv.FormatFloat(v, 'f', -1, 64), true
	case int:
		return strconv.Itoa(v), true
	}
	return "", false
}

func (h *httpConn) Plan(call json.RawMessage, args map[string]any) (planned, error) {
	var c httpCall
	if err := json.Unmarshal(call, &c); err != nil {
		return planned{}, fmt.Errorf("http call: %w", err)
	}
	if c.Method == "" {
		c.Method = "POST"
	}
	c.Method = strings.ToUpper(c.Method)
	for _, field := range c.Required {
		if _, ok := args[field]; !ok {
			return planned{}, fmt.Errorf("missing required argument %s", field)
		}
	}
	rest := map[string]any{}
	maps.Copy(rest, args)
	var missing, bad []string
	path := pathParam.ReplaceAllStringFunc(c.Path, func(m string) string {
		k := m[1 : len(m)-1]
		v, ok := args[k]
		if !ok {
			missing = append(missing, k)
			return m
		}
		delete(rest, k)
		// One segment of the path, never one that leaves it ("." or "..").
		text, ok := paramText(v)
		if !ok || text == "" || text == "." || text == ".." {
			bad = append(bad, k)
			return m
		}
		return url.PathEscape(text)
	})
	if len(missing) > 0 {
		return planned{}, fmt.Errorf("missing argument(s): %s", strings.Join(missing, ", "))
	}
	if len(bad) > 0 {
		return planned{}, fmt.Errorf("invalid path argument(s): %s", strings.Join(bad, ", "))
	}
	named := func(k string) string {
		if n := c.Rename[k]; n != "" {
			return n
		}
		return k
	}
	q := url.Values{}
	for _, k := range c.Query {
		if v, ok := rest[k]; ok {
			if q.Has(named(k)) {
				return planned{}, fmt.Errorf("ambiguous query parameter %s", named(k))
			}
			delete(rest, k)
			// A list is the parameter once for each of its values; null is the parameter not given.
			values, isList := v.([]any)
			if !isList && v != nil {
				values = []any{v}
			}
			for _, each := range values {
				text, ok := paramText(each)
				if !ok {
					return planned{}, fmt.Errorf("invalid query argument %s", k)
				}
				q.Add(named(k), text)
			}
		}
	}
	mapped := make(map[string]any, len(rest))
	for k, v := range rest {
		if _, ok := mapped[named(k)]; ok {
			return planned{}, fmt.Errorf("ambiguous field %s", named(k))
		}
		mapped[named(k)] = v
	}
	rest = mapped
	u, err := h.abs(path)
	if err != nil {
		return planned{}, err
	}
	if len(q) > 0 {
		sep := "?"
		if strings.Contains(u, "?") {
			sep = "&"
		}
		u += sep + q.Encode()
	}
	p := map[string]any{"method": c.Method, "url": u}
	switch {
	case c.BodyRequired && len(rest) == 0:
		return planned{}, fmt.Errorf("a request body is required")
	case c.readOnly() || c.Body == "none":
		if len(rest) != 0 {
			return planned{}, fmt.Errorf("unexpected arguments for a call without a request body")
		}
	case len(rest) != 0 || (c.Method != "DELETE" && c.Body == ""):
		for _, field := range c.RequiredIfBody {
			if _, ok := rest[field]; !ok {
				return planned{}, fmt.Errorf("missing required body field %s", field)
			}
		}
		payload := any(rest)
		if b, ok := rest["body"]; ok && len(rest) == 1 && c.Body != "fields" {
			payload = b
		} else if c.Body == "value" {
			return planned{}, fmt.Errorf("expected a single body argument")
		}
		raw, err := json.Marshal(payload)
		if err != nil {
			return planned{}, fmt.Errorf("invalid request body")
		}
		p["body"] = string(raw)
	}
	return planned{Payload: p, Line: c.Method + " " + u, ReadOnly: c.readOnly(), rename: c.Rename}, nil
}

// An http discovery reads an OpenAPI 3 JSON document: {"openapi": "/openapi.json"}.
func (h *httpConn) PlanDiscover(spec json.RawMessage) (planned, error) {
	var s struct {
		OpenAPI string `json:"openapi"`
	}
	if err := json.Unmarshal(spec, &s); err != nil || s.OpenAPI == "" {
		return planned{}, fmt.Errorf("http discover needs {\"openapi\": URL or path}")
	}
	u, err := h.abs(s.OpenAPI)
	if err != nil {
		return planned{}, err
	}
	return planned{Payload: map[string]any{"method": "GET", "url": u}, Line: "GET " + u, ReadOnly: true}, nil
}

func (h *httpConn) Send(ctx context.Context, p map[string]any) (*Outcome, error) {
	method, _ := p["method"].(string)
	u, _ := p["url"].(string)
	if !sameOrigin(h.base, u) {
		return nil, fmt.Errorf("request must stay on the configured service origin")
	}
	var body io.Reader
	if b, ok := p["body"].(string); ok {
		body = strings.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, fmt.Errorf("invalid service request")
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range h.c.headers {
		req.Header.Set(k, v)
	}
	var authFailed func()
	if h.c.auth != nil {
		signed, failed, err := h.c.auth(ctx)
		if err != nil {
			return nil, err
		}
		authFailed = failed
		for k, v := range signed {
			req.Header.Set(k, v)
		}
	}
	if chain := chainFrom(ctx); len(chain) > 0 {
		req.Header.Set(ChainHeader, strings.Join(chain, ","))
	}
	resp, err := h.hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("service request failed")
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode == http.StatusUnauthorized && authFailed != nil {
		authFailed()
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxServiceResponse+1))
	if err != nil {
		return nil, fmt.Errorf("incomplete service response")
	}
	if len(raw) > maxServiceResponse {
		return nil, fmt.Errorf("service response exceeds 16 MiB")
	}
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	// Keep the bounded wire text. Pretty printing a deeply nested document
	// could expand a small response far beyond the response limit.
	var parsed any
	if jsonutil.Decode(raw, &parsed) != nil {
		parsed = nil
	}
	return &Outcome{Text: string(raw), Data: parsed, TextIsData: parsed != nil}, nil
}

func (h *httpConn) Tools(_ json.RawMessage, out *Outcome) ([]Discovered, error) {
	return fromOpenAPI(out.Text)
}

// ------------------------------------------------------------------- mcp ---

type mcpKind struct{}

// An mcp client is reached over Streamable HTTP ("url"), or over stdio by
// starting a local process ("command"), e.g. ["claude", "mcp", "serve"].
type mcpConn struct {
	c         *Client
	url       string
	command   []string
	active    sync.RWMutex
	closed    bool
	mu        sync.Mutex
	session   *mcp.ClientSession
	transport *http.Transport
}

type mcpConfig struct {
	URL     string   `json:"url"`
	Command []string `json:"command"`
}

func (mcpKind) Open(c *Client) (conn, error) {
	var cfg mcpConfig
	if err := json.Unmarshal(c.raw, &cfg); err != nil {
		return nil, err
	}
	if (cfg.URL == "") == (len(cfg.Command) == 0) {
		return nil, fmt.Errorf("mcp clients need url or command (one of them)")
	}
	if cfg.URL != "" {
		cfg.URL = c.openEndpoint(cfg.URL)
		if err := ValidateAddress(cfg.URL); err != nil {
			return nil, err
		}
	}
	return newMCPConn(c, cfg.URL, cfg.Command), nil
}

func newMCPConn(c *Client, endpoint string, command []string) *mcpConn {
	return &mcpConn{c: c, url: endpoint, command: command, transport: &http.Transport{}}
}

// where names the server for people and for payloads.
func (m *mcpConn) where() string {
	if argv := m.command; len(argv) > 0 {
		return "stdio:" + filepath.Base(argv[0])
	}
	return DisplayEndpoint(m.url)
}

// mcpCall is the JSON of an mcp node's call: {"tool": "lookup"}.
type mcpCall struct {
	Tool string `json:"tool"`
}

// MCPTool is the tool an mcp node's call names on its server, or "".
func (n *Node) MCPTool() string {
	var c mcpCall
	if n.Behind == nil || json.Unmarshal(n.Behind.Call, &c) != nil {
		return ""
	}
	return c.Tool
}

func (m *mcpConn) Plan(call json.RawMessage, args map[string]any) (planned, error) {
	var c mcpCall
	if err := json.Unmarshal(call, &c); err != nil || c.Tool == "" {
		return planned{}, fmt.Errorf("mcp call needs {\"tool\": name}")
	}
	if args == nil {
		args = map[string]any{}
	}
	u := m.where()
	return planned{Payload: map[string]any{"method": "tools/call", "server": u, "tool": c.Tool, "arguments": args},
		Line: "MCP tools/call " + c.Tool + " at " + u}, nil
}

// An mcp discovery lists the server's tools: {}.
func (m *mcpConn) PlanDiscover(json.RawMessage) (planned, error) {
	u := m.where()
	return planned{Payload: map[string]any{"method": "tools/list", "server": u}, Line: "MCP tools/list at " + u, ReadOnly: true}, nil
}

type headerTransport struct {
	origin  string
	headers map[string]string
	base    http.RoundTripper
}

func (t headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if !sameOrigin(t.origin, r.URL.String()) {
		return nil, fmt.Errorf("MCP request left its service origin")
	}
	r = r.Clone(r.Context())
	for k, v := range t.headers {
		r.Header.Set(k, v)
	}
	res, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	// The SDK reads complete JSON and error bodies. An event stream can
	// outlive many calls, so it has no cumulative HTTP body limit.
	media, _, _ := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if media != "text/event-stream" || res.StatusCode >= 300 {
		res.Body = http.MaxBytesReader(nil, res.Body, maxServiceResponse)
	}
	return res, nil
}

func (m *mcpConn) connect(ctx context.Context, u string) (*mcp.ClientSession, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() != nil || m.c.lifetime.Err() != nil {
		return nil, fmt.Errorf("MCP connection cancelled")
	}
	if m.session != nil {
		return m.session, nil
	}
	if m.where() != u {
		return nil, fmt.Errorf("the approved server %q is no longer this client's", u)
	}
	argv := m.command
	var t mcp.Transport = &mcp.StreamableClientTransport{Endpoint: m.url,
		HTTPClient: &http.Client{CheckRedirect: refuseRedirect, Transport: headerTransport{origin: m.url, headers: m.c.headers, base: m.transport}}}
	if len(argv) > 0 {
		// The process lives as long as the session; it is not tied to one call.
		// Only the operator's graph can select a stdio program and arguments.
		// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
		cmd := exec.CommandContext(m.c.lifetime, argv[0], argv[1:]...) //nolint:gosec,contextcheck // operator-configured server lives until the client is retired
		agentruntimes.NoConsole(cmd)
		cmd.Env = append(os.Environ(), envOf(m.c.headers)...)
		t = &mcp.CommandTransport{Command: cmd}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "webapps", Version: Version}, nil)
	s, err := client.Connect(ctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("cannot connect to %s", u)
	}
	m.session = s
	return s, nil
}

// Let the SDK finish cancelling active calls before it sends the session's
// DELETE. Some peers wait for all calls to return before replying to DELETE.
func (m *mcpConn) close() {
	m.active.Lock()
	defer m.active.Unlock()
	m.closed = true
	m.reset(nil)
}

// Only reset the failed session. A concurrent call may have reconnected.
// Passing nil closes the whole withdrawn client.
func (m *mcpConn) reset(failed *mcp.ClientSession) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if failed == nil || m.session == failed {
		if m.session != nil {
			_ = m.session.Close()
			m.session = nil
		}
		m.transport.CloseIdleConnections()
	}
}

func (m *mcpConn) Send(ctx context.Context, p map[string]any) (*Outcome, error) {
	m.active.RLock()
	defer m.active.RUnlock()
	if m.closed {
		return nil, fmt.Errorf("MCP connection withdrawn")
	}
	u, _ := p["server"].(string)
	s, err := m.connect(ctx, u)
	if err != nil {
		return nil, err
	}
	switch p["method"] {
	case "tools/list":
		out, err := discoverMCP(func(cursor string) (*mcp.ListToolsResult, error) {
			return s.ListTools(ctx, &mcp.ListToolsParams{Cursor: cursor})
		})
		if err != nil && ctx.Err() == nil {
			m.reset(s) // discard the rejected pages in this session's tools cache
		}
		return out, err
	case "tools/call":
		tool, _ := p["tool"].(string)
		params := &mcp.CallToolParams{Name: tool, Arguments: p["arguments"]}
		if chain := chainFrom(ctx); len(chain) > 0 {
			params.Meta = mcp.Meta{ChainMeta: chain}
		}
		r, err := s.CallTool(ctx, params)
		if err != nil {
			// Cancelling this call must not close other calls' shared session.
			if ctx.Err() == nil {
				m.reset(s)
			}
			return nil, fmt.Errorf("MCP call failed")
		}
		text := joinText(r)
		if r.IsError {
			return nil, fmt.Errorf("%s", Redact(text))
		}
		return &Outcome{Text: text, Data: r.StructuredContent}, nil
	}
	return nil, fmt.Errorf("mcp: unknown method %v", p["method"])
}

// Bound the whole listing, even when a server returns empty pages or
// repeats a cursor. Never install a partial list as the new set of tools.
func discoverMCP(list func(string) (*mcp.ListToolsResult, error)) (*Outcome, error) {
	const maxPages = 1024
	seen := make(map[string]bool)
	var tools []*mcp.Tool
	remaining := maxServiceResponse
	for cursor := ""; ; {
		if seen[cursor] || len(seen) >= maxPages {
			return nil, fmt.Errorf("MCP tool listing did not end")
		}
		seen[cursor] = true
		page, err := list(cursor)
		if err != nil || page == nil {
			return nil, fmt.Errorf("MCP discovery failed")
		}
		// The SDK retains the complete page, including metadata and its cursor.
		raw, err := json.Marshal(page)
		if err != nil || len(raw) > remaining {
			return nil, fmt.Errorf("MCP tool listing too large or invalid")
		}
		remaining -= len(raw)
		tools = append(tools, page.Tools...)
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
	}
	data := map[string]any{"tools": tools}
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > maxServiceResponse {
		return nil, fmt.Errorf("MCP tool listing too large or invalid")
	}
	return &Outcome{Text: string(raw), Data: data, TextIsData: true}, nil
}

func (m *mcpConn) Tools(_ json.RawMessage, out *Outcome) ([]Discovered, error) {
	data, _ := out.Data.(map[string]any)
	list, _ := data["tools"].([]*mcp.Tool)
	found := make([]Discovered, 0, len(list))
	for _, t := range list {
		if t == nil || t.Name == "" {
			continue
		}
		ann := map[string]any{}
		if a := t.Annotations; a != nil {
			ann["readOnlyHint"], ann["idempotentHint"] = a.ReadOnlyHint, a.IdempotentHint
			if a.DestructiveHint != nil {
				ann["destructiveHint"] = *a.DestructiveHint
			}
			if a.OpenWorldHint != nil {
				ann["openWorldHint"] = *a.OpenWorldHint
			}
		}
		in, _ := t.InputSchema.(map[string]any)
		outS, _ := t.OutputSchema.(map[string]any)
		call, _ := json.Marshal(mcpCall{Tool: t.Name})
		found = append(found, Discovered{Name: t.Name, Node: &Node{Title: t.Title, Description: t.Description, InputSchema: in, OutputSchema: outS,
			Annotations: ann, Behind: &Behind{Call: call}}})
	}
	return found, nil
}

// envOf turns the resolved client headers into environment entries.
func envOf(h map[string]string) []string {
	var out []string
	for k, v := range h {
		out = append(out, k+"="+v)
	}
	return out
}

// --------------------------------------------------------------- runtime ---

// A runtime client is an agent runtime (internal/agentruntimes) run headless: the
// input is its prompt, and its final answer comes back.

type runtimeKind struct{}

type runtimeConn struct {
	c   *Client
	rt  agentruntimes.Runtime
	key string
	cwd string
}

func (runtimeKind) Open(c *Client) (conn, error) {
	var cfg struct {
		Runtime string `json:"runtime"`
		Cwd     string `json:"cwd"` // the folder it works in
	}
	if err := json.Unmarshal(c.raw, &cfg); err != nil {
		return nil, err
	}
	rt, ok := agentruntimes.Lookup(cfg.Runtime)
	if !ok {
		return nil, fmt.Errorf("runtime must be claude or codex, not %q", cfg.Runtime)
	}
	if cfg.Cwd == "" {
		cfg.Cwd = os.TempDir()
	}
	return &runtimeConn{c: c, rt: rt, key: cfg.Runtime, cwd: cfg.Cwd}, nil
}

// Plan: the prompt is the "input" argument (what a template builds), or the
// arguments as JSON. The program is looked up now, so the approver sees the
// exact program, arguments, folder and prompt that will run.
func (r *runtimeConn) Plan(_ json.RawMessage, args map[string]any) (planned, error) {
	prog, err := r.rt.Locate()
	if err != nil {
		return planned{}, err
	}
	prompt, ok := args["input"].(string)
	if !ok {
		raw, _ := json.Marshal(args)
		prompt = string(raw)
	}
	argv := append([]string{}, r.rt.Headless...)
	return planned{Payload: map[string]any{"runtime": r.key, "program": prog, "args": argv, "cwd": r.cwd, "prompt": prompt},
		Line: fmt.Sprintf("%s: run %s %s (in %s)", r.rt.Name, filepath.Base(prog), strings.Join(argv, " "), r.cwd)}, nil
}

func (r *runtimeConn) PlanDiscover(json.RawMessage) (planned, error) {
	return planned{}, fmt.Errorf("a runtime has nothing to discover; give the node a call")
}

func (r *runtimeConn) Tools(json.RawMessage, *Outcome) ([]Discovered, error) { return nil, nil }

func (r *runtimeConn) close() {} // each call owns its process

func (r *runtimeConn) Send(ctx context.Context, p map[string]any) (*Outcome, error) {
	prog, _ := p["program"].(string)
	cwd, _ := p["cwd"].(string)
	prompt, _ := p["prompt"].(string)
	argv, _ := p["args"].([]string)
	cmd, err := agentruntimes.Command(ctx, cwd, prog, argv...)
	if err != nil {
		return nil, err
	}
	cmd.Stdin = strings.NewReader(prompt)
	cmd.Env = append(os.Environ(), envOf(r.c.headers)...)
	if chain := chainFrom(ctx); len(chain) > 0 {
		cmd.Env = append(cmd.Env, "WEBAPPS_SHELL_CHAIN="+strings.Join(chain, ","))
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := agentruntimes.Ended(cmd, cmd.Run()); err != nil {
		if ctx.Err() != nil {
			return nil, fmt.Errorf("%s gave no answer in time", r.rt.Name)
		}
		return nil, fmt.Errorf("%s failed to complete the request", r.rt.Name)
	}
	return &Outcome{Text: strings.TrimSpace(out.String())}, nil
}
