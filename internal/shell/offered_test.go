package shell

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A public home offers the apps its operator lists, as any site offers apps to
// add, and no other package.
func TestOfferedApps(t *testing.T) {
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
	missing := func(paths ...string) {
		t.Helper()
		for _, p := range paths {
			if st, _, _ := r.fetch("GET", homeName, p); st != 404 {
				t.Errorf("%s: %d", p, st)
			}
		}
	}
	write("downloads/notes.webapp", "the package")
	write("downloads/other.webapp", "unlisted")
	missing(wellKnown, "/notes.webapp")

	sum := sha256.Sum256([]byte("the package"))
	digest := hex.EncodeToString(sum[:])
	good := `{"name":"Home","apps":[{"id":"notes","name":"Notes","version":"1.0","icon":"https://` + pubName + `/apps/demo/icon.svg",` +
		`"package":"/notes.webapp","sha256":"` + digest + `","installed":true,"note":"private"}]}`
	write("webapps.json", good)
	st, b, h := r.fetch("GET", homeName, wellKnown)
	if st != 200 || strings.Contains(b, "private") || strings.Contains(b, "installed") || h.Get("Content-Type") != "application/json" {
		t.Fatalf("list: %d %s %v", st, b, h)
	}
	// As another WebApps reads it, and then fetches the package.
	c, ok := readCatalogue([]byte(b), "https://"+homeName+wellKnown)
	if !ok || len(c.Apps) != 1 || c.Apps[0].Package != "https://"+homeName+"/notes.webapp" || c.Apps[0].SHA256 != digest {
		t.Fatalf("read: %+v", c)
	}
	if st, b, h := r.fetch("GET", homeName, "/notes.webapp"); st != 200 || b != "the package" || h.Get("X-Content-Type-Options") != "nosniff" ||
		h.Get("Content-Disposition") != `attachment; filename="notes.webapp"` {
		t.Errorf("package: %d %q %v", st, b, h)
	}
	missing("/other.webapp", "/webapps.json", "/downloads/notes.webapp", "/notes.webapp?", "/notes.webapp/", "/%6eotes.webapp", "/demo.webapp")
	for _, p := range []string{wellKnown, "/notes.webapp"} {
		if st, _, _ := r.fetch("GET", pubName, p); st != 404 {
			t.Errorf("a public app offered %s: %d", p, st)
		}
		if st, _, _ := r.fetch("POST", homeName, p); st != 405 {
			t.Errorf("POST %s: %d", p, st)
		}
	}
	for _, change := range [][2]string{
		{`"/notes.webapp"`, `"/../remote.json"`}, {`"/notes.webapp"`, `"https://example.com/notes.webapp"`},
		{`"id":"notes"`, `"id":"../notes"`}, {digest, digest[:40]}, {digest, ""}, {`"apps":[`, `"apps":[{},`}, {`}]}`, `}`},
	} {
		write("webapps.json", strings.Replace(good, change[0], change[1], 1))
		missing(wellKnown, "/notes.webapp")
	}
}
