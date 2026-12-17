package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
)

// agentsReach makes the shell read stand-ins for the person's Claude Code and
// Codex: an MCP server at srv for each, as both keep them, beside ones the
// shell can't call.
func (e *shellEnv) agentsReach(t *testing.T, srv string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), ".claude.json")
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"standin": map[string]any{"type": "http", "url": srv, "headers": map[string]string{"X-Key": "claude-secret"}},
			"local":   map[string]any{"type": "stdio", "command": "some-server"},
			"old":     map[string]any{"type": "sse", "url": "https://old.example.test/sse"},
		},
		"projects": map[string]any{"/work/site": map[string]any{"mcpServers": map[string]any{
			"plain": map[string]any{"type": "http", "url": "http://example.test/mcp"},
		}}},
	}
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	codex, _ := json.Marshal([]map[string]any{
		{"name": "books", "enabled": true, "transport": map[string]any{"type": "streamable_http", "url": srv + "/books",
			"http_headers": map[string]string{"X-Key": "codex-secret"}}},
		{"name": "files", "enabled": true, "transport": map[string]any{"type": "stdio", "command": "files-server"}},
	})
	e.s.agents = agentSetups{
		claudeFile: func() string { return file },
		codexList:  func(context.Context) ([]byte, error) { return codex, nil },
	}
}

