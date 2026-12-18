package shell

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

const chatCallback = "https://chat.example.test/callback"

var (
	resourceURL = "https://" + aiName + "/mcp"
	issuerURL   = "https://" + aiName
	requestID   = regexp.MustCompile(`name="request" value="([0-9a-f]+)"`)
)

// noFollow is the device's client, which stops at a redirect: the chat's
// address isn't one this test reaches.
func (r *remoteEnv) noFollow() *http.Client {
	c := *r.device
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &c
}

// openConnect opens a connection in WebApps, as the person does: the
// connector's address and the code to sign a chat in with.
func (r *remoteEnv) openConnect(body string) (code string) {
	r.t.Helper()
	res, b := r.do("POST", "/shell/remote/assistants/connect", body, nil)
	var got struct{ URL, Code string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil || got.URL != resourceURL || len(got.Code) != 7 {
		r.t.Fatalf("a connection: %d %s", res.StatusCode, b)
	}
	return got.Code
}

// browsed is what the browser got: its status and headers, its body read.
type browsed struct {
	StatusCode int
	Header     http.Header
}

// browse is the browser at u, stopping at a redirect.
func (r *remoteEnv) browse(u string) (*browsed, string) {
	r.t.Helper()
	return r.browseIn(r.t.Context(), u)
}

func (r *remoteEnv) browseIn(ctx context.Context, u string) (*browsed, string) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	res, err := r.noFollow().Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return &browsed{res.StatusCode, res.Header}, string(b)
}

// signIn is the person in the browser: the chat's sign-in page, the code
// typed, and the address it sends the browser back to.
func (r *remoteEnv) signIn(authURL, code string) (*browsed, string) {
	r.t.Helper()
	return r.signInIn(r.t.Context(), authURL, code)
}

func (r *remoteEnv) signInIn(ctx context.Context, authURL, code string) (*browsed, string) {
	r.t.Helper()
	res, b := r.browseIn(ctx, authURL)
	m := requestID.FindStringSubmatch(b)
	if res.StatusCode != 200 || m == nil {
		return res, b
	}
	return r.answerIn(ctx, m[1], code, true)
}

// answer is the page's form sent, allowing the chat, with the code given:
// from the page itself, or (fromPage false) from another site.
func (r *remoteEnv) answer(request, code string, fromPage bool) (*browsed, string) {
	r.t.Helper()
	return r.answerIn(r.t.Context(), request, code, fromPage)
}

func (r *remoteEnv) answerIn(ctx context.Context, request, code string, fromPage bool) (*browsed, string) {
	r.t.Helper()
	form := url.Values{"request": {request}, "code": {code}, "action": {"allow"}}
	req, _ := http.NewRequestWithContext(ctx, "POST", issuerURL+authorizePath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if fromPage {
		req.Header.Set("Origin", issuerURL)
	}
	res, err := r.noFollow().Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	return &browsed{res.StatusCode, res.Header}, string(b)
}

// fetcher is the browser for the MCP SDK's own OAuth client.
func (r *remoteEnv) fetcher(code string) auth.AuthorizationCodeFetcher {
	return func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		res, page := r.signInIn(ctx, args.URL, code)
		loc, err := url.Parse(res.Header.Get("Location"))
		if res.StatusCode != http.StatusSeeOther || err != nil || loc.Query().Get("code") == "" {
			return nil, fmt.Errorf("not signed in: %d %s", res.StatusCode, page)
		}
		q := loc.Query()
		return &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
	}
}

