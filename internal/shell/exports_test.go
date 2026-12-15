package shell

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestExportBudgets(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "a")
	if err := os.WriteFile(file, []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	w := &packageWriter{w: io.Discard, left: 8}
	if err := pack(w, dir); err == nil {
		t.Fatal("ignored compressed budget")
	}
	if err := os.Truncate(file, maxExpanded+1); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := pack(&b, dir); err == nil || b.Len() != 0 {
		t.Fatal("ignored expanded budget")
	}
}

func TestOwnerExport(t *testing.T) {
	r := newRemote(t)
	const pkg = "/shell/apps/other/package"
	fetch := func() (int, string, http.Header) {
		res, b := r.do("GET", pkg, "", nil)
		return res.StatusCode, b, res.Header
	}
	st, b, h := fetch()
	sum := sha256.Sum256([]byte(b))
	if st != 200 || h.Get("ETag") != "\""+hex.EncodeToString(sum[:])+"\"" {
		t.Fatalf("package: %d", st)
	}
	if res, body := r.do("HEAD", pkg, "", nil); res.StatusCode != 200 || body != "" || res.Header.Get("ETag") != h.Get("ETag") {
		t.Fatal("package HEAD differs from GET")
	}
	if st, again, _ := fetch(); st != 200 || again != b || len(r.s.exports.entries) != 1 {
		t.Fatal("cache miss")
	}
	file := filepath.Join(appDir(r.data, "other"), "index.html")
	if err := os.WriteFile(file, []byte("<p>edit!</p>"), 0600); err != nil {
		t.Fatal(err)
	}
	if st, next, _ := fetch(); st != 200 || next == b {
		t.Fatal("served a stale package")
	}
	if res, _ := r.do("PUT", "/shell/apps/other/lock", `{"locked":true}`, nil); res.StatusCode != 200 {
		t.Fatalf("lock: %d", res.StatusCode)
	}
	before, ok := r.s.verifiedApp("other")
	if !ok {
		t.Fatal("missing app")
	}
	if err := os.WriteFile(file, []byte("<p>other</p>"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := r.s.exportPackage(before, func(io.ReadSeeker, string) { t.Fatal("served bytes different from seal") }); !errors.Is(err, errPackageChanged) {
		t.Fatalf("export: %v", err)
	}
	if st, _, _ := fetch(); st == 200 {
		t.Fatalf("stale locked package: %d", st)
	}
}
