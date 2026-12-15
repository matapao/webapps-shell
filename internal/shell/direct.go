package shell

// Direct access needs no hub. The devices' home and each app use separate
// ports, so each has its own origin. Network addresses limit reachability.
// A device still pairs, is approved and can use only its approved apps.
// Existing HTTP listeners stay on until switched off. Enabling direct
// access always uses the profile's dedicated Wi-Fi root.

import (
	"crypto/tls"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
)

const directFirstPort = 47100 // the home's and apps' ports are from here up, each kept once given

// sharedSpace is 100.64.0.0/10: a VPN's own addresses (Tailscale's, for one),
// or a carrier's network.
var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

// directPeer says whether a connection's remote address is on a network of
// this computer's own kind: loopback, private, link-local or shared.
func directPeer(a net.Addr) bool {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return false
	}
	ip := ap.Addr().Unmap()
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || sharedSpace.Contains(ip)
}

// ownAddresses are this computer's addresses, on its interfaces that are up.
func ownAddresses() []netip.Addr {
	ifs, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var out []netip.Addr
	for _, i := range ifs {
		if i.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addrs {
			n, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			if ip, ok := netip.AddrFromSlice(n.IP); ok && !ip.Unmap().IsLinkLocalUnicast() {
				out = append(out, ip.Unmap())
			}
		}
	}
	return out
}

// Legacy HTTP accepts this computer's addresses or a single .local label.
func directHost(host string, port int) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != strconv.Itoa(port) {
		return false
	}
	h = strings.ToLower(h)
	if h == "localhost" || localName(h) {
		return true
	}
	ip, err := netip.ParseAddr(h)
	return err == nil && slices.Contains(ownAddresses(), ip.Unmap())
}

// Only show current addresses. A new address needs a new certificate before
// advertising it. Put local links ahead of shared VPN and carrier addresses.
func (rm *remote) directLinks(port int, wifi *ownRoot) []string {
	var private, shared []string
	for _, ip := range rm.directAddresses() {
		scheme := "http://"
		if wifi != nil {
			if !slices.Contains(wifi.addresses, ip) {
				continue
			}
			scheme = "https://"
		} else if !ip.Is4() {
			continue // legacy links were IPv4 only
		}
		link := scheme + net.JoinHostPort(ip.String(), strconv.Itoa(port))
		if sharedSpace.Contains(ip) {
			shared = append(shared, link)
		} else {
			private = append(private, link)
		}
	}
	return append(private, shared...)
}

// directListener takes connections from direct peers alone: any other is
// closed as it comes, and is answered nothing.
type directListener struct{ net.Listener }

func (l directListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil || directPeer(c.RemoteAddr()) {
			return c, err
		}
		_ = c.Close()
	}
}

// directFront is the listener of the devices' home, or of one app.
type directFront struct {
	port int
	hs   *http.Server
}

// Bind the home before announcing access or changing any device grants.
// The caller holds switching throughout startup.
func (rm *remote) openDirect() (*ownRoot, error) {
	if rm.next == nil || rm.ctx.Err() != nil {
		return nil, errors.New("direct access unavailable")
	}
	var wifi *ownRoot
	if !rm.direct || rm.directTLS {
		var err error
		wifi, err = rm.loadDirectRoot()
		if err != nil {
			return nil, err
		}
	}
	f, err := rm.listenDirect(deviceHome, wifi)
	if err != nil {
		return nil, err
	}
	rm.fronts[deviceHome] = f
	return wifi, nil
}

// setDirect runs under switching. Only an already active HTTP listener
// can stay on HTTP. Re-enabling never reuses a plaintext pairing.
func (rm *remote) setDirect(on bool) error {
	wifi := rm.wifi
	if !on {
		wifi = nil
	} else if rm.fronts[deviceHome] == nil {
		var err error
		wifi, err = rm.openDirect()
		if err != nil {
			rm.mu.Lock()
			rm.direct = false
			rm.mu.Unlock()
			return err
		}
	}
	rm.mu.Lock()
	if rm.direct != on {
		rm.code = pairCode{} // one-time codes belong to the routes shown
	}
	if wifi != nil && !rm.directTLS {
		rm.directTLS = true
		for id, d := range rm.devices {
			if d.Direct {
				delete(rm.devices, id)
				rm.cleanup = append(rm.cleanup, id)
			}
		}
	}
	rm.direct, rm.wifi = on, wifi
	err := rm.saveLocked()
	if err != nil {
		rm.direct, rm.wifi = false, nil
		rm.code = pairCode{}
		rm.revokedLocked()
	}
	if !rm.direct {
		rm.closeLocked(func(d *Device) bool { return d.Direct })
	}
	rm.mu.Unlock()
	rm.syncDirect()
	return err
}

