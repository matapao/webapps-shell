package shell

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/matapao/indre/transport"
)

// A hub administrator can read every subject, including enrollment replies.
// Use a public room whose outer TLS ends at the data edge: only room sealing
// can hide that conversation. Device TLS and the connector pin are independent.
func TestHubPrivacy(t *testing.T) {
	h := newOperatorHub(t)
	tap := h.connect(t, "tap")
	sub, err := tap.SubscribeSync(">")
	checkHubOperation(t, err)
	checkHubOperation(t, tap.FlushTimeout(5*time.Second))

	r := newRemoteOn(t, h, "h1testhost", RemoteConf{Own: true, Control: true})
	secrets := map[string]string{
		"tool": "deploy_app", "app code": "made over the control channel",
		"device cookie header": "__Host-", "token header": "Bearer ",
		"verifier field": "code_verifier", "token field": "refresh_token",
	}
	r.pairSealed(t, secrets)
	r.privateChat(t, h, secrets)
	secrets["room message"] = randID()
	secrets["room key"] = r.publicRoom(t, secrets["room message"])

	// A barrier on this subscription bounds the capture after all the clients
	// received their replies. Test complete streams, even at NATS chunk splits.
	checkHubOperation(t, tap.Publish("test.barrier", nil))
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	streams := map[string][]byte{}
	for {
		msg, err := sub.NextMsgWithContext(ctx)
		checkHubOperation(t, err)
		if msg.Subject == "test.barrier" {
			break
		}
		streams[msg.Subject] = append(streams[msg.Subject], msg.Data...)
	}
	dropped, err := sub.Dropped()
	checkHubOperation(t, err)
	if dropped != 0 {
		t.Fatalf("tap dropped %d messages", dropped)
	}
	// Positive controls: both channels carried data and a sealed message
	// actually passed the public edge in the clear as a CloudEvent.
	seen := map[string]bool{"control": false, "tunnel": false, "room": false}
	for subject, b := range streams {
		if channel, _, ok := strings.Cut(subject, "."); ok && strings.HasSuffix(subject, ".up") && len(b) > 0 {
			seen[channel] = true
		}
		if bytes.Contains(b, []byte("webapps.room.message")) && bytes.Contains(b, []byte(`"sealed"`)) {
			seen["room"] = true
		}
		for label, secret := range secrets {
			if secret == "" {
				t.Fatalf("empty %s in fixture", label)
			}
			if strings.Contains(subject, secret) || bytes.Contains(b, []byte(secret)) {
				t.Fatalf("hub saw %s", label)
			}
		}
	}
	for kind, ok := range seen {
		if !ok {
			t.Errorf("tap missed %s traffic", kind)
		}
	}
}

func (r *remoteEnv) pairSealed(t *testing.T, secrets map[string]string) {
	t.Helper()
	code, link := r.code()
	u, err := url.Parse(link)
	checkHubOperation(t, err)
	fragment, err := url.ParseQuery(u.Fragment)
	checkHubOperation(t, err)
	der, err := base64.RawURLEncoding.DecodeString(fragment.Get("r"))
	checkHubOperation(t, err)
	root, err := x509.ParseCertificate(der)
	checkHubOperation(t, err)
	if !root.Equal(r.s.remote.own.root) || fragment.Get("n") != "https://"+r.homeHost+pairPath+"?code="+code {
		t.Fatal("wrong root or pairing link")
	}
	if status, _, _ := r.at(u.Host, "GET", u.RequestURI(), "", nil); status != 200 {
		t.Fatalf("trust page: %d", status)
	}
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "https://"+r.homeHost+"/", nil)
	if res, err := r.device.Do(req); err == nil {
		_ = res.Body.Close()
		t.Fatal("trusted a sealed home before installing its root")
	} else if !errors.As(err, new(x509.UnknownAuthorityError)) {
		t.Fatalf("expected unknown root: %v", err)
	}
	// Only this device trusts the root. The chat and public edge never do.
	tr, ok := r.device.Transport.(*http.Transport)
	if !ok {
		t.Fatal("missing device transport")
	}
	tr = tr.Clone()
	tr.TLSClientConfig.RootCAs = tr.TLSClientConfig.RootCAs.Clone()
	tr.TLSClientConfig.RootCAs.AddCert(root)
	r.device.Transport = tr
	t.Cleanup(tr.CloseIdleConnections)
	if status := r.pair(code); status != http.StatusSeeOther {
		t.Fatalf("pair: %d", status)
	}
	r.approve()
	app := r.open("demo")
	conf, _ := r.s.remote.confNow()
	if host, ok := transport.SealedHostOf(app, conf.Zone); !ok || host != conf.Host {
		t.Fatal("app did not open on its own sealed name")
	}
	if status, _, _ := r.at(app, "GET", "/apps/demo/", "", nil); status != 200 {
		t.Fatalf("app: %d", status)
	}
	secrets["pairing code"] = code
	secrets["seat token"] = strings.TrimPrefix(r.seat()["Authorization"], "Bearer ")
	for _, host := range []string{r.homeHost, app} {
		cookies := r.device.Jar.Cookies(&url.URL{Scheme: "https", Host: host, Path: "/"})
		if len(cookies) == 0 {
			t.Fatal("missing device cookie")
		}
		for _, cookie := range cookies {
			secrets["cookie for "+host] = cookie.Value
		}
	}
}

