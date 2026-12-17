package agentruntimes

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Each runtime's official command, as it is: the shell's MCP server added and
// nothing else, and no argument with quotes or many lines, so any launcher
// passes them on unchanged; Claude Code reads those from files of the run.
func TestHeadlessArguments(t *testing.T) {
	files := t.TempDir()
	h := Headless{Runtime: "claude-code", Dir: "/work", Instructions: []string{"Be brief.", "Say done."},
		Session: "s-1", Model: "m-1", MCPURL: "http://127.0.0.1:1/mcp/turn/k"}
	args, err := h.args(files)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", "--output-format", "stream-json", "--verbose", "--mcp-config", filepath.Join(files, "mcp.json"),
		"--setting-sources", "user", "--strict-mcp-config", "--allowedTools", "mcp__webapps", "--append-system-prompt-file", filepath.Join(files, "instructions.md"),
		"--model", "m-1", "--resume", "s-1"}
	if !slices.Equal(args, want) {
		t.Fatalf("claude: %q", args)
	}
	cfg, _ := os.ReadFile(filepath.Join(files, "mcp.json")) //nolint:gosec // the test's own temporary folder
	if string(cfg) != `{"mcpServers":{"webapps":{"type":"http","url":"http://127.0.0.1:1/mcp/turn/k"}}}` {
		t.Fatalf("mcp config: %s", cfg)
	}
	if text, _ := os.ReadFile(filepath.Join(files, "instructions.md")); string(text) != "Be brief.\n\nSay done." { //nolint:gosec // the test's own temporary folder
		t.Fatalf("instructions: %q", text)
	}

	h.Runtime = "codex"
	args, _ = h.args(files)
	want = []string{"exec", "--json", "--skip-git-repo-check", "--ignore-user-config", "-c", "features.apps=false",
		"-c", "mcp_servers.webapps.url=http://127.0.0.1:1/mcp/turn/k",
		"-c", "mcp_servers.webapps.default_tools_approval_mode=approve", "-m", "m-1", "resume", "s-1", "-"}
	if !slices.Equal(args, want) {
		t.Fatalf("codex: %q", args)
	}
	for _, a := range args {
		if strings.ContainsAny(a, "\"\n") {
			t.Fatalf("an argument with quotes or lines: %q", a)
		}
	}
}

// The shell's own chat is the person's own harness: nothing of theirs is kept
// out, and Claude Code's permission questions go to the shell's tool.
func TestOwnHarness(t *testing.T) {
	files := t.TempDir()
	h := Headless{Runtime: "claude-code", MCPURL: "http://127.0.0.1:1/mcp/turn/k", Own: true, PermissionTool: "mcp__webapps__permission"}
	args, err := h.args(files)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"-p", "--output-format", "stream-json", "--verbose", "--mcp-config", filepath.Join(files, "mcp.json"),
		"--permission-prompt-tool", "mcp__webapps__permission"}
	if !slices.Equal(args, want) {
		t.Fatalf("claude: %q", args)
	}
	// Making an app, it works in the app's files, whose settings are the app's, never its own.
	h.AppFiles = true
	args, _ = h.args(files)
	want = slices.Insert(want, 6, "--setting-sources", "user")
	if !slices.Equal(args, want) {
		t.Fatalf("claude making an app: %q", args)
	}
	h.AppFiles = false
	h.Runtime, h.PermissionTool = "codex", ""
	args, _ = h.args(files)
	want = []string{"exec", "--json", "--skip-git-repo-check", "-c", "mcp_servers.webapps.url=http://127.0.0.1:1/mcp/turn/k",
		"-c", "mcp_servers.webapps.default_tools_approval_mode=approve", "-"}
	if !slices.Equal(args, want) {
		t.Fatalf("codex: %q", args)
	}
}

// A model or session is a plain id: one a runtime would read as a flag, or
// cmd.exe as a command, is refused; and so is any argument cmd.exe would read
// when the runtime is a .cmd.
func TestPlainArguments(t *testing.T) {
	for _, bad := range []string{"--dangerously-skip-permissions", `x" & calc & "`, "a b", "%PATH%"} {
		if _, err := (Headless{Runtime: "claude-code", Session: bad}).args(t.TempDir()); err == nil {
			t.Fatalf("session %q passed", bad)
		}
		if _, err := (Headless{Runtime: "codex", Model: bad}).args(""); err == nil {
			t.Fatalf("model %q passed", bad)
		}
	}
	for _, good := range []string{"claude-opus-5-5", "opus[1m]", "gpt-5.5", "0199a5c2-7f3e-7b1a-9c1d-2e3f4a5b6c7d"} {
		if _, err := (Headless{Runtime: "codex", Model: good, Session: good}).args(""); err != nil {
			t.Fatalf("%q refused: %v", good, err)
		}
	}
	if _, err := Command(t.Context(), `C:\work`, `C:\npm\codex.cmd`, "exec", `a & b`); err == nil {
		t.Fatal("a .cmd given what cmd.exe reads")
	}
	if _, err := Command(t.Context(), `\\server\profiles\work`, `C:\npm\codex.cmd`, "exec"); err == nil {
		t.Fatal("a .cmd in a network folder")
	}
	if _, err := Command(t.Context(), `C:\work`, `C:\npm\codex.cmd`, "exec", "-c", "mcp_servers.webapps.url=http://127.0.0.1:1/mcp/turn/k", "-"); err != nil {
		t.Fatalf("the shell's own arguments: %v", err)
	}
}

// When it isn't found, the official install line for this system.
func TestInstallLine(t *testing.T) {
	for _, key := range []string{"claude", "codex"} {
		r, _ := Lookup(key)
		if line := r.InstallLine(); !strings.Contains(line, "install") {
			t.Fatalf("%s: %q", key, line)
		}
	}
}
