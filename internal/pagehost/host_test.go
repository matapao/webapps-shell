package pagehost

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

func TestFixedPages(t *testing.T) {
	h, err := Handler("p.example.test", "c.example.test")
	if err != nil {
		t.Fatal(err)
	}
	const home = "habcdefghijklmnopqrstuvwxyz.p.example.test"
	const app = "aabcdefghijklmnopqrstuvwxyz.p.example.test"
	get := func(host, method, path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, path, nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != status || w.Header().Get("Set-Cookie") != "" || w.Header().Get("Referrer-Policy") != "no-referrer" || w.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("unexpected %s %s response for %q: %d", method, path, host, w.Code)
		}
		return w
	}
	for _, route := range []string{"/", "/sw-" + WorkerHash() + ".js"} {
		a, b := get(home, "GET", route, 200), get(app, "GET", route, 200)
		if a.Body.Len() == 0 || a.Body.String() != b.Body.String() || strings.Contains(a.Body.String(), home) ||
			get(home, "HEAD", route, 200).Body.Len() != 0 {
			t.Fatal("page bytes varied by host or HEAD returned a body")
		}
		ah, bh := a.Header().Get("Content-Security-Policy"), b.Header().Get("Content-Security-Policy")
		if strings.Contains(ah, "unsafe-eval") || strings.Contains(bh, "unsafe-eval") {
			t.Fatal("allowed evaluation")
		}
		if route == "/" {
			if !strings.Contains(ah, "frame-ancestors 'none'") || !strings.Contains(bh, "frame-ancestors https://*.p.example.test") || !strings.Contains(ah, "script-src 'sha256-") {
				t.Fatal("missing start page protections")
			}
		} else if ah != bh || !strings.Contains(ah, "connect-src https://*.c.example.test") ||
			sum(a.Body.String(), base64.RawURLEncoding) != WorkerHash() || strings.Contains(a.Body.String(), "export async function") {
			t.Fatal("worker policy, classic syntax or digest changed")
		}
	}
	for _, p := range []string{"/a", "/sw.js", workerPath + "?x", "/sw-" + strings.Repeat("a", 43) + ".js", "/sw.js?x", "/?", "/%73w.js", "//sw.js", "/apps/app/index.html", "/a/../sw.js"} {
		get(home, "GET", p, 404)
	}
	for _, name := range []string{"p.example.test", "other.example.test", home + ".", "x." + home, home + ".other.test", "A" + app[1:]} {
		get(name, "GET", "/", 404)
	}
	for _, method := range []string{"POST", "DELETE", "OPTIONS", "PUT"} {
		get(home, method, "/", http.StatusMethodNotAllowed)
	}
	for _, zone := range []string{"p.example.test", "example.test", "x.p.example.test", "*.test", "c.test\n", "127.0.0.1"} {
		if _, err := Handler("p.example.test", zone); err == nil {
			t.Errorf("allowed zone %q", zone)
		}
	}
}

func TestPriorWorkers(t *testing.T) {
	name, current := WorkerFile()
	if "/"+name != workerPath || sum(current, base64.RawURLEncoding) != WorkerHash() {
		t.Fatal("export differs from the worker in pairing links")
	}
	old := current + "\n// prior release"
	file := "sw-" + sum(old, base64.RawURLEncoding) + ".js"
	const pages = "p.example.test"
	const gateway = "c.example.test"
	archive := fstest.MapFS{file: {Data: []byte(old)}}
	h, err := WithArchive(pages, gateway, archive)
	if err != nil {
		t.Fatal(err)
	}
	for path, expected := range map[string]string{"/" + file: old, workerPath: current} {
		req := httptest.NewRequestWithContext(t.Context(), "GET", path, nil)
		req.Host = "habcdefghijklmnopqrstuvwxyz." + pages
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != 200 || rec.Body.String() != expected ||
			!strings.Contains(rec.Header().Get("Content-Security-Policy"), "https://*."+gateway) {
			t.Fatal("release mismatch", path)
		}
	}
	for k, v := range map[string]string{file: current, "unrelated": old, name: "secret"} {
		if _, err := WithArchive(pages, gateway, fstest.MapFS{k: {Data: []byte(v)}}); err == nil {
			t.Fatalf("accepted archive entry %s", k)
		}
	}
}
