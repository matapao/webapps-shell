package shell

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/matapao/webapps-shell/internal/graph"
)

func TestLaunchAndMCPCredentials(t *testing.T) {
	e := newShell(t)
	for _, addr := range []string{"127.0.0.1:0", "127.0.0.1:8100/a", "localhost:99999", "https://localhost:81", "0.0.0.0:81"} {
		if localAddr(addr) {
			t.Fatalf("accepted %s", addr)
		}
	}
	wrong := launcherClient()
	defer wrong.CloseIdleConnections()
	if _, err := launchTicket(t.Context(), wrong, e.s.addr, e.token, t.TempDir(), launcher{}); !errors.Is(err, errWrongShell) {
		t.Fatalf("mismatch: %v", err)
	}
	client := launcherClient()
	defer client.CloseIdleConnections()
	ticket, err := launchTicket(t.Context(), client, e.s.addr, e.token, e.data, launcher{})
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "test.webapp")
	if err := os.WriteFile(file, zipOf(t, map[string]string{"app.json": `{"id":"test"}`}), 0600); err != nil {
		t.Fatal(err)
	}
	if id, err := offerFile(t.Context(), client, e.s.addr, e.token, file); err != nil || id == "" {
		t.Fatalf("upload after verification: %v", err)
	}
	for _, want := range []int{200, 401} {
		res, _ := e.do("POST", "/shell/launch", "", map[string]string{"Authorization": "Bearer " + ticket})
		if res.StatusCode != want {
			t.Fatalf("exchange: %d, want %d", res.StatusCode, want)
		}
	}
	path := filepath.Join(e.data, "mcp-tokens")
	b, err := os.ReadFile(path) //nolint:gosec // isolated profile for this test
	if err != nil {
		t.Fatal(err)
	}
	key := strings.TrimSpace(string(b))
	r := httptest.NewRequestWithContext(t.Context(), "POST", "/mcp", nil)
	for _, bad := range []string{"", e.token, ticket, e.s.appToken("demo")} {
		r.Header.Set("Authorization", "Bearer "+bad)
		if _, ok := e.s.mcpAuth(r); ok {
			t.Fatal("unrelated key accepted")
		}
	}
	r.Header.Set("Authorization", "Bearer "+key)
	if _, ok := e.s.mcpAuth(r); !ok {
		t.Fatal("credential rejected")
	}
	if err := writeAtomic(path, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := e.s.mcpAuth(r); ok {
		t.Fatal("removed credential accepted")
	}
}

// A shell steps down for the program that replaced the file it started
// from, and for a launcher that carries app updates, while no turn works.
// Any other launcher is given a ticket, as before.
func TestLaunchHandsOverToNewerProgram(t *testing.T) {
	e := newShell(t)
	stepped := make(chan struct{}, 1)
	e.s.stepDown = func() { stepped <- struct{}{} }
	printOf := func(body string) string {
		p := filepath.Join(t.TempDir(), "webapps-shell")
		backupWrite(t, p, body)
		return programPrint(p)
	}
	exe := filepath.Join(t.TempDir(), "webapps-shell")
	backupWrite(t, exe, "the program as it started")
	e.s.exe, e.s.program = exe, programPrint(exe)
	ask := func(token string, me launcher) error {
		c := launcherClient()
		defer c.CloseIdleConnections()
		_, err := launchTicket(t.Context(), c, e.s.addr, token, e.data, me)
		return err
	}
	opened := func(me launcher) {
		t.Helper()
		if err := ask(e.token, me); err != nil {
			t.Fatalf("%+v: %v, want a ticket", me, err)
		}
	}
	handedOver := func(me launcher) {
		t.Helper()
		if err := ask(e.token, me); !errors.Is(err, errHandedOver) {
			t.Fatalf("%+v: %v, want it to step down", me, err)
		}
		<-stepped
		e.s.turns.mu.Lock()
		closing := e.s.turns.stopping
		e.s.turns.stopping = false // for the next launcher
		e.s.turns.mu.Unlock()
		if !closing {
			t.Fatal("turns still start in a shell stepping down")
		}
	}

	newer := printOf("the program that replaced it")
	opened(launcher{})
	opened(launcher{program: e.s.program})
	opened(launcher{program: newer}) // another copy of WebApps: this one's own file is as it was
	backupWrite(t, exe, "the program that replaced it")
	handedOver(launcher{program: newer})
	opened(launcher{program: printOf("the program as it started")}) // the older copy doesn't take over
	handedOver(launcher{update: true})
	if err := ask("not the token", launcher{update: true, program: newer}); !errors.Is(err, errWrongShell) {
		t.Fatalf("without the token: %v", err)
	}
	// Not while a turn works: the update waits for the shell's next start.
	e.s.turns.mu.Lock()
	e.s.turns.byID["turn-working"] = &turn{ID: "turn-working"}
	e.s.turns.mu.Unlock()
	opened(launcher{update: true, program: newer})
	e.s.turns.mu.Lock()
	delete(e.s.turns.byID, "turn-working")
	e.s.turns.mu.Unlock()
	select {
	case <-stepped:
		t.Fatal("stepped down without saying so")
	default:
	}
}

