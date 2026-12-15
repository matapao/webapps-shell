package shell

// Signing a connection in: an HTTP API's token, got the way its recipe
// says (the app gives the recipe with the connection, the person's values as
// its inputs), kept with the connection, refreshed as it runs out, and put
// on each of its calls. Four ways:
//
//   - code (the default): the person signs in at the provider in their
//     browser (OAuth 2 authorization code with PKCE), which sends them back
//     to a listener of the shell's on this computer;
//   - client: the client's own ID and secret (client credentials);
//   - refresh: a refresh token the person gave as an input;
//   - login: the person's values sent to the service, which answers with a
//     token (tokenBody, tokenField).
//
// The OAuth 2 grants are golang.org/x/oauth2's; login and revocation, which
// it has not, are the shell's.
//
// Tokens are secrets: kept in the registry file, used, never shown.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/matapao/webapps-shell/internal/graph"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"
)

// authSpec is how a connection signs in, as the app describes it. Values may
// say {name} for the connection's inputs.
type authSpec struct {
	Grant            string            `json:"grant,omitempty"` // code | client | refresh | login
	AuthorizationURL string            `json:"authorizationUrl,omitempty"`
	TokenURL         string            `json:"tokenUrl,omitempty"`
	RevocationURL    string            `json:"revocationUrl,omitempty"`
	Scopes           []string          `json:"scopes,omitempty"`
	ClientID         string            `json:"clientId,omitempty"`
	ClientSecret     string            `json:"clientSecret,omitempty"` // the input that holds it
	AuthParams       map[string]string `json:"authParams,omitempty"`
	TokenParams      map[string]string `json:"tokenParams,omitempty"`
	TokenHeaders     map[string]string `json:"tokenHeaders,omitempty"`
	TokenAuth        string            `json:"tokenAuth,omitempty"`    // post | basic | none
	RefreshToken     string            `json:"refreshToken,omitempty"` // refresh: the input that holds it
	TokenBody        map[string]string `json:"tokenBody,omitempty"`
	TokenUntil       string            `json:"tokenUntil,omitempty"`
	TokenField       string            `json:"tokenField,omitempty"`
	TokenTTL         int               `json:"tokenTtl,omitempty"`
	RedirectPort     int               `json:"redirectPort,omitempty"`
	RedirectHost     string            `json:"redirectHost,omitempty"`
	Header           string            `json:"header,omitempty"`
	Prefix           string            `json:"prefix,omitempty"`
	BasicUser        string            `json:"basicUser,omitempty"`
}

func (a *authSpec) grant() string {
	if a.Grant == "" {
		return "code"
	}
	return a.Grant
}

// token is what a sign-in got.
type token struct {
	Access  string    `json:"access"`
	Refresh string    `json:"refresh,omitempty"`
	Expiry  time.Time `json:"expiry,omitzero"`
}

func (t *token) fresh() bool {
	return t != nil && t.Access != "" && (t.Expiry.IsZero() || time.Until(t.Expiry) > time.Minute)
}

// signIn is a sign-in in the browser under way.
type signIn struct {
	state, verifier, redirect string
	srv                       *http.Server
	used                      bool
}

var errSignInFirst = errors.New("sign in to it first")

