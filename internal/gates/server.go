// Package gates serves the graph over MCP and holds every call that leaves
// the computer in its gates: the outbox, where the request waits until an
// approver sends it, and the inbox, where the answer waits until they deliver
// it, with the standing rules that decide matching calls and the approvals API.
package gates

// The graph served with the official MCP Go SDK.
//
// Every node is registered as an SDK tool, for every client alike; nothing
// depends on who the client is. The SDK handles both protocol revisions
// (2025-11-25 sessions and 2026-07-28 stateless requests), server/discover,
// subscriptions/listen, list-changed notifications, caching fields and
// multi round-trip requests (falling back to classic elicitation for older
// clients). This file adds only what the graph needs on top:
//
//   - node attachments rendered as MCP primitives (resources, resource
//     links, prompts, input_required confirmation)
//   - extensions, offered to clients that declare them: Skills
//     (skills/list, skills/get), MCP Apps (_meta.ui + ui:// resources) and
//     Tasks (resultType "task", tasks/get, tasks/cancel)
//   - graph_* tools: ordinary tools for finding and calling nodes by name

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/resources"
	"github.com/matapao/webapps-shell/internal/textutil"
)

const (
	extTasks  = "io.modelcontextprotocol/tasks"
	extSkills = "io.modelcontextprotocol/skills"
	extUI     = "io.modelcontextprotocol/ui"
)

// Server is the graph served over MCP, each call that leaves held in the
// gates, and the approvals API that decides them.
type Server struct {
	g          *graph.Graph
	server     *mcp.Server
	maxChars   int
	graphTools bool
	results    resultStore
	key        []byte // signs requestState
	mu         sync.Mutex
	registered map[string]*graph.Node
	boxes      *boxStore
	askIn      string // which boxes a client that declares elicitation is asked about in its own UI: outbox | both | none
	// callers, when set, says who an approvals request is from instead: ""
	// for the person, or the one app whose page it is, which sees and decides
	// only its own calls; ok is false for anyone else.
	mcpAuth  func(*http.Request) (string, bool)
	callers  func(*http.Request) (app string, ok bool)
	instance string // names this server in call chains
}

// Options are how a server serves its graph.
type Options struct {
	MaxChars   int    // the longest text in one result; graph_result pages through the rest
	GraphTools bool   // offer graph_find, graph_describe, graph_call, graph_run and graph_result
	AskIn      string // which boxes a client that declares elicitation is asked about: none (the default), outbox or both
}

// NewServer serves the graph g.
func NewServer(g *graph.Graph, o Options) (*Server, error) {
	if g == nil {
		return nil, fmt.Errorf("missing graph")
	}
	boxes, err := newBoxStore(g.Rules())
	if err != nil {
		return nil, err
	}
	k := make([]byte, 32)
	_, _ = rand.Read(k)
	askIn := o.AskIn
	if askIn == "" {
		askIn = "none"
	}
	if o.MaxChars <= 0 {
		o.MaxChars = 20000
	}
	if askIn != "none" && askIn != "both" && askIn != "outbox" {
		return nil, fmt.Errorf("invalid elicitation mode")
	}
	s := &Server{g: g, maxChars: o.MaxChars, graphTools: o.GraphTools, key: k, registered: map[string]*graph.Node{}, boxes: boxes, askIn: askIn, instance: randID()[:8]}
	s.boxes.instance = s.instance
	s.server = mcp.NewServer(&mcp.Implementation{Name: "webapps", Title: "WebApps", Version: graph.Version}, &mcp.ServerOptions{
		Instructions: s.instructions(),
		Capabilities: capabilities(),
		// Dynamic tools and attachments must not outlive their registration
		// in an SDK client's cache. Keep the default zero TTL.
	})
	s.server.AddReceivingMiddleware(s.extensionMiddleware)
	s.registerStatic()
	s.syncTools()
	g.OnChange(func(string) { s.syncTools() })
	return s, nil
}

