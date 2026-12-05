package certs

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"
)

func issue(t *testing.T, until time.Time, names ...string) (crt, key []byte) {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]},
		DNSNames: names, NotBefore: time.Now().Add(-time.Hour), NotAfter: until}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &private.PublicKey, private)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := x509.MarshalPKCS8PrivateKey(private)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: raw})
}

func TestSave(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	later := time.Now().Add(24 * time.Hour)
	crt, key := issue(t, later, "a.example")
	_, otherKey := issue(t, later, "a.example")
	old, oldKey := issue(t, time.Now().Add(-time.Minute), "a.example")
	for name, c := range map[string]struct {
		domain   string
		crt, key []byte
	}{
		"wrong domain": {"b.example", crt, key},
		"wrong key":    {"a.example", crt, otherKey},
		"expired":      {"a.example", old, oldKey},
		"no pem":       {"a.example", []byte("text"), key},
		"no key":       {"a.example", crt, crt},
	} {
		if err := s.Save(c.domain, c.crt, c.key, nil, time.Now()); err == nil {
			t.Errorf("%s accepted", name)
		}
		if s.Leaf(c.domain) != nil {
			t.Errorf("%s stored", name)
		}
	}
	if err := s.Save("a.example", append([]byte("junk\n"), crt...), key, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	if leaf := s.Leaf("a.example"); leaf == nil || leaf.VerifyHostname("a.example") != nil {
		t.Fatal("not stored")
	}
	if err := s.Remove("a.example"); err != nil || s.Leaf("a.example") != nil {
		t.Fatal("not removed", err)
	}
}
