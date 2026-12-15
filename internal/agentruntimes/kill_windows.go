//go:build windows

package agentruntimes

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
)

// ownGroup: on Windows, taskkill /T finds what the runtime started.
func ownGroup(*exec.Cmd) {}

// endLeft: on Windows what an ended runtime left is no longer its tree, and
// its id may be another process's by now, so nothing is killed by it.
func endLeft(*exec.Cmd) {}

// killTree ends the runtime and every process it started: a runtime npm
// installed runs as cmd.exe starting node, and killing cmd.exe alone leaves
// node working. It is Windows' own taskkill, never one found on PATH.
func killTree(cmd *exec.Cmd) error {
	taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	// Use the OS utility with the shell's own numeric child PID.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	return exec.Command(taskkill, "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)).Run() //nolint:gosec,noctx // Windows' own taskkill, on the shell's own child, as it is cancelled
}
