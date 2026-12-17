//go:build !windows

package shell

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
)

// Node captures stdout with a connected, unnamed Unix socket pair. Also
// accept an anonymous pipe, but no filesystem FIFO or network socket.
func desktopPipe(out *os.File) bool {
	info, err := out.Stat()
	if err != nil {
		return false
	}
	switch info.Mode().Type() {
	case os.ModeNamedPipe:
		if runtime.GOOS == "linux" {
			name, err := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", out.Fd()))
			return err == nil && strings.HasPrefix(name, "pipe:[")
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		return ok && st.Nlink == 0
	case os.ModeSocket:
		fd := int(out.Fd())
		local, _ := syscall.Getsockname(fd)
		peer, _ := syscall.Getpeername(fd)
		a, _ := local.(*syscall.SockaddrUnix)
		b, _ := peer.(*syscall.SockaddrUnix)
		// Linux's syscall package renders an empty Unix address as "@".
		return a != nil && b != nil && a.Name == b.Name && (a.Name == "" || runtime.GOOS == "linux" && a.Name == "@")
	}
	return false
}
