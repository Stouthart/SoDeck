package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"log"
	"math/big"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// writeCert writes a certificate of its own making, numbered serial, and its key to the two files, dated at.
func writeCert(t *testing.T, certFile, keyFile string, serial int64, at time.Time) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(serial), Subject: pkix.Name{CommonName: "home.example"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for name, b := range map[string][]byte{
		certFile: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		keyFile:  pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
	} {
		if err := os.WriteFile(name, b, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(name, at, at); err != nil {
			t.Fatal(err)
		}
	}
}

// TestCertRenewed: a renewed certificate is read again without a restart, once certEvery has passed since the files
// were last looked at; a pair that can't be read leaves the one before in place, and says so, once; it's tried again
// at every look, also when the files don't change meanwhile, as a key that can't be opened for a moment, or one
// that's missing and comes back. A renewal is told by what's in the files, so one that keeps their times is read too.
func TestCertRenewed(t *testing.T) {
	dir := t.TempDir()
	certFile, keyFile := filepath.Join(dir, "home.crt"), filepath.Join(dir, "home.key")
	serial := func(c *certs) int64 {
		t.Helper()
		cert, err := c.get(nil)
		if err != nil {
			t.Fatal(err)
		}
		leaf, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		return leaf.SerialNumber.Int64()
	}
	later := func(c *certs) { // certEvery has passed
		c.mu.Lock()
		c.checked = time.Now().Add(-certEvery)
		c.mu.Unlock()
	}
	day := time.Now().Add(-24 * time.Hour)
	writeCert(t, certFile, keyFile, 1, day)
	c, err := loadCerts(certFile, keyFile)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)

	writeCert(t, certFile, keyFile, 2, day.Add(time.Hour))
	if n := serial(c); n != 1 {
		t.Errorf("certificate %d right after a renewal, want 1 till the files are looked at again", n)
	}
	later(c)
	if n := serial(c); n != 2 || !strings.Contains(buf.String(), "read again") {
		t.Errorf("certificate %d after a renewal, want 2; log %q", n, buf.String())
	}

	buf.Reset()
	if err := os.WriteFile(keyFile, []byte("not a key"), 0o600); err != nil { // half a renewal: the key alone
		t.Fatal(err)
	}
	later(c)
	if n := serial(c); n != 2 || !strings.Contains(buf.String(), "the one before stays") {
		t.Errorf("certificate %d with a key that can't be read, want 2 still; log %q", n, buf.String())
	}
	writeCert(t, certFile, keyFile, 3, day.Add(2*time.Hour))
	later(c)
	if n := serial(c); n != 3 {
		t.Errorf("certificate %d once the renewal is whole, want 3", n)
	}

	// A renewed key that can't be opened for a moment, then can, its time and size as they were: read at the next look.
	writeCert(t, certFile, keyFile, 4, day.Add(3*time.Hour))
	if err := os.Chmod(keyFile, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(keyFile); err == nil {
		t.Skip("this user reads a file without permission to")
	}
	buf.Reset()
	later(c)
	if n := serial(c); n != 3 || strings.Count(buf.String(), "can't be read") != 1 {
		t.Errorf("certificate %d with a key that can't be opened, want 3 still, said once; log %q", n, buf.String())
	}
	later(c)
	if n := serial(c); n != 3 || strings.Count(buf.String(), "can't be read") != 1 {
		t.Errorf("certificate %d at the next look, want 3 still, not said again; log %q", n, buf.String())
	}
	if err := os.Chmod(keyFile, 0o600); err != nil { // its time and size don't change
		t.Fatal(err)
	}
	later(c)
	if n := serial(c); n != 4 {
		t.Errorf("certificate %d once the key can be opened again, want 4", n)
	}

	// A key that's missing is said too, and read once it's back.
	writeCert(t, certFile, keyFile, 5, day.Add(4*time.Hour))
	key, err := os.ReadFile(keyFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(keyFile); err != nil {
		t.Fatal(err)
	}
	buf.Reset()
	later(c)
	if n := serial(c); n != 4 || !strings.Contains(buf.String(), "can't be read") {
		t.Errorf("certificate %d with the key missing, want 4 still, and said; log %q", n, buf.String())
	}
	if err := os.WriteFile(keyFile, key, 0o600); err != nil {
		t.Fatal(err)
	}
	later(c)
	if n := serial(c); n != 5 {
		t.Errorf("certificate %d once the key is back, want 5", n)
	}

	// A renewal that keeps the files' times, as a copy that preserves them: told by what's in the files.
	writeCert(t, certFile, keyFile, 6, day.Add(4*time.Hour))
	later(c)
	if n := serial(c); n != 6 {
		t.Errorf("certificate %d after a renewal with the files' times kept, want 6", n)
	}
	buf.Reset()
	later(c)
	if n := serial(c); n != 6 || buf.Len() != 0 {
		t.Errorf("certificate %d at a look with nothing new, want 6 and nothing said; log %q", n, buf.String())
	}

	if _, err := loadCerts(certFile, filepath.Join(dir, "none.key")); err == nil {
		t.Error("a start without the key's file went well")
	}
}
