package sites

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// Site states.
const (
	Creating = "creating"
	Active   = "active"
	Deleting = "deleting"
	Failed   = "failed"
)

const firstPort, lastPort = 18000, 18999

// PHPVersions are the images that install.sh builds; the first is the default.
var PHPVersions = []string{"8.4", "8.3"}

var (
	// ErrNotFound is returned for unknown site ids.
	ErrNotFound = errors.New("site not found")

	domainRe = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$`)
	slugRe   = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,38}[a-z0-9])?$`)
	userRe   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,59}$`)
)

// InputError is a message for the user about a rejected form value.
type InputError string

func (e InputError) Error() string { return string(e) }

// Input is the data of the "new site" form.
type Input struct {
	Domain     string
	WWW        bool
	Title      string
	AdminUser  string
	AdminEmail string
	MemLimit   int
	PHPVersion string
	TemplateID int64 // 0: plain WordPress
}

// Site is one managed WordPress installation.
type Site struct {
	ID int64
	Input
	Slug         string
	Port         int
	Status       string
	CertError    string
	BackupError  string
	UpdateBackup int64 // offered after a failed check, 0 if none
	JobID        int64
	SystemCron   bool
	Redis        bool   // own Redis container for the object cache
	Mailpit      bool   // shared mail catcher is connected to the network
	FAQBot       bool   // FAQ bot plugin is installed
	Parent       int64  // live site of a staging copy, 0 otherwise
	AuthHash     string // Basic-Auth of a staging copy
}

// Names of the resources belonging to a site.
func (s Site) container() string { return "wp-" + s.Slug }
func (s Site) volume() string    { return "wp-" + s.Slug }
func (s Site) network() string   { return "net-" + s.Slug }
func (s Site) database() string  { return "wp_" + strings.ReplaceAll(s.Slug, "-", "_") }
func (s Site) dbUser() string    { return "u_" + strings.ReplaceAll(s.Slug, "-", "_") }

// NormalizeDomain returns the lower case punycode form without trailing dot.
func NormalizeDomain(raw string) (string, error) {
	d, err := idna.Lookup.ToASCII(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if err != nil || len(d) > 245 || !domainRe.MatchString(d) {
		return "", InputError("Bitte eine gültige Domain ohne https:// eingeben, zum Beispiel beispiel.de.")
	}
	return d, nil
}

func (in *Input) validate() error {
	var err error
	if in.Domain, err = NormalizeDomain(in.Domain); err != nil {
		return err
	}
	if strings.HasPrefix(in.Domain, "www.") && in.WWW {
		return InputError("Bitte die Domain ohne www eingeben.")
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 100 || strings.ContainsFunc(in.Title, unicode.IsControl) {
		return InputError("Der Titel braucht 1 bis 100 Zeichen.")
	}
	if !userRe.MatchString(in.AdminUser) {
		return InputError("Admin-Benutzer: 1 bis 60 Zeichen aus Buchstaben, Ziffern, Punkt, Binde- und Unterstrich.")
	}
	if a, err := mail.ParseAddress(in.AdminEmail); err != nil || a.Address != in.AdminEmail || len(in.AdminEmail) > 100 {
		return InputError("Bitte eine gültige E-Mail-Adresse eingeben.")
	}
	if in.MemLimit < 128 || in.MemLimit > 4096 {
		return InputError("Das Speicherlimit liegt zwischen 128 und 4096 MB.")
	}
	if !slices.Contains(PHPVersions, in.PHPVersion) {
		return InputError("Unbekannte PHP-Version.")
	}
	return nil
}

// slugBase derives the technical name from the domain, leaving room for a counter.
func slugBase(domain string) string {
	s := strings.ReplaceAll(domain, ".", "-")
	if len(s) > 32 {
		s = s[:32]
	}
	s = strings.Trim(s, "-")
	if strings.HasSuffix(s, "-stg") { // reserved for staging
		s += "-1"
	}
	return s
}

// insert stores a new site with a free slug and port. The transaction makes both unique.
func insert(ctx context.Context, db *sql.DB, adminDomain string, in Input, now time.Time) (Site, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return Site{}, err
	}
	defer tx.Rollback()

	all, err := query(ctx, tx, "")
	if err != nil {
		return Site{}, err
	}
	names := func(domain string) []string { return []string{domain, "www." + domain, "staging." + domain} }
	taken := map[string]bool{adminDomain: true, "db." + adminDomain: true}
	slugs, ports := map[string]bool{}, map[int]bool{}
	for _, s := range all {
		for _, n := range names(s.Domain) {
			taken[n] = true
		}
		slugs[s.Slug], ports[s.Port] = true, true
	}
	if slices.ContainsFunc(names(in.Domain), func(n string) bool { return taken[n] }) {
		return Site{}, InputError("Diese Domain ist bereits vergeben.")
	}

	s := Site{Input: in, Slug: slugBase(in.Domain), Port: firstPort, Status: Creating}
	for i := 2; slugs[s.Slug]; i++ {
		s.Slug = slugBase(in.Domain) + "-" + strconv.Itoa(i)
	}
	for ports[s.Port] {
		s.Port++
	}
	if !slugRe.MatchString(s.Slug) || s.Port > lastPort {
		return Site{}, fmt.Errorf("no valid slug or free port for %q", in.Domain)
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO sites (slug, domain, www, title, port, status, admin_user, admin_email, db_pass_enc, mem_limit, php_version, created_at, template_id)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, x'', ?, ?, ?, ?)`,
		s.Slug, s.Domain, s.WWW, s.Title, s.Port, s.Status, s.AdminUser, s.AdminEmail, s.MemLimit, s.PHPVersion, now.Unix(), s.TemplateID)
	if err != nil {
		return Site{}, err
	}
	if s.ID, err = res.LastInsertId(); err != nil {
		return Site{}, err
	}
	return s, tx.Commit()
}

type querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// query selects sites; where is a constant SQL clause.
func query(ctx context.Context, q querier, where string, args ...any) ([]Site, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, slug, domain, www, title, port, status, admin_user, admin_email, mem_limit, php_version, cert_error, job_id, backup_error, update_backup, template_id, system_cron, parent_id, auth_hash, redis, mailpit, faqbot
		 FROM sites `+where+` ORDER BY domain`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Site
	for rows.Next() {
		var s Site
		if err := rows.Scan(&s.ID, &s.Slug, &s.Domain, &s.WWW, &s.Title, &s.Port, &s.Status, &s.AdminUser,
			&s.AdminEmail, &s.MemLimit, &s.PHPVersion, &s.CertError, &s.JobID, &s.BackupError, &s.UpdateBackup, &s.TemplateID, &s.SystemCron, &s.Parent, &s.AuthHash, &s.Redis, &s.Mailpit, &s.FAQBot); err != nil {
			return nil, err
		}
		all = append(all, s)
	}
	return all, rows.Err()
}
