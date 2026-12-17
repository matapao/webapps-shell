//go:build windows

package agentruntimes

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

// NoConsole keeps a headless child off the desktop and independent of
// the caller's terminal. Its standard handles still carry the protocol.
func NoConsole(cmd *exec.Cmd) {
	const createNoWindow = 0x08000000
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.CreationFlags |= createNoWindow
}

func prepareRuntime(ctx context.Context, cmd *exec.Cmd) {
	NoConsole(cmd)
	// The run is already cancelled when Stop needs to end its process tree.
	cmd.Cancel = func() error { return killTree(context.WithoutCancel(ctx), cmd) }
}

// endLeft: on Windows what an ended runtime left is no longer its tree, and
// its id may be another process's by now, so nothing is killed by it.
func endLeft(*exec.Cmd) {}

// killTree ends the runtime and every process it started: a runtime npm
// installed runs as cmd.exe starting node, and killing cmd.exe alone leaves
// node working. It is Windows' own taskkill, never one found on PATH.
func killTree(ctx context.Context, cmd *exec.Cmd) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	taskkill := filepath.Join(os.Getenv("SystemRoot"), "System32", "taskkill.exe")
	// Use the OS utility with the shell's own numeric child PID.
	// nosemgrep: go.lang.security.audit.dangerous-exec-command.dangerous-exec-command
	stop := exec.CommandContext(ctx, taskkill, "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid)) //nolint:gosec // Windows' own taskkill, on the shell's own child, as it is cancelled
	NoConsole(stop)
	return stop.Run()
}
