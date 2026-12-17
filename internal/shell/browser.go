package shell

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"mime"
	"net"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/matapao/webapps-shell/internal/graph"
	"github.com/matapao/webapps-shell/internal/jsonutil"
)

type browserConnKey struct{}

func browserConn(ctx context.Context, c net.Conn) context.Context {
	if tcp, ok := c.(*net.TCPConn); ok {
		return context.WithValue(ctx, browserConnKey{}, tcp)
	}
	return ctx
}

type browserRequest struct {
	Op      string `json:"op"`
	Code    string `json:"code"`
	Pending string `json:"pending"`
	Browser string `json:"browser"`
}

// The comparison code goes from the new window to an authenticated one.
// It never suffices to collect a ticket. Only the original window has pending.
type browserPair struct {
	pending, code string
	until         time.Time
	approved      bool
	tries         int
}

type browserGrant struct {
	Digest string    `json:"digest"`
	Until  time.Time `json:"until"`
}

// Loopback and a browser-looking header are not proof of a user. Also
// reject traffic forwarded by a proxy or sent by a local graph connector.
func (s *shell) directBrowserConn(r *http.Request) bool {
	c, _ := r.Context().Value(browserConnKey{}).(*net.TCPConn)
	if c == nil || r.TLS != nil || c.LocalAddr().String() != s.addr || c.RemoteAddr().String() != r.RemoteAddr ||
		!strings.HasPrefix(r.RemoteAddr, "127.0.0.1:") || !strings.HasPrefix(s.addr, "127.0.0.1:") {
		return false
	}
	for name := range r.Header {
		if name == graph.ChainHeader || name == "Forwarded" || name == "Via" || name == "X-Real-Ip" || strings.HasPrefix(name, "X-Forwarded-") {
			return false
		}
	}
	return true
}

// Never install this handler on the shared mux. A forwarded request can
// have a loopback RemoteAddr but has no local browser TCP connection.
func (s *shell) localBrowser(next http.Handler, sameUser func(*http.Request) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/shell/browser" {
			// Use one browser origin for the bare local home. All other
			// requests, including apps and offers, keep their own route.
			if r.Method == "GET" && r.RequestURI == "/" && r.Host == "localhost:"+strings.TrimPrefix(s.addr, "127.0.0.1:") && s.directBrowserConn(r) {
				w.Header().Set("Location", "http://"+s.addr+"/")
				w.Header().Set("Cache-Control", "no-store")
				w.Header().Set("Referrer-Policy", "no-referrer")
				w.WriteHeader(http.StatusTemporaryRedirect)
				return
			}
			next.ServeHTTP(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		site := r.Header.Values("Sec-Fetch-Site")
		if !s.directBrowserConn(r) || r.Host != s.addr || r.Method != "POST" || r.RequestURI != "/shell/browser" ||
			!slices.Equal(r.Header.Values("Origin"), []string{"http://" + s.addr}) ||
			!slices.Equal(r.Header.Values("X-WebApps-Browser"), []string{"1"}) ||
			site != nil && !slices.Equal(site, []string{"same-origin"}) {
			http.NotFound(w, r)
			return
		}
		media, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
		if err != nil || media != "application/json" || len(r.Header.Values("Content-Type")) != 1 {
			w.WriteHeader(http.StatusUnsupportedMediaType)
			return
		}
		var req browserRequest
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1024))
		if err != nil || jsonutil.DecodeCommand(raw, &req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		auth := r.Header.Values("Authorization")
		if req.Op == "approve" || req.Op == "forget" || len(auth) > 0 {
			if len(auth) != 1 || subtle.ConstantTimeCompare([]byte(auth[0]), []byte("Bearer "+s.token)) != 1 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
		}
		direct := req.Op == "start" && sameUser(r)
		lockedReply(w, &s.launches.mu, func() (int, any) {
			return s.browserReply(req, direct, time.Now())
		})
	})
}

