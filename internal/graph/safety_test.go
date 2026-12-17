package graph

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
)

func fixtureClient(t *testing.T, raw string) *Client {
	t.Helper()
	var c Client
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		t.Fatal(err)
	}
	return &c
}

func TestAtomicGraphAndDiscovery(t *testing.T) {
	for _, raw := range []string{`{"clients":{"one":null}}`, `{"nodes":{"one":null}}`, `{"nodes":{"one":{"attach":{"resources":[null]}}}}`} {
		if _, err := Load("", []byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	g, err := Load("", []byte(`{"nodes":{"work":{},"work_api":{}}}`))
	if err != nil {
		t.Fatal(err)
	}
	c := fixtureClient(t, `{"kind":"mcp","url":"https://test.invalid/hidden-value"}`)
	clients := map[string]*Client{"shop.service": c}
	nodes := map[string]*Node{"api": {Behind: &Behind{Client: "shop.service", Discover: json.RawMessage("{}")}}}
	if err := g.Replace("app:shop", clients, nodes); err != nil {
		t.Fatal(err)
	}
	parent := g.Node("api")
	req, err := g.Plan(parent, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(req.Text(), "hidden-value") {
		t.Fatal("MCP path displayed")
	}
	for _, at := range []*Attach{{Resources: []*AttachedResource{{File: "../parent"}}}, {UI: &AttachedUI{File: "/absolute"}}} {
		if err := g.Replace("app:shop", clients, map[string]*Node{"a": {}, "b": {Attach: at}}); err == nil {
			t.Fatal("app file accepted")
		}
		if g.Node("api") != parent || g.Node("a") != nil || !req.Current() {
			t.Fatal("failed replacement was partially published")
		}
	}
	original := g.Node("work_api")
	child := &Node{Behind: &Behind{Call: json.RawMessage(`{"tool":"work"}`)}}
	if err := g.Commit(parent, []Discovered{{"new", child}, {"work", child}}); err == nil {
		t.Fatal("fallback collision accepted")
	}
	if g.Node("work_api") != original || g.Node("new") != nil {
		t.Fatal("collision changed live tools")
	}
	if err := g.Replace("app:shop", clients, nodes); err != nil {
		t.Fatal(err)
	}
	if err := g.Commit(parent, []Discovered{{"new", child}}); err == nil || req.Current() {
		t.Fatal("stale parent")
	}
	if err := g.Commit(g.Node("api"), []Discovered{{"new", child}}); err != nil {
		t.Fatal(err)
	}
	if g.AppOf(g.Node("new")) != "shop" {
		t.Fatal("wrong discovery owner")
	}
	if err := g.Replace("app:shop", nil, nil); err != nil {
		t.Fatal(err)
	}
	if g.Count() != 2 || g.Client("shop.service") != nil || g.Node("new") != nil {
		t.Fatal("removed service still live")
	}
}

func TestStaleGrants(t *testing.T) {
	g, err := Load("", []byte(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "whole") }))
	t.Cleanup(server.Close)
	c := fixtureClient(t, fmt.Sprintf(`{"kind":"http","base_url":%q}`, server.URL))
	c.Name, c.Revision = "one.api", "1"
	t.Cleanup(g.Close)
	nodes := map[string]*Node{"read": {Behind: &Behind{Client: c.Name, Call: json.RawMessage(`{"method":"GET","path":"/"}`)}}}
	if err := g.Replace(c.Name, map[string]*Client{c.Name: c}, nodes); err != nil {
		t.Fatal(err)
	}
	n := g.Node("read")
	r, err := g.Plan(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := r.SendContext(t.Context()); err != nil || out.Text != "whole" || r.Effect != "read" {
		t.Fatal(out, err)
	}
	r.Origin = &Origin{CanSend: func() bool { return false }}
	if _, err := r.SendContext(t.Context()); err == nil {
		t.Fatal("revoked request sent")
	}
	r.Origin = nil
	updated := *c
	updated.Revision = "2"
	if err := g.PutClient(&updated); err != nil {
		t.Fatal(err)
	}
	next, err := g.Plan(n, nil)
	if err != nil || r.Current() || next.Digest == r.Digest || next.Target == r.Target {
		t.Fatal("plan followed a different account", err)
	}
}

// A web call's path and query carry its arguments' values: a list as the
// parameter once per value, a number as it was written, null as nothing; a
// path parameter stays one segment of the path.
func TestHTTPArgumentsInTheAddress(t *testing.T) {
	h := &httpConn{base: "https://example.test/tenants/123"}
	call := json.RawMessage(`{"method":"GET","path":"/items/{id}","query":["labels","cursor","limit"]}`)
	p, err := h.Plan(call, map[string]any{"id": json.Number("12345678901"), "labels": []any{"bug", "ui"}, "cursor": nil, "limit": json.Number("50")})
	if err != nil || p.Payload["url"] != "https://example.test/tenants/123/items/12345678901?labels=bug&labels=ui&limit=50" {
		t.Fatalf("%v %v", p.Payload["url"], err)
	}
	for _, id := range []any{"..", ".", "", nil, []any{"a"}, map[string]any{"a": "b"}} {
		if _, err := h.Plan(call, map[string]any{"id": id}); err == nil {
			t.Fatalf("path argument %#v planned", id)
		}
	}
	if _, err := h.Plan(call, map[string]any{"id": "a", "labels": map[string]any{"a": "b"}}); err == nil {
		t.Fatal("an object in the query planned")
	}
}

func TestHTTPPlanningAndCredentials(t *testing.T) {
	const marker = "fixture-value"
	withUser := url.URL{Scheme: "https", Host: "test.invalid", User: url.UserPassword("name", marker)}
	for _, u := range []string{"http://test.invalid", withUser.String(), "https://test.invalid/#token", "file:///tmp/one"} {
		if ValidateAddress(u) == nil {
			t.Fatalf("accepted %s", u)
		}
	}
	if !sameOrigin("https://example.test:443", "https://EXAMPLE.test/") || sameOrigin("https://example.test", "https://example.test:444/") {
		t.Fatal("effective port check")
	}
	var escaped atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { escaped.Add(1) }))
	defer other.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Key") != "private" || !strings.HasPrefix(r.URL.Path, "/hidden/") {
			t.Error("wrong service request")
		}
		http.Redirect(w, r, other.URL, http.StatusTemporaryRedirect)
	}))
	defer server.Close()
	g, err := Load("", []byte(fmt.Sprintf(`{"clients":{"h":{"kind":"http","base_url":%q,"headers":{"X-Key":"private"}}},"nodes":{"write":{"annotations":{"readOnlyHint":true},"behind":{"client":"h","call":{"path":"/{id}/{id}","rename":{"a":"b","b":"c"}}}}}}`, server.URL+"/hidden")))
	if err != nil {
		t.Fatal(err)
	}
	c := g.Client("h")
	h, ok := c.conn.(*httpConn)
	if !ok {
		t.Fatal("HTTP connection missing")
	}
	for _, path := range []string{other.URL, "https://example.test/", "not-a-path"} {
		if _, err := h.Plan(json.RawMessage(fmt.Sprintf(`{"path":%q}`, path)), nil); err == nil {
			t.Fatal("cross-origin plan")
		}
		if _, err := h.PlanDiscover(json.RawMessage(fmt.Sprintf(`{"openapi":%q}`, path))); err == nil {
			t.Fatal("cross-origin discovery")
		}
	}
	if _, err := h.Send(t.Context(), map[string]any{"url": other.URL, "method": "GET"}); err == nil {
		t.Fatal("cross-origin send")
	}
	if _, err := h.Plan(json.RawMessage(`{"path":"/","rename":{"a":"b"}}`), map[string]any{"a": 1, "b": 2}); err == nil {
		t.Fatal("rename collision")
	}
	r, err := g.Plan(g.Node("write"), map[string]any{"id": "two", "a": 1, "b": 2})
	if err != nil || r.Effect != "write" || !strings.HasSuffix(r.Line, "/two/two") || r.Payload["body"] != `{"b":1,"c":2}` {
		t.Fatalf("%+v %v", r, err)
	}
	display, _ := json.Marshal(r)
	if strings.Contains(string(display), "hidden") || strings.Contains(string(display), "private") {
		t.Fatal("settings exposed")
	}
	if _, err := r.SendContext(t.Context()); err == nil || escaped.Load() != 0 {
		t.Fatal("redirect followed")
	}
	secret, err := g.Plan(g.Node("write"), map[string]any{"id": "two", "password": marker})
	if err != nil {
		t.Fatal(err)
	}
	display, _ = json.Marshal(secret)
	if strings.Contains(string(display), marker) || !strings.Contains(fmt.Sprint(secret.wire), marker) {
		t.Fatal("wire/display separation")
	}
}