// sdkChat is a chat as the MCP Go SDK's client connects: by the address
// alone, discovering everything else, signing in on the page.
func (r *remoteEnv) sdkChat(cfg *auth.AuthorizationCodeHandlerConfig) *mcp.ClientSession {
	r.t.Helper()
	cfg.RedirectURL, cfg.Client = chatCallback, r.device
	h, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	c := mcp.NewClient(&mcp.Implementation{Name: "a-chat", Version: "1"}, nil)
	cs, err := c.Connect(r.t.Context(), &mcp.StreamableClientTransport{Endpoint: resourceURL, HTTPClient: r.device, OAuthHandler: h, MaxRetries: -1}, nil)
	if err != nil {
		r.t.Fatalf("connect: %v", err)
	}
	r.t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// The MCP server says where to sign in (RFC 9728 5.1), and the server there
// says what it does (RFC 8414), as the MCP specification asks.
func TestOAuthDiscovery(t *testing.T) {
	r := newRemote(t)
	req, _ := http.NewRequestWithContext(t.Context(), "POST", resourceURL, strings.NewReader(`{}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := r.device.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	want := `Bearer resource_metadata="` + issuerURL + `/.well-known/oauth-protected-resource/mcp", scope="apps"`
	if res.StatusCode != 401 || res.Header.Get("WWW-Authenticate") != want {
		t.Fatalf("no token: %d %q", res.StatusCode, res.Header.Get("WWW-Authenticate"))
	}
	for _, p := range []string{prmPath + "/mcp", prmPath} {
		var prm oauthex.ProtectedResourceMetadata
		if st, b, _ := r.fetch("GET", aiName, p); st != 200 || json.Unmarshal([]byte(b), &prm) != nil ||
			prm.Resource != resourceURL || len(prm.AuthorizationServers) != 1 || prm.AuthorizationServers[0] != issuerURL {
			t.Fatalf("%s: %d %s", p, st, b)
		}
	}
	var asm map[string]any
	if st, b, _ := r.fetch("GET", aiName, asMetaPath); st != 200 || json.Unmarshal([]byte(b), &asm) != nil {
		t.Fatalf("metadata: %d %s", st, b)
	}
	for k, v := range map[string]any{"issuer": issuerURL, "authorization_endpoint": issuerURL + authorizePath,
		"token_endpoint": issuerURL + tokenPath, "client_id_metadata_document_supported": true,
		"authorization_response_iss_parameter_supported": true} {
		if asm[k] != v {
			t.Errorf("%s: %v", k, asm[k])
		}
	}
	for k, v := range map[string]string{"code_challenge_methods_supported": "S256", "token_endpoint_auth_methods_supported": "none",
		"grant_types_supported": "authorization_code refresh_token"} {
		got, _ := asm[k].([]any)
		var s []string
		for _, x := range got {
			v, _ := x.(string)
			s = append(s, v)
		}
		if strings.Join(s, " ") != v {
			t.Errorf("%s: %v", k, got)
		}
	}
}

// The MCP SDK's own client, registering (RFC 7591), signs in on the page with
// the code of a connection open in WebApps, and makes an app with the
// permission given there; a second chat can't use the same connection.
func TestOAuthSignInRegistered(t *testing.T) {
	r := newRemote(t)
	if res, b := r.do("POST", "/shell/remote/assistants/connect", `{}`, nil); res.StatusCode != 200 {
		t.Fatalf("connect: %d %s", res.StatusCode, b)
	}
	code := r.openConnect(`{"label":"Claude","create":true}`)
	dcr := &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
		ClientName: "A chat", RedirectURIs: []string{chatCallback}, GrantTypes: []string{"authorization_code", "refresh_token"}}}
	cs := r.sdkChat(&auth.AuthorizationCodeHandlerConfig{DynamicClientRegistrationConfig: dcr, AuthorizationCodeFetcher: r.fetcher(code), RequestRefreshToken: true})
	if text, bad := call(t, cs, "deploy_app", map[string]any{"name": "Signed in", "files": []any{
		map[string]any{"path": "index.html", "text": "<h1>made by a chat signed in</h1>"}}}); bad || !strings.Contains(text, "Deployed") {
		t.Fatalf("deploy: %v %s", bad, text)
	}
	r.s.remote.mu.Lock()
	var chats []Assistant
	for _, a := range r.s.remote.assistants {
		chats = append(chats, *a)
	}
	conn := r.s.remote.connectViewLocked()
	r.s.remote.mu.Unlock()
	if len(chats) != 1 || chats[0].ClientID == "" || chats[0].Hash != "" || chats[0].Label != "Claude" || !chats[0].Approved || !chats[0].Create {
		t.Fatalf("the chat: %+v", chats)
	}
	if conn["signed"] != true || conn["code"] != nil {
		t.Fatalf("the connection after: %v", conn)
	}
	// The connection is used: another chat can't sign in with it.
	_, codeAgain := code, code
	cfg := &auth.AuthorizationCodeHandlerConfig{DynamicClientRegistrationConfig: dcr, AuthorizationCodeFetcher: r.fetcher(codeAgain)}
	cfg.RedirectURL, cfg.Client = chatCallback, r.device
	h, _ := auth.NewAuthorizationCodeHandler(cfg)
	c := mcp.NewClient(&mcp.Implementation{Name: "another", Version: "1"}, nil)
	if _, err := c.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: resourceURL, HTTPClient: r.device, OAuthHandler: h, MaxRetries: -1}, nil); err == nil {
		t.Fatal("a second chat signed in with a used connection")
	}
	// Saved, and read again.
	if again, err := openRemote(r.s); err != nil || len(again.assistants) != 1 || len(again.clients) != 1 {
		t.Fatalf("read again: %v", err)
	}
}

// A chat named by its Client ID Metadata Document: fetched over https, and
// signed in like a registered one. The SDK's client uses it before
// registering, as the specification prefers.
func TestOAuthSignInMetadataDocument(t *testing.T) {
	r := newRemote(t)
	const docURL = "https://chat.example.test/oauth/client.json"
	served := 0
	r.s.remote.mu.Lock()
	r.s.remote.oauth.fetch = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		served++
		if req.URL.String() != docURL {
			return nil, errors.New("not the document")
		}
		doc := `{"client_id":"` + docURL + `","client_name":"A chat by its document","redirect_uris":["` + chatCallback + `"],"token_endpoint_auth_method":"none"}`
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(doc))}, nil
	})}
	r.s.remote.mu.Unlock()
	code := r.openConnect(`{}`)
	cs := r.sdkChat(&auth.AuthorizationCodeHandlerConfig{ClientIDMetadataDocumentConfig: &auth.ClientIDMetadataDocumentConfig{URL: docURL},
		AuthorizationCodeFetcher: r.fetcher(code)})
	if text, bad := call(t, cs, "list_apps", nil); bad {
		t.Fatalf("list_apps: %s", text)
	}
	r.s.remote.mu.Lock()
	defer r.s.remote.mu.Unlock()
	if served != 1 || len(r.s.remote.clients) != 0 || len(r.s.remote.assistants) != 1 {
		t.Fatalf("fetched %d, registered %d, chats %d", served, len(r.s.remote.clients), len(r.s.remote.assistants))
	}
	for _, a := range r.s.remote.assistants {
		if a.ClientID != docURL || a.Label != "A chat by its document" {
			t.Fatalf("the chat: %+v", a)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// register is a chat registering as RFC 7591 says.
func (r *remoteEnv) register(t *testing.T, redirects ...string) (int, string) {
	t.Helper()
	if len(redirects) == 0 {
		redirects = []string{chatCallback}
	}
	addresses, _ := json.Marshal(redirects)
	req, _ := http.NewRequestWithContext(t.Context(), "POST", issuerURL+registerPath,
		strings.NewReader(`{"client_name":"Raw","redirect_uris":`+string(addresses)+`,"grant_types":["authorization_code","refresh_token"],"token_endpoint_auth_method":"client_secret_basic"}`))
	req.Header.Set("Content-Type", "application/json")
	res, err := r.device.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(res.Body)
	_ = res.Body.Close()
	var got struct {
		ClientID   string `json:"client_id"`
		AuthMethod string `json:"token_endpoint_auth_method"`
	}
	_ = json.Unmarshal(b, &got)
	if res.StatusCode == 201 && got.AuthMethod != "none" {
		t.Fatalf("registered as %q", got.AuthMethod)
	}
	return res.StatusCode, got.ClientID
}

func pkcePair() (verifier, challenge string) {
	verifier = randID() + randID()
	sum := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(sum[:])
}

func authURL(client, challenge string, extra url.Values) string {
	q := url.Values{"response_type": {"code"}, "client_id": {client}, "redirect_uri": {chatCallback}, "state": {"s1"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"}, "resource": {resourceURL}, "scope": {"apps"}}
	for k, v := range extra {
		if v == nil {
			q.Del(k)
		} else {
			q[k] = v
		}
	}
	return issuerURL + authorizePath + "?" + q.Encode()
}

func (r *remoteEnv) tokenReq(t *testing.T, form url.Values, header http.Header) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", issuerURL+tokenPath, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	maps.Copy(req.Header, header)
	res, err := r.device.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	var got map[string]any
	_ = json.NewDecoder(res.Body).Decode(&got)
	if res.Header.Get("Cache-Control") != "no-store" {
		t.Errorf("token answer cached: %q", res.Header.Get("Cache-Control"))
	}
	return res.StatusCode, got
}

func (r *remoteEnv) mcpStatus(t *testing.T, token, query string) int {
	t.Helper()
	return mcpStatusAt(t, r.device, resourceURL+query, token)
}

func mcpStatusAt(t *testing.T, client *http.Client, endpoint, token string) int {
	t.Helper()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", endpoint, strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-11-25","capabilities":{},"clientInfo":{"name":"t","version":"1"}}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	res, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// Only authorization may vary a loopback port. The page, redirect and
// token exchange all use the exact address the client chose there.
func TestOAuthLoopbackPort(t *testing.T) {
	r := newRemote(t)
	const suffix = "/cb%2fhere?x=a+b&y=%2B"
	for _, host := range []string{"127.0.0.1", "[::1]", "localhost"} {
		for _, port := range []string{"", ":4000"} {
			code := r.openConnect(`{}`)
			base := "http://" + host
			st, client := r.register(t, base+port+suffix)
			if st != 201 {
				t.Fatalf("register %s%s returned %d", base, port, st)
			}
			verifier, challenge := pkcePair()
			for _, selected := range []string{"", ":45231"} {
				origin := base + selected
				uri := origin + suffix
				res, page := r.browse(authURL(client, challenge, url.Values{"redirect_uri": {uri}}))
				m := requestID.FindStringSubmatch(page)
				if res.StatusCode != 200 || m == nil || !strings.Contains(res.Header.Get("Content-Security-Policy"), "form-action 'self' "+origin+";") {
					t.Errorf("registered %s%s, no sign-in for %s with its own origin (HTTP %d)", base, port, uri, res.StatusCode)
					continue
				}
				if selected == "" {
					continue
				}
				res, _ = r.answer(m[1], code, true)
				location := res.Header.Get("Location")
				loc, err := url.Parse(location)
				if res.StatusCode != 303 || !strings.HasPrefix(location, uri+"&") || err != nil || loc.Query().Get("code") == "" {
					t.Fatalf("redirect lost the selected port or original query for %s", uri)
				}
				form := url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")},
					"client_id": {client}, "code_verifier": {verifier}, "redirect_uri": {base + port + suffix}}
				if st, got := r.tokenReq(t, form, nil); st != 400 || got["error"] != "invalid_grant" {
					t.Fatal("exchanged the code at the registered address instead of the selected one")
				}
				form.Set("redirect_uri", uri)
				if st, got := r.tokenReq(t, form, nil); st != 200 || got["access_token"] == nil {
					t.Fatalf("exchange at the selected address returned %d", st)
				}
			}
		}
	}
}

func TestOAuthLoopbackMismatch(t *testing.T) {
	r := newRemote(t)
	r.openConnect(`{}`)
	const local = "http://127.0.0.1"
	st, client := r.register(t, local+"/cb", local+"/query?", local+"/%2f?x=%2B", "https://127.0.0.1:4000/cb")
	if st != 201 {
		t.Fatalf("register returned %d", st)
	}
	_, challenge := pkcePair()
	for _, uri := range []string{
		local + ":4001/other", local + ":4001/%63b", local + ":4001/cb?x=1", local + ":4001/cb?",
		local + ":4001/query", local + ":4001/%2F?x=%2B", local + ":4001/%2f?x=%2b",
		"HTTP://127.0.0.1:4001/cb", "https://127.0.0.1:4001/cb", "http://localhost:4001/cb",
		"http://[::1]:4001/cb", "http://127.0.0.2:4001/cb", "http://localhost./cb",
		"http://127.0.0.1@evil.example/cb", "http://u@127.0.0.1:4001/cb", local + ":4001/cb#",
		local + ":/cb", local + ":0/cb", local + ":65536/cb", local + ":bad/cb",
	} {
		res, _ := r.browse(authURL(client, challenge, url.Values{"redirect_uri": {uri}}))
		if res.StatusCode != 400 || res.Header.Get("Location") != "" {
			t.Errorf("mismatched %q should fail here without redirect (HTTP %d)", uri, res.StatusCode)
		}
	}
	for _, uri := range []string{local + ":/cb", local + ":0/cb", local + ":65536/cb", "http://[localhost]/cb", "http://[127.0.0.1]/cb"} {
		if st, _ := r.register(t, uri); st != 400 {
			t.Errorf("registered invalid %q", uri)
		}
	}
}

// Every rule, by plain HTTP as any client sends it.
func TestOAuthRules(t *testing.T) {
	r := newRemote(t)
	// Registering needs a connection open in WebApps.
	if st, _ := r.register(t); st != 403 {
		t.Fatalf("registered with no connection open: %d", st)
	}
	code := r.openConnect(`{"manage":[],"create":false}`)
	st, client := r.register(t)
	if st != 201 || client == "" {
		t.Fatalf("register: %d", st)
	}
	verifier, challenge := pkcePair()

	// A request with an unknown client, or a return address it didn't
	// register, is shown on the page, never followed (no open redirect).
	for _, u := range []string{authURL("nobody", challenge, nil), authURL(client, challenge, url.Values{"redirect_uri": {"https://evil.example/cb"}})} {
		res, _ := r.browse(u)
		if res.StatusCode != 400 || res.Header.Get("Location") != "" {
			t.Fatalf("%s: %d %q", u, res.StatusCode, res.Header.Get("Location"))
		}
	}
	// Other faults go back to the chat, with state and iss (RFC 9207).
	for _, c := range []struct {
		name  string
		extra url.Values
	}{
		{"invalid_request", url.Values{"code_challenge_method": {"plain"}}},
		{"invalid_request", url.Values{"code_challenge": nil}},
		{"invalid_target", url.Values{"resource": {"https://elsewhere.example/mcp"}}},
		{"invalid_scope", url.Values{"scope": {"apps admin"}}},
		{"unsupported_response_type", url.Values{"response_type": {"token"}}},
	} {
		name := c.name
		res, _ := r.browse(authURL(client, challenge, c.extra))
		loc, _ := url.Parse(res.Header.Get("Location"))
		if res.StatusCode != 303 || loc.Query().Get("error") != name || loc.Query().Get("state") != "s1" || loc.Query().Get("iss") != issuerURL {
			t.Fatalf("%s: %d %q", name, res.StatusCode, res.Header.Get("Location"))
		}
	}
	// The page: no script, posting only to itself and the chat, never framed.
	res, page := r.browse(authURL(client, challenge, nil))
	csp := res.Header.Get("Content-Security-Policy")
	if !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") ||
		!strings.Contains(csp, "form-action 'self' https://chat.example.test") || strings.Contains(page, "<script") ||
		res.Header.Get("X-Frame-Options") != "DENY" || res.Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("the page's headers: %q", csp)
	}
	request := requestID.FindStringSubmatch(page)[1]
	// An answer that didn't come from the page (cross-site) does nothing.
	if res, _ := r.answer(request, code, false); res.StatusCode != 403 {
		t.Fatalf("a cross-site answer: %d", res.StatusCode)
	}
	// Wrong codes: refused, and the fifth closes the connection.
	wrong := "000 000"
	if wrong == code {
		wrong = "111 111"
	}
	for i := 1; i <= connectTries; i++ {
		res, body := r.answer(request, wrong, true)
		if res.StatusCode != 403 || res.Header.Get("Location") != "" {
			t.Fatalf("wrong code %d: %d", i, res.StatusCode)
		}
		if i == connectTries && !strings.Contains(body, "closed") {
			t.Fatalf("not closed after %d wrong codes", i)
		}
	}
	if res, body := r.answer(request, code, true); res.StatusCode != 403 || !strings.Contains(body, "No connection is open") {
		t.Fatalf("the right code after the connection closed: %d", res.StatusCode)
	}
	// A new connection; the same request, its code.
	code = r.openConnect(`{}`)
	res, _ = r.answer(request, code, true)
	loc, _ := url.Parse(res.Header.Get("Location"))
	authCode := loc.Query().Get("code")
	if res.StatusCode != 303 || authCode == "" || loc.Query().Get("iss") != issuerURL || loc.Query().Get("state") != "s1" ||
		!strings.HasPrefix(loc.String(), chatCallback+"?") {
		t.Fatalf("signed in: %d %q", res.StatusCode, res.Header.Get("Location"))
	}

	// The token endpoint: a form, public clients, PKCE, the code once.
	base := url.Values{"grant_type": {"authorization_code"}, "code": {authCode}, "redirect_uri": {chatCallback},
		"client_id": {client}, "code_verifier": {verifier}, "resource": {resourceURL}}
	with := func(k, v string) url.Values {
		f := url.Values{}
		maps.Copy(f, base)
		f.Set(k, v)
		return f
	}
	if st, got := r.tokenReq(t, base, http.Header{"Authorization": {"Basic eDp5"}}); st != 401 || got["error"] != "invalid_client" {
		t.Fatalf("with a secret: %d %v", st, got)
	}
	for _, key := range []string{"client_secret", "client_assertion", "client_assertion_type"} {
		if st, got := r.tokenReq(t, with(key, "unsupported"), nil); st != 401 || got["error"] != "invalid_client" {
			t.Fatalf("accepted unsupported authentication via %s: %d", key, st)
		}
	}
	for k, v := range map[string]string{"code_verifier": strings.Repeat("a", 43), "client_id": "another", "redirect_uri": "https://chat.example.test/other",
		"resource": "https://elsewhere.example/mcp", "grant_type": "password"} {
		if st, got := r.tokenReq(t, with(k, v), nil); st/100 != 4 || got["error"] == nil {
			t.Fatalf("wrong %s: %d %v", k, st, got)
		}
	}
	req, _ := http.NewRequestWithContext(t.Context(), "POST", issuerURL+tokenPath, bytes.NewReader([]byte(`{"grant_type":"authorization_code"}`)))
	req.Header.Set("Content-Type", "application/json")
	asJSON, err := r.device.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = asJSON.Body.Close()
	if asJSON.StatusCode != 400 {
		t.Fatalf("JSON to the token endpoint: %d", asJSON.StatusCode)
	}
	st, got := r.tokenReq(t, base, nil)
	access, _ := got["access_token"].(string)
	refresh, _ := got["refresh_token"].(string)
	if st != 200 || access == "" || refresh == "" || got["token_type"] != "Bearer" || got["expires_in"] != float64(3600) {
		t.Fatalf("tokens: %d %v", st, got)
	}
	if s := r.mcpStatus(t, access, ""); s != 200 {
		t.Fatalf("MCP with the token: %d", s)
	}
	if s := r.mcpStatus(t, "", "?access_token="+access); s != 401 {
		t.Fatalf("a token in the address: %d, want 401", s)
	}

	// Refresh: a new pair each time; the old refresh token, shown again,
	// ends the sign-in (RFC 9700 4.14.2).
	refreshForm := func(tok string) url.Values {
		return url.Values{"grant_type": {"refresh_token"}, "refresh_token": {tok}, "client_id": {client}, "resource": {resourceURL}}
	}
	st, got = r.tokenReq(t, refreshForm(refresh), nil)
	refresh2, _ := got["refresh_token"].(string)
	access2, _ := got["access_token"].(string)
	if st != 200 || refresh2 == "" || refresh2 == refresh || r.mcpStatus(t, access2, "") != 200 {
		t.Fatalf("refresh: %d %v", st, got)
	}
	// A bad token must not end the grant, even if only the last digit
	// differs. An authentic token from two rotations ago must end it.
	bad := refresh[:len(refresh)-1] + "x"
	if st, _ := r.tokenReq(t, refreshForm(bad), nil); st != 400 {
		t.Fatal("accepted a modified refresh token")
	}
	st, got = r.tokenReq(t, refreshForm(refresh2), nil)
	refresh3, _ := got["refresh_token"].(string)
	if st != 200 || refresh3 == "" || refresh3 == refresh2 {
		t.Fatalf("second refresh: %d", st)
	}
	if st, got := r.tokenReq(t, refreshForm(refresh), nil); st != 400 || got["error"] != "invalid_grant" {
		t.Fatalf("an old refresh token again: %d %v", st, got)
	}
	if s := r.mcpStatus(t, access2, ""); s != 401 {
		t.Fatalf("after a refresh token was replayed: %d, want 401 (signed out)", s)
	}
	if st, _ := r.tokenReq(t, refreshForm(refresh3), nil); st != 400 {
		t.Fatal("the newest refresh token after its sign-in ended")
	}
	// The code a second time: refused (its sign-in has ended already).
	if st, got := r.tokenReq(t, base, nil); st != 400 || got["error"] != "invalid_grant" {
		t.Fatalf("a code twice: %d %v", st, got)
	}
}

// A code used twice ends the sign-in it gave; revoking a refresh token, or
// removing the chat in WebApps, ends one at once.
func TestOAuthEnds(t *testing.T) {
	r := newRemote(t)
	signIn := func() (access, refresh, client, authCode, verifier string) {
		code := r.openConnect(`{}`)
		_, client = r.register(t)
		verifier, challenge := pkcePair()
		res, page := r.signIn(authURL(client, challenge, nil), code)
		loc, _ := url.Parse(res.Header.Get("Location"))
		authCode = loc.Query().Get("code")
		st, got := r.tokenReq(t, url.Values{"grant_type": {"authorization_code"}, "code": {authCode}, "redirect_uri": {chatCallback},
			"client_id": {client}, "code_verifier": {verifier}}, nil)
		if st != 200 {
			t.Fatalf("sign in: %d %v %s", st, got, page)
		}
		access, _ = got["access_token"].(string)
		refresh, _ = got["refresh_token"].(string)
		if access == "" || refresh == "" {
			t.Fatalf("tokens: %v", got)
		}
		return access, refresh, client, authCode, verifier
	}
	access, _, client, authCode, verifier := signIn()
	if st, _ := r.tokenReq(t, url.Values{"grant_type": {"authorization_code"}, "code": {authCode}, "redirect_uri": {chatCallback},
		"client_id": {client}, "code_verifier": {verifier}}, nil); st != 400 || r.mcpStatus(t, access, "") != 401 {
		t.Fatal("a code used twice left its sign-in")
	}
	access, refresh, client, _, _ := signIn()
	req, _ := http.NewRequestWithContext(t.Context(), "POST", issuerURL+revokePath, strings.NewReader(url.Values{"token": {refresh}, "client_id": {client}}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	res, err := r.device.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != 200 || r.mcpStatus(t, access, "") != 401 {
		t.Fatalf("revoked: %d", res.StatusCode)
	}
	access, _, _, _, _ = signIn()
	r.s.remote.mu.Lock()
	var id string
	for k := range r.s.remote.assistants {
		id = k
	}
	r.s.remote.mu.Unlock()
	if res, _ := r.do("DELETE", "/shell/remote/assistants/"+id, "", nil); res.StatusCode != 204 || r.mcpStatus(t, access, "") != 401 {
		t.Fatal("a chat removed in WebApps kept its token")
	}
	// A connection past its five minutes signs nothing in.
	code := r.openConnect(`{}`)
	_, client = r.register(t)
	r.s.remote.mu.Lock()
	r.s.remote.oauth.connect.until = time.Now().Add(-time.Second)
	r.s.remote.mu.Unlock()
	_, challenge := pkcePair()
	if res, body := r.signIn(authURL(client, challenge, nil), code); res.StatusCode != 403 || !strings.Contains(body, "No connection is open") {
		t.Fatalf("an expired connection: %d", res.StatusCode)
	}
}

// Metadata documents come from public addresses alone, without redirects.
func TestOAuthDocumentFetcher(t *testing.T) {
	for addr, public := range map[string]bool{"8.8.8.8": true, "2606:4700::1111": true, "127.0.0.1": false, "10.1.2.3": false,
		"172.16.0.1": false, "192.168.1.1": false, "169.254.169.254": false, "100.64.0.1": false, "::1": false, "fd00::1": false,
		"fe80::1": false, "::ffff:127.0.0.1": false, "0.0.0.0": false, "64:ff9b::7f00:1": false} {
		if publicAddr(netip.MustParseAddr(addr)) != public {
			t.Errorf("%s public: %v", addr, !public)
		}
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) }))
	defer srv.Close()
	req, _ := http.NewRequestWithContext(t.Context(), "GET", srv.URL+"/client.json", nil)
	if res, err := documentFetcher().Do(req); err == nil {
		_ = res.Body.Close()
		t.Fatal("fetched from this computer")
	} else if !strings.Contains(err.Error(), "not a public address") {
		t.Fatalf("fetched from this computer: %v", err)
	}
	for id, ok := range map[string]bool{"https://chat.example/c.json": true, "http://chat.example/c.json": false, "https://chat.example": false,
		"https://chat.example/": false, "https://chat.example/c.json?x=1": false, "https://u@chat.example/c": false, "https://chat.example/a/../c": false} {
		if documentID(id) != ok {
			t.Errorf("%s: %v", id, !ok)
		}
	}
}

// The token audience is the advertised path. No query, including an empty
// query, or alternative spelling of the path is served by this connector.
func TestOAuthAudience(t *testing.T) {
	r := newRemote(t)
	r.openConnect(`{}`)
	st, client := r.register(t)
	if st != 201 {
		t.Fatalf("register: %d", st)
	}
	_, challenge := pkcePair()
	for _, resource := range []string{"httpſ" + resourceURL[len("https"):], resourceURL + "/", resourceURL + "?", resourceURL + "#", issuerURL + "/%6dcp", resourceURL + "?app=another", issuerURL + "/other", ""} {
		res, _ := r.browse(authURL(client, challenge, url.Values{"resource": {resource}}))
		loc, _ := url.Parse(res.Header.Get("Location"))
		if res.StatusCode != 303 || loc.Query().Get("error") != "invalid_target" {
			t.Errorf("authorize accepted %q", resource)
		}
		status, body := r.tokenReq(t, url.Values{"grant_type": {"refresh_token"}, "client_id": {client}, "resource": {resource}}, nil)
		if status != 400 || body["error"] != "invalid_target" {
			t.Errorf("token endpoint did not reject %q", resource)
		}
	}
	if !sameResource(strings.ToUpper(issuerURL)+"/mcp", aiName) {
		t.Error("scheme and host case must be interoperable")
	}
}

func TestOAuthSignInSource(t *testing.T) {
	r := newRemote(t)
	code := r.openConnect(`{}`)
	_, client := r.register(t)
	_, challenge := pkcePair()
	_, page := r.browse(authURL(client, challenge, nil))
	match := requestID.FindStringSubmatch(page)
	if match == nil {
		t.Fatal("no consent page")
	}
	for _, tc := range []struct {
		origin, site []string
		status       int
	}{
		{[]string{"https://other.example"}, []string{"same-origin"}, 403},
		{[]string{issuerURL, "https://other.example"}, nil, 403},
		{[]string{issuerURL}, []string{"cross-site"}, 403},
		{nil, []string{"same-origin", "cross-site"}, 403},
		{nil, []string{"same-origin"}, 303},
	} {
		f := url.Values{"request": {match[1]}, "action": {"allow"}, "code": {code}}
		req, _ := http.NewRequestWithContext(t.Context(), "POST", issuerURL+authorizePath, strings.NewReader(f.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header["Origin"], req.Header["Sec-Fetch-Site"] = tc.origin, tc.site
		res, err := r.noFollow().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != tc.status {
			t.Fatalf("Origin %v, Sec-Fetch-Site %v: got %d, want %d", tc.origin, tc.site, res.StatusCode, tc.status)
		}
	}
}

func TestOAuthClientMetadata(t *testing.T) {
	r := newRemote(t)
	rm := r.s.remote
	const doc = "https://chat.example.test/client.json"
	const client = `{"client_id":"` + doc + `","redirect_uris":["` + chatCallback + `"]`
	var response string
	rm.mu.Lock()
	rm.oauth.fetch = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(response))}, nil
	})}
	rm.mu.Unlock()
	for _, extra := range []string{
		`}`, `,"client_name":" "}`, `,"client_name":"Chat","client_secret":"unused"}`, `,"client_name":"Chat","client_secret_expires_at":0}`,
		`,"client_name":"Chat","token_endpoint_auth_method":"private_key_jwt"}`,
		`,"client_name":"Chat","token_endpoint_auth_methods_supported":["private_key_jwt"]}`,
		`,"client_name":"Chat","token_endpoint_auth_method":"none","token_endpoint_auth_methods_supported":["private_key_jwt"]}`,
		`,"client_name":"Chat","token_endpoint_auth_methods_supported":[]}`,
		`,"client_name":"Chat","token_endpoint_auth_methods_supported":null}`,
		`,"client_name":"Chat","token_endpoint_auth_methods_supported":"none"}`,
		`,"client_name":"Chat","token_endpoint_auth_methods_supported":["none",null]}`,
		`,"client_name":"Chat","token_endpoint_auth_methods_supported":["none"],"client_secret":"unused"}`,
	} {
		response = client + extra
		if _, err := rm.documentClient(t.Context(), doc); err == nil {
			t.Errorf("accepted invalid client metadata %s", extra)
		}
	}
	if _, ok := rm.oauth.documents[doc]; ok {
		t.Error("cached invalid client metadata")
	}
	_, challenge := pkcePair()
	address := authURL(doc, challenge, nil)
	if res, body := r.browse(address); res.StatusCode != 400 || res.Header.Get("Location") != "" ||
		!strings.Contains(body, "verify") || strings.Contains(body, doc) || strings.Contains(body, "unused") {
		t.Fatal("failed metadata must explain verification locally without exposing the document")
	}
	// Retrying a corrected document needs no registration or credential.
	response = client + `,"client_name":"Chat","token_endpoint_auth_methods_supported":["private_key_jwt","none"]}`
	if res, body := r.browse(address); res.StatusCode != 200 || !requestID.MatchString(body) {
		t.Fatal("supported methods without a legacy preference did not reach sign-in")
	}
	r.openConnect(`{}`)
	for _, body := range []string{
		`{"redirect_uris":["` + chatCallback + `"]}{}`,
		`{"redirect_uris":["` + chatCallback + `#"]}`,
		`{"redirect_uris":["https://:443/path"]}`,
		`{"redirect_uris":["` + chatCallback + `"],"grant_types":["refresh_token"]}`,
	} {
		st, _, _ := r.at(aiName, "POST", registerPath, body, map[string]string{"Content-Type": "application/json"})
		if st != 400 {
			t.Errorf("malformed registration returned %d", st)
		}
	}
}

// Neither a pending connection nor a code waiting for exchange may transfer
// an approval to a different installation under the same app ID.
func TestOAuthReplacement(t *testing.T) {
	r := newRemote(t)
	const grant = `{"manage":["demo"]}`
	digits := r.openConnect(grant)
	_, client := r.register(t)
	verifier, challenge := pkcePair()
	res, _ := r.signIn(authURL(client, challenge, nil), digits)
	loc, err := url.Parse(res.Header.Get("Location"))
	if err != nil || loc.Query().Get("code") == "" {
		t.Fatal("missing code")
	}
	r.openConnect(grant)
	replaceWireApp(t, r.shellEnv)
	rm := r.s.remote
	rm.mu.Lock()
	pending := rm.connectOpenLocked() != nil
	rm.mu.Unlock()
	if pending {
		t.Error("pending grant survived replacement")
	}
	status, body := r.tokenReq(t, url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")}, "client_id": {client}, "redirect_uri": {chatCallback}, "code_verifier": {verifier}, "resource": {resourceURL}}, nil)
	if status != 400 || body["error"] != "invalid_grant" {
		t.Errorf("old code at a new installation: %d", status)
	}
	if res, _ := r.do("POST", "/shell/remote/assistants/connect", grant, nil); res.StatusCode != 409 {
		t.Errorf("stale selection: %d", res.StatusCode)
	}
	current := metaOf(r.s.data, "demo").Installation
	r.openConnect(fmt.Sprintf(`{"manage":["demo"],"installations":{"demo":%q}}`, current))
}

func TestOAuthConnectionInput(t *testing.T) {
	r := newRemote(t)
	for _, input := range []string{`{"create":true,"manage":12}`, `{"create":false,"create":true}`, `{"create":true}{}`} {
		if res, _ := r.do("POST", "/shell/remote/assistants/connect", input, nil); res.StatusCode != 400 {
			t.Errorf("bad input returned %d", res.StatusCode)
		}
	}
	if st, _ := r.register(t); st == 201 {
		t.Fatal("invalid input opened a sign-in window")
	}
}

func TestOAuthUnlocksBeforeReply(t *testing.T) {
	r := newRemote(t)
	r.openConnect("{}")
	rm := r.s.remote
	for _, tc := range []struct {
		path, body string
		status     int
	}{
		{registerPath, `{"redirect_uris":["` + chatCallback + `"]}`, 201},
		{registerPath, `{"redirect_uris":["https://wrong.test"],"redirect_uris":["` + chatCallback + `"]}`, 400},
		{tokenPath, "grant_type=authorization_code&client_id=unknown&code=unknown", 400},
		{tokenPath, "grant_type=refresh_token&client_id=unknown&refresh_token=unknown", 400},
		{revokePath, "token=unknown", 200},
		{revokePath, "token=unknown&client_assertion=unsupported", 401},
	} {
		req := httptest.NewRequestWithContext(t.Context(), "POST", issuerURL+tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if tc.path == registerPath {
			req.Header.Set("Content-Type", "application/json")
		}
		w := checkedWriter{httptest.NewRecorder(), func() {
			if !rm.mu.TryLock() {
				t.Errorf("%s blocks devices during reply", tc.path)
				return
			}
			rm.mu.Unlock()
		}}
		if !rm.serveOAuth(w, req, aiName) || w.Code != tc.status {
			t.Errorf("%s returned %d, want %d", tc.path, w.Code, tc.status)
		}
	}
}
