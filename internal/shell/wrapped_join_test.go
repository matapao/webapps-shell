package shell

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

// Both users have the same host name. Only the scoped user inherits its
// permissions from a dedicated signer. The legacy user has both channels.
func manualHost(t *testing.T, scoped bool) (signer, path string) {
	t.Helper()
	key, pub := hubKey(t, nkeys.CreateAccount)
	_, account := hubKey(t, nkeys.CreateAccount)
	user, id := hubKey(t, nkeys.CreateUser)
	claims := hostClaims(id, "wrappedhost")
	claims.IssuerAccount = account
	if scoped {
		claims.SetScoped(true)
	}
	token, err := claims.Encode(key)
	checkHubOperation(t, err)
	seed, err := user.Seed()
	checkHubOperation(t, err)
	defer clear(seed)
	creds, err := jwt.FormatUserConfig(token, seed)
	checkHubOperation(t, err)
	defer clear(creds)
	path = filepath.Join(t.TempDir(), "host.creds")
	checkHubOperation(t, os.WriteFile(path, creds, 0o600))
	return pub, path
}

func TestWrappedJoinNeedsScopedHost(t *testing.T) {
	data := t.TempDir()
	dir := remoteDir(data)
	conf := channelConfig(channelCertificate(t, x509.ExtKeyUsageClientAuth))
	conf.Hub = "nats://127.0.0.1:1"
	old, broad := manualHost(t, false)
	pinned, scoped := manualHost(t, true)
	legacy := RemoteConf{Hub: conf.Hub, Control: true, Zone: zone, ConnZone: conf.ConnZone}
	_, err := RemoteJoin(data, legacy, broad, "")
	checkHubOperation(t, err)
	// Invalid joins must not even stage credentials in the inactive slot.
	snapshot := func() map[string][sha256.Size]byte {
		t.Helper()
		files, err := os.ReadDir(dir)
		checkHubOperation(t, err)
		hashes := make(map[string][sha256.Size]byte)
		for _, f := range files {
			b, err := readConfined(dir, f.Name(), 1<<20)
			checkHubOperation(t, err)
			hashes[f.Name()] = sha256.Sum256(b)
			clear(b)
		}
		return hashes
	}
	before := snapshot()
	for _, tc := range []struct{ signer, path string }{{"", broad}, {"", scoped}, {old, broad}, {old, scoped}} {
		conf.HostSigner = tc.signer
		if _, err := RemoteJoin(data, conf, tc.path, ""); err == nil || !maps.Equal(snapshot(), before) {
			t.Fatal("accepted invalid wrapped credentials or altered existing settings")
		}
	}
	conf.HostSigner = pinned
	_, err = RemoteJoin(data, conf, scoped, "")
	checkHubOperation(t, err)
	_, err = openRemote(&shell{data: data})
	checkHubOperation(t, err)
	// An older, manually written file cannot bypass the check on startup.
	conf.Host = "wrappedhost"
	for _, signer := range []string{"", old, pinned} {
		conf.HostSigner = signer
		b, err := json.Marshal(conf)
		checkHubOperation(t, err)
		checkHubOperation(t, writeAtomic(filepath.Join(dir, "remote.json"), b))
		if _, err := openRemote(&shell{data: data}); err == nil {
			t.Fatal("opened wrapped access with the legacy host credentials")
		}
	}
}

func TestWrappedChatGrantRetirement(t *testing.T) {
	type join struct {
		conf RemoteConf
		file string
	}
	c := channelConfig(channelCertificate(t, x509.ExtKeyUsageClientAuth))
	c.Hub = "nats://127.0.0.1:1"
	signer, scoped := manualHost(t, true)
	c.HostSigner = signer
	wrapped := join{c, scoped}
	_, broad := manualHost(t, false)
	legacy := join{RemoteConf{Hub: c.Hub, Zone: zone, ConnZone: c.ConnZone, Control: true}, broad}
	next := wrapped
	next.conf.HostSigner, next.file = manualHost(t, true)
	for _, tc := range []struct {
		name     string
		from, to join
		offline  bool
	}{
		{"signer", wrapped, next, false}, {"legacy", wrapped, legacy, false}, {"wrapped", legacy, wrapped, false},
		{"offline signer", wrapped, next, true}, {"offline legacy", wrapped, legacy, true}, {"offline wrapped", legacy, wrapped, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &shell{data: t.TempDir()}
			rejoin := func(j join) *remote {
				t.Helper()
				_, err := RemoteJoin(s.data, j.conf, j.file, "")
				checkHubOperation(t, err)
				rm, err := openRemote(s)
				checkHubOperation(t, err)
				return rm
			}
			first := rejoin(tc.from)
			checkHubOperation(t, first.ensureConnectorLocked())
			first.devices["lan"] = &Device{ID: "lan", Added: time.Now(), Approved: true, Direct: true}
			first.clients["chat"] = &oauthClient{ID: "chat", Redirects: []string{"https://client.example/callback"}}
			first.assistants["test"] = &Assistant{ID: "test", ClientID: "chat", Approved: true}
			checkHubOperation(t, first.saveLocked())
			if same := rejoin(tc.from); same.conn != first.conn || same.assistants["test"] == nil || same.clients["chat"] == nil {
				t.Fatal("unchanged settings lost a chat grant")
			}
			retired := func(rm *remote) {
				t.Helper()
				if len(rm.names)+len(rm.clients)+len(rm.assistants) != 0 || rm.devices["lan"] == nil {
					t.Fatal("an old grant survived or returned, or a direct pairing was lost")
				}
			}
			if tc.offline {
				_, err := RemoteJoin(s.data, tc.to.conf, tc.to.file, "")
				checkHubOperation(t, err)
				retired(rejoin(tc.from))
				return
			}
			// Restore the old config verbatim. Its original credential slot
			// is still there. Retirement must already have reached state.json.
			path := filepath.Join(first.dir, "remote.json")
			settings, err := readStored(path, 1<<20)
			checkHubOperation(t, err)
			retired(rejoin(tc.to))
			checkHubOperation(t, writeAtomic(path, settings))
			restored, err := openRemote(s)
			checkHubOperation(t, err)
			retired(restored)
		})
	}
}
