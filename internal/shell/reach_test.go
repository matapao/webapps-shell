package shell

import (
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const testReach = `{"id":"demo","https":[{"name":"report","method":"POST","url":"https://example.invalid/report?key=fixture"}]}`

func TestRawReachCannotActivate(t *testing.T) {
	e := newShell(t)
	dir := appDir(e.data, "demo")
	before, err := readAppFile(dir, "app.json")
	if err != nil {
		t.Fatal(err)
	}
	// Client addresses are absent from the graph's exported JSON.
	e.touch("demo", "app.json", strings.Replace(string(before), "127.0.0.1", "localhost", 1))
	if e.s.activeApp("demo") || e.s.reloadApp("demo") == nil || e.s.g.Node("demo_send") != nil {
		t.Fatal("unreviewed graph endpoint stayed live")
	}
	e.touch("demo", "app.json", testReach)
	if status, _ := e.page("demo", ""); status != 409 {
		t.Fatal("raw manifest was served")
	}
	req := httptest.NewRequestWithContext(t.Context(), "POST", "/", nil)
	req.SetPathValue("name", "report")
	if _, _, status := e.s.grantedChannel(req, e.s.resourceScope("demo")); status == 0 {
		t.Fatal("new destination selected during a direct edit")
	}
	if _, err := e.s.installApp(dir); !errors.Is(err, errNewReach) {
		t.Fatalf("chat authorized an in-place install: %v", err)
	}
	if _, err := e.s.copyApp("demo", "Copy", nil); !errors.Is(err, errNewReach) {
		t.Fatalf("copy activated changed settings: %v", err)
	}
	if _, err := commitApp(e.data, "demo", "Raw edit"); err != nil {
		t.Fatal(err)
	}
	if err := e.s.initReach(); err != nil || e.s.activeApp("demo") {
		t.Fatal("restart activated an unapproved commit")
	}
	if _, err := e.s.addApp(dir, "reviewed", false); err != nil || !e.s.activeApp("demo") {
		t.Fatal("reviewed install failed", err)
	}
	m := metaOf(e.data, "demo")
	if _, body := e.do("GET", "/shell/apps", "", nil); strings.Contains(body, m.Reach) || strings.Contains(body, "key=fixture") {
		t.Fatal("leaked private network settings")
	}
	for _, changed := range []string{
		strings.Replace(testReach, "POST", "GET", 1),
		strings.Replace(testReach, "/report?", "/other?", 1),
		strings.Replace(testReach, "fixture", "changed", 1),
	} {
		e.touch("demo", "app.json", changed)
		if e.s.activeApp("demo") {
			t.Fatal("approval did not bind the method and full URL")
		}
	}
}

func TestChatImportCannotGrantReach(t *testing.T) {
	e := newShell(t)
	folder := appFolder(t, map[string]string{
		"app.json":   strings.Replace(testReach, "demo", "notes", 1),
		"index.html": "Notes",
	})
	if _, err := e.s.installApp(folder); !errors.Is(err, errNewReach) {
		t.Fatalf("chat installed a new app with network access: %v", err)
	}
	if _, err := (&turnEdits{}).install(e.s, folder); !errors.Is(err, errNewReach) || e.exists("apps", "notes") {
		t.Fatalf("turn installed a new app with network access: %v", err)
	}
}

func TestChatImportCannotRemoveReach(t *testing.T) {
	e := newShell(t)
	folder := appFolder(t, map[string]string{"app.json": testReach, "index.html": "original"})
	if _, err := e.s.addApp(folder, "reviewed", false); err != nil {
		t.Fatal(err)
	}
	before := e.s.installedFingerprint("demo")
	const offline = `{"id":"demo"}`
	backupWrite(t, filepath.Join(folder, "app.json"), offline)
	if _, err := e.s.installApp(folder); !errors.Is(err, errNewReach) || e.s.installedFingerprint("demo") != before {
		t.Fatal("chat removed an existing grant through a folder update")
	}
	e.touch("demo", "app.json", offline)
	if _, err := e.s.installApp(appDir(e.data, "demo")); !errors.Is(err, errNewReach) || e.s.activeApp("demo") {
		t.Fatal("chat approved an in-place change to the app's grants")
	}
}

func TestReachMigration(t *testing.T) {
	data := t.TempDir()
	s := &shell{data: data}
	for _, id := range []string{"kept", "changed", "offline"} {
		manifest := strings.Replace(testReach, "demo", id, 1)
		if id == "offline" {
			manifest = `{"id":"offline"}`
		}
		dir := appFolder(t, map[string]string{"app.json": manifest, "index.html": "legacy"})
		if _, err := installFolder(data, dir, nil); err != nil {
			t.Fatal(err)
		}
		if err := setMeta(data, id, func(m *appMeta) { m.Reach = "" }); err != nil {
			t.Fatal(err)
		}
	}
	backupWrite(t, filepath.Join(appDir(data, "changed"), "app.json"), strings.NewReplacer("demo", "changed", "POST", "GET").Replace(testReach))
	backupWrite(t, filepath.Join(appDir(data, "offline"), "app.json"), `{"id":"offline","name":"Renamed"}`)
	backupWrite(t, filepath.Join(appDir(data, "unknown"), "app.json"), strings.Replace(testReach, "demo", "unknown", 1))
	// A damaged profile must remain eligible for migration after repair.
	settings, err := readProfileFile(metaFile(data))
	if err != nil {
		t.Fatal(err)
	}
	backupWrite(t, metaFile(data), "{")
	if err := s.initReach(); err == nil {
		t.Fatal("migration accepted unreadable app settings")
	}
	if _, err := os.Stat(filepath.Join(data, "reach-v1")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("failed migration wrote a completion marker")
	}
	backupWrite(t, metaFile(data), string(settings))
	if err := s.initReach(); err != nil || !s.activeApp("kept") || !s.activeApp("offline") || s.activeApp("changed") || s.activeApp("unknown") {
		t.Fatal("migration failed to distinguish recorded apps from unverified changes", err)
	}
	backupWrite(t, filepath.Join(appDir(data, "offline"), "app.json"), strings.Replace(testReach, "demo", "offline", 1))
	for _, id := range []string{"offline", "changed", "unknown"} {
		if _, err := commitApp(data, id, "Unreviewed change"); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(filepath.Join(data, "reach-v1")); err != nil {
		t.Fatal(err)
	}
	if err := s.initReach(); err != nil || s.activeApp("changed") || s.activeApp("offline") || s.activeApp("unknown") {
		t.Fatal("an unreviewed change gained access on restart")
	}
	if err := setMeta(data, "kept", func(m *appMeta) { m.Reach = "" }); err != nil {
		t.Fatal(err)
	}
	if err := s.initReach(); err != nil || s.activeApp("kept") {
		t.Fatal("restart recreated a missing approval after migration")
	}
}

func TestRestoreCannotExpandReach(t *testing.T) {
	e, _ := backupFixture(t)
	old := head(e.data, "demo")
	if err := e.s.storage.keep("demo", ""); err != nil {
		t.Fatal(err)
	}
	_, kept := e.storageOf()
	folder := appFolder(t, map[string]string{"app.json": testReach, "index.html": "new"})
	if _, err := e.s.installApp(folder); !errors.Is(err, errNewReach) {
		t.Fatalf("chat changed an existing app's reach: %v", err)
	}
	if _, err := e.s.addApp(folder, "reviewed", false); err != nil {
		t.Fatal(err)
	}
	if _, err := restoreRevision(e.data, "demo", old, e.s, e.s.validateAppGraph); !errors.Is(err, errNewReach) {
		t.Fatalf("rollback changed the approved graph: %v", err)
	}
	if _, err := e.s.storage.restore("demo", restoreRequest{Name: kept[0].Name}, false); !errors.Is(err, errNewReach) {
		t.Fatalf("backup changed the approved graph: %v", err)
	}
	if status, page := e.page("demo", ""); status != 200 || page != "new" {
		t.Fatal("failed restore changed the active app")
	}
}
