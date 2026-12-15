package shell

import (
	"context"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/matapao/indre/transport"
	"github.com/matapao/webapps-shell/internal/rooms"
)

// Every request here goes to the same listener. Old fixed names pass through,
// old random names end at the edge, new device names pass through and new
// public names end at the edge. Both profiles deliberately share app IDs.
func TestMixedRelayMigration(t *testing.T) {
	const legacyHost, privateHost = "h1testhost", "h2testhost"
	const otherPublic = "second." + zone
	h := newOperatorHub(t)
	legacy := newRemoteOn(t, h, legacyHost, RemoteConf{})
	private := newRemoteOn(t, h, privateHost, RemoteConf{Own: true, Control: true, Public: map[string]string{otherPublic: "other"}})
	common := legacy.dataEdge(transport.GatewayConf{
		Zone: "d." + zone, ConnZone: zone, Pair: "pair." + zone,
		Routes: map[string]string{pubName: legacyHost},
		Edge:   map[string]string{otherPublic: privateHost},
	})
	tr, ok := common.Transport.(*http.Transport)
	if !ok {
		t.Fatal("no gateway transport")
	}
	for _, r := range []*remoteEnv{legacy, private} {
		r.device.Transport = tr.Clone()
		t.Cleanup(r.device.CloseIdleConnections)
	}
	code, _ := legacy.code()
	if legacy.pair(code) != 303 {
		t.Fatal("legacy pairing")
	}
	id := legacy.approve()
	if legacy.open("demo") != remoteName {
		t.Fatal("legacy device could not open app")
	}
	private.pairSealed(t, map[string]string{})
	for _, r := range []*remoteEnv{legacy, private} {
		if apps := r.seatApps(); len(apps) != 1 || apps[0] != "demo" {
			t.Fatal("unexpected device scope")
		}
	}
	// A room and public app for each host. A capability on one host is no
	// authority on the other even when the app and path are identical.
	open := func(r *remoteEnv, name string) heard {
		st, _, _ := r.at(name, "GET", "/apps/other/", "", nil)
		if st != 200 {
			t.Fatalf("public page: %d", st)
		}
		c := *r.device
		c.Timeout = 0
		ws, st := roomsAt(t, &c, "wss://"+name+roomsPath, "https://"+name)
		if st != 101 {
			t.Fatalf("public socket: %d", st)
		}
		o := say(t, ws, rooms.TypeOpen, map[string]bool{"code": true}, rooms.TypeOpened)
		say(t, ws, rooms.TypeJoin, map[string]string{"room": o.Room, "owner": o.Owner}, rooms.TypeWelcome)
		return o
	}
	left, right := open(legacy, pubName), open(private, otherPublic)
	if left.Room == right.Room {
		t.Fatal("room ids collided")
	}
	c := *private.device
	c.Timeout = 0
	ws, _ := roomsAt(t, &c, "wss://"+otherPublic+roomsPath, "https://"+otherPublic)
	say(t, ws, rooms.TypeJoin, map[string]string{"room": left.Room, "owner": left.Owner}, rooms.TypeError)
	_, address := legacy.addAssistant("Legacy")
	cs := legacy.chat(address)
	if _, bad := call(t, cs, "app_api", nil); bad {
		t.Fatal("legacy connector stopped")
	}
	private.privateChat(t, h, map[string]string{})
	if _, bad := call(t, cs, "app_api", nil); bad {
		t.Fatal("legacy connector lost after control sign-in")
	}
	_ = cs.Close()

	// Rejoin the legacy profile through the same entry point as remote join.
	before := legacy.s.remote
	before.mu.Lock()
	before.devices["direct"] = &Device{ID: "direct", Revision: 1, Label: "Direct", Direct: true, Added: time.Now(), Approved: true, All: true}
	err := before.saveLocked()
	before.mu.Unlock()
	checkHubOperation(t, err)
	before.switching.Lock()
	before.disconnect()
	before.switching.Unlock()
	_, err = RemoteJoin(legacy.data, RemoteConf{Hub: h.url, Zone: "d." + zone, Pair: "pair." + zone, Own: true, Control: true, ConnZone: controlZone}, h.hostCreds(t, legacyHost), h.caFile)
	checkHubOperation(t, err)
	after, err := openRemote(legacy.s)
	checkHubOperation(t, err)
	if after.devices[id] != nil || len(after.names) != 0 || after.conn != "" {
		t.Fatal("rejoin retained an old device, name or connector")
	}
	if d := after.devices["direct"]; d == nil || !d.Direct || !d.Approved {
		t.Fatal("a direct pairing was lost on relay rejoin")
	}
	after.nameLocked(deviceHome)
	legacy.s.remote = after
	legacy.homeHost = after.names[deviceHome]
	checkHubOperation(t, after.start(t.Context(), legacy.h))
	legacy.pairSealed(t, map[string]string{})
	if st, _, _ := legacy.at(deviceName, "GET", "/", "", nil); st != 404 {
		t.Fatalf("legacy name still active: %d", st)
	}
	if st, _, _ := private.home("GET", "/", "", nil); st != 200 {
		t.Fatalf("other device disrupted by migration: %d", st)
	}
}

// The relay must check its own transport policy. A data edge that wrongly
// ends a sealed name's TLS cannot vouch for the connection to that name.
func TestSealedDeviceRequiresTLS(t *testing.T) {
	h := newOperatorHub(t)
	const host = "h1testhost"
	r := newRemoteOn(t, h, host, RemoteConf{Own: true, Control: true})
	gw := h.connect(t, "gateway")
	c := &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return transport.DialName(ctx, gw, host, r.homeHost)
	}}}
	defer c.CloseIdleConnections()
	req, _ := http.NewRequestWithContext(t.Context(), "GET", "http://"+r.homeHost+"/", nil)
	res, err := c.Do(req)
	checkHubOperation(t, err)
	_ = res.Body.Close()
	if res.StatusCode != 404 {
		t.Fatalf("gateway-ended connection reached a sealed device name: %d", res.StatusCode)
	}
}

// Only assigned names may add a leaf to the shell's certificate cache.
func TestSealedDeviceRequiresAssignedName(t *testing.T) {
	r := newRemoteOn(t, newOperatorHub(t), "h1testhost", RemoteConf{Own: true})
	r.pairSealed(t, map[string]string{})
	rm := r.s.remote
	conf, _ := rm.confNow()
	unknown := transport.NewSealedName(conf.Host, conf.Zone)
	req, err := http.NewRequestWithContext(t.Context(), "GET", "https://"+unknown+"/", nil)
	checkHubOperation(t, err)
	if res, err := r.device.Do(req); err == nil {
		_ = res.Body.Close()
		t.Error("the handshake accepted an unassigned device name")
	}
	rm.own.mu.Lock()
	defer rm.own.mu.Unlock()
	if rm.own.leaves[unknown] != nil {
		t.Error("cached a certificate for an unassigned device name")
	}
}
