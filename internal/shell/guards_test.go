package shell

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// What an app says of its own new connection stays the person's to say:
// which other apps use it, and which of their agents it came from.
func TestAppSetsNoConnectionsSharing(t *testing.T) {
	e := newShell(t)
	installAnother(t, e, `{"id":"other","name":"Other"}`)
	body := `{"app":"demo","id":"x","kind":"http","base_url":"https://x.example","apps":["other"],"from":"claude-code"}`
	if res, b := e.do("POST", "/shell/connections", body, e.as("demo", nil)); res.StatusCode != 200 {
		t.Fatalf("add: %d %s", res.StatusCode, b)
	}
	e.s.registry.mu.Lock()
	c := e.s.registry.conns["demo.x"]
	e.s.registry.mu.Unlock()
	if c == nil || len(c.Apps) != 0 || c.From != "" {
		t.Fatalf("the app set what is the person's: %+v", c)
	}
}

func TestSignInAddressIsHTTPS(t *testing.T) {
	c := &connection{}
	for addr, ok := range map[string]bool{
		"https://id.example/authorize": true,
		"http://127.0.0.1:9/token":     true,
		"http://localhost:9/token":     true,
		"http://id.example/authorize":  false,
		"javascript:alert(1)":          false,
		"data:text/html,x":             false,
		"/authorize":                   false,
	} {
		if _, err := signInAddress(c, addr); (err == nil) != ok {
			t.Errorf("%s: %v", addr, err)
		}
	}
}

// An icon a device's home shows is a picture: whatever its app's server
// says of it, nothing in it runs.
func TestIconIsAPicture(t *testing.T) {
	for name, ok := range map[string]bool{"icon.svg": true, "i/ICON.PNG": true, "index.html": false, ".": false, "x.js": false} {
		if got := iconTypes[lowerExt(name)]; got != ok {
			t.Errorf("%s: %v", name, got)
		}
	}
	w := httptest.NewRecorder()
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
		_, _ = w.Write([]byte("<svg/>"))
	})
	h.ServeHTTP(pictureOnly{noStore{w}}, httptest.NewRequestWithContext(t.Context(), "GET", "/", nil))
	if csp := w.Header().Get("Content-Security-Policy"); csp != "default-src 'none'; style-src 'unsafe-inline'; sandbox" {
		t.Fatalf("policy: %q", csp)
	}
	if w.Header().Get("X-Content-Type-Options") != "nosniff" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("headers: %v", w.Header())
	}
}
