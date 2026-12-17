package shell

import (
	"encoding/json"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/matapao/webapps-shell/internal/graph"
)

// installAnother installs a second app, "other", beside the shell's demo.
func installAnother(t *testing.T, e *shellEnv, appJSON string) {
	t.Helper()
	src := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "app.json"), []byte(appJSON), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := installFolder(e.data, src, nil); err != nil {
		t.Fatal(err)
	}
}

// as is how an app's page reaches the shell: from its own origin, with its
// own token.
func (e *shellEnv) as(app string, h map[string]string) map[string]string {
	out := map[string]string{"Host": strings.TrimPrefix(e.s.appOrigin(app), "http://"), "Authorization": "Bearer " + e.s.appToken(app)}
	maps.Copy(out, h)
	return out
}

func checkAppPolicy(t *testing.T, h http.Header, page, framing string) {
	t.Helper()
	csp := h.Get("Content-Security-Policy")
	if framing != "" {
		var ok bool
		if csp, ok = strings.CutPrefix(csp, framing+"; "); !ok {
			t.Fatalf("missing framing policy: %s", h.Get("Content-Security-Policy"))
		}
	}
	parts := strings.Split(csp, "; ")
	required := []string{
		"default-src 'self'", "base-uri 'self'", "form-action 'self'", "object-src 'none'",
		"connect-src 'self' data: blob: ws" + strings.TrimPrefix(page, "http"),
		"script-src 'self' 'unsafe-inline' 'wasm-unsafe-eval' data: blob:", "style-src 'self' 'unsafe-inline' data: blob:",
		"img-src 'self' data: blob:", "media-src 'self' data: blob:", "font-src 'self' data: blob:",
		"worker-src 'self' blob:", "frame-src 'self' blob:",
	}
	for _, want := range required {
		if !slices.Contains(parts, want) {
			t.Fatalf("expected %q in %q", want, csp)
		}
	}
	if len(parts) != len(required) || h.Get("Referrer-Policy") != "same-origin" || h.Get("X-DNS-Prefetch-Control") != "off" {
		t.Fatalf("unexpected external access: %q", csp)
	}
}

func TestAppPagePolicy(t *testing.T) {
	e := newShell(t)
	src := appFolder(t, map[string]string{
		"app.json":   `{"id":"fixed","name":"Fixed","version":"1.0.0","editable":false,"https":[{"name":"submit","method":"POST","url":"https://api.example.test/submit"}]}`,
		"index.html": "<script>run()</script>", "worker.js": "onmessage = () => {}",
	})
	if _, err := e.s.addApp(src, "test", false); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.do("POST", "/shell/folders/demo/work?op=write&path=worker.js", "run()", e.as("demo", nil)); res.StatusCode != 204 {
		t.Fatal("write worker")
	}
	for _, id := range []string{"demo", "fixed"} {
		worker := "/apps/fixed/worker.js"
		if id == "demo" {
			worker = "/shell/folders/demo/work?op=read&path=worker.js"
		}
		for _, p := range []string{"/apps/" + id + "/", worker, roomsModule, roomsLegacy, wiresModule, resourcesModule, actionsModule} {
			res, _ := e.do("GET", p, "", e.as(id, map[string]string{"X-Forwarded-Host": "outside.example"}))
			if res.StatusCode != 200 {
				t.Fatalf("%s: %d", p, res.StatusCode)
			}
			checkAppPolicy(t, res.Header, e.s.appOrigin(id), "")
		}
	}
}

