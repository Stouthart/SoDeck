package main

import (
	"crypto/sha256"
	"crypto/tls"
	"log"
	"os"
	"sync"
	"time"
)

// The certificate, read again once it's renewed, without a restart: as a connection comes, at most every certEvery,
// its two files are read, and when what's in them isn't what was last read well, they're the certificate from then
// on. By what's in them, not their times and sizes, which a renewal may keep. A pair that isn't one, as while a
// renewal has written one file and not yet the other, or a file that's missing or can't be opened for a moment,
// leaves the certificate before in place, says so in the log, once per reason, and is tried again at every look
// until it reads. Connections open already keep theirs.

const certEvery = time.Minute

type certs struct {
	certFile, keyFile string
	mu                sync.Mutex
	cert              *tls.Certificate
	sum               [sha256.Size]byte // of the two files as last read well
	failed            string            // why the last look couldn't read them, said once; "" after one that could
	checked           time.Time
}

// loadCerts reads the certificate and its key, as the start needs them: an error for a pair that isn't one.
func loadCerts(certFile, keyFile string) (*certs, error) {
	c := &certs{certFile: certFile, keyFile: keyFile, checked: time.Now()}
	cert, sum, err := c.read()
	if err != nil {
		return nil, err
	}
	c.cert, c.sum = cert, sum
	return c, nil
}

// read reads the two files and makes the pair of what's in them, with their sum: of the very bytes the pair is made
// of, whatever is written to the files meanwhile.
func (c *certs) read() (*tls.Certificate, [sha256.Size]byte, error) {
	var sum [sha256.Size]byte
	certPEM, err := os.ReadFile(c.certFile)
	if err != nil {
		return nil, sum, err
	}
	keyPEM, err := os.ReadFile(c.keyFile)
	if err != nil {
		return nil, sum, err
	}
	h := sha256.New()
	h.Write(certPEM)
	h.Write([]byte{0}) // between them: PEM has no NUL, so no other two files make the same
	h.Write(keyPEM)
	h.Sum(sum[:0])
	if sum == c.sum && c.cert != nil {
		return c.cert, sum, nil // as last read well: the pair there is
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, sum, err
	}
	return &cert, sum, nil
}

// get is the certificate for a connection (tls.Config.GetCertificate): the one read last.
func (c *certs) get(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now := time.Now(); now.Sub(c.checked) >= certEvery {
		c.checked = now
		c.look()
	}
	return c.cert, nil
}

// look reads the pair again, and takes it when it isn't the one last read well. One that fails, as a key that can't
// be opened just now, is tried again at the next look, also when nothing about its files changes meanwhile. Under mu.
func (c *certs) look() {
	cert, sum, err := c.read()
	if err != nil {
		if why := err.Error(); why != c.failed {
			c.failed = why
			log.Printf("the certificate can't be read: %v; the one before stays, and it's tried again", err)
		}
		return
	}
	c.failed = ""
	if sum != c.sum {
		c.cert, c.sum = cert, sum
		log.Print("the certificate changed: read again")
	}
}
