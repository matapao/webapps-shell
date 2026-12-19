package shell

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/matapao/webapps-shell/internal/gates"
)

// Native launchers prove possession of this profile's token. Approved local
// browsers get the same one-use tickets without a token in a URL.
type launches struct {
	mu      sync.Mutex
	tickets map[string]launchGrant
	pending []browserPair
}

type launchGrant struct {
	until   time.Time
	browser bool
}

// The caller holds mu, expires old tickets and checks capacity first.
func (l *launches) issue(now time.Time, browser bool) string {
	if l.tickets == nil {
		l.tickets = make(map[string]launchGrant)
	}
	ticket := randID() + randID()
	l.tickets[ticket] = launchGrant{until: now.Add(time.Minute), browser: browser}
	return ticket
}

func (l *launches) expire(now time.Time) {
	for k, grant := range l.tickets {
		if !grant.until.After(now) {
			delete(l.tickets, k)
		}
	}
}

func localAddr(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	n, errPort := strconv.ParseUint(port, 10, 16)
	sub, local := gates.LocalName(host)
	return err == nil && errPort == nil && n != 0 && net.JoinHostPort(host, port) == addr && local && sub == ""
}

func launchMAC(token, data, kind, nonce string) string {
	// Separate profiles even if an administrator supplied the same token.
	profile, err := filepath.Abs(data)
	if err != nil {
		return ""
	}
	profile, err = filepath.EvalSymlinks(profile)
	if err != nil {
		return ""
	}
	h := hmac.New(sha256.New, []byte(token))
	h.Write([]byte("launch:" + profile + "\x00" + kind + ":" + nonce))
	return hex.EncodeToString(h.Sum(nil))
}

// The authenticated nonce tells the shell when to prove its identity
// without issuing a one-use ticket that a dedicated window would never use.
const windowProbe = "window-"

func (s *shell) launch(w http.ResponseWriter, r *http.Request) {
	if !gates.LocalOnly(w, r) {
		return
	}
	app, ok := s.origin(r)
	if !ok || app != "" || !strings.EqualFold(r.Host, s.addr) || !originMatchesOrAbsent(r, "http://"+r.Host) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.launches.mu.Lock()
	defer s.launches.mu.Unlock()
	now := time.Now()
	s.launches.expire(now)
	nonce := r.Header.Get("X-WebApps-Nonce")
	if nonce != "" {
		proof := launchMAC(s.token, s.data, "request", nonce)
		if proof == "" || len(nonce) > 128 || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-WebApps-Proof")), []byte(proof)) != 1 || len(s.launches.tickets) >= 64 {
			http.NotFound(w, r)
			return
		}
		if s.handsOver(r) {
			// The launcher starts its own program once this one has let the profile go.
			writeJSON(w, http.StatusConflict, map[string]string{"handover": launchMAC(s.token, s.data, "handover", nonce)})
			_ = http.NewResponseController(w).Flush()
			s.stepDown()
			return
		}
		var ticket string
		if !strings.HasPrefix(nonce, windowProbe) {
			ticket = s.launches.issue(now, false)
			s.usage.byTab()
		}
		writeJSON(w, 200, map[string]string{"ticket": ticket, "proof": launchMAC(s.token, s.data, "response", nonce+":"+ticket)})
		return
	}
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !s.launches.tickets[ticket].until.After(now) {
		http.Error(w, "expired browser ticket", http.StatusUnauthorized)
		return
	}
	delete(s.launches.tickets, ticket)
	writeJSON(w, 200, map[string]string{"token": s.token})
}

// handsOver says whether this shell steps down for the launcher asking: one
// that carries app updates for this data folder, or the program that has
// since replaced the file this shell started from. Not while a turn works:
// then the launcher opens this shell, and the update waits for its next start.
func (s *shell) handsOver(r *http.Request) bool {
	program := r.Header.Get("X-WebApps-Program")
	replaced := program != "" && program != s.program && s.exe != "" && programPrint(s.exe) == program
	if s.stepDown == nil || !replaced && r.Header.Get("X-WebApps-Update") != "1" {
		return false
	}
	return s.closeTurns()
}

