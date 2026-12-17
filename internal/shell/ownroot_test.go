package shell

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

// The root speaks for its host's names alone, and is kept.
func TestOwnRoot(t *testing.T) {
	dir := t.TempDir()
	o, err := loadOwnRoot(dir, "h1testhost", "d.example")
	if err != nil {
		t.Fatal(err)
	}
	roots, inter := x509.NewCertPool(), x509.NewCertPool()
	roots.AddCert(o.root)
	c, err := o.cert("abcdefghijklmnopqrstuvwxyz.h1testhost.d.example")
	if err != nil {
		t.Fatal(err)
	}
	inter.AddCert(o.inter)
	if o.inter.Subject.CommonName != "ca.h1testhost.d.example" {
		t.Fatalf("the intermediate's name is outside the limit: %q", o.inter.Subject.CommonName)
	}
	if _, err := c.Leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: c.Leaf.DNSNames[0]}); err != nil {
		t.Fatalf("its own name: %v", err)
	}
	// Each issuer must also exclude IP addresses. A DNS constraint alone
	// would allow an otherwise valid certificate to add a numeric address.
	for _, address := range []string{"192.0.2.1", "2001:db8::1"} {
		ip := net.ParseIP(address)
		for _, ca := range []*x509.Certificate{o.root, o.inter} {
			if !slices.ContainsFunc(ca.ExcludedIPRanges, func(block *net.IPNet) bool { return block.Contains(ip) }) {
				t.Fatalf("%s permits %s", ca.Subject.CommonName, address)
			}
		}
		leaf := *c.Leaf
		leaf.IPAddresses = []net.IP{ip}
		der, err := x509.CreateCertificate(rand.Reader, &leaf, o.inter, leaf.PublicKey, o.interKey)
		if err != nil {
			t.Fatal(err)
		}
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cert.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, DNSName: address}); err == nil {
			t.Fatalf("verified a relay certificate for %s", address)
		}
	}
	if _, err := o.cert("abc.h2otherhost.d.example"); err == nil {
		t.Fatal("issued for another host")
	}
	// Made by hand under the same root for another host: refused by the constraint.
	o.scope = "d.example"
	evil, err := o.cert("abcdefghijklmnopqrstuvwxyz.h2otherhost.d.example")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := evil.Leaf.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter}); err == nil {
		t.Fatal("another host's name verified")
	}
	again, err := loadOwnRoot(dir, "h1testhost", "d.example")
	if err != nil || again.Fingerprint() != o.Fingerprint() {
		t.Fatalf("not kept: %v", err)
	}
	if other, _ := loadOwnRoot(dir, "h2otherhost", "d.example"); other.Fingerprint() == o.Fingerprint() {
		t.Fatal("another host kept the root")
	}
}

