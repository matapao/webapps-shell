package shell

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
)

func tenantConnector(t *testing.T, e *shellEnv, owner, address string) connView {
	t.Helper()
	v, err := e.s.registry.Put(&connection{
		App: owner, ID: "books", Kind: "http", Enabled: true, BaseURL: address + "/" + owner,
		Headers: map[string]string{"Authorization": "Bearer fixture-" + owner},
		Meta:    json.RawMessage(`{"note":"private-note"}`),
		Nodes: map[string]*graph.Node{"find": {InputSchema: obj("reader"), Behind: &graph.Behind{
			Call: json.RawMessage(`{"method":"GET","path":"/find/{reader}"}`),
		}}},
	})
	if err != nil || len(v.Tools) != 1 {
		t.Fatalf("register %s: %v, %d tools", owner, err, len(v.Tools))
	}
	return v
}

func shareBooks(t *testing.T, e *shellEnv, v connView, apps []string) connView {
	t.Helper()
	next, err := e.s.registry.SetApps(v.App, v.ID, apps, v.Apps, v.Revision)
	if err != nil {
		t.Fatal(err)
	}
	return next
}

func TestIndependentConnectorGrants(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other"}`)
	r, ts := e.s.registry, e.s.turns
	c := tenantConnector(t, e, yours, "https://books.example")
	tool := c.Tools[0].GraphName
	both := []string{"demo", "other"}
	c = shareBooks(t, e, c, both)
	admit := func(app string) toolUse {
		t.Helper()
		spec := turnSpec{App: app, Tools: raws(`"` + tool + `"`)}
		if err := ts.validateTurnTools(&spec); err != nil {
			t.Fatal(err)
		}
		return spec.uses[0]
	}
	plan := func(g *graph.Graph, app string) *graph.Request {
		t.Helper()
		p, err := g.Plan(g.Node(tool), map[string]any{"reader": app})
		if err != nil || p == nil {
			t.Fatalf("plan: %v", err)
		}
		p.Origin = &graph.Origin{App: app}
		p.BindCaller()
		return p
	}
	a, b := admit("demo"), admit("other")
	first, second := plan(e.s.g, "demo"), plan(e.s.g, "other")
	c = shareBooks(t, e, c, both[1:])
	if first.Current() || ts.currentTool(a, "demo") != nil || plan(e.s.g, "demo").Current() {
		t.Error("a withdrawn grant was still usable")
	}
	shareBooks(t, e, c, both)
	if first.Current() || ts.currentTool(a, "demo") != nil || ts.currentTool(admit("demo"), "demo") == nil {
		t.Error("new permission did not distinguish old and new turns")
	}
	if !second.Current() || ts.currentTool(b, "other") == nil {
		t.Error("sharing edits expired another app's call")
	}
	g, err := graph.Load("", []byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	defer g.Close()
	if err := validateOfflineConnections(e.data, g); err != nil {
		t.Fatal(err)
	}
	if plan(g, "other").Target != second.Target || plan(g, "demo").Target == first.Target {
		t.Error("reopened grants did not match the saved permissions")
	}
	if err := r.ForgetApp("demo"); err != nil || ts.currentTool(admit("other"), "other") == nil || !second.Current() {
		t.Fatalf("app removal affected another app: %v", err)
	}
}

// All apps use the same connection and tool names. Calls on their own
// credentials and on one shared account must take different approval paths.
func TestManyAppsUsingConnectors(t *testing.T) {
	e := newShell(t)
	apps := []string{"demo", "north-east", "east-north"}
	for len(apps) < 24 {
		apps = append(apps, fmt.Sprintf("team-%02d", len(apps)))
	}
	for _, app := range apps[1:] {
		installAnother(t, e, fmt.Sprintf(`{"id":%q,"name":%q}`, app, app))
	}
	type delivery struct{ path, auth string }
	got := make(chan delivery, 2*len(apps)+1)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		got <- delivery{req.URL.Path, req.Header.Get("Authorization")}
		writeJSON(w, 200, map[string]string{"path": req.URL.Path})
	}))
	defer api.Close()
	r, g, srv := e.s.registry, e.s.g, e.s.srv
	c := shareBooks(t, e, tenantConnector(t, e, yours, api.URL), apps)
	private := make(map[string]string, len(apps))
	for _, app := range apps {
		private[app] = tenantConnector(t, e, app, api.URL).Tools[0].GraphName
	}
	all, users := e.connectors(t)
	if len(all) != len(apps)+1 || len(users) != len(apps) {
		t.Fatalf("got %d connectors and %d installed apps", len(all), len(users))
	}
	for _, u := range users {
		if !slices.Equal(u.Own, []string{"books"}) || !slices.Equal(u.Uses, []string{"_you.books"}) {
			t.Fatalf("wrong assignments for %s", u.ID)
		}
	}
	if info, err := os.Stat(r.file); err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0 {
		t.Fatalf("registry should be private to the user: %v", err)
	}
	items := map[string]string{}
	want := map[string]string{}
	for i, app := range apps {
		other := apps[(i+1)%len(apps)]
		headers := e.as(app, nil)
		res, body := e.do("GET", "/shell/connections?app="+app, "", headers)
		var views struct{ Connections, Shared []connView }
		if res.StatusCode != 200 || json.Unmarshal([]byte(body), &views) != nil || len(views.Connections) != 1 || views.Connections[0].App != app ||
			len(views.Shared) != 1 || views.Shared[0].App != yours || views.Shared[0].Meta != nil || len(views.Shared[0].Apps) != 0 || strings.Contains(body, "fixture-") {
			t.Fatalf("wrong connections for %s", app)
		}
		if err := e.s.turns.validateTurnTools(&turnSpec{App: app, Tools: raws(`"` + private[other] + `"`)}); err == nil {
			t.Fatalf("%s was given %s's private tool", app, other)
		}
		for _, name := range []string{private[app], c.Tools[0].GraphName} {
			n := g.Node(name)
			p, err := g.Plan(n, map[string]any{"reader": app})
			if err != nil || p == nil {
				t.Fatalf("plan: %v", err)
			}
			p.Origin = &graph.Origin{App: app, Turn: "turn-" + app, Installation: metaOf(e.data, app).Installation}
			p.AutoInbox = true
			id := srv.Start(n, p, "app rule").ID
			h, ok := srv.Held(id)
			if !ok || h.Owner != "turn-"+app {
				t.Fatalf("missing call for %s", app)
			}
			if name == private[app] {
				want["/"+app+"/find/"+app] = "Bearer fixture-" + app
			} else {
				if h.Done || h.Waiting == "" {
					t.Fatalf("shared call for %s did not wait", app)
				}
				items[app] = h.Waiting
			}
		}
	}
	shareBooks(t, e, c, apps[1:])
	for i, app := range apps[1:] {
		res, body := e.do("GET", "/boxes?all=1", "", e.as(app, nil))
		if res.StatusCode != 200 || !strings.Contains(body, items[app]) || strings.Contains(body, items[apps[i]]) || strings.Contains(body, "fixture-") {
			t.Fatalf("wrong outbox for %s", app)
		}
		res, _ = e.do("POST", "/boxes/"+items[app]+"/approve", `{}`, nil)
		if res.StatusCode != 200 {
			t.Fatalf("approve %s: %d", app, res.StatusCode)
		}
		want["/"+yours+"/find/"+app] = "Bearer fixture-" + yours
	}
	deadline := time.NewTimer(10 * time.Second)
	defer deadline.Stop()
	for len(want) > 0 {
		select {
		case d := <-got:
			if expected, ok := want[d.path]; !ok || expected != d.auth {
				t.Fatalf("unexpected path or credentials for %s", d.path)
			}
			delete(want, d.path)
		case <-deadline.C:
			t.Fatalf("%d calls did not arrive", len(want))
		}
	}
}

