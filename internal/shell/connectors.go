package shell

// Connectors, as the person sees them in Settings: every connection, the
// person's own (yours) and each app's, with the apps that may use it on their
// behalf; each app with what it uses and what it reaches; and what their own
// Claude Code and Codex reach, read from their setup without starting any of
// it. One of those the shell can call (an MCP server at an address) is added
// as the person's own, its address and keys copied by the shell: the page
// never sees them. One it can't (a program the agent starts, or the older
// SSE transport) is shown as only that agent's. The Assistant adds one too,
// off until the person turns it on, never with a key: keys are given here.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/agentruntimes"
	"github.com/matapao/webapps-shell/internal/graph"
)

// agentServer is an MCP server the person's own agent reaches.
type agentServer struct {
	From   string `json:"from"`            // claude-code | codex
	Name   string `json:"name"`            // as the agent names it
	Where  string `json:"where,omitempty"` // the folder a Claude Code server is for, when not for every folder
	URL    string `json:"url,omitempty"`
	Usable bool   `json:"usable"`        // the shell can call it
	Why    string `json:"why,omitempty"` // why it can't: command (a program the agent starts) or sse
	Added  bool   `json:"added"`         // one of the person's own has its address
	// headers: what the agent sends it, keys too; copied, never shown.
	headers map[string]string
}

// agentSetups is where the person's agents keep their MCP servers.
type agentSetups struct {
	claudeFile func() string                             // Claude Code's settings file
	codexList  func(ctx context.Context) ([]byte, error) // `codex mcp list --json`
}

func defaultSetups() agentSetups {
	return agentSetups{
		claudeFile: func() string {
			if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
				return filepath.Join(dir, ".claude.json")
			}
			home, _ := os.UserHomeDir()
			return filepath.Join(home, ".claude.json")
		},
		codexList: func(ctx context.Context) ([]byte, error) {
			rt, _ := agentruntimes.Lookup("codex")
			p, err := rt.Locate()
			if err != nil {
				return nil, err
			}
			out, err := rt.Output(ctx, p, "mcp", "list", "--json")
			return []byte(out), err
		},
	}
}

// claudeServer is one of Claude Code's MCP servers, as its settings keep it.
type claudeServer struct {
	Type    string            `json:"type"`
	URL     string            `json:"url"`
	Headers map[string]string `json:"headers"`
	Command string            `json:"command"`
}

// codexServer is one of Codex's MCP servers, as it lists them.
type codexServer struct {
	Name      string `json:"name"`
	Enabled   bool   `json:"enabled"`
	Transport struct {
		Type       string            `json:"type"`
		URL        string            `json:"url"`
		Headers    map[string]string `json:"http_headers"`
		BearerEnv  string            `json:"bearer_token_env_var"`
		EnvHeaders map[string]string `json:"env_http_headers"`
		Command    string            `json:"command"`
	} `json:"transport"`
}

