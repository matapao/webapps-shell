package shell

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/matapao/indre/transport"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

// With the control channel, the connector's name is made from a key of its
// own, kept readable by the shell alone; a chat reaches it at the control edge
// alone, with public roots alone, over HTTP/1.1 (a browser shares an HTTP/2
// connection between names, whatever host the first reached), signs in and
// makes an app; the data edge doesn't reach it; read again, the name stays
// while its key does.
func TestControlConnector(t *testing.T) {
	r := newRemoteControl(t)
	res, b := r.do("POST", "/shell/remote/assistants/connect", `{"label":"Claude","create":true}`, nil)
	var got struct{ URL, Code string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil {
		t.Fatalf("a connection: %d %s", res.StatusCode, b)
	}
	u, err := url.Parse(got.URL)
	if err != nil || u.Path != "/mcp" {
		t.Fatalf("the address %q", got.URL)
	}
	name := u.Host
	if host, ok := transport.HostOf(name, controlZone); !ok || host != "h1testhost" {
		t.Fatalf("the connector %q isn't one label under the control zone", name)
	}
	keyFile := filepath.Join(r.s.remote.dir, connectorKeyFile)
	if fi, err := os.Stat(keyFile); err != nil || runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("the connector's key: %v %v", err, fi)
	}
	if ck, err := loadConnectorKey(r.s.remote.dir, "h1testhost", controlZone); err != nil || ck.name != name {
		t.Fatalf("the name isn't its key's: %v", err)
	}

	// Discovery as chats' providers connect, asking for HTTP/2 and given HTTP/1.1.
	get, _ := http.NewRequestWithContext(t.Context(), "GET", "https://"+name+"/.well-known/oauth-protected-resource/mcp", nil)
	meta, err := r.control.Do(get)
	if err != nil {
		t.Fatal(err)
	}
	prm, _ := io.ReadAll(meta.Body)
	_ = meta.Body.Close()
	if meta.StatusCode != 200 || meta.ProtoMajor != 1 || !strings.Contains(string(prm), `"resource":"`+got.URL+`"`) {
		t.Fatalf("the resource's metadata at the control edge: %d %s %s", meta.StatusCode, meta.Proto, prm)
	}

	r.deployOverControl(t, got.URL, got.Code)

	issuer := "https://" + name
	// The data edge serves no name under the control zone.
	req, _ := http.NewRequestWithContext(t.Context(), "GET", issuer+"/.well-known/oauth-protected-resource", nil)
	if res, err := r.device.Do(req); err == nil {
		_ = res.Body.Close()
		t.Fatalf("the data edge served the connector: %d", res.StatusCode)
	}

	// A data edge set up with the control zone by mistake opens a data stream
	// for it: the shell serves its connector on none.
	wrong := r.dataEdge(transport.GatewayConf{Zone: zone, ConnZone: controlZone})
	req, _ = http.NewRequestWithContext(t.Context(), "GET", issuer+"/.well-known/oauth-protected-resource", nil)
	onData, err := wrong.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = onData.Body.Close()
	if onData.StatusCode != 404 {
		t.Fatalf("the connector on a data stream: %d", onData.StatusCode)
	}

	// Read again: the name stays, its key with it; without its key, it's gone,
	// and the next connection makes a new name, with a new key.
	if reopened, err := openRemote(r.s); err != nil || reopened.conn != name || len(reopened.clients) == 0 || len(reopened.assistants) == 0 {
		t.Fatalf("expected the saved connector with its grants after restart: %v", err)
	}
	reject := func() {
		t.Helper()
		if _, err := loadConnectorKey(r.s.remote.dir, "h1testhost", controlZone); err == nil {
			t.Fatal("accepted an unsafe connector key")
		}
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(keyFile, 0o640); err != nil { //nolint:gosec // G302: ensure a group-readable test fixture is rejected.
			t.Fatal(err)
		}
		reject()
		if err := os.Chmod(keyFile, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(keyFile, keyFile+".real"); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(connectorKeyFile+".real", keyFile); err != nil {
			t.Fatal(err)
		}
		reject()
		if err := os.Remove(keyFile); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(keyFile, []byte("broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	reject()
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	reopened, err := openRemote(r.s)
	if err != nil || reopened.conn != "" || len(reopened.clients) != 0 || len(reopened.assistants) != 0 {
		t.Fatalf("connector or OAuth grants survived key loss: %v", err)
	}
}

// A shell enrolled before the control channel is told to join again, rather
// than listening where the hub won't let it.
func TestControlAllowed(t *testing.T) {
	dir := t.TempDir()
	akp, _ := nkeys.CreateAccount()
	ukp, _ := nkeys.CreateUser()
	upub, _ := ukp.PublicKey()
	seed, _ := ukp.Seed()
	write := func(uc *jwt.UserClaims) string {
		tok, err := uc.Encode(akp)
		if err != nil {
			t.Fatal(err)
		}
		creds, _ := jwt.FormatUserConfig(tok, seed)
		f := filepath.Join(dir, "host.creds")
		if err := os.WriteFile(f, creds, 0o600); err != nil {
			t.Fatal(err)
		}
		return f
	}
	if err := controlAllowed(write(hostClaims(upub, "h6h6h6h6")), "h6h6h6h6"); err != nil {
		t.Fatalf("enrolled now: %v", err)
	}
	old := jwt.NewUserClaims(upub)
	old.Sub.Allow.Add("tunnel.h6h6h6h6.open", "tunnel.h6h6h6h6.*.up")
	old.Pub.Allow.Add("tunnel.h6h6h6h6.*.down")
	if err := controlAllowed(write(old), "h6h6h6h6"); err == nil || !strings.Contains(err.Error(), "join the hub again") {
		t.Fatalf("enrolled before: %v", err)
	}
	if err := controlAllowed(write(hostClaims(upub, "h6h6h6h6")), "h7h7h7h7"); err == nil {
		t.Fatal("another host's credentials")
	}
	conf := RemoteConf{Host: "h6h6h6h6", Alternate: true}
	if err := os.Rename(write(hostClaims(upub, conf.Host)), conf.hubFile(dir, "host.creds")); err != nil {
		t.Fatal(err)
	}
	write(old)
	rm := &remote{dir: dir}
	stop := errors.New("accepted credentials")
	take := func(string) (net.Listener, error) { return nil, stop }
	if _, err := rm.listenControl(conf, take); !errors.Is(err, stop) {
		t.Fatalf("ignored active enrollment: %v", err)
	}
	conf.Alternate = false
	if _, err := rm.listenControl(conf, take); err == nil || errors.Is(err, stop) {
		t.Fatalf("accepted inactive enrollment: %v", err)
	}
}

func (r *remoteEnv) controlChat(t *testing.T, endpoint, code, document string) (*mcp.ClientSession, *auth.AuthorizationCodeHandler) {
	t.Helper()
	// A chat signs in, with the MCP SDK's own client, and makes an app.
	issuer := strings.TrimSuffix(endpoint, "/mcp")
	fetch := func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
		get, _ := http.NewRequestWithContext(ctx, "GET", args.URL, nil)
		res, err := r.control.Do(get)
		if err != nil {
			return nil, err
		}
		page, _ := io.ReadAll(res.Body)
		_ = res.Body.Close()
		m := requestID.FindStringSubmatch(string(page))
		if m == nil {
			return nil, errors.New("no sign-in page")
		}
		form := url.Values{"request": {m[1]}, "code": {code}, "action": {"allow"}}
		req, _ := http.NewRequestWithContext(ctx, "POST", issuer+authorizePath, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", issuer)
		res, err = r.control.Do(req)
		if err != nil {
			return nil, err
		}
		_ = res.Body.Close()
		loc, err := url.Parse(res.Header.Get("Location"))
		if res.StatusCode != http.StatusSeeOther || err != nil || loc.Query().Get("iss") != issuer {
			return nil, errors.New("not signed in: " + res.Status)
		}
		q := loc.Query()
		return &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}, nil
	}
	cfg := &auth.AuthorizationCodeHandlerConfig{RedirectURL: chatCallback, Client: r.control, AuthorizationCodeFetcher: fetch, RequestRefreshToken: true}
	if document == "" {
		cfg.DynamicClientRegistrationConfig = &auth.DynamicClientRegistrationConfig{Metadata: &oauthex.ClientRegistrationMetadata{
			ClientName: "A chat", RedirectURIs: []string{chatCallback}, GrantTypes: []string{"authorization_code", "refresh_token"}}}
	} else {
		cfg.ClientIDMetadataDocumentConfig = &auth.ClientIDMetadataDocumentConfig{URL: document}
	}
	h, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		t.Fatal(err)
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "a-chat", Version: "1"}, nil).Connect(t.Context(),
		&mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: r.control, OAuthHandler: h, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatalf("connect at the control edge: %v", err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	// Connect can silently fall back to legacy initialize if discovery fails.
	if v := cs.InitializeResult().ProtocolVersion; v != "2026-07-28" {
		t.Fatalf("control edge negotiated MCP %q, want 2026-07-28", v)
	}
	return cs, h
}

func (r *remoteEnv) deployOverControl(t *testing.T, endpoint, code string) {
	t.Helper()
	cs, _ := r.controlChat(t, endpoint, code, "")
	if text, bad := call(t, cs, "deploy_app", map[string]any{"name": "By control", "files": []any{
		map[string]any{"path": "index.html", "text": "<h1>made over the control channel</h1>"}}}); bad || !strings.Contains(text, "Deployed") {
		t.Fatalf("deploy: %v %s", bad, text)
	}
}

// Run both forms of OAuth sign-in through the control edge. Browser redirects
// stay local. The only simulated response is the client's public document.
func TestControlOAuthLifecycle(t *testing.T) {
	const docURL = "https://chat.example.test/chat.json"
	r := newRemoteControl(t)
	rm := r.s.remote
	rm.mu.Lock()
	rm.oauth.fetch = &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.String() != docURL {
			return nil, errors.New("unknown client")
		}
		// The client prefers signed assertions but supports public code + PKCE too.
		const body = `{"client_id":"` + docURL + `","client_name":"A chat","redirect_uris":["` + chatCallback + `"],
			"token_endpoint_auth_method":"private_key_jwt","token_endpoint_auth_methods_supported":["none","private_key_jwt"],
			"grant_types":["authorization_code","refresh_token"]}`
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	rm.mu.Unlock()
	for _, document := range []string{"", docURL} {
		res, b := r.do("POST", "/shell/remote/assistants/connect", `{}`, nil)
		var got struct{ URL, Code string }
		if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil {
			t.Fatal("connection refused")
		}
		issuer := strings.TrimSuffix(got.URL, oauthResource)
		cs, handler := r.controlChat(t, got.URL, got.Code, document)
		if _, err := cs.ListTools(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if text, bad := call(t, cs, "list_apps", nil); bad || strings.Contains(text, "demo:") {
			t.Fatal("expected a signed-in chat with no apps granted")
		}
		src, err := handler.TokenSource(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		token, err := src.Token()
		if err != nil || token.RefreshToken == "" {
			t.Fatal("no refresh token")
		}
		rm.mu.Lock()
		var id, client string
		for _, a := range rm.assistants {
			id, client = a.ID, a.ClientID
		}
		rm.mu.Unlock()
		if client == "" || (document == docURL) != (client == docURL) {
			t.Fatal("wrong registration method")
		}
		post := func(path string, values url.Values) []byte {
			t.Helper()
			values.Set("client_id", client)
			req, _ := http.NewRequestWithContext(t.Context(), "POST", issuer+path, strings.NewReader(values.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			res, err := r.control.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			if res.StatusCode != 200 {
				t.Fatalf("%s: %d", path, res.StatusCode)
			}
			body, err := io.ReadAll(res.Body)
			if err != nil {
				t.Fatal(err)
			}
			return body
		}
		response := post(tokenPath, url.Values{"grant_type": {"refresh_token"}, "resource": {got.URL}, "refresh_token": {token.RefreshToken}})
		var fresh struct {
			Access  string `json:"access_token"`
			Refresh string `json:"refresh_token"`
		}
		if json.Unmarshal(response, &fresh) != nil || fresh.Access == "" || fresh.Refresh == "" ||
			fresh.Refresh == token.RefreshToken || mcpStatusAt(t, r.control, got.URL, fresh.Access) != 200 {
			t.Fatal("token rotation failed")
		}
		if document == "" {
			post(revokePath, url.Values{"token": {fresh.Refresh}})
		} else if res, _ := r.do("DELETE", "/shell/remote/assistants/"+id, "", nil); res.StatusCode != 204 {
			t.Fatalf("remove chat: %d", res.StatusCode)
		}
		for _, access := range []string{token.AccessToken, fresh.Access} {
			if mcpStatusAt(t, r.control, got.URL, access) != http.StatusUnauthorized {
				t.Fatal("old session survived revocation or removal")
			}
		}
	}
}