// Each connection shares one in-flight refresh. Waiting for an unrelated
// provider must never hold up calls, or keep a cancelled caller waiting.
func (r *registry) currentToken(ctx context.Context, key, gen string) (*authSpec, *token, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for {
		c := r.conns[key]
		if c == nil || c.Auth == nil || c.Generation != gen || !c.Enabled {
			return nil, nil, errNotFound
		}
		if c.Token.fresh() {
			return c.Auth, c.Token, nil
		}
		pending := r.refreshing[key]
		if pending == nil {
			break
		}
		r.mu.Unlock()
		select {
		case <-ctx.Done():
			r.mu.Lock()
			return nil, nil, ctx.Err()
		case <-pending:
			r.mu.Lock()
		}
	}
	snap := *r.conns[key]
	if r.refreshing == nil {
		r.refreshing = make(map[string]chan struct{})
	}
	r.refreshing[key] = make(chan struct{})
	r.mu.Unlock()
	got, err := r.fetchToken(ctx, &snap, snap.Token)
	r.mu.Lock()
	close(r.refreshing[key])
	delete(r.refreshing, key)
	if err != nil {
		return nil, nil, err
	}
	cur := r.conns[key]
	if cur == nil || cur.Generation != gen || !cur.Enabled || cur.Token != snap.Token {
		return nil, nil, errChanged
	}
	next := *cur
	next.Token = got
	if err := r.commit(key, &next, false); err != nil {
		return nil, nil, err
	}
	return next.Auth, got, nil
}

// Bind rejection to the exact credential sent. A late failure for an old
// token cannot invalidate a newer one, even in the same generation.
func (r *registry) authHeaders(ctx context.Context, key, gen string) (map[string]string, func(), error) {
	a, tok, err := r.currentToken(ctx, key, gen)
	if err != nil {
		return nil, nil, err
	}
	reject := func() { r.authFailed(key, gen, tok) }
	if a.BasicUser != "" {
		return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(a.BasicUser+":"+tok.Access))}, reject, nil
	}
	header, prefix := a.Header, a.Prefix
	if header == "" {
		header = "Authorization"
	}
	if prefix == "" && header == "Authorization" {
		prefix = "Bearer"
	}
	if prefix != "" && !strings.HasSuffix(prefix, " ") {
		prefix += " "
	}
	return map[string]string{header: prefix + tok.Access}, reject, nil
}

// authFailed: the service refused the token; the next call gets one anew.
func (r *registry) authFailed(key, gen string, rejected *token) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c := r.conns[key]; c != nil && c.Generation == gen && c.Token == rejected {
		tok := *c.Token
		tok.Expiry = time.Unix(1, 0)
		c.Token = &tok
	}
}

// fetchToken gets a token the way the connection's recipe says, or with the
// refresh token it holds.
func (r *registry) fetchToken(ctx context.Context, c *connection, old *token) (*token, error) {
	a := c.Auth
	switch {
	case a.grant() == "login":
		return r.login(ctx, c)
	case a.grant() == "code" && (old == nil || old.Refresh == ""):
		return nil, errSignInFirst
	}
	conf, params, ctx, err := oauthOf(ctx, c)
	if err != nil {
		return nil, err
	}
	if old != nil && old.Refresh != "" {
		t, err := refreshed(ctx, conf, old.Refresh, a.TokenTTL)
		if err == nil || a.grant() == "code" {
			return t, err
		}
	}
	switch a.grant() {
	case "client":
		cc := clientcredentials.Config{ClientID: conf.ClientID, ClientSecret: conf.ClientSecret, TokenURL: conf.Endpoint.TokenURL,
			Scopes: a.Scopes, EndpointParams: params, AuthStyle: conf.Endpoint.AuthStyle}
		t, err := cc.Token(ctx)
		return tokenOf(t, err, a.TokenTTL)
	case "refresh":
		rt := c.Inputs[a.RefreshToken]
		if rt == "" {
			return nil, fmt.Errorf("give it its refresh token (%s) first", a.RefreshToken)
		}
		return refreshed(ctx, conf, rt, a.TokenTTL)
	}
	return nil, errSignInFirst
}

// filled is a value of the recipe's with the connection's inputs in it, or
// why not: the input it names has no value yet.
func filled(c *connection, v string) (string, error) {
	out, ok := c.fill(v)
	if !ok {
		return "", errors.New("give it its values first")
	}
	return out, nil
}

// signInAddress is a sign-in or token address filled in, refused unless it
// is https (or http to this computer): the person's page opens it, and the
// token request carries their values to it.
func signInAddress(c *connection, v string) (string, error) {
	out, err := filled(c, v)
	if err != nil {
		return "", err
	}
	if err := graph.ValidateAddress(out); err != nil {
		return "", err
	}
	return out, nil
}

