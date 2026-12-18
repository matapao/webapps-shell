package shell

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"weak"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/resources"
)

// toolUse is one of a turn's tools, as it may use it.
type toolUse struct {
	node, name       string
	channel          *connectorInstance
	export, instance string                   // export selects this use, including in nested agents
	grant            string                   // fixed at admission for a borrowed tool
	admitted         weak.Pointer[graph.Node] // don't retain a withdrawn client's credentials in turn history
	on               bool                     // sent with no one asked first
	wait             time.Duration            // how long a held call is waited for
}

var toolAlias = regexp.MustCompile(`^[a-zA-Z0-9_][a-zA-Z0-9_-]{0,55}$`)

// Duplicate and misspelled options must never turn "ask" into permission
// to send. Default only omitted fields. Explicit null is invalid.
func parseTool(raw []byte) (toolUse, error) {
	var o struct {
		Name     string         `json:"name"`
		Mode     string         `json:"mode"`
		Wait     *int           `json:"wait"`
		Instance jsontext.Value `json:"instance"`
		As       jsontext.Value `json:"as"`
	}
	o.Mode, o.Wait = "on", new(maxWait)
	var err error
	if jsontext.Value(raw).Kind() == '"' {
		err = json.Unmarshal(raw, &o.Name)
	} else {
		err = json.Unmarshal(raw, &o, json.RejectUnknownMembers(true))
	}
	if err != nil || graph.Canon(o.Name) == "" || o.Mode != "on" && o.Mode != "ask" || o.Wait == nil || *o.Wait < 0 || *o.Wait > maxWait {
		return toolUse{}, errors.New("a tool needs a name and may set mode (on or ask) and wait in seconds")
	}
	if *o.Wait == 0 {
		*o.Wait = maxWait
	}
	u := toolUse{node: o.Name, export: o.Name, on: o.Mode == "on", wait: time.Duration(*o.Wait) * time.Second}
	if o.Instance != nil {
		if json.Unmarshal(o.Instance, &u.instance) != nil || u.instance == "" {
			return toolUse{}, errors.New("invalid connector instance")
		}
	}
	if o.As != nil {
		if u.instance == "" || json.Unmarshal(o.As, &u.name) != nil || !toolAlias.MatchString(u.name) || graph.Canon(u.name) == "" {
			return toolUse{}, errors.New("a tool alias needs an instance and a short tool name")
		}
		u.export = u.name
	}
	return u, nil
}

// A copied app uses its own public names for the nodes in its graph.
func (ts *turns) turnToolName(n *graph.Node, app string) string {
	if n.LocalName != "" && ts.s.g.AppOf(n) == app {
		return n.LocalName
	}
	return n.Name
}

