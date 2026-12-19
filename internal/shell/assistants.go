package shell

// AI chats: an AI chat in a browser, such as Claude's or ChatGPT's, works with
// the person's apps here as a connector: an MCP server at the shell's
// connector name, reached as remote devices are (the gateway ends its TLS). The person adds one in WebApps and pastes its address in the
// chat; the address carries the chat's key, of which only a hash is kept here.
// Until the person approves it, with the code the chat shows them, it reads
// what an app can use and nothing else. Then it reads and changes only apps
// selected for management, each change a version the person can go back from, as their own chat's
// are. What reaches outside this computer (an app's graph and https), locks,
// rules, remote devices and public names stay the person's alone: no tool
// here touches them.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/textutil"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// assistantPath is where a chat's key is, in its address: /mcp/k/<id>.<secret>.
const assistantPath = "/mcp/k/"

// Assistant is an AI chat the person added.
type Assistant struct {
	ID        string    `json:"id"`
	Label     string    `json:"label"`
	Hash      string    `json:"hash,omitempty"`   // of its secret; the secret is in the chat's address alone
	Client    string    `json:"client,omitempty"` // what it says it is (its User-Agent), as it last asked
	Added     time.Time `json:"added"`
	Seen      time.Time `json:"seen,omitzero"`
	savedSeen time.Time // last value successfully written to state.json
	Asked     bool      `json:"asked,omitempty"` // it asked before it was approved: the chat shows the person its code
	Approved  bool      `json:"approved"`
	Manage    []string  `json:"manage,omitempty"` // the apps whose files and versions it may read and change
	Create    bool      `json:"create,omitempty"` // it may make new apps
	Version   uint64    `json:"version"`
	// ClientID: a chat signed in by OAuth (authserver.go), by its client, with
	// no key in its address: Refresh is its refresh token's hash, Rotated the
	// one before it, used again only by someone who isn't the chat.
	ClientID     string    `json:"clientId,omitempty"`
	Refresh      string    `json:"refresh,omitempty"`
	Rotated      string    `json:"rotated,omitempty"`
	RefreshUntil time.Time `json:"refreshUntil,omitzero"`
}

type assistantKey struct{}

func (rm *remote) isConnector(name string) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	return rm.conn != "" && strings.EqualFold(name, rm.conn)
}

// assistantCode is what the chat shows the person, until they approve it,
// and what they enter here to: so the chat approved is the one in front of
// them, not whoever else got hold of its address.
func (rm *remote) assistantCode(id string) string { return rm.shownCode("assistant", id) }

// assistantOf is the chat whose key the request's path is, nil for none.
func (rm *remote) assistantOf(r *http.Request) *Assistant {
	const lowerHex = "0123456789abcdef"
	key, ok := strings.CutPrefix(r.URL.Path, assistantPath)
	if !ok {
		return nil
	}
	id, secret, ok := strings.Cut(key, ".")
	if !ok || secret == "" || strings.Trim(secret, lowerHex) != "" {
		return nil
	}
	hash := hashOf(secret)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	a := rm.assistants[id]
	if a == nil || subtle.ConstantTimeCompare([]byte(hash), []byte(a.Hash)) != 1 {
		return nil
	}
	cp := *a
	return &cp
}

// serveAssistant is the connector's name: a chat's MCP, by its key or by its
// OAuth token (authserver.go), and that OAuth's own addresses; nothing else.
func (rm *remote) serveAssistant(w http.ResponseWriter, r *http.Request, name string) {
	h := w.Header()
	h.Set("Strict-Transport-Security", "max-age=31536000")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
	h.Set("Cache-Control", "no-store")
	if host, _, _ := strings.Cut(r.Host, ":"); !strings.EqualFold(host, name) {
		http.Error(w, "misdirected", http.StatusMisdirectedRequest)
		return
	}
	// Streamable HTTP requires a 403 for an invalid Origin even before
	// authentication. The OAuth discovery and sign-in routes are separate.
	if (r.URL.Path == oauthResource || strings.HasPrefix(r.URL.Path, assistantPath)) && !originMatchesOrAbsent(r, issuerOf(name)) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	if rm.serveOAuth(w, r, name) {
		return
	}
	a := rm.assistantOf(r)
	if a == nil {
		http.NotFound(w, r) // the same for no key, a wrong one and one removed
		return
	}
	if !rm.dispatchChat(w, r, a.ID) {
		http.NotFound(w, r)
	}
}