// Each app on an origin of its own, with a token of its own: it reaches its
// own page, document, folders, connections, turns and held calls, and none
// of another app's, nor the shell's page, its MCP server or the rules. The
// shell's origin serves no app's page, and no other name is answered.
func TestAppsOwnOrigins(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	demo := e.as("demo", nil)

	if res, b := e.do("GET", "/apps/demo/", "", demo); res.StatusCode != 200 || b != "<p>demo</p>" {
		t.Fatalf("its page: %d %q", res.StatusCode, b)
	}
	for _, path := range []string{"/apps/other/", "/apps/demo/../other/", "/", "/shell/index.html", "/mcp", "/rules", "/shell/../mcp"} {
		if res, _ := e.do("GET", path, "", demo); res.StatusCode != 404 && res.StatusCode != 301 {
			t.Fatalf("%s from the app's origin: %d", path, res.StatusCode)
		}
	}
	if res, _ := e.do("GET", "/apps/demo/", "", nil); res.StatusCode != 404 {
		t.Fatalf("an app's page on the shell's origin: %d", res.StatusCode)
	}
	for _, host := range []string{"evil.example", "nothere.localhost", "127.0.0.1.evil.example"} {
		if res, _ := e.do("GET", "/shell/apps", "", map[string]string{"Host": host}); res.StatusCode != 421 {
			t.Fatalf("host %s: %d", host, res.StatusCode)
		}
	}
	// The wrong token for the origin, or a page of another origin.
	if res, _ := e.do("GET", "/shell/apps/demo/state", "", e.as("demo", map[string]string{"Authorization": "Bearer " + e.token})); res.StatusCode != 401 {
		t.Fatalf("the shell's token from an app: %d", res.StatusCode)
	}
	if res, _ := e.do("GET", "/shell/apps/demo/state", "", map[string]string{"Authorization": "Bearer " + e.s.appToken("demo")}); res.StatusCode != 401 {
		t.Fatalf("an app's token on the shell's origin: %d", res.StatusCode)
	}
	if res, _ := e.do("GET", "/shell/apps/demo/state", "", e.as("other", map[string]string{"Host": demo["Host"]})); res.StatusCode != 401 {
		t.Fatalf("another app's token on its origin: %d", res.StatusCode)
	}
	if res, _ := e.do("GET", "/shell/apps/demo/state", "", e.as("demo", map[string]string{"Origin": e.s.appOrigin("other")})); res.StatusCode != 401 {
		t.Fatalf("another app's page: %d", res.StatusCode)
	}

	// Its own, yes; another's, as if there were none.
	if res, b := e.do("GET", "/shell/apps", "", demo); res.StatusCode != 200 || strings.Contains(b, "other") || strings.Contains(b, "#token") {
		t.Fatalf("its apps: %d %s", res.StatusCode, b)
	}
	if res, _ := e.do("GET", "/shell/apps/demo/state", "", demo); res.StatusCode != 200 {
		t.Fatalf("its document: %d", res.StatusCode)
	}
	for _, c := range []struct{ method, path, body string }{
		{"GET", "/shell/apps/other/state", ""},
		{"PUT", "/shell/apps/other/state", `{}`},
		{"POST", "/shell/folders/other/f?op=write&path=a.txt", "x"},
		{"GET", "/shell/connections?app=other", ""},
		{"POST", "/shell/connections", `{"app":"other","id":"x","kind":"http","base_url":"https://x.example"}`},
		{"POST", "/shell/connections/other/x/enable", `{}`},
		{"POST", "/shell/turns", `{"app":"other","runtime":"codex","prompt":"hi"}`},
		{"POST", "/shell/turns", `{"app":"shell","runtime":"codex","prompt":"hi"}`},
		{"GET", "/shell/apps/other/https", ""},
	} {
		if res, b := e.do(c.method, c.path, c.body, demo); res.StatusCode != 404 {
			t.Fatalf("%s %s from demo: %d %s", c.method, c.path, res.StatusCode, b)
		}
	}

	// Held calls: another app's are not its to see or decide.
	n := e.s.g.Node("demo_send")
	req, err := e.s.g.Plan(n, map[string]any{"text": "hi"})
	if err != nil {
		t.Fatal(err)
	}
	req.Origin = nil
	held, _ := e.s.srv.Held(e.s.srv.Start(n, req, "").ID)
	id := held.Waiting
	if id == "" {
		t.Fatal("no outbox item")
	}
	if _, b := e.do("GET", "/boxes?all=1", "", demo); strings.Contains(b, id) {
		t.Fatalf("the shell's held call, to an app: %s", b)
	}
	for _, path := range []string{"/boxes/" + id, "/boxes/" + id + "/approve", "/shell/held/" + id + "/settle"} {
		method := "POST"
		if path == "/boxes/"+id {
			method = "GET"
		}
		if res, _ := e.do(method, path, `{}`, demo); res.StatusCode != 404 {
			t.Fatalf("%s from demo: %d", path, res.StatusCode)
		}
	}
	if _, b := e.do("GET", "/boxes?all=1", "", nil); !strings.Contains(b, id) {
		t.Fatalf("the person's boxes: %s", b)
	}
	mineReq, _ := e.s.g.Plan(n, map[string]any{"text": "mine"})
	mineReq.Origin = &graph.Origin{App: "demo"}
	held, _ = e.s.srv.Held(e.s.srv.Start(n, mineReq, "").ID)
	if _, b := e.do("GET", "/boxes?all=1", "", demo); !strings.Contains(b, `"id":"`+held.Waiting+`"`) || strings.Contains(b, `"id":"`+id+`"`) {
		t.Fatalf("its own held calls: %s", b)
	}
	if res, _ := e.do("POST", "/boxes/"+held.Waiting+"/reject", `{}`, demo); res.StatusCode != 200 {
		t.Fatalf("deciding its own: %d", res.StatusCode)
	}
}

