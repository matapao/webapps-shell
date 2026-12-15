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
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/agentruntimes"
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
}

type planned struct {
	Payload  map[string]any
	Line     string // one line for people: "GET https://…", "MCP tools/call lookup at …"
	ReadOnly bool
}

// Discovered is a tool a discovery found, under its source's name for it.
type Discovered struct {
	Name string
	Node *Node
}

var kinds = map[string]clientKind{"http": httpKind{}, "mcp": mcpKind{}, "runtime": runtimeKind{}}

func kindNames() []string {
	var out []string
	for k := range kinds {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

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

func (httpKind) Open(c *Client) (conn, error) {
	var cfg struct {
		BaseURL string `json:"base_url"`
	}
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
	return &httpConn{c: c, base: base, hc: &http.Client{Timeout: timeoutOf(c), Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}, CheckRedirect: refuseRedirect}}, nil
}

// httpCall is the JSON of an http node's call.
type httpCall struct {
	Method string   `json:"method"`
	Path   string   `json:"path"`            // "/orders/{id}"; {x} filled from arguments
	Query  []string `json:"query,omitempty"` // arguments sent as query parameters; the rest go in the body
	// OpenAPI operations retain the body shape and required fields. A
	// property called "body" must not be mistaken for a whole JSON body.
	Body         string   `json:"body,omitempty"` // fields | value | none
	Required     []string `json:"required,omitempty"`
	BodyRequired bool     `json:"bodyRequired,omitempty"`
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
		return displayEndpoint(address)
	}
	return displayEndpoint(base) + privateText.ReplaceAllString(path, "[redacted]")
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
	var missing []string
	path := pathParam.ReplaceAllStringFunc(c.Path, func(m string) string {
		k := m[1 : len(m)-1]
		v, ok := args[k]
		if !ok {
			missing = append(missing, k)
			return m
		}
		delete(rest, k)
		return url.PathEscape(fmt.Sprint(v))
	})
	if len(missing) > 0 {
		return planned{}, fmt.Errorf("missing argument(s): %s", strings.Join(missing, ", "))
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
			q.Set(named(k), fmt.Sprint(v))
			delete(rest, k)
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
	case len(rest) != 0 || (c.Method != "DELETE" && c.Body != "value"):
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
	return planned{Payload: p, Line: c.Method + " " + u, ReadOnly: c.readOnly()}, nil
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
	if h.c.auth != nil {
		signed, err := h.c.auth(ctx)
		if err != nil {
			return nil, err
		}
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
	if resp.StatusCode == http.StatusUnauthorized && h.c.authFailed != nil {
		h.c.authFailed()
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
	var parsed any
	if json.Unmarshal(raw, &parsed) != nil {
		parsed = nil
	}
	text := string(raw)
	if parsed != nil {
		var pretty bytes.Buffer
		if json.Indent(&pretty, raw, "", " ") == nil {
			text = pretty.String()
		}
	}
	return &Outcome{Text: text, Data: parsed}, nil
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
	mu        sync.Mutex
	session   *mcp.ClientSession
	transport *http.Transport
}

func (mcpKind) Open(c *Client) (conn, error) {
	var cfg struct {
		URL     string   `json:"url"`
		Command []string `json:"command"`
	}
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
	return &mcpConn{c: c, url: cfg.URL, command: cfg.Command, transport: &http.Transport{}}, nil
}

func (m *mcpConn) argv() []string { return m.command }

// where names the server for people and for payloads.
func (m *mcpConn) where() string {
	if argv := m.argv(); len(argv) > 0 {
		return "stdio:" + filepath.Base(argv[0])
	}
	return displayEndpoint(m.url)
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
	return t.base.RoundTrip(r)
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
	argv := m.argv()
	var t mcp.Transport = &mcp.StreamableClientTransport{Endpoint: m.url,
		HTTPClient: &http.Client{CheckRedirect: refuseRedirect, Transport: headerTransport{origin: m.url, headers: m.c.headers, base: m.transport}}}
	if len(argv) > 0 {
		// The process lives as long as the session; it is not tied to one call.
		// Only the operator's graph can select a stdio program and arguments.
		// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
		cmd := exec.CommandContext(m.c.lifetime, argv[0], argv[1:]...) //nolint:gosec,contextcheck // operator-configured server lives until the client is retired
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
	u, _ := p["server"].(string)
	s, err := m.connect(ctx, u)
	if err != nil {
		return nil, err
	}
	switch p["method"] {
	case "tools/list":
		var tools []any
		for t, err := range s.Tools(ctx, nil) {
			if err != nil {
				m.reset(s)
				return nil, fmt.Errorf("MCP discovery failed")
			}
			tools = append(tools, asMap(t))
		}
		raw, _ := json.MarshalIndent(map[string]any{"tools": tools}, "", " ")
		return &Outcome{Text: string(raw), Data: map[string]any{"tools": tools}}, nil
	case "tools/call":
		tool, _ := p["tool"].(string)
		params := &mcp.CallToolParams{Name: tool, Arguments: p["arguments"]}
		if chain := chainFrom(ctx); len(chain) > 0 {
			params.Meta = mcp.Meta{ChainMeta: chain}
		}
		r, err := s.CallTool(ctx, params)
		if err != nil {
			m.reset(s)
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

func (m *mcpConn) Tools(_ json.RawMessage, out *Outcome) ([]Discovered, error) {
	data, _ := out.Data.(map[string]any)
	list, _ := data["tools"].([]any)
	var found []Discovered
	for _, x := range list {
		t, _ := x.(map[string]any)
		name, _ := t["name"].(string)
		if name == "" {
			continue
		}
		ann := map[string]any{}
		if a, ok := t["annotations"].(map[string]any); ok {
			for _, k := range []string{"readOnlyHint", "idempotentHint", "destructiveHint", "openWorldHint"} {
				if v, ok := a[k].(bool); ok {
					ann[k] = v
				}
			}
		}
		title, _ := t["title"].(string)
		desc, _ := t["description"].(string)
		in, _ := t["inputSchema"].(map[string]any)
		outS, _ := t["outputSchema"].(map[string]any)
		call, _ := json.Marshal(mcpCall{Tool: name})
		found = append(found, Discovered{Name: name, Node: &Node{Title: title, Description: desc, InputSchema: in, OutputSchema: outS,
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

func (r *runtimeConn) Send(ctx context.Context, p map[string]any) (*Outcome, error) {
	prog, _ := p["program"].(string)
	cwd, _ := p["cwd"].(string)
	prompt, _ := p["prompt"].(string)
	var argv []string
	switch a := p["args"].(type) {
	case []string:
		argv = a
	case []any:
		for _, x := range a {
			argv = append(argv, fmt.Sprint(x))
		}
	}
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

// --------------------------------------------------------------- openapi ---

type oaParam struct {
	Name        string         `json:"name"`
	In          string         `json:"in"`
	Required    bool           `json:"required"`
	Description string         `json:"description"`
	Schema      map[string]any `json:"schema"`
}

type oaOp struct {
	OperationID string    `json:"operationId"`
	Summary     string    `json:"summary"`
	Description string    `json:"description"`
	Parameters  []oaParam `json:"parameters"`
	RequestBody *struct {
		Required bool `json:"required"`
		Content  map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"requestBody"`
	Responses map[string]struct {
		Content map[string]struct {
			Schema map[string]any `json:"schema"`
		} `json:"content"`
	} `json:"responses"`
}

func fromOpenAPI(text string) ([]Discovered, error) {
	var doc struct {
		Paths      map[string]map[string]json.RawMessage `json:"paths"`
		Components struct {
			Schemas map[string]map[string]any `json:"schemas"`
		} `json:"components"`
	}
	if err := json.Unmarshal([]byte(text), &doc); err != nil {
		return nil, fmt.Errorf("openapi: %w (JSON documents only)", err)
	}
	// Depth alone does not bound a schema with many references to the
	// same large component. Charge its encoded size on every expansion.
	remaining := maxServiceResponse
	sizes := map[string]int{}
	var resolve func(v any, depth int) any
	resolve = func(v any, depth int) any {
		if remaining < 0 {
			return nil
		}
		switch x := v.(type) {
		case map[string]any:
			if r, ok := x["$ref"].(string); ok && depth < 8 {
				name := strings.TrimPrefix(r, "#/components/schemas/")
				component := doc.Components.Schemas[name]
				if sizes[name] == 0 {
					b, err := json.Marshal(component)
					if err != nil {
						remaining = -1
						return nil
					}
					sizes[name] = len(b)
				}
				remaining -= sizes[name]
				return resolve(component, depth+1)
			}
			out := map[string]any{}
			for k, e := range x {
				out[k] = resolve(e, depth)
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, e := range x {
				out[i] = resolve(e, depth)
			}
			return out
		}
		return v
	}
	schema := func(s map[string]any) map[string]any {
		if s == nil {
			return nil
		}
		r, _ := resolve(s, 0).(map[string]any)
		return r
	}
	paths := make([]string, 0, len(doc.Paths))
	for p := range doc.Paths {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	var found []Discovered
	var unsupported error
	for _, p := range paths {
		if !strings.HasPrefix(p, "/") {
			return nil, fmt.Errorf("OpenAPI paths must be relative to the service")
		}
		methods := make([]string, 0, len(doc.Paths[p]))
		var inherited []oaParam
		if raw := doc.Paths[p]["parameters"]; raw != nil && json.Unmarshal(raw, &inherited) != nil {
			return nil, fmt.Errorf("invalid OpenAPI path parameters")
		}
		for m := range doc.Paths[p] {
			methods = append(methods, m)
		}
		sort.Strings(methods)
		for _, method := range methods {
			if remaining < 0 {
				break
			}
			m := strings.ToUpper(method)
			if !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, m) {
				continue
			}
			var op oaOp
			if json.Unmarshal(doc.Paths[p][method], &op) != nil {
				continue
			}
			id := op.OperationID
			if id == "" {
				id = strings.ToLower(m) + "_" + p
			}
			spec, in, err := op.input(m, p, inherited, schema)
			if err != nil {
				// Unsupported operations cannot safely be called. They do not
				// prevent unrelated, fully mapped operations from being used.
				unsupported = fmt.Errorf("OpenAPI operation %s: %w", id, err)
				continue
			}
			var outSchema map[string]any
			for _, code := range []string{"200", "201"} {
				if r, ok := op.Responses[code]; ok {
					if ct, ok := r.Content["application/json"]; ok {
						if s := schema(ct.Schema); s != nil && s["type"] == "object" {
							outSchema = s
						}
					}
				}
			}
			ann := map[string]any{}
			switch m {
			case "GET":
				ann["readOnlyHint"] = true
			case "DELETE":
				ann["destructiveHint"] = true
			case "PUT":
				ann["idempotentHint"] = true
			}
			desc := op.Summary
			if op.Description != "" {
				desc = strings.TrimSpace(desc + ". " + op.Description)
			}
			call, _ := json.Marshal(spec)
			found = append(found, Discovered{Name: id, Node: &Node{Description: desc, InputSchema: in, OutputSchema: outSchema,
				Annotations: ann, Behind: &Behind{Call: call}}})
		}
	}
	if remaining < 0 {
		return nil, fmt.Errorf("OpenAPI schema expansion exceeds 16 MiB")
	}
	if len(found) == 0 && unsupported != nil {
		return nil, unsupported
	}
	return found, nil
}

// input builds the public schema and its matching wire mapping together.
// A caller supplies one flat object, so a name in two locations is ambiguous.
func (op oaOp) input(method, path string, inherited []oaParam, schema func(map[string]any) map[string]any) (httpCall, map[string]any, error) {
	c := httpCall{Method: method, Path: path, Body: "none"}
	props := map[string]any{}
	type field struct{ in, name string }
	own := map[field]bool{}
	for _, p := range op.Parameters {
		own[field{p.In, p.Name}] = true
	}
	params := slices.Clone(op.Parameters)
	for _, base := range inherited {
		if !own[field{base.In, base.Name}] {
			params = append(params, base)
		}
	}
	for _, p := range params {
		if p.In != "path" && p.In != "query" {
			if p.Required || p.In == "" {
				return c, nil, fmt.Errorf("unsupported parameter")
			}
			continue
		}
		if _, exists := props[p.Name]; exists || p.Name == "" || (p.In == "path") != strings.Contains(path, "{"+p.Name+"}") {
			return c, nil, fmt.Errorf("ambiguous parameter")
		}
		s := map[string]any{}
		maps.Copy(s, schema(p.Schema))
		if p.Description != "" {
			s["description"] = p.Description
		}
		props[p.Name] = s
		if p.Required || p.In == "path" {
			c.Required = append(c.Required, p.Name)
		}
		if p.In == "query" {
			c.Query = append(c.Query, p.Name)
		}
	}
	if op.RequestBody != nil {
		ct, ok := op.RequestBody.Content["application/json"]
		bs := schema(ct.Schema)
		if !ok || bs == nil || method == "GET" {
			return c, nil, fmt.Errorf("unsupported request body")
		}
		c.BodyRequired = op.RequestBody.Required
		bp, _ := bs["properties"].(map[string]any)
		if len(bp) == 0 {
			c.Body = "value"
			bp = map[string]any{"body": bs}
			if c.BodyRequired {
				c.Required = append(c.Required, "body")
			}
		} else {
			c.Body = "fields"
			req, _ := bs["required"].([]any)
			for _, raw := range req {
				name, ok := raw.(string)
				if !ok || bp[name] == nil {
					return c, nil, fmt.Errorf("unmapped required field")
				}
				c.Required = append(c.Required, name)
			}
		}
		for k, v := range bp {
			if _, exists := props[k]; exists || strings.Contains(path, "{"+k+"}") {
				return c, nil, fmt.Errorf("ambiguous body field")
			}
			props[k] = v
		}
	}
	in := map[string]any{"type": "object", "properties": props}
	if len(c.Required) > 0 {
		in["required"] = c.Required
	}
	return c, in, nil
}
