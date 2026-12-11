//go:build !windows

package agentruntimes

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const pathMark = "@@webapps-shell-path@@"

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
	// Interactive and login, as a terminal's shell is: that is where nvm and its kind are set up.
	cmd := exec.CommandContext(ctx, sh, "-ilc", script) //nolint:gosec // the person's own shell, from their own SHELL
	cmd.WaitDelay = time.Second
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	_, rest, ok := strings.Cut(string(out), pathMark)
	login, _, ok2 := strings.Cut(rest, pathMark)
	if err != nil {
		return fmt.Errorf("asking %s for its PATH: %w: %s", sh, err, strings.TrimSpace(stderr.String()))
	}
	if !ok || !ok2 {
		return fmt.Errorf("%s printed no PATH", sh)
	}
	return os.Setenv("PATH", mergePath(login, os.Getenv("PATH")))
}

// mergePath is first's folders in their order, then those of then it lacks.
func mergePath(first, then string) string {
	seen := map[string]bool{}
	var dirs []string
	for _, d := range filepath.SplitList(first + string(os.PathListSeparator) + then) {
		if d != "" && !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	return strings.Join(dirs, string(os.PathListSeparator))
}
