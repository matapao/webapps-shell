package shell

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matapao/webapps-shell/internal/tunnel"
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
	for _, p := range []string{"/", "/mcp", assistantPath + id + ".00", assistantPath + id + "." + strings.Repeat("0", 64)} {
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
	}
	for _, want := range []string{"app_api", "list_apps", "read_app", "deploy_app", "app_history", "app_changes", "restore_version", "get_state", "put_state"} {
		if !names[want] {
			t.Errorf("no tool %s", want)
		}
	}
	if names["install_app"] || names["graph_run"] {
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
	if res, _ := r.do("POST", "/shell/remote/assistants/"+id+"/approve", `{"code":"000 000"}`, nil); res.StatusCode != 403 && code != "000 000" {
		t.Fatalf("a wrong code approved it: %d", res.StatusCode)
	}
	if res, b := r.do("POST", "/shell/remote/assistants/"+id+"/approve", `{"code":"`+code+`"}`, nil); res.StatusCode != 204 {
		t.Fatalf("approve: %d %s", res.StatusCode, b)
	}

	// Approved: the apps.
	if text, bad := call(t, cs, "list_apps", nil); bad || !strings.Contains(text, "demo:") {
		t.Fatalf("list_apps: %v %s", bad, text)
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
	if _, bad := call(t, cs, "deploy_app", map[string]any{"app": "to-do", "files": []map[string]any{{"path": "../evil.html", "text": "x"}}}); bad {
		t.Error("a path with .. is the app's own")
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

	// Its data, over the revision read.
	got, _ := call(t, cs, "get_state", map[string]any{"app": "to-do"})
	rev := strings.TrimPrefix(strings.SplitN(got, "\n", 2)[0], "revision: ")
	if text, bad := call(t, cs, "put_state", map[string]any{"app": "to-do", "revision": rev, "document": map[string]any{"items": []string{"milk"}}}); bad {
		t.Fatalf("put_state: %s", text)
	}
	if text, bad := call(t, cs, "put_state", map[string]any{"app": "to-do", "revision": rev, "document": map[string]any{}}); !bad || !strings.Contains(text, "get_state") {
		t.Errorf("over a stale revision: %s", text)
	}
	if b, _ := os.ReadFile(filepath.Join(r.data, "state", "to-do.json")); string(b) != `{"items":["milk"]}` {
		t.Errorf("its data: %s", b)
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
	if host, ok := tunnel.HostOf(u.Host, zone); !ok || host != "h1testhost" || u.Host == aiName {
		t.Fatalf("the connector's name: %q", u.Host)
	}
	if again := add(); !strings.HasPrefix(again, "https://"+u.Host+assistantPath) {
		t.Fatalf("a second chat's address: %q", again)
	}
	if reopened, err := openRemote(r.s); err != nil || reopened.conn != u.Host {
		t.Fatalf("read again: %v %q", err, reopened.conn)
	}
}
