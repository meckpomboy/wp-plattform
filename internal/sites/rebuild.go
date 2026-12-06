package sites

// Rebuild of a whole server from the backups, in two parts: RecoverPanel puts
// the panel data back while the panel is stopped, then the job RebuildJob
// recreates the sites once it runs again.

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/backup"
	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/store"
)

// RebuildJob recreates the sites listed by RecoverPanel.
const RebuildJob = "panel-rebuild"

const rebuildKey = "rebuild.sites"

// ErrNotEmpty protects a panel that is already in use.
var ErrNotEmpty = errors.New("this panel already has sites; restore only on a new server")

// Recovered describes what RecoverPanel brought back.
type Recovered struct {
	Snapshot string
	Created  time.Time
	Sites    []string // to be rebuilt
	Dropped  []string // staging copies: they have no backup
}

// LatestPanelSnapshot returns the newest backup of the panel.
func LatestPanelSnapshot(ctx context.Context, r backup.Runner) (backup.Snapshot, error) {
	all, err := backup.List(ctx, r)
	if err != nil {
		return backup.Snapshot{}, err
	}
	var latest backup.Snapshot
	for _, snap := range all {
		if slices.Contains(snap.Tags, "panel") && snap.Time.After(latest.Time) {
			latest = snap
		}
	}
	if latest.ID == "" {
		return latest, errors.New("the backup target has no panel backup")
	}
	return latest, nil
}

// RecoverPanel restores database, certificates and packages of a panel backup
// into dataDir. The panel must not be running. Nothing is replaced unless the
// restored database fits the master key.
func RecoverPanel(ctx context.Context, r backup.Runner, box *crypto.Box, dataDir string, snap backup.Snapshot) (Recovered, error) {
	result := Recovered{Snapshot: snap.ID, Created: snap.Time}
	database := filepath.Join(dataDir, "panel.db")
	if err := mustHaveNoSites(ctx, database); err != nil {
		return result, err
	}

	if err := os.MkdirAll(filepath.Join(dataDir, "restore"), 0o700); err != nil {
		return result, err
	}
	// Below dataDir, so files can be moved and keep their permissions.
	tmp, err := os.MkdirTemp(filepath.Join(dataDir, "restore"), "panel-")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(tmp)
	if err := backup.Restore(ctx, r, snap.ID, tmp); err != nil {
		return result, err
	}
	restored := map[string]string{}
	for _, p := range snap.Paths {
		restored[path.Base(p)] = filepath.Join(tmp, filepath.FromSlash(p))
	}
	source := restored["panel.db"]
	if source == "" {
		return result, errors.New("the snapshot has no panel database")
	}
	if err := prepareDatabase(ctx, source, box, &result); err != nil {
		return result, err
	}

	for _, name := range []string{"certs", "packages"} {
		if restored[name] == "" {
			continue
		}
		if err := moveContent(restored[name], filepath.Join(dataDir, name)); err != nil {
			return result, err
		}
	}
	// Keep the database of the new server; a leftover journal would corrupt the restored one.
	if err := os.Rename(database, database+".before-restore"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return result, err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		if err := os.Remove(database + suffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return result, err
		}
	}
	return result, os.Rename(source, database)
}

func mustHaveNoSites(ctx context.Context, database string) error {
	if _, err := os.Stat(database); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	st, err := store.Open(database)
	if err != nil {
		return err
	}
	defer st.Close()
	var n int
	if err := st.DB.QueryRowContext(ctx, "SELECT count(*) FROM sites").Scan(&n); err != nil {
		return err
	}
	if n > 0 {
		return ErrNotEmpty
	}
	return nil
}

// prepareDatabase checks the key and removes what must not survive the old server.
func prepareDatabase(ctx context.Context, file string, box *crypto.Box, result *Recovered) error {
	st, err := store.Open(file)
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.CheckKey(box); err != nil {
		return err
	}
	all, err := query(ctx, st.DB, "")
	if err != nil {
		return err
	}
	tx, err := st.DB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	exec := func(statement string, args ...any) {
		if err == nil {
			_, err = tx.ExecContext(ctx, statement, args...)
		}
	}
	exec("DELETE FROM sessions")
	exec("DELETE FROM login_attempts")
	// Jobs of the old server must not run again.
	exec("UPDATE jobs SET status = ? WHERE status IN (?, ?)", jobs.Failed, jobs.Queued, jobs.Running)
	var ids []int64
	for _, site := range all {
		switch {
		case site.Parent != 0:
			exec("DELETE FROM sites WHERE id = ?", site.ID)
			result.Dropped = append(result.Dropped, site.Domain)
		case site.Status == Active:
			// "creating" keeps the nightly backup away from a site that is not there yet.
			exec("UPDATE sites SET status = ? WHERE id = ?", Creating, site.ID)
			ids = append(ids, site.ID)
			result.Sites = append(result.Sites, site.Domain)
		}
	}
	raw, marshalErr := json.Marshal(ids)
	if marshalErr != nil {
		return marshalErr
	}
	exec("INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)", rebuildKey, raw)
	if err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Fold the journal into the file, which is moved afterwards.
	_, err = st.DB.ExecContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)")
	return err
}

