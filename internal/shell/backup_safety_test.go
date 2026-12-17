package shell

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

func backupFixture(t *testing.T) (*shellEnv, *folderPlace) {
	t.Helper()
	e := newShell(t)
	e.s.storage.delay = time.Hour
	folder := t.TempDir()
	if err := setMeta(e.data, "demo", func(m *appMeta) { m.Storage = folder }); err != nil {
		t.Fatal(err)
	}
	p, err := e.s.storage.destination(folder, "demo")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st := e.s.storage
		st.tmu.Lock()
		defer st.tmu.Unlock()
		for _, timer := range st.timers {
			timer.Stop()
		}
		_ = p.close()
	})
	return e, p
}

func backupWrite(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0600); err != nil {
		t.Fatal(err)
	}
}

func backupCheck(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path) //nolint:gosec // paths inside the test's temporary data folder
	if err != nil || string(got) != want {
		t.Fatalf("expected %q at %s: got %q %v", want, path, got, err)
	}
}

func TestBackupSafetyCopyIdentity(t *testing.T) {
	e := newShell(t)
	first := head(e.data, "demo")
	res, b := e.do("POST", "/shell/apps/demo/copy", `{"name":"My copy"}`, nil)
	var copied AppInfo
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &copied) != nil || copied.ID == "" || copied.ID == "demo" {
		t.Fatalf("copy: %d %s", res.StatusCode, b)
	}
	revs := e.revisions(copied.ID)
	if first == "" || len(revs) < 2 || revs[len(revs)-1].Hash != first {
		t.Fatal("no inherited history")
	}
	if res, b = e.do("POST", "/shell/apps/"+copied.ID+"/restore", `{"hash":"`+first+`"}`, nil); res.StatusCode != 200 {
		t.Fatalf("restore: %d %s", res.StatusCode, b)
	}
	if app, ok := e.s.installed(copied.ID); !ok || app.ID != copied.ID || app.Name != copied.Name {
		t.Fatal("copy lost its identity")
	}
	if _, ok := e.s.installed("demo"); !ok || head(e.data, "demo") != first {
		t.Fatal("original changed")
	}
}

func TestBackupSafetySameSecond(t *testing.T) {
	e, p := backupFixture(t)
	st := e.s.storage
	fixed := time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC)
	st.now = func() time.Time { return fixed }
	doc := filepath.Join(e.data, "state", "demo.json")
	backupWrite(t, filepath.Join(e.data, "folders", "demo", "notes", ".git", "private"), "never kept")
	for _, body := range []string{`{"v":1}`, `{"v":2}`, `{"v":3}`} {
		backupWrite(t, doc, body)
		if err := os.Chtimes(doc, fixed, fixed); err != nil {
			t.Fatal(err)
		}
		if err := st.keep("demo", ""); err != nil {
			t.Fatal(err)
		}
	}
	list, err := st.kept("demo")
	if err != nil || len(list) != 3 {
		t.Fatalf("three same-size writes at the same timestamp: %v %v", list, err)
	}
	seen := map[string]bool{}
	for _, v := range list {
		k, err := readKept(p, v.Name)
		if err != nil || !k.At.Equal(fixed) || k.Document == "" || seen[k.Document] || len(k.Folders) != 0 {
			t.Fatalf("invalid snapshot: %+v %v", k, err)
		}
		seen[k.Document] = true
	}
}

// A name a dot starts is never an app's: a folder or file so named, as one
// made before such folder names were refused, is left out and stops nothing.
func TestBackupLeavesOutDotNames(t *testing.T) {
	e, p := backupFixture(t)
	backupWrite(t, filepath.Join(e.data, "folders", "demo", ".old", "a.txt"), "older")
	backupWrite(t, filepath.Join(e.data, "folders", "demo", "notes", ".DS_Store"), "finder")
	backupWrite(t, filepath.Join(e.data, "folders", "demo", "notes", "a.txt"), "a note")
	backupWrite(t, filepath.Join(appDir(e.data, "demo"), ".env"), "secret")
	if err := e.s.storage.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	list, err := keptList(p)
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	k, err := readKept(p, list[0].Name())
	if err != nil || len(k.Folders) != 1 || k.Folders["notes/a.txt"] == "" || k.Files[".env"] != "" || k.Files["index.html"] == "" {
		t.Fatalf("kept: %+v %v", k, err)
	}
}

func TestBackupSafetyFolderDeletion(t *testing.T) {
	e, p := backupFixture(t)
	st := e.s.storage
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	st.now = func() time.Time { return now }
	for i, op := range []struct {
		method, path, body string
		count              int
	}{{"POST", "/shell/folders/demo/notes?op=write&path=note.txt", "hello", 1}, {"DELETE", "/shell/folders/demo/notes", "", 0}} {
		if res, b := e.do(op.method, op.path, op.body, nil); res.StatusCode != 204 {
			t.Fatalf("%s: %d %s", op.method, res.StatusCode, b)
		}
		if err := st.flush(); err != nil {
			t.Fatal(err)
		}
		list, err := st.kept("demo")
		if err != nil || len(list) != i+1 {
			t.Fatalf("%s did not schedule storage: %v %v", op.method, list, err)
		}
		k, err := readKept(p, list[0].Name)
		if err != nil || len(k.Folders) != op.count {
			t.Fatalf("folders after %s: %v %v", op.method, k.Folders, err)
		}
		now = now.Add(time.Second)
	}
}

