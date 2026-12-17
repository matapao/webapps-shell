//go:build !darwin && !linux && !windows

package shell

import (
	"net"
	"net/http"
)

// An unknown peer can pair from an existing owner window.
func browserPeer(_ *http.Request, _, _ *net.TCPAddr) bool { return false }