// Both public-client OAuth and the original address must resolve the same
// chat-specific server. A removal during authentication grants no session.
func (rm *remote) dispatchChat(w http.ResponseWriter, r *http.Request, id string) bool {
	rm.sawAssistant(id, r.UserAgent())
	rm.mu.Lock()
	handler := rm.aiMCP[id]
	if handler == nil && rm.assistants[id] != nil {
		handler = rm.assistantsMCP()
		rm.aiMCP[id] = handler
	}
	rm.mu.Unlock()
	if handler == nil {
		return false
	}
	handler.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), assistantKey{}, id)))
	return true
}

// assistantsMCP serves each approved chat its own view of the shell.
func (rm *remote) assistantsMCP() http.Handler {
	return gates.StreamableMCP(func(r *http.Request) *mcp.Server {
		id, _ := r.Context().Value(assistantKey{}).(string)
		return rm.assistantServer(id)
	})
}

// sawAssistant keeps when a chat last asked, and what it says it is: on
// disk the first time, when that changes, and hourly.
func (rm *remote) sawAssistant(id, agent string) {
	agent = textutil.Clip(agent, 160)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	a := rm.assistants[id]
	if a == nil {
		return
	}
	now := time.Now()
	save := a.savedSeen.IsZero() || a.Client != agent || now.Sub(a.savedSeen) >= time.Hour
	a.Seen, a.Client = now, agent
	if save {
		if err := rm.saveLocked(); err != nil {
			slog.Warn("AI chats", "err", err)
		}
	}
}

// approved says whether the chat is approved; when not, it is asking, and the
// person sees it ask.
func (rm *remote) approved(id string) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	a := rm.assistants[id]
	if a == nil {
		return false
	}
	if !a.Approved && !a.Asked {
		a.Asked = true
		if err := rm.saveLocked(); err != nil {
			slog.Warn("AI chats", "err", err)
		}
	}
	return a.Approved
}

func (rm *remote) assistantLabel(id string) string {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if a := rm.assistants[id]; a != nil {
		return a.Label
	}
	return "An AI chat"
}

// assistantsViewLocked is the chats as the person's page shows them.
func (rm *remote) assistantsViewLocked() []Assistant {
	out := []Assistant{}
	for _, a := range rm.assistants {
		cp := *a
		cp.Hash, cp.Refresh, cp.Rotated = "", "", ""
		cp.Manage = slices.Clone(a.Manage)
		out = append(out, cp)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Added.Before(out[j].Added) })
	return out
}

// ------------------------------------------------- the person's API ---

func (s *shell) assistantRoutes(mux *http.ServeMux, joined func(http.HandlerFunc) http.HandlerFunc) {
	// A new chat: its address, with its key, is in this answer alone.
	mux.HandleFunc("POST /shell/remote/assistants", joined(func(w http.ResponseWriter, r *http.Request) {
		rm := s.remote
		if conf, _ := rm.confNow(); conf.Zone == "" {
			writeJSON(w, 409, map[string]any{"error": "no zone for random names: webapps-shell remote join -zone DOMAIN"})
			return
		}
		var body struct {
			Label string `json:"label"`
		}
		if !readObject(w, r, 1<<10, &body) {
			return
		}
		label := oneLine(body.Label, 40)
		if label == "" {
			label = "AI chat"
		}
		id, secret := randID()[:16], randID()+randID()
		hash := hashOf(secret)
		rm.mu.Lock()
		var err error
		if rm.conn == "" || !rm.connectorOursLocked(rm.conn) {
			if rm.conn, err = rm.newConnectorLocked(); err != nil { // the connector's random name, made once
				rm.mu.Unlock()
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
		}
		conn := rm.conn
		rm.assistants[id] = &Assistant{ID: id, Version: 1, Label: label, Hash: hash, Added: time.Now()}
		err = rm.saveLocked()
		if err != nil {
			delete(rm.assistants, id)
		}
		rm.mu.Unlock()
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"id": id, "label": label, "url": "https://" + conn + assistantPath + id + "." + secret})
	}))
	mux.HandleFunc("POST /shell/remote/assistants/{a}/approve", joined(s.assistantAccess(true)))
	mux.HandleFunc("POST /shell/remote/assistants/{a}/apps", joined(s.assistantAccess(false)))
	mux.HandleFunc("DELETE /shell/remote/assistants/{a}", joined(func(w http.ResponseWriter, r *http.Request) {
		rm, id := s.remote, r.PathValue("a")
		lockedReply(w, &rm.mu, func() (int, any) {
			if rm.assistants[id] == nil {
				return 404, errors.New("no such AI chat")
			}
			if err := rm.removeChatLocked(id); err != nil {
				return 500, err
			}
			return 204, nil
		})
	}))
}

