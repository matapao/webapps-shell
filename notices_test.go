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
	// go.mod requires every module the build uses (indirect ones too): a
	// module named at another version, or no longer used, is out of date.
	mod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	required := map[string]bool{}
	block := false
	for line := range strings.SplitSeq(string(mod), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) >= 2 && f[0] == "require" && f[1] == "(":
			block = true
		case block && len(f) > 0 && f[0] == ")":
			block = false
		case block && len(f) >= 2:
			required[f[0]+" "+f[1]] = true
		case len(f) >= 3 && f[0] == "require":
			required[f[1]+" "+f[2]] = true
		}
	}
	for m := range named {
		if !required[m] {
			t.Errorf("notices.txt names %s, which go.mod doesn't require: run python3 -I installers/notices.py", m)
		}
	}
}