// oauthOf is the connection's OAuth 2 client as its recipe has it: its
// client, its addresses and how it proves itself; the recipe's own form
// values for its token requests; and ctx with the HTTP client that sends
// them, with the recipe's own headers.
func oauthOf(ctx context.Context, c *connection) (*oauth2.Config, url.Values, context.Context, error) {
	a := c.Auth
	conf := &oauth2.Config{Scopes: a.Scopes, Endpoint: oauth2.Endpoint{AuthStyle: oauth2.AuthStyleInParams}}
	var err error
	if conf.Endpoint.TokenURL, err = signInAddress(c, a.TokenURL); err != nil {
		return nil, nil, ctx, err
	}
	if a.AuthorizationURL != "" {
		if conf.Endpoint.AuthURL, err = signInAddress(c, a.AuthorizationURL); err != nil {
			return nil, nil, ctx, err
		}
	}
	if a.ClientID != "" {
		if conf.ClientID, err = filled(c, a.ClientID); err != nil {
			return nil, nil, ctx, err
		}
	}
	switch a.TokenAuth {
	case "basic":
		conf.Endpoint.AuthStyle = oauth2.AuthStyleInHeader
		conf.ClientSecret = c.Inputs[a.ClientSecret]
	case "none":
	default:
		conf.ClientSecret = c.Inputs[a.ClientSecret]
	}
	params := url.Values{}
	for k, v := range a.TokenParams {
		f, err := filled(c, v)
		if err != nil {
			return nil, nil, ctx, err
		}
		params.Set(k, f)
	}
	headers := http.Header{}
	for k, v := range a.TokenHeaders {
		f, err := filled(c, v)
		if err != nil {
			return nil, nil, ctx, err
		}
		headers.Set(k, f)
	}
	client := newAuthClient()
	if len(headers) > 0 || len(params) > 0 {
		client.Transport = tokenTransport{headers, params, client.Transport}
	}
	return conf, params, context.WithValue(ctx, oauth2.HTTPClient, client), nil
}

// TokenSource constructs its own refresh form without the extra parameters
// used by the code and client grants. Supply the same recipe on renewal.
type tokenTransport struct {
	headers http.Header
	params  url.Values
	next    http.RoundTripper
}

func (w tokenTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	req = req.Clone(req.Context())
	maps.Copy(req.Header, w.headers)
	if len(w.params) > 0 && req.Method == http.MethodPost && req.Body != nil {
		err := req.ParseForm()
		if err := errors.Join(err, req.Body.Close()); err != nil {
			return nil, err
		}
		if req.PostForm.Get("grant_type") == "refresh_token" {
			for k, v := range w.params {
				if !req.PostForm.Has(k) {
					req.PostForm[k] = v
				}
			}
		}
		body := req.PostForm.Encode()
		req.Body = io.NopCloser(strings.NewReader(body))
		req.GetBody = nil
		req.ContentLength = int64(len(body))
	}
	return w.next.RoundTrip(req)
}

// refreshed is a token got with a refresh token.
func refreshed(ctx context.Context, conf *oauth2.Config, refresh string, ttl int) (*token, error) {
	t, err := conf.TokenSource(ctx, &oauth2.Token{RefreshToken: refresh}).Token()
	return tokenOf(t, err, ttl)
}

// tokenOf is a token as the connection keeps it, the recipe's lifetime its
// own where the provider gives none; or why the provider refused it.
func tokenOf(t *oauth2.Token, err error, ttl int) (*token, error) {
	if err != nil {
		return nil, errors.New("the sign-in service refused the token request")
	}
	out := &token{Access: t.AccessToken, Refresh: t.RefreshToken, Expiry: t.Expiry}
	if out.Expiry.IsZero() && ttl > 0 {
		out.Expiry = time.Now().Add(time.Duration(ttl) * time.Second)
	}
	return out, nil
}

