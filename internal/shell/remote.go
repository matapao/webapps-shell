package shell

// Devices: another device's browser reaches the apps of this shell, one of two
// ways: directly, on this computer's own network or a VPN's (direct.go), or
// from anywhere through the relay (relay.go). The person shows a one-time code
// (a QR) for every app or the ones they choose, and approves each device that
// used one. A device pairs at its home here, an address of its own, which is
// the shell's own page with the apps it reaches (seat.go); it opens one with a
// one-time pass, which gives it the app's own address as the app's own page
// has it, and nothing else. A
// device is a device the way it paired alone. Nothing is kept anywhere but
// here and on the device.

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/matapao/webapps-shell/internal/jsonutil"
)

const (
	codeLife     = 5 * time.Minute
	codeLetters  = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789" // none that read as another; 32, so a byte picks one evenly
	codeLen      = 8                                  // 40 bits, for 5 minutes, once: no guessing reaches one
	deviceCookie = "__Host-webapps-device"
	deviceLife   = 30 * 24 * time.Hour
	pendingLife  = 10 * time.Minute // a device not approved by then goes, and pairs again
	hubCA        = "hub-ca.pem"     // the hub's own CA, when join was given one
	pairPath     = "/.webapps/pair"
	waitPath     = "/.webapps/wait"   // a waiting device hears here the moment it is decided
	openPath     = "/.webapps/open/"  // + an app: its home gives a device a pass to it
	iconPath     = "/.webapps/icon/"  // + an app: its icon, on its home
	enterPath    = "/.webapps/enter"  // the app's own address takes the pass
	launchPath   = "/.webapps/launch" // verify the app cookie before issuing a page token
	passLife     = time.Minute
	deviceHome   = ":home"          // a device's home, where apps are: no app is named so
	keepAlive    = 25 * time.Second // a stream's comment, so no proxy on the way takes it for idle
)

// RemoteConf is how this shell is reached remotely, as `remote join` wrote it.
type RemoteConf struct {
	// Wrap is the page zone for a single pinned browser and MCP listener.
	Wrap       string `json:"wrap,omitempty"`
	GatewayPin string `json:"gatewayPin,omitempty"`
	// HostSigner pins the allowed issuer of scoped host credentials at enrollment.
	HostSigner string `json:"hostSigner,omitempty"`
	Hub        string `json:"hub"`  // the NATS hub's URL
	Host       string `json:"host"` // this shell's name at the hub (its credentials'), random
	// Zone: the domain the gateway ends TLS for, which apps' and the
	// connector's random names are made under; "" for none.
	Zone   string `json:"zone,omitempty"`
	Pinned bool   `json:"pinned,omitempty"` // a saved hub CA is required
	// Public: served to anyone, with no device and no approval: the home (its
	// apps' icons, nothing of the person's) by its name, and each public app
	// by its own, as its files alone.
	Home   string            `json:"home,omitempty"`
	Public map[string]string `json:"public,omitempty"` // name -> app
	// Public names are granted to the installations selected at join.
	Installations map[string]string `json:"installations,omitempty"`
	// Alternate selects the second pair of credential and CA files.
	Alternate bool `json:"alternate,omitempty"`
	// GrantID changes when a join replaces a wrapped identity. Preserve
	// the boundary even if another join restores the old settings offline.
	GrantID string `json:"grantID,omitempty"`
	// Own: the zone's names are sealed (<random>.<host>.<zone>): the gateway
	// passes their TLS unread, and it ends here, with a certificate of a root
	// of this shell's own, limited to <host>.<zone>, which each device installs
	// once as it pairs. Pair: the gateway's page a pairing code opens first.
	Own  bool   `json:"own,omitempty"`
	Pair string `json:"pair,omitempty"`
	// ConnZone: the domain the AI chats' connector is named under, when not
	// the one connectorZone gives.
	ConnZone string `json:"connZone,omitempty"`
	// Control: the connector is served on the hub's control channel alone, in
	// TLS from the control edge pinned to its name (control.go); ConnZone is
	// then the control edge's zone.
	Control bool `json:"control,omitempty"`
}

// connectorZone is the domain the AI chats' connector is named under, one
// label below it. A chat in a browser, such as Claude's or ChatGPT's, reaches
// the connector from its provider's servers, which trust public roots alone,
// so its TLS ends at the gateway, with the gateway's public wildcard: under
// the zone, or, where the zone's names are sealed, under the zone's parent.
// A sealed zone is one no public CA may issue for (CAA), wildcards included,
// so that no one but this shell's own root holds a certificate for its names.
func (c RemoteConf) connectorZone() string {
	if c.ConnZone != "" {
		return strings.ToLower(c.ConnZone)
	}
	if c.Own {
		if _, parent, ok := strings.Cut(c.Zone, "."); ok && strings.Contains(parent, ".") {
			return parent
		}
	}
	return c.Zone
}

// Device is a device that used a one-time code.
type Device struct {
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
	Label    string `json:"label"` // what the person called it as it paired: how both ends know it
	// All: it reaches every app, those added later too; else Apps alone.
	All  bool     `json:"all,omitempty"`
	Apps []string `json:"apps,omitempty"`
	// Edit: it may manage versions, copies and locks, but never start a turn.
	Edit bool `json:"edit,omitempty"`
	// A guest sees only one immutable WebView. Its title is filled in for
	// the owner's page only, never copied to the device state.
	GuestView  string `json:"guestView,omitempty"`
	GuestTitle string `json:"guestTitle,omitempty"`
	// Keys: the hash of its secret at each address it has (its home's,
	// deviceHome, and each app's it opened); the secrets are the device's alone.
	Keys      map[string]string `json:"keys,omitempty"`
	Added     time.Time         `json:"added"`
	Seen      time.Time         `json:"seen,omitzero"`
	savedSeen time.Time         // last value successfully written to state.json
	Approved  bool              `json:"approved"`
	Direct    bool              `json:"direct,omitempty"`    // paired directly, not through the relay, and reaches it that way alone
	Live      bool              `json:"connected,omitempty"` // connected now: the person's view only, never kept
	// App and Hash: a device of one app, as one was before devices reached
	// the computer: read as one that reaches that app, never written.
	App  string `json:"app,omitempty"`
	Hash string `json:"hash,omitempty"`
}

// reaches says whether the device may open app.
func (d *Device) reaches(app string) bool {
	return d.GuestView == "" && (d.All || slices.Contains(d.Apps, app))
}

// remoteState is what the person and the devices change: state.json.
type remoteState struct {
	Channel string `json:"channel,omitempty"`
	PagePin string `json:"pagePin,omitempty"` // signing key pinned by browsers at these page origins
	Off     bool   `json:"off,omitempty"`     // the relay off: the shell isn't at the hub at all
	// Direct: devices reach this computer directly: their home and each app
	// on a port of its own, given as it is first opened and kept.
	Direct    bool           `json:"direct,omitempty"`    // legacy HTTP, only if previously on
	DirectTLS *bool          `json:"directTLS,omitempty"` // separate field so old versions cannot serve HTTPS pairings over HTTP
	Ports     map[string]int `json:"ports,omitempty"`
	Retired   []int          `json:"retired,omitempty"` // old browser origins cannot go to a different installation
	// Names: the devices' home's and each app's random name, made as it is
	// first needed and kept, so devices find it again; Connector: the AI
	// chats' (assistants.go).
	Names     map[string]string `json:"names,omitempty"`
	Connector string            `json:"connector,omitempty"`
	Devices   []*Device         `json:"devices"`
	Cleanup   []string          `json:"cleanup,omitempty"`
	// Assistants: the AI chats the person added (assistants.go); Clients:
	// those chats' OAuth clients, registered (authserver.go).
	Assistants []*Assistant   `json:"assistants,omitempty"`
	Clients    []*oauthClient `json:"clients,omitempty"`
}

// pairCode is the one live one-time code, and what a device that uses it
// reaches and may do.
type pairCode struct {
	wrapped string // separate from any local network code
	code    string
	until   time.Time
	scope
}

// pass is what a device's home gives it to open an app: good once, for
// passLife, at the app's own address.
type pass struct {
	device, app string
	revision    uint64
	until       time.Time
}

type remote struct {
	wrapped     wrappedRelay
	s           *shell
	dir         string
	confMu      sync.RWMutex // conf and joined: written under it and mu, read under either
	conf        RemoteConf   // as joined; changed only as the hub switch enrolls
	joined      bool         // `remote join` ran: the relay may be on
	reconnect   string       // binds confirmation to this startup's pending hub replacement
	tls         *tls.Config  // nil: certificates from Let's Encrypt
	own         *ownRoot     // the shell's own root, for sealed names: nil without
	directIP    string       // the address apps' direct listeners listen on: "" for all of this computer's
	directFirst int          // the first port apps' direct listeners are given: 0 for directFirstPort

	switching sync.Mutex // one change of the relay or the direct listeners at a time
	ctx       context.Context
	done      chan struct{} // closed after startup, listeners, handlers and timers have ended
	work      sync.WaitGroup
	next      http.Handler
	fronts    map[string]*directFront // the direct listeners, the home's and apps'; switching is held

	mu        sync.Mutex
	off       bool
	direct    bool
	directTLS bool
	wifi      *ownRoot       // only while direct HTTPS is on, changes under switching and mu
	ports     map[string]int // app or deviceHome -> its direct port, kept once given
	retired   []int
	names     map[string]string // app or deviceHome -> its random name
	conn      string            // the connector's random name, "" until the first AI chat
	connPin   *connectorKey     // on the control channel, the key conn is made from
	devices   map[string]*Device
	code      pairCode            // the live one-time code, if any
	passes    map[string]pass     // passes given and not used yet
	relayConn                     // the hub's connection, while there is one
	expire    *time.Timer         // at the next device's end: it goes, and the person sees it go
	conns     map[net.Conn]string // a device's open connections -> the device
	live      map[string]int      // device -> its open connections
	ring      chan struct{}       // closed, and made anew, as anything the person sees changes

	cleanup       []string // saved views left to remove, including those of expired devices
	retry         *time.Timer
	persistFailed bool
	assistants    map[string]*Assistant   // the AI chats the person added, by id
	aiServers     map[string]*mcp.Server  // each one's MCP server, made as it first asks
	aiMCP         map[string]http.Handler // their MCP, served at the connector's name
	clients       map[string]*oauthClient // chats' OAuth clients, registered
	oauth         oauthState              // the connector's authorization server's, in memory alone
}