// The launcher starts its own shell only once the one that stepped down has
// let the data folder go.
func TestAwaitProfileWaitsForTheShellToClose(t *testing.T) {
	data := t.TempDir()
	held, err := lockProfile(data)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- awaitProfile(t.Context(), data) }()
	select {
	case err := <-done:
		t.Fatalf("went on while the profile was held: %v", err)
	default:
	}
	if err := held.Close(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	again, err := lockProfile(data)
	if err != nil {
		t.Fatalf("left held: %v", err)
	}
	_ = again.Close()
}

func TestConnectionChangesAreScopedAndDurable(t *testing.T) {
	e := newShell(t)
	r := e.s.registry
	makeConn := func(addr string) *connection {
		return &connection{App: yours, ID: "stock", Kind: "http", Enabled: true, BaseURL: addr, Nodes: map[string]*graph.Node{"find": {Behind: &graph.Behind{Call: json.RawMessage(`{"path":"/inventory","method":"GET"}`)}}}}
	}
	if _, err := r.Put(makeConn("http://invalid.example")); err == nil {
		t.Fatal("external cleartext accepted")
	}
	if _, err := r.Put(makeConn("https://{key}.example")); err == nil {
		t.Fatal("private input exposed as host")
	}
	const address = "https://stock.example/private-key?token=not-for-display"
	c, err := r.Put(makeConn(address))
	if err != nil {
		t.Fatal(err)
	}
	// Its owner gave the address and sees it as given; anyone else, and the
	// person's view of every app's, without the path that may hold a key.
	if c.BaseURL != address || r.List(yours)[0].BaseURL != address {
		t.Fatal("its owner's address changed")
	}
	if r.All()[0].BaseURL != "https://stock.example/…" {
		t.Fatal("service path shown")
	}
	old := e.s.g.Node("stock_find")
	plan, err := e.s.g.Plan(old, nil)
	if err != nil {
		t.Fatal(err)
	}
	wire, _ := json.Marshal(plan)
	if strings.Contains(string(wire), "private-key") || strings.Contains(string(wire), "not-for-display") {
		t.Fatal("service secret in approval")
	}
	file := r.file
	r.file = t.TempDir()
	if _, err := r.SetApps(yours, "stock", []string{"demo"}, nil, c.Revision); err == nil || r.Lets("_you.stock", "demo") {
		t.Fatal("failed save granted access")
	}
	r.file = file
	shared, err := r.SetApps(yours, "stock", []string{"demo"}, nil, c.Revision)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.SetApps(yours, "stock", nil, nil, c.Revision); !errors.Is(err, errChanged) {
		t.Fatal("stale grant update succeeded")
	}
	renamed := makeConn(address)
	renamed.Title = "Stock levels"
	if _, err := r.Put(renamed); err != nil || !r.Lets("_you.stock", "demo") {
		t.Fatal("title change revoked sharing")
	}
	if _, err := r.Put(makeConn("https://new.example")); err != nil || r.Lets("_you.stock", "demo") || plan.Current() {
		t.Fatal("replacement retained the old grant or request")
	}
	if _, err := r.SetApps(yours, "stock", shared.Apps, nil, c.Revision); !errors.Is(err, errChanged) {
		t.Fatal("an old grant attached to a replacement")
	}
	r.file = t.TempDir()
	if _, err := r.Change(yours, "stock", "disable", nil, nil); err == nil || e.s.g.Node("stock_find") != nil {
		t.Fatal("failed revocation left the connection usable")
	}
	reopened, err := openRegistry(t.Context(), e.s.srv, file, e.s.activeApp)
	if err != nil || reopened.conns["_you.stock"].Enabled {
		t.Fatal("restart restored an unpersisted grant")
	}
}

