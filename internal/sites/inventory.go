package sites

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/packages"
)

// CheckUpdatesJob reads what is installed on all sites.
const CheckUpdatesJob = "check-updates"

const coreKind = "core"

// Item is one installed core, plugin or theme of one site.
type Item struct {
	SiteID              int64
	Domain              string
	Kind, Slug          string
	Version, NewVersion string // NewVersion is empty if up to date
}

// Key identifies the package across sites.
func (i Item) Key() string { return i.Kind + "|" + i.Slug }

// UpdateRow is one package with an update, over all sites.
type UpdateRow struct {
	Kind, Slug, NewVersion string
	Sites                  []Item
}

// Key identifies the row in the form.
func (u UpdateRow) Key() string { return u.Kind + "|" + u.Slug }

// newer compares dotted version numbers; text parts are compared as text.
func newer(a, b string) bool {
	split := func(v string) []string {
		return strings.FieldsFunc(v, func(c rune) bool { return c == '.' || c == '-' || c == '+' || c == '_' })
	}
	x, y := split(a), split(b)
	for i := range max(len(x), len(y)) {
		p, q := "0", "0"
		if i < len(x) {
			p = x[i]
		}
		if i < len(y) {
			q = y[i]
		}
		if p == q {
			continue
		}
		n, errN := strconv.Atoi(p)
		m, errM := strconv.Atoi(q)
		switch {
		case errN == nil && errM == nil:
			return n > m
		case errN == nil: // 1.0.1 is newer than 1.0.beta
			return true
		case errM == nil:
			return false
		}
		return p > q
	}
	return false
}

// ownPackages maps "kind|slug" to the uploaded package.
func (s *Service) ownPackages(ctx context.Context) (map[string]packages.Package, error) {
	all, err := s.Library.List(ctx)
	if err != nil {
		return nil, err
	}
	own := map[string]packages.Package{}
	for _, p := range all {
		if p.Source == packages.Zip {
			own[p.Kind+"|"+p.Slug] = p
		}
	}
	return own, nil
}