// gone says whether a device is no longer one: past its life, or not approved
// in time.
func gone(d *Device) bool { return time.Now().After(ends(d)) }

// confirmCode is what a device that asks to connect shows, and the person
// enters on this computer to approve it: so the device approved is the one in
// front of them, not whoever else got hold of the one-time code.
func (rm *remote) confirmCode(id string) string { return rm.shownCode("confirm", id) }

// shownCode is the code shown for id, for purpose: six digits from the
// shell's token, the same each time.
func (rm *remote) shownCode(purpose, id string) string {
	m := hmac.New(sha256.New, []byte(rm.s.token))
	m.Write([]byte(purpose + ":" + id))
	return grouped(int64(binary.BigEndian.Uint32(m.Sum(nil)) % 1_000_000))
}

// grouped is n, below a million, as six digits in two groups of three.
func grouped(n int64) string { return fmt.Sprintf("%03d %03d", n/1000, n%1000) }

// sameCode says whether typed, its spaces aside, is the code shown.
func sameCode(typed, shown string) bool {
	digits := strings.Join(strings.Fields(typed), "")
	return subtle.ConstantTimeCompare([]byte(digits), []byte(strings.ReplaceAll(shown, " ", ""))) == 1
}

// changedLocked tells whoever waits on ring (a stream) that something changed.
func (rm *remote) changedLocked() {
	close(rm.ring)
	rm.ring = make(chan struct{})
}

// Refresh the device and AI chat pickers after a local app change.
// The set of choices changed without any change to the grants.
func (rm *remote) appsChanged() {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	rm.changedLocked()
}

// closeLocked closes the open connections of the devices which says (and of
// any no longer one), after the lock: closing a TLS connection writes to it.
func (rm *remote) closeLocked(which func(*Device) bool) {
	if rm.ctx != nil && rm.ctx.Err() != nil {
		return
	}
	if cs := rm.deviceConnsLocked(which); len(cs) > 0 {
		rm.work.Go(func() { closeDeviceConns(cs) })
	}
}

func closeDeviceConns(cs []net.Conn) {
	for _, c := range cs {
		_ = c.Close()
	}
}

func (rm *remote) deviceConnsLocked(which func(*Device) bool) []net.Conn {
	var cs []net.Conn
	for c, id := range rm.conns {
		if d := rm.devices[id]; d == nil || which(d) {
			cs = append(cs, c)
		}
	}
	return cs
}

// ends is when d is no longer a device (gone).
func ends(d *Device) time.Time {
	if !d.Approved {
		return d.Added.Add(pendingLife)
	}
	return d.Added.Add(deviceLife)
}

// expireLocked sets the timer for the next device to go: then it goes, its
// connections close, and the person and a waiting device hear it.
func (rm *remote) expireLocked() {
	rm.stopTimerLocked(&rm.expire)
	if rm.ctx == nil || rm.ctx.Err() != nil {
		return
	}
	var next time.Time
	for _, d := range rm.devices {
		if t := ends(d); next.IsZero() || t.Before(next) {
			next = t
		}
	}
	if !next.IsZero() {
		rm.scheduleLocked(&rm.expire, time.Until(next)+time.Second)
	}
}

// Both timers retry a save. A callback already running may be waiting on mu
// when it is replaced or stopped, so check ownership before writing.
func (rm *remote) scheduleLocked(slot **time.Timer, delay time.Duration) {
	rm.work.Add(1)
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		defer rm.work.Done()
		rm.mu.Lock()
		defer rm.mu.Unlock()
		if *slot != timer || rm.ctx.Err() != nil {
			return
		}
		*slot = nil
		if err := rm.saveLocked(); err != nil {
			slog.Warn("remote devices", "err", err)
		}
	})
	*slot = timer
}

func (rm *remote) stopTimerLocked(slot **time.Timer) {
	if *slot != nil {
		if (*slot).Stop() {
			rm.work.Done()
		}
		*slot = nil
	}
}

func remoteDir(data string) string { return filepath.Join(data, "remote") }

// openRemote reads what `remote join` wrote, if it ran, and the state since.
func openRemote(s *shell) (*remote, error) {
	dir := remoteDir(s.data)
	rm := &remote{s: s, dir: dir, done: make(chan struct{}), names: map[string]string{}, devices: map[string]*Device{}, passes: map[string]pass{},
		ports: map[string]int{}, fronts: map[string]*directFront{}, conns: map[net.Conn]string{}, live: map[string]int{}, ring: make(chan struct{}),
		assistants: map[string]*Assistant{}, aiServers: map[string]*mcp.Server{}}
	rm.aiMCP = make(map[string]http.Handler)
	rm.clients = map[string]*oauthClient{}
	rm.oauth = oauthState{requests: map[string]*authRequest{}, codes: map[string]*authCode{}, access: map[string]accessToken{},
		documents: map[string]documentEntry{}, fetch: documentFetcher()}
	b, err := readStored(filepath.Join(dir, "remote.json"), -1)
	switch {
	case err == nil:
		if err := json.Unmarshal(b, &rm.conf); err != nil {
			return nil, fmt.Errorf("remote.json: %w", err)
		}
		if err := rm.checkHub(); err != nil {
			return nil, err
		}
		rm.joined = true
	case !errors.Is(err, os.ErrNotExist):
		return nil, err
	}
	var st remoteState
	b, err = readProfileFile(filepath.Join(s.data, "remote-revoked.json"))
	if errors.Is(err, os.ErrNotExist) {
		b, err = readStored(filepath.Join(dir, "state.json"), -1)
	} else if err == nil {
		rm.persistFailed = true
	}
	hadState := err == nil
	switch {
	case err == nil:
		var saved *remoteState
		if err := json.Unmarshal(b, &saved); err != nil || saved == nil {
			return nil, errors.New("invalid remote state")
		}
		st = *saved
	case !errors.Is(err, os.ErrNotExist):
		return nil, fmt.Errorf("state.json: %w", err)
	}
	rm.cleanup, rm.retired = st.Cleanup, st.Retired
	rm.off, rm.direct = st.Off, st.Direct
	if st.DirectTLS != nil {
		if st.Direct {
			return nil, errors.New("conflicting direct access settings")
		}
		rm.direct, rm.directTLS = *st.DirectTLS, true
	} else if !st.Direct {
		rm.directTLS = !slices.ContainsFunc(st.Devices, func(d *Device) bool { return d != nil && d.Direct })
	}
	for app, p := range st.Ports {
		if p > 0 && p <= 65535 {
			rm.ports[app] = p
		}
	}
	if err := rm.loadNames(st.Names); err != nil {
		return nil, err
	}
	if name := strings.ToLower(st.Connector); rm.connectorOurs(name) {
		rm.conn = name
	}
	// Device cookies issued at a gateway-ended address must never authorize
	// a newly sealed home. Direct pairings have their own origin and trust.
	changed := hadState && st.Channel != rm.channelID()
	if changed {
		st.Assistants, st.Clients = nil, nil
	}
	// Each browser permanently pins both the endpoint and the page signer
	// at an origin. Never ask it to accept a replacement at an old address.
	// Changing just the page signer leaves the OAuth issuer intact.
	if rm.conf.Wrap != "" && len(rm.names) != 0 && !changed {
		if err := rm.ensureChannelKeyLocked(); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("reading browser identity: %w", err)
		}
	}
	retirePages := rm.conf.Wrap != "" && len(st.Names) != 0 &&
		(changed || rm.conn == "" || rm.names[deviceHome] == "" || st.PagePin == "" || st.PagePin != rm.wrapped.pin)
	if retirePages {
		clear(rm.names)
	}
	rePair := changed || (rm.conf.Own || rm.conf.Wrap != "") && rm.names[deviceHome] == ""
	for _, d := range st.Devices {
		if d == nil || d.ID == "" || d.Added.IsZero() || rm.devices[d.ID] != nil {
			return nil, errors.New("invalid device in remote state")
		}
		if rePair && !d.Direct {
			rm.cleanup = append(rm.cleanup, d.ID)
			continue
		}
		if d.App != "" && d.Keys == nil { // of one app: it reaches that one, at its address
			d.Apps, d.Keys = []string{d.App}, map[string]string{d.App: d.Hash}
		}
		d.App, d.Hash = "", ""
		d.GuestTitle = ""
		if d.GuestView != "" && (d.All || len(d.Apps) != 0 || d.Edit || d.Direct && !rm.directTLS) {
			return nil, errors.New("invalid guest device in remote state")
		}
		if d.Revision == 0 {
			d.Revision = 1
		}
		d.savedSeen = d.Seen
		rm.devices[d.ID] = d
	}
	for _, a := range st.Assistants {
		if a == nil || a.ID == "" || (a.Hash == "") == (a.ClientID == "") || rm.assistants[a.ID] != nil {
			return nil, errors.New("invalid AI chat in remote state")
		}
		// A refresh grant belongs to its issuer. Losing the pinned key or
		// changing zones requires a new sign-in at the new address.
		if a.ClientID != "" && rm.conn == "" {
			continue
		}
		if a.Version == 0 {
			a.Version = 1
		}
		if !a.Approved {
			a.Manage, a.Create = nil, false
		}
		a.savedSeen = a.Seen
		rm.assistants[a.ID] = a
	}
	if rm.conn == "" {
		st.Clients = nil
	}
	for _, c := range st.Clients {
		if c == nil || c.ID == "" || len(c.Redirects) == 0 || rm.clients[c.ID] != nil {
			return nil, errors.New("invalid OAuth client in remote state")
		}
		rm.clients[c.ID] = c
	}
	// Commit retirement even when offline. A chat-only profile can change
	// channels without any page names. Restoring the previous settings
	// must not bring back a retired grant.
	if retirePages || changed {
		if err := rm.saveLocked(); err != nil {
			return nil, fmt.Errorf("retiring remote access: %w", err)
		}
	}
	return rm, nil
}