// findInAgents is what the person's Claude Code and Codex reach: an agent
// that isn't there, or can't say, adds nothing.
func (s *shell) findInAgents(ctx context.Context) []agentServer {
	var out []agentServer
	add := func(f agentServer) {
		if f.URL != "" && graph.ValidateAddress(f.URL) != nil {
			f.Usable, f.Why = false, "address"
		}
		out = append(out, f)
	}
	fromClaude := func(where string, servers map[string]claudeServer) {
		for name, c := range servers {
			f := agentServer{From: "claude-code", Name: name, Where: where, URL: c.URL, headers: c.Headers}
			switch {
			case c.Command != "" || c.Type == "stdio":
				f.URL, f.Why = "", "command"
			case c.Type == "sse":
				f.Why = "sse"
			default:
				f.Usable = c.URL != ""
			}
			add(f)
		}
	}
	if b, err := os.ReadFile(s.agents.claudeFile()); err == nil {
		var cfg struct {
			MCPServers map[string]claudeServer `json:"mcpServers"`
			Projects   map[string]struct {
				MCPServers map[string]claudeServer `json:"mcpServers"`
			} `json:"projects"`
		}
		if json.Unmarshal(b, &cfg) == nil {
			fromClaude("", cfg.MCPServers)
			for where, p := range cfg.Projects {
				fromClaude(where, p.MCPServers)
			}
		}
	}
	if b, err := s.agents.codexList(ctx); err == nil {
		var list []codexServer
		if json.Unmarshal(b, &list) == nil {
			for _, c := range list {
				t := c.Transport
				f := agentServer{From: "codex", Name: c.Name, URL: t.URL, headers: map[string]string{}}
				maps.Copy(f.headers, t.Headers)
				for k, env := range t.EnvHeaders {
					if v := os.Getenv(env); v != "" {
						f.headers[k] = v
					}
				}
				if v := os.Getenv(t.BearerEnv); t.BearerEnv != "" && v != "" {
					f.headers["Authorization"] = "Bearer " + v
				}
				if t.Command != "" || t.Type == "stdio" {
					f.URL, f.Why = "", "command"
				} else {
					f.Usable = t.URL != ""
				}
				add(f)
			}
		}
	}
	have := map[string]bool{}
	s.registry.mu.Lock()
	for _, c := range s.registry.conns {
		if c.App == yours && c.URL != "" {
			have[c.URL] = true
		}
	}
	s.registry.mu.Unlock()
	for i := range out {
		out[i].Added = out[i].URL != "" && have[out[i].URL]
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.From+"\x00"+a.Name+"\x00"+a.Where < b.From+"\x00"+b.Name+"\x00"+b.Where
	})
	return out
}

// freeConnector is an id for one of the person's own, from its name, that
// none of theirs has.
func (r *registry) freeConnectorLocked(name string) string {
	base := graph.Canon(name)
	if base == "" {
		base = "connector"
	}
	id := base
	for i := 2; r.conns[yours+"."+id] != nil; i++ {
		id = base + "_" + strconv.Itoa(i)
	}
	return id
}

// addressOK says whether the shell calls an address: https, or http on this
// computer.
func addressOK(addr string) error {
	return graph.ValidateAddress(strings.TrimSpace(addr))
}

// callSpec is one call of a web API, as the Assistant describes it.
type callSpec struct {
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Method      string         `json:"method"`
	Path        string         `json:"path"`
	Query       []string       `json:"query"`
	InputSchema map[string]any `json:"inputSchema"`
}

// addConnector adds one of the person's own: an MCP server at url, or a web
// API at baseURL with its calls. On says whether it is on as it is added.
func (s *shell) addConnector(title, mcpURL, baseURL string, calls map[string]callSpec, headers map[string]string, from string, on bool) (connView, error) {
	title = strings.TrimSpace(title)
	c := &connection{App: yours, Title: title, Headers: headers, From: from, Enabled: on}
	switch {
	case mcpURL != "":
		if err := addressOK(mcpURL); err != nil {
			return connView{}, err
		}
		c.Kind, c.URL = "mcp", strings.TrimSpace(mcpURL)
	case baseURL != "":
		if err := addressOK(baseURL); err != nil {
			return connView{}, err
		}
		if len(calls) == 0 {
			return connView{}, errors.New("a web API needs its calls")
		}
		c.Kind, c.BaseURL, c.Nodes = "http", strings.TrimSpace(baseURL), map[string]*graph.Node{}
		for name, k := range calls {
			key := graph.Canon(name)
			method := strings.ToUpper(cmpOr(k.Method, "GET"))
			if key == "" || !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, method) || !strings.HasPrefix(k.Path, "/") {
				return connView{}, fmt.Errorf("call %q: a name, a method (GET, POST, PUT, PATCH or DELETE) and a path beginning with /", name)
			}
			call, _ := json.Marshal(map[string]any{"method": method, "path": k.Path, "query": k.Query})
			schema := k.InputSchema
			if schema == nil {
				schema = map[string]any{"type": "object"}
			}
			c.Nodes[key] = &graph.Node{Title: k.Title, Description: k.Description, InputSchema: schema, Behind: &graph.Behind{Call: call}}
		}
	default:
		return connView{}, errors.New("a connector is an MCP server's address, or a web API's with its calls")
	}
	if title == "" {
		where := c.URL + c.BaseURL
		if u, err := url.Parse(where); err == nil {
			title = u.Hostname()
		}
		c.Title = title
	}
	r := s.registry
	r.mu.Lock()
	defer r.mu.Unlock()
	c.ID = r.freeConnectorLocked(title)
	return r.putLocked(c)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// appUse is an app as Settings shows it: the connections it registered, the
