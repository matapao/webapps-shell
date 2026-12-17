package shell

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/resources"
)

func (e *shellEnv) resource(app, method, suffix, body string, status int) string {
	e.t.Helper()
	res, text := e.do(method, "/shell/apps/"+app+"/resources"+suffix, body, e.as(app, nil))
	if res.StatusCode != status {
		e.t.Fatalf("%s resource for %s: got %d %s, want %d", method, app, res.StatusCode, text, status)
	}
	return text
}

func (e *shellEnv) allocate(app, body string) string {
	e.t.Helper()
	raw := e.resource(app, "POST", "", body, 201)
	var info resources.Info
	if json.Unmarshal([]byte(raw), &info) != nil || info.ID == "" || info.Name == "" || info.Target == "" || info.Kind == "" {
		e.t.Fatalf("incomplete resource: %s", raw)
	}
	return info.ID
}

func TestAppResourcePermissions(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other"}`)
	c := tenantConnector(t, e, yours, "https://books.example")
	name := c.Tools[0].GraphName
	body := fmt.Sprintf(`{"kind":"connector","name":"work","target":%q}`, name)
	for _, h := range []map[string]string{nil, e.as("other", nil)} {
		if res, _ := e.do("POST", "/shell/apps/demo/resources", body, h); res.StatusCode != 404 {
			t.Fatalf("foreign allocation: %d", res.StatusCode)
		}
	}
	e.resource("demo", "POST", "", body, 400)
	c = shareBooks(t, e, c, []string{"demo", "other"})
	for _, bad := range []string{`,"app":"other"`, `,"id":"guess"`, `,"name":"again"`, `,"method":"GET"`, `,"address":"https://elsewhere.example/"`} {
		e.resource("demo", "POST", "", strings.TrimSuffix(body, "}")+bad+"}", 400)
	}
	a, b := e.allocate("demo", body), e.allocate("other", body)
	e.resource("demo", "POST", "", body, 409)
	e.resource("other", "DELETE", "/"+a, "", 404)
	if list := e.resource("demo", "GET", "", "", 200); !strings.Contains(list, a) || strings.Contains(list, b) || strings.Contains(list, "fixture-") || strings.Contains(list, "private-note") {
		t.Fatal("wrong app resource view", list)
	}

	admit := func(app, tool, instance string, want bool) toolUse {
		t.Helper()
		spec := turnSpec{App: app, SkipUnavailable: true, Tools: raws(fmt.Sprintf(`{"name":%q,"instance":%q}`, tool, instance))}
		if err := e.s.turns.validateTurnTools(&spec); (err == nil) != want {
			t.Fatalf("%s %s allowed=%t: %v", app, tool, want, err)
		}
		if !want {
			return toolUse{}
		}
		return spec.uses[0]
	}
	one, two := admit("demo", name, a, true), admit("other", name, b, true)
	admit("demo", name, b, false)
	admit("demo", "demo_send", a, false)
	admit("demo", "missing", a, false)
	c = shareBooks(t, e, c, []string{"other"})
	shareBooks(t, e, c, []string{"demo", "other"})
	if e.s.turns.currentTool(one, "demo") != nil || e.s.turns.currentTool(two, "other") == nil {
		t.Fatal("regrant changed the wrong binding")
	}
	admit("demo", name, a, false)
	if got := e.allocate("demo", body); got == a {
		t.Fatal("regrant reused old instance")
	}
}