func (rm *remote) saveLocked() error {
	rm.changedLocked()
	for id, d := range rm.devices {
		if gone(d) {
			delete(rm.devices, id)
			rm.cleanup = append(rm.cleanup, id)
		}
	}
	rm.closeLocked(func(*Device) bool { return false }) // those of devices just gone
	rm.expireLocked()
	rm.cleanViewsLocked()
	err := rm.writeStateLocked(filepath.Join(rm.dir, "state.json"))
	if err == nil && rm.persistFailed {
		err = os.Remove(filepath.Join(rm.s.data, "remote-revoked.json"))
		if errors.Is(err, os.ErrNotExist) {
			err = nil
		}
	}
	if err == nil {
		for _, d := range rm.devices {
			d.savedSeen = d.Seen
		}
		for _, a := range rm.assistants {
			a.savedSeen = a.Seen
		}
	}
	rm.persistFailed = err != nil
	rm.retryLocked()
	return err
}

// flushSeen persists the final observations between hourly updates.
func (rm *remote) flushSeen() error {
	if rm == nil {
		return nil
	}
	rm.mu.Lock()
	defer rm.mu.Unlock()
	for _, d := range rm.devices {
		if !d.Seen.Equal(d.savedSeen) {
			return rm.saveLocked()
		}
	}
	for _, a := range rm.assistants {
		if !a.Seen.Equal(a.savedSeen) {
			return rm.saveLocked()
		}
	}
	return nil
}

// A failed settings write must never leave new grants live. Callers roll
// grants back under mu before recording any restrictions in this fallback.
func (rm *remote) revokedLocked() {
	if err := rm.writeStateLocked(filepath.Join(rm.s.data, "remote-revoked.json")); err != nil {
		slog.Warn("remote restrictions could not be saved", "err", err)
	}
}

func (rm *remote) retryLocked() {
	if !rm.persistFailed && len(rm.cleanup) == 0 {
		rm.stopTimerLocked(&rm.retry)
	} else if rm.retry == nil && rm.ctx != nil && rm.ctx.Err() == nil {
		rm.scheduleLocked(&rm.retry, 30*time.Second)
	}
}

func (rm *remote) cleanViewsLocked() {
	rm.cleanup = slices.DeleteFunc(rm.cleanup, func(id string) bool {
		if id == "" || rm.devices[id] != nil {
			return true
		}
		if err := rm.s.dropViews(id); err != nil {
			slog.Warn("could not remove a device's saved views", "err", err)
			return false
		}
		return true
	})
}

func (rm *remote) writeStateLocked(file string) error {
	st := remoteState{Cleanup: rm.cleanup, Off: rm.off, Ports: rm.ports, Retired: rm.retired, Names: rm.names, Connector: rm.conn, Devices: make([]*Device, 0, len(rm.devices))}
	st.Channel = rm.channelID()
	if rm.conf.Wrap != "" && len(rm.names) != 0 {
		st.PagePin = rm.wrapped.pin
	}
	if rm.directTLS {
		st.DirectTLS = &rm.direct
	} else {
		st.Direct = rm.direct
	}
	for _, d := range rm.devices {
		st.Devices = append(st.Devices, d)
	}
	sort.Slice(st.Devices, func(i, j int) bool { return st.Devices[i].Added.Before(st.Devices[j].Added) })
	for _, a := range rm.assistants {
		st.Assistants = append(st.Assistants, a)
	}
	sort.Slice(st.Assistants, func(i, j int) bool { return st.Assistants[i].Added.Before(st.Assistants[j].Added) })
	for _, c := range rm.clients {
		st.Clients = append(st.Clients, c)
	}
	sort.Slice(st.Clients, func(i, j int) bool { return st.Clients[i].Added.Before(st.Clients[j].Added) })
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		return err
	}
	return writeAtomic(file, b)
}

// An unrelated install ends outstanding passes, selected grants and pending
// pairings. Devices granted every future app keep that choice but must return
// through their home, at a new origin, with a new cookie.
func (rm *remote) forgetApp(id string) error {
	rm.switching.Lock()
	defer rm.switching.Unlock()
	rm.mu.Lock()
	if !rm.code.All && slices.Contains(rm.code.Apps, id) {
		rm.code = pairCode{}
	}
	// Pending OAuth grants have no chat yet. Used codes stay until expiry
	// so replay detection can still revoke the original chat.
	if c := rm.oauth.connect; c != nil && slices.Contains(c.manage, id) {
		rm.oauth.connect = nil
	}
	for h, c := range rm.oauth.codes {
		if c.chat == "" && slices.Contains(c.manage, id) {
			delete(rm.oauth.codes, h)
		}
	}
	for k, p := range rm.passes {
		if p.app == id {
			delete(rm.passes, k)
		}
	}
	delete(rm.names, id)
	if port := rm.ports[id]; port != 0 {
		rm.retired = append(rm.retired, port)
		delete(rm.ports, id)
	}
	affected := map[string]bool{}
	for _, d := range rm.devices {
		// Even a picker that didn't previously select this app names the
		// former installation. Require a fresh choice after replacement.
		d.Revision++
		if !d.reaches(id) && d.Keys[id] == "" {
			continue
		}
		affected[d.ID] = true
		if !d.Approved && !d.All {
			delete(rm.devices, d.ID)
			continue
		}
		d.Apps = slices.DeleteFunc(d.Apps, func(app string) bool { return app == id })
		delete(d.Keys, id)
	}
	for _, a := range rm.assistants {
		a.Manage = slices.DeleteFunc(a.Manage, func(app string) bool { return app == id })
		a.Version++
	}
	active := rm.deviceConnsLocked(func(d *Device) bool { return affected[d.ID] })
	// Always persist restrictions, even on a retry with nothing left in
	// memory to remove. The fallback also protects a restart before retry.
	err := rm.saveLocked()
	if err != nil {
		rm.revokedLocked()
	}
	rm.mu.Unlock()
	if f := rm.fronts[id]; f != nil {
		_ = f.hs.Close()
		delete(rm.fronts, id)
	}
	closeDeviceConns(active)
	return err
}

// ---------------------------------------------------------- serving ---

// start serves devices until ctx ends: directly, if the person turned that on,
// and at the hub, if joined and the person didn't turn it off.
func (rm *remote) start(ctx context.Context, next http.Handler) error {
	rm.switching.Lock()
	defer rm.switching.Unlock()
	rm.mu.Lock()
	rm.ctx, rm.next = ctx, next
	rm.expireLocked()
	rm.retryLocked()
	rm.mu.Unlock()
	context.AfterFunc(ctx, rm.shutdown)
	if rm.direct {
		if err := rm.setDirect(true); err != nil {
			slog.Warn("direct access is off", "err", err)
		}
	} else {
		rm.syncDirect()
	}
	rm.mu.Lock()
	relay := rm.joined && !rm.off
	rm.mu.Unlock()
	if !relay {
		return nil
	}
	return rm.connect(ctx)
}

// Shutdown joins startup through switching. Do not hold it while waiting
// for handlers, which may themselves be trying to open an app.
func (rm *remote) shutdown() {
	rm.switching.Lock()
	rm.mu.Lock()
	rm.stopTimerLocked(&rm.retry)
	rm.stopTimerLocked(&rm.expire)
	active := rm.deviceConnsLocked(func(d *Device) bool { return d.Direct })
	rm.mu.Unlock()
	rm.stopDirect()
	rm.disconnect()
	rm.switching.Unlock()
	closeDeviceConns(active)
	rm.work.Wait()
	close(rm.done)
}

// Use the local server's drain deadline for device requests as well.
func (rm *remote) waitShutdown(ctx context.Context) error {
	if rm == nil {
		return nil
	}
	select {
	case <-rm.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("waiting for device requests: %w", ctx.Err())
	}
}

// Closing an HTTP server does not wait for active requests. Admit each
// handler under the same lock that shutdown acquires after cancellation.
func (rm *remote) deviceServer(ctx context.Context, next http.Handler) *http.Server {
	return &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rm.mu.Lock()
			if ctx.Err() != nil {
				rm.mu.Unlock()
				http.Error(w, "stopping", http.StatusServiceUnavailable)
				return
			}
			rm.work.Add(1)
			rm.mu.Unlock()
			defer rm.work.Done()
			next.ServeHTTP(w, r)
		}),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 30 * time.Second, IdleTimeout: 2 * time.Minute,
		ErrorLog:    log.New(io.Discard, "", 0),
		ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, connKey{}, c) },
		ConnState: func(c net.Conn, st http.ConnState) {
			if st == http.StateClosed {
				rm.detach(c)
			}
		},
	}
}

type connKey struct{}
type deviceKey struct{}

// An app on a device uses the app's local credential after forwarding.
// Check the original device grant again after reading a potentially slow body.
func (s *shell) deviceCurrent(r *http.Request, app string) bool {
	d, _ := r.Context().Value(deviceKey{}).(*Device)
	return d == nil || s.remote != nil && r.Context().Err() == nil && s.remote.attach(r, d, app)
}

// attach counts the request's connection as the device's: it is connected.
// False when the device was forgotten, or no longer reaches key (an app, or
// deviceHome), since it was read: the request goes no further.
func (rm *remote) attach(r *http.Request, device *Device, key string) bool {
	return rm.attachStatus(r, device, key) == http.StatusOK
}

