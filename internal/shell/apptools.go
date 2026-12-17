package shell

// The shell's own tools, for the person's own agents: the shell's chat, an
// app's maker, and a Claude Code or Codex the person adds the shell to as an
// MCP server (/mcp). With them an agent reads what an app's page can use,
// and puts an app it made among the person's apps, where its icon shows on
// the shell's home. They say what WebApps offers, never how an app looks.

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/gates"
)

type appTool struct {
	tool *mcp.Tool
	run  func(args map[string]any) *mcp.CallToolResult
}

// appTools are the shell's own tools: an app installed from a folder, the apps
// installed, and the connectors (connectors.go).
func (s *shell) appTools(edits *turnEdits) []appTool {
	tools := []appTool{
		{
			tool: &mcp.Tool{Name: "app_api", Title: "What an app can use", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
				Description: "What a WebApps app's page can use: app.json, its origin and token, and the API for its document, " +
					"its actions, folders, its connections to services and its calls waiting for the person.",
				InputSchema: map[string]any{"type": "object"}},
			run: func(map[string]any) *mcp.CallToolResult { return textResult(appAPI) },
		},
		{
			tool: &mcp.Tool{Name: "list_apps", Title: "The installed apps", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
				Description: "The web apps installed in WebApps: each one's id, name, version and description.",
				InputSchema: map[string]any{"type": "object"}},
			run: func(map[string]any) *mcp.CallToolResult {
				var out strings.Builder
				for _, app := range s.Apps() {
					fmt.Fprintf(&out, "%s: %s %s. %s\n", app.ID, app.Name, app.Version, app.Description)
				}
				if out.Len() == 0 {
					return textResult("No apps are installed.")
				}
				return textResult(out.String())
			},
		},
	}
	if edits != nil && edits.turn.spec.Make != "" {
		// Creator has the API reference and the open project's read and save operations.
		return append(tools[:1], edits.tools(s)...)
	}
	tools = append(tools, s.installTool(edits))
	if edits != nil {
		tools = append(tools, edits.tools(s)...)
	}
	return append(tools, s.connectorTools()...)
}

func (s *shell) installTool(edits *turnEdits) appTool {
	description := "Install a web app in WebApps from a folder on this computer, or update the one installed with its id. "
	install := s.installApp
	if edits != nil {
		description = "Install a new app from a complete local folder. For an existing app use read_app and deploy_app. "
		install = func(folder string) (AppInfo, error) { return edits.install(s, folder) }
	}
	return appTool{
		tool: &mcp.Tool{Name: "install_app", Title: "Install an app",
			Description: description +
				"The folder holds app.json and the app's page, index.html, with what the page loads beside it (relative paths): " +
				"any framework or library it uses too, so it works offline. " +
				`app.json: {"id": lowercase letters, digits and dashes, "name", "version", "description", "icon": an image file in the folder}. ` +
				"WebApps serves the folder as the app's own site, and its icon shows on the WebApps home.",
			InputSchema: map[string]any{"type": "object", "properties": map[string]any{
				"folder": strProp("The app's folder: an absolute path"),
			}, "required": []string{"folder"}}},
		run: func(args map[string]any) *mcp.CallToolResult {
			folder, _ := args["folder"].(string)
			app, err := install(folder)
			if err != nil {
				return errorResult("%s", err)
			}
			return textResult(fmt.Sprintf("Installed %s %s (%s). It is on the WebApps home now.", app.Name, app.Version, app.ID))
		},
	}
}

// Only run a local tool after decoding its entire argument object.
func toolHandler(run func(context.Context, map[string]any) *mcp.CallToolResult) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args, err := gates.DecodeArguments(req.Params.Arguments)
		if err != nil {
			return errorResult("%s", err), nil
		}
		return run(ctx, args), nil
	}
}

type toolServer interface {
	AddTool(*mcp.Tool, mcp.ToolHandler)
}

func (s *shell) addAppTools(srv toolServer, edits *turnEdits) {
	for _, t := range s.appTools(edits) {
		srv.AddTool(t.tool, toolHandler(func(_ context.Context, args map[string]any) *mcp.CallToolResult { return t.run(args) }))
	}
}

// installApp installs the app in folder and adds what its graph declares, as
// the shell does for its apps as it starts.
func (s *shell) installApp(folder string) (AppInfo, error) {
	if folder == "" || !filepath.IsAbs(folder) {
		return AppInfo{}, errors.New("the folder must be an absolute path")
	}
	return s.addApp(folder, folder, true)
}