// Close stops pending calls without approving them or leaving expiry
// callbacks that could later write to another run's profile.
func (s *Server) Close() {
	b := s.boxes
	b.mu.Lock()
	for _, h := range b.helds {
		h.timer.Stop()
		h.cancel()
	}
	b.helds = nil
	for _, stop := range b.temporary {
		stop()
	}
	clear(b.temporary)
	clear(b.items)
	clear(b.onDeliver)
	b.cond.Broadcast()
	b.mu.Unlock()
	r := &s.results
	r.mu.Lock()
	r.closed, r.data, r.ord, r.bytes = true, nil, nil, 0
	r.mu.Unlock()
	s.g.Close()
	b.workers.Wait()
}

// Routes serves MCP at /mcp and the approvals API.
//
// One server, two HTTP handlers: requests that declare protocol 2026-07-28
// go to the stateless handler that revision requires; all others get
// sessions, so older clients keep server-to-client requests such as
// elicitation. The client's own declaration decides, nothing else.
func (s *Server) Routes(mux *http.ServeMux) {
	getServer := func(*http.Request) *mcp.Server { return s.server }
	stateless := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{Stateless: true})
	sessions := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{SessionTimeout: heldLifetime})
	check := auth.RequireBearerToken(func(_ context.Context, _ string, r *http.Request) (*auth.TokenInfo, error) {
		if s.mcpAuth != nil {
			if id, ok := s.mcpAuth(r); ok && id != "" {
				return &auth.TokenInfo{UserID: id}, nil
			}
		}
		return nil, auth.ErrInvalidToken
	}, &auth.RequireBearerTokenOptions{AllowMissingExpiration: true})
	serve := check(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Protocol-Version") >= "2026-07-28" || r.Header.Get("Mcp-Method") != "" {
			stateless.ServeHTTP(w, r)
			return
		}
		sessions.ServeHTTP(w, r)
	}))
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		if !LocalOnly(w, r) {
			return
		}
		if r.Header.Get("Origin") != "" {
			http.Error(w, "not a page endpoint", http.StatusForbidden)
			return
		}
		serve.ServeHTTP(w, r)
	})
	s.approvalRoutes(mux)
}

// RunStdio serves MCP over stdin and stdout, for a client that started the
// server itself, until it ends.
func (s *Server) RunStdio(ctx context.Context) error {
	return s.server.Run(ctx, &mcp.StdioTransport{})
}

// AddTool adds a tool of the host's own to the server at /mcp, beside the
// graph's.
func (s *Server) AddTool(t *mcp.Tool, h mcp.ToolHandler) { s.server.AddTool(t, h) }

// Graph is the graph the server serves.
func (s *Server) Graph() *graph.Graph { return s.g }

// LoadRules reads the rules approvers added earlier from file, and keeps
// saving them there.
func (s *Server) LoadRules(file string) error { return s.boxes.LoadRules(file) }

// ForgetApp refuses what app's calls wait on, gives what they made to the
// person alone, and removes the rules match finds (boxStore.ForgetApp).
func (s *Server) ForgetApp(app string, match func(graph.Rule) bool) error {
	return s.boxes.ForgetApp(app, match)
}

// KeepLog appends every decision and rule change to file, one JSON object per
// line.
func (s *Server) KeepLog(file string) error { return s.boxes.KeepLog(file) }

// SetMCPAuth authenticates a local MCP credential before the SDK sees it.
func (s *Server) SetMCPAuth(f func(*http.Request) (string, bool)) { s.mcpAuth = f }

// SetCallers says who each approvals request is from (callers, above).
func (s *Server) SetCallers(f func(*http.Request) (app string, ok bool)) { s.callers = f }

// OnDecision sets what is told of each decision as it is made: the item as
// decided. It is told with the boxes locked, so it must not call back.
func (s *Server) OnDecision(fn func(BoxItem)) {
	s.boxes.mu.Lock()
	s.boxes.decided = fn
	s.boxes.mu.Unlock()
}

// Waiting is how many items wait for the person, by the app they are of ("":
// the person's own).
func (s *Server) Waiting() map[string]int {
	out := map[string]int{}
	for _, it := range s.boxes.List(true, "") {
		out[it.App]++
	}
	return out
}

