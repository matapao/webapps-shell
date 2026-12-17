package shell

import (
	"net/url"
	"slices"
	"strings"
	"testing"
)

// FuzzRedirectKey: two return addresses a chat's sign-in matches (the same
// key) send the browser to the same place, but for a loopback port; a key is
// never a fragment's, a user's or plain http but to this computer.
func FuzzRedirectKey(f *testing.F) {
	for _, s := range []string{"https://chat.test/cb", "http://127.0.0.1:8080/cb", "http://[::1]:1/cb?x=1", "http://localhost/cb",
		"https://a.test@b.test/", "http://127.0.0.1.evil.test/", "https://chat.test/cb#x", "http://127.0.0.1:0/", "https://chat.test:/cb"} {
		f.Add(s, "http://127.0.0.1:9/cb")
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		ka := redirectKey(a)
		if ka == "" {
			return
		}
		u, err := url.Parse(a)
		if err != nil || u.User != nil || u.Fragment != "" || strings.Contains(a, "#") {
			t.Fatalf("%q has key %q", a, ka)
		}
		loopback := slices.Contains([]string{"127.0.0.1", "::1", "localhost"}, u.Hostname())
		if u.Scheme != "https" && (u.Scheme != "http" || !loopback) || u.Scheme == "https" && ka != a {
			t.Fatalf("%q has key %q", a, ka)
		}
		if redirectKey(b) != ka {
			return
		}
		v, err := url.Parse(b)
		if err != nil || v.Scheme != u.Scheme || v.Hostname() != u.Hostname() || v.EscapedPath() != u.EscapedPath() || v.RawQuery != u.RawQuery {
			t.Fatalf("%q and %q share key %q", a, b, ka)
		}
		if u.Scheme == "https" && v.Port() != u.Port() {
			t.Fatalf("%q and %q share key %q", a, b, ka)
		}
	})
}

// FuzzDocumentID: a client's metadata document's address, its identity, has
// no "." or ".." segment, written out or escaped, that a server would fold
// into another address.
func FuzzDocumentID(f *testing.F) {
	for _, s := range []string{"https://chat.test/client.json", "https://chat.test/a/../b", "https://chat.test/a/%2e%2e/b", "https://chat.test/.",
		"https://u@chat.test/c", "https://chat.test/c?x", "https://chat.test/", "http://chat.test/c"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, id string) {
		if !documentID(id) {
			return
		}
		u, err := url.Parse(id)
		if err != nil || u.Scheme != "https" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Hostname() == "" {
			t.Fatalf("%q is a document's address", id)
		}
		for seg := range strings.SplitSeq(u.Path, "/") {
			if seg == "." || seg == ".." {
				t.Fatalf("%q is a document's address", id)
			}
		}
	})
}

// FuzzServedPath: what an address asks of an app is a path inside it, never
// above it.
func FuzzServedPath(f *testing.F) {
	for _, s := range []string{"/apps/demo/", "/apps/demo/index.html", "/apps/demo/../../x", "/apps/demo/a/./b/", "/apps/demo//x", "/apps/demo/%2e%2e/", "/x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, urlPath string) {
		p := servedPath(urlPath, "demo")
		if p == "" {
			return
		}
		// Its bytes as they came (a name needn't be UTF-8), but no step up,
		// nor a whole path.
		for seg := range strings.SplitSeq(strings.TrimSuffix(p, "/"), "/") {
			if seg == "" || seg == "." || seg == ".." {
				t.Fatalf("%q serves %q", urlPath, p)
			}
		}
	})
}
