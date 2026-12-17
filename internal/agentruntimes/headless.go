package agentruntimes

// The harness a turn's runtime runs in: the shell starts its official command
// headless, as it is, with the prompt on stdin, and adds its MCP server to the
// runtime's harness. An app's turn gets that and nothing else (Claude Code's
// --mcp-config and --allowedTools mcp__webapps, Codex's
// -c mcp_servers.webapps.url and its default_tools_approval_mode=approve):
// every other MCP server and connector of the person's is kept out of it, as
// the tools an app's turn has are the shell's to give, never what the person
// set up for their own use (Claude Code's --strict-mcp-config, which leaves out
// their claude.ai connectors too; Codex's --ignore-user-config, its config.toml
// with its MCP servers and plugins, and features.apps=false, their ChatGPT
// apps). The shell's own chat uses the person's Claude Code or Codex (Own)
// with the shell's MCP server added. Codex keeps their settings except for
// the Pages and Sites connectors. Claude Code asks its own permission
// questions through PermissionTool. The shell reads the events, JSON lines, as
// they come. What has quotes or many lines (Claude Code's MCP config and
// instructions) goes in a file the command reads, so the arguments pass any
// launcher unchanged, npm's .cmd ones on Windows too.

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/matapao/webapps-shell/internal/textutil"
)

// turnRuntimes is the turn API's name for each runtime.
var turnRuntimes = map[string]string{"claude-code": "claude", "codex": "codex"}

// ForTurn is the runtime the turn API names: claude-code or codex.
func ForTurn(name string) (Runtime, bool) {
	key, ok := turnRuntimes[name]
	if !ok {
		return Runtime{}, false
	}
	return Lookup(key)
}

// Headless is one headless run of a runtime, for a turn or an ask of one.
type Headless struct {
	Runtime      string // the turn API's name: claude-code | codex
	Dir          string // the folder it works in
	Prompt       string
	Instructions []string
	Session      string // the session it goes on in, or ""
	Model        string
	MCPURL       string // the shell's MCP server for it
	// Own: the person's own harness, as they set it up, for the shell's chat; not an app's turn.
	Own bool
	// AppFiles means the owner's editor is working in app-provided files.
	AppFiles bool
	// Helper accepts owner progress but uses the isolated, fresh-turn configuration.
	Helper bool
	// DataOnly is a fresh action conversation, a delegated question or a choice from a fixed list.
	// Limit native tools for this invocation. The CLI still owns its OS permissions.
	DataOnly bool
	// PermissionTool: the MCP tool that answers Claude Code's permission questions, or "".
	PermissionTool string
	OnSession      func(id string)      // told its session, as it starts
	OnActivity     func(text string)    // told what it does, a line at a time
	OnProgress     func(map[string]any) // owner only, replaces OnActivity
}

// Result is how a headless run ended.
type Result struct {
	OK        bool
	Text, Err string
}

// args is how the shell starts each runtime headless for a turn: its
// program's arguments, the prompt on stdin, its events as JSON lines. files is
// a folder of the run's own for what the runtime reads from a file.
func (h Headless) args(files string) ([]string, error) {
	if h.DataOnly && (h.Own || h.Helper || h.AppFiles || h.Session != "" || h.Model != "" || h.PermissionTool != "") {
		return nil, fmt.Errorf("invalid action configuration")
	}
	for _, v := range []string{h.Model, h.Session} {
		if v != "" && !plainID.MatchString(v) {
			return nil, fmt.Errorf("invalid model or session")
		}
	}
	switch h.Runtime {
	case "codex":
		// A value -c can't read as TOML is a string: the address and the mode, unquoted. The server's tools are
		// approved in Codex as Claude Code's --allowedTools allows them: headless, Codex refuses a tool it would
		// ask about, and the shell's own gates hold whatever asks first.
		args := []string{"exec", "--json", "--skip-git-repo-check"}
		if h.Own {
			// Keep app creation local. Disable only ChatGPT Pages and Sites for this invocation.
			args = append(args, "-c", "apps.connector_openai_pages.enabled=false",
				"-c", "apps.connector_20205bf7d4e99a89d7154bb849718324.enabled=false")
		} else {
			args = append(args, "--ignore-user-config", "-c", "features.apps=false")
		}
		if h.DataOnly {
			args = append(args, "--ephemeral", "-c", "web_search=disabled")
			for _, feature := range []string{"shell_tool", "unified_exec", "browser_use", "computer_use", "multi_agent", "multi_agent_v2", "view_image", "image_generation", "goals"} {
				args = append(args, "--disable", feature)
			}
		}
		args = append(args, "-c", "mcp_servers.webapps.url="+h.MCPURL, "-c", "mcp_servers.webapps.default_tools_approval_mode=approve")
		if h.Model != "" {
			args = append(args, "-m", h.Model)
		}
		if h.Session != "" {
			args = append(args, "resume", h.Session)
		}
		return append(args, "-"), nil
	default:
		cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"webapps": map[string]any{"type": "http", "url": h.MCPURL}}})
		mcpFile := filepath.Join(files, "mcp.json")
		if err := os.WriteFile(mcpFile, cfg, 0o600); err != nil {
			return nil, err
		}
		args := []string{"-p", "--output-format", "stream-json", "--verbose", "--mcp-config", mcpFile}
		if !h.Own || h.AppFiles {
			args = append(args, "--setting-sources", "user")
		}
		if !h.Own {
			args = append(args, "--strict-mcp-config", "--allowedTools", "mcp__webapps")
		}
		if h.DataOnly {
			args = append(args, "--tools", "", "--disable-slash-commands", "--no-session-persistence")
		}
		if h.PermissionTool != "" {
			args = append(args, "--permission-prompt-tool", h.PermissionTool)
		}
		if len(h.Instructions) > 0 {
			instructions := filepath.Join(files, "instructions.md")
			if err := os.WriteFile(instructions, []byte(strings.Join(h.Instructions, "\n\n")), 0o600); err != nil {
				return nil, err
			}
			args = append(args, "--append-system-prompt-file", instructions)
		}
		if h.Model != "" {
			args = append(args, "--model", h.Model)
		}
		if h.Session != "" {
			args = append(args, "--resume", h.Session)
		}
		return args, nil
	}
}

