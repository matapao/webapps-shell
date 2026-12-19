package shell

// Running the shell: serving it on its address, and opening it in the
// person's browser.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/matapao/webapps-shell/internal/gates"
	"github.com/matapao/webapps-shell/internal/graph"
)

// Options are how the shell serves.
type Options struct {
	Addr       string // HTTP address: the shell at /, MCP at /mcp, the approvals API at /boxes and /rules
	Data       string // the data folder: its token, apps, their state, folders and connections, rules and log
	Graph      string // a graph file; without one the graph starts empty, and apps and their connections add to it
	Stdio      bool   // serve MCP over stdio too, for clients that start the server themselves
	MaxChars   int    // the longest text in one result
	GraphTools bool   // offer the graph_* tools
	AskIn      string // which boxes a client that declares elicitation is asked about: none, outbox or both
	Rules      string // the file approvers' rules are kept in (default: rules.json in Data)
	Log        string // the file the decision log is appended to (default: log.jsonl in Data)
	Catalogue  string // the catalogue of apps shown first, or none
	Enroll     string // where a shell never at a hub enrolls as its hub switch is turned on (enroll.go): an EnrollConf's file
}

// Serve runs the shell until ctx ends, its HTTP server fails or, with Stdio,
// the stdio client ends.
func Serve(ctx context.Context, o Options) error {
	if !localAddr(o.Addr) && o.Addr != "127.0.0.1:0" {
		return errors.New("the shell must listen on a loopback address")
	}
	ctx, stop := context.WithCancel(ctx) // however it ends, its turns end with it
	defer stop()
	ln, listenErr := (&net.ListenConfig{}).Listen(ctx, "tcp", o.Addr)
	if listenErr != nil && !o.Stdio {
		return listenErr
	}
	if err := adoptData(ctx, o.Addr, o.Data); err != nil {
		return err
	}
	if ln != nil {
		defer func() { _ = ln.Close() }()
		if o.Addr == "127.0.0.1:0" {
			o.Addr = ln.Addr().String()
		}
	}
	lock, err := lockProfile(o.Data)
	if err != nil {
		return err
	}
	defer func() { _ = lock.Close() }()
	// Startup and the bundled-app preflight use the same bytes, even if
	// the owner changes the configured graph during startup.
	raw, err := baseGraph(o.Graph)
	if err != nil {
		return err
	}
	g, err := graph.Load("", raw)
	if err != nil {
		return err
	}
	defer g.Close()
	// Only the process that owns the profile can discard abandoned offers.
	if err := os.RemoveAll(filepath.Join(o.Data, "offers")); err != nil {
		return err
	}
	if err := recoverUpdates(o.Data); err != nil {
		return err
	}
	if err := startParts(o.Data); err != nil {
		return err
	}
	if o.Rules == "" {
		o.Rules = filepath.Join(o.Data, "rules.json")
	}
	if o.Log == "" {
		o.Log = filepath.Join(o.Data, "log.jsonl")
	}
	srv, err := gates.NewServer(g, gates.Options{MaxChars: o.MaxChars, GraphTools: o.GraphTools, AskIn: o.AskIn})
	if err != nil {
		return err
	}
	defer srv.Close()
	if err := srv.LoadRules(o.Rules); err != nil {
		return err
	}
	if _, err := shippedApps(o.Data, srv, raw); err != nil { // before the apps' graphs are placed
		return err
	}
	if err := srv.KeepLog(o.Log); err != nil {
		return err
	}
	// The approvers' token is the shell's: WEBAPPS_SHELL_APPROVER_TOKEN, or one
	// made once and kept in the data folder. Only the person's browser is
	// given it; a caller of /mcp never is.
	s, err := openShell(ctx, srv, o.Data, o.Addr)
	if err != nil {
		return err
	}
	s.exe, s.program = thisProgram()
	s.stepDown = stop
	s.usage.window = time.Now()
	s.catalogue = o.Catalogue
	if err := s.loadEnrollment(o.Enroll, installerEnrollment); err != nil {
		return err
	}
	// The person's name for it, given again to what an installer made anew.
	if err := s.namer.Apply(); err != nil {
		slog.Warn("its name isn't given", "name", s.namer.Name(), "err", err)
	}

	mux := http.NewServeMux()
	srv.Routes(mux)
	s.Routes(mux)
	s.remoteRoutes(mux)
	s.viewRoutes(mux)
	if s.remote != nil { // the hub, however slow, never holds the shell up
		go func() {
			if err := s.remote.start(ctx, s.hosts(mux)); err != nil && ctx.Err() == nil {
				slog.Warn("remote devices not started", "err", err)
			}
		}()
	}
	done := make(chan error, 2)
	// Browser pairing belongs only to the local TCP listener. The public
	// and device forwarders above share the ordinary routes, never this one.
	hs := &http.Server{Handler: s.usage.counted(s.localBrowser(s.hosts(mux), sameBrowserUser)), ReadHeaderTimeout: 30 * time.Second,
		ConnContext: browserConn, BaseContext: func(net.Listener) context.Context { return ctx }}
	if listenErr != nil {
		slog.Warn("HTTP not started, stdio only", "err", listenErr)
	} else {
		go func() { done <- hs.Serve(ln) }()
		slog.Info("MCP (Streamable HTTP)", "url", "http://"+o.Addr+"/mcp")
		slog.Info("approvals API", "url", "http://"+o.Addr+"/boxes", "askedInClient", o.AskIn)
		slog.Info("data", "folder", o.Data)
		slog.Info("Use webapps-shell open to open this profile")
		if packaged() && !o.Stdio {
			go s.restWhenUnused(ctx)
		}
	}

	// Discoveries the graph file configures run in the background, so no
	// client waits on an upstream. What they find waits in the inbox.
	discovered := make(chan struct{})
	go func() {
		defer close(discovered)
		srv.StartDiscoveries(ctx)
	}()

	if o.Stdio {
		go func() { done <- srv.RunStdio(ctx) }()
	}
	select {
	case err = <-done:
	case <-ctx.Done():
	}
	// The turns end with the shell: each runtime stopped, and what it started.
	s.turns.mu.Lock()
	s.turns.stopping = true
	s.turns.mu.Unlock()
	stop()
	s.registry.closeSignIns()
	srv.Close() // release requests waiting for an approval or a service
	drain, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if shutdownErr := hs.Shutdown(drain); shutdownErr != nil {
		_ = hs.Close()
		err = errors.Join(err, shutdownErr)
	}
	<-discovered
	if remoteErr := s.remote.waitShutdown(drain); remoteErr != nil {
		err = errors.Join(err, remoteErr)
	}
	s.turns.running.Wait()
	return errors.Join(err, s.storage.flush(), s.remote.flushSeen())
}

