package shell

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/matapao/indre/transport"
)

const enrollSubject = "webapps.enroll"

func (h *operatorHub) enrollment(t *testing.T, client *tls.Certificate) *EnrollConf {
	t.Helper()
	ca, err := os.ReadFile(h.caFile)
	checkHubOperation(t, err)
	ec := &EnrollConf{Hub: h.url, CA: string(ca), Zone: "d.product.example", Control: true, Creds: h.public["enroll-public"]}
	if client != nil {
		cfg := channelConfig(client)
		ec.Zone, ec.ConnZone, ec.Wrap, ec.GatewayPin = "", cfg.ConnZone, cfg.Wrap, cfg.GatewayPin
		ec.HostSigner, err = h.channel.key.PublicKey()
		checkHubOperation(t, err)
		ec.Creds = h.public["channel-enroll-public"]
	}
	checkHubOperation(t, ec.check())
	return ec
}

func (h *operatorHub) startEnrollment(t *testing.T, wrapped bool) {
	t.Helper()
	service, signer := "enroll-service", &EnrollmentSigner{key: h.account}
	if wrapped {
		service, signer = "channel-enroll-service", h.channel
	}
	nc := h.connect(t, service)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- signer.Serve(ctx, nc) }()
	t.Cleanup(func() { cancel(); checkHubOperation(t, <-done) })
}

func enrollShell(t *testing.T, rm *remote, ec *EnrollConf) RemoteConf {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for { // Until the subscription reaches the broker there are no responders.
		err := rm.enroll(ctx, ec)
		if !errors.Is(err, nats.ErrNoResponders) {
			checkHubOperation(t, err)
			return rm.conf
		}
	}
}

func TestEnrollmentCoexistence(t *testing.T) {
	h := testOperatorHub(t, true)
	legacy := h.enrollment(t, nil)
	channel := h.enrollment(t, channelCertificate(t, x509.ExtKeyUsageClientAuth))
	wide, narrow := HostSignerScope(channel.HostSigner), ChannelSignerScope(channel.HostSigner)
	wide.Role, narrow.Role = narrow.Role, wide.Role
	if matchesHostScope(wide, channel.HostSigner) || matchesHostScope(narrow, channel.HostSigner) {
		t.Fatal("a role label overrode the account template")
	}
	// An already-canceled context makes an erroneous subscription return
	// immediately. Credential mismatch must be refused before subscribing.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	wrong := *h.channel
	_, wrong.account = hubKey(t, nkeys.CreateAccount)
	if h.channel.Serve(ctx, h.connect(t, "enroll-service")) == nil ||
		h.channel.Serve(ctx, h.connect(t, "tap")) == nil ||
		wrong.Serve(ctx, h.connect(t, "channel-enroll-service")) == nil ||
		ServeEnroll(ctx, h.connect(t, "channel-enroll-service"), h.account, "") == nil {
		t.Fatal("accepted service credentials for the wrong signing policy")
	}
	h.startEnrollment(t, false)
	h.startEnrollment(t, true)
	for _, ec := range []*EnrollConf{legacy, channel} {
		other := legacy
		if ec == legacy {
			other = channel
		}
		mixed := *ec
		mixed.Creds = other.Creds
		b, err := json.Marshal(mixed)
		checkHubOperation(t, err)
		if _, err := InstallerEnrollment(b); err == nil {
			t.Fatal("installer combined the wrong public credential and enrollment route")
		}
		rm := newShell(t).s.remote
		if err := rm.enroll(t.Context(), &mixed); err == nil || rm.joined {
			t.Fatal("swapped public credential accepted at runtime")
		}
		conf := enrollShell(t, rm, ec)
		b, err = os.ReadFile(conf.hubFile(rm.dir, "host.creds"))
		checkHubOperation(t, err)
		tok, err := jwt.ParseDecoratedJWT(b)
		checkHubOperation(t, err)
		uc, err := jwt.DecodeUserClaims(tok)
		checkHubOperation(t, err)
		if ec == channel {
			if !scopedHost(uc, conf.Host, channel.HostSigner) {
				t.Fatal("channel installer did not receive the scoped host")
			}
		} else if uc.HasEmptyPermissions() || !uc.Sub.Allow.Contains("tunnel."+conf.Host+".open") {
			t.Fatal("legacy installer lost its data route")
		}
	}
}

