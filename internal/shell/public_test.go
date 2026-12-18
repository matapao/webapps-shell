package shell

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemotePublicDownloads(t *testing.T) {
	r := newRemote(t)
	dir := r.s.remote.dir
	if err := os.Mkdir(filepath.Join(dir, "downloads"), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(file, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, file), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const mac = "/WebApps.dmg"
	const image = `{"system":"macos","arch":"universal","url":"https://` + homeName + mac + `","version":"0.1.5","signing":"notarized"}`
	const list = `[` + image + `,
		{"system":"linux","arch":"amd64","url":"https://` + homeName + `/WebApps-linux-amd64.run","version":"0.1.3","signing":"unsigned"},
		{"system":"linux","arch":"arm64","url":"https://` + homeName + `/WebApps-linux-arm64.run","version":"0.1.3","signing":"unsigned"},
		{"system":"windows","arch":"x64","url":"https://` + homeName + `/WebApps-windows-x64-setup.exe","version":"0.1.3","signing":"unsigned"},
		{"system":"windows","arch":"arm64","url":"https://` + homeName + `/WebApps-windows-arm64-setup.exe","version":"0.1.3","signing":"unsigned"}]`
	write("installers.json", list)
	if status, body, _ := r.fetch("GET", homeName, "/shell/public"); status != 200 ||
		strings.Count(body, `"signing":"notarized"`) != 1 || strings.Count(body, `"signing":"unsigned"`) != 4 ||
		strings.Count(body, `"version":"0.1.5"`) != 1 || strings.Count(body, `"version":"0.1.3"`) != 4 {
		t.Errorf("installer versions and signing status: %d %s", status, body)
	}
	if st, _, _ := r.fetch("GET", homeName, mac); st != 404 {
		t.Fatalf("missing file: %d", st)
	}
	for _, item := range []struct{ path, media string }{
		{mac, "application/x-apple-diskimage"},
		{"/WebApps-linux-amd64.run", "application/octet-stream"},
		{"/WebApps-linux-arm64.run", "application/octet-stream"},
		{"/WebApps-windows-x64-setup.exe", "application/octet-stream"},
		{"/WebApps-windows-arm64-setup.exe", "application/octet-stream"},
	} {
		write("downloads"+item.path, "installer "+item.path)
		status, body, h := r.fetch("GET", homeName, item.path)
		if status != 200 || body != "installer "+item.path || h.Get("Content-Type") != item.media ||
			h.Get("Content-Disposition") != `attachment; filename="`+item.path[1:]+`"` ||
			h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Cache-Control") != "no-store" {
			t.Errorf("%s: %d %v", item.path, status, h)
		}
		if st, b, head := r.fetch("HEAD", homeName, item.path); st != 200 || b != "" ||
			head.Get("Content-Length") == "" || head.Get("Content-Length") != h.Get("Content-Length") {
			t.Errorf("HEAD %s: %d %v", item.path, st, head)
		}
		if st, _, _ := r.fetch("GET", pubName, item.path); st != 404 {
			t.Errorf("public app offered %s: %d", item.path, st)
		}
	}
	if st, b, h := r.at(homeName, "GET", mac, "", map[string]string{"Range": "bytes=2-5"}); st != 206 ||
		b != "stal" || h.Get("Content-Range") != "bytes 2-5/22" {
		t.Errorf("resume: %d %v", st, h)
	}
	if st, _, h := r.at(homeName, "GET", mac, "", map[string]string{"Range": "bytes=22-"}); st != 416 ||
		h.Get("Content-Range") != "bytes */22" {
		t.Errorf("past end: %d %v", st, h)
	}
	if st, _, _ := r.fetch("POST", homeName, mac); st != 405 {
		t.Errorf("POST: %d", st)
	}
	if st, _, _ := r.at(homeName, "GET", mac, "", map[string]string{"Host": pubName}); st != 421 {
		t.Errorf("wrong host: %d", st)
	}
	for _, path := range []string{"/downloads/", "/downloads/WebApps.dmg", "/installers.json", "/remote.json",
		"/WebApps.dmg/", "/%57ebApps.dmg", "/other/../WebApps.dmg", mac + "?as=another", mac + "?"} {
		if st, _, _ := r.fetch("GET", homeName, path); st != 404 {
			t.Errorf("unexpected download at %s: %d", path, st)
		}
	}
	for _, other := range []string{
		strings.Replace(list, "macos", "windows", 1),
		strings.Replace(list, "notarized", "unknown", 1),
		strings.Replace(list, "unsigned", "notarized", 1),
		strings.Replace(list, "universal", "arm64", 1),
		strings.Replace(list, homeName, pubName, 1),
		strings.Replace(list, mac, mac+"?old", 1),
		"[]",
	} {
		write("installers.json", other)
		if st, _, _ := r.fetch("GET", homeName, mac); st != 404 {
			t.Errorf("unlisted installer: %d", st)
		}
	}
	write("installers.json", strings.Replace(list, `"arch":"x64"`, `"arch":"arm64"`, 1))
	if st, _, _ := r.fetch("GET", homeName, "/WebApps-windows-x64-setup.exe"); st != 404 {
		t.Fatalf("Windows download with the wrong architecture: %d", st)
	}
	// Retired files must remain unavailable even before an operator replaces an old manifest.
	const retired = "/WebApps-Desktop.dmg"
	write("downloads"+retired, "old build")
	write("installers.json", `[`+image+`,
		{"system":"macos","arch":"universal","url":"https://`+homeName+retired+`","bytes":123},
		{"system":"windows","arch":"x64","url":"https://example.com/release/WebApps%2DDesktop-windows-x64-setup.exe?old"},
		{"system":"windows"}]`)
	if status, body, _ := r.fetch("GET", homeName, "/shell/public"); status != 200 ||
		!strings.Contains(body, `"installers":[`+image+`,{"system":"windows"}]`) {
		t.Fatalf("expected the current Mac build and Windows placeholder: %d %s", status, body)
	}
	for _, path := range []string{retired, "/WebApps-windows-x64-setup.exe", "/WebApps-windows-arm64-setup.exe"} {
		for _, method := range []string{"GET", "HEAD"} {
			if st, _, _ := r.fetch(method, homeName, path); st != 404 {
				t.Errorf("unexpected %s download %s: %d", method, path, st)
			}
		}
	}
	// Even a listed URL cannot publish another file from the same directory.
	write("downloads/notes.txt", "private")
	write("installers.json", strings.Replace(list, mac, "/notes.txt", 1))
	if st, b, _ := r.fetch("GET", homeName, "/notes.txt"); st != 404 || strings.Contains(b, "private") {
		t.Errorf("served a listed non-installer: %d", st)
	}
}

func TestPublicInstallerLinks(t *testing.T) {
	dir := appFolder(t, map[string]string{
		"installers.json": `[{"system":"macos","arch":"universal","url":"https://` + homeName + `/WebApps.dmg"}]`,
		"WebApps.dmg":     "private",
	})
	rm := &remote{dir: dir}
	rejected := func() {
		t.Helper()
		w := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(t.Context(), "GET", "/WebApps.dmg", nil)
		req.Host = homeName
		rm.public(w, req, nil, homeName, "", true)
		if w.Code != 404 || strings.Contains(w.Body.String(), "private") || w.Header().Get("Content-Disposition") != "" {
			t.Errorf("exposed private file: %d", w.Code)
		}
	}
	downloads := filepath.Join(dir, "downloads")
	if err := os.Symlink(".", downloads); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	rejected()
	if err := os.Remove(downloads); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(downloads, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(downloads, "WebApps.dmg")
	if err := os.Symlink("../WebApps.dmg", file); err != nil {
		t.Fatal(err)
	}
	rejected()
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0o700); err != nil {
		t.Fatal(err)
	}
	rejected()
}
