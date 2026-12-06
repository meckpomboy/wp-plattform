package sites

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Todo is one entry of the list on the start page.
type Todo struct {
	Class, Label, Text, Link string
}

// Overview are the numbers of the start page.
type Overview struct {
	Total, Running, Failed int
	Updates, UpdateSites   int
	Vulns, Critical        int
	HasAPIKey              bool
	LastBackup             time.Time
	BackupErrors           int
	Certs                  int
	Todos                  []Todo // most urgent first
}

// Counts returns the number of open updates and known vulnerabilities.
func (s *Service) Counts(ctx context.Context) (updates, vulns int, err error) {
	if err = s.db.QueryRowContext(ctx, "SELECT count(*) FROM inventory WHERE new_version <> ''").Scan(&updates); err != nil {
		return 0, 0, err
	}
	list, err := s.Vulnerabilities(ctx)
	return updates, len(list), err
}

// Overview collects the numbers and open points of all sites.
func (s *Service) Overview(ctx context.Context, all []Site) (*Overview, error) {
	o := &Overview{Total: len(all)}
	vulns, err := s.Vulnerabilities(ctx)
	if err != nil {
		return nil, err
	}
	o.Vulns = len(vulns)
	var urgent, warnings []Todo
	for _, v := range vulns {
		if strings.EqualFold(v.Rating, "critical") {
			o.Critical++
			urgent = append(urgent, Todo{"bad", "Kritisch", fmt.Sprintf("Bekannte Lücke in %s auf %s", v.Slug, v.Domain), "/sicherheit"})
		}
	}
	if other := o.Vulns - o.Critical; other > 0 {
		warnings = append(warnings, Todo{"warn", "Lücken", fmt.Sprintf("Weitere bekannte Lücken: %d", other), "/sicherheit"})
	}
	for _, site := range all {
		link := fmt.Sprintf("/sites/%d", site.ID)
		switch site.Status {
		case Active:
			o.Running++
		case Failed:
			o.Failed++
			urgent = append(urgent, Todo{"bad", "Fehler", site.Domain + ": eine Aufgabe ist fehlgeschlagen", link})
		}
		if site.UpdateBackup != 0 {
			urgent = append(urgent, Todo{"bad", "Update", site.Domain + " hat nach einem Update nicht richtig geantwortet", link})
		}
		if site.BackupError != "" {
			o.BackupErrors++
			warnings = append(warnings, Todo{"warn", "Backup", "Letztes Backup von " + site.Domain + " fehlgeschlagen", link})
		}
	}
	certs, err := s.Certificates(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range certs {
		if c.Warning == "" && c.Error == "" {
			continue
		}
		o.Certs++
		text := "Zertifikat für " + c.Domain + " prüfen"
		if c.Warning != "" {
			text = "Zertifikat für " + c.Domain + " " + c.Warning
		}
		warnings = append(warnings, Todo{"warn", "Zertifikat", text, "/ssl"})
	}
	if err := s.db.QueryRowContext(ctx,
		"SELECT count(*), count(DISTINCT site_id) FROM inventory WHERE new_version <> ''").Scan(&o.Updates, &o.UpdateSites); err != nil {
		return nil, err
	}
	if o.Updates > 0 {
		warnings = append(warnings, Todo{"warn", "Updates", fmt.Sprintf("Offene Updates: %d (Sites: %d)", o.Updates, o.UpdateSites), "/updates"})
	}
	var last int64
	if err := s.db.QueryRowContext(ctx, "SELECT coalesce(max(created_at), 0) FROM backups").Scan(&last); err != nil {
		return nil, err
	}
	if last > 0 {
		o.LastBackup = time.Unix(last, 0)
	}
	if o.HasAPIKey, err = s.HasAPIKey(ctx); err != nil {
		return nil, err
	}
	o.Todos = append(urgent, warnings...)
	return o, nil
}

// CertUntil returns the end of the certificate of a domain as last read.
func (s *Service) CertUntil(ctx context.Context, domain string) time.Time {
	var notAfter int64
	if err := s.db.QueryRowContext(ctx, "SELECT not_after FROM certs WHERE domain = ?", domain).Scan(&notAfter); err != nil || notAfter <= 0 {
		return time.Time{}
	}
	return time.Unix(notAfter, 0)
}