// A browser can reuse a connection after pairing again. Keep that
// connection bound to its original device and ask for a fresh one.
func (rm *remote) attachStatus(r *http.Request, device *Device, key string) int {
	id := device.ID
	c, _ := r.Context().Value(connKey{}).(net.Conn)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if d := rm.devices[id]; d == nil || d.Revision != device.Revision || gone(d) || !d.Approved || (key != deviceHome && !d.reaches(key)) ||
		(d.Direct && !rm.direct) || (!d.Direct && rm.off) || (rm.ctx != nil && rm.ctx.Err() != nil) {
		return http.StatusUnauthorized
	}
	if c == nil {
		return http.StatusOK
	}
	if owner, ok := rm.conns[c]; ok {
		if owner != id {
			return http.StatusMisdirectedRequest
		}
		return http.StatusOK
	}
	rm.conns[c] = id
	if rm.live[id]++; rm.live[id] == 1 {
		rm.changedLocked()
	}
	return http.StatusOK
}

func (rm *remote) detach(c net.Conn) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	id, ok := rm.conns[c]
	if !ok {
		return
	}
	delete(rm.conns, c)
	if rm.live[id]--; rm.live[id] <= 0 {
		delete(rm.live, id)
		rm.changedLocked()
	}
}

// deviceToken is the token the app's page on a device asks the API with, as
// the app's local page asks with the app's own: a link from another site,
// which the device's cookie goes with, has none.
func (rm *remote) deviceToken(id, app string, direct bool) string {
	key := rm.s.token
	if app != deviceHome {
		key = rm.s.appToken(app)
	}
	m := hmac.New(sha256.New, []byte(key))
	_, _ = fmt.Fprintf(m, "device:%t:%s:%s", direct, app, id)
	return hex.EncodeToString(m.Sum(nil))
}

// way is how a device reached this computer: through the relay, at origin
// https://<a random name>, or directly, at https://<this computer's
// address>:<a port>. A device paired one way is a device that way alone.
type way struct {
	proof  string // only after authenticating the browser key
	origin string
	direct bool
}

func (wy way) secure() bool { return strings.HasPrefix(wy.origin, "https://") }

func (wy way) directOrigin(host string, port int) string {
	scheme := "http://"
	if wy.secure() {
		scheme = "https://"
	}
	return scheme + net.JoinHostPort(host, strconv.Itoa(port))
}

// Cookies are shared across ports, so direct apps need distinct names.
func (wy way) cookie(key string) string {
	name := deviceCookie
	if !wy.secure() {
		name = "webapps-device"
	}
	if wy.direct && key != deviceHome {
		name += "-" + key
	}
	return name
}

func (wy way) issueCookie(w http.ResponseWriter, key, id, secret string) {
	if wy.proof != "" {
		return
	}
	//nolint:gosec // G124: only legacy direct HTTP requires an insecure cookie
	// nosemgrep: go.lang.security.audit.net.cookie-missing-secure.cookie-missing-secure
	http.SetCookie(w, &http.Cookie{Name: wy.cookie(key), Value: id + "." + secret, Path: "/", MaxAge: int(deviceLife.Seconds()),
		Secure: wy.secure(), HttpOnly: true, SameSite: http.SameSiteLaxMode})
}

// deviceHeaders are those of every answer to a device.
func deviceHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Referrer-Policy", "same-origin") // not no-referrer: with it a form's POST says Origin: null
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Content-Security-Policy", "frame-ancestors 'none'")
	h.Set("Cache-Control", "no-store")
}

// serveHome serves a device at its home, reached one way: pairing, waiting,
// and once approved, the apps it reaches, each to open.
func (rm *remote) serveHome(w http.ResponseWriter, r *http.Request, wy way) {
	deviceHeaders(w)
	if r.URL.Path == pairPath {
		rm.pair(w, r, wy)
		return
	}
	d := rm.deviceOf(r, deviceHome, wy)
	if r.URL.Path == waitPath {
		rm.wait(w, r, d)
		return
	}
	words := pageWords(r)
	switch {
	case d == nil:
		devicePage(w, http.StatusUnauthorized, words.scan, "", false)
		return
	case !d.Approved:
		devicePage(w, http.StatusForbidden, rm.fill(words.waiting, d.Label),
			`<p class="confirm">`+rm.confirmCode(d.ID)+`</p>`, true)
		return
	}
	if status := rm.attachStatus(r, d, deviceHome); status != http.StatusOK {
		devicePage(w, status, words.cantOpen, "", false)
		return
	}
	rm.saw(d)
	if d.GuestView != "" {
		rm.seat(w, r, d, wy)
		return
	}
	if app, ok := strings.CutPrefix(r.URL.Path, openPath); ok {
		rm.open(w, r, d, app, wy)
		return
	}
	if app, ok := strings.CutPrefix(r.URL.Path, iconPath); ok {
		rm.icon(w, r, d, app)
		return
	}
	rm.seat(w, r, d, wy)
}

