package shell

// The shell's own tools, for the person's own agents: the shell's chat, and a
// Claude Code or Codex the person adds the shell to as an MCP server (/mcp).
// With them an agent puts an app it made among the person's apps, where its
// icon shows on the shell's home.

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

// appTools are the shell's own tools: an app installed from a folder, and the
// apps installed.
func (s *shell) appTools() []appTool {
	return []appTool{
		{
			tool: &mcp.Tool{Name: "install_app", Title: "Install an app",
				Description: "Install a web app in WebApps from a folder on this computer, or update the one installed with its id. " +
					"The folder holds app.json and the app's page, index.html, with what the page loads beside it (relative paths). " +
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
	}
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
	app, err := Install(s.data, filepath.Clean(folder))
	if err != nil {
		return app, err
	}
	s.note(activity{Kind: "app", App: app.ID, Text: fmt.Sprintf("Installed %s %s from %s", app.Name, app.Version, folder)})
	if err := s.placeApp(app); err != nil {
		s.note(activity{Kind: "turn", App: app.ID, Text: "Its graph couldn't be added: " + err.Error()})
	}
	return app, nil
}