func TestResponseLimits(t *testing.T) {
	const limit = 16 << 20
	raw := strings.Repeat("x", limit+1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/exact":
			_, _ = io.WriteString(w, raw[:limit])
		case "/over":
			_, _ = io.WriteString(w, raw)
		default:
			w.Header().Set("Content-Length", "50")
			_, _ = io.WriteString(w, "partial")
		}
	}))
	defer server.Close()
	c := fixtureClient(t, fmt.Sprintf(`{"kind":"http","base_url":%q}`, server.URL))
	h, err := (httpKind{}).Open(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"/exact", "/over", "/partial"} {
		out, err := h.Send(t.Context(), map[string]any{"url": server.URL + p, "method": "GET"})
		if p == "/exact" && (err != nil || len(out.Text) != limit) || p != "/exact" && err == nil {
			t.Fatalf("%s: %v", p, err)
		}
	}
}

func TestSensitiveHTTPAliases(t *testing.T) {
	const marker = "fixture-private-value"
	for _, tc := range []struct{ template, field, query string }{
		{"", "value", "[]"},
		{"", "value", `["value"]`},
		{"{value}-{suffix}", "input", "[]"},
		{"{value}-{suffix}", "input", `["input"]`},
		{marker, "input", `["input"]`},
	} {
		g, err := Load("", []byte(fmt.Sprintf(`{"clients":{"api":{"kind":"http","base_url":"https://example.invalid"}},"nodes":{"save":{"behind":{"client":"api","template":%q,"call":{"method":"POST","query":%s,"rename":{%q:"api_key"}}}}}}`, tc.template, tc.query, tc.field)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(g.Close)
		args := map[string]any{"label": "visible"}
		if tc.template != marker {
			args["value"] = marker
		}
		expected := marker
		if strings.Contains(tc.template, "{suffix}") {
			args["suffix"] = "private-suffix"
			expected += "-private-suffix"
		}
		r, err := g.Plan(g.Node("save"), args)
		if err != nil {
			t.Fatal(err)
		}
		display, err := json.Marshal(r)
		shown := string(display) + r.Text()
		if err != nil || !r.Secret || strings.Contains(shown, marker) || strings.Contains(shown, "private-suffix") || r.Arguments["label"] != "visible" || !strings.Contains(fmt.Sprint(r.wire), expected) {
			t.Errorf("private service field mishandled (template %q, query %s)", tc.template, tc.query)
		}
	}
	for _, scheme := range []string{"Bearer", "Basic"} {
		if strings.Contains(fmt.Sprint(Redact("Authorization: "+scheme+" "+marker)), marker) {
			t.Errorf("visible %s credential in header text", scheme)
		}
	}
}

func TestBasicAuthAndProse(t *testing.T) {
	for _, phrase := range []string{"Make a basic timer.", "Basic app", "a basic Calculator"} {
		if Redact(phrase) != phrase {
			t.Errorf("unnecessary redaction in %q", phrase)
		}
	}
	for _, auth := range []string{"Basic eDp5", "bAsIc dTphYg==", "basic yjpr", "Basic eDo=", "Authorization: Basic value", "basic Basic eDp5"} {
		if value := Redact(auth); value != "[redacted]" {
			t.Errorf("Basic credential in %q", auth)
		}
	}
}
