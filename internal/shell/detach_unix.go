//go:build !windows

package shell

import (
	"os/exec"
	"syscall"
)

// detach starts a process in a session of its own, so it outlives the one
// that started it.
func detach(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }
