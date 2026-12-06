// Package caddy builds the complete Caddy configuration and loads it.
package caddy

import (
	"context"
	"encoding/json"
	"strconv"

	"github.com/meckpomboy/wp-plattform/internal/docker"
)

const (
	adminSocket = "unix//run/wpp/caddy/admin.sock"
	stagingCA   = "https://acme-staging-v02.api.letsencrypt.org/directory"
)

// Site is one WordPress site behind Caddy. Domains must already be validated.
type Site struct {
	Domain string
	WWW    bool
	Port   int

	// Served with the uploaded certificate /certs/<domain>.{crt,key}.
	Custom, CustomWWW bool
	// BasicHash protects a staging copy: Basic-Auth and no indexing.
	BasicUser, BasicHash string
}

// Settings are the global values of the configuration.
type Settings struct {
	AdminDomain string
	ACMEEmail   string
	ACMEStaging bool
}

type obj = map[string]any

// Config renders the JSON configuration. It is always complete, never a patch.
func Config(s Settings, sites []Site) ([]byte, error) {
	routes := []obj{
		route(s.AdminDomain, proxy("127.0.0.1:8090")),
		route("db."+s.AdminDomain, proxy("127.0.0.1:8092")), // Adminer, guarded by the panel
	}
	files, skip := []obj{}, []string{}
	for _, site := range sites {
		if site.Custom {
			files = append(files, obj{"certificate": "/certs/" + site.Domain + ".crt", "key": "/certs/" + site.Domain + ".key"})
			skip = append(skip, site.Domain)
		}
		if site.CustomWWW {
			skip = append(skip, "www."+site.Domain)
		}
		if site.WWW {
			routes = append(routes, route("www."+site.Domain, obj{
				"handler": "static_response", "status_code": 301,
				"headers": obj{"Location": []string{"https://" + site.Domain + "{http.request.uri}"}},
			}))
		}
		inner := []obj{
			{"handle": []obj{{"handler": "headers", "response": obj{"set": obj{
				"Strict-Transport-Security": []string{"max-age=31536000"},
				"X-Frame-Options":           []string{"SAMEORIGIN"},
				"X-Content-Type-Options":    []string{"nosniff"},
				"Referrer-Policy":           []string{"strict-origin-when-cross-origin"},
			}}}}},
			{
				"match":    []obj{{"path": []string{"/xmlrpc.php*"}}},
				"handle":   []obj{{"handler": "static_response", "status_code": 403}},
				"terminal": true,
			},
			// Marks login attempts for fail2ban. The matcher compares the decoded,
			// cleaned and case-folded path, so other spellings count as well.
			{
				"match":  []obj{{"method": []string{"POST"}, "path": []string{"/wp-login.php", "/wp-login.php/*"}}},
				"handle": []obj{{"handler": "log_append", "key": "wpp_login", "value": "yes"}},
			},
			{"handle": []obj{proxy("127.0.0.1:" + strconv.Itoa(site.Port))}},
		}
		if site.BasicHash != "" {
			// First the password check. The header is removed afterwards, because
			// WordPress would take it for an application password.
			inner = append([]obj{{"handle": []obj{
				{"handler": "headers", "response": obj{"set": obj{"X-Robots-Tag": []string{"noindex, nofollow"}}}},
				{"handler": "authentication", "providers": obj{"http_basic": obj{
					"hash":     obj{"algorithm": "bcrypt"},
					"accounts": []obj{{"username": site.BasicUser, "password": site.BasicHash}},
				}}},
				{"handler": "headers", "request": obj{"delete": []string{"Authorization"}}},
			}}}, inner...)
		}
		routes = append(routes, route(site.Domain, obj{"handler": "subroute", "routes": inner}))
	}

	issuer := obj{"module": "acme"}
	if s.ACMEEmail != "" {
		issuer["email"] = s.ACMEEmail
	}
	if s.ACMEStaging {
		issuer["ca"] = stagingCA
	}
	server := obj{
		"listen": []string{":443"},
		"routes": routes,
		"logs":   obj{"default_logger_name": "wpp"},
	}
	tlsApp := obj{"automation": obj{"policies": []obj{{"issuers": []obj{issuer}}}}}
	if len(files) > 0 {
		server["automatic_https"] = obj{"skip_certificates": skip}
		tlsApp["certificates"] = obj{"load_files": files}
	}
	return json.Marshal(obj{
		"admin": obj{"listen": adminSocket},
		"logging": obj{"logs": obj{
			"default": obj{"exclude": []string{"http.log.access.wpp"}},
			"access": obj{
				"writer":  obj{"output": "file", "filename": "/var/log/caddy/access.log"},
				"include": []string{"http.log.access.wpp"},
			},
		}},
		"apps": obj{
			"http": obj{"servers": obj{"wpp": server}},
			"tls":  tlsApp,
		},
	})
}

func route(host string, handler obj) obj {
	return obj{"match": []obj{{"host": []string{host}}}, "handle": []obj{handler}, "terminal": true}
}

func proxy(addr string) obj {
	return obj{"handler": "reverse_proxy", "upstreams": []obj{{"dial": addr}}}
}

// Load activates a configuration through the admin socket, using the caddy CLI
// inside the container. Caddy keeps the old configuration if it rejects this one.
func Load(ctx context.Context, r docker.Runner, config []byte) error {
	_, err := r.Run(ctx, docker.Cmd{
		Args:  []string{"exec", "-i", "caddy", "caddy", "reload", "--force", "--config", "-", "--address", adminSocket},
		Stdin: string(config),
	})
	return err
}
