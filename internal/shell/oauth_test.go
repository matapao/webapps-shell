package shell

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// provider is a stand-in OAuth provider and the API behind it: its sign-in
// page sends the browser straight back with a code, its token address hands
// out tokens, and its API answers with the Authorization it was given.
type provider struct {
	*httptest.Server
	mu        sync.Mutex
	challenge string
	tokens    int
	forms     []url.Values
	auths     []string
	refused   bool
}

func newProvider(t *testing.T) *provider {
	p := &provider{}
	mux := http.NewServeMux()
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		p.mu.Lock()
		p.challenge = q.Get("code_challenge")
		p.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?code=the-code&state="+url.QueryEscape(q.Get("state")), http.StatusFound) //nolint:gosec // the stand-in provider sends the test's browser back where it asked
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		p.mu.Lock()
		defer p.mu.Unlock()
		p.forms = append(p.forms, r.PostForm)
		u, pw, _ := r.BasicAuth()
		p.auths = append(p.auths, u+":"+pw+" "+r.Header.Get("X-Sub"))
		if r.PostForm.Get("grant_type") == "authorization_code" && !pkceOK(r.PostForm.Get("code_verifier"), p.challenge) {
			writeJSON(w, 400, map[string]any{"error": "invalid_grant"})
			return
		}
		p.tokens++
		writeJSON(w, 200, map[string]any{"access_token": fmt.Sprintf("tok-%d", p.tokens), "refresh_token": "ref", "expires_in": 3600})
	})
	mux.HandleFunc("/session", func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		p.mu.Lock()
		p.auths = append(p.auths, r.Method+" "+r.URL.RawQuery+" "+string(b))
		p.mu.Unlock()
		writeJSON(w, 200, map[string]any{"value": map[string]any{"token": "session-tok"}})
	})
	mux.HandleFunc("/api/me", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		refused := p.refused
		p.refused = false
		p.mu.Unlock()
		if refused {
			w.WriteHeader(401)
			return
		}
		writeJSON(w, 200, map[string]any{"auth": r.Header.Get("Authorization")})
	})
	p.Server = httptest.NewServer(mux)
	t.Cleanup(p.Close)
	return p
}

// pkceOK is whether a verifier matches a challenge.
func pkceOK(verifier, challenge string) bool {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:]) == challenge
}

func (e *shellEnv) connect(t *testing.T, auth map[string]any, base string) {
	t.Helper()
	conn := map[string]any{"app": "demo", "id": "acct", "kind": "http", "base_url": base, "enabled": true, "auth": auth,
		"nodes": map[string]any{"me": map[string]any{"description": "Who am I.", "annotations": map[string]any{"readOnlyHint": true},
			"behind": map[string]any{"call": map[string]any{"method": "GET", "path": "/api/me"}}}}}
	b, _ := json.Marshal(conn)
	if res, body := e.do("POST", "/shell/connections", string(b), nil); res.StatusCode != 200 {
		t.Fatalf("add: %d %s", res.StatusCode, body)
	}
}

