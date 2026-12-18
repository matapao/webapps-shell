package shell

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/matapao/webapps-shell/internal/graph"
)

func (s *shell) resetApp(id string) error {
	return s.deleteApp(id, metaOf(s.data, id).Installation, s.appAccess(id).build)
}

// exists says whether the data folder holds p.
func (e *shellEnv) exists(p ...string) bool {
	_, err := os.Stat(filepath.Join(append([]string{e.data}, p...)...))
	return err == nil
}

// An app put in place of one from elsewhere starts over: nothing of the one
// it replaces is its, and what that one left waiting is refused and the
// person's alone.
func TestReplacedFromElsewhere(t *testing.T) { checkFreshInstallation(t, false) }
func TestDeleteAndReinstall(t *testing.T)    { checkFreshInstallation(t, true) }

func checkFreshInstallation(t *testing.T, deleteFirst bool) {
	t.Helper()
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	old := e.as("demo", nil)
	other := e.as("other", nil)
	e.save("other", `{"kept":true}`)
	e.save("demo", `{"secret":"of the old demo"}`)
	if res, _ := e.do("POST", "/shell/folders/demo/goal-1?op=write&path=a.txt", "old", nil); res.StatusCode != 204 {
		t.Fatalf("folder: %d", res.StatusCode)
	}
	if res, b := e.do("POST", "/shell/connections", `{"app":"demo","id":"x","kind":"http","base_url":"https://x.example","headers":{"X-Test":"old-demo-value"}}`, e.as("demo", nil)); res.StatusCode != 200 {
		t.Fatalf("its connection: %d %s", res.StatusCode, b)
	}
	if res, b := e.do("POST", "/shell/connections", `{"app":"other","id":"y","kind":"http","base_url":"https://y.example"}`, e.as("other", nil)); res.StatusCode != 200 {
		t.Fatalf("another's connection: %d %s", res.StatusCode, b)
	}
	e.s.registry.mu.Lock()
	rev := e.s.registry.conns["other.y"].Revision
	e.s.registry.mu.Unlock()
	if _, err := e.s.registry.SetApps("other", "y", []string{"demo"}, nil, rev); err != nil {
		t.Fatal(err)
	}
	n := e.s.g.Node("demo_send")
	req, err := e.s.g.Plan(n, map[string]any{"text": "hi"})
	if err != nil {
		t.Fatal(err)
	}
	req.Origin = &graph.Origin{App: "demo"}
	held, _ := e.s.srv.Held(e.s.srv.Start(n, req, "").ID)
	if held.Waiting == "" {
		t.Fatal("no outbox item")
	}
	for _, rule := range []string{`{"box":"outbox","node":"demo_send","decision":"allow"}`, `{"box":"outbox","client":"other.y","decision":"allow"}`} {
		if res, b := e.do("POST", "/rules", rule, asJSON); res.StatusCode != 200 {
			t.Fatalf("rule: %d %s", res.StatusCode, b)
		}
	}

	if deleteFirst {
		if res, _ := e.do("PUT", "/shell/apps/demo/lock", `{"locked":true}`, nil); res.StatusCode != 200 {
			t.Fatal("could not lock the app")
		}
		body, headers := e.deleteRequest("demo")
		if res, b := e.do("DELETE", "/shell/apps/demo", body, headers); res.StatusCode != 204 {
			t.Fatalf("delete: %d %s", res.StatusCode, b)
		}
		if e.exists("apps", "demo") || e.exists("revisions", "demo") || e.s.activeApp("demo") {
			t.Fatal("deleted app or history survived")
		}
	}

	// The same id, from a file.
	pkg := string(zipOf(t, map[string]string{"demo/app.json": `{"id":"demo","name":"Not demo","version":"9.0.0"}`, "demo/index.html": "<p>new</p>"}))
	st, got := e.offer(t, pkg, map[string]string{"Content-Type": "application/octet-stream"})
	if st != 200 || got.Offer == nil || deleteFirst != (got.Offer.Installed == nil) || got.Offer.Installed != nil && got.Offer.Installed.Same {
		t.Fatalf("the file: %d %+v", st, got)
	}
	if res, b := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false,"confirmReplace":true}`, asJSON); res.StatusCode != 200 {
		t.Fatalf("replace: %d %s", res.StatusCode, b)
	}

	if e.s.appOrigin("demo") == "http://"+old["Host"] || old["Authorization"] == "Bearer "+e.s.appToken("demo") {
		t.Error("the new app inherited its predecessor's origin or token")
	}
	if res, _ := e.do("GET", "/shell/apps/demo/state", "", old); res.StatusCode < 400 {
		t.Error("the previous app can still read state")
	}
	if res, b := e.do("GET", "/shell/apps/other/state", "", other); res.StatusCode != 200 || !strings.Contains(b, "kept") {
		t.Error("the other app lost access to its data")
	}
	if _, b := e.do("GET", "/shell/apps/demo/state", "", nil); strings.Contains(b, "old demo") {
		t.Errorf("its data: %s", b)
	}
	if e.exists("folders", "demo") || e.exists("state", "demo.json") || e.exists("seals", "demo.json") {
		t.Error("its folders, data or seal are left")
	}
	if revs := e.revisions("demo"); len(revs) != 1 {
		t.Errorf("its versions: %+v", revs)
	}
	e.s.registry.mu.Lock()
	own, theirs := e.s.registry.conns["demo.x"], e.s.registry.conns["other.y"]
	e.s.registry.mu.Unlock()
	if own != nil || theirs == nil || len(theirs.Apps) != 0 {
		t.Errorf("connections: its own %v, another's apps %v", own, theirs)
	}
	if data, err := os.ReadFile(e.s.registry.file); err != nil || strings.Contains(string(data), "old-demo-value") {
		t.Fatal("cannot verify removal of the stored credential")
	}
	if e.s.g.Client("demo.x") != nil || e.s.g.Client("demo.manifest.api") != nil || e.s.g.Node("demo_send") != nil {
		t.Error("its clients and tools are in the graph")
	}
	_, rules := e.do("GET", "/rules", "", nil)
	if strings.Contains(rules, "demo_send") || !strings.Contains(rules, "other.y") {
		t.Errorf("rules: %s", rules)
	}
	if item, _ := e.s.srv.ItemOf(held.Waiting, ""); item.Status != "rejected" || item.App != "" {
		t.Errorf("what it left waiting: %+v", item)
	}
	if _, b := e.do("GET", "/boxes?all=1", "", e.as("demo", nil)); strings.Contains(b, held.Waiting) {
		t.Errorf("the new demo sees the old one's call: %s", b)
	}
}

// What comes after an app where it came from is its update: its data stays.
// Only the person can confirm replacing an app from another source.
func TestSameSourceKeeps(t *testing.T) {
	e := newShell(t)
	s := newSite(t)
	s.offer(t, "1.0.0", "1.0.0")
	_, got := e.offer(t, `{"from":"`+s.URL+wellKnown+`","id":"notes"}`, asJSON)
	if res, b := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false}`, asJSON); res.StatusCode != 200 {
		t.Fatalf("install: %d %s", res.StatusCode, b)
	}
	e.save("notes", `{"mine":true}`)
	s.offer(t, "2.0.0", "1.0.0")
	_, got = e.offer(t, `{"from":"`+s.URL+wellKnown+`","id":"notes"}`, asJSON)
	if got.Offer == nil || got.Offer.Installed == nil || !got.Offer.Installed.Same {
		t.Fatalf("its update: %+v", got)
	}
	if res, b := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false}`, asJSON); res.StatusCode != 200 {
		t.Fatalf("update: %d %s", res.StatusCode, b)
	}
	if _, b := e.do("GET", "/shell/apps/notes/state", "", nil); !strings.Contains(b, "mine") {
		t.Fatalf("its data after its update: %s", b)
	}

	// The command line: a folder, or a file, isn't where it came from.
	folder := t.TempDir()
	for name, body := range map[string]string{"app.json": `{"id":"notes","name":"Mine","version":"5.0.0"}`, "index.html": "<p>mine</p>"} {
		if err := os.WriteFile(filepath.Join(folder, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := (Options{Data: e.data}).InstallFrom(t.Context(), folder, ""); err == nil || !strings.Contains(err.Error(), "elsewhere") {
		t.Fatalf("the command line, a folder over one from elsewhere: %v", err)
	}
	file := filepath.Join(t.TempDir(), "notes.webapp")
	if err := os.WriteFile(file, s.pkgs["/pkg/notes.webapp"], 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (Options{Data: e.data}).InstallFrom(t.Context(), file, ""); err == nil {
		t.Fatal("the command line, a file over one from elsewhere")
	}

	if _, err := e.s.installApp(folder); !errors.Is(err, errElsewhere) {
		t.Fatalf("chat replaced an app from a catalogue: %v", err)
	}
	if _, b := e.do("GET", "/shell/apps/notes/state", "", nil); !strings.Contains(b, "mine") || metaOf(e.data, "notes").Source == nil {
		t.Fatal("an unconfirmed replacement lost the app's data or source")
	}

	replaceFromFile(t, e, "notes")
	if _, b := e.do("GET", "/shell/apps/notes/state", "", nil); strings.Contains(b, "mine") {
		t.Errorf("its data after a confirmed replacement: %s", b)
	}
	if metaOf(e.data, "notes").Source != nil {
		t.Error("it still says where the other came from")
	}
}

// The devices an app was given to reach none that comes in its place, unless
// they reach every app.
func TestResetDevices(t *testing.T) {
	e := newShell(t)
	dir := remoteDir(e.data)
	_ = os.MkdirAll(dir, 0o700)
	added := time.Now().UTC().Format(time.RFC3339)
	st := `{"devices":[` +
		`{"id":"d1","label":"Phone","apps":["demo","other"],"keys":{"demo":"a","other":"b"},"added":"` + added + `","approved":true},` +
		`{"id":"d2","label":"Tablet","all":true,"keys":{"demo":"c"},"added":"` + added + `","approved":true}]}`
	if err := os.WriteFile(filepath.Join(dir, "state.json"), []byte(st), 0o600); err != nil {
		t.Fatal(err)
	}
	rm, err := openRemote(e.s)
	if err != nil {
		t.Fatal(err)
	}
	e.s.remote = rm
	if err := e.s.resetApp("demo"); err != nil {
		t.Fatal(err)
	}
	again, err := openRemote(e.s)
	if err != nil {
		t.Fatal(err)
	}
	d1, d2 := again.devices["d1"], again.devices["d2"]
	if d1 == nil || !slices.Equal(d1.Apps, []string{"other"}) || d1.Keys["demo"] != "" || d1.Keys["other"] != "b" {
		t.Errorf("a device given it: %+v", d1)
	}
	if d2 == nil || !d2.All || d2.Keys["demo"] != "" {
		t.Errorf("a device that reaches every app: %+v", d2)
	}
}