func TestBackupSafetyCorruptRestore(t *testing.T) {
	e, p := backupFixture(t)
	st := e.s.storage
	doc := filepath.Join(e.data, "state", "demo.json")
	note := filepath.Join(e.data, "folders", "demo", "notes", "note.txt")
	page := filepath.Join(appDir(e.data, "demo"), "index.html")
	backupWrite(t, doc, `{"v":1}`)
	backupWrite(t, note, "old")
	if err := st.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	list, err := st.kept("demo")
	if err != nil || len(list) != 1 {
		t.Fatal(list, err)
	}
	k, err := readKept(p, list[0].Name)
	if err != nil {
		t.Fatal(err)
	}
	backupWrite(t, doc, `{"v":2}`)
	backupWrite(t, note, "new")
	backupWrite(t, page, "live")
	check := func() {
		t.Helper()
		if _, err := st.restore("demo", restoreRequest{Name: list[0].Name}, false); err == nil {
			t.Fatal("accepted invalid snapshot")
		}
		backupCheck(t, doc, `{"v":2}`)
		backupCheck(t, note, "new")
		backupCheck(t, page, "live")
	}
	for _, sum := range []string{k.Document, k.Folders["notes/note.txt"], k.Files["index.html"]} {
		if len(sum) != 64 {
			t.Fatal("missing blob")
		}
		path := blob(sum)
		original, err := p.read(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.write(path, []byte(`{"tampered":true}`)); err != nil {
			t.Fatal(err)
		}
		check()
		if err := p.write(path, original); err != nil {
			t.Fatal(err)
		}
	}
	rewrite := func(k keptApp) {
		raw, err := json.Marshal(k)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.write("kept/"+list[0].Name, raw); err != nil {
			t.Fatal(err)
		}
		check()
	}
	foreign := k
	foreign.App = "other"
	rewrite(foreign)
	invalid := k
	invalid.Document, err = p.put(strings.NewReader("{"))
	if err != nil {
		t.Fatal(err)
	}
	rewrite(invalid)
	k.Files["app.json"], err = p.put(strings.NewReader(`{"id":"another","name":"Another"}`))
	if err != nil {
		t.Fatal(err)
	}
	rewrite(k)
}

func TestBackupSafetySwapRollback(t *testing.T) {
	for _, failAt := range []int{0, 1, 2, 3} {
		t.Run(fmt.Sprint(failAt), func(t *testing.T) {
			data := t.TempDir()
			dst := targets(data, "demo")
			src := []string{filepath.Join(data, "next-app"), filepath.Join(data, "next-folders"), filepath.Join(data, "next-document")}
			items := func(p string, i int) string {
				if i == 2 {
					return p
				}
				return filepath.Join(p, "item")
			}
			for i, p := range dst {
				backupWrite(t, items(p, i), "old")
				if i != failAt {
					backupWrite(t, items(src[i], i), "new")
				}
			}
			called := false
			err := replaceAll(data, "demo", src, func() error { called = true; return errors.New("failed commit") })
			if err == nil || called != (failAt == 3) {
				t.Fatalf("unexpected result: %v %v", err, called)
			}
			for i, p := range dst {
				backupCheck(t, items(p, i), "old")
			}
			if _, err := os.Stat(journal(data, "demo")); !errors.Is(err, os.ErrNotExist) {
				t.Fatal("unfinished rollback", err)
			}
		})
	}
	data := t.TempDir()
	app := appDir(data, "demo")
	backupWrite(t, filepath.Join(app+".previous", "item"), "old")
	backupWrite(t, filepath.Join(app, "item"), "new")
	backupWrite(t, journal(data, "demo"), "[true]")
	if err := recoverUpdates(data); err != nil {
		t.Fatal(err)
	}
	backupCheck(t, filepath.Join(app, "item"), "old")
}

func TestBackupSafetyInterruptedUpload(t *testing.T) {
	dir := t.TempDir()
	backupWrite(t, filepath.Join(dir, "file"), "old")
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	for _, r := range []io.Reader{io.MultiReader(strings.NewReader("partial"), iotest.ErrReader(io.ErrUnexpectedEOF)), http.MaxBytesReader(nil, io.NopCloser(strings.NewReader("too big")), 3)} {
		if err := atomicUpload(root, "file", r); err == nil {
			t.Fatal("accepted incomplete upload")
		}
		backupCheck(t, filepath.Join(dir, "file"), "old")
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 1 {
			t.Fatal("temporary upload remains", files, err)
		}
	}
}

func TestBackupSafetyPruning(t *testing.T) {
	e, p := backupFixture(t)
	st := e.s.storage
	st.computer = "pc"
	st.now = func() time.Time { return time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) }
	for i := range keepNewest + 2 {
		owner, computer := st.owner, st.computer
		switch i {
		case 0:
			computer = "other-pc"
		case 1:
			owner = "another-profile"
		}
		k, _ := json.Marshal(keptApp{App: "demo", Lineage: st.lineage("demo"), Owner: owner, Computer: computer, Files: map[string]string{}})
		name := time.Date(2025, 1, 1, 0, 0, i, 0, time.UTC).Format("20060102T150405Z") + "-" + computer + ".json"
		if err := p.write("kept/"+name, k); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	list, err := st.kept("demo")
	if err != nil || len(list) != keepNewest+2 || list[len(list)-1].Here || list[len(list)-2].Here {
		t.Fatal("foreign backup pruned as this computer's", len(list), err)
	}
}