func TestTurnInstanceBindings(t *testing.T) {
	e := newShell(t)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-demo" || r.Header.Get("X-WebApps-Instance") != "" {
			t.Error("wrong service headers")
		}
		if strings.HasSuffix(r.URL.Path, "/large") {
			writeJSON(w, 200, map[string]string{"content": strings.Repeat("continued ", 2200)})
			return
		}
		writeJSON(w, 200, map[string]string{"connection": r.RemoteAddr})
	}))
	defer api.Close()
	tool := tenantConnector(t, e, "demo", api.URL).Tools[0].GraphName
	reserve := func(label string) string {
		return e.allocate("demo", fmt.Sprintf(`{"kind":"connector","name":%q,"target":%q}`, label, tool))
	}
	x, y := reserve("left"), reserve("right")
	bind := func(name, id, alias string) string {
		return fmt.Sprintf(`{"name":%q,"instance":%q,"as":%q}`, name, id, alias)
	}
	left, right := bind(tool, x, "left_read"), bind(tool, y, "right_read")
	ts := e.s.turns
	spec := turnSpec{App: "demo", Tools: raws(left, right)}
	if err := ts.validateTurnTools(&spec); err != nil {
		t.Fatal(err)
	}
	tr := &turn{ID: "two-bindings", spec: spec}
	cs := connectTurn(t, e, tr)
	call := func(alias string, wantError bool) string {
		t.Helper()
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: alias, Arguments: map[string]any{"reader": "test"}})
		if err != nil || res.IsError != wantError {
			t.Fatalf("calling %s: %v %v", alias, res, err)
		}
		return textOf(res)
	}
	a, b := call("left_read", false), call("right_read", false)
	if a == b || !strings.Contains(a, "connection") || call("left_read", false) != a {
		t.Fatalf("pools not distinct and reusable: %q %q", a, b)
	}
	spec.Graph = &turnGraph{Entry: "entry", Nodes: []graphNode{{ID: "entry", Exports: []string{"right_read"}}}}
	subset := connectTurn(t, e, &turn{ID: tr.ID, spec: spec})
	tools, err := subset.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var present []string
	for _, tool := range tools.Tools {
		if tool.Name != "graph_result" {
			present = append(present, tool.Name)
		}
	}
	if len(present) != 1 || present[0] != "right_read" {
		t.Fatalf("wrong export set: %v", present)
	}
	// This subagent is in the same turn, but only exports the other channel.
	page, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "left_read", Arguments: map[string]any{"reader": "large"}})
	if err != nil || page.IsError {
		t.Fatal("large response missing", err)
	}
	_, cue, ok := strings.Cut(textOf(page), "graph_result ")
	var args map[string]any
	if !ok || json.Unmarshal([]byte(cue), &args) != nil {
		t.Fatal("missing continuation")
	}
	readPage := func(agent *mcp.ClientSession, allowed bool) {
		t.Helper()
		out, err := agent.CallTool(t.Context(), &mcp.CallToolParams{Name: "graph_result", Arguments: args})
		if err != nil || out.IsError == allowed {
			t.Fatalf("continuation allowed=%t: %v", allowed, err)
		}
	}
	readPage(cs, true)
	readPage(subset, false)
	// Even with the same instance, a question has its own results. A
	// result id passed in a question cannot grant access to another call.
	question := connectNode(t, e, &turn{ID: tr.ID, spec: tr.spec}, "two-bindings-a1")
	readPage(question, false)
	childPage, err := question.CallTool(t.Context(), &mcp.CallToolParams{Name: "left_read", Arguments: map[string]any{"reader": "large"}})
	if err != nil || childPage.IsError {
		t.Fatal("question lost its own tool", err)
	}
	parentArgs := args
	args = nil
	if _, cue, ok := strings.Cut(textOf(childPage), "graph_result "); !ok || json.Unmarshal([]byte(cue), &args) != nil {
		t.Fatal("missing question continuation")
	}
	readPage(question, true)
	readPage(cs, false)
	readPage(connectNode(t, e, &turn{ID: tr.ID, spec: tr.spec}, "two-bindings-a2"), false)
	args = parentArgs
	e.resource("demo", "DELETE", "/"+x, "", 204)
	readPage(cs, false)
	if reserve("left") == x {
		t.Fatal("reused released ID")
	}
	call("left_read", true)
	if call("right_read", false) != b {
		t.Fatal("sibling instance was affected by release")
	}
}

func TestRejectAmbiguousInstanceOptions(t *testing.T) {
	e := newShell(t)
	id := e.allocate("demo", `{"kind":"connector","name":"left","target":"demo_send"}`)
	for _, s := range []string{`"instance":null`, `"instance":""`, `"as":"no_instance"`, `"instance":1`, `"instance":"a","instance":"b"`, `"instance":"a","as":null`, `"instance":"a","as":"___"`} {
		if _, err := parseTool([]byte(`{"name":"demo_send",` + s + "}")); err == nil {
			t.Error("accepted", s)
		}
	}
	s := turnSpec{App: "demo", Tools: raws(`"demo-send"`, fmt.Sprintf(`{"name":"demo_send","instance":%q,"as":"demo-send"}`, id))}
	if err := e.s.turns.validateTurnTools(&s); err == nil {
		t.Fatal("one graph export could select two tools")
	}
}

