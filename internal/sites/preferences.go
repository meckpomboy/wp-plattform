package sites

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"

	"github.com/meckpomboy/wp-plattform/internal/caddy"
)

const preferencesKey = "preferences"

var acmeEmailRe = regexp.MustCompile(`^[A-Za-z0-9._+-]+@[A-Za-z0-9.-]+\.[A-Za-z]{2,}$`)

// Preferences are the settings that can be changed in the panel. Until they are
// saved once, the values from wpp.env and the built-in defaults apply.
type Preferences struct {
	ACMEEmail    string `json:"acme_email"`
	ACMEStaging  bool   `json:"acme_staging"`
	BackupHour   int    `json:"backup_hour"`
	BackupMinute int    `json:"backup_minute"`
	KeepDaily    int    `json:"keep_daily"`
	KeepWeekly   int    `json:"keep_weekly"`
	KeepMonthly  int    `json:"keep_monthly"`
	MemLimit     int    `json:"mem_limit"`
}

func (p Preferences) validate() error {
	switch {
	case p.ACMEEmail != "" && (len(p.ACMEEmail) > 254 || !acmeEmailRe.MatchString(p.ACMEEmail)):
		return InputError("Die E-Mail-Adresse für Let's Encrypt ist ungültig.")
	case p.BackupHour < 0 || p.BackupHour > 23 || p.BackupMinute < 0 || p.BackupMinute > 59:
		return InputError("Die Uhrzeit ist ungültig.")
	case p.KeepDaily < 1 || p.KeepDaily > 365:
		return InputError("Tage: 1 bis 365.")
	case p.KeepWeekly < 0 || p.KeepWeekly > 520:
		return InputError("Wochen: 0 bis 520.")
	case p.KeepMonthly < 0 || p.KeepMonthly > 120:
		return InputError("Monate: 0 bis 120.")
	case p.MemLimit < 128 || p.MemLimit > 4096:
		return InputError("Speicherlimit: 128 bis 4096 MB.")
	}
	return nil
}

// Preferences returns the saved settings or the defaults.
func (s *Service) Preferences(ctx context.Context) (Preferences, error) {
	p := Preferences{ACMEEmail: s.Caddy.ACMEEmail, ACMEStaging: s.Caddy.ACMEStaging,
		BackupHour: 3, KeepDaily: 7, KeepWeekly: 4, KeepMonthly: 6, MemLimit: 1024}
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", preferencesKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	return p, json.Unmarshal(raw, &p)
}

// SavePreferences stores the settings and reloads Caddy if the certificate
// settings changed.
func (s *Service) SavePreferences(ctx context.Context, p Preferences) error {
	if err := p.validate(); err != nil {
		return err
	}
	old, err := s.Preferences(ctx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)", preferencesKey, raw); err != nil {
		return err
	}
	if old.ACMEEmail != p.ACMEEmail || old.ACMEStaging != p.ACMEStaging {
		return s.Sync(ctx)
	}
	return nil
}

// caddySettings applies the saved certificate settings.
func (s *Service) caddySettings(ctx context.Context) (caddy.Settings, error) {
	settings := s.Caddy
	p, err := s.Preferences(ctx)
	settings.ACMEEmail, settings.ACMEStaging = p.ACMEEmail, p.ACMEStaging
	return settings, err
}
