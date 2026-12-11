//go:build !windows

package agentruntimes

import (
	"os/exec"
	"syscall"
)

// ownGroup starts the runtime as a process group of its own, so killTree
// reaches what it starts: npm's codex is node starting the codex program.
func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

// killTree ends the runtime's process group.
func killTree(cmd *exec.Cmd) error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }

// endLeft ends what an ended runtime left running: its group, whose id no
// other process takes while any of it lives.
func endLeft(cmd *exec.Cmd) { _ = killTree(cmd) }
