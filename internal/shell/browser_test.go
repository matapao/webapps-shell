package shell

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/matapao/webapps-shell/internal/graph"
)

type browserHome struct {
	*shell
	url string
}

type browserResult struct {
	Ticket, Browser, Pending, Code string
	Waiting, OK                    bool
}

func newBrowserHome(t *testing.T, same func(*http.Request) bool) browserHome {
	t.Helper()
	srv := httptest.NewUnstartedServer(nil)
	s := &shell{addr: srv.Listener.Addr().String(), data: t.TempDir(), token: randID() + randID()}
	srv.Config.ConnContext = browserConn
	srv.Config.Handler = s.localBrowser(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}), same)
	srv.Start()
	t.Cleanup(srv.Close)
	return browserHome{s, srv.URL + "/shell/browser"}
}

func TestBrowserCanonicalHome(t *testing.T) {
	h := newBrowserHome(t, func(*http.Request) bool { t.Error("home checked the OS account"); return false })
	home := "http://" + h.addr
	alias := "localhost:" + strings.TrimPrefix(h.addr, "127.0.0.1:")
	client := http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, tc := range []struct{ method, host, path string }{
		{"GET", alias, "/"},
		{"GET", alias, "/?"},
		{"GET", alias, "/?app=example"},
		{"GET", alias, "/shell/"},
		{"GET", h.addr, "/"},
		{"GET", "localhost:1", "/"},
		{"GET", "demo." + alias, "/"},
		{"HEAD", alias, "/"},
		{"POST", alias, "/"},
	} {
		req, err := http.NewRequestWithContext(t.Context(), tc.method, home+tc.path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Host = tc.host
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		_ = res.Body.Close()
		status, location := 204, ""
		if tc.method == "GET" && tc.host == alias && tc.path == "/" {
			status, location = http.StatusTemporaryRedirect, home+"/"
		}
		if err != nil || res.StatusCode != status || res.Header.Get("Location") != location || len(body) != 0 ||
			len(res.Cookies()) != 0 || strings.Contains(res.Header.Get("Authorization"), h.token) {
			t.Fatalf("unexpected canonical home response for %s %s%s", tc.method, tc.host, tc.path)
		}
	}
}

func (h browserHome) request(t *testing.T, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", h.url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Origin", "http://"+h.addr)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-WebApps-Browser", "1")
	return req
}

