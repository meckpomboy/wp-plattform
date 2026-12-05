package sites

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/meckpomboy/wp-plattform/internal/certs"
	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

// CheckCertsJob records the certificates of all domains.
const CheckCertsJob = "check-certs"

// DomainCert is one row of the SSL page.
type DomainCert struct {
	Domain   string
	SiteID   int64 // 0 for the admin domain
	Main     bool  // the site domain, which carries the actions
	Custom   bool
	Issuer   string
	NotAfter time.Time // zero: no certificate seen yet
	Error    string
	Warning  string
}

func (s *Service) certStore() certs.Store { return certs.Store{Dir: filepath.Join(s.DataDir, "certs")} }

// uses reports whether the domain is served with the certificate uploaded for base.
func (s *Service) uses(base, domain string) bool {
	leaf := s.certStore().Leaf(base)
	return leaf != nil && leaf.VerifyHostname(domain) == nil
}

func names(site Site) []string {
	if site.WWW {
		return []string{site.Domain, "www." + site.Domain}
	}
	return []string{site.Domain}
}

// ReadCert returns the certificate Caddy serves for the domain. Trust is not
// verified: uploaded certificates may come from a private CA.
func ReadCert(ctx context.Context, domain string) (*x509.Certificate, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	dialer := tls.Dialer{Config: &tls.Config{ServerName: domain, InsecureSkipVerify: true}}
	conn, err := dialer.DialContext(ctx, "tcp", "127.0.0.1:443")
	if err != nil {
		return nil, fmt.Errorf("kein Zertifikat für %s: %w", domain, err)
	}
	defer conn.Close()
	leaf := conn.(*tls.Conn).ConnectionState().PeerCertificates[0]
	return leaf, leaf.VerifyHostname(domain)
}

// caddyError returns the newest certificate error Caddy logged for the domain.
func (s *Service) caddyError(ctx context.Context, domain string) string {
	out, err := s.Docker.Run(ctx, docker.Cmd{Args: []string{"logs", "--since", "24h", "--tail", "3000", "caddy"}, WithStderr: true})
	if err != nil {
		return ""
	}
	return lastCertError(out, domain)
}

func lastCertError(log, domain string) string {
	found := ""
	sc := bufio.NewScanner(strings.NewReader(log))
	sc.Buffer(make([]byte, 64<<10), 1<<20)
	for sc.Scan() {
		var line struct {
			Level, Logger, Identifier, Error string
		}
		if json.Unmarshal(sc.Bytes(), &line) == nil && line.Level == "error" && strings.HasPrefix(line.Logger, "tls") &&
			line.Identifier == domain && line.Error != "" {
			found = line.Error
		}
	}
	found = strings.Map(func(c rune) rune {
		if unicode.IsControl(c) {
			return ' '
		}
		return c
	}, found)
	if len(found) > 300 {
		found = strings.ToValidUTF8(found[:300], "") + " …"
	}
	return found
}

// record reads the served certificate of a domain and stores the result.
func (s *Service) record(ctx context.Context, base, domain string, failure error) error {
	var issuer, message string
	var notBefore, notAfter int64
	leaf, err := s.ReadCert(ctx, domain)
	if err == nil {
		issuer, notBefore, notAfter = leaf.Issuer.CommonName, leaf.NotBefore.Unix(), leaf.NotAfter.Unix()
		if leaf.Issuer.CommonName == "" && len(leaf.Issuer.Organization) > 0 {
			issuer = leaf.Issuer.Organization[0]
		}
	}
	if failure = errors.Join(failure, err); failure != nil {
		message = failure.Error()
		if !s.uses(base, domain) {
			if reason := s.caddyError(ctx, domain); reason != "" {
				message = "Let's Encrypt: " + reason
			}
		}
	}
	_, err = s.db.ExecContext(context.WithoutCancel(ctx),
		`INSERT OR REPLACE INTO certs (domain, issuer, not_before, not_after, last_error, updated_at) VALUES (?, ?, ?, ?, ?, ?)`,
		domain, issuer, notBefore, notAfter, message, time.Now().Unix())
	return err
}

