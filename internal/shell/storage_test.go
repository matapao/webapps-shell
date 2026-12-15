package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// storageOf is the demo app's storage, as the person sees it.
func (e *shellEnv) storageOf() (folder string, kept []keptView) {
	e.t.Helper()
	res, b := e.do("GET", "/shell/apps/demo/storage", "", nil)
	var got struct {
		Folder string
		Kept   []keptView
	}
	if err := json.Unmarshal([]byte(b), &got); err != nil || res.StatusCode != 200 {
		e.t.Fatalf("storage: %d %s", res.StatusCode, b)
	}
	return got.Folder, got.Kept
}

// save writes the app's document, over the revision it has now.
func (e *shellEnv) save(id, doc string) {
	e.t.Helper()
	res, _ := e.do("GET", "/shell/apps/"+id+"/state", "", nil)
	if res, b := e.do("PUT", "/shell/apps/"+id+"/state", doc, map[string]string{"If-Match": res.Header.Get("ETag")}); res.StatusCode != 204 {
		e.t.Fatalf("save: %d %s", res.StatusCode, b)
	}
}

// An app's storage is a folder: it is kept there as it is, each file once,
// again only when it changed, and brought back from there as it was.
func TestStorageInAFolder(t *testing.T) {
	e := newShell(t)
	e.s.storage.delay = time.Hour // kept when the test says, not after a while
	there := t.TempDir()

	for _, body := range []string{`{"folder":"not/whole"}`, `{"folder":"` + filepath.ToSlash(filepath.Join(there, "nothing")) + `"}`, `{}`} {
		if res, b := e.do("PUT", "/shell/apps/demo/storage", body, nil); res.StatusCode != 400 {
			t.Fatalf("storage %s: %d %s", body, res.StatusCode, b)
		}
	}
	if folder, kept := e.storageOf(); folder != "" || len(kept) != 0 {
		t.Fatalf("before: %q %+v", folder, kept)
	}

	e.save("demo", `{"items":["milk"]}`)
	if err := os.MkdirAll(filepath.Join(e.data, "folders", "demo", "notes"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(e.data, "folders", "demo", "notes", "a.txt"), []byte("a note"), 0o600); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(map[string]string{"folder": there})
	if res, b := e.do("PUT", "/shell/apps/demo/storage", string(body), nil); res.StatusCode != 200 {
		t.Fatalf("storage: %d %s", res.StatusCode, b)
	}
	folder, kept := e.storageOf()
	if folder != there || len(kept) != 1 || kept[0].Files != 4 || !kept[0].Here {
		t.Fatalf("kept once: %q %+v", folder, kept)
	}
	files := func() int {
		n := 0
		_ = filepath.WalkDir(filepath.Join(there, "WebApps", "demo", "files"), func(_ string, d os.DirEntry, _ error) error {
			if d != nil && !d.IsDir() {
				n++
			}
			return nil
		})
		return n
	}
	if n := files(); n != 5 { // app.json, index.html, icon.svg, the note, the document
		t.Fatalf("files in the folder: %d", n)
	}

	// Nothing changed: nothing new is kept.
	if err := e.s.storage.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	if _, kept := e.storageOf(); len(kept) != 1 {
		t.Fatalf("kept again with nothing changed: %+v", kept)
	}

	// The document changed: kept again, with only the document added. The
	// newer is named later than the first, as a second passes.
	e.s.storage.computer = "other-one"
	e.save("demo", `{"items":["milk","bread"]}`)
	if err := e.s.storage.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	_, kept = e.storageOf()
	if len(kept) != 2 || files() != 6 {
		t.Fatalf("after a change: %d files, %+v", files(), kept)
	}
	newest := kept[0]
	if kept[0].Computer != "other-one" {
		newest = kept[1]
	}
	first := kept[0]
	if first.Name == newest.Name {
		first = kept[1]
	}

	// An app's page sees none of it.
	if res, _ := e.do("GET", "/shell/apps/demo/storage", "", map[string]string{"Authorization": "Bearer " + e.s.appToken("demo"),
		"Host": strings.TrimPrefix(e.s.appOrigin("demo"), "http://")}); res.StatusCode != 404 {
		t.Fatalf("storage seen by the app: %d", res.StatusCode)
	}

	// Brought back as it was first kept: the document and the files, and the
	// app's files as a revision of their own.
	_ = os.WriteFile(filepath.Join(e.data, "folders", "demo", "notes", "b.txt"), []byte("later"), 0o600)
	_ = os.WriteFile(filepath.Join(e.data, "apps", "demo", "index.html"), []byte("<p>changed</p>"), 0o600)
	if _, err := commitApp(e.data, "demo", "A change"); err != nil {
		t.Fatal(err)
	}
	if res, b := e.do("POST", "/shell/apps/demo/storage/back", `{"name":"`+first.Name+`"}`, nil); res.StatusCode != 200 {
		t.Fatalf("back: %d %s", res.StatusCode, b)
	}
	if res, b := e.do("GET", "/shell/apps/demo/state", "", nil); res.StatusCode != 200 || b != `{"items":["milk"]}` {
		t.Fatalf("the document brought back: %s", b)
	}
	if _, err := os.Stat(filepath.Join(e.data, "folders", "demo", "notes", "b.txt")); err == nil {
		t.Fatal("a file written after it was kept is still there")
	}
	if b, _ := os.ReadFile(filepath.Join(e.data, "folders", "demo", "notes", "a.txt")); string(b) != "a note" {
		t.Fatalf("the note brought back: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(e.data, "apps", "demo", "index.html")); string(b) != "<p>demo</p>" {
		t.Fatalf("the page brought back: %q", b)
	}
	if revs := e.revisions("demo"); !strings.HasPrefix(revs[0].Message, "From the folder: ") || revs[1].Message != "A change" {
		t.Fatalf("revisions: %+v", revs)
	}

	// What isn't in the folder yet (a cloud still syncing it) brings nothing back.
	missing := `{"app":"demo","files":{"index.html":"` + strings.Repeat("0", 64) + `"}}`
	if err := os.WriteFile(filepath.Join(there, "WebApps", "demo", "kept", "20200101T000000Z-elsewhere.json"), []byte(missing), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, b := e.do("POST", "/shell/apps/demo/storage/back", `{"name":"20200101T000000Z-elsewhere.json"}`, nil); res.StatusCode != 409 {
		t.Fatalf("back without its files: %d %s", res.StatusCode, b)
	}
	if res, _ := e.do("POST", "/shell/apps/demo/storage/back", `{"name":"../../x.json"}`, nil); res.StatusCode != 400 {
		t.Fatalf("back from no such name: %d", res.StatusCode)
	}

	// A locked app isn't brought back; storage off keeps nothing more.
	if res, _ := e.do("PUT", "/shell/apps/demo/lock", `{"locked":true}`, nil); res.StatusCode != 200 {
		t.Fatal("lock")
	}
	if res, _ := e.do("POST", "/shell/apps/demo/storage/back", `{"name":"`+newest.Name+`"}`, nil); res.StatusCode != 423 && res.StatusCode != 409 && res.StatusCode != 403 {
		t.Fatalf("back while locked: %d", res.StatusCode)
	}
	if res, _ := e.do("PUT", "/shell/apps/demo/storage", `{"folder":""}`, nil); res.StatusCode != 200 {
		t.Fatal("storage off")
	}
	if folder, kept := e.storageOf(); folder != "" || len(kept) != 0 {
		t.Fatalf("off: %q %+v", folder, kept)
	}
}

// A computer keeps its newest; files nothing lists go only when old enough
// not to be another computer's, still on its way.
func TestStorageTidies(t *testing.T) {
	e := newShell(t)
	e.s.storage.delay = time.Hour
	there := t.TempDir()
	if err := setMeta(e.data, "demo", func(m *appMeta) { m.Storage = there }); err != nil {
		t.Fatal(err)
	}
	p, err := openFolder(there)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.close() }()
	base := "WebApps/demo"
	// Older times kept, by this computer and another, listing a file that is no more.
	gone, err := p.put(base+"/files", strings.NewReader("gone"))
	if err != nil {
		t.Fatal(err)
	}
	young, err := p.put(base+"/files", strings.NewReader("young"))
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * removeAfter)
	if err := os.Chtimes(filepath.Join(there, "WebApps", "demo", "files", gone[:2], gone), old, old); err != nil {
		t.Fatal(err)
	}
	for i := range keepNewest {
		files := map[string]string{}
		if i == 0 { // the oldest, which goes, alone lists it
			files["x"] = gone
		}
		k, _ := json.Marshal(keptApp{App: "demo", Computer: e.s.storage.computer, Owner: e.s.storage.owner, Files: files})
		name := time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format("20060102T150405Z") + "-" + e.s.storage.computer + ".json"
		if err := p.write(base+"/kept/"+name, k); err != nil {
			t.Fatal(err)
		}
	}
	k, _ := json.Marshal(keptApp{App: "demo", Computer: "another", Files: map[string]string{"x": young}})
	if err := p.write(base+"/kept/20250101T000000Z-another.json", k); err != nil {
		t.Fatal(err)
	}
	if err := e.s.storage.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	_, kept := e.storageOf()
	if len(kept) != keepNewest+1 || kept[len(kept)-1].Computer != "another" {
		t.Fatalf("kept: %d", len(kept))
	}
	if p.has(base + "/files/" + gone[:2] + "/" + gone) {
		t.Fatal("an old file nothing lists is still there")
	}
	if !p.has(base + "/files/" + young[:2] + "/" + young) {
		t.Fatal("another computer's file went")
	}
}

// The folders clouds keep in step are found by their kind.
func TestStoragePlaces(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	for _, dir := range []string{
		"Library/Mobile Documents/com~apple~CloudDocs",
		"Library/CloudStorage/GoogleDrive-someone@example.com/My Drive",
		"Library/CloudStorage/OneDrive-Personal",
		"Library/CloudStorage/Jottacloud",
		"Library/CloudStorage/SomeCloud-x",
		"Dropbox",
		"OneDrive - Company",
		"Documents",
	} {
		if err := os.MkdirAll(filepath.Join(home, filepath.FromSlash(dir)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	got := map[string]string{}
	for _, p := range places() {
		got[p.Kind+":"+p.Name] = p.Path
	}
	for _, want := range []string{"icloud:", "google:My Drive", "onedrive:Personal", "jottacloud:", "cloud:SomeCloud", "dropbox:", "onedrive:Company", "documents:"} {
		if got[want] == "" {
			t.Errorf("no %s in %v", want, got)
		}
	}
}
