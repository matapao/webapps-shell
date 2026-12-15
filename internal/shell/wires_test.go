package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/matapao/indre/mount"
	"github.com/matapao/indre/wire"
)

func dialWires(t *testing.T, e *shellEnv, app string, origins ...string) *websocket.Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	h := http.Header{}
	for _, origin := range origins {
		h.Add("Origin", origin)
	}
	ws, res, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(e.base, "http")+wiresPath, &websocket.DialOptions{
		Host: strings.TrimPrefix(e.s.appOrigin(app), "http://"), Subprotocols: []string{wire.Protocol}, HTTPHeader: h,
	})
	if res != nil && res.Body != nil {
		_ = res.Body.Close()
	}
	if err != nil {
		if res == nil || res.StatusCode != 403 {
			t.Fatalf("upgrade: %v", err)
		}
		return nil
	}
	t.Cleanup(func() { _ = ws.CloseNow() })
	return ws
}

func bindSubjects(t *testing.T, e *shellEnv, app, token string) *websocket.Conn {
	t.Helper()
	return bindRequest(t, e, app, map[string]any{"token": token, "names": []string{"pad.1", "pad.*"}})
}

func bindRequest(t *testing.T, e *shellEnv, app string, request any) *websocket.Conn {
	t.Helper()
	ws := dialWires(t, e, app, e.s.appOrigin(app))
	if ws == nil {
		t.Fatal("valid app refused")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	b, _ := json.Marshal(request)
	if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
		t.Fatal(err)
	}
	kind, answer, err := ws.Read(ctx)
	if err != nil {
		if ctx.Err() != nil {
			t.Fatal(ctx.Err())
		}
		return nil
	}
	if kind != websocket.MessageText || string(answer) != "ok" {
		t.Fatal("unexpected binding response")
	}
	return ws
}