func (e *shellEnv) connectors(t *testing.T) ([]connView, []appUse) {
	t.Helper()
	res, body := e.do("GET", "/shell/connectors", "", nil)
	if res.StatusCode != 200 {
		t.Fatalf("connectors: %d %s", res.StatusCode, body)
	}
	var got struct {
		Connectors []connView `json:"connectors"`
		Apps       []appUse   `json:"apps"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil {
		t.Fatal(err)
	}
	return got.Connectors, got.Apps
}

// What the person's agents reach: each server, whether the shell can call it
// and why not, never the keys they send. One added is the person's own, its
// key copied by the shell, its tools found; an app uses it only once the
// person lets it, and what it sends then waits for them.
func TestConnectorsFromAgents(t *testing.T) {
	srv := mcpStandIn()
	t.Cleanup(srv.Close)
	e := newShell(t)
	e.agentsReach(t, srv.URL)
	res, body := e.do("GET", "/shell/connectors/found", "", nil)
	if res.StatusCode != 200 || strings.Contains(body, "secret") {
		t.Fatalf("found: %d %s", res.StatusCode, body)
	}
	var got struct {
		Found []agentServer `json:"found"`
	}
	_ = json.Unmarshal([]byte(body), &got)
	want := map[string]string{"claude-code/standin": "", "claude-code/local": "command", "claude-code/old": "sse",
		"claude-code/plain": "address", "codex/books": "", "codex/files": "command"}
	if len(got.Found) != len(want) {
		t.Fatalf("found: %s", body)
	}
	for _, f := range got.Found {
		why, ok := want[f.From+"/"+f.Name]
		if !ok || f.Why != why || f.Usable != (why == "") || f.Added {
			t.Fatalf("%+v", f)
		}
		if f.Name == "plain" && f.Where != "/work/site" {
			t.Fatalf("a folder's server: %+v", f)
		}
	}
	if res, body := e.do("POST", "/shell/connectors", `{"from":"claude-code","name":"local"}`, nil); res.StatusCode != 400 {
		t.Fatalf("one only the agent reaches: %d %s", res.StatusCode, body)
	}
	discovered := make(chan struct{}, 1)
	e.s.srv.OnDecision(func(item gates.BoxItem) {
		e.s.heard(item)
		if item.Node == "standin" && item.Box == "inbox" {
			discovered <- struct{}{}
		}
	})
	res, body = e.do("POST", "/shell/connectors", `{"from":"claude-code","name":"standin"}`, nil)
	if res.StatusCode != 200 || strings.Contains(body, "claude-secret") {
		t.Fatalf("add: %d %s", res.StatusCode, body)
	}
	var v connView
	_ = json.Unmarshal([]byte(body), &v)
	if v.App != yours || v.ID != "standin" || v.From != "claude-code" || !v.Enabled || !slices.Equal(v.Headers, []string{"X-Key"}) {
		t.Fatalf("added: %+v", v)
	}
	if _, body := e.do("GET", "/shell/connectors/found", "", nil); !strings.Contains(body, `"name":"standin","url":"`+srv.URL+`","usable":true,"added":true`) {
		t.Fatalf("found after: %s", body)
	}
	// Its tools come in with no one asked: the person added it.
	select {
	case <-discovered:
	case <-time.After(5 * time.Second):
		t.Fatal("the connector discovery was not delivered")
	}
	conns, _ := e.connectors(t)
	if len(conns) != 1 || len(conns[0].Tools) != 2 {
		t.Fatalf("its tools didn't come: %+v", conns)
	}
	tool := conns[0].Tools[0].GraphName
	n := e.s.g.Node(tool)
	if !e.s.turns.othersTool(n, "demo") {
		t.Fatal("an app used the person's own connector unasked")
	}
	if _, err := e.s.turns.Start(turnSpec{App: "demo", Runtime: "codex", Prompt: "hi", Tools: raws(`"` + tool + `"`)}); err == nil {
		t.Fatal("a turn of the app was given the person's own connector")
	}
	// Apps the shell doesn't have aren't let.
	if res, _ := e.do("POST", "/shell/connectors/_you/standin/apps", `{"apps":["nope"]}`, nil); res.StatusCode != 400 {
		t.Fatalf("an app not installed: %d", res.StatusCode)
	}
	if res, body := e.do("POST", "/shell/connectors/_you/standin/apps", fmt.Sprintf(`{"apps":["demo","demo"],"revision":%d}`, v.Revision), nil); res.StatusCode != 200 || !strings.Contains(body, `"apps":["demo"]`) {
		t.Fatalf("let demo: %d %s", res.StatusCode, body)
	}
	if e.s.turns.othersTool(n, "demo") || !e.s.turns.othersTool(n, "other") {
		t.Fatal("the app let isn't the one that may use it")
	}
	// What it sends waits for the person: the app's own rule is for its own tools.
	if unasked(toolUse{node: tool, on: true}, e.s.g.AppOf(n), "demo") {
		t.Fatal("an app's rule let the person's connector through")
	}
	_, apps := e.connectors(t)
	for _, a := range apps {
		if a.ID == "demo" && (!slices.Equal(a.Uses, []string{yours + ".standin"}) || len(a.Services) != 1) {
			t.Fatalf("what demo uses: %+v", a)
		}
	}
	// The app sees it among those shared with it, but not as its own.
	_, body = e.do("GET", "/shell/connections?app=demo", "", e.as("demo", nil))
	var mine struct {
		Connections []connView `json:"connections"`
		Shared      []connView `json:"shared"`
	}
	_ = json.Unmarshal([]byte(body), &mine)
	if len(mine.Connections) != 0 || len(mine.Shared) != 1 || mine.Shared[0].App != yours || mine.Shared[0].Apps != nil {
		t.Fatalf("the app's connections: %s", body)
	}
	if res, _ := e.do("POST", "/shell/connections/_you/standin/disable", "", e.as("demo", nil)); res.StatusCode == 200 {
		t.Fatal("an app changed the person's connector")
	}
	if res, _ := e.do("GET", "/shell/connectors", "", e.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app read the connectors: %d", res.StatusCode)
	}
	// Taken back, and removed.
	if res, _ := e.do("POST", "/shell/connectors/_you/standin/apps", fmt.Sprintf(`{"apps":[],"expected":["demo"],"revision":%d}`, v.Revision+1), nil); res.StatusCode != 200 || !e.s.turns.othersTool(n, "demo") {
		t.Fatal("taking it back")
	}
	if res, _ := e.do("POST", "/shell/connectors/_you/standin/remove", fmt.Sprintf(`{"revision":%d}`, v.Revision+2), nil); res.StatusCode != 200 || e.s.g.Node(tool) != nil {
		t.Fatalf("remove: %d", res.StatusCode)
	}
}

// One the person adds by its address, with its key; an app's own is the
// app's to remove, but the person turns it off; addresses the shell doesn't
// call are refused.
func TestConnectorsByAddress(t *testing.T) {
	srv := mcpStandIn()
	t.Cleanup(srv.Close)
	e := newShell(t)
	res, body := e.do("POST", "/shell/connectors", `{"title":"My books","url":"`+srv.URL+`","key":"k-1"}`, nil)
	if res.StatusCode != 200 || strings.Contains(body, "k-1") || !strings.Contains(body, `"id":"my_books"`) || !strings.Contains(body, `"headers":["Authorization"]`) {
		t.Fatalf("add: %d %s", res.StatusCode, body)
	}
	_, body = e.do("POST", "/shell/connectors", `{"title":"My books","url":"`+srv.URL+`"}`, nil)
	var added connView
	if json.Unmarshal([]byte(body), &added) != nil || added.ID != "my_books_2" {
		t.Fatalf("a second of that name: %s", body)
	}
	if res, body := e.do("POST", "/shell/connectors/_you/my_books_2/key", fmt.Sprintf(`{"key":"k-2","revision":%d}`, added.Revision), nil); res.StatusCode != 200 || !strings.Contains(body, `"headers":["Authorization"]`) {
		t.Fatalf("key: %d %s", res.StatusCode, body)
	}
	for _, addr := range []string{"http://example.test/mcp", "ftp://example.test", ""} {
		if res, _ := e.do("POST", "/shell/connectors", `{"title":"x","url":"`+addr+`"}`, nil); res.StatusCode != 400 {
			t.Fatalf("%q: %d", addr, res.StatusCode)
		}
	}
	if res, body := e.do("POST", "/shell/connections", `{"app":"demo","id":"srv","kind":"mcp","url":"`+srv.URL+`/private-address","enabled":true}`, e.as("demo", nil)); res.StatusCode != 200 {
		t.Fatalf("the app's own: %d %s", res.StatusCode, body)
	}
	if res, _ := e.do("POST", "/shell/connectors/demo/srv/remove", "", nil); res.StatusCode != 400 {
		t.Fatalf("removing an app's own: %d", res.StatusCode)
	}
	if res, body := e.do("POST", "/shell/connectors/demo/srv/disable", fmt.Sprintf(`{"revision":%d}`, e.s.registry.List("demo")[0].Revision), nil); res.StatusCode != 200 || !strings.Contains(body, `"enabled":false`) || strings.Contains(body, "private-address") {
		t.Fatalf("turning an app's own off: %d %s", res.StatusCode, body)
	}
	if res, _ := e.do("POST", "/shell/connectors/demo/srv/explode", "", nil); res.StatusCode != 400 {
		t.Fatalf("an unknown change: %d", res.StatusCode)
	}
	conns, _ := e.connectors(t)
	if len(conns) != 3 {
		t.Fatalf("connectors: %+v", conns)
	}
}

// The Assistant adds one the person describes, off and without a key, for the
// person to turn on; and says what there is.
func TestConnectorTools(t *testing.T) {
	e := newShell(t)
	tools := map[string]appTool{}
	for _, at := range e.s.appTools(nil) {
		tools[at.tool.Name] = at
	}
	add, list := tools["add_connector"], tools["list_connectors"]
	if add.run == nil || list.run == nil {
		t.Fatal("the connector tools aren't the shell's")
	}
	if r := add.run(map[string]any{"title": "Weather", "base_url": "https://weather.example.test"}); !r.IsError {
		t.Fatal("a web API without its calls")
	}
	r := add.run(map[string]any{"title": "Weather", "base_url": "https://weather.example.test", "calls": map[string]any{
		"forecast": map[string]any{"description": "The forecast for a place.", "method": "get", "path": "/forecast", "query": []any{"place"},
			"inputSchema": obj("place")},
		"bad": map[string]any{"method": "TRACE", "path": "x"},
	}})
	if !r.IsError {
		t.Fatal("a call with no path")
	}
	r = add.run(map[string]any{"title": "Weather", "base_url": "https://weather.example.test", "calls": map[string]any{
		"forecast": map[string]any{"description": "The forecast for a place.", "method": "get", "path": "/forecast", "query": []any{"place"},
			"inputSchema": obj("place")},
	}})
	if r.IsError {
		t.Fatalf("add: %s", textOf(r))
	}
	conns, _ := e.connectors(t)
	if len(conns) != 1 || conns[0].Enabled || conns[0].From != "assistant" || conns[0].App != yours || conns[0].Kind != "http" {
		t.Fatalf("added: %+v", conns)
	}
	if out := textOf(list.run(nil)); !strings.Contains(out, "Weather (http, the person's own, off)") {
		t.Fatalf("list: %s", out)
	}
	if res, body := e.do("POST", "/shell/connectors/_you/weather/enable", fmt.Sprintf(`{"revision":%d}`, conns[0].Revision), nil); res.StatusCode != 200 || e.s.g.Node("weather_forecast") == nil {
		t.Fatalf("turned on: %d %s", res.StatusCode, body)
	}
}

func TestAgentConnectorAddressAndChanges(t *testing.T) {
	srv := mcpStandIn()
	t.Cleanup(srv.Close)
	e := newShell(t)
	address := srv.URL + "/private-fixture?path=hidden-fixture"
	e.agentsReach(t, address)
	check := func(method, path, payload string, status int) string {
		t.Helper()
		res, body := e.do(method, path, payload, nil)
		if res.StatusCode != status || strings.Contains(body, "private-fixture") || strings.Contains(body, "hidden-fixture") {
			t.Fatalf("%s %s sent a private path or returned %d, wanted %d", method, path, res.StatusCode, status)
		}
		return body
	}
	check("GET", "/shell/connectors/found", "", 200)
	body := check("POST", "/shell/connectors", `{"from":"claude-code","name":"standin"}`, 200)
	var v connView
	if json.Unmarshal([]byte(body), &v) != nil || v.URL != srv.URL+"/…" {
		t.Fatal("import did not shorten the destination")
	}
	check("GET", "/shell/connectors", "", 200)
	check("GET", "/shell/connections?app=_you", "", 200)
	const path = "/shell/connectors/_you/standin/"
	check("POST", path+"disable", fmt.Sprintf(`{"revision":%d}`, v.Revision), 200)
	for _, action := range []string{"key", "enable", "disable", "rediscover", "signin", "signout", "remove"} {
		check("POST", path+action, fmt.Sprintf(`{"revision":%d,"key":"changed"}`, v.Revision), 409)
		check("POST", path+action, `{"key":"changed"}`, 409)
	}
	check("POST", path+"key", fmt.Sprintf(`{"revision":%d,"key":false}`, v.Revision+1), 400)
	check("POST", path+"key", fmt.Sprintf(`{"revision":%d}`, v.Revision+1), 400)
	check("POST", path+"key", fmt.Sprintf(`{"revision":%d,"key":"fixture"}`, v.Revision+1), 200)
	e.s.registry.mu.Lock()
	defer e.s.registry.mu.Unlock()
	c := e.s.registry.conns["_you.standin"]
	if c == nil || c.URL != address || c.Enabled || c.Headers["Authorization"] != "Bearer fixture" {
		t.Fatal("registry changed destination or applied a stale edit")
	}
}

func TestConnectorGrantGeneration(t *testing.T) {
	e := newShell(t)
	r := e.s.registry
	c, err := r.Put(&connection{App: yours, ID: "items", Kind: "http", Enabled: true, BaseURL: "https://items.example", Nodes: map[string]*graph.Node{
		"list": {Behind: &graph.Behind{Call: json.RawMessage(`{"path":"/items","method":"GET"}`)}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	plan := func() *graph.Request {
		t.Helper()
		n := e.s.g.Node("items_list")
		req, err := e.s.g.Plan(n, nil)
		if err != nil || req == nil {
			t.Fatalf("plan: %v", err)
		}
		return req
	}
	grant, err := r.SetApps(yours, c.ID, []string{"demo"}, nil, c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	owner, borrowed := plan(), plan()
	borrowed.Origin = &graph.Origin{App: "demo"}
	borrowed.BindCaller()
	if !borrowed.Current() {
		t.Fatal("fresh grant expired")
	}
	removed, err := r.SetApps(yours, c.ID, nil, grant.Apps, grant.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = r.SetApps(yours, c.ID, grant.Apps, nil, removed.Revision); err != nil {
		t.Fatal(err)
	}
	reshared := plan()
	reshared.Origin = &graph.Origin{App: "demo"}
	reshared.BindCaller()
	if borrowed.Current() || !owner.Current() || !reshared.Current() || borrowed.Target == reshared.Target || borrowed.Digest == reshared.Digest {
		t.Fatal("share generation did not isolate borrowed approvals")
	}
}

func TestOfflineConnectionCollision(t *testing.T) {
	e := newShell(t)
	r := e.s.registry
	if _, err := r.Put(&connection{App: yours, ID: "stock", Kind: "http", Enabled: true, BaseURL: "https://stock.example", Nodes: map[string]*graph.Node{
		"find": {Behind: &graph.Behind{Call: json.RawMessage(`{"path":"/stock","method":"GET"}`)}},
	}}); err != nil {
		t.Fatal(err)
	}
	src := appFolder(t, map[string]string{"app.json": `{"id":"fresh","graph":{"nodes":{"stock_find":{"description":"Conflict"}}}}`})
	for _, fallback := range []bool{false, true} {
		if fallback {
			if err := os.Rename(r.file, r.fallback); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := installFolder(e.data, src, nil); err == nil {
			t.Fatal("offline install accepted an existing connector's tool")
		}
		if _, ok := e.s.installed("fresh"); ok {
			t.Fatal("collision installed the candidate")
		}
		if fallback && !exists(r.fallback) {
			t.Fatal("offline preflight rewrote a pending recovery file")
		}
	}
}

func TestConnectorGrantAfterReplacement(t *testing.T) {
	e := newShell(t)
	r := e.s.registry
	c, err := r.Put(&connection{App: yours, ID: "private", Kind: "http", Enabled: true, BaseURL: "https://host.example"})
	if err != nil {
		t.Fatal(err)
	}
	replaceFromFile(t, e, "demo")
	all, apps := e.connectors(t)
	if len(all) != 1 || all[0].Revision != c.Revision || len(apps) != 1 || apps[0].Installation == "" {
		t.Fatal("an unrelated connector changed or the new app has no installation")
	}
	const path = "/shell/connectors/_you/private/apps"
	body := fmt.Sprintf(`{"revision":%d,"apps":["demo"]`, c.Revision)
	for _, suffix := range []string{`}`, `,"installations":{"demo":"old"}}`} {
		if res, _ := e.do("POST", path, body+suffix, asJSON); res.StatusCode != 409 || r.Lets("_you.private", "demo") {
			t.Fatalf("stale app received grant: %d", res.StatusCode)
		}
	}
	if res, _ := e.do("POST", path, body+`,"installations":{"demo":"`+apps[0].Installation+`"}}`, asJSON); res.StatusCode != 200 || !r.Lets("_you.private", "demo") {
		t.Fatalf("new grant: %d", res.StatusCode)
	}
	replaceFromFile(t, e, "demo")
	if r.Lets("_you.private", "demo") {
		t.Fatal("grant transferred to next installation")
	}
}

func TestRejectCollidingCallNames(t *testing.T) {
	e := newShell(t)
	_, err := e.s.addConnector("Books", "", "https://example.invalid", map[string]callSpec{"getItems": {Method: "GET", Path: "/all"}, "get_items": {Method: "POST", Path: "/one"}}, nil, "assistant", false)
	if err == nil {
		t.Error("accepted ambiguous connector")
	}
	for _, a := range e.s.connectorTools() {
		if a.tool.Name == "add_connector" {
			for _, method := range []any{42, nil} {
				out := a.run(map[string]any{"title": "Other", "base_url": "https://example.invalid", "calls": map[string]any{"foo": map[string]any{"method": method, "path": "/one"}}})
				if !out.IsError {
					t.Errorf("invalid method %v became GET", method)
				}
			}
		}
	}
}

func TestRejectedHeaderEditPreservesConnection(t *testing.T) {
	e := newShell(t)
	r := e.s.registry
	c, err := r.Put(&connection{App: "demo", ID: "fixture", Kind: "http", BaseURL: "https://example.invalid", Headers: map[string]string{"X-Key": "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{`{"headers":{"X-Key":123}}`, `{"headers":{"X-Key":"ok","X-Key":""}}`, `{"headers":{"X-Key":null}}`, `{"headers":{"X-Key":""}} {}`, `null`, ""} {
		res, _ := e.do("POST", "/shell/connections/demo/fixture/headers", body, nil)
		if res.StatusCode != 400 {
			t.Errorf("invalid edit returned %d", res.StatusCode)
		}
	}
	reopened, _, err := readRegistry(r.file)
	if err != nil {
		t.Fatal(err)
	}
	if got := reopened.conns["demo.fixture"]; got.Headers["X-Key"] != "fixture" || got.Revision != c.Revision {
		t.Error("invalid edit changed saved headers or revision")
	}
}

func TestConnectorKeepsExactSchemaAndRevision(t *testing.T) {
	e := newShell(t)
	const number = json.Number("9007199254740993")
	c, err := e.s.addConnector("Exact", "", "https://example.invalid", map[string]callSpec{"lookup": {Path: "/", InputSchema: map[string]any{"type": "object", "default": number}}}, nil, "assistant", false)
	if err != nil {
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"revision":0,"Revision":%d}`, c.Revision)
	if res, _ := e.do("POST", "/shell/connectors/_you/"+c.ID+"/enable", body, nil); res.StatusCode != 400 {
		t.Errorf("conflicting revision accepted (%d)", res.StatusCode)
	}
	r, _, err := readRegistry(e.s.registry.file)
	if err != nil {
		t.Fatal(err)
	}
	got := r.conns[yours+"."+c.ID].Nodes["lookup"].InputSchema["default"]
	if got != number {
		t.Errorf("schema number changed on disk reload to %v", got)
	}
}

// Inspect the owner's view and access decisions in connector tests.
func (r *registry) List(app string) []connView {
	own, _ := r.forApp(app)
	return own
}

func (r *registry) Lets(client, app string) bool { return r.grant(client, app) != "" }

func (ts *turns) othersTool(n *graph.Node, app string) bool {
	_, allowed := ts.toolGrant(n, app)
	return !allowed
}