// The first grant requires the code shown in the chat. Later changes require
// approval and the current version so an old page cannot undo a revocation.
func (s *shell) assistantAccess(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Code    string   `json:"code"`
			Manage  []string `json:"manage"`
			Create  bool     `json:"create"`
			Version uint64   `json:"version"`
		}
		if !readObject(w, r, 1<<16, &body) {
			return
		}
		managed, err := s.selectedApps(body.Manage)
		if err != nil {
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
		rm, id := s.remote, r.PathValue("a")
		lockedReply(w, &rm.mu, func() (int, any) {
			a := rm.assistants[id]
			switch {
			case a == nil:
				return 404, errors.New("no such AI chat")
			case approve && a.Approved:
				return 409, errors.New("already approved")
			case !approve && !a.Approved:
				return 403, errors.New("approve this AI chat first")
			case approve && !sameCode(body.Code, rm.assistantCode(id)):
				return 403, errors.New("that isn't the code the chat shows")
			case body.Version != a.Version:
				return 409, errors.New("the chat's permissions have changed")
			}
			before := *a
			a.Approved, a.Manage, a.Create = true, managed, body.Create
			if !approve {
				a.Version++
			}
			if err := rm.saveLocked(); err != nil {
				if approve {
					*a = before
				} else {
					a.Manage = retainedApps(a.Manage, before.Manage)
					a.Create = a.Create && before.Create
					rm.revokedLocked()
				}
				return 500, err
			}
			if approve {
				return 204, nil
			}
			return 200, map[string]any{"manage": slices.Clone(managed), "create": body.Create, "version": a.Version}
		})
	}
}

// selectedApps is the installed apps of ids, each once, sorted; an id no
// longer installed is left out, so it never keeps a change from being made.
func (s *shell) selectedApps(ids []string) ([]string, error) {
	out := make([]string, 0, len(ids))
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		if !appID.MatchString(id) {
			return nil, errors.New("invalid app id")
		}
		if _, ok := s.verifiedApp(id); !ok {
			continue
		}
		out = append(out, id)
	}
	return out, nil
}

// retainedApps is what of next was in previous too: a change that couldn't
// be saved grants nothing new.
func retainedApps(next, previous []string) []string {
	return slices.DeleteFunc(next, func(id string) bool { return !slices.Contains(previous, id) })
}

// ------------------------------------------------------- its tools ---

const assistantInstructions = `WebApps runs web apps on the person's own computer: each app a folder of static files (app.json, index.html and what it loads), with one JSON document of its data, which is the app's own: you never read or change it. With these tools you make apps and change their files, those the person lets you. Every change you deploy is kept as a version the person can go back to. app_api says what an app's page can use. Use deploy_app to deliver the files locally. Never substitute a hosted page, preview or sharing link. Report success only after the tool confirms it.`

// assistantServer is the chat's MCP server, made as it first asks.
func (rm *remote) assistantServer(id string) *mcp.Server {
	rm.mu.Lock()
	if srv := rm.aiServers[id]; srv != nil {
		rm.mu.Unlock()
		return srv
	}
	srv := mcp.NewServer(&mcp.Implementation{Name: "webapps", Title: "WebApps", Version: graph.Version},
		&mcp.ServerOptions{Instructions: assistantInstructions})
	for _, t := range rm.s.assistantTools(id) {
		srv.AddTool(t.tool, toolHandler(func(_ context.Context, args map[string]any) *mcp.CallToolResult {
			if t.tool.Name != "app_api" && !rm.approved(id) {
				return errorResult("WebApps on %q hasn't approved this chat yet. Ask the person to enter the code %s in WebApps "+
					"(Settings, AI chats) to approve it, then try again.", rm.s.namer.Name(), rm.assistantCode(id))
			}
			switch t.tool.Name {
			case "app_api", "list_apps":
			default:
				app := str(args, "app")
				const denied = "This chat cannot manage that app."
				if app != "" {
					// Check before looking up the app or allocating a lock for
					// an arbitrary ID. A replacement can revoke access while we wait.
					if !rm.canManage(id, app, false) {
						return errorResult(denied)
					}
					access := rm.s.appAccess(app)
					access.RLock()
					defer access.RUnlock()
					if _, ok := rm.s.installed(app); !ok {
						return errorResult(denied)
					}
				}
				if !rm.canManage(id, app, t.tool.Name == "deploy_app") {
					return errorResult(denied)
				}
			}
			return t.run(args)
		}))
	}
	rm.aiServers[id] = srv
	rm.mu.Unlock()
	return srv
}