func TestReplacementEligibility(t *testing.T) {
	ec := &EnrollConf{Hub: "tls://127.0.0.1:2", Control: true, ConnZone: controlZone,
		Wrap: "p.product.example", GatewayPin: "new-pin", HostSigner: "new-signer"}
	previous := ec.remoteConf()
	previous.HostSigner = "old-signer"
	if !ec.replaces(previous) || !ec.replaces(RemoteConf{Hub: ec.Hub}) ||
		!ec.replaces(RemoteConf{Hub: "tls://127.0.0.1:1", Control: true, ConnZone: ec.ConnZone}) {
		t.Fatal("updated enrollment did not offer reconnection")
	}
	for _, c := range []RemoteConf{
		ec.remoteConf(),
		{Hub: "tls://127.0.0.1:1", Control: true, ConnZone: "other.example"},
		{Hub: ec.Hub, Home: homeName},
		{Hub: ec.Hub, Public: map[string]string{pubName: "demo"}},
	} {
		if ec.replaces(c) {
			t.Fatal("interrupted an unchanged, custom or public profile")
		}
	}
	ec.Wrap = ""
	if ec.replaces(previous) {
		t.Fatal("offered a downgrade")
	}
}

func TestConfirmHubReplacement(t *testing.T) {
	h := testOperatorHub(t, true)
	h.startEnrollment(t, true)
	ec := h.enrollment(t, channelCertificate(t, x509.ExtKeyUsageClientAuth))
	enrollShell(t, newShell(t).s.remote, ec) // wait for the service subscription
	e := newShell(t)
	_, file := manualHost(t, false)
	old, err := RemoteJoin(e.data, RemoteConf{Hub: "tls://127.0.0.1:1", Control: true, ConnZone: ec.ConnZone, Zone: zone}, file, "")
	checkHubOperation(t, err)
	rm, err := openRemote(e.s)
	checkHubOperation(t, err)
	e.s.remote = rm
	localDirect(t, rm)
	rm.direct = true
	rm.nameLocked(deviceHome)
	checkHubOperation(t, rm.ensureConnectorLocked())
	rm.clients["chat"] = &oauthClient{ID: "chat", Redirects: []string{"https://client.example/callback"}}
	rm.assistants["linked"] = &Assistant{ID: "linked", Approved: true, ClientID: "chat"}
	for _, id := range []string{"", "direct", "phone"} {
		if id != "" {
			rm.devices[id] = &Device{ID: id, Added: time.Now(), All: true, Direct: id == "direct", Approved: true}
		}
		checkHubOperation(t, e.s.keepView(&savedView{ID: id + "view", Device: id, Name: "Layout", View: "app=demo"}))
	}
	checkHubOperation(t, rm.saveLocked())

	b, err := json.Marshal(ec)
	checkHubOperation(t, err)
	checkHubOperation(t, e.s.loadEnrollment("", b))
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(func() { stop(); <-rm.done })
	checkHubOperation(t, rm.start(ctx, e.h))
	port := rm.frontFor(deviceHome)
	state, _ := e.s.remoteView()
	id, _ := state["reconnect"].(string)
	if id == "" || state["canJoin"] != true || state["on"] != false || rm.nc != nil || port == 0 {
		t.Fatal("the old relay should stay dormant until reconnection")
	}
	const route = "/shell/remote"
	body := `{"on":true,"reconnect":"` + id + `"}`
	if res, _ := e.do("PUT", route, body, e.as("demo", nil)); res.StatusCode != 404 {
		t.Fatalf("app could confirm replacement: %d", res.StatusCode)
	}
	for _, stale := range []string{`{"on":true}`, `{"on":true,"reconnect":"old"}`} {
		if res, _ := e.do("PUT", route, stale, nil); res.StatusCode != 409 {
			t.Fatal("old switch request could replace the hub")
		}
	}
	for _, name := range []string{"state.json", "alternate-host.creds"} {
		blocked := filepath.Join(rm.dir, name)
		if name == "state.json" {
			checkHubOperation(t, os.Rename(blocked, blocked+".saved"))
		}
		checkHubOperation(t, os.Mkdir(blocked, 0o700))
		if res, _ := e.do("PUT", route, body, nil); res.StatusCode != 502 {
			t.Fatal("accepted an incomplete enrollment")
		}
		checkHubOperation(t, os.Remove(blocked))
		if name == "state.json" {
			checkHubOperation(t, os.Rename(blocked+".saved", blocked))
		}
	}
	saved, err := openRemote(e.s)
	checkHubOperation(t, err)
	if saved.conf.Host != old.Host || len(saved.devices) != 2 || len(saved.assistants) != 1 || len(saved.clients) != 1 {
		t.Fatal("failure lost the original credentials or grants")
	}

	var requests sync.WaitGroup
	codes := make([]int, 2)
	for i := range codes {
		requests.Go(func() {
			res, _ := e.do("PUT", route, body, nil)
			codes[i] = res.StatusCode
		})
	}
	requests.Wait()
	slices.Sort(codes)
	if !slices.Equal(codes, []int{204, 409}) {
		t.Fatalf("one confirmation must replace the hub once: %v", codes)
	}
	state, _ = e.s.remoteView()
	if state["connected"] != true || state["wrappedRelay"] != true || state["reconnect"] != nil ||
		state["direct"] != true || rm.frontFor(deviceHome) != port {
		t.Fatal("did not activate the replacement")
	}
	saved, err = openRemote(e.s)
	checkHubOperation(t, err)
	for _, r := range []*remote{rm, saved} {
		r.mu.Lock()
		ok := r.conf.Host != old.Host && r.conf.HostSigner == ec.HostSigner && !ec.replaces(r.conf) &&
			len(r.names)+len(r.clients)+len(r.assistants) == 0 && len(r.devices) == 1 &&
			r.devices["direct"] != nil && r.devices["direct"].Approved
		r.mu.Unlock()
		if !ok {
			t.Fatal("replacement kept old hub access or lost a direct pairing")
		}
	}
	views, err := e.s.viewsLocked()
	checkHubOperation(t, err)
	if len(views) != 2 || views[0].Device != "" || views[1].Device != "direct" {
		t.Fatal("replacement must remove only the old hub device's layouts")
	}
}