// open gives the device a pass to app, at the app's own address: its port
// here, or its random name, given now if it has none.
func (rm *remote) open(w http.ResponseWriter, r *http.Request, d *Device, asked string, wy way) {
	w.Header().Set("Content-Security-Policy", "frame-ancestors 'self'")
	a, ok := rm.s.verifiedApp(asked)
	if !ok || !d.reaches(a.ID) {
		if r.Method == http.MethodHead {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, "/", http.StatusSeeOther) // its home, as it is now
		return
	}
	app := a.ID
	origin := ""
	if wy.direct {
		if port := rm.frontFor(app); port != 0 {
			host, _, _ := net.SplitHostPort(r.Host) // the address it reached this computer at, which directHost checked
			origin = wy.directOrigin(host, port)
		}
	} else {
		rm.mu.Lock()
		var err error
		if rm.names[app] == "" || rm.persistFailed {
			rm.nameLocked(app)
			err = rm.saveLocked()
		}
		if n := rm.names[app]; n != "" && err == nil {
			origin = "https://" + n
		}
		rm.mu.Unlock()
	}
	if origin == "" {
		devicePage(w, http.StatusServiceUnavailable, pageWords(r).cantOpen, "", false)
		return
	}
	rm.mu.Lock()
	if current := rm.devices[d.ID]; current == nil || current.Revision != d.Revision {
		rm.mu.Unlock()
		http.Error(w, "the device changed", http.StatusForbidden)
		return
	}
	// The device checks it can reach the app's separate TLS address with
	// HEAD. Only a real navigation needs a pass.
	if wy.proof != "" && r.Method == http.MethodHead {
		rm.mu.Unlock()
		w.Header().Set("X-WebApps-Page", origin)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	target := launchPath
	if r.Method != http.MethodHead {
		now := time.Now()
		for k, ps := range rm.passes {
			if now.After(ps.until) {
				delete(rm.passes, k)
			}
		}
		p := randID() + randID()
		rm.passes[p] = pass{device: d.ID, app: app, revision: d.Revision, until: now.Add(passLife)}
		if wy.proof != "" {
			target = rm.wrapped.fragment(rm.conn, url.Values{"p": {p}, "o": {wy.origin}, "b": {hashOf(d.ID + "\x00" + origin)}})
		} else {
			target = enterPath + "?pass=" + p
		}
	}
	rm.mu.Unlock()
	//nolint:gosec // G710: the origin is this computer's own address, which directHost checked, or a random name of the shell's own
	// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
	http.Redirect(w, r, origin+target, http.StatusSeeOther)
}

// lowerExt is a file's extension, in lower case.
func lowerExt(name string) string { return strings.ToLower(path.Ext(name)) }

// iconTypes are the files an icon may be: pictures, never a page.
var iconTypes = map[string]bool{".svg": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true, ".ico": true}

// icon is an app's icon, for a device's home to show: as the app's own page
// has it, as a picture alone. It is served on the home's address, so nothing
// in it runs there: not a page, and an SVG's script sandboxed.
func (rm *remote) icon(w http.ResponseWriter, r *http.Request, d *Device, app string) {
	revMu.RLock()
	a, ok := rm.s.verifiedApp(app)
	if !ok || !d.reaches(app) || a.Icon == "" || r.Method != http.MethodGet || !iconTypes[lowerExt(a.Icon)] || !rm.attach(r, d, app) {
		revMu.RUnlock()
		http.NotFound(w, r)
		return
	}

	q := r.Clone(r.Context())
	q.URL.Path, q.URL.RawPath, q.URL.RawQuery = a.Icon, "", ""
	q.Host, q.RemoteAddr, q.TLS = strings.TrimPrefix(rm.s.appOrigin(app), "http://"), "127.0.0.1:0", nil
	revMu.RUnlock()
	q.Header = http.Header{}
	rm.next.ServeHTTP(pictureOnly{noStore{w}}, q)
}

// pictureOnly answers with a picture's headers, whatever the handler set:
// nothing in it runs, and it is never read as anything else.
type pictureOnly struct{ noStore }

func (p pictureOnly) set() {
	h := p.Header()
	h.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	h.Set("X-Content-Type-Options", "nosniff")
}

func (p pictureOnly) WriteHeader(code int) {
	p.set()
	p.noStore.WriteHeader(code)
}

func (p pictureOnly) Write(b []byte) (int, error) {
	p.set()
	return p.noStore.Write(b)
}

// enter takes a pass at app's own address: the device's secret there, as a
// cookie of that address, and the app.
func (rm *remote) enter(w http.ResponseWriter, r *http.Request, app string, wy way) {
	p := r.URL.Query().Get("pass")
	rm.mu.Lock()
	ps, ok := rm.passes[p]
	delete(rm.passes, p)
	d := rm.devices[ps.device]
	if !ok || r.Method != http.MethodGet || time.Now().After(ps.until) || ps.app != app || !rm.appHereLocked(app, wy) ||
		d == nil || gone(d) || !d.Approved || d.Revision != ps.revision || d.Direct != wy.direct || !d.reaches(app) ||
		wy.proof != "" && !rm.bindAppLocked(wy.proof, ps) {
		rm.mu.Unlock()
		devicePage(w, http.StatusForbidden, pageWords(r).scan, "", false)
		return
	}
	if wy.proof != "" {
		rm.mu.Unlock()
		http.Redirect(w, r, launchPath, http.StatusSeeOther)
		return
	}
	if d.Keys == nil {
		d.Keys = map[string]string{}
	}
	secret := randID() + randID()
	old := maps.Clone(d.Keys)
	d.Keys[app] = hashOf(secret)
	id := d.ID
	err := rm.saveLocked()
	if err != nil {
		d.Keys = old
	}
	rm.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	wy.issueCookie(w, app, id, secret)
	http.Redirect(w, r, launchPath, http.StatusSeeOther)
}

// homeOf is the device's home's address, the way wy reached this computer,
// as a device at host (directly) finds it: "" if it has none yet.
func (rm *remote) homeOf(host string, wy way) string {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	if !wy.direct {
		if n := rm.names[deviceHome]; n != "" {
			return "https://" + n
		}
		return ""
	}
	port := rm.ports[deviceHome]
	h, _, err := net.SplitHostPort(host)
	if port == 0 || err != nil {
		return ""
	}
	return wy.directOrigin(h, port)
}

// The listener or relay may have selected this app before a replacement
// retired the address. Check the binding again with the credentials.
func (rm *remote) appHereLocked(app string, wy way) bool {
	if !wy.direct {
		return !rm.off && rm.names[app] != "" && wy.origin == "https://"+rm.names[app]
	}
	_, addr, _ := strings.Cut(wy.origin, "://")
	_, port, err := net.SplitHostPort(addr)
	return err == nil && rm.direct && rm.directTLS == wy.secure() && rm.ports[app] != 0 && port == strconv.Itoa(rm.ports[app])
}

// serveApp serves a device at app's own address, reached one way: the pass
// its home gave it, and then the app as its own page is served here (next is
// the shell's own handler). A device without its cookie here goes home for
// one.
func (rm *remote) serveApp(w http.ResponseWriter, r *http.Request, next http.Handler, app string, wy way) {
	deviceHeaders(w)
	// Home frames the whole handoff, including any error during launch.
	home := rm.homeOf(r.Host, wy)
	if home != "" {
		w.Header().Set("Content-Security-Policy", "frame-ancestors 'self' "+home)
	}
	if r.URL.Path == enterPath {
		w.Header().Set("Referrer-Policy", "no-referrer")
		rm.enter(w, r, app, wy)
		return
	}
	if r.Method == http.MethodHead && r.URL.Path == launchPath {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Bind the address, cookie and both tokens to one installation. Release
	// the lease before dispatch: a room can stay open indefinitely, and the
	// shell rechecks the captured local host before serving it.
	lease := rm.s.appAccess(app)
	lease.RLock()
	rm.mu.Lock()
	here := rm.appHereLocked(app, wy)
	rm.mu.Unlock()
	if !here {
		lease.RUnlock()
		http.NotFound(w, r)
		return
	}
	local, appToken := rm.s.appAddress(app, metaOf(rm.s.data, app))
	d := rm.deviceOf(r, app, wy)
	if d == nil || !d.Approved {
		lease.RUnlock()
		// We just issued a cookie. If it did not come back, automatically
		// asking home for another pass would loop until the browser gave up.
		if r.URL.Path == launchPath {
			words := pageWords(r)
			devicePage(w, http.StatusUnauthorized, words.noSession, `<a href="/">`+words.retry+`</a>`, false)
			return
		}
		if home == "" || r.Method != http.MethodGet || r.Header.Get("Authorization") != "" || r.Header.Get("Upgrade") != "" {
			devicePage(w, http.StatusUnauthorized, pageWords(r).scan, "", false)
			return
		}
		//nolint:gosec // G710: home is this computer's own address, which directHost checked, or a random name of the shell's own
		// nosemgrep: go.lang.security.injection.open-redirect.open-redirect
		http.Redirect(w, r, home+openPath+app, http.StatusSeeOther)
		return
	}
	if status := rm.attachStatus(r, d, app); status != http.StatusOK {
		lease.RUnlock()
		devicePage(w, status, pageWords(r).cantOpen, "", false)
		return
	}
	token := rm.deviceToken(d.ID, app, wy.direct)
	lease.RUnlock()
	rm.saw(d)
	if r.URL.Path == "/" || r.URL.Path == launchPath {
		// The app's page, as the shell opens it, with the device's token.
		http.Redirect(w, r, "/apps/"+app+"/#token="+token, http.StatusFound)
		return
	}
	// Past the app's own files, the API: asked with the device's token
	// alone, which only the app's page on the device has. Its rooms'
	// socket, which a browser opens with no token, from its page alone.
	p := pagePath(r)
	// Static imports carry the app's cookie but cannot set a bearer header.
	module := installedModule(p) && r.URL.EscapedPath() == p && (r.Method == http.MethodGet || r.Method == http.MethodHead)
	page := appPageFile(app, p) || p == roomsPath || module
	if !page && subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte("Bearer "+token)) != 1 {
		http.Error(w, "only the app's page asks this", http.StatusUnauthorized)
		return
	}
	// Its tasks too: what an app's page does on a device is its maker's to
	// choose, as on this computer. The device's own home starts none (seat).
	if !originMatchesOrAbsent(r, wy.origin) {
		http.Error(w, "origin not allowed", http.StatusForbidden)
		return
	}
	// As the app's own page asks, from this computer: every check after
	// this is the one its page gets.
	if p == roomsPath && r.ProtoMajor == 1 {
		// HTTP hands the connection to the socket. Keep it revocable until the reader returns.
		if c, ok := r.Context().Value(connKey{}).(net.Conn); ok {
			defer rm.detach(c)
		}
	}
	ctx := context.WithValue(r.Context(), deviceKey{}, d)
	ctx = context.WithValue(ctx, pageOriginKey{}, strings.ToLower(wy.origin))
	q := r.Clone(context.WithValue(ctx, framerKey{}, home))
	q.Host, q.RemoteAddr, q.TLS = strings.TrimPrefix(local, "http://"), "127.0.0.1:0", nil
	q.Header.Del("Cookie")
	if page {
		q.URL.Path, q.URL.RawPath = p, ""
		q.Header.Del("Authorization")
	} else {
		q.Header.Set("Authorization", "Bearer "+appToken)
	}
	if r.Header.Get("Origin") != "" {
		q.Header.Set("Origin", local)
	}
	next.ServeHTTP(noStore{w}, q)
}

// wait tells a waiting device, as a server-sent event, the moment the person
// decides it (or it goes): its page then asks again.
func (rm *remote) wait(w http.ResponseWriter, r *http.Request, d *Device) {
	events(w, r, func() (string, <-chan struct{}, bool) {
		rm.mu.Lock()
		defer rm.mu.Unlock()
		if d == nil {
			return "decided", nil, true
		}
		if kept := rm.devices[d.ID]; kept == nil || gone(kept) || kept.Approved {
			return "decided", nil, true
		}
		return "", rm.ring, false
	})
}

// events writes server-sent events: each event() is the data to send now ("" for
// none), the ring to wait on for the next, and whether it was the last. A
// comment every keepAlive keeps a proxy on the way from taking it for idle.
func events(w http.ResponseWriter, r *http.Request, event func() (data string, ring <-chan struct{}, last bool)) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(200)
	fl, _ := w.(http.Flusher)
	flush := func() {
		if fl != nil {
			fl.Flush()
		}
	}
	tick := time.NewTicker(keepAlive)
	defer tick.Stop()
	for {
		data, ring, last := event()
		if data != "" {
			// Event-stream data is a JSON encoding or a fixed status word.
			// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return
			}
		}
		flush()
		if last {
			return
		}
	wait:
		for {
			select {
			case <-ring:
				break wait
			case <-tick.C:
				if _, err := io.WriteString(w, ": keep-alive\n\n"); err != nil {
					return
				}
				flush()
			case <-r.Context().Done():
				return
			}
		}
	}
}

// noStore keeps what a device is sent out of its disk: whatever the handler
// said of caching, the response is no-store.
type noStore struct{ http.ResponseWriter }

func (n noStore) WriteHeader(code int) {
	n.Header().Set("Cache-Control", "no-store")
	n.ResponseWriter.WriteHeader(code)
}

func (n noStore) Write(b []byte) (int, error) {
	n.Header().Set("Cache-Control", "no-store") // as Write's own WriteHeader(200) would
	return n.ResponseWriter.Write(b)
}

// FlushError passes a stream's events on as they come (the API's server-sent
// events), no-store too when it is what sends the header.
func (n noStore) FlushError() error {
	n.Header().Set("Cache-Control", "no-store")
	return http.NewResponseController(n.ResponseWriter).Flush()
}

func (n noStore) Flush() { _ = n.FlushError() }

func (n noStore) Unwrap() http.ResponseWriter { return n.ResponseWriter } // http.ResponseController's deadlines

// deviceOf is the device the request's cookie is, at key's address (an app's,
// or deviceHome's): nil if none, or if it no longer reaches that app.
func (rm *remote) deviceOf(r *http.Request, key string, wy way) *Device {
	if wy.proof != "" {
		return rm.wrappedDevice(key, wy)
	}
	c, err := r.Cookie(wy.cookie(key))
	if err != nil {
		return nil
	}
	id, secret, ok := strings.Cut(c.Value, ".")
	if !ok {
		return nil
	}
	hash := hashOf(secret)
	rm.mu.Lock()
	defer rm.mu.Unlock()
	d := rm.devices[id]
	if d == nil || d.Direct != wy.direct || gone(d) || (d.GuestView != "" && !wy.secure()) || (key != deviceHome && !d.reaches(key)) {
		return nil
	}
	if want := d.Keys[key]; want == "" || subtle.ConstantTimeCompare([]byte(hash), []byte(want)) != 1 {
		return nil
	}
	cp := *d
	cp.Keys, cp.Apps = nil, slices.Clone(d.Apps)
	return &cp
}

