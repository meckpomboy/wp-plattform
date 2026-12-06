package sites

import (
	"context"
	"crypto/rand"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"golang.org/x/crypto/bcrypt"
)

//go:embed wpp-staging.php
var stagingPlugin string

// Staging job kinds.
const (
	CloneJob = "staging-clone"
	PushJob  = "staging-push"
	CopyJob  = "site-copy"
)

// PrePush is the backup of the live site made before staging replaces it.
const PrePush = "pre-push"

// StagingUser is the Basic-Auth user of every staging site.
const StagingUser = "staging"

const stagingPluginPath = "wp-content/mu-plugins/wpp-staging.php"

// Staging returns the staging copy of a site, or nil.
func (s *Service) Staging(ctx context.Context, liveID int64) (*Site, error) {
	all, err := query(ctx, s.db, "WHERE parent_id = ?", liveID)
	if err != nil || len(all) == 0 {
		return nil, err
	}
	return &all[0], nil
}

// newStagingPassword returns a password and the hash Caddy checks it against.
func newStagingPassword() (string, string, error) {
	password := rand.Text()
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 12)
	return password, string(hash), err
}

// insertStaging adds the row of a staging copy. The domain staging.<domain> is
// reserved for it by insert.
func (s *Service) insertStaging(ctx context.Context, live Site, hash string) (Site, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Site{}, err
	}
	defer tx.Rollback()
	all, err := query(ctx, tx, "")
	if err != nil {
		return Site{}, err
	}
	staging := Site{Input: live.Input, Slug: live.Slug + "-stg", Port: firstPort, Status: Creating, Parent: live.ID, AuthHash: hash}
	staging.Domain, staging.WWW = "staging."+live.Domain, false
	ports := map[int]bool{}
	for _, site := range all {
		ports[site.Port] = true
		if site.Domain == staging.Domain || site.Slug == staging.Slug || staging.Domain == s.Caddy.AdminDomain {
			return Site{}, InputError("Die Staging-Domain ist bereits vergeben.")
		}
	}
	for ports[staging.Port] {
		staging.Port++
	}
	if !slugRe.MatchString(staging.Slug) || staging.Port > lastPort {
		return Site{}, errors.New("no valid slug or free port for staging")
	}
	res, err := tx.ExecContext(ctx,
		`INSERT INTO sites (slug, domain, www, title, port, status, admin_user, admin_email, db_pass_enc, mem_limit, php_version, created_at, parent_id, auth_hash)
		 VALUES (?, ?, 0, ?, ?, ?, ?, ?, x'', ?, ?, ?, ?, ?)`,
		staging.Slug, staging.Domain, staging.Title, staging.Port, staging.Status, staging.AdminUser, staging.AdminEmail,
		staging.MemLimit, staging.PHPVersion, time.Now().Unix(), live.ID, hash)
	if err != nil {
		return Site{}, err
	}
	if staging.ID, err = res.LastInsertId(); err != nil {
		return Site{}, err
	}
	sealed := s.box.Seal([]byte(randomHex(24)), crypto.AAD("sites", "db_pass_enc", staging.ID))
	if _, err := tx.ExecContext(ctx, "UPDATE sites SET db_pass_enc = ? WHERE id = ?", sealed, staging.ID); err != nil {
		return Site{}, err
	}
	return staging, tx.Commit()
}

// pair returns the live site and its staging copy, both ready for a new job.
func (s *Service) pair(ctx context.Context, liveID int64) (Site, *Site, error) {
	live, err := s.idle(ctx, liveID)
	if err != nil {
		return live, nil, err
	}
	if live.Parent != 0 {
		return live, nil, InputError("Das ist selbst eine Staging-Kopie.")
	}
	staging, err := s.Staging(ctx, liveID)
	if err != nil || staging == nil {
		return live, nil, err
	}
	busy, err := s.Busy(ctx, *staging)
	if err == nil && (busy || staging.Status != Active) {
		err = ErrBusy
	}
	return live, staging, err
}

