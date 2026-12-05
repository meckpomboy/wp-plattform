package sites

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/security"
)

// SecurityJob checks installed software against the vulnerability feed.
const SecurityJob = "security-check"

const apiKeySetting = "wordfence_key"

var apiKeyRe = regexp.MustCompile(`^[A-Za-z0-9._~+/=-]{16,200}$`)

// SetAPIKey stores the Wordfence key encrypted; an empty key removes it.
func (s *Service) SetAPIKey(ctx context.Context, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		_, err := s.db.ExecContext(ctx, "DELETE FROM settings WHERE key = ?", apiKeySetting)
		return err
	}
	if !apiKeyRe.MatchString(key) {
		return InputError("Das sieht nicht wie ein API-Schlüssel aus.")
	}
	sealed := s.box.Seal([]byte(key), crypto.AAD("settings", apiKeySetting, 1))
	_, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)", apiKeySetting, sealed)
	return err
}

func (s *Service) apiKey(ctx context.Context) (string, error) {
	var sealed []byte
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", apiKeySetting).Scan(&sealed)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	plain, err := s.box.Open(sealed, crypto.AAD("settings", apiKeySetting, 1))
	return string(plain), err
}

// HasAPIKey reports whether a key is stored. The key itself is never shown.
func (s *Service) HasAPIKey(ctx context.Context) (bool, error) {
	key, err := s.apiKey(ctx)
	return key != "", err
}

// CheckSecurity queues a check, unless one is already waiting.
func (s *Service) CheckSecurity(ctx context.Context) (int64, error) {
	pending, err := s.queue.Pending(ctx, SecurityJob)
	if err != nil {
		return 0, err
	}
	if pending {
		return 0, ErrBusy
	}
	return s.queue.Enqueue(ctx, SecurityJob, nil)
}

// hardening reads the settings of one site that can be switched off.
func (s *Service) hardening(ctx context.Context, site Site) error {
	on := func(name string) bool {
		out, err := s.wp(ctx, site, "", "config", "get", name, "--skip-plugins", "--skip-themes")
		value := strings.TrimSpace(out)
		return err == nil && (value == "1" || value == "true")
	}
	_, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO hardening (site_id, no_file_edit, no_web_cron, checked_at) VALUES (?, ?, ?, ?)",
		site.ID, on("DISALLOW_FILE_EDIT"), on("DISABLE_WP_CRON"), time.Now().Unix())
	return err
}

// Harden locks the file editor and moves WP-Cron to the panel. Protected copies
// stay without cron.
func (s *Service) Harden(ctx context.Context, id int64) error {
	site, err := s.idle(ctx, id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, wpTimeout)
	defer cancel()
	for _, name := range []string{"DISALLOW_FILE_EDIT", "DISABLE_WP_CRON"} {
		if err := s.quietWP(ctx, site, "config", "set", name, "true", "--raw"); err != nil {
			return err
		}
	}
	if site.AuthHash == "" {
		if _, err := s.db.ExecContext(ctx, "UPDATE sites SET system_cron = 1 WHERE id = ?", id); err != nil {
			return err
		}
	}
	return s.hardening(ctx, site)
}

// checkSecurity reads the hardening state and matches the inventory with the feed.
func (s *Service) checkSecurity(ctx context.Context, r *jobs.Run) error {
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	if err := r.Step(ctx, "Härtung der Sites lesen", 10*time.Minute, func(ctx context.Context) error {
		for _, site := range all {
			if site.Status == Active {
				if err := s.hardening(ctx, site); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		return err
	}
	key, err := s.apiKey(ctx)
	if err != nil {
		return err
	}
	if key == "" {
		r.Note("Kein Wordfence-API-Schlüssel hinterlegt, die Lücken-Prüfung entfällt.")
		return nil
	}
	file := filepath.Join(s.DataDir, "wordfence.json")
	if err := r.Step(ctx, "Wordfence-Feed laden", 10*time.Minute, func(ctx context.Context) error {
		return s.Feed(ctx, key, file)
	}); err != nil {
		return err
	}
	return r.Step(ctx, "Versionen abgleichen", 10*time.Minute, func(ctx context.Context) error {
		return s.matchFeed(ctx, file)
	})
}

func (s *Service) matchFeed(ctx context.Context, file string) error {
	items, err := s.Items(ctx)
	if err != nil {
		return err
	}
	installed := map[security.Package][]string{}
	for _, i := range items {
		p := security.Package{Kind: i.Kind, Slug: i.Slug}
		known := false
		for _, v := range installed[p] {
			known = known || v == i.Version
		}
		if !known {
			installed[p] = append(installed[p], i.Version)
		}
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	found, err := security.Match(f, installed)
	if err != nil {
		os.Remove(file) // fetch again next time
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM vulns"); err != nil {
		return err
	}
	for _, v := range found {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO vulns (kind, slug, version, fixed_in, title, rating, score, url, notice, checked_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			v.Kind, v.Slug, v.Version, v.FixedIn, v.Title, v.Rating, v.Score, v.URL, v.Notice, time.Now().Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Vulnerability is one finding on one site.
type Vulnerability struct {
	security.Finding
	SiteID int64
	Domain string
	Update bool // an update is offered on the page "Updates"
}

// Key identifies the package on the page "Updates".
func (v Vulnerability) Key() string { return v.Kind + "|" + v.Slug }

// Vulnerabilities returns the findings that still match what is installed.
func (s *Service) Vulnerabilities(ctx context.Context) ([]Vulnerability, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT i.site_id, s.domain, v.kind, v.slug, v.version, v.fixed_in, v.title, v.rating, v.score, v.url, v.notice, i.new_version != ''
		 FROM vulns v
		 JOIN inventory i ON i.kind = v.kind AND i.slug = v.slug AND i.version = v.version
		 JOIN sites s ON s.id = i.site_id
		 ORDER BY v.score DESC, s.domain, v.slug`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Vulnerability
	for rows.Next() {
		var v Vulnerability
		if err := rows.Scan(&v.SiteID, &v.Domain, &v.Kind, &v.Slug, &v.Version, &v.FixedIn, &v.Title, &v.Rating, &v.Score,
			&v.URL, &v.Notice, &v.Update); err != nil {
			return nil, err
		}
		all = append(all, v)
	}
	return all, rows.Err()
}

// Hardening is the state of one site.
type Hardening struct {
	SiteID                int64
	Domain                string
	NoFileEdit, NoWebCron bool
	Checked               time.Time
}

// HardeningState returns the state of the last check.
func (s *Service) HardeningState(ctx context.Context) ([]Hardening, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT h.site_id, s.domain, h.no_file_edit, h.no_web_cron, h.checked_at FROM hardening h
		 JOIN sites s ON s.id = h.site_id ORDER BY s.domain`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Hardening
	for rows.Next() {
		var h Hardening
		var at int64
		if err := rows.Scan(&h.SiteID, &h.Domain, &h.NoFileEdit, &h.NoWebCron, &at); err != nil {
			return nil, err
		}
		h.Checked = time.Unix(at, 0)
		all = append(all, h)
	}
	return all, rows.Err()
}
