package shell

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/matapao/webapps-shell/internal/hubconfig"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nkeys"
)

func TestInstallerEnrollment(t *testing.T) {
	account, _ := nkeys.CreateAccount()
	signer, _ := nkeys.CreateAccount()
	user, _ := nkeys.CreateUser()
	signerID, _ := signer.PublicKey()
	pub, _ := user.PublicKey()
	seed, _ := user.Seed()
	creds := func(change func(*jwt.UserClaims)) string {
		t.Helper()
		uc := jwt.NewUserClaims(pub)
		uc.Name = "enroll-public" // a name by itself proves no permissions
		uc.Permissions, _ = hubconfig.Permissions(uc.Name)
		if change != nil {
			change(uc)
		}
		tok, err := uc.Encode(account)
		if err != nil {
			t.Fatal(err)
		}
		b, err := jwt.FormatUserConfig(tok, seed)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	ec := EnrollConf{Hub: "nats://127.0.0.1:1", Zone: "D.Example", Pair: "pair.example", ConnZone: "c.example",
		Own: true, Control: true, HostSigner: signerID, Creds: creds(nil)}
	raw, _ := json.Marshal(ec)
	bundle, err := InstallerEnrollment(raw)
	if err != nil {
		t.Fatal(err)
	}
	e := newShell(t)
	if err := e.s.loadEnrollment("", nil); err != nil || e.s.enroll != nil {
		t.Fatal("ordinary build supplied enrollment")
	}
	err = e.s.loadEnrollment("", bundle)
	ec.Zone = "d.example"
	if err != nil || e.s.enroll == nil || *e.s.enroll != ec {
		t.Fatal("lost public enrollment settings")
	}
	if v, _ := e.s.remoteView(); v["canJoin"] != true || v["joined"] != false || v["on"] != false {
		t.Fatal("enrollment should be available but off")
	}
	override := filepath.Join(t.TempDir(), "explicit.json")
	if err := e.s.loadEnrollment(override, bundle); err == nil || e.s.enroll != nil {
		t.Fatal("fell back to bundled enrollment after an explicit error")
	}
	if err := os.WriteFile(override, []byte(`{"hub":"nats://127.0.0.1:2","creds":"explicit"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := e.s.loadEnrollment(override, bundle); err != nil || e.s.enroll.Creds != "explicit" || e.s.enroll.HostSigner != "" {
		t.Fatal("explicit settings did not replace the entire bundle")
	}
	other, _ := nkeys.CreateUser()
	wrong, _ := other.Seed()
	for name, bad := range map[string]string{
		"unrestricted": creds(func(c *jwt.UserClaims) { c.Permissions = jwt.Permissions{} }),
		"publish":      creds(func(c *jwt.UserClaims) { c.Pub.Allow.Add("tunnel.>") }),
		"subscribe":    creds(func(c *jwt.UserClaims) { c.Sub.Allow.Add("_INBOX.>") }),
		"response":     creds(func(c *jwt.UserClaims) { c.Resp = &jwt.ResponsePermission{MaxMsgs: 1} }),
		"bearer":       creds(func(c *jwt.UserClaims) { c.BearerToken = true }),
		"expired":      creds(func(c *jwt.UserClaims) { c.Expires = 1 }),
		"wrong seed":   strings.Replace(ec.Creds, string(seed), string(wrong), 1),
		"extra seed":   ec.Creds + string(wrong),
	} {
		mod := ec
		mod.Creds = bad
		b, _ := json.Marshal(mod)
		if out, err := InstallerEnrollment(b); err == nil || len(out) != 0 || strings.Contains(err.Error(), string(seed)) {
			t.Errorf("unsafe installer credentials: %s", name)
		}
	}
	for _, bad := range []string{
		strings.Replace(string(raw), signerID, pub, 1),
		`{"key":"private",` + string(raw[1:]),
		`{"ca":"not a certificate",` + string(raw[1:]),
		`{"zone":"other",` + string(raw[1:]),
	} {
		if _, err := InstallerEnrollment([]byte(bad)); err == nil {
			t.Fatal("accepted invalid or ambiguous public settings")
		}
	}
}
