//go:build !windows

package agentruntimes

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const pathMark = "@@webapps-shell-path@@"

// systemPath is the PATH a program opened from the Dock or a desktop menu
// starts with: the person's shell is asked from it, so what it answers is
// what their setup adds, not what started this shell.
const systemPath = "/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin"

// UseLoginPath puts on this process's PATH the folders the person's own shell
// puts there. Opened from the Dock, Finder or a desktop menu, the shell gets the
// system's folders alone, while Claude Code and Codex are often where only the
// person's shell setup finds them (nvm, another version manager, npm's global
// folder), with the node they run on beside them. The shell's lookups and the
// runtimes it starts inherit it. It changes nothing, and says why, when the
// person's shell can't be asked within 15 seconds (the first start after the
// computer starts can take several).
func UseLoginPath(ctx context.Context) error {
	sh := os.Getenv("SHELL")
	if !filepath.IsAbs(sh) {
		return nil
	}
	script := `printf '` + pathMark + `%s` + pathMark + `' "$PATH"`
	if filepath.Base(sh) == "fish" {
		script = `printf '` + pathMark + `%s` + pathMark + `' (string join : $PATH)`
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	// Only the owner's absolute login shell and a fixed PATH-reading script.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(ctx, sh, "-ilc", script) //nolint:gosec // the person's own shell, from their own SHELL
	NoConsole(cmd)
	cmd.WaitDelay = time.Second
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "PATH=") }), "PATH="+systemPath)
	var out strings.Builder
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return errors.New("could not read PATH from the login shell")
	}
	_, rest, ok := strings.Cut(out.String(), pathMark)
	login, _, ok2 := strings.Cut(rest, pathMark)
	if !ok || !ok2 {
		return errors.New("the login shell printed no PATH")
	}
	return os.Setenv("PATH", mergePath(login, os.Getenv("PATH")))
}

// mergePath is the PATH of a shell started with start, whose person's shell
// has login. A folder only start has was chosen for this start (another
// version in that terminal, a test's stand-in for a runtime): those come
// first, then login's folders in their order. Opened from the Dock, start has
// the system's folders alone, which login has too.
func mergePath(login, start string) string {
	inLogin := map[string]bool{}
	for _, d := range filepath.SplitList(login) {
		inLogin[d] = true
	}
	seen := map[string]bool{}
	var dirs []string
	add := func(d string) {
		if d != "" && !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	for _, d := range filepath.SplitList(start) {
		if !inLogin[d] {
			add(d)
		}
	}
	for _, d := range filepath.SplitList(login) {
		add(d)
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}
