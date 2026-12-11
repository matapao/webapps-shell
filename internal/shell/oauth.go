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
// Tokens are secrets: kept in the registry file, used, never shown.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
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
}

var errSignInFirst = errors.New("sign in to it first")

// authHeaders are the headers a connection's calls carry now: its token, got
// or refreshed first where it has to be.
func (r *registry) authHeaders(ctx context.Context, key string) (map[string]string, error) {
	r.authMu.Lock()
	defer r.authMu.Unlock()
	r.mu.Lock()
	c := r.conns[key]
	if c == nil || c.Auth == nil {
		r.mu.Unlock()
		return nil, errNotFound
	}
	tok := c.Token
	r.mu.Unlock()
	if !tok.fresh() {
		got, err := r.fetchToken(ctx, c, tok)
		if err != nil {
			return nil, err
		}
		r.mu.Lock()
		c.Token = got
		_ = r.save()
		r.mu.Unlock()
		tok = got
	}
	a := c.Auth
	if a.BasicUser != "" {
		return map[string]string{"Authorization": "Basic " + base64.StdEncoding.EncodeToString([]byte(a.BasicUser+":"+tok.Access))}, nil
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
	return map[string]string{header: prefix + tok.Access}, nil
}

// authFailed: the service refused the token; the next call gets one anew.
func (r *registry) authFailed(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c := r.conns[key]; c != nil && c.Token != nil {
		c.Token.Expiry = time.Unix(1, 0)
	}
}

// fetchToken gets a token the way the connection's recipe says, or with the
// refresh token it holds.
func (r *registry) fetchToken(ctx context.Context, c *connection, old *token) (*token, error) {
	a := c.Auth
	if old != nil && old.Refresh != "" && a.grant() != "login" {
		t, err := r.tokenRequest(ctx, c, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {old.Refresh}})
		if err == nil && t.Refresh == "" {
			t.Refresh = old.Refresh
		}
		if err == nil || a.grant() == "code" {
			return t, err
		}
	}
	switch a.grant() {
	case "client":
		form := url.Values{"grant_type": {"client_credentials"}}
		if len(a.Scopes) > 0 {
			form.Set("scope", strings.Join(a.Scopes, " "))
		}
		return r.tokenRequest(ctx, c, form)
	case "refresh":
		rt := c.Inputs[a.RefreshToken]
		if rt == "" {
			return nil, fmt.Errorf("give it its refresh token (%s) first", a.RefreshToken)
		}
		return r.tokenRequest(ctx, c, url.Values{"grant_type": {"refresh_token"}, "refresh_token": {rt}})
	case "login":
		return r.login(ctx, c)
	}
	return nil, errSignInFirst
}

// filled is a value of the recipe's with the connection's inputs in it, or
// why not: the input it names has no value yet.
func filled(c *connection, v string) (string, error) {
	out, ok := c.fill(v)
	if !ok {
		return "", fmt.Errorf("give it its values first (%s)", v)
	}
	return out, nil
}