// closeTurns says whether no turn works, and lets none start after.
func (s *shell) closeTurns() bool {
	ts := s.turns
	ts.mu.Lock()
	defer ts.mu.Unlock()
	if ts.stopping {
		return false
	}
	for _, t := range ts.byID {
		if !t.ended() {
			return false
		}
	}
	ts.stopping = true
	return true
}

// programPrint is a fingerprint of the program file at path, empty when it
// can't be read.
func programPrint(path string) string {
	f, err := os.Open(path) //nolint:gosec // this process's own program file
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// thisProgram is the file this process runs from, and its fingerprint.
func thisProgram() (string, string) {
	exe, err := os.Executable()
	if err != nil {
		return "", ""
	}
	return exe, programPrint(exe)
}

// awaitProfile waits until no shell holds the data folder, as one that
// stepped down lets it go once its work is saved.
func awaitProfile(ctx context.Context, data string) error {
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	for {
		if f, err := lockProfile(data); err == nil {
			return f.Close()
		}
		if wait.Err() != nil {
			return errors.New("the WebApps that was running didn't close: open WebApps again in a moment")
		}
		time.Sleep(100 * time.Millisecond)
	}
}

var (
	errWrongShell  = errors.New("the address is in use by a different program or WebApps profile")
	errHandedOver  = errors.New("the WebApps that was running steps down for this one")
	errOlderWebApp = errors.New("another WebApps is already running, perhaps an older one: restart the computer, then open WebApps again")
)

type launcher struct {
	program string
	update  bool // the launcher carries app updates
	window  bool // the browser can verify its OS account
}

// Keep the verified connection for the optional upload. Never retry an
// upload on a different connection, including after an HTTP redirect.
func launcherClient() *http.Client {
	var once sync.Once
	t := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		var conn net.Conn
		err := errWrongShell
		once.Do(func() { conn, err = (&net.Dialer{}).DialContext(ctx, network, addr) })
		return conn, err
	}}
	return &http.Client{Transport: t, Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func launchTicket(ctx context.Context, c *http.Client, addr, token, data string, me launcher) (string, error) {
	if !localAddr(addr) {
		return "", errWrongShell
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "http://"+addr+"/shell/launch", nil)
	if err != nil {
		return "", err
	}
	nonce := randID() + randID()
	if me.window {
		nonce = windowProbe + nonce
	}
	req.Header.Set("X-WebApps-Nonce", nonce)
	req.Header.Set("X-WebApps-Proof", launchMAC(token, data, "request", nonce))
	if me.program != "" {
		req.Header.Set("X-WebApps-Program", me.program)
	}
	if me.update {
		req.Header.Set("X-WebApps-Update", "1")
	}
	res, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	var got struct{ Ticket, Proof, Handover string }
	body, err := readLimit(res.Body, 2048)
	if res.StatusCode == http.StatusConflict && err == nil && json.Unmarshal(body, &got) == nil && got.Handover != "" &&
		hmac.Equal([]byte(got.Handover), []byte(launchMAC(token, data, "handover", nonce))) {
		return "", errHandedOver
	}
	if res.StatusCode != 200 || err != nil || json.Unmarshal(body, &got) != nil || !me.window && got.Ticket == "" || got.Proof == "" ||
		!hmac.Equal([]byte(got.Proof), []byte(launchMAC(token, data, "response", nonce+":"+got.Ticket))) {
		return "", errWrongShell
	}
	return got.Ticket, nil
}

// Each nonempty line is one local MCP principal. Removing a credential
// takes effect on the next request without restarting the shell.
func (s *shell) mcpAuth(r *http.Request) (string, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) < 32 || len(r.Header.Values("Origin")) != 0 {
		return "", false
	}
	b, err := readProfileFile(filepath.Join(s.data, "mcp-tokens"))
	if err != nil {
		return "", false
	}
	for line := range strings.Lines(string(b)) {
		if hmac.Equal([]byte(strings.TrimSpace(line)), []byte(token)) {
			id := sha256.Sum256([]byte(token))
			return hex.EncodeToString(id[:]), true
		}
	}
	return "", false
}

func initMCPTokens(data string) error {
	f, err := os.OpenFile(filepath.Join(data, "mcp-tokens"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600) //nolint:gosec // exclusive creation of the private credential file under the chosen data folder
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	_, err = f.WriteString(randID() + randID() + "\n")
	return errors.Join(err, f.Close())
}
