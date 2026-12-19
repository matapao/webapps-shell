package shell

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matapao/indre/transport"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// addAssistant adds an AI chat, as the person does in WebApps, and says its
// id and address.
func (r *remoteEnv) addAssistant(label string) (id, address string) {
	r.t.Helper()
	res, b := r.do("POST", "/shell/remote/assistants", `{"label":"`+label+`"}`, nil)
	var got struct{ ID, URL string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil || !strings.HasPrefix(got.URL, "https://"+aiName+assistantPath+got.ID+".") {
		r.t.Fatalf("an AI chat: %d %s", res.StatusCode, b)
	}
	return got.ID, got.URL
}

// chat is an AI chat's MCP client at address, as a chat in a browser connects.
func (r *remoteEnv) chat(address string) *mcp.ClientSession {
	r.t.Helper()
	c := mcp.NewClient(&mcp.Implementation{Name: "a-chat", Version: "1"}, nil)
	cs, err := c.Connect(r.t.Context(), &mcp.StreamableClientTransport{Endpoint: address, HTTPClient: r.device, MaxRetries: -1}, nil)
	if err != nil {
		r.t.Fatalf("connect: %v", err)
	}
	r.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// call is a tool's result as text, and whether it was an error.
func call(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) (string, bool) {
	t.Helper()
	if args == nil {
		args = map[string]any{}
	}
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	var out strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			out.WriteString(tc.Text)
		}
	}
	return out.String(), res.IsError
}