// tokenRequest asks the token address for a token with this form, the
// client proving itself as the recipe says.
func (r *registry) tokenRequest(ctx context.Context, c *connection, form url.Values) (*token, error) {
	a := c.Auth
	tokenURL, err := filled(c, a.TokenURL)
	if err != nil {
		return nil, err
	}
	id, secret := "", ""
	if a.ClientID != "" {
		if id, err = filled(c, a.ClientID); err != nil {
			return nil, err
		}
	}
	if a.ClientSecret != "" {
		secret = c.Inputs[a.ClientSecret]
	}
	for k, v := range a.TokenParams {
		f, err := filled(c, v)
		if err != nil {
			return nil, err
		}
		form.Set(k, f)
	}
	switch a.TokenAuth {
	case "basic":
	case "none":
		if id != "" {
			form.Set("client_id", id)
		}
	default:
		if id != "" {
			form.Set("client_id", id)
		}
		if secret != "" {
			form.Set("client_secret", secret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, "POST", tokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if a.TokenAuth == "basic" {
		req.SetBasicAuth(url.QueryEscape(id), url.QueryEscape(secret))
	}
	for k, v := range a.TokenHeaders {
		f, err := filled(c, v)
		if err != nil {
			return nil, err
		}
		req.Header.Set(k, f)
	}
	var body struct {
		Access    string          `json:"access_token"`
		Refresh   string          `json:"refresh_token"`
		ExpiresIn json.RawMessage `json:"expires_in"`
		Error     string          `json:"error"`
		Desc      string          `json:"error_description"`
	}
	raw, status, err := send(req)
	if err != nil {
		return nil, err
	}
	_ = json.Unmarshal(raw, &body)
	if status >= 400 || body.Access == "" {
		why := body.Desc
		if why == "" {
			why = body.Error
		}
		if why == "" {
			why = clip(string(raw), 300)
		}
		return nil, fmt.Errorf("the sign-in was refused (HTTP %d): %s", status, why)
	}
	t := &token{Access: body.Access, Refresh: body.Refresh}
	secs, _ := strconv.Atoi(strings.Trim(string(body.ExpiresIn), `"`))
	if secs == 0 {
		secs = a.TokenTTL
	}
	if secs > 0 {
		t.Expiry = time.Now().Add(time.Duration(secs) * time.Second)
	}
	return t, nil
}

// login sends the person's values to the token address and takes the token
// from its answer: the values in its JSON body, and in its query too.
func (r *registry) login(ctx context.Context, c *connection) (*token, error) {
	a := c.Auth
	tokenURL, err := filled(c, a.TokenURL)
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
	u, err := url.Parse(tokenURL)
	if err != nil {
		return nil, err
	}
	q := u.Query()
	for k, v := range values {
		q.Set(k, v)
	}
	u.RawQuery = q.Encode()
	b, _ := json.Marshal(values)
	req, err := http.NewRequestWithContext(ctx, "PUT", u.String(), strings.NewReader(string(b)))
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
		return nil, fmt.Errorf("the login was refused (HTTP %d): %s", status, clip(string(raw), 300))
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

// authClient is how the shell reaches token addresses (a test's own TLS).
var authClient = &http.Client{Timeout: 30 * time.Second}

func send(req *http.Request) ([]byte, int, error) {
	res, err := authClient.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = res.Body.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	return raw, res.StatusCode, nil
}

// SignIn begins a sign-in in the browser: the provider's page to open, and a
// listener of the shell's where the provider sends the person back, until
// they come back or ten minutes go by.
func (r *registry) SignIn(ctx context.Context, app, id string) (string, error) {
	r.mu.Lock()
	c := r.conns[app+"."+id]
	if c == nil {
		r.mu.Unlock()
		return "", errNotFound
	}
	if c.Auth == nil || c.Auth.grant() != "code" || c.Auth.AuthorizationURL == "" {
		r.mu.Unlock()
		return "", errors.New("it signs in without the browser: give it its values")
	}
	a := *c.Auth
	authURL, err := filled(c, a.AuthorizationURL)
	clientID := ""
	if err == nil && a.ClientID != "" {
		clientID, err = filled(c, a.ClientID)
	}
	params := url.Values{}
	for k, v := range a.AuthParams {
		if err == nil {
			var f string
			f, err = filled(c, v)
			params.Set(k, f)
		}
	}
	if old := r.signIns[c.client()]; old != nil {
		_ = old.srv.Close()
	}
	r.mu.Unlock()
	if err != nil {
		return "", err
	}
	host := a.RedirectHost
	if host == "" {
		host = "127.0.0.1"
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
	port := tcp.Port
	s := &signIn{state: randID() + randID(), verifier: randID() + randID() + randID(),
		redirect: "http://" + net.JoinHostPort(host, strconv.Itoa(port)) + "/callback"}
	sum := sha256.Sum256([]byte(s.verifier))
	params.Set("response_type", "code")
	params.Set("client_id", clientID)
	params.Set("redirect_uri", s.redirect)
	params.Set("state", s.state)
	params.Set("code_challenge", base64.RawURLEncoding.EncodeToString(sum[:]))
	params.Set("code_challenge_method", "S256")
	if len(a.Scopes) > 0 {
		params.Set("scope", strings.Join(a.Scopes, " "))
	}
	sep := "?"
	if strings.Contains(authURL, "?") {
		sep = "&"
	}
	key := c.client()
	mux := http.NewServeMux()
	s.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	mux.HandleFunc("/callback", func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		if q.Get("state") != s.state {
			http.Error(w, "This sign-in isn't the one under way.", http.StatusBadRequest)
			return
		}
		why := q.Get("error_description")
		if why == "" {
			why = q.Get("error")
		}
		var tok *token
		if why == "" {
			r.mu.Lock()
			cur := r.conns[key]
			r.mu.Unlock()
			if cur == nil {
				why = "the connection is gone"
			} else {
				ctx, cancel := context.WithTimeout(req.Context(), 30*time.Second)
				defer cancel()
				var err error
				tok, err = r.tokenRequest(ctx, cur, url.Values{"grant_type": {"authorization_code"}, "code": {q.Get("code")},
					"redirect_uri": {s.redirect}, "code_verifier": {s.verifier}})
				if err != nil {
					why = err.Error()
				}
			}
		}
		r.mu.Lock()
		if cur := r.conns[key]; cur != nil {
			cur.SignInError = why
			if tok != nil {
				cur.Token = tok
				_ = r.save()
			}
		}
		if r.signIns[key] == s {
			delete(r.signIns, key)
		}
		r.mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if why != "" {
			_, _ = fmt.Fprintf(w, "<!doctype html><title>Not signed in</title><p>The sign-in didn't end with a token: %s</p><p>Close this tab and try again.</p>", htmlEscape(why)) //nolint:gosec // why is HTML-escaped
		} else {
			_, _ = fmt.Fprint(w, "<!doctype html><title>Signed in</title><p>Signed in. You can close this tab.</p><script>window.close()</script>")
		}
		go func() { time.Sleep(time.Second); _ = s.srv.Close() }()
	})
	r.mu.Lock()
	r.signIns[key] = s
	if cur := r.conns[key]; cur != nil {
		cur.SignInError = ""
	}
	r.mu.Unlock()
	go func() { _ = s.srv.Serve(ln) }()
	go func() {
		time.Sleep(10 * time.Minute)
		r.mu.Lock()
		if r.signIns[key] == s {
			delete(r.signIns, key)
			if cur := r.conns[key]; cur != nil && cur.Token == nil {
				cur.SignInError = "the sign-in wasn't finished in ten minutes"
			}
		}
		r.mu.Unlock()
		_ = s.srv.Close()
	}()
	return authURL + sep + params.Encode(), nil
}

// SignOut forgets a connection's token, and tells the provider to end it
// where the recipe names where.
func (r *registry) SignOut(c *connection) {
	tok, a := c.Token, c.Auth
	c.Token, c.SignInError = nil, ""
	if tok == nil || a == nil || a.RevocationURL == "" {
		return
	}
	cp := *c
	go func() {
		which := tok.Refresh
		if which == "" {
			which = tok.Access
		}
		form := url.Values{"token": {which}}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if u, err := filled(&cp, a.RevocationURL); err == nil {
			if id, err := filled(&cp, a.ClientID); err == nil && a.TokenAuth != "basic" {
				form.Set("client_id", id)
			}
			req, _ := http.NewRequestWithContext(ctx, "POST", u, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			_, _, _ = send(req)
		}
	}()
}

func htmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;").Replace(s)
}