// Held is a snapshot of the held call of that id.
func (s *Server) Held(id string) (Held, bool) { return s.boxes.Held(id) }

// Settled records the person's word on whether a call cut off as it went
// arrived. Nothing is sent.
func (s *Server) Settled(id string, arrived bool) (BoxItem, bool) {
	return s.boxes.Settled(id, arrived)
}

// ------------------------------------------------------ what's offered ---

// Capabilities are negotiated once. A later graph replacement can add the
// first skill, prompt or view to a server with already connected clients.
func capabilities() *mcp.ServerCapabilities {
	return &mcp.ServerCapabilities{
		Tools:     &mcp.ToolCapabilities{ListChanged: true},
		Resources: &mcp.ResourceCapabilities{ListChanged: true},
		Prompts:   &mcp.PromptCapabilities{ListChanged: true},
		Extensions: map[string]any{
			extTasks:  map[string]any{},
			extSkills: map[string]any{},
			extUI:     map[string]any{},
		},
	}
}

func (s *Server) instructions() string {
	var b strings.Builder
	fmt.Fprintf(&b, "Tool graph %q. A tool's name is a set of terms that says what it is (shop_orders_get = {shop, orders, get}); any order of the terms names the same tool. ", s.g.Name())
	b.WriteString("Calling a tool returns data or makes more tools available; the result says which. ")
	fmt.Fprintf(&b, "Entry points: %s.", strings.Join(s.g.Roots(), ", "))
	if s.graphTools {
		b.WriteString("\n\ngraph_find, graph_describe, graph_call, graph_run and graph_result are ordinary tools for finding, reading and calling tools by name.")
	}
	if extra := s.g.Instructions(); extra != "" {
		b.WriteString("\n\n" + extra)
	}
	text := b.String()
	if len(text) > 4000 {
		text = textutil.Clip(text, 4000-len("…"))
	}
	return text
}

func hasExt(caps *mcp.ClientCapabilities, id string) bool {
	if caps == nil || caps.Extensions == nil {
		return false
	}
	_, ok := caps.Extensions[id]
	return ok
}

// --------------------------------------------------------- registering ---

func (s *Server) annotationsOf(n *graph.Node) *mcp.ToolAnnotations {
	t := &mcp.ToolAnnotations{}
	t.ReadOnlyHint = n.ReadOnly()
	t.IdempotentHint = n.Annotations["idempotentHint"] == true
	if v, ok := n.Annotations["destructiveHint"].(bool); ok {
		t.DestructiveHint = &v
	}
	if v, ok := n.Annotations["openWorldHint"].(bool); ok {
		t.OpenWorldHint = &v
	} else {
		ext := s.g.External(n) // the zone, in the protocol's own words
		t.OpenWorldHint = &ext
	}
	return t
}

// Tool is the node as an MCP tool.
func (s *Server) Tool(n *graph.Node) *mcp.Tool {
	desc := n.Description
	if desc == "" {
		desc = n.Title
	}
	t := &mcp.Tool{Name: n.Name, Title: n.Title, Description: desc, InputSchema: n.InputSchema, Annotations: s.annotationsOf(n)}
	if n.OutputSchema != nil {
		t.OutputSchema = n.OutputSchema
	}
	if n.Attach != nil && n.Attach.UI != nil {
		t.Meta = mcp.Meta{"ui": map[string]any{"resourceUri": n.UIURI()}} // removed for clients without the Apps extension
	}
	return t
}

var graphToolKeys = map[string]bool{"find_graph": true, "describe_graph": true, "call_graph": true, "graph_run": true, "graph_result": true}

