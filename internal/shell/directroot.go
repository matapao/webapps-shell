package shell

// The Wi-Fi root belongs to this profile alone. It names exactly one local
// hostname and the private addresses in use when direct access is enabled.
// The relay root has a separate identity and never needs IP addresses.

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func localName(name string) bool {
	label, ok := strings.CutSuffix(name, ".local")
	return ok && appID.MatchString(label) && !strings.HasSuffix(label, "-")
}

func directAddress(ip netip.Addr) bool {
	return ip.Zone() == "" && !ip.Is4In6() && (ip.IsPrivate() || sharedSpace.Contains(ip) || ip.IsLoopback())
}

// Only addresses assigned to this computer can appear in a certificate.
// The explicit listen address also permits a loopback-only test fixture.
func (rm *remote) directAddresses() []netip.Addr {
	if rm.directIP != "" {
		ip, err := netip.ParseAddr(rm.directIP)
		if err != nil || !directAddress(ip) {
			return nil
		}
		return []netip.Addr{ip}
	}
	ips := slices.DeleteFunc(ownAddresses(), func(ip netip.Addr) bool {
		return !ip.IsPrivate() && !sharedSpace.Contains(ip)
	})
	slices.SortFunc(ips, netip.Addr.Compare)
	return slices.Compact(ips)
}

func (rm *remote) loadDirectRoot() (*ownRoot, error) {
	host, err := os.Hostname()
	if err != nil {
		return nil, err
	}
	label, _, _ := strings.Cut(strings.ToLower(host), ".")
	if !localName(label + ".local") {
		label = computerName() // a DNS-safe label even for spaces, underscores or long hostnames
	}
	return loadWiFiRoot(filepath.Join(rm.dir, "direct-root"), label+".local", rm.directAddresses())
}

func loadWiFiRoot(dir, name string, ips []netip.Addr) (*ownRoot, error) {
	if !localName(name) || len(ips) == 0 {
		return nil, errors.New("direct access needs a local name and a private address")
	}
	for _, ip := range ips {
		if !directAddress(ip) {
			return nil, errors.New("invalid direct address")
		}
	}
	return (&ownRoot{scope: name, addresses: slices.Clone(ips), now: time.Now}).load(dir)
}

// X.509 permits subdomains under a DNS constraint unless explicitly excluded.
// Repeat the limits on the intermediate for verifiers that skip trust anchors.
func (o *ownRoot) constrain(c *x509.Certificate) {
	c.PermittedDNSDomainsCritical = true
	c.PermittedDNSDomains = []string{o.scope}
	if len(o.addresses) > 0 {
		c.ExcludedDNSDomains = []string{"." + o.scope}
	}
	for _, ip := range o.addresses {
		n := ip.BitLen()
		c.PermittedIPRanges = append(c.PermittedIPRanges, &net.IPNet{IP: ip.AsSlice(), Mask: net.CIDRMask(n, n)})
	}
	// A missing address family must be excluded explicitly, including both
	// families for a relay. DNS limits do not constrain IP addresses.
	for _, bits := range []int{32, 128} {
		if !slices.ContainsFunc(o.addresses, func(ip netip.Addr) bool { return ip.BitLen() == bits }) {
			c.ExcludedIPRanges = append(c.ExcludedIPRanges, &net.IPNet{IP: make(net.IP, bits/8), Mask: net.CIDRMask(0, bits)})
		}
	}
}

// A changed set of addresses needs a new constrained root. A damaged or
// less restrictive certificate must not be adopted as a Wi-Fi identity.
func (o *ownRoot) sameDirectScope(c *x509.Certificate) (bool, error) {
	domain := c.PermittedDNSDomains[0]
	if !localName(domain) || !slices.Equal(c.ExcludedDNSDomains, []string{"." + domain}) || len(c.PermittedIPRanges) == 0 {
		return false, errors.New("invalid local root constraints")
	}
	for _, ip := range c.PermittedIPRanges {
		a, ok := netip.AddrFromSlice(ip.IP)
		if n, bits := ip.Mask.Size(); !ok || !directAddress(a) || n != bits || n == 0 {
			return false, errors.New("invalid local root address")
		}
	}
	return o.sameAddresses(c), nil
}

// sameAddresses says whether c limits IP addresses as o's roots do now.
func (o *ownRoot) sameAddresses(c *x509.Certificate) bool {
	want := &x509.Certificate{}
	o.constrain(want)
	equal := func(a, b *net.IPNet) bool { return a.IP.Equal(b.IP) && bytes.Equal(a.Mask, b.Mask) }
	return slices.EqualFunc(c.PermittedIPRanges, want.PermittedIPRanges, equal) && slices.EqualFunc(c.ExcludedIPRanges, want.ExcludedIPRanges, equal)
}

// A browser omits SNI for IP literals. The local end of the accepted socket
// fixes the IP independently of the request's Host and the peer's values.
func (o *ownRoot) directName(local net.Addr, sni string) string {
	a, ok := local.(*net.TCPAddr)
	if !ok {
		return ""
	}
	ip := a.AddrPort().Addr().Unmap()
	if !slices.Contains(o.addresses, ip) {
		return ""
	}
	if sni == "" {
		return ip.String()
	}
	if sameOrigin(sni, o.scope) {
		return o.scope
	}
	return ""
}

func (o *ownRoot) directCertificate(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	return o.cert(o.directName(hello.Conn.LocalAddr(), hello.ServerName))
}
