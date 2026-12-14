package shell

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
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

// Only a local process which knows the token for this data folder may ask
// for a one-use browser ticket. The token never enters command line arguments.
type launches struct {
	mu      sync.Mutex
	tickets map[string]time.Time
}

func localAddr(addr string) bool {
	host, port, err := net.SplitHostPort(addr)
	n, errPort := strconv.ParseUint(port, 10, 16)
	return err == nil && errPort == nil && n != 0 && net.JoinHostPort(host, port) == addr && (host == "localhost" || net.ParseIP(host).IsLoopback())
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

func (s *shell) launch(w http.ResponseWriter, r *http.Request) {
	if !gates.LocalOnly(w, r) {
		return
	}
	app, ok := s.origin(r)
	if !ok || app != "" || !strings.EqualFold(r.Host, s.addr) || (r.Header.Get("Origin") != "" && !strings.EqualFold(r.Header.Get("Origin"), "http://"+r.Host)) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	s.launches.mu.Lock()
	defer s.launches.mu.Unlock()
	now := time.Now()
	for k, until := range s.launches.tickets {
		if !until.After(now) {
			delete(s.launches.tickets, k)
		}
	}
	nonce := r.Header.Get("X-WebApps-Nonce")
	if nonce != "" {
		proof := launchMAC(s.token, s.data, "request", nonce)
		if proof == "" || len(nonce) > 128 || subtle.ConstantTimeCompare([]byte(r.Header.Get("X-WebApps-Proof")), []byte(proof)) != 1 || len(s.launches.tickets) >= 64 {
			http.NotFound(w, r)
			return
		}
		if s.launches.tickets == nil {
			s.launches.tickets = make(map[string]time.Time)
		}
		ticket := randID() + randID()
		s.launches.tickets[ticket] = now.Add(time.Minute)
		writeJSON(w, 200, map[string]string{"ticket": ticket, "proof": launchMAC(s.token, s.data, "response", nonce+":"+ticket)})
		return
	}
	ticket, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !s.launches.tickets[ticket].After(now) {
		http.Error(w, "expired browser ticket", http.StatusUnauthorized)
		return
	}
	delete(s.launches.tickets, ticket)
	writeJSON(w, 200, map[string]string{"token": s.token})
}

var errWrongShell = errors.New("the address is in use by a different program or WebApps profile")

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

func launchTicket(ctx context.Context, c *http.Client, addr, token, data string) (string, error) {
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
	req.Header.Set("X-WebApps-Nonce", nonce)
	req.Header.Set("X-WebApps-Proof", launchMAC(token, data, "request", nonce))
	res, err := c.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	var got struct{ Ticket, Proof string }
	body, err := readLimit(res.Body, 2048)
	if res.StatusCode != 200 || err != nil || json.Unmarshal(body, &got) != nil || got.Ticket == "" || got.Proof == "" ||
		!hmac.Equal([]byte(got.Proof), []byte(launchMAC(token, data, "response", nonce+":"+got.Ticket))) {
		return "", errWrongShell
	}
	return got.Ticket, nil
}

// Each nonempty line is one local MCP principal. Removing a credential
// takes effect on the next request without restarting the shell.
func (s *shell) mcpAuth(r *http.Request) (string, bool) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) < 32 || r.Header.Get("Origin") != "" {
		return "", false
	}
	b, err := os.ReadFile(filepath.Join(s.data, "mcp-tokens"))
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