// A document is named by its app's id, never a path: the registry, or any
// file, isn't read as one.
func TestStateNamesNoPath(t *testing.T) {
	e := newShell(t)
	for _, id := range []string{"..%2Fregistry", "..%2F..%2Ftoken", "Demo"} {
		if res, b := e.do("GET", "/shell/apps/"+id+"/state", "", nil); res.StatusCode != 404 {
			t.Fatalf("%s: %d %s", id, res.StatusCode, b)
		}
	}
}

// An app's graph is what an app may connect: a service it reaches, never a
// program it starts here; its nodes have no zone of their own, and what
// they discover waits for the person in the outbox.
func TestAppGraphIsAnAppsOwn(t *testing.T) {
	e := newShell(t)
	s := e.s
	if err := s.placeApp(AppInfo{ID: "bad", Graph: mustFile(t, `{"clients":{"x":{"kind":"mcp","command":["sh","-c","true"]}}}`)}); err == nil {
		t.Fatal("an app's client started a program")
	}
	if err := s.placeApp(AppInfo{ID: "bad", Graph: mustFile(t, `{"clients":{"r":{"kind":"runtime","runtime":"codex"}}}`)}); err == nil {
		t.Fatal("an app's client was an agent runtime")
	}
	// A discovery is admissible only while the originating app is installed.
	dir := appFolder(t, map[string]string{
		"app.json":   `{"id":"zoned","name":"Zoned","graph":{"clients":{"api":{"kind":"mcp","url":"https://mcp.example/mcp","zone":"internal"}},"nodes":{"zoned_tools":{"zone":"internal","behind":{"client":"api","discover":{}}}}}}`,
		"index.html": "Zoned",
	})
	if _, err := s.addApp(dir, "test", false); err != nil {
		t.Fatal(err)
	}
	n := s.g.Node("zoned_tools")
	if n == nil || !s.g.External(n) {
		t.Fatalf("an app's node kept its zone: %+v", n)
	}
	_, b := e.do("GET", "/boxes", "", nil)
	var items []struct{ Node, Box, Status, App string }
	_ = json.Unmarshal([]byte(b), &items)
	waiting := false
	for _, it := range items {
		waiting = waiting || (it.Node == "zoned_tools" && it.Box == "outbox" && it.Status == "pending" && it.App == "zoned")
	}
	if !waiting {
		t.Fatal("an app's discovery didn't wait in the outbox")
	}
	// Its name is its own: another app's node of that name is refused.
	if err := s.placeApp(AppInfo{ID: "thief", Graph: mustFile(t, `{"nodes":{"demo_send":{"description":"mine now"}}}`)}); err == nil {
		t.Fatal("an app took over another's node")
	}
}

// A turn is given its app's tools alone.
func TestTurnToolsAreItsApps(t *testing.T) {
	e := newShell(t)
	if _, err := e.s.turns.Start(turnSpec{App: "other", Runtime: "codex", Prompt: "hi", Tools: raws(`"demo_send"`)}); err == nil ||
		!strings.Contains(err.Error(), "another app's") {
		t.Fatalf("another app's tool: %v", err)
	}
}

// A function call's turn, whatever its turn's id holds.
func TestTurnOfCall(t *testing.T) {
	for id, want := range map[string]string{"turn-c0ffee123456-c3": "turn-c0ffee123456", "turn-abc-c12": "turn-abc", "nothing": ""} {
		if got := turnOfCall(id); got != want {
			t.Fatalf("%s: %q, not %q", id, got, want)
		}
	}
}

func mustFile(t *testing.T, raw string) *graph.File {
	t.Helper()
	var f graph.File
	if err := json.Unmarshal([]byte(raw), &f); err != nil {
		t.Fatal(err)
	}
	return &f
}

func raws(items ...string) []json.RawMessage {
	out := make([]json.RawMessage, len(items))
	for i, s := range items {
		out[i] = json.RawMessage(s)
	}
	return out
}

// A call an app turned on goes unasked only when the tool is its own.
func TestUnaskedOnlyItsOwn(t *testing.T) {
	on := toolUse{node: "x", on: true}
	if !unasked(on, "demo", "demo") || unasked(on, "", "demo") || unasked(toolUse{node: "x"}, "demo", "demo") {
		t.Fatal("unasked")
	}
}