// both queues a job for the live site and blocks the staging copy as well.
func (s *Service) both(ctx context.Context, kind string, live, staging Site, p params) (int64, error) {
	job, err := s.enqueue(ctx, kind, live, p)
	if err != nil {
		return 0, err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE sites SET job_id = ? WHERE id = ?", job, staging.ID)
	return job, err
}

// Clone queues copying live to staging. A new staging site gets a password,
// which is returned only here.
func (s *Service) Clone(ctx context.Context, liveID int64) (job int64, password string, err error) {
	live, staging, err := s.pair(ctx, liveID)
	if err != nil {
		return 0, "", err
	}
	if staging == nil {
		var hash string
		if password, hash, err = newStagingPassword(); err != nil {
			return 0, "", err
		}
		created, err := s.insertStaging(ctx, live, hash)
		if err != nil {
			return 0, "", err
		}
		staging = &created
	}
	job, err = s.both(ctx, CloneJob, live, *staging, params{})
	return job, password, err
}

// ResetStagingPassword replaces the Basic-Auth password right away: of the site
// itself if it is a test copy, otherwise of its staging copy. It returns the
// protected domain too.
func (s *Service) ResetStagingPassword(ctx context.Context, id int64) (domain, secret string, err error) {
	target, err := s.idle(ctx, id)
	if err != nil {
		return "", "", err
	}
	if target.AuthHash == "" {
		_, staging, err := s.pair(ctx, id)
		if err != nil {
			return "", "", err
		}
		if staging == nil {
			return "", "", ErrNotFound
		}
		target = *staging
	}
	password, hash, err := newStagingPassword()
	if err != nil {
		return "", "", err
	}
	if _, err := s.db.ExecContext(ctx, "UPDATE sites SET auth_hash = ? WHERE id = ?", hash, target.ID); err != nil {
		return "", "", err
	}
	if err := s.Sync(ctx); err != nil {
		// Caddy kept the old configuration, so the old password stays.
		_, undo := s.db.ExecContext(context.WithoutCancel(ctx), "UPDATE sites SET auth_hash = ? WHERE id = ?", target.AuthHash, target.ID)
		return "", "", errors.Join(err, undo)
	}
	return target.Domain, password, nil
}

// Push queues replacing the live site with the staging copy. With filesOnly the
// live database stays.
func (s *Service) Push(ctx context.Context, liveID int64, filesOnly bool) (int64, error) {
	if !s.BackupsEnabled() {
		return 0, ErrNoBackups
	}
	live, staging, err := s.pair(ctx, liveID)
	if err != nil {
		return 0, err
	}
	if staging == nil {
		return 0, ErrNotFound
	}
	p := params{}
	if filesOnly {
		p.Action = pushFiles
	}
	return s.both(ctx, PushJob, live, *staging, p)
}

const pushFiles = "files"

// Copy queues an independent test copy of a site on any other domain. It is
// protected like a staging copy. The password is returned only here.
func (s *Service) Copy(ctx context.Context, sourceID int64, domain string) (job int64, target, password string, err error) {
	source, err := s.idle(ctx, sourceID)
	if err != nil {
		return 0, "", "", err
	}
	in := source.Input
	in.WWW, in.TemplateID = false, 0
	if in.Domain, err = NormalizeDomain(domain); err != nil {
		return 0, "", "", err
	}
	password, hash, err := newStagingPassword()
	if err != nil {
		return 0, "", "", err
	}
	site, err := insert(ctx, s.db, s.Caddy.AdminDomain, in, time.Now())
	if err != nil {
		return 0, "", "", err
	}
	sealed := s.box.Seal([]byte(randomHex(24)), crypto.AAD("sites", "db_pass_enc", site.ID))
	if _, err := s.db.ExecContext(ctx, "UPDATE sites SET db_pass_enc = ?, auth_hash = ? WHERE id = ?", sealed, hash, site.ID); err != nil {
		return 0, "", "", err
	}
	if job, err = s.enqueue(ctx, CopyJob, site, params{Source: sourceID}); err != nil {
		return 0, "", "", err
	}
	_, err = s.db.ExecContext(ctx, "UPDATE sites SET job_id = ? WHERE id = ?", job, sourceID)
	return job, site.Domain, password, err
}

// copyFiles mirrors one site volume into another inside a throwaway container.
// Excluded paths are neither copied nor deleted at the target.
func (s *Service) copyFiles(ctx context.Context, from, to Site, exclude ...string) error {
	args := []string{"run", "--rm", "--pull", "never", "--network", "none",
		"-v", from.volume() + ":/src:ro", "-v", to.volume() + ":/dst",
		"--entrypoint", "rsync", "wpp-wordpress:php" + to.PHPVersion,
		"-a", "--delete", "--numeric-ids"}
	for _, path := range exclude {
		args = append(args, "--exclude=/"+path)
	}
	_, err := s.Docker.Run(ctx, docker.Cmd{Timeout: 30 * time.Minute, Args: append(args, "/src/", "/dst/")})
	return err
}

func (s *Service) copyDatabase(ctx context.Context, from, to Site) error {
	dir, err := s.dumpDir()
	if err != nil {
		return err
	}
	file := filepath.Join(dir, from.Slug+"-copy.sql")
	defer os.Remove(file)
	if err := s.dump(ctx, from, file); err != nil {
		return err
	}
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	return s.importDatabase(ctx, to, f)
}

// urlReplacements covers http, https and protocol-relative links, plain and
// JSON-escaped. www comes first because the target is always without it.
func urlReplacements(from []string, to string) [][2]string {
	var pairs [][2]string
	for _, domain := range from {
		pairs = append(pairs, [2]string{"//" + domain, "//" + to}, [2]string{`\/\/` + domain, `\/\/` + to})
	}
	return pairs
}

// rewrite replaces the domain in the database, including serialized data.
func (s *Service) rewrite(ctx context.Context, site Site, from []string, to string) error {
	for _, pair := range urlReplacements(from, to) {
		if _, err := s.wp(ctx, site, "", "search-replace", pair[0], pair[1], "--all-tables-with-prefix",
			"--skip-columns=guid", "--skip-plugins", "--skip-themes", "--quiet"); err != nil {
			return fmt.Errorf("URLs ersetzen: %w", err)
		}
	}
	return nil
}

func (s *Service) quietWP(ctx context.Context, site Site, args ...string) error {
	_, err := s.wp(ctx, site, "", append(args, "--skip-plugins", "--skip-themes")...)
	if err != nil {
		return fmt.Errorf("wp %s %s: %w", args[0], args[1], err)
	}
	return nil
}

// protect switches off mail, payments and background work on the staging copy.
func (s *Service) protect(ctx context.Context, staging Site) error {
	if err := s.run(ctx, "exec", "-u", "www-data", staging.container(), "mkdir", "-p", "wp-content/mu-plugins"); err != nil {
		return err
	}
	if _, err := s.Docker.Run(ctx, docker.Cmd{
		Args:  []string{"exec", "-i", "-u", "www-data", staging.container(), "tee", stagingPluginPath},
		Stdin: stagingPlugin,
	}); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"config", "set", "DISABLE_WP_CRON", "true", "--raw"},
		{"config", "set", "WP_ENVIRONMENT_TYPE", "staging"},
		// A cloned wp-config.php points to a Redis host that does not exist here.
		{"config", "set", "WP_REDIS_DISABLED", "true", "--raw"},
		{"config", "shuffle-salts"},
		{"option", "update", "blog_public", "0"},
	} {
		if err := s.quietWP(ctx, staging, args...); err != nil {
			return err
		}
	}
	return nil
}