// ------------------------------------------------------------- open ---

// Open makes sure a shell answers at addr, starting one in the background
// when none does, and opens a dedicated window where available.
//
// With what, a package file or an address (a package's, a catalogue's, a
// webapps: link) opened with WebApps, it opens on what that offers, to install
// at the person's word.
func Open(ctx context.Context, addr, data, app, what string) error {
	return open(ctx, addr, data, app, what, true)
}

// OpenBrowser explicitly uses the person's default browser.
func OpenBrowser(ctx context.Context, addr, data, app, what string) error {
	return open(ctx, addr, data, app, what, false)
}

func open(ctx context.Context, addr, data, app, what string, window bool) error {
	if !localAddr(addr) {
		return errors.New("WebApps opens at a loopback address only")
	}
	if err := adoptData(ctx, addr, data); err != nil {
		return err
	}
	if err := os.MkdirAll(data, 0700); err != nil {
		return err
	}
	fromEnv := os.Getenv("WEBAPPS_SHELL_APPROVER_TOKEN")
	if fromEnv != "" {
		_ = os.Unsetenv("WEBAPPS_SHELL_APPROVER_TOKEN")
	}
	client := launcherClient()
	defer func() { client.CloseIdleConnections() }()
	var tok string
	// Only the serving process installs bundled updates, before it loads
	// tools: a shell already running steps down for them (launch.go), and
	// for the program that replaced its own.
	me := launcher{window: window && what == ""}
	_, me.program = thisProgram()
	pending, _ := shippedApps(data, nil, nil) // what can't be read is the shell's to say as it starts
	me.update = len(pending) > 0
	launch := func(ctx context.Context) (string, error) {
		tok = fromEnv
		if tok == "" {
			var err error
			tok, err = storedToken(data)
			if err != nil {
				return "", err
			}
		}
		return launchTicket(ctx, client, addr, tok, data, me)
	}
	ticket, err := launch(ctx)
	me.update = false // the shell this one starts installs them
	if tok == "" && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if errors.Is(err, errWrongShell) {
		if webAppsAt(ctx, addr) {
			return errOlderWebApp
		}
		return err
	}
	if errors.Is(err, errHandedOver) {
		if err := awaitProfile(ctx, data); err != nil {
			return err
		}
	}
	if err != nil {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		logf, _ := os.OpenFile(filepath.Join(data, "shell.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // the log in the shell's data folder
		// The shell itself, started to outlive this command.
		// Only this executable, with fixed flags and separate arguments, can be launched.
		// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
		cmd := exec.CommandContext(context.WithoutCancel(ctx), self, "serve", "-addr", addr, "-data", data) //nolint:gosec // the shell's own program
		if fromEnv != "" {
			cmd.Env = append(os.Environ(), "WEBAPPS_SHELL_APPROVER_TOKEN="+fromEnv)
		}
		if logf != nil {
			defer func() { _ = logf.Close() }()
			cmd.Stdout, cmd.Stderr = logf, logf
		}
		detach(cmd)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		wait, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		for {
			client.CloseIdleConnections()
			client = launcherClient()
			ticket, err = launch(wait)
			if err == nil {
				break
			}
			if errors.Is(err, errWrongShell) {
				return err
			}
			if wait.Err() != nil {
				return fmt.Errorf("the shell didn't start at %s: see %s", addr, filepath.Join(data, "shell.log"))
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	// A dedicated window signs in through the OS account check. An older
	// shell always issues a ticket, so open that one in the default browser.
	if ticket == "" {
		if openWindow(ctx, data, addr, app) {
			return nil
		}
		ticket, err = launchTicket(ctx, client, addr, tok, data, launcher{})
		if err != nil {
			return err
		}
	}
	page := "http://" + addr + "/#launch=" + url.QueryEscape(ticket)
	if app != "" {
		page += "&app=" + url.QueryEscape(app)
	}
	switch st, err := os.Stat(what); {
	case what == "":
	case err == nil && st.Mode().IsRegular():
		// A file: the page can't read it, so the shell is given it here.
		id, err := offerFile(ctx, client, addr, tok, what)
		if err != nil {
			return err
		}
		page += "&offer=" + url.QueryEscape(id)
	default:
		page += "&add=" + url.QueryEscape(what)
	}
	return browse(ctx, page)
}

// webAppsAt says whether a WebApps page answers at addr: one of another data
// folder, or an older one, from before the launcher proved which one it is.
func webAppsAt(ctx context.Context, addr string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+"/shell/", nil)
	if err != nil {
		return false
	}
	c := http.Client{Timeout: time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = res.Body.Close() }()
	head, err := io.ReadAll(io.LimitReader(res.Body, 4096)) // its stylesheet is linked in the page's head
	return err == nil && res.StatusCode == http.StatusOK && strings.Contains(string(head), `href="/shell/shell.css"`)
}

// offerFile gives the running shell a package file, as an offer.
func offerFile(ctx context.Context, client *http.Client, addr, tok, file string) (string, error) {
	f, err := os.Open(file) //nolint:gosec // the file the person opened with WebApps
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+addr+"/shell/offers", f)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = res.Body.Close() }()
	var got struct {
		Offer struct {
			ID string `json:"id"`
		} `json:"offer"`
		Error string `json:"error"`
	}
	_ = json.NewDecoder(res.Body).Decode(&got)
	if res.StatusCode != http.StatusOK || got.Offer.ID == "" {
		return "", fmt.Errorf("%s isn't an app WebApps installs: %s", filepath.Base(file), got.Error)
	}
	return got.Offer.ID, nil
}

func browse(ctx context.Context, page string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.CommandContext(ctx, "open", page) //nolint:gosec // the shell's own address, opened in the person's browser
	case "windows":
		cmd = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", page) //nolint:gosec // the shell's own address, as above
	default:
		cmd = exec.CommandContext(ctx, "xdg-open", page) //nolint:gosec // the shell's own address, as above
	}
	// System openers may need to find the person's preferred browser.
	cmd.Env = windowEnv(os.Environ())
	if path, ok := os.LookupEnv("PATH"); ok {
		cmd.Env = append(cmd.Env, "PATH="+path)
	}
	if browser := os.Getenv("BROWSER"); browser != "" && runtime.GOOS != "darwin" && runtime.GOOS != "windows" {
		cmd.Env = append(cmd.Env, "BROWSER="+browser)
	}
	return cmd.Run()
}

// The kernel releases the profile on close, including after a crash. Never
// unlink the lock file while another process may still have it open.
func lockProfile(data string) (*os.File, error) {
	if err := os.MkdirAll(data, 0700); err != nil {
		return nil, err
	}
	f, err := exclusiveFile(filepath.Join(data, "profile.lock"))
	if err != nil {
		return nil, fmt.Errorf("cannot open this profile exclusively, close WebApps and try again: %w", err)
	}
	return f, nil
}