func TestOwnRootLifetime(t *testing.T) {
	const host, zone = "h1testhost", "d.example"
	const name = "abcdefghijklmnopqrstuvwxyz." + host + "." + zone
	now := time.Date(2032, time.March, 5, 12, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	start := func() *ownRoot {
		t.Helper()
		o, err := loadOwnRootWithClock(dir, host, zone, func() time.Time { return now })
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	o := start()
	root := o.root
	if !root.NotAfter.Equal(now.AddDate(10, 0, 0)) || !root.PermittedDNSDomainsCritical ||
		len(root.PermittedDNSDomains) != 1 || root.PermittedDNSDomains[0] != host+"."+zone {
		t.Fatal("unexpected root lifetime or scope")
	}
	// Keep the device's trust fixed, including across server restarts.
	trust := x509.NewCertPool()
	trust.AddCert(root)
	check := func() *x509.Certificate {
		t.Helper()
		pair, err := o.cert(name)
		if err != nil {
			t.Fatal(err)
		}
		if len(pair.Certificate) != 2 || !bytes.Equal(pair.Certificate[1], o.inter.Raw) {
			t.Fatal("missing current intermediate")
		}
		chain := x509.NewCertPool()
		chain.AddCert(o.inter)
		if _, err := pair.Leaf.Verify(x509.VerifyOptions{Roots: trust, Intermediates: chain, DNSName: name, CurrentTime: now}); err != nil {
			t.Fatal(err)
		}
		if pair.Leaf.NotAfter.After(o.inter.NotAfter) || o.inter.NotAfter.After(root.NotAfter) {
			t.Fatal("certificate outlives its issuer")
		}
		return pair.Leaf
	}
	first := check()
	inter := o.inter
	if !first.NotAfter.Equal(now.AddDate(0, 0, 7)) || !inter.NotAfter.Equal(now.AddDate(0, 1, 0)) || first != check() {
		t.Fatal("unexpected certificate lifetime or cache")
	}
	now = first.NotAfter.Add(-36 * time.Hour)
	if first.Equal(check()) || o.inter != inter {
		t.Fatal("the leaf must renew before expiry without replacing its issuer")
	}
	now = inter.NotAfter.Add(-9 * 24 * time.Hour)
	check()
	if inter.Equal(o.inter) {
		t.Fatal("the intermediate must renew before expiry")
	}
	o = start()
	check()
	if !root.Equal(o.root) {
		t.Fatal("restart replaced the trusted root")
	}
	now = root.NotAfter.Add(-24 * time.Hour)
	check()
	now = root.NotAfter
	if _, err := o.cert(name); err == nil {
		t.Fatal("issued with an expired root")
	}
}

func TestOwnRootStorage(t *testing.T) {
	dir := t.TempDir()
	issue := func(host string) []os.DirEntry {
		t.Helper()
		o, err := loadOwnRoot(dir, host, "d.example")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := o.cert("abcdefghijklmnopqrstuvwxyz." + o.scope); err != nil {
			t.Fatal(err)
		}
		files, err := os.ReadDir(dir)
		if err != nil || len(files) != 2 || files[0].Name() != "root-key.pem" || files[1].Name() != "root.pem" {
			t.Fatalf("only the root and key belong on disk: %v, %v", files, err)
		}
		return files
	}
	original := make(map[string]fs.FileInfo)
	for _, host := range []string{"h1testhost", "h2testhost"} {
		for _, f := range issue(host) {
			// Capture the handle's identity before renewal, including on Windows.
			file, err := os.DirFS(dir).Open(f.Name())
			if err != nil {
				t.Fatal(err)
			}
			st, err := file.Stat()
			_ = file.Close()
			if err != nil || !st.Mode().IsRegular() || runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
				t.Fatalf("unexpected root file: %v %v", st, err)
			}
			if first := original[f.Name()]; first != nil && os.SameFile(first, st) {
				t.Fatal("root file was rewritten in place")
			}
			original[f.Name()] = st
		}
	}
}

// A damaged or partial identity must never be accepted or silently replaced.
func TestOwnRootDamaged(t *testing.T) {
	for _, damage := range []string{"missing key", "missing certificate", "different key", "bad signature", "wrong usage", "noncritical", "multiple scopes", "bad PEM", "linked key", "open key"} {
		t.Run(damage, func(t *testing.T) {
			dir := t.TempDir()
			load := func() (*ownRoot, error) { return loadOwnRoot(dir, "h1testhost", "d.example") }
			o, err := load()
			if err != nil {
				t.Fatal(err)
			}
			cert, key := filepath.Join(dir, "root.pem"), filepath.Join(dir, "root-key.pem")
			switch damage {
			case "missing key":
				err = os.Remove(key)
			case "missing certificate":
				err = os.Remove(cert)
			case "different key":
				other := t.TempDir()
				if _, err := loadOwnRoot(other, "h1testhost", "d.example"); err != nil {
					t.Fatal(err)
				}
				b, readErr := fs.ReadFile(os.DirFS(other), "root-key.pem")
				if readErr != nil {
					t.Fatal(readErr)
				}
				err = writeAtomic(key, b)
			case "bad signature", "wrong usage", "noncritical", "multiple scopes":
				c := *o.root
				switch damage {
				case "wrong usage":
					c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
				case "noncritical":
					c.PermittedDNSDomainsCritical = false
				case "multiple scopes":
					c.PermittedDNSDomains = []string{o.scope, "another.example"}
				}
				b, signErr := x509.CreateCertificate(rand.Reader, &c, &c, &o.key.PublicKey, o.key)
				if signErr != nil {
					t.Fatal(signErr)
				}
				if damage == "bad signature" {
					b[len(b)-1] ^= 1
				}
				err = writeAtomic(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b}))
			case "bad PEM":
				err = writeAtomic(cert, []byte("invalid"))
			case "linked key":
				if err = os.Rename(key, key+".real"); err == nil {
					if err = os.Symlink("root-key.pem.real", key); err != nil && runtime.GOOS == "windows" {
						t.Skip("no symlink privilege")
					}
				}
			case "open key":
				if runtime.GOOS == "windows" {
					t.Skip("no Unix file modes")
				}
				err = os.Chmod(key, 0o640) //nolint:gosec // G302: the test must reject a group-readable fixture key.
			}
			if err != nil {
				t.Fatal(err)
			}
			files := os.DirFS(dir)
			oldCert, _ := fs.ReadFile(files, "root.pem")
			oldKey, _ := fs.ReadFile(files, "root-key.pem")
			if _, err := load(); err == nil {
				t.Error("accepted a damaged root")
			}
			newCert, _ := fs.ReadFile(files, "root.pem")
			newKey, _ := fs.ReadFile(files, "root-key.pem")
			if !bytes.Equal(oldCert, newCert) || !bytes.Equal(oldKey, newKey) {
				t.Error("overwrote the existing identity")
			}
		})
	}
}

// A root from before roots excluded IP addresses could vouch for any address,
// so the gateway's pairing page won't offer it: the shell makes a new one.
func TestOwnRootWithoutAddressLimitsIsMadeAgain(t *testing.T) {
	dir := t.TempDir()
	o, err := loadOwnRoot(dir, "h1testhost", "d.example")
	if err != nil {
		t.Fatal(err)
	}
	c := *o.root
	c.ExcludedIPRanges = nil
	b, err := x509.CreateCertificate(rand.Reader, &c, &c, &o.key.PublicKey, o.key)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(filepath.Join(dir, "root.pem"), pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: b})); err != nil {
		t.Fatal(err)
	}
	again, err := loadOwnRoot(dir, "h1testhost", "d.example")
	if err != nil {
		t.Fatal(err)
	}
	if again.Fingerprint() == o.Fingerprint() || len(again.root.ExcludedIPRanges) != 2 {
		t.Fatalf("kept a root without address limits: %v", again.root.ExcludedIPRanges)
	}
}