// Run runs the runtime to its end, telling what it does as it goes.
func (h Headless) Run(ctx context.Context) Result {
	return h.run(ctx, 64<<20)
}

func (h Headless) input() string {
	// Older chat and maker sessions may predate the current app instructions.
	if h.Runtime == "codex" && len(h.Instructions) > 0 && (h.Own || h.Session == "") {
		return strings.Join(h.Instructions, "\n\n") + "\n\n" + h.Prompt
	}
	return h.Prompt
}

func (h Headless) run(ctx context.Context, maxEvent int) Result {
	if h.Helper && (h.Own || h.Dir == "" || h.Session != "" || h.Model != "" || h.PermissionTool != "" || h.OnSession != nil || h.MCPURL == "") {
		return Result{Err: "Invalid helper configuration"}
	}
	rt, ok := ForTurn(h.Runtime)
	if !ok {
		return Result{Err: "unknown agent runtime"}
	}
	prog, err := rt.Locate()
	if err != nil {
		return Result{Err: err.Error()}
	}
	env := os.Environ()
	if !h.Own {
		env = appEnvironment(env, h.Runtime)
	}
	if h.Helper {
		// Check only this runtime, in the same scratch folder and with the
		// same filtered environment. Discard both streams of the probe.
		check, stop := context.WithTimeout(ctx, 20*time.Second)
		cmd, err := Command(check, h.Dir, prog, rt.Auth...)
		if err == nil {
			cmd.Env = env
			err = Ended(cmd, cmd.Run())
		}
		stop()
		if err != nil {
			return Result{Err: rt.Name + " is unavailable"}
		}
	}
	files := ""
	if h.Runtime != "codex" { // Claude Code reads its MCP config and instructions from files of the run
		if files, err = os.MkdirTemp("", "webapps-shell-run-"); err != nil {
			return Result{Err: "Could not create the runtime's temporary folder"}
		}
		defer func() { _ = os.RemoveAll(files) }()
	}
	argv, err := h.args(files)
	if err != nil {
		return Result{Err: rt.Name + ": could not prepare the runtime settings"}
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd, err := Command(runCtx, h.Dir, prog, argv...)
	if err != nil {
		return Result{Err: rt.Name + ": " + err.Error()}
	}
	cmd.Stdin = strings.NewReader(h.input())
	cmd.Env = explicitRepositories(env)
	return h.events(ctx, cmd, rt.Name, maxEvent, cancel)
}

func (h Headless) events(ctx context.Context, cmd *exec.Cmd, name string, maxEvent int, cancel context.CancelFunc) Result {
	// Give os/exec a writer so Wait can observe process exit immediately
	// and apply WaitDelay if a child inherited stdout. A StdoutPipe would
	// have to reach EOF before we could safely call Wait.
	out, writer := io.Pipe()
	cmd.Stdout = writer
	if err := cmd.Start(); err != nil {
		return Result{Err: name + ": could not start the runtime"}
	}
	wait := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		_ = writer.Close()
		wait <- err
	}()
	var end Result
	var last string
	var progress *reporter
	if (h.Own || h.Helper || h.DataOnly) && h.OnProgress != nil {
		progress = &reporter{emit: h.OnProgress, tools: make(map[string]string), endpoint: h.MCPURL}
		h.OnActivity = nil
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, min(1<<20, maxEvent)), maxEvent)
	var malformed bool
	for sc.Scan() {
		var ev map[string]any
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			if strings.HasPrefix(strings.TrimSpace(sc.Text()), "{") {
				malformed = true
			}
			continue
		}
		if progress != nil {
			progress.read(h.Runtime, ev)
		}
		h.readEvent(ev, &end, &last)
	}
	scanErr := sc.Err()
	if scanErr != nil {
		cancel()
		_ = out.Close()
	}
	werr := Ended(cmd, <-wait)
	switch {
	case ctx.Err() == context.Canceled:
		return Result{Text: last, Err: "Stopped"}
	case ctx.Err() != nil:
		return Result{Text: last, Err: name + " didn't end in time"}
	case scanErr != nil:
		return Result{Text: last, Err: name + ": incomplete output"}
	case malformed:
		return Result{Text: last, Err: name + ": invalid output event"}
	case end.Err != "" || end.OK && werr == nil:
		if end.Err != "" {
			end.OK = false
		}
		if end.Text == "" {
			end.Text = last
		}
		return end
	case werr != nil:
		return Result{Text: last, Err: fmt.Sprintf("%s: exit status %d", name, cmd.ProcessState.ExitCode())}
	}
	return Result{Err: name + ": no completion event", Text: last}
}