func (rm *remote) saw(d *Device) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	kept := rm.devices[d.ID]
	if kept == nil {
		return
	}
	now := time.Now()
	// Kept on disk the first time, and hourly: not on every request.
	save := kept.savedSeen.IsZero() || now.Sub(kept.savedSeen) >= time.Hour
	kept.Seen = now
	if save {
		if err := rm.saveLocked(); err != nil {
			slog.Warn("remote devices", "err", err)
		}
	}
}

// pair shows the code's page (GET: a link's preview uses nothing) and takes
// the code (POST): a device, waiting for the person's approval.
func (rm *remote) pair(w http.ResponseWriter, r *http.Request, wy way) {
	words := pageWords(r)
	switch r.Method {
	case http.MethodGet:
		code := pairingCode(r.URL.Query().Get("code"))
		// This computer's name is for whoever has its live code: the page
		// itself is anyone's to ask for.
		text := words.pairPlain
		rm.mu.Lock()
		live := rm.code.accepts(code, wy)
		rm.mu.Unlock()
		if live {
			text = rm.fill(words.pair)
		}
		devicePage(w, 200, text, pairForm(words, code), false)
	case http.MethodPost:
		if !originMatchesOrAbsent(r, wy.origin) {
			http.Error(w, "origin not allowed", http.StatusForbidden)
			return
		}
		code := pairingCode(r.PostFormValue("code"))
		label := deviceLabel(r.PostFormValue("name"))
		if label == "" { // asked again, the code still good: it is how both ends will know the device
			devicePage(w, http.StatusBadRequest, words.needName, pairForm(words, code), false)
			return
		}
		id, secret, err := rm.redeem(code, label, wy)
		if err != nil {
			devicePage(w, http.StatusForbidden, words.badCode, "", false)
			return
		}
		wy.issueCookie(w, deviceHome, id, secret)
		http.Redirect(w, r, "/", http.StatusSeeOther)
	default:
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

// newCode is the one-time code, in place of any before: good once, for
// codeLife, for a device that reaches apps or a guest that sees one WebView.
func (rm *remote) newCode(sc scope) pairCode {
	// An offline editor may still show an old app with this same id. Issue
	// a code only for the installation it chose, on one side of any swap.
	revMu.RLock()
	defer revMu.RUnlock()
	for _, app := range sc.Apps {
		if metaOf(rm.s.data, app).Installation != sc.Installations[app] {
			return pairCode{}
		}
	}
	sc.Installations = nil
	pc := pairCode{code: freshCode(), until: time.Now().Add(codeLife), scope: sc}
	rm.mu.Lock()
	if rm.conf.Wrap != "" && !rm.off {
		pc.wrapped = freshCode()
		for pc.wrapped == pc.code {
			pc.wrapped = freshCode()
		}
	}
	rm.code = pc
	rm.changedLocked()
	rm.mu.Unlock()
	return pc
}

func freshCode() string {
	b := make([]byte, codeLen)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = codeLetters[int(b[i])%len(codeLetters)]
	}
	return string(b)
}

// A guest code is never previewed or redeemed over legacy direct HTTP.
func (pc pairCode) accepts(code string, wy way) bool {
	want := pc.code
	if wy.proof != "" {
		want = pc.wrapped
	}
	return want != "" && (pc.GuestView == "" || wy.secure()) && time.Now().Before(pc.until) &&
		subtle.ConstantTimeCompare([]byte(code), []byte(want)) == 1
}

// pairingCode is s as a one-time code, made of the code's own letters, or ""
// if it isn't one. Built from codeLetters rather than returning s, so gosec's
// taint check (G705) sees nothing of the request reach the page.
func pairingCode(s string) string {
	s = strings.ToUpper(strings.TrimSpace(s))
	if len(s) != codeLen {
		return ""
	}
	b := make([]byte, 0, codeLen)
	for i := range len(s) {
		at := strings.IndexByte(codeLetters, s[i])
		if at < 0 {
			return ""
		}
		b = append(b, codeLetters[at])
	}
	return string(b)
}

// deviceLabel is the name the person gave a device, on one line, at most 40
// characters; "" for none.
func deviceLabel(name string) string { return oneLine(name, 40) }

// oneLine is s on one line, its spaces single, at most n characters.
func oneLine(s string, n int) string {
	line := strings.Join(strings.Fields(s), " ")
	if r := []rune(line); len(r) > n {
		line = strings.TrimSpace(string(r[:n]))
	}
	return line
}

// pairForm is the form a device pairs with: its name, as the person gives it,
// and the code.
func pairForm(words deviceWords, code string) string {
	return `<form method="post" action="` + pairPath + `">` +
		`<label>` + words.label + ` <input name="name" maxlength="40" autocomplete="off" required></label>` +
		`<label>` + words.codeLabel + ` <input name="code" class="code" autocomplete="one-time-code" autocapitalize="characters" maxlength="8" value="` + html.EscapeString(code) + `"></label>` +
		`<button>` + words.pairButton + `</button></form>`
}

// redeem uses the code: a new device by the name the person gave it,
// reaching what the code said, waiting, and its secret at its home. Nothing
// the browser says of itself is kept.
func (rm *remote) redeem(code, label string, wy way) (id, secret string, err error) {
	rm.mu.Lock()
	defer rm.mu.Unlock()
	pc := rm.code
	if wy.direct && (!rm.direct || rm.directTLS != wy.secure()) || !pc.accepts(code, wy) ||
		wy.proof != "" && rm.homeProofLocked(wy.proof) != nil {
		return "", "", errors.New("no such code")
	}
	if pc.GuestView != "" {
		if _, err := rm.s.webViewByID(pc.GuestView); err != nil {
			return "", "", err
		}
	}
	rm.code = pairCode{}
	id, secret = randID(), randID()+randID()
	credential := hashOf(secret)
	if wy.proof != "" {
		credential = wy.proof
	}
	rm.devices[id] = &Device{ID: id, Revision: 1, Label: label, All: pc.All, Apps: slices.Clone(pc.Apps), Edit: pc.Edit, GuestView: pc.GuestView,
		Keys: map[string]string{deviceHome: credential}, Added: time.Now(), Direct: wy.direct}
	if err := rm.saveLocked(); err != nil {
		delete(rm.devices, id)
		return "", "", err
	}
	return id, secret, nil
}

// ------------------------------------------------- the person's API ---

// remoteApp is an app as the person chooses it for a device.
type remoteApp struct {
	Installation string `json:"installation"`
	ID           string `json:"id"`
	Name         string `json:"name"`
}

// remoteView is what the person's page shows, and the ring that rings when it
// changes (nil when there are no devices at all: the state couldn't be read).
func (s *shell) remoteView() (map[string]any, <-chan struct{}) {
	rm := s.remote
	if rm == nil {
		return map[string]any{"joined": false}, nil
	}
	// Keep the app list and the permissions of the devices and chats on
	// the same side of any replacement.
	revMu.RLock()
	apps := []remoteApp{}
	for _, a := range s.Apps() {
		apps = append(apps, remoteApp{ID: a.ID, Name: a.Name, Installation: metaOf(s.data, a.ID).Installation})
	}
	rm.mu.Lock()
	devices := []*Device{}
	for _, d := range rm.devices {
		if gone(d) {
			continue
		}
		cp := *d
		cp.Keys, cp.Apps, cp.Live = nil, slices.Clone(d.Apps), rm.live[d.ID] > 0
		devices = append(devices, &cp)
	}
	sort.Slice(devices, func(i, j int) bool { return devices[i].Added.Before(devices[j].Added) })
	v := map[string]any{"joined": rm.joined, "on": rm.joined && !rm.off, "canJoin": !rm.joined && s.enroll != nil, "connected": rm.atHubLocked(), "direct": rm.direct, "directTLS": rm.directTLS,
		"apps": apps, "devices": devices, "ai": rm.joined && (rm.conf.Zone != "" || rm.conf.Wrap != ""), "assistants": rm.assistantsViewLocked()}
	if c := rm.connectViewLocked(); c != nil {
		v["connecting"] = c
	}
	if rm.reconnect != "" {
		v["reconnect"] = rm.reconnect
	}
	if rm.persistFailed || len(rm.cleanup) > 0 {
		v["saveFailed"] = true
	}
	if rm.code.code != "" && time.Now().Before(rm.code.until) {
		v["code"] = rm.code.code
	}
	if rm.joined {
		v["host"] = rm.conf.Host
		v["sealedRelay"] = rm.conf.Own || rm.conf.Wrap != ""
		v["wrappedRelay"] = rm.conf.Wrap != ""
	} else if s.enroll != nil {
		v["sealedRelay"] = s.enroll.Own || s.enroll.Wrap != ""
	}
	ring := rm.ring
	rm.mu.Unlock()
	revMu.RUnlock()
	// Resolve titles once, outside the remote lock. Deleted views have no title.
	var titles map[string]string
	for _, d := range devices {
		if d.GuestView == "" {
			continue
		}
		if titles == nil {
			views, _ := s.savedWebViews()
			titles = make(map[string]string, len(views))
			for _, view := range views {
				titles[view.ID] = view.Title
			}
		}
		d.GuestTitle = titles[d.GuestView]
	}
	return v, ring
}

// A guest scope names just one saved WebView and gives no app access.
type scope struct {
	GuestView     string            `json:"guestView,omitempty"`
	All           bool              `json:"all"`
	Apps          []string          `json:"apps"`
	Edit          bool              `json:"edit"`
	Revision      uint64            `json:"revision,omitempty"`
	Installations map[string]string `json:"installations,omitempty"`
}

func (s *shell) readScope(w http.ResponseWriter, r *http.Request) (scope, bool) {
	var sc scope
	// A guest choice must stand alone, even when blank, null or sent
	// alongside an explicitly false flag. Never fall back to an app grant.
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<14))
	var fields map[string]json.RawMessage
	if err != nil || jsonutil.DecodeObject(raw, &fields, "guestView") != nil || json.Unmarshal(raw, &sc) != nil {
		writeJSON(w, 400, map[string]any{"error": "invalid device access"})
		return sc, false
	}
	if _, guest := fields["guestView"]; guest {
		if r.Method != http.MethodPost || len(fields) != 1 || sc.GuestView == "" {
			writeJSON(w, 400, map[string]any{"error": "choose one WebView alone"})
			return sc, false
		}
		if _, err := s.webViewByID(sc.GuestView); err != nil {
			writeJSON(w, 404, map[string]any{"error": "no such WebView"})
			return sc, false
		}
		return sc, true
	}
	if sc.All {
		sc.Apps = nil
		return sc, true
	}
	slices.Sort(sc.Apps)
	sc.Apps = slices.Compact(sc.Apps)
	for _, app := range sc.Apps {
		if _, ok := s.installed(app); !ok {
			writeJSON(w, 404, map[string]any{"error": "no such app: " + app})
			return sc, false
		}
	}
	if len(sc.Apps) == 0 {
		writeJSON(w, 400, map[string]any{"error": "choose every app, or one at least"})
		return sc, false
	}
	return sc, true
}

