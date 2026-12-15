package tunnel

// Names under a gateway's zone: each is random, and says nothing of what it
// reaches. A host makes one for each thing it serves there (NewName): 26
// random letters and digits (the first 26 of crypto/rand's Text), then the host's
// own name at the hub, which is random too, as one label under the zone. The
// gateway reads the host from the name alone (HostOf): it keeps no table, and
// nothing is added anywhere when a name is made.

import (
	"crypto/rand"
	"strings"
)

// The wire format fixes this length even if rand.Text grows.
const randLen = 26

const (
	randLetters = "abcdefghijklmnopqrstuvwxyz234567" // rand.Text's, lower-case
	nameLetters = "abcdefghijklmnopqrstuvwxyz0123456789"
)

// NewName is a new random name for host under zone: at most 26 + 32 in its
// label, within DNS's 63.
func NewName(host, zone string) string {
	return strings.ToLower(rand.Text()[:randLen] + host + "." + zone)
}

// HostOf is the host a name under zone routes to: false for any other name.
func HostOf(name, zone string) (string, bool) {
	label, ok := strings.CutSuffix(strings.ToLower(name), "."+strings.ToLower(zone))
	if !ok || zone == "" || len(label) <= randLen || strings.Trim(label[:randLen], randLetters) != "" {
		return "", false
	}
	host := label[randLen:]
	return host, ValidHost(host)
}

// ValidName is a name a device may ask for: lower-case letters, digits, dots
// and hyphens, as DNS has them, at most 253.
func ValidName(n string) bool {
	if n == "" || len(n) > 253 || n[0] == '.' || n[len(n)-1] == '.' {
		return false
	}
	return strings.Trim(n, nameLetters+".-") == ""
}
