package shell

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// Chromium sends Origin: null on a form POST from a no-referrer page.
// Preserve the sign-in origin, never the OAuth parameters, on this page.
func TestOAuthBrowserForm(t *testing.T) {
	r := newRemote(t)
	code := r.openConnect(`{}`)
	_, client := r.register(t)
	_, challenge := pkcePair()
	res, page := r.browse(authURL(client, challenge, nil))
	match := requestID.FindStringSubmatch(page)
	if match == nil || res.Header.Get("Referrer-Policy") != "strict-origin" || strings.Contains(page, `name="referrer"`) {
		t.Fatal("the form needs the sign-in origin without the query")
	}
	f := url.Values{"request": {match[1]}, "action": {"allow"}, "code": {code}}
	req, _ := http.NewRequestWithContext(t.Context(), "POST", issuerURL+authorizePath, strings.NewReader(f.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "null")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	got, err := r.noFollow().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = got.Body.Close()
	if got.StatusCode != http.StatusForbidden {
		t.Fatal("accepted an opaque origin")
	}
}

func TestAppAPIOrigin(t *testing.T) {
	e := newShell(t)
	o := e.s.appOrigin("demo")
	for _, origins := range [][]string{{""}, {o, o}, {o, "https://other.example"}, {strings.Replace(o, "localhost", "localhoſt", 1)}} {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, o+"/shell/apps/demo/state", nil)
		r.RemoteAddr = "127.0.0.1:1"
		r.Header.Set("Authorization", "Bearer "+e.s.appToken("demo"))
		for _, origin := range origins {
			r.Header.Add("Origin", origin)
		}
		w := httptest.NewRecorder()
		e.h.ServeHTTP(w, r)
		if w.Code != 401 && w.Code != 403 {
			t.Errorf("Origin %q got %d", origins, w.Code)
		}
	}
}

func TestMCPOrigins(t *testing.T) {
	r := newRemote(t)
	for _, tc := range []struct {
		u       string
		origins []string
		want    int
	}{
		{resourceURL, nil, 401}, {resourceURL, []string{issuerURL}, 401},
		{resourceURL, []string{"https://other.example"}, 403},
		{resourceURL, []string{strings.Replace(issuerURL, "testhost", "teſthost", 1)}, 403},
		{resourceURL, []string{issuerURL, issuerURL}, 403},
		{resourceURL, []string{""}, 403},
		{issuerURL + assistantPath + "unknown", []string{"null"}, 403},
		{r.base + "/mcp", []string{""}, 403},
		{r.base + "/mcp/turn/unknown", []string{r.base}, 403},
	} {
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, tc.u, strings.NewReader("{}"))
		for _, o := range tc.origins {
			req.Header.Add("Origin", o)
		}
		c := r.device
		if strings.HasPrefix(tc.u, r.base) {
			c = http.DefaultClient
		}
		res, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.want {
			t.Errorf("path %q Origin %q: %d, want %d", req.URL.Path, tc.origins, res.StatusCode, tc.want)
		}
	}
}