// The same aliases select two instances in every app. Hold all their calls
// together, then withdraw a whole grant, reject one send and release one reply.
func TestSharedConnectorInstances(t *testing.T) {
	const callers = 4
	e := newShell(t)
	apps := []string{"demo"}
	for len(apps) < callers {
		app := fmt.Sprintf("team-%d", len(apps))
		installAnother(t, e, fmt.Sprintf(`{"id":%q}`, app))
		apps = append(apps, app)
	}
	var sent atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture-"+yours || r.Header.Get("X-WebApps-Instance") != "" {
			t.Error("wrong service headers")
		}
		sent.Add(1)
		writeJSON(w, 200, map[string]string{"path": r.URL.Path})
	}))
	defer api.Close()
	c := shareBooks(t, e, tenantConnector(t, e, yours, api.URL), apps)
	tool := c.Tools[0].GraphName
	reject, release := apps[1]+"-left", apps[2]+"-right"
	var calls sync.WaitGroup
	deadline := time.Now().Add(15 * time.Second)
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	defer calls.Wait()
	ids := map[string]string{}
	for _, app := range apps {
		tr := &turn{ID: "turn-" + app, spec: turnSpec{App: app}}
		for _, alias := range []string{"left", "right"} {
			id := e.allocate(app, fmt.Sprintf(`{"kind":"connector","name":%q,"target":%q}`, alias, tool))
			ids[app+"-"+alias] = id
			tr.spec.Tools = append(tr.spec.Tools, json.RawMessage(fmt.Sprintf(`{"name":%q,"instance":%q,"as":%q}`, tool, id, alias)))
		}
		if err := e.s.turns.validateTurnTools(&tr.spec); err != nil {
			t.Fatal(err)
		}
		cs := connectTurn(t, e, tr)
		for _, u := range tr.spec.uses {
			calls.Go(func() {
				reader := app + "-" + u.name
				out, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: u.name, Arguments: map[string]any{"reader": reader}})
				blocked := app == apps[0] || reader == reject || reader == release
				if err != nil || out == nil || out.IsError != blocked || !blocked && !strings.Contains(textOf(out), "/find/"+reader) {
					t.Errorf("wrong result for %s: %v %v", reader, out, err)
				}
			})
		}
	}
	pending := func(box string, want int) []gates.BoxItem {
		t.Helper()
		for {
			res, raw := e.do("GET", "/boxes", "", nil)
			var items []gates.BoxItem
			if res.StatusCode != 200 || json.Unmarshal([]byte(raw), &items) != nil || time.Now().After(deadline) {
				t.Fatalf("waiting for %d %s items, got %d", want, box, len(items))
			}
			if len(items) != want || slices.ContainsFunc(items, func(it gates.BoxItem) bool { return it.Box != box }) {
				runtime.Gosched()
				continue
			}
			for _, it := range items {
				reader, _ := it.Request.Arguments["reader"].(string)
				if !it.Borrowed || it.Turn != "turn-"+it.App || !strings.HasPrefix(reader, it.App+"-") || it.Instance == "" || ids[reader] != it.Instance {
					t.Fatalf("wrong %s binding for %s", box, reader)
				}
			}
			return items
		}
	}
	decide := func(it gates.BoxItem, action string) {
		t.Helper()
		body := fmt.Sprintf(`{"instance":%q}`, it.Instance)
		if res, _ := e.do("POST", "/boxes/"+it.ID+"/"+action, body, e.as(it.App, nil)); res.StatusCode != 200 {
			t.Fatalf("%s %s for %s: %d", action, it.Box, it.App, res.StatusCode)
		}
	}
	outbox := pending("outbox", 2*callers)
	shareBooks(t, e, c, apps[1:])
	for _, it := range outbox {
		if it.Instance == ids[reject] {
			decide(it, "reject")
		} else if it.App != apps[0] {
			decide(it, "approve")
		}
	}
	const deliveries = 2*callers - 3 // two withdrawn, one rejected
	for _, it := range pending("inbox", deliveries) {
		if it.Instance == ids[release] {
			e.resource(it.App, "DELETE", "/"+it.Instance, "", 204)
		} else {
			decide(it, "approve")
		}
	}
	if sent.Load() != deliveries {
		t.Fatalf("service received %d calls", sent.Load())
	}
}