func (h browserHome) post(t *testing.T, body string, want int, adjust ...func(*http.Request)) browserResult {
	t.Helper()
	req := h.request(t, body)
	for _, fn := range adjust {
		fn(req)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	raw, err := io.ReadAll(res.Body)
	if err != nil || res.StatusCode != want || res.Header.Get("Cache-Control") != "no-store" || strings.Contains(string(raw), h.token) {
		t.Fatalf("unsafe browser response or status %d, want %d", res.StatusCode, want)
	}
	var answer browserResult
	if want == 200 && json.Unmarshal(raw, &answer) != nil {
		t.Fatal("invalid browser response")
	}
	return answer
}

func (h browserHome) owner(r *http.Request) {
	r.Header.Set("Authorization", "Bearer "+h.token)
}

func (h browserHome) exchange(t *testing.T, ticket string, want int) {
	t.Helper()
	w := httptest.NewRecorder()
	r := httptest.NewRequestWithContext(t.Context(), "POST", "http://"+h.addr+"/shell/launch", nil)
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Authorization", "Bearer "+ticket)
	h.launch(w, r)
	if w.Code != want || (want == 200) != strings.Contains(w.Body.String(), h.token) {
		t.Fatalf("browser ticket exchange returned %d, want %d", w.Code, want)
	}
}

func TestBrowserPairAndForget(t *testing.T) {
	h := newBrowserHome(t, func(*http.Request) bool { return false })
	const start = `{"op":"start"}`
	p := h.post(t, start, 200)
	if len(p.Pending) != 64 || len(p.Code) != 8 || p.Ticket != "" || p.Browser != "" {
		t.Fatal("expected only a short code and a private poll key")
	}
	poll := `{"op":"poll","pending":"` + p.Pending + `"}`
	approve := `{"op":"approve","code":"` + p.Code + `"}`
	h.post(t, approve, 401)
	h.post(t, approve, 401, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+h.appToken("demo")) })
	h.post(t, `{"op":"poll","pending":"`+p.Code+`"}`, 401)
	if h.post(t, poll, 200) != (browserResult{Waiting: true}) {
		t.Fatal("paired without an owner")
	}
	h.post(t, approve, 200, h.owner)
	h.post(t, approve, 401, h.owner)
	paired := h.post(t, poll, 200)
	if len(paired.Browser) != 64 || paired.Browser == p.Pending || paired.Ticket == paired.Browser {
		t.Fatal("expected a separate remembered browser credential")
	}
	h.post(t, poll, 401)
	h.exchange(t, paired.Ticket, 200)
	h.exchange(t, paired.Ticket, 401)
	file := filepath.Join(h.data, "browsers.json")
	raw, err := readProfileFile(file)
	if err != nil || !strings.Contains(string(raw), launchMAC(h.token, h.data, "browser", paired.Browser)) {
		t.Fatal("missing profile-bound browser digest")
	}
	for _, secret := range []string{paired.Ticket, paired.Browser, p.Pending, h.token} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("raw credential persisted")
		}
	}
	resume := `{"op":"resume","browser":"` + paired.Browser + `"}`
	h.post(t, `{"op":"resume","browser":"`+p.Pending+`"}`, 401)
	got := h.post(t, resume, 200)
	if got.Ticket == "" || got.Browser != "" {
		t.Fatal("resume must issue just a ticket")
	}
	restart := &shell{data: h.data, token: h.token}
	check := func(s *shell, now time.Time, want int) {
		t.Helper()
		if status, _ := s.browserReply(browserRequest{Op: "resume", Browser: paired.Browser}, false, now); status != want {
			t.Fatalf("browser resumed with status %d, want %d", status, want)
		}
	}
	check(restart, time.Now(), 200)
	check(restart, time.Now().Add(91*24*time.Hour), 401)
	check(&shell{data: h.data, token: randID()}, time.Now(), 401)
	other := t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "browsers.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	check(&shell{data: other, token: h.token}, time.Now(), 401)
	p = h.post(t, start, 200)
	h.post(t, `{"op":"forget"}`, 401)
	h.post(t, `{"op":"forget"}`, 200, h.owner)
	h.exchange(t, got.Ticket, 401)
	h.post(t, `{"op":"poll","pending":"`+p.Pending+`"}`, 401)
	h.post(t, resume, 401)
	check(restart, time.Now(), 401)
}