func (rm *remote) canManage(id, app string, deploy bool) bool {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	a := rm.assistants[id]
	return a != nil && a.Approved && ((app == "" && deploy && a.Create) || (app != "" && slices.Contains(a.Manage, app)))
}

func appProp() map[string]any { return strProp("The app's id, as list_apps says it") }

func objectSchema(props map[string]any, required ...string) map[string]any {
	schema := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		schema["required"] = required
	}
	return schema
}

// assistantTools are what an approved chat may do: the apps, never what is
// the person's alone.
func (s *shell) assistantTools(id string) []appTool {
	ro := &mcp.ToolAnnotations{ReadOnlyHint: true}
	label := func() string { return s.remote.assistantLabel(id) }
	return []appTool{
		{tool: &mcp.Tool{Name: "app_api", Title: "What an app can use", Annotations: ro,
			Description: "What a WebApps app's page can use: app.json, its origin and token, and the API for its document, " +
				"the person's agent, its folders, its connections to services and its calls waiting for the person.",
			InputSchema: objectSchema(map[string]any{})},
			run: func(map[string]any) *mcp.CallToolResult { return textResult(appAPI) }},
		{tool: &mcp.Tool{Name: "list_apps", Title: "Apps this chat may manage", Annotations: ro,
			Description: "List only the apps authorized for this chat, with each app's ID, name, version, description and lock status.",
			InputSchema: objectSchema(map[string]any{})},
			run: func(map[string]any) *mcp.CallToolResult {
				revMu.RLock()
				defer revMu.RUnlock()
				rm := s.remote
				rm.mu.Lock()
				var managed []string
				if a := rm.assistants[id]; a != nil && a.Approved {
					managed = slices.Clone(a.Manage)
				}
				rm.mu.Unlock()
				var b strings.Builder
				for _, app := range s.Apps() {
					if !slices.Contains(managed, app.ID) || !s.activeApp(app.ID) {
						continue
					}
					fmt.Fprintf(&b, "%s: %s %s. %s", app.ID, app.Name, app.Version, app.Description)
					if metaOf(s.data, app.ID).Locked {
						b.WriteString(" (locked: the person keeps it as it is)")
					}
					b.WriteString("\n")
				}
				if b.Len() == 0 {
					return textResult("No apps are available to this chat. In WebApps, open Settings → Other devices → AI chats. " +
						"Select an app under this chat, then retry list_apps. Creating new apps requires separate permission.")
				}
				return textResult(b.String())
			}},
		{tool: readAppDefinition(), run: s.readAppTool},
		{tool: deployAppDefinition(false), run: func(args map[string]any) *mcp.CallToolResult {
			return s.deployTool(appEditor{chat: id}, label(), args)
		}},
		{tool: &mcp.Tool{Name: "app_history", Title: "An app's versions", Annotations: ro,
			Description: "An app's versions, the newest first: each one's revision, when, and what it changed.",
			InputSchema: objectSchema(map[string]any{"app": appProp()}, "app")},
			run: func(args map[string]any) *mcp.CallToolResult { return s.historyTool(args) }},
		{tool: &mcp.Tool{Name: "app_changes", Title: "What a version changed", Annotations: ro,
			Description: "What one of an app's versions changed in its files, as diffs.",
			InputSchema: objectSchema(map[string]any{"app": appProp(), "revision": strProp("The revision, as app_history says it")}, "app", "revision")},
			run: func(args map[string]any) *mcp.CallToolResult { return s.changesTool(args) }},
		{tool: &mcp.Tool{Name: "restore_version", Title: "Go back to a version",
			Description: "Put an app's files back as one of its versions had them, as a new version: nothing after it is lost.",
			InputSchema: objectSchema(map[string]any{"app": appProp(), "revision": strProp("The revision, as app_history says it")}, "app", "revision")},
			run: func(args map[string]any) *mcp.CallToolResult { return s.restoreTool(id, label(), args) }},
	}
}

