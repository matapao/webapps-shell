package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCreatorFiles(t *testing.T) {
	e := newShell(t)
	const path = "/shell/apps/demo/source"
	const key = "X-WebApps-Installation"
	version := metaOf(e.data, "demo").Installation
	headers := map[string]string{key: version}
	get := func() map[string]any {
		t.Helper()
		res, b := e.do("GET", path+"?path=app.json", "", headers)
		var got map[string]any
		if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil || got["fingerprint"] != e.s.installedFingerprint("demo") || got["text"] == nil {
			t.Fatalf("source %d %s", res.StatusCode, b)
		}
		return got
	}
	for _, h := range []map[string]string{nil, {key: "retired"}, e.as("demo", map[string]string{key: version})} {
		if res, _ := e.do("GET", path, "", h); res.StatusCode < 400 {
			t.Fatal("source exposed")
		}
	}
	for _, p := range []string{"../app.json", ".git/config", "/app.json"} {
		if res, _ := e.do("GET", path+"?path="+p, "", headers); res.StatusCode != 404 {
			t.Fatalf("read %s: %d", p, res.StatusCode)
		}
	}
	snapshot := get()
	save := func(want int, h map[string]string, edit map[string]any, approved string) string {
		t.Helper()
		raw, err := json.Marshal(map[string]any{"fingerprint": snapshot["fingerprint"], "edits": edit, "approved": approved})
		if err != nil {
			t.Fatal(err)
		}
		res, b := e.do("POST", path, string(raw), h)
		if res.StatusCode != want {
			t.Fatalf("want %d got %d %s", want, res.StatusCode, b)
		}
		return b
	}
	write := func(name, v string) map[string]any {
		return map[string]any{"files": []deployFile{{Path: name, Text: v}}}
	}
	edit := write("src/main.js", "let x = 1")
	save(404, e.as("demo", map[string]string{key: version}), edit, "")
	save(409, map[string]string{key: "another"}, edit, "")
	save(400, headers, write("../index.html", "bad"), "")
	save(409, headers, map[string]any{"remove": []string{"ICON.svg"}}, "")
	if _, err := os.Stat(filepath.Join(appDir(e.data, "demo"), "Index.html")); err == nil {
		save(400, headers, write("Index.html", "unintended replacement"), "")
	}
	save(400, headers, map[string]any{"remove": []string{"index.html"}}, "")
	save(200, headers, edit, "")
	save(409, headers, write("src/main.js", "stale"), "")
	snapshot = get()
	save(200, headers, map[string]any{"remove": []string{"src/main.js"}}, "")
	snapshot = get()
	manifest, _ := snapshot["text"].(string)
	manifest = strings.TrimSuffix(strings.TrimSpace(manifest), "}") + "," + reviewGrant + "}"
	change := write("app.json", manifest)
	b := save(200, headers, change, "")
	var review struct{ Digest string }
	if json.Unmarshal([]byte(b), &review) != nil || len(review.Digest) != 64 || !strings.Contains(b, "api.example.test") || strings.Contains(b, "private") || get()["text"] != snapshot["text"] {
		t.Fatalf("unreviewed write or unsafe review: %s", b)
	}
	save(400, headers, write("app.json", strings.Replace(manifest, "private-path", "other", 1)), review.Digest)
	save(200, headers, change, review.Digest)
	if get()["text"] != manifest {
		t.Fatal("reviewed manifest not saved")
	}
	if res, _ := e.do("PUT", "/shell/apps/demo/lock", "{\"locked\":true}", headers); res.StatusCode != 200 {
		t.Fatalf("locking app: %d", res.StatusCode)
	}
	if res, _ := e.do("GET", path, "", headers); res.StatusCode != 403 {
		t.Fatalf("locked app: %d", res.StatusCode)
	}
	save(409, headers, edit, "")
}

func TestCreatorTools(t *testing.T) {
	s := newShell(t).s
	tools := s.appTools(&turnEdits{turn: &turn{spec: turnSpec{App: "shell", Make: "demo"}}})
	want := map[string]bool{"read_app": true, "deploy_app": true, "app_api": true}
	for _, tool := range tools {
		if !want[tool.tool.Name] {
			t.Fatalf("unexpected %s", tool.tool.Name)
		}
		delete(want, tool.tool.Name)
	}
	if len(want) > 0 {
		t.Fatalf("missing %v", want)
	}
}

func TestCreatorFileLimits(t *testing.T) {
	e := newShell(t)
	file := filepath.Join(appDir(e.data, "demo"), "icon.svg")
	if err := os.Truncate(file, sourcePreviewLimit+1); err != nil {
		t.Fatal(err)
	}
	res, b := e.do("GET", "/shell/apps/demo/source?path=icon.svg", "", map[string]string{"X-WebApps-Installation": metaOf(e.data, "demo").Installation})
	var got struct {
		Large bool
		Text  *string
	}
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil || !got.Large || got.Text != nil {
		t.Fatalf("unbounded preview %d, %d bytes", res.StatusCode, len(b))
	}
	if err := os.Truncate(file, maxExpanded+1); err != nil {
		t.Fatal(err)
	}
	if err := editAppFiles(appDir(e.data, "demo"), []deployFile{{Path: "side.css", Text: "h1{}"}}, nil); err == nil {
		t.Fatal("oversize tree accepted")
	}
}

func TestOfferShowsReviewedAuthority(t *testing.T) {
	app := AppInfo{HTTPS: []Grant{{Name: "queue", Method: "post", URL: "https://api.example.test:9443/hidden?token=private"}}}
	if got := reaches(app); len(got) != 1 || got[0] != "POST https://api.example.test:9443" {
		t.Fatalf("unexpected review %v", got)
	}
}