// syncTools registers every node as a tool and removes tools whose node is gone.
// The SDK sends the list-changed notifications.
func (s *Server) syncTools() {
	s.mu.Lock()
	defer s.mu.Unlock()
	present := map[string]*graph.Node{}
	for _, n := range s.g.Snapshot() {
		if s.graphTools && graphToolKeys[n.Key()] {
			continue
		}
		present[n.Name] = n
	}
	for name, n := range s.registered {
		if present[name] == n {
			continue
		}
		s.server.RemoveTools(name)
		s.server.RemoveResources(n.ContractURI())
		s.removeAttachments(n)
	}
	for name, n := range present {
		if s.registered[name] == n {
			continue
		}
		s.server.AddTool(s.Tool(n), s.nodeHandler(name))
		s.server.AddResource(&mcp.Resource{URI: n.ContractURI(), Name: name, Title: n.Title, Description: "Contract of " + name, MIMEType: "text/markdown"}, s.readContract)
		s.registerAttachments(n)
	}
	s.registered = present
}

func (s *Server) removeAttachments(n *graph.Node) {
	a := n.Attach
	if a == nil {
		return
	}
	for _, r := range a.Resources {
		s.server.RemoveResources(n.ResourceURI(r))
	}
	if a.UI != nil {
		s.server.RemoveResources(n.UIURI())
	}
	if a.Skill != nil {
		for uri := range skillFiles(a.Skill) {
			s.server.RemoveResources(uri)
		}
	}
	if a.Prompt != nil {
		s.server.RemovePrompts(n.PromptName())
	}
}

func strProp(desc string) map[string]any {
	return map[string]any{"type": "string", "description": desc}
}

func resultTool() *mcp.Tool {
	no := false
	return &mcp.Tool{Name: "graph_result", Title: "Read more of a result",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
		Description: "Continue reading a result using its result ID and byte offset.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{"id": strProp("Result ID"),
			"offset": map[string]any{"type": "integer", "minimum": 0}}, "required": []string{"id"}}}
}

// AddTurnResult exposes this turn's pages to an agent. The immutable map
// holds only the connector instances exported to this agent.
func (s *Server) AddTurnResult(srv *mcp.Server, turn string, instances map[string]resources.Handle) {
	srv.AddTool(resultTool(), func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := DecodeArguments(req.Params.Arguments)
		if err != nil {
			return ErrorResult("%s", err), nil
		}
		id, offset, ok := resultArgs(args)
		if !ok || turn == "" {
			return ErrorResult("Invalid result ID or offset."), nil
		}
		return s.page(id, offset, "turn:"+turn, instances), nil
	})
}

func resultArgs(args map[string]any) (string, int, bool) {
	id, _ := args["id"].(string)
	offset, ok := integerArg(args, "offset", 0)
	return id, offset, ok && id != "" && offset >= 0
}

func (s *Server) registerStatic() {
	if s.graphTools {
		no := false
		ro := &mcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no}
		call := map[string]any{"type": "object", "properties": map[string]any{"name": strProp("Tool name; any order of its terms"),
			"arguments": map[string]any{"type": "object", "description": "Arguments matching the tool's input schema"}}, "required": []string{"name"}}
		yes := true
		defs := []*mcp.Tool{
			{Name: "graph_find", Title: "Find tools", Annotations: ro,
				Description: "Find tools by terms. A tool's name is a set of terms; names containing every term come first, then the closest matches by name and description. No terms lists the entry points.",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"terms": strProp("For example \"order refund\""),
					"limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 100}}}},
			{Name: "graph_describe", Title: "Describe a tool", Annotations: ro,
				Description: "The MCP contract of one tool: description, input schema, output schema and annotations.",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{"name": strProp("Tool name")}, "required": []string{"name"}}},
			{Name: "graph_call", Title: "Call a read-only tool by name", Annotations: ro, InputSchema: call,
				Description: "Call a tool marked read-only, by name. Any other tool: graph_run, or call it directly."},
			{Name: "graph_run", Title: "Call any tool by name", InputSchema: call,
				Annotations: &mcp.ToolAnnotations{DestructiveHint: &yes, OpenWorldHint: &yes},
				Description: "Call any tool by name, including ones that change things."},
			resultTool(),
		}
		for _, t := range defs {
			s.server.AddTool(t, s.graphHandler(t.Name))
		}
	}
	s.server.AddResourceTemplate(&mcp.ResourceTemplate{URITemplate: "webapps://node/{name}", Name: "tool-contract", Title: "Tool contract",
		Description: "The MCP contract of any tool, by name", MIMEType: "text/markdown"}, s.readContract)
	if err := mcp.AddReceivingCustomMethod(s.server, "skills/list", s.skillsList); err != nil {
		panic(err)
	}
	if err := mcp.AddReceivingCustomMethod(s.server, "skills/get", s.skillsGet); err != nil {
		panic(err)
	}
	for _, method := range []string{"tasks/get", "tasks/cancel"} {
		if err := mcp.AddReceivingCustomMethod(s.server, method, func(ctx context.Context, ss *mcp.ServerSession, p *taskParams) (*taskResult, error) {
			owner, _ := ctx.Value(taskPrincipal{}).(string)
			return s.taskMethod(method, p, owner)
		}); err != nil {
			panic(err)
		}
	}
}

