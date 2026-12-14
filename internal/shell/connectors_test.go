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
	var tool string
	for deadline := time.Now().Add(5 * time.Second); tool == ""; {
		conns, _ := e.connectors(t)
		for _, c := range conns {
			if c.ID == "standin" && len(c.Tools) == 2 {
				tool = c.Tools[0].GraphName
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("its tools didn't come: %+v", conns)
		}
		time.Sleep(20 * time.Millisecond)
	}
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
	if res, _ := e.do("POST", "/shell/connectors/_you/standin/remove", "", nil); res.StatusCode != 200 || e.s.g.Node(tool) != nil {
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
	if _, body := e.do("POST", "/shell/connectors", `{"title":"My books","url":"`+srv.URL+`"}`, nil); !strings.Contains(body, `"id":"my_books_2"`) {
		t.Fatalf("a second of that name: %s", body)
	}
	if res, body := e.do("POST", "/shell/connectors/_you/my_books_2/key", `{"key":"k-2"}`, nil); res.StatusCode != 200 || !strings.Contains(body, `"headers":["Authorization"]`) {
		t.Fatalf("key: %d %s", res.StatusCode, body)
	}
	for _, addr := range []string{"http://example.test/mcp", "ftp://example.test", ""} {
		if res, _ := e.do("POST", "/shell/connectors", `{"title":"x","url":"`+addr+`"}`, nil); res.StatusCode != 400 {
			t.Fatalf("%q: %d", addr, res.StatusCode)
		}
	}
	if res, body := e.do("POST", "/shell/connections", `{"app":"demo","id":"srv","kind":"mcp","url":"`+srv.URL+`","enabled":true}`, e.as("demo", nil)); res.StatusCode != 200 {
		t.Fatalf("the app's own: %d %s", res.StatusCode, body)
	}
	if res, _ := e.do("POST", "/shell/connectors/demo/srv/remove", "", nil); res.StatusCode != 400 {
		t.Fatalf("removing an app's own: %d", res.StatusCode)
	}
	if res, body := e.do("POST", "/shell/connectors/demo/srv/disable", "", nil); res.StatusCode != 200 || !strings.Contains(body, `"enabled":false`) {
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
	for _, at := range e.s.appTools() {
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
	if res, body := e.do("POST", "/shell/connectors/_you/weather/enable", "", nil); res.StatusCode != 200 || e.s.g.Node("weather_forecast") == nil {
		t.Fatalf("turned on: %d %s", res.StatusCode, body)
	}
}
