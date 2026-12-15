package graph

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// HTTP peers may attach state to a TCP connection, MCP peers to a session.
// Each scope must be reusable across tools, and never by another scope.
func TestConnectorChannels(t *testing.T) {
	t.Run("http", func(t *testing.T) {
		checkChannels(t, `{"kind":"http","base_url":%q}`, `{"method":"GET"}`, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(r.RemoteAddr)
		}))
	})
	t.Run("mcp", func(t *testing.T) {
		svc := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
		svc.AddTool(&mcp.Tool{Name: "read", InputSchema: obj()}, func(_ context.Context, r *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: r.Session.ID()}}}, nil
		})
		h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return svc }, nil)
		checkChannels(t, `{"kind":"mcp","url":%q}`, `{"tool":"read"}`, h)
	})
}

func checkChannels(t *testing.T, config, call string, h http.Handler) {
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Account") != "fixture" {
			t.Error("channel lost configured credentials")
		}
		h.ServeHTTP(w, r)
	}))
	defer up.Close()
	g, err := Load("", []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	const name = "owner.api"
	c := fixtureClient(t, fmt.Sprintf(config, up.URL))
	c.Headers = map[string]string{"X-Account": "fixture"}
	var revoked atomic.Bool
	c.SharingRevision = func(app string) string {
		if app == "a" && !revoked.Load() || app == "b" {
			return "first"
		}
		return ""
	}
	tool := &Node{Behind: &Behind{Client: name, Call: json.RawMessage(call)}}
	if err := g.Replace(name, map[string]*Client{name: c}, map[string]*Node{"read": tool, "alias": tool}); err != nil {
		t.Fatal(err)
	}
	plan := func(node string, o Origin) *Request {
		t.Helper()
		r, err := g.Plan(g.Node(node), nil)
		if err != nil {
			t.Fatal(err)
		}
		r.Origin = &o
		r.BindCaller()
		return r
	}
	send := func(r *Request) string {
		t.Helper()
		out, err := r.SendContext(t.Context())
		if err != nil || out.Text == "" {
			t.Fatal("missing channel", err)
		}
		return out.Text
	}
	seen, targets := map[string]bool{}, map[string]bool{}
	var active []*Request
	for _, o := range []Origin{{}, {App: "owner"}, {App: "a"}, {App: "b"}, {App: "owner", Instance: "x"},
		{App: "a", Instance: "x"}, {App: "a", Instance: "y"}, {App: "b", Instance: "x"}, {App: "a", Installation: "new", Instance: "x"}} {
		if o.Instance != "" {
			if err := g.Allocate(g.Node("read"), &o); err != nil || !g.HasInstance(name, o.Identity()) {
				t.Fatal("allocation failed", err)
			}
		}
		r := plan("read", o)
		session := send(r)
		if seen[session] || session != send(plan("alias", o)) {
			t.Fatalf("%+v did not have its own reusable connection", o.Identity())
		}
		if o.App != "" && targets[r.Target] {
			t.Fatal("different channels shared an app approval")
		}
		seen[session] = true
		if o.App != "" {
			targets[r.Target] = true
		}
		active = append(active, r)
	}
	x := Origin{App: "a", Instance: "x"}
	g.Release(name, (&Origin{App: "a"}).Identity())
	g.Release(name, x.Identity())
	if g.HasInstance(name, x.Identity()) || plan("read", x).Current() {
		t.Fatal("a released instance reopened on use")
	}
	for _, r := range active {
		if r.Current() == (r.Origin.Identity() == x.Identity()) {
			t.Fatal("release affected the wrong scope")
		}
	}
	revoked.Store(true)
	if g.HasInstance(name, (&Origin{App: "a", Instance: "y"}).Identity()) || g.Allocate(g.Node("read"), &x) == nil {
		t.Fatal("revoked grant accepted before channel cleanup")
	}
	g.Revoke(name, "a")
	for _, r := range active {
		if r.Current() == (r.Origin.App == "a") || (r.lifetime.Err() != nil) != (r.Origin.App == "a") {
			t.Fatal("grant withdrawal affected the wrong scope")
		}
	}
}

func TestInstanceAuthorization(t *testing.T) {
	g, err := Load("", []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	c := fixtureClient(t, `{"kind":"http","base_url":"http://127.0.0.1:9"}`)
	const key = "owner.api"
	clients := map[string]*Client{key: c}
	nodes := map[string]*Node{
		"read": {Behind: &Behind{Client: key, Call: json.RawMessage(`{"method":"GET"}`)}},
		"find": {Behind: &Behind{Client: key, Discover: json.RawMessage(`{"openapi":"/"}`)}},
	}
	if err := g.Replace(key, clients, nodes); err != nil {
		t.Fatal(err)
	}
	n := g.Node("read")
	owner := &Origin{App: "owner", Instance: "one"}
	for _, o := range []*Origin{nil, {App: "owner"}, {Instance: "one"}, {App: "stranger", Instance: "one"},
		{App: "owner", Instance: "one", CanSend: func() bool { return false }}} {
		if g.Allocate(n, o) == nil {
			t.Fatal("missing authorization or identity accepted")
		}
	}
	if g.Allocate(g.Node("find"), owner) == nil || g.Allocate(n, owner) != nil || g.Allocate(n, owner) == nil {
		t.Fatal("only the first allocation through a callable tool should succeed")
	}
	r, err := g.Plan(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Origin = owner
	if r.Current() {
		t.Fatal("unbound instance fell back to the operator")
	}
	r.BindCaller()
	owner.Instance = "two"
	if r.Current() {
		t.Fatal("an approved request changed instances")
	}
	owner.Instance = "one"
	if err := g.Replace(key, clients, nodes); err != nil {
		t.Fatal(err)
	}
	if r.Current() || g.HasInstance(key, owner.Identity()) || g.Allocate(n, owner) == nil {
		t.Fatal("an instance or stale tool crossed client generations")
	}
	n = g.Node("read")
	if err := g.Allocate(n, owner); err != nil {
		t.Fatal(err)
	}
	r, err = g.Plan(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Origin = owner
	r.BindCaller()
	owner.CanSend = func() bool {
		g.Release(key, owner.Identity())
		return true
	}
	if r.Current() {
		t.Fatal("instance released during authorization remained current")
	}
}