// person's and others' it may use, and what it reaches of its own.
type appUse struct {
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Installation string   `json:"installation"`
	Own          []string `json:"own"`      // its connections' ids
	Uses         []string `json:"uses"`     // others' it may use: "<owner>.<id>"
	Reaches      []string `json:"reaches"`  // the addresses its page reaches without asking
	Services     []string `json:"services"` // the services its graph brings
}

func (s *shell) appUses(conns []connView) []appUse {
	out := []appUse{}
	for _, a := range s.Apps() {
		u := appUse{ID: a.ID, Name: a.Name, Installation: metaOf(s.data, a.ID).Installation,
			Own: []string{}, Uses: []string{}, Reaches: []string{}, Services: []string{}}
		for _, c := range conns {
			if c.App == a.ID {
				u.Own = append(u.Own, c.ID)
			} else if slices.Contains(c.Apps, a.ID) {
				u.Uses = append(u.Uses, c.App+"."+c.ID)
			}
		}
		for _, g := range a.HTTPS {
			u.Reaches = append(u.Reaches, displayAddress(g.URL))
		}
		u.Services = servicesIn(filepath.Join(s.data, "apps", a.ID))
		out = append(out, u)
	}
	return out
}

// connectorRoutes: the person's, on this computer alone.
//
//   - GET /shell/connectors: {connectors, apps}.
//   - GET /shell/connectors/found: {found}, what the person's agents reach.
//   - POST /shell/connectors: {title, url, key?}, an MCP server of their own;
//     or {from, name, where?}, one their agent reaches.
//   - POST /shell/connectors/{owner}/{id}/apps {apps, installations, expected, revision}: the other apps that may use it.
//   - POST /shell/connectors/{owner}/{id}/{action} {revision}: enable, disable, rediscover,
//     signin, signout, key {key}; remove, for one of the person's own.
func (s *shell) connectorRoutes(mux *http.ServeMux) {
	r := s.registry
	installed := func(views []connView) []connView {
		for i := range views {
			views[i].Apps = slices.DeleteFunc(views[i].Apps, func(a string) bool { _, ok := s.installed(a); return !ok })
		}
		return views
	}
	mux.HandleFunc("GET /shell/connectors", s.guard(personOnly(func(w http.ResponseWriter, req *http.Request) {
		// A replacement changes both the app list and the grants. Never
		// pair an old name with a replacement's installation identifier.
		revMu.Lock()
		all := installed(r.All())
		apps := s.appUses(all)
		revMu.Unlock()
		writeJSON(w, 200, map[string]any{"connectors": all, "apps": apps})
	})))
	mux.HandleFunc("GET /shell/connectors/found", s.guard(personOnly(func(w http.ResponseWriter, req *http.Request) {
		list := s.findInAgents(req.Context())
		if list == nil {
			list = []agentServer{}
		}
		for i := range list {
			list[i].URL = displayAddress(list[i].URL)
		}
		writeJSON(w, 200, map[string]any{"found": list})
	})))
	mux.HandleFunc("POST /shell/connectors", s.guard(personOnly(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Title string `json:"title"`
			URL   string `json:"url"`
			Key   string `json:"key"`
			From  string `json:"from"`
			Name  string `json:"name"`
			Where string `json:"where"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		var v connView
		var err error
		if body.From != "" {
			list := s.findInAgents(req.Context())
			i := slices.IndexFunc(list, func(f agentServer) bool {
				return f.From == body.From && f.Name == body.Name && f.Where == body.Where
			})
			if i < 0 {
				writeJSON(w, 404, map[string]any{"error": "your agent doesn't reach that one now"})
				return
			}
			f := list[i]
			if !f.Usable {
				writeJSON(w, 400, map[string]any{"error": "WebApps can't call that one: only your agent reaches it"})
				return
			}
			v, err = s.addConnector(f.Name, f.URL, "", nil, f.headers, f.From, true)
		} else {
			var headers map[string]string
			if k := strings.TrimSpace(body.Key); k != "" {
				headers = map[string]string{"Authorization": "Bearer " + k}
			}
			v, err = s.addConnector(body.Title, body.URL, "", nil, headers, "", true)
		}
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, v)
	})))
	mux.HandleFunc("POST /shell/connectors/{owner}/{id}/apps", s.guard(personOnly(func(w http.ResponseWriter, req *http.Request) {
		var body struct {
			Apps          []string          `json:"apps"`
			Installations map[string]string `json:"installations"`
			Expected      []string
			Revision      int
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		// Keep validation and publication together. A connector that was
		// never shared with a replaced app keeps its own revision.
		revMu.Lock()
		for _, a := range body.Apps {
			if _, ok := s.installed(a); !ok {
				revMu.Unlock()
				writeJSON(w, 400, map[string]any{"error": "no app " + a})
				return
			}
			if metaOf(s.data, a).Installation != body.Installations[a] {
				revMu.Unlock()
				writeJSON(w, 409, map[string]any{"error": "the app has changed"})
				return
			}
		}
		v, err := r.SetApps(req.PathValue("owner"), req.PathValue("id"), body.Apps, body.Expected, body.Revision)
		revMu.Unlock()
		if errors.Is(err, errChanged) {
			writeJSON(w, 409, map[string]any{"error": err.Error()})
			return
		}
		if errors.Is(err, errNotFound) {
			writeJSON(w, 404, map[string]any{"error": err.Error()})
			return
		}
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, v)
	})))
	mux.HandleFunc("POST /shell/connectors/{owner}/{id}/{action}", s.guard(personOnly(func(w http.ResponseWriter, req *http.Request) {
		owner, id, action := req.PathValue("owner"), req.PathValue("id"), req.PathValue("action")
		var body struct {
			Key      *string `json:"key"`
			Revision int     `json:"revision"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, req.Body, 1<<20))
		if err := dec.Decode(&body); err != nil && !errors.Is(err, io.EOF) || dec.Decode(new(any)) != io.EOF {
			writeJSON(w, 400, map[string]any{"error": "invalid connector change"})
			return
		}
		var values map[string]string
		switch action {
		case "enable", "disable", "rediscover", "signout":
		case "remove":
			if owner != yours {
				writeJSON(w, 400, map[string]any{"error": "an app's own connection is the app's to remove: turn it off here"})
				return
			}
		case "key":
			if body.Key == nil {
				writeJSON(w, 400, map[string]any{"error": "a key is required"})
				return
			}
			action, values = "headers", map[string]string{"Authorization": ""}
			if k := strings.TrimSpace(*body.Key); k != "" {
				values["Authorization"] = "Bearer " + k
			}
		case "signin":
			u, err := r.signIn(req.Context(), owner, id, &body.Revision)
			switch {
			case errors.Is(err, errChanged):
				writeJSON(w, 409, map[string]any{"error": err.Error()})
			case errors.Is(err, errNotFound):
				writeJSON(w, 404, map[string]any{"error": err.Error()})
			case err != nil:
				writeJSON(w, 400, map[string]any{"error": err.Error()})
			default:
				writeJSON(w, 200, map[string]any{"url": u})
			}
			return
		default:
			writeJSON(w, 400, map[string]any{"error": "unknown change " + action})
			return
		}
		v, err := r.change(owner, id, action, values, nil, &body.Revision) //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
		switch {
		case errors.Is(err, errChanged):
			writeJSON(w, 409, map[string]any{"error": err.Error()})
		case errors.Is(err, errNotFound):
			writeJSON(w, 404, map[string]any{"error": err.Error()})
		case err != nil:
			writeJSON(w, 400, map[string]any{"error": err.Error()})
		default:
			writeJSON(w, 200, v)
		}
	})))
}

