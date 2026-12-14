package agentruntimes

import (
	"os"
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
