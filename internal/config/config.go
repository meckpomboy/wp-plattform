// Package config loads the panel configuration from wpp.env and the environment.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Listen is fixed: the panel is only ever reachable through Caddy on localhost.
const Listen = "127.0.0.1:8090"

const defaultEnvFile = "/etc/wpp/wpp.env"

var domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)

var emailRe = regexp.MustCompile(`^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)

// Config holds the settings needed to start the panel.
type Config struct {
	Dev     bool
	Origin  string // exact value the Origin header of every POST must have
	DataDir string
	KeyFile string

	AdminDomain string
	ACMEEmail   string
	ACMEStaging bool
	DBPassFile  string // MariaDB root password, empty in development

	EnvFile        string
	ResticRepo     string // empty: no backup target
	ResticPassFile string
}

// DBPath returns the location of the panel database.
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "panel.db") }

// Load reads the env file (WPP_ENV_FILE overrides the path); real environment variables win.
func Load() (Config, error) {
	if os.Getenv("WPP_DEV") == "1" {
		dir := os.Getenv("WPP_DATA_DIR")
		if dir == "" {
			dir = ".wpp-dev"
		}
		return Config{Dev: true, Origin: "http://" + Listen, DataDir: dir, KeyFile: filepath.Join(dir, "secret.key"),
			AdminDomain: "panel.localhost"}, nil
	}

	path := os.Getenv("WPP_ENV_FILE")
	if path == "" {
		path = defaultEnvFile
	}
	file, err := readEnvFile(path)
	if err != nil {
		return Config{}, err
	}
	get := func(key, fallback string) string {
		if v := os.Getenv(key); v != "" {
			return v
		}
		if v := file[key]; v != "" {
			return v
		}
		return fallback
	}

	domain := get("WPP_ADMIN_DOMAIN", "")
	if len(domain) > 253 || !domainRe.MatchString(domain) {
		return Config{}, errors.New("WPP_ADMIN_DOMAIN is missing or not a lower-case domain name")
	}
	email := get("WPP_ACME_EMAIL", "")
	if email != "" && !emailRe.MatchString(email) {
		return Config{}, errors.New("WPP_ACME_EMAIL is not an e-mail address")
	}
	return Config{
		Origin:      "https://" + domain,
		DataDir:     get("WPP_DATA_DIR", "/var/lib/wpp"),
		KeyFile:     get("WPP_KEY_FILE", "/etc/wpp/secret.key"),
		AdminDomain: domain,
		ACMEEmail:   email,
		ACMEStaging: get("WPP_ACME_STAGING", "") == "1",
		DBPassFile:  get("WPP_MARIADB_PASS_FILE", "/etc/wpp/mariadb_root.pass"),

		EnvFile:        path,
		ResticRepo:     get("RESTIC_REPOSITORY", ""),
		ResticPassFile: get("RESTIC_PASSWORD_FILE", "/etc/wpp/restic.pass"),
	}, nil
}

// readEnvFile parses KEY=value lines. A missing file is not an error.
func readEnvFile(path string) (map[string]string, error) {
	values := map[string]string{}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return values, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open env file: %w", err)
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		values[strings.TrimSpace(key)] = strings.Trim(strings.TrimSpace(value), `"'`)
	}
	return values, sc.Err()
}
