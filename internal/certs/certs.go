// Package certs checks and stores uploaded certificates.
package certs

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// InputError is a message for the user about a rejected upload.
type InputError string

func (e InputError) Error() string { return string(e) }

// Store keeps one certificate and key per site domain. The file names come from
// the validated domain only.
type Store struct{ Dir string }

func (s Store) crt(domain string) string { return filepath.Join(s.Dir, domain+".crt") }
func (s Store) key(domain string) string { return filepath.Join(s.Dir, domain+".key") }

// blocks re-encodes all PEM blocks of one type, dropping anything around them.
func blocks(data []byte, match func(string) bool) []byte {
	var out bytes.Buffer
	for {
		block, rest := pem.Decode(data)
		if block == nil {
			return out.Bytes()
		}
		if match(block.Type) && len(block.Headers) == 0 {
			_ = pem.Encode(&out, &pem.Block{Type: block.Type, Bytes: block.Bytes})
		}
		data = rest
	}
}

// Save verifies that key and certificate belong together, cover the domain and
// are valid now, then writes them. Errors never contain key material.
func (s Store) Save(domain string, certificate, key, chain []byte, now time.Time) error {
	isCert := func(t string) bool { return t == "CERTIFICATE" }
	crtPEM := append(blocks(certificate, isCert), blocks(chain, isCert)...)
	keyPEM := blocks(key, func(t string) bool { return strings.HasSuffix(t, "PRIVATE KEY") && t != "ENCRYPTED PRIVATE KEY" })
	if len(crtPEM) == 0 {
		return InputError("Die Zertifikatsdatei enthält kein Zertifikat im PEM-Format.")
	}
	if len(keyPEM) == 0 {
		return InputError("Die Schlüsseldatei enthält keinen unverschlüsselten Schlüssel im PEM-Format.")
	}
	pair, err := tls.X509KeyPair(crtPEM, keyPEM)
	if err != nil {
		return InputError("Zertifikat und Schlüssel passen nicht zusammen.")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return InputError("Das Zertifikat lässt sich nicht lesen.")
	}
	switch {
	case leaf.VerifyHostname(domain) != nil:
		return InputError("Das Zertifikat gilt nicht für " + domain + ".")
	case now.After(leaf.NotAfter):
		return InputError("Das Zertifikat ist am " + leaf.NotAfter.Format("02.01.2006") + " abgelaufen.")
	case now.Before(leaf.NotBefore):
		return InputError("Das Zertifikat ist noch nicht gültig.")
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	if err := write(s.key(domain), keyPEM); err != nil {
		return err
	}
	return write(s.crt(domain), crtPEM)
}

func write(path string, data []byte) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Leaf returns the stored certificate, or nil if the domain uses Let's Encrypt.
func (s Store) Leaf(domain string) *x509.Certificate {
	data, err := os.ReadFile(s.crt(domain))
	if err != nil {
		return nil
	}
	if _, err := os.Stat(s.key(domain)); err != nil {
		return nil
	}
	block, _ := pem.Decode(data)
	if block == nil {
		return nil
	}
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil
	}
	return leaf
}

// Remove deletes the certificate of a domain, if there is one.
func (s Store) Remove(domain string) error {
	var problems []error
	for _, path := range []string{s.crt(domain), s.key(domain)} {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			problems = append(problems, err)
		}
	}
	return errors.Join(problems...)
}