func TestSharingRecoveryKeepsOnlyContinuousGrants(t *testing.T) {
	e := newShell(t)
	r := e.s.registry
	c := shareBooks(t, e, tenantConnector(t, e, yours, "https://books.example"), []string{"demo", "other"})
	const key = "_you.books"
	keep := r.grant(key, "other")
	file := r.file
	r.file = t.TempDir() // the main write fails, the recovery file can still be written
	_, err := r.SetApps(yours, c.ID, []string{"other", "third"}, c.Apps, c.Revision)
	if err == nil {
		t.Fatal("expected a save error")
	}
	recovered, fallback, err := readRegistry(file)
	if err != nil || !fallback {
		t.Fatalf("missing recovery registry: %v", err)
	}
	for _, state := range []*registry{r, recovered} {
		if keep == "" || state.grant(key, "other") != keep || state.grant(key, "demo") != "" || state.grant(key, "third") != "" {
			t.Error("failed save lost the continuous grant, restored a withdrawal or added access")
		}
	}
}

func TestLocalSeatAndCredentialFiles(t *testing.T) {
	scope := func(e *shellEnv) string {
		t.Helper()
		res, _ := e.do("GET", "/shell/seat", "", map[string]string{"Authorization": ""})
		id := res.Header.Get("X-WebApps-Profile")
		if res.StatusCode != 204 || len(id) != 32 || res.Header.Get("Cache-Control") != "no-store" || id == e.s.profile {
			t.Fatal("expected an opaque local tab scope")
		}
		if res, _ := e.do("GET", "/shell/seat", "", e.as("demo", nil)); res.StatusCode != 404 || res.Header.Get("X-WebApps-Profile") != "" {
			t.Fatal("app was given the home tab scope")
		}
		return id
	}
	a, b := newShell(t), newShell(t)
	if scope(a) == scope(b) {
		t.Fatal("two profiles shared browser state")
	}
	tenantConnector(t, b, yours, "https://books.example")
	if err := os.Symlink(b.s.registry.file, a.s.registry.file); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := readRegistry(a.s.registry.file); err == nil {
		t.Fatal("followed another profile's connector registry")
	}
	if err := writeAtomic(b.s.wires.file, []byte("[]")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(b.s.wires.file, a.s.wires.file); err != nil {
		t.Fatal(err)
	}
	var imported wireAccess
	if err := imported.load(a.s); err == nil {
		t.Fatal("followed another profile's wire approvals")
	}
	if err := os.Symlink("mcp-tokens", filepath.Join(a.data, "token")); err != nil {
		t.Fatal(err)
	}
	if _, err := storedToken(a.data); err == nil {
		t.Fatal("treated a service credential as the owner token")
	}
}

func TestDisabledConnectorReservesTools(t *testing.T) {
	e := newShell(t)
	r := e.s.registry
	tools := []struct{ app, id, tool string }{{"demo", "north", "find_books"}, {"other", "books", "north_find"}}
	for _, v := range tools {
		_, err := r.Put(&connection{App: v.app, ID: v.id, Kind: "http", BaseURL: "https://books.example", Nodes: map[string]*graph.Node{
			v.tool: {Behind: &graph.Behind{Call: json.RawMessage(`{"method":"GET","path":"/items"}`)}},
		}})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, v := range tools {
		c, err := r.Change(v.app, v.id, "enable", nil, nil)
		if err != nil || len(c.Tools) != 1 || e.s.g.AppOf(e.s.g.Node(c.Tools[0].GraphName)) != v.app {
			t.Fatalf("could not enable %s with its own tool: %v", v.app, err)
		}
	}
}

func TestBusyAppSharesTurnHistory(t *testing.T) {
	ts := newShell(t).s.turns
	for i := range 20 {
		app := "busy"
		if i == 0 {
			app = "quiet"
		}
		id := fmt.Sprint(i)
		ts.order = append(ts.order, id)
		ts.byID[id] = &turn{ID: id, spec: turnSpec{App: app}, Ended: time.Now(), eventBytes: maxEventBytes}
	}
	if !ts.admitLocked("busy") || len(ts.order) != maxHistoryBytes/maxEventBytes || ts.order[0] != "0" || ts.order[1] != "5" {
		t.Fatalf("unexpected retained turns %v", ts.order)
	}
}

func TestConnectorDiscoveryAtCapacity(t *testing.T) {
	srv := mcpStandIn()
	t.Cleanup(srv.Close)
	e := newShell(t)
	g, gs, r := e.s.g, e.s.srv, e.s.registry
	n := g.Node("demo_send")
	for range 256 {
		req, err := g.Plan(n, nil)
		if err != nil || req == nil {
			t.Fatalf("plan: %v", err)
		}
		if gs.Start(n, req, "").ID == "" {
			break
		}
	}
	v, err := r.Put(&connection{App: yours, ID: "library", Kind: "mcp", URL: srv.URL, Enabled: true})
	if err != nil || v.Discovering || !v.DiscoveryFailed {
		t.Fatalf("rejected discovery looked pending: %v", err)
	}
	// Finishing the old work must allow retry without replacing the grant.
	if err := gs.ForgetApp("demo", nil); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{}, 1)
	gs.OnDecision(func(item gates.BoxItem) {
		if item.Node == "library" && item.Box == "inbox" {
			ready <- struct{}{}
		}
	})
	if _, err := r.Change(yours, v.ID, "rediscover", nil, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ready:
	case <-time.After(5 * time.Second):
		t.Fatal("retry never completed")
	}
	if got := r.All()[0]; got.Discovering || got.DiscoveryFailed || len(got.Tools) != 2 {
		t.Error("discovery status did not recover")
	}
}