func TestGrantedHTTPSInstances(t *testing.T) {
	e := newShell(t)
	started := make(chan struct{}, 1)
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, found := r.Header["X-Webapps-Instance"]; found || r.Header.Get("Authorization") != "test auth" {
			t.Error("unexpected forwarded headers")
		}
		if r.Method == "POST" {
			started <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-t.Context().Done():
			}
			return
		}
		writeJSON(w, 200, r.RemoteAddr)
	}))
	t.Cleanup(api.Close)
	old := reachTransport
	reachTransport = api.Client().Transport
	defer func() { reachTransport = old }()
	manifest := func(app, path string) string {
		return fmt.Sprintf(`{"id":%q,"https":[{"name":"read","method":"GET","url":%q},{"name":"read","method":"POST","url":%q}]}`, app, api.URL+path, api.URL+path)
	}
	update := func(path string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(e.data, "apps", "demo", "app.json"), []byte(manifest("demo", path)), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := e.s.addApp(appDir(e.data, "demo"), "test", false); err != nil {
			t.Fatal(err)
		}
	}
	update("/one")
	installAnother(t, e, manifest("other", "/one"))
	const def = `{"kind":"https","name":"work","target":"read","method":"GET"}`
	a, b := e.allocate("demo", def), e.allocate("other", def)
	c := e.allocate("demo", strings.Replace(def, "work", "private", 1))
	get := func(app, id string, status int) string {
		t.Helper()
		h := e.as(app, map[string]string{"X-Authorization": "test auth", "X-WebApps-Instance": id})
		res, text := e.do("GET", "/shell/apps/"+app+"/https/read", "", h)
		if res.StatusCode != status {
			t.Fatalf("%s GET got %d %s, want %d", app, res.StatusCode, text, status)
		}
		return text
	}
	// Saturate one installation without relying on socket or timer scheduling.
	scope := e.s.resourceScope("demo")
	for range resources.MaxPerApp - 1 {
		finish := e.s.resources.BeginUse(scope)
		if finish == nil {
			t.Fatal("request capacity exhausted early")
		}
		t.Cleanup(finish)
	}
	last := e.s.resources.BeginUse(scope)
	if last == nil {
		t.Fatal("last request slot refused")
	}
	get("demo", a, 429)
	if res, _ := e.do("GET", "/shell/apps/demo/https/read", "", e.as("demo", nil)); res.StatusCode != 429 || res.Header.Get("X-Webapps-Shell") != "refused" {
		t.Fatal("one-shot request bypassed the budget", res.StatusCode)
	}
	get("other", b, 200)
	last()
	one, two := get("demo", a, 200), get("other", b, 200)
	if one == two || one == get("demo", c, 200) || one != get("demo", a, 200) {
		t.Fatal("wrong pool for page grant")
	}
	get("demo", "", 403)
	get("demo", b, 403)
	if res, _ := e.do("POST", "/shell/apps/demo/https/read", "", e.as("demo", map[string]string{"X-WebApps-Instance": a})); res.StatusCode != 403 {
		t.Fatal("wrong instance method", res.StatusCode)
	}
	e.resource("demo", "DELETE", "/"+c, "", 204)
	get("demo", c, 403)
	for _, named := range []bool{true, false} {
		h := e.as("demo", map[string]string{"X-Authorization": "test auth"})
		if named {
			h["X-WebApps-Instance"] = e.allocate("demo", strings.NewReplacer("GET", "POST", "work", "write").Replace(def))
		}
		done := make(chan int, 1)
		go func() {
			res, _ := e.do("POST", "/shell/apps/demo/https/read", "", h)
			done <- res.StatusCode
		}()
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			t.Fatal("no service request")
		}
		if named {
			e.resource("demo", "DELETE", "/"+h["X-WebApps-Instance"], "", 204)
		} else {
			update("/two")
		}
		select {
		case status := <-done:
			if status != 502 {
				t.Fatal("delivered retired request", status)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("inflight channel was not closed")
		}
	}
	get("demo", a, 403)
	if get("other", b, 200) != two {
		t.Fatal("unrelated app lost its channel")
	}
	update("/one")
	get("demo", a, 403)
	g := Grant{Name: "read", Method: "GET", URL: api.URL}
	if _, status := httpsGrant(AppInfo{HTTPS: []Grant{g, g}}, "read", "GET"); status != 403 {
		t.Fatal("ambiguous grant accepted")
	}
}
