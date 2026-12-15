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
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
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
func (rm *remote) assistantCode(id string) string {
	m := hmac.New(sha256.New, []byte(rm.s.token))
	m.Write([]byte("assistant:" + id))
	n := binary.BigEndian.Uint32(m.Sum(nil)) % 1_000_000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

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
	sum := sha256.Sum256([]byte(secret))
	rm.mu.Lock()
	defer rm.mu.Unlock()
	a := rm.assistants[id]
	if a == nil || subtle.ConstantTimeCompare([]byte(hex.EncodeToString(sum[:])), []byte(a.Hash)) != 1 {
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

// assistantsMCP serves each chat its own MCP server: the stateless revision
// to a client that declares 2026-07-28, sessions to the others, as /mcp does.
func (rm *remote) assistantsMCP() http.Handler {
	getServer := func(r *http.Request) *mcp.Server {
		id, _ := r.Context().Value(assistantKey{}).(string)
		return rm.assistantServer(id)
	}
	stateless := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{Stateless: true})
	// A session no request came for in an hour goes, so none is kept for
	// ever; its chat starts a new one, as MCP says it does.
	sessions := mcp.NewStreamableHTTPHandler(getServer, &mcp.StreamableHTTPOptions{SessionTimeout: time.Hour})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Mcp-Protocol-Version") >= "2026-07-28" || r.Header.Get("Mcp-Method") != "" {
			stateless.ServeHTTP(w, r)
			return
		}
		sessions.ServeHTTP(w, r)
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
		sum := sha256.Sum256([]byte(secret))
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
		rm.assistants[id] = &Assistant{ID: id, Version: 1, Label: label, Hash: hex.EncodeToString(sum[:]), Added: time.Now()}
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
		digits := strings.Join(strings.Fields(body.Code), "")
		lockedReply(w, &rm.mu, func() (int, any) {
			a := rm.assistants[id]
			switch {
			case a == nil:
				return 404, errors.New("no such AI chat")
			case approve && a.Approved:
				return 409, errors.New("already approved")
			case !approve && !a.Approved:
				return 403, errors.New("approve this AI chat first")
			case approve && subtle.ConstantTimeCompare([]byte(digits), []byte(strings.ReplaceAll(rm.assistantCode(id), " ", ""))) != 1:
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

const assistantInstructions = `WebApps runs web apps on the person's own computer: each app a folder of static files (app.json, index.html and what it loads), with one JSON document of its data, which is the app's own: you never read or change it. With these tools you make apps and change their files, those the person lets you. Every change you deploy is kept as a version the person can go back to. app_api says what an app's page can use. The person sees an app in WebApps on their computer, and sees a deployed change the next time they open or reload the app: nothing more is needed from you.`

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
				if app != "" {
					if _, ok := rm.s.installed(app); !ok {
						return errorResult("No such app.")
					}
					access := rm.s.appAccess(app)
					access.RLock()
					defer access.RUnlock()
				}
				if !rm.canManage(id, app, t.tool.Name == "deploy_app") {
					return errorResult("The person hasn't allowed this chat to manage that app.")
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
		{tool: &mcp.Tool{Name: "list_apps", Title: "The person's apps", Annotations: ro,
			Description: "The web apps installed in WebApps: each one's id, name, version and description, and whether it is locked.",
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
					return textResult("No apps are available to manage.")
				}
				return textResult(b.String())
			}},
		{tool: &mcp.Tool{Name: "read_app", Title: "Read an app's files", Annotations: ro,
			Description: "An app's files: without path, each file's path and size; with path, that file's text.",
			InputSchema: objectSchema(map[string]any{"app": appProp(), "path": strProp("A file's path in the app, as the list says it")}, "app")},
			run: func(args map[string]any) *mcp.CallToolResult { return s.readAppTool(args) }},
		{tool: &mcp.Tool{Name: "deploy_app", Title: "Change or make an app",
			Description: "Write files to an app and keep the result as a new version, which the person can go back from. " +
				"Give app to change an installed one, or name alone to make a new one (WebApps gives it its id). files are written " +
				"whole, each by its path in the app (app.json, index.html, and what it loads beside it); remove deletes files. " +
				"An app's graph and https in app.json, what it reaches outside the computer, stay as they are: only the person changes them.",
			InputSchema: objectSchema(map[string]any{
				"app":  appProp(),
				"name": strProp("For a new app: its name"),
				"files": map[string]any{"type": "array", "description": "Files to write, whole", "items": objectSchema(map[string]any{
					"path": strProp("Its path in the app, such as index.html or js/app.js"),
					"text": strProp("Its whole content"),
				}, "path", "text")},
				"remove": map[string]any{"type": "array", "description": "Paths of files to delete", "items": map[string]any{"type": "string"}},
				"note":   strProp("What changed, in a few words, for the person's list of versions"),
			})},
			run: func(args map[string]any) *mcp.CallToolResult { return s.deployTool(id, label(), args) }},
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

func (s *shell) deployTool(chatID, who string, args map[string]any) *mcp.CallToolResult {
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
	app, rev, err := s.deploy(chatID, id, made, files, remove, who+": "+note)
	if err != nil {
		return errorResult("%s", err.Error())
	}
	id = app.ID
	s.storage.changed(id)
	s.note(activity{Kind: "app", App: id, Text: fmt.Sprintf("%s changed %s: %s", who, app.Name, note)})
	if rev == "" {
		return textResult(fmt.Sprintf("%s (%s): nothing changed.", app.Name, app.ID))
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
	return nil
}

// deploy writes files to app id and removes remove, as one new revision:
// all of it, or nothing when the app it makes isn't one, or reaches outside
// the computer otherwise than it did.
func (s *shell) deploy(chatID, id string, made bool, files []deployFile, remove []string, message string) (AppInfo, string, error) {
	s.turns.mu.Lock()
	defer s.turns.mu.Unlock()
	if s.turns.busyLocked("shell", "make:"+id) {
		return AppInfo{}, "", errBusy
	}
	revMu.Lock()
	defer revMu.Unlock()
	work, err := os.MkdirTemp(s.data, ".deploying-")
	if err != nil {
		return AppInfo{}, "", err
	}
	defer func() { _ = os.RemoveAll(work) }()
	var before AppInfo
	if made {
		name := id
		id, err = freeID(s.data, slug(name))
		if err != nil {
			return before, "", err
		}
		before, err = prepareApp(work, id, name)
		if err == nil {
			_, err = commitLocked(work, id, "Made "+before.Name)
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
	case !sameReach(before, after):
		return fail(errors.New("what the app reaches outside the computer (graph and https in app.json) is the person's to change, in WebApps"))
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
	rm.mu.Lock()
	defer rm.mu.Unlock()
	a := rm.assistants[chatID]
	if a == nil || !a.Approved || (made && !a.Create) || (!made && !slices.Contains(a.Manage, id)) {
		return fail(errors.New("approval was revoked"))
	}
	if !made {
		if _, err := commitLocked(s.data, id, "Before deployment"); err != nil {
			return fail(err)
		}
	}
	previous := *a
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
		if made && a.Version != previous.Version {
			*a = previous
			err = errors.Join(err, rm.saveLocked())
		}
		return fail(err)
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
	if s.turns.busyLocked("shell", "make:"+app.ID) {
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