func readAppDefinition() *mcp.Tool {
	return &mcp.Tool{Name: "read_app", Title: "Read an app's files", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true},
		Description: "An app's files: without path, each file's path and size; with path, that file's text.",
		InputSchema: objectSchema(map[string]any{"app": appProp(), "path": strProp("A file's path in the app, as the list says it")}, "app")}
}

func deployAppDefinition(canReviewNetwork bool) *mcp.Tool {
	network := "Keep https grants unchanged."
	if canReviewNetwork {
		network = "To change https grants, include the exact HTTPS URLs and GET or POST methods in app.json. WebApps asks the owner for approval before saving."
	}
	return &mcp.Tool{Name: "deploy_app", Title: "Change or make an app",
		Description: "Write files to an app and keep the result as a new version, which the person can go back from. " +
			"Give app to change an installed one, or name alone to make a new one (WebApps gives it its id). files are written " +
			"whole, each by its path in the app (app.json, index.html, and what it loads beside it); remove deletes files. " +
			"Keep graph and localTools in app.json unchanged. " + network,
		InputSchema: objectSchema(map[string]any{
			"app":  appProp(),
			"name": strProp("For a new app: its name"),
			"files": map[string]any{"type": "array", "description": "Files to write, whole", "items": objectSchema(map[string]any{
				"path": strProp("Its path in the app, such as index.html or js/app.js"),
				"text": strProp("Its whole content"),
			}, "path", "text")},
			"remove": map[string]any{"type": "array", "description": "Paths of files to delete", "items": map[string]any{"type": "string"}},
			"note":   strProp("What changed, in a few words, for the person's list of versions"),
		})}
}

func str(args map[string]any, key string) string {
	v, _ := args[key].(string)
	return strings.TrimSpace(v)
}

// appArg is the installed app args names, or why not.
func (s *shell) appArg(args map[string]any) (AppInfo, *mcp.CallToolResult) {
	id := str(args, "app")
	app, ok := s.verifiedApp(id)
	if !ok {
		return app, errorResult("No app %q: list_apps says which there are.", id)
	}
	return app, nil
}

// inApp is p as a path in an app's folder, or why it isn't one.
func inApp(p string) (string, error) {
	clean := filepath.ToSlash(p)
	if !fs.ValidPath(clean) || dotted(clean) || strings.ContainsAny(clean, "\\:\x00") || !filepath.IsLocal(p) {
		return "", fmt.Errorf("%q is no file's path in the app", p)
	}
	return filepath.FromSlash(clean), nil
}

func (s *shell) readAppTool(args map[string]any) *mcp.CallToolResult {
	app, bad := s.appArg(args)
	if bad != nil {
		return bad
	}
	dir := appDir(s.data, app.ID)
	if p := str(args, "path"); p != "" {
		rel, err := inApp(p)
		if err != nil {
			return errorResult("No file %q in %s.", p, app.ID)
		}
		b, err := readAppFile(dir, filepath.ToSlash(rel))
		if err != nil {
			return errorResult("No file %q in %s.", p, app.ID)
		}
		if metaOf(s.data, app.ID).Locked {
			digest := sha256.Sum256(b)
			if hex.EncodeToString(digest[:]) != readSums(s.data, app.ID)[filepath.ToSlash(rel)] {
				return errorResult("App files changed.")
			}
		}
		if !utf8.Valid(b) || bytes.IndexByte(b, 0) >= 0 {
			return textResult(fmt.Sprintf("%s is binary, %d bytes.", p, len(b)))
		}
		return textResult(string(b))
	}
	root, err := confinedRoot(dir)
	if err != nil {
		return errorResult("App files unavailable.")
	}
	defer func() { _ = root.Close() }()
	var out strings.Builder
	_ = fs.WalkDir(root.FS(), ".", func(rel string, d fs.DirEntry, err error) error {
		if err == nil && rel != "." && strings.HasPrefix(d.Name(), ".") && d.IsDir() {
			return filepath.SkipDir
		}
		if err != nil || !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") {
			return nil //nolint:nilerr // what can't be read isn't listed
		}
		if info, err := d.Info(); err == nil {
			fmt.Fprintf(&out, "%s (%d bytes)\n", rel, info.Size())
		}
		return nil
	})
	return textResult(out.String())
}

type deployFile struct {
	Path string `json:"path"`
	Text string `json:"text"`
}

// Creator's file editor, an approved remote chat and a live local turn use the same transaction.
// Neither a missing chat identifier nor an untrusted tool argument grants local access.
type appEditor struct {
	owner    *sourceVersion
	chat     string
	local    *turnEdits
	approved *networkChange
}

