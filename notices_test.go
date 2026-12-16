package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The program carries the licenses of every module compiled into it
// (internal/shell/page/notices.txt, written by installers/notices.py), and
// names no module it doesn't depend on. go list reads only the module cache.
func TestNotices(t *testing.T) {
	b, err := os.ReadFile("internal/shell/page/notices.txt")
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for line := range strings.SplitSeq(string(b), "\n") {
		if rest, ok := strings.CutPrefix(line, "Module: "); ok {
			named[rest] = true
		}
	}
	list := func(args ...string) []string {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), "go", args...) //nolint:gosec // the go command with fixed arguments
		cmd.Env = append(os.Environ(), "GOPROXY=off", "GOFLAGS=-mod=readonly", "CGO_ENABLED=0")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go %s: %v", strings.Join(args, " "), err)
		}
		return strings.Fields(strings.ReplaceAll(string(out), " ", "@"))
	}
	seen := map[string]bool{}
	for _, m := range list("list", "-deps", "-f", "{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}}{{end}}{{end}}", ".") {
		if !seen[m] && !named[strings.Replace(m, "@", " ", 1)] {
			seen[m] = true
			t.Errorf("%s is compiled in, and its license isn't in notices.txt: run python3 -I installers/notices.py", m)
		}
	}
	required := map[string]bool{}
	for _, m := range list("list", "-m", "-f", "{{if not .Main}}{{.Path}} {{.Version}}{{end}}", "all") {
		required[strings.Replace(m, "@", " ", 1)] = true
	}
	for m := range named {
		if !required[m] {
			t.Errorf("notices.txt names %s, which isn't a dependency at that version: run python3 -I installers/notices.py", m)
		}
	}
}