// moveContent moves the entries of from into to. The directory to stays, because
// containers have it mounted.
func moveContent(from, to string) error {
	if err := os.MkdirAll(to, 0o700); err != nil {
		return err
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, e := range entries {
		target := filepath.Join(to, e.Name())
		if err := os.RemoveAll(target); err != nil {
			return err
		}
		if err := os.Rename(filepath.Join(from, e.Name()), target); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) rebuildList(ctx context.Context) ([]int64, error) {
	var raw []byte
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", rebuildKey).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var ids []int64
	return ids, json.Unmarshal(raw, &ids)
}

// QueueRebuild queues the sites that are still missing after RecoverPanel.
func (s *Service) QueueRebuild(ctx context.Context) (int, error) {
	if !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	ids, err := s.rebuildList(ctx)
	if err != nil || len(ids) == 0 {
		return 0, err
	}
	pending, err := s.queue.Pending(ctx, RebuildJob)
	if err != nil {
		return 0, err
	}
	if pending {
		return 0, ErrBusy
	}
	job, err := s.queue.Enqueue(ctx, RebuildJob, nil)
	if err != nil {
		return 0, err
	}
	for _, id := range ids {
		if _, err := s.db.ExecContext(ctx, "UPDATE sites SET job_id = ? WHERE id = ?", job, id); err != nil {
			return 0, err
		}
	}
	return len(ids), nil
}

// rebuild recreates one site after the other. A failing site stays on the list.
func (s *Service) rebuild(ctx context.Context, r *jobs.Run) error {
	ids, err := s.rebuildList(ctx)
	if err != nil {
		return err
	}
	snapshots, err := backup.List(ctx, s.Restic)
	if err != nil {
		return err
	}
	var left []int64
	var failed []string
	for _, id := range ids {
		site, err := s.Get(ctx, id)
		if errors.Is(err, ErrNotFound) {
			continue // deleted in the meantime
		}
		if err != nil {
			return err
		}
		if err := s.rebuildSite(ctx, r, site, snapshots); err != nil {
			r.Note(err.Error())
			left = append(left, id)
			failed = append(failed, site.Domain)
			if err := s.setStatus(context.WithoutCancel(ctx), id, Failed); err != nil {
				return err
			}
		}
	}
	raw, err := json.Marshal(left)
	if err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "INSERT OR REPLACE INTO settings (key, value) VALUES (?, ?)", rebuildKey, raw); err != nil {
		return err
	}
	if err := r.Step(ctx, "Caddy neu laden", time.Minute, s.Sync); err != nil {
		return err
	}
	if len(failed) > 0 {
		return fmt.Errorf("nicht wiederhergestellt: %s", strings.Join(failed, ", "))
	}
	return nil
}

// newest picks the latest backup of a site. The copy made before a restore is
// left out: it holds the state somebody wanted to get rid of.
func newest(all []backup.Snapshot, slug string) string {
	var latest backup.Snapshot
	for _, snap := range all {
		if slices.Contains(snap.Tags, "site:"+slug) && !slices.Contains(snap.Tags, "kind:"+PreRestore) && snap.Time.After(latest.Time) {
			latest = snap
		}
	}
	return latest.ID
}

func (s *Service) rebuildSite(ctx context.Context, r *jobs.Run, site Site, snapshots []backup.Snapshot) error {
	snapshot := newest(snapshots, site.Slug)
	if snapshot == "" {
		return fmt.Errorf("für %s gibt es kein Backup", site.Domain)
	}
	exists := func(err error) error {
		if err != nil && strings.Contains(err.Error(), "already exists") {
			return nil
		}
		return err
	}
	if err := r.Step(ctx, site.Domain+": Netz, Volume und Datenbank anlegen", 2*time.Minute, func(ctx context.Context) error {
		if err := exists(s.run(ctx, "network", "create", site.network())); err != nil {
			return err
		}
		if err := s.run(ctx, "volume", "create", site.volume()); err != nil {
			return err
		}
		if err := exists(s.connectDatabase(ctx, site)); err != nil {
			return err
		}
		password, err := s.dbPassword(ctx, site)
		if err != nil {
			return err
		}
		// Left over from an earlier attempt; the content comes from the backup.
		if err := s.maria.Drop(ctx, site.database(), site.dbUser()); err != nil {
			return err
		}
		return s.maria.Create(ctx, site.database(), site.dbUser(), password)
	}); err != nil {
		return err
	}
	if err := r.Step(ctx, site.Domain+": Container starten", 5*time.Minute, func(ctx context.Context) error {
		// "rm -f" of a missing container is not an error worth stopping for.
		_ = s.run(ctx, "rm", "-f", site.container())
		if err := s.startContainer(ctx, site); err != nil {
			return err
		}
		if err := s.waitForConfig(ctx, site); err != nil {
			return err
		}
		if site.Mailpit {
			if err := s.connectMailpit(ctx, site); err != nil {
				r.Note("Warnung: " + err.Error())
			}
		}
		if site.Redis {
			return s.startRedis(ctx, site)
		}
		return nil
	}); err != nil {
		return err
	}
	r.Note(site.Domain + ": Snapshot " + snapshot[:min(8, len(snapshot))] + " wird zurückgespielt")
	if err := s.replace(ctx, r, site, snapshot); err != nil {
		return err
	}
	_, err := s.db.ExecContext(ctx, "UPDATE sites SET status = ?, update_backup = 0 WHERE id = ?", Active, site.ID)
	if err != nil {
		return fmt.Errorf("site %s: %w", strconv.FormatInt(site.ID, 10), err)
	}
	return nil
}