// readEvent reads one line of a runtime's JSON events.
func (h Headless) readEvent(ev map[string]any, end *Result, last *string) {
	say := func(s string) {
		if s = strings.TrimSpace(s); s != "" && h.OnActivity != nil {
			h.OnActivity(textutil.Clip(textutil.FirstLine(s), 200))
		}
	}
	if h.Runtime == "codex" {
		item, _ := ev["item"].(map[string]any)
		switch str(ev, "type") {
		case "thread.started":
			if id := str(ev, "thread_id"); id != "" && h.OnSession != nil {
				h.OnSession(id)
			}
		case "item.started":
			switch str(item, "type") {
			case "command_execution":
				say("Running a command")
			case "mcp_tool_call":
				say(str(item, "tool"))
			}
		case "item.completed":
			if str(item, "type") == "agent_message" {
				*last = str(item, "text")
				say(*last)
			}
		case "turn.completed":
			end.OK, end.Text = true, *last
		case "turn.failed", "error":
			// Codex can reconnect and complete the same turn after this
			// informational event. A real failure still wins over completion.
			if ev["type"] == "error" && reconnect.MatchString(str(ev, "message")) {
				return
			}
			end.Err = "Codex turn failed"
		}
		return
	}
	switch str(ev, "type") {
	case "system":
		if str(ev, "subtype") == "init" && h.OnSession != nil {
			if id := str(ev, "session_id"); id != "" {
				h.OnSession(id)
			}
		}
	case "assistant":
		if ev["error"] != nil {
			end.Err = "Claude Code turn failed"
			return
		}
		msg, _ := ev["message"].(map[string]any)
		parts, _ := msg["content"].([]any)
		for _, p := range parts {
			c, _ := p.(map[string]any)
			switch str(c, "type") {
			case "text":
				*last = str(c, "text")
				say(*last)
			case "tool_use":
				say(strings.TrimPrefix(str(c, "name"), "mcp__webapps__"))
			}
		}
	case "result":
		text := str(ev, "result")
		if ev["is_error"] == true || (str(ev, "subtype") != "success" && str(ev, "subtype") != "") {
			end.Err = "Claude Code turn failed"
			return
		}
		end.OK, end.Text = true, text
	}
}

// An app's runtime uses its login and operating system settings. Credentials
// for unrelated services in the parent's environment do not go with it.
func appEnvironment(env []string, runtime string) []string {
	out := make([]string, 0, len(env))
	for _, line := range env {
		key, _, _ := strings.Cut(line, "=")
		switch strings.ToUpper(key) {
		case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "TMP", "TEMP", "LANG", "LC_ALL", "LC_CTYPE", "TZ", "SYSTEMROOT", "WINDIR", "COMSPEC", "PATHEXT", "APPDATA", "LOCALAPPDATA", "USERPROFILE", "HOMEDRIVE", "HOMEPATH", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "SSL_CERT_FILE", "SSL_CERT_DIR":
		case "CODEX_HOME", "OPENAI_API_KEY", "CODEX_API_KEY":
			if runtime != "codex" {
				continue
			}
		case "CLAUDE_CONFIG_DIR", "ANTHROPIC_API_KEY", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_AUTH_TOKEN":
			if runtime != "claude-code" {
				continue
			}
		default:
			continue
		}
		out = append(out, line)
	}
	return out
}

// explicitRepositories has git, as a runtime asks it what changed in its folder, read only a repository named as
// one, never one it finds: an app's files can be a repository's (HEAD, config, objects, refs), whose settings can
// run a program. It goes after any settings of the person's own in env.
func explicitRepositories(env []string) []string {
	n := 0
	for _, line := range env {
		if key, value, _ := strings.Cut(line, "="); strings.EqualFold(key, "GIT_CONFIG_COUNT") {
			n, _ = strconv.Atoi(value)
		}
	}
	env = slices.DeleteFunc(slices.Clone(env), func(line string) bool {
		key, _, _ := strings.Cut(line, "=")
		return strings.EqualFold(key, "GIT_CONFIG_COUNT")
	})
	i := strconv.Itoa(n)
	return append(env, "GIT_CONFIG_COUNT="+strconv.Itoa(n+1), "GIT_CONFIG_KEY_"+i+"=safe.bareRepository", "GIT_CONFIG_VALUE_"+i+"=explicit")
}
