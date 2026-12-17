package shell

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// zipOf is a package of files, by name.
func zipOf(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for name, body := range files {
		f, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = f.Write([]byte(body))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// site is a site on 127.0.0.1 that offers apps: a catalogue, their packages,
// and a page of its own.
type site struct {
	*httptest.Server
	mu       sync.Mutex
	pkgs     map[string][]byte // by path
	cat      map[string]any
	wrongSum bool
	reads    int // of the catalogue
}

func newSite(t *testing.T) *site {
	t.Helper()
	s := &site{pkgs: map[string][]byte{}}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch {
		case r.URL.Path == wellKnown:
			s.reads++
			writeJSON(w, 200, s.cat)
		case r.URL.Path == "/about":
			_, _ = w.Write([]byte("<!doctype html><p>our apps</p>"))
		case s.pkgs[r.URL.Path] != nil:
			_, _ = w.Write(s.pkgs[r.URL.Path])
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	return s
}

// offer puts two apps in the catalogue, at these versions.
func (s *site) offer(t *testing.T, notes, timer string) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	apps := []any{}
	for id, v := range map[string]string{"notes": notes, "timer": timer} {
		pkg := zipOf(t, map[string]string{
			id + "/app.json":   `{"id":"` + id + `","name":"` + strings.ToUpper(id[:1]) + id[1:] + `","version":"` + v + `","icon":"icon.svg","https":[{"name":"time","method":"GET","url":"https://time.example.test/now"}]}`,
			id + "/index.html": "<p>" + id + " " + v + "</p>",
			id + "/icon.svg":   "<svg/>",
		})
		s.pkgs["/pkg/"+id+".webapp"] = pkg
		sum := sha256.Sum256(pkg)
		if s.wrongSum {
			sum[0]++
		}
		apps = append(apps, map[string]any{"id": id, "name": id, "version": v, "package": "/pkg/" + id + ".webapp",
			"sha256": hex.EncodeToString(sum[:])})
	}
	s.cat = map[string]any{"name": "A site", "apps": apps}
}

var asJSON = map[string]string{"Content-Type": "application/json"}

type offerReply struct {
	Offer     *offer     `json:"offer"`
	Catalogue *catalogue `json:"catalogue"`
	Error     string     `json:"error"`
}

func (e *shellEnv) offer(t *testing.T, body string, h map[string]string) (int, offerReply) {
	t.Helper()
	res, b := e.do("POST", "/shell/offers", body, h)
	var got offerReply
	_ = json.Unmarshal([]byte(b), &got)
	return res.StatusCode, got
}

// An app from a site: any page of it leads to its catalogue, an app chosen
// there is offered with what it may reach, and installed only at the person's
// word, remembering where it came from; a newer one there is its update, and
// the old one stays in its versions.
func TestCatalogueInstall(t *testing.T) {
	e := newShell(t)
	s := newSite(t)
	s.offer(t, "1.0.0", "2.0.0")
	e.s.catalogue = s.URL + wellKnown

	st, got := e.offer(t, `{"from":"`+s.URL+`/about"}`, asJSON)
	if st != 200 || got.Catalogue == nil || len(got.Catalogue.Apps) != 2 || got.Catalogue.From != s.URL+wellKnown {
		t.Fatalf("a page of the site: %d %+v", st, got)
	}
	st, got = e.offer(t, `{"from":"webapps://install?from=`+s.URL+wellKnown+`&id=notes"}`, asJSON)
	if st != 200 || got.Offer == nil || got.Offer.App.ID != "notes" || got.Offer.Installed != nil ||
		!strings.HasPrefix(got.Offer.Icon, "data:image/svg+xml;base64,") || len(got.Offer.Reaches) != 1 ||
		got.Offer.Site != strings.TrimPrefix(s.URL, "http://") {
		t.Fatalf("a webapps: link: %d %+v", st, got)
	}
	if _, ok := e.s.installed("notes"); ok {
		t.Fatal("installed before the person's word")
	}
	res, b := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false}`, asJSON)
	if res.StatusCode != 200 || !strings.Contains(b, `"id":"notes"`) {
		t.Fatalf("install: %d %s", res.StatusCode, b)
	}
	if src := metaOf(e.data, "notes").Source; src == nil || *src != (source{From: s.URL + wellKnown, ID: "notes"}) {
		t.Fatalf("where it came from: %+v", src)
	}
	if res, _ := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false}`, asJSON); res.StatusCode != 404 {
		t.Fatal("an offer installed twice")
	}
	if left, _ := os.ReadDir(filepath.Join(e.data, "offers")); len(left) != 0 {
		t.Fatalf("offers left behind: %v", left)
	}

	res, b = e.do("GET", "/shell/catalogue", "", nil)
	var c catalogue
	_ = json.Unmarshal([]byte(b), &c)
	if res.StatusCode != 200 || len(c.Apps) != 2 {
		t.Fatalf("the catalogue: %d %s", res.StatusCode, b)
	}
	for _, l := range c.Apps {
		if l.ID == "notes" && (!l.Installed || l.Have != "1.0.0" || !l.Here) || l.ID == "timer" && l.Installed {
			t.Fatalf("what the shell has of it: %+v", l)
		}
	}

	s.offer(t, "1.1.0", "2.0.0")
	res, b = e.do("GET", "/shell/updates", "", nil)
	if res.StatusCode != 200 || !strings.Contains(b, `"id":"notes"`) || !strings.Contains(b, `"version":"1.1.0"`) {
		t.Fatalf("updates: %d %s", res.StatusCode, b)
	}
	_, got = e.offer(t, `{"from":"`+s.URL+wellKnown+`","id":"notes"}`, asJSON)
	if got.Offer == nil || got.Offer.Installed == nil || !got.Offer.Installed.Same || got.Offer.Installed.Version != "1.0.0" {
		t.Fatalf("the update's offer: %+v", got)
	}
	if res, _ := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false}`, asJSON); res.StatusCode != 200 {
		t.Fatalf("update: %d", res.StatusCode)
	}
	if a, _ := e.s.installed("notes"); a.Version != "1.1.0" {
		t.Fatalf("after the update: %+v", a)
	}
	revs, err := revisions(e.data, "notes", 10)
	if err != nil || len(revs) < 2 {
		t.Fatalf("the version before kept: %v %v", revs, err)
	}
	if res, b := e.do("GET", "/shell/updates", "", nil); res.StatusCode != 200 || strings.Contains(b, `"notes"`) {
		t.Fatalf("updates after it: %s", b)
	}
}

// Apps from one catalogue: a check of updates asks it once for them all.
func TestUpdatesAskACatalogueOnce(t *testing.T) {
	e := newShell(t)
	s := newSite(t)
	s.offer(t, "1.0.0", "1.0.0")
	for _, id := range []string{"notes", "timer"} {
		_, got := e.offer(t, `{"from":"`+s.URL+wellKnown+`","id":"`+id+`"}`, asJSON)
		if got.Offer == nil {
			t.Fatalf("%s: %+v", id, got)
		}
		if res, b := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false}`, asJSON); res.StatusCode != 200 {
			t.Fatalf("install %s: %d %s", id, res.StatusCode, b)
		}
	}
	s.offer(t, "1.1.0", "1.2.0")
	s.mu.Lock()
	s.reads = 0
	s.mu.Unlock()
	res, b := e.do("GET", "/shell/updates", "", nil)
	if res.StatusCode != 200 || !strings.Contains(b, `"version":"1.1.0"`) || !strings.Contains(b, `"version":"1.2.0"`) {
		t.Fatalf("updates: %d %s", res.StatusCode, b)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.reads != 1 {
		t.Fatalf("the catalogue read %d times for one check", s.reads)
	}
}

