package sites

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/backup"
	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
)

// Backup job kinds.
const (
	BackupJob    = "site-backup"
	BackupAllJob = "backup-all"
	RestoreJob   = "site-restore"
)

// Backup kinds, stored as restic tag "kind:<value>".
const (
	Daily      = "daily"
	Manual     = "manual"
	PreRestore = "pre-restore"
	Final      = "final"
)

const keepDeleted = 30 * 24 * time.Hour

// ErrNoBackups is returned when no backup target is configured.
var ErrNoBackups = errors.New("no backup target configured")

// Backup is one snapshot of a site.
type Backup struct {
	ID       int64
	SiteID   int64
	Domain   string
	Snapshot string
	Kind     string
	Size     int64
	Created  time.Time
}

// SizeText is the size of the backed up data for the UI.
func (b Backup) SizeText() string {
	if b.Size >= 1<<30 {
		return strings.Replace(fmt.Sprintf("%.1f GB", float64(b.Size)/(1<<30)), ".", ",", 1)
	}
	return strconv.FormatInt(max(1, b.Size>>20), 10) + " MB"
}

// BackupsEnabled reports whether a backup target is configured.
func (s *Service) BackupsEnabled() bool { return s.Restic != nil }

// Backups returns the newest backups first; site 0 means all sites.
func (s *Service) Backups(ctx context.Context, site int64) ([]Backup, error) {
	rows, err := s.db.QueryContext(ctx,
		`SELECT b.id, b.site_id, s.domain, b.snapshot_id, b.kind, b.size, b.created_at
		 FROM backups b JOIN sites s ON s.id = b.site_id
		 WHERE ? IN (0, b.site_id) ORDER BY b.created_at DESC, b.id DESC LIMIT 200`, site)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var list []Backup
	for rows.Next() {
		var b Backup
		var created int64
		if err := rows.Scan(&b.ID, &b.SiteID, &b.Domain, &b.Snapshot, &b.Kind, &b.Size, &created); err != nil {
			return nil, err
		}
		b.Created = time.Unix(created, 0)
		list = append(list, b)
	}
	return list, rows.Err()
}

// Backup returns one backup of the site.
func (s *Service) Backup(ctx context.Context, site, id int64) (Backup, error) {
	b := Backup{ID: id, SiteID: site}
	var created int64
	err := s.db.QueryRowContext(ctx, "SELECT snapshot_id, kind, size, created_at FROM backups WHERE id = ? AND site_id = ?", id, site).
		Scan(&b.Snapshot, &b.Kind, &b.Size, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return Backup{}, ErrNotFound
	}
	b.Created = time.Unix(created, 0)
	return b, err
}

// BackupNow queues a manual backup of one site.
func (s *Service) BackupNow(ctx context.Context, id int64) (int64, error) {
	if !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	return s.queueFor(ctx, BackupJob, params{Site: id})
}

// Restore queues the restore of a backup.
func (s *Service) Restore(ctx context.Context, site, backupID int64) (int64, error) {
	if !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	if _, err := s.Backup(ctx, site, backupID); err != nil {
		return 0, err
	}
	return s.queueFor(ctx, RestoreJob, params{Site: site, Backup: backupID})
}

// BackupAll queues the backup of all sites and of the panel.
func (s *Service) BackupAll(ctx context.Context) (int64, error) {
	if !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	pending, err := s.queue.Pending(ctx, BackupAllJob)
	if err != nil {
		return 0, err
	}
	if pending {
		return 0, ErrBusy
	}
	return s.queue.Enqueue(ctx, BackupAllJob, nil)
}

func (s *Service) dumpDir() (string, error) {
	dir := filepath.Join(s.DataDir, "dumps")
	return dir, os.MkdirAll(dir, 0o700)
}

