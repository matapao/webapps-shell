package shell

import (
	"context"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

func browserPeer(r *http.Request, client, server *net.TCPAddr) bool {
	// macOS does not expose peer credentials on a TCP socket. Query only
	// established sockets of this account, using the system's own lsof.
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	uid := strconv.Itoa(os.Geteuid())
	//nolint:gosec // G204: absolute system executable, numeric effective UID and kernel-reported loopback tuple only.
	cmd := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-u", uid,
		"-iTCP@"+client.String(), "-sTCP:ESTABLISHED", "-F0upn")
	cmd.Env = []string{"LC_ALL=C"}
	out, err := cmd.Output()
	return err == nil && ownsClientSocket(string(out), uid, client.String()+"->"+server.String())
}

func ownsClientSocket(list, uid, pair string) bool {
	other, owner := false, false
	for field := range strings.SplitSeq(list, "\x00") {
		field = strings.TrimPrefix(field, "\n")
		switch {
		case strings.HasPrefix(field, "p"):
			pid, err := strconv.Atoi(field[1:])
			other, owner = err == nil && pid > 0 && pid != os.Getpid(), false
		case strings.HasPrefix(field, "u"):
			owner = field[1:] == uid
		case field == "n"+pair:
			return other && owner
		}
	}
	return false
}