func readSwitch(w http.ResponseWriter, r *http.Request) (on bool, reconnect string, ok bool) {
	var body struct {
		On        *bool  `json:"on"`
		Reconnect string `json:"reconnect"`
	}
	if !readObject(w, r, 1<<10, &body) {
		return false, "", false
	}
	if body.On == nil {
		writeJSON(w, 400, map[string]any{"error": "expected on to be true or false"})
		return false, "", false
	}
	return *body.On, body.Reconnect, true
}

func (s *shell) remoteRoutes(mux *http.ServeMux) {
	// devices: the routes of devices either way; joined: of the relay.
	devices := func(h http.HandlerFunc) http.HandlerFunc {
		return s.personal(func(w http.ResponseWriter, r *http.Request) {
			if s.remote == nil {
				writeJSON(w, 500, map[string]any{"error": "devices are off: the shell couldn't read their state"})
				return
			}
			h(w, r)
		})
	}
	joined := func(h http.HandlerFunc) http.HandlerFunc {
		return devices(func(w http.ResponseWriter, r *http.Request) {
			if _, joined := s.remote.confNow(); !joined {
				writeJSON(w, 409, map[string]any{"error": "not joined to a hub: webapps-shell remote join"})
				return
			}
			h(w, r)
		})
	}
	mux.HandleFunc("GET /shell/remote", s.personal(func(w http.ResponseWriter, r *http.Request) {
		v, _ := s.remoteView()
		writeJSON(w, 200, v)
	}))
	// The same, as server-sent events: now, and again each time it changes
	// (once, when there are no devices at all).
	mux.HandleFunc("GET /shell/remote/events", s.personal(func(w http.ResponseWriter, r *http.Request) {
		events(w, r, func() (string, <-chan struct{}, bool) {
			v, ring := s.remoteView()
			b, _ := json.Marshal(v)
			return string(b), ring, ring == nil
		})
	}))
	// The relay's switch: off, the shell leaves the hub.
	// A first join or a confirmed replacement enrolls before connecting.
	mux.HandleFunc("PUT /shell/remote", devices(func(w http.ResponseWriter, r *http.Request) {
		on, reconnect, ok := readSwitch(w, r)
		if !ok {
			return
		}
		rm := s.remote
		rm.switching.Lock()
		defer rm.switching.Unlock()
		rm.mu.Lock()
		joinedNow := rm.joined
		pending := rm.reconnect
		rm.mu.Unlock()
		if on && reconnect != pending || !on && reconnect != "" {
			writeJSON(w, 409, map[string]any{"error": "hub settings changed, confirm the connection again"})
			return
		}
		if !joinedNow {
			if !on {
				w.WriteHeader(204)
				return
			}
			if err := rm.enroll(r.Context(), s.enroll); err != nil {
				status := 502
				if errors.Is(err, errNoEnroll) {
					status = 409
				}
				writeJSON(w, status, map[string]any{"error": "could not join the hub"})
				return
			}
		}
		rm.mu.Lock()
		before := rm.off
		rm.off = !on
		if before != rm.off {
			rm.code = pairCode{} // the routes shown at pairing changed
		}
		err := rm.saveLocked()
		if err != nil {
			if on {
				rm.off = before
			} else {
				rm.revokedLocked()
			}
		}
		rm.mu.Unlock()
		if err == nil && on {
			if err = rm.connect(rm.ctx); err != nil && rm.ctx.Err() == nil { //nolint:contextcheck // the hub's connection lasts as the shell does, not as this request
				// Not at the hub: the switch says so, to be tried again.
				rm.mu.Lock()
				rm.off = true
				if rm.saveLocked() != nil {
					rm.revokedLocked()
				}
				rm.mu.Unlock()
			}
		}
		if !on {
			rm.disconnect()
		}
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		w.WriteHeader(204)
	}))
	// The direct switch: on, the devices' home listens on its port, and each
	// app opened before on its own; off, none.
	mux.HandleFunc("PUT /shell/remote/direct", devices(func(w http.ResponseWriter, r *http.Request) {
		on, _, ok := readSwitch(w, r)
		if !ok {
			return
		}
		rm := s.remote
		rm.switching.Lock()
		defer rm.switching.Unlock()
		if err := rm.setDirect(on); err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		w.WriteHeader(204)
	}))
	// A one-time code for a device that reaches every app or the ones chosen,
	// and a link with it (and its QR) to the devices' home for each way a
	// device reaches this computer now: directly at each of its addresses, and
	// through the relay.
	mux.HandleFunc("POST /shell/remote/code", devices(func(w http.ResponseWriter, r *http.Request) {
		sc, ok := s.readScope(w, r)
		if !ok {
			return
		}
		rm := s.remote
		port := rm.frontFor(deviceHome)
		var relay string
		rm.mu.Lock()
		wifi, conf, own := rm.wifi, rm.conf, rm.own
		direct := rm.direct && port != 0 && rm.ports[deviceHome] == port
		if rm.joined && !rm.off && (!conf.Own || own != nil) {
			rm.nameLocked(deviceHome)
			if n := rm.names[deviceHome]; n != "" {
				relay = "https://" + n
			}
		}
		err := rm.saveLocked()
		rm.mu.Unlock()
		if err != nil {
			writeJSON(w, 500, map[string]any{"error": err.Error()})
			return
		}
		var bases []string
		if direct && (sc.GuestView == "" || wifi != nil) {
			bases = rm.directLinks(port, wifi)
			if len(bases) == 0 && wifi != nil && relay == "" {
				writeJSON(w, 409, map[string]any{"error": "The network changed. Turn direct access off and on to use its new addresses."})
				return
			}
		}
		direct = len(bases) != 0
		if relay != "" {
			bases = append([]string{relay}, bases...)
		}
		if len(bases) == 0 {
			writeJSON(w, 409, map[string]any{"error": "devices reach this computer no way now: turn directly or the relay on"})
			return
		}
		sc.Revision = 0
		pc := rm.newCode(sc)
		if pc.code == "" {
			writeJSON(w, http.StatusConflict, map[string]any{"error": "the apps have changed"})
			return
		}
		type link struct {
			Way  string `json:"way"` // direct or relay
			Link string `json:"link"`
			QR   string `json:"qr"`
		}
		links := []link{}
		rm.mu.Lock()
		var wrappedLink string
		if conf.Wrap != "" && relay != "" && rm.wrapped.key != nil && rm.conn != "" && pc.wrapped != "" {
			wrappedLink = relay + rm.wrapped.fragment(rm.conn, url.Values{"c": {pc.wrapped}})
		}
		changed := conf.Wrap != "" && relay != "" && wrappedLink == "" || rm.code.code != pc.code || rm.wifi != wifi ||
			direct && !rm.direct || relay != "" && (rm.off || rm.own != own)
		if changed && rm.code.code == pc.code {
			rm.code = pairCode{}
			rm.changedLocked()
		}
		rm.mu.Unlock()
		if changed {
			writeJSON(w, 409, map[string]any{"error": "Device access changed. Make a new code."})
			return
		}
		root := ""
		for _, base := range bases {
			l := link{Way: "direct", Link: base + pairPath + "?code=" + pc.code}
			if base == relay {
				l.Way = "relay"
				if conf.Wrap != "" {
					l.Link = wrappedLink
				}
				// Sealed: the device trusts this shell's own root first. The
				// gateway's page has the root and the link in its fragment.
				if conf.Own && conf.Pair != "" && own != nil {
					root = own.Fingerprint()
					l.Link = "https://" + conf.Pair + "/#r=" + base64.RawURLEncoding.EncodeToString(own.DER()) +
						"&n=" + url.QueryEscape(l.Link)
				}
			}
			img, err := qrImage(l.Link)
			if err != nil {
				writeJSON(w, 500, map[string]any{"error": err.Error()})
				return
			}
			l.QR = img
			links = append(links, l)
		}
		out := map[string]any{"code": pc.code, "until": pc.until, "links": links, "scope": pc.scope}
		if direct && wifi != nil {
			out["directRoot"] = wifi.Fingerprint()
			out["directCert"] = base64.StdEncoding.EncodeToString(wifi.DER())
		}
		if root != "" {
			out["root"] = root // the person compares it with the one the device shows
		}
		writeJSON(w, 200, out)
	}))
	// What a device reaches, changed: its connections close, to open again where
	// it still may.
	mux.HandleFunc("PUT /shell/remote/devices/{d}", devices(func(w http.ResponseWriter, r *http.Request) {
		sc, ok := s.readScope(w, r)
		if !ok {
			return
		}
		s.remote.change(w, r.PathValue("d"), sc.Revision, func(rm *remote, d *Device) error {
			if d.GuestView != "" {
				return errors.New("pair a new device to change guest access")
			}
			d.All, d.Apps, d.Edit = sc.All, sc.Apps, sc.Edit
			for app := range d.Keys {
				if app != deviceHome && !d.reaches(app) {
					delete(d.Keys, app)
				}
			}
			rm.closeLocked(func(o *Device) bool { return o.ID == d.ID })
			return nil
		})
	}))
	// Approved with the code the device shows: the person has it in front of them.
	mux.HandleFunc("POST /shell/remote/devices/{d}/approve", devices(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Code     string `json:"code"`
			Revision uint64 `json:"revision"`
		}
		if !readObject(w, r, 1<<10, &body) {
			return
		}
		rm, id := s.remote, r.PathValue("d")
		if !sameCode(body.Code, rm.confirmCode(id)) {
			writeJSON(w, 403, map[string]any{"error": "that isn't the code the device shows"})
			return
		}
		rm.change(w, id, body.Revision, func(rm *remote, d *Device) error {
			if d.GuestView != "" {
				if _, err := rm.s.webViewByID(d.GuestView); err != nil {
					return errors.New("the WebView is unavailable")
				}
			}
			d.Approved = true
			return nil
		})
	}))
	mux.HandleFunc("DELETE /shell/remote/devices/{d}", devices(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Revision uint64 `json:"revision"`
		}
		if !readObject(w, r, 1<<10, &body) {
			return
		}
		s.remote.change(w, r.PathValue("d"), body.Revision, func(rm *remote, d *Device) error {
			rm.closeLocked(func(o *Device) bool { return o.ID == d.ID })
			delete(rm.devices, d.ID)
			rm.cleanup = append(rm.cleanup, d.ID)
			return nil
		})
	}))
	s.assistantRoutes(mux, joined)
	s.connectRoutes(mux, joined)
}

