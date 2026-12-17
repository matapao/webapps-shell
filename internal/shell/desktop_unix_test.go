//go:build !windows

package shell

import (
	"os"
	"syscall"
	"testing"
)

func TestDesktopUnixPipe(t *testing.T) {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(pair[0]) }()
	stdout := os.NewFile(uintptr(pair[1]), "stdout")
	defer func() { _ = stdout.Close() }()
	if !desktopPipe(stdout) {
		t.Fatal("rejected an anonymous socket pair")
	}
	t.Chdir(t.TempDir())
	if err := syscall.Mkfifo("named", 0600); err != nil {
		t.Fatal(err)
	}
	fifo, err := os.OpenFile("named", os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = fifo.Close() }()
	if desktopPipe(fifo) {
		t.Fatal("accepted a named FIFO")
	}
}
