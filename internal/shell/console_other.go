//go:build !windows

package shell

// LeaveConsole does nothing where opening a program opens no terminal.
func LeaveConsole() {}