// login sends the person's values to the token address and takes the token
// from its answer: the values in its JSON body.
func (r *registry) login(ctx context.Context, c *connection) (*token, error) {
	a := c.Auth
	tokenURL, err := signInAddress(c, a.TokenURL)
	if err != nil {
		return nil, err
	}
	ttl := a.TokenTTL
	if ttl <= 0 {
		ttl = 86400
	}
	values := map[string]string{}
	for k, v := range a.TokenBody {
		if values[k], err = filled(c, v); err != nil {
			return nil, err
		}
	}
	if a.TokenUntil != "" {
		values[a.TokenUntil] = time.Now().Add(time.Duration(ttl)*time.Second + 48*time.Hour).Format("2006-01-02")
	}
	b, _ := json.Marshal(values)
	req, err := http.NewRequestWithContext(ctx, "PUT", tokenURL, strings.NewReader(string(b)))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	raw, status, err := send(req)
	if err != nil {
		return nil, err
	}
	if status >= 400 {
		return nil, fmt.Errorf("the login was refused (HTTP %d)", status)
	}
	var answer any
	if json.Unmarshal(raw, &answer) != nil {
		answer = strings.TrimSpace(string(raw))
	}
	for part := range strings.SplitSeq(a.TokenField, ".") {
		if part == "" {
			continue
		}
		m, _ := answer.(map[string]any)
		answer = m[part]
	}
	access, _ := answer.(string)
	if access == "" {
		return nil, fmt.Errorf("the login's answer has no token at %q", a.TokenField)
	}
	return &token{Access: access, Expiry: time.Now().Add(time.Duration(ttl) * time.Second)}, nil
}

func stopRedirect(*http.Request, []*http.Request) error {
	return errors.New("the sign-in address redirected")
}

// Share the credential and its in-flight refresh, never a connection to a
// provider. Clone the transport settings (including a test's own TLS) for
// each operation, without leaving an idle pool behind.
var authTransport = http.DefaultTransport

func newAuthClient() *http.Client {
	tr := &http.Transport{Proxy: http.ProxyFromEnvironment}
	if base, ok := authTransport.(*http.Transport); ok {
		tr = base.Clone()
	}
	tr.DisableKeepAlives = true
	return &http.Client{Transport: tr, Timeout: 30 * time.Second, CheckRedirect: stopRedirect}
}

func send(req *http.Request) ([]byte, int, error) {
	res, err := newAuthClient().Do(req)
	if err != nil {
		return nil, 0, errors.New("the sign-in service was unreachable")
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 {
		return nil, 0, errors.New("incomplete or oversized sign-in response")
	}
	return raw, res.StatusCode, nil
}

// This part of a recipe is returned to the page. Only the public client
// identifier may come from inputs, never a credential or a token.
func browserFields(a *authSpec) error {
	if inputRef.MatchString(a.AuthorizationURL) {
		return errors.New("the browser sign-in address must be fixed")
	}
	if inputRef.MatchString(a.ClientID) {
		switch a.ClientID {
		case "{client_id}", "{app_key}":
			name := a.ClientID[1 : len(a.ClientID)-1]
			if name == a.ClientSecret || name == a.RefreshToken {
				return errors.New("the public client ID must be separate from credentials")
			}
		default:
			return errors.New("use a public client ID for browser sign-in")
		}
	}
	u, err := url.Parse(a.AuthorizationURL)
	if err != nil {
		return errors.New("invalid sign-in address")
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return errors.New("invalid sign-in address")
	}
	for key := range query {
		if reservedAuthParam(key) {
			return errors.New("reserved sign-in parameter")
		}
	}
	for k, v := range a.AuthParams {
		if reservedAuthParam(k) || inputRef.MatchString(k) || inputRef.MatchString(v) {
			return errors.New("browser sign-in parameters must be fixed and public")
		}
	}
	return nil
}

func reservedAuthParam(k string) bool {
	switch strings.ToLower(k) {
	case "state", "redirect_uri", "code_challenge", "code_challenge_method", "code_verifier", "response_type", "client_id", "client_secret", "client_assertion", "access_token", "refresh_token", "password":
		return true
	}
	return false
}

// SignIn begins a sign-in in the browser: the provider's page to open, and a
// listener of the shell's where the provider sends the person back, until
// they come back or ten minutes go by.
func (r *registry) SignIn(ctx context.Context, app, id string) (string, error) {
	return r.signIn(ctx, app, id, nil)
}

// Finish closing the callback listeners before the profile lock is released.
func (r *registry) closeSignIns() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for key := range r.signIns {
		r.cancelSignIn(key)
	}
}

