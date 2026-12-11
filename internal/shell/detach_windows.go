//go:build windows

package shell

import (
	"os/exec"
	"syscall"
)

// detach starts a process with no console of its own, apart from the one
// that started it, so it outlives it.
func detach(cmd *exec.Cmd) {
	const detached, newGroup, noWindow = 0x00000008, 0x00000200, 0x08000000
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detached | newGroup | noWindow, HideWindow: true}
}