// syncDirect listens, while direct is on, for the devices' home and each
// installed app a device opened before (on the ports they had, so their links
// still work), and for nothing else. switching is held.
func (rm *remote) syncDirect() {
	if rm.next == nil || rm.ctx.Err() != nil {
		return
	}
	want := map[string]bool{}
	rm.mu.Lock()
	if rm.direct {
		want[deviceHome] = true
		for key := range rm.ports {
			want[key] = true
		}
	}
	rm.mu.Unlock()
	for key := range want {
		if _, ok := rm.s.verifiedApp(key); key != deviceHome && !ok {
			delete(want, key)
		}
	}
	for key, f := range rm.fronts {
		if !want[key] {
			_ = f.hs.Close()
			delete(rm.fronts, key)
		}
	}
	for key := range want {
		if rm.fronts[key] != nil {
			continue
		}
		f, err := rm.listenDirect(key, rm.wifi)
		if err != nil {
			slog.Warn("direct", "err", err)
			continue
		}
		rm.fronts[key] = f
	}
	rm.mu.Lock()
	if err := rm.saveLocked(); err != nil { // the ports given, and the person's view
		slog.Warn("direct", "err", err)
	}
	rm.mu.Unlock()
}

// frontFor is the port key (an app, or deviceHome) listens on, listening now
// if it doesn't yet: 0 while direct is off, or if it can't.
func (rm *remote) frontFor(key string) int {
	rm.switching.Lock()
	defer rm.switching.Unlock()
	if rm.next == nil || rm.ctx.Err() != nil {
		return 0
	}
	if f := rm.fronts[key]; f != nil {
		return f.port
	}
	rm.mu.Lock()
	on := rm.direct
	rm.mu.Unlock()
	if !on {
		return 0
	}
	f, err := rm.listenDirect(key, rm.wifi)
	if err != nil {
		slog.Warn("direct", "err", err)
		return 0
	}
	rm.fronts[key] = f
	rm.mu.Lock()
	if err := rm.saveLocked(); err != nil { // the port given
		slog.Warn("direct", "err", err)
	}
	rm.mu.Unlock()
	return f.port
}

// stopDirect closes every listener. switching is held.
func (rm *remote) stopDirect() {
	for key, f := range rm.fronts {
		_ = f.hs.Close()
		delete(rm.fronts, key)
	}
}

// listenDirect listens for key (an app, or deviceHome): on the port it had,
// so its links still work, else on the first free one from directFirstPort
// up, which it keeps.
func (rm *remote) listenDirect(key string, wifi *ownRoot) (*directFront, error) {
	rm.mu.Lock()
	port, taken := rm.ports[key], map[int]bool{}
	for _, p := range rm.retired {
		taken[p] = true
	}
	for k, p := range rm.ports {
		if k != key {
			taken[p] = true
		}
	}
	rm.mu.Unlock()
	listen := func(p int) (net.Listener, error) {
		return (&net.ListenConfig{}).Listen(rm.ctx, "tcp", net.JoinHostPort(rm.directIP, strconv.Itoa(p)))
	}
	var ln net.Listener
	err := errors.New("no free port")
	if port != 0 && rm.ctx.Err() == nil {
		ln, err = listen(port)
	}
	first := directFirstPort
	if rm.directFirst != 0 {
		first = rm.directFirst
	}
	for p := first; ln == nil && p <= 65535 && rm.ctx.Err() == nil; p++ {
		if taken[p] {
			continue
		}
		if ln, err = listen(p); err == nil {
			port = p
		}
	}
	if err := rm.ctx.Err(); err != nil {
		if ln != nil {
			_ = ln.Close()
		}
		return nil, err
	}
	if ln == nil {
		return nil, err
	}
	rm.mu.Lock()
	if previous := rm.ports[key]; previous != 0 && previous != port {
		rm.retired = append(rm.retired, previous)
	}
	rm.ports[key] = port
	rm.mu.Unlock()
	hs := rm.deviceServer(rm.ctx, rm.directHandler(key, port, wifi))
	ln = directListener{ln}
	if wifi != nil {
		ln = tls.NewListener(ln, &tls.Config{MinVersion: tls.VersionTLS13, GetCertificate: wifi.directCertificate})
	}
	rm.work.Go(func() {
		if err := hs.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("direct", "err", err)
		}
	})
	return &directFront{port: port, hs: hs}, nil
}

// directHandler serves key (an app, or the devices' home) at port, to a
// device on this computer's network.
func (rm *remote) directHandler(key string, port int, wifi *ownRoot) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		scheme, valid := "http://", false
		if wifi == nil {
			valid = directHost(r.Host, port)
		} else if r.TLS != nil {
			local, _ := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
			name := wifi.directName(local, r.TLS.ServerName)
			valid = name != "" && sameOrigin(r.Host, net.JoinHostPort(name, strconv.Itoa(port)))
			scheme = "https://"
		}
		if !valid || !strings.HasPrefix(r.RequestURI, "/") || strings.HasPrefix(r.RequestURI, "//") {
			http.Error(w, "not this computer's name", http.StatusForbidden)
			return
		}
		rm.mu.Lock()
		on := rm.direct && rm.wifi == wifi && rm.ports[key] == port
		rm.mu.Unlock()
		wy := way{origin: scheme + strings.ToLower(r.Host), direct: true}
		switch _, installed := rm.s.verifiedApp(key); {
		case !on:
			http.NotFound(w, r)
		case key == deviceHome:
			rm.serveHome(w, r, wy)
		case !installed:
			http.NotFound(w, r)
		default:
			rm.serveApp(w, r, rm.next, key, wy)
		}
	})
}