// certificate checks DNS, reloads Caddy, which retries the issuance, and records
// the result for every name of the site.
func (s *Service) certificate(ctx context.Context, r *jobs.Run, site Site) error {
	var problems []error
	for _, domain := range names(site) {
		custom := s.uses(site.Domain, domain)
		err := r.Step(ctx, "Zertifikat prüfen: "+domain, 100*time.Second, func(ctx context.Context) error {
			if !custom {
				if err := s.CheckDNS(ctx, s.Caddy.AdminDomain, []string{domain}); err != nil {
					return err
				}
			}
			if err := s.Sync(ctx); err != nil {
				return err
			}
			if custom {
				_, err := s.ReadCert(ctx, domain)
				return err
			}
			wait, cancel := context.WithTimeout(ctx, 80*time.Second)
			defer cancel()
			settings, err := s.caddySettings(ctx)
			if err != nil {
				return err
			}
			return s.CheckCert(wait, domain, settings.ACMEStaging)
		})
		if dbErr := s.record(context.WithoutCancel(ctx), site.Domain, domain, err); dbErr != nil {
			return dbErr
		}
		if err != nil {
			problems = append(problems, err)
		}
	}
	err := errors.Join(problems...)
	message := ""
	if err != nil {
		message = err.Error()
	}
	_, dbErr := s.db.ExecContext(context.WithoutCancel(ctx), "UPDATE sites SET cert_error = ? WHERE id = ?", message, site.ID)
	return errors.Join(err, dbErr)
}

// checkCerts only reads: it neither reloads Caddy nor requests anything.
func (s *Service) checkCerts(ctx context.Context, r *jobs.Run) error {
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	return r.Step(ctx, "Zertifikate lesen", 5*time.Minute, func(ctx context.Context) error {
		if err := s.record(ctx, s.Caddy.AdminDomain, s.Caddy.AdminDomain, nil); err != nil {
			return err
		}
		for _, site := range all {
			if site.Status != Active {
				continue
			}
			for _, domain := range names(site) {
				if err := s.record(ctx, site.Domain, domain, nil); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// CheckCerts queues a check, unless one is already waiting.
func (s *Service) CheckCerts(ctx context.Context) (int64, error) {
	pending, err := s.queue.Pending(ctx, CheckCertsJob)
	if err != nil {
		return 0, err
	}
	if pending {
		return 0, ErrBusy
	}
	return s.queue.Enqueue(ctx, CheckCertsJob, nil)
}

// expiryWarning: Let's Encrypt below a quarter of the lifetime, own certificates
// 30 days before the end.
func expiryWarning(custom bool, notBefore, notAfter, now time.Time) string {
	left := notAfter.Sub(now)
	switch {
	case left <= 0:
		return "abgelaufen"
	case custom && left < 30*24*time.Hour, !custom && left < notAfter.Sub(notBefore)/4:
		return fmt.Sprintf("läuft in %d Tagen ab", int(left.Hours()/24))
	}
	return ""
}

// Certificates returns the admin domain and all names of all sites.
func (s *Service) Certificates(ctx context.Context) ([]DomainCert, error) {
	all, err := s.List(ctx)
	if err != nil {
		return nil, err
	}
	rows := []DomainCert{{Domain: s.Caddy.AdminDomain}}
	base := []string{s.Caddy.AdminDomain}
	for _, site := range all {
		if site.Status != Active {
			continue
		}
		for _, domain := range names(site) {
			rows = append(rows, DomainCert{Domain: domain, SiteID: site.ID, Main: domain == site.Domain})
			base = append(base, site.Domain)
		}
	}
	for i := range rows {
		c := &rows[i]
		c.Custom = c.SiteID != 0 && s.uses(base[i], c.Domain)
		var notBefore, notAfter int64
		err := s.db.QueryRowContext(ctx, "SELECT issuer, not_before, not_after, last_error FROM certs WHERE domain = ?", c.Domain).
			Scan(&c.Issuer, &notBefore, &notAfter, &c.Error)
		if err == nil && notAfter > 0 {
			c.NotAfter = time.Unix(notAfter, 0)
			c.Warning = expiryWarning(c.Custom, time.Unix(notBefore, 0), c.NotAfter, time.Now())
		}
	}
	return rows, nil
}

// UploadCert stores an own certificate for a site and queues its activation.
func (s *Service) UploadCert(ctx context.Context, id int64, certificate, key, chain []byte) (int64, error) {
	site, err := s.idle(ctx, id)
	if err != nil {
		return 0, err
	}
	if err := s.certStore().Save(site.Domain, certificate, key, chain, time.Now()); err != nil {
		return 0, err
	}
	return s.RetryCert(ctx, id)
}

// RemoveCert returns a site to Let's Encrypt.
func (s *Service) RemoveCert(ctx context.Context, id int64) (int64, error) {
	site, err := s.idle(ctx, id)
	if err != nil {
		return 0, err
	}
	if err := s.certStore().Remove(site.Domain); err != nil {
		return 0, err
	}
	return s.RetryCert(ctx, id)
}

// forgetCert removes everything stored about the certificates of a deleted site.
func (s *Service) forgetCert(ctx context.Context, site Site) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM certs WHERE domain IN (?, ?)", site.Domain, "www."+site.Domain)
	return errors.Join(err, s.certStore().Remove(site.Domain))
}
