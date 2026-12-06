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

func TestStagingIsProtected(t *testing.T) {
	config, err := Config(Settings{AdminDomain: "panel.example"},
		[]Site{{Domain: "staging.a.example", Port: 18001, BasicUser: "staging", BasicHash: "$2a$12$hash"}})
	if err != nil {
		t.Fatal(err)
	}
	text := string(config)
	auth, proxy := strings.Index(text, `"http_basic"`), strings.Index(text, "127.0.0.1:18001")
	if auth < 0 || auth > proxy || !strings.Contains(text, "noindex") || !strings.Contains(text, `"delete":["Authorization"]`) {
		t.Fatal(text)
	}
}

// The fail2ban filter in deploy/install.sh depends on this marker.
func TestLoginIsMarked(t *testing.T) {
	config, err := Config(Settings{AdminDomain: "panel.example"}, []Site{{Domain: "a.example", Port: 18000}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"path":["/wp-login.php","/wp-login.php/*"]`, `"handler":"log_append","key":"wpp_login","value":"yes"`} {
		if !strings.Contains(string(config), want) {
			t.Error("missing:", want)
		}
	}
}
