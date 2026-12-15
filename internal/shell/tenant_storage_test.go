package shell

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestProfileAppOrigins(t *testing.T) {
	a, b := newShell(t), newShell(t)
	// Both profiles deliberately use the same owner token and app ID.
	if a.s.appToken("demo") == b.s.appToken("demo") {
		t.Error("shared app token across profiles")
	}
	if res, _ := b.do("GET", "/apps/demo/", "", a.as("demo", nil)); res.StatusCode != http.StatusMisdirectedRequest {
		t.Errorf("accepted another profile's browser host: %d", res.StatusCode)
	}
	if again, err := browserProfile(a.data); err != nil || again != a.s.profile {
		t.Errorf("a restart changed the profile: %v", err)
	}
}

func TestExistingProfileKeepsAppURLs(t *testing.T) {
	for _, file := range []string{"token", "mcp-tokens"} {
		data := t.TempDir()
		backupWrite(t, filepath.Join(data, file), "existing credential")
		label, err := browserProfile(data)
		if err != nil {
			t.Fatal(err)
		}
		s := &shell{data: data, addr: "127.0.0.1:4721", profile: label}
		if got := s.appOrigin("demo"); got != "http://demo.localhost:4721" {
			t.Errorf("changed an existing app URL with %s present", file)
		}
	}
}

func TestAppDocumentAndFolderBoundaries(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"demo-two","name":"Demo"}`)
	for _, id := range []string{"demo", "demo-two"} {
		e.save(id, `"`+id+`"`)
		if res, _ := e.do("POST", "/shell/folders/"+id+"/shared?op=write&path=note", id, e.as(id, nil)); res.StatusCode != 204 {
			t.Fatalf("write %s: %d", id, res.StatusCode)
		}
	}
	for _, id := range []string{"demo", "demo-two"} {
		if _, got := e.do("GET", "/shell/apps/"+id+"/state", "", e.as(id, nil)); got != `"`+id+`"` {
			t.Errorf("wrong document for %s", id)
		}
		if _, got := e.do("GET", "/shell/folders/"+id+"/shared?op=read&path=note", "", e.as(id, nil)); got != id {
			t.Errorf("wrong folder for %s", id)
		}
	}
	for _, method := range []string{"GET", "DELETE"} {
		if res, _ := e.do(method, "/shell/folders/demo-two/shared?op=read&path=note", "", e.as("demo", nil)); res.StatusCode != 404 {
			t.Errorf("another app's folder: %s returned %d", method, res.StatusCode)
		}
	}
	// A forwarded request still has to match the app chosen by the router.
	req := httptest.NewRequestWithContext(t.Context(), "GET", e.s.appOrigin("demo")+"/apps/demo-two/app.json", nil)
	w := httptest.NewRecorder()
	e.s.serveAppFile(w, req, "demo-two")
	if w.Code != 404 {
		t.Fatalf("served an app's files on a different origin: %d", w.Code)
	}
}

func TestLinkedAppData(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other"}`)
	e.save("other", `"private"`)
	dir := filepath.Join(e.data, "state")
	if err := os.Symlink("other.json", filepath.Join(dir, "demo.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if res, got := e.do("GET", "/shell/apps/demo/state", "", e.as("demo", nil)); res.StatusCode < 400 || strings.Contains(got, "private") {
		t.Errorf("followed a document link: %d", res.StatusCode)
	}
	ts := e.s.turns
	spec := turnSpec{App: "other", Runtime: "codex", Folder: "shared", Session: "fixture"}
	if !ts.rememberSession(spec, spec.Session) {
		t.Fatal("could not record session")
	}
	marker := ts.sessionFile(spec, spec.Session)
	spec.App = "demo"
	if err := os.Symlink(marker, ts.sessionFile(spec, spec.Session)); err != nil {
		t.Fatal(err)
	}
	if ts.ownsSession(spec) {
		t.Error("accepted another app's linked session")
	}
}

func TestSharedCatalogueBackupNeedsReview(t *testing.T) {
	a, b := newShell(t), newShell(t)
	folder := t.TempDir()
	a.save("demo", `"first"`)
	b.save("demo", `"second"`)
	for _, e := range []*shellEnv{a, b} {
		if err := setMeta(e.data, "demo", func(m *appMeta) {
			m.Source = &source{From: "https://catalogue.invalid/", ID: "demo"}
			m.Storage = folder
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.s.storage.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	_, kept := b.storageOf()
	if len(kept) != 1 {
		t.Fatal("missing backup")
	}
	req := restoreRequest{Name: kept[0].Name}
	if !kept[0].Foreign {
		t.Error("classified the other profile's backup as local")
	}
	if _, err := b.s.storage.restore("demo", req, false); !errors.Is(err, errChanged) {
		t.Errorf("ordinary restore crossed profiles: %v", err)
	}
	if review, err := b.s.storage.restore("demo", req, true); err != nil || review.digest == "" {
		t.Fatalf("cannot review backup independently: %v", err)
	}
	backupCheck(t, filepath.Join(b.data, "state", "demo.json"), `"second"`)
}

func TestLegacyCatalogueBackupIdentity(t *testing.T) {
	e, _ := backupFixture(t)
	s := &shell{data: e.data, token: e.token}
	st := newStorage(s)
	if err := setMeta(e.data, "demo", func(m *appMeta) {
		m.Source = &source{From: "https://catalogue.invalid/", ID: "demo"}
	}); err != nil {
		t.Fatal(err)
	}
	// The original catalogue format kept the owner separate from this hash.
	old := sha256.Sum256([]byte(`["catalogue","demo","https://catalogue.invalid/","demo"]`))
	if got := st.lineage("demo"); got != hex.EncodeToString(old[:]) {
		t.Fatal("a legacy profile lost its first installation's backups")
	}
	if err := st.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	backupWrite(t, installationFile(e.data, "demo"), "new")
	if err := setMeta(e.data, "demo", func(m *appMeta) { m.Installation = "new" }); err != nil {
		t.Fatal(err)
	}
	if s.browserHost("demo", metaOf(s.data, "demo")) != "demo.new" {
		t.Error("legacy profile lost the replacement origin")
	}
	kept, err := st.kept("demo")
	if err != nil || len(kept) != 1 || !kept[0].Foreign {
		t.Fatal("replacement inherited a previous installation's backup", err)
	}
	if _, err := st.restore("demo", restoreRequest{Name: kept[0].Name}, true); err != nil {
		t.Fatal(err)
	}
}