func (s *shell) deployTool(editor appEditor, who string, args map[string]any) *mcp.CallToolResult {
	files, remove, err := decodeEdits(args)
	if err != nil {
		return errorResult("%s", err)
	}
	id := str(args, "app")
	made := id == ""
	if made {
		id = str(args, "name")
		if id == "" {
			return errorResult("Give app to change an existing app or name to make one.")
		}
	}
	note := str(args, "note")
	if note == "" {
		note = "changed it"
	}
	save := func() (AppInfo, string, error) {
		message := who + ": " + note
		app, rev, err := s.deploy(editor, id, made, files, remove, message)
		// Wait outside the turn and revision locks, then repeat all identity,
		// installation, fingerprint and permission checks before publishing.
		var change *networkChange
		if errors.As(err, &change) && editor.local != nil && editor.local.review != nil && editor.local.review(change) {
			editor.approved = change
			return s.deploy(editor, id, made, files, remove, message)
		}
		return app, rev, err
	}
	if local := editor.local; local != nil {
		if made && !slices.ContainsFunc(files, func(f deployFile) bool { return f.Path == "index.html" && strings.TrimSpace(f.Text) != "" }) {
			return errorResult("Include a complete index.html for the new app.")
		}
		if local.turn.spec.Make != "" {
			return local.queue(s, id, made, save)
		}
	}
	app, rev, err := save()
	if err != nil {
		return errorResult("%s", err.Error())
	}
	if rev == "" {
		return textResult(fmt.Sprintf("%s (%s): nothing changed.", app.Name, app.ID))
	}
	s.storage.changed(app.ID)
	s.note(activity{Kind: "app", App: app.ID, Text: fmt.Sprintf("%s changed %s: %s", who, app.Name, note)})
	if editor.local != nil {
		return textResult(fmt.Sprintf("Saved %s (%s) in WebApps. Revision %s.", app.Name, app.ID, rev))
	}
	return textResult(fmt.Sprintf("Deployed %s (%s) as version %s. The person sees it the next time they open or reload the app.", app.Name, app.ID, rev))
}

