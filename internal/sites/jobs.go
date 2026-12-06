package sites

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/meckpomboy/wp-plattform/internal/caddy"
	"github.com/meckpomboy/wp-plattform/internal/crypto"
	"github.com/meckpomboy/wp-plattform/internal/docker"
	"github.com/meckpomboy/wp-plattform/internal/jobs"
	"github.com/meckpomboy/wp-plattform/internal/mariadb"
)

func (s *Service) forSite(fn func(context.Context, *jobs.Run, Site, params) error) jobs.Func {
	return func(ctx context.Context, r *jobs.Run) error {
		var p params
		if err := json.Unmarshal(r.Job.Params, &p); err != nil {
			return err
		}
		site, err := s.Get(ctx, p.Site)
		if err != nil {
			return err
		}
		return fn(ctx, r, site, p)
	}
}

func (s *Service) run(ctx context.Context, args ...string) error {
	_, err := s.Docker.Run(ctx, docker.Cmd{Args: args})
	return err
}

func (s *Service) setStatus(ctx context.Context, id int64, status string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE sites SET status = ? WHERE id = ?", status, id)
	return err
}

func (s *Service) create(ctx context.Context, r *jobs.Run, site Site, _ params) (err error) {
	s.mu.Lock()
	password := s.pending[site.ID]
	delete(s.pending, site.ID)
	s.mu.Unlock()

	// Until something was created, a failure only has to drop the database row.
	created := false
	defer func() {
		if err == nil {
			return
		}
		// Roll back even if the panel is shutting down.
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
		defer cancel()
		var undo error
		if created {
			r.Rollback("Rollback: bereits Angelegtes wird entfernt")
			undo = s.teardown(cleanup, site)
		}
		if undo == nil {
			_, undo = s.db.ExecContext(cleanup, "DELETE FROM sites WHERE id = ?", site.ID)
		}
		if undo != nil {
			r.Note("Rollback unvollständig, bitte die Site löschen: " + undo.Error())
			_ = s.setStatus(cleanup, site.ID, Failed)
		}
	}()
	if password == "" {
		return errors.New("das Panel wurde neu gestartet, bitte die Site erneut anlegen")
	}

	domains := []string{site.Domain}
	if site.WWW {
		domains = append(domains, "www."+site.Domain)
	}
	steps := []struct {
		name    string
		timeout time.Duration
		fn      func(context.Context) error
	}{
		{"DNS prüfen", 30 * time.Second, func(ctx context.Context) error {
			return s.CheckDNS(ctx, s.Caddy.AdminDomain, domains)
		}},
		{"Namen sind frei", time.Minute, func(ctx context.Context) error { return s.mustBeFree(ctx, site) }},
		{"Docker-Netz und Volume anlegen", time.Minute, func(ctx context.Context) error {
			created = true
			if err := s.run(ctx, "network", "create", site.network()); err != nil {
				return err
			}
			if err := s.run(ctx, "volume", "create", site.volume()); err != nil {
				return err
			}
			return s.connectDatabase(ctx, site)
		}},
		{"Datenbank und DB-Benutzer anlegen", time.Minute, func(ctx context.Context) error {
			dbPassword, err := s.dbPassword(ctx, site)
			if err != nil {
				return err
			}
			return s.maria.Create(ctx, site.database(), site.dbUser(), dbPassword)
		}},
		{"WordPress-Container starten", 3 * time.Minute, func(ctx context.Context) error { return s.startContainer(ctx, site) }},
		{"Auf wp-config.php warten", 2 * time.Minute, func(ctx context.Context) error { return s.waitForConfig(ctx, site) }},
		{"WordPress installieren", 2 * time.Minute, func(ctx context.Context) error { return s.installWordPress(ctx, site, password) }},
		{"PHP-Speicherlimits setzen", time.Minute, func(ctx context.Context) error { return s.setMemoryLimits(ctx, site) }},
		{"Vorlage anwenden", 10 * time.Minute, func(ctx context.Context) error { return s.applyTemplate(ctx, r, site) }},
		{"Caddy neu laden", time.Minute, func(ctx context.Context) error {
			if err := s.setStatus(ctx, site.ID, Active); err != nil {
				return err
			}
			return s.Sync(ctx)
		}},
	}
	for _, step := range steps {
		if err := r.Step(ctx, step.name, step.timeout, step.fn); err != nil {
			return err
		}
	}
	s.mu.Lock()
	s.ready[r.Job.ID] = password
	s.mu.Unlock()

	// From here on the site stays: a certificate problem is only a warning.
	if err := s.certificate(ctx, r, site); err != nil {
		r.Note("Warnung: " + err.Error() + ". Die Site bleibt bestehen, die Prüfung lässt sich wiederholen.")
	}
	if s.BackupsEnabled() {
		if _, err := s.backupStep(ctx, r, site, Daily); err != nil {
			r.Note("Warnung: " + err.Error() + ". Das Backup lässt sich auf der Seite der Site wiederholen.")
		}
	}
	return nil
}