// dump writes the site database into a file only root can read.
func (s *Service) dump(ctx context.Context, site Site, file string) error {
	f, err := os.OpenFile(file, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	err = s.maria.Dump(ctx, site.database(), f)
	return errors.Join(err, f.Close())
}

// snapshot dumps the database and backs it up together with the files.
func (s *Service) snapshot(ctx context.Context, site Site, kind string) (Backup, error) {
	out, err := s.Docker.Run(ctx, docker.Cmd{Args: []string{"volume", "inspect", "--format", "{{.Mountpoint}}", site.volume()}})
	if err != nil {
		return Backup{}, err
	}
	volume := strings.TrimSpace(out)
	if volume == "" {
		return Backup{}, errors.New("volume has no mountpoint")
	}
	dir, err := s.dumpDir()
	if err != nil {
		return Backup{}, err
	}
	file := filepath.Join(dir, site.Slug+".sql")
	defer os.Remove(file)
	if err := s.dump(ctx, site, file); err != nil {
		return Backup{}, err
	}
	result, err := backup.Create(ctx, s.Restic, []string{"site:" + site.Slug, "kind:" + kind}, volume, file)
	if err != nil {
		return Backup{}, err
	}
	b := Backup{SiteID: site.ID, Snapshot: result.ID, Kind: kind, Size: result.Bytes, Created: time.Now()}
	res, err := s.db.ExecContext(ctx, "INSERT INTO backups (site_id, snapshot_id, kind, size, created_at) VALUES (?, ?, ?, ?, ?)",
		b.SiteID, b.Snapshot, b.Kind, b.Size, b.Created.Unix())
	if err != nil {
		return Backup{}, err
	}
	b.ID, err = res.LastInsertId()
	return b, err
}

// backupStep runs a backup as a job step and remembers a failure at the site.
func (s *Service) backupStep(ctx context.Context, r *jobs.Run, site Site, kind string) (Backup, error) {
	var b Backup
	err := r.Step(ctx, "Backup von "+site.Domain, time.Hour, func(ctx context.Context) (err error) {
		b, err = s.snapshot(ctx, site, kind)
		return err
	})
	message := ""
	if err != nil {
		message = err.Error()
	}
	_, dbErr := s.db.ExecContext(context.WithoutCancel(ctx), "UPDATE sites SET backup_error = ? WHERE id = ?", message, site.ID)
	return b, errors.Join(err, dbErr)
}

func (s *Service) backupSite(ctx context.Context, r *jobs.Run, site Site, _ params) error {
	_, err := s.backupStep(ctx, r, site, Manual)
	return err
}

// panelSnapshot saves a consistent copy of the panel database and its files.
// The master key and the restic password are deliberately not part of it.
func (s *Service) panelSnapshot(ctx context.Context) error {
	dir, err := s.dumpDir()
	if err != nil {
		return err
	}
	file := filepath.Join(dir, "panel.db")
	if err := os.Remove(file); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	defer os.Remove(file)
	if _, err := s.db.ExecContext(ctx, "VACUUM INTO ?", file); err != nil {
		return err
	}
	paths := []string{file}
	for _, p := range []string{filepath.Join(s.DataDir, "certs"), filepath.Join(s.DataDir, "packages"), s.EnvFile} {
		if _, err := os.Stat(p); err == nil {
			paths = append(paths, p)
		}
	}
	_, err = backup.Create(ctx, s.Restic, []string{"panel", "kind:" + Daily}, paths...)
	return err
}

// backupAll is the nightly job. One failing site does not stop the others.
func (s *Service) backupAll(ctx context.Context, r *jobs.Run) error {
	if !s.BackupsEnabled() {
		r.Note("Kein Backup-Ziel eingerichtet, nichts zu tun.")
		return nil
	}
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	var failed []string
	for _, site := range all {
		if site.Status != Active || site.Parent != 0 {
			continue // staging is a copy of a site that is backed up
		}
		if _, err := s.backupStep(ctx, r, site, Daily); err != nil {
			r.Note(err.Error())
			failed = append(failed, site.Domain)
		}
	}
	// A new server before "wpp restore" has no sites. Its empty panel must not
	// become the newest panel backup.
	if len(all) == 0 {
		r.Note("Noch keine Sites, das Panel wird nicht gesichert.")
	} else if err := r.Step(ctx, "Panel sichern", 30*time.Minute, s.panelSnapshot); err != nil {
		r.Note(err.Error())
		failed = append(failed, "Panel")
	}
	if time.Now().Weekday() == time.Sunday {
		if err := r.Step(ctx, "Alte Backups entfernen", 2*time.Hour, s.prune); err != nil {
			r.Note(err.Error())
			failed = append(failed, "Aufräumen")
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("Backup fehlgeschlagen für: %s", strings.Join(failed, ", "))
	}
	return nil
}

// prune applies the retention rules. Snapshots of sites deleted in this panel
// go after 30 days; snapshots the panel knows nothing about are never touched.
func (s *Service) prune(ctx context.Context) error {
	cutoff := time.Now().Add(-keepDeleted).Unix()
	rows, err := s.db.QueryContext(ctx,
		"SELECT slug FROM deleted_sites WHERE deleted_at < ? AND slug NOT IN (SELECT slug FROM sites)", cutoff)
	if err != nil {
		return err
	}
	defer rows.Close()
	var tags []string
	for rows.Next() {
		var slug string
		if err := rows.Scan(&slug); err != nil {
			return err
		}
		tags = append(tags, "site:"+slug)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(tags) > 0 {
		all, err := backup.List(ctx, s.Restic)
		if err != nil {
			return err
		}
		var ids []string
		for _, snap := range all {
			if slices.ContainsFunc(tags, func(t string) bool { return slices.Contains(snap.Tags, t) }) {
				ids = append(ids, snap.ID)
			}
		}
		if len(ids) > 0 {
			if err := backup.Forget(ctx, s.Restic, ids); err != nil {
				return err
			}
		}
	}
	keep, err := s.Preferences(ctx)
	if err != nil {
		return err
	}
	if err := backup.Retain(ctx, s.Restic, keep.KeepDaily, keep.KeepWeekly, keep.KeepMonthly); err != nil {
		return err
	}
	return s.forgetRows(ctx)
}

// forgetRows drops database rows whose snapshot no longer exists.
func (s *Service) forgetRows(ctx context.Context) error {
	all, err := backup.List(ctx, s.Restic)
	if err != nil {
		return err
	}
	rows, err := s.db.QueryContext(ctx, "SELECT id, snapshot_id FROM backups")
	if err != nil {
		return err
	}
	defer rows.Close()
	var gone []int64
	for rows.Next() {
		var id int64
		var snap string
		if err := rows.Scan(&id, &snap); err != nil {
			return err
		}
		if !slices.ContainsFunc(all, func(a backup.Snapshot) bool { return strings.HasPrefix(a.ID, snap) }) {
			gone = append(gone, id)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range gone {
		if _, err := s.db.ExecContext(ctx, "DELETE FROM backups WHERE id = ?", id); err != nil {
			return err
		}
	}
	return nil
}

// apply puts files and database of a snapshot back into the site. The container
// must be stopped.
func (s *Service) apply(ctx context.Context, site Site, snapshot string) error {
	found, err := backup.List(ctx, s.Restic, snapshot)
	if err != nil {
		return err
	}
	if len(found) != 1 || !slices.Contains(found[0].Tags, "site:"+site.Slug) {
		return errors.New("der Snapshot gehört nicht zu dieser Site")
	}
	var volume, dump string
	for _, p := range found[0].Paths {
		switch {
		case path.Base(p) == "_data" && path.Base(path.Dir(p)) == site.volume():
			volume = p
		case path.Base(p) == site.Slug+".sql":
			dump = p
		}
	}
	if volume == "" || dump == "" {
		return errors.New("der Snapshot enthält nicht Dateien und Datenbank")
	}

	if err := os.MkdirAll(filepath.Join(s.DataDir, "restore"), 0o700); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp(filepath.Join(s.DataDir, "restore"), site.Slug+"-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := backup.Restore(ctx, s.Restic, snapshot, tmp); err != nil {
		return err
	}
	files, sqlFile := filepath.Join(tmp, filepath.FromSlash(volume)), filepath.Join(tmp, filepath.FromSlash(dump))

	// Files are copied inside a throwaway container: they are untrusted and may
	// contain symlinks that must not be followed on the host.
	_, err = s.Docker.Run(ctx, docker.Cmd{Timeout: 30 * time.Minute, Args: []string{
		"run", "--rm", "--pull", "never", "--network", "none",
		"-v", files + ":/src:ro", "-v", site.volume() + ":/dst",
		"--entrypoint", "rsync", "wpp-wordpress:php" + site.PHPVersion,
		"-a", "--delete", "--numeric-ids", "/src/", "/dst/"}})
	if err != nil {
		return err
	}

	info, err := os.Lstat(sqlFile)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("der Datenbank-Dump ist keine normale Datei")
	}
	f, err := os.Open(sqlFile)
	if err != nil {
		return err
	}
	defer f.Close()
	return s.importDatabase(ctx, site, f)
}

func (s *Service) importDatabase(ctx context.Context, site Site, dump io.Reader) error {
	password, err := s.dbPassword(ctx, site)
	if err != nil {
		return err
	}
	if err := s.maria.Empty(ctx, site.database()); err != nil {
		return err
	}
	// As the site user, so a manipulated dump cannot reach other databases.
	return s.maria.Import(ctx, site.database(), site.dbUser(), password, dump)
}

// CheckSite asks the site directly on its local port for the start page.
func CheckSite(ctx context.Context, domain string, port int) error {
	for _, p := range []string{"/", "/wp-login.php"} {
		if err := checkPage(ctx, domain, port, p); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
	}
	return nil
}

func checkPage(ctx context.Context, domain string, port int, page string) error {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var last error
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://127.0.0.1:"+strconv.Itoa(port)+page, nil)
		if err != nil {
			return err
		}
		req.Host = domain
		req.Header.Set("X-Forwarded-Proto", "https")
		res, err := client.Do(req)
		if err == nil {
			body, readErr := io.ReadAll(io.LimitReader(res.Body, 1<<20))
			res.Body.Close()
			switch {
			case readErr != nil:
				last = readErr
			case res.StatusCode >= 500 || strings.Contains(string(body), "Error establishing a database connection") ||
				strings.Contains(string(body), "<b>Fatal error</b>"):
				last = fmt.Errorf("Status %d", res.StatusCode)
			default:
				return nil
			}
		} else {
			last = err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("die Site antwortet nicht richtig: %v", last)
		case <-time.After(3 * time.Second):
		}
	}
}

// replace stops the site, applies the snapshot, starts it and checks it.
func (s *Service) replace(ctx context.Context, r *jobs.Run, site Site, snapshot string) error {
	if err := r.Step(ctx, "Container anhalten", time.Minute, func(ctx context.Context) error {
		return s.run(ctx, "stop", site.container())
	}); err != nil {
		return err
	}
	err := r.Step(ctx, "Dateien und Datenbank zurückspielen", time.Hour, func(ctx context.Context) error {
		return s.apply(ctx, site, snapshot)
	})
	// Start the container again even after a failure.
	start := r.Step(context.WithoutCancel(ctx), "Container starten", time.Minute, func(ctx context.Context) error {
		return s.run(ctx, "start", site.container())
	})
	if err := errors.Join(err, start); err != nil {
		return err
	}
	return r.Step(ctx, "Site prüfen", time.Minute, func(ctx context.Context) error {
		return s.CheckSite(ctx, site.Domain, site.Port)
	})
}

func (s *Service) restore(ctx context.Context, r *jobs.Run, site Site, p params) error {
	wanted, err := s.Backup(ctx, site.ID, p.Backup)
	if err != nil {
		return err
	}
	safety, err := s.backupStep(ctx, r, site, PreRestore)
	if err != nil {
		return err // without a safety copy nothing is overwritten
	}
	err = s.replace(ctx, r, site, wanted.Snapshot)
	if err == nil {
		_, err = s.db.ExecContext(ctx, "UPDATE sites SET update_backup = 0 WHERE id = ?", site.ID)
		return err
	}
	r.Note("Wiederherstellung fehlgeschlagen, der vorherige Stand wird zurückgespielt: " + err.Error())
	if undo := s.replace(context.WithoutCancel(ctx), r, site, safety.Snapshot); undo != nil {
		_ = s.setStatus(context.WithoutCancel(ctx), site.ID, Failed)
		return fmt.Errorf("%w. Auch das Zurückspielen schlug fehl (%v). Sicherungs-Snapshot: %s", err, undo, safety.Snapshot)
	}
	return fmt.Errorf("%w. Der vorherige Stand wurde wiederhergestellt", err)
}