func editAppFiles(tmp string, files []deployFile, remove []string) error {
	root, err := confinedRoot(tmp)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, p := range remove {
		rel, err := inApp(p)
		if err != nil {
			return err
		}
		if err := root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	for _, f := range files {
		rel, err := inApp(f.Path)
		if err != nil {
			return err
		}
		if err := root.MkdirAll(filepath.Dir(rel), 0o755); err != nil {
			return err
		}
		if err := root.WriteFile(rel, []byte(f.Text), 0o644); err != nil {
			return err
		}
	}
	// Check the whole staged tree, including expanded size, entry count
	// and the exact spelling left by case-insensitive file systems.
	sums, err := scanPackage(root, nil)
	if err != nil {
		return err
	}
	for _, file := range files {
		if _, ok := sums[file.Path]; !ok {
			return errors.New("use the exact file name")
		}
	}
	return nil
}

// deploy writes files to app id and removes remove, as one new revision:
// all of it, or nothing when the app it makes isn't one, or reaches outside
// the computer otherwise than it did.
func (s *shell) deploy(editor appEditor, id string, made bool, files []deployFile, remove []string, message string) (AppInfo, string, error) {
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	local := editor.local
	if local != nil {
		t := local.turn
		if t.spec.App != "shell" || s.turns.byID[t.ID] != t || t.ended() {
			return AppInfo{}, "", errors.New("this editor is no longer active")
		}
	}
	if s.turns.makingLocked(id) && (local == nil || local.turn.spec.Make != id || made) {
		return AppInfo{}, "", errBusy
	}
	revMu.Lock()
	defer revMu.Unlock()
	if local != nil {
		if err := local.check(s, id, made); err != nil {
			return AppInfo{}, "", err
		}
	}
	if v := editor.owner; v != nil {
		if made || v.installation != metaOf(s.data, id).Installation || len(v.fingerprint) != 64 {
			return AppInfo{}, "", errSourceChanged
		}
		version, paths := s.sourceSnapshot(id)
		if version != v.fingerprint {
			return AppInfo{}, "", errSourceChanged
		}
		for _, name := range remove {
			if paths[name] == "" {
				return AppInfo{}, "", errSourceChanged
			}
		}
	}
	work, err := os.MkdirTemp(s.data, ".deploying-")
	if err != nil {
		return AppInfo{}, "", err
	}
	defer func() { _ = os.RemoveAll(work) }()
	var before AppInfo
	var initial string
	if made {
		name := id
		id, err = freeID(s.data, slug(name))
		if err != nil {
			return before, "", err
		}
		before, err = prepareApp(work, id, name)
		if err == nil {
			initial, err = commitLocked(work, id, "Made "+before.Name)
		}
	} else {
		var ok bool
		before, ok = s.verifiedApp(id)
		if !ok {
			return before, "", fmt.Errorf("no app %q: list_apps says which there are", id)
		}
		if metaOf(s.data, id).Locked {
			return before, "", errLocked
		}
		err = copyTree(appDir(s.data, id), appDir(work, id))
	}
	if err != nil {
		return before, "", err
	}
	tmp := appDir(work, id)
	fail := func(err error) (AppInfo, string, error) { return before, "", err }
	if err := editAppFiles(tmp, files, remove); err != nil {
		return fail(err)
	}
	after, err := readApp(tmp)
	if made && err == nil && after.ID != id { // a new app keeps the id WebApps gave it
		if err = rewriteManifest(tmp, id, after.Name); err == nil {
			after, err = readApp(tmp)
		}
	}
	switch {
	case err != nil:
		return fail(fmt.Errorf("its app.json: %w", err))
	case after.ID != id:
		return fail(fmt.Errorf("app.json's id stays %q", id))
	case after.Editable != nil && !*after.Editable:
		return fail(errMakerLocked)
	case editor.approved != nil && (editor.approved.app != id || editor.approved.manifest != after.manifestSum):
		return fail(errNewReach)
	case !sameReach(before, after):
		if editor.owner == nil && (local == nil || local.review == nil) {
			return fail(errNewReach)
		}
		change, reviewErr := networkReview(before, after)
		if reviewErr != nil {
			return fail(reviewErr)
		}
		if editor.approved == nil {
			return fail(change)
		}
	}
	if err := s.validateAppGraph(after); err != nil {
		return fail(err)
	}
	if err := entryPage(tmp); err != nil {
		return fail(err)
	}
	incoming := []string{tmp}
	if made {
		if err := os.MkdirAll(filepath.Join(s.data, "revisions"), 0700); err != nil {
			return fail(err)
		}
		incoming = append(incoming, "", "", revDir(work, id))
	}
	rm := s.remote
	var a *Assistant
	var previous Assistant
	if local == nil && editor.owner == nil {
		if rm == nil || editor.chat == "" {
			return fail(errors.New("approval was revoked"))
		}
		rm.mu.Lock()
		defer rm.mu.Unlock()
		a = rm.assistants[editor.chat]
		if a == nil || !a.Approved || (made && !a.Create) || (!made && !slices.Contains(a.Manage, id)) {
			return fail(errors.New("approval was revoked"))
		}
		previous = *a
	}
	if !made {
		if _, err := commitLocked(s.data, id, "Before deployment"); err != nil {
			return fail(err)
		}
	}
	var rev string
	err = replaceAll(s.data, id, incoming, func() error {
		var e error
		rev, e = commitLocked(s.data, id, message)
		if e != nil {
			return e
		}
		if made {
			if e := recordLocalApp(s.data, id, ""); e != nil {
				return e
			}
		}
		if editor.approved != nil {
			if e := approveReach(s.data, after); e != nil {
				return e
			}
		}
		if made && a != nil {
			a.Manage = append(slices.Clone(a.Manage), id)
			a.Version++
			if e := rm.saveLocked(); e != nil {
				return e
			}
		}
		// Edits cannot change the graph. Retain existing live registrations.
		return nil
	})
	if err != nil {
		if made && a != nil && a.Version != previous.Version {
			*a = previous
			err = errors.Join(err, rm.saveLocked())
		}
		return fail(err)
	}
	if rev == "" {
		rev = initial // A new app can be identical to the starter files.
	}
	if editor.approved != nil {
		s.retirePageChannels(after)
	}
	s.published(id, rev, nil)
	if local != nil && rev != "" {
		local.savedApp, local.savedBuild = id, s.appAccess(id).build
		delete(local.seen, id)
	}
	return after, rev, nil
}

// sameReach says whether two apps reach the same outside the computer.
func sameReach(a, b AppInfo) bool {
	if a.LocalTools != b.LocalTools {
		return false
	}
	if a.Graph != nil && b.Graph != nil {
		for name, c := range a.Graph.Clients {
			other := b.Graph.Clients[name]
			if c == nil || other == nil || c.ConfigDigest() != other.ConfigDigest() {
				return false
			}
		}
	}
	ga, _ := json.Marshal(a.Graph)
	gb, _ := json.Marshal(b.Graph)
	ha, _ := json.Marshal(a.HTTPS)
	hb, _ := json.Marshal(b.HTTPS)
	return bytes.Equal(ga, gb) && bytes.Equal(ha, hb)
}

func (s *shell) historyTool(args map[string]any) *mcp.CallToolResult {
	app, bad := s.appArg(args)
	if bad != nil {
		return bad
	}
	list, err := revisions(s.data, app.ID, 50)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	var out strings.Builder
	for _, r := range list {
		fmt.Fprintf(&out, "%s  %s  %s (%d files, +%d -%d)\n", r.Hash, r.At.Format(time.RFC3339), textutil.FirstLine(r.Message), r.Files, r.Added, r.Removed)
	}
	return textResult(out.String())
}

func (s *shell) changesTool(args map[string]any) *mcp.CallToolResult {
	app, bad := s.appArg(args)
	if bad != nil {
		return bad
	}
	files, err := changes(s.data, app.ID, str(args, "revision"))
	if err != nil {
		return errorResult("%s", err.Error())
	}
	var out strings.Builder
	for _, f := range files {
		fmt.Fprintf(&out, "%s %s (+%d -%d)\n%s\n", f.Status, f.Path, f.Added, f.Removed, f.Patch)
	}
	return textResult(out.String())
}

func (s *shell) restoreTool(chatID, who string, args map[string]any) *mcp.CallToolResult {
	app, bad := s.appArg(args)
	if bad != nil {
		return bad
	}
	if metaOf(s.data, app.ID).Locked {
		return errorResult("%s", errLocked.Error())
	}
	s.turns.mu.Lock()
	if s.turns.makingLocked(app.ID) {
		s.turns.mu.Unlock()
		return errorResult("%s", errBusy)
	}
	rev, err := restoreRevision(s.data, app.ID, str(args, "revision"), s, func(candidate AppInfo) error {
		current, ok := s.verifiedApp(app.ID)
		if !ok || metaOf(s.data, app.ID).Locked {
			return errLocked
		}
		if !sameReach(current, candidate) {
			return errors.New("only the person may change what the app reaches")
		}
		if !s.remote.canManage(chatID, app.ID, false) {
			return errors.New("approval was revoked")
		}
		return s.validateAppGraph(candidate)
	})
	s.turns.mu.Unlock()
	if err != nil {
		return errorResult("%s", err.Error())
	}
	s.note(activity{Kind: "app", App: app.ID, Text: fmt.Sprintf("%s took %s back to an earlier version", who, app.Name)})
	s.storage.changed(app.ID)
	return textResult(fmt.Sprintf("%s is back as that version had it, as version %s. The person sees it the next time they open or reload the app.", app.Name, rev))
}

// Even an MCP client that bypasses schema validation must supply every
// file's text explicitly. A legitimate empty string is a valid edit.
func decodeEdits(args map[string]any) ([]deployFile, []string, error) {
	invalid := errors.New("give files with string paths and text, or paths to remove")
	raw, err := json.Marshal(args)
	var input struct {
		App    *string
		Name   *string
		Note   *string
		Files  []struct{ Path, Text *string }
		Remove []string
	}
	if err != nil || len(raw) > maxPackage {
		return nil, nil, invalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&input) != nil || len(input.Files)+len(input.Remove) == 0 || len(input.Files)+len(input.Remove) > maxAppEntries {
		return nil, nil, invalid
	}
	for key, v := range args {
		switch key {
		case "app", "name", "note", "files", "remove":
		default:
			return nil, nil, invalid
		}
		if v == nil {
			return nil, nil, invalid
		}
	}
	var files []deployFile
	seen := map[string]bool{}
	check := func(p string) bool {
		name, e := inApp(p)
		if e != nil || seen[name] {
			return false
		}
		seen[name] = true
		return true
	}
	for _, f := range input.Files {
		if f.Path == nil || f.Text == nil || !check(*f.Path) {
			return nil, nil, invalid
		}
		files = append(files, deployFile{Path: *f.Path, Text: *f.Text})
	}
	for _, p := range input.Remove {
		if !check(p) {
			return nil, nil, invalid
		}
	}
	return files, input.Remove, nil
}
