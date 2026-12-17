package shell

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
)

func browserPeer(_ *http.Request, client, server *net.TCPAddr) bool {
	uid := os.Geteuid()
	if uid == 65534 { // Unmapped identities can all appear as the overflow UID.
		return false
	}
	f, err := os.Open("/proc/net/tcp")
	if err != nil {
		return false
	}
	socket := clientSocket(f, client.Port, server.Port, strconv.Itoa(uid))
	if f.Close() != nil || socket == "" {
		return false
	}
	// Never vouch for a request from this process (e.g. an HTTP connector).
	fds, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return false
	}
	for _, fd := range fds {
		link, err := os.Readlink("/proc/self/fd/" + fd.Name())
		if err != nil && !os.IsNotExist(err) || link == "socket:["+socket+"]" {
			return false
		}
	}
	return true
}

func clientSocket(table io.Reader, client, server int, uid string) string {
	addr := func(port int) string {
		return fmt.Sprintf("%08X:%04X", binary.NativeEndian.Uint32([]byte{127, 0, 0, 1}), port)
	}
	local, remote := addr(client), addr(server)
	lines := bufio.NewScanner(table)
	for lines.Scan() {
		fields := strings.Fields(lines.Text())
		if len(fields) >= 10 && fields[1] == local && fields[2] == remote && fields[3] == "01" && fields[7] == uid {
			if n, err := strconv.ParseUint(fields[9], 10, 64); err == nil && n != 0 {
				return fields[9]
			}
		}
	}
	return ""
}
