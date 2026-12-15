package shell

import (
	"encoding/json"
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
