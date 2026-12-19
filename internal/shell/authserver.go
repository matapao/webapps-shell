package shell

// The connector's own OAuth 2.1 authorization server, for AI chats in
// browsers (Claude's, ChatGPT's, any MCP client): what the MCP authorization
// specification (2026-07-28) asks of one, served at the connector's name
// beside the MCP server it is for, so nothing more runs anywhere. A chat adds
// https://<connector>/mcp, with no secret in it. The MCP server says where its
// authorization server is (RFC 9728); the chat reads that server's metadata
// (RFC 8414), names itself by its Client ID Metadata Document or registers
// (RFC 7591), and opens the sign-in page in the person's browser.
//
// The page signs a chat in only while the person has a connection open in
// WebApps, for five minutes and one chat, and only with the code WebApps
// shows: so the chat signed in is the one the person is connecting, not
// whoever else found the address. A code from the page needs PKCE (S256, RFC
// 7636) and names this MCP server (RFC 8707); the answer says who issued it
// (RFC 9207). Tokens are opaque and kept here as hashes: an hour for access,
// with a refresh token rotated at each use, and one used twice ends that
// chat's sign-in (RFC 9700). A chat removed in WebApps, or revoked (RFC 7009),
// ends at once. Signed in, a chat has what the person gave the connection: the
// apps it may change, and whether it may make new ones.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"io"
	"log/slog"
	"math/big"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/matapao/webapps-shell/internal/jsonutil"
)

const (
	oauthResource  = "/mcp" // the MCP server's path: https://<connector>/mcp
	prmPath        = "/.well-known/oauth-protected-resource"
	asMetaPath     = "/.well-known/oauth-authorization-server"
	authorizePath  = "/oauth/authorize"
	tokenPath      = "/oauth/token" //nolint:gosec // an endpoint's path, no credential
	registerPath   = "/oauth/register"
	revokePath     = "/oauth/revoke"
	oauthScope     = "apps"
	connectLife    = 5 * time.Minute // a connection open in WebApps
	connectTries   = 5               // wrong codes before it closes
	authRequestAge = 10 * time.Minute
	authCodeAge    = 2 * time.Minute
	accessAge      = time.Hour
	refreshAge     = 90 * 24 * time.Hour // a chat unused this long signs in again
	maxClients     = 64
	maxRequests    = 128
	metadataAge    = time.Hour // a Client ID Metadata Document, kept this long
	metadataLimit  = 5 << 10   // its most bytes
)

// oauthClient is a chat registered by RFC 7591.
type oauthClient struct {
	ID        string    `json:"id"`
	Name      string    `json:"name,omitempty"`
	Redirects []string  `json:"redirects"`
	Added     time.Time `json:"added"`
}

// clientMeta is what signing a chat in needs of its client: a registered
// one's, or its metadata document's.
type clientMeta struct {
	id, name  string
	redirects []string
}

// connectWindow is a connection the person opened in WebApps: a chat signs
// in with its code, once, before until.
type connectWindow struct {
	code   string
	until  time.Time
	tries  int
	label  string
	manage []string
	create bool
	signed bool // a chat signed in with it: it is used
}

type authRequest struct {
	client                     clientMeta
	redirect, challenge, state string
	until                      time.Time
}

type authCode struct {
	client, redirect, challenge, label string
	manage                             []string
	create                             bool
	until                              time.Time
	chat                               string // the chat it signed in, once used: used again, that sign-in ends
}

type accessToken struct {
	chat  string
	until time.Time
}

type documentEntry struct {
	client clientMeta
	until  time.Time
}

// oauthState is the authorization server's: what it keeps in memory alone.
type oauthState struct {
	connect   *connectWindow
	requests  map[string]*authRequest // by the id the page posts back
	codes     map[string]*authCode    // by hash
	access    map[string]accessToken  // by hash
	documents map[string]documentEntry
	fetch     *http.Client // for metadata documents; public addresses alone
}

func hashOf(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func newToken() string { return randID() + randID() } // 256 bits

func issuerOf(name string) string   { return "https://" + strings.ToLower(name) }
func resourceOf(name string) string { return issuerOf(name) + oauthResource }

// sameResource says whether r names this MCP server (RFC 8707), its scheme and
// host in any case, as the specification asks of a server.
func sameResource(r, name string) bool {
	issuer, ok := strings.CutSuffix(r, oauthResource)
	return ok && sameOrigin(issuer, issuerOf(name))
}

// scopeOK: none asked (this server's one), or only this server's one.
func scopeOK(scope string) bool {
	for s := range strings.FieldsSeq(scope) {
		if s != oauthScope {
			return false
		}
	}
	return true
}

// verifierMatches checks a code verifier against its S256 challenge (RFC 7636 4.1, 4.6).
func verifierMatches(verifier, challenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 || strings.Trim(verifier,
		"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-._~") != "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	return subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(challenge)) == 1
}

// challengeOK: a base64url SHA-256, as S256 makes it.
func challengeOK(c string) bool {
	b, err := base64.RawURLEncoding.DecodeString(c)
	return err == nil && len(b) == sha256.Size
}

// redirectKey validates a return address and removes only an HTTP loopback
// port for registration matching (RFC 8252 §7.3). Keep every other byte,
// including path escapes and an empty query. Never redirect to the key.
func redirectKey(s string) string {
	u, err := url.Parse(s)
	if err != nil || len(s) > 2000 || strings.Contains(s, "#") || u.User != nil || u.Hostname() == "" || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	host := u.Host
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return ""
		}
		host = strings.TrimSuffix(host, ":"+port)
	}
	if u.Scheme == "https" {
		return s
	}
	suffix, ok := strings.CutPrefix(s, "http://"+u.Host)
	if !ok || host != "127.0.0.1" && host != "[::1]" && host != "localhost" {
		return ""
	}
	return "http://" + host + suffix
}