// registerAttachments turns a node's attachments into resources and prompts.
func (s *Server) registerAttachments(n *graph.Node) {
	at := n.Attach
	if at == nil {
		return
	}
	for _, ar := range at.Resources {
		s.server.AddResource(&mcp.Resource{URI: n.ResourceURI(ar), Name: ar.Name, Title: ar.Title, Description: ar.Description, MIMEType: mimeOf(ar)},
			func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				text, ok := readText(ar.Text, ar.File)
				if !ok {
					return nil, mcp.ResourceNotFoundError(req.Params.URI)
				}
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: mimeOf(ar), Text: text}}}, nil
			})
	}
	if at.UI != nil {
		ui := at.UI
		s.server.AddResource(&mcp.Resource{URI: n.UIURI(), Name: n.Name + "-view", Title: ui.Title, MIMEType: "text/html;profile=mcp-app"},
			func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
				html, ok := readText(ui.HTML, ui.File)
				if !ok {
					return nil, mcp.ResourceNotFoundError(req.Params.URI)
				}
				return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/html;profile=mcp-app", Text: html}}}, nil
			})
	}
	if at.Skill != nil {
		for uri, content := range skillFiles(at.Skill) {
			s.server.AddResource(&mcp.Resource{URI: uri, Name: strings.TrimPrefix(uri, "skill://"), MIMEType: "text/markdown", Size: int64(len(content))},
				func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
					return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: content}}}, nil
				})
		}
	}
	if at.Prompt != nil {
		p := at.Prompt
		var args []*mcp.PromptArgument
		for _, x := range p.Arguments {
			args = append(args, &mcp.PromptArgument{Name: x.Name, Description: x.Description, Required: x.Required})
		}
		s.server.AddPrompt(&mcp.Prompt{Name: n.PromptName(), Title: p.Title, Description: p.Description, Arguments: args},
			func(_ context.Context, req *mcp.GetPromptRequest) (*mcp.GetPromptResult, error) {
				for _, x := range p.Arguments {
					if x.Required && req.Params.Arguments[x.Name] == "" {
						return nil, fmt.Errorf("missing argument: %s", x.Name)
					}
				}
				text := promptParam.ReplaceAllStringFunc(p.Template, func(m string) string {
					if v, ok := req.Params.Arguments[m[1:len(m)-1]]; ok {
						return v
					}
					return m
				})
				return &mcp.GetPromptResult{Description: p.Description,
					Messages: []*mcp.PromptMessage{{Role: "user", Content: &mcp.TextContent{Text: text}}}}, nil
			})
	}
}

// ------------------------------------------------------------ handlers ---

func (s *Server) nodeHandler(name string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		n := s.g.Node(name)
		if n == nil {
			return ErrorResult("%s is no longer in the graph.", name), nil
		}
		args, err := DecodeArguments(req.Params.Arguments)
		if err != nil {
			return ErrorResult("%s", err), nil
		}
		return s.deliver(s.run(req, n, args), principal(req)), nil //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.SendContext), not its caller's
	}
}

