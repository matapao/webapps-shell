package shell

import (
	"encoding/binary"
	"net"
	"net/http"
	"os"
	"syscall"
	"unsafe"
)

// iphlpapi.dll is a system DLL that syscall resolves in System32.
var getTCPTable = syscall.NewLazyDLL("iphlpapi.dll").NewProc("GetExtendedTcpTable")

func browserPeer(_ *http.Request, client, server *net.TCPAddr) bool {
	pid, bound := windowsTCPPeer(windowsConnections(), client.Port, server.Port)
	return pid != 0 && int(pid) != os.Getpid() && sameWindowsOwner(pid, bound)
}

func sameWindowsOwner(pid uint32, bound uint64) bool {
	const queryLimitedInformation = 0x1000
	process, err := syscall.OpenProcess(queryLimitedInformation, false, pid)
	if err != nil {
		return false
	}
	defer func() { _ = syscall.CloseHandle(process) }()

	// A reused PID could point at another account. Hold the process handle
	// and check that the process existed when Windows bound the socket.
	var start, exit, kernel, user syscall.Filetime
	if syscall.GetProcessTimes(process, &start, &exit, &kernel, &user) != nil ||
		uint64(start.HighDateTime)<<32|uint64(start.LowDateTime) > bound {
		return false
	}
	self, err := syscall.GetCurrentProcess()
	if err != nil {
		return false
	}
	sid, session := windowsAccount(process)
	own, here := windowsAccount(self)
	return sid != "" && sid == own && session == here
}

func windowsAccount(process syscall.Handle) (string, uint32) {
	var token syscall.Token
	if syscall.OpenProcessToken(process, syscall.TOKEN_QUERY, &token) != nil {
		return "", 0
	}
	defer func() { _ = token.Close() }()
	// Windows writes a DWORD, which must be naturally aligned on ARM64.
	var session, n uint32
	buf := (*byte)(unsafe.Pointer(&session)) //nolint:gosec // G103: the API writes exactly one aligned DWORD.
	if syscall.GetTokenInformation(token, syscall.TokenSessionId, buf, 4, &n) != nil || n != 4 {
		return "", 0
	}
	user, err := token.GetTokenUser()
	if err != nil {
		return "", 0
	}
	sid, err := user.User.Sid.String()
	if err != nil {
		return "", 0
	}
	return sid, session
}

func windowsConnections() []byte {
	if getTCPTable.Find() != nil {
		return nil
	}
	const ownerModuleConnections = 7 // TCP_TABLE_OWNER_MODULE_CONNECTIONS includes the bind time.
	const limit = 8 << 20
	size := uint32(32 << 10)
	for range 3 {
		buf := make([]byte, size)
		status, _, _ := getTCPTable.Call(uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&size)), //nolint:gosec // G103: Windows fills this buffer synchronously, bounded by size.
			0, syscall.AF_INET, ownerModuleConnections, 0)
		if status == 0 && int(size) <= len(buf) {
			return buf[:size]
		}
		if status != uintptr(syscall.ERROR_INSUFFICIENT_BUFFER) || size == 0 || size > limit {
			break
		}
		// Other connections can appear between measurement and retry.
		size = min(size+(16<<10), limit)
	}
	return nil
}

// MIB_TCPTABLE_OWNER_MODULE has a DWORD count and 4 bytes of alignment.
// Each IPv4 row has six DWORDs, a FILETIME and 16 opaque 64-bit values.
func windowsTCPPeer(table []byte, client, server int) (pid uint32, bound uint64) {
	const header, row, established, loopback = 8, 160, 5, 0x0100007f
	le := binary.LittleEndian
	if len(table) < header || int(le.Uint32(table)) > (len(table)-header)/row {
		return 0, 0
	}
	for i := range int(le.Uint32(table)) {
		p := table[header+i*row:]
		if le.Uint32(p) != established || le.Uint32(p[4:]) != loopback || le.Uint32(p[12:]) != loopback ||
			int(binary.BigEndian.Uint16(p[8:])) != client || int(binary.BigEndian.Uint16(p[16:])) != server {
			continue
		}
		if pid != 0 || le.Uint32(p[20:]) == 0 {
			return 0, 0
		}
		pid, bound = le.Uint32(p[20:]), le.Uint64(p[24:])
	}
	return pid, bound
}
