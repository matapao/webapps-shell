package shell

import (
	"net/url"
	"regexp"
	"strings"
)

// This is a shell-to-owner call. It is reserved, never an agent tool or
// an app's function. Neither a standing rule nor an ask_user reply applies.
const reviewNetwork = "review_network"

// Show international names in their ASCII form. Never let invisible or
// bidirectional text alter how the destination reads on the approval card.
var reviewHost = regexp.MustCompile(`^[a-zA-Z0-9.:\[\]-]{1,260}$`)

type networkChange struct {
	app       string
	manifest  [32]byte
	addresses []map[string]string
}

func (n *networkChange) Error() string { return errNewReach.Error() }
func (n *networkChange) display() map[string]any {
	return map[string]any{"app": n.app, "addresses": n.addresses}
}

// Only a change to page grants can be reviewed in a conversation. Compare
// the entire staged manifest again when the person replies. URLs can carry
// credentials in their paths, so display origins and methods only.
func networkReview(before, after AppInfo) (*networkChange, error) {
	before.HTTPS = after.HTTPS
	if !sameReach(before, after) || len(after.HTTPS) > 64 {
		return nil, errNewReach
	}
	change := &networkChange{app: after.ID, manifest: after.manifestSum, addresses: make([]map[string]string, 0, len(after.HTTPS))}
	for _, g := range after.HTTPS {
		host, method, ok := reviewAddress(after, g)
		if !ok {
			return nil, errNewReach
		}
		change.addresses = append(change.addresses, map[string]string{"host": host, "method": method})
	}
	return change, nil
}

// Installation, recovery and edits must show the same authority.
func reviewAddress(app AppInfo, g Grant) (string, string, bool) {
	grant, status := httpsGrant(app, g.Name, strings.ToUpper(g.Method))
	u, err := url.Parse(g.URL)
	if status != 0 || err != nil || g.Name == "" || !reviewHost.MatchString(u.Host) {
		return "", "", false
	}
	return u.Host, grant.Method, true
}
