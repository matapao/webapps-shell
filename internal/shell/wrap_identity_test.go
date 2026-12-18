package shell

import (
	"crypto/x509"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWrappedIdentityRotation(t *testing.T) {
	for _, file := range []string{connectorKeyFile, "browser-key.pem"} {
		t.Run(file, func(t *testing.T) {
			s := &shell{data: t.TempDir()}
			dir := remoteDir(s.data)
			cfg := channelConfig(channelCertificate(t, x509.ExtKeyUsageClientAuth))
			cfg.Hub = "nats://127.0.0.1:4222"
			signer, creds := manualHost(t, true)
			cfg.HostSigner = signer
			conf, err := RemoteJoin(s.data, cfg, creds, "")
			checkHubOperation(t, err)
			open := func() *remote {
				t.Helper()
				rm, err := openRemote(s)
				checkHubOperation(t, err)
				return rm
			}
			setup := func(rm *remote) {
				t.Helper()
				checkHubOperation(t, rm.ensureConnectorLocked())
				checkHubOperation(t, rm.ensureChannelKeyLocked())
				rm.nameLocked(deviceHome)
				rm.nameLocked("demo")
				checkHubOperation(t, rm.saveLocked())
			}
			first := open()
			setup(first)
			for _, id := range []string{"lan", "phone"} {
				first.devices[id] = &Device{ID: id, Added: time.Now(), Approved: true, Direct: id == "lan", All: true}
			}
			first.clients["chat"] = &oauthClient{ID: "chat", Redirects: []string{"https://client.example/callback"}}
			checkHubOperation(t, first.saveLocked())
			before := open()
			if before.conn != first.conn || before.names[deviceHome] != first.names[deviceHome] ||
				before.names["demo"] != first.names["demo"] || len(before.devices) != 2 || len(before.clients) != 1 {
				t.Fatal("ordinary restart changed page origins or grants")
			}

			// Replace just one key. Restoring it before a second restart must
			// not resurrect any authority retired at the first restart.
			path := filepath.Join(dir, file)
			checkHubOperation(t, os.Rename(path, path+".previous"))
			replacement := &remote{dir: dir, conf: conf}
			if file == connectorKeyFile {
				_, err = replacement.newConnectorLocked()
			} else {
				// Unreadable identities must fail closed without deleting the
				// saved grants on a transient read or restore error.
				checkHubOperation(t, writeAtomic(path, []byte("not a key")))
				if _, err := openRemote(s); err == nil {
					t.Fatal("accepted a malformed browser key")
				}
				checkHubOperation(t, os.Rename(path, path+".bad"))
				err = replacement.ensureChannelKeyLocked()
			}
			checkHubOperation(t, err)
			retired := func(rm *remote) {
				t.Helper()
				if len(rm.names) != 0 || rm.devices["phone"] != nil || rm.devices["lan"] == nil {
					t.Fatal("rotating identity did not retire remote origins and grants independently of LAN access")
				}
				if (rm.clients["chat"] == nil) != (file == connectorKeyFile) {
					t.Fatal("only a changed connector should invalidate the OAuth issuer")
				}
			}
			retired(open())
			checkHubOperation(t, os.Rename(path, path+".next"))
			checkHubOperation(t, os.Rename(path+".previous", path))
			retired(open())
			checkHubOperation(t, os.Rename(path, path+".previous"))
			checkHubOperation(t, os.Rename(path+".next", path))
			next := open()
			setup(next)
			after := open()
			for _, key := range []string{deviceHome, "demo"} {
				if after.names[key] == "" || after.names[key] != next.names[key] ||
					after.names[key] == first.names[key] || after.keyFor(first.names[key]) != "" {
					t.Fatal("the new origin did not stay distinct and stable")
				}
			}
		})
	}
}
