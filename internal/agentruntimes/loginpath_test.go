//go:build !windows

package agentruntimes

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestMergePath(t *testing.T) {
	if got := mergePath("/a:/b", "/usr/bin:/b::/c"); got != "/a:/b:/usr/bin:/c" {
		t.Fatalf("mergePath = %q", got)
	}
}

func TestInheritedStdoutDoesNotHoldTurn(t *testing.T) {
	dir := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(dir, "wait"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The child inherits stdout and waits for a writer that never arrives.
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	cmd, err := Command(run, dir, "/bin/sh", "-c", `echo '{"type":"turn.completed"}'; /bin/cat <wait &`)
	if err != nil {
		t.Fatal(err)
	}
	cmd.WaitDelay = 100 * time.Millisecond
	r := (Headless{Runtime: "codex"}).events(ctx, cmd, "fixture", 1024, cancel)
	if !r.OK || ctx.Err() != nil {
		t.Fatalf("inherited output kept the turn open: %+v", r)
	}
}

func TestLoginDiagnosticsStayPrivate(t *testing.T) {
	sh := filepath.Join(t.TempDir(), "fixture-path")
	if err := os.WriteFile(sh, []byte("#!/bin/sh\necho fixture-message >&2\nexit 2\n"), 0o700); err != nil { //nolint:gosec // executable test shell
		t.Fatal(err)
	}
	t.Setenv("SHELL", sh)
	if err := UseLoginPath(t.Context()); err == nil || strings.Contains(err.Error(), "fixture-") {
		t.Fatalf("login diagnostics: %v", err)
	}
}

// The person's shell is asked for its PATH, and its folders come first.
func TestUseLoginPath(t *testing.T) {
	dir := t.TempDir()
	sh := filepath.Join(dir, "sh")
	// A stand-in for the person's shell: it prints its argument's script as sh runs it, with a PATH of its own.
	if err := os.WriteFile(sh, []byte("#!/bin/sh\nPATH=/person/bin:/usr/bin\nexport PATH\nshift\nexec /bin/sh -c \"$1\"\n"), 0o700); err != nil { //nolint:gosec // a script the test runs
		t.Fatal(err)
	}
	t.Setenv("SHELL", sh)
	t.Setenv("PATH", "/usr/bin:/bin")
	if err := UseLoginPath(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("PATH"); got != "/person/bin:/usr/bin:/bin" {
		t.Fatalf("PATH = %q", got)
	}
	t.Setenv("SHELL", "relative")
	t.Setenv("PATH", "/usr/bin")
	if err := UseLoginPath(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("PATH"); got != "/usr/bin" {
		t.Fatalf("PATH without a shell = %q", got)
	}
}
