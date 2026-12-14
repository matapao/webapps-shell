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

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type appTool struct {
	tool *mcp.Tool
	run  func(args map[string]any) *mcp.CallToolResult
}

// appTools are the shell's own tools: an app installed from a folder, the apps
// installed, and the connectors (connectors.go).
func (s *shell) appTools() []appTool {
	return append([]appTool{
		{
			tool: &mcp.Tool{Name: "install_app", Title: "Install an app",
				Description: "Install a web app in WebApps from a folder on this computer, or update the one installed with its id. " +
					"The folder holds app.json and the app's page, index.html, with what the page loads beside it (relative paths): " +
					"any framework or library it uses too, so it works offline. " +
					`app.json: {"id": lowercase letters, digits and dashes, "name", "version", "description", "icon": an image file in the folder}. ` +
					"WebApps serves the folder as the app's own site, and its icon shows on the WebApps home.",
				InputSchema: map[string]any{"type": "object", "properties": map[string]any{
					"folder": strProp("The app's folder: an absolute path"),
				}, "required": []string{"folder"}}},
			run: func(args map[string]any) *mcp.CallToolResult {
				folder, _ := args["folder"].(string)
				app, err := s.installApp(folder)
				if err != nil {
					return errorResult("%s", err.Error())
				}
				return textResult(fmt.Sprintf("Installed %s %s (%s). It is on the WebApps home now.", app.Name, app.Version, app.ID))
			},
		},
		{
			tool: &mcp.Tool{Name: "app_api", Title: "What an app can use", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
				Description: "What a WebApps app's page can use: app.json, its origin and token, and the API for its document, " +
					"the person's agent, its folders, its connections to services and its calls waiting for the person.",
				InputSchema: map[string]any{"type": "object"}},
			run: func(map[string]any) *mcp.CallToolResult { return textResult(appAPI) },
		},
		{
			tool: &mcp.Tool{Name: "list_apps", Title: "The installed apps", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
				Description: "The web apps installed in WebApps: each one's id, name, version and description.",
				InputSchema: map[string]any{"type": "object"}},
			run: func(map[string]any) *mcp.CallToolResult {
				out := ""
				for _, app := range s.Apps() {
					out += fmt.Sprintf("%s: %s %s. %s\n", app.ID, app.Name, app.Version, app.Description)
				}
				if out == "" {
					out = "No apps are installed."
				}
				return textResult(out)
			},
		},
	}, s.connectorTools()...)
}

// addAppTools adds the shell's own tools to an MCP server.
func (s *shell) addAppTools(srv interface {
	AddTool(*mcp.Tool, mcp.ToolHandler)
},
) {
	for _, t := range s.appTools() {
		srv.AddTool(t.tool, func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return t.run(argsOf(req.Params.Arguments)), nil
		})
	}
}

// installApp installs the app in folder and adds what its graph declares, as
// the shell does for its apps as it starts.
func (s *shell) installApp(folder string) (AppInfo, error) {
	if folder == "" || !filepath.IsAbs(folder) {
		return AppInfo{}, errors.New("the folder must be an absolute path")
	}
	if have, err := readApp(folder); err == nil {
		if err := replaceable(s.data, have.ID, nil); err != nil {
			return have, err
		}
		// A folder here in place of an app from elsewhere: that one starts over (reset.go).
		if _, ok := s.installed(have.ID); ok && !same(folder, appDir(s.data, have.ID)) && metaOf(s.data, have.ID).Source != nil {
			if err := s.resetApp(have.ID); err != nil {
				return have, err
			}
		}
	}
	return s.addApp(folder, folder)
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
  GET or POST /shell/apps/<id>/https/<name>.

Its document
- GET /shell/apps/<id>/state: the app's one JSON document (null before the first save), its revision in the ETag header.
- PUT /shell/apps/<id>/state with "If-Match: <that ETag>" and the whole document (JSON, at most 64 MiB): 204 and the
  new ETag, or 412 when another page saved first (read it again and make the change again).

The person's agent (Claude Code or Codex, as the person set it up)
- GET /shell/runtimes: which agents are installed and signed in.
- POST /shell/turns, a Server-Sent Events stream: {"app": <id>, "runtime": "claude-code" | "codex", "prompt",
  "instructions"?: [text], "folder"?: one of the app's folders, where it works ("none": a scratch folder),
  "session"?: to go on from an earlier turn, "model"?, "tools"?: [a tool's name, or {"name", "mode": "on" | "ask"}],
  "functions"?: [{"name", "description", "input": JSON Schema}] the page answers, "keep"?: true to go on when the
  page closes}.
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

Its calls waiting for the person: a tool's call in "ask" mode waits until the person decides
- GET /boxes: those waiting. POST /boxes/<item>/approve or /reject.`