// An AI chat reaches the shell at the connector's name with its key alone;
// until the person approves it with the code it shows, it reads what an app
// can use and nothing else; then it changes apps, each change a version, and
// never what reaches outside the computer or a locked app. Removed, its
// address answers nothing.
func TestAssistant(t *testing.T) {
	r := newRemote(t)
	at := func(method, address, host string) int {
		req, _ := http.NewRequestWithContext(t.Context(), method, address, strings.NewReader(`{}`))
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		res, err := r.device.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}

	id, address := r.addAssistant("Claude")
	// No key, a wrong one, or another name in Host: nothing.
	// /mcp itself is the MCP server for chats signed in by OAuth: without a
	// token, it says where to sign in (authserver_test.go).
	for _, p := range []string{"/", "/mcp/", assistantPath + id + ".00", assistantPath + id + "." + strings.Repeat("0", 64)} {
		if st := at("POST", "https://"+aiName+p, aiName); st != 404 {
			t.Errorf("%s: %d, want 404", p, st)
		}
	}
	if st := at("POST", address, remoteName); st != http.StatusMisdirectedRequest {
		t.Errorf("another Host: %d", st)
	}

	cs := r.chat(address)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tl := range tools.Tools {
		names[tl.Name] = true
		if tl.Name == "list_apps" && !strings.Contains(tl.Title, "this chat") {
			t.Errorf("app list title omits its scope: %q", tl.Title)
		}
		if b, err := json.Marshal(tl.InputSchema); err != nil || strings.Contains(string(b), `"required":null`) {
			t.Errorf("invalid required field for %s", tl.Name)
		}
	}
	for _, want := range []string{"app_api", "list_apps", "read_app", "deploy_app", "app_history", "app_changes", "restore_version"} {
		if !names[want] {
			t.Errorf("no tool %s", want)
		}
	}
	if names["install_app"] || names["graph_run"] || names["get_state"] || names["put_state"] {
		t.Errorf("a tool beyond the apps: %v", names)
	}

	// Before the person approves it: what an app can use, and the code to approve it with.
	if text, bad := call(t, cs, "app_api", nil); bad || !strings.Contains(text, "app.json") {
		t.Fatalf("app_api: %v %s", bad, text)
	}
	code := r.s.remote.assistantCode(id)
	if text, bad := call(t, cs, "list_apps", nil); !bad || !strings.Contains(text, code) {
		t.Fatalf("before approval: %v %s", bad, text)
	}
	view, _ := r.s.remoteView()
	if as, _ := view["assistants"].([]Assistant); len(as) != 1 || !as[0].Asked || as[0].Approved || as[0].Hash != "" || as[0].Seen.IsZero() {
		t.Fatalf("the person sees: %+v", view["assistants"])
	}
	if res, _ := r.do("POST", "/shell/remote/assistants/"+id+"/approve", `{"code":"invalid"}`, nil); res.StatusCode != 403 {
		t.Fatalf("a wrong code approved it: %d", res.StatusCode)
	}
	if res, b := r.do("POST", "/shell/remote/assistants/"+id+"/approve", `{"version":1,"code":"`+code+`","manage":["demo"],"create":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("approve: %d %s", res.StatusCode, b)
	}

	// Approved: the apps.
	if text, bad := call(t, cs, "list_apps", nil); bad || !strings.Contains(text, "demo:") || strings.Contains(text, "other:") {
		t.Fatalf("list_apps: %v %s", bad, text)
	}
	for _, name := range []string{"read_app", "app_history"} {
		if _, bad := call(t, cs, name, map[string]any{"app": "other"}); !bad {
			t.Fatalf("%s reached unselected app", name)
		}
	}
	text, bad := call(t, cs, "deploy_app", map[string]any{"name": "To-do", "note": "a list",
		"files": []map[string]any{{"path": "index.html", "text": "<h1>To-do</h1>"}, {"path": "js/app.js", "text": "// app"}}})
	if bad || !strings.Contains(text, "(to-do)") {
		t.Fatalf("a new app: %v %s", bad, text)
	}
	if b, err := os.ReadFile(filepath.Join(r.data, "apps", "to-do", "js", "app.js")); err != nil || string(b) != "// app" {
		t.Fatalf("its file: %v %q", err, b)
	}
	if text, _ := call(t, cs, "read_app", map[string]any{"app": "to-do"}); !strings.Contains(text, "js/app.js (6 bytes)") {
		t.Errorf("its files: %s", text)
	}
	if text, _ := call(t, cs, "read_app", map[string]any{"app": "to-do", "path": "../../token"}); !strings.Contains(text, "No file") {
		t.Errorf("outside the app: %s", text)
	}
	if _, bad := call(t, cs, "deploy_app", map[string]any{"app": "to-do", "files": []map[string]any{{"path": "../evil.html", "text": "x"}}}); !bad {
		t.Error("accepted a path with ..")
	}
	if _, bad := call(t, cs, "deploy_app", map[string]any{"app": "to-do", "files": []map[string]any{{"path": "extra.html", "text": "x"}}}); bad {
		t.Fatal("ordinary edit failed")
	}
	if _, err := os.Stat(filepath.Join(r.data, "apps", "evil.html")); err == nil {
		t.Fatal("a file outside the app")
	}

	// What reaches outside the computer, and an app's id, stay as they are.
	for _, manifest := range []string{`{"id":"to-do","name":"To-do","https":[{"name":"x","method":"GET","url":"https://example.com/"}]}`,
		`{"id":"to-do","name":"To-do","graph":{"name":"g"}}`, `{"id":"other-id","name":"To-do"}`} {
		if text, bad := call(t, cs, "deploy_app", map[string]any{"app": "to-do", "files": []map[string]any{{"path": "app.json", "text": manifest}}}); !bad {
			t.Errorf("%s: %s", manifest, text)
		}
	}

	// Its versions, and going back to the first.
	hist, _ := call(t, cs, "app_history", map[string]any{"app": "to-do"})
	lines := strings.Split(strings.TrimSpace(hist), "\n")
	if len(lines) < 3 || !strings.Contains(lines[0], "Claude: ") {
		t.Fatalf("history: %s", hist)
	}
	first := strings.Fields(lines[len(lines)-1])[0]
	if text, bad := call(t, cs, "restore_version", map[string]any{"app": "to-do", "revision": first}); bad {
		t.Fatalf("restore: %s", text)
	}
	if _, err := os.Stat(filepath.Join(r.data, "apps", "to-do", "js", "app.js")); err == nil {
		t.Error("restored, and the file it didn't have is there")
	}

	// Locked, it stays as it is.
	if res, b := r.do("PUT", "/shell/apps/to-do/lock", `{"locked":true}`, nil); res.StatusCode != 200 {
		t.Fatalf("lock: %d %s", res.StatusCode, b)
	}
	if text, bad := call(t, cs, "deploy_app", map[string]any{"app": "to-do", "files": []map[string]any{{"path": "index.html", "text": "x"}}}); !bad || !strings.Contains(text, "locked") {
		t.Errorf("a locked app: %s", text)
	}

	// Removed: its address answers nothing, as a wrong one doesn't.
	if res, b := r.do("DELETE", "/shell/remote/assistants/"+id, "", nil); res.StatusCode != 204 {
		t.Fatalf("remove: %d %s", res.StatusCode, b)
	}
	if st := at("POST", address, aiName); st != 404 {
		t.Errorf("removed: %d", st)
	}
}

// Without a zone, no AI chat is added: its connector would have no name.
func TestAssistantNeedsZone(t *testing.T) {
	r := newRemote(t)
	r.s.remote.conf.Zone = ""
	if res, _ := r.do("POST", "/shell/remote/assistants", `{}`, nil); res.StatusCode != 409 {
		t.Fatalf("no zone: %d", res.StatusCode)
	}
}

// The connector's name is made with the first AI chat: random, under the
// zone, routed to this shell, and the same for every chat after, and after a
// restart.
func TestAssistantConnectorName(t *testing.T) {
	r := newRemote(t)
	r.s.remote.conn = ""
	add := func() string {
		res, b := r.do("POST", "/shell/remote/assistants", `{}`, nil)
		var got struct{ URL string }
		if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil {
			t.Fatalf("an AI chat: %d %s", res.StatusCode, b)
		}
		return got.URL
	}
	u, err := url.Parse(add())
	if err != nil {
		t.Fatal(err)
	}
	if host, ok := transport.HostOf(u.Host, zone); !ok || host != "h1testhost" || u.Host == aiName {
		t.Fatalf("the connector's name: %q", u.Host)
	}
	if again := add(); !strings.HasPrefix(again, "https://"+u.Host+assistantPath) {
		t.Fatalf("a second chat's address: %q", again)
	}
	if reopened, err := openRemote(r.s); err != nil || reopened.conn != u.Host {
		t.Fatalf("read again: %v %q", err, reopened.conn)
	}
}

// With sealed names (Own), the connector is still named where the gateway's
// public wildcard covers it: one label under the zone's parent, or under the
// zone the settings give, never under the sealed zone, which no public CA may
// issue for. A chat in a browser reaches it from its provider's servers,
// which trust public roots alone; one named under the sealed zone before (as
// this variant once named it) is replaced with the next chat, and kept after.
func TestAssistantConnectorOwnRoot(t *testing.T) {
	for _, c := range []struct{ zone, connZone, want string }{
		{"d." + zone, "", zone},
		{"d." + zone, "c.example.test", "c.example.test"},
		{zone, "", zone}, // not sealed: the zone, as before
	} {
		r := newRemote(t)
		rm := r.s.remote
		rm.mu.Lock()
		rm.confMu.Lock()
		rm.conf.Own, rm.conf.Zone, rm.conf.ConnZone = c.zone != zone, c.zone, c.connZone
		saved, _ := json.MarshalIndent(rm.conf, "", "  ") // as joined with these settings
		rm.confMu.Unlock()
		if err := os.WriteFile(filepath.Join(rm.dir, "remote.json"), saved, 0o600); err != nil {
			t.Fatal(err)
		}
		rm.conn = transport.NewName("h1testhost", "d."+zone) // under the sealed zone: no public certificate names it
		rm.mu.Unlock()
		res, b := r.do("POST", "/shell/remote/assistants", `{}`, nil)
		var got struct{ URL string }
		if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil {
			t.Fatalf("%+v: an AI chat: %d %s", c, res.StatusCode, b)
		}
		u, err := url.Parse(got.URL)
		if err != nil {
			t.Fatal(err)
		}
		host, ok := transport.HostOf(u.Host, c.want)
		label := strings.TrimSuffix(u.Host, "."+c.want)
		if !ok || host != "h1testhost" || strings.Contains(label, ".") {
			t.Fatalf("%+v: the connector %q isn't one label under %s, which a public wildcard covers", c, u.Host, c.want)
		}
		if _, sealed := transport.SealedHostOf(u.Host, c.zone); sealed || c.zone != zone && strings.HasSuffix(u.Host, "."+c.zone) {
			t.Fatalf("%+v: the connector %q is under the sealed zone", c, u.Host)
		}
		if reopened, err := openRemote(r.s); err != nil || reopened.conn != u.Host {
			t.Fatalf("%+v: read again: %v %q", c, err, reopened.conn)
		}
	}
}

func TestAssistantReach(t *testing.T) {
	e := newShell(t)
	dir := appDir(e.data, "demo")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	b, err := root.ReadFile("app.json")
	if err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(string(b), "http://127.0.0.1:", "http://localhost:", 1)
	if changed == string(b) {
		t.Fatal("no demo URL")
	}
	if _, _, err := e.s.deploy(appEditor{chat: "chat"}, "demo", false, []deployFile{{Path: "app.json", Text: changed}}, nil, "change"); err == nil || !strings.Contains(err.Error(), "reaches") {
		t.Fatalf("changing only a base URL: %v", err)
	}
	if err := root.WriteFile("app.json", []byte(changed), 0600); err != nil {
		t.Fatal(err)
	}
	old, err := commitApp(e.data, "demo", "other destination")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("app.json", b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := commitApp(e.data, "demo", "current destination"); err != nil {
		t.Fatal(err)
	}
	if res := e.s.restoreTool("chat", "chat", map[string]any{"app": "demo", "revision": old}); !res.IsError || !strings.Contains(textOf(res), "reaches") {
		t.Fatalf("restoring an older destination: %s", textOf(res))
	}
	if current, err := readAppFile(dir, "app.json"); err != nil || string(current) != string(b) {
		t.Fatal("manifest changed")
	}
}

func TestAssistantConfinedRead(t *testing.T) {
	e := newShell(t)
	dir := appDir(e.data, "demo")
	if err := os.WriteFile(filepath.Join(dir, ".hidden"), []byte("hidden"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("index.html", filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	for _, path := range []string{"link", ".hidden", "../demo/index.html"} {
		if !e.s.readAppTool(map[string]any{"app": "demo", "path": path}).IsError {
			t.Errorf("read disallowed path %s", path)
		}
	}
}

// What a chat may do is the person's: the apps it may change and whether it
// may make one, changed only over the permissions the page saw, and never
// before the chat is approved.
func TestAssistantPermissions(t *testing.T) {
	r := newRemote(t)
	id, address := r.addAssistant("Claude")
	path := "/shell/remote/assistants/" + id + "/apps"
	if res, _ := r.do("POST", path, `{"manage":["demo"],"version":1}`, nil); res.StatusCode != 403 {
		t.Fatalf("before it is approved: %d", res.StatusCode)
	}
	code := r.s.remote.assistantCode(id)
	if res, b := r.do("POST", "/shell/remote/assistants/"+id+"/approve", `{"version":1,"code":"`+code+`"}`, nil); res.StatusCode != 204 {
		t.Fatalf("approve: %d %s", res.StatusCode, b)
	}
	cs := r.chat(address)
	if text, bad := call(t, cs, "list_apps", nil); bad || !strings.Contains(text, "Settings → Other devices → AI chats") ||
		!strings.Contains(text, "separate permission") || strings.Contains(text, "demo") || strings.Contains(text, "other") {
		t.Fatalf("empty list: %v %s", bad, text)
	}
	for _, tool := range []string{"read_app", "app_history", "deploy_app"} {
		hidden, denied := call(t, cs, tool, map[string]any{"app": "demo"})
		unknown, missing := call(t, cs, tool, map[string]any{"app": "absent"})
		if !denied || !missing || hidden != unknown {
			t.Errorf("%s disclosed whether an app was installed", tool)
		}
	}
	if res, b := r.do("POST", path, `{"manage":["demo"],"version":1}`, nil); res.StatusCode != 200 {
		t.Fatalf("grant: %d %s", res.StatusCode, b)
	}
	if text, bad := call(t, cs, "list_apps", nil); bad || !strings.Contains(text, "demo:") || strings.Contains(text, "other:") {
		t.Fatalf("after granting access: %s", text)
	}
	if _, bad := call(t, cs, "read_app", map[string]any{"app": "demo"}); bad {
		t.Fatal("chat could not read the newly granted app")
	}
	if res, b := r.do("POST", path, `{"manage":["other","nope","other"],"create":true,"version":2}`, nil); res.StatusCode != 200 ||
		!strings.Contains(b, `"manage":["other"]`) || !strings.Contains(b, `"version":3`) {
		t.Fatalf("changed: %d %s", res.StatusCode, b)
	}
	if text, _ := call(t, cs, "list_apps", nil); strings.Contains(text, "demo:") || !strings.Contains(text, "other:") {
		t.Fatalf("after the change: %s", text)
	}
	if res, _ := r.do("POST", path, `{"manage":["demo"],"version":2}`, nil); res.StatusCode != 409 {
		t.Fatalf("over permissions the page didn't see: %d", res.StatusCode)
	}
	if _, bad := call(t, cs, "read_app", map[string]any{"app": "demo"}); !bad {
		t.Fatal("an app taken away is still read")
	}
}

func TestDeployPreservesLocalEdits(t *testing.T) {
	e := newShell(t)
	rm := e.s.remote
	rm.assistants["chat"] = &Assistant{ID: "chat", Approved: true, Manage: []string{"demo"}}
	before := head(e.data, "demo")
	page := filepath.Join(appDir(e.data, "demo"), "index.html")
	backupWrite(t, page, "local edit")
	if _, _, err := e.s.deploy(appEditor{chat: "chat"}, "demo", false, nil, []string{"index.html"}, "invalid"); err == nil || head(e.data, "demo") != before {
		t.Fatal("invalid deploy changed history")
	}
	if _, _, err := e.s.deploy(appEditor{chat: "chat"}, "demo", false, []deployFile{{Path: "index.html", Text: "new"}}, nil, "changed"); err != nil {
		t.Fatal(err)
	}
	list := e.revisions("demo")
	if len(list) < 3 {
		t.Fatalf("no revision for local edit in %d versions", len(list))
	}
	if _, err := restoreRevision(e.data, "demo", list[1].Hash, e.s, e.s.validateAppGraph); err != nil {
		t.Fatal(err)
	}
	backupCheck(t, page, "local edit")
}

func TestAssistantRequestValidation(t *testing.T) {
	r := newRemote(t)
	for _, body := range []string{"{", strings.Repeat(" ", 1500) + "{}", `{} {}`, `null`} {
		if res, _ := r.do("POST", "/shell/remote/assistants", body, nil); res.StatusCode != 400 {
			t.Errorf("invalid body length %d returned %d", len(body), res.StatusCode)
		}
	}
	rm := r.s.remote
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if len(rm.assistants) != 0 {
		t.Error("created a chat on malformed input")
	}
}

func TestAssistantChangesUnlockBeforeReply(t *testing.T) {
	e := newRemote(t)
	id, _ := e.addAssistant("demo")
	rm := e.s.remote
	for _, tc := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/approve", `{"version":1,"code":"` + rm.assistantCode(id) + `"}`, 204},
		{"POST", "/apps", `{"version":1,"manage":["demo"]}`, 200},
		{"DELETE", "", "", 204},
	} {
		req := httptest.NewRequestWithContext(t.Context(), tc.method, e.base+"/shell/remote/assistants/"+id+tc.path, strings.NewReader(tc.body))
		req.RemoteAddr = "127.0.0.1:12345"
		req.Header.Set("Authorization", "Bearer "+e.token)
		w := checkedWriter{httptest.NewRecorder(), func() {
			if !rm.mu.TryLock() {
				t.Errorf("%s %s blocks devices during reply", tc.method, tc.path)
				return
			}
			rm.mu.Unlock()
		}}
		e.h.ServeHTTP(w, req)
		if w.Code != tc.status {
			t.Errorf("%s %s returned %d", tc.method, tc.path, w.Code)
		}
	}
}
