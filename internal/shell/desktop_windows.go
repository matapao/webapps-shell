package shell

import "os"

// Windows reports stdout inherited from the desktop launcher as a pipe.
func desktopPipe(out *os.File) bool {
	info, err := out.Stat()
	return err == nil && info.Mode().Type() == os.ModeNamedPipe
}
