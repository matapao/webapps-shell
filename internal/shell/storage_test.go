package shell

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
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
	p, err := e.s.storage.destination(there, "demo")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.close() }()
	// Older times kept, by this computer and another, listing a file that is no more.
	gone, err := p.put(strings.NewReader("gone"))
	if err != nil {
		t.Fatal(err)
	}
	young, err := p.put(strings.NewReader("young"))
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
		k, _ := json.Marshal(keptApp{App: "demo", Lineage: e.s.storage.lineage("demo"), Computer: e.s.storage.computer, Owner: e.s.storage.owner, Files: files})
		name := time.Date(2026, 1, 1, 0, 0, i, 0, time.UTC).Format("20060102T150405Z") + "-" + e.s.storage.computer + ".json"
		if err := p.write("kept/"+name, k); err != nil {
			t.Fatal(err)
		}
	}
	k, _ := json.Marshal(keptApp{App: "demo", Computer: "another", Files: map[string]string{"x": young}})
	if err := p.write("kept/20250101T000000Z-another.json", k); err != nil {
		t.Fatal(err)
	}
	if err := e.s.storage.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	_, kept := e.storageOf()
	if len(kept) != keepNewest+1 || kept[len(kept)-1].Computer != "another" {
		t.Fatalf("kept: %d", len(kept))
	}
	if p.has(blob(gone)) {
		t.Fatal("an old file nothing lists is still there")
	}
	if !p.has(blob(young)) {
		t.Fatal("another computer's file went")
	}
}

// A file kept again is as new as the snapshot that lists it: another
// computer, which may not have that snapshot yet, doesn't take it as old.
func TestStorageRenewsAReusedFile(t *testing.T) {
	there := t.TempDir()
	p, err := openFolder(there)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.close() }()
	sum, err := p.put(strings.NewReader("shared"))
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(there, "files", sum[:2], sum)
	old := time.Now().Add(-2 * removeAfter)
	for _, again := range []func() (string, error){
		func() (string, error) { return p.put(strings.NewReader("shared")) },
		// Known by its sum, a whole file there is neither read nor written again.
		func() (string, error) { return p.store(sum, iotest.ErrReader(io.ErrUnexpectedEOF)) },
	} {
		if err := os.Chtimes(name, old, old); err != nil {
			t.Fatal(err)
		}
		if got, err := again(); err != nil || got != sum {
			t.Fatalf("kept again: %q %v", got, err)
		}
		if info, err := os.Stat(name); err != nil || time.Since(info.ModTime()) > removeAfter/2 {
			t.Fatalf("still old: %v %v", info.ModTime(), err)
		}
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

func TestRestoreAcrossInstallations(t *testing.T) {
	e, p := backupFixture(t)
	folder := metaOf(e.data, "demo").Storage
	e.save("demo", `{"note":"first"}`)
	if err := e.s.storage.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	_, old := e.storageOf()
	if len(old) != 1 {
		t.Fatal("missing first backup")
	}
	pkg := string(zipOf(t, map[string]string{"app.json": `{"id":"demo","name":"New"}`, "index.html": "second"}))
	status, got := e.offer(t, pkg, map[string]string{"Content-Type": "application/octet-stream"})
	if status != 200 || got.Offer == nil {
		t.Fatalf("preview %d", status)
	}
	res, _ := e.do("POST", "/shell/offers/"+got.Offer.ID, `{"keep":false,"confirmReplace":true}`, asJSON)
	if res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	origin := e.s.appHost("demo")
	b, _ := json.Marshal(map[string]string{"folder": folder})
	const path = "/shell/apps/demo/storage"
	res, _ = e.do("PUT", path, string(b), nil)
	if res.StatusCode != 200 {
		t.Fatal(res.StatusCode)
	}
	_, after := e.storageOf()
	if len(after) != 2 || !after[1].Foreign || after[0].Foreign || after[1].AppName != "Demo" {
		t.Fatal("wrong backup provenance", after)
	}
	b, _ = json.Marshal(map[string]string{"name": old[0].Name})
	res, _ = e.do("POST", path+"/back", string(b), nil)
	if res.StatusCode == 200 {
		t.Error("ordinary restore crossed installation boundary")
	}
	res, reply := e.do("POST", path+"/review", string(b), nil)
	var review struct {
		Digest  string
		Reaches []string
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(reply), &review) != nil || review.Digest == "" || len(review.Reaches) != 1 {
		t.Fatalf("review failed: %d", res.StatusCode)
	}
	b, _ = json.Marshal(map[string]string{"name": old[0].Name, "copy": review.Digest})
	// Another computer may have replaced the index after the review.
	file := "kept/" + old[0].Name
	original, err := p.read(file)
	if err != nil {
		t.Fatal(err)
	}
	var changed keptApp
	if err := json.Unmarshal(original, &changed); err != nil {
		t.Fatal(err)
	}
	changed.Document = ""
	modified, _ := json.Marshal(changed)
	if err := p.write(file, modified); err != nil {
		t.Fatal(err)
	}
	if res, _ := e.do("POST", path+"/back", string(b), nil); res.StatusCode != 409 || e.exists("apps", "demo-copy") {
		t.Fatal("published a changed backup", res.StatusCode)
	}
	if err := p.write(file, original); err != nil {
		t.Fatal(err)
	}
	res, reply = e.do("POST", path+"/back", string(b), nil)
	var copyApp struct{ ID string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(reply), &copyApp) != nil || copyApp.ID == "" || copyApp.ID == "demo" {
		t.Fatalf("copy failed: %d", res.StatusCode)
	}
	backupCheck(t, filepath.Join(e.data, "state", copyApp.ID+".json"), `{"note":"first"}`)
	backupCheck(t, filepath.Join(appDir(e.data, "demo"), "index.html"), "second")
	if e.exists("state", "demo.json") || e.s.appHost("demo") != origin {
		t.Error("copy changed existing installation")
	}
}