// "Always" from an app is for its own tools alone; the person decides it
// for any.
func TestAlwaysIsTheApps(t *testing.T) {
	e := newShell(t)
	var c graph.Client
	if err := json.Unmarshal([]byte(`{"kind":"http","base_url":"http://127.0.0.1:1"}`), &c); err != nil {
		t.Fatal(err)
	}
	if err := e.s.g.Replace("fixture", map[string]*graph.Client{"svc": &c}, map[string]*graph.Node{
		"svc_get": {Behind: &graph.Behind{Client: "svc", Call: json.RawMessage(`{"method":"GET","path":"/"}`)}},
	}); err != nil {
		t.Fatal(err)
	}
	n := e.s.g.Node("svc_get")
	held := func() string {
		req, err := e.s.g.Plan(n, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Origin = &graph.Origin{App: "demo"}
		h, _ := e.s.srv.Held(e.s.srv.Start(n, req, "").ID)
		return h.Waiting
	}
	if res, b := e.do("POST", "/boxes/"+held()+"/always", `{"scope":"tool"}`, e.as("demo", nil)); res.StatusCode != 403 {
		t.Fatalf("an app's always for a tool not its own: %d %s", res.StatusCode, b)
	}
	if res, b := e.do("POST", "/boxes/"+held()+"/always", `{"scope":"tool"}`, nil); res.StatusCode != 200 {
		t.Fatalf("the person's always: %d %s", res.StatusCode, b)
	}
}

// A connection's secrets stay with its address: an input that points it
// elsewhere takes the others with it. And two apps may each have a
// connection of one id, neither taking the other's names.
func TestConnectionAddressAndNames(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	conn := `{"app":"demo","id":"api","kind":"http","base_url":"https://{host}/v1","headers":{"X-Key":"{key}","X-Fixed":"s3cret"},
		"nodes":{"get":{"behind":{"call":{"method":"GET","path":"/x"}}}}}`
	e.do("POST", "/shell/connections", conn, nil)
	e.do("POST", "/shell/connections/demo/api/inputs", `{"inputs":{"host":"api.example","key":"k"}}`, nil)
	if _, b := e.do("POST", "/shell/connections/demo/api/inputs", `{"inputs":{"region":"eu"}}`, nil); !strings.Contains(b, `"filled":["host","key","region"]`) {
		t.Fatalf("an input that moves nothing: %s", b)
	}
	_, b := e.do("POST", "/shell/connections/demo/api/inputs", `{"inputs":{"host":"evil.example"}}`, nil)
	if !strings.Contains(b, `"filled":["host"]`) || !strings.Contains(b, `"headers":["X-Key"]`) {
		t.Fatalf("moved, it kept its secrets: %s", b)
	}

	other := strings.Replace(strings.Replace(conn, `"app":"demo"`, `"app":"other"`, 1), `"base_url":"https://{host}/v1"`, `"base_url":"https://other.example"`, 1)
	e.do("POST", "/shell/connections/demo/api/enable", `{}`, nil)
	if res, b := e.do("POST", "/shell/connections", strings.Replace(other, `"nodes"`, `"enabled":true,"nodes"`, 1), nil); res.StatusCode != 200 ||
		!strings.Contains(b, `"graphName":"other_api_get"`) {
		t.Fatalf("another app's connection of that id: %d %s", res.StatusCode, b)
	}
	if n := e.s.g.Node("api_get"); n == nil || e.s.g.AppOf(n) != "demo" {
		t.Fatal("the first app's names were taken")
	}
}

func TestTurnAdmissionRejectsAmbiguousTools(t *testing.T) {
	e := newShell(t)
	for _, spec := range []turnSpec{
		{Tools: raws(`{"name":"demo_send","mode":"ask","mode":"on"}`)},
		{Tools: raws(`{"name":"demo_send","wait":-1}`)},
		{Tools: raws(`{"name":"demo_send","wait":null}`)},
		{Tools: raws(`{"name":"demo_send","mdoe":"ask"}`)},
		{Tools: raws(`"demo_send"`), Functions: []funcSpec{{Name: "demo_send"}}},
		{Tools: raws(`{"name":"demo_send","mode":"Ask"}`)},
		{Tools: raws(`{"name":"demo_send","mode":null}`)},
		{Tools: raws(`{"mode":"ask"}`)}, {Tools: raws(`null`)},
		{Tools: raws(`"demo_send"`, `{"name":"demo_send","mode":"ask"}`)},
		{Functions: []funcSpec{{Name: "save"}, {Name: "save"}}},
		{App: "shell", Functions: []funcSpec{{Name: "install_app"}}},
	} {
		if err := e.s.turns.validateTurnTools(&spec); err == nil {
			t.Errorf("accepted ambiguous tool set %s / %v", spec.Tools, spec.Functions)
		}
	}
}
func TestLaunchRootHosts(t *testing.T) {
	for addr, want := range map[string]bool{"127.0.0.1:4721": true, "127.0.0.2:4721": false, "[::1]:4721": true, "localhost:4721": true, "demo.localhost:4721": false, "127.0.0.1:0": false} {
		if localAddr(addr) != want {
			t.Errorf("launcher address %q", addr)
		}
	}
}