func (r *remoteEnv) privateChat(t *testing.T, h *operatorHub, secrets map[string]string) {
	t.Helper()
	res, b := r.do("POST", "/shell/remote/assistants/connect", `{"label":"Chat","create":true}`, nil)
	var got struct{ URL, Code string }
	if res.StatusCode != 200 || json.Unmarshal([]byte(b), &got) != nil {
		t.Fatal("no connection")
	}
	secrets["chat code"] = url.QueryEscape(got.Code)
	// Observe the actual values at the client, before encryption. No values
	// go to a file or failure message.
	base := r.control.Transport
	r.control.Transport = roundTrip(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != tokenPath {
			return base.RoundTrip(req)
		}
		body, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		form, err := url.ParseQuery(string(body))
		if err != nil {
			return nil, err
		}
		secrets["PKCE verifier"] = form.Get("code_verifier")
		req = req.Clone(req.Context())
		req.Body = io.NopCloser(bytes.NewReader(body))
		answer, err := base.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		body, err = io.ReadAll(answer.Body)
		_ = answer.Body.Close()
		if err != nil {
			return nil, err
		}
		var tokens map[string]any
		if err := json.Unmarshal(body, &tokens); err != nil {
			return nil, err
		}
		for _, field := range []string{"access_token", "refresh_token"} {
			secrets[field], _ = tokens[field].(string)
		}
		answer.Body = io.NopCloser(bytes.NewReader(body))
		return answer, nil
	})
	r.deployOverControl(t, got.URL, got.Code)
	r.control.Transport = base
	if secrets["PKCE verifier"] == "" {
		t.Fatal("no token exchange observed")
	}

	// A passive tap alone cannot detect a disabled pin. Keep the connector
	// name but present a different key on the next stream.
	rm := r.s.remote
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	checkHubOperation(t, err)
	conf, _ := rm.confNow()
	wrong, err := connectorKeyFor(key, conf.Host, controlZone)
	checkHubOperation(t, err)
	rm.mu.Lock()
	name, original := rm.conn, rm.connPin.cert
	rm.connPin.cert = wrong.cert
	rm.mu.Unlock()
	defer func() { rm.mu.Lock(); rm.connPin.cert = original; rm.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	c, err := transport.DialControl(ctx, h.connect(t, "control-gateway"), conf.Host, name, "")
	if err == nil {
		_ = c.Close()
		t.Fatal("control edge accepted the wrong key")
	}
	if !strings.Contains(err.Error(), "the host's key") {
		t.Fatalf("expected a pin failure: %v", err)
	}
}

// Node supplies only the two page clients. All services and the public TLS
// hop run in this test process. The proxy supplies the page's browser Origin
// and the test-only dialer and CA without changing the machine's DNS or trust.
func (r *remoteEnv) publicRoom(t *testing.T, marker string) string {
	t.Helper()
	const origin = "https://" + pubName
	ws := httptest.NewServer(&httputil.ReverseProxy{Transport: r.device.Transport, Rewrite: func(p *httputil.ProxyRequest) {
		p.Out.URL.Scheme, p.Out.URL.Host, p.Out.Host = "https", pubName, pubName
		p.Out.Header.Set("Origin", origin)
	}})
	defer ws.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "node", "testdata/room-privacy.mjs")
	args, err := json.Marshal([]string{"ws" + strings.TrimPrefix(ws.URL, "http") + roomsPath, origin + "/apps/other/", marker})
	checkHubOperation(t, err)
	cmd.Stdin = bytes.NewReader(args)
	b, err := cmd.Output()
	if err != nil {
		t.Fatalf("sealed room did not round-trip: %v", err)
	}
	return string(b)
}