func TestBrowserDirectIsLocalOnly(t *testing.T) {
	var checks atomic.Int32
	h := newBrowserHome(t, func(*http.Request) bool { checks.Add(1); return true })
	const start = `{"op":"start"}`
	for _, edit := range []func(*http.Request){
		func(r *http.Request) { r.Method = "GET" },
		func(r *http.Request) { r.Host = "other.example" },
		func(r *http.Request) { r.Host = "demo.localhost" },
		func(r *http.Request) { r.URL.RawQuery = "token=ignored" },
		func(r *http.Request) { r.Header.Del("Origin") },
		func(r *http.Request) { r.Header.Set("Origin", "null") },
		func(r *http.Request) { r.Header.Set("Origin", "https://other.example") },
		func(r *http.Request) { r.Header.Set("Origin", h.appOrigin("demo")) },
		func(r *http.Request) { r.Header.Add("Origin", "http://"+h.addr) },
		func(r *http.Request) { r.Header.Del("X-WebApps-Browser") },
		func(r *http.Request) { r.Header.Add("X-WebApps-Browser", "1") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-site") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") },
		func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "") },
		func(r *http.Request) { r.Header["Sec-Fetch-Site"] = []string{"same-origin", "same-origin"} },
		func(r *http.Request) { r.Header.Set("Forwarded", "for=127.0.0.1") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-Host", h.addr) },
		func(r *http.Request) { r.Header.Set("Via", "proxy") },
		func(r *http.Request) { r.Header.Set(graph.ChainHeader, "webapps/connector") },
	} {
		h.post(t, start, 404, edit)
	}
	h.post(t, start, 415, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") })
	h.post(t, `{"op":"start","op":"start"}`, 400)
	h.post(t, start+strings.Repeat(" ", 1024), 400)
	h.post(t, `{"op":"resume","browser":"`+randID()+randID()+`"}`, 401)
	h.post(t, `{"op":"poll","pending":"unknown"}`, 401)
	h.post(t, `{"op":"approve","code":"invalid"}`, 401, h.owner)
	h.post(t, `{"op":"forget"}`, 200, h.owner)
	// A device or relay can have a loopback address without a real local connection.
	r := httptest.NewRequestWithContext(t.Context(), "POST", "/shell/browser", strings.NewReader(start))
	r.RemoteAddr, r.Host = "127.0.0.1:0", h.addr
	r.Header.Set("Origin", "http://"+h.addr)
	r.Header.Set("X-WebApps-Browser", "1")
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.localBrowser(http.NotFoundHandler(), func(*http.Request) bool { return true }).ServeHTTP(w, r)
	if w.Code != 404 || checks.Load() != 0 {
		t.Fatal("accepted a projected request or checked the OS before the HTTP boundary")
	}
	direct := h.post(t, start, 200, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "same-origin") })
	if direct != (browserResult{Ticket: direct.Ticket}) || checks.Load() != 1 {
		t.Fatal("direct launch granted persistent access")
	}
	h.exchange(t, direct.Ticket, 200)
	h.exchange(t, direct.Ticket, 401)
}

func TestBrowserPollIsSingleUse(t *testing.T) {
	h := newBrowserHome(t, func(*http.Request) bool { return false })
	p := h.post(t, `{"op":"start"}`, 200)
	h.post(t, `{"op":"approve","code":"`+p.Code+`"}`, 200, h.owner)
	replies := make(chan int, 8)
	for range cap(replies) {
		req := h.request(t, `{"op":"poll","pending":"`+p.Pending+`"}`)
		go func() {
			res, err := http.DefaultClient.Do(req)
			if err != nil {
				replies <- 0
				return
			}
			_ = res.Body.Close()
			replies <- res.StatusCode
		}()
	}
	counts := map[int]int{}
	for range cap(replies) {
		counts[<-replies]++
	}
	if counts[200] != 1 || counts[401] != cap(replies)-1 {
		t.Fatalf("racing claims of one pairing: %v", counts)
	}
}

func TestBrowserChallengeLimits(t *testing.T) {
	s := &shell{data: t.TempDir(), token: randID()}
	now := time.Now()
	run := func(r browserRequest, want int) {
		t.Helper()
		if got, _ := s.browserReply(r, false, now); got != want {
			t.Fatalf("%s status %d, want %d", r.Op, got, want)
		}
	}
	for range 16 {
		run(browserRequest{Op: "start"}, 200)
	}
	run(browserRequest{Op: "start"}, 429)
	p := s.launches.pending[0]
	for range connectTries {
		run(browserRequest{Op: "approve", Code: "invalid"}, 401)
	}
	run(browserRequest{Op: "approve", Code: p.code}, 401)
	run(browserRequest{Op: "start"}, 200)
	p = s.launches.pending[0]
	run(browserRequest{Op: "approve", Code: p.code}, 200)
	now = now.Add(5 * time.Minute)
	run(browserRequest{Op: "poll", Pending: p.pending}, 401)
}

func TestBrowserShellIsNotItsOwnBrowser(t *testing.T) {
	h := newBrowserHome(t, sameBrowserUser)
	got := h.post(t, `{"op":"start"}`, 200)
	if got.Ticket != "" || got.Pending == "" {
		t.Fatal("a request from the shell process must pair before receiving access")
	}
}