// clone copies live to its staging site.
func (s *Service) clone(ctx context.Context, r *jobs.Run, live Site, _ params) error {
	staging, err := s.Staging(ctx, live.ID)
	if err != nil || staging == nil {
		return errors.Join(err, errors.New("keine Staging-Site angelegt"))
	}
	return s.mirror(ctx, r, live, *staging)
}

// copy fills a new test copy from its source site.
func (s *Service) copy(ctx context.Context, r *jobs.Run, site Site, p params) error {
	source, err := s.Get(ctx, p.Source)
	if err != nil {
		_, dbErr := s.db.ExecContext(context.WithoutCancel(ctx), "DELETE FROM sites WHERE id = ?", site.ID)
		return errors.Join(err, dbErr)
	}
	return s.mirror(ctx, r, source, site)
}

// mirror copies files and database of live into the protected site. The route is
// added only after the protection.
func (s *Service) mirror(ctx context.Context, r *jobs.Run, live, site Site) (err error) {
	fresh := site.Status == Creating
	created := false
	defer func() {
		if err == nil || !fresh {
			return
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		var undo error
		if created {
			r.Rollback("Rollback: die Kopie wird entfernt")
			undo = s.teardown(cleanup, site)
		}
		if undo == nil {
			_, undo = s.db.ExecContext(cleanup, "DELETE FROM sites WHERE id = ?", site.ID)
		}
		if undo != nil {
			r.Note("Rollback unvollständig, bitte die Kopie löschen: " + undo.Error())
			_ = s.setStatus(cleanup, site.ID, Failed)
		}
	}()

	step := func(name string, timeout time.Duration, fn func(context.Context) error) {
		if err == nil {
			err = r.Step(ctx, name, timeout, fn)
		}
	}
	step("DNS prüfen: "+site.Domain, 30*time.Second, func(ctx context.Context) error {
		return s.CheckDNS(ctx, s.Caddy.AdminDomain, []string{site.Domain})
	})
	if fresh {
		step("Namen sind frei", time.Minute, func(ctx context.Context) error { return s.mustBeFree(ctx, site) })
		step("Docker-Netz, Volume und Datenbank anlegen", 2*time.Minute, func(ctx context.Context) error {
			created = true
			if err := s.run(ctx, "network", "create", site.network()); err != nil {
				return err
			}
			if err := s.run(ctx, "volume", "create", site.volume()); err != nil {
				return err
			}
			if err := s.connectDatabase(ctx, site); err != nil {
				return err
			}
			password, err := s.dbPassword(ctx, site)
			if err != nil {
				return err
			}
			return s.maria.Create(ctx, site.database(), site.dbUser(), password)
		})
	} else {
		step("Kopie anhalten", time.Minute, func(ctx context.Context) error {
			return s.run(ctx, "stop", site.container())
		})
	}
	step("Dateien kopieren", 30*time.Minute, func(ctx context.Context) error {
		if fresh {
			return s.copyFiles(ctx, live, site)
		}
		// The copy is already published: its protection must never be missing.
		return s.copyFiles(ctx, live, site, "wp-config.php", stagingPluginPath)
	})
	step("Datenbank kopieren", time.Hour, func(ctx context.Context) error { return s.copyDatabase(ctx, live, site) })
	step("Container der Kopie starten", 3*time.Minute, func(ctx context.Context) error {
		if fresh {
			if err := s.startContainer(ctx, site); err != nil {
				return err
			}
		} else if err := s.run(ctx, "start", site.container()); err != nil {
			return err
		}
		return s.waitForConfig(ctx, site)
	})
	step("Mails, Zahlungen, Cron und Suchmaschinen abschalten", 5*time.Minute, func(ctx context.Context) error {
		return s.protect(ctx, site)
	})
	step("URLs auf "+site.Domain+" umstellen", 30*time.Minute, func(ctx context.Context) error {
		from := []string{live.Domain}
		if live.WWW {
			from = []string{"www." + live.Domain, live.Domain}
		}
		return s.rewrite(ctx, site, from, site.Domain)
	})
	step("Caddy neu laden", time.Minute, func(ctx context.Context) error {
		if err := s.setStatus(ctx, site.ID, Active); err != nil {
			return err
		}
		return s.Sync(ctx)
	})
	if err != nil {
		return err
	}
	if certErr := s.certificate(ctx, r, site); certErr != nil {
		r.Note("Warnung: " + certErr.Error() + ". Die Kopie bleibt bestehen, die Prüfung lässt sich wiederholen.")
	}
	return nil
}

// push replaces files and database of the live site with those of staging.
// wp-config.php and the staging protection stay where they are.
func (s *Service) push(ctx context.Context, r *jobs.Run, live Site, p params) error {
	staging, err := s.Staging(ctx, live.ID)
	if err != nil || staging == nil {
		return errors.Join(err, errors.New("keine Staging-Site vorhanden"))
	}
	safety, err := s.backupStep(ctx, r, live, PrePush)
	if err != nil {
		return err // without a backup nothing is overwritten
	}
	if p.Action == pushFiles {
		return s.restoreOnFailure(ctx, r, live, safety, s.pushContent(ctx, r, *staging, live))
	}
	var public string
	err = r.Step(ctx, "Einstellungen von Live merken", time.Minute, func(ctx context.Context) error {
		out, err := s.wp(ctx, live, "", "option", "get", "blog_public", "--skip-plugins", "--skip-themes")
		public = strings.TrimSpace(out)
		if err == nil && public != "0" && public != "1" {
			err = errors.New("blog_public ist nicht lesbar")
		}
		return err
	})
	if err != nil {
		return err
	}
	err = r.Step(ctx, "Live anhalten", time.Minute, func(ctx context.Context) error {
		return s.run(ctx, "stop", live.container())
	})
	if err != nil {
		return err
	}
	err = r.Step(ctx, "Dateien und Datenbank übertragen", time.Hour, func(ctx context.Context) error {
		if err := s.copyFiles(ctx, *staging, live, "wp-config.php", stagingPluginPath); err != nil {
			return err
		}
		return s.copyDatabase(ctx, *staging, live)
	})
	if err == nil {
		err = r.Step(ctx, "Live starten und URLs umstellen", 30*time.Minute, func(ctx context.Context) error {
			if err := s.run(ctx, "start", live.container()); err != nil {
				return err
			}
			if err := s.rewrite(ctx, live, []string{staging.Domain}, live.Domain); err != nil {
				return err
			}
			if err := s.quietWP(ctx, live, "option", "update", "blog_public", public); err != nil {
				return err
			}
			return s.quietWP(ctx, live, "cache", "flush")
		})
	}
	if err == nil {
		err = r.Step(ctx, "Startseite und Anmeldung prüfen", time.Minute, func(ctx context.Context) error {
			return s.CheckSite(ctx, live.Domain, live.Port)
		})
	}
	return s.restoreOnFailure(ctx, r, live, safety, err)
}

// pushContent brings themes, plugins and uploads of staging to live. The live
// database stays, and so do uploads that only exist on live.
func (s *Service) pushContent(ctx context.Context, r *jobs.Run, staging, live Site) error {
	if err := r.Step(ctx, "Live anhalten", time.Minute, func(ctx context.Context) error {
		return s.run(ctx, "stop", live.container())
	}); err != nil {
		return err
	}
	err := r.Step(ctx, "Themes, Plugins und Uploads übertragen", time.Hour, func(ctx context.Context) error {
		for _, dir := range []struct {
			path   string
			mirror bool
		}{{"wp-content/themes", true}, {"wp-content/plugins", true}, {"wp-content/uploads", false}} {
			if err := s.copyDir(ctx, staging, live, dir.path, dir.mirror); err != nil {
				return fmt.Errorf("%s: %w", dir.path, err)
			}
		}
		return nil
	})
	// Start the container again even after a failure.
	start := r.Step(context.WithoutCancel(ctx), "Live starten", time.Minute, func(ctx context.Context) error {
		return s.run(ctx, "start", live.container())
	})
	if err := errors.Join(err, start); err != nil {
		return err
	}
	return r.Step(ctx, "Startseite und Anmeldung prüfen", time.Minute, func(ctx context.Context) error {
		return s.CheckSite(ctx, live.Domain, live.Port)
	})
}

// copyDir copies one directory between site volumes. With mirror, files missing
// at the source are deleted at the target.
func (s *Service) copyDir(ctx context.Context, from, to Site, dir string, mirror bool) error {
	args := []string{"run", "--rm", "--pull", "never", "--network", "none",
		"-v", from.volume() + ":/src:ro", "-v", to.volume() + ":/dst",
		"--entrypoint", "rsync", "wpp-wordpress:php" + to.PHPVersion,
		"-a", "--numeric-ids", "--ignore-missing-args"}
	if mirror {
		args = append(args, "--delete")
	}
	// Without the trailing slash a missing source directory is simply skipped.
	_, err := s.Docker.Run(ctx, docker.Cmd{Timeout: 30 * time.Minute,
		Args: append(args, "/src/"+dir, "/dst/"+path.Dir(dir)+"/")})
	return err
}

// restoreOnFailure puts the backup back if the push failed.
func (s *Service) restoreOnFailure(ctx context.Context, r *jobs.Run, live Site, safety Backup, err error) error {
	if err == nil {
		return nil
	}
	r.Note("Live-Schalten fehlgeschlagen, der vorherige Stand wird zurückgespielt: " + err.Error())
	if undo := s.replace(context.WithoutCancel(ctx), r, live, safety.Snapshot); undo != nil {
		_ = s.setStatus(context.WithoutCancel(ctx), live.ID, Failed)
		return fmt.Errorf("%w. Auch das Zurückspielen schlug fehl (%v). Sicherungs-Snapshot: %s", err, undo, safety.Snapshot)
	}
	return fmt.Errorf("%w. Der vorherige Stand wurde wiederhergestellt", err)
}