func cleanName(s string) string {
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }), " ")
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60])
	}
	return s
}

// sixDigits is a connection's code: random, in two groups of three.
func sixDigits() string {
	n, _ := rand.Int(rand.Reader, big.NewInt(1_000_000))
	return grouped(n.Int64())
}

// ------------------------------------------------------ public addresses ---

// blocked are addresses no metadata document is fetched from: the computer
// itself, its networks and those not routed on the internet.
var blocked = func() []netip.Prefix {
	var out []netip.Prefix
	for _, p := range []string{"0.0.0.0/8", "10.0.0.0/8", "100.64.0.0/10", "127.0.0.0/8", "169.254.0.0/16", "172.16.0.0/12",
		"192.0.0.0/24", "192.0.2.0/24", "192.168.0.0/16", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24", "224.0.0.0/3",
		"::/127", "::ffff:0:0/96", "64:ff9b::/96", "64:ff9b:1::/48", "100::/64", "2001::/23", "2001:db8::/32", "2002::/16",
		"fc00::/7", "fe80::/10", "ff00::/8"} {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}()

func publicAddr(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsValid() || a.IsLoopback() || a.IsPrivate() || a.IsUnspecified() || a.IsMulticast() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range blocked {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// documentFetcher fetches metadata documents (draft-ietf-oauth-client-id-
// metadata-document): https alone, by a public address alone, checked as each
// connection is made (so a name can't point elsewhere between the look-up and
// the connection), no redirects, five seconds, five KB.
func documentFetcher() *http.Client {
	dialer := &net.Dialer{Timeout: 5 * time.Second, Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || !publicAddr(ap.Addr()) {
			return errors.New("not a public address")
		}
		return nil
	}}
	return &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{DisableKeepAlives: true, DialContext: dialer.DialContext, TLSHandshakeTimeout: 5 * time.Second,
			ResponseHeaderTimeout: 5 * time.Second, MaxResponseHeaderBytes: 8 << 10, ForceAttemptHTTP2: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("a metadata document is not redirected") },
	}
}

// documentID: a client id that is a metadata document's address: https, a
// path, no query, fragment, user or dot segments.
func documentID(id string) bool {
	u, err := url.Parse(id)
	return err == nil && u.Scheme == "https" && u.Hostname() != "" && u.Path != "" && u.Path != "/" &&
		!strings.ContainsAny(id, "?#") && u.User == nil && !strings.Contains(u.Path, "/./") && !strings.Contains(u.Path, "/../") &&
		!strings.HasSuffix(u.Path, "/.") && !strings.HasSuffix(u.Path, "/..") && len(id) <= 2000
}

// --------------------------------------------------------------- clients ---

// clientOf is the chat's client, registered or by its metadata document.
func (rm *remote) clientOf(ctx context.Context, id string) (clientMeta, error) {
	if documentID(id) {
		return rm.documentClient(ctx, id)
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if c := rm.clients[id]; c != nil {
		return clientMeta{id: c.ID, name: c.Name, redirects: slices.Clone(c.Redirects)}, nil
	}
	return clientMeta{}, errors.New("no such client")
}

// A client metadata document can advertise several authentication methods.
// WebApps offers only "none" with PKCE. The older singular field is a
// preference when the supported list is present (MCP SEP-3149).
func supportsPublicAuth(method, supported json.RawMessage) bool {
	var preference string
	if method != nil && (json.Unmarshal(method, &preference) != nil || preference == "") {
		return false
	}
	if supported == nil {
		return method == nil || preference == "none"
	}
	var methods []string
	return json.Unmarshal(supported, &methods) == nil && !slices.Contains(methods, "") && slices.Contains(methods, "none")
}

func (rm *remote) documentClient(ctx context.Context, id string) (clientMeta, error) {
	rm.mu.Lock()
	if e, ok := rm.oauth.documents[id]; ok && time.Now().Before(e.until) {
		rm.mu.Unlock()
		return e.client, nil
	}
	fetch := rm.oauth.fetch
	rm.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", id, nil)
	if err != nil {
		return clientMeta{}, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := fetch.Do(req)
	if err != nil {
		return clientMeta{}, fmt.Errorf("its metadata document: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(res.Body, metadataLimit+1))
	if err != nil || res.StatusCode != 200 || len(b) > metadataLimit {
		return clientMeta{}, fmt.Errorf("its metadata document: %d, %d bytes", res.StatusCode, len(b))
	}
	var doc struct {
		ClientID     string          `json:"client_id"`
		ClientName   string          `json:"client_name"`
		RedirectURIs []string        `json:"redirect_uris"`
		AuthMethod   json.RawMessage `json:"token_endpoint_auth_method"`
		AuthMethods  json.RawMessage `json:"token_endpoint_auth_methods_supported"`
		Secret       json.RawMessage `json:"client_secret"`
		SecretExpiry json.RawMessage `json:"client_secret_expires_at"`
	}
	if err := jsonutil.DecodeObject(b, &doc, "client_id", "redirect_uris", "client_secret", "client_secret_expires_at",
		"token_endpoint_auth_method", "token_endpoint_auth_methods_supported"); err != nil {
		return clientMeta{}, fmt.Errorf("its metadata document: %w", err)
	}
	// The document is the client's own only if it names itself by the
	// address it is at; a public client (none), as this server has no other.
	name := cleanName(doc.ClientName)
	if doc.ClientID != id || name == "" || doc.Secret != nil || doc.SecretExpiry != nil ||
		len(doc.RedirectURIs) == 0 || len(doc.RedirectURIs) > 10 || !supportsPublicAuth(doc.AuthMethod, doc.AuthMethods) {
		return clientMeta{}, errors.New("its metadata document doesn't describe it as a client here can be")
	}
	for _, r := range doc.RedirectURIs {
		if redirectKey(r) == "" {
			return clientMeta{}, errors.New("its metadata document has an invalid return address")
		}
	}
	c := clientMeta{id: id, name: name, redirects: doc.RedirectURIs}
	rm.mu.Lock()
	if len(rm.oauth.documents) >= maxClients {
		for k, e := range rm.oauth.documents {
			if time.Now().After(e.until) {
				delete(rm.oauth.documents, k)
			}
		}
	}
	if len(rm.oauth.documents) < maxClients {
		rm.oauth.documents[id] = documentEntry{client: c, until: time.Now().Add(metadataAge)}
	}
	rm.mu.Unlock()
	return c, nil
}

// connectOpenLocked: a connection open now, no chat signed in with it yet.
func (rm *remote) connectOpenLocked() *connectWindow {
	c := rm.oauth.connect
	if c == nil || c.signed || time.Now().After(c.until) {
		return nil
	}
	return c
}

// ---------------------------------------------------------------- serving ---

// serveOAuth serves the connector's OAuth and its MCP by token; false for a
// path that isn't theirs.
func (rm *remote) serveOAuth(w http.ResponseWriter, r *http.Request, name string) bool {
	switch p := r.URL.Path; p {
	case prmPath, prmPath + oauthResource:
		auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource: resourceOf(name), AuthorizationServers: []string{issuerOf(name)}, ScopesSupported: []string{oauthScope},
			BearerMethodsSupported: []string{"header"}, ResourceName: "WebApps",
		}).ServeHTTP(w, r)
	case asMetaPath:
		rm.serveASMetadata(w, r, name)
	case authorizePath:
		rm.serveAuthorize(w, r, name)
	case tokenPath:
		rm.serveTokenEndpoint(w, r, name)
	case registerPath:
		rm.serveRegister(w, r)
	case revokePath:
		rm.serveRevoke(w, r)
	case oauthResource:
		rm.serveTokenMCP(w, r, name)
	default:
		return false
	}
	return true
}

// methodAllowed says whether r is method's, having answered any other. A
// client in a browser may read these answers too: they carry nothing a cookie
// gives, so any origin may.
func methodAllowed(w http.ResponseWriter, r *http.Request, method string) bool {
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Allow-Methods", method+", OPTIONS")
	h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization, MCP-Protocol-Version")
	switch r.Method {
	case method:
		return true
	case http.MethodOptions:
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
	return false
}

func (rm *remote) serveASMetadata(w http.ResponseWriter, r *http.Request, name string) {
	if !methodAllowed(w, r, http.MethodGet) {
		return
	}
	iss := issuerOf(name)
	writeJSON(w, 200, map[string]any{
		"issuer":                                         iss,
		"authorization_endpoint":                         iss + authorizePath,
		"token_endpoint":                                 iss + tokenPath,
		"registration_endpoint":                          iss + registerPath,
		"revocation_endpoint":                            iss + revokePath,
		"response_types_supported":                       []string{"code"},
		"response_modes_supported":                       []string{"query"},
		"grant_types_supported":                          []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_methods_supported":          []string{"none"},
		"revocation_endpoint_auth_methods_supported":     []string{"none"},
		"code_challenge_methods_supported":               []string{"S256"},
		"scopes_supported":                               []string{oauthScope},
		"client_id_metadata_document_supported":          true,
		"authorization_response_iss_parameter_supported": true,
	})
}

// oauthError answers as RFC 6749 5.2 says, never cached.
func oauthError(w http.ResponseWriter, status int, code, description string) {
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, status, oauthProblem(code, description))
}

func oauthProblem(code, description string) map[string]string {
	return map[string]string{"error": code, "error_description": description}
}

// singleValued: no parameter given more than once (OAuth 2.1 3.1, 3.2).
func singleValued(v url.Values) bool {
	for _, vs := range v {
		if len(vs) > 1 {
			return false
		}
	}
	return true
}

func formOf(w http.ResponseWriter, r *http.Request) (url.Values, bool) {
	mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mt != "application/x-www-form-urlencoded" {
		return nil, false
	}
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if err := r.ParseForm(); err != nil || !singleValued(r.PostForm) || len(r.URL.RawQuery) > 0 {
		return nil, false
	}
	return r.PostForm, true
}

// ---------------------------------------------------------- sign-in page ---

var signInPage = template.Must(template.New("sign-in").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>Sign a chat in to WebApps</title>
<style>{{.Style}}</style></head><body><main>
<h1>Sign a chat in to WebApps</h1>
{{if .Problem}}<p class="problem" role="alert">{{.Problem}}</p>{{end}}
{{if .Request}}
<p><strong>{{.Client}}</strong> asks to make and change apps in WebApps. Signed in, it goes back to <strong>{{.Back}}</strong>.</p>
<form method="post" action="` + authorizePath + `">
<input type="hidden" name="request" value="{{.Request}}">
<label for="code">The code WebApps shows (Settings, AI chats, Connect a chat)</label>
<input id="code" name="code" inputmode="numeric" autocomplete="one-time-code" maxlength="7" placeholder="000 000" autofocus>
<div class="actions"><button name="action" value="allow" class="primary">Sign in</button>
<button name="action" value="deny">Don't sign in</button></div>
</form>{{end}}
</main></body></html>`))

const signInStyle = `body{margin:0;font:16px/1.5 system-ui,sans-serif;color:#1d1d1f;background:#fbfbfd}main{max-width:28rem;margin:10vh auto;padding:0 1rem}h1{font-size:1.3rem}label{display:block;margin:1rem 0 .4rem;color:#555;font-size:.9rem}input{font:inherit;font-size:1.4rem;letter-spacing:.15em;padding:.5rem .7rem;width:9rem;border:1px solid #bbb;border-radius:8px}.actions{margin-top:1.2rem;display:flex;gap:.6rem}button{font:inherit;padding:.55rem 1rem;border-radius:8px;border:1px solid #bbb;background:#fff}button.primary{background:#1d1d1f;color:#fff;border-color:#1d1d1f}.problem{color:#b3261e}@media(prefers-color-scheme:dark){body{background:#17181b;color:#ececf1}button{background:#25262b;color:#ececf1}button.primary{background:#ececf1;color:#17181b}}`

// showSignIn writes the page: no script, its one style by hash, posting only
// to itself and going on only to the chat's address; never in a frame.
func showSignIn(w http.ResponseWriter, status int, back string, data map[string]any) {
	sum := sha256.Sum256([]byte(signInStyle))
	formAction := "'self'"
	if u, err := url.Parse(back); err == nil && u.Host != "" {
		formAction += " " + u.Scheme + "://" + u.Host // the redirect after the post goes there
	}
	h := w.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'sha256-"+base64.StdEncoding.EncodeToString(sum[:])+
		"'; form-action "+formAction+"; frame-ancestors 'none'; base-uri 'none'")
	// Keep the Origin on the browser's form POST without disclosing
	// the authorization request in a referrer.
	h.Set("Referrer-Policy", "strict-origin")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	data["Style"] = template.CSS(signInStyle)
	if err := signInPage.Execute(w, data); err != nil {
		slog.Warn("sign-in page", "err", err)
	}
}

// returnTo sends the browser back to the chat with params (RFC 6749 4.1.2,
// with iss of RFC 9207).
func returnTo(w http.ResponseWriter, r *http.Request, redirect, state, iss string, params url.Values) {
	params.Set("iss", iss)
	if state != "" {
		params.Set("state", state)
	}
	sep := "?"
	if strings.Contains(redirect, "?") {
		sep = "&"
	}
	http.Redirect(w, r, redirect+sep+params.Encode(), http.StatusSeeOther)
}

func (rm *remote) serveAuthorize(w http.ResponseWriter, r *http.Request, name string) {
	switch r.Method {
	case http.MethodGet:
		rm.authorizeRequest(w, r, name)
	case http.MethodPost:
		rm.authorizeAnswer(w, r, name)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

// authorizeRequest is a chat's request (OAuth 2.1 4.1.1): an unknown client or
// a return address it didn't give is shown here, never followed (4.1.2.1);
// any other fault goes back to the chat.
func (rm *remote) authorizeRequest(w http.ResponseWriter, r *http.Request, name string) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || !singleValued(q) {
		showSignIn(w, 400, "", map[string]any{"Problem": "This sign-in request is malformed. Connect again from the chat."})
		return
	}
	clientID := q.Get("client_id")
	client, err := rm.clientOf(r.Context(), clientID)
	if err != nil {
		problem := "This chat isn't registered here. Connect again from the chat, with a connection open in WebApps."
		if documentID(clientID) {
			problem = "WebApps couldn’t verify this chat’s sign-in details. Try connecting again from the chat."
		}
		showSignIn(w, 400, "", map[string]any{"Problem": problem})
		return
	}
	redirect := q.Get("redirect_uri")
	key := redirectKey(redirect)
	if key == "" || !slices.ContainsFunc(client.redirects, func(s string) bool { return redirectKey(s) == key }) {
		showSignIn(w, 400, "", map[string]any{"Problem": "The chat's return address isn't one it registered, so this sign-in can't go on."})
		return
	}
	iss, state := issuerOf(name), q.Get("state")
	back := func(code, desc string) {
		returnTo(w, r, redirect, state, iss, url.Values{"error": {code}, "error_description": {desc}})
	}
	switch {
	case q.Get("response_type") != "code":
		back("unsupported_response_type", "only the authorization code")
		return
	case q.Get("code_challenge_method") != "S256" || !challengeOK(q.Get("code_challenge")):
		back("invalid_request", "PKCE with S256 is required")
		return
	case q.Has("resource") && !sameResource(q.Get("resource"), name):
		back("invalid_target", "the resource is "+resourceOf(name))
		return
	case !scopeOK(q.Get("scope")):
		back("invalid_scope", "the scope is "+oauthScope)
		return
	}
	id := randID()
	now := time.Now()
	rm.mu.Lock()
	for k, a := range rm.oauth.requests {
		if now.After(a.until) {
			delete(rm.oauth.requests, k)
		}
	}
	full := len(rm.oauth.requests) >= maxRequests
	if !full {
		rm.oauth.requests[id] = &authRequest{client: client, redirect: redirect, challenge: q.Get("code_challenge"),
			state: state, until: now.Add(authRequestAge)}
	}
	rm.mu.Unlock()
	if full {
		back("temporarily_unavailable", "too many sign-ins at once")
		return
	}
	showSignIn(w, 200, redirect, signInData(id, client, redirect, ""))
}

func signInData(id string, c clientMeta, redirect, problem string) map[string]any {
	who := c.name
	if who == "" {
		who = "A chat"
	}
	back := redirect
	if u, err := url.Parse(redirect); err == nil {
		back = u.Host // where it goes, as the specification asks a page to show
	}
	d := map[string]any{"Request": id, "Client": who, "Back": back}
	if problem != "" {
		d["Problem"] = problem
	}
	return d
}

// authorizeAnswer is the person's answer on the page: the code WebApps shows,
// while a connection is open there. The post must come from the page itself.
func (rm *remote) authorizeAnswer(w http.ResponseWriter, r *http.Request, name string) {
	iss := issuerOf(name)
	// Fetch Metadata may stand in for a missing Origin. Neither may
	// contradict the other, nor may either have multiple values.
	origins, sites := r.Header.Values("Origin"), r.Header.Values("Sec-Fetch-Site")
	if len(origins)+len(sites) == 0 ||
		len(origins) > 0 && !slices.Equal(origins, []string{iss}) ||
		len(sites) > 0 && !slices.Equal(sites, []string{"same-origin"}) {
		showSignIn(w, 403, "", map[string]any{"Problem": "This answer didn't come from the sign-in page."})
		return
	}
	form, ok := formOf(w, r)
	if !ok {
		showSignIn(w, 400, "", map[string]any{"Problem": "This answer is malformed."})
		return
	}
	rm.mu.Lock()
	req := rm.oauth.requests[form.Get("request")]
	if req == nil || time.Now().After(req.until) {
		rm.mu.Unlock()
		showSignIn(w, 400, "", map[string]any{"Problem": "This sign-in has expired. Connect again from the chat."})
		return
	}
	if form.Get("action") != "allow" {
		delete(rm.oauth.requests, form.Get("request"))
		rm.mu.Unlock()
		returnTo(w, r, req.redirect, req.state, iss, url.Values{"error": {"access_denied"}, "error_description": {"the person didn't sign it in"}})
		return
	}
	c := rm.connectOpenLocked()
	switch {
	case c == nil:
		rm.mu.Unlock()
		showSignIn(w, 403, req.redirect, signInData(form.Get("request"), req.client, req.redirect,
			"No connection is open in WebApps. Open Settings, AI chats, Connect a chat, then enter its code here."))
		return
	case !sameCode(form.Get("code"), c.code):
		c.tries++
		problem := "That isn't the code WebApps shows."
		if c.tries >= connectTries {
			rm.oauth.connect = nil
			rm.changedLocked()
			problem = "That isn't the code WebApps shows, too many times: this connection is closed. Open a new one in WebApps."
		}
		rm.mu.Unlock()
		showSignIn(w, 403, req.redirect, signInData(form.Get("request"), req.client, req.redirect, problem))
		return
	}
	code := newToken()
	label := c.label
	if label == "" {
		label = req.client.name
	}
	if label == "" {
		label = "AI chat"
	}
	rm.oauth.codes[hashOf(code)] = &authCode{client: req.client.id, redirect: req.redirect, challenge: req.challenge,
		label: label, manage: slices.Clone(c.manage), create: c.create, until: time.Now().Add(authCodeAge)}
	c.signed = true
	delete(rm.oauth.requests, form.Get("request"))
	rm.changedLocked()
	rm.mu.Unlock()
	returnTo(w, r, req.redirect, req.state, iss, url.Values{"code": {code}})
}

// ---------------------------------------------------------------- tokens ---

// Never silently treat credentials for an unsupported method as a public request.
func hasClientCredentials(r *http.Request, form url.Values) bool {
	return len(r.Header.Values("Authorization")) != 0 || form.Has("client_secret") ||
		form.Has("client_assertion") || form.Has("client_assertion_type")
}

func (rm *remote) serveTokenEndpoint(w http.ResponseWriter, r *http.Request, name string) {
	if !methodAllowed(w, r, http.MethodPost) {
		return
	}
	form, ok := formOf(w, r)
	switch {
	case !ok:
		oauthError(w, 400, "invalid_request", "a form, each parameter once")
		return
	case hasClientCredentials(r, form):
		oauthError(w, 401, "invalid_client", "clients here are public: none is the method")
		return
	case form.Get("client_id") == "":
		oauthError(w, 401, "invalid_client", "client_id is required")
		return
	case form.Has("resource") && !sameResource(form.Get("resource"), name):
		oauthError(w, 400, "invalid_target", "the resource is "+resourceOf(name))
		return
	}
	w.Header().Set("Pragma", "no-cache")
	lockedReply(w, &rm.mu, func() (int, any) {
		switch form.Get("grant_type") {
		case "authorization_code":
			return rm.redeemCodeLocked(form)
		case "refresh_token":
			return rm.refreshLocked(form)
		default:
			return 400, oauthProblem("unsupported_grant_type", "authorization_code or refresh_token")
		}
	})
}

// The tag binds a random token to the grant that issued it (RFC 9700
// §4.14.2). This lets us recognize replay after any number of rotations
// without storing a growing list of hashes. Only the active hash can grant
// access. The domain prefix separates this use of the persistent shell key.
func (rm *remote) refreshTag(chat, nonce string) string {
	m := hmac.New(sha256.New, []byte(rm.s.token))
	m.Write([]byte("oauth-refresh:" + chat + ":" + nonce))
	return hex.EncodeToString(m.Sum(nil))
}

// refreshGrantLocked also accepts the hashes stored by earlier versions.
func (rm *remote) refreshGrantLocked(token string) (grant *Assistant, reused bool) {
	h := hashOf(token)
	const digits = sha256.Size * 2
	for _, a := range rm.assistants {
		if a.ClientID == "" {
			continue
		}
		if hmac.Equal([]byte(a.Refresh), []byte(h)) {
			return a, false
		}
		if hmac.Equal([]byte(a.Rotated), []byte(h)) ||
			len(token) == 2*digits && hmac.Equal([]byte(token[digits:]), []byte(rm.refreshTag(a.ID, token[:digits]))) {
			return a, true
		}
	}
	return nil, false
}

// issueLocked gives a chat a new access token and a new refresh token,
// rotating its last one out.
func (rm *remote) issueLocked(a *Assistant) (access, refresh string) {
	now := time.Now()
	for h, t := range rm.oauth.access {
		if now.After(t.until) {
			delete(rm.oauth.access, h)
		}
	}
	access, refresh = newToken(), newToken()
	refresh += rm.refreshTag(a.ID, refresh)
	rm.oauth.access[hashOf(access)] = accessToken{chat: a.ID, until: now.Add(accessAge)}
	a.Rotated, a.Refresh, a.RefreshUntil = a.Refresh, hashOf(refresh), now.Add(refreshAge)
	return access, refresh
}

func tokenAnswer(access, refresh string) map[string]any {
	return map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(accessAge.Seconds()),
		"refresh_token": refresh, "scope": oauthScope}
}

func (rm *remote) redeemCodeLocked(form url.Values) (int, any) {
	now := time.Now()
	for h, c := range rm.oauth.codes {
		if now.After(c.until.Add(time.Hour)) { // kept past its life a while, to see it used twice
			delete(rm.oauth.codes, h)
		}
	}
	c := rm.oauth.codes[hashOf(form.Get("code"))]
	switch {
	case c == nil || now.After(c.until):
		return 400, oauthProblem("invalid_grant", "no such code, or it expired")
	case c.chat != "":
		// Used again: whoever has it isn't to be trusted, so the sign-in it
		// gave ends (OAuth 2.1 4.1.3).
		rm.endChatLocked(c.chat)
		return 400, oauthProblem("invalid_grant", "this code was used already")
	case c.client != form.Get("client_id") || c.redirect != form.Get("redirect_uri"):
		return 400, oauthProblem("invalid_grant", "the code was given to another client or return address")
	case !verifierMatches(form.Get("code_verifier"), c.challenge):
		return 400, oauthProblem("invalid_grant", "the code verifier doesn't match")
	}
	a := &Assistant{ID: randID()[:16], Label: c.label, ClientID: c.client, Added: now, Approved: true,
		Manage: slices.Clone(c.manage), Create: c.create, Version: 1}
	access, refresh := rm.issueLocked(a)
	rm.assistants[a.ID] = a
	c.chat = a.ID
	if err := rm.saveLocked(); err != nil {
		delete(rm.assistants, a.ID)
		delete(rm.oauth.access, hashOf(access))
		return 500, oauthProblem("server_error", "couldn't keep the sign-in")
	}
	return 200, tokenAnswer(access, refresh)
}

func (rm *remote) refreshLocked(form url.Values) (int, any) {
	a, reused := rm.refreshGrantLocked(form.Get("refresh_token"))
	switch {
	case a == nil:
		return 400, oauthProblem("invalid_grant", "no such refresh token")
	case a.ClientID != form.Get("client_id"):
		return 400, oauthProblem("invalid_grant", "the refresh token was given to another client")
	case reused:
		// A refresh token rotated out, shown again: one of the two holders
		// isn't the chat, so its sign-in ends (RFC 9700 4.14.2).
		rm.endChatLocked(a.ID)
		return 400, oauthProblem("invalid_grant", "this refresh token was used already")
	case time.Now().After(a.RefreshUntil):
		return 400, oauthProblem("invalid_grant", "the refresh token expired: sign in again")
	case !scopeOK(form.Get("scope")):
		return 400, oauthProblem("invalid_scope", "the scope is "+oauthScope)
	}
	before := *a
	access, refresh := rm.issueLocked(a)
	if err := rm.saveLocked(); err != nil {
		a.Refresh, a.Rotated, a.RefreshUntil = before.Refresh, before.Rotated, before.RefreshUntil
		delete(rm.oauth.access, hashOf(access))
		return 500, oauthProblem("server_error", "couldn't keep the new token")
	}
	return 200, tokenAnswer(access, refresh)
}

// endChatLocked ends a chat's sign-in: it, its tokens and its MCP go.
func (rm *remote) endChatLocked(id string) {
	if rm.assistants[id] == nil {
		return
	}
	if err := rm.removeChatLocked(id); err != nil {
		slog.Warn("AI chats", "err", err)
	}
}

func (rm *remote) removeChatLocked(chat string) error {
	delete(rm.assistants, chat)
	delete(rm.aiServers, chat)
	delete(rm.aiMCP, chat)
	for h, t := range rm.oauth.access {
		if t.chat == chat {
			delete(rm.oauth.access, h)
		}
	}
	if err := rm.saveLocked(); err != nil {
		rm.revokedLocked()
		return err
	}
	return nil
}

// serveRevoke: RFC 7009. A refresh token ends the chat's sign-in; an access
// token goes alone. Unknown tokens are answered as revoked ones are.
func (rm *remote) serveRevoke(w http.ResponseWriter, r *http.Request) {
	if !methodAllowed(w, r, http.MethodPost) {
		return
	}
	form, ok := formOf(w, r)
	if !ok || form.Get("token") == "" {
		oauthError(w, 400, "invalid_request", "a form with token")
		return
	}
	if hasClientCredentials(r, form) {
		oauthError(w, 401, "invalid_client", "clients here are public: none is the method")
		return
	}
	h := hashOf(form.Get("token"))
	client := form.Get("client_id")
	w.Header().Set("Pragma", "no-cache")
	lockedReply(w, &rm.mu, func() (int, any) {
		if t, ok := rm.oauth.access[h]; ok {
			if a := rm.assistants[t.chat]; a == nil || a.ClientID != client {
				return 400, oauthProblem("unauthorized_client", "the token was given to another client")
			}
			delete(rm.oauth.access, h)
		}
		if a, _ := rm.refreshGrantLocked(form.Get("token")); a != nil {
			if a.ClientID != client {
				return 400, oauthProblem("unauthorized_client", "the token was given to another client")
			}
			rm.endChatLocked(a.ID)
		}
		return 200, nil
	})
}

// serveRegister: RFC 7591, while a connection is open in WebApps (none is
// needed for a chat with a metadata document). Every client is public: the
// method is none, whatever was asked (3.2.1 lets a server say what it gives).
func (rm *remote) serveRegister(w http.ResponseWriter, r *http.Request) {
	if !methodAllowed(w, r, http.MethodPost) {
		return
	}
	if mt, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mt != "application/json" {
		oauthError(w, 400, "invalid_client_metadata", "JSON, as RFC 7591 sends it")
		return
	}
	var meta struct {
		RedirectURIs  []string `json:"redirect_uris"`
		ClientName    string   `json:"client_name"`
		GrantTypes    []string `json:"grant_types"`
		ResponseTypes []string `json:"response_types"`
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 16<<10))
	if err != nil || jsonutil.DecodeObject(body, &meta, "redirect_uris", "client_name", "grant_types", "response_types") != nil {
		oauthError(w, 400, "invalid_client_metadata", "unreadable")
		return
	}
	if len(meta.RedirectURIs) == 0 || len(meta.RedirectURIs) > 10 {
		oauthError(w, 400, "invalid_redirect_uri", "one to ten return addresses")
		return
	}
	for _, u := range meta.RedirectURIs {
		if redirectKey(u) == "" {
			oauthError(w, 400, "invalid_redirect_uri", "https, or http to this device's loopback")
			return
		}
	}
	if len(meta.GrantTypes) == 0 {
		meta.GrantTypes = []string{"authorization_code"}
	}
	for _, g := range meta.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			oauthError(w, 400, "invalid_client_metadata", "grant types: authorization_code, refresh_token")
			return
		}
	}
	if len(meta.ResponseTypes) == 0 {
		meta.ResponseTypes = []string{"code"}
	}
	if !slices.Contains(meta.GrantTypes, "authorization_code") || !slices.Equal(meta.ResponseTypes, []string{"code"}) {
		oauthError(w, 400, "invalid_client_metadata", "response type: code")
		return
	}
	now := time.Now()
	c := &oauthClient{ID: randID(), Name: cleanName(meta.ClientName), Redirects: meta.RedirectURIs, Added: now}
	w.Header().Set("Pragma", "no-cache")
	lockedReply(w, &rm.mu, func() (int, any) {
		if rm.connectOpenLocked() == nil {
			return 403, oauthProblem("access_denied", "No connection is open in WebApps: open Settings, AI chats, Connect a chat, then add this connector again.")
		}
		rm.pruneClientsLocked(now)
		if len(rm.clients) >= maxClients {
			return 503, oauthProblem("temporarily_unavailable", "too many registered clients")
		}
		rm.clients[c.ID] = c
		if err := rm.saveLocked(); err != nil {
			delete(rm.clients, c.ID)
			return 500, oauthProblem("server_error", "couldn't keep the registration")
		}
		return 201, map[string]any{"client_id": c.ID, "client_id_issued_at": now.Unix(), "client_name": c.Name,
			"redirect_uris": c.Redirects, "grant_types": meta.GrantTypes, "response_types": meta.ResponseTypes,
			"token_endpoint_auth_method": "none"}
	})
}

// pruneClientsLocked lets go of registered clients no chat signed in with,
// once a connection's life has passed.
func (rm *remote) pruneClientsLocked(now time.Time) {
	used := map[string]bool{}
	for _, a := range rm.assistants {
		used[a.ClientID] = true
	}
	for id, c := range rm.clients {
		if !used[id] && now.Sub(c.Added) > connectLife+authRequestAge {
			delete(rm.clients, id)
		}
	}
}

// serveTokenMCP is the MCP server for a chat signed in: its token in the
// Authorization header (RFC 6750 2.1; never in the address), for this server
// alone, or 401 with where to sign in (RFC 9728 5.1).
func (rm *remote) serveTokenMCP(w http.ResponseWriter, r *http.Request, name string) {
	verify := func(_ context.Context, token string, _ *http.Request) (*auth.TokenInfo, error) {
		rm.mu.Lock()
		defer rm.mu.Unlock()
		t, ok := rm.oauth.access[hashOf(token)]
		if !ok || time.Now().After(t.until) || rm.assistants[t.chat] == nil {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{Scopes: []string{oauthScope}, Expiration: t.until, UserID: t.chat}, nil
	}
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := auth.TokenInfoFromContext(r.Context()).UserID
		if !rm.dispatchChat(w, r, id) {
			http.Error(w, "signed out", http.StatusUnauthorized)
			return
		}
	})
	auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{
		ResourceMetadataURL: issuerOf(name) + prmPath + oauthResource, Scopes: []string{oauthScope},
	})(next).ServeHTTP(w, r)
}