// appAPI is what an app's page can use, as app_api tells it.
const appAPI = `A WebApps app is a folder of static files: app.json and index.html, with what the page loads beside it (relative paths):
any framework or library it uses too, copied or built into the folder, so it loads nothing from elsewhere and works offline.
WebApps serves it at an origin of its own, at /apps/<id>/, and opens it with #token=<the app's token> in its address: the
page takes the token from location.hash, keeps it (sessionStorage), and sends it with every call below as
"Authorization: Bearer <token>", to its own origin. Its id is in its address (location.pathname is /apps/<id>/): the
page reads it from there rather than writing it in, so a copy of the app, under an id of its own, works as well. An app
reaches only its own document, turns, folders, connections and calls.

app.json
- id: lowercase letters, digits and dashes. name, version, description. icon: an image file in the folder.
- editable (optional): false when its maker keeps it as it is: it is installed locked, runs only as it came, and is
  updated only from where it came.
- https (optional): [{"name", "method": "GET" | "POST", "url"}]: exact addresses the page may reach, each through
  GET or POST /shell/apps/<id>/https/<name>. The browser blocks direct external requests. Bundle assets
  locally and keep credentials out of the app. Changing these grants requires the owner's review in WebApps.

Its document
- GET /shell/apps/<id>/state: the app's one JSON document (null before the first save), its revision in the ETag header.
- PUT /shell/apps/<id>/state with "If-Match: <that ETag>" and the whole document (JSON, at most 64 MiB): 204 and the
  new ETag, or 412 when another page saved first (read it again and make the change again).

Actions and optional work
- Build ordinary controls that work without assistance. Do not put a provider, prompt, chat, or model selector in the app.
  To offer the same data operations to the owner's sidebar, import { registerActions } from "/.webapps/actions.js".
  Once the controls are ready call registerActions([{name:"add_note", description:"Save a note.", fields:["text"],
  run:async ({text}) => saveNote(text)}]). Reuse the same handlers, validation and permission checks as the controls.
  Register once per page. Names use lowercase letters, digits and underscores and start with a letter. Inputs are strings.
  Return only the data needed for that step. Never offer an approval, evaluation of arbitrary code, credentials or raw storage.
- GET /shell/work returns {available}. Only for work the person chose to send to WebApps, POST /shell/work with
  {"description":text, "context"?:[text], "label"?:text, "destination"?:text, "folder"?:folder ("none" for temporary),
   "thread"?:earlier session in this folder, "resources"?:[tool names], "actions"?:[{"name","description","input":JSON Schema}],
   "keep"?:true to continue when the page closes}. The shell binds the app and selects the runtime. "work-chat" is reserved.
  This returns a Server-Sent Events stream. Requests to services still go through the outbox and inbox.
  Events: turn {turn}, session {session}, activity {text}, tool {name}, call {id, name, arguments}: a function the
  page answers with POST /shell/turns/answer {"id", "result"} or {"id", "error"}; done {ok, text, error?, session?,
  cancelled?}.
- GET /shell/turns?app=<id>: its turns. GET /shell/turns?turn=<turn>&after=<event id>: one's stream again.
  POST /shell/turns/stop {"turn"}.

Its folders
- /shell/folders/<id>/<folder>?op=list|read&path=<path in it> (GET), ?op=write|mkdir&path=… (POST; write's body is
  the file), DELETE: the folder gone.

Its connections: services the person's agent uses as tools, whose keys and sign-in WebApps keeps
- GET /shell/connections?app=<id>: {connections: its own, shared: the person's own and other apps' they let it use on
  their behalf}, each with its tools' names, which a turn's tools name. What a turn sends with a shared one waits for
  the person, whatever the app's own rule for it.
- POST /shell/connections {"app", "id", "kind": "mcp", "url", "title"?}: an MCP server.
- POST /shell/connections/<id>/<connection>/<action>: enable, disable, remove, signin (gives the address to open),
  headers {"headers"}, inputs {"inputs"}.

Optional resources for independent channels within this installation
- GET /shell/apps/<id>/resources returns {resources:[{id,kind,name,target,method?}]} for all its pages.
- POST there with {"kind":"connector","name":"work","target":"books_find"} using an available tool's graphName.
  The returned id selects a private HTTP pool or MCP session on that connector, with its existing permissions and
  account. Bind it in tools as {"name":"books_find","instance":id,"as":"work_find","mode":"ask"}. Use the optional
  alias in graph exports. The same tool may have different aliases for different instances. Omitting instance uses
  this app's default channel.
- Or POST {"kind":"https","name":"work","target":"feedback","method":"POST"} for an exact app.json address.
  Send the id as X-WebApps-Instance on that address's /https request. The header stays in WebApps.
- Up to 64 named instances per app. Names are unique per kind. DELETE /shell/apps/<id>/resources/<instance> to
  cancel and release. A restart, replacement or withdrawn grant ends the affected IDs. Never reuse an old ID.
- For a call with an instance, show its name, keep cards separate by item ID and send the instance and displayed
  digest with the person's decision. A standing approval for an instance ends when it does.

Its calls waiting for the person: a tool's call in "ask" mode waits until the person decides
- GET /boxes: those waiting. POST /boxes/<item>/approve or /reject.`
