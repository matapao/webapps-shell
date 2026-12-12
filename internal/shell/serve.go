package shell

// Running the shell: serving it on its address, and opening it in the
// person's browser.

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
}

// Serve runs the shell until ctx ends, its HTTP server fails or, with Stdio,
// the stdio client ends.
func Serve(ctx context.Context, o Options) error {
	ctx, stop := context.WithCancel(ctx) // however it ends, its turns end with it
	defer stop()
	if err := os.MkdirAll(o.Data, 0o700); err != nil {
		return err
	}
	if _, err := InstallShipped(o.Data); err != nil { // before the apps' graphs are placed
		return err
	}
	if o.Rules == "" {
		o.Rules = filepath.Join(o.Data, "rules.json")
	}
	if o.Log == "" {
		o.Log = filepath.Join(o.Data, "log.jsonl")
	}
	var g *graph.Graph
	var err error
	if o.Graph != "" {
		g, err = graph.Load(o.Graph, nil)
	} else {
		g, err = graph.Load("", []byte(`{"name":"webapps-shell"}`))
	}
	if err != nil {
		return err
	}
	srv, err := gates.NewServer(g, gates.Options{MaxChars: o.MaxChars, GraphTools: o.GraphTools, AskIn: o.AskIn})
	if err != nil {
		return err
	}
	if err := srv.LoadRules(o.Rules); err != nil {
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
			if err := s.remote.start(ctx, s.hosts(mux)); err != nil {
				slog.Warn("remote devices not started", "err", err)
			}
		}()
	}
	done := make(chan error, 2)
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", o.Addr)
	if err != nil {
		if !o.Stdio {
			return err
		}
		slog.Warn("HTTP not started; stdio only", "err", err)
	} else {
		hs := &http.Server{Handler: s.hosts(mux), ReadHeaderTimeout: 30 * time.Second}
		go func() { done <- hs.Serve(ln) }()
		slog.Info("MCP (Streamable HTTP)", "url", "http://"+o.Addr+"/mcp")
		slog.Info("approvals API", "url", "http://"+o.Addr+"/boxes", "askedInClient", o.AskIn)
		slog.Info("data", "folder", o.Data)
		fmt.Fprintf(os.Stderr, "open %s\n", s.URL())
	}

	// Discoveries the graph file configures run in the background, so no
	// client waits on an upstream. What they find waits in the inbox.
	go srv.StartDiscoveries() //nolint:contextcheck // a call runs on its own time, with its own timeout (Request.Send), not its caller's

	if o.Stdio {
		go func() { done <- srv.RunStdio(ctx) }()
	}
	select {
	case err = <-done:
	case <-ctx.Done():
	}
	// The turns end with the shell: each runtime stopped, and what it started.
	stop()
	s.turns.running.Wait()
	return err
}

// ------------------------------------------------------------- open ---

// Open makes sure a shell answers at addr, starting one in the background
// when none does, and opens its page in the person's browser.
func Open(ctx context.Context, addr, data, app string) error {
	up := func() bool {
		req, err := http.NewRequestWithContext(ctx, "GET", "http://"+addr+"/shell/index.html", nil)
		if err != nil {
			return false
		}
		c := http.Client{Timeout: time.Second}
		res, err := c.Do(req)
		if err != nil {
			return false
		}
		_ = res.Body.Close()
		return res.StatusCode == 200
	}
	if !up() {
		self, err := os.Executable()
		if err != nil {
			return err
		}
		logf, _ := os.OpenFile(filepath.Join(data, "shell.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // the log in the shell's data folder
		// The shell itself, started to outlive this command.
		cmd := exec.CommandContext(context.WithoutCancel(ctx), self, "serve", "-addr", addr, "-data", data) //nolint:gosec // the shell's own program
		if logf != nil {
			cmd.Stdout, cmd.Stderr = logf, logf
		}
		detach(cmd)
		if err := cmd.Start(); err != nil {
			return err
		}
		_ = cmd.Process.Release()
		wait, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		for !up() {
			if wait.Err() != nil {
				return fmt.Errorf("the shell didn't start at %s: see %s", addr, filepath.Join(data, "shell.log"))
			}
			time.Sleep(200 * time.Millisecond)
		}
	}
	tok, err := readToken(data)
	if err != nil {
		return err
	}
	page := "http://" + addr + "/#token=" + tok
	if app != "" {
		page += "&app=" + url.QueryEscape(app)
	}
	return browse(ctx, page)
}

func browse(ctx context.Context, page string) error {
	switch runtime.GOOS {
	case "darwin":
		return exec.CommandContext(ctx, "open", page).Run() //nolint:gosec // the shell's own address, opened in the person's browser
	case "windows":
		return exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", page).Run() //nolint:gosec // the shell's own address, as above
	default:
		return exec.CommandContext(ctx, "xdg-open", page).Run() //nolint:gosec // the shell's own address, as above
	}
}
