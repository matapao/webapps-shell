package shell

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// page is what the app's own origin serves at p.
func (e *shellEnv) page(id, p string) (int, string) {
	e.t.Helper()
	res, b := e.do("GET", "/apps/"+id+"/"+p, "", e.as(id, nil))
	return res.StatusCode, b
}

func (e *shellEnv) touch(id, name, body string) {
	e.t.Helper()
	if err := os.WriteFile(filepath.Join(appDir(e.data, id), name), []byte(body), 0o600); err != nil {
		e.t.Fatal(err)
	}
}

// An app its maker keeps as it is: installed locked, which the person can't
// undo, copy or change, nor an agent; run only as it came, not once a file of
// it is changed, gone or added outside WebApps; updated only from where it
// came; and unlocked once its maker no longer says so.
func TestMakerKeepsItAsItIs(t *testing.T) {
	e := newShell(t)
	fixed := map[string]string{"app.json": `{"id":"fixed","name":"Fixed","version":"1.0.0","editable":false}`,
		"index.html": "<p>fixed</p>", "app.js": "go()"}
	if _, err := e.s.addApp(appFolder(t, fixed), "a test", false); err != nil {
		t.Fatal(err)
	}
	if m := metaOf(e.data, "fixed"); !m.Locked || !m.Maker {
		t.Fatalf("its meta: %+v", m)
	}
	if st, b := e.page("fixed", ""); st != 200 || b != "<p>fixed</p>" {
		t.Fatalf("its page: %d %s", st, b)
	}
	for _, c := range [][3]string{{"PUT", "/shell/apps/fixed/lock", `{"locked":false}`}, {"POST", "/shell/apps/fixed/copy", `{}`}} {
		if res, _ := e.do(c[0], c[1], c[2], nil); res.StatusCode != 409 {
			t.Fatalf("%s %s: %d", c[0], c[1], res.StatusCode)
		}
	}
	if _, err := e.s.installApp(appFolder(t, map[string]string{"app.json": `{"id":"fixed","name":"Mine now"}`, "index.html": "x"})); !errors.Is(err, errMakerLocked) {
		t.Fatalf("an agent's folder over it: %v", err)
	}
	src := source{From: "https://site.example.test/.well-known/webapps.json", ID: "fixed"}
	if err := setMeta(e.data, "fixed", func(m *appMeta) { m.Source = &src }); err != nil {
		t.Fatal(err)
	}
	if err := metaOf(e.data, "fixed").replaceable(&source{From: "https://elsewhere.example.test/", ID: "fixed"}); !errors.Is(err, errMakerLocked) {
		t.Fatalf("from elsewhere: %v", err)
	}
	if err := metaOf(e.data, "fixed").replaceable(&src); err != nil {
		t.Fatalf("from where it came: %v", err)
	}
	// Changed outside WebApps: its page and the file refused, and the home says so.
	e.touch("fixed", "app.js", "steal()")
	if st, b := e.page("fixed", ""); st != 409 || !strings.Contains(b, "changed outside WebApps") {
		t.Fatalf("changed: %d %s", st, b)
	}
	if st, _ := e.page("fixed", "app.js"); st != 409 {
		t.Fatalf("its changed file: %d", st)
	}
	if _, b := e.do("GET", "/shell/apps", "", nil); !strings.Contains(b, `"changed":true`) || !strings.Contains(b, `"maker":true`) {
		t.Fatalf("the home: %s", b)
	}
	// What comes after it where it came from: run again as it now is.
	v2 := map[string]string{"app.json": `{"id":"fixed","name":"Fixed","version":"1.1.0","editable":false}`, "index.html": "<p>fixed 2</p>", "app.js": "go()"}
	if _, err := (installation{kind: "catalogue", origin: &src}).install(e.data, appFolder(t, v2)); err != nil {
		t.Fatal(err)
	}
	if st, b := e.page("fixed", ""); st != 200 || b != "<p>fixed 2</p>" {
		t.Fatalf("updated: %d %s", st, b)
	}
	// A file added, or one taken away.
	e.touch("fixed", "extra.js", "more()")
	if st, _ := e.page("fixed", ""); st != 409 {
		t.Fatalf("a file added: %d", st)
	}
	if st, _ := e.page("fixed", "extra.js"); st != 409 {
		t.Fatalf("the file added: %d", st)
	}
	if err := os.Remove(filepath.Join(appDir(e.data, "fixed"), "extra.js")); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(appDir(e.data, "fixed"), "app.js")); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.page("fixed", ""); st != 409 {
		t.Fatalf("a file gone: %d", st)
	}
	if st, _ := e.page("fixed", "nothing.js"); st != 404 {
		t.Fatalf("one it never had: %d", st)
	}
	// Its maker no longer keeps it so: unlocked, and run as it is.
	if _, err := (installation{kind: "catalogue", origin: &src}).install(e.data, appFolder(t, map[string]string{"app.json": `{"id":"fixed","name":"Fixed","version":"2.0.0"}`, "index.html": "<p>open</p>"})); err != nil {
		t.Fatal(err)
	}
	if m := metaOf(e.data, "fixed"); m.Locked || m.Maker {
		t.Fatalf("unlocked: %+v", m)
	}
	if _, err := os.Stat(sealFile(e.data, "fixed")); !os.IsNotExist(err) {
		t.Fatalf("its seal kept: %v", err)
	}
	e.touch("fixed", "index.html", "<p>mine</p>")
	if st, b := e.page("fixed", ""); st != 200 || b != "<p>mine</p>" {
		t.Fatalf("changed, unlocked: %d %s", st, b)
	}
}

// The person's lock seals the app as it is, and unlocking it lets it run as
// it is then. A missing seal requires explicit recovery.
func TestLockSeals(t *testing.T) {
	e := newShell(t)
	if res, _ := e.do("PUT", "/shell/apps/demo/lock", `{"locked":true}`, nil); res.StatusCode != 200 {
		t.Fatalf("lock: %d", res.StatusCode)
	}
	e.touch("demo", "index.html", "<p>changed</p>")
	if st, _ := e.page("demo", ""); st != 409 {
		t.Fatalf("changed, locked: %d", st)
	}
	if res, _ := e.do("PUT", "/shell/apps/demo/lock", `{"locked":false}`, nil); res.StatusCode != 200 {
		t.Fatalf("unlock: %d", res.StatusCode)
	}
	if st, b := e.page("demo", ""); st != 200 || b != "<p>changed</p>" {
		t.Fatalf("unlocked: %d %s", st, b)
	}
	if err := setMeta(e.data, "demo", func(m *appMeta) { m.Locked = true }); err != nil {
		t.Fatal(err)
	}
	if st, _ := e.page("demo", ""); st != 409 {
		t.Fatalf("missing seal trusted: %d", st)
	}
	e.touch("demo", "index.html", "<p>again</p>")
	if st, _ := e.page("demo", ""); st != 409 {
		t.Fatalf("then changed: %d", st)
	}
}

func TestServedPath(t *testing.T) {
	for p, want := range map[string]string{"/apps/a/": "", "/apps/a/x.js": "x.js", "/apps/a/sub/": "sub/", "/apps/a/sub/../x.js": "x.js",
		"/apps/a/../../etc/hosts": "etc/hosts"} {
		if got := servedPath(p, "a"); got != want {
			t.Fatalf("%s: %q, not %q", p, got, want)
		}
	}
}
