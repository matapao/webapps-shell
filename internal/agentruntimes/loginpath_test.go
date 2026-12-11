//go:build !windows

package agentruntimes

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestMergePath(t *testing.T) {
	if got := mergePath("/a:/b", "/usr/bin:/b::/c"); got != "/a:/b:/usr/bin:/c" {
		t.Fatalf("mergePath = %q", got)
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
