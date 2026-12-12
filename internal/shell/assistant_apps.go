package shell

// An AI chat's apps: the apps whose offers (offers.go) the person lets the
// chat use, each tool as the app offers it and its view, where it has one,
// as an MCP Apps view the chat shows with the result. A call goes through
// the gates as any does: what only reads the app's document is answered at
// once; anything else waits for the person's OK in WebApps, and the chat is
// told so when it takes longer than a chat waits.

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/graph"
)

const uiMIME = "text/html;profile=mcp-app" // an MCP Apps view

// chatWaits is how long a chat's call waits for the person before the chat
// is told it waits for them: about as long as a chat waits for a tool.
var chatWaits = defaultChatWaits

const defaultChatWaits = 45 * time.Second

// assistantCapabilities: its tools and views change as apps do.
func assistantCapabilities() *mcp.ServerCapabilities {
	return &mcp.ServerCapabilities{
		Tools:      &mcp.ToolCapabilities{ListChanged: true},
		Resources:  &mcp.ResourceCapabilities{ListChanged: true},
		Extensions: map[string]any{"io.modelcontextprotocol/ui": map[string]any{}},
	}
}

// chatApps is the apps the chat may use what they offer.
func (rm *remote) chatApps(id string) []string {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if a := rm.assistants[id]; a != nil {
		return slices.Clone(a.Apps)
	}
	return nil
}

// syncChatOffers puts in the chat's server the offers of the apps it may use
// now, in place of those it had.
func (rm *remote) syncChatOffers(id string, srv *mcp.Server) {
	s := rm.s
	rm.mu.Lock()
	old := rm.aiOffers[id]
	rm.mu.Unlock()
	if len(old.tools) > 0 {
		srv.RemoveTools(old.tools...)
	}
	if len(old.views) > 0 {
		srv.RemoveResources(old.views...)
	}
	var now chatOffers
	for _, app := range rm.chatApps(id) {
		if _, ok := s.installed(app); !ok {
			continue
		}
		for _, n := range s.g.ClientNodes(offerClient(app)) {
			node := n
			tool := s.srv.Tool(node)
			srv.AddTool(tool, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				if !rm.approved(id) {
					return errorResult("WebApps hasn't approved this chat yet. Ask the person to enter the code %s in WebApps "+
						"(Settings, AI chats) to approve it, then try again.", rm.assistantCode(id)), nil
				}
				return rm.chatCall(ctx, id, req, node), nil
			})
			now.tools = append(now.tools, tool.Name)
			if node.Attach == nil || node.Attach.UI == nil {
				continue
			}
			ui := node.Attach.UI
			uri := "ui://webapps/" + node.Name
			srv.AddResource(&mcp.Resource{URI: uri, Name: node.Name + "-view", Title: ui.Title, MIMEType: uiMIME},
				func(_ context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
					return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{URI: req.Params.URI, MIMEType: uiMIME, Text: ui.HTML}}}, nil
				})
			now.views = append(now.views, uri)
		}
	}
	rm.mu.Lock()
	rm.aiOffers[id] = now
	rm.mu.Unlock()
}

// chatOffers is what syncChatOffers put in a chat's server.
type chatOffers struct{ tools, views []string }

// chatCall is a chat's call of an app's offer: through the gates, held for
// the person where it must be.
func (rm *remote) chatCall(ctx context.Context, id string, req *mcp.CallToolRequest, n *graph.Node) *mcp.CallToolResult {
	s := rm.s
	if !slices.Contains(rm.chatApps(id), s.g.AppOf(n)) {
		return errorResult("The person no longer lets this chat use %s.", n.Name)
	}
	origin := &graph.Origin{Folder: rm.assistantLabel(id), Turn: "chat-" + id}
	res, held := s.srv.Dispatch(req, n, argsOf(req.Params.Arguments), origin, "") //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's
	if held == nil {
		return res
	}
	deadline := time.Now().Add(chatWaits)
	for {
		h, _ := s.srv.Held(held.ID)
		if h.Done {
			return h.Final
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return textResult("This waits for the person's OK in WebApps (" + h.Stage + "). It goes once they approve it; " +
				"ask them, or call again later to see what came of it.")
		}
		select {
		case <-ctx.Done():
		case <-time.After(500 * time.Millisecond):
		}
	}
}

// assistantAppRoutes: the apps a chat may use what they offer.
func (s *shell) assistantAppRoutes(mux *http.ServeMux, joined func(http.HandlerFunc) http.HandlerFunc) {
	mux.HandleFunc("POST /shell/remote/assistants/{a}/apps", joined(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Apps []string `json:"apps"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&body); err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		apps := []string{}
		for _, a := range body.Apps {
			if _, ok := s.installed(a); ok && !slices.Contains(apps, a) {
				apps = append(apps, a)
			}
		}
		slices.Sort(apps)
		rm, id := s.remote, r.PathValue("a")
		rm.mu.Lock()
		a := rm.assistants[id]
		if a == nil {
			rm.mu.Unlock()
			writeJSON(w, 404, map[string]any{"error": "no such AI chat"})
			return
		}
		a.Apps = apps
		err := rm.saveLocked()
		srv := rm.aiServers[id]
		rm.mu.Unlock()
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		if srv != nil {
			rm.syncChatOffers(id, srv)
		}
		writeJSON(w, 200, map[string]any{"apps": apps})
	}))
}

// resyncChats puts each open chat's offers in again: an app changed what it offers.
func (rm *remote) resyncChats() {
	if rm == nil {
		return
	}
	rm.mu.Lock()
	servers := maps.Clone(rm.aiServers)
	rm.mu.Unlock()
	for id, srv := range servers {
		rm.syncChatOffers(id, srv)
	}
}