// A credit and a delivered copy on the wildcard are a barrier. No timers
// or absence checks are needed to catch a message leaking to another app.
func cycleWire(t *testing.T, ws *websocket.Conn, marker byte) {
	t.Helper()
	if ws == nil {
		t.Fatal("binding failed")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := ws.Write(ctx, websocket.MessageBinary, []byte{1, 0, 1, marker}); err != nil {
		t.Fatal(err)
	}
	for _, want := range [][]byte{{1, 8, 2, 128, 8}, {2, 0, 1, marker}} {
		kind, b, err := ws.Read(ctx)
		if err != nil || kind != websocket.MessageBinary || !bytes.Equal(b, want) {
			t.Fatalf("unexpected delivery %x, want %x, err %v", b, want, err)
		}
	}
}

func replaceWireApp(t *testing.T, e *shellEnv) {
	t.Helper()
	pkg := string(zipOf(t, map[string]string{"demo/app.json": `{"id":"demo","name":"Replacement"}`, "demo/index.html": "<p>new</p>"}))
	st, got := e.offer(t, pkg, map[string]string{"Content-Type": "application/octet-stream"})
	if st != 200 || got.Offer == nil {
		t.Fatal("offer failed")
	}
	if res, _ := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false,"confirmReplace":true}`, asJSON); res.StatusCode != 200 {
		t.Fatalf("replace: %d", res.StatusCode)
	}
}

func TestWireIsolation(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	foreign := newShell(t) // Same owner token and app ID, different profile.
	o := e.s.appOrigin("demo")
	for _, origins := range [][]string{nil, {""}, {"null"}, {e.s.appOrigin("other")}, {foreign.s.appOrigin("demo")}, {o, o}} {
		if dialWires(t, e, "demo", origins...) != nil {
			t.Fatalf("accepted origins %q", origins)
		}
	}
	for _, bad := range []string{"", e.token, e.s.appToken("other"), foreign.s.appToken("demo")} {
		if bindSubjects(t, e, "demo", bad) != nil {
			t.Fatal("accepted foreign credentials")
		}
	}
	// The device proxy rewrites the original host, origin and remote
	// address to local values. It must still never serve this endpoint.
	r := httptest.NewRequestWithContext(context.WithValue(t.Context(), pageOriginKey{}, "https://device.invalid"), "GET", o+wiresPath, nil)
	r.RemoteAddr = "127.0.0.1:1"
	r.Header.Set("Origin", o)
	rec := httptest.NewRecorder()
	e.h.ServeHTTP(rec, r)
	if rec.Code != 403 {
		t.Fatalf("forwarded request: %d", rec.Code)
	}
	pending := dialWires(t, e, "demo", o)
	if pending == nil {
		t.Fatal("valid upgrade refused")
	}
	oldToken := e.s.appToken("demo")
	a := bindSubjects(t, e, "demo", oldToken)
	b := bindSubjects(t, e, "other", e.s.appToken("other"))
	// A wire and a connector instance can have the same local name in
	// both installations. Only a connector grant permits allocation.
	c := tenantConnector(t, e, yours, "https://books.example")
	body := `{"kind":"connector","name":"pad.1","target":"` + c.Tools[0].GraphName + `"}`
	e.resource("demo", "POST", "", body, 400)
	shareBooks(t, e, c, []string{"demo", "other"})
	own := e.s.resourceScope("demo").Identity(e.allocate("demo", body))
	peer := e.s.resourceScope("other").Identity(e.allocate("other", body))
	cycleWire(t, a, 'A')
	cycleWire(t, b, 'B')
	cycleWire(t, a, 'C')

	replaceWireApp(t, e)
	if e.s.resources.Lookup(own) != nil || e.s.resources.Lookup(peer) == nil {
		t.Fatal("replacement retired the wrong connector instances")
	}
	e.resource("demo", "POST", "", body, 400)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if _, _, err := a.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("old app was not disconnected")
	}
	// A socket opened on the old origin must not bind even with the
	// replacement's token. Test the race with the actual installer.
	binding, _ := json.Marshal(map[string]any{"token": e.s.appToken("demo"), "names": []string{"pad.1"}})
	if err := pending.Write(ctx, websocket.MessageText, binding); err != nil {
		t.Fatal(err)
	}
	if _, _, err := pending.Read(ctx); err == nil || ctx.Err() != nil {
		t.Fatal("stale origin admitted after replacement")
	}
	if bindSubjects(t, e, "demo", oldToken) != nil {
		t.Fatal("old token reached replacement")
	}
	cycleWire(t, bindSubjects(t, e, "demo", e.s.appToken("demo")), 'D')
	cycleWire(t, b, 'E')
}

func TestWireClient(t *testing.T) {
	e := newShell(t)
	origin := e.s.appOrigin("demo")
	// Node supplies no browser Origin. This loopback adapter supplies it
	// together with the app Host without relying on host name resolution.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Origin", origin)
		r.Host = strings.TrimPrefix(origin, "http://")
		e.h.ServeHTTP(w, r)
	}))
	defer proxy.Close()
	config, _ := json.Marshal([]string{"ws" + strings.TrimPrefix(proxy.URL, "http") + wiresPath, origin, e.s.appToken("demo")})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "testdata/wire-client.mjs")
	cmd.Stdin = bytes.NewReader(config)
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("wire client: %v %s", err, b)
	}
}

// A page cannot add a tool target to a wire, choose its own approvals
// or bypass the turn's permission checks.
func checkPageToolRefused(t *testing.T, e *shellEnv) {
	t.Helper()
	for _, kind := range []string{"service", "graph"} {
		if bindRequest(t, e, "demo", map[string]any{
			"token":    e.s.appToken("demo"),
			"bindings": []any{map[string]string{"target": kind, "name": "demo_send"}},
		}) != nil {
			t.Fatalf("accepted direct %s mount", kind)
		}
	}
	if len(e.s.srv.Waiting()) != 0 {
		t.Fatal("page started a tool call")
	}
}

func TestWireApprovals(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	installAnother(t, e, `{"id":"third","name":"Third"}`)
	open := func(app string, b mount.Binding) *websocket.Conn {
		return bindRequest(t, e, app, map[string]any{"token": e.s.appToken(app), "bindings": []mount.Binding{b}})
	}
	target := mount.Binding{Name: "score", From: "demo", Resource: "game.score"}
	source := open("demo", mount.Binding{Name: target.Resource, Export: true})
	if source == nil || open("other", target) != nil {
		t.Fatal("export was not private by default")
	}
	grant := mount.Approval{From: e.s.wireHost("demo"), Resource: target.Resource, To: e.s.wireHost("other")}
	// Only this test writes a decision on the person's behalf.
	replace := func(approved ...mount.Approval) {
		t.Helper()
		a := &e.s.wires
		a.mu.Lock()
		defer a.mu.Unlock()
		if err := a.replaceLocked(approved); err != nil {
			t.Fatal(err)
		}
	}
	replace(grant)
	if open("third", target) != nil || open("other", mount.Binding{Name: "score", From: "demo", Resource: "game.extra"}) != nil {
		t.Fatal("a different app or resource inherited the grant")
	}
	dst := open("other", target)
	if dst == nil {
		t.Fatal("approved binding refused")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	packet := []byte{1, 0, 1, 42}
	if err := source.Write(ctx, websocket.MessageBinary, packet); err != nil {
		t.Fatal(err)
	}
	if _, got, err := dst.Read(ctx); err != nil || !bytes.Equal(got, packet) {
		t.Fatal("approved resource missing", err)
	}
	var restarted wireAccess
	if err := restarted.load(e.s); err != nil {
		t.Fatal(err)
	}
	defer restarted.Close()
	resolved := target
	resolved.From = grant.From
	if _, err := restarted.OpenWith(grant.To, []mount.Binding{resolved}); err != nil {
		t.Fatal("grant lost on restart", err)
	}
	replace()
	if _, _, err := dst.Read(ctx); err == nil || ctx.Err() != nil || open("other", target) != nil {
		t.Fatal("import survived revocation")
	}
	var after wireAccess
	if err := after.load(e.s); err != nil {
		t.Fatal(err)
	}
	defer after.Close()
	if _, err := after.OpenWith(grant.To, []mount.Binding{resolved}); err == nil {
		t.Fatal("revoked grant returned on restart")
	}
	replace(grant)
	receiver := open("other", target)
	if receiver == nil {
		t.Fatal("approved receiver missing")
	}
	replaceWireApp(t, e)
	if _, _, err := receiver.Read(ctx); err == nil || ctx.Err() != nil || open("other", target) != nil {
		t.Fatal("new app inherited the previous export")
	}
	var cleaned []mount.Approval
	b, err := os.ReadFile(e.s.wires.file)
	if err != nil || json.Unmarshal(b, &cleaned) != nil || len(cleaned) != 0 {
		t.Fatal("retired approval left on disk")
	}
}

func TestWireGrantFile(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	file := e.s.wires.file
	const fields = `"from":"demo","to":"other","resource":"score"`
	for _, bad := range []string{
		`[{` + fields + `,"approved":false}]`,
		`[{` + fields + `,"resource":"extra"}]`,
		`[{` + fields + `,"From":"third"}]`,
		`[{` + fields + `},{` + fields + `}]`,
		`[{` + fields + `}] []`,
	} {
		if err := writeAtomic(file, []byte(bad)); err != nil {
			t.Fatal(err)
		}
		var restarted wireAccess
		if err := restarted.load(e.s); err == nil {
			t.Fatal("malformed approval accepted")
		}
		restarted.Close()
	}
	future := e.s.browserHost("future", appMeta{})
	other := e.s.wireHost("other")
	current := mount.Approval{From: e.s.wireHost("demo"), Resource: "score", To: other}
	raw, _ := json.Marshal([]mount.Approval{{From: future, Resource: "score", To: other}, current})
	if err := writeAtomic(file, raw); err != nil {
		t.Fatal(err)
	}
	var early wireAccess
	if err := early.load(e.s); err != nil {
		t.Fatal(err)
	}
	defer early.Close()
	saved, err := readWireApprovals(file)
	if err != nil || len(saved) != 1 || saved[0] != current {
		t.Fatalf("expected only the current grant on disk after cleanup: %v", err)
	}
	installAnother(t, e, `{"id":"future","name":"Future"}`)
	var late wireAccess
	if err := late.load(e.s); err != nil {
		t.Fatal(err)
	}
	defer late.Close()
	for _, a := range []*wireAccess{&early, &late} {
		if _, err := a.OpenWith(other, []mount.Binding{{From: future, Resource: "score", Name: "x"}}); err == nil {
			t.Fatal("granted to a future installation")
		}
	}
}

// A copied approval file cannot grant the same named apps in a different
// profile access to each other. Existing profiles keep their original IDs.
func TestWireGrantProfiles(t *testing.T) {
	a, b := newShell(t), newShell(t)
	for _, e := range []*shellEnv{a, b} {
		installAnother(t, e, `{"id":"other"}`)
	}
	check := func(s *shell, g mount.Approval, want bool) {
		t.Helper()
		raw, _ := json.Marshal([]mount.Approval{g})
		if err := writeAtomic(s.wires.file, raw); err != nil {
			t.Fatal(err)
		}
		var loaded wireAccess
		if err := loaded.load(s); err != nil {
			t.Fatal(err)
		}
		defer loaded.Close()
		_, err := loaded.OpenWith(g.To, []mount.Binding{{Name: "local", From: g.From, Resource: g.Resource}})
		if (err == nil) != want {
			t.Fatalf("profile grant active=%v, want %v", err == nil, want)
		}
	}
	grant := mount.Approval{From: a.s.wireHost("demo"), Resource: "score", To: a.s.wireHost("other")}
	check(a.s, grant, true)
	check(b.s, grant, false)
	legacy := &shell{data: a.data, wires: wireAccess{file: a.s.wires.file}}
	check(legacy, mount.Approval{From: "demo", Resource: "score", To: "other"}, true)
}