// connectorTools are the shell's own tools for connectors: what there is,
// and one the person describes, added off for them to turn on in Settings.
func (s *shell) connectorTools() []appTool {
	return []appTool{
		{
			tool: &mcp.Tool{Name: "list_connectors", Title: "The connectors", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
				Description: "The services WebApps connects, as tools for the person's apps and agent: the person's own and each app's, " +
					"whether each is on, its tools, and which apps may use it on the person's behalf.",
				InputSchema: map[string]any{"type": "object"}},
			run: func(map[string]any) *mcp.CallToolResult {
				var b strings.Builder
				for _, c := range s.registry.All() {
					whose := "the person's own"
					if c.App != yours {
						whose = c.App + "'s own"
					}
					state := "off"
					if c.Enabled {
						state = "on"
					}
					fmt.Fprintf(&b, "%s (%s, %s, %s): %s%s, %d tools", cmpOr(c.Title, c.ID), c.Kind, whose, state, c.URL, c.BaseURL, len(c.Tools))
					if len(c.Apps) > 0 {
						fmt.Fprintf(&b, "; also used by %s", strings.Join(c.Apps, ", "))
					}
					b.WriteString("\n")
				}
				if b.Len() == 0 {
					return textResult("No connectors yet.")
				}
				return textResult(b.String())
			},
		},
		{
			tool: &mcp.Tool{Name: "add_connector", Title: "Add a connector",
				Description: "Add a service the person describes as one of their own connectors: an MCP server by its address (url), " +
					"or a web API by its base address (base_url) and its calls. It is added off: the person turns it on, gives its key " +
					"or signs in, and chooses the apps that may use it, in WebApps' Settings, under Connectors. Never ask for a key " +
					"or password in the chat. Prefer the provider's own MCP server where it has one.",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{
					"title":    strProp("The service's name, as the person knows it"),
					"url":      strProp("An MCP server's address (https)"),
					"base_url": strProp("A web API's base address (https), when it has no MCP server"),
					"calls": map[string]any{"type": "object", "description": "A web API's calls, by name: each " +
						`{"title", "description", "method": "GET" | "POST" | "PUT" | "PATCH" | "DELETE", "path": "/orders/{id}" ({x} filled from its arguments), ` +
						`"query"?: [arguments sent in the query; the rest go in the body], "inputSchema": JSON Schema of its arguments}`,
						"additionalProperties": map[string]any{"type": "object"}},
				}, "required": []string{"title"}}},
			run: func(args map[string]any) *mcp.CallToolResult {
				title, _ := args["title"].(string)
				mcpURL, _ := args["url"].(string)
				baseURL, _ := args["base_url"].(string)
				var calls map[string]callSpec
				if raw, err := json.Marshal(args["calls"]); err == nil {
					_ = json.Unmarshal(raw, &calls)
				}
				v, err := s.addConnector(title, mcpURL, baseURL, calls, nil, "assistant", false)
				if err != nil {
					return errorResult("%s", err.Error())
				}
				return textResult(fmt.Sprintf("Added %s, off. The person turns it on, gives its key or signs in, and chooses the apps "+
					"that may use it in WebApps' Settings, under Connectors.", cmpOr(v.Title, v.ID)))
			},
		},
	}
}
