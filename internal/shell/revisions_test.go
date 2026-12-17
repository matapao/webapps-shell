package shell

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestCopyManifestFieldCase(t *testing.T) {
	e := newShell(t)
	src := appFolder(t, map[string]string{
		"app.json":   `{"id":"older","Name":"Original","Graph":{},"LocalTools":false,"Extra":9007199254740993}`,
		"index.html": "<p>Original</p>",
	})
	if _, err := installFolder(e.data, src, nil); err != nil {
		t.Fatal(err)
	}
	app, err := e.s.copyApp("older", "Copy", nil)
	if err != nil {
		t.Fatal(err)
	}
	if app.Name != "Copy" || !app.LocalTools || app.Graph == nil {
		t.Fatalf("copied manifest: %+v", app)
	}
	b, err := readAppFile(appDir(e.data, app.ID), "app.json")
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil || string(fields["Extra"]) != "9007199254740993" {
		t.Fatalf("changed an unrelated field: %s", b)
	}
}

// Only an app's id names an app's records: a path, or an app's name in other
// letters (its folder too, on a disk that ignores case), is no app's, is
// locked, and makes no folder.
func TestOnlyAppIDsNameApps(t *testing.T) {
	e := newShell(t)
	if m := metaOf(e.data, "demo"); m.Locked {
		t.Fatalf("the app itself: %+v", m)
	}
	for _, id := range []string{"Demo", "../escaped", "demo/..", "..", ""} {
		if m := metaOf(e.data, id); !m.Locked {
			t.Fatalf("%q: %+v", id, m)
		}
		if _, err := repoOf(e.data, id); err == nil {
			t.Fatalf("%q has versions", id)
		}
	}
	if _, err := os.Stat(filepath.Join(e.data, "escaped")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a folder made outside the versions: %v", err)
	}
}