func (ts *turns) validateTurnTools(spec *turnSpec) error {
	names := map[string]bool{"graph_result": true}
	if spec.App == "shell" {
		names["read_app"], names["deploy_app"], names[askUserTool] = true, true, true
		names[reviewNetwork] = true
		for _, t := range ts.s.appTools(nil) {
			names[t.tool.Name] = true
		}
	}
	claim := func(name string) error {
		if names[name] {
			return fmt.Errorf("duplicate or reserved tool name %q", name)
		}
		names[name] = true
		return nil
	}
	scope := sync.OnceValue(func() resources.Scope { return ts.s.resourceScope(spec.App) })
	spec.uses = nil
	for _, raw := range spec.Tools {
		u, err := parseTool(raw)
		if err != nil {
			return err
		}
		n := ts.resolveTool(u.node, spec.App)
		switch {
		case n != nil:
			grant, allowed := ts.toolGrant(n, spec.App)
			if !allowed {
				return fmt.Errorf("%s is another app's tool", u.node)
			}
			if u.instance != "" {
				_, client := ts.s.g.Owner(n)
				c, ok := ts.s.resources.Lookup(scope().Identity(u.instance)).(*connectorInstance)
				if !ok || !n.IsCall() || c.client != client {
					return errors.New("connector instance unavailable for this tool")
				}
				u.channel = c
			}
			if u.name == "" {
				u.name = ts.turnToolName(n, spec.App)
			}
			u.admitted, u.grant = weak.Make(n), grant
		case u.instance != "":
			return errors.New("connector instance needs an available tool")
		default:
			u.name = graph.Canon(u.node)
		}
		if err := claim(u.name); err != nil {
			return err
		}
		// Graph exports and MCP names must each name a single binding.
		if u.export != u.name {
			if err := claim(u.export); err != nil {
				return err
			}
		}
		spec.uses = append(spec.uses, u)
	}
	validate := func(name string, schema map[string]any) error {
		if err := claim(name); err != nil {
			return err
		}
		if schema == nil {
			schema = map[string]any{"type": "object"}
		}
		return graph.ValidateTool(&mcp.Tool{Name: name, InputSchema: schema})
	}
	for _, f := range spec.Functions {
		if err := validate(f.Name, f.Input); err != nil {
			return err
		}
	}
	if spec.Graph != nil {
		nodes := map[string]bool{}
		for _, n := range spec.Graph.Nodes {
			if nodes[n.ID] {
				return errors.New("each graph node needs its own ID")
			}
			nodes[n.ID] = true
			if n.Run != nil {
				if n.Run.Runtime != "" && n.Run.Runtime != spec.Runtime {
					return errors.New("graph nodes must use the turn's runtime")
				}
				if err := validate(n.ID, n.Input); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// A turn and all its subagents keep the same tool from admission to dispatch.
func (ts *turns) currentTool(u toolUse, app string) *graph.Node {
	n := u.admitted.Value()
	if n == nil || ts.resolveTool(u.node, app) != n {
		return nil
	}
	if u.instance != "" && (u.channel == nil || u.channel.id.App != app || !u.channel.Active()) {
		return nil
	}
	if grant, allowed := ts.toolGrant(n, app); !allowed || grant != u.grant {
		return nil
	}
	return n
}

// exposed is what the turn's own agent sees: the entry node's exports, or,
// without a graph, every tool and function it was given. Tools not in the
// graph now are named apart.
func (ts *turns) exposed(t *turn) (map[string]bool, []string) {
	out := map[string]bool{}
	var missing []string
	for _, u := range t.spec.uses {
		if ts.currentTool(u, t.spec.App) == nil {
			missing = append(missing, u.export)
		}
	}
	if g := t.spec.Graph; g != nil {
		for _, n := range g.Nodes {
			if n.ID == g.Entry {
				for _, e := range n.Exports {
					out[e] = true
				}
			}
		}
		return out, missing
	}
	for _, f := range t.spec.Functions {
		out[f.Name] = true
	}
	for _, u := range t.spec.uses {
		out[u.export] = true
	}
	return out, missing
}

// maxWait is the longest a turn's tool call waits for the person, in
// seconds: under the 300 an agent's harness waits on a quiet tool (Claude
// Code's), so the call answers that it is held, and stays held, before then.
const maxWait = 280

// server is the MCP server one agent of the turn reaches: what `exposed`
// names of the turn's tools, functions and asks. ask is the ask whose agent
// it is, or "" for the turn's own.
func (ts *turns) server(t *turn, origin *graph.Origin, exposed map[string]bool, ask string) *mcp.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "webapps", Title: "WebApps", Version: graph.Version}, nil)
	gs, g := ts.s.srv, ts.s.g
	// A delegated question can share a connector with its caller. Sharing
	// the connector never gives it the caller's paginated responses.
	resultOwner := ask
	if resultOwner == "" {
		resultOwner = t.ID
	}
	generation := ts.s.appHost(origin.App)
	_, installation, _ := strings.Cut(generation, ".")
	var instances map[string]resources.Handle
	for _, u := range t.spec.uses {
		if !exposed[u.export] || u.channel != nil && u.channel.id.Installation != installation {
			continue
		}
		n := ts.currentTool(u, origin.App)
		if n == nil {
			continue
		}
		if instances == nil {
			instances = make(map[string]resources.Handle)
		}
		if u.channel != nil {
			instances[u.instance] = u.channel
		} else {
			instances[""] = nil // also exports a default tool
		}
		owner := g.AppOf(n)
		tool := gs.Tool(n)
		tool.Name = u.name
		srv.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			if ts.currentTool(u, origin.App) != n || ts.s.appHost(origin.App) != generation {
				return errorResult("%s changed or is no longer in the graph. Start a new turn.", u.export), nil
			}
			args, err := gates.DecodeArguments(req.Params.Arguments)
			if err != nil {
				return errorResult("%s", err), nil
			}
			by := ""
			if unasked(u, owner, origin.App) {
				by = origin.App + "'s rule for " + n.Name
			}
			callOrigin := *origin
			callOrigin.Installation, callOrigin.Instance = installation, u.instance
			callOrigin.CanSend = func() bool {
				// Request.Current already verifies the provider through Client.CanSend.
				return ts.s.appHost(origin.App) == generation && ts.currentTool(u, origin.App) == n &&
					(owner == origin.App || ts.s.activeApp(origin.App))
			}
			res, h, visible := gs.Dispatch(req, n, args, &callOrigin, by) //nolint:contextcheck // held calls outlive the HTTP request and have independent timeouts
			if h != nil {
				res = ts.awaitHeld(ctx, t, h.ID, u.wait)
			}
			out := gs.DeliverForTurn(res, resultOwner, origin.App, u.instance)
			event := map[string]any{"name": tool.Name, "arguments": visible, "result": out}
			if u.instance != "" {
				event["instance"] = u.instance
			}
			t.emit("tool", event)
			return out, nil
		})
	}
	if instances != nil {
		gs.AddTurnResult(srv, resultOwner, instances)
	}
	for _, f := range t.spec.Functions {
		if !exposed[f.Name] {
			continue
		}
		input := f.Input
		if input == nil {
			input = map[string]any{"type": "object"}
		}
		srv.AddTool(&mcp.Tool{Name: f.Name, Description: f.Description, InputSchema: input},
			toolHandler(func(ctx context.Context, args map[string]any) *mcp.CallToolResult {
				return ts.function(ctx, t, f.Name, args, ask)
			}))
	}
	if g := t.spec.Graph; g != nil && ask == "" {
		for _, n := range g.Nodes {
			if n.Run == nil || n.ID == g.Entry || !exposed[n.ID] {
				continue
			}
			input := n.Input
			if input == nil {
				input = map[string]any{"type": "object", "properties": map[string]any{"question": strProp("What to ask")}, "required": []string{"question"}}
			}
			srv.AddTool(&mcp.Tool{Name: n.ID, Title: n.Title, Description: n.Description, InputSchema: input},
				toolHandler(func(ctx context.Context, args map[string]any) *mcp.CallToolResult {
					return ts.askNode(ctx, t, origin, n, args)
				}))
		}
	}
	return srv
}

