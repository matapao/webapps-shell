// Package hubconfig defines the hub permissions issued to service users.
// A shell gets its own host-specific claims at enrollment.
package hubconfig

import (
	"fmt"

	"github.com/nats-io/jwt/v2"
)

// Enrollment keeps each installer generation on its own request and reply
// subjects. Only a signer with the matching account policy should answer.
type Enrollment struct {
	Subject, Queue, Public, Service string
}

func EnrollmentFor(wrapped bool) Enrollment {
	if wrapped {
		return Enrollment{"webapps.enroll.channel", "enroll-channel", "channel-enroll-public", "channel-enroll-service"}
	}
	return Enrollment{"webapps.enroll", "enroll", "enroll-public", "enroll-service"}
}

func (e Enrollment) Inbox() string { return "_INBOX." + e.Public }

// Permissions returns a fresh policy. Never sign a claim after an error:
// a zero-value NATS permission can mean unrestricted access.
func Permissions(role string) (jwt.Permissions, error) {
	var p jwt.Permissions
	channel := EnrollmentFor(true)
	wrapped := role == channel.Public || role == channel.Service
	r := EnrollmentFor(wrapped)
	switch role {
	case "gateway", "control-gateway":
		channel, inbox := "tunnel", "gateway"
		if role == "control-gateway" {
			channel, inbox = "control", "control"
		}
		p.Pub.Allow.Add(channel+".*.open", channel+".*.*.up")
		p.Sub.Allow.Add(channel+".*.*.down", "_INBOX."+inbox+".>")
	case r.Public:
		p.Pub.Allow.Add(r.Subject)
		p.Sub.Allow.Add(r.Inbox() + ".>")
	case r.Service:
		sub := r.Subject
		if wrapped {
			sub += " " + r.Queue
		}
		p.Sub.Allow.Add(sub)
		p.Resp = &jwt.ResponsePermission{MaxMsgs: 1}
	default:
		return p, fmt.Errorf("unknown hub role %q", role)
	}
	return p, nil
}
