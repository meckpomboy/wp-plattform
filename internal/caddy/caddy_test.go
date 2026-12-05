package caddy

import (
	"strings"
	"testing"
)

func TestCustomCertificate(t *testing.T) {
	plain, err := Config(Settings{AdminDomain: "panel.example"}, []Site{{Domain: "a.example", Port: 18000}})
	if err != nil || strings.Contains(string(plain), "load_files") || strings.Contains(string(plain), "skip_certificates") {
		t.Fatal(string(plain), err)
	}
	own, err := Config(Settings{AdminDomain: "panel.example"},
		[]Site{{Domain: "a.example", WWW: true, Port: 18000, Custom: true, CustomWWW: true}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"load_files":[{"certificate":"/certs/a.example.crt","key":"/certs/a.example.key"}]`,
		`"skip_certificates":["a.example","www.a.example"]`} {
		if !strings.Contains(string(own), want) {
			t.Errorf("missing %s in %s", want, own)
		}
	}
}
