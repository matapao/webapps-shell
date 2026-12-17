package shell

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/matapao/indre/transport"
)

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
