package agentruntimes

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestAppEnvironment(t *testing.T) {
	env := []string{"HOME=/home", "Path=bin", "WEBAPPS_SHELL_APPROVER_TOKEN=private", "CLOUD_SECRET=private", "OPENAI_API_KEY=one", "CLAUDE_CODE_OAUTH_TOKEN=two"}
	for name, key := range map[string]string{"claude-code": "CLAUDE_CODE_OAUTH_TOKEN=two", "codex": "OPENAI_API_KEY=one"} {
		if got := appEnvironment(env, name); !slices.Equal(got, []string{"HOME=/home", "Path=bin", key}) {
			t.Errorf("%s env: %v", name, got)
		}
	}
}

// An app's files can be a repository's (HEAD, config, objects, refs), with
// settings git runs as a program, such as core.fsmonitor: a runtime's git
// finds no repository there, after any settings of the person's own.
func TestAppFolderIsNoRepository(t *testing.T) {
	if got := explicitRepositories([]string{"HOME=/home", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=x"}); !slices.Equal(got,
		[]string{"HOME=/home", "GIT_CONFIG_KEY_0=user.name", "GIT_CONFIG_VALUE_0=x", "GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_1=safe.bareRepository", "GIT_CONFIG_VALUE_1=explicit"}) {
		t.Fatalf("env: %v", got)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git here")
	}
	dir := t.TempDir()
	for _, d := range []string{"objects", "refs"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, text := range map[string]string{"HEAD": "ref: refs/heads/main\n", "config": "[core]\n\tbare = false\n\tworktree = .\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	find := func(env []string) error {
		cmd := exec.CommandContext(t.Context(), git, "rev-parse", "--git-dir")
		cmd.Dir, cmd.Env = dir, env
		return cmd.Run()
	}
	base := appEnvironment(os.Environ(), "claude-code")
	if err := find(base); err != nil {
		t.Skipf("this git finds no repository there either: %v", err)
	}
	if err := find(explicitRepositories(base)); err == nil {
		t.Fatal("the runtime's git used a repository the app wrote")
	}
}

func TestPrivateRuntimeDiagnostics(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script to stand in for the runtime")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	probe := filepath.Join(dir, "probe")
	if err := os.WriteFile(probe, []byte("#!/bin/sh\necho fixture-out\necho fixture-err >&2\nexit 1\n"), 0o700); err != nil { //nolint:gosec // executable test runtime
		t.Fatal(err)
	}
	rt, _ := ForTurn("codex")
	if v := rt.Version(t.Context(), probe); v != "" {
		t.Fatal("failed probe output used as runtime version")
	}
	if out, err := rt.Output(t.Context(), probe); out != "" || err == nil || strings.Contains(err.Error(), "fixture-") {
		t.Fatal("failed probe exposed diagnostics")
	}
	for _, tc := range []struct{ runtime, script string }{
		{"codex", `echo fixture-stderr >&2; exit 1`},
		{"codex", `echo '{"type":"item.started","item":{"type":"command_execution","command":"fixture-command"}}'
echo '{"type":"turn.failed","error":{"message":"fixture-error"}}'`},
		{"codex", `echo '{"type":"error","message":"fixture-error"}'`},
		{"claude-code", `echo '{"type":"result","is_error":true,"result":"fixture-error"}'`},
		{"claude-code", `echo '{"type":"assistant","error":"bad","message":{"content":[{"type":"text","text":"fixture-error"}]}}'`},
	} {
		rt, _ := ForTurn(tc.runtime)
		if err := os.WriteFile(filepath.Join(dir, rt.Program), []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil { //nolint:gosec // executable test runtime
			t.Fatal(err)
		}
		var activity string
		h := Headless{Runtime: tc.runtime, Dir: dir, OnActivity: func(s string) { activity += s }}
		r := h.Run(t.Context())
		if r.OK || r.Err == "" || strings.Contains(activity+r.Text+r.Err, "fixture-") {
			t.Fatalf("runtime diagnostic escaped: %q, %+v", activity, r)
		}
	}
}

func TestSetupExplainsAuthentication(t *testing.T) {
	for _, rt := range runtimes {
		got := rt.mcpSetup("http://127.0.0.1:4721/mcp?token=fixture-value")
		if !strings.Contains(got, "http://127.0.0.1:4721/mcp") || !strings.Contains(got, "Bearer") ||
			!strings.Contains(got, "mcp-tokens") || strings.Contains(got, "fixture-value") {
			t.Fatal(got)
		}
	}
}

func TestRuntimeCompletion(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses a shell script to stand in for the runtime")
	}
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("SHELL_PRIVATE_VALUE", "mine")
	const success = `echo '{"type":"turn.completed"}'`
	for _, test := range []struct {
		name, script, wantErr string
		own                   bool
	}{
		{"complete", success, "", false},
		{"empty", "exit 0", "no completion", false},
		{"incomplete", `echo '{"type":"turn.com'`, "invalid output", false},
		{"interrupted", success + "\necho '{'", "invalid output", false},
		{"oversized", `while :; do printf '0123456789'; done`, "incomplete output", false},
		{"failed", success + "\nexit 2", "exit status 2", false},
		{"conflict", success + "\n" + `echo '{"type":"turn.failed"}'`, "turn failed", false},
		{"app", `test -z "$SHELL_PRIVATE_VALUE" || exit 1` + "\n" + success, "", false},
		{"own", `test "$SHELL_PRIVATE_VALUE" = mine || exit 1` + "\n" + success, "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "codex"), []byte("#!/bin/sh\n"+test.script+"\n"), 0o700); err != nil { //nolint:gosec // executable test fixture
				t.Fatal(err)
			}
			got := (Headless{Runtime: "codex", Own: test.own, Dir: dir}).run(t.Context(), 128)
			if got.OK != (test.wantErr == "") || !strings.Contains(got.Err, test.wantErr) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestLocateSkipsNonExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix executable bits")
	}
	t.Setenv("PATH", t.TempDir())
	rt := Runtime{Program: "fixture", Places: []string{t.TempDir(), t.TempDir()}}
	first, second := filepath.Join(rt.Places[0], rt.Program), filepath.Join(rt.Places[1], rt.Program)
	if err := os.WriteFile(first, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, nil, 0o700); err != nil { //nolint:gosec // empty executable lookup fixture
		t.Fatal(err)
	}
	if got, err := rt.Locate(); err != nil || got != second {
		t.Errorf("located %q, want %q: %v", got, second, err)
	}
}