// awaitHeld waits for a held call to be decided and done, up to wait; then
// its result, or where it stands.
func (ts *turns) awaitHeld(ctx context.Context, t *turn, id string, wait time.Duration) *mcp.CallToolResult {
	deadline := time.Now().Add(wait)
	lastStage := ""
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		h, ok := ts.s.srv.Held(id)
		if !ok || h.Owner != t.ID {
			return errorResult("This held call is no longer available.")
		}
		if h.Done {
			return h.Final
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			res := textResult(fmt.Sprintf("Held for a person to decide (%s): %s. It goes once they approve it; nothing more comes of it in this turn.", id, h.Stage))
			// The item it waits on, for the app to show the call where it
			// shows its work.
			res.StructuredContent = map[string]any{"held": map[string]any{"id": h.Waiting, "call": id, "stage": h.Stage}}
			return res
		}
		if h.Stage != lastStage {
			t.emit("activity", map[string]any{"text": "Waiting for you: " + h.Stage})
			lastStage = h.Stage
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

// unasked says whether a turn's call goes with no one asked: one the app
// turned on, of its own tools; any other asks the person.
func unasked(u toolUse, owner, app string) bool { return u.on && owner == app }

// Own tools need no grant. Re-sharing a borrowed tool admits new turns
// without reviving a turn whose permission was withdrawn.
func (ts *turns) toolGrant(n *graph.Node, app string) (string, bool) {
	owner, client := ts.s.g.Owner(n)
	if owner == "" {
		return "", app == "shell"
	}
	if owner == app {
		return "", true
	}
	grant := ts.s.registry.grant(client, app)
	return grant, grant != ""
}

// Copies retain the names used by their page. Only a node belonging to the
// copy may shadow a global name. Authorization always checks that actual node.
func (ts *turns) resolveTool(name, app string) *graph.Node {
	g := ts.s.g
	if app != "" && app != "shell" {
		if local := g.Node(copyNodeName(app, name)); local != nil && local.LocalName != "" && local.LocalName == graph.Canon(name) && g.AppOf(local) == app {
			return local
		}
	}
	return g.Node(name)
}
