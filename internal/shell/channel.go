package shell

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"

	"github.com/matapao/webapps-shell/internal/pagehost"
)

// A wrapped profile has no gateway-ended device names, public apps or
// secondary listener. A missing gateway pin cannot turn wrapping off.
func (c RemoteConf) checkChannel() error {
	if c.Wrap == "" && c.GatewayPin == "" {
		return nil
	}
	if !c.Control || c.Zone != "" || c.Own || c.Pair != "" || c.Home != "" || len(c.Public) != 0 {
		return errors.New("wrapped access requires a dedicated control endpoint")
	}
	if !pagehost.ValidZones(c.Wrap, c.ConnZone) {
		return errors.New("use separate DNS zones for the page host and gateway")
	}
	if len(c.GatewayPin) != sha256.Size*2 || strings.Trim(c.GatewayPin, "0123456789abcdef") != "" {
		return errors.New("wrapped access requires the gateway's SHA-256 public key pin in lowercase hex")
	}
	return nil
}

// TLS verifies possession of the private key. The independently configured
// pin authenticates the gateway even if the hub accepts arbitrary publishers.
func (c RemoteConf) verifyGateway(state tls.ConnectionState) error {
	if len(state.PeerCertificates) == 0 || state.NegotiatedProtocol != "http/1.1" {
		return errors.New("missing authenticated gateway")
	}
	cert := state.PeerCertificates[0]
	pin := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	if hex.EncodeToString(pin[:]) != c.GatewayPin {
		return errors.New("gateway key changed")
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	_, err := cert.Verify(x509.VerifyOptions{Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}})
	return err
}

// A page label reveals its framing policy but never any host or app ID.
// Legacy device labels embed the host ID and cannot match this format.
func pageRole(key string) string {
	if key == deviceHome {
		return "h"
	}
	return "a"
}

func (rm *remote) loadNames(names map[string]string) error {
	assigned := make(map[string]bool)
	for key, name := range names {
		if !rm.ours(name) {
			continue
		}
		if rm.conf.Wrap != "" {
			if key != deviceHome && !appID.MatchString(key) || !strings.HasPrefix(name, pageRole(key)) || assigned[name] {
				return errors.New("invalid or duplicated page origin")
			}
			assigned[name] = true
		}
		rm.names[key] = strings.ToLower(name)
	}
	return nil
}

func (rm *remote) newPageLocked(key string) string {
	for {
		name := pageRole(key) + strings.ToLower(rand.Text()[:26]) + "." + rm.conf.Wrap
		if rm.keyForLocked(name) == "" {
			return name
		}
	}
}

// The outer connection authenticates the gateway, never a device. Only the
// channel handler may dispatch a device request after browser authentication.
func (rm *remote) serveChannel(w http.ResponseWriter, r *http.Request, name string) {
	if r.Host != name || r.URL.IsAbs() || r.URL.Host != "" || r.URL.EscapedPath() != r.URL.Path ||
		r.URL.ForceQuery || (r.URL.RawQuery != "" && (r.URL.Path != authorizePath || r.Method != http.MethodGet)) ||
		len(r.Header.Values("Cookie")) != 0 || len(r.Header.Values("Proxy-Authorization")) != 0 ||
		len(r.Header.Values("Upgrade")) != 0 || len(r.Header.Values("Origin")) > 1 {
		http.NotFound(w, r)
		return
	}
	auth := r.Header.Values("Authorization")
	if len(auth) > 1 || len(auth) == 1 && r.URL.Path != oauthResource {
		http.NotFound(w, r)
		return
	}
	if r.URL.Path == "/.webapps/channel" {
		if r.Method != http.MethodPost && r.Method != http.MethodOptions {
			http.NotFound(w, r)
			return
		}
		rm.serveWrapped(w, r, name)
		return
	}
	if !chatEndpoint(r.URL.Path, r.Method) || !originMatchesOrAbsent(r, issuerOf(name)) {
		http.NotFound(w, r)
		return
	}
	rm.serveAssistant(w, r, name)
}

// Compatibility is explicit. A failed channel request cannot reach a chat,
// and legacy URLs carrying a secret are never accepted on this listener.
func chatEndpoint(path, method string) bool {
	switch path {
	case oauthResource:
		return method == http.MethodGet || method == http.MethodPost || method == http.MethodDelete
	case prmPath, prmPath + oauthResource, asMetaPath:
		return method == http.MethodGet || method == http.MethodOptions
	case authorizePath:
		return method == http.MethodGet || method == http.MethodPost
	case registerPath, tokenPath, revokePath:
		return method == http.MethodPost || method == http.MethodOptions
	}
	return false
}
