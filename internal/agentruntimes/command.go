package agentruntimes

import (
	"context"
	"errors"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/matapao/webapps-shell/internal/textutil"
)

// cmdReads is what cmd.exe reads in an argument: on Windows a runtime npm
// installed is a .cmd that cmd.exe runs, so an argument with any of these is
// refused rather than passed to it.
const cmdReads = "&|<>^%!\"\r\n"

// plainID is a model or session as the shell passes it on: a plain id, never
// read as a flag of the runtime.
var plainID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:@/+\[\]-]{0,199}$`)

// Command is a runtime's official command, run as it is in dir: what cmd.exe
// would read refused when it is a .cmd or .bat, as is a network folder, where
// cmd.exe won't start (it starts in the Windows folder instead); and stopping
// it ends what it started too (killTree), not only the launcher.
func Command(ctx context.Context, dir, prog string, args ...string) (*exec.Cmd, error) {
	switch strings.ToLower(filepath.Ext(prog)) {
	case ".cmd", ".bat":
		if strings.HasPrefix(dir, `\\`) || strings.HasPrefix(dir, "//") {
			return nil, errors.New("cmd.exe cannot start a runtime in a network folder")
		}
		for _, a := range args {
			if strings.ContainsAny(a, cmdReads) {
				return nil, errors.New("a runtime argument contains characters reserved by cmd.exe")
			}
		}
	}
	// Runtime.Locate selects the installed program. The prompt goes to stdin.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	cmd := exec.CommandContext(ctx, prog, args...) //nolint:gosec // an agent runtime's official command, found on PATH or where its installer puts it
	cmd.Dir = dir
	ownGroup(cmd)
	cmd.Cancel = func() error { return killTree(cmd) }
	cmd.WaitDelay = 5 * time.Second
	return cmd, nil
}

// Ended is how a command ended: a runtime that exited well, though what it
// started kept its output open past WaitDelay, ended well, and what it
// started is stopped with it.
func Ended(cmd *exec.Cmd, err error) error {
	if err != nil && cmd.ProcessState != nil {
		// An unsuccessful exit masks ErrWaitDelay even when a child
		// inherited stdout. End the group on either kind of failure.
		endLeft(cmd)
		if errors.Is(err, exec.ErrWaitDelay) && cmd.ProcessState.Success() {
			return nil
		}
	}
	return err
}

// SensitiveCommand identifies likely inline credentials before showing a
// command for review. It does not decide what the runtime is allowed to run.
// Short options such as -p and -u mean different things to different tools.
func SensitiveCommand(command string) bool {
	return commandCredential.MatchString(command) || passwordArgument.MatchString(command) || textutil.RedactBasic(command) != command
}

const credentialName = `(?:password|passwd|passphrase|secret|token|bearer|authorization|auth|cookie|credentials?|session(?:[_-]?id)?|(?:access|private|api|secret)[_-]?key|x-[\w-]*key)`

var commandCredential = regexp.MustCompile(`(?i)(?:` +
	`(?:^|[\s'"])--?[\w-]*(?:` + credentialName + `|key|pass|proxy-user)(?:['"]?\s+|=)\S` +
	`|\b[\w-]*` + credentialName + `["']?\s*[:=]\s*\S` +
	`|\bbearer\s+[a-z0-9_.+/-]+|://[^/\s]+@` +
	`|\b(?:sk-[a-z0-9_-]{16,}|ghp_[a-z0-9]{30,}|github_pat_[a-z0-9_]{20,}|AKIA[0-9A-Z]{16}|xox[abp]-[a-z0-9-]{10,})` +
	`|-----BEGIN [A-Z ]*PRIVATE KEY-----)`)

var passwordArgument = regexp.MustCompile(`(?:` +
	`\bcurl\b[^\r\n]*?\s["']?(?:--user[=\s]|-[a-zA-Z]*[uUb])` +
	`|\b(?:mysql|mariadb|sshpass|docker\s+login|podman\s+login)\b[^\r\n]*?\s["']?-p` +
	`|\bsqlcmd\b[^\r\n]*?\s["']?-P)`)