// mustBeFree protects foreign resources: the rollback removes everything with these names.
func (s *Service) mustBeFree(ctx context.Context, site Site) error {
	for _, args := range [][]string{
		{"ps", "-a", "--filter", "name=^" + site.container() + "$", "--format", "{{.Names}}"},
		{"ps", "-a", "--filter", "name=^" + site.redisContainer() + "$", "--format", "{{.Names}}"},
		{"volume", "ls", "--filter", "name=^" + site.volume() + "$", "--format", "{{.Name}}"},
		{"network", "ls", "--filter", "name=^" + site.network() + "$", "--format", "{{.Name}}"},
	} {
		out, err := s.Docker.Run(ctx, docker.Cmd{Args: args})
		if err != nil {
			return err
		}
		if name := strings.TrimSpace(out); name != "" {
			return fmt.Errorf("%s existiert bereits auf dem Server", name)
		}
	}
	exists, err := s.maria.Exists(ctx, site.database(), site.dbUser())
	if err == nil && exists {
		err = fmt.Errorf("Datenbank oder Benutzer für %s existiert bereits", site.Slug)
	}
	return err
}

func (s *Service) connectDatabase(ctx context.Context, site Site) error {
	return s.run(ctx, "network", "connect", "--alias", "mariadb", site.network(), mariadb.Container)
}

func (s *Service) dbPassword(ctx context.Context, site Site) (string, error) {
	var sealed []byte
	if err := s.db.QueryRowContext(ctx, "SELECT db_pass_enc FROM sites WHERE id = ?", site.ID).Scan(&sealed); err != nil {
		return "", err
	}
	plain, err := s.box.Open(sealed, crypto.AAD("sites", "db_pass_enc", site.ID))
	return string(plain), err
}

// setMemoryLimits writes the WordPress memory constants; php-limits.ini sets the PHP limit.
func (s *Service) setMemoryLimits(ctx context.Context, site Site) error {
	for _, kv := range [][2]string{{"WP_MEMORY_LIMIT", "256M"}, {"WP_MAX_MEMORY_LIMIT", "512M"}} {
		if err := s.quietWP(ctx, site, "config", "set", kv[0], kv[1]); err != nil {
			return err
		}
	}
	return nil
}

// startContainer passes the database password in a temporary env file, not as argument.
func (s *Service) startContainer(ctx context.Context, site Site) error {
	password, err := s.dbPassword(ctx, site)
	if err != nil {
		return err
	}
	env, err := os.CreateTemp("", "wpp-env-*") // created with mode 0600
	if err != nil {
		return err
	}
	defer os.Remove(env.Name())
	_, err = fmt.Fprintf(env, "WORDPRESS_DB_HOST=mariadb\nWORDPRESS_DB_NAME=%s\nWORDPRESS_DB_USER=%s\nWORDPRESS_DB_PASSWORD=%s\n",
		site.database(), site.dbUser(), password)
	if err := errors.Join(err, env.Close()); err != nil {
		return err
	}
	return s.run(ctx, "run", "-d", "--pull", "never",
		"--name", site.container(),
		"--network", site.network(),
		"--env-file", env.Name(),
		"-v", site.volume()+":/var/www/html",
		"-p", "127.0.0.1:"+strconv.Itoa(site.Port)+":80",
		"--memory", strconv.Itoa(site.MemLimit)+"m",
		"--cpus", "1", "--pids-limit", "200",
		"--restart", "unless-stopped",
		"--log-opt", "max-size=10m", "--log-opt", "max-file=3",
		"--security-opt", "no-new-privileges",
		"--cap-drop", "ALL",
		// FOWNER and DAC_OVERRIDE: the image entrypoint writes as root into files owned by www-data.
		"--cap-add", "CHOWN", "--cap-add", "SETUID", "--cap-add", "SETGID", "--cap-add", "NET_BIND_SERVICE",
		"--cap-add", "FOWNER", "--cap-add", "DAC_OVERRIDE",
		"wpp-wordpress:php"+site.PHPVersion)
}

func (s *Service) waitForConfig(ctx context.Context, site Site) error {
	for {
		err := s.run(ctx, "exec", "-u", "www-data", site.container(), "test", "-f", "/var/www/html/wp-config.php")
		if err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wp-config.php fehlt: %w", err)
		case <-time.After(2 * time.Second):
		}
	}
}

