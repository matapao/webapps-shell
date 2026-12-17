package graph

import (
	"encoding/json"
	"net/url"
	"strings"
	"testing"
)

// FuzzServiceAddress: whatever an agent passes as a call's arguments, the
// request goes to the service's own origin and the call's own path, its
// argument one segment of it.
func FuzzServiceAddress(f *testing.F) {
	for _, s := range []string{"12", "..", ".", "/x", "//other.test", "@other.test", "%2e%2e", "?a=b#c", "a/../../b", "https://other.test/", "\\..\\"} {
		f.Add(s, s)
	}
	const base = "https://example.test/tenants/123"
	h := &httpConn{base: base}
	call := json.RawMessage(`{"method":"GET","path":"/items/{id}/notes","query":["q"]}`)
	f.Fuzz(func(t *testing.T, id, q string) {
		p, err := h.Plan(call, map[string]any{"id": id, "q": q})
		if err != nil {
			return
		}
		address, _ := p.Payload["url"].(string)
		if !sameOrigin(base, address) {
			t.Fatalf("%q, %q planned %s", id, q, address)
		}
		u, err := url.Parse(address)
		if err != nil {
			t.Fatalf("%q planned %q: %v", id, address, err)
		}
		segment, ok := strings.CutPrefix(u.EscapedPath(), "/tenants/123/items/")
		segment, ok2 := strings.CutSuffix(segment, "/notes")
		if !ok || !ok2 || segment == "" || segment == "." || segment == ".." || strings.Contains(segment, "/") || u.Fragment != "" {
			t.Fatalf("%q planned %s", id, address)
		}
	})
}
