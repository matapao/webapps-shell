package shell

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/resources"
)

// Page grants are exact method/address pairs. Ambiguity must never select
// a destination just because it appeared last in the manifest.
func httpsGrant(app AppInfo, name, method string) (Grant, int) {
	var match Grant
	absent := http.StatusForbidden
	for _, g := range app.HTTPS {
		if g.Name != name {
			continue
		}
		absent = http.StatusMethodNotAllowed
		if !strings.EqualFold(g.Method, method) {
			continue
		}
		if match.URL != "" || method != http.MethodGet && method != http.MethodPost ||
			!strings.HasPrefix(g.URL, "https://") || graph.ValidateAddress(g.URL) != nil {
			return Grant{}, http.StatusForbidden
		}
		g.Method = method
		match = g
	}
	if match.URL == "" {
		return Grant{}, absent
	}
	return match, 0
}

// A channel never holds the page's authorization header. The transport and
// cancellation scope belong exclusively to this instance of this address.
type pageChannel struct {
	grant     Grant
	transport *http.Transport
	lifetime  context.Context
	cancel    context.CancelFunc
}

func newPageChannel(grant Grant) (*pageChannel, error) {
	base, ok := reachTransport.(*http.Transport)
	if !ok {
		return nil, resources.ErrUnavailable
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &pageChannel{grant: grant, transport: base.Clone(), lifetime: ctx, cancel: cancel}, nil
}

func (c *pageChannel) Active() bool { return c.lifetime.Err() == nil }
func (c *pageChannel) onRelease(cancel context.CancelFunc) func() bool {
	return context.AfterFunc(c.lifetime, cancel)
}

func (c *pageChannel) Close() {
	c.cancel()
	c.transport.CloseIdleConnections()
}

// Select the address and its channel together after the request body
// arrives. The publication lock is released before network I/O.
func (s *shell) grantedChannel(r *http.Request, scope resources.Scope) (*pageChannel, func(), int) {
	revMu.RLock()
	defer revMu.RUnlock()
	app, ok := s.verifiedApp(scope.App)
	if !ok || s.resourceScope(app.ID) != scope || !s.deviceCurrent(r, app.ID) {
		return nil, nil, 404
	}
	grant, status := httpsGrant(app, r.PathValue("name"), r.Method)
	if status != 0 {
		return nil, nil, status
	}
	ids := r.Header.Values("X-WebApps-Instance")
	if len(ids) == 0 {
		c, err := newPageChannel(grant)
		if err != nil {
			return nil, nil, 503
		}
		return c, s.resources.Track(scope, c), 0
	}
	if len(ids) == 1 && ids[0] != "" && callerOf(r) == app.ID {
		id := scope.Identity(ids[0])
		if c, ok := s.resources.Lookup(id).(*pageChannel); ok && c.grant == grant {
			return c, nil, 0
		}
	}
	return nil, nil, 403
}

// A manifest update may redirect a grant while retaining the app ID.
func (s *shell) retirePageChannels(app AppInfo) {
	s.resources.Retire(app.ID, func(h resources.Handle) bool {
		c, ok := h.(*pageChannel)
		if !ok {
			return false
		}
		g, status := httpsGrant(app, c.grant.Name, c.grant.Method)
		return status != 0 || g != c.grant
	})
}

// reachTransport is how granted addresses are reached (a test's own TLS).
var reachTransport http.RoundTripper = http.DefaultTransport

// reach sends an app's request to an address it was granted, exactly, and
// passes back the answer as it came: its status, its body, its Date and
// Content-Type. What the page gives as X-Authorization goes as
// Authorization. A refusal of the shell's own says so in X-Webapps-Shell.
func (s *shell) reach(w http.ResponseWriter, r *http.Request) {
	refuse := func(code int, why string) {
		w.Header().Set("X-Webapps-Shell", "refused")
		writeJSON(w, code, map[string]any{"error": why})
	}
	// Charge both named and one-shot requests before buffering the body.
	id := r.PathValue("id")
	if !appID.MatchString(id) {
		refuse(404, "no such app")
		return
	}
	scope := s.resourceScope(id)
	finish := s.resources.BeginUse(scope)
	if finish == nil {
		refuse(http.StatusTooManyRequests, "too many requests from this app")
		return
	}
	defer finish()
	// Bound time spent holding a slot on both sides of the service call.
	const timeout = 30 * time.Second
	client := http.NewResponseController(w)
	_ = client.SetReadDeadline(time.Now().Add(timeout))
	_ = client.SetWriteDeadline(time.Now().Add(3 * timeout))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
	if err != nil {
		refuse(413, "at most 1 MiB")
		return
	}
	ch, release, status := s.grantedChannel(r, scope)
	if status != 0 {
		refuse(status, "the app has no such address, method or instance")
		return
	}
	if release != nil {
		defer release()
	}
	g := ch.grant
	ctx, cancel := context.WithTimeout(r.Context(), timeout)
	defer cancel()
	stop := ch.onRelease(cancel)
	defer stop()
	req, err := http.NewRequestWithContext(ctx, g.Method, g.URL, bytes.NewReader(body))
	if err != nil {
		refuse(500, "invalid address")
		return
	}
	if v := r.Header.Get("X-Authorization"); v != "" {
		req.Header.Set("Authorization", v)
	}
	if v := r.Header.Get("Content-Type"); v != "" && len(body) > 0 {
		req.Header.Set("Content-Type", v)
	}
	if !ch.Active() {
		refuse(403, "the instance was released")
		return
	}
	c := http.Client{Transport: ch.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		refuse(502, "couldn't reach the service")
		return
	}
	defer func() { _ = res.Body.Close() }()
	for _, h := range []string{"Date", "Content-Type"} {
		if v := res.Header.Get(h); v != "" {
			w.Header().Set(h, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	raw, err := io.ReadAll(io.LimitReader(res.Body, (8<<20)+1))
	if err != nil || len(raw) > 8<<20 || !ch.Active() {
		refuse(http.StatusBadGateway, "incomplete or oversized service response")
		return
	}
	// Responses are fetched as data. They must never run as an app or shell page.
	w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", "attachment")
	w.WriteHeader(res.StatusCode)
	// nosemgrep: go.lang.security.audit.xss.no-direct-write-to-responsewriter.no-direct-write-to-responsewriter
	_, _ = w.Write(raw)
}