// ------------------------------------------------------- the person's API ---

// connectView is an open connection as the person's page shows it.
func (rm *remote) connectViewLocked() map[string]any {
	c := rm.oauth.connect
	if c == nil || time.Now().After(c.until.Add(time.Minute)) || rm.conn == "" {
		return nil
	}
	v := map[string]any{"url": resourceOf(rm.conn), "until": c.until, "signed": c.signed}
	if !c.signed && time.Now().Before(c.until) {
		v["code"] = c.code
	}
	return v
}

func (s *shell) connectRoutes(mux *http.ServeMux, joined func(http.HandlerFunc) http.HandlerFunc) {
	// A connection: for five minutes, a chat signs in with its code, once,
	// and gets the permissions given here.
	mux.HandleFunc("POST /shell/remote/assistants/connect", joined(func(w http.ResponseWriter, r *http.Request) {
		rm := s.remote
		if conf, _ := rm.confNow(); conf.Zone == "" && conf.Wrap == "" {
			writeJSON(w, 409, map[string]any{"error": "no zone for random names: webapps-shell remote join -zone DOMAIN"})
			return
		}
		var body struct {
			Label         string            `json:"label"`
			Manage        []string          `json:"manage"`
			Create        bool              `json:"create"`
			Installations map[string]string `json:"installations"`
		}
		if !readObject(w, r, 1<<16, &body) {
			return
		}
		// Hold the installation read lock until publication. A replacement
		// then sees and cancels this exact window before it releases the ID.
		lockedReply(w, revMu.RLocker(), func() (int, any) {
			managed, err := s.selectedApps(body.Manage)
			if err != nil {
				return 400, err
			}
			for _, id := range managed {
				if gen := metaOf(s.data, id).Installation; gen == "unavailable" || gen != body.Installations[id] {
					return 409, errors.New("the app has changed")
				}
			}
			rm.mu.Lock()
			defer rm.mu.Unlock()
			if err := rm.ensureConnectorLocked(); err != nil {
				return 500, err
			}
			rm.oauth.connect = &connectWindow{code: sixDigits(), until: time.Now().Add(connectLife), label: oneLine(cleanName(body.Label), 40),
				manage: managed, create: body.Create}
			rm.changedLocked()
			return 200, rm.connectViewLocked()
		})
	}))
	mux.HandleFunc("DELETE /shell/remote/assistants/connect", joined(func(w http.ResponseWriter, _ *http.Request) {
		rm := s.remote
		rm.mu.Lock()
		rm.oauth.connect = nil
		rm.changedLocked()
		rm.mu.Unlock()
		w.WriteHeader(204)
	}))
}