// A package file, shared: installed beside the app with its id, or in its
// place; a locked app is never replaced; and an app shared is a package that
// installs as it was.
func TestCataloguePackageFile(t *testing.T) {
	e := newShell(t)
	res, pkg := e.do("GET", "/shell/apps/demo/package", "", nil)
	if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Disposition"), `filename=demo-1.0.0.webapp`) {
		t.Fatalf("share: %d %v", res.StatusCode, res.Header)
	}
	if res, _ := e.do("GET", "/shell/apps/demo/package", "", e.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("an app's page shared one: %d", res.StatusCode)
	}

	st, got := e.offer(t, pkg, map[string]string{"Content-Type": "application/octet-stream"})
	if st != 200 || got.Offer == nil || got.Offer.App.ID != "demo" || got.Offer.Installed == nil || got.Offer.Installed.Same ||
		got.Offer.Site != "" {
		t.Fatalf("the file: %d %+v", st, got)
	}
	if res, b := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":true}`, asJSON); res.StatusCode != 200 || !strings.Contains(b, `"id":"demo-2"`) {
		t.Fatalf("kept both: %d %s", res.StatusCode, b)
	}
	b, err := os.ReadFile(filepath.Join(e.data, "apps", "demo-2", "index.html"))
	if err != nil || string(b) != "<p>demo</p>" {
		t.Fatalf("its page: %q %v", b, err)
	}
	if metaOf(e.data, "demo-2").Source != nil {
		t.Fatal("a file has no place to update from")
	}

	if err := seal(e.data, "demo"); err != nil {
		t.Fatal(err)
	}
	if err := setMeta(e.data, "demo", func(m *appMeta) { m.Locked = true }); err != nil {
		t.Fatal(err)
	}
	_, got = e.offer(t, pkg, nil)
	if got.Offer == nil || !got.Offer.Installed.Locked {
		t.Fatalf("over a locked app: %+v", got)
	}
	if res, _ := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false}`, asJSON); res.StatusCode != 409 {
		t.Fatalf("replaced a locked app: %d", res.StatusCode)
	}
	if res, _ := e.do("DELETE", "/shell/offers/"+got.Offer.ID, "", nil); res.StatusCode != 204 {
		t.Fatalf("set aside: %d", res.StatusCode)
	}

	for name, bad := range map[string]string{
		"not a zip":       "hello",
		"no app.json":     string(zipOf(t, map[string]string{"index.html": "x"})),
		"outside":         string(zipOf(t, map[string]string{"app.json": `{"id":"evil"}`, "../escape.txt": "x"})),
		"WebApps' own id": string(zipOf(t, map[string]string{"app.json": `{"id":"shell"}`})),
	} {
		if st, got := e.offer(t, bad, nil); st != 400 || got.Error == "" {
			t.Fatalf("%s: %d %+v", name, st, got)
		}
	}
	if _, err := os.Stat(filepath.Join(e.data, "offers", "escape.txt")); err == nil {
		t.Fatal("a file outside its folder was written")
	}
	if st, _ := e.offer(t, string(zipOf(t, map[string]string{"app.json": `{"id":"x"}`})), e.as("demo", nil)); st != 404 {
		t.Fatalf("an app's page made an offer: %d", st)
	}
}

// What leads nowhere fails before anything is unpacked: an address that isn't
// https, a package other than its catalogue lists, an app it doesn't offer.
func TestCatalogueRefuses(t *testing.T) {
	e := newShell(t)
	s := newSite(t)
	s.wrongSum = true
	s.offer(t, "1.0.0", "1.0.0")
	for _, from := range []string{"http://example.test/app.webapp", "ftp://example.test/x", "", s.URL + "/nothing-here"} {
		if st, got := e.offer(t, `{"from":"`+from+`"}`, asJSON); st != 400 || got.Error == "" {
			t.Fatalf("%q: %d %+v", from, st, got)
		}
	}
	if st, got := e.offer(t, `{"from":"`+s.URL+wellKnown+`","id":"notes"}`, asJSON); st != 400 || !strings.Contains(got.Error, "SHA-256") {
		t.Fatalf("a package other than listed: %d %+v", st, got)
	}
	if st, got := e.offer(t, `{"from":"`+s.URL+wellKnown+`","id":"nope"}`, asJSON); st != 400 || !strings.Contains(got.Error, "no app") {
		t.Fatalf("an app not offered: %d %+v", st, got)
	}
}

// The command line installs a package file, or an address, as the person
// typed it.
func TestInstallFrom(t *testing.T) {
	s := newSite(t)
	s.offer(t, "1.0.0", "3.0.0")
	data := t.TempDir()
	if _, err := (Options{Data: data}).InstallFrom(t.Context(), s.URL+wellKnown, ""); err == nil || !strings.Contains(err.Error(), "-id") {
		t.Fatalf("a catalogue of two, none named: %v", err)
	}
	app, err := (Options{Data: data}).InstallFrom(t.Context(), s.URL+wellKnown, "timer")
	if err != nil || app.ID != "timer" || app.Version != "3.0.0" || metaOf(data, "timer").Source == nil {
		t.Fatalf("from the catalogue: %+v %v", app, err)
	}
	file := filepath.Join(t.TempDir(), "notes.webapp")
	if err := os.WriteFile(file, s.pkgs["/pkg/notes.webapp"], 0o600); err != nil {
		t.Fatal(err)
	}
	if app, err := (Options{Data: data}).InstallFrom(t.Context(), file, ""); err != nil || app.ID != "notes" {
		t.Fatalf("a package file: %+v %v", app, err)
	}
}

// A public shell offers nothing to install: no catalogue and no package, at
// the home or at an app's name.
func TestPublicOffersNoInstall(t *testing.T) {
	r := newRemote(t)
	for _, n := range []string{homeName, pubName} {
		for _, method := range []string{"GET", "HEAD"} {
			for _, p := range []string{wellKnown, "/.well-known/webapps/other.webapp", "/.well-known/webapps/demo.webapp", "/shell/apps/other/package", "/shell/apps/demo/package"} {
				if st, _, _ := r.fetch(method, n, p); st != 404 {
					t.Fatalf("%s %s%s: %d", method, n, p, st)
				}
			}
		}
	}
}

// Without a catalogue of its own, the shell lists none: Add an app takes an
// address or a file.
func TestNoDefaultCatalogue(t *testing.T) {
	e := newShell(t)
	if res, b := e.do("GET", "/shell/catalogue", "", nil); res.StatusCode != 200 || strings.TrimSpace(b) != "null" {
		t.Fatalf("catalogue: %d %s", res.StatusCode, b)
	}
}

// A catalogue's icons come to the page from the shell, as data: addresses:
// the person's browser asks the site nothing. What isn't a picture, or isn't
// the site's, shows as the app's letter.
func TestCatalogueIcons(t *testing.T) {
	e := newShell(t)
	s := newSite(t)
	s.offer(t, "1.0.0", "1.0.0")
	s.mu.Lock()
	s.pkgs["/icons/notes.svg"] = []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`)
	apps := s.cat["apps"].([]any) //nolint:forcetypeassert // the site's own catalogue, set just above
	for _, a := range apps {
		l := a.(map[string]any) //nolint:forcetypeassert // the site's own catalogue, set just above
		switch l["id"] {
		case "notes":
			l["icon"] = "/icons/notes.svg"
		case "timer":
			l["icon"] = "/about"
		}
	}
	apps = append(apps, map[string]any{"id": "elsewhere", "name": "Elsewhere", "version": "1.0.0", "package": "/pkg/notes.webapp", "icon": "http://192.0.2.1/icon.png"})
	s.cat["apps"] = apps
	s.mu.Unlock()
	for _, path := range []string{"/shell/catalogue?from=" + s.URL + wellKnown, ""} {
		var c *catalogue
		raw := ""
		if path != "" {
			_, raw = e.do("GET", path, "", nil)
			_ = json.Unmarshal([]byte(raw), &c)
		} else if st, got := e.offer(t, `{"from":"`+s.URL+`/about"}`, asJSON); st == 200 {
			c = got.Catalogue
		}
		if c == nil || len(c.Apps) != 3 {
			t.Fatalf("%q: %+v %s", path, c, raw)
		}
		for _, l := range c.Apps {
			want := l.ID == "notes"
			if got := strings.HasPrefix(l.Icon, "data:image/svg+xml;base64,"); got != want || !want && l.Icon != "" {
				t.Errorf("%q: %s's icon: %.60s", path, l.ID, l.Icon)
			}
		}
	}
}