func (e *shellEnv) callMe(t *testing.T) (string, error) {
	t.Helper()
	n := e.s.g.Node("acct_me")
	r, err := e.s.g.Plan(n, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := r.SendContext(t.Context())
	if err != nil {
		return "", err
	}
	b, _ := json.Marshal(out)
	return string(b), nil
}

func (e *shellEnv) view(t *testing.T) connView {
	t.Helper()
	_, body := e.do("GET", "/shell/connections?app=demo", "", nil)
	var list struct{ Connections []connView }
	_ = json.Unmarshal([]byte(body), &list)
	if len(list.Connections) != 1 {
		t.Fatalf("connections: %s", body)
	}
	return list.Connections[0]
}

// A sign-in in the browser: the provider's page with PKCE and the app's
// client, the person sent back to the shell's listener, the code taken for a
// token there; each call then carries it, one the service refuses gets a new
// one from the refresh token, and a sign-out forgets it. The token is never
// shown.
func TestSignInInTheBrowser(t *testing.T) {
	p := newProvider(t)
	e := newShell(t)
	e.connect(t, map[string]any{"authorizationUrl": p.URL + "/authorize", "tokenUrl": p.URL + "/token", "clientId": "{client_id}",
		"clientSecret": "client_secret", "scopes": []string{"read", "write"}, "authParams": map[string]string{"prompt": "consent"}}, p.URL)
	if _, err := e.callMe(t); err == nil || !strings.Contains(err.Error(), "sign in") {
		t.Fatalf("a call before the sign-in: %v", err)
	}
	if res, body := e.do("POST", "/shell/connections/demo/acct/signin", "", nil); res.StatusCode != 400 || !strings.Contains(body, "values") {
		t.Fatalf("a sign-in before its values: %d %s", res.StatusCode, body)
	}
	e.do("POST", "/shell/connections/demo/acct/inputs", `{"inputs":{"client_id":"app-1","client_secret":"s3cret"}}`, nil)
	res, body := e.do("POST", "/shell/connections/demo/acct/signin", "", nil)
	var started struct{ URL string }
	_ = json.Unmarshal([]byte(body), &started)
	u, _ := url.Parse(started.URL)
	q := u.Query()
	if res.StatusCode != 200 || q.Get("client_id") != "app-1" || q.Get("scope") != "read write" || q.Get("prompt") != "consent" ||
		q.Get("code_challenge_method") != "S256" || !strings.HasPrefix(q.Get("redirect_uri"), "http://127.0.0.1:") {
		t.Fatalf("sign-in page: %d %s", res.StatusCode, started.URL)
	}
	if v := e.view(t); !v.SigningIn || v.SignedIn {
		t.Fatalf("while signing in: %+v", v)
	}
	// A malformed redirect cannot claim or consume the pending sign-in.
	for _, suffix := range []string{"code=first&state=another", "code=first&code=second", "code=first&error=denied", "code=first&other=%zz", "code=", "error="} {
		address := q.Get("redirect_uri") + "?state=" + q.Get("state") + "&" + suffix
		req, err := http.NewRequestWithContext(t.Context(), "GET", address, nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != 400 || !e.view(t).SigningIn {
			t.Fatalf("ambiguous redirect %s consumed the sign-in (%d)", suffix, res.StatusCode)
		}
	}
	// The browser: the provider's page, then back to the shell's listener.
	req, err := http.NewRequestWithContext(t.Context(), "GET", started.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	back, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	page, _ := io.ReadAll(back.Body)
	_ = back.Body.Close()
	if !strings.Contains(string(page), "Signed in") {
		t.Fatalf("back at the shell: %d %s", back.StatusCode, page)
	}
	v := e.view(t)
	if !v.SignedIn || v.SigningIn || v.Grant != "code" {
		t.Fatalf("signed in: %+v", v)
	}
	if strings.Contains(fmt.Sprint(e.view(t)), "tok-1") {
		t.Fatal("the token is shown")
	}
	if p.forms[0].Get("client_secret") != "s3cret" || p.forms[0].Get("code") != "the-code" {
		t.Fatalf("token request: %v", p.forms[0])
	}
	if out, err := e.callMe(t); err != nil || !strings.Contains(out, "Bearer tok-1") {
		t.Fatalf("call: %v %s", err, out)
	}
	p.mu.Lock()
	p.refused = true
	p.mu.Unlock()
	_, _ = e.callMe(t)
	if out, err := e.callMe(t); err != nil || !strings.Contains(out, "Bearer tok-2") || p.forms[1].Get("grant_type") != "refresh_token" {
		t.Fatalf("after a refusal: %v %s %v", err, out, p.forms)
	}
	e.do("POST", "/shell/connections/demo/acct/signout", "", nil)
	if v := e.view(t); v.SignedIn {
		t.Fatal("still signed in")
	}
}

// Client credentials, the client proving itself with HTTP Basic and the
// recipe's own headers; and a login, the person's values sent, the token
// taken from the answer and carried as Basic with its user.
func TestSignInWithoutTheBrowser(t *testing.T) {
	p := newProvider(t)
	e := newShell(t)
	e.connect(t, map[string]any{"grant": "client", "tokenUrl": p.URL + "/token", "clientId": "{app_key}", "clientSecret": "client_key",
		"tokenAuth": "basic", "tokenHeaders": map[string]string{"X-Sub": "{sub}"}}, p.URL)
	e.do("POST", "/shell/connections/demo/acct/inputs", `{"inputs":{"app_key":"A","client_key":"K","sub":"S"}}`, nil)
	if out, err := e.callMe(t); err != nil || !strings.Contains(out, "Bearer tok-1") || p.auths[0] != "A:K S" ||
		p.forms[0].Get("grant_type") != "client_credentials" {
		t.Fatalf("client grant: %v %s %v", err, out, p.auths)
	}

	e2 := newShell(t)
	e2.connect(t, map[string]any{"grant": "login", "tokenUrl": p.URL + "/session", "tokenBody": map[string]string{"consumerToken": "{consumer}"},
		"tokenUntil": "expirationDate", "tokenField": "value.token", "tokenTtl": 86400, "basicUser": "0"}, p.URL)
	e2.do("POST", "/shell/connections/demo/acct/inputs", `{"inputs":{"consumer":"C"}}`, nil)
	out, err := e2.callMe(t)
	want := "Basic MDpzZXNzaW9uLXRvaw==" // 0:session-tok
	if err != nil || !strings.Contains(out, want) {
		t.Fatalf("login grant: %v %s", err, out)
	}
	last := p.auths[len(p.auths)-1]
	if !strings.HasPrefix(last, "PUT  {") || !strings.Contains(last, `"consumerToken":"C"`) || !strings.Contains(last, `"expirationDate":`) {
		t.Fatalf("login sent: %s", last)
	}
}

func TestBrowserSignInUsesOnlyPublicFields(t *testing.T) {
	p := newProvider(t)
	e := newShell(t)
	const private = "private-canary-917"
	for name, patch := range map[string]map[string]any{
		"authorization URL":  {"authorizationUrl": p.URL + "/authorize/{key}"},
		"parameter value":    {"authParams": map[string]string{"hint": "prefix-{key}"}},
		"parameter name":     {"authParams": map[string]string{"{key}": "fixed"}},
		"reserved query":     {"authorizationUrl": p.URL + "/authorize?state=other"},
		"reserved parameter": {"authParams": map[string]string{"code_challenge": "fixed"}},
		"private ID":         {"clientId": "{key}"},
		"mixed ID":           {"clientId": "app-{client_id}"},
		"secret alias":       {"clientId": "{client_id}", "clientSecret": "client_id"},
		"token alias":        {"clientId": "{app_key}", "refreshToken": "app_key"},
	} {
		t.Run(name, func(t *testing.T) {
			auth := map[string]any{"authorizationUrl": p.URL + "/authorize", "tokenUrl": p.URL + "/token", "clientId": "public", "clientSecret": "key"}
			maps.Copy(auth, patch)
			e.connect(t, auth, p.URL)
			raw := `{"inputs":{"client_id":"` + private + `","app_key":"` + private + `","key":"` + private + `"}}`
			if res, _ := e.do("POST", "/shell/connections/demo/acct/inputs", raw, nil); res.StatusCode != 200 {
				t.Fatalf("setting inputs: %d", res.StatusCode)
			}
			res, body := e.do("POST", "/shell/connections/demo/acct/signin", "", nil)
			if res.StatusCode != 400 || strings.Contains(body, private) || e.view(t).SigningIn {
				t.Fatalf("accepted a non-public field or echoed an input (%d)", res.StatusCode)
			}
		})
	}
	for _, id := range []string{"public", "{app_key}", "{client_id}"} {
		if err := browserFields(&authSpec{AuthorizationURL: p.URL + "/authorize", ClientID: id, ClientSecret: "secret", AuthParams: map[string]string{"prompt": "consent"}}); err != nil {
			t.Errorf("public id %s: %v", id, err)
		}
	}
}

func TestSignInShutdown(t *testing.T) {
	e, p := newShell(t), newProvider(t)
	e.connect(t, map[string]any{"authorizationUrl": p.URL + "/authorize", "tokenUrl": p.URL + "/token", "clientId": "public"}, p.URL)
	r := e.s.registry
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.ctx = ctx
	defer r.closeSignIns()
	page, err := r.SignIn(t.Context(), "demo", "acct")
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, page, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusConflict || e.view(t).SignedIn {
		t.Error("a late callback saved a credential after shutdown")
	}
	r.closeSignIns()
	if e.view(t).SigningIn {
		t.Error("the callback listener survived shutdown")
	}
	if _, err := r.SignIn(t.Context(), "demo", "acct"); err == nil {
		t.Error("a sign-in started after shutdown")
	}
}

func TestSignOutCancelsRefresh(t *testing.T) {
	e := newShell(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(func() { close(started) })
		<-release
		writeJSON(w, 200, map[string]string{"access_token": "late-token"})
	}))
	defer server.Close()
	resume := sync.OnceFunc(func() { close(release) })
	defer resume()
	e.connect(t, map[string]any{"authorizationUrl": server.URL + "/auth", "tokenUrl": server.URL + "/token", "clientId": "public"}, server.URL)
	r := e.s.registry
	const key = "demo.acct"
	r.mu.Lock()
	c := r.conns[key]
	c.Token = &token{Access: "expired", Refresh: "test-refresh", Expiry: time.Unix(1, 0)}
	generation := c.Generation
	r.mu.Unlock()
	done := make(chan error, 1)
	go func() {
		_, _, err := r.authHeaders(t.Context(), key, generation)
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("the provider never received a refresh")
	}
	if _, err := r.Change("demo", "acct", "signout", nil, nil); err != nil {
		t.Fatal(err)
	}
	resume()
	if err := <-done; !errors.Is(err, errChanged) {
		t.Fatalf("stale refresh accepted: %v", err)
	}
	if e.view(t).SignedIn {
		t.Fatal("signed in again after sign-out")
	}
}

func TestRefreshIncludesConfiguredAudience(t *testing.T) {
	e := newShell(t)
	p := newProvider(t)
	e.connect(t, map[string]any{"grant": "refresh", "tokenUrl": p.URL + "/token", "clientId": "app", "refreshToken": "refresh", "tokenParams": map[string]string{"audience": "books"}}, p.URL)
	if _, err := e.s.registry.Change("demo", "acct", "inputs", map[string]string{"refresh": "sample"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := e.callMe(t); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.forms) != 1 || p.forms[0].Get("audience") != "books" {
		t.Error("refresh omitted configured parameters")
	}
}

func TestTokenRequestsUseSeparateConnections(t *testing.T) {
	var connections atomic.Int32
	revoked := make(chan struct{})
	provider := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/revoke" {
			close(revoked)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, 200, map[string]string{"access_token": "access", "refresh_token": "refresh"})
	}))
	provider.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			connections.Add(1)
		}
	}
	provider.StartTLS()
	old := authTransport
	authTransport = provider.Client().Transport
	defer func() { authTransport = old }()
	defer provider.Close()

	r := new(registry)
	login := &connection{App: "a", ID: "acct", Auth: &authSpec{Grant: "login", TokenURL: provider.URL, TokenField: "access_token"}}
	if _, err := r.fetchToken(t.Context(), login, nil); err != nil {
		t.Fatal(err)
	}
	client := &connection{App: "b", ID: "acct", Auth: &authSpec{Grant: "client", TokenURL: provider.URL, ClientID: "app"}}
	tok, err := r.fetchToken(t.Context(), client, nil)
	if err != nil {
		t.Fatal(err)
	}
	refresh := &connection{App: "b", ID: "other", Auth: &authSpec{TokenURL: provider.URL,
		TokenParams: map[string]string{"audience": "books"}}}
	if _, err := r.fetchToken(t.Context(), refresh, &token{Refresh: "other"}); err != nil {
		t.Fatal(err)
	}
	client.Token = tok
	client.Auth.RevocationURL = provider.URL + "/revoke"
	r.revoke(client)
	select {
	case <-revoked:
	case <-time.After(5 * time.Second):
		t.Fatal("missing revocation")
	}
	if n := connections.Load(); n != 4 {
		t.Fatalf("login, client credentials, refresh and revocation used %d TLS connections", n)
	}
}

func TestLateUnauthorizedResponse(t *testing.T) {
	e := newShell(t)
	p := newProvider(t)
	started, release := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(release) })
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		switch calls.Add(1) {
		case 1:
			close(started)
			<-release
			w.WriteHeader(401)
		case 2:
			w.WriteHeader(401)
		default:
			writeJSON(w, 200, map[string]bool{"ok": true})
		}
	}))
	defer srv.Close()
	defer finish()
	e.connect(t, map[string]any{"grant": "client", "tokenUrl": p.URL + "/token", "clientId": "app"}, srv.URL)
	plan, err := e.s.g.Plan(e.s.g.Node("acct_me"), nil)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _, _ = plan.SendContext(t.Context()) }()
	select {
	case <-started:
	case <-done:
		t.Fatal("initial request failed")
	case <-time.After(5 * time.Second):
		t.Fatal("initial request timed out")
	}
	if _, err = e.callMe(t); err == nil {
		t.Fatal("expected rejection")
	}
	if _, err = e.callMe(t); err != nil {
		t.Fatal(err)
	}
	finish()
	<-done
	if _, err = e.callMe(t); err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.tokens != 2 {
		t.Errorf("%d token issues for one rejected credential", p.tokens)
	}
}