// A shell never at a hub joins one as its hub switch is turned on: a name of
// its own, which may take the streams to it alone, its key's seed kept here.
func TestEnroll(t *testing.T) {
	ns, err := server.NewServer(&server.Options{Host: "127.0.0.1", Port: -1, NoLog: true, NoSigs: true})
	if err != nil {
		t.Fatal(err)
	}
	go ns.Start()
	if !ns.ReadyForConnections(5 * time.Second) {
		t.Fatal("nats server not ready")
	}
	t.Cleanup(ns.Shutdown)

	// The hub's enrollment service, signing with the account's key.
	account, _ := nkeys.CreateAccount()
	svc, err := nats.Connect(ns.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(svc.Close)
	ctx, stop := context.WithCancel(context.Background())
	t.Cleanup(stop)
	go func() { _ = ServeEnroll(ctx, svc, account, "") }()
	_ = svc.Flush()

	e := newShell(t)
	// Nowhere to enroll: the switch says so, and nothing changes.
	if res, b := e.do("PUT", "/shell/remote", `{"on":true}`, nil); res.StatusCode != 409 {
		t.Fatalf("no hub to join: %d %s", res.StatusCode, b)
	}
	if v, _ := e.s.remoteView(); v["joined"] != false || v["canJoin"] != false {
		t.Fatalf("view: %v", v)
	}

	// Public credentials that may ask to enroll (the test server checks none, as the hub does).
	ukp, _ := nkeys.CreateUser()
	upub, _ := ukp.PublicKey()
	tok, _ := jwt.NewUserClaims(upub).Encode(account)
	seed, _ := ukp.Seed()
	public, _ := jwt.FormatUserConfig(tok, seed)
	enrollFile := filepath.Join(e.data, "enroll.json")
	raw, err := json.Marshal(EnrollConf{Hub: ns.ClientURL(), Zone: "W.Example", Creds: string(public)})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(enrollFile, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	e.s.enroll, err = ReadEnroll(enrollFile)
	if err != nil || e.s.enroll.Zone != "w.example" {
		t.Fatal("mixed-case enrollment zone", err)
	}
	e.s.enroll.Own = true
	if v, _ := e.s.remoteView(); v["canJoin"] != true || v["sealedRelay"] != true || v["on"] != false {
		t.Fatal("the first switch must describe the configured encrypted relay while off")
	}
	e.s.enroll.Own = false
	if v, _ := e.s.remoteView(); v["canJoin"] != true || v["sealedRelay"] != false {
		t.Fatalf("view: %v", v)
	}

	// Off with nothing set up: nothing happens.
	if res, _ := e.do("PUT", "/shell/remote", `{"on":false}`, nil); res.StatusCode != 204 || e.s.remote.joined {
		t.Fatalf("off: %d", res.StatusCode)
	}
	if res, b := e.do("PUT", "/shell/remote", `{"on":true}`, nil); res.StatusCode != 204 {
		t.Fatalf("on: %d %s", res.StatusCode, b)
	}
	rm := e.s.remote
	rm.mu.Lock()
	conf, joined, off := rm.conf, rm.joined, rm.off
	rm.mu.Unlock()
	if !joined || off || conf.Hub != ns.ClientURL() || conf.Zone != "w.example" || !transport.ValidHost(conf.Host) {
		t.Fatalf("joined %v off %v conf %+v", joined, off, conf)
	}

	// Its credentials: its own key, its name, the streams to it alone, on the
	// data channel and the control channel.
	creds, err := os.ReadFile(filepath.Join(remoteDir(e.data), "host.creds"))
	if err != nil {
		t.Fatal(err)
	}
	htok, _ := jwt.ParseDecoratedJWT(creds)
	uc, err := jwt.DecodeUserClaims(htok)
	if err != nil {
		t.Fatal(err)
	}
	apub, _ := account.PublicKey()
	h := conf.Host
	if uc.Name != h || uc.Issuer != apub || uc.Subject == upub ||
		!uc.Sub.Allow.Contains("tunnel."+h+".open") || !uc.Sub.Allow.Contains("tunnel."+h+".*.up") ||
		!uc.Pub.Allow.Contains("tunnel."+h+".*.down") || len(uc.Pub.Allow) != 2 || len(uc.Sub.Allow) != 4 ||
		controlAllowed(filepath.Join(remoteDir(e.data), "host.creds"), h) != nil {
		t.Fatalf("claims: %+v", uc)
	}
	kp, err := jwt.ParseDecoratedNKey(creds)
	if err != nil {
		t.Fatal(err)
	}
	if pub, _ := kp.PublicKey(); pub != uc.Subject {
		t.Fatal("its seed isn't its key's")
	}
	b, _ := os.ReadFile(filepath.Join(remoteDir(e.data), "remote.json"))
	var kept RemoteConf
	if json.Unmarshal(b, &kept) != nil || kept.Host != h {
		t.Fatalf("remote.json: %s", b)
	}

	// Both toggles keep this computer's identity. Turning it on again does not enroll a second time.
	for _, state := range []string{"false", "true"} {
		if res, _ := e.do("PUT", "/shell/remote", `{"on":`+state+`}`, nil); res.StatusCode != 204 {
			t.Fatalf("set relay %s: %d", state, res.StatusCode)
		}
		if view, _ := e.s.remoteView(); view["on"] != (state == "true") || view["host"] != h || view["canJoin"] != false {
			t.Fatal("toggle changed enrollment or failed to change access")
		}
	}

	// The service refuses what isn't a user's key.
	msg, err := svc.Request(enrollSubject, []byte(`{"key":"nope"}`), 5*time.Second)
	if err != nil || string(msg.Data) != `{"error":"send a user's public key"}` {
		t.Fatalf("refused: %v %s", err, msg.Data)
	}
}

func TestJoinKeepsWorkingCredentials(t *testing.T) {
	data := t.TempDir()
	account, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	makeCredentials := func(host string) ([]byte, string, []byte) {
		t.Helper()
		k, err := nkeys.CreateUser()
		if err != nil {
			t.Fatal(err)
		}
		pub, _ := k.PublicKey()
		j, err := hostClaims(pub, host).Encode(account)
		if err != nil {
			t.Fatal(err)
		}
		seed, _ := k.Seed()
		creds, err := jwt.FormatUserConfig(j, seed)
		if err != nil {
			t.Fatal(err)
		}
		return creds, j, seed
	}
	old, _, oldSeed := makeCredentials("firsthost")
	next, token, nextSeed := makeCredentials("secondhost")
	conf := RemoteConf{Hub: "nats://127.0.0.1:1", Zone: "Test.Example"}
	initial, err := joinWith(data, conf, old, nil)
	if initial.Zone != "test.example" {
		t.Error("zone not normalized")
	}
	if err != nil {
		t.Fatal(err)
	}
	// A profile joined by an older version may still have mixed-case names.
	config := filepath.Join(remoteDir(data), "remote.json")
	legacy := initial
	legacy.Zone = conf.Zone
	raw, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(config, raw); err != nil {
		t.Fatal(err)
	}
	check := func(want RemoteConf, creds []byte) {
		t.Helper()
		rm, err := openRemote(&shell{data: data})
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(rm.conf.hubFile(rm.dir, "host.creds"))
		if err != nil || !rm.joined || rm.conf.Host != want.Host || rm.conf.Zone != want.Zone || !bytes.Equal(b, creds) || rm.conf.Pinned != want.Pinned {
			t.Fatal("loaded an incomplete enrollment")
		}
	}
	for _, bad := range [][]byte{[]byte(token), bytes.Replace(next, nextSeed, oldSeed, 1)} {
		if _, err := joinWith(data, conf, bad, nil); err == nil {
			t.Fatal("accepted absent or mismatched private key")
		}
		check(initial, old)
	}
	blocked := filepath.Join(remoteDir(data), "alternate-"+hubCA)
	if err := os.Mkdir(blocked, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := joinWith(data, conf, next, nil); err == nil {
		t.Fatal("ignored an invalid CA destination")
	}
	check(initial, old)
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	// An interruption after staging the next pair cannot activate it.
	if err := writeAtomic(filepath.Join(remoteDir(data), "alternate-host.creds"), next); err != nil {
		t.Fatal(err)
	}
	check(initial, old)
	rejoined, err := joinWith(data, conf, next, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(rejoined, next)
	if rejoined.Host != "secondhost" || !rejoined.Alternate {
		t.Fatal("new version did not become active")
	}
	rejoined, err = joinWith(data, conf, old, nil)
	if err != nil {
		t.Fatal(err)
	}
	check(rejoined, old)
}
