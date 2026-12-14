package tunnel

import (
	"crypto/tls"
	"errors"
	"net/netip"
	"net/url"
	"strings"

	"github.com/nats-io/nats.go"
)

// CheckHub accepts only a server address, never credentials. Local test
// servers and a hub on this computer may use a loopback socket without TLS.
func CheckHub(address string) error {
	u, err := url.Parse(address)
	if err != nil || u.Hostname() == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.ContainsAny(address, ",?#") {
		return errors.New("give one hub address without credentials, path or query")
	}
	ip, _ := netip.ParseAddr(u.Hostname())
	if strings.HasPrefix(address, "tls://") || (strings.HasPrefix(address, "nats://") && ip.IsLoopback()) {
		return nil
	}
	return errors.New("the hub needs a tls:// address")
}

// ConnectHub has one transport policy for hosts, the gateway and enrollment.
func ConnectHub(address string, opts ...nats.Option) (*nats.Conn, error) {
	if err := CheckHub(address); err != nil {
		return nil, err
	}
	// The client's default handler logs subject names, including stream IDs.
	opts = append(opts, nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
	if strings.HasPrefix(address, "tls://") {
		opts = append([]nats.Option{nats.Secure(&tls.Config{MinVersion: tls.VersionTLS12})}, opts...)
	} else {
		opts = append(opts, nats.IgnoreDiscoveredServers())
	}
	return nats.Connect(address, opts...)
}
