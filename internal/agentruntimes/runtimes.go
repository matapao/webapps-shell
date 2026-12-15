// Package agentruntimes runs the agent runtimes the shell coordinates, Claude
// Code and Codex, which do the agent's part: where their installers put them,
// whether they are signed in, and the headless harness a turn runs one in.
package agentruntimes

// Agent runtimes. A runtime is one more client kind of the graph: behind a
// node it is handed the input as a prompt and its final answer comes back,
// like any other client. Which runtime it is changes only how it is found and
// started; the graph, the gates and the approvals API are the same for all.
// Supported: Claude Code and Codex, through their stable headless modes
// (claude -p, codex exec).
//
// What a runtime does while it works (its own tools, its own model provider)
// is governed by the runtime's own settings; the shell governs what goes in
// (the outbox) and what comes out (the inbox). A runtime can also use the
// graph itself, as an MCP client: then each of its calls is gated too.

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// Runtime is one agent runtime: how it is found, signed in and run headless.
type Runtime struct {
	Name    string
	Program string            // looked up on PATH, then in Places
	Places  []string          // where its official installers put it; ~ is the home folder
	Install map[string]string // its official install line, by GOOS ("" for the rest)
	Auth    []string          // arguments that exit 0 when it is signed in
	Login   string            // what to run to sign in
	AddMCP  string            // how to connect it to the shell as an MCP client (%s = MCP URL)
	// Headless runs one prompt (read from stdin) and prints the final answer.
	// mode is the client's "mode": how much the runtime may do on its own.
	Headless []string
}

var installDirs = []string{"~/.local/bin", "/opt/homebrew/bin", "/usr/local/bin", "~/AppData/Roaming/npm"}

var runtimes = map[string]Runtime{
	"claude": {Name: "Claude Code", Program: "claude",
		Places:  installDirs,
		Install: map[string]string{"windows": `powershell -c "irm https://claude.ai/install.ps1 | iex"`, "": "curl -fsSL https://claude.ai/install.sh | bash"},
		Auth:    []string{"auth", "status"}, Login: "claude auth login",
		AddMCP:   "claude mcp add --transport http webapps %s",
		Headless: []string{"-p", "--output-format", "text"}},
	"codex": {Name: "Codex", Program: "codex",
		Places:  installDirs,
		Install: map[string]string{"darwin": "brew install --cask codex", "": "npm install -g @openai/codex"},
		Auth:    []string{"login", "status"}, Login: "codex login",
		AddMCP:   "codex mcp add webapps --url %s",
		Headless: []string{"exec", "--skip-git-repo-check", "-"}},
}

// InstallLine is how to install it on this system, with its official installer.
func (r Runtime) InstallLine() string {
	if line, ok := r.Install[runtime.GOOS]; ok {
		return line
	}
	return r.Install[""]
}

// Lookup is the runtime of a key: claude or codex.
func Lookup(key string) (Runtime, bool) {
	r, ok := runtimes[key]
	return r, ok
}

// Locate finds a runtime's program: on PATH first, then where its installers
// put it, on Linux, macOS and Windows alike.
func (r Runtime) Locate() (string, error) {
	if p, err := exec.LookPath(r.Program); err == nil {
		return p, nil
	}
	home, _ := os.UserHomeDir()
	names := []string{r.Program}
	if runtime.GOOS == "windows" {
		names = []string{r.Program + ".exe", r.Program + ".cmd"}
	}
	for _, dir := range r.Places {
		if rest, ok := strings.CutPrefix(dir, "~/"); ok {
			dir = filepath.Join(home, rest)
		}
		for _, n := range names {
			p := filepath.Join(filepath.FromSlash(dir), n)
			if !filepath.IsAbs(p) {
				continue
			}
			if executable, err := exec.LookPath(p); err == nil {
				return executable, nil
			}
		}
	}
	return "", fmt.Errorf("%s (%s) not found on PATH or in its usual places", r.Name, r.Program)
}

// Version is what the runtime's program at p says its version is.
func (r Runtime) Version(ctx context.Context, p string) string {
	v, _ := runQuiet(ctx, p, "--version")
	return strings.TrimSpace(v)
}

// SignedIn reports whether the runtime's program at p says it is signed in.
func (r Runtime) SignedIn(ctx context.Context, p string) bool {
	_, err := runQuiet(ctx, p, r.Auth...)
	return err == nil
}

// Output is what the runtime's program at p writes when run with args, as
// SignedIn runs it: its own command, a short while at most.
func (r Runtime) Output(ctx context.Context, p string, args ...string) (string, error) {
	return runQuiet(ctx, p, args...)
}

// ------------------------------------------------------------ report ---

// Report is `webapps-shell runtimes`: what is installed, whether it is
// signed in, and how to use it either way round.
func Report(mcpURL string) {
	ctx := context.Background()
	for _, key := range []string{"claude", "codex"} {
		r := runtimes[key]
		p, err := r.Locate()
		if err != nil {
			fmt.Printf("%s: %v\n\n", r.Name, err)
			continue
		}
		version := r.Version(ctx, p)
		auth := "signed in"
		if !r.SignedIn(ctx, p) {
			auth = "not signed in (run: " + r.Login + ")"
		}
		fmt.Printf("%s %s\n  program: %s\n  %s\n", r.Name, version, p, auth)
		fmt.Println(r.mcpSetup(mcpURL))
		fmt.Printf("  put it behind a node:   {\"kind\": \"runtime\", \"runtime\": %q}\n\n", key)
	}
}

func (r Runtime) mcpSetup(address string) string {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.Path != "/mcp" || (u.Scheme != "http" && u.Scheme != "https") {
		return "  Supply the local WebApps /mcp address to see the setup command."
	}
	return fmt.Sprintf("  use the graph from it:  "+r.AddMCP+"\n", u.Scheme+"://"+u.Host+"/mcp") +
		"  Bearer authentication is required. In this client's secret settings, use a separate line from mcp-tokens in the WebApps data folder. Keep the token private."
}

func runQuiet(ctx context.Context, p string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	cmd, err := Command(ctx, "", p, args...)
	if err != nil {
		return "", err
	}
	// Diagnostics from a failed probe are private, even if the command
	// printed them to stdout. Do not retain stderr on an ExitError either.
	var out strings.Builder
	cmd.Stdout = &out
	if err := Ended(cmd, cmd.Run()); err != nil {
		return "", fmt.Errorf("runtime command failed")
	}
	return out.String(), nil
}