func (s *Server) graphHandler(tool string) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := DecodeArguments(req.Params.Arguments)
		if err != nil {
			return ErrorResult("%s", err), nil
		}
		switch tool {
		case "graph_find":
			terms, _ := args["terms"].(string)
			limit, ok := integerArg(args, "limit", 15)
			if !ok || limit < 1 || limit > 100 {
				return ErrorResult("Limit must be an integer between 1 and 100."), nil
			}
			return s.find(terms, limit), nil
		case "graph_describe":
			name, _ := args["name"].(string)
			return s.describe(name), nil
		case "graph_result":
			id, off, ok := resultArgs(args)
			if !ok {
				return ErrorResult("Invalid result ID or offset."), nil
			}
			if h, ok := s.boxes.Held(id); ok && h.Owner == principal(req) {
				if !h.Done {
					return TextResult(fmt.Sprintf("%s is still held: %s. Nothing reaches you until an approver decides.", id, h.Stage)), nil
				}
				return s.deliver(h.Final, h.Owner), nil
			}
			return s.page(id, off, principal(req), nil), nil
		}
		name, _ := args["name"].(string)
		n := s.g.Node(name)
		if n == nil {
			return s.notFound(name), nil
		}
		if tool == "graph_call" && !n.ReadOnly() {
			return ErrorResult("%s is not marked read-only; use graph_run or call it directly.", n.Name), nil
		}
		inner := map[string]any{}
		if value, present := args["arguments"]; present {
			var ok bool
			if inner, ok = value.(map[string]any); !ok {
				return ErrorResult("Tool arguments must be a JSON object."), nil
			}
		}
		return s.deliver(s.run(req, n, inner), principal(req)), nil //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.SendContext), not its caller's
	}
}

// TextResult is a tool's answer of text.
func TextResult(text string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: text}}}
}

// ErrorResult is a tool's answer that it failed, and why.
func ErrorResult(format string, a ...any) *mcp.CallToolResult {
	r := TextResult(fmt.Sprintf(format, a...))
	r.IsError = true
	return r
}

func (s *Server) render(n *graph.Node, out *graph.Outcome) *mcp.CallToolResult {
	text := out.Text
	var structured any
	if out.Data != nil {
		b, err := json.Marshal(out.Data)
		if m, ok := out.Data.(map[string]any); err == nil && ok && len(b) <= s.maxChars {
			structured = m
		} else if err == nil && !out.TextIsData && text != string(b) {
			// Some MCP tools return only structured data, or a short
			// summary alongside it. Give a large answer a pageable form.
			if strings.TrimSpace(text) != "" {
				text += "\n\n"
			}
			text += string(b)
		}
	}
	if strings.TrimSpace(text) == "" {
		text = "(empty result)"
	}
	res := TextResult(text) // cut on delivery, after the inbox
	res.StructuredContent = structured
	if n.Attach != nil {
		for _, ar := range n.Attach.Resources {
			res.Content = append(res.Content, &mcp.ResourceLink{URI: n.ResourceURI(ar), Name: ar.Name, Title: ar.Title, Description: ar.Description, MIMEType: mimeOf(ar)})
		}
	}
	return res
}

func (s *Server) readContract(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	name := strings.TrimPrefix(req.Params.URI, "webapps://node/")
	n := s.g.Node(name)
	if n == nil {
		return nil, mcp.ResourceNotFoundError(req.Params.URI)
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: "text/markdown", Text: s.describeText(n)}}}, nil
}

// ------------------------------------------------------------ helpers ---

// promptParam is a {name} in a prompt's template.
var promptParam = regexp.MustCompile(`\{([^}]+)\}`)

func randID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func mimeOf(r *graph.AttachedResource) string {
	if r.MimeType != "" {
		return r.MimeType
	}
	return "text/markdown"
}

func readText(text, file string) (string, bool) {
	if file != "" {
		b, err := os.ReadFile(file) //nolint:gosec // a file the graph's owner named for a node
		if err != nil {
			return "", false
		}
		return string(b), true
	}
	return text, true
}