// refresh reads the installed software of one site into the inventory. For own
// packages only the version in the library counts.
func (s *Service) refresh(ctx context.Context, site Site) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	sw, err := s.Software(ctx, site)
	if err != nil {
		return err
	}
	own, err := s.ownPackages(ctx)
	if err != nil {
		return err
	}
	items := []Item{{Kind: coreKind, Slug: "wordpress", Version: sw.Core, NewVersion: sw.CoreUpdate}}
	for kind, list := range map[string][]Extension{packages.Plugin: sw.Plugins, packages.Theme: sw.Themes} {
		for _, e := range list {
			item := Item{Kind: kind, Slug: e.Name, Version: e.Version}
			if p, ok := own[item.Key()]; ok {
				if newer(p.Version, e.Version) {
					item.NewVersion = p.Version
				}
			} else if e.HasUpdate() {
				item.NewVersion = e.UpdateVersion
			}
			items = append(items, item)
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM inventory WHERE site_id = ?", site.ID); err != nil {
		return err
	}
	for _, i := range items {
		if _, err := tx.ExecContext(ctx,
			"INSERT OR REPLACE INTO inventory (site_id, kind, slug, version, new_version, checked_at) VALUES (?, ?, ?, ?, ?, ?)",
			site.ID, i.Kind, i.Slug, i.Version, i.NewVersion, time.Now().Unix()); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Service) checkUpdates(ctx context.Context, r *jobs.Run) error {
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	var failed []string
	for _, site := range all {
		if site.Status != Active {
			continue
		}
		if err := r.Step(ctx, "Stand von "+site.Domain+" lesen", 3*time.Minute, func(ctx context.Context) error {
			return s.refresh(ctx, site)
		}); err != nil {
			r.Note(err.Error())
			failed = append(failed, site.Domain)
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("nicht gelesen: %s", strings.Join(failed, ", "))
	}
	return nil
}

// CheckUpdates queues a check, unless one is already waiting.
func (s *Service) CheckUpdates(ctx context.Context) (int64, error) {
	pending, err := s.queue.Pending(ctx, CheckUpdatesJob)
	if err != nil {
		return 0, err
	}
	if pending {
		return 0, ErrBusy
	}
	return s.queue.Enqueue(ctx, CheckUpdatesJob, nil)
}

// Items returns the inventory of all sites.
func (s *Service) Items(ctx context.Context) ([]Item, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT i.site_id, s.domain, i.kind, i.slug, i.version, i.new_version FROM inventory i
		 JOIN sites s ON s.id = i.site_id ORDER BY i.kind, i.slug, s.domain`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var all []Item
	for rows.Next() {
		var i Item
		if err := rows.Scan(&i.SiteID, &i.Domain, &i.Kind, &i.Slug, &i.Version, &i.NewVersion); err != nil {
			return nil, err
		}
		all = append(all, i)
	}
	return all, rows.Err()
}

// Updates groups the available updates by package.
func (s *Service) Updates(ctx context.Context) ([]UpdateRow, error) {
	items, err := s.Items(ctx)
	if err != nil {
		return nil, err
	}
	var rows []UpdateRow
	for _, i := range items {
		if i.NewVersion == "" {
			continue
		}
		at := slices.IndexFunc(rows, func(u UpdateRow) bool { return u.Key() == i.Key() })
		if at < 0 {
			rows = append(rows, UpdateRow{Kind: i.Kind, Slug: i.Slug, NewVersion: i.NewVersion})
			at = len(rows) - 1
		}
		rows[at].Sites = append(rows[at].Sites, i)
	}
	return rows, nil
}

// StartUpdates queues one job per affected site for the selected packages.
// Only updates from the inventory are accepted. It returns the number of jobs.
func (s *Service) StartUpdates(ctx context.Context, keys []string) (int, error) {
	if !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	rows, err := s.Updates(ctx)
	if err != nil {
		return 0, err
	}
	bySite := map[int64][]string{}
	for _, row := range rows {
		if slices.Contains(keys, row.Key()) {
			for _, i := range row.Sites {
				bySite[i.SiteID] = append(bySite[i.SiteID], row.Key())
			}
		}
	}
	if len(bySite) == 0 {
		return 0, InputError("Bitte mindestens ein Update auswählen.")
	}
	started, skipped := 0, false
	for site, items := range bySite {
		_, err := s.idle(ctx, site)
		if err == nil {
			_, err = s.queueFor(ctx, UpdateJob, params{Site: site, Action: "batch", Items: items})
		}
		switch {
		case errors.Is(err, ErrBusy):
			skipped = true
		case err != nil:
			return started, err
		default:
			started++
		}
	}
	if skipped {
		return started, ErrBusy
	}
	return started, nil
}

// Install queues the installation of a library package on one site.
func (s *Service) Install(ctx context.Context, siteID, packageID int64, activate bool) (int64, error) {
	if !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	if _, err := s.Package(ctx, packageID); err != nil {
		return 0, err
	}
	if _, err := s.idle(ctx, siteID); err != nil {
		return 0, err
	}
	return s.queueFor(ctx, UpdateJob, params{Site: siteID, Action: "install", Package: packageID, Activate: activate})
}

// Package returns one library entry.
func (s *Service) Package(ctx context.Context, id int64) (packages.Package, error) {
	all, err := s.Library.List(ctx)
	if err != nil {
		return packages.Package{}, err
	}
	i := slices.IndexFunc(all, func(p packages.Package) bool { return p.ID == id })
	if i < 0 {
		return packages.Package{}, ErrNotFound
	}
	return all[i], nil
}

// updateItem updates one package named "kind|slug" on a site.
func (s *Service) updateItem(ctx context.Context, site Site, key string, own map[string]packages.Package) error {
	kind, slug, _ := strings.Cut(key, "|")
	switch {
	case kind == coreKind:
		if _, err := s.wp(ctx, site, "", "core", "update"); err != nil {
			return err
		}
		_, err := s.wp(ctx, site, "", "core", "update-db")
		return err
	case kind != packages.Plugin && kind != packages.Theme || !extensionRe.MatchString(slug):
		return fmt.Errorf("unbekanntes Paket %q", key)
	}
	if p, ok := own[key]; ok {
		_, err := s.installPackage(ctx, site, p, false) // --force keeps the activation state
		return err
	}
	_, err := s.wp(ctx, site, "", kind, "update", slug)
	return err
}
