package shell

import (
	"syscall"
	"unsafe"
)

var packageFullName = syscall.NewLazyDLL("kernel32.dll").NewProc("GetCurrentPackageFullName")

// packaged says whether this process runs from a Windows app package (MSIX).
// Windows then keeps what it writes under AppData apart from other programs,
// and removes it with the package.
func packaged() bool {
	if packageFullName.Find() != nil {
		return false
	}
	var n uint32
	status, _, _ := packageFullName.Call(uintptr(unsafe.Pointer(&n)), 0) //nolint:gosec // G103: the API writes the length alone.
	return status == uintptr(syscall.ERROR_INSUFFICIENT_BUFFER)
}