func TestSignOutCancelsAnExchange(t *testing.T) {
	e := newShell(t)
	started := make(chan struct{})
	resume := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() { close(started) })
		<-resume
		writeJSON(w, 200, map[string]string{"access_token": "expired"})
	}))
	defer server.Close()
	finish := sync.OnceFunc(func() { close(resume) })
	defer finish()
	e.connect(t, map[string]any{"authorizationUrl": server.URL + "/auth", "tokenUrl": server.URL + "/token", "clientId": "test"}, server.URL)
	r := e.s.registry
	login, err := r.SignIn(t.Context(), "demo", "acct")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(login)
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	callback := q.Get("redirect_uri") + "?code=test&state=" + url.QueryEscape(q.Get("state"))
	req, err := http.NewRequestWithContext(t.Context(), "GET", callback, nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if resp, err := http.DefaultClient.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("exchange never started")
	}
	if _, err := r.Change("demo", "acct", "signout", nil, nil); err != nil {
		t.Fatal(err)
	}
	finish()
	<-done
	if v := e.view(t); v.SignedIn || v.SigningIn {
		t.Fatal("sign-out was undone")
	}
}

func TestAppFilesAndRevalidation(t *testing.T) {
	e := newShell(t)
	src := appFolder(t, map[string]string{"app.json": `{"id":"content","sandboxed":["public"]}`})
	backupWrite(t, filepath.Join(src, "public", "index.html"), "text")
	if _, err := e.s.addApp(src, "test"); err != nil {
		t.Fatal(err)
	}
	res, _ := e.do("GET", "/apps/content/public/", "", e.as("content", nil))
	if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Security-Policy"), "sandbox ") {
		t.Fatalf("directory index: %v", res)
	}
	res, _ = e.do("GET", "/", "", nil)
	if res.Header.Get("Content-Security-Policy") != "frame-ancestors 'none'" {
		t.Fatal("home can be framed")
	}
	if res, _ := e.do("PUT", "/shell/apps/demo/lock", `{"locked":true}`, nil); res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	plan, err := e.s.g.Plan(e.s.g.Node("demo_send"), map[string]any{"text": "test"})
	if err != nil || !plan.Current() {
		t.Fatalf("initial plan: %v", err)
	}
	file := filepath.Join(appDir(e.data, "demo"), "index.html")
	st, err := os.Stat(file)
	if err != nil {
		t.Fatal(err)
	}
	e.touch("demo", "index.html", "<p>edit</p>")
	if err := os.Chtimes(file, st.ModTime(), st.ModTime()); err != nil {
		t.Fatal(err)
	}
	if plan.Current() {
		t.Fatal("pending request survived a change to a locked app")
	}
	if status, _ := e.page("demo", ""); status != 409 {
		t.Fatalf("same-size edit served: %d", status)
	}
	if res, _ := e.do("GET", "/shell/apps/demo/package", "", nil); res.StatusCode == 200 {
		t.Fatal("edited app exported")
	}
}

