package shell

import (
	"syscall"
	"unsafe"
)

var (
	consolePrograms = syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleProcessList")
	consoleWindow   = syscall.NewLazyDLL("kernel32.dll").NewProc("GetConsoleWindow")
	freeConsole     = syscall.NewLazyDLL("kernel32.dll").NewProc("FreeConsole")
	leftConsole     bool
)

// LeaveConsole closes a terminal that Windows opened for this program alone.
// Shortcuts from versions before WebApps.exe, such as one kept on the taskbar,
// open the command-line program. A terminal someone typed in stays.
func LeaveConsole() {
	if consolePrograms.Find() != nil || consoleWindow.Find() != nil || freeConsole.Find() != nil {
		return
	}
	var ids [2]uint32
	programs, _, _ := consolePrograms.Call(uintptr(unsafe.Pointer(&ids[0])), uintptr(len(ids))) //nolint:gosec // G103: a bounded buffer for the ids.
	if window, _, _ := consoleWindow.Call(); programs != 1 || window == 0 {
		return
	}
	left, _, _ := freeConsole.Call()
	leftConsole = left != 0
}
