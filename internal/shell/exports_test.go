package shell

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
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

func TestPublicExport(t *testing.T) {
	r := newRemote(t)
	const pkg = packagesAt + "other.webapp"
	for _, path := range []string{pkg, wellKnown} {
		if status, b, _ := r.fetch("HEAD", homeName, path); status != 200 || b != "" {
			t.Fatalf("HEAD %s: %d", path, status)
		}
	}
	if len(r.s.exports.entries) != 0 {
		t.Fatal("HEAD generated a package")
	}
	st, b, h := r.fetch("GET", homeName, pkg)
	sum := sha256.Sum256([]byte(b))
	if st != 200 || h.Get("ETag") != "\""+hex.EncodeToString(sum[:])+"\"" {
		t.Fatalf("package: %d", st)
	}
	if st, again, _ := r.fetch("GET", homeName, pkg); st != 200 || again != b || len(r.s.exports.entries) != 1 {
		t.Fatal("cache miss")
	}
	file := filepath.Join(appDir(r.data, "other"), "index.html")
	if err := os.WriteFile(file, []byte("<p>edit!</p>"), 0600); err != nil {
		t.Fatal(err)
	}
	if st, next, _ := r.fetch("GET", homeName, pkg); st != 200 || next == b {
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
	if st, _, _ := r.fetch("GET", homeName, pkg); st != 404 {
		t.Fatalf("stale locked package: %d", st)
	}
	if st, catalogue, _ := r.fetch("GET", homeName, wellKnown); st != 200 || strings.Contains(catalogue, "other.webapp") {
		t.Fatalf("catalogue: %d %s", st, catalogue)
	}
}
