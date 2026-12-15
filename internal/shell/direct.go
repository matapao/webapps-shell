package shell

// Direct: devices on this computer's own network reach an app directly, with
// no hub: its Wi-Fi, a hotspot, or the network a VPN the person runs makes of
// devices elsewhere. Plain HTTP, as no certificate names an address on a home
// network, to this computer's address: the devices' home on a port of its own,
// and each app on its own, so each is an origin of its own. A listener takes connections from such networks
// alone (private, link-local, loopback, and 100.64.0.0/10, which VPNs and
// carriers share out), and answers only by an address of this computer's own,
// localhost or a .local name: a page elsewhere can't reach it under a name of
// its own. A device pairs and is approved as through the relay, and is a
// device directly alone.

import (
	"context"
	"errors"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"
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

// directHost says whether a request's Host names this computer at port: an
// address of its own, localhost, or a .local name (which only a device on the
// same network resolves).
func directHost(host string, port int) bool {
	h, p, err := net.SplitHostPort(host)
	if err != nil || p != strconv.Itoa(port) {
		return false
	}
	h = strings.ToLower(h)
	if label, ok := strings.CutSuffix(h, ".local"); h == "localhost" ||
		(ok && label != "" && len(label) <= 63 && strings.Trim(label, "abcdefghijklmnopqrstuvwxyz0123456789-") == "" &&
			!strings.HasPrefix(label, "-") && !strings.HasSuffix(label, "-")) {
		return true
	}
	ip, err := netip.ParseAddr(h)
	return err == nil && slices.Contains(ownAddresses(), ip.Unmap())
}

// directLinks are the addresses a device on one of this computer's networks
// opens an app at port: its own IPv4 addresses on them, private ones first;
// or the one address the listeners listen on, if they listen on one.
func (rm *remote) directLinks(port int) []string {
	if rm.directIP != "" {
		return []string{"http://" + net.JoinHostPort(rm.directIP, strconv.Itoa(port))}
	}
	var private, shared []string
	for _, ip := range ownAddresses() {
		switch {
		case !ip.Is4() || ip.IsLoopback():
		case ip.IsPrivate():
			private = append(private, "http://"+ip.String()+":"+strconv.Itoa(port))
		case sharedSpace.Contains(ip):
			shared = append(shared, "http://"+ip.String()+":"+strconv.Itoa(port))
		}
	}
	slices.Sort(private)
	slices.Sort(shared)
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

// syncDirect listens, while direct is on, for the devices' home and each
// installed app a device opened before (on the ports they had, so their links
// still work), and for nothing else. switching is held.
func (rm *remote) syncDirect() {
	if rm.next == nil {
		return // not serving yet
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
		f, err := rm.listenDirect(key)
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
	if f := rm.fronts[key]; f != nil {
		return f.port
	}
	rm.mu.Lock()
	on := rm.direct
	rm.mu.Unlock()
	if !on || rm.next == nil {
		return 0
	}
	f, err := rm.listenDirect(key)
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
func (rm *remote) listenDirect(key string) (*directFront, error) {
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
	if port != 0 {
		ln, err = listen(port)
	}
	first := directFirstPort
	if rm.directFirst != 0 {
		first = rm.directFirst
	}
	for p := first; ln == nil && p <= 65535; p++ {
		if taken[p] {
			continue
		}
		if ln, err = listen(p); err == nil {
			port = p
		}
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
	hs := &http.Server{Handler: rm.directHandler(key, port), ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		ErrorLog:    log.New(io.Discard, "", 0),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) },
		ConnState: func(c net.Conn, st http.ConnState) {
			if st == http.StateClosed {
				rm.detach(c)
			}
		}}
	go func() {
		if err := hs.Serve(directListener{ln}); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Warn("direct", "err", err)
		}
	}()
	return &directFront{port: port, hs: hs}, nil
}

// directHandler serves key (an app, or the devices' home) at port, to a
// device on this computer's network.
func (rm *remote) directHandler(key string, port int) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !directHost(r.Host, port) || !strings.HasPrefix(r.RequestURI, "/") || strings.HasPrefix(r.RequestURI, "//") {
			http.Error(w, "not this computer's name", http.StatusForbidden)
			return
		}
		rm.mu.Lock()
		on := rm.direct && rm.ports[key] == port
		rm.mu.Unlock()
		wy := way{origin: "http://" + strings.ToLower(r.Host), direct: true}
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