func (l *launches) newBrowserPair(now time.Time) (int, any) {
	if len(l.pending) >= 16 {
		return 429, nil
	}
	for {
		n, err := rand.Int(rand.Reader, big.NewInt(100_000_000))
		if err != nil {
			return 500, nil
		}
		code := fmt.Sprintf("%08d", n)
		if !slices.ContainsFunc(l.pending, func(p browserPair) bool { return p.code == code }) {
			key := randID() + randID()
			l.pending = append(l.pending, browserPair{pending: key, code: code, until: now.Add(5 * time.Minute)})
			return 200, map[string]string{"code": code, "pending": key}
		}
	}
}

// Called with launches.mu held. Pairing, revocation and one-time ticket
// exchange are serialized, including across simultaneous browser windows.
func (s *shell) browserReply(r browserRequest, direct bool, now time.Time) (int, any) {
	l := &s.launches
	l.expire(now)
	l.pending = slices.DeleteFunc(l.pending, func(p browserPair) bool { return !p.until.After(now) })
	file := filepath.Join(s.data, "browsers.json")
	pair := -1
	switch r.Op {
	case "forget":
		if err := writeStored(file, []byte("[]")); err != nil {
			return 500, nil
		}
		l.pending = nil
		for k, g := range l.tickets {
			if g.browser {
				delete(l.tickets, k)
			}
		}
		return 200, map[string]bool{"ok": true}
	case "approve":
		for i := range l.pending {
			p := &l.pending[i]
			if !p.approved && sameCode(r.Code, p.code) {
				p.approved = true
				return 200, map[string]bool{"ok": true}
			}
		}
		for i := range l.pending {
			p := &l.pending[i]
			if !p.approved {
				p.tries++
				if p.tries >= connectTries {
					p.until = now
				}
			}
		}
		return 401, nil
	case "start":
		if !direct {
			return l.newBrowserPair(now)
		}
	case "poll":
		pair = slices.IndexFunc(l.pending, func(p browserPair) bool {
			return subtle.ConstantTimeCompare([]byte(p.pending), []byte(r.Pending)) == 1
		})
		if pair == -1 {
			return 401, nil
		}
		if !l.pending[pair].approved {
			return 200, map[string]bool{"waiting": true}
		}
	case "resume":
		if len(r.Browser) != 64 {
			return 401, nil
		}
	default:
		return 400, nil
	}

	// Leave room for the native launcher even if a browser never redeems
	// its ticket. Same-user launches grant no persistent browser access.
	if len(l.tickets) >= 32 {
		return 429, nil
	}
	if r.Op == "start" {
		return 200, map[string]string{"ticket": l.issue(now, true)}
	}
	var grants []browserGrant
	raw, err := readStored(file, 8192)
	if err == nil {
		err = jsonutil.Decode(raw, &grants)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return 500, nil
	}
	grants = slices.DeleteFunc(grants, func(g browserGrant) bool { return !g.Until.After(now) })
	result := map[string]string{}
	key := r.Browser
	if r.Op == "poll" {
		key = randID() + randID()
	}
	// A copy of the file cannot authenticate, including in another profile.
	// Rotating the owner token invalidates every remembered browser.
	digest := launchMAC(s.token, s.data, "browser", key)
	if digest == "" {
		return 500, nil
	}
	if r.Op == "resume" {
		if !slices.ContainsFunc(grants, func(g browserGrant) bool { return subtle.ConstantTimeCompare([]byte(g.Digest), []byte(digest)) == 1 }) {
			return 401, nil
		}
	} else {
		if len(grants) >= 32 {
			return 429, nil
		}
		grants = append(grants, browserGrant{Digest: digest, Until: now.Add(90 * 24 * time.Hour)})
		b, err := json.Marshal(grants)
		if err != nil || writeStored(file, b) != nil {
			return 500, nil
		}
		l.pending = slices.Delete(l.pending, pair, pair+1)
		result["browser"] = key
	}
	result["ticket"] = l.issue(now, true)
	return 200, result
}