func (rm *remote) change(w http.ResponseWriter, id string, revision uint64, f func(*remote, *Device) error) {
	lockedReply(w, &rm.mu, func() (int, any) {
		d := rm.devices[id]
		if d == nil || gone(d) {
			return 404, errors.New("no such device")
		}
		if revision == 0 || d.Revision != revision {
			return http.StatusConflict, errors.New("the device's permissions have changed")
		}
		before := *d
		if err := f(rm, d); err != nil {
			return http.StatusConflict, err
		}
		d.Revision++
		if err := rm.saveLocked(); err != nil {
			if rm.devices[id] != nil {
				d.Approved = d.Approved && before.Approved
				d.Edit = d.Edit && before.Edit
				if !before.All {
					if d.All {
						d.Apps = before.Apps
					} else {
						d.Apps = slices.DeleteFunc(slices.Clone(d.Apps), func(app string) bool { return !before.reaches(app) })
					}
					d.All = false
				}
			}
			rm.revokedLocked()
			return 500, err
		}
		return 204, nil
	})
}

// ------------------------------------------------- the device's pages ---

type deviceWords struct {
	scan, waiting, pair, pairPlain, label, needName, codeLabel, pairButton, badCode, cantOpen string
	noSession, retry                                                                          string
}

// fill puts this computer's and the device's names in words, as text.
func (rm *remote) fill(words string, device ...string) string {
	r := []string{"{shell}", html.EscapeString(rm.s.namer.Name())}
	if len(device) > 0 {
		r = append(r, "{device}", html.EscapeString(device[0]))
	}
	return strings.NewReplacer(r...).Replace(words)
}

// pageWords are the device's pages' words, in its browser's language:
// {shell} and {device} are filled in (fill).
func pageWords(r *http.Request) deviceWords {
	al := strings.ToLower(r.Header.Get("Accept-Language"))
	if strings.HasPrefix(al, "nn") {
		return deviceWords{
			scan:       "Skann koden i WebApps for å kople til denne eininga.",
			waiting:    "Dette er <strong>{device}</strong>. På <strong>{shell}</strong>: skriv inn denne koden for å godkjenne ho. Kjem ikkje koden fram der, så godkjenn ikkje.",
			pair:       "Kople denne eininga til <strong>{shell}</strong>, med eingongskoden derifrå.",
			pairPlain:  "Kople denne eininga til, med eingongskoden frå WebApps.",
			label:      "Kva kallar du eininga? Det er namnet ho står med i WebApps.",
			needName:   "Gi eininga eit namn først: det er slik du kjenner ho att i WebApps.",
			codeLabel:  "Eingongskode",
			pairButton: "Kople til",
			badCode:    "Koden verkar ikkje: han er brukt, gått ut eller feil. Lag ein ny i WebApps.",
			cantOpen:   "Appen kan ikkje opnast no. Prøv att om litt.",
			noSession:  "Appen fekk ikkje starta ei økt. Sjekk at nettlesaren tillèt informasjonskapslar for WebApps.",
			retry:      "Prøv igjen",
		}
	}
	if strings.HasPrefix(al, "nb") || strings.HasPrefix(al, "no") {
		return deviceWords{
			scan:       "Skann koden i WebApps for å koble til denne enheten.",
			waiting:    "Dette er <strong>{device}</strong>. På <strong>{shell}</strong>: skriv inn denne koden for å godkjenne den. Kommer ikke koden fram der, så ikke godkjenn.",
			pair:       "Koble denne enheten til <strong>{shell}</strong>, med engangskoden derfra.",
			pairPlain:  "Koble til denne enheten, med engangskoden fra WebApps.",
			label:      "Hva kaller du enheten? Det er navnet den står med i WebApps.",
			needName:   "Gi enheten et navn først: det er slik du kjenner den igjen i WebApps.",
			codeLabel:  "Engangskode",
			pairButton: "Koble til",
			badCode:    "Koden virker ikke: den er brukt, utløpt eller feil. Lag en ny i WebApps.",
			cantOpen:   "Appen kan ikke åpnes nå. Prøv igjen om litt.",
			noSession:  "Appen fikk ikke startet en økt. Sjekk at nettleseren tillater informasjonskapsler for WebApps.",
			retry:      "Prøv igjen",
		}
	}
	return deviceWords{
		scan:       "Scan the code in WebApps to connect this device.",
		waiting:    "This is <strong>{device}</strong>. On <strong>{shell}</strong>, enter this code to approve it. If it doesn't ask for one there, don't approve it.",
		pair:       "Connect this device to <strong>{shell}</strong>, with the one-time code from there.",
		pairPlain:  "Connect this device, with the one-time code from WebApps.",
		label:      "What do you call this device? It's the name WebApps lists it by.",
		needName:   "Give this device a name first: it's how you'll know it in WebApps.",
		codeLabel:  "One-time code",
		pairButton: "Connect",
		badCode:    "That code doesn't work: it's used, expired or wrong. Make a new one in WebApps.",
		cantOpen:   "That app can't be opened now. Try again in a moment.",
		noSession:  "The app couldn’t start a session. Check that the browser allows cookies for WebApps.",
		retry:      "Retry",
	}
}

// devicePage is one of the device's own pages: fixed words, and more, the
// shell's own markup; wait: the page asks again the moment the person
// decides (waitPath), its one script.
func devicePage(w http.ResponseWriter, status int, text, more string, wait bool) {
	// Keep the ancestor restriction set by deviceHeaders or the app launch.
	csp, head := "default-src 'none'; style-src 'unsafe-inline'; form-action 'self'; "+w.Header().Get("Content-Security-Policy"), ""
	if wait {
		nonce := randID()
		csp += "; script-src 'nonce-" + nonce + "'; connect-src 'self'"
		head = `<script nonce="` + nonce + `">new EventSource("` + waitPath + `").onmessage = () => location.reload();</script>`
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Security-Policy", csp)
	w.WriteHeader(status)
	// The fragments come from this file. fill and pairForm escape all supplied text.
	// nosemgrep: go.lang.security.audit.xss.no-fprintf-to-responsewriter.no-fprintf-to-responsewriter
	_, _ = fmt.Fprintf(w, `<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta name="color-scheme" content="light dark">%s<title>WebApps</title>
<style>
:root{color-scheme:light dark;--fg:#1d1f24;--muted:#5d6270;--bg:#eef0f4;--card:#fff;--line:#d7dbe3;--accent:#3557d6}
@media (prefers-color-scheme:dark){:root{--fg:#e9ebf0;--muted:#9aa0ad;--bg:#111317;--card:#1b1e25;--line:#2c313b;--accent:#8ea6ff}}
*{box-sizing:border-box}
body{font:17px/1.5 system-ui,sans-serif;margin:0;padding:12vh 1.25rem 3rem;background:var(--bg);color:var(--fg)}
main{max-width:30rem;margin:0 auto}
p{margin:0 0 1.25rem}
.muted{color:var(--muted)}
input,button{font:inherit;padding:.6rem .8rem;border-radius:10px;border:1px solid var(--line);background:var(--card);color:var(--fg)}
button{background:var(--accent);border-color:var(--accent);color:#fff;font-weight:600;padding:.6rem 1.2rem}
form{display:flex;flex-direction:column;gap:1rem;align-items:stretch}
label{display:flex;flex-direction:column;gap:.35rem;font-weight:600;font-size:.95rem}
label input{font-weight:400}
.code{letter-spacing:.2em;text-transform:uppercase;font-family:ui-monospace,monospace}
.confirm{font:600 2.4rem/1.2 ui-monospace,monospace;letter-spacing:.12em;text-align:center;padding:1rem;border-radius:14px;background:var(--card);border:1px solid var(--line)}
</style></head>
<body><main><p>%s</p>%s</main></body></html>`, head, text, more)
}