func (r *registry) signIn(ctx context.Context, app, id string, expected *int) (string, error) {
	if err := r.ctx.Err(); err != nil {
		return "", err
	}
	r.mu.Lock()
	c := r.conns[app+"."+id]
	if c == nil {
		r.mu.Unlock()
		return "", errNotFound
	}
	if expected != nil && (*expected <= 0 || c.Revision != *expected || r.signIns[c.client()] != nil) {
		r.mu.Unlock()
		return "", errChanged
	}
	if c.Auth == nil || c.Auth.grant() != "code" || c.Auth.AuthorizationURL == "" {
		r.mu.Unlock()
		return "", errors.New("it signs in without the browser: give it its values")
	}
	snap := *c
	a := *c.Auth
	if err := browserFields(&a); err != nil {
		r.mu.Unlock()
		return "", err
	}
	conf, _, _, err := oauthOf(ctx, c)
	var opts []oauth2.AuthCodeOption
	for k, v := range a.AuthParams {
		opts = append(opts, oauth2.SetAuthURLParam(k, v))
	}
	r.cancelSignIn(c.client())
	r.mu.Unlock()
	if err != nil {
		return "", err
	}
	host := a.RedirectHost
	if host == "" {
		host = "127.0.0.1"
	}
	if host != "127.0.0.1" && host != "localhost" {
		return "", errors.New("a sign-in must return to this computer")
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(a.RedirectPort)))
	if err != nil {
		return "", fmt.Errorf("the sign-in needs port %d on this computer, which another program has: %w", a.RedirectPort, err)
	}
	tcp, ok := ln.Addr().(*net.TCPAddr)
	if !ok {
		_ = ln.Close()
		return "", fmt.Errorf("the sign-in's listener isn't on TCP: %s", ln.Addr())
	}
	s := &signIn{state: randID() + randID(), verifier: oauth2.GenerateVerifier(),
		redirect: "http://" + net.JoinHostPort(host, strconv.Itoa(tcp.Port)) + "/callback"}
	conf.RedirectURL = s.redirect
	page := conf.AuthCodeURL(s.state, append(opts, oauth2.S256ChallengeOption(s.verifier))...)
	key := c.client()
	mux := http.NewServeMux()
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	mux.HandleFunc("/callback", r.callback(s, &snap))
	r.mu.Lock()
	if r.ctx.Err() != nil || r.conns[key] != c || r.signIns[key] != nil {
		r.mu.Unlock()
		_ = ln.Close()
		return "", errChanged
	}
	r.signIns[key] = s
	c.SignInError = ""
	r.mu.Unlock()
	timer := time.AfterFunc(10*time.Minute, func() {
		r.mu.Lock()
		if r.signIns[key] == s {
			delete(r.signIns, key)
			if cur := r.conns[key]; cur != nil && cur.Token == nil {
				cur.SignInError = "the sign-in wasn't finished in ten minutes"
			}
		}
		r.mu.Unlock()
		_ = s.srv.Close()
	})
	go func() { _ = s.srv.Serve(ln); timer.Stop() }()
	return page, nil
}