// installWordPress hands the password over on stdin. WP-CLI may echo it, so
// its output is never logged and the password is cut out of errors.
func (s *Service) installWordPress(ctx context.Context, site Site, password string) error {
	_, err := s.Docker.Run(ctx, docker.Cmd{
		Args: []string{"exec", "-i", "-u", "www-data", site.container(), "wp", "core", "install",
			"--url=https://" + site.Domain,
			"--title=" + site.Title,
			"--admin_user=" + site.AdminUser,
			"--admin_email=" + site.AdminEmail,
			"--skip-email",
			"--prompt=admin_password"},
		Stdin: password + "\n",
	})
	if err != nil {
		return errors.New(strings.ReplaceAll(err.Error(), password, "***"))
	}
	return nil
}

// Sync loads the complete Caddy configuration built from the database.
// Only active sites get a route.
func (s *Service) Sync(ctx context.Context) error {
	s.caddyMu.Lock()
	defer s.caddyMu.Unlock()
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	var routes []caddy.Site
	for _, site := range all {
		// A staging copy without password is never published.
		if site.Status == Active && (site.Parent == 0 || site.AuthHash != "") {
			user := ""
			if site.AuthHash != "" {
				user = StagingUser
			}
			routes = append(routes, caddy.Site{BasicUser: user, BasicHash: site.AuthHash, Domain: site.Domain, WWW: site.WWW, Port: site.Port,
				Custom: s.uses(site.Domain, site.Domain), CustomWWW: site.WWW && s.uses(site.Domain, "www."+site.Domain)})
		}
	}
	settings, err := s.caddySettings(ctx)
	if err != nil {
		return err
	}
	config, err := caddy.Config(settings, routes)
	if err != nil {
		return err
	}
	return caddy.Load(ctx, s.Docker, config)
}

// Reconcile reconnects MariaDB to all site networks (Compose drops these
// connections when it recreates the container) and reloads Caddy.
func (s *Service) Reconcile(ctx context.Context) error {
	all, err := s.List(ctx)
	if err != nil {
		return err
	}
	var problems []error
	for _, site := range all {
		if site.Status != Active {
			continue
		}
		if err := s.connectDatabase(ctx, site); err != nil && !strings.Contains(err.Error(), "already exists") {
			problems = append(problems, err)
		}
	}
	return errors.Join(append(problems, s.Sync(ctx))...)
}

// teardown removes all resources of a site. It can be repeated after a partial failure.
func (s *Service) teardown(ctx context.Context, site Site) error {
	missing := func(err error) error {
		if err != nil {
			msg := strings.ToLower(err.Error())
			if strings.Contains(msg, "no such") || strings.Contains(msg, "not found") || strings.Contains(msg, "is not connected") {
				return nil
			}
		}
		return err
	}
	if err := s.setStatus(ctx, site.ID, Deleting); err != nil {
		return err
	}
	if err := s.Sync(ctx); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"rm", "-f", site.container()},
		{"rm", "-f", site.redisContainer()},
		{"network", "disconnect", "-f", site.network(), mailpitContainer},
		{"volume", "rm", site.volume()},
		{"network", "disconnect", "-f", site.network(), mariadb.Container},
		{"network", "rm", site.network()},
	} {
		if err := missing(s.run(ctx, args...)); err != nil {
			return err
		}
	}
	return s.maria.Drop(ctx, site.database(), site.dbUser())
}

func (s *Service) remove(ctx context.Context, r *jobs.Run, site Site, p params) error {
	if p.Final {
		// A failed backup stops the deletion.
		if _, err := s.backupStep(ctx, r, site, Final); err != nil {
			return err
		}
	}
	staging, err := s.Staging(ctx, site.ID)
	if err != nil {
		return err
	}
	if staging != nil {
		if err := s.remove(ctx, r, *staging, params{}); err != nil {
			return err
		}
	}
	err = r.Step(ctx, "Route, Container, Volume, Netz und Datenbank von "+site.Domain+" entfernen", 5*time.Minute,
		func(ctx context.Context) error {
			if err := s.teardown(ctx, site); err != nil {
				return err
			}
			if _, err := s.db.ExecContext(ctx, "INSERT INTO deleted_sites (slug, deleted_at) VALUES (?, ?)",
				site.Slug, time.Now().Unix()); err != nil {
				return err
			}
			if _, err := s.db.ExecContext(ctx, "DELETE FROM backups WHERE site_id = ?", site.ID); err != nil {
				return err
			}
			if err := s.forgetCert(ctx, site); err != nil {
				return err
			}
			_, err := s.db.ExecContext(ctx, "DELETE FROM sites WHERE id = ?", site.ID)
			return err
		})
	if err != nil {
		_ = s.setStatus(context.WithoutCancel(ctx), site.ID, Failed)
	}
	return err
}
