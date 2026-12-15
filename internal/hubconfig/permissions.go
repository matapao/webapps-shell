// Package hubconfig defines the hub permissions issued to the four service users.
// A shell gets its own host-specific claims at enrollment.
package hubconfig

import (
	"fmt"

	"github.com/nats-io/jwt/v2"
)

// EnrollInbox is the only reply namespace granted to the public enrollment client.
const EnrollInbox = "_INBOX.enroll-public"

// Permissions returns a fresh policy. Never sign a claim after an error:
// a zero-value NATS permission can mean unrestricted access.
func Permissions(role string) (jwt.Permissions, error) {
	var p jwt.Permissions
	switch role {
	case "gateway", "control-gateway":
		channel, inbox := "tunnel", "gateway"
		if role == "control-gateway" {
			channel, inbox = "control", "control"
		}
		p.Pub.Allow.Add(channel+".*.open", channel+".*.*.up")
		p.Sub.Allow.Add(channel+".*.*.down", "_INBOX."+inbox+".>")
	case "enroll-public":
		p.Pub.Allow.Add("webapps.enroll")
		p.Sub.Allow.Add(EnrollInbox + ".>")
	case "enroll-service":
		p.Sub.Allow.Add("webapps.enroll")
		p.Resp = &jwt.ResponsePermission{MaxMsgs: 1}
	default:
		return p, fmt.Errorf("unknown hub role %q", role)
	}
	return p, nil
}