// A browser callback belongs to exactly one connection and sign-in. Check
// both before exchanging the code and again after the provider answers.
func (r *registry) callback(s *signIn, snap *connection) http.HandlerFunc {
	key := snap.client()
	current := func() *connection {
		c := r.conns[key]
		if r.ctx.Err() != nil || r.signIns[key] != s || c == nil || c.Generation != snap.Generation || c.Revision != snap.Revision {
			return nil
		}
		return c
	}
	return func(w http.ResponseWriter, req *http.Request) {
		q, err := url.ParseQuery(req.URL.RawQuery)
		validResult := len(q["code"])+len(q["error"]) == 1 && (q.Get("code") != "" || q.Get("error") != "")
		if err != nil || len(q["state"]) != 1 || q.Get("state") != s.state || !validResult {
			http.Error(w, "This sign-in isn't the one under way.", http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		if s.used || current() == nil {
			r.mu.Unlock()
			http.Error(w, "The sign-in changed.", http.StatusConflict)
			return
		}
		s.used = true
		r.mu.Unlock()
		why := "the sign-in was refused"
		var tok *token
		if code := q.Get("code"); code != "" {
			ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
			defer cancel()
			if got, err := r.exchange(ctx, snap, s, code); err == nil {
				tok = got
				why = ""
			}
		}
		r.mu.Lock()
		if cur := current(); cur == nil {
			why = "the connection changed"
		} else {
			delete(r.signIns, key)
			if tok != nil {
				next := *cur
				next.Token, next.Apps, next.Generation, next.SignInError = tok, nil, randID(), ""
				next.Revision++
				if err := r.commit(key, &next, true); err != nil {
					why = "the sign-in could not be saved"
				}
			}
			if why != "" {
				cur.SignInError = why
			}
		}
		r.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if why != "" {
			// The reason is a local error message escaped for HTML.
			// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
			_, _ = fmt.Fprintf(w, "<!doctype html><title>Not signed in</title><p>The sign-in didn't end with a token: %s</p><p>Close this tab and try again.</p>", html.EscapeString(why))
		} else {
			_, _ = fmt.Fprint(w, "<!doctype html><title>Signed in</title><p>Signed in. You can close this tab.</p><script>window.close()</script>")
		}
		go func(ctx context.Context) { _ = s.srv.Shutdown(context.WithoutCancel(ctx)) }(req.Context())
	}
}

// exchange takes the code the provider sent the person back with for a
// token, proving it is the sign-in that began it (PKCE).
func (r *registry) exchange(ctx context.Context, c *connection, s *signIn, code string) (*token, error) {
	conf, params, ctx, err := oauthOf(ctx, c)
	if err != nil {
		return nil, err
	}
	conf.RedirectURL = s.redirect
	opts := []oauth2.AuthCodeOption{oauth2.VerifierOption(s.verifier)}
	for k := range params {
		opts = append(opts, oauth2.SetAuthURLParam(k, params.Get(k)))
	}
	t, err := conf.Exchange(ctx, code, opts...)
	return tokenOf(t, err, c.Auth.TokenTTL)
}

// revoke tells the provider to end the previously saved session
// where the recipe names where.
func (r *registry) revoke(c *connection) {
	tok, a := c.Token, c.Auth
	if tok == nil || a == nil || a.RevocationURL == "" {
		return
	}
	cp := *c
	cp.Inputs = maps.Clone(c.Inputs)
	go func() {
		which := tok.Refresh
		if which == "" {
			which = tok.Access
		}
		form := url.Values{"token": {which}}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if u, err := signInAddress(&cp, a.RevocationURL); err == nil {
			if id, err := filled(&cp, a.ClientID); err == nil && a.TokenAuth != "basic" {
				form.Set("client_id", id)
			}
			req, err := http.NewRequestWithContext(ctx, "POST", u, strings.NewReader(form.Encode()))
			if err != nil {
				return
			}
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			_, _, _ = send(req)
		}
	}()
}