func TestMakerLockIsNotInferredFromCurrentFiles(t *testing.T) {
	e := newShell(t)
	src := appFolder(t, map[string]string{"app.json": `{"id":"fixed","version":"2","editable":false}`, "index.html": "locked"})
	if _, err := installFolder(e.data, src, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(metaFile(e.data)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sealFile(e.data, "fixed")); err != nil {
		t.Fatal(err)
	}
	if e.s.activeApp("fixed") {
		t.Fatal("maker lock disappeared with its verification records")
	}
	if _, err := installFolder(e.data, src, nil); !errors.Is(err, errMakerLocked) {
		t.Fatalf("maker replacement allowed: %v", err)
	}
}

func TestStagedPackageReview(t *testing.T) {
	e := newShell(t)
	pkg := zipOf(t, map[string]string{"app.json": `{"id":"demo","name":"Incoming"}`, "index.html": "updated"})
	if _, err := e.s.stage(found{pkg: pkg, src: &source{ID: "different"}}); err == nil {
		t.Fatal("listing identity ignored")
	}
	stage := func() *offer {
		o, err := e.s.stage(found{pkg: pkg})
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	of := stage()
	for _, input := range []string{"null", "{", "{}", `{"keep":null}`, `{"keep":false} {}`} {
		if res, _ := e.do("POST", "/shell/offers/"+of.ID, input, asJSON); res.StatusCode != 400 {
			t.Fatalf("accepted %q", input)
		}
	}
	if res, _ := e.do("POST", "/shell/offers/"+of.ID, `{"keep":false}`, asJSON); res.StatusCode != 409 {
		t.Fatal("replaced without confirming")
	}
	of = stage()
	e.touch("demo", "index.html", "changed after review")
	if res, _ := e.do("POST", "/shell/offers/"+of.ID, `{"keep":false,"confirmReplace":true}`, asJSON); res.StatusCode != 409 {
		t.Fatal("replaced an unreviewed revision")
	}
	of = stage()
	backupWrite(t, filepath.Join(of.dir, "index.html"), "changed package")
	if res, _ := e.do("POST", "/shell/offers/"+of.ID, `{"keep":false,"confirmReplace":true}`, asJSON); res.StatusCode != 409 {
		t.Fatal("installed a changed package")
	}
	backupCheck(t, filepath.Join(appDir(e.data, "demo"), "index.html"), "changed after review")
}

func TestTurnAdmissionAndReplay(t *testing.T) {
	e := newShell(t)
	ts := e.s.turns
	spec := turnSpec{App: "demo", Runtime: "claude-code", Folder: "chat", Prompt: "test", Session: "local"}
	if !ts.rememberSession(spec, spec.Session) || !ts.ownsSession(spec) {
		t.Fatal("session was not recorded")
	}
	for _, other := range []turnSpec{{App: "other", Runtime: spec.Runtime, Folder: spec.Folder}, {App: spec.App, Runtime: "codex", Folder: spec.Folder}, {App: spec.App, Runtime: spec.Runtime, Folder: "other"}} {
		other.Session = spec.Session
		if ts.ownsSession(other) {
			t.Fatal("session changed audience")
		}
	}
	bad := spec
	bad.Functions = []funcSpec{{Name: "wrong", Input: map[string]any{"type": "string"}}}
	if _, err := ts.Start(bad); err == nil {
		t.Fatal("bad schema started a turn")
	}
	item := &turn{ID: "turn-test", spec: spec}
	item.cond = sync.NewCond(&item.mu)
	ts.mu.Lock()
	ts.byID[item.ID] = item
	ts.mu.Unlock()
	if _, err := ts.Start(spec); !errors.Is(err, errBusy) {
		t.Fatalf("duplicate turn: %v", err)
	}
	if res, _ := e.do("DELETE", "/shell/folders/demo/chat", "", nil); res.StatusCode != 409 {
		t.Fatal("deleted an active folder")
	}
	item.mu.Lock()
	item.emitLocked("activity", nil)
	item.Ended = time.Now()
	item.emitLocked("done", map[string]any{"ok": true})
	item.done = true
	item.mu.Unlock()
	for _, cursor := range []string{"-1", "bad", "3"} {
		if res, _ := e.do("GET", "/shell/turns?turn=turn-test&after="+cursor, "", nil); res.StatusCode != 400 {
			t.Fatalf("accepted cursor %s", cursor)
		}
	}
	res, stream := e.do("GET", "/shell/turns?turn=turn-test&after=1", "", nil)
	if res.StatusCode != 200 || strings.Count(stream, "event: done") != 1 || strings.Contains(stream, "activity") {
		t.Fatalf("replay: %q", stream)
	}
	ts.mu.Lock()
	ts.stopping = true
	ts.mu.Unlock()
	if _, err := ts.Start(spec); err == nil {
		t.Fatal("turn started during shutdown")
	}
}

func TestConfinedAppAndFolderReads(t *testing.T) {
	e := newShell(t)
	dir := appDir(e.data, "demo")
	backupWrite(t, filepath.Join(dir, ".private"), "private")
	if res, _ := e.do("GET", "/apps/demo/.private", "", e.as("demo", nil)); res.StatusCode == 200 {
		t.Fatal("hidden file served")
	}
	outside := t.TempDir()
	backupWrite(t, filepath.Join(outside, "page.html"), "outside")
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if res, _ := e.do("GET", "/apps/demo/link/page.html", "", e.as("demo", nil)); res.StatusCode == 200 {
		t.Fatal("linked file served")
	}
	folder, err := e.s.folder("demo", "chat", true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(folder, "link")); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.do("POST", "/shell/folders/demo/chat?op=write&path=link/new.txt", "attempt", nil); res.StatusCode == 204 {
		t.Fatal("linked upload succeeded")
	}
	if _, err := os.Stat(filepath.Join(outside, "new.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("wrote outside the folder")
	}
}

func TestCatalogueRedirectAndPackageOrigin(t *testing.T) {
	pkg := zipOf(t, map[string]string{"app.json": `{"id":"demo"}`})
	mux := http.NewServeMux()
	mux.HandleFunc("/site", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/v2/catalogue", http.StatusFound) })
	mux.HandleFunc("/v2/catalogue", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"apps":[{"id":"demo","package":"demo.webapp"}]}`))
	})
	mux.HandleFunc("/v2/demo.webapp", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(pkg) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	f, err := find(t.Context(), srv.URL+"/site", "demo")
	if err != nil || f.src == nil || f.src.From != srv.URL+"/v2/catalogue" {
		t.Fatalf("catalogue base: %v", err)
	}
	base, _ := url.Parse(srv.URL)
	for _, addr := range []string{"http://invalid.example/", "http://127.0.0.1:1/x", "https://192.168.1.5/", "https://user@outside.example/", "file:///package"} {
		target, _ := url.Parse(addr)
		if safeReference(base, target) {
			t.Fatalf("accepted %s", addr)
		}
	}
}
